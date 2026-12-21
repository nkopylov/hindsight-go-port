// Package sessions is engine/sessions: live conversations a client streams in, stored as turns,
// saved into a document, and followed by the memory watcher.
package sessions

import (
	"math"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	MaxMessagesPerAppend = 500
	MaxEventText         = 100_000
)

// Settings is SessionSettings: what a session keeps of its options.
type Settings struct {
	Document        bool
	Thoughts        bool
	DropSavedTurns  bool
	IndexToolOutput bool
	// Tags, Context and Strategy are nil for None.
	Tags     *[]string
	Context  *string
	Strategy *string
	// ObservationScopes is nil, a string or a list of string lists.
	ObservationScopes any
}

// DefaultSettings is SessionSettings().
func DefaultSettings() Settings { return Settings{Document: true, IndexToolOutput: true} }

// Map is the settings as model_dump() orders them.
func (s Settings) Map() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("document", s.Document)
	m.Set("thoughts", s.Thoughts)
	m.Set("drop_saved_turns", s.DropSavedTurns)
	m.Set("index_tool_output", s.IndexToolOutput)
	if s.Tags == nil {
		m.Set("tags", nil)
	} else {
		m.Set("tags", stringsAny(*s.Tags))
	}
	m.Set("context", strOrNil(s.Context))
	m.Set("strategy", strOrNil(s.Strategy))
	m.Set("observation_scopes", s.ObservationScopes)
	return m
}

// JSON is model_dump_json().
func (s Settings) JSON() string { return compactJSON(s.Map()) }

// Response is the settings as the API returns them.
func (s Settings) Response() apiresp.SessionSettings {
	return apiresp.SessionSettings{Document: s.Document, Thoughts: s.Thoughts, DropSavedTurns: s.DropSavedTurns,
		IndexToolOutput: s.IndexToolOutput, Tags: s.Tags, Context: s.Context, Strategy: s.Strategy,
		ObservationScopes: apiresp.Any{V: s.ObservationScopes}}
}

// ParseSettings is SessionSettings.model_validate of a stored value; an empty or missing one is def.
func ParseSettings(v any, def Settings) Settings {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok || m.Len() == 0 {
		return def
	}
	s := DefaultSettings()
	s.applyMap(m)
	return s
}

// applyMap sets the fields m holds with a non-null value, as _settings_of merges options.
func (s *Settings) applyMap(m *pyjson.OrderedMap) {
	for k, v := range m.All() {
		if v == nil {
			continue
		}
		switch k {
		case "document":
			s.Document, _ = v.(bool)
		case "thoughts":
			s.Thoughts, _ = v.(bool)
		case "drop_saved_turns":
			s.DropSavedTurns, _ = v.(bool)
		case "index_tool_output":
			s.IndexToolOutput, _ = v.(bool)
		case "tags":
			l := anyStrings(v)
			s.Tags = &l
		case "context":
			str, _ := v.(string)
			s.Context = &str
		case "strategy":
			str, _ := v.(string)
			s.Strategy = &str
		case "observation_scopes":
			s.ObservationScopes = v
		}
	}
}

// Merge is _settings_of: the options' non-null setting fields over s.
func (s Settings) Merge(opts *pyjson.OrderedMap) Settings {
	if opts == nil {
		return s
	}
	only := pyjson.NewOrderedMap()
	for _, k := range []string{"document", "thoughts", "drop_saved_turns", "index_tool_output", "tags", "context",
		"strategy", "observation_scopes"} {
		if v, ok := opts.Get(k); ok && v != nil {
			only.Set(k, v)
		}
	}
	s.applyMap(only)
	return s
}

// ToolCall is one tool call of an assistant turn; Arguments is a string or an object.
type ToolCall struct {
	ID        string
	Type      string
	Name      string
	Arguments any
}

// Turn is SessionTurn: a user, assistant or tool message as the turn store keeps it.
type Turn struct {
	Seq     int64
	ID      string
	At      time.Time
	Content string
	Role    string
	// Assistant turns.
	ToolCalls []ToolCall
	ModelCall *pyjson.OrderedMap
	// Tool turns.
	ToolCallID string
	IsError    bool
}

func toolCallMap(c ToolCall, dropDefaults bool) *pyjson.OrderedMap {
	fn := pyjson.NewOrderedMap()
	fn.Set("name", c.Name)
	fn.Set("arguments", c.Arguments)
	m := pyjson.NewOrderedMap()
	m.Set("id", c.ID)
	if !dropDefaults || c.Type != "function" {
		m.Set("type", c.Type)
	}
	m.Set("function", fn)
	return m
}

var modelCallFields = []string{"id", "model", "input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens"}

func modelCallResponse(m *pyjson.OrderedMap) *apiresp.ModelCall {
	if m == nil {
		return nil
	}
	out := &apiresp.ModelCall{}
	if s, ok := get(m, "id").(string); ok {
		out.ID = &s
	}
	if s, ok := get(m, "model").(string); ok {
		out.Model = &s
	}
	out.InputTokens = intOf(get(m, "input_tokens"))
	out.OutputTokens = intOf(get(m, "output_tokens"))
	out.CacheReadTokens = intOf(get(m, "cache_read_tokens"))
	out.CacheWriteTokens = intOf(get(m, "cache_write_tokens"))
	return out
}

// Response is the turn as the API returns it (UserTurn, AssistantTurn or ToolTurn).
func (t *Turn) Response() apiresp.Appender {
	at := apiresp.PydanticTime{Time: t.At.UTC()}
	switch t.Role {
	case "assistant":
		calls := make([]apiresp.ToolCall, len(t.ToolCalls))
		for i, c := range t.ToolCalls {
			calls[i] = apiresp.ToolCall{ID: c.ID, Type: c.Type,
				Function: apiresp.ToolCallFunction{Name: c.Name, Arguments: apiresp.Any{V: c.Arguments}}}
		}
		return apiresp.AssistantTurn{Seq: int(t.Seq), ID: t.ID, At: at, Content: t.Content, Role: t.Role,
			ToolCalls: calls, ModelCall: modelCallResponse(t.ModelCall)}
	case "tool":
		return apiresp.ToolTurn{Seq: int(t.Seq), ID: t.ID, At: at, Content: t.Content, Role: t.Role,
			ToolCallID: t.ToolCallID, IsError: t.IsError}
	}
	return apiresp.UserTurn{Seq: int(t.Seq), ID: t.ID, At: at, Content: t.Content, Role: t.Role}
}

// SavedTurn is one line a save writes into the session's document.
type SavedTurn struct {
	Role, Content, Timestamp string
}

func (s SavedTurn) line() string {
	m := pyjson.NewOrderedMap()
	m.Set("role", s.Role)
	m.Set("content", s.Content)
	m.Set("timestamp", s.Timestamp)
	out, _ := pyjson.Dumps(m, pyjson.Options{})
	return out
}

func isoformat(t time.Time) string { return pyfmt.Isoformat(t.UTC()) }

func compactJSON(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		panic(err)
	}
	return s
}

func get(m *pyjson.OrderedMap, k string) any {
	if m == nil {
		return nil
	}
	v, _ := m.Get(k)
	return v
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func stringsAny(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

func anyStrings(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func intOf(v any) int {
	var n int64
	switch x := v.(type) {
	case int64:
		n = x
	case int:
		return x
	case float64:
		n = int64(x)
	default:
		return 0
	}
	if n > math.MaxInt { // 32-bit platforms only
		return math.MaxInt
	}
	if n < math.MinInt {
		return math.MinInt
	}
	return int(n)
}
