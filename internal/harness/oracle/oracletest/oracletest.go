// Package oracletest holds what every differential test against the Python oracle shares: the
// -oracle.n and -oracle.seed flags and a pool bound to the test's lifetime.
package oracletest

import (
	"flag"
	"math/rand/v2"
	"runtime"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
)

var (
	n    = flag.Int("oracle.n", 1000, "generated cases per oracle target")
	seed = flag.Uint64("oracle.seed", 0, "case generator seed; 0 picks one and logs it")
)

// N is the -oracle.n case count.
func N() int { return *n }

// Rand returns a generator seeded from -oracle.seed, or from a fresh seed, and logs the seed.
func Rand(t testing.TB) *rand.Rand {
	t.Helper()
	s := *seed
	if s == 0 {
		s = rand.Uint64()
	}
	t.Logf("oracle seed %d (repeat with -oracle.seed=%d)", s, s)
	return rand.New(rand.NewPCG(s, s))
}

// Pool starts an oracle pool closed at test cleanup, with GOMAXPROCS processes unless opts.Procs
// is set. It skips the test under -short.
func Pool(t testing.TB, opts oracle.Options) *oracle.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("needs the reference venv (.venv-ref)")
	}
	if opts.Procs == 0 {
		opts.Procs = runtime.GOMAXPROCS(0)
	}
	p, err := oracle.Start(opts)
	if err != nil {
		t.Fatalf("start oracle: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}
