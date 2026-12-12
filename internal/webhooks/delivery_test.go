package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func hexMAC(secret string, parts ...[]byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	for _, p := range parts {
		m.Write(p)
	}
	return hex.EncodeToString(m.Sum(nil))
}

func isHex64(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

func TestHmacSigning(t *testing.T) {
	t.Run("test_hmac_signing_format", func(t *testing.T) {
		sig := Sign("my-secret", []byte("hello world"))
		if !strings.HasPrefix(sig, "sha256=") || !isHex64(sig[len("sha256="):]) {
			t.Fatalf("sig %q", sig)
		}
	})
	t.Run("test_hmac_signing_is_deterministic", func(t *testing.T) {
		p := []byte(`{"event":"consolidation.completed"}`)
		first := Sign("secret-key", p)
		if second := Sign("secret-key", p); first != second {
			t.Fatal("not deterministic")
		}
	})
	t.Run("test_hmac_signing_differs_with_different_secret", func(t *testing.T) {
		if Sign("secret-a", []byte("payload")) == Sign("secret-b", []byte("payload")) {
			t.Fatal("equal")
		}
	})
	t.Run("test_hmac_signing_differs_with_different_payload", func(t *testing.T) {
		if Sign("secret", []byte("payload-one")) == Sign("secret", []byte("payload-two")) {
			t.Fatal("equal")
		}
	})
	t.Run("test_hmac_signing_matches_github_construction", func(t *testing.T) {
		p := []byte(`{"event":"consolidation.completed"}`)
		if got, want := Sign("my-secret", p), "sha256="+hexMAC("my-secret", p); got != want {
			t.Fatalf("%s != %s", got, want)
		}
	})
}

func TestTimestampedHmacSigning(t *testing.T) {
	t.Run("test_v2_format", func(t *testing.T) {
		tp, v1, _ := strings.Cut(SignV2("my-secret", []byte("hello world"), 1772000000), ",")
		if tp != "t=1772000000" || !strings.HasPrefix(v1, "v1=") || !isHex64(v1[3:]) {
			t.Fatalf("%s %s", tp, v1)
		}
	})
	t.Run("test_v2_signs_timestamp_dot_body", func(t *testing.T) {
		p := []byte(`{"event":"consolidation.completed"}`)
		want := "t=1772000000,v1=" + hexMAC("secret", []byte("1772000000."), p)
		if got := SignV2("secret", p, 1772000000); got != want {
			t.Fatalf("%s != %s", got, want)
		}
	})
	t.Run("test_v2_differs_with_timestamp", func(t *testing.T) {
		if SignV2("secret", []byte("payload"), 1772000000) == SignV2("secret", []byte("payload"), 1772000060) {
			t.Fatal("equal")
		}
	})
	t.Run("test_v2_differs_from_body_only_signature", func(t *testing.T) {
		body := Sign("secret", []byte("payload"))[len("sha256="):]
		_, v2, _ := strings.Cut(SignV2("secret", []byte("payload"), 1772000000), "v1=")
		if body == v2 {
			t.Fatal("collide")
		}
	})
}

func TestRetryConstants(t *testing.T) {
	t.Run("test_retry_delays_values", func(t *testing.T) {
		if !slices.Equal(RetryDelays, []int{5, 300, 1800, 7200, 18000}) {
			t.Fatal(RetryDelays)
		}
	})
	t.Run("test_max_attempts", func(t *testing.T) {
		if MaxAttempts != 6 || MaxAttempts != len(RetryDelays)+1 {
			t.Fatal(MaxAttempts)
		}
	})
}

// deliveryTask is _make_delivery_task: a consolidation.completed delivery, unsigned, no operation id.
func deliveryTask(url string, retryCount int, mutate func(p *pyjson.OrderedMap)) *pyjson.OrderedMap {
	p := pyjson.NewOrderedMap()
	p.Set("type", "webhook_delivery")
	p.Set("bank_id", "bank-1")
	p.Set("url", url)
	p.Set("secret", nil)
	p.Set("event_type", "consolidation.completed")
	p.Set("payload", `{"event":"consolidation.completed"}`)
	p.Set("webhook_id", nil)
	p.Set("http_config", nil)
	if mutate != nil {
		mutate(p)
	}
	return p
}

func obj(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

type received struct {
	method, query string
	headers       [][2]string
	body          []byte
}

// rawReceiver is a loopback HTTP/1.1 receiver that keeps header lines in order and case.
type rawReceiver struct {
	mu    sync.Mutex
	got   []received
	reply func(r received) string
	url   string
}

func startRawReceiver(t *testing.T, reply func(r received) string) *rawReceiver {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	rr := &rawReceiver{reply: reply, url: "http://" + ln.Addr().String() + "/hook"}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go rr.serve(c)
		}
	}()
	return rr
}

func (rr *rawReceiver) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for !strings.Contains(string(buf), "\r\n\r\n") {
		n, err := c.Read(tmp)
		if err != nil {
			return
		}
		buf = append(buf, tmp[:n]...)
	}
	head, rest, _ := strings.Cut(string(buf), "\r\n\r\n")
	lines := strings.Split(head, "\r\n")
	var r received
	parts := strings.SplitN(lines[0], " ", 3)
	r.method = parts[0]
	if _, q, ok := strings.Cut(parts[1], "?"); ok {
		r.query = q
	}
	length := 0
	for _, l := range lines[1:] {
		k, v, _ := strings.Cut(l, ":")
		v = strings.TrimSpace(v)
		r.headers = append(r.headers, [2]string{k, v})
		if strings.EqualFold(k, "Content-Length") {
			length, _ = strconv.Atoi(v)
		}
	}
	body := []byte(rest)
	for len(body) < length {
		n, err := c.Read(tmp)
		if err != nil {
			return
		}
		body = append(body, tmp[:n]...)
	}
	r.body = body
	rr.mu.Lock()
	rr.got = append(rr.got, r)
	rr.mu.Unlock()
	resp := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"
	if rr.reply != nil {
		resp = rr.reply(r)
	}
	_, _ = io.WriteString(c, resp)
}

func (rr *rawReceiver) requests() []received {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return slices.Clone(rr.got)
}

func header(r received, name string) (string, bool) {
	for _, h := range r.headers {
		if strings.EqualFold(h[0], name) {
			return h[1], true
		}
	}
	return "", false
}

type recorded struct {
	opID string
	a    Attempt
}

type fakeRequester struct {
	resp *Response
	err  error
}

func (f fakeRequester) Request(context.Context, string, string, http.Header, []Param, []byte, time.Duration) (*Response, error) {
	return f.resp, f.err
}

var frozen = time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)

func newDeliverer(c Requester) (*Deliverer, *[]recorded) {
	var rec []recorded
	return &Deliverer{Client: c, Signing: true, Now: func() time.Time { return frozen },
		Record: func(_ context.Context, opID string, a Attempt) { rec = append(rec, recorded{opID, a}) }}, &rec
}

func loopbackClient() *Client { return NewClient(ParseAllowlist([]string{"127.0.0.1"}), nil) }

func deliver(t *testing.T, dl *Deliverer, p *pyjson.OrderedMap, retryCount int, opID string) error {
	t.Helper()
	d, err := ParseDelivery(p, retryCount, opID)
	if err != nil {
		t.Fatal(err)
	}
	return dl.Deliver(context.Background(), d)
}

func captureHeaders(t *testing.T, p *pyjson.OrderedMap, opID string) received {
	t.Helper()
	rr := startRawReceiver(t, nil)
	p.Set("url", rr.url)
	c := loopbackClient()
	defer c.Close()
	dl, _ := newDeliverer(c)
	if err := deliver(t, dl, p, 0, opID); err != nil {
		t.Fatal(err)
	}
	got := rr.requests()
	if len(got) != 1 {
		t.Fatalf("%d requests", len(got))
	}
	return got[0]
}

func TestHandleWebhookDelivery(t *testing.T) {
	t.Run("test_deliver_success", func(t *testing.T) {
		r := captureHeaders(t, deliveryTask("", 0, nil), "")
		if r.method != "POST" || string(r.body) != `{"event":"consolidation.completed"}` {
			t.Fatalf("%s %q", r.method, r.body)
		}
	})
	t.Run("test_get_delivery_sends_params_and_no_body", func(t *testing.T) {
		r := captureHeaders(t, deliveryTask("", 0, func(p *pyjson.OrderedMap) {
			p.Set("http_config", obj("method", "get", "params", obj("k", "v")))
		}), "")
		if r.method != "GET" || r.query != "k=v" || len(r.body) != 0 {
			t.Fatalf("%s %q %q", r.method, r.query, r.body)
		}
	})
	t.Run("test_unsigned_delivery_sends_no_signature_headers", func(t *testing.T) {
		r := captureHeaders(t, deliveryTask("", 0, nil), "")
		for _, h := range []string{"X-Hindsight-Signature", "X-Hub-Signature-256", "X-Hindsight-Signature-V2"} {
			if _, ok := header(r, h); ok {
				t.Fatalf("%s sent", h)
			}
		}
	})
	t.Run("test_signed_delivery_emits_both_body_only_signature_headers", func(t *testing.T) {
		p := deliveryTask("", 0, func(p *pyjson.OrderedMap) { p.Set("secret", "my-secret") })
		r := captureHeaders(t, p, "")
		want := "sha256=" + hexMAC("my-secret", []byte(`{"event":"consolidation.completed"}`))
		a, _ := header(r, "X-Hindsight-Signature")
		b, _ := header(r, "X-Hub-Signature-256")
		if a != want || b != want {
			t.Fatalf("%s %s want %s", a, b, want)
		}
	})
	t.Run("test_signed_delivery_emits_verifiable_timestamped_signature", func(t *testing.T) {
		p := deliveryTask("", 0, func(p *pyjson.OrderedMap) { p.Set("secret", "my-secret") })
		r := captureHeaders(t, p, "")
		v, _ := header(r, "X-Hindsight-Signature-V2")
		tp, v1, _ := strings.Cut(v, ",")
		ts := strings.TrimPrefix(tp, "t=")
		if ts != strconv.FormatInt(frozen.Unix(), 10) {
			t.Fatalf("timestamp %s, want the attempt time %d", ts, frozen.Unix())
		}
		if want := "v1=" + hexMAC("my-secret", []byte(ts+"."), []byte(`{"event":"consolidation.completed"}`)); v1 != want {
			t.Fatalf("%s != %s", v1, want)
		}
	})
	t.Run("test_delivery_sends_event_and_delivery_ids", func(t *testing.T) {
		p := deliveryTask("", 0, func(p *pyjson.OrderedMap) { p.Set("event_id", "evt-1") })
		r := captureHeaders(t, p, "11111111-2222-4333-8444-555555555555")
		ev, _ := header(r, "X-Hindsight-Event-Id")
		del, _ := header(r, "X-Hindsight-Delivery-Id")
		if ev != "evt-1" || del != "11111111-2222-4333-8444-555555555555" {
			t.Fatalf("%s %s", ev, del)
		}
	})
	t.Run("test_delivery_queued_before_event_ids_omits_the_header", func(t *testing.T) {
		r := captureHeaders(t, deliveryTask("", 0, nil), "")
		if _, ok := header(r, "X-Hindsight-Event-Id"); ok {
			t.Fatal("sent")
		}
	})
	t.Run("test_custom_headers_cannot_override_signature_or_event", func(t *testing.T) {
		p := deliveryTask("", 0, func(p *pyjson.OrderedMap) {
			p.Set("secret", "my-secret")
			p.Set("event_id", "evt-real")
			p.Set("http_config", obj("headers", obj(
				"X-Hindsight-Event", "attacker.controlled",
				"X-Hindsight-Signature", "sha256=forged",
				"X-Hub-Signature-256", "sha256=forged",
				"X-Hindsight-Signature-V2", "t=0,v1=forged",
				"X-Hindsight-Event-Id", "forged",
				"X-Custom", "kept")))
		})
		r := captureHeaders(t, p, "")
		check := func(name, want string, equal bool) {
			v, _ := header(r, name)
			if (v == want) != equal {
				t.Fatalf("%s = %q", name, v)
			}
		}
		check("X-Hindsight-Event", "consolidation.completed", true)
		check("X-Hindsight-Signature", "sha256=forged", false)
		check("X-Hub-Signature-256", "sha256=forged", false)
		check("X-Hindsight-Signature-V2", "t=0,v1=forged", false)
		check("X-Hindsight-Event-Id", "evt-real", true)
		check("X-Custom", "kept", true)
	})
	t.Run("test_deliver_failure_raises_retry_task_at", func(t *testing.T) {
		dl, _ := newDeliverer(fakeRequester{err: errors.New("connection refused")})
		var rt *tasks.RetryTaskAt
		if err := deliver(t, dl, deliveryTask("https://example.com/hook", 0, nil), 0, ""); !errors.As(err, &rt) {
			t.Fatalf("%T %v", err, err)
		}
	})
	t.Run("test_deliver_exhausted_retries_raises", func(t *testing.T) {
		dl, _ := newDeliverer(fakeRequester{err: errors.New("server error")})
		err := deliver(t, dl, deliveryTask("https://example.com/hook", 0, nil), MaxAttempts-1, "")
		var rt *tasks.RetryTaskAt
		if err == nil || errors.As(err, &rt) || !strings.Contains(pyerrors.Str(err), "server error") {
			t.Fatalf("%T %v", err, err)
		}
	})
	t.Run("test_deliver_retry_at_uses_delay_schedule", func(t *testing.T) {
		dl, _ := newDeliverer(fakeRequester{err: errors.New("fail")})
		err := deliver(t, dl, deliveryTask("https://example.com/hook", 0, nil), 1, "")
		var rt *tasks.RetryTaskAt
		if !errors.As(err, &rt) || !rt.At.Equal(frozen.Add(time.Duration(RetryDelays[1])*time.Second)) || rt.Msg != "fail" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("test_non_2xx_records_status_and_body_and_retries", func(t *testing.T) {
		rr := startRawReceiver(t, func(received) string {
			return "HTTP/1.1 503 Service Unavailable\r\nContent-Type: text/plain\r\nContent-Length: 13\r\nConnection: close\r\n\r\nreceiver down"
		})
		c := loopbackClient()
		defer c.Close()
		dl, rec := newDeliverer(c)
		err := deliver(t, dl, deliveryTask(rr.url, 0, nil), 0, "op-1")
		var rt *tasks.RetryTaskAt
		if !errors.As(err, &rt) {
			t.Fatalf("%T %v", err, err)
		}
		if len(*rec) != 1 || (*rec)[0].opID != "op-1" || *(*rec)[0].a.StatusCode != 503 || *(*rec)[0].a.Body != "receiver down" {
			t.Fatalf("recorded %+v", *rec)
		}
		if want := "HTTP 503 from " + rr.url + ": receiver down"; rt.Msg != want {
			t.Fatalf("msg %q want %q", rt.Msg, want)
		}
	})
	t.Run("test_redirect_is_a_failed_delivery_not_followed", func(t *testing.T) {
		rr := startRawReceiver(t, func(received) string {
			return "HTTP/1.1 302 Found\r\nLocation: http://169.254.169.254/latest/meta-data/\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
		})
		c := loopbackClient()
		defer c.Close()
		dl, _ := newDeliverer(c)
		var rt *tasks.RetryTaskAt
		if err := deliver(t, dl, deliveryTask(rr.url, 0, nil), 0, ""); !errors.As(err, &rt) {
			t.Fatalf("%T %v", err, err)
		}
		if n := len(rr.requests()); n != 1 {
			t.Fatalf("%d requests", n)
		}
	})
	t.Run("test_blocked_destination_fails_permanently", func(t *testing.T) {
		rr := startRawReceiver(t, nil)
		c := NewClient(ParseAllowlist(nil), nil)
		defer c.Close()
		dl, rec := newDeliverer(c)
		err := deliver(t, dl, deliveryTask(strings.TrimSuffix(rr.url, "/hook")+"/internal", 0, nil), 0, "op-2")
		var ue *URLError
		if !errors.As(err, &ue) || pyerrors.Class(err) != "WebhookURLError" {
			t.Fatalf("%T %v", err, err)
		}
		if len(rr.requests()) != 0 || len(*rec) != 1 || (*rec)[0].a.StatusCode != nil || (*rec)[0].a.Body != nil {
			t.Fatalf("requests %d recorded %+v", len(rr.requests()), *rec)
		}
	})
}

func TestDeliveryHeaderOrder(t *testing.T) {
	d, err := ParseDelivery(deliveryTask("http://127.0.0.1/hook", 0, func(p *pyjson.OrderedMap) {
		p.Set("secret", "s")
		p.Set("event_id", "e")
		p.Set("http_config", obj("headers", obj("X-B", "1", "content-type", "text/plain", "Content-Type", "application/x",
			"X-Hindsight-Event", "forged", "x-hindsight-event", "lower")))
	}), 0, "op")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range d.Headers(true, frozen) {
		names = append(names, h.Name+"="+h.Value)
	}
	want := []string{"Content-Type=application/x", "X-B=1", "content-type=text/plain", "X-Hindsight-Event=consolidation.completed",
		"x-hindsight-event=lower", "X-Hindsight-Event-Id=e", "X-Hindsight-Delivery-Id=op"}
	if !slices.Equal(names[:len(want)], want) || len(names) != len(want)+3 {
		t.Fatalf("headers %q", names)
	}
	if got := d.Headers(false, frozen); len(got) != len(want) {
		t.Fatalf("no manager: %d headers", len(got))
	}
}

func TestTransportErrorText(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	c := loopbackClient()
	defer c.Close()
	dl, rec := newDeliverer(c)
	_, port, _ := net.SplitHostPort(addr)
	err = deliver(t, dl, deliveryTask("http://"+addr+"/hook", 0, nil), MaxAttempts-1, "op")
	want := "ClientConnectorError: Cannot connect to host 127.0.0.1:" + port + " ssl:default [Connect call failed ('127.0.0.1', " + port + ")]"
	if got := pyerrors.FormatTaskError(err); got != want {
		t.Fatalf("%q\nwant %q", got, want)
	}
	if len(*rec) != 1 || (*rec)[0].a.StatusCode != nil {
		t.Fatalf("%+v", *rec)
	}
}

func TestAttemptMetadata(t *testing.T) {
	status, body := 500, strings.Repeat("я", 3000)
	got, err := AttemptMetadata(Attempt{StatusCode: &status, Body: &body}, frozen.Add(1500*time.Microsecond))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"last_status_code": 500, "last_response_body": "` + strings.Repeat("\\u044f", 2048) + `", "last_attempt_at": "2026-03-14T12:00:00.001500+00:00"}`
	if got != want {
		t.Fatalf("got %d bytes, want %d", len(got), len(want))
	}
	got, _ = AttemptMetadata(Attempt{}, frozen)
	if want := `{"last_status_code": null, "last_response_body": "", "last_attempt_at": "2026-03-14T12:00:00+00:00"}`; got != want {
		t.Fatal(got)
	}
}
