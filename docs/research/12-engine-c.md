# 12 — memory_engine.py part C (lines ~17000–25270), transfer, admin, knowledge

Scope: `hindsight_api/engine/memory_engine.py` 16990–25270, plus `engine/transfer/**`, `admin/cli.py`, `admin/reembed.py`, and a summary of `knowledge/**` (deferred).
Paths are relative to `hindsight_api/`. `ME` means `engine/memory_engine.py`. Anything marked **(unverified)** I inferred and did not read.

## 0. Verified numbers

| Claim (brief) | Value | Evidence |
|---|---|---|
| memory_engine.py is a 25k-line god object | 25 270 lines | `wc -l engine/memory_engine.py` |
| schema has 30 tables | 28 in `BACKUP_TABLES` + `alembic_version` + `bank_stats_cache` = 30 | `admin/cli.py:63-93`; tests/test_admin_backup_restore.py:273-277 removes those two from the live set and asserts equality |
| 87 now() calls | Python clock calls in the server: `datetime.now(`/`utcnow(` = 81 lines in 40 files; adding `time.time()`/`date.today()` gives 103. ME alone has 20 `datetime.now(` lines. SQL `now()`/`NOW()` is separate (41 lines in ME). The brief's 87 is not reproduced exactly; it depends on what is counted. | `grep -rn -E "datetime\.now\(\|datetime\.utcnow\(" --include='*.py' .` |
| 1536-dim vectors | not in this area | — |
| knowledge banks deferred | yes. 5 `kb_*` tables + `banks.kind`; 22 routes | `alembic/versions/k7b1c2d3e4f5_add_knowledge_banks.py`, `knowledge/routes.py` |

Clock and id sources inside part C:
- Python `datetime.now(UTC)`: ME:17678 and 17695 (timeseries window), ME:24847 (vector-index cooldown).
- monotonic/perf_counter: ME:17577-17588 (LLM probe latency), ME:18790 and 19251 (refresh duration_ms). These only reach the response as diagnostic fields.
- SQL `now()`/`NOW()`/`current_timestamp`:
  - mental models: 18514 (cutoff snapshot), 20369/20375 (refresh timestamps), 20508/20607 (history and failure rows)
  - pages: 21678
  - directives: 22684
  - operations: 23016, 23137, 23204, 23211, 23254, 23260, 23276, 23822, 23999, 25182, 25248
  - bank: 23489
- `uuid4`: ME:18437 (mm id), 20959 (folder `kf-`), 21020/21034 (page `mm-`/`kp-`), 23883 (operation id), 24319/24415 (batch parent and children), 24546 (file storage key).

## 1. Section map of ME 16990–25270

Shorthand: "validator" means `self._operation_validator`; "scope" means the tag-scope helpers `_tag_scope`, `_write_tag_scope`, `_refuse_unwritable` and `_refuse_bank_wide_if_scoped` (ME:3750-4048).
With only API-key auth kept, all of these reduce to no-ops; the port should keep their call sites as an interface (see Risks).

| Lines | Method(s) | Responsibility | Side effects / SQL | LLM/embed | Go package |
|---|---|---|---|---|---|
| 17009-17062 | `list_entities` | paginated entity list. Fuzzy tag groups are resolved first, then the scope is appended to `tag_groups` | read via `store` | — | `entities` (phase 3) |
| 17064-17140 | `get_observation_tree` | loads every observation with `store.scan_all_memories(fact_types=["observation"])` and `entity_map_for_units`, builds `TreeObservation` (proof_count default 1), then `asyncio.to_thread(build_observation_tree, obs, bank_id, tz=bank_timezone(cfg))` | read only | — | `observations/tree` |
| 17142-17187 | `get_entity_graph` | `store.entity_graph(limit=1000, min_count=1, tags…)` | read | — | `entities` |
| 17189-17224 | `_resolve_fuzzy_tag_groups` | vocabulary from `store.list_tags(limit=MAX_VOCABULARY)`. More than MAX tags gives 422; a `TagResolutionError` gives 422 | read | — | `tags` |
| 17226-17272 | `list_tags` | `store.list_tags`, ordered by count DESC, tag ASC | read | — | `tags` |
| 17274-17370 | `list_mental_model_tags`, `_list_tags_from_table` | `*` becomes `%` with ILIKE. Two queries: `COUNT(DISTINCT tag)`, then `SELECT tag, COUNT(*) … GROUP BY tag ORDER BY count DESC, tag ASC LIMIT/OFFSET`. The unnest source comes from `backend.ops.build_tag_listing_parts` | read | — | `tags` |
| 17372-17407 | `get_entity_state` | legacy; returns `EntityState` with `observations=[]` | — | — | `entities` |
| 17409-17525 | `get_bank_stats`, `_cached_bank_stats`, `_compute_bank_stats` | bank stats, see §4 | reads; cache upsert into `bank_stats_cache` | — | `stats` |
| 17527-17568 | `get_bank_freshness`, `_reflect_freshness` | subset of the stats fields | read | — | `stats` |
| 17570-17634 | `_probe_llm`, `check_bank_llm` | probes the LLM config of retain, consolidation and reflect. Dedups on (provider, model, base_url, api_key); timeout 10 s (`_LLM_PROBE_TIMEOUT_SECONDS`, ME:444) | — | **LLM** `verify_connection` | `llm/probe` |
| 17636-17737 | `get_memories_timeseries` | see §4 | read | — | `stats` |
| 17739-17784 | `get_entity` | rejects a non-UUID id with ValueError; `store.get_entity_detail` | read | — | `entities` |
| 17786-17804 | `_delete_stale_observations_for_memories` | wrapper around `retain.fact_storage` | write | — | `retain` |
| 17806-17936 | `list_mental_models` | see §2.1 | read; `_record_mental_model_list_read` hook | — | `mentalmodels` |
| 17938-17993 | `get_mental_model` | a row outside the tag scope is treated as missing. With `detail=full`, also returns `is_stale` | read + hook | — | `mentalmodels` |
| 17995-18069 | `get_mental_model_history` | `SELECT … FROM mental_model_history WHERE mental_model_id, bank_id ORDER BY changed_at DESC, id DESC`. Failure rows (`content.kind='refresh_failed'`) add kind, outcome, failure_reason, error_message | read | — | `mentalmodels` |
| 18071-18084 | `_mental_model_embedding_vector` | embeds `f"{name} {content}"` under `operation_run(bank_id,"mental_model_write")` | — | **embed** | `mentalmodels` |
| 18086-18308 | page index helpers (`_index_page`, `_index_created_page_soon`, `_deindex_pages`, `reconcile_page_index`, `_pg_carries_page_search`) | no-op on the Postgres store (`_pg_carries_page_search` is True). `_index_created_page_soon` is a fire-and-forget `create_task` with 3 retries and sleep `0.5·2^n` | — | — | **drop** (PG only) |
| 18310-18382 | `_insert_pinned_mental_model` | see §2.2 | INSERT mental_models | — | `mentalmodels` |
| 18384-18498 | `create_mental_model` | validator, scope, `check_mental_model_id`, `_scope_mental_model_trigger`, embed. id defaults to `mm-{uuid4().hex}`. Runs `retry_with_backoff(tx: _ensure_bank_exists + insert)`. A UniqueViolation becomes 409 `"Mental model '{id}' already exists in bank '{bank}'"`. Then index (no-op) and `_apply_default_bank_template` if the bank was just created | write | embed | `mentalmodels` |
| 18500-18518 | `_mental_model_refresh_cutoff` | `SELECT current_timestamp FROM mental_models WHERE bank_id=$1 AND id=$2`, which is the DB-time snapshot | read | — | `mentalmodels/refresh` |
| 18520-18580 | `_mental_model_scope_watermark` | §2.4 | read | — | `refresh` |
| 18582-18693 | `_gate_delta_refresh` | §2.5 | read | **LLM** ×N | `refresh` |
| 18695-18756 | `_siblings_are_a_source` | §2.4 | read | — | `refresh` |
| 18758-19697 | `_execute_mental_model_refresh` | §2.3, the core pipeline. Writes nothing; returns `_MentalModelRefreshRun` | read | **LLM** reflect + delta ops | `refresh` |
| 19699-20011 | `refresh_mental_model` | orchestration, redrafts, failure recording, final write (§2.6) | write | **LLM** structured output | `refresh` |
| 20013-20106 | `dry_run_refresh_mental_model` | runs the pipeline without writing. `difflib.unified_diff(current, preview, fromfile="current", tofile="preview", lineterm="")`; `would_persist = outcome in {content_written, content_unchanged}` | — | LLM | `refresh` |
| 20108-20486 | `update_mental_model` | §2.7 | UPDATE + history | embed | `mentalmodels` |
| 20488-20558 | `_insert_mental_model_history_row`, `_append_mental_model_history` | §2.8 | INSERT/DELETE history | — | `mentalmodels` |
| 20560-20622 | `_record_mental_model_refresh_failure` | `UPDATE mental_models SET last_refresh_failed_at=now()` (only if pause_automatic), then a failure history row. Best-effort: exceptions are logged | write | — | `refresh` |
| 20624-20714 | `clear_mental_model` | `SET content='', structured_content=NULL, last_refreshed_source_query=NULL, last_refresh_failed_at=NULL, embedding=$3`, where $3 is the embedding of `"{name} "` | write | embed | `mentalmodels` |
| 20716-20783 | `delete_mental_model` | `DELETE FROM mental_models WHERE bank_id=$1 AND id=$2 <scope>`; returns `result == "DELETE 1"`; then deindex (no-op) | write | — | `mentalmodels` |
| 20785-20850 | `PAGE_DEFAULT_TRIGGER`, `_merge_trigger`, `PAGE_DEFAULT_MAX_TOKENS=4096` | §3.1 | — | — | `pages` |
| 20851-20933 | `_row_to_page_node`, `_KP_COLUMNS`, `_KP_PAGE_SELECT`, `_kp_join`, `_kp_lock_bank` | page row mapping; LEFT JOIN mental_models. Lock: `SELECT bank_id FROM banks WHERE bank_id=$1 FOR NO KEY UPDATE` | lock | — | `pages` |
| 20935-21103 | `create_page_folder`, `create_page` | §3.2 | write | embed | `pages` |
| 21105-21267 | `_page_read_filter`, `list_page_nodes`, `get_page` | listing sorted in Python by `(sort_order is None, sort_order or 0, name or "")`, then prune and scope; staleness flags | read | — | `pages` |
| 21269-21538 | `search_pages` | §3.3, RRF | read | embed (query) | `pages` |
| 21540-21724 | `update_page_node` | §3.4 | write | maybe embed | `pages` |
| 21726-21808 | `delete_page_node` | locks the bank, DFS of the subtree (visited set), deletes each backing mental model, then the node (FK cascade) | write | — | `pages` |
| 21810-21864 | `export_pages` | serializes the page tree | read | — | `pages` |
| 21866-22120 | `_bank_write_watermark`, `compute_mental_model_is_stale`, `_cited_fact_ids`, `_has_retracted_grounding`, `_submit_refreshes_for_retracted_grounding`, `compute_mental_models_are_stale` | §2.9 | read; enqueue | — | `mentalmodels/staleness` |
| 22122-22195 | `_row_to_mental_model` | detail levels metadata, config, content, full. `is_page` also emits the deprecated `is_knowledge_page` | — | — | `mentalmodels` |
| 22197-22380 | aliases (resolve, refuse_knowledge_bank → 400, list, create, set_primary, delete) | delegates to `engine/bank_aliases.py` | write | — | `banks/aliases` |
| 22385-22780 | directives CRUD | §5 | write | — | `directives` |
| 22782-23383 | operations list/get/cancel/retry/delete | §6 | write | — | `operations` |
| 23385-23525 | `update_bank` | name and mission columns; config goes through `_validate_bank_config_updates` and `_config_resolver._persist_bank_config`; invalidates `bank_info_cache` | write | — | `banks` |
| 23527-23739 | webhooks CRUD and deliveries | via `backend.ops.*`. Deliveries are read from async_operations and the query returns `limit+1` rows to detect has_more | write | — | `webhooks` |
| 23741-23828 | `_find_other_pending_consolidation`, `_supersede_by_newer_retain_of_same_document`, `_mark_operation_superseded` | §6.5 | write | — | `operations` |
| 23830-24092 | `_submit_async_operation` | §6.1, the generic enqueue | write | — | `operations/submit` |
| 24094-24474 | `_resolve_retain_replay`, `_carry_document_tags_onto_appends`, `_validate_retain_update_modes`, `submit_async_retain` | §6.2 | write | — | `operations/submit` + `retain` |
| 24476-24598 | `submit_async_file_retain` | **deferred** (attachments). storage_key `{prefix}files/{uuid4}/{filename}` | write | — | — |
| 24600-24668 | `submit_async_consolidation` | §6.3 | write | — | `operations/submit` |
| 24670-24761 | `submit_async_graph_maintenance` | pre-check `SELECT 1 WHERE EXISTS(graph_maintenance_queue …) OR EXISTS(entity_maintenance_queue …)`; dedupe includes processing rows | write | — | `operations/submit` |
| 24763-25017 | `submit_async_vector_index_maintenance`, `_handle_vector_index_maintenance` | returns `no_work` when `per_bank_indexes_are_eager()`. That is the default (`VECTOR_INDEX_MIN_ROWS=0`) and is pgvector HNSW for production (unverified for prod config). Otherwise: plan, then cooldown `datetime.now(UTC)-interval` | write | — | `operations/submit` (stub) |
| 25019-25188 | `submit_async_refresh_mental_model` | §6.4 | write | — | `operations/submit` |
| 25190-25270 | `_automatic_refresh_paused`, `_clear_refresh_park`, `_upgrade_queued_refresh_to_full` | `_MM_REFRESH_PAUSED_SQL` (§2.10) | write | — | `refresh` |

Helpers outside the range that part C depends on (all in ME):
- `_PAGE_RRF_K=60` (204), `_PAGE_RRF_NORM=61.0` (205), `_LEGACY_PENDING_PLACEHOLDER="Generating content..."` (228)
- `_page_index_text` (251), `_page_snippet` (256, `PAGE_SNIPPET_CHARS=280`)
- `_MM_HISTORY_KIND_FAILURE="refresh_failed"` (288), `_REFRESH_AUTOMATIC_KEY="_automatic"` (306), `_REFRESH_MODE_KEY="_mode"` (314), `refresh_serialization_key` (317: `"mental_model:<id>"`)
- `_split_contents_into_async_children` (1631), `_MAX_CANDIDATE_REDRAFTS=3` (1797), `DEFAULT_MENTAL_MODEL_REFRESH_BUDGET=Budget.MID` (1804), `_MEMORIES_TIMESERIES_PERIODS` (1934), `_DELTA_GATE_MAX_CONCURRENT=8` (2077)
- `_resolve_refresh_tag_filtering` (2117), `_scope_mental_model_trigger` (2154), `_page_rows_in_tag_scope` (2192), `_prune_page_rows` (2226), `_mental_model_stale_scope` (2245), `_backs_page_sql` (2327)
- `_count_retrieved_facts` (2346), `_summarize_refresh_tool_calls` (2385), `_operation_details` (2442), `_delta_failure_reason` (2477)

## 2. Mental models

### 2.1 list_mental_models (ME:17806)

- Tag filter on `mental_models.tags`:
  - `all` → `tags @> $n::varchar[]`
  - `exact` → `tags @> $n AND tags <@ $n`
  - `any` → `tags && $n`
- Also applies the scope clause. With `exclude_pages`, adds `AND NOT <_backs_page_sql>`.
- Runs `SELECT COUNT(*)` first, then the page query:
  ```sql
  SELECT …, CASE WHEN <backs_page> THEN 1 ELSE 0 END AS is_page
  ORDER BY last_refreshed_at DESC, id DESC
  LIMIT/OFFSET
  ```
  A NULL limit means no limit.
- `last_refreshed_at` can be NULL for a never-refreshed model. PG sorts NULLs first under DESC, so Go must keep the SQL ordering and not re-sort in Go.
- `with_staleness=True` → `compute_mental_models_are_stale` (§2.9).

### 2.2 Pinned insert (ME:18310)

```sql
INSERT INTO mental_models (id, bank_id, subtype, name, description, source_query, content, embedding,
                           tags, max_tokens, trigger, structured_content[, search_vector])
VALUES ($1,$2,'pinned',$3::text,' ',$4,$5,$6,$7,COALESCE($8,2048),
        COALESCE($9,'{"refresh_after_consolidation": false}'::jsonb),$10)
RETURNING …
```

- `content = canonical_document(content).markdown`
- `structured_content = json.dumps(document.structure.model_dump())`
- `canonical_document` lives in `reflect/structured_doc.py`, which is out of area. The Go port needs byte-exact markdown rendering, so it must be fuzzed (ladder level 4).
- The search_vector expression comes from `pg_search_vector_expr(native_inline=False)`. For native tsvector it is probably empty, since the column is GENERATED (unverified).
- `description` is the literal `' '` (a single space).

### 2.3 Refresh pipeline: `_execute_mental_model_refresh` (ME:18758-19697)

Inputs: the mental model row, its trigger dict, the request context, a forced mode, and any rejection feedback.

1. **Trigger parse.**

   | Key | Default |
   |---|---|
   | `fact_types` | — |
   | `exclude_mental_models` | — |
   | `exclude_mental_model_ids` | — |
   | `include_chunks` | — |
   | `recall_max_tokens` | — |
   | `recall_chunks_max_tokens` | — |
   | `reflect_search_observations_max_tokens` | `DEFAULT_OBSERVATIONS_TOOL_MAX_TOKENS` |
   | `reflect_search_observations_include_entities` | True |
   | `budget` | `Budget.MID` |
   | `mode` | `"full"`; can be overridden by the payload `_mode`, or forced to full on a redraft |

2. **Delta eligibility.** All of these must hold:
   - `mode == "delta"`;
   - current content is non-empty and does not start with `"Generating content..."`, else fallback `no_baseline_content`;
   - `last_refreshed_source_query` is None or equals the current `source_query`, else fallback `source_query_changed`.

3. **Retractions (delta only).**
   - Load `based_on` fact ids from `reflect_response`, then `store.live_memory_ids(ids)`, then `partition_retracted`.
   - If `enable_observations` and consolidation is pending, the retraction pass is deferred.
   - Otherwise, if `retracted.unresolvable`, delta is switched off with fallback `grounding_gone`.

4. **Scope.**
   - `tag_filtering = _resolve_refresh_tag_filtering(mm, trigger, scope)`:
     - trigger `tag_groups` override everything;
     - else `tags_match` from the trigger;
     - else `all_strict` if the model has tags;
     - else `any`.
     - `scope_tag_groups` are AND-ed in as a leaf.
   - `exclude_ids = sorted({*trigger.exclude_mental_model_ids, mm_id})`. The sort makes this deterministic.

5. **Cutoff.** `cutoff = SELECT current_timestamp` (the DB snapshot, §1 18500). If the row is gone, the run aborts.

6. **Sources.**
   - `newest_in_scope = store.newest_memory_updated_at(until=cutoff, since=created_after if delta, fact_types, tags…)`.
   - `has_sources = newest_in_scope is not None`, or (if `not exclude_mental_models`) `_siblings_are_a_source(...)`.

7. **Delta gate (optional, §2.5).** If the gate returns a result, reflect is skipped and the code synthesizes `ReflectResult(text="", based_on=gate.kept)`. The payload records `delta_gate={memories, kept}`.

8. **Reflect.**
   - If there are no sources: an empty reflect result and `reflect_skipped="no_sources_in_scope"`.
   - Otherwise it calls:
     ```python
     reflect_async(
         bank_id,
         source_query,
         context=build_mental_model_refresh_context(name, delta=…) + rejection feedback,
         answer_as_document=True,
         created_before=cutoff,
         created_after=(last_memory_seen_at or last_refreshed_at) if delta else None,
         reflect_search_mental_models_max_tokens_override=REFRESH_MENTAL_MODELS_SEARCH_MAX_TOKENS,
         max_tokens=stored max_tokens,
         exclude ids,
         budget,
         …
     )
     ```
   - Reflect itself is covered in a separate note.

9. **based_on serialisation.**
   - Each entry is `{id, text, type, context}`.
   - In delta mode, the previous `based_on` entries are merged with the new ones, de-duplicated by id. Previous entries keep their order and new ones are appended (verify exact order in code before porting; I read it as previous-then-new).

10. **Delta leg (structured ops).** Only when `use_delta` and there are supporting facts.
    - Prompt: `STRUCTURED_RETRACTION_SYSTEM_PROMPT` when there are retractions, else `STRUCTURED_DELTA_SYSTEM_PROMPT`.
    - Call: `request_delta_operations(...)` with `max_completion_tokens=reflect_max_completion_tokens` and `temperature=llm_temperature_mental_model_refresh`.
    - Document budget: `doc_max_tokens = stored_max_tokens or 2048`; `budget = max(2048, int(doc_max_tokens*1.5))`.
    - `count_prompt_tokens` gives `document_tokens` and `budget`, which go into the payload.
    - Order of steps:
      1. the unsay pass for retracted facts runs first;
      2. `drop_inline_citations`;
      3. `prune_based_on`.
    - Early exit when there are no supporting facts: outcome `content_written` if retractions changed the document, else `content_preserved_no_new_facts`.
    - All ops skipped → fallback `delta_ops_all_skipped`.
    - An exception gives fallback `delta_ops_failed`. Transient and rate-limit errors are re-raised instead.

11. **Outcome selection.** Evaluated in order:

    ```
    write_empty = gone_citations > 0 and not has_sources
    if not has_sources and not delta_applied and not write_empty: content_preserved_no_new_facts
    elif final_content.strip()=="" and no gate:                   refresh_failed_empty_candidate
    elif use_delta and not delta_applied and created_after:       refresh_failed_delta_not_applied
    elif render_document(reflect.document or split_markdown(text)) != current: content_written
    else:                                                          content_unchanged
    ```

12. **Payload.**
    - `duration_ms` is taken with `time.perf_counter` (ME:18790, 19251).
    - Diagnostics: tool-call summary (`_summarize_refresh_tool_calls`), `retrieved_facts` (`_count_retrieved_facts`) and warnings.

### 2.4 Watermark and siblings

- `_mental_model_scope_watermark` (ME:18520):
  - `current = COALESCE(last_memory_seen_at, last_refreshed_at)`
  - `newest = store.newest_memory_updated_at(until=cutoff, since=created_after, …)`
  - result: `(None, None)` if newest is None; otherwise `max(newest, current)` when current is set, else `newest`.
  - The result is stored as `last_memory_seen_at`.
- `_siblings_are_a_source` (ME:18695) returns False when the model has content and has read memories. Otherwise it counts sibling models:
  ```sql
  SELECT COUNT(*) FROM mental_models
  WHERE bank_id=$1 AND id != ALL($2::text[])
    AND LENGTH(TRIM(content))>0 AND content NOT LIKE 'Generating content...%'
    <PageTagFilter clause, params from $4>
  ```

### 2.5 Delta gate (ME:18582)

1. Preconditions: `_reflect_decision_model()` is configured and `resolved.mental_model_delta_use_decision_model` is set.
2. Load `memories_updated_between(since, until=cutoff, limit=max+1)`, where `max = config.mental_model_delta_gate_max_memories`. More than `max` rows → return None (no gate).
3. For each memory, call `decision_model.could_change_page(source_query, current_content, memory_text)`. Calls run concurrently under `asyncio.Semaphore(8)` inside a `TaskGroup`.
4. Failure handling: if the **first** call fails, the gate returns None and the refresh falls through to a normal reflect. A later failure counts as `True` (keep).
5. Kept memories are grouped by fact_type. If any were kept, active untagged directives are attached via `list_directives(isolation_mode=True, active_only=True)`.
6. "First" is ambiguous under concurrency. In the Go port, at concurrency 1, this is the memory at index 0. The Python behaviour with Semaphore(8) is order-dependent, so it belongs on the exact-mode list.

### 2.6 refresh_mental_model (ME:19699)

1. `@timed_operation_method`. Loads the model with `get_mental_model`; checks the write scope; opens `create_operation_span` and `operation_run(bank, "refresh_mental_model")`.
2. Runs up to `_MAX_CANDIDATE_REDRAFTS=3` iterations: execute, then validate the candidate (the validator extension; with no validator this is a single pass). A redraft forces mode `full`.
3. `ReflectToolExecutionError` / `ReflectNoAnswerError` → `_record_mental_model_refresh_failure(pause_automatic = not transient)`, then raise `MentalModelRefreshError`.
4. Sets `reflect_response.outcome`. If `trigger.keep_trace`, the trace is kept in reflect_response.
5. With a `response_schema`, `_generate_structured_output` makes another **LLM** call.
6. On a failure outcome, `_preserve_and_fail`:
   - writes `reflect_response` with `refresh_skipped`, the previous structured_output and the previous based_on;
   - records the failure;
   - raises.
7. On success:
   ```python
   update_mental_model(
       content, reflect_response, last_refreshed_source_query=source_query,
       refresh_watermark, refresh_completed=True,
       full_refresh_completed=(effective_mode=="full"), structured_content,
   )
   ```

### 2.7 update_mental_model (ME:20108)

1. Scope checks.
2. If content arrives without a structure, it is passed through `canonical_document`.
3. Re-embedding:
   - If name or content changes, the model is re-embedded as `"{name} {content}"` before the transaction.
   - When the trigger or the document changes, the transaction takes `SELECT trigger, tags, name, content, reflect_response FROM mental_models WHERE … FOR UPDATE`.
   - If the half that was not supplied moved concurrently (for example the name changed while the content was being updated), it re-embeds inside the transaction.
4. Dynamic SET list. Parameters are numbered in append order; Go must reproduce the same order only if SQL text is compared, which it is not.

   | Column | When / value |
   |---|---|
   | `name=$n::text` | name supplied |
   | `content` | content supplied |
   | `embedding` | re-embedded |
   | `last_refreshed_at=NOW()`, `last_refresh_failed_at=NULL` | content changed or `refresh_completed` |
   | `last_full_refreshed_at=NOW()` | `full_refresh_completed` |
   | `last_memory_seen_at` | watermark set |
   | `reflect_response` | JSON |
   | `source_query`, `max_tokens`, `tags` | supplied |
   | `trigger` | `_merge_trigger(supplied, base=current)` |
   | `last_refreshed_source_query` | supplied |
   | `structured_content` | supplied |
   | `search_vector` | vchord only, so dropped in the port |

5. No updates → returns None.
6. History: if `config.enable_mental_model_history` and the content changed, `_append_mental_model_history` stores `{"previous_content": old, "previous_reflect_response": {based_on, trace}}` (a slimmed copy).

### 2.8 History trim (ME:20488)

```sql
INSERT INTO mental_model_history (mental_model_id, bank_id, content, changed_at) VALUES ($1,$2,$3::jsonb, now());
DELETE FROM mental_model_history
WHERE mental_model_id=$1 AND bank_id=$2 AND <kind_pred>
  AND id NOT IN (SELECT id FROM mental_model_history WHERE … AND <kind_pred>
                 ORDER BY changed_at DESC, id DESC LIMIT $3);
```

- `kind_pred` for failure rows: `content->>'kind'='refresh_failed'`.
- `kind_pred` for version rows: `(content->>'kind' IS NULL OR content->>'kind' <> 'refresh_failed')`.
- Each kind is trimmed separately, with its own limit from config.
- Two inserts in one transaction get the same `now()`, so the `id` tie-break matters. `id` is a serial or identity column (unverified type), which makes the trim deterministic.

### 2.9 Staleness (ME:21866-22120)

- `compute_mental_model_is_stale`:
  - `scope = _mental_model_stale_scope(mm)`. Its `since` is `last_memory_seen_at or last_refreshed_at`; naive timestamps are treated as UTC; tags are made strict via `strict_tags_match`.
  - No scope → `True`.
  - Otherwise `store.mental_model_is_stale(scope, cited_ids)`.
- `compute_mental_models_are_stale` (batch):
  - Shortcut: the bank write watermark `store.latest_memory_write_at` plus `_may_need_refresh`.
  - Otherwise `store.any_memory_updated_since_batch`.
- `_submit_refreshes_for_retracted_grounding`:
  - Skipped when the LLM provider is `none`, or when observations are enabled and consolidation is pending.
  - Otherwise selects models with `trigger->>'refresh_after_consolidation'='true'` or a `refresh_cron`, and whose grounding was retracted. For each it calls `submit_async_refresh_mental_model(skip_if_in_flight=True)`.

### 2.10 Pause

```sql
_MM_REFRESH_PAUSED_SQL = "last_refresh_failed_at IS NOT NULL AND (last_refreshed_at IS NULL OR last_refresh_failed_at > last_refreshed_at)"
```

- An automatic refresh on a paused model returns `{"paused": True}` and enqueues nothing.
- A manual refresh clears the park via `_clear_refresh_park`.

## 3. Pages (knowledge pages, kept — not the deferred knowledge banks)

### 3.1 Trigger defaults

- `PAGE_DEFAULT_TRIGGER = {"mode":"delta","fact_types":["observation"],"exclude_mental_models":True,"refresh_after_consolidation":True}` (ME:20785).
- `_merge_trigger(supplied, base)`:
  1. Supplying both `refresh_after_consolidation` and `refresh_cron` is a `ValueError`.
  2. `merged = {**(base or default), **supplied}`.
  3. Setting `refresh_cron` alone pops `refresh_after_consolidation`, and vice versa.
- For a new page: `trigger = _merge_trigger(trigger, base=_merge_trigger(bank_config.page_default_trigger))`.

### 3.2 create_page_folder / create_page

- Folder:
  - id is `kf-{uuid4().hex}`;
  - `INSERT INTO knowledge_pages (…, kind='folder', …)` after `_kp_lock_bank`.
- Page:
  - ids are `mm-{hex}` and `kp-{hex}`; max_tokens defaults to 4096.
  - One transaction:
    1. `_ensure_bank_exists`
    2. `_kp_lock_bank`
    3. assert the parent is a folder in the same bank
    4. insert the mental model (§2.2 shape, but with the page trigger)
    5. insert the knowledge_pages row
  - A UniqueViolation on `uq_kp_folder_pagename` returns None, which the route turns into 409.

### 3.3 search_pages (ME:21269)

- `limit = clamp(limit, 1, 50)`; `fetch = min(max(limit*4, 40), 200)`.
- The query embedding uses `input_type="query"`.
- Arms:
  - vector: cosine distance on mental_models rows that back pages;
  - BM25: `tokenize_query`, then `build_bm25_query_text(lang='english')`, then `page_bm25_arm`. Only when the bank's `enable_text_search` is set; production has it false, so search is **vector-only**.
- Fusion:
  - vector-only or BM25-only score: `61/(60+row_number)`, which is 1.0 for rank 1;
  - fused score: `(61/2)*(1/(60+vec.rnk) + 1/(60+bm.rnk))`.
  - Ties are broken by id (verify in the SQL before porting).
- Snippet: `content[:280].strip()`, or `EMPTY_PAGE_NOTICE` when empty.
- Equivalence: scores are rational in the ranks, so they are exactly reproducible; ranks depend on exact vector distances (see Risks).

### 3.4 update_page_node (ME:21540)

- A `KEEP_PARENT` sentinel distinguishes "no move" from "move to root".
- One validator op per action (rename, move, edit).
- A move runs a cycle check in Python: walk up the parents with a `seen` set and reject if the walk reaches the node itself.
- Then `UPDATE knowledge_pages SET …, updated_at=now()` and a nested `update_mental_model(conn=conn)` in the same transaction.
- A violation of `uq_kp_folder_pagename` → 409.

## 4. Stats and timeseries

### 4.1 Bank stats

- `_compute_bank_stats` (ME:17451) sources:
  - `store.count_memories`
  - `store.link_counts`
  - `SELECT status, COUNT(*) FROM async_operations WHERE bank_id=$1 GROUP BY status`
  - `count_bank_documents`
  - `consolidation_freshness` → `last_consolidated_at`, `last_memory_write_at`, `pending`, `failed`
  - `SELECT COUNT(*) FROM mental_models WHERE bank_id=$1 AND <_MM_REFRESH_PAUSED_SQL>`
- Response keys:
  `bank_id, node_counts, link_counts, link_counts_by_fact_type={}, link_breakdown=[], operations, total_documents, last_consolidated_at (iso), last_memory_write_at, pending_consolidation, failed_consolidation, total_observations, paused_mental_models`.
- Cache: on PG this is `DistributedBankStatsCache` (ME:3676), which stores rows in `bank_stats_cache(bank_id PK, payload jsonb, computed_at)` and upserts with ON CONFLICT. The TTL is `config.bank_stats_cache_ttl_seconds`; `force_refresh` bypasses it.
- **Gate impact:** this cache table must be excluded from canonical dumps, or computed_at normalised.

### 4.2 Memories timeseries (ME:17636)

Periods (ME:1934):

| period | window | trunc | step | count |
|---|---|---|---|---|
| 1h | 1 hour | minute | 1m | 60 |
| 12h | 12 hours | hour | 1h | 12 |
| 1d | 24 hours | hour | 1h | 24 |
| 7d | 7 days | day | 1d | 7 |
| 30d | 30 days | day | 1d | 30 |
| 90d | 90 days | day | 1d | 90 |

Algorithm:
1. An unknown period becomes `7d`. `time_field` must be one of `created_at`, `mentioned_at`, `occurred_start`; anything else becomes `created_at`.
2. `since = now_utc() - step*count` (ME:17678).
3. SQL: `SELECT date_trunc('<trunc>', <field>) AS bucket, fact_type, COUNT(*) … WHERE bank_id AND <field> >= since GROUP BY 1,2`.
4. A second `now_utc` is taken (ME:17695) and truncated to the unit, giving `end`.
5. Buckets are `end - step*(count-1-i)` for i in 0..count-1, keyed by ISO string.
6. Rows whose bucket is not in the map are skipped.
7. Fact types: world, experience, observation.

The two `now()` calls can straddle a bucket boundary. Go must take one clock reading, or replicate two reads from the injectable clock (a frozen clock makes them equal anyway).

## 5. Directives (ME:22385-22780)

- `list_directives`:
  - Tag clause: `((tags IS NULL OR tags='{}') OR (<clause>))`. Untagged directives always apply.
  - `isolation_mode` with no tag filter returns untagged directives only.
  - `active_only` adds `is_active`.
  - Order: `priority DESC, created_at DESC, id DESC`.
- `get_directive`: UUID check.
- `create_directive`: `_check_directive_priority`, then a transaction with `_ensure_bank_exists` and INSERT. The id comes from the DB default (gen_random_uuid, unverified).
- `update_directive`: dynamic SET plus `updated_at=now()`.
- `delete_directive`: plain delete.

## 6. Operations and enqueue

### 6.1 `_submit_async_operation` (ME:23830)

```
operation_id = uuid4()
full_payload = {type, operation_id, bank_id, **task_payload}
tx:
  SELECT 1 FROM banks WHERE bank_id=$1 [FOR NO KEY UPDATE if dedupe_by_bank]   -- none → 404
  if dedupe_by_bank:
     rows = SELECT … FROM async_operations WHERE bank_id AND operation_type AND status='pending' [OR 'processing' if includes_processing]
     skip excluded id; only unscoped rows (payload observation_scopes IS NULL) are eligible
     if hit: merge pending_refresh_tags = sorted(union(old,new)); UPDATE task_payload; return {operation_id: hit, deduplicated: True}
  if dedupe_in_flight_payload_key:
     SELECT … WHERE task_payload->>'key' = $3 ORDER BY created_at LIMIT 1 → return existing
  INSERT INTO async_operations (operation_id, bank_id, operation_type, result_metadata, status='pending', task_payload::jsonb, serialization_key)
after commit: _task_backend.submit_task(full_payload)
```

- The bank row lock (`FOR NO KEY UPDATE`) is what serializes concurrent dedupe submits per bank.
- **TLA+ model input:**
  - dedupe is a check-then-act under that lock;
  - the `dedupe_in_flight_payload_key` path does **not** take the lock unless dedupe_by_bank is also set (verify), so two concurrent refresh submits for the same mental model could both insert. The serialization_key `mental_model:<id>` then serializes their execution.

### 6.2 submit_async_retain (ME:24182)

1. Validation:
   - validator, `_check_retain_writes`, `sanitize_value` on the contents;
   - `_validate_retain_update_modes`: append mode requires a document_id and `store_document_text`;
   - duplicate document_ids in one request → ValueError.
2. Idempotent replay: a client-provided `operation_id` that already exists returns the stored result (`_resolve_retain_replay`). A different payload under the same id is a conflict error.
3. Split: `_split_contents_into_async_children` (ME:1631) packs items greedily by `count_tokens(content)` up to `config.retain_batch_tokens`. An oversized item becomes its own child. The tokenizer must be identical in Go (tiktoken cl100k, unverified encoding).
4. One transaction:
   - `_ensure_bank_exists`.
   - Parent row:
     - type `batch_retain`, `task_payload` NULL;
     - `result_metadata = BatchRetainParentMetadata{items_count, total_tokens, num_sub_batches, document_id}`.
   - Child rows:
     - type `retain`, `operation_id = uuid4()` each;
     - `result_metadata = BatchRetainChildMetadata{items_count, parent_operation_id, sub_batch_index (1-based), total_sub_batches, document_id}`;
     - payload `{type:"batch_retain", operation_id, bank_id, contents, document_tags?, strategy?, _tenant_id?, _api_key_id?, trace ctx}`;
     - `serialization_key` = the document_id when there is exactly one document in the request, else NULL.
5. A UniqueViolation (backstop for a concurrent idempotent submit) falls back to replay.
6. Returns `{operation_id: parent, items_count}`.

### 6.3 Consolidation and graph maintenance

- Consolidation:
  - The payload can carry `observation_scopes`, `pending_refresh_tags` and `caller_requested`.
  - `dedupe_by_bank` applies only when unscoped.
- Graph maintenance:
  - Enqueues only if one of the queue tables has rows for the bank.
  - Dedupe includes processing rows.

### 6.4 submit_async_refresh_mental_model (ME:25019)

1. `_raise_if_mental_model_refresh_unavailable`: provider `none` → `LLMNotAvailableError`.
2. An automatic refresh on a paused model → `{"paused": True}`.
3. Enqueue:
   - payload `{mental_model_id, _automatic?: True, _mode?: "full", …}`
   - result_metadata `{mental_model_id, name}`
   - `dedupe_in_flight_payload_key="mental_model_id"`, with `includes_processing=skip_if_in_flight`
   - `serialization_key="mental_model:<id>"`
4. Afterwards:
   - `_clear_refresh_park` for a manual refresh;
   - `_upgrade_queued_refresh_to_full`: if a full refresh is requested and a pending row exists, set `_mode="full"` in its payload. This is a read-modify-write without a row lock (race: a worker may claim the row between read and write — benign, the upgrade is then lost; note as a deviation candidate).

### 6.5 Operation read/admin endpoints

- `list_operations`:
  - Filters: status, operation_type. `exclude_parents` adds `NOT (result_metadata::jsonb @> '{"is_parent": true}')`.
  - Order: `created_at DESC`, then LIMIT/OFFSET. There is no id tie-break, so rows inserted in one transaction (same `now()`) come out in nondeterministic order. Parent and children of a batch retain share `created_at`. **Gate:** compare as sets per created_at, or add `operation_id` as the tie-break deliberately (a recorded deviation).
  - Item fields: `id, task_type, operation_id, operation_type, items_count, document_id, filename(original_filename), mental_model_id, details, created_at, updated_at, status, error_message, retry_count, next_retry_at, progress`. `details` comes from `_operation_details` and is only set for refresh_mental_model (outcome, failure_reason).
- `get_operation_status`:
  - For a parent, loads children with `WHERE result_metadata @> {"parent_operation_id": id} ORDER BY (result_metadata->>'sub_batch_index')::int` and aggregates their status.
  - Self-heal: a parent stuck in pending whose children are all terminal gets `UPDATE … SET status=<agg>, updated_at=NOW(), completed_at=NOW()`. A GET therefore writes, which matters for read-only shadow mode.
  - Not found → `status:"not_found"` (not a 404).
  - A scoped caller never gets `task_payload`.
- `cancel_operation`:
  - Only pending or processing; anything else → 409.
  - `UPDATE … SET status='cancelled', updated_at=now() WHERE operation_id AND bank_id AND status IN ('pending','processing') RETURNING`.
  - Then `_maybe_update_parent_operation` in its own transaction, best-effort.
  - A processing task is not interrupted here; the worker observes the cancellation (queue note).
- `retry_operation`:
  - Conditional UPDATE: `status='pending'`, `error_message/completed_at/next_retry_at/worker_id/claimed_at=NULL`, `retry_count=0`, `updated_at=NOW()`.
  - Applies when `(status IN ('failed','cancelled') OR (status='pending' AND next_retry_at > NOW())) AND task_payload IS NOT NULL`.
  - For a batch_retain parent: re-queues the eligible children, then revives the parent if any child is not completed; otherwise 409.
  - A NULL payload → 409 ("restored operations…"). Imported and restored ops have their payload stripped.
- `delete_operation`: only failed, cancelled or completed rows; then `_delete_operation_export_archive` (ME:4485), which removes the stored export ZIP for export ops.
- Supersede helpers:
  - `_supersede_by_newer_retain_of_same_document`: self-join on `serialization_key`, newer by `created_at` then `operation_id`; merges `superseded_by` into result_metadata.
  - `_mark_operation_superseded`: `status='cancelled'`, `error_message[:5000]`, `updated_at=now()`.

## 7. Transfer (export / import) — "later" phase

Files read: `engine/transfer/__init__.py`, `schema.py`, `export.py`, `importer.py` fully; `stream_archive.py` up to ~line 200; `engine/memories/pg/transfer.py` (orderings only).

### 7.1 Archive format (SCHEMA_VERSION = 1)

- ZIP entries, in the order `stream_export_bank` writes them:
  1. `documents/NNNNNN.json` (one TransferDocument each)
  2. `observations.json`
  3. blobs and `attachments.json` (deferred)
  4. `data/*.json` (bank config rows: banks, directives, webhooks…)
  5. `mental_model_history.json` (ids dropped)
  6. `mental_models.json`
  7. `knowledge_pages.json`
  8. `history/*` (`audit_log`, `llm_requests`; only with `TransferScope.history`)
  9. `manifest.json` last, with `exported_at=now`, counts, `archive_type` documents|bank, scope and `bank_rows_json_encoding`.
- Pydantic models (`schema.py`):
  - `TransferFact` carries text, source_id, fact_type, context, event_date, occurred_start/end, mentioned_at, metadata, tags, observation_scopes, chunk_index, entities **by name**, causal_relations **by ordinal** within the document, and lifecycle timestamps. A `finite_utc` validator applies.
  - `TransferChunk`.
  - `TransferObservation` has sources as (document, ordinal) pairs, plus proof_count.
  - Also `TransferDocument`, `TransferPage`, `TransferAttachment`, `TransferManifest`.
- Table groups:
  - not exported (replayed instead): documents, chunks, memory_units, entities, unit_entities, memory_links, entity_cooccurrences, observation_history;
  - skipped: file_storage, bank_aliases, kb_*;
  - derived columns stripped from rows: `embedding`, `search_vector`.
- Orderings (matter for ordinals):
  - Documents: `ORDER BY created_at, id` (pg/transfer.py:74, 108).
  - Facts: `ORDER BY document_id, created_at, id` (pg/transfer.py:241). Causal ordinals depend on this.
  - Chunks: `ORDER BY document_id, chunk_index`.
  - Entities per fact: `ORDER BY e.canonical_name`.
  - Observations: `ORDER BY created_at, id`.
  - Config dumps: banks by bank_id; directives, webhooks and mental_models by id. Keyset paging, page size 100.
  - Pages: recursive CTE ordered by depth, sort_order, id.
- JSON encoding of row values (`_row_json_default`): datetime → isoformat, UUID → str, Decimal → str, bytes → base64.
- ZIP writer (`stream_archive.py`):
  - custom streaming PKZIP with data descriptors, Zip64, DEFLATE level 6 (level 0 for blobs);
  - DOS timestamps come from `datetime.now()` (stream_archive.py:127, local time).
  - Archive bytes are therefore nondeterministic. Compare **decoded entries**, not bytes. Go's `archive/zip` produces different deflate output anyway, so byte-equality is impossible and not a goal.

### 7.2 Import (`importer.py`)

- Batch sizes: embed 128, documents 50, facts 2000, observations 500, row restore 500.
- `on_conflict`: `skip`, `replace` or `new-id` (uuid4).
- Fact replay pipeline:
  1. `_to_extracted_fact`
  2. `augment_texts_with_dates`
  3. embed (**embedding calls**, recorded and replayed)
  4. `orchestrator._process_extracted_facts`
  5. `_pre_resolve_phase1` (entity resolution)
  6. `handle_document_tracking`
  7. `store_chunks_batch`
  8. `_insert_facts_and_links`
  9. legacy causal links
  10. `restore_fact_lifecycle` (created_at, consolidated_at, consolidation_failed_at)

  This reuses the retain pipeline. The Go transfer import therefore depends on phase 2 (retain) being byte-exact.
- Observations: `store.import_transfer_observations`, embedding the raw text.
- `_restore_rows`:
  - generic: column types from `information_schema`;
  - jsonb handling depends on `bank_rows_json_encoding` (`decoded` from the CLI, otherwise string);
  - `INSERT … ON CONFLICT DO NOTHING` via executemany.
- Mental models:
  - re-embedded as `"{name} {content}"`;
  - based_on ids are remapped to the new fact ids;
  - directive and webhook ids are dropped on bank rename (new ids from the DB default);
  - a fresh `banks.internal_id` is minted;
  - in-flight operations are dropped; `task_payload` is stripped from the rest, which is why retry later returns 409.
- Pages: restored topologically; uuid4 only on id collision.
- `datetime.now(UTC)` fallbacks at importer.py:2140 and 2151 (missing lifecycle timestamps).

## 8. Admin CLI (`admin/cli.py`, `admin/reembed.py`) — "later" phase

Commands: `backup`, `restore`, `run-db-migration`, `repair-bank`, `rename-bank`, `export-bank`, `import-bank`, `decommission-worker`, `decommission-workers`, `worker-status`, `reembed`, plus `chatgpt` and `cloud` sub-apps (not read; likely drop).

### 8.1 backup / restore (MANIFEST_VERSION "2")

- Backup:
  - `BACKUP_TABLES` (cli.py:63) has 28 tables in FK order. `_effective_backup_tables()` appends tenant-extension tables.
  - One `REPEATABLE READ` transaction.
  - Per table:
    1. columns from `pg_attribute`: non-dropped, `attgenerated = ''`, ordered by attnum, with type from `format_type`;
    2. `COPY … TO STDOUT (FORMAT binary)` with an explicit column list;
    3. zip entry `<table>.bin` (ZIP_DEFLATED);
    4. manifest entry `{rows, size_bytes, columns:[{name,type_name}]}`.
  - Manifest: `{version:"2", created_at: now (UTC iso), schema, tables}`.
- Restore:
  1. Read the manifest; reject any version other than "2".
  2. `_validate_restore_schema`, before any destructive work:
     - a type mismatch (exact `format_type` string) is fatal;
     - a column missing from the target is dropped from the stream (`_strip_binary_copy_fields`).
  3. One transaction:
     - `TRUNCATE` the tables in reverse order (via `admin_truncate_tables`, CASCADE; unverified exact SQL);
     - `COPY FROM` each table in forward order (tables absent from the zip are skipped);
     - `_sync_owned_sequences`: for every non-cyclic identity sequence, `ALTER SEQUENCE … RESTART WITH max(col)` and then `nextval` once, giving `setval(max, true)` semantics; or restart at seqstart when the table is empty.
- Binary COPY stripping (cli.py:130-180):
  - header: 11-byte signature, int32 flags, int32 extension length;
  - each tuple: int16 field count, then per field an int32 length (-1 means NULL) followed by the bytes;
  - trailer: int16 -1.
- **Go:** pgx v5 supports `CopyTo` and `CopyFrom` with raw binary IO (`conn.PgConn().CopyTo(ctx, w, "COPY … TO STDOUT (FORMAT binary)")`). The stripper is about 60 LOC.
- **Cross-compat:** a Go backup must restore under Python and the reverse. The format is just PG binary COPY plus a JSON manifest, so this is achievable and testable.

### 8.2 Other commands

- `repair-bank`:
  - per schema and bank: `reconcile_bank_vector_indexes` (only with per-bank indexes), `admin_sweep_orphan_observations`, `admin_rebuild_observation_search_vectors`, and optionally attachment reclaim with grace `ATTACHMENT_SWEEP_GRACE` relative to `now()` (cli.py:767);
  - one autocommit connection, because `CREATE INDEX CONCURRENTLY` cannot run in a transaction;
  - a per-schema failure is isolated; a lost connection stops the sweep.
- `rename-bank`:
  1. Flip the rigid bank_id FKs to `DEFERRABLE INITIALLY IMMEDIATE` (short transactions, lock timeout 5 s).
  2. Transaction:
     - `SELECT … FOR UPDATE` on the old bank;
     - check the new id is not a bank or a foreign alias;
     - check there are no pending or processing operations;
     - find every base table with a `bank_id` column (catalog query);
     - `SET CONSTRAINTS ALL DEFERRED`, `admin_move_bank_id`, `SET CONSTRAINTS ALL IMMEDIATE`;
     - commit, or roll back on dry-run.
  3. Restore NOT DEFERRABLE.
  4. Move stored files (copy, repoint, then delete the old prefix).
  5. Rebuild per-bank partial vector indexes.
- `decommission-worker(s)`: `UPDATE async_operations SET status='pending', worker_id=NULL, claimed_at=NULL, updated_at=now() WHERE [worker_id=$1 AND] status='processing'`.
- `worker-status`: `SELECT …, now()-claimed_at, now()-updated_at FROM async_operations WHERE status='processing' ORDER BY worker_id, claimed_at`.
- `export-bank`: writes to a temp file (`.tmp.<uuid4[:8]>`) and then `os.replace`. `import-bank` boots a full MemoryEngine and calls `import_bank_async` (ME:9393).

### 8.3 reembed (in-place model switch, Postgres only, resumable)

Tables: `memory_units` (source column `text`) and `mental_models` (`name`, `content`). Steps per schema:
1. `ALTER TABLE … ADD COLUMN IF NOT EXISTS embedding_next vector(dim)`. The column comment records the model id; a mismatch drops and recreates the column.
2. Trigger `hindsight_reembed` (BEFORE INSERT OR UPDATE): on UPDATE, if `embedding` or a source column `IS DISTINCT FROM` OLD, set `NEW.embedding_next := NULL`.
3. `DROP INDEX CONCURRENTLY` the old vector indexes. Create a partial todo index `(keys) WHERE embedding_next IS NULL AND embedding IS NOT NULL`.
4. Fill passes:
   - keyset batches (default 256), each read together with `xmin::text`;
   - embed, up to `concurrency` batches in flight (default 4) under a semaphore; the single connection is guarded by a lock;
   - write back with `UPDATE … FROM unnest(keys…, versions, vectors) WHERE xmin::text = version` (optimistic concurrency);
   - repeat until a pass returns fewer rows than the batch size.
5. Build the vector indexes on `embedding_next` CONCURRENTLY (skipped below the row threshold; HNSW refuses dim > 2000).
6. Swap, retried up to `_SWAP_LOCK_ATTEMPTS = 20` (reembed.py:66):
   - `SET LOCAL lock_timeout='5s'`;
   - `LOCK … IN SHARE ROW EXCLUSIVE MODE`;
   - a final fill pass;
   - `DROP COLUMN embedding`, `RENAME embedding_next TO embedding`;
   - install the guard body: raise SQLSTATE `REEMBED_GUARD_SQLSTATE` when `current_setting('hindsight.embedding_model', true)` differs from the new model and a vector is being written.
7. `--finish` drops the trigger and function.
- **Go impact even before porting reembed:** every Go DB connection must set `hindsight.embedding_model` (`EMBEDDING_MODEL_SETTING`, embeddings.py:2539) in its pool init callback, as Python does (ME:6744). The value is `embedding_model_id()` = `f"{provider_name}:{model}:{dimension}"` (embeddings.py:2560-2567); for production this is presumably `openai:text-embedding-3-small:1536` (provider_name unverified for OpenRouter). Python also opens its pool with `statement_cache_size=0`. Go must also handle the guard SQLSTATE: the worker defers the write and HTTP answers 503. Without this, a Go server running next to a half-finished reembed would write rejected rows.

Text embedded for a fact (`fact_embedding_text`): observations embed their raw text; other facts go through `augment_texts_with_dates([ExtractedFact], format_readable_date)`, with entities from `unit_entities` JOIN `entities.canonical_name` (array order unspecified in the SQL, a nondeterminism if entity names affect the text; verify in `augment_texts_with_dates`).

## 9. knowledge/** (deferred) — summary

- What it is: "knowledge banks", a separate bank kind (`banks.kind TEXT NOT NULL DEFAULT 'memory'`, value `'knowledge'`).
  - They ingest files and texts into passages, embed them with a **multimodal** embedder (local EmbeddingGemma 2, Gemini, Vertex, Voyage, Cohere, OpenAI-compatible, or text-only) and search by nearest passage.
  - **No LLM anywhere** (service.py docstring).
  - Ingestion runs as a `knowledge_ingest` async operation. PDFs become page images; audio and video become windows via PyAV; text becomes ~128-token structure-first passages with exact character offsets (text_passages.py).
  - Pluggable ingest strategies (extension classes per file type) and a pluggable `KnowledgeStore`.
- Routes: 22, under `/v1/default/knowledge-banks` (routes.py:580-1068):
  - bank CRUD and config;
  - stats/timeseries;
  - files/ingest and ingest;
  - documents (list, get, delete, file download, passage media);
  - operations (list, get, cancel, retry, delete);
  - tags;
  - search.
- Schema footprint (alembic `k7b1c2d3e4f5`, plus `kbtok1a2b3c4` for content_tokens and `300fe58170e9` for keywords without language):
  - `kb_documents`: PK (bank_id, document_id), FK banks ON DELETE CASCADE. Columns: filename, content_type, media_type, language, size_bytes, storage_key, content_hash, status, error, passage_count, tags text[], source_document_id, created_at, updated_at. GIN index on tags.
  - `kb_passages`: PK (bank_id, document_id, idx); modality, text, page, start_ms, end_ms, media_key; `embedding vector` (no fixed dim); `search_vector tsvector`. One HNSW index per bank (store.py docstring).
  - `kb_passage_vectors`: PK (bank_id, document_id, idx, role, n), extra vectors per passage.
  - `kb_staged_passages` and `kb_staged_passage_vectors`: staging copies for the atomic swap-in.
  - Per-bank overrides live in `banks.config` under the `kb_<field>` prefix (bank_config.py).
- Port implications while deferred:
  - Go must still open a DB that has these tables (no migration); include them in backup/restore (they are in `BACKUP_TABLES`); and refuse knowledge banks in memory routes (`refuse_knowledge_bank` → 400, ME:22197+).
  - `bank_kind_on_conn` (`engine/retain/bank_utils.py:259`) is the check.

## 10. Proposed Go packages (part C)

| Package | Responsibility | Python sources | Est. Go LOC |
|---|---|---|---|
| `internal/mentalmodels` | CRUD, row mapping and detail levels, history trim, clear and delete, embedding text, pinned insert | ME 17806-18084, 18310-18498, 20108-20783, 22122-22195 | 1 400 |
| `internal/mentalmodels/refresh` | pipeline (§2.3), watermark, siblings, delta gate, delta ops leg, outcome selection, redraft loop, failure and pause | ME 18500-20106, 20560-20622, 25190-25270 + ME helpers 2117-2477 | 2 200 |
| `internal/mentalmodels/staleness` | is_stale and batch staleness; retracted-grounding resubmits | ME 21866-22120 | 300 |
| `internal/pages` | tree CRUD, trigger merge, bank lock, cycle check, RRF search, export | ME 20785-21864 | 1 300 |
| `internal/directives` | CRUD and tag rules | ME 22385-22780 | 350 |
| `internal/banks` (part) | update_bank, aliases, knowledge-bank refusal | ME 22197-22380, 23385-23525 | 400 |
| `internal/webhooks` (repo part) | CRUD and deliveries listing | ME 23527-23739 | 300 |
| `internal/operations` | list/get/cancel/retry/delete, parent aggregation and self-heal, supersede | ME 22782-23383, 23741-23828 | 900 |
| `internal/operations/submit` | generic enqueue with dedupe; retain split and batch parent/children; consolidation, graph maintenance, vector-index stub, refresh submit | ME 23830-25188, 1631 | 1 100 |
| `internal/stats` | bank stats, PG cache table, freshness, timeseries, LLM probe | ME 17409-17737 | 500 |
| `internal/tags` | list_tags, mental-model tag listing, fuzzy resolution glue | ME 17189-17370 | 250 |
| `internal/transfer` | archive schema types, export streams, import replay (reuses retain), streaming zip | engine/transfer/*, engine/memories/pg/transfer.py | 3 000 |
| `cmd/hindsight-admin` + `internal/admin` | backup/restore binary COPY and stripper, sequence sync, migration check, repair-bank (minus attachments), rename-bank, worker commands, reembed | admin/cli.py, admin/reembed.py | 2 300 |
| **Total part C** | | | **≈14 300** |

Excluded: page index store (no-op on PG), vchord search_vector, file retain and attachments, knowledge/**, chatgpt/cloud CLI.

Assumptions:
- The validator and tag-scope hooks are kept as an interface with a no-op default; API-key auth only.
- Entity, observation-tree and reflect internals are counted in other notes.

## 11. Equivalence tests and gates for part C

1. **Replay scenarios** (phase 5), with dumps after each step:
   - create a model;
   - refresh full, then add a memory, then refresh delta;
   - delta with a gate;
   - retraction (delete the cited fact, refresh);
   - an empty-sources refresh, which should give `content_preserved_no_new_facts`;
   - a refresh that fails in reflect, which should give a failure history row and `last_refresh_failed_at`, then pause blocking automatic submits.
   - Compare `mental_models` (excluding embedding bytes, which are replayed), `mental_model_history`, `reflect_response` JSON (minus `duration_ms` and other timing fields) and `async_operations`.
2. **Pure-function fuzzing** (level 4):
   - `_merge_trigger`, `_resolve_refresh_tag_filtering`, `_split_contents_into_async_children` (needs tokenizer parity);
   - the timeseries bucket builder, RRF scoring, the `_page_snippet` and `_page_index_text` builders;
   - the binary-COPY stripper;
   - `canonical_document`/`render_document` (structured_doc; out of area but on the refresh path).
3. **Ordering gates.** Mark these as exact-mode sensitive:
   - `list_operations` (created_at only),
   - delta gate "first call" semantics,
   - `exclude_ids` (already sorted),
   - fact entity arrays in reembed text,
   - history `ORDER BY changed_at DESC, id DESC`.
4. **Queue invariants**, after each test:
   - a batch parent has no payload and every child has `parent_operation_id`;
   - `sub_batch_index` is contiguous 1..N;
   - at most one pending refresh per mental model (`task_payload->>'mental_model_id'`);
   - a cancelled row never has `claimed_at` after `cancelled updated_at`;
   - `retry_count=0` after a manual retry.
5. **Backup/restore cross-compat:**
   - Python backup → Go restore → canonical dump equal;
   - Go backup → Python restore → equal;
   - test on a copy of the familyclaw DB (user permits real data; keep it out of git).
6. **Transfer:**
   - Python export → Go import → canonical dump equal, modulo uuid ordinals and replayed embeddings;
   - Go export → Python import → equal;
   - archive entries compared as decoded JSON, not bytes.
7. **Shadow-mode caveat:** `get_operation_status` self-heals parents with a write, and `get_bank_stats` upserts the cache. Shadow Go must not run these against the production DB, or must run them with a read-only role, which surfaces those writes as errors.

## 12. Risks (also in the structured report)

See the StructuredOutput `risks` list. The biggest risks:
- refresh pipeline complexity with LLM-dependent branching;
- `canonical_document` byte parity;
- list_operations tie order;
- the reembed guard GUC requirement on every Go connection;
- transfer import depending on retain parity;
- GET endpoints that write.
