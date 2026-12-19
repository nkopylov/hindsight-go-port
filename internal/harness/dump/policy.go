// Package dump produces the canonical database dump of the harness (research note 14 §8):
// table policies from tables.yaml, content-based labels for live ids, column transforms and
// one sorted JCS line per row.
package dump

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Policy says how a table takes part in the dump.
type Policy string

// Table policies of 14 §8.1.
const (
	Exact        Policy = "exact"
	DrainedEmpty Policy = "drained-empty"
	Multiset     Policy = "multiset"
	Excluded     Policy = "excluded"
)

// Column transforms applied before the generic ones.
const (
	TransformWorker     = "worker"      // non-NULL → "W"
	TransformErrorClass = "error_class" // Python traceback/message → exception class
	TransformInputCount = "input_count" // JSON object → its input_count value, or null
)

// Reasoned is a list entry that must say why it exists (H8).
type Reasoned struct {
	Column    string   `yaml:"column,omitempty"`
	Transform string   `yaml:"transform,omitempty"`
	Pattern   string   `yaml:"pattern,omitempty"`
	Key       string   `yaml:"key,omitempty"`
	Columns   []string `yaml:"columns,omitempty"`
	// Total (unordered_json_lists): sibling key with the full count; a shorter list is a capped sample.
	Total string `yaml:"total,omitempty"`
	// Value (exclude_rows): rows whose Column equals it (as text) are left out of the dump.
	Value string `yaml:"value,omitempty"`
	// Tol, Band (float_tol): rows whose Key column equals Value compare within Tol absolute, and such a row
	// present on one side only is accepted when its Column lies within Tol of Band.
	Tol    float64 `yaml:"tol,omitempty"`
	Band   float64 `yaml:"band,omitempty"`
	Reason string  `yaml:"reason"`
}

// Table is the policy of one table.
type Table struct {
	Policy     Policy     `yaml:"policy"`
	Reason     string     `yaml:"reason,omitempty"`
	Columns    []string   `yaml:"columns,omitempty"` // multiset: the reduced tuple
	Volatile   []Reasoned `yaml:"volatile,omitempty"`
	FloatTol   []Reasoned `yaml:"float_tol,omitempty"` // read by the differ
	Transforms []Reasoned `yaml:"transforms,omitempty"`
	// UnorderedPairs are two columns holding one unordered pair; the dump writes the pair in label order.
	UnorderedPairs []Reasoned `yaml:"unordered_pairs,omitempty"`
	// UnorderedArrays are array columns whose element order carries no meaning; the dump sorts them,
	// and ids gone from the dump ("U?<n>", numbered in that order) become "U?".
	UnorderedArrays []Reasoned `yaml:"unordered_arrays,omitempty"`
	// ExcludeRows leaves out rows whose column equals the entry's value.
	ExcludeRows []Reasoned `yaml:"exclude_rows,omitempty"`
	// SumRows (differ): rows whose Column matches Pattern compare as one row per group of equal
	// other columns, with the entry's Columns summed.
	SumRows []Reasoned `yaml:"sum_rows,omitempty"`
}

// Orders of response lists (14 §8.4).
const (
	OrderScore = "score" // ranked by a score: ties (≤1e-12) compared as multisets, scores within 1e-9
	OrderTime  = "time"  // ordered by DB timestamps with a random-id tiebreak: equal-time runs compared as multisets
	// OrderUnchecked: membership follows heap order at an untied SQL LIMIT (no content key may be patched in);
	// only the length is compared. Must be scoped to a literal bank path.
	OrderUnchecked = "unchecked"
)

// ResponseRule names one ordered list in the response of an endpoint; everything else is compared exactly.
type ResponseRule struct {
	Endpoint  string   `yaml:"endpoint"`            // "METHOD /path/{param}/..."
	List      string   `yaml:"list"`                // dotted path of the list from the body root
	Order     string   `yaml:"order"`               // OrderScore | OrderTime | OrderUnchecked
	By        []string `yaml:"by"`                  // dotted keys inside an element that define the order
	Tolerance []string `yaml:"tolerance,omitempty"` // dotted key prefixes inside an element compared within 1e-9
	Reason    string   `yaml:"reason"`
}

// AcceptedStep is a known difference between two runs of one scenario: diffs of kind What in Step
// are reported as accepted, not as differences.
type AcceptedStep struct {
	Scenario string `yaml:"scenario"`
	Step     string `yaml:"step"`
	What     string `yaml:"what"`
	Reason   string `yaml:"reason"`
}

// Config is harness/dump/tables.yaml.
type Config struct {
	Version            int               `yaml:"version"`
	VolatileJSONKeys   []Reasoned        `yaml:"volatile_json_keys"`
	ErrorClassJSONKeys []Reasoned        `yaml:"error_class_json_keys"`
	TracebackJSONKeys  []Reasoned        `yaml:"traceback_json_keys"`  // response strings compared up to "\n\nTraceback:\n"
	UnorderedJSONLists []Reasoned        `yaml:"unordered_json_lists"` // "parent.child": a list of ids ordered by random id value, compared as a set
	Tables             map[string]*Table `yaml:"tables"`
	Responses          []ResponseRule    `yaml:"responses"`
	AcceptedSteps      []AcceptedStep    `yaml:"accepted_steps"`
	// CrossPlatform (D-XPLAT, deviations H-31) widens float_tol columns and response tolerance fields to
	// CrossPlatformTol absolute; set by --cross-platform, never by tables.yaml.
	CrossPlatform bool `yaml:"-"`
}

// Accepted reports whether a diff of kind what in step of scenario is a known difference.
func (c *Config) Accepted(scenario, step, what string) bool {
	return slices.ContainsFunc(c.AcceptedSteps, func(a AcceptedStep) bool {
		return a.Scenario == scenario && a.Step == step && a.What == what
	})
}

// CrossPlatformTol bounds pgvector float differences between platforms (D-XPLAT).
const CrossPlatformTol = 1e-6

// LoadConfig reads and validates tables.yaml; unknown keys are errors.
func LoadConfig(file string) (*Config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return ParseConfig(data)
}

// ParseConfig parses and validates tables.yaml content.
func ParseConfig(data []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("tables.yaml: %w", err)
	}
	return &c, c.Validate()
}

// Validate checks policies, transforms and that every special entry has a reason.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if c.Version != 1 {
		bad("version %d, want 1", c.Version)
	}
	if len(c.Tables) == 0 {
		bad("no tables")
	}
	for _, e := range c.VolatileJSONKeys {
		if _, err := path.Match(e.Pattern, ""); err != nil || e.Pattern == "" {
			bad("volatile_json_keys: bad pattern %q", e.Pattern)
		}
		if blank(e.Reason) {
			bad("volatile_json_keys %q: empty reason", e.Pattern)
		}
	}
	for _, e := range c.ErrorClassJSONKeys {
		if e.Key == "" || blank(e.Reason) {
			bad("error_class_json_keys %q: key and reason required", e.Key)
		}
	}
	for _, e := range c.TracebackJSONKeys {
		if e.Key == "" || blank(e.Reason) {
			bad("traceback_json_keys %q: key and reason required", e.Key)
		}
	}
	for _, e := range c.UnorderedJSONLists {
		if p, child, ok := strings.Cut(e.Key, "."); !ok || p == "" || child == "" || strings.Contains(child, ".") || blank(e.Reason) {
			bad("unordered_json_lists %q: key \"parent.child\" and reason required", e.Key)
		}
	}
	for _, rr := range c.Responses {
		method, p, _ := strings.Cut(rr.Endpoint, " ")
		if method == "" || !strings.HasPrefix(p, "/") {
			bad("responses %q: endpoint must be \"METHOD /path\"", rr.Endpoint)
		}
		if rr.Order == OrderUnchecked {
			if rr.List == "" || len(rr.By) > 0 || strings.Contains(p, "{") {
				bad("responses %s %s: order unchecked needs a list, no by, and a literal path", rr.Endpoint, rr.List)
			}
		} else if rr.List == "" || len(rr.By) == 0 || (rr.Order != OrderScore && rr.Order != OrderTime) {
			bad("responses %s %s: list, by and order (score|time|unchecked) required", rr.Endpoint, rr.List)
		}
		if blank(rr.Reason) {
			bad("responses %s %s: empty reason", rr.Endpoint, rr.List)
		}
	}
	for _, a := range c.AcceptedSteps {
		if a.Scenario == "" || a.Step == "" || a.What == "" || blank(a.Reason) {
			bad("accepted_steps %s %s: scenario, step, what and reason required", a.Scenario, a.Step)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Tables)) {
		t := c.Tables[name]
		if t == nil {
			bad("%s: empty entry", name)
			continue
		}
		switch t.Policy {
		case Exact:
		case DrainedEmpty, Excluded:
			if blank(t.Reason) {
				bad("%s: policy %s needs a reason", name, t.Policy)
			}
		case Multiset:
			if blank(t.Reason) {
				bad("%s: policy %s needs a reason", name, t.Policy)
			}
			if len(t.Columns) == 0 {
				bad("%s: multiset needs columns", name)
			}
		default:
			bad("%s: unknown policy %q", name, t.Policy)
		}
		for _, group := range []struct {
			what string
			list []Reasoned
		}{{"volatile", t.Volatile}, {"float_tol", t.FloatTol}, {"transforms", t.Transforms}, {"unordered_arrays", t.UnorderedArrays}, {"exclude_rows", t.ExcludeRows}, {"sum_rows", t.SumRows}} {
			for _, e := range group.list {
				if e.Column == "" {
					bad("%s.%s: entry without column", name, group.what)
				}
				if blank(e.Reason) {
					bad("%s.%s %s: empty reason", name, group.what, e.Column)
				}
			}
		}
		for _, e := range t.FloatTol {
			if (e.Tol != 0 || e.Band != 0) && (e.Tol <= 0 || e.Key == "" || e.Value == "") {
				bad("%s.float_tol %s: tol needs a positive value, key and value", name, e.Column)
			}
		}
		for _, e := range t.ExcludeRows {
			if e.Value == "" {
				bad("%s.exclude_rows %s: value required", name, e.Column)
			}
		}
		for _, e := range t.SumRows {
			if _, err := path.Match(e.Pattern, ""); err != nil || e.Pattern == "" || len(e.Columns) == 0 {
				bad("%s.sum_rows %s: pattern and columns required", name, e.Column)
			}
		}
		for _, e := range t.UnorderedPairs {
			if len(e.Columns) != 2 || blank(e.Reason) {
				bad("%s.unordered_pairs %v: two columns and a reason required", name, e.Columns)
			}
		}
		for _, e := range t.Transforms {
			if e.Transform != TransformWorker && e.Transform != TransformErrorClass && e.Transform != TransformInputCount {
				bad("%s.transforms %s: unknown transform %q", name, e.Column, e.Transform)
			}
		}
	}
	return errors.Join(errs...)
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

func (t *Table) unorderedArray(col string) bool {
	return slices.ContainsFunc(t.UnorderedArrays, func(e Reasoned) bool { return e.Column == col })
}

// sortArray sorts a rendered array column in place; gone ids lose their first-seen number.
func sortArray(list []any) {
	for i, x := range list {
		if s, ok := x.(string); ok && strings.HasPrefix(s, "U?") {
			list[i] = "U?"
		}
	}
	slices.SortStableFunc(list, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
}

// CheckComplete compares the tables present in the schema with the configured ones.
func (c *Config) CheckComplete(present []string) error {
	var errs []error
	for _, t := range present {
		if _, ok := c.Tables[t]; !ok {
			errs = append(errs, fmt.Errorf("table %q is not listed in tables.yaml", t))
		}
	}
	for _, t := range slices.Sorted(maps.Keys(c.Tables)) {
		if !slices.Contains(present, t) {
			errs = append(errs, fmt.Errorf("table %q from tables.yaml is missing in the schema", t))
		}
	}
	return errors.Join(errs...)
}

func (c *Config) volatileKey(k string) bool {
	for _, e := range c.VolatileJSONKeys {
		if ok, _ := path.Match(e.Pattern, k); ok {
			return true
		}
	}
	return false
}

// sortUnordered sorts, for every "parent.child" entry of unordered_json_lists, the rendered list
// v[child] (v the value under parent: an object, or a list of objects) so it compares as a multiset.
// With total set and v[total] > len(list), the members are a sample picked in random id order, so
// only the length is kept (every member becomes "?"). With total set, ids gone from the dump ("U?<n>",
// numbered in first-seen order, which here is random id order) become "U?".
func (c *Config) sortUnordered(parent string, v any) {
	objs, _ := v.([]any)
	if m, ok := v.(map[string]any); ok {
		objs = []any{m}
	}
	for _, e := range c.UnorderedJSONLists {
		p, child, _ := strings.Cut(e.Key, ".")
		if p != parent {
			continue
		}
		for _, o := range objs {
			m, _ := o.(map[string]any)
			list, ok := m[child].([]any)
			if !ok {
				continue
			}
			if n, err := strconv.ParseFloat(fmt.Sprint(m[e.Total]), 64); e.Total != "" && err == nil && n > float64(len(list)) {
				for i := range list {
					list[i] = "?"
				}
				continue
			}
			if e.Total != "" {
				for i, x := range list {
					if s, ok := x.(string); ok && strings.HasPrefix(s, "U?") {
						list[i] = "U?"
					}
				}
			}
			slices.SortStableFunc(list, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		}
	}
}

func (c *Config) tracebackKey(k string) bool {
	return slices.ContainsFunc(c.TracebackJSONKeys, func(e Reasoned) bool { return e.Key == k })
}

func (c *Config) errorClassKey(k string) bool {
	return slices.ContainsFunc(c.ErrorClassJSONKeys, func(e Reasoned) bool { return e.Key == k })
}

func (t *Table) volatileColumn(col string) bool {
	return slices.ContainsFunc(t.Volatile, func(e Reasoned) bool { return e.Column == col })
}

func (t *Table) transform(col string) string {
	for _, e := range t.Transforms {
		if e.Column == col {
			return e.Transform
		}
	}
	return ""
}
