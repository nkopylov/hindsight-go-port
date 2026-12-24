package dump

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

// labelType is one labelled entity type of 14 §8.2, processed in this order every round.
type labelType struct {
	table, idCol, prefix string
	observation          *bool // filter on fact_type: nil = every row
}

var (
	yes = true
	no  = false
)

var labelTypes = []labelType{
	{table: "banks", idCol: "internal_id", prefix: "BK"},
	{table: "documents", idCol: "id", prefix: "DOC"},
	{table: "entities", idCol: "id", prefix: "E"},
	{table: "memory_units", idCol: "id", prefix: "MU", observation: &no},
	{table: "memory_units", idCol: "id", prefix: "OBS", observation: &yes},
	{table: "invalidated_memory_units", idCol: "id", prefix: "MU", observation: &no},
	{table: "invalidated_memory_units", idCol: "id", prefix: "OBS", observation: &yes},
	{table: "mental_models", idCol: "id", prefix: "MM"},
	{table: "knowledge_pages", idCol: "id", prefix: "PG"},
	{table: "directives", idCol: "id", prefix: "DIR"},
	{table: "webhooks", idCol: "id", prefix: "WH"},
	{table: "async_operations", idCol: "operation_id", prefix: "OP"},
}

// historyTables get "H" labels for their identity ids, ranked by (parent label, changed_at, content).
var historyTables = []struct{ table, parent string }{
	{"mental_model_history", "mental_model_id"},
	{"observation_history", "observation_id"},
}

type labeler struct {
	cfg    *Config
	t0     time.Time
	tables map[string]*table
	labels map[string]string // live id key → label
	counts map[string]int    // prefix → labels issued
	groups [][]string        // interchangeable rows (identical up to ids)
}

func newLabeler(cfg *Config, t0 time.Time, tables map[string]*table) *labeler {
	return &labeler{cfg: cfg, t0: t0, tables: tables, labels: map[string]string{}, counts: map[string]int{}}
}

func (l *labeler) assign(prefix string, keys ...string) string {
	l.counts[prefix]++
	lb := prefix + strconv.Itoa(l.counts[prefix])
	for _, k := range keys {
		l.labels[k] = lb
	}
	return lb
}

// candidate is one live id still waiting for a label, with every row that carries it as own id.
type candidate struct {
	keys []string
	rows []row
	bank string
	fp   string
}

func (l *labeler) candidates(lt labelType) []*candidate {
	t := l.tables[lt.table]
	if t == nil {
		return nil
	}
	var out []*candidate
	byKey := map[string]*candidate{}
	for _, rw := range t.rows {
		if lt.observation != nil && (rw["fact_type"] == "observation") != *lt.observation {
			continue
		}
		id, _ := rw[lt.idCol].(string)
		m := idPattern.FindString(id)
		if m == "" {
			continue // a caller-chosen id is data, not a live id
		}
		key := strings.ToLower(m)
		bank, _ := rw["bank_id"].(string)
		c := byKey[key]
		if c == nil {
			c = &candidate{keys: []string{key}, bank: bank}
			if lt.table == "banks" {
				c.keys = append(c.keys, bankUIDKey(strings.ReplaceAll(key, "-", "")[:16]))
			}
			byKey[key] = c
			out = append(out, c)
		}
		c.rows = append(c.rows, rw)
		c.bank = min(c.bank, bank)
	}
	return out
}

// fingerprint is the canonical content of rows with unlabelled ids as "?" and column skip left out.
func (l *labeler) fingerprint(t *table, rows []row, skip string) (string, error) {
	r := &renderer{cfg: l.cfg, t0: l.t0, ids: func(k string) string {
		if lb, ok := l.labels[k]; ok {
			return lb
		}
		return "?"
	}}
	fps := make([]string, len(rows))
	for i, rw := range rows {
		b, err := jcs.Marshal(renderRow(r, t, rw, skip))
		if err != nil {
			return "", err
		}
		fps[i] = string(b)
	}
	slices.Sort(fps)
	return strings.Join(fps, "\n"), nil
}

func sameContent(a, b *candidate) bool { return a.bank == b.bank && a.fp == b.fp }

// run assigns labels by content refinement (14 §8.2): each round labels every candidate whose
// fingerprint is unique within its type; when a round makes no progress, the first type with
// pending candidates labels them in fingerprint order and records the ties as interchangeable.
func (l *labeler) run() error {
	pending := make([][]*candidate, len(labelTypes))
	for i, lt := range labelTypes {
		pending[i] = l.candidates(lt)
	}
	for {
		progress := false
		for i, lt := range labelTypes {
			cs := slices.DeleteFunc(pending[i], func(c *candidate) bool { _, done := l.labels[c.keys[0]]; return done })
			if len(cs) == 0 {
				pending[i] = nil
				continue
			}
			t := l.tables[lt.table]
			for _, c := range cs {
				fp, err := l.fingerprint(t, c.rows, "")
				if err != nil {
					return err
				}
				c.fp = fp
			}
			slices.SortStableFunc(cs, func(a, b *candidate) int { return cmp.Or(cmp.Compare(a.bank, b.bank), cmp.Compare(a.fp, b.fp)) })
			var rest []*candidate
			for j, c := range cs {
				if (j > 0 && sameContent(cs[j-1], c)) || (j+1 < len(cs) && sameContent(c, cs[j+1])) {
					rest = append(rest, c)
					continue
				}
				l.assign(lt.prefix, c.keys...)
				progress = true
			}
			pending[i] = rest
		}
		if progress {
			continue
		}
		i := slices.IndexFunc(pending, func(cs []*candidate) bool { return len(cs) > 0 })
		if i < 0 {
			break
		}
		cs := pending[i]
		for j := 0; j < len(cs); {
			var group []string
			k := j
			for ; k < len(cs) && sameContent(cs[j], cs[k]); k++ {
				group = append(group, l.assign(labelTypes[i].prefix, cs[k].keys...))
			}
			if len(group) > 1 {
				l.groups = append(l.groups, group)
			}
			j = k
		}
		pending[i] = nil
	}
	return l.history()
}

func (l *labeler) history() error {
	for _, h := range historyTables {
		t := l.tables[h.table]
		if t == nil {
			continue
		}
		type hrow struct {
			rw     row
			parent string
			at     time.Time
			fp     string
		}
		r := &renderer{cfg: l.cfg, t0: l.t0, ids: func(k string) string {
			if lb, ok := l.labels[k]; ok {
				return lb
			}
			return "?"
		}}
		hs := make([]hrow, len(t.rows))
		for i, rw := range t.rows {
			fp, err := l.fingerprint(t, []row{rw}, "id")
			if err != nil {
				return err
			}
			parent, _ := rw[h.parent].(string)
			at, _ := rw["changed_at"].(time.Time)
			hs[i] = hrow{rw: rw, parent: r.str(parent), at: at, fp: fp}
		}
		key := func(a, b hrow) int {
			return cmp.Or(cmp.Compare(a.parent, b.parent), a.at.Compare(b.at), cmp.Compare(a.fp, b.fp))
		}
		slices.SortStableFunc(hs, key)
		for j := 0; j < len(hs); {
			var group []string
			k := j
			for ; k < len(hs) && key(hs[j], hs[k]) == 0; k++ {
				id, ok := hs[k].rw["id"].(int64)
				if !ok {
					continue
				}
				lb := l.assign("H", h.table+":"+strconv.FormatInt(id, 10))
				hs[k].rw["id"] = label(lb)
				group = append(group, lb)
			}
			if len(group) > 1 {
				l.groups = append(l.groups, group)
			}
			j = k
		}
	}
	return nil
}

// render produces the sorted JCS lines of every dumped table. Ids that never got a label become
// "U?<n>", numbered by first appearance in the sorted output.
func (l *labeler) render(names []string) (map[string][]string, error) {
	type pass1 struct {
		line    string
		unknown []string
	}
	firsts := make(map[string][]pass1, len(names))
	for _, name := range names {
		t := l.tables[name]
		rows := make([]pass1, len(t.rows))
		for i, rw := range t.rows {
			p := &rows[i]
			r := &renderer{cfg: l.cfg, t0: l.t0, ids: func(k string) string {
				if lb, ok := l.labels[k]; ok {
					return lb
				}
				p.unknown = append(p.unknown, k)
				return "U?"
			}}
			b, err := jcs.Marshal(renderRow(r, t, rw, ""))
			if err != nil {
				return nil, err
			}
			p.line = string(b)
		}
		slices.SortStableFunc(rows, func(a, b pass1) int { return cmp.Compare(a.line, b.line) })
		firsts[name] = rows
	}
	n := 0
	for _, name := range names {
		for _, p := range firsts[name] {
			for _, k := range p.unknown {
				if _, ok := l.labels[k]; !ok {
					n++
					l.labels[k] = "U?" + strconv.Itoa(n)
				}
			}
		}
	}
	r := &renderer{cfg: l.cfg, t0: l.t0, ids: func(k string) string { return l.labels[k] }}
	out := make(map[string][]string, len(names))
	for _, name := range names {
		t := l.tables[name]
		lines := make([]string, len(t.rows))
		for i, rw := range t.rows {
			b, err := jcs.Marshal(renderRow(r, t, rw, ""))
			if err != nil {
				return nil, err
			}
			lines[i] = string(b)
		}
		slices.Sort(lines)
		out[name] = lines
	}
	return out, nil
}

// renderRow is the canonical object of one row: the policy's columns minus volatile ones and skip.
func renderRow(r *renderer, t *table, rw row, skip string) map[string]any {
	out := make(map[string]any, len(t.cols))
	for _, c := range t.cols {
		if c.name == skip || t.pol.volatileColumn(c.name) {
			continue
		}
		if t.pol.Policy == Multiset && !slices.Contains(t.pol.Columns, c.name) {
			continue
		}
		out[c.name] = r.value(t.pol.transform(c.name), rw[c.name])
		if r.cfg != nil {
			r.cfg.sortUnordered(c.name, out[c.name]) // a JSON column is the parent of its top-level keys
		}
		if list, ok := out[c.name].([]any); ok && t.pol.unorderedArray(c.name) {
			sortArray(list)
		}
	}
	maskFailedEnd(out)
	for _, p := range t.pol.UnorderedPairs {
		a, aok := out[p.Columns[0]].(string)
		b, bok := out[p.Columns[1]].(string)
		if aok && bok && b < a {
			out[p.Columns[0]], out[p.Columns[1]] = b, a
		}
	}
	return out
}
