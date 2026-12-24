package plugin

// Code generated from Hindsight 1.4.1's extensions/operation_validator.py. DO NOT EDIT.

// BankRead names what is read of a bank.
type BankRead string

// The operations of BankRead.
const (
	ExportKnowledgeBase   BankRead = "export_knowledge_base"
	GetBankConfig         BankRead = "get_bank_config"
	GetBankProfile        BankRead = "get_bank_profile"
	GetBankStats          BankRead = "get_bank_stats"
	GetChunk              BankRead = "get_chunk"
	GetDirective          BankRead = "get_directive"
	GetDocument           BankRead = "get_document"
	GetDocumentHistory    BankRead = "get_document_history"
	GetEntity             BankRead = "get_entity"
	GetEntityGraph        BankRead = "get_entity_graph"
	GetEntityState        BankRead = "get_entity_state"
	GetGraphData          BankRead = "get_graph_data"
	GetKnowledgeBaseTree  BankRead = "get_knowledge_base_tree"
	GetKnowledgePage      BankRead = "get_knowledge_page"
	GetStatsSummary       BankRead = "get_stats_summary"
	GetMemoriesTimeseries BankRead = "get_memories_timeseries"
	GetMemoryUnit         BankRead = "get_memory_unit"
	GetMentalModelHistory BankRead = "get_mental_model_history"
	GetObservationHistory BankRead = "get_observation_history"
	GetOperationStatus    BankRead = "get_operation_status"
	GetSession            BankRead = "get_session"
	ListBankAliases       BankRead = "list_bank_aliases"
	ListDirectives        BankRead = "list_directives"
	ListDocumentChunks    BankRead = "list_document_chunks"
	ListDocuments         BankRead = "list_documents"
	ListEntities          BankRead = "list_entities"
	ListMemoryUnits       BankRead = "list_memory_units"
	ListMentalModelTags   BankRead = "list_mental_model_tags"
	ListMentalModels      BankRead = "list_mental_models"
	ListObservationScopes BankRead = "list_observation_scopes"
	ListOperations        BankRead = "list_operations"
	ListSessions          BankRead = "list_sessions"
	ListTags              BankRead = "list_tags"
	ListWebhookDeliveries BankRead = "list_webhook_deliveries"
	ListWebhooks          BankRead = "list_webhooks"
	SearchKnowledgeBase   BankRead = "search_knowledge_base"
	SearchMentalModels    BankRead = "search_mental_models"
	SearchSessions        BankRead = "search_sessions"
)

// BankWrite names what is changed in a bank.
type BankWrite string

// The operations of BankWrite.
const (
	AppendSession                     BankWrite = "append_session"
	CancelOperation                   BankWrite = "cancel_operation"
	ClearMentalModel                  BankWrite = "clear_mental_model"
	ClearObservations                 BankWrite = "clear_observations"
	ClearObservationsForMemory        BankWrite = "clear_observations_for_memory"
	CreateBankAlias                   BankWrite = "create_bank_alias"
	CreateDirective                   BankWrite = "create_directive"
	CreateKnowledgeFolder             BankWrite = "create_knowledge_folder"
	CreateKnowledgePage               BankWrite = "create_knowledge_page"
	CreateMentalModel                 BankWrite = "create_mental_model"
	CreateWebhook                     BankWrite = "create_webhook"
	DeleteBank                        BankWrite = "delete_bank"
	DeleteBankAlias                   BankWrite = "delete_bank_alias"
	DeleteDirective                   BankWrite = "delete_directive"
	DeleteDocument                    BankWrite = "delete_document"
	DeleteKnowledgeNode               BankWrite = "delete_knowledge_node"
	DeleteMentalModel                 BankWrite = "delete_mental_model"
	DeleteOperation                   BankWrite = "delete_operation"
	DeleteSession                     BankWrite = "delete_session"
	DeleteWebhook                     BankWrite = "delete_webhook"
	ImportDocuments                   BankWrite = "import_documents"
	MoveKnowledgeNode                 BankWrite = "move_knowledge_node"
	RenameKnowledgeNode               BankWrite = "rename_knowledge_node"
	ReprocessDocument                 BankWrite = "reprocess_document"
	ResetBankConfig                   BankWrite = "reset_bank_config"
	RetryFailedConsolidation          BankWrite = "retry_failed_consolidation"
	RetryOperation                    BankWrite = "retry_operation"
	RunConsolidation                  BankWrite = "run_consolidation"
	SetBankMission                    BankWrite = "set_bank_mission"
	SubmitAsyncConsolidation          BankWrite = "submit_async_consolidation"
	SubmitAsyncGraphMaintenance       BankWrite = "submit_async_graph_maintenance"
	SubmitAsyncVectorIndexMaintenance BankWrite = "submit_async_vector_index_maintenance"
	UpdateSession                     BankWrite = "update_session"
	UpdateBank                        BankWrite = "update_bank"
	UpdateBankConfig                  BankWrite = "update_bank_config"
	UpdateBankDisposition             BankWrite = "update_bank_disposition"
	UpdateDirective                   BankWrite = "update_directive"
	UpdateDocument                    BankWrite = "update_document"
	UpdateKnowledgePage               BankWrite = "update_knowledge_page"
	UpdateMemoryUnit                  BankWrite = "update_memory_unit"
	UpdateMentalModel                 BankWrite = "update_mental_model"
	UpdateWebhook                     BankWrite = "update_webhook"
)

// KnowledgeBankRead names what is read of a knowledge bank.
type KnowledgeBankRead string

// The operations of KnowledgeBankRead.
const (
	GetKnowledgeBank            KnowledgeBankRead = "get_knowledge_bank"
	ListKnowledgeBankDocuments  KnowledgeBankRead = "list_knowledge_bank_documents"
	GetKnowledgeBankDocument    KnowledgeBankRead = "get_knowledge_bank_document"
	SearchKnowledgeBank         KnowledgeBankRead = "search_knowledge_bank"
	GetKnowledgeBankConfig      KnowledgeBankRead = "get_knowledge_bank_config"
	ListKnowledgeBankTags       KnowledgeBankRead = "list_knowledge_bank_tags"
	ListKnowledgeBankOperations KnowledgeBankRead = "list_knowledge_bank_operations"
	GetKnowledgeBankOperation   KnowledgeBankRead = "get_knowledge_bank_operation"
)

// KnowledgeBankWrite names what is changed in a knowledge bank.
type KnowledgeBankWrite string

// The operations of KnowledgeBankWrite.
const (
	IngestKnowledgeBank          KnowledgeBankWrite = "ingest_knowledge_bank"
	DeleteKnowledgeBankDocument  KnowledgeBankWrite = "delete_knowledge_bank_document"
	DeleteKnowledgeBank          KnowledgeBankWrite = "delete_knowledge_bank"
	UpdateKnowledgeBankConfig    KnowledgeBankWrite = "update_knowledge_bank_config"
	ResetKnowledgeBankConfig     KnowledgeBankWrite = "reset_knowledge_bank_config"
	CancelKnowledgeBankOperation KnowledgeBankWrite = "cancel_knowledge_bank_operation"
	RetryKnowledgeBankOperation  KnowledgeBankWrite = "retry_knowledge_bank_operation"
	DeleteKnowledgeBankOperation KnowledgeBankWrite = "delete_knowledge_bank_operation"
)

// PrecheckOperation names a costly request, before its body is read.
type PrecheckOperation string

// The operations of PrecheckOperation.
const (
	PrecheckDryRunExtract      PrecheckOperation = "dry_run_extract"
	PrecheckFilesRetain        PrecheckOperation = "files_retain"
	PrecheckMentalModelCreate  PrecheckOperation = "mental_model_create"
	PrecheckMentalModelRefresh PrecheckOperation = "mental_model_refresh"
	PrecheckRecall             PrecheckOperation = "recall"
	PrecheckReflect            PrecheckOperation = "reflect"
	PrecheckRetain             PrecheckOperation = "retain"
)
