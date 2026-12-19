package tools

import (
	"context"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// Engine is the memory-engine surface the tools call. Results are the engine's dicts as encoder
// values (see TextJSON): the multi-bank tools send them through json.dumps(default=str), the
// single-bank tools through pydantic. An error's text is the str(e) the caller sees.
type Engine interface {
	// ResolveBankAlias maps a bank id given as a tool argument to the bank it names.
	ResolveBankAlias(ctx context.Context, rc *engine.RequestContext, bankID string) (string, error)
	// RefuseKnowledgeBank fails for a knowledge bank.
	RefuseKnowledgeBank(ctx context.Context, rc *engine.RequestContext, bankID string) error

	// SubmitAsyncRetain queues the items and returns the submit result (its operation_id is read).
	SubmitAsyncRetain(ctx context.Context, rc *engine.RequestContext, bankID string, contents []args.ContentDict, strategy *string) (*pyjson.OrderedMap, error)
	// RetainBatch stores the items now and returns the unit ids per item.
	RetainBatch(ctx context.Context, rc *engine.RequestContext, bankID string, contents []args.ContentDict, strategy *string) ([][]string, error)
	// Recall returns RecallResult.model_dump().
	Recall(ctx context.Context, rc *engine.RequestContext, p *RecallParams) (any, error)
	// BankTimezone is the bank's resolved default_timezone; "" means UTC.
	BankTimezone(ctx context.Context, rc *engine.RequestContext, bankID string) (string, error)
	Reflect(ctx context.Context, rc *engine.RequestContext, p *ReflectParams) (*ReflectResult, error)

	ListBanks(ctx context.Context, rc *engine.RequestContext, query *string, limit, offset int) (any, error)
	// UpdateBank creates the bank if missing and returns its profile.
	UpdateBank(ctx context.Context, rc *engine.RequestContext, bankID string, u *BankUpdate) (*pyjson.OrderedMap, error)
	EnsureBankProfile(ctx context.Context, rc *engine.RequestContext, bankID string) (*pyjson.OrderedMap, error)
	// GetBankProfile returns nil for a missing bank.
	GetBankProfile(ctx context.Context, rc *engine.RequestContext, bankID string) (*pyjson.OrderedMap, error)
	GetBankStats(ctx context.Context, rc *engine.RequestContext, bankID string) (any, error)
	DeleteBank(ctx context.Context, rc *engine.RequestContext, bankID string, factType *string, deleteBankProfile bool) (*pyjson.OrderedMap, error)
	ListTags(ctx context.Context, rc *engine.RequestContext, bankID string, pattern *string, limit, offset int) (any, error)

	ListMemoryUnits(ctx context.Context, rc *engine.RequestContext, q *MemoryListQuery) (any, error)
	// GetMemoryUnit and UpdateMemoryUnit return nil for a missing unit.
	GetMemoryUnit(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string) (any, error)
	UpdateMemoryUnit(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string, u *MemoryUpdate) (any, error)

	ListDocuments(ctx context.Context, rc *engine.RequestContext, bankID string, searchQuery *string, limit, offset int) (any, error)
	// GetDocument returns nil for a missing document.
	GetDocument(ctx context.Context, rc *engine.RequestContext, documentID, bankID string) (*pyjson.OrderedMap, error)
	DeleteDocument(ctx context.Context, rc *engine.RequestContext, documentID, bankID string) (*pyjson.OrderedMap, error)
	// UpdateDocument returns false for a missing document.
	UpdateDocument(ctx context.Context, rc *engine.RequestContext, documentID, bankID string, u *DocumentUpdate) (bool, error)

	ListOperations(ctx context.Context, rc *engine.RequestContext, bankID string, q *OperationsQuery) (any, error)
	GetOperationStatus(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (any, error)
	CancelOperation(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (any, error)

	// ListMentalModels lists with detail "metadata" and staleness.
	ListMentalModels(ctx context.Context, rc *engine.RequestContext, bankID string, tags []string, limit, offset int) (*ItemPage, error)
	// GetMentalModel, UpdateMentalModel and ClearMentalModel return nil for a missing model.
	GetMentalModel(ctx context.Context, rc *engine.RequestContext, bankID, mentalModelID, detail string) (any, error)
	CreateMentalModel(ctx context.Context, rc *engine.RequestContext, p *MentalModelCreate) (*pyjson.OrderedMap, error)
	UpdateMentalModel(ctx context.Context, rc *engine.RequestContext, p *MentalModelUpdate) (any, error)
	DeleteMentalModel(ctx context.Context, rc *engine.RequestContext, bankID, mentalModelID string) (bool, error)
	SubmitAsyncRefreshMentalModel(ctx context.Context, rc *engine.RequestContext, bankID, mentalModelID string) (*pyjson.OrderedMap, error)
	ClearMentalModel(ctx context.Context, rc *engine.RequestContext, bankID, mentalModelID string) (*pyjson.OrderedMap, error)

	ListDirectives(ctx context.Context, rc *engine.RequestContext, bankID string, tags []string, activeOnly bool, limit, offset int) (*ItemPage, error)
	CreateDirective(ctx context.Context, rc *engine.RequestContext, p *DirectiveCreate) (any, error)
	DeleteDirective(ctx context.Context, rc *engine.RequestContext, bankID, directiveID string) (bool, error)

	// ListPageNodes returns the flat folder/page nodes with staleness, in tree order.
	ListPageNodes(ctx context.Context, rc *engine.RequestContext, bankID string) ([]*pyjson.OrderedMap, error)
	SearchPages(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int, minScores *MinScores) ([]any, error)
	SearchMentalModels(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int, minScores *MinScores) ([]any, error)
	// GetPage returns the page node merged with its model's content; nil for a missing page.
	GetPage(ctx context.Context, rc *engine.RequestContext, bankID, pageID string) (*pyjson.OrderedMap, error)
	CreatePageFolder(ctx context.Context, rc *engine.RequestContext, bankID, name string, parentID *string) (*pyjson.OrderedMap, error)
	// CreatePage returns nil when the folder already holds a page of that name.
	CreatePage(ctx context.Context, rc *engine.RequestContext, p *PageCreate) (*pyjson.OrderedMap, error)
	// UpdatePageNode returns nil for a missing node.
	UpdatePageNode(ctx context.Context, rc *engine.RequestContext, p *PageNodeUpdate) (*pyjson.OrderedMap, error)
	DeletePageNode(ctx context.Context, rc *engine.RequestContext, bankID, nodeID string) (bool, error)
}

// ItemPage is a MentalModelPage or DirectivePage: one page of items and the total.
type ItemPage struct {
	Items any
	Total int
}

// MentalModelCreate are create_mental_model's keyword arguments; Content is always "".
type MentalModelCreate struct {
	BankID        string
	Name          string
	SourceQuery   string
	Content       string
	MentalModelID *string
	Tags          []string
	MaxTokens     int
	// Trigger is the trigger patch (see TriggerPatch); never nil here.
	Trigger *pyjson.OrderedMap
}

// MentalModelUpdate are update_mental_model's keyword arguments; Trigger is left out when nil.
type MentalModelUpdate struct {
	BankID        string
	MentalModelID string
	Name          *string
	SourceQuery   *string
	MaxTokens     *int
	Tags          []string
	Trigger       *pyjson.OrderedMap
}

// DirectiveCreate are create_directive's arguments.
type DirectiveCreate struct {
	BankID   string
	Name     string
	Content  string
	Priority int
	IsActive bool
	Tags     []string
}

// PageCreate are create_page's keyword arguments; Content is always "", Tags is nil for none.
type PageCreate struct {
	BankID      string
	Name        string
	SourceQuery string
	Content     string
	ParentID    *string
	Tags        []string
	MaxTokens   *int
	Trigger     *pyjson.OrderedMap
}

// PageNodeUpdate are update_page_node's keyword arguments. KeepParent leaves the node where it
// is; otherwise ParentID is the new parent, nil for the root.
type PageNodeUpdate struct {
	BankID      string
	NodeID      string
	Name        *string
	KeepParent  bool
	ParentID    *string
	SourceQuery *string
	Tags        []string
	MaxTokens   *int
	Trigger     *pyjson.OrderedMap
}

// DocumentUpdate are update_document's keyword arguments; nil is a field the caller left out.
// ObservationScopes is a mode name or a [][]string.
type DocumentUpdate struct {
	Tags, AddTags, RemoveTags []string
	ObservationScopes         any
}

// Budget is the engine's search budget.
type Budget string

const (
	BudgetLow  Budget = "low"
	BudgetMid  Budget = "mid"
	BudgetHigh Budget = "high"
)

// RecallParams are recall_async's keyword arguments. Tags and TagsMatch are set together; a nil
// pointer is a keyword the tool leaves out.
type RecallParams struct {
	BankID             string
	Query              string
	FactTypes          []string
	PreferObservations *bool
	Budget             Budget
	MaxTokens          int
	IncludeChunks      bool
	MaxChunkTokens     int
	IncludeEntities    bool
	MaxEntityTokens    int
	IncludeSourceFacts bool
	MaxSourceFacts     int
	Tags               []string
	TagsMatch          *tags.Match
	TagGroups          []tags.Group
	QuestionDate       *pyiso.DateTime
	MinScores          *MinScores
	TemporalWindow     *TemporalWindow
	// Rerank is set when the caller sent rerank; Prune and Dedup are then the keywords.
	Rerank       bool
	Prune, Dedup *bool
}

// MinScores is the validated min_scores object.
type MinScores struct{ Semantic, Keyword, Reranker, Final *float64 }

// TemporalWindow is the validated temporal_window object, both bounds aware.
type TemporalWindow struct{ Start, End time.Time }

// ReflectParams are reflect_async's keyword arguments; ResponseSchema and Tags are left out when nil.
type ReflectParams struct {
	BankID             string
	Query              string
	Budget             Budget
	Context            *string
	MaxTokens          int
	ApplyAllDirectives bool
	ResponseSchema     *pyjson.OrderedMap
	Tags               []string
	TagsMatch          *tags.Match
}

// ReflectResult is a reflect result: Dump is model_dump() and StructuredOutput its
// structured_output attribute.
type ReflectResult struct {
	Dump             *pyjson.OrderedMap
	StructuredOutput any
}

// BankUpdate are update_bank's keyword arguments. create_bank passes name and mission (Create is
// set); the update_bank tool passes name and config_updates, with mission folded into them.
type BankUpdate struct {
	Create        bool
	Name          *string
	Mission       *string
	ConfigUpdates *pyjson.OrderedMap
}

// MemoryListQuery are list_memory_units' arguments.
type MemoryListQuery struct {
	BankID      string
	FactType    *string
	SearchQuery *string
	Limit       int
	Offset      int
	Tags        []string
	TagsMatch   tags.Match
}

// MemoryUpdate are update_memory_unit's keyword arguments: update_memory sets the edit fields,
// invalidate_memory sets State and Reason.
type MemoryUpdate struct {
	Text, Context                           *string
	OccurredStart, OccurredEnd, MentionedAt *string
	NewFactType                             *string
	Entities                                []string
	ResolveEntities                         bool
	State, Reason                           *string
}

// OperationsQuery are list_operations' keyword arguments.
type OperationsQuery struct {
	Status         *string
	TaskType       *string
	Limit          int
	Offset         int
	ExcludeParents bool
}

// ValidationError is an operation validator's refusal; the tools report it like any error but log
// it as a rejection.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }
