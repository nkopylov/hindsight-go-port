// Command hsfakellm is the deterministic OpenAI-compatible LLM and embeddings upstream for
// LLM-free harness runs (decision D13): hsreplay --mode record --upstream <its URL>.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
)

func main() {
	port := flag.Int("port", 0, "port on 127.0.0.1 (0 picks a free one)")
	fault := flag.String("fault", "", "fault for every chat request without its own: <mode>[:always|:N|:<ms> for slow] (modes: malformed truncated wrong_schema drifted_keys empty prose context_length slow timeout 429 http<code>)")
	slow := flag.Duration("slow-delay", 2*time.Second, "delay of the slow fault without a param")
	hang := flag.Duration("max-hang", 10*time.Minute, "longest a timeout fault holds a request")
	verbose := flag.Bool("v", false, "log every request kind and fault")
	flag.Parse()
	opts := fakellm.Options{Fault: *fault, SlowDelay: *slow, MaxHang: *hang}
	if *verbose {
		opts.Log = log.Printf
	}
	run, err := fakellm.Start(opts, *port)
	if err != nil {
		log.Fatalf("hsfakellm: %v", err)
	}
	fmt.Printf("hsfakellm listening on %s\n", run.URL)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	if err := run.Close(); err != nil {
		log.Printf("hsfakellm: %v", err)
	}
}
