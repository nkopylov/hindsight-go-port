package azureauth

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokencache"
)

const (
	requestTimeout  = 30 * time.Second
	probeTimeout    = time.Second
	cliTimeout      = 10 * time.Second
	maxAnswer       = 1 << 20
	tries           = 6
	firstPause      = 1600 * time.Millisecond // doubles; the first repetition does not wait
	firstPauseGone  = 5 * time.Second         // after a 410, which can last 70 seconds
	assertionLife   = 30 * time.Minute
	jwtBearer       = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	badCertificate  = "AZURE_CLIENT_CERTIFICATE_PATH must name a PEM file with a certificate and its RSA key, without a password"
	noIdentity      = "ManagedIdentityCredential authentication unavailable"
	noIMDS          = noIdentity + ", no response from the IMDS endpoint."
	metadataService = "http://169.254.169.254"
)

// ClientAssertion fills form with the token of a platform, which proves who the client is.
func ClientAssertion(form url.Values, assertion string) {
	form.Set("client_assertion_type", jwtBearer)
	form.Set("client_assertion", assertion)
}

func (c *Credential) environment(ctx context.Context) (tokencache.Token, error) {
	tenant, client := os.Getenv("AZURE_TENANT_ID"), os.Getenv("AZURE_CLIENT_ID")
	secret, file := os.Getenv("AZURE_CLIENT_SECRET"), os.Getenv("AZURE_CLIENT_CERTIFICATE_PATH")
	if tenant == "" || client == "" || secret == "" && file == "" {
		return tokencache.Token{}, unavailable("EnvironmentCredential authentication unavailable. Environment variables are not fully configured.\n" +
			"Visit https://aka.ms/azsdk/python/identity/environmentcredential/troubleshoot to troubleshoot this issue.")
	}
	return c.login(ctx, tenant, client, func(form url.Values, address string) error {
		if secret != "" {
			form.Set("client_secret", secret)
			return nil
		}
		assertion, err := certificateAssertion(file, client, address)
		if err == nil {
			ClientAssertion(form, assertion)
		}
		return err
	})
}

func (c *Credential) workload(ctx context.Context) (tokencache.Token, error) {
	var missing []string
	get := func(env, name string) string {
		v := os.Getenv(env)
		if v == "" {
			missing = append(missing, name)
		}
		return v
	}
	tenant, client, file := get("AZURE_TENANT_ID", "'tenant_id'"), get("AZURE_CLIENT_ID", "'client_id'"), get("AZURE_FEDERATED_TOKEN_FILE", "'token_file_path'")
	if len(missing) > 0 {
		return tokencache.Token{}, unavailable("WorkloadIdentityCredential authentication unavailable. The workload options are not fully configured. " +
			"See the troubleshooting guide for more information: https://aka.ms/azsdk/python/identity/workloadidentitycredential/troubleshoot. " +
			"Missing required arguments: " + strings.Join(missing, ", ") + ".")
	}
	return c.login(ctx, tenant, client, func(form url.Values, _ string) error {
		assertion, err := os.ReadFile(file) // Kubernetes replaces it
		if err == nil {
			ClientAssertion(form, strings.TrimSpace(string(assertion)))
		}
		return err
	})
}

// login gets a token from Entra ID; prove adds to form what shows who the client is.
func (c *Credential) login(ctx context.Context, tenant, client string, prove func(form url.Values, address string) error) (tokencache.Token, error) {
	authority := strings.TrimRight(cmp.Or(os.Getenv("AZURE_AUTHORITY_HOST"), "login.microsoftonline.com"), "/")
	if !strings.Contains(authority, "://") {
		authority = "https://" + authority
	}
	if !strings.HasPrefix(authority, "https://") {
		return tokencache.Token{}, fmt.Errorf("AZURE_AUTHORITY_HOST must be an https address, not %s", authority)
	}
	address := authority + "/" + url.PathEscape(tenant) + "/oauth2/v2.0/token"
	asked := now()
	status, body, err := c.repeat(ctx, true, func(ctx context.Context) (*http.Request, error) {
		form := url.Values{"client_id": {client}, "grant_type": {"client_credentials"}, "scope": {resource + "/.default"}}
		if err := prove(form, address); err != nil {
			return nil, err
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
		if err == nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		return r, err
	})
	if err != nil {
		return tokencache.Token{}, err
	}
	if t, ok := parse(body, asked); ok && status == http.StatusOK {
		return t, nil
	}
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error == "" {
		return tokencache.Token{}, fmt.Errorf("Microsoft Entra ID answered with status %d and no token", status) //nolint:staticcheck // a name
	}
	return tokencache.Token{}, fmt.Errorf("Microsoft Entra ID error '(%s) %s'\nContent: %s", e.Error, e.Description, body) //nolint:staticcheck // the SDK's text
}

// certificateAssertion is a JWT for address, signed with the key of the certificate in file.
func certificateAssertion(file, client, address string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	var key *rsa.PrivateKey
	var certificate []byte
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		switch {
		case block.Type == "CERTIFICATE" && certificate == nil:
			certificate = block.Bytes
		case strings.HasSuffix(block.Type, "PRIVATE KEY") && key == nil:
			if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
				key = k
			} else if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
				key, _ = k.(*rsa.PrivateKey)
			}
		}
	}
	if key == nil || certificate == nil {
		return "", errors.New(badCertificate)
	}
	print, start := sha256.Sum256(certificate), now()
	b64 := base64.RawURLEncoding
	header, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "PS256", "x5t#S256": base64.URLEncoding.EncodeToString(print[:])})
	claims, err := json.Marshal(map[string]any{"jti": ids.NewUUID().String(), "aud": address, "iss": client, "sub": client,
		"nbf": start.Unix(), "exp": start.Add(assertionLife).Unix()})
	if err != nil {
		return "", err
	}
	text := b64.EncodeToString(header) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPSS(rand.Reader, key, crypto.SHA256, sum[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	return text + "." + b64.EncodeToString(signature), err
}

// managedIdentity asks App Service (also Functions and Container Apps) or the metadata service of a machine.
func (c *Credential) managedIdentity(ctx context.Context) (tokencache.Token, error) {
	endpoint, secret := os.Getenv("IDENTITY_ENDPOINT"), os.Getenv("IDENTITY_HEADER")
	query, header := url.Values{"api-version": {"2019-08-01"}, "resource": {resource}}, http.Header{"X-Identity-Header": {secret}}
	if id := os.Getenv("AZURE_CLIENT_ID"); id != "" {
		query.Set("client_id", id)
	}
	onMachine := endpoint == "" && os.Getenv("MSI_ENDPOINT") == ""
	switch {
	case onMachine:
		host := os.Getenv("AZURE_POD_IDENTITY_AUTHORITY_HOST")
		endpoint = strings.Trim(cmp.Or(host, metadataService), "/") + "/metadata/identity/oauth2/token"
		query.Set("api-version", "2018-02-01")
		header = http.Header{"Metadata": {"true"}}
		if host == "" && !c.imds && choice() != "managedidentitycredential" {
			// Away from Azure nothing answers at this address: one short request without the header, which it refuses.
			pctx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			r, err := http.NewRequestWithContext(pctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
			if err != nil {
				return tokencache.Token{}, err
			}
			status, body, err := c.do(r, false)
			if err != nil || unreachable(status, body) {
				return tokencache.Token{}, unavailable(noIMDS)
			}
			c.imds = true
		}
	case secret == "" || os.Getenv("IDENTITY_SERVER_THUMBPRINT") != "" || endpoint == "":
		return tokencache.Token{}, unavailable(noIdentity + ". The Go server asks App Service, Container Apps and the metadata service of machines, " +
			"not Azure Arc, Cloud Shell, Azure ML and Service Fabric.")
	}
	asked := now()
	status, body, err := c.repeat(ctx, false, func(ctx context.Context) (*http.Request, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
		if err == nil {
			r.Header = header
		}
		return r, err
	})
	if err != nil {
		if onMachine {
			return tokencache.Token{}, unavailable(noIMDS)
		}
		return tokencache.Token{}, err
	}
	if t, ok := parse(body, asked); ok && status == http.StatusOK {
		return t, nil
	}
	answer, notJSON := pyjson.Loads(body)
	message := "Unexpected response \"" + pyval.Repr(answer) + "\""
	switch {
	case onMachine && status == http.StatusBadRequest:
		return tokencache.Token{}, unavailable(noIdentity + ". The requested identity has not been assigned to this resource. Error: " + message)
	case onMachine && (notJSON != nil || unreachable(status, body)):
		return tokencache.Token{}, unavailable(noIdentity + ".")
	}
	return tokencache.Token{}, fmt.Errorf("%s (status %d)", message, status)
}

// unreachable is the answer of Docker Desktop in place of the metadata service.
func unreachable(status int, body []byte) bool {
	return status == http.StatusForbidden && bytes.Contains(body, []byte("unreachable"))
}

var cliToken = regexp.MustCompile(`"accessToken": "(.*?)("|$)`)

func (c *Credential) azureCLI(ctx context.Context) (tokencache.Token, error) {
	path, err := exec.LookPath("az")
	if err != nil {
		return tokencache.Token{}, unavailable("Azure CLI not found on path")
	}
	ctx, cancel := context.WithTimeout(ctx, cliTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "account", "get-access-token", "--output", "json", "--resource", resource)
	var out, errOut bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = "/bin", append(os.Environ(), "AZURE_CORE_NO_COLOR=true"), &out, &errOut, time.Second
	asked := now()
	if err := cmd.Run(); err != nil {
		text := cliToken.ReplaceAllString(strings.TrimSpace(errOut.String()), "****")
		var exit *exec.ExitError
		switch {
		case !errors.As(err, &exit) || ctx.Err() != nil:
			text = "Failed to invoke the Azure CLI"
		case exit.ExitCode() == 127:
			text = "Azure CLI not found on path"
		case (strings.Contains(text, "az login") || strings.Contains(text, "az account set")) && !strings.Contains(text, "AADSTS"):
			text = "Please run 'az login' to set up an account"
		case text == "":
			text = "Failed to invoke Azure CLI"
		}
		return tokencache.Token{}, unavailable(text)
	}
	var t struct {
		AccessToken string      `json:"accessToken"`
		ExpiresOn   json.Number `json:"expires_on"`
		LocalTime   string      `json:"expiresOn"` // of an old version
	}
	if err := json.Unmarshal(out.Bytes(), &t); err == nil && t.AccessToken != "" {
		if on, err := t.ExpiresOn.Int64(); err == nil {
			return newToken(t.AccessToken, asked, time.Unix(on, 0), time.Time{}), nil
		}
		if on, err := time.ParseInLocation("2006-01-02 15:04:05.999999", t.LocalTime, time.Local); err == nil {
			return newToken(t.AccessToken, asked, on, time.Time{}), nil
		}
	}
	return tokencache.Token{}, unavailable("Unexpected output from Azure CLI: '" + cliToken.ReplaceAllString(out.String(), "****") + "'. \nTo mitigate this issue, " +
		"please refer to the troubleshooting guidelines here at https://aka.ms/azsdk/python/identity/azclicredential/troubleshoot.")
}

// parse reads a token; the times in an answer are numbers or texts.
func parse(body []byte, asked time.Time) (tokencache.Token, bool) {
	var t struct {
		AccessToken string      `json:"access_token"`
		ExpiresIn   json.Number `json:"expires_in"`
		ExpiresOn   json.Number `json:"expires_on"`
		RefreshIn   json.Number `json:"refresh_in"`
	}
	if err := json.Unmarshal(body, &t); err != nil || t.AccessToken == "" {
		return tokencache.Token{}, false
	}
	var expires, renew time.Time
	if on, err := t.ExpiresOn.Int64(); err == nil {
		expires = time.Unix(on, 0)
	} else if in, err := t.ExpiresIn.Int64(); err == nil {
		expires = asked.Add(time.Duration(in) * time.Second)
	} else {
		return tokencache.Token{}, false
	}
	if in, err := t.RefreshIn.Int64(); err == nil {
		renew = asked.Add(time.Duration(in) * time.Second)
	}
	return newToken(t.AccessToken, asked, expires, renew), true
}

// repeat sends a request again after a failed connection and a status that passes.
func (c *Credential) repeat(ctx context.Context, proxy bool, request func(context.Context) (*http.Request, error)) (status int, body []byte, err error) {
	for try := 1; ; try++ {
		rctx, cancel := context.WithTimeout(ctx, requestTimeout)
		r, rerr := request(rctx)
		if rerr != nil {
			cancel()
			return 0, nil, rerr
		}
		status, body, err = c.do(r, proxy)
		cancel()
		passes := err != nil || status == http.StatusNotFound || status == http.StatusGone || status == http.StatusTooManyRequests || status >= 500
		if !passes || try == tries {
			return status, body, err
		}
		if try > 1 {
			pause := firstPause
			if status == http.StatusGone {
				pause = firstPauseGone
			}
			if err := c.sleep(ctx, pause<<(try-2)); err != nil {
				return 0, nil, err
			}
		}
	}
}

func noProxy() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}

var direct = noProxy()

func (c *Credential) do(r *http.Request, proxy bool) (int, []byte, error) {
	client := http.Client{Transport: c.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.transport == nil && !proxy {
		client.Transport = direct
	}
	resp, err := client.Do(r)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, fmt.Errorf("no answer from %s: %w", r.URL.Host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return resp.StatusCode, body, err
}
