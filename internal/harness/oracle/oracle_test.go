package oracle

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func startPool(t *testing.T, opts Options) *Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("needs the reference venv (.venv-ref)")
	}
	p, err := Start(opts)
	if err != nil {
		t.Fatalf("start oracle: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

// Characters Go and Python treat differently somewhere (09 §6, 04 §11); no surrogates (H-7).
var runePool = []rune("aZ09 _-{}{{}}'\"\\\t\n\r\x00\x07\x0b\x0c\x1c\x1d\x1e\x1f\x7f\u0085\u009f\u00a0ßİı" +
	"Σς\u0301\u0308\u200b\u200d\u2028\u2029\u3000\ufeff�日本語中文Ёжü\U0001f600\U0001f9e0\U0001f468\U0001f1e9")

func randString(r *rand.Rand) string {
	n := r.IntN(40)
	out := make([]rune, n)
	for i := range out {
		if r.IntN(8) == 0 {
			out[i] = rune(0x20 + r.IntN(0x2fff))
			for out[i] >= 0xd800 && out[i] <= 0xdfff {
				out[i] = rune(0x20 + r.IntN(0xd000))
			}
		} else {
			out[i] = runePool[r.IntN(len(runePool))]
		}
	}
	return string(out)
}

func runeSlice(s string, start, stop int) string {
	rs := []rune(s)
	start, stop = min(start, len(rs)), min(stop, len(rs))
	if start >= stop {
		return ""
	}
	return string(rs[start:stop])
}

func TestRoundTrip(t *testing.T) {
	p := startPool(t, Options{Procs: 4})
	ctx := context.Background()

	const calls, workers = 10000, 8
	var next, failures atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				i := next.Add(1) - 1
				if i >= calls {
					return
				}
				r := rand.New(rand.NewPCG(uint64(i), 13))
				s := randString(r)
				if err := roundTrip(ctx, p, int(i), s); err != nil {
					if failures.Add(1) <= 10 {
						t.Errorf("call %d (%q): %v", i, s, err)
					}
				}
			}
		})
	}
	wg.Wait()
	if n := failures.Load(); n != 0 {
		t.Fatalf("%d of %d calls failed", n, calls)
	}
	if n := p.Restarts(); n != 0 {
		t.Fatalf("%d restarts without a crash", n)
	}
	t.Logf("%d calls, 0 protocol failures, 0 restarts", calls)

	t.Run("batch", func(t *testing.T) {
		res, err := p.CallBatch(ctx, []BatchCall{
			{Fn: "pyfmt.len", Args: map[string]string{"text": "日本"}},
			{Fn: "pyfmt.format", Args: map[string]any{"template": "{x}"}},
			{Fn: "no.such"},
			{Fn: "pyfmt.len", Args: map[string]any{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 4 || res[0].Err != nil || string(res[0].Raw) != "2" {
			t.Fatalf("batch: %+v", res)
		}
		for i, want := range []string{"", "KeyError", "UnknownFunction", "OracleArgError"} {
			if i > 0 && (res[i].Err == nil || res[i].Err.Class != want || res[i].Raw != nil) {
				t.Errorf("item %d: got %+v, want class %s", i, res[i], want)
			}
		}
		if res, err := p.CallBatch(ctx, nil); err != nil || len(res) != 0 {
			t.Fatalf("empty batch: %v, %v", res, err)
		}

		many := make([]BatchCall, calls)
		strs := make([]string, len(many))
		for i := range many {
			strs[i] = randString(rand.New(rand.NewPCG(uint64(i), 17)))
			many[i] = BatchCall{Fn: "pyfmt.len", Args: map[string]string{"text": strs[i]}}
		}
		res, err = p.CallMany(ctx, many, 333)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != len(many) {
			t.Fatalf("%d results for %d calls", len(res), len(many))
		}
		for i, r := range res {
			var n int
			if r.Err != nil || json.Unmarshal(r.Raw, &n) != nil || n != utf8.RuneCountInString(strs[i]) {
				t.Fatalf("call %d (%q): %s %v", i, strs[i], r.Raw, r.Err)
			}
		}
		if n := p.Restarts(); n != 0 {
			t.Fatalf("%d restarts without a crash", n)
		}
		t.Logf("%d calls in batches of 333, 0 mismatches", len(many))

		q := startPool(t, Options{Procs: 2})
		if _, err := q.CallMany(ctx, []BatchCall{{Fn: "_ctl.exit"}}, 1); !errors.Is(err, ErrExited) {
			t.Fatalf("CallMany with a crashing call: got %v, want ErrExited", err)
		}
		for range 2 {
			res, err := q.CallBatch(ctx, []BatchCall{{Fn: "pyfmt.len", Args: map[string]string{"text": "x"}}})
			if err != nil || string(res[0].Raw) != "1" {
				t.Fatalf("after crash: %v %v", res, err)
			}
		}
		if q.Restarts() != 1 {
			t.Fatalf("restarts = %d, want 1", q.Restarts())
		}
	})

	t.Run("restart after crash", func(t *testing.T) {
		for range 4 { // every process of the pool
			_, err := p.Call(ctx, "_ctl.exit", map[string]any{"code": 3})
			if !errors.Is(err, ErrExited) {
				t.Fatalf("_ctl.exit: got %v, want ErrExited", err)
			}
		}
		for i := range 200 {
			if err := roundTrip(ctx, p, i, "après crash ✓"); err != nil {
				t.Fatalf("after crash: %v", err)
			}
		}
		if p.Restarts() != 4 {
			t.Fatalf("restarts = %d, want 4", p.Restarts())
		}
	})

	t.Run("timeout kills and restarts", func(t *testing.T) {
		q := startPool(t, Options{Timeout: 500 * time.Millisecond})
		if _, err := q.Call(ctx, "_ctl.sleep", map[string]any{"seconds": 30}); !errors.Is(err, ErrTimeout) {
			t.Fatalf("got %v, want ErrTimeout", err)
		}
		if err := roundTrip(ctx, q, 1, "x"); err != nil {
			t.Fatalf("after timeout: %v", err)
		}
		if q.Restarts() != 1 {
			t.Fatalf("restarts = %d, want 1", q.Restarts())
		}
	})

	t.Run("error classes", func(t *testing.T) {
		for fn, want := range map[string]string{"no.such": "UnknownFunction", "pyfmt.len": "OracleArgError"} {
			var pe *Error
			if _, err := p.Call(ctx, fn, map[string]any{}); !errors.As(err, &pe) || pe.Class != want {
				t.Fatalf("%s: got %v, want class %s", fn, err, want)
			}
		}
	})
}

// roundTrip checks one call whose answer Go can compute itself.
func roundTrip(ctx context.Context, p *Pool, i int, s string) error {
	switch i % 4 {
	case 0:
		var got struct{ S string }
		if err := p.CallInto(ctx, "_ctl.echo", map[string]string{"s": s}, &got); err != nil {
			return err
		}
		if got.S != s {
			return errors.New("echo differs: " + got.S)
		}
	case 1:
		var n int
		if err := p.CallInto(ctx, "pyfmt.len", map[string]string{"text": s}, &n); err != nil {
			return err
		}
		if n != utf8.RuneCountInString(s) {
			return errors.New("len differs")
		}
	case 2:
		var got string
		if err := p.CallInto(ctx, "pyfmt.slice", map[string]any{"text": s, "start": 1, "stop": 5}, &got); err != nil {
			return err
		}
		if got != runeSlice(s, 1, 5) {
			return errors.New("slice differs: " + got)
		}
	case 3:
		var pe *Error
		_, err := p.Call(ctx, "pyfmt.format", map[string]any{"template": "{x}"})
		if !errors.As(err, &pe) || pe.Class != "KeyError" || pe.Msg != "'x'" {
			return errors.New("want KeyError 'x', got " + errString(err))
		}
	}
	return nil
}

func errString(err error) string {
	if err == nil {
		return "nil"
	}
	return err.Error()
}

// TestSeeds sends every committed seed through the Go client and checks its expected class.
func TestSeeds(t *testing.T) {
	p := startPool(t, Options{Procs: 4})
	files, err := filepath.Glob("../../../testdata/oracle/seeds/*.jsonl")
	if err != nil || len(files) == 0 {
		t.Fatalf("no seed files: %v", err)
	}
	n := 0
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var seed struct {
				Fn     string          `json:"fn"`
				Args   json.RawMessage `json:"args"`
				Expect string          `json:"expect"`
			}
			if err := json.Unmarshal(sc.Bytes(), &seed); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			_, err := p.Call(context.Background(), seed.Fn, seed.Args)
			got := "ok"
			if pe := (*Error)(nil); errors.As(err, &pe) {
				got = pe.Class
			} else if err != nil {
				t.Fatalf("%s %s: %v", filepath.Base(f), seed.Fn, err)
			}
			if got != seed.Expect {
				t.Errorf("%s %s %s: got %s, want %s", filepath.Base(f), seed.Fn, seed.Args, got, seed.Expect)
			}
			n++
		}
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
		_ = fh.Close()
	}
	t.Logf("%d seeds", n)
}

func TestStartSpawnFailureReturnsPromptly(t *testing.T) {
	t.Setenv("HS_REF_PY", "/nonexistent")
	done := make(chan error, 1)
	go func() {
		p, err := Start(Options{Procs: 3})
		if p != nil {
			p.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Start with HS_REF_PY=/nonexistent: want an error, got nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start with HS_REF_PY=/nonexistent did not return within 5 s")
	}
}
