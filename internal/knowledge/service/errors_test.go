package service

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
)

func TestReprNamesTheExceptionsOfTheEmbeddingsClient(t *testing.T) {
	for want, err := range map[string]error{
		"BadRequestError('Error code: 400 - no')": &dimension.StatusError{Code: 400, Message: "Error code: 400 - no"},
		"APITimeoutError('Request timed out.')":   &dimension.ConnectionError{Timeout: true},
		"APIConnectionError('Connection error.')": &dimension.ConnectionError{},
	} {
		if got := pyRepr(err); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}
