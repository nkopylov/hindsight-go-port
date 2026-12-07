# 11 — memory_engine.py, part B (lines 8490–17008)

Source: `reference/hindsight-api-slim/hindsight_api/engine/memory_engine.py` (Hindsight 1.3.0, pin 47831d5).
All `file:line` references are to that file unless another file is named. "ME" = memory_engine.py.
Neighbours: part A in [10-engine-a](10-engine-a.md) (ends at 8490), part C in [12-engine-c](12-engine-c.md) (starts at 17009),
recall internals in [05-recall-search](05-recall-search.md), consolidation/reflect agent in [06-consolidation-reflect](06-consolidation-reflect.md),
queue in [07-queue-worker](07-queue-worker.md), schema in [03-schema-db](03-schema-db.md). Items marked **(unverified)** were inferred, not read.

## 0. Summary

- Part B = ME lines 8490–17008: 8,519 physical lines, ≈5,400 executable lines (non-blank, non-comment, docstrings removed; `python3 ast` count, same method as 10 §0).
- It is the **read/curation half** of the god object plus the two hot entry points: `recall_async`/`_search_with_retries` (9727–11714, ≈1,100 exec lines; algorithm already in 05) and `reflect_async` (16299–17007; orchestration only, agent loop in `reflect/agent.py`).
- The rest is CRUD with transactional cascades: documents (get/delete/update/reprocess/chunks/history), memory units (list/get/delete/bulk delete/curate-edit-invalidate-revert), bank (delete/clear, profile, config, disposition, mission, list, lazy create), observations (clear, scopes, history, retry failed), LLM-trace and audit readers, graph view, prompt preview, extraction dry run.
- Deferred/later in this range: transfer submits and import worker bodies (8492–8749, 9393–9682), all attachment code (8783–9391) except the `attachments` row DELETE inside `delete_document`, knowledge-bank `documents_task` in recall, decision-model branches (prod has none), validator pre-authorization machinery (15652–15948).
- LLM calls made **directly** here: only `extract_dry_run` (one retain extraction) and, through `run_reflect_agent`, all reflect turns. Embedding calls: recall query (1/recall), reflect MM search (1/tool call), curation re-embed (1–2 per edit/revert).
- Python clock in part B: `datetime.now(UTC)` ×2 (14961 llm stats, 15197 audit stats), `time.time()` ×2 (9996, 16437; log ids only), `_recall_scoring_now` ×4 per recall (part A helper). No inline SQL `now()` in part B; DB-side `now()` lives in the store helpers it calls (`pg/writes.py` curation: `invalidated_at`, `updated_at` ×3).
- Random/uuid: `uuid4` ×4 (8666, 9524 archive keys — later; 9996, 16437 log ids — no data effect). Indirect: `banks.internal_id = uuid4()` via `_ensure_bank_exists` → `create_bank_row_on_conn` (retain/bank_utils.py:371) → per-bank index names.
- In-scope Go for part B: ≈6.0k LOC (+≈2.5k tests), see §3.

### 0.1 Brief numbers checked in this range

| Brief claim | In part B | Evidence |
|---|---|---|
| memory_engine.py is a ~25k-line god object | 25,270 lines total; part B 8,519 physical / ≈5,400 executable | `wc -l`; ast-based count over 8490–17008 |
| 87 `now()` calls (server-wide) | part B contributes 2 `datetime.now(` (14961, 15197), 0 inline SQL `now()`, 2 `time.time()` (log ids), 4 `_recall_scoring_now` uses per recall; indirect `reflect/prompts.py:45` | `grep -nE 'datetime\.now\(|utcnow\(|NOW\(\)|now\(\)'` restricted to 8490–17008 |
| 38 order-dependent places (server-wide) | 12 listed for part B in §4 (a–l); not reconciled against the brief's global count | code reading |
| recall = 4 arms + RRF | `result_lists = [semantic, bm25, graph]` + `temporal` when non-empty (10836–10838); RRF or interleave (10839) | ME:10836–10840 |
| prod: reranking OFF, BM25 arm OFF (`ENABLE_TEXT_SEARCH=false`) | env `HINDSIGHT_API_ENABLE_TEXT_SEARCH` / `HINDSIGHT_API_ENABLE_RERANKING` (config.py:1258,1261), both default True (2448, 2451); bank keys read at ME:9981 and `_resolve_reranking` (part A) | config.py, ME:9981–9984 |
| exact mode needs concurrency 1 | recall has a `gather` (10360) of two independent awaits only; part B mutations are single-tx per call, post-commit enqueues sequential | §4 |

## 1. Section map

| Lines | Responsibility | Target Go package | Scope |
|---|---|---|---|
| 8490–8749 | transfer: inline document export, async export/import/clone submits, alias refusal | `internal/transfer` | later |
| 8751–8781 | `retrieve_bank_file_stream` (export download) | `internal/files` | later |
| 8783–9391 | attachments: info, discard, resolve, per-document/chunk/memory lookups, blob GC, VLM gate, store | `internal/attachments` | defer (keep the row DELETE used by `delete_document`) |
| 8988–9033 | `_evidence_as_stored` (reflect evidence hydration) | `internal/reflect` | phase 5 |
| 9393–9682 | import worker bodies, archive stash/retrieve, import validation | `internal/transfer` | later |
| 9684–9725 | sync `recall` wrapper | — | drop |
| 9727–10241 | `recall_async` ingress | `internal/recall` | phase 3 |
| 10242–10265 | `_candidate_embeddings` (decision-model dedup) | `internal/recall` | drop (no decision model) |
| 10267–11714 | `_search_with_retries` pipeline | `internal/recall`, `internal/recall/fusion`, `internal/recall/budget` | phase 3 (see 05) |
| 11715–11781 | `get_document` | `internal/documents` | phase 1 |
| 11783–11972 | `delete_document` cascade | `internal/documents` | phase 1/2 |
| 11974–12192 | `update_document` (retag / rescope cascade) | `internal/documents` | phase 2/4 |
| 12194–12573 | `delete_memory_unit(s)` | `internal/memories/curation` | phase 1/2 |
| 12575–12877 | `delete_bank` / clear bank / clear one fact type | `internal/banks` | phase 1 |
| 12879–13138 | `clear_observations`, strategy preview, observation scopes, retry failed consolidation, clear observations for one memory | `internal/observations` | phase 4 |
| 13140–13169 | `_reembed_memory_text` | `internal/retain/embedding` | phase 2 |
| 13170–13765 | `update_memory_unit` (edit / invalidate / reason / revert) | `internal/memories/curation` | phase 2/4 |
| 13767–13807 | `run_consolidation` (inline, test-only) | — | drop |
| 13809–13890 | `get_graph_data` | `internal/graphview` | phase 1 |
| 13892–13968 | `_EXTRACTION_OVERRIDE_FIELDS`, `preview_prompt` | `internal/prompts/preview` | phase 2 (golden prompt test) |
| 13969–14171 | `_chunk_index_per_fact`, `extract_dry_run` | `internal/retain/dryrun` | phase 2 |
| 14173–14318 | `list_memory_units`, `get_memory_unit` | `internal/memories` | phase 1 |
| 14320–14387 | `list_documents` | `internal/documents` | phase 1 |
| 14389–14508 | `get_observation_history` | `internal/observations` | phase 4 |
| 14510–14642 | `get_chunk`, `get_document_history`, `list_document_chunks` | `internal/documents` (+`/history`) | phase 1 |
| 14644–14728 | `reprocess_document` | `internal/documents` | phase 2 |
| 14741–15066 | LLM request trace list + stats | `internal/llmtrace` | phase 1 (read-only) |
| 15068–15253 | audit log list/get/stats | `internal/audit` | phase 1 (read-only) |
| 15255–15540 | bank profile, existence guards, lazy create | `internal/banks` | phase 1 |
| 15542–15650 | bank config read/update/reset | `internal/banks/config` | phase 1 |
| 15652–15948 | template-import pre-authorization (validator bookkeeping) | `internal/banks/templates` | mostly drop |
| 15950–16071 | config-update validation, default bank template | `internal/banks/config`, `internal/banks/templates` | phase 1 |
| 16073–16230 | disposition, mission, `list_banks` | `internal/banks` | phase 1 |
| 16232–16297 | reflect / MM-refresh LLM selection, decision-model gate | `internal/reflect`, `internal/llm/config` | phase 5 |
| 16299–17007 | `reflect_async` | `internal/reflect` | phase 5 |

## 2. Details per chunk

### 2.1 Chunk 8490–9727: transfer submits, attachments, import (mostly deferred / later)

| Lines | Method(s) | Responsibility | Side effects / SQL | LLM | Go package / scope |
|---|---|---|---|---|---|
| 8492–8522 | `export_documents_async` | inline document export → `transfer.export_documents(backend, bank, ids, include_observations, include_knowledge_base, memories=get_memories())` | read only | — | `internal/transfer` (**later**) |
| 8524–8568 | `submit_export_documents_async` | guard: `(include_observations or include_knowledge_base) and document_ids is not None` → `ValueError` (400) (8544–8547); payload `{document_ids, include_observations, include_knowledge_base, _tenant_id?, _api_key_id?}`; `_submit_async_operation(op_type=task_type="export_documents")` | enqueue (async_operations row) | — | `internal/transfer` (**later**) |
| 8570–8607 | `submit_bank_export_async` | payload `{include_data, include_bank_config, include_history}` from `TransferScope`; op `export_bank` | enqueue | — | later |
| 8609–8615 | `_refuse_alias_as_new_bank_id` | `bank_aliases.refuse_alias_as_bank_id_on_conn` → 409 | read | — | `internal/banks` |
| 8617–8686 | `submit_bank_import_async` | target = `target_bank_id or read_bank_manifest(archive).source_bank_id`; target must not exist (ValueError, 8647–8651); `validate_new_bank_id`; alias refusal; archive stashed at `f"{bank_storage_prefix(bank_id)}imports/{uuid4()}/transfer.zip"` (8666); op `import_bank` recorded against the **source** bank_id | file store write + enqueue | — | later |
| 8688–8749 | `submit_bank_clone_async` | same checks; `target == bank_id` → ValueError (8710); op `clone_bank` | enqueue | — | later |
| 8751–8781 | `retrieve_bank_file_stream` | auth via `get_bank_profile`; key must start with `bank_storage_prefix(bank_id)` or legacy `banks/{bank_id}/` (8775) else `None` (→404); `file_storage.exists/get_size/retrieve_stream` | file read | — | `internal/files` (needed only for export download → later) |
| 8783–8825 | `_retain_attachment_info` | placeholder ids from item text (first-seen order) → `resolve_attachments` → `RetainAttachmentInfo` list for the validator | read | — | **defer** (attachments) |
| 8827–8875 | `_discard_unreferenced_attachments` | on refused retain: per refused document `SELECT storage_key … DELETE FROM attachments WHERE bank_id,document_id,short_id = ANY` then reclaim blobs | DELETE attachments | — | defer |
| 8877–8986 | `resolve_attachments`, `attachments_for_documents` (`ORDER BY document_id, created_at`), `attachments_for_chunks` | attachment metadata lookups for recall/doc/chunk responses | read | — | defer; Go returns empty maps (prod has no attachments — **unverified**, check `SELECT count(*) FROM attachments` on familyclaw) |
| 8988–9033 | `_evidence_as_stored` | reflect: re-hydrates cited facts from `store.get_memories(unit_ids)` adding `document_id, chunk_id, tags, metadata, mentioned_at.isoformat()`, `attachment_ids` (only store-owned) via `MemoryFact.model_validate({**fact.model_dump(), …})`; missing ids keep the tool's fact | read | — | **in scope** → `internal/reflect` (response hydration) |
| 9035–9126 | `attachments_for_memories` | per-unit attachment ids from `memory_units.attachment_ids`, observation → through sources (`_observation_attachment_refs`) | read | — | defer |
| 9128–9183 | `retrieve_bank_attachment`, `reclaim_unreferenced_attachments` | blob read; maintenance-loop reclaim | file I/O, DELETE | — | defer |
| 9185–9298 | `_reclaim_orphaned_attachments`, `_delete_files_quietly`, `_document_attachment_keys`, `_sync_store_owned_document_attachments`, `_drop_orphaned_attachments`, `_unreferenced_attachment_blobs` | blob GC helpers. **`_drop_orphaned_attachments` (9267) is called by `delete_document`** → `SELECT storage_key …; DELETE FROM attachments WHERE bank_id=$1 AND document_id=$2` | DELETE attachments | — | keep the two-statement DELETE in `internal/documents` even with attachments deferred (keeps DB dumps equal; file delete becomes no-op) |
| 9300–9391 | `_require_vision_capable_retain_llm`, `store_retain_attachments` | VLM gating (422 `VisionNotSupportedError`), `store_images` in a tx after `_ensure_bank_exists` | INSERT attachments + blobs | — | defer |
| 9393–9483 | `import_bank_async` | worker body of `import_bank`/`clone_bank`: idempotent retry — if op `result_metadata.restored_bank_id == bank_id` and the bank exists, `delete_bank` first (9420–9433); `on_bank_created` writes `restored_bank_id` into the op row; then `transfer.import_bank` | many | — | later |
| 9485–9539 | `import_documents_async` | `on_conflict ∈ {skip, replace, new-id}` else ValueError; validate; `_ensure_bank_exists`; stash archive (`uuid4` at 9524); op `import_documents` | enqueue | — | later |
| 9541–9682 | `_retrieve_archive` (temp file), `_stash_archive`, `_report_imported_documents` (validator `on_retain_complete` per doc), `_validate_import`, `_run_import_documents` (→ `transfer.import_documents`, then `_submit_post_insert_maintenance`) | | | — (import replays retain without LLM) | later |
| 9684–9725 | `recall` (sync wrapper via `asyncio.run`) | test helper | — | — | **drop** |

Chunk notes:
- Nothing in 8490–9683 is on the production hot path (Hermes plugin: retain/recall/reflect only). The whole chunk is ≈700 executable lines, of which only `_evidence_as_stored` (~30) and the attachment-row DELETE used by `delete_document` must be ported in phase 2–5.
- `uuid.uuid4()` at 8666 and 9524 (archive storage keys) — later phase only.

### 2.2 Chunk 9727–11714: recall (`recall_async`, `_candidate_embeddings`, `_search_with_retries`)

The step-by-step pipeline, formulas and SQL are in [05-recall-search](05-recall-search.md) §2–§8; not repeated. This section adds only what 05 does not state, verified against the code.

| Lines | Method | Responsibility | Go package |
|---|---|---|---|
| 9727–10241 | `recall_async` | ingress: auth, cancel checkpoint, `sanitize_text`, query token cap, fact-type default/validate, rank-score `min_scores.reranker` 400, validator, forced tag scope, `_require_bank_exists`, fuzzy tags, bank config → budget/flags, `recall_id`, OTel span, optional knowledge-bank `documents_task`, `_search_semaphore` + 3 connection-error retries, empty-result `_raise_if_bank_deleted`, validator post-hooks | `internal/recall` (`Recall`) |
| 10242–10265 | `_candidate_embeddings` | stored vectors for decision-model dedup: parses pgvector text `row["embedding"][1:-1].split(",")` into float32; any error → `None` (dedup asks every pair) | `internal/recall` — only with `decision_model` reranker → **drop** for prod (reranking OFF) |
| 10267–11714 | `_search_with_retries` | stages 1–9 (05 §2 table) | `internal/recall` + `internal/recall/fusion`, `internal/recall/budget` |

Additional facts for the port:
- `recall_id = f"{bank_id[:8]}-{int(time.time()*1000) % 100000}-{uuid4().hex[:6]}"` (9996). Used only in logs and as the `budgeted_operation` key `recall-{recall_id}` (10527) — **no data effect**; Go may use any unique id.
- `_recall_scoring_now(question_date)` is evaluated **four separate times** per recall: tracer `query_timestamp` (10287), `FullRecallRequest.now` (10388, dead on Postgres), `reranker.rerank(now=…)` (10963), `apply_combined_scoring(now=…)` (11025). With a live clock these differ by microseconds; recency in days moves by ~1e-11, below the 1e-9 score tolerance. Go: compute once per request (record as a benign deviation).
- `_search_semaphore = asyncio.Semaphore(recall_max_concurrent)` (3578). Connection-error retry: `TooManyConnectionsError`, `CannotConnectNowError`, or any `PostgresError` whose `str` contains "connection"; sleep `0.5*2**attempt` (10117), 4 attempts total; final error `Exception("Exceeded maximum retries for search due to connection errors.")`.
- `fact_type` order matters for tie order: arms are concatenated per fact type in `request.fact_type` order (10579–10595) before a stable sort (10579–10589). Hermes sends `recall_types observation,world` explicitly (brief), so prod is deterministic; default `list(VALID_RECALL_FACT_TYPES)` is frozenset-order (05 §9 row 2).
- Concurrency inside a recall: `asyncio.gather(embed, resolve_temporal_constraint)` (10360) — independent, no order effect; `asyncio.create_task(documents_for_memory_bank)` (10037, knowledge banks → deferred); `asyncio.create_task(_candidate_embeddings)` (10953, decision model only). The 4 arms run in `retrieve_all_fact_types_parallel` (05 §3).
- Passthrough when reranking is not `cross_encoder`: `ScoredResult(ce=0, ce_norm=0, weight=0)` over `sorted(merged, key=rrf_score, reverse=True)` (10976–10984; Python `sorted` is stable).
- Combined scoring branch selection (11001–11053): decision-model served → keep order; `interleave` → `weight=rrf_score` and **no re-sort**; else `apply_combined_scoring` + optional `apply_post_rerank_boost`, then stable `sort(key=weight, reverse=True)`.
- `min_scores` filters are inclusive `>=` (11066–11072); `reranker` floor dropped when the served provider is in `RANK_SCORE_PROVIDERS`.
- prefer_observations (11122–11178): considers only `scored[:2*thinking_budget]` observations; if any lacks `source_memory_ids`, re-reads via `store.get_memories` (and overwrites `source_memory_ids` in place). Drops raw `world`/`experience` whose id is in the union of sources, from the **whole** `scored_results`, then cuts `top_scored = scored[:2*budget]` (backfill).
- Chunks (11186–11300): slot order = first-seen `chunk_id` of `top_scored`; an observation without a chunk contributes its sources' chunk ids (from `store.recall_observation_chunk_ids`) **in the position of the observation**; dedupe across all; tag filter via `visible_document_ids` when any tag filter is active; then token budget: whole chunk if it fits, else one truncated chunk `truncate_to_tokens(text, remaining)` with `truncated=True` and **stop** (`break`). `remaining<=0` → stop without adding.
- Token selection: `select_facts_within_budget(fact_ids_ordered, text_by_id, max_tokens, count_tokens)` (11314) — see 05 §8.
- Source facts (11392–11468): order of `obs_sources.items()` = store return order when any observation lacked carried sources (SQL order dependency — see 05), else `top_scored` order. Dedupe first-seen. `_make_source_fact` isoformats timestamps (Python `isoformat`: `+00:00`, microseconds only when non-zero → `pyfmt.Isoformat`).
- Entities (11480–11594): `entities_dict` is keyed by **canonical_name**; two distinct entity ids with the same canonical name overwrite each other (last write wins, `entity_id` of the later one). Port as is.
- `RecallScores.reranker = None` when `reranking != "cross_encoder"` or served provider is `rrf` or in `RANK_SCORE_PROVIDERS` (11597–11611) — prod (reranking OFF) always `null`.
- `MemoryFact` timestamps via `_iso_or_passthrough` (part A 1970s). `attachment_ids=r.attachment_ids` (None on Postgres unless the store carries them).
- Failure wrapping: any non-cancel exception → `RuntimeError(f"Failed to search memories ({type(e).__name__}): {e!r}")` (11712). The message embeds Python `repr`; HTTP 500 body text cannot match byte-for-byte → normalize in tests / record deviation.
- `store.full_recall` (10377–10498) returns `None` on Postgres (`memories/base.py:1988`) → dead path, drop.
- No LLM call in recall on prod config. Embedding call: `generate_embeddings_batch(self.embeddings, [query], input_type="query")` (10347) — one per recall unless `_query_embedding` is passed (consolidation batches its own). Whether `input_type` reaches the wire depends on the embeddings provider (OpenAI-compatible: unverified here, see 08-providers-llm).

### 2.3 Chunk 11715–12574: documents and memory-unit deletes (in scope, phase 1/2)

#### `get_document` (11715–11781) → `internal/documents`
- `_authorize_bank_read(GET_DOCUMENT)` → tag scope (nil without validator). `store.get_document_with_counts` (`memories/pg/documents.py:263-296`): one row: `d.id, bank_id, original_text, content_hash, created_at, updated_at, tags, retain_params` + `unit_count, world_count, experience_count` (LEFT JOIN GROUP BY on `memory_units` of that document) + `observation_count` = observations whose sources match the document (`_observations_via_source_match_sql`, not read here — **unverified** shape).
- Response dict (key order matters for JSON byte-compat only if the API layer does not re-model it — the API maps it through a Pydantic response, see 01-http-api): `id, bank_id, original_text, content_hash, memory_unit_count, nodes_by_fact_type{world,experience,observation}, created_at (isoformat|None), updated_at, tags ([] when null), document_metadata (= retain_params.metadata or None), retain_params (or None), observation_scopes (= retain_params.observation_scopes or None)`; `attachment_filenames` only for store-owned docs (never on Postgres).
- Not found or outside the tag scope → `None` (→404).

#### `delete_document` (11783–11972) → `internal/documents` (transactional cascade)
Exact order inside one transaction, retried as a whole by `retry_with_backoff` (11929):
1. `SELECT bank_id FROM banks WHERE bank_id=$1 FOR NO KEY UPDATE` (11842) — bank-level serialization of deletes.
2. `store.lock_document_row` → `pg_retain.lock_document_hash` (row lock on the document; `postgres.py:1210`).
3. `document_source_units` (`pg/documents.py:299`): `SELECT id … fact_type IN ('experience','world')` (no ORDER BY) + `SELECT COUNT(*)` of all units of the document.
4. If units: `_delete_stale_observations_for_memories(conn, bank, unit_ids)` (sweep #1, → `retain.fact_storage.delete_stale_observations_for_memories`, ME:17786; covered by 04-retain/06).
5. If units: `graph_maintenance.enqueue_relink_victims`, `enqueue_entity_prune_candidates` (graph_maintenance.py:96,146 — writes queue rows for the graph_maintenance task; see 07).
6. `delete_document_rows` (`pg/documents.py:317`): read `documents.file_storage_key`; `ops.delete_unit_links(memory_links, bank, unit_ids)` (links in lock order); `DELETE FROM documents WHERE id=$1 AND bank_id=$2 RETURNING id` (FK cascade removes memory_units → unit_entities, links, chunks — per 03-schema-db).
7. If deleted and `llm_trace_delete_with_document` (and llm_requests persistable): `DELETE FROM llm_requests` of rows where `metadata->>'document_id'=$2 OR metadata->'memory_ids' ?| $3 OR metadata->'source_memory_ids' ?| $3`, locked in id order (`llm_requests_locked_in_id_order`). Before the tx, `self._llm_recorder.flush()` (recorder buffers up to 0.5 s).
8. If units: sweep #2 of stale observations (catches observations committed by a concurrent consolidation).
9. If deleted: `_drop_orphaned_attachments` (SELECT + DELETE `attachments` rows of the document); plus `file_storage_key` → files deleted after commit (best effort).
- Result `{"document_deleted": 0|1, "memory_units_deleted": units_count if deleted else 0}`.
- After commit (each best-effort, exceptions logged): bank-stats cache invalidate; if `invalidated_obs>0` and `enable_auto_consolidation` → `submit_async_consolidation`; if deleted → `_submit_refreshes_for_retracted_grounding` (12-engine-c §2.9); if units → `submit_async_graph_maintenance(force_sweep=True)` and `_submit_vector_index_maintenance_quietly(after="document deletion", grew=False)`.
- Enqueue order is observable in `async_operations` (created_at/order): consolidation → mental-model refreshes → graph_maintenance → vector-index. Go must keep that order.

#### `update_document` (11974–12192) → `internal/documents`
- Inputs: `tags` XOR (`add_tags`/`remove_tags`) (both → 422 "Send either tags or add_tags/remove_tags, not both"), `observation_scopes` (list or string preset).
- `label_tag_keys(config.entity_labels)` resolved **before** the row lock (cache miss takes a 2nd connection).
- Inside `track_observation_changes()` and one tx: `current_document_tags(for_update=True)` (`pg/documents.py:345`); partial: `kept = [t for t in current if t not in removed]`, `tags = kept + [t for t in dict.fromkeys(add_tags) if t not in kept]` (order-preserving, dedupe add_tags first-seen).
- `retag = tags if tags is not None and (current is None or set(current) != set(tags)) else None` — set comparison; reordering is a no-op.
- `_retagged(existing)`: `retag` list, then append `carried_label_tags(existing, label_keys, current_tags)` not already present (entity-label projected tags survive a retag, issue #4068).
- `_rescoped(scopes)`: new = `observation_scopes` if given else `_renamed_scopes(scopes, current_tags, retag or [])` (part A §2.17); returns `json.dumps(new)` (Python default separators `", "`/`": "` — byte-relevant if stored as text; **unverified** whether the column is jsonb, in which case formatting is irrelevant) or `None` when equal to `_normalize_scopes(scopes)`.
- `store.update_document_tags` then, if `retag` or `observation_scopes`, `store.retag_document_memories(tags=retag, retagged=_retagged, rescoped=_rescoped)` (postgres.py:999) → `invalidated_observations`, `requeued_units`.
- After commit: stats-cache invalidate if invalidated>0; if invalidated>0 or requeued>0 and auto-consolidation → build `DocumentEvent(kind=RETAG, observations_removed=ObservationIdSample.of(removed))` **before** submitting (timestamped now — clock read inside `DocumentEvent`, **unverified** where), `submit_async_consolidation`, `append_operation_events(backend, op_id, [event])` (document_history.py:197).
- Returns `False` when not found.

#### `delete_memory_unit` (12194–12355) / `delete_memory_units` (12357–12573) → `internal/memories/curation`
- Invalid UUID → `ValueError("Invalid unit_id: '<id>' is not a valid UUID")` (single) / `ValueError(f"Invalid unit_id: {raw!r} is not a valid UUID")` (bulk, Python repr quoting).
- Single: `locate_memory` (`SELECT bank_id, fact_type FROM memory_units WHERE id=$1` — note: **no bank filter**, the unit's bank wins even if the caller passed another `bank_id`; engine_curation.py:27); for `experience|world`: snapshot `{unit_id: document_id}` for history events, sweep #1, `enqueue_relink_victims`; always `enqueue_entity_prune_candidates`; `delete_memory` (links via `ops.delete_unit_links` then `DELETE FROM memory_units WHERE id=$1 RETURNING id`); sweep #2. Result `{"success", "unit_id", "message": "Memory unit and all its links deleted successfully" | "Memory unit not found"}`.
- After commit: stats invalidate; consolidation (+`deletion_events(deleted_from, changes)` appended to the op) if invalidated and auto-consolidation; graph_maintenance(force_sweep) if a source fact was deleted; if deleted: retracted-grounding refreshes + vector-index maintenance. Note: deleting an **observation** directly enqueues no consolidation and no graph maintenance.
- Bulk: `locate_memories` (`id = ANY($1::uuid[])`, no ORDER BY → per-bank list order = SQL return order); ids from other banks than `bank_id` skipped; per bank same steps; `delete_memories` deletes in chunks of `_DELETE_CHUNK_SIZE` and parses the asyncpg tag `"DELETE N"`. Result `{"requested": len(unit_ids) (including duplicates/invalid-bank), "deleted", "per_bank": {bank: {deleted, invalidated_observations}}}`.
- Order dependency: post-commit loops iterate Python **sets** `banks_with_invalidated_obs`, `banks_with_source_deletes` (12543, 12556) → submission order across banks is hash-seed dependent; irrelevant for single-bank calls (the only production case).

### 2.4 Chunk 12575–13170: bank delete/clear, observation maintenance

#### `delete_bank(bank_id, fact_type=None, delete_bank_profile=True)` (12575–12877) → `internal/banks` (delete) — phase 1
Pre-checks: `bank_kind == "knowledge"` → 400 (knowledge banks deferred; keep the check as "kind column != memory" if the column exists in the 1.3.0 schema — 12-engine-c says `banks.kind` exists); `_refuse_bank_wide_if_scoped`; validator.
Connection: `SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE` (12623) then one tx:
1. `SELECT bank_id FROM banks WHERE bank_id=$1 FOR NO KEY UPDATE`.
2a. `fact_type` given (clear one type): `bank_memories_of_type` (`engine_curation.py:79`: ids only for experience/world, plus COUNT) → sweep #1 stale observations → `delete_bank_memories_of_type` (`delete_unit_links`; `DELETE FROM memory_units WHERE bank_id AND fact_type`; `DELETE FROM invalidated_memory_units WHERE bank_id AND fact_type`) → if `observation`: `DELETE FROM observation_history WHERE bank_id` → sweep #2. Result `{"memory_units_deleted": n, "entities_deleted": 0}`.
2b. whole bank: `count_bank_contents` (3 COUNTs: memory_units, entities, documents) → `purge_bank_rows` (`engine_curation.py:126`): legacy file keys (attachments/documents keys not starting `tenants/`), then DELETE in this order: `documents, attachments, memory_units, observation_history, invalidated_memory_units, entities, graph_maintenance_queue, entity_maintenance_queue` (all `WHERE bank_id=$1`) → tenant-extension extra tables (drop in Go) → result `{"memory_units_deleted","entities_deleted","documents_deleted"}`; if `delete_bank_profile`: `DELETE llm_requests WHERE bank_id` (id-ordered lock CTE), read `bank_aliases` of the bank (cache invalidation only), `DELETE FROM banks WHERE bank_id=$1 RETURNING internal_id` (FK cascade removes the rest: async_operations, mental models, directives, webhooks… — per 03-schema-db), `result["bank_deleted"]=True`.
   - Any exception in the tx → `Exception(f"Failed to delete agent data: {type(e).__name__}: {e}")` (Python class name in the message).
3. After the tx, same connection: `drop_bank_vector_indexes(internal_id)` with `retry_with_backoff(max_retries=7, max_delay=10.0)` → `ops_postgresql.py:1395`: under `_index_ddl_lock("{schema}.memory_units")`, for each fact type suffix: `DROP INDEX CONCURRENTLY IF EXISTS {schema}.idx_mu_emb_{suffix}_{internal_id.replace('-','')[:16]}`. Per-bank partial HNSW indexes are a schema contract (see 03).
4. Files: `prefix=bank_storage_prefix(bank_id)`; delete legacy keys and prefix (`[prefix]` if profile deleted, else `documents/`, `attachments/`, `files/` sub-prefixes).
5. Cache invalidation: bank stats cache, bank_info cache, alias cache (process-local; Go equivalents).
6. If `invalidated_obs>0` and auto-consolidation → `submit_async_consolidation` (only possible in 2a). If `not delete_bank_profile` → vector-index maintenance.
- Note `delete_bank_profile=False` with no fact_type = "clear bank memories" (bank row kept; `banks.*` config untouched; `llm_requests` kept).

#### `clear_observations` (12879–12947) → `internal/observations`
Tx: bank `FOR NO KEY UPDATE`; `clear_observations_and_requeue` (`engine_curation.py:174`: COUNT observations; `DELETE … fact_type='observation'`; `UPDATE memory_units SET consolidated_at=NULL WHERE bank_id AND fact_type IN ('experience','world')`); `DELETE FROM observation_history WHERE bank_id`; `UPDATE banks SET last_consolidated_at=NULL`. Returns `{"deleted_count": n}`. **No** consolidation is submitted.

#### `preview_consolidation_strategies` (12949–12979), `list_observation_scopes` (12981–13016) → `internal/observations`
- `_STRATEGY_PREVIEW_SCOPE_CAP = 10_000`; reads scopes via `list_observation_scopes(limit=10000, offset=0)`, then pure `consolidator.preview_consolidation_strategies(strategies, [(tags, count)], sample_limit, complete=total<=len(scopes))` (no LLM; fuzz target, owned by 06).
- `list_observation_scopes`: `_require_bank_exists`, `store.observation_scope_counts` (`pg/counts.py:180`, not read here) → `{scopes:[{tags,count}], total, limit, offset}`, "most-populous first" (tie order in the SQL — **unverified**).

#### `retry_failed_consolidation` (13018–13054)
`requeue_failed_consolidation` (`engine_curation.py:197`): COUNT then `UPDATE memory_units SET consolidation_failed_at=NULL, consolidated_at=NULL WHERE bank_id AND consolidation_failed_at IS NOT NULL AND fact_type IN ('experience','world')` — **not in a transaction** (two statements on one connection; Go: wrap in tx is harmless but record). Returns `{"retried_count"}`. No consolidation submitted.

#### `clear_observations_for_memory` (13056–13138)
UUID-validate (`ValueError("Invalid memory_id: '…' is not a valid UUID")`); `_require_writable`; tx: stale-observation sweep for `[memory_id]`; `requeue_source_memory` (`UPDATE … SET consolidated_at=NULL WHERE id AND bank_id AND fact_type IN (experience, world)`; `updated_at` untouched); if deleted>0 read the memory's `document_id`. After: if auto-consolidation → **always** `submit_async_consolidation` (even when 0 observations were deleted) + `DocumentEvent(OBSERVATIONS_CLEARED, fact_id, observations_removed)` when a document is known.

#### `_reembed_memory_text` (13140–13169) → `internal/retain/embedding` (shared with retain)
Builds an `ExtractedFact(fact_type="world", entities, occurred_*, mentioned_at)` shim, `augment_texts_with_dates([shim], self._format_readable_date)` (same augmentation as retain, 04-retain), `generate_embeddings_batch(self.embeddings, augmented)` (document side — no `input_type="query"`), returns `str(embeddings[0])` = Python list repr `"[0.1, 0.2, …]"` passed as pgvector text. Go must produce the same float32 vector; the text form is irrelevant once parsed by pgvector, but float formatting must round-trip (Python `repr(float)` shortest round-trip = Go `strconv.FormatFloat(f,'g',-1,64)`).

### 2.5 Chunk 13170–13808: memory curation (`update_memory_unit`) and `run_consolidation`

#### `update_memory_unit` (13170–13765) → `internal/memories/curation` (~450 Go LOC) — phase 2/5
Input validation (all `ValueError` → 400; messages are API-visible):
- UUID: `"Invalid memory_id: '<id>' is not a valid UUID"`; `state ∉ {valid, invalidated}` → `"Invalid state '<s>': expected 'valid' or 'invalidated'."`; `text` all-whitespace → `"text must not be empty."` (Python `str.strip()` whitespace set — use `pyfmt.Strip`); `new_fact_type ∉ {world, experience}`.
- `entities` normalization (13251–13259): `cleaned = name.strip()`; keep first occurrence by `cleaned.lower()` (Python `str.lower`, full Unicode — Go `strings.ToLower` differs for a few code points, e.g. `İ`; use a `pyfmt.Lower` table or accept the deviation); `[]` = detach all; `None` = untouched.
- `_parse_edit_date` (13261): `""`/None → NULL; else `datetime.fromisoformat` (Python ≥3.11 grammar), `is_placeholder_date(dt)` → `ValueError("Date year <y> is a placeholder, not a date; send '' to clear it.")`; naive → UTC.
- `doing_edit` = any of text/context/occurred_start/occurred_end/mentioned_at/new_fact_type/new_entities is not None.

Phase 1 (short autocommit connection, no tx — 13326–13468): read `live = store.get_memories([id])` else `archived = store.get_archived_memory` (`pg/writes.py:423`); none → return None (404); fact type must be world/experience (`ValueError("Memory '<id>' is a <type>; only world/experience facts can be curated. Observations are derived and regenerate from their sources.")`).
- Edit plan: field merge rules — `context`: `""` → NULL; dates as above; `new_event_date = (new_occ_start if not None else new_mentioned_at)` **only** if occurred_start or mentioned_at was sent, else `live.event_date`.
- Entities given: `entity_date = new_occ_start or new_mentioned_at`; `store.resolve_entities(entity_resolver, conn, unit_ids=[id], sentences=[new_text], context=new_context or "", fact_dates=[entity_date], llm_entities=[[{"text": n, "type": "CONCEPT", "resolve": resolve_entities} …]], entity_labels)` — **autocommits new entities** on this connection (find-or-create, trigram similarity; algorithm in 04-retain). Names for the embedding = `store.entity_names_by_id(resolved)` (ordered by entity id — `engine_curation.py` docstring).
- Entities not given: names = current `entity_map_for_units` canonical names.
- State classification: `invalidated` + live → invalidate (may combine with edit: edit then archive); `invalidated` + archived + reason → reason update; `valid` + archived → revert plan (archive text/dates + `entity_names_by_id(record.entity_ids)`).
- Embeddings computed **outside** any tx: `_reembed_memory_text` (§2.4) for edit and/or revert. These are embedding calls → record/replay keys.

Phase 2 (one tx, 13491–13678): re-read live2/archived2 (vanished → None).
- Edit (live2): sweep #1 stale observations; if entities given (SQL store): `enqueue_entity_prune_candidates`, `clear_unit_entities` (`DELETE FROM unit_entities WHERE unit_id=$1`), and if non-empty `entity_resolver.reassert_entities_batch`, `link_units_to_entities_batch([(id, eid, entity_date)…])`, `flush_pending_stats`; if entities **not** given, re-read names under the lock and **re-embed inside the tx** if they changed since Phase 1 (a second embedding call — only under concurrency). Then `enqueue_relink_victims(include_affected_units=True)`; `store.apply_edit` (`pg/writes.py` `apply_edit`: UPDATE text/context/fact_type/dates/event_date/mentioned_at, `search_vector` recomputed via `pg_search_vector_expr` (native tsvector backend → always an expression, independent of `ENABLE_TEXT_SEARCH`; `ops_postgresql.py:71`), embedding; drops non-causal links — **unverified detail**, read the rest of `apply_edit` when porting); sweep #2. `need_consolidation = need_graph = True`, action `edit`.
- Invalidate (live2): sweep, relink victims, prune candidates, `invalidate_memory` (`pg/writes.py:432`): snapshot `unit_entities.entity_id` (no ORDER BY → array order = heap order) and causal links (`snapshot_causal_links`), `INSERT INTO invalidated_memory_units (<archive cols>, invalidation_reason, invalidated_at=now(), entity_ids, causal_links) SELECT … FROM memory_units WHERE id AND bank_id`, `delete_unit_links`, `DELETE FROM memory_units`; sweep #2. Action `invalidate`.
- Reason update (archived2): `UPDATE invalidated_memory_units SET invalidation_reason=$3, updated_at=now()`. Action `reason`; no consolidation, no graph.
- Revert (archived2): `restore_memory` (`pg/writes.py:~478`): `INSERT INTO memory_units SELECT <archive cols> FROM invalidated_memory_units`; recompute `search_vector` (same expression); `UPDATE … SET consolidated_at=NULL, consolidation_failed_at=NULL, updated_at=now()`; `restore_entity_postings` from the snapshot; `rematerialize_causal_links` from JSON; `enqueue_graph_maintenance_at_commit`; `DELETE` archive row. Then re-read names; re-embed if they differ from Phase 1; `set_memory_embedding` (`UPDATE … SET embedding=$3::vector, updated_at=now()`). Action `revert`.
- `finally`: `entity_resolver.discard_pending_stats()`; if entities were resolved in Phase 1 but the edit did not commit → `submit_async_graph_maintenance(force_sweep=True)` (orphan-entity cleanup).
- After: `DocumentEvent(kind=_CURATION_EVENT_KINDS[action] (edit→FACT_EDITED, invalidate→FACT_INVALIDATED, revert→FACT_RESTORED; ME:388), fact_id, observations_removed)` if the memory has a document; consolidation (+events) if auto-consolidation; graph_maintenance(force_sweep) if need_graph; `_submit_refreshes_for_retracted_grounding` if need_consolidation; validator post-hook; return `get_memory_unit(...)`.
- DB-side `now()` here: `invalidated_at`, `updated_at` (3 sites in pg/writes.py). With libfaketime only on Python these are **not frozen** → dump normalisation must label them (same as part A §13).

#### `run_consolidation` (13767–13807)
Inline `run_consolidation_job`; returns `{processed, created, updated, skipped}`. No non-test caller (06 §2 verified with grep). **Drop**, or keep only as a test hook.

### 2.6 Chunk 13809–14172: graph view, prompt preview, extraction dry run

#### `get_graph_data` (13809–13890) → `internal/graphview`
`bank_id` required (`ValueError`); `_authorize_bank_read(GET_GRAPH_DATA)`; `_require_bank_exists`; `store.graph_view(fact_type, search_query=q, document_id, chunk_id, tags, tags_match (default "all_strict"), tag_groups=scope, limit=1000)` returns `{units, total, links, entity_rows}` (SQL in `memories/pg/*graph*`, not read here); then `asyncio.to_thread(_assemble_graph_data, …)` — the pure assembler from part A §2.21 (fuzz target). The thread hop has no ordering effect.

#### `preview_prompt(operation, strategy)` (13907–13968) → `internal/prompts/preview`
No LLM, no writes. `retain` → `_resolve_retain_config(bank, ctx, strategy)` (part A 7700) else `resolve_full_config`; `reflect` additionally reads `get_bank_profile` and active directives (`list_directives(active_only=True, isolation_mode=True)`); `render_prompt_preview(operation, config, profile, directives)` (`engine/prompt_preview.py`, not read — prompt bytes in 09-prompts). Retain adds `strategy = strategy or config.retain_default_strategy`, `strategies = sorted(config.retain_strategies or {})`.
Byte-exact prompt rendering makes this a cheap golden test for the prompt port (no LLM needed).

#### `_chunk_index_per_fact(fact_counts, total)` (13969–13982) — pure
`[i for i,c in enumerate(counts) for _ in range(c)]`, pad with `None` to `total`, cut to `total`.

#### `extract_dry_run` (13984–14171) → `internal/retain/dryrun` — phase 2 (cheap retain-extraction gate)
- `_EXTRACTION_OVERRIDE_FIELDS` (13892): `retain_mission, retain_extraction_mode, retain_custom_instructions, retain_extract_causal_links, retain_optional_fact_dimensions, retain_chunk_size, entity_labels, entities_allow_free_form, llm_output_language`; unknown key → `ValueError(f"Unsupported extraction override '{key}'. Allowed: {sorted(...)}")` (Python list repr in message: `['a', 'b']`).
- `llm provider == "none"` → force `retain_extraction_mode="chunks"`.
- `validate_and_canonicalize_content` (attachments limits) → attachments require VLM (deferred: Go rejects content blocks with attachments, record deviation).
- `chunks` mode: `fact_extraction._extract_facts_chunks` (no LLM) → facts with `_iso_or_none` dates, `chunk_index` via `_chunk_index_per_fact`, chunks with `render_chunk_placeholders`.
- Otherwise **one real extraction** `fact_extraction.extract_facts_from_text(text, event_date, llm_config=retain_llm.with_config(config, bank, "retain"), vlm_config, config, context)` — same LLM calls as retain (prompt + response schema) → record/replay works unchanged. Returns `DryRunExtractionResult(facts, chunks, usage)`; no DB writes (but `llm_requests` trace rows may be written by the recorder if trace persistence is on — **unverified**).

### 2.7 Chunk 14173–15254: listing/read endpoints, reprocess, LLM trace and audit readers

| Lines | Method | Store call / SQL | Notes | Go package |
|---|---|---|---|---|
| 14173–14272 | `list_memory_units` | `store.list_memory_units(fact_type (str or list; [] = no filter), search_query, consolidation_state ∈ {failed,pending,done}, state ∈ {valid,invalidated}, document_id, entity_id, tags, tags_match (default `any`), tag_groups=scope, created_before (strict `<`), time_field/start_date (incl)/end_date (excl), limit=100, offset=0)` | `_require_bank_exists` first. SQL in `memories/pg/*` (not read here; owned by phase-1 API work) | `internal/memories` |
| 14274–14318 | `get_memory_unit` | `store.get_memory_unit(unit_id)` | UUID → `ValueError("Invalid memory_id: '…' is not a valid UUID")`; tag scope post-filter; no bank-exists check (None → 404) | `internal/memories` |
| 14320–14387 | `list_documents` | `validate_time_window(allowed=DOCUMENT_TIME_FIELDS)` then `store.list_documents_page(search_query, tags, tags_match (default **`any_strict`**), time_field, start/end, limit, offset)` | ordered `updated_at DESC` (docstring); result has `total_is_estimate` (search capped) | `internal/documents` |
| 14389–14508 | `get_observation_history` | `observation_head(unit_id)`; `SELECT content, changed_at FROM observation_history WHERE observation_id=$1 ORDER BY changed_at ASC, id ASC`; `source_fact_summaries(all ids)` | algorithm below | `internal/observations` |
| 14510–14581 | `get_chunk` | `parse_chunk_id` (format `bank_document_index`); store-owned branch (drop); `store.get_chunk_row(bank_id=parsed.bank or None, chunk_id)` | auth on the **row's** bank; returns `{chunk_id, document_id, bank_id, chunk_index, chunk_text, created_at (isoformat or "")}` | `internal/documents` |
| 14583–14602 | `get_document_history` | `document_history.list_document_events(backend, bank, doc, limit, offset)` | tag-scope gate only | `internal/documents/history` |
| 14604–14642 | `list_document_chunks` | `store.list_document_chunks(limit, offset)` ordered by chunk_index | | `internal/documents` |
| 14644–14728 | `reprocess_document` | `get_document` → `submit_async_retain` | algorithm below | `internal/documents` + `internal/operations/submit` |
| 14741–14777 | `_LLM_REQUEST_COLUMNS`, `_llm_request_entry`, `_llm_trace_retention_days` | | entry: timestamps isoformat, `input/output` parsed JSON or None, `llm_info/metadata` → `{}` when NULL; retention = `llm_trace_retention_days` iff `retention_sweep_interval_seconds>0 and llm_trace_enabled and days>0` else None | `internal/llmtrace` |
| 14786–14939 | `list_llm_requests` | dynamic WHERE (below) | Oracle → empty (drop) | `internal/llmtrace` |
| 14941–15066 | `llm_request_stats` | `date_trunc` buckets | **`datetime.now(UTC)` at 14961** | `internal/llmtrace` |
| 15068–15135 | `list_audit_logs` | `audit_log` | | `internal/audit` |
| 15137–15175 | `get_audit_log` | `SELECT … request, response, metadata FROM audit_log WHERE id AND bank_id` | invalid UUID → None (404), not 400 | `internal/audit` |
| 15177–15253 | `audit_log_stats` | `date_trunc('day')` | **`datetime.now(UTC)` at 15197** | `internal/audit` |

#### `get_observation_history` algorithm (14389–14508) — port exactly
1. UUID check; `_memory_in_tag_scope` (no validator → true); `head = observation_head(id)`; None → None (404); `head.fact_type != "observation"` → `[]`.
2. Rows ordered `changed_at ASC, id ASC`. Per row: `content` JSON (string → `json.loads`, empty → `{}`); entry = `{previous_text, previous_tags (list or []), previous_occurred_start, previous_occurred_end, previous_mentioned_at, changed_at: isoformat, new_source_memory_ids: [str]}` (key order as written).
3. `source_map` from `source_fact_summaries` over the union of current `head.source_memory_ids` and every entry's `new_source_memory_ids` (invalid UUID strings silently skipped): `{id, text, type, context or None}`.
4. Walk entries **newest → oldest** with `cumulative = list(head.source_memory_ids)`: entry's `source_facts = [{**source_map.get(sid, {id: sid, text: None, type: None, context: None}), "is_new": sid in entry.new_ids} for sid in cumulative]`; then `cumulative = [sid for sid in cumulative if sid not in entry.new_ids]`.
5. Reverse back to oldest-first and return.

#### `reprocess_document` (14644–14728)
`_require_writable`; `doc = get_document(...)`; missing doc or empty `original_text` → None. `content_dict = {"content", "document_id", "update_mode": "replace"}` then `.update(retain_params)` then re-force `content`, `document_id`, `update_mode="replace"`; a stored `event_date` string that is a placeholder date → `None`; merge `attachment_filenames` (store-owned only); `force_reextract=True`; `tags = doc.tags` if non-empty; `strategy = retain_params.get("strategy")`; `submit_async_retain(bank, [content_dict], strategy=…)` (part C §6.2). **Key order of `content_dict` is the retain_params order** — it ends up in the operation payload JSON; if the dump compares `async_operations.task_payload` as jsonb, order is irrelevant (jsonb normalizes key order).

#### `list_llm_requests` SQL (14786–14939)
WHERE starts `bank_id=$1`; then, in this order, equality on `status, operation, scope, provider, trace_id` (truthy values only), `call_type_clause(call_type)` (llm_trace module), `metadata->>'document_id' = $n`, `(metadata->'memory_ids' ? $n OR metadata->'source_memory_ids' ? $n)`, `started_at >= $n`, `started_at < $n`.
- Flat: `COUNT(*)`; rows `ORDER BY started_at DESC LIMIT/OFFSET` — **no tie-breaker** (equal `started_at` → unstable order).
- Grouped: `run_key = COALESCE(trace_id, 'single:' || id::text)`; count of groups; keys `ORDER BY MAX(started_at) DESC LIMIT/OFFSET`; rows of those keys `ORDER BY started_at DESC`.
- Prod relevance: only if `llm_trace_enabled` (the `llm_requests` table is written by the recorder; check familyclaw config — **unverified**).

#### Stats endpoints (14941–15066, 15177–15253)
- `llm_request_stats(period ∈ {1d, 7d (default, any other value), 30d}, split_by)`: `now = datetime.now(UTC)`; `1d` → `trunc="hour"`, `start = now.replace(minute=0, second=0, microsecond=0) - 23h`; `30d` → `now-30d`; else `now-7d` (`trunc="day"`). Query `SELECT date_trunc('<trunc>', started_at) AS bucket, status, <series> AS series, COUNT(*), COALESCE(SUM(input_tokens),0)… GROUP BY bucket, status, series ORDER BY bucket ASC`; `series = COALESCE(<split_by column>, 'unknown')` or `''`. `split_by` is interpolated into SQL (typed `LLMStatsSplit` literal at the API, so safe).
  Python folds rows into per-bucket dicts: `statuses[status] += count`; `series[s] = {calls += count, tokens += total_tokens + thoughts_tokens}`; token sums. `start.isoformat()` in the response.
- `audit_log_stats`: `trunc` always `day`; `1d` → `now-1d` (no rounding, unlike LLM stats); groups `bucket, action`.
- Determinism: (a) `start` depends on wall clock → inject clock; (b) **`date_trunc` on `timestamptz` truncates in the session `TimeZone`** — asyncpg and pgx both inherit the server default; Go must not set a different `TimeZone` on its connections; (c) the inner dict key order (`statuses`, `actions`, `series`) follows SQL row order within a bucket (ORDER BY bucket only) → JSON object key order is not deterministic; compare as maps.

### 2.8 Chunk 15255–16298: bank profile, existence, config, templates, list_banks, reflect LLM selection

| Lines | Method | Behaviour | Go package |
|---|---|---|---|
| 15255–15282 | `get_bank_profile` | read-only; `None` when missing (→404) | `internal/banks` |
| 15284–15315 | `ensure_bank_profile` | creates the bank if missing | `internal/banks` |
| 15325–15356 | `_get_bank_profile_authenticated` | `bank_utils.get_bank_profile_if_exists` (cached in `bank_info_cache`; `SELECT name, disposition, mission FROM banks WHERE bank_id=$1`, `retain/bank_utils.py:293`); then `_overlay_bank_config_disposition_mission(db_disp, mission, bank_config)` (part A §2.19) → `{bank_id, name, disposition, mission}`. Missing after ensure → `RuntimeError` | `internal/banks` |
| 15358–15374 | `_require_bank_exists` | cached existence → `OperationValidationError("Bank '<id>' not found", 404)` | `internal/banks` |
| 15376–15401 | `_raise_if_bank_deleted` | **uncached** `bank_utils.bank_exists`; probe errors swallowed; missing → invalidate cache + 404 | `internal/banks` |
| 15403–15519 | `_ensure_bank_exists(bank, ctx, conn=None)` | see below | `internal/banks` |
| 15521–15540 | `_ensure_bank_storage` | store hook; no-op on Postgres → drop | — |
| 15542–15582 | `_authorize_bank_config_read`, `_refuse_knowledge_bank_config` (400), `get_bank_config` | | `internal/banks/config` |
| 15584–15650 | `update_bank_config`, `reset_bank_config`, `_get_bank_config_authenticated` | `config_resolver.validate_bank_config_updates` → `_ensure_bank_exists` → `_persist_bank_config`; response `BankConfigState(config=resolved (uncached), overrides=raw stored overrides)` | `internal/banks/config` (config resolver owned by the config note) |
| 15652–15948 | `bank_template_import_authorization` (async ctx manager), `authorize_bank_template_import_write`, `_consume_preauthorized_*`, `_gate_mental_model_read`, `_record_mental_model_list_read`, `_record_mental_model_read`, `_get_bank_template_import_authorization_state` | validator pre-authorization bookkeeping keyed on `asyncio.current_task()` + contextvar. With no validator, everything reduces to `_validate_bank_config_updates` + `_ensure_bank_exists` (+ `_raise_if_mental_model_refresh_unavailable` when MM ids are given) | `internal/banks/templates` — keep only the non-validator path (~60 LOC) |
| 15950–16020 | `_update_bank_config_authenticated`, `_validate_bank_config_updates` | `memory_defense` → `parse_policy` (ValueError→400); for a **not-yet-existing** bank the default template's config updates are validated first and passed as `projected_bank_overrides` | `internal/banks/config` |
| 16022–16071 | `_apply_default_bank_template` | `HINDSIGHT_API_DEFAULT_BANK_TEMPLATE` manifest; errors logged, never raised; config updates then `apply_default_bank_template_resources` with tag scopes suspended (may create pinned mental models, directives) | `internal/banks/templates` — **unverified** whether prod sets the env var; if unset, no-op |
| 16073–16103 | `update_bank_disposition` | `_ensure_bank_exists`; `bank_utils.update_bank_disposition` (legacy column write) | `internal/banks` |
| 16105–16135 | `set_bank_mission` | `_ensure_bank_exists`; `bank_utils.set_bank_mission`; returns `{bank_id, mission}` | `internal/banks` |
| 16137–16230 | `list_banks` | below | `internal/banks` |
| 16232–16297 | `_mental_model_refresh_llm_config` (property), `_reflect_decision_model`, `_prune_reflect_evidence`, `_llm_for_reflect_operation` | LLM selection for reflect vs. MM refresh (below) | `internal/reflect` / `internal/llm/config` |

#### `_ensure_bank_exists` (15403–15519) — the lazy-create contract used by every write
1. `job_bank_bound(bank_id)` → `assert_job_bank_alive` (a job bound to a deleted bank must not resurrect it; see 07 for the job binding contextvar).
2. `bank_kind` (`knowledge` → `ValueError`, 400); exists → return False (storage ensure no-op).
3. `validate_new_bank_id` (`retain/bank_utils.py:358`): `id_problem(bank_id, "Bank id")` (part A model validators) → 400; leading `_` → 400 `"Bank id must not start with '_': that prefix is reserved"`.
4. validator `validate_create_bank` (drop).
5. Insert: `create_bank_row_on_conn` (`bank_utils.py:371`): refuse alias ids (409); **`internal_id = uuid.uuid4()`** (bank_utils.py:399); `INSERT INTO banks (bank_id, name, disposition, mission, internal_id) VALUES ($1, $1, $3::jsonb (json.dumps(DEFAULT_DISPOSITION)), '', $5) ON CONFLICT (bank_id) DO NOTHING RETURNING bank_id`; if inserted → `create_bank_vector_indexes` (3 partial HNSW indexes `idx_mu_emb_{worl,expr,obsv}_{internal_id hex[:16]}`, 03-schema-db §…). Without `conn`: own tx under `retry_with_backoff`, then `_apply_default_bank_template` if created. With `conn`: caller applies the template after commit.
- Concurrency: probe/validator/insert are not serialized; the unique constraint arbitrates; exactly one caller gets `created=True`.
- Determinism: `internal_id` is random → index names differ per run; dumps must normalise `internal_id` and `idx_mu_emb_*_<uid>` (03-schema-db already does the index rename). Go: `ids.New()` injectable.

#### `list_banks` (16137–16230)
`limit = max(limit,0)`, `offset = max(offset,0)`. Without a validator → `BankListScope()` default → third branch: `bank_utils.list_banks_page(limit, offset, search_query)` ("most recently written first" — SQL not read; **unverified** tie-break). Then `apply_sql_fact_counts(page)` (per-bank fact counts), `apply_store_fact_counts` (no-op on PG), batch `get_bank_configs`, `bank_aliases.primary_aliases` → `display_alias`, disposition/mission overlay per bank. Returns `{banks, total, limit, offset}`.

#### Reflect LLM selection (16232–16297)
- `_llm_for_reflect_operation(label)`: label ending in `refresh_mental_model` → `_mental_model_refresh_llm_config`, else `_reflect_llm_config`.
- `_mental_model_refresh_llm_config`: the override (`MENTAL_MODEL_REFRESH_LLM_*`) unless it is timeout-only and the reflect config was swapped after init → reflect config.
- `_reflect_decision_model()`: `_decision_engine_for("reflect")`, only providers in `SYSTEM_ONE_DECISION_MODEL_PROVIDERS` (typesafe, hindsight); else None (warning logged once). Prod: no decision model (OpenRouter only) → **None → classic agent loop**; the decision-model branch can be deferred.
- `_prune_reflect_evidence`: `model.rank(query, texts, prune=True, shortlist=25, min_keep=15)` → `score > 0.0`. Decision model only → defer.

### 2.9 Chunk 16299–17008: `reflect_async` (entry/orchestration; the agent loop itself is `engine/reflect/agent.py`, see 06 §6–7)

Signature knobs: `budget` (None → **LOW** for reflect, 16458), `context`, `max_tokens=4096`, `response_schema`, `tags/tags_match/tag_groups`, `apply_all_directives`, `exclude_mental_model_ids`, `fact_types`, `exclude_mental_models`, recall/observation/MM token overrides, `created_after/created_before`, `answer_as_document`, `_operation_label` ("reflect" or "…refresh_mental_model").

Ordered steps (each is a port requirement):
1. `query = sanitize_text(query) or ""`, `context = sanitize_text(context)`; both blank (`str.strip`) → `ValueError("Reflect requires a non-empty query.")` (16384).
2. `_reflect_llm_config is None` → `ValueError("Memory LLM API key not set. …")`; provider `none` → `LLMNotAvailableError(...)`.
3. Auth, cancel checkpoint, validator (drop), forced tag scope appended to `tag_groups`; `requested_tag_groups` kept (recall gets the *unresolved* groups, other tools the fuzzy-resolved ones — 16431–16432, 16639).
4. `reflect_id` (uuid4 + `time.time()`, logs only).
5. **`ensure_bank_profile`** (16443) — reflect on an unknown bank **creates it** (with default template). Must be ported; it is a DB-visible side effect.
6. `resolve_full_config`; `max_iterations = max(1, int(reflect_max_iterations (10) * {LOW:0.5, MID:1, HIGH:2}[budget]))` → LOW=5, MID=10, HIGH=20 (`int()` truncates); `max_context_tokens = reflect_max_context_tokens (100_000)`; `wall_timeout = reflect_wall_timeout (300 s)` (config.py:2404–2417).
7. Decision model: `use = config.mental_model_refresh_use_decision_model if is_refresh else config.reflect_use_decision_model`; `decision_model = _reflect_decision_model() if use else None` (prod: None).
8. `freshness = _reflect_freshness(bank)` (ME:17561 → `store.reflect_freshness`) → `pending_consolidation`, `last_memory_write_at`.
9. Tool callbacks (closures; each acquires its own pool connection only while doing DB work):
   - `search_mental_models_fn(q, max_results=5)`: embed `q` (`input_type="query"`) then `tool_search_mental_models(..., full_pages_max_tokens=effective_mm_search_max_tokens, tags, tags_match, tag_groups, exclude_ids, last_memory_write_at)`.
   - `read_mental_models_fn(page_ids, max_tokens)`: drops excluded ids, `tool_read_mental_models(conn, bank, wanted, max_tokens, tag_scope=forced_scope)`.
   - `search_observations_fn(q, max_tokens)`: `tool_search_observations(..., pending_consolidation, source_facts_max_tokens=reflect_source_facts_max_tokens (default -1 = disabled), include_entities, created_after/before)`.
   - `recall_fn(q, max_tokens, max_chunk_tokens)`: `tool_recall(..., tag_groups=requested_tag_groups, fact_types=recall_fact_types if fact_types given else None, include_chunks=effective_recall_include_chunks, include_documents=not is_refresh (knowledge banks → deferred, pass False), kb_images)`.
   - `expand_fn(memory_ids, depth)`: `tool_expand(conn, bank, ids, depth, tags…)`.
10. Option resolution `_reflect_option(override, key, shipped)`: caller value if not None, else `reflect_default_options[key]` if not None, else shipped — **`None`-only test**, `False`/`0` are honoured. Defaults: observations 5000 (agent.py:87), include_entities True, MM search 16000 (tools.py:41), MM read 6000 (agent.py:92). Recall: `recall_include_chunks` (True), forced False when `store_document_text` is false; `recall_max_tokens` 2048; `recall_chunks_max_tokens` 1000 (config.py:2438–2441) — caller override → bank config → default.
11. Tool enablement: `include_observations = fact_types is None or "observation" in fact_types`; `recall_fact_types = [ft for ft in (fact_types or ["world","experience"]) if ft in ("world","experience")]`; `include_recall = bool(recall_fact_types)`.
12. Directives: `list_directives(active_only=True, isolation_mode=False)` if `apply_all_directives`, else with `tags, tags_match, tag_groups, isolation_mode=True` (directive tag rules in 12-engine-c §5).
13. `has_mental_models = SELECT COUNT(*) FROM mental_models WHERE bank_id=$1 > 0` unless `exclude_mental_models`.
14. `reflect_llm = _llm_for_reflect_operation(label).with_config(config, bank_id, operation=label)`; `kb_images` (knowledge banks → 0 in Go).
15. `asyncio.timeout(wall_timeout)` around `run_reflect_agent(llm_config, bank_id, query, bank_profile=profile, 5 tool fns, context, max_iterations, max_tokens, response_schema, directives, has_mental_models, include_observations, include_recall, budget, max_context_tokens, llm_output_language, cancel_check, store_document_text, answer_as_document, tool_token_limits, evidence_is_sufficient_fn/prune_evidence_fn (decision model only), reflect_id, tz=bank_timezone(config))`. For refreshes, `excluding_permit_wait` excludes LLM-permit queueing time from the timeout. Timeout → `TimeoutError(f"Reflect operation timed out after {wall_timeout} seconds. Consider reducing the budget or simplifying the query.")`.
16. Post-processing (pure given `agent_result`; port exactly — it decides `based_on`):
   - `based_on` keys in this order: `world, experience, opinion, observation, mental-models, directives`.
   - Walk `tool_trace` in order. `recall`/`expand` → `returned_memories(tool, output)`; first-seen ids only; skip ids not in `used_memory_ids` **when that set is non-empty**; append to `based_on[fact_type]` if the key exists. `search_observations` → each `observations[]` item with an id, same dedupe (shared `seen_memory_ids` with memories), filtered by `used_observation_ids`; built as `MemoryFact.model_validate({"text": "", "fact_type": "observation", **obs_data})`.
   - Evidence hydration: `_evidence_as_stored` over all world/experience/opinion/observation facts (one `store.get_memories` read; §2.1) and replace in place by id.
   - Mental models: `read_contents` = id → content from every `read_mental_models` call; then walk trace: `get_mental_model` (found + model) and `search_mental_models` (each item) → first-seen, filtered by `used_mental_model_ids` when non-empty → `MemoryFact(id, text=f"{name}: {content}", fact_type="mental-models", context=f"{type or 'concept'} ({subtype or 'structural'})")`; for search hits `content = read_contents.get(id) or model.content or model.snippet or ""`.
   - `based_on["directives"]` = every **loaded** directive `{id, name, content}`; `directives_applied` = `agent_result.directives_applied` (what the agent reports).
   - `usage = TokenUsage(input, output, total, cached, thoughts)`; `tool_trace` (`duration_ms`, `started_at_ms` — wall-clock → nondeterministic, normalise in diffs), `llm_trace`.
   - Result `ReflectResult(text, document, based_on, structured_output, structured_output_error, usage, tool_trace, llm_trace, directives_applied)`.
- LLM calls: all inside `run_reflect_agent` (agent turns, optional structured-output extraction) plus embeddings for MM search and recall. No DB writes besides bank auto-create and `llm_requests` trace rows (recorder).
- Clock: `time.monotonic()` timeline (logs), `time.perf_counter()` (logs); `datetime.now(tz)` at `reflect/prompts.py:45` renders the current date into the reflect prompt (prompt bytes = replay key) → injected clock required; `reflect/agent.py:2609` `int(time.time()*1000)` feeds `started_at_ms` in traces.

## 3. Go package design and LOC (part B, in scope)

The engine methods here are thin orchestration over store helpers (`memories/pg/*.py`). Following 05, the SQL helpers go to `internal/store/pg` (one file per Python module: `documents.go`, `engine_curation.go`, `writes.go`, `counts.go`); the packages below hold the orchestration, transactions and post-commit enqueue order. Another note uses `internal/banktemplate`; this note says `internal/banks/templates` — planners should pick one.

| Go package | Contents (from part B) | Python exec lines (approx) | Go LOC est. |
|---|---|---|---|
| `internal/recall` | `Recall` ingress (validation, budget/flags, semaphore, conn-error retry, bank-deleted re-check) + `_search_with_retries` stages | ≈1,250 | counted in 05 (1,300) |
| `internal/documents` | get, delete cascade, update (retag/rescope), reprocess, list, chunks, chunk by id, history read | ≈420 | 900 |
| `internal/memories/curation` | delete one/bulk, `update_memory_unit` two-phase edit/invalidate/reason/revert | ≈520 | 1,000 |
| `internal/memories` | list/get memory unit (orchestration only) | ≈40 | 120 |
| `internal/banks` | delete/clear bank, typed clear, vector-index drop retry, profile get/ensure, existence guards, lazy create, disposition, mission, list_banks | ≈420 | 800 |
| `internal/banks/config` (+`templates`) | config get/update/reset, validation with projected default-template overrides, default template apply (non-validator path) | ≈150 | 350 |
| `internal/observations` | clear, clear-for-memory, retry-failed, scopes, strategy-preview glue, history assembly | ≈200 | 400 |
| `internal/graphview` | `get_graph_data` glue (assembler counted in part A) | ≈30 | 60 |
| `internal/prompts/preview` | preview orchestration (renderer counted with prompts, 09) | ≈30 | 80 |
| `internal/retain/dryrun` + `internal/retain/embedding` | dry run, chunk-index mapping, re-embed helper | ≈150 | 300 |
| `internal/llmtrace`, `internal/audit` | list/get/stats readers, dynamic WHERE, bucket folding | ≈280 | 500 |
| `internal/reflect` | `Reflect` orchestration: option resolution, tool closures, directives, MM count, timeout, `based_on` assembly, evidence hydration, LLM selection | ≈420 | 800 |
| tests | table tests, SQL integration, fuzz drivers for pure helpers | — | ≈2,500 |
| **Total (excluding the recall pipeline)** | | ≈2,700 | **≈5,300** (+2.5k tests) |

Dropped or deferred from part B: transfer submits and import bodies (≈300 exec lines, later), attachments (≈350, defer), knowledge-bank recall branch, decision-model dedup and decision-orchestrated reflect, validator pre-authorization (≈200), store-owned (`store_owned_for`) branches (≈60), Oracle branches, sync `recall`, `run_consolidation`.

## 4. Nondeterminism inventory (part B)

Clock (Python):
- 14961 `llm_request_stats` window start; 15197 `audit_log_stats` window start → inject `clock.Now()`.
- `_recall_scoring_now` ×4 per recall (10287, 10388, 10963, 11025) → Go: one `now` per request; the difference is far below 1e-9 in scores (recency is measured in days).
- `time.time()` 9996, 16437 (log ids) — no data effect. `perf_counter`/`monotonic` — logs and `tool_trace.duration_ms`/`started_at_ms` (response only) → normalise in diffs.
- Indirect: `reflect/prompts.py:45` `datetime.now(tz)` → reflect prompt bytes (minute precision) → must be the injected clock or replay keys miss. `DocumentEvent` timestamps in update/delete paths (document_history.py, not read).

Clock (Postgres `now()` via store helpers called from part B): `invalidated_memory_units.invalidated_at`, `updated_at` on reason update, revert and `set_memory_embedding` (`pg/writes.py`), plus whatever `apply_edit`, `update_document_tags`, `retag_document_memories`, `enqueue_*` write (not read). Not frozen by libfaketime on the Python process → label in dumps.

UUID / random: 8666, 9524 (later), 9996, 16437 (logs). Indirect: `banks.internal_id = uuid4()` (retain/bank_utils.py:399) reached from every lazy create here (`ensure_bank_profile` in reflect, config update, disposition, mission). No `random.*` in part B.

Concurrency in part B:
- recall: `gather(embed, temporal)` 10360; `create_task(documents)` 10037 (deferred); `create_task(_candidate_embeddings)` 10953 (dropped). The four arms run in `retrieve_all_fact_types_parallel` (05).
- `asyncio.to_thread(_assemble_graph_data)` 13890 — no ordering effect.
- `update_memory_unit` Phase 1 runs outside a transaction (entity find-or-create autocommits); Phase 2 re-reads and may re-embed if names changed concurrently.
- `delete_document` retried as a whole by `retry_with_backoff`; `delete_bank` vector-index drop retried 7× with max delay 10 s.
- Post-commit enqueue order (consolidation → MM refreshes → graph_maintenance → vector-index) is observable in `async_operations`.

Order-dependent spots in part B (12; port with stable order, or compare as sets):
- (a) recall arm concatenation in `request.fact_type` order before stable sorts; default fact types come from a frozenset (05);
- (b) prefer_observations / source facts: `obs_sources.items()` follows SQL return order when re-read (11418–11428);
- (c) recall `entities` map keyed by canonical name — last write wins on a name collision;
- (d) `delete_memory_units` per-bank list order = `locate_memories` SQL order (no ORDER BY); post-commit loops iterate Python sets (12543, 12556);
- (e) `document_source_units` ids without ORDER BY (feeds the sweep and enqueue);
- (f) `invalidate_memory` snapshots `unit_entities.entity_id` without ORDER BY → `invalidated_memory_units.entity_ids` array order;
- (g) `list_llm_requests` / `list_audit_logs` `ORDER BY started_at DESC` without a tie-breaker;
- (h) stats endpoints: per-bucket dict key order = SQL row order inside a bucket;
- (i) `get_observation_history`: `source_map` built from an unordered id set (only used as a map — safe);
- (j) reflect `based_on`: first-seen across the tool trace — deterministic given replayed LLM responses;
- (k) `update_document._retagged`: retag list, then carried label tags in `carried_label_tags` order;
- (l) `list_banks` page order from `list_banks_page` SQL (tie-break **unverified**).

## 5. Risks

1. **Store-helper SQL is outside memory_engine.py.** Part B depends on ~40 `store.*` methods (`memories/postgres.py` → `memories/pg/*.py`). Porting only ME would miss the SQL. Mitigation: plan `internal/store/pg` per Python module and compare statement by statement; this note cites the file for each call. (high)
2. **Cascade order and locking** in `delete_document`, `delete_bank`, `update_memory_unit`: bank `FOR NO KEY UPDATE` → document lock → stale-observation sweep → relink/prune enqueue → links delete → row delete → second sweep. Reordering risks deadlocks with consolidation (#4251, #5433) and changes which observations are invalidated. Mitigation: port the order literally; add a "delete vs consolidation" scenario to the TLA+ model (level 7). (high)
3. **Python-formatted strings reaching clients or the DB**: `RuntimeError(f"Failed to search memories ({type(e).__name__}): {e!r}")`, `Exception(f"Failed to delete agent data: {type(e).__name__}: {e}")`, ValueError messages with `repr()` (`{raw!r}`, `sorted(...)` list repr), `isoformat()` timestamps, `str(embedding_list)`. Mitigation: `pyfmt` helpers; compare error bodies by status and prefix; record deviations. (medium)
4. **Postgres `TimeZone` changes `date_trunc` buckets** in the stats endpoints. A Go pool that sets `TimeZone=UTC` while Python inherits the server default shifts buckets. Mitigation: never set TimeZone in the Go pool; startup check that `SHOW TimeZone` matches Python (extends 10 §15 item 7). (medium)
5. **`str.lower()` / `str.strip()` semantics** in entity-name normalisation and blank checks (`update_memory_unit`, reflect). Mitigation: `pyfmt.Lower`, `pyfmt.Strip` fuzzed against Python with ru/de/emoji corpora. (medium)
6. **Reflect creates banks**: `reflect_async` calls `ensure_bank_profile` (16443), so reflect on a new bank inserts a bank row, three HNSW indexes and applies the default template. Easy to miss in a "read" endpoint. Mitigation: system test + DB dump. (medium)
7. **Two-phase curation**: Phase 1 autocommits new entities before Phase 2; failure paths submit an orphan sweep. Wrapping both phases in one Go tx changes `entities` lifetimes and enqueue counts. Mitigation: port two-phase literally; inject a failure between phases in tests. (medium)
8. **Unstable SQL order** (§4 g, l) makes Python-vs-Python runs differ on equal timestamps. Mitigation: the harness compares those lists as multisets or after sorting by `(started_at, id)`; do not add an ORDER BY tie-breaker without a deviation entry. (low)
9. **`_recall_scoring_now` called four times**; Go computing once is a deliberate, benign deviation. Record it. (low)
10. **Attachment deferral**: `delete_document` and `delete_bank` still DELETE `attachments` rows; Go must keep those statements although attachment upload is deferred. (low)

## 6. Tests and gates

1. **Differential fuzz (level 4)** for pure logic reachable from part B: `_chunk_index_per_fact`; `update_memory_unit` input normalisation (entity cleaning, `_parse_edit_date` incl. placeholder years, `event_date` derivation); `update_document` partial-tag arithmetic, `retag` set comparison, `_retagged`; `get_observation_history` assembly (synthetic rows); reflect `_reflect_option`, `max_iterations` table, tool enablement from `fact_types`, `based_on` assembly from a recorded `agent_result`; stats bucket folding; the `list_llm_requests` WHERE builder (SQL text + params). Python side: `python -I` harness importing the engine module with stubs. Pass: 0 diffs over ≥100k cases.
2. **SQL integration, Go vs Python on the same seeded DB**: for every mutating method — `delete_document`, `update_document` (tags / add / remove / scopes), `delete_memory_unit(s)`, `update_memory_unit` (edit with/without entities, invalidate, reason, revert, edit+invalidate), `delete_bank` (whole; `fact_type` = world / experience / observation; `delete_bank_profile=False`), `clear_observations`, `clear_observations_for_memory`, `retry_failed_consolidation` — canonical dump of all tables (UUID→ordinal, `now()` columns → labels, `idx_mu_emb_*` and `internal_id` normalised) must be equal, and so must the list of `async_operations` rows created post-commit (type and order).
3. **Record/replay (level 5)**: reflect scenarios (budget low/mid/high, with/without directives, `fact_types` subsets, `response_schema`) — LLM request bodies byte-equal (current-time line frozen), `based_on` ids and order equal, `usage` equal. Recall: list + order exact, scores within 1e-9 (05 §11). `extract_dry_run`: facts and chunks equal. Curation edit/revert: embedding request text equal.
4. **Prompt golden test**: `preview_prompt` for retain (each strategy), reflect (with directives and profile) and consolidation, byte-equal with Python for a fixed bank config. Cheapest early gate for the prompt port.
5. **HTTP contract (levels 1–3)**: document / memory / bank / observation / llm-request / audit endpoints via SDK tests and `hindsight-system-tests`; status codes for every `ValueError` / `OperationValidationError` listed in §2 (400/404/409/422).
6. **Invariants (level 6)** after each mutating test: no observation whose `source_memory_ids` reference deleted or invalidated units; no `unit_entities` / `memory_links` row referencing an archived id; a deleted bank leaves no rows in bank-keyed tables and no `idx_mu_emb_*_<uid>` index.
7. **Production-mode concurrency**: `delete_document` racing a retain of the same document and a consolidation of the bank — completes within the retry budget, invariants hold.

## 7. Open questions

- Q1: Does familyclaw set `HINDSIGHT_API_DEFAULT_BANK_TEMPLATE`, `LLM_TRACE_*` (enabled / persisted), `LLM_TRACE_DELETE_WITH_DOCUMENT` or `MENTAL_MODEL_REFRESH_LLM_*`? Each switches part-B branches on (template apply on lazy create, `llm_requests` deletes, refresh LLM).
- Q2: Are there rows in `attachments`, `invalidated_memory_units`, `audit_log`, `llm_requests` on familyclaw? Decides whether these readers need corpus coverage in phase 1.
- Q3: Tie-break order of `list_banks_page` and `observation_scope_counts` (SQL not read here).
- Q4: Full `apply_edit` SQL (link pruning, `text_signals`) — read `memories/pg/writes.py` before planning phase 2/4.
- Q5: Keep per-stage `_recall_scoring_now` for byte-identical traces (`query_timestamp`), or compute once? Recommendation: once, with a deviation entry.
