//go:build integration

package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

// A queued append that runs again must not append its text a second time (upstream babef1f73,
// test_append_retry_applies_once.py, Postgres cases).

const retryDoc = "conversation"

func retryTurn(n int) map[string]any {
	var said []string
	for k := range 8 {
		said = append(said, fmt.Sprintf("Turn %d fact %d: bed %d gets watered on day %d.", n, k, n, k))
	}
	return map[string]any{"role": "user", "content": strings.Join(said, " "), "source_message_id": fmt.Sprintf("m%d", n)}
}

func retryTurns(ns ...int) []map[string]any {
	out := []map[string]any{}
	for _, n := range ns {
		out = append(out, retryTurn(n))
	}
	return out
}

func turnRange(lo, hi int) []int {
	var out []int
	for n := lo; n < hi; n++ {
		out = append(out, n)
	}
	return out
}

// queuedAppend is one queued append operation: its row and the item the worker hands the entry.
type queuedAppend struct {
	op   string
	item pipeline.Item
}

func (a *appendEnv) queueAppend(bankID string, turns []map[string]any) queuedAppend {
	a.t.Helper()
	b, err := json.Marshal(turns)
	if err != nil {
		a.t.Fatal(err)
	}
	op := ids.NewUUID().String()
	a.exec(`INSERT INTO @banks (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, bankID)
	a.exec(`INSERT INTO @async_operations (operation_id, bank_id, operation_type, status, task_payload)
		VALUES ($1, $2, 'retain', 'processing', '{}'::jsonb)`, op, bankID)
	return queuedAppend{op: op, item: item("content", string(b), "document_id", retryDoc, "update_mode", "append")}
}

// run is the worker's batch retain of these queued appends folded into the first one.
func (a *appendEnv) run(bankID string, q ...queuedAppend) error {
	var items []pipeline.Item
	var members []string
	for _, x := range q {
		it := pyjson.NewOrderedMap()
		for k, v := range x.item.All() {
			it.Set(k, v)
		}
		it.Set("append_operation_id", x.op)
		items = append(items, it)
		members = append(members, x.op)
	}
	if len(q) == 1 {
		members = nil
	}
	_, err := a.entry.RetainBatchAsync(context.Background(), entry.Request{BankID: bankID, Items: items,
		RC: &engine.RequestContext{Internal: true}, OperationID: q[0].op, FoldMembers: members})
	return err
}

func (a *appendEnv) mustRun(bankID string, q ...queuedAppend) {
	a.t.Helper()
	if err := a.run(bankID, q...); err != nil {
		a.t.Fatal(err)
	}
}

func (a *appendEnv) messages(bankID string) []string {
	a.t.Helper()
	var turns []map[string]any
	if err := json.Unmarshal([]byte(a.originalText(bankID, retryDoc)), &turns); err != nil {
		a.t.Fatal(err)
	}
	out := []string{}
	for _, t := range turns {
		out = append(out, t["source_message_id"].(string))
	}
	return out
}

func (a *appendEnv) turnFacts(bankID string) []string {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), "SELECT text FROM "+appendSchema+".memory_units WHERE bank_id = $1 AND document_id = $2 AND text LIKE 'Turn %'",
		bankID, retryDoc)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

func messageIDs(ns ...int) []string {
	out := []string{}
	for _, n := range ns {
		out = append(out, fmt.Sprintf("m%d", n))
	}
	return out
}

func (a *appendEnv) wantEveryTurnOnce(bankID string, ns []int) {
	a.t.Helper()
	facts := a.turnFacts(bankID)
	if len(slices.Compact(slices.Clone(facts))) != len(facts) {
		a.t.Fatalf("duplicate facts: %v", facts)
	}
	for _, n := range ns {
		if !slices.ContainsFunc(facts, func(f string) bool { return strings.Contains(f, fmt.Sprintf("Turn %d ", n)) }) {
			a.t.Fatalf("turn %d was never extracted", n)
		}
	}
}

// failingLLM answers like the mock until fail says the call must fail.
type failingLLM struct {
	*mock.LLM
	fail func(p llm.CallParams) (llm.Result, error, bool)
}

func (f *failingLLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	if r, err, done := f.fail(p); done {
		return r, err
	}
	return f.LLM.Call(ctx, p)
}

func promptHas(p llm.CallParams, s string) bool {
	for _, m := range p.Messages {
		if strings.Contains(m.Content, s) {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, what string, check func() bool) {
	t.Helper()
	for range 200 {
		if check() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestAppendRetryAppliesOnceUpstream(t *testing.T) {
	env := []string{"HINDSIGHT_API_RETAIN_CHUNK_SIZE=600", "HINDSIGHT_API_RETAIN_STRUCTURED_CHUNK_SIZE=600",
		"HINDSIGHT_API_RETAIN_CHUNK_BATCH_SIZE=1"}
	a := openAppendEnv(t, env...)
	seed := func(bankID string, stored int) {
		if stored > 0 {
			a.mustRun(bankID, a.queueAppend(bankID, retryTurns(turnRange(0, stored)...)))
		}
	}

	for _, stored := range []int{0, 1, 6} {
		t.Run(fmt.Sprintf("test_an_append_run_again_after_it_was_written_changes_nothing/%d", stored), func(t *testing.T) {
			bankID := a.bank(fmt.Sprintf("append-retry-written-%d", stored))
			seed(bankID, stored)
			task := a.queueAppend(bankID, retryTurns(90))
			a.mustRun(bankID, task)
			want := append(messageIDs(turnRange(0, stored)...), "m90")
			if got := a.messages(bankID); !slices.Equal(got, want) {
				t.Fatalf("messages %v, want %v", got, want)
			}
			facts := a.turnFacts(bankID)
			a.mustRun(bankID, task)
			if got := a.messages(bankID); !slices.Equal(got, want) {
				t.Fatalf("after the re-run: messages %v, want %v", got, want)
			}
			if got := a.turnFacts(bankID); !slices.Equal(got, facts) {
				t.Fatalf("after the re-run: facts changed\n got %v\nwant %v", got, facts)
			}
		})
	}

	for _, stored := range []int{0, 6} {
		t.Run(fmt.Sprintf("test_an_append_that_failed_halfway_is_finished_not_repeated/%d", stored), func(t *testing.T) {
			bankID := a.bank(fmt.Sprintf("append-retry-halfway-%d", stored))
			seed(bankID, stored)
			appended := turnRange(90, 96)
			task := a.queueAppend(bankID, retryTurns(appended...))
			m := a.mock()
			a.rt.LLM.Impl = &failingLLM{LLM: m, fail: func(p llm.CallParams) (llm.Result, error, bool) {
				if p.Scope == "retain_extract_facts" && promptHas(p, "Turn 95 fact 1") {
					waitFor(t, "the first batch's commit", func() bool {
						return slices.ContainsFunc(a.turnFacts(bankID), func(f string) bool { return strings.Contains(f, "Turn 90 ") })
					})
					return llm.Result{}, errors.New("provider returned 503"), true
				}
				return llm.Result{}, nil, false
			}}
			err := a.run(bankID, task)
			a.rt.LLM.Impl = m
			if err == nil || !strings.Contains(err.Error(), "503") {
				t.Fatalf("first run: %v, want the 503", err)
			}
			a.mustRun(bankID, task)
			want := messageIDs(append(turnRange(0, stored), appended...)...)
			if got := a.messages(bankID); !slices.Equal(got, want) {
				t.Fatalf("messages %v, want %v", got, want)
			}
			a.wantEveryTurnOnce(bankID, appended)
		})
	}

	t.Run("test_an_append_whose_first_batch_had_no_facts_is_not_repeated", func(t *testing.T) {
		bankID := a.bank("append-retry-nofacts")
		appended := turnRange(90, 96)
		task := a.queueAppend(bankID, retryTurns(appended...))
		m := a.mock()
		a.rt.LLM.Impl = &failingLLM{LLM: m, fail: func(p llm.CallParams) (llm.Result, error, bool) {
			if promptHas(p, "Turn 95 fact 1") {
				waitFor(t, "the first batch's commit", func() bool { return a.originalTextOrEmpty(bankID, retryDoc) != "" })
				return llm.Result{}, errors.New("provider returned 503"), true
			}
			facts := pyjson.NewOrderedMap()
			facts.Set("facts", []any{})
			return llm.Result{Content: facts, Usage: llm.TokenUsage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2}}, nil, true
		}}
		err := a.run(bankID, task)
		a.rt.LLM.Impl = m
		if err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("first run: %v, want the 503", err)
		}
		want := messageIDs(appended...)
		if got := a.messages(bankID); !slices.Equal(got, want) {
			t.Fatalf("fixture precondition: messages %v", got)
		}
		a.mustRun(bankID, task)
		if got := a.messages(bankID); !slices.Equal(got, want) {
			t.Fatalf("messages %v, want %v", got, want)
		}
	})

	t.Run("test_folded_appends_run_again_in_another_fold_are_applied_once", func(t *testing.T) {
		bankID := a.bank("append-retry-fold")
		first, second, third, later := a.queueAppend(bankID, retryTurns(90)), a.queueAppend(bankID, retryTurns(91)),
			a.queueAppend(bankID, retryTurns(92)), a.queueAppend(bankID, retryTurns(93))
		a.mustRun(bankID, first, second, third)
		if got := a.messages(bankID); !slices.Equal(got, messageIDs(90, 91, 92)) {
			t.Fatalf("messages %v", got)
		}
		a.mustRun(bankID, first, second)
		a.mustRun(bankID, third, later)
		if got := a.messages(bankID); !slices.Equal(got, messageIDs(90, 91, 92, 93)) {
			t.Fatalf("messages %v", got)
		}
		a.wantEveryTurnOnce(bankID, []int{90, 91, 92, 93})
	})

	t.Run("test_two_appends_of_the_same_text_are_both_kept", func(t *testing.T) {
		bankID := a.bank("append-retry-twice")
		for range 2 {
			a.mustRun(bankID, a.queueAppend(bankID, retryTurns(90)))
		}
		if got := a.messages(bankID); !slices.Equal(got, messageIDs(90, 90)) {
			t.Fatalf("messages %v", got)
		}
	})
}

func TestOversizedAppendRetryUpstream(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_CHUNK_SIZE=600", "HINDSIGHT_API_RETAIN_STRUCTURED_CHUNK_SIZE=600",
		"HINDSIGHT_API_RETAIN_CHUNK_BATCH_SIZE=1", "HINDSIGHT_API_RETAIN_BATCH_TOKENS=300")
	for _, stored := range []int{0, 6} {
		t.Run(fmt.Sprintf("test_an_oversized_append_run_again_is_not_repeated/%d", stored), func(t *testing.T) {
			bankID := a.bank(fmt.Sprintf("append-retry-oversized-%d", stored))
			for n := range stored {
				a.mustRun(bankID, a.queueAppend(bankID, retryTurns(n)))
			}
			appended := turnRange(90, 96)
			task := a.queueAppend(bankID, retryTurns(appended...))
			a.mustRun(bankID, task)
			want := messageIDs(append(turnRange(0, stored), appended...)...)
			if got := a.messages(bankID); !slices.Equal(got, want) {
				t.Fatalf("messages %v, want %v", got, want)
			}
			a.mustRun(bankID, task)
			if got := a.messages(bankID); !slices.Equal(got, want) {
				t.Fatalf("after the re-run: messages %v, want %v", got, want)
			}
			a.wantEveryTurnOnce(bankID, appended)
		})
	}
}

func (a *appendEnv) originalTextOrEmpty(bankID, documentID string) string {
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		return ""
	}
	defer c.Release()
	var text *string
	if err := c.QueryRow(context.Background(), "SELECT original_text FROM "+appendSchema+".documents WHERE bank_id = $1 AND id = $2",
		bankID, documentID).Scan(&text); err != nil || text == nil {
		return ""
	}
	return *text
}
