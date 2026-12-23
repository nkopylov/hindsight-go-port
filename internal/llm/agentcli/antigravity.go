package agentcli

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

const agyMissing = "agy CLI not found on PATH.\n\n" +
	"To set up the Antigravity provider:\n" +
	"1. Install the Antigravity CLI (https://antigravity.google)\n" +
	"2. Log in once by running: agy\n" +
	"3. Verify: agy models"

// agySettings denies every permission namespace of agy 1.5.15.
const agySettings = `{"toolPermission": "strict", "permissions": {"deny": ["read_file(*)", "write_file(*)", "read_url(*)", ` +
	`"execute_url(*)", "download_url(*)", "command(*)", "unsandboxed(*)", "mcp(*)"]}}`

var agyWorkspace = scratch{prefix: "hindsight-antigravity-ws-"}

// Antigravity is the provider of a Google AI subscription, through agy.
type Antigravity struct {
	base
	binary string
	opts   Options
}

// NewAntigravity finds the program on PATH; its absence is an error.
func NewAntigravity(o Options) (*Antigravity, error) {
	warnEffort("antigravity", o)
	path, err := exec.LookPath("agy")
	if err != nil {
		return nil, runtimeError(agyMissing)
	}
	slog.Info(fmt.Sprintf("antigravity: using CLI at %s (model=%s)", path, o.Model))
	a := &Antigravity{binary: path, opts: o}
	a.base = base{provider: "antigravity", title: "antigravity", stage: "antigravity", model: o.Model, attempt: a.run}
	return a, nil
}

// VerifyConnection is the startup probe.
func (a *Antigravity) VerifyConnection(ctx context.Context) error {
	return a.verify(ctx, "test", "Failed to verify antigravity connection")
}

func (a *Antigravity) run(ctx context.Context, p llm.CallParams) (turn, error) {
	workspace, err := agyWorkspace.dir()
	if err != nil {
		return turn{}, err
	}
	argv := []string{a.binary, "--input-format", "stream-json", "--output-format", "stream-json", "--disable-slash-commands",
		"--settings", agySettings}
	if a.opts.Model != "" {
		argv = append(argv, "--model", a.opts.Model)
	}
	schema := providerSchema(p)
	if schema != nil {
		s, err := dumps(schema)
		if err != nil {
			return turn{}, err
		}
		argv = append(argv, "--json-schema", s)
	}
	input, err := dumps(llm.Object("event", "user", "message", llm.Object("role", "user", "content", flatten(p.Messages)+schemaInstruction(p))))
	if err != nil {
		return turn{}, err
	}
	// The hooks of the operator's hooks.json run in headless mode too; Hindsight's own skip themselves under this variable.
	env := environ([]string{"NO_COLOR=1", "HINDSIGHT_DISABLE_HOOKS=1"})
	out, err := runTimed(ctx, "agy", a.opts.Timeout, argv, workspace, env, input+"\n")
	if err != nil {
		return turn{}, err
	}

	var found *agyResult
	for line := range strings.SplitSeq(out.stdout, "\n") {
		f, ok := jsonLine(line)
		if !ok || get(f.m, "event") != "result" || get(f.m, "result") == nil {
			continue
		}
		if r, ok := readAgyResult(f.object("result")); ok {
			found = &r
		}
	}
	if found == nil {
		return turn{}, runtimeError(fmt.Sprintf("agy exited with %d and no result: %s", out.code, out.detail()))
	}
	if found.status != "SUCCESS" {
		msg := "agy reported an error: " + cmp.Or(found.failure, found.status)
		if strings.Contains(strings.ToLower(found.failure), "authentication") {
			return turn{}, &llm.AuthError{Msg: msg + ". Run `agy` once as the user running Hindsight and sign in."}
		}
		return turn{}, runtimeError(msg)
	}
	// The reply text can hold the JSON twice; the validated object is the answer.
	reply := found.response
	if schema != nil && found.structured != nil {
		if reply, err = dumps(found.structured); err != nil {
			return turn{}, err
		}
	}
	return turn{text: reply, usage: found.usage, finishReason: "stop"}, nil
}

type agyResult struct {
	status, response, failure string
	structured                any
	usage                     llm.TokenUsage
}

func readAgyResult(f *fields) (agyResult, bool) {
	u := f.object("usage")
	r := agyResult{status: f.str("status"), response: f.str("response"), failure: f.str("error"),
		structured: get(f.m, "structured_output"), usage: tokens(u.int("input_tokens"), u.int("output_tokens"))}
	return r, !f.bad && !u.bad
}
