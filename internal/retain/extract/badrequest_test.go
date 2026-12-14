package extract

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// The output-limit advice replaces only the openai library's 400: Anthropic's class has the same
// name but fails the retain with its own text.
func TestIsOpenAIBadRequest(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&llm.StatusError{Status: 400, Class: "BadRequestError"}, true},
		{&llm.StatusError{Status: 400, Class: "BadRequestError", SDK: "anthropic"}, false},
		{&llm.StatusError{Status: 404, Class: "NotFoundError"}, false},
	} {
		if got := isOpenAIBadRequest(c.err); got != c.want {
			t.Errorf("%+v: %v", c.err, got)
		}
	}
}
