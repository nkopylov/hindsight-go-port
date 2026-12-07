package fakellm

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// FaultHeader names the request header that injects a fault into one request.
const FaultHeader = "X-Fake-Fault"

// Fault modes. Content faults answer 200 with a broken body; HTTP faults answer with an error status.
const (
	FaultMalformed     = "malformed"      // the normal JSON with a missing colon and a dangling ",,}"
	FaultTruncated     = "truncated"      // the first half of the normal content, finish_reason "length"
	FaultWrongSchema   = "wrong_schema"   // valid JSON without the expected envelope: {"items": [...]}
	FaultDriftedKeys   = "drifted_keys"   // {"facts": [...]} whose facts use keys outside the schema
	FaultEmpty         = "empty"          // content ""
	FaultProse         = "prose"          // plain text, no JSON at all
	FaultContextLength = "context_length" // 400 with OpenAI's context-length message
	FaultSlow          = "slow"           // the normal answer after a delay (param: milliseconds)
	FaultTimeout       = "timeout"        // no answer until the client gives up
)

// Fault is a parsed spec "<mode>[:<param>]". Param: "always", a count N (the first N identical
// requests), or for slow the delay in milliseconds; with no param a content or HTTP fault hits only
// a first attempt (a conversation without an assistant turn).
type Fault struct {
	mode   string
	status int
	always bool
	count  int
	delay  time.Duration
}

var reFaultMarker = regexp.MustCompile(`\[\[fake-fault:([a-z0-9_]+(?::[a-z0-9]+)?)\]\]`)

// ParseFault parses a fault spec; "" is no fault.
func ParseFault(spec string) (*Fault, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	mode, param, _ := strings.Cut(spec, ":")
	f := &Fault{mode: mode}
	switch mode {
	case FaultMalformed, FaultTruncated, FaultWrongSchema, FaultDriftedKeys, FaultEmpty, FaultProse, FaultTimeout:
	case FaultContextLength:
		f.status = 400
	case FaultSlow:
		if param != "" {
			ms, err := strconv.Atoi(param)
			if err != nil || ms < 0 {
				return nil, fmt.Errorf("fault %q: slow takes milliseconds", spec)
			}
			f.delay = time.Duration(ms) * time.Millisecond
		}
		return f, nil
	default:
		code, err := strconv.Atoi(strings.TrimPrefix(mode, "http"))
		if err != nil || code < 400 || code > 599 {
			return nil, fmt.Errorf("fault %q: unknown mode", spec)
		}
		f.status = code
	}
	switch param {
	case "":
	case "always":
		f.always = true
	default:
		n, err := strconv.Atoi(param)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("fault %q: param must be always or a count >= 1", spec)
		}
		f.count = n
	}
	return f, nil
}

// markerFault is the first [[fake-fault:...]] marker in any message.
func markerFault(r *chatRequest) (*Fault, error) {
	for _, m := range r.Messages {
		if mm := reFaultMarker.FindStringSubmatch(m.text()); mm != nil {
			return ParseFault(mm[1])
		}
	}
	return nil, nil
}

func errorBody(status int) (string, string) {
	switch status {
	case 400:
		return "invalid_request_error", "fake: bad request"
	case 401:
		return "authentication_error", "fake: invalid API key"
	case 403:
		return "permission_error", "fake: forbidden"
	case 404:
		return "not_found_error", "fake: model not found"
	case 429:
		return "rate_limit_error", "fake: rate limit exceeded"
	}
	return "server_error", fmt.Sprintf("fake: upstream error %d", status)
}

const contextLengthMessage = "This model's maximum context length is 128000 tokens. However, your messages resulted in 200000 tokens. Please reduce the length of the messages."

// breakContent applies a content fault to the normal answer.
func breakContent(mode, content string) (string, string) {
	switch mode {
	case FaultMalformed:
		return strings.Replace(content, `":`, `" `, 1) + ",,}", "stop"
	case FaultTruncated:
		rs := []rune(content)
		return string(rs[:len(rs)/2]), "length"
	case FaultWrongSchema:
		return `{"items":[{"statement":"fake: wrong envelope"}]}`, "stop"
	case FaultDriftedKeys:
		return `{"facts":[{"statement":"fake: drifted keys","category":"world"}]}`, "stop"
	case FaultEmpty:
		return "", "stop"
	case FaultProse:
		return "I am sorry, but I cannot help with that request.", "stop"
	}
	return content, "stop"
}
