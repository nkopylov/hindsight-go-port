package pgctl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Template modes, from HS_PGTEMPLATE: off (default) runs initdb for every cluster; "1" clones a cached
// initdb output; "verify" also runs a fresh initdb and fails unless it matches the template.
// HS_NO_CACHE=1 forces off.
const (
	templateOff = iota
	templateOn
	templateVerify
)

func templateMode() int {
	if os.Getenv("HS_NO_CACHE") == "1" {
		return templateOff
	}
	switch os.Getenv("HS_PGTEMPLATE") {
	case "1":
		return templateOn
	case "verify":
		return templateVerify
	}
	return templateOff
}

// TemplateRoot is where template data directories live (HS_PGTEMPLATE_DIR overrides).
func TemplateRoot() (string, error) {
	if d := os.Getenv("HS_PGTEMPLATE_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cache", "hindsight-go-port", "pgtemplate"), nil
}

func initdbArgs(c Config) []string {
	return []string{"-U", c.User, "--auth=trust", "--encoding=UTF8", "--locale=" + c.Locale, "--no-sync"}
}

func initdbEnv(c Config) []string {
	return []string{"PATH=/usr/bin:/bin", "TZ=UTC", "LC_ALL=" + c.Locale}
}

func runInitdb(ctx context.Context, c Config, dir string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(c.BinDir, "initdb"), append([]string{"-D", dir}, initdbArgs(c)...)...)
	cmd.Env = initdbEnv(c)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("initdb: %w\n%s", err, out)
	}
	return nil
}

// TemplateKey hashes everything initdb's output depends on: its arguments and environment, the OS
// release, the installation's bin, lib and share trees, every shared library initdb and postgres load
// (system libc and ICU included) and the `locale -a` set initdb imports as collations. The content hash
// is memoised under TemplateRoot()/keys and reused only while the lstat signature (size, mtime, ctime,
// inode) of every hashed file is unchanged.
func TemplateKey(c Config) (string, error) {
	c = c.withDefaults()
	in, err := gatherKeyInputs(c)
	if err != nil {
		return "", fmt.Errorf("pgtemplate key: %w", err)
	}
	memo := memoPath(in)
	if m, ok := loadMemo(memo); ok {
		if fp, err := statFingerprint(in, m.Libs); err == nil && fp == m.Stat {
			return m.Key, nil
		}
	}
	libs, err := linkedLibs(in.bins)
	if err != nil {
		return "", fmt.Errorf("pgtemplate key: %w", err)
	}
	before, fpErr := statFingerprint(in, libs)
	key, err := contentKey(in, libs)
	if err != nil {
		return "", fmt.Errorf("pgtemplate key: %w", err)
	}
	if after, err := statFingerprint(in, libs); fpErr == nil && err == nil && after == before && memo != "" {
		saveMemo(memo, keyMemo{Stat: before, Libs: libs, Key: key})
	}
	return key, nil
}

type keyInputs struct {
	ident []byte
	bins  []string
	trees []string
}

func gatherKeyInputs(c Config) (keyInputs, error) {
	var in keyInputs
	ident := &bytes.Buffer{}
	_, _ = fmt.Fprintf(ident, "pgtemplate v2\n%s/%s\n", runtime.GOOS, runtime.GOARCH)
	for _, argv := range osIdentity() {
		out, err := commandOutput(argv...)
		if err != nil {
			return in, err
		}
		_, _ = fmt.Fprintf(ident, "%q\n%s\n", argv, out)
	}
	_, _ = fmt.Fprintf(ident, "args %q\nenv %q\n", initdbArgs(c), initdbEnv(c))
	in.ident = ident.Bytes()
	in.bins = []string{filepath.Join(c.BinDir, "initdb"), filepath.Join(c.BinDir, "postgres")}
	share, err := shareDir(c.BinDir)
	if err != nil {
		return in, err
	}
	trees := []string{share}
	for _, flag := range []string{"--libdir", "--pkglibdir"} {
		if d := pgConfig(c.BinDir, flag); d != "" {
			trees = append(trees, d)
		}
	}
	if len(trees) == 1 {
		trees = append(trees, filepath.Join(c.BinDir, "..", "lib"))
	}
	seen := map[string]bool{}
	for _, t := range trees {
		t = filepath.Clean(t)
		if !seen[t] {
			seen[t] = true
			in.trees = append(in.trees, t)
		}
	}
	return in, nil
}

func contentKey(in keyInputs, libs []string) (string, error) {
	h := sha256.New()
	_, _ = h.Write(in.ident)
	for _, f := range in.bins {
		if err := hashFile(h, f, filepath.Base(f)); err != nil {
			return "", err
		}
	}
	for _, t := range in.trees {
		if err := hashTree(h, t); err != nil {
			return "", err
		}
	}
	for _, l := range libs {
		if !fileExists(l) {
			_, _ = fmt.Fprintf(h, "lib %s not on disk\n", l)
			continue
		}
		if err := hashFile(h, l, l); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:32], nil
}

// statFingerprint hashes the lstat signature of every file contentKey reads.
func statFingerprint(in keyInputs, libs []string) (string, error) {
	h := sha256.New()
	_, _ = h.Write(in.ident)
	add := func(p string) error {
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			_, _ = fmt.Fprintf(h, "%s absent\n", p)
			return nil
		}
		if err != nil {
			return err
		}
		sig, ok := statSig(info)
		if !ok {
			return errors.ErrUnsupported
		}
		_, _ = fmt.Fprintf(h, "%s %s\n", p, sig)
		return nil
	}
	for _, p := range append(append([]string(nil), in.bins...), libs...) {
		if err := add(p); err != nil {
			return "", err
		}
	}
	for _, t := range in.trees {
		if !fileExists(t) {
			_, _ = fmt.Fprintf(h, "%s absent\n", t)
			continue
		}
		if err := filepath.WalkDir(t, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return add(p)
		}); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type keyMemo struct {
	Stat string   `json:"stat"`
	Libs []string `json:"libs"`
	Key  string   `json:"key"`
}

func memoPath(in keyInputs) string {
	root, err := TemplateRoot()
	if err != nil {
		return ""
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s%q%q", in.ident, in.bins, in.trees)
	return filepath.Join(root, "keys", hex.EncodeToString(h.Sum(nil))[:32]+".json")
}

func loadMemo(path string) (keyMemo, bool) {
	var m keyMemo
	if path == "" {
		return m, false
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &m) != nil || m.Key == "" {
		return m, false
	}
	return m, true
}

func saveMemo(path string, m keyMemo) {
	b, err := json.Marshal(m)
	if err != nil || os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".memo-")
	if err != nil {
		return
	}
	_, werr := f.Write(b)
	if cerr := f.Close(); werr != nil || cerr != nil || os.Rename(f.Name(), path) != nil {
		_ = os.Remove(f.Name())
	}
}

func osIdentity() [][]string {
	ids := [][]string{{"uname", "-srvm"}, {"locale", "-a"}}
	if runtime.GOOS == "darwin" {
		ids = append(ids, []string{"sw_vers"})
	}
	return ids
}

func commandOutput(argv ...string) ([]byte, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return out, nil
}

func pgConfig(binDir, flag string) string {
	out, err := exec.Command(filepath.Join(binDir, "pg_config"), flag).Output()
	if err != nil {
		return ""
	}
	d := strings.TrimSpace(string(out))
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return ""
	}
	return d
}

func hashTree(h io.Writer, root string) error {
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		_, _ = fmt.Fprintf(h, "tree %s absent\n", filepath.Base(root))
		return nil
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(filepath.Dir(root), p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(h, "link %s -> %s\n", rel, target)
		case d.Type().IsRegular():
			return hashFile(h, p, rel)
		}
		return nil
	})
}

// linkedLibs lists the shared libraries the binaries load, transitively: ldd on Linux, otool -L on
// darwin (system libraries there live in the dyld shared cache and are covered by sw_vers).
func linkedLibs(bins []string) ([]string, error) {
	if runtime.GOOS == "darwin" {
		return otoolDeps(bins)
	}
	set := map[string]bool{}
	for _, b := range bins {
		out, err := commandOutput("ldd", b)
		if err != nil {
			return nil, err
		}
		for _, l := range parseLdd(string(out)) {
			set[l] = true
		}
	}
	return sortedKeys(set), nil
}

func parseLdd(out string) []string {
	var libs []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "=>"); i >= 0 {
			line = strings.TrimSpace(line[i+2:])
		}
		if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "/") {
			libs = append(libs, f[0])
		}
	}
	return libs
}

func otoolDeps(bins []string) ([]string, error) {
	set := map[string]bool{}
	queue := append([]string(nil), bins...)
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		out, err := commandOutput("otool", "-L", f)
		if err != nil {
			return nil, err
		}
		for _, dep := range parseOtool(string(out)) {
			p := resolveDyld(dep, filepath.Dir(f))
			if set[p] {
				continue
			}
			set[p] = true
			if _, err := os.Stat(p); err == nil {
				queue = append(queue, p)
			}
		}
	}
	return sortedKeys(set), nil
}

func parseOtool(out string) []string {
	var deps []string
	for i, line := range strings.Split(out, "\n") {
		if i == 0 || !strings.HasPrefix(line, "\t") {
			continue
		}
		if f := strings.Fields(line); len(f) > 0 {
			deps = append(deps, f[0])
		}
	}
	return deps
}

func resolveDyld(dep, loaderDir string) string {
	for _, pfx := range []string{"@loader_path/", "@executable_path/"} {
		if rest, ok := strings.CutPrefix(dep, pfx); ok {
			return filepath.Clean(filepath.Join(loaderDir, rest))
		}
	}
	if rest, ok := strings.CutPrefix(dep, "@rpath/"); ok {
		for _, d := range []string{loaderDir, filepath.Join(loaderDir, "..", "lib")} {
			if p := filepath.Clean(filepath.Join(d, rest)); fileExists(p) {
				return p
			}
		}
	}
	return dep
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func shareDir(binDir string) (string, error) {
	out, err := exec.Command(filepath.Join(binDir, "pg_config"), "--sharedir").Output()
	if err == nil {
		if d := strings.TrimSpace(string(out)); d != "" {
			if _, err := os.Stat(filepath.Join(d, "postgres.bki")); err == nil {
				return d, nil
			}
		}
	}
	for _, d := range []string{filepath.Join(binDir, "..", "share"), filepath.Join(binDir, "..", "share", "postgresql")} {
		if _, err := os.Stat(filepath.Join(d, "postgres.bki")); err == nil {
			return d, nil
		}
	}
	return "", fmt.Errorf("pgtemplate: no postgres.bki next to %s", binDir)
}

func hashFile(h io.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintf(h, "file %s\n", name); err != nil {
		return err
	}
	_, err = io.Copy(h, f)
	return err
}

// ensureTemplate returns the template data directory for c, creating it once. Concurrent creators
// each build their own copy and the first rename wins.
func ensureTemplate(ctx context.Context, c Config) (string, error) {
	key, err := TemplateKey(c)
	if err != nil {
		return "", err
	}
	root, err := TemplateRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, key)
	if _, err := os.Stat(filepath.Join(dir, "PG_VERSION")); err == nil {
		return dir, nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(root, ".tmp-"+key+"-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	data := filepath.Join(tmp, "data")
	if err := runInitdb(ctx, c, data); err != nil {
		return "", err
	}
	sync := exec.CommandContext(ctx, filepath.Join(c.BinDir, "initdb"), "--sync-only", "-D", data)
	sync.Env = initdbEnv(c)
	if out, err := sync.CombinedOutput(); err != nil {
		return "", fmt.Errorf("initdb --sync-only: %w\n%s", err, out)
	}
	if err := os.Rename(data, dir); err != nil {
		if _, serr := os.Stat(filepath.Join(dir, "PG_VERSION")); serr == nil {
			return dir, nil
		}
		return "", err
	}
	return dir, nil
}

// cloneDir copies src to dst (which must not exist): APFS clonefile on darwin, reflink where GNU cp
// supports it, a plain copy otherwise.
func cloneDir(src, dst string) error {
	var tries [][]string
	if runtime.GOOS == "darwin" {
		tries = append(tries, []string{"-c", "-pR"})
	} else {
		tries = append(tries, []string{"-pR", "--reflink=auto"})
	}
	tries = append(tries, []string{"-pR"})
	var errs []error
	for _, flags := range tries {
		out, err := exec.Command("/bin/cp", append(flags, src, dst)...).CombinedOutput()
		if err == nil {
			return nil
		}
		errs = append(errs, fmt.Errorf("cp %s: %w: %s", strings.Join(flags, " "), err, bytes.TrimSpace(out)))
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	}
	return errors.Join(errs...)
}

func initFromTemplate(ctx context.Context, c Config, mode int) error {
	tmpl, err := ensureTemplate(ctx, c)
	if err != nil {
		return err
	}
	if mode == templateVerify {
		if err := VerifyTemplate(ctx, c, tmpl); err != nil {
			return err
		}
	}
	if err := cloneDir(tmpl, c.DataDir); err != nil {
		return err
	}
	return prewarm(c.DataDir)
}

const prewarmWorkers = 16

// prewarm reads every file of a fresh clone in parallel. A file scanner hooked on open (Microsoft
// Defender on the dev Mac) otherwise checks each cloned file serially when postgres first opens it.
func prewarm(dir string) error {
	var files []string
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p == filepath.Join(dir, "base", "4") {
			return filepath.SkipDir // template0, read only by CREATE DATABASE ... TEMPLATE template0
		}
		if d.Type().IsRegular() {
			files = append(files, p)
		}
		return nil
	}); err != nil {
		return err
	}
	ch := make(chan string)
	errs := make(chan error, prewarmWorkers)
	for range prewarmWorkers {
		go func() {
			var first error
			for p := range ch {
				f, err := os.Open(p)
				if err == nil {
					_, err = io.Copy(io.Discard, f)
					_ = f.Close()
				}
				if first == nil {
					first = err
				}
			}
			errs <- first
		}()
	}
	for _, p := range files {
		ch <- p
	}
	close(ch)
	var all []error
	for range prewarmWorkers {
		all = append(all, <-errs)
	}
	return errors.Join(all...)
}

// VerifyTemplate runs a fresh initdb and compares it with tmpl: every file byte for byte except those
// initdb fills with the clock or a random value (pg_control, pg_wal, pg_stat), whose pg_controldata
// must match apart from the system identifier, the nonce and the timestamps.
func VerifyTemplate(ctx context.Context, c Config, tmpl string) error {
	c = c.withDefaults()
	tmp, err := os.MkdirTemp("", "pgtemplate-verify-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	fresh := filepath.Join(tmp, "data")
	if err := runInitdb(ctx, c, fresh); err != nil {
		return err
	}
	return CompareDataDirs(c.BinDir, tmpl, fresh)
}

var volatileFiles = map[string]bool{"global/pg_control": true, "pg_stat/pgstat.stat": true}

// CompareDataDirs reports how two initdb outputs differ beyond the per-initdb random and clock values.
func CompareDataDirs(binDir, a, b string) error {
	la, err := listTree(a)
	if err != nil {
		return err
	}
	lb, err := listTree(b)
	if err != nil {
		return err
	}
	var diffs []string
	for p, ma := range la {
		mb, ok := lb[p]
		switch {
		case !ok:
			diffs = append(diffs, "only in "+a+": "+p)
		case ma.mode != mb.mode:
			diffs = append(diffs, fmt.Sprintf("%s: mode %v vs %v", p, ma.mode, mb.mode))
		case ma.mode.IsRegular() && !volatileFiles[p] && !strings.HasPrefix(p, "pg_wal/"):
			same, err := sameBytes(filepath.Join(a, p), filepath.Join(b, p))
			if err != nil {
				return err
			}
			if !same {
				diffs = append(diffs, p+": contents differ")
			}
		}
	}
	for p := range lb {
		if _, ok := la[p]; !ok {
			diffs = append(diffs, "only in "+b+": "+p)
		}
	}
	ca, err := controlData(binDir, a)
	if err != nil {
		return err
	}
	cb, err := controlData(binDir, b)
	if err != nil {
		return err
	}
	if ca != cb {
		diffs = append(diffs, "pg_controldata differs:\n"+ca+"\nvs\n"+cb)
	}
	if len(diffs) > 0 {
		sort.Strings(diffs)
		return fmt.Errorf("pgtemplate: %s and %s differ: %s", a, b, strings.Join(diffs, "; "))
	}
	return nil
}

type treeEntry struct{ mode fs.FileMode }

func listTree(root string) (map[string]treeEntry, error) {
	m := map[string]treeEntry{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		m[filepath.ToSlash(rel)] = treeEntry{mode: info.Mode() & (fs.ModeType | fs.ModePerm)}
		return nil
	})
	return m, err
}

func sameBytes(a, b string) (bool, error) {
	ba, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	bb, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ba, bb), nil
}

var volatileControl = []string{"Database system identifier:", "pg_control last modified:", "Time of latest checkpoint:", "Mock authentication nonce:"}

func controlData(binDir, dir string) (string, error) {
	cmd := exec.Command(filepath.Join(binDir, "pg_controldata"), dir)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC", "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("pg_controldata %s: %w", dir, err)
	}
	var keep []string
	for _, l := range strings.Split(string(out), "\n") {
		volatile := false
		for _, v := range volatileControl {
			if strings.HasPrefix(l, v) {
				volatile = true
			}
		}
		if !volatile {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n"), nil
}
