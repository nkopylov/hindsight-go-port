package recall

import (
	"context"
	"os"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

func TestOraclePlannedTargets(t *testing.T) {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	pool := oracletest.Pool(t, oracle.Options{Procs: 1})
	var planned []struct {
		Name, Task, Target string
		Resolves           bool
	}
	if err := pool.CallInto(context.Background(), "recall.planned", map[string]any{}, &planned); err != nil {
		t.Fatal(err)
	}
	for _, p := range planned {
		if !p.Resolves {
			t.Errorf("%s (%s): target %s is not a callable of hindsight_api", p.Name, p.Task, p.Target)
		}
	}
	t.Logf("%d oracle functions planned for later tasks", len(planned))
}
