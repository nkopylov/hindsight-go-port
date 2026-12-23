package agentcli

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// copilotSession is one conversation in the runtime and the events it sent about it.
type copilotSession struct {
	conn    *rpcConn
	id      string
	created bool

	mu     sync.Mutex
	events []*pyjson.OrderedMap
	wake   chan struct{}
}

func (s *copilotSession) add(event *pyjson.OrderedMap) {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *copilotSession) all() []*pyjson.OrderedMap {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.events[:len(s.events):len(s.events)]
}

// until gives every event to done, those already here first, until it says so.
func (s *copilotSession) until(ctx context.Context, done func(kind any, event, data *pyjson.OrderedMap) (bool, error)) error {
	for next, over := 0, false; ; {
		events := s.all()
		for ; next < len(events); next++ {
			data, _ := get(events[next], "data").(*pyjson.OrderedMap)
			if ok, err := done(get(events[next], "type"), events[next], data); ok || err != nil {
				return err
			}
		}
		if over {
			return runtimeError("Session closed before response completed")
		}
		select {
		case <-s.wake:
		case <-ctx.Done():
			return ctx.Err()
		case <-s.conn.closed:
			over = true // the events it sent before are all here now
		}
	}
}

// ask creates the session and sends its one message. The result is the answer's event, nil when the runtime
// named none.
func (s *copilotSession) ask(ctx context.Context, create *pyjson.OrderedMap, prompt string) (*pyjson.OrderedMap, error) {
	create.Set("sessionId", s.id)
	if _, err := s.conn.request(ctx, "session.create", create); err != nil {
		return nil, err
	}
	s.created = true
	if _, err := s.conn.request(ctx, "session.options.update", llm.Object("coauthorEnabled", false, "customAgentsLocalOnly", true,
		"manageScheduleEnabled", false, "skipCustomInstructions", true, "sessionId", s.id)); err != nil {
		return nil, err
	}
	message := llm.Object("sessionId", s.id, "prompt", prompt)
	result, err := s.conn.request(ctx, "session.sendAndWait", message)
	var rpc *rpcError
	if errors.As(err, &rpc) && rpc.code == methodNotFound {
		return s.sendAndIdle(ctx, message)
	}
	if err != nil {
		return nil, err
	}
	if last, ok := get(result, "completionEventId").(string); ok {
		if err := s.until(ctx, func(_ any, e, _ *pyjson.OrderedMap) (bool, error) { return get(e, "id") == last, nil }); err != nil {
			return nil, err
		}
	}
	if aborted, _ := get(result, "aborted").(bool); aborted {
		return nil, runtimeError("Session aborted before response completed")
	}
	response, _ := get(result, "response").(*pyjson.OrderedMap)
	if response != nil && (get(response, "agentId") != nil || get(response, "type") != "assistant.message") {
		return nil, runtimeError("The runtime returned a non-assistant response")
	}
	return response, nil
}

// sendAndIdle is session.sendAndWait for a runtime without it: send, then read events until the session is idle.
func (s *copilotSession) sendAndIdle(ctx context.Context, message *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	sent, err := s.conn.request(ctx, "session.send", message)
	if err != nil {
		return nil, err
	}
	id := get(sent, "messageId")
	var last *pyjson.OrderedMap
	started := false
	err = s.until(ctx, func(kind any, event, data *pyjson.OrderedMap) (bool, error) {
		if get(event, "agentId") != nil {
			return false, nil
		}
		origin := get(data, "originatingMessageId")
		switch kind {
		case "user.message":
			started = started || get(data, "messageId") == id
		case "session.warning":
			started = started || (get(data, "warningType") == "policy_blocked" && origin == id)
		case "assistant.message":
			if origin == id || (origin == nil && started) {
				started, last = true, event
			}
		case "session.idle":
			if !started || get(data, "mode") == "autopilot" {
				break
			}
			if aborted, _ := get(data, "aborted").(bool); aborted {
				return true, runtimeError("Session aborted before response completed")
			}
			return true, nil
		case "session.error":
			if origin == nil || origin == id {
				return true, openaicompat.PyError("Exception", "Session error: "+openaicompat.PyStr(get(data, "message")))
			}
		}
		return false, nil
	})
	return last, err
}

// close detaches from the session and deletes what the runtime keeps of it.
func (s *copilotSession) close(ctx context.Context) error {
	for _, step := range []struct{ method, failed string }{
		{"session.detach", "Failed to detach session"}, {"session.delete", "Failed to delete session"},
	} {
		sctx, cancel := context.WithTimeout(ctx, copilotCleanupTimeout)
		result, err := s.conn.request(sctx, step.method, llm.Object("sessionId", s.id))
		cancel()
		if err != nil {
			return err
		}
		if ok, _ := get(result, "success").(bool); !ok {
			return runtimeError(fmt.Sprintf("%s %s: %s", step.failed, s.id, openaicompat.PyStr(get(result, "error"))))
		}
	}
	return nil
}

// turn is what the session's events and the response (nil: none) say: the last text, and the sum of the usage.
func (s *copilotSession) turn(response *pyjson.OrderedMap) turn {
	var t turn
	seen := false
	say := func(data any) {
		if text, _ := get(data, "content").(string); text != "" {
			t.text = text
		}
	}
	for _, e := range s.all() {
		data := get(e, "data")
		switch get(e, "type") {
		case "assistant.message":
			say(data)
			seen = seen || (response != nil && openaicompat.CompactJSON(data) == openaicompat.CompactJSON(get(response, "data")))
		case "assistant.usage":
			n := func(key string) int64 { v, _ := laxInt(get(data, key)); return v }
			t.usage.InputTokens += n("inputTokens")
			t.usage.OutputTokens += n("outputTokens")
			t.usage.CachedTokens += n("cacheReadTokens")
			t.usage.ThoughtsTokens += n("reasoningTokens")
			if r, _ := get(data, "finishReason").(string); r != "" {
				t.finishReason = r
			}
		}
	}
	if response != nil && !seen {
		say(get(response, "data"))
	}
	t.usage.TotalTokens = t.usage.InputTokens + t.usage.OutputTokens
	t.cut = t.finishReason == "length"
	return t
}
