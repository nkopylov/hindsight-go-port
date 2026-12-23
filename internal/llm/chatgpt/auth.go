// Package chatgpt is the login of the provider "chatgpt": "Sign in with ChatGPT", whose token pays for the
// Responses API with the user's ChatGPT plan. openaicompat.NewChatGPT sends the requests.
package chatgpt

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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	issuer       = "https://auth.openai.com"
	authorizeURL = issuer + "/api/accounts/authorize"
	tokenURL     = issuer + "/api/accounts/oauth/token"
	discoveryURL = issuer + "/.well-known/openid-configuration"
	resource     = "https://api.openai.com/v1"

	// planScope allows inference on the user's plan; a sign-in without it means the user declined.
	planScope      = "chatgpt.tokens.use.direct"
	requestedScope = "openid profile email offline_access resource.invoke " + planScope

	// dynamicClientID starts a first registration, which issues the client id that every later request uses.
	dynamicClientID = "dynamic_agent_client"
	agentName       = "Hindsight"

	credentialFile = "credentials.json"
	hostIDFile     = "host_id"
	loginCommand   = "hindsight-admin chatgpt login"

	refreshSkew = 300
	lockTimeout = 30 * time.Second
	httpTimeout = 30 * time.Second
	lockLabel   = "chatgpt credential store"
)

var terminalCodes = []string{"invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired",
	"refresh_token_invalidated", "refresh_token_reused", "invalid_client"}

func authError(format string, args ...any) error {
	return openaicompat.PyError("ChatGPTAuthError", fmt.Sprintf(format, args...))
}

// LoginRequiredError: only a new sign-in helps.
type LoginRequiredError struct{ Msg string }

func (e *LoginRequiredError) Error() string   { return e.Msg }
func (e *LoginRequiredError) PyClass() string { return "ChatGPTLoginRequiredError" }

func loginRequired(format string, args ...any) error {
	return &LoginRequiredError{Msg: fmt.Sprintf(format, args...)}
}

// credential is the content of credentials.json; a zero field is not in the file.
type credential struct {
	email, issuer, subject, clientID, hostID string
	idToken, accessToken, refreshToken       string
	tokenType                                string
	expiresIn, earliestRefreshAt             *float64
	scopes                                   []string
	savedAt, lastAuthError                   string
}

func (c credential) hasPlanScope() bool { return slices.Contains(c.scopes, planScope) }
func (c credential) active() bool       { return c.clientID != "" && c.refreshToken != "" }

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

func (c *credential) fields() []struct {
	key  string
	text *string
	num  **float64
} {
	return []struct {
		key  string
		text *string
		num  **float64
	}{
		{"email", &c.email, nil}, {"issuer", &c.issuer, nil}, {"subject", &c.subject, nil}, {"client_id", &c.clientID, nil},
		{"ext_agent_host_id", &c.hostID, nil}, {"id_token", &c.idToken, nil}, {"access_token", &c.accessToken, nil},
		{"refresh_token", &c.refreshToken, nil}, {"token_type", &c.tokenType, nil}, {"expires_in", nil, &c.expiresIn},
		{"earliest_refresh_at", nil, &c.earliestRefreshAt}, {"scopes", nil, nil}, {"saved_at", &c.savedAt, nil},
		{"last_auth_error", &c.lastAuthError, nil},
	}
}

// parseCredential refuses a field of the wrong type, except those that a login can do without.
func parseCredential(v any) (c credential, ok bool) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return c, false
	}
	for _, f := range c.fields() {
		value, present := m.Get(f.key)
		switch {
		case f.num != nil:
			*f.num = number(value)
		case f.text != nil:
			s, isText := value.(string)
			if value != nil && !isText && f.key != "token_type" {
				return c, false
			}
			*f.text = s
		case present:
			list, isList := value.([]any)
			if !isList {
				return c, false
			}
			for _, item := range list {
				s, isText := item.(string)
				if !isText {
					return c, false
				}
				c.scopes = append(c.scopes, s)
			}
		}
	}
	return c, true
}

func readCredential(path string) (credential, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return credential{}, loginRequired("No ChatGPT plan credentials at %s. Run `%s` on a machine with a browser "+
			"(see the chatgpt setup docs for headless servers).", path, loginCommand)
	}
	class := "OSError"
	if errors.Is(err, fs.ErrPermission) {
		class = "PermissionError"
	}
	if err == nil {
		class = "JSONDecodeError"
		var v any
		if v, err = pyjson.Loads(data); err == nil {
			class = "ValidationError"
			if c, ok := parseCredential(v); ok {
				return c, nil
			}
		}
	}
	return credential{}, loginRequired("ChatGPT plan credentials at %s are unreadable (%s). Run `%s`.", path, class, loginCommand)
}

func writeCredential(path string, c credential) error {
	out := pyjson.NewOrderedMap()
	for _, f := range c.fields() {
		switch {
		case f.text != nil && *f.text != "":
			out.Set(f.key, *f.text)
		case f.num != nil && *f.num != nil:
			out.Set(f.key, **f.num)
		case f.key == "scopes":
			scopes := make([]any, len(c.scopes))
			for i, s := range c.scopes {
				scopes[i] = s
			}
			out.Set(f.key, scopes)
		}
	}
	text, err := pyjson.Dumps(out, pyjson.Options{Indent: pyjson.Spaces(2)})
	if err != nil {
		return err
	}
	return oauthstore.WritePrivate(path, text+"\n")
}

func noSession(path string, c credential) error {
	cause := ""
	if c.lastAuthError != "" {
		cause = " (the last token refresh failed with " + c.lastAuthError + ")"
	}
	return loginRequired("ChatGPT plan credentials at %s have no active session%s. Run `%s`.", path, cause, loginCommand)
}

// expiresAt is the access token's own expiry, else saved_at + expires_in.
func (c credential) expiresAt() (float64, bool) {
	if exp, ok := oauthstore.Expiry(c.accessToken); ok {
		return float64(exp), true
	}
	if c.expiresIn == nil || c.savedAt == "" {
		return 0, false
	}
	saved, err := time.Parse(time.RFC3339Nano, c.savedAt)
	return float64(saved.UnixMicro())/1e6 + *c.expiresIn, err == nil
}

func (c credential) needsRefresh(now time.Time) bool {
	if c.accessToken == "" {
		return true
	}
	exp, ok := c.expiresAt()
	if !ok {
		return false // the API's 401 tells
	}
	t := float64(now.UnixMicro()) / 1e6
	if e := c.earliestRefreshAt; e != nil && t < *e && t < exp {
		return false
	}
	return exp-t <= refreshSkew
}

// Home is the credential directory: HINDSIGHT_API_LLM_CHATGPT_HOME, else ~/.hindsight/chatgpt.
func Home(c *config.StaticConfig) (string, error) {
	if c.LLMChatgptHome != nil {
		return oauthstore.ExpandUser(*c.LLMChatgptHome)
	}
	return oauthstore.ExpandUser("~/.hindsight/chatgpt")
}

func hostID(home string) (string, error) {
	path := filepath.Join(home, hostIDFile)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if id := pyfmt.Strip(string(data)); id != "" {
		return id, nil
	}
	id := "urn:uuid:" + ids.NewUUID().String()
	return id, oauthstore.WritePrivate(path, id+"\n")
}

// Auth supplies the access token of one credential file. The process has one for each file (Shared): a rotation that
// could not be written is only known to it.
type Auth struct {
	path   string
	clock  clock.Clock
	Client *http.Client

	mu      sync.Mutex
	current credential
	// unwrittenOver is the spent refresh token that the file still holds after a rotation that could not be written.
	unwrittenOver string
}

var (
	sharedMu sync.Mutex
	shared   = map[string]*Auth{}
)

// Shared is the process's manager of the login in home; it reads the file on every call and refuses an unusable one.
func Shared(home string, clk clock.Clock) (*Auth, error) {
	path := filepath.Join(home, credentialFile)
	c, err := readCredential(path)
	switch {
	case err != nil:
		return nil, err
	case !c.active():
		return nil, noSession(path, c)
	case !c.hasPlanScope():
		return nil, loginRequired("ChatGPT plan usage is not enabled for this sign-in (%s was not granted). "+
			"Run `%s` and allow Hindsight to use your ChatGPT plan.", planScope, loginCommand)
	}
	key, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(key); err == nil {
		key = real
	}
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if shared[key] == nil {
		shared[key] = &Auth{path: path, clock: clk, Client: noRedirects(httpTimeout), current: c}
	}
	return shared[key], nil
}

// noRedirects: a redirect must not carry a code or a refresh token elsewhere.
func noRedirects(timeout time.Duration) *http.Client {
	hc := oauthstore.Client(timeout)
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return hc
}

func (a *Auth) get() credential {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current
}

func (a *Auth) set(c credential) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.current = c
}

// Token implements openaicompat.PlanLogin.
func (a *Auth) Token(ctx context.Context) (string, error) {
	if a.get().needsRefresh(a.clock.Now()) {
		if err := a.Refresh(ctx, ""); err != nil {
			return "", err
		}
	}
	token := a.get().accessToken
	if token == "" {
		return "", loginRequired("No ChatGPT plan access token available. Run `%s`.", loginCommand)
	}
	return token, nil
}

// persist keeps c in memory first: the refresh token it replaces is spent even when the write fails.
func (a *Auth) persist(c credential, replaces string) {
	a.set(c)
	a.unwrittenOver = ""
	if err := writeCredential(a.path, c); err != nil {
		a.unwrittenOver = replaces
		slog.Warn("Could not write ChatGPT plan credentials to " + a.path + " (" + err.Error() + "); " +
			"continuing with the in-memory token set. Other processes will not see it.")
	}
}

// Refresh rotates the tokens unless another holder of the lock already did. rejected is the token that the API refused.
func (a *Auth) Refresh(ctx context.Context, rejected string) error {
	return oauthstore.Detached(ctx, func(ctx context.Context) error {
		release, err := oauthstore.Lock(ctx, a.path, lockTimeout, lockLabel)
		if err != nil {
			return err
		}
		defer release()
		return a.refresh(ctx, rejected)
	})
}

func (a *Auth) refresh(ctx context.Context, rejected string) error {
	c, err := readCredential(a.path)
	if err != nil {
		return err
	}
	if a.unwrittenOver != "" && c.refreshToken == a.unwrittenOver {
		c = a.get()
	}
	a.set(c)
	if c.accessToken != "" && c.accessToken != rejected && !c.needsRefresh(a.clock.Now()) {
		return nil
	}
	if !c.active() {
		return noSession(a.path, c)
	}
	slog.InfoContext(ctx, "Refreshing ChatGPT plan access token")
	resp, err := postForm(ctx, a.Client, tokenURL, [][2]string{{"grant_type", "refresh_token"}, {"client_id", c.clientID},
		{"refresh_token", c.refreshToken}, {"resource", resource}})
	if err != nil {
		return err
	}
	if code := oauthstore.ErrorCode(resp.Body); resp.Status != 200 && slices.Contains(terminalCodes, code) {
		// Another writer may have stored a newer grant, on a filesystem where the lock does not hold.
		if latest, err := readCredential(a.path); err == nil && latest.active() && latest.refreshToken != c.refreshToken {
			a.set(latest)
			return nil
		}
		cleared := c
		cleared.accessToken, cleared.refreshToken, cleared.lastAuthError = "", "", code
		a.persist(cleared, c.refreshToken)
		if code == "invalid_client" {
			return loginRequired("OpenAI rejected this app registration (invalid_client, client %s). To register again, delete %s and run `%s`.",
				c.clientID, a.path, loginCommand)
		}
		return loginRequired("ChatGPT plan refresh token is no longer usable (%s). Run `%s`.", code, loginCommand)
	}
	t, err := parseTokens(resp, "ChatGPT plan token refresh")
	if err != nil {
		return err
	}
	next := c
	next.accessToken = t.accessToken
	next.refreshToken = cmp.Or(t.refreshToken, c.refreshToken)
	next.idToken = cmp.Or(t.idToken, c.idToken)
	next.tokenType = cmp.Or(t.tokenType, c.tokenType)
	next.expiresIn, next.earliestRefreshAt = t.expiresIn, t.earliestRefreshAt
	if t.scopes != nil {
		next.scopes = t.scopes
	}
	next.savedAt, next.lastAuthError = utcNow(a.clock), ""
	a.persist(next, c.refreshToken)
	slog.InfoContext(ctx, "ChatGPT plan access token refreshed")
	if !next.hasPlanScope() {
		return loginRequired("ChatGPT plan usage is no longer granted (%s missing). Run `%s`.", planScope, loginCommand)
	}
	return nil
}

func utcNow(clk clock.Clock) string {
	return strings.Replace(pyfmt.Isoformat(clk.Now().UTC()), "+00:00", "Z", 1)
}

var jsonAnswer = map[string]string{"Accept": "application/json"}

func postForm(ctx context.Context, hc *http.Client, target string, form [][2]string) (*oauthstore.Response, error) {
	resp, err := oauthstore.PostForm(ctx, hc, target, jsonAnswer, form, httpTimeout)
	if err != nil {
		return nil, authError("Request to %s failed: %s", target, llm.PyClassOf(err))
	}
	return resp, nil
}

func getJSON(ctx context.Context, hc *http.Client, target, what string) (*pyjson.OrderedMap, error) {
	resp, err := oauthstore.Do(ctx, hc, http.MethodGet, target, jsonAnswer, nil, httpTimeout)
	if err != nil {
		return nil, authError("%s failed: %s", what, llm.PyClassOf(err))
	}
	v, err := pyjson.LoadsString(resp.Body)
	if err != nil {
		return nil, authError("%s failed: JSONDecodeError", what)
	}
	m, ok := v.(*pyjson.OrderedMap)
	if resp.Status != 200 || !ok {
		return nil, authError("%s returned HTTP %d", what, resp.Status)
	}
	return m, nil
}

// tokens is the answer of the token endpoint. A malformed optional field must not lose it: the refresh token it
// replaces is spent.
type tokens struct {
	accessToken, refreshToken, idToken, tokenType string
	expiresIn, earliestRefreshAt                  *float64
	scopes                                        []string // nil without a scope
}

func parseTokens(resp *oauthstore.Response, what string) (tokens, error) {
	m := oauthstore.Object(resp.Body)
	access, ok := oauthstore.Get(m, "access_token").(string)
	if resp.Status != 200 || !ok {
		return tokens{}, authError("%s failed: HTTP %d (%s)", what, resp.Status, cmp.Or(oauthstore.ErrorCode(resp.Body), "no error code"))
	}
	t := tokens{accessToken: access, refreshToken: oauthstore.Str(m, "refresh_token"), idToken: oauthstore.Str(m, "id_token"),
		tokenType: oauthstore.Str(m, "token_type"), expiresIn: number(oauthstore.Get(m, "expires_in")),
		earliestRefreshAt: number(oauthstore.Get(m, "earliest_refresh_at"))}
	if scope := oauthstore.Str(m, "scope"); scope != "" {
		t.scopes = strings.Fields(scope)
		slices.Sort(t.scopes)
	}
	return t, nil
}

// discover reads two endpoints from OpenAI's discovery document; "" for one it does not name. Both must lie on the
// issuer's origin, since a token is sent there.
func discover(ctx context.Context, hc *http.Client) (jwksURI, revocation string, err error) {
	doc, err := getJSON(ctx, hc, discoveryURL, "OpenAI OIDC discovery")
	if err != nil {
		return "", "", err
	}
	endpoint := func(field string) string {
		v := oauthstore.Str(doc, field)
		if u, perr := url.Parse(v); v != "" && err == nil && (perr != nil || u.Scheme+"://"+u.Host != issuer || u.User != nil) {
			quoted, _ := pyfmt.Repr(v)
			err = authError("OpenAI discovery returned %s outside %s: %s", field, issuer, quoted)
		}
		return v
	}
	jwksURI, revocation = endpoint("jwks_uri"), endpoint("revocation_endpoint")
	return jwksURI, revocation, err
}
