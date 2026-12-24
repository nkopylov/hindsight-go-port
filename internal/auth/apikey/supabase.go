package apikey

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// supabaseExtension are the names of Hindsight's supabase-tenant extension, which is built in here.
var supabaseExtension = []string{"hindsight_ext_supabase_tenant:SupabaseTenantExtension",
	"hindsight_ext_supabase_tenant.extension:SupabaseTenantExtension"}

const (
	supabaseTimeout    = 10 * time.Second
	supabaseMaxAnswer  = 1 << 20
	keysMaxAge         = 10 * time.Minute
	keysMinAge         = 30 * time.Second // between two fetches for an unknown key id
	schemasMaxAge      = time.Second
	minTokenLength     = 20
	uuidLength         = 36
	schemaUUID         = "[0-9a-f]{8}_[0-9a-f]{4}_[0-9a-f]{4}_[0-9a-f]{4}_[0-9a-f]{12}"
	supabaseSchemasSQL = `SELECT COALESCE(array_agg(n.nspname::text ORDER BY n.nspname), '{}') FROM pg_namespace n WHERE n.nspname ~ $1
		AND EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = n.oid AND c.relname = 'async_operations')`
)

var supabaseUser = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Supabase lets in whoever has a valid token of a Supabase project and gives every user a schema of their own.
type Supabase struct {
	url, serviceKey, prefix string
	client                  *http.Client
	clk                     clock.Clock

	started bool
	local   bool // tokens are checked here, not by Supabase

	fetches singleflight.Group
	mu      sync.Mutex
	keys    map[string]any // *rsa.PublicKey or *ecdsa.PublicKey, by key id
	fetched time.Time
	tried   time.Time

	listMu  sync.Mutex
	list    func(ctx context.Context) ([]string, error)
	listed  time.Time
	tenants []Tenant
}

var schemaPrefix = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\n?$`)

// maxSchemaLength is where Postgres cuts a name off: two longer ones could be the same schema.
const maxSchemaLength = 63

func newSupabase(cfg map[string]string) (*Supabase, error) {
	prefix, ok := cfg["schema_prefix"]
	if !ok {
		prefix = "user"
	}
	s := &Supabase{url: strings.TrimRight(cfg["supabase_url"], "/"), serviceKey: cfg["supabase_service_key"], prefix: prefix,
		client: &http.Client{Timeout: supabaseTimeout}, clk: clock.Real{}}
	if s.url == "" {
		return nil, errors.New("HINDSIGHT_API_TENANT_SUPABASE_URL is required. " +
			"Set it to your Supabase project URL (e.g., https://xxx.supabase.co)")
	}
	if !schemaPrefix.MatchString(prefix) {
		return nil, fmt.Errorf("Invalid schema_prefix '%s'. Must be a valid Postgres identifier "+ //nolint:staticcheck // Hindsight's text
			"(letters, digits, underscores, starting with a letter or underscore).", prefix)
	}
	if longest := maxSchemaLength - len("_") - uuidLength; len(prefix) > longest {
		return nil, fmt.Errorf("HINDSIGHT_API_TENANT_SCHEMA_PREFIX has %d characters, at most %d leave room for the user id", len(prefix), longest)
	}
	return s, nil
}

// Start fetches the project's public keys. Without any, Supabase is asked about every token, which needs the service key.
func (s *Supabase) Start(ctx context.Context) error {
	err := s.fetchKeys(ctx)
	n := len(s.keys)
	switch {
	case err != nil:
		slog.Warn(fmt.Sprintf("Could not fetch JWKS (%v). Falling back to /auth/v1/user endpoint for JWT verification.", err))
	case n == 0:
		slog.Warn("JWKS endpoint returned no signing keys. Falling back to /auth/v1/user endpoint for JWT verification. " +
			"For better performance, enable asymmetric JWT signing in your Supabase dashboard (Project Settings → Auth → JWT Algorithm).")
	default:
		s.local = true
		slog.Info(fmt.Sprintf("JWKS loaded — using local JWT verification with %d key(s)", n))
	}
	if !s.local && s.serviceKey == "" {
		return &LoadError{Msg: "HINDSIGHT_API_TENANT_SUPABASE_SERVICE_KEY is required when JWKS is not available. Either enable " +
			"asymmetric JWT signing in your Supabase project or provide the service_role key."}
	}
	if s.serviceKey != "" {
		if status, _, err := s.get(ctx, "/auth/v1/health", s.serviceKey, ""); err != nil {
			slog.Warn(fmt.Sprintf("Could not verify Supabase connection: %v", err))
		} else if status != http.StatusOK {
			slog.Warn(fmt.Sprintf("Supabase health check returned %d", status))
		} else {
			slog.Info("Supabase connection verified")
		}
	}
	s.started = true
	return nil
}

// get asks Supabase; serviceKey and token are left out when empty.
func (s *Supabase) get(ctx context.Context, path, serviceKey, token string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+path, http.NoBody)
	if err != nil {
		return 0, nil, err
	}
	if serviceKey != "" {
		req.Header.Set("apikey", serviceKey)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, supabaseMaxAnswer))
	return resp.StatusCode, body, err
}

// fetchKeys replaces the keys; a failure leaves the old ones. Simultaneous calls share one request.
func (s *Supabase) fetchKeys(ctx context.Context) error {
	_, err, _ := s.fetches.Do("", func() (any, error) {
		now := s.clk.Now()
		s.mu.Lock()
		s.tried = now
		s.mu.Unlock()
		status, body, err := s.get(context.WithoutCancel(ctx), "/auth/v1/.well-known/jwks.json", "", "")
		if err != nil {
			return nil, err
		}
		if status >= http.StatusBadRequest {
			return nil, fmt.Errorf("status %d", status)
		}
		keys, err := parseKeys(body)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.keys, s.fetched = keys, now
		return nil, nil
	})
	return err
}

func (s *Supabase) key(ctx context.Context, kid string) (any, error) {
	find := func() (k any, fresh, retry bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		now := s.clk.Now()
		return s.keys[kid], now.Sub(s.fetched) <= keysMaxAge, now.Sub(s.tried) > keysMinAge
	}
	k, fresh, retry := find()
	if k != nil && fresh {
		return k, nil
	}
	// An unknown key may be a new one, but anybody can invent key ids.
	if k != nil || retry {
		if err := s.fetchKeys(ctx); err != nil {
			return nil, refused("Token verification failed: %v", err)
		}
		k, _, _ = find()
	}
	if k == nil {
		return nil, refused("Unable to find signing key for token")
	}
	return k, nil
}

func refused(format string, args ...any) error {
	return &AuthenticationError{Reason: fmt.Sprintf(format, args...)}
}

// Authenticate finds the user of a Supabase token.
func (s *Supabase) Authenticate(ctx context.Context, apiKey *string) (Caller, error) {
	if apiKey == nil || *apiKey == "" {
		return Caller{}, refused("Missing Authorization header. Expected: Bearer <supabase_jwt>")
	}
	if utf8.RuneCountInString(*apiKey) < minTokenLength {
		return Caller{}, refused("Invalid token format")
	}
	if !s.started {
		return Caller{}, refused("Extension not initialized")
	}
	check := s.askSupabase
	if s.local {
		check = s.checkToken
	}
	user, err := check(ctx, *apiKey)
	if err != nil {
		return Caller{}, err
	}
	user = strings.ToLower(user)
	if !supabaseUser.MatchString(user) {
		return Caller{}, refused("Invalid user ID format in token")
	}
	return Caller{Schema: s.prefix + "_" + strings.ReplaceAll(user, "-", "_")}, nil
}

func (s *Supabase) askSupabase(ctx context.Context, token string) (string, error) {
	status, body, err := s.get(ctx, "/auth/v1/user", s.serviceKey, token)
	var timeout interface{ Timeout() bool }
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return "", refused("Authentication timeout - please retry")
	case err != nil:
		return "", refused("Connection error: %v", err)
	case status == http.StatusUnauthorized:
		return "", refused("Invalid or expired token")
	case status != http.StatusOK:
		return "", refused("Authentication failed: %d", status)
	}
	v, err := pyjson.Loads(body)
	user, _ := v.(*pyjson.OrderedMap)
	if err != nil || user == nil {
		return "", refused("Supabase's answer is not a user")
	}
	id, _ := user.Get("id")
	if name, ok := id.(string); ok && name != "" {
		return name, nil
	}
	return "", refused("Token valid but no user ID found")
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Schemas adds to names the schemas of all users who have ever come, read from the database.
func (s *Supabase) Schemas(ctx context.Context, q rowQuerier, names ...string) ([]string, error) {
	var found []string
	err := q.QueryRow(ctx, supabaseSchemasSQL, "^"+s.prefix+"_"+schemaUUID+"$").Scan(&found)
	return append(names, found...), err
}

// Follow makes Tenants read the users' schemas with list. Hindsight knows only the users who came since its start.
func (s *Supabase) Follow(list func(ctx context.Context) ([]string, error)) { s.list = list }

// Tenants are the users who have a schema.
func (s *Supabase) Tenants() []Tenant {
	s.listMu.Lock()
	defer s.listMu.Unlock()
	if s.list == nil || (!s.listed.IsZero() && clock.Since(s.listed) < schemasMaxAge) {
		return s.tenants
	}
	ctx, cancel := context.WithTimeout(context.Background(), supabaseTimeout)
	defer cancel()
	names, err := s.list(ctx)
	s.listed = clock.MonoNow()
	if err != nil {
		slog.Warn(fmt.Sprintf("Could not list the users' schemas: %v", err))
		return s.tenants
	}
	s.tenants = make([]Tenant, len(names))
	for i, n := range names {
		s.tenants[i].Schema = n
	}
	return s.tenants
}
