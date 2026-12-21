package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
)

// The parts of `hsload compare` that run inside its containers.

const (
	execStamp  = "HSLOAD_EXEC_NS"
	cgroupRoot = "/sys/fs/cgroup"
	stubPort   = "18080"
	serverURL  = "http://127.0.0.1:8888"
)

type request struct {
	Path string          `json:"path"`
	Body json.RawMessage `json:"body"`
}

type phaseSpec struct {
	Kind   string    `json:"kind"`
	Conc   int       `json:"conc"`
	Warmup int       `json:"warmup"` // the first Warmup requests are sent one by one and not counted
	Reqs   []request `json:"reqs"`
}

type plan struct {
	Settle     float64              `json:"settle_s"`
	PgCgroup   string               `json:"pg_cgroup"`
	ServerSet  string               `json:"server_set"`
	OtherSet   string               `json:"other_set"`
	StubCgroup string               `json:"stub_cgroup"`
	First      *request             `json:"first"`
	Phases     []phaseSpec          `json:"phases"`
	Profile    string               `json:"profile,omitempty"` // the server's name: profile it instead
	Load       map[string][]request `json:"load,omitempty"`
}

type procMem struct {
	Cmd  string `json:"cmd"`
	Main bool   `json:"main"`
	RSS  int64  `json:"rss"`
	PSS  int64  `json:"pss"`
	HWM  int64  `json:"rss_peak"`
}

type memSample struct {
	At     string    `json:"at"`
	Cgroup int64     `json:"cgroup_bytes"`
	Procs  []procMem `json:"procs"`
}

type result struct {
	ID     string `json:"id"`
	Scores string `json:"scores"` // semantic and keyword score, as the server wrote them
}

type phaseResult struct {
	Kind      string             `json:"kind"`
	Conc      int                `json:"conc"`
	WarmupMS  []float64          `json:"warmup_ms"`
	MS        []float64          `json:"ms"`
	Failed    int                `json:"failed"`
	Errors    []string           `json:"errors,omitempty"`
	WallS     float64            `json:"wall_s"`
	UserMS    float64            `json:"cpu_user_ms"`
	SysMS     float64            `json:"cpu_sys_ms"`
	PgCPUMS   float64            `json:"postgres_cpu_ms"`
	StubCPUMS float64            `json:"stub_cpu_ms"`
	Busy      map[string]float64 `json:"cpu_sets,omitempty"` // share of the time, by CPU set
	StubCalls map[string]int     `json:"stub_calls"`
	Answers   []string           `json:"answers,omitempty"` // digest of each answer, in request order
	Results   [][]result         `json:"results,omitempty"` // recall: dropped from raw.json after the comparison
}

type serverRun struct {
	Server        string         `json:"server"`
	Round         int            `json:"round"`
	DB            string         `json:"db"`
	Discarded     bool           `json:"discarded,omitempty"`
	StartMS       float64        `json:"start_ms"`
	LoadStart     string         `json:"loadavg_start"`
	LoadEnd       string         `json:"loadavg_end"`
	Mem           []memSample    `json:"mem,omitempty"`
	IdleCPUms     float64        `json:"idle_cpu_ms_per_s"`
	FirstRecallMS float64        `json:"first_recall_ms,omitempty"`
	Phases        []*phaseResult `json:"phases,omitempty"`
	DBAfter       map[string]int `json:"db_after,omitempty"`
	Profiles      []*kindProfile `json:"profiles,omitempty"`
}

// launchCmd stamps the time and becomes the server, so the stamp is the server's exec.
func launchCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: hsload launch PROGRAM [ARG...]")
	}
	path, err := exec.LookPath(args[0])
	if err != nil {
		return err
	}
	return syscall.Exec(path, args, append(os.Environ(), fmt.Sprintf("%s=%d", execStamp, clock.MonoNow().UnixNano())))
}

// stubCmd is hsfakellm -reflect that also counts its requests by path (GET /counts).
func stubCmd() error {
	s, err := fakellm.New(fakellm.Options{RoughUsage: true})
	if err != nil {
		return err
	}
	h := s.WithReflect()
	var mu sync.Mutex
	counts := map[string]int{}
	return http.ListenAndServe(":"+stubPort, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/counts" {
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(counts)
			return
		}
		mu.Lock()
		counts[strings.TrimPrefix(r.URL.Path, "/v1/")]++
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
}

func stubCounts() (map[string]int, error) {
	resp, err := http.Get("http://stub:" + stubPort + "/counts")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out := map[string]int{}
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// agentCmd reads a plan from stdin, prints "ready", waits for the server to answer, runs the plan
// and prints the session as one JSON line.
func agentCmd() error {
	var p plan
	if err := json.NewDecoder(os.Stdin).Decode(&p); err != nil {
		return err
	}
	fmt.Println("ready")
	up, err := waitHealthy(3 * time.Minute)
	if err != nil {
		return err
	}
	srv, err := findServer()
	if err != nil {
		return err
	}
	out := &serverRun{StartMS: round3(float64(up.UnixNano()-srv.execNS) / 1e6), LoadStart: loadavg()}
	switch {
	case p.Profile != "":
		err = srv.profileAll(&p, out)
	case p.First != nil:
		err = srv.run(&p, out)
	}
	if err != nil {
		return err
	}
	out.LoadEnd = loadavg()
	return json.NewEncoder(os.Stdout).Encode(out)
}

func waitHealthy(limit time.Duration) (time.Time, error) {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	start := clock.MonoNow()
	for clock.Since(start) < limit {
		if resp, err := c.Get(serverURL + "/health"); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return clock.MonoNow(), nil
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Time{}, fmt.Errorf("/health not 200 after %s", limit)
}

type serverProc struct {
	execNS int64
	pid    int
	cgroup string
	http   *http.Client
}

func procField(pid int, file, key string) string {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/%s", pid, file))
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// findServer is the process launchCmd became: the one with the stamp whose parent has none.
func findServer() (*serverProc, error) {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	stamp := map[int]int64{}
	for _, d := range dirs {
		pid, _ := strconv.Atoi(filepath.Base(d))
		env, _ := os.ReadFile(d + "/environ")
		for _, kv := range bytes.Split(env, []byte{0}) {
			if v, ok := bytes.CutPrefix(kv, []byte(execStamp+"=")); ok {
				stamp[pid], _ = strconv.ParseInt(string(v), 10, 64)
			}
		}
	}
	for pid, ns := range stamp {
		ppid, _ := strconv.Atoi(procField(pid, "status", "PPid:"))
		if _, child := stamp[ppid]; !child {
			return &serverProc{execNS: ns, pid: pid, cgroup: cgroupRoot + procField(pid, "cgroup", "0::"),
				http: &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{
					DialContext: (&net.Dialer{}).DialContext, MaxIdleConnsPerHost: 64}}}, nil
		}
	}
	return nil, errors.New("no server process found")
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

func loadavg() string {
	b, _ := os.ReadFile("/proc/loadavg")
	return strings.TrimSpace(string(b))
}

// cpu is the CPU time a container has used so far, in ms.
func cpu(cgroup string) (user, sys float64, err error) {
	b, err := os.ReadFile(cgroup + "/cpu.stat")
	if err != nil {
		return 0, 0, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		k, v, _ := strings.Cut(l, " ")
		n, _ := strconv.ParseFloat(v, 64)
		switch k {
		case "user_usec":
			user = n / 1000
		case "system_usec":
			sys = n / 1000
		}
	}
	return user, sys, nil
}

type cpuTime struct{ busy, steal, total float64 }

// cpuTimes reads the machine's CPUs from /proc/stat, which is not namespaced.
func cpuTimes() map[string]cpuTime {
	b, _ := os.ReadFile("/proc/stat")
	m := map[string]cpuTime{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 9 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		var t cpuTime
		for i, s := range f[1:9] { // user nice system idle iowait irq softirq steal
			n, _ := strconv.ParseFloat(s, 64)
			t.total += n
			switch i {
			case 3, 4:
			case 7:
				t.steal += n
			default:
				t.busy += n
			}
		}
		m[strings.TrimPrefix(f[0], "cpu")] = t
	}
	return m
}

func busy(p *plan, t0, t1 map[string]cpuTime) map[string]float64 {
	if p.ServerSet == "" {
		return nil
	}
	share := func(set string, f func(cpuTime) float64) float64 {
		var part, total float64
		for _, c := range strings.Split(set, ",") {
			part += f(t1[c]) - f(t0[c])
			total += t1[c].total - t0[c].total
		}
		return round3(part / max(1, total))
	}
	used := func(t cpuTime) float64 { return t.busy }
	return map[string]float64{"server": share(p.ServerSet, used), "others": share(p.OtherSet, used),
		"steal": share("", func(t cpuTime) float64 { return t.steal })}
}

// memory reads every process of the server's container; cgroup.procs lists them all.
func (s *serverProc) memory(at string) (memSample, error) {
	m := memSample{At: at}
	b, err := os.ReadFile(s.cgroup + "/memory.current")
	if err != nil {
		return m, err
	}
	m.Cgroup, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if b, err = os.ReadFile(s.cgroup + "/cgroup.procs"); err != nil {
		return m, err
	}
	kb := func(pid int, file, key string) int64 {
		n, _ := strconv.ParseInt(strings.TrimSuffix(procField(pid, file, key), " kB"), 10, 64)
		return n << 10
	}
	for _, f := range strings.Fields(string(b)) {
		pid, _ := strconv.Atoi(f)
		p := procMem{Cmd: procField(pid, "status", "Name:"), Main: pid == s.pid, RSS: kb(pid, "smaps_rollup", "Rss:"),
			PSS: kb(pid, "smaps_rollup", "Pss:"), HWM: kb(pid, "status", "VmHWM:")}
		if p.RSS == 0 {
			return m, fmt.Errorf("cannot read the memory of process %d (%s)", pid, p.Cmd)
		}
		m.Procs = append(m.Procs, p)
	}
	return m, nil
}

func (s *serverProc) run(p *plan, out *serverRun) error {
	const quiet = 2 * time.Second
	time.Sleep(quiet)
	u0, s0, err := cpu(s.cgroup)
	if err != nil {
		return err
	}
	t0 := clock.MonoNow()
	time.Sleep(time.Duration(p.Settle*float64(time.Second)) - quiet)
	u1, s1, _ := cpu(s.cgroup)
	out.IdleCPUms = round3((u1 + s1 - u0 - s0) / clock.Since(t0).Seconds())
	sample := func(at string) error {
		m, err := s.memory(at)
		out.Mem = append(out.Mem, m)
		return err
	}
	if err := sample("idle"); err != nil {
		return err
	}
	first := s.send("recall", *p.First)
	if first.err != "" {
		return fmt.Errorf("first recall: %s", first.err)
	}
	out.FirstRecallMS = first.ms
	if err := sample("after_first_recall"); err != nil {
		return err
	}
	for _, ph := range p.Phases {
		r, err := s.phase(p, ph)
		if err != nil {
			return err
		}
		out.Phases = append(out.Phases, r)
	}
	if err := sample("load_end"); err != nil {
		return err
	}
	time.Sleep(time.Duration(p.Settle * float64(time.Second)))
	return sample("after_load")
}

type reply struct {
	ms     float64
	err    string
	answer string
	res    []result
}

func (s *serverProc) phase(p *plan, ph phaseSpec) (*phaseResult, error) {
	r := &phaseResult{Kind: ph.Kind, Conc: ph.Conc, StubCalls: map[string]int{}, MS: []float64{}}
	fail := func(e string) {
		r.Failed++
		if len(r.Errors) < 3 {
			r.Errors = append(r.Errors, e)
		}
	}
	for _, q := range ph.Reqs[:ph.Warmup] {
		w := s.send(ph.Kind, q)
		if w.err != "" {
			fail("warm-up: " + w.err)
		}
		r.WarmupMS = append(r.WarmupMS, w.ms)
	}
	reqs := ph.Reqs[ph.Warmup:]
	replies := make([]reply, len(reqs))
	calls0, err := stubCounts()
	if err != nil {
		return nil, err
	}
	u0, s0, err := cpu(s.cgroup)
	if err != nil {
		return nil, err
	}
	pu0, ps0, _ := cpu(p.PgCgroup)
	su0, ss0, _ := cpu(p.StubCgroup)
	t0 := cpuTimes()
	start := clock.MonoNow()
	var next atomic.Int64
	var wg sync.WaitGroup
	for range ph.Conc {
		wg.Go(func() {
			for i := next.Add(1) - 1; int(i) < len(reqs); i = next.Add(1) - 1 {
				replies[i] = s.send(ph.Kind, reqs[i])
			}
		})
	}
	wg.Wait()
	r.WallS = round3(clock.Since(start).Seconds())
	r.Busy = busy(p, t0, cpuTimes())
	u1, s1, _ := cpu(s.cgroup)
	pu1, ps1, _ := cpu(p.PgCgroup)
	su1, ss1, _ := cpu(p.StubCgroup)
	r.UserMS, r.SysMS = round3(u1-u0), round3(s1-s0)
	r.PgCPUMS, r.StubCPUMS = round3(pu1+ps1-pu0-ps0), round3(su1+ss1-su0-ss0)
	calls1, err := stubCounts()
	if err != nil {
		return nil, err
	}
	for k, n := range calls1 {
		if n -= calls0[k]; n > 0 {
			r.StubCalls[k] = n
		}
	}
	for _, rp := range replies {
		if rp.err != "" {
			fail(rp.err)
		} else {
			r.MS = append(r.MS, rp.ms)
		}
		if ph.Kind != "retain" {
			r.Answers = append(r.Answers, rp.answer)
		}
		if strings.HasPrefix(ph.Kind, "recall") {
			r.Results = append(r.Results, rp.res)
		}
	}
	return r, nil
}

// send times one request from its start to the last byte of the answer.
func (s *serverProc) send(kind string, q request) reply {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, serverURL+q.Path, bytes.NewReader(q.Body))
	if err != nil {
		return reply{err: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	start := clock.MonoNow()
	resp, err := s.http.Do(req)
	if err != nil {
		return reply{err: err.Error()}
	}
	b, err := io.ReadAll(resp.Body)
	out := reply{ms: round3(float64(clock.Since(start).Nanoseconds()) / 1e6)}
	_ = resp.Body.Close()
	if err != nil {
		out.err = err.Error()
		return out
	}
	if resp.StatusCode != http.StatusOK {
		out.err = fmt.Sprintf("%d %.300s", resp.StatusCode, b)
		return out
	}
	var a struct {
		Text    string
		Results []struct {
			ID     string
			Scores struct{ Semantic, Keyword json.Number }
		}
	}
	if err := json.Unmarshal(b, &a); err != nil {
		out.err = err.Error()
		return out
	}
	text := a.Text
	if strings.HasPrefix(kind, "recall") {
		out.res = make([]result, len(a.Results))
		text = ""
		for i, r := range a.Results {
			out.res[i] = result{r.ID, r.Scores.Semantic.String() + "/" + r.Scores.Keyword.String()}
			text += r.ID + "\n"
		}
	}
	sum := sha256.Sum256([]byte(text))
	out.answer = hex.EncodeToString(sum[:4])
	return out
}
