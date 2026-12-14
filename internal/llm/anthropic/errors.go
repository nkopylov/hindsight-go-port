package anthropic

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const timeoutMessage = "Request timed out or interrupted. This could be due to a network timeout, dropped connection, " +
	"or request cancellation. See https://docs.anthropic.com/en/api/errors#long-requests for more details."

// errorClassesTSV is the SDK's exception class of each status and error code ("" for any other).
//
//go:embed error_classes.tsv
var errorClassesTSV string

type classKey struct {
	status int
	code   string
}

var errorClasses = sync.OnceValue(func() map[classKey]string {
	out := map[classKey]string{}
	for _, line := range strings.Split(strings.TrimSpace(errorClassesTSV), "\n") {
		f := strings.Split(line, "\t")
		status, err := strconv.Atoi(f[0])
		if err != nil {
			panic(err)
		}
		out[classKey{status, f[1]}] = f[2]
	}
	return out
})

func get(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil
		}
		v, _ = m.Get(k)
	}
	return v
}

func statusClass(status int, body any) string {
	classes := errorClasses()
	if code, ok := get(body, "error", "details", "error_code").(string); ok {
		if c := classes[classKey{status, code}]; c != "" {
			return c
		}
	}
	if c := classes[classKey{status, ""}]; c != "" {
		return c
	}
	if status >= 500 {
		return "InternalServerError"
	}
	return "APIStatusError"
}

// newStatusError is the SDK error of a non-2xx answer: its text quotes the whole decoded body.
func newStatusError(status int, raw []byte) *llm.StatusError {
	text := pyfmt.Strip(string(raw))
	e := &llm.StatusError{Status: status, SDK: provider}
	body, err := pyjson.LoadsString(text)
	switch {
	case err == nil:
		e.Msg = fmt.Sprintf("Error code: %d - %s", status, openaicompat.PyStr(body))
	case text != "":
		e.Msg = text
	default:
		e.Msg = fmt.Sprintf("Error code: %d", status)
	}
	e.Class = statusClass(status, body)
	return e
}

// rejectsOutputFormat reports an endpoint that does not take output_config at all, as opposed to
// one that refuses a keyword of the schema in it.
func rejectsOutputFormat(e *llm.StatusError) bool {
	return strings.Contains(e.Msg, "output_config") && !strings.Contains(e.Msg, "output_config.format.schema")
}
