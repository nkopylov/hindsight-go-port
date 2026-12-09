package consolidation

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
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
	// FactTime and ObsTime are each row's latest known time, nil when it has none.
	FactTime, ObsTime map[string]*pyiso.DateTime
	// NewestFact is the latest FactTime, nil when no fact has one.
	NewestFact *pyiso.DateTime
}

// Messages is the request's [system, user] message pair.
func (b *Batch) Messages() []llm.Message {
	return []llm.Message{{Role: "system", Content: b.System}, {Role: "user", Content: b.User}}
}

func after(a, b *pyiso.DateTime) bool {
	return a != nil && b != nil && a.Time().After(b.Time())
}

// BuildBatch builds the consolidation request of a batch.
func BuildBatch(in BatchInput) (*Batch, error) {
	tz, err := BankTimezone(in.Config.DefaultTimezone)
	if err != nil {
		return nil, err
	}
	b := &Batch{FactTime: map[string]*pyiso.DateTime{}, ObsTime: map[string]*pyiso.DateTime{}, RealID: map[string]string{}}
	for _, o := range in.Observations {
		if b.ObsTime[o.ID], err = core.LatestTime(o.all()...); err != nil {
			return nil, err
		}
	}
	for _, m := range in.Memories {
		if b.FactTime[m.ID], err = core.LatestTime(m.all()...); err != nil {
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
	for _, m := range in.Memories {
		if t := b.FactTime[m.ID]; t != nil && (b.NewestFact == nil || after(t, b.NewestFact)) {
			b.NewestFact = t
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
		var all []any
		for _, m := range in.Memories {
			all = append(all, m.all()...)
		}
		newestInput, err := core.LatestTime(all...)
		if err != nil {
			return nil, err
		}
		list, err := ObservationsForLLM(in.Observations, in.SourceFacts, newestInput, tz)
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
			ft := b.FactTime[m.ID]
			shown := make([]string, len(ids))
			for k, oid := range ids {
				shown[k] = short(oid)
				if after(b.ObsTime[oid], ft) {
					shown[k] += " (stated after this fact)"
				}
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
// id, text, proof_count, the known times, newer_than_input_facts when the observation is newer
// than every input fact, and its known source facts.
func ObservationsForLLM(obs []Observation, sources map[string]SourceFact, newestInputFact *pyiso.DateTime,
	tz *time.Location) ([]*pyjson.OrderedMap, error) {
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
		obsTime, err := core.LatestTime(o.all()...)
		if err != nil {
			return nil, err
		}
		if after(obsTime, newestInputFact) {
			d.Set("newer_than_input_facts", true)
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
