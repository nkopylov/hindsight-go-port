package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// G6.4 load thresholds (plan phase 6 P6.1, §5.2); MB is 10^6 bytes.
const (
	maxHWMBytes      = 256e6
	maxIdleRSSBytes  = 100e6
	maxSoakSlopeBpH  = 2e6
	idleTargetLowMB  = 30
	idleTargetHighMB = 60
)

var allSuites = []string{"idle", "recall", "retain", "soak"}

// sample is one row of <suite>.csv; memory columns in bytes, -1 when the probe had no value.
type sample struct {
	T          float64 // seconds since the suite started
	RSS, HWM   int64
	Anon, File int64
	CgCurrent  int64
	CgPeak     int64
	PyRSS      int64
	Goroutines int64
	HeapObj    int64
	HeapGoal   int64
	GoTotal    int64
	GCCycles   int64
	Phase      string
}

var csvHeader = []string{"t_s", "vm_rss", "vm_hwm", "rss_anon", "rss_file", "cgroup_current", "cgroup_peak",
	"python_rss", "goroutines", "heap_objects", "heap_goal", "go_total", "gc_cycles", "phase"}

func (s sample) record() []string {
	r := []string{strconv.FormatFloat(s.T, 'f', 1, 64)}
	for _, v := range []int64{s.RSS, s.HWM, s.Anon, s.File, s.CgCurrent, s.CgPeak, s.PyRSS, s.Goroutines, s.HeapObj, s.HeapGoal, s.GoTotal, s.GCCycles} {
		r = append(r, strconv.FormatInt(v, 10))
	}
	return append(r, s.Phase)
}

func readSamples(path string) ([]sample, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r := csv.NewReader(f)
	head, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !slices.Equal(head, csvHeader) {
		return nil, fmt.Errorf("%s: header %v, want %v", path, head, csvHeader)
	}
	var out []sample
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		s := sample{Phase: rec[len(rec)-1]}
		if s.T, err = strconv.ParseFloat(rec[0], 64); err != nil {
			return nil, fmt.Errorf("%s: t_s %q: %w", path, rec[0], err)
		}
		for i, p := range []*int64{&s.RSS, &s.HWM, &s.Anon, &s.File, &s.CgCurrent, &s.CgPeak, &s.PyRSS, &s.Goroutines, &s.HeapObj, &s.HeapGoal, &s.GoTotal, &s.GCCycles} {
			if *p, err = strconv.ParseInt(rec[i+1], 10, 64); err != nil {
				return nil, fmt.Errorf("%s: %s %q: %w", path, csvHeader[i+1], rec[i+1], err)
			}
		}
		out = append(out, s)
	}
}

// suiteMeta is <suite>.json: what the suite ran and how the requests went.
type suiteMeta struct {
	Suite        string         `json:"suite"`
	Seconds      float64        `json:"seconds"`
	SoakWindowS  float64        `json:"soak_window_s,omitempty"`
	Requests     map[string]int `json:"requests"`   // "<kind> <status>" -> count
	Failed       int            `json:"failed"`     // requests with a transport error or an unexpected status
	Operations   map[string]int `json:"operations"` // "<type> <status> <worker side>" -> count, at the end
	ConsolidInGo bool           `json:"consolidation_in_go"`
	Units        map[string]int `json:"units,omitempty"` // fact_type -> count, at the end
	LatencyP50ms float64        `json:"latency_p50_ms,omitempty"`
	LatencyP99ms float64        `json:"latency_p99_ms,omitempty"`
}

type suiteResult struct {
	Suite       string   `json:"suite"`
	Samples     int      `json:"samples"`
	Seconds     float64  `json:"seconds"`
	HWMMB       float64  `json:"vm_hwm_mb"`
	RSSMaxMB    float64  `json:"vm_rss_max_mb"`
	RSSEndMB    float64  `json:"vm_rss_end_mb"`
	CgPeakMB    float64  `json:"cgroup_peak_mb,omitempty"`
	AnonEndMB   float64  `json:"rss_anon_end_mb,omitempty"`
	GoroutMax   int64    `json:"goroutines_max"`
	SlopeMBph   *float64 `json:"rss_slope_mb_per_h,omitempty"`
	PyRSSMaxMB  float64  `json:"python_rss_max_mb,omitempty"`
	FailedReqs  int      `json:"failed_requests"`
	Problems    []string `json:"problems,omitempty"`
	IdleTargetN string   `json:"idle_target_note,omitempty"`
}

type checkOpts struct {
	suites     []string
	minIdle    time.Duration
	minRecall  time.Duration
	minSoak    time.Duration
	soakWindow time.Duration
}

func mb(b int64) float64 { return float64(b) / 1e6 }

// slope is the least-squares slope of y over x.
func slope(xs, ys []float64) float64 {
	n := float64(len(xs))
	var sx, sy, sxx, sxy float64
	for i := range xs {
		sx += xs[i]
		sy += ys[i]
		sxx += xs[i] * xs[i]
		sxy += xs[i] * ys[i]
	}
	d := n*sxx - sx*sx
	if d == 0 {
		return 0
	}
	return (n*sxy - sx*sy) / d
}

func checkSuite(dir, suite string, o checkOpts) suiteResult {
	r := suiteResult{Suite: suite}
	bad := func(format string, a ...any) { r.Problems = append(r.Problems, fmt.Sprintf(format, a...)) }
	ss, err := readSamples(filepath.Join(dir, suite+".csv"))
	if err != nil {
		bad("%v", err)
		return r
	}
	var meta suiteMeta
	if b, err := os.ReadFile(filepath.Join(dir, suite+".json")); err != nil {
		bad("%v", err)
	} else if err := json.Unmarshal(b, &meta); err != nil {
		bad("%s.json: %v", suite, err)
	}
	r.FailedReqs = meta.Failed
	if meta.Failed > 0 {
		bad("%d failed requests", meta.Failed)
	}
	r.Samples = len(ss)
	if len(ss) < 2 {
		bad("%d samples", len(ss))
		return r
	}
	last := ss[len(ss)-1]
	r.Seconds = last.T
	var hwm, rssMax, cgPeak, pyMax int64
	for _, s := range ss {
		if s.RSS < 0 || s.HWM < 0 {
			bad("t=%.0fs: no VmRSS/VmHWM (probe without /proc)", s.T)
			return r
		}
		hwm, rssMax, cgPeak, pyMax = max(hwm, s.HWM), max(rssMax, s.RSS), max(cgPeak, s.CgPeak), max(pyMax, s.PyRSS)
		r.GoroutMax = max(r.GoroutMax, s.Goroutines)
	}
	r.HWMMB, r.RSSMaxMB, r.RSSEndMB = mb(hwm), mb(rssMax), mb(last.RSS)
	if cgPeak > 0 {
		r.CgPeakMB = mb(cgPeak)
	}
	if last.Anon >= 0 {
		r.AnonEndMB = mb(last.Anon)
	}
	if pyMax > 0 {
		r.PyRSSMaxMB = mb(pyMax)
	}
	if hwm > maxHWMBytes {
		bad("VmHWM %.1f MB > %.0f MB", r.HWMMB, maxHWMBytes/1e6)
	}
	minDur := map[string]time.Duration{"idle": o.minIdle, "recall": o.minRecall, "soak": o.minSoak}[suite]
	if want := minDur.Seconds(); last.T < want-float64(sampleSlack/time.Second) {
		bad("ran %.0f s, want at least %.0f s", last.T, want)
	}
	switch suite {
	case "idle":
		if last.RSS > maxIdleRSSBytes {
			bad("idle VmRSS at the end %.1f MB > %.0f MB", r.RSSEndMB, maxIdleRSSBytes/1e6)
		}
		r.IdleTargetN = fmt.Sprintf("idle VmRSS %.1f MB against the 30-60 MB target (reported, not a condition)", r.RSSEndMB)
		if r.RSSEndMB >= idleTargetLowMB && r.RSSEndMB <= idleTargetHighMB {
			r.IdleTargetN = fmt.Sprintf("idle VmRSS %.1f MB within the 30-60 MB target", r.RSSEndMB)
		}
	case "soak":
		from := last.T - o.soakWindow.Seconds()
		var xs, ys []float64
		for _, s := range ss {
			if s.T >= from {
				xs, ys = append(xs, s.T/3600), append(ys, float64(s.RSS))
			}
		}
		if len(xs) < 2 {
			bad("no samples in the last %s", o.soakWindow)
			break
		}
		sl := slope(xs, ys)
		v := sl / 1e6
		r.SlopeMBph = &v
		if sl > maxSoakSlopeBpH {
			bad("VmRSS slope over the last %s %.2f MB/h > %.0f MB/h", o.soakWindow, v, maxSoakSlopeBpH/1e6)
		}
	case "retain":
		if n := meta.Requests["retain 200"]; n == 0 {
			bad("no retain was accepted")
		}
	}
	return r
}

const sampleSlack = 10 * time.Second

type checkReport struct {
	Dir     string        `json:"dir"`
	Pass    bool          `json:"pass"`
	Suites  []suiteResult `json:"suites"`
	Missing []string      `json:"missing,omitempty"`
}

func runCheck(dir string, o checkOpts, w io.Writer) (checkReport, error) {
	rep := checkReport{Dir: dir, Pass: true}
	for _, s := range o.suites {
		if _, err := os.Stat(filepath.Join(dir, s+".csv")); err != nil {
			rep.Missing = append(rep.Missing, s)
			rep.Pass = false
			continue
		}
		r := checkSuite(dir, s, o)
		if len(r.Problems) > 0 {
			rep.Pass = false
		}
		rep.Suites = append(rep.Suites, r)
	}
	for _, r := range rep.Suites {
		status := "PASS"
		if len(r.Problems) > 0 {
			status = "FAIL"
		}
		line := fmt.Sprintf("%s %-6s %5.0f s  VmHWM %6.1f MB  VmRSS max %6.1f end %6.1f MB  cgroup peak %6.1f MB  goroutines max %d",
			status, r.Suite, r.Seconds, r.HWMMB, r.RSSMaxMB, r.RSSEndMB, r.CgPeakMB, r.GoroutMax)
		if r.SlopeMBph != nil {
			line += fmt.Sprintf("  slope %.2f MB/h", *r.SlopeMBph)
		}
		_, _ = fmt.Fprintln(w, line)
		for _, p := range r.Problems {
			_, _ = fmt.Fprintf(w, "     %s: %s\n", r.Suite, p)
		}
		if r.IdleTargetN != "" {
			_, _ = fmt.Fprintf(w, "     %s\n", r.IdleTargetN)
		}
	}
	for _, m := range rep.Missing {
		_, _ = fmt.Fprintf(w, "FAIL %-6s missing (%s.csv)\n", m, m)
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return rep, err
	}
	return rep, os.WriteFile(filepath.Join(dir, "check.json"), append(b, '\n'), 0o644)
}

func checkCmd(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	suites := fs.String("suites", strings.Join(allSuites, ","), "suites that must be present and pass")
	minIdle := fs.Duration("min-idle", 30*time.Minute, "shortest accepted idle suite")
	minRecall := fs.Duration("min-recall", 30*time.Minute, "shortest accepted recall suite")
	minSoak := fs.Duration("min-soak", 6*time.Hour, "shortest accepted soak suite")
	window := fs.Duration("soak-window", 4*time.Hour, "trailing window of the soak slope")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("usage: hsload check [flags] DIR")
	}
	o := checkOpts{suites: strings.Split(*suites, ","), minIdle: *minIdle, minRecall: *minRecall, minSoak: *minSoak, soakWindow: *window}
	rep, err := runCheck(fs.Arg(0), o, os.Stdout)
	if err != nil {
		return err
	}
	if !rep.Pass {
		return errors.New("hsload check: FAIL")
	}
	fmt.Println("hsload check: PASS")
	return nil
}
