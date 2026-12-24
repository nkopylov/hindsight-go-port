// Package fakellm is a deterministic LLM upstream for LLM-free harness runs (D13):
// /v1/chat/completions answers retain fact extraction, consolidation and the startup probe with
// schema-valid JSON built from the request content, /v1/messages answers the same requests made
// through Anthropic's Messages API and /v1/models/{model}:generateContent those made through
// Gemini's, /v1/responses and /model/{model}/converse do so for OpenAI's Responses API and Bedrock's
// Converse, and /v1/embeddings answers with the harness/devstub vectors. The same request always
// gets the same bytes; faults are injected by a [[fake-fault:...]] marker in a message, the
// X-Fake-Fault header or a server-wide default.
package fakellm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// Options configure a Server.
type Options struct {
	Fault     string        // fault spec applied to every chat request without its own
	SlowDelay time.Duration // delay of the slow fault without a param (default 2s)
	MaxHang   time.Duration // longest a timeout fault holds a request (default 10m)
	Log       func(format string, args ...any)
	// RoughUsage reports usage as bytes/4: counting the tokens of a reflect prompt takes longer than the rest of the answer.
	RoughUsage bool
}

// Server is the fake upstream.
type Server struct {
	opts  Options
	def   *Fault
	enc   *tokenizer.Encoding
	mu    sync.Mutex
	seen  map[[32]byte]int
	sleep func(ctx context.Context, d time.Duration) bool
}

// New checks the options and loads the token counter.
func New(o Options) (*Server, error) {
	def, err := ParseFault(o.Fault)
	if err != nil {
		return nil, err
	}
	if o.SlowDelay == 0 {
		o.SlowDelay = 2 * time.Second
	}
	if o.MaxHang == 0 {
		o.MaxHang = 10 * time.Minute
	}
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		return nil, err
	}
	return &Server{opts: o, def: def, enc: enc, seen: map[[32]byte]int{}, sleep: sleepCtx}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *Server) logf(format string, args ...any) {
	if s.opts.Log != nil {
		s.opts.Log(format, args...)
	}
}

// Handler serves /v1/chat/completions, /v1/messages, /v1/responses, {any path}/models/{model}:generateContent,
// /model/{model}/converse and /v1/embeddings (with or without the /v1 prefix).
func (s *Server) Handler() http.Handler {
	return allAPIs(http.HandlerFunc(s.serve))
}

// allAPIs routes every other API to its translation over chat.
func allAPIs(chat http.Handler) http.Handler {
	messages, generate, responses, converse := Messages(chat), Generate(chat), Responses(chat), Converse(chat)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := apiPath(r.URL.Path)
		switch {
		case r.Method == http.MethodPost && path == "/messages":
			messages.ServeHTTP(w, r)
		case r.Method == http.MethodPost && isGenerate(path):
			generate.ServeHTTP(w, r)
		case r.Method == http.MethodPost && path == "/responses":
			responses.ServeHTTP(w, r)
		case r.Method == http.MethodPost && isConverse(path):
			converse.ServeHTTP(w, r)
		default:
			chat.ServeHTTP(w, r)
		}
	})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	path := apiPath(r.URL.Path)
	if r.Method != http.MethodPost || (path != "/chat/completions" && path != "/embeddings") {
		writeError(w, http.StatusNotFound, "fake: no route "+r.Method+" "+r.URL.Path)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if path == "/embeddings" {
		s.embeddings(w, r, body)
		return
	}
	s.chat(w, r, body)
}

func writeJSON(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeError(w http.ResponseWriter, status int, message string) {
	typ, _ := errorBody(status)
	e := pyjson.NewOrderedMap()
	e.Set("message", message)
	e.Set("type", typ)
	e.Set("code", int64(status))
	out := pyjson.NewOrderedMap()
	out.Set("error", e)
	b, _ := pyjson.Dumps(out, pyjson.Options{})
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "1")
	}
	writeJSON(w, status, []byte(b))
}

func (s *Server) embeddings(w http.ResponseWriter, r *http.Request, body []byte) {
	if f, err := ParseFault(r.Header.Get(FaultHeader)); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if f != nil && f.status != 0 {
		writeError(w, f.status, faultMessage(f))
		return
	}
	out, err := embeddingsAnswer(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func faultMessage(f *Fault) string {
	if f.mode == FaultContextLength {
		return contextLengthMessage
	}
	_, msg := errorBody(f.status)
	return msg
}

// applies decides whether f hits this request and counts identical requests for count faults.
func (s *Server) applies(f *Fault, req *chatRequest, key [32]byte) bool {
	if f.mode == FaultSlow {
		return true
	}
	if f.count > 0 {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.seen[key]++
		return s.seen[key] <= f.count
	}
	return f.always || !req.reask()
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request, body []byte) {
	var req chatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "fake: "+err.Error())
		return
	}
	f, err := ParseFault(r.Header.Get(FaultHeader))
	if err == nil && f == nil {
		f, err = markerFault(&req)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if f == nil {
		f = s.def
	}
	key := sha256.Sum256(body)
	k, content := s.answer(&req)
	finish := "stop"
	if f != nil && s.applies(f, &req, key) {
		s.logf("chat %s fault=%s", k, f.mode)
		switch {
		case f.mode == FaultSlow:
			d := f.delay
			if d == 0 {
				d = s.opts.SlowDelay
			}
			if !s.sleep(r.Context(), d) {
				return
			}
		case f.mode == FaultTimeout:
			s.sleep(r.Context(), s.opts.MaxHang)
			if r.Context().Err() == nil {
				writeError(w, http.StatusGatewayTimeout, "fake: timeout fault")
			}
			return
		case f.status != 0:
			writeError(w, f.status, faultMessage(f))
			return
		default:
			content, finish = breakContent(f.mode, content)
		}
	} else {
		s.logf("chat %s", k)
	}
	writeJSON(w, http.StatusOK, s.completion(&req, key, content, finish))
}

// answer is the normal content for req and the kind it was recognised as.
func (s *Server) answer(req *chatRequest) (kind, string) {
	k, sch := classify(req)
	var v any
	switch k {
	case kindExtract:
		v = extractAnswer(req, sch)
	case kindConsolidate:
		v = consolidateAnswer(req, sch)
	case kindDedup:
		v = dedupAnswer(req, sch)
	case kindSplit, kindRelate:
		v = scanAnswer(req, k)
	case kindSchema:
		v = sch.minimal(0)
	case kindJSON:
		return k, "{}"
	default:
		return k, "ok"
	}
	out, err := pyjson.Dumps(v, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		return k, "{}"
	}
	return k, out
}

func (s *Server) completion(req *chatRequest, key [32]byte, content, finish string) []byte {
	count := s.enc.Count
	if s.opts.RoughUsage {
		count = func(text string) int { return len(text) / 4 }
	}
	prompt := 0
	for _, m := range req.Messages {
		prompt += count(m.text())
	}
	completion := count(content)
	msg := pyjson.NewOrderedMap()
	msg.Set("role", "assistant")
	msg.Set("content", content)
	msg.Set("refusal", nil)
	choice := pyjson.NewOrderedMap()
	choice.Set("index", int64(0))
	choice.Set("message", msg)
	choice.Set("finish_reason", finish)
	choice.Set("logprobs", nil)
	usage := pyjson.NewOrderedMap()
	usage.Set("prompt_tokens", int64(prompt))
	usage.Set("completion_tokens", int64(completion))
	usage.Set("total_tokens", int64(prompt+completion))
	usage.Set("cost", int64(0))
	out := pyjson.NewOrderedMap()
	out.Set("id", "chatcmpl-fake-"+hex.EncodeToString(key[:12]))
	out.Set("object", "chat.completion")
	out.Set("created", int64(0))
	out.Set("model", req.Model)
	out.Set("choices", []any{choice})
	out.Set("usage", usage)
	b, _ := pyjson.Dumps(out, pyjson.Options{})
	return []byte(b)
}

// Running is a Server listening on loopback.
type Running struct {
	URL string // base URL ending in /v1
	srv *http.Server
}

// Start serves a new Server on 127.0.0.1 (port 0 picks a free one).
func Start(o Options, port int) (*Running, error) {
	s, err := New(o)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logf("serve: %v", err)
		}
	}()
	return &Running{URL: "http://" + ln.Addr().String() + "/v1", srv: srv}, nil
}

// Close stops the server.
func (r *Running) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return r.srv.Shutdown(ctx)
}

// apiPath is the request path without its trailing "/" and its "/v1beta" (Gemini) or "/v1" prefix.
func apiPath(p string) string {
	p = strings.TrimRight(p, "/")
	if rest, ok := strings.CutPrefix(p, "/v1beta"); ok {
		return rest
	}
	return strings.TrimPrefix(p, "/v1")
}
