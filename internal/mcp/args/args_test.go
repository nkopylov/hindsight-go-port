package args

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func dumps(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

type wireCall struct {
	file, note string
	mode       catalog.Mode
	tool       string
	args       json.RawMessage
	isError    bool
	text       string
}

// wireCalls reads the tools/call exchanges of a prod-freeze edge-case file.
func wireCalls(t *testing.T, name string) []wireCall {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "mcp", "kb-off", "edge-cases", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []wireCall
	var cur *wireCall
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "=== request"):
			cur = &wireCall{file: name, note: line}
		case cur == nil:
		case strings.HasPrefix(line, "POST /mcp/"):
			cur.mode = catalog.Multi
			if strings.Trim(strings.TrimPrefix(line, "POST /mcp/"), "/") != "" {
				cur.mode = catalog.Single
			}
		case strings.HasPrefix(line, `{"jsonrpc"`):
			var req struct {
				Method string
				Params struct {
					Name      string
					Arguments json.RawMessage
				}
			}
			if json.Unmarshal([]byte(line), &req) == nil && req.Method == "tools/call" {
				cur.tool, cur.args = catalog.Canonical(req.Params.Name), req.Params.Arguments
			}
		case strings.HasPrefix(line, "data: ") && cur.tool != "":
			var resp struct {
				Result struct {
					Content []struct{ Text string }
					IsError bool
				}
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &resp) == nil && len(resp.Result.Content) > 0 {
				cur.isError, cur.text = resp.Result.IsError, resp.Result.Content[0].Text
				out = append(out, *cur)
			}
			cur = nil
		}
	}
	return out
}

// TestWireCorpus decodes every argument object of the validation, coercion and tool-error cases:
// a call the reference refused before the tool body (isError) is refused, every other is accepted.
func TestWireCorpus(t *testing.T) {
	n := 0
	for _, f := range []string{"13-validation.wire", "14-coercion.wire", "15-tool-errors.wire"} {
		for _, c := range wireCalls(t, f) {
			if strings.HasPrefix(c.text, "Unknown tool:") {
				continue
			}
			n++
			raw := c.args
			if len(raw) == 0 {
				raw = json.RawMessage("{}")
			}
			_, err := Decode(c.mode, c.tool, raw)
			if (err != nil) != c.isError {
				t.Errorf("%s %s: reference isError=%v (%.120q), go err=%v", c.file, c.note, c.isError, c.text, err)
			}
		}
	}
	if n < 150 {
		t.Fatalf("only %d calls read", n)
	}
}

func TestDecodeValues(t *testing.T) {
	a, err := DecodeAs[catalog.ListTagsArgs](catalog.Multi, "list_tags", json.RawMessage(`{"limit":"5000","offset":" 3 ","explanation":"x"}`))
	if err != nil || a.Limit != 1000 || a.Offset != 3 || a.Q != nil || a.BankID != nil {
		t.Fatalf("%+v %v", a, err)
	}
	ops, err := DecodeAs[catalog.ListOperationsArgs](catalog.Single, "list_operations", json.RawMessage(`{"limit":500,"exclude_parents":"on","bank_id":"dropped"}`))
	if err != nil || ops.Limit != 100 || !ops.ExcludeParents || ops.BankID != nil {
		t.Fatalf("%+v %v", ops, err)
	}
	r, err := DecodeAs[catalog.RetainArgs](catalog.Multi, "retain", json.RawMessage(`{"content":"c","tags":"[]","metadata":"{\"k\":\"v\"}"}`))
	if err != nil || r.Context != "general" || r.Tags == nil || len(r.Tags) != 0 || dumps(r.Metadata) != `{"k": "v"}` {
		t.Fatalf("%+v %v", r, err)
	}
	m, err := DecodeAs[catalog.CreateMentalModelArgs](catalog.Multi, "create_mental_model",
		json.RawMessage(`{"name":"n","source_query":"q","trigger":{"refresh_cron":"  ","budget":"high","tag_groups":[{"filters":[{"tags":["a"],"resolve":"fuzzy"}]}]}}`))
	if err != nil || m.MaxTokens != 2048 || m.Trigger.RefreshCron != nil || *m.Trigger.Budget != "high" ||
		strings.Join(m.Trigger.Set, ",") != "refresh_cron,tag_groups,budget" || dumps(m.Trigger.TagGroups[0]) != `{"and": [{"tags": ["a"], "resolve": "fuzzy"}]}` {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := Decode(catalog.Multi, "create_mental_model", json.RawMessage(`{"name":"n","source_query":"q","trigger":"{\"mode\":\"full\"}"}`)); err == nil {
		t.Fatal("a trigger sent as a JSON string must be refused (the reference does not parse it)")
	}
}

func TestDecodeErrors(t *testing.T) {
	for _, c := range []struct {
		tool, args, want string
	}{
		{"get_memory", `{}`, "1 validation error for call[get_memory]\nmemory_id\n  Missing required argument"},
		{"list_tags", `{"limit":-1}`, "1 validation error for call[list_tags]\nlimit\n  Input should be greater than or equal to 0"},
		{"retain", `{"content":"c","metadata":{"k":1}}`, "1 validation error for call[retain]\nmetadata.k\n  Input should be a valid string"},
		{"list_memories", `{"tags_match":"bogus"}`, "1 validation error for call[list_memories]\ntags_match\n  Input should be 'any', 'all', 'any_strict', 'all_strict' or 'exact'"},
		{"update_page_node", `{"node_id":"n","trigger":{"mode":"full","x":1}}`, "1 validation error for call[update_page_node]\ntrigger.x\n  Extra inputs are not permitted"},
		{"list_tags", `{"offset":"99999999999999999999"}`, "1 validation error for call[list_tags]\noffset\n  Input is outside the port's 64-bit integer range (P5-DV-12)"},
		{"list_tags", `[]`, "1 validation error for call[list_tags]\n  arguments must be a JSON object"},
	} {
		_, err := Decode(catalog.Multi, c.tool, json.RawMessage(c.args))
		if err == nil || err.Error() != c.want {
			t.Errorf("%s %s:\ngot  %v\nwant %s", c.tool, c.args, err, c.want)
		}
	}
	if _, err := Decode(catalog.Single, "list_banks", json.RawMessage(`{}`)); err == nil || strings.Contains(err.Error(), "validation") {
		t.Fatalf("multi-only tool on single: %v", err)
	}
}

// TestEveryToolDecodes decodes each tool of both endpoints with only its required arguments.
func TestEveryToolDecodes(t *testing.T) {
	for k, d := range decoders() {
		args := map[string]string{}
		for _, p := range d.params {
			if p.required {
				args[p.name] = "x"
			}
		}
		b, _ := json.Marshal(args)
		if _, err := Decode(k.mode, k.tool, b); err != nil {
			t.Errorf("%s %s: %v", k.mode, k.tool, err)
		}
	}
	if len(decoders()) != 54+41+8 {
		t.Fatalf("%d decoders, want 103", len(decoders()))
	}
}

// TestObservationScopesDecode is the argument side of TestRetainObservationScopes and the
// update_document tests: a mode name or a list of tag lists, also sent as a JSON string; an
// unknown mode is refused.
func TestObservationScopesDecode(t *testing.T) {
	for _, mode := range []catalog.Mode{catalog.Multi, catalog.Single} {
		for _, tool := range []string{"retain", "sync_retain"} {
			for raw, want := range map[string]string{
				`{"content":"x","observation_scopes":"shared"}`:             `"shared"`,
				`{"content":"x","observation_scopes":[["project:orchid"]]}`: `[["project:orchid"]]`,
				`{"content":"x","observation_scopes":"[[\"a\",\"b\"],[]]"}`: `[["a", "b"], []]`,
				`{"content":"x","observation_scopes":null}`:                 `null`,
				`{"content":"x"}`: `null`,
			} {
				v, err := Decode(mode, tool, json.RawMessage(raw))
				if err != nil {
					t.Fatalf("%s %s %s: %v", mode, tool, raw, err)
				}
				var got any
				switch a := v.(type) {
				case *catalog.RetainArgs:
					got = a.ObservationScopes
				case *catalog.SyncRetainArgs:
					got = a.ObservationScopes
				}
				if l, ok := got.([][]string); ok {
					out := make([]any, len(l))
					for i, s := range l {
						out[i] = strListAny(s)
					}
					got = out
				}
				if g := dumps(got); g != want {
					t.Errorf("%s %s %s: %s, want %s", mode, tool, raw, g, want)
				}
			}
			for _, raw := range []string{
				`{"content":"x","observation_scopes":"everything"}`,
				`{"content":"x","observation_scopes":[["a", 1]]}`,
				`{"content":"x","observation_scopes":["a"]}`,
				`{"content":"x","observation_scopes":5}`,
			} {
				if _, err := Decode(mode, tool, json.RawMessage(raw)); err == nil {
					t.Errorf("%s %s %s: accepted", mode, tool, raw)
				}
			}
		}
		a, err := DecodeAs[catalog.UpdateDocumentArgs](mode, "update_document", json.RawMessage(`{"document_id":"d","tags":[]}`))
		if err != nil {
			t.Fatal(err)
		}
		if a.Tags == nil || len(a.Tags) != 0 || a.AddTags != nil || a.RemoveTags != nil || a.ObservationScopes != nil {
			t.Errorf("%s update_document: %+v", mode, a)
		}
	}
}

func strListAny(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}
