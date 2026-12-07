package httpdiff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
)

// object is a JSON object with its key order.
type object struct {
	keys []string
	vals map[string]any
}

// timeVal is a whole-string timestamp: its form class and the normalised moment.
type timeVal struct {
	class  string
	moment string
	raw    string
}

func decodeOrdered(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("data after the top-level value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := &object{vals: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k := kt.(string)
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				if _, dup := o.vals[k]; !dup {
					o.keys = append(o.keys, k)
				}
				o.vals[k] = v
			}
			_, err := dec.Token()
			return o, err
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			_, err := dec.Token()
			return arr, err
		}
		return nil, fmt.Errorf("unexpected %v", t)
	default:
		return tok, nil
	}
}

var (
	idPattern   = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|\b(?:mm|kp|kf)-[0-9a-f]{32}\b`)
	timePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([T ])\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}(?::?\d{2})?)?$`)
)

// TimeClass is the form of a timestamp string that must match exactly: separator, number of
// fraction digits, offset spelling.
func TimeClass(s string) (string, bool) {
	m := timePattern.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	zone := m[3]
	if zone == "" {
		zone = "naive"
	}
	frac := 0
	if m[2] != "" {
		frac = len(m[2]) - 1
	}
	return fmt.Sprintf("sep=%q frac=%d zone=%s", m[1], frac, zone), true
}

// normalizer turns one side's decoded body into its comparable form.
type normalizer struct {
	side   *Side
	t0     time.Time
	rank   bool
	ranks  map[int64]int
	rules  []Rule
	ignore []string
}

func (n *normalizer) rule(p, kind string) bool {
	for _, r := range n.rules {
		if r.JSONPath == p && r.Kind == kind {
			return true
		}
	}
	return false
}

func (n *normalizer) ignored(p, key string) bool {
	for _, g := range n.ignore {
		if ok, _ := path.Match(g, key); ok {
			return true
		}
		if ok, _ := path.Match(g, p); ok {
			return true
		}
	}
	return false
}

func childPath(p, key string) string {
	if p == "" {
		return key
	}
	return p + "." + key
}

// prune drops the ignored keys.
func (n *normalizer) prune(v any, p string) any {
	switch x := v.(type) {
	case *object:
		o := &object{vals: map[string]any{}}
		for _, k := range x.keys {
			cp := childPath(p, k)
			if n.ignored(cp, k) {
				continue
			}
			o.keys = append(o.keys, k)
			o.vals[k] = n.prune(x.vals[k], cp)
		}
		return o
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = n.prune(e, p+"[]")
		}
		return out
	}
	return v
}

func (n *normalizer) collectTimes(v any) {
	switch x := v.(type) {
	case *object:
		for _, k := range x.keys {
			n.collectTimes(x.vals[k])
		}
	case []any:
		for _, e := range x {
			n.collectTimes(e)
		}
	case string:
		if _, ok := TimeClass(x); ok {
			if t, ok := dump.ParseISOTime(x); ok {
				n.ranks[t.UnixMicro()] = 0
			}
		}
	}
}

func (n *normalizer) moment(t time.Time) string {
	if n.rank {
		return "R" + strconv.Itoa(n.ranks[t.UnixMicro()])
	}
	return dump.FormatTime(t, n.t0)
}

// normalize labels ids (first appearance per side), turns timestamps into timeVal, sorts multiset
// lists by their id-masked canonical form and the keys of key-order-free objects.
func (n *normalizer) normalize(v any) any {
	if n.rank {
		n.ranks = map[int64]int{}
		n.collectTimes(v)
		ms := make([]int64, 0, len(n.ranks))
		for m := range n.ranks {
			ms = append(ms, m)
		}
		slices.Sort(ms)
		for i, m := range ms {
			n.ranks[m] = i + 1
		}
	}
	return n.walk(v, "")
}

func (n *normalizer) walk(v any, p string) any {
	switch x := v.(type) {
	case *object:
		keys := x.keys
		if n.rule(p, KindKeys) {
			keys = slices.Sorted(slices.Values(keys))
		}
		o := &object{keys: keys, vals: map[string]any{}}
		for _, k := range keys {
			o.vals[k] = n.walk(x.vals[k], childPath(p, k))
		}
		return o
	case []any:
		elems := slices.Clone(x)
		if n.rule(p, KindMultiset) {
			slices.SortStableFunc(elems, func(a, b any) int {
				return strings.Compare(n.maskedKey(a), n.maskedKey(b))
			})
		}
		out := make([]any, len(elems))
		for i, e := range elems {
			out[i] = n.walk(e, p+"[]")
		}
		return out
	case string:
		if cls, ok := TimeClass(x); ok {
			if t, ok := dump.ParseISOTime(x); ok {
				return timeVal{class: cls, moment: n.moment(t), raw: x}
			}
		}
		return idPattern.ReplaceAllStringFunc(x, n.side.label)
	}
	return v
}

// maskedKey is the canonical text of v with ids masked and times reduced to their moment.
func (n *normalizer) maskedKey(v any) string {
	var b strings.Builder
	var enc func(v any)
	enc = func(v any) {
		switch x := v.(type) {
		case *object:
			b.WriteByte('{')
			for _, k := range slices.Sorted(slices.Values(x.keys)) {
				b.WriteString(strconv.Quote(k))
				b.WriteByte(':')
				enc(x.vals[k])
				b.WriteByte(',')
			}
			b.WriteByte('}')
		case []any:
			b.WriteByte('[')
			for _, e := range x {
				enc(e)
				b.WriteByte(',')
			}
			b.WriteByte(']')
		case string:
			if _, ok := TimeClass(x); ok {
				if t, ok := dump.ParseISOTime(x); ok {
					b.WriteString(strconv.Quote(n.moment(t)))
					return
				}
			}
			b.WriteString(strconv.Quote(idPattern.ReplaceAllString(x, "?")))
		default:
			fmt.Fprint(&b, x)
		}
	}
	enc(v)
	return b.String()
}

// comparer collects the differences between two normalised bodies.
type comparer struct {
	diffs []string
}

func (c *comparer) add(format string, a ...any) { c.diffs = append(c.diffs, fmt.Sprintf(format, a...)) }

func display(p string) string {
	if p == "" {
		return "$"
	}
	return "$." + p
}

func (c *comparer) compare(a, b any, p string) {
	switch x := a.(type) {
	case *object:
		y, ok := b.(*object)
		if !ok {
			c.add("%s: A %s, B %s", display(p), show(a), show(b))
			return
		}
		missing, extra := false, false
		for _, k := range x.keys {
			if _, ok := y.vals[k]; !ok {
				c.add("%s: key %q only in A", display(p), k)
				missing = true
			}
		}
		for _, k := range y.keys {
			if _, ok := x.vals[k]; !ok {
				c.add("%s: key %q only in B", display(p), k)
				extra = true
			}
		}
		if !missing && !extra && !slices.Equal(x.keys, y.keys) {
			c.add("%s: key order A %v, B %v", display(p), x.keys, y.keys)
		}
		for _, k := range x.keys {
			if bv, ok := y.vals[k]; ok {
				c.compare(x.vals[k], bv, childPath(p, k))
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok {
			c.add("%s: A %s, B %s", display(p), show(a), show(b))
			return
		}
		if len(x) != len(y) {
			c.add("%s: %d items in A, %d in B", display(p), len(x), len(y))
			return
		}
		for i := range x {
			c.compare(x[i], y[i], p+"["+strconv.Itoa(i)+"]")
		}
	case timeVal:
		y, ok := b.(timeVal)
		if !ok {
			c.add("%s: A %s, B %s", display(p), show(a), show(b))
			return
		}
		if x.class != y.class {
			c.add("%s: time form A %q (%s), B %q (%s)", display(p), x.raw, x.class, y.raw, y.class)
		}
		if x.moment != y.moment {
			c.add("%s: time A %s, B %s", display(p), x.moment, y.moment)
		}
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			c.add("%s: A %s, B %s", display(p), show(a), show(b))
			return
		}
		if !numbersEqual(string(x), string(y)) {
			c.add("%s: A %s, B %s", display(p), x, y)
		}
	default:
		if a != b {
			c.add("%s: A %s, B %s", display(p), show(a), show(b))
		}
	}
}

func isFloatLiteral(s string) bool { return strings.ContainsAny(s, ".eE") }

// numbersEqual: an int and a float never match (1 vs 1.0); floats within 1e-9 relative.
func numbersEqual(a, b string) bool {
	if isFloatLiteral(a) != isFloatLiteral(b) {
		return false
	}
	if !isFloatLiteral(a) {
		return a == b
	}
	x, err1 := strconv.ParseFloat(a, 64)
	y, err2 := strconv.ParseFloat(b, 64)
	if err1 != nil || err2 != nil {
		return a == b
	}
	if x == y {
		return true
	}
	return math.Abs(x-y) <= 1e-9*math.Max(math.Abs(x), math.Abs(y))
}

func show(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case *object:
		return fmt.Sprintf("object%v", x.keys)
	case []any:
		return fmt.Sprintf("list(%d)", len(x))
	case timeVal:
		return strconv.Quote(x.raw)
	case string:
		if len(x) > 120 {
			x = x[:120] + "..."
		}
		return strconv.Quote(x)
	}
	return fmt.Sprint(v)
}

// reduce422 keeps only type and loc of each item of a list detail (DV-05); it returns the msg of
// every item so the caller can count msg matches.
func reduce422(v any) (any, []string) {
	o, ok := v.(*object)
	if !ok {
		return v, nil
	}
	items, ok := o.vals["detail"].([]any)
	if !ok {
		return v, nil
	}
	var msgs []string
	out := make([]any, len(items))
	for i, it := range items {
		io, ok := it.(*object)
		if !ok {
			out[i] = it
			continue
		}
		r := &object{vals: map[string]any{}}
		for _, k := range []string{"type", "loc"} {
			if val, ok := io.vals[k]; ok {
				r.keys = append(r.keys, k)
				r.vals[k] = val
			}
		}
		m, _ := io.vals["msg"].(string)
		msgs = append(msgs, m)
		out[i] = r
	}
	no := &object{keys: o.keys, vals: map[string]any{}}
	for _, k := range o.keys {
		no.vals[k] = o.vals[k]
	}
	no.vals["detail"] = out
	return no, msgs
}

// lookup returns the value at a dotted path of a decoded body as text (strings bare, others JSON).
func lookup(v any, dotted string) (string, bool) {
	for k := range strings.SplitSeq(dotted, ".") {
		switch x := v.(type) {
		case *object:
			var ok bool
			if v, ok = x.vals[k]; !ok {
				return "", false
			}
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(x) {
				return "", false
			}
			v = x[i]
		default:
			return "", false
		}
	}
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return string(x), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}
