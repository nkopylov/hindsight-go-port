package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/harness/schemaref"
)

const rehearsalDim = 1536

// rehearseOverlay checks the migration overlay on real upstream revisions (P6.20):
//
//	(r1) the FROM reference migrates an empty database; its canonical dump equals the committed
//	     snapshot testdata/schema/rehearsal-<FROM>/py-<FROM>-1536.canon.sql;
//	(r2) the port starts on it with the overlay in migrations/ of that directory, or with the embedded
//	     chain when the directory has none, and applies every file;
//	(r3) the canonical dump and alembic_version then equal those of the TO reference migrating an
//	     empty database (both dumps taken now by the same pg_dump);
//	(r4) a second port start applies 0 files;
//	(r5) the TO reference started on the overlaid database applies no revision, reports no
//	     mismatch and leaves the dump unchanged.
//
// The reference sources of FROM and TO are read from git in reference/ and run in the reference venv.
func (g *gate) rehearseOverlay(spec, runDir string) error {
	from, to, ok := strings.Cut(spec, "..")
	if !ok || from == "" || to == "" {
		return fmt.Errorf("-rehearse-overlay %q: want FROM..TO", spec)
	}
	ctx := context.Background()
	if err := g.setup(ctx, runDir); err != nil {
		return err
	}
	defer func() { _ = g.srv.Stop() }()
	dir := filepath.Join(g.root, "testdata", "schema", "rehearsal-"+strings.TrimPrefix(from, "v"))
	src := map[string]string{}
	for _, ref := range []string{from, to} {
		var err error
		if src[ref], err = g.archive(ctx, ref); err != nil {
			return err
		}
	}

	fromURL, err := g.db(ctx, "r_from")
	if err != nil {
		return err
	}
	if err := g.refMigrate(ctx, src[from], fromURL); err != nil {
		return fmt.Errorf("%s reference: %w", from, err)
	}
	base, err := g.version(ctx, fromURL)
	if err != nil {
		return err
	}
	snapshot, err := g.canonical(ctx, fromURL)
	if err != nil {
		return err
	}
	snapName := fmt.Sprintf("py-%s-%d.canon.sql", strings.TrimPrefix(from, "v"), rehearsalDim)
	committed, _ := os.ReadFile(filepath.Join(dir, snapName))
	g.check("(r1) "+from+" snapshot", string(committed) == snapshot, "alembic %s; canonical dump equals %s: %v (fresh dump: %s)",
		base, filepath.Join("testdata", "schema", filepath.Base(dir), snapName), string(committed) == snapshot, g.save(snapName, snapshot))

	def, err := schema.DefaultOverlay()
	if err != nil {
		return err
	}
	ov := def
	if _, err := os.Stat(filepath.Join(dir, "migrations")); err == nil {
		if ov, err = schema.LoadOverlay(os.DirFS(dir), "migrations", base); err != nil {
			return err
		}
	} else if def.Base != base {
		return fmt.Errorf("%s has no migrations/ and the embedded chain starts at %s, not %s", dir, def.Base, base)
	}
	var files []string
	for _, m := range ov.Migrations {
		files = append(files, m.File)
	}
	actions, applied, err := g.overlayStart(ctx, fromURL, ov)
	g.check("(r2) overlay", err == nil && fmt.Sprint(actions) == "[upgrade]" && slices.Equal(applied, files),
		"port start on %s: %v, applied %v of %v, err %v", base, actions, applied, files, err)
	after, err := g.canonical(ctx, fromURL)
	if err != nil {
		return err
	}
	overlaid, err := g.version(ctx, fromURL)
	if err != nil {
		return err
	}

	toURL, err := g.db(ctx, "r_to")
	if err != nil {
		return err
	}
	if err := g.refMigrate(ctx, src[to], toURL); err != nil {
		return fmt.Errorf("%s reference: %w", to, err)
	}
	want, err := g.canonical(ctx, toURL)
	if err != nil {
		return err
	}
	head, err := g.version(ctx, toURL)
	if err != nil {
		return err
	}
	same := after == want && overlaid == head && head == ov.Head()
	detail := fmt.Sprintf("%d bytes", len(want))
	if after != want {
		detail = fmt.Sprintf("diff -u %s %s", g.save("to-"+to+".sql", want), g.save("overlaid-"+from+".sql", after))
	}
	g.check("(r3) dump after overlay = "+to+" snapshot", same, "alembic %s / %s / chain head %s; dumps equal: %v (%s)",
		overlaid, head, ov.Head(), after == want, detail)
	if head == def.Head() {
		golden, err := os.ReadFile(filepath.Join(g.root, "testdata", "schema", "py-1536.canon.sql"))
		if err != nil {
			return err
		}
		g.check("(r3) "+to+" snapshot = testdata/schema/py-1536.canon.sql", string(golden) == want, "equal: %v", string(golden) == want)
	}

	actions, applied, err = g.overlayStart(ctx, fromURL, ov)
	g.check("(r4) restart", err == nil && fmt.Sprint(actions) == "[verify]" && len(applied) == 0,
		"second port start: %v, %d files applied, err %v", actions, len(applied), err)

	env, err := g.env(fromURL, profile)
	if err != nil {
		return err
	}
	res, err := g.r.Start(ctx, schemaref.Py, env.With("HS_REF_SRC="+src[to]), fromURL, "public", rehearsalDim)
	var bad []string
	if err != nil {
		bad = append(bad, fmt.Sprintf("%s reference start failed: %v", to, err))
	}
	for _, needle := range rollbackRe {
		if n := strings.Count(res.Log, needle); n > 0 {
			bad = append(bad, fmt.Sprintf("%d × %q", n, needle))
		}
	}
	if again, err := g.canonical(ctx, fromURL); err != nil {
		return err
	} else if again != after {
		bad = append(bad, "dump changed")
	}
	g.check("(r5) "+to+" reference on the overlaid database", len(bad) == 0, "%s", orNone(bad))
	return nil
}

// archive extracts the server package of ref from reference/ and returns the directory to import it from.
func (g *gate) archive(ctx context.Context, ref string) (string, error) {
	dir := filepath.Join(g.runDir, "src-"+ref)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tar := filepath.Join(g.runDir, "src-"+ref+".tar")
	for _, argv := range [][]string{
		{"git", "-C", filepath.Join(g.root, "reference"), "archive", "--format=tar", "-o", tar, ref, "hindsight-api-slim/hindsight_api"},
		{"tar", "-xf", tar, "-C", dir},
	} {
		if out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("%s: %v\n%s", strings.Join(argv, " "), err, out)
		}
	}
	return filepath.Join(dir, "hindsight-api-slim"), os.Remove(tar)
}

func (g *gate) refMigrate(ctx context.Context, src, dbURL string) error {
	env, err := g.env(dbURL, profile)
	if err != nil {
		return err
	}
	_, err = g.r.Start(ctx, schemaref.Py, env.With("HS_REF_SRC="+src), dbURL, "public", rehearsalDim)
	return err
}

func (g *gate) overlayStart(ctx context.Context, dbURL string, ov *schema.Overlay) ([]schema.Action, []string, error) {
	var applied []string
	actions, err := schema.Startup(ctx, dbURL, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: rehearsalDim,
		RunMigrations: true, Overlay: ov, OnApply: func(_, file string) { applied = append(applied, file) }})
	return actions, applied, err
}

func (g *gate) version(ctx context.Context, dbURL string) (string, error) {
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close(ctx) }()
	var v string
	return v, conn.QueryRow(ctx, "SELECT string_agg(version_num, ',') FROM public.alembic_version").Scan(&v)
}
