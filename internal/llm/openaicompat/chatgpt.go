package openaicompat

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// chatgptProvider is OpenAI's Responses API billed to the user's ChatGPT plan.
const chatgptProvider = "chatgpt"

// The only endpoint of the plan. A configured base URL would hand the plan's token to whatever proxy it names.
const chatgptBaseURL = "https://api.openai.com/v1"

const (
	planUsageLimitCode    = "subscription_sharing_usage_limit_exceeded"
	planUnsupportedCode   = "subscription_sharing_unsupported_capability"
	planUsageLimitDeferal = 30 * time.Minute // the error carries no reset time
)

var (
	planRefusedCodes = []string{"subscription_sharing_user_not_eligible", "subscription_sharing_route_not_supported",
		"subscription_sharing_invalid_user", "chatpass_v2_scope_not_authorized", "chatpass_v2_invalid_authorization_context"}
	planTransientCodes = []string{"subscription_sharing_usage_unavailable", "subscription_sharing_user_unavailable",
		"server_error", "server_is_overloaded", "rate_limit_exceeded"}
	planUnsupportedFields = []string{"background", "conversation", "max_output_tokens", "max_tool_calls", "metadata", "moderation",
		"multi_agent", "prompt", "prompt_cache_retention", "safety_identifier", "temperature", "top_logprobs", "top_p", "truncation",
		"user", "previous_response_id", "service_tier"}
)

// PlanLogin supplies the token of a ChatGPT sign-in. Refresh replaces one the API rejected.
type PlanLogin interface {
	Token(context.Context) (string, error)
	Refresh(ctx context.Context, rejected string) error
}

// NewChatGPT is the "chatgpt" provider: the Responses provider with login's token at OpenAI's own endpoint.
func NewChatGPT(o Options, login PlanLogin) (*LLM, error) {
	o.Provider, o.BaseURL, o.APIKey = chatgptProvider, chatgptBaseURL, "chatgpt-oauth"
	o.Model = strings.TrimPrefix(o.Model, "openai/")
	o.OpenAIServiceTier, o.DefaultHeaders = nil, nil
	l, err := build(o)
	if err != nil {
		return nil, err
	}
	// They name the organization of an API key, not of this sign-in.
	l.headers = slices.DeleteFunc(l.headers, func(h [2]string) bool {
		return h[0] == "OpenAI-Organization" || h[0] == "OpenAI-Project" || strings.EqualFold(h[0], "Authorization")
	})
	l.login = login
	return l, nil
}

func planRequestError(format string, args ...any) error {
	return PyError("ChatGPTRequestError", fmt.Sprintf(format, args...))
}

func retryablePlanError(format string, args ...any) error {
	return &llm.TransportError{Class: "RetryableResponsesError", Msg: fmt.Sprintf(format, args...)}
}

func optionalText(v any) string {
	if v == nil {
		return "None"
	}
	return pyStr(v)
}

// planError is the error of a code of the ChatGPT plan, nil for any other code.
func (l *LLM) planError(code, message string, param any, label string, retryAt *time.Time) error {
	switch {
	case code == planUsageLimitCode:
		resume := l.now().UTC().Add(planUsageLimitDeferal)
		if retryAt != nil && retryAt.After(resume) {
			resume = *retryAt
		}
		return &llm.RateLimitResetError{RetryAt: resume, Msg: fmt.Sprintf("ChatGPT plan usage limit reached (%s); pausing until %s. "+
			"Check https://chatgpt.com/settings/usage. %s", label, pyfmt.Isoformat(resume), message)}
	case code == planUnsupportedCode:
		quoted := "None"
		if s, ok := param.(string); ok {
			quoted = pyRepr(s)
		}
		return planRequestError("ChatGPT plan route does not support part of this request (%s, param=%s): %s", label, quoted, message)
	case slices.Contains(planRefusedCodes, code):
		return planRequestError("ChatGPT plan usage refused (%s, code=%s): %s", label, code, message)
	}
	return nil
}

// planFailure is the error of a failure reported inside the stream. A code that is not known to pass fails at once:
// a retry would spend the plan's quota.
func (l *LLM) planFailure(failure any, message, label string) error {
	code := get(failure, "code")
	text := optionalText(code)
	if err := l.planError(text, message, get(failure, "param"), label, nil); err != nil {
		return err
	}
	if code == nil || slices.Contains(planTransientCodes, text) {
		return retryablePlanError("ChatGPT plan response failed (%s, code=%s): %s", label, text, message)
	}
	return planRequestError("ChatGPT plan response failed (%s, code=%s): %s", label, text, message)
}

// planBody is body without the fields the plan's route rejects.
func planBody(body *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range body.All() {
		if !slices.Contains(planUnsupportedFields, k) {
			out.Set(k, v)
		}
	}
	input, _ := get(body, "input").([]any)
	items := slices.Clone(input)
	for i, item := range items {
		if get(item, "role") == "system" {
			developer := copyMap(item.(*pyjson.OrderedMap))
			developer.Set("role", "developer")
			items[i] = developer
		}
	}
	out.Set("input", items)
	out.Set("store", false)
	out.Set("stream", true)
	return out
}

// askPlan sends one request to the ChatGPT plan, with a new token once when the API rejects the current one.
func (l *LLM) askPlan(ctx context.Context, req request, payload []byte) (any, error) {
	label := l.opts.Provider + "/" + l.opts.Model
	resp, err := l.streamPlan(ctx, req, payload, label)
	if err != nil && llm.PyClassOf(err) == "ChatGPTAuthError" {
		return nil, retryablePlanError("%s", err)
	}
	var sf *statusFailure
	if errors.As(err, &sf) {
		var at *time.Time
		if sf.api.code == 429 {
			if at, err = retryAt(sf.api, l.now().UTC()); err != nil {
				return nil, err
			}
		}
		err = sf
		if mapped := l.planError(optionalText(get(sf.api.body, "code")), sf.err.Error(), get(sf.api.body, "param"),
			fmt.Sprintf("%s, HTTP %d", label, sf.api.code), at); mapped != nil {
			return nil, mapped
		}
	}
	if err != nil && ctx.Err() != nil {
		return nil, &llm.TransportError{Class: "TimeoutError", Err: err}
	}
	return resp, err
}

func (l *LLM) streamPlan(ctx context.Context, req request, payload []byte, label string) (any, error) {
	token, err := l.login.Token(ctx)
	if err != nil {
		return nil, err
	}
	read := func(resp *http.Response) (any, error) { return l.readPlanStream(resp.Body, label) }
	resp, err := l.send(ctx, req, payload, token, read)
	var sf *statusFailure
	if !errors.As(err, &sf) || sf.api.code != 401 {
		return resp, err
	}
	// With such a code the token was accepted and the plan refused.
	if code := optionalText(get(sf.api.body, "code")); strings.HasPrefix(code, "subscription_sharing_") || strings.HasPrefix(code, "chatpass_") {
		return nil, err
	}
	slog.InfoContext(ctx, "ChatGPT plan request returned 401; refreshing the access token once")
	if err := l.login.Refresh(ctx, token); err != nil {
		return nil, err
	}
	if token, err = l.login.Token(ctx); err != nil {
		return nil, err
	}
	return l.send(ctx, req, payload, token, read)
}

// sseLines splits at "\n", "\r" and "\r\n"; the "\n" of a pair gives an empty line that ends no event by itself.
func sseLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	i := bytes.IndexAny(data, "\r\n")
	switch {
	case i >= 0 && data[i] == '\r' && i+1 == len(data) && !atEOF:
		return 0, nil, nil
	case i >= 0 && data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n':
		return i + 2, data[:i], nil
	case i >= 0:
		return i + 1, data[:i], nil
	case atEOF && len(data) > 0:
		return len(data), data, nil
	}
	return 0, nil, nil
}

// readPlanStream reads the events up to the one that carries the whole response.
func (l *LLM) readPlanStream(body io.Reader, label string) (any, error) {
	var data []string
	var done []any
	lines := bufio.NewScanner(body)
	lines.Buffer(make([]byte, 0, 64<<10), math.MaxInt)
	lines.Split(sseLines)
	for lines.Scan() {
		line := lines.Text()
		if line != "" {
			if field, value, _ := strings.Cut(line, ":"); field == "data" {
				data = append(data, strings.TrimPrefix(value, " "))
			}
			continue
		}
		if data == nil {
			continue
		}
		text := strings.Join(data, "\n")
		data = nil
		if strings.HasPrefix(text, "[DONE]") {
			break
		}
		event, err := pyjson.LoadsString(text)
		if err != nil {
			return nil, &llm.TransportError{Class: "JSONDecodeError", Msg: err.Error(), Err: err}
		}
		if failure := get(event, "error"); truthy(failure) {
			message, _ := get(failure, "message").(string)
			if message == "" {
				message = "An error occurred during streaming"
			}
			return nil, l.planFailure(failure, message, label)
		}
		resp := get(event, "response")
		switch get(event, "type") {
		case "response.output_item.done":
			done = append(done, get(event, "item"))
		case "response.completed":
			if m, ok := resp.(*pyjson.OrderedMap); ok && !truthy(get(m, "output")) && done != nil {
				m.Set("output", done)
			}
			return resp, nil
		case "response.incomplete":
			reason := get(get(resp, "incomplete_details"), "reason")
			if reason == "max_output_tokens" || reason == "content_filter" {
				return resp, nil
			}
			return nil, planRequestError("ChatGPT plan response incomplete (%s): %s", label, optionalText(reason))
		case "response.failed":
			message, _ := get(get(resp, "error"), "message").(string)
			return nil, l.planFailure(get(resp, "error"), message, label)
		case "error":
			message, _ := get(event, "message").(string)
			return nil, l.planFailure(event, message, label)
		}
	}
	if err := lines.Err(); err != nil {
		return nil, transportFailure(err)
	}
	return nil, retryablePlanError("ChatGPT plan stream ended without response.completed (%s)", label)
}
