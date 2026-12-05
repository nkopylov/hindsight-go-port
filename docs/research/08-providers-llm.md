# 08 — LLM / embedding providers, wrapper, mock, config

Reference: `reference/hindsight-api-slim/hindsight_api/` (Hindsight 1.3.0). All paths below are relative to that
directory. Line numbers are from the checked-in reference tree. Items not traced to code are marked **(unverified)**.

Production target (from the brief): OpenRouter, LLM `openai/gpt-6-luna`, embeddings `openai/text-embedding-3-small`
(1536 dims), reranking off, `ENABLE_TEXT_SEARCH=false`. Kept providers: OpenAI-compatible family (OpenRouter,
OpenAI, Groq, Ollama), Anthropic, Gemini, mock.

---

## 1. Layering

```
callers (retain / reflect / consolidation / mental-model refresh)
   │  ConfiguredLLMProvider (llm_wrapper.py:2074-2180)  — binds trace ctx + per-bank gemini safety
   ▼
MultiLLMProvider (multi_llm.py, optional chain; dropped for port)
   ▼
LLMProvider (llm_wrapper.py, ~L1080+)  — semaphores, retry defaults, sanitize, tools_via_schema loop
   ▼
LLMInterface impl (engine/providers/*.py)  — wire format, provider-level retry loop, JSON parse/validate
   ▼
SDK (openai 2.24.0 / anthropic 0.99.0 / google-genai 2.18.1, from uv.lock)  — HTTP, headers
```

Embeddings: `engine/embeddings.py` (`Embeddings` base, `OpenAIEmbeddings`, factory) called only through
`engine/retain/embedding_utils.py::generate_embeddings_batch` (truncate → `trace_model_call` → length/dim/NaN checks).

---

## 2. LLMProvider wrapper (`engine/llm_wrapper.py`, 2196 lines)

### 2.1 Factory and provider list
* `create_llm_provider` L548-938. OpenAI-compatible set at L906-921: `openai, groq, ollama, ollama-cloud, lmstudio,
  minimax, deepseek, volcano, openrouter, requesty, zai, opencode-go, atlas, meta`. `mock` → `MockLLM` (L705).
  `none` → `NoneLLM` (raises `LLMNotAvailableError` on every call, `verify_connection` no-op).
* `LLMProvider.__init__`: valid providers L1089-1123; default base URLs L1130-1157
  (`openrouter = "https://openrouter.ai/api/v1"`; Groq, Ollama `http://localhost:11434/v1`, etc.).
* Default model per provider: `config.py` L1336-1371 (`PROVIDER_DEFAULT_MODELS`; openrouter → `qwen/qwen3.5-9b`,
  production overrides with `LLM_MODEL`).

### 2.2 Concurrency (llm_wrapper.py L63-195, `_cross_loop.py` 265 lines)
* Global `CrossLoopSemaphore(llm_max_concurrent=32)` + optional per-op semaphores
  (`RETAIN/REFLECT/CONSOLIDATION/MENTAL_MODEL_REFRESH_LLM_MAX_CONCURRENT`).
* Attempt-scoped: providers with `supports_attempt_scoped_concurrency = True` (OpenAI-compatible, Gemini) take the
  permit per attempt, not per logical call, so backoff sleeps don't hold a permit.
* Fairness (`_cross_loop.py::_FairQueue` L71-147): waiters grouped tenant → bank → document. Tenants and banks
  round-robin (served one moved to back). Inside a bank: document with the fewest waiting calls; every 4th turn
  (`_OLDEST_EVERY = 4`) the longest-waiting document; ties by arrival seq. Background waiters only get a permit when
  no foreground waiter is queued. `release()` hands the permit directly to the next ticket (no counter refill) —
  prevents self-reacquire starvation. Waiter polls with backoff 1 ms → 20 ms.
* Go: a channel semaphore is NOT equivalent (FIFO, no handoff fairness). Port `_FairQueue` literally under a
  `sync.Mutex`, waiters block on a per-ticket `chan struct{}` (no polling needed in Go). Order of permit grants is
  observable only via timing; do not gate replay on it.

### 2.3 Sanitization and JSON parsing
* `sanitize_text`/`sanitize_value` L245-345: regex `[\x00-\x08\x0b\x0c\x0e-\x1f\x7f\ud800-\udfff]` removed from
  every string in the result (recursive over dict/list/pydantic). Go: strings are UTF-8, lone surrogates can't exist
  after `encoding/json` decode (they become U+FFFD) — **behavioural difference**: Python keeps nothing, Go would keep
  U+FFFD. Mitigation: strip U+FFFD produced from `\udXXX` escapes by pre-scanning the raw JSON for `\ud[89a-f]..`
  escapes not forming a pair, or decode with a custom decoder.
* `_escape_control_chars_in_json` L358; `parse_llm_json` L400-474: (1) strip code fences, (2) `json.loads`,
  (3) escape raw control chars inside strings and retry, (4) `json_repair.loads`. Go: needs a json_repair port
  (or vendor `github.com/kaptinlin/jsonrepair` **(unverified equivalence)**); only reached on the last attempt.
* `reask_messages` L477-497: appends `{"role":"assistant","content":<raw reply>}` then
  `{"role":"user","content":<correction>}`.

### 2.4 `_call` L1409-1597
Defaults: `max_retries` = per-call → `self.max_retries` (from op config) → 10; `initial_backoff` 1.0;
`max_backoff` 60.0; `strict_schema` = per-call → `get_config().llm_strict_schema` (False). Records errors on the span
recorder, returns `LLMCallResult(content=sanitize_value(...), usage=TokenUsage)`.

Per-op strict flags (config.py L380-393, L5182-5187): `llm_strict_schema_retain/reflect/consolidation` resolve per-op
env → global env → False and are passed explicitly by callers (fact_extraction.py:2271, consolidator.py:368,
reflect/agent.py:413). `llm_strict_schema_reflect_tool_turns` defaults **True** (reads `LLM_STRICT_SCHEMA_REFLECT`,
default "true"), used by reflect/agent.py:936,1431. Net effect with default env: retain/consolidation/reflect-final use
the soft path; reflect tool turns use strict `json_schema`.

### 2.5 `call_with_tools` L1599-1742 (tools via schema — no native tool calls on the wire)
1. Mock → `MockLLM.call_with_tools` directly.
2. `shared_shape = caches_marked_prefix()` (Anthropic only: keeps cache_control markers).
3. `schema = tools_via_schema.response_schema(tools, tool_choice)`; `request = turn_request(...)`;
   `messages = as_text_messages(messages, tools)` (+ `with_cached_turn_request` when shared_shape).
4. Ladder: up to 2 corrections × 2 attempts each. `OutputTooLongError` → resample once. `JSONDecodeError` → return
   content as text with no tool calls. `reply_violation(reply)` non-None (or forced-name mismatch) → append
   `reask_messages(reply, f"That reply does not fit the required format: {violation}. " + request)`.
5. Calls go through `_call(..., response_format=SchemaFormat(schema), strict_schema=strict_schema default True)`.
6. `_call_with_tools` (mock-only path) defaults: 5 retries, max_backoff 30.

### 2.6 `tools_via_schema.py` (418 lines) — must be byte-exact
* `_closed(schema)`: every property required; optional ones become `{"anyOf":[prop,{"type":"null"}]}`;
  `additionalProperties:false`. `_arguments_schema` moves `reason` property last.
* `response_schema`: NAMED choice → `{name: <fn>, schema: args}`; otherwise
  `name="next_call"`, `{"type":"object","properties":{"call":{"anyOf":[{"type":"object","properties":{"name":{"enum":[n]},
  "arguments":args_n},...}]}}...}`.
* `turn_request`: NAMED → ``"Call `X` now (purpose). Reply with only its arguments, as one JSON object."``;
  otherwise `"Decide your next step: call exactly ONE of the declared functions. Reply with one JSON object, {\"call\":
  {\"name\": <function name>, \"arguments\": {...}}}."`.
* `as_text_messages`: assistant tool_calls → text `{"call": ...}`; tool result → user text ``"Result of `name`:\n..."``;
  consecutive user turns merged with `"\n\n"`; system prompt gains
  `"## Functions\n\nYou act by calling these functions:\n\n" + json.dumps(functions, ensure_ascii=False, indent=1)`.
* `calls_from_reply`: id `call_{name}_{uuid4().hex[:12]}` (nondeterministic, never re-sent verbatim because
  `as_text_messages` renders calls without ids — **verify in Go by replay**); null args dropped; unparsable → `_raw`.
* `SchemaFormat` = class created via `type(name, ...)` whose `model_json_schema()` returns the dict and whose
  `model_validate` is identity.
* Go requires a JSON encoder that matches Python `json.dumps(indent=1|2, ensure_ascii=False)` exactly:
  separators `", "`/`": "` with indent → `","` line endings and `": "`; non-ASCII literal; `/` not escaped; `<>&` not
  escaped (Go escapes them by default — use `SetEscapeHTML(false)`); key order = insertion order (needs ordered maps,
  not `map[string]any`); floats formatted like Python `repr` (e.g. `1.0`, `1e-05`).

### 2.7 ConfiguredLLMProvider / from_env
`from_env` L2022-2071; `ConfiguredLLMProvider` L2074-2180 sets `LLMTraceContext` (trace_id uuid4) and Gemini safety
contextvar per call. Op LLMs built in `memory_engine.py` L860-1029 (`_LLMCallDefaults`: timeout, max_retries,
initial_backoff, max_backoff resolved per-op → global).

---

## 3. OpenAI-compatible provider (`engine/providers/openai_compatible_llm.py`, 2186 lines)

### 3.1 Client (L928-1126)
* SDK `AsyncOpenAI(api_key, base_url, max_retries=0, timeout=build_sdk_timeout(llm_timeout) [connect=min(10,total)],
  default_headers, default_query)`. Query params on `base_url` are split into `default_query`.
* Headers: `User-Agent: hindsight/openai-compatible/{version}`; OpenRouter attribution
  (`openai_compatible_headers.py`): `HTTP-Referer: https://github.com/vectorize-io/hindsight`,
  `X-OpenRouter-Title: Hindsight`; plus `LLM_DEFAULT_HEADERS`. SDK adds `X-Stainless-*`, `x-stainless-retry-count`.
* Model predicates: `_supports_reasoning_model` (name contains `gpt-5`, `gpt-6`, `o1`, `o3`; DeepSeek only v4-pro /
  reasoner / r1 / thinking) → **`openai/gpt-6-luna` is a reasoning model**. `_rejects_reasoning_effort`: gpt-4o,
  gpt-4.1, gpt-4-, gpt-3.5. `_get_max_reasoning_tokens` L1200: gpt-4.1/gpt-4- → 32000, gpt-4o → 16384.
  `_max_tokens_param_name` L1212: `max_completion_tokens` for reasoning models, groq, llamacpp, openai without
  base_url, Azure; else `max_tokens`.

### 3.2 Request body build (`call`, L1311-1423) — exact order
```
body = {"model": model, "messages": [copy(m) for m in messages]}
if max_completion_tokens: cap by _get_max_reasoning_tokens; reasoning → max(·,16000); body[param_name] = n
if temperature is not None and not reasoning: (minimax clamp 0.01..1.0) body.temperature = t
if reasoning_effort set and not rejected: body.reasoning_effort
extra = {**config extra_body}; minimax: setdefault thinking {"type": "adaptive"|"disabled"}
openai + service_tier: body.service_tier ; groq: body.seed = 4242, extra.service_tier?, reasoning → extra.include_reasoning=false
if extra: body.extra_body = extra   (SDK merges extra_body keys into the top-level JSON)
if response_format:
  strict = strict_schema and provider != deepseek
  schema = strict_json_schema(rf) if strict else provider_json_schema(rf)
  strict → response_format = {"type":"json_schema","json_schema":{"name":"response","strict":true,"schema":schema}}
  soft   → schema_msg = "\n\n" + _SCHEMA_INSTRUCTION + "\n" + json.dumps(schema, indent=2, ensure_ascii=False)
           first msg system & str → content += schema_msg ; else first msg content = schema_msg + "\n\n" + content
           enforce (LLM_OPENAI_COMPATIBLE_ENFORCE_SCHEMA and json mode) → json_schema strict:false
           elif json mode (off for lmstudio/ollama/volcano/zai unless overridden; retain override) →
                _ensure_json_word_in_user_message (no user message mentions "json": PREPENDS "Return valid json only.\n\n"
                to the last user message's text (first text part of a multimodal turn); no user message at all:
                appends a new user message with the hint; checked on the wire, P0.19a / 18 §C7) ;
                response_format = {"type":"json_object"}
openrouter and response_format → extra_body.provider = {"require_parameters": true, **operator provider}
apply_bank_attribution (user=bank_id only if LLM_SEND_BANK_AS_USER, default false)
apply_cache_affinity (auto → none for openrouter/custom hosts; openai.com → prompt_cache_key=sha256(trace_id)[:32])
apply_opencode_session (opencode only)
```
`_SCHEMA_INSTRUCTION` (L86-89): `"Respond with one JSON object holding your answer, shaped as this JSON Schema
describes. The schema is a description, not the answer: never repeat it."`

**Production wire shape (retain, default env)**: `{"model":"openai/gpt-6-luna","messages":[system+schema_msg, user
(json hint prepended if needed)], "max_completion_tokens": >=16000 (if caller passes a limit), "response_format":
{"type":"json_object"}, "provider":{"require_parameters":true}}` — no temperature (reasoning model), no seed.
Reflect tool turns: strict `json_schema` named `response`.

### 3.3 Retry loop (L1427-1747)
* `max_retries+1` attempts, each `asyncio.wait_for(timeout=self.timeout)`.
* Success path: stash usage → `_content_or_error` (L464-523: finish_reason `length` → `OutputTooLongError`;
  `error` → retryable `ProviderResponseError`; `content_filter` → `ProviderContentPolicyError`; empty content →
  retryable) → `_strip_reasoning_tags` (think/thinking/thought/reasoning/|startthink|) → `_strip_code_fences` →
  `json.loads` (raw fallback when no response_format).
* JSON parse error: retry with `min(ib*2^a, mb)` sleep; on last attempt `parse_llm_json` repair only when finish_reason
  ∈ {stop, tool_calls, function_call, end_turn}.
* `model_validate` errors: **not retried** (raise).
* Connection/timeout: exponential, no jitter. `APIStatusError`: 401/403 fail fast (`ProviderAuthError`);
  429 with reset beyond max_backoff → `ProviderRateLimitResetError(retry_at)` (L696-910 parse headers/body);
  Groq `tool_use_failed` recovery; else `jittered_backoff` = `min(ib*2^a, mb) * uniform(0.8,1.2)` (remote_retry.py).
* `visible_token_usage` L537-591: input incl. cached; output excludes reasoning tokens; thoughts separately.
* Ollama native `/api/chat` path L1749-2044 (`stream:false, think:false, options.num_batch=512, format=schema`) when
  provider=ollama and native mode; Batch API L2090-2165 (openai/groq only — drop).
* Streaming: never used for chat (no `stream=True` in `call`).

---

## 4. Anthropic (`engine/providers/anthropic_llm.py`, read to L620)
* System messages joined `"\n\n"` → system blocks with `cache_control: {"type":"ephemeral"}`; schema in a separate block.
* Soft: `"You must respond with valid JSON matching this schema:\n" + json.dumps(schema, indent=2)`.
  Strict: `output_config={"format":{"type":"json_schema","schema":_for_native_output(strict)}}` — drops `maxItems`,
  `minLength`, `maxLength`, `minItems` ∉ {0,1}. A 400 rejecting `output_config` flips a permanent soft fallback.
* `max_tokens` default 64000; temperature never sent; timeout 300 s; SDK max_retries 0; own retry for JSON errors,
  5xx/429/connection; refusal → `ProviderContentPolicyError`. `caches_marked_prefix() = True`.

## 5. Gemini (`engine/providers/gemini_llm.py`, partial)
* google-genai SDK; system_instruction joined; assistant → role `model`; `response_mime_type=application/json`,
  `response_schema` = model class (or dict for tagged unions), `SchemaFormat` → `response_json_schema`;
  `temperature`, `max_output_tokens`; safety settings from contextvar/instance (bank-configurable).
* Invalid JSON → retry with schema in prompt; 400 fail fast; 429/5xx jittered; timeouts `_TIMEOUT_RETRIES=2`;
  default timeout 90. Prompt cache via CachedContent (`gemini_cache.py`).
* SDK converts pydantic → Gemini schema itself; byte-equal wire body is **not achievable without reimplementing the
  SDK's schema transform (unverified details)**. Replay for Gemini should key on the logical request, not raw bytes.

## 6. Dropped providers (list only)
`claude_code_llm, codex_llm (openai-codex), chatgpt, cursor, antigravity, copilot, litellm_llm, litellm_router_llm,
bedrock, vertexai, fireworks (batch), llamacpp (in-process server), xai-oauth, nous, minimax/deepseek/volcano/zai/
requesty/opencode-go/atlas/meta` (the last group share the OpenAI-compatible class — they cost nothing to keep as
base-URL aliases, but drop their special cases unless tested), `llm_debug.py` (4xx dumper), `multi_llm.py`
(failover/round-robin/metadata chains, 377 lines), `none_llm.py` (keep — trivial, 1 file).

---

## 7. MockLLM (`engine/providers/mock_llm.py`, 508 lines) — port exactly

State: `calls: list`, `_mock_response`, `_mock_exception`, `response_callback`. `supports_vision() = True`.

`call(messages, response_format, scope, temperature, ...)`:
1. Append `{provider, model, messages, response_format: <name or None>, scope, temperature}` to call log; record span
   (input 10 / output 5 tokens, output "mock response").
2. If `_mock_exception` set → raise it (**never cleared after raising**, despite the docstring).
3. Response precedence:
   1. `response_callback(messages, scope)` result;
   2. `_mock_response`;
   3. `scope == "retain_extract_facts"` and `skip_validation` → `_build_mock_facts(messages)`;
   4. `scope == "consolidation"` with response_format → `_build_mock_consolidation(messages, response_format)`;
   5. `scope == "consolidation_dedup"` → `response_format(action="keep", reason="mock")`;
   6. `scope == "memory_think"` → `"Based on the available information, the answer is related to the context provided."`;
   7. any other response_format → `response_format()` (defaults), on failure `{"mock": True}`;
   8. else `"mock response"`.
4. Returns `LLMCallResult(content, usage=TokenUsage(input=10, output=5, total=15))`.

`_build_mock_facts`: first user message text (list content: text parts joined); sentences =
`re.split(r"(?<=\.)\s+|\n+", text)`, keep `s.strip()` with `len > 10`; fallback `[text[:200] or "mock fact"]`; first 10.
Entities per sentence: `re.findall(r"\b[A-Z][a-z]+\b")`, dedup preserving order, max 5, as `{"text": w}`. Fact =
`{"what": s, "when":"N/A","where":"N/A","who":"N/A","why":"N/A","fact_kind":"conversation","fact_type":"world",
"entities":[...]}`; returns `{"facts":[...]}`. Go: `regexp` has no lookbehind — implement the split by scanning
(split at whitespace runs preceded by `.`, and at `\n+`). `\b`/`[A-Z]` are ASCII in both (Python `re` str patterns
are Unicode-aware for `\b` and `\s`! — `\b` boundary with non-ASCII letters differs: "Élan" → Python `\b` sees É as a
word char so `[A-Z]` cannot match at "lan"; Go RE2 `\b` is ASCII-only and would match "Elan"-like fragments. Port
with a Unicode-aware boundary check). `\s` in Python includes Unicode spaces (U+00A0, U+2028…); Go `\s` is ASCII.

`_build_mock_consolidation`: `re.findall(r"^\[(F\d+)\]\s*(.+?)(?:\n|$)", text, re.MULTILINE)` over the user text →
`{"fact_id": id, "kind":"lasting", "adds":"yes", "new":[t.strip()]}`; `response_format.model_validate({"facts": entries})`.

`call_with_tools`: callback → `_mock_response` (`LLMToolCallResult` as-is, or list of dicts → calls with ids
`mock_{i}`) → `_compliant_tool_call`: NAMED choice in {search_mental_models, search_observations, recall} → id
`mock_forced`, args `{"reason":"mock","query": <last user message str content>[:200] or "mock query"}`; elif tool
`done` offered → id `mock_done`, `{"answer":"mock response"}`; else content `"mock response"`. Zero token counts are set
to 10/5. `clear_mock_calls()` resets calls, response, exception, callback.

---

## 8. Structured-output schema generation (`engine/structured_output.py`) — highest-risk item

`strict_json_schema(model)` / `provider_json_schema(model)` take Pydantic 2.12.5 `model_json_schema()` with custom
generators: `UnionSafeSchemaGenerator` (oneOf → anyOf, discriminator tags made required),
`OpenAIStrictSchemaGenerator` (all properties required, `additionalProperties:false`, drop `default: None`),
`_strip_ref_siblings`, `_strip_numeric_bounds` (minimum/maximum/exclusive*/multipleOf). Pydantic's
`GenerateJsonSchema.sort()` (pydantic 2.12.5 json_schema.py:583-610) sorts keys recursively **except** under
`properties` and `default`, and emits `$defs` + `$ref`, `title` per field (title-cased name), `description`, enum
handling for `Literal`, `anyOf` for Optional. Dynamic models via `create_model` are built at runtime
(fact_extraction.py:1533,1590,1675,1690,1744,1753; entity_labels.py:179,258; reflect/agent.py:353).

Because the soft path pastes `json.dumps(schema, indent=2)` into the system prompt, **every schema byte is part of the
prompt** and therefore of the replay key. Go plan: do not reimplement Pydantic. Generate golden schemas from Python
for every response model × variant (strict/soft, per bank-config variant: entity labels, optional dimensions,
ISO timestamps) into `testdata/schemas/*.json`, and either (a) embed them and select at runtime, or (b) hand-write Go
schema builders verified against goldens. Dynamic variants (entity label sets come from bank config) force (b) for
those models.

---

## 9. Embeddings (`engine/embeddings.py`, provider side)

* `_encode_batched`: chunks of `batch_size` (OpenAI default 100, `EMBEDDINGS_OPENAI_BATCH_SIZE`), up to
  `embeddings_max_concurrent_requests` (8) in flight, results reassembled in input order.
* `OpenAIEmbeddings`: request `{"model", "input": [texts], ["dimensions"], [**extra_body]}` → `apply_bank_attribution`;
  SDK `max_retries = embeddings_max_retries` (4), timeout 60. **SDK adds `"encoding_format":"base64"` when not given and
  decodes float32 via `array.array("f")`** (openai 2.24.0 `resources/embeddings.py` L108, L124). Response sorted by
  `index`. `insufficient_quota` → `ProviderRateLimitResetError`. Dimension from `MODEL_DIMENSIONS`
  (`text-embedding-3-small` → 1536) or a probe call. Tokenizer cl100k_base for known OpenAI models;
  `TOKENIZER_ENCODING` default `o200k_base` (config.py:1907) elsewhere.
* Factory branches: openai, openrouter (base `https://openrouter.ai/api/v1`, `EMBEDDINGS_OPENROUTER_MODEL`), requesty,
  hindsight, tei, local, onnx, zeroentropy, nvidia, cohere, litellm, litellm-sdk, google. Keep openai + openrouter.
* `generate_embeddings_batch` (retain/embedding_utils.py:127-187): truncate to `embeddings_max_input_tokens`
  (default 8192, config.py:1898) with the backend tokenizer; `trace_model_call(scope="embedding_document|query")`;
  on transient error mark backend down (`_down_backends` weakset) → `ensure_embeddings_reachable` probes with `["ping"]`
  before a retain spends LLM tokens; enforce `len(out)==len(texts)`, dimension equality, finite values.
* Go: request with `encoding_format:"base64"` explicitly and decode little-endian float32 → float64 exactly as Python
  (float32 → Python float is exact widening). Sending `encoding_format:"float"` instead would change OpenRouter's JSON
  float rounding path — keep base64 for bit-equality with recorded fixtures.

---

## 10. LLM trace (`engine/llm_trace.py`, 1049 lines)

* `LLMTraceContext`: `trace_id = uuid4`, `operation_span_id = uuid4` per `with_config`; `record_llm_call` builds a row
  (`span_id` uuid4, `ended_at = now()`, `started_at = ended - duration`).
* Buffered async insert, flush every 0.5 s or 500 rows:
  `INSERT INTO llm_requests (id, bank_id, operation, scope, trace_id, span_id, parent_span_id, provider, model, status,
  started_at, ended_at, duration_ms, input_tokens, output_tokens, cached_tokens, thoughts_tokens, total_tokens, input,
  output, error, llm_info, metadata)`.
* `_safe_json(max_chars=50000)` → `{"_truncated": true, ...}` when larger.
* `attach_memory_ids`: `WITH target AS MATERIALIZED (SELECT id ... ORDER BY id FOR UPDATE) UPDATE ...`.
* `trace_model_call` used for embeddings/rerank; call kinds distinguished by scope prefix (`embedding_*`, `rerank`,
  `decision_*`). Defaults: `LLM_TRACE_ENABLED=true`, retention 1 day (config.py L2503-2508).
* Whole table is nondeterministic (ids, timestamps, durations); exclude from DB equivalence diffs except row counts by
  scope.

---

## 11. Config (`config.py`, 6756 lines)

### 11.1 Counts (verified)
| Item | Count | Evidence |
|---|---|---|
| `ENV_*` constants | **600** (599 single-line + 1 split) | `grep -c '^ENV_[A-Z0-9_]* = "HINDSIGHT_API_'` + manual multi-line check |
| unique quoted `HINDSIGHT_*` literals | 604 | incl. prefixes `HINDSIGHT_API_`, `HINDSIGHT_API_EMBEDDINGS_`, `HINDSIGHT_API_RERANKER_`, member suffix |
| dynamic families | 4 | `{prefix}LLM_{n}_*` (L3152-3207), `{OP}_DECISION_MODEL_*` (L1838), `WORKER_{OP}_RESERVED_SLOTS/_MAX_SLOTS` (L1200), `RERANKER_{n}_*` (L3346) |
| `DEFAULT_*` constants | 428 | grep |
| `HindsightConfig` fields | 615 | AST |
| `_CREDENTIAL_FIELDS` | 66 | AST |
| `_CONFIGURABLE_FIELDS` (bank/tenant overridable) | 64 | AST |

The brief's "603" does not match any count; closest are 600 constants (+3 of the dynamic families) or 604 literals.

### 11.2 Kept / dropped for this area (classification of the 599 single-line constants, script `/tmp/h8/classify.py`)
| Bucket | n | Notes |
|---|---|---|
| keep: LLM core | 42 | provider/model/key/base_url, timeouts, retries, backoff, max_concurrent, temperatures (+per-op), strict_schema (+per-op), json_mode, enforce_schema, extra_body, default_headers, reasoning_effort, cache_affinity, send_bank_as_user, service tiers (openai/groq/gemini), gemini_safety_settings, ollama_num_ctx, prompt_cache_enabled, output_language, supports_string_pattern, vision, LLM_TRACE_* (6) |
| keep: per-op LLM | 51 | RETAIN/REFLECT/CONSOLIDATION/MENTAL_MODEL_REFRESH × provider, model, key, base_url, timeout, retries, backoff, max_concurrent, extra_body, cache_affinity, reasoning_effort; CONSOLIDATION_LLM_BATCH_SIZE/PARALLELISM; RETAIN_LLM_OPENAI_COMPATIBLE_JSON_MODE |
| keep: embeddings openai/openrouter + generic | 20 | PROVIDER, OPENAI_{API_KEY,BASE_URL,MODEL,DIMENSIONS,BATCH_SIZE,EXTRA_BODY}, OPENROUTER_{API_KEY,MODEL}, OPENROUTER_API_KEY, MAX_RETRIES, INITIAL/MAX_BACKOFF, RETRY_BUDGET, MAX_CONCURRENT_REQUESTS, MAX_INPUT_TOKENS, QUERY_PREFIX, PASSAGE_PREFIX, EMBEDDINGS_KEY(?), TOKENIZER_ENCODING |
| keep: reranker generic + siliconflow | 15 | only so the system-test stub config (`RERANKER_PROVIDER=siliconflow`) still boots; production has reranking off |
| drop: LLM non-kept providers | 29 | LLAMACPP_*, XAI_OAUTH_*, FIREWORKS_*, LITELLM_*, LLM_{BEDROCK,CHATGPT,CLAUDE_CODE,CODEX,LITELLM*,VERTEXAI_*,STRUCTURED_OUTPUT_IN_PROMPT}, REQUESTY_API_KEY |
| drop: per-op LITELLMROUTER_CONFIG | 4 | |
| drop: multi-LLM strategy | 5 | `*_LLM_STRATEGY` (+ the dynamic `LLM_{n}_*` member family) |
| drop: debug knobs | 2 | LLM_DEBUG_DUMP_4XX, LLM_HTTP_LOG_LEVEL |
| drop: VLM | 11 | vision LLM for attachments |
| drop: decision model | 16 | DECISION_MODEL_*, *_USE_DECISION_MODEL, RECALL_DECISION_MODEL_* (default provider "none") |
| drop: embeddings non-kept providers | 58 | cohere/gemini/litellm(-sdk)/local/nvidia/onnx/requesty/tei/vertexai/zeroentropy |
| drop: COHERE_API_KEY, MODEL_INIT_TIMEOUT | 2 | |
| drop: reranker non-kept providers | 58 | |
| drop (tentative, other areas own): KB 47, files/attachments 31, text-search ext 4, Python runtime (LOOP_*, WORKERS, DAEMON_LOG) 7, OTEL 5 | 94 | flagged for the owners of those areas |
| other areas (not classified here) | 192 | retain/recall/reflect/consolidation/db/api/worker/mcp knobs |

Totals: keep 128, drop 279, other 192 (= 599; +1 multi-line `CONSOLIDATION_SOURCE_FACTS_MAX_TOKENS_PER_OBSERVATION`,
other area).

### 11.3 Parsing semantics to port
* `get_config()` returns a `StaticConfigProxy` that **raises** when code reads a configurable field statically (forces
  callers through the resolver). Go: two types — `StaticConfig` and `BankConfig` — make this a compile-time rule.
* `normalize_config_key`: strip `HINDSIGHT_API_`, lowercase.
* Temperature per op: unset → op default (verification 0.0, retain 0.1, reflect 0.9, consolidation 0.0); omit
  sentinels `"" | none | default | off | unset` → do not send temperature.
* `DEFAULT_REFLECT_LLM_TIMEOUT = 30` only when neither `REFLECT_LLM_TIMEOUT` nor `LLM_TIMEOUT` set; global timeout 120,
  connect 10.
* Boolean parsing varies by site: `in ("true","1")` for strict schema; `_parse_boolean_env` elsewhere
  **(per-field audit needed; mismatched truthy sets are a classic port bug)**.

## 12. Config resolver (`config_resolver.py`, 1103 lines)

* `resolve_full_config(bank_id, ctx)` = copy(global) ← tenant overrides (`TenantExtension.get_tenant_config`,
  configurable only) ← bank overrides. Bank overrides: `SELECT config FROM banks WHERE bank_id = $1` (cached per process
  in bank_info_cache); `null` values are tombstones (delete key); `_coerce_stored_bank_overrides` converts stored JSON
  to field types.
* `validate_bank_config_updates`: rejects credential fields (66) and static fields; `get_allowed_config_fields` permission
  check; type coercion; entity_labels, triggers, strategies, recall budget, MCP instruction length, timezone,
  disposition 1-5; cross-field validation on the projected merged config.
* `_persist_bank_config`: `SELECT config FROM banks WHERE bank_id=$1 FOR UPDATE`, then
  `UPDATE banks SET config = COALESCE(config,'{}'::jsonb) || $1::jsonb, updated_at = now() WHERE bank_id = $2`;
  invalidate cache. `reset_bank_config`: `config = '{}'::jsonb`. `apply_strategy` expands retain strategies.
* LLM provider/model/key are **not** bank-configurable in 1.3.0 (contradicts the repo CLAUDE.md "Hierarchical: LLM
  settings"); only `llm_gemini_safety_settings` is.

## 13. Extensions (`extensions/**`)
Kept: `builtin/tenant.py::ApiKeyTenantExtension` (90-line file) — `context.api_key != HINDSIGHT_API_TENANT_API_KEY` →
`AuthenticationError("Invalid API key")` → HTTP 401 `{"detail": "Authentication failed: Invalid API key"}`
(api/http.py:4977); schema = `DATABASE_SCHEMA`; `TENANT_MCP_AUTH_DISABLED` (`true|1|yes`) skips MCP auth. API key
extracted from `Authorization` (`Bearer <k>` case-insensitive prefix, else raw header, `.strip()`) at
api/http.py:4839-4874. `DefaultTenantExtension` = no auth. Loader: `HINDSIGHT_API_{PREFIX}_EXTENSION=module:Class`,
config = all `HINDSIGHT_API_{PREFIX}_*` lowercased (loader.py `_collect_config`). Go: hard-wire two modes
(none / api-key) selected by whether `TENANT_EXTENSION` names `ApiKeyTenantExtension`.

Dropped: `memory_defense` + `builtin/memory_defense_regex`, `operation_validator` (1658 lines),
`validator_instrumentation`, `llm_request` (per-call LLM override hook, 326 lines; wrapper calls
`bind_llm_request/request_client` — becomes a no-op), `model_call` (call recorder hook), `http`, `mcp` extension slots,
`memories` extension, `bank_tables`, `context`, multi-tenant schemas beyond one.

---

## 14. Record / replay design

### 14.1 Where to intercept
At the HTTP transport (Go `http.RoundTripper`), recording the **final JSON body** after all injection. For Python-side
fixture capture, wrap `httpx.AsyncClient` transport of the SDK clients (OpenAI, Anthropic, google-genai) — this sees the
same bytes OpenRouter sees.

### 14.2 Replay key
`sha256(canonical_json(key_obj))`, canonical = sorted keys, no whitespace, UTF-8, Python-compatible float repr, where
`key_obj` =
* chat: `{endpoint path, model, messages, response_format, max_tokens|max_completion_tokens, temperature,
  reasoning_effort, seed, service_tier, provider (OpenRouter routing), user, thinking/include_reasoning, tools?}`
  (i.e. the whole body minus the exclusions);
* embeddings: `{path, model, input, dimensions, encoding_format}`;
* Anthropic: `{model, system, messages, max_tokens, output_config}` with `cache_control` kept (it changes nothing
  semantically but is part of the body; keep for strictness);
* Gemini: logical request `{model, system_instruction, contents, generation_config}` from the SDK request object.

Exclude: all headers (`User-Agent`, `X-Stainless-*`, `x-stainless-retry-count`, `Authorization`, OpenRouter
attribution), `prompt_cache_key`, `x-grok-conv-id`, `x-opencode-session`, query string auth.

Key on body, not on attempt: retries of the same body hit the same fixture; store a list of responses per key and
replay in order to reproduce retry sequences (needed for JSON-repair / OutputTooLong paths).

### 14.3 Diff gates (tests that prove equivalence)
1. **Schema goldens**: for every response model/variant, Go output == Python `strict_json_schema`/`provider_json_schema`
   byte-for-byte (after canonical JSON) and the pretty-printed `indent=2` text byte-for-byte (prompt embedding).
2. **Request-body goldens**: run Python hindsight 1.3.0 with a recording transport on a fixed corpus (user's real
   data allowed, fixtures kept out of git — store under a gitignored `testdata/private/`), then run Go against the same
   corpus with replay transport in strict mode: every Go request must hit an existing key (miss = failure, print a
   JSON diff against the nearest key by endpoint+scope).
3. **MockLLM unit parity**: table tests generated from Python `MockLLM` for `_build_mock_facts` /
   `_build_mock_consolidation` / `_compliant_tool_call` over adversarial text (Unicode, ` `, abbreviations,
   `[F12]` lines, empty input).
4. **tools_via_schema parity**: golden outputs of `response_schema`, `turn_request`, `as_text_messages`,
   `reply_violation` for the reflect tool set.
5. **System tests**: `hindsight-system-tests` stub (`stub_server.py`) validates OpenAI wire shape
   (`validation.py::validate_chat`: unknown fields rejected, consecutive user turns rejected, strict-schema rules
   enforced). Pinned env: `LLM_MAX_RETRIES=0`, `EMBEDDINGS_MAX_RETRIES=0`, `WORKER_MAX_RETRIES=0`, embeddings 384 dims,
   reranker siliconflow, decision model typesafe (must be disabled/stubbed in Go). Running this suite against the Go
   binary is the black-box gate.
6. **Parse/repair parity**: fuzz `parse_llm_json` Go vs Python over truncated/fenced/control-char JSON.

---

## 15. Nondeterminism inventory
* uuid4: tool-call ids `call_{name}_{hex12}`, trace_id, operation_span_id, span_id, llm_requests.id.
* `now()` timestamps, durations in llm_requests; buffered flush timing.
* `jittered_backoff` ±20 %; retry counts depend on provider errors.
* Permit grant order under the fair semaphore; embedding batch fan-out completion order (results re-sorted, so
  deterministic output, nondeterministic request order).
* `prompt_cache_key = sha256(trace_id)[:32]` (only provider=openai on openai.com; not production).
* OpenRouter response: upstream provider chosen, finish_reason, usage incl. cached tokens, content itself
  (reasoning model, no temperature/seed sent → no determinism available from the model).
* Embedding values (float32 per upstream; same text may differ in last bits across upstream replicas).
* MockLLM is fully deterministic given inputs (no randomness) — good basis for Go-vs-Python DB diffs.

---

## 16. Go package design

| Package | Responsibility | Python sources | Est. Go LOC |
|---|---|---|---|
| `internal/llm` | `Interface`, `Result`, `TokenUsage`, errors, `Provider` wrapper (defaults, sanitize, call_with_tools ladder), factory | llm_interface.py, llm_wrapper.py, response_models.py (LLM types) | 1100 |
| `internal/llm/semaphore` | fair cross-goroutine semaphore (tenant→bank→doc, background lane, handoff) | _cross_loop.py, llm_wrapper.py L63-195, permit_wait.py | 250 |
| `internal/llm/openaicompat` | request build, headers, retry loop, rate-limit parsing, reasoning/fence stripping, OpenRouter routing, Ollama native (optional) | openai_compatible_llm.py, openai_compatible_headers.py, cache_affinity.py, bank_attribution.py, remote_retry.py, llm_transport.py | 1400 |
| `internal/llm/anthropic` | Messages API over net/http (no SDK), output_config, cache_control blocks | anthropic_llm.py | 600 |
| `internal/llm/gemini` | generateContent over net/http, schema transform, safety settings, (CachedContent optional) | gemini_llm.py, gemini_cache.py | 800 |
| `internal/llm/mock` | MockLLM exact port | mock_llm.py | 350 |
| `internal/llm/toolschema` | tools_via_schema | tools_via_schema.py | 450 |
| `internal/llm/jsonschema` | strict/provider schema transforms, ordered JSON + Python-compatible `json.dumps` encoder, golden-backed schemas | structured_output.py | 700 (+ goldens) |
| `internal/llm/jsonparse` | fence strip, control-char escape, json_repair port | llm_wrapper.py L358-474 | 500 |
| `internal/embeddings` | OpenAI/OpenRouter embeddings, batching, base64 float32 decode, tokenizer truncation (tiktoken-go), health note | embeddings.py (openai part), retain/embedding_utils.py | 600 |
| `internal/config` | env parsing of kept vars, defaults, StaticConfig vs BankConfig types | config.py | 2000 |
| `internal/configresolver` | global←tenant←bank merge, validation, persist SQL | config_resolver.py | 900 |
| `internal/llmtrace` | trace context, buffered llm_requests writer, retention sweep | llm_trace.py | 600 |
| `internal/auth/apikey` | Authorization parsing, API-key tenant check, MCP bypass | extensions/builtin/tenant.py, extensions/tenant.py, api/http.py L4839-4874 | 120 |
| `internal/replay` (test) | RoundTripper record/replay, canonical key, diff reporter | new | 400 |

Total ≈ 10.7k LOC excluding goldens/tests.

## 17. Risks
1. Pydantic schema byte-equality (soft path embeds schema text in every retain/consolidation prompt) — high.
2. Python `json.dumps` formatting parity (indent, separators, `ensure_ascii=False`, float repr, key order) — high.
3. Unicode regex semantics in MockLLM and sanitize (Python `\b`/`\s` Unicode-aware, Go ASCII; lone surrogates) — medium.
4. Gemini SDK wire body not reproducible byte-for-byte — medium (key on logical request).
5. json_repair parity on the last-attempt path — medium.
6. Config boolean/number parsing differences across 128 kept vars — medium.
7. Embedding float32 decode / encoding_format — low if base64 is kept.
8. Fair semaphore semantics (only affects latency/ordering) — low.
9. `set_mock_exception` sticky behaviour must be preserved or tests diverge — low.

## 18. Open questions
* Does the production retain call pass `max_completion_tokens`? If so the wire value is ≥16000 for gpt-6-luna — confirm
  from a recorded request (check `llm_requests.llm_info`).
* Keep the OpenAI-compatible aliases (minimax, deepseek, zai, …) or restrict to openai/openrouter/groq/ollama?
* Is `llm_requests` tracing required in Go v1, or can it be off (it is on by default)?
* Is Ollama native `/api/chat` mode needed, or only `/v1` compat?
* Keep `MultiLLMProvider` chains? Recommended drop (production uses one model).
* EMBEDDINGS_KEY semantics not traced **(unverified)**.
