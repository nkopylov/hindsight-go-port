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

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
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

// Miss types. Any miss fails the run.
const (
	MissReplay      = "replay_miss"  // key never recorded
	MissExtraCall   = "extra_call"   // key recorded fewer times than requested in this session
	MissChatDenied  = "chat_denied"  // a chat request under --chat=deny
	MissClientAbort = "client_abort" // recording: the client gave up before the answer, nothing stored
)

// StepStartup is the pseudo-step of requests served from the _startup fixture.
const StepStartup = "startup"

// brokenFile marks a scenario recording that lost an answer to a client abort.
const brokenFile = "broken.jsonl"

// Clock is satisfied by internal/clock clocks.
type Clock interface{ Now() time.Time }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Options configure a Proxy.
type Options struct {
	Store      Store
	Mode       Mode          // default for sessions; the _startup fixture is replayed in ModeReplay and filled on demand otherwise
	Upstream   Upstream      // required unless every session replays
	RunDir     string        // if set, session.jsonl and misses.jsonl of this proxy run are appended there
	Clock      Clock         // log timestamps; real time if nil
	ReplyDelay time.Duration // a chat answer leaves no earlier than arrival + ReplyDelay (14 §7.7)
	ReplyOrder ReplyOrder    // perturbs the order of concurrent chat answers
	DenyChat   bool          // every chat request is a chat_denied miss
	// NormalizeTimes: production mode only. A replayed chat request with no recording of its own is answered
	// by the one it equals up to instants of the running clock (14 §7.3).
	NormalizeTimes bool
	// ObservationOrder: a recording replayed on another platform (H-70). A replayed consolidation request with
	// no recording of its own is answered by the one it equals up to the numbering and order of the observations,
	// with the answer's observation ids renumbered.
	ObservationOrder bool
	Faults           []FaultRule // rules every session starts with (SetFaults replaces them)
}

// LogEntry is one line of session.jsonl; an embeddings request logs one entry per text.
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
	Usage           *Usage    `json:"usage,omitempty"`
	Decimal         bool      `json:"decimal,omitempty"` // upstream sent a decimal embedding instead of base64
	HallucinatedIDs int       `json:"hallucinated_ids,omitempty"`
	Error           string    `json:"error,omitempty"`
	Fault           string    `json:"fault,omitempty"`     // rule that answered the request
	Held            string    `json:"held,omitempty"`      // barrier the request passed
	TimeTwin        bool      `json:"time_twin,omitempty"` // Key is the recording matched by NormalizeTimes
	ObsTwin         bool      `json:"obs_twin,omitempty"`  // Key is the recording matched by ObservationOrder
}

// Miss describes a request the proxy could not answer from the store; one line of misses.jsonl.
type Miss struct {
	Seq           int    `json:"seq"`
	Session       string `json:"session"`
	Step          string `json:"step"`
	Endpoint      string `json:"endpoint"`
	Key           string `json:"key"`
	Occurrence    int    `json:"occurrence"`
	Type          string `json:"type"`
	Recorded      int    `json:"recorded"`                 // responses stored for the key
	Nearest       string `json:"nearest,omitempty"`        // closest recorded key (14 §7.6)
	Distance      int    `json:"distance,omitempty"`       // line edit distance to Nearest
	LabelMismatch bool   `json:"label_mismatch,omitempty"` // equal to Nearest up to label numbers: UUID equality pattern differs
	Diff          string `json:"diff,omitempty"`           // unified diff Nearest -> request
}

type scope struct {
	name        string
	dir         string
	mode        Mode
	records     map[string]*ChatRecord // nil value: known to be absent on disk
	emb         map[string]*EmbRecord  // nil value: known to be absent on disk
	embPending  map[string]*embCall
	occ         map[string]int
	rerecorded  bool
	chatScanned bool
	embScanned  bool
	docs        map[string]*chatDoc // nearest-search view of chat records
}

func newScope(name, dir string, mode Mode) *scope {
	return &scope{name: name, dir: dir, mode: mode, records: map[string]*ChatRecord{}, emb: map[string]*EmbRecord{},
		embPending: map[string]*embCall{}, occ: map[string]int{}, docs: map[string]*chatDoc{}}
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
	opts    Options
	started time.Time
	gate    *replyGate // nil unless ReplyOrder is set

	mu           sync.Mutex
	startup      *scope
	session      *scope // nil before the first /_ctl/session
	inStartup    bool   // between /_ctl/server-start and the next /_ctl/step or /_ctl/session
	step         string
	seq          int
	log          []LogEntry
	misses       []Miss
	hallucinated int
	inFlight     int
	lastDone     time.Time
	runLog       *os.File
	missLog      *os.File
	fixtureLog   *os.File
	logErr       error // first log write failure, returned by Close
	inj          injectState
	flt          faultState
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
	opts.Faults = append([]FaultRule(nil), opts.Faults...)
	if err := NormalizeFaults(opts.Faults); err != nil {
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
	p := &Proxy{opts: opts, startup: newScope(StartupScenario, dir, startupMode), inStartup: true, lastDone: opts.Clock.Now(),
		started: opts.Clock.Now(),
		flt:     newFaultState(opts.Faults)}
	if opts.ReplyOrder.Kind != "" {
		p.gate = &replyGate{order: opts.ReplyOrder}
	}
	if opts.RunDir != "" {
		if err := os.MkdirAll(opts.RunDir, 0o755); err != nil {
			return nil, err
		}
		for name, f := range map[string]**os.File{"session.jsonl": &p.runLog, "misses.jsonl": &p.missLog} {
			if *f, err = os.OpenFile(filepath.Join(opts.RunDir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err != nil {
				_ = p.Close()
				return nil, err
			}
		}
	}
	return p, nil
}

// Close closes the logs and reports any failed log write.
func (p *Proxy) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flt.releaseAll()
	errs := []error{p.logErr}
	for _, f := range []*os.File{p.runLog, p.missLog, p.fixtureLog} {
		if f != nil {
			errs = append(errs, f.Close())
		}
	}
	p.runLog, p.missLog, p.fixtureLog = nil, nil, nil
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
	if mode != ModeRecord {
		if _, err := os.Stat(filepath.Join(dir, brokenFile)); err == nil {
			return fmt.Errorf("recording of %s is broken (%s); record it again", scenario, filepath.Join(dir, brokenFile))
		}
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
		for _, name := range []string{"chat", "emb", brokenFile, injectedFile} {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				return err
			}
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
	p.inj = injectState{}
	p.flt.releaseAll()
	p.flt = newFaultState(p.opts.Faults)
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
	p.inj.active, p.inj.used, p.inj.ordinals = nil, 0, nil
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

// Misses returns a copy of the misses of this proxy run.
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

// Idle is the "LLM idle" signal for quiescence (14 §7.7).
type Idle struct {
	InFlight int   `json:"in_flight"`
	Held     int   `json:"held"`    // of InFlight, waiting at a barrier
	IdleMS   int64 `json:"idle_ms"` // since the last request finished; 0 while one is in flight
}

// Idle reports in-flight proxy requests.
func (p *Proxy) Idle() Idle {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight > 0 {
		return Idle{InFlight: p.inFlight, Held: p.heldCount()}
	}
	return Idle{IdleMS: p.opts.Clock.Now().Sub(p.lastDone).Milliseconds()}
}

// Stats summarises this proxy run: request and miss counts, tokens by endpoint and source.
type Stats struct {
	Requests          map[string]int               `json:"requests"` // log entries by endpoint
	Misses            map[string]int               `json:"misses"`   // by type
	HallucinatedIDs   int                          `json:"hallucinated_ids"`
	DecimalEmbeddings int                          `json:"decimal_embeddings"`
	Rerecorded        bool                         `json:"rerecorded"`
	TimeTwins         int                          `json:"time_twins,omitempty"` // requests answered through NormalizeTimes
	ObsTwins          int                          `json:"obs_twins,omitempty"`  // requests answered through ObservationOrder
	Faults            map[string]int               `json:"faults,omitempty"`     // requests answered, by rule
	Usage             map[string]map[string]*Usage `json:"usage"`                // endpoint -> source (upstream = paid) -> sum
}

// Stats computes the run summary from the log.
func (p *Proxy) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := Stats{Requests: map[string]int{}, Misses: map[string]int{}, Usage: map[string]map[string]*Usage{},
		HallucinatedIDs: p.hallucinated, Rerecorded: p.session != nil && p.session.rerecorded}
	for _, e := range p.log {
		st.Requests[e.Endpoint]++
		if e.Fault != "" {
			if st.Faults == nil {
				st.Faults = map[string]int{}
			}
			st.Faults[e.Fault]++
		}
		if e.TimeTwin {
			st.TimeTwins++
		}
		if e.ObsTwin {
			st.ObsTwins++
		}
		if e.Decimal {
			st.DecimalEmbeddings++
		}
		if e.Usage == nil {
			continue
		}
		bySource := st.Usage[e.Endpoint]
		if bySource == nil {
			bySource = map[string]*Usage{}
			st.Usage[e.Endpoint] = bySource
		}
		if bySource[e.Source] == nil {
			bySource[e.Source] = &Usage{}
		}
		bySource[e.Source].add(e.Usage)
	}
	for _, m := range p.misses {
		st.Misses[m.Type]++
	}
	return st
}

// Handler serves /v1/chat/completions, Anthropic's /v1/messages and Gemini's
// /v1/models/{model}:generateContent and its /v1beta form (each the "chat" endpoint of the log and the store),
// /v1/embeddings and /_ctl/*.
func (p *Proxy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", p.handleChat)
	mux.HandleFunc("POST /v1/messages", p.handleChat)
	mux.HandleFunc("POST /v1/models/{call}", p.handleChat)
	mux.HandleFunc("POST /v1beta/models/{call}", p.handleChat)
	mux.HandleFunc("POST /v1/embeddings", p.handleEmbeddings)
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
	mux.HandleFunc("GET /_ctl/log", func(w http.ResponseWriter, r *http.Request) {
		session := r.URL.Query().Get("session")
		var out []any
		for _, e := range p.Log() {
			if session == "" || e.Session == session {
				out = append(out, e)
			}
		}
		writeJSONL(w, out)
	})
	mux.HandleFunc("GET /_ctl/misses", func(w http.ResponseWriter, r *http.Request) {
		session := r.URL.Query().Get("session")
		var out []any
		for _, m := range p.Misses() {
			if session == "" || m.Session == session {
				out = append(out, m)
			}
		}
		writeJSONL(w, out)
	})
	mux.HandleFunc("POST /_ctl/faults", p.handleFaultsCtl)
	mux.HandleFunc("POST /_ctl/release", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			ctlReply(w, err)
			return
		}
		ctlReply(w, p.Release(req.Name))
	})
	mux.HandleFunc("GET /_ctl/held", func(w http.ResponseWriter, r *http.Request) {
		st, err := p.Barrier(r.URL.Query().Get("name"))
		if err != nil {
			ctlReply(w, err)
			return
		}
		writeJSON(w, st)
	})
	mux.HandleFunc("GET /_ctl/idle", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, p.Idle()) })
	mux.HandleFunc("GET /_ctl/stats", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, p.Stats()) })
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

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeJSONL(w http.ResponseWriter, vs []any) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, v := range vs {
		_ = enc.Encode(v)
	}
}

// call is one proxied request between arrival and answer.
type call struct {
	w       http.ResponseWriter
	r       *http.Request
	it      *gateItem // reply-order slot (chat only)
	arrived time.Time // real time, for the reply delay
	tStart  time.Time // log clock
}

// reply is what the proxy answers.
type reply struct {
	status int
	header map[string]string
	body   []byte
}

func (p *Proxy) begin(w http.ResponseWriter, r *http.Request, it *gateItem) *call {
	p.mu.Lock()
	p.inFlight++
	p.mu.Unlock()
	return &call{w: w, r: r, it: it, arrived: time.Now(), tStart: p.opts.Clock.Now().UTC()}
}

func (p *Proxy) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inFlight--
	p.lastDone = p.opts.Clock.Now()
}

// route picks the scope of a new request; p.mu must be held. Inside a startup window only the
// server's connection probes go to _startup: a worker may claim queued work before the harness sees
// the server healthy, and that work belongs to the current step.
func (p *Proxy) route(probe bool) (sc *scope, step, session string) {
	sc, step = p.startup, StepStartup
	if p.session != nil && (!p.inStartup || !probe) {
		sc, step = p.session, p.step
	}
	if p.session != nil {
		session = p.session.name
	}
	return sc, step, session
}

// isChatProbe reports the LLM connection check a server makes at startup (verify_connection).
func isChatProbe(body []byte) bool {
	var b struct {
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
		Contents []struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"contents"`
	}
	if json.Unmarshal(body, &b) != nil {
		return false
	}
	if len(b.Contents) == 1 && len(b.Contents[0].Parts) == 1 {
		return b.Contents[0].Parts[0].Text == "Say 'ok'"
	}
	return len(b.Messages) == 1 && b.Messages[0].Role == "user" && b.Messages[0].Content == "Say 'ok'"
}

// addMiss keeps m and appends it to misses.jsonl; p.mu must be held.
func (p *Proxy) addMiss(m *Miss) {
	p.misses = append(p.misses, *m)
	if p.missLog == nil {
		return
	}
	line, _ := json.Marshal(m)
	if _, err := p.missLog.Write(append(line, '\n')); err != nil && p.logErr == nil {
		p.logErr = err
	}
}

func (p *Proxy) handleChat(w http.ResponseWriter, r *http.Request) {
	var it *gateItem
	if p.gate != nil {
		it = p.gate.enter()
		defer it.finish()
	}
	c := p.begin(w, r, it)
	defer p.end()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	canonical := CanonicalChat
	switch call := r.PathValue("call"); {
	case r.URL.Path == "/v1/messages":
		canonical = CanonicalMessages
	case call != "":
		canonical = func(body []byte) (*ChatKey, error) { return CanonicalGenerate(call, body) }
	}
	ck, err := canonical(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	p.mu.Lock()
	sc, step, session := p.route(isChatProbe(body))
	f := p.matchFault(sc, step, "llm", body)
	p.mu.Unlock()
	var held string
	if f != nil {
		var done bool
		if held, done = p.applyFault(c, f, session, step, "chat", []string{ck.Key}); done {
			return
		}
	}
	p.mu.Lock()
	p.seq++
	entry := &LogEntry{Seq: p.seq, Session: session, Step: step, Endpoint: "chat", Key: ck.Key, TStart: c.tStart, Held: held}
	if p.opts.DenyChat {
		entry.Source, entry.Miss = "miss", MissChatDenied
		m := &Miss{Seq: entry.Seq, Session: session, Step: step, Endpoint: "chat", Key: ck.Key, Type: MissChatDenied}
		p.addMiss(m)
		p.mu.Unlock()
		p.respond(c, missReply(m), entry)
		return
	}
	inj, injMiss, injErr := p.injection(sc, step, "chat", []string{ck.Key})
	if inj != nil || injMiss != nil || injErr != nil {
		var rep reply
		switch {
		case injErr != nil:
			rep = failReply([]*LogEntry{entry}, http.StatusInternalServerError, injErr)
		case injMiss != nil:
			injMiss.Seq = entry.Seq
			entry.Source, entry.Miss = "miss", injMiss.Type
			p.addMiss(injMiss)
			rep = missReply(injMiss)
		default:
			entry.Source = "injected"
			rep = injectedReply(inj)
		}
		p.mu.Unlock()
		p.respond(c, rep, entry)
		return
	}
	rec, loadErr := sc.load(ck.Key)
	if p.opts.NormalizeTimes && sc.mode == ModeReplay && rec == nil && loadErr == nil {
		var twin string
		if twin, loadErr = p.timeTwin(sc, ck); twin != "" {
			entry.Key, entry.TimeTwin, rec = twin, true, sc.records[twin]
		}
	}
	var renum map[string]string
	if p.opts.ObservationOrder && sc.mode == ModeReplay && rec == nil && loadErr == nil {
		var twin string
		if twin, renum, loadErr = p.obsTwin(sc, ck); twin != "" {
			entry.Key, entry.ObsTwin, rec = twin, true, sc.records[twin]
		}
	}
	sc.occ[entry.Key]++
	entry.Occurrence = sc.occ[entry.Key]
	var stored *Response
	if rec != nil && entry.Occurrence <= len(rec.Responses) {
		stored = rec.Responses[entry.Occurrence-1]
	}
	var miss *Miss
	if loadErr == nil && stored == nil && sc.mode == ModeReplay {
		recorded := 0
		if rec != nil {
			recorded = len(rec.Responses)
		}
		miss = &Miss{Seq: entry.Seq, Session: session, Step: step, Endpoint: "chat", Key: entry.Key,
			Occurrence: entry.Occurrence, Type: MissExtraCall, Recorded: recorded}
		if recorded == 0 {
			miss.Type = MissReplay
			p.nearestChat(sc, ck, miss)
		}
		entry.Source, entry.Miss = "miss", miss.Type
		p.addMiss(miss)
	}
	p.mu.Unlock()

	switch {
	case loadErr != nil:
		p.respond(c, failReply([]*LogEntry{entry}, http.StatusInternalServerError, loadErr), entry)
	case miss != nil:
		p.respond(c, missReply(miss), entry)
	case stored != nil:
		entry.Source = "replay"
		rep := p.storedReply(entry, stored, ck.Labels)
		if renum != nil {
			rep.body = renumberAnswer(rep.body, renum)
		}
		p.respond(c, rep, entry)
	default:
		p.recordChat(c, entry, sc, ck, body)
	}
}

func (p *Proxy) recordChat(c *call, entry *LogEntry, sc *scope, ck *ChatKey, body []byte) {
	up, err := p.opts.Upstream.Do(c.r.Context(), strings.TrimPrefix(c.r.URL.Path, "/v1"), body)
	if c.r.Context().Err() != nil {
		err = errClientAbort
	}
	if err != nil {
		p.respond(c, p.upstreamFailure(sc, []*LogEntry{entry}, entry, err), entry)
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
	delete(sc.docs, ck.Key)
	if sc.mode == ModeReplayOrRecord {
		sc.rerecorded = true
	}
	p.hallucinated += len(hallucinated)
	p.mu.Unlock()
	if err != nil {
		p.respond(c, failReply([]*LogEntry{entry}, http.StatusInternalServerError, err), entry)
		return
	}
	entry.Source = "upstream"
	entry.HallucinatedIDs = len(hallucinated)
	p.respond(c, p.storedReply(entry, resp, ck.Labels), entry)
}

// storedReply answers from a stored response; record and replay serve the same bytes.
func (p *Proxy) storedReply(entry *LogEntry, resp *Response, labels *Labels) reply {
	body := resp.bodyBytes()
	out, unknown := UnlabelResponse(body, labels)
	if len(unknown) > 0 {
		entry.Error = "labels not defined by the request: " + strings.Join(unknown, " ")
	}
	entry.Usage = usageOfBody(body)
	h := map[string]string{}
	for k, v := range resp.Headers {
		h[k] = v
	}
	return reply{status: resp.Status, header: h, body: out}
}

func missReply(m *Miss) reply {
	e := map[string]any{
		"type":       m.Type,
		"message":    fmt.Sprintf("hsreplay: %s: %s key %s, occurrence %d", m.Type, m.Endpoint, m.Key, m.Occurrence),
		"key":        m.Key,
		"step":       m.Step,
		"occurrence": m.Occurrence,
	}
	if m.Nearest != "" {
		e["nearest"], e["distance"], e["diff"] = m.Nearest, m.Distance, m.Diff
		if m.LabelMismatch {
			e["label_mismatch"] = true
		}
	}
	body, _ := json.Marshal(map[string]any{"error": e})
	return reply{status: http.StatusForbidden, body: append(body, '\n')}
}

func failReply(entries []*LogEntry, status int, err error) reply {
	for _, e := range entries {
		e.Source, e.Error = "error", err.Error()
	}
	return reply{status: status, header: map[string]string{"content-type": "text/plain; charset=utf-8"}, body: []byte("hsreplay: " + err.Error() + "\n")}
}

// statusClientClosed is logged for a request whose client went away (nginx convention).
const statusClientClosed = 499

// upstreamFailure turns a failed upstream fetch for entry into the answer for the whole request.
// A client abort marks the recording broken: its answer is lost, so the run must not pass.
func (p *Proxy) upstreamFailure(sc *scope, entries []*LogEntry, entry *LogEntry, err error) reply {
	var se *upstreamStatusError
	switch {
	case errors.Is(err, errClientAbort):
		rep := failReply(entries, statusClientClosed, err)
		entry.Miss = MissClientAbort
		p.markBroken(sc, entry)
		return rep
	case errors.As(err, &se):
		rep := failReply(entries, se.resp.Status, err)
		rep.header, rep.body = se.resp.Headers, se.resp.Body
		return rep
	default:
		return failReply(entries, http.StatusBadGateway, err)
	}
}

func (p *Proxy) markBroken(sc *scope, entry *LogEntry) {
	m := &Miss{Seq: entry.Seq, Session: entry.Session, Step: entry.Step, Endpoint: entry.Endpoint, Key: entry.Key,
		Occurrence: entry.Occurrence, Type: MissClientAbort}
	line, _ := json.Marshal(m)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.addMiss(m)
	if sc == p.startup {
		return // nothing was stored, so the probe is simply recorded again next time
	}
	f, err := os.OpenFile(filepath.Join(sc.dir, brokenFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = f.Write(append(line, '\n'))
		err = errors.Join(err, f.Close())
	}
	if err != nil && p.logErr == nil {
		p.logErr = err
	}
}

// respond waits for the reply delay and the reply-order slot (chat), writes rep and logs entries.
func (p *Proxy) respond(c *call, rep reply, entries ...*LogEntry) {
	ctx := c.r.Context()
	if c.it != nil || len(entries) > 0 && entries[0].Endpoint == "chat" {
		if d := time.Until(c.arrived.Add(p.opts.ReplyDelay)); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
			}
		}
		if c.it != nil {
			select {
			case <-c.it.release:
			case <-ctx.Done():
			}
		}
	}
	for k, v := range rep.header {
		c.w.Header().Set(k, v)
	}
	if c.w.Header().Get("Content-Type") == "" {
		c.w.Header().Set("Content-Type", "application/json")
	}
	c.w.WriteHeader(rep.status)
	_, _ = c.w.Write(rep.body)
	if f, ok := c.w.(http.Flusher); ok {
		f.Flush()
	}
	for _, e := range entries {
		e.Status = rep.status
	}
	p.finish(entries...)
}

func (p *Proxy) finish(entries ...*LogEntry) {
	tEnd := p.opts.Clock.Now().UTC()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, entry := range entries {
		entry.TEnd = tEnd
		line, _ := json.Marshal(entry)
		line = append(line, '\n')
		p.log = append(p.log, *entry)
		for _, f := range []*os.File{p.runLog, p.fixtureLog} {
			if f != nil {
				if _, err := f.Write(line); err != nil && p.logErr == nil {
					p.logErr = err
				}
			}
		}
	}
}

// chatDoc is the nearest-search view of a chat key object.
type chatDoc struct {
	fp    fingerprint
	lines []string
}

// fingerprint is the pipeline-step identity of a chat request (14 §7.6).
type fingerprint struct{ model, system string }

func newChatDoc(keyObj []byte) (*chatDoc, error) {
	v, err := jcs.Decode(keyObj)
	if err != nil {
		return nil, err
	}
	d := &chatDoc{lines: prettyLines(v)}
	obj, _ := v.(map[string]any)
	body, _ := obj["body"].(map[string]any)
	d.fp.model, _ = body["model"].(string)
	msgs, _ := body["messages"].([]any)
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		if mm["role"] != "system" {
			continue
		}
		s, ok := mm["content"].(string)
		if !ok {
			b, _ := jcs.Marshal(mm["content"])
			s = string(b)
		}
		d.fp.system = cutRunes(s, 120)
		break
	}
	return d, nil
}

// scanChat loads every chat/ record of the scope (nearest-record search).
func (s *scope) scanChat() error {
	if s.chatScanned {
		return nil
	}
	keys, err := fixtureKeys(filepath.Join(s.dir, "chat"))
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := s.load(k); err != nil {
			return err
		}
	}
	s.chatScanned = true
	return nil
}

func (s *scope) doc(key string) (*chatDoc, error) {
	if d := s.docs[key]; d != nil {
		return d, nil
	}
	d, err := newChatDoc(s.records[key].KeyObj)
	if err != nil {
		return nil, err
	}
	s.docs[key] = d
	return d, nil
}

// nearestChat fills m with the closest recorded request: same fingerprint, else same model; p.mu must be held.
func (p *Proxy) nearestChat(sc *scope, ck *ChatKey, m *Miss) {
	req, err := newChatDoc(ck.KeyObj)
	if err == nil {
		err = sc.scanChat()
	}
	if err != nil {
		m.Diff = "nearest-record search failed: " + err.Error()
		return
	}
	var sameFP, sameModel []string
	for _, k := range sortedKeys(sc.records) {
		if sc.records[k] == nil || k == ck.Key {
			continue
		}
		d, err := sc.doc(k)
		if err != nil {
			m.Diff = "nearest-record search failed: " + err.Error()
			return
		}
		if d.fp.model == req.fp.model {
			sameModel = append(sameModel, k)
			if d.fp == req.fp {
				sameFP = append(sameFP, k)
			}
		}
	}
	keys := sameFP
	if len(keys) == 0 {
		keys = sameModel
	}
	cands := make([][]string, len(keys))
	for i, k := range keys {
		cands[i] = sc.docs[k].lines
	}
	best, dist := nearestOf(req.lines, cands)
	if best < 0 {
		return
	}
	m.Nearest, m.Distance = keys[best], dist
	m.LabelMismatch = sameUpToLabels(cands[best], req.lines)
	m.Diff = unifiedDiff(cands[best], req.lines, "recorded "+keys[best], "request "+ck.Key)
}
