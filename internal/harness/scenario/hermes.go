package scenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Hermes-path steps (plan P0.14): the body is not written by hand but taken from a request that
// hindsight-client 1.3.0 sent for a Hermes-1.2.4-shaped call (tools/sdkcapture), with the step's
// arguments put into the fields the capture marked. The SDK sends explicit nulls inside include
// and Python json.dumps bytes; a hand-written body would differ from production in both.

// HermesStep names a capture template and the values of its marked fields.
type HermesStep struct {
	Call    string            `yaml:"call"`
	ArgNode *yaml.Node        `yaml:"-"`
	Expect  int               `yaml:"expect"`
	Capture map[string]string `yaml:"capture"`
	method  string            // template method, set by Runner before the run; "" counts as mutating
}

// Template is corpus/sdk-bodies/<call>.json: one captured SDK request with marked fields.
type Template struct {
	Call    string            `json:"call"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Body    *string           `json:"body"` // raw bytes as sent; nil when the SDK sent none
	Fields  []string          `json:"fields"`
}

// SentHeaders are the captured headers a hermes step sends (the rest are transport details).
var SentHeaders = []string{"Accept", "Content-Type", "User-Agent"}

// Marker is how a field appears in a capture: URL- and JSON-safe, so the SDK passes it through as is.
func Marker(field string) string { return "__hs_" + field + "__" }

var (
	markerRe   = regexp.MustCompile(`__hs_([a-z_]+?)__`)
	pathArgRe  = regexp.MustCompile(`^[A-Za-z0-9._~:-]+$`)
	callNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// LoadTemplates reads every <call>.json of dir.
func LoadTemplates(dir string) (map[string]*Template, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]*Template{}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		t := &Template{}
		if err := json.Unmarshal(b, t); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if t.Call != name {
			return nil, fmt.Errorf("%s: call %q does not match the file name", e.Name(), t.Call)
		}
		out[name] = t
	}
	return out, nil
}

func (s *Step) decodeHermes(v *yaml.Node) error {
	h := &HermesStep{}
	s.Hermes = h
	if err := strictDecode(v, h, "call", "args", "expect", "capture"); err != nil {
		return err
	}
	if !callNameRe.MatchString(h.Call) {
		return fmt.Errorf("call %q: want %s", h.Call, callNameRe)
	}
	for i := 0; i+1 < len(v.Content); i += 2 {
		if v.Content[i].Value == "args" {
			h.ArgNode = v.Content[i+1]
		}
	}
	if h.ArgNode == nil || h.ArgNode.Kind != yaml.MappingNode {
		return errors.New("args: want a mapping")
	}
	for i := 0; i+1 < len(h.ArgNode.Content); i += 2 {
		k, val := h.ArgNode.Content[i].Value, h.ArgNode.Content[i+1]
		if k == "content" && val.Kind == yaml.SequenceNode {
			continue
		}
		if val.Kind != yaml.ScalarNode || val.ShortTag() != "!!str" {
			return fmt.Errorf("args.%s (line %d): want a string (quote it)", k, val.Line)
		}
		if refRe.MatchString(val.Value) {
			return fmt.Errorf("args.%s (line %d): no ${var} in hermes args: the concrete SDK capture must see the same value", k, val.Line)
		}
	}
	for name := range h.Capture {
		if !varRe.MatchString(name) {
			return fmt.Errorf("capture %q: want %s", name, varRe)
		}
	}
	return nil
}

// HermesArgs returns the step's field values as the strings put into the template: a content given
// as a message list becomes the plugin's json.dumps(messages, ensure_ascii=False).
func (h *HermesStep) HermesArgs() (map[string]string, error) {
	out := map[string]string{}
	for i := 0; i+1 < len(h.ArgNode.Content); i += 2 {
		k, val := h.ArgNode.Content[i].Value, h.ArgNode.Content[i+1]
		if val.Kind == yaml.SequenceNode {
			var b bytes.Buffer
			if err := pyDumps(&b, val, false); err != nil {
				return nil, fmt.Errorf("args.%s: %w", k, err)
			}
			out[k] = b.String()
			continue
		}
		out[k] = val.Value
	}
	return out, nil
}

// HermesJSONArgs is the argument object tools/sdkcapture gets for a concrete capture of the step.
func (h *HermesStep) HermesJSONArgs() (json.RawMessage, error) {
	return nodeJSON(h.ArgNode, nil)
}

// Request fills the template with args: path fields verbatim, body fields as Python json.dumps
// (ensure_ascii=True, the SDK's encoder) string contents.
func (t *Template) Request(args map[string]string) (method, path string, body []byte, err error) {
	var missing, extra []string
	for _, f := range t.Fields {
		if _, ok := args[f]; !ok {
			missing = append(missing, f)
		}
	}
	for k := range args {
		if !slices.Contains(t.Fields, k) {
			extra = append(extra, k)
		}
	}
	if len(missing) > 0 || len(extra) > 0 {
		slices.Sort(extra)
		return "", "", nil, fmt.Errorf("call %s: missing args %v, unknown args %v (fields: %v)", t.Call, missing, extra, t.Fields)
	}
	var perr error
	path = markerRe.ReplaceAllStringFunc(t.Path, func(m string) string {
		v := args[markerRe.FindStringSubmatch(m)[1]]
		if !pathArgRe.MatchString(v) {
			perr = fmt.Errorf("call %s: path value %q: want %s", t.Call, v, pathArgRe)
		}
		return v
	})
	if perr != nil {
		return "", "", nil, perr
	}
	if t.Body != nil {
		var b bytes.Buffer
		rest := *t.Body
		for {
			loc := markerRe.FindStringSubmatchIndex(rest)
			if loc == nil {
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:loc[0]])
			pyEscape(&b, args[rest[loc[2]:loc[3]]], true)
			rest = rest[loc[1]:]
		}
		body = b.Bytes()
		if !json.Valid(body) {
			return "", "", nil, fmt.Errorf("call %s: filled body is not JSON", t.Call)
		}
	}
	return t.Method, path, body, nil
}

// pyEscape writes s as the inside of a Python json.dumps string literal.
func pyEscape(b *bytes.Buffer, s string, ensureASCII bool) {
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20:
				fmt.Fprintf(b, `\u%04x`, r)
			case ensureASCII && r > 0x7e:
				if r > 0xffff {
					r -= 0x10000
					fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
				} else {
					fmt.Fprintf(b, `\u%04x`, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
}

// pyDumps writes n like Python json.dumps(v, ensure_ascii=ensureASCII) with default separators.
func pyDumps(b *bytes.Buffer, n *yaml.Node, ensureASCII bool) error {
	switch n.Kind {
	case yaml.MappingNode:
		b.WriteByte('{')
		for i := 0; i+1 < len(n.Content); i += 2 {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteByte('"')
			pyEscape(b, n.Content[i].Value, ensureASCII)
			b.WriteString(`": `)
			if err := pyDumps(b, n.Content[i+1], ensureASCII); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case yaml.SequenceNode:
		b.WriteByte('[')
		for i, c := range n.Content {
			if i > 0 {
				b.WriteString(", ")
			}
			if err := pyDumps(b, c, ensureASCII); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!str":
			if !utf8.ValidString(n.Value) {
				return fmt.Errorf("line %d: invalid UTF-8", n.Line)
			}
			b.WriteByte('"')
			pyEscape(b, n.Value, ensureASCII)
			b.WriteByte('"')
		case "!!int":
			if _, err := strconv.ParseInt(n.Value, 10, 64); err != nil {
				return fmt.Errorf("line %d: int %q: write it in decimal", n.Line, n.Value)
			}
			b.WriteString(n.Value)
		case "!!bool":
			var v bool
			if err := n.Decode(&v); err != nil {
				return err
			}
			b.WriteString(map[bool]string{true: "true", false: "false"}[v])
		case "!!null":
			b.WriteString("null")
		default:
			return fmt.Errorf("line %d: %s is not supported in a Python-encoded value", n.Line, n.ShortTag())
		}
	default:
		return fmt.Errorf("line %d: unsupported YAML node", n.Line)
	}
	return nil
}
