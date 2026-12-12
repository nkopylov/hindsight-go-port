package pgctl

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

func templateTestConfig(t *testing.T, dir, name string) Config {
	t.Helper()
	bin, err := FindBinDir()
	if err != nil {
		t.Skip(err)
	}
	root, _ := filepath.Abs("../../..")
	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	return Config{BinDir: bin, DataDir: filepath.Join(dir, name), ConfFile: filepath.Join(root, "harness", "pg", "postgresql.exact.conf"),
		Port: port, LogPath: filepath.Join(dir, name+".log")}
}

// catalogQueries are compared between an initdb cluster and a cloned one, in both databases.
var catalogQueries = map[string]string{
	"pg_settings": `SELECT name, setting, unit, source, boot_val, reset_val, coalesce(sourcefile, ''), coalesce(sourceline, 0), pending_restart
		FROM pg_settings WHERE name NOT IN ('port', 'data_directory', 'config_file', 'hba_file', 'ident_file') ORDER BY name`,
	"pg_database":                     `SELECT to_jsonb(d)::text FROM pg_database d ORDER BY datname`,
	"pg_collation":                    `SELECT to_jsonb(c)::text FROM pg_collation c ORDER BY oid`,
	"pg_extension":                    `SELECT to_jsonb(e)::text FROM pg_extension e ORDER BY oid`,
	"pg_available_extension_versions": `SELECT to_jsonb(v)::text FROM pg_available_extension_versions v ORDER BY name, version`,
	"pg_namespace":                    `SELECT to_jsonb(n)::text FROM pg_namespace n ORDER BY oid`,
	"pg_class_count":                  `SELECT count(*)::text, max(oid)::text FROM pg_class`,
	"server": `SELECT version(), current_setting('server_encoding'), current_setting('lc_collate', true), current_setting('lc_ctype', true),
		pg_control_checkpoint()::text IS NOT NULL`,
}

func catalogSnapshot(t *testing.T, ctx context.Context, srv *Server, dataDir string) map[string][]string {
	t.Helper()
	snap := map[string][]string{}
	for _, db := range []string{"postgres", DefaultDatabase} {
		conn, err := pgx.Connect(ctx, srv.URL(db))
		if err != nil {
			t.Fatal(err)
		}
		for name, q := range catalogQueries {
			rows, err := conn.Query(ctx, q)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for rows.Next() {
				vals, err := rows.Values()
				if err != nil {
					t.Fatal(err)
				}
				var parts []string
				for _, v := range vals {
					parts = append(parts, strings.ReplaceAll(toString(v), dataDir, "<DATA>"))
				}
				snap[db+"/"+name] = append(snap[db+"/"+name], strings.Join(parts, "|"))
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
		}
		_ = conn.Close(ctx)
	}
	return snap
}

func toString(v any) string {
	return strings.TrimSpace(strings.NewReplacer("\n", " ", "\t", " ").Replace(fmt.Sprint(v)))
}

func startTimed(t *testing.T, ctx context.Context, cfg Config) (*Server, time.Duration) {
	t.Helper()
	t0 := clock.MonoNow()
	if err := Initdb(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv, clock.Since(t0)
}

func TestTemplateClusterMatchesInitdb(t *testing.T) {
	dir := t.TempDir()
	tmplRoot := filepath.Join(dir, "templates")
	t.Setenv("HS_PGTEMPLATE_DIR", tmplRoot)
	t.Setenv("HS_NO_CACHE", "")
	ctx := context.Background()

	snaps := map[string]map[string][]string{}
	for _, run := range []struct{ name, mode string }{
		{"initdb", ""}, {"template-miss", "1"}, {"template-hit", "1"}, {"template-verify", "verify"},
	} {
		t.Setenv("HS_PGTEMPLATE", run.mode)
		cfg := templateTestConfig(t, dir, run.name)
		srv, took := startTimed(t, ctx, cfg)
		t.Logf("%s: initdb+start %s", run.name, took.Round(time.Millisecond))
		snaps[run.name] = catalogSnapshot(t, ctx, srv, cfg.DataDir)
		if err := srv.Stop(); err != nil {
			t.Fatal(err)
		}
	}
	ents, err := os.ReadDir(tmplRoot)
	if err != nil {
		t.Fatal(err)
	}
	var tmpls []string
	for _, e := range ents {
		if e.Name() != "keys" {
			tmpls = append(tmpls, e.Name())
		}
	}
	if len(tmpls) != 1 {
		t.Fatalf("template root has templates %v, want 1", tmpls)
	}
	want := snaps["initdb"]
	if len(want["postgres/pg_collation"]) == 0 || len(want["postgres/pg_settings"]) == 0 || len(want["postgres/pg_available_extension_versions"]) == 0 {
		t.Fatalf("empty catalog snapshot: %v", want)
	}
	for name, got := range snaps {
		for k, rows := range want {
			if strings.Join(got[k], "\n") != strings.Join(rows, "\n") {
				t.Errorf("%s: %s differs from initdb:\n got %v\nwant %v", name, k, got[k], rows)
			}
		}
		if len(got) != len(want) {
			t.Errorf("%s: %d snapshot keys, want %d", name, len(got), len(want))
		}
	}
}

func TestTemplateBypassAndVerify(t *testing.T) {
	dir := t.TempDir()
	tmplRoot := filepath.Join(dir, "templates")
	t.Setenv("HS_PGTEMPLATE_DIR", tmplRoot)
	ctx := context.Background()

	t.Setenv("HS_PGTEMPLATE", "1")
	t.Setenv("HS_NO_CACHE", "1")
	cfg := templateTestConfig(t, dir, "nocache")
	if err := Initdb(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tmplRoot); !os.IsNotExist(err) {
		t.Fatalf("HS_NO_CACHE=1 touched the template root: %v", err)
	}

	t.Setenv("HS_NO_CACHE", "")
	cfg = templateTestConfig(t, dir, "clone")
	if err := Initdb(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	key, err := TemplateKey(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := filepath.Join(tmplRoot, key)
	if err := VerifyTemplate(ctx, cfg, tmpl); err != nil {
		t.Fatalf("fresh template does not verify: %v", err)
	}

	f := filepath.Join(tmpl, "postgresql.conf")
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, append(b, "# tampered\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HS_PGTEMPLATE", "verify")
	err = Initdb(ctx, templateTestConfig(t, dir, "tampered"))
	if err == nil || !strings.Contains(err.Error(), "postgresql.conf: contents differ") {
		t.Fatalf("verify mode on a tampered template: err = %v", err)
	}
}

func TestTemplateKeyInputs(t *testing.T) {
	t.Setenv("HS_PGTEMPLATE_DIR", t.TempDir())
	cfg := templateTestConfig(t, t.TempDir(), "k")
	base, err := TemplateKey(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(Config) Config{
		"locale": func(c Config) Config { c.Locale = "C"; return c },
		"user":   func(c Config) Config { c.User = "other"; return c },
	} {
		k, err := TemplateKey(mod(cfg))
		if err != nil {
			t.Fatal(err)
		}
		if k == base {
			t.Errorf("%s does not change the template key", name)
		}
	}
	again, err := TemplateKey(Config{BinDir: cfg.BinDir, DataDir: "/elsewhere", Port: 1})
	if err != nil {
		t.Fatal(err)
	}
	if again != base {
		t.Errorf("data dir or port changed the key: %s vs %s", again, base)
	}

	fake := filepath.Join(t.TempDir(), "pg")
	src := filepath.Join(cfg.BinDir, "..")
	if exec.Command("/bin/cp", "-c", "-R", src, fake).Run() != nil {
		if out, err := exec.Command("/bin/cp", "-R", src, fake).CombinedOutput(); err != nil {
			t.Fatalf("copy installation: %v: %s", err, out)
		}
	}
	fc := cfg
	fc.BinDir = filepath.Join(fake, "bin")
	prev, err := TemplateKey(fc)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := shareDir(fc.BinDir)
	if err != nil {
		t.Fatal(err)
	}
	rel := func(p string) string { r, _ := filepath.Rel(fake, p); return r }
	changes := []string{"bin/initdb", "bin/postgres", rel(filepath.Join(sd, "postgres.bki"))}
	for _, pattern := range []string{"extension/plpgsql*.sql", "timezone/*/Berlin", "tsearch_data/*.stop"} {
		m, _ := filepath.Glob(filepath.Join(sd, pattern))
		if len(m) == 0 {
			t.Fatalf("no share file matches %s", pattern)
		}
		changes = append(changes, rel(m[0]))
	}
	libs, err := linkedLibs([]string{filepath.Join(fc.BinDir, "postgres")})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range libs {
		if strings.Contains(filepath.Base(l), "icu") && strings.HasPrefix(l, fake) {
			changes = append(changes, rel(l))
		}
	}
	for _, f := range changes {
		fh, err := os.OpenFile(filepath.Join(fake, f), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fh.WriteString("x")
		_ = fh.Close()
		k, err := TemplateKey(fc)
		if err != nil {
			t.Fatal(err)
		}
		if k == prev {
			t.Errorf("changing %s does not change the template key", f)
		}
		if fresh := freshTemplateKey(t, fc); k != fresh {
			t.Errorf("after changing %s the memoised key %s != fresh %s", f, k, fresh)
		}
		prev = k
	}
	t.Logf("key covers %v", changes)
}

func freshTemplateKey(t *testing.T, c Config) string {
	t.Helper()
	in, err := gatherKeyInputs(c.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	libs, err := linkedLibs(in.bins)
	if err != nil {
		t.Fatal(err)
	}
	k, err := contentKey(in, libs)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestTemplateKeyMemo(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HS_PGTEMPLATE_DIR", root)
	cfg := templateTestConfig(t, t.TempDir(), "k")
	first, err := TemplateKey(cfg)
	if err != nil {
		t.Fatal(err)
	}
	memos, _ := filepath.Glob(filepath.Join(root, "keys", "*.json"))
	if len(memos) != 1 {
		t.Fatalf("want one key memo, got %v", memos)
	}
	hit, err := TemplateKey(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if fresh := freshTemplateKey(t, cfg); first != fresh || hit != fresh {
		t.Errorf("miss %s, memo hit %s, fresh %s", first, hit, fresh)
	}
}

func TestParseLinkedLibs(t *testing.T) {
	ldd := "\tlinux-vdso.so.1 (0x00007ffd)\n\tlibicuuc.so.72 => /lib/x86_64-linux-gnu/libicuuc.so.72 (0x00007f)\n" +
		"\tlibc.so.6 => /lib/x86_64-linux-gnu/libc.so.6 (0x00007f)\n\t/lib64/ld-linux-x86-64.so.2 (0x00007f)\n"
	if got, want := strings.Join(parseLdd(ldd), " "), "/lib/x86_64-linux-gnu/libicuuc.so.72 /lib/x86_64-linux-gnu/libc.so.6 /lib64/ld-linux-x86-64.so.2"; got != want {
		t.Errorf("parseLdd = %q, want %q", got, want)
	}
	otool := "/x/bin/postgres:\n\t@loader_path/../lib/libicuuc.79.dylib (compatibility version 79.0.0)\n\t/usr/lib/libSystem.B.dylib (compatibility version 1.0.0)\n"
	deps := parseOtool(otool)
	if got, want := strings.Join(deps, " "), "@loader_path/../lib/libicuuc.79.dylib /usr/lib/libSystem.B.dylib"; got != want {
		t.Errorf("parseOtool = %q, want %q", got, want)
	}
	if got := resolveDyld(deps[0], "/x/bin"); got != "/x/lib/libicuuc.79.dylib" {
		t.Errorf("resolveDyld = %q", got)
	}
}
