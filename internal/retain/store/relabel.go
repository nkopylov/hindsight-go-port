package store

import (
	"context"
	"math/big"
	"slices"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/obscopes"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Relabel is the document-level labelling a delta retain writes onto the units it keeps.
type Relabel struct {
	BankID, DocumentID string
	// Tags are the document's tags; Metadata the raw retain_params metadata (null values dropped
	// here); Scopes the observation scopes (nil: none).
	Tags     []string
	Metadata any
	Scopes   any
	// LabelKeys are the label groups projected into tags; PreviousDocumentTags the document's
	// tags before this retain (nil: unknown).
	LabelKeys            map[string]bool
	PreviousDocumentTags []string
	Changes              *history.ObservationChanges
}

// UpdateMemoryUnitsMetadataAndTags writes the document's tags (plus each unit's own label tags),
// metadata and observation scopes onto the units whose labels differ, and onto any unit it did
// not read; the units whose observation scopes move lose their observations and are requeued
// for consolidation. It returns the number of units updated.
func (s *Store) UpdateMemoryUnitsMetadataAndTags(ctx context.Context, c *tx.Conn, r Relabel) (int, error) {
	finalTags := func(existing []string) []string {
		merged := slices.Clone(r.Tags)
		if merged == nil {
			merged = []string{}
		}
		for _, t := range entitylabels.CarriedLabelTags(existing, r.LabelKeys, r.PreviousDocumentTags) {
			if !slices.Contains(merged, t) {
				merged = append(merged, t)
			}
		}
		return merged
	}
	prior, err := s.PG.DocumentUnitLabels(ctx, c, r.BankID, r.DocumentID)
	if err != nil {
		return 0, err
	}
	finals := make([][]string, len(prior))
	var rescoped []uuid.UUID
	for i, u := range prior {
		finals[i] = finalTags(u.Tags)
		if u.FactType != "experience" && u.FactType != "world" {
			continue
		}
		moved, err := obscopes.WriteScopesChanged(u.Tags, u.Scopes, finals[i], r.Scopes)
		if err != nil {
			return 0, err
		}
		if moved {
			rescoped = append(rescoped, u.ID)
		}
	}

	newMetadata := pyjson.NewOrderedMap()
	if m, ok := r.Metadata.(*pyjson.OrderedMap); ok {
		for k, v := range m.All() {
			if v != nil {
				newMetadata.Set(k, v)
			}
		}
	}
	metadataJSON, err := dumps(newMetadata)
	if err != nil {
		return 0, err
	}
	var scopesJSON *string
	if r.Scopes != nil {
		j, err := dumps(r.Scopes)
		if err != nil {
			return 0, err
		}
		scopesJSON = &j
	}

	type group struct {
		tags []string
		ids  []uuid.UUID
	}
	var groups []*group
	for i, u := range prior {
		meta := u.Metadata
		if !jsonTruthy(meta) {
			meta = pyjson.NewOrderedMap()
		}
		if sameSet(u.Tags, finals[i]) && jsonEqual(meta, newMetadata) && jsonEqual(u.Scopes, r.Scopes) {
			continue
		}
		var g *group
		for _, x := range groups {
			if slices.Equal(x.tags, finals[i]) {
				g = x
			}
		}
		if g == nil {
			g = &group{tags: finals[i]}
			groups = append(groups, g)
		}
		g.ids = append(g.ids, u.ID)
	}

	updated := 0
	for _, g := range groups {
		n, err := s.PG.RelabelUnits(ctx, c, r.BankID, r.DocumentID, g.tags, metadataJSON, scopesJSON, g.ids)
		if err != nil {
			return 0, err
		}
		updated += n
	}
	read := make([]uuid.UUID, len(prior))
	for i, u := range prior {
		read[i] = u.ID
	}
	tags := r.Tags
	if tags == nil {
		tags = []string{}
	}
	n, err := s.PG.RelabelUnread(ctx, c, r.BankID, r.DocumentID, tags, metadataJSON, scopesJSON, read)
	if err != nil {
		return 0, err
	}
	updated += n

	if len(rescoped) > 0 {
		if _, err := s.PG.DeleteStaleObservationsForMemories(ctx, c, r.BankID, rescoped, r.Changes); err != nil {
			return 0, err
		}
		if err := s.PG.MarkConsolidated(ctx, c, r.BankID, rescoped, nil, false); err != nil {
			return 0, err
		}
	}
	return updated, nil
}

func sameSet(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	for _, x := range b {
		if !slices.Contains(a, x) {
			return false
		}
	}
	return true
}

func jsonTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case *pyjson.OrderedMap:
		return x.Len() > 0
	case []any:
		return len(x) > 0
	case string:
		return x != ""
	case bool:
		return x
	}
	if r, ok := jsonNumber(v); ok {
		return r.Sign() != 0
	}
	return true
}

func jsonNumber(v any) (*big.Rat, bool) {
	switch x := v.(type) {
	case int:
		return new(big.Rat).SetInt64(int64(x)), true
	case int64:
		return new(big.Rat).SetInt64(x), true
	case *big.Int:
		return new(big.Rat).SetInt(x), true
	case float64:
		r := new(big.Rat)
		if r.SetFloat64(x) == nil {
			return nil, false
		}
		return r, true
	}
	return nil, false
}

// jsonEqual is Python == on decoded JSON values.
func jsonEqual(a, b any) bool {
	if ra, ok := jsonNumber(a); ok {
		rb, okB := jsonNumber(b)
		return okB && ra.Cmp(rb) == 0
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !jsonEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case *pyjson.OrderedMap:
		y, ok := b.(*pyjson.OrderedMap)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for k, v := range x.All() {
			w, found := y.Get(k)
			if !found || !jsonEqual(v, w) {
				return false
			}
		}
		return true
	}
	return false
}
