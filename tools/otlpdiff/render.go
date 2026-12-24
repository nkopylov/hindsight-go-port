package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/otlprecv"
)

// ignoredAttrs differ by nature: the SDK behind the spans, and a traceback.
var ignoredAttrs = []string{"telemetry.sdk.language", "telemetry.sdk.name", "telemetry.sdk.version", "exception.stacktrace"}

var masks = []struct {
	re *regexp.Regexp
	by string
}{
	{regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`), "<uuid>"},
	{regexp.MustCompile(`127\.0\.0\.1:\d+`), "127.0.0.1:<port>"},
	{regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d(:\d\d(\.\d+)?)?(\+00:00|Z)?`), "<time>"},
	{regexp.MustCompile(`"call_(\w+)_[0-9a-f]{12}"`), `"call_${1}_<id>"`},
	// The texts of refused MCP arguments are the port's own.
	{regexp.MustCompile(`"\d+ validation errors? for (Initialize|CallTool)Request.*"`), `"Invalid request parameters"`},
	{regexp.MustCompile(` \[type=\w+, input_value=.*?/v/\w+`), ""},
}

func mask(v any) string {
	s := fmt.Sprintf("%#v", v)
	for _, m := range masks {
		s = m.re.ReplaceAllString(s, m.by)
	}
	return s
}

func attrLines(indent string, attrs otlprecv.Attrs) (out []string) {
	for k, v := range attrs {
		text := mask(v)
		switch k {
		case "net.host.port", "net.peer.port", "mcp.session.id", "hindsight.tool.duration_ms":
			text = "<n>"
		}
		if !slices.Contains(ignoredAttrs, k) {
			out = append(out, indent+k+" = "+text)
		}
	}
	slices.Sort(out)
	return out
}

// render prints the traces as trees: siblings and roots in the order of their text, since parallel work has none.
func render(spans []otlprecv.Span) string {
	children := map[string][]*otlprecv.Span{}
	known := map[string]bool{}
	for i := range spans {
		known[spans[i].SpanID] = true
	}
	for i := range spans {
		parent := spans[i].ParentID
		if !known[parent] {
			parent = ""
		}
		children[parent] = append(children[parent], &spans[i])
	}
	var blocks func(parent, indent string) []string
	blocks = func(parent, indent string) (out []string) {
		for _, s := range children[parent] {
			lines := []string{fmt.Sprintf("%s%s kind=%d status=%d %s flags=%#x state=%q dropped=%d", indent, s.Name, s.Kind, s.StatusCode,
				mask(s.StatusMessage), s.Flags, s.TraceState, s.Dropped)}
			in := indent + "    "
			if parent == "" {
				trace := s.TraceID
				if s.ParentID == "" {
					trace = "<new>"
				}
				lines = append(lines, in+"trace "+trace+" under "+fmt.Sprintf("%q", s.ParentID))
			}
			if s.End < s.Start {
				lines = append(lines, in+"ENDS BEFORE IT STARTS")
			}
			lines = append(lines, in+"scope "+s.Scope+" "+s.ScopeVersion+" "+s.SchemaURL)
			lines = append(lines, attrLines(in, s.Attrs)...)
			for _, e := range s.Events {
				lines = append(lines, in+"event "+e.Name)
				lines = append(lines, attrLines(in+"    ", e.Attrs)...)
			}
			lines = append(lines, blocks(s.SpanID, indent+"  | ")...)
			out = append(out, strings.Join(lines, "\n"))
		}
		slices.Sort(out)
		return out
	}
	var resources []string
	for _, s := range spans {
		text := strings.Join(attrLines("  ", s.Resource), "\n")
		if !slices.Contains(resources, text) {
			resources = append(resources, text)
		}
	}
	return "resource\n" + strings.Join(resources, "\nresource\n") + "\n\n" + strings.Join(blocks("", ""), "\n\n") + "\n"
}
