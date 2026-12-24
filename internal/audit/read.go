// Package audit is the audit log: the readers behind the audit-log routes and the writer that
// records audited actions.
package audit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Reader reads audit_log over the engine's pool.
type Reader struct {
	e     *engine.Engine
	banks *banks.Service
}

func NewReader(e *engine.Engine, b *banks.Service) *Reader { return &Reader{e: e, banks: b} }

// Summary is an audit_log row without its bodies. Metadata is the decoded JSON, an empty object
// for NULL.
type Summary struct {
	ID, Action, Transport string
	BankID                *string
	StartedAt, EndedAt    *string
	DurationMs            *int64
	Metadata              any
}

// Entry is one row with its bodies; Request and Response are nil for NULL.
type Entry struct {
	Summary
	Request, Response any
}

// ListQuery filters a list; empty Action and Transport mean no filter.
type ListQuery struct {
	Action, Transport  string
	StartDate, EndDate *time.Time
	Limit              int64
	Offset             *big.Int
}

// List is one page of a bank's audit log.
type List struct {
	Total int64
	Items []Summary
}

func (r *Reader) withConn(ctx context.Context, fn func(*tx.Conn) error) error {
	c, err := r.e.Pool.AcquireWithRetry(ctx, time.Duration(r.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return err
	}
	defer c.Release()
	return fn(c.Conn)
}

func (r *Reader) requireBank(ctx context.Context, rc *engine.RequestContext, bankID string) (context.Context, error) {
	ctx, err := r.e.BankWide(ctx, rc, "read the bank's audit log", bankID, plugin.GetBankProfile)
	if err != nil {
		return ctx, err
	}
	return ctx, r.banks.RequireBankExists(ctx, bankID)
}

func optStr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func jsonValue(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return v, nil
	}
	return pyjson.LoadsString(s)
}

// DurationMs is ended - started in milliseconds, from the float seconds, truncated toward zero.
func DurationMs(started, ended time.Time) int64 {
	us := ended.Sub(started).Microseconds()
	return int64(math.Trunc(float64(us) / 1e6 * 1000))
}

func summary(rec pg.Record) (Summary, error) {
	id, _ := rec.Get("id").(uuid.UUID)
	action, _ := rec.Get("action").(string)
	transport, _ := rec.Get("transport").(string)
	s := Summary{ID: id.String(), Action: action, Transport: transport, BankID: optStr(rec.Get("bank_id"))}
	started, okS := rec.Get("started_at").(time.Time)
	ended, okE := rec.Get("ended_at").(time.Time)
	if okS {
		v := pyfmt.Isoformat(started)
		s.StartedAt = &v
	}
	if okE {
		v := pyfmt.Isoformat(ended)
		s.EndedAt = &v
	}
	if okS && okE {
		d := DurationMs(started, ended)
		s.DurationMs = &d
	}
	if m := rec.Get("metadata"); m == nil {
		s.Metadata = pyjson.NewOrderedMap()
	} else {
		var err error
		if s.Metadata, err = jsonValue(m); err != nil {
			return s, err
		}
	}
	return s, nil
}

func int64Arg(n *big.Int, argNum int) (int64, error) {
	if n == nil || !n.IsInt64() {
		return 0, fmt.Errorf("invalid input for query argument $%d: %v (value out of int64 range)", argNum, n)
	}
	return n.Int64(), nil
}

// List is a page of the bank's audit log, newest first, without request and response bodies.
func (r *Reader) List(ctx context.Context, rc *engine.RequestContext, bankID string, q ListQuery) (*List, error) {
	ctx, err := r.requireBank(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	where := []string{"bank_id = $1"}
	params := []any{bankID}
	idx := 2
	for _, f := range []struct{ column, value string }{{"action", q.Action}, {"transport", q.Transport}} {
		if f.value != "" {
			where = append(where, fmt.Sprintf("%s = $%d", f.column, idx))
			params = append(params, f.value)
			idx++
		}
	}
	if q.StartDate != nil {
		where = append(where, fmt.Sprintf("started_at >= $%d", idx))
		params = append(params, *q.StartDate)
		idx++
	}
	if q.EndDate != nil {
		where = append(where, fmt.Sprintf("started_at < $%d", idx))
		params = append(params, *q.EndDate)
		idx++
	}
	whereSQL := strings.Join(where, " AND ")
	table := r.e.Names.Table(ctx, "audit_log")
	out := &List{}
	err = r.withConn(ctx, func(c *tx.Conn) error {
		if err := c.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*) AS total FROM %s WHERE %s", table, whereSQL), params...).Scan(&out.Total); err != nil {
			return err
		}
		off, err := int64Arg(q.Offset, idx+1)
		if err != nil {
			return err
		}
		rows, err := c.Query(ctx, fmt.Sprintf(`
                SELECT id, action, transport, bank_id, started_at, ended_at, metadata
                FROM %s
                WHERE %s
                ORDER BY started_at DESC
                LIMIT $%d OFFSET $%d
                `, table, whereSQL, idx, idx+1), append(params, q.Limit, off)...)
		if err != nil {
			return err
		}
		recs, err := pg.CollectRecords(rows)
		if err != nil {
			return err
		}
		out.Items = make([]Summary, len(recs))
		for i, rec := range recs {
			if out.Items[i], err = summary(rec); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Get is one entry with its bodies, or nil when the id is not a UUID, the bank
// does not exist or the bank has no such entry.
func (r *Reader) Get(ctx context.Context, rc *engine.RequestContext, bankID, logID string) (*Entry, error) {
	id, ok := operations.ParseUUID(logID)
	if !ok {
		return nil, nil
	}
	ctx, err := r.requireBank(ctx, rc, bankID)
	var ov *engine.ErrValidation
	if errors.As(err, &ov) && ov.Status == 404 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out *Entry
	err = r.withConn(ctx, func(c *tx.Conn) error {
		rows, err := c.Query(ctx, `
                SELECT id, action, transport, bank_id, started_at, ended_at, request, response, metadata
                FROM `+r.e.Names.Table(ctx, "audit_log")+`
                WHERE id = $1 AND bank_id = $2
                `, id, bankID)
		if err != nil {
			return err
		}
		recs, err := pg.CollectRecords(rows)
		if err != nil || len(recs) == 0 {
			return err
		}
		s, err := summary(recs[0])
		if err != nil {
			return err
		}
		out = &Entry{Summary: s}
		if out.Request, err = jsonValue(recs[0].Get("request")); err != nil {
			return err
		}
		out.Response, err = jsonValue(recs[0].Get("response"))
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// StatsBucket is one day; Actions keeps the key order of the rows.
type StatsBucket struct {
	Time       string
	ActionKeys []string
	Actions    map[string]int64
}

// Stats is the audit log counts per bucket.
type Stats struct {
	Period, Trunc, Start string
	Buckets              []*StatsBucket
}

// StatsStart is the window start of a period: 1 or 30 days back, otherwise 7.
func StatsStart(period string, now time.Time) time.Time {
	switch period {
	case "1d":
		return now.AddDate(0, 0, -1)
	case "30d":
		return now.AddDate(0, 0, -30)
	}
	return now.AddDate(0, 0, -7)
}

// Stats counts the bank's audit log per day and action since the period start.
func (r *Reader) Stats(ctx context.Context, rc *engine.RequestContext, bankID, action, period string) (*Stats, error) {
	ctx, err := r.requireBank(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	start := StatsStart(period, r.e.Clock.Now().UTC())
	where := []string{"bank_id = $1", "started_at >= $2"}
	params := []any{bankID, start}
	if action != "" {
		where = append(where, "action = $3")
		params = append(params, action)
	}
	out := &Stats{Period: period, Trunc: "day", Start: pyfmt.Isoformat(start)}
	var recs []pg.Record
	err = r.withConn(ctx, func(c *tx.Conn) error {
		rows, err := c.Query(ctx, fmt.Sprintf(`
                SELECT date_trunc('%s', started_at) AS bucket,
                       action,
                       COUNT(*) AS count
                FROM %s
                WHERE %s
                GROUP BY bucket, action
                ORDER BY bucket ASC
                `, out.Trunc, r.e.Names.Table(ctx, "audit_log"), strings.Join(where, " AND ")), params...)
		if err != nil {
			return err
		}
		recs, err = pg.CollectRecords(rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	byKey := map[string]*StatsBucket{}
	for _, rec := range recs {
		key, _ := pg.Iso(rec.Get("bucket")).(string)
		b := byKey[key]
		if b == nil {
			b = &StatsBucket{Time: key, Actions: map[string]int64{}}
			byKey[key] = b
			out.Buckets = append(out.Buckets, b)
		}
		a, _ := rec.Get("action").(string)
		if _, ok := b.Actions[a]; !ok {
			b.ActionKeys = append(b.ActionKeys, a)
		}
		b.Actions[a] = rec.Get("count").(int64)
	}
	return out, nil
}
