package gemini

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// cacheServer answers creations with create and notes the other calls' cachedContent.
type cacheServer struct {
	mu      sync.Mutex
	creates []string
	cached  []string
	create  func(w http.ResponseWriter, r *http.Request)
	refuse  int // the status of a call that names cached content; 0 answers it
}

func (s *cacheServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/cachedContents") {
		s.mu.Lock()
		s.creates = append(s.creates, r.URL.Path+" "+string(raw))
		s.mu.Unlock()
		s.create(w, r)
		return
	}
	_, name, _ := strings.Cut(string(raw), `"cachedContent": "`)
	name, _, _ = strings.Cut(name, `"`)
	s.mu.Lock()
	s.cached = append(s.cached, name)
	s.mu.Unlock()
	if name != "" && s.refuse != 0 {
		w.WriteHeader(s.refuse)
		return
	}
	_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
}

func named(name string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"name":"`+name+`"}`) }
}

func (s *cacheServer) llm(t *testing.T, change func(*Options)) *LLM {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	o := Options{APIKey: "k", BaseURL: srv.URL, Model: "gemini-2.5-flash", PromptCache: true}
	if change != nil {
		change(&o)
	}
	l, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func callOnce(t *testing.T, l *LLM, system string, mark bool) {
	t.Helper()
	res, err := l.Call(context.Background(), llm.CallParams{CacheSystem: mark,
		Messages: []llm.Message{{Role: "system", Content: system}, {Role: "user", Content: "u"}}})
	if err != nil || res.Content != "ok" {
		t.Errorf("call: %v %v", res.Content, err)
	}
}

func TestCacheIsMadeOnceForParallelCalls(t *testing.T) {
	s := &cacheServer{create: func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		named("cachedContents/a")(w, r)
	}}
	l := s.llm(t, nil)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { callOnce(t, l, "S", true) })
	}
	wg.Wait()
	callOnce(t, l, "S", false)
	if len(s.creates) != 1 || strings.Join(s.cached, ",") != strings.Repeat("cachedContents/a,", 10) {
		t.Errorf("creations %q, calls %q", s.creates, s.cached)
	}
}

func TestSlowCreationDoesNotHoldCalls(t *testing.T) {
	defer func(d time.Duration) { cacheWait = d }(cacheWait)
	cacheWait = 100 * time.Millisecond
	release := make(chan struct{})
	s := &cacheServer{create: func(w http.ResponseWriter, r *http.Request) {
		<-release
		named("cachedContents/a")(w, r)
	}}
	l := s.llm(t, nil)
	start := clock.MonoNow()
	for range 20 {
		callOnce(t, l, "S", true)
	}
	if d := clock.Since(start); d > time.Second {
		t.Errorf("20 calls took %v: each waited", d)
	}
	close(release)
	<-l.cache.entries["S"].done
	callOnce(t, l, "S", true)
	if len(s.creates) != 1 || s.cached[0] != "" || s.cached[19] != "" || s.cached[20] != "cachedContents/a" {
		t.Errorf("creations %q, calls %q", s.creates, s.cached)
	}
}

func TestFailedCreationIsRemembered(t *testing.T) {
	s := &cacheServer{create: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"Cached content is too small","status":"INVALID_ARGUMENT"}}`)
	}}
	l := s.llm(t, nil)
	for range 3 {
		callOnce(t, l, "S", true)
	}
	if e := l.cache.entries["S"]; len(s.creates) != 1 || -clock.Since(e.until) < 45*time.Minute {
		t.Errorf("too small: %d creations, next in %v", len(s.creates), -clock.Since(e.until))
	}
	s.create = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }
	callOnce(t, l, "S1", true)
	if e := l.cache.entries["S1"]; -clock.Since(e.until) < 45*time.Minute {
		t.Errorf("a model without this cache: next in %v", -clock.Since(e.until))
	}
	s.creates = s.creates[:1]
	delete(l.cache.entries, "S1")
	s.create = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	for range 3 {
		callOnce(t, l, "S2", true)
	}
	e := l.cache.entries["S2"]
	if d := -clock.Since(e.until); len(s.creates) != 2 || d > time.Minute {
		t.Errorf("server error: %d creations, next in %v", len(s.creates), d)
	}
	e.until = clock.MonoNow()
	l.cache.entries["S"].until = clock.MonoNow()
	s.create = named("cachedContents/late")
	callOnce(t, l, "S2", true)
	if s.cached[len(s.cached)-1] != "cachedContents/late" || len(l.cache.entries) != 1 {
		t.Errorf("after the pause: %q, %d entries", s.cached, len(l.cache.entries))
	}
}

func TestRefusedCacheNeverFailsTheCall(t *testing.T) {
	for _, status := range []int{400, 403, 404} {
		s := &cacheServer{create: named("cachedContents/gone"), refuse: status}
		l := s.llm(t, nil)
		callOnce(t, l, "S", true) // without any retry left
		if strings.Join(s.cached, ",") != "cachedContents/gone," || len(l.cache.entries) != 0 {
			t.Errorf("%d: calls %q, %d entries", status, s.cached, len(l.cache.entries))
		}
	}
}

func TestPromptCacheOff(t *testing.T) {
	s := &cacheServer{create: named("cachedContents/a")}
	l := s.llm(t, func(o *Options) { o.PromptCache = false })
	callOnce(t, l, "S", true)
	if len(s.creates) != 0 || s.cached[0] != "" {
		t.Errorf("creations %q, calls %q", s.creates, s.cached)
	}
}

// The request and the full name are those google-genai 2.18.1 sends to Vertex AI.
func TestVertexCache(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"tok","expires_in":3600,"token_type":"Bearer"}`)
	}))
	defer tokens.Close()
	file := filepath.Join(t.TempDir(), "key.json")
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "a@b", "token_uri": tokens.URL,
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s := &cacheServer{create: func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("Authorization %q", r.Header.Get("Authorization"))
		}
		named("cachedContents/abc")(w, r)
	}}
	l := s.llm(t, func(o *Options) { o.Vertex = &Vertex{Project: "proj", KeyFile: file} })
	callOnce(t, l, "sys é", true)
	const parent = "projects/proj/locations/us-central1"
	want := "/v1beta1/" + parent + "/cachedContents " + `{"model": "` + parent + `/publishers/google/models/gemini-2.5-flash", "ttl": "3300s", ` +
		`"systemInstruction": {"parts": [{"text": "sys \u00e9"}], "role": "user"}}`
	if s.creates[0] != want || s.cached[0] != parent+"/cachedContents/abc" {
		t.Errorf("creation\n%s\nwant\n%s\ncalled with %q", s.creates[0], want, s.cached)
	}
}
