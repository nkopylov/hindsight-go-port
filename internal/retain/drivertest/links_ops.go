package drivertest

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

func init() {
	linkOp := func(name string, f func(ctx context.Context, e *Env, s *pg.Store, c *tx.Conn, a args) (any, error)) {
		Register(name, func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
			s := pg.New(e.Engine.Names)
			return withConn(ctx, e, func(c *tx.Conn) (any, error) { return f(ctx, e, s, c, args(raw)) })
		})
	}

	linkOp("store.create_temporal_links", func(ctx context.Context, _ *Env, s *pg.Store, c *tx.Conn, a args) (any, error) {
		return links.CreateTemporalLinks(ctx, s, c, a.str("bank_id"), a.strs("unit_ids"), links.DefaultTimeWindowHours)
	})
	linkOp("ops.fetch_unit_dates", func(ctx context.Context, _ *Env, s *pg.Store, c *tx.Conn, a args) (any, error) {
		recs, err := s.FetchUnitDates(ctx, c, a.strs("unit_ids"))
		return records(recs), err
	})
	linkOp("ops.fetch_temporal_neighbors", func(ctx context.Context, _ *Env, s *pg.Store, c *tx.Conn, a args) (any, error) {
		var dates []time.Time
		for _, v := range a["lateral_event_dates"].([]any) {
			t, ok := v.(time.Time)
			if !ok {
				return nil, fmt.Errorf("lateral_event_dates: want datetimes, got %T", v)
			}
			dates = append(dates, t)
		}
		batch := 500
		if _, ok := a["batch_size"]; ok {
			batch = a.integer("batch_size")
		}
		recs, err := s.FetchTemporalNeighbors(ctx, c, a.str("bank_id"), a.strs("lateral_unit_ids"), dates,
			a.strs("lateral_fact_types"), a.integer("half_limit"), batch)
		return records(recs), err
	})
	linkOp("store.compute_semantic_links_ann", func(ctx context.Context, e *Env, s *pg.Store, c *tx.Conn, a args) (any, error) {
		emb, err := a.embeddings("embeddings")
		if err != nil {
			return nil, err
		}
		topK := links.DefaultSemanticTopK
		if _, ok := a["top_k"]; ok {
			topK = a.integer("top_k")
		}
		st := &e.Engine.Config.Static
		ls, err := links.ComputeSemanticLinksANN(ctx, s, c, a.str("bank_id"), a.strs("unit_ids"), emb, a.strs("fact_types"),
			topK, a.float("threshold"), links.ANNTuning(st.VectorExtension, st.AnnIterativeScan, e.Engine.Pool.SettingRejected))
		return linkTuples(ls), err
	})
	linkOp("store.insert_links", func(ctx context.Context, _ *Env, s *pg.Store, c *tx.Conn, a args) (any, error) {
		ls, err := a.links("links")
		if err != nil {
			return nil, err
		}
		return nil, links.InsertLinks(ctx, s, c, ls, a.str("bank_id"), links.InsertChunkSize)
	})
	linkOp("memories.pg.links._bulk_insert_links", func(ctx context.Context, _ *Env, s *pg.Store, c *tx.Conn, a args) (any, error) {
		ls, err := a.links("links")
		if err != nil {
			return nil, err
		}
		size := links.InsertChunkSize
		if _, ok := a["chunk_size"]; ok {
			size = a.integer("chunk_size")
		}
		return nil, links.InsertLinks(ctx, s, c, ls, a.str("bank_id"), size)
	})
	linkOp("store.create_semantic_links", func(ctx context.Context, _ *Env, s *pg.Store, c *tx.Conn, a args) (any, error) {
		emb, err := a.embeddings("embeddings")
		if err != nil {
			return nil, err
		}
		pre, err := a.links("pre_computed_ann_links")
		if err != nil {
			return nil, err
		}
		return links.CreateSemanticLinks(ctx, s, c, a.str("bank_id"), a.strs("unit_ids"), emb, a.float("threshold"), pre)
	})
	linkOp("store.create_causal_links", func(ctx context.Context, _ *Env, s *pg.Store, c *tx.Conn, a args) (any, error) {
		l, _ := a["causal_relations_per_fact"].([]any)
		rels := make([][]links.CausalRelation, len(l))
		for i, v := range l {
			items, err := typedList(v, "retain.fact_extraction.CausalRelation")
			if err != nil {
				return nil, err
			}
			for _, t := range items {
				f := args(t.Fields)
				rels[i] = append(rels[i], links.CausalRelation{RelationType: f.str("relation_type"), TargetFactIndex: f.integer("target_fact_index")})
			}
		}
		return links.CreateCausalLinks(ctx, s, c, a.str("bank_id"), a.strs("unit_ids"), rels)
	})
}

func (a args) float(k string) float64 {
	n, _ := a[k].(json.Number)
	f, _ := strconv.ParseFloat(n.String(), 64)
	return f
}

func (a args) embeddings(k string) ([][]float32, error) {
	l, _ := a[k].([]any)
	out := make([][]float32, len(l))
	for i, v := range l {
		xs, _ := v.([]any)
		out[i] = make([]float32, len(xs))
		for j, x := range xs {
			n, _ := x.(json.Number)
			f, err := strconv.ParseFloat(n.String(), 64)
			if err != nil {
				return nil, fmt.Errorf("%s[%d][%d]: %w", k, i, j, err)
			}
			out[i][j] = float32(f)
		}
	}
	return out, nil
}

// links reads (from, to, type, weight, entity_id) tuples.
func (a args) links(k string) ([]links.Link, error) {
	l, _ := a[k].([]any)
	out := make([]links.Link, len(l))
	for i, v := range l {
		t, ok := v.([]any)
		if !ok || len(t) != 5 {
			return nil, fmt.Errorf("%s[%d]: want a 5-tuple", k, i)
		}
		f := args{"from": t[0], "to": t[1], "type": t[2], "weight": t[3]}
		out[i] = links.Link{From: f.str("from"), To: f.str("to"), Type: f.str("type"), Weight: f.float("weight")}
		if e, ok := t[4].(string); ok {
			out[i].EntityID = &e
		}
	}
	return out, nil
}

func linkTuples(ls []links.Link) [][]any {
	out := make([][]any, len(ls))
	for i, l := range ls {
		var entity any
		if l.EntityID != nil {
			entity = *l.EntityID
		}
		out[i] = []any{l.From, l.To, l.Type, l.Weight, entity}
	}
	return out
}

// records encodes result rows as the Python driver does: uuid as text, timestamps in isoformat,
// numeric as {"$decimal": str}.
func records(recs []pg.Record) []map[string]any {
	out := make([]map[string]any, len(recs))
	for i, r := range recs {
		m := make(map[string]any, len(r.Names()))
		for j, n := range r.Names() {
			switch v := r.Values()[j].(type) {
			case uuid.UUID:
				m[n] = v.String()
			case time.Time:
				m[n] = IsoFormat(v.UTC())
			case pg.Decimal:
				m[n] = map[string]string{"$decimal": string(v)}
			default:
				m[n] = v
			}
		}
		out[i] = m
	}
	return out
}
