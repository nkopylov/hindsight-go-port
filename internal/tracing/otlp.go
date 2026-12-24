package tracing

import (
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
)

// The messages are those of opentelemetry/proto/collector/trace/v1/trace_service.proto, written by hand: the SDK
// would add 8 MB to the binary for them.

const (
	flagHasIsRemote = 0x100
	flagIsRemote    = 0x200
)

// Every message is written straight into one buffer, so its length is worked out before. The texts are valid UTF-8 by
// then (clean).

func sizeText(s string) int {
	if s == "" {
		return 0
	}
	return 1 + protowire.SizeBytes(len(s))
}

func appendText(b []byte, field protowire.Number, s string) []byte {
	if s == "" {
		return b
	}
	return protowire.AppendString(protowire.AppendTag(b, field, protowire.BytesType), s)
}

func appendBytes(b []byte, field protowire.Number, v []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(b, field, protowire.BytesType), v)
}

// appendHead starts a message of size bytes.
func appendHead(b []byte, field protowire.Number, size int) []byte {
	return protowire.AppendVarint(protowire.AppendTag(b, field, protowire.BytesType), uint64(size))
}

func appendTime(b []byte, field protowire.Number, t time.Time) []byte {
	return protowire.AppendFixed64(protowire.AppendTag(b, field, protowire.Fixed64Type), uint64(t.UnixNano()))
}

func (a *Attr) valueSize() int {
	switch {
	case a.isInt:
		return 1 + protowire.SizeVarint(uint64(a.num))
	case a.isBool:
		return 2
	}
	return 1 + protowire.SizeBytes(len(a.str))
}

func (a *Attr) size() int { return sizeText(a.key) + 1 + protowire.SizeBytes(a.valueSize()) }

func sizeAttrs(attrs []Attr) (n int) {
	for i := range attrs {
		n += 1 + protowire.SizeBytes(attrs[i].size())
	}
	return n
}

func appendAttrs(b []byte, field protowire.Number, attrs []Attr) []byte {
	for i := range attrs {
		a := &attrs[i]
		b = appendText(appendHead(b, field, a.size()), 1, a.key)
		b = appendHead(b, 2, a.valueSize())
		switch {
		case a.isInt:
			b = protowire.AppendVarint(protowire.AppendTag(b, 3, protowire.VarintType), uint64(a.num))
		case a.isBool:
			b = protowire.AppendVarint(protowire.AppendTag(b, 2, protowire.VarintType), protowire.EncodeBool(a.flag))
		default:
			b = protowire.AppendString(protowire.AppendTag(b, 1, protowire.BytesType), a.str)
		}
	}
	return b
}

func cleanText(s *string) {
	if !utf8.ValidString(*s) {
		*s = strings.ToValidUTF8(*s, "\uFFFD")
	}
}

func cleanAttrs(attrs []Attr) {
	for i := range attrs {
		cleanText(&attrs[i].key)
		cleanText(&attrs[i].str)
	}
}

func (s *Span) clean() {
	s.traceState = s.sc.TraceState // s.sc itself is still read by late children
	cleanText(&s.traceState)
	cleanText(&s.name)
	cleanText(&s.statusMsg)
	cleanAttrs(s.attrs)
	for i := range s.events {
		cleanText(&s.events[i].name)
		cleanAttrs(s.events[i].attrs)
	}
}

const (
	sizeTime    = 1 + 8
	sizeTraceID = 1 + 1 + 16
	sizeSpanID  = 1 + 1 + 8
	sizeFlags   = 2 + 4
)

func (e *event) size() int { return sizeTime + sizeText(e.name) + sizeAttrs(e.attrs) }

func (s *Span) statusSize() int {
	n := sizeText(s.statusMsg)
	if s.status != StatusUnset {
		n += 1 + protowire.SizeVarint(uint64(s.status))
	}
	return n
}

func (s *Span) size() int {
	n := sizeTraceID + sizeSpanID + sizeText(s.traceState) + sizeText(s.name) + 1 + protowire.SizeVarint(uint64(s.kind)) +
		2*sizeTime + sizeAttrs(s.attrs) + 1 + protowire.SizeBytes(s.statusSize()) + sizeFlags
	if s.parent.Valid() {
		n += sizeSpanID
	}
	for i := range s.events {
		n += 1 + protowire.SizeBytes(s.events[i].size())
	}
	return n
}

func (s *Span) append(b []byte) []byte {
	b = appendBytes(b, 1, s.sc.TraceID[:])
	b = appendBytes(b, 2, s.sc.SpanID[:])
	b = appendText(b, 3, s.traceState)
	if s.parent.Valid() {
		b = appendBytes(b, 4, s.parent.SpanID[:])
	}
	b = appendText(b, 5, s.name)
	b = protowire.AppendVarint(protowire.AppendTag(b, 6, protowire.VarintType), uint64(s.kind))
	b = appendTime(b, 7, s.start)
	b = appendTime(b, 8, s.end)
	b = appendAttrs(b, 9, s.attrs)
	for i := range s.events {
		e := &s.events[i]
		b = appendAttrs(appendText(appendTime(appendHead(b, 11, e.size()), 1, e.at), 2, e.name), 3, e.attrs)
	}
	b = appendText(appendHead(b, 15, s.statusSize()), 2, s.statusMsg)
	if s.status != StatusUnset {
		b = protowire.AppendVarint(protowire.AppendTag(b, 3, protowire.VarintType), uint64(s.status))
	}
	flags := uint32(flagHasIsRemote)
	if s.parent.Remote {
		flags |= flagIsRemote
	}
	return protowire.AppendFixed32(protowire.AppendTag(b, 16, protowire.Fixed32Type), flags)
}

// encodeRequest is the ExportTraceServiceRequest of ended spans, grouped by scope.
func encodeRequest(resource []Attr, spans []*Span) []byte {
	type group struct {
		of    *scope
		spans []*Span
		size  int
	}
	var groups []*group
	byScope := map[*scope]*group{}
	for _, s := range spans {
		s.clean()
		g := byScope[s.scope]
		if g == nil {
			g = &group{of: s.scope, size: 1 + protowire.SizeBytes(sizeText(s.scope.name)+sizeText(s.scope.version)) + sizeText(s.scope.schemaURL)}
			byScope[s.scope] = g
			groups = append(groups, g)
		}
		g.spans = append(g.spans, s)
		g.size += 1 + protowire.SizeBytes(s.size())
	}
	cleanAttrs(resource)
	resourceSize := sizeAttrs(resource)
	size := 1 + protowire.SizeBytes(resourceSize)
	for _, g := range groups {
		size += 1 + protowire.SizeBytes(g.size)
	}
	b := appendHead(make([]byte, 0, 1+protowire.SizeBytes(size)), 1, size)
	b = appendAttrs(appendHead(b, 1, resourceSize), 1, resource)
	for _, g := range groups {
		b = appendHead(b, 2, g.size)
		b = appendHead(b, 1, sizeText(g.of.name)+sizeText(g.of.version))
		b = appendText(appendText(b, 1, g.of.name), 2, g.of.version)
		for _, s := range g.spans {
			b = s.append(appendHead(b, 2, s.size()))
		}
		b = appendText(b, 3, g.of.schemaURL)
	}
	return b
}
