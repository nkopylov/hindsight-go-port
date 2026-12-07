# 04 — Retain pipeline (engine/retain/**) → Go

Scope: `hindsight_api/engine/retain/**` (orchestrator, fact_extraction, fact_storage, chunk_storage, entity_labels, entity_processing, embedding_*, link_creation, fold, bank_utils, types, memory_budget, timing), plus retain-side helpers in `engine/` (entity resolution, causal/temporal/semantic links, chunk ids, token encoding). Entry (`retain_batch_async`, `_run_retain_execution`, splitter) is in note 10 §9; enqueue/fold-at-claim in notes 07 §3.7 and 12 §6.2. This note starts at `orchestrator.retain_batch`.
All paths relative to `reference/hindsight-api-slim/hindsight_api/`. "ORC" = `engine/retain/orchestrator.py`, "FX" = `engine/retain/fact_extraction.py`.

## 0. Summary
- Retain = `retain_batch` → (multi-doc groups) → append merge/CAS → stale check → **delta** (re-retain of a stored doc: positional chunk diff, only changed/new chunks re-extracted) **or streaming** (all chunks extracted concurrently, committed in consumer batches of ≤100 chunks) → per batch: Phase 1 entity resolution outside the txn, Phase 2 one txn (doc lock, chunks, facts, unit_entities, temporal + causal links, outbox) → post-commit entity stats flush → **final semantic ANN pass** (top-20, ≥0.7) → post-retain consolidation / graph-maintenance / vector-index tasks.
- LLM: one structured-output call per chunk (system prompt by mode + exact user-message template, §4.2); embeddings: one vector per fact over `fact (happened in Month YYYY) [sorted entities]`, request batching timing-dependent → replay must key per text.
- Chunking: 3000 **code points** (config.py:2050), recursive separators, JSON conversations re-serialized; tokenizer is **o200k_base via toktok** (config.py:1907), not cl100k.
- Entities: pg_trgm probe (≤200 candidates) + score `0.5·SequenceMatcher + 0.3·weighted cooccurrence + 0.2·recency`, accept ≥0.6 (identical trigram sets = 1.0); same-retain variants clustered at Jaccard 0.5 with a word-compatibility gate; stats flushed after commit.
- Biggest exactness hazards: consumer commits in **completion order**; temporal-neighbour SQL has no tiebreaker; PG `NOW()`; JSON-schema bytes; semantic **self-links** written by the final ANN pass (contradicts the brief's invariant).
- Go: 12 packages, ≈10.5k LOC (§12); ~1,000 Python lines (store-owned paths), Batch API, attachments, Oracle, "full" entity lookup dropped.

## 1. File inventory
| File (engine/…) | Lines | Role | Go |
|---|---|---|---|
| retain/orchestrator.py | 5056 | retain_batch, streaming producer/consumer, Phase 1/2, delta, append, final ANN | port ~45% (store-owned/session/body-accumulator ≈1,000 lines dropped; Oracle branches dropped) |
| retain/fact_extraction.py | 3990 | chunking, prompts, LLM call + lenient parse, dates, Batch API | port ~75%; Batch API (FX:3025–3615) deferred |
| retain/bank_utils.py | 1162 | bank CRUD/profile, per-bank vector index DDL | mostly note 01/03 scope; index DDL needed for exact-mode control |
| retain/types.py | 599 | RetainContent, ExtractedFact, ProcessedFact, ChunkMetadata, `embedding_to_pgvector` | port |
| retain/fact_storage.py | 575 | insert facts, document tracking/replace | port |
| retain/entity_labels.py | 395 | label groups → schema/prompt/lookup | port if `family` uses labels, else defer |
| retain/embedding_utils.py | 257 | truncate + embed + validate + reachability | port |
| retain/embedding_coalescer.py | 240 | merges concurrent embed requests | port (or replace by explicit batching — affects replay keys only, §5.2) |
| retain/fold.py | 228 | claim-time append folding (pure) | port + fuzz |
| retain/timing.py | 220 | timing/log buffer | trivial |
| retain/entity_processing.py | 213 | per-fact entity lists, name intake | port + fuzz |
| retain/memory_budget.py | 203 | producer/consumer byte budget | port (affects batch composition!) |
| retain/chunk_storage.py | 166 | chunks upsert, delta cascade | port |
| retain/link_creation.py | 114 | thin wrappers over store link fns | fold into links pkg |
| retain/embedding_processing.py | 81 | date/entity-augmented embedding text | port + fuzz |
| retain/attachment_store.py, attachment_content.py | 1068 | attachments | **deferred** (brief) |
| memories/pg/entity_resolver.py | 1693 | resolution, scoring, intrabatch clustering, stats flush | port ~70% (Oracle/“full” dropped) |
| memories/pg/links.py | 1150 | temporal/semantic/causal link SQL + numpy | port ~70% |
| memories/pg/writes.py | 653 | insert_facts_batch SQL | port (retain part ~250) |
| memories/pg/retain.py | 551 | document lock/upsert/delete, chunk SQL | port |
| graph_maintenance.py + memories/pg/graph.py (relink) | 344 + ~400 | relink queue + pass | port (note 07 owns the task) |
| token_encoding.py / chunk_ids.py / trigram.py / causal_links.py / prompt_utils.py | 207/116/52/70/76 | tokenizer, chunk ids, pg_trgm, causal constants, prompt escaping | port + fuzz |


## 2. Data flow: POST → rows written

Upstream of this note (note 10 §9, note 12 §6.2, note 07 §3.7): HTTP → `retain_batch_async` (sync) or `submit_async_retain` (async child ops, one per ≤`retain_batch_tokens`=10,000-token pack) → worker claim (+ append fold) → `_run_retain_execution` (sub-batch splitter, sub-batch 1 barrier, concurrency `retain_subbatch_concurrency`=1) → `_retain_batch_async_internal` → `_retain_batch_with_append_retry` (≤3 retries of `ConcurrentAppendConflict`) → **`orchestrator.retain_batch` (ORC:1631)**.

### 2.1 `retain_batch` (ORC:1631–2289), Postgres store, step by step
1. `get_memories().assert_writable(bank)` (no-op for PG) and `assert_job_bank_alive_on_pool` (bank deleted mid-job → stop) (ORC:1693–1699).
2. `embedding_utils.ensure_embeddings_reachable(embeddings_model)` — free unless the last embedding call failed (probe), ORC:1702.
3. `start_time = time.time()` (wall clock, compared to `documents.updated_at` in step 9) — **clock injection point**.
4. `contents = _build_contents(contents_dicts, document_tags, bank_timezone(config))` (ORC:4920, §2.3).
5. **Multi-document fan-out** (ORC:1726–1844): only when no batch `document_id` and (`>1` distinct truthy per-item doc ids, or some items have an id and some don't). Groups keyed by `item.document_id or str(uuid.uuid4())` (**each id-less item gets a fresh random doc id**), dict insertion order = first appearance. Each group recursively calls `retain_batch(document_id=doc_key, is_first_batch=<same>)` under `asyncio.Semaphore(8)` (`_GROUP_CONCURRENCY`, hard-coded) via `asyncio.gather`; results merged **in group order** (not completion order). Note: `document_body_hash` is NOT forwarded to groups (ORC:1788–1828; `full_document_body` and `chunk_index_offset` are). **Order-dependent**: groups run concurrently → entity-resolution/link interleavings differ; exact mode must force sequential groups.
6. Memory Defense (extension; Go: keep only the hook point, deferred) ORC:1851–1932.
7. **Effective document id** (ORC:1937–1961): batch `document_id` → the single distinct per-item id → `async_operations.result_metadata.document_ids[0]` of this `operation_id` (retry recovery) → `str(uuid.uuid4())`. Then `_persist_operation_document_id` (ORC:150) set-appends it into the op metadata (errors swallowed).
   ⇒ **Every retain creates a `documents` row**, even without a caller document id (random UUID). Replay harness must map these UUIDs to ordinals.
8. **Append** (ORC:1976–2083): `update_mode` = first truthy item `update_mode`. `is_append = update_mode=="append" and is_first_batch`. Reads base (`read_document_base` → `original_text`, `content_hash`). If stored text exists, prepend a synthetic item `{**first_item, content: existing_text}` (minus `attachment_filenames`). If >1 items: `merge_json_array_parts` (all parts JSON arrays of objects → one `json.dumps(merged, ensure_ascii=False)`), else when not a slice (`full_document_body is None`) and items differ only in content → `join_document_parts` (`"\n".join`). Merged → single item. For an oversized slice, `assert_append_extends_stored_body` (ORC:296) guards monotonicity. Details §9.
9. `force_reextract` = any item flag (set by `reprocess_document`), disables delta and recovery gate.
10. **Stale-request check** (ORC:2097–2125): `documents.updated_at > start_time` → append: raise `ConcurrentAppendConflict` (retried by caller ≤3x); else return empty result with `processed_content_tokens=0` (no writes). Clock-sensitive; under frozen clocks `updated_at == start_time` is possible → `>` keeps it.
11. **Delta retain** (ORC:2164–2201): `if not force_reextract and attempts_delta_retain(provider, bank, is_first_batch)` → `_try_delta_retain(...)` (ORC:4077, §9.3); non-None result → record event and return.
12. **Streaming path** (ORC:2207–2289): chunk every content via `fact_extraction.iter_chunks(content, retain_chunk_size, structured_chunk_size, max_attachments_per_chunk)` into `all_pre_chunks` + `chunk_to_content`; clear `content.content`; `_streaming_retain_batch(...)` (ORC:2727, §2.4); `_record_retain_event` (document history: kind REPROCESS/APPEND/RETAIN, facts_added=Σ ids, facts_removed=swept facts, observation sample).

### 2.2 Phase 2 write (`_insert_facts_and_links`, ORC:891–994), inside one transaction
`insert_facts_batch` → remap placeholders (`str(i)` → real unit UUID, ORC:793) → `reassert_entities_batch` (lock/re-create resolved entity rows, #2662) → `link_units_to_entities_batch(unit_id, entity_id, fact_date)` → `create_temporal_links_batch` → semantic links (skipped in streaming: deferred to final ANN pass) → `create_causal_links_batch` → `_map_results_to_contents` → `outbox_callback(conn)` (webhook outbox row, same txn). Entity links are NOT written to `memory_links` (derived on demand from unit_entities by /graph).

Phase 1 (`_pre_resolve_phase1`, ORC:706–790) runs **before** the write txn, without holding a connection across scoring: entity resolution with placeholder unit ids `str(i)`; `user_entities_per_content = {idx: UserEntities(content.entities, content.resolve_entities)}`; semantic ANN skipped in streaming (`skip_semantic_ann=True`).

`_build_retain_params` (ORC:669): `merged_tags = sorted(set(document_tags) ∪ item tags)`; `retain_params` = first item minus `{content, document_id, update_mode, tags, force_reextract}`, dropping `None` values except `event_date` (None kept = "undated"); `event_date` → `isoformat()`. Stored on `documents.retain_params` (JSON) — Go must produce byte-equivalent JSONB (key set equal; JSONB normalizes order).

### 2.3 `_build_contents` (ORC:4920–4955)
Per item: `tags = sorted(set(item.tags + document_tags))`. `event_date`: key present and `None` → `None` ("undated"); truthy → `parse_datetime_flexible(v, bank_tz)` (ORC:471: `fromisoformat(v.replace("Z","+00:00"))`, naive → `replace(tzinfo=bank_tz)`, year-1/9999 placeholder → ValueError); else **`datetime.now(bank_tz)`** (clock). `event_date_defaulted = key absent or (value not None and falsy)` (e.g. `""`). `context` default `""`, `metadata` `{}`, `entities` `[]`, `resolve_entities` True, `observation_scopes` passthrough. Go: Python `fromisoformat` (3.11+ accepts most ISO 8601) — differential-fuzz the parser.

### 2.4 `_streaming_retain_batch` (ORC:2727–4021) — the only non-delta write path
Setup (before any LLM call):
1. `combined_content = full_document_body` (oversized slice) else `"\n".join(item.content)`; then `content` popped from dicts.
2. `new_content_hash = document_body_hash` or `sha256(utf8(_sanitize_text(combined_content) or "")).hexdigest()` (ORC:2824–2830).
3. **Recovery probe** (not when `force_reextract`): `recovery_chunk_hashes(document_id, content_hash)` — the set of `chunks.content_hash` of the document **iff** `documents.content_hash == new_content_hash` (SQL in §7). Non-empty → `is_recovery=True`; chunks whose hash is in the set are skipped by the producer. Exceptions swallowed.
4. `prior_dates` (ORC:2868–2870, 2679–2724): only if `is_first_batch and not is_recovery and any(event_date_defaulted)`. For each stored chunk hash → min `mentioned_at` of its experience/world facts; `fallback = max(by_hash.values())` iff stored `documents.content_hash == new_content_hash`, else None. A chunk whose hash is known gets `event_date = first_retained.astimezone(event_date.tzinfo)` (keeps re-extraction from re-dating old facts to "now").
5. `retain_params, merged_tags = _build_retain_params(contents_dicts, document_tags)`.
6. `_store_document_bodies(...)` — **no-op on Postgres** (store-owned document store only; ORC:2397). `body_accum` path only for store-owned. ⇒ Go ignores `DocumentBodyAccumulator`, `flush_document_bodies`, `retain_session`, `_streaming_store_owned_retain`, `_delta_store_owned_write` (ORC:1007–1438, 2397–2676): ~1,000 Python lines dropped.
7. `facts_already_committed` (ORC:3790–3821): only when `operation_id and chunk_index_offset == 0`: read `async_operations.result_metadata`; true iff `effective_doc_id in facts_committed_document_ids`, or legacy `facts_committed` with ≤1 doc ids. True → skip producer/consumer, load `document_unit_ids` from DB, go straight to the final ANN pass.

**Producer** (`_llm_producer`, ORC:3058–3177): for each pre-chunk `i` in order: neighbour context (only if `retain_chunk_context_tokens > 0`, and only from the same content item): `before = previous chunk text`, `after = next chunk text` (trimmed later by the prompt builder); skip if `compute_chunk_hash(chunk) in existing_chunk_hashes`; in recovery accumulate `count_tokens(chunk)+count_tokens(context)`; spawn `asyncio.create_task(_extract_one(...))` — **all chunks at once**, bounded only by the LLM semaphore inside fact_extraction / llm_wrapper. `_extract_one` builds a one-chunk `RetainContent` (copying context/event_date/metadata/entities/tags/scopes from the source item), runs `_extract_and_embed([content], ..., CoalescingEmbedder)` (§4, §5), reserves `estimate_chunk_bytes` in `RetainMemoryBudget(retain_memory_budget_mb)` and `chunk_queue.put((global_idx, content, extracted, processed, chunk_meta, usage))`. `gather(tasks)`; the first exception goes to `producer_error` (remaining tasks cancelled in finally); then `put(None)`.

**Consumer** (`_db_consumer`, ORC:3182–3272): pulls items **in completion order**; flushes a batch when `len(batch) >= retain_chunk_batch_size`, or memory budget says flush, or producer is blocked on budget (`PRODUCER_WAITING`). On sentinel, flushes the remainder with `is_last=True`. If `pipeline_aborted or producer_error` → discard (no commit after any failed chunk; #5589).

**`_process_db_batch`** (ORC:3274–3773):
- Per item, in batch (= completion) order: `doc_chunk_index = global_idx + chunk_index_offset` → set on every fact (`fact.chunk_index` if not None) and every chunk meta; `content_index = position in batch`; causal `target_fact_index += fact_index_offset` (facts before it in this batch). Usage summed.
- `had_extracted_facts = bool(batch_extracted) or any(cm.fact_count)`. If none: first batch still does doc tracking in its own txn (`lock_document_for_write` → append CAS → `upsert_document_metadata` (recovery) or `handle_document_tracking`), then returns.
- Otherwise `_run_mini_batch_db_work` (under `db_semaphore` = engine `_put_semaphore` if set): `entity_resolver.discard_pending_stats()`; **Phase 1** `_pre_resolve_phase1(skip_semantic_ann=True)`; **Phase 2** one transaction: `lock_document_for_write` (upsert-and-lock, returns existing hash or `'__pending__'`); first batch: `_assert_append_base_unchanged` then `upsert_document_metadata` (recovery) / `handle_document_tracking` (delete old + insert doc; `document_cleared=True`); later batches: `existing_hash != new_content_hash` → append: raise `ConcurrentAppendConflict`; replace: `pipeline_aborted=True`, return (txn commits nothing else). If not cleared: `load_existing_chunks(chunk_indices)` and drop chunks whose stored hash equals ours (`_drop_committed_chunks`, ORC:830 — renumbers facts, un-queues entity mention counts, remaps causal) (#6337). `store_chunks_batch` → set `processed_fact.document_id`, `chunk_id = chunk_id_map[fact.chunk_index]` → `_insert_facts_and_links(skip_semantic_links=True, outbox_callback if is_last)`. After commit: `entity_resolver.flush_pending_stats()` (separate connection; cooccurrence/mention stats, best-effort), collect unit ids.
- After pipeline: re-raise `producer_error[0]`; if no batch did doc tracking and not aborted → `lock_pending_document` + `upsert_document_metadata`/`handle_document_tracking` in its own txn; outbox fallback in its own txn if not fired; `_persist_facts_committed_checkpoint(op, doc, n_units)` (ORC:111).
- **Final semantic ANN pass** (`_run_final_semantic_ann`, ORC:2300–2389): if units and not aborted: load `(id, embedding, fact_type)` for all unit ids; in chunks of 1000 seeds, up to 4 parallel (`_ANN_PARALLELISM`), `compute_semantic_links_ann(top_k=20, threshold=semantic_link_min_similarity)` + `insert_links`. Best-effort (exceptions logged). Runs **after** the facts are committed, outside the write txn — this is the "background link building" of the brief (it is awaited inside the retain call, not a separate task; see §8).
- `_record_retain_document_outcome` (metric only).
- Result: **all unit ids are attributed to content 0** (`[all_unit_ids] + [[]…]`, ORC:4002) in the streaming path; per-content mapping only exists inside a consumer batch. `processed_content_tokens` = recovery-extracted tokens if `is_recovery` else None.

### 2.5 `_extract_and_embed` (ORC:1440–1505)
`fact_extraction.extract_facts_from_contents(contents, llm_config, config, pool, operation_id, schema)` → if `fact_type_override` set every `fact.fact_type` → (fact_filter extension; Go: none) → `augment_texts_with_dates(facts, format_date_fn)` → `generate_embeddings_batch(embedder, texts)` → `_process_extracted_facts` (ORC:1582): `ProcessedFact.from_extracted_fact(f, emb)` may return None (degenerate fact) → survivors kept in lockstep; causal relations remapped by `_remap_causal_relations` (ORC:1550: relation to dropped/out-of-range target removed, others renumbered). Pure → fuzz.

## 3. Chunking and tokenization

### 3.1 Tokenizer (`engine/token_encoding.py`)
- Library **toktok** (Rust ext), not tiktoken. Encoding = `HINDSIGHT_API_TOKENIZER_ENCODING`, **default `o200k_base`** (`config.py:1907`), ids claimed byte-identical to tiktoken. Note 12 §6.2 says "tiktoken cl100k (unverified)" — **corrected: o200k_base**.
- `count_tokens(text)`: exact count; lone surrogates count as U+FFFD (toktok ≥0.5.0). No special-token handling (`<|endoftext|>` is plain text).
- `truncate_to_tokens(text, n)`: cut on a **character** boundary, dropping a partial character (may be one token under budget). Negative n → 0.
- Go: `github.com/pkoukk/tiktoken-go` (or `tiktoken-go/tokenizer`) with o200k_base, `disallowed_special` disabled (encode_ordinary). Truncation must reproduce toktok's "drop partial char" rule — implement as: encode, take first n tokens, decode bytes, strip a trailing incomplete UTF-8 sequence. **Differential-fuzz both** (counts drive the sub-batch splitter, fold plan, chunk context trimming).

### 3.2 Defaults (config.py:2049–2103)
`retain_chunk_size=3000` chars; `retain_structured_chunk_size` (None → = chunk size); `retain_max_attachments_per_chunk=8`; `retain_chunk_batch_size=100` chunks per consumer batch; `retain_chunk_context_tokens=0` (neighbour context off by default); `retain_memory_budget_mb=128`; `retain_batch_tokens=10000`; `retain_max_completion_tokens=64000`; `retain_extract_causal_links=True`; `retain_extraction_mode="concise"`; `semantic_link_min_similarity=0.7` (1568); `store_document_text=True`; `llm_max_concurrent=32`; `retain_max_concurrent=4` (`_put_semaphore` = db_semaphore); `retain_subbatch_concurrency=1`; `retain_entity_lookup="trigram"`, `retain_entity_resolution_batch_size=100`, `..._max_candidates=200`; `entity_trgm_similarity_threshold=0.3`, `entity_intrabatch_merge_similarity=0.5`, `entity_merge_min_similarity=0.3`.

### 3.3 `iter_chunks(text, max_chars, structured_chunk_size, max_attachments_per_chunk)` (FX:783–848) — exact
All lengths are Python `len()` = **code points** (Go: `utf8.RuneCountInString`; never bytes).
1. If `max_attachments_per_chunk is not None` and text contains an attachment placeholder → `_iter_image_aware_chunks` (attachments deferred; Go may treat as plain text only if attachments are rejected at ingress — record as deviation).
2. `len(text) <= max_chars` → yield text unchanged (**not stripped**).
3. `structured_limit = structured_chunk_size or max_chars`.
4. `parsed = sanitize_value(json.loads(text))` (errors → None). Python `json.loads` accepts `NaN`, `Infinity`, `-Infinity`, big ints, duplicate keys (last wins), and any top-level value.
5. list of dicts → `_iter_conversation_chunks` (FX:897): `current_size=2`; per turn `turn_json=json.dumps(turn, ensure_ascii=False)`; if `len(turn_json) > structured_limit` → flush, then `_iter_recursive_splits(turn_json, min(structured_limit,max_chars))` fragments; else flush when `current_size + len+1 > max_chars and current_chunk`; append. Flush emits `json.dumps(current_chunk, ensure_ascii=False)`. If nothing emitted (empty list) → `json.dumps(turns)` = `"[]"`. **Re-serialization**: separators `", "`/`": "`, floats via Python `repr` (`1e5`→`100000.0`, `1E400`→`Infinity`), non-ASCII kept, `\u` escapes for control chars, key order as parsed, duplicate keys collapsed. ⇒ Go needs a `pyjson` package (ordered map decode + Python-compatible encoder). Highest-risk pure function of retain.
6. dict → whole if `len(text) <= structured_limit` else recursive split.
7. `_looks_like_jsonl` (≥2 non-blank lines, each a JSON object; lines split on `\n`, trailing `\r` removed, blank = `isspace()`) → `_iter_jsonl_chunks` (FX:1001): pack lines joined by `"\n"`, `size += len(line)+1`, flush when `size + line_size > max_chars and chunk`; line `> structured_limit` → flush + recursive split within `min(structured_limit, max_chars)`.
8. else `_iter_recursive_splits(text, max_chars, SEPARATORS)` with `SEPARATORS = ["\n\n", "\n", ". ", "! ", "? ", "; ", ", ", " ", ""]` (FX:575).

`_iter_recursive_splits` (FX:616–679), faithful re-implementation of langchain `RecursiveCharacterTextSplitter(chunk_overlap=0, keep_separator=True, strip_whitespace=True)`:
- separator = first in list present in text (`""` if none); `remaining = list after it`.
- `_iter_separator_splits`: pieces cut **before** each separator occurrence (separator kept at the start of the next piece); empty pieces dropped; `""` → per character.
- Greedy: piece with `len < max_chars` (**strict**) → flush if `buffered_len + len(piece) > max_chars`, then buffer. Piece `>= max_chars` → flush, then recurse with `remaining` (or yield whole if no separators left). Flush = `"".join(buf).strip()`, emitted only if non-empty. Python `str.strip()` strips Unicode whitespace (`str.isspace`: includes `\x1c-\x1f`, `\x85`, `\xa0`, U+2000–200A, U+2028/2029, U+3000…) — Go `strings.TrimSpace` differs (no `\x1c-\x1f`); write `pyStrip`.
- Note: a piece exactly `max_chars` long goes to the recurse branch (equality). Overlap of non-overlapping `re.finditer` for multi-char separators (`". "`) must be reproduced (Go `strings.Index` loop advancing past match is equivalent).

Invariant (documented, #2301): `chunk_text(c) == [c]` for every emitted chunk (idempotency) — property test in Go and fuzz against Python.

`chunk_text = list(iter_chunks(...))` — the delta path uses this eager form; must be identical.

### 3.4 Chunk hash and id
- `compute_chunk_hash(t) = sha256(t.encode("utf-8")).hexdigest()` (`chunk_storage.py:17`). Python `.encode()` raises on lone surrogates — inputs are sanitized first (`sanitize_value`).
- `build_chunk_id(bank, doc, idx) = f"{esc(bank)}_{esc(doc)}_{idx}"`, `esc`: `~`→`~7E`, `_`→`~5F` (`engine/chunk_ids.py`). Pure → fuzz.
- `content_hash` of the document = `sha256(utf8(_sanitize_text(body) or ""))` (ORC:2827); `_sanitize_text = llm_wrapper.sanitize_llm_output` (note 08 §2.3).

### 3.5 Output-overflow split (`_split_chunk_for_output_retry`, FX:335–381)
Used when extraction hits `OutputTooLongError`. `stripped = chunk.strip()`; `len ≤ 500` → None. JSON list ≥2 → halves `json.dumps(parsed[:mid])`, `json.dumps(parsed[mid:])` — **`ensure_ascii=True` (default) here**, unlike the chunker; one-turn list → split `content` at `len//2`. Plain text: `mid=len//2`, `search_range=int(len*0.2)`, first of `[". ", "! ", "? ", "\n\n"]` found by `rfind(ending, mid-range, mid+range)` → split after it; else mid. Both halves stripped; reject empty/identical.

## 4. Fact extraction (LLM)

### 4.1 Call tree and fan-out
`extract_facts_from_contents(contents, llm, config)` (FX:3677):
- `retain_extraction_mode == "chunks"` → `_extract_facts_chunks` (FX:3617): **no LLM**; one fact per chunk, `fact_text = describe_placeholders(chunk)`, `fact_type="world"`, entities only from the caller. Also forced when the LLM provider is `none` (note 10 §9.4).
- `retain_batch_enabled` → provider Batch API path (`extract_facts_from_contents_batch_api`, FX:3025–3615, ~590 lines). **Default False; production does not use it → defer** (record as deviation).
- Else `ExtractionPrompt = _build_extraction_prompt_and_schema(config)` once, then `asyncio.gather(extract_facts_from_text(item) for item in contents, return_exceptions=True)`; first exception (in content order) re-raised.
- `extract_facts_from_text` (FX:2793): optional `llm_config.route_for(metadata)` (multi-LLM chain metadata routing; note 08), `chunk_text(text)`, neighbours `_chunk_neighbours(retain_chunk_context_tokens, chunks, before, after)`, `gather(_extract_facts_with_auto_split(chunk_i))`. Any failed chunk → raise (all quota → `ProviderRateLimitResetError(max retry_at)`; any content-policy → `ProviderContentPolicyError`; any 401/403 → `ProviderAuthError`; else `RuntimeError("Fact extraction failed: …")`). Returns `(facts, [(chunk_text, n_facts)], usage)`.
- In the **streaming path** each producer task passes exactly one pre-chunk, so `chunk_text` returns it unchanged (idempotency) and the prompt always says `Chunk: 1/1`. In delta, each delta content is one chunk too → `1/1`. A multi-chunk `i/N` only appears for direct `extract_facts_from_text` callers (dry-run / prompt-preview endpoints).
- `_extract_facts_with_auto_split` (FX:2654): on `OutputTooLongError` split via `_split_chunk_for_output_retry` (§3.5) and recurse on both halves in parallel (same `chunk_index`, `total_chunks`, neighbours); facts concatenated first-half-then-second, all attributed to the one chunk. Too small → RuntimeError. Quirk: causal indices of the second half are relative to that half but later treated as relative to the whole chunk's fact list (`_convert_causal_relations` with `len(chunk_facts)`).
- Concurrency: unbounded `create_task` per chunk; the only bound is the LLM wrapper semaphore (`llm_max_concurrent`=32, note 08 §2.2). LLM call **order is nondeterministic**; record/replay must key by request hash, not sequence.

### 4.2 Request shape (one call per chunk, `_extract_facts_from_chunk` FX:2149–2651)
`llm_config.call(messages=[{"role":"system","content":system_prompt},{"role":"user","content":user_message}] (+ re-ask turns), response_format=<pydantic response model>, scope="retain_extract_facts", temperature=config.llm_temperature_retain, strict_schema=config.llm_strict_schema_retain, max_completion_tokens=retain_max_completion_tokens (64000), initial_backoff/max_backoff (retain_* else llm_*), skip_validation=True, prompt_cache=PromptCachePrefix(system_prompt, schema), accept_reply=_has_fact_envelope)`. The JSON schema on the wire is generated from the Pydantic model by `structured_output.py` (note 08 §8 — must be byte-equal for replay keys).

**System prompt** (`_build_extraction_prompt_and_schema`, FX:1605–1756) — bank-agnostic (mission lives in the user message):
1. Template by mode: `custom` with instructions → `CUSTOM_FACT_EXTRACTION_PROMPT` (instructions `escape_for_prompt`-ed: lone braces doubled); `verbose` → `VERBOSE_…`; `verbatim` → `VERBATIM_…`; else `CONCISE_…` (default; also custom without instructions). `.format(language_section=default_language_section(_DEFAULT_LANGUAGE_RULE, llm_output_language), retain_mission_section="", custom_instructions=…)`.
2. Schema: verbatim → `VerbatimFactExtractionResponse`; causal on (default) → prompt `+ CAUSAL_RELATIONSHIPS_SECTION`, `FactExtractionResponse` / `…Verbose`; off → `…NoCausal`.
3. `llm_supports_string_pattern` → ISO `pattern` on timestamp fields (`create_model(...IsoTimestamps)`).
4. `retain_optional_fact_dimensions` → `_null_instead_of_na(prompt) + OPTIONAL_DIMENSIONS_SECTION` and optional-dims model.
5. `+ _build_labels_prompt_section(entity_labels, entities_allow_free_form)`; `+ output_language_directive(llm_output_language)`.
6. Entity labels configured → dynamic `LabelsFact(base, labels: LabelsModel[, entities])` with `required = base_required + ["labels"]`, `LabelsResponse(facts=list[LabelsFact])`.
Go: prompts copied byte-for-byte into shared files; the model variants become hand-written JSON-schema builders that must reproduce Pydantic's output (property order, titles, `$defs`, `anyOf` for Optional, descriptions). Golden-test every combination (mode × causal × pattern × optional dims × labels config) against Python output.

**User message** (`_build_user_message`, FX:1918–2024), exact:
```
{mission_preamble}Extract facts from the following chunk.

Chunk: {i+1}/{N}
Event Date: {event_date_str}
Context: {sanitized_context}{metadata_section}{narrator_section}{attachment_section}{before_section}

Content:
{sanitized_chunk}{after_section}{reminder_section}{reminders_section}
```
- `mission_preamble`: `""` or `"═"*74 + "\nFOCUS — What to retain for this bank (takes priority over the general guidelines)\n" + "═"*74 + "\n\n{retain_mission}\n\n"` (FX:1825).
- `event_date_str = f"{d.strftime('%A, %B %d, %Y')} ({d.isoformat()})"` or `"Unknown"`. English day/month names; `isoformat` prints microseconds only if non-zero; offset `+HH:MM`. Go helper `pyfmt.Isoformat`.
- `Context: none` when context empty; `metadata_section = "\nMetadata:\n" + "\n".join(f"  {k}: {v}")` (dict order = request JSON order; non-string `v` prints as Python `str()` — `True`, `None`, `{'a': 1}` → golden/fuzz).
- `narrator_section` only with `agent_name` (never set by retain).
- `attachment_section` only with placeholders (deferred).
- neighbour sections: `"\n\n" + _NEIGHBOUR_BEFORE_HEADER + "\n<<<\n" + sanitize(before) + "\n>>>"`, same for after; `_NEIGHBOUR_REMINDER` appended if either is present. `_neighbour_context(limit, before, after)` (FX:1893): before = tail with ≤`limit` tokens computed as `before[len(truncate_to_tokens(before, total-limit).text):]`; after = `truncate_to_tokens(after, limit).text`. Code-point slicing after a token truncation → Go must slice by runes.
- `reminders_section`: `"\n\nWrite each fact in the language the Content above is written in."` when no output language; plus `_CUSTOM_INSTRUCTIONS_REMINDER` in custom mode.

**Retry loop** (FX:2236–2651): `outer_attempts = (retain_llm_max_retries ?? llm_max_retries) + 1`. Reply coerced by `_coerce_fact_response` (dict with list `facts`, or bare list of dicts → wrapped). No envelope → re-ask with `_ENVELOPE_CORRECTION` via `reask_messages(messages, refused_reply, hint)`. Malformed facts and `len(kept) < 0.8*len(raw)` → re-ask with `_shape_repair_message(sorted drifted keys, expected keys)`. All unusable on the last attempt → RuntimeError. `BadRequestError` with token-limit keywords → ValueError; others re-raised. Re-asks are deterministic given the same replies, so replay still works.

### 4.3 Reply → `Fact` (lenient parse, FX:2332–2543), per raw fact index `i`
- `get_value(k)`: value truthy, not `""/[]/{}`, and `str(value).upper() != "N/A"`.
- `what` ← `what` | `factual_core` | `text`; missing (mode ≠ verbatim) → skip; counted malformed only if none of the three keys is present.
- `fact_type`: `"assistant"` → `experience`; `"world"` → world; else `fact_kind == "assistant"` → experience, else world.
- `fact_kind` ∈ {conversation, event, other} else conversation.
- Text (non-verbatim): `" | ".join([what, "When: "+when?, "Where: "+where?, "Involving: "+who?, why?])` (f-strings use Python `str()` for non-string values; a non-string `what`/`why` makes `join` raise → caught → malformed). Verbatim: `""`, backfilled by `_collapse_to_verbatim`.
- `fact_kind == "event"` only: `occurred_start = get_value(...)` or `_infer_temporal_date(combined_text, event_date)` (FX:99: English regexes on the lower-cased text, first match in dict order: last night/yesterday −1, today/this morning/afternoon/evening/tonight 0, tomorrow +1, last week −7, this week 0, next week +7, last month −30, this month 0, next month +30 → midnight of `event_date+offset` `.isoformat()`); `occurred_end = get_value or occurred_start`. Non-event facts never get occurred dates.
- Entities: `_coerce_entity_strings` (FX:142: dict→`text`, str kept, int/float (not bool) → `str(x)` (Python float repr), others dropped); entity-labels post-processing (§6.3); `entities_allow_free_form=False` without labels → `[]`.
- Causal (if enabled): each dict with non-None `target_index`, `relation_type` and `0 <= target_index < i` → `CausalRelation` (pydantic lax validation; `relation_type` must equal `"caused_by"`). `i` counts skipped/malformed entries too.
- `mentioned_at = event_date.isoformat()` or None; `from_attachments` ints only.
- `Fact(...)` validators: `_sanitize_text(fact)`; entity names sanitized, blanks dropped.

### 4.4 Post-processing in `extract_facts_from_contents` (FX:3771–3837)
Per content and chunk: `ChunkMetadata(chunk_text, fact_count, content_index, chunk_index=global)`; facts sliced by `fact_count`; `ExtractedFact(fact_text, fact_type, entities, occurred_start/end = _parse_datetime(s, content_tz), causal_relations = _convert_causal_relations(rels, group_start_idx, len(chunk_facts)), content_index, chunk_index, attachment_ids, context, mentioned_at = content.event_date, metadata, tags, observation_scopes)`. `_parse_datetime` (FX:3875) = `dateutil.parser.isoparse`; placeholder year 1/9999 → None; naive → content tz (event_date's tz, else bank tz).
Then: verbatim collapse; `_add_temporal_offsets` (FX:3931): fact `i` (position in this call's list) gets `+timedelta(seconds=i*0.01)` on occurred_start/end/mentioned_at (timedelta rounds float seconds to µs, half-even; `i*0.01` float error e.g. `0.07000000000000001` → 70000 µs). **In streaming each call is one chunk, so offsets restart at 0 for every chunk.** Then `_inject_label_tags`, `_apply_default_observation_scopes` (None → `config.default_observation_scopes`).

`dateutil.isoparse` ≠ `datetime.fromisoformat`: accepts `2024`, `2024-05`, `20240501T1200`, `24:00`, comma fractions — Go needs an isoparse port (fuzz).


## 5. Embeddings

### 5.1 Text that gets embedded (`embedding_processing.augment_texts_with_dates`, embedding_processing.py)
Per extracted fact (after `fact_type_override`, before degenerate filtering):
- `d = occurred_start or mentioned_at`; `format_date_fn = format_readable_date = dt.strftime("%B %Y")` (English month, e.g. `June 2024`; wired at ME:7121/8362).
- `d` set: if `occurred_end` and `occurred_end != occurred_start` → `f"{fact_text} (happened from {fmt(d)} to {fmt(end)})"` (note: `d` may be `mentioned_at` when only `occurred_end` exists — reproduce), else `f"{fact_text} (happened in {fmt(d)})"`. Else plain `fact_text`.
- Entities non-empty → `f"{text} [{', '.join(sorted(set(entities)))}]"` — Python `sorted` on str = code-point order (Go `sort.Strings` on UTF-8 bytes gives the same order for valid UTF-8).
- The stored `memory_units.text` is the raw `fact_text`; only the embedding input is augmented.
- Pure → fuzz (`AugmentText(fact, fmt)`).

### 5.2 Call path
`generate_embeddings_batch(CoalescingEmbedder, texts)` → `embed_documents_async` (embedding_coalescer.py:134). The coalescer (one per retain call, `MAX_CONCURRENT_REQUESTS=4` slots, `max_batch_size = backend.batch_size * max(1, backend.max_concurrent_requests // 4)`, fallback 64; OpenAI batch size 100, config.py:1485) **merges concurrent per-chunk requests**: after a slot frees it does one `asyncio.sleep(0)`, then takes whole waiters FIFO while `budget + len(texts) <= max_batch_size`. ⇒ **The composition of embedding HTTP requests depends on scheduling.** The delta path passes the raw backend (no coalescer) — one request per delta batch.
`embedding_utils.generate_embeddings_batch` (embedding_utils.py:129): truncate each text to `embeddings_max_input_tokens` (default 8192, config.py:1898) using the backend's own tokenizer encoding if declared (`truncate_many_to_tokens`), minus prefix tokens; `encode_documents(texts)` (provider splits into `batch_size` requests itself, note 08 §9); validate count 1:1, dimension == backend.dimension, all finite; on transient errors marks the backend "down" (process-global WeakSet) so the next retain's `ensure_embeddings_reachable` probes with `["ping"]` first.

**Record/replay consequence**: key embeddings **per text** (model + input_type + text → vector), not per HTTP request; the proxy must split a batched request into per-text lookups and reassemble. Otherwise Python-vs-Go (or Python-vs-Python) runs diverge on request batching even with identical texts.

### 5.3 Storage form
`ProcessedFact.embedding = array("f", values)` (float32). SQL literal via `embedding_to_pgvector` (types.py:80): narrow to float32 once, render `"[" + ",".join("%.9g") + "]"` (C printf `%.9g`); non-finite → Python `repr` path (would fail in pgvector). Go: `strconv.FormatFloat(float64(float32(x)), 'g', 9, 64)` should match C `%.9g` (same trailing-zero stripping and exponent switch) — **unverified, add to the fuzz list**; the literal text does not matter if Go sends the pgvector binary format (pgvector-go), since PG stores float32 either way and the parse of a 9-significant-digit decimal round-trips float32 exactly. Gate = stored vectors byte-equal (`embedding::text` equal in the dump).

## 6. Entities (resolution, labels)

### 6.1 Per-fact entity list (`entity_processing._prepare_facts_for_entity_processing`, entity_processing.py:~95–140)
- `fact_dates[i] = occurred_start if not None else mentioned_at`.
- Per fact: LLM entities `{"text": name, "type": "CONCEPT", "resolve": True}` in reply order; then caller entities of `content_index` (`UserEntities.entities`, `resolve = content.resolve_entities`): appended if `text.lower()` unseen, else the existing entry's `resolve &= user_resolve` (caller wins on literalness, #3479).
- PG intake `_prepare_entities_for_resolution` (pg/links.py:239–362): `_normalize_entity_name` = `re.sub(r"\s+", " ", name).strip()` (Python `\s` = Unicode whitespace incl. `\x1c-\x1f`, `\x85`, NBSP — Go `unicode.IsSpace` differs on `\x1c-\x1f`; fuzz); drop empty; drop `len > 512` **code points** (`_MAX_ENTITY_NAME_CHARS`); per-fact dedup on `normalized.lower()` keeping first spelling, `resolve` AND-ed. Flatten in fact order → `entities_data[k] = {text, type, resolve, nearby_entities: <this fact's list>, event_date: fact_date}`; `entity_to_unit[k] = (placeholder_unit_id, local_idx, fact_date)`.
- Python `str.lower()` is full Unicode lowercasing (`İ` → `i̇`, 2 code points); Go `strings.ToLower` maps `İ` → `i̇` too (special case) but differs on some final-sigma/titlecase cases — differential-fuzz `lower()` usage. PG `LOWER()` differs from both (comment at entity_resolver.py:1456–1464) — the code compensates by letting SQL do lowering in the fallback SELECT.

### 6.2 Resolver (`memories/pg/entity_resolver.py`, `EntityResolver`)
Defaults: `retain_entity_lookup="trigram"` (config.py:2104), name batch 100 (2105), max candidates 200 (2109), `pg_trgm.similarity_threshold` 0.3 set at pool connect (config.py:2338), intrabatch merge 0.5 (2345), merge floor 0.3 (2356).

`resolve_entities_batch` → `_resolve_entities_batch_impl` (ER:691):
1. All mentions `resolve=False` → skip probes; straight to find-or-create.
2. Lazily check `pg_trgm` installed (once per resolver instance); absent → permanently switch to `"full"` (loads every bank entity + every cooccurrence; substring match in Python). Go: require pg_trgm (it is in the schema), drop "full" — record deviation.
3. **Trigram probe** (ER:830–968): `entity_texts = list(set(texts))` (**set order = hash-randomized**; only affects batching of probe queries, results are grouped by `query_text`, so harmless). Label texts (§6.3) → exact `LOWER(canonical_name)=LOWER(q)` join; others → per batch of 100:
   ```sql
   SELECT c.id, c.canonical_name, c.metadata, c.last_seen, c.mention_count, q.query_text
   FROM unnest($2::text[]) AS q(query_text)
   CROSS JOIN LATERAL (SELECT e.id, e.canonical_name, e.metadata, e.last_seen, e.mention_count
     FROM entities e WHERE e.bank_id=$1 AND e.entity_kind != 'label'
       AND LOWER(e.canonical_name) % LOWER(q.query_text)
     ORDER BY similarity(LOWER(e.canonical_name), LOWER(q.query_text)) DESC, e.id LIMIT $3) c
   ```
   Then cooccurrences for all candidate ids: `SELECT entity_id_1, entity_id_2 FROM entity_cooccurrences WHERE entity_id_1 = ANY($1) OR entity_id_2 = ANY($1)`; `_build_cooccurrence_index` → `by_entity[id] = {lower names of named partners}`, `degree_by_name[name] = |all partners|`.
4. **Scoring** `_resolve_from_candidates` (ER:1169–1509), per mention in flat order:
   - `resolve=False` or no candidates → `entities_to_create`.
   - Label mention → exact case-insensitive match among candidates (first in candidate order) else create.
   - Else for each candidate (skip label rows): `tsim = Jaccard(trigram_set(mention.lower()), trigram_set(canonical))` (engine/trigram.py; pg_trgm semantics: words = `[^\W_]+` on lowercased text, pad `"  w "`, 3-grams). `tsim < 0.3` → skip. `_tokens_are_compatible` (ER:122) fails → skip. `tsim >= 1.0` → score 1.0. Else `score = 0.5*SequenceMatcher(None, m, c).ratio() + 0.3*Σ_{n ∈ nearby∩co(c)} 1/sqrt(max(degree(n),1)) / |nearby| + 0.2*max(0, 1-days/7)` (days = |event_date − last_seen| in days, only if < 7; naive datetimes treated as UTC). `nearby` = lower names of the fact's other entities (`e["text"] != entity_text`, case-sensitive compare). Best = first strictly greater score (candidate order = SQL order: similarity DESC, id).
   - Accept iff `round(best, 6) >= 0.6` → reuse id, queue stat; else create.
   - `await asyncio.sleep(0)` every 256 candidates (no semantic effect).
   - **`difflib.SequenceMatcher.ratio()` must be ported exactly** (Ratcliff/Obershelp with autojunk heuristic: for b ≥ 200 chars, elements appearing > 1% are junk — names are < 512 chars, so autojunk can trigger). Differential-fuzz.
   - `_tokens_are_compatible(a, b)`: numbers via `\d+(?:\.\d+)*` (Python `\d` = any Unicode Nd!) normalized (strip leading zeros, drop all-zero 2nd part); both have numbers the other lacks → False; words `TRGM_WORD.findall(lower)`; both < 2 words → True; every word of the shorter list must `_tokens_match` some word of the longer: equal, prefix either way, or `SequenceMatcher.ratio() >= 0.6`.
5. **Create path** (ER:1394–1496): `_intrabatch_canonical_map` over non-label, resolvable new names (≤ 250 distinct lower names else skipped with warning): `_find_intrabatch_similar_pairs` (prefix-filter Jaccard join, threshold 0.5, deterministic output in input order) filtered by `_tokens_are_compatible`, union-find `_cluster_new_entity_names` (canonical = most mentions, then shortest original, then lexicographic). Group by `canonical.lower()`, earliest event_date per group; sort groups by lower key; `bulk_insert_entities`:
   ```sql
   INSERT INTO entities (bank_id, canonical_name, first_seen, last_seen, mention_count, entity_kind)
   SELECT $1, name, COALESCE(event_date, now()), COALESCE(event_date, now()), 0, kind
   FROM unnest($2::text[], $3::timestamptz[], $4::text[]) AS t(name, event_date, kind)
   ORDER BY LOWER(name)
   ON CONFLICT (bank_id, LOWER(canonical_name)) DO NOTHING
   RETURNING id, LOWER(canonical_name) AS name_lower
   ```
   Conflicting names → `fetch_missing_entity_ids` (`JOIN unnest(names) ON LOWER(e.canonical_name)=LOWER(n)`), keyed by both PG-lower and Python-lower of input. Any mention still unresolved → RuntimeError. `now()` = clock (txn start).
6. Stats are **not** written in the txn: `_pending_stats[task_id]` (one per mention) and `_pending_cooccurrences` are flushed after commit by `flush_pending_stats` (ER:545):
   ```sql
   UPDATE entities SET mention_count = mention_count + $2, last_seen = GREATEST(last_seen, $3) WHERE id = $1::uuid   -- executemany, sorted by id
   INSERT INTO entity_cooccurrences (entity_id_1, entity_id_2, cooccurrence_count, last_cooccurred) VALUES ($1,$2,$3,$4)
   ON CONFLICT (entity_id_1, entity_id_2) DO UPDATE SET cooccurrence_count = …+EXCLUDED…, last_cooccurred = GREATEST(…)  -- sorted
   ```
   `last_cooccurred` = max fact event_date of the pair's units, else `datetime.now(UTC)` (clock). Keyed by `id(asyncio.current_task())` — Go: pass an explicit per-retain accumulator instead.
7. Phase 2 (in the write txn): `reassert_entities_batch` (dedup by id, sorted):
   ```sql
   WITH locked AS (SELECT id FROM entities WHERE id = ANY($2::uuid[]) ORDER BY id FOR KEY SHARE)
   INSERT INTO entities (id, bank_id, canonical_name, entity_kind)
   SELECT … FROM unnest($2::uuid[], $3::text[], $4::text[]) … WHERE t.entity_id NOT IN (SELECT id FROM locked) ON CONFLICT DO NOTHING
   ```
   then `link_units_to_entities_batch`: pairs sorted by `(unit_id, entity_id)` (string order of UUID text) → `INSERT INTO unit_entities (unit_id, entity_id) SELECT … unnest … ON CONFLICT DO NOTHING`; cooccurrence pairs = all unordered pairs of distinct entity ids per unit, canonical `(min, max)` by **string** comparison of UUIDs (matches PG uuid ordering for lowercase hex), event_date = first non-None fact_date of the unit.

### 6.3 Entity labels (`engine/retain/entity_labels.py`, FX:2439–2490)
Bank config `entity_labels` (groups: enum / text / multi-text / map) → extra `labels` object in the extraction schema (`build_labels_model`, dynamic Pydantic) + prompt section (`_build_labels_prompt_section`, FX:1427). Post-parse: for each group, value(s) → `"{key}:{value.strip()}"`; enum values must be in `build_labels_lookup` (lower-cased `key:value`), text groups accept any; dedup case-insensitively; `entities_allow_free_form=False` → keep only label entities (or none without labels). `_inject_label_tags` copies label entities into tags (`label_tag_keys`). Label entities: `entity_kind='label'`, exact-match only, never fuzzy-merged, never in intrabatch clustering. **Port scope:** needed only if `family` uses entity_labels (open question); otherwise defer with config rejecting non-empty values.

## 7. Storage SQL (documents, chunks, memory_units, unit_entities)
All in `engine/memories/pg/retain.py`, `pg/writes.py`, `db/ops_postgresql.py` (ops), called from `fact_storage.py` / `chunk_storage.py`. Every statement runs inside the Phase-2 transaction unless noted.

### 7.1 Document row
- **Lock / upsert-and-lock** (`lock_document_for_write`):
  `INSERT INTO documents (id, bank_id, original_text, content_hash) VALUES ($1,$2,'','__pending__') ON CONFLICT (id, bank_id) DO UPDATE SET content_hash = documents.content_hash RETURNING content_hash` → existing hash or `'__pending__'` (new). Serializes concurrent writers of one document (row lock until commit). `'__absent__'` is the append-CAS sentinel for "no stored doc" (§9.2).
- **Full replace** (`fact_storage.handle_document_tracking`, fact_storage.py:~230–320), first batch only, when not recovery:
  1. `existing_unit_ids` of the document → `delete_stale_observations_for_memories` (observations derived from them; consolidation's tables — note 06) → `enqueue_relink_victims` (units in other docs with temporal/semantic links **to** doomed units → `graph_maintenance_queue` at commit, `add_before_commit` hook, sorted) → `enqueue_entity_prune_candidates`.
  2. `delete_document_for_replace`: `ops.delete_unit_links` (links of outgoing units, locked in order) → `DELETE FROM memory_units WHERE document_id=$1 AND bank_id=$2` → `DELETE FROM documents … RETURNING created_at` (preserved).
  3. `upsert_document_row`: `INSERT INTO documents (id, bank_id, original_text, content_hash, retain_params, tags, created_at, updated_at) VALUES (…, COALESCE($7, NOW()), NOW()) ON CONFLICT (id, bank_id) DO UPDATE SET original_text, content_hash, retain_params, tags, updated_at = NOW()`. `original_text = combined_content` or NULL when `store_document_text=false`; `retain_params = json.dumps(params) if params else NULL` (text cast to jsonb); `tags = merged_tags`.
- **Recovery** (`upsert_document_metadata`): same upsert without deleting facts.
- `NOW()` = txn start time → frozen clock must also be applied to Postgres (`SET`-able? no) — **harness must normalize `created_at/updated_at` relative to txn order, or Go must pass explicit timestamps**. Recommendation: Go passes `$now` from its injected clock everywhere Python uses `NOW()`; the dump normalizer maps all timestamps within a run to ordinals anyway (note 14).

### 7.2 Chunks (`chunk_storage.store_chunks_batch` → `bulk_upsert_chunks`)
`chunk_id = make_chunk_id(bank, doc, chunk_index)` (§3.4). One statement:
`INSERT INTO chunks (chunk_id, document_id, bank_id, chunk_index, chunk_text, content_hash) SELECT * FROM unnest(…) ON CONFLICT (chunk_id) DO UPDATE SET chunk_text=EXCLUDED.chunk_text, chunk_index=EXCLUDED.chunk_index, content_hash=EXCLUDED.content_hash WHERE chunks.bank_id = EXCLUDED.bank_id RETURNING chunk_id` — returned count < sent → `ChunkIdOwnedByAnotherBank`. `chunk_text=''` when `store_document_text=false`; `content_hash = sha256(utf8(chunk))`.
`load_existing_chunks(doc, indices)`: `SELECT chunk_index, content_hash … WHERE document_id AND bank_id [AND chunk_index = ANY($3)] ORDER BY chunk_index`.
`recovery_chunk_hashes(doc, hash)`: chunk hashes of the doc only if `documents.content_hash = $hash`.
Delta delete (`delete_chunks_cascade`, chunk_storage.py:60–100): observations sweep → prune candidates → relink victims → `get_memories().delete_chunks` (memory_units by chunk_id, links, chunks; ordered locks).

### 7.3 Facts (`fact_storage.insert_facts_batch` → `pg/writes.py`)
One `INSERT INTO memory_units (bank_id, text, embedding, event_date, occurred_start, occurred_end, mentioned_at, context, fact_type, metadata, chunk_id, document_id, tags, observation_scopes, text_signals, attachment_ids[, search_vector]) SELECT … FROM unnest(15 arrays) RETURNING id` — **RETURNING order = input order** (relied upon to map ids to facts; PG guarantees it for `INSERT … SELECT unnest` in practice, not by spec). Field derivation:
- `text = fact_text` (raw; not the augmented embedding text), `embedding = '[%.9g,…]'::vector` (§5.3).
- `event_date = occurred_start or mentioned_at`; `occurred_*`, `mentioned_at` as parsed (+ i·10 ms offsets, §4.4).
- `context` = content context; `metadata` = content metadata JSON (`json.dumps`, then `::jsonb`); `tags` from a JSON array → `text[]`; `observation_scopes` JSONB (default from config).
- `text_signals` = `" ".join(extracted entity names (ProcessedFact.entities, not resolved canonical names) + [occurred_start.strftime("%B %d %Y").lstrip("0").replace(" 0", " ")] + [same for occurred_end iff != start])` or NULL if empty (pg/writes.py:100–114; e.g. `June 5 2024`, English month names, C-locale strftime).
- `search_vector` (native backend, inline): `to_tsvector('<lang>'::regconfig, COALESCE(text,'') || ' ' || COALESCE(context,'') || ' ' || COALESCE(text_signals,''))` (db/ops_postgresql.py:100–105) — computed by PG, so Go only needs the identical expression.
- `id` = `gen_random_uuid()` default → random; harness maps to ordinals by `(document, chunk_index, position)`.
- `created_at` default `now()` → all rows of one txn share a timestamp; any `ORDER BY created_at` reads (`document_unit_ids`) tie → nondeterministic order (§10).

### 7.4 unit_entities / entities / cooccurrences
See §6.2 items 5–7. Rows: `unit_entities(unit_id, entity_id)`; `entities` insert with `mention_count=0` then post-commit increments; `entity_cooccurrences(entity_id_1 < entity_id_2)`.

### 7.5 Outbox, op metadata
- `outbox_callback(conn)` (webhook `retain.completed` delivery row) in the last batch's txn, or a separate fallback txn (ORC:3755–3787); note 07.
- `async_operations.result_metadata`: `document_ids` set-append (ORC:150) and `facts_committed_document_ids` checkpoint (ORC:111) — separate statements on the pool, best-effort.

## 8. Links (temporal, semantic, entity, causal) and background link building
Link tuple = `(from_unit_id, to_unit_id, link_type, weight, entity_id|None)`. Table `memory_links` (schema: CHECK `link_type ∈ {temporal, semantic, entity, causes, caused_by, enables, prevents}`, CHECK `weight ∈ [0,1]`, UNIQUE `(from, to, type, COALESCE(entity_id, nil-uuid))`; **no CHECK against self-links**, note 03 SQL dump:750–759, 1476).

### 8.1 Insert (`_bulk_insert_links`, pg/links.py:169 → `ops.bulk_insert_links`, ops_postgresql.py:362–428)
Sort by `_lock_order_key` = `(min(from,to), max(from,to), type, entity or nil)` (string compare), then per chunk of 5000: a CTE locks referenced `memory_units` `FOR KEY SHARE ORDER BY id`, `INSERT … SELECT FROM unnest(…) WHERE both endpoints are in the locked set ON CONFLICT (from, to, type, COALESCE(entity_id, nil)) DO NOTHING`. Links to units deleted concurrently are silently dropped. No self-link filter here.

### 8.2 Temporal (`create_temporal_links_batch_per_fact`, pg/links.py:446–545), in the Phase-2 txn
- `fetch_unit_dates(unit_ids)` → `{id: (event_date, fact_type)}`; units with NULL event_date skipped.
- **DB neighbours** (`fetch_temporal_neighbors`, ops_postgresql.py:1010–1065), batches of 500 sources: per source, LATERAL union of ≤20 same-fact_type units with `event_date <= src` (`ORDER BY event_date DESC LIMIT 20`) and ≤20 with `event_date > src` (`ASC LIMIT 20`), `id != src`, then `ROW_NUMBER() OVER (PARTITION BY src ORDER BY time_diff_hours) <= 20`. **No time-window filter** — a neighbour years away still links with weight 0.3. The new units of this batch are visible (same txn), so they are candidates too. Weight `max(0.3, 1 − h/24)`, `h = ABS(EXTRACT(EPOCH …))/3600.0` (numeric → Python float). Direction: new unit → neighbour only.
- **Within batch** (`_within_batch_temporal_links`, pg/links.py:~85–146): per fact_type, stable sort by event_date, each unit links to its next ≤20 successors while `h <= 24` (break otherwise), **both directions**, same weight formula.
- `_cap_links_per_unit` (pg/links.py:55): group by `from` (dict insertion order), stable sort by weight DESC, keep 20. Duplicates (DB + within-batch for the same pair) survive the cap and are removed by ON CONFLICT.
- **Determinism hazards**: (a) `ORDER BY event_date … LIMIT 20` and `ROW_NUMBER … ORDER BY time_diff_hours` have **no tiebreaker**; ties are common because many facts share `mentioned_at` (offsets restart per chunk, §4.4) — the chosen set depends on heap/index order. (b) cap tie-break on weight (all ≥16.8 h gaps clamp to 0.3) depends on row order from (a). Go exact mode: add `, id` tiebreakers in Go **and** in a patched Python reference run, or accept set-difference on temporal links at weight 0.3 (record as deviation; recall impact small since temporal arm uses weight).
- Invariant from the brief (weight ∈ [0.3, 1]) holds: `1 − h/24 ≤ 1` since `h ≥ 0`; floor 0.3.

### 8.3 Semantic
- **Streaming path** (the normal one): Phase 2 skips semantic links; **final ANN pass** after all batches commit (`_run_final_semantic_ann`, ORC:2300–2389): `unit_embeddings(unit_ids)` (`SELECT id::text, embedding::text, fact_type … ORDER BY id`), keep input unit order, chunks of `_ANN_CHUNK_SIZE`=1000 seeds, `_ANN_PARALLELISM`=4 concurrent, each on its own connection: `compute_semantic_links_ann(top_k=20, threshold=semantic_link_min_similarity=0.7 (config.py:1568))` then `insert_links` (autocommit, outside any retain txn).
- `_ann_rows_pg` (pg/links.py:662–750): one txn per call: `SET LOCAL` HNSW/iterative-scan GUCs, `CREATE TEMP TABLE _ann_seeds (unit_id, fact_type, emb_text) ON COMMIT DROP`, COPY seeds, then per `fact_type in set(fact_types)`:
  ```sql
  WITH seeds AS MATERIALIZED (SELECT unit_id, emb_text::vector AS emb FROM _ann_seeds WHERE fact_type = $2)
  SELECT s.unit_id AS from_id, n.id::text AS to_id, n.similarity
  FROM seeds s CROSS JOIN LATERAL (
    SELECT mu.id, 1 - (mu.embedding <=> s.emb) AS similarity FROM memory_units mu
    WHERE mu.bank_id = $1 AND mu.fact_type = $2 AND mu.embedding IS NOT NULL
    ORDER BY mu.embedding <=> s.emb LIMIT $3) n
  ```
  Python: `sim = clamp(sim, 0, 1)`, keep `sim >= threshold`. Direction: seed → neighbour; reverse edges only arise when the neighbour is itself a seed.
- **Self-links (CONFIRMED by reading, not by DB query)**: in the final pass the seeds are already committed, so each seed's nearest neighbour is itself (distance 0, sim 1.0 ≥ 0.7) and nothing filters `from == to` (no `id != seed` predicate, no Python filter, no CHECK). Every streaming-retained unit with a non-null embedding gets a `semantic` self-link (unless HNSW approximate search misses it). This **contradicts the brief's "no self-links" invariant** for semantic links. Verify on the real DB: `SELECT link_type, count(*) FROM memory_links WHERE from_unit_id = to_unit_id GROUP BY 1`. Go must reproduce (exact mode) and the invariant must be scoped to non-semantic types, or the bug fixed on both sides as a recorded deviation. The self-link also consumes 1 of the 20 neighbour slots.
- **Delta path**: Phase 1 runs `compute_semantic_links_ann(top_k=50)` with placeholder seeds before insert (no self-match possible), remapped to real ids in Phase 2; plus `compute_semantic_links_within_batch` (pg/links.py:752–852): float32 normalize (norms accumulated in float64), blocked matmul, invalid rows/columns `-inf`, diagonal `-inf` (no self-links), `>= threshold`, top-k by `argpartition` + `argsort` (**not stable**: equal similarities → order arbitrary but set is what matters unless more than top_k tie), clip [0,1]. Go: float32 dot products in a different summation order than BLAS SGEMM → similarities differ in the last ulp → threshold/top-k boundary flips are possible. Mitigation: compute in float64 in Go and in the harness compare link sets with a tolerance band around 0.7 (record deviation), or use exact `<=>` in SQL instead.
- pgvector `<=>` on HNSW is approximate (`ef_search`, iterative scan) — exact mode requires small banks without HNSW (brief) — but per-bank partial HNSW indexes are created by `bank_utils.create_bank_vector_indexes` once a bank grows (vector-index maintenance task after retain, ME:7660). Exact mode must disable that maintenance or set the threshold above the corpus size.

### 8.4 Causal (`_write_causal_links_batch`, pg/links.py:979–1045), Phase-2 txn
For fact i with relations: only `relation_type ∈ CANONICAL_CAUSAL_LINK_TYPES` (= `caused_by`), `0 <= target < len(unit_ids)`, `from != to` → `(unit[i], unit[target], 'caused_by', 1.0, None)`. Target indices were made batch-global by `fact_index_offset` (§2.4) — so a relation can only point to an earlier fact of the same chunk (extraction rule `target < i`), modulo the output-split quirk (§4.1).

### 8.5 Entity links
Not written by retain (ORC:914–916, 974–976): the entity graph is derived from `unit_entities` at read time. Only transfer import / legacy data contain `link_type='entity'` rows.

### 8.6 "Background link building" — what actually runs after retain
1. Final semantic ANN pass (8.3) — awaited inside the retain operation, after commit, best-effort (exceptions logged, op still succeeds). Parallel chunks → insert order varies; set of rows deterministic only with exact search.
2. `flush_pending_stats` (entity mention counts / cooccurrences) after each batch commit.
3. Post-retain hooks (ME:7630–7660): `submit_async_consolidation` (if observations + auto-consolidation enabled; note 06), `submit_async_graph_maintenance` (always; cheap no-op unless the queue has rows for the bank), vector-index maintenance. `graph_maintenance` task (`run_graph_maintenance_job` → `relink_pass`, pg/graph.py:647–730): claim ≤50 (`_DRAIN_BATCH_SIZE`, pg/graph.py:69) queued units, `_relink_batch` tops up their temporal/semantic links to the caps, delete queue rows; one job per bank at a time. Queue rows come only from **replace/delta deletes** (`enqueue_relink_victims` in fact_storage.py:287 and chunk_storage.py:91) and edits — a plain first-time retain enqueues nothing.
Exact mode: run consolidation/graph maintenance tasks synchronously, in a fixed order, after the retain op completes (note 07 harness hook).

## 9. Append mode, delta retain, documents > 3000 chars

### 9.1 What ">3000 chars" means
`retain_chunk_size` default 3000 **characters** (code points, §3.2). A document longer than that is cut into several chunks by `iter_chunks`/`chunk_text` (§3); each chunk is a separate LLM extraction call (one prompt per chunk, with neighbour context if `retain_chunk_context_tokens>0`), a separate `chunks` row (`chunk_id` from bank, doc, chunk_index with escaping, §3.4), and facts carry `chunk_id`. A document whose **tokens** exceed `retain_batch_tokens` (10,000) is additionally split into sub-batches by the engine splitter (note 10 §9.3), with `chunk_index_offset` continuing the index and `full_document_body` carrying the whole body into `documents.original_text`.

### 9.2 Append (`update_mode="append"`)
- Validation: requires document_id and `store_document_text` (note 12 §6.2).
- Queue: appends to one document share `serialization_key=document_id`; up to 16 pending appends are **folded** into one task at claim time (note 07 §3.7, `retain/fold.py`, §1).
- `retain_batch` (ORC:2004–2083): only `is_first_batch` does the append prepend. Body = `join_document_parts([stored_original_text, *new parts])`: if every part parses as a JSON array of objects → `json.dumps(concat, ensure_ascii=False)` (Python default separators `", "` / `": "`), else `"\n".join(parts)` (only if the items differ only by content; otherwise the items stay separate and the doc body is `"\n".join` anyway in `_streaming_retain_batch`).
- Concurrency: `append_base_hash` = stored `content_hash` (or `"__absent__"`). Checked (a) stale-request check (`updated_at > start_time` → `ConcurrentAppendConflict`), (b) delta plan (`doc_hash_at_load != expected_base`), (c) under the document row lock in the first write txn (`_assert_append_base_unchanged`, expected `'__pending__'` for absent), (d) later batches hash mismatch. Every `ConcurrentAppendConflict` is retried whole by `_retain_batch_with_append_retry` (≤3, jitter — random → exact mode must stub jitter).
- Delta then usually applies: the prepended stored body re-chunks to the same leading chunks (unchanged), and only the tail chunk(s) (changed + new) are extracted. Delta extraction of the changed chunk gets neighbour context from unchanged chunks (ORC:5020).
- `assert_append_extends_stored_body` (ORC:296–332): new body must strictly extend stored text (after `_sanitize_text`) or, for JSON arrays (duplicate keys rejected via `object_pairs_hook`), keep every old object in order (compared via `json.dumps(sort_keys=True, ensure_ascii=False)`); else `AppendWouldTruncateDocument`.

### 9.3 Delta retain (`_try_delta_retain`, ORC:4077–4764)
Gate: `not force_reextract and is_first_batch` (`attempts_delta_retain` ORC:997 returns `is_first_batch`). Requires a single effective doc id.
1. `load_document_chunks` → `doc_hash_at_load`, `doc_tags_at_load`, `original_text` (only if `full_document_body`), stored chunks. No chunks or any chunk with NULL `content_hash` → None (streaming).
2. Re-chunk with `chunk_text` (eager; must be identical to `iter_chunks`), diff contents = `[delta_full_body]` (oversized replace) else `contents`. `new_hashes = {idx: compute_chunk_hash(text)}`. `_classify_chunk_diff` (ORC:4058): unchanged (same index & hash), changed (same index, diff hash), new, removed (stored index not in new). **Positional by index**: inserting text near the start shifts every later chunk boundary → all "changed".
3. No unchanged → oversized strict append → `_delta_metadata_only`; else None (full streaming replace).
4. `document_body_hash == doc_hash_at_load` with chunks to process → None (resume via streaming recovery).
5. Nothing to process and nothing removed → `_delta_metadata_only` (lock doc hash (FOR UPDATE), compare, `upsert_document_metadata`, `update_memory_units_metadata_and_tags`, outbox; retried on deadlock by `retry_with_backoff`). Returns `[[]…]`, usage 0, processed tokens 0.
6. Freshness recheck: `current_document_hash != doc_hash_at_load` → reload chunks, re-diff; identical → metadata-only; else None.
7. Batches: `_delta_batches(chunks_to_process = changed + new, retain_chunk_batch_size)` (contiguous slices; one batch if ≤ size). Per batch: `_build_delta_contents` (sorted indices; each chunk becomes one RetainContent using **content[0]'s** context/event_date/metadata/entities/tags/scopes; `context_before/after` = neighbouring new chunk texts) → `_extract_and_embed(delta_contents)` (all chunks of the batch in one call → concurrent per chunk inside fact_extraction) → `_run_delta_db_work`:
   - Phase 1 **with semantic ANN** (`skip_semantic_ann=False`): entity resolution + `compute_semantic_links_ann` against the bank (pre-insert, placeholder ids).
   - Txn: `lock_document_hash` (FOR UPDATE) ≠ load → False → whole delta returns None → streaming. `_chunks_moved_since_plan` non-empty → False. Drop chunks already stored with our hash (#6337). Final batch: `upsert_document_metadata(combined_content, …)`. Delete `changed∩group` (+ `removed` on final) chunk ids via `delete_chunks_by_ids` (cascade to units/links; invalidates observations → returns count). Final: `update_memory_units_metadata_and_tags` on survivors. `store_chunks_batch` with chunk_index remapped through `delta_chunk_map`. `_insert_facts_and_links(semantic_ann_links=phase1.semantic_ann_links)` → semantic links **are** written in-txn on the delta path (within-batch + ANN, §8). Outbox on every batch's txn (bug-ish: outbox_callback is passed to every batch; verify whether callback is idempotent — **unverified**).
   - `flush_pending_stats`.
8. Result: `memory_ids` = one list **per delta content (chunk)**, not per submitted item (ORC:4762). Caller `_align_result` / engine merge index by position — a faithful port reproduces this quirk.

Note: delta does **not** use `prior_dates`; re-extracted chunks are dated with content[0]'s `event_date` (which is "now" if defaulted).

## 10. Order-dependent and concurrent spots
Ranked by impact on a canonical DB dump. "Exact mode" = the harness setting (concurrency 1, frozen clocks, replayed LLM/embeddings).

| # | Where | What varies | Exact-mode fix (both Python reference and Go) |
|---|---|---|---|
| 1 | Producer `create_task` per chunk + consumer in completion order (ORC:3058–3272) | which chunks share a consumer batch; `content_index`/causal offsets; entity-resolution order across batches; insert order → `created_at` ties, UUIDs | Force sequential: LLM semaphore = 1 is **not enough** (completion order still depends on embedding/coalescer timing). Python reference run must patch the consumer to reorder by `global_idx` (buffer until contiguous) or set `retain_chunk_batch_size ≥ #chunks`; Go does in-order by design. Record as deviation if Python cannot be patched. |
| 2 | Multi-document groups `Semaphore(8)` + `uuid4` doc ids (ORC:1726–1844) | doc ids, interleaving | groups sequential; uuid → ordinal mapping by first appearance |
| 3 | Entity resolution sees entities created by earlier batches | which existing entity a name merges onto | follows from #1/#2 being sequential |
| 4 | `flush_pending_stats` after commit, separate connection | `mention_count`, `last_seen`, cooccurrences — commutative sums/GREATEST, so final state is order-independent **unless** a concurrent retain reads them for scoring mid-flight | only #1/#2 |
| 5 | Temporal neighbour SQL without tiebreaker (§8.2) | chosen 0.3-weight neighbours | add `id` tiebreaker on both sides (deviation) |
| 6 | Final ANN: 4 parallel chunks, HNSW approximate, `set(fact_types)` iteration (§8.3) | insert order (irrelevant for dump), candidate set (relevant if HNSW) | no HNSW in exact mode; parallelism 1 |
| 7 | `compute_semantic_links_within_batch` (delta only) float32 BLAS | boundary links near 0.7 / top-k ties | tolerance band in comparison |
| 8 | CoalescingEmbedder request batching (§5.2) | HTTP request composition | replay keyed per text |
| 9 | Clocks: `time.time()` start_time, `datetime.now(bank_tz)` default event_date, `datetime.now(UTC)` cooccurrence default, SQL `NOW()`/`now()` (documents, entities first/last_seen fallback, memory_units.created_at) | stored timestamps, stale-request check | injectable clock in Go; libfaketime for Python; PG `now()` cannot be faked by libfaketime on the client → normalize timestamps in dump, or pass explicit `$now` (Go) and accept deviation |
| 10 | `ConcurrentAppendConflict` retries with jitter (note 10) | only under concurrency | n/a at concurrency 1 |
| 11 | `asyncio.gather(return_exceptions=True)` first-error choice in extraction | which error message surfaces | content order (deterministic) |
| 12 | `id(asyncio.current_task())` keyed pending stats | correct only if one task does resolve→flush | Go: explicit accumulator per batch |
| 13 | `list(set(entity_texts))` probe batching (ER:846) | query batching only | none needed |
| 14 | `document_unit_ids … ORDER BY created_at` (resume path) | unit order fed to final ANN | add `, id` |
| 15 | Delta: `argpartition`/`argsort` (unstable) | top-k membership on exact ties | negligible |
| 16 | Fold at claim (note 07): peers ordered `(created_at, operation_id)` | merged content order | deterministic given queue order |

Production mode (normal concurrency): compare invariants + set-equality of facts per document (text multiset), entity names multiset, link counts by type within tolerance.

## 11. Pure functions for differential fuzzing (Go vs Python, byte-exact)
Harness: a Python sidecar exposing each function over JSON-lines stdin/stdout (`python -I fuzz_oracle.py <fn>`); Go `testing.F` corpus + `rapid` generators feed both, compare JSON output. Strings must include: CJK, emoji/ZWJ, combining marks, `İ`/`ß`/final sigma, NBSP/`\x1c-\x1f`/`\x85`, lone surrogates are impossible in Go strings → restrict to valid UTF-8 (record: Python accepts lone surrogates from JSON `\udXXX`; Go HTTP layer must reject or replace identically — open question for note 01).

| Function (file) | Why risky | Property in addition to equality |
|---|---|---|
| `iter_chunks` / `chunk_text` (FX:783–848) + recursive splitter | code-point lengths, separators, JSON re-serialization (`json.dumps(ensure_ascii=False)`: `", "`/`": "` separators, escapes ` `? no — Python leaves it raw), `strip()` Unicode whitespace | re-chunking a chunk returns it (brief) — **holds only for chunks ≤ max_chars; JSON-array chunks re-serialize**; Σ chunks covers input modulo strip |
| `count_tokens` / `truncate_to_tokens` / `truncate_many_to_tokens` (token_encoding.py) | o200k_base BPE port (tiktoken-go has o200k), toktok (Rust) `truncate` cuts on a *character* boundary, dropping a partially covered character (result may be 1 token under budget; token_encoding.py:180–192) — Go must replicate, not `decode(tokens[:n])` | truncate(x, n) has ≤ n tokens |
| `_neighbour_context` (FX:1893) | rune slicing after truncation | — |
| `_split_chunk_for_output_retry` (FX:335–381) | split point search | halves concatenate to input |
| `compute_chunk_hash`, `make_chunk_id` / escaping (chunk_ids.py) | `~7E`/`~5F` escaping, separators | injective on (bank, doc, idx) |
| `_build_user_message`, system prompt assembly, `escape_for_prompt`, `output_language_directive` | byte-exact prompts = replay keys | — |
| `_coerce_fact_response`, lenient fact parse (FX:2332–2543), `_coerce_entity_strings` (FX:142) | Python `str()` of non-str values (`True`, `1.0`, `{'a': 1}`), N/A rules, malformed counting | — |
| `_infer_temporal_date` (FX:99) | English regex order | — |
| `_parse_datetime` = `dateutil.isoparse` (FX:3875), `parse_datetime_flexible` = `fromisoformat` (ORC:471) | two different ISO parsers; tz handling; year 1/9999 | — |
| `isoformat()` / `strftime('%A, %B %d, %Y')` / `strftime('%B %Y')` / text_signals date | µs omission, `+HH:MM`, English names, year < 1000 padding | — |
| `_add_temporal_offsets` (FX:3931) | `timedelta(seconds=i*0.01)` rounding (half-even to µs) | — |
| `_convert_causal_relations`, `_remap_causal_relations` (ORC:1550), `_drop_committed_chunks` (ORC:830) | index arithmetic | targets in range, no self |
| `augment_texts_with_dates` (embedding_processing.py) | sorted(set(entities)) code-point order | — |
| `embedding_to_pgvector` (types.py:80) | `%.9g` formatting | parse(format(x)) == float32(x) |
| `_build_retain_params`, `_build_contents` (ORC:669, 4920) | dict/None rules, sorted tags | — |
| `join_document_parts`, `merge_json_array_parts`, `assert_append_extends_stored_body` (§9) | JSON merge re-serialization | — |
| positional chunk diff for delta (§9.3) | — | unchanged chunks never re-extracted |
| `_normalize_entity_name`, `store_entity_names`, `_prepare_entities_for_resolution` (pg/links.py:239) | Unicode `\s`, `lower()`, 512-code-point cap | output aligned with input |
| `trigram_set`, `trigram_set_similarity` (trigram.py) | `[^\W_]+` Unicode word class (Python `\w` = isalnum + `_`; excludes combining marks) — Go regexp `\w` is ASCII-only! | sim ∈ [0,1]; sim(a,a)=1 iff a has a word char (else 0) |
| `difflib.SequenceMatcher(None,a,b).ratio()` | exact algorithm incl. autojunk (len ≥ 200) and tie-breaking in `find_longest_match` | ratio ∈ [0,1], ratio(a,a)=1 (and `ratio("","")=1.0`) |
| `_numbers_in`, `_tokens_match`, `_tokens_are_compatible` (ER:89–150) | Unicode `\d` | symmetric |
| `_find_intrabatch_similar_pairs` + `_cluster_new_entity_names` (ER:219–354) | must equal brute-force O(N²) Jaccard | pairs == brute force |
| full scoring of one mention vs candidates (ER:1275–1384, extract as pure fn) | float sums, `round(x, 6) >= 0.6` (Python round = half-even on the binary value) | score ∈ [0,1]; equal name → 1.0 |
| `_within_batch_temporal_links`, `_cap_links_per_unit`, `_lock_order_key` (pg/links.py:55–160) | stable sorts, float weights | weight ∈ [0.3,1]; ≤20 per from-unit after cap |
| `compute_semantic_links_within_batch` (pg/links.py:752) | float32 BLAS vs Go | compare with tolerance; no self-links |
| `plan_retain_fold`, `max_fold_peers_for_retry`, `merge_fold_contents` (fold.py) | contiguous-prefix rule | members ≤ max_peers+1; token budget respected (except primary) |
| `estimate_chunk_bytes` (memory_budget.py:64) | drives consumer flushes | — |

## 12. Go package design and LOC
Dependency direction: `pipeline → {extract, embed, entities, links, store, chunking} → {pycompat, tokenizer, difflib}`. All DB access through `pgx` with explicit `tx` parameters; no package-level state (Python's task-keyed pending stats become a `*StatsAccumulator` owned by one batch). Clock and ID generators injected (`Clock.Now()`, `IDGen.UUID()`), and every Python `NOW()` site gets an explicit `$now` parameter (deviation recorded: PG `now()` is txn-start, ours is the injected clock).

| Package | Responsibility | Python sources | Est. Go LOC |
|---|---|---|---|
| `internal/pycompat` (shared) | Python-exact helpers: `str.lower`, `str.strip`, Unicode `\s`/`\w`/`\d` classes, `json.dumps(ensure_ascii=False)` (+`sort_keys`), `str()`/`repr` of JSON values, `isoformat`, English `strftime` subsets, `dateutil.isoparse`, `datetime.fromisoformat`, `timedelta` µs rounding, `round(x, n)` | stdlib semantics used across FX/ORC/ER | 900 (shared with notes 05/06/09) |
| `internal/tokenizer` | o200k_base count, char-boundary truncate, batch truncate | engine/token_encoding.py | 250 (+BPE ranks via tiktoken-go or embedded file) |
| `internal/difflib` | `SequenceMatcher.ratio()` exact port (autojunk, `find_longest_match` tie rules) | CPython difflib | 300 |
| `internal/retain/chunking` | `iter_chunks`, recursive splitter, JSON conversation chunks, neighbour context, output-retry split, chunk hash, chunk ids | FX:335–381, 783–848, 1893; engine/chunk_ids.py | 600 |
| `internal/retain/extract` | system prompt + JSON-schema variants, user message, LLM call/retry/re-ask, lenient parse, temporal inference, causal conversion, offsets, label post-processing, verbatim/chunks modes | FX (minus Batch API), entity_labels.py, prompt_utils.py | 2,300 |
| `internal/retain/embed` | augmented text, truncation, request batching (coalescer or fixed batches), validation, pgvector encoding | embedding_processing.py, embedding_utils.py, embedding_coalescer.py, types.py:80 | 450 |
| `internal/retain/entities` | intake/normalization, trigram probe SQL, scoring, intrabatch clustering, create/fallback SQL, reassert, unit_entities, cooccurrence + stats flush | entity_processing.py, memories/pg/entity_resolver.py (PG paths), engine/trigram.py | 1,300 |
| `internal/retain/links` | temporal (DB + within-batch + cap), semantic ANN SQL, within-batch semantic (float64), causal, sorted bulk insert | memories/pg/links.py, link_creation.py, causal_links.py | 800 |
| `internal/retain/store` | document lock/upsert/replace, recovery hashes, prior dates, chunks upsert/load/delete cascade, insert facts (+text_signals, search_vector expr), relink-victim/prune enqueue, op-metadata checkpoints | memories/pg/retain.py, pg/writes.py (retain part), fact_storage.py, chunk_storage.py, ops_postgresql.py (retain ops) | 900 |
| `internal/retain/pipeline` | `RetainBatch`: contents build, retain_params, multi-doc groups, effective doc id, append merge + CAS, stale check, streaming (in-order producer → batches), Phase 1/2, final ANN pass, results mapping, events | ORC (minus store-owned/Oracle/Memory-Defense), types.py, memory_budget.py, timing.py | 1,800 |
| `internal/retain/delta` | chunk diff, delta batches, metadata-only path, freshness recheck, delta DB work | ORC:4030–4920 | 700 |
| `internal/retain/fold` | claim-time append fold plan | fold.py | 180 |
| **Total** | | ~16.5k Python lines in scope | **≈10,500** (+ ~6,000 test LOC) |

Concurrency model in Go: production mode = errgroup with LLM semaphore (32) for per-chunk extraction, but the consumer commits batches **in chunk order** (deliberate deviation from completion order, makes production runs reproducible too); exact mode = same code with semaphore 1.


## 13. Tests and gates
1. **Fuzz/property** (§11): every listed function has a Go fuzz target with a Python oracle; gate = 0 diffs after 10⁶ execs per target (CI runs 10⁴).
2. **Golden prompts/schemas**: for each combination mode ∈ {concise, verbose, verbatim, custom, chunks} × causal on/off × string-pattern on/off × optional dims on/off × labels {none, enum, text, map}: system prompt bytes and response JSON schema bytes captured from Python once; Go must match. These are the replay keys — any diff makes replay fail loudly.
3. **Replay scenarios** (phase 2 gate: dump equal under replay). Corpus rows:
   - short single text; text > 3000 chars (multi-chunk); text > 10,000 tokens (sub-batches, `full_document_body`); JSON conversation array; JSONL;
   - multi-item batch without document ids (random-id groups); with mixed ids;
   - append ×1, ×N folded, append of JSON arrays; concurrent append conflict (production mode only);
   - re-retain identical body (recovery/no-op), edited tail (delta), prefix insertion (all chunks changed), shrink (removed chunks), metadata/tags-only change (metadata-only path), `reprocess_document` (force_reextract);
   - entities: caller entities with `resolve_entities=false`; same entity under several surface forms in one retain and across retains; "John Smith"/"Jane Smith"; numbers ("Room 101"/"Room 102"); Turkish İ; >512-char junk name;
   - dates: event_date absent / null / explicit naive / explicit tz; ru/de relative dates in content; facts without occurred dates;
   - tags, observation_scopes, metadata with non-string values.
   Dump tables: documents, chunks, memory_units (embedding as text), unit_entities, entities, entity_cooccurrences, memory_links, graph_maintenance_queue, async_operations.result_metadata (document_ids, facts_committed*). Normalization: UUIDs → ordinals by (document ordinal, chunk_index, fact position) for units, by lower(canonical_name) for entities; timestamps → offsets from frozen clock; JSONB canonical.
4. **Invariants** (SQL returning empty, after every scenario): link endpoints exist and share `bank_id`; temporal weight ∈ [0.3, 1]; semantic weight ∈ [semantic_link_min_similarity (0.7), 1]; retain-created causal links only `caused_by` with weight 1.0; no self-links for temporal/causal (**semantic: expect self-links in Python — §8.3; decide fix vs reproduce**); every memory_unit with chunk_id references a chunk of the same document; chunk_index per document is 0..n−1; `documents.content_hash = sha256(_sanitize_text(original_text))` when `original_text` is not NULL (verify on the original first: hash is over the sanitized body, text may be unsanitized); unit_entities → entities of the same bank; `vector_dims(embedding) = 1536`; ≤20 temporal links per from-unit created in one retain (not a global invariant: relink and later retains add more).
5. **Python-vs-Python baseline (phase 0)**: run each scenario twice with the unpatched reference at concurrency 1 — expect diffs from §10 #1/#5; quantify, then patch the reference (consumer ordering, tiebreakers) and require 0 diffs before comparing Go.
6. **System tests** touching retain (note 14 lists them) and SDK retain tests via `HINDSIGHT_API_URL`.


## 14. Risks and open questions
### Risks
| Risk | Severity | Mitigation |
|---|---|---|
| Streaming consumer batches in **completion order** → Python itself is not reproducible even at LLM concurrency 1 (embedding/coalescer timing) | high | Patch the Python reference to commit in chunk order (or batch size ≥ #chunks) for exact mode; Go commits in order always; record deviation |
| Final ANN pass writes **semantic self-links** (sim 1.0) — contradicts brief invariant "no self-links" | high | Query real DB; either reproduce and scope the invariant, or filter `to != from` on both sides (deviation) |
| PG `NOW()`/`now()` not frozen by libfaketime (server-side clock) | high | Go passes explicit timestamps; dump normalizer maps timestamps to per-run ordinals; record deviation |
| JSON schemas generated by Pydantic must be byte-equal (replay keys) across many config combos | high | Golden schema files per combo (§13.2); hand-written builders tested against goldens |
| Temporal-neighbour SQL ties (`ORDER BY event_date LIMIT 20`, no tiebreaker; many equal `mentioned_at`) | medium | Add `, id` tiebreaker both sides (deviation) or compare temporal links at weight 0.3 as sets with tolerance |
| `difflib.SequenceMatcher`, Unicode `\w`/`\d`/`\s`, `str.lower` semantics in entity resolution | medium | Dedicated ports + differential fuzz (§11) |
| Per-bank HNSW indexes appear when a bank grows (vector-index maintenance after retain) → approximate ANN | medium | Exact mode disables index maintenance; production mode compares sets |
| o200k tokenizer + toktok char-boundary truncation affects chunk neighbour context, sub-batch splitting, embedding truncation | medium | tiktoken-go o200k + own truncation; fuzz vs toktok |
| Reliance on `INSERT … SELECT unnest … RETURNING` preserving input order | medium | Same SQL in Go (same behaviour); add `WITH ORDINALITY` + `ORDER BY` only if a test ever fails (would change nothing in data) |
| Memory-budget-driven flushes (128 MB, byte estimates) change batch composition on big documents | medium | Port `estimate_chunk_bytes` exactly; exact mode uses batch size ≥ #chunks |
| float32 BLAS within-batch semantic links (delta path) differ in last ulp | low | float64 in Go; tolerance band ±1e-6 around threshold in comparison |
| Delta path passes `outbox_callback` to every batch txn (possible duplicate webhook rows) — unverified | low | Check callback idempotency; reproduce or fix as deviation |
| Second-half causal indices after output-overflow split are misaligned (Python quirk) | low | Reproduce; covered by fuzzing `_convert_causal_relations` |
| Batch API extraction (default off), attachments, Oracle, store-owned stores, Memory Defense dropped | low | Config validation rejects enabling them; recorded in deviations |

### Open questions
1. Does bank `family` use `entity_labels`, `retain_extraction_mode` ≠ concise, `retain_chunk_context_tokens > 0`, `store_document_text=false`, or the delta path (any re-retained documents)? Decides whether labels/custom/neighbour code is phase-2 scope.
2. How many semantic self-links exist on familyclaw? (`SELECT link_type, count(*) FROM memory_links WHERE from_unit_id = to_unit_id GROUP BY 1`.)
3. Is patching the Python reference (consumer ordering, SQL tiebreakers) acceptable for the phase-0 "two Python runs identical" gate, or must the unpatched server pass it? Unpatched will likely fail on multi-chunk documents.
4. Keep `CoalescingEmbedder` semantics in Go, or batch embeddings per chunk? (Only affects request shapes; replay is per text.)
5. Lone surrogates in JSON input (Python accepts, Go cannot represent) — HTTP layer policy (note 01).
6. `memory_units` ids: harness ordinal mapping must survive delta (old units deleted, new inserted) — key by (document, chunk content hash, fact position) rather than chunk_index?
7. Year < 1000 dates in `strftime("%B %d %Y")` / `%Y` padding (platform-dependent in CPython) — check what the reference container produces.
