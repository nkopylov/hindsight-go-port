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
	{"decision models are not available",
		[]string{"DECISION_MODEL_*", "*_DECISION_MODEL_*", "*_USE_DECISION_MODEL", "MENTAL_MODEL_DELTA_GATE_MAX_MEMORIES"}},
	{"there is no read replica, recall reads from the main database", []string{"READ_DATABASE_URL", "READ_DB_POOL_*"}},
	{"there is no hook for new connections, the password in the database URL is used", []string{"DATABASE_CONNECT_HOOK"}},
	{"there is no tracing", []string{"OTEL_*"}},
	{"these diagnostics are not available", []string{"PROFILE", "LOOP_LAG_*", "LOOP_WATCHDOG_*", "LLM_HTTP_LOG_LEVEL", "LLM_DEBUG_DUMP_4XX",
		"DB_ACQUIRE_WARN_THRESHOLD_MS"}},
	{"knowledge banks are not available", []string{"KB_EMBEDDINGS_API_KEY", "KB_EMBEDDINGS_BASE_URL", "KB_EMBEDDINGS_BATCH_SIZE", "KB_EMBEDDINGS_DEVICE",
		"KB_EMBEDDINGS_DIMENSIONS", "KB_EMBEDDINGS_MAX_IN_FLIGHT", "KB_EMBEDDINGS_MODALITIES", "KB_EMBEDDINGS_MODEL",
		"KB_EMBEDDINGS_PROVIDER", "KB_MAX_IMAGE_MEGAPIXELS", "KB_MAX_VIDEO_WORK_SECONDS", "KB_RERANKER_API_KEY",
		"KB_RERANKER_MODEL", "KB_RERANKER_URL", "KB_WORKER_MEMORY_MB", "REFLECT_KB_SEARCH_APPLY_TAGS", "REFLECT_KB_SEARCH_IMAGES",
		"REFLECT_KB_SEARCH_MAX_IMAGES", "REFLECT_KB_SEARCH_MEDIA_TYPES", "REFLECT_LLM_VISION"}},
	{"only Postgres can store files here, so uploads, attachments and exports fail with another storage", []string{"FILE_STORAGE_[^T]*"}},
	{"there is no Batch API client", []string{"RETAIN_BATCH_POLL_INTERVAL_SECONDS", "FIREWORKS_*"}},
	{"prompt caching is not available for Gemini", []string{"LLM_PROMPT_CACHE_ENABLED"}},
	{"this LLM provider is not available", []string{"LLM_LITELLMROUTER_CONFIG", "*_LLM_LITELLMROUTER_CONFIG", "LLM_[0-9]*_LITELLMROUTER_CONFIG",
		"LLM_[0-9]*_CODEX_HOME", "*_LLM_[0-9]*_CODEX_HOME", "LLM_CHATGPT_HOME", "LLM_CLAUDE_CODE_SETTINGS", "LLM_CODEX_HOME",
		"LLAMACPP_CHAT_FORMAT", "LLAMACPP_CONTEXT_SIZE", "LLAMACPP_EXTRA_ARGS", "LLAMACPP_GPU_LAYERS", "LLAMACPP_MODEL_PATH", "XAI_OAUTH_*"}},
	{"this embeddings provider is not available", []string{"EMBEDDINGS_ONNX_*", "EMBEDDINGS_LITELLM_SDK_[^M]*", "EMBEDDINGS_LITELLM_SDK_MODEL*"}},
	{"this reranker is not available", []string{"RERANKER_FLASHRANK_*", "RERANKER_LITELLM_SDK_*", "RERANKER_TYPESAFE_*"}},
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
