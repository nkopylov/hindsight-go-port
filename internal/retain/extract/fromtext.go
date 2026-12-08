package extract

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// FromText extracts one content through the LLM without assembling it: its parsed facts and its
// chunks. The batch API setting does not apply.
func (x *Extractor) FromText(ctx context.Context, c Content) (ContentResult, llm.TokenUsage, error) {
	p, err := x.prepare()
	if err != nil {
		return ContentResult{}, llm.TokenUsage{}, err
	}
	return x.fromText(ctx, p, c)
}
