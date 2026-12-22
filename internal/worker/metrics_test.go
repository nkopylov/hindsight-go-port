package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type noRows struct{ completedErr error }

func (r noRows) completed(context.Context, string) error              { return r.completedErr }
func (noRows) failed(context.Context, string, string) error           { return nil }
func (noRows) retry(context.Context, string, time.Time, string) error { return nil }
func (noRows) deferred(context.Context, string, time.Time, string, *pyjson.OrderedMap) error {
	return nil
}

func TestFinishedTasksAreCounted(t *testing.T) {
	r := metrics.New()
	metrics.SetDefault(r)
	defer metrics.SetDefault(nil)
	for _, c := range []struct {
		operation string
		rows      noRows
		err       error
	}{
		{"batch_retain", noRows{}, nil},
		{"file_convert_retain", noRows{}, nil},
		{"", noRows{}, nil},
		{"reflect", noRows{errors.New("down")}, nil},
		{"retain", noRows{}, &pyerrors.Error{Class: "ValueError", Msg: "bad"}},
		{"graph_maintenance", noRows{}, &tasks.DeferOperation{At: time.Unix(5000, 0), Reason: "later"}},
	} {
		payload := pyjson.NewOrderedMap()
		payload.Set("type", "consolidation")
		if c.operation != "" {
			payload.Set("operation_type", c.operation)
		}
		p := &Poller{Clock: clock.Real{}, rows: c.rows, Execute: func(context.Context, *Task) error { return c.err }}
		(&virtualTime{now: time.Unix(1000, 0)}).install(p)
		p.run(t.Context(), &Task{OperationID: "o", Payload: payload})
	}
	text, err := r.Render()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for l := range strings.Lines(string(text)) {
		if strings.HasPrefix(l, "hindsight_operation_operations_total{") {
			got = append(got, l)
		}
	}
	if len(got) != 3 || !strings.Contains(got[0], `operation="consolidation"`) || !strings.HasSuffix(got[0], "} 1\n") ||
		!strings.Contains(got[1], `operation="retain"`) || !strings.Contains(got[1], `source="worker",success="false"} 1`) ||
		!strings.Contains(got[2], `source="worker",success="true"} 2`) {
		t.Errorf("got\n%s", strings.Join(got, ""))
	}
}
