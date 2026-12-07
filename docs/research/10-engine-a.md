# 10 — memory_engine.py, part A (lines 1–8500) + interface.py + response_models.py

Source: `reference/hindsight-api-slim/hindsight_api/engine/memory_engine.py` (Hindsight 1.3.0, pin 47831d5).
All `file:line` references are to that file unless another file is named. "ME" = memory_engine.py.

## 0. Summary

- ME is 25,270 physical lines, 15,594 executable lines (ast-based: blank lines, `#` comments and docstrings removed). Part A (1–8500) has 5,112 executable lines.
- Part A is not where recall, reflect, banks, documents or mental-model CRUD live. Those start after 8500 (recall_async 9727, delete_bank 12575, refresh_mental_model 19700, reflect_async 16299, submit_async_retain 24182). Part A holds:
  1. module-level pure helpers (the main input for differential fuzzing),
  2. the `MemoryEngine.__init__` LLM/extension wiring,
  3. tag-scope authorization helpers,
  4. the worker task handlers and the `execute_task` dispatcher with its retry/defer classification,
  5. webhook delivery,
  6. the `async_operations` lifecycle SQL (complete/fail, parent aggregation, outcome metadata),
  7. `initialize`/`close`/`health_check`,
  8. the retain entry point (`retain_batch_async` → token splitter → `_retain_batch_async_internal` → `orchestrator.retain_batch`).
- No LLM call is made directly in Part A, apart from the startup `verify_connection` probes (1048–1074). Every extraction LLM call is in `retain/orchestrator.py`, reached through `_retain_batch_with_append_retry` (8442).
- With the Go scope from the brief (only API-key auth, no operation validator, Postgres+pgvector only, no store-owned memories extension), roughly 40% of Part A becomes a no-op or is dropped. The in-scope rest ports to about 4.5–5.5k Go LOC plus about 3k LOC of tests (see §12).

## 1. Section map

| Lines | Responsibility | Target Go package | Notes |
|---|---|---|---|
| 1–158 | imports | — | |
| 160–221 | contextvars: `_bank_template_import_authorization`, `_nested_operation_authorized`, `_tag_scopes_suspended` | `internal/authz` (context keys) | Go: `context.Context` values. |
| 194–205 | constants `_EMBEDDINGS_DOWN_DEFER_SECONDS=60`, `_PAGE_RRF_K=60`, `_PAGE_RRF_NORM=61.0` | `internal/pages`, `internal/tasks` | RRF norm is used in part B page search. |
| 228–281 | page body helpers `_is_unwritten_body`, `_page_index_text`, `_page_snippet` (`PAGE_SNIPPET_CHARS=280`) | `internal/pages` | pure |
| 288–324 | MM history kind, `_MM_REFRESH_PAUSED_SQL`, `_REFRESH_AUTOMATIC_KEY="_automatic"`, `_REFRESH_MODE_KEY="_mode"`, `refresh_serialization_key` → `"mental_model:{id}"` | `internal/mentalmodels` | serialization_key format is a DB contract |
| 331–369 | `_bind_bank_id` decorator (contextvar `_current_bank_id`, recall phase metric) | `internal/engine` middleware | Go: pass bankID in ctx |
| 372–392 | `count_tokens`, `_shared_document_id`, `_CURATION_EVENT_KINDS` | `internal/tokens`, `internal/retain` | |
| 395–466 | `_json_default`, `_PROTECTED_TABLES`, consolidation backoff constants, `_SUBBATCH_CANCEL_SETTLE_SECONDS=30`, `_LLM_PROBE_TIMEOUT_SECONDS=10`, `_AUTH_ERROR_MARKERS` | various | |
| 463–509 | `_iso_or_none`, `_occurrences_for_chunk`, `_is_auth_error` | `internal/llm/health` | |
| 511–627 | dataclasses `LlmOperationHealthInfo`, `BankLlmHealthInfo`, `MentalModelPage`, `DirectivePage`; `_consolidation_retry_backoff_seconds`; exceptions `UnqualifiedTableError`, `VisionNotSupportedError` (422), `RetainOperationConflictError` (409), `InvalidRetainRequestError` (400), `MentalModelRefreshError(outcome, reason, retryable)` | `internal/engine/errors` | HTTP status mapping lives in api layer |
| 629–679 | `validate_sql_schema` (regex check for unqualified table names) | **drop** | Only exported from `engine/__init__.py:15,53`; no runtime caller (grep). |
| 682–857 | late imports, `RecallReranking = Literal["cross_encoder","rrf","interleave"]` (851) | `internal/recall` | |
| 860–1030 | `_LLMCallDefaults`, `BankFileStream`, `ByteStreamCounter`, `_member_to_llm`, `_member_call_defaults`, `_build_llm` (multi-LLM chain) | `internal/llm/config` | |
| 1032–1114 | `verify_llm_connections` (parallel probes, dedup by provider/model/base_url), `validate_retain_batch_support` | `internal/llm/config` | the only LLM calls in part A |
| 1117–1151 | `_audit_summary`, Oracle error helpers | audit → `internal/audit`; Oracle → **drop** | |
| 1153–1228 | `_SubBatch`, `_RetainGroup`, `_RetainExecutionResult`, `_RetainChunkingConfig` | `internal/retain/split` | |
| 1231–1357 | `_pack_native_chunks`, `_NativeChunkSpan`, `_span_of_native_chunks`, `_rejoin_native_chunks` | `internal/retain/split` | pure, fuzz target |
| 1360–1409 | `ScreenedDocumentBody`, `_screen_document_body`, `_sha256_windowed` | `internal/retain/split` | calls `redact_document_body` + `_sanitize_text` |
| 1412–1628 | `_RawSubBatch`, `_iter_raw_sub_batches`, `iter_sub_batches` | `internal/retain/split` | **core splitter**, fuzz target |
| 1631–1688 | `_split_contents_into_async_children` | `internal/retain/split` | used by submit_async_retain (24299) |
| 1691–1792 | `_is_invalid_embedding_dimension_error`, `_entity_map_from_results`, `_is_foreign_key_violation`, `_TASKS_BOUND_TO_BANK`, `_is_non_retryable_task_error` | `internal/tasks/classify` | |
| 1795–1922 | `_MAX_CANDIDATE_REDRAFTS=3`, `DEFAULT_MENTAL_MODEL_REFRESH_BUDGET=Budget.MID`, `_resolve_thinking_budget`, `_resolve_reranker_max_candidates`, `_resolve_reranking`, `utcnow`, `_recall_scoring_now`, `_check_directive_priority`, `_truncate_query_to_token_limit` | `internal/recall/params` | pure, fuzz target |
| 1924–1976 | `_TimeseriesPeriodConfig` + `_MEMORIES_TIMESERIES_PERIODS`, `MemoryTimeseriesBucketData`, `_ChunkSlot`, `_iso_or_passthrough` | `internal/stats`, `internal/recall` | |
| 1979–2023 | `SearchRequest` (all recall parameters) | `internal/recall` | Go struct |
| 2026–2068 | `RefreshTagFiltering`, `PageTagFilter` (+ SQL clause, matches) | `internal/mentalmodels`, `internal/pages` | |
| 2071–2114 | `_DELTA_GATE_MAX_CONCURRENT=8`, `_DeltaGate`, `_MentalModelScopeWatermark` | `internal/mentalmodels/refresh` | |
| 2117–2343 | `_resolve_refresh_tag_filtering`, `_scope_mental_model_trigger`, `_refuse_tags_outside_scope`, `_page_rows_in_tag_scope`, `_prune_page_rows`, `_page_tree_sort_key`, `_mental_model_stale_scope`, `_mm_row_field`, `_backs_page_sql`, `_mental_model_stale_scope_from_row` | `internal/mentalmodels/scope`, `internal/pages/tree` | pure, fuzz target |
| 2346–2490 | `_count_retrieved_facts`, `_WINDOW_BOUNDED_TOOLS`, `_summarize_refresh_tool_calls`, `_renamed_scopes`, `_operation_details`, `_delta_failure_reason` | `internal/mentalmodels/refresh`, `internal/operations` | |
| 2493–2660 | `_MentalModelRefreshRun` (+`to_trace`, calls `datetime.now(UTC)`), `ResolvedDispositionMission`, `_overlay_bank_config_disposition_mission`, `_MemoryEditPlan`, `_MemoryRevertPlan`, `PagesExport*`, `KEEP_PARENT` | split by domain | |
| 2663–2749 | `_resolve_memory_attachments`, `_observation_attachment_refs`, `_provider_default_base_url` | attachments → **defer**; base URL → `internal/llm/config` | |
| 2752–2968 | `_GRAPH_ENTITY_NEIGHBORS_PER_UNIT=10`, `_GRAPH_LINK_STYLE`, `_assemble_graph_data` | `internal/graphview` | pure, fuzz target (graph endpoint) |
| 2971–3686 | `MemoryEngine.__init__` | `internal/engine` (wiring), `internal/llm/config` | §3 |
| 3687–3727 | properties, `_resolve_bank_audit_enabled` | `internal/engine` | |
| 3729–4131 | authz: `_validate_operation`, `_tag_scope`, `_authorize_bank_read`, `_memory_in_tag_scope`, `_lookup_memory`, `_document_in_tag_scope`, `_write_tag_scope`, `_refuse_unwritable`, `_require_writable`, `_check_retain_writes`, `_refuse_unwritable_label_tags`, `_refuse_unwritable_scopes`, page-tree scope checks, `_refuse_bank_wide_if_scoped`, `_directive_visible`, `_directive_writable`, `_authenticate_tenant` | `internal/authz`, `internal/tenant` | without a validator, everything except `_authenticate_tenant` is a no-op (§4) |
| 4133–4550 | transfer handlers: import_documents, export_documents, export_bank, import_bank, clone_bank, archive cleanup, `purge_expired_export_archives` | `internal/transfer` | **later/partial** (brief) |
| 4552–4668 | `_handle_batch_retain`, `record_document_file` | `internal/tasks/handlers` | in scope |
| 4670–4858 | `_handle_file_convert_retain` | **defer** (file parsers) | |
| 4860–4937 | `_handle_consolidation`, `_handle_graph_maintenance` | `internal/tasks/handlers` | thin delegators |
| 4939–5199 | `_resolve_min_refresh_interval`, `_defer_refresh_within_min_interval`, `_handle_refresh_mental_model` | `internal/tasks/handlers`, `internal/mentalmodels` | |
| 5201–5497 | `execute_task`, `_execute_task`, `_dispatch_task` | `internal/tasks/dispatch` | §5 |
| 5499–5629 | `on_task_wall_timeout`, consolidation/refresh webhook firing | `internal/tasks`, `internal/webhooks` | |
| 5631–5716 | retain outbox callback + factory | `internal/webhooks/outbox` | |
| 5718–5837 | `_update_webhook_delivery_metadata`, `_handle_webhook_delivery` | `internal/webhooks/delivery` | §7 |
| 5839–6423 | operation lifecycle: delete, `_check_op_alive`, `_write_operation_progress`, `_mark_operation_failed`, `_mark_operation_completed`, outcome/failure metadata writers, `_mark_operation_completed_and_fire_webhook`, `_maybe_update_parent_operation` | `internal/operations` | §6 |
| 6425–6470 | `_run_pg_migrations`, `_migrate_base_schema` | **drop** (no migrations); replace with a schema-version check | |
| 6472–6895 | `initialize` | `internal/engine` | §8 |
| 6897–6953 | backend getters, `_store_read_conn` | `internal/db` | |
| 6955–7012 | `health_check`, `_pool_health_stats` | `internal/engine` | |
| 7014–7118 | `close`, `wait_for_background_tasks` | `internal/engine` | |
| 7120–7198 | `_format_readable_date`, `retain` (sync wrapper), `retain_async` | `internal/retain` | |
| 7200–7548 | `retain_batch_async` | `internal/retain/entry` | §9 |
| 7550–7698 | `_build_retain_hook_results`, `_submit_post_insert_maintenance`, `_submit_vector_index_maintenance_quietly` | `internal/retain/entry` | |
| 7700–7728 | `_resolve_retain_config`, `_retain_chunking_config` | `internal/retain` | |
| 7730–8263 | `_run_retain_execution` (splitter loop, concurrency, outbox deferral) | `internal/retain/entry` | §9 |
| 8265–8283 | `_db_semaphore_for` | `internal/retain` | |
| 8285–8490 | `_retain_batch_async_internal`, append-conflict retry | `internal/retain/entry` | |
| 8492–8500 | start of `export_documents_async` | transfer | |

Where the `MemoryEngineInterface` methods live in ME (only 2 of 29 are in part A): health_check 6955, retain_batch_async 7204, recall_async 9727, reflect_async 16299, list_banks 16137, get_bank_profile 15255, ensure_bank_profile 15284, get_bank_config 15573, update_bank_config 15584, reset_bank_config 15616, update_bank_disposition 16073, set_bank_mission 16105, delete_bank 12575, list_memory_units 14173, get_graph_data 13809, list_documents 14320, get_document 11715, delete_document 11783, get_chunk 14510, list_entities 17009, get_bank_stats 17409, get_bank_freshness 17527, check_bank_llm 17590, get_entity 17739, list_operations 22782, cancel_operation 23079, delete_operation 23322, update_bank 23385, submit_async_retain 24182.

Helpers that part A calls but that are defined in part B: `_ensure_bank_exists` 15403, `_validate_retain_update_modes` 24156, `_carry_document_tags_onto_appends` 24123, `_supersede_by_newer_retain_of_same_document` 23777, `_find_other_pending_consolidation` 23741, `_mark_operation_superseded` 23811, `_record_mental_model_refresh_failure` 20560, `_retain_attachment_info` 8783, `_discard_unreferenced_attachments` 8827, `_reclaim_orphaned_attachments` 9185, `_document_attachment_keys` 9213, `submit_async_consolidation` 24600, `submit_async_graph_maintenance` 24670, `submit_async_vector_index_maintenance` 24763, `_handle_vector_index_maintenance` 24900, `_mental_model_refresh_llm_config` property 16232, `_KP_PAGE_SELECT` 20885, `_kp_join` 20895.

## 2. Pure module-level algorithms (exact)

All of these are pure or nearly pure and should be the first differential-fuzzing targets (ladder level 4).

### 2.1 Page helpers
- `_is_unwritten_body(c)` = `not c or c.strip() in ("", "Generating content...")` (231–244).
- `_page_index_text(name, content)` = `f"{name or ''} {content or ''}"` (251–253). The single space stays even when both are empty.
- `_page_snippet(c)` = `(c or "")[:280].strip() or EMPTY_PAGE_NOTICE` (281). The slice counts **code points** and happens before the strip. `EMPTY_PAGE_NOTICE` comes from `page_markdown.py`.
- Python `str.strip()` strips every `str.isspace()` character, including U+001C–U+001F, U+0085, U+00A0, U+1680, U+2000–U+200A, U+2028/2029, U+202F, U+205F, U+3000. Go `strings.TrimSpace` uses `unicode.IsSpace`, which does **not** include U+001C–U+001F. Go needs a shared `pystr.Strip`.

### 2.2 Retry/backoff
- Consolidation: `min(5 * 2**retry_count, 1800)` → 5,10,20,40,…,1280,1800,… (560–565).
- Generic task: `retry_count < worker_max_retries (3)` → retry at `now + worker_task_retry_backoff_seconds (60)` (5485–5491; defaults in `config.py:2363-2364`).
- Webhook: `RETRY_DELAYS=[5,300,1800,7200,18000]`, `MAX_ATTEMPTS=6` (`webhooks/manager.py:22-23`). Permanent failure when `retry_count >= 5`; otherwise delay `RETRY_DELAYS[min(retry_count, 4)]` (5825–5837).
- Append conflict: up to `_APPEND_CONFLICT_ATTEMPTS=3`, sleep `random.uniform(0.05,0.25)*attempt` (8422, 8485, 8201).
- Outbox shed: `_OUTBOX_UNAVAILABLE_ATTEMPTS=5`, sleep `uniform(0.5,1.0)*2**(attempt-1)` (8426, 8248).

### 2.3 `_is_auth_error` (487–508)
Walk at most 6 links of `__cause__ or __context__`, skipping cycles. Return true if any link has `status_code` or `code` in {401, 403, "401", "403"}. Otherwise join `str()` of every visited exception with spaces, lowercase it, and look for any substring of `_AUTH_ERROR_MARKERS` (448–460). Go: `errors.Unwrap` chain plus a typed status interface.

### 2.4 `_resolve_thinking_budget(config_dict, budget, max_tokens)` (1807–1837)
`budget=None` → MID.
- `recall_budget_function == "adaptive"`: `raw = round(max_tokens * ratio)` with ratios low .025 / mid .075 / high .25. Clamp to `[recall_budget_min=20, recall_budget_max=2000]`.
- Otherwise (fixed): low 100 / mid 300 / high 1000, `int()`.
- **Python `round()` rounds half to even.** Go must use `math.RoundToEven`, not `math.Round`. Example: max_tokens=4100, mid → 307.5 → 308 (both); max_tokens=100 at ratio .025 → 2.5 → 2 (Python) vs 3 (`math.Round`). The clamp hides small cases, but large adaptive values can still differ. Also the float product itself (e.g. `4096*0.075`) must use IEEE doubles in the same operation order.

### 2.5 `_resolve_reranker_max_candidates` (1840–1855)
Use the per-level override when it is > 0, otherwise the flat `reranker_max_candidates`. `budget=None` → MID.

### 2.6 `_resolve_reranking` (1858–1867)
`"cross_encoder"` together with `enable_reranking` false (default true) → `"rrf"`. Everything else passes through. Production has reranking OFF, so recall always runs `"rrf"` on familyclaw.

### 2.7 `_recall_scoring_now(question_date)` (1875–1881)
None → `datetime.now(UTC)` (**wall clock enters recall scoring**: recency boosts). A naive date is treated as UTC; an aware date is converted to UTC. Under record/replay this must come from the injected clock, otherwise recall scores differ between runs.

### 2.8 `_truncate_query_to_token_limit(q, max, prefix)` (1902–1921)
Returned unchanged when `max<=0` or `len(q) <= max` (character count shortcut). Otherwise `truncate_to_tokens`, and if `original_tokens <= max` the original is returned; else the truncated text plus a warning log. Default `recall_max_query_tokens=500` (`config.py:2006`). Depends on `token_encoding.py` (another area).

### 2.9 `_check_directive_priority`
Must fit an int32: `-(2**31) <= p <= 2**31-1`, otherwise `ValueError("Invalid priority: …")` (1888–1891; constants in `response_models.py:34-35`).

### 2.10 Timeseries periods (1934–1941)
`1h → ("1 hour","minute",1m,60)`, `12h → ("12 hours","hour",1h,12)`, `1d → ("24 hours","hour",1h,24)`, `7d → ("7 days","day",1d,7)`, `30d → ("30 days","day",1d,30)`, `90d → ("90 days","day",1d,90)`. Used in part B; the SQL uses `now() - interval`.

### 2.11 `_entity_map_from_results(ids_by_unit, names)` (1706–1730)
Keeps the order of `ids_by_unit`. Within each unit: order-preserving dedupe, ids without a name dropped, a unit with no remaining rows omitted (not `[]`). Go must keep insertion order, so a slice of pairs, not a map.

### 2.12 Tag filtering for refresh: `_resolve_refresh_tag_filtering(model_tags, trigger)` (2117–2151)
1. `trigger.tag_groups` set → `(tags=None, match="any", groups=validated)`.
2. Otherwise `match = trigger.tags_match or ("all_strict" if model_tags else "any")`, `tags=model_tags`.
3. When `trigger.scope_tag_groups` is non-empty: groups = existing groups (or a `TagGroupLeaf(tags=tags or [], match)` built from the flat filter, if tags is non-empty or match=="exact"), then the scope groups appended. Returns `(None,"any",groups)`.

`_scope_mental_model_trigger(trigger, tag_scope)` (2154–2179) appends the caller's scope groups that are not already present (structural equality), dumped `by_alias=True`.

### 2.13 `_mental_model_stale_scope(...)` (2245–2309)
`since = last_memory_seen_at or last_refreshed_at`; None → return None ("stale by definition"). A naive `since` is set to UTC. A `trigger` given as a string is JSON-parsed (bad JSON → `{}`). The filter is resolved via 2.12. The result is `MemoryScopeWatermark(key, since, fact_types=trigger.fact_types or [], tags, tags_match = strict_tags_match(m) if tags else m, tag_groups=[strict_tag_group(g)…] or None)`.

### 2.14 Page tree
- `_page_rows_in_tag_scope(rows, scope)` (2192–2223): for each page, mark it and its ancestors in `holds_pages`, and also in `holds_visible` if the page's mm tags satisfy the scope (cycle guard via `seen`). Keep a node if it is in `holds_visible` or not in `holds_pages` (empty folders stay visible), then add the ancestors of every kept node. Output keeps the input row order.
- `_prune_page_rows(rows, filter)` (2226–2236): keep matching pages and their ancestor chain.
- `_page_tree_sort_key = (sort_order is None, sort_order or 0, name or "")` (2239–2242): emulates `ORDER BY sort_order ASC NULLS LAST, name`. Python string comparison is by code point; Go string comparison is by byte, and UTF-8 byte order equals code point order, so they agree. Postgres collation does **not** necessarily agree (this helper exists to do the sort in Python).

### 2.15 `_count_retrieved_facts(tool_trace)` (2346–2376)
Dedupe on `(fact_type, str(id))`; items with no id are always counted. Sources: `returned_memories(tool, output)` (reflect/tools.py), plus `search_observations.observations[].id` → "observation", plus `search_mental_models.mental_models[].id` → "mental-models".

### 2.16 `_summarize_refresh_tool_calls` (2385–2419)
`result_count` = length of the first list-valued key among `memories, observations, mental_models, chunks, results`. `updated_at=created_after` only for the tools `recall` and `search_observations`.

### 2.17 `_renamed_scopes(scopes, old, new)` (2422–2439)
Remaps only when exactly one tag was removed and exactly one added, and only list-valued scopes.

### 2.18 `_operation_details` / `_delta_failure_reason` (2442–2490)
- Details only for `refresh_mental_model` that has an outcome; an unknown enum value → None plus a warning.
- Failure reason: `structured_doc_unreadable | delta_ops_failed | delta_ops_all_skipped` pass through, everything else → `delta_not_applied`.

### 2.19 `_overlay_bank_config_disposition_mission` (2564–2584)
`mission = config.reflect_mission or column`. Each trait is the config value if it is not None, otherwise the column value.

### 2.20 `_resolve_min_refresh_interval(trigger, bank_config)` (4939–4979)
- `trigger.min_refresh_interval_seconds`, if not None → `max(0, int(v))`. A value `int()` rejects → warning, then fall through.
- Otherwise `bank_config["mental_model_min_refresh_interval_seconds"]` (default 0, `config.py:2219`), `or 0`, `max(0, int())`. A bad value → 0.
- Python `int("5")` succeeds, and `int(5.9)` → 5. Go must accept JSON numbers and numeric strings the same way, and must truncate floats toward zero.

### 2.21 `_assemble_graph_data(units, links, unit_entities, total, limit)` (2762–2968)
Fully specified UI payload; order matters.
1. `source_to_observations[src] += [unit.id]` in unit order.
2. `entity_map[unit_id] += canonical_name` in unit_entities row order. A unit with sources and no own entities inherits its sources' entity names, deduped in order.
3. Edge streams, budget `GRAPH_MAX_EDGES` (memories/base.py) **per call** of `add_edges`:
   - Call 1 = `direct_links` (both ends visible) chained with `copied_links`. A link whose source unit has observations is copied onto each observation (target = first observation of `to` if `to` is not visible, else `to`; skipped if the target is not visible or equals the observation). A link whose target unit has observations and whose source is visible is copied to each such observation.
   - Call 2 = `inferred_links` = `semantic_links` (pairs of observations that share a source, `i<j`, weight 1.0) chained with `entity_links` (entities **sorted by number of units ascending, stable**; each unit links to the next ≤10 units; weight 1.0; carries entity_name). Deduped on `(min(a,b), max(a,b), type, entity_name)`.
   - `add_edges` dedupes on the directed `(from,to,type,entity_name)` across both calls. Edge id = `f"{from}-{to}-{type}"`. Colors: temporal `#00bcd4` dashed, semantic `#ff69b4` solid, entity `#ffd700` solid, default `#999999` solid.
4. Nodes: `label = text[:30]+"..."` if `len(text)>30` (code points). `date = event_date.isoformat()` or "". `entities = ", ".join(...)` or "None". Color `#e0e0e0` / `#90caf9` / `#42a5f5` for 0 / 1 / ≥2 entities.
5. Table rows: `context` or "N/A"; `date = event_date.strftime("%Y-%m-%d %H:%M")` or "N/A"; `proof_count` or None (0 → None); `tags` list or []; ISO timestamps.

Go: an ordered map is needed for `entity_to_units` (dict insertion order), and `sort.SliceStable` by length.

### 2.22 LLM chain resolution
- `_member_call_defaults` (962–973): member timeout/max_retries override the op defaults.
- `_member_to_llm` (910–959): a member field, else the global `config.llm_*`. `gemini_safety_settings` comes from the raw config.
- `_build_llm(base, config, prefix, defaults, fallback_prefix="")` (976–1029): a non-retain prefix with strategy mode `metadata` → ValueError. For a prefixed op, empty members inherit the fallback members, else the global ones, and a missing strategy inherits the same way. No strategy or no members → return `base` unchanged. Otherwise `MultiLLMProvider([base, *members], strategy)`.
- `verify_llm_connections` (1032–1074): expands chains into members, dedupes on `(provider, model, base_url)` keeping the first name, probes every member in parallel (`asyncio.gather`) with `wait_for(10s)`. Failures only log a warning.
- `validate_retain_batch_support` (1077–1114): only when `retain_batch_enabled`. Raises RuntimeError for the metadata strategy, or when no member `supports_batch_api()`.

## 3. `MemoryEngine.__init__` (2982–3686)

### 3.1 Resolution order for each op (retain / reflect / consolidation / mental_model_refresh / vlm)
| field | rule (first non-empty wins) |
|---|---|
| provider | ctor arg → `config.<op>_llm_provider` → `memory_llm_provider` (ctor → `config.llm_provider`) |
| api_key | ctor → `config.<op>_llm_api_key` → global. A missing global key with `requires_api_key(provider)` → ValueError (3085–3086). Provider `"none"` forces skip-verification (3082). |
| model | ctor → config op → global |
| base_url | ctor → config op → global (`config.get_llm_base_url() or None`). If None: groq → `https://api.groq.com/openai/v1`, ollama → `http://localhost:11434/v1`, ollama-cloud → `https://ollama.com/v1`, else `""` (3110–3118, 3245–3253, 3355–3363, 3478–3486). |
| reasoning_effort, extra_body, cache_affinity, litellmrouter_config | op value → global |
| default_headers, ollama_num_ctx, service tiers, structured_output_in_prompt, prompt_cache_enabled, codex_home, vertex* | global only |
| timeout / max_retries / initial_backoff / max_backoff | `_op_defaults(prefix)`: `config.<prefix>llm_<field>` if not None, else the fallback op's defaults, else `config.llm_<field>` (3174–3188) |

Special cases:
- **mental_model_refresh** (3392–3470): defaults inherit from reflect, **except the timeout**, which is `config.mental_model_refresh_llm_timeout or config.llm_timeout` (3200–3203). If there is no MM-refresh override group and the timeout matches reflect's → `_mental_model_refresh_llm_override=None`, and the property (16232) resolves to reflect's config on every access. Otherwise a separate config is built with fallback prefix `reflect_`. Its base URL keeps reflect's resolved URL unless the group named its own provider.
- **vlm** (3287–3347): only when any `vlm_*` is set. Each field is the vlm value, else retain's, else global. The base URL uses `_provider_default_base_url(vlm_provider)` when `vlm_provider` was set explicitly. It is deliberately not chained. Without vlm settings, `_vlm_config is _retain_llm_config`. Attachments are deferred, so Go can skip vlm.
- `_llm_client` / `_llm_model` are deprecated aliases of the default base member.

### 3.2 Other ctor state
- `parse_pg0_url(db_url)`: `pg0`, `pg0://name`, `pg0://name:port`, with user/pass/config (3097–3107). **Production uses pg0.** See open question Q1.
- DB pool params from config, `_read_database_url` (postgres only), entity resolver params (`entity_trgm_probe_threshold`, `entity_merge_min_similarity`, `retain_entity_lookup`, …).
- `embeddings = create_embeddings_from_env()`; `query_analyzer = DateparserQueryAnalyzer(languages=config.query_analyzer_languages)`.
- `CrossEncoderReranker(cross_encoder, decision_engine_for)`.
- `_page_index_tasks: set[Task]` (background page-index writes; drained by `wait_for_background_tasks`).
- Task backend: `self._backend.create_task_backend(pool_getter, schema_getter)` unless one is injected.
- `AuditLogger(enabled=raw.audit_log_enabled, allowed_actions, bank_enabled_resolver=self._resolve_bank_audit_enabled)`.
- `LLMTraceRecorder(enabled=llm_trace_enabled, scopes, exclude_scopes, max_chars)`, registered as a span recorder.
- Semaphores: `_search_semaphore = Semaphore(recall_max_concurrent)` (default **32**, `config.py:1946`; the comment at 3577 says 50, which is stale), `_put_semaphore = Semaphore(retain_max_concurrent=4)`, `_store_put_semaphore = Semaphore(retain_store_max_concurrent=16)`.
- `count_tokens("")` preloads the tokenizer vocabulary.
- Extensions: `instrument_operation_validator(validator)`, `tenant_extension or DefaultTenantExtension({})` (single tenant, schema = `config.database_schema`, no auth: `extensions/builtin/tenant.py`). `load_extension("LLM_REQUEST")` (incompatible with `retain_batch_enabled`), `load_extension("MODEL_CALL")`, `load_extension("MEMORY_DEFENSE")`, defaulting to the **built-in `MemoryDefenseRegexExtension`** (3661–3669).
- **Scope note:** "extensions: only API-key auth" must not be read as "no memory defense". The regex defense is the default and runs on every retain (`_screen_document_body` → `orchestrator.redact_document_body`; orchestrator receives `memory_defense_extension`). It is 57 lines (`extensions/builtin/memory_defense_regex.py`) and must be ported.
- Bank stats cache: `DistributedBankStatsCache` (DB table `bank_stats_cache`) on postgres.

## 4. Authorization helpers (3729–4131)

Every scope helper returns None or is a no-op when `self._operation_validator is None`, when `request_context.internal`, or when `_tag_scopes_suspended` is set (3758–3764, 3829–3835). The brief's Go scope has no operation validator, so:
- `_validate_operation` → None; `_authorize_bank_read` → None; `_tag_scope` / `_write_tag_scope` → None.
- `_require_writable`, `_check_retain_writes`, `_require_page_nodes_in_tag_scope`, `_require_page_subtree_writable`, `_refuse_bank_wide_if_scoped`, `_directive_writable` (→ True) all return early.
- Recommendation: Go gets an `authz.Validator` interface with a nil implementation, and every call site keeps its hook point. Port the scope semantics only if a validator is ever needed. Port the pure predicates (`tags_satisfy_groups`, `tags_writable`) with the tags module (another area).

`_authenticate_tenant(rc)` (4085–4131) — must be ported:
- `rc is None` → AuthenticationError("RequestContext is required").
- `rc.internal` or `rc.mcp_authenticated` → keep the current schema contextvar.
- `rc.authenticated_schema` cached → set the schema and return it.
- Otherwise `tenant_extension.authenticate(rc)` → set the schema contextvar and cache it on rc.
- Go: `tenant.Authenticator` returns the schema; the schema travels in `context.Context`. Every SQL call uses `fq_table(name)` = `"<schema>".name` (schema.py, another area).

## 5. Task dispatch (5201–5497)

### 5.1 `execute_task(task_dict)`
1. `@_bind_bank_id("task_dict", key="bank_id")`; OTel parent context extracted from the payload (`extract_task_trace_context`).
2. `_execute_task`:
   - `schema = task_dict.pop("_schema")`. **This mutates the payload**, which matters if the dict is reused for retries; check what the poller passes. Set `_current_schema`.
   - With an `operation_id`: `SELECT status FROM async_operations WHERE operation_id=$1`. A missing row or `cancelled` → return silently. A DB error → log and continue.
   - Types in `_TASKS_BOUND_TO_BANK = {batch_retain, file_convert_retain, import_documents, consolidation, graph_maintenance, refresh_mental_model}` with a bank_id → `bind_job_bank(backend, bank_id)` (bank_life.py, another area). `BankDeletedError` → log and return.
3. `_dispatch_task` runs inside `audit_context(audit_logger, task_type, "system", bank_id, request=task_dict)`.

### 5.2 Handler table
| type | handler | in Go scope |
|---|---|---|
| batch_retain | `_handle_batch_retain` 4552 | yes |
| file_convert_retain | 4670 | defer |
| import_documents / export_documents / export_bank / import_bank / clone_bank | 4133–4483 | later |
| consolidation | 4860 → `consolidation.run_consolidation_job`, then vector index maintenance (grew) | yes |
| graph_maintenance | 4915 → `graph_maintenance.run_graph_maintenance_job` | yes |
| vector_index_maintenance | 24900 (part B) | yes (pgvector only) |
| refresh_mental_model | 5044 | yes |
| knowledge_ingest | knowledge.service | defer |
| webhook_delivery | 5740 | yes |
| unknown | log error, **delete the operation row**, return | yes |

### 5.3 Completion on success (5322–5346)
- `file_convert_retain` marks itself completed.
- `consolidation` → `_mark_operation_completed_and_fire_webhook(result=consolidation_result)` (consolidation.completed event with `observations_created/updated/deleted`).
- `refresh_mental_model` → the same call with `event=mental_model.refreshed`.
- Everything else → `_mark_operation_completed`.

### 5.4 Exception classification (order matters, 5348–5497)
| caught | action |
|---|---|
| `ProviderRateLimitResetError` | `DeferOperation(e.retry_at)` |
| `EmbeddingsUnavailableError` | `DeferOperation(now+60s)` |
| `RetryTaskAt` | re-raise |
| `BankDeletedError` | swallow; audit `dropped` |
| `DeferOperation` | re-raise |
| other, `is_embedding_model_mismatch` | `DeferOperation(now+60s)` |
| other, type in `RATE_LIMIT_DEFERRED_TASKS` and `is_upstream_rate_limit` | re-raise (the poller defers) |
| other, `is_store_backpressure` | re-raise |
| other, `file_convert_retain`, or `knowledge_ingest` with a ValueError | `_mark_operation_failed`, **no raise** |
| other, `_is_non_retryable_task_error` | refresh → failed webhook; consolidation → failed webhook; `_mark_operation_failed`; **no raise** |
| other, consolidation | if another consolidation of this bank is pending → `_mark_operation_superseded` and return. Else fire the "failed" consolidation webhook (**on every transient retry**), then `RetryTaskAt(now + min(5·2^n, 1800))`, retrying forever |
| other | `retry_count < 3` → `RetryTaskAt(now+60)`; else (refresh → failed webhook) re-raise, and the poller marks the operation failed |

`error_message = format_task_error(e)` = `"{ClassName}: {msg}"`, or just the class name when the message is empty (`worker/exceptions.py:4-14`). The Go port must reproduce the **Python class names** in error_message (e.g. `ValueError: …`) for dump equality, or normalize them in the harness. That is a deviation decision.

`_is_non_retryable_task_error` (1764–1792): an FK violation is retryable; otherwise non-retryable when the error is `InvalidRetainRequestError`, asyncpg `IntegrityConstraintViolationError`, an invalid embedding dimension (`"different vector dimensions"`, or the message contains all of "embedding", "dimension", "expected"), `ProviderContentPolicyError`, `ProviderAuthError`, `status_code_of(e) in (401,403)`, or a `MentalModelRefreshError` with `retryable=False`. Go: map pgx `PgError.Code` class 23 (integrity) except 23503 (FK, retryable).

### 5.5 `on_task_wall_timeout` (5499–5550)
- refresh_mental_model → `_record_mental_model_refresh_failure(..., pause_automatic = not stage.endswith((".backoff",".queued")))`, plus the failed webhook when there is an operation_id.
- consolidation → failed webhook. Nothing else.

### 5.6 Handlers in scope (details)
- `_handle_batch_retain` (4552–4638): builds `RequestContext(internal=True, user_initiated=True, tenant_id=_tenant_id, api_key_id=_api_key_id, retry_count=_retry_count, operation_id=_operation_id)`. Without an append item, `_supersede_by_newer_retain_of_same_document(operation_id)` → skip if a newer retain already replaced the document. Calls `retain_batch_async(... fold_members=FoldMemberRef.list_from_payload(_fold_members), outbox_callback_factory=...)`. Then, with `_file_metadata` and exactly one content item, `record_document_file`.
- `_handle_consolidation` (4860–4913): returns `{"memories_processed":0,"skipped":True}` when `llm_config.provider == "none"`. Otherwise `run_consolidation_job(... observation_scopes, pending_refresh_tags, caller_requested)`, then `_submit_vector_index_maintenance_quietly(after="consolidation", grew=True)`.
- `_handle_refresh_mental_model` (5044–5199):
  1. When `_automatic` is set, `_defer_refresh_within_min_interval` runs first: `SELECT last_refreshed_at, trigger FROM mental_models WHERE bank_id=$1 AND id=$2`; interval from 2.20; `due = last_refreshed_at + interval`; `now < due` → `DeferOperation(due, msg)`.
  2. `refresh_mental_model(bank_id, id, mode=task["_mode"], rc)`.
  3. Errors: `MentalModelRefreshError` → write failure metadata and re-raise. `OperationCancelledError` / `ProviderRateLimitResetError` → re-raise. Any other → failure metadata `(refresh_failed_error, unexpected_error)`, `_record_mental_model_refresh_failure(pause_automatic = not is_transient_remote_error(e))`, re-raise the original.
  4. `None` result → `ValueError("Mental model {id} not found in bank {bank}")`.
  5. Outcome metadata; validator hook (no-op in Go); returns `MentalModelRefreshedEventData(mental_model_id, name, outcome)`.

## 6. `async_operations` lifecycle SQL (5839–6423)

Every statement uses `fq_table('async_operations')` and `operation_id = $1::uuid`.

| function | SQL / behaviour |
|---|---|
| `_delete_operation_record` | `DELETE … WHERE operation_id=$1` |
| `_check_op_alive` | `SELECT status …`; alive = row exists and status ≠ cancelled; a DB error → **True** |
| `_write_operation_progress(op, stage, processed, total, detail)` | `SET result_metadata = COALESCE(result_metadata,'{}'::jsonb) \|\| $2::jsonb, updated_at=now()` with `{"progress":{"stage","at":now_iso,["processed"],["total"],["detail"]}}`; errors swallowed |
| `_mark_operation_failed(op, msg, tb)` | in a txn: `UPDATE SET status='failed', error_message=$2, updated_at=NOW() WHERE operation_id=$1 AND status<>'cancelled' RETURNING`. error = `f"{msg}\n\nTraceback:\n{tb}"[:5000]`. On success → `_maybe_update_parent_operation`. **Does not set completed_at.** |
| `_mark_operation_completed(op)` | in a txn: read `result_metadata.extraction_errors_count`. If `fail_on_extraction_errors` and count > 0 → `SET status='failed', error_message="Retain completed with N fact extraction error(s); marked failed because HINDSIGHT_API_FAIL_ON_EXTRACTION_ERRORS is enabled. See result_metadata.extraction_errors_sample for details.", updated_at=NOW(), completed_at=NOW() WHERE … AND status NOT IN ('completed','failed','cancelled')`. Else `SET status='completed', error_message=NULL, updated_at=NOW(), completed_at=NOW()` with the same guard. Then parent aggregation. All errors are logged and swallowed. |
| `_write_retain_outcome_metadata(op, unit_ids)` | read metadata → `RetainExtractionErrors().merge_metadata(md)` → merge `RetainOutcomeMetadata(unit_ids_count=Σlen, extraction_errors_count, extraction_errors_sample).to_dict()` (operation_metadata.py) |
| `_write_refresh_outcome_metadata` | merge `RefreshMentalModelOutcomeMetadata(content_len=len(content) [code points], populated_content = stripped and stripped != "Generating content...", based_on_counts={k: len(v or [])}, delta_ops_applied, delta_ops_skipped, outcome)` |
| `_write_refresh_failure_metadata` | merge `{outcome, failure_reason}` |
| `_mark_operation_completed_and_fire_webhook` | txn: guarded complete → parent aggregation → `webhook_manager.fire_event_with_conn(event, conn, schema)` (outbox row in the same txn). On any exception: a second txn does the guarded complete only, then fires the webhook non-transactionally, **only if this fallback did the transition** |
| `_maybe_update_parent_operation(child, conn)` | see below |

`_maybe_update_parent_operation` (6276–6423), inside the caller's txn:
1. `SELECT result_metadata, bank_id WHERE operation_id=child`. Stop if `result_metadata.parent_operation_id` is missing.
2. `SELECT operation_id … WHERE operation_id=parent AND bank_id=$2 AND status<>'cancelled' FOR UPDATE`. Stop if none.
3. `SELECT status, error_message, result_metadata WHERE bank_id=$1 AND result_metadata::jsonb @> {"parent_operation_id": parent}` — **no ORDER BY**.
4. Not all siblings in {completed, failed, cancelled} → return.
5. Any failed → `status='failed', error_message=_summarise_child_error_messages(siblings)`. That function (`worker/poller.py:285-312`) takes the most common non-empty stripped error via `Counter.most_common(1)`; **ties go to whichever was seen first in the unordered query result → nondeterministic**. Fallback text "One or more sub-batches failed". No completed_at.
6. Else any cancelled → `status='cancelled'`, no error, no completed_at.
7. Else all completed → status completed, merge `RetainOutcomeAggregate().add_metadata(each).to_outcome_metadata().to_dict()`, `completed_at=NOW()`.
8. Errors are re-raised so the txn rolls back.

Allowed transitions written by part A (input for the DB invariants and the TLA+ model): pending/processing → completed | failed (never over cancelled; completed/failed guarded); parent → failed | cancelled | completed only once all children are terminal; `file_convert_retain` → completed in the same txn that inserts the `retain` child.

## 7. Webhook delivery (5740–5837)

Payload keys: `url`, `secret`, `event_type`, `payload`, `_retry_count`, `_operation_id`, `http_config` (`WebhookHttpConfig`: method, headers, params, timeout_seconds), `event_id`.

- Body: `json.dumps(payload).encode()` when the payload is a dict (Python default separators `", "` / `": "`, `ensure_ascii=True`), else `str(payload).encode()`. Go must emit byte-identical JSON to match signatures and body comparisons. Use a `pyjson.Dumps` helper; `encoding/json` differs (no spaces, HTML escaping, different float format).
- Headers, in order: `Content-Type: application/json`, then the user headers (which can override Content-Type), then `X-Hindsight-Event` (forced). Optional `X-Hindsight-Event-Id`, `X-Hindsight-Delivery-Id=_operation_id`. With a secret: `X-Hindsight-Signature = _sign_payload(secret, body)`, `X-Hub-Signature-256` = the same value, `X-Hindsight-Signature-V2 = _sign_payload_v2(secret, body, int(now.timestamp()))` (now dependency).
- Method: GET (body None, params) or POST. Sent through `GuardedWebhookClient` (SSRF allowlist).
- After each attempt: `result_metadata` is **replaced** (not merged) with `{"last_status_code","last_response_body"[:2048 code points],"last_attempt_at":now_iso}`, `updated_at=now()`.
- `WebhookURLError` → metadata (None, None), re-raise (permanent). Other errors → status/body from `UpstreamHTTPError`, retry as in §2.2.

Outbox for retain (5631–5716): one `retain.completed` event per content item. `op_id = operation_id or uuid4().hex` (**random when there is no operation id, i.e. a synchronous retain**). `timestamp = now` captured when the callback is **built**. `memory_unit_count = fact_storage.count_document_memory_units(conn, bank, doc)` read inside the retain txn when the item has a document_id. Inserted with `fire_event_with_conn` into the same txn.

## 8. initialize / close / health

`initialize` (6472–6895):
1. `on_startup` of the LLM_REQUEST and MODEL_CALL extensions.
2. `asyncio.wait_for(gather(start_pg0, init_embeddings, init_query_analyzer, init_cross_encoder, init_memories, [verify_llm]), model_init_timeout=300)`. A timeout → RuntimeError naming `ENV_MODEL_INIT_TIMEOUT`.
3. torch dtype reset (drop).
4. Migrations (`tenant_extension.list_tenants()` → `run_migrations_for_schemas`; plus `_migrate_base_schema`). **Go: drop. Instead assert that `alembic_version` equals the 1.3.0 head and that the pgvector dimension is 1536.**
5. Per-connection session settings (`_init_connection`, 6685–6746), applied via `apply_session_settings`:
   - `search_path` only for vchord (drop);
   - `ann_search_tuning_settings(configured_vector_extension(), kind="high_recall")` (`_vector_index.py`, another area; for pgvector expect `hnsw.ef_search`-style GUCs, unverified here);
   - `statement_timeout = "{db_statement_timeout}s"` if > 0 (default 600);
   - `pg_trgm.similarity_threshold = str(entity_trgm_probe_threshold)` (skipped if pg_trgm is absent);
   - `jit = off`;
   - optional `max_parallel_workers_per_gather`;
   - `EMBEDDING_MODEL_SETTING = embedding_model_id(embeddings)` (custom GUC read by the re-embed guard).
   Pool: `statement_cache_size=0` (asyncpg; pgbouncer-safe). Go: pgxpool `AfterConnect` runs the `SET`s; use `QueryExecModeExec` or `CacheDescribe` equivalents — check that re-applying the session settings after release-time `RESET ALL` is preserved (the comment at 6714–6716 relies on a pool setup hook).
6. Optional read replica backend.
7. `entity_resolver = sql_memories().create_entity_resolver(...)`.
8. `ConfigResolver(backend, tenant_extension)`.
9. `create_file_storage(config.file_storage_type)`.
10. Parser registry: markitdown / iris / llama_parse (defer).
11. `WebhookManager(global_webhooks = [WebhookConfig(id="", url=config.webhook_url, secret, event_types, enabled=True)] if webhook_url)`.
12. `GuardedWebhookClient(parse_allowlist(webhook_allowed_hosts))`.
13. `task_backend.set_executor(execute_task)`; `initialize()`.
14. `MaintenanceLoop(self).start()`.

`health_check` (6955–6991):
- `{"status":"unhealthy","reason":"not_initialized"}` before init.
- Else `{"status":"healthy"|"unhealthy","database":"connected"|"unexpected response","db_acquire_ms":round(ms,1), "db_pool_waiting", "db_pool_in_use","db_pool_max","db_pool_idle"}`.
- Exception → `{"status":"unhealthy","database":"error","error":repr(e)}`.
- `db_acquire_ms` and the pool numbers are nondeterministic; exclude them from diffs.

`close` (7014–7103): reverse order — LLM request ext shutdown, maintenance loop stop, span recorder unregister, task backend shutdown, audit drain, model-call ext shutdown, llm trace flush, memories shutdown, webhook client close, aiohttp sessions, read backend, primary backend, LLM provider cleanup, pg0 stop if we started it.

## 9. Retain entry (7123–8490)

### 9.1 `retain_batch_async` (7204–7548)
Decorators: `_bind_bank_id`, `timed_operation_method("retain")`, `timed_retain`.
1. Empty contents → `[]` (or `([], TokenUsage())`).
2. `_authenticate_tenant`.
3. Validator `validate_retain` (no-op in Go) and `_check_retain_writes` (no-op). On exception → `_discard_unreferenced_attachments` (attachments deferred) and re-raise.
4. `_ensure_bank_exists(bank_id, rc)` (part B 15403; auto-creates the bank).
5. Shallow-copy each item, then `sanitize_value(contents)` (llm_wrapper; removes lone surrogates and NUL **in keys and values recursively**).
6. Per item: `content = content or ""` when the key is present. `entities` = `[{k: v or ""} for e in entities if (e.text or "").strip()]`.
7. A batch-level `document_id` is applied only where the **key is absent** (`"document_id" not in item`; an explicit `None` stays None).
8. `document_tags is None` → `_carry_document_tags_onto_appends` (part B).
9. `_validate_retain_update_modes` (part B; e.g. append without document_id → `InvalidRetainRequestError`).
10. `explicit_doc_ids` = truthy `document_id`s in order. `has_shared_document = len != len(set)`.
11. `previous_attachments = _document_attachment_keys(...)` (defer).
12. Path A (no shared doc) → `_run_retain_execution`. Path B (shared doc) → groups in first-appearance order (items without an id are singleton groups). Per group: `_check_op_alive` checkpoint, `set_stage("batch_retain.document.{n}")`, outbox via factory(group.contents) or the raw callback on the last group only, then `_retain_batch_async_internal(is_first_batch=True, document_id=group.document_id)` with **no token splitting for the group** (Postgres). Results are mapped back via origins, usage summed, `merge_processed_content_tokens`.
13. Cancelled → return the results so far, **without** outcome metadata, hooks or maintenance.
14. `_write_retain_outcome_metadata(operation_id, result)`.
15. Attachment reclaim (defer).
16. Post hooks `on_retain_complete` per `_build_retain_hook_results` (no-op in Go; fold slicing is described at 7550–7623).
17. `_submit_post_insert_maintenance`: resolve the full config; if `enable_observations and enable_auto_consolidation` → `submit_async_consolidation` (errors logged). Then `submit_async_graph_maintenance` (errors logged), then `submit_async_vector_index_maintenance(trigger=GREW)` (errors logged).

### 9.2 `_run_retain_execution` (7730–8263) — Postgres path (`retain_session is None`)
- `outbox_callback = factory(contents)` when only a factory was given.
- `total_tokens = Σ count_tokens(content)`; `tokens_per_batch = config.retain_batch_tokens` (static, default 10,000, `config.py:2103`).
- **Small (`total_tokens <= 10000`)**: one `_retain_batch_async_internal(is_first_batch=True)`. The loop over `_APPEND_CONFLICT_ATTEMPTS` only matters for store sessions; with Postgres it runs exactly once.
- **Large**:
  1. `retain_config = _resolve_retain_config` (full bank config plus `apply_strategy(strategy or retain_default_strategy)`); `chunking = (retain_chunk_size [3000 chars default], retain_structured_chunk_size, retain_max_attachments_per_chunk [8])`.
  2. For each append document id: `existing = fact_storage.get_document_content(conn, bank, doc)`; `append_base_text[doc] = existing`; `append_prepend_chunks[doc] = len(chunk_text(existing, ...))`.
  3. `iter_sub_batches(contents, 10000, chunking, config, append_base_text)` (§9.3).
  4. Loop: `_check_op_alive` checkpoint (cancel pending tasks, gather them, break). `sub_doc_id = document_id or (sub[0].document_id if len(sub)==1 else None)`; `offset = chunk_offsets.get(doc, 0)`. Advance `chunk_offsets[doc] = offset + sub.chunk_count (+ append_prepend_chunks[doc] if i==1)`.
  5. Each sub-batch runs as `asyncio.create_task(_run_sub(i, contents, origins, offset, is_last, body.text, body.content_hash))` → `_retain_batch_async_internal(is_first_batch = i==1, outbox_callback only if is_last, full_document_body, document_body_hash, chunk_index_offset, body_accum)`.
  6. **Sub-batch 1 is a barrier** (awaited inline). Later ones throttle with `asyncio.wait(FIRST_COMPLETED)` while `len(pending) >= retain_subbatch_concurrency` (default **1**, `config.py:2381`). The remainder is gathered with `return_exceptions`, re-raising the first exception in list order.
  7. `finally`: cancel leftovers, wait up to 30 s, then `flush_document_bodies(body_accum)` (orchestrator).
  8. Merge outcomes **sorted by sub-batch index**; `per_input_results[origin].extend(...)`.
- Note: `is_first_batch = (idx == 1)` is global across **distinct documents** packed in later sub-batches (multi-item packed sub-batches of different documents get `is_first_batch=False`). What that means for document upsert/cascade-delete is decided in `orchestrator.retain_batch` (not in this area). Flag it for the retain researcher; reproduce faithfully.

### 9.3 Splitter `_iter_raw_sub_batches` (1430–1570) — exact algorithm
State: `current_batch`, `origins`, `tokens`, `chunks`. `_chunks_of(t) = fact_extraction.iter_chunks(t, chunk_size, structured_chunk_size, max_attachments_per_chunk)`.

For each `(idx, item)`:
- `content = item.content or ""`, `toks = count_tokens(content)`.
- **`toks > tokens_per_batch` (oversized)**:
  1. Flush the current batch.
  2. `full_body = append_document_body(base, content)` when `append_base_text[str(doc_id or "")]` exists and `update_mode == "append"`, else `content`.
  3. For each `run` of `_pack_native_chunks(_chunks_of(content), tokens_per_batch)`:
     - `joined = None`.
     - If `span_locatable`: `span = _span_of_native_chunks(content, run, cursor)`; `cursor = span.cursor`; `joined = span.text`. `joined is None` → `span_locatable = False` (permanent for this item). Else if `len(run) > 1` and `list(_chunks_of(joined)) != run` → `joined = None`.
     - `joined is None` → `_rejoin_native_chunks(run, ...)`: a single chunk → itself. Candidates: (a) if every chunk JSON-parses to a list, `json.dumps(merged, ensure_ascii=False)` **(Python separators — byte-exact matters, because this becomes chunk text)**; (b) `"\n\n".join`; (c) `"\n".join`. The first candidate whose `chunk_text(...) == run` wins, else None.
     - Emit either `[(joined, len(run))]` or one slice per chunk `[(chunk, 1)…]`, each as a single-item sub-batch `{**item, content: slice}`, `origins=[idx]`, `full_document_body=full_body`, `chunk_count`.
  4. `continue`.
- Otherwise: if `current_batch` is non-empty and `tokens + toks > tokens_per_batch` → flush. Append; `tokens += toks`; `chunks += len(list(_chunks_of(content)))`.
- After the loop, flush.

`_pack_native_chunks`: greedy; start a new run when the run is non-empty and `cur + t > budget`. A single chunk over budget forms its own run.

`_span_of_native_chunks(src, chunks, cursor)`: `start = src.find(chunks[0], cursor)`, then advance `end` with successive `find`s; any miss → `(None, cursor)`. Python `str.find` indexes code points; Go `strings.Index` returns byte offsets. Keep everything in bytes consistently and it is equivalent, as long as `cursor` never crosses into the Python-visible API.

`iter_sub_batches` wraps this. `_screen(body)` is cached per distinct body: `ScreenedDocumentBody(text = redact_document_body(body, config), content_hash = sha256(utf8(_sanitize_text(redacted) or "")))`. Note: the text is the *redacted* body and the hash is over the *sanitized redacted* body. One-item lookahead sets `is_last`; `index` is 1-based.

`_split_contents_into_async_children` (1631–1688): the same greedy packing, but an oversized item becomes its own child, whole (never fragmented).

### 9.4 `_retain_batch_async_internal` (8285–8415)
`resolve_full_config(bank)`. If the provider is `"none"` → set `retain_extraction_mode="chunks"` and `enable_observations=False` (mutates the resolved config object). Apply the strategy. Inside `create_operation_span("retain")`: `retain_llm = _retain_llm_config.with_config(resolved, bank_id, operation="retain")`; set the trace context; call `_retain_batch_with_append_retry(pool, embeddings, llm_config, vlm_config, entity_resolver, format_date_fn, bank_id, contents_dicts, document_id, is_first_batch, fact_type_override, document_tags, config, operation_id, schema, outbox_callback(_factory), db_semaphore=_put_semaphore, full_document_body, document_body_hash, chunk_index_offset, body_accum, retain_session, progress_callback=_write_operation_progress, webhook_manager, memory_defense_extension, fact_filter (None in Go), audit_logger, attachment_loader)`. Afterwards `llm_recorder.attach_memory_ids(...)` (fire-and-forget).

`_retain_batch_with_append_retry`: a non-append retain → one call. An append → deep-copy the pristine submission and retry `ConcurrentAppendConflict` up to 3 times with jitter.

## 10. interface.py (722 lines)

`MemoryEngineInterface(ABC)` declares 29 abstract async methods (listed in §1 with their ME line numbers), plus `BankConfigState{config, overrides}` and `BankTemplateImportWrite{operation, target}`. Signature drift: the interface says `retain_batch_async(...) -> dict`, but the implementation returns `list[list[str]]` (or a tuple with usage). Go: define `engine.API` as an interface used by `internal/api/http` and `internal/mcp`, with the real return types, not the ABC's.

## 11. response_models.py (1,255 lines) — engine-internal models

Go `internal/model`, separate from the oapi-codegen API types; most API shapes are re-declared in `api/http.py`.
- `Budget` enum low/mid/high; `VALID_RECALL_FACT_TYPES = {world, experience, observation}`.
- LLM plumbing: `LLMToolCall`, `LLMToolCallResult`, `LLMCallResult{content, usage}`, `BatchRequest/Submission/RequestCounts/Status/Result`, `BATCH_TERMINAL_FAILURE_STATUSES={failed,expired,cancelled}`.
- `TokenUsage` with `__add__` summing 5 fields: input, output, total, cached, thoughts.
- Traces: `ToolCallTrace{tool, reason, input, output, duration_ms, iteration, started_at_ms(int64)}`, `LLMCallTrace{scope, duration_ms, started_at_ms}`.
- Dry-run extraction: `ExtractedFact`, `ExtractedFactAttachment`, `ExtractionChunk`, `DryRunExtractionResult`.
- `DispositionTraits` 1..5 each.
- Recall: `RecallScores{final, reranker?, semantic?, keyword?}`, `RerankOptions{prune?, dedup?}`, `MinScores{semantic, keyword, reranker, final}` (semantics: §403–451 docstring; semantic/keyword per arm, reranker/final post-filter), `TemporalWindow` (naive → UTC; `end < start` → ValueError).
- `MemoryFact`: `metadata` validator = JSON-parse a str, then `as_string_metadata` (non-str values stringified, null keys dropped; metadata_utils.py). Hidden field `attachment_ids` (excluded). `ChunkInfo`, `ObservationResult`, `MentalModelResult`, `KnowledgeDocumentHit` (defer), `RecallResult{results, trace, store_stages(excluded), entities, chunks, source_facts, source_facts_truncated, documents}`.
- `ReflectResult{text, document(excluded), based_on, structured_output, structured_output_error, usage, tool_trace, llm_trace, directives_applied}`.
- `EntityObservation`, `EntityState`, legacy `MentalModel`.
- Consolidation strategy specs: `tags_match ∈ {"all","exact"}` or None; Strict variants forbid extra keys. Preview models.
- `ReflectDefaultOptions` (three optional fields, `ge=1`).
- `ID_MAX_BYTES=192`; `id_problem(value, what)`: empty → "must not be empty"; UTF-8 length > 192; any char of category `Cc` (Go `unicode.IsControl`); contains "/". `check_mental_model_id` raises ValueError.
- `MentalModelTrigger` validators:
  - `fact_types` must not be `[]`;
  - `tag_groups` must not need fuzzy resolution;
  - `response_schema` goes through `validate_response_schema`;
  - `refresh_cron` / `full_refresh_cron`: stripped, empty → None, else **`croniter.is_valid`**. Go needs a parser with the exact croniter acceptance set: 5 fields, plus croniter extras such as `@daily`, `L`, `#`, 6/7-field seconds/year? This needs a differential test;
  - `refresh_after_consolidation` and `refresh_cron` are mutually exclusive.
  - Defaults: `mode="full"`, `keep_trace=False`, `exclude_mental_models=False`, `refresh_after_consolidation=False`.
- `FieldWithDefault` only affects the OpenAPI schema (`default: []` / `{}`), which matters for the OpenAPI diff gate (level 1).

## 12. Go package design and LOC (part A, in scope)

| Go package | Contents (from part A) | Python exec lines (approx) | Go LOC est. |
|---|---|---|---|
| `internal/engine` | Engine struct, New (LLM wiring), Initialize, Close, HealthCheck, per-conn settings, tenant auth | ~650 of 1,100 (ctor 471 + init/close 381 + authn) after dropping vlm/oracle/pg0-migrations/parsers | 900 |
| `internal/llm/config` | op defaults, base URL defaults, member/chain resolution, verify probes | ~180 | 350 |
| `internal/tasks` | dispatch, classification, consolidation/generic/webhook retry policy, wall-timeout hooks, in-scope handlers (batch_retain, consolidation, graph_maintenance, refresh_mental_model) | ~600 | 800 |
| `internal/operations` | lifecycle SQL, parent aggregation, outcome/failure/progress metadata | ~394 | 550 |
| `internal/webhooks/delivery` + outbox | delivery handler, header/signature, retain outbox callbacks | ~208 | 350 |
| `internal/retain/split` | pack/span/rejoin, raw splitter, screened body/hash, async children | ~330 | 500 |
| `internal/retain/entry` | RetainBatch, grouping, execution loop with bounded concurrency, append retry, post-insert maintenance | ~600 | 800 |
| `internal/recall/params` | SearchRequest, thinking budget, reranker caps, reranking mode, scoring-now, query truncation | ~120 | 200 |
| `internal/mentalmodels/scope` + `internal/pages/tree` | tag filtering, stale scope, min interval, page scope/prune/sort/snippet, tool-trace summaries | ~280 | 450 |
| `internal/graphview` | assemble graph data | ~150 | 250 |
| `internal/model` | response_models (engine-internal) + validators (id_problem, trigger, temporal window) | ~500 (rm) | 700 |
| `internal/authz` | nil validator, hook points, `_tag_scope`-style no-ops, contextvar keys | ~60 kept | 100 |
| `internal/pyfmt` (cross-cutting) | `Isoformat`, `JSONDumps(ensureASCII)`, `Strip`, `RoundHalfEven`, code-point slicing, `strftime` subset, Counter.most_common | — | 400 |
| `internal/clock`, `internal/ids` | injectable `Now()`, UUID source, jitter source | — | 80 |
| **Total** | | | **~6,400** (≈4.9k excluding the shared pyfmt/model) |

Tests: about 3k LOC — fuzz harness drivers, table tests for the dispatch matrix, SQL integration tests for the lifecycle.

Dropped or deferred from part A: transfer handlers (≈450 exec lines; later), file_convert (≈150; defer), knowledge_ingest, vlm slot, Oracle helpers, migrations, `validate_sql_schema`, store-owned session paths in `_run_retain_execution` (≈150), validator hooks and tag-scope authz bodies (≈250), torch dtype fix, parser registry, attachments helpers.

## 13. Nondeterminism inventory (part A)

Clock (`datetime.now` / `utcnow`, 17 sites in 1–8500): 1872 (`utcnow`, used by `_recall_scoring_now` 1878 → **recall scores**), 2542 (refresh trace `recorded_at`), 5034 (min-interval defer), 5357 / 5380 (defer +60 s), 5477 / 5489 (RetryTaskAt), 5580 / 5598 / 6224 (webhook event timestamps), 5652 (retain outbox timestamp), 5728 (`last_attempt_at`), 5793 (V2 signature timestamp), 5832 (webhook retry_at), 5897 (progress `at`).

DB-side clock: SQL `NOW()` / `now()` at 4832, 5733, 5910, 5939, 5997, 6021, 6067, 6116, 6146, 6197, 6250, 6379, 6392, 6409/6410 (`updated_at` / `completed_at`). libfaketime on the Python process does **not** freeze Postgres's `now()`. Either run Postgres under faketime too, or have the dump normalize `updated_at` / `completed_at` / `created_at` to labels and ordering only.

UUID: 4227 / 4292 (export storage keys), 4796 (child retain op id), 5653 / 5704 (outbox `op_id` when the retain has no operation id).

Random: 8201, 8248, 8485 (jitter sleeps only; no data effect, but inject them to keep replay timing-insensitive).

Concurrency:
- 1074 `gather` of LLM probes (logs only);
- 6604 `gather` of init tasks;
- 7118 `gather` of page-index tasks (part B creates them);
- 7990 / 8063 / 8072 / 8091 sub-batch scheduling (`create_task` 8035). The first sub-batch is a barrier; default concurrency is 1, so it is deterministic. With concurrency > 1, writes interleave and `chunk_offsets` stay deterministic because they are assigned before dispatch;
- 6433 `to_thread` (migrations);
- 6520 / 6531 / 6544 `run_in_executor` (model loads).

Order-dependent spots in part A:
- (a) `_maybe_update_parent_operation` siblings without ORDER BY, plus the Counter tie-break;
- (b) `_assemble_graph_data` dict insertion order and stable sort;
- (c) `_entity_map_from_results` order;
- (d) grouping in first-appearance order;
- (e) the sub-batch merge sorted by index;
- (f) `verify_llm_connections` dedup keeps the first occurrence;
- (g) `_count_retrieved_facts` first-seen dedupe;
- (h) `_page_rows_in_tag_scope` keeps the input order;
- (i) the consolidation "failed" webhook fired on every transient retry (count depends on retry timing).

Other: `health_check` `db_acquire_ms`; `format_task_error` and the Python traceback text in `error_message`; `repr(e)` in health errors.

## 14. Risks

See the structured summary for severity. Key points:
1. Python formatting semantics (isoformat, json.dumps separators/ensure_ascii, str.strip, round-half-even, code-point slicing, `strftime`) leak into stored data (chunk text via the rejoin, `documents.original_text` hash, webhook bodies, `error_message`, `result_metadata`). This needs a shared `pyfmt` package, fuzzed against Python.
2. Postgres `NOW()` is not frozen by libfaketime on the Python side.
3. `error_message` carries Python class names and tracebacks (`format_task_error`, `\n\nTraceback:\n`). Go cannot reproduce tracebacks, so record a deviation and normalize in dumps; keep the class-name prefix mapping where the class is user-visible (e.g. `ValueError: Mental model X not found in bank Y`).
4. Exact token counts (`count_tokens`) decide the split. The tokenizer port (token_encoding.py) must be exact, or split boundaries and chunk_ids differ.
5. The croniter acceptance set.
6. pg0: production's DB URL is `pg0` (embedded). The Go server must connect to the same instance (pg0 instance metadata in `~/.pg0/instances/hindsight`) or require an explicit URL.
7. `is_first_batch=(i==1)` across distinct documents in packed sub-batches is a possible upstream bug; port it as is and record it.
8. The interface/implementation return-type drift.
9. Memory defense is default-on and must be ported despite "extensions: only API-key auth".

## 15. Tests and gates for this area

1. **Differential fuzz (level 4)**, one Go↔Python driver per pure function. Python side: `python -I` harness that imports `hindsight_api.engine.memory_engine` and reads JSON lines. Targets: `_iter_raw_sub_batches`, `iter_sub_batches` (with config stub: chunk_size, structured_chunk_size, max_attachments, memory_defense policy), `_split_contents_into_async_children`, `_pack_native_chunks`, `_span_of_native_chunks`, `_rejoin_native_chunks`, `_sha256_windowed`, `_resolve_thinking_budget` (generate the x.5 cases), `_resolve_reranker_max_candidates`, `_resolve_reranking`, `_recall_scoring_now`, `_truncate_query_to_token_limit`, `_consolidation_retry_backoff_seconds`, `_is_auth_error` (message part), `_is_non_retryable_task_error` (with an error taxonomy), `_resolve_refresh_tag_filtering`, `_scope_mental_model_trigger`, `_mental_model_stale_scope`, `_page_rows_in_tag_scope`, `_prune_page_rows`, `_page_tree_sort_key`, `_page_snippet`, `_is_unwritten_body`, `_renamed_scopes`, `_count_retrieved_facts`, `_summarize_refresh_tool_calls`, `_operation_details`, `_delta_failure_reason`, `_overlay_bank_config_disposition_mission`, `_resolve_min_refresh_interval`, `_entity_map_from_results`, `_assemble_graph_data`, `_build_llm` / `_op_defaults` resolution matrix (env combinations → resolved provider/model/base_url/timeouts), `id_problem`, `MentalModelTrigger` / `TemporalWindow` / `MemoryFact.metadata` validation, `TokenUsage` add, `pyfmt` primitives. Pass criterion: 0 diffs over ≥100k cases each (corpus seeded with ru/de/emoji text, lone surrogates pre-sanitized, JSON-array conversations, JSONL, >3000-char documents, append mode).
2. **Property tests (rapid)** for the splitter:
   - the `chunk_count`s of an item's slices sum to `len(chunks(item))`;
   - each multi-item sub-batch has ≤ budget tokens unless it holds one item;
   - every oversized slice re-chunks to the run it came from;
   - origins cover 0..n-1 in non-decreasing order;
   - `is_last` is true exactly once and indices are 1..k;
   - `_split_contents_into_async_children` never splits an item, and concatenating the children gives back the input.
3. **Dispatch matrix (table test, Go)**: for each task type × injected error class → expected `(status, retry_at offset, error_message prefix, webhook rows, superseded)`. The same matrix runs against Python via the replay harness with fault injection in the handlers.
4. **Operation lifecycle SQL integration** (real Postgres): parent aggregation for every combination of 2–3 children in {completed, failed, cancelled, processing}; guarded completion idempotency (run twice); `fail_on_extraction_errors`; progress merge preserves sibling keys; the fallback path when the outbox insert fails. Dumps are compared with Python running the same scenario.
5. **Webhook delivery** with httptest: header set and order, user header override rules, signature bytes equal to Python's for a fixed secret/body/timestamp, retry schedule [5,300,1800,7200,18000] then permanent, SSRF rejection is permanent, metadata replaced.
6. **Retain entry under record/replay (level 5)**: corpus with oversized single items (append and replace), shared document ids, mixed packed batches, `retain_subbatch_concurrency=1`. Table dump after each step must be empty-diff; `per_input_results` ordering must be identical.
7. **Startup**: on a connection, `SHOW jit`, `SHOW statement_timeout`, `SHOW pg_trgm.similarity_threshold` and the embedding-model GUC equal Python's; `health_check` shape (minus timings).
8. **System tests (level 3)**: the operations, webhooks and retain stories in `hindsight-system-tests`.

## 16. Open questions

- Q1: Production `HINDSIGHT_API_DATABASE_URL` is pg0. Should the Go server manage pg0 (start/stop) or only connect to its URL? The brief says Go must open the current DB as is.
- Q2: Multi-LLM chains (`*_LLM_MEMBERS`, `*_LLM_STRATEGY`): in scope for the ~5 providers? Not used in production (unverified; check the familyclaw env).
- Q3: `retain_batch_enabled` (provider batch API): drop?
- Q4: Tag-scope authz: confirm no operation validator in Go, so that §4 collapses to no-ops.
- Q5: Does `_execute_task` popping `_schema` from task_dict affect retries? It depends on whether the poller re-reads the payload from the DB (worker area).
- Q6: Does `is_first_batch=False` on later packed sub-batches of *different* documents skip document upsert/cascade? It depends on the orchestrator (retain area).
- Q7: How should Postgres server time be frozen for record/replay (faketime on the pg0 process vs normalization)?
- Q8: Which `ann_search_tuning_settings` GUCs are set for pgvector (`_vector_index.py`, another area)?
- Q9: Should the croniter acceptance set be matched exactly, or restricted to 5-field cron (a deviation)?
