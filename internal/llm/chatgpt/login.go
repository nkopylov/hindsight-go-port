package chatgpt

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	// DefaultPort is the callback port of the sign-in.
	DefaultPort  = 1455
	callbackPath = "/auth/callback"
	loginTimeout = 10 * time.Minute
	pagePolicy   = "default-src 'none'; style-src 'unsafe-inline'"
)

//go:embed callback.html
var callbackHTML string

func callbackPage(q url.Values) string {
	values := []string{"{accent_light}", "#1f8a5b", "{accent_dark}", "#2fa36f", "{symbol}", "✓", "{heading}", "Sign-in received",
		"{body}", "Hindsight is finishing setup in your terminal. You can close this tab."}
	if q.Get("error") != "" {
		values = []string{"{accent_light}", "#b4462f", "{accent_dark}", "#d0573c", "{symbol}", "!", "{heading}", "Sign-in not completed",
			"{body}", "ChatGPT plan usage was not granted. Check the terminal for details."}
	}
	return strings.NewReplacer(values...).Replace(callbackHTML)
}

// CLI runs the commands of `hindsight-admin chatgpt` on the login in Home.
type CLI struct {
	Home   string
	Clock  clock.Clock
	Client *http.Client
	// Say prints a line for the user. OpenBrowser reports whether it opened the link.
	Say         func(string)
	OpenBrowser func(string) bool
	Sleep       func(context.Context, time.Duration) error
}

// NewCLI prints with say and opens the sign-in page with browser.
func NewCLI(home string, clk clock.Clock, say func(string), browser func(string) bool) *CLI {
	return &CLI{Home: home, Clock: clk, Client: noRedirects(httpTimeout), Say: say, OpenBrowser: browser, Sleep: llm.Sleep}
}

// Path is the credential file.
func (c *CLI) Path() string { return filepath.Join(c.Home, credentialFile) }

func (c *CLI) locked(ctx context.Context, fn func() error) error {
	release, err := oauthstore.Lock(ctx, c.Path(), lockTimeout, lockLabel)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// Login signs in with a browser on this machine and stores the credential. It reuses the client id of an earlier
// sign-in and refuses another account. consent asks for the plan's usage again. planUsage is false when the user
// declined it: the login is stored, but the provider will not run.
func (c *CLI) Login(ctx context.Context, port int, consent bool) (account string, planUsage bool, err error) {
	host, err := hostID(c.Home)
	if err != nil {
		return "", false, err
	}
	existing, err := readCredential(c.Path())
	if err != nil {
		existing = credential{}
	}
	client := cmp.Or(existing.clientID, dynamicClientID)
	verifier, state, nonce := oauthstore.Random(64), oauthstore.Random(32), oauthstore.Random(32)
	listener, err := oauthstore.Listen(port, callbackPath, state, pagePolicy, callbackPage)
	if err != nil {
		return "", false, authError("Cannot bind the sign-in callback to 127.0.0.1:%d (%v); try --port.", port, err)
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d%s", listener.Port, callbackPath)
	challenge := sha256.Sum256([]byte(verifier))
	declined := existing.clientID != "" && len(existing.scopes) > 0 && !existing.hasPlanScope()

	link := func(idTokenHint string) string {
		q := [][2]string{{"client_id", client}, {"ext_agent_host_id", host}, {"response_type", "code"}, {"redirect_uri", redirect},
			{"scope", requestedScope}, {"resource", resource}, {"state", state}, {"nonce", nonce}, {"code_challenge_method", "S256"},
			{"code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:])}}
		if client == dynamicClientID {
			q = append(q, [2]string{"agent_name_hint", agentName})
		}
		if idTokenHint != "" {
			q = append(q, [2]string{"id_token_hint", idTokenHint})
		}
		if existing.email != "" {
			q = append(q, [2]string{"login_hint", existing.email})
		}
		if (consent || declined) && client != dynamicClientID {
			q = append(q, [2]string{"prompt", "consent"})
		}
		parts := make([]string, len(q))
		for i, kv := range q {
			parts[i] = kv[0] + "=" + url.QueryEscape(kv[1])
		}
		return authorizeURL + "?" + strings.Join(parts, "&")
	}
	if c.OpenBrowser != nil && c.OpenBrowser(link(existing.idToken)) {
		c.Say("Opened your browser to sign in with ChatGPT. Waiting for the callback...")
	} else {
		// A printed link carries no ID token, which would stay in the terminal's history.
		c.Say("Open this URL in a browser on this machine to continue:\n\n" + link("") + "\n")
	}
	query, ok := listener.Wait(ctx, loginTimeout)
	if !ok {
		return "", false, authError("Timed out waiting for the browser sign-in.")
	}
	code, issued, err := parseCallback(query, client)
	if err != nil {
		return "", false, err
	}
	if client == dynamicClientID {
		// Kept even if a later step fails: a retry must not register a second client.
		registered := credential{clientID: issued, hostID: host}
		if err := c.locked(ctx, func() error { return writeCredential(c.Path(), registered) }); err != nil {
			return "", false, err
		}
	}

	resp, err := postForm(ctx, c.Client, tokenURL, [][2]string{{"grant_type", "authorization_code"}, {"client_id", issued}, {"code", code},
		{"code_verifier", verifier}, {"redirect_uri", redirect}, {"resource", resource}})
	if err != nil {
		return "", false, err
	}
	t, err := parseTokens(resp, "Code exchange")
	if err != nil {
		return "", false, err
	}
	if t.idToken == "" {
		return "", false, authError("Token response carried no ID token.")
	}
	jwksURI, _, err := discover(ctx, c.Client)
	if err != nil {
		return "", false, err
	}
	if jwksURI == "" {
		return "", false, authError("OpenAI discovery document has no jwks_uri.")
	}
	jwks, err := getJSON(ctx, c.Client, jwksURI, "Fetching OpenAI JWKS")
	if err != nil {
		return "", false, err
	}
	who, err := validateIDToken(t.idToken, jwks, issued, nonce, c.Clock.Now())
	switch {
	case err != nil:
		return "", false, err
	case existing.subject != "" && existing.subject != who.subject:
		return "", false, authError("Signed in as a different ChatGPT account than the one stored in %s. "+
			"Use a separate HINDSIGHT_API_LLM_CHATGPT_HOME per account.", c.Path())
	case t.refreshToken == "":
		return "", false, authError("Token response carried no refresh token (offline_access not granted).")
	}
	signedIn := credential{email: who.email, issuer: issuer, subject: who.subject, clientID: issued, hostID: host, idToken: t.idToken,
		accessToken: t.accessToken, refreshToken: t.refreshToken, tokenType: cmp.Or(t.tokenType, "Bearer"), expiresIn: t.expiresIn,
		earliestRefreshAt: t.earliestRefreshAt, scopes: t.scopes, savedAt: utcNow(c.Clock)}
	err = c.locked(ctx, func() error { return writeCredential(c.Path(), signedIn) })
	return cmp.Or(who.email, who.subject), signedIn.hasPlanScope(), err
}

func parseCallback(q url.Values, pending string) (code, clientID string, err error) {
	switch failure := q.Get("error"); failure {
	case "":
	case "access_denied":
		return "", "", authError("Sign-in was declined in the browser (access_denied).")
	default:
		return "", "", authError("Sign-in failed: %s", failure)
	}
	if code = q.Get("code"); code == "" {
		return "", "", authError("Sign-in callback carried no authorization code.")
	}
	returned := q.Get("client_id")
	if pending == dynamicClientID {
		if returned == "" || returned == dynamicClientID {
			return "", "", authError("Registration incomplete: the callback carried no issued client_id.")
		}
		return code, returned, nil
	}
	if returned != "" && subtle.ConstantTimeCompare([]byte(returned), []byte(pending)) != 1 {
		return "", "", authError("Sign-in callback returned a different client_id than this registration; rejected.")
	}
	return code, pending, nil
}

// Import installs a credential file made on another machine; this host keeps its own host id. force replaces the
// registration of another account.
func (c *CLI) Import(ctx context.Context, source string, force bool) error {
	imported, err := readCredential(source)
	if err != nil {
		return err
	}
	if !imported.active() {
		return authError("%s is not an active chatgpt credential file.", source)
	}
	host, err := hostID(c.Home)
	if err != nil {
		return err
	}
	err = c.locked(ctx, func() error {
		if existing, err := readCredential(c.Path()); err == nil && !force {
			for _, f := range []struct{ name, old, new string }{{"subject", existing.subject, imported.subject},
				{"client_id", existing.clientID, imported.clientID}} {
				if f.old != "" && f.old != f.new {
					return authError("%s belongs to a different registration (%s differs). "+
						"Use a separate --home per account, or pass --force to replace it.", c.Path(), f.name)
				}
			}
		}
		imported.hostID = host
		return writeCredential(c.Path(), imported)
	})
	if err != nil {
		return err
	}
	c.Say(fmt.Sprintf("Imported credentials for %s into %s (host id %s). This host now owns refreshes: delete the source copy and do not use "+
		"or log out of it elsewhere, since the refresh token rotates.", cmp.Or(imported.email, imported.subject, "None"), c.Path(), host))
	return nil
}

// Status describes the login without any token.
func (c *CLI) Status() ([]string, error) {
	cred, err := readCredential(c.Path())
	if err != nil {
		return nil, err
	}
	host := "(none)"
	if data, err := os.ReadFile(filepath.Join(c.Home, hostIDFile)); err == nil {
		host = pyfmt.Strip(string(data))
	}
	yes := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	expires := "(unknown)"
	if exp, ok := cred.expiresAt(); ok {
		expires = pyfmt.Isoformat(time.UnixMicro(int64(exp * 1e6)).UTC())
	}
	lines := []string{
		"Credential file: " + c.Path(),
		"Account: " + cmp.Or(cred.email, "(unknown)") + " (subject " + cmp.Or(cred.subject, "?") + ")",
		"Client id: " + cmp.Or(cred.clientID, "(none)"),
		"Host id: " + host,
		"Scopes: " + cmp.Or(strings.Join(cred.scopes, " "), "(none)"),
		"Plan usage enabled: " + yes(cred.hasPlanScope()),
		"Signed in: " + yes(cred.active()),
		"Access token expires: " + expires,
	}
	if cred.lastAuthError != "" {
		lines = append(lines, "Last auth error: "+cred.lastAuthError)
	}
	return append(lines, "Usage and limits: https://chatgpt.com/settings/usage"), nil
}

// Logout clears the tokens, and ends the session at OpenAI unless its credentials were moved to another host. The
// client id and the account stay for a later sign-in.
func (c *CLI) Logout(ctx context.Context, revoke bool) error {
	cred, err := readCredential(c.Path())
	if err != nil {
		return err
	}
	// Before the lock: its retries must not hold up a server's refresh.
	revoked := revoke && cred.active() && c.revoke(ctx, cred)
	err = c.locked(ctx, func() error {
		current, err := readCredential(c.Path())
		if err != nil {
			return err
		}
		current.accessToken, current.refreshToken, current.idToken = "", "", ""
		current.expiresIn, current.earliestRefreshAt = nil, nil
		return writeCredential(c.Path(), current)
	})
	switch {
	case err != nil:
		return err
	case !revoke:
		c.Say("Cleared the local tokens without revoking the session.")
	case revoked:
		c.Say("Signed out; the session was revoked.")
	default:
		c.Say("Signed out locally, but remote revocation was not confirmed. You can disconnect Hindsight in ChatGPT Settings.")
	}
	return nil
}

func (c *CLI) revoke(ctx context.Context, cred credential) bool {
	_, endpoint, err := discover(ctx, c.Client)
	if err != nil || endpoint == "" {
		return false
	}
	for _, wait := range []time.Duration{0, 2 * time.Second, 4 * time.Second} {
		if c.Sleep(ctx, wait) != nil {
			return false
		}
		resp, err := postForm(ctx, c.Client, endpoint, [][2]string{{"token", cred.refreshToken}, {"token_type_hint", "refresh_token"},
			{"client_id", cred.clientID}})
		if err == nil && resp.Status < 500 {
			return resp.Status == 200
		}
	}
	return false
}

// SameFile reports whether source is the credential file itself.
func (c *CLI) SameFile(source string) bool {
	paths := []string{source, c.Path()}
	for i, p := range paths {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		paths[i] = p
	}
	return len(slices.Compact(paths)) == 1
}

// PlanScope is the grant without which the provider does not run.
const PlanScope = planScope
