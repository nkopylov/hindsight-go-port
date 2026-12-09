package extract

import (
	"math/big"
	"regexp"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var placeholderRE = regexp.MustCompile(`⟦hs-att:([0-9a-f]{12})⟧`)

// PlaceholderIDs are the attachment short ids the text's placeholders reference, in order, with
// repeats.
func PlaceholderIDs(text string) []string {
	var out []string
	for _, m := range placeholderRE.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

// DescribePlaceholders replaces every attachment placeholder with "[attachment]".
func DescribePlaceholders(text string) string {
	return placeholderRE.ReplaceAllLiteralString(text, "[attachment]")
}

func uniqueIDs(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// AttachmentIDsFor resolves a fact's 1-based attachment numbers against the chunk's placeholders
// in order: out-of-range numbers drop, repeats collapse.
func AttachmentIDsFor(fromAttachments []any, chunkText string) []string {
	if len(fromAttachments) == 0 {
		return []string{}
	}
	ordered := PlaceholderIDs(chunkText)
	var picked []string
	for _, n := range fromAttachments {
		b, _ := pyval.BigInt(n)
		if b.Sign() >= 1 && b.Cmp(big.NewInt(int64(len(ordered)))) <= 0 {
			picked = append(picked, ordered[b.Int64()-1])
		}
	}
	return uniqueIDs(picked)
}

// ConvertCausalRelations moves chunk-relative target indexes into the call's fact list: targets
// outside [0, groupSize) drop, the rest shift by groupStart.
func ConvertCausalRelations(rels []CausalRelation, groupStart, groupSize int) []CausalRelation {
	out := []CausalRelation{}
	for _, r := range rels {
		if r.TargetFactIndex < 0 || r.TargetFactIndex >= groupSize {
			continue
		}
		out = append(out, CausalRelation{RelationType: r.RelationType, TargetFactIndex: groupStart + r.TargetFactIndex})
	}
	return out
}

// ContentTimezone is the zone a content's offset-less LLM times are read in: its event date's
// tzinfo when aware, else the bank's default_timezone (UTC when unset).
func ContentTimezone(c Content, defaultTimezone string) (pyiso.TZ, error) {
	if c.EventDate != nil {
		if tz, ok := c.EventDate.TZ(); ok {
			return tz, nil
		}
	}
	if defaultTimezone == "" {
		return pyiso.UTC, nil
	}
	return pyiso.LoadZone(defaultTimezone)
}

// Assemble turns the per-content extraction results into the call's extracted facts and chunk
// metadata: global chunk indexes, parsed dates, converted causal links, the verbatim collapse,
// temporal offsets, label tags and default observation scopes.
func Assemble(contents []Content, results []ContentResult, cfg Config) ([]ExtractedFact, []ChunkMetadata, error) {
	var facts []ExtractedFact
	var chunks []ChunkMetadata
	chunkIdx := 0
	for ci, c := range contents {
		r := results[ci]
		chunkStart := chunkIdx
		tz, err := ContentTimezone(c, cfg.DefaultTimezone)
		if err != nil {
			return nil, nil, err
		}
		for _, ch := range r.Chunks {
			chunks = append(chunks, ChunkMetadata{ChunkText: ch.Text, FactCount: ch.FactCount, ContentIndex: ci, ChunkIndex: chunkIdx})
			chunkIdx++
		}
		factIdx := 0
		for k, ch := range r.Chunks {
			groupStart := len(facts)
			group := r.Facts[min(factIdx, len(r.Facts)):min(factIdx+ch.FactCount, len(r.Facts))]
			for _, f := range group {
				ef := ExtractedFact{
					FactText:          f.Fact,
					FactType:          f.FactType,
					Entities:          append([]string{}, f.Entities...),
					CausalRelations:   ConvertCausalRelations(f.CausalRelations, groupStart, len(group)),
					ContentIndex:      ci,
					ChunkIndex:        chunkStart + k,
					AttachmentIDs:     AttachmentIDsFor(f.FromAttachments, ch.Text),
					Context:           c.Context,
					MentionedAt:       c.EventDate,
					Metadata:          c.Metadata,
					Tags:              c.Tags,
					ObservationScopes: c.ObservationScopes,
				}
				if f.OccurredStart != nil && *f.OccurredStart != "" {
					ef.OccurredStart = ParseDatetime(*f.OccurredStart, tz)
				}
				if f.OccurredEnd != nil && *f.OccurredEnd != "" {
					ef.OccurredEnd = ParseDatetime(*f.OccurredEnd, tz)
				}
				facts = append(facts, ef)
				factIdx++
			}
		}
	}
	if cfg.Mode == "verbatim" {
		facts = CollapseToVerbatim(facts, chunks)
	}
	return finish(facts, chunks, cfg)
}

func finish(facts []ExtractedFact, chunks []ChunkMetadata, cfg Config) ([]ExtractedFact, []ChunkMetadata, error) {
	if err := AddTemporalOffsets(facts); err != nil {
		return nil, nil, err
	}
	if cfg.Mode != "chunks" {
		if err := InjectLabelTags(facts, cfg.EntityLabels); err != nil {
			return nil, nil, err
		}
		ApplyDefaultObservationScopes(facts, cfg.DefaultObservationScopes)
	}
	return facts, chunks, nil
}

// CollapseToVerbatim keeps one fact per chunk: the first, with the chunk's text (placeholders
// described) and attachments, gaining the entities of the chunk's other facts.
func CollapseToVerbatim(facts []ExtractedFact, chunks []ChunkMetadata) []ExtractedFact {
	text := map[int]string{}
	atts := map[int][]string{}
	for _, c := range chunks {
		text[c.ChunkIndex] = DescribePlaceholders(c.ChunkText)
		atts[c.ChunkIndex] = uniqueIDs(PlaceholderIDs(c.ChunkText))
	}
	seen := map[int]int{}
	var out []ExtractedFact
	for _, f := range facts {
		at, ok := seen[f.ChunkIndex]
		if ok {
			rep := &out[at]
			for _, e := range f.Entities {
				if !slices.Contains(rep.Entities, e) {
					rep.Entities = append(rep.Entities, e)
				}
			}
			continue
		}
		if t, ok := text[f.ChunkIndex]; ok {
			f.FactText = t
		}
		if a, ok := atts[f.ChunkIndex]; ok {
			f.AttachmentIDs = a
		}
		seen[f.ChunkIndex] = len(out)
		out = append(out, f)
	}
	return out
}

// InjectLabelTags appends to each fact's tags its label entities whose group is flagged tag.
func InjectLabelTags(facts []ExtractedFact, entityLabels any) error {
	cfg, err := entitylabels.Parse(entityLabels)
	if err != nil || cfg == nil {
		return err
	}
	keys, err := entitylabels.TagKeys(entityLabels)
	if err != nil || len(keys) == 0 {
		return err
	}
	for i := range facts {
		f := &facts[i]
		label := entitylabels.SplitLabelTags(f.Entities, keys)
		if len(label) == 0 {
			continue
		}
		tags := append([]string{}, f.Tags...)
		for _, t := range label {
			if !slices.Contains(f.Tags, t) {
				tags = append(tags, t)
			}
		}
		f.Tags = tags
	}
	return nil
}

// ApplyDefaultObservationScopes gives facts with no observation_scopes the bank default, when
// the default is truthy.
func ApplyDefaultObservationScopes(facts []ExtractedFact, def any) {
	if !scopesTruthy(def) {
		return
	}
	for i := range facts {
		if facts[i].ObservationScopes == nil {
			facts[i].ObservationScopes = def
		}
	}
}

func scopesTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case [][]string:
		return len(x) > 0
	}
	return pyval.Truthy(v)
}

// ExtractFactsChunks is the chunks mode: no LLM, one world fact per chunk holding the chunk text
// (placeholders described) and its attachments; chunkText splits a content as the retain chunker.
func ExtractFactsChunks(contents []Content, chunkText func(string) ([]string, error)) ([]ExtractedFact, []ChunkMetadata, error) {
	var facts []ExtractedFact
	var chunks []ChunkMetadata
	idx := 0
	for ci, c := range contents {
		texts, err := chunkText(c.Content)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range texts {
			chunks = append(chunks, ChunkMetadata{ChunkText: t, FactCount: 1, ContentIndex: ci, ChunkIndex: idx})
			facts = append(facts, ExtractedFact{
				FactText:          DescribePlaceholders(t),
				FactType:          "world",
				Entities:          []string{},
				ContentIndex:      ci,
				ChunkIndex:        idx,
				AttachmentIDs:     uniqueIDs(PlaceholderIDs(t)),
				Context:           c.Context,
				MentionedAt:       c.EventDate,
				Metadata:          c.Metadata,
				Tags:              c.Tags,
				ObservationScopes: c.ObservationScopes,
			})
			idx++
		}
	}
	return finish(facts, chunks, Config{Mode: "chunks"})
}
