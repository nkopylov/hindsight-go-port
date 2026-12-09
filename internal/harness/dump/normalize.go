package dump

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

// Response tolerances of 14 §8.4.
const (
	scoreTol = 1e-9  // scores of the two servers
	tieTol   = 1e-12 // scores this close form one tie group
)

// NormalizeResponse canonicalises an API response body (14 §8.4) with the label map of the dump taken
// right after the step: ids become labels (ids unknown to the dump become U?<n> in key order),
// whole-string timestamps become T0-relative, volatile JSON keys are dropped.
func NormalizeResponse(body []byte, labels map[string]string, t0 time.Time, cfg *Config) (any, error) {
	v, err := jcs.Decode(body)
	if err != nil {
		return nil, err
	}
	unknown := map[string]string{}
	r := &renderer{cfg: cfg, t0: t0, ids: func(k string) string {
		if lb, ok := labels[k]; ok {
			return lb
		}
		if lb, ok := unknown[k]; ok {
			return lb
		}
		lb := "U?" + strconv.Itoa(len(unknown)+1)
		unknown[k] = lb
		return lb
	}}
	return r.json(v), nil
}

// CompareResponses compares two normalised bodies of the same request. endpoint is "METHOD /path"
// (a query string is ignored). Lists named by the endpoint's rules are compared by their order
// (score or time) with tie groups as multisets; everything else exactly. No result means equal.
func CompareResponses(endpoint string, a, b any, cfg *Config) []string {
	c := &respCompare{tol: scoreTol, cfg: cfg}
	if cfg.CrossPlatform {
		c.tol = CrossPlatformTol
	}
	for i := range cfg.Responses {
		if rr := &cfg.Responses[i]; matchEndpoint(rr.Endpoint, endpoint) {
			c.rules = append(c.rules, rr)
		}
	}
	c.walk("", "$", a, b, nil)
	return c.diffs
}

func matchEndpoint(tmpl, endpoint string) bool {
	tm, tp, _ := strings.Cut(tmpl, " ")
	em, ep, _ := strings.Cut(endpoint, " ")
	ep, _, _ = strings.Cut(ep, "?")
	if !strings.EqualFold(tm, em) {
		return false
	}
	ts, es := strings.Split(tp, "/"), strings.Split(ep, "/")
	if len(ts) != len(es) {
		return false
	}
	for i, s := range ts {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			if es[i] == "" {
				return false
			}
		} else if s != es[i] {
			return false
		}
	}
	return true
}

type respCompare struct {
	cfg   *Config
	rules []*ResponseRule
	tol   float64
	diffs []string
}

func (c *respCompare) add(format string, a ...any) {
	c.diffs = append(c.diffs, fmt.Sprintf(format, a...))
}

func join(dotted, key string) string {
	if dotted == "" {
		return key
	}
	return dotted + "." + key
}

// walk compares a and b at the dotted path (keys only, from the body root) shown as display.
// rule is set inside the elements of a rule's list: numbers under its tolerance prefixes compare
// within 1e-9, and nested lists are not matched against rules again.
func (c *respCompare) walk(dotted, display string, a, b any, rule *ResponseRule) {
	if rule == nil {
		for _, rr := range c.rules {
			if rr.List != dotted {
				continue
			}
			la, oka := a.([]any)
			lb, okb := b.([]any)
			if oka && okb {
				c.list(rr, display, la, lb)
				return
			}
		}
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			c.add("%s: A %s, B %s", display, show(a, true), show(b, true))
			return
		}
		for _, k := range unionKeys(x, y) {
			av, inA := x[k]
			bv, inB := y[k]
			if !inA || !inB {
				c.add("%s.%s: A %s, B %s", display, k, show(av, inA), show(bv, inB))
				continue
			}
			if c.cfg.tracebackKey(k) {
				av, bv = withoutTraceback(av), withoutTraceback(bv)
			}
			c.walk(join(dotted, k), display+"."+k, av, bv, rule)
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			c.add("%s: A %s, B %s", display, show(a, true), show(b, true))
			return
		}
		for i := range x {
			c.walk(dotted, display+"["+strconv.Itoa(i)+"]", x[i], y[i], rule)
		}
	default:
		if rule != nil && c.tolerant(rule, dotted) {
			xf, okx := number(a)
			yf, oky := number(b)
			if okx && oky {
				if math.Abs(xf-yf) > c.tol {
					c.add("%s: A %s, B %s (beyond %g)", display, show(a, true), show(b, true), c.tol)
				}
				return
			}
		}
		if !jsonEqual(a, b) {
			c.add("%s: A %s, B %s", display, show(a, true), show(b, true))
		}
	}
}

func withoutTraceback(v any) any {
	if s, ok := v.(string); ok {
		s, _, _ = strings.Cut(s, "\n\nTraceback:\n")
		return s
	}
	return v
}

func (c *respCompare) tolerant(rule *ResponseRule, dotted string) bool {
	for _, p := range rule.Tolerance {
		full := rule.List + "." + p
		if dotted == full || strings.HasPrefix(dotted, full+".") {
			return true
		}
	}
	return false
}

// list compares an ordered list: same length, elements in order, runs of tied elements (on either
// side) as multisets.
func (c *respCompare) list(rule *ResponseRule, display string, a, b []any) {
	if len(a) != len(b) {
		c.add("%s: %d items in A, %d in B", display, len(a), len(b))
		return
	}
	if rule.Order == OrderUnchecked {
		return
	}
	for start := 0; start < len(a); {
		end := start + 1
		for end < len(a) && (tied(rule, a[end-1], a[end]) || tied(rule, b[end-1], b[end])) {
			end++
		}
		if end-start == 1 {
			c.walk(rule.List, display+"["+strconv.Itoa(start)+"]", a[start], b[start], rule)
		} else {
			c.group(rule, display, start, a[start:end], b[start:end])
		}
		start = end
	}
}

func (c *respCompare) group(rule *ResponseRule, display string, start int, a, b []any) {
	used := make([]bool, len(b))
	var onlyA []string
	for _, x := range a {
		found := false
		for j, y := range b {
			if used[j] {
				continue
			}
			sub := &respCompare{cfg: c.cfg, rules: c.rules, tol: c.tol}
			sub.walk(rule.List, "", x, y, rule)
			if len(sub.diffs) == 0 {
				used[j], found = true, true
				break
			}
		}
		if !found {
			onlyA = append(onlyA, show(x, true))
		}
	}
	if len(onlyA) == 0 {
		return
	}
	var onlyB []string
	for j, y := range b {
		if !used[j] {
			onlyB = append(onlyB, show(y, true))
		}
	}
	c.add("%s[%d:%d]: tie group differs; only in A: %s; only in B: %s", display, start, start+len(a),
		strings.Join(onlyA, ", "), strings.Join(onlyB, ", "))
}

// tied reports whether two neighbouring elements share their order keys: scores within 1e-12, or
// equal (normalised) timestamps.
func tied(rule *ResponseRule, x, y any) bool {
	for _, k := range rule.By {
		xv, okx := lookup(x, k)
		yv, oky := lookup(y, k)
		if !okx || !oky {
			return false
		}
		if rule.Order == OrderScore {
			xf, ok1 := number(xv)
			yf, ok2 := number(yv)
			if !ok1 || !ok2 || math.Abs(xf-yf) > tieTol {
				return false
			}
		} else if !jsonEqual(xv, yv) {
			return false
		}
	}
	return true
}

func lookup(v any, dotted string) (any, bool) {
	for k := range strings.SplitSeq(dotted, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[k]; !ok {
			return nil, false
		}
	}
	return v, true
}
