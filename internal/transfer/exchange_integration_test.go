//go:build integration

package transfer

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
)

const itSchema = "transfer_it"

//go:embed testdata/seed.sql
var seedSQL string

type env struct {
	*testing.T
	svc     *Service
	environ []string
	started time.Time
	py      *reference
}

func openEnv(t *testing.T) *env {
	t.Helper()
	url := dbtest.URL(t)
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	environ := []string{
		"HINDSIGHT_API_DATABASE_URL=" + url,
		"HINDSIGHT_API_DATABASE_SCHEMA=" + itSchema,
		"HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_RERANKER_PROVIDER=rrf",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test",
		"HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false",
		"HINDSIGHT_API_WORKER_ENABLED=false",
		"HINDSIGHT_API_LLM_TRACE_RETENTION_DAYS=-1",
		"HINDSIGHT_API_SESSION_RETENTION_DAYS=0",
		// Above the similarity of the unrelated seed texts: HNSW finds those neighbours in some runs only, with either side.
		"HINDSIGHT_API_SEMANTIC_LINK_MIN_SIMILARITY=0.75",
	}
	if s3 := os.Getenv("HS_S3_URL"); s3 != "" {
		environ = append(environ, "HINDSIGHT_API_FILE_STORAGE_TYPE=s3", "HINDSIGHT_API_FILE_STORAGE_S3_BUCKET=hs-test", "HINDSIGHT_API_FILE_STORAGE_S3_ENDPOINT="+s3,
			"HINDSIGHT_API_FILE_STORAGE_S3_ACCESS_KEY_ID=test_access_key", "HINDSIGHT_API_FILE_STORAGE_S3_SECRET_ACCESS_KEY=test_secret_key")
	}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.OptionsFromConfig(&cfg.Static, url, "test-model"))
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.Real{})
	t.Cleanup(e.Close)
	v := &env{T: t, environ: environ, started: clock.Real{}.Now(), svc: &Service{Engine: e, Banks: banks.New(e)}}
	v.exec("DROP SCHEMA IF EXISTS " + itSchema + " CASCADE")
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{itSchema}, Configured: itSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	emb, err := embeddings.Open(ctx, &cfg.Static, environ)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.New(e, clock.Real{}, emb, nil)
	if err != nil {
		t.Fatal(err)
	}
	v.svc.Pipeline = rt.Pipeline
	if v.svc.Retain, err = rt.Entry(); err != nil {
		t.Fatal(err)
	}
	v.seed()
	return v
}

func (v *env) check(err error) {
	v.Helper()
	if err != nil {
		v.Fatal(err)
	}
}

func (v *env) exec(sql string, args ...any) {
	v.Helper()
	v.check(v.svc.exec(context.Background(), sql, args...))
}

func (v *env) seed() {
	v.Helper()
	ctx := context.Background()
	v.check(v.svc.with(ctx, func(c *pool.Conn) error {
		_, err := c.Raw().PgConn().Exec(ctx, "SET search_path = "+itSchema+", public;\n"+seedSQL+"\nRESET search_path").ReadAll()
		return err
	}))
	big := bytes.Repeat([]byte("0123456789abcdef"), 700_000)
	for i, a := range []struct {
		doc, hash string
		data      []byte
	}{{"doc-1", "aa", []byte("%PDF tiny")}, {"doc_2/ü", "bb", big}, {"doc-1", "cc", nil}} {
		key := banks.StoragePrefix(itSchema, "src") + "documents/" + banks.KeySegment(a.doc) + "/attachments/sha256-" + a.hash
		if a.data != nil {
			v.check(v.svc.Engine.Files.PutStream(ctx, key, bytes.NewReader(a.data)))
		}
		v.exec("INSERT INTO "+itSchema+`.attachments (bank_id, document_id, attachment_hash, short_id, media_type, byte_size, storage_key, kind, filename, created_at)
			VALUES ('src', $1, $2, $3, 'application/pdf', $4, $5, 'file', 'naïve.pdf', '2026-02-02')`, a.doc, a.hash, fmt.Sprintf("short%d", i), len(a.data), key)
	}
}

func (v *env) records(sql string, args ...any) []string {
	v.Helper()
	recs, err := v.svc.queryRecords(context.Background(), sql, args...)
	v.check(err)
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i], _ = r.Values()[0].(string)
	}
	return out
}

// reference is the original, serving requests on the same database.
type reference struct {
	in  io.Writer
	out *bufio.Reader
}

func (v *env) startReference() {
	v.Helper()
	py := os.Getenv("HS_REF_PY")
	if py == "" {
		v.Skip("HS_REF_PY is not set")
	}
	script, err := filepath.Abs("testdata/reference.py")
	v.check(err)
	cmd := exec.Command(py, "-I", script)
	cmd.Dir = v.TempDir()
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, v.environ...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	v.check(err)
	out, err := cmd.StdoutPipe()
	v.check(err)
	v.check(cmd.Start())
	v.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if v.Failed() {
			v.Logf("reference: %s", stderr.String()[max(0, stderr.Len()-3000):])
		}
	})
	v.py = &reference{in: in, out: bufio.NewReader(out)}
	v.reply()
}

func (v *env) reply() string {
	v.Helper()
	for {
		line, err := v.py.out.ReadString('\n')
		if err != nil {
			v.Fatalf("the reference stopped: %v", err)
		}
		if r, ok := strings.CutPrefix(line, "REPLY "); ok {
			return strings.TrimSpace(r)
		}
	}
}

type failure struct {
	Error      string `json:"error"`
	ValueError bool   `json:"value_error"`
}

func (v *env) ask(request map[string]any) failure {
	v.Helper()
	request["schema"] = itSchema
	data, err := json.Marshal(request)
	v.check(err)
	_, err = fmt.Fprintf(v.py.in, "%s\n", data)
	v.check(err)
	var f failure
	v.check(json.Unmarshal([]byte(v.reply()), &f))
	return f
}

func failureOf(err error) failure {
	if err == nil {
		return failure{}
	}
	var ve *engine.ErrValue
	var refused *BankRestoreRefusedError
	return failure{Error: err.Error(), ValueError: errors.As(err, &ve) || errors.As(err, &refused)}
}

// run runs a task on one side ("go" or "py") as an operation of another bank, which keeps its row out of
// the archive, and returns its result_metadata.
func (v *env) run(side, bank, typ string, payload map[string]any) (map[string]any, failure) {
	v.Helper()
	op := ids.NewUUID().String()
	v.exec("INSERT INTO "+itSchema+".async_operations (operation_id, bank_id, operation_type, status) VALUES ($1, 'bystander', $2, 'processing')", op, typ)
	task := map[string]any{"type": typ, "bank_id": bank, "operation_id": op}
	for k, p := range payload {
		task[k] = p
	}
	var f failure
	if side == "py" {
		f = v.ask(map[string]any{"task": task})
	} else {
		data, err := json.Marshal(task)
		v.check(err)
		d, err := pyjson.Loads(data)
		v.check(err)
		fn := map[string]func(context.Context, *pyjson.OrderedMap, string) error{"export_documents": v.svc.RunExportDocuments, "export_bank": v.svc.RunExportBank,
			"import_documents": v.svc.RunImportDocuments, "import_bank": v.svc.RunImportBank, "clone_bank": v.svc.RunCloneBank}[typ]
		f = failureOf(fn(fq.WithSchema(context.Background(), itSchema), d.(*pyjson.OrderedMap), op))
	}
	var md map[string]any
	v.check(json.Unmarshal([]byte(v.records("SELECT COALESCE(result_metadata, '{}')::text FROM "+itSchema+".async_operations WHERE operation_id = $1", op)[0]), &md))
	v.exec("DELETE FROM "+itSchema+".async_operations WHERE operation_id = $1", op)
	return md, f
}

func (v *env) mustRun(side, bank, typ string, payload map[string]any) map[string]any {
	v.Helper()
	md, f := v.run(side, bank, typ, payload)
	if f.Error != "" {
		v.Fatalf("%s %s: %s", side, typ, f.Error)
	}
	return md
}

func (v *env) export(side, typ string, payload map[string]any) []byte {
	v.Helper()
	md := v.mustRun(side, "src", typ, payload)
	key := md["storage_key"].(string)
	data, err := v.svc.Engine.Files.Get(context.Background(), key)
	v.check(err)
	wantName := map[string]string{"export_documents": "src-documents.zip", "export_bank": "src-bank.zip"}[typ]
	url, err := v.svc.Engine.Files.DownloadURL(context.Background(), key)
	v.check(err)
	unsigned, _, _ := strings.Cut(url, "&X-Amz-Date=")
	if !strings.HasPrefix(md["download_url"].(string), unsigned) || md["byte_size"] != float64(len(data)) || md["filename"] != wantName || len(md) != 4 {
		v.Errorf("%s %s result: %v", side, typ, md)
	}
	return data
}

func (v *env) stash(data []byte) string {
	v.Helper()
	key := "stash/" + ids.NewUUID().String()
	v.check(v.svc.Engine.Files.Put(context.Background(), key, data))
	return key
}

type zipEntry struct{ name, data string }

func (v *env) entries(data []byte) []zipEntry {
	v.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	v.check(err)
	out := make([]zipEntry, len(z.File))
	for i, f := range z.File {
		r, err := f.Open()
		v.check(err)
		b, err := io.ReadAll(r)
		v.check(err)
		out[i] = zipEntry{f.Name, string(b)}
	}
	return out
}

var exportedAt = regexp.MustCompile(`"exported_at": "[^"]*"`)

func (v *env) sameArchives(name string, golang, python []byte) {
	v.Helper()
	g, p := v.entries(golang), v.entries(python)
	if len(g) != len(p) {
		v.Errorf("%s: %d entries, the original writes %d", name, len(g), len(p))
		return
	}
	for i := range g {
		a, b := exportedAt.ReplaceAllString(g[i].data, ""), exportedAt.ReplaceAllString(p[i].data, "")
		if g[i].name != p[i].name || a != b {
			at := 0
			for at < min(len(a), len(b)) && a[at] == b[at] {
				at++
			}
			from := max(0, at-120)
			v.Errorf("%s: entry %d %s / %s differs at %d\n go %.300s\n py %.300s", name, i, g[i].name, p[i].name, at, a[min(from, len(a)):], b[min(from, len(b)):])
		}
	}
}

var (
	uuidLike = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	timeLike = regexp.MustCompile(`"20\d\d-\d\d-\d\dT[0-9:.]+\+00:00"`)
)

// dump is every row of the bank with its own ids, new uuids and times of this run replaced by what
// they stand for.
func (v *env) dump(bank string) map[string][]string {
	v.Helper()
	s := itSchema + "."
	names := map[string]string{}
	for _, l := range v.records(`SELECT id::text || '=unit ' || fact_type || ' ' || text FROM `+s+`memory_units WHERE bank_id = $1
		UNION ALL SELECT id::text || '=entity ' || canonical_name FROM `+s+`entities WHERE bank_id = $1`, bank) {
		id, name, _ := strings.Cut(l, "=")
		names[id] = strings.ReplaceAll(name, `"`, `'`)
	}
	queries := map[string]string{
		"unit_entities":        `SELECT to_jsonb(t)::text FROM ` + s + `unit_entities t JOIN ` + s + `memory_units u ON u.id = t.unit_id WHERE u.bank_id = $1`,
		"entity_cooccurrences": `SELECT to_jsonb(t)::text FROM ` + s + `entity_cooccurrences t JOIN ` + s + `entities u ON u.id = t.entity_id_1 WHERE u.bank_id = $1`,
		"file_storage":         `SELECT storage_key || ' ' || md5(data) FROM ` + s + `file_storage WHERE storage_key LIKE '%/banks/' || $1 || '/documents/%'`,
	}
	for _, t := range []string{"banks", "documents", "chunks", "memory_units", "entities", "attachments", "async_operations", "graph_maintenance_queue",
		"entity_maintenance_queue", "invalidated_memory_units", "sessions", "session_turns", "session_moments", "mental_models", "knowledge_pages",
		"directives", "webhooks", "audit_log", "llm_requests"} {
		queries[t] = "SELECT to_jsonb(t)::text FROM " + s + t + " t WHERE bank_id = $1"
	}
	queries["memory_links"] = "SELECT (to_jsonb(t) || jsonb_build_object('weight', round(weight::numeric, 5)))::text FROM " + s + "memory_links t WHERE bank_id = $1"
	queries["mental_model_history"] = "SELECT (to_jsonb(t) - 'id')::text FROM " + s + "mental_model_history t WHERE bank_id = $1"
	out := map[string][]string{}
	for t, q := range queries {
		rows := v.records(q, bank)
		for i, r := range rows {
			r = strings.ReplaceAll(r, bank, "BANK")
			r = uuidLike.ReplaceAllStringFunc(r, func(id string) string {
				if n := names[id]; n != "" {
					return "<" + n + ">"
				}
				if strings.HasPrefix(id, "5eed") {
					return id
				}
				return "<uuid>"
			})
			rows[i] = timeLike.ReplaceAllStringFunc(r, func(ts string) string {
				if at, err := time.Parse(`"2006-01-02T15:04:05.999999999-07:00"`, ts); err == nil && at.After(v.started) {
					return `"<now>"`
				}
				return ts
			})
			if t == "entity_cooccurrences" {
				rows[i] = sortedPair(rows[i])
			}
		}
		slices.Sort(rows)
		out[t] = rows
	}
	return out
}

// sortedPair orders the two entities of a co-occurrence: which comes first depends on their ids.
func sortedPair(row string) string {
	l := strings.Split(strings.Trim(row, "{}"), ", ")
	for i := range l {
		l[i] = strings.Replace(strings.Replace(l[i], "entity_id_1", "entity_id", 1), "entity_id_2", "entity_id", 1)
	}
	slices.Sort(l)
	return strings.Join(l, ", ")
}

func (v *env) sameBanks(name, golang, python string) map[string][]string {
	v.Helper()
	g, p := v.dump(golang), v.dump(python)
	for t := range p {
		for _, d := range [][2][]string{{g[t], p[t]}, {p[t], g[t]}} {
			for _, r := range d[0] {
				if !slices.Contains(d[1], r) {
					v.Errorf("%s: %s: only in one (go %d rows, py %d): %.1500s", name, t, len(g[t]), len(p[t]), r)
					break
				}
			}
		}
		if len(g[t]) != len(p[t]) {
			v.Errorf("%s: %s: go %d rows, py %d", name, t, len(g[t]), len(p[t]))
		}
	}
	return g
}

func (v *env) sameResult(name string, golang, python map[string]any, replace ...string) {
	v.Helper()
	g, _ := json.Marshal(golang)
	p, _ := json.Marshal(python)
	norm := func(b []byte) string {
		return uuidLike.ReplaceAllString(strings.NewReplacer(replace...).Replace(string(b)), "<uuid>")
	}
	if norm(g) != norm(p) {
		v.Errorf("%s: result\n go %s\n py %s", name, g, p)
	}
}

func all(on bool) map[string]any {
	return map[string]any{"include_data": on, "include_bank_config": on, "include_history": on}
}

func with(m map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, e := range m {
		out[k] = e
	}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

// sub is the environment of a subtest that may leave the named banks behind.
func (v *env) sub(t *testing.T, banks ...string) *env {
	s := &env{T: t, svc: v.svc, started: v.started, py: v.py}
	t.Cleanup(func() {
		for _, b := range banks {
			s.dropBank(b)
		}
	})
	return s
}

func (v *env) dropBank(id string) {
	v.Helper()
	_, err := v.svc.Banks.DeleteBank(context.Background(), internalCaller, id, true)
	v.check(err)
}

// TestExchangeWithReference writes and reads archives on both sides: the same archives from one bank,
// and the same banks from one archive, whoever wrote it.
func TestExchangeWithReference(t *testing.T) {
	v := openEnv(t)
	v.startReference()

	archives := map[string][]byte{}
	for _, c := range []struct {
		name, typ string
		payload   map[string]any
	}{
		{"documents", "export_documents", map[string]any{}},
		{"everything as documents", "export_documents", map[string]any{"include_observations": true, "include_knowledge_base": true}},
		{"two documents", "export_documents", map[string]any{"document_ids": []string{"doc-1", "bare", "none"}}},
		{"bank", "export_bank", all(true)},
		{"bank data", "export_bank", with(all(false), "include_data", true)},
		{"bank config", "export_bank", with(all(false), "include_bank_config", true)},
		{"bank history", "export_bank", with(all(false), "include_history", true)},
	} {
		g, p := v.export("go", c.typ, c.payload), v.export("py", c.typ, c.payload)
		v.sameArchives(c.name, g, p)
		archives["go "+c.name], archives["py "+c.name] = g, p
	}
	if t.Failed() {
		return
	}

	// The archives hold the same bytes, so the original's need only one import of each kind.
	for _, writer := range []string{"go", "py"} {
		for _, name := range []string{"bank", "bank data", "bank config", "bank history"} {
			if writer == "py" && name != "bank" {
				continue
			}
			t.Run(writer+" "+name, func(t *testing.T) {
				v := v.sub(t, "copy-go", "copy-py")
				results := map[string]map[string]any{}
				for _, side := range []string{"go", "py"} {
					results[side] = v.mustRun(side, "bystander", "import_bank", with(all(true), "storage_key", v.stash(archives[writer+" "+name]), "target_bank_id", "copy-"+side))
				}
				v.sameResult(name, results["go"], results["py"], "copy-go", "BANK", "copy-py", "BANK")
				got := v.sameBanks(name, "copy-go", "copy-py")
				if name == "bank" && (len(got["memory_units"]) != 127 || len(got["attachments"]) != 2 || len(got["session_turns"]) != 120 || len(got["llm_requests"]) != 1) {
					t.Errorf("the restore lost rows: %d units, %d attachments", len(got["memory_units"]), len(got["attachments"]))
				}
			})
		}
		for _, conflict := range []string{"skip", "replace", "new-id"} {
			for _, name := range []string{"documents", "everything as documents"} {
				if writer == "py" && (name == "documents" || conflict != "replace") {
					continue
				}
				t.Run(writer+" "+name+" "+conflict, func(t *testing.T) {
					v := v.sub(t, "into-go", "into-py")
					results := map[string]map[string]any{}
					for _, side := range []string{"go", "py"} {
						bank := "into-" + side
						v.mustRun("go", "bystander", "import_bank", with(all(true), "storage_key", v.stash(archives["go bank config"]), "target_bank_id", bank))
						v.mustRun("go", bank, "import_documents", map[string]any{"storage_key": v.stash(archives["go two documents"])})
						results[side] = v.mustRun(side, bank, "import_documents", map[string]any{"storage_key": v.stash(archives[writer+" "+name]), "on_conflict": conflict})
					}
					v.sameResult(name, results["go"], results["py"])
					v.sameBanks(name, "into-go", "into-py")
				})
			}
		}
	}

	t.Run("clone", func(t *testing.T) {
		v := v.sub(t, "copy-go", "copy-py")
		g := v.mustRun("go", "src", "clone_bank", with(all(true), "target_bank_id", "copy-go"))
		p := v.mustRun("py", "src", "clone_bank", with(all(true), "target_bank_id", "copy-py"))
		delete(g, "archive_byte_size")
		delete(p, "archive_byte_size")
		v.sameResult("clone", g, p, "copy-go", "BANK", "copy-py", "BANK")
		v.sameBanks("clone", "copy-go", "copy-py")
	})

	t.Run("refusals", func(t *testing.T) {
		v := v.sub(t)
		for _, c := range []struct {
			name, typ string
			payload   map[string]any
		}{
			{"existing target", "import_bank", with(all(true), "storage_key", v.stash(archives["go bank"]), "target_bank_id", "bystander")},
			{"bad target id", "import_bank", with(all(true), "storage_key", v.stash(archives["go bank"]), "target_bank_id", "a/../b\x01")},
			{"document archive as a bank", "import_bank", with(all(true), "storage_key", v.stash(archives["go documents"]), "target_bank_id", "new")},
			{"nothing in common", "import_bank", with(all(false), "include_history", true, "storage_key", v.stash(archives["go bank data"]), "target_bank_id", "new")},
			{"no target", "import_bank", map[string]any{"storage_key": "x"}},
			{"no key", "import_documents", map[string]any{}},
			{"no clone target", "clone_bank", map[string]any{}},
			{"subset with observations", "export_documents", map[string]any{"document_ids": []string{"doc-1"}, "include_observations": true}},
		} {
			_, g := v.run("go", "bystander", c.typ, c.payload)
			_, p := v.run("py", "bystander", c.typ, c.payload)
			if g != p || p.Error == "" {
				t.Errorf("%s:\n go %+v\n py %+v", c.name, g, p)
			}
		}
	})

	t.Run("hostile archives", func(t *testing.T) { v.sub(t).hostile(archives["go documents"], archives["go bank"]) })

	t.Run("same id", func(t *testing.T) {
		v := v.sub(t)
		dumps := map[string]map[string][]string{}
		for _, side := range []string{"go", "py"} {
			v.dropBank("src")
			v.exec("DELETE FROM " + itSchema + ".audit_log WHERE bank_id = 'src'")
			v.exec("DELETE FROM " + itSchema + ".llm_requests WHERE bank_id = 'src'")
			v.mustRun(side, "bystander", "import_bank", with(all(true), "storage_key", v.stash(archives["py bank"]), "target_bank_id", "src"))
			dumps[side] = v.dump("src")
		}
		for table, rows := range dumps["py"] {
			if !slices.Equal(rows, dumps["go"][table]) {
				t.Errorf("%s differs: go %d rows, py %d", table, len(dumps["go"][table]), len(rows))
			}
		}
	})
}

// rezip writes the archive again with one entry replaced, or left out when change returns "".
func (v *env) rezip(data []byte, name string, change func(string) string) []byte {
	v.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range v.entries(data) {
		if e.name == name {
			if e.data = change(e.data); e.data == "" {
				continue
			}
		}
		f, err := w.Create(e.name)
		v.check(err)
		_, err = io.WriteString(f, e.data)
		v.check(err)
	}
	v.check(w.Close())
	return b.Bytes()
}

// understated is a bank archive whose first entry holds more than its headers say.
func (v *env) understated(data []byte) []byte {
	v.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range v.entries(data) {
		if e.name != "documents/000000.json" {
			f, err := w.Create(e.name)
			v.check(err)
			_, err = io.WriteString(f, e.data)
			v.check(err)
			continue
		}
		f, err := w.CreateRaw(&zip.FileHeader{Name: e.name, Method: zip.Store, CompressedSize64: uint64(len(e.data)), UncompressedSize64: 10})
		v.check(err)
		_, err = io.WriteString(f, e.data)
		v.check(err)
	}
	v.check(w.Close())
	return b.Bytes()
}

func (v *env) hostile(documents, bank []byte) {
	set := func(old, value string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				v.Fatalf("no %q in %.200s", old, s)
			}
			return strings.Replace(s, old, value, 1)
		}
	}
	const m, d = "manifest.json", "documents/000000.json"
	flipped := bytes.Clone(documents)
	z, err := zip.NewReader(bytes.NewReader(flipped), int64(len(flipped)))
	v.check(err)
	at, err := z.File[0].DataOffset()
	v.check(err)
	flipped[at+int64(z.File[0].CompressedSize64)/2] ^= 0xff
	const version = `"schema_version": ` + "1"
	for _, c := range []struct {
		name, submit string
		data         []byte
	}{
		{"empty file", "import_documents", nil},
		{"no zip", "import_documents", []byte("PK\x03\x04 but not really")},
		{"cut short", "import_documents", documents[:len(documents)/2]},
		{"flipped byte", "import_documents", flipped},
		{"longer than declared", "import_documents", v.understated(documents)},
		{"no manifest", "import_documents", v.rezip(documents, m, func(string) string { return "" })},
		{"no manifest", "import_bank", v.rezip(bank, m, func(string) string { return "" })},
		{"manifest is no JSON", "import_documents", v.rezip(documents, m, func(string) string { return "{bad" })},
		{"manifest is a list", "import_bank", v.rezip(bank, m, func(string) string { return "[]" })},
		{"newer schema", "import_documents", v.rezip(documents, m, set(version, `"schema_version": 99`))},
		{"newer schema", "import_bank", v.rezip(bank, m, set(version, `"schema_version": 99`))},
		{"text for the schema", "import_documents", v.rezip(documents, m, set(version, `"schema_version": "x"`))},
		{"bank archive as documents", "import_documents", bank},
		{"document archive as a bank", "import_bank", documents},
		{"document is no JSON", "import_documents", v.rezip(documents, d, func(string) string { return "\xff{}" })},
		{"document without an id", "import_documents", v.rezip(documents, d, set(`{"id":"doc-1",`, `{`))},
		{"fact of a wrong type", "import_documents", v.rezip(documents, d, set(`"observation_scopes":"combined"`, `"observation_scopes":"zz"`))},
		{"source bank with a bad id", "import_bank", v.rezip(bank, m, set(`"source_bank_id": "src"`, `"source_bank_id": "../../x\u0000"`))},
		{"existing source bank", "import_bank", bank},
	} {
		path := filepath.Join(v.TempDir(), "a.zip")
		v.check(os.WriteFile(path, c.data, 0o600))
		var err error
		if c.submit == "import_documents" {
			_, err = v.svc.SubmitImportDocuments(context.Background(), internalCaller, "bystander", c.data, "skip")
		} else {
			_, err = v.svc.SubmitImportBank(context.Background(), internalCaller, "bystander", c.data, "", Scope{Data: true, BankConfig: true})
		}
		g, p := failureOf(err), v.ask(map[string]any{"submit": c.submit, "bank_id": "bystander", "archive": path, "target": nil})
		if g.ValueError != p.ValueError || (g.Error == "") != (p.Error == "") || p.ValueError && g.Error != p.Error {
			v.Errorf("%s, %s:\n go %+v\n py %+v", c.submit, c.name, g, p)
		}
	}
}
