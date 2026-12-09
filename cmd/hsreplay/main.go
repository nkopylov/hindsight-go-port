// Command hsreplay is the record/replay proxy for LLM chat and embeddings traffic (research note 14 §7).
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
	"path/filepath"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "verify" {
		os.Exit(verifyCmd(os.Args[2:]))
	}
	listen := flag.String("listen", "127.0.0.1:0", "listen address")
	root := flag.String("root", "recordings", "fixture root")
	corpus := flag.String("corpus", "", "corpus directory under the root (e.g. synthetic, private/family)")
	mode := flag.String("mode", "replay", "record | replay | replay-or-record")
	upstream := flag.String("upstream", "https://openrouter.ai/api/v1", "OpenAI-compatible upstream base URL for record modes (OpenRouter, or harness/devstub for embeddings)")
	keyEnv := flag.String("upstream-key-env", "OPENROUTER_API_KEY", "env var holding the upstream API key")
	runDir := flag.String("run-dir", "", "directory for this run's session.jsonl and misses.jsonl")
	delay := flag.Duration("llm-reply-delay", 0, "chat answers leave no earlier than arrival + this (e.g. 150ms)")
	order := flag.String("reply-order", "", "reverse | perm:<seed>: release concurrent chat answers in this order")
	window := flag.Duration("reply-window", 200*time.Millisecond, "with --reply-order: a window of concurrent requests closes after this long without a new one")
	gap := flag.Duration("reply-gap", 50*time.Millisecond, "with --reply-order: pause between two released answers")
	chat := flag.String("chat", "allow", "allow | deny (every chat request is a 403 chat_denied miss)")
	budgetUSD := flag.Float64("budget-usd", 0, "record modes: refuse upstream calls (HTTP 402) once the ledger total reaches this many USD; required unless the upstream is loopback")
	ledger := flag.String("budget-ledger", replay.DefaultLedgerPath(), "spend ledger shared by all paid runs")
	budgetRun := flag.String("budget-run", "", "run label in the ledger (default: hsreplay/<corpus>[/<run-dir name>])")
	faultsFile := flag.String("faults", "", "faults.yaml: fault and barrier rules every session starts with (POST /_ctl/faults replaces them)")
	flag.Parse()
	if *corpus == "" {
		log.Fatal("hsreplay: --corpus is required")
	}
	m, err := replay.ParseMode(*mode)
	if err != nil {
		log.Fatalf("hsreplay: %v", err)
	}
	ro, err := replay.ParseReplyOrder(*order)
	if err != nil {
		log.Fatalf("hsreplay: %v", err)
	}
	ro.Window, ro.Gap = *window, *gap
	if *chat != "allow" && *chat != "deny" {
		log.Fatalf("hsreplay: --chat must be allow or deny, got %q", *chat)
	}
	opts := replay.Options{Store: replay.Store{Root: *root, Corpus: *corpus}, Mode: m, RunDir: *runDir,
		ReplyDelay: *delay, ReplyOrder: ro, DenyChat: *chat == "deny"}
	if *faultsFile != "" {
		data, err := os.ReadFile(*faultsFile)
		if err != nil {
			log.Fatalf("hsreplay: %v", err)
		}
		if opts.Faults, err = replay.ParseFaults(data); err != nil {
			log.Fatalf("hsreplay: %s: %v", *faultsFile, err)
		}
	}
	if m != replay.ModeReplay {
		opts.Upstream = &replay.HTTPUpstream{
			BaseURL:     *upstream,
			APIKey:      os.Getenv(*keyEnv),
			Client:      &http.Client{Timeout: 20 * time.Minute},
			MaxAttempts: 5,
			Backoff:     2 * time.Second,
		}
		switch {
		case *budgetUSD > 0:
			run := *budgetRun
			if run == "" {
				run = "hsreplay/" + *corpus
				if *runDir != "" {
					run += "/" + filepath.Base(*runDir)
				}
			}
			opts.Upstream = &replay.BudgetUpstream{Inner: opts.Upstream, CapUSD: *budgetUSD,
				Ledger: &replay.Ledger{Path: *ledger}, Run: run}
			log.Printf("hsreplay: spend cap $%.2f, ledger %s, run %s", *budgetUSD, *ledger, run)
		case !replay.IsLoopbackURL(*upstream):
			log.Fatalf("hsreplay: mode %s against %s needs --budget-usd", m, *upstream)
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
