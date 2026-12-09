//go:build integration

package mentalmodels_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

// fixtureSQL is refreshed state the HTTP API cannot write: content, grounding, watermarks,
// refresh failures, history rows of both kinds, a page backing and in- and out-of-scope memories.
const fixtureSQL = `
INSERT INTO memory_units (id, bank_id, text, fact_type, tags, updated_at) VALUES
 ('00000000-0000-0000-0000-0000000000a1', 'mm-fx', 'u1', 'world', '{a}', '2026-01-10 00:00:00+00'),
 ('00000000-0000-0000-0000-0000000000a2', 'mm-fx', 'u2', 'experience', '{}', '2026-01-15 00:00:00+00'),
 ('00000000-0000-0000-0000-0000000000a3', 'mm-fx', 'u3', 'observation', '{c}', '2026-02-20 00:00:00+00'),
 ('00000000-0000-0000-0000-0000000000a4', 'mm-fx', 'u4', 'world', '{b,d}', '2026-01-20 00:00:00+00');

INSERT INTO mental_models (id, bank_id, subtype, name, description, source_query, content, tags, max_tokens, trigger,
  reflect_response, structured_content, last_refreshed_at, created_at, last_memory_seen_at, last_refresh_failed_at,
  last_full_refreshed_at) VALUES
 ('fx-fresh', 'mm-fx', 'pinned', 'Fresh', ' ', 'q fresh', E'# Fresh\n\nAll good.\n', '{a}', 2048,
  '{"fact_types": ["world"], "mode": "delta"}',
  '{"text": "t", "based_on": {"world": [{"id": "00000000-0000-0000-0000-0000000000a1", "text": "u1", "attachment_ids": ["x"]}], "directives": [{"id": "d"}]}, "trace": {"n": 1}}',
  '{"sections": []}', '2026-02-01 00:00:00+00', '2026-01-01 00:00:00+00', '2026-02-01 00:00:00+00', NULL, '2026-02-01 00:00:00+00'),
 ('fx-stale', 'mm-fx', 'pinned', 'Stale', ' ', 'q stale', E'Stale body\n', '{}', 1024,
  '{"refresh_after_consolidation": true}', NULL, NULL,
  '2026-01-05 00:00:00+00', '2026-01-01 00:00:00+00', '2026-01-05 00:00:00+00', NULL, NULL),
 ('fx-retracted', 'mm-fx', 'pinned', 'Retracted', ' ', 'q r', E'R\n', '{}', 2048,
  '{"refresh_after_consolidation": false}',
  '{"based_on": {"world": [{"id": "00000000-0000-0000-0000-00000000dead"}], "observation": "not a list"}}', NULL,
  '2026-03-01 00:00:00+00', '2026-01-01 00:00:00+00', '2026-03-01 00:00:00+00', NULL, NULL),
 ('fx-scoped', 'mm-fx', 'pinned', 'Scoped', ' ', 'q s', E'S\n', '{}', 2048,
  '{"tag_groups": [{"tags": ["b"], "match": "any_strict"}], "tags_match": "all_strict", "refresh_cron": "0 * * * *"}', NULL, NULL,
  '2026-01-25 00:00:00+00', '2026-01-01 00:00:00+00', '2026-01-25 00:00:00+00', NULL, NULL),
 ('fx-failed', 'mm-fx', 'pinned', 'Failed', ' ', 'q f', E'F\n', '{b}', 2048,
  '{"refresh_after_consolidation": true, "keep_trace": true}', NULL, NULL,
  '2026-01-02 00:00:00+00', '2026-01-01 00:00:00+00', NULL, '2026-01-03 00:00:00+00', NULL),
 ('fx-page', 'mm-fx', 'pinned', 'Page', ' ', 'q p', E'P été\n', '{a,b}', 2048,
  '{"mode": "delta", "fact_types": ["observation"], "exclude_mental_models": true, "refresh_after_consolidation": true, "scope_tag_groups": [{"tags": ["a"]}]}',
  NULL, NULL, '2026-02-25 00:00:00+00', '2026-01-01 00:00:00+00', '2026-02-25 00:00:00+00', NULL, NULL);

INSERT INTO knowledge_pages (id, bank_id, kind, name, mental_model_id) VALUES ('kp-1', 'mm-fx', 'page', 'Page', 'fx-page');

INSERT INTO mental_model_history (mental_model_id, bank_id, content, changed_at) VALUES
 ('fx-fresh', 'mm-fx', '{"previous_content": "v1", "previous_reflect_response": null}', '2026-01-20 00:00:00+00'),
 ('fx-fresh', 'mm-fx', '{"previous_content": "v2", "previous_reflect_response": {"based_on": {"world": []}}}', '2026-02-01 00:00:00+00'),
 ('fx-fresh', 'mm-fx', '{"kind": "refresh_failed", "outcome": "no_facts", "failure_reason": "empty", "error_message": "nothing to write", "previous_content": null}', '2026-02-01 00:00:00+00'),
 ('fx-failed', 'mm-fx', '{"kind": "refresh_failed", "outcome": "llm_error", "failure_reason": "timeout"}', '2026-01-03 00:00:00+00');
`

type pairEnv struct {
	cfg      httpdiff.Config
	dbA, dbB string
}

func newPairEnv(t *testing.T) *pairEnv {
	t.Helper()
	for _, k := range []string{"HSRUN_A_URL", "HSRUN_B_URL", "HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s unset: run under hsrun pair", k)
		}
	}
	if os.Getenv("HSRUN_A_KIND") != "python" {
		t.Skip("side A must be the Python reference")
	}
	t0, err := clock.Parse(os.Getenv("HSRUN_T0"))
	if err != nil {
		t.Fatal(err)
	}
	rules, err := httpdiff.LoadRules(filepath.Join(dbtest.RepoRoot(), "docs", "unstable-orders.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	return &pairEnv{
		cfg: httpdiff.Config{
			A:      &httpdiff.Side{Name: "A", Kind: os.Getenv("HSRUN_A_KIND"), BaseURL: os.Getenv("HSRUN_A_URL")},
			B:      &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: os.Getenv("HSRUN_B_URL")},
			T0:     t0,
			Rules:  rules,
			Client: httpdiff.NewClient(),
		},
		dbA: os.Getenv("HSRUN_A_DATABASE_URL"), dbB: os.Getenv("HSRUN_B_DATABASE_URL"),
	}
}

func (p *pairEnv) replay(t *testing.T, step string, entries []*httpdiff.Entry) {
	t.Helper()
	cfg := p.cfg
	cfg.Entries = entries
	rep, err := httpdiff.Run(context.Background(), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d requests, %d differing", step, rep.Requests, rep.Differing)
	if rep.Differing > 0 {
		t.Fatalf("%s: %d of %d responses differ\n%s", step, rep.Differing, rep.Requests, rep.Text())
	}
}

func (p *pairEnv) exec(t *testing.T, sql string) {
	t.Helper()
	ctx := context.Background()
	for _, u := range []string{p.dbA, p.dbB} {
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, sql)
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
}

func req(method, path, body string) *httpdiff.Entry {
	e := &httpdiff.Entry{ID: method + " " + path, Method: method, Path: path, Source: "scenario"}
	if body != "" {
		e.JSON = json.RawMessage(body)
	}
	return e
}

// TestScenarioVsPython stands in for the refreshed-state scenarios: list, get, history, staleness,
// clear, rename and delete over fixture rows, compared response by response.
func TestScenarioVsPython(t *testing.T) {
	p := newPairEnv(t)
	p.replay(t, "setup", []*httpdiff.Entry{req("PUT", "/v1/default/banks/mm-fx", "{}")})
	p.exec(t, fixtureSQL)

	const base = "/v1/default/banks/mm-fx/mental-models"
	var es []*httpdiff.Entry
	for _, q := range []string{"", "?detail=content", "?detail=full", "?tags=a", "?tags=a&tags=b&tags_match=all",
		"?tags=b&tags_match=exact", "?exclude_pages=true", "?limit=2&offset=1", "?offset=3"} {
		es = append(es, req("GET", base+q, ""))
	}
	for _, id := range []string{"fx-fresh", "fx-stale", "fx-retracted", "fx-scoped", "fx-failed", "fx-page"} {
		es = append(es, req("GET", base+"/"+id, ""), req("GET", base+"/"+id+"?detail=content", ""),
			req("GET", base+"/"+id+"/history", ""))
	}
	p.replay(t, "reads", es)

	p.replay(t, "writes", []*httpdiff.Entry{
		req("PATCH", base+"/fx-fresh", `{"name": "Fresh renamed", "trigger": {"refresh_cron": "0 0 * * *"}}`),
		req("PATCH", base+"/fx-page", `{"trigger": {"fact_types": ["world"]}}`),
		req("PATCH", base+"/fx-scoped", `{"tags": ["z"], "trigger": {"refresh_after_consolidation": true}}`),
		req("POST", base+"/fx-stale/clear", ""),
		req("POST", base+"/fx-failed/clear", ""),
		req("GET", base+"?detail=full", ""),
		req("GET", base+"/fx-fresh/history", ""),
		req("DELETE", base+"/fx-page", ""),
		req("GET", base+"?detail=full", ""),
	})
}
