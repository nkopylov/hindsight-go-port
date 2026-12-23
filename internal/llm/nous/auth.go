// Package nous is the provider "nous": the Nous Portal's OpenAI-compatible API with the login that
// the Hermes agent keeps in ~/.hermes/auth.json.
package nous

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	portalURL = "https://portal.nousresearch.com"
	// InferenceURL is the default base URL.
	InferenceURL   = "https://inference-api.nousresearch.com/v1"
	clientID       = "hermes-cli" // the Hermes agent's
	refreshSkew    = 120 * time.Second
	lockTimeout    = 20 * time.Second
	refreshTimeout = 30 * time.Second
)

var terminalCodes = []string{"invalid_grant", "invalid_token", "refresh_token_reused", "refresh_token_expired"}

// RefreshExpiredError: the login is gone, the user must sign in again.
type RefreshExpiredError struct{ Msg string }

func (e *RefreshExpiredError) Error() string   { return e.Msg }
func (e *RefreshExpiredError) PyClass() string { return "NousRefreshExpiredError" }

// auth holds the tokens of providers.nous in the Hermes store and refreshes them.
type auth struct {
	file, portal, inference, clientID string
	clock                             clock.Clock
	client                            *http.Client

	mu                        sync.Mutex
	accessToken, refreshToken string
}

func state(store any) any { return oauthstore.Get(oauthstore.Get(store, "providers"), "nous") }

func optionalURL(state any, key string) string {
	if v := oauthstore.Str(state, key); pyfmt.Strip(v) != "" {
		return strings.TrimRight(v, "/")
	}
	return ""
}

func loadAuth(file string, clk clock.Clock) (*auth, error) {
	notLoggedIn := func(format string, args ...any) error {
		return openaicompat.PyError("NousNotLoggedInError", fmt.Sprintf(format, args...))
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, notLoggedIn("Hermes auth file not found: %s. Run 'hermes portal' to log in to Nous Portal.", file)
	}
	var store any
	if err == nil {
		store, err = pyjson.Loads(data)
	}
	if err != nil {
		class := "OSError"
		if errors.Is(err, fs.ErrPermission) {
			class = "PermissionError"
		}
		if de := (*pyjson.DecodeError)(nil); errors.As(err, &de) {
			class = "JSONDecodeError"
		}
		return nil, notLoggedIn("Could not read Hermes auth file %s: %s", file, class)
	}
	st, _ := state(store).(*pyjson.OrderedMap)
	if st == nil || st.Len() == 0 {
		return nil, notLoggedIn("Hermes is not logged into Nous Portal (no providers.nous OAuth state). Run 'hermes portal'.")
	}
	a := &auth{file: file, clock: clk, client: oauthstore.Client(refreshTimeout),
		accessToken: oauthstore.Str(st, "access_token"), refreshToken: oauthstore.Str(st, "refresh_token"),
		portal: cmp.Or(optionalURL(st, "portal_base_url"),
			strings.TrimRight(cmp.Or(os.Getenv("HERMES_PORTAL_BASE_URL"), os.Getenv("NOUS_PORTAL_BASE_URL"), portalURL), "/")),
		inference: cmp.Or(optionalURL(st, "inference_base_url"), strings.TrimRight(cmp.Or(os.Getenv("NOUS_INFERENCE_BASE_URL"), InferenceURL), "/")),
		clientID:  cmp.Or(oauthstore.Str(st, "client_id"), clientID)}
	if a.accessToken == "" {
		return nil, notLoggedIn("Nous OAuth state has no access_token. Re-authenticate with 'hermes portal'.")
	}
	return a, nil
}

func (a *auth) token() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.accessToken
}

func (a *auth) stale() bool { return oauthstore.Stale(a.token(), a.clock.Now(), refreshSkew) }

// refresh exchanges the refresh token, one caller at a time across this server and Hermes, which
// takes the same lock. The portal ends a login whose refresh token is used twice.
func (a *auth) refresh(ctx context.Context, reason string, force bool) error {
	before := a.token()
	return oauthstore.Detached(ctx, func(ctx context.Context) error {
		release, err := oauthstore.Lock(ctx, a.file, lockTimeout, "Hermes auth store")
		if err != nil {
			return err
		}
		defer release()
		if force && a.token() != before || !force && !a.stale() {
			return nil
		}
		return a.exchange(ctx, reason)
	})
}

func (a *auth) exchange(ctx context.Context, reason string) error {
	refresh := cmp.Or(oauthstore.Str(state(oauthstore.Read(a.file)), "refresh_token"), a.refreshToken)
	if refresh == "" {
		return &llm.RuntimeError{Msg: "Nous access_token is expired but no refresh_token is available. " +
			"Run 'hermes portal' to re-authenticate."}
	}
	slog.InfoContext(ctx, "Refreshing Nous Portal access_token ("+reason+")")
	resp, err := oauthstore.PostForm(ctx, a.client, a.portal+"/api/oauth/token", map[string]string{"x-nous-refresh-token": refresh},
		[][2]string{{"grant_type", "refresh_token"}, {"client_id", a.clientID}}, refreshTimeout)
	if err != nil {
		return &llm.RuntimeError{Msg: "Nous OAuth refresh network error: " + llm.PyClassOf(err), Err: err}
	}
	if resp.Status != 200 {
		code := cmp.Or(oauthstore.Str(oauthstore.Object(resp.Body), "error"), oauthstore.ErrorCode(resp.Body))
		if slices.Contains(terminalCodes, code) || resp.Status == 400 || resp.Status == 401 {
			return &RefreshExpiredError{Msg: fmt.Sprintf("Nous refresh_token is no longer valid (status=%d, error=%s). "+
				"Run 'hermes portal' to re-authenticate.", resp.Status, cmp.Or(code, "none"))}
		}
		return &llm.RuntimeError{Msg: fmt.Sprintf("Nous OAuth refresh failed with HTTP %d", resp.Status)}
	}
	answer, err := pyjson.LoadsString(resp.Body)
	if err != nil {
		return &llm.RuntimeError{Msg: "Nous OAuth refresh returned non-JSON body: " + err.Error()}
	}
	access := oauthstore.Str(answer, "access_token")
	if access == "" {
		return &llm.RuntimeError{Msg: "Nous OAuth refresh returned no access_token"}
	}
	refresh = cmp.Or(oauthstore.Str(answer, "refresh_token"), refresh)
	a.mu.Lock()
	a.accessToken, a.refreshToken = access, refresh
	a.mu.Unlock()
	if err := a.persist(access, refresh, oauthstore.Get(answer, "expires_in")); err != nil {
		slog.WarnContext(ctx, "Nous refresh succeeded but persisting auth.json failed: "+err.Error()+". "+
			"In-memory credentials are current; the on-disk rotated token was not saved.")
	}
	slog.InfoContext(ctx, "Nous Portal access_token refreshed successfully")
	return nil
}

func child(m *pyjson.OrderedMap, key string) *pyjson.OrderedMap {
	c, ok := oauthstore.Get(m, key).(*pyjson.OrderedMap)
	if !ok {
		c = pyjson.NewOrderedMap()
		m.Set(key, c)
	}
	return c
}

// persist writes the rotated tokens into the store and keeps everything Hermes has in it.
func (a *auth) persist(access, refresh string, expiresIn any) error {
	store := oauthstore.Read(a.file)
	if store == nil {
		store = pyjson.NewOrderedMap()
	}
	now := a.clock.Now().UTC()
	st := child(child(store, "providers"), "nous")
	st.Set("access_token", access)
	st.Set("refresh_token", refresh)
	var lifetime time.Duration
	switch v := expiresIn.(type) {
	case int64:
		lifetime = time.Duration(v) * time.Second
	case float64:
		lifetime = time.Duration(v * float64(time.Second))
	}
	if lifetime != 0 {
		st.Set("expires_at", pyfmt.Isoformat(now.Add(lifetime)))
	}
	st.Set("agent_key", access) // Hermes reads its bearer token here
	store.Set("updated_at", strings.Replace(pyfmt.Isoformat(now), "+00:00", "Z", 1))
	return oauthstore.WriteJSON(a.file, ".auth.*.json.tmp", store)
}

func authFile() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".hermes", "auth.json"), err
}
