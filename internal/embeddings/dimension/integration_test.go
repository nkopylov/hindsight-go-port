//go:build integration

package dimension

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

// c6ModelID is the value check C6 of phase 0 observed for both providers (18 §C6).
const c6ModelID = "openai:openai/text-embedding-3-small:1536"

var repoRoot = filepath.Join("..", "..", "..")

// c6OpenRouter turns the profile's embeddings into production's provider openrouter (17 §1).
var c6OpenRouter = map[string]string{
	"HINDSIGHT_API_EMBEDDINGS_PROVIDER":         "openrouter",
	"HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL": "openai/text-embedding-3-small",
	"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL":     "",
	"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL":  "",
	"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY":   "",
}

type capture struct {
	mu     sync.Mutex
	bodies [][]byte
	next   http.Handler
}

func (c *capture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/v1/embeddings" {
		c.mu.Lock()
		c.bodies = append(c.bodies, b)
		c.mu.Unlock()
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	c.next.ServeHTTP(w, r)
}

func (c *capture) take(t *testing.T) []byte {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.bodies) != 1 {
		t.Fatalf("%d /v1/embeddings requests, want 1 probe", len(c.bodies))
	}
	b := c.bodies[0]
	c.bodies = nil
	return b
}

func profileEnv(t *testing.T, proxyURL string, overrides map[string]string) []string {
	t.Helper()
	p, err := proc.LoadProfile(filepath.Join(repoRoot, "harness", "profiles"), "p1-ref")
	if err != nil {
		t.Fatal(err)
	}
	env, err := p.Expand(map[string]string{
		"HSRUN_PORT": "18888", "HSRUN_DATABASE_URL": "postgresql://hindsight@127.0.0.1:1/hindsight",
		"HSRUN_PROXY_URL": proxyURL, "HSRUN_FLASHRANK_CACHE": t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") })
		if overrides[k] != "" {
			env = append(env, k+"="+overrides[k])
		}
	}
	return env
}

type pyResult struct {
	Provider  string `json:"provider_name"`
	Model     string `json:"model"`
	Dimension int    `json:"dimension"`
	ModelID   string `json:"embedding_model_id"`
}

// runPython builds the reference's embeddings backend from env and runs its initialize() against sink.
func runPython(t *testing.T, env []string, sink string) pyResult {
	t.Helper()
	refPy := os.Getenv("REF_PY")
	if refPy == "" {
		refPy = filepath.Join(repoRoot, ".venv-ref", "bin", "python")
	}
	script, err := filepath.Abs(filepath.Join(repoRoot, "harness", "checks", "c6_embedding_model.py"))
	if err != nil {
		t.Fatal(err)
	}
	if refPy, err = filepath.Abs(refPy); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(refPy, "-I", script, sink)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	cmd.Dir = t.TempDir()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("reference: %v\n%s", err, stderr.String())
	}
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	var r pyResult
	if err := json.Unmarshal(lines[len(lines)-1], &r); err != nil {
		t.Fatalf("reference output %q: %v", out, err)
	}
	return r
}

func runGo(t *testing.T, env []string, sink string) Result {
	t.Helper()
	c, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	b, err := FromConfig(&c.Static, env)
	if err != nil {
		t.Fatal(err)
	}
	b.BaseURL, b.DefaultQuery = sink, nil
	dim, err := b.Dimension(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return Result{Dimension: dim, ModelID: ModelID(b.ProviderName(), b.Model, dim)}
}

// The startup probe goes through hsreplay (committed startup fixture of the H2 corpus) under the
// p1-ref profile: Go's body is byte-equal to the reference's, both hit the same journal key, and
// the model id equals the reference's and C6's, for openai + base URL and for openrouter.
func TestProbeVsPython(t *testing.T) {
	runDir := t.TempDir()
	p, err := replay.New(replay.Options{
		Store:  replay.Store{Root: filepath.Join(repoRoot, "testdata", "h2-fixtures"), Corpus: "h2"},
		Mode:   replay.ModeReplay,
		RunDir: runDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	rec := &capture{next: p.Handler()}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	sink := srv.URL + "/v1"

	ids := map[string]string{}
	for _, v := range []struct {
		name      string
		overrides map[string]string
	}{
		{"openai+base_url", nil},
		{"openrouter", c6OpenRouter},
	} {
		t.Run(v.name, func(t *testing.T) {
			env := profileEnv(t, srv.URL, v.overrides)
			from := len(p.Log())
			p.ServerStart()
			py := runPython(t, env, sink)
			pyBody := rec.take(t)
			p.ServerStart()
			got := runGo(t, env, sink)
			goBody := rec.take(t)

			if !bytes.Equal(goBody, pyBody) {
				t.Errorf("probe body\n go: %s\n py: %s", goBody, pyBody)
			}
			log := p.Log()[from:]
			if len(log) != 2 {
				t.Fatalf("journal: %d entries, want 2: %+v", len(log), log)
			}
			for _, e := range log {
				if e.Endpoint != "embeddings" || e.Step != replay.StepStartup || e.Source != "replay" || e.Status != 200 {
					t.Errorf("journal entry %+v", e)
				}
			}
			if log[0].Key != log[1].Key {
				t.Errorf("journal keys differ: py %s, go %s", log[0].Key, log[1].Key)
			}
			if py.Provider != "openai" || py.Dimension != 1536 || py.ModelID != c6ModelID {
				t.Errorf("reference: %+v", py)
			}
			if got != (Result{Dimension: py.Dimension, ModelID: py.ModelID}) {
				t.Errorf("go %+v, reference %+v", got, py)
			}
			ids[v.name] = got.ModelID
		})
	}
	if m := p.Misses(); len(m) != 0 {
		t.Errorf("hsreplay misses: %+v", m)
	}
	if _, err := os.Stat(filepath.Join(runDir, "session.jsonl")); err != nil {
		t.Error(err)
	}

	t.Run("SHOW", func(t *testing.T) {
		if len(ids) != 2 {
			t.Fatalf("model ids of %d providers, want 2", len(ids))
		}
		conn := connect(t)
		for name, id := range ids {
			ctx := context.Background()
			if _, err := conn.Exec(ctx, "SELECT set_config($1, $2, false)", Setting, id); err != nil {
				t.Fatal(err)
			}
			var shown string
			if err := conn.QueryRow(ctx, "SHOW "+Setting).Scan(&shown); err != nil {
				t.Fatal(err)
			}
			if shown != c6ModelID {
				t.Errorf("%s: SHOW %s = %q, want %q (C6)", name, Setting, shown, c6ModelID)
			}
		}
	})
}

// With an extra body (OpenRouter provider routing), Go merges it into the probe exactly as the
// reference's SDK does.
func TestProbeExtraBodyVsPython(t *testing.T) {
	vec := base64.StdEncoding.EncodeToString(make([]byte, 4*1536))
	rec := &capture{next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":"`+vec+`"}],"model":"m","usage":{"prompt_tokens":1,"total_tokens":1}}`)
	})}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	for _, extra := range []string{
		`{"provider": {"order": ["openai", "azure"], "allow_fallbacks": false}, "user": "ü"}`,
		`{"encoding_format": "float", "input": ["x"], "n": 1.50, "z": null}`,
		`{}`,
	} {
		env := profileEnv(t, srv.URL, map[string]string{"HINDSIGHT_API_EMBEDDINGS_OPENAI_EXTRA_BODY": extra})
		py := runPython(t, env, srv.URL+"/v1")
		pyBody := rec.take(t)
		got := runGo(t, env, srv.URL+"/v1")
		goBody := rec.take(t)
		if !bytes.Equal(goBody, pyBody) {
			t.Errorf("extra %s: probe body\n go: %s\n py: %s", extra, goBody, pyBody)
		}
		if got.ModelID != py.ModelID {
			t.Errorf("extra %s: go %s, reference %s", extra, got.ModelID, py.ModelID)
		}
	}
}

func connect(t *testing.T) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("HS_PG_URL")
	if dsn == "" {
		bin, err := pgctl.FindBinDir()
		if err != nil {
			t.Fatal(err)
		}
		port, err := pgctl.FreePort()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		cfg := pgctl.Config{BinDir: bin, DataDir: filepath.Join(dir, "data"), Port: port, LogPath: filepath.Join(dir, "postgres.log"),
			ConfFile: filepath.Join(repoRoot, "harness", "pg", "postgresql.exact.conf")}
		if err := pgctl.Initdb(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		s, err := pgctl.Start(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Stop() })
		dsn = s.DatabaseURL()
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return conn
}
