//go:build oracle

package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

var cronFieldBounds = [7][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}, {0, 59}, {1970, 2099}}

var (
	cronMonthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	cronDayNames   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
	cronJunk       = []string{"-5", "x", "5-", "1-2-3", "**", "*/", "/5", "1//2", "1/2/3", "#", "1#", "w", "lw", "15ww", "?5", "l-5", "@", "0x1", "١"}
	cronAliasesGen = []string{"@yearly", "@annually", "@monthly", "@weekly", "@daily", "@midnight", "@hourly", "@HOURLY", "@reboot", "@Daily"}
)

// cronValue is a value of field idx, sometimes just outside the field.
func cronValue(r *rand.Rand, idx int) int {
	lo, hi := cronFieldBounds[idx][0], cronFieldBounds[idx][1]
	switch r.IntN(60) {
	case 0:
		return lo - 1
	case 1:
		return hi + 1
	case 2, 3, 4:
		return lo
	case 5, 6, 7:
		return hi
	}
	if idx == 6 && r.IntN(3) > 0 {
		return 1995 + r.IntN(120)
	}
	return lo + r.IntN(hi-lo+1)
}

func cronName(r *rand.Rand, idx int) string {
	switch idx {
	case 3:
		return cronMonthNames[r.IntN(12)]
	case 4:
		return cronDayNames[r.IntN(7)]
	}
	if r.IntN(2) == 0 {
		return cronMonthNames[r.IntN(12)]
	}
	return cronDayNames[r.IntN(7)]
}

func cronBound(r *rand.Rand, idx int) string {
	if (idx == 3 || idx == 4) && r.IntN(3) == 0 {
		return cronName(r, idx)
	}
	return fmt.Sprint(cronValue(r, idx))
}

func cronStep(r *rand.Rand) int {
	if r.IntN(15) == 0 {
		return 0
	}
	return 1 + r.IntN(r.IntN(40)+1)
}

func cronAtom(r *rand.Rand, idx int) string {
	switch r.IntN(24) {
	case 0, 1, 2:
		return "*"
	case 3, 4, 5:
		return cronBound(r, idx)
	case 6, 7:
		return fmt.Sprintf("*/%d", cronStep(r))
	case 8, 9:
		return cronBound(r, idx) + "-" + cronBound(r, idx)
	case 10:
		return fmt.Sprintf("%s-%s/%d", cronBound(r, idx), cronBound(r, idx), cronStep(r))
	case 11:
		return fmt.Sprintf("%s/%d", cronBound(r, idx), cronStep(r))
	case 12:
		if idx == 2 {
			return []string{"l", fmt.Sprintf("%dw", cronValue(r, 2)), fmt.Sprintf("w%d", cronValue(r, 2)), "?", cronBound(r, 2) + "-l"}[r.IntN(5)]
		}
		return cronBound(r, idx)
	case 13:
		if idx == 4 {
			n := r.IntN(7)
			return []string{fmt.Sprintf("%s#%d", cronBound(r, 4), n), fmt.Sprintf("l%d", cronValue(r, 4)), "?",
				fmt.Sprintf("%s-%s#%d", cronName(r, 4), cronName(r, 4), n)}[r.IntN(4)]
		}
		return cronBound(r, idx)
	case 14:
		if r.IntN(3) == 0 {
			return "?"
		}
		return cronBound(r, idx)
	case 15:
		hashed := []string{"h", "r"}[r.IntN(2)]
		switch r.IntN(4) {
		case 0:
			return hashed
		case 1:
			return fmt.Sprintf("%s(%d-%d)", hashed, cronValue(r, idx), cronValue(r, idx))
		case 2:
			return fmt.Sprintf("%s/%d", hashed, cronStep(r))
		}
		return fmt.Sprintf("%s(%d-%d)/%d", hashed, cronValue(r, idx), cronValue(r, idx), cronStep(r))
	case 16:
		if r.IntN(4) == 0 {
			return cronJunk[r.IntN(len(cronJunk))]
		}
		return cronBound(r, idx)
	}
	return cronBound(r, idx)
}

func cronField(r *rand.Rand, idx int) string {
	parts := []string{cronAtom(r, idx)}
	for r.IntN(4) == 0 {
		parts = append(parts, cronAtom(r, idx))
	}
	return strings.Join(parts, ",")
}

// genCronExpr follows croniter's grammar with mutations: 5, 6 or 7 fields (sometimes another
// count), aliases, case and separator changes.
func genCronExpr(r *rand.Rand) string {
	if r.IntN(30) == 0 {
		return cronAliasesGen[r.IntN(len(cronAliasesGen))]
	}
	n := []int{5, 5, 5, 5, 5, 5, 6, 6, 7, 4, 8}[r.IntN(11)]
	fields := make([]string, n)
	for i := range fields {
		fields[i] = cronField(r, min(i, 6))
	}
	sep := " "
	switch r.IntN(10) {
	case 0:
		sep = "\t"
	case 1:
		sep = "  "
	}
	s := strings.Join(fields, sep)
	if r.IntN(10) == 0 {
		s = strings.ToUpper(s)
	}
	if r.IntN(25) == 0 {
		s = " " + s + "\n"
	}
	return s
}

// genSubsetExpr is genCronExpr redrawn until the expression is in the compared subset.
func genSubsetExpr(r *rand.Rand) string {
	for {
		if e := genCronExpr(r); InSubset(e) {
			return e
		}
	}
}

func genCronMoment(r *rand.Rand) time.Time {
	lo := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	hi := time.Date(2100, 12, 31, 23, 59, 59, 0, time.UTC).Unix()
	t := time.Unix(lo+r.Int64N(hi-lo), 0).UTC()
	switch r.IntN(4) {
	case 0:
		return t.Truncate(time.Minute)
	case 1:
		return t
	}
	return t.Add(time.Duration(r.IntN(1_000_000)) * time.Microsecond)
}

func cronVectors(t *testing.T) []string {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "cron", "vectors.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

func cronCases(t *testing.T, r *rand.Rand, n int, gen func(*rand.Rand) string) []string {
	exprs := cronVectors(t)
	for len(exprs) < n {
		exprs = append(exprs, gen(r))
	}
	return exprs
}

func errClass(err error) string {
	var ce *CronError
	if errors.As(err, &ce) {
		return ce.Class
	}
	return fmt.Sprintf("%T", err)
}

type cronOutside struct {
	Cases           int      `json:"cases"`
	Outside         int      `json:"outside"`
	OutsideValidPy  int      `json:"outside_valid_python"`
	OutsideValidGo  int      `json:"outside_valid_go"`
	OutsideMismatch int      `json:"outside_is_valid_mismatches"`
	Examples        []string `json:"examples"`
}

// TestOracleCronValid compares is_valid with croniter 7.0.0 and InSubset with its Python twin
// on every expression, and reports the expressions outside the subset in out/fuzz/cron-outside.json.
func TestOracleCronValid(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	exprs := cronCases(t, r, oracletest.N(), genCronExpr)
	calls := make([]oracle.BatchCall, 0, 2*len(exprs))
	for _, e := range exprs {
		calls = append(calls, oracle.BatchCall{Fn: "config.cron_valid", Args: map[string]any{"expr": e}},
			oracle.BatchCall{Fn: "cron.in_subset", Args: map[string]any{"expr": e}})
	}
	res, err := pool.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatal(err)
	}
	rep := cronOutside{Cases: len(exprs), Examples: []string{}}
	bad, valid := 0, 0
	for i, e := range exprs {
		v, s := res[2*i], res[2*i+1]
		if v.Err != nil || s.Err != nil {
			t.Fatalf("%q: %v %v", e, v.Err, s.Err)
		}
		pyValid, pySubset := string(v.Raw) == "true", string(s.Raw) == "true"
		goValid, goSubset := IsValid(e), InSubset(e)
		if pyValid {
			valid++
		}
		if goSubset != pySubset {
			bad++
			if bad <= 20 {
				t.Errorf("InSubset(%q): py %v go %v", e, pySubset, goSubset)
			}
		}
		if !pySubset {
			rep.Outside++
			if pyValid {
				rep.OutsideValidPy++
			}
			if goValid {
				rep.OutsideValidGo++
			}
			if goValid != pyValid {
				rep.OutsideMismatch++
			}
			if len(rep.Examples) < 20 {
				rep.Examples = append(rep.Examples, e)
			}
			continue
		}
		if goValid != pyValid {
			bad++
			if bad <= 20 {
				t.Errorf("is_valid(%q): py %v go %v", e, pyValid, goValid)
			}
		}
	}
	t.Logf("cron is_valid/InSubset: %d cases, %d valid, %d outside the subset, %d mismatches", len(exprs), valid, rep.Outside, bad)
	writeCronOutside(t, rep)
}

func writeCronOutside(t *testing.T, rep cronOutside) {
	dir := filepath.Join("..", "..", "out", "fuzz")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cron-outside.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestOracleCronGetPrev compares get_prev on (subset expression, moment in 2000-2100 UTC) pairs:
// the ISO result byte for byte, or the exception class.
func TestOracleCronGetPrev(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	var exprs []string
	for _, e := range cronCases(t, r, oracletest.N(), genSubsetExpr) {
		if InSubset(e) {
			exprs = append(exprs, e)
		}
	}
	bases := make([]time.Time, len(exprs))
	calls := make([]oracle.BatchCall, len(exprs))
	for i, e := range exprs {
		bases[i] = genCronMoment(r)
		calls[i] = oracle.BatchCall{Fn: "cron.get_prev_iso", Args: map[string]any{"expr": e, "base": pyISO(bases[i])}}
	}
	res, err := pool.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatal(err)
	}
	bad, found := 0, 0
	tally := map[string]int{}
	for i, e := range exprs {
		want := ""
		if res[i].Err != nil {
			want = "!" + res[i].Err.Class
			tally[want]++
		} else if err := json.Unmarshal(res[i].Raw, &want); err != nil {
			t.Fatal(err)
		} else {
			found++
			tally[cronFeature(e)]++
		}
		got := ""
		if prev, err := GetPrev(e, bases[i]); err != nil {
			got = "!" + errClass(err)
		} else {
			got = pyISO(prev)
		}
		if got != want {
			bad++
			if bad <= 20 {
				t.Errorf("get_prev(%q, %s): py %s go %s", e, pyISO(bases[i]), want, got)
			}
		}
	}
	t.Logf("cron get_prev: %d cases, %d with a previous fire, %d mismatches; by outcome %v", len(exprs), found, bad, tally)
}

// cronFeature names the syntax a found case exercises, for the coverage line of the log.
func cronFeature(e string) string {
	f := cronFields(e)
	low := strings.Join(f, " ")
	switch {
	case strings.Contains(low, "#"):
		return "nth"
	case len(f) > cronDay && strings.Contains(f[cronDay], "w"):
		return "W"
	case strings.Contains(low, "l"):
		return "L"
	case len(f) == cronYearLen:
		return "7 fields"
	case len(f) == 6:
		return "6 fields"
	case len(f) > cronDOW && !strings.Contains(f[cronDay], "*") && !strings.Contains(f[cronDOW], "*"):
		return "day OR dow"
	}
	return "5 fields"
}

func pyOptISO(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyISO(*t)
}

func genCronLast(r *rand.Rand, now time.Time) *time.Time {
	if r.IntN(6) == 0 {
		return nil
	}
	var d time.Duration
	switch r.IntN(3) {
	case 0:
		d = time.Duration(r.Int64N(int64(2 * time.Hour)))
	case 1:
		d = time.Duration(r.Int64N(int64(40 * 24 * time.Hour)))
	default:
		d = time.Duration(r.Int64N(int64(400 * 24 * time.Hour)))
	}
	v := now.Add(-d).Truncate(time.Microsecond)
	if r.IntN(10) == 0 {
		v = now.Add(d / 10).Truncate(time.Microsecond)
	}
	return &v
}

func genScheduleCron(r *rand.Rand) *string {
	var s string
	switch r.IntN(8) {
	case 0:
		return nil
	case 1:
		s = ""
	case 2:
		s = genCronExpr(r)
	default:
		s = genSubsetExpr(r)
	}
	return &s
}

// TestOracleCronDue compares the scheduled-refresh decision of one mental_models_with_cron row
// (fired_since, full_due) with the maintenance loop's.
func TestOracleCronDue(t *testing.T) {
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	n := oracletest.N()
	rows := make([]cronRow, n)
	nows := make([]time.Time, n)
	calls := make([]oracle.BatchCall, n)
	for i := range rows {
		now := genCronMoment(r)
		row := cronRow{RefreshCron: genScheduleCron(r), FullRefreshCron: genScheduleCron(r)}
		for _, c := range []**string{&row.RefreshCron, &row.FullRefreshCron} {
			if *c != nil && **c != "" && !InSubset(**c) {
				*c = nil
			}
		}
		row.LastRefreshedAt = genCronLast(r, now)
		row.LastFullRefreshedAt = genCronLast(r, now)
		rows[i], nows[i] = row, now
		args := map[string]any{"now": pyISO(now), "last_refreshed_at": pyOptISO(row.LastRefreshedAt),
			"last_full_refreshed_at": pyOptISO(row.LastFullRefreshedAt)}
		if row.RefreshCron != nil {
			args["refresh_cron"] = *row.RefreshCron
		}
		if row.FullRefreshCron != nil {
			args["full_refresh_cron"] = *row.FullRefreshCron
		}
		calls[i] = oracle.BatchCall{Fn: "cron.full_due", Args: args}
	}
	res, err := pool.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatal(err)
	}
	bad, due, full := 0, 0, 0
	for i, row := range rows {
		if res[i].Err != nil {
			t.Fatalf("%+v: %v", row, res[i].Err)
		}
		var py struct{ Due, Full bool }
		if err := json.Unmarshal(res[i].Raw, &py); err != nil {
			t.Fatal(err)
		}
		fires := newPrevFires(nows[i])
		goDue, goFull := fires.scheduleDue(row)
		if py.Due {
			due++
		}
		if py.Full {
			full++
		}
		if goDue != py.Due || goFull != py.Full {
			bad++
			if bad <= 20 {
				t.Errorf("row %s at %s: py due=%v full=%v go due=%v full=%v", describeCronRow(row), pyISO(nows[i]), py.Due, py.Full, goDue, goFull)
			}
		}
	}
	t.Logf("cron full_due: %d cases, %d due, %d full, %d mismatches", n, due, full, bad)
}

func describeCronRow(row cronRow) string {
	s := func(p *string) string {
		if p == nil {
			return "None"
		}
		return fmt.Sprintf("%q", *p)
	}
	return fmt.Sprintf("refresh=%s full=%s last=%v last_full=%v", s(row.RefreshCron), s(row.FullRefreshCron), pyOptISO(row.LastRefreshedAt), pyOptISO(row.LastFullRefreshedAt))
}
