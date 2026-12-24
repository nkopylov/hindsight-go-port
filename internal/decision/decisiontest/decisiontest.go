// Package decisiontest is a decision model for tests: it answers from what it is asked, always the same.
package decisiontest

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Endpoint answers from the request's own content, so that parallel requests get the same answers in any order.
type Endpoint struct {
	Script
	mu    sync.Mutex
	model string
	seen  []string
	tries map[string]int
}

// Script is what an Endpoint does before it answers.
type Script struct {
	Limit  int    // the longest body it takes, 0 for any
	Fail   int    // how often each request fails first
	Status int    // of those failures
	Broken string // answers every request when set
	Plain  bool   // leaves out the header of hs-decide-1-flash's plugin
}

// Start begins a case of the given model; late requests of an earlier case name another one.
func (e *Endpoint) Start(model string, s Script) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.Script, e.model, e.seen, e.tries = s, model, nil, map[string]int{}
}

// Seen are the case's requests so far, sorted.
func (e *Endpoint) Seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := slices.Clone(e.seen)
	slices.Sort(out)
	return out
}

func hash(s string) uint64 {
	h := fnv.New64a()
	_, _ = io.WriteString(h, s)
	x := h.Sum64()
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	return x ^ x>>33
}

func unit(s string) float64 { return float64(hash(s)%1001) / 1000 }

func (e *Endpoint) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	b, _ := io.ReadAll(q.Body)
	body := string(b)
	var req struct{ Model string }
	_ = json.Unmarshal(b, &req)
	e.mu.Lock()
	if req.Model != e.model {
		e.mu.Unlock()
		return
	}
	e.seen = append(e.seen, fmt.Sprintf("%s auth=%q goog=%q bank=%q images=%q type=%q %s", q.URL.Path, q.Header.Get("Authorization"), q.Header.Get("X-Goog-Api-Key"),
		q.Header.Get("X-Hindsight-Bank-Id"), q.Header.Get("TypeSafe-Danger-Zone-Images"), q.Header.Get("Content-Type"), body))
	try := e.tries[body]
	e.tries[body]++
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if !e.Plain {
		w.Header().Set("X-Hindsight-Decision-Model", "1")
	}
	switch {
	case try < e.Fail:
		w.WriteHeader(e.Status)
		_, _ = io.WriteString(w, `{"error":"занят"}`)
		return
	case e.Limit > 0 && len(body) > e.Limit:
		w.WriteHeader([]int{400, 422}[e.Limit/100%2])
		_, _ = io.WriteString(w, []string{`{"error":{"type":"max_tokens_exceeded"}}`, `over the context limit`}[e.Limit/100%2])
		return
	case e.Broken != "":
		_, _ = io.WriteString(w, e.Broken)
		return
	}
	_, _ = io.WriteString(w, answer(q.URL.Path, b))
}

func answer(path string, body []byte) string {
	var req struct {
		Model     string
		Questions json.RawMessage `json:"questions"`
	}
	_ = json.Unmarshal(body, &req)
	unit := func(s string) float64 { return unit(req.Model + s) }
	dump := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if strings.HasSuffix(path, "/v1/decisions") {
		var qs []struct {
			Name, Type, Instructions string
			Choices                  []struct{ Value string }
		}
		_ = json.Unmarshal(req.Questions, &qs)
		var l []any
		for _, q := range qs {
			a := map[string]any{"name": q.Name, "type": q.Type, "confidence": 0.5}
			switch q.Type {
			case "predicate":
				a["probability"] = unit(q.Instructions)
			case "choice":
				var ps []any
				best, top := "", -1.0
				for _, c := range q.Choices {
					p := unit(q.Instructions + c.Value)
					if p > top {
						best, top = c.Value, p
					}
					ps = append(ps, map[string]any{"value": c.Value, "probability": p})
				}
				a["choice"], a["probabilities"] = best, ps
			case "score":
				a["score"] = unit(q.Instructions+string(body[:min(len(body), 400)])) * 5
			}
			l = append(l, a)
		}
		return dump(map[string]any{"answers": l, "usage": map[string]any{"input_tokens": len(body)}})
	}
	var qs map[string]struct {
		Type         string
		Instructions json.RawMessage
		Criteria     json.RawMessage
	}
	_ = json.Unmarshal(req.Questions, &qs)
	answers := map[string]any{}
	for key, q := range qs {
		in := string(q.Instructions)
		a := map[string]any{}
		switch q.Type {
		case "noul":
			a["noul"] = unit(in)
		case "choice":
			var c map[string]any
			_ = json.Unmarshal(q.Criteria, &c)
			ps := map[string]any{}
			for k := range c {
				ps[k] = float64(int(unit(in+k)*20)) / 20
			}
			a["probabilities"], a["choice"] = ps, nil
		case "score":
			v := unit(in + string(body[max(0, len(body)-300):]))
			a["score"] = v * 5
			if hash(string(body))%2 == 0 {
				a["probabilities"] = map[string]any{"0": v, "1": 0.4, "2": 1 - v}
			}
		}
		answers[key] = a
	}
	usage := "input_tokens"
	if strings.HasSuffix(path, "/v1beta/decisions") {
		usage = "total_input_tokens"
	}
	s := map[string]any{"answers": answers, "usage": map[string]any{usage: len(body)}}
	if strings.Contains(path, "/@cf/") {
		return dump(map[string]any{"result": s, "success": true})
	}
	return dump(s)
}

var words = strings.Fields("Anna moved to Berlin in March and works on a payment service that uses Postgres 14 Привет мир 🔑 東京 \"quoted\" back\\slash naïve \u2028 the release slipped")

// Text is n random words.
func Text(r *rand.Rand, n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = words[r.IntN(len(words))]
	}
	return strings.Join(out, " ")
}
