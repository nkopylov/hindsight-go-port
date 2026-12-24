package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

func compareTablesCmd(args []string) error {
	if len(args) != 1 && len(args) != 2 {
		return errors.New("usage: hsload compare-tables RAW.json [DOCUMENT.md]")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	var r compareRun
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if len(args) == 2 {
		return fillDoc(args[1], args[0], &r)
	}
	fmt.Print(tables(&r))
	return nil
}

var kindNames = map[string]string{"recall": "recall, no date", "recall_dated": "recall, with a date", "reflect": "reflect", "retain": "retain"}

type table struct {
	b strings.Builder
}

func (t *table) head(title string, cols ...string) {
	fmt.Fprintf(&t.b, "\n**%s**\n\n| | %s |\n|---|%s\n", title, strings.Join(cols, " | "), strings.Repeat("---|", len(cols)))
}

func (t *table) row(name string, cells ...string) {
	fmt.Fprintf(&t.b, "| %s | %s |\n", name, strings.Join(cells, " | "))
}

func collect(ss []*serverRun, server string, f func(*serverRun) (float64, bool)) []float64 {
	var out []float64
	for _, s := range ss {
		if s.Server == server && !s.Discarded {
			if v, ok := f(s); ok {
				out = append(out, v)
			}
		}
	}
	return out
}

func spreadOf(xs []float64, format string) string {
	if len(xs) == 0 {
		return "–"
	}
	return fmt.Sprintf(format+" ("+format+"–"+format+")", median(xs), slices.Min(xs), slices.Max(xs))
}

// median averages the two middle values of an even count; quantile would take the upper one.
func median(xs []float64) float64 {
	s := slices.Sorted(slices.Values(xs))
	return (s[(len(s)-1)/2] + s[len(s)/2]) / 2
}

func (r *compareRun) cpuSet(key string) string {
	if s, _ := r.Settings[key].(string); s != "" {
		return s
	}
	return "shared by all"
}

func tables(r *compareRun) string {
	t := &table{}
	if r.Kind != "full" {
		t.b.WriteString("**Smoke run: these numbers only show that the harness works.**\n")
	}
	fmt.Fprintf(&t.b, "\n%s; %s; Go port at `%s`.\n%s, Docker with %s CPUs; %s; %v rounds.\n", r.Started, r.Versions["python_server"], r.Versions["go_server"],
		r.Host["cpu"], r.Host["docker_cpus"], strings.Split(r.Versions["postgres"], " on ")[0], r.Settings["rounds"])
	var names []string
	for _, s := range r.Servers {
		names = append(names, s.Name)
	}
	cells := func(f func(server string) string) []string {
		var out []string
		for _, n := range names {
			out = append(out, f(n))
		}
		return out
	}
	phase := func(s *serverRun, kind string, conc bool) *phaseResult {
		for _, p := range s.Phases {
			if p.Kind == kind && (p.Conc > 1) == conc {
				return p
			}
		}
		return nil
	}
	pooled := func(server, kind string, conc bool) []float64 {
		var out []float64
		for _, s := range r.Rounds {
			if p := phase(s, kind, conc); s.Server == server && p != nil {
				out = append(out, p.MS...)
			}
		}
		return out
	}
	perRound := func(server, kind string, conc bool, f func(*phaseResult) float64) []float64 {
		return collect(r.Rounds, server, func(s *serverRun) (float64, bool) {
			p := phase(s, kind, conc)
			if p == nil || len(p.MS) == 0 {
				return 0, false
			}
			return f(p), true
		})
	}
	kinds := []string{"recall", "recall_dated", "reflect", "retain"}
	var load []string
	for _, x := range r.Rounds {
		load = append(load, strings.Fields(x.LoadStart)[0])
	}
	fmt.Fprintf(&t.b, "Bank: %d facts and %d observations. CPUs of the server: %s; of Postgres, the fake model and the client: %s. Other running containers: %s. Load average before each round: %s.\n",
		r.Seed["units_world"]+r.Seed["units_experience"], r.Seed["units_observation"], r.cpuSet("server_cpu_set"), r.cpuSet("other_cpu_set"), r.Host["other_running_containers"], strings.Join(load, ", "))

	t.head("Start to first answer on /health, seconds: median (min–max)", names...)
	for _, db := range []string{"seeded", "empty"} {
		n := 0
		row := cells(func(s string) string {
			xs := collect(r.Startup, s, func(x *serverRun) (float64, bool) { return x.StartMS / 1000, x.DB == db })
			n = max(n, len(xs))
			return spreadOf(xs, "%.2f")
		})
		t.row(fmt.Sprintf("%s database, %d starts", db, n), row...)
	}

	t.head("Memory, MB (10^6 bytes): median of the rounds (min–max)", names...)
	mem := func(at string, f func(memSample) int64) []string {
		return cells(func(server string) string {
			return spreadOf(collect(r.Rounds, server, func(s *serverRun) (float64, bool) {
				for _, m := range s.Mem {
					if m.At == at {
						return float64(f(m)) / 1e6, true
					}
				}
				return 0, false
			}), "%.0f")
		})
	}
	sum := func(f func(procMem) int64) func(memSample) int64 {
		return func(m memSample) (n int64) {
			for _, p := range m.Procs {
				n += f(p)
			}
			return n
		}
	}
	for _, at := range []struct{ key, name string }{{"idle", "idle after start"}, {"after_first_recall", "after the first recall"},
		{"load_end", "at the end of the load"}, {"after_load", "idle after the load"}} {
		t.row(at.name+", RSS, all processes", mem(at.key, sum(func(p procMem) int64 { return p.RSS }))...)
		t.row(at.name+", RSS, main process", mem(at.key, sum(func(p procMem) int64 {
			if p.Main {
				return p.RSS
			}
			return 0
		}))...)
		t.row(at.name+", PSS, all processes", mem(at.key, sum(func(p procMem) int64 { return p.PSS }))...)
	}

	t.head("Latency, one request at a time, ms", names...)
	for _, k := range kinds {
		for _, q := range []struct {
			name string
			q    float64
		}{{"p50", 0.5}, {"p95", 0.95}, {"max", 1}} {
			n := 0
			row := cells(func(s string) string {
				xs := pooled(s, k, false)
				n = max(n, len(xs))
				return fmt.Sprintf("%.1f", quantile(xs, q.q))
			})
			t.row(fmt.Sprintf("%s, %s of %d", kindNames[k], q.name, n), row...)
		}
		t.row(kindNames[k]+", p50 of each round (min–max)", cells(func(s string) string {
			return spreadOf(perRound(s, k, false, func(p *phaseResult) float64 { return quantile(p.MS, 0.5) }), "%.1f")
		})...)
	}
	t.row("first recall after a start", cells(func(s string) string {
		return spreadOf(collect(r.Rounds, s, func(x *serverRun) (float64, bool) { return x.FirstRecallMS, true }), "%.0f")
	})...)

	t.head(fmt.Sprintf("Concurrency %v: requests per second, median of the rounds (min–max), and latency in ms", r.Settings["concurrency"]), names...)
	for _, k := range kinds {
		t.row(kindNames[k]+", requests/s", cells(func(s string) string {
			return spreadOf(perRound(s, k, true, func(p *phaseResult) float64 { return float64(len(p.MS)) / p.WallS }), "%.0f")
		})...)
		t.row(kindNames[k]+", p50", cells(func(s string) string { return fmt.Sprintf("%.1f", quantile(pooled(s, k, true), 0.5)) })...)
		t.row(kindNames[k]+", p95", cells(func(s string) string { return fmt.Sprintf("%.1f", quantile(pooled(s, k, true), 0.95)) })...)
	}

	if s, _ := r.Settings["server_cpu_set"].(string); s != "" {
		t.head(fmt.Sprintf("How busy the CPUs were at concurrency %v, %%: median of the rounds (min–max)", r.Settings["concurrency"]), names...)
		for _, k := range kinds {
			for _, set := range []struct{ key, name string }{{"server", "the server's CPUs"}, {"others", "the CPUs of Postgres, the fake model and the client"}, {"steal", "taken by other virtual machines, all CPUs"}} {
				t.row(kindNames[k]+", "+set.name, cells(func(s string) string {
					return spreadOf(perRound(s, k, true, func(p *phaseResult) float64 { return 100 * p.Busy[set.key] }), "%.0f")
				})...)
			}
		}
	}

	t.head("CPU time per request, ms: median of the rounds (min–max)", names...)
	for _, conc := range []bool{false, true} {
		for _, k := range kinds {
			name := kindNames[k]
			if conc {
				name += fmt.Sprintf(", concurrency %v", r.Settings["concurrency"])
			}
			t.row(name, cells(func(s string) string {
				return spreadOf(perRound(s, k, conc, func(p *phaseResult) float64 { return (p.UserMS + p.SysMS) / float64(len(p.MS)) }), "%.1f")
			})...)
			t.row(name+": Postgres, for comparison", cells(func(s string) string {
				return spreadOf(perRound(s, k, conc, func(p *phaseResult) float64 { return p.PgCPUMS / float64(len(p.MS)) }), "%.1f")
			})...)
		}
	}
	t.row("idle, ms of CPU per second", cells(func(s string) string {
		return spreadOf(collect(r.Rounds, s, func(x *serverRun) (float64, bool) { return x.IdleCPUms, true }), "%.1f")
	})...)

	t.head("Same work: the answers compared request by request", "requests", "identical answer", "memories in both, of all (mean)", "the same, worst request", "the same, first 10 (mean)", "memories in both with equal scores")
	type key struct{ pair, kind string }
	sums, order := map[key]*overlap{}, []key{}
	for _, o := range r.Overlap {
		b, _, _ := strings.Cut(o.B, " #")
		k := key{"python and " + b, o.Kind}
		if b == "python" {
			k.pair = "python and python, two rounds"
		}
		s := sums[k]
		if s == nil {
			s = &overlap{Worst: 1}
			sums[k], order = s, append(order, k)
		}
		s.N, s.Identical, s.Common, s.SameScore = s.N+o.N, s.Identical+o.Identical, s.Common+o.Common, s.SameScore+o.SameScore
		s.Jaccard += o.Jaccard * float64(o.N)
		s.Top10 += o.Top10 * float64(o.N)
		s.Worst = min(s.Worst, o.Worst)
	}
	slices.SortStableFunc(order, func(a, b key) int { return strings.Compare(a.pair, b.pair) })
	for _, k := range order {
		s := sums[k]
		row := []string{fmt.Sprint(s.N), pct(float64(s.Identical), s.N), "", "", "", ""}
		if s.Common > 0 {
			row = append(row[:2], pct(s.Jaccard, s.N), pct(s.Worst, 1), pct(s.Top10, s.N), pct(float64(s.SameScore), s.Common))
		}
		t.row(k.pair+": "+kindNames[k.kind], row...)
	}

	if r.Disk != nil {
		t.head("On disk", "MB (10^6 bytes)")
		for _, k := range slices.Sorted(maps.Keys(r.Disk)) {
			t.row(strings.ReplaceAll(k, "_", " "), fmt.Sprintf("%.1f", float64(r.Disk[k])/1e6))
		}
	}
	failed := map[string]int{}
	for _, s := range r.Rounds {
		for _, p := range s.Phases {
			failed[s.Server] += p.Failed
		}
	}
	fmt.Fprintf(&t.b, "\nFailed requests: %v. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.\n", failed)
	return t.b.String()
}

func pct(n float64, of int) string { return fmt.Sprintf("%.1f%%", 100*n/float64(max(of, 1))) }
