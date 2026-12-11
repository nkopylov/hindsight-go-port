package runcache

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStat(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "lib", "a.so"), "x")
	sum := func() string {
		var k Key
		if err := k.Stat("s", dir); err != nil {
			t.Fatal(err)
		}
		return k.Sum()
	}
	base := sum()
	if again := sum(); again != base {
		t.Fatal("stat key is not deterministic")
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "lib", "a.so"), old, old); err != nil {
		t.Fatal(err)
	}
	if sum() == base {
		t.Fatal("a new modification time kept the key")
	}
	base = sum()
	write(t, filepath.Join(dir, "lib", "b.so"), "")
	if sum() == base {
		t.Fatal("a new file kept the key")
	}
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func treeKey(t *testing.T, dir string) string {
	t.Helper()
	var k Key
	if err := k.Tree("t", dir); err != nil {
		t.Fatal(err)
	}
	return k.Sum()
}

func TestTreeSensitivity(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a", "x.json"), "1")
	write(t, filepath.Join(dir, "b.txt"), "2")
	base := treeKey(t, dir)

	write(t, filepath.Join(dir, "a", "__pycache__", "x.pyc"), "junk")
	write(t, filepath.Join(dir, "c.pyc"), "junk")
	if treeKey(t, dir) != base {
		t.Fatal("pycache changed the key")
	}
	write(t, filepath.Join(dir, "b.txt"), "3")
	if treeKey(t, dir) == base {
		t.Fatal("a changed byte kept the key")
	}
	write(t, filepath.Join(dir, "b.txt"), "2")
	if treeKey(t, dir) != base {
		t.Fatal("restored byte changed the key")
	}
	if err := os.Rename(filepath.Join(dir, "b.txt"), filepath.Join(dir, "c.txt")); err != nil {
		t.Fatal(err)
	}
	if treeKey(t, dir) == base {
		t.Fatal("a rename kept the key")
	}
	if err := os.Rename(filepath.Join(dir, "c.txt"), filepath.Join(dir, "b.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "b.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if treeKey(t, dir) == base {
		t.Fatal("the executable bit kept the key")
	}
	if err := os.Chmod(filepath.Join(dir, "b.txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "a", "y.json"), "")
	if treeKey(t, dir) == base {
		t.Fatal("a new empty file kept the key")
	}
	if treeKey(t, filepath.Join(dir, "missing")) == treeKey(t, t.TempDir()) {
		t.Fatal("a missing tree equals an empty one")
	}
	if err := os.Symlink(filepath.Join(dir, "a"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	var k Key
	if err := k.Tree("t", dir); err == nil {
		t.Fatal("a symlinked directory was hashed")
	}
}

func TestKey(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "f"), "x")
	mk := func(v, f string) string {
		var k Key
		if err := k.Value("v", v); err != nil {
			t.Fatal(err)
		}
		if err := k.File("f", filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
		return k.Sum()
	}
	if first := mk("a", "f"); first != mk("a", "f") {
		t.Fatal("key is not deterministic")
	}
	if mk("a", "f") == mk("b", "f") || mk("a", "f") == mk("a", "missing") {
		t.Fatal("key ignores an input")
	}
	var k Key
	_ = k.Value("v", "1")
	if err := k.Value("v", "2"); err == nil {
		t.Fatal("duplicate input name accepted")
	}
	var a, b Key
	_ = a.Value("x", "1")
	_ = a.Value("y", "2")
	_ = b.Value("y", "2")
	_ = b.Value("x", "1")
	if a.Sum() != b.Sum() {
		t.Fatal("key depends on insertion order")
	}
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, _ := d.Info()
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = info.Mode().Perm().String() + ":" + string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPutGetByteForByte(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "run-01", "s", "run.json"), `{"a":1}`)
	write(t, filepath.Join(src, "run-01", "s", "steps", "01", "exchange.json"), strings.Repeat("ž", 100000))
	write(t, filepath.Join(src, "skip.json"), "x")
	write(t, filepath.Join(src, "run-01", "s", "pgdata", "base"), "x")
	if err := os.MkdirAll(filepath.Join(src, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(src, "run-01", "s", "run.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := Cache{Dir: t.TempDir()}
	var k Key
	_ = k.Value("x", "1")
	key := k.Sum()
	if _, err := c.Get(key, t.TempDir()); !errors.Is(err, ErrMiss) {
		t.Fatalf("empty cache: %v", err)
	}
	skip := func(rel string, d fs.DirEntry) bool { return rel == "skip.json" || d.Name() == "pgdata" }
	if err := c.Put(key, src, Meta{Origin: src, Inputs: k.Inputs()}, skip); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	meta, err := c.Get(key, dst)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Files != 2 || meta.Origin != src {
		t.Fatalf("meta %+v", meta)
	}
	want := snapshot(t, src)
	delete(want, "skip.json")
	delete(want, filepath.Join("run-01", "s", "pgdata")+"/")
	delete(want, filepath.Join("run-01", "s", "pgdata", "base"))
	got := snapshot(t, dst)
	delete(want, "./")
	delete(got, "./")
	if len(got) != len(want) {
		t.Fatalf("got %d paths, want %d: %v", len(got), len(want), got)
	}
	for p, v := range want {
		if got[p] != v {
			t.Fatalf("%s differs after restore", p)
		}
	}
}

func TestCorruptEntryIsAMissAndDeleted(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "a"), strings.Repeat("abc", 50000))
	c := Cache{Dir: t.TempDir()}
	var k Key
	_ = k.Value("x", "1")
	key := k.Sum()
	if err := c.Put(key, src, Meta{}, nil); err != nil {
		t.Fatal(err)
	}
	p, _ := c.path(key)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(key, t.TempDir()); !errors.Is(err, ErrMiss) {
		t.Fatalf("corrupt entry: %v", err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("corrupt entry kept")
	}

	if err := c.Put(key, src, Meta{}, nil); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(p)
	if err := os.WriteFile(p, b[:len(b)-10], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(key, t.TempDir()); !errors.Is(err, ErrMiss) {
		t.Fatalf("truncated entry: %v", err)
	}

	var other Key
	_ = other.Value("x", "2")
	if err := c.Put(other.Sum(), src, Meta{}, nil); err != nil {
		t.Fatal(err)
	}
	op, _ := c.path(other.Sum())
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(op, p); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(key, t.TempDir()); !errors.Is(err, ErrMiss) {
		t.Fatalf("entry of another key: %v", err)
	}
}

func TestBadKey(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	for _, k := range []string{"", "../x", strings.Repeat("A", 64)} {
		if _, err := c.Get(k, t.TempDir()); err == nil || errors.Is(err, ErrMiss) {
			t.Fatalf("key %q: %v", k, err)
		}
	}
	if err := c.Put(strings.Repeat("g", 64), t.TempDir(), Meta{}, nil); err == nil {
		t.Fatal("bad key stored")
	}
}

func TestGetAcceptsTopDirectoryMember(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	var k Key
	_ = k.Value("x", "1")
	key := k.Sum()
	p, _ := c.path(key)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	meta := []byte(`{"schema":"` + Schema + `","key":"` + key + `","files":1}`)
	for _, h := range []*tar.Header{{Name: "meta.json", Mode: 0o644, Size: int64(len(meta)), Typeflag: tar.TypeReg},
		{Name: "out/", Mode: 0o755, Typeflag: tar.TypeDir}, {Name: "out/a", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg}} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		body := []byte("a")
		if h.Name == "meta.json" {
			body = meta
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write(body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := errors.Join(tw.Close(), gz.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if _, err := c.Get(key, dst); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "a")); err != nil || string(b) != "a" {
		t.Fatalf("restored %q, %v", b, err)
	}
}
