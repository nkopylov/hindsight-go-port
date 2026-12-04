// Command hsreplay is the record/replay proxy for LLM chat traffic (research note 14 §7).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "listen address")
	root := flag.String("root", "recordings", "fixture root")
	corpus := flag.String("corpus", "", "corpus directory under the root (e.g. synthetic, private/family)")
	mode := flag.String("mode", "replay", "record | replay | replay-or-record")
	upstream := flag.String("upstream", "https://openrouter.ai/api/v1", "OpenAI-compatible upstream base URL for record modes")
	keyEnv := flag.String("upstream-key-env", "OPENROUTER_API_KEY", "env var holding the upstream API key")
	runDir := flag.String("run-dir", "", "directory for this run's session.jsonl")
	flag.Parse()
	if *corpus == "" {
		log.Fatal("hsreplay: --corpus is required")
	}
	m, err := replay.ParseMode(*mode)
	if err != nil {
		log.Fatalf("hsreplay: %v", err)
	}
	opts := replay.Options{Store: replay.Store{Root: *root, Corpus: *corpus}, Mode: m, RunDir: *runDir}
	if m != replay.ModeReplay {
		opts.Upstream = &replay.HTTPUpstream{
			BaseURL:     *upstream,
			APIKey:      os.Getenv(*keyEnv),
			Client:      &http.Client{Timeout: 20 * time.Minute},
			MaxAttempts: 5,
			Backoff:     2 * time.Second,
		}
	}
	p, err := replay.New(opts)
	if err != nil {
		log.Fatalf("hsreplay: %v", err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			log.Printf("hsreplay: %v", err)
		}
	}()

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("hsreplay: %v", err)
	}
	fmt.Printf("hsreplay listening on http://%s mode=%s corpus=%s\n", ln.Addr(), m, *corpus)
	srv := &http.Server{Handler: p.Handler()}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("hsreplay: %v", err)
	}
}
