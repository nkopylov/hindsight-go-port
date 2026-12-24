package entry

import (
	"context"
	"fmt"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/obscopes"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// CheckWrites refuses a retain that would write outside the caller's tags: by the items' own tags, by a tag an entity
// label could add, by observation scopes, or into an existing document of somebody else.
func (s *Service) CheckWrites(ctx context.Context, rc *engine.RequestContext, bankID string, items []pipeline.Item, documentTags []string, strategy string) error {
	ctx, scope, err := s.Engine.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err != nil || !scope.Limited() {
		return err
	}
	type rules struct {
		labels []string
		scopes any
	}
	byStrategy := map[string]rules{}
	var docs []string
	for _, it := range items {
		st, _ := get(it, "strategy").(string)
		if st == "" {
			st = strategy
		}
		r, ok := byStrategy[st]
		if !ok {
			cfg, err := s.retainConfig(ctx, Request{BankID: bankID, Strategy: st})
			if err != nil {
				return err
			}
			if r.labels, err = entitylabels.TagCandidates(cfg.Get("entity_labels")); err != nil {
				return err
			}
			r.scopes = cfg.Get("default_observation_scopes")
			byStrategy[st] = r
		}
		if err := scope.CheckWrite(append(stringsOf(get(it, "tags")), documentTags...), "memories"); err != nil {
			return err
		}
		scopes := get(it, "observation_scopes")
		if scopes == nil {
			scopes = r.scopes
		}
		if err := obscopes.CheckWrite(scope, scopes); err != nil {
			return err
		}
		if err := CheckLabelTags(scope, r.labels, st); err != nil {
			return err
		}
		if d, _ := get(it, "document_id").(string); d != "" && !slices.Contains(docs, d) {
			docs = append(docs, d)
		}
	}
	if len(docs) == 0 {
		return nil
	}
	slices.Sort(docs)
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	existing, err := pg.New(s.Engine.Names).DocumentsTags(ctx, c.Conn, bankID, docs)
	if err != nil {
		return err
	}
	for _, d := range docs {
		if t, ok := existing[d]; ok && (!scope.Reads(t) || !scope.Writes(t)) {
			return &engine.ErrValidation{Status: 403, Reason: fmt.Sprintf("Cannot write to document '%s'", d)}
		}
	}
	return nil
}

// CheckLabelTags refuses a strategy whose entity labels could add a tag the caller may not write.
func CheckLabelTags(scope engine.Scope, labels []string, strategy string) error {
	if len(labels) == 0 || scope.Writes(labels) {
		return nil
	}
	if strategy == "" {
		strategy = "default"
	}
	return &engine.ErrValidation{Status: 403, Reason: fmt.Sprintf("Retain strategy '%s' can tag memories %s, which you can't write",
		strategy, scope.Unwritable(labels))}
}

func stringsOf(v any) []string {
	switch l := v.(type) {
	case []string:
		return slices.Clone(l)
	case []any:
		out := make([]string, len(l))
		for i, x := range l {
			out[i], _ = x.(string)
		}
		return out
	}
	return nil
}
