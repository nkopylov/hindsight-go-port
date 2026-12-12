package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// virtualTime drives writeTerminal's monotonic clock and sleeps without waiting.
type virtualTime struct {
	now    time.Time
	sleeps []time.Duration
	exits  int
}

func (v *virtualTime) install(p *Poller) {
	p.monoNow = func() time.Time { return v.now }
	p.sleep = func(ctx context.Context, d time.Duration) {
		v.sleeps = append(v.sleeps, d)
		v.now = v.now.Add(d)
	}
	p.exitProcess = func() { v.exits++ }
}

func seconds(ns ...int) []time.Duration {
	out := make([]time.Duration, len(ns))
	for i, n := range ns {
		out[i] = time.Duration(n) * time.Second
	}
	return out
}

func TestWriteTerminalBacksOffUntilItLands(t *testing.T) {
	v := &virtualTime{now: time.Unix(1000, 0)}
	p := &Poller{WorkerID: "w"}
	v.install(p)
	var written []string
	fails := 4
	write := func(id string) error {
		if fails > 0 {
			fails--
			return errors.New("connection reset")
		}
		written = append(written, id)
		return nil
	}
	if !p.writeTerminal(context.Background(), &Task{OperationID: "a", Folded: []string{"b"}}, "completed", write) {
		t.Fatal("write did not land")
	}
	if !slices.Equal(v.sleeps, seconds(1, 2, 4, 8)) || !slices.Equal(written, []string{"a", "b"}) || v.exits != 0 {
		t.Fatalf("sleeps %v, written %v, exits %d", v.sleeps, written, v.exits)
	}
}

// TestWriteTerminalGivesUpAtTheDeadline: a database that stays down past 300 s is retried with
// backoff capped at 30 s, then the worker asks the process to stop, once.
func TestWriteTerminalGivesUpAtTheDeadline(t *testing.T) {
	v := &virtualTime{now: time.Unix(1000, 0)}
	p := &Poller{WorkerID: "w"}
	v.install(p)
	attempts := 0
	landed := p.writeTerminal(context.Background(), &Task{OperationID: "a", Schema: ""}, "failed", func(string) error {
		attempts++
		return &pgconn.PgError{Code: "42P01", Message: `relation "async_operations" does not exist`}
	})
	if landed || v.exits != 1 || attempts != 14 {
		t.Fatalf("landed %v, exits %d, attempts %d", landed, v.exits, attempts)
	}
	if want := seconds(1, 2, 4, 8, 16, 30, 30, 30, 30, 30, 30, 30, 30); !slices.Equal(v.sleeps, want) {
		t.Fatalf("sleeps %v, want %v", v.sleeps, want)
	}
}

func TestWriteTerminalStopsWhenCancelled(t *testing.T) {
	v := &virtualTime{now: time.Unix(1000, 0)}
	p := &Poller{WorkerID: "w"}
	v.install(p)
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	landed := p.writeTerminal(ctx, &Task{OperationID: "a"}, "completed", func(string) error {
		attempts++
		if attempts == 2 {
			cancel()
		}
		return errors.New("connection reset")
	})
	if landed || v.exits != 0 || attempts != 2 {
		t.Fatalf("landed %v, exits %d, attempts %d", landed, v.exits, attempts)
	}
}

func TestIsMissingRelation(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&pgconn.PgError{Code: "42P01"}, true},
		{fmt.Errorf("mark failed: %w", &pgconn.PgError{Code: "3F000"}), true},
		{&pyerrors.Error{Class: "RuntimeError", Msg: "x", Ctx: &pgconn.PgError{Code: "42P01"}}, true},
		{&pyerrors.Error{Class: "DatabaseError", Msg: "ORA-00942: table or view does not exist"}, true},
		{&pgconn.PgError{Code: "23505"}, false},
		{errors.New("connection reset"), false},
	} {
		if got := isMissingRelation(c.err); got != c.want {
			t.Errorf("isMissingRelation(%v) = %v", c.err, got)
		}
	}
}
