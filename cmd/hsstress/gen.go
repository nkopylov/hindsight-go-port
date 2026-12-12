package main

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
)

// Task kinds of the generator.
const (
	kindSingle      = "single"      // one item, its own document (s-*): compared exactly with the control
	kindBatch       = "batch"       // several items, one document each (b-*): a batch_retain parent with children
	kindAppend      = "append"      // update_mode append into one of the append documents (a-*), 16 per document
	kindReplace     = "replace"     // a document (r-*) retained twice in replace mode: v1, then v2
	kindDelete      = "delete"      // DELETE of a document (d-*) retained earlier: graph_maintenance with force_sweep
	kindConsolidate = "consolidate" // POST /consolidate, unscoped or with observation_scopes
)

var (
	stressBanks  = []string{"st-b0", "st-b1", "st-b2", "st-b3", "st-b4", "st-b5"}
	webhookBanks = []string{"st-b0", "st-b1"}
	appendDocs   = 4
	appendsEach  = 16
)

// Task is one submission. At is its offset in the submit window, as a fraction.
type Task struct {
	Seq    int            `json:"seq"`
	At     float64        `json:"at"`
	Kind   string         `json:"kind"`
	Bank   string         `json:"bank"`
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Body   map[string]any `json:"body,omitempty"`
	Docs   []string       `json:"docs,omitempty"`
	Marker string         `json:"marker,omitempty"` // append: the unique token of the appended content
	Text   string         `json:"text,omitempty"`   // replace: the version this task writes
}

var (
	names   = []string{"Anna Keller", "Bruno Weiss", "Clara Novak", "David Moreau", "Elena Rossi", "Felix Brandt", "Greta Lind", "Hugo Laurent", "Ines Ortega", "Jonas Berg"}
	verbs   = []string{"booked", "repaired", "planned", "visited", "ordered", "painted", "cancelled", "renewed", "inspected", "organized"}
	objects = []string{"the garden shed", "a train ticket", "the school trip", "the dentist appointment", "a new bicycle", "the kitchen window", "the insurance contract", "the birthday party", "the heating system", "a piano lesson"}
	cities  = []string{"Munich", "Vienna", "Zurich", "Graz", "Salzburg", "Innsbruck", "Basel", "Lyon", "Turin", "Prague"}
	scopes  = [][]string{{"topic:home"}, {"topic:travel"}, {"topic:school"}}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

// sentence is one fact-bearing sentence with a token unique within the run.
func sentence(r *rand.Rand, token string) string {
	return fmt.Sprintf("%s %s %s in %s on %d %s 2026 (ref %s).", pick(r, names), pick(r, verbs), pick(r, objects),
		pick(r, cities), 1+r.IntN(28), pick(r, []string{"March", "April", "May", "June"}), token)
}

func content(r *rand.Rand, token string) string {
	n := 1 + r.IntN(2)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = sentence(r, fmt.Sprintf("%s.%d", token, i))
	}
	return strings.Join(parts, " ")
}

func timestamp(r *rand.Rand) string {
	return fmt.Sprintf("2026-%02d-%02dT%02d:%02d:00+01:00", 3+r.IntN(4), 1+r.IntN(28), 8+r.IntN(10), r.IntN(60))
}

// item is one retain item: half of them tagged, a third of the tagged ones with explicit scopes,
// Hermes' "shared" for another third.
func item(r *rand.Rand, doc, text string) map[string]any {
	it := map[string]any{"content": text, "timestamp": timestamp(r), "document_id": doc}
	if r.IntN(2) == 0 {
		sc := pick(r, scopes)
		it["tags"] = []string{sc[0], "source:hsstress"}
		switch r.IntN(3) {
		case 0:
			it["observation_scopes"] = [][]string{sc}
		case 1:
			it["observation_scopes"] = "shared"
		}
	}
	return it
}

func retainPath(bank string) string { return "/v1/default/banks/" + bank + "/memories" }

// Plan is the generator's task list for seed: n tasks over the submit window, ordered by At.
func Plan(seed uint64, n int) []Task {
	r := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
	var ts []Task
	add := func(t Task) { ts = append(ts, t) }
	nAppend := min(appendDocs*appendsEach, n/8)
	perDoc := max(1, nAppend/appendDocs)
	for d := 0; d < appendDocs && len(ts) < nAppend; d++ {
		bank := stressBanks[d%len(stressBanks)]
		doc := fmt.Sprintf("a-%d", d)
		for i := 0; i < perDoc; i++ {
			marker := fmt.Sprintf("A%d-%02d", d, i)
			it := map[string]any{"content": content(r, marker), "timestamp": timestamp(r), "document_id": doc,
				"update_mode": "append", "tags": []string{"session:" + doc}, "observation_scopes": "shared"}
			add(Task{At: r.Float64(), Kind: kindAppend, Bank: bank, Method: "POST", Path: retainPath(bank),
				Body: map[string]any{"items": []any{it}, "async": true}, Docs: []string{doc}, Marker: marker})
		}
	}
	k := 0
	for len(ts) < n {
		k++
		bank := pick(r, stressBanks)
		at := r.Float64()
		switch x := r.IntN(100); {
		case x < 62:
			doc := fmt.Sprintf("s-%d", k)
			add(Task{At: at, Kind: kindSingle, Bank: bank, Method: "POST", Path: retainPath(bank),
				Body: map[string]any{"items": []any{item(r, doc, content(r, "S"+itoa(k)))}, "async": true}, Docs: []string{doc}})
		case x < 72:
			var items []any
			var docs []string
			for j := 0; j < 3+r.IntN(3); j++ {
				doc := fmt.Sprintf("b-%d-%d", k, j)
				items = append(items, item(r, doc, content(r, fmt.Sprintf("B%d-%d", k, j))))
				docs = append(docs, doc)
			}
			add(Task{At: at, Kind: kindBatch, Bank: bank, Method: "POST", Path: retainPath(bank),
				Body: map[string]any{"items": items, "async": true}, Docs: docs})
		case x < 80:
			doc := fmt.Sprintf("r-%d", k)
			later := at + (1-at)*r.Float64()
			for v, a := range []float64{at, later} {
				text := content(r, fmt.Sprintf("R%d-v%d", k, v+1))
				add(Task{At: a, Kind: kindReplace, Bank: bank, Method: "POST", Path: retainPath(bank),
					Body: map[string]any{"items": []any{item(r, doc, text)}, "async": true}, Docs: []string{doc}, Text: text})
			}
		case x < 88:
			doc := fmt.Sprintf("d-%d", k)
			later := at + (1-at)*r.Float64()
			add(Task{At: at, Kind: kindSingle, Bank: bank, Method: "POST", Path: retainPath(bank),
				Body: map[string]any{"items": []any{item(r, doc, content(r, "D"+itoa(k)))}, "async": true}, Docs: []string{doc}})
			add(Task{At: later, Kind: kindDelete, Bank: bank, Method: "DELETE",
				Path: "/v1/default/banks/" + bank + "/documents/" + doc, Docs: []string{doc}})
		default:
			body := map[string]any{}
			if r.IntN(2) == 0 {
				body["observation_scopes"] = [][]string{pick(r, scopes)}
			}
			add(Task{At: at, Kind: kindConsolidate, Bank: bank, Method: "POST",
				Path: "/v1/default/banks/" + bank + "/consolidate", Body: body})
		}
	}
	ts = ts[:n]
	sort.SliceStable(ts, func(i, j int) bool { return ts[i].At < ts[j].At })
	for i := range ts {
		ts[i].Seq = i
	}
	return ts
}

// Kill is one scheduled kill: At seconds after the start, of fleet member Victim (an index).
type Kill struct {
	At     float64 `json:"at"`
	Victim int     `json:"victim"`
}

// Schedule draws kills every U(10, 30) s among members fleet members.
func Schedule(seed uint64, kills, members int) []Kill {
	r := rand.New(rand.NewPCG(seed, 0xdead))
	var out []Kill
	t := 0.0
	for range kills {
		t += 10 + 20*r.Float64()
		out = append(out, Kill{At: t, Victim: r.IntN(members)})
	}
	return out
}
