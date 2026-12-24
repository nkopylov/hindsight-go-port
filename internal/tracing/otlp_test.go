package tracing

import (
	"bytes"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
)

func TestEncodingMatchesTheNestedOne(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	text := func() string {
		s := []string{"", "a", "bad\xffbyte", "\xed\xa0\x80", "é", strings.Repeat("ab", 63), strings.Repeat("x", 128), strings.Repeat("long ", 4000)}
		return s[rnd.IntN(len(s))]
	}
	attrs := func() (l []Attr) {
		for range rnd.IntN(4) {
			l = append(l, []Attr{Str(text(), text()), Int(text(), rnd.Int64()-rnd.Int64()), boolean(text(), rnd.IntN(2) == 0)}[rnd.IntN(3)])
		}
		return l
	}
	scopes := []*scope{hindsightScope, httpScope, mcpScope}
	for range 2000 {
		var spans []*Span
		for range rnd.IntN(5) {
			s := &Span{scope: scopes[rnd.IntN(3)], kind: Kind(1 + rnd.IntN(2)), name: text(), attrs: attrs(), statusMsg: text(),
				status: StatusCode(rnd.IntN(3)), start: time.Unix(0, rnd.Int64()), end: time.Unix(0, rnd.Int64())}
			s.sc.TraceID[1], s.sc.SpanID[1], s.sc.TraceState = 1, 2, text()
			if rnd.IntN(2) == 0 {
				s.parent.TraceID[0], s.parent.SpanID[0], s.parent.Remote = 3, 4, rnd.IntN(2) == 0
			}
			for range rnd.IntN(3) {
				s.events = append(s.events, event{text(), time.Unix(0, rnd.Int64()), attrs()})
			}
			spans = append(spans, s)
		}
		resource := attrs()
		want := naiveRequest(resource, spans)
		got := encodeRequest(resource, spans)
		if !bytes.Equal(got, want) {
			t.Fatalf("%d spans: %d bytes, want %d", len(spans), len(got), len(want))
		}
		if cap(got) > len(got)+len(got)/4+64 {
			t.Fatalf("the size was not known before: %d bytes in %d", len(got), cap(got))
		}
	}
}

func naiveText(b []byte, field protowire.Number, s string) []byte {
	if s == "" {
		return b
	}
	return naiveString(b, field, s)
}

func naiveString(b []byte, field protowire.Number, s string) []byte {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	return protowire.AppendString(protowire.AppendTag(b, field, protowire.BytesType), s)
}

func naiveAttrs(b []byte, field protowire.Number, attrs []Attr) []byte {
	for _, a := range attrs {
		var value []byte
		switch {
		case a.isInt:
			value = protowire.AppendVarint(protowire.AppendTag(nil, 3, protowire.VarintType), uint64(a.num))
		case a.isBool:
			value = protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), protowire.EncodeBool(a.flag))
		default:
			value = naiveString(nil, 1, a.str)
		}
		b = appendBytes(b, field, appendBytes(naiveText(nil, 1, a.key), 2, value))
	}
	return b
}

func naiveSpan(s *Span) []byte {
	b := appendBytes(nil, 1, s.sc.TraceID[:])
	b = appendBytes(b, 2, s.sc.SpanID[:])
	b = naiveText(b, 3, s.sc.TraceState)
	if s.parent.Valid() {
		b = appendBytes(b, 4, s.parent.SpanID[:])
	}
	b = naiveText(b, 5, s.name)
	b = protowire.AppendVarint(protowire.AppendTag(b, 6, protowire.VarintType), uint64(s.kind))
	b = appendTime(b, 7, s.start)
	b = appendTime(b, 8, s.end)
	b = naiveAttrs(b, 9, s.attrs)
	for _, e := range s.events {
		b = appendBytes(b, 11, naiveAttrs(naiveText(appendTime(nil, 1, e.at), 2, e.name), 3, e.attrs))
	}
	status := naiveText(nil, 2, s.statusMsg)
	if s.status != StatusUnset {
		status = protowire.AppendVarint(protowire.AppendTag(status, 3, protowire.VarintType), uint64(s.status))
	}
	b = appendBytes(b, 15, status)
	flags := uint32(flagHasIsRemote)
	if s.parent.Remote {
		flags |= flagIsRemote
	}
	return protowire.AppendFixed32(protowire.AppendTag(b, 16, protowire.Fixed32Type), flags)
}

// naiveRequest is the ExportTraceServiceRequest of spans, grouped by scope.
func naiveRequest(resource []Attr, spans []*Span) []byte {
	var scopes []*scope
	byScope := map[*scope][]byte{}
	for _, s := range spans {
		if _, ok := byScope[s.scope]; !ok {
			scopes = append(scopes, s.scope)
		}
		byScope[s.scope] = appendBytes(byScope[s.scope], 2, naiveSpan(s))
	}
	rs := appendBytes(nil, 1, naiveAttrs(nil, 1, resource))
	for _, sc := range scopes {
		body := appendBytes(nil, 1, naiveText(naiveText(nil, 1, sc.name), 2, sc.version))
		rs = appendBytes(rs, 2, naiveText(append(body, byScope[sc]...), 3, sc.schemaURL))
	}
	return appendBytes(nil, 1, rs)
}
