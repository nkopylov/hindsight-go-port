package pyerrors

import (
	"fmt"
	"math/big"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	validationDocsURL      = "https://errors.pydantic.dev/2.14/v/"
	validationInputMaxLen  = 50
	validationInputHeadLen = 25
	validationInputTailLen = 24
)

// ValidationError is a pydantic 2.14 ValidationError of the model Title.
type ValidationError struct {
	Title  string
	Errors []LineError
}

// LineError is one error of a ValidationError: Loc is the path (strings and ints, empty at the
// root), Type the error type, Msg its message and Input the value that failed, as pyfmt.Repr
// takes it (pyfmt.Dict for a dict).
type LineError struct {
	Loc   []any
	Type  string
	Msg   string
	Input any
}

func (e *ValidationError) PyClass() string { return "ValidationError" }

func (e *ValidationError) Error() string {
	var b strings.Builder
	n := len(e.Errors)
	plural := "s"
	if n == 1 {
		plural = ""
	}
	fmt.Fprintf(&b, "%d validation error%s for %s", n, plural, e.Title)
	for _, le := range e.Errors {
		b.WriteByte('\n')
		if len(le.Loc) > 0 {
			parts := make([]string, len(le.Loc))
			for i, p := range le.Loc {
				parts[i] = fmt.Sprint(p)
			}
			b.WriteString(strings.Join(parts, ".") + "\n")
		}
		r, err := pyfmt.Repr(le.Input)
		if err != nil {
			r = fmt.Sprint(le.Input)
		}
		fmt.Fprintf(&b, "  %s [type=%s, input_value=%s, input_type=%s]\n    For further information visit %s%s",
			le.Msg, le.Type, truncateInput(r), inputTypeName(le.Input), validationDocsURL, le.Type)
	}
	return b.String()
}

// truncateInput keeps a repr longer than 50 bytes as its first 25 and last 24 bytes around
// "...", each cut inward to a character boundary.
func truncateInput(r string) string {
	if len(r) <= validationInputMaxLen {
		return r
	}
	head := validationInputHeadLen
	for head > 0 && !utf8.RuneStart(r[head]) {
		head--
	}
	tail := len(r) - validationInputTailLen
	for tail < len(r) && !utf8.RuneStart(r[tail]) {
		tail++
	}
	return r[:head] + "..." + r[tail:]
}

func inputTypeName(v any) string {
	switch v.(type) {
	case string:
		return "str"
	case []byte:
		return "bytes"
	case int, int64, *big.Int:
		return "int"
	case float64:
		return "float"
	case bool:
		return "bool"
	case nil:
		return "NoneType"
	case []any:
		return "list"
	case pyfmt.Dict:
		return "dict"
	}
	return fmt.Sprintf("%T", v)
}
