package catalog

import (
	"reflect"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Field order is the multi-bank property order; no default tag = required, the tag holds the default
// as JSON; nil = null. BankID is multi-bank only (TestCatalogCoverage checks all of it).

type RetainArgs struct {
	Content           string             `json:"content"`
	Context           string             `json:"context" default:"\"general\""`
	Timestamp         *string            `json:"timestamp" default:"null"`
	Tags              []string           `json:"tags" default:"null"`
	Metadata          *pyjson.OrderedMap `json:"metadata" default:"null"`
	DocumentID        *string            `json:"document_id" default:"null"`
	BankID            *string            `json:"bank_id" default:"null"`
	Strategy          *string            `json:"strategy" default:"null"`
	UpdateMode        *string            `json:"update_mode" default:"null"`
	ObservationScopes any                `json:"observation_scopes" default:"null"`
}

type SyncRetainArgs struct {
	Content           string             `json:"content"`
	Context           string             `json:"context" default:"\"general\""`
	Timestamp         *string            `json:"timestamp" default:"null"`
	Tags              []string           `json:"tags" default:"null"`
	Metadata          *pyjson.OrderedMap `json:"metadata" default:"null"`
	DocumentID        *string            `json:"document_id" default:"null"`
	BankID            *string            `json:"bank_id" default:"null"`
	Strategy          *string            `json:"strategy" default:"null"`
	ObservationScopes any                `json:"observation_scopes" default:"null"`
}

type RecallArgs struct {
	Query                string               `json:"query"`
	MaxTokens            int                  `json:"max_tokens" default:"4096"`
	Budget               string               `json:"budget" default:"\"high\""`
	Types                []string             `json:"types" default:"null"`
	PreferObservations   *bool                `json:"prefer_observations" default:"null"`
	Tags                 []string             `json:"tags" default:"null"`
	TagsMatch            string               `json:"tags_match" default:"\"any\""`
	TagGroups            []*pyjson.OrderedMap `json:"tag_groups" default:"null"`
	QueryTimestamp       *string              `json:"query_timestamp" default:"null"`
	MinScores            *pyjson.OrderedMap   `json:"min_scores" default:"null"`
	TemporalWindow       *pyjson.OrderedMap   `json:"temporal_window" default:"null"`
	Rerank               *pyjson.OrderedMap   `json:"rerank" default:"null"`
	IncludeChunks        bool                 `json:"include_chunks" default:"false"`
	MaxChunkTokens       int                  `json:"max_chunk_tokens" default:"8192"`
	IncludeEntities      bool                 `json:"include_entities" default:"false"`
	MaxEntityTokens      int                  `json:"max_entity_tokens" default:"500"`
	IncludeSourceFacts   bool                 `json:"include_source_facts" default:"false"`
	MaxSourceFactsTokens int                  `json:"max_source_facts_tokens" default:"4096"`
	BankID               *string              `json:"bank_id" default:"null"`
}

type ReflectArgs struct {
	Query              string             `json:"query"`
	Context            *string            `json:"context" default:"null"`
	Budget             string             `json:"budget" default:"\"low\""`
	MaxTokens          int                `json:"max_tokens" default:"4096"`
	ResponseSchema     *pyjson.OrderedMap `json:"response_schema" default:"null"`
	Tags               []string           `json:"tags" default:"null"`
	TagsMatch          string             `json:"tags_match" default:"\"any\""`
	ApplyAllDirectives bool               `json:"apply_all_directives" default:"false"`
	IncludeBasedOn     bool               `json:"include_based_on" default:"false"`
	IncludeTrace       bool               `json:"include_trace" default:"false"`
	BankID             *string            `json:"bank_id" default:"null"`
}

type ListBanksArgs struct {
	Query  *string `json:"query" default:"null"`
	Limit  int     `json:"limit" default:"100"`
	Offset int     `json:"offset" default:"0"`
}

type CreateBankArgs struct {
	BankID  string  `json:"bank_id"`
	Name    *string `json:"name" default:"null"`
	Mission *string `json:"mission" default:"null"`
}

// TriggerInput is the inline trigger object. Set holds the names of the fields the caller sent,
// in field order: the trigger patch keeps only those.
type TriggerInput struct {
	Mode                                     *string              `json:"mode" default:"null"`
	RefreshAfterConsolidation                *bool                `json:"refresh_after_consolidation" default:"null"`
	RefreshCron                              *string              `json:"refresh_cron" default:"null"`
	FullRefreshCron                          *string              `json:"full_refresh_cron" default:"null"`
	MinRefreshIntervalSeconds                *int                 `json:"min_refresh_interval_seconds" default:"null"`
	FactTypes                                []string             `json:"fact_types" default:"null"`
	ExcludeMentalModels                      *bool                `json:"exclude_mental_models" default:"null"`
	ExcludeMentalModelIDs                    []string             `json:"exclude_mental_model_ids" default:"null"`
	TagsMatch                                *string              `json:"tags_match" default:"null"`
	TagGroups                                []*pyjson.OrderedMap `json:"tag_groups" default:"null"`
	IncludeChunks                            *bool                `json:"include_chunks" default:"null"`
	RecallMaxTokens                          *int                 `json:"recall_max_tokens" default:"null"`
	RecallChunksMaxTokens                    *int                 `json:"recall_chunks_max_tokens" default:"null"`
	Budget                                   *string              `json:"budget" default:"null"`
	ReflectSearchObservationsMaxTokens       *int                 `json:"reflect_search_observations_max_tokens" default:"null"`
	ReflectSearchObservationsIncludeEntities *bool                `json:"reflect_search_observations_include_entities" default:"null"`
	ResponseSchema                           *pyjson.OrderedMap   `json:"response_schema" default:"null"`
	KeepTrace                                *bool                `json:"keep_trace" default:"null"`
	Set                                      []string             `json:"-"`
}

type ListMentalModelsArgs struct {
	Tags   []string `json:"tags" default:"null"`
	Limit  int      `json:"limit" default:"100"`
	Offset int      `json:"offset" default:"0"`
	BankID *string  `json:"bank_id" default:"null"`
}

type GetMentalModelArgs struct {
	MentalModelID string  `json:"mental_model_id"`
	Detail        string  `json:"detail" default:"\"full\""`
	BankID        *string `json:"bank_id" default:"null"`
}

type CreateMentalModelArgs struct {
	Name                             string        `json:"name"`
	SourceQuery                      string        `json:"source_query"`
	MentalModelID                    *string       `json:"mental_model_id" default:"null"`
	Tags                             []string      `json:"tags" default:"null"`
	Trigger                          *TriggerInput `json:"trigger" default:"null"`
	TagsMatch                        *string       `json:"tags_match" default:"null"`
	MaxTokens                        int           `json:"max_tokens" default:"2048"`
	TriggerRefreshAfterConsolidation *bool         `json:"trigger_refresh_after_consolidation" default:"null"`
	BankID                           *string       `json:"bank_id" default:"null"`
}

type UpdateMentalModelArgs struct {
	MentalModelID                    string        `json:"mental_model_id"`
	Name                             *string       `json:"name" default:"null"`
	SourceQuery                      *string       `json:"source_query" default:"null"`
	MaxTokens                        *int          `json:"max_tokens" default:"null"`
	Tags                             []string      `json:"tags" default:"null"`
	Trigger                          *TriggerInput `json:"trigger" default:"null"`
	TagsMatch                        *string       `json:"tags_match" default:"null"`
	TriggerRefreshAfterConsolidation *bool         `json:"trigger_refresh_after_consolidation" default:"null"`
	BankID                           *string       `json:"bank_id" default:"null"`
}

type DeleteMentalModelArgs struct {
	MentalModelID string  `json:"mental_model_id"`
	BankID        *string `json:"bank_id" default:"null"`
}

type RefreshMentalModelArgs struct {
	MentalModelID string  `json:"mental_model_id"`
	BankID        *string `json:"bank_id" default:"null"`
}

type ClearMentalModelArgs struct {
	MentalModelID string  `json:"mental_model_id"`
	BankID        *string `json:"bank_id" default:"null"`
}

type ListDirectivesArgs struct {
	Tags       []string `json:"tags" default:"null"`
	ActiveOnly bool     `json:"active_only" default:"true"`
	Limit      int      `json:"limit" default:"100"`
	Offset     int      `json:"offset" default:"0"`
	BankID     *string  `json:"bank_id" default:"null"`
}

type CreateDirectiveArgs struct {
	Name     string   `json:"name"`
	Content  string   `json:"content"`
	Priority int      `json:"priority" default:"0"`
	IsActive bool     `json:"is_active" default:"true"`
	Tags     []string `json:"tags" default:"null"`
	BankID   *string  `json:"bank_id" default:"null"`
}

type DeleteDirectiveArgs struct {
	DirectiveID string  `json:"directive_id"`
	BankID      *string `json:"bank_id" default:"null"`
}

type ListMemoriesArgs struct {
	Type      *string  `json:"type" default:"null"`
	Q         *string  `json:"q" default:"null"`
	Limit     int      `json:"limit" default:"100"`
	Offset    int      `json:"offset" default:"0"`
	BankID    *string  `json:"bank_id" default:"null"`
	Tags      []string `json:"tags" default:"null"`
	TagsMatch string   `json:"tags_match" default:"\"any\""`
}

type GetMemoryArgs struct {
	MemoryID string  `json:"memory_id"`
	BankID   *string `json:"bank_id" default:"null"`
}

type UpdateMemoryArgs struct {
	MemoryID        string   `json:"memory_id"`
	Text            *string  `json:"text" default:"null"`
	Context         *string  `json:"context" default:"null"`
	OccurredStart   *string  `json:"occurred_start" default:"null"`
	OccurredEnd     *string  `json:"occurred_end" default:"null"`
	MentionedAt     *string  `json:"mentioned_at" default:"null"`
	FactType        *string  `json:"fact_type" default:"null"`
	Entities        []string `json:"entities" default:"null"`
	ResolveEntities bool     `json:"resolve_entities" default:"true"`
	BankID          *string  `json:"bank_id" default:"null"`
}

type InvalidateMemoryArgs struct {
	MemoryID string  `json:"memory_id"`
	Reason   *string `json:"reason" default:"null"`
	Restore  bool    `json:"restore" default:"false"`
	BankID   *string `json:"bank_id" default:"null"`
}

type ListDocumentsArgs struct {
	Q      *string `json:"q" default:"null"`
	Limit  int     `json:"limit" default:"100"`
	Offset int     `json:"offset" default:"0"`
	BankID *string `json:"bank_id" default:"null"`
}

type GetDocumentArgs struct {
	DocumentID string  `json:"document_id"`
	BankID     *string `json:"bank_id" default:"null"`
}

type UpdateDocumentArgs struct {
	DocumentID        string   `json:"document_id"`
	Tags              []string `json:"tags" default:"null"`
	AddTags           []string `json:"add_tags" default:"null"`
	RemoveTags        []string `json:"remove_tags" default:"null"`
	ObservationScopes any      `json:"observation_scopes" default:"null"`
	BankID            *string  `json:"bank_id" default:"null"`
}

type DeleteDocumentArgs struct {
	DocumentID string  `json:"document_id"`
	BankID     *string `json:"bank_id" default:"null"`
}

type ListOperationsArgs struct {
	Status         *string `json:"status" default:"null"`
	Type           *string `json:"type" default:"null"`
	Limit          int     `json:"limit" default:"20"`
	Offset         int     `json:"offset" default:"0"`
	ExcludeParents bool    `json:"exclude_parents" default:"false"`
	BankID         *string `json:"bank_id" default:"null"`
}

type GetOperationArgs struct {
	OperationID string  `json:"operation_id"`
	BankID      *string `json:"bank_id" default:"null"`
}

type CancelOperationArgs struct {
	OperationID string  `json:"operation_id"`
	BankID      *string `json:"bank_id" default:"null"`
}

type ListTagsArgs struct {
	Q      *string `json:"q" default:"null"`
	Limit  int     `json:"limit" default:"100"`
	Offset int     `json:"offset" default:"0"`
	BankID *string `json:"bank_id" default:"null"`
}

type GetBankArgs struct {
	BankID *string `json:"bank_id" default:"null"`
}

type GetBankStatsArgs struct {
	BankID *string `json:"bank_id" default:"null"`
}

type UpdateBankArgs struct {
	Name          *string            `json:"name" default:"null"`
	Mission       *string            `json:"mission" default:"null"`
	ConfigUpdates *pyjson.OrderedMap `json:"config_updates" default:"null"`
	BankID        *string            `json:"bank_id" default:"null"`
}

type DeleteBankArgs struct {
	BankID *string `json:"bank_id" default:"null"`
}

type ClearMemoriesArgs struct {
	Type   *string `json:"type" default:"null"`
	BankID *string `json:"bank_id" default:"null"`
}

type GetPageTreeArgs struct {
	BankID *string `json:"bank_id" default:"null"`
}

type SearchPagesArgs struct {
	Query     string             `json:"query"`
	Limit     int                `json:"limit" default:"10"`
	MinScores *pyjson.OrderedMap `json:"min_scores" default:"null"`
	BankID    *string            `json:"bank_id" default:"null"`
}

type SearchMentalModelsArgs struct {
	Query     string             `json:"query"`
	Limit     int                `json:"limit" default:"10"`
	MinScores *pyjson.OrderedMap `json:"min_scores" default:"null"`
	BankID    *string            `json:"bank_id" default:"null"`
}

type ListSessionsArgs struct {
	StartDate *string `json:"start_date" default:"null"`
	EndDate   *string `json:"end_date" default:"null"`
	Cursor    *string `json:"cursor" default:"null"`
	Limit     int     `json:"limit" default:"50"`
	BankID    *string `json:"bank_id" default:"null"`
}

type SearchSessionsArgs struct {
	Query      string   `json:"query"`
	SessionIDs []string `json:"session_ids" default:"null"`
	StartDate  *string  `json:"start_date" default:"null"`
	EndDate    *string  `json:"end_date" default:"null"`
	Role       *string  `json:"role" default:"null"`
	Limit      int      `json:"limit" default:"25"`
	BankID     *string  `json:"bank_id" default:"null"`
}

type GetSessionArgs struct {
	SessionID string  `json:"session_id"`
	FromSeq   int     `json:"from_seq" default:"1"`
	ToSeq     *int    `json:"to_seq" default:"null"`
	Limit     int     `json:"limit" default:"60"`
	BankID    *string `json:"bank_id" default:"null"`
}

type GetPageArgs struct {
	PageID string  `json:"page_id"`
	BankID *string `json:"bank_id" default:"null"`
}

type CreatePageFolderArgs struct {
	Name     string  `json:"name"`
	ParentID *string `json:"parent_id" default:"null"`
	BankID   *string `json:"bank_id" default:"null"`
}

type CreatePageArgs struct {
	Name                      string        `json:"name"`
	SourceQuery               string        `json:"source_query"`
	ParentID                  *string       `json:"parent_id" default:"null"`
	Tags                      []string      `json:"tags" default:"null"`
	MaxTokens                 *int          `json:"max_tokens" default:"null"`
	Trigger                   *TriggerInput `json:"trigger" default:"null"`
	RefreshAfterConsolidation *bool         `json:"refresh_after_consolidation" default:"null"`
	BankID                    *string       `json:"bank_id" default:"null"`
}

type UpdatePageNodeArgs struct {
	NodeID                    string        `json:"node_id"`
	Name                      *string       `json:"name" default:"null"`
	ParentID                  *string       `json:"parent_id" default:"null"`
	SourceQuery               *string       `json:"source_query" default:"null"`
	Tags                      []string      `json:"tags" default:"null"`
	MaxTokens                 *int          `json:"max_tokens" default:"null"`
	Trigger                   *TriggerInput `json:"trigger" default:"null"`
	RefreshAfterConsolidation *bool         `json:"refresh_after_consolidation" default:"null"`
	BankID                    *string       `json:"bank_id" default:"null"`
}

type DeletePageNodeArgs struct {
	NodeID string  `json:"node_id"`
	BankID *string `json:"bank_id" default:"null"`
}

type ListKnowledgeBanksArgs struct {
	Query  *string `json:"query" default:"null"`
	Limit  int     `json:"limit" default:"100"`
	Offset int     `json:"offset" default:"0"`
}

type CreateKnowledgeBankArgs struct {
	BankID string `json:"bank_id"`
}

type GetKnowledgeBankArgs struct {
	BankID *string `json:"bank_id" default:"null"`
}

type DeleteKnowledgeBankArgs struct {
	BankID *string `json:"bank_id" default:"null"`
}

type SearchKnowledgeBankArgs struct {
	Query           string               `json:"query"`
	MaxTokens       int                  `json:"max_tokens" default:"4096"`
	Budget          string               `json:"budget" default:"\"mid\""`
	Tags            []string             `json:"tags" default:"null"`
	TagsMatch       string               `json:"tags_match" default:"\"any\""`
	TagGroups       []*pyjson.OrderedMap `json:"tag_groups" default:"null"`
	DocumentIDs     []string             `json:"document_ids" default:"null"`
	MediaTypes      []string             `json:"media_types" default:"null"`
	EnableReranking *bool                `json:"enable_reranking" default:"null"`
	BankID          *string              `json:"bank_id" default:"null"`
}

type IngestKnowledgeTextArgs struct {
	Text       string   `json:"text"`
	DocumentID *string  `json:"document_id" default:"null"`
	Filename   *string  `json:"filename" default:"null"`
	Tags       []string `json:"tags" default:"null"`
	Strategy   *string  `json:"strategy" default:"null"`
	BankID     *string  `json:"bank_id" default:"null"`
}

type ListKnowledgeDocumentsArgs struct {
	Q         *string  `json:"q" default:"null"`
	Status    *string  `json:"status" default:"null"`
	MediaType *string  `json:"media_type" default:"null"`
	Tags      []string `json:"tags" default:"null"`
	Limit     int      `json:"limit" default:"50"`
	Offset    int      `json:"offset" default:"0"`
	BankID    *string  `json:"bank_id" default:"null"`
}

type GetKnowledgeDocumentArgs struct {
	DocumentID string  `json:"document_id"`
	BankID     *string `json:"bank_id" default:"null"`
}

type DeleteKnowledgeDocumentArgs struct {
	DocumentID string  `json:"document_id"`
	BankID     *string `json:"bank_id" default:"null"`
}

type ListKnowledgeTagsArgs struct {
	Q      *string `json:"q" default:"null"`
	Limit  int     `json:"limit" default:"100"`
	Offset int     `json:"offset" default:"0"`
	BankID *string `json:"bank_id" default:"null"`
}

var argTypes = map[string]reflect.Type{
	"retain":                    reflect.TypeFor[RetainArgs](),
	"sync_retain":               reflect.TypeFor[SyncRetainArgs](),
	"recall":                    reflect.TypeFor[RecallArgs](),
	"reflect":                   reflect.TypeFor[ReflectArgs](),
	"list_banks":                reflect.TypeFor[ListBanksArgs](),
	"create_bank":               reflect.TypeFor[CreateBankArgs](),
	"list_mental_models":        reflect.TypeFor[ListMentalModelsArgs](),
	"search_mental_models":      reflect.TypeFor[SearchMentalModelsArgs](),
	"get_mental_model":          reflect.TypeFor[GetMentalModelArgs](),
	"create_mental_model":       reflect.TypeFor[CreateMentalModelArgs](),
	"update_mental_model":       reflect.TypeFor[UpdateMentalModelArgs](),
	"delete_mental_model":       reflect.TypeFor[DeleteMentalModelArgs](),
	"refresh_mental_model":      reflect.TypeFor[RefreshMentalModelArgs](),
	"clear_mental_model":        reflect.TypeFor[ClearMentalModelArgs](),
	"list_directives":           reflect.TypeFor[ListDirectivesArgs](),
	"create_directive":          reflect.TypeFor[CreateDirectiveArgs](),
	"delete_directive":          reflect.TypeFor[DeleteDirectiveArgs](),
	"list_memories":             reflect.TypeFor[ListMemoriesArgs](),
	"get_memory":                reflect.TypeFor[GetMemoryArgs](),
	"update_memory":             reflect.TypeFor[UpdateMemoryArgs](),
	"invalidate_memory":         reflect.TypeFor[InvalidateMemoryArgs](),
	"list_documents":            reflect.TypeFor[ListDocumentsArgs](),
	"get_document":              reflect.TypeFor[GetDocumentArgs](),
	"update_document":           reflect.TypeFor[UpdateDocumentArgs](),
	"delete_document":           reflect.TypeFor[DeleteDocumentArgs](),
	"list_operations":           reflect.TypeFor[ListOperationsArgs](),
	"get_operation":             reflect.TypeFor[GetOperationArgs](),
	"cancel_operation":          reflect.TypeFor[CancelOperationArgs](),
	"list_tags":                 reflect.TypeFor[ListTagsArgs](),
	"get_bank":                  reflect.TypeFor[GetBankArgs](),
	"get_bank_stats":            reflect.TypeFor[GetBankStatsArgs](),
	"update_bank":               reflect.TypeFor[UpdateBankArgs](),
	"delete_bank":               reflect.TypeFor[DeleteBankArgs](),
	"clear_memories":            reflect.TypeFor[ClearMemoriesArgs](),
	"get_page_tree":             reflect.TypeFor[GetPageTreeArgs](),
	"search_pages":              reflect.TypeFor[SearchPagesArgs](),
	"get_page":                  reflect.TypeFor[GetPageArgs](),
	"create_page_folder":        reflect.TypeFor[CreatePageFolderArgs](),
	"create_page":               reflect.TypeFor[CreatePageArgs](),
	"update_page_node":          reflect.TypeFor[UpdatePageNodeArgs](),
	"delete_page_node":          reflect.TypeFor[DeletePageNodeArgs](),
	"list_knowledge_banks":      reflect.TypeFor[ListKnowledgeBanksArgs](),
	"create_knowledge_bank":     reflect.TypeFor[CreateKnowledgeBankArgs](),
	"get_knowledge_bank":        reflect.TypeFor[GetKnowledgeBankArgs](),
	"delete_knowledge_bank":     reflect.TypeFor[DeleteKnowledgeBankArgs](),
	"search_knowledge_bank":     reflect.TypeFor[SearchKnowledgeBankArgs](),
	"ingest_knowledge_text":     reflect.TypeFor[IngestKnowledgeTextArgs](),
	"list_knowledge_documents":  reflect.TypeFor[ListKnowledgeDocumentsArgs](),
	"get_knowledge_document":    reflect.TypeFor[GetKnowledgeDocumentArgs](),
	"delete_knowledge_document": reflect.TypeFor[DeleteKnowledgeDocumentArgs](),
	"list_knowledge_tags":       reflect.TypeFor[ListKnowledgeTagsArgs](),
	"list_sessions":             reflect.TypeFor[ListSessionsArgs](),
	"search_sessions":           reflect.TypeFor[SearchSessionsArgs](),
	"get_session":               reflect.TypeFor[GetSessionArgs](),
}

// ArgsType is the argument struct type of a canonical tool name.
func ArgsType(name string) (reflect.Type, bool) {
	t, ok := argTypes[name]
	return t, ok
}
