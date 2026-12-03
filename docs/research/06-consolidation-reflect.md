# 06 — Consolidation, observations, reflect agent, delta ops, directives, decision model, bank templates

Source: `reference/hindsight-api-slim/hindsight_api/` (v1.3.0, 47831d5). All paths below are relative to that dir.
Neighbours: prompt bytes in [09-prompts](09-prompts.md) §2.2-2.4 (not repeated here); mental-model refresh pipeline,
pages, directives CRUD in [12-engine-c](12-engine-c.md) §2-§5; task dispatch/retry of `consolidation` in
[07-queue-worker](07-queue-worker.md) and [10-engine-a](10-engine-a.md) §4; recall arms in [05-recall-search](05-recall-search.md).

## 0. Verified numbers

| Brief claim | Brief | Actual (1.3.0) | Evidence |
|---|---|---|---|
| consolidator size | ~4.4k | 4353 lines (2567 code) | `wc -l`, ast count |
| reflect agent size | ~2.9k | 2932 lines (1851 code) | `wc -l` |
| reflect prompts size | ~1.9k | 1851 lines (1273 code) | `wc -l` |
| proof_count = number of sources | "verify" | Holds for every 1.3.0 writer: create/update/fold set `proof_count = cardinality(distinct sources)`; source delete removes dependent observations in the same tx | §4.3 |
| Two consolidations of one bank cannot collide | implied | Serialised at claim (`bank_serialization_sql`) and by `lock_consolidation_write_set`; still a lost-source window between overlapping scopes in one job (parallelism > 1, combined mode), and across jobs via queue gaps | §5 |
| Reflect iteration budget | 10 | `max(1, int(10 × {low .5, mid 1, high 2}))` = 5/10/20; default budget LOW; Hermes sends `mid` | ME:16455-16459; §6.1 |
| Phase 5 reflect/MM/pages/MCP | 0.5-1 week | ~9k Go LOC on the prod path alone; 3-4 weeks realistic | §10 |
| Consolidation LLM batch / parallelism / dedup | — | 8 / 4 / 0.97 | config.py defaults |

## 1. File inventory

| File | Lines | Code | Section |
|---|---|---|---|
| engine/consolidation/consolidator.py | 4353 | 2567 | §2-§5 |
| engine/consolidation/prompts.py | 257 | 142 | 09 §2.2 |
| engine/consolidation/triage.py | 241 | 154 | §3.3 |
| engine/memories/pg/consolidation.py | 383 | 268 | §4 |
| engine/reflect/agent.py | 2932 | 1851 | §6 |
| engine/reflect/prompts.py | 1851 | 1273 | 09 §2.3 |
| engine/reflect/tools.py | 868 | 520 | §6.4 |
| engine/reflect/tools_schema.py | 484 | 353 | §6.2, §8.1 |
| engine/reflect/delta_ops.py | 858 | 505 | §7.2 |
| engine/reflect/structured_doc.py | 558 | 264 | §7.1 |
| engine/reflect/retractions.py | 234 | 111 | §7.3 |
| engine/reflect/presentation.py | 224 | 131 | §6.4 |
| engine/reflect/models.py | 188 | 133 | §6 |
| engine/reflect/observations.py | 186 | — | dead code, §6.4 |
| engine/reflect/tokenization.py | 8 | — | §6.2 |
| engine/observation_tree.py | 647 | 444 | §4.4 |
| engine/directives/models.py | 37 | — | §8.1 |
| engine/decision_model.py | 912 | 575 | §8.2 |
| engine/bank_templates.py | 818 | 684 | §8.3 |
| engine/memory_engine.py 16232-17008 (`reflect_async`) | ~776 | — | §6.1 |

## 2. Consolidation job: entry, batching, scopes

Entry points:
- Task `consolidation` → `MemoryEngine._handle_consolidation` (memory_engine.py:4884-4913; returns `{"memories_processed":0,"skipped":True}` when the LLM provider is `none`) → `run_consolidation_job` (consolidator.py:1824).
- `MemoryEngine.run_consolidation` (memory_engine.py:13767) calls the job inline, **no non-test caller** (`grep -rn "\.run_consolidation(" hindsight_api` → nothing). Do not port it as a route; keep it only if a test needs it.
- Enqueue, dedupe and retry are in 07 §2 and 10 §4: `dedupe_by_bank` only when `observation_scopes is None`; claim is bank-serialised by `bank_serialization_sql` (db/ops.py:157, `_BANK_SERIALIZED_OPERATION_TYPES = ("graph_maintenance","consolidation")`); transient failure → `RetryTaskAt(now+min(5*2^n,1800))`, no cap.

`run_consolidation_job` (1824-1889): resolve full bank config; `llm_config = _consolidation_llm_config.with_config(config, bank_id, operation="consolidation")`; binds trace context; wraps `_run_consolidation_job` in `timed_operation("consolidation")` + `track_observation_changes()`; on exit (also on failure) `record_consolidation_events(backend, bank_id, observation_changes, operation_id)` (document_history.py, document-history rows per touched document).

`_run_consolidation_job` (1892-2589), in order:
1. `enable_observations` false → `{"status":"disabled","bank_id"}` (1910).
2. `SELECT bank_id, name FROM banks WHERE bank_id=$1`; missing → `{"status":"bank_not_found"}`.
3. `total_count = count_unconsolidated(fact_types=["experience","world"], scopes, limit=100_000)` (pg/reads.py:410). 0 → `{"status":"no_new_memories","bank_id","memories_processed":0}`.
4. Progress row `stage="consolidating", processed=0, total=total_count`.
5. Loop (2010-2458):
   - `fetch_limit = min(consolidation_batch_size(50), round_remaining)` when `consolidation_max_memories_per_round(100) > 0`.
   - `_fetch_unconsolidated_rows` (1691): per scope (or one unscoped read) `find_unconsolidated` (pg/reads.py:366):
     ```sql
     SELECT <_MEMORY_COLUMNS> FROM memory_units
     WHERE bank_id=$1 AND consolidated_at IS NULL AND consolidation_failed_at IS NULL
       AND fact_type = ANY($2) [AND tags @> $3::varchar[]]
     ORDER BY created_at ASC LIMIT $n
     ```
     with `read_limit = limit*5` when `llm_parallelism>1` (fair mode). Union by id (first wins), Python `sorted(key=(created_at is None, created_at))` (stable; ties keep DB order — **no id tie-break: order-dependent**), then `_fair_group_slice(limit, quota=ceil(limit/parallelism))` (1670) or `[:limit]`.
   - Empty → break.
   - Group by `_consolidation_batch_key` (655): `("combined", *sorted(tags))` | `("scope", *sorted(single_scope))` | `("fanout", *sorted("\x1f".join(sorted(s)) for s in scopes))`. Groups keep first-seen order (dict insertion).
   - Each group sliced into LLM batches of `consolidation_llm_batch_size` (8).
   - Group write-scopes `_resolve_write_scopes` (583), sorted by `_scope_sort_key` (sorted tuple).
   - Dispatch: if `consolidation_llm_parallelism` (4) > 1 and >1 group → `Semaphore(parallelism)` + per-scope `asyncio.Lock` acquired in sorted order (`AsyncExitStack`), `_gather_or_cancel` (98: cancel siblings on first error, re-raise original exception unwrapped). Else serial. Within a group batches run serially and stop after a cancelled one.
   - Merge per-batch `_BatchDeltas` serially; any cancelled → return `{"status":"cancelled", **stats}` (no MM refresh, no re-queue).
   - `round_remaining -= len(memories)`; `<=0` → `hit_round_limit`, break.
6. `all_refresh_tags = pending_refresh_tags ∪ consolidated_tags ∪ task_payload.pending_refresh_tags` (2476-2478).
7. Round limit hit: re-queue `submit_async_consolidation(observation_scopes, pending_refresh_tags=sorted(all)|None, caller_requested)` unless `not (caller_requested or enable_auto_consolidation)`. Exceptions propagate (task retried).
8. `stats["llm_batch_failures"]`, `stats["unresolved_actions"]` from perf.
9. Not round-limited → progress `stage="refreshing_mental_models"`, `_trigger_mental_model_refreshes` (2608) → `stats["mental_models_refreshed"]`; else 0.
10. Return `{"status":"completed","bank_id",**stats}`. Stats keys, in order: `memories_processed, observations_created, observations_updated, observations_merged, observations_deleted, actions_executed, skipped, memories_failed, llm_batch_failures, unresolved_actions, mental_models_refreshed` (1971-1988). The completion webhook reads `observations_created/updated/deleted` (10 §4).

### 2.1 Per-LLM-batch loop `_process_one_llm_batch` (2064-2382)
- `pending=[batch]`; pop front:
  - Defence: if a sub-batch mixes `_batch_scope_signature` values → log error, split by signature, push front (2108-2119).
  - `obs_tags_list = _resolve_obs_tags_list(sub_batch[0])` (552): `per_tag` → `[[t]...]`; `all_combinations` → every non-empty `itertools.combinations` subset in r-order; `shared` → `[[]]`; `combined`/None → None; explicit list → `_expand_scope_globs` (519; only `*` is a glob, `fnmatchcase`, expanded scope = sorted set, scopes whose globs match nothing are dropped).
  - With `obs_tags_list`: one `_process_memory_batch` per scope (`obs_tags_override=scope`), `mark_consolidated_ids` only on the last pass; stop passes on failure. Results merged per fact into `"multiple"` dicts (2157-2179).
  - Without: one pass over the memory's own tags.
  - Failure and len>1 → bisect `mid=len//2`, push both front. Failure and len 1 → `failed_ids`, result `{"action":"failed"}`.
  - Success: facts whose result reason is `no_durable_knowledge` and that were re-asked <2 times are re-queued (only when len>1): first-timers together as one batch, repeaters one each (2217-2240).
- After the loop one short connection: `mark_consolidated(failed_ids, when=now, failed=True)` (sets `consolidation_failed_at`; **never retried until a bank-wide reset**); in a transaction `_persist_pending_refresh_tags` (1776: `SELECT task_payload ... FOR UPDATE`, union, `sorted`, `UPDATE ... updated_at=now()`) for tags of succeeded facts.
- `_check_op_alive(operation_id)` → `cancelled`.
- Progress write per batch with `detail={observations_created,updated,merged,deleted,memories_failed}`; `total = total_count` while processed < total, else `processed + recount` (1962).

### 2.2 Prod relevance
Hermes plugin 1.2.4 (git `f14cc1eb5`, `hindsight-integrations/hermes/__init__.py:1521`, settings `_DEFAULT_OBSERVATION_SCOPES = "shared"`) sends `observation_scopes:"shared"` on every retain item unless configured otherwise. Then every fact has `obs_tags_list == [[]]`, key `("scope",)`, one group, one untagged scope: observations are written with `tags=[]` (§3.4), recall uses `tags=[]` → `tags_match="any"`, and the parallel dispatcher never runs (one group). Whether prod overrides the default is **unverified** (check `~/.hermes` config on familyclaw).

## 3. `_process_memory_batch` (2717-3285): recall, triage, LLM, prepare, one write transaction

Inputs: `memories` (≤8 row dicts), `obs_tags_override`, `mark_consolidated_ids`. Returns `(results per memory in input order, deleted_count, failed)`.

1. `fact_tags = obs_tags_override if not None else memories[0].tags`. `config = _config_for_scope(config, fact_tags)` (1443): first claiming `consolidation_strategies` entry wins whole (1402); overrides `observations_mission`, `consolidation_source_facts_max_tokens[_per_observation]`; cap via `_effective_scope_limit` (1423: strategy → deprecated `observation_scope_limits` exact-cover → `max_observations_per_scope`, default -1).
2. **One embedder call** for all fact texts, `input_type="query"` (2777).
3. Per fact `_find_related_observations` (3730) concurrently via `_gather_or_cancel` (a failed recall fails the batch rather than degrading):
   `recall_async(query=fact.text, budget=Budget(consolidation_recall_budget="low"), max_tokens=consolidation_max_tokens(512), fact_type=["observation"], tags=override or fact.tags, tags_match="all_strict" if tags else "any", include_source_facts=True, max_source_facts_tokens=4096, max_source_facts_tokens_per_observation=256, reranking="interleave", _connection_budget=1, _quiet=True, _query_embedding=vec)`. The `interleave` fusion is a recall-area item (05).
4. Union of observations by id, first occurrence in recall order (fact order, then rank) (2801-2808); union of `source_facts` dicts.
5. Capacity: `max_obs >= 0 and fact_tags` → `count_observations_with_tags` (pg/consolidation.py:140: `fact_type='observation' AND tags @> $2`), `remaining = max(max_obs - count, 0)`. The untagged scope (prod `shared`) is never capped.
6. Triage (§3.3) when `consolidation_use_decision_model` (default True) **and** a decision model for "consolidation" exists (`DEFAULT_DECISION_MODEL_PROVIDER="none"`, config.py:1815 → None). Settled facts are removed from the LLM call.
7. `_consolidate_batch_with_llm` (§3.1) unless all were settled.
8. `honored_skips = _settle_skips` (3628): skips of facts not cited by any create/update.
9. If not failed, `_apply_triage` (3593): each restate → append the fact to the LLM's update of that observation, else synthesise `_UpdateAction(text=current text, reason="triage: restates this observation")`; a restate of an LLM-deleted obs goes to its `merged_into` or is dropped.
10. Prepare (connection-free):
    - deletes (2908-2934): drop a delete whose observation is also updated (update wins); require id ∈ recall pool; `merged_into` kept only if ≠ self and in pool.
    - updates `_check_update` (2956): empty text → drop; sources = cited ids ∩ batch (none → `unresolved_actions++`); observation must be in pool; `_aggregate_source_fields(sources, tags=fact_tags)` (1160: min event_date/occurred_start, max occurred_end/mentioned_at, None skipped); liveness preflight `_live_source_ids` (one `SELECT id ... FOR SHARE` outside a txn).
    - creates `_check_create` (3029): empty → drop; unresolved → drop; **exact-duplicate guard** `_norm_obs_text` (136: whitespace collapse, case-sensitive) vs shown observations and this response's update texts → drop; liveness preflight.
    - **One embedder call** for update + create texts, de-duplicated by text (3707), default (document) input type.
    - Semantic dedup (§3.2) per action under `Semaphore(8)` (`_PREPARE_CONCURRENCY`, 95): updates gathered, then creates.
    - Validator extension hook `filter_consolidation_actions` (3110) — out of scope (only API-key auth extension kept).
11. Apply — one store write batch + one SQL transaction (3127-3264), only if something to do (`stamp_ids = mark_consolidated_ids` unless the LLM call failed):
    1. `lock_consolidation_write_set` (pg/consolidation.py:66): documents of every touched memory (batch facts, touched observations, their current sources) `ORDER BY d.id FOR SHARE`, then those memory rows `ORDER BY id FOR NO KEY UPDATE` (retain's lock order, #5433).
    2. `assert_job_bank_alive` (bank_life.py).
    3. `_sources_changed_since_read` (730): `SELECT id, updated_at ... FOR SHARE`; any batch fact whose `updated_at` moved → discard the whole response including stamps (#4831).
    4. Deletes: merge deletes read the row first (`_MergedAway`); `_execute_delete_action` (3637): `DELETE FROM memory_units WHERE id AND bank_id AND fact_type='observation'` + `DELETE FROM observation_history WHERE bank_id AND observation_id`.
    5. Updates `_apply_update_action` (3420, §4.2); then `_apply_dedup_update_fold` if dedup said merge.
    6. Creates: dedup create fold first (377) — success counts the facts as "created"; else `_apply_create_action` → `_apply_create_observation` (4191, §4.1).
    7. Merged-away evidence `_fold_deleted_evidence` (3664): live sources of the deleted obs folded into the target (`fold_sources_into_observation`, `merged_text = target's current text`), else requeued via `mark_consolidated(when=None)` (clears `consolidated_at`, guard `fact_type IN ('experience','world')`, pg/reads.py:462).
    8. `mark_consolidated(stamp_ids, when=datetime.now(UTC))` — **Python clock**, not DB `now()`.
12. Per-memory result: created+updated → `multiple`; created; updated; `skipped` with reason `triage_chatter` | `llm_skipped` | `no_durable_knowledge`.

### 3.1 The LLM call `_consolidate_batch_with_llm` (3957-4188)
- `tz = bank_timezone(config)`; `fact_time = _latest_time(occurred_start, occurred_end, mentioned_at)` (1640, max of non-null).
- Facts sorted oldest-first, None → `datetime.min UTC` (stable; ties keep fetch order).
- Aliases: facts `F1..Fn` in that order, observations `O1..Om` in pool order; mapped back by `with_real_ids` (971; unknown ids kept verbatim).
- Observation JSON and fact lines as in 09 §2.2 (`_build_observations_for_llm` 3816: `proof_count = len(unique source ids) or 1`, `newer_than_input_facts` when obs time > newest fact time, `source_memories` from the recall's `source_facts`, no `context`). Each fact line gets `closest existing observations:` = top 3 of its own recall (`_CLOSEST_SHOWN`), with ` (stated after this fact)` when obs time > fact time.
- Capacity note: slots==0 → LIMIT REACHED; `0 < slots <= len(memories)` → "R slot(s) remaining".
- Call: `[system, user]`, `response_format=_build_fact_response_model(F-ids)` (1501: enums on `fact_id`, `adds ∈ {yes,no}`, `kind ∈ {lasting,momentary}`, `effect ∈ {unrelated,repeats,changes,ends}`; `observation_id` free), `temperature=llm_temperature_consolidation` (0.0, config.py:295), `scope="consolidation"`, `strict_schema=llm_strict_schema_consolidation`, `prompt_cache=PromptCachePrefix(system)`, optional `max_completion_tokens`, `max_retries`.
- `_call_with_one_reask` (3928): first call `skip_validation=True`; `model_validate`; on `ValidationError` one re-ask via `reask_messages(messages, first, correction)` listing the first 10 pydantic errors as `- {'.'.join(loc) or '(top level)'}: {msg}`. **Pydantic error text is part of the request bytes** → a replay key. Go must reproduce pydantic `msg` strings for the shapes that occur, or record a deviation (risk R3).
- `_validate_items` (892): invalid list items are dropped one at a time instead of failing the whole reply.
- Outer attempts `consolidation_max_attempts` (3), classified by `_classify_batch_failure` (3883): `ProviderRateLimitResetError` and HTTP 401/403 → propagate (task-level defer/fail); `JSONDecodeError | ValidationError | OutputTooLongError` or `retryable is False` → fail fast (caller bisects); else retry after `min(1·2^(attempt-1), 8)` s. Exhausted → `_BatchLLMResult(failed=True)`.
- `to_actions` (987-1089) — the core decision algorithm, pure, a fuzz target:
  - If `len(facts) == len(fact_ids)`, empty `fact_id`s are filled positionally.
  - `kind=="momentary"` → skip action.
  - For each `existing` change with effect ∈ {repeats, changes, ends}:
    - target not in pool but is one of this batch's fact ids, with text, not `repeats` → becomes a new sentence (`f.new.insert(0, text)`, `adds="yes"`).
    - target not in pool otherwise → if `repeats` and its copied text equals a create already produced in this answer → cite that create; else ignored.
    - `base` = text of an earlier update of the same obs in this answer, else pool text. `later = stated_after(fact, obs)`.
    - repeats, or later-but-not-marked → text = base (cite only).
    - later and marked → earlier-state note `({YYYY-MM-DD HH:MM}: {fact sentence})` via `_with_earlier_states` (1492: split on `\s+(?=\(\d{4}-\d{2}-\d{2} \d{2}:\d{2}: )`, union old+new notes, `sorted(reverse=True)[:3]`, head gets `_end_sentence` incl. CJK full stops); the fact then creates nothing.
    - empty change text → base; else change text.
    - One `_UpdateAction` per observation; later facts append citations and overwrite its text.
  - Creates: `f.new` unless history or `adds=="no"`; `same_as_fact` with no own new → cite that fact's first create.
  - `earlier_states[fid] = f"{t:%Y-%m-%d %H:%M}: {fact_sentence(m)}"` with `t = fact_time` **in the stored datetime's own tz, not the bank tz** (4115); `fact_sentence` = text before the first `" | "` (triage.py:112).
- Creates are truncated to `remaining_observation_slots` after `to_actions` (4127-4133).

### 3.2 Semantic dedup (`_dedup_adjudicate` 301-374)
- Active when `consolidation_dedup_threshold < 1.0` (default **0.97**, config.py:2248) and backend ≠ oracle → **on in prod**.
- Probe `recall_unified(fact_types=["observation"], query_embedding, query_text, limit=5, tags, tags_match="all_strict" if tags else "any", enable_graph=False, temporal_window=None)`; only the **semantic** arm is read; best = highest `similarity >= threshold`, skipping `exclude_id`. Equal similarities: the later one wins (`>=`), so ties are order-dependent.
- With a best: LLM call, single user message `_DEDUP_PROMPT.format(new, existing)` (204), `response_format=_DedupDecision`, temp 0.0, `scope="consolidation_dedup"`, llm_config with `operation="consolidation_dedup"`. Invalid reply → keep. Merge text = `sanitize_llm_output(text).strip()` or the twin's text.
- Create fold (`fold_sources_into_observation`, pg/consolidation.py:150): `UPDATE ... SET text=$merged, source_memory_ids=(SELECT array_agg(DISTINCT e) FROM unnest(source_memory_ids || $2)), proof_count=(SELECT count(DISTINCT e) ...), event_date=LEAST(...), occurred_start=LEAST, occurred_end=GREATEST, mentioned_at=GREATEST, updated_at=now(), search_vector=… WHERE id=$3 AND text=$expected RETURNING id`. **The embedding is not recomputed.** `array_agg(DISTINCT)` returns ids **sorted by uuid**, not in insertion order: Go must run the same SQL.
- Update fold (`fold_observation_into_twin`, 195): plain read of the updated obs' sources (`WHERE id AND text`), FOR SHARE on live sources, `UPDATE t ... FROM memory_units u WHERE t.id=twin AND u.id=updated AND t.text=$twin_text AND u.text=$updated_text`, then `_execute_delete_action(updated)`.
- Two near-twin CREATEs in one response can both land (the probe reads the pre-batch state). Keep.

### 3.3 Triage (triage.py, decision model)
Off unless a decision model is configured (prod: assumed off, **unverified** — check `HINDSIGHT_API_DECISION_MODEL_PROVIDER` on familyclaw). Per fact with ≥1 candidate: `model.ask(state, questions, scope="decision_consolidation_triage")` (137-161) with questions `relation` (4-way), `match` (if >1 candidate), `covers_oK`/`touches_oK` yes/no; candidates = first 10 of the fact's recall; all facts in parallel (`gather(return_exceptions=True)`, a failed request sends its fact to the LLM). A verdict stands only if no `touches_oK` = yes for an observation not stated after the fact; under a bank mission chatter is never dropped; `restates` needs `covers_<match or o0>` = yes (219-234). Picked option = argmax of probabilities when present (ties → first in dict order), else `choice` (164).

## 4. Observations: storage, proof_count, history, observation_tree

Observations are `memory_units` rows with `fact_type='observation'`, `proof_count`, `source_memory_ids uuid[]` (03-schema-db). The SQL lives in `engine/memories/pg/consolidation.py` (383 lines); `observation_sources` junction is Oracle-only (`ops.uses_observation_sources_table`) → drop.

### 4.1 Create (`_apply_create_observation` 4191 → `insert_observation` pg/consolidation.py:320)
- `live = lock_live_memory_ids` (`SELECT id ... WHERE id = ANY($1) AND bank_id=$2 FOR SHARE`, 50) filtered in input order; none → `{"action":"skipped","reason":"sources_deleted"}`.
- `source_memory_ids = dict.fromkeys(live)` (insertion order = order of cited facts in the action).
- `observation_id = uuid.uuid4()` (random → harness maps UUIDs to ordinals).
- `event_date = agg.event_date or now`, `mentioned_at = agg.mentioned_at or now` (`now = datetime.now(UTC)`, **Python clock**); occurred_* may be NULL.
- `INSERT INTO memory_units (id, bank_id, text, fact_type, embedding, proof_count, source_memory_ids, tags, event_date, occurred_start, occurred_end, mentioned_at, search_vector) VALUES ($1,$2,$3,'observation',$4::vector,$11,$5,$6,...,<pg_search_vector_expr($3)>) RETURNING id`; `proof_count = len(source_memory_ids)` (#4955; it used to be a literal 1). `created_at`/`updated_at` are column defaults (DB clock).
- `tags = agg.tags = fact_tags` (the pass scope, or the batch's first memory's tags).

### 4.2 Update (`_apply_update_action` 3420 → `rewrite_observation` pg/consolidation.py:269)
- FOR SHARE liveness of the cited facts; none → skip.
- `lock_observation_tags` (`SELECT tags ... FOR NO KEY UPDATE`); gone → skip.
- History snapshot `{previous_text (recall snapshot), previous_tags (locked current), previous_occurred_start/end, previous_mentioned_at (ISO strings from MemoryFact), new_source_memory_ids}`.
- `source_ids = dict.fromkeys(str(s) for s in [*model.source_fact_ids, *live])` — **`model.source_fact_ids` comes from the recall snapshot taken before the LLM call, not re-read under the lock.** Dead old sources are kept.
- `tags = sorted(current_tags ∪ fact_tags)` (tags only grow).
- `UPDATE memory_units SET text, embedding=$2::vector, source_memory_ids=$3, proof_count=len($3), tags=$10, updated_at=now(), event_date=COALESCE(LEAST(event_date, COALESCE($6,event_date)),$6), occurred_start=… LEAST, occurred_end=… GREATEST, mentioned_at=… GREATEST, search_vector=… WHERE id=$5` (no bank_id predicate). 0 rows → skip (before history, avoiding the FK error).
- If `enable_observation_history` (default true): `INSERT INTO observation_history (observation_id, bank_id, content, changed_at) VALUES ($1,$2,$3::jsonb, now())` (FK violation → warn and return), then trim: `DELETE ... WHERE observation_id=$1 AND id NOT IN (SELECT id ... ORDER BY changed_at DESC, id DESC LIMIT $2)` with `observation_history_max_entries` (50). Note `config = get_config()` here is the **global** config, not the bank-resolved one (3450): a per-bank `enable_observation_history` override is ignored on this path. Keep (faithful).
- `json.dumps(asdict(snapshot))` default separators `", "`/`": "` and `ensure_ascii=True` → stored JSONB is re-normalised by Postgres anyway, so bytes do not matter; key set does.

### 4.3 proof_count semantics (brief claim "proof_count vs sources — verify on original first")
Every writer in 1.3.0 sets `proof_count` to the number of **distinct** ids in `source_memory_ids`:
- insert: `len(dict.fromkeys(live))` (pg/consolidation.py:361, consolidator.py:4232);
- rewrite: `len(source_ids)` where `source_ids` is de-duplicated (3484-3485, pg 309);
- folds: `count(DISTINCT e)` over the same expression as `array_agg(DISTINCT e)` (pg 173-174, 242-247);
- transfer import: `SET source_memory_ids=$1, proof_count=$2` (pg/transfer.py:660, out of my area).
No other writer touches either column (`grep -rn "proof_count\|SET source_memory_ids\|array_remove" engine/` — only these). Source deletion does not shrink arrays: observations citing a deleted fact are **deleted** (`delete_stale_observations`, pg/writes.py:240+; requeue of surviving sources is retain/delete territory, 04/12).
So the invariant for the harness is `proof_count = cardinality(ARRAY(SELECT DISTINCT unnest(source_memory_ids)))` and `source_memory_ids` has no duplicates — **for rows written by 1.3.0**. Pre-#4799/#4955 rows may hold duplicates or `proof_count=1` (the prompt builder still de-dups defensively, 3832). The invariant query must therefore be run once on the familyclaw DB before it is adopted; rows written before the bank's first 1.3.0 consolidation can violate it legitimately. "All sources exist" should hold: every fact-delete path calls `delete_stale_observations` (pg/writes.py:240-335) in the same transaction **before** deleting the facts — it deletes every observation citing them, drops their history and clears `consolidated_at` on surviving co-sources; consolidation's FOR SHARE locks on sources order it against the sweep. A rewrite that keeps a snapshot source id deleted meanwhile finds its observation gone (0 rows → skip). Verify on familyclaw before adopting.

SQL for level-6 invariants (proposed, all must return 0 rows):
```sql
-- proof_count matches distinct sources (1.3.0-written rows)
SELECT id FROM memory_units WHERE fact_type='observation'
  AND proof_count <> (SELECT count(DISTINCT e) FROM unnest(source_memory_ids) e);
-- no duplicate source ids
SELECT id FROM memory_units WHERE fact_type='observation'
  AND cardinality(source_memory_ids) <> (SELECT count(DISTINCT e) FROM unnest(source_memory_ids) e);
-- sources exist, same bank, are not observations
SELECT o.id FROM memory_units o, unnest(o.source_memory_ids) s(id)
  LEFT JOIN memory_units f ON f.id = s.id
  WHERE o.fact_type='observation' AND (f.id IS NULL OR f.bank_id <> o.bank_id OR f.fact_type NOT IN ('experience','world'));
-- every source of an observation is consolidated (stamped) — holds except for merged-away requeues; verify first
SELECT o.id FROM memory_units o JOIN memory_units f ON f.id = ANY(o.source_memory_ids)
  WHERE o.fact_type='observation' AND f.consolidated_at IS NULL;
-- history only for live observations
SELECT h.id FROM observation_history h LEFT JOIN memory_units o ON o.id=h.observation_id WHERE o.id IS NULL;
-- history bounded
SELECT observation_id FROM observation_history GROUP BY 1 HAVING count(*) > 50;
```
The 4th is a candidate only: `_fold_deleted_evidence` requeue clears `consolidated_at` of facts that may still be cited by another live observation — so it can legitimately fail. Check on Python before adopting.

### 4.4 Observation tree (`engine/observation_tree.py`, 647 lines; `GET /v1/default/banks/{bank_id}/observations/tree`, http.py:6195; ME:17064)
Read-only, no LLM, no DB writes. `scan_all_memories(fact_types=["observation"], tags…)` + `entity_map_for_units` → `TreeObservation` list → `build_observation_tree(observations, bank_id, tz)` in a thread. Algorithm: entity TF-IDF (vocab = entities with df ≥ 2 and ≤ 0.33·n, `_useful` drops role names and id-like strings via `_ID_LIKE` regex), deterministic seeding (`sorted(key=(-round(mass,9), name))`, Jaccard > 0.5 skip), assignment by max weight (`SHARE_TO_JOIN=0.25`), recursive split (`LEAF_MAX=120`, `LEAF_MIN=15`, `SMALL_TOPIC_MIN=5`, `BRANCH=8`, `MAX_DEPTH=6`), naming by distinctiveness score `p·log(p/q)`, slug over Unicode categories L/N/M, misc split by month then ISO week, OKF 0.2 markdown with YAML frontmatter. Uses numpy float sums (`bincount`, `add.at`, `linalg.norm`): argmax ties and `round(…,9)` make Go float-sum order matter. Port as a pure package with golden tests from Python on the corpus (byte-equal JSON). Not used by the Hermes plugin; low priority, could be phase 5.

## 5. Concurrency: two consolidations of one bank

### 5.1 What keeps runs apart
- **Across tasks**: `bank_serialization_sql` (db/ops.py:157-200) on every consolidation claim query — a bank with a `processing` consolidation, or an older claimable `pending` one, is not claimed. Enqueue dedupe only for unscoped jobs (07 §2, 12 §6.3).
- **Within one job**: tag groups run in parallel (≤ `consolidation_llm_parallelism`=4) but each takes per-scope `asyncio.Lock`s for all its write scopes in `_scope_sort_key` order (2418-2428); batches inside a group are serial. `_gather_or_cancel` cancels siblings on error so an orphan cannot race the retry (98-133).
- **Per transaction**: `lock_consolidation_write_set` (documents FOR SHARE, then memory rows FOR NO KEY UPDATE, both id-sorted); `_sources_changed_since_read` discards stale responses; folds are gated on `text = $expected` (optimistic check).

### 5.2 Where two writers can still meet one observation
1. **Same job, different scopes (combined/per_tag/explicit modes, parallelism > 1).** Recall uses `tags_match="all_strict"` = `tags @> scope` and excludes untagged (search/tags.py:9-13, 82). An observation tagged `{a,b}` is in the recall pool of scope `{a}` and of scope `{a,b}`; their lock keys `frozenset({a})`, `frozenset({a,b})` are disjoint, so both groups run at once. Both may UPDATE it. `_apply_update_action` builds the new `source_memory_ids` from the **recall snapshot** (`model.source_fact_ids`, 3484) and `rewrite_observation` writes it unconditionally (`WHERE id=$5`, no text/version check). The row lock serialises the two transactions, but the second overwrites the first: the first batch's fact disappears from `source_memory_ids`, `proof_count` is one lower than it should be, and that fact is already stamped `consolidated_at`, so it is never re-offered. Text is also last-writer-wins. **Verdict: PLAUSIBLE lost-source bug in 1.3.0, from reading; not reproduced.** Not reachable in prod with `observation_scopes:"shared"` (one scope → one group → serial).
2. **Two jobs of one bank at once.** Only via the queue's known gaps (07 F2: cancelling a processing row frees the bank slot while the run continues until its next `_check_op_alive`, which is checked only after each LLM batch (2276); 07 F5: no stale-claim reclaim, but `decommission-worker` / same-id restart can re-pend a row whose run is still alive; wall timeout 7200 s idle). The same snapshot-overwrite as (1) applies, plus duplicated LLM work on the same facts: both read the same unconsolidated rows; the second transaction to commit re-stamps `consolidated_at` and may create duplicate observations (exact-text guard only covers shown observations; semantic dedup probe reads pre-batch state).
3. Retain/delete sweeps vs consolidation are ordered by the lock protocol (documents first) — no lost write, a stale response is discarded or its update skipped.

### 5.3 What the Go port should do
- Port the serialisation predicate, scope locks, write-set lock order and stale-read discard 1:1.
- Model (1) and (2) in TLA+ (level 7) as described in the brief: state = observation `{sources, proof}`, two consolidators each doing `ReadSnapshot → (LLM) → Lock → Write(snapshot ∪ new) → Unlock`; property `∀ fact stamped consolidated and cited by an action whose write committed: fact ∈ sources(obs)` — expect a counterexample for the current protocol. If confirmed against Python with a deterministic test (two scopes `{a}` and `{a,b}`, one shared observation, mock LLM updating it from both), record it in `docs/deviations.md` and fix in Go by merging against the row read under the lock (`SELECT source_memory_ids ... FOR NO KEY UPDATE` inside the txn, union there), which keeps exact-mode equivalence for every non-racing run (in concurrency-1 exact mode the snapshot equals the locked row).
- In exact mode run with `consolidation_llm_parallelism=1` (serial groups; Python then also uses the serial branch, 2433-2441), which removes all intra-job order dependence except DB tie order.

## 6. Reflect: `reflect_async` (memory_engine.py:16299-17007) and the agent loop (reflect/agent.py)

No other note covers ME 8500-17000; `reflect_async` is documented here.

### 6.1 `reflect_async` setup
1. `sanitize_text(query/context)`; blank query and blank context → `ValueError("Reflect requires a non-empty query.")` (16384). Provider `none` → `LLMNotAvailableError`.
2. Tenant auth, cancellation check, validator (`validate_reflect`) — validator is an extension (out of scope).
3. `tag_groups += _tag_scope(...)` (forced scope from auth); fuzzy tag-group resolution (`requested_tag_groups` kept for recall).
4. `reflect_id = f"{bank_id[:8]}-{int(time.time()*1000)%100000}-{uuid4().hex[:6]}"` — logs only.
5. `profile = ensure_bank_profile` (name, mission, disposition). `resolved = resolve_full_config`.
6. **`max_iterations = max(1, int(reflect_max_iterations(10) × {LOW:0.5, MID:1, HIGH:2}[budget or LOW]))`** → 5 / 10 / 20 (16455-16459). `max_context_tokens = reflect_max_context_tokens` (100 000), `wall_timeout = reflect_wall_timeout` (300 s). Both read from **global** config.
7. Decision model: `reflect_use_decision_model` (or `mental_model_refresh_use_decision_model` for a refresh) **and** `_reflect_decision_model()` (ME:16249) returns a model only for providers `typesafe`/`hindsight` (`SYSTEM_ONE_DECISION_MODEL_PROVIDERS`, config.py:1814). Prod: none → agent turns.
8. `freshness = _reflect_freshness(bank)` → `pending_consolidation` (count) and `last_memory_write_at`. **The count goes into every `search_observations` tool result (`freshness`), so reflect prompt bytes depend on whether consolidation is still pending** — the harness must wait for an idle queue before a reflect step.
9. Tool budgets: `_reflect_option(override, key, shipped)` = override → `reflect_default_options[key]` → shipped (only `None` means unset): observations 5000, include_entities True, mental-model search 16000 (`DEFAULT_MENTAL_MODELS_SEARCH_MAX_TOKENS`, tools.py:41). Recall: `recall_include_chunks` (forced False if `store_document_text` false), `recall_max_tokens`, `recall_chunks_max_tokens` from bank config; MM read 6000.
10. Tools: `include_observations = fact_types is None or "observation" in fact_types`; `recall_fact_types = fact_types ∩ {world,experience}` (default both); `include_recall = bool(...)`; `has_mental_models = COUNT(*) FROM mental_models WHERE bank_id` > 0 unless `exclude_mental_models` (16687-16694). Note: counts **all** mental-model rows (pages included, directives live elsewhere), regardless of tags.
11. Directives: `list_directives(active_only=True, isolation_mode=True, tags, tags_match, tag_groups)`, or with `apply_all_directives` → `isolation_mode=False`, no tags (16659-16682).
12. `reflect_llm = _llm_for_reflect_operation(label).with_config(resolved, bank_id, operation=label)`; `kb_images` = 0 (knowledge banks deferred).
13. `asyncio.timeout(wall_timeout)` around `run_reflect_agent(...)` (refresh excludes LLM-permit waiting); timeout → `TimeoutError("Reflect operation timed out after {wall_timeout} seconds. Consider reducing the budget or simplifying the query.")`.
14. Post: `based_on = {world, experience, opinion, observation, mental-models, directives}` built by walking `tool_trace` in order: `recall`/`expand` outputs via `returned_memories`, `search_observations` → `MemoryFact.model_validate({"text":"","fact_type":"observation",**obs})`, de-dup by id across all, filtered by the `done` citations when any were given (empty citation set → keep everything). Then `_evidence_as_stored` re-reads all cited memories in one query and replaces them. Mental models: from `search_mental_models` outputs, text = `f"{name}: {read content or content or snippet}"`, context `f"{type or 'concept'} ({subtype or 'structural'})"`. Directives: raw `{id,name,content}`.
15. `ReflectResult{text, document, based_on, structured_output, structured_output_error, usage, tool_trace, llm_trace, directives_applied}`. `tool_trace[].duration_ms/started_at_ms` and `llm_trace[]` timings are wall-clock → mask in dumps.

### 6.2 Agent loop (`_run_reflect_agent_inner`, agent.py:560-1958) — prod path (no decision model)
Setup:
- `closing_step_answers = evidence_is_sufficient_fn is None or answer_as_document` → **True in prod**.
- `loop_turn_max_completion_tokens = reflect_max_completion_tokens or 1024` (`_SCHEMA_LOOP_TURN_MAX_TOKENS`) when closing step answers (670-672).
- `tools = get_reflect_tools(directive_rules, include_mental_models=has_mental_models, include_observations, include_recall, include_expand=store_document_text, answer_as_document, llm_output_language, answer_ready=True)` (tools_schema.py); `loop_tools = tools minus done`; `declared_tools = tools` (done stays declared in the prompt so every turn shares one prefix).
- `messages = [system: build_system_prompt_for_tools(...), user: build_agent_user_prompt(query, lang, mission)]`; `presenter.see()` both (UUIDs the answer may repeat).

Per iteration `i in range(max_iterations)`:
1. `cancel_check()`.
2. `forced_sequence = [search_mental_models?] + [search_observations?] + [recall?]`. Tool choice: next forced step (indexed by `forced_steps_done`, which only advances when the turn produced a call — #4564) unless `forcing_released`; else `named("recall")` if `absence_recall_forced and not recall_ran`; else `required`.
3. `i == max_iterations-1` → `_finish(i+1)` (or `_forced_final_synthesis` if compacted). **This is the iteration cap: the last iteration never calls the loop LLM.** So budget low = at most 4 retrieval turns.
4. `compacted and not forced_step_pending` → `_forced_final_synthesis`.
5. Token count `_count_messages_tokens(messages)` (tokenizer: `reflect/tokenization.py`, 8 lines — tiktoken-like counting, see 09 §6). If a forced step is pending and over budget, blank oldest tool messages with `_COMPACTED_TOOL_RESULT` until it fits (`compacted=True`). If still `>= max_context_tokens` and any id was retrieved → `_forced_final_synthesis`.
6. LLM call `call_with_tools(messages, tools=loop_tools, declared_tools=tools, scope="reflect_tool_call", tool_choice, temperature=llm_temperature_reflect (0.9), strict_schema=llm_strict_schema_reflect_tool_turns, max_completion_tokens=loop cap)`. Error → context-overflow → forced synthesis; else retry once in place (does not consume an iteration, #6674), second failure raises. Trace scope `agent_{i+1}` / `agent_{i+1}_err`.
7. No tool calls: never had one → `ReflectToolCallError` (500); else `_finish(i+1)`.
8. `answer_ready` (only offered when closing step answers): alone before any successful retrieval → append `{"error": _SEARCH_FIRST_ERROR}` tool result and continue; alone with `answer_found == false` (string "false" too) before recall ran → `absence_recall_forced`, continue (forces recall next turn, #4567); alone otherwise → `_finish(i+1)`. With other calls → dropped, the others run.
9. `done` on a free turn: in agent mode always goes to `_finish` (closing step writes the answer).
10. Other calls: hallucinated names (not in `enabled_tools`) get `{"error": "Tool 'x' is not available. Use only the tools provided to you."}`; wire ids de-duplicated across the whole conversation (`_unique_tool_call_ids`, 2118); assistant message with all calls; `call_ceiling = clamp(1000, 16000, (max_context_tokens - estimated)/n_calls)` (116); tools run **concurrently** (`asyncio.gather(return_exceptions=True)`) and results are emitted **in call order** (position-indexed) — deterministic. A tool exception → `ReflectToolExecutionError` (no answer from partial evidence, #2894); `OperationCancelledError` re-raised.
11. Per result: `searched=True` for retrieval tools without `error`; collect available ids (MM, observation, memories via `returned_memories`); `recall_ran`; mental-model freshness release: on low/mid budget, if every returned MM is usable and fresh (`_all_mental_models_are_usable_and_fresh`, 496) → `forcing_released` and the presented result gets `"guidance": _FRESH_PAGES_GUIDANCE`. Presented JSON = `json.dumps(presenter.present(output), default=str, ensure_ascii=False)`; `context_history` keeps `{tool, input, output: presented}` for the standalone synthesis.

`_finish` (967-1030): `_ask_for_done` = `call_with_tools(messages + [user: build_done_request_prompt(query, max_tokens, lang, as_document)] + feedback, tools=_with_cited_handles(tools, presenter), declared_tools=tools, scope="reflect", tool_choice=named("done"), temperature=reflect, max_completion_tokens=reflect_max_completion_tokens)`; only when the last message is a tool result (else None). `_with_cited_handles` (2438) sets done's `memory_ids/observation_ids/mental_model_ids` items to `enum` of handed-out aliases (`f1..`, `o1..`, `p1..`) and `maxItems=len`, and makes them required — **the request schema depends on the alias counters**. Empty answer → one re-ask (`_MAX_EMPTY_ANSWER_REASKS`); document shape error → one re-ask (`_MAX_DOCUMENT_REJECTIONS`) then raise; no done → `_forced_final_synthesis` (or raise if a rejection already happened).

`_forced_final_synthesis` (1032-1153): `split_context_history(context_history, max_context_tokens)`; ≤1 chunk → one call (`build_final_prompt`, system `build_final_system_prompt`, scope `final`); more → parallel map calls `final_map_{i}` (CLAIMS prompt, temp 0.0 unless reflect temp is None) then one reduce call. Empty → `ReflectNoAnswerError`. Then `presenter.resolve_text`, length rewrite, `drop_unseen_ids`, optional structured output.

`_process_done_tool` (2489-2604): `markdown` → `split_markdown` + `render_document` (structured_doc.py); else `answer.strip()`; empty → `ReflectNoAnswerError`. `_rewrite_to_length_budget(answer, document, max_tokens, llm)` (2234: an extra LLM call only when the answer exceeds `max_tokens` tokens), `drop_unseen_ids` (UUIDs never shown → `[unverified id]`), `_cited_ids` filtered to available sets; `response_schema` → `_generate_structured_output` (288: scope `reflect_structured`, temp deterministic).

Termination summary (agent mode): `answer_ready` alone (after a search, and after recall unless answer_found true); a turn without tool calls after ≥1 call; the iteration cap (`max_iterations-1` loop turns at most); context budget; context-overflow error. Failure exits: no usable call ever (`ReflectToolCallError`), tool exception, two consecutive LLM errors, empty final answer, wall timeout (300 s).

### 6.3 Decision-orchestrated path (not used in prod)
When a System One decision model exists: iteration 0 distils the request into one query (`round_query`, ROUND_SEARCH_QUERY_SYSTEM_PROMPT), runs every forced layer in one synthetic `_parallel_round` (ids `round_<tool>`), prunes with `model.rank(prune=True, shortlist=25, min_keep=15)`, asks `evidence_is_sufficient`; follow-up rounds replace the LLM's chosen search with another full round; free-turn `done` is accepted as-is. Port only if the user plans to use `hindsight`/`typesafe` decision providers; otherwise record "decision model: not ported" (it is also needed for triage §3.3 and the MM delta gate 12 §2.5). **Assumption: not ported in phase 5** (prod has none); keep the hook points.

### 6.4 Tool implementations (reflect/tools.py, 868 lines)
- `search_observations` (393): `recall_async(fact_type=["observation"], max_tokens, tags…, include_source_facts = reflect_source_facts_max_tokens != -1 (default -1 → off), include_entities, created_after/before, enable_trace=False, _connection_budget=1, _quiet=True, internal ctx)` → `{query, count, observations: [_drop_unread_fields(_prune_nulls(dump))], source_facts, is_stale, freshness ∈ {up_to_date, slightly_stale (<10), stale}}`.
- `recall` (484): `recall_async(fact_type=world/experience, include_entities=True, include_chunks, max_chunk_tokens, include_documents=not refresh, …)` → `{query, memories, chunks: {id: {chunk_text…, mentioned_at: first fact's mentioned_at}}}` (+ knowledge-bank documents — deferred).
- `search_mental_models` (131), `read_mental_models` (329), `expand` (686): page/MM and chunk/document reads (12 covers MM storage).
- `_prune_nulls` drops `None`, `""`, `[]`, `{}`; `_drop_unread_fields` drops `scores, chunk_id, document_id` and truncates `context` (`truncate_context_for_prompt`).
- `presentation.ToolResultPresenter` (224 lines): per-reflect alias table `f/o/p/c` + counter, `already_shown` keyed by `(list, id, has content)`, timestamps → `"%Y-%m-%d %H:%M"` in bank tz, `occurred_end` dropped when equal to start, constant `fact_type` dropped for observations, `count` dropped; `resolve()` maps exact aliases in arguments (not `query`/`reason`; prose fields via `_ALIAS_IN_TEXT_RE`). All of this shapes request bytes → port 1:1 and fuzz (`present`, `resolve`, `resolve_text`, `drop_unseen_ids`, `compact_timestamp`).
- `reflect/observations.py` (186 lines, `Trend`, `compute_trend`): **no importer in the server** → do not port.

## 7. Structured documents, delta operations, retractions (used by MM/page refresh, 12 §2.3)

These three modules are pure (no DB) and are the parts of the refresh pipeline that 12 links to but does not describe.

### 7.1 `structured_doc.py` (558 lines) — the page model
- `StructuredDocument{version=2, sections:[Section{id, heading, level 1..6 (default 2), blocks:[Block{id, text}]}]}`, all `extra="forbid"`.
- `slugify_heading` = `re.sub("[^a-z0-9]+","-", heading.strip().lower()).strip("-") or "section"` (non-ASCII headings → "section", "section-2"…). `make_unique_id(base, existing)` appends `-2`, `-3`.
- `make_block_id(text)` = `"b" + sha1(utf8(text)).hexdigest()[:8]`, de-duplicated with `-2`… — deterministic, content-derived; ids persist across replaces.
- `normalize_block_text`: drops leading/trailing blank lines only.
- `render_section` = `"#"*level + " " + heading` (if heading) + blocks with non-blank text, joined `"\n\n"`; `render_document` = non-empty sections joined `"\n\n"` + `"\n"` (or `""`).
- `split_markdown` (258): **`str.splitlines()`** (splits on `\r`, `\r\n`, `\v`, `\f`, `\x1c-\x1e`, `\x85`, ` `, ` ` too — Go must replicate, not `strings.Split(s,"\n")`); ATX heading `^(#{1,6})\s+(.*\S)\s*$` outside fences (fence = ```` ``` ```` or `~~~`, first 3 chars compared); content before the first heading → section id `preamble`; blocks split on blank lines outside fences.
- `promote_embedded_headings` (324), `document_from_sections` (385, legacy section-array payload → `DocumentSectionsInvalidError` with per-field errors), `canonical_document` (510), `structured_document_from_stored` (521) — read in full before porting (not read line-by-line here).

### 7.2 `delta_ops.py` (858 lines)
- 8 ops, discriminated by `op`: `append_block{section_id,text}`, `insert_block{section_id, after_block_id|null, text}`, `replace_block{section_id, block_id, text}`, `remove_block{section_id, block_id}`, `add_section{heading, level=2, blocks:[str], after_section_id|null, new_id|null}`, `remove_section{section_id}`, `replace_section_blocks{section_id, blocks}`, `rename_section{section_id, new_heading}`; all `extra="forbid"`; `blocks` items given as `{"id","text"}` are coerced to the text (110). **The JSON schema text (docstrings and Field descriptions) is sent to the model** (09 §2.4) → generate the schema byte-identically (commit the Python-generated schema JSON as a golden and serve it from Go, rather than reflecting it from Go structs).
- `parse_delta_operation_list` (366): accepts the parsed object, a bare array, or text (whole text, then first balanced `{…}` via `_extract_balanced_json_object`, through `parse_llm_json`); any stray top-level key beside `operations` → ValueError; **any** invalid op refuses the whole reply (`DeltaOperationsInvalidError` with per-op pydantic errors `loc: msg`).
- `request_delta_operations` (518): `response_format=DeltaOperationList, strict_schema=llm_strict_schema_reflect, skip_validation=True`; one re-ask (appended turn via `reask_messages`) with `_correction_prompt` (pydantic messages + `json.dumps(op, ensure_ascii=False, default=str)[:600]`) or, when a `document` is given and ops reference missing sections/blocks, `_unreachable_correction_prompt` (lists sections and `- {block.id}: {block.text[:80]!r}` — **Python `repr()` of a str**: quote choice and escapes must be reimplemented exactly). `OutputTooLongError` → identical resend once.
- `apply_operations` (660): deep copy; `reserved_ids` = existing block ids (+ every id minted in this batch); `resolve_section_anchor` for `after_section_id` tries exact id → id of a section added earlier in the batch (by heading or new_id) → slug → heading text; block refs in the wrong section are skipped with `"block_id X belongs to section Y, not Z"`, unknown → `"unknown block_id: X"`; empty text → `"block text is empty"`; bare table rows appended/inserted right after a table block are merged into it (`_is_orphan_table_rows`/`_is_table`); `replace_block` keeps the old id; finally `promote_embedded_headings`. Returns `{document, applied:[op summary without text/blocks], skipped:[summary+reason]}`.

### 7.3 `retractions.py` (234 lines)
- `based_on_fact_ids`, `partition_retracted(based_on, live_ids)` (memory-backed types `world, experience, observation`; `unresolvable` = every cited fact gone), `prune_based_on`.
- `drop_inline_citations(doc, ids)` → `_drop_ids_from_text` (168-204): a sequence of ~10 regex substitutions using **lookbehind/lookahead**, `re.IGNORECASE`, `re.MULTILINE`, `\w` (Unicode in Python 3) and a NUL placeholder.

### 7.4 Regex portability (affects §3, §6, §7)
Go's `regexp` (RE2) has **no lookaround**. Patterns that need it: `_EARLIER_STATE_START` (consolidator.py:1489, lookahead), `_ALIAS_IN_TEXT_RE` (presentation.py, lookbehind+lookahead), the retraction patterns, `_ID_LIKE` in observation_tree (lookahead), triage none. Options: `github.com/dlclark/regexp2` (backtracking, .NET semantics; `\w` and case-folding differ subtly from Python `re`), or hand-written scanners per pattern. Recommendation: hand-write the 4-5 patterns as small scanners and fuzz them against Python (level 4); do not rely on regexp2 matching Python `re` Unicode classes.

## 8. Directives, decision model, bank templates

### 8.1 Directives (engine/directives/models.py, 37 lines; CRUD in 12)
- Model: `{id uuid, bank_id, name, content, priority int=0 (higher first), is_active=True, tags[], created_at, updated_at}`.
- Reflect use (§6.1 step 11): `directives` → `build_directives_section` (system prompt, reflect/prompts.py:70) + `build_directives_reminder` (end of user prompt, :102) + the `done` tool switches to `_build_done_tool_with_directives` (tools_schema.py:319), which adds a **required** `directive_compliance` string field and inlines the numbered rules into the `answer` and `directive_compliance` descriptions. Rules text = `_extract_directive_rules` (prompts.py:59, from `name`/`content`). The ordering of directives comes from `list_directives` (`ORDER BY priority DESC, created_at DESC, id DESC`, ME:22507).
- `directives_applied` in the response = the list passed in. Directive text is never checked after the answer (the "REJECTED" wording is prompt-only).

### 8.2 Decision model (engine/decision_model.py, 912 lines; 575 code)
- An HTTP client for "System One" typed questions (`noul`/`choice`/`score`) against providers `typesafe` (`/v1/systemone`), `cloudflare` (Workers AI envelope), `openai` (`/v1/decisions`). `decision_engine(operation)` (901) returns None unless `decision_model_config(operation)` is set; `DECISION_MODEL_PROVIDER` default `none`.
- Methods: `ask/ask_all` (batched questions), `rank(query, docs, prune, shortlist, min_keep)` (541, listwise Choice + Score cut; scores are positions `(n-pos)/n`, 0 past the cut), `evidence_is_sufficient` (588, Score ≥ top level), `could_change_page` (634, MM delta gate), plus the recall reranker interface (`rerank_interface`, 474). Token windows via `count_tokens/truncate_to_tokens`, retries via `remote_retry`.
- Consumers: recall reranker (05), consolidation triage (§3.3), reflect orchestration (§6.3; only `typesafe`/`hindsight` count for reflect), MM delta gate (12).
- **Recommendation: phase-5 stub.** Port the interface (`DecisionModel` Go interface returning `nil` → every consumer takes the no-model branch) and the branch points; defer the client until a user configures a provider. Prod: none (assumption, consistent with §2.2/§3.3; verify `HINDSIGHT_API_DECISION_MODEL_PROVIDER` in prod env).

### 8.3 Bank templates (engine/bank_templates.py, 818 lines; 684 code)
- Manifest v`"1"`: `BankTemplateManifest{version, bank: BankTemplateConfig (config field overrides, many validators), mental_models: [BankTemplateMentalModel], directives: [BankTemplateDirective]}`; `validate_bank_template` (442) returns error strings.
- `apply_bank_template_manifest` (494) — `POST /banks/{bank}/import` (http.py, see 01): auth projection of default-template resources, create bank if missing, config updates, then `_apply_bank_template_resources` (719) upserting MMs/directives matched by id/name (`_mental_model_matches_template` 688, `_directive_matches_template` 709). `apply_default_bank_template_resources` (653) applies `HINDSIGHT_API_DEFAULT_BANK_TEMPLATE` to each new bank (ME:691). Export is the reverse (http.py).
- Hermes' setup wizard can POST a template (§9); otherwise unused. Port as `internal/banktemplate` with golden manifests from Python (validation error strings are API-visible).

## 9. What the Hermes plugin exercises (plugin 1.2.4, git f14cc1eb5; reference tree now ships 2.0.0)

| Feature | Exercised in prod? | Evidence |
|---|---|---|
| Consolidation after retain (`aretain_batch` → queued `consolidation` task) | **Yes**, every retain | `ENABLE_AUTO_CONSOLIDATION=True`; plugin `observation_scopes` default `"shared"` → one untagged scope `[[]]` (§2.2) |
| Parallel scopes, per-tag / fanout strategies | No (shared scope) | §2.2; so the §5.2 race is not reachable in prod |
| Observation rows in recall | **Yes** | plugin recall types default `["observation"]`; prod config `observation,world` (05) |
| Reflect agent | **Yes**, when the Hermes LLM calls `hindsight_reflect` (memory_mode `hybrid`) or `prefetch_method=reflect` | `areflect(bank_id, query, budget=self._budget or "mid", tags?)` → 10 iterations |
| `search_mental_models` tool | Only if a template/user created any MM (`has_mental_models`) | no plugin path creates MMs |
| Directives | Only via a wizard-applied template | — |
| MM refresh, pages, delta ops, retractions | No (no MMs) | 12 |
| Decision model (triage, orchestrated reflect, delta gate) | No (provider `none`, assumed) | §8.2 |
| Observation tree | No (control-plane UI only) | §4.4 |
| `observation_history` writes | **Yes** on every observation update | §4.2 |
| Structured output (`response_schema`) on reflect | No (plugin sends none) | — |

Prod critical path for parity: consolidation job (combined, single scope, LLM batches of 8, dedup 0.97, history) + `reflect_async` agent mode (forced `search_observations` → `recall`, free turns, `_finish` closing `done`, forced synthesis fallback) + presenter + tool payloads. Everything else is secondary for the user and can follow later.

## 10. Go package design

Python "code" = lines minus blanks, comments, docstrings (counted with `ast`). Go estimate ≈ 1.3-1.5× code lines (explicit errors, types) minus prompt strings (owned by the prompts package of 09).

| Go package | Responsibility | Python sources | Py code lines | Est. Go LOC | Phase |
|---|---|---|---|---|---|
| `internal/consolidation` | job entry (`_handle_consolidation` → run job), fair fetch, batch keys, scope resolution/globs/strategies, per-LLM-batch loop with bisection + re-ask, `to_actions`, `_with_earlier_states`, dedup adjudication, apply actions, stats, pending refresh tags | consolidation/consolidator.py, consolidation/prompts.py (assembly only) | 2567 + 142 | 3600 | 4 |
| `internal/consolidation/triage` | decision-model triage (no-model branch only at first) | consolidation/triage.py | 154 | 60 stub / 250 full | 4 stub |
| `internal/store/pg` (observations part) | find_unconsolidated, insert/rewrite observation, history insert+trim, fold merged-away, delete_stale, `lock_consolidation_write_set`, `_sources_changed_since_read`, stamps | memories/pg/consolidation.py, pg/reads.py, pg/writes.py parts | ~400 | 600 | 4 |
| `internal/reflect` | `reflect_async` setup + `based_on` assembly, agent loop, `_finish`, forced synthesis (map/reduce), length rewrite, structured output, errors | memory_engine.py 16232-17008, reflect/agent.py, reflect/models.py | ~650 + 1851 + 133 | 3600 | 5 |
| `internal/reflect/present` | alias table, `present/resolve/resolve_text/drop_unseen_ids`, `compact_timestamp`, `_prune_nulls`, `_drop_unread_fields` | reflect/presentation.py, tools.py:85-128 | 131 + 40 | 350 | 5 |
| `internal/reflect/tools` | tool bodies over recall/MM/expand; tool JSON schemas served from Python-generated goldens | reflect/tools.py, reflect/tools_schema.py | 520 + 353 | 1000 (+ JSON goldens) | 5 |
| `internal/doc` | structured document, split/render, delta ops parse/validate/apply, correction prompts, retractions scanners | reflect/structured_doc.py, delta_ops.py, retractions.py | 264 + 505 + 111 | 1300 | 5 (MM) |
| `internal/decision` | interface + nil implementation; client later | decision_model.py | 575 | 80 stub / 900 full | defer |
| `internal/observationtree` | entity TF-IDF clustering for `GET /observations/tree` | observation_tree.py | 444 | 650 (+ float goldens) | late |
| `internal/banktemplate` | manifest models, validation, apply/export | bank_templates.py | 684 | 900 | late |

Total for this area ≈ 11-13k Go LOC (prompts excluded). Critical path for the prod parity gate (§9): consolidation + store + reflect + present + tools ≈ 9k.

Design notes:
- One `LLM` interface with `CallWithTools(messages, tools, declaredTools, toolChoice, scope, temp, strict, maxCompletionTokens)` and `Call(responseFormat, skipValidation)`; record/replay keyed by scope + request bytes (14).
- Concurrency in the agent: tool calls via `errgroup` writing into a pre-sized slice by call index (order = call order, as Python). Consolidation: per-scope `sync.Mutex` map keyed by the same normalised tag key; `consolidation_llm_parallelism` as a semaphore; exact mode sets it to 1.
- JSON: tool results and presenter output must reproduce `json.dumps(..., default=str, ensure_ascii=False)` (separators `", "`/`": "`, insertion order, Python `str(datetime)`/`str(UUID)`) — use the shared pyjson encoder from 09/14, never `encoding/json`.
- Python `str.splitlines`, `repr()`, `re` with lookaround, `hashlib.sha1` hex, `int()` truncation in `max_iterations` — small helpers in `internal/pycompat` with fuzz tests.

## 11. Equivalence tests and gates

1. **Pure-function fuzz vs Python** (level 4, harness of 14): `to_actions`, `_with_earlier_states`, `_consolidation_batch_key`, `_resolve_obs_tags_list`, `_expand_scope_globs`, `_resolve_write_scopes`, `_fair_group_slice`, strategy parsing, `_norm_obs_text`, `_dedup` threshold tie, presenter (`present`, `resolve`, `resolve_text`, `drop_unseen_ids`, `compact_timestamp`), `_resolve_tool_arg_ceiling`, `_with_cited_handles`, `_count_messages_tokens`, `split_context_history`, `split_markdown`/`render_document` (incl. `\r`, ` `, fences), `apply_operations`, `parse_delta_operation_list`, `_correction_prompt`, `_unreachable_correction_prompt`, `_drop_ids_from_text`, `_is_context_overflow_error`.
2. **Record/replay, byte-level request equality**: consolidation job over a fixture bank (single scope, then 2 scopes with parallelism 1), asserting every LLM/embedding request body and the final DB dump (masked uuid/time columns). Reflect with budgets low/mid/high, with/without MMs, with directives, absence path (`answer_found=false`), `_SEARCH_FIRST_ERROR` path, hallucinated tool, context compaction, forced synthesis (single and map/reduce), length rewrite. Wait for an idle queue before each reflect (freshness counter, §6.1 step 8).
3. **DB invariants after every consolidation step** (from §4.3): `proof_count = cardinality(distinct source_memory_ids)`; every source id is a live non-observation unit of the same bank; history rows ≤ 50 per observation; no observation without sources.
4. **Concurrency**: TLA+ model of claim + per-scope locks + write-set lock (§5.3); a deterministic Python repro of the §5.2 lost source (scopes `{a}` and `{a,b}`), Go fix recorded in `deviations.md`; race detector on the Go job.
5. **System tests (reference/hindsight-system-tests)** that must pass against the Go server: 20, 21, 22 (safety nets, observation merge; triage only once decision model exists), 24 (scopes, globs), 25, 25c, 26, 27, 28, 29, 40, 41, 43, 45, 48; later 30, 31, 35-38, 54, 56, 64b, 102, 116, 117; skip 47 (decision-orchestrated) and 111 (knowledge banks) until those features are ported.
6. **Gate for phase 5**: all of 1-3 green on the prod path + one real-LLM shadow week where Go and Python answer the same Hermes reflect queries and an LLM judge scores parity (byte equality is impossible at temperature 0.9).

## 12. Risks and open questions

Risks (summary; detail in the sections):
- R1 (high) Byte-exact LLM request reproduction for reflect: presenter aliases, `_with_cited_handles` enums, tool schemas, pyjson encoding, freshness counter. Mitigation: golden schemas, pyjson, fuzzing, replay gate.
- R2 (high) Reflect is not reproducible end-to-end (temperature 0.9, concurrent tools, wall-clock trace fields). Mitigation: replay at the request level, mask traces, judge-based shadow parity.
- R3 (medium) Pydantic error text sent back to the LLM on re-asks (consolidation `_call_with_one_reask`, delta `_correction_prompt`). Mitigation: capture the exact strings for each failure class from Python; generate them from a table in Go.
- R4 (medium) Lost-source race in parallel combined scopes (§5.2). Not in prod. Mitigation: lock-time merge in Go + deviation note.
- R5 (medium) Regex features absent from RE2 (§7.4) and Python `\w`/IGNORECASE Unicode semantics. Mitigation: hand-written scanners + fuzz.
- R6 (medium) Global vs per-bank config reads (history toggle, reflect limits) — copy the quirks, do not "fix" silently.
- R7 (low) `str.splitlines`, `repr`, `int()` truncation, sha1 ids — pycompat helpers.
- R8 (medium) Scope: phase-5 estimate of 0.5-1 week for reflect/MM/pages/MCP is too small by ~4×: reflect alone is ~5k Go LOC plus harness work.

Open questions:
- Does prod set `HINDSIGHT_API_DECISION_MODEL_PROVIDER`, `observation_scopes`, `consolidation_llm_parallelism`, or any reflect overrides (`reflect_default_options`)? Assumed defaults.
- Does the Hermes setup wizard ever apply a template with MMs/directives in prod? If yes, MM refresh/pages move onto the critical path.
- Will the user move Hermes to plugin 2.0.0 (reference tree)? Its call surface was not mapped here.
- Should `reflect/observations.py` (dead code) and the knowledge-bank image paths (`kb_images`) be dropped from the port (recommended)?
