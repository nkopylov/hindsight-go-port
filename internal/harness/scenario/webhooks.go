package scenario

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/harness/hswebhook"
)

// Delivery is one webhook request the server made to the harness receiver, as received: header
// lines in arrival order with their original case, the body as bytes.
type Delivery struct {
	Step    string
	Method  string
	Path    string
	Query   string
	Headers [][2]string
	Body    []byte
}

// Receiver records webhook deliveries on 127.0.0.1 (14 §7.1) and answers 200 {"ok":true}; the
// profile allows the host with WEBHOOK_ALLOWED_HOSTS=127.0.0.1.
type Receiver struct {
	URL string // http://127.0.0.1:<port>/hook

	srv     *hswebhook.Server
	mu      sync.Mutex
	stp     string
	got     []Delivery
	secrets []string
}

// transportHeaders are the client's own headers (DV4-14): not compared.
var transportHeaders = []string{"host", "user-agent", "accept", "accept-encoding", "content-length", "connection",
	"transfer-encoding"}

// bodyID is an id in a raw delivery body: random on each side, so the raw body is compared with ids masked.
var bodyID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{32}`)

// StartReceiver listens on a free loopback port.
func StartReceiver() (*Receiver, error) {
	r := &Receiver{}
	srv, err := hswebhook.ListenWith("127.0.0.1:0", recordWriter{r}, nil, hswebhook.Options{
		ReplyHeaders: [][2]string{{"Content-Type", "application/json"}}, ReplyBody: []byte("{\"ok\":true}\n")})
	if err != nil {
		return nil, err
	}
	r.srv, r.URL = srv, "http://"+srv.Addr()+"/hook"
	return r, nil
}

// recordWriter takes the receiver's log lines (one Write per request).
type recordWriter struct{ r *Receiver }

func (w recordWriter) Write(p []byte) (int, error) {
	var rec hswebhook.Record
	if err := json.Unmarshal(p, &rec); err != nil {
		return 0, err
	}
	w.r.mu.Lock()
	defer w.r.mu.Unlock()
	w.r.got = append(w.r.got, Delivery{Step: w.r.stp, Method: rec.Method, Path: rec.Path, Query: rec.Query,
		Headers: rec.Headers, Body: rec.Body})
	return len(p), nil
}

// AddSecret is a webhook secret of the scenario; signatures are checked against every one.
func (r *Receiver) AddSecret(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s != "" && !slices.Contains(r.secrets, s) {
		r.secrets = append(r.secrets, s)
	}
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

func (r *Receiver) macOK(mac string, parts ...[]byte) bool {
	r.mu.Lock()
	secrets := slices.Clone(r.secrets)
	r.mu.Unlock()
	for _, s := range secrets {
		m := hmac.New(sha256.New, []byte(s))
		for _, p := range parts {
			m.Write(p)
		}
		if hmac.Equal([]byte(hex.EncodeToString(m.Sum(nil))), []byte(mac)) {
			return true
		}
	}
	return false
}

// signature replaces the MAC of a signature header by whether it verifies over the raw body with
// one of the scenario's secrets; the v2 timestamp stays.
func (r *Receiver) signature(name, value string, body []byte) string {
	verdict := func(ok bool) string {
		if ok {
			return "<hmac:ok>"
		}
		return "<hmac:bad>"
	}
	switch strings.ToLower(name) {
	case "x-hindsight-signature", "x-hub-signature-256":
		mac, ok := strings.CutPrefix(value, "sha256=")
		return "sha256=" + verdict(ok && r.macOK(mac, body))
	case "x-hindsight-signature-v2":
		ts, mac, ok := strings.Cut(value, ",v1=")
		t, hasT := strings.CutPrefix(ts, "t=")
		return ts + ",v1=" + verdict(ok && hasT && r.macOK(mac, []byte(t+"."), body))
	}
	return value
}

// normalized is the comparable form of d: application headers by lowercase name (net/http orders
// them by name, DV4-14) with signatures verified, the raw body with ids masked, and the body itself.
func (r *Receiver) normalized(d Delivery) map[string]any {
	var hs [][2]string
	for _, h := range d.Headers {
		name := strings.ToLower(h[0])
		if slices.Contains(transportHeaders, name) {
			continue
		}
		hs = append(hs, [2]string{name, r.signature(name, h[1], d.Body)})
	}
	slices.SortStableFunc(hs, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	headers := make([]any, len(hs))
	for i, h := range hs {
		headers[i] = []any{h[0], h[1]}
	}
	return map[string]any{"method": d.Method, "path": d.Path, "query": d.Query, "headers": headers,
		"body_raw": bodyID.ReplaceAllString(string(d.Body), "<id>")}
}
