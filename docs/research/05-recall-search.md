# 05 — Recall / search (Hindsight 1.3.0 → Go)

Scope: `engine/search/**`, the recall half of `engine/memories/**` (`base.py`, `postgres.py`,
`pg/recall.py`, `pg/link_expansion.py`, recall reads in `pg/documents.py` / `pg/graph.py`),
the SQL builders in `engine/sql/postgresql.py` and `engine/db/ops_postgresql.py` that recall
uses, `engine/query_analyzer.py`, `engine/temporal_periods.py`,
`engine/temporal_language_detection.py`, `engine/cross_encoder.py` (what recall needs),
the query side of embeddings, `engine/fact_budget.py`, `engine/source_facts.py`,
`engine/token_encoding.py` (recall usage), and the recall pipeline inside
`engine/memory_engine.py` (`recall_async` 9727–10241, `_search_with_retries` 10267–~11720).

All paths below are relative to `reference/hindsight-api-slim/hindsight_api/`.
"VERIFIED" means read in code or reproduced by command; "UNVERIFIED" means inferred.

---

## 0. TL;DR for planners

* Recall is a fixed, mostly pure pipeline around four SQL "arms" per fact type. Everything
  after the arms (fusion, scoring, budgets, enrichment) is pure Python over lists and is the
  easiest part to port byte-exactly. The SQL is string-built; the builders are pure functions
  and can be diffed as strings against Python.
* Production path (familyclaw): `types=[observation, world]`, BM25 arm absent
  (`enable_text_search=false` removes it from the SQL), reranker off → passthrough scoring
  seeded from RRF rank. So prod ordering = RRF over {semantic, graph, temporal} → rank-seeded
  base score × recency × temporal × proof boosts → stable sort → token budget.
* **Python itself is not deterministic here** (section 9). The graph arm sorts over a Python
  `set` of UUID strings, so ties depend on `PYTHONHASHSEED`; several SQL statements cut ties
  with `LIMIT` and no tie-breaker. Phase 0 must pin `PYTHONHASHSEED=0` and decide how to treat
  ties before "same order on all queries" (phase-3 gate) can mean anything.
* **Go's `regexp` is the main porting trap**: Python `\w`, `\b`, `\d`, `.lower()`,
  `.casefold()`, `re.IGNORECASE` are Unicode-aware; Go RE2 `\w`/`\b`/`\d` are ASCII. Every
  Russian/German rule in `temporal_periods.py` uses `\b` around Cyrillic words, and
  `tokenize_query` (also used by request validation → 422) uses `[^\w\s]`.
* dateparser: for ru/de, word-only expressions never reach it in a way that matters (they
  score 0 and are rejected, section 6.4). What matters is (a) `extract_period` rules (pure,
  small, port 1:1), (b) English relative/weekday phrases and (c) digit-bearing spans in any
  language. A Go replacement scoped to en/ru/de is ~1.2–2k LOC plus tables, gated by a
  differential corpus, not byte-for-byte equivalence with 205-locale detection. Recommend
  running Python with `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de` for recordings
  (an existing knob) so both sides detect among the same three locales.
* System tests run with a real reranker stub (`siliconflow`, Cohere wire format), and some
  stories use `typesafe` (listwise decision model, prunes) and a failover chain
  (`siliconflow`→`rrf`). Keep those; drop local/onnx/flashrank/jina-mlx/tei.

---

## 1. Entry points and callers

| Caller | File:line | Notable arguments |
|---|---|---|
| HTTP `POST /v1/default/banks/{bank_id}/memories/recall` | `api/http.py:5547-5640` | `reranking` default `"cross_encoder"`, `prefer_observations=None` (bank config), entities/chunks/source_facts from `include` |
| MCP recall tools | `mcp_tools.py:1471, 1607` | |
| Reflect tools | `engine/reflect/tools.py:439, 529` | `fact_type=["observation"]`, `_connection_budget=1`, `_quiet=True`, internal ctx |
| Consolidation | `engine/consolidation/consolidator.py:3783` | `fact_type=["observation"]`, `reranking="interleave"`, `include_source_facts=True`, `_query_embedding` precomputed, budget = `consolidation_recall_budget` |
| Context extension | `extensions/context.py:71` | defaults |
| Sync wrapper | `engine/memory_engine.py:9714` | |

Consolidation's recall (interleave fusion) feeds the consolidation LLM prompt, so recall
nondeterminism leaks into retain/consolidation dumps (phase 2/4 gates), not only into phase 3.

### HTTP request (`api/http.py:611-724`, `engine/response_models.py:357-490`)

```
RecallRequest {
  query: str                      # validator: tokenize_query(query) must be non-empty else 422
  types: [world|experience|observation]?   # None or [] -> all (list(VALID_RECALL_FACT_TYPES), a frozenset!)
  prefer_observations: bool?      # None -> bank recall_prefer_observations (default False)
  rerank: {prune: bool?, dedup: bool?}?
  budget: low|mid|high = mid
  max_tokens: int = 4096
  trace: bool = false
  query_timestamp: str?           # datetime.fromisoformat(s.replace("Z","+00:00")); ValueError -> 400
  include: {entities:{max_tokens}?, chunks:{max_tokens}?, source_facts:{max_tokens,max_tokens_per_observation}?}
  tags: [str]?   tags_match: any|all|any_strict|all_strict|exact = any
  tag_groups: [TagGroup]?         # mutually exclusive with tags -> 422
  min_scores: {semantic?, keyword?, reranker?, final?}
  temporal_window: {start, end}   # naive -> UTC; end<start -> 422
}
```

Defaults used by the handler: chunks `max_tokens` 8192 when absent, source facts 4096 / -1.
`max_entity_tokens` is accepted and ignored (entities carry no observations any more,
`memory_engine.py:1980` docstring). `fromisoformat` is Python ≥3.11 semantics
(`pyproject.toml: requires-python >=3.11`) — needs a dedicated Go parser (fuzz target).

---

## 2. Pipeline, step by step (`recall_async` → `_search_with_retries`)

`recall_async` (`memory_engine.py:9727`):

1. `_authenticate_tenant`; cancellation checkpoint.
2. `query = sanitize_text(query) or ""` — removes `[\x00-\x08\x0b\x0c\x0e-\x1f\x7f\ud800-\udfff]`
   (`llm_wrapper.py:248-271`). Note: Go's `encoding/json` already turns lone surrogates into
   U+FFFD at decode time, Python keeps them as surrogates and this regex then deletes them →
   Go must decode JSON strings so that lone surrogates are dropped, not replaced (edge case).
3. `_truncate_query_to_token_limit(query, recall_max_query_tokens=500)` (`:1902`): skip if
   `len(query) <= 500` chars; else toktok `truncate` (o200k_base, char-boundary cut).
4. `fact_type None → list(VALID_RECALL_FACT_TYPES)` (frozenset → **hash-seed-dependent order**),
   drop `"opinion"`, empty → empty result; invalid → 422 (sorted names in message).
5. `min_scores.reranker` with primary reranker in `RANK_SCORE_PROVIDERS={typesafe, decision_model}`
   and `reranking=="cross_encoder"` → 400.
6. Operation validator (extension; port keeps only API-key auth → no-op), forced tag scope
   (`_tag_scope`, `:3750`, None without a validator).
7. `_require_bank_exists` (404).
8. `_resolve_fuzzy_tag_groups` (`:17189`) — only if some leaf has `resolve="fuzzy"`;
   vocabulary = `list_tags(limit=5000)`; `total > 5000` → 422.
9. Bank config → `thinking_budget = _resolve_thinking_budget(cfg, budget, max_tokens)` (`:1807`):
   * `fixed` (default): LOW 100 / MID 300 / HIGH 1000 (`recall_budget_fixed_*`).
     The docstring at `:9794` says "high=600" — stale; code is 1000.
   * `adaptive`: `round(max_tokens * ratio)` (Python banker's rounding!) with ratios
     0.025/0.075/0.25, clamped to [20, 2000].
   * `None` budget → MID.
10. `reranker_max_candidates = _resolve_reranker_max_candidates` (`:1840`): per-level override if >0
    else flat 300.
11. Bank flags: `enable_text_search`, `enable_temporal_retrieval`, `enable_graph_retrieval`
    (all default True), `reranking = "rrf"` if `cross_encoder` and `enable_reranking` false
    (`:1858`), `prefer_observations`/`prune`/`dedup` from bank config when None.
12. `async with self._search_semaphore`, retry up to 3 times on connection errors
    (0.5/1/2 s backoff), then `_search_with_retries(SearchRequest(...))`.
13. Empty result → `_raise_if_bank_deleted` (uncached existence re-check).

`_search_with_retries` (`memory_engine.py:10267`):

| Step | What | Lines |
|---|---|---|
| 1 | `gather(embed query (input_type="query"), resolve_temporal_constraint(...))` | 10344-10369 |
| 1.5 | `store.full_recall(FullRecallRequest)` — Postgres returns `None` (base default) → falls through. **Port: drop.** | 10403-10498 |
| 2 | `retrieve_all_fact_types_parallel` → `store.recall_unified` (section 3) under `budgeted_operation(max_connections=recall_connection_budget=4)` | 10504-10561 |
| 2b | Concatenate per fact type in `request.fact_type` order, then **stable** sort each arm desc: semantic by `similarity`, bm25 by `bm25_score`, graph by `activation`, temporal by `temporal_score or 0` | 10579-10613 |
| 2c | `cap_per_source` per arm if `recall_max_candidates_per_source>0` (default 0 = off) | 10619-10635 |
| 3 | Fusion: `interleave_fusion` if `reranking=="interleave"` else `reciprocal_rank_fusion` over `[semantic, bm25, graph]` + `temporal` only if non-empty | 10836-10840 |
| 4a | `trim_merged_candidates(merged, max_candidates, strategy_boosts)` | 10885-10890 |
| 4b | `hydrate_results` — Postgres no-op | 10925 |
| 4c | `cross_encoder` → `reranker.rerank(...)`; else passthrough `ScoredResult(ce=0, weight=0)` for `sorted(merged, key=rrf_score, reverse=True)` | 10934-10984 |
| 4.6 | decision model → keep order; interleave → `weight = rrf_score`; else `apply_combined_scoring(is_passthrough=stage2_passthrough(...))`, then `apply_post_rerank_boost`, then stable sort by weight desc | 11009-11053 |
| 4.9 | `min_scores.reranker` (ignored if served provider is rank-scoring) and `.final`, inclusive `>=` | 11064-11084 |
| 4.8 | prefer_observations dedup within `scored[:2*budget]` | 11122-11178 |
| 5 | `top_scored = scored[:2*budget]` | 11181-11182 |
| 5.5 | chunks (if include_chunks) | 11190-11300 |
| 6 | `select_facts_within_budget(max_tokens)` | 11314-11322 |
| 7 | source facts (if include_source_facts) | 11396-11468 |
| 8 | entities (if include_entities) | 11486-11590 |
| 9 | Build `MemoryFact`s, `RecallScores`, trace | 11530-11698 |

---

## 3. Retrieval arms (Postgres store)

`PostgresMemories.recall_unified` (`memories/postgres.py:126-253`): semantic+BM25 UNION query
and then the temporal query run on **one** connection; the connection is released; then the
graph arm runs per fact type **in parallel** (`asyncio.gather`, results zipped back in
`fact_types` order — deterministic).

Common columns: `id, text, context, event_date, occurred_start, occurred_end, mentioned_at,
fact_type, document_id, chunk_id, tags, metadata, proof_count` (`pg/recall.py:116-119`).

Connection session settings (every pool connection, `_vector_index.py:136-141`, `:226-246`):
`hnsw.ef_search=200`, `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`
(`DEFAULT_ANN_ITERATIVE_SCAN=True`, `DEFAULT_ANN_MAX_SCAN_TUPLES=4000`, `config.py:1851,1860`).
Retain-side link probing uses the low-latency profile (`ef_search=60`, `iterative_scan=off`).
The Go pool `AfterConnect` must set exactly these.

### 3.1 Semantic + BM25 (`pg/recall.py:28-301`, `sql/postgresql.py:323-488`)

Parameters:
* `sem_min = min_scores.semantic ?? semantic_min_similarity (0.3)`;
  `bm25_min = min_scores.keyword ?? bm25_min_score (0.0)` (`config.py:1565,1572`).
* `graph_seed_threshold = graph_seed_min_similarity (0.3)` iff graph arm on **and**
  `sem_min <= 0.3`, else `None`.
* `semantic_fetch = max(limit, 20 if graph_seed_threshold is not None else 0)`
  (`GRAPH_SEED_LIMIT=20`, `base.py:842`). `limit` = thinking_budget.
* `tokens = tokenize_query(query_text) if enable_text_search else []`; BM25 arms only when
  `tokens` non-empty.

Bind layout: `$1` embedding text, `$2` bank_id; with BM25: `$3` limit, `$4` tsquery text,
`$5` tags, `$6..` tag-group leaves, then `updated_at` bounds; without BM25: `$3` tags,
`$4..` groups, then bounds (`pg/recall.py:128-165`). `created_after/created_before` filter
**`updated_at`** with strict `>`/`<`.

Semantic arm, one per fact type, joined by `"\nUNION ALL\n"` (`sql/postgresql.py:323-351`),
`fact_type` and `min_similarity` are **inlined** (Python `str(float)` formatting —
`0.3`, `1e-05`, `1.0`; Go needs a Python-repr float formatter if SQL text equality is a gate):

```sql
(SELECT {cols},        1 - (embedding <=> $1::vector) AS similarity,        NULL::float AS bm25_score,        'semantic' AS source FROM {mu} WHERE bank_id = $2   AND fact_type = '{ft}'   AND embedding IS NOT NULL   AND (1 - (embedding <=> $1::vector)) >= {min_similarity}   {tags_clause}   {groups_clause}   {extra_where} ORDER BY embedding <=> $1::vector LIMIT {semantic_fetch})
```

BM25 arm (native only; `text_search_extension` default `native`, language `english`,
`config.py:1869,1875`):

```sql
(SELECT {cols},        NULL::float AS similarity,        ts_rank_cd(search_vector, to_tsquery('english', $4)) AS bm25_score,        'bm25' AS source FROM {mu} WHERE bank_id = $2   AND fact_type = '{ft}'   AND search_vector @@ to_tsquery('english', $4)   {tags}   {groups}   {extra} ORDER BY ts_rank_cd(search_vector, to_tsquery('english', $4)) DESC, id LIMIT $3)
```
If `bm25_min > 0` it is wrapped: `(SELECT * FROM <arm> AS bm25_arm_{i} WHERE bm25_score >= {floor})`
(`sql/postgresql.py:465-475`, gate in `sql/base.py:10-24`). vchord/pg_textsearch/pgroonga/
pg_search branches and the Oracle DRG-10599 fallback (`pg/recall.py:233-276`) are dropped.

BM25 query text (`search/bm25_term_selection.py`): `" | ".join(tokens[:16])` after
**IDF-aware term selection** when `len(tokens) > bm25_max_query_terms (16)` and
`bm25_selective_terms` (default True): one query on `pg_stats.most_common_elems` for
`memory_units.search_vector` (SQL at `:61-83`), keep the 16 lowest-df tokens that have a
lexeme (ties by position), preserve original order; any failure → first 16.
This makes BM25 depend on **ANALYZE state** (nondeterminism, section 9).

Python-side grouping (`pg/recall.py:279-299`): rows split by `source`; semantic rows kept
up to `semantic_fetch` per fact type; `semantic = candidates[:limit]`;
`graph_seeds = [c for c in candidates if c.similarity >= graph_seed_threshold][:20]` or `None`.

### 3.2 Temporal arm (`pg/recall.py:304-696`)

Runs only when a window exists (section 6). Constants: pool 60, entry points 10, buckets 8,
`_CAUSAL_BOOST = {causes:2.0, caused_by:2.0, enables:1.5, prevents:1.5}`, decay 0.7,
`temporal_semantic_min_similarity = 0.1` (`config.py:1567`).

1. Naive start/end → UTC.
2. Pool query, one arm per fact type (UNION ALL), `$1` emb, `$2` bank, `$3` start, `$4` end,
   `$5` threshold, `$6` tags, `$7..` groups, then bounds:
   overlap predicate (`occurred_start<=end AND occurred_end>=start` when both set) OR
   `mentioned_at BETWEEN` OR `occurred_start BETWEEN` OR `occurred_end BETWEEN`;
   `similarity >= $5`; `ORDER BY embedding <=> $1 LIMIT 60` (`:480-505`).
3. `_select_with_temporal_coverage(pool, start, end, 10, 8)` (`:330-374`): if `len<=10` keep
   as is; else stable-sort by similarity desc, bucket = `clamp(int(frac*8),0,7)` on
   `COALESCE(occurred_start, mentioned_at, occurred_end)` (finite, UTC; `stored_dates.finite_utc`
   treats year 1/9999 as None), round-robin tiers across buckets in **dict insertion order of
   buckets**, each tier stable-sorted by similarity desc.
4. Per fact type, for each entry point: `best_date` = midpoint of occurred range if both,
   else start or end or mentioned_at; `total_days = (end-start).total_seconds()/86400`,
   `mid = start + (end-start)/2`;
   `proximity = 1 - min(|best-mid|days / (total_days/2), 1)` if `total_days>0` else 1.0;
   no date → 0.5. `temporal_score = temporal_proximity = proximity`.
   **Quirk:** `node_scores[id] = (similarity, 1.0)` — the entry point propagates temporal 1.0,
   not its proximity (`:570`).
5. Spreading BFS (`:573-692`): frontier batches of 20, `per_source_limit=10`, max 5
   iterations, `budget_remaining = budget - len(entry_points)`. Neighbor SQL is a
   `unnest($2::uuid[]) CROSS JOIN LATERAL (... memory_links ... link_type IN
   ('temporal','causes','caused_by','enables','prevents') AND weight >= 0.1 ORDER BY weight
   DESC LIMIT $5)` joined to `memory_units` filtered by bank, fact type, embedding not null,
   similarity >= threshold, tags (`mu.` alias, param 7+), groups, `updated_at` window.
   `propagated = parent_temporal * weight * boost * 0.7` (parent default `(0.5,0.5)` → 0.5).
   Per target keep the strongest propagated row, sort targets by propagated desc (stable over
   SQL row order), for each: neighbor proximity (no date → **0.3**),
   `combined = max(proximity, propagated)`, `temporal_score=combined`,
   `temporal_proximity=proximity`; enqueue if `budget_remaining>0 and combined>0.2`;
   stop at `budget_remaining<=0`.

Go time arithmetic must match Python `timedelta` exactly: work in integer microseconds,
`total_seconds = float64(us)/1e6` (correctly rounded, same as Python's int/int division),
`(end-start)/2` with **round-half-even on microseconds** (`timedelta(microseconds=3)/2 ==
2µs`, reproduced). Go `Duration.Seconds()` and `/2` on nanoseconds are not equivalent.

### 3.3 Graph arm — LinkExpansionRetriever (`pg/link_expansion.py`, `db/ops_postgresql.py:1070-1357`)

Only retriever (`graph_retriever` default `link_expansion`, unknown names fall back with a
warning, `postgres.py:255-264`).

1. Seeds = `graph_seeds` from 3.1 when available; else `_find_semantic_seeds` (own ANN query,
   threshold 0.3, limit 20, `:51-111`) — that path is taken when `min_scores.semantic > 0.3`.
2. Empty seeds → `[]`. `seed_ids = list({s.id for s in all_seeds})` (**set → hash order**;
   only passed as `uuid[]` param).
3. Non-observation fact types: one CTE query (`_expand_combined`, `:319-391`), params
   `$1 seeds, $2 fact_type, $3 budget, $4.. updated_at window`:
   * `entity_expanded`: seed entities from `unit_entities`; per entity a LATERAL of target
     units `!= ALL(seeds)`, existing in `memory_units` with the fact type (and window),
     `ORDER BY ue_target.unit_id DESC LIMIT {per_entity_limit=200}` (inlined);
     `COUNT(DISTINCT entity_id)::float AS score`, `GROUP BY mu.id ORDER BY score DESC LIMIT $3`.
   * `semantic_expanded`: `memory_links` `link_type='semantic'` both directions, target not a
     seed, `MAX(weight)` grouped by all 12 columns, `ORDER BY score DESC LIMIT $3`.
   * `causal_expanded`: `DISTINCT ON (mu.id)` over causal link types, outgoing only,
     `ORDER BY mu.id, ml.weight DESC LIMIT $3` — the LIMIT cuts by **uuid order**, not weight.
   * Timeout `link_expansion_timeout=10s` → fallback without the entity CTE, `LIMIT $3` over
     the union.
   * No `bank_id` predicate anywhere in expansion (relies on seeds being bank-scoped).
4. Observations (`ops_postgresql.py:1168-1357`): one fused CTE: seed sources
   (`unnest(source_memory_ids)`), their entities, `connected_sources` (row_number per entity
   ordered `unit_id DESC`, `rn <= 200`, excluding seed sources), `candidate_ids` via per-source
   `@> ARRAY[source]` probe with `OFFSET 0` fence, `candidates` (observation, not a seed,
   window), `scored` = `COUNT(DISTINCT connected source)`, `observation_entity_expanded ORDER
   BY score DESC LIMIT $2`, plus semantic/causal CTEs hard-coded to `'observation'`.
   Timeout → empty graph result. A DEBUG-only extra query exists (`:426-441`) — skip.
   **The SQL comments are performance-load-bearing (#3085, #3510, #4715) — port the SQL text
   verbatim, do not "simplify".**
5. Merge (`link_expansion.py:240-282`):
   `entity = tanh(count*0.5)`, `semantic = max(weight)`, `causal = max(weight)`
   (the module docstring's "weight + 1.0" for causal is stale — code adds nothing);
   `row_map` first writer wins in order entity → semantic → causal;
   `all_ids = set(entity)|set(semantic)|set(causal)`;
   `sorted_ids = sorted(score_map.keys(), key=score, reverse=True)[:budget]` —
   **iteration order of a str dict built from a set → ties depend on PYTHONHASHSEED**;
   `activation = score_map[id]`.
6. Tags are **not** in the expansion SQL; they are applied afterwards in Python
   (`filter_results_by_tags`, then `filter_results_by_tag_groups`) — after the budget cut, so
   the graph arm can return fewer than `budget` rows.

### 3.4 Exact vs HNSW

* Per-(bank, fact_type) partial HNSW indexes are created up front at bank creation when
  `HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=0` (default, `config.py:2569`, env `:1323`); the global
  `idx_memory_units_embedding` exists only in the downgrade path of
  `alembic/versions/d5e6f7a8b9c0_add_bank_internal_id_and_per_bank_hnsw.py`.
* So even tiny test banks use approximate HNSW by default. Exact search on small banks needs an
  explicit setting: `HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS` set high (e.g. 1e9) makes banks get
  no ANN index; the comment at `config.py:2563-2568` says PostgreSQL then answers from the
  `(bank_id, fact_type)` B-tree plus a top-N sort — exact. Go must implement the same knob
  (index maintenance belongs to another area) and the harness must set it for both servers.
* Even exact, `ORDER BY distance LIMIT n` has no tie-breaker; identical embeddings (identical
  texts — common after re-retains) tie.

### 3.5 Hydration and enrichment reads (Postgres)

* `hydrate_results`: no-op (`base.py:1714-1732`).
* prefer_observations: `get_memories(unit_ids)` to read `source_memory_ids`.
* `recall_observation_chunk_ids` (`pg/documents.py`): `observation_sources` join (or
  `source_memory_ids` array join) `WHERE chunk_id IS NOT NULL ORDER BY
  array_position($1, obs_id)` — **no order within one observation**.
* `recall_chunks`: `SELECT chunk_id, chunk_text, chunk_index, document_id FROM chunks WHERE
  chunk_id = ANY($1::text[])` (not bank-scoped); then tag filter by document via
  `visible_document_ids` when `tag_filter_active`.
* `recall_observation_sources`: `... fact_type='observation' ORDER BY array_position`.
* `recall_source_facts`: display columns, bank-scoped.
* `entity_map_for_units` (`pg/graph.py`): `(direct unit_entities) UNION (inherited from
  sources when no direct rows)` — **no ORDER BY**, per-unit dedupe keeps first seen; so the
  order of `entities` on each fact and of the top-level `entities` map is plan-dependent.
* `resolve_entity_names`: only for stores that carry `entity_ids` (not Postgres).

---

## 4. Fusion, trim, boosts (`search/fusion.py`, `search/recall_boost.py`)

RRF (`fusion.py:29-104`), `k=60`, ranks 1-based within each arm list:
```
for arm_idx, arm in enumerate(lists):          # names: semantic, bm25, graph, temporal (positional!)
  for rank, r in enumerate(arm, 1):
    first-seen RetrievalResult kept
    score[id] += 1.0/(60+rank)                 # float sum in arm order
    source_ranks[id][f"{name}_rank"] = rank    # a duplicate id within one arm overwrites with the later rank
    semantic arm: arm_scores.semantic = similarity; bm25 arm: arm_scores.keyword = bm25_score
merged = stable sort of dict items (first-insertion order) by score desc; rrf_rank = position
```
Consequences for the brief's property "RRF independent of arm order": only the **multiset of
scores** is order-independent (and even that only up to float-addition ULPs); tie order,
`*_rank` labels (positional names) and the representative `RetrievalResult` all depend on
arm order. When BM25 is off the bm25 list is `[]` but still occupies position 1, so labels
stay right; when temporal is empty it is not appended.

Interleave (`:107-176`): round-robin by rank across arms in arm order, dedup by first seen,
`rrf_score = n - pos` (float), `rrf_rank = pos+1`.

`cap_per_source` slices only (default off).

`trim_merged_candidates` (`recall_boost.py:184-201`): if `len <= max_candidates` returns the
same list untouched; else **in-place** stable sort by `boosted_rrf_score` and keep the head.
`boosted_rrf_score = rrf + Σ_boosted arms [1/(60 + rank/div) - 1/(60+rank)]`;
levels `low (2.0, 0.05) / medium (4.0, 0.2) / high (8.0, 0.5)`;
`HINDSIGHT_API_RECALL_STRATEGY_BOOSTS` parsed by `config.py:1660-1693`
(`name[:level]`, default level `medium`, unknown entries skipped). Stage 2
`additive_strategy_boost`: `additive * div/(div+rank-1)`, temporal flat; skipped when
passthrough (`reranking=="rrf"` or served provider `"rrf"`).

---

## 5. Reranking and combined scoring (`search/reranking.py`, `cross_encoder.py`)

### 5.1 What "reranking OFF" means in production

Two configurations reach the same final weights (UNVERIFIED which one familyclaw uses —
check the env file): `HINDSIGHT_API_ENABLE_RERANKING=false` → `reranking="rrf"` →
passthrough ScoredResults (ce=0) sorted by `rrf_score`; or
`HINDSIGHT_API_RERANKER_PROVIDER=rrf` → `RRFPassthroughCrossEncoder` returns 0.5 for every
pair (`cross_encoder.py:1189-1224`), scores in [0,1] so passed through, stable sort keeps
fusion order, `served_provider="rrf"`. Both are passthrough for `apply_combined_scoring`
and both report `scores.reranker = null`.

### 5.2 `CrossEncoderReranker._rerank` (`reranking.py:403-599`) — for the real-reranker path

* Doc text: `"{context}: {text}"` if context; prefix `"[Date: %B %d, %Y (%Y-%m-%d)] "` from
  `occurred_start` (decision models fall back to `mentioned_at`). `%B` is locale-dependent in
  Python (C locale → English month names).
* Scores all in [0,1] → used as is; else sigmoid (`1/(1+np.exp(-x))`); NaN → 0.0; unscored
  (in-process timeout) → 0.0 and appended after the scored ones.
* Stable sort by weight desc. `prunes_candidates or prune or dedup` → keep `weight > 0`.
* Fallback chain via `MultiCrossEncoder` (`:2171-2304`): try members in order, benched
  members (30 s cooldown, `time.monotonic`) last; `_served_provider` contextvar captures the
  member that answered.

### 5.3 `apply_combined_scoring` (`reranking.py:225-334`)

```
if passthrough and results:
  by_rrf = stable sort by candidate.rrf_score desc
  ce_norm[i-th] = 1.0 - 0.9 * i / max(1, n-1)
recency = _recency_for_unit(occurred_start, occurred_end, mentioned_at, now, fn, window=365, halflife=90)
  coarse date: both ends set and span (end-start, seconds) in [P-86400, P] for P = days_in_month(start)*86400
               or (366|365)*86400 of start.year  -> min(0.5, decay(days(now-end)))
  else effective = occurred_start or mentioned_at or occurred_end; None -> 0.5
  decay linear: max(0.1, min(1, 1 - days/365)); exponential: days<=0 -> 1 else 0.5**(days/90); none: 0.5
temporal = temporal_proximity if not None else 0.5
proof_norm = clamp(0.5 + ln(proof_count)/10, 0, 1) if proof_count >= 1 else 0.5
recency_boost = 1 + 0.2*(recency-0.5)        # alpha = HINDSIGHT_API_RECENCY_ALPHA (0.2)
temporal_boost = 1 + 0.2*(temporal-0.5)
proof_boost = 1 + 0.1*(proof_norm-0.5)
weight = combined = ce_norm * recency_boost * temporal_boost * proof_boost   # multiply in this order
```
`now = _recall_scoring_now(question_date)` (`memory_engine.py:1875`): utcnow, or the
question date (naive → UTC, aware → converted to UTC). `_as_utc` on naive stored values.
Note recency uses raw stored timestamps (not `finite_utc`), so ±infinity rows read back naive
year 1/9999 and become extreme ages (edge case to replicate).

`RecallScores`: `final=weight`, `reranker = None if passthrough or served in
{rrf, typesafe, decision_model} else ce_norm`, `semantic/keyword` from `ArmScores`.

### 5.4 Providers to keep (recall side)

| Provider | Why | Python |
|---|---|---|
| `rrf` | prod (likely), failover tail | `cross_encoder.py:1189` |
| Cohere-compatible `/rerank` client → `siliconflow`, `cohere`, `openrouter` (and cheaply `zeroentropy`) | system tests default `siliconflow` (`hindsight-system-tests/hindsight_system_tests/server.py:159-162`) | `:767-857`, `:1031-1070` |
| `MultiCrossEncoder` failover | `failover_server` fixture (`tests/conftest.py:615-640`: siliconflow at `127.0.0.1:9` → `rrf`) | `:2171` |
| `typesafe` (`ListwiseDecisionReranker`) | `typesafe_server` fixture (`tests/conftest.py:76-104`), prunes | `search/decision_reranker.py:173-228` + `decision_model.py` (912) + `decision_rerank_interface.py` (438) |
| `decision_model` (`DecisionModelReranker`, prune/dedup, numpy cosine for dedup ≥ `ALIKE_FROM`) | when a decision model is configured for recall | `decision_reranker.py:69-170` |

Drop: `local`, `onnx`, `flashrank`, `jina-mlx`, `tei`, `litellm*`, `google`, `alibaba`,
`nvidia`, `hindsight` (cloud). `max_tokens_per_candidate` truncation (toktok) applies to all.
Reranker request is part of the RECORD/REPLAY surface (hash by body).

---

## 6. Temporal constraint extraction

### 6.1 Resolution order (`search/retrieval.py:99-125`, `memory_engine.py:10360-10369`)

`enable_temporal_retrieval` false → None. Caller `temporal_window` → used verbatim (no
analysis). Else `extract_temporal_constraint_async` on a single-worker thread pool
(`temporal_extraction.py:39-50`), exceptions → None (`:110-121`).
Reference date = `question_date` as given (may be aware, any offset) else
`datetime.now(UTC).replace(tzinfo=None)` (naive UTC, `query_analyzer.py:27-35`). Windows are
computed in the reference date's own tz; naive windows are stamped UTC in the temporal SQL.

### 6.2 `DateparserQueryAnalyzer.analyze` (`query_analyzer.py:392-477`)

1. `extract_period(query.lower(), ref)` → tuple → window; `NO_TEMPORAL_CONSTRAINT` → None.
2. `_query_can_score(query)`: `[0-9]|<sorted English scoreable words>` on lower, or on the
   lower text with `[^a-z0-9]+` removed. False → None (skips dateparser).
3. `load()`; `_find_dates(query, settings={RELATIVE_BASE: ref, PREFER_DATES_FROM: past,
   RETURN_AS_TIMEZONE_AWARE: False})` = dateparser `preprocess_text` → `best_language` (own
   memoised copy of dateparser 1.5 `FullTextLanguageDetector`, `temporal_language_detection.py`)
   → `_ExactLanguageSearch.search_parse(language, text)` → `(text, date)` pairs.
   Locales: all ~205 unless `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES` (`config.py:825,5152-5156`).
4. Drop CJK-embedded matches; score with `_date_match_score` (ASCII-digit +100 unless the
   span's only number is one 4-digit integer and no scoreable word → 0; month +50; relative
   +50; weekday +30; period words +20; tokens are `[a-z0-9]+` of the lowered span); keep
   score > 0; `max` by `(score, len(span))` (first maximum wins on full ties).
5. Window = `[date 00:00:00.000000, date 23:59:59.999999]` (same tz-naive-ness as the date).

### 6.3 `extract_period` (`temporal_periods.py:75-234`) — port 1:1

`unicodedata.normalize("NFKC", q)`; CJK present → Chinese rules (drop) → else non-Chinese
rules in this exact order (first hit wins), all `re.IGNORECASE`, Unicode `\b`:
yesterday/ayer/ieri/hier/gestern/`вчера` (−1d) · `позавчера` (−2d) · today/hoy/oggi/aujourd'hui/
heute/`сегодня` · couple/few days|weeks|months ago (en, ru `пару|пары|пару дней/недель/месяцев
назад`, `несколько ... назад`) with fixed ranges (days 3..1 / 5..2; weeks 3..1 / 5..2;
months 90..30 / 150..60 days) · last week / la semana pasada / ... / letzte woche /
`(на) прошлой неделе` / `прошлая неделя` (Monday-based previous week) · last month (prev calendar
month) · last year · last weekend (Saturday logic `(weekday+2)%7`, ≤1 → +7) · month-name +
4-digit year for en/es/it/fr/de/ru (skipped when a 1–2 digit day precedes the month; year 0 →
`NO_TEMPORAL_CONSTRAINT`) · `_YEAR_ONLY_RE` (`in|during|...|im|während|jahr|в` + 4 digits not
followed by `[-/.]\d`) within `[max(1, ref.year-120), ref.year+20]` → whole year.

Note the query is lowered **before** NFKC (`query_analyzer.py:410` then `:229`).

### 6.4 Which dateparser features actually matter for ru/en/de

Because `_query_can_score` and `_date_match_score` only reward **ASCII digits** and
**English** words, a dateparser match contributes only if its span contains a digit or an
English scoreable word:
* ru/de word-only expressions (`вчера`, "gestern", "letzte Woche", `в прошлом месяце`) are
  either handled by `extract_period` or score 0 and are discarded — dateparser's ru/de
  vocabulary is irrelevant for them. ru/de expressions dateparser *does* matter for are those
  with digits: `5 марта`, "5. März 2024", "15.03.2024", `3 дня назад`, "vor 3 Tagen",
  `в 15:30`, "2024-06-10".
* English: weekday/relative/period phrases without digits do score: "last friday",
  "next week" (PREFER past), "this morning", "two weeks ago" (if dateparser parses number
  words), "tomorrow", "March 5th", "on the 21st", "10am".
* Language detection decides DMY vs MDY and the month-name dictionary. With all 205 locales a
  mixed or short query can be detected as an unrelated locale; restricting to `en,ru,de`
  removes that class (deliberate config deviation; must be applied to Python too when
  recording).

Go replacement (estimate, UNVERIFIED until a corpus diff exists): a search-and-parse over
en/ru/de covering ISO/numeric dates with locale date order, month names (ru genitive/
nominative, de with "5." ordinal), English weekday + last/next/this, "N unit(s) ago" /
`N ... назад` / "vor N ...", times of day, today/tomorrow/yesterday-type words for the
English scorer, PREFER_DATES_FROM=past semantics, and span selection matching dateparser's
split points closely enough that `(score, len)` picks the same date. ~1.2–2k Go LOC plus a
few hundred lines of tables. Worth evaluating first: the Go port
`github.com/markusmobius/go-dateparser` (UNVERIFIED: exists in my knowledge as a port of
Python dateparser with search support; version and fidelity vs dateparser 1.5 unknown).
`chinese_temporal_periods.py` (1845 lines) is dropped; keep `is_embedded_cjk_dateparser_match`
as a ~15-line function (it is called on every match, `query_analyzer.py:463`).
`TransformerQueryAnalyzer` (T5) is dead code for this deployment — drop.

---

## 7. Tags (`search/tags.py`, `search/tag_resolution.py`, `trigram.py`)

* Five modes; empty tags = no filter except `exact` (= untagged only).
  SQL (`build_tags_where_clause_simple`): any/all → `AND (tags IS NULL OR tags = '{}' OR tags
  &&|@> $n)`; strict → `AND tags IS NOT NULL AND tags != '{}' AND tags &&|@> $n`; exact →
  `AND (tags @> $n AND tags <@ $n)`; exact+empty → `AND (tags IS NULL OR tags = '{}')` with no
  bind. Group leaves the same without the leading `AND`, wrapped in parens; `and/or` join
  children with ` AND `/` OR ` in parens; `not` → `NOT <child>`; top level ` AND `-joined with
  leading `AND `; one bind per leaf, in tree order.
* Python mirrors `filter_results_by_tags` / `_match_group` used on graph results.
* JSON union `TagGroup = Leaf | And | Or | Not`, `left_to_right`: an object with `tags` is a
  leaf (extra keys ignored); `{"and": [...]}`, `{"or": [...]}`, `{"not": {...}}`. Leaf default
  `match="any_strict"`, `resolve="exact"`.
* Fuzzy resolution: casefold+strip, exact (case-insensitive) hit wins, else same-namespace
  (`partition(":")`) trigram similarity ≥ 0.45 sorted by score desc (stable, vocabulary order
  = `list_tags` count desc, tag asc), else the token itself. Rewrites: any → one union leaf;
  all → AND of `any`/`any_strict` leaves; exact → OR over the product of expansions dropping
  degenerate combos, >32 combos → 422.
  Go: `casefold` needs `golang.org/x/text/cases.Fold()` (`"ß".casefold()=="ss"`, reproduced);
  trigram words are `[^\W_]+` on `text.lower()` — Unicode letters/digits; `"İ".lower()` is two
  code points in Python (reproduced), Go `strings.ToLower` gives one.

---

## 8. Budgets and enrichment

* **Facts** (`fact_budget.py`): rank order; skip (not stop at) an oversized fact; ids missing
  from `text_by_id` skipped without counting; `max_tokens <= 0` → nothing; **floor**: when
  nothing fit, something was skipped and `max_tokens > 0`, return the first fact whole (over
  budget). The brief's property "token-budget selection never exceeds budget" is false in
  that case — state it as "exceeds only when exactly one fact is selected and it alone is
  over budget".
* **Chunks** (`memory_engine.py:11190-11300`): order = fact rank, observation placeholder
  expanded to its sources' chunk ids (dedup by `seen_chunk_ids`), stop at the first chunk that
  does not fit after inserting a `truncate_to_tokens(text, remaining)` prefix with
  `truncated=True` (break even if remaining == 0). Uses `top_scored` before the fact budget,
  so chunks are independent of `max_tokens`.
* **Source facts** (`source_facts.py`): per-observation budget when ≥0 (replaces the total),
  total budget otherwise, negative = unlimited; `truncated = bool(skipped - selected)`.
* **prefer_observations**: only if `observation` and a raw type requested; observations in
  `scored[:2*budget]`; drop world/experience whose id is in their `source_memory_ids`.
* **Entities**: map unit → `[{entity_id, canonical_name}]`, units with no entity omitted
  (`entities=None` on the fact); top-level `entities` dict keyed by canonical name in first-seen
  order (a later entity with the same canonical name but another id overwrites the key).
* Token counting: `count_tokens` = toktok `count` on `o200k_base` (exact BPE count,
  special-token literals tolerated, lone surrogates count as U+FFFD); Go needs an o200k BPE
  counter with identical counts (shared with retain — coordinate with that area).
* Output datetimes: `_iso_or_passthrough` → Python `isoformat()` (`2024-01-01T00:00:00+00:00`,
  microseconds only when non-zero) — not RFC 3339 `Z`.

---

## 9. Nondeterminism inventory (Python reference)

| # | Where | Effect | Mitigation |
|---|---|---|---|
| 1 | `pg/link_expansion.py:262-265` `all_ids` set → `sorted(score_map)` | graph ties (equal tanh/weights — very common) ordered by str hash → different graph ranks → different RRF → different final order between two Python processes | `PYTHONHASHSEED=0` for all recordings; Go cannot reproduce CPython set order → either compare graph tie groups as unordered **or** make Go tie-break by id and patch Python the same way in the harness (sitecustomize monkeypatch, recorded in `docs/deviations.md`) |
| 2 | `memory_engine.py:9875`, `api/http.py` `list(VALID_RECALL_FACT_TYPES)` | fact-type order when `types` omitted → tie order across fact types after the cross-type stable sort | always send `types` in corpus; Go uses a fixed order, record deviation (reproduced: frozenset order changes with `PYTHONHASHSEED`) |
| 3 | `ORDER BY embedding <=> $1 LIMIT n` (semantic arm, temporal pool, graph seeds) | equal distances cut by plan; HNSW approximate | `HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS` huge in exact mode; identical SQL text in Go; corpus without duplicate embeddings for exact gates |
| 4 | link-expansion CTEs `ORDER BY score DESC LIMIT $3` | small-integer entity counts tie at the cut | same; compare as sets at the cut boundary |
| 5 | temporal spreading neighbor query (no ORDER BY) + stable sort on propagated score | tie order = row order | same SQL; tie-tolerant compare |
| 6 | BM25 term selection reads `pg_stats` (ANALYZE) when >16 tokens | different tsquery | run `ANALYZE memory_units` before each recall phase in both runs, or set `HINDSIGHT_API_BM25_SELECTIVE_TERMS=false` in exact mode |
| 7 | `entity_map_for_units` UNION without ORDER BY | entity list order per fact, `entities` dict order | compare as sets; Go same SQL |
| 8 | `recall_observation_chunk_ids` orders only by observation | chunk order within an observation → which chunk gets truncated | tie-tolerant compare, or order-insensitive per observation |
| 9 | `link_expansion_timeout` 10 s fallbacks | entity arm dropped under load | exact mode: concurrency 1, generous timeout |
| 10 | clocks: `_recall_scoring_now` utcnow; `default_reference_date` now; `recall_id` time+uuid4 (logs only) | recency, temporal windows | libfaketime / injected clock; always pass `query_timestamp` in corpus |
| 11 | `MultiCrossEncoder` cooldown (`time.monotonic`) | member order after a failure | system-test only; inject clock |
| 12 | libm vs Go `math` (`tanh`, `log`, `exp`, `pow`) | ≤1 ULP score differences | 1e-9 tolerance; equal inputs give equal outputs within one implementation, so ties stay ties |
| 13 | trace timings | trace payload | strip durations before diff |

---

## 10. Go package design and LOC estimate

| Package | Responsibility | Python sources | Est. Go LOC |
|---|---|---|---|
| `internal/recall` | `Recall(ctx, req)` orchestration: validation, budget resolution, bank flags, stages 1–9, retries, semaphore, connection budget | `memory_engine.py` recall_async + `_search_with_retries` + helpers 1706-1980, `search/retrieval.py` | 1,300 |
| `internal/recall/fusion` | RRF, interleave, cap, boosted trim, stage-2 additive, boost parsing | `search/fusion.py`, `search/recall_boost.py`, `config._parse_strategy_boosts` | 300 |
| `internal/recall/scoring` | combined scoring, recency decay, calendar-period detection, proof norm, passthrough seeding | `search/reranking.py:1-334` | 250 |
| `internal/recall/budget` | fact / source-fact / chunk budget selection | `fact_budget.py`, `source_facts.py`, chunk loop | 200 |
| `internal/recall/trace` | tracer + trace models (only when `trace=true`) | `search/tracer.py`, `search/trace.py` (not read in detail here) | 600 |
| `internal/tags` | TagsMatch, TagGroup JSON union, SQL builders, Python-mirror filters, fuzzy resolution, trigram | `search/tags.py`, `search/tag_resolution.py`, `trigram.py` | 700 |
| `internal/store/pg/recall` | semantic+BM25 union SQL, BM25 term selection, temporal arm + coverage + spreading, link expansion (combined + observations), recall reads (chunks, sources, source facts, entity map) | `pg/recall.py`, `pg/link_expansion.py`, `sql/postgresql.py` arm builders, `db/ops_postgresql.py:1070-1357`, `db/ops.py:40-90,288-330`, recall bits of `pg/documents.py`, `pg/graph.py` | 1,500 |
| `internal/temporal` | `extract_period` (en/ru/de + es/it/fr words kept), scorer/prefilter, analyzer, en/ru/de date search replacement, CJK stub | `query_analyzer.py`, `temporal_periods.py`, `temporal_extraction.py`, `temporal_language_detection.py` (replaced) | 1,500–2,300 |
| `internal/rerank` | interface, rrf, Cohere-compatible client (siliconflow/cohere/openrouter), failover chain, listwise typesafe + decision-model reranker (on top of the decision-model client from the providers area) | `cross_encoder.py` subset, `search/decision_reranker.py` | 700 |
| `internal/pyfmt` (shared) | Python-compatible `str(float)`, `isoformat`, `fromisoformat`, Unicode `\w`/`\b` helpers, `lower`, `casefold`, banker's `round`, timedelta µs math | — | 350 |
| Tests | unit, differential-fuzz drivers, SQL goldens, arm replay | — | 3,000+ |

Production total ≈ 7.5–8.5k Go LOC (excluding the decision-model client, embeddings client and
tokenizer, which other areas own). Interfaces to agree with other areas: `Embedder.EmbedQuery`,
`tokens.Count/Truncate` (o200k), `store.Memories` (recall methods), `config.Bank` resolver,
`clock.Clock`.

Regex strategy for Go: do not translate Python patterns to RE2 literally. Either use
`github.com/dlclark/regexp2` (Unicode `\w`/`\b`, lookarounds) for the period rules and the
tokenizer, or hand-write the tokenizer (`unicode.IsLetter|IsDigit|IsNumber|'_'` vs Python's
`str.isalnum()`-based `\w`; note Python `\w` excludes combining marks Mn/Mc) and wrap each RE2
pattern with explicit boundary checks. Either way the fuzz gate below decides.

---

## 11. Equivalence tests / gates for this area

1. **Pure-function differential fuzz (byte-exact, level 4)** — Python driver imports the
   functions directly; Go fuzz (`go test -fuzz`) + `rapid`:
   `tokenize_query`, `sanitize_text`, `trigram_similarity`, `expand_token`,
   `resolve_tag_groups` (serialized), `build_tags_where_clause[_simple]`,
   `build_tag_groups_where_clause` (SQL + params), `filter_results_by_tags`,
   `_match_group`, `reciprocal_rank_fusion` / `interleave_fusion` (ids, ranks, `float64` bits),
   `boosted_rrf_score`, `additive_strategy_boost`, `trim_merged_candidates`,
   `_parse_strategy_boosts`, `compute_recency_decay`, `_spans_calendar_period`,
   `_recency_for_unit`, `apply_combined_scoring`, `_select_with_temporal_coverage`,
   temporal proximity/propagation, graph merge (`tanh`/max/sum/sort given rows),
   `select_facts_within_budget`, `select_source_facts_within_budget`,
   `_resolve_thinking_budget` (incl. banker's rounding), `_recall_scoring_now`,
   `extract_period`, `_query_can_score`, `_date_match_score`, `_entity_map_from_results`,
   `datetime.fromisoformat`, `isoformat`, `str(float)`.
2. **SQL golden diff**: the arm builders are pure string functions (`build_semantic_arm`,
   `build_bm25_arm`, `build_entity_expansion_cte`, `build_semantic_causal_cte`, the temporal
   arm f-strings). Generate Python SQL for a grid of (fact types, tags, tag groups, windows,
   min scores, text search on/off) and require Go's SQL text to be identical (whitespace
   included — cheapest way to guarantee identical plans).
3. **Arm replay on a frozen DB** (exact mode: `VECTOR_INDEX_MIN_ROWS` huge, concurrency 1,
   `PYTHONHASHSEED=0`, fixed `query_timestamp`, explicit `types`): per query, per fact type,
   per arm, ids + scores equal (scores 1e-9), with the tie-group canonicalization from
   section 9 applied identically to both sides.
4. **End-to-end recall over the corpus** (phase-3 gate): response JSON equal after
   canonicalization (UUID → ordinal labels, entity lists as sets, trace durations stripped,
   floats 1e-9); include `trace=true` runs to check RRF ranks and source ranks.
5. **Temporal corpus diff**: ≥2k queries (bank `family` queries, LoCoMo questions, synthetic
   ru/de/en date phrases × 20 reference dates incl. month/year ends and weekends) through
   Python `analyze()` with `QUERY_ANALYZER_LANGUAGES=en,ru,de` vs Go; 100% equal for
   `extract_period`-handled and no-signal queries; every dateparser-path mismatch listed in
   `docs/deviations.md`.
6. **Property tests**: RRF score multiset invariant under arm permutation (≤1e-15) but not
   order; budget selection never exceeds `max_tokens` unless exactly one fact is returned;
   `trim` is identity when `len <= cap`; passthrough seeding is monotone in RRF rank;
   `combined_score / ce_norm ∈ [(1-α/2)²(0.95), (1+α/2)²(1.05)]`; tags SQL and Python
   mirror agree on random tag sets (run the SQL against Postgres arrays).
7. **System tests** touching recall (siliconflow stub, typesafe pruning, failover to rrf,
   `RECALL_TRACE_RERANKER_PROVIDER`).

---

## 12. Things the brief should know (corrections / additions)

* RRF "independent of arm order" holds for score values only (section 4).
* Token budget can exceed the budget by design (floor rule, section 8).
* "Exact vector search on small banks" is not automatic: per-bank HNSW indexes exist from bank
  creation; use `HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS`.
* The 38 order-dependent places should include the graph-arm set sort and the frozenset
  fact-type default — both are hash-seed dependent, so Python-vs-Python determinism in
  phase 0 requires `PYTHONHASHSEED`.
* OpenRouter model id `openai/text-embedding-3-small` is not in `OpenAIEmbeddings.MODEL_DIMENSIONS`
  (`embeddings.py:1001-1005`), so unless `HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS` is set the
  server makes a startup probe embedding call (`input=["test"]`) to learn 1536, and does not
  select `cl100k_base` for input truncation. The probe must be in the recording.
* The openai Python SDK sends `encoding_format: "base64"` when the caller omits it and decodes
  float32 (`openai/resources/embeddings.py:106-120`, checked in a local openai 1.63.2; the
  version pinned by hindsight is UNVERIFIED). The Go embedder must send the same body for
  replay hashes to match and must decode base64 float32 → float64 the same way.
* System tests need the `siliconflow`, `typesafe` and `rrf` rerankers and the failover chain.
