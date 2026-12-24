package refresh

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refreshtypes"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// PGStore is the Store of a refresh over the engine's Postgres.
type PGStore struct {
	Engine *engine.Engine
	Store  *pgstore.Store
}

func (s *PGStore) acquire(ctx context.Context) (*pool.Conn, error) {
	e := s.Engine
	return e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *PGStore) table(ctx context.Context, name string) string {
	return s.Engine.Names.Table(ctx, name)
}

func (s *PGStore) TrackingRow(ctx context.Context, bankID, id string) (*TrackingRow, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	var lastSQ, structured *string
	err = c.QueryRow(ctx, "SELECT last_refreshed_source_query, structured_content "+
		"FROM "+s.table(ctx, "mental_models")+" "+
		"WHERE bank_id = $1 AND id = $2", bankID, id).Scan(&lastSQ, &structured)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row := &TrackingRow{LastRefreshedSourceQuery: lastSQ}
	if structured != nil {
		v, err := pyjson.LoadsString(*structured)
		if err != nil {
			return nil, err
		}
		row.StructuredContent = v
	}
	return row, nil
}

func (s *PGStore) LiveMemoryIDs(ctx context.Context, bankID string, ids []string) (map[string]bool, error) {
	var parsed []uuid.UUID
	for _, id := range ids {
		if u, err := uuid.Parse(id); err == nil {
			parsed = append(parsed, u)
		}
	}
	if len(parsed) == 0 {
		return map[string]bool{}, nil
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.Store.LiveMemoryIDs(ctx, c.Conn, bankID, parsed)
}

func (s *PGStore) PendingConsolidation(ctx context.Context, bankID string) (int64, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	f, err := s.Store.ConsolidationFreshness(ctx, c.Conn, bankID)
	return f.Pending, err
}

func (s *PGStore) scalarTime(ctx context.Context, sql string, args ...any) (*time.Time, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	var at *time.Time
	err = c.QueryRow(ctx, sql, args...).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return at, err
}

func (s *PGStore) RefreshCutoff(ctx context.Context, bankID, id string) (*time.Time, error) {
	return s.scalarTime(ctx, "SELECT now() "+
		"FROM "+s.table(ctx, "mental_models")+" WHERE bank_id = $1 AND id = $2", bankID, id)
}

func (s *PGStore) CurrentMemorySeenAt(ctx context.Context, bankID, id string) (*time.Time, error) {
	return s.scalarTime(ctx, "SELECT COALESCE(last_memory_seen_at, last_refreshed_at) "+
		"FROM "+s.table(ctx, "mental_models")+" WHERE bank_id = $1 AND id = $2", bankID, id)
}

var openWritesWarned atomic.Bool

// OpenWritesFloor is the earlier of this statement's start and the start of every other open
// transaction of this database that has written something. A failed read answers nil.
func (s *PGStore) OpenWritesFloor(ctx context.Context) *time.Time {
	at, err := s.scalarTime(ctx, "SELECT LEAST(statement_timestamp(), ("+
		"SELECT MIN(xact_start) FROM pg_stat_activity "+
		"WHERE datname = current_database() AND backend_xid IS NOT NULL AND pid <> pg_backend_pid()))")
	if err != nil {
		if ctx.Err() == nil && !openWritesWarned.Swap(true) {
			slog.WarnContext(ctx, "Cannot read pg_stat_activity, refresh watermark is not held back for open writes: "+err.Error())
		}
		return nil
	}
	return at
}

func (s *PGStore) NewestMemoryUpdatedAt(ctx context.Context, bankID string, q NewestQuery) (*time.Time, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.Store.NewestMemoryUpdatedAt(ctx, c.Conn, bankID, pgstore.RefreshScope(q))
}

func (s *PGStore) MemoriesUpdatedBetween(ctx context.Context, bankID string, q NewestQuery, limit int) ([]pgstore.StoredMemory, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.Store.MemoriesUpdatedBetween(ctx, c.Conn, bankID, pgstore.RefreshScope(q), limit)
}

func (s *PGStore) CountSiblingDocuments(ctx context.Context, bankID string, scope refreshtypes.Scope) (int64, error) {
	match := scope.TagsMatch
	if match == "" {
		match = tags.Any
	}
	flat, err := tags.WhereClause(scope.Tags, 4, "", match)
	if err != nil {
		return 0, err
	}
	groups, err := tags.GroupsWhereClause(scope.TagGroups, flat.Next, "")
	if err != nil {
		return 0, err
	}
	exclude := scope.ExcludeMentalModelIDs
	if exclude == nil {
		exclude = []string{}
	}
	params := append([]any{bankID, exclude, LegacyPendingPlaceholder + "%"}, flat.Params...)
	params = append(params, groups.Params...)
	c, err := s.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	var n int64
	err = c.QueryRow(ctx, "SELECT COUNT(*) FROM "+s.table(ctx, "mental_models")+" "+
		"WHERE bank_id = $1 AND id != ALL($2::text[]) AND LENGTH(TRIM(content)) > 0 "+
		"AND content NOT LIKE $3 "+flat.SQL+" "+groups.SQL, params...).Scan(&n)
	return n, err
}
