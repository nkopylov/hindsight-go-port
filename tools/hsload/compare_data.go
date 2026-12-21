package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// LoCoMo (Maharana et al., 2024; CC BY-NC 4.0) is downloaded, not part of this repository.
const (
	locomoURL    = "https://raw.githubusercontent.com/snap-research/locomo/cbfbc1dba6bc53d00625212a0f22d55ffee7c1fc/data/locomo10.json"
	locomoSHA256 = "79fa87e90f04081343b8c8debecb80a9a6842b76a7aa537dc9fdf651ea698ff4"
	bankPath     = "/v1/default/banks/bench"
	queryTime    = "2024-02-01T12:00:00" // after the last conversation: "now" for every recall
)

var datedQuery = regexp.MustCompile(`\b(January|February|March|April|May|June|July|August|September|October|November|December)\b|\b20\d\d\b`)

type benchData struct {
	seed           []request // whole sessions of the first conversations
	retain         []request // six-turn pieces of the other conversations
	retainLoad     []request // the same with every starting turn: enough texts for a profile
	plain, dated   []request // recall
	reflect        []request
	plainQ, datedQ int
}

func fetchLocomo(ctx context.Context, cache string) ([]byte, error) {
	b, err := os.ReadFile(cache)
	if err != nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, locomoURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if b, err = io.ReadAll(resp.Body); err != nil {
			return nil, err
		}
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != locomoSHA256 {
		return nil, fmt.Errorf("locomo10.json (%s or %s): unexpected SHA-256 %x", cache, locomoURL, sum)
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		return nil, err
	}
	return b, os.WriteFile(cache, b, 0o644)
}

func jsonRequest(path string, body any) request {
	b, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return request{Path: bankPath + path, Body: b}
}

func retainRequest(doc, content, ts string) request {
	return jsonRequest("/memories", map[string]any{"items": []any{map[string]any{"content": content, "timestamp": ts, "document_id": doc}}})
}

func buildData(raw []byte, conversations int) (*benchData, error) {
	var convs []struct {
		SampleID     string `json:"sample_id"`
		Conversation map[string]json.RawMessage
		QA           []struct{ Question string }
	}
	if err := json.Unmarshal(raw, &convs); err != nil {
		return nil, err
	}
	if conversations < 1 || conversations >= len(convs) {
		return nil, fmt.Errorf("--conversations: want 1 to %d", len(convs)-1)
	}
	d := &benchData{}
	var plain, dated []string
	for ci, c := range convs {
		for n := 1; ; n++ {
			key := fmt.Sprintf("session_%d", n)
			if c.Conversation[key] == nil {
				break
			}
			var turns []struct{ Speaker, Text string }
			var when string
			if err := json.Unmarshal(c.Conversation[key], &turns); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(c.Conversation[key+"_date_time"], &when); err != nil {
				return nil, err
			}
			t, err := time.Parse("3:04 pm on 2 January, 2006", when)
			if err != nil {
				return nil, err
			}
			lines := make([]string, len(turns))
			for i, u := range turns {
				lines[i] = u.Speaker + ": " + strings.Join(strings.Fields(u.Text), " ")
			}
			doc, ts := c.SampleID+"-"+key, t.Format("2006-01-02T15:04:05")
			if ci < conversations {
				d.seed = append(d.seed, retainRequest(doc, strings.Join(lines, "\n"), ts))
				continue
			}
			for i := 0; i+6 <= len(lines); i++ {
				piece := strings.Join(lines[i:i+6], "\n")
				if i%6 == 0 {
					d.retain = append(d.retain, retainRequest(fmt.Sprintf("%s-%d", doc, i), piece, ts))
				}
				d.retainLoad = append(d.retainLoad, retainRequest(fmt.Sprintf("%s-load-%d", doc, i), piece, ts))
			}
		}
		if ci >= conversations {
			continue
		}
		for _, q := range c.QA {
			if datedQuery.MatchString(q.Question) {
				dated = append(dated, q.Question)
			} else {
				plain = append(plain, q.Question)
			}
		}
	}
	d.plainQ, d.datedQ = len(plain), len(dated)
	spread(plain)
	spread(dated)
	recall := func(q string) request {
		return jsonRequest("/memories/recall", map[string]any{"query": q, "query_timestamp": queryTime})
	}
	for _, q := range plain {
		d.plain = append(d.plain, recall(q))
		d.reflect = append(d.reflect, jsonRequest("/reflect", map[string]any{"query": q}))
	}
	for _, q := range dated {
		d.dated = append(d.dated, recall(q))
	}
	return d, nil
}

// spread reorders xs by a fixed stride, so that a prefix covers every conversation.
func spread(xs []string) {
	stride := 37
	for gcd(stride, len(xs)) != 1 {
		stride++
	}
	out := make([]string, len(xs))
	for i := range xs {
		out[i] = xs[i*stride%len(xs)]
	}
	copy(xs, out)
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// phases is the load of one round: reads first, because they must see the restored bank, writes last.
func (d *benchData) phases(n, warm, conc int) ([]phaseSpec, error) {
	var out []phaseSpec
	// Reads repeat their queries when they run out of them; the measured one-at-a-time requests are distinct.
	take := func(xs []request, from, n int) []request {
		r := make([]request, n)
		for i := range r {
			r[i] = xs[(from+i)%len(xs)]
		}
		return r
	}
	for _, k := range []struct {
		kind string
		reqs []request
	}{{"recall", d.plain}, {"recall_dated", d.dated}, {"reflect", d.reflect}} {
		if len(k.reqs) < warm+n {
			return nil, fmt.Errorf("%s: %d distinct queries, want %d: lower --requests or raise --conversations", k.kind, len(k.reqs), warm+n)
		}
		out = append(out, phaseSpec{k.kind, 1, warm, take(k.reqs, 0, warm+n)}, phaseSpec{k.kind, conc, warm, take(k.reqs, 0, warm+2*n)})
	}
	if len(d.retain) < 2*warm+3*n {
		return nil, fmt.Errorf("retain: %d texts, want %d: lower --requests or --conversations", len(d.retain), 2*warm+3*n)
	}
	return append(out, phaseSpec{"retain", 1, warm, d.retain[:warm+n]}, phaseSpec{"retain", conc, warm, d.retain[warm+n : 2*warm+3*n]}), nil
}
