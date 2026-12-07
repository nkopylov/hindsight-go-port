// Package operations is the async operations API: listing, status with batch-parent rollup,
// cancel, retry and delete, the result_metadata shapes, and the parent aggregation shared with the
// worker. Enqueueing lives in operations/submit.
package operations

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Service runs the operation endpoints over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
}

func New(e *engine.Engine, b *banks.Service) *Service { return &Service{e: e, banks: b} }

// NotFoundError is an operation that is not in the bank: the routes answer 404 with Msg.
type NotFoundError struct{ Msg string }

func (e *NotFoundError) Error() string { return e.Msg }

func notFound(operationID, bankID string) error {
	return &NotFoundError{Msg: fmt.Sprintf("Operation %s not found for bank %s", operationID, bankID)}
}

func conflict(msg string) error { return &engine.ErrValidation{Status: 409, Reason: msg} }

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *Service) table(ctx context.Context) string { return s.e.Names.Table(ctx, "async_operations") }

// ValidationError is a value the response model refuses (the route answers 500).
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

func invalid(field string, v any) error {
	return &ValidationError{Msg: fmt.Sprintf("%s: invalid value %s", field, pyval.Repr(v))}
}

// optStr is a str | None response field.
func optStr(field string, v any) (*string, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		return &x, nil
	}
	return nil, invalid(field, v)
}

// reqInt is an int response field in lax mode: ints, bools and integral floats; a numeric string
// is refused (DV-37).
func reqInt(field string, v any) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		if x == float64(int64(x)) {
			return int64(x), nil
		}
	case *big.Int:
		return 0, &ValidationError{Msg: fmt.Sprintf("%s: integer outside the port's 64-bit range", field)}
	}
	return 0, invalid(field, v)
}

func optInt(field string, v any) (*int64, error) {
	if v == nil {
		return nil, nil
	}
	n, err := reqInt(field, v)
	return &n, err
}

// Progress is an operation's last progress snapshot.
type Progress struct {
	Stage, At        string
	Processed, Total *int64
	// Detail maps counter names to int64 values.
	Detail *pyjson.OrderedMap
}

func progressOf(md *pyjson.OrderedMap) (*Progress, error) {
	v := get(md, "progress")
	if v == nil {
		return nil, nil
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, invalid("progress", v)
	}
	p := &Progress{}
	var err error
	stage, ok1 := get(m, "stage").(string)
	at, ok2 := get(m, "at").(string)
	if !ok1 || !ok2 {
		return nil, invalid("progress", v)
	}
	p.Stage, p.At = stage, at
	if p.Processed, err = optInt("progress.processed", get(m, "processed")); err != nil {
		return nil, err
	}
	if p.Total, err = optInt("progress.total", get(m, "total")); err != nil {
		return nil, err
	}
	if d := get(m, "detail"); d != nil {
		dm, ok := d.(*pyjson.OrderedMap)
		if !ok {
			return nil, invalid("progress.detail", d)
		}
		p.Detail = pyjson.NewOrderedMap()
		for k, x := range dm.All() {
			n, err := reqInt("progress.detail."+k, x)
			if err != nil {
				return nil, err
			}
			p.Detail.Set(k, n)
		}
	}
	return p, nil
}
