// Package oracle is the Go client of the Python oracle tools/pyoracle/server.py (D2, plan P0.13):
// a pool of JSON-lines server processes in the reference venv, one request in flight per process.
package oracle

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Options configures a Pool. Zero values take the defaults.
type Options struct {
	Python  string        // default $HS_REF_PY, else <repo>/.venv-ref/bin/python
	Script  string        // default <repo>/tools/pyoracle/server.py
	Procs   int           // server processes; default 1
	Timeout time.Duration // per call; default 30s
	Env     []string      // appended to os.Environ()
}

// Error is an exception the oracle answered with: a Python exception of the function under test
// (Class = type(e).__name__, Msg = str(e)) or a server-side class (UnknownFunction, OracleArgError,
// OracleEncodeError).
type Error struct {
	Fn    string
	Class string
	Msg   string
}

func (e *Error) Error() string { return fmt.Sprintf("oracle: %s: %s: %s", e.Fn, e.Class, e.Msg) }

var (
	ErrProtocol = errors.New("oracle: protocol failure")
	ErrTimeout  = errors.New("oracle: call timed out")
	ErrExited   = errors.New("oracle: process exited")
	ErrClosed   = errors.New("oracle: pool closed")
)

// Pool runs Options.Procs server processes. A process that exits, times out or breaks the
// protocol is killed and replaced on its next use.
type Pool struct {
	opts     Options
	slots    chan *proc // nil entry: start a process on next use
	ids      atomic.Uint64
	restarts atomic.Int64
	closed   chan struct{}
	once     sync.Once
}

// Start resolves defaults and starts the processes.
func Start(opts Options) (*Pool, error) {
	if opts.Python == "" || opts.Script == "" {
		root, err := repoRoot()
		if err != nil {
			return nil, err
		}
		if opts.Python == "" {
			opts.Python = os.Getenv("HS_REF_PY")
		}
		if opts.Python == "" {
			opts.Python = filepath.Join(root, ".venv-ref", "bin", "python")
		}
		if opts.Script == "" {
			opts.Script = filepath.Join(root, "tools", "pyoracle", "server.py")
		}
	}
	opts.Procs = max(opts.Procs, 1)
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Second
	}
	p := &Pool{opts: opts, slots: make(chan *proc, opts.Procs), closed: make(chan struct{})}
	for range opts.Procs {
		pr, err := p.spawn()
		if err != nil {
			for len(p.slots) > 0 {
				(<-p.slots).stop()
			}
			return nil, err
		}
		p.slots <- pr
	}
	return p, nil
}

// Restarts counts processes replaced after a failure.
func (p *Pool) Restarts() int64 { return p.restarts.Load() }

// Call runs fn(args) and returns the raw JSON result. A Python exception is returned as *Error.
func (p *Pool) Call(ctx context.Context, fn string, args any) (res json.RawMessage, err error) {
	err = p.use(ctx, func(pr *proc) error {
		res, err = p.call(ctx, pr, fn, args)
		return err
	})
	return res, err
}

// BatchCall is one call of a batch.
type BatchCall struct {
	Fn   string `json:"fn"`
	Args any    `json:"args"`
}

// Result answers one BatchCall: Raw on success, else the exception in Err.
type Result struct {
	Raw json.RawMessage
	Err *Error
}

// CallBatch sends all calls in one request line to one process and returns their results in
// order. Options.Timeout covers the whole batch.
func (p *Pool) CallBatch(ctx context.Context, calls []BatchCall) (res []Result, err error) {
	err = p.use(ctx, func(pr *proc) error {
		res, err = p.callBatch(ctx, pr, calls)
		return err
	})
	return res, err
}

// CallMany splits calls into batches of at most size calls, runs them on all processes at once
// and returns the results in call order. The first failed batch cancels the rest.
func (p *Pool) CallMany(ctx context.Context, calls []BatchCall, size int) ([]Result, error) {
	size = max(size, 1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := make([]Result, len(calls))
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for lo := 0; lo < len(calls); lo += size {
		hi := min(lo+size, len(calls))
		wg.Go(func() {
			res, err := p.CallBatch(ctx, calls[lo:hi])
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
				return
			}
			copy(out[lo:hi], res)
		})
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (p *Pool) use(ctx context.Context, f func(*proc) error) error {
	var pr *proc
	select {
	case <-p.closed:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	case pr = <-p.slots:
	}
	defer func() { p.slots <- pr }()
	if pr == nil {
		var err error
		if pr, err = p.spawn(); err != nil {
			return err
		}
		p.restarts.Add(1)
	}
	err := f(pr)
	if pr.broken {
		pr.kill()
		pr = nil
	}
	return err
}

// CallInto is Call followed by json.Unmarshal into out.
func (p *Pool) CallInto(ctx context.Context, fn string, args any, out any) error {
	raw, err := p.Call(ctx, fn, args)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Close stops all processes after in-flight calls finish.
func (p *Pool) Close() {
	p.once.Do(func() {
		close(p.closed)
		for range cap(p.slots) {
			if pr := <-p.slots; pr != nil {
				pr.stop()
			}
		}
	})
}

type request struct {
	ID    uint64      `json:"id"`
	Fn    string      `json:"fn,omitempty"`
	Args  any         `json:"args,omitempty"`
	Batch []BatchCall `json:"batch,omitempty"`
}

type item struct {
	OK         bool            `json:"ok"`
	Result     json.RawMessage `json:"result"`
	ErrorClass string          `json:"error_class"`
	ErrorMsg   string          `json:"error_msg"`
}

type response struct {
	ID json.RawMessage `json:"id"`
	item
	Results []item `json:"results"`
}

func (p *Pool) call(ctx context.Context, pr *proc, fn string, args any) (json.RawMessage, error) {
	if args == nil {
		args = struct{}{}
	}
	resp, err := p.roundTrip(ctx, pr, fn, request{Fn: fn, Args: args})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		if resp.ErrorClass == "ProtocolError" {
			return nil, fmt.Errorf("%w: %s: %s", ErrProtocol, fn, resp.ErrorMsg)
		}
		return nil, &Error{Fn: fn, Class: resp.ErrorClass, Msg: resp.ErrorMsg}
	}
	return resp.Result, nil
}

func (p *Pool) callBatch(ctx context.Context, pr *proc, calls []BatchCall) ([]Result, error) {
	if len(calls) == 0 {
		return []Result{}, nil
	}
	batch := make([]BatchCall, len(calls))
	for i, c := range calls {
		if c.Args == nil {
			c.Args = struct{}{}
		}
		batch[i] = c
	}
	label := fmt.Sprintf("batch of %d from %s", len(calls), calls[0].Fn)
	resp, err := p.roundTrip(ctx, pr, label, request{Batch: batch})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, fmt.Errorf("%w: %s: %s: %s", ErrProtocol, label, resp.ErrorClass, resp.ErrorMsg)
	}
	if len(resp.Results) != len(calls) {
		pr.broken = true
		return nil, fmt.Errorf("%w: %s: %d results", ErrProtocol, label, len(resp.Results))
	}
	out := make([]Result, len(calls))
	for i, it := range resp.Results {
		switch {
		case it.OK:
			out[i].Raw = it.Result
		case it.ErrorClass == "ProtocolError":
			return nil, fmt.Errorf("%w: %s: item %d (%s): %s", ErrProtocol, label, i, calls[i].Fn, it.ErrorMsg)
		default:
			out[i].Err = &Error{Fn: calls[i].Fn, Class: it.ErrorClass, Msg: it.ErrorMsg}
		}
	}
	return out, nil
}

// roundTrip writes one request line and reads its response line; label names it in errors.
func (p *Pool) roundTrip(ctx context.Context, pr *proc, label string, req request) (*response, error) {
	req.ID = p.ids.Add(1)
	id := req.ID
	line, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("oracle: %s: encode args: %w", label, err)
	}
	line = append(line, '\n')
	written := make(chan error, 1)
	go func() { _, err := pr.stdin.Write(line); written <- err }()

	timer := time.NewTimer(p.opts.Timeout)
	defer timer.Stop()
	var raw []byte
	select {
	case <-ctx.Done():
		pr.broken = true
		return nil, ctx.Err()
	case <-timer.C:
		pr.broken = true
		return nil, fmt.Errorf("%w: %s after %s", ErrTimeout, label, p.opts.Timeout)
	case l, ok := <-pr.lines:
		if !ok {
			pr.broken = true
			<-pr.waited
			return nil, fmt.Errorf("%w: %s: %v; stderr tail: %s", ErrExited, label, pr.waitErr, pr.stderr.String())
		}
		raw = l
	}
	if err := <-written; err != nil {
		pr.broken = true
		return nil, fmt.Errorf("%w: %s: write: %v", ErrProtocol, label, err)
	}
	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		pr.broken = true
		return nil, fmt.Errorf("%w: %s: bad response line: %v: %.200q", ErrProtocol, label, err, raw)
	}
	if string(resp.ID) != strconv.FormatUint(id, 10) {
		pr.broken = true
		return nil, fmt.Errorf("%w: %s: response id %s, want %d", ErrProtocol, label, resp.ID, id)
	}
	return &resp, nil
}

type proc struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	lines   chan []byte // closed at stdout EOF
	waited  chan struct{}
	waitErr error
	stderr  *tail
	broken  bool
}

func (p *Pool) spawn() (*proc, error) {
	cmd := exec.Command(p.opts.Python, "-I", p.opts.Script)
	cmd.Env = append(os.Environ(), p.opts.Env...)
	pr := &proc{cmd: cmd, lines: make(chan []byte, 1), waited: make(chan struct{}), stderr: &tail{max: 8 << 10}}
	cmd.Stderr = pr.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("oracle: start %s: %w", p.opts.Python, err)
	}
	pr.stdin = stdin
	go func() {
		r := bufio.NewReaderSize(stdout, 1<<16)
		for {
			l, err := r.ReadBytes('\n')
			if err != nil {
				break
			}
			pr.lines <- l
		}
		close(pr.lines)
		pr.waitErr = cmd.Wait()
		close(pr.waited)
	}()
	return pr, nil
}

func (pr *proc) kill() {
	_ = pr.cmd.Process.Kill()
	for range pr.lines {
	}
	<-pr.waited
}

func (pr *proc) stop() {
	_ = pr.stdin.Close()
	select {
	case <-pr.waited:
	case <-time.After(2 * time.Second):
		pr.kill()
	}
}

// tail keeps the last max bytes written (the process's stderr, for crash reports).
type tail struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if len(t.buf) > t.max {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.max:]...)
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("oracle: go.mod not found above the working directory")
		}
		dir = parent
	}
}
