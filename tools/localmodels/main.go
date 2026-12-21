// Command localmodels measures the in-process models on the workload that ref.py wrote:
//
//	go run ./tools/localmodels bench OUT_DIR [ROUNDS]
//
// It prints the same lines as `ref.py bench` and compares its results with the ones ref.py left in
// OUT_DIR. docs/reports/local-models.md says how to run both. `localmodels download` only puts the
// two default models into the Hugging Face cache (HF_HOME) and checks that they load.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/localmodel"
)

type workload struct {
	Query  string      `json:"query"`
	Texts  []string    `json:"texts"`
	Pairs  [][2]string `json:"pairs"`
	Long   [][2]string `json:"long"`
	Vecs   [][]float32 `json:"vectors"`
	Scores []float64   `json:"scores"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	ctx := context.Background()
	if len(args) == 1 && args[0] == "download" {
		_, err := localmodel.LoadEmbedder(ctx, localmodel.DefaultEmbedder)
		_, cerr := localmodel.LoadCrossEncoder(ctx, localmodel.DefaultCrossEncoder)
		return errors.Join(err, cerr)
	}
	if len(args) < 2 || len(args) > 3 || args[0] != "bench" {
		return errors.New("usage: localmodels bench OUT_DIR [ROUNDS] | localmodels download")
	}
	rounds := 100
	if len(args) == 3 {
		n, err := strconv.Atoi(args[2])
		if err != nil {
			return err
		}
		rounds = n
	}
	raw, err := os.ReadFile(filepath.Join(args[1], "workload.json"))
	if err != nil {
		return err
	}
	var w workload
	if err := json.Unmarshal(raw, &w); err != nil {
		return err
	}
	fmt.Printf("go %s/%s GOMAXPROCS=%d\n", runtime.GOOS, runtime.GOARCH, runtime.GOMAXPROCS(0))
	started := clock.MonoNow()
	e, err := localmodel.LoadEmbedder(ctx, localmodel.DefaultEmbedder)
	if err != nil {
		return err
	}
	fmt.Printf("%-24s %8.0f ms\n", "load embeddings", ms(started))
	started = clock.MonoNow()
	c, err := localmodel.LoadCrossEncoder(ctx, localmodel.DefaultCrossEncoder)
	if err != nil {
		return err
	}
	fmt.Printf("%-24s %8.0f ms\n", "load reranker", ms(started))
	embed := func(texts []string) func() error {
		return func() error { _, err := e.Embed(ctx, texts); return err }
	}
	predict := func(pairs [][2]string) func() error {
		return func() error { _, err := c.Predict(ctx, pairs); return err }
	}
	for _, b := range []struct {
		name string
		n    int
		f    func() error
	}{
		{"embed 1 query", 40, embed([]string{w.Query})},
		{"embed 8 texts", 20, embed(w.Texts[:8])},
		{"embed 64 texts", 5, embed(w.Texts)},
		{"rerank 32 pairs", 10, predict(w.Pairs[:32])},
		{fmt.Sprintf("rerank %d pairs", len(w.Pairs)), 7, predict(w.Pairs)},
		{fmt.Sprintf("rerank %d long pairs", len(w.Long)), 3, predict(w.Long)},
	} {
		b.n = min(b.n, rounds)
		var took []float64
		var cpu float64
		for i := range b.n + 1 {
			started, cpu0 := clock.MonoNow(), cpuMS()
			if err := b.f(); err != nil {
				return err
			}
			if i > 0 {
				took = append(took, ms(started))
				cpu += (cpuMS() - cpu0) / float64(b.n)
			}
		}
		slices.Sort(took)
		fmt.Printf("%-24s %8.1f ms (%.1f–%.1f, n=%d), CPU %.1f ms\n", b.name, took[len(took)/2], took[0], took[len(took)-1], b.n, cpu)
	}
	status, _ := os.ReadFile("/proc/self/status")
	for l := range strings.Lines(string(status)) {
		if strings.HasPrefix(l, "VmHWM") || strings.HasPrefix(l, "VmRSS") || strings.HasPrefix(l, "RssAnon") {
			fmt.Print(l)
		}
	}
	return compare(ctx, &w, e, c)
}

func ms(since time.Time) float64 { return float64(clock.Since(since).Microseconds()) / 1000 }

func compare(ctx context.Context, w *workload, e *localmodel.Embedder, c *localmodel.CrossEncoder) error {
	if len(w.Vecs) != len(w.Texts) || len(w.Scores) != len(w.Pairs) {
		return fmt.Errorf("workload.json has no Python results to compare with")
	}
	vecs, err := e.Embed(ctx, w.Texts)
	if err != nil {
		return err
	}
	worst, cos := 0.0, 1.0
	for i, v := range vecs {
		dot := 0.0
		for j, f := range v {
			worst = max(worst, math.Abs(float64(f)-float64(w.Vecs[i][j])))
			dot += float64(f) * float64(w.Vecs[i][j])
		}
		cos = min(cos, dot)
	}
	fmt.Printf("vectors against Python: largest difference %.1e, lowest cosine %.8f\n", worst, cos)
	scores, err := c.Predict(ctx, w.Pairs)
	if err != nil {
		return err
	}
	worst = 0
	swapped, gap := 0, 0.0
	for i, s := range scores {
		worst = max(worst, math.Abs(*s-w.Scores[i]))
		for j := range i {
			if (*s-*scores[j])*(w.Scores[i]-w.Scores[j]) < 0 {
				swapped++
				gap = max(gap, math.Abs(w.Scores[i]-w.Scores[j]))
			}
		}
	}
	fmt.Printf("scores against Python: largest difference %.1e; %d of %d pairs of candidates in another order, their Python scores at most %.1e apart\n",
		worst, swapped, len(scores)*(len(scores)-1)/2, gap)
	return nil
}

func cpuMS() float64 {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return float64(u.Utime.Nano()+u.Stime.Nano()) / 1e6
}
