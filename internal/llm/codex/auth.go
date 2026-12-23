// Package codex is the provider "openai-codex": OpenAI's Codex backend with the login of a ChatGPT
// subscription that the Codex CLI keeps in auth.json.
package codex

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
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const (
	refreshURL     = "https://auth.openai.com/oauth/token"
	clientID       = "app_EMoamEEZ73f0CkXaXp7hrann" // the Codex CLI's
	refreshSkew    = 60 * time.Second
	lockTimeout    = 20 * time.Second
	refreshTimeout = 30 * time.Second
)

var terminalCodes = []string{"refresh_token_expired", "refresh_token_reused", "refresh_token_invalidated"}

// RefreshExpiredError: the login is gone, the user must sign in again.
type RefreshExpiredError struct{ Msg string }

func (e *RefreshExpiredError) Error() string   { return e.Msg }
func (e *RefreshExpiredError) PyClass() string { return "CodexRefreshExpiredError" }

// AuthFile is the auth.json of home, else of CODEX_HOME, else of ~/.codex.
func AuthFile(home string) (string, error) {
	if home = cmp.Or(home, os.Getenv("CODEX_HOME")); home != "" {
		return filepath.Join(home, "auth.json"), nil
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(user, ".codex", "auth.json"), nil
}

// Auth holds the tokens of one auth.json and refreshes them.
type Auth struct {
	file string
	url  string

	Clock  clock.Clock
	Client *http.Client

	mu                                   sync.Mutex
	accessToken, refreshToken, accountID string
}

// LoadAuth reads the login in file, as the embeddings provider does.
func LoadAuth(file string, clk clock.Clock) (*Auth, error) {
	return loadAuth(file, clk, ". Run 'codex auth login' to authenticate.", "Expected Codex auth_mode='chatgpt', got: ")
}

func loadAuth(file string, clk clock.Clock, missing, mode string) (*Auth, error) {
	data, err := os.ReadFile(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, openaicompat.PyError("FileNotFoundError", "Codex auth file not found: "+file+missing)
	case err != nil:
		return nil, err
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, openaicompat.Classed(err)
	}
	if _, ok := v.(*pyjson.OrderedMap); !ok {
		return nil, openaicompat.PyError("AttributeError", "'"+pyval.TypeName(v)+"' object has no attribute 'get'")
	}
	if m := oauthstore.Get(v, "auth_mode"); m != "chatgpt" {
		got := "None"
		if m != nil {
			got = openaicompat.PyStr(m)
		}
		return nil, pyval.ValueError(mode + got)
	}
	tokens := oauthstore.Get(v, "tokens")
	a := &Auth{file: file, url: cmp.Or(os.Getenv("CODEX_REFRESH_TOKEN_URL_OVERRIDE"), refreshURL), Clock: clk,
		Client:      oauthstore.Client(refreshTimeout),
		accessToken: oauthstore.Str(tokens, "access_token"), refreshToken: oauthstore.Str(tokens, "refresh_token"),
		accountID: oauthstore.Str(tokens, "account_id")}
	if a.accessToken == "" {
		return nil, pyval.ValueError("No access_token found in Codex auth file. Run 'codex auth login' again.")
	}
	return a, nil
}

// Token is the current access token and its account.
func (a *Auth) Token() (accessToken, accountID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.accessToken, a.accountID
}

func (a *Auth) refreshable() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refreshToken
}

// adopt takes over what the tokens of auth.json changed.
func (a *Auth) adopt(tokens any) (changed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, field := range map[string]*string{"access_token": &a.accessToken, "refresh_token": &a.refreshToken, "account_id": &a.accountID} {
		if v := oauthstore.Str(tokens, key); v != "" && v != *field {
			*field, changed = v, true
		}
	}
	return changed
}

func (a *Auth) stale() bool {
	token, _ := a.Token()
	return oauthstore.Stale(token, a.Clock.Now(), refreshSkew)
}

func (a *Auth) fresh() bool {
	token, _ := a.Token()
	return oauthstore.Fresh(token, a.Clock.Now(), refreshSkew)
}

// EnsureFresh refreshes a token that is about to expire.
func (a *Auth) EnsureFresh(ctx context.Context) error {
	if !a.stale() {
		return nil
	}
	return a.Refresh(ctx, "proactive (token near expiry)", false)
}

// Refresh exchanges the refresh token, one caller at a time across every process that shares
// auth.json. force refreshes a token that still looks fresh, after the backend rejected it.
func (a *Auth) Refresh(ctx context.Context, reason string, force bool) error {
	before, _ := a.Token()
	return oauthstore.Detached(ctx, func(ctx context.Context) error {
		release, err := oauthstore.Lock(ctx, a.file, lockTimeout, "Codex auth store")
		if err != nil {
			return err
		}
		defer release()
		return a.refresh(ctx, reason, force, before)
	})
}

func (a *Auth) refresh(ctx context.Context, reason string, force bool, before string) error {
	if token, _ := a.Token(); force && token != before || !force && !a.stale() {
		return nil
	}
	// The backend just rejected a forced caller's token: only one that is surely usable spares the request.
	if a.adopt(oauthstore.Get(oauthstore.Read(a.file), "tokens")) && a.fresh() {
		return nil
	}
	if a.refreshable() == "" {
		return &llm.RuntimeError{Msg: "Codex access_token is expired but no refresh_token is available. " +
			"Run 'codex auth login' to re-authenticate."}
	}
	slog.InfoContext(ctx, "Refreshing Codex OAuth access_token ("+reason+")")

	var resp *oauthstore.Response
	for attempt := 0; ; attempt++ {
		access, _ := a.Token()
		refresh := a.refreshable()
		body, err := pyjson.Dumps(llm.Object("client_id", clientID, "grant_type", "refresh_token", "refresh_token", refresh),
			pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		resp, err = oauthstore.Do(ctx, a.Client, http.MethodPost, a.url, map[string]string{"Content-Type": "application/json"},
			[]byte(body), refreshTimeout)
		if err != nil {
			return &llm.RuntimeError{Msg: "Codex OAuth refresh network error: " + llm.PyClassOf(err), Err: err}
		}
		if resp.Status != 401 {
			break
		}
		if tokens, ok := oauthstore.Get(oauthstore.Read(a.file), "tokens").(*pyjson.OrderedMap); ok && tokens.Len() > 0 &&
			(oauthstore.Get(tokens, "access_token") != access || oauthstore.Get(tokens, "refresh_token") != refresh) {
			a.adopt(tokens)
			if !a.fresh() && a.refreshable() != refresh && attempt == 0 {
				slog.InfoContext(ctx, "Retrying Codex OAuth refresh with newer refresh_token from auth.json")
				continue
			}
			return nil
		}
		code := oauthstore.ErrorCode(resp.Body)
		if slices.Contains(terminalCodes, code) {
			return &RefreshExpiredError{Msg: "Codex refresh_token is permanently invalid (error.code=" + code + "). " +
				"Run 'codex auth login' to re-authenticate."}
		}
		return &RefreshExpiredError{Msg: "Codex OAuth refresh returned 401 with unrecognized error code (" + cmp.Or(code, "none") +
			"). Run 'codex auth login' to re-authenticate."}
	}
	if resp.Status >= 400 {
		return &llm.RuntimeError{Msg: fmt.Sprintf("Codex OAuth refresh failed with HTTP %d", resp.Status)}
	}
	answer, err := pyjson.LoadsString(resp.Body)
	if err != nil {
		return &llm.RuntimeError{Msg: "Codex OAuth refresh returned non-JSON body: " + err.Error()}
	}
	access := oauthstore.Str(answer, "access_token")
	if access == "" {
		return &llm.RuntimeError{Msg: "Codex OAuth refresh returned no access_token"}
	}
	a.mu.Lock()
	a.accessToken, a.refreshToken = access, cmp.Or(oauthstore.Str(answer, "refresh_token"), a.refreshToken)
	refresh := a.refreshToken
	a.mu.Unlock()
	if err := a.persist(access, refresh, oauthstore.Str(answer, "id_token")); err != nil {
		slog.WarnContext(ctx, "Codex OAuth refresh succeeded but persisting auth.json failed: "+err.Error()+". "+
			"In-memory credentials are up to date; on-disk file is stale.")
	}
	slog.InfoContext(ctx, "Codex OAuth access_token refreshed successfully")
	return nil
}

// persist writes the rotated tokens into auth.json and keeps everything else in it.
func (a *Auth) persist(access, refresh, idToken string) error {
	current := oauthstore.Read(a.file)
	if current == nil {
		current = llm.Object("auth_mode", "chatgpt", "tokens", pyjson.NewOrderedMap())
	}
	tokens, ok := oauthstore.Get(current, "tokens").(*pyjson.OrderedMap)
	if !ok {
		tokens = pyjson.NewOrderedMap()
	}
	tokens.Set("access_token", access)
	tokens.Set("refresh_token", refresh)
	if idToken != "" {
		tokens.Set("id_token", idToken)
	}
	current.Set("tokens", tokens)
	current.Set("last_refresh", strings.Replace(pyfmt.Isoformat(a.Clock.Now().UTC()), "+00:00", "Z", 1))
	return oauthstore.WriteJSON(a.file, ".auth.*.json.tmp", current)
}
