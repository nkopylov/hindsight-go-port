package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// C1 (01 §4.4, §8 G2): does a memory-bank route emit None fields as null? 01 §4.4 reads
// UnknownParamsRoute overriding ExcludeNoneRoute, so `"trace": null` should be in a recall body.

type c1Response struct {
	exchange
	Nulls     []string `json:"nulls"`
	TraceNull bool     `json:"trace_null,omitempty"`
}

type c1Details struct {
	Profile   string        `json:"profile"`
	Responses []*c1Response `json:"responses"`
}

const c1Bank = "/v1/default/banks/c1"

func c1(ctx context.Context, e *env) (*result, error) {
	l, err := startLive(ctx, e, "exact-mock", nil, "")
	if err != nil {
		return nil, err
	}
	defer l.close()
	l.cap.setPhase("checks")

	steps := []struct{ method, path, body string }{
		{http.MethodPut, c1Bank, `{}`},
		{http.MethodPost, c1Bank + "/memories", `{"items":[` +
			`{"content":"Alice moved to Berlin in March and opened a bakery near the river.","timestamp":"2026-02-28T10:00:00Z"},` +
			`{"content":"Bob visited Alice's bakery and bought rye bread.","timestamp":"2026-02-28T11:00:00Z"}]}`},
		// minimal body, trace:false
		{http.MethodPost, c1Bank + "/memories/recall", `{"query":"Where does Alice live?","trace":false}`},
		// the Hermes plugin body (15 table row 6): include fields set to null
		{http.MethodPost, c1Bank + "/memories/recall", `{"query":"Where does Alice live?","budget":"mid","max_tokens":4096,` +
			`"trace":false,"include":{"entities":null,"chunks":null,"source_facts":null},"types":["observation","world"],"tags_match":"any"}`},
		{http.MethodGet, c1Bank + "/config", ""},
		{http.MethodGet, "/v1/default/banks", ""},
	}
	d := c1Details{Profile: "exact-mock"}
	ok := true
	recalls := 0
	for _, s := range steps {
		x, err := l.must2xx(ctx, s.method, s.path, s.body)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(s.path, "/memories") {
			if err := l.waitQuiet(ctx, 5*time.Minute); err != nil {
				return nil, err
			}
		}
		r := &c1Response{exchange: *x}
		if r.Nulls, err = nullPaths(x.Body); err != nil {
			return nil, fmt.Errorf("%s %s: %w", s.method, s.path, err)
		}
		if strings.HasSuffix(s.path, "/recall") {
			recalls++
			r.TraceNull = slices.Contains(r.Nulls, "trace") && bytes.Contains(x.Body, []byte(`"trace":null`))
			ok = ok && r.TraceNull
		}
		d.Responses = append(d.Responses, r)
	}
	var parts []string
	for _, r := range d.Responses {
		parts = append(parts, fmt.Sprintf("%s %s: %d nulls", r.Method, strings.TrimPrefix(r.Path, c1Bank), len(r.Nulls)))
	}
	sum := fmt.Sprintf("recall with trace:false has \"trace\": null in %s of %d bodies; %s",
		map[bool]string{true: "all", false: "not all"}[ok], recalls, strings.Join(parts, "; "))
	return &result{Expected: ok, Summary: sum, Details: d}, nil
}
