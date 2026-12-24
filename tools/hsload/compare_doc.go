package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// figure is one line of the document's summary: a value per server, from every sample of the run.
type figure struct {
	name, unit string
	higher     bool // is better
	summary    bool
	of         func(server string) (float64, bool)
}

func (r *compareRun) phases(server, kind string, conc bool) []*phaseResult {
	var out []*phaseResult
	for _, s := range r.Rounds {
		for _, p := range s.Phases {
			if s.Server == server && p.Kind == kind && (p.Conc > 1) == conc && len(p.MS) > 0 {
				out = append(out, p)
			}
		}
	}
	return out
}

func (r *compareRun) figures() []figure {
	mid := func(xs []float64) (float64, bool) {
		if len(xs) == 0 {
			return 0, false
		}
		return median(xs), true
	}
	latency := func(kind string, conc bool, q float64) func(string) (float64, bool) {
		return func(server string) (float64, bool) {
			var ms []float64
			for _, p := range r.phases(server, kind, conc) {
				ms = append(ms, p.MS...)
			}
			return quantile(ms, q), len(ms) > 0
		}
	}
	round := func(kind string, conc bool, f func(*phaseResult) float64) func(string) (float64, bool) {
		return func(server string) (float64, bool) {
			var xs []float64
			for _, p := range r.phases(server, kind, conc) {
				xs = append(xs, f(p))
			}
			return mid(xs)
		}
	}
	start := func(db string) func(string) (float64, bool) {
		return func(server string) (float64, bool) {
			return mid(collect(r.Startup, server, func(s *serverRun) (float64, bool) { return s.StartMS / 1000, s.DB == db }))
		}
	}
	memory := func(at string) func(string) (float64, bool) {
		return func(server string) (float64, bool) {
			return mid(collect(r.Rounds, server, func(s *serverRun) (float64, bool) {
				i := slices.IndexFunc(s.Mem, func(m memSample) bool { return m.At == at })
				if i < 0 {
					return 0, false
				}
				var n int64
				for _, p := range s.Mem[i].Procs {
					n += p.RSS
				}
				return float64(n) / 1e6, true
			}))
		}
	}
	disk := func(python, port string) func(string) (float64, bool) {
		return func(server string) (float64, bool) {
			n := r.Disk[map[string]string{"python": python, "go": port}[server]]
			return float64(n) / 1e6, n > 0
		}
	}
	perReq := func(p *phaseResult) float64 { return (p.UserMS + p.SysMS) / float64(len(p.MS)) }
	rate := func(p *phaseResult) float64 { return float64(len(p.MS)) / p.WallS }

	fs := []figure{
		{"Start, database ready", "s", false, true, start("seeded")},
		{"Start, empty database", "s", false, false, start("empty")},
		{"Memory, idle after start (all processes, RSS)", "MB", false, true, memory("idle")},
		{"Memory, idle after the load (all processes, RSS)", "MB", false, true, memory("after_load")},
	}
	kinds := []string{"recall", "recall_dated", "reflect", "retain"}
	for _, k := range kinds {
		n := strings.ToUpper(kindNames[k][:1]) + kindNames[k][1:]
		fs = append(fs, figure{n + ", p50", "ms", false, true, latency(k, false, 0.5)}, figure{n + ", p95", "ms", false, true, latency(k, false, 0.95)})
	}
	for _, k := range kinds {
		n := fmt.Sprintf("%s, %v at a time", strings.ToUpper(kindNames[k][:1])+kindNames[k][1:], r.Settings["concurrency"])
		fs = append(fs, figure{n + ", requests per second", "", true, true, round(k, true, rate)},
			figure{n + ", p50", "ms", false, false, latency(k, true, 0.5)}, figure{n + ", p95", "ms", false, false, latency(k, true, 0.95)})
	}
	for _, k := range kinds {
		fs = append(fs, figure{"CPU time per request: " + kindNames[k], "ms", false, true, round(k, false, perReq)},
			figure{fmt.Sprintf("CPU time per request: %s, %v at a time", kindNames[k], r.Settings["concurrency"]), "ms", false, false, round(k, true, perReq)})
	}
	return append(fs, figure{"Installed size (virtualenv, binary)", "MB", false, true, disk("python_venv", "go_binary")},
		figure{"Image, compressed (upstream's `-slim`, ours)", "MB", false, true, disk("python_published_slim_image_compressed", "go_published_image_compressed")})
}

func (f figure) show(v float64, ok bool) string {
	switch {
	case !ok:
		return "–"
	case v < 10:
		return strings.TrimSpace(fmt.Sprintf("%.2f %s", v, f.unit))
	case v < 100:
		return strings.TrimSpace(fmt.Sprintf("%.1f %s", v, f.unit))
	}
	return strings.TrimSpace(fmt.Sprintf("%.0f %s", v, f.unit))
}

// results is the document's part between "## Results" and "## Not measured". The list of what Python
// does better comes from the same figures as the summary, so it cannot be forgotten.
func results(r *compareRun) string {
	var sum, faster strings.Builder
	sum.WriteString("### Summary\n\nMedians of all rounds; p95 is over all requests of a kind.\n\n" +
		"| | Hindsight (Python) " + pythonVersion + " | Python, 2 workers | This port | Port against Python |\n|---|---|---|---|---|\n")
	for _, f := range r.figures() {
		py, okPy := f.of("python")
		two, okTwo := f.of("python-2-workers")
		port, okPort := f.of("go")
		if f.summary {
			ratio := "–"
			if okPy && okPort && py > 0 && port > 0 {
				better, times := f.higher == (port > py), max(py, port)/min(py, port)
				switch {
				case times < 1.05:
					ratio = "about equal"
				case better:
					ratio = fmt.Sprintf("%.1f× better", times)
				default:
					ratio = fmt.Sprintf("**%.1f× worse**", times)
				}
			}
			fmt.Fprintf(&sum, "| %s | %s | %s | %s | %s |\n", f.name, f.show(py, okPy), f.show(two, okTwo), f.show(port, okPort), ratio)
		}
		for _, o := range []struct {
			name string
			v    float64
			ok   bool
		}{{"Python", py, okPy}, {"Python with 2 workers", two, okTwo}} {
			if o.ok && okPort && o.v != port && f.higher == (o.v > port) {
				fmt.Fprintf(&faster, "- %s: %s %s, the port %s.\n", f.name, o.name, f.show(o.v, true), f.show(port, true))
			}
		}
	}
	if faster.Len() == 0 {
		faster.WriteString("In none of the figures of the summary, nor at p50 and p95 with several requests at a time.\n")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n### Where Python is better\n\nEvery figure where the port is behind, however little:\n\n%s\n### Machine and versions\n\n", sum.String(), faster.String())
	for _, l := range [][2]string{
		{"Measured", r.Started}, {"CPU", r.Host["cpu"] + ", " + r.Host["arch"] + ", " + r.Host["docker_cpus"] + " CPUs"},
		{"CPUs of the server", r.cpuSet("server_cpu_set")}, {"CPUs of Postgres, the fake model and the client", r.cpuSet("other_cpu_set")},
		{"System", r.Host["docker"] + ", Linux " + r.Host["kernel"]}, {"Python server", r.Versions["python_server"]},
		{"Port", r.Versions["go_server"] + ", " + r.Versions["go"]}, {"Postgres", r.Versions["postgres"]},
	} {
		fmt.Fprintf(&b, "- %s: %s\n", l[0], l[1])
	}
	fmt.Fprintf(&b, "\n### All tables\n%s", tables(r))
	return b.String()
}

func fillDoc(path, raw string, r *compareRun) error {
	if r.Kind != "full" {
		return fmt.Errorf("a %s run does not go into the document", r.Kind)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	head, rest, ok1 := strings.Cut(string(b), "\n## Results\n")
	_, tail, ok2 := strings.Cut(rest, "\n## Not measured\n")
	if !ok1 || !ok2 {
		return fmt.Errorf("%s has no \"## Results\" before \"## Not measured\"", path)
	}
	if i := strings.Index(head, "\n> **No final numbers yet.**"); i >= 0 {
		end := strings.Index(head[i+1:], "\n\n")
		head = head[:i] + head[i+1+end+1:]
	}
	intro := "\nTables from `" + raw + "`, which holds every sample.\n\n"
	return os.WriteFile(path, []byte(head+"\n## Results\n"+intro+results(r)+"\n## Not measured\n"+tail), 0o644)
}
