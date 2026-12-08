package drivertest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
)

// Serve is the Go driver process: it brings the engine up the way the server does (configuration
// from environ, the embedding dimension probe, the schema, the pool), writes Ready, then answers one
// Response per Request line until in ends.
func Serve(ctx context.Context, environ []string, in io.Reader, out io.Writer) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	e, err := start(ctx, environ)
	if err != nil {
		_ = enc.Encode(Ready{Error: err.Error()})
		return err
	}
	defer e.Engine.Close()
	if err := enc.Encode(Ready{Ready: true, Impl: "go"}); err != nil {
		return err
	}
	return Loop(ctx, e, in, out)
}

func start(ctx context.Context, environ []string) (*Env, error) {
	cfg, err := config.Load(environ)
	if err != nil {
		return nil, err
	}
	clk, err := clock.FromEnv()
	if err != nil {
		return nil, err
	}
	s := &cfg.Static
	auth, err := apikey.FromEnv(environ, s.DatabaseSchema)
	if err != nil {
		return nil, err
	}
	emb, err := embeddings.Open(ctx, s, environ)
	if err != nil {
		return nil, err
	}
	actions, err := schema.Startup(ctx, schema.URL(s, s.DatabaseURL), schema.OptionsFromConfig(s, emb.Dimension()))
	if err != nil {
		return nil, err
	}
	slog.Info(fmt.Sprintf("Schema startup: %v (dimension %d, %s)", actions, emb.Dimension(), emb.ModelID()))
	p, err := pool.Open(ctx, pool.OptionsFromConfig(s, s.DatabaseURL, emb.ModelID()))
	if err != nil {
		return nil, err
	}
	env := &Env{Engine: engine.New(cfg, p, auth, clk), Clock: clk, RC: &engine.RequestContext{Internal: true},
		Embeddings: emb}
	if err := verifyStartupLLM(ctx, env); err != nil {
		env.Engine.Close()
		return nil, err
	}
	return env, nil
}

// Loop answers requests from in until EOF.
func Loop(ctx context.Context, e *Env, in io.Reader, out io.Writer) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 1<<28)
	for sc.Scan() {
		var req Request
		var resp Response
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.UseNumber()
		if err := dec.Decode(&req); err != nil {
			resp = Response{Status: StatusError, ErrorClass: "ProtocolError", ErrorMsg: err.Error()}
		} else {
			slog.Info("step " + req.Step + ": " + req.Op)
			resp = Execute(ctx, e, &req)
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

// Execute runs one request.
func Execute(ctx context.Context, e *Env, req *Request) Response {
	calls := []Call{{Op: req.Op, Args: req.Args}}
	inTx := req.Tx
	if req.Op == OpTx {
		calls, inTx = req.Calls, true
	}
	ops := make([]Op, len(calls))
	for i, c := range calls {
		if ops[i] = lookup(c.Op); ops[i] == nil {
			return Response{Status: StatusNotImplemented, ErrorMsg: "no Go implementation of " + c.Op}
		}
	}
	results := make([]any, len(calls))
	run := func(ctx context.Context, env *Env) error {
		for i, c := range calls {
			args, err := Decode(map[string]any(c.Args))
			if err != nil {
				return err
			}
			am, _ := args.(map[string]any)
			if am == nil {
				am = map[string]any{}
			}
			if results[i], err = ops[i](ctx, env, am); err != nil {
				return err
			}
		}
		return nil
	}
	var err error
	if inTx {
		err = e.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
			env := *e
			env.Conn = c
			return run(ctx, &env)
		})
	} else {
		err = run(ctx, e)
	}
	if errors.Is(err, ErrNotImplemented) {
		return Response{Status: StatusNotImplemented, ErrorMsg: err.Error()}
	}
	if err != nil {
		return Response{Status: StatusError, ErrorClass: ErrorClass(err), ErrorMsg: err.Error()}
	}
	res := any(results[0])
	if req.Op == OpTx {
		res = results
	}
	b, err := json.Marshal(res)
	if err != nil {
		return Response{Status: StatusError, ErrorClass: "DriverEncodeError", ErrorMsg: err.Error()}
	}
	return Response{Status: StatusOK, Result: b}
}
