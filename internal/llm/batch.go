package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// BatchRequest is one request of a provider batch: an OpenAI chat-completions body, which a provider
// with another API translates.
type BatchRequest struct {
	CustomID string
	Body     *pyjson.OrderedMap
}

// BatchStatus is where a batch is. Status is OpenAI's word for it: "completed", "failed", "expired" and
// "cancelled" are final. Error is "" when the provider gave none.
type BatchStatus struct {
	Status           string
	Total, Completed int64
	Error            string
}

// BatchResult is the reply to one request: Content (nil when the reply had none), or Error.
type BatchResult struct {
	CustomID string
	Content  *string
	Usage    TokenUsage
	Error    string
}

// Batcher is an implementation of a provider that has an asynchronous Batch API.
type Batcher interface {
	SupportsBatch() bool
	// BatchAccount is the BatchAccountKey of the account that owns the batches.
	BatchAccount() string
	SubmitBatch(ctx context.Context, requests []BatchRequest) (id string, err error)
	BatchStatus(ctx context.Context, id string) (BatchStatus, error)
	BatchResults(ctx context.Context, id string) ([]BatchResult, error)
}

// BatchAccountKey names a provider account without its key: a batch id is known only to the account
// that created it.
func BatchAccountKey(provider, baseURL, apiKey string) string {
	sum := sha256.Sum256([]byte(apiKey))
	return provider + "|" + baseURL + "|" + hex.EncodeToString(sum[:])[:12]
}

// BatchMember is the provider that serves batches, itself or the first such member of a chain; with an
// account only the one that has it. Nil when there is none.
func (p *Provider) BatchMember(account string) *Provider {
	members := []*Provider{p}
	if p.chain != nil {
		members = p.chain.members
	}
	for _, m := range members {
		if b, ok := m.Impl.(Batcher); ok && b.SupportsBatch() && (account == "" || b.BatchAccount() == account) {
			return m
		}
	}
	return nil
}

// CheckBatch refuses a retain model or chain that cannot serve batches.
func (p *Provider) CheckBatch() error {
	const prefix = "Configuration error: HINDSIGHT_API_RETAIN_BATCH_ENABLED=true "
	if p.chain != nil && p.chain.strategy.Mode == config.LLMMetadata {
		return &config.Error{Msg: prefix + "is not compatible with the 'metadata' LLM strategy. Batch retain submits every item of an " +
			"operation as a single job to a single member, so it cannot route items individually. Set " +
			"HINDSIGHT_API_RETAIN_BATCH_ENABLED=false or choose another LLM strategy."}
	}
	if p.BatchMember("") != nil {
		return nil
	}
	cause := fmt.Sprintf("the retain LLM provider '%s' does not support the batch API", p.Name)
	if p.chain != nil {
		names := make([]string, len(p.chain.members))
		for i, m := range p.chain.members {
			names[i] = "'" + m.Name + "'"
		}
		cause = fmt.Sprintf("no member of the retain LLM chain (%s) supports the batch API", strings.Join(names, ", "))
	}
	return &config.Error{Msg: prefix + "but " + cause + ". Either switch to a provider that supports batch operations " +
		"(e.g. 'openai', 'groq', 'gemini') or set HINDSIGHT_API_RETAIN_BATCH_ENABLED=false."}
}
