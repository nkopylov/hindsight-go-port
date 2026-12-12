package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

// FaultRule answers or holds the matching LLM or embeddings requests of a session (plan P4.2, H-40).
// Rules apply in every mode on top of the recordings: a request a rule answers is neither looked
// up nor recorded, so the occurrence counts of its keys stay as they were.
type FaultRule struct {
	Name     string         `yaml:"name" json:"name,omitempty"`   // default fault-<n>
	Step     string         `yaml:"step" json:"step,omitempty"`   // proxy step name; "" any step
	Scope    string         `yaml:"scope" json:"scope"`           // llm | embeddings
	Match    string         `yaml:"match" json:"match,omitempty"` // substring of the request body; "" any
	Times    int            `yaml:"times" json:"times,omitempty"` // matching requests the rule takes; default 1
	Hold     string         `yaml:"hold" json:"hold,omitempty"`   // barrier: wait for Release(Hold) first
	Response *FaultResponse `yaml:"response" json:"response,omitempty"`
}

// FaultResponse is what a fault answers. Body is sent as is; in YAML a mapping or sequence body is
// written as JSON in the key order of the file, a string body verbatim.
type FaultResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

// UnmarshalYAML decodes status, headers and a body given as text or as YAML data.
func (r *FaultResponse) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: response: want a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		switch k.Value {
		case "status":
			if err := v.Decode(&r.Status); err != nil {
				return err
			}
		case "headers":
			if err := v.Decode(&r.Headers); err != nil {
				return err
			}
		case "body":
			if v.Kind == yaml.ScalarNode && v.ShortTag() == "!!str" {
				r.Body = v.Value
				continue
			}
			var b bytes.Buffer
			if err := yamlJSON(&b, v); err != nil {
				return err
			}
			r.Body = b.String()
		default:
			return fmt.Errorf("line %d: response: unknown key %q (status, headers, body)", k.Line, k.Value)
		}
	}
	return nil
}

func yamlJSON(b *bytes.Buffer, n *yaml.Node) error {
	switch n.Kind {
	case yaml.DocumentNode:
		return yamlJSON(b, n.Content[0])
	case yaml.AliasNode:
		return yamlJSON(b, n.Alias)
	case yaml.MappingNode:
		b.WriteByte('{')
		for i := 0; i+1 < len(n.Content); i += 2 {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, n.Content[i].Value)
			b.WriteByte(':')
			if err := yamlJSON(b, n.Content[i+1]); err != nil {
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
			if err := yamlJSON(b, c); err != nil {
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
			writeJSONString(b, n.Value)
		}
	default:
		return fmt.Errorf("line %d: unsupported YAML node", n.Line)
	}
	return nil
}

func writeJSONString(b *bytes.Buffer, s string) {
	enc := json.NewEncoder(b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b.Truncate(b.Len() - 1)
}

// ParseFaults reads a faults file: a mapping with the list under "faults".
func ParseFaults(data []byte) ([]FaultRule, error) {
	var doc struct {
		Faults yaml.Node `yaml:"faults"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return FaultsFromNode(&doc.Faults)
}

// FaultsFromNode decodes and validates a YAML list of fault rules.
func FaultsFromNode(n *yaml.Node) ([]FaultRule, error) {
	if n.Kind == 0 {
		return nil, nil
	}
	if n.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("line %d: faults: want a list", n.Line)
	}
	rules := make([]FaultRule, len(n.Content))
	for i, item := range n.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("line %d: fault: want a mapping", item.Line)
		}
		for j := 0; j < len(item.Content); j += 2 {
			switch k := item.Content[j]; k.Value {
			case "name", "step", "scope", "match", "times", "hold", "response":
			default:
				return nil, fmt.Errorf("line %d: fault: unknown key %q (name, step, scope, match, times, hold, response)", k.Line, k.Value)
			}
		}
		if err := item.Decode(&rules[i]); err != nil {
			return nil, err
		}
	}
	if err := NormalizeFaults(rules); err != nil {
		return nil, err
	}
	return rules, nil
}

var barrierNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// NormalizeFaults validates rules in place and fills the default name and times.
func NormalizeFaults(rules []FaultRule) error {
	names := map[string]bool{}
	for i := range rules {
		r := &rules[i]
		if r.Name == "" {
			r.Name = fmt.Sprintf("fault-%d", i+1)
		}
		if !barrierNameRe.MatchString(r.Name) {
			return fmt.Errorf("fault %q: name must match %s", r.Name, barrierNameRe)
		}
		if names[r.Name] {
			return fmt.Errorf("fault %q: duplicate name", r.Name)
		}
		names[r.Name] = true
		if r.Scope != "llm" && r.Scope != "embeddings" {
			return fmt.Errorf("fault %s: scope %q: want llm or embeddings", r.Name, r.Scope)
		}
		if r.Times < 0 {
			return fmt.Errorf("fault %s: times %d: want >= 1", r.Name, r.Times)
		}
		if r.Times == 0 {
			r.Times = 1
		}
		if r.Hold == "" && r.Response == nil {
			return fmt.Errorf("fault %s: want hold, response or both", r.Name)
		}
		if r.Hold != "" && !barrierNameRe.MatchString(r.Hold) {
			return fmt.Errorf("fault %s: hold %q: want %s", r.Name, r.Hold, barrierNameRe)
		}
		if r.Response != nil && (r.Response.Status < 100 || r.Response.Status > 599) {
			return fmt.Errorf("fault %s: status %d: want 100-599", r.Name, r.Response.Status)
		}
	}
	return nil
}

// BarrierState is what a barrier has seen in the current session.
type BarrierState struct {
	Arrived  int  `json:"arrived"`  // requests that reached it
	Waiting  int  `json:"waiting"`  // of those, still held
	Released bool `json:"released"` // Release was called; later arrivals pass at once
}

type barrier struct {
	BarrierState
	ch chan struct{}
}

type faultState struct {
	rules    []FaultRule
	fired    []int
	barriers map[string]*barrier
}

// firedFault is a rule's decision for one request.
type firedFault struct {
	rule *FaultRule
	bar  *barrier
	wait bool // the barrier was not released on arrival
}

func newFaultState(rules []FaultRule) faultState {
	st := faultState{rules: append([]FaultRule(nil), rules...), fired: make([]int, len(rules)), barriers: map[string]*barrier{}}
	for _, r := range rules {
		if r.Hold != "" && st.barriers[r.Hold] == nil {
			st.barriers[r.Hold] = &barrier{ch: make(chan struct{})}
		}
	}
	return st
}

// releaseAll frees every held request; p.mu must be held.
func (st *faultState) releaseAll() {
	for _, b := range st.barriers {
		if !b.Released {
			b.Released = true
			close(b.ch)
		}
	}
}

// SetFaults replaces the fault rules of the current session; requests still held by the old rules
// are let go. nil clears them.
func (p *Proxy) SetFaults(rules []FaultRule) error {
	rules = append([]FaultRule(nil), rules...)
	if err := NormalizeFaults(rules); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flt.releaseAll()
	p.flt = newFaultState(rules)
	return nil
}

// Release lets the requests held at barrier name go, and every later one pass.
func (p *Proxy) Release(name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.flt.barriers[name]
	if b == nil {
		return fmt.Errorf("no fault rule holds at barrier %q", name)
	}
	if !b.Released {
		b.Released = true
		close(b.ch)
	}
	return nil
}

// Barrier reports barrier name.
func (p *Proxy) Barrier(name string) (BarrierState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.flt.barriers[name]
	if b == nil {
		return BarrierState{}, fmt.Errorf("no fault rule holds at barrier %q", name)
	}
	return b.BarrierState, nil
}

// WaitHeld returns once n requests have reached barrier name.
func (p *Proxy) WaitHeld(ctx context.Context, name string, n int) error {
	for {
		st, err := p.Barrier(name)
		if err != nil {
			return err
		}
		if st.Arrived >= n {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("barrier %s: %d of %d request(s) arrived: %w", name, st.Arrived, n, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// heldCount is the number of requests waiting at unreleased barriers; p.mu must be held.
func (p *Proxy) heldCount() int {
	n := 0
	for _, b := range p.flt.barriers {
		if !b.Released {
			n += b.Waiting
		}
	}
	return n
}

// matchFault takes the first rule with uses left that matches; p.mu must be held.
func (p *Proxy) matchFault(sc *scope, step, scopeName string, body []byte) *firedFault {
	if sc == p.startup {
		return nil
	}
	for i := range p.flt.rules {
		r := &p.flt.rules[i]
		if p.flt.fired[i] >= r.Times || r.Scope != scopeName || r.Step != "" && r.Step != step ||
			r.Match != "" && !bytes.Contains(body, []byte(r.Match)) {
			continue
		}
		p.flt.fired[i]++
		f := &firedFault{rule: r}
		if r.Hold != "" {
			f.bar = p.flt.barriers[r.Hold]
			f.bar.Arrived++
			if !f.bar.Released {
				f.bar.Waiting++
				f.wait = true
			}
		}
		return f
	}
	return nil
}

// applyFault holds the request at the rule's barrier and, if the rule has a response, answers
// with it. done reports that the request was answered (or its client left while held); held is
// the barrier a request that goes on to the store passed.
func (p *Proxy) applyFault(c *call, f *firedFault, session, step, endpoint string, keys []string) (held string, done bool) {
	if f.wait {
		var gone bool
		select {
		case <-f.bar.ch:
		case <-c.r.Context().Done():
			gone = true
		}
		p.mu.Lock()
		f.bar.Waiting--
		p.mu.Unlock()
		if gone {
			p.respond(c, reply{status: statusClientClosed}, p.faultEntries(c, f, session, step, endpoint, keys)...)
			return "", true
		}
	}
	if f.rule.Response == nil {
		return f.rule.Hold, false
	}
	p.respond(c, faultReply(f.rule), p.faultEntries(c, f, session, step, endpoint, keys)...)
	return "", true
}

func (p *Proxy) faultEntries(c *call, f *firedFault, session, step, endpoint string, keys []string) []*LogEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	entries := make([]*LogEntry, len(keys))
	for i, k := range keys {
		p.seq++
		entries[i] = &LogEntry{Seq: p.seq, Session: session, Step: step, Endpoint: endpoint, Key: k, TStart: c.tStart,
			Source: "fault", Fault: f.rule.Name, Held: f.rule.Hold}
	}
	return entries
}

func faultReply(r *FaultRule) reply {
	resp := r.Response
	h := map[string]string{}
	for k, v := range resp.Headers {
		h[k] = v
	}
	body := []byte(resp.Body)
	if len(body) == 0 && resp.Status >= 400 {
		body, _ = json.Marshal(map[string]any{"error": map[string]any{
			"message": fmt.Sprintf("hsreplay fault %s: status %d", r.Name, resp.Status),
			"type":    "fault", "code": resp.Status,
		}})
	}
	if len(body) > 0 && h["content-type"] == "" && h["Content-Type"] == "" {
		h["content-type"] = "application/json"
	}
	return reply{status: resp.Status, header: h, body: body}
}

func (p *Proxy) handleFaultsCtl(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rules []FaultRule `json:"rules"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		ctlReply(w, err)
		return
	}
	ctlReply(w, p.SetFaults(req.Rules))
}
