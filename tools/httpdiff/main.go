// Command httpdiff replays a request corpus against the two servers that hsrun pair started and
// reports every difference (plan phase 1 G1.6). It never starts servers itself.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "httpdiff:", err)
		os.Exit(1)
	}
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func run() error {
	corpus := flag.String("corpus", "", "corpus JSONL globs, comma-separated (required)")
	a := flag.String("a", firstEnv("HSRUN_A_URL", "HS_PY_URL"), "side A base URL (default $HSRUN_A_URL, $HS_PY_URL)")
	b := flag.String("b", firstEnv("HSRUN_B_URL", "HS_GO_URL"), "side B base URL (default $HSRUN_B_URL, $HS_GO_URL)")
	rules := flag.String("unstable", "docs/unstable-orders.tsv", "lists and objects whose order is not data")
	out := flag.String("out", "out/httpdiff", "output directory: observations.jsonl, report.json, report.txt")
	basePath := flag.String("base-path", "", "BASE_PATH both servers run with")
	t0 := flag.String("t0", os.Getenv("HSRUN_T0"), "clock-file start (default $HSRUN_T0); times become T0+<s>")
	times := flag.String("times", "exact", "exact (T0+<s>) | rank (R<rank> per body, production mode)")
	ignore := flag.String("ignore", "", "key globs ignored in every body, comma-separated")
	flag.Parse()
	if *corpus == "" || *a == "" || *b == "" {
		return errors.New("usage: httpdiff -corpus GLOBS [-a URL -b URL] (run under hsrun pair)")
	}
	cfg := &httpdiff.Config{
		A:        &httpdiff.Side{Name: "A", Kind: os.Getenv("HSRUN_A_KIND"), BaseURL: strings.TrimRight(*a, "/")},
		B:        &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: strings.TrimRight(*b, "/")},
		BasePath: strings.TrimRight(*basePath, "/"),
	}
	switch *times {
	case "exact":
		if *t0 != "" {
			t, err := clock.Parse(*t0)
			if err != nil {
				return fmt.Errorf("-t0: %w", err)
			}
			cfg.T0 = t
		}
	case "rank":
		cfg.Rank = true
	default:
		return fmt.Errorf("-times %q: want exact or rank", *times)
	}
	for g := range strings.SplitSeq(*ignore, ",") {
		if g = strings.TrimSpace(g); g != "" {
			cfg.Ignore = append(cfg.Ignore, g)
		}
	}
	var err error
	if cfg.Entries, err = httpdiff.LoadCorpus(*corpus); err != nil {
		return err
	}
	if cfg.Rules, err = httpdiff.LoadRules(*rules); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start := clock.MonoNow()
	rep, err := httpdiff.Run(ctx, cfg)
	if err != nil {
		return err
	}
	if err := rep.Write(*out); err != nil {
		return err
	}
	fmt.Print(rep.Text())
	fmt.Printf("httpdiff: %s, %s\n", clock.Since(start).Round(time.Millisecond), *out)
	if rep.Differing > 0 {
		return fmt.Errorf("%d of %d requests differ", rep.Differing, rep.Requests)
	}
	return nil
}
