package hswebhook

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) records(t *testing.T) []Record {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for _, line := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		if line == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func start(t *testing.T, replies ...string) (*Server, *syncBuffer) {
	t.Helper()
	var rs []Reply
	for _, s := range replies {
		r, err := ParseReply(s)
		if err != nil {
			t.Fatal(err)
		}
		rs = append(rs, r)
	}
	buf := &syncBuffer{}
	s, err := Listen("127.0.0.1:0", buf, rs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, buf
}

// rawExchange writes req on a fresh connection and returns the status line of the answer.
func rawExchange(t *testing.T, addr, req string) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(line)
}

// TestHeadersKeepOrderAndCase: header names keep their case and arrival order, repeated headers
// stay separate, and the body is logged byte for byte.
func TestHeadersKeepOrderAndCase(t *testing.T) {
	s, buf := start(t)
	body := "{\"a\":1}\xff\x00"
	req := "POST /hook/x?b=2&a=%201 HTTP/1.1\r\n" +
		"Host: 127.0.0.1\r\n" +
		"x-hindsight-signature: sha256=abc\r\n" +
		"Content-Type: application/json\r\n" +
		"X-Hindsight-Event: retain.completed\r\n" +
		"x-dup: 1\r\n" +
		"X-DUP:  2 \r\n" +
		"content-length: " + strconv.Itoa(len(body)) + "\r\n" +
		"Connection: close\r\n\r\n" + body
	if got := rawExchange(t, s.Addr(), req); got != "HTTP/1.1 200 OK" {
		t.Fatalf("status line %q", got)
	}
	recs := buf.records(t)
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	r := recs[0]
	wantHeaders := [][2]string{{"Host", "127.0.0.1"}, {"x-hindsight-signature", "sha256=abc"},
		{"Content-Type", "application/json"}, {"X-Hindsight-Event", "retain.completed"}, {"x-dup", "1"}, {"X-DUP", "2"},
		{"content-length", strconv.Itoa(len(body))}, {"Connection", "close"}}
	if !slices.Equal(r.Headers, wantHeaders) {
		t.Errorf("headers %q\nwant    %q", r.Headers, wantHeaders)
	}
	if r.Method != "POST" || r.Path != "/hook/x" || r.Query != "b=2&a=%201" || r.Seq != 1 || r.Reply != "200" {
		t.Errorf("record %+v", r)
	}
	if !bytes.Equal(r.Body, []byte(body)) || r.BodyText != nil {
		t.Errorf("body %q text %v", r.Body, r.BodyText)
	}
}

// TestChunkedAndKeepAlive: a chunked body is logged decoded, and two requests on one connection are
// both answered and logged in order.
func TestChunkedAndKeepAlive(t *testing.T) {
	s, buf := start(t)
	c, err := net.Dial("tcp", s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	for _, req := range []string{
		"POST /a HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n",
		"POST /b HTTP/1.1\r\nContent-Length: 2\r\n\r\nhi",
	} {
		if _, err := io.WriteString(c, req); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	recs := buf.records(t)
	if len(recs) != 2 || string(recs[0].Body) != "abcde" || recs[1].Path != "/b" || string(recs[1].Body) != "hi" {
		t.Fatalf("records %+v", recs)
	}
}

// TestReplySequence: 5xx for the first N requests, then 2xx; a 302 carries its Location; a timeout
// reply never answers but the request is still logged.
func TestReplySequence(t *testing.T) {
	s, buf := start(t, "503x2", "302x1=http://127.0.0.1:1/moved", "timeoutx1", "204")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var got []string
	for range 6 {
		resp, err := client.Post("http://"+s.Addr()+"/hook", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		got = append(got, resp.Status+" "+resp.Header.Get("Location"))
		if len(got) == 3 {
			tc := &http.Client{Timeout: 300 * time.Millisecond}
			if _, err := tc.Post("http://"+s.Addr()+"/hook", "application/json", strings.NewReader(`{}`)); err == nil {
				t.Fatal("timeout reply answered")
			}
			got = append(got, "timeout")
		}
	}
	want := []string{"503 Service Unavailable ", "503 Service Unavailable ", "302 Found http://127.0.0.1:1/moved",
		"timeout", "204 No Content ", "204 No Content ", "204 No Content "}
	if !slices.Equal(got, want) {
		t.Errorf("replies %q\nwant    %q", got, want)
	}
	var logged []string
	for _, r := range buf.records(t) {
		logged = append(logged, r.Reply)
	}
	if w := []string{"503", "503", "302", "timeout", "204", "204", "204"}; !slices.Equal(logged, w) {
		t.Errorf("logged replies %v, want %v", logged, w)
	}
}

func TestParseReply(t *testing.T) {
	for in, want := range map[string]Reply{
		"200":               {Status: 200},
		"503x3":             {Status: 503, Times: 3},
		"302=http://h/x":    {Status: 302, Location: "http://h/x"},
		"301x2=http://h/x5": {Status: 301, Times: 2, Location: "http://h/x5"},
		"timeout":           {Timeout: true},
		"timeoutx2":         {Timeout: true, Times: 2},
	} {
		got, err := ParseReply(in)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "99", "600", "503x0", "200=http://h", "302=", "timeout=x", "abc"} {
		if _, err := ParseReply(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}
