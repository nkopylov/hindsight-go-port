package agentcli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func ask(ctx context.Context, p provider, text string) (string, error) {
	res, err := p.Call(ctx, llm.CallParams{Messages: []llm.Message{{Role: "user", Content: text}}, Scope: "test"})
	s, _ := res.Content.(string)
	return s, err
}

func mustBuild(t *testing.T, name string, o Options) provider {
	t.Helper()
	if o.Timeout == 0 {
		o.Timeout = 60
	}
	p, err := build(name, o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("never happened: " + what)
}

func dead(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

// test_claude_code_llm_error_result.py::test_limit_reset_at.
func TestLimitResetAt(t *testing.T) {
	now := time.Date(2026, 10, 3, 22, 41, 0, 0, time.UTC)
	at := func(m time.Month, d, h, min int) time.Time { return time.Date(2026, m, d, h, min, 0, 0, time.UTC) }
	for text, want := range map[string]time.Time{
		"You've hit your session limit · resets 12:20am (UTC)":            at(10, 4, 0, 20),
		"You've hit your limit · resets 11pm (UTC)":                       at(10, 3, 23, 0),
		"You've hit your weekly limit · resets Oct 9, 5pm (Europe/Rome)":  at(10, 9, 15, 0),
		"weekly LIMIT, RESETS oct 9 at 5:05PM ( Europe/Rome )":            at(10, 9, 15, 5),
		"You've hit your weekly limit · resets Jan 2, 5am (UTC)":          time.Date(2027, 1, 2, 5, 0, 0, 0, time.UTC),
		"You've hit your limit · resets 11pm (Nowhere/Zone)":              {},
		"You've hit your limit · resets 11:75pm (UTC)":                    {},
		"You've hit your limit · resets Feb 30, 5pm (UTC)":                {},
		"You've hit your limit · resets Foo 3, 5pm (UTC)":                 {},
		"Model overloaded, resets soon":                                   {},
		"You've hit your limit · resets 11pm (Local)":                     {},
		"limit of 5 requests; resets at midnight":                         {},
		"You've hit your weekly limit · resets Oct 3, 10:41pm (UTC)":      time.Date(2027, 10, 3, 22, 41, 0, 0, time.UTC),
		"You've hit your limit · resets 12pm (America/New_York) and more": at(10, 4, 16, 0),
	} {
		got, ok := limitResetAt(text, now)
		if ok == want.IsZero() || !got.Equal(want) && ok {
			t.Errorf("%s: %v %v, want %v", text, got, ok, want)
		}
	}
}

func TestMissingPrograms(t *testing.T) {
	f := newFakes(t, `[[]]`)
	_ = os.Setenv("PATH", f.tmp)
	if _, err := build("cursor", Options{}); err == nil || err.Error() != cursorMissing {
		t.Errorf("cursor: %v", err)
	}
	if _, err := build("antigravity", Options{}); err == nil || err.Error() != agyMissing {
		t.Errorf("antigravity: %v", err)
	}
	if _, err := os.Stat("/usr/local/bin/claude"); err != nil {
		if _, err := ask(context.Background(), mustBuild(t, "claude-code", Options{}), "x"); err == nil || err.Error() != claudeMissing ||
			llm.PyClassOf(err) != "CLINotFoundError" {
			t.Errorf("claude-code: %v", err)
		}
	}
	_ = os.Setenv("COPILOT_CLI_PATH", "/nowhere/copilot")
	if _, err := ask(context.Background(), mustBuild(t, "github-copilot", Options{}), "x"); err == nil ||
		err.Error() != "GitHub Copilot rejected the request configuration: Copilot CLI not found at /nowhere/copilot" &&
			err.Error() != "Copilot CLI not found at /nowhere/copilot" {
		t.Errorf("github-copilot: %v", err)
	}
}

func TestCursorAlsoKnowsAgent(t *testing.T) {
	f := newFakes(t, `[[]]`)
	if err := os.Rename(f.bin+"/cursor-agent", f.bin+"/agent"); err != nil {
		t.Fatal(err)
	}
	if c, err := NewCursor(Options{}); err != nil || filepath.Base(c.binary) != "agent" {
		t.Errorf("%v %v", c, err)
	}
}

func TestClaudeSettingsMustBeAFile(t *testing.T) {
	f := newFakes(t, `[[]]`)
	_, err := NewClaude(Options{Settings: "~/typo.json"})
	if want := "HINDSIGHT_API_LLM_CLAUDE_CODE_SETTINGS points at " + f.home + "/typo.json, which is not a file."; err == nil || err.Error() != want {
		t.Errorf("%v, want %s", err, want)
	}
}

func TestCopilotLogin(t *testing.T) {
	f := newFakes(t, `[{"answers":{}}]`)
	if err := os.Remove(f.home + "/.copilot/config.json"); err != nil {
		t.Fatal(err)
	}
	_, err := NewCopilot(Options{})
	var un *llm.UnavailableError
	if want := "GitHub Copilot account metadata was not found at " + f.home + "/.copilot/config.json. Start Copilot CLI and sign in, " +
		"or set COPILOT_GITHUB_TOKEN, GH_TOKEN, or GITHUB_TOKEN."; !errors.As(err, &un) || err.Error() != want {
		t.Errorf("%v, want %s", err, want)
	}
	_ = os.Setenv("GH_TOKEN", "invented-token")
	if _, err := mustBuild(t, "github-copilot", Options{}).(*Copilot).runtime.started(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l := f.launches(t); len(l) != 1 || len(l[0].Files) != 0 {
		t.Errorf("launches %+v, want one with an empty home", l)
	}
}

// stuck is a script that leaves a process behind and hangs, after the handshake of a claude.
const stuck = `[["read_line", {"write": "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$REQ\"}}\n"},
	{"child": true}, {"sleep": 60}]]`

func TestCancelledCallLeavesNoProcess(t *testing.T) {
	for name, scripts := range map[string]string{"cursor": stuck, "antigravity": stuck, "claude-code": stuck,
		"github-copilot": `[{"answers":{"session.sendAndWait":[{"hang":true}]}}]`} {
		t.Run(name, func(t *testing.T) {
			f := newFakes(t, scripts)
			p := mustBuild(t, name, Options{})
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { _, err := ask(ctx, p, "x"); done <- err }()
			var pids []int
			eventually(t, "the program works", func() bool {
				l := f.launches(t)
				if len(l) == 0 {
					return false
				}
				pids = []int{l[0].Pid}
				if name == "github-copilot" {
					return len(l[0].Frames) == 5
				}
				child, err := strconv.Atoi(l[0].Files["child"])
				pids = append(pids, child)
				return err == nil
			})
			started := clock.MonoNow()
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("error %v", err)
			}
			if d := clock.MonoNow().Sub(started); d > 3*time.Second {
				t.Errorf("the call returned after %v", d)
			}
			for _, pid := range pids {
				eventually(t, fmt.Sprintf("process %d ends", pid), func() bool { return dead(pid) })
			}
		})
	}
}

func TestTimeoutKillsWhatTheProgramStarted(t *testing.T) {
	f := newFakes(t, stuck)
	_, err := ask(context.Background(), mustBuild(t, "cursor", Options{Timeout: 1}), "x")
	if llm.PyClassOf(err) != "TimeoutError" {
		t.Errorf("error %v", err)
	}
	child, err := strconv.Atoi(f.launches(t)[0].Files["child"])
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the child ends", func() bool { return dead(child) })
}

func TestClaudeThatNeverAnswersInitialize(t *testing.T) {
	newFakes(t, `[["read_line", {"sleep": 60}]]`)
	defer func(d time.Duration) { claudeInitializeLeast = d }(claudeInitializeLeast)
	claudeInitializeLeast = time.Second
	if _, err := ask(context.Background(), mustBuild(t, "claude-code", Options{}), "x"); err == nil || err.Error() != "Control request timeout: initialize" {
		t.Errorf("error %v", err)
	}
}

func TestShutdownEndsRunningPrograms(t *testing.T) {
	f := newFakes(t, stuck)
	p := mustBuild(t, "cursor", Options{})
	done := make(chan error, 1)
	go func() { _, err := ask(context.Background(), p, "x"); done <- err }()
	eventually(t, "the program works", func() bool { l := f.launches(t); return len(l) > 0 && l[0].Files["child"] != "" })
	Shutdown()
	if err := <-done; err == nil || !strings.HasPrefix(err.Error(), "cursor-agent exited with -9") {
		t.Errorf("error %v", err)
	}
}

// Each answer must reach the call that asked, and the calls of one process share a runtime.
func TestParallelCalls(t *testing.T) {
	result := `{"write": "{\"type\":\"result\",\"result\":\"ok\"}\n"}`
	for name, scripts := range map[string]string{
		"cursor": `[["read_all", {"sleep": 0.3}, ` + result + `]]`,
		"github-copilot": `[{"answers":{"session.sendAndWait":[{"events":[
			{"type":"assistant.message","data":{"content":"$SID","messageId":"m"}}],"result":{"response":null,"aborted":false}}]}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakes(t, scripts)
			answers := make([]string, 12)
			var wg sync.WaitGroup
			for i := range answers {
				p := mustBuild(t, name, Options{})
				wg.Go(func() {
					var err error
					if answers[i], err = ask(context.Background(), p, "question "+strconv.Itoa(i)); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			launches := f.launches(t)
			if name == "cursor" {
				var asked []string
				for _, l := range launches {
					asked = append(asked, l.Stdin)
				}
				slices.Sort(asked)
				if asked = slices.Compact(asked); len(asked) != 12 {
					t.Errorf("asked %q", asked)
				}
				return
			}
			if len(launches) != 1 {
				t.Errorf("%d runtimes", len(launches))
			}
			for i, session := range answers {
				if !slices.ContainsFunc(launches[0].Frames, func(frame string) bool {
					return strings.Contains(frame, session) && strings.HasSuffix(frame, `"prompt":"question `+strconv.Itoa(i)+`"}}`)
				}) {
					t.Errorf("call %d got the answer of session %s", i, session)
				}
			}
		})
	}
}

// A runtime we do not own keeps running, so it has to hear that nobody waits any more.
func TestCancelReachesARuntimeAtAURL(t *testing.T) {
	f := newFakes(t, `[{"answers":{"session.sendAndWait":[{"hang":true}]}}]`)
	p := mustBuild(t, "github-copilot", Options{BaseURL: f.serve(t), Timeout: 1})
	if _, err := ask(context.Background(), p, "x"); llm.PyClassOf(err) != "TimeoutError" {
		t.Errorf("error %v", err)
	}
	eventually(t, "the runtime gets $/cancelRequest", func() bool {
		return strings.Contains(strings.Join(f.launches(t)[0].Frames, ""), `"method":"$/cancelRequest"`)
	})
}

func TestCopilotRuntimeThatDiedIdleIsStartedAgain(t *testing.T) {
	f := newFakes(t, `[{"answers":{"session.sendAndWait":[{"events":[
		{"type":"assistant.message","data":{"content":"hi","messageId":"m"}}],"result":{"response":null,"aborted":false}}]}}]`)
	p := mustBuild(t, "github-copilot", Options{})
	for want := 1; want <= 2; want++ {
		if s, err := ask(context.Background(), p, "x"); s != "hi" || err != nil {
			t.Fatalf("%q %v", s, err)
		}
		l := f.launches(t)
		if len(l) != want {
			t.Fatalf("%d launches, want %d", len(l), want)
		}
		_ = syscall.Kill(l[want-1].Pid, syscall.SIGKILL)
		<-p.(*Copilot).runtime.conn.closed
	}
}

func TestScratchComesBackAfterACleaner(t *testing.T) {
	newFakes(t, `[[]]`)
	first, err := cursorConfig.dir()
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := cursorConfig.dir(); again != first {
		t.Errorf("a second directory %s", again)
	}
	if err := os.Remove(filepath.Join(first, "cli-config.json")); err != nil {
		t.Fatal(err)
	}
	second, err := cursorConfig.dir()
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(second, "cli-config.json")); err != nil || !strings.Contains(string(b), `"Shell(*)"`) {
		t.Errorf("%s %v", b, err)
	}
}

func bundlePackage(t *testing.T, entries map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range entries {
		h := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o640, Size: int64(len(content))}
		if link, ok := strings.CutPrefix(content, "->"); ok {
			h.Typeflag, h.Linkname, h.Size, content = tar.TypeSymlink, link, 0, ""
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCopilotRuntimeDownload(t *testing.T) {
	platform, err := copilotPlatform()
	if err != nil {
		t.Skip(err)
	}
	asset := "github-copilot-1.0.112-" + platform + ".tgz"
	good := map[string]string{
		"package/prebuilds/" + platform + "/copilot-runtime": "wrapper",
		"package/prebuilds/" + platform + "/runtime.node":    "library",
		"package/prebuilds/other-x64/runtime.node":           "other",
		"package/prebuilds/" + platform + "/cli-native.node": "no",
		"package/ripgrep/bin/rg":                             "kept",
		"package/app.js":                                     "no",
		"package/tree-sitter-go.wasm":                        "no",
		"elsewhere/x":                                        "no",
	}
	with := func(name, content string) map[string]string {
		m := map[string]string{name: content}
		for k, v := range good {
			m[k] = v
		}
		return m
	}
	for name, c := range map[string]struct {
		entries map[string]string
		sum     string
		failed  string
	}{
		"good":        {entries: good},
		"wrong sum":   {entries: good, sum: strings.Repeat("0", 64), failed: "Checksum mismatch for " + asset},
		"traversal":   {entries: with("package/../../evil", "x"), failed: "Unsafe runtime package path: package/../../evil"},
		"symlink":     {entries: with("package/link", "->/etc/passwd"), failed: "Unsupported runtime package entry: package/link"},
		"no runtime":  {entries: map[string]string{"package/x": "x"}, failed: "Copilot runtime wrapper and runtime.node must both be non-empty."},
		"not in sums": {entries: good, sum: "-", failed: "SHA256SUMS.txt does not contain " + asset + "."},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakes(t, `[[]]`)
			_ = os.Unsetenv("COPILOT_CLI_PATH")
			pkg := bundlePackage(t, c.entries)
			sum := c.sum
			if sum == "" {
				sum = fmt.Sprintf("%x", sha256.Sum256(pkg))
			}
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.URL.Path)
				switch r.URL.Path {
				case "/dl/v1.0.112/SHA256SUMS.txt":
					_, _ = fmt.Fprintf(w, "%s *%s\n", sum, asset)
				case "/dl/v1.0.112/" + asset:
					_, _ = w.Write(pkg)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			_ = os.Setenv("COPILOT_CLI_DOWNLOAD_BASE_URL", srv.URL+"/dl/")
			_ = os.Setenv("COPILOT_CLI_EXTRACT_DIR", f.tmp+"/cache")
			argv, err := copilotProgram(context.Background())
			dir := f.tmp + "/cache/prebuilds/" + platform
			if c.failed != "" {
				if err == nil || !strings.HasPrefix(err.Error(), c.failed) {
					t.Errorf("error %v, want %s", err, c.failed)
				}
				if left, _ := os.ReadDir(filepath.Dir(dir)); len(left) > 0 {
					t.Errorf("left behind: %v", left)
				}
				return
			}
			if err != nil || !slices.Equal(argv, []string{dir + "/copilot-runtime"}) {
				t.Fatalf("%q %v", argv, err)
			}
			var files []string
			_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
				if !d.IsDir() {
					files = append(files, strings.TrimPrefix(p, dir+"/"))
				}
				return nil
			})
			if want := []string{copilotMarker, "copilot-runtime", "ripgrep/bin/rg", "runtime.node"}; !slices.Equal(files, want) {
				t.Errorf("files %q, want %q", files, want)
			}
			if fi, err := os.Stat(argv[0]); err != nil || fi.Mode().Perm()&0o111 == 0 {
				t.Errorf("wrapper %v %v", fi, err)
			}
			if _, err := copilotProgram(context.Background()); err != nil || len(asked) != 2 {
				t.Errorf("asked %q, %v: the second start must use the cache", asked, err)
			}
		})
	}
}

func TestCopilotWithoutRuntimeOrDownload(t *testing.T) {
	f := newFakes(t, `[[]]`)
	_ = os.Unsetenv("COPILOT_CLI_PATH")
	_ = os.Setenv("COPILOT_SKIP_CLI_DOWNLOAD", "True")
	_ = os.Setenv("COPILOT_CLI_EXTRACT_DIR", f.tmp)
	_, err := NewCopilot(Options{})
	if err == nil || !strings.HasPrefix(err.Error(), "Copilot runtime bundle is not cached in "+f.tmp+"/prebuilds/") ||
		!strings.HasSuffix(err.Error(), " and automatic downloads are disabled.") {
		t.Errorf("error %v", err)
	}
}

func TestCopilotRuntimeAddress(t *testing.T) {
	for url, want := range map[string]string{"8080": "localhost:8080", "http://10.0.0.1:1": "10.0.0.1:1", ":5": "localhost:5", "[::1]:9": "[::1]:9",
		"host": "", "host:x": "", "host:70000": "", "0": "", "HTTPS://h:1": "", "http://h:1/path": ""} {
		if got, err := copilotAddr(url); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q %v, want %q", url, got, err, want)
		}
	}
}
