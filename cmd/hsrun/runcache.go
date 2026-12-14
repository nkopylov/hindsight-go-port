package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/recallcmp"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
	"github.com/nkopylov/hindsight-go-port/internal/harness/runcache"
	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

// Result cache of run and repeat (INF.2, INF.4): a run on the harness clock is a pure function of its
// inputs, so a green result is stored under the sha256 of every input and restored instead of run
// again. Go and hybrid runs add the sha256 of every binary they start.

type cacheFlags struct {
	dir     string
	off     bool
	verify  int
	keyOnly bool
}

func (c *cacheFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&c.dir, "cache", "", "result cache directory (INF.2; INF.4: --server go and hybrid with --go-bin and --front-bin), off when empty; the gates pass "+runcache.DefaultDir())
	fs.BoolVar(&c.off, "no-cache", false, "bypass the result cache (also HS_NO_CACHE=1)")
	fs.IntVar(&c.verify, "cache-verify", 0, "on a cache hit, also run N randomly chosen scenarios fresh and fail unless each equals its cached run (compare with SQL, 0 misses; record modes: same fixtures)")
	fs.BoolVar(&c.keyOnly, "cache-key", false, "print the cache key and its inputs as JSON and exit")
}

// resultCache is the cache of one invocation; the key covers every scenario of it.
type resultCache struct {
	c     runcache.Cache
	key   *runcache.Key
	sum   string
	flags cacheFlags
}

// openCache returns the invocation's cache, or nil when the cache is off or the run is not a pure
// function of its inputs (the reason is printed).
func (s *session) openCache(ctx context.Context, c cacheFlags, cmd string) (*resultCache, error) {
	return openResultCache(c, s.uncacheable(), func() (*runcache.Key, error) { return s.cacheKey(ctx, cmd) })
}

// openResultCache: nil when the cache is off or why names a reason the result is not cacheable.
func openResultCache(c cacheFlags, why string, key func() (*runcache.Key, error)) (*resultCache, error) {
	if !c.keyOnly && (c.dir == "" || c.off || runcache.Disabled()) {
		if c.dir != "" {
			fmt.Println("cache: off (--no-cache or HS_NO_CACHE=1)")
		}
		return nil, nil
	}
	if why != "" {
		if c.keyOnly {
			return nil, fmt.Errorf("cache: not used: %s", why)
		}
		fmt.Printf("cache: not used: %s\n", why)
		return nil, nil
	}
	k, err := key()
	if err != nil {
		return nil, fmt.Errorf("cache key: %w", err)
	}
	return &resultCache{c: runcache.Cache{Dir: c.dir}, key: k, sum: k.Sum(), flags: c}, nil
}

// uncacheable names why this invocation's result is not a pure function of its inputs, or is "".
func (s *session) uncacheable() string {
	switch {
	case s.flags.server != kindPython && s.flags.goBin == "":
		return "--server " + s.flags.server + " without --go-bin (the default builds the worktree during the run)"
	case s.flags.server == kindHybrid && s.flags.frontBin == "":
		return "--server hybrid without --front-bin (the default builds the worktree during the run)"
	case s.real:
		return "real-clock profile"
	case !s.flags.dropPGData:
		return "needs --drop-pgdata"
	case s.flags.budgetUSD > 0 && s.mode != replay.ModeReplay:
		return "spend cap set for a record mode"
	}
	if s.mode != replay.ModeReplay {
		if s.store.Root != filepath.Join(s.outDir, "fixtures") {
			return "a record mode writing fixtures outside --out"
		}
		up := s.flags.upstream
		if up == "" && s.mock {
			up = "devstub"
		}
		if up != "devstub" && up != "fake" {
			return "a record mode against upstream " + up
		}
	}
	if s.store.Private() {
		return "private corpus"
	}
	for i, sc := range s.scens {
		if strings.HasPrefix(sc.Corpus, "private") || slices.Contains(strings.Split(filepath.ToSlash(s.scenPath[i]), "/"), "private") {
			return "private scenario " + sc.Name
		}
	}
	return ""
}

func (s *session) scenarioStore(sc *scenario.Scenario) replay.Store {
	st := s.store
	if st.Corpus == "" {
		st.Corpus = sc.Corpus
	}
	if st.Corpus == "" {
		st.Corpus = "smoke"
	}
	return st
}

// cacheKey hashes every input of a Python run: what is run (command, flags, profile, scenarios,
// queries, seed, recordings), the harness files hsrun reads, the reference (.venv-ref, refpatch
// lock), the clock (libfaketime, shim), Postgres (binaries, libraries, share, harness/pg) and hsrun.
func (s *session) cacheKey(ctx context.Context, cmd string) (*runcache.Key, error) {
	k := &runcache.Key{}
	var errs []error
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	flags := map[string]any{
		"profile": s.flags.profile, "server": s.flags.server, "mode": string(s.mode), "corpus": s.flags.corpus,
		"upstream": s.flags.upstream, "reply_order": s.flags.replyOrder, "reply_delay": s.flags.delay.String(),
		"quiesce_timeout": s.flags.timeout.String(), "pg_locale": s.flags.locale, "python_hash_seed": s.flags.hashSeed,
		"permute_insert_order": s.flags.permuteInsert, "reverse_unordered": s.flags.reverseUnordered,
		"drop_pgdata": s.flags.dropPGData, "invariants_each_step": s.flags.invEachStep,
		"fixtures_in_out": s.store.Root == filepath.Join(s.outDir, "fixtures"), "perturbation": s.perturb,
	}
	if s.flags.server == kindHybrid {
		flags["hybrid_go_claim"] = s.flags.hybridClaim
		if !s.flags.hybridPyWorker {
			flags["hybrid_python_worker"] = false
		}
	}
	fb, _ := json.Marshal(flags)
	add(k.Value("command", cmd))
	add(k.Value("flags", string(fb)))
	add(k.Value("profile", profileValue(s.profile)))
	for i, sc := range s.scens {
		add(k.File(fmt.Sprintf("scenario/%02d/%s", i, filepath.Base(s.scenPath[i])), s.scenPath[i]))
		if s.mode == replay.ModeReplay {
			st := s.scenarioStore(sc)
			for _, name := range []string{sc.Name, replay.StartupScenario} {
				dir, err := st.ScenarioDir(name)
				add(err)
				add(k.Tree(fmt.Sprintf("recordings/%02d/%s/%s", i, st.Corpus, name), dir))
			}
		}
	}
	for i, qp := range strings.Split(s.flags.queries, ",") {
		if qp = strings.TrimSpace(qp); qp != "" {
			add(k.File(fmt.Sprintf("queries/%02d", i), qp))
		}
	}
	if s.flags.seed != "" {
		add(k.File("seed", s.flags.seed))
	} else {
		add(k.Value("seed", ""))
	}
	add(s.tools.commonKey(k))
	add(goKey(k, s.flags.server, s.flags.goBin, s.flags.frontBin))
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return k, ctx.Err()
}

// goKey adds the binaries a go or hybrid run starts (hindsight-api; hsfront for hybrid) and the CPU
// count the Go server sizes its defaults by; nothing for a Python run.
func goKey(k *runcache.Key, server, goBin, frontBin string) error {
	if server == kindPython {
		return nil
	}
	errs := []error{k.File("go/hindsight-api", goBin), k.Value("go/ncpu", strconv.Itoa(runtime.NumCPU()))}
	if server == kindHybrid {
		errs = append(errs, k.File("go/hsfront", frontBin))
	}
	return errors.Join(errs...)
}

func profileValue(p *proc.Profile) string {
	var kv []string
	for _, key := range p.Keys {
		kv = append(kv, key+"="+p.Vals[key])
	}
	b, _ := json.Marshal(kv)
	return string(b)
}

// recall-compare loads one oracle namespace, and these are the tools/pyoracle files that takes;
// checkOracleSources fails a run that loads any other.
const recallOracleNamespaces = "temporal"

var recallOracleFiles = []string{"oracle_fns.py", "server.py", "temporal.py"}

func recallOracleKey(k *runcache.Key, root string) error {
	var errs []error
	for _, f := range recallOracleFiles {
		errs = append(errs, k.File("tools/pyoracle/"+f, filepath.Join(root, "tools", "pyoracle", f)))
	}
	return errors.Join(errs...)
}

// checkOracleSources takes the result of _ctl.info.
func checkOracleSources(info json.RawMessage) error {
	var got struct {
		Sources []string `json:"sources"`
	}
	if err := json.Unmarshal(info, &got); err != nil {
		return fmt.Errorf("_ctl.info: %w", err)
	}
	if !slices.Equal(got.Sources, recallOracleFiles) {
		return fmt.Errorf("the oracle loaded %v, the result cache keys %v: update recallOracleFiles", got.Sources, recallOracleFiles)
	}
	return nil
}

// recallCacheKey is the key of recall-compare --self: its flags, the profile, the files and the
// fixture trees it reads, the Python oracle, and commonKey.
func recallCacheKey(tl *tools, prof *proc.Profile, flags map[string]any, files, trees map[string]string) (*runcache.Key, error) {
	k := &runcache.Key{}
	fb, err := json.Marshal(flags)
	if err != nil {
		return nil, err
	}
	errs := []error{k.Value("command", "recall-compare --self"), k.Value("flags", string(fb)), k.Value("profile", profileValue(prof)),
		recallOracleKey(k, tl.Root)}
	for name, p := range files {
		errs = append(errs, k.File(name, p))
	}
	for name, p := range trees {
		errs = append(errs, k.Tree(name, p))
	}
	errs = append(errs, tl.commonKey(k))
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return k, nil
}

// recallHit prints the restored report of recall-compare --self; with --cache-verify it runs the
// same command fresh (--no-cache) into <out>.cache-verify and fails unless it succeeds with the same
// report.json, its timing and environment section "extra" aside.
func (rc *resultCache) recallHit(outDir string, args []string) error {
	var rep recallcmp.Report
	cached, err := os.ReadFile(filepath.Join(outDir, "report.json"))
	if err == nil {
		err = json.Unmarshal(cached, &rep)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("cache: restored entry %s unreadable (deleted): %w", rc.sum, err), rc.c.Delete(rc.sum))
	}
	fmt.Print(rep.Text())
	fmt.Printf("report: %s\n", filepath.Join(outDir, "report.json"))
	if rc.flags.verify <= 0 {
		return nil
	}
	vdir := outDir + ".cache-verify"
	ctx, stop := signalContext()
	defer stop()
	cmd := exec.CommandContext(ctx, os.Args[0], append(append([]string{"recall-compare"}, args...), "--out", vdir, "--no-cache")...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	runErr := cmd.Run()
	fresh, err := os.ReadFile(filepath.Join(vdir, "report.json"))
	if runErr == nil && err == nil {
		var a, b map[string]any
		err = errors.Join(json.Unmarshal(cached, &a), json.Unmarshal(fresh, &b))
		delete(a, "extra")
		delete(b, "extra")
		if err == nil && reflect.DeepEqual(a, b) {
			fmt.Println("cache-verify: fresh run equals the cached one")
			return os.RemoveAll(vdir)
		}
	}
	if err := rc.c.Delete(rc.sum); err != nil {
		return err
	}
	return fmt.Errorf("cache-verify: entry %s deleted: the fresh run (kept in %s) failed or has another report.json: %v", rc.sum, vdir, errors.Join(runErr, err))
}

// commonKey adds what every cached Python result depends on besides the run itself: the harness
// files hsrun reads, the reference (.venv-ref, refpatch lock), the reranker model, the clock
// (libfaketime, shim), Postgres and hsrun.
func (t *tools) commonKey(k *runcache.Key) error {
	var errs []error
	add := func(err error) { errs = append(errs, err) }
	for _, rel := range []string{"harness/dump", "harness/sql", "harness/pg", "harness/devstub", "harness/refpatch", "harness/faketime", "corpus/sdk-bodies"} {
		add(k.Tree(rel, filepath.Join(t.Root, filepath.FromSlash(rel))))
	}
	add(venvKey(k, t.RefPy))
	cache, err := t.flashrankCache()
	add(err)
	if err == nil {
		add(k.Tree("flashrank", cache))
	}
	add(k.File("faketime", t.Faketime))
	if t.Shim != "" {
		add(k.File("faketime-shim", t.Shim))
	}
	add(pgKey(k, t.PGBin))
	add(k.Value("pg/template", os.Getenv("HS_PGTEMPLATE")))
	exe, err := os.Executable()
	add(err)
	if err == nil {
		add(k.File("hsrun", exe))
	}
	uname, err := exec.Command("uname", "-sr").Output()
	add(err)
	home, _ := os.UserHomeDir()
	add(k.Value("platform", platform()+" "+strings.TrimSpace(string(uname))+" HOME="+home))
	return errors.Join(errs...)
}

// venvKey: the reference interpreter, the installed distributions (name and version, as pip
// freeze), every file of hindsight_api (the refpatches change it) and the top-level modules and
// .pth files of site-packages.
func venvKey(k *runcache.Key, refPy string) error {
	venv := filepath.Dir(filepath.Dir(refPy))
	if err := k.File("venv/pyvenv.cfg", filepath.Join(venv, "pyvenv.cfg")); err != nil {
		return err
	}
	exe, err := filepath.EvalSymlinks(refPy)
	if err != nil {
		return err
	}
	if err := k.File("venv/python", exe); err != nil {
		return err
	}
	sps, err := filepath.Glob(filepath.Join(venv, "lib", "python*", "site-packages"))
	if err != nil {
		return err
	}
	if len(sps) != 1 {
		return fmt.Errorf("%s: want one lib/python*/site-packages, found %d", venv, len(sps))
	}
	sp := sps[0]
	ents, err := os.ReadDir(sp)
	if err != nil {
		return err
	}
	var dists []string
	top := &runcache.Key{}
	for _, e := range ents {
		switch {
		case e.IsDir() && strings.HasSuffix(e.Name(), ".dist-info"):
			dists = append(dists, e.Name())
		case e.Type().IsRegular() && !strings.HasSuffix(e.Name(), ".pyc"):
			if err := top.File(e.Name(), filepath.Join(sp, e.Name())); err != nil {
				return err
			}
		}
	}
	slices.Sort(dists)
	if !slices.ContainsFunc(dists, func(d string) bool { return strings.HasPrefix(d, "hindsight_api_slim-") }) {
		return fmt.Errorf("%s: no hindsight_api_slim distribution", sp)
	}
	if err := k.Value("venv/dists", strings.Join(dists, "\n")); err != nil {
		return err
	}
	if err := k.Value("venv/site-packages-files", top.Sum()); err != nil {
		return err
	}
	return k.Tree("venv/hindsight_api", filepath.Join(sp, "hindsight_api"))
}

// pgKey: the server version, the server binary, pgvector (library, control file) and a metadata
// fingerprint of the binaries, libraries and share directory.
func pgKey(k *runcache.Key, bin string) error {
	out, err := exec.Command(filepath.Join(bin, "pg_config"), "--pkglibdir", "--sharedir").Output()
	if err != nil {
		return fmt.Errorf("pg_config: %w", err)
	}
	dirs := strings.Fields(string(out))
	if len(dirs) != 2 {
		return fmt.Errorf("pg_config --pkglibdir --sharedir: %q", out)
	}
	ver, err := exec.Command(filepath.Join(bin, "postgres"), "--version").Output()
	if err != nil {
		return fmt.Errorf("postgres --version: %w", err)
	}
	vec, err := filepath.Glob(filepath.Join(dirs[0], "vector.*"))
	if err != nil {
		return err
	}
	if len(vec) == 0 {
		return fmt.Errorf("%s: no pgvector library", dirs[0])
	}
	errs := []error{k.Value("pg/version", string(ver)), k.File("pg/postgres", filepath.Join(bin, "postgres")),
		k.File("pg/vector.control", filepath.Join(dirs[1], "extension", "vector.control")),
		k.Stat("pg/bin", bin), k.Stat("pg/pkglibdir", dirs[0]), k.Stat("pg/sharedir", dirs[1])}
	for _, v := range vec {
		errs = append(errs, k.File("pg/"+filepath.Base(v), v))
	}
	return errors.Join(errs...)
}

func (rc *resultCache) printKey() error {
	b, err := json.MarshalIndent(map[string]any{"schema": runcache.Schema, "key": rc.sum, "inputs": rc.key.Inputs()}, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

// restore recreates outDir from the entry; false on a miss (outDir is then empty).
func (rc *resultCache) restore(outDir string) (bool, error) {
	if err := os.RemoveAll(outDir); err != nil {
		return false, err
	}
	meta, err := rc.c.Get(rc.sum, outDir)
	if err != nil {
		if !errors.Is(err, runcache.ErrMiss) {
			return false, err
		}
		fmt.Printf("cache: miss %s\n", rc.sum)
		if err != runcache.ErrMiss {
			fmt.Printf("cache: %v\n", err)
		}
		if err := os.RemoveAll(outDir); err != nil {
			return false, err
		}
		return false, os.MkdirAll(outDir, 0o755)
	}
	fmt.Printf("cache: hit %s (%d files, stored %s from %s)\n", rc.sum, meta.Files, meta.Created.Format("2006-01-02T15:04:05Z"), meta.Origin)
	return true, nil
}

// store keeps outDir after a green result, pgdata and the top-level files named by skip aside.
func (rc *resultCache) store(outDir string, skip ...string) {
	meta := runcache.Meta{Created: time.Now().UTC(), Origin: outDir, Command: os.Args, Inputs: rc.key.Inputs()}
	skipFn := func(rel string, d fs.DirEntry) bool {
		return slices.Contains(skip, rel) || (d.IsDir() && d.Name() == "pgdata")
	}
	if err := rc.c.Put(rc.sum, outDir, meta, skipFn); err != nil {
		fmt.Printf("cache: not stored: %v\n", err)
		return
	}
	fmt.Printf("cache: stored %s\n", rc.sum)
}

// finishStore is finish, then a green result goes into the cache (without report.json, which names
// the output directory).
func finishStore(outDir string, sum *scenario.Summary, rc *resultCache) error {
	if err := finish(outDir, sum); err != nil || rc == nil {
		return err
	}
	rc.store(outDir, "report.json")
	return nil
}

// restoredSummary rebuilds the summary of a restored invocation exactly as the run would have: the
// run directories in run order, their misses and errors, and for repeat every pair compared.
func (s *session) restoredSummary(runs int) (*scenario.Summary, error) {
	sum := &scenario.Summary{}
	dirs := map[string][]string{}
	for k := 1; k <= max(runs, 1); k++ {
		for _, sc := range s.scens {
			dir := filepath.Join(s.outDir, sc.Name)
			if runs > 0 {
				dir = filepath.Join(s.outDir, fmt.Sprintf("run-%02d", k), sc.Name)
			}
			rf, err := scenario.LoadRun(dir)
			if err != nil {
				return nil, err
			}
			dirs[sc.Name] = append(dirs[sc.Name], dir)
			sum.Runs = append(sum.Runs, dir)
			sum.Misses += rf.Misses
			if rf.Error != "" {
				sum.Errors = append(sum.Errors, dir+": "+rf.Error)
			}
		}
	}
	if runs == 0 {
		sum.Identical = true
		return sum, nil
	}
	for _, sc := range s.scens {
		d := dirs[sc.Name]
		for i := range d {
			for j := i + 1; j < len(d); j++ {
				p, err := scenario.Compare(d[i], d[j], s.dumpCfg)
				if err != nil {
					return nil, err
				}
				sum.Pairs = append(sum.Pairs, p)
			}
		}
	}
	sum.Identical = len(sum.Errors) == 0 && sum.Misses == 0
	for _, p := range sum.Pairs {
		sum.Identical = sum.Identical && p.Identical
	}
	return sum, nil
}

// verify runs n randomly chosen scenarios fresh into <out>.cache-verify and fails unless each
// equals its cached first run: hsrun compare (dump, responses, requests, SQL; hybrid: no SQL, which
// depends on the worker that wins a claim) identical, no error, 0 misses, and in a record mode the
// same fixtures. A mismatch deletes the entry and keeps the
// fresh runs.
func (rc *resultCache) verify(ctx context.Context, s *session, repeat bool) error {
	n := min(rc.flags.verify, len(s.scens))
	if n <= 0 {
		return nil
	}
	vs := *s
	vs.outDir = s.outDir + ".cache-verify"
	if s.store.Root == filepath.Join(s.outDir, "fixtures") {
		vs.store.Root = filepath.Join(vs.outDir, "fixtures")
	}
	vs.devstub, vs.fake = nil, nil
	if err := vs.prepare(ctx); err != nil {
		return err
	}
	defer vs.close()
	var bad []string
	for _, i := range rand.Perm(len(s.scens))[:n] {
		sc := s.scens[i]
		cached := filepath.Join(s.outDir, sc.Name)
		if repeat {
			cached = filepath.Join(s.outDir, "run-01", sc.Name)
		}
		fresh := filepath.Join(vs.outDir, sc.Name)
		rf := vs.execute(ctx, sc, fresh, s.mode)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var why []string
		if rf.Error != "" || rf.Misses > 0 {
			why = append(why, fmt.Sprintf("fresh run: error %q, %d misses", rf.Error, rf.Misses))
		}
		p, err := scenario.Compare(cached, fresh, s.dumpCfg)
		if err == nil && s.flags.server != kindHybrid {
			err = scenario.CompareSQL(p, cached, fresh)
		}
		switch {
		case err != nil:
			why = append(why, err.Error())
		case !p.Identical:
			why = append(why, "differs:\n"+(&scenario.Summary{Pairs: []*scenario.PairReport{p}}).Text())
		}
		if vs.store.Root != s.store.Root {
			st := s.scenarioStore(sc)
			for _, name := range []string{sc.Name, replay.StartupScenario} {
				a, _ := st.ScenarioDir(name)
				vst := st
				vst.Root = vs.store.Root
				b, _ := vst.ScenarioDir(name)
				if err := fixturesEqual(a, b); err != nil {
					why = append(why, "fixtures "+name+": "+err.Error())
				}
			}
		}
		if len(why) > 0 {
			bad = append(bad, sc.Name+": "+strings.Join(why, "; "))
			continue
		}
		fmt.Printf("cache-verify: %s: fresh run equals the cached one\n", sc.Name)
	}
	if len(bad) > 0 {
		if err := rc.c.Delete(rc.sum); err != nil {
			return err
		}
		return fmt.Errorf("cache-verify: entry %s deleted, fresh runs kept in %s:\n%s", rc.sum, vs.outDir, strings.Join(bad, "\n"))
	}
	return os.RemoveAll(vs.outDir)
}

// fixturesEqual compares two recorded fixture directories: every file byte for byte, except
// session.jsonl, whose lines are compared as a multiset without seq and the request times.
func fixturesEqual(a, b string) error {
	list := func(dir string) (map[string]bool, error) {
		out := map[string]bool{}
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && p == dir {
				return filepath.SkipDir
			}
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			out[rel] = true
			return err
		})
		return out, err
	}
	fa, err := list(a)
	if err != nil {
		return err
	}
	fb, err := list(b)
	if err != nil {
		return err
	}
	for rel := range fb {
		if !fa[rel] {
			return fmt.Errorf("%s only in the fresh run", rel)
		}
	}
	for rel := range fa {
		if !fb[rel] {
			return fmt.Errorf("%s only in the cached run", rel)
		}
		ba, err := os.ReadFile(filepath.Join(a, rel))
		if err != nil {
			return err
		}
		bb, err := os.ReadFile(filepath.Join(b, rel))
		if err != nil {
			return err
		}
		if filepath.Base(rel) == "session.jsonl" {
			la, err1 := sessionLines(ba)
			lb, err2 := sessionLines(bb)
			if err := errors.Join(err1, err2); err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			if !slices.Equal(la, lb) {
				return fmt.Errorf("%s: other requests", rel)
			}
		} else if !bytes.Equal(ba, bb) {
			return fmt.Errorf("%s differs", rel)
		}
	}
	return nil
}

func sessionLines(b []byte) ([]string, error) {
	var out []string
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			return nil, err
		}
		delete(m, "seq")
		delete(m, "t_start")
		delete(m, "t_end")
		c, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		out = append(out, string(c))
	}
	slices.Sort(out)
	return out, nil
}

// cachedRun handles the cache side of run (runs 0) and repeat: --cache-key, a hit (restore,
// optional verify, report). done is true when the invocation is finished.
func (s *session) cachedRun(ctx context.Context, rc *resultCache, runs int) (done bool, err error) {
	if rc == nil {
		return false, nil
	}
	if rc.flags.keyOnly {
		return true, rc.printKey()
	}
	hit, err := rc.restore(s.outDir)
	if err != nil || !hit {
		return false, err
	}
	sum, err := s.restoredSummary(runs)
	if err != nil {
		return true, errors.Join(fmt.Errorf("cache: restored entry %s unreadable (deleted): %w", rc.sum, err), rc.c.Delete(rc.sum))
	}
	if err := rc.verify(ctx, s, runs > 0); err != nil {
		return true, err
	}
	return true, finish(s.outDir, sum)
}
