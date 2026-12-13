//go:build oracle

package worker

import (
	"context"
	"encoding/json"
	"flag"
	"math"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors/errspec"
)

var updateMatrix = flag.Bool("update-matrix", false, "rewrite the dispatch matrix golden from the Python oracle")

// TestOracleDispatchMatrix runs every matrix cell on Python and Go and compares them; with
// -update-matrix it rewrites the golden TestDispatchMatrix reads.
func TestOracleDispatchMatrix(t *testing.T) {
	oracletest.Cases(t)
	p := oracletest.Pool(t, oracle.Options{})
	cells := matrixCells()
	calls := make([]oracle.BatchCall, len(cells))
	for i, c := range cells {
		calls[i] = oracle.BatchCall{Fn: "worker.dispatch", Args: c}
	}
	res, err := p.CallMany(context.Background(), calls, 100)
	if err != nil {
		t.Fatal(err)
	}
	golden := make([]goldenCell, len(cells))
	bad := 0
	for i, r := range res {
		if r.Err != nil {
			t.Fatalf("cell %d: %v", i, r.Err)
		}
		golden[i] = goldenCell{Cell: cells[i], Result: r.Raw}
		var want any
		if err := json.Unmarshal(r.Raw, &want); err != nil {
			t.Fatal(err)
		}
		got := normalize(t, runCell(t, cells[i]))
		gj, _ := json.Marshal(got)
		wj, _ := json.Marshal(want)
		if string(gj) != string(wj) {
			cj, _ := json.Marshal(cells[i])
			t.Errorf("cell %d %s\n go     %s\n python %s", i, cj, gj, wj)
			if bad++; bad > 10 {
				t.Fatal("stopping after 10 mismatches")
			}
		}
	}
	t.Logf("%d cells", len(cells))
	if *updateMatrix {
		out, err := json.MarshalIndent(golden, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(matrixGolden, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

var (
	fuzzPieces = []string{"fold behind", "write bound", "StatusCode.UNAVAILABLE", "writes are shed", "Fold Behind",
		"different vector dimensions", "embedding", "Embedding", "EMBEDDİNG", "dimension", "DIMENSION", "expected ",
		" dimensions, not ", "expected", "ok", " ", "\n", "é", "😀", "Привет", "statuscode.unavailable", "shed"}
	fuzzClasses = []string{"ValueError", "RuntimeError", "Exception", "TimeoutError", "NotImplementedError",
		"InvalidRetainRequestError", "ProviderContentPolicyError", "ProviderAuthError", "EmbeddingsUnavailableError",
		"BankDeletedError", "ConcurrentAppendConflict", "StoreWriteConflict", "StoreWriteUnavailable",
		"MentalModelRefreshError", "pg", "pg", "pg", "RateLimitError", "AuthenticationError", "PermissionDeniedError",
		"InternalServerError", "BadRequestError", "APIConnectionError", "APITimeoutError", "go-wrap",
		"ProviderRateLimitResetError", "RetryTaskAt", "DeferOperation"}
	fuzzCodes = []string{"23505", "23503", "23502", "23514", "23P01", "23000", "23001", "23999", "HS503", "22000",
		"40P01", "57014", "42P01", "XX000", "08006"}
	fuzzStatus = map[string]int{"RateLimitError": 429, "AuthenticationError": 401, "PermissionDeniedError": 403,
		"InternalServerError": 500, "BadRequestError": 400}
)

func fuzzText(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(5) {
		b.WriteString(fuzzPieces[r.IntN(len(fuzzPieces))])
	}
	return b.String()
}

func takesCause(cls string) bool {
	switch cls {
	case "pg", "ProviderRateLimitResetError", "RetryTaskAt", "DeferOperation", "MentalModelRefreshError",
		"BankDeletedError", "InvalidRetainRequestError", "ConcurrentAppendConflict":
		return false
	}
	return true
}

func takesContext(cls string) bool {
	return takesCause(cls) && fuzzStatus[cls] == 0 && cls != "go-wrap" && !strings.HasPrefix(cls, "API") &&
		cls != "ProviderAuthError" && cls != "ProviderContentPolicyError"
}

func fuzzSpec(r *rand.Rand, depth int) *errspec.Spec {
	cls := fuzzClasses[r.IntN(len(fuzzClasses))]
	if depth >= 3 && cls == "go-wrap" {
		cls = "RuntimeError"
	}
	s := &errspec.Spec{Cls: cls, Msg: fuzzText(r)}
	switch cls {
	case "pg":
		s.Code = fuzzCodes[r.IntN(len(fuzzCodes))]
		if r.IntN(3) == 0 {
			s.Detail = fuzzText(r)
		}
		if r.IntN(4) == 0 {
			s.Hint = fuzzText(r)
		}
	case "ProviderRateLimitResetError", "RetryTaskAt", "DeferOperation":
		s.At = "2026-03-14T13:00:00+00:00"
	case "MentalModelRefreshError":
		s.Retryable = boolp(r.IntN(2) == 0)
	case "APIConnectionError", "APITimeoutError":
		s.Msg = ""
	}
	if st, ok := fuzzStatus[cls]; ok {
		s.Status = st
		if r.IntN(5) == 0 {
			s.Status = 400 + r.IntN(200)
		}
	}
	if cls == "go-wrap" {
		s.Cause = fuzzSpec(r, depth+1)
		return s
	}
	if depth < 3 && takesCause(cls) && r.IntN(3) == 0 {
		s.Cause = fuzzSpec(r, depth+1)
	}
	if depth < 3 && takesContext(cls) && r.IntN(3) == 0 {
		s.Context = fuzzSpec(r, depth+1)
	}
	return s
}

func build(t *testing.T, s *errspec.Spec) error {
	t.Helper()
	err, berr := errspec.Build(*s)
	if berr != nil {
		t.Fatalf("%+v: %v", s, berr)
	}
	return err
}

func TestOracleErrorPredicates(t *testing.T) {
	n := max(oracletest.Cases(t), 100000)
	r := oracletest.Rand(t)
	p := oracletest.Pool(t, oracle.Options{})
	var cases []oracletest.Case
	for range n {
		s := fuzzSpec(r, 0)
		err := build(t, s)
		args := map[string]any{"error": s}
		switch r.IntN(5) {
		case 0:
			cases = append(cases, oracletest.Case{Fn: "worker.format_task_error", Args: args, Want: func() any { return pyerrors.FormatTaskError(err) }})
		case 1:
			cases = append(cases, oracletest.Case{Fn: "worker.is_store_backpressure", Args: args, Want: func() any { return tasks.IsStoreBackpressure(err) }})
		case 2:
			cases = append(cases, oracletest.Case{Fn: "worker.is_append_conflict", Args: args, Want: func() any { return tasks.IsAppendConflict(err) }})
		default:
			cases = append(cases, oracletest.Case{Fn: "worker.is_non_retryable", Args: args, Want: func() any { return tasks.IsNonRetryable(err) }})
		}
	}
	oracletest.Run(t, p, cases)
}

var fuzzJSONScalars = []string{`"a"`, `""`, `"many"`, `" 12 "`, `"+5"`, `"-3"`, `"1_000"`, `"12.0"`, `"1e3"`, `"0x10"`,
	`"١٢"`, `"ééééééééééééééééééééééééé"`,
	`"😀😀😀😀😀😀😀😀😀😀😀😀😀"`,
	`"it's \"quoted\"\n\ttab"`, `" 12　"`, `"00_0"`, `"1_"`, `"-_1"`, `"1_000.00"`, `"1_2.0_0"`, `"12."`, `".0"`,
	`0`, `3`, `-7`, `2.5`, `1.0`, `-0.0`, `1e300`, `9.2e18`, `9.3e18`, `-9.223372036854775808e18`, `NaN`, `-Infinity`,
	`123456789012345678901234567890`,
	`true`, `false`, `null`, `[]`, `[1, "x"]`, `{}`, `{"k": [1.5, null]}`}

// fuzzFactJSON is JSON that the test model Fact{text: str, count: int} rejects.
func fuzzFactJSON(r *rand.Rand) string {
	value := func() string {
		v := fuzzJSONScalars[r.IntN(len(fuzzJSONScalars))]
		if r.IntN(6) == 0 {
			v = `"` + strings.Repeat("x", r.IntN(60)) + `"`
		}
		return v
	}
	if r.IntN(6) == 0 {
		return value()
	}
	var parts []string
	for _, k := range []string{"text", "count", "extra"} {
		if r.IntN(4) != 0 {
			parts = append(parts, `"`+k+`": `+value())
		}
	}
	if r.IntN(2) == 0 {
		for i, j := range r.Perm(len(parts)) {
			parts[i], parts[j] = parts[j], parts[i]
		}
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// TestOraclePydanticFormat compares the task error text of pydantic ValidationErrors of random
// rejected inputs: messages per error type, locations, input reprs and their truncation.
func TestOraclePydanticFormat(t *testing.T) {
	n := max(oracletest.Cases(t), 20000)
	r := oracletest.Rand(t)
	p := oracletest.Pool(t, oracle.Options{})
	var cases []oracletest.Case
	for len(cases) < n {
		s := errspec.Spec{Cls: "pydantic", Msg: fuzzFactJSON(r)}
		err, berr := errspec.Build(s)
		if berr != nil {
			continue
		}
		cases = append(cases, oracletest.Case{Fn: "worker.format_task_error", Args: map[string]any{"error": s},
			Want: func() any { return pyerrors.FormatTaskError(err) }})
	}
	oracletest.Run(t, p, cases)
}

func TestOracleBackoff(t *testing.T) {
	n := max(oracletest.Cases(t), 100000)
	r := oracletest.Rand(t)
	p := oracletest.Pool(t, oracle.Options{})
	var cases []oracletest.Case
	for range n {
		switch r.IntN(3) {
		case 0:
			rc := r.IntN(64)
			if r.IntN(4) == 0 {
				rc = r.IntN(5000)
			}
			cases = append(cases, oracletest.Case{Fn: "worker.consolidation_backoff", Args: map[string]any{"retry_count": rc},
				Want: func() any { return tasks.ConsolidationRetryBackoff(rc) }})
		case 1:
			dc := r.IntN(40) - 2
			if r.IntN(8) == 0 {
				dc = r.IntN(1024)
			}
			u := 0.5 + r.Float64()
			args := map[string]any{"defer_count": dc, "uniform": u}
			base := appendConflictDeferBase
			switch r.IntN(3) {
			case 1:
				base = rateLimitDeferBase
				args["base"] = base
			case 2:
				base = r.Float64() * 100
				args["base"] = base
			}
			cases = append(cases, oracletest.Case{Fn: "worker.append_conflict_defer_seconds", Args: args,
				Want: func() any {
					return oracletest.Bits(AppendConflictDeferSeconds(dc, base, func(float64, float64) float64 { return u }))
				}})
		default:
			x := r.Float64() * 450
			if r.IntN(3) == 0 {
				x = math.Round(x*1e6)/1e6 + float64(r.IntN(3)-1)*5e-7
			}
			x = math.Abs(x)
			cases = append(cases, oracletest.Case{Fn: "worker.timedelta_us", Args: map[string]any{"seconds": oracletest.Bits(x)},
				Want: func() any { return TimedeltaSeconds(x).Microseconds() }})
		}
	}
	oracletest.Run(t, p, cases)
}
