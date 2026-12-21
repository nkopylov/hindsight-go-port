package configresolver

import (
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

// fieldTypes lists every configurable field in declaration order with the Python types its value
// may have (None aside), in annotation order.
var fieldTypes = []struct {
	name  string
	types []string
}{
	{"llm_gemini_safety_settings", []string{"list"}},
	{"mcp_enabled_tools", []string{"list"}},
	{"retain_chunk_size", []string{"int"}},
	{"retain_structured_chunk_size", []string{"int"}},
	{"retain_extraction_mode", []string{"str"}},
	{"retain_chunking", []string{"str"}},
	{"retain_mission", []string{"str"}},
	{"retain_custom_instructions", []string{"str"}},
	{"retain_default_strategy", []string{"str"}},
	{"retain_strategies", []string{"dict"}},
	{"retain_chunk_batch_size", []string{"int"}},
	{"retain_max_attachments_per_chunk", []string{"int"}},
	{"store_document_text", []string{"bool"}},
	{"default_timezone", []string{"str"}},
	{"enable_observations", []string{"bool"}},
	{"enable_auto_consolidation", []string{"bool"}},
	{"consolidation_use_decision_model", []string{"bool"}},
	{"mental_model_min_refresh_interval_seconds", []string{"int"}},
	{"page_default_trigger", []string{"dict"}},
	{"consolidation_max_memories_per_round", []string{"int"}},
	{"consolidation_llm_batch_size", []string{"int"}},
	{"consolidation_llm_parallelism", []string{"int"}},
	{"consolidation_source_facts_max_tokens", []string{"int"}},
	{"consolidation_source_facts_max_tokens_per_observation", []string{"int"}},
	{"observations_mission", []string{"str"}},
	{"max_observations_per_scope", []string{"int"}},
	{"observation_scope_limits", []string{"list"}},
	{"default_observation_scopes", []string{"str", "list"}},
	{"consolidation_strategies", []string{"list"}},
	{"entity_labels", []string{"list", "dict"}},
	{"entities_allow_free_form", []string{"bool"}},
	{"memory_defense", []string{"dict"}},
	{"reflect_mission", []string{"str"}},
	{"reflect_source_facts_max_tokens", []string{"int"}},
	{"reflect_default_options", []string{"dict"}},
	{"enable_text_search", []string{"bool"}},
	{"enable_temporal_retrieval", []string{"bool"}},
	{"enable_graph_retrieval", []string{"bool"}},
	{"enable_reranking", []string{"bool"}},
	{"recall_prefer_observations", []string{"bool"}},
	{"recall_include_chunks", []string{"bool"}},
	{"recall_max_tokens", []string{"int"}},
	{"recall_chunks_max_tokens", []string{"int"}},
	{"recall_budget_function", []string{"str"}},
	{"recall_budget_fixed_low", []string{"int"}},
	{"recall_budget_fixed_mid", []string{"int"}},
	{"recall_budget_fixed_high", []string{"int"}},
	{"recall_budget_adaptive_low", []string{"float"}},
	{"recall_budget_adaptive_mid", []string{"float"}},
	{"recall_budget_adaptive_high", []string{"float"}},
	{"recall_budget_min", []string{"int"}},
	{"recall_budget_max", []string{"int"}},
	{"disposition_skepticism", []string{"int"}},
	{"disposition_literalism", []string{"int"}},
	{"disposition_empathy", []string{"int"}},
	{"session_document", []string{"bool"}},
	{"session_thoughts", []string{"bool"}},
	{"session_drop_saved_turns", []string{"bool"}},
	{"session_retention_days", []string{"int"}},
	{"session_index_tool_output", []string{"bool"}},
	{"reflect_use_decision_model", []string{"bool"}},
	{"mental_model_refresh_use_decision_model", []string{"bool"}},
	{"mental_model_delta_use_decision_model", []string{"bool"}},
	{"audit_log_enabled", []string{"bool"}},
	{"recall_decision_model_prune", []string{"bool"}},
	{"recall_decision_model_dedup", []string{"bool"}},
	{"knowledge_banks", []string{"list"}},
	{"reflect_kb_search_media_types", []string{"list"}},
	{"reflect_kb_search_apply_tags", []string{"bool"}},
	{"mcp_server_instructions", []string{"str"}},
}

// hashOrder is the iteration order of the configurable field set in the reference process
// (PYTHONHASHSEED=0); error messages and the public config dict follow it (DV-29).
var hashOrder = []string{
	"recall_budget_adaptive_mid", "enable_reranking", "consolidation_strategies", "default_observation_scopes",
	"recall_budget_function", "consolidation_source_facts_max_tokens", "consolidation_max_memories_per_round",
	"recall_budget_max", "retain_strategies", "reflect_mission", "enable_graph_retrieval", "retain_mission",
	"mental_model_delta_use_decision_model", "recall_decision_model_dedup", "recall_budget_adaptive_low",
	"reflect_source_facts_max_tokens", "entity_labels", "reflect_kb_search_media_types", "observations_mission",
	"recall_max_tokens", "disposition_literalism", "recall_budget_adaptive_high", "recall_chunks_max_tokens",
	"mcp_enabled_tools", "mental_model_min_refresh_interval_seconds", "llm_gemini_safety_settings",
	"retain_chunk_batch_size", "session_document", "enable_text_search", "knowledge_banks", "default_timezone",
	"recall_prefer_observations", "reflect_use_decision_model", "entities_allow_free_form", "store_document_text",
	"page_default_trigger", "disposition_skepticism", "session_drop_saved_turns", "session_index_tool_output",
	"max_observations_per_scope", "enable_auto_consolidation", "audit_log_enabled", "retain_default_strategy",
	"recall_budget_fixed_high", "consolidation_source_facts_max_tokens_per_observation", "retain_custom_instructions",
	"observation_scope_limits", "session_thoughts", "recall_include_chunks", "reflect_default_options",
	"retain_chunking", "retain_chunk_size", "session_retention_days", "retain_max_attachments_per_chunk", "recall_decision_model_prune",
	"reflect_kb_search_apply_tags", "recall_budget_min", "mental_model_refresh_use_decision_model",
	"consolidation_llm_batch_size", "retain_structured_chunk_size", "recall_budget_fixed_mid", "memory_defense",
	"disposition_empathy", "consolidation_llm_parallelism", "consolidation_use_decision_model",
	"recall_budget_fixed_low", "retain_extraction_mode", "enable_temporal_retrieval", "enable_observations",
	"mcp_server_instructions",
}

var (
	typesOf      = map[string][]string{}
	configurable = map[string]bool{}
	credential   = map[string]bool{}
	allFields    = map[string]bool{}
	// configurableHead is sorted(list(configurable)[:10]) as error messages print it.
	configurableHead []string
	// publicOrder is the configurable, non-credential fields in the order the API returns them.
	publicOrder []string
)

func init() {
	for _, f := range fieldTypes {
		typesOf[f.name] = f.types
		configurable[f.name] = true
	}
	for _, f := range config.CredentialFields {
		credential[f] = true
	}
	for _, f := range config.Fields {
		allFields[f.Name] = true
	}
	for _, f := range config.Dropped {
		allFields[f] = true
	}
	configurableHead = slices.Sorted(slices.Values(hashOrder[:10]))
	for _, f := range hashOrder {
		if !credential[f] {
			publicOrder = append(publicOrder, f)
		}
	}
}

// crossFieldConstrained are the fields of constraints spanning several fields; an update touching
// one of them is re-validated on the projected configuration.
var crossFieldConstrained = map[string]bool{
	"retain_chunk_size":            true,
	"retain_structured_chunk_size": true,
	"retain_strategies":            true,
	"recall_budget_min":            true,
	"recall_budget_max":            true,
}

var renamedKeys = map[string]string{"knowledge_page_default_trigger": "page_default_trigger"}

const mcpServerInstructionsMaxChars = 4000

var (
	recallBudgetFunctions  = []string{"fixed", "adaptive"}
	observationScopesModes = []string{"combined", "per_tag", "all_combinations", "shared"}
	mediaTypes             = []string{"document", "image", "audio", "video", "text"}
	strategyTagsMatch      = []string{"all", "exact"}
)
