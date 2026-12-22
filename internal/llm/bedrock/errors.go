package bedrock

import (
	"net/http"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// sdk is the library whose exception classes the errors name.
const sdk = "litellm"

func statusError(status int, class, msg string) *llm.StatusError {
	return &llm.StatusError{Status: status, Class: class, SDK: sdk, Msg: "litellm." + class + ": " + msg}
}

func badRequest(msg string) *llm.StatusError {
	return &llm.StatusError{Status: http.StatusBadRequest, Class: "BadRequestError", SDK: sdk, Msg: msg}
}

func connectionError(msg string) *llm.StatusError {
	return statusError(http.StatusInternalServerError, "APIConnectionError", msg)
}

// errorRules read the text of an error reply; the first match decides. Status 0 keeps the reply's own.
var errorRules = []struct {
	texts         []string
	status        int
	class, prefix string
}{
	{[]string{"too many tokens", "expected maxLength:", "Input is too long", "prompt is too long", "prompt: length: 1..", "Too many input tokens"},
		0, "ContextWindowExceededError", "litellm.BadRequestError: BedrockException: Context Window Error - "},
	{[]string{"Malformed input request"}, 0, "BadRequestError", "BedrockException - "},
	{[]string{"Unable to locate credentials", "The security token included in the request is invalid"},
		0, "AuthenticationError", "BedrockException Invalid Authentication - "},
	{[]string{"AccessDeniedException"}, 0, "PermissionDeniedError", "BedrockException PermissionDeniedError - "},
	{[]string{"throttlingException", "ThrottlingException"}, 429, "RateLimitError", "BedrockException: Rate Limit Error - "},
	{[]string{"Connect timeout on endpoint URL", "timed out"}, 408, "Timeout", "BedrockException: Timeout Error - "},
}

// replyError is the error of a reply with an error status and the text body.
func replyError(status int, body string) *llm.StatusError {
	for _, r := range errorRules {
		for _, text := range r.texts {
			if strings.Contains(body, text) {
				if r.status != 0 {
					status = r.status
				}
				return statusError(status, r.class, r.prefix+body)
			}
		}
	}
	class := "BadRequestError"
	switch status {
	case 401:
		class = "AuthenticationError"
	case 403:
		class = "PermissionDeniedError"
	case 404:
		class = "NotFoundError"
	case 408, 504:
		class = "Timeout"
	case 429:
		class = "RateLimitError"
	case 500, 503:
		status, class = 503, "ServiceUnavailableError"
	case 502:
		class = "BadGatewayError"
	default:
		if status > 500 {
			class = "InternalServerError"
		}
	}
	return statusError(status, class, "BedrockException - "+body)
}

// refusesNativeOutput reports whether an error says the model does not take this schema as outputConfig.
func refusesNativeOutput(status int, body string) bool {
	if status != http.StatusBadRequest {
		return false
	}
	for _, text := range []string{"output_config.format: Extra inputs are not permitted", "compilation exceeded limits: Schema is too complex",
		"The compiled grammar is too large", "output_config.format.schema:"} {
		if strings.Contains(body, text) {
			return true
		}
	}
	return false
}
