package binding

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func init() {
	const bt = "hindsight_api.engine.bank_templates."
	functions[bt+"BankTemplateMentalModel.validate_id"] = templateMentalModelID
	functions[bt+"BankTemplateConfig._sync_deprecated_page_trigger"] = syncDeprecatedPageTrigger
	functions[bt+"BankTemplateManifest.validate_version"] = templateVersion
	functions[bt+"BankTemplateManifest.validate_unique_mental_model_ids"] = uniqueField("id", "Duplicate mental model ids")
	functions[bt+"BankTemplateManifest.validate_unique_directive_names"] = uniqueField("name", "Duplicate directive names")
}

// Validate is model_validate (python mode, lax) of in against the core schema s, whose
// definition refs name definitions of the binding spec. A refusal is a *ValidationError.
func Validate(s *Schema, in any) (any, error) {
	loadOnce.Do(load)
	if loadErr != nil {
		return nil, loadErr
	}
	out, errs := (&validator{}).validate(s, in)
	if len(errs) > 0 {
		return nil, &ValidationError{Errors: errs}
	}
	return out, nil
}

// Definition is the binding spec's definition named ref, or nil.
func Definition(ref string) *Schema {
	loadOnce.Do(load)
	if loadErr != nil {
		return nil
	}
	return definition(ref)
}

// Messages is each error as "<loc joined by '.'>: <msg>".
func (e *ValidationError) Messages() []string {
	out := make([]string, len(e.Errors))
	for i, d := range e.Errors {
		parts := make([]string, len(d.Loc))
		for j, l := range d.Loc {
			parts[j] = fmt.Sprint(l)
		}
		out[i] = strings.Join(parts, ".") + ": " + d.Msg
	}
	return out
}

func templateMentalModelID(_ *Function, in any) (any, []ErrorDetail) {
	s, _ := in.(string)
	if p := banks.IDProblem(s, "Mental model id"); p != "" {
		return nil, valueError(in, p)
	}
	return in, nil
}

func syncDeprecatedPageTrigger(_ *Function, in any) (any, []ErrorDetail) {
	m, ok := in.(*Model)
	if !ok {
		return in, nil
	}
	v, _ := m.Fields.Get("page_default_trigger")
	if !pyval.Truthy(v) {
		v, _ = m.Fields.Get("knowledge_page_default_trigger")
	}
	m.Fields.Set("page_default_trigger", v)
	m.Fields.Set("knowledge_page_default_trigger", v)
	if !slices.Contains(m.Set, "page_default_trigger") {
		m.Set = append(m.Set, "page_default_trigger")
	}
	return m, nil
}

// pyIntDigits is int(s) for a base-10 string reduced to sign and ASCII digits, or ok false where
// int() raises.
func pyIntDigits(s string) (neg bool, digits string, ok bool) {
	var b strings.Builder
	for _, r := range pyfmt.Strip(s) {
		switch {
		case r < 0x80:
			b.WriteRune(r)
		default:
			d, isDigit := decimalDigit(r)
			if !isDigit {
				return false, "", false
			}
			b.WriteByte(byte('0' + d))
		}
	}
	a := b.String()
	if a != "" && (a[0] == '+' || a[0] == '-') {
		neg, a = a[0] == '-', a[1:]
	}
	if a == "" || a[0] == '_' || a[len(a)-1] == '_' {
		return false, "", false
	}
	var clean strings.Builder
	for i := 0; i < len(a); i++ {
		c := a[i]
		switch {
		case c >= '0' && c <= '9':
			clean.WriteByte(c)
		case c == '_' && a[i-1] != '_' && a[i+1] >= '0' && a[i+1] <= '9':
		default:
			return false, "", false
		}
	}
	d := strings.TrimLeft(clean.String(), "0")
	if len(clean.String()) > 4300 {
		return false, "", false
	}
	return neg && d != "", d, true
}

func decimalDigit(r rune) (int, bool) {
	if !unicode.IsDigit(r) {
		return 0, false
	}
	start := r
	for start > 0 && unicode.IsDigit(start-1) {
		start--
	}
	return int(r-start) % 10, true
}

func templateVersion(_ *Function, in any) (any, []ErrorDetail) {
	v, _ := in.(string)
	neg, d, ok := pyIntDigits(v)
	if !ok {
		return nil, valueError(in, fmt.Sprintf("version must be a numeric string, got '%s'", v))
	}
	if neg || d == "" {
		return nil, valueError(in, "version must be >= 1")
	}
	if d != "1" {
		return nil, valueError(in, fmt.Sprintf("version '%s' is not supported by this server (max supported: 1). Please upgrade Hindsight.", v))
	}
	return in, nil
}

func uniqueField(field, what string) validatorFunc {
	return func(_ *Function, in any) (any, []ErrorDetail) {
		items, ok := in.([]any)
		if !ok {
			return in, nil
		}
		count := map[string]int{}
		for _, it := range items {
			m, ok := it.(*Model)
			if !ok {
				continue
			}
			k, _ := m.Fields.Get(field)
			s, _ := k.(string)
			count[s]++
		}
		var dups []string
		for k, n := range count {
			if n > 1 {
				dups = append(dups, k)
			}
		}
		if len(dups) == 0 {
			return in, nil
		}
		sort.Strings(dups)
		return nil, valueError(in, what+": "+pyval.ReprStrings(dups))
	}
}
