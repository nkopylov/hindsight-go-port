package recall

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

func TestDefaultFactTypeOrder(t *testing.T) {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	pool := oracletest.Pool(t, oracle.Options{Procs: 1})
	order := func(seed int) []string {
		var got []string
		if err := pool.CallInto(context.Background(), "recall.default_fact_types", map[string]any{"hash_seed": seed}, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := order(0); !slices.Equal(got, DefaultFactTypes) {
		t.Fatalf("list(VALID_RECALL_FACT_TYPES) at PYTHONHASHSEED=0 = %q, DefaultFactTypes = %q", got, DefaultFactTypes)
	}
	for seed := 1; seed <= 8; seed++ {
		if got := order(seed); !slices.Equal(got, DefaultFactTypes) {
			t.Logf("PYTHONHASHSEED=%d gives %q: the order is the hash seed's", seed, got)
			return
		}
	}
	t.Fatal("PYTHONHASHSEED 1..8 all give the seed-0 order: the oracle does not apply the hash seed")
}
