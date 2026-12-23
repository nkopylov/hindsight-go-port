// Package otlprecv is an OTLP/HTTP trace collector for tests: it keeps every span it is sent.
package otlprecv

import (
	"compress/gzip"
	"compress/zlib"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync"

	"google.golang.org/protobuf/encoding/protowire"
)

// Attrs are attributes by key: string, int64, bool, float64 or []any.
type Attrs map[string]any

// Event is a span event.
type Event struct {
	Name  string
	Time  uint64
	Attrs Attrs
}

// Span is a received span with its resource and scope; ids are lowercase hex, ParentID "" for a root.
type Span struct {
	Resource                       Attrs
	Scope, ScopeVersion, SchemaURL string

	TraceID, SpanID, ParentID, TraceState string
	Name                                  string
	Kind                                  uint64
	Start, End                            uint64
	Attrs                                 Attrs
	Events                                []Event
	StatusCode                            uint64
	StatusMessage                         string
	Flags                                 uint32
	Dropped                               uint64
}

// Request is one export as it arrived.
type Request struct {
	Path   string
	Header http.Header
	Spans  int
}

// Receiver is the collector's handler.
type Receiver struct {
	mu       sync.Mutex
	spans    []Span
	requests []Request
	bad      []error
}

func (c *Receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body io.Reader = r.Body
	var err error
	switch r.Header.Get("Content-Encoding") {
	case "gzip":
		body, err = gzip.NewReader(r.Body)
	case "deflate":
		body, err = zlib.NewReader(r.Body)
	}
	var data []byte
	if err == nil {
		data, err = io.ReadAll(body)
	}
	var spans []Span
	if err == nil {
		spans, err = Decode(data)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, Request{Path: r.URL.Path, Header: r.Header.Clone(), Spans: len(spans)})
	if err != nil {
		c.bad = append(c.bad, err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c.spans = append(c.spans, spans...)
	w.Header().Set("Content-Type", "application/x-protobuf")
}

// Spans are the spans received so far, in order of arrival; err is the first body that did not decode.
func (c *Receiver) Spans() (spans []Span, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.bad) > 0 {
		err = c.bad[0]
	}
	return append([]Span(nil), c.spans...), err
}

// Requests are the exports received so far.
func (c *Receiver) Requests() []Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Request(nil), c.requests...)
}

// fields calls f with every field of a message: num is the value of a number, b that of the rest.
func fields(b []byte, f func(n protowire.Number, num uint64, b []byte) error) error {
	for len(b) > 0 {
		n, typ, l := protowire.ConsumeTag(b)
		if l < 0 {
			return protowire.ParseError(l)
		}
		b = b[l:]
		var num uint64
		var v []byte
		switch typ {
		case protowire.VarintType:
			num, l = protowire.ConsumeVarint(b)
		case protowire.Fixed64Type:
			num, l = protowire.ConsumeFixed64(b)
		case protowire.Fixed32Type:
			var x uint32
			x, l = protowire.ConsumeFixed32(b)
			num = uint64(x)
		case protowire.BytesType:
			v, l = protowire.ConsumeBytes(b)
		default:
			return fmt.Errorf("otlprecv: wire type %d", typ)
		}
		if l < 0 {
			return protowire.ParseError(l)
		}
		b = b[l:]
		if err := f(n, num, v); err != nil {
			return err
		}
	}
	return nil
}

// Decode reads an ExportTraceServiceRequest.
func Decode(data []byte) (out []Span, err error) {
	err = fields(data, func(_ protowire.Number, _ uint64, rs []byte) error {
		resource := Attrs{}
		return fields(rs, func(n protowire.Number, _ uint64, b []byte) error {
			switch n {
			case 1:
				return fields(b, func(n protowire.Number, _ uint64, b []byte) error {
					if n != 1 {
						return nil
					}
					return keyValue(b, resource)
				})
			case 2:
				spans, err := scopeSpans(b, resource)
				out = append(out, spans...)
				return err
			}
			return nil
		})
	})
	return out, err
}

func scopeSpans(b []byte, resource Attrs) (out []Span, err error) {
	common := Span{Resource: resource}
	err = fields(b, func(n protowire.Number, _ uint64, b []byte) error {
		switch n {
		case 1:
			return fields(b, func(n protowire.Number, _ uint64, b []byte) error {
				switch n {
				case 1:
					common.Scope = string(b)
				case 2:
					common.ScopeVersion = string(b)
				}
				return nil
			})
		case 2:
			s := Span{Attrs: Attrs{}}
			out = append(out, s)
			return span(b, &out[len(out)-1])
		case 3:
			common.SchemaURL = string(b)
		}
		return nil
	})
	for i := range out {
		out[i].Resource, out[i].Scope, out[i].ScopeVersion, out[i].SchemaURL = resource, common.Scope, common.ScopeVersion, common.SchemaURL
	}
	return out, err
}

func span(b []byte, s *Span) error {
	return fields(b, func(n protowire.Number, num uint64, b []byte) error {
		switch n {
		case 1:
			s.TraceID = hex.EncodeToString(b)
		case 2:
			s.SpanID = hex.EncodeToString(b)
		case 3:
			s.TraceState = string(b)
		case 4:
			s.ParentID = hex.EncodeToString(b)
		case 5:
			s.Name = string(b)
		case 6:
			s.Kind = num
		case 7:
			s.Start = num
		case 8:
			s.End = num
		case 9:
			return keyValue(b, s.Attrs)
		case 10, 12, 14:
			s.Dropped += num
		case 11:
			e := Event{Attrs: Attrs{}}
			err := fields(b, func(n protowire.Number, num uint64, b []byte) error {
				switch n {
				case 1:
					e.Time = num
				case 2:
					e.Name = string(b)
				case 3:
					return keyValue(b, e.Attrs)
				}
				return nil
			})
			s.Events = append(s.Events, e)
			return err
		case 15:
			return fields(b, func(n protowire.Number, num uint64, b []byte) error {
				switch n {
				case 2:
					s.StatusMessage = string(b)
				case 3:
					s.StatusCode = num
				}
				return nil
			})
		case 16:
			s.Flags = uint32(num)
		}
		return nil
	})
}

func keyValue(b []byte, into Attrs) error {
	key := ""
	return fields(b, func(n protowire.Number, _ uint64, b []byte) (err error) {
		switch n {
		case 1:
			key = string(b)
		case 2:
			into[key], err = anyValue(b)
		}
		return err
	})
}

func anyValue(b []byte) (v any, err error) {
	err = fields(b, func(n protowire.Number, num uint64, b []byte) error {
		switch n {
		case 1:
			v = string(b)
		case 2:
			v = num != 0
		case 3:
			v = int64(num)
		case 4:
			v = math.Float64frombits(num)
		case 5:
			list := []any{}
			err := fields(b, func(_ protowire.Number, _ uint64, b []byte) error {
				e, err := anyValue(b)
				list = append(list, e)
				return err
			})
			v = list
			return err
		}
		return nil
	})
	return v, err
}
