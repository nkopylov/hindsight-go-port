package pg

import (
	"encoding/base64"
	"math"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const invalidCursor = "Invalid cursor: pass back the next_cursor of the previous page"

// DocumentCursor is where a document-list walk resumes (memories/base.py DocumentCursor): the
// rows served so far, the first page's total, and the last row's sort key.
type DocumentCursor struct {
	Served, Total   int64
	TotalIsEstimate bool
	After           []string
}

// Encode is DocumentCursor.encode: urlsafe base64 of model_dump_json(exclude_none=True).
func (c DocumentCursor) Encode() string {
	m := pyjson.NewOrderedMap()
	m.Set("served", c.Served)
	m.Set("total", c.Total)
	m.Set("total_is_estimate", c.TotalIsEstimate)
	if c.After != nil {
		after := make([]any, len(c.After))
		for i, s := range c.After {
			after[i] = s
		}
		m.Set("after", after)
	}
	s, _ := pyjson.Dumps(m, pyjson.Options{Separators: &[2]string{",", ":"}})
	return base64.URLEncoding.EncodeToString([]byte(s))
}

// DecodeDocumentCursor is DocumentCursor.decode: a token this server did not issue is a ValueError.
func DecodeDocumentCursor(token string) (*DocumentCursor, error) {
	raw, ok := pyB64Decode(token)
	if !ok {
		return nil, &ValueError{Msg: invalidCursor}
	}
	v, err := pyjson.Loads(raw)
	m, isObj := v.(*pyjson.OrderedMap)
	if err != nil || !isObj {
		return nil, &ValueError{Msg: invalidCursor}
	}
	c := &DocumentCursor{}
	for _, f := range []struct {
		key string
		dst *int64
	}{{"served", &c.Served}, {"total", &c.Total}} {
		x, has := m.Get(f.key)
		n, ok := cursorInt(x)
		if !has || !ok || n < 0 {
			return nil, &ValueError{Msg: invalidCursor}
		}
		*f.dst = n
	}
	if x, has := m.Get("total_is_estimate"); has {
		b, ok := x.(bool)
		if !ok {
			return nil, &ValueError{Msg: invalidCursor}
		}
		c.TotalIsEstimate = b
	}
	if x, has := m.Get("after"); has && x != nil {
		l, ok := x.([]any)
		if !ok {
			return nil, &ValueError{Msg: invalidCursor}
		}
		c.After = make([]string, len(l))
		for i, e := range l {
			if c.After[i], ok = e.(string); !ok {
				return nil, &ValueError{Msg: invalidCursor}
			}
		}
	}
	return c, nil
}

func cursorInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return int64(x), true
		}
	}
	return 0, false
}

// pyB64Decode is base64.urlsafe_b64decode: characters outside the alphabet are dropped, and a
// final quantum short of its padding is an error.
func pyB64Decode(s string) ([]byte, bool) {
	var data strings.Builder
	pads := 0
	for _, r := range s {
		switch {
		case r == '-':
			data.WriteByte('+')
		case r == '_':
			data.WriteByte('/')
		case r == '=':
			pads++
		case r < 128 && (r == '+' || r == '/' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9'):
			data.WriteRune(r)
		}
	}
	d := data.String()
	if rem := len(d) % 4; rem == 1 || rem != 0 && pads < 4-rem {
		return nil, false
	}
	out, err := base64.RawStdEncoding.DecodeString(d)
	return out, err == nil
}
