package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// hsload compare --profile: where the time of one request goes. The servers reach Postgres and the
// stub through a relay that sees every exchange, and the Go server serves its own profiles. None of
// this is there in a measured run.

const (
	relayPg    = "127.0.0.1:15432"
	relayStub  = "127.0.0.1:18081"
	relayStats = "127.0.0.1:18082"
	debugAddr  = "127.0.0.1:6060"
	profileCPU = 20 // seconds of CPU samples per request kind
)

// exchange is one round trip: from the first byte sent to the last byte answered before the next send.
type exchange struct {
	To    string `json:"to"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	SQL   []stmt `json:"sql,omitempty"`
}

type stmt struct {
	Text string `json:"text"`
	Step string `json:"step"` // parse, run
}

type relay struct {
	mu   sync.Mutex
	done []*exchange
}

func relayCmd() error {
	r := &relay{}
	for _, l := range []struct{ name, addr, to string }{{"postgres", relayPg, "pg:5432"}, {"stub", relayStub, "stub:" + stubPort}} {
		ln, err := net.Listen("tcp", l.addr)
		if err != nil {
			return err
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go r.pipe(c, l.name, l.to)
			}
		}()
	}
	return http.ListenAndServe(relayStats, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		_ = json.NewEncoder(w).Encode(r.done)
		r.done = nil
	}))
}

func (r *relay) pipe(client net.Conn, name, to string) {
	server, err := net.Dial("tcp", to)
	if err != nil {
		_ = client.Close()
		return
	}
	var cur *exchange
	answered := true
	pg := &pgStream{names: map[string]string{}}
	forward := func(dst, src net.Conn, seen func([]byte)) {
		buf := make([]byte, 64<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				seen(buf[:n])
				if _, werr := dst.Write(buf[:n]); werr != nil {
					err = werr
				}
			}
			if err != nil {
				_ = dst.Close()
				_ = src.Close()
				return
			}
		}
	}
	go forward(server, client, func(b []byte) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if answered {
			cur, answered = &exchange{To: name, Start: clock.MonoNow().UnixNano()}, false
			r.done = append(r.done, cur)
		}
		if name == "postgres" {
			cur.SQL = append(cur.SQL, pg.feed(b)...)
		}
	})
	forward(client, server, func([]byte) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if cur != nil {
			cur.End, answered = clock.MonoNow().UnixNano(), true
		}
	})
}

// pgStream reads the frontend messages of one connection: which statements it parses and runs.
type pgStream struct {
	buf     []byte
	started bool
	names   map[string]string
}

func (p *pgStream) feed(b []byte) (out []stmt) {
	p.buf = append(p.buf, b...)
	for {
		head := 0
		if p.started {
			head = 1
		}
		if len(p.buf) < head+4 {
			return out
		}
		n := head + int(binary.BigEndian.Uint32(p.buf[head:]))
		if len(p.buf) < n {
			return out
		}
		msg := p.buf[head+4 : n]
		switch {
		case !p.started:
			// SSLRequest and GSSENCRequest come before the startup message.
			code := binary.BigEndian.Uint32(msg)
			p.started = code != 80877103 && code != 80877104
		case p.buf[0] == 'Q':
			out = append(out, stmt{cstring(&msg), "run"})
		case p.buf[0] == 'P':
			name := cstring(&msg)
			p.names[name] = cstring(&msg)
			out = append(out, stmt{p.names[name], "parse"})
		case p.buf[0] == 'B':
			cstring(&msg)
			out = append(out, stmt{p.names[cstring(&msg)], "run"})
		}
		p.buf = p.buf[n:]
	}
}

func cstring(b *[]byte) string {
	s, rest, _ := bytes.Cut(*b, []byte{0})
	*b = rest
	return string(s)
}

// sqlUse is per request; the time is that of the round trips which carried the statement.
type sqlUse struct {
	Runs  float64 `json:"runs"`
	Trips float64 `json:"round_trips"`
	MS    float64 `json:"ms"`
}

type kindProfile struct {
	Kind      string            `json:"kind"`
	N         int               `json:"n"`
	P50       float64           `json:"p50_ms"`
	Wall      float64           `json:"wall_ms"`
	CPU       float64           `json:"cpu_ms"`
	PgCPU     float64           `json:"postgres_cpu_ms"`
	Pg        float64           `json:"waiting_for_postgres_ms"`
	Stub      float64           `json:"waiting_for_stub_ms"`
	Neither   float64           `json:"waiting_for_neither_ms"`
	PgTrips   float64           `json:"postgres_round_trips"`
	StubTrips float64           `json:"stub_calls"`
	Runs      float64           `json:"statements_run"`
	Parses    float64           `json:"statements_parsed"`
	After     float64           `json:"statements_run_after_the_answer"`
	SQL       map[string]sqlUse `json:"sql"`
	Loop      int               `json:"profiled_requests,omitempty"`
	LoopS     float64           `json:"profiled_wall_s,omitempty"`
	AllocKB   float64           `json:"allocated_kb,omitempty"`
	GCs       float64           `json:"gc_cycles_per_request,omitempty"`
	CPUProf   []byte            `json:"cpu_profile,omitempty"`
	HeapBase  []byte            `json:"heap_before,omitempty"`
	HeapEnd   []byte            `json:"heap_after,omitempty"`
}

func fetch(url string) ([]byte, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("%s: %d %.200s", url, resp.StatusCode, b)
	}
	return b, err
}

func exchanges() ([]*exchange, error) {
	b, err := fetch("http://" + relayStats)
	if err != nil {
		return nil, err
	}
	var out []*exchange
	return out, json.Unmarshal(b, &out)
}

// covered is the time inside [from, to) that at least one exchange with one of the names was open.
func covered(xs []*exchange, from, to int64, names ...string) (ns int64) {
	xs = slices.Clone(xs)
	slices.SortFunc(xs, func(a, b *exchange) int { return int(a.Start - b.Start) })
	at := from
	for _, x := range xs {
		if !slices.Contains(names, x.To) || x.End == 0 {
			continue
		}
		if s, e := max(x.Start, at), min(x.End, to); e > s {
			ns, at = ns+e-s, e
		}
	}
	return ns
}

func (s *serverProc) profile(p *plan, ph phaseSpec, load []request, goServer bool) (*kindProfile, error) {
	send := func(q request) (float64, error) {
		r := s.send(ph.Kind, q)
		if r.err != "" {
			return 0, errors.New(ph.Kind + ": " + r.err)
		}
		return r.ms, nil
	}
	for _, q := range ph.Reqs[:ph.Warmup] {
		if _, err := send(q); err != nil {
			return nil, err
		}
	}
	reqs := ph.Reqs[ph.Warmup:]
	if _, err := exchanges(); err != nil {
		return nil, err
	}
	out := &kindProfile{Kind: ph.Kind, N: len(reqs), SQL: map[string]sqlUse{}}
	u0, s0, err := cpu(s.cgroup)
	if err != nil {
		return nil, err
	}
	pu0, ps0, _ := cpu(p.PgCgroup)
	t0 := clock.MonoNow()
	windows := make([][2]int64, len(reqs))
	ms := make([]float64, len(reqs))
	for i, q := range reqs {
		windows[i][0] = clock.MonoNow().UnixNano()
		if ms[i], err = send(q); err != nil {
			return nil, err
		}
		windows[i][1] = clock.MonoNow().UnixNano()
	}
	wall := clock.Since(t0)
	u1, s1, _ := cpu(s.cgroup)
	pu1, ps1, _ := cpu(p.PgCgroup)
	xs, err := exchanges()
	if err != nil {
		return nil, err
	}
	n := float64(len(reqs))
	out.P50, out.Wall = median(ms), wall.Seconds()*1000/n
	out.CPU, out.PgCPU = (u1+s1-u0-s0)/n, (pu1+ps1-pu0-ps0)/n
	for _, w := range windows {
		pg, stub, any := covered(xs, w[0], w[1], "postgres"), covered(xs, w[0], w[1], "stub"), covered(xs, w[0], w[1], "postgres", "stub")
		out.Pg += float64(pg) / 1e6 / n
		out.Stub += float64(stub) / 1e6 / n
		out.Neither += float64(w[1]-w[0]-any) / 1e6 / n
		for _, x := range xs {
			if x.Start < w[0] || x.Start >= w[1] {
				continue
			}
			if x.To == "stub" {
				out.StubTrips += 1 / n
				continue
			}
			out.PgTrips += 1 / n
			for _, q := range x.SQL {
				text := strings.ReplaceAll(strings.Join(strings.Fields(q.Text), " "), `"public".`, "public.")
				text = text[:min(len(text), 130)]
				u := out.SQL[text]
				u.Trips += 1 / n / float64(len(x.SQL))
				u.MS += float64(max(0, x.End-x.Start)) / 1e6 / n / float64(len(x.SQL))
				if q.Step == "parse" {
					out.Parses += 1 / n
				} else {
					out.Runs += 1 / n
					u.Runs += 1 / n
				}
				out.SQL[text] = u
			}
		}
	}
	for _, x := range xs {
		if !slices.ContainsFunc(windows, func(w [2]int64) bool { return x.Start >= w[0] && x.Start < w[1] }) {
			for _, q := range x.SQL {
				if q.Step == "run" {
					out.After += 1 / n
				}
			}
		}
	}
	if !goServer {
		return out, nil
	}

	seconds := int(min(400, max(10, profileCPU/((u1+s1-u0-s0)/1000/wall.Seconds()))))
	if out.HeapBase, err = fetch("http://" + debugAddr + "/debug/pprof/heap?gc=1"); err != nil {
		return nil, err
	}
	m0, err := memstats()
	if err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	t0 = clock.MonoNow()
	go func() {
		var err error
		out.CPUProf, err = fetch(fmt.Sprintf("http://%s/debug/pprof/profile?seconds=%d", debugAddr, seconds))
		done <- err
	}()
	for finished := false; !finished; out.Loop++ {
		if _, err := send(load[out.Loop%len(load)]); err != nil {
			return nil, err
		}
		select {
		case err := <-done:
			if err != nil {
				return nil, err
			}
			finished = true
		default:
		}
	}
	out.LoopS = round3(clock.Since(t0).Seconds())
	m1, err := memstats()
	if err != nil {
		return nil, err
	}
	out.AllocKB = (m1.TotalAlloc - m0.TotalAlloc) / 1024 / float64(out.Loop)
	out.GCs = (m1.NumGC - m0.NumGC) / float64(out.Loop)
	out.HeapEnd, err = fetch("http://" + debugAddr + "/debug/pprof/heap?gc=1")
	return out, err
}

type goMem struct{ TotalAlloc, NumGC float64 }

func memstats() (goMem, error) {
	var v struct{ Memstats goMem }
	b, err := fetch("http://" + debugAddr + "/debug/vars")
	if err != nil {
		return v.Memstats, err
	}
	return v.Memstats, json.Unmarshal(b, &v)
}

// --- on the host ---

func (c *compare) profileRun(ctx context.Context, d *benchData, phases []phaseSpec) error {
	if _, err := c.docker(ctx, "exec", "-d", c.id, "/bench/hsload", "relay"); err != nil {
		return err
	}
	c.res.Env["HINDSIGHT_API_DATABASE_URL"] = strings.Replace(c.res.Env["HINDSIGHT_API_DATABASE_URL"], "pg:5432", relayPg, 1)
	for _, k := range []string{"HINDSIGHT_API_LLM_BASE_URL", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL"} {
		c.res.Env[k] = strings.Replace(c.res.Env[k], "stub:"+stubPort, relayStub, 1)
	}
	load := map[string][]request{"recall": d.plain, "recall_dated": d.dated, "reflect": d.reflect, "retain": d.retainLoad}
	p := &plan{Settle: 3, First: &d.plain[len(d.plain)-1], Load: load}
	for _, ph := range phases {
		if ph.Conc == 1 {
			p.Phases = append(p.Phases, ph)
		}
	}
	all := map[string][]*kindProfile{}
	for _, s := range c.specs(false) {
		q := *p
		q.Profile = s.Name
		if s.Name == "go" {
			s.Extra = map[string]string{"HINDSIGHT_GO_DEBUG_ADDR": debugAddr}
		}
		c.logf("profiling %s", s.Name)
		r, err := c.session(ctx, s, templateDB, &q)
		if err != nil {
			return err
		}
		all[s.Name] = r.Profiles
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Indicative only: requests one at a time through a relay. The profiled server gets %v CPUs.\n", c.res.Settings["server_cpus"])
	for i := range p.Phases {
		names := slices.Sorted(maps.Keys(all))
		fmt.Fprintf(&b, "\n## %s\n\n| per request, mean of %d | %s |\n|---|%s\n", kindNames[p.Phases[i].Kind], all[names[0]][i].N,
			strings.Join(names, " | "), strings.Repeat("---|", len(names)))
		for _, row := range []struct {
			name string
			f    func(*kindProfile) float64
		}{
			{"p50, ms", func(k *kindProfile) float64 { return k.P50 }},
			{"wall time, ms", func(k *kindProfile) float64 { return k.Wall }},
			{"waiting for Postgres, ms", func(k *kindProfile) float64 { return k.Pg }},
			{"waiting for the stub, ms", func(k *kindProfile) float64 { return k.Stub }},
			{"waiting for neither, ms", func(k *kindProfile) float64 { return k.Neither }},
			{"CPU of the server, ms", func(k *kindProfile) float64 { return k.CPU }},
			{"CPU of Postgres, ms", func(k *kindProfile) float64 { return k.PgCPU }},
			{"round trips to Postgres", func(k *kindProfile) float64 { return k.PgTrips }},
			{"statements run", func(k *kindProfile) float64 { return k.Runs }},
			{"statements run after the answer (background work)", func(k *kindProfile) float64 { return k.After }},
			{"statements parsed", func(k *kindProfile) float64 { return k.Parses }},
			{"calls to the stub", func(k *kindProfile) float64 { return k.StubTrips }},
		} {
			fmt.Fprintf(&b, "| %s |", row.name)
			for _, n := range names {
				fmt.Fprintf(&b, " %.1f |", row.f(all[n][i]))
			}
			b.WriteString("\n")
		}
		sql := map[string][]sqlUse{}
		most := map[string]float64{}
		for j, n := range names {
			for text, v := range all[n][i].SQL {
				if sql[text] == nil {
					sql[text] = make([]sqlUse, len(names))
				}
				sql[text][j] = v
				most[text] = max(most[text], v.MS)
			}
		}
		fmt.Fprintf(&b, "\nStatements per request, times run, round trips and ms in them (%s):\n\n```\n", strings.Join(names, ", "))
		for _, text := range slices.SortedFunc(maps.Keys(sql), func(x, y string) int {
			return cmp.Or(cmp.Compare(most[y], most[x]), strings.Compare(x, y))
		}) {
			for _, v := range sql[text] {
				fmt.Fprintf(&b, "%5.2f %5.2f %6.2f ms | ", v.Runs, v.Trips, v.MS)
			}
			b.WriteString(text + "\n")
		}
		b.WriteString("```\n")
		if ks := all["go"]; ks != nil {
			if err := c.goProfile(ctx, &b, ks[i]); err != nil {
				return err
			}
		}
	}
	for _, ks := range all {
		for _, k := range ks {
			k.CPUProf, k.HeapBase, k.HeapEnd = nil, nil, nil
		}
	}
	if err := writeJSON(filepath.Join(c.out, "profile.json"), all); err != nil {
		return err
	}
	c.logf("wrote %s", c.out)
	return os.WriteFile(filepath.Join(c.out, "profile.md"), []byte(b.String()), 0o644)
}

var gcFuncs = []string{"runtime.gcBgMarkWorker", "runtime.gcAssistAlloc", "runtime.bgsweep", "runtime.bgscavenge", "runtime.gcStart", "runtime.gcMarkTermination"}

// wrappers carry the cost of the whole request and say nothing about it.
var wrappers = []string{"internal/httpapi/middleware.", "internal/httpapi/router.", "internal/httpapi/binding.", "internal/mcp/server.", ".withRequestContext.", ".withAudit."}

// goProfile saves one kind's profiles and lists the functions with the largest cumulative share.
func (c *compare) goProfile(ctx context.Context, b *strings.Builder, k *kindProfile) error {
	path := func(kind string) string { return filepath.Join(c.out, k.Kind+"."+kind+".pb.gz") }
	for name, data := range map[string][]byte{"cpu": k.CPUProf, "heap-before": k.HeapBase, "heap-after": k.HeapEnd} {
		if err := os.WriteFile(path(name), data, 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(b, "\nGo profile: %d requests in %.0f s, %.0f KB allocated and %.2f garbage collections per request.\n", k.Loop, k.LoopS, k.AllocKB, k.GCs)
	for _, v := range []struct {
		title string
		args  []string
	}{{"CPU", []string{path("cpu")}}, {"allocated bytes", []string{"-sample_index=alloc_space", "-base", path("heap-before"), path("heap-after")}}} {
		top, err := run(ctx, c.root, "go", append([]string{"tool", "pprof", "-top", "-cum", "-nodecount=100000", "-nodefraction=0", "-edgefraction=0"}, v.args...)...)
		if err != nil {
			return err
		}
		var own, other []string
		gc, total := 0.0, ""
		for _, l := range strings.Split(string(top), "\n") {
			if strings.Contains(l, "otal samples") || strings.Contains(l, "Showing nodes") {
				total += strings.TrimSpace(l) + "\n"
				continue
			}
			f := strings.Fields(l)
			if len(f) < 6 {
				continue
			}
			share, _ := strconv.ParseFloat(strings.TrimSuffix(f[4], "%"), 64)
			name := strings.Join(f[5:], " ")
			if slices.Contains(gcFuncs, strings.TrimSuffix(name, " (inline)")) {
				gc += share
			}
			short, isOwn := strings.CutPrefix(name, "github.com/nkopylov/hindsight-go-port/")
			row := fmt.Sprintf("%7s %7s  %s\n", f[1], f[4], short)
			switch {
			case strings.HasPrefix(name, "net/http.") || slices.ContainsFunc(wrappers, func(w string) bool { return strings.Contains(short, w) }):
			case isOwn:
				own = append(own, row)
			default:
				other = append(other, row)
			}
		}
		fmt.Fprintf(b, "\nBy %s (flat%%, cumulative%%), without the HTTP wrappers around every request. Top 25 of the port:\n\n```\n%s```\n\nTop 25 of the libraries and the runtime:\n\n```\n%s```\n%s",
			v.title, strings.Join(own[:min(25, len(own))], ""), strings.Join(other[:min(25, len(other))], ""), total)
		if v.title == "CPU" {
			fmt.Fprintf(b, "Garbage collection (%s): %.1f%% of the CPU samples.\n", strings.Join(gcFuncs, ", "), gc)
		}
	}
	return nil
}

func (s *serverProc) profileAll(p *plan, out *serverRun) error {
	time.Sleep(time.Duration(p.Settle * float64(time.Second)))
	if r := s.send("recall", *p.First); r.err != "" {
		return errors.New("first recall: " + r.err)
	}
	for _, ph := range p.Phases {
		k, err := s.profile(p, ph, p.Load[ph.Kind], p.Profile == "go")
		if err != nil {
			return err
		}
		out.Profiles = append(out.Profiles, k)
	}
	return nil
}
