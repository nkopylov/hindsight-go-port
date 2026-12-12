package scenario

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Delivery is one webhook request the server made to the harness receiver.
type Delivery struct {
	Step    string            `json:"step"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Query   string            `json:"query,omitempty"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// Receiver records webhook deliveries on 127.0.0.1 (14 §7.1) and answers 200; the profile allows
// the host with WEBHOOK_ALLOWED_HOSTS=127.0.0.1.
type Receiver struct {
	URL string // http://127.0.0.1:<port>/hook

	srv *http.Server
	mu  sync.Mutex
	stp string
	got []Delivery
}

// recordedHeaders are the delivery headers that carry content (07 §9); transport headers are not.
var recordedHeaders = []string{"Content-Type", "X-Hindsight-Event", "X-Hindsight-Event-Id", "X-Hindsight-Delivery-Id",
	"X-Hindsight-Signature", "X-Hub-Signature-256", "X-Hindsight-Signature-V2"}

// signatureMAC is the HMAC hex in a signature header. It covers the body's random ids, so a run records the
// header's shape and timestamp only; the body is compared normalized and the HMAC by the webhooks.* oracle.
var signatureMAC = regexp.MustCompile(`[0-9a-f]{64}`)

// StartReceiver listens on a free loopback port.
func StartReceiver() (*Receiver, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r := &Receiver{URL: "http://" + ln.Addr().String() + "/hook"}
	r.srv = &http.Server{Handler: r}
	go func() { _ = r.srv.Serve(ln) }()
	return r, nil
}

// ServeHTTP records the request under the current step.
func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d := Delivery{Method: req.Method, Path: req.URL.Path, Query: req.URL.RawQuery, Headers: map[string]string{}, Body: string(body)}
	for _, h := range recordedHeaders {
		if v := req.Header.Values(h); len(v) > 0 {
			d.Headers[h] = strings.Join(v, ", ")
		}
	}
	r.mu.Lock()
	d.Step = r.stp
	r.got = append(r.got, d)
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

// SetStep attributes later deliveries to step.
func (r *Receiver) SetStep(step string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stp = step
}

// Take returns and forgets the deliveries recorded so far, in arrival order.
func (r *Receiver) Take() []Delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := slices.Clone(r.got)
	r.got = nil
	return out
}

// Close stops the listener.
func (r *Receiver) Close() error { return r.srv.Close() }
