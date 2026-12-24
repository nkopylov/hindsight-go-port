// Package xaioauth is the provider "xai-oauth": xAI's API with the login of a SuperGrok subscription.
package xaioauth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	discoveryURL  = "https://auth.x.ai/.well-known/openid-configuration"
	deviceCodeURL = "https://auth.x.ai/oauth2/device/code"
	// minRefreshGap keeps a credential the API rejects right after it was issued from being refreshed in a loop.
	minRefreshGap = 30 * time.Second
	lockTimeout   = 20 * time.Second
	// LoginCommand signs in.
	LoginCommand = "hindsight-admin xai-oauth login"
)

// LoginRequiredError: only an interactive login helps.
type LoginRequiredError struct{ Msg string }

func (e *LoginRequiredError) Error() string   { return e.Msg }
func (e *LoginRequiredError) PyClass() string { return "XaiOAuthLoginRequiredError" }

func loginRequired(format string, args ...any) error {
	return &LoginRequiredError{Msg: fmt.Sprintf(format, args...) +
		" Run the xai-oauth login on the host that owns the token store: " + LoginCommand}
}

func discoveryError(format string, args ...any) error {
	return openaicompat.PyError("XaiOAuthDiscoveryError", fmt.Sprintf(format, args...))
}

func refreshError(format string, args ...any) error {
	return openaicompat.PyError("XaiOAuthRefreshError", fmt.Sprintf(format, args...))
}

func oauthError(format string, args ...any) error {
	return openaicompat.PyError("XaiOAuthError", fmt.Sprintf(format, args...))
}

// credential is the token store's content. expiresAt is nil when the store has none: such a token is due for a refresh.
type credential struct {
	accessToken, refreshToken string
	expiresAt                 *float64
	obtainedAt                float64
	scope, tokenEndpoint      string
}

func (c credential) secondsLeft(now float64) float64 {
	if c.expiresAt == nil {
		return 0
	}
	return *c.expiresAt - now
}

func unix(t time.Time) float64 { return float64(t.UnixMicro()) / 1e6 }

func number(v any) *float64 {
	var f float64
	switch x := v.(type) {
	case int64:
		f = float64(x)
	case float64:
		f = x
	case string:
		var err error
		if f, err = strconv.ParseFloat(pyfmt.Strip(x), 64); err != nil {
			return nil
		}
	default:
		return nil
	}
	return &f
}

// text is str(v or "").
func text(v any) string {
	if v == nil || v == false {
		return ""
	}
	return openaicompat.PyStr(v)
}

func readCredential(path string) (credential, error) {
	var c credential
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, loginRequired("No xai-oauth credential found at %s.", path)
	}
	var v any
	if err == nil {
		v, err = pyjson.Loads(data)
	}
	if err != nil {
		class := "JSONDecodeError"
		if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
			class = "OSError"
			if errors.Is(err, fs.ErrPermission) {
				class = "PermissionError"
			}
		}
		return c, loginRequired("The xai-oauth credential at %s is unreadable (%s).", path, class)
	}
	tokens := oauthstore.Get(v, "tokens")
	c = credential{accessToken: oauthstore.Str(tokens, "access_token"), refreshToken: oauthstore.Str(tokens, "refresh_token"),
		expiresAt: number(oauthstore.Get(v, "expires_at")), scope: text(oauthstore.Get(v, "scope")),
		tokenEndpoint: text(oauthstore.Get(v, "token_endpoint"))}
	if c.refreshToken == "" {
		return c, loginRequired("The xai-oauth credential at %s has no refresh_token.", path)
	}
	if at := number(oauthstore.Get(v, "obtained_at")); at != nil {
		c.obtainedAt = *at
	}
	return c, nil
}

func writeCredential(path string, c credential) error {
	var expiresAt any
	if c.expiresAt != nil {
		expiresAt = *c.expiresAt
	}
	return oauthstore.WriteJSON(path, ".xai_oauth.*.json.tmp", llm.Object("auth_mode", "xai-oauth-device-code",
		"tokens", llm.Object("access_token", c.accessToken, "refresh_token", c.refreshToken),
		"expires_at", expiresAt, "obtained_at", c.obtainedAt, "scope", c.scope, "token_endpoint", c.tokenEndpoint))
}

// quarantine removes rejected tokens from the store and records why, so that the next call asks for a login at once.
func quarantine(path, code string, now time.Time) error {
	current := oauthstore.Read(path)
	if current == nil {
		current = pyjson.NewOrderedMap()
	}
	current.Set("tokens", pyjson.NewOrderedMap())
	current.Set("expires_at", nil)
	current.Set("last_auth_error", llm.Object("code", code,
		"reason", "the token endpoint rejected the refresh_token twice", "at", unix(now)))
	return oauthstore.WriteJSON(path, ".xai_oauth.*.json.tmp", current)
}

// checkEndpoint refuses an endpoint off xAI's origin: the store keeps it, and every refresh sends the token there.
func checkEndpoint(raw, field string) (string, error) {
	u, err := url.Parse(raw)
	quoted, _ := pyfmt.Repr(raw)
	if err != nil || u.Scheme != "https" {
		return "", discoveryError("xAI OIDC discovery returned a non-HTTPS %s: %s", field, quoted)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", discoveryError("xAI OIDC discovery %s has no hostname: %s", field, quoted)
	}
	if host != "x.ai" && !strings.HasSuffix(host, ".x.ai") {
		return "", discoveryError("xAI OIDC discovery %s host '%s' is not on the xAI origin (expected x.ai or a *.x.ai subdomain)", field, host)
	}
	return raw, nil
}

func discover(ctx context.Context, hc *http.Client, timeout time.Duration) (tokenEndpoint, deviceEndpoint string, err error) {
	resp, err := oauthstore.Do(ctx, hc, http.MethodGet, discoveryURL, map[string]string{"Accept": "application/json"}, nil, timeout)
	if err != nil {
		return "", "", discoveryError("xAI OIDC discovery request failed: %s", llm.PyClassOf(err))
	}
	if resp.Status != 200 {
		return "", "", discoveryError("xAI OIDC discovery returned HTTP %d", resp.Status)
	}
	v, err := pyjson.LoadsString(resp.Body)
	if err != nil {
		return "", "", discoveryError("xAI OIDC discovery returned a non-JSON body")
	}
	if _, ok := v.(*pyjson.OrderedMap); !ok {
		return "", "", discoveryError("xAI OIDC discovery body was not a JSON object")
	}
	tokenEndpoint = pyfmt.Strip(text(oauthstore.Get(v, "token_endpoint")))
	if tokenEndpoint == "" {
		return "", "", discoveryError("xAI OIDC discovery body has no token_endpoint")
	}
	if tokenEndpoint, err = checkEndpoint(tokenEndpoint, "token_endpoint"); err != nil {
		return "", "", err
	}
	deviceEndpoint, err = checkEndpoint(cmp.Or(pyfmt.Strip(text(oauthstore.Get(v, "device_authorization_endpoint"))), deviceCodeURL),
		"device_authorization_endpoint")
	return tokenEndpoint, deviceEndpoint, err
}

var jsonAnswer = map[string]string{"Accept": "application/json"}

// auth reads the token store on every use, so that a login or another process's refresh is seen at once.
type auth struct {
	path, clientID string
	skew, timeout  float64
	clock          clock.Clock
	client         *http.Client
}

// tokenPath is the configured store, else ~/.hindsight/xai_oauth.json.
func tokenPath(configured string) (string, error) {
	if configured != "" {
		return oauthstore.ExpandUser(configured)
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".hindsight", "xai_oauth.json"), err
}

func newAuth(c *config.StaticConfig, clk clock.Clock) (*auth, error) {
	var configured string
	if c.XaiOauthTokenPath != nil {
		configured = *c.XaiOauthTokenPath
	}
	path, err := tokenPath(configured)
	return &auth{path: path, clientID: c.XaiOauthClientID, skew: c.XaiOauthRefreshSkewSeconds, timeout: c.XaiOauthRefreshTimeoutSeconds,
		clock: clk, client: oauthstore.Client(seconds(c.XaiOauthRefreshTimeoutSeconds))}, err
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// token is an access token good for at least ttl seconds.
func (a *auth) token(ctx context.Context, ttl float64) (string, error) {
	c, err := readCredential(a.path)
	if err != nil {
		return "", err
	}
	if c.accessToken != "" && c.secondsLeft(unix(a.clock.Now())) > ttl {
		return c.accessToken, nil
	}
	return a.refresh(ctx, "proactive (token inside the refresh window)", ttl, "")
}

// refresh exchanges the refresh token, one caller at a time across every process that shares the store. A token
// that a sibling's refresh left there spares the request: one good for ttl, or any but rejected.
func (a *auth) refresh(ctx context.Context, reason string, ttl float64, rejected string) (token string, err error) {
	type outcome struct{ token string }
	done := make(chan outcome, 1)
	err = oauthstore.Detached(ctx, func(ctx context.Context) error {
		release, err := oauthstore.Lock(ctx, a.path, max(lockTimeout, seconds(a.timeout)), "xai-oauth token store")
		if err != nil {
			return err
		}
		defer release()
		c, err := readCredential(a.path)
		if err != nil {
			return err
		}
		now := unix(a.clock.Now())
		if c.accessToken != "" && (rejected == "" && c.secondsLeft(now) > ttl || rejected != "" && c.accessToken != rejected) {
			done <- outcome{c.accessToken}
			return nil
		}
		if gap := now - c.obtainedAt; gap < minRefreshGap.Seconds() {
			return refreshError("xai-oauth refused to refresh again %.1fs after the stored credential was obtained "+
				"(minimum gap %.0fs). The upstream is rejecting a token that was just issued.", gap, minRefreshGap.Seconds())
		}
		t, err := a.exchange(ctx, c, reason)
		done <- outcome{t}
		return err
	})
	if err != nil {
		return "", err
	}
	return (<-done).token, nil
}

func (a *auth) exchange(ctx context.Context, c credential, reason string) (string, error) {
	timeout := seconds(a.timeout)
	endpoint, err := c.tokenEndpoint, error(nil)
	if endpoint != "" {
		endpoint, err = checkEndpoint(endpoint, "token_endpoint")
	} else {
		endpoint, _, err = discover(ctx, a.client, timeout)
	}
	if err != nil {
		return "", err
	}
	slog.InfoContext(ctx, "Refreshing the xai-oauth access token ("+reason+")")
	status := 0
	for attempt := 1; attempt <= 2; attempt++ {
		resp, err := oauthstore.PostForm(ctx, a.client, endpoint, jsonAnswer, [][2]string{{"grant_type", "refresh_token"},
			{"client_id", a.clientID}, {"refresh_token", c.refreshToken}}, timeout)
		if err != nil {
			return "", refreshError("xai-oauth refresh network error: %s", llm.PyClassOf(err))
		}
		if status = resp.Status; status == 200 {
			return a.store(c, resp.Body)
		}
		if status != 400 && status != 401 {
			return "", refreshError("xai-oauth refresh failed with HTTP %d", status)
		}
		slog.WarnContext(ctx, fmt.Sprintf("xai-oauth refresh rejected with HTTP %d (attempt %d/2)", status, attempt))
	}
	// Another writer may have spent this refresh token first, on a filesystem where the lock does not hold.
	if now, err := readCredential(a.path); err == nil && now.refreshToken != c.refreshToken && now.accessToken != "" {
		slog.InfoContext(ctx, "xai-oauth refresh rejection ignored: the store already holds a different grant")
		return now.accessToken, nil
	}
	if err := quarantine(a.path, fmt.Sprintf("refresh_rejected_%d", status), a.clock.Now()); err != nil {
		return "", err
	}
	return "", loginRequired("The xAI token endpoint rejected the stored grant (HTTP %d).", status)
}

func (a *auth) store(c credential, body string) (string, error) {
	v, err := pyjson.LoadsString(body)
	if err != nil {
		return "", refreshError("xai-oauth refresh returned a non-JSON body")
	}
	if _, ok := v.(*pyjson.OrderedMap); !ok {
		return "", refreshError("xai-oauth refresh body was not a JSON object")
	}
	token := text(oauthstore.Get(v, "access_token"))
	if token == "" {
		return "", refreshError("xai-oauth refresh returned no access_token")
	}
	c.grant(v, token, unix(a.clock.Now()))
	if err := writeCredential(a.path, c); err != nil {
		return "", err
	}
	slog.Info("xai-oauth access token refreshed (scope=" + c.scope + ")")
	return token, nil
}

// grant takes over a token answer.
func (c *credential) grant(answer any, token string, now float64) {
	c.accessToken = token
	c.refreshToken = cmp.Or(text(oauthstore.Get(answer, "refresh_token")), c.refreshToken)
	c.expiresAt = nil
	if in := number(oauthstore.Get(answer, "expires_in")); in != nil {
		at := now + *in
		c.expiresAt = &at
	}
	c.obtainedAt = now
	c.scope = cmp.Or(text(oauthstore.Get(answer, "scope")), c.scope)
}

// Login runs the device-code login and writes the token store: path, else the configured one. say prints a line for the user; a nil rt is the network.
func Login(ctx context.Context, c *config.StaticConfig, path string, clk clock.Clock, rt http.RoundTripper, say func(string)) error {
	a, err := newAuth(c, clk)
	if err != nil {
		return err
	}
	if path != "" {
		a.path = path
	}
	timeout := seconds(max(20, a.timeout))
	hc := oauthstore.Client(timeout)
	if rt != nil {
		hc.Transport = rt
	}
	tokenEndpoint, deviceEndpoint, err := discover(ctx, hc, timeout)
	if err != nil {
		return err
	}
	device, err := requestDeviceCode(ctx, hc, deviceEndpoint, a.clientID, c.XaiOauthScope, timeout)
	if err != nil {
		return err
	}
	say("")
	say("To authorize Hindsight against your SuperGrok subscription:")
	say("  1. Open: " + cmp.Or(text(oauthstore.Get(device, "verification_uri_complete")), text(oauthstore.Get(device, "verification_uri"))))
	say("  2. If prompted, enter code: " + text(oauthstore.Get(device, "user_code")))
	say("Waiting for approval...")
	answer, err := pollDeviceToken(ctx, hc, tokenEndpoint, a.clientID, device, timeout, llm.Sleep)
	if err != nil {
		return err
	}
	cred := credential{scope: c.XaiOauthScope, tokenEndpoint: tokenEndpoint}
	cred.grant(answer, text(oauthstore.Get(answer, "access_token")), unix(clk.Now()))
	release, err := oauthstore.Lock(ctx, a.path, lockTimeout, "xai-oauth token store")
	if err != nil {
		return err
	}
	defer release()
	if err := writeCredential(a.path, cred); err != nil {
		return err
	}
	say("Stored the xai-oauth credential at " + a.path)
	return nil
}

func requestDeviceCode(ctx context.Context, hc *http.Client, endpoint, clientID, scope string, timeout time.Duration) (*pyjson.OrderedMap, error) {
	resp, err := oauthstore.PostForm(ctx, hc, endpoint, jsonAnswer, [][2]string{{"client_id", clientID}, {"scope", scope}}, timeout)
	if err != nil {
		return nil, err
	}
	if resp.Status != 200 {
		return nil, oauthError("xAI device-code request failed with HTTP %d", resp.Status)
	}
	v, err := pyjson.LoadsString(resp.Body)
	if err != nil {
		return nil, oauthError("xAI device-code response was not JSON")
	}
	device, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, oauthError("xAI device-code response was not a JSON object")
	}
	var missing []string
	for _, key := range []string{"device_code", "user_code", "verification_uri", "expires_in"} {
		if _, ok := device.Get(key); !ok {
			missing = append(missing, key)
		}
	}
	if missing != nil {
		return nil, oauthError("xAI device-code response is missing fields: %s", strings.Join(missing, ", "))
	}
	return device, nil
}

// pollDeviceToken asks for the token until the user approves or the code expires (RFC 8628 section 3.5).
func pollDeviceToken(ctx context.Context, hc *http.Client, endpoint, clientID string, device *pyjson.OrderedMap, timeout time.Duration,
	sleep func(context.Context, time.Duration) error) (any, error) {
	whole := func(key string, fallback int64) time.Duration {
		n := number(oauthstore.Get(device, key))
		if n == nil || *n == 0 {
			return time.Duration(fallback) * time.Second
		}
		return time.Duration(max(1, int64(*n))) * time.Second
	}
	lifetime, interval := whole("expires_in", 1), whole("interval", 5)
	form := [][2]string{{"grant_type", "urn:ietf:params:oauth:grant-type:device_code"}, {"client_id", clientID},
		{"device_code", text(oauthstore.Get(device, "device_code"))}}
	for start := clock.MonoNow(); clock.Since(start) < lifetime; {
		resp, err := oauthstore.PostForm(ctx, hc, endpoint, jsonAnswer, form, timeout)
		if err != nil {
			return nil, err
		}
		v, err := pyjson.LoadsString(resp.Body)
		if err != nil {
			return nil, oauthError("xAI device-code polling returned a non-JSON HTTP %d body", resp.Status)
		}
		if resp.Status == 200 {
			for _, key := range []string{"access_token", "refresh_token"} {
				if text(oauthstore.Get(v, key)) == "" {
					return nil, oauthError("xAI device-code token response carried no %s", key)
				}
			}
			return v, nil
		}
		switch code := text(oauthstore.Get(v, "error")); code {
		case "authorization_pending":
		case "slow_down":
			interval += 5 * time.Second
		case "expired_token":
			return nil, oauthError("The xAI device code expired before it was approved. Start the login again.")
		default:
			return nil, oauthError("xAI device-code polling failed with error %s", cmp.Or(code, "unknown"))
		}
		if err := sleep(ctx, interval); err != nil {
			return nil, err
		}
	}
	return nil, oauthError("Timed out waiting for xAI device-code approval.")
}
