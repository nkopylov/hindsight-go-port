package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
)

type wireExchange struct {
	file, note string
	path       string
	headers    map[string]string
	body       []byte
	status     string
	data       []byte
}

// readWire splits a P5.0b edge-case file into its exchanges; data is the first SSE data line.
func readWire(t *testing.T, path string) []wireExchange {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []wireExchange
	blocks := strings.Split(string(raw), "\n=== ")
	for i := 1; i+1 < len(blocks); i++ {
		req, resp := blocks[i], blocks[i+1]
		if !strings.HasPrefix(req, "request") || !strings.HasPrefix(resp, "response") {
			continue
		}
		ex := wireExchange{file: filepath.Base(path), headers: map[string]string{}}
		head, body, _ := strings.Cut(req, "\n\n")
		lines := strings.Split(head, "\n")
		_, ex.note, _ = strings.Cut(lines[0], ": ")
		if len(lines) < 2 {
			continue
		}
		f := strings.Fields(lines[1])
		if len(f) < 2 || f[0] != "POST" {
			continue
		}
		ex.path = f[1]
		for _, l := range lines[2:] {
			if k, v, ok := strings.Cut(l, ": "); ok {
				ex.headers[strings.ToLower(k)] = v
			}
		}
		ex.body = []byte(strings.TrimRight(body, "\n"))
		rhead, rbody, _ := strings.Cut(resp, "\n\n")
		rl := strings.Split(rhead, "\n")
		if len(rl) > 1 {
			ex.status = rl[1]
		}
		sc := bufio.NewScanner(strings.NewReader(rbody))
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(strings.TrimRight(sc.Text(), "\r"), "data: "); ok {
				ex.data = []byte(d)
				break
			}
		}
		out = append(out, ex)
	}
	return out
}

// TestWireCorpus replays every tools/call of a ported tool in the prod-freeze edge cases through the
// tool bodies on the capture's echo engine. A call the reference answered with a result must give
// the same text byte for byte and the same structuredContent bytes; a call it refused (isError)
// must be refused.
func TestWireCorpus(t *testing.T) {
	files, _ := filepath.Glob("../../../testdata/mcp/kb-off/edge-cases/*.wire")
	if len(files) == 0 {
		t.Fatal("no edge-case files")
	}
	replayed := map[string]int{}
	for _, f := range files {
		for _, ex := range readWire(t, f) {
			var req struct {
				Method string `json:"method"`
				Params struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				} `json:"params"`
			}
			if json.Unmarshal(ex.body, &req) != nil || req.Method != "tools/call" || !Ported(req.Params.Name) || ex.status != "200" {
				continue
			}
			var resp struct {
				Result *struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
					IsError    bool            `json:"isError"`
					Structured json.RawMessage `json:"structuredContent"`
				} `json:"result"`
			}
			if json.Unmarshal(ex.data, &resp) != nil || resp.Result == nil || len(resp.Result.Content) != 1 {
				continue
			}
			want := resp.Result
			if want.IsError && strings.HasPrefix(want.Content[0].Text, "Unknown tool:") {
				continue
			}
			rest := strings.TrimPrefix(ex.path, "/mcp")
			rest = strings.Trim(rest, "/")
			ep, bank := server.Multi, ex.headers["x-bank-id"]
			if rest != "" {
				if strings.HasPrefix(rest, "kb/") {
					continue
				}
				ep, bank = server.Single, rest
			}
			if bank == "" {
				bank = "default"
			}
			eng := &echoEngine{}
			bank, _ = eng.ResolveBankAlias(context.Background(), nil, bank)
			args := req.Params.Arguments
			if len(bytes.TrimSpace(args)) == 0 || string(args) == "null" {
				args = json.RawMessage("{}")
			}
			c := &server.Call{Endpoint: ep, Bank: bank, Tool: req.Params.Name, CalledAs: req.Params.Name,
				Arguments: args, RC: &engine.RequestContext{}}
			got, err := quiet(eng).Call(context.Background(), c)
			where := ex.file + " " + ex.note
			replayed[req.Params.Name]++
			if want.IsError {
				if err == nil && !got.IsError {
					t.Errorf("%s: reference refused (%q), Go answered %q", where, want.Content[0].Text, got.Text)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: Go refused: %v\nwant %s", where, err, want.Content[0].Text)
				continue
			}
			if got.Text != want.Content[0].Text {
				t.Errorf("%s text\npython %q\ngo     %q", where, want.Content[0].Text, got.Text)
			}
			if string(got.Structured) != string(want.Structured) {
				t.Errorf("%s structuredContent\npython %s\ngo     %s", where, want.Structured, got.Structured)
			}
		}
	}
	total := 0
	for _, n := range replayed {
		total += n
	}
	t.Logf("replayed %d calls: %v", total, replayed)
	if total < 100 {
		t.Errorf("only %d calls replayed", total)
	}
}
