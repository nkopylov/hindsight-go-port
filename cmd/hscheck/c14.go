package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"
)

// C14 (15 Q, 01 §5): status codes the Hermes plugin relies on (its comments say 404 and 409):
// recall on a bank that was never written; one operation_id in two banks.

const c14Op = "5d0c4a52-6c3e-4f0e-9a51-1c2b3d4e5f60"

type c14Details struct {
	Profile   string               `json:"profile"`
	Exchanges map[string]*exchange `json:"exchanges"`
	// banks listed after the steps; whether the recall created "never-written"
	BanksAfter []string `json:"banks_after"`
	Want       map[string]int
}

func c14(ctx context.Context, e *env) (*result, error) {
	l, err := startLive(ctx, e, "exact-mock", nil, "")
	if err != nil {
		return nil, err
	}
	defer l.close()
	l.cap.setPhase("checks")
	retain := `{"items":[{"content":"Dana booked a train to Hamburg for Friday.","event_date":"2026-02-28T09:00:00+01:00",` +
		`"observation_scopes":"shared"}],"async":true,"document_id":"c14-doc","operation_id":"` + c14Op + `"}`
	steps := []struct{ name, method, path, body string }{
		{"recall_never_written", http.MethodPost, "/v1/default/banks/never-written/memories/recall",
			`{"query":"Where is Dana going?","budget":"mid","max_tokens":4096,"trace":false,` +
				`"include":{"entities":null,"chunks":null,"source_facts":null},"types":["observation","world"],"tags_match":"any"}`},
		{"operation_never_written", http.MethodGet, "/v1/default/banks/never-written/operations/" + c14Op, ""},
		{"retain_bank_a", http.MethodPost, "/v1/default/banks/c14-a/memories", retain},
		{"retain_bank_a_again", http.MethodPost, "/v1/default/banks/c14-a/memories", retain},
		{"retain_bank_b_same_op", http.MethodPost, "/v1/default/banks/c14-b/memories", retain},
		{"operation_bank_a", http.MethodGet, "/v1/default/banks/c14-a/operations/" + c14Op, ""},
		{"operation_bank_b", http.MethodGet, "/v1/default/banks/c14-b/operations/" + c14Op, ""},
		{"list_banks", http.MethodGet, "/v1/default/banks", ""},
	}
	d := c14Details{Profile: "exact-mock", Exchanges: map[string]*exchange{},
		Want: map[string]int{"recall_never_written": 404, "retain_bank_b_same_op": 409}}
	for _, s := range steps {
		x, err := l.call(ctx, s.method, s.path, s.body)
		if err != nil {
			return nil, err
		}
		d.Exchanges[s.name] = x
		if s.method == http.MethodPost && x.Status/100 == 2 {
			if err := l.waitQuiet(ctx, 5*time.Minute); err != nil {
				return nil, err
			}
		}
	}
	var banks struct {
		Banks []struct {
			BankID string `json:"bank_id"`
		} `json:"banks"`
	}
	if err := json.Unmarshal(d.Exchanges["list_banks"].Body, &banks); err != nil {
		return nil, err
	}
	for _, b := range banks.Banks {
		d.BanksAfter = append(d.BanksAfter, b.BankID)
	}
	slices.Sort(d.BanksAfter)
	ok := true
	for k, want := range d.Want {
		ok = ok && d.Exchanges[k].Status == want
	}
	x := d.Exchanges
	sum := fmt.Sprintf("recall on never-written bank: %d; same operation_id in bank A again: %d, in bank B: %d; GET operation: never-written %d, A %d, B %d; banks after: %v",
		x["recall_never_written"].Status, x["retain_bank_a_again"].Status, x["retain_bank_b_same_op"].Status,
		x["operation_never_written"].Status, x["operation_bank_a"].Status, x["operation_bank_b"].Status, d.BanksAfter)
	return &result{Expected: ok, Summary: sum, Details: d}, nil
}
