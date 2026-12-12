package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// ScopeWatermark is one "has a memory in this scope been written after Since?" question, answered
// under Key. Nil Tags and nil TagGroups put no tag constraint on the scope.
type ScopeWatermark struct {
	Key       string
	Since     time.Time
	FactTypes []string
	Tags      []string
	TagsMatch tags.Match
	TagGroups []tags.Group
}

// LatestMemoryWriteAt is the newest updated_at of the bank's memories, nil for an empty bank.
func (s *Store) LatestMemoryWriteAt(ctx context.Context, c *tx.Conn, bankID string) (*time.Time, error) {
	var at *time.Time
	err := c.QueryRow(ctx, "SELECT MAX(updated_at) FROM "+s.Table(ctx, "memory_units")+" WHERE bank_id = $1", bankID).Scan(&at)
	return at, err
}

// WatermarkMayPostdate is false only when the bank watermark proves nothing was written after
// since; a nil since (never refreshed) may always need a refresh.
func WatermarkMayPostdate(since, watermark *time.Time) bool {
	if since == nil {
		return true
	}
	if watermark == nil {
		return false
	}
	return watermark.After(*since)
}

func stripAnd(sql string) string { return strings.TrimPrefix(sql, "AND ") }

// AnyMemoryUpdatedSince is whether a memory in the scope was written after since: an aggregate
// over the tags index for index-only scopes, a LIMIT 1 probe otherwise.
func (s *Store) AnyMemoryUpdatedSince(ctx context.Context, c *tx.Conn, bankID string, sc ScopeWatermark) (bool, error) {
	indexable := false
	if len(sc.TagGroups) == 0 {
		var err error
		if indexable, err = tags.IndexOnly(sc.Tags, sc.TagsMatch); err != nil {
			return false, err
		}
	}
	params := []any{bankID, sc.Since}
	where := []string{"bank_id = $1"}
	if !indexable {
		where = append(where, "updated_at > $2")
	}
	built, err := tags.WhereClause(sc.Tags, len(params)+1, "", sc.TagsMatch)
	if err != nil {
		return false, err
	}
	next := built.Next
	if built.SQL != "" {
		where = append(where, stripAnd(built.SQL))
		params = append(params, built.Params...)
	}
	groups, err := tags.GroupsWhereClause(sc.TagGroups, next, "")
	if err != nil {
		return false, err
	}
	if groups.SQL != "" {
		where = append(where, stripAnd(groups.SQL))
		params = append(params, groups.Params...)
	}
	if len(sc.FactTypes) > 0 {
		params = append(params, sc.FactTypes)
		where = append(where, fmt.Sprintf("fact_type = ANY($%d::text[])", len(params)))
	}
	table := s.Table(ctx, "memory_units")
	if indexable {
		var hit *bool
		err := c.QueryRow(ctx, "SELECT bool_or(updated_at > $2) FROM "+table+" WHERE "+strings.Join(where, " AND "), params...).Scan(&hit)
		return hit != nil && *hit, err
	}
	var one int
	err = c.QueryRow(ctx, "SELECT 1 FROM "+table+" WHERE "+strings.Join(where, " AND ")+" LIMIT 1", params...).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

type scopeGroupKey struct {
	clause    string
	indexable bool
}

// AnyMemoryUpdatedSinceBatch answers AnyMemoryUpdatedSince for every scope, keyed by Key: one
// query per tag-clause shape, each distinct tags/fact-types filter asked once for its newest
// write, compared against every scope's own Since.
func (s *Store) AnyMemoryUpdatedSinceBatch(ctx context.Context, c *tx.Conn, bankID string, scopes []ScopeWatermark) (map[string]bool, error) {
	results := map[string]bool{}
	if len(scopes) == 0 {
		return results, nil
	}
	var keys []scopeGroupKey
	byClause := map[scopeGroupKey][]ScopeWatermark{}
	for _, sc := range scopes {
		if len(sc.TagGroups) > 0 {
			hit, err := s.AnyMemoryUpdatedSince(ctx, c, bankID, sc)
			if err != nil {
				return nil, err
			}
			results[sc.Key] = hit
			continue
		}
		built, err := tags.WhereClauseExpr(sc.Tags, 1, "mu.", sc.TagsMatch, "s.tags")
		if err != nil {
			return nil, err
		}
		indexable, err := tags.IndexOnly(sc.Tags, sc.TagsMatch)
		if err != nil {
			return nil, err
		}
		k := scopeGroupKey{built.SQL, indexable}
		if _, ok := byClause[k]; !ok {
			keys = append(keys, k)
		}
		byClause[k] = append(byClause[k], sc)
	}

	table := s.Table(ctx, "memory_units")
	for _, key := range keys {
		var filterKeys []string
		byFilter := map[string][]ScopeWatermark{}
		for _, sc := range byClause[key] {
			t, f := slices.Clone(sc.Tags), slices.Clone(sc.FactTypes)
			slices.Sort(t)
			slices.Sort(f)
			fk := fmt.Sprintf("%q|%q", t, f)
			if _, ok := byFilter[fk]; !ok {
				filterKeys = append(filterKeys, fk)
			}
			byFilter[fk] = append(byFilter[fk], sc)
		}
		filters := make([][]ScopeWatermark, len(filterKeys))
		payload := make([]any, len(filterKeys))
		for i, fk := range filterKeys {
			scoped := byFilter[fk]
			filters[i] = scoped
			since := scoped[0].Since
			for _, sc := range scoped[1:] {
				if sc.Since.Before(since) {
					since = sc.Since
				}
			}
			row := pyjson.NewOrderedMap()
			row.Set("filter_id", int64(i))
			row.Set("since", pyfmt.Isoformat(since))
			row.Set("tags", strListOrNil(scoped[0].Tags))
			row.Set("fact_types", strListOrNil(scoped[0].FactTypes))
			payload[i] = row
		}
		text, err := pyjson.Dumps(payload, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return nil, err
		}
		scopeSet := "FROM jsonb_to_recordset($2::jsonb)\n     AS s(filter_id int, since timestamptz, tags varchar[], fact_types text[])"
		factTypeClause := "AND (s.fact_types IS NULL OR mu.fact_type = ANY(s.fact_types))"
		var sql string
		if key.indexable {
			sql = `
            SELECT s.filter_id, h.latest
            ` + scopeSet + `
            LEFT JOIN LATERAL (
                SELECT max(mu.updated_at) FILTER (WHERE mu.updated_at IS NOT NULL) AS latest
                FROM ` + table + ` mu
                WHERE mu.bank_id = $1
                  ` + key.clause + `
                  ` + factTypeClause + `
            ) h ON TRUE
            `
		} else {
			sql = `
            SELECT s.filter_id, h.latest
            ` + scopeSet + `
            LEFT JOIN LATERAL (
                SELECT mu.updated_at AS latest
                FROM ` + table + ` mu
                WHERE mu.bank_id = $1
                  AND mu.updated_at > s.since
                  ` + key.clause + `
                  ` + factTypeClause + `
                ORDER BY mu.updated_at DESC
                LIMIT 1
            ) h ON TRUE
            `
		}
		rows, err := c.Query(ctx, sql, bankID, text)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int32
			var latest *time.Time
			if err := rows.Scan(&id, &latest); err != nil {
				rows.Close()
				return nil, err
			}
			for _, sc := range filters[id] {
				results[sc.Key] = latest != nil && latest.After(sc.Since)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return results, nil
}

func strListOrNil(xs []string) any {
	if len(xs) == 0 {
		return nil
	}
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// MentalModelIsStale is whether a memory in the scope was written after its watermark (checked
// only when the bank watermark may postdate it), or any cited memory id is no longer live.
func (s *Store) MentalModelIsStale(ctx context.Context, c *tx.Conn, bankID string, sc ScopeWatermark, citedIDs []string) (bool, error) {
	watermark, err := s.LatestMemoryWriteAt(ctx, c, bankID)
	if err != nil {
		return false, err
	}
	since := sc.Since
	if WatermarkMayPostdate(&since, watermark) {
		hit, err := s.AnyMemoryUpdatedSince(ctx, c, bankID, sc)
		if err != nil || hit {
			return hit, err
		}
	}
	if len(citedIDs) == 0 {
		return false, nil
	}
	var parsed []uuid.UUID
	for _, id := range citedIDs {
		if u, err := uuid.Parse(id); err == nil {
			parsed = append(parsed, u)
		}
	}
	live, err := s.LiveMemoryIDs(ctx, c, bankID, parsed)
	if err != nil {
		return false, err
	}
	return len(live) < len(citedIDs), nil
}
