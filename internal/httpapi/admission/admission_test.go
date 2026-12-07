package admission

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
)

func TestFromConfigFormula(t *testing.T) {
	cfg, err := config.Parse([]string{
		"HINDSIGHT_API_ADMISSION_RECALL_MAX_IN_FLIGHT=7",
		"HINDSIGHT_API_ADMISSION_REFLECT_MAX_IN_FLIGHT=-1",
		"HINDSIGHT_API_ADMISSION_RETAIN_MAX_WAIT_MS=0",
		"HINDSIGHT_API_ADMISSION_KB_SEARCH_MAX_WAIT_MS=1500",
	})
	if err != nil {
		t.Fatal(err)
	}
	c := FromConfig(&cfg.Static)
	if got := c.lanes[Recall]; got.MaxInFlight != 7 || got.MaxWaitSeconds != 30 {
		t.Errorf("recall %+v", got)
	}
	if _, on := c.sems[Reflect]; on || c.lanes[Reflect].MaxInFlight != 0 {
		t.Errorf("a negative env must switch the reflect lane off: %+v", c.lanes[Reflect])
	}
	// The derived limit is floored at the per-core value and grows with the CPUs (one worker).
	if got := c.lanes[Retain]; got.MaxInFlight < 32 || got.MaxWaitSeconds != 0 {
		t.Errorf("retain %+v", got)
	}
	if got := c.lanes[KBSearch]; got.MaxWaitSeconds != 1.5 || (runtime.NumCPU() == 1 && got.MaxInFlight != 16) {
		t.Errorf("kb_search %+v", got)
	}
}

func status(t *testing.T, err error) (int, string, string) {
	t.Helper()
	var he *errmap.HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("want an HTTPError, got %v", err)
	}
	ra := ""
	for _, h := range he.Headers {
		if h[0] == "Retry-After" {
			ra = h[1]
		}
	}
	return he.Status, he.Detail.(string), ra
}

func TestRefusalAndRelease(t *testing.T) {
	c := New(map[string]LaneConfig{Recall: {1, 0.05}, Retain: {1, 0}})
	release, err := c.Admit(context.Background(), Recall, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Admit(context.Background(), Recall, false)
	code, detail, ra := status(t, err)
	if code != 503 || detail != "Server is at capacity for 'recall' (1 concurrent); try again shortly." || ra != "1" {
		t.Errorf("got %d %q Retry-After %q", code, detail, ra)
	}
	release()
	r2, err := c.Admit(context.Background(), Recall, false)
	if err != nil {
		t.Fatalf("slot not released: %v", err)
	}
	r2()

	rr, _ := c.Admit(context.Background(), Retain, false)
	start := clock.MonoNow()
	_, err = c.Admit(context.Background(), Retain, false)
	if code, _, _ := status(t, err); code != 503 || clock.Since(start) > time.Second {
		t.Errorf("never-queue lane: %d after %s", code, clock.Since(start))
	}
	rr()

	if rel, err := c.Admit(context.Background(), Reflect, false); err != nil || rel == nil {
		t.Errorf("an operation without a lane must pass: %v", err)
	}
}

func TestAbandoned(t *testing.T) {
	c := New(map[string]LaneConfig{Recall: {1, 30}})
	release, _ := c.Admit(context.Background(), Recall, true)
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	_, err := c.Admit(ctx, Recall, true)
	if code, detail, _ := status(t, err); code != 499 || detail != "client disconnected while queued" {
		t.Errorf("got %d %q", code, detail)
	}

	gone, cancel2 := context.WithCancel(context.Background())
	cancel2()
	free := New(map[string]LaneConfig{Recall: {1, 30}})
	if _, err := free.Admit(gone, Recall, true); err == nil {
		t.Error("a client gone before queueing must not get a slot")
	}
	if rel, err := free.Admit(gone, Recall, false); err != nil {
		t.Errorf("without a disconnect token the context is not watched: %v", err)
	} else {
		rel()
	}
}

func TestRetryAfter(t *testing.T) {
	for waited, want := range map[float64]int{0: 1, 0.001: 1, 0.5: 1, 1.5: 2, 2.5: 2, 3.5: 4, 30.2: 30} {
		if got := RetryAfter(waited); got != want {
			t.Errorf("RetryAfter(%v) = %d, want %d", waited, got, want)
		}
	}
}
