package audit

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const drainTimeout = 5 * time.Second

// DestructiveActions log one line whatever the audit setting.
var DestructiveActions = map[string]bool{
	"delete_bank": true, "clear_memories": true, "delete_document": true, "delete_documents": true, "delete_mental_model": true,
	"clear_mental_model": true, "delete_page_node": true, "delete_directive": true, "delete_bank_alias": true,
	"delete_webhook": true, "clear_observations": true, "clear_memory_observations": true,
	"import_bank_template": true, "import_documents": true, "import_bank_transfer": true,
}

// Record is one audit_log row to write. Request is a decoded JSON value or nil; ResponseJSON is
// the response document already encoded, or nil.
type Record struct {
	Action, Transport string
	BankID            *string
	StartedAt         time.Time
	EndedAt           *time.Time
	Request           any
	ResponseJSON      []byte
	Metadata          any // a decoded JSON object, nil: {}
}

// Logger writes audit_log rows in the background.
type Logger struct {
	e       *engine.Engine
	allowed map[string]bool
	enabled bool
	writes  sync.WaitGroup
}

// NewLogger reads the action allowlist (empty: every action) and the deployment default of
// audit_log_enabled from the engine's configuration.
func NewLogger(e *engine.Engine) *Logger {
	l := &Logger{e: e, enabled: e.Config.Bank.AuditLogEnabled}
	if acts := e.Config.Static.AuditLogActions; len(acts) > 0 {
		l.allowed = map[string]bool{}
		for _, a := range acts {
			l.allowed[a] = true
		}
	}
	return l
}

// Now is the audit clock.
func (l *Logger) Now() time.Time { return l.e.Clock.Now().UTC() }

// ActionAllowed is the deployment-wide allowlist check.
func (l *Logger) ActionAllowed(action string) bool {
	return l.allowed == nil || l.allowed[action]
}

// ShouldLog is the allowlist and the bank's resolved audit_log_enabled (the deployment default
// without a bank, or when resolving fails).
func (l *Logger) ShouldLog(ctx context.Context, action string, bankID *string) bool {
	if !l.ActionAllowed(action) {
		return false
	}
	if bankID == nil {
		return l.enabled
	}
	res, err := l.e.Resolver.Resolve(ctx, *bankID, true)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Audit config resolution failed for bank=%s: %s; using global default", *bankID, err))
		return l.enabled
	}
	return pyval.Truthy(res.Get("audit_log_enabled"))
}

func pyStrOpt(s *string) string {
	if s == nil {
		return "None"
	}
	return *s
}

func orNone(s string) string {
	if s == "" {
		return "None"
	}
	return s
}

// DestructiveOp starts timing a destructive action; the returned func logs its line with the
// outcome. Other actions get a no-op.
func (l *Logger) DestructiveOp(ctx context.Context, action, transport string, bankID *string) func(ok bool) {
	if !DestructiveActions[action] {
		return func(bool) {}
	}
	start, caller := clock.MonoNow(), apikey.CallerFrom(ctx)
	return func(ok bool) {
		status := "error"
		if ok {
			status = "ok"
		}
		slog.InfoContext(ctx, fmt.Sprintf("destructive_op action=%s bank=%s transport=%s tenant=%s schema=%s api_key_id=%s status=%s duration_ms=%d",
			action, pyStrOpt(bankID), transport, orNone(caller.TenantID), l.e.Names.Schema(ctx), orNone(caller.KeyID), status, clock.Since(start).Milliseconds()))
	}
}

// Log writes r in the background; the caller already decided with ShouldLog.
func (l *Logger) Log(ctx context.Context, r *Record) {
	if !l.ActionAllowed(r.Action) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	l.writes.Add(1)
	go func() {
		defer l.writes.Done()
		l.write(ctx, r)
	}()
}

// Drain waits for scheduled writes, at most 5 s.
func (l *Logger) Drain() {
	done := make(chan struct{})
	go func() {
		l.writes.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(drainTimeout):
		slog.Warn("audit log write: abandoned writes still running at shutdown")
	}
}

func (l *Logger) write(ctx context.Context, r *Record) {
	if l.e.Pool == nil {
		return
	}
	var response any
	if r.ResponseJSON != nil {
		response = string(r.ResponseJSON)
	}
	metadata := SafeJSON(r.Metadata)
	if metadata == nil {
		metadata = "{}"
	}
	err := pool.Retry(ctx, 1, func(ctx context.Context) error {
		c, err := l.e.Pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		_, err = c.Exec(ctx, `
                    INSERT INTO `+l.e.Names.Table(ctx, "audit_log")+`
                        (id, action, transport, bank_id, started_at, ended_at, request, response, metadata)
                    VALUES
                        ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9::jsonb)
                    `, ids.NewUUID(), r.Action, r.Transport, r.BankID, r.StartedAt, r.EndedAt, SafeJSON(r.Request), response, metadata)
		return err
	})
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Audit log write failed for action=%s: %s", r.Action, err))
	}
}

// SafeJSON encodes a decoded JSON value for a jsonb column, nil for nil or a failure. Values
// within 64-bit integers encode with non-finite floats as null; others keep NaN and Infinity, which jsonb refuses.
func SafeJSON(v any) any {
	if v == nil {
		return nil
	}
	if fits64(v) {
		v = finiteOrNull(v)
	}
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		return nil
	}
	return s
}

var maxUint64 = new(big.Int).SetUint64(math.MaxUint64)

func fits64(v any) bool {
	switch x := v.(type) {
	case *big.Int:
		return x.IsInt64() || (x.Sign() > 0 && x.Cmp(maxUint64) <= 0)
	case []any:
		for _, e := range x {
			if !fits64(e) {
				return false
			}
		}
	case *pyjson.OrderedMap:
		for _, e := range x.All() {
			if !fits64(e) {
				return false
			}
		}
	}
	return true
}

func finiteOrNull(v any) any {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = finiteOrNull(e)
		}
		return out
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, finiteOrNull(e))
		}
		return out
	}
	return v
}
