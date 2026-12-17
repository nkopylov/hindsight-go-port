// Command hsfakellm is the deterministic LLM (chat completions, Anthropic Messages and Gemini
// generateContent) and embeddings upstream for LLM-free harness runs (decision D13): hsreplay
// --mode record --upstream <its URL>. With -relay it only translates Messages and generateContent
// requests for another chat upstream.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
)

func main() {
	host := flag.String("host", "127.0.0.1", "address to listen on")
	port := flag.Int("port", 0, "port (0 picks a free one)")
	fault := flag.String("fault", "", "fault for every chat request without its own: <mode>[:always|:N|:<ms> for slow] (modes: malformed truncated wrong_schema drifted_keys empty prose context_length slow timeout 429 http<code>)")
	slow := flag.Duration("slow-delay", 2*time.Second, "delay of the slow fault without a param")
	hang := flag.Duration("max-hang", 10*time.Minute, "longest a timeout fault holds a request")
	verbose := flag.Bool("v", false, "log every request kind and fault")
	holdFile := flag.String("hold-file", "", "while this file exists, chat requests whose body contains -hold-match wait (each held request appends a line to FILE.held)")
	holdMatch := flag.String("hold-match", "", "substring of the chat request body that -hold-file holds")
	relay := flag.String("relay", "", "chat-completions base URL ending in /v1 that answers instead: /v1/messages and /v1/models/{model}:generateContent are translated for it, every other request passed on")
	reflect := flag.Bool("reflect", false, "answer reflect's turns too (mental-model refreshes included): its searches run with the question, its answer lists the memories found")
	flag.Parse()
	if (*holdFile == "") != (*holdMatch == "") {
		log.Fatal("hsfakellm: -hold-file and -hold-match go together")
	}
	opts := fakellm.Options{Fault: *fault, SlowDelay: *slow, MaxHang: *hang}
	if *verbose {
		opts.Log = log.Printf
	}
	s, err := fakellm.New(opts)
	if err != nil {
		log.Fatalf("hsfakellm: %v", err)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(*host, strconv.Itoa(*port)))
	if err != nil {
		log.Fatalf("hsfakellm: %v", err)
	}
	h := s.Handler()
	if *reflect {
		h = s.WithReflect()
	}
	if *relay != "" {
		if h, err = fakellm.Relay(*relay); err != nil {
			log.Fatalf("hsfakellm: -relay: %v", err)
		}
	}
	if *holdFile != "" {
		h = holding(h, *holdFile, *holdMatch)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("hsfakellm: serve: %v", err)
		}
	}()
	fmt.Printf("hsfakellm listening on http://%s/v1\n", ln.Addr())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("hsfakellm: %v", err)
	}
}

// holding wraps next: a chat request whose body contains match waits while file exists, and is
// recorded in file.held when it starts waiting.
func holding(next http.Handler, file, match string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") && !strings.HasSuffix(r.URL.Path, "/messages") &&
			!strings.HasSuffix(r.URL.Path, ":generateContent") {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if _, err := os.Stat(file); err == nil && bytes.Contains(body, []byte(match)) {
			if f, err := os.OpenFile(file+".held", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				_, _ = fmt.Fprintf(f, "%s\n", time.Now().UTC().Format(time.RFC3339Nano))
				_ = f.Close()
			}
			for {
				if _, err := os.Stat(file); err != nil {
					break
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
