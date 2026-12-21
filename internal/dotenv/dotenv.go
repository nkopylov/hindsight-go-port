// Package dotenv finds, parses and applies a .env file as python-dotenv's
// load_dotenv(find_dotenv(usecwd=True), override=True) does.
package dotenv

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// File is a .env that was read.
type File struct {
	Path string
	// Names are the variables it sets, Overrides those of them that had another value in the environment.
	Names, Overrides []string
	// BadLines are the first lines of statements that could not be parsed and were skipped.
	BadLines []int
}

// String describes the file for a log line: names only, values can be secrets.
func (f *File) String() string {
	s := fmt.Sprintf("%s: sets %d variable(s)", f.Path, len(f.Names))
	if len(f.Names) > 0 {
		s += " (" + strings.Join(f.Names, ", ") + ")"
	}
	if len(f.Overrides) > 0 {
		s += "; it replaces these values of the environment: " + strings.Join(f.Overrides, ", ")
	}
	if len(f.BadLines) > 0 {
		s += fmt.Sprintf("; skipped, not KEY=VALUE: the statements at lines %v", f.BadLines)
	}
	return s
}

// Apply returns environ with the variables of the .env in dir or the nearest directory above it, and that
// file; no file gives environ and nil. PYTHON_DOTENV_DISABLED in environ switches the search off.
func Apply(dir string, environ []string) ([]string, *File, error) {
	env := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	if slices.Contains([]string{"1", "true", "t", "yes", "y"}, strings.ToLower(env["PYTHON_DOTENV_DISABLED"])) {
		return environ, nil, nil
	}
	path, err := find(dir)
	if path == "" || err != nil {
		return environ, nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if !utf8.Valid(b) {
		return nil, nil, fmt.Errorf("%s is not UTF-8 text", path)
	}
	f := &File{Path: path}
	var bindings []binding
	bindings, f.BadLines = parse(string(b))
	set := map[string]string{}
	for _, kv := range bindings {
		if !kv.hasValue {
			// A bare KEY sets nothing, and hides the process's value from later ${KEY}.
			delete(set, kv.key)
			f.Names = slices.DeleteFunc(f.Names, func(n string) bool { return n == kv.key })
			env[kv.key] = ""
			continue
		}
		v := expand(kv.value, env)
		if strings.Contains(kv.key, "=") || strings.Contains(kv.key+v, "\x00") {
			return nil, nil, fmt.Errorf("%s: %q cannot be an environment variable", path, kv.key)
		}
		env[kv.key], set[kv.key] = v, v
		if !slices.Contains(f.Names, kv.key) {
			f.Names = append(f.Names, kv.key)
		}
	}
	out := make([]string, 0, len(environ)+len(set))
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if nv, ok := set[k]; !ok {
			out = append(out, kv)
		} else if nv != v && !slices.Contains(f.Overrides, k) {
			f.Overrides = append(f.Overrides, k)
		}
	}
	for _, k := range f.Names {
		out = append(out, k+"="+set[k])
	}
	return out, f, nil
}

// find is the .env in dir or the nearest directory above it; symlinks in dir are resolved first, as
// getcwd() does.
func find(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}
	for {
		p := filepath.Join(dir, ".env")
		st, err := os.Stat(p)
		if err == nil && (st.Mode().IsRegular() || st.Mode()&fs.ModeNamedPipe != 0) {
			return p, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}
		dir = parent
	}
}

type binding struct {
	key, value string
	hasValue   bool
}

var errSyntax = errors.New("syntax")

type reader struct {
	s   string
	pos int
}

func isSpace(r rune) bool { return pyre.IsSpace(r) }

func isBlank(r rune) bool { return r != '\n' && pyre.IsSpace(r) }

func (r *reader) rest() string { return r.s[r.pos:] }

func (r *reader) skip(in func(rune) bool) {
	r.pos = len(r.s) - len(strings.TrimLeftFunc(r.rest(), in))
}

// line takes everything up to the next newline.
func (r *reader) line() string {
	rest := r.rest()
	if i := strings.IndexByte(rest, '\n'); i >= 0 {
		rest = rest[:i]
	}
	r.pos += len(rest)
	return rest
}

// parse returns the bindings in order and the first lines of the statements it could not read.
func parse(s string) ([]binding, []int) {
	s = strings.TrimPrefix(s, "\ufeff")
	r := &reader{s: strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)}
	var out []binding
	var bad []int
	for r.pos < len(r.s) {
		start := r.pos
		b, err := r.binding()
		if err != nil {
			bad = append(bad, 1+strings.Count(r.s[:start], "\n"))
			r.line()
			r.pos = min(r.pos+1, len(r.s))
			continue
		}
		if b.key != "" {
			out = append(out, b)
		}
	}
	return out, bad
}

func (r *reader) binding() (binding, error) {
	var b binding
	r.skip(isSpace)
	if r.pos == len(r.s) {
		return b, nil
	}
	if after, ok := strings.CutPrefix(r.rest(), "export"); ok {
		if trimmed := strings.TrimLeftFunc(after, isBlank); trimmed != after {
			r.pos = len(r.s) - len(trimmed)
		}
	}
	if err := r.key(&b); err != nil {
		return b, err
	}
	r.skip(isBlank)
	if strings.HasPrefix(r.rest(), "=") {
		r.pos++
		before := r.pos
		r.skip(isBlank)
		b.hasValue = true
		if r.pos == before || !strings.HasPrefix(r.rest(), "#") {
			v, err := r.value()
			if err != nil {
				return b, err
			}
			b.value = v
		}
	}
	r.skip(isBlank)
	if strings.HasPrefix(r.rest(), "#") {
		r.line()
	}
	if r.pos < len(r.s) && r.s[r.pos] != '\n' {
		return b, errSyntax
	}
	r.pos = min(r.pos+1, len(r.s))
	return b, nil
}

func (r *reader) key(b *binding) error {
	rest := r.rest()
	switch {
	case strings.HasPrefix(rest, "#"):
		return nil
	case strings.HasPrefix(rest, "'"):
		end := strings.IndexByte(rest[1:], '\'')
		if end < 1 {
			return errSyntax
		}
		b.key = rest[1 : 1+end]
		r.pos += end + 2
		return nil
	}
	end := strings.IndexFunc(rest, func(c rune) bool { return c == '=' || c == '#' || isSpace(c) })
	if end < 0 {
		end = len(rest)
	}
	if end == 0 {
		return errSyntax
	}
	b.key = rest[:end]
	r.pos += end
	return nil
}

func (r *reader) value() (string, error) {
	rest := r.rest()
	if rest == "" || (rest[0] != '\'' && rest[0] != '"') {
		return unquoted(r.line()), nil
	}
	q := rest[0]
	for i := 1; i < len(rest); i++ {
		switch rest[i] {
		case '\\':
			i++
		case q:
			r.pos += i + 1
			return unescape(rest[1:i], q), nil
		}
	}
	return "", errSyntax
}

// unquoted cuts an inline comment, a '#' after whitespace, and trailing whitespace.
func unquoted(s string) string {
	prev := false
	for i, c := range s {
		if c == '#' && prev {
			s = s[:i]
			break
		}
		prev = isSpace(c)
	}
	return strings.TrimRightFunc(s, isSpace)
}

func unescape(s string, q byte) string {
	from, to := `\'`, `\'`
	if q == '"' {
		from, to = `\'"abfnrtv`, "\\'\"\a\b\f\n\r\t\v"
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			if j := strings.IndexByte(from, s[i+1]); j >= 0 {
				b.WriteByte(to[j])
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// expand replaces ${NAME} and ${NAME:-default}; a default counts only when NAME is not set at all.
func expand(s string, env map[string]string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			return b.String() + s
		}
		n := strings.IndexAny(s[i+2:], ":}")
		if n < 0 {
			return b.String() + s
		}
		name, tail := s[i+2:i+2+n], s[i+2+n:]
		def, end := "", 1
		if d, ok := strings.CutPrefix(tail, ":-"); ok {
			j := strings.IndexByte(d, '}')
			if j < 0 {
				return b.String() + s
			}
			def, end = d[:j], j+3
		} else if tail[0] == ':' {
			b.WriteString(s[:i+2])
			s = s[i+2:]
			continue
		}
		v, ok := env[name]
		if !ok {
			v = def
		}
		b.WriteString(s[:i] + v)
		s = tail[end:]
	}
}
