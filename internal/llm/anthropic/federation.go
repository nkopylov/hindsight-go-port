package anthropic

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokencache"
)

const (
	envFederationRule = "ANTHROPIC_FEDERATION_RULE_ID"

	oauthBeta        = "oauth-2025-04-20"
	exchangeBeta     = oauthBeta + ",oidc-federation-2026-04-01"
	exchangeAgent    = "anthropic-python/0.99.0"
	exchangeTimeout  = 30 * time.Second
	maxAssertion     = 16 * 1024
	maxTokenResponse = 1 << 20
	maxErrorText     = 256

	refreshEarly = 120 * time.Second // a failure is only logged
	refreshNow   = 30 * time.Second
	refreshPause = 5 * time.Second // after such a failure
)

// identityError is why there is no access token.
type identityError struct {
	class  string
	msg    string
	status int
	cause  error
}

func (e *identityError) Error() string   { return e.msg }
func (e *identityError) PyClass() string { return e.class }
func (e *identityError) StatusCode() int { return e.status }
func (e *identityError) Cause() error    { return e.cause }

type federationRequest struct {
	GrantType        string `json:"grant_type"`
	Assertion        string `json:"assertion"`
	FederationRuleID string `json:"federation_rule_id"`
	OrganizationID   string `json:"organization_id"`
	ServiceAccountID string `json:"service_account_id,omitempty"`
	WorkspaceID      string `json:"workspace_id,omitempty"`
}

type federationSettings struct {
	url       string
	request   federationRequest
	tokenFile string // read for each exchange; else request.Assertion is the token
}

// federations has one entry for each settings: an identity token can be good for one exchange only,
// so the providers of the operations share the access token.
var federations sync.Map

// federation trades the identity token of the platform for access tokens (Workload Identity Federation).
type federation struct {
	federationSettings
	client *http.Client
	tokens tokencache.Cache
}

// newFederation reads the ANTHROPIC_ variables of the federation; base is the address of the API.
func newFederation(base string) (*federation, error) {
	f := federationSettings{url: strings.TrimRight(base, "/") + "/v1/oauth/token", tokenFile: os.Getenv("ANTHROPIC_IDENTITY_TOKEN_FILE"),
		request: federationRequest{GrantType: "urn:ietf:params:oauth:grant-type:jwt-bearer", FederationRuleID: os.Getenv(envFederationRule),
			OrganizationID: os.Getenv("ANTHROPIC_ORGANIZATION_ID"), ServiceAccountID: os.Getenv("ANTHROPIC_SERVICE_ACCOUNT_ID"),
			WorkspaceID: os.Getenv("ANTHROPIC_WORKSPACE_ID"), Assertion: os.Getenv("ANTHROPIC_IDENTITY_TOKEN")}}
	for _, name := range []string{"ANTHROPIC_PROFILE", "ANTHROPIC_CONFIG_DIR"} {
		if os.Getenv(name) != "" {
			return nil, fmt.Errorf("%s is not supported: configure %s with the variables of the federation alone", name, envFederationRule)
		}
	}
	if f.request.OrganizationID == "" {
		return nil, fmt.Errorf("ANTHROPIC_ORGANIZATION_ID is required with %s", envFederationRule)
	}
	if f.tokenFile == "" && f.request.Assertion == "" {
		return nil, fmt.Errorf("ANTHROPIC_IDENTITY_TOKEN_FILE or ANTHROPIC_IDENTITY_TOKEN is required with %s", envFederationRule)
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname())) {
		return nil, errors.New("base_url must use https (got " + pyval.Repr(strings.TrimRight(base, "/")) + "); the token-exchange endpoint " +
			"carries secret material and cannot be used over cleartext HTTP.")
	}
	own := &federation{federationSettings: f, client: &http.Client{Timeout: exchangeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	own.tokens.Fetch, own.tokens.Pause = own.fetch, refreshPause
	shared, _ := federations.LoadOrStore(f, own)
	return shared.(*federation), nil
}

// authorize puts an access token on a request that carries no credentials yet.
func (f *federation) authorize(r *http.Request) error {
	if f == nil || r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
		return nil
	}
	token, err := f.tokens.Get(r.Context())
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	var flags []string
	for flag := range strings.SplitSeq(r.Header.Get("anthropic-beta"), ",") {
		if flag = strings.TrimSpace(flag); flag != "" {
			flags = append(flags, flag)
		}
	}
	if !slices.Contains(flags, oauthBeta) {
		r.Header.Set("anthropic-beta", strings.Join(append(flags, oauthBeta), ", "))
	}
	return nil
}

func (f *federation) fetch(ctx context.Context) (tokencache.Token, error) {
	token, life, err := f.exchange(ctx)
	var ie *identityError
	if errors.As(err, &ie) && ie.status == http.StatusUnauthorized {
		token, life, err = f.exchange(ctx)
	}
	end := clock.Real{}.Now().Add(life)
	return tokencache.Token{Value: token, Renew: end.Add(-refreshEarly), Expires: end.Add(-refreshNow)}, err
}

func (f *federation) assertion() (string, error) {
	if f.tokenFile == "" {
		return f.request.Assertion, nil
	}
	fail := func(format string, args ...any) (string, error) {
		return "", &identityError{class: "AnthropicError", msg: fmt.Sprintf(format, args...)}
	}
	data, err := os.ReadFile(f.tokenFile)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fail("Identity token file not found at %s.", f.tokenFile)
	case err != nil:
		return fail("Identity token file at %s could not be read: %v", f.tokenFile, err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return fail("Identity token file at %s is empty. If this is a Kubernetes projected service-account token, check the "+
			"volume mount and the serviceAccountToken projection audience.", f.tokenFile)
	}
	return token, nil
}

// exchange asks for one access token and how long it lives.
func (f *federation) exchange(ctx context.Context) (string, time.Duration, error) {
	const class = "WorkloadIdentityError"
	req := f.request
	var err error
	if req.Assertion, err = f.assertion(); err != nil {
		return "", 0, err
	}
	if n := len(req.Assertion); n > maxAssertion {
		return "", 0, &identityError{class: class, msg: fmt.Sprintf("Identity token assertion is %d bytes, which exceeds the %d-byte limit. "+
			"This is almost certainly not a JWT — check that the identity-token path points at the projected token, not a key or cert.", n, maxAssertion)}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", 0, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, f.url, bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	hr.Header.Set("Accept", "*/*")
	hr.Header.Set("anthropic-beta", exchangeBeta)
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("User-Agent", exchangeAgent)
	resp, err := f.client.Do(hr)
	var data []byte
	if err == nil {
		data, err = io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse+1))
		_ = resp.Body.Close()
	}
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", 0, &identityError{class: class, msg: fmt.Sprintf("Failed to reach token endpoint %s: %v", f.url, err), cause: failure(nil, nil, err)}
	}
	fail := func(format string, args ...any) (string, time.Duration, error) {
		msg := fmt.Sprintf(format, args...)
		if id := resp.Header.Get("Request-Id"); id != "" {
			msg += " [request_id=" + id + "]"
		}
		return "", 0, &identityError{class: class, msg: msg, status: resp.StatusCode}
	}
	if len(data) > maxTokenResponse {
		return fail("Token endpoint response body exceeds %d bytes; refusing to parse.", maxTokenResponse)
	}
	answer, notJSON := pyjson.Loads(data)
	if resp.StatusCode >= 400 {
		if notJSON != nil {
			answer = string(data)
		}
		hint := ""
		if resp.StatusCode == http.StatusUnauthorized {
			hint = " Ensure your federation rule matches your identity token. "
			if req.WorkspaceID == "" {
				hint += "If your federation rule is scoped to multiple workspaces, set the ANTHROPIC_WORKSPACE_ID environment variable, " +
					"the 'workspace_id' config key, or the workspace_id= argument. "
			}
			hint += "View your authentication events in the Workload identity page of Claude Console for more details."
		}
		return fail("Token exchange failed (HTTP %d): %s%s", resp.StatusCode, openaicompat.PyStr(redact(answer)), hint)
	}
	if notJSON != nil {
		return fail("Token endpoint returned non-JSON response (status %d): %s", resp.StatusCode, openaicompat.PyStr(redact(string(data))))
	}
	if kind := get(answer, "token_type"); kind != nil && !strings.EqualFold(openaicompat.PyStr(kind), "bearer") {
		return fail("Token endpoint returned unsupported token_type %s (expected 'Bearer').", pyval.Repr(kind))
	}
	token, _ := get(answer, "access_token").(string)
	life := json.Number(openaicompat.PyStr(get(answer, "expires_in")))
	secs, err := life.Float64()
	if token == "" || err != nil {
		return fail("Token endpoint response missing required fields (access_token / expires_in).")
	}
	return token, time.Duration(secs) * time.Second, nil
}

// redact keeps of an answer what cannot hold the identity token.
func redact(answer any) any {
	switch a := answer.(type) {
	case string:
		if r := []rune(a); len(r) > maxErrorText {
			return fmt.Sprintf("%s... <%d more chars>", string(r[:maxErrorText]), len(r)-maxErrorText)
		}
		return a
	case *pyjson.OrderedMap:
		kept := pyjson.NewOrderedMap()
		for _, key := range []string{"error", "error_description", "error_uri"} {
			if v, ok := a.Get(key); ok {
				kept.Set(key, v)
			}
		}
		return kept
	}
	return nil
}

func apiBase(configured string) string {
	return cmp.Or(configured, os.Getenv("ANTHROPIC_BASE_URL"), defaultBaseURL)
}
