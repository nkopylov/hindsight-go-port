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

func appendText(b []byte, field protowire.Number, s string) []byte {
	if s == "" {
		return b
	}
	return appendString(b, field, s)
}

func appendString(b []byte, field protowire.Number, s string) []byte {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	return protowire.AppendString(protowire.AppendTag(b, field, protowire.BytesType), s)
}

func appendBytes(b []byte, field protowire.Number, v []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(b, field, protowire.BytesType), v)
}

func appendTime(b []byte, field protowire.Number, t time.Time) []byte {
	return protowire.AppendFixed64(protowire.AppendTag(b, field, protowire.Fixed64Type), uint64(t.UnixNano()))
}

func appendAttrs(b []byte, field protowire.Number, attrs []Attr) []byte {
	for _, a := range attrs {
		var value []byte
		switch {
		case a.isInt:
			value = protowire.AppendVarint(protowire.AppendTag(nil, 3, protowire.VarintType), uint64(a.num))
		case a.isBool:
			value = protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), protowire.EncodeBool(a.flag))
		default:
			value = appendString(nil, 1, a.str)
		}
		b = appendBytes(b, field, appendBytes(appendText(nil, 1, a.key), 2, value))
	}
	return b
}

func (s *Span) encode() []byte {
	b := appendBytes(nil, 1, s.sc.TraceID[:])
	b = appendBytes(b, 2, s.sc.SpanID[:])
	b = appendText(b, 3, s.sc.TraceState)
	if s.parent.Valid() {
		b = appendBytes(b, 4, s.parent.SpanID[:])
	}
	b = appendText(b, 5, s.name)
	b = protowire.AppendVarint(protowire.AppendTag(b, 6, protowire.VarintType), uint64(s.kind))
	b = appendTime(b, 7, s.start)
	b = appendTime(b, 8, s.end)
	b = appendAttrs(b, 9, s.attrs)
	for _, e := range s.events {
		b = appendBytes(b, 11, appendAttrs(appendText(appendTime(nil, 1, e.at), 2, e.name), 3, e.attrs))
	}
	status := appendText(nil, 2, s.statusMsg)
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

// encodeRequest is the ExportTraceServiceRequest of spans, grouped by scope.
func encodeRequest(resource []Attr, spans []*Span) []byte {
	var scopes []*scope
	byScope := map[*scope][]byte{}
	for _, s := range spans {
		if _, ok := byScope[s.scope]; !ok {
			scopes = append(scopes, s.scope)
		}
		byScope[s.scope] = appendBytes(byScope[s.scope], 2, s.encode())
	}
	rs := appendBytes(nil, 1, appendAttrs(nil, 1, resource))
	for _, sc := range scopes {
		body := appendBytes(nil, 1, appendText(appendText(nil, 1, sc.name), 2, sc.version))
		rs = appendBytes(rs, 2, appendText(append(body, byScope[sc]...), 3, sc.schemaURL))
	}
	return appendBytes(nil, 1, rs)
}
