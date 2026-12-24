// Package catalog is the MCP tool catalogue: the frozen tools/list of the multi-bank (/mcp/),
// single-bank (/mcp/{bank}/) and knowledge-bank (/mcp/kb/{bank}/) endpoints, the tool sets that
// drive annotations, auditing and allowlists, and the argument structs of every tool.
package catalog

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

//go:generate cp ../../../testdata/mcp/prod/multi-tools-list.wire.json ../../../testdata/mcp/prod/single-tools-list.wire.json ../../../testdata/mcp/prod/kb-tools-list.wire.json golden/

//go:embed golden/*.wire.json
var goldenFS embed.FS

type Mode string

const (
	Multi     Mode = "multi"
	Single    Mode = "single"
	Knowledge Mode = "knowledge"
)

// Tool is one tools/list entry. Raw is the whole object with the golden key order; the other
// fields are views of it, InputSchema and the rest as their original bytes.
type Tool struct {
	Name         string
	Title        string
	Description  string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Annotations  json.RawMessage
	Meta         json.RawMessage
	Raw          json.RawMessage
}

// Options are the server-level settings that change the list: HINDSIGHT_API_MCP_INSTRUCTIONS and
// HINDSIGHT_API_MCP_ENABLED_TOOLS as config parses them (nil = unset).
type Options struct {
	Instructions *string
	EnabledTools *[]string
}

// Names is the registration order of the multi-bank endpoint, which is also the list order.
var Names = []string{
	"retain", "sync_retain", "recall", "reflect", "list_banks", "create_bank",
	"list_mental_models", "search_mental_models", "get_mental_model", "create_mental_model", "update_mental_model",
	"delete_mental_model", "refresh_mental_model", "clear_mental_model",
	"list_directives", "create_directive", "delete_directive",
	"list_memories", "get_memory", "update_memory", "invalidate_memory",
	"list_documents", "get_document", "update_document", "delete_document",
	"list_operations", "get_operation", "cancel_operation", "list_tags",
	"get_bank", "get_bank_stats", "update_bank", "delete_bank", "clear_memories",
	"get_page_tree", "search_pages", "get_page", "create_page_folder", "create_page",
	"update_page_node", "delete_page_node",
	"list_knowledge_banks", "create_knowledge_bank", "get_knowledge_bank", "delete_knowledge_bank",
	"search_knowledge_bank", "ingest_knowledge_text", "list_knowledge_documents", "get_knowledge_document",
	"delete_knowledge_document", "list_knowledge_tags",
	"list_sessions", "search_sessions", "get_session",
}

// KnowledgeTools work on knowledge banks; every other tool works on memory banks.
var KnowledgeTools = set(
	"list_knowledge_banks", "create_knowledge_bank", "get_knowledge_bank", "delete_knowledge_bank",
	"search_knowledge_bank", "ingest_knowledge_text", "list_knowledge_documents", "get_knowledge_document",
	"delete_knowledge_document", "list_knowledge_tags",
)

// SessionTools are hidden while live sessions are off.
var SessionTools = set("list_sessions", "search_sessions", "get_session")

// MultiOnly are the tools an endpoint of one bank does not offer.
var MultiOnly = set("list_banks", "create_bank", "get_bank_stats", "list_knowledge_banks", "create_knowledge_bank")

var ReadOnly = set(
	"recall", "reflect", "list_banks", "get_bank", "get_bank_stats", "list_mental_models",
	"search_mental_models", "get_mental_model", "list_directives", "list_memories", "get_memory", "list_documents",
	"get_document", "list_operations", "get_operation", "list_tags", "get_page_tree",
	"search_pages", "get_page", "list_sessions", "search_sessions", "get_session",
	"list_knowledge_banks", "get_knowledge_bank", "search_knowledge_bank", "list_knowledge_documents",
	"get_knowledge_document", "list_knowledge_tags",
)

var Destructive = set(
	"delete_bank", "clear_memories", "clear_mental_model", "delete_mental_model",
	"delete_directive", "delete_document", "update_document", "invalidate_memory", "delete_page_node",
	"delete_knowledge_bank", "delete_knowledge_document",
)

// Unaudited tools get no audit_log row; every other tool does.
var Unaudited = set(
	"get_bank", "get_bank_stats", "get_document", "get_page_tree", "get_page", "get_memory",
	"get_mental_model", "get_operation", "list_banks", "list_directives", "list_documents",
	"list_memories", "list_mental_models", "search_mental_models", "list_operations", "list_tags", "search_pages",
	"list_sessions", "search_sessions", "get_session",
	"list_knowledge_banks", "get_knowledge_bank", "search_knowledge_bank", "list_knowledge_documents",
	"get_knowledge_document", "list_knowledge_tags",
)

// Renamed maps the old page-tool names to the current ones. Old names are never listed, but they
// can be called and they count in every allowlist.
var Renamed = map[string]string{
	"get_knowledge_base_tree": "get_page_tree",
	"search_knowledge_base":   "search_pages",
	"get_knowledge_page":      "get_page",
	"create_knowledge_folder": "create_page_folder",
	"create_knowledge_page":   "create_page",
	"update_knowledge_node":   "update_page_node",
	"delete_knowledge_node":   "delete_page_node",
}

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

func Canonical(name string) string {
	if n, ok := Renamed[name]; ok {
		return n
	}
	return name
}

func CanonicalSet(names []string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[Canonical(n)] = true
	}
	return m
}

// InSingle reports whether the single-bank endpoint offers the (canonical) tool.
func InSingle(name string) bool { return !MultiOnly[name] && !KnowledgeTools[name] && Known(name) }

var known = set(Names...)

func Known(name string) bool { return known[name] }

var catalogs = map[Mode][]Tool{Multi: load("multi"), Single: load("single"), Knowledge: load("kb")}

func load(mode string) []Tool {
	b, err := goldenFS.ReadFile("golden/" + mode + "-tools-list.wire.json")
	if err != nil {
		panic(err)
	}
	var env struct {
		Result struct {
			Tools []json.RawMessage `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		panic(fmt.Sprintf("catalog: %s: %v", mode, err))
	}
	tools := make([]Tool, len(env.Result.Tools))
	for i, raw := range env.Result.Tools {
		tools[i] = parse(raw)
	}
	return tools
}

func parse(raw json.RawMessage) Tool {
	var f struct {
		Name         string          `json:"name"`
		Title        string          `json:"title"`
		Description  string          `json:"description"`
		InputSchema  json.RawMessage `json:"inputSchema"`
		OutputSchema json.RawMessage `json:"outputSchema"`
		Annotations  json.RawMessage `json:"annotations"`
		Meta         json.RawMessage `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		panic(fmt.Sprintf("catalog: tool: %v", err))
	}
	return Tool{
		Name: f.Name, Title: f.Title, Description: f.Description, InputSchema: f.InputSchema,
		OutputSchema: f.OutputSchema, Annotations: f.Annotations, Meta: f.Meta, Raw: raw,
	}
}

// Tools is the tools/list of an endpoint in list order: the mode's tools, narrowed by the global
// allowlist, with the instructions suffix on the retain and recall descriptions. It is empty when
// the allowlist names none of the mode's tools.
func Tools(mode Mode, o Options) []Tool {
	var allowed map[string]bool
	if o.EnabledTools != nil {
		allowed = CanonicalSet(*o.EnabledTools)
	}
	suffix := InstructionsSuffix(o.Instructions)
	out := []Tool{}
	for _, t := range catalogs[mode] {
		if allowed != nil && !allowed[t.Name] {
			continue
		}
		if suffix != "" && (t.Name == "retain" || t.Name == "recall") {
			t = withDescription(t, t.Description+suffix)
		}
		out = append(out, t)
	}
	return out
}

// All are the canonical names of every tool.
func All() map[string]bool {
	out := map[string]bool{}
	for _, tools := range catalogs {
		for _, t := range tools {
			out[t.Name] = true
		}
	}
	return out
}

// Get is the catalogue entry of a canonical tool name, without instructions.
func Get(mode Mode, name string) (Tool, bool) {
	for _, t := range catalogs[mode] {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

func InstructionsSuffix(instructions *string) string {
	if instructions == nil {
		return ""
	}
	s := pyfmt.Strip(*instructions)
	if s == "" {
		return ""
	}
	return "\n\nAdditional instructions: " + s
}

func encodeString(s string) []byte {
	b, err := pyjson.Dumps(s, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return []byte(b)
}

func withDescription(t Tool, desc string) Tool {
	old := append([]byte(`"description":`), encodeString(t.Description)...)
	i := bytes.Index(t.Raw, old)
	if i < 0 {
		panic("catalog: description of " + t.Name + " not found in its raw object")
	}
	raw := make([]byte, 0, len(t.Raw)+len(desc)-len(t.Description))
	raw = append(raw, t.Raw[:i]...)
	raw = append(raw, `"description":`...)
	raw = append(raw, encodeString(desc)...)
	raw = append(raw, t.Raw[i+len(old):]...)
	t.Raw = raw
	t.Description = desc
	return t
}

// ListResult is the tools/list result object {"tools":[...]} built from the raw tool objects.
func ListResult(tools []Tool) []byte {
	var b bytes.Buffer
	b.WriteString(`{"tools":[`)
	for i, t := range tools {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(t.Raw)
	}
	b.WriteString("]}")
	return b.Bytes()
}
