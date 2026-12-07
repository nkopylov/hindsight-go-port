# 16 — Files not covered by notes 01–15 (Hindsight 1.3.0, hindsight_api)

Method: `find hindsight_api -name '*.py'` minus `alembic/versions/**` and tests = 301 files. A file counts as
covered when one of notes 01–15 describes what it does (not just names it in a list or a Go-package
"sources" column). Each uncovered non-test file over 80 lines that belongs to the server runtime is
described below: purpose, importers, decision (port / drop / defer) and Go LOC estimate.

Decisions use the scope of the earlier notes: one Postgres backend (pgvector, native text search), one
tenant mode (none or API key), providers openai-compatible / anthropic / gemini / mock / none, embeddings and
reranker over HTTP, attachments / knowledge banks / Oracle / local ML deferred or dropped.

## 0. Intentionally skipped (not read here)

| Files | Lines | Why |
|---|---|---|
| `engine/db/oracle.py`, `engine/db/ops_oracle.py`, `engine/sql/oracle.py` | 1653 + 1715 + 378 | Oracle backend, dropped (03 §6.1) |
| `engine/chinese_temporal_periods.py` | 1845 | dropped (05 §6.4); only the CJK stub is kept |
| `engine/providers/*` except openai_compatible / anthropic / gemini(+gemini_cache) / mock / none / tools_via_schema: antigravity, chatgpt_auth, chatgpt_llm, claude_code_llm, cloud_auth, codex_auth, codex_llm, cursor_llm, fireworks_llm, github_copilot_llm, litellm_llm, litellm_router_llm, llamacpp_llm, nous_auth, nous_llm, oauth_store_lock, openai_responses_llm, xai_oauth_auth, xai_oauth_llm, llm_debug | ~10 700 | dropped providers (08 §6) |
| `engine/parsers/**` (`__init__`, base, iris, llama_parse, markitdown) | 797 | file-convert parsers; deferred with attachments / file retain |
| `knowledge/**` (bank_config, embedders, ingest_strategy, media, routes, service, store, text_passages) | 8 160 | knowledge banks deferred (12 §9) |
| `engine/retain/attachment_store.py`, `attachment_content.py` | 1068 | attachments deferred (04 §1) |
| `engine/jina_mlx_reranker.py` | 144 | Apple-MLX local reranker; dropped with the local rerankers (05 §5.4) |
| `engine/multi_llm.py` | 377 | failover / round-robin chains; dropped (08 §6) |
| Files of 80 lines or fewer (e.g. `engine/source_scope.py` 74, `permit_wait.py` 77, `search/graph_retrieval.py` 68, `stored_dates.py` 37, `metadata_utils.py` 35, `extensions/builtin/memory_defense_regex.py` 57, `extensions/bank_tables.py` 60, `engine/memories/pg/expand.py` 57, `providers/__init__.py` 74, package `__init__` stubs) | — | below the 80-line threshold of this pass |

Covered elsewhere and therefore not repeated: everything in the readers' list for this run, plus
`_cross_loop.py` (08 §2.2), `_pg_extensions.py` / `_vector_index.py` / `_pg_search.py` / `engine/db/base.py` /
`db/postgresql.py` / `optional_routines.py` / `sql/base.py` / `engine/schema.py` / `migrations.py` /
`schema_context.py` / `db_url.py` / `alembic/env.py` / `alembic/_owned.py` (03), worker/**, `task_backend.py`,
`maintenance.py`, webhooks/**, `operation_runs.py`, `liveness.py`, `loop_watchdog.py`, `daemon.py`,
`cancellation.py` (07), `config_resolver.py`, `gemini_llm.py` (08), `cross_encoder.py`, `search/reranking.py`,
`fusion.py`, `recall_boost.py`, `bm25_term_selection.py`, `tag_resolution.py`, `fact_budget.py`,
`source_facts.py`, `temporal_periods.py`, `pg/recall.py`, `pg/link_expansion.py`, `decision_reranker.py` (05),
`interface.py` (10 §10), `transfer/**`, `pg/transfer.py`, `admin/cli.py`, `admin/reembed.py` (12 §7–8).

## 1. Process / bootstrap

### `__init__.py` (109)
- Purpose: package root. Sets `__version__ = "1.3.0"` and calls `apply_default_thread_limits()` eagerly (before
  numpy/torch load); everything else (`MemoryEngine`, `HindsightConfig`, `SearchTracer`, trace models …) is
  resolved lazily via PEP 562 `__getattr__` so `uvicorn --workers N` spawn children start fast.
- Importers: every module (`from hindsight_api import __version__`, `/version`, user agent).
- Decision: **port only the version constant** (Go `internal/version`, reports "1.3.0" — 01 §4.5). Lazy import
  machinery is Python-only.
- Go LOC: ~10.

### `_thread_limits.py` (198)
- Purpose: caps OpenBLAS/OpenMP/MKL/ONNX thread pools (`setdefault` of `OMP_NUM_THREADS` etc.) to
  min(affinity, cgroup quota walking parent cgroups, cpu_count, a fixed max). `bound_onnx_session` for local ONNX
  models; `native_thread_summary` for the banner.
- Importers: `__init__.py`, `config.py`, `engine/embeddings.py`, `engine/cross_encoder.py`.
- Decision: **drop**. Only matters for in-process ML (local embeddings/rerankers), which the port does not have.
  `GOMAXPROCS` already respects cgroup quotas since Go 1.25 (otherwise `go.uber.org/automaxprocs`).
- Go LOC: 0.

### `banner.py` (100)
- Purpose: ANSI gradient logo and `print_startup_info(...)` (host/port, masked DB URL via
  `utils.mask_network_location`, LLM/embeddings/reranker summary) printed by `main.py` on start.
- Importers: `main.py`, `providers/cloud_auth.py` (dropped).
- Decision: **drop** (cosmetic stdout; nothing tests it). Log one structured startup line instead; keep the
  DB-URL masking rule if that line includes the URL.
- Go LOC: 0 (≈20 for a startup log line).

### `engine/aiohttp_session.py` (225)
- Purpose: shared outbound-HTTP plumbing: `LoopLocalSession` (one aiohttp session per event loop, created lazily,
  closed with the loop), `per_phase_timeout(seconds)` = connect + per-socket-read timeout with **no total**
  (keeps httpx semantics so long streamed bodies are not cut), `HINDSIGHT_USER_AGENT = "hindsight/1.3.0"`,
  `proxy_env_is_set()`, and `UpstreamHTTPError(status_code, body, headers, url)` raised by `raise_for_status` for
  any status ≥ 400 with the body read (message `HTTP <code> from <url>: <body[:500]>`).
- Importers: `openai_compatible_llm.py`, `decision_model.py`, `webhooks/url_guard.py`, embeddings/rerank HTTP
  clients, dropped providers, parsers, knowledge.
- Decision: **port the semantics, not the class**. Go: one `http.Client` per upstream with
  `Transport{DialContext timeout, ResponseHeaderTimeout}` and an idle-read deadline wrapper (no
  `Client.Timeout`, which is total); default `User-Agent: hindsight/1.3.0` (it is part of recorded request
  headers — the replay key in 14 §7.3 should exclude it or both servers must send the same); an
  `UpstreamHTTPError` type carrying `StatusCode` because `remote_retry.status_code_of` and
  `worker/backpressure.py` (429 → defer) classify on it.
- Go LOC: ~120 (`internal/httpx`).

## 2. Bank-level helpers and caches

### `engine/bank_aliases.py` (290)
- Purpose: alias → canonical bank id (table `bank_aliases(alias PK, bank_id, is_primary, created_at)`, one
  primary per bank via unique index). Resolution happens once at the HTTP/MCP edge (`api/unknown_params.py`
  rewrites the path param), so nothing below ever sees an alias.
  - `resolve(id)`: if `bank_utils.get_bank_profile_if_exists(id)` (cached, see below) → `id` (a real bank always
    wins); else `SELECT bank_id FROM bank_aliases WHERE alias=$1`, cached per `(schema, "alias:"+id)` **including
    misses** (`{}`), TTL `bank_alias_cache_ttl_seconds` default 10, LRU 2048; returns `id` unchanged when unknown.
  - `resolve_many(ids)`: dedupe preserving order, one uncached query `alias = ANY($1) AND NOT EXISTS(banks b WHERE
    b.bank_id=a.alias)`, map, dedupe again.
  - `refuse_alias_as_bank_id_on_conn`: uncached; 409 `'<id>' is an alias of another bank` on every bank-row create
    (create, clone, transfer import).
  - `list_aliases`: `ORDER BY is_primary DESC, created_at, alias`. `primary_aliases(ids)`: reads every
    `is_primary` row and filters in memory.
  - `create_alias`: `validate_new_bank_id(alias)`; `alias == bank_id` → 400 `A bank cannot be an alias of itself`;
    `INSERT … SELECT $1,$2 WHERE NOT EXISTS(banks WHERE bank_id=$1) ON CONFLICT (alias) DO NOTHING RETURNING alias`
    → none → 409 `'<alias>' is already taken by another bank or alias`; invalidate; if primary → `set_primary`.
  - `set_primary`: in one tx: ownership check (false → 404 upstream), demote others (`AND alias <> $2`), set flag.
  - `delete_alias`: `DELETE … WHERE alias=$1 AND bank_id=$2 RETURNING alias`, invalidate, bool.
- Importers: `memory_engine.py` (alias routes, 12 §1 row 22197-22380), `retain/bank_utils.py`, `mcp_tools.py`,
  `transfer/importer.py`, `knowledge/service.py`.
- Decision: **port** (phase with bank CRUD; Hermes does not use aliases, but every bank route resolves through
  it and the error strings are API surface). In-process cache optional in Go: with TTL semantics only visible
  across pods, a single-process Go server can either keep the same TTL cache or read every time (deviation is
  invisible to clients except the documented staleness window).
- Go LOC: ~200 (`internal/banks/aliases`).

### `engine/bank_info_cache.py` (117)
- Purpose: per-process TTL cache (reuses `BankStatsCache`) of the bank profile (`name, disposition, mission`),
  bank `config` and bank `kind` (memory/knowledge), keyed `(schema, "<kind>:<bank_id>")`. Default TTL 30 s,
  2048 entries (`config.py:2033-2034`). **Negative results are never kept** (an empty loader result is
  invalidated immediately). `invalidate(bank_id, kind=None)` drops all three kinds and is called on every
  bank-row write (update_bank, config PATCH/reset, delete, profile writes, template import).
- Importers: `retain/bank_utils.py` (profile/config/kind reads), `config_resolver.py` (bank overrides),
  `memory_engine.py` (invalidations).
- Decision: **port as a small TTL map or drop** (single process: correctness is identical as long as every
  write invalidates; dropping it costs two primary-key reads per retain/recall). Recommend: port with the
  same invalidation points, keep TTL knob, set TTL 0 in exact mode to remove one source of order dependence.
- Go LOC: ~60 (shares the TTL cache type below).

### `engine/bank_life.py` (89)
- Purpose: guards background jobs against writing into a bank that was deleted (or deleted and recreated)
  after the job started (#6344). `bind_job_bank(pool, bank_id)` reads `banks.internal_id` (raises
  `BankDeletedError` if absent) and stores `(bank_id, internal_id)` in a contextvar for the job.
  `assert_job_bank_alive(conn, bank_id)` — only when the bound bank equals `bank_id` — re-reads
  `SELECT internal_id … FOR KEY SHARE` and raises if it changed; called inside write transactions so a
  concurrent `DELETE` of the bank waits. `job_bank_bound(bank_id)` tells `_ensure_bank_exists` not to
  lazily re-create the bank inside a job.
- Importers: `memory_engine.py` (`_dispatch_task` binds for `batch_retain, file_convert_retain,
  import_documents, consolidation, graph_maintenance, refresh_mental_model` — 10 §5.1), `retain/orchestrator.py`,
  `consolidation/consolidator.py` (06 §3 step 2).
- Decision: **port** — it changes observable behaviour (a job for a deleted bank fails with `BankDeletedError`
  instead of resurrecting the bank; task outcome classification in 10 §5.4 depends on it). Go: a value in
  `context.Context` plus one helper `AssertJobBankAlive(ctx, tx, bankID)`.
- Go LOC: ~60.

### `engine/bank_stats_cache.py` (275)
- Purpose: two caches with the same `get_or_load(schema, key, loader, force_refresh)` / `invalidate` contract.
  - `BankStatsCache`: in-process TTL + LRU (`OrderedDict`), miss coalescing per (event loop, key), invalidation
    detaches in-flight loaders so a pre-invalidation result never overwrites the cache. TTL ≤ 0 → passthrough.
    Generic: also backs `bank_info_cache` and `bank_aliases`.
  - `DistributedBankStatsCache` (Postgres; what the engine uses for `get_bank_stats`, 10 §3.2): table
    `bank_stats_cache(bank_id PK, payload jsonb, computed_at)`. Read: `SELECT now() AS started, (SELECT
    payload::text … WHERE bank_id=$1 AND computed_at > now() - make_interval(secs => $2)) AS payload`; hit →
    JSON. Miss → loader, then `INSERT … SELECT $1,$2::jsonb,now() WHERE EXISTS(banks WHERE bank_id=$1 AND
    created_at <= started) ON CONFLICT (bank_id) DO UPDATE SET payload, computed_at=now()`. All DB errors are
    swallowed (compute uncached). `invalidate` = `DELETE … WHERE bank_id=$1`. TTL default 60 s.
- Importers: `memory_engine.py` (stats endpoint, invalidation after retain/delete/consolidation),
  `bank_aliases.py`, `bank_info_cache.py`.
- Decision: **port both** (the table is one of the 30 tables and holds JSON whose key order Go must match if
  the canonical dump compares it; 14 §8.1 should give `bank_stats_cache` a policy — recommend "ignore table" or
  TTL 0 in exact mode, because whether a stats call hits the cache depends on wall-clock time).
- Go LOC: ~180 (`internal/cache/ttl` generic with singleflight + `internal/banks/statscache`).

## 3. DB plumbing not described elsewhere

### `engine/db_utils.py` (270)
- Purpose: the helpers every SQL caller goes through.
  - `acquire_with_retry(backend, max_retries=3)`: retries only the **acquire** (never the body) on retryable
    errors: `OSError`, `ConnectionError`, `asyncio.TimeoutError`, or class names `InterfaceError`,
    `ConnectionDoesNotExistError`, `TooManyConnectionsError`, `DeadlockDetectedError` (+ Oracle ORA-00060).
    Delay = "equal jitter": `ceil = min(0.5·2^attempt, 5.0)`, `ceil/2 + uniform(0, ceil/2)`. Logs
    `[DB POOL] Slow acquire` above `db_pool_slow_acquire_threshold_seconds`.
  - `retry_with_backoff(func, 3, 0.5, 5.0)`: same classifier around a whole function (used for transactions
    that can deadlock: document delete ME:11929, bank delete DDL ME:12795, MM write ME:18473, vector index
    health). Re-raises the last exception.
  - `use_or_acquire(backend, conn)` / `as_connection(x)`: reuse a caller's connection or acquire one.
  - `iter_keyset_pages(x, select, params, key, page_size)`: keyset pagination appending `AND key > $n ORDER BY
    key LIMIT $m`; stops on a short page; each page on its own connection (export, graph maintenance,
    document history, knowledge).
- Importers: ~25 modules (engine, memory_engine, maintenance, graph_maintenance, task_backend, audit,
  llm_trace, transfer, storage, document_history, vector_index_health, knowledge).
- Decision: **port** into `internal/db` (acquire retry is mostly pgxpool's job; keep `RetryTx` with the same
  retryable set mapped to pgx errors: SQLSTATE 40P01 deadlock, 53300 too_many_connections, connection
  errors). Jitter is random → in exact mode deadlocks are rare, but the retry count/timing must not be
  compared.
- Go LOC: ~120.

### `engine/db_budget.py` (281)
- Purpose: per-operation connection budget. `ConnectionBudgetManager` (process singleton, default 4) creates
  an `OperationBudget(op_id, semaphore(max))`; `BudgetedOperation.wrap_pool(pool)` returns a `BudgetedPool`
  whose `acquire()` takes a semaphore slot then `acquire_with_retry`. Duplicate op id → `ValueError`.
- Importers: `memory_engine.py` only — recall wraps `retrieve_all_fact_types_parallel` in
  `budgeted_operation(max_connections=request.connection_budget or recall_connection_budget (4),
  operation_id="recall-<recall_id>")` (ME:10518-10535, 05 §2 row 2).
- Decision: **port as a weighted semaphore** around the recall arms (`semaphore.NewWeighted(budget)` in the
  recall request). Behaviour visible only as concurrency, not results.
- Go LOC: ~30.

### `engine/db/__init__.py` (94), `engine/db/result.py` (104)
- Purpose: backend factory (`create_database_backend("postgresql"|"oracle")`, `create_data_access_ops`) and the
  `ResultRow` protocol (asyncpg `Record` satisfies it; `DictResultRow` wraps Oracle tuples).
- Importers: everything under engine that touches SQL.
- Decision: **drop** (one backend; pgx rows / `pgx.CollectRows` replace both).
- Go LOC: 0.

## 4. LLM plumbing not described elsewhere

### `engine/cache_affinity.py` (251)
(Behaviour is summarised in 08 §3.2 and §15; details here because it changes the request body.)
- Purpose: prompt-cache pinning hints for OpenAI-compatible calls. Mode from `*_CACHE_AFFINITY` (default
  `auto`; values `none|xai_conv_id|openai_prompt_cache_key|auto`, anything else → `ValueError` at
  construction). `auto` → `xai_conv_id` for host `x.ai`/`grok.com` (suffix match on parsed host),
  `openai_prompt_cache_key` when provider is `openai` with no base URL or an `openai.com` host, else `none`.
  The id = `sha256(trace_id)[:32]` of the bound `LLMTraceContext` (one uuid4 per operation), falling back to
  `sha256(json.dumps(messages[0], sort_keys=True, ensure_ascii=False, default=str))[:32]`.
  `xai_conv_id` → header `x-grok-conv-id` (setdefault); `openai_prompt_cache_key` → body field
  `prompt_cache_key` unless the operator's `extra_body` already has one. Independently, any `opencode.ai`
  host gets header `x-opencode-session` (also in `anthropic_llm.py:420`).
- Importers: `openai_compatible_llm.py`, `anthropic_llm.py`, `llm_wrapper.py` (`parse_cache_affinity`),
  dropped providers.
- Decision: **port** (cheap; it is on the wire for real OpenAI). Replay must keep dropping
  `prompt_cache_key` (14 §7.3 already does) and the two headers.
- Go LOC: ~70 (inside `internal/llm/openaicompat`).

### `engine/llm_interface.py` (430)
(Named as a source of `internal/llm` in 08 §16; behaviour not described there.)
- Purpose: the provider ABC and the shared LLM types/errors.
  - `merge_extra_body(params, extra_body)`: operator `extra_body` overrides the request **key by key**, deep-merging
    dict-on-both-sides (so `{"output_config":{"effort":"low"}}` keeps Hindsight's `output_config.format`, #6640);
    conflicting leaf → operator wins. Port exactly; it decides body bytes when `*_EXTRA_BODY` is set.
  - `LLMToolChoice{mode: auto|required|named, function_name}` (validated; never sent to a provider — it shapes
    the tools-via-schema response schema, 08 §2.6). `PromptCachePrefix{system_instruction, response_schema}`.
  - `LLMInterface.__init__`: `provider.lower()`, `reasoning_effort = value or None` (empty env = unset, nothing is
    sent), `timeout` (None = provider default). `_warn_reasoning_effort_unsupported`.
  - Abstract `verify_connection`, `call(messages, response_format, max_completion_tokens, temperature, scope,
    max_retries=10, initial_backoff=1.0, max_backoff=60.0, skip_validation, strict_schema, cached_prefix,
    attempt_context)`; capability flags with defaults: batch API false, `batch_account_key =
    "<provider>|<base_url>|sha256(api_key)[:12]"`, attempt-scoped concurrency false, request overrides false,
    vision `None` (= refuse images unless `LLM_VISION=true`), `caches_marked_prefix` false, prompt caching false.
  - Errors whose type drives task classification (10 §5.4) and HTTP mapping: `OutputTooLongError` (triggers the
    chunk-split retry, 04 §3.5), `ProviderContentPolicyError` (permanent, no retry), `ProviderAuthError`
    (401/403, permanent), `ProviderUnavailableError` (member fails every call), `ProviderRateLimitResetError
    (retry_at)` (task re-queued at `retry_at`).
- Importers: all providers, `llm_wrapper.py`, `api/http.py` (error mapping), `tools_via_schema.py`, worker.
- Decision: **port** (Go interface + sentinel error types; batch API methods deferred with the Batch API).
- Go LOC: ~200 (part of the 1100 estimated for `internal/llm` in 08 §16 — not additional).

### `engine/llm_transport.py` (148)
- Purpose: SDK/aiohttp timeouts and error descriptions. `build_sdk_timeout(total)` = total for read/write/pool,
  connect capped at `LLM_CONNECT_TIMEOUT` (default 10 s; ≤0 → one value for all phases);
  `build_aiohttp_timeout` same for aiohttp clients. `describe_transport_error` / `describe_llm_error` render
  `Class: msg [cause <- cause: deepest message[:200]]` for logs. `configure_http_logging` sets httpx/httpcore
  log level from `LLM_HTTP_LOG_LEVEL` (default WARNING).
- Importers: `openai_compatible_llm.py`, `anthropic_llm.py`, `llm_wrapper.py`, `reflect/agent.py` (error logging),
  dropped providers.
- Decision: **port the timeout rule** (`net.Dialer{Timeout: min(connectCap, total)}` + per-request deadline =
  total); drop the log helpers (Go errors wrap naturally with `%w`).
- Go LOC: ~30.

### `engine/local_device.py` (372)
- Purpose: device selection (never MPS; CUDA/XPU auto), model prefetch, heap trim / GPU cache release after
  inference, weight alignment and finite-output assertions for **in-process** SentenceTransformer /
  CrossEncoder models.
- Importers: `embeddings.py`, `cross_encoder.py`, `query_analyzer.py` (local models only).
- Decision: **drop** — no in-process ML in the Go server (embeddings and reranking go over HTTP, 05 §5.4, 08 §9).
- Go LOC: 0.

## 5. Documents, history, pages, operation metadata

### `engine/document_history.py` (292)
(Route listed in 01 §2 and 11 §2.7 as `list_document_events`; the recording side is not described anywhere.)
- Purpose: per-document change history without its own table. Events are appended to
  `async_operations.result_metadata.document_events` (list) of the operation that carried the change.
  - `DocumentEvent{document_id, kind, created_at (Python now UTC), operation_id (filled on read), fact_id,
    facts_added, facts_removed, observations_created/updated/removed: {count, ids}}`; kinds `retain, append,
    reprocess, retag, fact_edited, fact_invalidated, fact_restored, fact_deleted, observations_cleared,
    consolidation`. `ObservationIdSample.of(ids)` = sorted unique ids, `count` exact, `ids[:100]`.
  - Recording: `track_observation_changes()` binds an `ObservationChanges{created, updated, removed: obs_id →
    source fact ids, swept_facts}` in a contextvar; write sites call `note_observation_written` (consolidator
    create/update) and `note_observations_removed` (stale-observation sweep in `pg/writes.py`, consolidator
    delete). After commit, `append_operation_events(op_id, events)`: tx `SELECT result_metadata … FOR UPDATE`,
    append `model_dump(mode="json", exclude={"operation_id"})` in Python, `UPDATE … SET result_metadata=$1::jsonb`;
    all errors logged and swallowed. `record_consolidation_events` maps observation sources → documents via
    `get_memories(unit_ids=sorted(ids))` and emits one `consolidation` event per document (`by_document`).
    `deletion_events` emits one `fact_deleted` per document (`fact_id` only when exactly one fact).
  - Reading (`GET …/documents/{id}/history`): `COUNT(*)` and a page of operations `WHERE bank_id=$1 AND
    result_metadata->'document_events' @> '[{"document_id": "<id>"}]' ORDER BY created_at DESC LIMIT/OFFSET`;
    the events of that document from those rows, re-sorted by event `created_at` desc. `total/limit/offset`
    count operations, not events.
- Importers: `api/http.py` (response model), `memory_engine.py` (retain/append/reprocess/retag/edit/delete
  paths; 11 §2.3 `DocumentEvent(kind=RETAG …)`), `consolidation/consolidator.py`, `memories/pg/writes.py`,
  `retain/orchestrator.py`.
- Decision: **port** (phase with documents/consolidation). It writes into `async_operations.result_metadata`,
  which the canonical dump compares: event `created_at` is Python wall clock (needs the injected clock; add to
  14 §2) and JSON key order must follow the pydantic field order above.
- Go LOC: ~220 (`internal/documents/history` + hooks in consolidation and the sweep).

### `engine/page_markdown.py` (192)
- Purpose: pure rendering of pages (mental models) as markdown; no DB.
  - `page_type(tags)`: first non-empty `type:<x>` tag wins (default `page`); all `type:` tags removed from
    `display_tags`.
  - `frontmatter(mm)` ordered `id, type, title=name, description=source_query, tags=display_tags,
    timestamp=last_refreshed_at or created_at`; `render_frontmatter`: `---` block, `None` and empty lists
    skipped, lists as `key:` + `  - "<v>"`, every scalar double-quoted with escapes `\`→`\\`, `"`→`\"`,
    `\n`→`\\n`, `\r` removed.
  - `render_document(mm, notice_when_empty)`: body = `content.strip()`; empty + notice → `"No content yet."`
    (`EMPTY_PAGE_NOTICE`, never stored); output `fm + "\n\n" + body + "\n"` or `fm + "\n"` when no body.
  - `render_index(nodes)` (`index.md` in the export bundle): frontmatter `type: "index"`, `title: "Pages"`,
    `# Pages`, nested list sorted by `(sort_order, name)`; folders `- **name/**`, pages
    `- [name](./<id>.md) — <source_query or description>`; empty → `_No pages yet._`.
  - `render_log(mm, history)` (`<id>.log.md`): `## <changed_at>` + previous content or `_(empty)_`;
    empty history → `_No refresh history._`.
- Importers: `api/http.py` (page GET/export bundle), `memory_engine.py` (`_page_snippet`, 10 §2.1),
  `mcp_tools.py` (`get_page`, 02 §3 row 35).
- Decision: **port exactly** (byte-level output on HTTP and MCP; pure → fuzz against Python per 04 §11 style).
- Go LOC: ~130.

### `engine/operation_metadata.py` (263)
- Purpose: typed shapes of `async_operations.result_metadata` (dataclass `to_dict` defines the JSON keys).
  - `BatchRetainParentMetadata{items_count, total_tokens, num_sub_batches, is_parent=True, document_id?}`;
    `BatchRetainChildMetadata{items_count, parent_operation_id, sub_batch_index, total_sub_batches,
    document_id?}` — `document_id` key omitted when None.
  - `RetainMetadata{items_count}`; `RetainExtractionErrors{count, sample≤5 × msg[:500]}` →
    `{"extraction_errors_count", "extraction_errors_sample"?}`; `RetainOutcomeMetadata{unit_ids_count,
    extraction_errors_count, extraction_errors_sample?[:5]}`; `RetainOutcomeAggregate` sums children (parent
    roll-up, 07 §4.5).
  - `ConsolidationMetadata{}`; `RefreshMentalModelMetadata{mental_model_id}`;
    `RefreshMentalModelOutcomeMetadata{content_len, populated_content, based_on_counts, delta_ops_applied,
    delta_ops_skipped, outcome? (omitted when None), failure_reason (written as null when None — clears a
    previous attempt's reason on the same row)}`; `RefreshMentalModelFailureMetadata{outcome, failure_reason}`.
  - Knowledge ingest parent/child (deferred).
- Importers: `memory_engine.py` (submit + completion writers, 10 §6 `_write_retain_outcome_metadata`),
  `retain/fact_extraction.py` (extraction error collection), `knowledge/service.py`.
- Decision: **port** (key sets, omission rules and field order land in `result_metadata`, which the operations
  API returns and the canonical dump compares). Go: structs with `omitempty` only where Python pops the key.
- Go LOC: ~150 (`internal/operations/metadata`).

### `engine/mental_model_refresh.py` (379)
- Purpose: pydantic models + Literal enums describing a mental-model refresh, used by the dry-run endpoint,
  `trigger.keep_trace` (trace stored in `reflect_response`) and operation metadata. Enums (exact strings):
  `RefreshMode = full|delta`; `ModeFallbackReason = no_baseline_content | source_query_changed |
  structured_doc_unreadable | delta_ops_failed | delta_ops_all_skipped | grounding_gone`; `RefreshOutcome =
  content_written | content_unchanged | content_preserved_no_new_facts | refresh_failed_empty_candidate |
  refresh_failed_delta_not_applied`; `RefreshOperationOutcome` = those + `refresh_failed_structured_output |
  refresh_failed_candidate_rejected | refresh_failed_error`; `RefreshFailureReason = empty_candidate |
  structured_doc_unreadable | delta_ops_failed | delta_ops_all_skipped | delta_not_applied |
  structured_output_failed | candidate_rejected | retrieval_failed | no_answer | unexpected_error`.
  Models: `RefreshMentalModelOperationDetails`, `MentalModelRefreshScope` (tags, tags_match, tag_groups,
  fact_types, exclude flags/ids), `MentalModelRefreshWindow` (created_after/before, watermark),
  `MentalModelFactCounts{retrieved, used}`, `MentalModelDeltaOperations{applied, skipped}`,
  `MentalModelRetraction{fact_ids, fact_texts, applied, deferred_reason}`, `MentalModelTraceToolCall`,
  `MentalModelRefreshTrace`, `MentalModelDryRunRefreshResult` (adds `diff`, `would_persist`,
  candidate/preview content). The pipeline that fills them is in 12 §2.3.
- Importers: `api/http.py` (dry-run + operation response models, OpenAPI), `memory_engine.py`,
  `operation_metadata.py`.
- Decision: **port** (types only; they are API and stored-JSON surface). Field order and `None` handling must
  match pydantic `model_dump(mode="json")` for the stored trace.
- Go LOC: ~200 (`internal/mentalmodels/refreshtypes`).

## 6. Graph maintenance and the memories-store layer

### `engine/graph_maintenance.py` (344) + the entity-prune half of `memories/pg/graph.py`
(04 §1 row and 07 name the task and its dedupe; 04 §8.6 covers the relink half. The job body, the entity
prune and the `mention_count` give-back were not described.)
- Purpose: the `graph_maintenance` task body and the two enqueue hooks every delete site calls.
  - `enqueue_relink_victims(conn, bank, affected_unit_ids, include_affected_units)` → store (relink queue, 04).
  - `enqueue_entity_prune_candidates(conn, bank, affected_unit_ids)` → `pg/graph.py:856` →
    `ops.release_entity_postings` per chunk of 500 sorted unit UUIDs, **in the deleting transaction, before
    the delete**: `SELECT id FROM memory_units WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`;
    `SELECT entity_id, COUNT(*) n FROM unit_entities WHERE unit_id = ANY($1) GROUP BY entity_id ORDER BY
    entity_id`; `INSERT INTO entity_maintenance_queue (bank_id, entity_id) SELECT $1, unnest($2) ON CONFLICT
    (bank_id, entity_id) DO UPDATE SET enqueued_at = queue.enqueued_at`; then **decrements**
    `entities.mention_count = GREATEST(mention_count - n, 0)` (rows locked `ORDER BY l.id FOR UPDATE`, #4291).
    Returns the UPDATE row count. This decrement changes `entities.mention_count`, a compared column.
  - `run_graph_maintenance_job(engine, bank, ctx, operation_id)`: deadline = now + 240 s.
    Pass 1 `store.relink_pass` (04). Pass 2 `entity_prune_pass` (`pg/graph.py:923`): loop until deadline or
    empty; each batch is one transaction under `retry_with_backoff(max_retries=3)`:
    `claim_entity_maintenance_batch` (50 rows `ORDER BY enqueued_at`, locked `ORDER BY entity_id FOR
    UPDATE`, `DELETE … RETURNING entity_id`); `prune_orphan_entities` (delete candidates of this bank with no
    `unit_entities` row, locked in id order; cooccurrences cascade); `prune_stale_cooccurrences` (delete
    `entity_cooccurrences` incident to the batch with no unit containing both entities, using `LEAST/GREATEST`
    pairs). Result `{relink_units_processed, relink_links_added, entities_examined, orphan_entities_pruned,
    stale_cooccurrences_pruned, queues_drained}` (key order as listed; stored as operation result).
  - Hand-off: if the budget stopped a pass → `submit_async_graph_maintenance(dedupe_excludes_operation_id=
    op_id)` (not on `SyncTaskBackend`); else if either queue still has rows **and** the run made progress
    (`relink_units_processed > 0 or entities_examined > 0`) → submit a follow-up; if no progress → warn only.
    Submit errors are logged, never fail the job.
- Importers: `memory_engine.py` (task dispatch; delete/update paths call both enqueue hooks, 11 §2.3),
  `retain/fact_storage.py`, `retain/chunk_storage.py` (document replace).
- Decision: **port** (phase with deletes; Hermes deletes/replaces documents, so the queues fill on familyclaw).
  Determinism: claim order `enqueued_at` is DB clock; the follow-up chaining creates extra `async_operations`
  rows whose count depends on timing only when the 240 s budget is hit — not in tests.
- Go LOC: ~250 (job + prune pass + 4 SQL ops; the relink half is counted in 04).

### `engine/memories/__init__.py` (182)
- Purpose: selects the memories store: `HINDSIGHT_API_MEMORIES_EXTENSION=module:Class` via the extension
  loader, else `PostgresMemories`. `get_memories()` singleton, `set_memories` (tests), `sql_memories()`,
  `set_bank_gone_check` / `raise_if_bank_gone` hook; re-exports the record types from `base.py`.
- Importers: ~30 modules (engine, reflect, maintenance, worker backpressure, api/http, admin, extensions).
- Decision: **drop the indirection** — Go calls `internal/store/pg` directly (03 §6.1, 05 §10). Keep only the
  record types (counted with `base.py`).
- Go LOC: 0.

### `engine/memories/pg/curation.py` (721)
(The engine wrappers are in 11 §2.7 and 12 §1 `list_entities`; the SQL and row rendering were not read.)
- Purpose: the curation read SQL and its **view-dict rendering** (the HTTP layer and MCP serialise these dicts
  verbatim).
  - `list_memory_units(bank_id, fact_type (str | list; [] = none), search_query, consolidation_state, state,
    document_id, entity_id, tags, tags_match, tag_groups, created_before, time_field, start_date, end_date,
    limit=100, offset=0)`: `state ∉ {valid, invalidated}` → `ValueError`; non-UUID `entity_id` →
    `ValueError("Invalid entity_id: '<x>' is not a valid UUID")`. Source table `invalidated_memory_units` when
    `state="invalidated"`, else `memory_units`. Conditions appended in this order with growing `$n`:
    `bank_id`, `fact_type = $n` or `= ANY($n::text[])`, `document_id`, `id IN (SELECT unit_id FROM
    unit_entities WHERE entity_id=$n::uuid)`, `(text ILIKE $n OR context ILIKE $n)` with `%q%`,
    consolidation_state `failed|pending|done` (each also `fact_type IN ('experience','world')`; other →
    ValueError), tags via `build_tags_where_clause` (or `exact` with no tags → `(tags IS NULL OR tags='{}')`),
    `tag_groups`, `created_at < $n`, then `time_filter.build_time_clause` (§7). `COUNT(*)` then page
    `ORDER BY <time order or "mentioned_at DESC NULLS LAST, created_at DESC, id"> LIMIT/OFFSET`. Entity names:
    `SELECT ue.unit_id, e.canonical_name … ORDER BY ue.unit_id, e.canonical_name`, joined with `", "`.
    Item keys (order): `id, text, context ("" if null), date (event_date iso or ""), fact_type, document_id,
    mentioned_at, occurred_start, occurred_end, entities (string), chunk_id, proof_count (null→1), tags,
    metadata (parsed or {}), consolidated_at, consolidation_failed_at, state, invalidation_reason,
    invalidated_at, edited_at, updated_at, source_memory_ids`. Returns `{items, total, limit, offset}`.
  - `get_memory_unit(bank, id)`: live table first, then the archive (`state` valid/invalidated); entities via
    `_entity_rows_for_units_sql … ORDER BY canonical_name` (a list here, not a string; observations with no
    direct entities inherit their sources'); keys `id, text, context, date, type, mentioned_at,
    occurred_start, occurred_end, entities, document_id, chunk_id, tags, metadata, observation_scopes, state,
    invalidation_reason, invalidated_at, edited_at, consolidated_at, consolidation_failed_at`; observations add
    `history: []` and, when sourced, `source_memory_ids` + `source_memories[{id,text,type,context,
    occurred_start,mentioned_at}]` ordered `mentioned_at DESC NULLS LAST` (**no tie-break** → equal
    `mentioned_at` order is heap order; Go gets the same order only on the same DB state — note for 14 §5).
  - `list_entities(bank, search, tags, tags_match, tag_groups, limit, offset)`: unfiltered: `canonical_name
    ILIKE %s%`, `COUNT(*)`, page `ORDER BY mention_count DESC, last_seen DESC, id ASC`; item `{id,
    canonical_name, entity_kind, mention_count, first_seen, last_seen, metadata}`. With a tag filter:
    counts/dates recomputed from `visible_entity_mentions_sql` (direct postings of tag-visible memories
    `UNION` observation→source postings for observations with no direct postings; `seen_at =
    COALESCE(occurred_start, mentioned_at, event_date)`), with a ≤5000-postings narrowing hint for searches.
    `visible_entity_mentions_sql`/`visible_entity_stats_sql` are also used by entity detail and the graph view.
  - All timestamps rendered with Python `datetime.isoformat()` (`YYYY-MM-DDTHH:MM:SS[.ffffff]+00:00`;
    microseconds omitted when zero) — Go needs one shared formatter for this.
- Importers: `memories/pg/engine_curation.py` → `postgres.py` → `memory_engine.py` (`list_memory_units`,
  `get_memory_unit`, `list_entities`, entity detail, graph), MCP `list_memories`/`get_memory` (02 §3).
- Decision: **port** (phase 1: Hermes and MCP read memories; entities phase 3 per 12).
- Go LOC: ~550 (`internal/store/pg/curation`).

### `engine/memories/pg/counts.py` (310)
(12 §4 lists these as sources of bank stats/timeseries; SQL details here.)
- `consolidation_freshness`: one scan `MAX(consolidated_at), MAX(updated_at), COUNT(*) FILTER (pending:
  consolidated_at IS NULL AND consolidation_failed_at IS NULL AND fact_type IN (experience, world)),
  COUNT(*) FILTER (failed: consolidation_failed_at IS NOT NULL AND same types)`; used by stats and by reflect
  freshness (06 §6.1 step 8 — enters the `search_observations` tool result, so the LLM request).
- `has_pending_consolidation`: same predicate, `ORDER BY created_at DESC LIMIT 1`.
- `link_counts`: `GROUP BY link_type` over `memory_links`, plus a derived `entity` count
  `SUM(n * LEAST(n-1, 10))` over per-entity posting counts (entity links are not stored); `entity` key added
  only when > 0, after the stored types (dict order = SQL group order, which has no ORDER BY → Go must emit
  JSON object keys in the same order or the comparison must be key-order-insensitive).
- `document_memory_counts(bank, ids)`: `GROUP BY document_id`.
- `memories_timeseries`: **correction to 12 §4.2**: bucket expr is `created_at` or `COALESCE(<field>,
  created_at)`, and the SQL is `date_trunc('<trunc>', <expr> AT TIME ZONE 'UTC')` with `<expr> >= $2`,
  `GROUP BY bucket, fact_type ORDER BY bucket`, optional tag-group clause from `$3`.
- `observation_scope_counts(bank, limit, offset, tag_groups)`: tags of observations grouped, each tag array
  sorted (`ARRAY(SELECT unnest(tags) ORDER BY 1)`, null → `{}`), summed, `ORDER BY count DESC, scope`, paged,
  with total from the same CTE (`LEFT JOIN page ON TRUE`, so an empty page still returns total).
- Importers: `pg/documents.py`, `memories/postgres.py` → engine stats, reflect freshness, observation scopes.
- Decision: **port** (all are API-visible).
- Go LOC: ~200.

### `engine/memories/pg/banks.py` (150)
- Purpose: bank-list SQL lifted from `retain/bank_utils.py` (11 §2.8 calls the order "SQL not read").
  - `create_bank_vector_indexes` → `ops.create_bank_vector_indexes` (03 §2.2).
  - `list_bank_rows(where_clause, params)`: `SELECT b.bank_id, name, disposition, mission, created_at,
    updated_at, d.last_document_at (MAX(documents.created_at)), d.last_document_write_at
    (MAX(documents.updated_at)), (SELECT MAX(m.updated_at) FROM memory_units m WHERE m.bank_id=b.bank_id) AS
    last_fact_at FROM banks b LEFT JOIN (… GROUP BY bank_id) d … <where> ORDER BY b.bank_id`.
  - `bank_page_rows(bank_ids, sql_owned)`: same columns for the named **memory** banks (`b.kind='memory'`),
    `memory_units` joined only for `sql_owned` banks, else `NULL::timestamptz AS last_fact_at`; no ORDER BY
    (the caller orders — see `bank_utils.list_banks_page`, which was read for this run but whose ordering
    should be pinned by a test).
  - `bank_fact_counts(bank_ids)`: `COUNT(*) GROUP BY bank_id`.
- Importers: `memories/postgres.py` ← `retain/bank_utils.py` (list banks, bank page, fact counts),
  `config_resolver.py`.
- Decision: **port**.
- Go LOC: ~90.

### `engine/memories/pg/admin.py` (252)
- Purpose: operator SQL, none on a request path: consolidation backlog/failed gauges for `/metrics`
  (`SET LOCAL enable_seqscan = off` then `COUNT(*)` of unconsolidated experience/world, optionally per bank),
  `capped_memory_counts` for vector-index sizing, and admin-CLI helpers (`count_rows`, `truncate_tables`,
  `move_bank_id` for rename-bank, file-key listing/repointing, `sweep_orphan_observations` for repair-bank,
  `rebuild_observation_search_vectors`).
- Importers: `memories/postgres.py` ← `metrics.py`, `vector_index_health.py`, `admin/cli.py`.
- Decision: **defer** with the admin CLI (12 §8, "later") and with the metrics gauges (§9 below).
- Go LOC: ~150 when ported.

## 7. Search / list helpers

### `engine/time_filter.py` (140)
- Purpose: one whitelist + SQL builder for the time window of the two list surfaces.
  `MEMORY_TIME_FIELDS = created_at, updated_at, mentioned_at, occurred_start, occurred_end`;
  `DOCUMENT_TIME_FIELDS = created_at, updated_at`. `validate_time_window`: field not allowed →
  `ValueError("Invalid time_field '<f>': expected one of a, b, …")`; `end_date <= start_date` →
  `ValueError("Invalid time window: end_date must be after start_date.")`. `build_time_clause`: nothing given →
  empty clause and **no** ordering change; else `column = time_field or default_field`, conditions
  `<col> IS NOT NULL`, `<col> >= $n` (start, inclusive), `<col> < $n` (end, exclusive), `order_by = "<col> DESC,
  id"`. The Literals also drive FastAPI's 422 enum validation on the query parameter.
- Importers: `api/http.py` (Literal types on `/memories/list` and `/documents`), `interface.py`,
  `memory_engine.py`, `memories/base.py`, `pg/curation.py`, `pg/documents.py`.
- Decision: **port exactly** (error strings and the NULL-dropping rule are API behaviour).
- Go LOC: ~60.

### `engine/search/types.py` (255)
- Purpose: recall pipeline dataclasses: `RetrievalResult` (row of one arm: id, text, fact_type, context, dates,
  document_id, chunk_id, tags, metadata, proof_count, optional entity_ids / source_memory_ids / attachment_ids
  carried by non-default stores, per-arm scores similarity / bm25_score / activation / temporal_score /
  temporal_proximity; `from_db_row`), `ArmScores{semantic, keyword}`, `MergedCandidate{retrieval, rrf_score,
  rrf_rank, source_ranks, arm_scores}`, `ScoredResult{candidate, cross_encoder_score(_normalized),
  rrf_normalized, recency=0.5, temporal=0.5, proof_norm=0.5, recency_boost=1.0, combined_score, weight}` with
  `to_dict()` (flattened dict used by the response builder and the tracer), `GraphRetrieval(Timings)`.
  Defaults matter: neutral 0.5 components feed `apply_combined_scoring` (05 §5.3).
- Importers: fusion, reranking, recall_boost, retrieval, tracer, `memory_engine.py`, pg recall/link expansion.
- Decision: **port** as plain Go structs inside `internal/recall` (already implied by 05 §10; counted there).
- Go LOC: ~120 (inside 05's estimate).

### `engine/search/trace.py` (198) + `engine/search/tracer.py` (432)
(05 §10 lists `internal/recall/trace` at 600 LOC "not read in detail".)
- Purpose: `SearchTracer` is **always** created by `recall_async` (ME:10288); in `phases_only` mode it records
  only phase timings (`add_phase_metric`) used in the recall log line. With `trace=true` it also records query
  embedding, temporal constraint, entry points, node visits, per-arm results, RRF merge, rerank, and
  `finalize()` builds the pydantic `SearchTrace` (`query{query_text, query_embedding, timestamp =
  _recall_scoring_now(question_date), budget, max_tokens, tags…}`, `entry_points`, `visits`, `phase_metrics`,
  `retrieval_results`, `rrf_merged`, `reranked`, `summary{…, total_duration_seconds}`) returned as the recall
  response's `trace` (`to_dict()`). Trace models are also exported from the package root.
- Importers: `memory_engine.py` (recall), `api/http.py` (response typing), `tracing.py`, `__init__.py`.
- Decision: **defer** the payload (debug-only; Hermes never sends `trace=true`; the content is full of
  durations and floats that cannot be compared exactly anyway). Port only the phase timing log in phase 1.
  When ported, keep the key set so the OpenAPI schema stays identical (the schema itself is generated from
  the models and must be in the Go OpenAPI document from day one — 01 §6).
- Go LOC: ~30 now (phase timings), ~450 later.

`engine/search/retrieval.py` (272) is treated as covered: 05 §2 row 2 and §6.1 describe
`retrieve_all_fact_types_parallel` and `resolve_temporal_constraint`; its `tokenize_query` is
`re.sub(r"[^\w\s]", " ", q.lower()).split()` (Unicode `\w`) — Go must use a Unicode-aware class, not `[A-Za-z0-9_]`.

## 8. Extensions

08 §13 already decides: keep the API-key tenant extension, drop `operation_validator` (1658),
`validator_instrumentation` (146), `llm_request` (326), `model_call` (228), `http` (101), `mcp`, `memories`,
`bank_tables`, `context` (168). Checked here: all of those default to "not loaded" (`load_extension` returns
None unless `HINDSIGHT_API_<SLOT>_EXTENSION` is set; ME:3620-3669), so dropping them changes nothing in the
default deployment. `extensions/__init__.py` (205; re-exports of interfaces), `extensions/base.py` (130;
`Extension` ABC with `set_context`, `on_startup`, `on_shutdown`, `alembic_version_locations`) and
`extensions/context.py` (168; `DefaultExtensionContext.run_migration(schema)` and `get_memory_engine()`) are
the plumbing for those slots → **drop**; Go hard-wires the two tenant modes. The one extension that is
loaded by default is memory defense:

### `extensions/memory_defense.py` (375) (+ `builtin/memory_defense_regex.py`, 57)
- Purpose: Memory Defense contract and the regex redactor used by the default `MemoryDefenseRegexExtension`.
  **Correction to 10 §3.2 "runs on every retain"**: the default extension is always installed, but the
  orchestrator only calls `screen()` when the bank's resolved config `memory_defense` parses to
  `enabled: true` (`orchestrator.py:1851-1856`); the global default is `memory_defense=None`
  (`config.py:6207`) → `DefensePolicy(enabled=False)` → no screening. It is a configurable (per-bank) field.
  - `parse_policy(raw)`: `rules[*].on` non-empty string (any name accepted), `action ∈ {allow, redact, block}`,
    `exclude` list of strings; for `on="sensitive_data"` unknown exclude labels → `ValueError("unknown exclude
    pattern(s) [...]; must be one of [...]")`. ValueErrors become HTTP 422 on the config PATCH.
  - Regex screen: first rule with `on == "sensitive_data"`; `allow` or no match → allow; else decision
    `{action, detector:"sensitive_data", message:"Sensitive data pattern matched: <labels, comma-joined>",
    redacted_content (redact only), matched_types, hits}`. `block` drops the item; non-allow fires a
    `memory_defense.triggered` webhook and an audit entry (orchestrator).
  - `apply_redaction(content, exclude)`: 46 labelled patterns applied **in list order**, each replacing
    matches with `[REDACTED:<label>]`; `matched_types` in first-match order; `hits` = `{detector, preview}`
    per match with `preview` = `[redacted]` (<6 chars), `xx...yy` (6–15), `xxxx...yyyy` (>15). `credit_card`
    is special: candidates must pass Luhn (not all-same digits) and must not overlap a UUID found within ±36
    chars; a rejected candidate restarts the search at `start+1`.
- Importers: `memory_engine.py` (load + `parse_policy` validation of bank config), `retain/orchestrator.py`.
- Decision: **port** (it is bank-config surface: validation errors and, when a bank enables it, the stored
  text). Go risk: the patterns use lookbehind `(?<![A-Za-z0-9_])`, `(?<!\d)`, `(?<!\d\.)` and lookahead,
  which Go's RE2 `regexp` does not support, and Python `\d`/`\s` are Unicode-aware. Options: (a)
  `github.com/dlclark/regexp2` (backtracking, supports lookarounds; check `\d` semantics with
  `RegexOptions` — it defaults to Unicode digits like .NET), or (b) RE2 patterns without the guards plus
  explicit boundary checks around each match in Go code. (b) is safer for byte-equality but needs a
  differential fuzz against Python `apply_redaction` (pure function — add to the 04 §11 fuzz list).
  If familyclaw banks never enable the policy, porting can wait until phase 2, but `parse_policy`
  validation must exist from phase 1 because the config PATCH accepts the field.
- Go LOC: ~300 (patterns + Luhn + UUID guard + boundary checks + policy parse).

## 9. Observability, process utilities

### `metrics.py` (1424)
- Purpose: OpenTelemetry metrics with a Prometheus reader, served at `GET /metrics` (http.py:5100, rendered in a
  thread; `prometheus_client.generate_latest`). Initialised at app startup (http.py:4508); on failure a no-op
  collector. Instruments (OTel names; Prometheus exposes them with `.`→`_` and unit/`_total` suffixes):
  `hindsight.operation.{duration,total}`, `hindsight.llm.{duration,calls.total,tokens.input,tokens.output,
  tokens.cached_input,tokens.thoughts}`, `hindsight.http.{duration,requests.total,requests.in_progress}`,
  `hindsight.retain.{documents.total,phase.duration,phase.calls}`, `hindsight.recall.phase.duration`,
  `hindsight.async_operations`, `hindsight.consolidation.{backlog,failed,batch_failures}`,
  `hindsight.db.pool.{size,idle,min,max,waiting,acquire_wait}`, `hindsight.event_loop.{lag,stalls,
  stall_duration}`, `hindsight.process.{cpu.seconds,memory.bytes,open_fds,threads}`, validator/knowledge phases.
  Explicit histogram bucket views for operation/LLM/HTTP durations; per-bank and per-tenant labels; outcome
  classification `OperationOutcome` from exception type.
- Importers: `api/http.py`, `api/observability.py` (HTTP labels, 01 §3.5), `worker/poller.py`, `worker/main.py`,
  every provider (`record_llm_call`), `extensions/validator_instrumentation.py`.
- Decision: **defer, keep the route**. `/metrics` is in the route inventory and the OpenAPI document, so Go
  serves it from phase 1 (`prometheus/client_golang`, HTTP + operation + LLM counters/histograms first).
  Metric names/labels are not compared by any gate; if familyclaw scrapes them (open question), port the
  names used by `reference/monitoring/grafana` dashboards first.
- Go LOC: ~150 phase 1, ~500 full.

### `metrics_multiworker.py` (206)
- Purpose: with `--workers N` and `METRICS_WORKER_LABEL=true` (default false), each uvicorn worker claims a slot
  via `flock`, writes its exposition to a shared dir, and `/metrics` merges all live workers with an
  `api_worker` label.
- Importers: `api/http.py`.
- Decision: **drop** (one Go process; `--workers` maps to nothing).
- Go LOC: 0.

### `tracing.py` (737)
- Purpose: OpenTelemetry tracing (OTLP HTTP export, off unless `OTEL_TRACES_ENABLED`): operation spans,
  GenAI-convention LLM spans with prompts/completions (`LLMSpanRecorder`), task trace-context propagation
  through `async_operations.task_payload` (`inject/extract_task_trace_context`), a bank-id span processor.
  It also owns `CompositeSpanRecorder` — the fan-out every provider calls after each LLM call
  (`get_span_recorder().record_llm_call(...)`); `llm_trace.py` (08 §10, writes `llm_requests`) and the
  model-call extension register on it.
- Importers: all providers, `llm_trace.py`, `decision_model.py`, `api/http.py`, `worker/main.py`, `mock_llm.py`.
- Decision: **port only the fan-out** (an `LLMCallObserver` list in `internal/llm`, feeding `llm_requests` and
  metrics); **defer** OTel export. Verified: `inject_task_trace_context` returns early when tracing is off
  (tracing.py:395), so `task_payload` JSON never carries a trace key in the default deployment.
- Go LOC: ~40 now; ~300 for OTel later.

### `profiling.py` (208), `loop_lag.py` (91), `http_probe.py` (109)
- `profiling.py`: `HINDSIGHT_API_PROFILE='{"every":60,"top":20}'` → periodic cProfile + per-thread CPU table
  written to the log. `loop_lag.py`: asyncio lag probe (`LOOP_LAG_REPORT_SECONDS`, `LOOP_LAG_METRIC`, both off).
  `http_probe.py`: stdlib-only `curl -sf` replacement used by the standalone Docker image's start script.
- Importers: `main.py`/`server.py`/`api/http.py`/`config.py` (profiling, loop lag); none in-package (probe).
- Decision: **drop** all three (Go: `net/http/pprof` behind a flag if wanted; no event loop; the Docker image
  can probe with the Go binary itself). Accept and ignore the env vars so configs stay valid.
- Go LOC: 0.

### `utils.py` (91)
- Purpose: `configure_stdio` (UTF-8 stdout on Windows), `detect_container_runtime` / `warn_if_container_default_
  worker_id` (warns when the worker id defaults to a container hostname), `mask_network_location(url)` (masks
  credentials in a URL for logs/banner).
- Importers: `main.py`, `config.py`, `migrations.py`, `api/http.py`, `worker/main.py`, `memory_engine.py`,
  `openai_compatible_llm.py`, `tei_retry.py`, `temporal_language_detection.py`, `banner.py`, `admin/cli.py`.
- Decision: **port `mask_network_location` only** (used wherever a URL is logged or put in an error).
- Go LOC: ~20.

## 10. Remaining small or already-decided files (decision only)

| File | Lines | Purpose | Decision |
|---|---|---|---|
| `engine/tei_retry.py` | 118 | retry timing for TEI embeddings/reranker clients (Retry-After parsing, cap 5 s, 50 % jitter, idle-socket OSError retry) | **drop** with the TEI providers (08 §9, 05 §5.4) |
| `engine/remote_retry.py` | 273 | shared `jittered_backoff = min(ib·2^a, mb)·uniform(0.8,1.2)` and `status_code_of` for remote providers | **port** (formula already in 08 §3.3; ~60 LOC in `internal/llm`) |
| `engine/vector_index_health.py` | 510 | per-bank vector index coverage when `VECTOR_INDEX_MIN_ROWS > 0` (default 0 → module inert); `vector_index_maintenance` operation, `CREATE/DROP INDEX CONCURRENTLY` | **defer**; Go rejects a non-zero `VECTOR_INDEX_MIN_ROWS` at startup (03 §2.2) |
| `engine/retain/timing.py` | 220 | per-phase seconds + round-trip counts for the retain log line and `hindsight.retain.phase.*` metrics | **defer** (logging only; ~50 LOC when metrics land) |
| `engine/storage/__init__.py`, `base.py`, `postgresql.py`, `gcs.py` (+ `s3.py`, `azure.py`) | 158 + 250 + 374 + 92 | file storage for attachments / original files; keys `tenants/<schema>/banks/<bank>/…`; native bytea chunks in `file_storage` | **defer** with attachments and file retain (03 §6.1); document delete must still not fail when `file_storage_key` is null |
| `engine/providers/gemini_cache.py` | 300 | Gemini `CachedContent` prompt-prefix cache | **defer** (optional per 08 §5; off unless Gemini + caching) |
| `engine/decision_rerank_interface.py` | 438 | typed "System One" decision-model rerank protocol | **drop** with the decision model (09 P.DECISION, provider default `none`) |
| `engine/search/decision_reranker.py` | 228 | decision-model reranker | **drop** (same) |
| `alembic/_dialect.py` | 42 | `run_for_dialect` dispatcher for migrations | **drop** (Go embeds the final schema, 03 §5) |

## 11. Summary for the planner

New Go work found by this pass (not counted in notes 01–15): bank aliases ~200, bank caches/stats cache ~240,
bank_life ~60, db utils/budget ~150, httpx plumbing ~120, document history ~220, page markdown ~130, operation
metadata ~150, refresh types ~200, graph maintenance job + entity prune ~250, curation SQL ~550, counts SQL
~200, bank list SQL ~90, time filter ~60, memory defense ~300, metrics phase 1 ~150, small bits (version,
mask URL, LLM fan-out, cache affinity, connect timeout, remote retry) ~280. Total ≈ **3 300 Go LOC**, of which
llm_interface (~200), search types (~120) and cache affinity (~70) overlap estimates already made in 05/08.

Corrections to earlier notes:
1. 10 §3.2: memory defense is installed by default but **inert** unless a bank's `memory_defense` config is
   enabled (`config.py:6207` default None; `orchestrator.py:1851-1856`).
2. 12 §4.2: timeseries SQL is `date_trunc('<t>', COALESCE(<field>, created_at) AT TIME ZONE 'UTC')` (plain
   `created_at` for that field), `ORDER BY bucket`.
3. 05 §10 "trace 600 LOC": the tracer always runs for phase timings; only the `trace=true` payload can wait.

Additions for the determinism notes (14): `DocumentEvent.created_at` is Python wall clock written into
`async_operations.result_metadata`; `bank_stats_cache` hits depend on wall time (TTL 0 or ignore the table in
exact mode); `get_memory_unit` source memories have no ORDER BY tie-break; `link_counts` JSON key order
follows an unordered `GROUP BY`; `entities.mention_count` is decremented by `release_entity_postings` on every
delete/replace.

New Go risk: memory-defense patterns need lookbehind/lookahead and Unicode `\d` (not in RE2).
