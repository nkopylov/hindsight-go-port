package drivertest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
)

// Env is what an operation runs against.
type Env struct {
	Engine *engine.Engine
	Clock  clock.Clock
	RC     *engine.RequestContext
	// Conn is the open transaction of an OpTx step (or a Tx step); nil otherwise.
	Conn *tx.Conn
	// Embeddings is the engine's embeddings client, its dimension settled at startup.
	Embeddings *embeddings.Client
}

// Op executes one operation; args are decoded (Decode). The result must marshal to the JSON the
// Python driver writes for the same operation.
type Op func(ctx context.Context, e *Env, args map[string]any) (any, error)

var (
	regMu    sync.RWMutex
	registry = map[string]Op{}
)

// Register adds op under name: a named op (ensure_bank) or the dotted path the Python driver
// resolves (memories.pg.retain.upsert_document_row, entity_resolver.resolve_entities_batch).
func Register(name string, op Op) {
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := registry[name]; dup {
		panic("drivertest: op registered twice: " + name)
	}
	registry[name] = op
}

func lookup(name string) Op {
	regMu.RLock()
	defer regMu.RUnlock()
	return registry[name]
}

// Ops lists the registered operations, sorted.
func Ops() []string {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]string, 0, len(registry))
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ErrNotImplemented marks an operation Go does not have (yet).
var ErrNotImplemented = errors.New("not implemented in Go")

// PyError is an error that names the Python exception class it stands for.
type PyError interface {
	error
	PyClass() string
}

// ErrorClass is the Python class name the result comparison uses for err.
func ErrorClass(err error) string {
	var pe PyError
	if errors.As(err, &pe) {
		return pe.PyClass()
	}
	var ve *engine.ErrValue
	if errors.As(err, &ve) {
		return "ValueError"
	}
	return fmt.Sprintf("go:%T", err)
}

// Typed is a {"$type": dotted, "fields": {...}} value; an op converts it to its Go struct.
type Typed struct {
	Type   string
	Fields map[string]any
}

// Decode turns the drivers' value tags into Go values: $dt and $date into time.Time, $uuid into
// its string, $tuple into []any, $type into Typed.
func Decode(v any) (any, error) {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			d, err := Decode(e)
			if err != nil {
				return nil, err
			}
			out[i] = d
		}
		return out, nil
	case map[string]any:
		if len(x) == 1 {
			for k, e := range x {
				switch k {
				case "$dt", "$date":
					s, _ := e.(string)
					return parseTime(k, s)
				case "$uuid":
					s, _ := e.(string)
					return s, nil
				case "$tuple":
					l, _ := e.([]any)
					return Decode(l)
				}
			}
		}
		if t, ok := x["$type"].(string); ok {
			f, _ := x["fields"].(map[string]any)
			fd, err := Decode(f)
			if err != nil {
				return nil, err
			}
			fm, _ := fd.(map[string]any)
			return Typed{Type: t, Fields: fm}, nil
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			d, err := Decode(e)
			if err != nil {
				return nil, err
			}
			out[k] = d
		}
		return out, nil
	}
	return v, nil
}

func parseTime(tag, s string) (time.Time, error) {
	layouts := []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02"}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("%s %q: not an ISO time", tag, s)
}
