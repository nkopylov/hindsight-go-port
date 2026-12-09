// Package scenario runs YAML scenarios against the server under test on the harness clock, waits for
// quiescence between steps and compares two runs (research note 14 §7.7, §11, §12; plan P0.8).
package scenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

// DefaultT0 is the clock-file value a scenario starts at unless it names its own.
const DefaultT0 = "2026-03-01 09:00:00"

// Step kinds.
const (
	KindHTTP                  = "http"
	KindAdvanceClock          = "advance_clock"
	KindAdvanceClockPastRetry = "advance_clock_past_retry"
	KindWaitQuiescent         = "wait_quiescent"
	KindRestartServer         = "restart_server"
	KindAnalyze               = "analyze"
	KindDump                  = "dump"
	KindInvariants            = "invariants"
	KindHermes                = "hermes"
	KindRelease               = "release"
	KindWaitHeld              = "wait_held"
	KindWaitUntilParked       = "wait_until_parked"
	KindSQL                   = "sql"
	KindWaitSQL               = "wait_sql"
)

var kinds = []string{KindHTTP, KindAdvanceClock, KindAdvanceClockPastRetry, KindWaitQuiescent,
	KindRestartServer, KindAnalyze, KindDump, KindInvariants, KindHermes, KindRelease, KindWaitHeld,
	KindWaitUntilParked, KindSQL, KindWaitSQL}

// Scenario tags. hsrun lint-corpus checks the shape of fold, webhook and entity-tie scenarios; the
// others name families that gate scripts select.
const (
	TagFold      = "fold"       // async appends claimed together (07 §3.7)
	TagWebhook   = "webhook"    // outbox rows stay pending: sync retain, worker off
	TagEntityTie = "entity-tie" // entity names with equal trigram sets in one bank, on purpose
	TagSync      = "sync"       // every retain is async: false
	TagDelivery  = "delivery"   // the worker delivers webhooks (phase 4); the webhook-tag shape does not apply
)

var tags = []string{TagFold, TagWebhook, TagEntityTie, TagSync, TagDelivery,
	"hermes", "append", "delta", "entities", "dates", "chunking", "batch", "scopes", "errors"}

// Scenario is one corpus/**/*.yaml file.
type Scenario struct {
	Name        string    `yaml:"name"`
	Corpus      string    `yaml:"corpus"` // fixture corpus under the recordings root
	Description string    `yaml:"description"`
	Tags        []string  `yaml:"tags"`
	T0          time.Time `yaml:"-"`
	Steps       []*Step   `yaml:"steps"`
	// Faults are the hsreplay fault and barrier rules of the run; a rule's step is a full step name.
	Faults []replay.FaultRule `yaml:"-"`
}

// HasTag reports whether the scenario carries tag.
func (sc *Scenario) HasTag(tag string) bool { return slices.Contains(sc.Tags, tag) }

// Step is one scenario step; exactly one kind field is set.
type Step struct {
	Name    string // directory name under steps/: "NN-<name or kind>"
	Kind    string
	Quiesce *bool // nil: wait for quiescence after mutating http steps and clock advances
	// Inject makes hsreplay answer the step's first requests to one endpoint with an error (record
	// modes; replay serves the stored errors).
	Inject *replay.Injection
	// LintAllow lists the corpus rules (hsrun lint-corpus) this step is exempt from.
	LintAllow []string

	HTTP       *HTTPStep
	Advance    *AdvanceStep
	Restart    *RestartStep
	Hermes     *HermesStep
	Invariants *InvariantsStep
	Barrier    *BarrierStep // release, wait_held
	SQL        string       // sql: statements run on the bench database, ${var} expanded (seed rows no API writes); wait_sql: a query of one boolean, polled until true
	PastRetry  *PastRetryStep
	Parked     *ParkedStep
}

// ParkedStep: with Held a request held at an hsreplay barrier counts as settled, for a task that gives up
// on the held call (a wall-clock ceiling) and re-queues itself before the barrier is released.
type ParkedStep struct {
	Held bool `yaml:"held"`
}

// PastRetryStep: with UntilParked the step also waits as wait_until_parked does, so the requests the retried
// rows make belong to this step instead of racing into the next one.
type PastRetryStep struct {
	UntilParked bool `yaml:"until_parked"`
}

// BarrierStep names an hsreplay barrier: release lets its held requests go, wait_held returns once
// Count requests have reached it.
type BarrierStep struct {
	Name  string `yaml:"name"`
	Count int    `yaml:"count"` // wait_held only; default 1
}

// InvariantsStep checks the SQL invariants (P0.9) after quiescence.
type InvariantsStep struct {
	// ExpectViolations: invariant name -> docs/deviations.md row id. The invariant must return rows
	// here (a stale entry fails the step), and they do not fail the step.
	ExpectViolations map[string]string `yaml:"expect_violations"`
}

// HTTPStep sends one request to the server under test.
type HTTPStep struct {
	Method  string            `yaml:"method"`
	Path    string            `yaml:"path"`
	Body    *yaml.Node        `yaml:"-"`       // JSON in YAML; key order and number literals are kept
	Expect  int               `yaml:"expect"`  // 0: any 2xx
	Capture map[string]string `yaml:"capture"` // variable -> dotted path in the response body
}

// AdvanceStep moves the clock file forward by By or to To.
type AdvanceStep struct {
	By string `yaml:"by"` // Go duration, or "<n>d"
	To string `yaml:"to"` // clock-file format
}

// RestartServer stops the server and starts it again; Env overrides profile values for this start only.
type RestartStep struct {
	Env map[string]string `yaml:"env"`
	// WaitHeld ends the step only once the new process's request reaches the barrier, so the request is
	// attributed to this step rather than to whichever step runs when it arrives.
	WaitHeld *BarrierStep `yaml:"wait_held"`
}

// Mutating reports whether hsrun waits for quiescence after the step unless told otherwise (07 §3.2,
// §3.7: a recall racing a background retain, or two appends folding or not, depend on the 50 ms poll).
func (s *Step) Mutating() bool {
	switch s.Kind {
	case KindHTTP:
		switch s.HTTP.Method {
		case "POST", "PUT", "PATCH", "DELETE":
			return true
		}
		return false
	case KindAdvanceClock, KindAdvanceClockPastRetry, KindRestartServer, KindRelease, KindSQL:
		return true
	case KindHermes:
		return s.Hermes.method != "GET"
	}
	return false
}

// WantsQuiescence applies the step's quiesce override to Mutating.
func (s *Step) WantsQuiescence() bool {
	if s.Quiesce != nil {
		return *s.Quiesce
	}
	return s.Mutating()
}

// Load reads and validates a scenario file.
func Load(path string) (*Scenario, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sc, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if sc.Name == "" {
		sc.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	return sc, nil
}

var (
	nameRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	deviationIDRe = regexp.MustCompile(`^[A-Z]+[0-9]*-[A-Z0-9]+$`)
)

// Parse decodes and validates scenario YAML.
func Parse(data []byte) (*Scenario, error) {
	var raw struct {
		Name        string      `yaml:"name"`
		Corpus      string      `yaml:"corpus"`
		Description string      `yaml:"description"`
		Tags        []string    `yaml:"tags"`
		T0          string      `yaml:"t0"`
		Faults      yaml.Node   `yaml:"faults"`
		Steps       []yaml.Node `yaml:"steps"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	sc := &Scenario{Name: raw.Name, Corpus: raw.Corpus, Description: raw.Description, Tags: raw.Tags}
	for _, t := range sc.Tags {
		if !slices.Contains(tags, t) {
			return nil, fmt.Errorf("tag %q: want one of %s", t, strings.Join(tags, ", "))
		}
	}
	if sc.Name != "" && !nameRe.MatchString(sc.Name) {
		return nil, fmt.Errorf("name %q: want %s", sc.Name, nameRe)
	}
	t0 := raw.T0
	if t0 == "" {
		t0 = DefaultT0
	}
	var err error
	if sc.T0, err = clock.Parse(t0); err != nil {
		return nil, fmt.Errorf("t0: %w", err)
	}
	if len(raw.Steps) == 0 {
		return nil, errors.New("no steps")
	}
	for i := range raw.Steps {
		st, err := parseStep(&raw.Steps[i])
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
		label := st.Kind
		if st.Name != "" {
			label = st.Name
		}
		st.Name = fmt.Sprintf("%02d-%s", i+1, label)
		sc.Steps = append(sc.Steps, st)
	}
	if sc.Faults, err = replay.FaultsFromNode(&raw.Faults); err != nil {
		return nil, fmt.Errorf("faults: %w", err)
	}
	if err := sc.resolveFaults(); err != nil {
		return nil, err
	}
	return sc, nil
}

// resolveFaults turns a rule's step given by its label ("append" for step "03-append") into the full
// name and checks that every barrier step names a barrier of the rules.
func (sc *Scenario) resolveFaults() error {
	holds := map[string]bool{}
	for i := range sc.Faults {
		r := &sc.Faults[i]
		if r.Hold != "" {
			holds[r.Hold] = true
		}
		if r.Step == "" {
			continue
		}
		var full []string
		for _, st := range sc.Steps {
			if st.Name == r.Step || st.Name[3:] == r.Step {
				full = append(full, st.Name)
			}
		}
		if len(full) != 1 {
			return fmt.Errorf("fault %s: step %q matches %d steps, want 1", r.Name, r.Step, len(full))
		}
		r.Step = full[0]
	}
	for _, st := range sc.Steps {
		if st.Barrier != nil && !holds[st.Barrier.Name] {
			return fmt.Errorf("step %s: no fault rule holds at barrier %q", st.Name, st.Barrier.Name)
		}
	}
	return nil
}

func parseStep(n *yaml.Node) (*Step, error) {
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: want a mapping", n.Line)
	}
	st := &Step{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		switch k {
		case "name":
			if err := v.Decode(&st.Name); err != nil {
				return nil, err
			}
			if !nameRe.MatchString(st.Name) {
				return nil, fmt.Errorf("name %q: want %s", st.Name, nameRe)
			}
		case "inject_error":
			st.Inject = &replay.Injection{}
			if err := strictDecode(v, st.Inject, "endpoint", "status", "times"); err != nil {
				return nil, fmt.Errorf("inject_error: %w", err)
			}
			if err := st.Inject.Validate(); err != nil {
				return nil, err
			}
		case "lint_allow":
			if err := v.Decode(&st.LintAllow); err != nil {
				return nil, fmt.Errorf("lint_allow: %w", err)
			}
		case "quiesce":
			var q bool
			if err := v.Decode(&q); err != nil {
				return nil, fmt.Errorf("quiesce: %w", err)
			}
			st.Quiesce = &q
		default:
			if !slices.Contains(kinds, k) {
				return nil, fmt.Errorf("line %d: unknown key %q (kinds: %s)", n.Content[i].Line, k, strings.Join(kinds, ", "))
			}
			if st.Kind != "" {
				return nil, fmt.Errorf("line %d: both %s and %s", n.Content[i].Line, st.Kind, k)
			}
			st.Kind = k
			if err := st.decodeKind(v); err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
		}
	}
	if st.Kind == "" {
		return nil, fmt.Errorf("line %d: no step kind (one of %s)", n.Line, strings.Join(kinds, ", "))
	}
	return st, nil
}

// strictDecode decodes v into out after checking that a mapping has only the allowed keys.
func strictDecode(v *yaml.Node, out any, allowed ...string) error {
	if v.Kind == 0 || v.Tag == "!!null" {
		return nil
	}
	if v.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: want a mapping", v.Line)
	}
	for i := 0; i < len(v.Content); i += 2 {
		if !slices.Contains(allowed, v.Content[i].Value) {
			return fmt.Errorf("line %d: unknown key %q (allowed: %s)", v.Content[i].Line, v.Content[i].Value, strings.Join(allowed, ", "))
		}
	}
	return v.Decode(out)
}

func (s *Step) decodeKind(v *yaml.Node) error {
	switch s.Kind {
	case KindHTTP:
		s.HTTP = &HTTPStep{}
		if err := strictDecode(v, s.HTTP, "method", "path", "body", "expect", "capture"); err != nil {
			return err
		}
		s.HTTP.Body = nil
		for i := 0; i+1 < len(v.Content); i += 2 {
			if v.Content[i].Value == "body" {
				s.HTTP.Body = v.Content[i+1]
			}
		}
		s.HTTP.Method = strings.ToUpper(s.HTTP.Method)
		switch s.HTTP.Method {
		case "GET", "POST", "PUT", "PATCH", "DELETE":
		default:
			return fmt.Errorf("method %q", s.HTTP.Method)
		}
		if !strings.HasPrefix(s.HTTP.Path, "/") {
			return fmt.Errorf("path %q must start with /", s.HTTP.Path)
		}
		if s.HTTP.Body != nil {
			if _, err := nodeJSON(s.HTTP.Body, nil); err != nil {
				return fmt.Errorf("body: %w", err)
			}
		}
		for name := range s.HTTP.Capture {
			if !varRe.MatchString(name) {
				return fmt.Errorf("capture %q: want %s", name, varRe)
			}
		}
	case KindAdvanceClock:
		s.Advance = &AdvanceStep{}
		if err := strictDecode(v, s.Advance, "by", "to"); err != nil {
			return err
		}
		if (s.Advance.By == "") == (s.Advance.To == "") {
			return errors.New("want exactly one of by, to")
		}
		if s.Advance.By != "" {
			if _, err := ParseDuration(s.Advance.By); err != nil {
				return err
			}
		} else if _, err := clock.Parse(s.Advance.To); err != nil {
			return err
		}
	case KindRestartServer:
		s.Restart = &RestartStep{}
		if err := strictDecode(v, s.Restart, "env", "wait_held"); err != nil {
			return err
		}
		if w := s.Restart.WaitHeld; w != nil {
			if !nameRe.MatchString(w.Name) {
				return fmt.Errorf("wait_held barrier %q: want %s", w.Name, nameRe)
			}
			w.Count = max(w.Count, 1)
		}
	case KindWaitUntilParked:
		s.Parked = &ParkedStep{}
		return strictDecode(v, s.Parked, "held")
	case KindAdvanceClockPastRetry:
		s.PastRetry = &PastRetryStep{}
		return strictDecode(v, s.PastRetry, "until_parked")
	case KindHermes:
		return s.decodeHermes(v)
	case KindRelease, KindWaitHeld:
		s.Barrier = &BarrierStep{}
		if v.Kind == yaml.ScalarNode {
			s.Barrier.Name = v.Value
		} else {
			allowed := []string{"name"}
			if s.Kind == KindWaitHeld {
				allowed = append(allowed, "count")
			}
			if err := strictDecode(v, s.Barrier, allowed...); err != nil {
				return err
			}
		}
		if !nameRe.MatchString(s.Barrier.Name) {
			return fmt.Errorf("barrier %q: want %s", s.Barrier.Name, nameRe)
		}
		if s.Barrier.Count < 0 {
			return fmt.Errorf("count %d: want >= 1", s.Barrier.Count)
		}
		if s.Barrier.Count == 0 {
			s.Barrier.Count = 1
		}
	case KindSQL, KindWaitSQL:
		if v.Kind != yaml.ScalarNode || strings.TrimSpace(v.Value) == "" {
			return fmt.Errorf("line %d: want the SQL text", v.Line)
		}
		s.SQL = v.Value
	case KindInvariants:
		s.Invariants = &InvariantsStep{}
		if err := strictDecode(v, s.Invariants, "expect_violations"); err != nil {
			return err
		}
		for name, id := range s.Invariants.ExpectViolations {
			if !deviationIDRe.MatchString(id) {
				return fmt.Errorf("expect_violations %s: deviation id %q, want %s", name, id, deviationIDRe)
			}
		}
	default:
		var empty struct{}
		return strictDecode(v, &empty)
	}
	return nil
}

// ParseDuration accepts Go durations and a whole number of days ("1d").
func ParseDuration(s string) (time.Duration, error) {
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil {
			return 0, fmt.Errorf("duration %q: %w", s, err)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration %q: must be positive", s)
	}
	return d, nil
}

var (
	varRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	refRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// Expand replaces ${name} with vars[name]; an unknown name is an error. vars == nil only validates syntax.
func Expand(s string, vars map[string]string) (string, error) {
	if vars == nil {
		return s, nil
	}
	var missing []string
	out := refRe.ReplaceAllStringFunc(s, func(m string) string {
		name := refRe.FindStringSubmatch(m)[1]
		v, ok := vars[name]
		if !ok {
			missing = append(missing, name)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("undefined variable(s) %s", strings.Join(missing, ", "))
	}
	return out, nil
}

// nodeJSON renders a YAML node as JSON, keeping mapping key order and number literals, with ${var}
// expanded in string scalars.
func nodeJSON(n *yaml.Node, vars map[string]string) ([]byte, error) {
	var b bytes.Buffer
	if err := writeNode(&b, n, vars); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func writeNode(b *bytes.Buffer, n *yaml.Node, vars map[string]string) error {
	switch n.Kind {
	case yaml.DocumentNode:
		return writeNode(b, n.Content[0], vars)
	case yaml.AliasNode:
		return writeNode(b, n.Alias, vars)
	case yaml.MappingNode:
		b.WriteByte('{')
		for i := 0; i+1 < len(n.Content); i += 2 {
			if i > 0 {
				b.WriteByte(',')
			}
			k, err := Expand(n.Content[i].Value, vars)
			if err != nil {
				return err
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			if err := writeNode(b, n.Content[i+1], vars); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case yaml.SequenceNode:
		b.WriteByte('[')
		for i, c := range n.Content {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeNode(b, c, vars); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!null":
			b.WriteString("null")
		case "!!bool":
			var v bool
			if err := n.Decode(&v); err != nil {
				return err
			}
			b.WriteString(strconv.FormatBool(v))
		case "!!int", "!!float":
			if !json.Valid([]byte(n.Value)) {
				return fmt.Errorf("line %d: number %q is not a JSON number; quote it", n.Line, n.Value)
			}
			b.WriteString(n.Value)
		default:
			s, err := Expand(n.Value, vars)
			if err != nil {
				return fmt.Errorf("line %d: %w", n.Line, err)
			}
			sb, _ := json.Marshal(s)
			b.Write(sb)
		}
	default:
		return fmt.Errorf("line %d: unsupported YAML node", n.Line)
	}
	return nil
}
