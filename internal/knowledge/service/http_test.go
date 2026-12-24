package service_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
)

const (
	base   = "/v1/default/knowledge-banks"
	schema = "kb_service_it"
)

type api struct {
	*service.Rig
	t *testing.T
	h http.Handler
}

func newAPI(t *testing.T, p *pool.Pool, env ...string) *api {
	t.Helper()
	cfg, err := config.Load(append([]string{"HINDSIGHT_API_LLM_PROVIDER=none", "HINDSIGHT_API_MCP_ENABLED=false"}, env...))
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, apikey.None{Schema: schema}, clock.Real{})
	rig := service.NewRig(e)
	s, err := handlers.New(handlers.Deps{Engine: e, Config: cfg, Metrics: metrics.New(), Started: clock.MonoNow(),
		NewKnowledge: rig.Over})
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.WithMCP(env, s.Handler())
	if err != nil {
		t.Fatal(err)
	}
	return &api{Rig: rig, t: t, h: h}
}

func (a *api) send(req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	a.h.ServeHTTP(w, req)
	return w
}

// do sends a request with a JSON body, or none, and answers the status and the decoded body.
func (a *api) do(method, path, body string) (int, map[string]any) {
	a.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, base+path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := a.send(req)
	return w.Code, a.object(w)
}

func (a *api) object(w *httptest.ResponseRecorder) map[string]any {
	a.t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		a.t.Fatalf("%d %q: %v", w.Code, w.Body, err)
	}
	return out
}

// refused checks for an error whose detail holds text.
func (a *api) refused(method, path, body string, status int, text string) {
	a.t.Helper()
	got, answer := a.do(method, path, body)
	if detail, _ := json.Marshal(answer["detail"]); got != status || !strings.Contains(string(detail), text) {
		a.t.Errorf("%s %s %s: %d %s, want %d %q", method, path, body, got, detail, status, text)
	}
}

type upload struct{ name, contentType, data string }

func (a *api) upload(bankID, request string, files ...upload) (int, map[string]any) {
	a.t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	if request != "" {
		_ = m.WriteField("request", request)
	}
	for _, f := range files {
		h := textproto.MIMEHeader{"Content-Disposition": {`form-data; name="files"; filename="` + f.name + `"`}}
		if f.contentType != "" {
			h.Set("Content-Type", f.contentType)
		}
		p, err := m.CreatePart(h)
		if err != nil {
			a.t.Fatal(err)
		}
		_, _ = io.WriteString(p, f.data)
	}
	_ = m.Close()
	req := httptest.NewRequest(http.MethodPost, base+"/"+bankID+"/files/ingest", &body)
	req.Header.Set("Content-Type", m.FormDataContentType())
	w := a.send(req)
	return w.Code, a.object(w)
}

func TestKnowledgeRoutesAreHiddenWhenTheFlagIsOff(t *testing.T) {
	a := newAPI(t, nil, "HINDSIGHT_API_ENABLE_KB=false")
	for _, r := range [][3]string{{"POST", "", "{}"}, {"GET", "", ""}, {"GET", "/kb", ""}, {"POST", "/kb/search", `{"query":"x"}`}} {
		a.refused(r[0], r[1], r[2], 404, "Not Found")
	}
}

func TestConfigWritesAreRefusedWhenTheBankConfigAPIIsOff(t *testing.T) {
	a := newAPI(t, nil, "HINDSIGHT_API_ENABLE_BANK_CONFIG_API=false")
	a.refused("PATCH", "/kb/config", `{"updates":{"text_passage_tokens":32}}`, 404, "Bank configuration API is disabled")
	a.refused("DELETE", "/kb/config", "", 404, "Bank configuration API is disabled")
}

func TestRequestsRefusedBeforeTheBankIsRead(t *testing.T) {
	a := newAPI(t, nil)
	a.refused("POST", "", `{}`, 422, "bank_id")
	a.refused("GET", "?limit=-1", "", 422, "limit")
	a.refused("PATCH", "/kb/config", `{}`, 422, "updates")
	a.refused("PATCH", "/kb/config", `{"updates":[1]}`, 422, "updates")
	a.refused("GET", "/kb/stats/timeseries?media_type=hologram", "", 422, "media_type")
	a.refused("POST", "/kb/ingest", `{"items":[]}`, 422, "items")
	a.refused("POST", "/kb/ingest", `{"items":[{"text":""}]}`, 422, "text")
	a.refused("GET", "/kb/documents?limit=0", "", 422, "limit")
	a.refused("GET", "/kb/documents/d/passages/x/media", "", 422, "index")
	a.refused("POST", "/kb/search", `{"query":"red","max_tokens":0}`, 422, "max_tokens")
	a.refused("POST", "/kb/search", `{"query":"red","tags_match":"some"}`, 422, "tags_match")
	a.refused("POST", "/kb/search", `{"query_image":"not base64!"}`, 400, "query_image must be base64")
	a.refused("POST", "/kb/search", `{"query_video":"QQ"}`, 400, "query_video must be base64")
	a.refused("GET", "/kb/operations/nope", "", 400, "Invalid operation_id format: nope")

	file := upload{"a.md", "text/markdown", "red"}
	for _, c := range []struct{ request, detail string }{
		{"{not json", "invalid 'request' field: Expecting property name enclosed in double quotes: line 1 column 2 (char 1)"},
		{`{"files":[{"tags":5}]}`, "invalid 'request' field: 1 validation error for KnowledgeIngestFilesOptions\nfiles.0.tags\n" +
			"  Input should be a valid list [type=list_type, input_value=5, input_type=int]\n" +
			"    For further information visit https://errors.pydantic.dev/2.14/v/list_type"},
		{`{"files":[{"document_id":"a"},{"document_id":"b"}]}`, "'request.files' must have one entry per file"},
	} {
		if st, body := a.upload("kb", c.request, file); st != 400 || body["detail"] != c.detail {
			t.Errorf("%s: %d %q", c.request, st, body["detail"])
		}
	}
	if st, _ := a.upload("kb", ""); st != 422 {
		t.Errorf("no files: %d", st)
	}
}
