package recallcmp

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// VolatileKey is a response path left out of the JSON comparison (harness/recall/volatile.yaml).
// Path segments are object keys, "[]" for any array element and "*" for any key, joined by dots:
// trace.retrieval_results[].duration_seconds.
type VolatileKey struct {
	Path      string `yaml:"path"`
	Reason    string `yaml:"reason"`
	Deviation string `yaml:"deviation"`
}

// VolatileDrop leaves out the elements of an array whose string field Key matches Pattern, on both
// sides, before the array is compared: elements whose presence is itself volatile.
type VolatileDrop struct {
	Path      string `yaml:"path"`
	Key       string `yaml:"key"`
	Pattern   string `yaml:"pattern"`
	Reason    string `yaml:"reason"`
	Deviation string `yaml:"deviation"`
	segs      []string
	re        *regexp.Regexp
}

// Volatile is the set of keys of a volatile.yaml.
type Volatile struct {
	Keys  []VolatileKey   `yaml:"keys"`
	Drops []*VolatileDrop `yaml:"drop_elements"`
	segs  [][]string
}

var deviationID = regexp.MustCompile(`^(P3-D[0-9]+|RP-[0-9a-z]+|H-[0-9]+)$`)

// LoadVolatile reads and checks a volatile.yaml: every key needs a reason and a deviation id.
func LoadVolatile(path string) (*Volatile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v := &Volatile{}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, k := range v.Keys {
		if k.Path == "" || strings.TrimSpace(k.Reason) == "" || !deviationID.MatchString(k.Deviation) {
			return nil, fmt.Errorf("%s: key %q needs a path, a reason and a deviation id", path, k.Path)
		}
	}
	for _, d := range v.Drops {
		if d.Path == "" || d.Key == "" || strings.TrimSpace(d.Reason) == "" || !deviationID.MatchString(d.Deviation) {
			return nil, fmt.Errorf("%s: drop_elements %q needs a path, a key, a reason and a deviation id", path, d.Path)
		}
		if d.re, err = regexp.Compile(d.Pattern); err != nil {
			return nil, fmt.Errorf("%s: drop_elements %q: %w", path, d.Path, err)
		}
	}
	v.compile()
	return v, nil
}

func (v *Volatile) compile() {
	v.segs = nil
	for _, k := range v.Keys {
		v.segs = append(v.segs, splitPath(k.Path))
	}
	for _, d := range v.Drops {
		d.segs = splitPath(d.Path)
	}
}

// FilterArray drops the elements a drop rule of the array's path (segments; "[]" for an array
// element) selects.
func (v *Volatile) FilterArray(path []string, arr []any) []any {
	if v == nil {
		return arr
	}
	for _, d := range v.Drops {
		if !matchSegs(d.segs, path) {
			continue
		}
		kept := make([]any, 0, len(arr))
		for _, e := range arr {
			if m, ok := e.(map[string]any); ok {
				if s, ok := m[d.Key].(string); ok && d.re.MatchString(s) {
					continue
				}
			}
			kept = append(kept, e)
		}
		arr = kept
	}
	return arr
}

func matchSegs(segs, path []string) bool {
	if len(segs) != len(path) {
		return false
	}
	for i, s := range segs {
		if s != path[i] && (s != "*" || path[i] == "[]") {
			return false
		}
	}
	return true
}

func splitPath(p string) []string {
	var out []string
	for _, s := range strings.Split(p, ".") {
		n := 0
		for strings.HasSuffix(s, "[]") {
			s = strings.TrimSuffix(s, "[]")
			n++
		}
		if s != "" {
			out = append(out, s)
		}
		for range n {
			out = append(out, "[]")
		}
	}
	return out
}

// Match reports whether the path (segments; "[]" for an array element) is volatile.
func (v *Volatile) Match(path []string) bool {
	if v == nil {
		return false
	}
	for _, segs := range v.segs {
		if matchSegs(segs, path) {
			return true
		}
	}
	return false
}

// Leaves are the last segments of the volatile paths.
func (v *Volatile) Leaves() map[string]bool {
	if v == nil {
		return nil
	}
	m := map[string]bool{}
	for _, segs := range v.segs {
		m[segs[len(segs)-1]] = true
	}
	return m
}
