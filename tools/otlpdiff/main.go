// Command otlpdiff runs one workload against the Python server and the port with tracing on, collects the spans of
// both and compares the trees, ids and times left out:
//
//	go run ./tools/otlpdiff -out runs/otlpdiff
//
// It starts the collector, the fake LLM and, through `hsrun pair`, both servers, each with its own Postgres.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/harness/otlprecv"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "otlpdiff:", err)
		os.Exit(1)
	}
}

func run() error {
	out := flag.String("out", "runs/otlpdiff", "output directory: python.txt and go.txt, the span trees")
	drive := flag.Bool("drive", false, "run the workload against $HS_PY_URL and $HS_GO_URL (used by the tool itself)")
	stateful := flag.Bool("stateful", false, "keep MCP sessions")
	flag.Parse()
	if *drive {
		return errors.Join(workload("python", os.Getenv("HS_PY_URL")), workload("go", os.Getenv("HS_GO_URL")))
	}
	llm, err := fakellm.New(fakellm.Options{})
	if err != nil {
		return err
	}
	collector := &otlprecv.Receiver{}
	mux := http.NewServeMux()
	mux.Handle("/otel/v1/traces", collector)
	mux.HandleFunc("/tei/info", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"model_id":"fake-reranker"}`)) })
	mux.HandleFunc("/tei/rerank", rerank)
	mux.Handle("/", routed(llm.WithReflect()))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	base := "http://" + ln.Addr().String()

	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"run", "./cmd/hsrun", "pair", "--profile", "otel"}
	for _, kv := range []string{
		"OTEL_TRACES_ENABLED=true", "OTEL_EXPORTER_OTLP_ENDPOINT=" + base + "/otel", "OTEL_EXPORTER_OTLP_HEADERS=Authorization=Basic Zm9vOmJhcg==,x-team = memory",
		"LLM_PROVIDER=openrouter", "LLM_BASE_URL=" + base + "/v1", "LLM_MODEL=fake-model", "LLM_MAX_RETRIES=1", "LLM_INITIAL_BACKOFF=0.1",
		"ENABLE_RERANKING=true", "RERANKER_PROVIDER=tei", "RERANKER_TEI_URL=" + base + "/tei",
		"MCP_STATELESS=" + strconv.FormatBool(!*stateful), "ENABLE_KB=true", "KB_EMBEDDINGS_PROVIDER=openai", "KB_EMBEDDINGS_API_KEY=dummy", "KB_EMBEDDINGS_BASE_URL=" + base + "/v1",
		"KB_EMBEDDINGS_MODEL=fake-embedder",
	} {
		args = append(args, "--set", "HINDSIGHT_API_"+kv)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	cmd := exec.Command("go", append(args, "--out", filepath.Join(*out, "pair"), "--", self, "-drive")...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	spans, err := collector.Spans()
	if err != nil {
		return err
	}
	bySide := map[string][]otlprecv.Span{}
	for _, s := range spans {
		side, _ := s.Resource["telemetry.sdk.language"].(string)
		bySide[side] = append(bySide[side], s)
	}
	var texts []string
	for _, side := range []string{"python", "go"} {
		text := render(bySide[side])
		texts = append(texts, text)
		if err := os.WriteFile(filepath.Join(*out, side+".txt"), []byte(text), 0o644); err != nil {
			return err
		}
		fmt.Printf("otlpdiff: %s: %d spans\n", side, len(bySide[side]))
	}
	for _, r := range collector.Requests() {
		if r.Header.Get("Authorization") != "Basic Zm9vOmJhcg==" || r.Header.Get("X-Team") != "memory" ||
			r.Header.Get("Content-Type") != "application/x-protobuf" {
			return fmt.Errorf("an export came with the headers %v", r.Header)
		}
	}
	if texts[0] != texts[1] {
		diff := exec.Command("diff", "-u", filepath.Join(*out, "python.txt"), filepath.Join(*out, "go.txt"))
		diff.Stdout = os.Stdout
		_ = diff.Run()
		return errors.New("the span trees differ")
	}
	fmt.Println("otlpdiff: the span trees are equal")
	return nil
}

// routed names the upstream in chat completions, as OpenRouter does.
func routed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		if strings.HasSuffix(r.URL.Path, "/chat/completions") && rec.Code == http.StatusOK {
			body = bytes.Replace(body, []byte("{"), []byte(`{"provider":"FakeHost",`), 1)
		}
		w.Header().Set("Content-Type", rec.Header().Get("Content-Type"))
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
	})
}

func rerank(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Texts []string `json:"texts"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	type score struct {
		Index int     `json:"index"`
		Score float64 `json:"score"`
	}
	scores := []score{}
	for i, t := range req.Texts {
		scores = append(scores, score{i, float64(len(t)%97) / 100})
	}
	_ = json.NewEncoder(w).Encode(scores)
}
