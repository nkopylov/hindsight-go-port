//go:build integration

package entities_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
)

const (
	testSchema = "entity_resolution_test"
	casesFile  = "../../../reference/hindsight-api-slim/tests/entity_resolution_cases.jsonl"
)

type existing struct {
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	LastSeenDaysAgo *int     `json:"last_seen_days_ago"`
	CooccursWith    []string `json:"cooccurs_with"`
	HubDegree       int      `json:"hub_degree"`
}

type resolutionCase struct {
	ID       string     `json:"id"`
	Pins     string     `json:"pins"`
	Existing []existing `json:"existing"`
	Other    []existing `json:"other_bank"`
	Mentions []struct {
		Text    string `json:"text"`
		Resolve *bool  `json:"resolve"`
	} `json:"mentions"`
	Expect          []string        `json:"expect"`
	Labels          json.RawMessage `json:"labels"`
	KnownLimitation string          `json:"known_limitation"`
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

func openEngine(t *testing.T, ctx context.Context, eventDate time.Time) *engine.Engine {
	t.Helper()
	url := dbtest.URL(t)
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + testSchema})
	if err != nil {
		t.Fatal(err)
	}
	s := &cfg.Static
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{testSchema}, Configured: testSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(s, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 4
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.NewFixed(eventDate))
	t.Cleanup(e.Close)
	return e
}

// TestEntityResolutionCasesDB is the reference's entity_resolution_cases.jsonl eval run end to
// end against Postgres: real entity and co-occurrence rows, the trigram probe, the scoring and the
// insert path.
func TestEntityResolutionCasesDB(t *testing.T) {
	ctx := context.Background()
	eventDate := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	cases := loadCases(t)
	if len(cases) != 68 {
		t.Fatalf("%d cases, want 68", len(cases))
	}
	e := openEngine(t, ctx, eventDate)
	r := entities.NewResolver(e)
	entitiesTable := `"` + testSchema + `".entities`
	coocTable := `"` + testSchema + `".entity_cooccurrences`
	passed, limitations := 0, 0
	for i, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			pc, err := e.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer pc.Release()
			c := pc.Conn
			bank, other := fmt.Sprintf("eval-entities-%03d", i), fmt.Sprintf("eval-other-%03d", i)
			seed := func(bankID string, ex []existing) {
				ids := map[string]string{}
				for _, x := range ex {
					days := 3650
					if x.LastSeenDaysAgo != nil {
						days = *x.LastSeenDaysAgo
					}
					kind := x.Kind
					if kind == "" {
						kind = entities.KindRegular
					}
					var id string
					if err := c.QueryRow(ctx, `INSERT INTO `+entitiesTable+` (bank_id, canonical_name, first_seen, last_seen, mention_count, entity_kind)
						VALUES ($1, $2, $3, $3, 5, $4) RETURNING id::text`, bankID, x.Name, eventDate.AddDate(0, 0, -days), kind).Scan(&id); err != nil {
						t.Fatal(err)
					}
					ids[x.Name] = id
				}
				pair := func(a, b string) {
					first, second := min(a, b), max(a, b)
					if _, err := c.Exec(ctx, `INSERT INTO `+coocTable+` (entity_id_1, entity_id_2, cooccurrence_count, last_cooccurred)
						VALUES ($1, $2, 3, $3) ON CONFLICT (entity_id_1, entity_id_2) DO NOTHING`, first, second, eventDate); err != nil {
						t.Fatal(err)
					}
				}
				for _, x := range ex {
					for k := range x.HubDegree {
						var filler string
						if err := c.QueryRow(ctx, `INSERT INTO `+entitiesTable+` (bank_id, canonical_name, first_seen, last_seen, mention_count, entity_kind)
							VALUES ($1, $2, $3, $3, 1, 'regular') RETURNING id::text`, bankID, fmt.Sprintf("zzz-filler-%04d", k), eventDate).Scan(&filler); err != nil {
							t.Fatal(err)
						}
						pair(ids[x.Name], filler)
					}
					for _, p := range x.CooccursWith {
						pair(ids[x.Name], ids[p])
					}
				}
			}
			seed(bank, tc.Existing)
			seed(other, tc.Other)
			defer func() {
				if _, err := c.Exec(ctx, `DELETE FROM `+entitiesTable+` WHERE bank_id = ANY($1::text[])`, []string{bank, other}); err != nil {
					t.Error(err)
				}
			}()

			var labels *entitylabels.Config
			if len(tc.Labels) > 0 && string(tc.Labels) != "[]" {
				v, err := pyjson.LoadsString(string(tc.Labels))
				if err != nil {
					t.Fatal(err)
				}
				if labels, err = entitylabels.Parse(v); err != nil {
					t.Fatal(err)
				}
			}
			var nearby []entities.Entity
			for _, m := range tc.Mentions {
				nearby = append(nearby, entities.Entity{Text: m.Text})
			}
			ed := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2026, Month: 6, Day: 1, Aware: true}}
			var mentions []entities.Mention
			for _, m := range tc.Mentions {
				mentions = append(mentions, entities.Mention{Entity: entities.Entity{Text: m.Text, Resolve: m.Resolve == nil || *m.Resolve},
					Nearby: nearby, EventDate: &ed})
			}
			var stats entities.Stats
			resolved, err := r.ResolveEntitiesBatch(ctx, c, bank, mentions, labels, &stats)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, len(resolved))
			for k, x := range resolved {
				got[k] = x.CanonicalName
			}
			if tc.KnownLimitation != "" {
				limitations++
				t.Logf("known limitation (xfail in the reference): got %q, expect %q", got, tc.Expect)
				return
			}
			if !slices.Equal(got, tc.Expect) {
				t.Errorf("%s\ngot    %q\nexpect %q", tc.Pins, got, tc.Expect)
				return
			}
			passed++
		})
	}
	t.Logf("%d of %d cases pass, %d known limitations (xfail in the reference)", passed, len(cases)-limitations, limitations)
}
