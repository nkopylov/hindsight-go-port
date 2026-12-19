// Package consolidation is the consolidation pass over one batch of facts: the LLM layer (one call
// per batch with a single re-ask, the outer attempt ladder), the semantic dedup of the resulting
// actions and their connection-free preparation.
package consolidation

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// DedupTopK is how many observations the dedup probe reads.
const DedupTopK = 5

const dedupTitle = "_DedupDecision"

// DedupDecision is the focused merge-or-keep verdict on one near-twin pair.
type DedupDecision struct {
	Action string
	Reason string
	Text   string
}

// ModelDumpJSON is the verdict as compact model JSON.
func (d DedupDecision) ModelDumpJSON() string {
	m := pyjson.NewOrderedMap()
	m.Set("action", d.Action)
	m.Set("reason", d.Reason)
	m.Set("text", d.Text)
	s, _ := pyjson.Dumps(m, pyjson.Options{Separators: &[2]string{",", ":"}})
	return s
}

// NormalizeDedupAction is the action field's validator: "merge" or "keep" in any case and
// surrounding whitespace, anything else "keep" with a warning.
func NormalizeDedupAction(v any) string {
	if s, ok := v.(string); ok {
		if n := strings.ToLower(pyfmt.Strip(s)); n == "merge" || n == "keep" {
			return n
		}
	}
	r, _ := pyfmt.Repr(reprValue(v))
	slog.Warn(fmt.Sprintf("Invalid consolidation dedup action %s; defaulting to keep", r))
	return "keep"
}

func reprValue(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		d := make(pyfmt.Dict, 0, x.Len())
		for k, e := range x.All() {
			d = append(d, pyfmt.Item{Key: k, Value: reprValue(e)})
		}
		return d
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = reprValue(e)
		}
		return out
	}
	return v
}

// ValidateDedupDecision is the verdict model's lax validation of a decoded reply.
func ValidateDedupDecision(v any) (DedupDecision, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return DedupDecision{}, &pyerrors.ValidationError{Title: dedupTitle, Errors: []pyerrors.LineError{{
			Type: "model_type", Msg: "Input should be a valid dictionary or instance of " + dedupTitle, Input: reprValue(v)}}}
	}
	d := DedupDecision{Action: "keep"}
	var errs []pyerrors.LineError
	if a, ok := m.Get("action"); ok {
		d.Action = NormalizeDedupAction(a)
	}
	for _, f := range []struct {
		key string
		dst *string
	}{{"reason", &d.Reason}, {"text", &d.Text}} {
		x, ok := m.Get(f.key)
		if !ok {
			continue
		}
		s, isStr := x.(string)
		if !isStr {
			errs = append(errs, pyerrors.LineError{Loc: []any{f.key}, Type: "string_type",
				Msg: "Input should be a valid string", Input: reprValue(x)})
			continue
		}
		*f.dst = s
	}
	if len(errs) > 0 {
		return DedupDecision{}, &pyerrors.ValidationError{Title: dedupTitle, Errors: errs}
	}
	return d, nil
}

// DedupDecisionFromResponse reads a dedup reply: a verdict, JSON text or a decoded object; one
// that does not validate is "keep".
func DedupDecisionFromResponse(raw any) DedupDecision {
	if d, ok := raw.(DedupDecision); ok {
		return d
	}
	v := raw
	var err error
	if s, ok := raw.(string); ok {
		if v, err = pyjson.Loads([]byte(s)); err != nil {
			err = &pyerrors.Error{Class: "ValidationError", Msg: "Invalid JSON: " + err.Error()}
		}
	}
	var d DedupDecision
	if err == nil {
		d, err = ValidateDedupDecision(v)
	}
	if err != nil {
		r, _ := pyfmt.Repr(reprValue(raw))
		slog.Warn(fmt.Sprintf("Invalid consolidation dedup response %s; defaulting to keep: %s", r, err))
		return DedupDecision{Action: "keep", Reason: "invalid structured response"}
	}
	return d
}

// dedupFormat is the verdict model as a response format: the provider validates the reply into
// a DedupDecision.
type dedupFormat struct{ *jsonschema.Schema }

func (dedupFormat) Validate(v any) (any, error) { return ValidateDedupDecision(v) }

// DedupFormat is the response format of the dedup call.
func DedupFormat() llm.ResponseFormat { return dedupFormat{jsonschema.ConsolidationDedup()} }

// DedupActive reports whether semantic dedup runs: a threshold below 1.0 on Postgres.
func DedupActive(c *Config) bool {
	if c == nil || c.DedupThreshold >= 1.0 {
		return false
	}
	return c.DatabaseBackend != "oracle"
}

// DuplicateCreateTarget names what a create's text duplicates verbatim (whitespace aside): an
// observation the model was shown, or an update of the same response; "" for a novel text.
func DuplicateCreateTarget(createText string, shownByText map[string]string, updateTexts map[string]bool) string {
	norm := core.NormObsText(createText)
	if id, ok := shownByText[norm]; ok {
		return "shown observation " + prefix8(id)
	}
	if updateTexts[norm] {
		return "an UPDATE in this response"
	}
	return ""
}

func prefix8(s string) string {
	if r := []rune(s); len(r) > 8 {
		return string(r[:8])
	}
	return s
}

// DedupOutcome is one probe's result: the nearest observation at or above the threshold (BestID
// "" for none), its text at probe time, and the merged text when the verdict was merge.
type DedupOutcome struct {
	BestID      string
	BestText    string
	MergedText  string
	ShouldMerge bool
}

// ProbeFunc runs the dedup probe's recall and returns the observation semantic arm.
type ProbeFunc func(ctx context.Context, q recall.UnifiedQuery) ([]*recall.RetrievalResult, error)

// Dedup is what one adjudication runs on.
type Dedup struct {
	BankID string
	Config *Config
	LLM    LLM
	Embed  Embedder
	Probe  ProbeFunc
}

// Adjudicate probes the observations nearest to anchorText (embedded here when anchorVec is
// "") and asks the LLM whether the best one at or above the threshold states the same fact.
// excludeID skips the anchor's own row.
func (d *Dedup) Adjudicate(ctx context.Context, anchorText, anchorVec string, tagList []string, excludeID string) (DedupOutcome, error) {
	threshold := d.Config.DedupThreshold
	if anchorVec == "" {
		vecs, err := d.Embed.Embed(ctx, []string{anchorText}, embeddings.Document)
		if err != nil {
			return DedupOutcome{}, err
		}
		if len(vecs) == 0 {
			return DedupOutcome{}, nil
		}
		anchorVec = pyfmt.ReprFloatList(vecs[0])
	}
	match := tags.Any
	if len(tagList) > 0 {
		match = tags.AllStrict
	}
	results, err := d.Probe(ctx, recall.UnifiedQuery{BankID: d.BankID, FactTypes: []string{"observation"},
		QueryEmbedding: anchorVec, QueryText: anchorText, Limit: DedupTopK, TemporalSemanticThreshold: 0.1,
		Filter: recall.Filter{Tags: tagList, TagsMatch: match}, EnableTextSearch: true})
	if err != nil {
		return DedupOutcome{}, err
	}
	var best DedupOutcome
	bestSim := threshold
	for _, r := range results {
		if excludeID != "" && r.ID == excludeID {
			continue
		}
		sim := 0.0
		if r.Similarity != nil {
			sim = *r.Similarity
		}
		if sim >= bestSim {
			best.BestID, best.BestText, bestSim = r.ID, r.Text, sim
		}
	}
	if best.BestID == "" {
		return DedupOutcome{}, nil
	}
	prompt, err := cprompts.DedupPrompt(anchorText, best.BestText)
	if err != nil {
		return DedupOutcome{}, err
	}
	res, err := d.LLM.Call(ctx, llm.Request{Messages: []llm.Message{{Role: "user", Content: prompt}},
		ResponseFormat: DedupFormat(), Temperature: d.Config.Temperature, Scope: "consolidation_dedup",
		StrictSchema: &d.Config.StrictSchema})
	if err != nil {
		return DedupOutcome{}, err
	}
	decision := DedupDecisionFromResponse(res.Content)
	if decision.Action != "merge" {
		return best, nil
	}
	best.ShouldMerge = true
	if best.MergedText = pyfmt.Strip(llm.SanitizeText(decision.Text)); best.MergedText == "" {
		best.MergedText = best.BestText
	}
	return best, nil
}

// FoldStore is the store surface of the dedup folds.
type FoldStore interface {
	FilterLiveSourceMemories(ctx context.Context, c *tx.Conn, bankID string, sourceIDs []string) ([]string, error)
	FoldSourcesIntoObservation(ctx context.Context, c *tx.Conn, ts pg.TextSearch, observationID, expectedText, mergedText string, sourceIDs []string, b pg.TemporalBounds) (bool, error)
	FoldObservationIntoTwin(ctx context.Context, c *tx.Conn, ts pg.TextSearch, bankID, observationID, observationText, twinID, twinText, mergedText string) (bool, error)
}

// ApplyDedupCreateFold folds a create the adjudicator called a duplicate into its twin, inside
// the caller's transaction: the create's live sources, its dates and the merged text. It returns
// the twin's id and the folded sources, or "" when the create must be inserted after all.
func ApplyDedupCreateFold(ctx context.Context, c *tx.Conn, s FoldStore, ts pg.TextSearch, bankID string, o DedupOutcome,
	createSourceIDs []string, bounds core.TemporalBounds) (string, []string, error) {
	if !o.ShouldMerge || o.BestID == "" {
		return "", nil, nil
	}
	live, err := s.FilterLiveSourceMemories(ctx, c, bankID, createSourceIDs)
	if err != nil || len(live) == 0 {
		return "", nil, err
	}
	folded, err := s.FoldSourcesIntoObservation(ctx, c, ts, o.BestID, o.BestText, o.MergedText, live, pgBounds(bounds))
	if err != nil {
		return "", nil, err
	}
	if !folded {
		slog.Debug(fmt.Sprintf("[CONSOLIDATION] dedup-merge target %s vanished before fold; proceeding with CREATE", prefix8(o.BestID)))
		return "", nil, nil
	}
	return o.BestID, live, nil
}

// ApplyDedupUpdateFold folds a just-rewritten observation into the twin the adjudicator matched
// it to and deletes it with deleteAction, inside the caller's transaction; true when the row was
// folded away.
func ApplyDedupUpdateFold(ctx context.Context, c *tx.Conn, s FoldStore, ts pg.TextSearch, bankID string, threshold float64,
	o DedupOutcome, updatedID, updatedText string, deleteAction func(ctx context.Context, c *tx.Conn, observationID string) error) (bool, error) {
	if !o.ShouldMerge || o.BestID == "" {
		return false, nil
	}
	folded, err := s.FoldObservationIntoTwin(ctx, c, ts, bankID, updatedID, updatedText, o.BestID, o.BestText, o.MergedText)
	if err != nil || !folded {
		return false, err
	}
	if err := deleteAction(ctx, c, updatedID); err != nil {
		return false, err
	}
	slog.Info(fmt.Sprintf("[CONSOLIDATION] dedup-merged updated observation %s into %s (cosine>=%.2f)",
		prefix8(updatedID), prefix8(o.BestID), threshold))
	return true, nil
}

func pgBounds(b core.TemporalBounds) pg.TemporalBounds {
	return pg.TemporalBounds{EventDate: dtTime(b.EventDate), OccurredStart: dtTime(b.OccurredStart),
		OccurredEnd: dtTime(b.OccurredEnd), MentionedAt: dtTime(b.MentionedAt)}
}
