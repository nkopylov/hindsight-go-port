package doc

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// ValidationError is a model validation failure of a stored structure. Its text is for logs only.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return "validation error: " + e.Msg }

func invalid(format string, a ...any) error { return &ValidationError{fmt.Sprintf(format, a...)} }

// laxInt accepts an int, a bool, an integral finite float, or a string of
// ASCII digits with optional sign, surrounding Unicode whitespace and a ".000" tail.
func laxInt(v any) (int64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) || x != math.Trunc(x) || math.Abs(x) > 1<<62 {
			return 0, false
		}
		return int64(x), true
	case string:
		s := strings.TrimFunc(x, unicode.IsSpace)
		if i := strings.IndexByte(s, '.'); i >= 0 {
			if i == len(s)-1 || strings.Trim(s[i+1:], "0") != "" {
				return 0, false
			}
			s = s[:i]
		}
		neg := strings.HasPrefix(s, "-")
		body := s
		if neg || strings.HasPrefix(s, "+") {
			body = s[1:]
		}
		if body == "" || strings.Trim(body, "0123456789") != "" {
			return 0, false
		}
		n, err := strconv.ParseInt("0"+strings.TrimLeft(body, "0"), 10, 64)
		if neg {
			n = -n
		}
		return n, err == nil
	}
	return 0, false
}

func object(v any, where string, allowed ...string) (*pyjson.OrderedMap, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, invalid("%s: input should be an object", where)
	}
	for k := range m.All() {
		found := false
		for _, a := range allowed {
			found = found || k == a
		}
		if !found {
			return nil, invalid("%s.%s: extra inputs are not permitted", where, k)
		}
	}
	return m, nil
}

func str(m *pyjson.OrderedMap, key, where string, required bool) (string, error) {
	v, ok := m.Get(key)
	if !ok {
		if required {
			return "", invalid("%s.%s: field required", where, key)
		}
		return "", nil
	}
	s, isStr := v.(string)
	if !isStr {
		return "", invalid("%s.%s: input should be a valid string", where, key)
	}
	return s, nil
}

// ValidateDocument builds a Document from a decoded JSON value: unknown keys are refused,
// integer fields are coerced by laxInt, strings must be strings and level must be 1..6.
func ValidateDocument(v any) (Document, error) {
	m, err := object(v, "document", "version", "sections")
	if err != nil {
		return Document{}, err
	}
	d := Document{Version: SchemaVersion, Sections: []Section{}}
	if x, ok := m.Get("version"); ok {
		n, ok := laxInt(x)
		if !ok {
			return Document{}, invalid("version: input should be a valid integer")
		}
		d.Version = int(n)
	}
	raw, ok := m.Get("sections")
	if !ok {
		return d, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return Document{}, invalid("sections: input should be a valid list")
	}
	for i, item := range list {
		s, err := validateSection(item, fmt.Sprintf("sections.%d", i))
		if err != nil {
			return Document{}, err
		}
		d.Sections = append(d.Sections, s)
	}
	return d, nil
}

func validateSection(v any, where string) (Section, error) {
	m, err := object(v, where, "id", "heading", "level", "blocks")
	if err != nil {
		return Section{}, err
	}
	s := Section{Level: 2, Blocks: []Block{}}
	if s.ID, err = str(m, "id", where, true); err != nil {
		return Section{}, err
	}
	if s.Heading, err = str(m, "heading", where, false); err != nil {
		return Section{}, err
	}
	if x, ok := m.Get("level"); ok {
		n, ok := laxInt(x)
		if !ok || n < 1 || n > 6 {
			return Section{}, invalid("%s.level: input should be an integer from 1 to 6", where)
		}
		s.Level = int(n)
	}
	raw, ok := m.Get("blocks")
	if !ok {
		return s, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return Section{}, invalid("%s.blocks: input should be a valid list", where)
	}
	for j, item := range list {
		bw := fmt.Sprintf("%s.blocks.%d", where, j)
		bm, err := object(item, bw, "id", "text")
		if err != nil {
			return Section{}, err
		}
		var b Block
		if b.ID, err = str(bm, "id", bw, true); err != nil {
			return Section{}, err
		}
		if b.Text, err = str(bm, "text", bw, true); err != nil {
			return Section{}, err
		}
		s.Blocks = append(s.Blocks, b)
	}
	return s, nil
}

// FromStored loads the delta baseline: the stored structure when it is a non-empty schema-v2
// object that validates, else the split of markdown.
func FromStored(stored any, markdown string) Document {
	if m, ok := stored.(*pyjson.OrderedMap); ok && m.Len() > 0 && isSchemaVersion(get(m, "version")) {
		if d, err := ValidateDocument(m); err == nil {
			return d
		}
	}
	return SplitMarkdown(markdown)
}

func isSchemaVersion(v any) bool {
	switch x := v.(type) {
	case int:
		return x == SchemaVersion
	case int64:
		return x == SchemaVersion
	case float64:
		return x == SchemaVersion
	}
	return false
}

// ModelDump returns the document as an ordered map with keys in field order.
func (d Document) ModelDump() *pyjson.OrderedMap {
	sections := make([]any, len(d.Sections))
	for i, s := range d.Sections {
		blocks := make([]any, len(s.Blocks))
		for j, b := range s.Blocks {
			bm := pyjson.NewOrderedMap()
			bm.Set("id", b.ID)
			bm.Set("text", b.Text)
			blocks[j] = bm
		}
		sm := pyjson.NewOrderedMap()
		sm.Set("id", s.ID)
		sm.Set("heading", s.Heading)
		sm.Set("level", int64(s.Level))
		sm.Set("blocks", blocks)
		sections[i] = sm
	}
	m := pyjson.NewOrderedMap()
	m.Set("version", int64(d.Version))
	m.Set("sections", sections)
	return m
}

// ModelDump returns the canonical pair as an ordered map with keys in field order.
func (c Canonical) ModelDump() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("markdown", c.Markdown)
	m.Set("structure", c.Structure.ModelDump())
	return m
}

// ModelDumpJSON encodes the document as compact UTF-8 JSON with keys in field order.
func (d Document) ModelDumpJSON() string {
	var b strings.Builder
	d.writeJSON(&b)
	return b.String()
}

// ModelDumpJSON encodes the canonical pair as compact UTF-8 JSON with keys in field order.
func (c Canonical) ModelDumpJSON() string {
	var b strings.Builder
	b.WriteString(`{"markdown":`)
	writeJSONString(&b, c.Markdown)
	b.WriteString(`,"structure":`)
	c.Structure.writeJSON(&b)
	b.WriteByte('}')
	return b.String()
}

func (d Document) writeJSON(b *strings.Builder) {
	b.WriteString(`{"version":`)
	b.WriteString(strconv.Itoa(d.Version))
	b.WriteString(`,"sections":[`)
	for i, s := range d.Sections {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":`)
		writeJSONString(b, s.ID)
		b.WriteString(`,"heading":`)
		writeJSONString(b, s.Heading)
		b.WriteString(`,"level":`)
		b.WriteString(strconv.Itoa(s.Level))
		b.WriteString(`,"blocks":[`)
		for j, blk := range s.Blocks {
			if j > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"id":`)
			writeJSONString(b, blk.ID)
			b.WriteString(`,"text":`)
			writeJSONString(b, blk.Text)
			b.WriteByte('}')
		}
		b.WriteString("]}")
	}
	b.WriteString("]}")
}

const hexDigits = "0123456789abcdef"

func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if c < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hexDigits[c>>4])
				b.WriteByte(hexDigits[c&0xf])
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
}
