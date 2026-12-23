package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/specdiff"
)

const repoRoot = "../.."

func TestGlob(t *testing.T) {
	cases := []struct {
		glob, path string
		want       bool
	}{
		{"engine/retain/**", "engine/retain/fold.py", true},
		{"engine/retain/**", "engine/retain/sub/x.py", true},
		{"engine/retain/**", "engine/retainer.py", false},
		{"engine/retain/attachment_*.py", "engine/retain/attachment_store.py", true},
		{"engine/retain/attachment_*.py", "engine/retain/x/attachment_store.py", false},
		{"alembic/versions/*_kb_*", "alembic/versions/kbtok1a2b3c4_add_content_tokens_to_kb_documents.py", true},
		{"engine/temporal_*.py", "engine/temporal_periods.py", true},
		{"**/x.py", "x.py", true},
		{"**/x.py", "a/b/x.py", true},
		{"a.py", "a_py", false},
		{"?.py", "a.py", true},
	}
	for _, c := range cases {
		if got := globRE(c.glob).MatchString(c.path); got != c.want {
			t.Errorf("%s ~ %s = %v, want %v", c.glob, c.path, got, c.want)
		}
	}
}

func refRepo(t *testing.T, refs ...string) *Git {
	t.Helper()
	g := &Git{Dir: filepath.Join(repoRoot, "reference")}
	for _, r := range refs {
		if _, err := g.Resolve(r); err != nil {
			t.Skipf("reference checkout lacks %s: %v", r, err)
		}
	}
	return g
}

func repoAreaMap(t *testing.T) *AreaMap {
	t.Helper()
	m, err := LoadAreaMap(filepath.Join(repoRoot, "harness/upstream/area-map.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Every server file of the compared releases has an area or an unmapped reason, and every Go package an area
// names exists.
func TestAreaMapCoversReleases(t *testing.T) {
	m := repoAreaMap(t)
	refs := []string{"v1.2.1", "v1.3.0", "47831d5", "v1.3.1", "v1.3.2", "v1.3.3", "v1.4.0", "v1.4.1"}
	g := refRepo(t, refs...)
	for _, ref := range refs {
		files, err := g.ListTree(ref, m.ServerRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) < 300 {
			t.Fatalf("%s: only %d files under %s", ref, len(files), m.ServerRoot)
		}
		for _, f := range files {
			if !m.Place(f).Known {
				t.Errorf("%s: %s has no area", ref, f)
			}
		}
	}
	for id, a := range m.Areas {
		for _, p := range a.Go {
			if _, err := os.Stat(filepath.Join(repoRoot, p)); err != nil {
				t.Errorf("area %s: %s: %v", id, p, err)
			}
		}
	}
}

func repoOptions(t *testing.T, from, to string) Options {
	t.Helper()
	m := repoAreaMap(t)
	pr, err := LoadPrompts(filepath.Join(repoRoot, "prompts/manifest.lock.json"),
		filepath.Join(repoRoot, "prompts/manifest.yaml"), m)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := specdiff.LoadRoutes(filepath.Join(repoRoot, "docs/routes.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	return Options{Repo: filepath.Join(repoRoot, "reference"), From: from, To: to, AreaMap: m, Prompts: pr,
		Routes: routes}
}

// The plan's P6.19 check: v1.2.1..v1.3.0 has exactly the three knowledge-bank revisions, each out of D9 scope
// with a mandatory schema, and no file without an area.
func TestV121ToV130(t *testing.T) {
	refRepo(t, "v1.2.1", "v1.3.0")
	a, err := Analyze(repoOptions(t, "v1.2.1", "v1.3.0"))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Unknown) != 0 {
		t.Errorf("unknown files: %v", a.Unknown)
	}
	var ids []string
	for _, r := range a.NewRevisions {
		ids = append(ids, r.ID)
		if r.Note != noteD9Schema || r.Area != "knowledge-banks" {
			t.Errorf("%s: area %s note %q", r.ID, r.Area, r.Note)
		}
	}
	slices.Sort(ids)
	if want := []string{"300fe58170e9", "k7b1c2d3e4f5", "kbtok1a2b3c4"}; !slices.Equal(ids, want) {
		t.Errorf("new revisions %v, want %v", ids, want)
	}
	if !slices.Equal(a.HeadsTo, []string{"kbtok1a2b3c4"}) {
		t.Errorf("head at v1.3.0 %v", a.HeadsTo)
	}
	if len(a.RemovedRevs)+len(a.EditedRevisions) != 0 {
		t.Errorf("removed %v edited %v", a.RemovedRevs, a.EditedRevisions)
	}
	for _, c := range a.Prompts {
		if c.AtFrom || !c.AtTo {
			t.Errorf("prompt %s: the pin is v1.3.0, its text must be at to only", c.ID)
		}
	}
	if len(a.Prompts) == 0 || a.OpenAPI == nil || a.Config.Empty() || len(a.Hermes) == 0 {
		t.Errorf("flags missing: prompts %d openapi %v config empty %v hermes %d", len(a.Prompts), a.OpenAPI != nil,
			a.Config.Empty(), len(a.Hermes))
	}
	for _, o := range a.OpenAPI.Ops {
		if strings.Contains(o.Op, "/knowledge-banks") && o.Proposal != proposalSkip {
			t.Errorf("%s: %s, want skip (deferred-404)", o.Op, o.Proposal)
		}
	}
}

// P6.20's rehearsal input: v1.3.0..47831d5 has 12 server files, +333/−118, and no migration.
func TestV130To47831d5(t *testing.T) {
	refRepo(t, "v1.3.0", "47831d5")
	a, err := Analyze(repoOptions(t, "v1.3.0", "47831d5"))
	if err != nil {
		t.Fatal(err)
	}
	m := repoAreaMap(t)
	if n := len(a.serverFiles(m)); n != 12 || a.ServerAdded != 333 || a.ServerDeleted != 118 {
		t.Errorf("server files %d +%d/−%d, want 12 +333/−118", n, a.ServerAdded, a.ServerDeleted)
	}
	if len(a.NewRevisions) != 0 || len(a.Unknown) != 0 {
		t.Errorf("revisions %v unknown %v", a.NewRevisions, a.Unknown)
	}
}

// ---------------------------------------------------------------- synthetic repository

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@t", "GIT_AUTHOR_DATE=2026-01-02T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-02T00:00:00Z")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, s := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func commit(t *testing.T, dir, msg string, files map[string]string) {
	t.Helper()
	write(t, dir, files)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", msg)
}

const synthAreaMap = `server_root: srv/pkg
extra: {hermes: plugins/hermes, openapi: docs/openapi.json}
areas:
  retain: {go: [], prod: true, scope: port}
  config: {go: [], prod: true, scope: port}
  schema: {go: [], prod: true, scope: port}
  kb: {go: [], prod: false, scope: d9}
  hermes-plugin: {go: [], prod: true, scope: client}
  openapi: {go: [], prod: true, scope: port}
files:
  - {path: "alembic/versions/*_kb_*", area: kb}
  - {path: "alembic/**", area: schema}
  - {path: "kb/**", area: kb}
  - {path: "retain.py", area: retain}
  - {path: "config.py", area: config}
unmapped:
  - {path: "py.typed", reason: marker}
`

const prompt0 = "PROMPT = (\n    \"Extract facts.\"\n)\n"

func specJSON(ops string) string {
	return `{"paths":{` + ops + `},"components":{"schemas":{"A":{"type":"object","properties":{"x":{"type":"string"}}}}}}`
}

func synthRepo(t *testing.T) (repo, cfg string) {
	t.Helper()
	repo, cfg = t.TempDir(), t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	commit(t, repo, "base", map[string]string{
		"srv/pkg/retain.py":                         "import x\n" + prompt0,
		"srv/pkg/config.py":                         "ENV_A = \"HS_A\"\nDEFAULT_A = 1  # one\n",
		"srv/pkg/py.typed":                          "",
		"srv/pkg/alembic/versions/aaa_base.py":      "revision = \"aaa\"\ndown_revision = None\n",
		"docs/openapi.json":                         specJSON(`"/v1/x":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}}}}}`),
		"plugins/hermes/plugin.py":                  "v1\n",
		"elsewhere/untracked-by-the-tool/readme.md": "x\n",
	})
	git(t, repo, "tag", "v1.0.0")
	commit(t, repo, "feat(kb): kb tables", map[string]string{
		"srv/pkg/alembic/versions/bbb_add_kb_docs.py": "revision: str = \"bbb\"\ndown_revision: str | None = \"aaa\"\n",
		"srv/pkg/kb/store.py":                         "pass\n",
	})
	commit(t, repo, "fix(retain): new prompt", map[string]string{
		"srv/pkg/retain.py": "import x\nPROMPT = (\n    \"Extract every fact.\"\n)\n",
	})
	commit(t, repo, "feat(config): new key", map[string]string{
		"srv/pkg/config.py": "ENV_A = \"HS_A\"\nENV_B = \"HS_B\"\nDEFAULT_A = 2  # two\nDEFAULT_B = \"b\"\n",
	})
	write(t, repo, map[string]string{
		"docs/openapi.json": `{"paths":{"/v1/x":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}}}}}},"components":{"schemas":{"A":{"type":"object","properties":{"x":{"type":"integer"}}}}}}`,
	})
	commit(t, repo, "fix(api): x is an integer; hermes v2", map[string]string{"plugins/hermes/plugin.py": "v2\n"})
	git(t, repo, "tag", "v1.1.0")
	commit(t, repo, "feat: a new module", map[string]string{"srv/pkg/newthing.py": "pass\n"})
	git(t, repo, "tag", "v1.2.0")

	lock := map[string]any{
		"package": map[string]string{"name": "srv", "version": "1.0.0"},
		"files": map[string]any{
			"prompts/retain/p.txt": map[string]string{"id": "retain/p", "source": "retain.py:2-4"},
			"prompts/fn.txt":       map[string]string{"id": "fn", "source": "config.py:build"},
		},
	}
	lb, _ := json.Marshal(lock)
	write(t, cfg, map[string]string{
		"area-map.yaml": synthAreaMap,
		"lock.json":     string(lb),
		"manifest.yaml": "check_modules:\n  - retain.py\n",
		"routes.tsv":    "index\tmethod\tpath\thandler\toperation_id\tin_schema\tstatus_code\tresponse_model\tphase\tstatus\n0\tGET\t/v1/x\tx\tx\ttrue\t200\tA\t1\timplemented\n",
	})
	return repo, cfg
}

func synthArgs(repo, cfg, out, from, to string) []string {
	return []string{"--repo", repo, "--from", from, "--to", to, "--out", out,
		"--area-map", filepath.Join(cfg, "area-map.yaml"), "--prompts-lock", filepath.Join(cfg, "lock.json"),
		"--prompts-manifest", filepath.Join(cfg, "manifest.yaml"), "--routes", filepath.Join(cfg, "routes.tsv")}
}

func readAnalysis(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSyntheticRange(t *testing.T) {
	repo, cfg := synthRepo(t)
	out := t.TempDir()
	code, err := run(synthArgs(repo, cfg, out, "v1.0.0", "v1.1.0"))
	if code != 0 || err != nil {
		t.Fatalf("exit %d: %v", code, err)
	}
	md, err := os.ReadFile(filepath.Join(out, "upstream-v1.0.0-v1.1.0.md"))
	if err != nil {
		t.Fatal(err)
	}
	a := readAnalysis(t, filepath.Join(out, "upstream-v1.0.0-v1.1.0.json"))

	revs := a["new_revisions"].([]any)
	if len(revs) != 1 || revs[0].(map[string]any)["id"] != "bbb" || revs[0].(map[string]any)["note"] != noteD9Schema {
		t.Errorf("new revisions %v", revs)
	}
	if h := a["heads_to"].([]any); len(h) != 1 || h[0] != "bbb" {
		t.Errorf("heads_to %v", h)
	}
	if p := a["prompts_changed"].([]any); len(p) != 1 || p[0].(map[string]any)["id"] != "retain/p" {
		t.Errorf("prompts %v", p)
	}
	cfgd := a["config"].(map[string]any)
	if env := cfgd["added_env"].([]any); len(env) != 1 || env[0] != "HS_B" {
		t.Errorf("added env %v", env)
	}
	if ch := cfgd["changed_defaults"].([]any); len(ch) != 1 || ch[0].(map[string]any)["to"] != "2" {
		t.Errorf("changed defaults %v", ch)
	}
	if fs := a["prompt_function_sources_touched"].([]any); len(fs) != 1 || fs[0] != "fn" {
		t.Errorf("function sources %v", fs)
	}
	ops := a["openapi"].(map[string]any)["ops"].([]any)
	if len(ops) != 1 {
		t.Fatalf("openapi ops %v", ops)
	}
	op := ops[0].(map[string]any)
	if op["op"] != "GET /v1/x" || op["change"] != "schemas" || op["route_status"] != "implemented" ||
		op["proposal"] != proposalPort {
		t.Errorf("openapi op %v", op)
	}

	commits := a["commits"].([]any)
	if len(commits) != 4 {
		t.Fatalf("%d commits", len(commits))
	}
	want := []struct {
		flag, proposal string
	}{
		{"migration", proposalPort},
		{"prompt:retain/p", proposalPort},
		{"config:HS_B,DEFAULT_A,DEFAULT_B", proposalPort},
		{"hermes", proposalPort},
	}
	for i, w := range want {
		c := commits[i].(map[string]any)
		var flags []string
		for _, f := range c["flags"].([]any) {
			flags = append(flags, f.(string))
		}
		if !slices.Contains(flags, w.flag) || c["proposal"] != w.proposal {
			t.Errorf("commit %d %q: flags %v proposal %v, want %s %s", i, c["subject"], flags, c["proposal"], w.flag,
				w.proposal)
		}
	}
	for _, s := range []string{"| `bbb` | aaa |", noteD9Schema, "| `retain/p` |", "| `GET /v1/x` | schemas | A | implemented | port |",
		"- new env: HS_B", "`DEFAULT_A`: `1` → `2`", "- M `plugins/hermes/plugin.py`", "| no | skip | out of scope (D9) |"} {
		if !strings.Contains(string(md), s) {
			t.Errorf("report lacks %q", s)
		}
	}
}

func TestSyntheticUnknownFails(t *testing.T) {
	repo, cfg := synthRepo(t)
	out := t.TempDir()
	code, err := run(synthArgs(repo, cfg, out, "v1.1.0", "v1.2.0"))
	if code != 1 || err == nil || !strings.Contains(err.Error(), "srv/pkg/newthing.py") {
		t.Fatalf("exit %d err %v, want 1 naming the unknown file", code, err)
	}
	md, rerr := os.ReadFile(filepath.Join(out, "upstream-v1.1.0-v1.2.0.md"))
	if rerr != nil || !strings.Contains(string(md), "- `srv/pkg/newthing.py`") {
		t.Errorf("the report must still be written and list the file: %v", rerr)
	}
}

func TestSyntheticEmptyRange(t *testing.T) {
	repo, cfg := synthRepo(t)
	out := t.TempDir()
	if code, err := run(synthArgs(repo, cfg, out, "v1.1.0", "v1.1.0")); code != 0 || err != nil {
		t.Fatalf("exit %d: %v", code, err)
	}
	a := readAnalysis(t, filepath.Join(out, "upstream-v1.1.0-v1.1.0.json"))
	if len(a["commits"].([]any)) != 0 || len(a["files"].([]any)) != 0 {
		t.Errorf("an empty range has commits or files: %v", a)
	}
}

func TestBadRefs(t *testing.T) {
	repo, cfg := synthRepo(t)
	if code, err := run(synthArgs(repo, cfg, t.TempDir(), "v1.0.0", "nope")); code != 1 || err == nil {
		t.Errorf("unknown ref: exit %d err %v", code, err)
	}
	if code, _ := run([]string{"--from", "v1.0.0"}); code != 2 {
		t.Errorf("missing --to: exit %d", code)
	}
}
