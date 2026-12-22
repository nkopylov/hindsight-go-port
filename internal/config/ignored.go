package config

import (
	"path"
	"reflect"
	"slices"
	"strings"
)

// ignored are the original's settings that do nothing here, as patterns behind HINDSIGHT_API_.
var ignored = []struct {
	why   string
	names []string
}{
	{"there is no failover or routing between models, only the main model is called",
		[]string{"LLM_[0-9]*", "*_LLM_[0-9]*", "LLM_STRATEGY", "*_LLM_STRATEGY", "LLM_LITELLMROUTER_CONFIG", "*_LLM_LITELLMROUTER_CONFIG"}},
	{"decision models are not available",
		[]string{"DECISION_MODEL_*", "*_DECISION_MODEL_*", "*_USE_DECISION_MODEL", "MENTAL_MODEL_DELTA_GATE_MAX_MEMORIES"}},
	{"there is no read replica, recall reads from the main database", []string{"READ_DATABASE_URL", "READ_DB_POOL_*"}},
	{"there is no hook for new connections, the password in the database URL is used", []string{"DATABASE_CONNECT_HOOK"}},
	{"there is no tracing", []string{"OTEL_*"}},
	{"these metrics are not available", []string{"METRICS_*", "RECALL_DIAGNOSTIC_PHASES", "RECALL_PHASE_SAMPLE_EVERY"}},
	{"these diagnostics are not available", []string{"PROFILE", "LOOP_LAG_*", "LOOP_WATCHDOG_*", "LLM_HTTP_LOG_LEVEL", "LLM_DEBUG_DUMP_4XX",
		"DB_ACQUIRE_WARN_THRESHOLD_MS"}},
	{"the log is always text", []string{"LOG_FORMAT", "LOG_JSON_FIELDS"}},
	{"knowledge banks are not available", []string{"ENABLE_KB", "KB_*", "REFLECT_KB_*"}},
	{"file upload and document export and import are not available", []string{"ENABLE_FILE_UPLOAD_API", "ENABLE_DOCUMENT_EXPORT_API",
		"ENABLE_DOCUMENT_IMPORT_API", "FILE_PARSER*", "FILE_CONVERSION_*", "FILE_DELETE_AFTER_RETAIN", "FILE_STORAGE_[^T]*"}},
	{"attachments and images are not available", []string{"RETAIN_ATTACHMENT_*", "VLM_*", "LLM_VISION", "REFLECT_LLM_VISION"}},
	{"there is no Batch API client", []string{"RETAIN_BATCH_POLL_INTERVAL_SECONDS", "FIREWORKS_*"}},
	{"prompt caching is not available for Gemini", []string{"LLM_PROMPT_CACHE_ENABLED"}},
	{"this LLM provider is not available", []string{"LLM_BEDROCK_SERVICE_TIER", "LLM_CHATGPT_HOME", "LLM_CLAUDE_CODE_SETTINGS", "LLM_CODEX_HOME",
		"LLM_LITELLM_PROMPT_CACHE", "LLM_STRUCTURED_OUTPUT_IN_PROMPT", "LLM_TEMPERATURE_VERIFICATION", "LLM_VERTEXAI_*", "LITELLM_API_*",
		"LLAMACPP_CHAT_FORMAT", "LLAMACPP_CONTEXT_SIZE", "LLAMACPP_EXTRA_ARGS", "LLAMACPP_GPU_LAYERS", "LLAMACPP_MODEL_PATH", "XAI_OAUTH_*"}},
	{"this embeddings provider is not available", []string{"EMBEDDINGS_ONNX_*", "EMBEDDINGS_COHERE_*", "EMBEDDINGS_GEMINI_*",
		"EMBEDDINGS_HINDSIGHT_*", "EMBEDDINGS_LITELLM_API_*", "EMBEDDINGS_LITELLM_DIMENSIONS", "EMBEDDINGS_LITELLM_MODEL", "EMBEDDINGS_LITELLM_SDK_[^M]*",
		"EMBEDDINGS_LITELLM_SDK_MODEL*", "EMBEDDINGS_NVIDIA_*", "EMBEDDINGS_REQUESTY_*", "EMBEDDINGS_VERTEXAI_*", "EMBEDDINGS_ZEROENTROPY_*",
		"REQUESTY_API_KEY"}},
	{"this reranker is not available", []string{"RERANKER_FLASHRANK_*", "RERANKER_ALIBABA_*", "RERANKER_GOOGLE_*", "RERANKER_HINDSIGHT_*",
		"RERANKER_LITELLM_API_*", "RERANKER_LITELLM_MODEL", "RERANKER_LITELLM_TIMEOUT", "RERANKER_LITELLM_SDK_*", "RERANKER_NVIDIA_*", "RERANKER_TYPESAFE_*"}},
	{"local models always run on the CPU with the server's own code, without batches", []string{"*_LOCAL_FORCE_CPU", "*_LOCAL_TRUST_REMOTE_CODE",
		"RERANKER_LOCAL_FP16", "RERANKER_LOCAL_BUCKET_BATCHING", "RERANKER_LOCAL_BATCH_SIZE", "LOCAL_MODELS_SHARED"}},
	{"this Postgres extension is not supported", []string{"TEXT_SEARCH_EXTENSION_PGROONGA_*", "TEXT_SEARCH_EXTENSION_PG_SEARCH_*"}},
	{"there is only the link_expansion retriever", []string{"GRAPH_RETRIEVER"}},
	{"nothing here corresponds to it", []string{"EXTENSION_PASSTHROUGH_HEADERS", "MIGRATION_ISOLATION", "MIGRATION_CONCURRENCY", "BANK_STATS_CACHE_MAX_ENTRIES",
		"RETAIN_BATCH_DOCUMENT_WRITES", "RETAIN_STORE_MAX_CONCURRENT"}},
}

// ignoredReason is why the setting does nothing here; "" when it is used, refused at startup or not a setting.
func ignoredReason(env string) string {
	name, ok := strings.CutPrefix(env, "HINDSIGHT_API_")
	if !ok {
		return ""
	}
	for _, g := range ignored {
		if slices.ContainsFunc(g.names, func(p string) bool { m, _ := path.Match(p, name); return m }) {
			return g.why
		}
	}
	return ""
}

// Ignored are the warnings about the settings in environ that have no effect here, one per missing feature, without
// their values: those can be secrets. A setting with its default value or one that switches a feature off is left out.
func Ignored(environ []string) []string {
	defaults, _ := Parse(nil)
	byReason := map[string][]string{}
	for k, v := range newParser(environ).vars {
		why := ignoredReason(k)
		if why == "" || switchedOff(v) {
			continue
		}
		p := newParser([]string{k + "=" + v})
		c := &Config{}
		p.readPrelude()
		p.readFields(c)
		if p.read[k] && !p.failed() && reflect.DeepEqual(c, defaults) {
			continue
		}
		byReason[why] = append(byReason[why], k)
	}
	var out []string
	for _, g := range ignored {
		if names := byReason[g.why]; len(names) > 0 {
			slices.Sort(names)
			out = append(out, strings.Join(names, ", ")+" set without effect: "+g.why)
		}
	}
	return out
}

func switchedOff(v string) bool {
	return slices.Contains([]string{"", "0", "false", "no", "none", "off", "null", "[]", "{}"}, strings.ToLower(strings.TrimSpace(v)))
}

// IgnoredBankSetting is why the setting name of a bank's own configuration does nothing here with value; "" when it is
// used, switched off or not a setting.
func IgnoredBankSetting(name, value string) string {
	if switchedOff(value) {
		return ""
	}
	if name == "knowledge_banks" {
		return "knowledge banks are not available"
	}
	return ignoredReason("HINDSIGHT_API_" + strings.ToUpper(name))
}
