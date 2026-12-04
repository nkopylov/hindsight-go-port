package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"time"
)

// C5 (05 §12, 14 §7.4, §13.1): the /embeddings bodies the reference sends at startup and in a
// retain/recall: encoding_format "base64", no "dimensions", a startup probe with input ["test"];
// and the openai 3.60.0 SDK decodes base64 through numpy (c5_openai_sdk.py).

type c5Details struct {
	Profile    string          `json:"profile"`
	SDK        json.RawMessage `json:"sdk"`
	Requests   []upstreamReq   `json:"embedding_requests"`
	KeyOrders  map[string]int  `json:"key_orders"` // top-level key order of the raw body -> count
	Base64     int             `json:"encoding_format_base64"`
	Dimensions int             `json:"with_dimensions"`
	FirstProbe bool            `json:"first_request_is_probe_test"`
	FirstRaw   string          `json:"first_request_raw"` // bytes as sent
	ChatCalls  int             `json:"chat_requests"`
}

func c5(ctx context.Context, e *env) (*result, error) {
	cmd := exec.CommandContext(ctx, e.refPy, "-I", filepath.Join(e.root, "harness", "checks", "c5_openai_sdk.py"))
	sdk, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("c5_openai_sdk.py: %w", err)
	}
	l, err := startLive(ctx, e, "exact-mock", nil, "")
	if err != nil {
		return nil, err
	}
	defer l.close()
	l.cap.setPhase("retain")
	bank := "/v1/default/banks/c5"
	if _, err := l.must2xx(ctx, http.MethodPut, bank, `{}`); err != nil {
		return nil, err
	}
	if _, err := l.must2xx(ctx, http.MethodPost, bank+"/memories", `{"items":[{"content":"Carla teaches German in Munich.","timestamp":"2026-02-28T10:00:00Z"}]}`); err != nil {
		return nil, err
	}
	if err := l.waitQuiet(ctx, 5*time.Minute); err != nil {
		return nil, err
	}
	l.cap.setPhase("recall")
	if _, err := l.must2xx(ctx, http.MethodPost, bank+"/memories/recall", `{"query":"Who teaches German?","trace":false}`); err != nil {
		return nil, err
	}

	d := c5Details{Profile: "exact-mock", SDK: bytes.TrimSpace(sdk), KeyOrders: map[string]int{}}
	for _, r := range l.cap.requests() {
		if r.Path != "/v1/embeddings" {
			d.ChatCalls++
			continue
		}
		d.Requests = append(d.Requests, r)
		keys, err := topKeys(r.Body)
		if err != nil {
			return nil, err
		}
		d.KeyOrders[fmt.Sprint(keys)]++
		var b struct {
			EncodingFormat *string          `json:"encoding_format"`
			Dimensions     *json.RawMessage `json:"dimensions"`
			Input          []string         `json:"input"`
		}
		if err := json.Unmarshal(r.Body, &b); err != nil {
			return nil, err
		}
		if b.EncodingFormat != nil && *b.EncodingFormat == "base64" {
			d.Base64++
		}
		if b.Dimensions != nil {
			d.Dimensions++
		}
		if len(d.Requests) == 1 {
			d.FirstRaw = string(r.Body)
			d.FirstProbe = r.Phase == "startup" && len(b.Input) == 1 && b.Input[0] == "test"
		}
	}
	var s struct {
		HasNumpy bool   `json:"has_numpy"`
		OpenAI   string `json:"openai"`
		Decoder  string `json:"decoder"`
	}
	if err := json.Unmarshal(d.SDK, &s); err != nil {
		return nil, err
	}
	n := len(d.Requests)
	ok := n > 1 && d.Base64 == n && d.Dimensions == 0 && d.FirstProbe && s.HasNumpy && s.OpenAI == "3.60.0"
	sum := fmt.Sprintf("%d /embeddings bodies: %d with encoding_format base64, %d with dimensions; first = startup probe input [\"test\"]: %t; key orders %v; openai %s decodes with %s",
		n, d.Base64, d.Dimensions, d.FirstProbe, d.KeyOrders, s.OpenAI, s.Decoder)
	return &result{Expected: ok, Summary: sum, Details: d}, nil
}

// topKeys returns the top-level keys of a JSON object in wire order.
func topKeys(body []byte) ([]string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		keys = append(keys, t.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, err
		}
	}
	return keys, nil
}
