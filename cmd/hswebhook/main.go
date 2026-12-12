// Command hswebhook is the harness webhook receiver (plan P4.2): it listens on a fixed loopback port,
// writes every request it gets to a JSONL file exactly as received, and answers from a programmed
// sequence of replies.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/nkopylov/hindsight-go-port/internal/harness/hswebhook"
)

type replyList []hswebhook.Reply

func (l *replyList) String() string { return fmt.Sprint(*l) }

func (l *replyList) Set(s string) error {
	r, err := hswebhook.ParseReply(s)
	if err != nil {
		return err
	}
	*l = append(*l, r)
	return nil
}

func main() {
	port := flag.Int("port", envPort(), "loopback port (default $HSWEBHOOK_PORT, set by the profile)")
	out := flag.String("out", "-", "JSONL file the requests are appended to; - is stdout")
	var replies replyList
	flag.Var(&replies, "reply", "reply for the next requests, in turn: <status>[x<times>][=<location>] or timeout[x<times>]; "+
		"a reply without x<times> answers every later request; after the list, 200 (e.g. --reply 503x3 --reply 200)")
	flag.Parse()
	if *port <= 0 {
		log.Fatal("hswebhook: --port or HSWEBHOOK_PORT is required")
	}
	w, err := hswebhook.OpenLog(*out)
	if err != nil {
		log.Fatalf("hswebhook: %v", err)
	}
	s, err := hswebhook.Listen("127.0.0.1:"+strconv.Itoa(*port), w, replies)
	if err != nil {
		log.Fatalf("hswebhook: %v", err)
	}
	fmt.Fprintf(os.Stderr, "hswebhook listening on http://%s, log %s\n", s.Addr(), *out)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	if err := s.Close(); err != nil {
		log.Printf("hswebhook: %v", err)
	}
	if err := w.Close(); err != nil {
		log.Printf("hswebhook: %v", err)
	}
}

func envPort() int {
	n, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("HSWEBHOOK_PORT")))
	return n
}
