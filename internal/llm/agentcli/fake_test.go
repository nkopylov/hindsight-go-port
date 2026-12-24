package agentcli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var fakePrograms = map[string]string{"claude-code": "claude", "cursor": "cursor-agent", "antigravity": "agy", "github-copilot": "copilot-runtime"}

// A symlink to the test binary named like a program is that program, as tools/clicapture/fake.py is for the
// recordings of the original.
func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	for _, program := range fakePrograms {
		if name == program {
			fake()
			os.Exit(0)
		}
	}
	slog.SetDefault(slog.New(slog.DiscardHandler))
	code := m.Run()
	Shutdown()
	os.Exit(code)
}

type launch struct {
	Argv   []string          `json:"argv"`
	Cwd    string            `json:"cwd"`
	Env    []string          `json:"env"`
	Stdin  string            `json:"stdin"`
	Files  map[string]string `json:"files"`
	Frames []string          `json:"frames"`
	Pid    int               `json:"pid"`
	path   string
}

func (l *launch) save() {
	b, err := json.Marshal(l)
	if err == nil {
		err = os.WriteFile(l.path+".tmp", b, 0o600)
	}
	if err == nil {
		err = os.Rename(l.path+".tmp", l.path)
	}
	if err != nil {
		panic(err)
	}
}

func fake() {
	if os.Getenv("FAKE_SLEEPER") != "" { // what a program left running
		time.Sleep(time.Minute)
		return
	}
	dir := os.Getenv("FAKE_DIR")
	n := 0
	for ; ; n++ {
		f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("claim-%d", n)), os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_ = f.Close()
			break
		}
		if !errors.Is(err, os.ErrExist) {
			panic(err)
		}
	}
	cwd, _ := os.Getwd()
	l := &launch{Argv: append([]string{filepath.Base(os.Args[0])}, os.Args[1:]...), Cwd: cwd, Env: os.Environ(), Files: map[string]string{},
		Pid: os.Getpid(), path: filepath.Join(dir, fmt.Sprintf("launch-%d.json", n))}
	for _, v := range []string{"CURSOR_CONFIG_DIR", "COPILOT_HOME", "CLAUDE_CONFIG_DIR"} {
		if root := os.Getenv(v); root != "" {
			entries, _ := os.ReadDir(root)
			for _, e := range entries {
				b, _ := os.ReadFile(filepath.Join(root, e.Name()))
				l.Files[e.Name()] = string(b)
			}
		}
	}
	l.save()
	b, err := os.ReadFile(filepath.Join(dir, "scripts.json"))
	if err != nil {
		panic(err)
	}
	var scripts []json.RawMessage
	if err := json.Unmarshal(b, &scripts); err != nil {
		panic(err)
	}
	script := scripts[min(n, len(scripts)-1)]
	in := bufio.NewReader(os.Stdin)
	var steps []json.RawMessage
	if json.Unmarshal(script, &steps) == nil {
		l.steps(in, steps)
		return
	}
	var c struct{ Answers map[string][]answer }
	if err := json.Unmarshal(script, &c); err != nil {
		panic(err)
	}
	l.copilot(in, c.Answers)
}

func (l *launch) steps(in *bufio.Reader, steps []json.RawMessage) {
	requestID := ""
	for _, raw := range steps {
		var word string
		var step struct {
			Write string
			Err   string
			Pad   int
			Sleep float64
			Child bool
			Exit  *int
		}
		if json.Unmarshal(raw, &word) != nil {
			if err := json.Unmarshal(raw, &step); err != nil {
				panic(err)
			}
		}
		switch {
		case word == "read_line":
			line, _ := in.ReadString('\n')
			l.Stdin += line
			l.save()
			var m struct {
				ID string `json:"request_id"`
			}
			if json.Unmarshal([]byte(line), &m) == nil && m.ID != "" {
				requestID = m.ID
			}
		case word == "read_all":
			b, _ := io.ReadAll(in)
			l.Stdin += string(b)
			l.save()
		case step.Write != "":
			_, _ = os.Stdout.WriteString(strings.NewReplacer("$REQ", requestID, "$PAD", strings.Repeat("a", step.Pad)).Replace(step.Write))
		case step.Err != "":
			_, _ = os.Stderr.WriteString(step.Err)
		case step.Child:
			c := exec.Command(os.Args[0])
			c.Env = append(os.Environ(), "FAKE_SLEEPER=1")
			c.Stdout = os.Stdout
			if err := c.Start(); err != nil {
				panic(err)
			}
			l.Files["child"] = strconv.Itoa(c.Process.Pid)
			l.save()
		case step.Sleep != 0:
			time.Sleep(time.Duration(step.Sleep * float64(time.Second)))
		case step.Exit != nil:
			os.Exit(*step.Exit)
		}
	}
}

type answer struct {
	Events      []json.RawMessage
	EventsAfter []json.RawMessage `json:"events_after"`
	Requests    []json.RawMessage
	Result      json.RawMessage
	Error       json.RawMessage
	Stderr      string
	Exit        *int
	Hang        bool
}

var fakeDefaults = map[string]string{
	"connect":                `{"ok":true,"protocolVersion":3,"version":"1.0.112"}`,
	"auth.getStatus":         `{"isAuthenticated":true,"authType":"user","login":"someone"}`,
	"session.create":         `{"sessionId":"$SID"}`,
	"session.options.update": `{"success":true}`,
	"session.detach":         `{"success":true}`,
	"session.delete":         `{"success":true}`,
	"runtime.shutdown":       `{}`,
}

func (l *launch) copilot(in *bufio.Reader, answers map[string][]answer) {
	send := func(body, session string) {
		body = strings.ReplaceAll(body, "$SID", session)
		_, _ = fmt.Printf("Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	for {
		body, err := readFrame(in)
		if err != nil {
			return
		}
		l.Frames = append(l.Frames, string(body))
		l.save()
		var m struct {
			ID     json.RawMessage
			Method string
			Params struct{ SessionID string }
		}
		if err := json.Unmarshal(body, &m); err != nil {
			panic(err)
		}
		if m.Method == "" || m.ID == nil {
			continue
		}
		session := m.Params.SessionID
		a := answer{Error: json.RawMessage(`{"code":-32601,"message":"Unhandled method ` + m.Method + `"}`)}
		if d, ok := fakeDefaults[m.Method]; ok {
			a = answer{Result: json.RawMessage(d)}
		}
		if q := answers[m.Method]; len(q) > 0 {
			a = q[0]
			if len(q) > 1 {
				answers[m.Method] = q[1:]
			}
		}
		_, _ = os.Stderr.WriteString(a.Stderr)
		for _, r := range a.Requests {
			send(string(r), session)
		}
		event := func(e json.RawMessage) {
			send(`{"jsonrpc":"2.0","method":"session.event","params":{"sessionId":"$SID","event":`+string(e)+`}}`, session)
		}
		for _, e := range a.Events {
			event(e)
		}
		if a.Exit != nil {
			os.Exit(*a.Exit)
		}
		if a.Hang {
			continue
		}
		reply := `"result":` + string(a.Result)
		if a.Error != nil {
			reply = `"error":` + string(a.Error)
		}
		send(`{"jsonrpc":"2.0","id":`+string(m.ID)+`,`+reply+`}`, session)
		for _, e := range a.EventsAfter {
			event(e)
		}
	}
}

// fakes puts the stand-ins on PATH, with a home directory and a temporary directory of their own and nothing
// of the machine's environment. It returns the directory of the launches.
type fakes struct{ dir, home, bin, tmp string }

func newFakes(t *testing.T, scripts string) *fakes {
	t.Helper()
	Shutdown() // a runtime or directory of the test before
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakes{dir: root + "/launches", home: root + "/home", bin: root + "/bin", tmp: root + "/tmp"}
	for _, d := range []string{f.dir, f.home + "/.copilot", f.bin, f.tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range fakePrograms {
		if err := os.Symlink(self, filepath.Join(f.bin, p)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(f.home+"/.copilot/config.json", `{"lastLoggedInUser":"someone"}`)
	write(f.home+"/.copilot/hooks.json", `{}`)
	write(f.dir+"/scripts.json", scripts)
	old := os.Environ()
	os.Clearenv()
	for _, kv := range []string{"PATH=" + f.bin, "HOME=" + f.home, "TMPDIR=" + f.tmp, "FAKE_DIR=" + f.dir,
		"COPILOT_CLI_PATH=" + f.bin + "/copilot-runtime", "ANTHROPIC_API_KEY=ambient-anthropic-key", "OPENAI_API_KEY=ambient-openai-key",
		"CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "CLAUDE_CODE_EFFORT_LEVEL=max", "CLAUDE_AGENT_SDK_DERIVED_CLIENT_APP=outer/1"} {
		k, v, _ := strings.Cut(kv, "=")
		_ = os.Setenv(k, v)
	}
	t.Cleanup(func() {
		Shutdown()
		os.Clearenv()
		for _, kv := range old {
			k, v, _ := strings.Cut(kv, "=")
			_ = os.Setenv(k, v)
		}
	})
	return f
}

func (f *fakes) launches(t *testing.T) []launch {
	t.Helper()
	var out []launch
	for n := 0; ; n++ {
		b, err := os.ReadFile(filepath.Join(f.dir, fmt.Sprintf("launch-%d.json", n)))
		if errors.Is(err, os.ErrNotExist) {
			return out
		}
		var l launch
		if err == nil {
			err = json.Unmarshal(b, &l)
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
}

// changes are the variables a program got that the server does not have, and those it did not get.
func (l *launch) changes() (set map[string]string, unset []string) {
	set = map[string]string{}
	for _, kv := range l.Env {
		k, v, _ := strings.Cut(kv, "=")
		if own, ok := os.LookupEnv(k); (!ok || own != v) && k != "__CF_USER_TEXT_ENCODING" {
			set[k] = v
		}
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(l.Env, func(e string) bool { return strings.HasPrefix(e, k+"=") }) {
			unset = append(unset, k)
		}
	}
	slices.Sort(unset)
	return set, unset
}
