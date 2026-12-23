package codex

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// maxReplyChars bounds the text of one reply: about 250k tokens, far past any output limit.
const maxReplyChars = 1_000_000

// reply is what one stream carried.
type reply struct {
	text string
	// usage is nil when the backend reported none.
	usage *llm.TokenUsage
	// incomplete: the stream ended early, its text is cut off.
	incomplete bool
}

// splitLines splits at the characters str.splitlines breaks on; the "\n" of a "\r\n" gives an empty line.
func splitLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.IndexAny(data, "\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029"); i >= 0 {
		size := 1
		switch data[i] {
		case 0xc2:
			size = 2
		case 0xe2:
			size = 3
		}
		return i + size, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

type message struct {
	text     strings.Builder
	streamed bool
	final    bool
}

// readStream reads the events of a response. A reply can hold several messages: the last one
// marked final_answer is the answer, else the last. Deltas carry the text; a finished item repeats
// it, so its text counts only when it streamed none.
func readStream(body io.Reader) (reply, error) {
	var r reply
	var event string
	var order []string
	messages := map[string]*message{}
	at := func(data *pyjson.OrderedMap, fallback any) *message {
		id, ok := data.Get("output_index")
		if !ok {
			id = fallback
		}
		key := fmt.Sprintf("%T %v", id, id)
		if messages[key] == nil {
			messages[key] = &message{}
			order = append(order, key)
		}
		return messages[key]
	}
	chars := 0
	lines := bufio.NewScanner(body)
	lines.Buffer(make([]byte, 0, 64<<10), math.MaxInt)
	lines.Split(splitLines)
	for lines.Scan() {
		line := strings.ToValidUTF8(lines.Text(), "\uFFFD")
		if e, ok := strings.CutPrefix(line, "event: "); ok {
			event = e
			continue
		}
		text, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		if text == "[DONE]" {
			break
		}
		v, err := pyjson.LoadsString(text)
		if err != nil {
			continue
		}
		if event == "error" || event == "response.failed" {
			return r, streamFailure(event, v)
		}
		data, _ := v.(*pyjson.OrderedMap)
		if data == nil {
			continue
		}
		if event == "response.incomplete" {
			r.incomplete = true
			if oauthstore.Get(oauthstore.Get(oauthstore.Get(data, "response"), "incomplete_details"), "reason") == "content_filter" {
				return r, &llm.ContentPolicyError{Msg: "Codex blocked the request (reason=content_filter); not retrying"}
			}
		}
		if event == "response.completed" || oauthstore.Get(data, "type") == "response.completed" {
			if u := reportedUsage(oauthstore.Get(oauthstore.Get(data, "response"), "usage")); u != nil {
				r.usage = u
			}
		}
		delta, hasDelta := data.Get("delta")
		item, _ := oauthstore.Get(data, "item").(*pyjson.OrderedMap)
		switch {
		case hasDelta && (event == "response.output_text.delta" || event == "response.text.delta" || event == "response.content_part.delta"):
			s, _ := delta.(string)
			m := at(data, oauthstore.Get(data, "item_id"))
			m.text.WriteString(s)
			m.streamed = true
			if chars += pyfmt.Len(s); chars > maxReplyChars {
				return r, &llm.TransportError{Class: "CodexRunawayStreamError", Msg: fmt.Sprintf(
					"Codex reply exceeded %d characters without completing; abandoning the stream", maxReplyChars)}
			}
		case oauthstore.Get(item, "type") == "message":
			content, ok := item.Get("content")
			if !ok {
				continue
			}
			m := at(data, oauthstore.Get(item, "id"))
			if phase, ok := oauthstore.Get(item, "phase").(string); ok {
				m.final = phase == "final_answer"
			}
			if m.streamed {
				continue
			}
			m.text.Reset()
			switch c := content.(type) {
			case string:
				m.text.WriteString(c)
			case []any:
				for _, part := range c {
					m.text.WriteString(oauthstore.Str(part, "text"))
				}
			}
		}
	}
	if err := lines.Err(); err != nil {
		return r, &llm.TransportError{Class: "ClientPayloadError", Msg: "Response payload is not completed: " + err.Error(), Err: err}
	}
	var answer *message
	for _, key := range order {
		if m := messages[key]; answer == nil || m.final || !answer.final {
			answer = m
		}
	}
	if answer != nil {
		r.text = answer.text.String()
	}
	return r, nil
}

// streamFailure is the error of a response that failed after its 200: "error" carries the code and
// message itself, "response.failed" under response.error.
func streamFailure(event string, data any) error {
	failure := data
	if resp, ok := oauthstore.Get(data, "response").(*pyjson.OrderedMap); ok {
		failure = oauthstore.Get(resp, "error")
	}
	code := "None"
	if c := oauthstore.Get(failure, "code"); c != nil {
		code = openaicompat.PyStr(c)
	}
	msg := oauthstore.Get(failure, "message")
	if msg == nil || msg == "" {
		msg = data
	}
	return &llm.TransportError{Class: "CodexStreamError",
		Msg: fmt.Sprintf("Codex backend failed the response (%s): %s: %s", event, code, openaicompat.PyStr(msg))}
}

// reportedUsage reads a usage block as visible output plus reasoning; nil for none or an unreadable one.
func reportedUsage(v any) *llm.TokenUsage {
	block, _ := v.(*pyjson.OrderedMap)
	if block == nil {
		return nil
	}
	readable := true
	count := func(m any, key string) int64 {
		switch n := oauthstore.Get(m, key).(type) {
		case nil:
			return 0
		case int64:
			return n
		case float64:
			if n == math.Trunc(n) {
				return int64(n)
			}
		case string:
			if i, err := strconv.ParseInt(pyfmt.Strip(n), 10, 64); err == nil {
				return i
			}
		}
		readable = false
		return 0
	}
	details := func(key string) any {
		d := oauthstore.Get(block, key)
		if _, ok := d.(*pyjson.OrderedMap); d != nil && !ok {
			readable = false
		}
		return d
	}
	in := count(block, "input_tokens")
	thoughts := count(details("output_tokens_details"), "reasoning_tokens")
	out := max(0, count(block, "output_tokens")-thoughts)
	u := &llm.TokenUsage{InputTokens: in, OutputTokens: out, TotalTokens: in + out,
		CachedTokens: count(details("input_tokens_details"), "cached_tokens"), ThoughtsTokens: thoughts}
	if !readable {
		return nil
	}
	return u
}
