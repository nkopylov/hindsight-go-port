package agentcli

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// maxClaudeLine is the longest message the SDK takes, in characters.
const maxClaudeLine = 1024 * 1024

var errClaudeInitialize = openaicompat.PyError("Exception", "Control request timeout: initialize")

// claudeInitializeLeast is the shortest wait for the answer to "initialize".
var claudeInitializeLeast = time.Minute

func claudeInitializeTimeout() time.Duration {
	ms, _ := strconv.Atoi(os.Getenv("CLAUDE_CODE_STREAM_CLOSE_TIMEOUT"))
	return max(time.Duration(ms)*time.Millisecond, claudeInitializeLeast)
}

// query asks claude one question over the stream-json protocol of the Agent SDK, a JSON object per line both
// ways: an "initialize" control request, its answer, the user message, then the messages of the run until the
// program ends. It returns the assistant's text and the usage of the result (nil: none).
func (c *Claude) query(ctx context.Context, system, prompt string) (reply string, usage *pyjson.OrderedMap, err error) {
	binary, err := claudeBinary()
	if err != nil {
		return "", nil, err
	}
	config, err := claudeConfig.dir()
	if err != nil {
		return "", nil, err
	}
	requestID := "req_1_" + ids.NewHex()[:8]
	initialize, err := dumps(llm.Object("type", "control_request", "request_id", requestID,
		"request", llm.Object("subtype", "initialize", "hooks", nil)))
	if err != nil {
		return "", nil, err
	}
	question, err := dumps(llm.Object("type", "user", "session_id", "",
		"message", llm.Object("role", "user", "content", prompt), "parent_tool_use_id", nil))
	if err != nil {
		return "", nil, err
	}

	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := command(runCtx, c.argv(binary, system), config, c.env(config))
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", nil, err
	}
	if err := start(cmd); err != nil {
		return "", nil, openaicompat.PyError("CLIConnectionError", "Failed to start Claude Code: "+err.Error())
	}
	ended := false
	defer func() {
		if !ended {
			// A program that reported an error ends by itself; one that does not is killed.
			_ = stdin.Close()
			t := time.AfterFunc(exitGrace, func() { cancel(nil) })
			_, _ = io.Copy(io.Discard, stdout)
			_ = reap(cmd)
			t.Stop()
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if errors.Is(context.Cause(runCtx), errClaudeInitialize) {
			err = errClaudeInitialize
		}
	}()
	// A descendant in a group of its own can hold the output open after the kill.
	defer context.AfterFunc(runCtx, func() { time.Sleep(exitGrace); _ = stdout.Close() })()
	timer := time.AfterFunc(claudeInitializeTimeout(), func() { cancel(errClaudeInitialize) })
	defer timer.Stop()
	// A program that ends early breaks the pipe; its exit status says why.
	_, _ = io.WriteString(stdin, initialize+"\n")

	run := claudeRun{owner: c}
	initialized := false
	lines := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, rerr := readClaudeLine(lines)
		if errors.Is(rerr, errClaudeLine) {
			return "", nil, rerr
		}
		msg, perr := parseClaudeLine(line)
		if perr != nil && rerr == nil {
			return "", nil, perr
		}
		if msg != nil {
			switch get(msg, "type") {
			case "control_response":
				resp := get(msg, "response")
				if initialized || get(resp, "request_id") != requestID {
					break
				}
				if get(resp, "subtype") == "error" {
					text, ok := get(resp, "error").(string)
					if !ok {
						text = "Unknown error"
					}
					return "", nil, openaicompat.PyError("Exception", text)
				}
				initialized = true
				timer.Stop()
				go func() {
					_, _ = io.WriteString(stdin, question+"\n")
					_ = stdin.Close()
				}()
			case "control_request":
				if !initialized {
					refuseControl(stdin, msg)
				}
			case "control_cancel_request", "transcript_mirror":
			default:
				if err := run.message(msg); err != nil {
					return "", nil, err
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	ended = true
	_ = reap(cmd)
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	if code := exitCode(cmd); code != 0 {
		return "", nil, processError(code)
	}
	if !initialized {
		return "", nil, errClaudeInitialize
	}
	return run.reply.String(), run.usage, nil
}

// refuseControl answers a request of the program: this client offers no tools, hooks or MCP servers.
func refuseControl(w io.Writer, msg *pyjson.OrderedMap) {
	subtype := openaicompat.PyStr(get(get(msg, "request"), "subtype"))
	reason := "Unsupported control request subtype: " + subtype
	if subtype == "can_use_tool" {
		reason = "canUseTool callback is not provided"
	}
	if s, err := dumps(llm.Object("type", "control_response",
		"response", llm.Object("subtype", "error", "request_id", get(msg, "request_id"), "error", reason))); err == nil {
		_, _ = io.WriteString(w, s+"\n")
	}
}

var errClaudeLine = claudeDecodeError("JSON message exceeded maximum buffer size of " + strconv.Itoa(maxClaudeLine) + " bytes")

func claudeDecodeError(line string) error {
	return openaicompat.PyError("CLIJSONDecodeError", "Failed to decode JSON: "+firstRunes(line, 100)+"...")
}

// readClaudeLine is the next line; io.EOF comes with what follows the last newline.
func readClaudeLine(r *bufio.Reader) (string, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxClaudeLine+1 && utf8.RuneCount(line) > maxClaudeLine+1 {
			return "", errClaudeLine
		}
		switch {
		case err == nil:
			return text(line), nil
		case !errors.Is(err, bufio.ErrBufferFull):
			return text(line), io.EOF
		}
	}
}

// parseClaudeLine is the message of a line, nil for one that holds none (some builds print diagnostics).
func parseClaudeLine(line string) (*pyjson.OrderedMap, error) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return nil, nil
	}
	v, err := pyjson.LoadsString(line)
	if err != nil {
		return nil, claudeDecodeError(line)
	}
	m, _ := v.(*pyjson.OrderedMap)
	return m, nil
}

// claudeRun collects the messages of a run.
type claudeRun struct {
	owner *Claude
	reply strings.Builder
	usage *pyjson.OrderedMap
}

func (r *claudeRun) message(msg *pyjson.OrderedMap) error {
	kind, _ := get(msg, "type").(string)
	switch kind {
	case "":
		return messageParseError("Message missing 'type' field")
	case "assistant":
		return r.assistant(msg)
	case "result":
		if err := required(msg, kind, "subtype", "duration_ms", "duration_api_ms", "is_error", "num_turns", "session_id"); err != nil {
			return err
		}
		if failed, _ := laxBool(get(msg, "is_error")); failed {
			return r.owner.resultError(resultDetail(fieldsOf(msg)))
		}
		r.usage, _ = get(msg, "usage").(*pyjson.OrderedMap)
		if r.usage != nil && r.usage.Len() == 0 {
			r.usage = nil
		}
	}
	return nil
}

func (r *claudeRun) assistant(msg *pyjson.OrderedMap) error {
	const kind = "assistant"
	if err := required(msg, kind, "message"); err != nil {
		return err
	}
	body := get(msg, "message")
	if err := required(body, kind, "content"); err != nil {
		return err
	}
	blocks, ok := get(body, "content").([]any)
	if !ok {
		return messageParseError("Invalid assistant content (expected list, got " + pyval.TypeName(get(body, "content")) + ")")
	}
	var reply string
	for _, block := range blocks {
		if _, ok := block.(*pyjson.OrderedMap); !ok {
			return messageParseError("Invalid content block (expected dict, got " + pyval.TypeName(block) + ")")
		}
		if err := required(block, kind, "type"); err != nil {
			return err
		}
		if get(block, "type") != "text" {
			continue
		}
		if err := required(block, kind, "text"); err != nil {
			return err
		}
		s, _ := get(block, "text").(string)
		reply += s
	}
	if err := required(body, kind, "model"); err != nil {
		return err
	}
	r.reply.WriteString(reply)
	return nil
}

func messageParseError(msg string) error { return openaicompat.PyError("MessageParseError", msg) }

func required(v any, kind string, keys ...string) error {
	m, _ := v.(*pyjson.OrderedMap)
	for _, k := range keys {
		if m == nil {
			return messageParseError("Missing required field in " + kind + " message: '" + k + "'")
		}
		if _, ok := m.Get(k); !ok {
			return messageParseError("Missing required field in " + kind + " message: '" + k + "'")
		}
	}
	return nil
}
