//go:build oracle

package jsonparse

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

func oracleArgs(raw string) map[string]any {
	if utf8.ValidString(raw) {
		return map[string]any{"raw": raw}
	}
	return map[string]any{"raw_hex": hex.EncodeToString([]byte(raw))}
}

func want(r oracle.Result) string {
	if r.Err != nil {
		return "error " + r.Err.Class + ": " + r.Err.Msg
	}
	var s string
	if err := json.Unmarshal(r.Raw, &s); err != nil {
		return "bad oracle result " + string(r.Raw)
	}
	return s
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	rng := oracletest.Rand(t)
	targets := []struct {
		fn    string
		local func(string) (any, error)
	}{
		{"jsonparse.parse_llm_json", Parse},
		{"jsonparse.repair_json", Repair},
	}
	const round = 20000
	total := oracletest.N()
	for _, tg := range targets {
		t.Run(tg.fn, func(t *testing.T) {
			bad := 0
			for done := 0; done < total; done += round {
				n := min(round, total-done)
				inputs := make([]string, n)
				calls := make([]oracle.BatchCall, n)
				for i := range inputs {
					inputs[i] = genCase(rng)
					calls[i] = oracle.BatchCall{Fn: tg.fn, Args: oracleArgs(inputs[i])}
				}
				res, err := pool.CallMany(context.Background(), calls, 250)
				if err != nil {
					t.Fatal(err)
				}
				for i, r := range res {
					if got, w := outcome(tg.local(inputs[i])), want(r); got != w {
						bad++
						if bad <= 10 {
							t.Errorf("input %q\n got  %s\n want %s", inputs[i], got, w)
						}
					}
				}
			}
			t.Logf("%s: %d cases, %d mismatches", tg.fn, total, bad)
			if bad > 0 {
				t.Fail()
			}
		})
	}
}

func TestOracleSeeds(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, raw := range seedCases {
		for _, tg := range []struct {
			fn    string
			local func(string) (any, error)
		}{{"jsonparse.parse_llm_json", Parse}, {"jsonparse.repair_json", Repair}} {
			res, err := pool.CallBatch(context.Background(), []oracle.BatchCall{{Fn: tg.fn, Args: oracleArgs(raw)}})
			if err != nil {
				t.Fatal(err)
			}
			if got, w := outcome(tg.local(raw)), want(res[0]); got != w {
				t.Errorf("%s(%q)\n got  %s\n want %s", tg.fn, raw, got, w)
			}
		}
	}
}

var update = flag.Bool("update", false, "rewrite testdata/jsonparse/golden.jsonl from the oracle")

// TestOracleGolden checks, or with -update rewrites, the committed golden cases: the seeds plus
// 3000 generated cases from a fixed seed.
func TestOracleGolden(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	inputs := append([]string(nil), seedCases...)
	rng := rand.New(rand.NewPCG(8, 8))
	for range 3000 {
		inputs = append(inputs, genCase(rng))
	}
	var calls []oracle.BatchCall
	for _, raw := range inputs {
		calls = append(calls, oracle.BatchCall{Fn: "jsonparse.parse_llm_json", Args: oracleArgs(raw)},
			oracle.BatchCall{Fn: "jsonparse.repair_json", Args: oracleArgs(raw)})
	}
	res, err := pool.CallMany(context.Background(), calls, 250)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i, raw := range inputs {
		c := goldenCase{Raw: raw, Parse: want(res[2*i]), Repair: want(res[2*i+1])}
		if !utf8.ValidString(raw) {
			c.Raw, c.RawHex = "", hex.EncodeToString([]byte(raw))
		}
		line, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if *update {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	old, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(old) != b.String() {
		t.Fatal("golden file is stale: rerun with -update")
	}
}
