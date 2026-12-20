package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

// snapshot build | restore: recall snapshots (plan P3.7). A build replays a list of scenarios with the
// Python reference into one cluster, then writes a pg_dump -Fc archive to the snapshot cache (outside git)
// and its sha256 and the sha256 of its canonical hsdump to a lock file (in git). A restore loads the
// archive into a fresh cluster and, with --verify, checks both hashes against the lock.

type snapshotSpec struct {
	T0         string `yaml:"t0"`
	Recordings string `yaml:"recordings"`
	Snapshots  map[string]struct {
		Profile string `yaml:"profile"`
	} `yaml:"snapshots"`
	Scenarios []string `yaml:"scenarios"`
}

type snapshotLock struct {
	Snapshots map[string]*snapshotEntry `json:"snapshots"`
}

type snapshotEntry struct {
	File         string         `json:"file"`
	Bytes        int64          `json:"bytes"`
	DumpSHA256   string         `json:"dump_sha256"`
	HsdumpSHA256 string         `json:"hsdump_sha256"`
	T0           string         `json:"t0"`
	Spec         string         `json:"spec"`
	Profile      string         `json:"profile"`
	Recordings   string         `json:"recordings"`
	Scenarios    []string       `json:"scenarios"`
	Rows         map[string]int `json:"rows"`
	VectorIdx    int            `json:"vector_indexes"`
}

func snapshotCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: hsrun snapshot build|restore [flags]")
	}
	switch args[0] {
	case "build":
		return snapshotBuild(args[1:])
	case "restore":
		return snapshotRestore(args[1:])
	}
	return fmt.Errorf("snapshot: unknown subcommand %q", args[0])
}

// snapshotCache is where archives live: $HSRUN_SNAPSHOT_DIR, else runs/cache/snapshots.
func snapshotCache(root, flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if v := os.Getenv("HSRUN_SNAPSHOT_DIR"); v != "" {
		return v
	}
	return filepath.Join(root, "runs", "cache", "snapshots")
}

const defaultSnapshotLock = "testdata/recall/fixtures/snapshots.lock"

func snapshotBuild(args []string) error {
	fs := flag.NewFlagSet("snapshot build", flag.ExitOnError)
	specPath := fs.String("spec", "testdata/recall/scenarios/public-build.yaml", "build spec")
	name := fs.String("name", "", "snapshot name in the spec (required)")
	out := fs.String("out", "", "scratch directory, recreated (default runs/snapshot-<name>)")
	cache := fs.String("cache", "", "archive directory (default $HSRUN_SNAPSHOT_DIR or runs/cache/snapshots)")
	lockPath := fs.String("lock", defaultSnapshotLock, "lock file to update")
	cross := fs.Bool("cross-platform", false, "the recordings come from another platform: a consolidation prompt may list a fact's closest observations in another order (H-70)")
	_ = fs.Parse(args)
	root, err := repoRoot()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(*specPath)
	if err != nil {
		return err
	}
	var spec snapshotSpec
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&spec); err != nil {
		return fmt.Errorf("%s: %w", *specPath, err)
	}
	snap, ok := spec.Snapshots[*name]
	if !ok {
		return fmt.Errorf("%s: no snapshot %q", *specPath, *name)
	}
	if _, err := clock.Parse(spec.T0); err != nil {
		return fmt.Errorf("%s: t0: %w", *specPath, err)
	}
	if *out == "" {
		*out = filepath.Join(root, "runs", "snapshot-"+*name)
	}
	f := runFlags{profile: snap.Profile, server: kindPython, scenarios: strings.Join(spec.Scenarios, ","),
		out: *out, mode: string(replay.ModeReplay), recordings: filepath.Join(root, spec.Recordings),
		locale: "en_US.UTF-8", timeout: 10 * time.Minute, delay: 150 * time.Millisecond, hybridClaim: claimPorted, closestOrder: *cross}
	s, err := newSession(f)
	if err != nil {
		return err
	}
	if s.real {
		return fmt.Errorf("profile %s runs on the real clock; a snapshot is built on the harness clock", snap.Profile)
	}
	ctx, stop := signalContext()
	defer stop()
	defer s.close()
	if err := s.prepare(ctx); err != nil {
		return err
	}
	slices.SortStableFunc(s.scens, func(a, b *scenario.Scenario) int { return a.T0.Compare(b.T0) })
	if s.shared, err = s.startPG(ctx, s.outDir, s.scens[0].T0); err != nil {
		return err
	}
	cluster := s.shared
	defer func() {
		if cluster != nil {
			cluster.close()
		}
	}()
	var failed []string
	for _, sc := range s.scens {
		rf := s.execute(ctx, sc, filepath.Join(s.outDir, sc.Name), s.mode)
		if rf.Proxy != nil && rf.Proxy.ClosestTwins > 0 {
			fmt.Printf("   %d chat requests answered by the recording with their closest observations in another order\n", rf.Proxy.ClosestTwins)
		}
		if rf.Error != "" || rf.Misses > 0 {
			failed = append(failed, fmt.Sprintf("%s: misses %d, error %q", sc.Name, rf.Misses, rf.Error))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("snapshot %s: %d scenarios failed:\n  %s", *name, len(failed), strings.Join(failed, "\n  "))
	}
	entry := &snapshotEntry{File: *name + ".dump", T0: spec.T0, Spec: filepath.ToSlash(*specPath),
		Profile: snap.Profile, Recordings: spec.Recordings}
	for _, sc := range s.scens {
		entry.Scenarios = append(entry.Scenarios, sc.Name)
	}
	if entry.Rows, entry.VectorIdx, err = snapshotCounts(ctx, cluster.db, s.schema); err != nil {
		return err
	}
	cluster.close()
	cluster = nil

	dir := snapshotCache(root, *cache)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	archive := filepath.Join(dir, entry.File)
	hsdumpDir := filepath.Join(s.outDir, "hsdump")
	if err := pgDumpCmd([]string{"--pgdata", filepath.Join(s.outDir, "pgdata"), "--out", archive + ".tmp",
		"--hsdump", hsdumpDir, "--t0", spec.T0}); err != nil {
		return err
	}
	if err := os.Rename(archive+".tmp", archive); err != nil {
		return err
	}
	if entry.DumpSHA256, entry.Bytes, err = fileSHA256(archive); err != nil {
		return err
	}
	if entry.HsdumpSHA256, err = hsdumpSHA256(hsdumpDir); err != nil {
		return err
	}
	if err := updateSnapshotLock(*lockPath, *name, entry); err != nil {
		return err
	}
	fmt.Printf("snapshot %s: %s (%d bytes)\n  dump_sha256   %s\n  hsdump_sha256 %s\n  rows %v, vector indexes %d\n",
		*name, archive, entry.Bytes, entry.DumpSHA256, entry.HsdumpSHA256, entry.Rows, entry.VectorIdx)
	return nil
}

// snapshotCounts are the lock's summary: rows per recall table and memory_units per fact_type, and the
// number of per-bank vector indexes.
func snapshotCounts(ctx context.Context, db *pgx.Conn, schema string) (map[string]int, int, error) {
	rows := map[string]int{}
	for _, t := range []string{"banks", "documents", "chunks", "memory_units", "memory_links", "entities", "unit_entities"} {
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{schema, t}.Sanitize()).Scan(&n); err != nil {
			return nil, 0, err
		}
		rows[t] = n
	}
	r, err := db.Query(ctx, "SELECT fact_type, count(*) FROM "+pgx.Identifier{schema, "memory_units"}.Sanitize()+" GROUP BY 1")
	if err != nil {
		return nil, 0, err
	}
	for r.Next() {
		var ft string
		var n int
		if err := r.Scan(&ft, &n); err != nil {
			return nil, 0, err
		}
		rows["memory_units."+ft] = n
	}
	if err := r.Err(); err != nil {
		return nil, 0, err
	}
	var idx int
	err = db.QueryRow(ctx, "SELECT count(*) FROM pg_indexes WHERE schemaname = $1 AND indexname LIKE 'idx_mu_emb_%'", schema).Scan(&idx)
	return rows, idx, err
}

func snapshotRestore(args []string) error {
	fs := flag.NewFlagSet("snapshot restore", flag.ExitOnError)
	name := fs.String("name", "", "snapshot name in the lock (required)")
	verify := fs.String("verify", defaultSnapshotLock, "lock file whose hashes the archive and the restored database must match")
	cache := fs.String("cache", "", "archive directory (default $HSRUN_SNAPSHOT_DIR or runs/cache/snapshots)")
	keep := fs.String("keep", "", "keep the restored cluster's data directory here (must not exist)")
	_ = fs.Parse(args)
	if *name == "" {
		return errors.New("--name is required")
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	lock, err := readSnapshotLock(*verify)
	if err != nil {
		return err
	}
	entry := lock.Snapshots[*name]
	if entry == nil {
		return fmt.Errorf("%s: no snapshot %q", *verify, *name)
	}
	archive := filepath.Join(snapshotCache(root, *cache), entry.File)
	sum, _, err := fileSHA256(archive)
	if err != nil {
		return fmt.Errorf("%w (build it: hsrun snapshot build --spec %s --name %s)", err, entry.Spec, *name)
	}
	var errs []error
	if sum != entry.DumpSHA256 {
		errs = append(errs, fmt.Errorf("dump_sha256 %s, lock %s", sum, entry.DumpSHA256))
	}
	fmt.Printf("snapshot %s: dump_sha256 %s\n", *name, sum)

	work, err := os.MkdirTemp(filepath.Join(root, "runs"), "snapshot-restore-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	dataDir := filepath.Join(work, "pgdata")
	if *keep != "" {
		dataDir = *keep
	}
	got, err := restoreAndHash(context.Background(), root, archive, dataDir, entry.T0, work)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	fmt.Printf("snapshot %s: hsdump_sha256 %s\n", *name, got)
	if got != entry.HsdumpSHA256 {
		errs = append(errs, fmt.Errorf("hsdump_sha256 %s, lock %s", got, entry.HsdumpSHA256))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("snapshot %s does not match %s: %w", *name, *verify, err)
	}
	fmt.Printf("snapshot %s: matches %s\n", *name, *verify)
	return nil
}

// restoreAndHash restores archive into a fresh cluster in dataDir and returns the canonical hsdump sha256.
func restoreAndHash(ctx context.Context, root, archive, dataDir, t0s, work string) (string, error) {
	t0, err := clock.Parse(t0s)
	if err != nil {
		return "", err
	}
	bin, err := pgctl.FindBinDir()
	if err != nil {
		return "", err
	}
	port, err := pgctl.FreePort()
	if err != nil {
		return "", err
	}
	cfg := pgctl.Config{BinDir: bin, DataDir: dataDir, ConfFile: filepath.Join(root, "harness", "pg", "postgresql.exact.conf"),
		Port: port, LogPath: filepath.Join(work, "postgres.log")}
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		return "", err
	}
	pg, err := pgctl.Start(ctx, cfg)
	if err != nil {
		return "", err
	}
	defer func() { _ = pg.Stop() }()
	if err := pgRestore(ctx, bin, pg.DatabaseURL(), archive, filepath.Join(work, "pg_restore.log")); err != nil {
		return "", err
	}
	conn, err := pgx.Connect(ctx, pg.DatabaseURL())
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close(ctx) }()
	tcfg, err := dump.LoadConfig(filepath.Join(root, "harness", "dump", "tables.yaml"))
	if err != nil {
		return "", err
	}
	res, err := dump.Dump(ctx, conn, dump.Options{Schema: "public", T0: t0, Config: tcfg})
	if err != nil {
		return "", err
	}
	dir := filepath.Join(work, "hsdump")
	if err := res.Write(dir); err != nil {
		return "", err
	}
	return hsdumpSHA256(dir)
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// hsdumpSHA256 hashes a canonical dump directory: "<file> <sha256>\n" per file in name order.
// labels.json maps live ids to labels, so it differs between builds of equal content and is left out.
func hsdumpSHA256(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, e := range entries {
		if !e.Type().IsRegular() || e.Name() == "labels.json" {
			continue
		}
		sum, _, err := fileSHA256(filepath.Join(dir, e.Name()))
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "%s %s\n", e.Name(), sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readSnapshotLock(path string) (*snapshotLock, error) {
	lock := &snapshotLock{Snapshots: map[string]*snapshotEntry{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return lock, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, lock); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return lock, nil
}

func updateSnapshotLock(path, name string, e *snapshotEntry) error {
	lock, err := readSnapshotLock(path)
	if err != nil {
		return err
	}
	lock.Snapshots[name] = e
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeFile(path, lock)
}
