package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type records struct{ all []llm.CallRecord }

func (r *records) RecordLLMCall(_ context.Context, c llm.CallRecord) { r.all = append(r.all, c) }

type goldenLaunch struct {
	Argv, Unset, Frames []string
	Cwd, Stdin          string
	Set, Files          map[string]string
}

type golden struct {
	Name, Provider string
	APIKey         string `json:"api_key"`
	BaseURL        string `json:"base_url"`
	Model          *string
	Effort         *string
	Settings       *string
	Timeout        float64
	MaxRetries     int `json:"max_retries"`
	Verify, URL    bool
	Messages       []llm.Message
	Format         *struct {
		Name   string
		Schema json.RawMessage
	}
	Scripts json.RawMessage
	Want    struct {
		Content  json.RawMessage
		Usage    []int64
		Launches []goldenLaunch
		Sleeps   []float64
		Spans    []span
		Error    *struct {
			Class, Message string
			RetryAt        bool `json:"retry_at"`
		}
	}
}

type span struct {
	Response                        *string
	Error                           string
	FinishReason                    string `json:"finish_reason"`
	Input, Output, Cached, Thoughts int64
}

var (
	tempDir    = regexp.MustCompile(`[^\s"'=]*/(hindsight-[a-z-]+-)[0-9]+\b`)
	claudeID   = regexp.MustCompile(`\breq_1_[0-9a-f]{8}\b`)
	anyUUID    = regexp.MustCompile(`\b[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`)
	serverSaid = regexp.MustCompile(`^\{"jsonrpc":"2.0","id":\d+,"error"`)
)

func (f *fakes) normal(s string) string {
	s = tempDir.ReplaceAllString(s, "<$1>")
	s = claudeID.ReplaceAllString(s, "req_1_<hex>")
	s = anyUUID.ReplaceAllString(s, "<uuid>")
	return strings.NewReplacer(f.bin, "<bin>", f.tmp, "<tmp>", f.home, "<home>").Replace(s)
}

// differences are what this port does another way on purpose.
var differences = map[string]string{
	"github-copilot/timeout": "GitHub Copilot attempt exceeded 1s", // the original's message is empty
}

// TestRecordings runs every case tools/clicapture/record.py ran through the original and compares what the
// program was started with and got, the reply or the error, the backoffs and the trace records.
func TestRecordings(t *testing.T) {
	for name := range fakePrograms {
		data, err := os.ReadFile("../../../testdata/agentcli/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var cases []golden
		if err := json.Unmarshal(data, &cases); err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			t.Run(name+"/"+c.Name, func(t *testing.T) { c.run(t) })
		}
	}
}

func (c *golden) run(t *testing.T) {
	scripts := string(c.Scripts)
	if scripts == "" {
		scripts = "[[]]"
	}
	f := newFakes(t, scripts)
	o := Options{APIKey: c.APIKey, BaseURL: c.BaseURL, Model: "some-model", ReasoningEffort: c.Effort, Timeout: 120}
	if c.Model != nil {
		o.Model = *c.Model
	}
	if c.Timeout != 0 {
		o.Timeout = c.Timeout
	}
	if c.Settings != nil {
		if err := os.WriteFile(f.home+"/settings.json", []byte(*c.Settings), 0o600); err != nil {
			t.Fatal(err)
		}
		o.Settings = "~/settings.json"
	}
	if c.URL {
		o.BaseURL = "http://" + f.serve(t) + "/"
	}
	var log bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(slog.New(slog.DiscardHandler))
	rec := &records{}
	var sleeps []float64
	var res llm.Result
	p, err := build(c.Provider, o)
	if err == nil {
		b := p.common()
		b.Recorder = rec
		b.Sleep = func(_ context.Context, d time.Duration) error { sleeps = append(sleeps, d.Seconds()); return nil }
		if c.Verify {
			err = p.VerifyConnection(context.Background())
		} else {
			params := llm.CallParams{Messages: c.Messages, Scope: "test", MaxRetries: c.MaxRetries, InitialBackoff: 1, MaxBackoff: 60}
			if c.Format != nil {
				schema, serr := pyjson.Loads(c.Format.Schema)
				if serr != nil {
					t.Fatal(serr)
				}
				params.ResponseFormat = toolschema.SchemaFormat(toolschema.Held{Name: c.Format.Name, Schema: schema.(*pyjson.OrderedMap)})
			}
			res, err = p.Call(context.Background(), params)
		}
	}
	Shutdown()

	c.compareOutcome(t, f, res, err)
	if !slices.Equal(sleeps, c.Want.Sleeps) {
		t.Errorf("backoffs %v, want %v", sleeps, c.Want.Sleeps)
	}
	c.compareSpans(t, f, rec)
	c.compareLaunches(t, f)
	if key := strings.TrimSpace(c.APIKey); key != "" {
		said := log.String() + fmt.Sprint(err, rec.all)
		for _, l := range f.launches(t) {
			said += strings.Join(l.Argv, " ")
		}
		if strings.Contains(said, key) {
			t.Errorf("the key is in the log, the trace or the arguments: %s", said)
		}
	}
	if left, _ := filepath.Glob(f.tmp + "/*"); len(left) > 0 {
		t.Errorf("left in the temporary directory: %v", left)
	}
}

func (c *golden) compareOutcome(t *testing.T, f *fakes, res llm.Result, err error) {
	t.Helper()
	want := c.Want.Error
	if want == nil {
		if err != nil {
			t.Fatalf("error %v", err)
		}
		if c.Verify {
			return
		}
		content, derr := pyjson.Loads(c.Want.Content)
		if derr != nil {
			t.Fatal(derr)
		}
		got, _ := dumps(res.Content)
		if w, _ := dumps(content); got != w {
			t.Errorf("content %s, want %s", got, w)
		}
		u := res.Usage
		if got := []int64{u.InputTokens, u.OutputTokens, u.TotalTokens, u.CachedTokens, u.ThoughtsTokens}; !slices.Equal(got, c.Want.Usage) {
			t.Errorf("usage %v, want %v", got, c.Want.Usage)
		}
		return
	}
	if err == nil {
		t.Fatalf("no error, want %+v", *want)
	}
	message := want.Message
	if d, ok := differences[c.Provider+"/"+c.Name]; ok {
		message = d
	}
	if got := f.normal(err.Error()); got != message || llm.PyClassOf(err) != want.Class {
		t.Errorf("error %s %q\nwant  %s %q", llm.PyClassOf(err), got, want.Class, message)
	}
	var reset *llm.RateLimitResetError
	if errors.As(err, &reset) != want.RetryAt {
		t.Errorf("reset error %v, want %v", reset, want.RetryAt)
	}
}

func (c *golden) compareSpans(t *testing.T, f *fakes, rec *records) {
	t.Helper()
	var got []span
	for _, r := range rec.all {
		s := span{FinishReason: r.FinishReason, Input: r.Usage.InputTokens, Output: r.Usage.OutputTokens, Cached: r.Usage.CachedTokens,
			Thoughts: r.Usage.ThoughtsTokens}
		if r.Err != nil {
			s.Error = f.normal(llm.PyClassOf(r.Err) + ": " + r.Err.Error())
		} else {
			text, _ := r.ResponseContent.(string)
			s.Response = &text
		}
		if r.Provider != c.Provider || r.Scope == "" {
			t.Errorf("record of %s in scope %q", r.Provider, r.Scope)
		}
		got = append(got, s)
	}
	if !reflect.DeepEqual(got, c.Want.Spans) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(c.Want.Spans)
		t.Errorf("trace records\n%s\nwant\n%s", g, w)
	}
}

func (c *golden) compareLaunches(t *testing.T, f *fakes) {
	t.Helper()
	launches := f.launches(t)
	if len(launches) != len(c.Want.Launches) {
		t.Fatalf("%d launches, want %d", len(launches), len(c.Want.Launches))
	}
	for i, l := range launches {
		want := c.Want.Launches[i]
		set, unset := l.changes()
		got := goldenLaunch{Cwd: f.normal(l.Cwd), Stdin: f.normal(l.Stdin), Unset: unset}
		for _, a := range l.Argv {
			got.Argv = append(got.Argv, f.normal(a))
		}
		for _, frame := range l.Frames {
			got.Frames = append(got.Frames, f.normal(frame))
		}
		if len(l.Files) > 0 {
			got.Files = l.Files
		}
		if len(set) > 0 {
			got.Set = map[string]string{}
			for k, v := range set {
				got.Set[k] = f.normal(v)
			}
		}
		if c.URL {
			got.Cwd = "" // the bridge started it
		}
		// A timeout tells the runtime to stop and kills it at once, so it may not read the former.
		stopped := func(frame string) bool { return strings.Contains(frame, `"$/cancelRequest"`) }
		got.Frames, want.Frames = slices.DeleteFunc(got.Frames, stopped), slices.DeleteFunc(want.Frames, stopped)
		// An answer to the runtime's own request goes out beside the call's requests.
		last := func(a, b string) int {
			switch x, y := serverSaid.MatchString(a), serverSaid.MatchString(b); {
			case x == y:
				return 0
			case x:
				return 1
			}
			return -1
		}
		slices.SortStableFunc(got.Frames, last)
		slices.SortStableFunc(want.Frames, last)
		if !reflect.DeepEqual(got, want) {
			g, _ := json.MarshalIndent(got, "", " ")
			w, _ := json.MarshalIndent(want, "", " ")
			t.Errorf("launch %d\n%s\nwant\n%s", i, g, w)
		}
	}
}

// serve is a runtime at a TCP address: every connection gets a fake process.
func (f *fakes) serve(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				cmd := exec.Command(f.bin + "/copilot-runtime")
				cmd.Stdin, cmd.Stdout = conn, conn
				_ = cmd.Run()
				_ = conn.Close()
			}()
		}
	}()
	return ln.Addr().String()
}
