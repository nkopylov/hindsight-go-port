// Package httpdiff replays a request corpus against two running servers and compares their answers
// (plan phase 1 G1.6): status, a header subset, JSON bodies semantically with ids labelled and times
// normalised (14 §8.3-§8.4) but the time form class kept exact, other bodies byte for byte.
package httpdiff

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Entry is one corpus line.
type Entry struct {
	ID      string            `json:"id"`
	Method  string            `json:"method"`
	Path    string            `json:"path"` // raw path with query string, without BASE_PATH
	Headers map[string]string `json:"headers,omitempty"`
	JSON    json.RawMessage   `json:"json,omitempty"` // request body sent as application/json
	Body    *string           `json:"body,omitempty"` // raw request body; Content-Type from Headers
	// Ignore drops object keys from both bodies: a glob on the key name or on the dotted path.
	Ignore []string `json:"ignore,omitempty"`
	// Bytes compares the bodies byte for byte (implied for /openapi.json and non-JSON content types).
	Bytes bool `json:"bytes,omitempty"`
	// NoBody compares status and headers only, for bodies a deviation leaves uncompared.
	NoBody bool `json:"no_body,omitempty"`
	// Save stores, per side, the value at a dotted path of the response for ${name} in later entries.
	Save map[string]string `json:"save,omitempty"`
	Note string            `json:"note,omitempty"`

	Source string `json:"-"` // file:line
}

// LoadCorpus reads the JSONL files matched by the comma-separated globs, in sorted file order.
func LoadCorpus(globs string) ([]*Entry, error) {
	var files []string
	for g := range strings.SplitSeq(globs, ",") {
		if g = strings.TrimSpace(g); g == "" {
			continue
		}
		m, err := filepath.Glob(g)
		if err != nil {
			return nil, err
		}
		if len(m) == 0 {
			return nil, fmt.Errorf("corpus %q matches no file", g)
		}
		files = append(files, m...)
	}
	slices.Sort(files)
	files = slices.Compact(files)
	var out []*Entry
	seen := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for n := 1; sc.Scan(); n++ {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			src := fmt.Sprintf("%s:%d", f, n)
			e := &Entry{}
			dec := json.NewDecoder(bytes.NewReader(line))
			dec.DisallowUnknownFields()
			if err := dec.Decode(e); err != nil {
				return nil, fmt.Errorf("%s: %w", src, err)
			}
			if e.Method == "" || !strings.HasPrefix(e.Path, "/") {
				return nil, fmt.Errorf("%s: method and a path starting with / are required", src)
			}
			if e.JSON != nil && e.Body != nil {
				return nil, fmt.Errorf("%s: json and body are exclusive", src)
			}
			e.Method = strings.ToUpper(e.Method)
			if e.ID == "" {
				e.ID = filepath.Base(f) + ":" + fmt.Sprint(n)
			}
			if prev, dup := seen[e.ID]; dup {
				return nil, fmt.Errorf("%s: id %q already used at %s", src, e.ID, prev)
			}
			seen[e.ID] = src
			e.Source = src
			out = append(out, e)
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
	}
	return out, nil
}

// Rule kinds of docs/unstable-orders.tsv.
const (
	KindMultiset = "multiset" // list order is not data: compare as a multiset
	KindKeys     = "keys"     // object key order is not data
)

// Rule is one row of docs/unstable-orders.tsv: method, path template, JSON path, kind, source.
// The JSON path is dotted from the body root; "[]" steps into list elements (items[].tags).
type Rule struct {
	Method, Path, JSONPath, Kind, Source string
}

// LoadRules reads docs/unstable-orders.tsv (header line, '#' comments).
func LoadRules(path string) ([]Rule, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Rule
	for n, line := range strings.Split(string(b), "\n") {
		if n == 0 || strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			return nil, fmt.Errorf("%s:%d: want 5 tab-separated fields, got %d", path, n+1, len(f))
		}
		if f[3] != KindMultiset && f[3] != KindKeys {
			return nil, fmt.Errorf("%s:%d: kind %q: want %s or %s", path, n+1, f[3], KindMultiset, KindKeys)
		}
		out = append(out, Rule{Method: strings.ToUpper(f[0]), Path: f[1], JSONPath: f[2], Kind: f[3], Source: f[4]})
	}
	return out, nil
}

// MatchPath reports whether a request path (no query) matches a route template the way the
// reference router does: "{name}" is [^/]+, "{name:path}" is .* (the template's suffix still has to match).
func MatchPath(tmpl, path string) bool {
	pathRegexMu.Lock()
	re, ok := pathRegexes[tmpl]
	if !ok {
		re = compilePathTemplate(tmpl)
		pathRegexes[tmpl] = re
	}
	pathRegexMu.Unlock()
	return re.MatchString(path)
}

var (
	pathRegexMu sync.Mutex
	pathRegexes = map[string]*regexp.Regexp{}
	paramRe     = regexp.MustCompile(`\{[^{}]*\}`)
)

func compilePathTemplate(tmpl string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	last := 0
	for _, m := range paramRe.FindAllStringIndex(tmpl, -1) {
		b.WriteString(regexp.QuoteMeta(tmpl[last:m[0]]))
		if strings.HasSuffix(tmpl[m[0]:m[1]], ":path}") {
			b.WriteString(".*")
		} else {
			b.WriteString("[^/]+")
		}
		last = m[1]
	}
	b.WriteString(regexp.QuoteMeta(tmpl[last:]) + "$")
	return regexp.MustCompile(b.String())
}

func rulesFor(rules []Rule, method, path string) []Rule {
	var out []Rule
	for _, r := range rules {
		if r.Method == method && MatchPath(r.Path, path) {
			out = append(out, r)
		}
	}
	return out
}
