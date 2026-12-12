package pg

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const phase4SQLDir = "../../../testdata/sql/phase4"

const (
	gBank = "bank-a"
	gObs  = "00000000-0000-4000-8000-0000000000b1"
	gTwin = "00000000-0000-4000-8000-0000000000b2"
	gF1   = "00000000-0000-4000-8000-0000000000f1"
	gF2   = "00000000-0000-4000-8000-0000000000f2"
	gF3   = "00000000-0000-4000-8000-0000000000f3"
	gOp   = "00000000-0000-4000-8000-000000000001"
)

var (
	gT1     = time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	gT2     = time.Date(2026, 3, 2, 10, 45, 0, 0, time.UTC)
	gFrozen = time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)
	gBounds = TemporalBounds{EventDate: &gT1, OccurredStart: &gT1, OccurredEnd: &gT2, MentionedAt: &gT2}
	gTS     = TextSearch{Extension: "native", NativeLanguage: "english"}
)

type goldenSQLStatement struct {
	Method string
	Args   any
	SQL    string
}

var statementHeader = regexp.MustCompile(`^-- statement (\d+) (\w+) (.*)$`)

func loadPhase4Golden(t *testing.T, name string) []goldenSQLStatement {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(phase4SQLDir, name+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	var out []goldenSQLStatement
	var body []string
	flush := func() {
		if len(out) > 0 {
			out[len(out)-1].SQL = strings.Join(body, "\n")
		}
		body = nil
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if m := statementHeader.FindStringSubmatch(line); m != nil {
			flush()
			var args any
			if err := json.Unmarshal([]byte(m[3]), &args); err != nil {
				t.Fatalf("%s: args %q: %v", name, m[3], err)
			}
			out = append(out, goldenSQLStatement{Method: m[2], Args: args})
			continue
		}
		if len(out) > 0 {
			body = append(body, line)
		}
	}
	flush()
	return out
}

var spaces = regexp.MustCompile(`\s+`)

func collapseSQL(s string) string {
	return strings.TrimSpace(spaces.ReplaceAllString(strings.ReplaceAll(s, `"public".`, "public."), " "))
}

func encodeGoldenArg(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case *time.Time:
		if x == nil {
			return nil
		}
		return encodeGoldenArg(*x)
	case time.Time:
		return map[string]any{"datetime": pyfmt.Isoformat(x)}
	case *string:
		if x == nil {
			return nil
		}
		return *x
	case []string:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = e
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = encodeGoldenArg(e)
		}
		return out
	}
	return v
}

func normalizedArgs(t *testing.T, args []any) any {
	t.Helper()
	enc := make([]any, len(args))
	for i, a := range args {
		enc[i] = encodeGoldenArg(a)
	}
	b, err := json.Marshal(enc)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func checkPhase4Golden(t *testing.T, name string, got []Statement) {
	t.Helper()
	want := loadPhase4Golden(t, name)
	if len(got) != len(want) {
		t.Fatalf("%s: %d statements, golden has %d", name, len(got), len(want))
	}
	for i := range want {
		if g, w := collapseSQL(got[i].SQL), collapseSQL(want[i].SQL); g != w {
			t.Errorf("%s statement %d SQL:\n got: %s\nwant: %s", name, i+1, g, w)
		}
		if g := normalizedArgs(t, got[i].Args); !reflect.DeepEqual(g, want[i].Args) {
			gb, _ := json.Marshal(g)
			wb, _ := json.Marshal(want[i].Args)
			t.Errorf("%s statement %d args:\n got: %s\nwant: %s", name, i+1, gb, wb)
		}
	}
}

// consolidationGoldens builds, for each consolidation entry of the P4.0 manifest, the
// statements Go sends for the renderer's inputs.
func consolidationGoldens(t *testing.T, s *Store) map[string][]Statement {
	ctx := context.Background()
	facts := []string{"world", "experience"}
	getObs, _ := s.GetMemoriesSQL(ctx, gBank, []string{gObs})
	body, changed, err := mergePendingRefreshTags(`{"type": "consolidation", "pending_refresh_tags": ["b"]}`, []string{"c", "a"})
	if err != nil || !changed {
		t.Fatalf("mergePendingRefreshTags: %v %v", changed, err)
	}
	history, err := ObservationHistorySnapshot{}.JSON()
	if err != nil {
		t.Fatal(err)
	}
	emb := "[0.1,0.2]"
	return map[string][]Statement{
		"fetch_unconsolidated_unscoped": {s.findUnconsolidatedSQL(ctx, gBank, facts, 8, nil)},
		"fetch_unconsolidated_scoped": {
			s.findUnconsolidatedSQL(ctx, gBank, facts, 40, []string{"shared"}),
			s.findUnconsolidatedSQL(ctx, gBank, facts, 40, []string{"builtin-memory:user", "seed:a"}),
		},
		"count_unconsolidated_unscoped": {s.countUnconsolidatedSQL(ctx, gBank, facts, [][]string{nil}, 100000)},
		"count_unconsolidated_scoped":   {s.countUnconsolidatedSQL(ctx, gBank, facts, [][]string{{"shared"}, {"seed:a"}}, 100000)},
		"lock_consolidation_write_set":  append([]Statement{getObs}, s.lockWriteSetSQL(ctx, gBank, []string{gObs, gF1, gF2})...),
		"sources_changed_since_read":    {s.memoriesChangedSinceSQL(ctx, gBank, []string{gF1, gF2})},
		"lock_live_memory_ids":          {s.lockLiveMemoryIDsSQL(ctx, gBank, []string{gF1, gF2})},
		"lock_observation_tags":         {s.lockObservationTagsSQL(ctx, gBank, gObs)},
		"count_observations_with_tags":  {s.countObservationsWithTagsSQL(ctx, gBank, []string{"shared"})},
		"insert_observation": {s.insertObservationSQL(ctx, gTS, gBank, NewObservation{
			ID: uuid.MustParse(gObs), Text: "Alice likes tea.", Embedding: &emb, SourceMemoryIDs: []string{gF1, gF2},
			Tags: []string{"shared"}, EventDate: &gT1, OccurredStart: &gT1, OccurredEnd: &gT2, MentionedAt: &gT2})},
		"rewrite_observation": {s.rewriteObservationSQL(ctx, gTS, gObs, "Alice likes green tea.", &emb,
			[]string{gF1, gF2, gF3}, []string{"shared"}, gBounds)},
		"fold_sources_into_observation": {s.foldSourcesSQL(ctx, gTS, gObs, "Alice likes tea.", "Alice likes tea.", []string{gF3}, gBounds)},
		"fold_observation_into_twin": {
			s.foldTwinReadSQL(ctx, gObs, "Alice likes tea."),
			s.lockLiveMemoryIDsSQL(ctx, gBank, []string{gF1, gF2}),
			s.foldTwinSQL(ctx, gTS, "Alice likes and drinks tea.", gTwin, gObs, "Alice drinks tea.", "Alice likes tea.", []string{gF1}),
		},
		"delete_observation_action":  s.deleteObservationSQL(ctx, gBank, gObs),
		"observation_history_append": s.historyAppendSQL(ctx, gBank, gObs, history, 50),
		"mark_consolidated":          {s.markConsolidatedSQL(ctx, gBank, []string{gF1, gF2}, &gFrozen, false)},
		"mark_consolidated_failed":   {s.markConsolidatedSQL(ctx, gBank, []string{gF1}, &gFrozen, true)},
		"mark_consolidated_requeue":  {s.markConsolidatedSQL(ctx, gBank, []string{gF1}, nil, false)},
		"persist_pending_refresh_tags": {
			s.pendingRefreshTagsSQL(ctx, gOp, true),
			s.pendingRefreshTagsUpdateSQL(ctx, gOp, body),
		},
		"read_pending_refresh_tags": {s.pendingRefreshTagsSQL(ctx, gOp, false)},
	}
}

func TestConsolidationGoldenSQL(t *testing.T) {
	s := New(fq.Names{Configured: "public"})
	cases := consolidationGoldens(t, s)
	if len(cases) != 20 {
		t.Fatalf("%d consolidation goldens, the P4.0 manifest has 20", len(cases))
	}
	for name, got := range cases {
		t.Run(name, func(t *testing.T) { checkPhase4Golden(t, name, got) })
	}
}

func TestObservationHistorySnapshotJSON(t *testing.T) {
	text, start := "Alice likes tea.", "2026-03-01T09:30:00+00:00"
	got, err := ObservationHistorySnapshot{PreviousText: &text, PreviousTags: []string{}, PreviousOccurredStart: &start,
		NewSourceMemoryIDs: []string{gF1}}.JSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"previous_text": "Alice likes tea.", "previous_tags": [], "previous_occurred_start": "2026-03-01T09:30:00+00:00", ` +
		`"previous_occurred_end": null, "previous_mentioned_at": null, "new_source_memory_ids": ["` + gF1 + `"]}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestMergePendingRefreshTags(t *testing.T) {
	for _, c := range []struct {
		payload string
		add     []string
		body    string
		changed bool
	}{
		{`{"type": "consolidation"}`, []string{"b", "a", "b"}, `{"type": "consolidation", "pending_refresh_tags": ["a", "b"]}`, true},
		{`{"pending_refresh_tags": ["a", "b"], "type": "consolidation"}`, []string{"b"}, "", false},
		{`{"pending_refresh_tags": ["é"], "type": "consolidation"}`, []string{"Z"}, `{"pending_refresh_tags": ["Z", "\u00e9"], "type": "consolidation"}`, true},
	} {
		body, changed, err := mergePendingRefreshTags(c.payload, c.add)
		if err != nil || body != c.body || changed != c.changed {
			t.Errorf("merge(%s, %v) = %q, %v, %v; want %q, %v", c.payload, c.add, body, changed, err, c.body, c.changed)
		}
	}
}
