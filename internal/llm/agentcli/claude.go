package agentcli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// claudeSDKVersion is the Claude Agent SDK whose protocol claudeproto.go speaks.
const claudeSDKVersion = "0.2.189"

const claudeMissing = "Claude Code not found. Install with:\n" +
	"  npm install -g @anthropic-ai/claude-code\n" +
	"\nIf already installed locally, try:\n" +
	"  export PATH=\"$HOME/node_modules/.bin:$PATH\"\n" +
	"\nOr provide the path via ClaudeAgentOptions:\n" +
	"  ClaudeAgentOptions(cli_path='/path/to/claude')"

var claudeEfforts = []string{"high", "low", "max", "medium", "xhigh"}

var claudeConfig = scratch{prefix: "hindsight-claude-code-"}

// Claude is the provider of a Claude subscription, through the claude program.
type Claude struct {
	base
	opts Options
	hint string
	// Now is the clock that places the reset time of a subscription limit.
	Now func() time.Time
}

// NewClaude checks the settings; the program and its login are first needed by a call.
func NewClaude(o Options) (*Claude, error) {
	o.APIKey = strings.TrimSpace(o.APIKey)
	if e := o.ReasoningEffort; e != nil && !slices.Contains(claudeEfforts, *e) {
		slog.Warn("reasoning_effort=" + pyval.Repr(*e) + " is ignored: the claude-code provider accepts " + strings.Join(claudeEfforts, ", ") + ".")
		o.ReasoningEffort = nil
	}
	c := &Claude{Now: clock.Real{}.Now}
	auth := "claude auth login"
	c.hint = "Run 'claude auth login', or set HINDSIGHT_API_LLM_API_KEY to a token from 'claude setup-token'."
	if o.APIKey != "" {
		auth = "CLAUDE_CODE_OAUTH_TOKEN from config"
		c.hint = "The configured Claude Code API key was rejected. Generate a new token with " +
			"'claude setup-token' and update HINDSIGHT_API_LLM_API_KEY (or the bank/operation LLM key)."
	}
	if o.Settings != "" {
		o.Settings = expandHome(o.Settings)
		if fi, err := os.Stat(o.Settings); err != nil || !fi.Mode().IsRegular() {
			return nil, runtimeError("HINDSIGHT_API_LLM_CLAUDE_CODE_SETTINGS points at " + o.Settings + ", which is not a file.")
		}
		auth = "settings file " + o.Settings
		c.hint = "The key from the apiKeyHelper in " + o.Settings + " was rejected. Check the helper's output."
	}
	slog.Info("Claude Code: Using Claude Agent SDK (authentication via " + auth + ")")
	slog.Warn("Claude Code provider runs automated model calls on your Claude subscription, which may " +
		"conflict with Anthropic's terms. Read the notice before using it beyond personal local " +
		"development, and prefer the 'anthropic' provider with an API key for servers: " +
		"https://hindsight.ai/oss/developer/models#claude-code-setup-claude-promax")
	c.opts = o
	c.base = base{provider: "claude-code", title: "Claude Code", stage: "claude_code", model: o.Model, attempt: c.run, final: c.authFailed}
	return c, nil
}

func expandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, path[1:])
}

// VerifyConnection is the startup probe.
func (c *Claude) VerifyConnection(ctx context.Context) error {
	return c.verify(ctx, "test", "Failed to verify Claude Code connection")
}

// authFailed tells a login problem by its words, as the program has no code for it.
func (c *Claude) authFailed(err error) (error, bool) {
	text := strings.ToLower(err.Error())
	if !strings.Contains(text, "auth") && !strings.Contains(text, "login") && !strings.Contains(text, "credential") {
		return nil, false
	}
	return &openaicompat.VerifyError{Msg: "Claude Code authentication failed: " + err.Error() + "\n\n" + c.hint, Err: err}, true
}

func (c *Claude) run(ctx context.Context, p llm.CallParams) (turn, error) {
	var system, prompt string
	var chars int64
	for _, m := range p.Messages {
		content := openaicompat.PyStr(m.ContentValue())
		chars += int64(utf8.RuneCountInString(content))
		switch m.Role {
		case "system":
			system = appendPart(system, content)
		case "user":
			prompt = appendPart(prompt, content)
		case "assistant":
			prompt += "\n\n[Previous assistant response: " + content + "]"
		}
	}
	reply, usage, err := c.query(ctx, system, prompt+schemaInstruction(p))
	if err != nil {
		return turn{}, err
	}
	if usage == nil {
		return turn{text: reply, usage: tokens(chars/4, int64(utf8.RuneCountInString(reply))/4)}, nil
	}
	n := func(key string) int64 { v, _ := laxInt(get(usage, key)); return v }
	read := n("cache_read_input_tokens")
	u := tokens(n("input_tokens")+read+n("cache_creation_input_tokens"), n("output_tokens"))
	u.CachedTokens = read
	return turn{text: reply, usage: u}, nil
}

func appendPart(s, part string) string {
	if s == "" {
		return part
	}
	return s + "\n\n" + part
}

func (c *Claude) argv(binary, system string) []string {
	argv := []string{binary, "--output-format", "stream-json", "--verbose", "--system-prompt", system, "--tools", "", "--max-turns", "1"}
	if c.opts.Model != "" {
		argv = append(argv, "--model", c.opts.Model)
	}
	if c.opts.Settings != "" {
		argv = append(argv, "--settings", c.opts.Settings)
	}
	return append(argv, "--setting-sources=", "--input-format", "stream-json")
}

// env points the program at an empty configuration directory. The empty secure-storage variable makes it find
// the login of `claude auth login` all the same; with a token it is left out, as a stored login would win.
func (c *Claude) env(config string) []string {
	set := []string{"CLAUDE_CODE_ENTRYPOINT=sdk-py", "CLAUDE_CONFIG_DIR=" + config, "CLAUDE_AGENT_SDK_VERSION=" + claudeSDKVersion, "PWD=" + config}
	if c.opts.APIKey != "" {
		set = append(set, "CLAUDE_CODE_OAUTH_TOKEN="+c.opts.APIKey)
	} else {
		set = append(set, "CLAUDE_SECURESTORAGE_CONFIG_DIR=")
	}
	if e := c.opts.ReasoningEffort; e != nil {
		set = append(set, "CLAUDE_CODE_EFFORT_LEVEL="+*e)
	}
	const states = "CLAUDE_CODE_SDK_READS_SESSION_STATE"
	if !slices.ContainsFunc(os.Environ(), func(kv string) bool { n, _, _ := strings.Cut(kv, "="); return strings.EqualFold(n, states) }) {
		set = append(set, states+"=1")
	}
	return environ(set, "CLAUDECODE", "CLAUDE_AGENT_SDK_DERIVED_CLIENT_APP")
}

func claudeBinary() (string, error) {
	if path, err := exec.LookPath("claude"); err == nil {
		return path, nil
	}
	home, _ := os.UserHomeDir()
	for _, path := range []string{home + "/.npm-global/bin/claude", "/usr/local/bin/claude", home + "/.local/bin/claude",
		home + "/node_modules/.bin/claude", home + "/.yarn/bin/claude", home + "/.claude/local/claude"} {
		if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
			return path, nil
		}
	}
	return "", openaicompat.PyError("CLINotFoundError", claudeMissing)
}

// resultError is the error of a result the program marked as failed.
func (c *Claude) resultError(detail string) error {
	msg := "Claude Code reported an error: " + detail
	if strings.Contains(strings.ToLower(msg), "anthropic.com/legal/aup") {
		return &llm.ContentPolicyError{Msg: msg}
	}
	if at, ok := limitResetAt(msg, c.Now()); ok {
		return &llm.RateLimitResetError{RetryAt: at, Msg: msg}
	}
	return runtimeError(msg)
}

// limitReset is the reset clause of a subscription limit: "session limit · resets 12:20am (UTC)",
// "limit · resets Oct 9, 5pm (Europe/Rome)".
var limitReset = regexp.MustCompile(`(?i)\blimit\b.*?\bresets\s+(?:([A-Z][a-z]{2})\s+(\d{1,2}),?\s+(?:at\s+)?)?` +
	`(\d{1,2})(?::(\d{2}))?\s*(am|pm)\s*\(([^)]+)\)`)

// limitResetAt is when the limit msg names reopens: a time without a date is its next occurrence.
func limitResetAt(msg string, now time.Time) (time.Time, bool) {
	m := limitReset.FindStringSubmatch(msg)
	if m == nil {
		return time.Time{}, false
	}
	zone := strings.TrimSpace(m[6])
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "" || zone == "Local" {
		return time.Time{}, false
	}
	hour, _ := strconv.Atoi(m[3])
	minute, _ := strconv.Atoi(m[4])
	if hour %= 12; strings.EqualFold(m[5], "pm") {
		hour += 12
	}
	if minute > 59 {
		return time.Time{}, false
	}
	local := now.In(loc)
	year, month, day := local.Date()
	if m[1] == "" {
		at := time.Date(year, month, day, hour, minute, 0, 0, loc)
		if !at.After(local) {
			at = time.Date(year, month, day+1, hour, minute, 0, 0, loc)
		}
		return at.UTC(), true
	}
	named, err := time.Parse("Jan", strings.ToUpper(m[1][:1])+strings.ToLower(m[1][1:]))
	if err != nil {
		return time.Time{}, false
	}
	day, _ = strconv.Atoi(m[2])
	at := time.Date(year, named.Month(), day, hour, minute, 0, 0, loc)
	if at.Day() == day && !at.After(local) {
		at = time.Date(year+1, named.Month(), day, hour, minute, 0, 0, loc)
	}
	return at.UTC(), at.Day() == day
}

func resultDetail(f *fields) string {
	result, _ := get(f.m, "result").(string)
	if s := strings.TrimSpace(result); s != "" {
		return s
	}
	if s, _ := get(f.m, "subtype").(string); s != "" {
		return s
	}
	return "unknown error"
}

func processError(code int) error {
	return openaicompat.PyError("ProcessError",
		fmt.Sprintf("Command failed with exit code %d (exit code: %d)\nError output: Check stderr output for details", code, code))
}
