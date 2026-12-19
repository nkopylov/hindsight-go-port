package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Ports of the tests of tests/test_mcp_tools.py that P5.26/P5.27 left: request-context
// propagation, the single result of a bank-id tool, recall's compact text and the knowledge-bank
// refusal of _resolve_bank.

// rcEngine records the request context the tools hand to the engine.
type rcEngine struct {
	*echoEngine
	got []*engine.RequestContext
}

func (e *rcEngine) ListMentalModels(ctx context.Context, rc *engine.RequestContext, bankID string, tagList []string, limit, offset int) (*ItemPage, error) {
	e.got = append(e.got, rc)
	return e.echoEngine.ListMentalModels(ctx, rc, bankID, tagList, limit, offset)
}

func (e *rcEngine) CreateMentalModel(ctx context.Context, rc *engine.RequestContext, p *MentalModelCreate) (*pyjson.OrderedMap, error) {
	e.got = append(e.got, rc)
	return e.echoEngine.CreateMentalModel(ctx, rc, p)
}

func (e *rcEngine) ListPageNodes(ctx context.Context, rc *engine.RequestContext, bankID string) ([]*pyjson.OrderedMap, error) {
	e.got = append(e.got, rc)
	return e.echoEngine.ListPageNodes(ctx, rc, bankID)
}

// recallGolden is RecallResult(results=[three MemoryFacts]).model_dump_json() on the prod freeze.
const recallGolden = `{"results":[{"id":"fact-0","text":"fact number 0","fact_type":"world","entities":null,"context":null,"occurred_start":null,"occurred_end":null,"mentioned_at":"2026-09-28T00:00:00+00:00","document_id":null,"metadata":null,"chunk_id":null,"tags":["project:x","research"],"source_fact_ids":null,"scores":null},{"id":"fact-1","text":"fact number 1","fact_type":"world","entities":null,"context":null,"occurred_start":null,"occurred_end":null,"mentioned_at":"2026-09-28T00:00:00+00:00","document_id":null,"metadata":null,"chunk_id":null,"tags":["project:x","research"],"source_fact_ids":null,"scores":null},{"id":"fact-2","text":"fact number 2","fact_type":"world","entities":null,"context":null,"occurred_start":null,"occurred_end":null,"mentioned_at":"2026-09-28T00:00:00+00:00","document_id":null,"metadata":null,"chunk_id":null,"tags":["project:x","research"],"source_fact_ids":null,"scores":null}],"trace":null,"entities":null,"chunks":null,"source_facts":null,"source_facts_truncated":null,"documents":null}`

func TestPortedRequestContext(t *testing.T) {
	key := "test-api-key"
	for _, tc := range []struct{ name, tool, args string }{
		{"test_list_mental_models_propagates_request_context", "list_mental_models", `{}`},
		{"test_create_mental_model_propagates_request_context", "create_mental_model", `{"name":"Test","source_query":"query"}`},
		{"pages/test_request_context_is_propagated", "get_page_tree", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &rcEngine{echoEngine: mmFixture()}
			_, err := quiet(e).Call(context.Background(), &server.Call{Endpoint: server.Multi, Bank: "test-bank", Tool: tc.tool,
				CalledAs: tc.tool, Arguments: json.RawMessage(tc.args), RC: &engine.RequestContext{APIKey: &key}})
			if err != nil {
				t.Fatal(err)
			}
			if len(e.got) != 1 || e.got[0] == nil || e.got[0].APIKey == nil || *e.got[0].APIKey != key {
				t.Errorf("request contexts %+v", e.got)
			}
		})
	}
}

func TestPortedResultShape(t *testing.T) {
	t.Run("test_multi_bank_tool_result_is_sent_once", func(t *testing.T) {
		r := runTool(t, mmFixture(), true, "list_mental_models", `{"bank_id":"test-bank"}`)
		if r.Structured != nil {
			t.Errorf("structuredContent %s", r.Structured)
		}
		contains(t, r, `"mm-1"`)
	})
	t.Run("test_bank_id_recall_returns_compact_json", func(t *testing.T) {
		dump, err := pyjson.LoadsString(recallGolden)
		if err != nil {
			t.Fatal(err)
		}
		e := newFixture()
		e.results["recall_async"] = dump
		want := strings.ReplaceAll(recallGolden, `"context":null,`, "")
		want = strings.ReplaceAll(want, `"scores":null}`, `"scores":null,"context_ref":null}`)
		want = strings.TrimSuffix(want, "}") + `,"contexts":{}}`
		if r := runTool(t, e, true, "recall", `{"query":"test"}`); r.Text != want {
			t.Errorf("text\n got %s\nwant %s", r.Text, want)
		}
	})
}

func TestPortedKnowledgeBankRefusal(t *testing.T) {
	t.Run("test_every_tool_bank_refuses_a_knowledge_bank", func(t *testing.T) {
		e := newFixture()
		e.results["refuse_knowledge_bank"] = func(bank string) error {
			if bank == "kb" {
				return errors.New("'kb' is a knowledge bank")
			}
			return nil
		}
		x := &call{Tools: quiet(e), c: &server.Call{Endpoint: server.Multi, Bank: "kb", RC: &engine.RequestContext{}}, multi: true}
		kb, other := "kb", "memory-bank"
		for _, explicit := range []*string{nil, &kb} {
			if _, _, err := x.resolveBank(context.Background(), explicit); err == nil {
				t.Errorf("explicit %v: knowledge bank accepted", explicit)
			}
		}
		if bank, ok, err := x.resolveBank(context.Background(), &other); err != nil || !ok || bank != other {
			t.Errorf("memory bank: %q %v %v", bank, ok, err)
		}
	})
}
