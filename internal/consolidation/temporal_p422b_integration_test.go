//go:build integration

package consolidation

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

var (
	tmEarly = time.Date(2020, 3, 1, 0, 0, 0, 0, time.UTC)
	tmLate  = time.Date(2021, 7, 4, 12, 30, 0, 0, time.UTC)
)

type tmRow struct {
	ID, Text                                 string
	EventDate, OccStart, OccEnd, MentionedAt *time.Time
	Sources                                  []string
}

func (a *applyEnv) tmObservations(bankID string) []tmRow {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), `SELECT id::text, text, event_date, occurred_start, occurred_end, mentioned_at,
        COALESCE(source_memory_ids::text[], '{}') FROM `+a.table("memory_units")+`
        WHERE bank_id = $1 AND fact_type = 'observation' ORDER BY created_at`, bankID)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	var out []tmRow
	for rows.Next() {
		var r tmRow
		if err := rows.Scan(&r.ID, &r.Text, &r.EventDate, &r.OccStart, &r.OccEnd, &r.MentionedAt, &r.Sources); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// tmFact is _retain_fact: a pending fact carrying bounds; undated facts are stamped consolidated
// unless pending is set.
func (a *applyEnv) tmFact(bankID, text string, dated, pending bool) string {
	id := a.insertFact(bankID, text, nil)
	if dated {
		a.exec(`UPDATE `+a.table("memory_units")+` SET event_date = $2, occurred_start = $2, occurred_end = $3, mentioned_at = $3
            WHERE id = $1`, id, tmEarly, tmLate)
	}
	if !pending {
		a.exec(`UPDATE `+a.table("memory_units")+` SET consolidated_at = now() WHERE id = $1`, id)
	}
	return id
}

// tmObservation is _execute_create_action on undated sources: event_date and mentioned_at stamped
// at consolidation time, the occurred interval given or NULL.
func (a *applyEnv) tmObservation(bankID, text string, sources []string, start, end *time.Time) string {
	id := ids.NewUUID().String()
	a.exec(`INSERT INTO `+a.table("memory_units")+` (id, bank_id, text, fact_type, source_memory_ids, proof_count, event_date,
        mentioned_at, occurred_start, occurred_end, tags) VALUES ($1, $2, $3, 'observation', $4::uuid[], $5, now(), now(), $6, $7, '{}')`,
		id, bankID, text, sources, len(sources), start, end)
	return id
}

func sameTime(a *time.Time, b time.Time) bool { return a != nil && a.Equal(b) }

// TestTemporalMergeUpstream ports the database cases of test_consolidation_temporal_merge.py.
func TestTemporalMergeUpstream(t *testing.T) {
	a := newApplyEnv(t)
	ctx := context.Background()

	t.Run("DedupCreateFoldWidensBoundsOfTheTwin", func(t *testing.T) {
		a.t = t
		b := a.bank("test-temporal-fold")
		undated := a.tmFact(b, "Alice moved to Berlin for work.", false, false)
		obsID := a.tmObservation(b, "Alice moved to Berlin for work.", []string{undated}, nil, nil)
		dated := a.tmFact(b, "Alice relocated to Berlin for a new job.", true, true)
		mems := a.memories(b)
		p := a.pass(b, nil, createPerFact(mems, "Alice relocated to Berlin for a new job."))
		p.Config.DedupThreshold = 0.5
		p.DedupLLM = &fakeLLM{content: []any{decisionMap("action", "merge", "text", "Alice moved to Berlin for a new job.", "reason", "test")}}
		p.Probe = func(context.Context, recall.UnifiedQuery) ([]*recall.RetrievalResult, error) {
			return []*recall.RetrievalResult{obs("Alice moved to Berlin for work.", 0.9, obsID)}, nil
		}
		if _, err := p.Process(ctx, mems, nil, nil); err != nil {
			t.Fatal(err)
		}
		rows := a.tmObservations(b)
		if len(rows) != 1 || rows[0].ID != obsID {
			t.Fatalf("the CREATE should have folded into the twin, not inserted: %+v", rows)
		}
		f := rows[0]
		if !slices.Contains(f.Sources, dated) {
			t.Fatalf("the dated fact must be cited by the survivor: %v", f.Sources)
		}
		if !sameTime(f.OccStart, tmEarly) || !sameTime(f.OccEnd, tmLate) || !sameTime(f.EventDate, tmEarly) {
			t.Fatalf("bounds %v %v %v", f.OccStart, f.OccEnd, f.EventDate)
		}
		if f.MentionedAt == nil || !f.MentionedAt.After(tmLate) {
			t.Fatalf("mentioned_at keeps the later stamped value, got %v", f.MentionedAt)
		}
	})

	t.Run("UpdateWidensBoundsFromItsSourceFacts", func(t *testing.T) {
		a.t = t
		b := a.bank("test-temporal-update")
		undated := a.tmFact(b, "Bob plays the cello.", false, false)
		obsID := a.tmObservation(b, "Bob plays the cello.", []string{undated}, nil, nil)
		stamped := a.tmObservations(b)[0]
		dated := a.tmFact(b, "Bob joined a string quartet.", true, true)
		mems := a.memories(b)
		res := emptyResult()
		res.Updates = []*core.UpdateAction{{ObservationID: obsID, Text: "Bob plays the cello in a string quartet.", SourceFactIDs: []string{dated}}}
		if _, err := a.pass(b, []*recall.RetrievalResult{observationResult(a, b, obsID)}, res).Process(ctx, mems, nil, nil); err != nil {
			t.Fatal(err)
		}
		u := a.tmObservations(b)[0]
		if u.Text != "Bob plays the cello in a string quartet." {
			t.Fatalf("the update must have landed: %q", u.Text)
		}
		if !sameTime(u.OccStart, tmEarly) || !sameTime(u.OccEnd, tmLate) || !sameTime(u.EventDate, tmEarly) {
			t.Fatalf("bounds %v %v %v", u.OccStart, u.OccEnd, u.EventDate)
		}
		if u.MentionedAt == nil || !u.MentionedAt.Equal(*stamped.MentionedAt) {
			t.Fatalf("the stamped mention is later than the source's: %v vs %v", u.MentionedAt, stamped.MentionedAt)
		}
	})

	t.Run("DedupUpdateFoldUnionsTheBoundsOfBothRows", func(t *testing.T) {
		a.t = t
		b := a.bank("test-temporal-updfold")
		twinFact := a.tmFact(b, "Carla ran the Rome marathon.", false, false)
		updatedFact := a.tmFact(b, "Carla trains every morning.", false, false)
		twinText := "Carla ran the Rome marathon."
		updatedText := "Carla trains every morning and ran the Rome marathon."
		early, late := tmEarly, tmLate
		twinID := a.tmObservation(b, twinText, []string{twinFact}, &early, nil)
		updatedID := a.tmObservation(b, updatedText, []string{updatedFact}, nil, &late)
		p := a.pass(b, nil, emptyResult())
		o := DedupOutcome{BestID: twinID, BestText: twinText, MergedText: twinText, ShouldMerge: true}
		if err := p.inTransaction(ctx, func(ctx context.Context, c *tx.Conn) error {
			_, err := ApplyDedupUpdateFold(ctx, c, a.store, p.Config.TextSearch, b, 0.5, o, updatedID, updatedText, p.executeDelete)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		rows := a.tmObservations(b)
		if len(rows) != 1 || rows[0].ID != twinID {
			t.Fatalf("the folded-from row must be gone: %+v", rows)
		}
		if !sameTime(rows[0].OccStart, tmEarly) || !sameTime(rows[0].OccEnd, tmLate) {
			t.Fatalf("bounds %v %v", rows[0].OccStart, rows[0].OccEnd)
		}
		if !slices.Contains(rows[0].Sources, updatedFact) {
			t.Fatalf("sources %v", rows[0].Sources)
		}
	})
}
