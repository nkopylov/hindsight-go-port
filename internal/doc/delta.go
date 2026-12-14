package doc

import (
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Operation kinds, in the order the schema lists them.
const (
	OpAppendBlock          = "append_block"
	OpInsertBlock          = "insert_block"
	OpReplaceBlock         = "replace_block"
	OpRemoveBlock          = "remove_block"
	OpAddSection           = "add_section"
	OpRemoveSection        = "remove_section"
	OpReplaceSectionBlocks = "replace_section_blocks"
	OpRenameSection        = "rename_section"
)

// OpKinds lists every operation kind in schema order.
var OpKinds = []string{OpAppendBlock, OpInsertBlock, OpReplaceBlock, OpRemoveBlock, OpAddSection, OpRemoveSection,
	OpReplaceSectionBlocks, OpRenameSection}

var opFields = map[string][]string{
	OpAppendBlock:          {"section_id", "text"},
	OpInsertBlock:          {"section_id", "after_block_id", "text"},
	OpReplaceBlock:         {"section_id", "block_id", "text"},
	OpRemoveBlock:          {"section_id", "block_id"},
	OpAddSection:           {"heading", "level", "blocks", "after_section_id", "new_id"},
	OpRemoveSection:        {"section_id"},
	OpReplaceSectionBlocks: {"section_id", "blocks"},
	OpRenameSection:        {"section_id", "new_heading"},
}

// Op is one delta operation. Kind selects which fields are meaningful (opFields).
type Op struct {
	Kind           string
	SectionID      string
	BlockID        string
	AfterBlockID   *string
	Text           string
	Heading        string
	Level          int
	Blocks         []string
	AfterSectionID *string
	NewID          *string
	NewHeading     string
}

// OperationList is a validated operation list.
type OperationList struct{ Operations []Op }

// RejectedOperation is one operation the schema refused: its index, the raw item and the
// "loc: msg" lines joined with "; ".
type RejectedOperation struct {
	Index int
	Op    any
	Error string
}

// OperationsInvalidError refuses a whole reply because at least one operation failed validation.
type OperationsInvalidError struct {
	Msg      string
	Rejected []RejectedOperation
}

func (e *OperationsInvalidError) Error() string   { return e.Msg }
func (e *OperationsInvalidError) PyClass() string { return "DeltaOperationsInvalidError" }

func optStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func (o Op) field(name string) any {
	switch name {
	case "section_id":
		return o.SectionID
	case "block_id":
		return o.BlockID
	case "after_block_id":
		return optStr(o.AfterBlockID)
	case "text":
		return o.Text
	case "heading":
		return o.Heading
	case "level":
		return int64(o.Level)
	case "blocks":
		out := make([]any, len(o.Blocks))
		for i, b := range o.Blocks {
			out[i] = b
		}
		return out
	case "after_section_id":
		return optStr(o.AfterSectionID)
	case "new_id":
		return optStr(o.NewID)
	case "new_heading":
		return o.NewHeading
	}
	panic("doc: unknown op field " + name)
}

// ModelDump returns every field of the operation in schema order, "op" first.
func (o Op) ModelDump() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("op", o.Kind)
	for _, f := range opFields[o.Kind] {
		m.Set(f, o.field(f))
	}
	return m
}

func (o Op) summary() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("op", o.Kind)
	for _, f := range opFields[o.Kind] {
		if f != "text" && f != "blocks" {
			m.Set(f, o.field(f))
		}
	}
	return m
}

// ModelDumpJSON encodes the list as compact UTF-8 JSON with keys in schema order.
func (l *OperationList) ModelDumpJSON() string {
	var b strings.Builder
	b.WriteString(`{"operations":[`)
	for i, op := range l.Operations {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"op":`)
		writeJSONString(&b, op.Kind)
		for _, f := range opFields[op.Kind] {
			b.WriteString(`,"` + f + `":`)
			switch v := op.field(f).(type) {
			case nil:
				b.WriteString("null")
			case string:
				writeJSONString(&b, v)
			case int64:
				b.WriteString(strconv.FormatInt(v, 10))
			case []any:
				b.WriteByte('[')
				for j, s := range v {
					if j > 0 {
						b.WriteByte(',')
					}
					writeJSONString(&b, s.(string))
				}
				b.WriteByte(']')
			}
		}
		b.WriteByte('}')
	}
	b.WriteString("]}")
	return b.String()
}

const (
	msgDictType    = "Input should be a valid dictionary or object to extract fields from"
	msgTagNotFound = "Unable to extract tag using discriminator 'op'"
	msgMissing     = "Field required"
	msgStringType  = "Input should be a valid string"
	msgListType    = "Input should be a valid list"
	msgExtra       = "Extra inputs are not permitted"
	msgIntType     = "Input should be a valid integer"
	msgIntParsing  = "Input should be a valid integer, unable to parse string as an integer"
	msgIntFloat    = "Input should be a valid integer, got a number with a fractional part"
	msgIntSize     = "Unable to parse input string as an integer, exceeded maximum size"
	msgFinite      = "Input should be a finite number"
	msgLevelMin    = "Input should be greater than or equal to 1"
	msgLevelMax    = "Input should be less than or equal to 6"
	msgTagPrefix   = "Input tag '"
)

var msgTagSuffix = "' found using 'op' does not match any of the expected tags: '" + strings.Join(OpKinds, "', '") + "'"

// fieldMessages is every message a field validation can produce.
var fieldMessages = []string{msgDictType, msgTagNotFound, msgMissing, msgStringType, msgListType, msgExtra, msgIntType,
	msgIntParsing, msgIntFloat, msgIntSize, msgFinite, msgLevelMin, msgLevelMax}

// ParseOperation validates one raw operation; on failure it returns the "loc: msg" lines.
func ParseOperation(item any) (Op, []string) {
	m, ok := item.(*pyjson.OrderedMap)
	if !ok {
		return Op{}, []string{"(operation): " + msgDictType}
	}
	tag, ok := m.Get("op")
	if !ok {
		return Op{}, []string{"(operation): " + msgTagNotFound}
	}
	kind, _ := tag.(string)
	fields, ok := opFields[kind]
	if !ok {
		return Op{}, []string{"(operation): " + msgTagPrefix + pyStr(tag) + msgTagSuffix}
	}
	op := Op{Kind: kind, Level: 2, Blocks: []string{}}
	var errs []string
	fail := func(loc, msg string) { errs = append(errs, kind+"."+loc+": "+msg) }
	reqStr := func(name string, dst *string) {
		v, ok := m.Get(name)
		if !ok {
			fail(name, msgMissing)
			return
		}
		s, ok := v.(string)
		if !ok {
			fail(name, msgStringType)
			return
		}
		*dst = s
	}
	optionalStr := func(name string, dst **string) {
		v, ok := m.Get(name)
		if !ok || v == nil {
			return
		}
		s, ok := v.(string)
		if !ok {
			fail(name, msgStringType)
			return
		}
		*dst = &s
	}
	for _, f := range fields {
		switch f {
		case "section_id":
			reqStr(f, &op.SectionID)
		case "block_id":
			reqStr(f, &op.BlockID)
		case "text":
			reqStr(f, &op.Text)
		case "heading":
			reqStr(f, &op.Heading)
		case "new_heading":
			reqStr(f, &op.NewHeading)
		case "after_block_id":
			optionalStr(f, &op.AfterBlockID)
		case "after_section_id":
			optionalStr(f, &op.AfterSectionID)
		case "new_id":
			optionalStr(f, &op.NewID)
		case "level":
			if v, ok := m.Get(f); ok {
				n, msg := levelValue(v)
				if msg != "" {
					fail(f, msg)
				} else {
					op.Level = n
				}
			}
		case "blocks":
			v, ok := m.Get(f)
			if !ok {
				continue
			}
			list, ok := v.([]any)
			if !ok {
				fail(f, msgListType)
				continue
			}
			for i, item := range list {
				if bm, isMap := item.(*pyjson.OrderedMap); isMap {
					if t, has := bm.Get("text"); has {
						if s, isStr := t.(string); isStr {
							item = s
						}
					}
				}
				s, isStr := item.(string)
				if !isStr {
					fail(f+"."+strconv.Itoa(i), msgStringType)
					continue
				}
				op.Blocks = append(op.Blocks, s)
			}
		}
	}
	for k := range m.All() {
		if k == "op" || contains(fields, k) {
			continue
		}
		fail(k, msgExtra)
	}
	if errs != nil {
		return Op{}, errs
	}
	return op, nil
}

func contains(xs []string, x string) bool {
	for _, s := range xs {
		if s == x {
			return true
		}
	}
	return false
}

var (
	twoP63 = math.Ldexp(1, 63)
)

// levelValue coerces a section level the way the operation schema does (lax int, 1..6); a
// non-empty message is the validation failure.
func levelValue(v any) (int, string) {
	var n *big.Int
	switch x := v.(type) {
	case bool:
		n, _ = pyval.BigInt(x)
	case int, int64, *big.Int:
		n, _ = pyval.BigInt(x)
	case float64:
		switch {
		case math.IsInf(x, 0) || math.IsNaN(x):
			return 0, msgFinite
		case x != math.Trunc(x):
			return 0, msgIntFloat
		case !(-twoP63 < x && x < twoP63):
			return 0, msgIntSize
		}
		n = big.NewInt(int64(x))
	case string:
		var msg string
		if n, msg = strAsInt(x); msg != "" {
			return 0, msg
		}
	default:
		return 0, msgIntType
	}
	switch {
	case n.Cmp(big.NewInt(1)) < 0:
		return 0, msgLevelMin
	case n.Cmp(big.NewInt(6)) > 0:
		return 0, msgLevelMax
	}
	return int(n.Int64()), ""
}

const maxIntDigits = 4300

// strictInt parses s whole as a JSON integer (-?(0|[1-9][0-9]*)). outOfRange reports a digit
// run longer than maxIntDigits after a non-zero first digit, whatever follows it.
func strictInt(s string) (n *big.Int, ok, outOfRange bool) {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i >= len(s) || s[i] < '0' || s[i] > '9' {
		return nil, false, false
	}
	if s[i] == '0' {
		if i+1 != len(s) {
			return nil, false, false
		}
		return new(big.Int), true, false
	}
	j := i
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	if j-i > maxIntDigits {
		return nil, false, true
	}
	if j != len(s) {
		return nil, false, false
	}
	n, _ = new(big.Int).SetString(s, 10)
	return n, true, false
}

// strAsInt converts a string to an integer: a strict JSON integer first, then after trimming
// Unicode whitespace, one leading sign, leading zeros, a ".0+" tail and single underscores.
func strAsInt(s string) (*big.Int, string) {
	n, ok, outOfRange := strictInt(s)
	switch {
	case ok:
		return n, ""
	case outOfRange:
		return nil, msgIntSize
	}
	cleaned, ok := cleanIntStr(s)
	if !ok {
		return nil, msgIntParsing
	}
	if n, ok, _ = strictInt(cleaned); !ok {
		return nil, msgIntParsing
	}
	return n, ""
}

func cleanIntStr(s string) (string, bool) {
	before := len(s)
	s = strings.TrimFunc(s, unicode.IsSpace)
	if rest, ok := strings.CutPrefix(s, "+"); ok {
		if strings.HasPrefix(rest, "-") {
			return "", false
		}
		s = rest
	}
	neg := false
	if rest, ok := strings.CutPrefix(s, "-"); ok {
		if strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "+") {
			return "", false
		}
		neg, s = true, rest
	}
	s, ok := stripLeadingZeros(s)
	if !ok {
		return "", false
	}
	if i := strings.IndexByte(s, '.'); i >= 0 {
		if frac := s[i+1:]; frac != "" && strings.Trim(frac, "0") == "" {
			s = s[:i]
		}
	}
	sign := ""
	if neg {
		sign = "-"
	}
	if !strings.HasPrefix(s, "_") && !strings.HasSuffix(s, "_") && strings.Contains(s, "_") && !strings.Contains(s, "__") {
		return sign + strings.ReplaceAll(s, "_", ""), true
	}
	if before == len(s) {
		return "", false
	}
	return sign + s, true
}

func stripLeadingZeros(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	switch c := s[0]; {
	case c == '0':
	case c >= '1' && c <= '9' || c == '-':
		return s, true
	default:
		return "", false
	}
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '0' || c == '_':
		case c >= '1' && c <= '9' || c == '-':
			return s[i:], true
		case c == '.':
			return s[i-1:], true
		default:
			return "", false
		}
	}
	return s[len(s)-1:], true
}

// validateOperations validates every item and refuses the batch if any one fails.
func validateOperations(raw any) ([]Op, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, &pyval.Exception{Class: "TypeError", Msg: "operations must be a list, got <class '" + pyval.TypeName(raw) + "'>"}
	}
	ops := []Op{}
	var rejected []RejectedOperation
	for i, item := range list {
		op, errs := ParseOperation(item)
		if errs != nil {
			rejected = append(rejected, RejectedOperation{Index: i, Op: item, Error: strings.Join(errs, "; ")})
			continue
		}
		ops = append(ops, op)
	}
	if rejected != nil {
		return nil, &OperationsInvalidError{
			Msg:      strconv.Itoa(len(rejected)) + " of " + strconv.Itoa(len(list)) + " delta operation(s) failed validation",
			Rejected: rejected,
		}
	}
	return ops, nil
}
