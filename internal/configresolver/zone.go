package configresolver

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// tzPath is the reference interpreter's zoneinfo.TZPATH; it has no tzdata package to fall back on.
var tzPath = []string{"/usr/share/zoneinfo", "/usr/lib/zoneinfo", "/usr/share/lib/zoneinfo", "/etc/zoneinfo"}

// zoneLoadable is whether ZoneInfo(key) succeeds: key must be a normalized relative path that
// names a TZif file under one of the tzPath directories.
func zoneLoadable(key string) bool {
	if strings.HasPrefix(key, "/") || posixNormpath(key) != key || key == "." || key == ".." || strings.HasPrefix(key, "../") {
		return false
	}
	if strings.ContainsRune(key, 0) || !utf8.ValidString(key) {
		return false
	}
	for _, dir := range tzPath {
		p := filepath.Join(dir, key)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return isTZif(p)
		}
	}
	return false
}

func isTZif(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	magic := make([]byte, 4)
	_, err = io.ReadFull(f, magic)
	return err == nil && string(magic) == "TZif"
}

// posixNormpath is posixpath.normpath for a relative path.
func posixNormpath(p string) string {
	if p == "" {
		return "."
	}
	var out []string
	for _, c := range strings.Split(p, "/") {
		switch {
		case c == "" || c == ".":
		case c != ".." || (len(out) > 0 && out[len(out)-1] == ".."):
			out = append(out, c)
		case len(out) > 0:
			out = out[:len(out)-1]
		default:
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return "."
	}
	return strings.Join(out, "/")
}
