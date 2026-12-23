package agentcli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const (
	copilotCleanupTimeout = 2 * time.Second
	copilotSignIn         = "Start Copilot CLI and sign in, or set COPILOT_GITHUB_TOKEN, GH_TOKEN, or GITHUB_TOKEN."
)

var copilotEfforts = []string{"high", "low", "max", "medium", "xhigh"}

// Copilot is the provider of a GitHub Copilot subscription, through the runtime of the Copilot SDK 1.0.35. The
// process has one runtime per URL (one of its own without a URL), and a call is a session in it.
type Copilot struct {
	base
	opts    Options
	runtime *copilotRuntime
}

// NewCopilot checks the settings and that a login can be there; the runtime starts with the first call. A
// missing login is an *llm.UnavailableError.
func NewCopilot(o Options) (*Copilot, error) {
	if e := o.ReasoningEffort; e != nil && *e == "none" {
		o.ReasoningEffort = nil
	} else if e != nil && !slices.Contains(copilotEfforts, *e) {
		return nil, openaicompat.PyError("ValueError", "Unsupported GitHub Copilot reasoning effort "+pyval.Repr(*e)+
			". Use one of: "+strings.Join(copilotEfforts, ", ")+", or leave it unset.")
	}
	url := strings.TrimRight(strings.TrimSpace(o.BaseURL), "/")
	if url == "https://api.openai.com/v1" {
		slog.Info("Ignoring the OpenAI template base URL for the github-copilot provider")
		url = ""
	}
	rt, err := sharedCopilot(url)
	if err != nil {
		return nil, err
	}
	c := &Copilot{opts: o, runtime: rt}
	c.base = base{provider: "github-copilot", title: "GitHub Copilot", stage: "github_copilot", model: o.Model,
		attempt: c.run, check: c.checkReply, final: copilotFinal}
	return c, nil
}

// VerifyConnection is the startup probe.
func (c *Copilot) VerifyConnection(ctx context.Context) error {
	const failed = "GitHub Copilot connection verification failed"
	if _, err := c.runtime.started(ctx); err != nil {
		return &openaicompat.VerifyError{Msg: failed + ": " + err.Error(), Err: err}
	}
	return c.verify(ctx, "Reply with exactly: ok", failed)
}

func (c *Copilot) checkReply(p llm.CallParams, t turn) error {
	switch {
	case t.text == "" && t.finishReason == "content_filter":
		return &llm.ContentPolicyError{Msg: fmt.Sprintf("GitHub Copilot blocked the request (model=%s, scope=%s, "+
			"finish_reason=content_filter); not retrying", c.opts.Model, p.Scope)}
	case t.text == "" && p.ResponseFormat == nil:
		return runtimeError("GitHub Copilot returned an empty response")
	}
	return nil
}

func contains(err error, markers ...string) bool {
	text := strings.ToLower(err.Error())
	return slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(text, m) })
}

// copilotConfigError is a request the runtime refuses the same way every time: a model it does not have.
func copilotConfigError(err error) bool {
	return contains(err, "model") && contains(err, "is not available", "unknown model", "not found", "invalid model", "unsupported model")
}

func copilotFinal(err error) (error, bool) {
	var msg string
	switch {
	case copilotConfigError(err):
		msg = "GitHub Copilot rejected the request configuration: " + err.Error()
	case contains(err, "not authenticated", "authentication failed", "unauthorized", "sign in", "login required", "invalid token"):
		msg = "GitHub Copilot authentication failed. " + copilotSignIn + " HINDSIGHT_API_LLM_API_KEY is not used by this provider."
	case contains(err, "quota", "usage limit", "weekly limit", "ai credits"):
		msg = "GitHub Copilot usage limit reached: " + err.Error()
	default:
		return nil, false
	}
	return &openaicompat.VerifyError{Msg: msg, Err: err}, true
}

// copilotBroken is a failure after which the runtime is not trusted with another call.
func copilotBroken(err error) bool {
	if copilotConfigError(err) {
		return false
	}
	var rpc *rpcError
	return errors.As(err, &rpc) || errors.Is(err, context.DeadlineExceeded) || llm.PyClassOf(err) == "ProcessExitedError" ||
		contains(err, "client not connected", "process exited", "connection closed", "connection lost", "broken pipe",
			"transport closed", "unexpected eof")
}

// run answers in a session of its own, which is deleted afterwards. The timeout covers the start of the runtime too.
func (c *Copilot) run(ctx context.Context, p llm.CallParams) (turn, error) {
	actx, cancel := context.WithTimeout(ctx, seconds(c.opts.Timeout))
	defer cancel()
	t, err := c.session(actx, p)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		err = &llm.TransportError{Class: "TimeoutError", Err: err,
			Msg: "GitHub Copilot attempt exceeded " + strconv.FormatFloat(c.opts.Timeout, 'g', -1, 64) + "s"}
	}
	return t, err
}

func (c *Copilot) session(ctx context.Context, p llm.CallParams) (turn, error) {
	conn, err := c.runtime.started(ctx)
	if err != nil {
		return turn{}, err
	}
	system, prompt, err := copilotPrompt(p.Messages)
	if err != nil {
		return turn{}, err
	}
	if s := providerSchema(p); s != nil {
		system += "\n\nRespond with only valid JSON matching this schema, no prose and no code fence:\n" + openaicompat.CompactJSON(s)
	}

	s := conn.open(ids.NewUUID().String())
	defer conn.forget(s)
	response, err := s.ask(ctx, c.createParams(system), prompt)
	if err != nil && (ctx.Err() != nil || copilotBroken(err)) {
		c.runtime.invalidate(conn, err.Error())
		return turn{}, err
	}
	if s.created {
		if cerr := s.close(ctx); cerr != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Failed to clean up transient Copilot session %s: %s", s.id, cerr))
			c.runtime.invalidate(conn, "transient session cleanup timed out or failed")
		}
	}
	if err != nil {
		return turn{}, err
	}
	return s.turn(response), nil
}

func (c *Copilot) createParams(system string) *pyjson.OrderedMap {
	p := pyjson.NewOrderedMap()
	if c.opts.Model != "" {
		p.Set("model", c.opts.Model)
	}
	if c.opts.ReasoningEffort != nil {
		p.Set("reasoningEffort", *c.opts.ReasoningEffort)
	}
	for k, v := range llm.Object(
		"isExperimentalMode", false,
		"tools", []any{},
		"systemMessage", llm.Object("mode", "replace", "content", system),
		"availableTools", []any{},
		"requestPermission", false,
		"requestElicitation", false,
		"requestExitPlanMode", false,
		"requestAutoModeSwitch", false,
		"streaming", false,
		"includeSubAgentStreamingEvents", false,
		"enableSessionTelemetry", false,
		"enableFileChangeTracking", false,
		"mcpOAuthTokenStorage", "in-memory",
		"embeddingCacheStorage", "in-memory",
		"envValueMode", "direct",
		"customAgentsLocalOnly", true,
		"enableConfigDiscovery", false,
		"skipEmbeddingRetrieval", true,
		"enableOnDemandInstructionDiscovery", false,
		"enableFileHooks", false,
		"enableHostGitOperations", false,
		"enableSessionStore", false,
		"enableSkills", false,
		"memory", llm.Object("enabled", false),
	).All() {
		p.Set(k, v)
	}
	return p
}

// copilotPrompt is the conversation as a system message and one prompt: a lone user message as it is, anything
// else as JSON.
func copilotPrompt(messages []llm.Message) (system, prompt string, err error) {
	var systems []string
	var turns []llm.Message
	for _, m := range messages {
		switch {
		case m.Role != "system":
			turns = append(turns, m)
		case m.Parts == nil && m.Content != "":
			systems = append(systems, m.Content)
		}
	}
	system = strings.TrimSpace(strings.Join(systems, "\n\n"))
	if system == "" {
		system = "Act as a stateless language-model backend and follow the supplied conversation."
	}
	if len(turns) == 1 && turns[0].Role == "user" && turns[0].Parts == nil {
		return system, turns[0].Content, nil
	}
	list := make([]any, len(turns))
	for i, m := range turns {
		list[i] = llm.Object("role", m.Role, "content", m.ContentValue())
	}
	s, err := pyjson.Dumps(list, pyjson.Options{})
	return system, "Continue the conversation represented by the JSON messages below. Produce only the next assistant turn.\n\n" +
		"<conversation_messages>" + s + "</conversation_messages>", err
}
