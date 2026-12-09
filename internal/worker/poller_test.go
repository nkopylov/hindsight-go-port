package worker

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
)

func TestAvailableSlots(t *testing.T) {
	p := &Poller{MaxSlots: 10, Reservations: []queue.Reservation{{Type: "consolidation", Limit: 2}, {Type: "retain", Limit: 3}}}
	for _, c := range []struct {
		inFlight int
		byType   map[string]int
		reserved []int
		shared   int
	}{
		{0, map[string]int{}, []int{2, 3}, 5},
		{2, map[string]int{"retain": 2}, []int{2, 1}, 5},
		{5, map[string]int{"retain": 5}, []int{2, 0}, 3},
		{9, map[string]int{"consolidation": 4, "retain": 5}, []int{0, 0}, 1},
		{12, map[string]int{"graph_maintenance": 12}, []int{2, 3}, 0},
	} {
		p.inFlight, p.byType = c.inFlight, c.byType
		res, shared := p.available()
		for i, r := range res {
			if r.Limit != c.reserved[i] {
				t.Errorf("%v: %s reserved %d, want %d", c.byType, r.Type, r.Limit, c.reserved[i])
			}
		}
		if shared != c.shared {
			t.Errorf("%v: shared %d, want %d", c.byType, shared, c.shared)
		}
	}
}

func TestPortedOnly(t *testing.T) {
	a := PortedOnly()
	if !slices.Equal(a.OperationTypes, []string{"retain", "graph_maintenance"}) || !slices.Equal(a.WithoutPayloadKeys, []string{"_file_metadata"}) {
		t.Errorf("%+v", a)
	}
	for _, p := range ported {
		if slices.Contains(notPorted, p.taskType) {
			t.Errorf("%s is both ported and not ported", p.taskType)
		}
	}
}

func TestFormatTaskError(t *testing.T) {
	if got := FormatTaskError(&entry.InvalidRetainRequestError{Msg: "bad"}); got != "InvalidRetainRequestError: bad" {
		t.Error(got)
	}
	if got := FormatTaskError(&NotPortedError{Type: "consolidation"}); got != "NotImplementedError: task type consolidation is not ported yet" {
		t.Error(got)
	}
	if got := FormatTaskError(errors.New("")); got != "Exception" {
		t.Error(got)
	}
}

func TestIsNonRetryable(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&entry.InvalidRetainRequestError{Msg: "x"}, true},
		{&pgconn.PgError{Code: "23505"}, true},
		{&pgconn.PgError{Code: "23503"}, false},
		{&pgconn.PgError{Code: "40P01"}, false},
		{errors.New("different vector dimensions 384 and 0"), true},
		{errors.New("embedding 0 has dimension 0; expected 384"), true},
		{errors.New("connection reset"), false},
	} {
		if got := tasks.IsNonRetryable(c.err); got != c.want {
			t.Errorf("%v: %t", c.err, got)
		}
	}
}
