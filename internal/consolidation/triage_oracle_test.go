//go:build oracle

package consolidation

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/decision/decisiontest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
)

// The questions, the verdicts and the actions they become equal the original's.
func TestOracleTriage(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	e := &decisiontest.Endpoint{}
	srv := httptest.NewServer(e)
	defer srv.Close()
	seen := map[string]int{}
	when := func() (*time.Time, any) {
		if r.IntN(4) == 0 {
			return nil, nil
		}
		d := time.Date(2026, 5, 1+r.IntN(5), r.IntN(24), 0, 0, r.IntN(2)*1000, time.UTC)
		return &d, d.Format("2006-01-02T15:04:05.999999+00:00")
	}
	for i := range oracletest.Cases(t) {
		model := "jev-" + strconv.Itoa(i)
		script := decisiontest.Script{}
		if r.IntN(6) == 0 {
			script = decisiontest.Script{Fail: 1, Status: 400}
		}
		var memories []Memory
		var recalls []*pipeline.Result
		var pyMemories, pyCandidates []any
		var observations []string
		text := map[string]string{}
		for m := range 1 + r.IntN(4) {
			mem := Memory{ID: "f" + strconv.Itoa(m), Text: decisiontest.Text(r, 1+r.IntN(6)) + []string{"", " | When: May", " | a | b"}[r.IntN(3)]}
			var start, end, mentioned any
			mem.OccurredStart, start = when()
			mem.OccurredEnd, end = when()
			mem.MentionedAt, mentioned = when()
			memories = append(memories, mem)
			pyMemories = append(pyMemories, map[string]any{"id": mem.ID, "text": mem.Text, "occurred_start": start, "occurred_end": end, "mentioned_at": mentioned})
			res, py := &pipeline.Result{}, []any{}
			for c := range []int{0, 1, 1, 2, 3, 12}[r.IntN(6)] {
				rr := &recall.RetrievalResult{ID: "o" + strconv.Itoa(m) + strconv.Itoa(c), Text: decisiontest.Text(r, 1+r.IntN(6))}
				rr.OccurredStart, start = when()
				rr.OccurredEnd, end = when()
				rr.MentionedAt, mentioned = when()
				observations, text[rr.ID] = append(observations, rr.ID), rr.Text
				res.Facts = append(res.Facts, pipeline.Fact{RetrievalResult: rr})
				py = append(py, map[string]any{"id": rr.ID, "text": rr.Text, "occurred_start": start, "occurred_end": end, "mentioned_at": mentioned})
			}
			recalls, pyCandidates = append(recalls, res), append(pyCandidates, py)
		}
		llm := &BatchLLMResult{}
		updates, deletes := []any{}, []any{}
		for _, o := range observations {
			switch r.IntN(4) {
			case 0:
				llm.Updates = append(llm.Updates, &core.UpdateAction{ObservationID: o, Text: "new", Reason: "r", SourceFactIDs: []string{"x"}})
				updates = append(updates, map[string]any{"observation_id": o, "text": "new", "reason": "r", "source_fact_ids": []string{"x"}})
			case 1:
				d := core.DeleteAction{ObservationID: o, Reason: "r"}
				var into any
				if r.IntN(2) == 0 {
					d.MergedInto = &observations[r.IntN(len(observations))]
					into = *d.MergedInto
				}
				llm.Deletes = append(llm.Deletes, d)
				deletes = append(deletes, map[string]any{"observation_id": o, "merged_into": into, "reason": "r"})
			}
		}
		mission := []string{"", "Keep all."}[r.IntN(2)]

		e.Start(model, script)
		raw, err := pool.Call(context.Background(), "decision.run", map[string]any{"provider": "typesafe", "model": model, "url": srv.URL, "retries": 0,
			"op": "triage", "memories": pyMemories, "candidates": pyCandidates, "mission": mission, "updates": updates, "deletes": deletes})
		if err != nil {
			t.Fatal(err)
		}
		var py struct{ Results []struct{ Value, Error any } }
		if err := json.Unmarshal(raw, &py); err != nil {
			t.Fatal(err)
		}
		pySeen := e.Seen()

		e.Start(model, script)
		dm, err := decision.New(&config.StaticConfig{TokenizerEncoding: "o200k_base"}, &config.DecisionModel{Provider: "typesafe", APIKey: "key", Model: model, BaseURL: srv.URL, Timeout: 20, MaxConcurrent: 4})
		if err != nil {
			t.Fatal(err)
		}
		found, err := triage(context.Background(), dm, memories, recalls, mission != "")
		if err != nil {
			t.Fatal(err)
		}
		found.addTo(llm, text)
		restates, chatter, acts := []any{}, []any{}, []any{}
		for _, s := range found.Restates {
			restates = append(restates, []any{s.FactID, s.ObservationID})
			seen["restates"]++
		}
		for _, m := range memories {
			if found.Chatter[m.ID] {
				chatter = append(chatter, m.ID)
				seen["chatter"]++
			}
		}
		for _, u := range llm.Updates {
			var ids []any
			for _, id := range u.SourceFactIDs {
				ids = append(ids, id)
			}
			acts = append(acts, []any{u.ObservationID, u.Text, ids, u.Reason})
		}
		got := map[string]any{"restates": restates, "chatter": chatter, "updates": acts}
		if len(py.Results) != 1 || !reflect.DeepEqual(py.Results[0].Value, any(got)) || !slices.Equal(pySeen, e.Seen()) {
			t.Fatalf("case %d\npython %v\ngo     %v\nrequests\n%q\n%q", i, py.Results, got, pySeen, e.Seen())
		}
	}
	t.Logf("%v", seen)
}
