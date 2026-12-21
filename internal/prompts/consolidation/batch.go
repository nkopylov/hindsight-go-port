package consolidation

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Times are the stored times of a row; each is what core.AsDT accepts (nil, an ISO string,
// time.Time or pyiso.DateTime).
type Times struct {
	OccurredStart, OccurredEnd, MentionedAt any
}

func (t Times) all() []any { return []any{t.OccurredStart, t.OccurredEnd, t.MentionedAt} }

// Memory is one new fact of the batch.
type Memory struct {
	ID   string
	Text string
	Times
}

// Observation is one existing observation of the recall pool.
type Observation struct {
	ID            string
	Text          string
	SourceFactIDs []string
	Times
}

// SourceFact is a fact behind a pooled observation, as recall returned it.
type SourceFact struct {
	Text string
	Times
}

// BatchConfig is the bank configuration the request reads; "" means unset.
type BatchConfig struct {
	OutputLanguage      string
	ObservationsMission string
	DefaultTimezone     string
}

// BatchInput is one LLM batch: the facts, the pooled observations with their source facts, the
// scope's capacity (RemainingSlots nil when uncapped) and each fact's closest observations.
type BatchInput struct {
	Memories        []Memory
	Observations    []Observation
	SourceFacts     map[string]SourceFact
	Config          BatchConfig
	RemainingSlots  *int
	MaxObservations int
	Closest         map[string][]string
}

// Batch is the request for one batch and what mapping its answer back needs.
type Batch struct {
	System, User string
	// Ordered is the batch's facts oldest first, the order of the F aliases.
	Ordered []Memory
	// FactIDs is the aliases of Ordered, the fact_id enum of the response schema.
	FactIDs []string
	// RealID maps an alias back to its id.
	RealID map[string]string
	// FactTime is each fact's mentioned_at at full precision, nil when unknown: the order of
	// the F aliases and the date of its earlier-state note.
	FactTime map[string]*pyiso.DateTime
	// FactSaid and ObsSaid are each row's mentioned_at to the minute, what "stated after" compares.
	FactSaid, ObsSaid map[string]*pyiso.DateTime
}

// Messages is the request's [system, user] message pair.
func (b *Batch) Messages() []llm.Message {
	return []llm.Message{{Role: "system", Content: b.System}, {Role: "user", Content: b.User}}
}

func after(a, b *pyiso.DateTime) bool {
	return a != nil && b != nil && a.Time().After(b.Time())
}

// StatedAfter says the observation was stated after the fact; ids are real ones.
func (b *Batch) StatedAfter(factID, obsID string) bool {
	return after(b.ObsSaid[obsID], b.FactSaid[factID])
}

// BlankCorrections lists each change or end of a pool observation, by a fact not older than it,
// that has no new text; the answer still carries the short ids.
func (b *Batch) BlankCorrections(answer *core.FactBatchResponse) []string {
	real := func(id string) string {
		if v, ok := b.RealID[pyfmt.Strip(id)]; ok {
			return v
		}
		return id
	}
	var out []string
	for _, f := range answer.Facts {
		if f.Kind == "momentary" {
			continue
		}
		for _, c := range f.Existing {
			if c.Effect != "changes" && c.Effect != "ends" || pyfmt.Strip(c.Text) != "" {
				continue
			}
			oid := real(c.ObservationID)
			if _, ok := b.ObsSaid[oid]; !ok || b.StatedAfter(real(f.FactID), oid) {
				continue
			}
			fid := f.FactID
			if fid == "" {
				fid = "(no fact_id)"
			}
			out = append(out, "- fact "+fid+", observation "+c.ObservationID+": effect is "+pyval.Repr(c.Effect)+
				" but text is empty; write the observation's full new text")
		}
	}
	return out
}

// BuildBatch builds the consolidation request of a batch.
func BuildBatch(in BatchInput) (*Batch, error) {
	tz, err := BankTimezone(in.Config.DefaultTimezone)
	if err != nil {
		return nil, err
	}
	b := &Batch{FactTime: map[string]*pyiso.DateTime{}, FactSaid: map[string]*pyiso.DateTime{},
		ObsSaid: map[string]*pyiso.DateTime{}, RealID: map[string]string{}}
	for _, m := range in.Memories {
		if b.FactTime[m.ID], err = core.AsDT(m.MentionedAt); err != nil {
			return nil, err
		}
	}
	b.Ordered = slices.Clone(in.Memories)
	slices.SortStableFunc(b.Ordered, func(x, y Memory) int {
		tx, ty := b.FactTime[x.ID], b.FactTime[y.ID]
		switch {
		case tx == nil && ty == nil:
			return 0
		case tx == nil:
			return -1
		case ty == nil:
			return 1
		}
		return tx.Time().Compare(ty.Time())
	})
	for _, o := range in.Observations {
		if b.ObsSaid[o.ID], err = core.StatedAt(o.MentionedAt); err != nil {
			return nil, err
		}
	}
	for _, m := range in.Memories {
		if b.FactSaid[m.ID], err = core.StatedAt(m.MentionedAt); err != nil {
			return nil, err
		}
	}
	alias := map[string]string{}
	for i, m := range b.Ordered {
		alias[m.ID] = fmt.Sprintf("F%d", i+1)
	}
	for i, o := range in.Observations {
		alias[o.ID] = fmt.Sprintf("O%d", i+1)
	}
	for real, short := range alias {
		b.RealID[short] = real
	}
	short := func(id string) string {
		if s, ok := alias[id]; ok {
			return s
		}
		return id
	}

	observationsText := "[]"
	if len(in.Observations) > 0 {
		list, err := ObservationsForLLM(in.Observations, in.SourceFacts, tz)
		if err != nil {
			return nil, err
		}
		lines := make([]string, len(list))
		for i, o := range list {
			id, _ := o.Get("id")
			o.Set("id", short(id.(string)))
			if lines[i], err = pyjson.Dumps(o, pyjson.Options{}); err != nil {
				return nil, err
			}
		}
		observationsText = "[\n" + strings.Join(lines, ",\n") + "\n]"
	}

	factLines := make([]string, len(b.Ordered))
	for i, m := range b.Ordered {
		line := "[" + short(m.ID) + "] " + m.Text
		var parts []string
		for k, v := range m.all() {
			shown, err := PromptTime(v, tz)
			if err != nil {
				return nil, err
			}
			if shown != "" {
				parts = append(parts, timeKeys[k]+"="+shown)
			}
		}
		if len(parts) > 0 {
			line += " (" + strings.Join(parts, ", ") + ")"
		}
		if ids := in.Closest[m.ID]; len(ids) > 0 {
			shown := make([]string, len(ids))
			for k, oid := range ids {
				shown[k] = short(oid)
			}
			line += "\n  closest existing observations: " + strings.Join(shown, ", ")
		}
		factLines[i] = line
		b.FactIDs = append(b.FactIDs, short(m.ID))
	}

	if b.System, err = SystemPrompt(in.Config.OutputLanguage); err != nil {
		return nil, err
	}
	note := CapacityNote(in.RemainingSlots, in.MaxObservations, len(in.Memories))
	b.User, err = Input(strings.Join(factLines, "\n"), observationsText, in.Config.ObservationsMission, note, in.Config.DefaultTimezone)
	if err != nil {
		return nil, err
	}
	return b, nil
}

var timeKeys = [...]string{"occurred_start", "occurred_end", "mentioned_at"}

// CapacityNote is the user message's capacity constraint for a capped scope, or "".
func CapacityNote(remaining *int, maxObservations, batchSize int) string {
	if remaining == nil || maxObservations < 0 {
		return ""
	}
	if *remaining == 0 {
		return fmt.Sprintf("OBSERVATION LIMIT REACHED (%d/%d). ", maxObservations, maxObservations) +
			"Write no `new` sentences (set `adds` to \"no\"): a fact that repeats, changes or ends no " +
			"existing observation is not recorded."
	}
	if *remaining <= batchSize {
		return fmt.Sprintf("This scope has %d observation slot(s) remaining (out of %d): at most %d `new` ",
			*remaining, maxObservations, *remaining) +
			"sentences in total. Prefer changing an existing observation when the fact touches one."
	}
	return ""
}

// ObservationsForLLM is the pooled observations as the prompt shows them, ids not yet aliased:
// id, text, proof_count, the known times and its known source facts.
func ObservationsForLLM(obs []Observation, sources map[string]SourceFact, tz *time.Location) ([]*pyjson.OrderedMap, error) {
	out := make([]*pyjson.OrderedMap, 0, len(obs))
	for _, o := range obs {
		var unique []string
		for _, id := range o.SourceFactIDs {
			if !slices.Contains(unique, id) {
				unique = append(unique, id)
			}
		}
		d := pyjson.NewOrderedMap()
		d.Set("id", o.ID)
		d.Set("text", o.Text)
		d.Set("proof_count", int64(max(len(unique), 1)))
		if err := setTimes(d, o.Times, tz); err != nil {
			return nil, err
		}
		var mems []any
		for _, sid := range unique {
			sf, ok := sources[sid]
			if !ok {
				continue
			}
			s := pyjson.NewOrderedMap()
			s.Set("text", sf.Text)
			if err := setTimes(s, sf.Times, tz); err != nil {
				return nil, err
			}
			mems = append(mems, s)
		}
		if len(mems) > 0 {
			d.Set("source_memories", mems)
		}
		out = append(out, d)
	}
	return out, nil
}

func setTimes(d *pyjson.OrderedMap, t Times, tz *time.Location) error {
	for k, v := range t.all() {
		shown, err := PromptTime(v, tz)
		if err != nil {
			return err
		}
		if shown != "" {
			d.Set(timeKeys[k], shown)
		}
	}
	return nil
}
