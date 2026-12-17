# Phase 3 — Recall (Hindsight 1.3.0 → Go)

Status: planner's plan, 2026-12-03. Input: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12), inputs/research-digest.md, notes
`docs/research/01–17`. References like `05 §3.3` mean `docs/research/05-recall-search.md`, section 3.3;
`17 F6` is fact F6 from `docs/research/17-prod-facts.md`.

## 1. Goal and scope of the phase

Goal: the Go server answers `POST /v1/default/banks/{bank_id}/memories/recall` the same way Python 1.3.0 does:
on the same DB snapshot and the same query embeddings, the same list of facts in the same order,
the same scores (tolerance 1e-9), the same response JSON, and the same SQL text sent to Postgres. Recall is part
of the Hermes 1.2.4 prod path (D10; 15 §6 row 6), and its internal API is needed by consolidation (phase 4) and reflect
(phase 5) (05 §1).

The prod configuration the phase must reproduce first (17 §1, §3.3; 05 §0):
`types=[observation, world]`, `budget=mid` (thinking budget 300), `max_tokens=4096`,
`include={entities:null, chunks:null, source_facts:null}` (entities are turned off by an explicit `null`, 01 §5),
BM25 off (`ENABLE_TEXT_SEARCH=false` removes the BM25 branches from the SQL and shifts the parameter numbering, 05 §3.1),
reranker off via `ENABLE_RERANKING=false` with `RERANKER_PROVIDER=flashrank` (log: `Reranking
[rrf-passthrough]`, 17 §1), so the final order = RRF over {semantic, graph, temporal} → score from rank
`1 - 0.9·i/(n-1)` × recency/temporal/proof boosts → stable sort → token budget (05 §0, §5.3).

### 1.1 In scope

| Block | What exactly | Notes |
|---|---|---|
| Recall input | `recall_async`: `sanitize_text`, query truncation to 500 tokens, `types` default/validation, thinking budget resolution (fixed 100/300/1000, adaptive with banker's rounding), `reranker_max_candidates`, bank flags, `reranking` → `rrf` with the reranker off, semaphore, 3 retries on connection errors, 404 on a nonexistent bank, re-check of bank deletion on an empty result | 05 §2; 11 §2.2 |
| Semantic arm (+BM25) | SQL `UNION ALL` over fact types with inlined `fact_type` and `min_similarity` (Python `str(float)`), native BM25 (`ts_rank_cd`, `to_tsquery('english')`, threshold wrapper), `tokenize_query` (Unicode `\w`), IDF term selection via `pg_stats`, grouping rows by `source`, graph seeds | 05 §3.1; 16 §7 (`retrieval.py`) |
| Temporal arm | pool of 60 by window, selection with 10/8 bucket coverage, time proximity with `timedelta` arithmetic in microseconds, BFS spreading over links with causality boosts and 0.7 decay | 05 §3.2 |
| Graph arm | `LinkExpansionRetriever`: combined CTE (entity/semantic/causal) for world/experience, fused CTE for observation, timeout fallback, `tanh`/max merge, tag filter after the budget | 05 §3.3 |
| Merge and trim | RRF k=60, interleave (needed by consolidation), `cap_per_source`, `trim_merged_candidates` with strategy boosts, `HINDSIGHT_API_RECALL_STRATEGY_BOOSTS` | 05 §4 |
| Rerank | passthrough: `ENABLE_RERANKING=false` → `reranking="rrf"`; `RERANKER_PROVIDER=rrf` → the `cross_encoder` path through the `CrossEncoderReranker._rerank` wrapper (document text `"{context}: {text}"` with the prefix `[Date: %B %d, %Y (%Y-%m-%d)]`, `max_tokens_per_candidate` truncation via toktok, contextvar `_served_provider`, "all in [0,1]" vs sigmoid detection, unscored → 0.0, stable sort; no decision-model prune/dedup branches) with `RRFPassthroughCrossEncoder` (0.5, `served_provider="rrf"`); `min_scores.reranker` is not dropped for `rrf` (`rrf` ∉ `RANK_SCORE_PROVIDERS`) | 05 §5.1, §5.2, §5.4; 11 §2.2 |
| Combined score | `apply_combined_scoring` (rank seed, recency with calendar periods, temporal, proof), `apply_post_rerank_boost`, `min_scores` thresholds (inclusive), `prefer_observations` | 05 §5.3, §8; 11 §2.2 |
| Budgets and enrichment | fact budget (with the "floor" rule), chunks (slot order, token truncation, `break`), source facts, entities (dict by `canonical_name`), reads `recall_chunks`, `recall_observation_chunk_ids`, `recall_observation_sources`, `recall_source_facts`, `entity_map_for_units` | 05 §3.5, §8; 11 §2.2 |
| Tags | SQL builders, `TagsMatch`, `TagGroup` and fuzzy resolution are already done in phase 1 (`internal/tags`, P1.13, P1.28); phase 3 only calls them; its own: Python-mirror filters for graph (`filter_results_by_tags`, `filter_results_by_tag_groups`, `_match_group`) and the "SQL = mirror" check | 05 §7 |
| Query analyzer | `extract_period` (en/ru/de + es/it/fr words; Chinese rules are removed), `_query_can_score`, `_date_match_score`, CJK stub, language detection for {en, ru, de}, dateparser replacement for date search, day window `00:00:00`–`23:59:59.999999` | 05 §6; 15 §2 |
| Trace | `SearchTracer` always (phase metrics for the log line), full payload with `trace=true` with the same key set as in the OpenAPI schema | 16 §7 (`trace.py`, `tracer.py`) |
| Recall DB layer | execution in `QueryExecModeDescribeExec` (unnamed statement, the server infers parameter types, binary bind, like asyncpg describe-then-bind with `statement_cache_size=0`; custom plans), check of session GUCs (`hnsw.ef_search=200`, `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`), EXPLAIN test for per-bank HNSW use | 03 §6.2, §8 items 5–6; 05 §3 |
| HTTP | handler `POST …/memories/recall`, body with three states (`absent/null/value`) for `include.*`, defaults, validators (422/400), fields `rerank.{prune,dedup}` (present/null/absent, defaults from the bank config), 504 "Request timed out while searching memories…" on `TimeoutError`, 499 on client disconnect, the `metadata: dict[str,str]` → 500 rule, `RecallResponse` in pydantic field order with `null`; switching the recall route in phase 1's `splitproxy` to Go, and the recall SDK tests | 01 §1.3, §4.1, §4.5, §5; 05 §1, §2 step 11 |
| Internal API | `recall.Recall(ctx, Request, Options)` with the exact call shape of consolidation (`consolidator.py:3766-3810`: `fact_type=[observation]`, the source fact's `tags` with `tags_match="all_strict"` or empty tags with `any`, `budget=consolidation_recall_budget`, `max_tokens=consolidation_max_tokens`, `include_source_facts=True`, `max_source_facts_tokens`/`_per_observation` from the bank config (prod 4096/256), `reranking="interleave"`, `_connection_budget=1`, `_quiet`, `_query_embedding`) and reflect (`_connection_budget=1`, `_quiet`) | 05 §1; 17 §3.2, §3.3 |
| Harness | `hsrun recall-compare` (two servers on one DB), query corpus, snapshots, capture of the Postgres SQL log, Python oracle for pure functions | 14 §8.4, §9; 05 §11 |

### 1.2 Out of scope

- Real rerankers: the Cohere-compatible client (`siliconflow`/`cohere`/`openrouter`), the
  `MultiCrossEncoder` chain, `typesafe`/`decision_model` (05 §5.4). Only system tests need them (13 §1); the decision
  is in phase 5 (Appendix A, A7). `local`/`onnx`/`flashrank`/`jina-mlx`/`tei` and the rest are removed (05 §5.4).
- `store.full_recall` and the memories extension (returns `None` on Postgres), the knowledge-bank branch
  `documents_task`, `_candidate_embeddings` for decision-model dedup (11 §2.2; D9).
- Alternative BM25/vector backends, the Oracle fallback DRG-10599 (05 §3.1; D9).
- `TransformerQueryAnalyzer` (T5) and `chinese_temporal_periods.py` (1845 lines), except
  `is_embedded_cjk_dateparser_match` (05 §6.4).
- Recall MCP tools (phase 5), reflect's recall tools (phase 5); they use this phase's internal API.
- The embedding client and writing `llm_requests` are done by phase 2 (`internal/embeddings`, `internal/llmtrace`,
  phase-2-retain.md §3). Phase 3 only calls `EmbedQuery` with `input_type="query"` (11 §2.2), but **compares**
  the `llm_requests` rows recall writes (`operation=recall`, scope `embedding_query`; the only table
  prod still fills, 17 §3.9): the `llmtrace_diff` counter in G3-D.
- Lazy building of per-bank indexes (`VECTOR_INDEX_MIN_ROWS>0`, operation `vector_index_maintenance`) is
  out of the phase (03 §2.2); recall only reads what exists.
- Quality evaluations (BEIR, LoCoMo/AMB) are phase 6; on one snapshot with exactly matching answers they would give
  the same numbers by construction.

### 1.3 Hash seed and tie-break policy (required before any order comparison)

Without it the "same order" gates are meaningless: Python itself is nondeterministic (05 §9).

1. All Python runs use `PYTHONHASHSEED=0` (14 §9).
2. **Phase 0 reference patch RP-3, graph part (D5; phase-0-harness.md, row RP-3).** Phase 3 introduces no separate
   patch id. The graph arm builds `seed_ids = list({…})` and `score_map` over a `set` of string ids
   (`pg/link_expansion.py:203`, `:262-268`); the order of equal scores depends on the hash seed (reproduced with
   `PYTHONHASHSEED=1,2,3`, 05 §9 item 1). The tie-break key is **content-based and stable across DBs**, not the id: ids
   are random UUIDs (14 §0, §5), and phases 2 and 4 compare Python and Go on different DBs, where recall inside consolidation
   ends up in prompts (05 §1). The key is `graph_tie_key = (text, fact_type, occurred_start ISO | "", mentioned_at
   ISO | "", id)`; `id` is the last resort, the corpus never reaches it (the bank has no duplicate texts, 14 §9).
   The patch (harness only, `harness/pyref/patches/recall_ties.py`, loaded through `sitecustomize`,
   `reference/` is not changed) replaces the retriever method with a copy in which seeds are ordered by the seed row's
   `graph_tie_key`, and `score_map` is built from `sorted(all_ids, key=graph_tie_key(row_map[id]))`. Go does the same:
   content key ascending, then a stable sort by descending score. If phase 0 framed RP-3
   differently, P3.0 brings the RP-3 row in `docs/deviations.md` to this key (one entry for all phases).
   Prod consequence: prod Python runs without `PYTHONHASHSEED` (17 §1), so the order of equal scores there is random in every
   process; Go's order is one of the possible ones, no observable regression.
3. The order of fact types when `types` is absent (`list(VALID_RECALL_FACT_TYPES)`, frozenset,
   `response_models.py:22`; 05 §9 item 2; 11 §2.2): Go uses the order CPython 3.12.3 gives with
   `PYTHONHASHSEED=0`; it is measured in P3.0 and fixed as a constant with a test. Hermes always sends `types`
   (15 §6), so the prod path does not depend on this.
4. **Recall SQL tie-breaks follow rule RP-3h (`docs/deviations.md`, row RP-3h; reference patch
   `harness/refpatch/08-rp3-recall-sql-ties.patch`).** The phase 0 gates on the Mac showed that without it the `LIMIT`
   of four graph expansion CTEs (`entity_expanded` and `semantic_expanded` in `_expand_combined`,
   `observation_entity_expanded` and `semantic_expanded` in `expand_observations`) and the LATERAL temporal spreading
   `ORDER BY ml.weight DESC LIMIT 10` leave a subset of equal candidates in heap/plan order (S21a, L01;
   evidence for patch 08 in `phase0-gate.sh --proof`, P0.27). Go implements rule RP-3h always (phase 3,
   consolidation in phases 2/4, prod), with no "as in 1.3.0" mode: CTE: `ORDER BY score DESC, text COLLATE "C",
   occurred_start NULLS FIRST, mentioned_at NULLS FIRST, id`; LATERAL: join `memory_units mt` and `ORDER BY
   ml.weight DESC, mt.text COLLATE "C", mt.fact_type, mt.occurred_start NULLS FIRST, mt.mentioned_at NULLS FIRST,
   ml.link_type, ml.to_unit_id`. The phase 3 reference runs with the full set of phase 0 patches (01–08, `applied.lock`),
   without `--without 08`; the P3.4/P3.5 SQL goldens are generated on it, so Go's SQL text is compared with the
   patched one. The other `ORDER BY … LIMIT` without a tie-break (semantic arm `ORDER BY embedding <=> $1 LIMIT n`:
   RP-3f orders what is already selected; the temporal pool; causal CTEs `DISTINCT ON … ORDER BY mu.id`; the cap
   `ORDER BY ue_target.unit_id DESC LIMIT 200`) are not patched: they are made deterministic by Python and Go querying
   **one Postgres instance with the same data**, with the same SQL text and custom plans (§5, G3-D).
   Prod consequence (row RP-3h): Go in prod keeps the content-first subset of equal candidates, not the
   heap order; the extra sort keys cost an incremental sort over groups of equal values.
5. All sorts in Go are `slices.SortStableFunc` with the same key; Python `sorted(..., reverse=True)` keeps
   the original order of equal values, the Go comparator is written as `cmp.Compare(b.k, a.k)` without inverting stability
   (14 §11 rule 1). Python dicts with insertion order become an ordered slice next to a map (14 §11 rule 2).
6. Time: the corpus almost always passes `query_timestamp`; the other queries run under a frozen clock
   (`internal/clock` reads the harness clock file, 14 §11). `_recall_scoring_now` in Go is computed once per
   request (in Python four times, difference ≪1e-9; 11 §2.2, §4).
7. The RRF sum is computed in arm order (05 §4); transcendental functions (`tanh`, `log`, `exp`, `pow`) may
   differ from libm by 1 ULP (05 §9 item 12); measured in G3-A. The reference for all byte comparisons is
   Python on **Linux/glibc** (as in prod); macOS libm is not taken as the reference.
8. Bank caches. The `bank_info` (30 s) and `bank_aliases` (10 s) caches live on `time.monotonic()`
   (`bank_stats_cache.py:63`), which libfaketime does not freeze (14 §0): without TTL=0, whether `banks`/
   `bank_aliases` reads appear in the SQL log depends on the real time between requests. All `recall-E*` profiles set
   `HINDSIGHT_API_BANK_INFO_CACHE_TTL_SECONDS=0`, `HINDSIGHT_API_BANK_ALIAS_CACHE_TTL_SECONDS=0`,
   `HINDSIGHT_API_BANK_STATS_CACHE_TTL_SECONDS=0`; Go reads the same keys (phase 1's `internal/banks` caches).

## 2. Prerequisites

From phase 0 (phase-0-harness.md §1):
1. The reference Python 1.3.0 venv from the prod freeze (17 F1, Appendix A): Python 3.12.3, **dateparser 1.5.1,
   regex 2026.11.25**, toktok-rs 0.5.0, openai 3.60.0. The oracle checks the versions at startup. Postgres 18.7 +
   pgvector 0.8.7, as on familyclaw (17 §2).
2. `hsreplay` (embeddings by text, base64 as is, 14 §7.4), `hsrun`, the clock file, env profiles
   `exact`/`prod` (14 §9), gates H1–H8 green.
3. `tools/pyoracle` with an extensible function registry (phase-0-harness.md §1.1); phase 3 adds its own
   functions to it.
4. The phase 0 corpus: ru/de/en synthetic data, a LoCoMo slice, a private copy of `family` outside git (`corpus/private/`).
   Phase 3 needs recordings **with consolidation enabled** (recall reads `observation`); if phase 0 recorded
   without it, P3.7 adds them (OpenRouter key, live `gpt-6-luna` calls; substep P3.7b with its own token budget).
4a. Phase 0's `harness/pg/postgresql.exact.conf` (P0.3: `synchronize_seqscans=off`,
   `max_parallel_workers_per_gather=0`, `autovacuum=off`, `jit=off`, timeouts 0) and the UUID permutation tool
   from phase 0's H4 (14 §12).

From phase 1 (D2 and the foundation):
5. `internal/pyfmt` (float `repr`, `isoformat`, banker's rounding, code point slices),
   `internal/pyre` (Unicode `\w`/`\b`/`\d`, `lower`, `casefold`, **`SubNonWord` for `tokenize_query`**, P1.7),
   `internal/pyiso` (3.12.3 `datetime.fromisoformat` and the three `Z` handlings, P1.8), `internal/pyjson`,
   `internal/tokenizer` (o200k_base, `Count`/`Truncate` like toktok, 15 §1), **`internal/tags`** (SQL builders,
   `TagsMatch`, `TagGroup`, fuzzy resolution and trigrams, P1.13, P1.28), with zero differential
   mismatch (G1.1). Phase 3 does not rewrite them; a defect found in them is fixed in the phase 1 package with a
   G1.1 rerun.
6. Schema bootstrap; a pgx pool with session GUCs (03 §6.2) and **no named statement cache**; the HTTP skeleton
   (router, binder with `absent/null/value`, 422 in FastAPI form, response encoder with `null`); banks
   (`_require_bank_exists`, the bank config resolver with env defaults `enable_text_search`,
   `enable_reranking`, `enable_graph_retrieval`, `enable_temporal_retrieval`, `recall_*`; `bank_info`/
   `bank_aliases` caches with TTL keys); `list_tags` (needed by fuzzy tag resolution, 05 §2 step 8); `tools/splitproxy`
   (P1.32), where recall still goes to Python. The SQL text of these statements was not checked by gates in phase 1; grid C
   (P3.5) does that.

From phase 2 (only the providers track, not all of retain):
7. `internal/embeddings` (openai/openrouter, `encoding_format:"base64"`, float32 → float64, 08 §9) and
   `internal/llmtrace` (the `llm_requests` row with scope `embedding_query`, 17 §3.9). If phase 3 starts earlier
   (Appendix A, A1), these two packages become the first task of phase 2's track B.

External resources: the OpenRouter key, only to record embeddings of new corpus queries (P3.7, P3.8); a copy of
the `family` bank and SSH to familyclaw, only for MAC-ONLY tasks.

## 3. Go packages and line estimate

Production Go without tests. The shared packages of phases 0–2 (`pyfmt`, `pyre`, `pyjson`, `tokenizer`, `clock`,
`embeddings`, `llmtrace`) are not counted, except explicit additions.

| Package | Responsibility | Python sources | Go LOC | Basis |
|---|---|---|---|---|
| `internal/recall` | `Recall` (input, validation, budget, flags, semaphore, retries), stages 1–9 of `_search_with_retries`, types `RetrievalResult`/`MergedCandidate`/`ScoredResult`/`ArmScores`, options for consolidation/reflect | `memory_engine.py:9727-11714`, ME 1706-1980, `search/retrieval.py`, `search/types.py` | 1 400 | 05 §10 (1 300); 16 §7 (`types.py` ~120) |
| `internal/recall/fusion` | RRF, interleave, cap, boosted trim, stage-2 additive, boost parsing | `search/fusion.py`, `search/recall_boost.py`, `config._parse_strategy_boosts` | 300 | 05 §10 |
| `internal/recall/scoring` | combined scoring, recency (calendar periods), proof norm, passthrough rank seed | `search/reranking.py:1-334` | 250 | 05 §10 |
| `internal/recall/budget` | fact budget, source facts, chunk loop | `fact_budget.py`, `source_facts.py`, ME 11190-11300 | 200 | 05 §10 |
| `internal/recall/trace` | `SearchTracer` (phases_only and full), trace models | `search/tracer.py`, `search/trace.py` | 480 | 16 §7 (30 + 450) |
| `internal/tags` (additions) | Python-mirror filters `filter_results_by_tags`/`filter_results_by_tag_groups`/`_match_group`; builders, `TagGroup` and fuzzy are phase 1 (P1.13, P1.28) | `search/tags.py` (part) | 200 | 05 §10 (700) minus the phase 1 package |
| `internal/store/pg` (`recall.go`, `recall_temporal.go`, `link_expansion.go`, `recall_reads.go`, `bm25_terms.go`) | SQL of the arms and recall reads, verbatim; execution in the mode without a statement cache | `pg/recall.py`, `pg/link_expansion.py`, `sql/postgresql.py`, `db/ops_postgresql.py:1070-1357`, recall parts of `pg/documents.py`, `pg/graph.py` | 1 500 | 05 §10 |
| `internal/temporal` | `ExtractPeriod`, `QueryCanScore`, `DateMatchScore`, CJK stub, `Analyze`, `BestLanguage` for {en, ru, de} | `temporal_periods.py`, `query_analyzer.py`, `temporal_language_detection.py`, `search/temporal_extraction.py` | 850 | 05 §10 (part of 1 500–2 300); 15 §2 (~150 for `best_language`) |
| `internal/temporal/dateparse` | en/ru/de date search and parsing with `PREFER_DATES_FROM=past` (a go-dateparser wrapper + 1.5.x patches **or** own code; P3.14 decides) | dateparser 1.5.1 `search`, `freshness_date_parser` | 400–1 500 | 15 §7 |
| `internal/rerank` | interface, `rrf` passthrough, the `CrossEncoderReranker._rerank` wrapper without decision-model prune/dedup (document text with date, toktok truncation, `served_provider`, [0,1]/sigmoid normalization, unscored → 0.0), accepting disabled providers in the config | `cross_encoder.py:1189-1224`, `search/reranking.py:323-599`, ME 1858-1867 | 320 | 05 §5.1, §5.2 (a subset of the 700 in 05 §10) |
| `internal/pyfmt` (additions) | `timedelta` arithmetic in µs with half-even rounding, `ReprFloatList` (`str(list[float])` for `$1::vector`), inline `str(float)` in SQL if not there yet; `fromisoformat` comes from `internal/pyiso`, `tokenize_query` from `pyre.SubNonWord` (phase 1) | — | 100 | 05 §1, §3.1, §3.2; `memory_engine.py:10505` |
| `internal/httpapi/handlers` (recall) | `POST …/memories/recall`, `RecallRequest` with three states (incl. `rerank.{prune,dedup}`), defaults, validators, 504/499/500, `RecallResponse`/`MemoryFact`/trace models in pydantic order | `api/http.py:611-724`, `:5547-5640`, `response_models.py:357-490` | 450 | 01 §4.1, §4.5 |
| **Total production** | | | **≈ 6 450–7 550** | |
| Go tests | ported tables, fuzz drivers, SQL goldens, rapid, PG integration | | ≈ 3 500 | 05 §10 (3 000+) + goldens |
| Tools | `hsrun recall-compare` (Go, ≈1 000: two Python processes in `--self`, `--go-self`, counters `deviated_requests`/`llmtrace_diff`, byte comparison with float normalization), `tools/pyoracle` functions and generators of SQL goldens (grids A–C)/corpus (Python, ≈900) | | ≈ 1 900 | 14 §11; 05 §11 |

### 3.1 Effort re-estimate

The source document: phase 3 = 0.5–1 week, no separate line estimate. Per the notes this is too low: in effort
by 6–12× (≈30 agent-days versus 2.5–5), in calendar time by 3–6× (≈3 weeks with three sessions, ≈6 weeks with one
session). Reasons:

- Code volume: 05 §10 gives 7.5–8.5k lines of production code for recall alone; after moving out the real rerankers
  (−580), recounting trace per 16 §7, moving tags/`fromisoformat`/`tokenize_query` into phase 1 packages (−600) and
  adding the `_rerank` wrapper for E4 (+200), ≈6.5–7.6k remain, plus ≈3.5k of tests and ≈1.9k of tools.
- Replacing dateparser is an unknown: go-dateparser follows dateparser 1.4.3, while prod runs 1.5.1,
  where `search_dates` changed a lot (15 §2; 17 §2); our own search is 1.2–2k lines plus tables (05 §6.4),
  a full port 3–5k (15 §2). P3.14 is time-boxed (1 agent-day); P3.15+P3.16 are planned along path B:
  **≥5 agent-days** (path A: 3).
- The Python reference is nondeterministic (hash seed in the graph arm and the frozenset of types, LIMIT without tie-breaks, bank caches
  on the real monotonic clock; 05 §9, 14 §0): it needs a reference patch, a Python×2 check in two processes and a "two
  servers on one DB" harness (P3.0, P3.9). The original estimate does not have this.
- The gates require a differential date corpus of 5k queries (15 §7 item 3), SQL goldens (05 §11 item 2) and an
  EXPLAIN test (03 §12); these are separate tasks, not a "check at the end".
- The first end-to-end run with zero mismatches on ≥600 queries exposes defects in all the earlier
  components: a separate buffer P3.24 (2 agent-days) is reserved for that between P3.17–P3.23 and P3.21.

Sum of the §4 tasks: **≈ 30.5 agent-days sequentially** on path B (≈ 28.5 on path A); 25 tasks of 0.5–2.5 days.
This is the same pace as in the phase 2 plan (≈600 lines of code+tests per agent-day). Tracks P (pure functions P3.1–P3.3),
S (SQL and arms P3.4–P3.6, P3.10–P3.11), T (dates P3.12–P3.16) and H (corpus and harness P3.7–P3.9) are independent of each
other until P3.17; P3.17 is checked without the dateparser-path rows, so track T is only needed by P3.24. With three
parallel sessions the critical path is P3.0 → P3.4 → P3.5 → P3.10 → P3.11 → P3.17 → P3.18 → P3.23 →
P3.24 → P3.21 → P3.22 ≈ 14 agent-days; track T (P3.0 → P3.12 → … → P3.16 ≈ 9 agent-days on path B) runs
in parallel and finishes before P3.24. Total **≈ 3 calendar weeks with three sessions**. The prod-path milestone
M3a (§5.2) saves ≈3 agent-days: the BM25 variant (E3), trace (P3.20) and the `_rerank` wrapper for E4 (P3.23)
move to M3b; tags stay in M3a (consolidation calls recall with `all_strict`).

Phase total: **≈7.0k lines of Go (range 6.5–7.6k) + ≈3.5k lines of tests + ≈1.9k lines of tools;
≈30 agent-days (28.5–30.5); ≈3 calendar weeks with three sessions** versus the original 0.5–1 week.

## 4. Tasks

Conventions for the check commands:
- `HS_ORACLE=1` enables tests against `tools/pyoracle` in the reference venv (phase-0-harness.md §1.1);
  `HS_ORACLE_CASES` is the number of random cases per function (100000 by default in the gates).
- `HS_PG_URL` is the harness Postgres (PG 18.7 + pgvector 0.8.7); `HS_SNAPSHOT=<name>` is a snapshot from P3.7/P3.8.
- Floats in pure functions are compared bit by bit (`math.Float64bits`); a tolerance of 1e-12 (relative) only for functions
  from `internal/recall/scoring/ulp_allow.txt` (those calling `tanh`/`log`/`exp`/`pow`), with a case count.
- Each task adds its rows to `docs/deviations.md` before its check accepts a mismatch (D12).
- The `recall-compare` checks in P3.17–P3.20 and P3.23 run with `--exclude analyzer_path=dateparser` (the Python
  analyzer stage from the P3.12 oracle): until P3.16 Go gives no window on these rows. The full corpus without the exclusion is
  P3.24 and the gates (P3.21).

Dependencies: P3.0 → everything else. The tag SQL builders grid A (P3.4) needs come from phase 1 (P1.13),
so P3.4 does not depend on P3.3. Track P: P3.1 → P3.2; P3.3 is independent. Track S: P3.4 → P3.5 → P3.6;
P3.10 ← {P3.4, P3.7}; P3.11 ← {P3.3, P3.5, P3.10} (mirror tag filters in graph). Track H: P3.7 → P3.7b →
P3.9; P3.8 ← P3.7. Track T: P3.12 → P3.13 → P3.14 → P3.15 → P3.16. They converge: P3.17 ← {P3.1, P3.2, P3.5 (grid C),
P3.9, P3.11, P3.12, P3.13} (P3.17's check excludes the dateparser-path rows, so it does not need P3.14–P3.16);
P3.18 ← {P3.3, P3.17}; P3.19 ← P3.17; P3.20 ← P3.17; P3.23 ← P3.17; P3.24 ← {P3.16, P3.18, P3.19, P3.20, P3.23};
P3.21 ← P3.24 (and everything except P3.8); P3.22 ← {P3.8, P3.21}.

### P3.0 Preflight check, tie-break patch, oracle registry — CLOUD-OK, 1 agent-day
- What: (1) `scripts/p3/preflight.sh`: venv versions (Python 3.12.3, dateparser 1.5.1, regex 2026.11.25,
  toktok-rs 0.5.0), PG 18.7/pgvector 0.8.7, reference platform Linux/glibc, presence of the packages from §2;
  (2) the graph part of patch RP-3 with the content key (§1.3 item 2) and its test; (3) measuring `list(VALID_RECALL_FACT_TYPES)`
  with `PYTHONHASHSEED=0` → constant `internal/recall/facttypes.go`; (4) registering in `tools/pyoracle` the functions
  from 05 §11 item 1 (skeletons; tasks P3.1–P3.13 add the bodies); (5) rows P3-D4, P3-D5 in `docs/deviations.md`
  (the RP-3 row of the "Reference patches" section is brought to the content key); (6) preloading the FlashRank model
  (`ms-marco-MiniLM-L-12-v2`) into a pinned directory `$HS_CACHE/flashrank`: the `recall-E1/E2/E3/E5` profiles point
  `HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR` at it, preflight fails if the model is missing (otherwise the E1 Python server
  downloads the model at startup; in a sandbox without network access it will not come up, 17 F10, §6; `cross_encoder.py:1286-1300`);
  if the sandbox cannot get the model at all, the Python side of E1/E2/E3/E5 goes MAC-ONLY, and this is written in the report.
- Input: 05 §9, §11; 14 §9; D5; phase-0-harness.md §1.1.
- Output: `harness/pyref/patches/recall_ties.py`, `harness/pyref/patches/test_recall_ties.py`,
  `tools/pyoracle/recall/__init__.py`, `internal/recall/facttypes.go`, `scripts/p3/fetch-flashrank.sh`.
- Check: `scripts/p3/preflight.sh` → exit code 0; `python -I harness/pyref/patches/test_recall_ties.py
  --snapshot <any phase 0 corpus DB with semantic links>` runs the graph arm on ≥100 queries with
  `PYTHONHASHSEED=0,1,2,3` with the patch and on a copy of the same DB with permuted UUIDs (the H4 tool); the outputs,
  translated into content labels, are identical (without the patch the same test must find ≥1 mismatch, otherwise the test is not
  sensitive); `HS_ORACLE=1 go test ./internal/recall -run TestDefaultFactTypeOrder -count=1` is green.

### P3.1 Recall types and merging — CLOUD-OK, 0.75 agent-day
- What: structs `RetrievalResult`, `ArmScores`, `MergedCandidate`, `ScoredResult` with neutral 0.5
  (16 §7 `types.py`); RRF k=60 with positional arm names and the rank of a duplicate overwritten; interleave
  (`rrf_score = n - pos`); `cap_per_source`; `trim_merged_candidates` (identity when `len <= cap`, otherwise
  a stable in-place sort); `boosted_rrf_score`, `additive_strategy_boost`, parsing of
  `RECALL_STRATEGY_BOOSTS` (05 §4).
- Input: 05 §4; 16 §7.
- Output: `internal/recall/types.go`, `internal/recall/fusion/*.go`.
- Check: `HS_ORACLE=1 go test ./internal/recall/fusion -run 'TestOracle|TestPorted|TestProp' -count=1`:
  0 mismatches (ids, ranks, `*_rank`, float64 bits); ported tables `tests/test_fusion_cap.py` (6),
  `test_interleave_fusion.py` (5), `test_recall_boost.py`, the pure part of `test_recall_boost_pipeline.py`;
  rapid: the multiset of RRF scores does not depend on arm permutation (|Δ| ≤ 1e-15), trim is the identity when
  `len <= cap`.

### P3.2 Scores, budgets, time — CLOUD-OK, 0.75 agent-day
- What: `apply_combined_scoring` (rank seed `1 - 0.9·i/max(1,n-1)`, recency with calendar periods,
  `compute_recency_decay` linear/exponential/none, proof norm, multiplication order), `apply_post_rerank_boost`,
  `min_scores` filters (inclusive), `_resolve_thinking_budget` (fixed/adaptive with banker's rounding,
  clamp [20, 2000]), `_resolve_reranker_max_candidates`, `select_facts_within_budget` (skip, floor),
  `select_source_facts_within_budget`, the chunk loop as a pure function, `_recall_scoring_now` (time parsing is
  phase 1's `internal/pyiso`); `pyfmt` additions: `timedelta` in microseconds (`total_seconds = float64(us)/1e6`, division by 2
  with half-even on µs), `ReprFloatList` for `$1::vector` (`str(query_embedding)`, `memory_engine.py:10505`).
- Input: 05 §2 steps 9–10, §3.2 (time arithmetic), §5.3, §8; 11 §2.2.
- Output: `internal/recall/scoring`, `internal/recall/budget`, `internal/pyfmt/{timedelta,reprlist}.go`.
- Check: `HS_ORACLE=1 go test ./internal/recall/scoring ./internal/recall/budget ./internal/pyfmt -run
  'TestOracle|TestPorted|TestProp' -count=1`: 0 mismatches; cases from `ulp_allow.txt` are printed as a counter
  (if >0, row P3-D11); ported `test_combined_scoring.py` (41), `test_recall_budget_config.py` (26),
  `test_fact_budget_selection.py` (10), `test_recall_scoring_time.py` (6), the pure parts of
  `test_recall_min_score.py` (14) and `test_reranker_score_normalization.py` (9) (13 §7); rapid: the budget
  is exceeded only when exactly one fact is selected (05 §8), `combined/ce_norm` within 05 §11 item 6.

### P3.3 Tags: mirror filters — CLOUD-OK, 0.5 agent-day
- What: `filter_results_by_tags`, `filter_results_by_tag_groups`, `_match_group` on top of phase 1's `internal/tags`
  types (`TagsMatch`, `TagGroup`, builders and fuzzy resolution are already there: P1.13, P1.28; not rewritten here).
- Input: 05 §7; 16 §7 (`retrieval.py`: Unicode `\w`).
- Output: `internal/tags/mirror.go`.
- Check: `HS_ORACLE=1 go test ./internal/tags -run 'TestOracleMirror|TestPorted' -count=1`: 0 mismatches on
  100k cases (filter results for all 5 modes and group trees);
  `HS_PG_URL=… go test ./internal/tags -run TestPropSQLMatchesMirror -count=1`: on 10k random tag
  sets the SQL predicate in Postgres and the Go mirror give the same set (05 §11 item 6).

### P3.4 SQL builders A and the SQL golden generator — CLOUD-OK, 1 agent-day
- What: a Python generator `tools/pyoracle/gen_recall_sql.py`: it calls the real recall functions with
  a **fake asyncpg connection** that records `(sql, args)` and returns canned rows; this way
  both the pure builders (`build_semantic_arm`, `build_bm25_arm`) and the f-strings inside `pg/recall.py` are captured.
  Grid A, ≥1 000 combinations: fact type subsets × `tags`/`tags_match` × `tag_groups` × window
  `created_after/before` × `min_scores.semantic/keyword` × text search on/off × graph on/off (affects
  `semantic_fetch`). Go: semantic and BM25 builders (+threshold wrapper; the tag parts are phase 1's `internal/tags`
  builders), the parameter layout with and without BM25 (`$3` limit vs `$3` tags), `tokenize_query` via
  phase 1's `pyre.SubNonWord` (no implementation of its own), tsquery text `" | ".join(tokens[:16])`, the term selection SQL over
  `pg_stats`, the SQL of the temporal pool and BFS neighbours.
- Input: 05 §3.1, §3.2; 03 §6.2 (native BM25).
- Output: `tools/pyoracle/gen_recall_sql.py`, `testdata/recall/sql/a/*.json`, `internal/store/pg/recall.go`,
  `internal/store/pg/recall_temporal.go` (SQL text only), `internal/store/pg/bm25_terms.go`.
- Check: `python -I tools/pyoracle/gen_recall_sql.py --grid a --out testdata/recall/sql/a && git diff
  --exit-code testdata/recall/sql/a` (goldens are reproducible); `go test ./internal/store/pg -run
  TestRecallSQLGolden/a -count=1`: byte equality of the text and the parameter JSON on all combinations;
  `HS_ORACLE=1 go test ./internal/store/pg -run TestOracleTokenizeQuery -count=1` calls the phase 1 function
  (`pyre.SubNonWord` + split), 0 mismatches on 100k random Unicode strings (Cyrillic, umlauts,
  combining marks, emoji); goldens generated with and without the active set of reference patches are equal
  (§1.3 item 4).

### P3.5 SQL builders B and C: graph, enrichment reads, bank statements — CLOUD-OK, 1.5 agent-days
- What: `_expand_combined` (entity/semantic/causal CTE, `per_entity_limit=200` inlined, fallback without the entity CTE
  on timeout), fused CTE for observation (comments in the SQL are carried over verbatim: the plan depends on them,
  05 §3.3 item 4), `_find_semantic_seeds`; reads `recall_chunks`, `recall_observation_chunk_ids`,
  `recall_observation_sources`, `recall_source_facts`, `entity_map_for_units`, `get_memories`,
  `visible_document_ids`. Grid B, ≥1 000 combinations (fact type × window × budget × fallback × seed set).
  Grid C (≥100 combinations): statements recall executes but whose code was written in phase 1:
  `_require_bank_exists`, bank config resolution, `_raise_if_bank_deleted`, the alias probe
  (`get_bank_profile_if_exists`), `list_tags(limit=5000)` for fuzzy tags (05 §2 steps 7, 8, 13; 16 §2). Editing
  SQL in phase 1 packages is allowed provided the phase 1 gates are rerun (`make gate-p1-cloud`).
- Input: 05 §2, §3.3, §3.5; 16 §2.
- Output: `testdata/recall/sql/{b,c}/*.json`, `internal/store/pg/link_expansion.go`, `internal/store/pg/recall_reads.go`,
  if needed, edits to `internal/banks`/`internal/store/pg/banks.go`.
- Check: as in P3.4 with `--grid b`, `--grid c` and `TestRecallSQLGolden/{b,c}`; with edits to phase 1 code,
  `make gate-p1-cloud` green.

### P3.6 pgx execution mode, session GUCs, EXPLAIN test — CLOUD-OK, 0.75 agent-day
- What: recall queries go through phase 1's shared pool, but with the `QueryExecModeDescribeExec` mode passed
  as a query argument: unnamed statement, Parse without types → Describe → Bind with the types the server inferred
  (binary format for known types), a custom plan with `bank_id` bound, the same as asyncpg with
  `statement_cache_size=0` (03 §6.2). Phase 1's `QueryExecModeExec` does not fit: it sends parameters as text without
  describe, and the log's `parameters:` then holds the client string, not the output of the type's function (this breaks the
  `(text, parameters)` comparison in G3-D). A mode test; a parameter type OID test; a session GUC test;
  an EXPLAIN test with a negative control.
- Input: 03 §2.2, §6.2, §8 items 5–6, §12; 05 §3.
- Output: `internal/store/pg/recall_exec.go`, `internal/store/pg/recall_plan_test.go`.
- Check: `HS_PG_URL=… go test ./internal/store/pg -run
  'TestRecallUsesPerBankIndex|TestRecallSessionGUCs|TestRecallUnnamedStatements|TestRecallParamOIDs' -count=1`:
  (a) a bank with per-bank HNSW (`VECTOR_INDEX_MIN_ROWS=0`), 5 000 rows in it and 20 000 in other banks:
  `EXPLAIN (FORMAT JSON)` of the semantic arm through the pool in working mode contains `idx_mu_emb_worl_<uid>`;
  the same query as `PREPARE` + `SET plan_cache_mode=force_generic_plan` does **not** use the index (otherwise the test
  is not sensitive, and it fails); (b) `SHOW` on a pool connection: `hnsw.ef_search=200`,
  `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`, `jit=off`; (c) with `log_statement=all`
  the Go recall statements in the log are `execute <unnamed>`, not a single named one; (d)
  `TestRecallParamOIDs`: for every statement from goldens A–C the parameter type OIDs from `pgconn.Prepare("")`
  equal the OIDs asyncpg sees (`(await conn.prepare(sql)).get_parameters()` via the oracle).

### P3.7 Public query corpus and snapshots — CLOUD-OK (D13: P3.7b without a key; real embeddings of new texts only within the budget), 1 + 0.5 agent-days
- What: the generator `tools/recallcorpus/gen.py` (fixed seed) → `testdata/recall/queries/public.jsonl`:
  ≥600 base queries (LoCoMo questions on the slice; ru/de/en synthetic data, of which ≥200 with dates, ≥50 longer than 500
  tokens, ≥20 with edge Unicode/control characters, ≥10 without word characters → 422, ≥5 to a
  nonexistent bank → 404); a variant matrix: profile `hermes` (body from 15 §6 row 6) for all,
  profile `sdk-default` (without `include` and `types`) for all, a sample of ≥1 500 variants: `budget` low/high,
  `max_tokens` ∈ {1, 50, 300, 4096}, `include.entities/chunks/source_facts`, `prefer_observations`,
  `min_scores`, all 5 `tags_match`, `tag_groups` (incl. fuzzy), `temporal_window`, `query_timestamp`
  naive/aware/`Z`, `trace=true` (~10%), `rerank.{prune,dedup}` present/null/absent, `min_scores.reranker`
  (for the E4 slice). Snapshots are built **once** by a Python run of the phase 0 corpus scenarios **with consolidation**
  (`public-noindex` with `VECTOR_INDEX_MIN_ROWS=1000000000`, `public-hnsw` with 0): phase 3 needs the snapshot only
  as a shared fixture for both servers; repeatability of the build (consolidation determinism) is phase 4's task.
  The `pg_dump -Fc` of each snapshot is published outside git (a release artifact or the harness cache); its sha256 and the sha256
  of the canonical `hsdump` go into `testdata/recall/fixtures/snapshots.lock` (in git). Also in git: the scenario
  `testdata/recall/scenarios/public-build.yaml` and the fixtures. Embeddings of all query texts are recorded
  by a Python run through `hsreplay` in `record` mode (D13): vectors of already recorded texts are replayed; for new
  query texts, devstub (`hsfakellm`/`harness/devstub`) if the exact gates do not need real vectors;
  real `text-embedding-3-small` only with `--budget-usd 12.50` on the shared log (≈$0.10 left), the key
  is loaded only into the `hsreplay` wrapper. A snapshot and its queries must be recorded with one embedding
  source (devstub or real); mixing is not allowed.
- P3.7b (substep, D13: no key, CLOUD-OK): consolidation for the snapshot build is taken from the phase 0 recordings
  (`recordings/{synthetic,locomo}`, recorded with consolidation and real `gpt-6-luna` answers); what is missing there
  is recorded against `hsfakellm` with the profile `exact-fake-consolidation` (= `exact` + `HSRUN_UPSTREAM=fake`).
  There are no paid LLM calls; a live `gpt-6-luna` recording of consolidation is a deferred optional step (the user
  decides the budget), and the phase report marks it as deferred. P3.9 waits for P3.7b. The recordings go to
  `recordings/phase4/consolidation/`: the owner of this directory is P4.3, which in `replay-or-record` mode
  only appends misses and does not rewrite.
- Input: 14 §7.4, §9 (corpus rules: always `types` in the exact gates, no duplicate texts); 13 §4; 15 §6.
- Output: `tools/recallcorpus/gen.py`, `testdata/recall/queries/public.jsonl`, `testdata/recall/scenarios/`,
  `testdata/recall/fixtures/public/`.
- Check: `python -I tools/recallcorpus/gen.py --check`: the per-category minimums are met;
  `go run ./cmd/hsrun snapshot restore --name public-noindex --verify testdata/recall/fixtures/snapshots.lock`
  (and `public-hnsw`): the sha256 of the dump file and the sha256 of the canonical `hsdump` of the restored DB equal the recorded ones;
  `go run ./cmd/hsreplay verify --fixtures testdata/recall/fixtures/public --texts
  testdata/recall/queries/public.jsonl`: 0 missing embeddings.

### P3.8 Private `family` corpus — MAC-ONLY, 0.5 agent-day
- What: a read-only snapshot of the familyclaw DB (the `$SSH`/`$PSQL` prefixes and `BEGIN READ ONLY` from 17 §0;
  `pg_dump -Fc`) → `corpus/private/recall/family.dump` (anonymization per the phase 0 corpus policy);
  queries: recoverable prod queries (the log, `llm_requests` for one day, 17 §3.9, §6) + ≥200 synthetic
  ru/de/en queries about the bank's facts (with dates around the facts' dates) + long cron-like prompts (17 F6);
  embeddings recorded through `hsreplay` (D13): the fact vectors in the snapshot are real (from prod), so queries against
  it need real vectors too: `text-embedding-3-small` via OpenRouter only with `--budget-usd 12.50`
  on the shared log (≈$0.02 per 1M tokens; 200 short queries cost a fraction of a cent); if the remainder is not enough, the
  query set is cut to fit the budget rather than exceeding it.
- Input: 17 §0, §3, §6, F6; 14 §13.1 (private fixtures).
- Output: `corpus/private/recall/{family.dump,queries.jsonl,fixtures/}` (outside git).
- Check: `git check-ignore -q corpus/private/recall/family.dump` (exit code 0); `python -I
  tools/recallcorpus/gen.py --check --private`; `hsreplay verify`: 0 missing.

### P3.9 The `hsrun recall-compare` harness — CLOUD-OK, 1.75 agent-days
- What: a subcommand that (1) restores a snapshot into a fresh DB with phase 0's `harness/pg/postgresql.exact.conf` config
  (`synchronize_seqscans=off`: some recall reads have no `ORDER BY`: `entity_map_for_units`,
  `recall_observation_chunk_ids`, temporal neighbours, 14 §5, 05 §9 items 5, 7, 8; `max_parallel_workers_per_gather=0`,
  `autovacuum=off`) and writes `SHOW` of these settings to the report; `--drop-vector-indexes` for the `*-noindex` variants,
  one `ANALYZE` before the servers start; (2) brings up `hsreplay` (replay), **both servers at the same time on one
  DB** with the same env profile (`WORKER_ENABLED=false`, maintenance intervals 1e9, `LINK_EXPANSION_TIMEOUT=60`,
  bank cache TTL 0, 14 §9, §1.3 item 8) and a shared clock file; different `application_name` (`hs-py`, `hs-go`);
  (3) for each query sends a marker `SELECT 'hsrun:<req-id>'` over its own connection, then the request to Python,
  then to Go. In `--self` mode, instead of Go a **second separate Python process** (`hs-py-b`) is started, and each
  request goes to both processes: two identical states are compared, not a cold and a warm cache of one
  process; in `--go-self` mode two Go processes are compared the same way (`hs-go-a`, `hs-go-b`; Go's map iteration
  randomization is different in each process); (4) captures the Postgres log (`log_statement=all`, `log_parameter_max_length=-1`,
  `log_line_prefix='%m [%p] %a '`) and assigns statements to requests by markers and `application_name`, keeping
  only statements on the recall tables (`memory_units`, `memory_links`, `unit_entities`, `entities`, `chunks`,
  `documents`, `banks`, `bank_aliases`, `pg_stats`); (5) compares: status; the list `results[].id` as an exact
  sequence; score fields with |Δ| ≤ 1e-9; the rest of the JSON exactly, except keys from
  `harness/recall/volatile.yaml` (each with a reason; initially only trace durations); SQL as a multiset of
  `(text, parameters)` per request, exactly; with `--bytes`, the body bytes after float normalization (§5.3 G3-E);
  (5a) **classification of temporal deviations**: for each request it takes Python's analyzer window from the oracle
  (`analyze_staged`, P3.12, the same `ref`) and Go's window; if they differ and the pair `(query, ref)` is in
  `testdata/temporal/accepted.jsonl` or the query falls under the CJK predicate P3-D2, the request counts as
  `deviated` and is excluded from `order/score/field/sqllog`; any other window difference is `temporal_diff`. The expected
  `deviated` list is computed in advance (`out/p3/deviated-expected.jsonl` = corpus ∩ accepted classes), and the actual one
  must match it exactly; (5b) **`llm_requests`**: the `INSERT INTO llm_requests` statements (written by a buffer
  with a delay, not tied to the request markers) are assigned to a server by `application_name` and compared
  over the whole run as a multiset of phase 2's reduced tuples `(bank, operation, scope, status, provider,
  model, tokens)` (phase-2-retain.md §5 G2.4); before the comparison the servers are stopped normally
  (`flush_on_shutdown`); (6) writes `report.json` with the counters `requests`, `status_diff`, `order_diff`,
  `score_diff`, `field_diff`, `sqllog_diff`, `temporal_diff`, `deviated_requests`, `deviated_mismatch`,
  `llmtrace_diff`, `bytes_diff_raw`, `bytes_diff`, `python_self_diff`, `go_self_diff` and examples. Filters
  `--filter`/`--exclude` by corpus fields and by `analyzer_path` (the Python analyzer stage from the oracle:
  `extract_period` / `dateparser` / `none`).
- Input: 14 §7.7, §8.4, §9, §11; 03 §8; 05 §9.
- Output: `cmd/hsrun` (subcommand), `internal/harness/recallcmp`, `harness/recall/volatile.yaml`,
  `harness/profiles/recall-E{1..5}.env`.
- Check: `go test ./internal/harness/recallcmp -count=1` (the comparator catches planted defects:
  a swap of two results, a score +2e-9, an extra/missing SQL statement, a different parameter, **an extra `banks`
  read on one side (cache vs no cache)**, a `deviated` request outside the expected list, an extra
  `llm_requests` row, a byte difference outside floats);
  `go run ./cmd/hsrun recall-compare --self --profile recall-E1 --snapshot public-noindex --queries
  testdata/recall/queries/public.jsonl --out out/p3/self-E1` → `python_self_diff == 0`. If not 0,
  the §1.3 policy is extended before any Go work (a new D5 patch + a deviations.md row).

### P3.10 Arms A: semantic, BM25, temporal — CLOUD-OK, 1.25 agent-days
- What: executing the UNION query, grouping by `source`, `semantic_fetch = max(limit, 20 if seeds)`,
  `semantic = candidates[:limit]`, graph seeds (threshold 0.3, ≤20); BM25 term selection via `pg_stats` (fallback to
  the first 16 on any error); temporal: pool of 60, `_select_with_temporal_coverage` (10/8 buckets, bucket insertion
  order), proximity, the quirk `node_scores[id] = (similarity, 1.0)`, BFS (batches of 20, ≤10 per source,
  ≤5 iterations, no date → 0.3, threshold 0.2); `retrieve_all_fact_types_parallel` (graph per type in parallel,
  results in type order); concatenation by `request.fact_type` and stable sorts of the arms; connection
  budget 4.
- Input: 05 §2 (stages 2–2c, connection budget `recall_connection_budget=4`), §3.1, §3.2.
- Output: `internal/store/pg/recall.go`, `recall_temporal.go` (execution), `internal/recall/arms.go`.
- Check: `HS_ORACLE=1 HS_SNAPSHOT=public-noindex go test ./internal/store/pg -run
  'TestArmsOracle/(semantic|bm25|temporal)' -count=1`: the oracle calls the real Python `recall_unified` on
  the same DB; ≥500 cases (query × parameters) from the corpus; ids in exact order, scores |Δ| ≤ 1e-9,
  0 mismatches.

### P3.11 Arm B: graph — CLOUD-OK, 1.25 agent-days
- What: `LinkExpansionRetriever`: seeds from P3.10 or its own ANN (`min_scores.semantic > 0.3`), seeds
  by `graph_tie_key` (RP-3, §1.3 item 2), combined/observation CTE, merge `entity = tanh(0.5·count)`, max for
  semantic/causal, sum, candidate order by `graph_tie_key` + stable sort descending, cut by
  budget, `activation`; Python tag filters after the cut (P3.3); timeout: for world/experience a fallback without
  the entity CTE, for observation an empty result (`link_expansion.py:347-363`, `:437-441`); a timeout injection point
  for tests.
- Input: 05 §3.3; §1.3 item 2.
- Output: `internal/store/pg/link_expansion.go` (execution), `internal/recall/graph.go`.
- Check: `HS_ORACLE=1 HS_SNAPSHOT=public-noindex go test ./internal/store/pg -run 'TestArmsOracle/graph'
  -count=1`: ≥500 cases, 0 mismatches; `TestGraphTimeoutFallback`: the timeout is introduced deterministically:
  a test hook on both sides makes the main fetch return `TimeoutError` at once (Python: a substitution via
  the oracle, Go: the injection point), with no real 1 ms and no race with cancellation; only the text and parameters
  of the fallback statement and the result are compared; separately it is checked that for `observation` the timeout gives `[]` without a fallback;
  `TestGraphOrderAcrossUUIDs`: the Go arm on the snapshot and on its copy with permuted UUIDs (the H4 tool) gives
  the same order in content labels on the same ≥500 cases.

### P3.12 Date corpus and analyzer oracle — CLOUD-OK, 1 agent-day
- What: `tools/temporalcorpus/gen.py` → `testdata/temporal/corpus.jsonl`, ≥5 000 rows: (a) all non-Chinese
  keys of `tests/data/query_analyzer_golden.json` (2 538 keys, of which 402 are zh; 6 reference dates; 13 §7);
  (b) the inputs of `tests/query_analyzer_corpus.py` across all categories; (c) en/ru/de templates × 20 reference dates (ends
  of months and years, February 29, Sunday/Monday, around midnight, naive and aware with offsets +01:00/−05:00):
  numeric DMY/MDY/ISO dates, ru months in the genitive and nominative, de "5. März", "N days ago" in Russian/"vor N
  Tagen"/"N days ago", weekdays with last/next/this, times like "at 15:30" in Russian/"10am", numerals as words, periods;
  (d) non-temporal text and long cron-like prompts; (e) a zh subset, for the report only.
  The oracle `analyze_staged(q, ref)` returns the stages: the result of `extract_period`, `can_score`, `best_language`,
  the raw dateparser matches `(span, date)`, their scores, the final window, twice: with languages `[en, ru, de]` and with
  all locales (measuring the impact of D7). `recall-compare` (P3.9) uses the same `analyze_staged`: the stage gives
  the `analyzer_path` filter, the final window gives the `deviated` classification (§5.3).
- Input: 05 §6; 15 §2, §7 item 3; 13 §7; 17 §2 (dateparser 1.5.1).
- Output: `tools/temporalcorpus/gen.py`, `tools/pyoracle/temporal.py`, `testdata/temporal/{corpus,expected.en-ru-de,expected.all-locales}.jsonl`,
  `out/p3/d7-impact.json` (number and examples of queries where the language choice changes the window).
- Check: `python -I tools/temporalcorpus/gen.py --check` (≥5 000 rows, ≥1 000 per language, ≥1 500 on
  the dateparser path); two oracle runs → `cmp` of the expected files shows no differences.

### P3.13 `extract_period`, scoring, language detection — CLOUD-OK, 1 agent-day
- What: a 1:1 port of the `temporal_periods.py` rules in "first match" order (`lower()` before NFKC, Unicode `\b`
  via `pyre`/regexp2, the Saturday logic, month+year, year-only in `[max(1, y−120), y+20]`, year 0 →
  `NO_TEMPORAL_CONSTRAINT`); the Chinese rules are not ported (P3-D2); `_query_can_score`,
  `_date_match_score` (ASCII digits +100 with the exception of a single 4-digit number, month +50, relative
  +50, weekday +30, period +20; tokens `[a-z0-9]+`), `is_embedded_cjk_dateparser_match`, choice by
  `max((score, len))` with the first maximum; `BestLanguage` for {en, ru, de} (`_character_check`, applicability
  count, tie-break by native counts, 15 §2); the day window; the `Analyze` skeleton with a date search interface.
- Input: 05 §6.2–6.4; 15 §2.
- Output: `internal/temporal/*.go`.
- Check: `go test ./internal/temporal -run 'TestCorpus/(period|nosignal|language)' -count=1`: 100%
  match on the rows where Python's `extract_period` fired or `can_score=false`, and for `best_language`
  on all rows; `HS_ORACLE=1 go test ./internal/temporal -run TestOracle -count=1`: 0 mismatches on 100k
  random Unicode strings for `extract_period`, `_query_can_score`, `_date_match_score`.

### P3.14 Dateparser replacement spike and decision — CLOUD-OK, 1 agent-day (hard limit: when it runs out, decide on the data collected; with incomplete data, path B)
- What: an adapter to `github.com/markusmobius/go-dateparser` v1.4.8 (languages en/ru/de, `CurrentTime=ref`,
  `PreferredDateSource=past`, dropping the location for naive); a run of the dateparser-path rows; classification
  of mismatches (span splitting, DMY/MDY, relative words, numerals, time, the 1.5.0/1.5.1 changes from
  15 §2); a dependency graph check; p99 latency.
- Decision rule (mechanical): **path A**: vendor a fork trimmed to en/ru/de into `third_party/go-dateparser`
  (BSD-3) and patch the 1.5.x delta, if the final window matches on ≥ 95% of the dateparser-path rows and all
  mismatches fit into ≤ 10 classes; **path B**: our own en/ru/de search in the scope of 05 §6.4 (go-dateparser
  only as a reference) in all other cases. On either path `go list -deps ./cmd/hindsight-api | grep -E
  'go-git|cobra'` must be empty.
- Input: 15 §2, §3, §7; 05 §6.4.
- Output: `internal/temporal/dateparse/spike_test.go`, `out/p3/dateparse-spike.json` (match rate, classes,
  p99), the decision recorded in Appendix B of this file.
- Check: `go test ./internal/temporal/dateparse -run TestSpikeReport -count=1` creates a report with the fields
  `match_rate`, `classes[]`, `p99_ms`; the decision and numbers are recorded in Appendix B.

### P3.15 Date search, part 1: spans with digits — CLOUD-OK, 1.5 agent-days (path A) / 2.5 (path B, the calendar is planned on it)
- What: ISO and numeric dates with locale order (ru/de DMY, en MDY, the 1.5.0 YMD rule), months as words
  (ru nominative/genitive, de with "5."), years, times, "N units ago"/"vor N …"/the Russian "N … ago" form, the 1.5.1 limits
  (16 words / 8 dates, dots inside dates), `PREFER_DATES_FROM=past`.
- Input: 05 §6.4; 15 §2; Appendix B (the P3.14 decision).
- Output: `internal/temporal/dateparse/*.go` (or `third_party/go-dateparser` + patches).
- Check: `go test ./internal/temporal/... -run 'TestCorpus/dateparser/digits' -count=1`: match ≥ 99%
  on the rows with digits in the chosen span; the rest goes into the draft `testdata/temporal/accepted.jsonl` with a class.

### P3.16 Date search, part 2: English words, span choice, date gates — CLOUD-OK, 1.5 agent-days (path A) / 2.5 (path B)
- What: English expressions without digits that pass scoring (yesterday/today/tomorrow-like, last/next/this
  + weekday with the 1.5.0 rule, "two weeks ago", numerals 13–99, fortnight/century, this morning),
  span splitting/joining heuristics so that `(score, len)` picks the same span; finalizing
  `accepted.jsonl` and the P3-D3 rows; license files `third_party/dateparser/LICENSE` (BSD-3, Scrapinghub) and
  a CLDR notice if locale data is carried over (15 §2).
- Input: 05 §6.4; 15 §2.
- Output: `internal/temporal/dateparse/*.go`, `testdata/temporal/accepted.jsonl`, `third_party/…`.
- Check: gate G3-C (§5) in full.

### P3.17 Recall orchestration: input and stages 1–6 — CLOUD-OK, 1.5 agent-days
- What: `recall.Recall`: `sanitize_text`, truncation to 500 tokens (`len(query) <= 500` characters: skip),
  `types` (default from P3.0, removal of `opinion`, 422 with sorted names), bank flags, budget,
  `reranking` (`cross_encoder` → `rrf` with `enable_reranking=false`; `RERANKER_PROVIDER=rrf` → the
  `cross_encoder` path with the wrapper from P3.23; a disabled `flashrank` in the config is accepted without loading, an enabled
  remote provider → startup error, P3-D8), the query embedding and the analyzer in parallel (errgroup, results
  do not depend on the order, 11 §2.2), arms, merge, trim, passthrough, combined scoring, `min_scores`,
  `top_scored = scored[:2·budget]`, fact budget, `MemoryFact` (isoformat), `RecallScores.reranker = null`
  for passthrough; semaphore `recall_max_concurrent=32`; retries on connection errors (`0.5·2^attempt`,
  4 attempts, error text); empty result → re-check of bank deletion; the 500 wrapper. Minimal
  wiring of the HTTP handler for the `hermes` profile body (the full surface is P3.19).
- Input: 05 §2; 11 §2.2; 17 §1.
- Output: `internal/recall/recall.go`, `internal/rerank/*.go`, a handler stub.
- Check: `go test ./internal/recall ./internal/rerank -run 'TestPorted|TestPipeline' -count=1` (ported
  `test_recall_pipeline_toggles.py`, `test_recall_invalid_fact_types.py`, `test_recall_query_token_cap.py`,
  `test_recall_error_propagation.py`, `test_recall_config.py`); `go run ./cmd/hsrun recall-compare --profile
  recall-E1 --snapshot public-noindex --queries testdata/recall/queries/public.jsonl --filter profile=hermes
  --exclude analyzer_path=dateparser --out out/p3/E1-hermes` → all mismatch counters 0, except
  `deviated_requests`: only the P3-D2 CJK queries are allowed in it (as in G3-D), `deviated_mismatch = 0`
  (amendment 2026-12-07: the check required `deviated_requests = 0`, although P3-D2 makes such queries
  `deviated` even without the dateparser path).

### P3.18 Enrichment and internal options — CLOUD-OK, 1.5 agent-days
- What: `prefer_observations` (only `scored[:2·budget]`, re-reading `source_memory_ids`, removal from the whole
  `scored`, then the cut), chunks (slot order, expanding observation in place, the
  `visible_document_ids` filter, truncation and `break`), source facts (per-observation/total budgets, `truncated`,
  order from the SQL on re-read), entities (a list per fact, a dict by `canonical_name`, the last one
  wins); consolidation options, the exact call shape of `consolidator.py:3766-3810`: `fact_type=[observation]`,
  the source fact's `tags` with `tags_match="all_strict"` (non-empty tags) or `any` (empty), `budget` from
  `consolidation_recall_budget` (low), `max_tokens=consolidation_max_tokens` (512),
  `include_source_facts=True`, `max_source_facts_tokens`/`max_source_facts_tokens_per_observation` from the bank
  config (prod 4096/256, 17 §3.3), `reranking="interleave"` → `weight=rrf_score` without re-sorting,
  `_connection_budget=1`, `_quiet`, `_query_embedding`; reflect options (`_connection_budget=1`, `_quiet`).
  In prod all world facts have tags (17 §3.2), so prod consolidation goes through `all_strict`, the graph arm's mirror
  filter and the per-observation source facts budget.
- Input: 05 §1, §3.5, §8; 11 §2.2; 17 §3.2, §3.3; `consolidation/consolidator.py:3766-3810`.
- Output: `internal/recall/enrich.go`, `internal/recall/options.go`.
- Check: `recall-compare --profile recall-E1 --filter 'include|prefer'` → 0 mismatches;
  `HS_ORACLE=1 HS_SNAPSHOT=public-noindex go test ./internal/recall -run TestOracleConsolidationRecall
  -count=1`: calls in the exact consolidation shape (query and vector from the snapshot's facts, tags are those facts' tags):
  ≥100 cases with non-empty tags (`all_strict`) and ≥100 with empty ones (`any`), `budget=low`, `max_tokens=512`,
  source facts 4096/256, `_connection_budget=1`; Python `recall_async(...)` with the same arguments matches
  Go exactly (ids, order, source facts, `source_facts_truncated`, 1e-9); the test also checks the argument list
  against the call in `consolidator.py` (an AST check of the keyword argument names), so the shape does not drift silently.
- Amendment (2026-12-08, fix of P3.18): `public-noindex` has only 10 world/experience facts with tags
  in banks with observations, so the tagged cases are these 10 facts with their own tags plus borrowed ones:
  each (bank, tags) pair of a tagged unit is a scope in which the text and vector of other snapshot units
  (own bank first) go with the scope's tags (`all_strict`); ≥100 tagged cases in total. The test prints
  how many cases have their own tags. The `recall-compare` check, by the general §4 rule for P3.17–P3.20, runs with
  `--exclude analyzer_path=dateparser`.

### P3.19 Recall HTTP surface and the splitproxy switch — CLOUD-OK, 1.25 agent-days
- What: `RecallRequest` with `absent/null/value` for `include.*` and defaults (`budget=mid`, `max_tokens=4096`,
  `include.entities.max_tokens=500`, chunks 8192, source facts 4096/−1), validators (empty `tokenize_query` →
  422 "Value error, query must contain at least one word character after normalization"; `tags`+`tag_groups` →
  422; `temporal_window` end<start → 422, naive → UTC; `query_timestamp` does not parse → 400), 404 for
  a nonexistent bank, `rerank.{prune,dedup}` (present/null/absent, defaults from the bank config), 504
  "Request timed out while searching memories. Try a shorter or more specific query." on `TimeoutError`, 499 on
  client disconnect (recall is a tracked path, 01 §1.3), `metadata` not `dict[str,str]` → 500, `RecallResponse`
  in pydantic field order with `null` (`trace: null`), the `entities` dict. The `…/memories/recall` route in
  phase 1's `tools/splitproxy` is switched to Go (retain and reflect stay on Python).
- Input: 01 §1.3, §4.1 (`RecallRequest`, absent vs null), §4.5, §5; 05 §1, §2 step 11; phase-1 P1.32.
- Output: `internal/httpapi/handlers/recall.go`, response models, `testdata/recall/http/*.json`, an edit of the
  `tools/splitproxy` routes, `scripts/p3/sdk-recall.sh` (+ the list `scripts/p3/sdk-recall.lst`).
- Check: `go test ./internal/httpapi/handlers -run TestRecallHTTPGolden -count=1`: ≥150 request body
  cases (incl. erroneous ones; among them 504 via timeout injection on both sides, 499 via an early disconnect
  by the client, `rerank.prune/dedup` present/null/absent), recorded from Python
  (`tools/pyoracle/record_http.py`): status and body equal byte for byte (for generic pydantic 422s, per the phase 1 policy);
  then `recall-compare --profile recall-E1` on the public corpus with `--exclude analyzer_path=dateparser`;
  `scripts/p3/sdk-recall.sh` (G3-K): 0 failed.

### P3.20 Trace — CLOUD-OK, 0.75 agent-day
- What: `SearchTracer` always (phase metrics for the log line), the full payload with `trace=true`: query (incl.
  `timestamp = _recall_scoring_now`), entry points, visits, `retrieval_results` per arm, `rrf_merged`,
  `reranked`, `phase_metrics`, `summary`; keys as in the OpenAPI schema.
- Input: 16 §7 (`trace.py`, `tracer.py`); 05 §9 item 13.
- Output: `internal/recall/trace/*.go`.
- Check: `recall-compare --profile recall-E1 --filter trace=true` → 0 mismatches given
  `volatile.yaml` (durations only; each addition comes with a reason and a P3-D10 row).
- Amendment (2026-12-07, the user's answer to Q4): the payload moved to phase 5 (P3-D15, §"From phase 3" of the phase 5 plan).
  In phase 3 the task is the phase tracer for every recall and the log lines (`Query`, `[phases]`, `[phases:subsets]`,
  `Complete`); `trace=true` answers `trace: null`. The `trace` key (P3-D15) in `volatile.yaml` is the only
  exception to "durations only"; it is removed together with P3-D15 in phase 5.

### P3.23 The `CrossEncoderReranker._rerank` wrapper for E4 — CLOUD-OK, 1 agent-day
- What: a port of `search/reranking.py:323-599` without the decision-model branches (prune/dedup are turned off the same way as in
  Python with `is_decision_model=false`): document text `"{context}: {text}"` and the prefix `[Date: %B %d, %Y
  (%Y-%m-%d)]` (English month names regardless of locale), `max_tokens_per_candidate` truncation via
  `internal/tokenizer` (05 §5.4), setting/resetting `served_provider`, the "all in [0,1]" versus sigmoid choice,
  unscored → 0.0, stable sort; `min_scores.reranker` is applied for `rrf` (it is not in
  `RANK_SCORE_PROVIDERS`, 11 §2.2).
- Input: 05 §5.1, §5.2, §5.4; 11 §2.2.
- Output: `internal/rerank/wrapper.go`.
- Check: `HS_ORACLE=1 go test ./internal/rerank -run 'TestOracleRerankDocText|TestOracleRerankNormalize' -count=1`:
  0 mismatches on 20k cases (document texts with/without dates, long candidates subject to truncation, score sets
  inside and outside [0,1]); `recall-compare --profile recall-E4 --filter 'min_scores.reranker|profile=hermes' --exclude
  analyzer_path=dateparser` → 0 mismatches.

### P3.24 First end-to-end triage on the full corpus — CLOUD-OK, 2 agent-days
- What: the first E1 `recall-compare` run on the whole public corpus (incl. the dateparser path after P3.16) and
  `--self`/`--go-self`; triage of mismatches that only show up across all components, fixes in the
  owning packages with their tasks' checks rerun; `deviated` classification by `accepted.jsonl`.
- Output: fixes, `out/p3/triage-E1/report.json`, new P3-Dn rows if needed.
- Check: `recall-compare --profile recall-E1 --snapshot public-noindex --queries
  testdata/recall/queries/public.jsonl`: all mismatch counters 0, `deviated_mismatch = 0`.

### P3.21 Gate run on the public corpus — CLOUD-OK, 1.25 agent-days
- What: G3-A…G3-K (§5) on `public-noindex`/`public-hnsw`, profiles E1–E5; triage and fixing of mismatches;
  a check that every accepted class has a row in `docs/deviations.md`.
- Output: `scripts/p3/gate.sh` (runs the §5.3 commands and checks the thresholds in `report.json`), `out/p3/gate-public/*.json`,
  the updated `docs/deviations.md`.
- Check: `scripts/p3/gate.sh public` → exit code 0 (the script runs the §5 commands and checks the thresholds).

### P3.22 Gate run on `family` and the Hermes body — MAC-ONLY, 0.75 agent-day
- What: G3-D on `family` (E1, E2), G3-E (the Hermes 1.2.4 body, bytes after float normalization), a summary
  `out/p3/d7-impact.json` over real queries for question Q1. The reference is Linux/glibc (§1.3 item 7): both servers and
  PG run in a Linux VM on the Mac (lima/OrbStack, the implementer's choice), the private dump is copied into the VM and does not
  leave the Mac; familyclaw is not used for the run (4 GB RAM under prod, 17 F10).
- Check: `scripts/p3/gate.sh family` → exit code 0.

## 5. Phase gates

The phase is closed when `scripts/p3/gate.sh public` (CLOUD-OK) and `scripts/p3/gate.sh family` (MAC-ONLY)
exit with code 0. The script runs the commands below and checks the thresholds in `report.json`; every accepted
mismatch must reference a row in `docs/deviations.md` (G3-J checks this).

### 5.1 Environment profiles for G3-D

Common to all (`harness/profiles/recall-E*.env`, both sides the same): `PYTHONHASHSEED=0` (Python only),
the graph part of RP-3 (§1.3 item 2), `TZ=UTC`, the harness clock file, `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de` (D7),
`WORKER_ENABLED=false`, maintenance intervals 1e9, `LINK_EXPANSION_TIMEOUT=60`,
`HINDSIGHT_API_BANK_INFO_CACHE_TTL_SECONDS=0`, `HINDSIGHT_API_BANK_ALIAS_CACHE_TTL_SECONDS=0`,
`HINDSIGHT_API_BANK_STATS_CACHE_TTL_SECONDS=0` (§1.3 item 8), `HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR=$HS_CACHE/flashrank`
(Python, P3.0), `DB_MAX_PARALLEL_WORKERS_PER_GATHER=0`, `DB_STATEMENT_TIMEOUT=0`, `LLM_TRACE_ENABLED=true`
(prod default, 17 §1), embeddings via `openai` + the `hsreplay` base URL (14 §7.1, §9). The harness PG is
phase 0's `postgresql.exact.conf`. The Python reference is Linux/glibc.

| Profile | Differences | Snapshots | What it checks |
|---|---|---|---|
| E1 prod-exact | `ENABLE_TEXT_SEARCH=false`, `ENABLE_RERANKING=false`, `RERANKER_PROVIDER=flashrank` (as in prod, 17 §1), `VECTOR_INDEX_MIN_ROWS=1000000000` | `public-noindex`, `family-noindex` (`idx_mu_emb_*` are dropped after the restore) | the main prod path, exact top-k |
| E2 prod-hnsw | as E1, but `VECTOR_INDEX_MIN_ROWS=0` (prod default) | `public-hnsw`, `family` (with 3 per-bank HNSW, as in prod, 03 §2.2; 17 §1) | custom plans and the same HNSW index for both servers |
| E3 bm25-on | `ENABLE_TEXT_SEARCH=true`, `BM25_SELECTIVE_TERMS` by default | `public-noindex` | BM25 branches, term selection via `pg_stats` (the same statistics for both) |
| E4 rrf-provider | `ENABLE_RERANKING=true`, `RERANKER_PROVIDER=rrf` | `public-noindex` | the `cross_encoder` path through the `_rerank` wrapper with passthrough (05 §5.1, §5.2; P3.23), the `min_scores.reranker` slice |
| E5 toggles | `enable_graph_retrieval=false` and separately `enable_temporal_retrieval=false` (env defaults) | `public-noindex` | arms turned off, shifted RRF positions |

### 5.2 Milestones

- **M3a (prod path, unblocks the phase 6 shadow and phase 4 consolidation):** G3-A (functions P3.1–P3.3), G3-B,
  G3-C, G3-D on E1/E2 with the `hermes` query profiles, `TestOracleConsolidationRecall` (P3.18: the exact
  consolidation call shape, ≥100 `all_strict` cases and ≥100 `any`), G3-E, G3-F, `TestGraphOrderAcrossUUIDs` (P3.11).
- **M3b (full phase):** all gates below on all profiles and query variants.

### 5.3 Gates

| Id | Command | Input | Green if | How it is compared |
|---|---|---|---|---|
| G3-A pure functions (level 4) | `HS_ORACLE=1 HS_ORACLE_CASES=100000 go test ./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/pyfmt/... -run TestOracle -count=1` | case generators from corpus seeds + random Unicode | 0 mismatches; for functions in `ulp_allow.txt`, mismatches ≤1e-12 (relative) are printed as a counter and covered by row P3-D11 | exact (float64 bits); exception: the ULP list |
| G3-B SQL goldens | `python -I tools/pyoracle/gen_recall_sql.py --grid all --out testdata/recall/sql && git diff --exit-code testdata/recall/sql && go test ./internal/store/pg -run TestRecallSQLGolden -count=1` | ≥2 100 combinations (grids a+b+c) | all SQL texts and parameter JSON equal byte for byte | exact |
| G3-C dates | `go test ./internal/temporal/... -run TestAnalyzerCorpus -count=1` | `testdata/temporal/corpus.jsonl` (≥5 000) and `expected.en-ru-de.jsonl` | (1) the `extract_period` path and the "no signal" path: 100%; (2) the dateparser path: a match, or a row in `accepted.jsonl` with a class covered by a P3-D3 row; accepted ≤ 1.0% of the dateparser-path rows; (3) zh rows only in the report | exact (`[start,end]` ISO or `null`) |
| G3-D recall on one DB | `go run ./cmd/hsrun recall-compare --profile recall-E{1..5} --snapshot <snapshot> --queries <corpus> --out out/p3/<profile>`; before it, the same run with `--self` (two separate Python processes) | public corpus (≥600 base, ≥3 000 queries in E1, ≥600 in each of E2–E5); `family` (all base queries, E1 and E2) | `python_self_diff = 0`, `status_diff = 0`, `temporal_diff = 0`, `deviated_mismatch = 0` (the actual `deviated` list = the expected one from `accepted.jsonl` and P3-D2), `order_diff = score_diff = field_diff = sqllog_diff = 0` on all queries except `deviated`, `llmtrace_diff = 0`, `requests` = the expected number; in the report: PG settings (`synchronize_seqscans=off`, `max_parallel_workers_per_gather=0`) and `n_mod_since_analyze` before/after, only for the tables recall reads (not `llm_requests`) | `results` order exact; scores \|Δ\| ≤ 1e-9; the rest of the JSON exact, except `volatile.yaml`; SQL as a multiset of `(text, parameters)` per request, exact; `llm_requests` as a multiset of reduced tuples over the run |
| G3-E Hermes body | `go run ./cmd/hsrun recall-compare --profile recall-E1 --snapshot family --queries corpus/private/recall/queries.jsonl --filter profile=hermes --bytes` and the same on `public-noindex` (the CLOUD-OK part); the Python reference is Linux/glibc | the body from 15 §6 row 6 + a request to a nonexistent bank | `bytes_diff = 0`: bodies equal byte for byte after float normalization: the same key order, the same bytes of strings and numbers, except floats differing by at most 1e-9 (such a number is taken from Python's response); `bytes_diff_raw` (raw bytes) goes into the report, each case must be float-only and covered by P3-D11; 404 on the nonexistent bank for both | exact (bytes) with float normalization |
| G3-F plan and pgx mode | `HS_PG_URL=… go test ./internal/store/pg -run 'TestRecallUsesPerBankIndex\|TestRecallSessionGUCs\|TestRecallUnnamedStatements\|TestRecallParamOIDs' -count=1` | the P3.6 synthetic bank; goldens A–C | the per-bank index is in the plan; the negative control fires; GUCs equal; only `<unnamed>`; parameter type OIDs equal Python's | exact |
| G3-G ported tests | `go test ./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/rerank/... -run TestPorted -count=1` | tables from the files listed in P3.1–P3.3, P3.17 | all green; the number of ported cases ≥ the sum given in the tasks (test `TestPortedCount`) | exact |
| G3-H properties | `go test ./internal/recall/... ./internal/tags/... -run TestProp -count=1 -rapid.checks=10000` | rapid | the RRF multiset is invariant to arm permutation (≤1e-15); the budget is exceeded only with one selected fact; trim is the identity when `len <= cap`; the rank seed is monotonic; tag SQL = mirror | properties |
| G3-I static checks and Go×2 | `golangci-lint run ./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/store/pg/...`; `go run ./cmd/hsrun recall-compare --go-self --profile recall-E1 --snapshot public-noindex --queries testdata/recall/queries/public.jsonl --out out/p3/goself-E1` | `forbidigo` rules from phase 0/1; public corpus | no `time.Now`/`time.Since` outside `internal/clock`, no `sort.Slice`/`slices.SortFunc` (stable ones only); `go_self_diff = 0`: two Go processes (each with its own map iteration randomization) give the same answers and SQL logs; this is the executable substitute for the "no map iteration in output" rule, which the linter cannot check | exact |
| G3-J deviation accounting | `go test ./internal/harness/recallcmp -run TestAcceptedHaveDeviation -count=1` | `accepted.jsonl`, `volatile.yaml`, `ulp_allow.txt`, `docs/deviations.md` | every class/key references an existing P3-Dn row id | exact |
| G3-K SDK recall (level 2) | `scripts/p3/sdk-recall.sh` (splitproxy: recall → Go, retain/reflect → Python; subsets of the py/ts/go SDK recall tests from `scripts/p3/sdk-recall.lst`) | `reference/hindsight-clients/{python,typescript,go}` | 0 failed, 0 error; the number skipped equals the one fixed in `.lst` | pass/fail |

What is compared as a set: only the SQL statements within one request (the graph arms per fact type run
in parallel on different connections, 05 §3) and the `llm_requests` rows over a run (written by a buffer, 17 §3.9).
The link between G3-C and G3-D is mechanical: a window mismatch accepted in G3-C (or a CJK query under P3-D2) makes the recall request
`deviated`, and G3-D requires the set of such requests to equal the expected one exactly; the other requests
are compared with zero mismatches. There are no statistical comparisons in the phase 3 gates: on one DB the answers
must match exactly; quality statistics are phase 6.

## 6. Deviations the phase expects to record

Rows of `docs/deviations.md` with id `P3-Dn`. Each one before the gates accept the corresponding mismatch.

| Id | Original | Port | Basis | Pinned by |
|---|---|---|---|---|
| P3-D1 | the analyzer picks a language among ~205 dateparser locales (prod: `QUERY_ANALYZER_LANGUAGES` is not set, 17 §1) | only en/ru/de; the reference recordings also use `en,ru,de` | D7; 15 §2 | G3-C; `out/p3/d7-impact.json` |
| P3-D2 | with CJK in the query: Chinese period rules | Chinese rules removed; a CJK query does not go through the period rules | brief "drop Chinese rules"; 05 §6.4 | G3-C (zh rows in the report) |
| P3-D3 | dateparser 1.5.1 | own/vendored en/ru/de search; classes of remaining mismatches from `accepted.jsonl` | 15 §2, §7 | G3-C, G3-J |
| P3-D4 | order of equal scores in the graph arm by `set` (hash seed) | content key `graph_tie_key` ascending; the reference with the graph part of phase 0's RP-3 patch ("Reference patches" section), the SQL part of RP-3 is not applied in recall | D5; 05 §9 item 1; 14 §5 | P3.0, P3.11 (`TestGraphOrderAcrossUUIDs`), G3-D |
| P3-D5 | type order when `types` is absent: frozenset order (random in every prod process) | the fixed CPython 3.12.3 order with `PYTHONHASHSEED=0` | 05 §9 item 2; 11 §2.2 | `TestDefaultFactTypeOrder` |
| P3-D6 | `_recall_scoring_now` is computed 4 times per request | once | 11 §2.2, §4, §5 item 9 | G3-D (difference ≪1e-9) |
| P3-D7 | 500: `Failed to search memories (<PyClass>): <repr>` | status and prefix match, the tail is Go text | 11 §2.2, §5 item 3 | handler test |
| P3-D8 | at startup the configured reranker is loaded even with `ENABLE_RERANKING=false` (prod loads flashrank/onnxruntime, 17 F10; without the package startup fails, 17 §6) | a disabled provider from the removed list is accepted without loading; an enabled removed provider → startup error | 05 §5.4; D9 | config test |
| P3-D9 | `full_recall`, the memories extension, knowledge-bank `documents_task`, `_candidate_embeddings` | absent | 11 §2.2; D9 | — |
| P3-D10 | trace: durations and phase timings | not compared (keys in `volatile.yaml`) | 05 §9 item 13; 16 §7 | G3-D, G3-J |
| P3-D11 | `tanh`/`log`/`exp`/`pow` from glibc libm (the reference is Linux, as in prod) | Go `math` (a 1 ULP difference is possible; on observation via `ln(proof_count)` in `proof_norm`, 05 §5.3), only if G3-A finds it | 05 §9 item 12 | G3-A counter; G3-E `bytes_diff_raw` |
| P3-D12 | `recall_id` from time and uuid4 (logs only) | any unique id | 11 §2.2 | — |

Fix candidates (D12: reproduced as is, a list for the user):
1. `causal_expanded` cuts `LIMIT $3` by uuid order, not by weight (05 §3.3 item 3).
2. The temporal arm's entry point propagates temporal 1.0, not its own proximity (05 §3.2 item 4).
3. The graph expansion SQL has no `bank_id` predicate (it relies on seeds from the bank) (05 §3.3 item 3).
4. The response's `entities` dict is keyed by `canonical_name`: two entities with the same name overwrite each other (05 §8; 11 §2.2).
5. The token budget can be exceeded by the "floor": the first fact in full (05 §8).
6. BM25 term selection depends on the `ANALYZE` state (05 §3.1); in prod BM25 is off.
7. Hermes's long cron prompts always give 0 results because of `semantic_min_similarity=0.3` (17 F6);
   this is configuration, not code; recorded for the phase 6 shadow.

## 7. Risks and fallbacks

| Risk | Severity | Mitigation | Fallback |
|---|---|---|---|
| The dateparser replacement does not reach the G3-C threshold: go-dateparser follows 1.4.3, and `search_dates` changed noticeably in 1.5.0/1.5.1 (15 §2) | high | spike P3.14 with a mechanical choice rule; a corpus of ≥5 000 with the oracle's stages, to see exactly where it diverges | narrow the scope to the spans that actually affect the result (digits and English words, 05 §6.4) and raise question Q2 about the threshold; do not move to a Python sidecar |
| Python is unstable against itself even after the graph part of RP-3 (`python_self_diff > 0`) | medium | P3.9 `--self` before any Go work; 05 §9 lists 13 sources | a new reference patch per D5 + a deviations.md row; comparing such a group as a set with an explicit counter |
| The "one DB" premise breaks: autovacuum/ANALYZE between requests changes `pg_stats` or plans; a synchronized seq scan starts reading from the middle of the heap and changes the order of rows without `ORDER BY` | medium | phase 0's `postgresql.exact.conf` (`autovacuum=off`, `synchronize_seqscans=off`, `max_parallel_workers_per_gather=0`), `SHOW` in the report; one `ANALYZE` before the start, requests to both servers back to back one at a time; `n_mod_since_analyze` is checked before and after the run for the tables recall reads (`llm_requests` is written by every recall and is excluded) | rerun with the snapshot restored for each profile |
| Bank caches on the real `time.monotonic()` make the presence of `banks`/`bank_aliases` reads time-dependent (14 §0) | high | TTL=0 in the profiles on both sides (§1.3 item 8); `--self` on two processes; a comparator test for an extra read | — |
| Go on arm64 fuses `x*y+z` into FMA (the Go spec allows this), Python does not: a bit mismatch in scoring between the Mac VM (arm64) and the cloud (amd64) | medium | in `scoring`/`fusion` intermediate products are explicitly converted with `float64(…)` (this forbids fusion); G3-A runs on both architectures where they are available | — |
| pgx builds a generic plan and does not use the per-bank HNSW (03 §6.2, §12) | high | `QueryExecModeDescribeExec` (an unnamed statement always gets a custom plan); G3-F with a negative control and a parameter OID check; E2 compares results on the HNSW snapshot | `QueryExecModeSimpleProtocol` is **not** used as a fallback: it substitutes literals into the SQL text (the log has `statement:` instead of `execute <unnamed>` + `parameters:`), and G3-D/G3-F break by construction; if it is ever needed, only with a deviation row and a separate log comparator |
| Unicode semantics of `\w`/`\b`/`lower`/`casefold` differ in Go RE2 (05 §0, §7) | high | only `pyre`/regexp2 and `x/text/cases`; a fuzz of 100k random Unicode strings (G3-A) | hand-written tokenizers with explicit boundary checks (05 §10) |
| `timedelta` arithmetic (µs, half-even) and `fromisoformat` differ from Go `time` (05 §3.2) | medium | functions in `pyfmt`, fuzzed against CPython | — |
| The phase 0 corpus has no snapshots with consolidation (recall reads `observation`) | medium | P3.7 builds them by replay; the recording is needed once | MAC-ONLY recording on the user's Mac |
| There are few organic `family` queries and they are empty (66 per week, cron prompts, 17 F6) | low | synthetic queries about the bank's facts (P3.8) | only the public corpus + the Hermes body on `family` |
| The completion order of the graph arms per type (parallel) affects the SQL log | low | SQL is compared as a multiset within a request | — |
| Trace gives many small mismatches for little value (Hermes does not send `trace=true`) | low | only duration keys in `volatile.yaml` | move the payload to phase 5 (Q4) |
| The reference's Python library versions differ from prod (17 F1) | medium | the P3.0 preflight and the oracle's version check at startup | rebuild the venv from the freeze |

## 8. Questions for the user

Only what changes the work.

1. **Q1 (D7).** Should the familyclaw prod config be changed to `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de`? Without this
   Go will differ from prod Python on queries where dateparser picks another locale (uk/bg/nl and so on).
   P3.12/P3.22 will give the number of such queries on the corpus and on real `family` queries before the decision.
   **Answer: yes, done 2026-12-04** (17 §1; H-2): prod matches the reference.
2. **Q2.** The threshold for the dateparser path: are ≤1% documented mismatches acceptable (the default plan), or
   is 0 needed? Zero can add 1–2 weeks of chasing rare forms. Accepted rows do not weaken G3-D: such
   recall requests are counted by a separate counter `deviated_requests` (§5.3).
3. **Q3.** Do you agree with the graph part of reference patch RP-3 (a content tie-break in the graph arm) and the fixed
   default order of `types`? Without the patch exact gates on the graph arm are impossible: equal scores change the graph ranks
   and, through RRF, the final order; only a set comparison would remain, which is weaker.
4. **Q4.** Is the full `trace=true` payload needed in phase 3 (≈480 lines, 0.75 agent-day)? Hermes does not send it;
   it can be deferred to phase 5 (then until then `trace` = `null` with `trace=true`, a deviation).
5. **Q5.** Rerankers for the system tests (`siliconflow` by default in their environment, failover to `rrf`,
   `typesafe` in 26 stories; 05 §5.4, 13 §1): port the Cohere-compatible client and the chain (~300–400 lines,
   phase 5), or change the system test environment and record a deviation? D9 currently removes `typesafe`.

## 9. Starter prompt for an autonomous session

```
You are doing phase 3 (Recall) of the Hindsight 1.3.0 port to Go. Plan: docs/plan/phase-3-recall.md. Read it
in full, then the notes the task references (docs/research/05, 11, 14, 15, 16, 03, 17).
Rules: reference/ is read-only; all sorts are stable; time only through internal/clock;
recall SQL verbatim as in Python (gate G3-B); any accepted mismatch first gets a row in
docs/deviations.md (P3-Dn), then the gates. Start with P3.0 and P3.9 --self: while python_self_diff != 0,
do not write Go comparison code. Take tasks in dependency order (§4, tracks P/S/T/H; P3.23 and P3.24 come before
P3.21); close each one with its check command. Do not do MAC-ONLY tasks (P3.8, P3.22) without access: leave them and report. Per D13 there are no paid LLM calls: P3.7b uses
phase 0 recordings and hsfakellm; real embeddings only within --budget-usd 12.50. Record the dateparser decision (P3.14) in Appendix B. The phase is closed only when
scripts/p3/gate.sh public and family exit with code 0. At the end: a report (gates, report.json counters,
deviations, token spend) and stop.
```

## Appendix A. Decisions to revisit

- **A1 (D10, phase order).** Recall can start right after phase 1, in parallel with phase 2: the phase 3 gates
  compare Python and Go on snapshots built by Python, so they do not need retain parity. Only
  `internal/embeddings` and `internal/llmtrace` from phase 2's providers track are needed; they should go first in phase 2.
  This brings the phase 6 shadow closer (recall + retain are the main Hermes traffic, 17 F6).
- **A2 (D8).** "pgx without a named statement cache for recall SQL" should be extended to the whole pool: asyncpg in
  Python runs with `statement_cache_size=0` for all queries (03 §6.2, §8 item 6), and the phase 2 plan already
  assumes this for the whole pool. The mode is `QueryExecModeDescribeExec`, not phase 1's `QueryExecModeExec`
  (P3.6: the server infers parameter types, as with asyncpg). Until phase 1 changes the pool mode, recall
  passes `DescribeExec` as a query argument; no second pool is introduced.
- **A3 (D5), revised after phase 0.** The reference's recall SQL carries the RP-3h tie-breaks (patch 08): without them the phase 0
  gates are red (S21a, L01). Go produces the same SQL text, the P3.4/P3.5 goldens are generated on the reference with patches
  01–08 (§1.3 item 4). The other `LIMIT`s without a tie-break are made deterministic by comparing on one DB.
- **A4 (D6).** An "exact mode without HNSW" is not required for recall: on one DB both servers read the same
  HNSW index, so E2 (with indexes, as in prod) is also compared exactly and catches plan errors better.
  `VECTOR_INDEX_MIN_ROWS=1e9` stays for E1 and for phases 2/4, where the servers have different DBs.
- **A5 (D7).** Decide on the prod config from the P3.12/P3.22 data (how many queries change their window when
  the languages are narrowed), not in advance.
- **A6 (properties from the brief).** "Token-budget selection never exceeds budget" and "RRF independent of arm order"
  are false as the brief states them (05 §8, §4, §12); in G3-H they are replaced by exact statements.
- **A7 (D9).** Removing `typesafe` and the real rerankers contradicts the system test environment (13 §1;
  05 §5.4); decide before phase 5 (Q5). *README decision:* the Cohere-compatible reranker is phase 5's P5.30; phase 4 runs the
  system tests with `RERANKER_PROVIDER=rrf` (DV4-15).

## Appendix B. Phase decision log

(filled in by the implementer: the P3.14 decision with `match_rate`, the classes and the chosen path A/B.)

**B1. P3.14, 2026-12-07: path B.** The adapter to `github.com/markusmobius/go-dateparser` v1.4.8 (one language from
P3.13's `BestLanguage`, `CurrentTime` = the wall clock of `ref`, `PreferredDateSource=Past`, the result is naive) on 3 022
dateparser-path rows from `testdata/temporal/expected.en-ru-de.jsonl`: `match_rate` of the final window **0.8746**
(2 643 / 3 022; en 0.815, ru 0.944, de 0.990), the match lists are equal on 2 588 rows. The path A threshold (≥ 0.95)
is not reached, so decision B does not depend on the number of classes (there are 10). Mismatch classes (rows):
`dotted-numeric-date` 168 (dots inside dates, 1.5.1: `15.01.2024` → only `2024`; `DD.MM.YY` is not found),
`day-part-words` 44 (`this morning`, `tonight`), `this-next-weekday` 40 (1.5.0: this/next + weekday without
PREFER past), `am-pm-time` 35 (`at 11am` → month 11), `dates-joined-by-words` 28 (1.5.0: `between X and Y`),
`number-words-13-99` 24 (1.5.0), `fortnight-century` 20 (1.5.0), `extra-match-not-a-date` 9 (1.5.0: numbers that
do not give a date → None; `year` alone), `span-split` 8 (`31 february 2020`), `time-of-day-past` 3 (time with an aware
`ref`). Even a full patch of the largest class gives 0.930 < 0.95. p50 0.14 ms, p99 4.1 ms, max 23 ms (Apple M5 Pro, one
thread). Dependency graph: `go list -deps ./cmd/hindsight-api | grep -E 'go-git|cobra'` is empty; the
go-dateparser packages pull in only `go-dateutil/v2/relativedelta` (not go-git, cobra, go-re2, wazero). Next: P3.15 and
P3.16 write our own en/ru/de search in the scope of 05 §6.4 (go-dateparser as a reference), the classes above are their checklist;
go-dateparser stays a test dependency of `spike_test.go` and does not get into the binary. Report:
`docs/reports/phase-3/P3.14.md`, `docs/reports/phase-3/P3.14-dateparse-spike.json`.

## Review: accepted and rejected findings

Source: adversarial review of the phase 3 plan, 2026-12-03. Numbers are the order of the findings in the review (F1–F19).

| Id | Gist | Decision | Reason / where fixed |
|---|---|---|---|
| F1 (blocker) | `bank_info`/`bank_aliases` caches on the real monotonic clock | accepted | confirmed: `bank_stats_cache.py:63` (`time.monotonic()`), TTL 30/10 s (`config.py:2033`, `:2043`); phase 1 already sets these TTL=0. §1.3 item 8, §5.1, P3.9 (`--self` = two processes, a test for an extra `banks` read), risk in §7 |
| F2 (blocker) | G3-C allows accepted mismatches, while G3-D requires zeros | accepted | the link is made mechanical: `deviated_requests`/`deviated_mismatch`/`temporal_diff` in P3.9 (5a), G3-D, the text under §5.3, Q2 |
| F3 (major) | P3.17 is checked on the full corpus without track T | accepted, option (a) | the P3.17–P3.20, P3.23 checks run with `--exclude analyzer_path=dateparser`, the full corpus is P3.24 and P3.21; the §4 dependencies and the §3.1 critical path are recomputed |
| F4 (major) | a UUID tie-break does not carry over between DBs, conflict with phase 0's RP-3 | accepted | confirmed by 14 §0, §5 and phase 0's RP-3 row. Content-based `graph_tie_key`, one patch id (RP-3, graph part), the SQL part of RP-3 does not touch the recall SQL (checked in P3.0/P3.4); tests on a copy with permuted UUIDs in P3.0 and P3.11 (`TestGraphOrderAcrossUUIDs`); P3-D4, A3 |
| F5 (major) | SimpleProtocol breaks G3-D/G3-F; `Exec` sends parameters as text | accepted | P3.6: `QueryExecModeDescribeExec` as a query argument, `TestRecallParamOIDs` (via `pgconn.Prepare` and asyncpg `get_parameters()`, since unnamed statements are not visible in `pg_prepared_statements`); SimpleProtocol removed from the fallbacks; A2 |
| F6 (major) | G3-E "bytes" versus a 1 ULP tolerance; the reference on macOS | accepted, the normalization option | G3-E = bytes after float normalization (≤1e-9), raw bytes as the `bytes_diff_raw` counter under P3-D11; the reference is Linux/glibc (§1.3 item 7, P3.0, P3.22 in a Linux VM on the Mac). Porting glibc `log`/`tanh` was rejected as disproportionate |
| F7 (major) | the SQL log covers phase 1 statements without goldens | accepted | grid C in P3.5 (bank/config/deletion/alias/`list_tags`; `get_memories` and `visible_document_ids` are already in grid B), P3.17 ← grid C, phase 1 edits come with `make gate-p1-cloud`; G3-B |
| F8 (major) | incomplete consolidation call shape | accepted | confirmed by `consolidator.py:3766-3810` and 17 §3.2–3.3. §1.1, P3.18 (≥100 `all_strict` + ≥100 `any`, AST check of the arguments), M3a |
| F9 (major) | E4 goes through `CrossEncoderReranker._rerank`, which is not ported | accepted | confirmed by `reranking.py:394-599`, `RANK_SCORE_PROVIDERS={typesafe,decision_model}`. New task P3.23, a `min_scores.reranker` slice in the corpus (P3.7), `internal/rerank` 120 → 320 lines, E4 in §5.1 |
| F10 (major) | the estimates are too low | accepted | P3.14 with a hard limit, P3.15+P3.16 = 5 agent-days on path B, buffer P3.24 (2 days); total ≈30 agent-days, ≈3 weeks with three sessions (§3.1) |
| F11 (minor) | P3.4 depends on P3.3's tag builders | accepted in modified form | the builders are already in phase 1 (P1.13), so P3.4 depends on the phase 1 prerequisite, not on P3.3; P3.11 ← P3.3 (mirror filters) |
| F12 (minor) | P3.7 requires two identical snapshot builds | accepted | the snapshot is built once, the sha256 of the dump and of the canonical `hsdump` in `snapshots.lock`; the consolidation recording is substep P3.7b (a secret or MAC-ONLY, its own token budget), P3.9 ← P3.7b. I did not add a "replay with 0 misses" check: it would again require consolidation determinism |
| F13 (minor) | no `synchronize_seqscans=off`; `n_mod_since_analyze` catches `llm_requests` | accepted | P3.9 (1) uses phase 0's `postgresql.exact.conf` and writes `SHOW` to the report; the `n_mod_since_analyze` check only for the tables recall reads; §2 item 4a, §7 |
| F14 (minor) | FlashRank downloads the model at the start of Python E1 | accepted | confirmed by `cross_encoder.py:1286-1300`, `config.py:1697`, 17 F10/§6. P3.0 (6): preloading into `$HS_CACHE/flashrank`, the cache dir key in the profiles, preflight fails without the model; MAC-ONLY as the fallback |
| F15 (minor) | `llm_requests` rows from recall are not compared | accepted in modified form | the records are buffered (`llm_trace.py:866-900`), so the comparison is over the whole run, not per request: INSERTs from the log by `application_name`, phase 2 tuples, the `llmtrace_diff` counter (P3.9 (5b), G3-D, §1.2) |
| F16 (minor) | the 1 ms graph timeout test is flaky | accepted | confirmed by `link_expansion.py:347-363`, `:437-441`. P3.11: a deterministic `TimeoutError` hook, comparing only the fallback statement, a separate `[]` check for observation |
| F17 (minor) | reimplementing `fromisoformat`/`tokenize_query` from phase 1 | accepted and extended | confirmed by phase-1 P1.7, P1.8. Besides `pyiso` and `pyre.SubNonWord`, phase 1 already does `internal/tags` (builders P1.13, fuzzy P1.28), so P3.3 is cut down to the mirror filters; `pyfmt` 200 → 100, `tags` 700 → 200 lines; §2, §3, P3.2, P3.3, P3.4 |
| F18 (minor) | no 504/499/`rerank.{prune,dedup}`/`metadata` and no recall SDK run | accepted | confirmed by 01 §4.5 (504), §1.3. P3.19 (cases in the goldens, the splitproxy switch), G3-K |
| F19 (minor) | "no map iteration in output" cannot be checked by a linter | accepted | G3-I: `recall-compare --go-self` (two Go processes), `go_self_diff = 0`; the item is removed from the linter criteria |

Added during the revision (not from the review): the FMA fusion risk on arm64 (§7), since P3.22 runs Go in a
Linux VM on the Mac (arm64), while the cloud is amd64.

Assumptions made during the revision: a Linux VM on the Mac (lima/OrbStack) is available for P3.22; the FlashRank model
can be downloaded once into the sandbox or brought in as a cache; the RP-3 row in phase 0's `docs/deviations.md` will be
brought to the content key by task P3.0 if phase 0 framed it differently.
