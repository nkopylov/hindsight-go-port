// Package jsonparse parses the JSON an LLM returns the way the reference does: code fences are
// stripped, json.loads is tried, then again with raw control characters escaped, and last the
// structural repair of json_repair 0.64.9 (Repair, a port of repair_json with its defaults).
// Values are pyjson's; Parse sanitizes every string of its result like llm.SanitizeValue.
package jsonparse

import (
	"errors"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Parse parses raw. Its error is the exception Python raises: a *pyjson.DecodeError when even the
// repair finds nothing (the decode error of the control-character pass), else a *pyjson.Error or
// *pyval.Exception (ValueError on an integer over 4300 digits, AssertionError on a fenced
// container where an object key belongs).
func Parse(raw string) (any, error) {
	text := strings.TrimFunc(raw, isSpace)
	if strings.HasPrefix(text, "```") {
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		} else {
			text = text[3:]
		}
		text = strings.TrimSuffix(text, "```")
		text = strings.TrimFunc(text, isSpace)
	}
	v, err := pyjson.LoadsString(text)
	if err == nil {
		return llm.SanitizeValue(v), nil
	}
	if !isDecodeError(err) {
		return nil, err
	}
	v, err = pyjson.LoadsString(escapeControlChars(text))
	if err == nil {
		return llm.SanitizeValue(v), nil
	}
	if !isDecodeError(err) {
		return nil, err
	}
	repaired, rerr := Repair(text)
	if rerr != nil {
		return nil, rerr
	}
	if !pyval.Truthy(repaired) {
		return nil, err
	}
	return llm.SanitizeValue(repaired), nil
}

func isDecodeError(err error) bool {
	var de *pyjson.DecodeError
	return errors.As(err, &de)
}

// escapeControlChars escapes a raw line break, tab, backspace or form feed inside a JSON string
// and turns every other C0 control or DEL into a space; quote state follows unescaped '"'.
func escapeControlChars(text string) string {
	rs := runes(text)
	out := make([]rune, 0, len(rs))
	inString, escape := false, false
	for _, ch := range rs {
		switch {
		case inString && escape:
			escape = false
			out = append(out, ch)
		case inString && ch == '\\':
			escape = true
			out = append(out, ch)
		case ch == '"':
			inString = !inString
			out = append(out, ch)
		case inString && ch == '\n':
			out = append(out, '\\', 'n')
		case inString && ch == '\r':
			out = append(out, '\\', 'r')
		case inString && ch == '\t':
			out = append(out, '\\', 't')
		case inString && ch == '\b':
			out = append(out, '\\', 'b')
		case inString && ch == '\f':
			out = append(out, '\\', 'f')
		case ch <= 0x1f || ch == 0x7f:
			out = append(out, ' ')
		default:
			out = append(out, ch)
		}
	}
	return str(out)
}
