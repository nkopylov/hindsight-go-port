package main

import (
	"encoding/csv"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeSuite writes <suite>.csv with one sample every 5 s over dur, RSS from rss(t in hours).
func writeSuite(t *testing.T, dir, suite string, dur time.Duration, rss func(h float64) int64, hwmBump int64, meta suiteMeta) {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, suite+".csv"))
	if err != nil {
		t.Fatal(err)
	}
	w := csv.NewWriter(f)
	_ = w.Write(csvHeader)
	var hwm int64
	for ts := 0.0; ts <= dur.Seconds(); ts += 5 {
		r := rss(ts / 3600)
		hwm = max(hwm, r)
		_ = w.Write(sample{T: ts, RSS: r, HWM: hwm + hwmBump, Anon: r / 2, File: r / 4, CgCurrent: r, CgPeak: hwm,
			PyRSS: 400e6, Goroutines: 40, Phase: suite}.record())
	}
	w.Flush()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	meta.Suite = suite
	if meta.Requests == nil {
		meta.Requests = map[string]int{"retain 200": 50}
	}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, suite+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

var planOpts = checkOpts{suites: allSuites, minIdle: 30 * time.Minute, minRecall: 30 * time.Minute, minSoak: 6 * time.Hour, soakWindow: 4 * time.Hour}

func flat(v int64) func(float64) int64 { return func(float64) int64 { return v } }

func greenDir(t *testing.T) string {
	dir := t.TempDir()
	writeSuite(t, dir, "idle", 30*time.Minute, flat(45e6), 0, suiteMeta{})
	writeSuite(t, dir, "recall", 30*time.Minute, flat(80e6), 0, suiteMeta{})
	writeSuite(t, dir, "retain", 5*time.Minute, flat(120e6), 0, suiteMeta{})
	// a warm-up climb in the first 2 h is outside the 4 h window
	writeSuite(t, dir, "soak", 6*time.Hour, func(h float64) int64 {
		return 70e6 + int64(min(h, 2)*10e6) + int64(h*1e6)
	}, 0, suiteMeta{})
	return dir
}

func TestCheckGreen(t *testing.T) {
	dir := greenDir(t)
	rep, err := runCheck(dir, planOpts, io.Discard)
	if err != nil || !rep.Pass {
		t.Fatalf("pass %v err %v: %+v", rep.Pass, err, rep)
	}
	soak := rep.Suites[3]
	if soak.SlopeMBph == nil || *soak.SlopeMBph < 0.99 || *soak.SlopeMBph > 1.01 {
		t.Errorf("soak slope %v, want 1 MB/h", soak.SlopeMBph)
	}
	if !strings.Contains(rep.Suites[0].IdleTargetN, "within") {
		t.Errorf("idle note %q", rep.Suites[0].IdleTargetN)
	}
	if _, err := os.Stat(filepath.Join(dir, "check.json")); err != nil {
		t.Error(err)
	}
}

func TestCheckFailures(t *testing.T) {
	for _, c := range []struct {
		name, want string
		edit       func(t *testing.T, dir string)
	}{
		{"hwm", "VmHWM 300.0 MB > 256 MB", func(t *testing.T, dir string) {
			writeSuite(t, dir, "recall", 30*time.Minute, flat(80e6), 220e6, suiteMeta{})
		}},
		{"idle", "idle VmRSS at the end 101.0 MB > 100 MB", func(t *testing.T, dir string) {
			writeSuite(t, dir, "idle", 30*time.Minute, flat(101e6), 0, suiteMeta{})
		}},
		{"slope", "slope over the last 4h0m0s 3.00 MB/h > 2 MB/h", func(t *testing.T, dir string) {
			writeSuite(t, dir, "soak", 6*time.Hour, func(h float64) int64 { return 70e6 + int64(h*3e6) }, 0, suiteMeta{})
		}},
		{"short", "ran 600 s, want at least 1800 s", func(t *testing.T, dir string) {
			writeSuite(t, dir, "idle", 10*time.Minute, flat(45e6), 0, suiteMeta{})
		}},
		{"failed requests", "3 failed requests", func(t *testing.T, dir string) {
			writeSuite(t, dir, "recall", 30*time.Minute, flat(80e6), 0, suiteMeta{Failed: 3})
		}},
		{"no retain", "no retain was accepted", func(t *testing.T, dir string) {
			writeSuite(t, dir, "retain", 5*time.Minute, flat(80e6), 0, suiteMeta{Requests: map[string]int{"retain 500": 50}})
		}},
		{"no proc", "no VmRSS/VmHWM", func(t *testing.T, dir string) {
			writeSuite(t, dir, "retain", 5*time.Minute, flat(-1), 0, suiteMeta{})
		}},
		{"missing", "FAIL soak   missing", func(t *testing.T, dir string) {
			_ = os.Remove(filepath.Join(dir, "soak.csv"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := greenDir(t)
			c.edit(t, dir)
			var out strings.Builder
			rep, err := runCheck(dir, planOpts, &out)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Pass || !strings.Contains(out.String(), c.want) {
				t.Errorf("pass %v, want a failure with %q:\n%s", rep.Pass, c.want, out.String())
			}
		})
	}
}

func TestCheckSubset(t *testing.T) {
	dir := greenDir(t)
	_ = os.Remove(filepath.Join(dir, "soak.csv"))
	o := planOpts
	o.suites = []string{"idle", "recall", "retain"}
	o.minIdle = 10 * time.Minute
	if rep, err := runCheck(dir, o, io.Discard); err != nil || !rep.Pass {
		t.Fatalf("pass %v err %v: %+v", rep.Pass, err, rep)
	}
}
