//go:build integration

package embeddings

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

type recordedText struct {
	text string
	sum  [32]byte // sha256 of the recorded vector as little-endian float32
}

func loadRecorded(t *testing.T, dir string) []recordedText {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "emb", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	var out []recordedText
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var rec replay.EmbRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Text == nil || rec.Decimal {
			t.Fatalf("%s: private or decimal record", f)
		}
		var s string
		if err := json.Unmarshal(rec.Embedding, &s); err != nil {
			t.Fatal(err)
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, recordedText{*rec.Text, sha256.Sum256(raw)})
	}
	return out
}

func float32Sum(v []float64) [32]byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		f := float32(x)
		if float64(f) != x && !math.IsNaN(x) {
			panic("vector value is not a float32")
		}
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return sha256.Sum256(b)
}

// Under the exact profile, Go embeds every text of the phase-0 recordings (synthetic and locomo,
// startup probe included) through hsreplay in replay mode: no miss, and each vector's float32
// bits equal the recorded answer.
func TestReplayRecordedVectors(t *testing.T) {
	recordings := filepath.Join(repoRoot, "recordings")
	total := 0
	for _, corpus := range []string{"synthetic", "locomo"} {
		t.Run(corpus, func(t *testing.T) {
			p, err := replay.New(replay.Options{Store: replay.Store{Root: recordings, Corpus: corpus}, Mode: replay.ModeReplay, RunDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Close() })
			srv := httptest.NewServer(p.Handler())
			t.Cleanup(srv.Close)

			prof, err := proc.LoadProfile(filepath.Join(repoRoot, "harness", "profiles"), "exact")
			if err != nil {
				t.Fatal(err)
			}
			env, err := prof.Expand(map[string]string{
				"HSRUN_PORT": "18888", "HSRUN_DATABASE_URL": "postgresql://hindsight@127.0.0.1:1/hindsight",
				"HSRUN_PROXY_URL": srv.URL, "HSRUN_FLASHRANK_CACHE": t.TempDir(),
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(env)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			p.ServerStart()
			c, err := Open(ctx, &cfg.Static, env)
			if err != nil {
				t.Fatal(err)
			}
			if c.ModelID() != "openai:openai/text-embedding-3-small:1536" {
				t.Errorf("model id %s", c.ModelID())
			}

			dirs, err := os.ReadDir(filepath.Join(recordings, corpus))
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range dirs {
				if !d.IsDir() {
					continue
				}
				dir := filepath.Join(recordings, corpus, d.Name())
				recs := loadRecorded(t, dir)
				if len(recs) == 0 {
					continue
				}
				if d.Name() == replay.StartupScenario {
					p.ServerStart()
				} else if err := p.StartSession(d.Name(), replay.ModeReplay); err != nil {
					t.Fatal(err)
				}
				texts := make([]string, len(recs))
				for i, r := range recs {
					texts[i] = r.text
				}
				vecs, err := c.Embed(ctx, texts, Document)
				if err != nil {
					t.Fatalf("%s: %v", d.Name(), err)
				}
				bad := 0
				for i, v := range vecs {
					if float32Sum(v) != recs[i].sum {
						bad++
						if bad <= 3 {
							t.Errorf("%s: vector of %.60q differs from the recording", d.Name(), recs[i].text)
						}
					}
				}
				total += len(recs)
				t.Logf("%s: %d vectors, %d differ", d.Name(), len(recs), bad)
			}
			if m := p.Misses(); len(m) != 0 {
				t.Errorf("%d hsreplay misses, first %+v", len(m), m[0])
			}
			for _, e := range p.Log() {
				if e.Endpoint != "embeddings" || e.Source != "replay" || e.Status != 200 {
					t.Fatalf("journal entry %+v", e)
				}
			}
			if !strings.HasPrefix(c.Backend.BaseURL, srv.URL) {
				t.Errorf("base URL %s does not point at the proxy", c.Backend.BaseURL)
			}
		})
	}
	t.Logf("%d recorded vectors compared", total)
}
