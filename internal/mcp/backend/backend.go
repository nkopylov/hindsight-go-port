// Package backend is the MCP tools' engine over the server's services: each method calls the same
// service as the HTTP route of that operation and answers with the engine's dict, keys in the
// engine's order.
package backend

import (
	"context"
	"errors"
	"math/big"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/documents"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/tools"
	"github.com/nkopylov/hindsight-go-port/internal/memories"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pages"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	recallpipe "github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/stats"
)

// Engine is the tools.Engine over the services; every field is required.
type Engine struct {
	E            *engine.Engine
	Banks        *banks.Service
	Stats        *stats.Service
	Memories     *memories.Service
	Documents    *documents.Service
	Operations   *operations.Service
	Directives   *directives.Service
	MentalModels *mentalmodels.Service
	Pages        *pages.Service
	Recaller     *recallpipe.Service
	Reflector    *reflect.Service
	Retain       *entry.Service
}

var _ tools.Engine = (*Engine)(nil)

// errNotPorted answers the memory edit tools until PATCH /memories/{id} is ported (P5-DV-20).
var errNotPorted = errors.New("editing a memory is not implemented by this server yet")

// opErr marks an operation refusal so the tools log it as a rejection; the text is unchanged.
func opErr(err error) error {
	var ov *engine.ErrValidation
	if errors.As(err, &ov) {
		return &tools.ValidationError{Msg: err.Error()}
	}
	return err
}

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i+1 < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// opt is a nullable value: None for a nil pointer.
func opt[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// object is a nullable JSON object.
func object(m *pyjson.OrderedMap) any {
	if m == nil {
		return nil
	}
	return m
}

// list is a JSON array, [] for nil.
func list[T any](l []T) []any {
	out := make([]any, len(l))
	for i, v := range l {
		out[i] = v
	}
	return out
}

// optList is a nullable array.
func optList(l []string) any {
	if l == nil {
		return nil
	}
	return list(l)
}

// int64Values is v with every int inside as an int64, the type decoded JSON carries.
func int64Values(v any) any {
	switch x := v.(type) {
	case int:
		return int64(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = int64Values(e)
		}
		return out
	case *pyjson.OrderedMap:
		if x == nil {
			return x
		}
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, int64Values(e))
		}
		return out
	}
	return v
}

func trigger(t *pyjson.OrderedMap) *pyjson.OrderedMap {
	if t == nil {
		return nil
	}
	return int64Values(t).(*pyjson.OrderedMap)
}

func int64Ptr(p *int) *int64 {
	if p == nil {
		return nil
	}
	n := int64(*p)
	return &n
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (b *Engine) ResolveBankAlias(ctx context.Context, rc *engine.RequestContext, bankID string) (string, error) {
	id, err := b.Banks.ResolveAlias(ctx, rc, bankID)
	return id, opErr(err)
}

func (b *Engine) RefuseKnowledgeBank(ctx context.Context, rc *engine.RequestContext, bankID string) error {
	return opErr(b.Banks.RefuseKnowledgeBank(ctx, rc, bankID))
}

func disposition(d banks.Disposition) *pyjson.OrderedMap {
	return om("skepticism", d.Skepticism, "literalism", d.Literalism, "empathy", d.Empathy)
}

func (b *Engine) ListBanks(ctx context.Context, rc *engine.RequestContext, query *string, limit, offset int) (any, error) {
	limit, offset = max(limit, 0), max(offset, 0)
	l, err := b.Banks.ListBanks(ctx, rc, query, limit, offset)
	if err != nil {
		return nil, opErr(err)
	}
	items := make([]any, len(l.Banks))
	for i, x := range l.Banks {
		items[i] = om("bank_id", x.BankID, "name", opt(x.Name), "disposition", disposition(x.Disposition),
			"mission", x.Mission, "created_at", opt(x.CreatedAt), "updated_at", opt(x.UpdatedAt),
			"fact_count", x.FactCount, "last_document_at", opt(x.LastDocumentAt), "last_write_at", opt(x.LastWriteAt),
			"matched_aliases", list(x.MatchedAliases), "display_alias", opt(x.DisplayAlias))
	}
	return om("banks", items, "total", l.Total, "limit", limit, "offset", offset), nil
}

func profile(p *banks.Profile, err error) (*pyjson.OrderedMap, error) {
	if err != nil || p == nil {
		return nil, opErr(err)
	}
	return om("bank_id", p.BankID, "name", opt(p.Name), "disposition", disposition(p.Disposition), "mission", p.Mission), nil
}

func (b *Engine) UpdateBank(ctx context.Context, rc *engine.RequestContext, bankID string, u *tools.BankUpdate) (*pyjson.OrderedMap, error) {
	if u.Create {
		return profile(b.Banks.UpdateProfile(ctx, rc, bankID, u.Name, u.Mission))
	}
	updates, _ := int64Values(u.ConfigUpdates).(*pyjson.OrderedMap)
	return profile(b.Banks.UpdateBank(ctx, rc, bankID, u.Name, updates, true))
}

func (b *Engine) EnsureBankProfile(ctx context.Context, rc *engine.RequestContext, bankID string) (*pyjson.OrderedMap, error) {
	return profile(b.Banks.EnsureProfile(ctx, rc, bankID))
}

func (b *Engine) GetBankProfile(ctx context.Context, rc *engine.RequestContext, bankID string) (*pyjson.OrderedMap, error) {
	return profile(b.Banks.GetProfile(ctx, rc, bankID))
}

func (b *Engine) GetBankStats(ctx context.Context, rc *engine.RequestContext, bankID string) (any, error) {
	m, err := b.Stats.BankStats(ctx, rc, bankID, false)
	if err != nil {
		return nil, opErr(err)
	}
	return m, nil
}

func (b *Engine) DeleteBank(ctx context.Context, rc *engine.RequestContext, bankID string, factType *string, deleteBankProfile bool) (*pyjson.OrderedMap, error) {
	if t := str(factType); t != "" {
		n, err := b.Banks.ClearMemoriesOfType(ctx, rc, bankID, t)
		if err != nil {
			return nil, opErr(err)
		}
		return om("memory_units_deleted", n, "entities_deleted", 0), nil
	}
	res, err := b.Banks.DeleteBank(ctx, rc, bankID, deleteBankProfile)
	if err != nil {
		return nil, opErr(err)
	}
	out := om("memory_units_deleted", res.MemoryUnitsDeleted, "entities_deleted", res.EntitiesDeleted,
		"documents_deleted", res.DocumentsDeleted)
	if deleteBankProfile {
		out.Set("bank_deleted", true)
	}
	return out, nil
}

func (b *Engine) ListTags(ctx context.Context, rc *engine.RequestContext, bankID string, pattern *string, limit, offset int) (any, error) {
	page, err := b.Stats.ListTags(ctx, rc, bankID, "memories", str(pattern), int64(limit), big.NewInt(int64(offset)))
	if err != nil {
		return nil, opErr(err)
	}
	items := make([]any, len(page.Items))
	for i, x := range page.Items {
		items[i] = om("tag", x.Tag, "count", x.Count)
	}
	return om("items", items, "total", page.Total, "limit", limit, "offset", offset), nil
}
