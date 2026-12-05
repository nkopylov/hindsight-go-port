//go:build oracle

package pyfmt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

// oracleTarget is one differential target of TestOracle. A test file registers its targets from
// init(); TestOracle runs each as a subtest with its own logged seed.
type oracleTarget struct {
	name string
	// gen returns the oracle function, its args, and the local answer for case i.
	gen func(r *rand.Rand, i int) (fn string, args any, local func() (any, error))
}

var oracleTargets []oracleTarget

func registerOracle(name string, gen func(r *rand.Rand, i int) (string, any, func() (any, error))) {
	oracleTargets = append(oracleTargets, oracleTarget{name: name, gen: gen})
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range oracleTargets {
		t.Run(tg.name, func(t *testing.T) {
			runOracleTarget(t, pool, tg, oracletest.Rand(t), oracletest.N())
		})
	}
}

func runOracleTarget(t *testing.T, pool *oracle.Pool, tg oracleTarget, r *rand.Rand, n int) {
	calls := make([]oracle.BatchCall, n)
	locals := make([]func() (any, error), n)
	for i := range n {
		fn, args, local := tg.gen(r, i)
		calls[i] = oracle.BatchCall{Fn: fn, Args: args}
		locals[i] = local
	}
	res, err := pool.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatalf("oracle: %v", err)
	}
	mismatches := 0
	outcomes := map[string]int{}
	for i, want := range res {
		if want.Err != nil {
			outcomes[want.Err.Class]++
		} else {
			outcomes["ok"]++
		}
		got, gotErr := locals[i]()
		if msg := compareOracle(want, got, gotErr); msg != "" {
			mismatches++
			if mismatches <= 20 {
				a, _ := json.Marshal(calls[i].Args)
				t.Errorf("case %d %s(%s): %s", i, calls[i].Fn, a, msg)
			}
		}
	}
	t.Logf("target %s: %d cases, %d mismatches (python outcomes %s)", tg.name, n, mismatches, outcomeSummary(outcomes))
}

// compareOracle returns "" when the local answer equals the oracle's, else a description.
// A local error must be a *Error to match a Python exception (class and message).
func compareOracle(want oracle.Result, got any, gotErr error) string {
	if want.Err != nil {
		var pe *Error
		if !errors.As(gotErr, &pe) {
			return "python raised " + want.Err.Class + ": " + quote(want.Err.Msg) + ", go returned " + describe(got, gotErr)
		}
		if pe.Class != want.Err.Class || pe.Msg != want.Err.Msg {
			return "python raised " + want.Err.Class + ": " + quote(want.Err.Msg) + ", go raised " + pe.Class + ": " + quote(pe.Msg)
		}
		return ""
	}
	if gotErr != nil {
		return "python returned " + string(want.Raw) + ", go " + describe(got, gotErr)
	}
	var w any
	if err := json.Unmarshal(want.Raw, &w); err != nil {
		return "bad oracle result: " + err.Error()
	}
	b, err := json.Marshal(got)
	if err != nil {
		return "local result not encodable: " + err.Error()
	}
	var g any
	_ = json.Unmarshal(b, &g)
	if !reflect.DeepEqual(w, g) {
		return "python returned " + string(want.Raw) + ", go returned " + string(b)
	}
	return ""
}

func outcomeSummary(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

func describe(got any, err error) string {
	if err != nil {
		return "error " + quote(err.Error())
	}
	b, _ := json.Marshal(got)
	return "result " + string(b)
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
