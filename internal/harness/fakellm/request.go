package fakellm

import (
	"encoding/json"
	"strings"
)

type chatRequest struct {
	Model          string          `json:"model"`
	Messages       []chatMessage   `json:"messages"`
	ResponseFormat *responseFormat `json:"response_format"`
	Tools          json.RawMessage `json:"tools"`
}

type responseFormat struct {
	Type       string `json:"type"`
	JSONSchema struct {
		Name   string          `json:"name"`
		Schema json.RawMessage `json:"schema"`
	} `json:"json_schema"`
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// text is the message content: a string, or the text parts of a content list joined by "\n".
func (m chatMessage) text() string {
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(m.Content, &parts) == nil {
		var texts []string
		for _, p := range parts {
			if p.Type == "text" {
				texts = append(texts, p.Text)
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}

func (r *chatRequest) role(role string) []string {
	var out []string
	for _, m := range r.Messages {
		if m.Role == role {
			out = append(out, m.text())
		}
	}
	return out
}

func (r *chatRequest) first(role string) string {
	if xs := r.role(role); len(xs) > 0 {
		return xs[0]
	}
	return ""
}

// reask reports a conversation that already holds an assistant turn (a re-ask after a bad reply).
func (r *chatRequest) reask() bool { return len(r.role("assistant")) > 0 }

// kind is the recognised request type.
type kind string

const (
	kindExtract     kind = "retain_extract"
	kindConsolidate kind = "consolidation"
	kindDedup       kind = "consolidation_dedup"
	kindSplit       kind = "retain_scan_split"
	kindRelate      kind = "retain_scan_relate"
	kindSchema      kind = "schema_minimal"
	kindJSON        kind = "json_object"
	kindText        kind = "text"
)

// classify recognises the request from its response schema (soft or strict) and system prompt.
func classify(r *chatRequest) (kind, schema) {
	s, ok := extractSchema(r)
	if !ok {
		if r.ResponseFormat != nil && r.ResponseFormat.Type == "json_object" {
			return kindJSON, schema{}
		}
		return kindText, schema{}
	}
	facts := s.prop("facts")
	item := facts.items()
	switch {
	case item.node != nil && has(getObj(item.node, "properties"), "fact_id"):
		return kindConsolidate, s
	case item.node != nil && (has(getObj(item.node, "properties"), "fact_type") || has(getObj(item.node, "properties"), "what")):
		return kindExtract, s
	case s.prop("action").node != nil && s.prop("action").fits("merge"):
		return kindDedup, s
	case s.prop("starts").node != nil:
		return kindSplit, s
	case s.prop("turns").node != nil:
		return kindRelate, s
	}
	return kindSchema, s
}
