package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

// capture: Hermes-path request bodies from hindsight-client 1.3.0 (plan P0.14). hsrun serves
// stub answers on 127.0.0.1, runs tools/sdkcapture/capture.py in .venv-client against it and keeps
// method, path, headers (no Authorization, Host or Content-Length) and the raw body of each call:
//   - one template per call shape, with every field set to its marker: corpus/sdk-bodies/<call>.json;
//   - one concrete capture per hermes step of the corpus: corpus/sdk-bodies/steps/<scenario>.json,
//     which lint-corpus compares byte for byte with the filled template.

type capturedRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Body    *string           `json:"body"`
}

type captureServer struct {
	mu   sync.Mutex
	cur  string
	reqs map[string][]capturedRequest
}

func (c *captureServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.URL.Path == "/_capture/next" {
		var v struct{ ID string }
		if err := json.Unmarshal(body, &v); err != nil || v.ID == "" {
			http.Error(w, "want {\"id\": ...}", http.StatusBadRequest)
			return
		}
		c.cur = v.ID
		_, _ = w.Write([]byte("{}"))
		return
	}
	req := capturedRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: map[string]string{}}
	for k, vs := range r.Header {
		switch k {
		case "Authorization", "Content-Length", "Host":
			continue
		}
		req.Headers[k] = strings.Join(vs, ", ")
	}
	if len(body) > 0 {
		s := string(body)
		req.Body = &s
	}
	c.reqs[c.cur] = append(c.reqs[c.cur], req)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("{}"))
}

type captureCall struct {
	ID   string          `json:"id"`
	Call string          `json:"call"`
	Args json.RawMessage `json:"args"`
}

func captureCmd(args []string) error {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	out := fs.String("out", "corpus/sdk-bodies", "output directory")
	clientPy := fs.String("client-py", ".venv-client/bin/python", "python of .venv-client (scripts/harness/setup-client.sh)")
	_ = fs.Parse(args)
	corpusDir := "corpus"
	if fs.NArg() > 0 {
		corpusDir = fs.Arg(0)
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	scens, err := scenario.LoadCorpus(corpusDir)
	if err != nil {
		return err
	}

	var calls []captureCall
	for _, name := range slices.Sorted(maps.Keys(scenario.HermesCalls)) {
		a := map[string]string{}
		for _, f := range scenario.HermesCalls[name] {
			a[f] = scenario.Marker(f)
		}
		b, _ := json.Marshal(a)
		calls = append(calls, captureCall{ID: "template/" + name, Call: name, Args: b})
	}
	for _, sf := range scens {
		for _, st := range sf.Scenario.Steps {
			if st.Kind != scenario.KindHermes {
				continue
			}
			a, err := st.Hermes.HermesJSONArgs()
			if err != nil {
				return fmt.Errorf("%s %s: %w", sf.Path, st.Name, err)
			}
			calls = append(calls, captureCall{ID: sf.Scenario.Name + "/" + st.Name, Call: st.Hermes.Call, Args: a})
		}
	}

	srv := &captureServer{reqs: map[string][]capturedRequest{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	hs := &http.Server{Handler: srv}
	go func() { _ = hs.Serve(ln) }()
	defer func() { _ = hs.Close() }()

	tmp, err := os.MkdirTemp(filepath.Join(root, "runs"), "sdkcapture-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	callsFile := filepath.Join(tmp, "calls.json")
	if err := writeFile(callsFile, calls); err != nil {
		return err
	}
	cmd := exec.CommandContext(context.Background(), *clientPy, "-I", filepath.Join(root, "tools", "sdkcapture", "capture.py"),
		"--url", "http://"+ln.Addr().String(), "--calls", callsFile)
	cmd.Env = baseEnv()
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sdkcapture: %w", err)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	var errs []error
	one := func(id string) *capturedRequest {
		if n := len(srv.reqs[id]); n != 1 {
			errs = append(errs, fmt.Errorf("%s: %d requests captured, want 1", id, n))
			return nil
		}
		return &srv.reqs[id][0]
	}
	if err := os.MkdirAll(filepath.Join(*out, "steps"), 0o755); err != nil {
		return err
	}
	for _, c := range calls {
		name, ok := strings.CutPrefix(c.ID, "template/")
		if !ok {
			continue
		}
		req := one(c.ID)
		if req == nil {
			continue
		}
		t := &scenario.Template{Call: name, Method: req.Method, Path: req.Path, Headers: req.Headers, Body: req.Body,
			Fields: scenario.HermesCalls[name]}
		for _, f := range t.Fields {
			m := scenario.Marker(f)
			if !strings.Contains(t.Path, m) && (t.Body == nil || !strings.Contains(*t.Body, m)) {
				errs = append(errs, fmt.Errorf("%s: marker of field %s not found in the captured request", c.ID, f))
			}
		}
		if err := writeFile(filepath.Join(*out, name+".json"), t); err != nil {
			return err
		}
	}
	byScenario := map[string]map[string]*capturedRequest{}
	for _, c := range calls {
		if strings.HasPrefix(c.ID, "template/") {
			continue
		}
		scen, step, _ := strings.Cut(c.ID, "/")
		if byScenario[scen] == nil {
			byScenario[scen] = map[string]*capturedRequest{}
		}
		if req := one(c.ID); req != nil {
			byScenario[scen][step] = req
		}
	}
	old, _ := filepath.Glob(filepath.Join(*out, "steps", "*.json"))
	for _, p := range old {
		if err := os.Remove(p); err != nil {
			return err
		}
	}
	for scen, steps := range byScenario {
		if err := writeFile(filepath.Join(*out, "steps", scen+".json"), steps); err != nil {
			return err
		}
	}
	fmt.Printf("captured %d templates and %d hermes steps of %d scenarios into %s\n",
		len(scenario.HermesCalls), len(calls)-len(scenario.HermesCalls), len(byScenario), *out)
	return errors.Join(errs...)
}
