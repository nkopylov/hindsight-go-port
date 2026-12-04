package replay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Mode selects what happens when the store has no answer (14 §7.5).
type Mode string

const (
	ModeRecord         Mode = "record"           // fresh recording: the scenario's fixtures are wiped at session start
	ModeReplay         Mode = "replay"           // a missing answer is a miss (HTTP 403)
	ModeReplayOrRecord Mode = "replay-or-record" // a missing answer is recorded and the scenario marked re-recorded
)

// ParseMode validates a mode name.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case ModeRecord, ModeReplay, ModeReplayOrRecord:
		return m, nil
	}
	return "", fmt.Errorf("unknown mode %q (record, replay, replay-or-record)", s)
}

// Miss types.
const (
	MissReplay    = "replay_miss" // key never recorded
	MissExtraCall = "extra_call"  // key recorded fewer times than requested in this session
)

// StepStartup is the pseudo-step of requests served from the _startup fixture.
const StepStartup = "startup"

// Clock is satisfied by internal/clock clocks.
type Clock interface{ Now() time.Time }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Options configure a Proxy.
type Options struct {
	Store    Store
	Mode     Mode     // default for sessions; the _startup fixture is replayed in ModeReplay and filled on demand otherwise
	Upstream Upstream // required unless every session replays
	RunDir   string   // if set, session.jsonl of this proxy run is appended there
	Clock    Clock    // log timestamps; real time if nil
}

// LogEntry is one line of session.jsonl.
type LogEntry struct {
	Seq             int       `json:"seq"`
	Session         string    `json:"session"`
	Step            string    `json:"step"`
	Endpoint        string    `json:"endpoint"`
	Key             string    `json:"key"`
	Occurrence      int       `json:"occurrence"`
	TStart          time.Time `json:"t_start"`
	TEnd            time.Time `json:"t_end"`
	Status          int       `json:"status"`
	Source          string    `json:"source"` // replay | upstream | miss | error
	Miss            string    `json:"miss,omitempty"`
	HallucinatedIDs int       `json:"hallucinated_ids,omitempty"`
	Error           string    `json:"error,omitempty"`
}

// Miss describes a request the store could not answer in replay.
type Miss struct {
	Seq        int    `json:"seq"`
	Session    string `json:"session"`
	Step       string `json:"step"`
	Endpoint   string `json:"endpoint"`
	Key        string `json:"key"`
	Occurrence int    `json:"occurrence"`
	Type       string `json:"type"`
	Recorded   int    `json:"recorded"` // responses stored for the key
}

type scope struct {
	name       string
	dir        string
	mode       Mode
	records    map[string]*ChatRecord // nil value: known to be absent on disk
	occ        map[string]int
	rerecorded bool
}

func newScope(name, dir string, mode Mode) *scope {
	return &scope{name: name, dir: dir, mode: mode, records: map[string]*ChatRecord{}, occ: map[string]int{}}
}

func (s *scope) load(key string) (*ChatRecord, error) {
	if rec, ok := s.records[key]; ok {
		return rec, nil
	}
	rec, err := LoadChat(s.dir, key)
	if err != nil {
		return nil, err
	}
	s.records[key] = rec
	return rec, nil
}

// Proxy is the hsreplay HTTP server state.
type Proxy struct {
	opts Options

	mu           sync.Mutex
	startup      *scope
	session      *scope // nil before the first /_ctl/session
	inStartup    bool   // between /_ctl/server-start and the next /_ctl/step or /_ctl/session
	step         string
	seq          int
	log          []LogEntry
	misses       []Miss
	hallucinated int
	runLog       *os.File
	fixtureLog   *os.File
	logErr       error // first session-log write failure, returned by Close
}

// New creates a proxy; Close releases its log files.
func New(opts Options) (*Proxy, error) {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.Mode == "" {
		opts.Mode = ModeReplay
	}
	if _, err := ParseMode(string(opts.Mode)); err != nil {
		return nil, err
	}
	if opts.Mode != ModeReplay && opts.Upstream == nil {
		return nil, fmt.Errorf("mode %s needs an upstream", opts.Mode)
	}
	dir, err := opts.Store.ScenarioDir(StartupScenario)
	if err != nil {
		return nil, err
	}
	startupMode := ModeReplayOrRecord
	if opts.Mode == ModeReplay {
		startupMode = ModeReplay
	}
	p := &Proxy{opts: opts, startup: newScope(StartupScenario, dir, startupMode), inStartup: true}
	if opts.RunDir != "" {
		if err := os.MkdirAll(opts.RunDir, 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(filepath.Join(opts.RunDir, "session.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		p.runLog = f
	}
	return p, nil
}

// Close closes the session logs and reports any failed log write.
func (p *Proxy) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	errs := []error{p.logErr}
	for _, f := range []*os.File{p.runLog, p.fixtureLog} {
		if f != nil {
			errs = append(errs, f.Close())
		}
	}
	p.runLog, p.fixtureLog = nil, nil
	return errors.Join(errs...)
}

// StartSession switches to scenario; an empty mode uses the proxy default.
func (p *Proxy) StartSession(scenario string, mode Mode) error {
	if mode == "" {
		mode = p.opts.Mode
	}
	if _, err := ParseMode(string(mode)); err != nil {
		return err
	}
	if scenario == StartupScenario || strings.HasPrefix(scenario, "_") {
		return fmt.Errorf("scenario name %q is reserved", scenario)
	}
	dir, err := p.opts.Store.ScenarioDir(scenario)
	if err != nil {
		return err
	}
	if mode != ModeReplay && p.opts.Upstream == nil {
		return fmt.Errorf("mode %s needs an upstream", mode)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fixtureLog != nil {
		if err := p.fixtureLog.Close(); err != nil && p.logErr == nil {
			p.logErr = err
		}
		p.fixtureLog = nil
	}
	if mode == ModeRecord {
		if err := os.RemoveAll(filepath.Join(dir, "chat")); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		f, err := os.Create(filepath.Join(dir, "session.jsonl"))
		if err != nil {
			return err
		}
		p.fixtureLog = f
	}
	p.session = newScope(scenario, dir, mode)
	p.inStartup = false
	p.step = ""
	p.seq = 0
	return nil
}

// SetStep names the scenario step of the following requests and ends a startup window.
func (p *Proxy) SetStep(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.step = name
	p.inStartup = false
}

// ServerStart routes requests to the _startup fixture and restarts its occurrence count.
func (p *Proxy) ServerStart() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inStartup = true
	p.startup.occ = map[string]int{}
}

// Log returns a copy of the session log of this proxy run.
func (p *Proxy) Log() []LogEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]LogEntry(nil), p.log...)
}

// Misses returns a copy of the replay misses of this proxy run.
func (p *Proxy) Misses() []Miss {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Miss(nil), p.misses...)
}

// HallucinatedIDs is the number of response ids recorded that the request did not contain.
func (p *Proxy) HallucinatedIDs() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hallucinated
}

// Rerecorded reports whether the current session recorded anything in replay-or-record.
func (p *Proxy) Rerecorded() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.session != nil && p.session.rerecorded
}

// Handler serves /v1/chat/completions and the /_ctl endpoints of this part.
func (p *Proxy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", p.handleChat)
	mux.HandleFunc("POST /_ctl/session", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Scenario string `json:"scenario"`
			Mode     Mode   `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			ctlReply(w, err)
			return
		}
		ctlReply(w, p.StartSession(req.Scenario, req.Mode))
	})
	mux.HandleFunc("POST /_ctl/step", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			ctlReply(w, err)
			return
		}
		p.SetStep(req.Name)
		ctlReply(w, nil)
	})
	mux.HandleFunc("POST /_ctl/server-start", func(w http.ResponseWriter, r *http.Request) {
		p.ServerStart()
		ctlReply(w, nil)
	})
	return mux
}

func ctlReply(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_, _ = io.WriteString(w, `{"ok":true}`+"\n")
}

func (p *Proxy) handleChat(w http.ResponseWriter, r *http.Request) {
	tStart := p.opts.Clock.Now().UTC()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ck, err := CanonicalChat(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	p.mu.Lock()
	sc := p.startup
	step := StepStartup
	if !p.inStartup && p.session != nil {
		sc, step = p.session, p.step
	}
	session := ""
	if p.session != nil {
		session = p.session.name
	}
	p.seq++
	sc.occ[ck.Key]++
	entry := LogEntry{Seq: p.seq, Session: session, Step: step, Endpoint: "chat", Key: ck.Key, Occurrence: sc.occ[ck.Key], TStart: tStart}
	rec, loadErr := sc.load(ck.Key)
	var stored *Response
	if rec != nil && entry.Occurrence <= len(rec.Responses) {
		stored = rec.Responses[entry.Occurrence-1]
	}
	if loadErr == nil && stored == nil && sc.mode == ModeReplay {
		entry.Source, entry.Miss = "miss", MissExtraCall
		recorded := 0
		if rec != nil {
			recorded = len(rec.Responses)
		}
		if recorded == 0 {
			entry.Miss = MissReplay
		}
		p.misses = append(p.misses, Miss{Seq: entry.Seq, Session: session, Step: step, Endpoint: "chat",
			Key: ck.Key, Occurrence: entry.Occurrence, Type: entry.Miss, Recorded: recorded})
	}
	p.mu.Unlock()

	switch {
	case loadErr != nil:
		p.fail(w, &entry, http.StatusInternalServerError, loadErr)
	case entry.Source == "miss":
		p.serveMiss(w, &entry)
	case stored != nil:
		entry.Source = "replay"
		p.serve(w, &entry, stored, ck.Labels)
	default:
		p.recordAndServe(w, r, &entry, sc, ck, body)
	}
}

func (p *Proxy) recordAndServe(w http.ResponseWriter, r *http.Request, entry *LogEntry, sc *scope, ck *ChatKey, body []byte) {
	up, err := p.opts.Upstream.Do(r.Context(), "/chat/completions", body)
	if err != nil {
		p.fail(w, entry, http.StatusBadGateway, err)
		return
	}
	labelled, hallucinated := LabelResponse(up.Body, ck.Labels)
	resp := &Response{Status: up.Status, Headers: up.Headers, HallucinatedIDs: hallucinated}
	setBody(resp, labelled)

	p.mu.Lock()
	rec := sc.records[ck.Key]
	if rec == nil {
		rec = &ChatRecord{Key: ck.Key, KeyObj: ck.KeyObj}
		sc.records[ck.Key] = rec
	}
	for len(rec.Responses) < entry.Occurrence {
		rec.Responses = append(rec.Responses, nil)
	}
	rec.Responses[entry.Occurrence-1] = resp
	err = SaveChat(sc.dir, rec)
	if sc.mode == ModeReplayOrRecord {
		sc.rerecorded = true
	}
	p.hallucinated += len(hallucinated)
	p.mu.Unlock()
	if err != nil {
		p.fail(w, entry, http.StatusInternalServerError, err)
		return
	}
	entry.Source = "upstream"
	entry.HallucinatedIDs = len(hallucinated)
	p.serve(w, entry, resp, ck.Labels)
}

// serve answers from a stored response; record and replay serve the same bytes.
func (p *Proxy) serve(w http.ResponseWriter, entry *LogEntry, resp *Response, labels *Labels) {
	out, unknown := UnlabelResponse(resp.bodyBytes(), labels)
	if len(unknown) > 0 {
		entry.Error = "labels not defined by the request: " + strings.Join(unknown, " ")
	}
	for k, v := range resp.Headers {
		w.Header().Set(k, v)
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.Status)
	_, _ = w.Write(out)
	entry.Status = resp.Status
	p.finish(entry)
}

func (p *Proxy) serveMiss(w http.ResponseWriter, entry *LogEntry) {
	entry.Status = http.StatusForbidden
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"type":       entry.Miss,
		"message":    fmt.Sprintf("hsreplay: no recorded response for occurrence %d of key %s", entry.Occurrence, entry.Key),
		"key":        entry.Key,
		"step":       entry.Step,
		"occurrence": entry.Occurrence,
	}})
	p.finish(entry)
}

func (p *Proxy) fail(w http.ResponseWriter, entry *LogEntry, status int, err error) {
	entry.Source, entry.Status, entry.Error = "error", status, err.Error()
	http.Error(w, "hsreplay: "+err.Error(), status)
	p.finish(entry)
}

func (p *Proxy) finish(entry *LogEntry) {
	entry.TEnd = p.opts.Clock.Now().UTC()
	line, _ := json.Marshal(entry)
	line = append(line, '\n')
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, *entry)
	for _, f := range []*os.File{p.runLog, p.fixtureLog} {
		if f != nil {
			if _, err := f.Write(line); err != nil && p.logErr == nil {
				p.logErr = err
			}
		}
	}
}
