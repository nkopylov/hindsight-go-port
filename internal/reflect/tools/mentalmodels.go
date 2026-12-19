package tools

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pages"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// MentalModelsOptions are search_mental_models' arguments beside the query and its embedding.
type MentalModelsOptions struct {
	MaxResults         int
	FullPagesMaxTokens int
	Tags               []string
	TagsMatch          tags.Match
	TagGroups          []tags.Group
	ExcludeIDs         []string
	// LastMemoryWriteAt is the bank's newest memory write when the caller already holds it live.
	LastMemoryWriteAt *time.Time
	// NoTextSearch is the bank's keyword switch turned off: a vector-only ranking.
	NoTextSearch bool
}

// DefaultMentalModelsOptions are the tool's defaults.
func DefaultMentalModelsOptions() MentalModelsOptions {
	return MentalModelsOptions{MaxResults: 5, FullPagesMaxTokens: DefaultMentalModelsSearchMaxTokens, TagsMatch: tags.Any}
}

type searchedModel struct {
	id, name                        string
	content, trigger                *string
	tags                            []string
	createdAt                       *time.Time
	lastRefreshedAt, lastMemorySeen *time.Time
	relevance                       float64
}

// SearchMentalModels is search_mental_models: the bank's models ranked as page search ranks them
// (BM25 over the whole text fused with the vector), whole pages in rank order while
// FullPagesMaxTokens lasts (the best one always), the rest as snippets, each with its staleness.
func (t *Tools) SearchMentalModels(ctx context.Context, c *tx.Conn, bankID, query string, queryEmbedding []float64,
	o MentalModelsOptions) (*pyjson.OrderedMap, error) {
	match := o.TagsMatch
	if match == "" {
		match = tags.Any
	}
	ranker := pages.Ranker{Names: t.Names, Store: t.Store, Static: t.Static}
	ranked, err := ranker.Rank(ctx, c, bankID, query, queryEmbedding, pages.RankOptions{
		Limit:  int64(max(1, min(o.MaxResults, 50))),
		Filter: pages.TagFilter{Tags: o.Tags, Match: match, Groups: o.TagGroups}, TextSearch: !o.NoTextSearch,
		ExcludeIDs: o.ExcludeIDs})
	if err != nil {
		return nil, err
	}
	relevance := make(map[string]float64, len(ranked))
	idList := make([]string, 0, len(ranked))
	for _, h := range ranked {
		relevance[h.ID] = h.Scores.Final
		idList = append(idList, h.ID)
	}
	var found []searchedModel
	if len(idList) > 0 {
		rows, err := c.Query(ctx, `
            SELECT
                id, name, content,
                tags, created_at, last_refreshed_at, last_memory_seen_at, trigger
            FROM `+t.Names.Table(ctx, "mental_models")+`
            WHERE bank_id = $1 AND id = ANY($2::text[])
            `, bankID, idList)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var m searchedModel
			if err := rows.Scan(&m.id, &m.name, &m.content, &m.tags, &m.createdAt, &m.lastRefreshedAt, &m.lastMemorySeen,
				&m.trigger); err != nil {
				rows.Close()
				return nil, err
			}
			m.relevance = relevance[m.id]
			found = append(found, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(found, func(a, b searchedModel) int { return cmp.Compare(b.relevance, a.relevance) })

	scopes := make([]mentalmodels.KeyedScope, 0, len(found))
	for _, m := range found {
		var trig any
		if m.trigger != nil {
			trig = *m.trigger
		}
		sc, err := mentalmodels.MentalModelStaleScope(m.id, m.tags, trig, m.lastMemorySeen, m.lastRefreshedAt)
		if err != nil {
			return nil, err
		}
		scopes = append(scopes, mentalmodels.KeyedScope{Key: m.id, Scope: sc})
	}
	stale, err := t.MentalModels.ComputeAreStale(ctx, c, bankID, scopes, o.LastMemoryWriteAt)
	if err != nil {
		return nil, err
	}

	models := make([]any, 0, len(found))
	spent := 0
	for _, m := range found {
		isStale := stale[m.id]
		var reason any
		if isStale {
			reason = "new in-scope memories ingested since last refresh"
		}
		content := ""
		if m.content != nil {
			content = *m.content
		}
		cost := t.Encoding.Count(content)
		whole := len(models) == 0 || spent+cost <= o.FullPagesMaxTokens
		if whole {
			spent += cost
		}
		relevance, err := pyfmt.RoundDigits(m.relevance, 4)
		if err != nil {
			return nil, err
		}
		out := pyjson.NewOrderedMap()
		out.Set("id", m.id)
		out.Set("name", m.name)
		if whole {
			out.Set("content", content)
		} else {
			out.Set("snippet", PageSnippet(content))
			out.Set("content_chars", pyfmt.Len(content))
		}
		out.Set("tags", stringList(m.tags))
		out.Set("relevance", relevance)
		out.Set("updated_at", isoOpt(m.lastRefreshedAt))
		out.Set("is_stale", isStale)
		out.Set("staleness_reason", reason)
		models = append(models, out)
	}
	res := pyjson.NewOrderedMap()
	res.Set("query", query)
	res.Set("count", len(models))
	res.Set("mental_models", models)
	return res, nil
}

// ReadMentalModels is read_mental_models: the asked-for models whole, in the order asked, until the
// next one would cross maxTokens (the first always fits); the ones left out, missing or outside
// tagScope are listed under not_read.
func (t *Tools) ReadMentalModels(ctx context.Context, c *tx.Conn, bankID string, ids []string, maxTokens int,
	tagScope []tags.Group) (*pyjson.OrderedMap, error) {
	if len(ids) == 0 {
		out := pyjson.NewOrderedMap()
		out.Set("error", "read_mental_models requires mental_model_ids")
		return out, nil
	}
	rows, err := c.Query(ctx, `
        SELECT id, name, content, tags, last_refreshed_at
        FROM `+t.Names.Table(ctx, "mental_models")+`
        WHERE bank_id = $1 AND id = ANY($2::text[])
        `, bankID, ids)
	if err != nil {
		return nil, err
	}
	type readRow struct {
		id, name        string
		content         *string
		tags            []string
		lastRefreshedAt *time.Time
	}
	byID := map[string]readRow{}
	for rows.Next() {
		var r readRow
		if err := rows.Scan(&r.id, &r.name, &r.content, &r.tags, &r.lastRefreshedAt); err != nil {
			rows.Close()
			return nil, err
		}
		byID[r.id] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	pages := []any{}
	var omitted []any
	spent := 0
	for _, wanted := range ids {
		r, ok := byID[wanted]
		if !ok || (len(tagScope) > 0 && !tags.SatisfyGroups(r.tags, tagScope)) {
			omitted = append(omitted, wanted)
			continue
		}
		content := ""
		if r.content != nil {
			content = *r.content
		}
		cost := t.Encoding.Count(content)
		if len(pages) > 0 && spent+cost > maxTokens {
			omitted = append(omitted, r.id)
			continue
		}
		spent += cost
		p := pyjson.NewOrderedMap()
		p.Set("id", r.id)
		p.Set("name", r.name)
		p.Set("content", content)
		p.Set("tags", stringList(r.tags))
		p.Set("updated_at", isoOpt(r.lastRefreshedAt))
		pages = append(pages, p)
	}
	out := pyjson.NewOrderedMap()
	out.Set("mental_models", pages)
	if len(omitted) > 0 {
		out.Set("not_read", omitted)
	}
	return out, nil
}
