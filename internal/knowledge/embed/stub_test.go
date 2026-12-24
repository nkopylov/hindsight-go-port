package embed

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

const failMark = "FAILMARK"

// plan is how the stub answers a request with failMark in its body: Times bad answers, then good ones.
type plan struct {
	Status      int    `json:"status,omitempty"`
	Body        string `json:"body,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Close       bool   `json:"close,omitempty"`
	Times       int    `json:"times,omitempty"`
}

type seen struct {
	Path   string            `json:"path"`
	Header map[string]string `json:"header"`
	Body   string            `json:"body"`
}

// stub is every provider's API. A good answer depends only on the request, so concurrent requests need no order.
type stub struct {
	srv *httptest.Server
	key string // service account file

	mu     sync.Mutex
	plans  map[string]plan
	failed map[string]int
	seen   map[string][]seen
}

func newStub(t *testing.T) *stub {
	s := &stub{plans: map[string]plan{}, failed: map[string]int{}, seen: map[string][]seen{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	b, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "file-project", "private_key_id": "k1", "client_id": "1",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "client_email": "sa@example.com",
		"token_uri": s.srv.URL + "/token"})
	s.key = filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(s.key, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// room is a part of the stub with a plan and a record of its own.
func (s *stub) room(name string, p plan) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plans[name] = p
	return s.srv.URL + "/" + name
}

func (s *stub) take(name string) []seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]seen{}, s.seen[name]...)
	delete(s.seen, name)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path+out[i].Body < out[j].Path+out[j].Body })
	return out
}

func (s *stub) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/token" {
		_, _ = io.WriteString(w, `{"access_token":"stub-token","expires_in":3600,"token_type":"Bearer"}`)
		return
	}
	room, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	got := seen{Path: path, Header: map[string]string{}, Body: string(body)}
	for _, h := range []string{"Authorization", "Content-Type", "X-Goog-Api-Key", "X-Hindsight-Bank-Id"} {
		if v := r.Header.Get(h); v != "" {
			got.Header[h] = v
		}
	}
	s.mu.Lock()
	s.seen[room] = append(s.seen[room], got)
	p, bad := s.plans[room], false
	if strings.Contains(string(body), failMark) && s.failed[room] < p.Times {
		s.failed[room]++
		bad = true
	}
	s.mu.Unlock()
	if !bad {
		_, _ = io.WriteString(w, answer(path, body))
		return
	}
	if p.Close {
		c, _, _ := w.(http.Hijacker).Hijack()
		_ = c.Close()
		return
	}
	if p.ContentType != "" {
		w.Header().Set("Content-Type", p.ContentType)
	}
	if p.Status != 0 {
		w.WriteHeader(p.Status)
	}
	if p.Body == "GOOD" {
		p.Body = answer(path, body)
	}
	_, _ = io.WriteString(w, p.Body)
}

func answer(path string, body []byte) string {
	var q struct {
		Input, Inputs, Requests, Instances, Texts, Documents json.RawMessage
		Model                                                string
	}
	_ = json.Unmarshal(body, &q)
	count := func(raw json.RawMessage) int {
		var l []json.RawMessage
		if json.Unmarshal(raw, &l) != nil {
			return 1
		}
		return len(l)
	}
	sum := sha256.Sum256(body)
	r := mrand.New(mrand.NewPCG(binary.LittleEndian.Uint64(sum[:]), 1))
	dim := 1 + len(q.Model)%6
	if strings.Contains(path, "models/") {
		dim = 3
	}
	if strings.HasPrefix(path, "memory") || strings.HasPrefix(path, "tei") {
		dim = 4
	}
	vector := func() string {
		out := make([]string, dim)
		for i := range out {
			switch r.IntN(12) {
			case 0:
				out[i] = fmt.Sprint(r.IntN(5) - 2)
			case 1:
				out[i] = fmt.Sprintf("%.3e", r.NormFloat64()*1e-5)
			default:
				b, _ := json.Marshal(r.NormFloat64())
				out[i] = string(b)
			}
		}
		if r.IntN(25) == 0 {
			for i := range out {
				out[i] = "0.0"
			}
		}
		return "[" + strings.Join(out, ", ") + "]"
	}
	vectors := func(n int, format string) string {
		out := make([]string, n)
		for i := range out {
			out[i] = strings.ReplaceAll(strings.ReplaceAll(format, "%v", vector()), "%i", fmt.Sprint(i))
		}
		if strings.Contains(format, "%i") {
			r.Shuffle(n, func(i, j int) { out[i], out[j] = out[j], out[i] })
		}
		return "[" + strings.Join(out, ", ") + "]"
	}
	switch {
	case strings.HasSuffix(path, "info"):
		return `{"model_id": "stub-text"}`
	case strings.HasSuffix(path, "rerank"):
		n := count(q.Documents)
		var out []string
		for _, i := range r.Perm(n) {
			if r.IntN(8) != 0 {
				b, _ := json.Marshal(r.Float64())
				out = append(out, fmt.Sprintf(`{"index": %d, "relevance_score": %s}`, i, b))
			}
		}
		return `{"results": [` + strings.Join(out, ", ") + "]}"
	case strings.HasSuffix(path, ":batchEmbedContents"):
		return `{"embeddings": ` + vectors(count(q.Requests), `{"values": %v}`) + "}"
	case strings.HasSuffix(path, ":embedContent"):
		return `{"embedding": {"values": ` + vector() + "}}"
	case strings.HasSuffix(path, ":predict"):
		return `{"predictions": ` + vectors(count(q.Instances), `{"embeddings": {"values": %v}}`) + "}"
	case strings.HasSuffix(path, "multimodalembeddings"):
		return `{"data": ` + vectors(count(q.Inputs), `{"index": %i, "embedding": %v}`) + "}"
	case strings.HasSuffix(path, "embeddings"):
		return `{"data": ` + vectors(count(q.Input), `{"index": %i, "embedding": %v}`) + "}"
	case strings.HasSuffix(path, "tei/embed"):
		return vectors(count(q.Inputs), "%v")
	}
	return `{"embeddings": {"float": ` + vectors(count(q.Inputs), "%v") + "}}"
}
