// Package hswebhook is the harness webhook receiver (plan P4.2): it reads HTTP/1.1 itself, logs every
// request exactly as received and answers from a programmed sequence of replies.
package hswebhook

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Reply is one programmed answer; it takes Times requests in turn (0: every later one).
type Reply struct {
	Status   int    // 0 with Timeout
	Location string // 3xx
	Timeout  bool   // never answer; the connection stays open until the client gives up
	Times    int
}

// ParseReply reads "<status>[x<times>][=<location>]" or "timeout[x<times>]", e.g. 503x3, 302=http://h/x, 200.
func ParseReply(s string) (Reply, error) {
	var r Reply
	spec, loc, hasLoc := strings.Cut(s, "=")
	if head, n, ok := strings.Cut(spec, "x"); ok {
		times, err := strconv.Atoi(n)
		if err != nil || times < 1 {
			return r, fmt.Errorf("reply %q: times after x must be >= 1", s)
		}
		r.Times, spec = times, head
	}
	if spec == "timeout" && !hasLoc {
		r.Timeout = true
		return r, nil
	}
	n, err := strconv.Atoi(spec)
	if err != nil || n < 100 || n > 599 {
		return r, fmt.Errorf("reply %q: want <status 100-599>[x<times>][=<location>] or timeout[x<times>]", s)
	}
	r.Status = n
	if hasLoc {
		if n/100 != 3 || loc == "" {
			return r, fmt.Errorf("reply %q: a location needs a 3xx status", s)
		}
		r.Location = loc
	}
	return r, nil
}

// Record is one line of the JSONL log: the request as received, headers in arrival order with their
// original case, the body as bytes.
type Record struct {
	Seq      int         `json:"seq"`
	Method   string      `json:"method"`
	Path     string      `json:"path"`
	Query    string      `json:"query,omitempty"`
	Headers  [][2]string `json:"headers"`
	Body     []byte      `json:"body"`
	BodyText *string     `json:"body_text,omitempty"` // Body when it is valid UTF-8
	Reply    string      `json:"reply"`               // status code, or "timeout"
}

// Options are the fixed parts of every answer: extra headers and a body.
type Options struct {
	ReplyHeaders [][2]string
	ReplyBody    []byte
}

// Server reads HTTP/1.1 itself: net/http canonicalises header names and loses their order.
type Server struct {
	ln      net.Listener
	replies []Reply
	opts    Options

	mu    sync.Mutex
	used  []int
	seq   int
	out   io.Writer
	err   error
	conns map[net.Conn]bool
	wg    sync.WaitGroup
}

// Listen starts a server on addr that appends one Record per request to out, one Write per line.
func Listen(addr string, out io.Writer, replies []Reply) (*Server, error) {
	return ListenWith(addr, out, replies, Options{})
}

// ListenWith is Listen with fixed answer headers and body.
func ListenWith(addr string, out io.Writer, replies []Reply, opts Options) (*Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, replies: replies, opts: opts, used: make([]int, len(replies)), out: out,
		conns: map[net.Conn]bool{}}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// Addr is the listening address.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Close stops the server, drops open connections (timeouts included) and returns the first write error.
func (s *Server) Close() error {
	err := s.ln.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	return errors.Join(s.err, ignoreClosed(err))
}

func ignoreClosed(err error) error {
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[c] = true
		s.mu.Unlock()
		s.wg.Add(1)
		go s.serve(c)
	}
}

func (s *Server) serve(c net.Conn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		_ = c.Close()
	}()
	br := bufio.NewReader(c)
	for {
		rec, keep, err := readRequest(br)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				_ = writeStatus(c, http.StatusBadRequest, nil, []byte(err.Error()+"\n"), false)
			}
			return
		}
		rp := s.log(rec)
		if rp.Timeout {
			_, _ = io.Copy(io.Discard, br)
			return
		}
		extra := append([][2]string(nil), s.opts.ReplyHeaders...)
		if rp.Location != "" {
			extra = append(extra, [2]string{"Location", rp.Location})
		}
		if err := writeStatus(c, rp.Status, extra, s.opts.ReplyBody, keep); err != nil || !keep {
			return
		}
	}
}

// log numbers the request, picks its reply and appends the record.
func (s *Server) log(rec *Record) Reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	rp := Reply{Status: http.StatusOK}
	for i, r := range s.replies {
		if r.Times == 0 || s.used[i] < r.Times {
			s.used[i]++
			rp = r
			break
		}
	}
	s.seq++
	rec.Seq = s.seq
	rec.Reply = strconv.Itoa(rp.Status)
	if rp.Timeout {
		rec.Reply = "timeout"
	}
	if utf8.Valid(rec.Body) {
		t := string(rec.Body)
		rec.BodyText = &t
	}
	line, err := json.Marshal(rec)
	if err == nil {
		_, err = s.out.Write(append(line, '\n'))
	}
	if err != nil && s.err == nil {
		s.err = err
	}
	return rp
}

func readLine(br *bufio.Reader) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		if err == io.EOF && line != "" {
			return "", io.ErrUnexpectedEOF
		}
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), nil
}

// readRequest reads one request; keep reports whether the connection stays open after the answer.
func readRequest(br *bufio.Reader) (*Record, bool, error) {
	first, err := readLine(br)
	if err != nil {
		return nil, false, err
	}
	parts := strings.Split(first, " ")
	if len(parts) != 3 || !strings.HasPrefix(parts[2], "HTTP/1.") {
		return nil, false, fmt.Errorf("bad request line %q", first)
	}
	rec := &Record{Method: parts[0], Headers: [][2]string{}}
	rec.Path, rec.Query, _ = strings.Cut(parts[1], "?")
	keep := parts[2] == "HTTP/1.1"
	length, chunked := int64(0), false
	for {
		line, err := readLine(br)
		if err != nil {
			return nil, false, err
		}
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, false, fmt.Errorf("bad header line %q", line)
		}
		value = strings.Trim(value, " \t")
		rec.Headers = append(rec.Headers, [2]string{name, value})
		switch strings.ToLower(name) {
		case "content-length":
			if length, err = strconv.ParseInt(value, 10, 64); err != nil || length < 0 {
				return nil, false, fmt.Errorf("bad content-length %q", value)
			}
		case "transfer-encoding":
			chunked = strings.EqualFold(value, "chunked")
		case "connection":
			switch strings.ToLower(value) {
			case "close":
				keep = false
			case "keep-alive":
				keep = true
			}
		}
	}
	body := io.LimitReader(br, length)
	if chunked {
		body = httputil.NewChunkedReader(br)
	}
	if rec.Body, err = io.ReadAll(body); err != nil {
		return nil, false, err
	}
	if chunked {
		for { // trailer
			line, err := readLine(br)
			if err != nil {
				return nil, false, err
			}
			if line == "" {
				break
			}
		}
	}
	if int64(len(rec.Body)) != length && !chunked {
		return nil, false, io.ErrUnexpectedEOF
	}
	return rec, keep, nil
}

func writeStatus(w io.Writer, status int, headers [][2]string, body []byte, keep bool) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
	for _, h := range headers {
		fmt.Fprintf(&b, "%s: %s\r\n", h[0], h[1])
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	if !keep {
		b.WriteString("Connection: close\r\n")
	}
	b.WriteString("\r\n")
	b.Write(body)
	_, err := w.Write(b.Bytes())
	return err
}

// OpenLog opens path for appending; "-" is stdout.
func OpenLog(path string) (io.WriteCloser, error) {
	if path == "-" {
		return nopCloser{os.Stdout}, nil
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
