package agentcli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const cursorMissing = "cursor-agent CLI not found on PATH.\n\n" +
	"To set up the Cursor provider:\n" +
	"1. Install the CLI: curl https://cursor.com/install -fsS | bash\n" +
	"2. Log in: cursor-agent login (or set CURSOR_API_KEY / HINDSIGHT_API_LLM_API_KEY)\n" +
	"3. Verify: cursor-agent --version"

// cursorTools are the tools cursor-agent 2026.09.15 has. Its configuration knows no wildcard, so a tool that is
// not listed is allowed.
var cursorTools = []string{"Shell", "AwaitShell", "Read", "Write", "Delete", "StrReplace", "EditNotebook", "Grep", "Glob",
	"ReadLints", "WebSearch", "WebFetch", "Task", "TodoWrite", "GetDynamicTools", "CallDynamicTool", "FetchMcpResource",
	"CreateGoal", "UpdateGoal", "GenerateImage"}

var (
	cursorWorkspace = scratch{prefix: "hindsight-cursor-ws-"}
	cursorConfig    = scratch{prefix: "hindsight-cursor-cfg-", file: "cli-config.json",
		content: `{"version": 1, "permissions": {"allow": [], "deny": ["` + strings.Join(cursorTools, `(*)", "`) + `(*)"]}}`}
)

// Options are a provider's construction values.
type Options struct {
	APIKey, BaseURL, Model string
	ReasoningEffort        *string
	// Timeout is the per-attempt cap in seconds; claude-code has none.
	Timeout float64
	// Settings is claude-code's settings file.
	Settings string
}

// Cursor is the provider of a Cursor subscription, through cursor-agent.
type Cursor struct {
	base
	binary string
	opts   Options
}

// NewCursor finds the program on PATH; its absence is an error.
func NewCursor(o Options) (*Cursor, error) {
	warnEffort("cursor", o)
	c := &Cursor{opts: o}
	for _, name := range []string{"cursor-agent", "agent"} {
		if path, err := exec.LookPath(name); err == nil {
			c.binary = path
			break
		}
	}
	if c.binary == "" {
		return nil, runtimeError(cursorMissing)
	}
	slog.Info(fmt.Sprintf("cursor: using CLI at %s (model=%s)", c.binary, o.Model))
	c.base = base{provider: "cursor", title: "cursor", stage: "cursor", model: o.Model, attempt: c.run}
	return c, nil
}

func warnEffort(provider string, o Options) {
	if o.ReasoningEffort != nil {
		slog.Warn("reasoning_effort=" + pyval.Repr(*o.ReasoningEffort) + " is ignored: the " + provider + " provider " +
			"has no reasoning-effort control. Remove the setting or switch provider to apply it.")
	}
}

// VerifyConnection is the startup probe.
func (c *Cursor) VerifyConnection(ctx context.Context) error {
	return c.verify(ctx, "test", "Failed to verify cursor connection")
}

func (c *Cursor) run(ctx context.Context, p llm.CallParams) (turn, error) {
	workspace, err := cursorWorkspace.dir()
	if err != nil {
		return turn{}, err
	}
	config, err := cursorConfig.dir()
	if err != nil {
		return turn{}, err
	}
	argv := []string{c.binary, "-p", "--output-format", "json", "--trust", "--mode", "ask"}
	if c.opts.Model != "" {
		argv = append(argv, "--model", c.opts.Model)
	}
	env := []string{"NO_COLOR=1", "CURSOR_CONFIG_DIR=" + config}
	if c.opts.APIKey != "" {
		env = append(env, "CURSOR_API_KEY="+c.opts.APIKey)
	}
	out, err := runTimed(ctx, "cursor-agent", c.opts.Timeout, argv, workspace, environ(env), flatten(p.Messages)+schemaInstruction(p))
	if err != nil {
		return turn{}, err
	}
	if out.code != 0 {
		return turn{}, cursorError(fmt.Sprintf("cursor-agent exited with %d: %s", out.code, out.detail()))
	}
	var found bool
	var reply string
	var failed bool
	var usage llm.TokenUsage
	for line := range strings.SplitSeq(out.stdout, "\n") {
		f, ok := jsonLine(strings.TrimSpace(line))
		if !ok || get(f.m, "type") != "result" {
			continue
		}
		result, isError, subtype, u := f.str("result"), f.bool("is_error"), f.str("subtype"), f.object("usage")
		in, outTokens := u.int("inputTokens"), u.int("outputTokens")
		if f.bad || u.bad {
			continue
		}
		found, reply, failed, usage = true, result, isError, tokens(in, outTokens)
		if failed {
			reply = cmp.Or(result, subtype)
		}
	}
	switch {
	case !found:
		return turn{}, runtimeError("cursor-agent produced no result object: " + firstRunes(out.stdout, 2000))
	case failed:
		return turn{}, cursorError("cursor-agent reported an error: " + reply)
	}
	return turn{text: reply, usage: usage, finishReason: "stop"}, nil
}

func cursorError(msg string) error {
	if strings.Contains(strings.ToLower(msg), "blocked under the model provider's usage guidelines") {
		return &llm.ContentPolicyError{Msg: msg}
	}
	return runtimeError(msg)
}

// runTimed is run with the per-attempt cap.
func runTimed(ctx context.Context, name string, timeout float64, argv []string, dir string, env []string, input string) (output, error) {
	actx, cancel := context.WithTimeout(ctx, seconds(timeout))
	defer cancel()
	out, err := run(actx, argv, dir, env, input)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		secs, _ := pyfmt.Repr(timeout)
		return out, &llm.TransportError{Class: "TimeoutError", Err: err, Msg: name + " did not answer within " + secs + "s. Raise " +
			"HINDSIGHT_API_LLM_TIMEOUT / HINDSIGHT_API_REFLECT_LLM_TIMEOUT: an agent CLI turn is slower than a chat-completions request."}
	}
	return out, err
}

// detail is the end of what a failed program wrote.
func (o output) detail() string {
	s := cmp.Or(strings.TrimSpace(o.stderr), strings.TrimSpace(o.stdout))
	if r := []rune(s); len(r) > 2000 {
		return string(r[len(r)-2000:])
	}
	return s
}

func firstRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func jsonLine(line string) (*fields, bool) {
	if !strings.HasPrefix(line, "{") {
		return nil, false
	}
	v, err := pyjson.LoadsString(line)
	if err != nil {
		return nil, false
	}
	return fieldsOf(v), true
}

func tokens(in, out int64) llm.TokenUsage {
	return llm.TokenUsage{InputTokens: in, OutputTokens: out, TotalTokens: in + out}
}

// flatten is the conversation as one prompt: the program takes no system message and no earlier turns.
func flatten(messages []llm.Message) string {
	var parts []string
	for _, m := range messages {
		content := openaicompat.PyStr(m.ContentValue())
		switch {
		case m.Parts == nil && content == "":
		case m.Role == "assistant":
			parts = append(parts, "[Previous assistant response: "+content+"]")
		default:
			parts = append(parts, content)
		}
	}
	return strings.Join(parts, "\n\n")
}
