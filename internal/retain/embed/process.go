package embed

import (
	"context"
	"fmt"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

var degeneratePatterns = []string{"...", "…", "-", "--", "---", ".", "..", "•", "·", "*", "**", "***", "_,_", "_, _, _"}

const punctuation = ".,;:!?-–—…\"'`´ \t\n\r"

func isAlnum(r rune) bool { return r != '_' && pyre.IsWord(r) }

// IsDegenerateText reports a fact text with no information: blank, a known filler pattern, only
// punctuation and whitespace, or at most two characters none of them alphanumeric.
func IsDegenerateText(text string) bool {
	s := pyfmt.Strip(text)
	if s == "" || slices.Contains(degeneratePatterns, s) {
		return true
	}
	all := true
	for _, r := range s {
		if !containsRune(punctuation, r) {
			all = false
			break
		}
	}
	if all {
		return true
	}
	if pyfmt.Len(s) > 2 {
		return false
	}
	for _, r := range s {
		if isAlnum(r) {
			return false
		}
	}
	return true
}

func containsRune(s string, r rune) bool {
	for _, c := range s {
		if c == r {
			return true
		}
	}
	return false
}

// RemapCausalRelations renumbers each kept fact's causal relations into the kept sequence;
// retained[i] is fact i's new index, -1 when it was dropped. A relation into a dropped or
// out-of-range target disappears.
func RemapCausalRelations(perFact [][]extract.CausalRelation, retained []int) [][]extract.CausalRelation {
	var out [][]extract.CausalRelation
	for _, r := range retained {
		if r >= 0 {
			out = append(out, []extract.CausalRelation{})
		}
	}
	for src, dst := range retained {
		if dst < 0 {
			continue
		}
		for _, rel := range perFact[src] {
			t := rel.TargetFactIndex
			if t < 0 || t >= len(retained) || retained[t] < 0 {
				continue
			}
			out[dst] = append(out[dst], extract.CausalRelation{RelationType: rel.RelationType, TargetFactIndex: retained[t]})
		}
	}
	return out
}

// FactBatch is the extracted facts that survived the degenerate-text check, in order, each with
// its float32 embedding and its causal relations renumbered. RetainedIndexByOriginal maps an
// extracted fact to its index here, -1 when dropped.
type FactBatch struct {
	Facts                   []extract.ExtractedFact
	Embeddings              [][]float32
	RetainedIndexByOriginal []int
}

// ProcessExtractedFacts pairs facts with their embeddings and drops degenerate facts.
func ProcessExtractedFacts(facts []extract.ExtractedFact, vectors [][]float64) (FactBatch, error) {
	if len(facts) != len(vectors) {
		return FactBatch{}, &extract.Error{Class: "ValueError",
			Msg: fmt.Sprintf("Extracted facts/embeddings length mismatch: %d facts, %d embeddings", len(facts), len(vectors))}
	}
	b := FactBatch{RetainedIndexByOriginal: make([]int, len(facts))}
	perFact := make([][]extract.CausalRelation, len(facts))
	for i, f := range facts {
		perFact[i] = f.CausalRelations
		if IsDegenerateText(f.FactText) {
			b.RetainedIndexByOriginal[i] = -1
			continue
		}
		b.RetainedIndexByOriginal[i] = len(b.Facts)
		b.Facts = append(b.Facts, f)
		v := make([]float32, len(vectors[i]))
		for j, x := range vectors[i] {
			v[j] = float32(x)
		}
		b.Embeddings = append(b.Embeddings, v)
	}
	for i, rels := range RemapCausalRelations(perFact, b.RetainedIndexByOriginal) {
		b.Facts[i].CausalRelations = rels
	}
	return b, nil
}

// Embedder embeds document texts, one vector per text (*embeddings.Client).
type Embedder interface {
	Embed(ctx context.Context, texts []string, inputType embeddings.InputType) ([][]float64, error)
}

// Extraction is extraction plus embedding of one batch of contents: the kept facts with their
// embeddings, every chunk, and the LLM usage.
type Extraction struct {
	FactBatch
	Chunks []extract.ChunkMetadata
	Usage  llm.TokenUsage
}

// Review may drop facts and change their tags.
type Review func(ctx context.Context, facts []extract.ExtractedFact) ([]extract.ExtractedFact, error)

// ExtractAndEmbed extracts facts, applies factTypeOverride when set, lets review look at them, embeds each fact's
// date- and entity-augmented text and keeps the facts that are not degenerate.
func ExtractAndEmbed(ctx context.Context, x *extract.Extractor, emb Embedder, contents []extract.Content, factTypeOverride string, review Review) (Extraction, error) {
	stage.Set(ctx, "retain.extract_and_embed")
	res, err := x.FromContents(ctx, contents)
	if err != nil {
		return Extraction{}, err
	}
	out := Extraction{Chunks: res.Chunks, Usage: res.Usage}
	if len(res.Facts) == 0 {
		out.Facts = res.Facts
		return out, nil
	}
	if factTypeOverride != "" {
		for i := range res.Facts {
			res.Facts[i].FactType = factTypeOverride
		}
	}
	if review != nil {
		if res.Facts, err = review(ctx, res.Facts); err != nil {
			return Extraction{}, err
		}
		if len(res.Facts) == 0 {
			return out, nil
		}
	}
	texts := AugmentTextsWithDates(res.Facts)
	start := clock.MonoNow()
	vectors, err := emb.Embed(ctx, texts, embeddings.Document)
	metrics.AddRetainPhase(ctx, "embed", clock.Since(start))
	if err != nil {
		return Extraction{}, err
	}
	if out.FactBatch, err = ProcessExtractedFacts(res.Facts, vectors); err != nil {
		return Extraction{}, err
	}
	return out, nil
}
