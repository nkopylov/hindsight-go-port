package embed

import (
	"context"
	"fmt"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

// text is a provider of the memory banks, for texts only: their own client, or a second one that starts on first use.
type text struct {
	client *embeddings.Client

	mu    sync.Mutex
	ready bool
}

func newText(environ []string, memory *embeddings.Client) (*text, error) {
	side, err := config.EmbeddingsSide(environ, config.KBTextSide)
	if side == nil || err != nil {
		return &text{client: memory, ready: true}, err
	}
	c, err := embeddings.FromSide(side, environ)
	if err != nil {
		return nil, err
	}
	c.BankID = func(ctx context.Context) string {
		if memory == nil || memory.BankID == nil {
			return ""
		}
		return memory.BankID(ctx)
	}
	return &text{client: c}, nil
}

func (t *text) Provider() string { return "text" }

// Model is the provider's name; memory banks with an embedder of their own for queries have two.
func (t *text) Model() string {
	if q := t.client.Query; q != nil {
		return q.ProviderName() + "+" + t.client.ProviderName()
	}
	return t.client.ProviderName()
}

func (t *text) Modalities() map[kb.Modality]bool { return map[kb.Modality]bool{kb.Text: true} }

func (t *text) Dimension(ctx context.Context) (int, error) {
	if err := t.start(ctx); err != nil {
		return 0, err
	}
	return t.client.Dimension(), nil
}

func (t *text) start(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ready {
		return nil
	}
	if err := t.client.Initialize(ctx); err != nil {
		return err
	}
	t.ready = true
	return nil
}

func (t *text) EmbedDocuments(ctx context.Context, items []kb.Input) ([][]float64, error) {
	texts := make([]string, len(items))
	for i, in := range items {
		if in.Modality != kb.Text {
			return nil, &kb.UnsupportedModalityError{Msg: fmt.Sprintf("the text knowledge embedder (%s) only embeds text", t.Model())}
		}
		texts[i] = titled(in)
	}
	if err := t.start(ctx); err != nil {
		return nil, err
	}
	vecs, err := t.client.Encode(ctx, texts, embeddings.Document)
	if err == nil && len(vecs) != len(items) {
		than := "shorter"
		if len(vecs) > len(items) {
			than = "longer"
		}
		return nil, valueError("zip() argument 2 is %s than argument 1", than)
	}
	return vecs, err
}

func (t *text) EmbedQuery(ctx context.Context, q kb.QueryInput) ([]float64, error) {
	if q.Image != nil || q.Video != nil {
		return nil, &kb.UnsupportedModalityError{Msg: "image and video queries need a multimodal knowledge embedder"}
	}
	if err := t.start(ctx); err != nil {
		return nil, err
	}
	vecs, err := t.client.Encode(ctx, []string{deref(q.Text)}, embeddings.Query)
	if err != nil {
		return nil, err
	}
	if len(vecs) == 0 {
		return nil, remote.Raise("IndexError", "list index out of range")
	}
	return vecs[0], nil
}
