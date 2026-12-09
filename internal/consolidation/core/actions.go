package core

import (
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// ObservationChange is one existing observation a fact's answer entry judges.
type ObservationChange struct {
	ObservationID    string `json:"observation_id"`
	ObservationAbout string `json:"observation_about"`
	Effect           string `json:"effect"`
	ObservationText  string `json:"observation_text"`
	Text             string `json:"text"`
}

// FactDecision is one answer entry: everything one new fact does.
type FactDecision struct {
	FactID     string              `json:"fact_id"`
	About      string              `json:"about"`
	Kind       string              `json:"kind"`
	Existing   []ObservationChange `json:"existing"`
	Adds       string              `json:"adds"`
	New        []string            `json:"new"`
	SameAsFact *string             `json:"same_as_fact"`
}

// DeleteAction is one delete from an answer.
type DeleteAction struct {
	ObservationID string  `json:"observation_id"`
	MergedInto    *string `json:"merged_into"`
	Reason        string  `json:"reason"`
}

// FactBatchResponse is a validated consolidation answer.
type FactBatchResponse struct {
	Facts   []FactDecision `json:"facts"`
	Deletes []DeleteAction `json:"deletes"`
}

// ApplyValidators applies the answer models' field validators to decoded values: change texts
// sanitized, each fact's new texts sanitized with blank ones dropped, nil lists made empty.
func (r *FactBatchResponse) ApplyValidators() {
	if r.Facts == nil {
		r.Facts = []FactDecision{}
	}
	if r.Deletes == nil {
		r.Deletes = []DeleteAction{}
	}
	for i := range r.Facts {
		f := &r.Facts[i]
		if f.Existing == nil {
			f.Existing = []ObservationChange{}
		}
		for k := range f.Existing {
			f.Existing[k].Text = llm.SanitizeText(f.Existing[k].Text)
		}
		kept := []string{}
		for _, t := range f.New {
			if t = llm.SanitizeText(t); pyfmt.Strip(t) != "" {
				kept = append(kept, t)
			}
		}
		f.New = kept
	}
}

// WithRealIDs maps the prompt's short ids (F1, O1) back to real ones, in place; an id realID does
// not know is kept.
func (r *FactBatchResponse) WithRealIDs(realID map[string]string) *FactBatchResponse {
	real := func(x string) string {
		if v, ok := realID[pyfmt.Strip(x)]; ok {
			return v
		}
		return x
	}
	for i := range r.Facts {
		f := &r.Facts[i]
		f.FactID = real(f.FactID)
		if f.SameAsFact != nil && *f.SameAsFact != "" {
			v := real(*f.SameAsFact)
			f.SameAsFact = &v
		}
		for k := range f.Existing {
			f.Existing[k].ObservationID = real(f.Existing[k].ObservationID)
		}
	}
	for i := range r.Deletes {
		d := &r.Deletes[i]
		d.ObservationID = real(d.ObservationID)
		if d.MergedInto != nil && *d.MergedInto != "" {
			v := real(*d.MergedInto)
			d.MergedInto = &v
		}
	}
	return r
}

// CreateAction is a new observation.
type CreateAction struct {
	Text          string   `json:"text"`
	SourceFactIDs []string `json:"source_fact_ids"`
	Reason        string   `json:"reason"`
}

// UpdateAction is a rewrite of an existing observation.
type UpdateAction struct {
	ObservationID string   `json:"observation_id"`
	Reason        string   `json:"reason"`
	Text          string   `json:"text"`
	SourceFactIDs []string `json:"source_fact_ids"`
}

// SkipAction is a fact the model judged momentary.
type SkipAction struct {
	FactID string `json:"fact_id"`
}

// BatchActions are the writes an answer stands for.
type BatchActions struct {
	Creates []*CreateAction `json:"creates"`
	Updates []*UpdateAction `json:"updates"`
	Deletes []DeleteAction  `json:"deletes"`
	Skips   []SkipAction    `json:"skips"`
}

// FactNote is one batch fact and its earlier-state note ("<date>: <sentence>"), in listing order.
type FactNote struct {
	FactID string
	Note   string
}

func cite(ids *[]string, factID string) {
	if !slices.Contains(*ids, factID) {
		*ids = append(*ids, factID)
	}
}

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

// ToActions turns the answer (with real ids) into creates, updates, deletes and skips; it fills
// missing fact ids by position and edits the answer's entries as it goes. poolText is the recalled
// observations' text by id; statedAfter(fact, obs) says the observation was stated after the fact,
// marked(fact, obs) that the prompt told the model so. A fact whose change needs its note but is
// missing from earlierStates raises KeyError.
func (r *FactBatchResponse) ToActions(poolText map[string]string, earlierStates []FactNote,
	statedAfter, marked func(factID, obsID string) bool) (*BatchActions, error) {
	factIDs := make([]string, len(earlierStates))
	noteOf := map[string]string{}
	for i, n := range earlierStates {
		factIDs[i] = n.FactID
		noteOf[n.FactID] = n.Note
	}
	if len(r.Facts) == len(factIDs) {
		for i := range r.Facts {
			if r.Facts[i].FactID == "" {
				r.Facts[i].FactID = factIDs[i]
			}
		}
	}
	notes := map[string][]string{}
	heads := map[string]string{}
	creates := map[string]*CreateAction{}
	out := &BatchActions{Creates: []*CreateAction{}, Updates: []*UpdateAction{}, Deletes: r.Deletes, Skips: []SkipAction{}}
	if out.Deletes == nil {
		out.Deletes = []DeleteAction{}
	}
	updates := map[string]*UpdateAction{}
	for fi := range r.Facts {
		f := &r.Facts[fi]
		if f.FactID == "" {
			continue
		}
		if f.Kind == "momentary" {
			out.Skips = append(out.Skips, SkipAction{FactID: f.FactID})
			continue
		}
		history := false
		for _, change := range f.Existing {
			oid := change.ObservationID
			current, inPool := poolText[oid]
			if change.Effect != "repeats" && change.Effect != "changes" && change.Effect != "ends" {
				continue
			}
			if !inPool && slices.Contains(factIDs, oid) && pyfmt.Strip(change.Text) != "" && change.Effect != "repeats" {
				f.New = append([]string{change.Text}, f.New...)
				f.Adds = "yes"
				continue
			}
			if !inPool {
				copied := map[string]bool{}
				for _, t := range []string{pyfmt.Strip(change.ObservationText), pyfmt.Strip(change.Text)} {
					if t != "" {
						copied[t] = true
					}
				}
				for _, c := range out.Creates {
					if copied[pyfmt.Strip(c.Text)] {
						if change.Effect == "repeats" {
							cite(&c.SourceFactIDs, f.FactID)
						}
						break
					}
				}
				continue
			}
			earlier := updates[oid]
			base := current
			if earlier != nil {
				base = earlier.Text
			}
			later := statedAfter(f.FactID, oid)
			var text string
			switch {
			case change.Effect == "repeats" || later && !marked(f.FactID, oid):
				text = base
			case later:
				history = true
				note, ok := noteOf[f.FactID]
				if !ok {
					return nil, &pyval.Exception{Class: "KeyError", Msg: pyval.Repr(f.FactID)}
				}
				notes[oid] = append(notes[oid], "("+note+")")
				head, ok := heads[oid]
				if !ok {
					head = base
					heads[oid] = head
				}
				text = WithEarlierStates(head, notes[oid])
			case pyfmt.Strip(change.Text) == "":
				text = base
			default:
				text = change.Text
			}
			if earlier != nil {
				cite(&earlier.SourceFactIDs, f.FactID)
				earlier.Text = text
				continue
			}
			u := &UpdateAction{
				ObservationID: oid,
				Text:          llm.SanitizeText(text),
				SourceFactIDs: []string{f.FactID},
				Reason: change.Effect + ": " + pyval.Repr(f.About) + " / " + pyval.Repr(change.ObservationAbout) +
					", later: " + pyBool(later),
			}
			updates[oid] = u
			out.Updates = append(out.Updates, u)
		}
		var own []string
		if !history && f.Adds != "no" {
			own = f.New
		}
		for _, text := range own {
			c := &CreateAction{Text: llm.SanitizeText(text), SourceFactIDs: []string{f.FactID}, Reason: "about " + pyval.Repr(f.About)}
			if _, ok := creates[f.FactID]; !ok {
				creates[f.FactID] = c
			}
			out.Creates = append(out.Creates, c)
		}
		if len(own) == 0 && f.SameAsFact != nil && *f.SameAsFact != "" {
			if twin := creates[*f.SameAsFact]; twin != nil {
				cite(&twin.SourceFactIDs, f.FactID)
			}
		}
	}
	return out, nil
}
