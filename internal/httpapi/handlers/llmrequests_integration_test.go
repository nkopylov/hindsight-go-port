//go:build integration

package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func (r *traceRig) getJSON(path string) (int, map[string]any) {
	r.t.Helper()
	resp, err := http.Get(r.base + path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out
}

type traceRow struct {
	operation, model, status, input, output string
	durationMs                              int
}

func (r *traceRig) insertTraceRows(bank, traceID string, rows ...traceRow) []string {
	r.t.Helper()
	ctx := context.Background()
	c, err := r.pool.Acquire(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	ids := make([]string, len(rows))
	now := time.Now().UTC()
	for i, x := range rows {
		ids[i] = uuid.NewString()
		var tid any
		if traceID != "" {
			tid = traceID
		}
		if _, err := c.Exec(ctx, `INSERT INTO `+traceTimerSchema+`.llm_requests (id, bank_id, operation, scope, trace_id, provider,
			model, status, started_at, ended_at, duration_ms, input_tokens, output_tokens, total_tokens, input, output)
			VALUES ($1, $2, $3, $3::text || '_call', $4, 'openai', $5, $6, $7, $7, $8, 1, 1, 2, $9::jsonb, $10::jsonb)`,
			ids[i], bank, x.operation, tid, x.model, x.status, now.Add(-time.Duration(i)*time.Second), x.durationMs,
			x.input, x.output); err != nil {
			r.t.Fatal(err)
		}
	}
	return ids
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// test_list_returns_previews_and_get_returns_full_request (f8ce494de).
func TestLLMRequestsPreviewAndGet(t *testing.T) {
	r := newTraceRig(t, time.Hour)
	for _, b := range []string{"tb", "tb_other"} {
		if c := r.do("PUT", b, map[string]any{"name": "Trace Bank"}); c != 200 {
			t.Fatalf("create bank %s: %d", b, c)
		}
	}
	prompt := []any{map[string]any{"role": "user", "content": strings.Repeat("x", 5000)}}
	reply := strings.Repeat("é", 3000)
	ids := r.insertTraceRows("tb", "preview-tb",
		traceRow{"retain", "m", "ok", jsonText(prompt), jsonText(reply), 100},
		traceRow{"retain", "m", "ok", `[{"role": "user", "content": "hi"}]`, `"ok"`, 100})

	var big map[string]any
	for _, group := range []string{"false", "true"} {
		code, body := r.getJSON("tb/llm-requests?group=" + group)
		if code != 200 {
			t.Fatalf("list group=%s: %d", group, code)
		}
		items, _ := body["items"].([]any)
		if len(items) != 2 {
			t.Fatalf("list group=%s: %d items", group, len(items))
		}
		for _, it := range items {
			m := it.(map[string]any)
			if m["output"] == "ok" {
				if want := []any{map[string]any{"role": "user", "content": "hi"}}; !reflect.DeepEqual(m["input"], want) {
					t.Errorf("small input %v", m["input"])
				}
				continue
			}
			big = m
		}
		in, _ := big["input"].(map[string]any)
		if in["_truncated"] != true || in["_original_bytes"].(float64) <= 5000 ||
			in["preview"] != `[{"role": "user", "content": "`+strings.Repeat("x", 2000-30) {
			t.Errorf("group=%s: input preview %.120v", group, in)
		}
		wantOut := map[string]any{"_truncated": true, "_original_bytes": float64(2 + 2*3000), "preview": `"` + strings.Repeat("é", 999)}
		if !reflect.DeepEqual(big["output"], wantOut) {
			t.Errorf("group=%s: output preview %.120v", group, big["output"])
		}
	}

	code, full := r.getJSON("tb/llm-requests/" + ids[0])
	if code != 200 {
		t.Fatalf("get: %d", code)
	}
	want := map[string]any{}
	for k, v := range big {
		want[k] = v
	}
	want["input"], want["output"] = prompt, reply
	if !reflect.DeepEqual(full, want) {
		t.Errorf("get:\n got  %.300v\n want %.300v", full, want)
	}

	for _, p := range []string{"tb/llm-requests/" + uuid.NewString(), "tb/llm-requests/not-a-uuid",
		"no_such_bank_tb/llm-requests/" + ids[0], "tb_other/llm-requests/" + ids[0]} {
		if code, _ := r.getJSON(p); code != 404 {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
}

// test_stats_report_time_in_calls_and_failures (2536b1ac7).
func TestLLMRequestStatsDurationAndErrors(t *testing.T) {
	r := newTraceRig(t, time.Hour)
	if c := r.do("PUT", "ts", map[string]any{"name": "Trace Bank"}); c != 200 {
		t.Fatalf("create bank: %d", c)
	}
	r.insertTraceRows("ts", "",
		traceRow{"retain", "model-a", "ok", `"x"`, `"y"`, 200},
		traceRow{"retain", "model-b", "error", `"x"`, `null`, 500},
		traceRow{"reflect", "model-a", "error", `"x"`, `null`, 1000})

	_, plain := r.getJSON("ts/llm-requests/stats?period=1d")
	var ms, errs float64
	for _, b := range plain["buckets"].([]any) {
		m := b.(map[string]any)
		ms += m["duration_ms"].(float64)
		if n, ok := m["statuses"].(map[string]any)["error"].(float64); ok {
			errs += n
		}
	}
	if ms != 1700 || errs != 2 {
		t.Errorf("plain: duration_ms %v, errors %v", ms, errs)
	}
	want := map[string]map[string][2]float64{
		"model":     {"model-a": {1, 1200}, "model-b": {1, 500}},
		"operation": {"retain": {1, 700}, "reflect": {1, 1000}},
	}
	for split, w := range want {
		code, body := r.getJSON("ts/llm-requests/stats?period=1d&split_by=" + split)
		if code != 200 {
			t.Fatalf("split_by=%s: %d", split, code)
		}
		got := map[string][2]float64{}
		for _, b := range body["buckets"].([]any) {
			for name, s := range b.(map[string]any)["series"].(map[string]any) {
				sums := s.(map[string]any)
				e, _ := sums["errors"].(float64)
				d, _ := sums["duration_ms"].(float64)
				g := got[name]
				got[name] = [2]float64{g[0] + e, g[1] + d}
			}
		}
		if !reflect.DeepEqual(got, w) {
			t.Errorf("split_by=%s: %v, want %v", split, got, w)
		}
	}
}
