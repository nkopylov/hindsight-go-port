package tracing

import (
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// exceptionType is the full name of the Python exception err stands for: module and class, the class alone for a
// builtin or a class no module is known of.
func exceptionType(err error) string {
	class := pyerrors.Class(err)
	module := exceptionModules[class]
	var se *llm.StatusError
	if errors.As(err, &se) && se.Class == class && se.SDK == "anthropic" {
		module = "anthropic"
	}
	if module == "" {
		return class
	}
	return module + "." + class
}

var exceptionModules = map[string]string{
	"APIConnectionError": "openai", "APITimeoutError": "openai", "AuthenticationError": "openai", "BadRequestError": "openai",
	"ConflictError": "openai", "InternalServerError": "openai", "NotFoundError": "openai", "PermissionDeniedError": "openai",
	"RateLimitError": "openai", "UnprocessableEntityError": "openai", "APIStatusError": "openai",

	"ClientConnectorError": "aiohttp.client_exceptions", "ClientOSError": "aiohttp.client_exceptions",
	"ClientPayloadError": "aiohttp.client_exceptions", "ConnectionTimeoutError": "aiohttp.client_exceptions",
	"ServerDisconnectedError": "aiohttp.client_exceptions", "SocketTimeoutError": "aiohttp.client_exceptions",
	"UpstreamHTTPError": "hindsight_api.engine.aiohttp_session",

	"ClientError": "google.genai.errors", "RefreshError": "google.auth.exceptions", "TransportError": "google.auth.exceptions",
	"JSONDecodeError": "json.decoder", "ValidationError": "pydantic_core._pydantic_core", "BadZipFile": "zipfile",

	"OutputTooLongError":           "hindsight_api.engine.llm_interface",
	"ProviderAuthError":            "hindsight_api.engine.llm_interface",
	"ProviderContentPolicyError":   "hindsight_api.engine.llm_interface",
	"ProviderRateLimitResetError":  "hindsight_api.engine.llm_interface",
	"ProviderUnavailableError":     "hindsight_api.engine.llm_interface",
	"ProviderResponseError":        "hindsight_api.engine.providers.openai_compatible_llm",
	"LLMNotAvailableError":         "hindsight_api.engine.providers.none_llm",
	"EmbeddingsUnavailableError":   "hindsight_api.engine.retain.embedding_utils",
	"RerankTimeoutError":           "hindsight_api.engine.cross_encoder",
	"ReflectLLMCallLimitError":     "hindsight_api.engine.reflect.agent",
	"ReflectNoAnswerError":         "hindsight_api.engine.reflect.agent",
	"ReflectToolCallError":         "hindsight_api.engine.reflect.agent",
	"ReflectToolExecutionError":    "hindsight_api.engine.reflect.agent",
	"DeltaOperationsInvalidError":  "hindsight_api.engine.reflect.delta_ops",
	"_IncompleteAnswerError":       "hindsight_api.engine.consolidation.consolidator",
	"MentalModelRefreshError":      "hindsight_api.engine.memory_engine",
	"InvalidRetainRequestError":    "hindsight_api.engine.memory_engine",
	"VisionNotSupportedError":      "hindsight_api.engine.memory_engine",
	"BankDeletedError":             "hindsight_api.engine.bank_life",
	"ConcurrentAppendConflict":     "hindsight_api.engine.retain.types",
	"AppendWouldTruncateDocument":  "hindsight_api.engine.retain.orchestrator",
	"MemoryDefenseAllBlockedError": "hindsight_api.engine.retain.orchestrator",
	"ChunkIdOwnedByAnotherBank":    "hindsight_api.engine.db.ops",
}
