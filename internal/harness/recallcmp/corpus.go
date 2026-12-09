// Package recallcmp is the comparator of hsrun recall-compare (plan phase 3 P3.9): two servers answer
// the same recall corpus on one database, and their responses, per-request SQL, temporal windows and
// llm_requests rows are compared.
package recallcmp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Row is one line of a recall query corpus (testdata/recall/queries/*.jsonl).
type Row struct {
	ID           string   `json:"id"`
	Base         string   `json:"base"`
	Profile      string   `json:"profile"`
	Bank         string   `json:"bank"`
	Scenario     string   `json:"scenario"`
	Lang         string   `json:"lang"`
	Cats         []string `json:"cats"`
	ExpectStatus int      `json:"expect_status"`
	QueryTokens  int      `json:"query_tokens"`
	EmbedText    *string  `json:"embed_text"`
	Body         string   `json:"body"`

	// Setup is SQL the harness runs before the request reaches either side; Teardown after both.
	Setup    []string `json:"setup,omitempty"`
	Teardown []string `json:"teardown,omitempty"`
	// Lock is a table the harness holds in ACCESS EXCLUSIVE mode while each side answers; the
	// row's SQL is not compared, since cancelled statements are logged differently (DV-26).
	Lock string `json:"lock,omitempty"`
	// DisconnectMS > 0: the client gives up after that many milliseconds; the side's status is
	// read from its log.
	DisconnectMS int `json:"disconnect_ms,omitempty"`

	// AnalyzerPath is the reference analyzer stage for this request: extract_period, no_signal,
	// dateparser, error, or none when the analyzer does not run.
	AnalyzerPath string `json:"-"`
}

// LoadRows reads a corpus file. Ids must be unique.
func LoadRows(path string) ([]*Row, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var rows []*Row
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		r := &Row{}
		if err := json.Unmarshal(line, r); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		if strings.ContainsRune(r.Body, utf8.RuneError) && !bytes.Contains(line, []byte("\\ufffd")) && !bytes.ContainsRune(line, utf8.RuneError) {
			return nil, fmt.Errorf("%s:%d: body has a lone surrogate at the corpus level; it would not reach the servers unchanged", path, n)
		}
		if r.ID == "" || seen[r.ID] {
			return nil, fmt.Errorf("%s:%d: empty or duplicate id %q", path, n, r.ID)
		}
		seen[r.ID] = true
		rows = append(rows, r)
	}
	return rows, sc.Err()
}

// RequestPath is the recall route of the row's bank.
func (r *Row) RequestPath() string {
	return "/v1/default/banks/" + escapePathSegment(r.Bank) + "/memories/recall"
}

func escapePathSegment(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// BodyFields is what the comparator reads from a request body.
type BodyFields struct {
	QueryTimestamp *string // nil: absent or null
	TemporalWindow bool    // present and not null
	Trace          bool
	raw            map[string]any
}

// ParseBody decodes the row body; a body that is not a JSON object gives zero fields.
func (r *Row) ParseBody() BodyFields {
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(r.Body))
	dec.UseNumber()
	if dec.Decode(&m) != nil {
		return BodyFields{}
	}
	f := BodyFields{raw: m}
	if s, ok := m["query_timestamp"].(string); ok {
		f.QueryTimestamp = &s
	}
	f.TemporalWindow = m["temporal_window"] != nil
	f.Trace = m["trace"] == true
	return f
}

// HasPath reports whether a dotted key path of the body is present with a non-null value.
func (f BodyFields) HasPath(path string) bool {
	var cur any = f.raw
	for _, k := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		if cur, ok = m[k]; !ok {
			return false
		}
	}
	return cur != nil
}

// Filter selects rows: a list of alternatives, any of which must match. An alternative is
// key=value on a row field (id, base, profile, bank, scenario, lang, expect_status, cat,
// analyzer_path, trace), a dotted body path (min_scores.reranker: present and not null), or a bare
// word matched as a substring of the row's cats.
type Filter struct{ alts []filterTerm }

type filterTerm struct{ key, val, bare string }

var filterKeys = map[string]bool{"id": true, "base": true, "profile": true, "bank": true, "scenario": true,
	"lang": true, "expect_status": true, "cat": true, "analyzer_path": true, "trace": true}

// ParseFilter parses "a|b|key=value".
func ParseFilter(s string) (Filter, error) {
	var f Filter
	for _, alt := range strings.Split(s, "|") {
		alt = strings.TrimSpace(alt)
		if alt == "" {
			return f, fmt.Errorf("filter %q: empty alternative", s)
		}
		if k, v, ok := strings.Cut(alt, "="); ok {
			if !filterKeys[k] {
				return f, fmt.Errorf("filter %q: unknown key %q", s, k)
			}
			f.alts = append(f.alts, filterTerm{key: k, val: v})
			continue
		}
		f.alts = append(f.alts, filterTerm{bare: alt})
	}
	return f, nil
}

// UsesAnalyzerPath reports whether the filter reads Row.AnalyzerPath.
func (f Filter) UsesAnalyzerPath() bool {
	for _, t := range f.alts {
		if t.key == "analyzer_path" {
			return true
		}
	}
	return false
}

// Match reports whether any alternative matches r.
func (f Filter) Match(r *Row) bool {
	var body *BodyFields
	for _, t := range f.alts {
		switch {
		case t.bare != "" && strings.Contains(t.bare, "."):
			if body == nil {
				b := r.ParseBody()
				body = &b
			}
			if body.HasPath(t.bare) {
				return true
			}
		case t.bare != "":
			for _, c := range r.Cats {
				if strings.Contains(c, t.bare) {
					return true
				}
			}
		case t.key == "cat":
			for _, c := range r.Cats {
				if c == t.val {
					return true
				}
			}
		case t.key == "trace":
			if body == nil {
				b := r.ParseBody()
				body = &b
			}
			if strconv.FormatBool(body.Trace) == t.val {
				return true
			}
		default:
			if r.field(t.key) == t.val {
				return true
			}
		}
	}
	return false
}

func (r *Row) field(k string) string {
	switch k {
	case "id":
		return r.ID
	case "base":
		return r.Base
	case "profile":
		return r.Profile
	case "bank":
		return r.Bank
	case "scenario":
		return r.Scenario
	case "lang":
		return r.Lang
	case "expect_status":
		return strconv.Itoa(r.ExpectStatus)
	case "analyzer_path":
		return r.AnalyzerPath
	}
	return ""
}

// Select keeps the rows every include filter matches and no exclude filter matches.
func Select(rows []*Row, include, exclude []Filter) []*Row {
	var out []*Row
next:
	for _, r := range rows {
		for _, f := range include {
			if !f.Match(r) {
				continue next
			}
		}
		for _, f := range exclude {
			if f.Match(r) {
				continue next
			}
		}
		out = append(out, r)
	}
	return out
}
