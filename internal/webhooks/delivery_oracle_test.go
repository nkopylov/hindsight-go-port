package webhooks

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type oracleReply struct {
	Kind    string `json:"kind"`
	Status  int    `json:"status"`
	Body    string `json:"body"`
	URL     string `json:"url"`
	Message string `json:"message"`
}

type captured struct {
	method  string
	params  []Param
	body    []byte
	timeout time.Duration
	n       int
}

type replyRequester struct {
	r   oracleReply
	got *captured
}

func (q replyRequester) Request(_ context.Context, method, _ string, _ http.Header, params []Param, body []byte,
	timeout time.Duration) (*Response, error) {
	*q.got = captured{method: method, params: params, body: body, timeout: timeout, n: q.got.n + 1}
	switch q.r.Kind {
	case "ok":
		return &Response{StatusCode: q.r.Status, Body: q.r.Body}, nil
	case "upstream":
		return nil, &UpstreamHTTPError{StatusCode: q.r.Status, Body: q.r.Body, URL: q.r.URL}
	case "blocked":
		return nil, &URLError{Msg: q.r.Message}
	}
	return nil, &pyerrors.Error{Class: "RuntimeError", Msg: q.r.Message}
}

var headerNames = []string{"Content-Type", "content-type", "X-Hindsight-Event", "x-hindsight-event", "X-Hindsight-Event-Id",
	"X-Hindsight-Delivery-Id", "X-Hindsight-Signature", "X-Hub-Signature-256", "X-Hindsight-Signature-V2", "X-Custom",
	"Authorization", "X-Ünïcode"}

var textPool = []string{"", "v", "Bearer t0k", "a b", "дневник", "x=y&z", "sha256=forged", "🧠", "application/vnd.x+json"}

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func randDeliveryTask(r *rand.Rand) map[string]any {
	t := map[string]any{"type": "webhook_delivery", "bank_id": "bank-1", "event_type": pick(r, []string{"retain.completed",
		"consolidation.completed", "memory_defense.triggered", "mental_model.refreshed"})}
	if r.IntN(30) > 0 {
		t["url"] = pick(r, []string{"https://example.com/hook", "http://127.0.0.1:9/x?q=1", "http://hook.test/a b"})
	}
	switch r.IntN(4) {
	case 0:
		t["secret"] = nil
	case 1:
		t["secret"] = ""
	default:
		t["secret"] = pick(r, []string{"s", "w01-signing-secret", "ключ"})
	}
	switch r.IntN(6) {
	case 0:
		t["payload"] = map[string]any{"event": "x", "n": 1, "k": "дневник"}
	case 1:
		t["payload"] = int64(r.IntN(100))
	default:
		t["payload"] = pick(r, []string{`{"event":"consolidation.completed"}`, "", "дневник 🧠", `{"a": [1, 2]}`})
	}
	if r.IntN(30) == 0 {
		delete(t, "payload")
	}
	switch r.IntN(3) {
	case 0:
	case 1:
		t["event_id"] = ""
	default:
		t["event_id"] = pick(r, []string{"evt-1", "00000000-0000-4000-8000-0000000000aa"})
	}
	switch r.IntN(4) {
	case 0:
		t["http_config"] = nil
	case 1:
		t["http_config"] = map[string]any{}
	default:
		cfg := map[string]any{}
		if r.IntN(2) == 0 {
			cfg["method"] = pick(r, []string{"GET", "get", "Get", "POST", "post", "PUT", ""})
		}
		if r.IntN(3) == 0 {
			cfg["timeout_seconds"] = int64(pick(r, []int{0, 5, 30, 120}))
		}
		if r.IntN(2) == 0 {
			hs := [][2]string{}
			for range r.IntN(5) {
				hs = append(hs, [2]string{pick(r, headerNames), pick(r, textPool)})
			}
			cfg["headers"] = hs
		}
		if r.IntN(2) == 0 {
			ps := [][2]string{}
			for range r.IntN(3) {
				ps = append(ps, [2]string{pick(r, []string{"k", "a b", "ä"}), pick(r, textPool)})
			}
			cfg["params"] = ps
		}
		t["http_config"] = cfg
	}
	t["_retry_count"] = int64(r.IntN(8))
	if r.IntN(4) > 0 {
		t["_operation_id"] = "00000000-0000-4000-8000-000000000001"
	}
	return t
}

// toOrdered turns the generated task into the payload the worker decodes (header lists keep order).
func toOrdered(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := pyjson.NewOrderedMap()
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			m.Set(k, toOrdered(x[k]))
		}
		return m
	case [][2]string:
		m := pyjson.NewOrderedMap()
		for _, kv := range x {
			m.Set(kv[0], kv[1])
		}
		return m
	}
	return v
}

// toJSON is the same task as the oracle receives it: objects with sorted keys, header lists as objects.
func toJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			out[k] = toJSON(val)
		}
		return out
	case [][2]string:
		return orderedJSON(x)
	}
	return v
}

type orderedJSON [][2]string

func (o orderedJSON) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteString("{")
	for i, kv := range o {
		if i > 0 {
			b.WriteString(",")
		}
		k, _ := json.Marshal(kv[0])
		v, _ := json.Marshal(kv[1])
		b.Write(k)
		b.WriteString(":")
		b.Write(v)
	}
	b.WriteString("}")
	return []byte(b.String()), nil
}

func randReply(r *rand.Rand) oracleReply {
	switch r.IntN(4) {
	case 0:
		return oracleReply{Kind: "ok", Status: pick(r, []int{200, 201, 204}), Body: pick(r, []string{"ok", "", strings.Repeat("ж", 2100)})}
	case 1:
		return oracleReply{Kind: "upstream", Status: pick(r, []int{302, 401, 403, 404, 500, 503}),
			Body: pick(r, []string{"receiver down", "", strings.Repeat("b", 3000)}), URL: "https://example.com/hook"}
	case 2:
		return oracleReply{Kind: "blocked", Message: "Webhook host 'h' resolved to disallowed address 127.0.0.1"}
	}
	return oracleReply{Kind: "error", Message: pick(r, []string{"connection refused", "server error"})}
}

// goDeliver runs the same task through Deliverer and renders it like the oracle.
func goDeliver(task map[string]any, signing bool, now time.Time, reply oracleReply) map[string]any {
	p := toOrdered(task).(*pyjson.OrderedMap)
	got := &captured{}
	var executed []any
	dl := &Deliverer{Client: replyRequester{r: reply, got: got}, Signing: signing, Now: func() time.Time { return now },
		Record: func(_ context.Context, opID string, a Attempt) {
			meta, _ := AttemptMetadata(a, now)
			executed = append(executed, []any{opID, meta})
		}}
	rc, _ := task["_retry_count"].(int64)
	opID, _ := task["_operation_id"].(string)
	out := map[string]any{"sent": []any{}, "executed": []any{}}
	d, err := ParseDelivery(p, int(rc), opID)
	var headers []Header
	if err == nil {
		headers = d.Headers(signing, now.UTC())
		err = dl.Deliver(context.Background(), d)
	}
	if got.n > 0 {
		hs := []any{}
		for _, h := range headers {
			hs = append(hs, []any{h.Name, h.Value})
		}
		var params any
		if d.HTTPConfig.Params != nil && d.HTTPConfig.Params.Len() > 0 || got.params != nil {
			ps := []any{}
			for _, kv := range got.params {
				ps = append(ps, []any{kv.Key, kv.Value})
			}
			params = ps
		} else {
			params = []any{}
		}
		var body any
		if got.body != nil {
			body = string(got.body)
		}
		out["sent"] = []any{map[string]any{"method": got.method, "headers": hs, "params": params, "body": body,
			"timeout": int64(got.timeout / time.Second)}}
	}
	if executed != nil {
		out["executed"] = executed
	}
	var rt *tasks.RetryTaskAt
	switch {
	case err == nil:
		out["outcome"] = "ok"
	case asRetry(err, &rt):
		out["outcome"] = "RetryTaskAt: " + pyfmt.Isoformat(rt.At) + " " + rt.Msg
	default:
		out["outcome"] = pyerrors.Class(err) + ": " + pyerrors.Str(err)
	}
	return out
}

func asRetry(err error, rt **tasks.RetryTaskAt) bool {
	r, ok := err.(*tasks.RetryTaskAt)
	*rt = r
	return ok
}

// pyDeliverView keeps what Go can be compared on: the request without its URL (the client
// rebuilds it), the metadata argument, the outcome.
func pyDeliverView(raw json.RawMessage) map[string]any {
	var v struct {
		Sent []struct {
			Method  string     `json:"method"`
			Headers [][]string `json:"headers"`
			Params  [][]string `json:"params"`
			Body    *string    `json:"body"`
			Timeout int64      `json:"timeout"`
		} `json:"sent"`
		Executed []struct {
			Args []string `json:"args"`
		} `json:"executed"`
		Outcome string `json:"outcome"`
	}
	_ = json.Unmarshal(raw, &v)
	out := map[string]any{"sent": []any{}, "executed": []any{}, "outcome": v.Outcome}
	for _, s := range v.Sent {
		hs := []any{}
		for _, h := range s.Headers {
			hs = append(hs, []any{h[0], h[1]})
		}
		ps := []any{}
		for _, p := range s.Params {
			ps = append(ps, []any{p[0], p[1]})
		}
		var body any
		if s.Body != nil {
			body = *s.Body
		}
		out["sent"] = []any{map[string]any{"method": s.Method, "headers": hs, "params": ps, "body": body, "timeout": s.Timeout}}
	}
	if len(v.Executed) > 0 {
		ex := []any{}
		for _, e := range v.Executed {
			ex = append(ex, []any{e.Args[0], e.Args[1]})
		}
		out["executed"] = ex
	}
	return out
}

// TestOracleDeliver runs generated webhook_delivery tasks through _handle_webhook_delivery and
// Deliverer: headers in order, method, params, body bytes, timeout, the replaced metadata and
// the outcome (retry time and message, or the raised class and text) must be equal.
func TestOracleDeliver(t *testing.T) {
	r := oracletest.Rand(t)
	p := oracletest.Pool(t, oracle.Options{})
	base := time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)
	var calls []oracle.BatchCall
	var want []map[string]any
	for range oracletest.N() {
		task := randDeliveryTask(r)
		signing := r.IntN(5) > 0
		now := base.Add(time.Duration(r.Int64N(int64(48 * time.Hour))))
		if r.IntN(2) == 0 {
			now = now.Truncate(time.Second)
		}
		now = now.Truncate(time.Microsecond)
		reply := randReply(r)
		calls = append(calls, oracle.BatchCall{Fn: "webhooks.deliver", Args: map[string]any{"task": toJSON(task),
			"signing": signing, "now": pyfmt.Isoformat(now), "reply": reply}})
		want = append(want, goDeliver(task, signing, now, reply))
	}
	res, err := p.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatal(err)
	}
	var mism []string
	for i, rr := range res {
		if rr.Err != nil {
			mism = append(mism, "oracle error: "+rr.Err.Class+": "+rr.Err.Msg)
			continue
		}
		py, _ := json.Marshal(pyDeliverView(rr.Raw))
		gob, _ := json.Marshal(want[i])
		if string(py) != string(gob) {
			args, _ := json.Marshal(calls[i].Args)
			mism = append(mism, string(args)+"\n  python: "+string(py)+"\n  go:     "+string(gob))
		}
	}
	report(t, "deliver", mism, len(calls))
	if len(mism) > 0 {
		t.Fail()
	}
}
