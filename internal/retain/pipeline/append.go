package pipeline

import (
	"errors"
	"math"
	"math/big"
	"reflect"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// AppendWouldTruncateDocumentError is an append whose body does not extend the stored document.
type AppendWouldTruncateDocumentError struct{ Msg string }

func (e *AppendWouldTruncateDocumentError) Error() string   { return e.Msg }
func (e *AppendWouldTruncateDocumentError) PyClass() string { return "AppendWouldTruncateDocument" }

// ConcurrentAppendConflictError is an append whose base document changed under it; the caller
// retries the whole retain.
type ConcurrentAppendConflictError struct{ Msg string }

func (e *ConcurrentAppendConflictError) Error() string   { return e.Msg }
func (e *ConcurrentAppendConflictError) PyClass() string { return "ConcurrentAppendConflict" }

// IsStrictAppendOfStoredDocument reports whether the sanitized body is longer than the stored
// text and starts with it.
func IsStrictAppendOfStoredDocument(stored, body *string) bool {
	if stored == nil || body == nil {
		return false
	}
	s := llm.SanitizeText(*body)
	return pyfmt.Len(s) > pyfmt.Len(*stored) && strings.HasPrefix(s, *stored)
}

var errDuplicateKey = errors.New("duplicate JSON object key")

func loadsUniqueKeys(text string) (any, error) {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return nil, err
	}
	s := []rune(text)
	i := skipWS(s, 0)
	if _, err := walkUnique(s, i); err != nil {
		return nil, err
	}
	return v, nil
}

func skipWS(s []rune, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

// walkUnique walks the valid JSON value at s[i] and fails on an object with a repeated key.
func walkUnique(s []rune, i int) (int, error) {
	switch s[i] {
	case '{':
		seen := map[string]bool{}
		i = skipWS(s, i+1)
		if s[i] == '}' {
			return i + 1, nil
		}
		for {
			k, n, err := pyjson.RawDecodeRunes(s[i:])
			if err != nil {
				return 0, err
			}
			key := k.(string)
			if seen[key] {
				return 0, errDuplicateKey
			}
			seen[key] = true
			i = skipWS(s, skipWS(s, i+n)+1)
			if i, err = walkUnique(s, i); err != nil {
				return 0, err
			}
			i = skipWS(s, i)
			if s[i] == '}' {
				return i + 1, nil
			}
			i = skipWS(s, i+1)
		}
	case '[':
		i = skipWS(s, i+1)
		if s[i] == ']' {
			return i + 1, nil
		}
		for {
			var err error
			if i, err = walkUnique(s, i); err != nil {
				return 0, err
			}
			i = skipWS(s, i)
			if s[i] == ']' {
				return i + 1, nil
			}
			i = skipWS(s, i+1)
		}
	}
	_, n, err := pyjson.RawDecodeRunes(s[i:])
	return i + n, err
}

func allObjects(l []any) bool {
	for _, e := range l {
		if _, ok := e.(*pyjson.OrderedMap); !ok {
			return false
		}
	}
	return true
}

func sortedDumps(v any) (string, bool) {
	s, err := pyjson.Dumps(v, pyjson.Options{SortKeys: true})
	return s, err == nil
}

// AssertAppendExtendsStoredBody fails with AppendWouldTruncateDocumentError unless newBody keeps
// the stored text as a prefix or, for JSON arrays of objects, keeps every stored object in order.
func AssertAppendExtendsStoredBody(stored *string, newBody, documentID string) error {
	if stored == nil || *stored == "" {
		return nil
	}
	if IsStrictAppendOfStoredDocument(stored, &newBody) {
		return nil
	}
	sanitized := llm.SanitizeText(newBody)
	old, err1 := loadsUniqueKeys(*stored)
	appended, err2 := loadsUniqueKeys(sanitized)
	if err1 == nil && err2 == nil {
		ol, ok1 := old.([]any)
		al, ok2 := appended.([]any)
		if ok1 && ok2 && len(al) > len(ol) && allObjects(ol) && allObjects(al) {
			a, okA := sortedDumps(al[:len(ol)])
			b, okB := sortedDumps(ol)
			if okA && okB && a == b {
				return nil
			}
		}
	}
	msg, err := pyfmt.Format("append to {} produced a {:,}-char body that does not extend the stored {:,}-char one; refusing to overwrite it",
		[]any{documentID, pyfmt.Len(sanitized), pyfmt.Len(*stored)}, nil)
	if err != nil {
		return err
	}
	return &AppendWouldTruncateDocumentError{Msg: msg}
}

// SameFieldsButContent reports whether the items differ only in content and attachment names.
func SameFieldsButContent(items []Item) bool {
	rest := make([]*pyjson.OrderedMap, len(items))
	for i, it := range items {
		r := pyjson.NewOrderedMap()
		for k, v := range it.All() {
			if k != "content" && k != "attachment_filenames" {
				r.Set(k, v)
			}
		}
		rest[i] = r
	}
	for _, r := range rest[1:] {
		if !pyEqual(r, rest[0]) {
			return false
		}
	}
	return true
}

func sameRef(a, b any) bool {
	switch x := a.(type) {
	case *pyjson.OrderedMap:
		y, ok := b.(*pyjson.OrderedMap)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		return ok && len(x) > 0 && len(x) == len(y) && &x[0] == &y[0]
	}
	return false
}

func number(v any) (*big.Rat, bool, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return big.NewRat(1, 1), false, true
		}
		return new(big.Rat), false, true
	case int:
		return new(big.Rat).SetInt64(int64(x)), false, true
	case int64:
		return new(big.Rat).SetInt64(x), false, true
	case *big.Int:
		return new(big.Rat).SetInt(x), false, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, true, true
		}
		return new(big.Rat).SetFloat64(x), false, true
	}
	return nil, false, false
}

func zonedOf(v any) (pyiso.Zoned, bool) {
	switch x := v.(type) {
	case pyiso.Zoned:
		return x, true
	case *pyiso.Zoned:
		return *x, true
	case pyiso.DateTime:
		return pyiso.Zoned{DateTime: x}, true
	}
	return pyiso.Zoned{}, false
}

// pyEqual is Python == on JSON values and datetimes; containers that are the same object are
// equal without a deep comparison, as in CPython.
func pyEqual(a, b any) bool {
	if sameRef(a, b) {
		return true
	}
	if ra, special, ok := number(a); ok {
		rb, specialB, okB := number(b)
		if !okB {
			return false
		}
		if special || specialB {
			fa, _ := a.(float64)
			fb, _ := b.(float64)
			return special && specialB && fa == fb
		}
		return ra.Cmp(rb) == 0
	}
	if za, ok := zonedOf(a); ok {
		zb, okB := zonedOf(b)
		return okB && za.Equal(zb)
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !pyEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case *pyjson.OrderedMap:
		y, ok := b.(*pyjson.OrderedMap)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for k, v := range x.All() {
			w, found := y.Get(k)
			if !found || !pyEqual(v, w) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}
