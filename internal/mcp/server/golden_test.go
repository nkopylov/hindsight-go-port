package server

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/version"
)

const goldenDir = "../../../testdata/mcp"

// sseMessage is the data line of a one-event SSE body.
func sseMessage(t *testing.T, body []byte) []byte {
	t.Helper()
	for line := range strings.SplitSeq(string(body), "\n") {
		if d, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "data: "); ok {
			return []byte(d)
		}
	}
	t.Fatalf("no data line in %q", body)
	return nil
}

// TestWireGolden: initialize and tools/list on the three endpoints, in the captured
// profiles, are the captured JSON-RPC messages byte for byte.
func TestWireGolden(t *testing.T) {
	instructions := "  Всегда сначала recall — then retain.\n"
	enabled := []string{"recall", "retain", "", "search_knowledge_base", "list_banks", "no_such_tool"}
	withKnowledge := append(enabled[:len(enabled):len(enabled)], "search_knowledge_bank", "list_knowledge_banks")
	profiles := []struct {
		dir string
		set func(*Options)
	}{
		{"prod", func(*Options) {}},
		{"prod/instructions", func(o *Options) { o.Catalog.Instructions = &instructions }},
		{"prod/enabled-tools", func(o *Options) { o.Catalog.EnabledTools = &withKnowledge }},
		{"kb-off", func(o *Options) { o.KnowledgeOff = true }},
		{"kb-off/instructions", func(o *Options) { o.KnowledgeOff, o.Catalog.Instructions = true, &instructions }},
		{"kb-off/enabled-tools", func(o *Options) { o.KnowledgeOff, o.Catalog.EnabledTools = true, &enabled }},
	}
	endpoints := map[string]string{"multi": "/mcp/", "single": "/mcp/b1/", "kb": "/mcp/kb/k1/"}
	for _, p := range profiles {
		b := &echoBackend{}
		o := optionsFor("", b, nil)
		o.Version = version.API
		p.set(&o)
		srv := httptest.NewServer(New(o))
		r := &replayer{t: t, base: srv.URL, client: srv.Client()}
		for name, path := range endpoints {
			hs := [][2]string{{"Accept", "application/json, text/event-stream"}, {"Content-Type", "application/json"}}
			init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"golden","version":"0"}}}`
			st, h, body := r.send("POST", path, hs, []byte(init), false)
			if st != 200 {
				t.Fatalf("%s/%s initialize: %d %s", p.dir, name, st, body)
			}
			check(t, filepath.Join(goldenDir, p.dir, name+"-initialize.wire.json"), sseMessage(t, body))
			sid := h.Get("Mcp-Session-Id")
			hs = append(hs, [2]string{"Mcp-Session-Id", sid}, [2]string{"Mcp-Protocol-Version", "2025-06-18"})
			r.send("POST", path, hs, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), false)
			_, _, body = r.send("POST", path, hs, []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), false)
			check(t, filepath.Join(goldenDir, p.dir, name+"-tools-list.wire.json"), sseMessage(t, body))
		}
		srv.Close()
	}
}

func check(t *testing.T, golden string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	want = bytes.TrimRight(want, "\n")
	if !bytes.Equal(got, want) {
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		t.Errorf("%s: differs at byte %d: go %q python %q", golden, i, excerpt(got, i), excerpt(want, i))
	}
}

func excerpt(b []byte, i int) string {
	lo, hi := max(0, i-40), min(len(b), i+80)
	return string(b[lo:hi])
}
