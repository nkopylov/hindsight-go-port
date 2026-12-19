//go:build oracle

package observationtree

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

var (
	zones      = []string{"", "", "Europe/Berlin", "America/New_York", "Asia/Kolkata", "Pacific/Chatham", "UTC"}
	oddNames   = []string{"user", " Agent ", "PR #12", "pr-7", "issue 3", "gh#9", "123", "deadbeef42", "a:b", "10.1.2.3", "#4", "v1.2.3.4", "ffffffff", "Σοφία", "İzmir", "ß", "北京", "हिन्दी", "index", "Log", "misc", "misc-1", "Misc Ops", "", "  "}
	textPieces = []string{"fact", "  spaced\tout\n", "Москва", "naïve café", "日本語", "a · b", " sep", "x\x1fy", "\"quoted\"", "back\\slash"}
)

type fuzz struct{ r *rand.Rand }

func (g fuzz) when() (*time.Time, any) {
	if g.r.IntN(3) == 0 {
		return nil, nil
	}
	var t time.Time
	switch g.r.IntN(12) {
	case 0:
		t = time.Date([]int{1, 9999, 9998}[g.r.IntN(3)], time.Month(2+g.r.IntN(10)), 1+g.r.IntN(28), g.r.IntN(24), 0, 0, 0, time.UTC)
	default:
		t = time.Date(2024+g.r.IntN(3), 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(g.r.Int64N(3*365*24*3600)) * time.Second)
	}
	if g.r.IntN(4) == 0 {
		t = t.Add(time.Duration(g.r.IntN(1_000_000)) * time.Microsecond)
	}
	if g.r.IntN(3) == 0 {
		t = t.In(time.FixedZone("", (g.r.IntN(29)-14)*1800))
	}
	return &t, t.Format("2006-01-02T15:04:05.999999-07:00")
}

func (g fuzz) bank() ([]Observation, map[string]any) {
	n := []int{0, 1, 3, 12, 40, 130, 300, 700, 1500}[g.r.IntN(9)]
	subjects := 1 + g.r.IntN(30)
	shared := 1 + g.r.IntN(15)
	obs := make([]Observation, n)
	args := make([]any, n)
	for i := range obs {
		s := int(float64(subjects) * g.r.Float64() * g.r.Float64())
		var ents []string
		for j := range g.r.IntN(3) {
			ents = append(ents, fmt.Sprintf("oneoff-%d-%d", i, j))
		}
		if g.r.IntN(3) > 0 {
			for range 1 + g.r.IntN(3) {
				ents = append(ents, fmt.Sprintf("subject%d-%d", s, g.r.IntN(1+g.r.IntN(5))))
			}
		}
		if g.r.IntN(4) == 0 {
			ents = append(ents, fmt.Sprintf("tool-%d", g.r.IntN(shared)))
		}
		if g.r.IntN(6) == 0 {
			ents = append(ents, oddNames[g.r.IntN(len(oddNames))])
		}
		text := fmt.Sprintf("%s %d", textPieces[g.r.IntN(len(textPieces))], g.r.IntN(n/2+1))
		o := Observation{ID: fmt.Sprintf("%08x-%d", g.r.Uint32()%(uint32(n)*3+1), i), Text: text, ProofCount: g.r.IntN(12), Entities: ents}
		a := map[string]any{"id": o.ID, "text": o.Text, "proof_count": o.ProofCount, "entities": orEmpty(ents)}
		o.OccurredStart, a["occurred_start"] = g.when()
		o.OccurredEnd, a["occurred_end"] = g.when()
		o.MentionedAt, a["mentioned_at"] = g.when()
		o.UpdatedAt, a["updated_at"] = g.when()
		if g.r.IntN(3) == 0 {
			o.Tags = []string{"t", fmt.Sprintf("g%d", g.r.IntN(3))}
		}
		a["tags"] = orEmpty(o.Tags)
		obs[i], args[i] = o, a
	}
	return obs, map[string]any{"observations": args}
}

// TestOracle builds random banks (subjects of uneven size, one-off and shared entities, id-like
// and reserved names, placeholder and zoned dates) here and in the reference and compares the
// response bodies byte for byte.
func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Script: filepath.Join(dbtest.RepoRoot(), "tools", "pyoracle", "obstree_server.py")})
	g := fuzz{oracletest.Rand(t)}
	n := oracletest.N()
	calls := make([]oracle.BatchCall, n)
	type local struct {
		obs   []Observation
		title string
		tz    *time.Location
	}
	locals := make([]local, n)
	for i := range calls {
		obs, args := g.bank()
		zone := zones[g.r.IntN(len(zones))]
		tz := time.UTC
		if zone != "" {
			var err error
			if tz, err = time.LoadLocation(zone); err != nil {
				t.Fatal(err)
			}
			args["tz"] = zone
		}
		title := []string{"Memories", "bank-1", "日本"}[g.r.IntN(3)]
		args["bank_title"] = title
		calls[i] = oracle.BatchCall{Fn: "obstree.build", Args: args}
		locals[i] = local{obs, title, tz}
	}
	res, err := pool.CallMany(context.Background(), calls, 4)
	if err != nil {
		t.Fatal(err)
	}
	bad := 0
	for i, r := range res {
		if r.Err != nil {
			t.Fatalf("case %d: %v", i, r.Err)
		}
		var want string
		if err := json.Unmarshal(r.Raw, &want); err != nil {
			t.Fatal(err)
		}
		if got := body(t, locals[i].obs, locals[i].title, locals[i].tz); got != want {
			bad++
			if bad <= 3 {
				t.Errorf("case %d (%d observations) differs\n%s", i, len(locals[i].obs), firstDiff(got, want))
			}
		}
	}
	t.Logf("%d cases, %d mismatches", n, bad)
}

func TestOracleUsefulSlug(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Script: filepath.Join(dbtest.RepoRoot(), "tools", "pyoracle", "obstree_server.py")})
	g := fuzz{oracletest.Rand(t)}
	alphabet := []rune("aZ0 #-:.İıΣσςß北京हि́_\t9f")
	var names []string
	for range max(oracletest.N()*20, 20000) {
		rs := make([]rune, g.r.IntN(12))
		for j := range rs {
			rs[j] = alphabet[g.r.IntN(len(alphabet))]
		}
		names = append(names, string(rs))
	}
	names = append(names, oddNames...)
	var useful []bool
	if err := pool.CallInto(context.Background(), "obstree.useful", map[string]any{"names": names}, &useful); err != nil {
		t.Fatal(err)
	}
	var slugs []string
	if err := pool.CallInto(context.Background(), "obstree.slug", map[string]any{"texts": names}, &slugs); err != nil {
		t.Fatal(err)
	}
	bad := 0
	for i, s := range names {
		if Useful(s) != useful[i] || Slug(s) != slugs[i] {
			bad++
			if bad <= 5 {
				t.Errorf("%q: useful %v/%v slug %q/%q", s, Useful(s), useful[i], Slug(s), slugs[i])
			}
		}
	}
	t.Logf("%d names, %d mismatches", len(names), bad)
}

// TestOracleLargeBank compares banks of the upstream large-bank shape (thousands of small
// subjects, shared entities), where the sparse seed, assign and related-topic paths matter.
func TestOracleLargeBank(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Script: filepath.Join(dbtest.RepoRoot(), "tools", "pyoracle", "obstree_server.py")})
	r := oracletest.Rand(t)
	for c := range 3 {
		n := []int{3000, 8000, 20000}[c]
		subjects := make([][]string, n/60)
		for s := range subjects {
			for j := range 3 + r.IntN(23) {
				subjects[s] = append(subjects[s], fmt.Sprintf("s%d-e%d", s, j))
			}
		}
		obs := make([]Observation, n)
		args := make([]any, n)
		for i := range obs {
			subject := subjects[r.IntN(len(subjects))]
			var ents []string
			for _, p := range r.Perm(len(subject))[:min(len(subject), 1+r.IntN(4))] {
				ents = append(ents, subject[p])
			}
			if r.Float64() < 0.4 {
				ents = append(ents, fmt.Sprintf("shared-%d", r.IntN(n/20)))
			}
			when := time.Date(2026, time.Month(1+i%12), 1+i%28, 0, 0, 0, 0, time.UTC)
			obs[i] = Observation{ID: fmt.Sprintf("%06d", i), Text: fmt.Sprintf("fact %d", i), ProofCount: 1, Entities: ents, MentionedAt: &when}
			args[i] = map[string]any{"id": obs[i].ID, "text": obs[i].Text, "proof_count": 1, "entities": ents,
				"occurred_start": nil, "occurred_end": nil, "mentioned_at": when.Format(time.RFC3339), "updated_at": nil, "tags": []string{}}
		}
		var want string
		if err := pool.CallInto(context.Background(), "obstree.build", map[string]any{"observations": args, "bank_title": "Memories"}, &want); err != nil {
			t.Fatal(err)
		}
		if got := body(t, obs, "Memories", time.UTC); got != want {
			t.Errorf("bank of %d differs\n%s", n, firstDiff(got, want))
		}
	}
}
