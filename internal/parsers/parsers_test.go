package parsers

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func load(t *testing.T, env ...string) *config.StaticConfig {
	t.Helper()
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	return &cfg.Static
}

func wantError(t *testing.T, err error, class string, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("error %q lacks %q", err, p)
		}
	}
	if got := pyerrors.IsInstance(err, "UnsupportedFileTypeError"); got != (class == "UnsupportedFileTypeError") {
		t.Errorf("unsupported file type = %v for %v, want class %s", got, err, class)
	}
}

func TestRegisteredParsers(t *testing.T) {
	for _, c := range []struct {
		env  []string
		want []string
	}{
		{nil, []string{"markitdown"}},
		{[]string{"HINDSIGHT_API_FILE_PARSER_IRIS_TOKEN=t"}, []string{"markitdown"}},
		{[]string{"HINDSIGHT_API_FILE_PARSER_IRIS_TOKEN=t", "HINDSIGHT_API_FILE_PARSER_IRIS_ORG_ID=o",
			"HINDSIGHT_API_FILE_PARSER_LLAMA_PARSE_API_KEY=k"}, []string{"markitdown", "iris", "llama_parse"}},
	} {
		r, err := New(load(t, c.env...))
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Names(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: %v, want %v", c.env, got, c.want)
		}
	}
}

type fakeParser struct {
	name, text string
	err        error
	calls      *[]string
}

func (p fakeParser) Name() string { return p.name }

func (p fakeParser) Convert(context.Context, []byte, string) (string, error) {
	*p.calls = append(*p.calls, p.name)
	return p.text, p.err
}

func TestFallbackChain(t *testing.T) {
	var calls []string
	r := &Registry{parsers: []Parser{
		fakeParser{"refuses", "", unsupported("no such type"), &calls},
		fakeParser{"fails", "", runtimeError("down"), &calls},
		fakeParser{"blank", " \n", nil, &calls},
		fakeParser{"works", "text", nil, &calls},
		fakeParser{"unused", "other", nil, &calls},
	}}
	got, _, err := r.Convert(t.Context(), r.Names(), nil, "a.pdf")
	if err != nil || got != "text" {
		t.Fatalf("%q, %v", got, err)
	}
	if want := []string{"refuses", "fails", "blank", "works"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("tried %v, want %v", calls, want)
	}
	_, _, err = r.Convert(t.Context(), []string{"fails", "refuses"}, nil, "a.pdf")
	wantError(t, err, "UnsupportedFileTypeError", "no such type")
	_, _, err = r.Convert(t.Context(), []string{"refuses", "blank"}, nil, "a.pdf")
	wantError(t, err, "RuntimeError", "Parser 'blank' returned no content for 'a.pdf'")
	_, _, err = r.Convert(t.Context(), []string{"iris"}, nil, "a.pdf")
	wantError(t, err, "ValueError", "Parser 'iris' not found. Available: ['refuses', 'fails', 'blank', 'works', 'unused']")
}

func TestMarkitdown(t *testing.T) {
	r, err := New(load(t))
	if err != nil {
		t.Fatal(err)
	}
	convert := func(data, name string) (string, error) {
		text, _, err := r.Convert(t.Context(), []string{"markitdown"}, []byte(data), name)
		return text, err
	}
	if got, err := convert("\ufeff# Zażółć 日本", "a.md"); err != nil || got != "# Zażółć 日本" {
		t.Errorf("%q, %v", got, err)
	}
	_, err = convert("", "a.txt")
	wantError(t, err, "RuntimeError", "Failed to parse 'a.txt': No content extracted from 'a.txt'")
	_, err = convert("\x89PNG", "a.PNG")
	wantError(t, err, "RuntimeError", "Image OCR is not enabled for the markitdown parser.")
	for name, data := range map[string]string{
		"a.doc": "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1" + strings.Repeat("\x00", 600),
		"a.mp3": "ID3\x03\x00\x00\x00\x00\x00\x00\xff\xfb\x90\x00" + strings.Repeat("\x00", 100),
		"a.mp4": "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00" + strings.Repeat("\x00", 100),
		"a.gif": "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff",
	} {
		_, err = convert(data, name)
		wantError(t, err, "RuntimeError", "Failed to parse '"+name+"': ", "not supported", name[1:])
	}
}

func TestImageModel(t *testing.T) {
	const on = "HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_"
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{on + "ENABLED=true"}, "no model is configured"},
		{[]string{on + "ENABLED=true", on + "MODEL=m"}, "no API key is configured"},
		{[]string{on + "ENABLED=true", on + "MODEL=m", on + "API_KEY=k", on + "BASE_URL= "}, "no base URL is configured"},
	} {
		_, err := New(load(t, c.env...))
		wantError(t, err, "", c.want)
	}

	var requests []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if requests = append(requests, body); len(requests) == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k" || r.Header.Get("X-Team") != "ocr" {
			t.Errorf("%s with %v", r.URL.Path, r.Header)
		}
		_, _ = io.WriteString(w, `{"choices": [{"message": {"content": "A red square"}}]}`)
	}))
	defer srv.Close()
	r, err := New(load(t, on+"ENABLED=true", on+"MODEL=m", on+"API_KEY=k", on+"BASE_URL="+srv.URL+"/v1/", on+"PROMPT=read it",
		on+`DEFAULT_HEADERS={"X-Team": "ocr"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.parsers[0].(*markitdownParser).ocr.backoff = time.Millisecond
	got, _, err := r.Convert(t.Context(), []string{"markitdown"}, []byte("\x89PNG\r\n\x1a\n"), "red.png")
	if err != nil || !strings.Contains(got, "A red square") {
		t.Fatalf("%q, %v", got, err)
	}
	want := map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "read it"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,iVBORw0KGgo="}},
	}}}}
	if len(requests) != 2 || !reflect.DeepEqual(requests[1], want) {
		t.Errorf("requests %v, want the second to be %v", requests, want)
	}
}

type reply struct {
	status int
	body   string
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != remote.UserAgent {
			t.Errorf("%s %s: User-Agent %q", r.Method, r.URL, r.Header.Get("User-Agent"))
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func quick(h *hosted, base string, timeout time.Duration) {
	h.base, h.poll, h.timeout = base, time.Millisecond, timeout
}

func TestIris(t *testing.T) {
	const signature = "X-Amz-Signature=a%2Fb%3D&x=1"
	for name, c := range map[string]struct {
		statuses []string
		refuse   map[string]int
		timeout  time.Duration
		want     string
		class    string
		errs     []string
	}{
		"ready after a poll": {statuses: []string{`{"ready": false}`, `{"ready": true, "data": {"success": true, "text": "Hello"}}`}, timeout: time.Minute, want: "Hello"},
		"failed":             {statuses: []string{`{"ready": true, "data": {"success": false, "error": "corrupt"}}`}, timeout: time.Minute, errs: []string{"Iris extraction failed for 'doc.pdf': corrupt"}},
		"empty":              {statuses: []string{`{"ready": true, "data": {"success": true, "text": ""}}`}, timeout: time.Minute, errs: []string{"No content extracted from 'doc.pdf'"}},
		"timed out":          {statuses: []string{`{"ready": false}`}, errs: []string{"Iris extraction timed out after 0.0s for 'doc.pdf'"}},
		"refused file":       {refuse: map[string]int{"/files": 415}, class: "UnsupportedFileTypeError", errs: []string{"Iris API error during file upload init for 'doc.pdf': 415", "refused at /files"}},
		"server down":        {refuse: map[string]int{"/extraction": 503}, errs: []string{"start extraction", "503"}},
	} {
		t.Run(name, func(t *testing.T) {
			var polls int
			var base string
			base = serve(t, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				for suffix, status := range c.refuse {
					if strings.HasSuffix(r.URL.Path, suffix) {
						http.Error(w, "refused at "+suffix, status)
						return
					}
				}
				auth := r.Header.Get("Authorization")
				switch r.Method + " " + r.URL.Path {
				case "POST /org/org-1/files":
					if auth != "Bearer tok" || string(body) != `{"contentType":"application/pdf","name":"doc.pdf"}` {
						t.Errorf("%s: %s", auth, body)
					}
					_, _ = io.WriteString(w, `{"fileId": "file-1", "uploadUrl": "`+base+`/presigned?`+signature+`"}`)
				case "PUT /presigned":
					if auth != "" || r.URL.RawQuery != signature || string(body) != "%PDF-bytes" || r.Header.Get("Content-Type") != "application/pdf" {
						t.Errorf("upload %q %q %q %v", auth, r.URL.RawQuery, body, r.Header)
					}
				case "POST /org/org-1/extraction":
					if string(body) != `{"fileId":"file-1"}` {
						t.Errorf("%s", body)
					}
					_, _ = io.WriteString(w, `{"extractionId": "ext-1"}`)
				case "GET /org/org-1/extraction/ext-1":
					_, _ = io.WriteString(w, c.statuses[min(polls, len(c.statuses)-1)])
					polls++
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
			})
			p := newIris("tok", "org-1")
			quick(&p.hosted, base, c.timeout)
			got, err := p.Convert(t.Context(), []byte("%PDF-bytes"), "doc.pdf")
			if c.errs != nil {
				wantError(t, err, c.class, c.errs...)
				return
			}
			if err != nil || got != c.want || polls != len(c.statuses) {
				t.Errorf("%q, %v after %d polls", got, err, polls)
			}
		})
	}
}

func TestLlamaParse(t *testing.T) {
	const completed = `{"job": {"status": "COMPLETED"}}`
	accepted := reply{200, `{"id": "job-1", "status": "PENDING"}`}
	for name, c := range map[string]struct {
		upload  reply
		gets    []string
		timeout time.Duration
		want    string
		class   string
		errs    []string
	}{
		"parsed":       {upload: accepted, gets: []string{`{"job": {"status": "PENDING"}}`, `{"job": {"status": "RUNNING"}}`, completed, `{"markdown_full": "# Hello"}`}, timeout: time.Minute, want: "# Hello"},
		"empty":        {upload: accepted, gets: []string{completed, `{"markdown_full": null}`}, timeout: time.Minute, errs: []string{"No content extracted from 'my \"doc\".pdf'"}},
		"failed":       {upload: accepted, gets: []string{`{"job": {"status": "FAILED", "error_message": "PARSE_FAILED"}}`}, timeout: time.Minute, errs: []string{"LlamaParse job failed", "PARSE_FAILED"}},
		"cancelled":    {upload: accepted, gets: []string{`{"job": {"status": "CANCELLED", "error_message": null}}`}, timeout: time.Minute, errs: []string{"cancelled"}},
		"timed out":    {upload: accepted, gets: []string{`{"job": {"status": "PENDING"}}`}, errs: []string{"LlamaParse job timed out after 0.0s"}},
		"bad request":  {upload: reply{400, "bad"}, class: "UnsupportedFileTypeError", errs: []string{"during upload", "bad"}},
		"media type":   {upload: reply{415, "bad"}, class: "UnsupportedFileTypeError", errs: []string{"415"}},
		"unprocessed":  {upload: reply{422, "bad"}, class: "UnsupportedFileTypeError", errs: []string{"422"}},
		"unauthorized": {upload: reply{401, "no key"}, errs: []string{"no key"}},
		"rate limited": {upload: reply{429, "slow down"}, errs: []string{"slow down"}},
	} {
		t.Run(name, func(t *testing.T) {
			var gets []string
			base := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer key" {
					t.Errorf("Authorization %q", r.Header.Get("Authorization"))
				}
				if r.Method == http.MethodGet {
					gets = append(gets, r.URL.String())
					_, _ = io.WriteString(w, c.gets[min(len(gets), len(c.gets))-1])
					return
				}
				_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err != nil {
					t.Error(err)
				}
				form, err := multipart.NewReader(r.Body, params["boundary"]).ReadForm(1 << 20)
				if err != nil {
					t.Error(err)
					return
				}
				file := form.File["file"][0]
				if r.URL.Path != "/upload" || file.Header.Get("Content-Type") != "application/pdf" || file.Size != 8 ||
					form.Value["configuration"][0] != `{"tier": "cost_effective", "version": "latest"}` {
					t.Errorf("%s with %v and %v", r.URL.Path, file.Header, form.Value)
				}
				w.WriteHeader(c.upload.status)
				_, _ = io.WriteString(w, c.upload.body)
			})
			p := newLlamaParse("key")
			quick(&p.hosted, base, c.timeout)
			got, err := p.Convert(t.Context(), []byte("fake-pdf"), `my "doc".pdf`)
			if c.errs != nil {
				wantError(t, err, c.class, c.errs...)
				return
			}
			if want := []string{"/job-1", "/job-1", "/job-1", "/job-1?expand=markdown_full"}; err != nil || got != c.want || !reflect.DeepEqual(gets, want) {
				t.Errorf("%q, %v with %v", got, err, gets)
			}
		})
	}
}
