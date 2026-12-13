package entities

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

const casesFile = "../../../reference/hindsight-api-slim/tests/entity_resolution_cases.jsonl"

type caseExisting struct {
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	LastSeenDaysAgo *int     `json:"last_seen_days_ago"`
	CooccursWith    []string `json:"cooccurs_with"`
	HubDegree       int      `json:"hub_degree"`
}

type resolutionCase struct {
	ID       string         `json:"id"`
	Pins     string         `json:"pins"`
	Existing []caseExisting `json:"existing"`
	Other    []caseExisting `json:"other_bank"`
	Mentions []struct {
		Text    string `json:"text"`
		Resolve *bool  `json:"resolve"`
	} `json:"mentions"`
	Expect          []string        `json:"expect"`
	Labels          json.RawMessage `json:"labels"`
	KnownLimitation string          `json:"known_limitation"`
}

// pgLower is LOWER() of the test database: per-code-point simple lowercase mapping.
func pgLower(s string) string { return strings.Map(unicode.ToLower, s) }

type row struct {
	id, bank, name, kind string
	lastSeen             pyiso.Zoned
}

// fakeBank answers the resolver's probes and writes the way the Postgres store does, with the
// trigram probe ordered by similarity and then LOWER(canonical_name), canonical_name (RP-5).
type fakeBank struct {
	bank  string
	rows  []row
	pairs [][2]string
	now   pyiso.Zoned
}

func (b *fakeBank) add(bank, name, kind string, lastSeen pyiso.Zoned) string {
	id := fmt.Sprintf("id-%04d", len(b.rows))
	b.rows = append(b.rows, row{id, bank, name, kind, lastSeen})
	return id
}

func (b *fakeBank) BulkInsertEntities(_ context.Context, names []string, dates []*pyiso.Zoned, kinds []string) (map[string]string, error) {
	out := map[string]string{}
	order := make([]int, len(names))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(x, y int) int { return strings.Compare(pgLower(names[x]), pgLower(names[y])) })
	for _, i := range order {
		if b.lookup(names[i]) != nil {
			continue
		}
		d := b.now
		if dates[i] != nil {
			d = *dates[i]
		}
		out[pgLower(names[i])] = b.add(b.bank, names[i], kinds[i], d)
	}
	return out, nil
}

func (b *fakeBank) lookup(name string) *row {
	for i, r := range b.rows {
		if r.bank == b.bank && pgLower(r.name) == pgLower(name) {
			return &b.rows[i]
		}
	}
	return nil
}

func (b *fakeBank) FetchMissingEntityIDs(_ context.Context, names []string) ([]MissingRow, error) {
	var out []MissingRow
	for _, n := range names {
		if r := b.lookup(n); r != nil {
			in := n
			out = append(out, MissingRow{ID: r.id, CanonicalName: r.name, NameLower: pgLower(r.name), InputName: &in})
		}
	}
	return out, nil
}

// probe is the trigram strategy's candidate and co-occurrence fetch.
func (b *fakeBank) probe(mentions []Mention, opts Options, threshold float64) (map[string][]Candidate, CooccurrenceIndex) {
	cands := map[string][]Candidate{}
	var texts []string
	for _, m := range mentions {
		if !slices.Contains(texts, m.Text) {
			texts = append(texts, m.Text)
		}
	}
	ids := map[string]string{}
	for _, q := range texts {
		var hits []row
		var sims []float64
		for _, r := range b.rows {
			if r.bank != b.bank {
				continue
			}
			if opts.isLabel(q) {
				if pgLower(r.name) == pgLower(q) {
					hits, sims = append(hits, r), append(sims, 0)
				}
				continue
			}
			if r.kind == KindLabel {
				continue
			}
			if s := tags.TrigramSimilarity(pgLower(r.name), pgLower(q)); s >= threshold {
				hits, sims = append(hits, r), append(sims, s)
			}
		}
		idx := make([]int, len(hits))
		for i := range idx {
			idx[i] = i
		}
		slices.SortStableFunc(idx, func(x, y int) int {
			switch {
			case sims[x] != sims[y]:
				if sims[x] > sims[y] {
					return -1
				}
				return 1
			case pgLower(hits[x].name) != pgLower(hits[y].name):
				return strings.Compare(pgLower(hits[x].name), pgLower(hits[y].name))
			}
			return strings.Compare(hits[x].name, hits[y].name)
		})
		for _, i := range idx[:min(len(idx), opts.MaxCandidates)] {
			r := hits[i]
			ls := r.lastSeen
			cands[q] = append(cands[q], Candidate{ID: r.id, CanonicalName: r.name, LastSeen: &ls, MentionCount: 5})
			ids[r.id] = pyfmt.Lower(r.name)
		}
	}
	var rows [][2]string
	for _, p := range b.pairs {
		if _, ok := ids[p[0]]; ok {
			rows = append(rows, p)
		} else if _, ok := ids[p[1]]; ok {
			rows = append(rows, p)
		}
	}
	return cands, BuildCooccurrenceIndex(rows, ids)
}

func loadCases(t *testing.T) []resolutionCase {
	f, err := os.Open(casesFile)
	if err != nil {
		t.Skipf("reference checkout: %v", err)
	}
	defer func() { _ = f.Close() }()
	var out []resolutionCase
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var c resolutionCase
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func TestEntityResolutionCases(t *testing.T) {
	eventDate := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2026, Month: 6, Day: 1, Aware: true}}
	cases := loadCases(t)
	if len(cases) != 68 {
		t.Fatalf("%d cases, want 68", len(cases))
	}
	passed := 0
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			b := &fakeBank{bank: "bank", now: eventDate}
			seed := func(bank string, ex []caseExisting) {
				ids := map[string]string{}
				for _, e := range ex {
					days := 3650
					if e.LastSeenDaysAgo != nil {
						days = *e.LastSeenDaysAgo
					}
					kind := e.Kind
					if kind == "" {
						kind = KindRegular
					}
					ls, err := eventDate.AddDays(-days)
					if err != nil {
						t.Fatal(err)
					}
					ids[e.Name] = b.add(bank, e.Name, kind, ls)
				}
				pair := func(x, y string) {
					p := [2]string{min(x, y), max(x, y)}
					if !slices.Contains(b.pairs, p) {
						b.pairs = append(b.pairs, p)
					}
				}
				for _, e := range ex {
					for i := range e.HubDegree {
						pair(ids[e.Name], b.add(bank, fmt.Sprintf("zzz-filler-%04d", i), KindRegular, eventDate))
					}
					for _, p := range e.CooccursWith {
						pair(ids[e.Name], ids[p])
					}
				}
			}
			seed("bank", c.Existing)
			seed("other", c.Other)

			opts := Options{MaxCandidates: 200, MergeMinSimilarity: 0.3, IntrabatchMergeSimilarity: 0.5, LabelsLookup: map[string]bool{}}
			if len(c.Labels) > 0 && string(c.Labels) != "[]" {
				v, err := pyjson.LoadsString(string(c.Labels))
				if err != nil {
					t.Fatal(err)
				}
				if opts.Labels, err = entitylabels.Parse(v); err != nil {
					t.Fatal(err)
				}
				if opts.Labels != nil {
					opts.LabelsLookup = opts.Labels.Lookup()
				}
			}
			var nearby []Entity
			for _, m := range c.Mentions {
				nearby = append(nearby, Entity{Text: m.Text})
			}
			var mentions []Mention
			anyResolve := false
			for _, m := range c.Mentions {
				res := m.Resolve == nil || *m.Resolve
				anyResolve = anyResolve || res
				ed := eventDate
				mentions = append(mentions, Mention{Entity: Entity{Text: m.Text, Resolve: res}, Nearby: nearby, EventDate: &ed})
			}
			cands, cooc := map[string][]Candidate{}, CooccurrenceIndex{}
			if anyResolve {
				cands, cooc = b.probe(mentions, opts, 0.3)
			}
			resolved, _, err := ResolveFromCandidates(context.Background(), b, mentions, cands, cooc, opts)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, len(resolved))
			for i, r := range resolved {
				got[i] = r.CanonicalName
			}
			if c.KnownLimitation != "" {
				t.Logf("known limitation (xfail in the reference): got %q, expect %q", got, c.Expect)
				return
			}
			if !slices.Equal(got, c.Expect) {
				t.Errorf("%s\ngot    %q\nexpect %q", c.Pins, got, c.Expect)
				return
			}
			passed++
		})
	}
	t.Logf("%d of %d cases pass (known limitations excluded)", passed, len(cases))
}
