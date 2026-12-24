package filestore

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

const (
	azureVersion     = "2023-11-03"
	azureDeletes     = 256 // in one batch
	azureKeyFor      = 12 * time.Hour
	azureRenewBefore = 5 * time.Minute
)

// Azure is a container of block blobs in Azure Blob Storage.
type Azure struct {
	Bucket
	account   string
	accountAt string // URL of the account
	encrypted bool   // with a key of the operator, which every request needs

	// What signs the requests, one of them or none.
	key    []byte
	sas    url.Values
	bearer func(ctx context.Context) (string, error)
}

func (a *Azure) sign(ctx context.Context, r *http.Request, _ []byte) error {
	r.Header.Set("Date", clock.Real{}.Now().UTC().Format(http.TimeFormat))
	r.Header.Set("X-Ms-Version", azureVersion)
	switch {
	case a.key != nil:
		r.Header.Set("Authorization", a.sharedKey(r))
	case a.sas != nil:
		if r.URL.RawQuery != "" {
			r.URL.RawQuery += "&"
		}
		r.URL.RawQuery += a.sas.Encode()
	case a.bearer != nil:
		token, err := a.bearer(ctx)
		if err != nil {
			return err
		}
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return nil
}

func (a *Azure) mac(key []byte, lines ...string) string {
	h := hmac.New(sha256.New, key)
	_, _ = io.WriteString(h, strings.Join(lines, "\n"))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// sharedKey is the Authorization header of a request.
func (a *Azure) sharedKey(r *http.Request) string {
	length := ""
	if r.ContentLength > 0 {
		length = strconv.FormatInt(r.ContentLength, 10)
	}
	h := r.Header
	lines := []string{r.Method, h.Get("Content-Encoding"), h.Get("Content-Language"), length, h.Get("Content-Md5"), h.Get("Content-Type"),
		h.Get("Date"), h.Get("If-Modified-Since"), h.Get("If-Match"), h.Get("If-None-Match"), h.Get("If-Unmodified-Since"), h.Get("Range")}
	var own []string
	for name := range h {
		if name = strings.ToLower(name); strings.HasPrefix(name, "x-ms-") {
			own = append(own, name+":"+h.Get(name))
		}
	}
	slices.Sort(own)
	lines = append(append(lines, own...), "/"+a.account+r.URL.EscapedPath())
	query := r.URL.Query()
	names := make([]string, 0, len(query))
	for name := range query {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		slices.Sort(query[name])
		lines = append(lines, strings.ToLower(name)+":"+strings.Join(query[name], ","))
	}
	return "SharedKey " + a.account + ":" + a.mac(a.key, lines...)
}

func (a *Azure) multipart(ctx context.Context, key string, part *bytes.Buffer, r io.Reader, size int64) error {
	list := struct {
		XMLName     xml.Name `xml:"BlockList"`
		Uncommitted []string
	}{}
	if err := parts(part, r, size, func(_ int, data []byte) error {
		var random [16]byte
		_, _ = rand.Read(random[:])
		id := base64.StdEncoding.EncodeToString([]byte(hex.EncodeToString(random[:]))) // all ids of a blob are of one length
		list.Uncommitted = append(list.Uncommitted, id)
		_, _, err := a.object(ctx, key, &request{method: http.MethodPut, header: a.read, body: data,
			query: url.Values{"comp": {"block"}, "blockid": {id}}})
		return err
	}); err != nil {
		return err
	}
	body, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	_, _, err = a.object(ctx, key, &request{method: http.MethodPut, header: a.read, query: url.Values{"comp": {"blocklist"}},
		body: append([]byte(xml.Header), body...)})
	return err
}

func (a *Azure) list(ctx context.Context, prefix, after string) (paths []string, next string, err error) {
	query := url.Values{"restype": {"container"}, "comp": {"list"}, "prefix": {prefix}}
	if after != "" {
		query.Set("marker", after)
	}
	_, body, err := a.send(ctx, &request{method: http.MethodGet, query: query})
	if err != nil {
		return nil, "", a.generic("Error performing list request", err)
	}
	var page struct {
		XMLName    xml.Name `xml:"EnumerationResults"`
		Blobs      struct{ Blob []struct{ Name string } }
		NextMarker string
	}
	if err := a.parseXML("list", body, &page); err != nil {
		return nil, "", err
	}
	for _, b := range page.Blobs.Blob {
		paths = append(paths, b.Name)
	}
	return paths, page.NextMarker, nil
}

func (a *Azure) deleteAll(ctx context.Context, paths []string) error {
	for batch := range slices.Chunk(paths, azureDeletes) {
		if err := a.deleteBatch(ctx, batch); err != nil {
			return err
		}
	}
	return nil
}

// deleteBatch sends one request that holds a signed request for each blob.
func (a *Azure) deleteBatch(ctx context.Context, paths []string) error {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for i, p := range paths {
		part, err := w.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/http"}, "Content-Transfer-Encoding": {"binary"},
			"Content-Id": {strconv.Itoa(i)}})
		if err != nil {
			return err
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodDelete, a.url(p, nil), nil)
		if err != nil {
			return err
		}
		if err := a.sign(ctx, r, nil); err != nil {
			return a.generic("", err)
		}
		r.Header.Set("Content-Length", "0")
		_, _ = fmt.Fprintf(part, "DELETE %s HTTP/1.1\r\n", r.URL.RequestURI())
		_ = r.Header.Write(part)
		_, _ = io.WriteString(part, "\r\n")
	}
	if err := w.Close(); err != nil {
		return err
	}
	const what = "Error performing bulk delete request"
	resp, answer, err := a.send(ctx, &request{method: http.MethodPost, body: body.Bytes(), query: url.Values{"restype": {"container"}, "comp": {"batch"}},
		header: http.Header{"Content-Type": {"multipart/mixed; boundary=" + w.Boundary()}}})
	if err != nil {
		return a.generic(what, err)
	}
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return a.generic(what, err)
	}
	answers := 0
	for parts := multipart.NewReader(bytes.NewReader(answer), params["boundary"]); ; answers++ {
		part, err := parts.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return a.generic(what, err)
		}
		one, err := http.ReadResponse(bufio.NewReader(part), nil)
		if err != nil {
			return a.generic(what, err)
		}
		_ = one.Body.Close()
		if one.StatusCode/100 != 2 && one.StatusCode != http.StatusNotFound {
			name := strings.Join(paths, ",")
			if i, err := strconv.Atoi(part.Header.Get("Content-Id")); err == nil && i >= 0 && i < len(paths) {
				name = paths[i]
			}
			_, reason, _ := strings.Cut(one.Status, " ")
			return a.generic("", &BucketError{Status: one.StatusCode,
				msg: fmt.Sprintf("Bulk delete request failed for key %s: %s (code: %d)", name, reason, one.StatusCode)})
		}
	}
	if answers != len(paths) {
		return a.generic(what, fmt.Errorf("%d answers for %d files", answers, len(paths)))
	}
	return nil
}

// DownloadURL is an address with a shared access signature.
func (a *Azure) DownloadURL(ctx context.Context, key string) (string, error) {
	path, err := objectPath(key)
	if err != nil {
		return "", err
	}
	now := clock.Real{}.Now()
	switch {
	case a.encrypted:
		return "", &BucketError{msg: "Operation not supported: Azure signed URLs cannot be used with customer-provided keys because CPK values must be supplied as request headers"}
	case a.key != nil:
		return a.signedURL(path, now, a.key, nil), nil
	case a.sas != nil:
		return "", a.generic("", errors.New("Generating SAS keys with SAS tokens auth is not supported")) //nolint:staticcheck // obstore's text
	case a.bearer == nil:
		return "", a.generic("", errors.New("Generating SAS keys while skipping signatures is not supported")) //nolint:staticcheck // obstore's text
	}
	body, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"KeyInfo"`
		Start   string
		Expiry  string
	}{Start: now.UTC().Format(time.RFC3339), Expiry: now.Add(azureKeyFor).UTC().Format(time.RFC3339)})
	if err != nil {
		return "", err
	}
	_, answer, err := a.send(ctx, &request{method: http.MethodPost, base: a.accountAt, body: append([]byte(xml.Header), body...),
		query: url.Values{"restype": {"service"}, "comp": {"userdelegationkey"}}})
	if err != nil {
		return "", a.generic("Error requesting user delegation key", err)
	}
	var user delegationKey
	if err := a.parseXML("user delegation key", answer, &user); err != nil {
		return "", err
	}
	return a.signedURL(path, now, user.Value, &user), nil
}

// delegationKey is a key Azure gives to an identity, to sign addresses with.
type delegationKey struct {
	XMLName       xml.Name `xml:"UserDelegationKey"`
	SignedOid     string
	SignedTid     string
	SignedStart   string
	SignedExpiry  string
	SignedService string
	SignedVersion string
	Value         base64Bytes
}

type base64Bytes []byte

func (b *base64Bytes) UnmarshalText(text []byte) (err error) {
	*b, err = base64.StdEncoding.DecodeString(string(text))
	return err
}

// signedURL lets who has it read one blob. user is nil for the key of the account.
func (a *Azure) signedURL(path string, now time.Time, key []byte, user *delegationKey) string {
	start, end := now.UTC().Format(time.RFC3339), now.Add(downloadURLFor).UTC().Format(time.RFC3339)
	query := url.Values{"sp": {"r"}, "st": {start}, "se": {end}, "sv": {azureVersion}, "sr": {"b"}}
	lines := []string{"r", start, end, "/blob/" + a.account + "/" + a.name + "/" + path}
	if user == nil {
		lines = append(lines, "") // no stored policy
	} else {
		for _, p := range [][2]string{{"skoid", user.SignedOid}, {"sktid", user.SignedTid}, {"skt", user.SignedStart}, {"ske", user.SignedExpiry},
			{"sks", user.SignedService}, {"skv", user.SignedVersion}} {
			query.Set(p[0], p[1])
			lines = append(lines, p[1])
		}
		lines = append(lines, "", "", "") // other users and a correlation id
	}
	// No IP range, protocol, snapshot, encryption scope and response headers.
	lines = append(lines, "", "", azureVersion, "b", "", "", "", "", "", "", "")
	query.Set("sig", a.mac(key, lines...))
	return a.url(path, query)
}

// tokens asks for a token when the last one is about to end.
func (a *Azure) tokens(ask func() (*request, error)) func(context.Context) (string, error) {
	var mu sync.Mutex
	var token string
	var until time.Time
	return func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if token != "" && (clock.Real{}).Now().Add(azureRenewBefore).Before(until) {
			return token, nil
		}
		const what = "Error performing token request"
		q, err := ask()
		if err != nil {
			return "", a.generic(what, err)
		}
		q.unsigned = true
		_, body, err := a.send(ctx, q)
		if err != nil {
			return "", a.generic(what, err)
		}
		var t struct {
			AccessToken string      `json:"access_token"`
			ExpiresIn   json.Number `json:"expires_in"`
			ExpiresOn   json.Number `json:"expires_on"` // of a managed identity
		}
		if err := json.Unmarshal(body, &t); err != nil || t.AccessToken == "" {
			return "", a.generic(what, fmt.Errorf("the answer holds no token (%w)", cmp.Or(err, errors.New("access_token is empty"))))
		}
		token = t.AccessToken
		if on, err := t.ExpiresOn.Int64(); err == nil {
			until = time.Unix(on, 0)
		} else {
			in, _ := t.ExpiresIn.Int64()
			until = clock.Real{}.Now().Add(time.Duration(in) * time.Second)
		}
		return token, nil
	}
}

const azureScope = "https://storage.azure.com"

// login gets a token from Entra ID for a client with a secret or, with file, for a workload identity.
func (a *Azure) login(authority, tenant, client, secret, file string) func(context.Context) (string, error) {
	return a.tokens(func() (*request, error) {
		form := url.Values{"client_id": {client}, "scope": {azureScope + "/.default"}, "grant_type": {"client_credentials"}}
		if file == "" {
			form.Set("client_secret", secret)
		} else {
			assertion, err := os.ReadFile(file) // Kubernetes replaces it
			if err != nil {
				return nil, err
			}
			form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer")
			form.Set("client_assertion", strings.TrimSpace(string(assertion)))
		}
		return &request{method: http.MethodPost, base: strings.TrimRight(authority, "/") + "/" + tenant + "/oauth2/v2.0/token", body: []byte(form.Encode()),
			header: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}}, nil
	})
}

// managedIdentity gets a token from the machine. id is the parameter that chooses one of its identities.
func (a *Azure) managedIdentity(endpoint, header, id, idValue string) func(context.Context) (string, error) {
	return a.tokens(func() (*request, error) {
		q := &request{method: http.MethodGet, base: endpoint, query: url.Values{"api-version": {"2019-08-01"}, "resource": {azureScope}},
			header: http.Header{"Metadata": {"true"}}}
		if idValue != "" {
			q.query.Set(id, idValue)
		}
		if header != "" {
			q.header.Set("X-Identity-Header", header)
		}
		return q, nil
	})
}
