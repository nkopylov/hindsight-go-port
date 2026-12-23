package agentcli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const methodNotFound = -32601

// rpcError is an error answer of the runtime.
type rpcError struct {
	code int64
	msg  string
}

func (e *rpcError) Error() string   { return fmt.Sprintf("JSON-RPC Error %d: %s", e.code, e.msg) }
func (e *rpcError) PyClass() string { return "JsonRpcError" }

type rpcReply struct {
	result any
	err    error
}

// rpcConn is a JSON-RPC 2.0 connection with Content-Length framing.
type rpcConn struct {
	w       io.WriteCloser
	writeMu sync.Mutex

	mu       sync.Mutex
	pending  map[string]chan rpcReply
	sessions map[string]*copilotSession

	// closed is closed when the peer is gone; closeErr says why.
	closed   chan struct{}
	closeErr error
	// kill ends the peer at once.
	kill func()
}

// newRPC reads r until it ends; gone then tells why.
func newRPC(r io.Reader, w io.WriteCloser, kill func(), gone func() error) *rpcConn {
	c := &rpcConn{w: w, kill: kill, pending: map[string]chan rpcReply{}, sessions: map[string]*copilotSession{}, closed: make(chan struct{})}
	go func() {
		in := bufio.NewReader(r)
		for {
			body, err := readFrame(in)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					slog.Warn("Failed to read a message of the GitHub Copilot runtime: " + err.Error())
					kill()
				}
				break
			}
			c.receive(body)
		}
		c.closeErr = openaicompat.PyError("ProcessExitedError", gone().Error())
		close(c.closed)
	}()
	return c
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, io.EOF
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "Content-Length:"); ok {
			if length, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
				return nil, err
			}
		}
	}
	if length < 0 {
		return nil, errors.New("no Content-Length")
	}
	// Grows with what arrives, not with what the header promises.
	body, err := io.ReadAll(io.LimitReader(r, int64(length)))
	if err != nil || len(body) < length {
		return nil, io.EOF
	}
	return body, nil
}

func (c *rpcConn) receive(body []byte) {
	msg, err := pyjson.Loads(body)
	if err != nil {
		slog.Warn("Failed to parse a message of the GitHub Copilot runtime: " + err.Error())
		return
	}
	id, method := get(msg, "id"), get(msg, "method")
	switch {
	case method == "session.event":
		params := get(msg, "params")
		sid, _ := get(params, "sessionId").(string)
		event, _ := get(params, "event").(*pyjson.OrderedMap)
		c.mu.Lock()
		s := c.sessions[sid]
		c.mu.Unlock()
		if s != nil && event != nil {
			s.add(event)
		}
	case method != nil && id != nil:
		go func() {
			_ = c.write(llm.Object("jsonrpc", "2.0", "id", id, "error", llm.Object("code", methodNotFound,
				"message", "Method not found: "+openaicompat.PyStr(method), "data", nil)))
		}()
	case method == nil:
		key, _ := id.(string)
		c.mu.Lock()
		reply := c.pending[key]
		delete(c.pending, key)
		c.mu.Unlock()
		if reply == nil {
			return
		}
		r := rpcReply{result: get(msg, "result")}
		if e := get(msg, "error"); e != nil {
			code, _ := laxInt(get(e, "code"))
			r.err = &rpcError{code: code, msg: openaicompat.PyStr(get(e, "message"))}
		}
		reply <- r
	}
}

func (c *rpcConn) write(msg *pyjson.OrderedMap) error {
	body, err := pyjson.Dumps(msg, pyjson.Options{Separators: &[2]string{",", ":"}, EnsureASCII: true})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = io.WriteString(c.w, "Content-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
	return err
}

// request sends a request and waits for its answer. A write to a peer that is gone or does not read is left to
// closed and ctx.
func (c *rpcConn) request(ctx context.Context, method string, params *pyjson.OrderedMap) (any, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	id := ids.NewUUID().String()
	reply := make(chan rpcReply, 1)
	c.mu.Lock()
	c.pending[id] = reply
	c.mu.Unlock()
	go func() { _ = c.write(llm.Object("jsonrpc", "2.0", "id", id, "method", method, "params", params)) }()
	select {
	case r := <-reply:
		return r.result, r.err
	case <-c.closed:
		select {
		case r := <-reply: // the last thing it said
			return r.result, r.err
		default:
			return nil, c.closeErr
		}
	case <-ctx.Done():
	}
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
	if method == "session.sendAndWait" {
		sent := make(chan struct{})
		go func() {
			_ = c.write(llm.Object("jsonrpc", "2.0", "method", "$/cancelRequest", "params", llm.Object("id", id)))
			close(sent)
		}()
		select {
		case <-sent:
		case <-time.After(time.Second):
		}
	}
	return nil, ctx.Err()
}

func (c *rpcConn) open(id string) *copilotSession {
	s := &copilotSession{conn: c, id: id, wake: make(chan struct{}, 1)}
	c.mu.Lock()
	c.sessions[id] = s
	c.mu.Unlock()
	return s
}

func (c *rpcConn) forget(s *copilotSession) {
	c.mu.Lock()
	delete(c.sessions, s.id)
	c.mu.Unlock()
}
