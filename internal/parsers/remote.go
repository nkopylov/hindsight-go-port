package parsers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/markitdown"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

const (
	irisURL       = "https://api.vectorize.io/v1"
	llamaParseURL = "https://api.cloud.llamaindex.ai/api/v2/parse"
	// llamaParseConfiguration: v2 wants an explicit tier and version.
	llamaParseConfiguration = `{"tier": "cost_effective", "version": "latest"}`

	connectTimeout = 30 * time.Second
	readTimeout    = 120 * time.Second
)

// hosted is an extraction service polled until a job is done.
type hosted struct {
	service, base, token string
	// rejects tells the statuses that mean the service refuses the file itself.
	rejects       func(status int) bool
	poll, timeout time.Duration
	hc            *http.Client
}

func newHosted(service, base, token string, rejects func(int) bool) hosted {
	tr := remote.Transport(readTimeout)
	tr.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext
	return hosted{service: service, base: base, token: token, rejects: rejects,
		poll: 2 * time.Second, timeout: 300 * time.Second, hc: &http.Client{Transport: tr}}
}

type call struct {
	method, url, contentType string
	body                     []byte
	noAuth                   bool
	step                     string
}

// do sends c and decodes the JSON answer into out, unless out is nil.
func (h *hosted) do(ctx context.Context, filename string, c call, out any) error {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, c.method, c.url, bytes.NewReader(c.body))
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", remote.UserAgent)
	if c.contentType != "" {
		req.Header.Set("Content-Type", c.contentType)
	}
	if !c.noAuth {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	resp, err := h.hc.Do(req)
	if err != nil {
		return remote.TransportErrorFor(req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := remote.ReadBody(resp.Body, readTimeout, cancel)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		body := string(data)
		if body == "" {
			body = "<empty>"
		}
		msg := fmt.Sprintf("%s API error during %s for '%s': %s — %s", h.service, c.step, filename, resp.Status, body)
		if h.rejects(resp.StatusCode) {
			return unsupported(msg)
		}
		return runtimeError("%s", msg)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return runtimeError("%s API: unreadable answer during %s for '%s': %v", h.service, c.step, filename, err)
	}
	return nil
}

// wait calls done until it answers true or an error, at least once.
func (h *hosted) wait(ctx context.Context, timedOut string, done func() (bool, error)) error {
	deadline := clock.MonoNow().Add(h.timeout)
	for {
		if ok, err := done(); ok || err != nil {
			return err
		}
		if !clock.MonoNow().Before(deadline) {
			return runtimeError("%s", timedOut)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(h.poll):
		}
	}
}

func (h *hosted) seconds() string {
	s, _ := pyfmt.Repr(h.timeout.Seconds())
	return s + "s"
}

func contentType(filename string) string {
	if t := markitdown.GuessType(filename); t != "" {
		return t
	}
	return "application/octet-stream"
}

// iris is the Vectorize Iris extraction service.
type iris struct {
	hosted
	org string
}

func newIris(token, org string) *iris {
	return &iris{org: org, hosted: newHosted("Iris", irisURL, token, func(status int) bool { return status < 500 })}
}

func (p *iris) Name() string { return "iris" }

func (p *iris) Convert(ctx context.Context, data []byte, filename string) (string, error) {
	ct := contentType(filename)
	org := p.base + "/org/" + p.org
	post := func(path, step string, in, out any) error {
		body, err := json.Marshal(in)
		if err != nil {
			return err
		}
		return p.do(ctx, filename, call{method: http.MethodPost, url: org + path, contentType: "application/json", body: body, step: step}, out)
	}
	var up struct{ FileID, UploadURL string }
	if err := post("/files", "file upload init", map[string]string{"name": filename, "contentType": ct}, &up); err != nil {
		return "", err
	}
	if err := p.do(ctx, filename, call{method: http.MethodPut, url: up.UploadURL, contentType: ct, body: data, noAuth: true, step: "file upload"}, nil); err != nil {
		return "", err
	}
	var job struct{ ExtractionID string }
	if err := post("/extraction", "start extraction", map[string]string{"fileId": up.FileID}, &job); err != nil {
		return "", err
	}
	var text string
	err := p.wait(ctx, fmt.Sprintf("Iris extraction timed out after %s for '%s'", p.seconds(), filename), func() (bool, error) {
		var st struct {
			Ready bool
			Data  struct {
				Success bool
				Error   *string
				Text    string
			}
		}
		if err := p.do(ctx, filename, call{method: http.MethodGet, url: org + "/extraction/" + job.ExtractionID, step: "poll extraction status"}, &st); err != nil || !st.Ready {
			return false, err
		}
		if !st.Data.Success {
			reason := "unknown error"
			if st.Data.Error != nil {
				reason = *st.Data.Error
			}
			return false, runtimeError("Iris extraction failed for '%s': %s", filename, reason)
		}
		if text = st.Data.Text; text == "" {
			return false, runtimeError("No content extracted from '%s'", filename)
		}
		return true, nil
	})
	return text, err
}

// llamaParse is LlamaIndex's hosted parsing service.
type llamaParse struct{ hosted }

func newLlamaParse(key string) *llamaParse {
	return &llamaParse{newHosted("LlamaParse", llamaParseURL, key, func(status int) bool {
		return status == http.StatusBadRequest || status == http.StatusUnsupportedMediaType || status == http.StatusUnprocessableEntity
	})}
}

func (p *llamaParse) Name() string { return "llama_parse" }

func (p *llamaParse) Convert(ctx context.Context, data []byte, filename string) (string, error) {
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	quote := strings.NewReplacer("\\", "\\\\", `"`, "%22", "\r", "%0D", "\n", "%0A")
	part, err := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="` + quote.Replace(filename) + `"`},
		"Content-Type":        {contentType(filename)},
	})
	if err == nil {
		_, err = io.Copy(part, bytes.NewReader(data))
	}
	if err == nil {
		err = w.WriteField("configuration", llamaParseConfiguration)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		return "", err
	}
	var job struct{ ID string }
	if err := p.do(ctx, filename, call{method: http.MethodPost, url: p.base + "/upload", contentType: w.FormDataContentType(), body: form.Bytes(), step: "upload"}, &job); err != nil {
		return "", err
	}
	type result struct {
		Job struct {
			Status       string
			ErrorMessage string `json:"error_message"`
		}
		Markdown string `json:"markdown_full"`
	}
	err = p.wait(ctx, fmt.Sprintf("LlamaParse job timed out after %s for '%s'", p.seconds(), filename), func() (bool, error) {
		var st result
		if err := p.do(ctx, filename, call{method: http.MethodGet, url: p.base + "/" + job.ID, step: "poll job status"}, &st); err != nil {
			return false, err
		}
		if s := st.Job.Status; s == "FAILED" || s == "CANCELLED" {
			reason := st.Job.ErrorMessage
			if reason == "" {
				reason = strings.ToLower(s)
			}
			return false, runtimeError("LlamaParse job failed for '%s': %s", filename, reason)
		}
		return st.Job.Status == "COMPLETED", nil
	})
	if err != nil {
		return "", err
	}
	var res result
	if err := p.do(ctx, filename, call{method: http.MethodGet, url: p.base + "/" + job.ID + "?expand=markdown_full", step: "fetch markdown result"}, &res); err != nil {
		return "", err
	}
	if res.Markdown == "" {
		return "", runtimeError("No content extracted from '%s'", filename)
	}
	return res.Markdown, nil
}
