package replay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Injection is a scenario step directive: answer the first Times requests to Endpoint in the step
// with Status instead of the upstream (plan P0.14, S30). Only record modes read it; the errors are
// stored in injected.json and replay serves them from there.
type Injection struct {
	Endpoint string `yaml:"endpoint" json:"endpoint"` // chat | embeddings
	Status   int    `yaml:"status" json:"status"`
	Times    int    `yaml:"times" json:"times"`
}

// Validate checks the directive.
func (in *Injection) Validate() error {
	if in.Endpoint != "chat" && in.Endpoint != "embeddings" {
		return fmt.Errorf("inject_error endpoint %q: want chat or embeddings", in.Endpoint)
	}
	if in.Status < 400 || in.Status > 599 {
		return fmt.Errorf("inject_error status %d: want 4xx or 5xx", in.Status)
	}
	if in.Times < 1 {
		return fmt.Errorf("inject_error times %d: want >= 1", in.Times)
	}
	return nil
}

// InjectedError is one entry of injected.json: the Ordinal-th request to Endpoint in Step got Status.
type InjectedError struct {
	Step     string          `json:"step"`
	Endpoint string          `json:"endpoint"`
	Ordinal  int             `json:"ordinal"`
	Keys     []string        `json:"keys"` // chat key, or one key per embedded text
	Status   int             `json:"status"`
	Body     json.RawMessage `json:"body"`
}

const injectedFile = "injected.json"

// MissInjected: replay met a stored injected error whose request keys differ from the recording.
const MissInjected = "injected_mismatch"

type injectState struct {
	active   *Injection     // directive of the current step (record modes)
	used     int            // errors served for active
	ordinals map[string]int // requests per endpoint in the current step
	stored   []InjectedError
	loaded   bool
}

// Inject sets the error directive of the current step; call it after SetStep. nil clears it.
func (p *Proxy) Inject(in *Injection) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inj.active, p.inj.used = in, 0
}

func injectedBody(endpoint string, status int) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": fmt.Sprintf("hsreplay injected_error: %s status %d", endpoint, status),
		"type":    "injected_error", "code": status,
	}})
	return b
}

// injection decides whether the request is answered with an injected error; p.mu must be held.
// keys are the request's chat key or embedding text keys. A non-nil miss means a replay mismatch.
func (p *Proxy) injection(sc *scope, step, endpoint string, keys []string) (*InjectedError, *Miss, error) {
	if sc == p.startup {
		return nil, nil, nil
	}
	if p.inj.ordinals == nil {
		p.inj.ordinals = map[string]int{}
	}
	p.inj.ordinals[endpoint]++
	ord := p.inj.ordinals[endpoint]
	if !p.inj.loaded {
		if err := p.loadInjected(sc); err != nil {
			return nil, nil, err
		}
	}
	for i := range p.inj.stored {
		e := &p.inj.stored[i]
		if e.Step == step && e.Endpoint == endpoint && e.Ordinal == ord {
			if !slices.Equal(e.Keys, keys) {
				return nil, &Miss{Session: sc.name, Step: step, Endpoint: endpoint, Key: keys[0], Type: MissInjected}, nil
			}
			return e, nil, nil
		}
	}
	in := p.inj.active
	if sc.mode == ModeReplay || in == nil || in.Endpoint != endpoint || p.inj.used >= in.Times {
		return nil, nil, nil
	}
	p.inj.used++
	e := InjectedError{Step: step, Endpoint: endpoint, Ordinal: ord, Keys: append([]string(nil), keys...),
		Status: in.Status, Body: injectedBody(endpoint, in.Status)}
	p.inj.stored = append(p.inj.stored, e)
	b, err := json.MarshalIndent(p.inj.stored, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	if err := writeFileAtomic(filepath.Join(sc.dir, injectedFile), append(b, '\n')); err != nil {
		return nil, nil, err
	}
	if sc.mode == ModeReplayOrRecord {
		sc.rerecorded = true
	}
	return &p.inj.stored[len(p.inj.stored)-1], nil, nil
}

func (p *Proxy) loadInjected(sc *scope) error {
	p.inj.loaded = true
	p.inj.stored = nil
	b, err := os.ReadFile(filepath.Join(sc.dir, injectedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &p.inj.stored)
}

func injectedReply(e *InjectedError) reply {
	return reply{status: e.Status, header: map[string]string{"content-type": "application/json"}, body: e.Body}
}
