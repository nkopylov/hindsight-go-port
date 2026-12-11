// Package runcache is a content-addressed store of harness result directories (INF.2): a run that
// is a pure function of its inputs is stored once under the sha256 of those inputs and restored,
// byte for byte, instead of being run again. The caller decides what is pure and lists every input
// in a Key.
package runcache

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Schema is part of every key: a change of the key or entry layout misses every old entry.
const Schema = "runcache/1"

// Input is one named component of a key.
type Input struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// Key accumulates inputs; names are unique.
type Key struct {
	inputs []Input
	seen   map[string]bool
}

func (k *Key) add(name, sum string) error {
	if k.seen == nil {
		k.seen = map[string]bool{}
	}
	if k.seen[name] {
		return fmt.Errorf("runcache: key input %q twice", name)
	}
	k.seen[name] = true
	k.inputs = append(k.inputs, Input{Name: name, SHA256: sum})
	return nil
}

func sumBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Value adds a string input.
func (k *Key) Value(name, v string) error { return k.add(name, sumBytes([]byte("v:"+v))) }

// File adds a file's bytes; a missing file is an input of its own ("absent").
func (k *Key) File(name, p string) error {
	sum, err := fileSum(p)
	if errors.Is(err, fs.ErrNotExist) {
		return k.add(name, sumBytes([]byte("absent")))
	}
	if err != nil {
		return err
	}
	return k.add(name, sum)
}

// Tree adds a directory: every regular file below it (relative slash path, executable bit, bytes),
// sorted by path. __pycache__ directories and .pyc files are skipped (derived from the sources). A
// symlink to a file counts as that file; a symlink to a directory or anything else is an error. A
// missing directory is "absent".
func (k *Key) Tree(name, dir string) error {
	sum, err := TreeSum(dir)
	if err != nil {
		return err
	}
	return k.add(name, sum)
}

// TreeSum is the Tree hash of dir.
func TreeSum(dir string) (string, error) {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return sumBytes([]byte("absent")), nil
	}
	type entry struct{ rel, line string }
	var ents []entry
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".pyc") {
			return nil
		}
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("runcache: %s is not a regular file", p)
		}
		sum, err := fileSum(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		ents = append(ents, entry{rel, fmt.Sprintf("%q %t %s\n", rel, info.Mode()&0o111 != 0, sum)})
		return nil
	})
	if err != nil {
		return "", err
	}
	slices.SortFunc(ents, func(a, b entry) int { return strings.Compare(a.rel, b.rel) })
	h := sha256.New()
	h.Write([]byte("tree\n"))
	for _, e := range ents {
		h.Write([]byte(e.line))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Stat adds a directory by metadata only: every entry below it (relative slash path, type, mode,
// size, modification time). It is for large installed trees whose content is keyed otherwise
// (versions, the binaries that run): it catches a reinstall without reading the bytes.
func (k *Key) Stat(name, dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return k.add(name, sumBytes([]byte("absent")))
	}
	h := sha256.New()
	h.Write([]byte("stat\n"))
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(h, "%q %s %d %d\n", filepath.ToSlash(rel), info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		return err
	}
	return k.add(name, hex.EncodeToString(h.Sum(nil)))
}

func fileSum(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Inputs returns the inputs sorted by name.
func (k *Key) Inputs() []Input {
	out := slices.Clone(k.inputs)
	slices.SortFunc(out, func(a, b Input) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Sum is the key: sha256 over the schema and the sorted inputs.
func (k *Key) Sum() string {
	b, _ := json.Marshal(struct {
		Schema string  `json:"schema"`
		Inputs []Input `json:"inputs"`
	}{Schema, k.Inputs()})
	return sumBytes(b)
}

// Meta is stored with every entry.
type Meta struct {
	Schema  string    `json:"schema"`
	Key     string    `json:"key"`
	Created time.Time `json:"created"`
	Origin  string    `json:"origin"`  // the directory the entry was stored from
	Command []string  `json:"command"` // argv of the storing run
	Inputs  []Input   `json:"inputs"`
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"`
}

// Cache is a directory of entries <Dir>/<key[:2]>/<key>.tar.gz; each holds meta.json and the files
// under out/.
type Cache struct{ Dir string }

func (c Cache) path(key string) (string, error) {
	if len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
		return "", fmt.Errorf("runcache: bad key %q", key)
	}
	return filepath.Join(c.Dir, key[:2], key+".tar.gz"), nil
}

// Skip decides which paths (slash, relative to the stored directory) Put leaves out.
type Skip func(rel string, d fs.DirEntry) bool

// Put stores the regular files and directories under src as the entry of key, atomically (a temp
// file renamed into place, so a concurrent reader sees the old entry or the new one).
func (c Cache) Put(key, src string, meta Meta, skip Skip) error {
	dst, err := c.path(key)
	if err != nil {
		return err
	}
	type file struct {
		rel  string
		mode fs.FileMode
		size int64
	}
	var files []file
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if skip != nil && skip(rel, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			files = append(files, file{rel + "/", info.Mode(), 0})
		case info.Mode().IsRegular():
			files = append(files, file{rel, info.Mode(), info.Size()})
		default:
			return fmt.Errorf("runcache: %s is neither a file nor a directory", p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	meta.Schema, meta.Key, meta.Files, meta.Bytes = Schema, key, 0, 0
	for _, f := range files {
		if !strings.HasSuffix(f.rel, "/") {
			meta.Files++
			meta.Bytes += f.size
		}
	}
	mb, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".put-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "meta.json", Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(mb); err != nil {
		return err
	}
	for _, f := range files {
		name := "out/" + f.rel
		if strings.HasSuffix(f.rel, "/") {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: int64(f.mode.Perm()), Typeflag: tar.TypeDir}); err != nil {
				return err
			}
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: int64(f.mode.Perm()), Size: f.size, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if err := copyFile(tw, filepath.Join(src, filepath.FromSlash(f.rel)), f.size); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

func copyFile(w io.Writer, p string, size int64) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	n, err := io.Copy(w, io.LimitReader(f, size))
	if err == nil && n != size {
		err = fmt.Errorf("runcache: %s changed size while stored", p)
	}
	return err
}

// ErrMiss is returned by Get when there is no usable entry.
var ErrMiss = errors.New("runcache: miss")

// Get extracts the entry of key into dst, which must be an empty or missing directory. A missing
// entry is ErrMiss. An unreadable entry, or one whose meta names another key, is deleted and is
// ErrMiss too; dst may then hold part of it and the caller must clear it.
func (c Cache) Get(key, dst string) (*Meta, error) {
	p, err := c.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrMiss
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	meta, err := extract(f, key, dst)
	if err != nil {
		_ = os.Remove(p)
		return nil, fmt.Errorf("%w (%s: %v; entry deleted)", ErrMiss, p, err)
	}
	return meta, nil
}

func extract(r io.Reader, key, dst string) (*Meta, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	var meta *Meta
	files := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if meta == nil {
			if h.Name != "meta.json" {
				return nil, errors.New("first member is not meta.json")
			}
			meta = &Meta{}
			if err := json.NewDecoder(tr).Decode(meta); err != nil {
				return nil, err
			}
			if meta.Schema != Schema || meta.Key != key {
				return nil, fmt.Errorf("meta names %s %s", meta.Schema, meta.Key)
			}
			continue
		}
		if h.Typeflag == tar.TypeDir && strings.TrimSuffix(h.Name, "/") == "out" {
			continue
		}
		rel, ok := strings.CutPrefix(h.Name, "out/")
		clean := path.Clean(rel)
		if !ok || rel == "" || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
			return nil, fmt.Errorf("bad member %q", h.Name)
		}
		target := filepath.Join(dst, filepath.FromSlash(clean))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, fs.FileMode(h.Mode).Perm()|0o700); err != nil {
				return nil, err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return nil, err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.FileMode(h.Mode).Perm())
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(out, tr)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return nil, err
			}
			files++
		default:
			return nil, fmt.Errorf("member %q: type %c", h.Name, h.Typeflag)
		}
	}
	if meta == nil {
		return nil, errors.New("empty entry")
	}
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return nil, err
	}
	if files != meta.Files {
		return nil, fmt.Errorf("%d files, meta says %d", files, meta.Files)
	}
	return meta, nil
}

// Delete removes the entry of key; a missing entry is not an error.
func (c Cache) Delete(key string) error {
	p, err := c.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Disabled reports whether the environment turns every cache off (HS_NO_CACHE=1).
func Disabled() bool { return os.Getenv("HS_NO_CACHE") == "1" }

// DefaultDir is ~/.cache/hindsight-go-port/runcache.
func DefaultDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".cache", "hindsight-go-port", "runcache")
	}
	return ""
}
