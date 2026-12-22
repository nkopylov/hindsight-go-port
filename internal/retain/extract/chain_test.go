package extract

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// modelImpl answers every extraction with reply and keeps the texts it was asked about.
type modelImpl struct {
	mu    sync.Mutex
	reply func() (llm.Result, error)
	asked []string
}

func (m *modelImpl) Call(_ context.Context, p llm.CallParams) (llm.Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, p.Messages[len(p.Messages)-1].Content)
	return m.reply()
}
func (m *modelImpl) VerifyConnection(context.Context) error { return nil }
func (m *modelImpl) SupportsAttemptScopedConcurrency() bool { return true }
func (m *modelImpl) Cleanup() error                         { return nil }

func chainExtractor(t *testing.T, s config.LLMStrategy, impls ...*modelImpl) *Extractor {
	t.Helper()
	var members []*llm.Provider
	for _, m := range impls {
		members = append(members, &llm.Provider{Name: "openai", Model: "m", Impl: m})
	}
	members[len(members)-1].Model = "last"
	p, err := llm.NewChain(members, s)
	if err != nil {
		t.Fatal(err)
	}
	return &Extractor{LLM: p, Provider: p.Name, Model: p.Model, Settings: settingsForEnv(t, nil)}
}

func TestExtractionRoutesEachItemByItsMetadata(t *testing.T) {
	a, b := &modelImpl{reply: factsReply(1, "from a")}, &modelImpl{reply: factsReply(1, "from b")}
	x := chainExtractor(t, config.LLMStrategy{Mode: config.LLMMetadata, Routes: []config.LLMRoute{{Key: "tier", Value: "gold", Member: 1}}}, a, b)
	res, err := x.FromContents(context.Background(), []Content{
		{Content: "plain item"}, {Content: "gold item", Metadata: omap("tier", "gold")}, {Content: "silver item", Metadata: omap("tier", "silver")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.asked) != 2 || len(b.asked) != 1 || !strings.Contains(b.asked[0], "gold item") || len(res.Facts) != 3 || !strings.HasPrefix(res.Facts[1].FactText, "from b") {
		t.Errorf("a was asked %d times, b %q; facts %+v", len(a.asked), b.asked, res.Facts)
	}
}

// A routed item stays with its member: its failure does not reach another one, and names the member's model.
func TestRoutedExtractionDoesNotFailOver(t *testing.T) {
	refused := &llm.StatusError{Status: 400, Class: "BadRequestError", Msg: "max_tokens is too large"}
	a, b := &modelImpl{reply: factsReply(1, "from a")}, &modelImpl{reply: fail(refused)}
	x := chainExtractor(t, config.LLMStrategy{Mode: config.LLMMetadata, Routes: []config.LLMRoute{{Key: "tier", Value: "gold", Member: 1}}}, a, b)
	_, err := x.FromContents(context.Background(), []Content{{Content: "gold item", Metadata: omap("tier", "gold")}})
	if err == nil || !strings.Contains(err.Error(), "The model 'last' (provider: openai) failed") || len(a.asked) != 0 {
		t.Errorf("%v after %d calls of the primary", err, len(a.asked))
	}
}

func TestExtractionReplyWithoutFactsGoesToTheNextMember(t *testing.T) {
	a := &modelImpl{reply: func() (llm.Result, error) { return llm.Result{Content: omap("$defs", omap())}, nil }}
	b := &modelImpl{reply: factsReply(1, "from b")}
	x := chainExtractor(t, config.LLMStrategy{Mode: config.LLMFailover, CooldownSeconds: 60}, a, b)
	res, err := x.FromContents(context.Background(), []Content{{Content: "item"}})
	if err != nil || len(a.asked) != 1 || len(b.asked) != 1 || len(res.Facts) != 1 {
		t.Errorf("%v, calls %d and %d, facts %+v", err, len(a.asked), len(b.asked), res.Facts)
	}
}
