package doc

import (
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// SectionsInvalidError reports that the done tool's document had the wrong
// shape. Errors has one line per offending field and goes back to the model.
type SectionsInvalidError struct{ Errors []string }

func (e *SectionsInvalidError) Error() string { return strings.Join(e.Errors, "; ") }

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

// DocumentFromSections builds a document from the sections the done tool emitted: headings and
// levels are normalised, multi-fragment blocks are split, a bare section object or a bare string
// of blocks is accepted, and any non-object section or non-string block is refused with a
// *SectionsInvalidError. A level of float infinity fails with OverflowError.
func DocumentFromSections(payload *pyjson.OrderedMap) (Document, error) {
	if _, has := payload.Get("sections"); !has {
		if _, isList := get(payload, "blocks").([]any); isList {
			wrapped := pyjson.NewOrderedMap()
			wrapped.Set("sections", []any{payload})
			payload = wrapped
		}
	}
	rawSections := get(payload, "sections")
	if !pyval.Truthy(rawSections) {
		rawSections = []any{}
	}
	list, ok := rawSections.([]any)
	if !ok {
		return Document{}, &SectionsInvalidError{[]string{
			"sections: expected an array of section objects, got " + pyval.TypeName(rawSections)}}
	}

	type rawSection struct {
		m      *pyjson.OrderedMap
		blocks []any
	}
	var errs []string
	var validated []rawSection
	for i, item := range list {
		m, ok := item.(*pyjson.OrderedMap)
		if !ok {
			errs = append(errs, "sections["+itoa(i)+"]: expected an object with heading/level/blocks, got "+pyval.TypeName(item))
			continue
		}
		rawBlocks := get(m, "blocks")
		if !pyval.Truthy(rawBlocks) {
			rawBlocks = []any{}
		}
		if s, isStr := rawBlocks.(string); isStr {
			rawBlocks = []any{s}
		}
		blocks, ok := rawBlocks.([]any)
		if !ok {
			errs = append(errs, "sections["+itoa(i)+"].blocks: expected an array of strings, got "+pyval.TypeName(rawBlocks))
			continue
		}
		for j, b := range blocks {
			if _, isStr := b.(string); !isStr {
				errs = append(errs, "sections["+itoa(i)+"].blocks["+itoa(j)+"]: expected a markdown string, got "+
					pyval.TypeName(b)+" ("+pyfmt.Slice(pyval.Repr(b), 0, 80)+") — write the markdown itself, not an object wrapping it")
			}
		}
		validated = append(validated, rawSection{m, blocks})
	}
	if len(errs) > 0 {
		return Document{}, &SectionsInvalidError{errs}
	}

	sections := []Section{}
	usedIDs := map[string]bool{}
	blockIDs := map[string]bool{}
	for _, rs := range validated {
		heading := ""
		if h := get(rs.m, "heading"); pyval.Truthy(h) {
			heading = pyStr(h)
		}
		heading = pyfmt.Strip(pyfmt.LStripChars(pyfmt.Strip(heading), "#"))
		level, err := sectionLevel(get(rs.m, "level"))
		if err != nil {
			return Document{}, err
		}
		var lines []string
		for _, b := range rs.blocks {
			text := NormalizeBlockText(b.(string))
			if blank(text) {
				continue
			}
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, strings.Split(text, "\n")...)
		}
		blocks := splitIntoBlocks(lines, blockIDs)
		if heading == "" && len(blocks) == 0 {
			continue
		}
		base := PreambleSectionID
		if heading != "" {
			base = SlugifyHeading(heading)
		}
		id := MakeUniqueID(base, usedIDs)
		usedIDs[id] = true
		sections = append(sections, Section{ID: id, Heading: heading, Level: level, Blocks: blocks})
	}
	return PromoteEmbeddedHeadings(NewDocument(sections), blockIDs), nil
}

func itoa(i int) string { return strconv.Itoa(i) }

// pyStr returns a string value as is and the repr of any other JSON value.
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

// sectionLevel converts v to an integer clamped to 1..6. Floats truncate; a falsy, NaN or
// unparsable value gives 2; an infinite float is an OverflowError.
func sectionLevel(v any) (int, error) {
	if !pyval.Truthy(v) {
		return 2, nil
	}
	var n *big.Int
	switch x := v.(type) {
	case float64:
		switch {
		case math.IsInf(x, 0):
			return 0, &pyval.Exception{Class: "OverflowError", Msg: "cannot convert float infinity to integer"}
		case math.IsNaN(x):
			return 2, nil
		}
		n, _ = new(big.Float).SetFloat64(math.Trunc(x)).Int(nil)
	case string:
		var ok bool
		if n, ok = pyIntFromString(x); !ok {
			return 2, nil
		}
	default:
		var ok bool
		if n, ok = pyval.BigInt(v); !ok {
			return 2, nil
		}
	}
	switch {
	case n.Cmp(big.NewInt(1)) < 0:
		return 1, nil
	case n.Cmp(big.NewInt(6)) > 0:
		return 6, nil
	}
	return int(n.Int64()), nil
}

const maxIntStrDigits = 4300

// pyIntFromString parses a base-10 integer allowing surrounding whitespace, one sign, Unicode
// decimal digits and single underscores between digits.
func pyIntFromString(s string) (*big.Int, bool) {
	rs := []rune(strings.TrimFunc(s, intSpace))
	i := 0
	neg := false
	if i < len(rs) && (rs[i] == '+' || rs[i] == '-') {
		neg = rs[i] == '-'
		i++
	}
	var digits []byte
	prevDigit := false
	for ; i < len(rs); i++ {
		r := rs[i]
		if r == '_' {
			if !prevDigit {
				return nil, false
			}
			prevDigit = false
			continue
		}
		d, ok := decimalValue(r)
		if !ok {
			return nil, false
		}
		digits = append(digits, byte('0'+d))
		prevDigit = true
	}
	if len(digits) == 0 || !prevDigit || len(digits) > maxIntStrDigits {
		return nil, false
	}
	n, _ := new(big.Int).SetString(string(digits), 10)
	if neg {
		n.Neg(n)
	}
	return n, true
}

// intSpace is the whitespace pyIntFromString trims: ASCII " \t\n\v\f\r" and non-ASCII
// Unicode whitespace (so not U+001C..U+001F).
func intSpace(r rune) bool {
	if r < 0x80 {
		return strings.ContainsRune(" \t\n\v\f\r", r)
	}
	return pyfmt.IsSpace(string(r))
}

// decimalValue is the decimal digit value of a Unicode Nd code point; Nd digits come in runs of
// ten starting at zero.
func decimalValue(r rune) (int, bool) {
	if r >= '0' && r <= '9' {
		return int(r - '0'), true
	}
	if r < 0x80 || !unicode.IsDigit(r) {
		return 0, false
	}
	start := r
	for unicode.IsDigit(start - 1) {
		start--
	}
	return int(r-start) % 10, true
}
