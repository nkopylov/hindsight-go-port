# 14 — Determinism inventory and record/replay harness feasibility (Hindsight 1.3.0 → Go)

Scope: every source of nondeterminism in `reference/hindsight-api-slim/hindsight_api` (clock, randomness,
concurrency/ordering, DB-side), the record/replay proxy design, canonical DB dump, exact-mode knobs, and
where the harness can run (cloud Linux sandbox vs the user's Mac). Paths are relative to `hindsight_api/`
unless stated. Adjacent notes reused: 03 (DB nondeterminism §8), 05 (recall §9), 07 (queue), 08 (providers §14-15).

## 0. TL;DR

* Clock reads: 83 direct `datetime.now` call sites (64 in kept code) + 6 `time.time` id stamps + 146 SQL `now()` +
  35 `DEFAULT now()` columns. Python and Postgres compare each other's timestamps (retry/claim, refresh intervals),
  so **both must read one fake clock**. Verified today: libfaketime with a shared `FAKETIME_TIMESTAMP_FILE`
  freezes CPython (uv build and Homebrew) and pg0's Postgres 18.1 on the user's Mac (SIP on, direct exec only) and
  Python 3.13 + PG 18 in a Linux container; asyncio keeps working (monotonic stays real). Postgres timeouts stop
  firing under a frozen clock → disable them. Go uses an injected `clock.File` reading the same file.
* Randomness that matters is ids: 40 `uuid4` sites + 10 `gen_random_uuid()` columns; ids reach LLM prompts (reflect
  tools) and the model echoes them. Solution: per-request UUID labelling in the proxy key and response relabelling;
  ordinal labels by content refinement in the dump. No seeding needed. `random.*` is jitter only.
* Concurrency: of the 38 raw `gather`/`TaskGroup` hits ~9 sites change writes or request bodies. Config can serialise
  all but one: streaming retain queues chunks in completion order and the embedding coalescer has 4 hard-coded
  slots. Fix: proxy delays LLM replies (embeddings immediate) + 10-run determinism gate; Go commits in chunk order.
* Proxy `hsreplay`: base-URL redirection (`LLM_BASE_URL`, `EMBEDDINGS_OPENAI_BASE_URL`; embeddings provider
  `openrouter` is hard-coded and cannot be redirected → use provider `openai`), JCS-canonical keys, per-text
  embedding keys with base64 float32 passthrough (bit-exact), miss → HTTP 403 (the only fail-fast status) + diff
  against the nearest record of the same pipeline step.
* `hsdump`: 30-table policy file, content-based UUID→ordinal refinement, timestamps as `T0+s`, vectors as hashes,
  calibrated volatile-key list, tolerant float/tie-group differ.
* Cloud vs Mac: everything runs on Linux without Docker (apt postgres-18 + pgvector + faketime, uv, Go). The Mac is
  needed only for keys (unless provided as secrets), the private `family` corpus, paid-judge evals and the
  familyclaw shadow. Record non-private fixtures once and commit them; the rest of the loop can live in the cloud.

## 1. Counts (verified)

Commands: `/tmp/h14/counts.sh` and `/tmp/h14/kept.sh` (plain `grep -rnoE --include='*.py'` over
`hindsight_api/`; "kept" excludes `alembic/`, Oracle (`engine/db/ops_oracle.py`, `engine/db/oracle.py`,
`engine/sql/oracle.py`), `knowledge/`, `admin/`, `engine/transfer/` and the dropped OAuth/CLI providers
`engine/providers/{codex,chatgpt,claude_code,fireworks,nous,cloud,xai}*`). 395 `.py` files, 197 536 lines.

| Pattern | all | kept | Notes |
|---|---|---|---|
| `datetime.now(` | 81 (40 files) | 62 | +2 `_dt.now(` in `api/http.py:4378,4409`; 1 of the 81 is a docstring (`alembic/.../b5d4e3f2a1c9…py:8`) |
| SQLAlchemy `server_default=func.now()` | 10 | 10 | `models.py:120-349` (ORM mirror only; real DDL comes from migrations) |
| SQL `now()` / `NOW()` in Python SQL text | 234 | 146 | top: `memory_engine.py` 49, `worker/poller.py` 22, `db/ops_postgresql.py` 16 |
| `CURRENT_TIMESTAMP` in SQL | 1 | 1 | `engine/retain/orchestrator.py:105` (SQL keyword, cannot be shadowed by a function) |
| `time.time(` | 16 | 6 | ids only: `memory_engine.py:9996,16437`, `reflect/agent.py:544,2609`, `metrics_multiworker.py:165`, `retain/orchestrator.py:1704` |
| `time.monotonic(` | 93 | 91 | deadlines, cooldowns, timeouts; `perf_counter(` 268 (durations/logs) |
| `uuid4(` | 56 | 40 | `uuid1` 0 |
| `random.<fn>(` | 10 | 10 | all jitter/sampling, none feeds data (see §3) |
| `secrets.` | 6 | 0 | only dropped OAuth providers |
| `os.urandom`, `np.random` | 0 | 0 | |
| `asyncio.gather(` | 50 | 37 | 1 of the 37 is a docstring (`cancellation.py:38`) → 36 real |
| `asyncio.TaskGroup(` | 2 | 1 | `memory_engine.py:18658` |
| `create_task(` / `ensure_future(` | 30 / 11 | 24 / 10 | |
| `to_thread(` / `run_in_executor(` | 24 / 18 | 12 / 18 | mostly model init, CPU offload, pg0 control |
| `asyncio.wait(` | 14 | 14 | |
| DB `DEFAULT now()` columns (schema dump `03-schema-public-1.3.0-dim1536.sql`) | 35 | | 23 tables, see §5 |
| DB `DEFAULT gen_random_uuid()` columns | 10 | | |
| Identity sequences | 2 | | `mental_model_history.id`, `observation_history.id` |
| `ORDER BY <db-timestamp>` in SQL (single-line regex) | 59 kept | | 18 of them have an `, id`/`operation_id` tiebreak on the same line |

Brief numbers: "87 now()" does not match any single grep. Closest decompositions: 81 `datetime.now(` + 2 `_dt.now(` +
1 `CURRENT_TIMESTAMP` + 3 `utcnow()` helper wrappers (`retain/orchestrator.py:183`, `memory_engine.py:1870`,
`query_analyzer.py:28`) = 87 — plausible but unconfirmed. Real wall-clock reads in Python: **83 direct call sites
(64 in kept code)**, plus third-party implicit reads (dateparser when no `RELATIVE_BASE`, croniter, asyncpg none).
"38 order-dependent places": 37 `asyncio.gather(` hits in kept code + 1 `TaskGroup` = 38 — matches as a raw grep count,
but only ~14 of them can change DB writes, LLM request bodies or response order (classified in §4).

## 2. Clock sources (Python side)

All wall-clock reads go through `datetime.now(...)`, `time.time()`, three helpers (`utcnow()` at
`engine/memory_engine.py:1870` and `engine/retain/orchestrator.py:183`; `default_reference_date()` at
`engine/query_analyzer.py:27`) or third-party code (dateparser without `RELATIVE_BASE`, croniter given a base).
`time.monotonic`/`perf_counter` (359 hits) only drive deadlines, cooldowns and durations; they must stay real
(asyncio's loop clock is `time.monotonic`).

Classification of the kept call sites by what they influence (the property that matters for replay):

| Class | Sites | Effect if not frozen |
|---|---|---|
| **A. Enters an LLM request body** (changes the replay key) | `engine/reflect/prompts.py:45` (`## Current Date and Time`, minute precision, used by every reflect/mental-model prompt via `_current_datetime_section`, `prompts.py:617,1208`); `engine/retain/orchestrator.py:4939` (`event_date` defaults to now → fact-extraction prompt date anchor); `engine/query_analyzer.py:35` (dateparser `RELATIVE_BASE`, `:431`) → temporal window → which memories reflect's tools return; `engine/search/reranking.py:466` (`Current date:` in LLM-reranker prompt; reranking is off in prod) | key miss on every reflect call and on every retain without `event_date` |
| **B. Written to the DB by Python** | `consolidation/consolidator.py:2251` (`mark_consolidated` stamp), `:4212` (observation `event_date`/`mentioned_at` default), `memories/pg/entity_resolver.py:602` (cooccurrence `last_cooccurred`), `memories/pg/graph.py:696` (`claimed_at`), `worker/poller.py:1402,1426,1451` and `memory_engine.py:5357,5380,5477,5489,5832` (`next_retry_at` / defer), `webhooks/manager.py:90,174`, `operation_runs.py:105`, `engine/audit.py:114,332,339`, `engine/llm_trace.py:799`, `memory_engine.py:5728` (webhook `last_attempt_at` in operation metadata), `:5897` (progress snapshot `at`), directive/observation model defaults (`directives/models.py:30,33`, `reflect/observations.py:50,73,81`) | dump diff unless normalised; mixed with DB `now()` values in comparisons (below) |
| **C. Decides control flow** | `memory_engine.py:5034` (mental-model min refresh interval vs DB `last_refreshed_at`), `:24847` (vector-index maintenance resubmit window), `engine/maintenance.py:338,439,486,679` (retention cutoffs, cron due), `reflect/observations.py:140` (trend), `memory_engine.py:17678,17695,14961,15197` (timeseries windows), `_recall_scoring_now` `memory_engine.py:1875` (recency boost when no `question_date`), `providers/openai_compatible_llm.py:831,902` (rate-limit reset), `engine/tei_retry.py:56`, `embeddings.py:1179` | different branch taken; recall scores drift with wall time |
| **D. Logs / ids only** | `recall_id`/`reflect_id` (`memory_engine.py:9996,16437`, `reflect/agent.py:544`), `reflect/agent.py:2609`, `search/tracer.py:400`, `config.py:2642`, `mcp_tools.py:1079,1087`, `api/http.py:4378,4409`, `extensions/model_call.py:192`, `memory_engine.py:2542` (refresh trace `recorded_at`, stored in MM history JSON → class B) | strip from comparisons |

Mixed-clock hazard: classes B and C compare Python-written times with DB-written `now()` (e.g. `memory_engine.py:5033-5035`
compares Python `now` with `last_refreshed_at` that SQL stamps with `now()`; the poller writes Python `retry_at` and
claims with `next_retry_at <= NOW()`). **Python and Postgres must therefore read the same fake clock**; freezing only
the API process (the brief's plan) makes retries fire immediately and refresh/cron gates misfire.

## 3. Randomness sources

| Source | Sites (kept code) | Data effect | Exact-mode handling |
|---|---|---|---|
| `uuid.uuid4()` (40) | Python-minted row ids: observations `consolidation/consolidator.py:4218`, `memories/base.py:4578`; document ids when absent `retain/orchestrator.py:1734,1961`, `api/http.py:9833,10178`; `banks.internal_id` `retain/bank_utils.py:399` (→ per-bank index *names*); operation ids `memory_engine.py:4796,23883,24319,24415`, `webhooks/manager.py:126,209`, `engine/task_backend.py:243`; mental models / pages `mm-`/`kf-`/`kp-` + hex `memory_engine.py:18437,20959,21020,21034`; webhook ids `api/http.py:9475`; trace/audit ids `llm_trace.py:368,369,834,934`, `audit.py:292`, `operation_runs.py:99`; tool-call ids `providers/tools_via_schema.py:192` (stripped before the wire by `as_text_messages`, `:321-373`) | ids appear in DB, API responses **and LLM prompts** (reflect tools return `"id": str(row["id"])`, `reflect/tools.py:291,380,818`; the model answers with those ids in `expand(memory_ids=…)`) | UUID canonicalisation in proxy keys (§7.3) and dump (§8); no seeding needed |
| DB `gen_random_uuid()` (10 columns) | `memory_units.id`, `entities.id`, `async_operations.operation_id`, `mental_models.id`, `directives.id`, `webhooks.id`, `audit_log.id`, `llm_requests.id`, `invalidated_memory_units.id`, `banks.internal_id` | same as above; Postgres path gets `memory_units` ids from `INSERT … RETURNING` (`memories/base.py:1518-1525` docstring) | same |
| `random.uniform/random` (10) | backoff jitter: `worker/poller.py:87`, `engine/tei_retry.py:92,94`, `engine/maintenance.py:255`, `engine/remote_retry.py:181`, `engine/db_utils.py:33`, `memory_engine.py:8201,8248,8485`; sampling `metrics.py:996` | timing only (which retry wins a race) | retries 0, `MAINTENANCE_START_JITTER_SECONDS=0` (`config.py:2548`) |
| `secrets.*` | dropped OAuth providers only | none | — |
| CPython `set`/`frozenset` iteration order of `str` | `pg/link_expansion.py:262-265`, `list(VALID_RECALL_FACT_TYPES)` (doc 05 §9 #1-2) | tie order differs between two Python processes | `PYTHONHASHSEED=0` for every Python run; Go tie-breaks deterministically and the corpus avoids those ties in exact gates (doc 05) |
| HNSW level assignment (pgvector) | per-bank partial HNSW indexes + `idx_mental_models_embedding*` | approximate top-k depends on build | exact mode (§9); pgvector RNG seeding not verified here |

## 4. Concurrency / completion-order sources

`asyncio.gather` returns results in argument order, so a gather only matters when its tasks **write** (DB rows,
sequences, `now()` per transaction), **share mutable state**, or **emit LLM/embedding requests whose bodies depend
on timing**. Classification of the 36 real `gather` + 1 `TaskGroup` + the relevant `create_task` sites (kept code):

### 4.1 Order-dependent (can change DB content, request bodies or output order)

| # | Site | What races | Knob that serialises it | Residual |
|---|---|---|---|---|
| 1 | Streaming retain producer/consumer `retain/orchestrator.py:3147` (`create_task(_extract_one)` per chunk), `:3158` gather, `:3833-3836` | chunks are queued in **completion** order (`:3115`) and the consumer batches them in queue order without sorting (`:3221-3283`; only `chunk_index` is fixed from `global_idx`, `:3291-3297`). Batch composition, unit insert order, entity resolution order, `gen_random_uuid()` order and per-transaction `now()` all follow LLM latency. The pipeline is used for every retain (`:2203` "Always use the streaming pipeline") | `LLM_MAX_CONCURRENT=1` and `RETAIN_LLM_MAX_CONCURRENT=1` serialise the LLM calls (`_FairQueue`, FIFO by arrival within one document, doc 08 §2.2) but the per-chunk embedding call still races the next chunk's LLM call | **not fully closable by config.** Fix in harness: proxy delays LLM replies by a constant (e.g. 150 ms) and answers embeddings immediately, so chunk *i* is queued before chunk *i+1* finishes; verify by the phase-0 two-run gate. Go: always commit in `global_idx` order (one of Python's legal orders; no deviation needed) |
| 2 | `CoalescingEmbedder` `retain/embedding_coalescer.py:100-211`, created at `orchestrator.py:3052` with the hard-coded `MAX_CONCURRENT_REQUESTS = 4` (`:29`) | the `input` list of each `/embeddings` request is whatever callers had parked at dispatch time | none (constant, not configurable) | proxy must key embeddings **per text**, not per request (§7.4) |
| 3 | Final ANN link pass `retain/orchestrator.py:2359-2387` (`_ANN_PARALLELISM` connections insert `memory_links`) | insert order/transaction `now()` of `memory_links.created_at` | none | content is a set; dump sorts links by (from,to,type) and normalises `created_at` |
| 4 | Retain groups `retain/orchestrator.py:1835` (documents of a batch) and sub-batches `memory_engine.py:7942-8072` | concurrent groups write units/entities of different documents; entity upserts race on shared names | `RETAIN_SUBBATCH_CONCURRENCY=1` (default 1, `config.py:2381`); `RETAIN_MAX_CONCURRENT=1` (default 4, `:2377`); corpus: one document per retain call in exact gates | groups inside one call still run concurrently → keep exact-gate retains single-document |
| 5 | Consolidation tag groups `consolidation/consolidator.py:110-132` | up to `CONSOLIDATION_LLM_PARALLELISM` (default 4, `config.py:2249`) groups write observations, `observation_history` identity ids, source links | `CONSOLIDATION_LLM_PARALLELISM=1` | — |
| 6 | Worker slots `worker/poller.py:1220` (`create_task` per claimed task) | consolidation, graph_maintenance, mental-model refresh, webhook delivery of different banks run together; claim order `ORDER BY created_at` with ties (doc 03 §8.4) | `WORKER_MAX_SLOTS=1` (default 10, `config.py:2366`), single process (`WORKERS=1`) | ties on `created_at` under a frozen DB clock resolve by heap order (stable for identical insert sequences; Go must insert in the same order) |
| 7 | Fire-and-forget writes `engine/background_writes.py:36` (LLM trace `llm_trace.py:864-866`, audit `audit.py:253`, `retain/orchestrator.py:457`) and page index `memory_engine.py:18180-18231` | rows land after the HTTP response | drain before dumping: wait until `pending==0` (no knob); `AUDIT_LOG_ENABLED=false` (default, `config.py:2493`) | exclude `llm_requests`/`audit_log` from the exact dump (or compare as multisets after normalisation) |
| 8 | Reflect parallel tool calls `reflect/agent.py:1760` | each tool runs a recall; recalls do not write except trace rows; results gathered in order | none needed | trace-row order only |
| 9 | Embedding batch fan-out `engine/embeddings.py:291-300` | request order only; results re-sorted by `index` (`embeddings.py:1197`) | `EMBEDDINGS_MAX_CONCURRENT_REQUESTS=1` (default 8, `config.py:1503`) | none once keyed per text |

### 4.2 Order-independent (pure reads or results consumed in argument order)

`config_resolver.py:386`, `engine/storage/base.py:79`, `engine/memories/postgres.py:242` (graph arm per fact type),
`engine/retain/bank_utils.py:1060`, `memory_engine.py:10360` (query embedding ‖ temporal parse), `:10037`
(documents prefetch), `:18658` (TaskGroup of delta-gate LLM questions — each request body is independent of order),
`retain/fact_extraction.py:2779,2904,3748` (per-item extraction; results flattened in input order),
`consolidation/triage.py:206`, `reflect/agent.py:1073,1781`. Reranker/decision-model gathers
(`cross_encoder.py:739,964,1180,2244`, `decision_model.py:413,450,761`, `search/decision_reranker.py:174,218`) are off
in production. Startup/shutdown gathers (`memory_engine.py:1074,6604,7118`, `api/http.py:555`) do not touch data.

### 4.3 Race-sensitive request *sets* (not just order)

* Retain recovery skips chunks whose hash is already committed (`orchestrator.py:3134-3138`), so an interrupted
  run changes which LLM requests are issued — the harness must never interrupt a recording.
* `link_expansion_timeout` (10 s, `config.py:2015`) silently drops the graph arm under load (doc 05 §9 #9) — set 60 s.
* Wall-clock ceilings (`RETAIN_WALL_TIMEOUT`, `CONSOLIDATION_WALL_TIMEOUT`, `REFLECT_WALL_TIMEOUT`, doc 07 §4.1) use
  `time.monotonic` and stay real; set generous values so a slow recording never trips them.

## 5. DB-side nondeterminism

Source: schema dump `docs/research/03-schema-public-1.3.0-dim1536.sql` (awk over `CREATE TABLE` blocks) + grep of
SQL text in kept Python code. Complements doc 03 §8.

* **`DEFAULT now()` — 35 columns in 23 tables**: async_operations(created_at, updated_at), attachments(created_at),
  audit_log(started_at), bank_aliases(created_at), bank_stats_cache(computed_at), banks(created_at, updated_at),
  chunks(created_at), directives(created_at, updated_at), documents(created_at, updated_at), entities(first_seen,
  last_seen), entity_cooccurrences(last_cooccurred), entity_maintenance_queue(enqueued_at),
  graph_maintenance_queue(enqueued_at), invalidated_memory_units(created_at, invalidated_at, updated_at),
  kb_documents(created_at, updated_at), knowledge_pages(created_at, updated_at), llm_requests(started_at),
  memory_links(created_at), memory_units(created_at, updated_at), mental_model_history(changed_at),
  mental_models(created_at, last_refreshed_at), observation_history(changed_at), webhooks(created_at, updated_at).
* **146 `now()` + 1 `CURRENT_TIMESTAMP` in kept SQL text** (claims, `next_retry_at <= NOW()`, `updated_at = now()`,
  retention sweeps, bank-stats TTL `engine/bank_stats_cache.py` 6×). PL/pgSQL maintenance routines from migrations
  also call `now()` (doc 03 §2.1). `now()` = transaction start → all rows of one transaction tie.
* **`gen_random_uuid()` — 10 columns** (listed in §3); `engine/sql/postgresql.py:306-307` also emits it in SQL text
  via `generate_uuid()`.
* **Identity sequences**: `mental_model_history.id`, `observation_history.id` (dump `:811-815`, `:871-875`). Values
  depend on global insert order across banks; gaps appear on rollback.
* **Ordering without a total tiebreak**: 59 single-line `ORDER BY <db timestamp>` in kept SQL, only 18 with an
  `id`/`operation_id` tiebreak on the same line — and an `id` tiebreak is itself random (UUIDs) across runs, so
  "deterministic" orders like `ORDER BY created_at DESC, id` still differ **between two Python runs** whenever
  `created_at` ties (always within one transaction, and everywhere under a frozen clock). Response lists ordered
  this way must be compared after mapping ids to ordinals *by content*, or as tie-group multisets (§8.4).
* **Planner-dependent row order** for queries without `ORDER BY` (doc 05 §9 #5, #7; doc 03 §8.4): affected by
  `synchronize_seqscans` (a seq scan may start mid-table when another scan of the same table runs), parallel query
  (`max_parallel_workers_per_gather`), and statistics freshness (auto-analyze timing; BM25 term selection reads
  `pg_stats`, doc 05 §9 #6). Hindsight already sets `jit=off` per connection (`memory_engine.py:6729`).
* **HNSW**: per-bank partial indexes are created at bank creation when `VECTOR_INDEX_MIN_ROWS=0` (default,
  `config.py:2569`); `idx_mental_models_embedding*` is a global HNSW index from migrations. ANN results are
  approximate and build-dependent; `ANN_ITERATIVE_SCAN=true` (default, `config.py:1851`) resumes scans.
* **pg_trgm** entity resolution: `pg_trgm.similarity_threshold` is set per connection (`memory_engine.py:6719`);
  candidate order without tiebreak is planner-dependent (doc 03).
* **Postgres version**: production pg0 is 18.1 (`~/.pg0/installation/18.1.0`); `pg_dump` 18 emits a random
  `\restrict` token (doc 03 §7).

Postgres-server settings for the exact harness (both Python and Go runs, set in `postgresql.conf` / `-c`):
`timezone=UTC`, `autovacuum=off` (plus explicit `ANALYZE` at fixed scenario points), `synchronize_seqscans=off`,
`max_parallel_workers_per_gather=0`, `jit=off`, `statement_timeout=0`, `lock_timeout=0`,
`idle_in_transaction_session_timeout=0` (see §6.3 on timeouts under a frozen clock), `fsync=off`,
`full_page_writes=off` (speed only).

## 6. Freezing time: options and verified experiments

### 6.1 Experiments run on the user's Mac (2026-12-03; macOS 26.5.2 arm64, SIP enabled, libfaketime 0.9.13 from Homebrew)

Probe scripts: `/tmp/h14/ft_probe.py` (prints `datetime.now`, `time.time`, runs `asyncio.sleep` + `wait_for`) and
`/tmp/h14/pg_probe.sh` (initdb + `postgres` from pg0's 18.1 build under libfaketime).

| # | Setup | Result |
|---|---|---|
| 1 | `faketime '2026-01-01 00:00:00' <uv cpython 3.12>` | injected, but the wrapper's default is *start-at* (clock ticks) and the date is parsed in local TZ (got `2025-12-31T23:00:00.38Z`, advancing) |
| 2 | `TZ=UTC FAKETIME_DONT_FAKE_MONOTONIC=1 faketime -f '2026-01-01 00:00:00' <uv cpython>` | **frozen**: `2026-01-01T00:00:00+00:00` before and after a 250 ms asyncio sleep; `asyncio.sleep`/`wait_for` work (monotonic advanced 0.253 s) |
| 3 | `DYLD_INSERT_LIBRARIES=/opt/homebrew/lib/faketime/libfaketime.1.dylib DYLD_FORCE_FLAT_NAMESPACE=1 FAKETIME_TIMESTAMP_FILE=clock.txt FAKETIME_NO_CACHE=1` | frozen at the file's value (`2026-02-02T10:00:00Z`) — **file-driven clock works** |
| 4 | same env but launched through `/bin/sh -c` | **not faked** (real 2026-12-03 time): SIP strips `DYLD_*` when a protected binary is in the exec chain |
| 5 | Homebrew `python3.14` | frozen as in #2 |
| 6 | pg0's `postgres` 18.1 (ad-hoc signed, no hardened runtime per `codesign -dv`) started **directly** under #3 env | `now()`, `clock_timestamp()`, `statement_timestamp()` all equal the file value; `DEFAULT now()` rows get it; after rewriting the file the next transaction sees the new value; `CREATE EXTENSION vector` + `vector(3)` insert fine; shutdown clean |
| 7 | #6 + `SET statement_timeout='300ms'; SELECT count(*) FROM generate_series(1,30000000)` | **query completed; the timeout never fired** — Postgres timeouts compare wall-clock timestamps, so under a frozen clock they are dead |

| 8 | **Linux**: `pgvector/pgvector:0.8.7-pg18-trixie` (aarch64, OrbStack) + `apt install faketime python3` (libfaketime 0.9.10, Python 3.13.5), `LD_PRELOAD=…/libfaketime.so.1 FAKETIME_TIMESTAMP_FILE FAKETIME_NO_CACHE=1 TZ=UTC`; script `/tmp/h14/linux_probe.sh` | Python frozen at file value, asyncio sleeps fine (with and without `FAKETIME_DONT_FAKE_MONOTONIC`); PG 18 started **through `sh -c`** (no SIP on Linux) frozen, follows file change, `vector` extension and `gen_random_uuid()` fine; `statement_timeout=300ms` again never fired |

Also observed: on macOS CPython's `time.monotonic` is not affected even without `FAKETIME_DONT_FAKE_MONOTONIC`
(re-run of probe #2 without the flag: still frozen wall clock, monotonic advanced 0.253 s), so asyncio is safe; on Linux (probe #8) monotonic also stayed real in file-timestamp mode; keep the flag set anyway.

### 6.2 Conclusions

1. **libfaketime works on the Mac** for both the Python reference and Postgres, provided every process is exec'd
   directly (no `/bin/sh`, `/usr/bin/env`, `pg_ctl` — which uses `system()` → `/bin/sh` — or SIP-protected
   interpreters). `uv run` is a non-protected binary; whether it preserves `DYLD_*` into the child was **not
   verified** — call the venv's `python` directly. pg0's own launcher was not tested; the harness should not use
   `pg0://` URLs: start `~/.pg0/installation/18.1.0/bin/postgres -D … -c timezone=UTC …` itself and pass a
   `postgresql://` URL to both servers.
2. **Clock model: frozen per step, file-driven.** One file `clock.txt` (`YYYY-MM-DD hh:mm:ss[.ffffff]`, UTC) is the
   single source of truth. Postgres and Python read it via libfaketime (`FAKETIME_TIMESTAMP_FILE`,
   `FAKETIME_NO_CACHE=1`, `TZ=UTC`, `FAKETIME_DONT_FAKE_MONOTONIC=1`); Go reads it through its injected clock
   (`clock.FileClock`). The harness advances it between scenario steps (e.g. +1 s per step, +N days for
   retention/cron scenarios) and only while the system is quiescent (§7.7). Within a step every reader sees the same
   instant → minute-precision reflect prompts, `event_date` defaults, retry stamps and DB defaults agree.
3. **Go is not affected by libfaketime** on Linux (vDSO, no libc) and must not depend on it on macOS either (Go
   calls libSystem there; interposition is possible but untested). The injected clock is mandatory, as the brief
   says. Every `time.Now()` in Go server code goes through `clock.Now()` (lint rule: forbid `time.Now` outside
   `internal/clock`).
4. **Consequences of a frozen clock that the harness must absorb**: (a) Postgres `statement_timeout`,
   `lock_timeout`, `idle_in_transaction_session_timeout`, `pg_sleep` and `deadlock_timeout` checks never trigger →
   set Hindsight `DB_STATEMENT_TIMEOUT=0` (default 600 s, `config.py:2301`) and keep tests free of lock waits;
   (b) autovacuum/checkpoint timing stalls → `autovacuum=off`, explicit `ANALYZE`; (c) Python `asyncio` deadlines
   are real (monotonic) and unaffected; (d) `created_at` ties everywhere inside a step → see §5 ordering.
5. **Alternative without libfaketime (fallback if it breaks on Linux/CI)**: in-process patching with the
   `time-machine` package from a harness `sitecustomize.py` (patches `datetime.now`, `time.time`, not monotonic;
   not tested here), plus for Postgres: `ALTER TABLE … ALTER COLUMN … SET DEFAULT harness.now()` on the 35 columns
   and `search_path = harness, pg_catalog, public` so unqualified `now()` in SQL text resolves to `harness.now()`
   (PostgreSQL resolves user functions before built-ins only when `pg_catalog` is listed explicitly after them).
   This does **not** cover `CURRENT_TIMESTAMP` (`retain/orchestrator.py:105`) or `now()` inside PL/pgSQL routines
   whose `search_path` is pinned, and it alters the schema. Use only if libfaketime is unavailable.
6. **Docker/Linux is not required for clock control** on this Mac (contradicts the brief's implicit
   "libfaketime on macOS is hard" assumption — it works with the direct-exec rule). Docker (OrbStack is installed:
   `/usr/local/bin/orbctl`, `/opt/homebrew/bin/docker`) remains useful for a reproducible Linux image shared with the
   cloud sandbox (§10).

## 7. Record/replay proxy design (`hsreplay`)

One Go binary, run **outside** libfaketime (it talks TLS to OpenRouter; a faked clock would also break cert checks
and latency logs). Both the Python reference and the Go port point at it; the servers get a dummy API key, the proxy
holds the real `OPENROUTER_API_KEY` (never written to fixtures).

### 7.1 Interception points (env, both servers)

| Traffic | Env | Notes |
|---|---|---|
| Chat (all ops) | `HINDSIGHT_API_LLM_PROVIDER=openrouter`, `HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:$P/v1`, `HINDSIGHT_API_LLM_MODEL=<prod model>`, `HINDSIGHT_API_LLM_API_KEY=dummy` | keep provider `openrouter` so the body keeps `provider.require_parameters` (doc 08 §3.2). Per-op overrides `HINDSIGHT_API_{RETAIN,REFLECT,CONSOLIDATION,MENTAL_MODEL_REFRESH}_LLM_BASE_URL` (`config.py:484,526,540,560`) must be unset or also point at the proxy; `DECISION_MODEL_*` off |
| Embeddings | `HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai`, `HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://127.0.0.1:$P/v1`, `HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=openai/text-embedding-3-small`, `…_OPENAI_DIMENSIONS` = whatever production sets | provider `openrouter` **cannot be redirected**: base URL is hard-coded `https://openrouter.ai/api/v1` (`engine/embeddings.py:2690-2701`, no env). Provider `openai` builds the same `OpenAIEmbeddings` request (`embeddings.py:2660-2674` vs `:2697-2708`) |
| Reranker | off (prod); if ever on: `HINDSIGHT_API_RERANKER_OPENROUTER_BASE_URL` (`config.py:666`) | |
| Webhooks | harness receiver URL + `HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS=127.0.0.1` (as system tests do, `hindsight-system-tests/.../server.py:208`) | record delivered payloads for diff |

Why not an `HTTPS_PROXY` MITM: needs a CA in both trust stores and sees TLS framing; base-URL redirection is
sufficient and is what `hindsight-system-tests` already relies on (`server.py:139-212`).

### 7.2 Endpoints served

`POST /v1/chat/completions`, `POST /v1/embeddings`, `GET /v1/models` (if probed), plus control endpoints:
`POST /_ctl/session {scenario, mode}`, `POST /_ctl/step {name}`, `GET /_ctl/log`, `GET /_ctl/misses`. Anthropic
`/v1/messages` and Gemini are not needed for production parity (drop unless a provider-parity suite is added).

### 7.3 Chat key canonicalisation (exact algorithm)

```
body      := JSON-decode(request bytes)                 # numbers as exact decimal strings
drop      := {"prompt_cache_key", "stream_options", "metadata"} at top level   # doc 08 §14.2 exclusions
             (headers are never part of the key: Authorization, User-Agent, X-Stainless-*, HTTP-Referer, X-OpenRouter-Title)
labels    := {}                                          # per-request, first-appearance order
walk(body) in JCS order (object keys sorted by UTF-16 code units, arrays in order):
    for each string value s:
        s := replace each match of
             UUID   /[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}/
             HEXID  /\b(mm|kp|kf)-[0-9a-f]{32}\b/
             with "⟨U<n>⟩" / "⟨<prefix>-<n>⟩", n = index of first appearance (lower-cased value)
key_obj   := {"endpoint":"chat", "body": walked body}
key       := hex(sha256(JCS(key_obj)))                   # RFC 8785 canonical JSON
```

* Why per-request UUID labelling instead of seeding: memory/observation/entity ids come from Postgres
  `gen_random_uuid()` (unseedable) and Python `uuid4`; reflect tool results put them in the prompt
  (`reflect/tools.py:291,380,818`) and the model answers with them. A label map built from the request alone
  is identical for Python and Go whenever the prompts are structurally identical, and needs no cross-request state.
* Response rewriting: at record time every live UUID in the response that appears in the request's label map is
  replaced by its label; at replay the labels are mapped back to the *current* request's live values. UUIDs in a
  response that were not in the request are stored verbatim and reported (`hallucinated_ids` counter).
* JCS number formatting makes `1`/`1.0` equal and sidesteps Python-repr-vs-Go float formatting **of the body
  itself**; strings are compared exactly after JSON unescaping, so `ensure_ascii` escaping differences in the
  outer body do not matter, while any difference *inside prompt text* (e.g. a tool result rendered with Python's
  `json.dumps` default separators `", "`/`": "` and `ensure_ascii=True` vs Go's `encoding/json`) is a real miss —
  that is the point.
* Timestamps are **not** normalised in exact mode: the shared frozen clock (§6) makes them identical. An optional
  `--normalize-times` (ISO-8601 and `YYYY-MM-DD HH:MM UTC` → offsets from the clock file) exists only for
  production-mode runs.

### 7.4 Embeddings: key per text, not per request

The `input` list of an `/embeddings` request depends on `CoalescingEmbedder` timing (§4.1 #2), so:

```
for i, text in enumerate(body.input):        # string input → [string]
    k_i := sha256(JCS({"endpoint":"embeddings","model":m,"dimensions":d?,"encoding_format":f?,"user":u?,"text":text}))
response := {"object":"list","model":m,"data":[{"object":"embedding","index":i,"embedding":E(k_i)} ...],
             "usage":{"prompt_tokens":Σ t_i,"total_tokens":Σ t_i}}
```

* Record mode sends **one text per upstream request** so each text has its own exact `usage` and vector; cost is
  negligible (text-embedding-3-small). A batch-vs-single numeric difference upstream is irrelevant: the recording
  defines truth for both servers.
* Float exactness: with numpy installed the OpenAI SDK sends `encoding_format:"base64"` and decodes with
  `np.frombuffer(..., dtype="float32").tolist()` (verified in the cached SDK `openai/resources/embeddings.py:104-120`,
  v1.59.8; uv.lock pins 2.24.0 — same logic assumed, unverified). Store the upstream base64 string verbatim and
  replay it → bit-identical float32 for Python and Go. Go must request `encoding_format:"base64"` too (body parity) and
  decode little-endian float32, widening to float64 only where Python does arithmetic (Python works on float64
  copies of float32 values). If an upstream ignores base64 and returns decimal floats, Python parses them as
  float64; Go must then parse as float64 as well (never float32) — the proxy flags such responses.
* Vectors land in pgvector `vector(1536)` (float4) → exact either way.

### 7.5 Modes

| Mode | Miss behaviour | Use |
|---|---|---|
| `record` | forward upstream (with retries inside the proxy, not visible to the server), store, serve | Python reference recording |
| `replay` (the brief's "record-only") | **HTTP 403** `{"error":{"type":"replay_miss","key":…,"nearest":…,"diff":…}}` — 403 because the OpenAI-compatible provider fails fast only on 401/403 (`providers/openai_compatible_llm.py:1636-1639`); a 400 is retried with backoff (`:1641-1700`, only `tool_use_failed` is special-cased). Plus `LLM_MAX_RETRIES=0` in exact mode, append to `misses.jsonl`; the test fails on any miss even if the server swallowed the error | Go runs, Python re-runs |
| `replay-or-record` | record on miss and mark the scenario "re-recorded" | catch-up loop after upstream changes |

Multiple responses per key: a key stores an ordered list; the n-th occurrence of a key in a session gets
response n (reproduces retry and re-ask sequences, doc 08 §14.2); more occurrences than recorded = miss
(`type: extra_call`).

### 7.6 Miss diff

Index records by `(endpoint, model, first 120 chars of the first system message)` — the "pipeline step"
fingerprint, matching how system tests detect steps by prompt phrase. For a miss, candidates = same fingerprint
(fallback: same endpoint+model); nearest = minimal line-diff distance over the pretty-printed JCS (one message per
block, long strings split on `\n`). Report a unified diff (3 lines context, lines cut at 400 chars) in the HTTP
body, in `misses.jsonl`, and in the harness's test report. Distance 0 with a different key means a label-map
mismatch (UUID equality pattern differs) — reported as such.

### 7.7 Ordering aid and quiescence

* `--llm-reply-delay=150ms` (chat only, embeddings immediate) makes chunk extraction complete in submission order
  in the Python streaming retain (§4.1 #1). Validated by the phase-0 two-run gate, not assumed.
* The proxy log (`seq, session, step, endpoint, key, occurrence, t_start, t_end`) gives the harness a cheap
  "LLM idle" signal; quiescence = no in-flight proxy request for 300 ms **and** `async_operations` has no
  `pending`/`processing` row **and** row counts of all tables unchanged across two polls 300 ms apart (drains the
  fire-and-forget writers, §4.1 #7).
* Request-multiset gate: for each step, the multiset of `(endpoint, key)` issued by Go must equal Python's. This is
  cheaper to debug than the DB diff and catches prompt drift first.

### 7.8 Fixture store

`testdata/fixtures/<corpus>/<scenario>/` with `chat/<key>.json` (`{key_obj, responses:[{status, headers:{content-type,
retry-after, x-ratelimit-*}, body}]}`), `emb/<k>.json` (`{model, dimensions, text_sha256, b64, usage}` — text
itself omitted for private corpora), `session.jsonl`. Private corpora (anonymised `family` bank) live under
gitignored `testdata/private/` (doc 08 §14.3); synthetic/LoCoMo fixtures can be committed (needed for cloud runs).

## 8. Canonical DB dump and response normalisation (`hsdump`)

One Go tool dumps **both** databases (Python's and Go's), so there is a single canonicaliser and no Python port of it.
Input: a `postgresql://` URL, the schema name, `T0` (initial clock-file value), and `tables.yaml` (policy per table).
Output: `<out>/<table>.jsonl` (one JCS line per row, lines sorted) + `labels.json` (live id → label), diffed per table.

### 8.1 Table policies (all 30 tables of 1.3.0 must be listed; an unlisted table fails the run)

| Policy | Tables |
|---|---|
| exact | banks, bank_aliases, documents, chunks, memory_units, unit_entities, entities, entity_cooccurrences, memory_links, mental_models, mental_model_history, observation_history, directives, webhooks, knowledge_pages, invalidated_memory_units, async_operations, alembic_version |
| drained-empty (must be empty after quiescence, else diff) | graph_maintenance_queue, entity_maintenance_queue |
| multiset of reduced tuples | llm_requests → `(bank, operation, scope, status, provider, model, input_tokens, output_tokens, cached_tokens, thoughts_tokens)`; ids, span/trace ids, times, `duration_ms`, `input`/`output` excluded (the proxy log already proves request equality) |
| excluded | audit_log (off), bank_stats_cache (TTL cache; `BANK_STATS_CACHE_TTL_SECONDS=0`), file_storage, attachments, kb_documents, kb_passages, kb_passage_vectors, kb_staged_passages, kb_staged_passage_vectors (deferred features) |

### 8.2 Label assignment (UUIDs and generated text ids → ordinals)

Live ids that need labels: every `uuid`/`uuid[]` column, `mental_models.id` (`mm-<hex32>` or gen_random_uuid text),
`knowledge_pages.id` (`kp-`/`kf-`), `documents.id` when server-generated (`retain_<uuid>`, `file_<uuid>`, bare
uuid; `api/http.py:9833,10178`, `retain/orchestrator.py:1734,1961`), `chunks.chunk_id` (`{bank}_{doc}_{idx}`
embeds the doc id), identity `bigint` ids of the two history tables, and ids embedded in text/jsonb.

```
rounds r = 0..3:
  for each labelled entity type, in fixed order
      banks(internal_id) → documents → entities → memory_units(world,experience) → memory_units(observation)
      → mental_models → knowledge_pages → directives → webhooks → async_operations → history tables:
    fp(row) := JCS(row with: timestamps relative to T0; every id reference replaced by its label if already
               assigned, else "?"; own id column removed; volatile columns removed)
    sort rows by (bank_id, fp(row)); rows with a unique fp get label <Prefix><rank> permanently
  stop when no new labels were assigned
remaining ties: rows identical up to ids → label by sort order of fp; record "interchangeable group" so the
differ compares those rows as a multiset
```

Prefixes: `BK` banks.internal_id, `DOC`, `E`, `MU`, `OBS`, `MM`, `PG`, `DIR`, `WH`, `OP`, `H` (history ids, ranked
by `(parent label, changed_at, content fp)`). Unknown UUIDs found in text/jsonb (trace ids, ids of deleted rows) →
`U?<n>` in first-appearance order of the sorted output.

### 8.3 Column transforms

| Type / column | Canonical form |
|---|---|
| `timestamptz` | `"T0+<seconds>.<6 digits>"` (exact mode, shared frozen clock); production mode: `"R<rank>"` per column with equal values sharing a rank |
| `uuid`, `uuid[]` | labels (arrays keep order — e.g. `source_memory_ids` order is data) |
| `vector(n)` | `"vec<n>:<sha256 of little-endian float32 bytes>"` via `embedding::real[]`; on mismatch the differ prints the first 8 differing components |
| `double precision` computed by libm (`memory_links.weight`, scores inside jsonb) | dumped exactly; the differ compares numerically with `|a-b| ≤ 1e-12·max(1,|a|)` for columns listed `float_tol` (text diff would be flaky at rounding boundaries) |
| other numbers | exact (JCS) |
| `jsonb` | JCS, recursive id/timestamp transforms inside strings; drop keys listed `volatile` (seeded with `*_ms`, `*duration*`, `elapsed*`, `worker_id`, `trace_id`, `span_id`, `recorded_at`) |
| `tsvector` | `::text` (deterministic lexeme order) |
| `async_operations.worker_id` | `"W"`; `claimed_at`/`next_retry_at` relative to T0 |
| `text` | exact; embedded ids (regex of §7.3 + `(retain|file)_<uuid>`) labelled |

The `volatile` list is **calibrated, not guessed**: in phase 0 dump two Python runs of the same scenario; every
column/JSON key that differs is either a real nondeterminism to remove (fix harness) or goes on the list with a
written reason. The final list is part of the gate review.

### 8.4 API responses

Each scenario step stores `{request, status, body}` for both servers. Normalise bodies with the label map of the
dump taken right after that step (so response ids and DB ids share labels), timestamps relative to T0, then:
* lists ordered by score (recall `results`, reflect `based_on`): same length, same label order; scores within
  1e-9 (brief); **tie groups** (scores equal within 1e-12) compared as multisets because Python's own tiebreak can be
  a random UUID (§5);
* lists ordered by DB timestamps with an `id` tiebreak (list endpoints): compare as sequences of tie groups;
* everything else exact.

## 9. Exact-mode knobs (both servers get the same env; Go must implement every knob it reads)

Hindsight env (`HINDSIGHT_API_` prefix omitted; defaults with `config.py` lines):

| Knob | Exact value | Default | Why |
|---|---|---|---|
| `LLM_MAX_CONCURRENT` | 1 | 32 (`:1412`) | serialise LLM calls (§4.1 #1) |
| `RETAIN_/REFLECT_/CONSOLIDATION_/MENTAL_MODEL_REFRESH_LLM_MAX_CONCURRENT` | 1 | unset | same, per op |
| `LLM_MAX_RETRIES`, `RETAIN_LLM_MAX_RETRIES`, … , `EMBEDDINGS_MAX_RETRIES` | 0 | 3 (`:1413`), 4 (`:1507`) | a proxy miss must fail at once; retries stay testable by recording a retry sequence in a dedicated scenario |
| `EMBEDDINGS_MAX_CONCURRENT_REQUESTS` | 1 | 8 (`:1503`) | request order (keys are per text anyway) |
| `RETAIN_MAX_CONCURRENT` | 1 | 4 (`:2377`) | concurrent retain DB phases |
| `RETAIN_SUBBATCH_CONCURRENCY` | 1 | 1 (`:2381`) | keep |
| `RETAIN_STORE_MAX_CONCURRENT` | 1 | 16 (`:2386`) | store phase fan-out |
| `RETAIN_CHUNK_BATCH_SIZE` | production value (100, `:2073`) | 100 | changing it changes batching semantics; ordering is fixed by §7.7 instead |
| `CONSOLIDATION_LLM_PARALLELISM` | 1 | 4 (`:2249`) | tag groups (§4.1 #5) |
| `WORKER_MAX_SLOTS` | 1 | 10 (`:2366`) | one task at a time (§4.1 #6) |
| `WORKERS` | 1 | 1 (`:1914`) | single process |
| `WORKER_POLL_INTERVAL_MS` | 50 | 500 (`:2362`) | speed only |
| `WORKER_MAX_RETRIES` | 0 (exact scenarios) | 3 (`:2363`) | |
| `VECTOR_INDEX_MIN_ROWS` | 1000000000 | 0 (`:2569`) | no per-bank HNSW → exact top-k (doc 05 §3.4) |
| `DB_MAX_PARALLEL_WORKERS_PER_GATHER` | 0 | None (`:2309`) | no parallel plans |
| `DB_STATEMENT_TIMEOUT` | 0 | 600 (`:2301`) | dead under a frozen clock anyway (§6.1 #7) |
| `LINK_EXPANSION_TIMEOUT` | 60 | 10.0 (`:2015`) | never drop the graph arm |
| `MAINTENANCE_START_JITTER_SECONDS` | 0 | 60 (`:2548`) | deterministic first tick |
| `CONSOLIDATION_RECONCILE_INTERVAL_SECONDS`, `RETENTION_SWEEP_INTERVAL_SECONDS`, `OPERATION_CLEANUP_INTERVAL_SECONDS`, `ATTACHMENT_SWEEP_INTERVAL_SECONDS` | 1000000000 | 300 / 3600 / 900 / 86400 (doc 07 §8) | maintenance ticks are real-time (60 s monotonic) → nondeterministic; only the startup tick runs. Scenarios that need a tick (cron refresh, retention) **restart the server** after advancing the clock file — a deterministic tick |
| `BANK_STATS_CACHE_TTL_SECONDS` | 0 | — | as system tests (`server.py:196`) |
| `AUDIT_LOG_ENABLED` | false | false (`:2493`) | |
| `LLM_TRACE_ENABLED` | true | true (`:2503`) | keep prod behaviour; table compared as multiset |
| `ENABLE_TEXT_SEARCH` | false (prod) | | if a suite turns it on: `BM25_SELECTIVE_TERMS=false` or `ANALYZE` first (doc 05 §9 #6) |
| reranker | off (prod) | | |
| `LLM_SEND_BANK_AS_USER` | prod value | false | part of the body/key |

Process env: `PYTHONHASHSEED=0` (Python only), `TZ=UTC`, libfaketime vars (§6.2), dummy API keys.
Postgres: §5 server settings; plus `ALTER DATABASE … SET hnsw.ef_search = 1000` so the always-present
`idx_mental_models_embedding*` HNSW index returns exact results on small banks (pgvector caps ef_search at 1000;
exactness for < 1000 rows assumed, not verified).
Corpus rules for exact gates: one document per retain call; always pass `event_date` and `query_timestamp`; always
send `types` on recall (doc 05 §9 #2); no duplicate texts within a bank (ties on identical embeddings).

**Production mode** (the brief's second mode): default concurrency, real clock, HNSW on; compare only invariants
(doc 07 §12), set equality of fact texts/entities/links per document, and recall top-k overlap. Calibrate its
thresholds from Python-vs-Python runs.

## 10. Where it runs: cloud Linux sandbox vs the user's Mac

Nothing in the harness needs macOS. Linux is libfaketime's home platform (verified, §6.1 #8) and needs no SIP
workarounds. What the cloud sandbox lacks is **data and keys**, not capability.

| Piece | Cloud sandbox (Linux, no Docker; apt + uv + Go) | Needs the Mac (or something only the Mac reaches) |
|---|---|---|
| Postgres 18 + pgvector 0.8 | `apt install postgresql-18 postgresql-18-pgvector` from the PGDG repo (prod is PG 18.1 via pg0; match the major) — **unverified that the sandbox has PGDG/network access** | — |
| libfaketime | `apt install faketime` (0.9.10 on Debian trixie, verified in the container) | — |
| Python reference 1.3.0 | `uv sync` from `reference/` (pinned `uv.lock`); start the venv's `python` directly | — |
| Go build, proxy, `hsdump`, unit/property/fuzz tests, TLC (Java) | yes | — |
| Replay runs (Python re-runs, all Go runs) on committed fixtures | yes | — |
| `hindsight-system-tests` (495, own stubs, `pg0://` URL in `server.py:320`) | yes if pg0's Linux build downloads, else patch the harness env to a `postgresql://` URL | — |
| SDK tests (py/ts/go/rust) | yes (node, rust toolchains needed) | — |
| **Recording** against OpenRouter | only if the OpenRouter key is provided to the sandbox as a secret and egress to `openrouter.ai` is allowed | otherwise record on the Mac (key already there) |
| Anonymised `family` bank corpus and its fixtures | no — must stay out of git (brief); cloud never sees it unless transferred out-of-band | yes (and familyclaw access) |
| BEIR SciFact (no LLM, but embeddings) | yes after its embeddings are recorded once | recording step, as above |
| LoCoMo/LongMemEval via AMB (Gemini judge) | only with the Gemini key | yes by default |
| Phase 6 shadow on familyclaw | no | yes (SSH to familyclaw) |
| Docker | not needed | optional: OrbStack is installed (`docker info` → 29.8.2 OrbStack aarch64; image `pgvector/pgvector:0.8.7-pg18-trixie` present) to run the exact Linux recipe locally |

Recommended split: (1) on the Mac, once per corpus: record Python fixtures for synthetic + LoCoMo-slice corpora and
commit them (no private data); record the private `family` corpus into gitignored `testdata/private/`.
(2) Everything else — two-run Python determinism gate, all Go development under replay, dumps, diffs, system/SDK
tests, TLC — runs in the cloud. (3) Back on the Mac only for private-corpus gates, quality evals with paid judges,
and the familyclaw shadow. The same `scripts/harness/` recipe must run unchanged on Linux and macOS (only the
preload variable differs: `LD_PRELOAD` vs `DYLD_INSERT_LIBRARIES`+`DYLD_FORCE_FLAT_NAMESPACE=1` with direct exec).

## 11. Go package design (harness + the hooks the server needs)

| Package | Responsibility | Est. Go LOC |
|---|---|---|
| `internal/clock` | `Clock` interface (`Now() time.Time`); `Real`; `Fixed` (tests); `File` (reads the harness clock file — stat mtime, re-read on change, same format as libfaketime `FAKETIME_TIMESTAMP_FILE`, UTC). Selected by `HINDSIGHT_GO_CLOCK_FILE` (harness only). Every server package takes a `clock.Clock`; a `forbidigo`/custom vet rule bans `time.Now`, `time.Since`, `time.Until` outside `internal/clock` (durations use `clock.Since` with the monotonic part only) | 150 |
| `internal/ids` | `NewUUID()` / `NewHex()` behind an injectable source (real: crypto/rand). Not needed for equivalence (labels), but lets unit tests pin ids; banned: direct `uuid.New()` elsewhere | 60 |
| `cmd/hsreplay` (+ `internal/harness/replay`) | proxy §7: HTTP server, modes, chat canonicaliser (JCS + UUID labelling + response relabelling), per-text embeddings with base64 passthrough, occurrence sequencing, fixture store, nearest-record diff, reply delay, control API, session log | 1 600 |
| `internal/harness/jcs` | RFC 8785 canonical JSON (or vendor a library after checking it against the RFC test vectors) | 200 |
| `cmd/hsdump` (+ `internal/harness/dump`) | §8: table policies (`tables.yaml`), label refinement, column transforms, per-table JSONL, differ with float tolerance, interchangeable groups and tie groups, response normaliser sharing the label map. Separate from `cmd/schemadump` of note 03 (schema only) | 1 400 |
| `cmd/hsrun` (+ `internal/harness/scenario`) | scenario runner: initdb + start Postgres with §5 settings under the preload, write/advance the clock file, start `hsreplay`, start the server under test (`python` venv binary or Go binary, env profile `exact`/`prod`), run YAML steps (`http`, `advance_clock`, `wait_quiescent`, `restart_server`, `analyze`, `dump`), store responses, compare two runs, emit a report (misses, request-multiset diff, dump diff, response diff) | 1 500 |
| `scripts/harness/` | env profiles (`exact.env`, `prod.env`), platform preload (`LD_PRELOAD` vs `DYLD_*` + direct exec), Postgres conf fragment | 150 (sh) |
| scenario corpus | YAML scenarios + synthetic documents (ru/de/en dates, aliases, >3000-char docs, append mode, tags/scopes); private corpus outside git | data |

Total harness ≈ 4.9k Go LOC (+ data). Server-side cost of determinism support is small (clock + ids + knobs that
the port implements anyway) but must exist from the first commit, as the brief requires.

Design rules for the server code that the harness relies on (cross-cutting, enforce in review/lint):
1. Every sort is `slices.SortStableFunc` with the same key as Python's `sorted(..., key=…)` (Python's sort is stable).
2. No iteration over Go maps feeds output, SQL parameter order, or LLM prompts without sorting; where Python iterates
   a `dict` it uses insertion order — Go keeps an ordered slice alongside the map (CPython `set` iteration is the one
   case Go cannot mirror; see doc 05 §9 #1).
3. Streaming retain commits chunks in `global_idx` order (one of Python's legal orders, §4.1 #1).
4. Same SQL text and the same insert order as Python for rows whose ties are later resolved by heap order
   (claims `ORDER BY created_at`, doc 03 §8.4).

## 12. Gates / tests that prove the harness (phase 0) and use it (phases 2–5)

Phase 0 (harness) — all must pass before any server code (brief's starter rule):

| Gate | Procedure | Pass condition |
|---|---|---|
| H1 clock | start PG + Python reference under the clock file; `POST` create bank, read `created_at`; advance file by 1 day; create another bank; repeat with the Go stub server | both `created_at` equal T0 / T0+1d exactly; Python-written (`event_date` default) and DB-written (`created_at`) times equal within a step |
| H2 preload sanity | `hsrun` refuses to start if `SELECT now()` from PG ≠ clock file or a Python probe (`/version` + log line) shows a different time | fails fast on the macOS `/bin/sh` trap (§6.1 #4) |
| H3 proxy unit | golden tests: UUID labelling (same pattern, different values → same key; different equality pattern → different key), JCS numbers (`1`/`1.0`), base64 passthrough bit-exactness, per-text embedding assembly for any batching of the same texts, occurrence sequencing, miss diff text | all green; fuzz: random re-batching of embedding inputs never changes per-text results |
| H4 dump invariance | property test: take a populated DB, rewrite all UUIDs with a random permutation (and shift all timestamps by a constant + rebase T0) → `hsdump` output byte-identical | 1000 random permutations |
| H5 Python record = replay | record scenario S with Python (`record`), then replay Python on a fresh DB (`replay`) | zero misses; dump/responses equal to the recording run |
| H6 Python replay ×N | replay S 10× with `--llm-reply-delay=150ms` | all 10 dumps, response sets and request multisets identical (this is the brief's "two Python runs identical" gate, strengthened) |
| H7 delay is load-bearing | replay S 5× with delay 0 on a multi-chunk document | expected to diverge; if it does not, document that and keep the delay anyway |
| H8 volatile list review | every entry of `volatile`/`float_tol`/excluded lists has a written reason | review sign-off |
| H9 production-mode calibration | 5 Python runs in prod mode (real clock, default concurrency, HNSW) | record variance of fact counts, entity sets, recall top-10 overlap → thresholds for phase 6 |

Phases 2–5 (Go under replay against the Python fixtures): zero misses (`misses.jsonl` empty), per-step request
multiset equal, `hsdump` diff empty, normalised responses equal (§8.4 tolerances), DB invariants (doc 07 §12) empty
after every scenario. Phase 6 uses prod mode only.

## 13. Risks and open questions

### 13.1 Risks

| Risk | Severity | Mitigation |
|---|---|---|
| Python streaming retain commits chunks in completion order (`retain/orchestrator.py:3115,3221-3283`); concurrency knobs cannot fully serialise it because the coalescer's 4 slots are hard-coded (`embedding_coalescer.py:29`) | high | proxy LLM reply delay (§7.7) + H6/H7; fallback: exact gates use single-chunk documents and multi-chunk docs are compared in set mode. Note 04 §10 #1 proposes patching the consumer; it is a nested closure inside `_streaming_retain_batch` and cannot be monkeypatched without editing reference source, which would make the reference not the running original |
| Postgres clock must be faked too (35 `DEFAULT now()` + 146 SQL `now()`); note 03 §8 left it unverified, note 04 §10 #9 assumed it cannot be | high → resolved | verified: pg0's PG 18.1 on macOS and PG 18 on Linux run under libfaketime with a shared clock file (§6.1 #6, #8) |
| macOS SIP strips `DYLD_*` through `/bin/sh`, `/usr/bin/env`, `pg_ctl` | medium | direct exec only; H2 detects |
| Frozen clock disables PG `statement_timeout`/`lock_timeout`/`deadlock_timeout` and autovacuum timing | medium | knobs §5/§9; scenarios avoid lock waits; a hung query shows up as a harness timeout |
| Ties broken by random UUIDs inside Python (`ORDER BY created_at, id`, score ties) make even Python-vs-Python order differ | medium | tie-group comparison (§8.4); corpus without duplicate texts; H6 measures it |
| Per-request UUID labelling assumes the model only cites ids it was shown in the same request | low | unknown ids stored verbatim and counted; review counter after recording |
| Prompt-embedded JSON formatting (Python `json.dumps` defaults vs Go) | high (porting work, not harness) | the proxy miss diff pinpoints it; `internal/pycompat` (note 04) |
| Upstream returns decimal floats instead of base64 for some provider | low | proxy flags; Go parses floats as float64 |
| OpenAI SDK base64 default verified on cached v1.59.8, lock pins 2.24.0 | low | check the installed SDK during H5 (inspect the recorded body for `encoding_format`) |
| `idx_mental_models_embedding*` HNSW stays on; exactness via `ef_search=1000` assumed | low | small banks; or drop the index in the harness DB only for recall-exact suites |
| Maintenance ticks are real-time; huge intervals rely on config accepting 1e9 (not verified) | low | verify parse/validation in phase 0; otherwise disable jobs via their enable flags |
| Private fixtures leaking into the repository | medium | `testdata/private/` ignored by VCS + pre-commit check for that path; embedding fixtures omit raw text |

### 13.2 Open questions

1. Production embeddings config on familyclaw: `EMBEDDINGS_PROVIDER=openrouter` (not redirectable) or `openai`+base URL?
   Is `EMBEDDINGS_OPENAI_DIMENSIONS` set (adds `dimensions` to the body)? Is `LLM_SEND_BANK_AS_USER` set? The harness
   must mirror these exactly.
2. Does `uv run` preserve `DYLD_*` on macOS? (Untested; the harness avoids it by exec'ing the venv's `python`.)
3. Does the cloud sandbox reach the PGDG apt repo and `openrouter.ai`? Determines whether recording can move off the Mac.
4. Is 150 ms LLM reply delay enough on a loaded cloud VM? H7 answers it; make the delay configurable.
5. Should Go keep the `CoalescingEmbedder` at all (note 04 open question 4)? Harness is indifferent (per-text keys).
6. The brief's "87 now()" decomposition is unconfirmed (§1); the inventory in §2 supersedes it.

## 14. Claims from the brief checked here

| Claim (brief) | Actual | Evidence |
|---|---|---|
| "87 now() calls" frozen by libfaketime | 81 `datetime.now(` + 2 `_dt.now(` = 83 direct Python sites (64 kept); +3 `utcnow`-style helpers; 146 SQL `now()` and 35 `DEFAULT now()` on the DB side that the brief does not mention | `/tmp/h14/counts.sh`, `/tmp/h14/kept.sh`; schema dump awk (§5) |
| "38 order-dependent places" | 37 `asyncio.gather(` (kept, incl. 1 docstring) + 1 `TaskGroup` = 38 raw hits; only ~9 sites actually change writes/request bodies (§4.1); one more order source is not a gather (streaming retain queue) | §1, §4 |
| Python run with clocks frozen via libfaketime | works on macOS only with direct exec (SIP strips `DYLD_*` via `/bin/sh`); Postgres must be frozen too and can be (pg0 PG 18.1 verified) | §6.1 probes #2-#8 |
| Exact mode = concurrency 1 + exact vector search on small banks | needs explicit `VECTOR_INDEX_MIN_ROWS` (default 0 builds per-bank HNSW at bank creation) plus serialising knobs in §9; concurrency 1 alone does not serialise streaming retain | `config.py:2569`, `retain/orchestrator.py:3115,3221-3283`, `embedding_coalescer.py:29` |
| Background link building | two pieces: retain's final ANN pass (4 hard-coded parallel chunks, `orchestrator.py:2296-2387`) and the `graph_maintenance` queue task (doc 07); both converge to sets → compare as sets | §4.1 #3, #6 |
| Embeddings via OpenRouter, 1536 dims | provider `openrouter` has a hard-coded base URL → harness must use provider `openai` with base URL; vectors are bit-exact when the SDK's base64 path is used | `embeddings.py:2690-2701`, SDK `resources/embeddings.py:104-120` |
| Unknown request fails the test with a body diff | adopted; status must be 401/403 to avoid provider retries (400 is retried) | `openai_compatible_llm.py:1636-1700` |
| Run on the Mac | not required except for keys, private corpus, paid evals, shadow | §10 |

Cross-note corrections: note 03 §8.1 left faking the Postgres clock unverified and note 04 §10 #9 says it cannot be faked — it can (§6.1 #6, #8),
so DB-written timestamps can be compared exactly rather than only as relative order.
