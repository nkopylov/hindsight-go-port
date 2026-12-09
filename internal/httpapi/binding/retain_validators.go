package binding

import (
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func init() {
	functions["hindsight_api.api.http.MemoryItem.validate_timestamp"] = retainTimestamp
	functions["hindsight_api.api.http.MemoryItem.coerce_tags"] = coerceTags
	functions["hindsight_api.api.http.RetainRequest.validate_operation_id"] = retainOperationID
	functions["hindsight_api.engine.retain.attachment_content._require_content"] = requireContent
	functions["hindsight_api.engine.retain.attachment_content.Base64AttachmentSource.validate_media_type"] = mediaType
	functions["hindsight_api.engine.retain.entity_labels.migrate_entity_labels_input"] = migrateEntityLabels
}

func retainTimestamp(_ *Function, in any) (any, []ErrorDetail) {
	switch x := in.(type) {
	case nil:
		return nil, nil
	case string:
		d, unset, err := pyiso.ValidateRetainTimestamp(x)
		if err != nil {
			return nil, valueError(in, err.Error())
		}
		if unset {
			return "unset", nil
		}
		if d == nil {
			return nil, nil
		}
		return FromPy(*d), nil
	}
	return nil, valueError(in, "timestamp must be a string or datetime, got "+pyTypeName(in))
}

// FromPy is a validated datetime holding the exact value d.
func FromPy(d pyiso.DateTime) DateTime {
	t := d.Time()
	if !d.Aware {
		t = time.Date(d.Year, time.Month(d.Month), d.Day, d.Hour, d.Minute, d.Second, d.Microsecond*1000, time.UTC)
	}
	return DateTime{T: t, Aware: d.Aware, Py: &d}
}

func coerceTags(_ *Function, in any) (any, []ErrorDetail) {
	s, ok := in.(string)
	if !ok {
		return in, nil
	}
	if v, err := pyjson.LoadsString(s); err == nil {
		if l, isList := v.([]any); isList {
			return l, nil
		}
	}
	return []any{s}, nil
}

func retainOperationID(_ *Function, in any) (any, []ErrorDetail) {
	s, ok := in.(string)
	if !ok {
		return in, nil
	}
	id, ok := parsePyUUID(s)
	if !ok {
		return nil, valueError(in, "operation_id must be a valid UUID")
	}
	return id, nil
}

// parsePyUUID normalizes s to the hyphenated lowercase form: "urn:" and "uuid:" removed anywhere,
// braces stripped from both ends, hyphens removed, then 32 code points that pyIntBase16 accepts.
func parsePyUUID(s string) (string, bool) {
	h := strings.ReplaceAll(strings.ReplaceAll(s, "urn:", ""), "uuid:", "")
	h = strings.ReplaceAll(strings.Trim(h, "{}"), "-", "")
	if utf8.RuneCountInString(h) != 32 {
		return "", false
	}
	n, ok := pyIntBase16(h)
	if !ok {
		return "", false
	}
	x := fmt.Sprintf("%032x", n)
	return x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:], true
}

// pyIntBase16 parses a base-16 integer allowing surrounding whitespace, a sign, an optional 0x
// prefix, single underscores between digits, and any Unicode decimal digit.
func pyIntBase16(s string) (*big.Int, bool) {
	s = strings.TrimFunc(s, pyre.IsSpace)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		s = s[2:]
		if strings.HasPrefix(s, "_") {
			s = s[1:]
		}
	}
	if s == "" {
		return nil, false
	}
	n := new(big.Int)
	prevUnderscore := false
	for i, r := range s {
		if r == '_' {
			if i == 0 || prevUnderscore {
				return nil, false
			}
			prevUnderscore = true
			continue
		}
		prevUnderscore = false
		d, ok := hexDigit(r)
		if !ok {
			return nil, false
		}
		n.Lsh(n, 4)
		n.Or(n, big.NewInt(int64(d)))
	}
	if prevUnderscore {
		return nil, false
	}
	if neg {
		n.Neg(n)
	}
	if n.Sign() < 0 || n.BitLen() > 128 {
		return nil, false
	}
	return n, true
}

func hexDigit(r rune) (int, bool) {
	switch {
	case r >= '0' && r <= '9':
		return int(r - '0'), true
	case r >= 'a' && r <= 'f':
		return int(r-'a') + 10, true
	case r >= 'A' && r <= 'F':
		return int(r-'A') + 10, true
	case r > unicode.MaxASCII && unicode.Is(unicode.Nd, r):
		start := r
		for unicode.Is(unicode.Nd, start-1) {
			start--
		}
		return int(r-start) % 10, true
	}
	return 0, false
}

func requireContent(_ *Function, in any) (any, []ErrorDetail) {
	switch x := in.(type) {
	case string:
		if pyfmt.Strip(x) == "" {
			return nil, valueError(in, "content cannot be empty")
		}
		return in, nil
	case []any:
		for _, b := range x {
			if m, ok := b.(*Model); ok && (m.Class == "ImageContentBlock" || m.Class == "FileContentBlock") {
				return in, nil
			}
		}
		for _, b := range x {
			if m, ok := b.(*Model); ok && m.Class == "TextContentBlock" {
				if t, _ := m.Fields.Get("text"); pyfmt.Strip(t.(string)) != "" {
					return in, nil
				}
			}
		}
		return nil, valueError(in, "content cannot be empty")
	}
	return in, nil
}

func mediaType(_ *Function, in any) (any, []ErrorDetail) {
	s, _ := in.(string)
	if !mediaTypeOK(s) {
		return nil, valueError(in, "media_type must look like 'type/subtype', got "+pyRepr(s))
	}
	return in, nil
}

// mediaTypeOK is "type/subtype", each part of word characters, ".", "+" or "-"; one final newline
// is allowed.
func mediaTypeOK(s string) bool {
	s = strings.TrimSuffix(s, "\n")
	typ, sub, ok := strings.Cut(s, "/")
	return ok && mediaPart(typ) && mediaPart(sub)
}

func mediaPart(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !pyre.IsWord(r) && r != '.' && r != '+' && r != '-' {
			return false
		}
	}
	return true
}

// taggedUnion validates a dict against the member its discriminator key selects.
func (v *validator) taggedUnion(s *Schema, in any) (any, []ErrorDetail) {
	key, _ := s.Discriminator.(string)
	disc := pyRepr(key)
	m, ok := in.(*pyjson.OrderedMap)
	if !ok {
		return nil, []ErrorDetail{newErr("model_attributes_type", in, nil)}
	}
	tag, found := m.Get(key)
	if !found {
		return nil, []ErrorDetail{newErr("union_tag_not_found", in, ctx("discriminator", disc))}
	}
	tags := make([]string, len(s.Choices))
	for i, c := range s.Choices {
		tags[i] = pyRepr(c.Tag)
		if ts, isStr := tag.(string); isStr && c.Tag == ts {
			out, errs := v.validate(c.Schema, in)
			if len(errs) > 0 {
				return nil, withLoc(errs, ts)
			}
			return out, nil
		}
	}
	return nil, []ErrorDetail{newErr("union_tag_invalid", in,
		ctx("discriminator", disc, "tag", pyStr(tag), "expected_tags", strings.Join(tags, ", ")))}
}

// pyStr is a JSON value as text: a string as is, anything else as pyRepr.
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyRepr(v)
}

func migrateEntityLabels(_ *Function, in any) (any, []ErrorDetail) {
	if m, ok := in.(*pyjson.OrderedMap); ok {
		if v, ok := m.Get("attributes"); ok {
			in = v
		}
	}
	list, ok := in.([]any)
	if !ok {
		return in, nil
	}
	out := make([]any, len(list))
	for i, item := range list {
		out[i] = migrateLabelGroup(item)
	}
	return out, nil
}

func migrateLabelGroup(item any) any {
	m, ok := item.(*pyjson.OrderedMap)
	if !ok {
		return item
	}
	if _, ok := m.Get("type"); ok {
		return item
	}
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		if k != "free_values" && k != "multi_value" {
			out.Set(k, v)
		}
	}
	fv, _ := m.Get("free_values")
	mv, _ := m.Get("multi_value")
	switch {
	case pyval.Truthy(fv):
		out.Set("type", "text")
	case pyval.Truthy(mv):
		out.Set("type", "multi-values")
	default:
		out.Set("type", "value")
	}
	return out
}
