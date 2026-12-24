package maintenance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

const (
	retentionBatchSize  = 2000
	retentionMaxBatches = 1000
	retentionPause      = 250 * time.Millisecond
	day                 = 24 * time.Hour
	// Session retention is per bank, so discovery asks for rows this old and each schema is purged by
	// its banks' windows.
	sessionMinDiscoveryDays = 1
	// A longer session_retention_days reaches past year 1: it keeps forever.
	maxRetentionDays = 700_000
)

var errNoEngine = errors.New("maintenance: the loop has no engine")

func (l *Loop) acquire(ctx context.Context) (*pool.Conn, error) {
	var c *pool.Conn
	err := pool.Retry(ctx, 1, func(ctx context.Context) error {
		var err error
		c, err = l.Engine.Pool.Acquire(ctx)
		return err
	})
	return c, err
}

// schemaNames runs a discovery routine whose first column is a schema name.
func (l *Loop) schemaNames(ctx context.Context, sql string, args ...any) ([]string, error) {
	c, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		s, _ := vals[0].(string)
		out = append(out, s)
	}
	return out, rows.Err()
}

// tenant is ctx for the work of schema; ok is false when the deployment does not serve it.
func (l *Loop) tenant(ctx context.Context, schema string) (_ context.Context, ok bool) {
	ctx = fq.WithSchema(ctx, schema)
	for _, t := range l.Engine.Tenants() {
		if t.Schema == schema {
			return apikey.WithCaller(ctx, apikey.Caller{Schema: schema, TenantID: t.ID}), true
		}
	}
	return ctx, schema == l.Static.DatabaseSchema
}

func cutoffDays(now time.Time, days int) time.Time {
	return now.UTC().AddDate(0, 0, -days)
}

func retentionDiscoverySQL(n fq.Names) string {
	return "SELECT * FROM " + n.Routine("schemas_with_expired_rows") + "($1, $2, $3)"
}

// sessionTables are keyed by (bank_id, session_id, seq) instead of an id.
var sessionTables = []string{"session_moments", "session_turns"}

// bankFilter is which banks' rows a session purge pass may delete: only these, or all but exclude.
type bankFilter struct{ only, exclude []string }

func (f bankFilter) sql() (string, []any) {
	switch {
	case f.only != nil:
		return " AND x.bank_id = ANY($3::text[])", []any{f.only}
	case len(f.exclude) > 0:
		return " AND NOT (x.bank_id = ANY($3::text[]))", []any{f.exclude}
	}
	return "", nil
}

// retentionChunkSQL deletes one chunk of expired rows; banks narrows a session table's.
func retentionChunkSQL(table, tsCol, banks string) string {
	schema, name := "", table
	if i := strings.LastIndex(table, "."); i >= 0 {
		schema, name = table[:i+1], table[i+1:]
	}
	if slices.Contains(sessionTables, name) {
		// A turn not saved into its session's document yet is kept, unless the session never saves.
		unsaved := ""
		if name == "session_turns" {
			unsaved = " AND EXISTS (SELECT 1 FROM " + schema + "sessions s" +
				" WHERE s.bank_id = x.bank_id AND s.session_id = x.session_id" +
				" AND (x.seq <= s.saved_seq OR s.settings->>'document' = 'false'))"
		}
		return "WITH expired AS (SELECT x.bank_id, x.session_id, x.seq FROM " + table + " x WHERE x." + tsCol + " < $1" + unsaved + banks +
			" ORDER BY x." + tsCol + " LIMIT $2 FOR UPDATE SKIP LOCKED), removed AS (DELETE FROM " + table +
			" t USING expired e WHERE t.bank_id = e.bank_id AND t.session_id = e.session_id AND t.seq = e.seq RETURNING 1)" +
			" SELECT count(*) FROM removed"
	}
	return `
                    WITH expired AS (SELECT id FROM ` + table + ` WHERE ` + tsCol + ` < $1 ORDER BY ` + tsCol +
		` LIMIT $2 FOR UPDATE SKIP LOCKED), removed AS (DELETE FROM ` + table + ` t USING expired e WHERE t.id = e.id RETURNING 1)
                    SELECT count(*) FROM removed
                    `
}

func (l *Loop) runRetention(ctx context.Context) error {
	s := l.Static
	if s.AuditLogRetentionDays > 0 {
		if _, err := l.purgeExpired(ctx, "audit_log", "started_at", s.AuditLogRetentionDays); err != nil {
			return err
		}
	}
	if s.LLMTraceEnabled && s.LLMTraceRetentionDays > 0 {
		if _, err := l.purgeExpired(ctx, "llm_requests", "started_at", s.LLMTraceRetentionDays); err != nil {
			return err
		}
	}
	if s.EnableSessions {
		if l.Engine == nil {
			return errNoEngine
		}
		days := l.Engine.Config.Bank.SessionRetentionDays
		l.purgeExpiredSessions(ctx, "session_moments", "at", days)
		l.purgeExpiredSessions(ctx, "session_turns", "created_at", days)
	}
	return nil
}

// purgeExpired deletes the rows of table older than days in every schema holding one, with one
// cutoff for the whole sweep. It returns the rows this process deleted.
func (l *Loop) purgeExpired(ctx context.Context, table, tsCol string, days int) (int64, error) {
	if l.Engine == nil {
		return 0, errNoEngine
	}
	schemas, err := l.schemaNames(ctx, retentionDiscoverySQL(l.Engine.Names), table, tsCol, days)
	if err != nil {
		slog.Warn(fmt.Sprintf("Retention sweep discovery failed for %s: %v", table, err))
		return 0, nil
	}
	cutoff := cutoffDays(l.Engine.Clock.Now(), days)
	var total int64
	for _, schema := range schemas {
		deleted, err := l.purgeTableInBatches(ctx, fq.Quote(schema)+"."+table, tsCol, cutoff, bankFilter{})
		if err != nil {
			slog.Warn(fmt.Sprintf("Retention sweep failed for %s.%s: %v", schema, table, err))
			continue
		}
		if deleted > 0 {
			total += deleted
			slog.Info(fmt.Sprintf("Retention sweep %s.%s: DELETE %d", schema, table, deleted))
		}
	}
	return total, nil
}

// purgeExpiredSessions is purgeExpired for a session table, by each bank's session_retention_days:
// one pass for the banks on the server's value, then one per distinct value banks set themselves.
func (l *Loop) purgeExpiredSessions(ctx context.Context, table, tsCol string, defaultDays int) {
	schemas, err := l.schemaNames(ctx, retentionDiscoverySQL(l.Engine.Names), table, tsCol, sessionMinDiscoveryDays)
	if err != nil {
		slog.Warn(fmt.Sprintf("Retention sweep discovery failed for %s: %v", table, err))
		return
	}
	now := l.Engine.Clock.Now()
	for _, schema := range schemas {
		deleted, err := l.purgeSchemaSessions(ctx, schema, table, tsCol, defaultDays, now)
		if err != nil {
			slog.Warn(fmt.Sprintf("Retention sweep failed for %s.%s: %v", schema, table, err))
			continue
		}
		if deleted > 0 {
			slog.Info(fmt.Sprintf("Retention sweep %s.%s: DELETE %d", schema, table, deleted))
		}
	}
}

func (l *Loop) purgeSchemaSessions(ctx context.Context, schema, table, tsCol string, defaultDays int, now time.Time) (int64, error) {
	own, err := l.bankSessionRetention(ctx, schema)
	if err != nil {
		return 0, err
	}
	type window struct {
		days  int
		banks bankFilter
	}
	var windows []window
	if defaultDays > 0 {
		windows = append(windows, window{defaultDays, bankFilter{exclude: slices.Sorted(maps.Keys(own))}})
	}
	byDays := map[int][]string{}
	for bankID, days := range own {
		if days > 0 {
			byDays[days] = append(byDays[days], bankID)
		}
	}
	for _, days := range slices.Sorted(maps.Keys(byDays)) {
		slices.Sort(byDays[days])
		windows = append(windows, window{days, bankFilter{only: byDays[days]}})
	}
	var deleted int64
	for _, w := range windows {
		n, err := l.purgeTableInBatches(ctx, fq.Quote(schema)+"."+table, tsCol, cutoffDays(now, w.days), w.banks)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}

func bankSessionRetentionSQL(schema string) string {
	return "SELECT bank_id, config FROM " + fq.TableExplicit("banks", schema) +
		" WHERE config IS NOT NULL AND config::text ILIKE '%session_retention_days%'"
}

func retentionDays(v any) (int, bool) {
	if _, ok := v.(bool); ok {
		return 0, false
	}
	n, ok := pyval.BigInt(v)
	if !ok || n.Sign() < 0 {
		return 0, false
	}
	if n.Cmp(big.NewInt(maxRetentionDays)) > 0 {
		return 0, true
	}
	return int(n.Int64()), true
}

// bankSessionRetention is the banks of schema that set session_retention_days, with the value. A
// value that is no integer >= 0 is ignored: the bank is on the server's.
func (l *Loop) bankSessionRetention(ctx context.Context, schema string) (map[string]int, error) {
	c, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, bankSessionRetentionSQL(schema))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var bankID string
		var raw []byte
		if err := rows.Scan(&bankID, &raw); err != nil {
			return nil, err
		}
		v, err := pyjson.Loads(raw)
		if err != nil {
			return nil, err
		}
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		value, _ := configresolver.NormalizeDict(m).Get("session_retention_days")
		if days, ok := retentionDays(value); ok {
			out[bankID] = days
		}
	}
	return out, rows.Err()
}

// purgeTableInBatches deletes the expired rows of one qualified table oldest first, in chunks
// that skip rows another sweeper holds, each chunk its own transaction. A short chunk ends it.
func (l *Loop) purgeTableInBatches(ctx context.Context, table, tsCol string, cutoff time.Time, banks bankFilter) (int64, error) {
	batchSize := orDefault(l.retentionBatchSize, retentionBatchSize)
	maxBatches := orDefault(l.retentionMaxBatches, retentionMaxBatches)
	var deleted int64
	for batch := 0; batch < maxBatches; batch++ {
		if l.stopped() {
			return deleted, nil
		}
		if batch > 0 {
			if err := l.pause(ctx, orDefault(l.retentionPause, retentionPause)); err != nil {
				return deleted, err
			}
		}
		removed, err := l.purgeChunk(ctx, table, tsCol, cutoff, batchSize, banks)
		if err != nil {
			return deleted, err
		}
		deleted += removed
		if removed < int64(batchSize) {
			return deleted, nil
		}
	}
	slog.Warn(fmt.Sprintf("Retention sweep hit its per-run batch ceiling on %s after %d row(s); the remainder is left for the next run", table, deleted))
	return deleted, nil
}

func (l *Loop) purgeChunk(ctx context.Context, table, tsCol string, cutoff time.Time, batchSize int, banks bankFilter) (int64, error) {
	c, err := l.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	var removed int64
	err = c.Transaction(ctx, func(ctx context.Context) error {
		where, args := banks.sql()
		return c.QueryRow(ctx, retentionChunkSQL(table, tsCol, where), append([]any{cutoff, batchSize}, args...)...).Scan(&removed)
	})
	return removed, err
}

func reconcileDiscoverySQL(n fq.Names) string {
	return "SELECT schema_name, bank_id FROM " + n.Routine("banks_needing_consolidation") + "()"
}

type reconcileTarget struct{ schema, bankID string }

// runReconcile queues consolidation for the banks with facts no consolidation covers, when the
// bank has observations and auto-consolidation on.
func (l *Loop) runReconcile(ctx context.Context) error {
	e := l.Engine
	if e == nil {
		return errNoEngine
	}
	targets, err := l.reconcileTargets(ctx)
	if err != nil {
		slog.Warn(fmt.Sprintf("Consolidation reconcile discovery failed: %v", err))
		return nil
	}
	if len(targets) == 0 {
		return nil
	}
	submitted, skippedUnknown := 0, 0
	for _, t := range targets {
		if l.stopped() {
			break
		}
		tctx, ok := l.tenant(ctx, t.schema)
		if !ok {
			skippedUnknown++
			continue
		}
		ok, err := l.reconcileBank(tctx, t.bankID)
		if err != nil {
			slog.Warn(fmt.Sprintf("Consolidation reconcile failed for bank %s in %s: %v", t.bankID, t.schema, err))
			continue
		}
		if ok {
			submitted++
		}
	}
	if submitted > 0 || skippedUnknown > 0 {
		msg := fmt.Sprintf("Consolidation reconcile: scheduled %d bank(s)", submitted)
		if skippedUnknown > 0 {
			msg += fmt.Sprintf(", skipped %d in unrecognized schema(s)", skippedUnknown)
		}
		slog.Info(msg)
	}
	return nil
}

func (l *Loop) reconcileTargets(ctx context.Context) ([]reconcileTarget, error) {
	c, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, reconcileDiscoverySQL(l.Engine.Names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []reconcileTarget
	for rows.Next() {
		var t reconcileTarget
		if err := rows.Scan(&t.schema, &t.bankID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (l *Loop) reconcileBank(ctx context.Context, bankID string) (bool, error) {
	res, err := l.Engine.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return false, err
	}
	if !pyval.Truthy(res.Get("enable_observations")) || !pyval.Truthy(res.Get("enable_auto_consolidation")) {
		return false, nil
	}
	if l.submitConsolidation != nil {
		return true, l.submitConsolidation(ctx, bankID)
	}
	_, err = submit.Consolidation(ctx, l.Engine, &engine.RequestContext{Internal: true}, bankID, submit.ConsolidationOptions{})
	return err == nil, err
}

func operationCleanupDiscoverySQL(n fq.Names) string {
	return "SELECT * FROM " + n.Routine("schemas_with_expired_operations") + "($1)"
}

func exportArchivesSQL(table string) string {
	return `SELECT result_metadata FROM ` + table + `
                WHERE operation_type IN ('export_documents', 'export_bank')
                  AND status IN ('completed', 'failed', 'cancelled')
                  AND updated_at < $1
                ORDER BY updated_at, operation_id
                LIMIT $2`
}

// runOperationCleanup prunes one batch of expired terminal operations in each served schema
// that holds one, deleting the stored archives of the export operations it is about to prune.
func (l *Loop) runOperationCleanup(ctx context.Context) error {
	e := l.Engine
	if e == nil {
		return errNoEngine
	}
	s := l.Static
	schemas, err := l.schemaNames(ctx, operationCleanupDiscoverySQL(e.Names), s.OperationRetentionDays)
	if err != nil {
		slog.Warn(fmt.Sprintf("Operation cleanup discovery failed: %v", err))
		return nil
	}
	if len(schemas) == 0 {
		return nil
	}
	cutoff := cutoffDays(e.Clock.Now(), s.OperationRetentionDays)
	var pruned int
	for _, schema := range schemas {
		tctx, ok := l.tenant(ctx, schema)
		if !ok {
			continue
		}
		deleted, err := l.pruneSchema(tctx, fq.TableExplicit("async_operations", schema), cutoff)
		if err != nil {
			slog.Warn(fmt.Sprintf("Operation cleanup failed for schema %s: %v", schema, err))
			continue
		}
		if deleted > 0 {
			pruned += deleted
			slog.Info(fmt.Sprintf("Operation cleanup pruned %d expired terminal operations from %s", deleted, schema))
		}
	}
	if pruned > 0 {
		slog.Info(fmt.Sprintf("Operation cleanup: pruned %d operation(s) total", pruned))
	}
	return nil
}

func (l *Loop) pruneSchema(ctx context.Context, table string, cutoff time.Time) (int, error) {
	batch := l.Static.OperationCleanupBatchSize
	c, err := l.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	if err := l.purgeExpiredExportArchives(ctx, c, table, cutoff, batch); err != nil {
		return 0, err
	}
	var deleted int
	err = c.Transaction(ctx, func(ctx context.Context) error {
		var err error
		deleted, err = queue.PruneTerminalOperations(ctx, c.Conn, table, cutoff, batch)
		return err
	})
	return deleted, err
}

// purgeExpiredExportArchives deletes the stored archives of the export operations the prune
// that follows can reach: the same predicate, order and bound.
func (l *Loop) purgeExpiredExportArchives(ctx context.Context, c *pool.Conn, table string, cutoff time.Time, batch int) error {
	rows, err := c.Query(ctx, exportArchivesSQL(table), cutoff, batch)
	if err != nil {
		return err
	}
	var metas []*string
	for rows.Next() {
		var m *string
		if err := rows.Scan(&m); err != nil {
			rows.Close()
			return err
		}
		metas = append(metas, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, m := range metas {
		if m == nil {
			continue
		}
		v, err := pyjson.LoadsString(*m)
		if err != nil {
			continue
		}
		meta, ok := v.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		key, _ := meta.Get("storage_key")
		if !pyval.Truthy(key) {
			continue
		}
		k, isStr := key.(string)
		if !isStr {
			slog.Warn(fmt.Sprintf("Failed to delete export archive %v", key))
			continue
		}
		if l.Archives != nil {
			l.Archives.DeleteFilesQuietly(ctx, []string{k}, nil)
		}
	}
	return nil
}

// attachmentSweepLookback is how far back the sweep looks: a daily run checks an attachment about seven times.
const attachmentSweepLookback = 7 * 24 * time.Hour

// runAttachmentSweep deletes the attachments of retains that failed before writing their document.
func (l *Loop) runAttachmentSweep(ctx context.Context) error {
	e := l.Engine
	if e == nil {
		return errNoEngine
	}
	before := e.Clock.Now().UTC().Add(-attachments.ReclaimGrace)
	after := before.Add(-attachmentSweepLookback)
	type found struct{ Schema, Bank string }
	var banks []found
	c, err := l.acquire(ctx)
	if err == nil {
		var rows pgx.Rows
		if rows, err = c.Query(ctx, "SELECT schema_name, bank_id FROM "+e.Names.Routine("banks_with_attachments_in_window")+"($1, $2)", after, before); err == nil {
			banks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[found])
		}
		c.Release()
	}
	if err != nil {
		slog.Warn(fmt.Sprintf("Attachment sweep discovery failed: %v", err))
		return nil
	}
	var removed int64
	for _, b := range banks {
		tctx, ok := l.tenant(ctx, b.Schema)
		if !ok {
			continue
		}
		n, err := l.sweepBank(tctx, b.Schema, b.Bank, after, before)
		removed += n
		if err != nil {
			slog.Warn(fmt.Sprintf("Attachment sweep failed for bank %s in %s: %v", b.Bank, b.Schema, err))
		}
	}
	if removed > 0 {
		slog.Info(fmt.Sprintf("Attachment sweep: deleted %d attachment(s) of retains that failed", removed))
	}
	return nil
}

func (l *Loop) sweepBank(ctx context.Context, schema, bankID string, after, before time.Time) (int64, error) {
	c, err := l.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	bucket, _ := l.Engine.Files.(*filestore.Bucket)
	return attachments.Reclaim(ctx, c.Conn, bucket, schema, bankID, after, before, false)
}
