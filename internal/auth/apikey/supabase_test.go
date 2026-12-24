package apikey

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

type supabaseCases struct {
	Now     float64
	URL     string
	Keys    []json.RawMessage
	Users   map[string][2]json.RawMessage
	Configs []struct {
		Config             map[string]string
		URL, Prefix, Error string
	}
	Starts []struct {
		Keys     *int
		Service  *string
		Local    bool
		Error    string
		Requests [][3]*string
	}
	Tokens, Legacy []struct {
		Name   string
		Token  *string
		Answer any
	}
	LegacyRequest [3]*string `json:"legacy_request"`
}

func readSupabase(t *testing.T) (c supabaseCases) {
	t.Helper()
	b, err := os.ReadFile("testdata/supabase.json") // testdata/gen_supabase.py
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// supabaseStub answers like a Supabase project; keys nil is a failing key set.
type supabaseStub struct {
	*httptest.Server
	mu    sync.Mutex
	keys  []json.RawMessage
	seen  [][3]*string
	users map[string][2]json.RawMessage
	delay time.Duration
}

func newSupabaseStub(t *testing.T, c *supabaseCases, keys []json.RawMessage) *supabaseStub {
	t.Helper()
	s := &supabaseStub{keys: keys, users: c.Users}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		keys, delay := s.keys, s.delay
		header := func(name string) *string {
			if v, ok := r.Header[http.CanonicalHeaderKey(name)]; ok {
				return &v[0]
			}
			return nil
		}
		s.seen = append(s.seen, [3]*string{&r.URL.Path, header("apikey"), header("Authorization")})
		s.mu.Unlock()
		time.Sleep(delay)
		switch {
		case strings.HasSuffix(r.URL.Path, "jwks.json"):
			if keys == nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
		case strings.HasSuffix(r.URL.Path, "user"):
			answer := s.users[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			var status int
			_ = json.Unmarshal(answer[0], &status)
			w.WriteHeader(status)
			_, _ = w.Write(answer[1])
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *supabaseStub) requests() [][3]*string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

func (s *supabaseStub) set(keys []json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = keys
}

func sameJSON(t *testing.T, got, want any) bool {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	return string(g) == string(w)
}

func answerOf(s *Supabase, token *string) any {
	caller, err := s.Authenticate(context.Background(), token)
	if err != nil {
		return err.Error()
	}
	return []any{caller.Schema}
}

func supabaseClock(c *supabaseCases) *clock.Fixed {
	return clock.NewFixed(time.UnixMicro(int64(c.Now * 1e6)))
}

// TestSupabaseUpstream compares settings, starts and tokens with the answers of Hindsight's own extension.
func TestSupabaseUpstream(t *testing.T) {
	c := readSupabase(t)
	for _, k := range c.Configs {
		s, err := newSupabase(k.Config)
		switch {
		case err != nil:
			if err.Error() != k.Error {
				t.Errorf("%v: %v, want %q", k.Config, err, k.Error)
			}
		case s.url != k.URL || s.prefix != k.Prefix || k.Error != "":
			t.Errorf("%v: %s %s, want %+v", k.Config, s.url, s.prefix, k)
		}
	}
	for _, st := range c.Starts {
		var keys []json.RawMessage
		if st.Keys != nil {
			keys = slices.Clone(c.Keys[:*st.Keys])
			if keys == nil {
				keys = []json.RawMessage{}
			}
		}
		stub := newSupabaseStub(t, &c, keys)
		cfg := map[string]string{"supabase_url": stub.URL}
		if st.Service != nil {
			cfg["supabase_service_key"] = *st.Service
		}
		s, err := newSupabase(cfg)
		if err != nil {
			t.Fatal(err)
		}
		s.clk = supabaseClock(&c)
		msg := ""
		if err := s.Start(context.Background()); err != nil {
			msg = err.Error()
		}
		if msg != st.Error || s.local != st.Local || !sameJSON(t, stub.requests(), st.Requests) {
			t.Errorf("start %+v: %q local %v", st, msg, s.local)
		}
		if st.Keys != nil && *st.Keys > 0 && st.Service == nil {
			s.url = c.URL
			for _, k := range c.Tokens {
				if got := answerOf(s, k.Token); !sameJSON(t, got, k.Answer) {
					t.Errorf("%s: %v, want %v", k.Name, got, k.Answer)
				}
			}
		}
		if st.Keys != nil && *st.Keys == 0 && msg == "" {
			for _, k := range c.Legacy {
				if got := answerOf(s, k.Token); !sameJSON(t, got, k.Answer) {
					t.Errorf("%s: %v, want %v", *k.Token, got, k.Answer)
				}
			}
			if r := stub.requests(); !sameJSON(t, r[len(r)-1], c.LegacyRequest) {
				t.Errorf("request to /user differs")
			}
		}
	}
	if len(c.Tokens) < 100 || len(c.Starts) != 9 {
		t.Fatalf("%d tokens, %d starts", len(c.Tokens), len(c.Starts))
	}
}

func startSupabase(t *testing.T, c *supabaseCases, keys []json.RawMessage) (*Supabase, *supabaseStub, *clock.Fixed) {
	t.Helper()
	stub := newSupabaseStub(t, c, keys)
	s, err := newSupabase(map[string]string{"supabase_url": stub.URL})
	if err != nil {
		t.Fatal(err)
	}
	clk := supabaseClock(c)
	s.clk = clk
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, stub, clk
}

func TestSupabaseKeyRotation(t *testing.T) {
	c := readSupabase(t)
	s, stub, clk := startSupabase(t, &c, c.Keys[:1])
	ctx := context.Background()
	step := func(name string, after time.Duration, kid string, ok bool, fetches int) {
		t.Helper()
		clk.Advance(after)
		if _, err := s.key(ctx, kid); (err == nil) != ok {
			t.Errorf("%s: %v", name, err)
		}
		if n := len(stub.requests()); n != fetches {
			t.Errorf("%s: %d fetches, want %d", name, n, fetches)
		}
	}
	step("known", 0, "rsa", true, 1)
	step("unknown, just fetched", 30*time.Second, "ec", false, 1)
	stub.set(c.Keys[:2])
	step("new key", time.Second, "ec", true, 2)
	step("invented key", time.Second, "x", false, 2)
	step("still fresh", 598*time.Second, "rsa", true, 2)
	step("stale", 2*time.Second, "rsa", true, 3)
	stub.set(nil)
	step("unknown while Supabase fails", 31*time.Second, "x", false, 4)
	step("asked again", time.Second, "x", false, 4)
	step("known while Supabase fails", 0, "rsa", true, 4)
	step("stale while Supabase fails", 601*time.Second, "rsa", false, 5)
	stub.set(c.Keys[1:2])
	step("Supabase is back", time.Second, "ec", true, 6)
	step("withdrawn", 0, "rsa", false, 6)
}

func TestSupabaseSharesFetches(t *testing.T) {
	c := readSupabase(t)
	s, stub, clk := startSupabase(t, &c, c.Keys)
	clk.Advance(11 * time.Minute)
	stub.mu.Lock()
	stub.delay = 200 * time.Millisecond
	stub.mu.Unlock()
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			ctx := context.Background()
			if i%2 == 0 {
				ctx = gone
			}
			if _, err := s.key(ctx, "rsa"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(stub.requests()); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

func TestSupabaseUnusableKeys(t *testing.T) {
	c := readSupabase(t)
	keys := append([]json.RawMessage{[]byte(`{"kid":"a","kty":"oct","k":"c2VjcmV0"}`), []byte(`{"kid":"b","kty":"EC","crv":"P-384","x":"AA","y":"AA"}`),
		[]byte(`{"kid":"c","kty":"EC","crv":"P-256","x":"AA","y":"AA"}`), []byte(`{"kid":"d","kty":"RSA","n":"","e":"AQAB"}`),
		[]byte(`{"kid":"e","kty":"EC","crv":"P-256","x":"` + strings.Repeat("A", 43) + `","y":"` + strings.Repeat("A", 43) + `"}`)}, c.Keys...)
	s, _, _ := startSupabase(t, &c, keys)
	if len(s.keys) != 3 {
		t.Errorf("%d keys, want 3", len(s.keys))
	}
}

func TestSupabaseOutage(t *testing.T) {
	c := readSupabase(t)
	stub := newSupabaseStub(t, &c, []json.RawMessage{})
	s, err := newSupabase(map[string]string{"supabase_url": stub.URL, "supabase_service_key": "k"})
	if err != nil {
		t.Fatal(err)
	}
	token := "legacy-good-token-000001"
	if got := answerOf(s, &token); got != "Authentication failed: Extension not initialized" {
		t.Errorf("before the start: %v", got)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.client.Timeout = 50 * time.Millisecond
	stub.mu.Lock()
	stub.delay = 200 * time.Millisecond
	stub.mu.Unlock()
	if got := answerOf(s, &token); got != "Authentication failed: Authentication timeout - please retry" {
		t.Errorf("slow: %v", got)
	}
	stub.Close()
	if got, _ := answerOf(s, &token).(string); !strings.HasPrefix(got, "Authentication failed: Connection error: ") {
		t.Errorf("closed: %v", got)
	}
}

func TestSupabaseSettings(t *testing.T) {
	for _, name := range supabaseExtension {
		a, err := FromEnv([]string{envExtension + "=" + name, "HINDSIGHT_API_TENANT_SUPABASE_URL=https://x.supabase.co"}, "public")
		if _, ok := a.(*Supabase); err != nil || !ok || !PerUser(a) {
			t.Errorf("%s: %T %v", name, a, err)
		}
	}
	var load *LoadError
	if _, err := FromEnv([]string{envExtension + "=" + supabaseExtension[0]}, "public"); !errors.As(err, &load) {
		t.Errorf("without a URL: %v", err)
	}
	for n, ok := range map[int]bool{26: true, 27: false} {
		if _, err := newSupabase(map[string]string{"supabase_url": "x", "schema_prefix": strings.Repeat("a", n)}); (err == nil) != ok {
			t.Errorf("prefix of %d: %v", n, err)
		}
	}
}

func TestSupabaseTenants(t *testing.T) {
	s, err := newSupabase(map[string]string{"supabase_url": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s.Tenants()); n != 0 {
		t.Errorf("%d tenants without a database", n)
	}
	var calls atomic.Int32
	var fail error
	s.Follow(func(context.Context) ([]string, error) { calls.Add(1); return []string{"user_a", "user_b"}, fail })
	want := []Tenant{{Schema: "user_a"}, {Schema: "user_b"}}
	if got := s.Tenants(); !slices.Equal(got, want) || !slices.Equal(s.Tenants(), want) || calls.Load() != 1 {
		t.Errorf("%v after %d calls", got, calls.Load())
	}
	s.listed, fail = s.listed.Add(-time.Hour), errors.New("down")
	if got := s.Tenants(); !slices.Equal(got, want) || calls.Load() != 2 {
		t.Errorf("%v after a failure, %d calls", got, calls.Load())
	}
}
