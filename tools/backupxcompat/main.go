// Command backupxcompat is the G6.3 check (plan phase 6, P6.3): backups by the Python and the Go
// hindsight-admin restore under both, and the restored databases equal the source.
//
//	backupxcompat --go-admin BIN [--source synthetic | --source familyclaw-copy --dump FILE] [--out DIR] [--work DIR]
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/admin"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

const (
	extraColumnTable = "banks"
	extraColumnName  = "xcompat_extra"
	typeChangeTable  = "banks"
	typeChangeColumn = "name"
	incompatibleText = "Backup schema is incompatible"
)

type env struct {
	root, work, binDir string
	pyAdmin, goAdmin   string
	srv                *pgctl.Server
	dumpCfg            *dump.Config
	t0                 time.Time
}

type check struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail,omitempty"`
}

type report struct {
	Source string  `json:"source"`
	Pass   bool    `json:"pass"`
	Checks []check `json:"checks"`
}

func (r *report) add(name string, err error, detail string) {
	c := check{Name: name, Pass: err == nil, Detail: detail}
	if err != nil {
		c.Detail = err.Error()
	}
	r.Checks = append(r.Checks, c)
	status := "ok  "
	if err != nil {
		status = "FAIL"
	}
	fmt.Printf("backup-xcompat: %s %-34s %s\n", status, name, c.Detail)
}

func main() {
	source := flag.String("source", "synthetic", "synthetic (testdata/seed/p1.dump + testdata/p6/xcompat-extra.sql) or familyclaw-copy (--dump)")
	dumpFile := flag.String("dump", "", "pg_dump -Fc archive of the familyclaw copy")
	goAdmin := flag.String("go-admin", "", "Go hindsight-admin binary")
	out := flag.String("out", "out/p6/backup-xcompat", "report directory")
	work := flag.String("work", "runs/backup-xcompat", "scratch directory (removed first)")
	flag.Parse()
	if err := run(*source, *dumpFile, *goAdmin, *out, *work); err != nil {
		fmt.Fprintln(os.Stderr, "backup-xcompat:", err)
		os.Exit(1)
	}
}

func run(source, dumpFile, goAdmin, out, work string) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	switch source {
	case "synthetic":
		dumpFile = filepath.Join(root, "testdata", "seed", "p1.dump")
	case "familyclaw-copy":
		if dumpFile == "" {
			return errors.New("--source familyclaw-copy needs --dump")
		}
	default:
		return fmt.Errorf("unknown --source %q", source)
	}
	if goAdmin == "" {
		return errors.New("--go-admin is required")
	}
	e := &env{root: root, pyAdmin: filepath.Join(root, ".venv-ref", "bin", "hindsight-admin"), t0: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	if e.goAdmin, err = filepath.Abs(goAdmin); err != nil {
		return err
	}
	if e.work, err = filepath.Abs(work); err != nil {
		return err
	}
	if e.binDir, err = pgctl.FindBinDir(); err != nil {
		return err
	}
	if e.dumpCfg, err = dump.LoadConfig(filepath.Join(root, "harness", "dump", "tables.yaml")); err != nil {
		return err
	}
	for _, t := range e.dumpCfg.Tables {
		if t.Policy == dump.DrainedEmpty {
			t.Policy, t.Reason = dump.Exact, ""
		}
	}
	_ = os.RemoveAll(e.work)
	if err := os.MkdirAll(e.work, 0o755); err != nil {
		return err
	}
	ctx := context.Background()
	port, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	cfg := pgctl.Config{BinDir: e.binDir, DataDir: filepath.Join(e.work, "pg"), Port: port, LogPath: filepath.Join(e.work, "postgres.log"),
		ConfFile: filepath.Join(root, "harness", "pg", "postgresql.exact.conf"), Database: "src"}
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		return err
	}
	if e.srv, err = pgctl.Start(ctx, cfg); err != nil {
		return err
	}
	defer func() { _ = e.srv.Stop() }()

	rep := &report{Source: source}
	err = e.checks(ctx, rep, source, dumpFile)
	rep.Pass = err == nil
	for _, c := range rep.Checks {
		rep.Pass = rep.Pass && c.Pass
	}
	if werr := writeReport(out, rep); werr != nil && err == nil {
		err = werr
	}
	if err != nil {
		return err
	}
	if !rep.Pass {
		return fmt.Errorf("failed (report %s)", filepath.Join(out, "report.json"))
	}
	fmt.Printf("backup-xcompat: %d checks green (report %s)\n", len(rep.Checks), filepath.Join(out, "report.json"))
	return os.RemoveAll(e.work)
}

func writeReport(out string, rep *report) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "report.json"), append(b, '\n'), 0o644)
}

func (e *env) checks(ctx context.Context, rep *report, source, dumpFile string) error {
	if err := e.pgTool("pg_restore", "--no-owner", "-d", "src", dumpFile); err != nil {
		return err
	}
	if err := e.migrate(ctx, "src"); err != nil {
		return err
	}
	if source == "synthetic" {
		if err := e.pgTool("psql", "-v", "ON_ERROR_STOP=1", "-q", "-d", "src", "-f", filepath.Join(e.root, "testdata", "p6", "xcompat-extra.sql")); err != nil {
			return err
		}
	}
	if err := e.makeBlank(ctx); err != nil {
		return err
	}
	srcState, err := e.state(ctx, "src")
	if err != nil {
		return err
	}
	empty := 0
	for t, n := range srcState.counts {
		if n == 0 {
			empty++
			if source == "synthetic" {
				rep.add("source covers "+t, errors.New("table is empty in the synthetic source"), "")
			}
		}
	}
	rep.add("source", nil, fmt.Sprintf("%d tables, %d rows, %d empty tables; sequences %v", len(srcState.counts), srcState.rows(), empty, srcState.seqs))

	zips := map[string]string{}
	manifests := map[string]map[string]any{}
	for _, side := range []string{"py", "go"} {
		zips[side] = filepath.Join(e.work, side+".zip")
		res := e.admin(side, "src", "backup", zips[side])
		if res.err != nil {
			rep.add("backup "+side, res.err, res.tail())
			return nil
		}
		m, err := readManifest(zips[side])
		rep.add("backup "+side, err, fmt.Sprintf("%d bytes", fileSize(zips[side])))
		if err != nil {
			return nil
		}
		manifests[side] = m
	}
	rep.add("manifests equal without created_at", manifestsEqual(manifests["py"], manifests["go"]), "")
	rep.add("streams equal", streamsEqual(zips["py"], zips["go"]), "every <table>.bin of the two zips byte for byte")

	for _, b := range []string{"py", "go"} {
		for _, r := range []string{"py", "go"} {
			name := b + "->" + r
			db := "r_" + b + "_" + r
			res, err := e.restoreInto(ctx, r, db, zips[b])
			if err == nil {
				err = res.err
			}
			if err == nil {
				err = e.sameAs(ctx, db, srcState, source == "synthetic")
			}
			rep.add("restore "+name, err, res.tail())
		}
	}

	extra := filepath.Join(e.work, "extra.zip")
	if err := mutateZip(zips["py"], extra, addExtraColumn); err != nil {
		return err
	}
	for _, r := range []string{"py", "go"} {
		db := "extra_" + r
		res, err := e.restoreInto(ctx, r, db, extra)
		if err == nil {
			err = res.err
		}
		if err == nil && !strings.Contains(res.stdout, fmt.Sprintf("  %s: ignoring 1 backup column(s) absent from the target schema: %s", extraColumnTable, extraColumnName)) {
			err = errors.New("no 'ignoring' line for the extra column")
		}
		if err == nil {
			err = e.sameAs(ctx, db, srcState, source == "synthetic")
		}
		rep.add("extra column, restore "+r, err, "")
	}

	changed := filepath.Join(e.work, "typechange.zip")
	if err := mutateZip(zips["go"], changed, changeType); err != nil {
		return err
	}
	blank, err := e.state(ctx, "blank")
	if err != nil {
		return err
	}
	msgs := map[string]string{}
	for _, r := range []string{"py", "go"} {
		db := "type_" + r
		res, err := e.restoreInto(ctx, r, db, changed)
		if err == nil {
			if res.err == nil {
				err = errors.New("restore succeeded")
			} else if msgs[r] = incompatibleMessage(res.stderr); msgs[r] == "" {
				err = fmt.Errorf("no %q line: %s", incompatibleText, res.tail())
			}
		}
		if err == nil {
			err = e.sameAs(ctx, db, blank, true)
		}
		rep.add("type change, restore "+r, err, msgs[r])
	}
	var err2 error
	if msgs["py"] != msgs["go"] {
		err2 = fmt.Errorf("python %q, go %q", msgs["py"], msgs["go"])
	}
	rep.add("type change, same error text", err2, "")
	return nil
}

// makeBlank creates "blank": src's schema and alembic_version with every backed-up table empty,
// identities restarted, and one junk bank a restore must truncate.
// migrate brings a restored dump to the schema head both admins back up, at its own embedding dimension.
func (e *env) migrate(ctx context.Context, db string) error {
	conn, err := pgx.Connect(ctx, e.srv.URL(db))
	if err != nil {
		return err
	}
	var dim int
	err = conn.QueryRow(ctx, `SELECT atttypmod FROM pg_attribute WHERE attrelid = 'public.memory_units'::regclass AND attname = 'embedding'`).Scan(&dim)
	_ = conn.Close(ctx)
	if err != nil {
		return err
	}
	_, err = schema.Startup(ctx, e.srv.URL(db), schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: dim, RunMigrations: true})
	return err
}

func (e *env) makeBlank(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, e.srv.URL("src"))
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "CREATE DATABASE blank TEMPLATE src")
	_ = conn.Close(ctx)
	if err != nil {
		return err
	}
	conn, err = pgx.Connect(ctx, e.srv.URL("blank"))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	names := make([]string, len(admin.BackupTables))
	for i, t := range admin.BackupTables {
		names[i] = "public." + t
	}
	if _, err := conn.Exec(ctx, "TRUNCATE "+strings.Join(names, ", ")+" RESTART IDENTITY CASCADE"); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "INSERT INTO public.banks (bank_id, name) VALUES ('xcompat-junk', 'junk')")
	return err
}

type dbState struct {
	dump   *dump.Result
	counts map[string]int64
	digest map[string]string
	seqs   map[string]string
	maxIDs map[string]string
}

func (s *dbState) rows() int64 {
	var n int64
	for _, c := range s.counts {
		n += c
	}
	return n
}

var identities = map[string]string{"observation_history_id_seq": "observation_history", "mental_model_history_id_seq": "mental_model_history"}

func (e *env) state(ctx context.Context, db string) (*dbState, error) {
	conn, err := pgx.Connect(ctx, e.srv.URL(db))
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	s := &dbState{counts: map[string]int64{}, digest: map[string]string{}, seqs: map[string]string{}, maxIDs: map[string]string{}}
	if s.dump, err = dump.Dump(ctx, conn, dump.Options{Schema: "public", T0: e.t0, Config: e.dumpCfg}); err != nil {
		return nil, err
	}
	for _, t := range admin.BackupTables {
		var n int64
		var d *string
		q := fmt.Sprintf("SELECT count(*), md5(string_agg(x::text, E'\\n' ORDER BY x::text)) FROM public.%s AS x", t)
		if err := conn.QueryRow(ctx, q).Scan(&n, &d); err != nil {
			return nil, err
		}
		s.counts[t] = n
		if d != nil {
			s.digest[t] = *d
		}
	}
	for seq, table := range identities {
		var last int64
		var called bool
		if err := conn.QueryRow(ctx, "SELECT last_value, is_called FROM public."+seq).Scan(&last, &called); err != nil {
			return nil, err
		}
		s.seqs[seq] = fmt.Sprintf("%d/%t", last, called)
		var mx *int64
		if err := conn.QueryRow(ctx, "SELECT max(id) FROM public."+table).Scan(&mx); err != nil {
			return nil, err
		}
		s.maxIDs[seq] = "none"
		if mx != nil {
			s.maxIDs[seq] = fmt.Sprint(*mx)
		}
	}
	return s, nil
}

// sameAs compares db with want: the hsdump policy diff, every backed-up table's rows (count and
// md5 of the sorted row texts), and the identity sequences (exactly, or setval(max(id), true)
// when exactSeqs is false, because a production sequence may be ahead of its table).
func (e *env) sameAs(ctx context.Context, db string, want *dbState, exactSeqs bool) error {
	got, err := e.state(ctx, db)
	if err != nil {
		return err
	}
	d, err := dump.Diff(want.dump, got.dump, e.dumpCfg)
	if err != nil {
		return err
	}
	if !d.Empty() {
		lines := d.Lines
		if len(lines) > 8 {
			lines = lines[:8]
		}
		return fmt.Errorf("hsdump differs: %s", strings.Join(lines, " | "))
	}
	if !reflect.DeepEqual(got.counts, want.counts) || !reflect.DeepEqual(got.digest, want.digest) {
		for _, t := range admin.BackupTables {
			if got.counts[t] != want.counts[t] || got.digest[t] != want.digest[t] {
				return fmt.Errorf("table %s: %d rows %s, want %d rows %s", t, got.counts[t], got.digest[t], want.counts[t], want.digest[t])
			}
		}
	}
	for seq := range identities {
		w := want.seqs[seq]
		if !exactSeqs {
			w = want.maxIDs[seq] + "/true"
			if want.maxIDs[seq] == "none" {
				w = "1/false"
			}
		}
		if got.seqs[seq] != w {
			return fmt.Errorf("sequence %s: %s, want %s", seq, got.seqs[seq], w)
		}
	}
	return nil
}

func (e *env) restoreInto(ctx context.Context, side, db, zipPath string) (result, error) {
	conn, err := pgx.Connect(ctx, e.srv.URL("src"))
	if err != nil {
		return result{}, err
	}
	_, err = conn.Exec(ctx, "CREATE DATABASE "+db+" TEMPLATE blank")
	_ = conn.Close(ctx)
	if err != nil {
		return result{}, err
	}
	return e.admin(side, db, "restore", zipPath, "--yes"), nil
}

type result struct {
	stdout, stderr string
	err            error
}

func (r result) tail() string {
	s := strings.TrimSpace(r.stderr)
	if s == "" || r.err == nil {
		s = strings.TrimSpace(r.stdout)
	}
	lines := strings.Split(s, "\n")
	return lines[len(lines)-1]
}

func (e *env) admin(side, db string, args ...string) result {
	bin := e.goAdmin
	if side == "py" {
		bin = e.pyAdmin
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = e.work
	var environ []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HINDSIGHT_") {
			environ = append(environ, kv)
		}
	}
	cmd.Env = append(environ, "HINDSIGHT_API_DATABASE_URL="+e.srv.URL(db), "_TYPER_STANDARD_TRACEBACK=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		err = fmt.Errorf("%s %s: %w", side, args[0], err)
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), err: err}
}

func (e *env) pgTool(name string, args ...string) error {
	u := strings.Split(strings.TrimPrefix(e.srv.URL(""), "postgresql://"), "@")
	hostPort := strings.TrimSuffix(u[1], "/")
	host, port, _ := strings.Cut(hostPort, ":")
	cmd := exec.Command(filepath.Join(e.binDir, name), append([]string{"-h", host, "-p", port, "-U", u[0]}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w\n%s", name, err, out)
	}
	return nil
}

// incompatibleMessage is the exception line "ValueError: Backup schema is incompatible …" (the
// last line of a Python traceback, the error line of the Go CLI) without the class.
func incompatibleMessage(stderr string) string {
	msg := ""
	for _, line := range strings.Split(stderr, "\n") {
		if rest, ok := strings.CutPrefix(line, "ValueError: "); ok && strings.HasPrefix(rest, incompatibleText) {
			msg = rest
		}
	}
	return msg
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return -1
	}
	return st.Size()
}

func readZip(p string) (map[string][]byte, []string, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = zr.Close() }()
	files := map[string][]byte{}
	var order []string
	for _, f := range zr.File {
		r, err := f.Open()
		if err != nil {
			return nil, nil, err
		}
		b, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			return nil, nil, err
		}
		files[f.Name] = b
		order = append(order, f.Name)
	}
	return files, order, nil
}

func readManifest(p string) (map[string]any, error) {
	files, _, err := readZip(p)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(files["manifest.json"], &m)
}

func manifestsEqual(a, b map[string]any) error {
	strip := func(m map[string]any) map[string]any {
		c := map[string]any{}
		for k, v := range m {
			if k != "created_at" {
				c[k] = v
			}
		}
		return c
	}
	if _, ok := a["created_at"]; !ok {
		return errors.New("python manifest has no created_at")
	}
	if _, ok := b["created_at"]; !ok {
		return errors.New("go manifest has no created_at")
	}
	if !reflect.DeepEqual(strip(a), strip(b)) {
		x, _ := json.Marshal(strip(a))
		y, _ := json.Marshal(strip(b))
		return fmt.Errorf("manifests differ:\n%s\n%s", x, y)
	}
	return nil
}

func streamsEqual(a, b string) error {
	fa, oa, err := readZip(a)
	if err != nil {
		return err
	}
	fb, ob, err := readZip(b)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(oa, ob) {
		return fmt.Errorf("entries differ: %v vs %v", oa, ob)
	}
	for _, n := range oa {
		if n != "manifest.json" && !bytes.Equal(fa[n], fb[n]) {
			return fmt.Errorf("%s differs", n)
		}
	}
	return nil
}

// mutateZip rewrites a backup zip through f(manifest, files), keeping the entry order.
func mutateZip(in, out string, f func(map[string]any, map[string][]byte) error) error {
	files, order, err := readZip(in)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(files["manifest.json"], &m); err != nil {
		return err
	}
	if err := f(m, files); err != nil {
		return err
	}
	if files["manifest.json"], err = json.MarshalIndent(m, "", "  "); err != nil {
		return err
	}
	fh, err := os.Create(out)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(fh)
	for _, n := range order {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: n, Method: zip.Deflate})
		if err != nil {
			return err
		}
		if _, err := w.Write(files[n]); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return fh.Close()
}

func tableColumns(m map[string]any, table string) (map[string]any, []any, error) {
	tables, _ := m["tables"].(map[string]any)
	entry, _ := tables[table].(map[string]any)
	cols, _ := entry["columns"].([]any)
	if cols == nil {
		return nil, nil, fmt.Errorf("manifest has no columns for %s", table)
	}
	return entry, cols, nil
}

// addExtraColumn declares a text column at position 1 of extraColumnTable and inserts its field
// into every tuple ("x<n>", or NULL for every other row).
func addExtraColumn(m map[string]any, files map[string][]byte) error {
	entry, cols, err := tableColumns(m, extraColumnTable)
	if err != nil {
		return err
	}
	cols = append(cols[:1], append([]any{map[string]any{"name": extraColumnName, "type_name": "text"}}, cols[1:]...)...)
	entry["columns"] = cols
	data := files[extraColumnTable+".bin"]
	ext := int(binary.BigEndian.Uint32(data[15:19]))
	pos := 19 + ext
	out := bytes.Clone(data[:pos])
	for row := 0; ; row++ {
		n := int(int16(binary.BigEndian.Uint16(data[pos:])))
		pos += 2
		if n == -1 {
			out = binary.BigEndian.AppendUint16(out, 0xffff)
			break
		}
		out = binary.BigEndian.AppendUint16(out, uint16(n+1))
		for i := range n {
			if i == 1 {
				if row%2 == 0 {
					v := fmt.Sprintf("x%d", row)
					out = binary.BigEndian.AppendUint32(out, uint32(len(v)))
					out = append(out, v...)
				} else {
					out = binary.BigEndian.AppendUint32(out, 0xffffffff)
				}
			}
			l := int(int32(binary.BigEndian.Uint32(data[pos:])))
			out = append(out, data[pos:pos+4]...)
			pos += 4
			if l > 0 {
				out = append(out, data[pos:pos+l]...)
				pos += l
			}
		}
	}
	files[extraColumnTable+".bin"] = out
	return nil
}

func changeType(m map[string]any, _ map[string][]byte) error {
	_, cols, err := tableColumns(m, typeChangeTable)
	if err != nil {
		return err
	}
	for _, c := range cols {
		cm := c.(map[string]any)
		if cm["name"] == typeChangeColumn {
			cm["type_name"] = "character varying(64)"
			return nil
		}
	}
	return fmt.Errorf("no column %s.%s", typeChangeTable, typeChangeColumn)
}
