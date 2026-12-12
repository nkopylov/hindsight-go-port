package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
	"github.com/nkopylov/hindsight-go-port/internal/harness/runcache"
	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

func writeT(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func testCache(t *testing.T) *resultCache {
	k := &runcache.Key{}
	if err := k.Value("x", t.Name()); err != nil {
		t.Fatal(err)
	}
	return &resultCache{c: runcache.Cache{Dir: t.TempDir()}, key: k, sum: k.Sum()}
}

func TestFinishStoreKeepsGreenOnly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		sum   scenario.Summary
		store bool
	}{
		{"identical", scenario.Summary{Identical: true, Pairs: []*scenario.PairReport{{Identical: true}}}, true},
		{"control differs", scenario.Summary{Pairs: []*scenario.PairReport{{Identical: false}}}, false},
		{"misses", scenario.Summary{Identical: true, Misses: 1}, false},
		{"error", scenario.Summary{Identical: true, Errors: []string{"x"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			writeT(t, filepath.Join(out, "run-01", "S", "run.json"), "{}")
			rc := testCache(t)
			err := finishStore(out, &tc.sum, rc)
			if (err == nil) != tc.store {
				t.Fatalf("finishStore: %v", err)
			}
			dst := filepath.Join(t.TempDir(), "x")
			_, err = rc.c.Get(rc.sum, dst)
			if tc.store != (err == nil) {
				t.Fatalf("stored %v, Get: %v", tc.store, err)
			}
			if !tc.store && !errors.Is(err, runcache.ErrMiss) {
				t.Fatal(err)
			}
			if tc.store {
				if _, err := os.Stat(filepath.Join(dst, "report.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("report.json (it names the output directory) was stored")
				}
				if _, err := os.Stat(filepath.Join(dst, "run-01", "S", "run.json")); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestFixturesEqual(t *testing.T) {
	mk := func(session, emb string) string {
		d := t.TempDir()
		writeT(t, filepath.Join(d, "session.jsonl"), session)
		writeT(t, filepath.Join(d, "emb", "k.json"), emb)
		return d
	}
	l1 := `{"seq":1,"step":"s","key":"a","t_start":"1","t_end":"2"}`
	l2 := `{"seq":2,"step":"s","key":"b","t_start":"1","t_end":"2"}`
	l1b := `{"seq":2,"step":"s","key":"a","t_start":"5","t_end":"6"}`
	l2b := `{"seq":1,"step":"s","key":"b","t_start":"5","t_end":"6"}`
	base := mk(l1+"\n"+l2+"\n", "{}")
	if err := fixturesEqual(base, mk(l2b+"\n"+l1b+"\n", "{}")); err != nil {
		t.Fatalf("times and order only: %v", err)
	}
	if err := fixturesEqual(base, mk(l1+"\n", "{}")); err == nil {
		t.Fatal("a missing request passed")
	}
	if err := fixturesEqual(base, mk(l1+"\n"+l2+"\n", "{ }")); err == nil {
		t.Fatal("a changed fixture byte passed")
	}
	extra := mk(l1+"\n"+l2+"\n", "{}")
	writeT(t, filepath.Join(extra, "chat", "c.json"), "{}")
	if err := fixturesEqual(base, extra); err == nil {
		t.Fatal("an extra fixture passed")
	}
	if err := fixturesEqual(filepath.Join(base, "none"), filepath.Join(extra, "none")); err != nil {
		t.Fatalf("two missing directories: %v", err)
	}
}

func TestUncacheable(t *testing.T) {
	out := t.TempDir()
	base := func() *session {
		return &session{flags: runFlags{server: kindPython, dropPGData: true}, outDir: out, mode: replay.ModeReplay,
			store: replay.Store{Root: "recordings"}, scens: []*scenario.Scenario{{Name: "S", Corpus: "retain"}},
			scenPath: []string{"corpus/retain/S.yaml"}}
	}
	if why := base().uncacheable(); why != "" {
		t.Fatalf("replay run not cached: %s", why)
	}
	for name, mut := range map[string]func(s *session){
		"go default bin":  func(s *session) { s.flags.server = kindGo },
		"hybrid no front": func(s *session) { s.flags.server, s.flags.goBin = kindHybrid, "api" },
		"real clock":      func(s *session) { s.real = true },
		"pgdata kept":     func(s *session) { s.flags.dropPGData = false },
		"private store":   func(s *session) { s.store.Corpus = "private/family" },
		"private corpus":  func(s *session) { s.scens[0].Corpus = "private/family" },
		"private path":    func(s *session) { s.scenPath[0] = "corpus/private/family/S.yaml" },
		"paid record": func(s *session) {
			s.mode = replay.ModeRecord
			s.store.Root = filepath.Join(out, "fixtures")
			s.flags.upstream = "https://x"
		},
		"record outside": func(s *session) { s.mode = replay.ModeRecord; s.flags.upstream = "fake" },
		"spend cap":      func(s *session) { s.mode = replay.ModeRecord; s.flags.budgetUSD = 1 },
	} {
		s := base()
		mut(s)
		if why := s.uncacheable(); why == "" {
			t.Errorf("%s: cached", name)
		}
	}
	for _, up := range []string{"fake", "devstub"} {
		s := base()
		s.mode, s.store.Root, s.flags.upstream = replay.ModeRecord, filepath.Join(out, "fixtures"), up
		if why := s.uncacheable(); why != "" {
			t.Errorf("record against %s: %s", up, why)
		}
	}
	s := base()
	s.mode, s.store.Root, s.mock = replay.ModeRecord, filepath.Join(out, "fixtures"), true
	if why := s.uncacheable(); why != "" {
		t.Errorf("mock profile record: %s", why)
	}
	s = base()
	s.flags.server, s.flags.goBin = kindGo, "api"
	if why := s.uncacheable(); why != "" {
		t.Errorf("go with --go-bin: %s", why)
	}
	s.flags.server, s.flags.frontBin = kindHybrid, "front"
	if why := s.uncacheable(); why != "" {
		t.Errorf("hybrid with --go-bin and --front-bin: %s", why)
	}
}

func TestGoKey(t *testing.T) {
	dir := t.TempDir()
	api, front := filepath.Join(dir, "api"), filepath.Join(dir, "front")
	writeT(t, api, "api-1")
	writeT(t, front, "front-1")
	sum := func(server string) string {
		k := &runcache.Key{}
		if err := goKey(k, server, api, front); err != nil {
			t.Fatal(err)
		}
		return k.Sum()
	}
	py, gk, hy := sum(kindPython), sum(kindGo), sum(kindHybrid)
	if py != (&runcache.Key{}).Sum() {
		t.Error("a python run keys a Go binary")
	}
	if gk == py || hy == gk {
		t.Error("go and hybrid keys not distinct")
	}
	writeT(t, front, "front-2")
	if sum(kindGo) != gk {
		t.Error("hsfront changed a go run's key")
	}
	if sum(kindHybrid) == hy {
		t.Error("hsfront unkeyed in a hybrid run")
	}
	writeT(t, api, "api-2")
	if sum(kindGo) == gk {
		t.Error("hindsight-api unkeyed in a go run")
	}
	k := &runcache.Key{}
	if err := goKey(k, kindGo, filepath.Join(dir, "missing"), ""); err != nil {
		t.Fatal(err)
	}
	if k.Sum() == gk {
		t.Error("a missing binary keys like a present one")
	}
}

func TestRecallOracleKey(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tools", "pyoracle")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "tools", "pyoracle"))); err != nil {
		t.Fatal(err)
	}
	sum := func() string {
		t.Helper()
		k := &runcache.Key{}
		if err := recallOracleKey(k, root); err != nil {
			t.Fatal(err)
		}
		return k.Sum()
	}
	base := sum()
	writeT(t, filepath.Join(dir, "ns_other.py"), "def seeds(): return []\n")
	for _, f := range []string{"namespaces.py", "ns_queue.py"} {
		appendT(t, filepath.Join(dir, f))
	}
	if sum() != base {
		t.Error("an oracle namespace recall-compare does not load changed the key")
	}
	for _, f := range recallOracleFiles {
		before := sum()
		appendT(t, filepath.Join(dir, f))
		if sum() == before {
			t.Errorf("%s unkeyed", f)
		}
	}
}

func appendT(t *testing.T, p string) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, p, string(b)+"# changed\n")
}

func TestCheckOracleSources(t *testing.T) {
	for in, ok := range map[string]bool{
		`{"sources": ["oracle_fns.py", "server.py", "temporal.py"]}`:                true,
		`{"sources": ["ns_other.py", "oracle_fns.py", "server.py", "temporal.py"]}`: false,
		`{}`: false,
	} {
		if err := checkOracleSources([]byte(in)); (err == nil) != ok {
			t.Errorf("%s: %v", in, err)
		}
	}
}

// The real server, restricted as recall-compare restricts it, loads exactly the keyed files.
func TestOracleRecallSources(t *testing.T) {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	pool, err := oracle.Start(oracle.Options{Env: []string{"HS_ORACLE_NAMESPACES=" + recallOracleNamespaces}})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	args := map[string]any{"query": "what did we do last week", "ref": "2026-01-15T00:00:00", "languages": []string{"en"}}
	if _, err := pool.Call(t.Context(), "temporal.analyze_staged", args); err != nil {
		t.Fatal(err)
	}
	info, err := pool.Call(t.Context(), "_ctl.info", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkOracleSources(info); err != nil {
		t.Error(err)
	}
}
