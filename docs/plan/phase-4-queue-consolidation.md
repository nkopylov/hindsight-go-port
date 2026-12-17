# Phase 4 — Queue, scheduler, consolidation, webhooks (Hindsight 1.3.0 → Go)

Status: planner's plan, 2026-12-03. References like `07 §4.3` mean `docs/research/07-queue-worker.md`,
section 4.3; `17 F9` is fact F9 from `docs/research/17-prod-facts.md`; `F1…F12` without a note number are the queue
findings from 07 §11.

## 1. Goal and scope of the phase

Goal: the background part of the Go server (poller, scheduler, the `consolidation`/`graph_maintenance`/
`webhook_delivery` tasks) behaves like Python 1.3.0: the same claim and terminal write SQL, the same
retry/defer/fail rules, the same consolidation result (observations, `proof_count`, history) under replay, the same webhook
deliveries. Queue correctness is proven not only differentially but also by a TLA+ model written **from
Python** and by a stress test of a mixed Go+Python fleet on one DB (brief, levels 6–7; 07 §13, §15).

Prod path (D10): Hermes 1.2.4 gets a `consolidation` task after every retain (17 F5, 06 §9). Hermes sends
`observation_scopes: "shared"` (one group, 06 §2.2), but in the prod DB a scope is set on only 5 of 43 world and 2 of 2
experience units; the other facts (seed and import, tags `builtin-memory:*`, `seed:*`) were consolidated in
combined mode: a group per tag set, parallelism 4 (17 §1, §3.2; 59 of 74 observations with tags). So in prod
both forms are reachable: one `shared` group, and several tag groups in parallel, including overlapping sets
(the race in 06 §5.2 item 1). Python writes `observation_history` on every update (06 §4.2), and the scheduler cleans `llm_requests` hourly (LLM_TRACE
is on with 1 day retention, 17 §1) and every 300 s reconciles banks without consolidation (07 §8). There are no webhooks in prod
(`webhooks` = 0 rows, 17 §3.1), no mental models (0 rows), so the cron refresh and webhook delivery are
not on the prod path. Hence two gate stages (§5): **G4-prod** opens the phase 6 shadow, **G4-full** closes the phase.

### 1.1 In scope

| Block | What exactly | Notes |
|---|---|---|
| Queue: claim | an addition to phase 2 code: reserved pools (by default `consolidation: 2`, env `WORKER_<TYPE>_RESERVED_SLOTS` and the deprecated `_MAX_SLOTS`), consolidation priority tiers by bank templates, slot accounting `_get_available_slots`, two passes per schema, the bank cursor; SQL **line for line** with `ops_postgresql.py` | 07 §3.1–3.5; 03 §2.1 (`schemas_with_pending_work` is only a fallback) |
| Serialization predicates | `key_serialization_sql`, `bank_serialization_sql` (single- and multi-type forms), already from phase 2; in phase 4, a check on all claim paths, including reserved ones and priority tiers | 07 §3.5; 06 §5.1 |
| Outcome classification | the engine (`_dispatch_task`: rate-limit → defer, embeddings unavailable → defer 60 s, non-retryable → failed, consolidation → backoff `min(5·2^n,1800)` with no limit, or supersede, anything else → retry +60 s up to `worker_max_retries`) and the poller (`_execute_task_inner`: store backpressure ≤180, append conflict and 429 with no limit with jitter, wall timeout, generic fail) | 07 §4.2–4.3; 10 §2.2, §5.4 |
| Terminal writes | `_schedule_retry`, `_defer_operation` with counters in `result_metadata`, `_write_terminal` (retries up to 300 s, then self-SIGTERM), fan-out to folded participants | 07 §4.4 |
| Wall-clock ceilings | absolute (retain 3600 s), idle (consolidation 7200 s, reset on `set_stage`), absolute excluding the wait for an LLM permit (refresh 300 s), `on_task_wall_timeout` | 07 §4.1; 10 §5.5 |
| Recovery | `recover_own_tasks(claimed_before)` in parallel with claiming, batch recovery, `_reconcile_orphaned_parents` (F11, as in Python), `release_own_tasks` on stop, drain 20 s, SIGTERM hook, `max_retries=3` in API mode (F8); no reclaim of other workers' claims (F5) | 07 §5 |
| Cancel/retry | cooperative cancellation: status pre-check, `_check_op_alive` at consolidation checkpoints (and retain: check that phase 2 placed them), the `<> 'cancelled'` guard in all writes, `retry_operation` (including parents); the HTTP routes are already from P1.23 | 07 §7; 12 §6.5 |
| Scheduler | `MaintenanceLoop`: jitter, 60 s tick, `_is_due` with a monotonic `last_run`, retention tasks (audit_log, llm_requests), consolidation reconcile, MM cron refresh (computing "due" and enqueueing; the staleness check is a phase 5 interface), op cleanup (off by default), attachment sweep is a no-op | 07 §8, §8.1; 03 §2.1 |
| croniter | `get_prev` and `is_valid` compatible with croniter **7.0.0** (the prod version, 17 Appendix A; `uv.lock` pins 6.2.2) on an agreed subset | 07 §8.1, §15 item 2; 10 §14 item 5 |
| `graph_maintenance` | the task was built in P2.32; in phase 4: dedupe with `processing` and `dedupe_excludes_operation_id`, hand-off at a 240 s budget, interaction with cancellation and recovery, and its place in TLA+ (a bank-serialized type) | 16 §6; 07 §2.1 |
| Consolidation | `_handle_consolidation` → `run_consolidation_job`: fair sampling, groups and batches of 8, bisection, re-ask on `no_durable_knowledge`, scope locks, `_process_memory_batch` (recall per fact, triage off: decision model `none`, 17 F2), the LLM call with one re-ask, `to_actions`, semantic dedup 0.97, one write transaction under `lock_consolidation_write_set`, `assert_job_bank_alive`, dropping a stale answer, `proof_count`, `consolidated_at` stamps from the Python clock, progress, re-enqueueing at the round limit, `pending_refresh_tags`, document events, completion with the `consolidation.completed` outbox in the same transaction, `bank_stats_cache` invalidation after consolidation | 06 §2–§3, §4.1–4.3; 10 §5.3, §6; 16 §2 (`bank_life`, `bank_stats_cache`), §5 (`document_history`) |
| Observations and history | `insert_observation`, `rewrite_observation`, folds, deletion with history, `observation_history` insert + trim to 50 (a global flag, not a per-bank one, as in Python, 06 §4.2) | 06 §4 |
| Observation routes | `POST /consolidate`, `POST /consolidation/recover`, `DELETE /observations`, `GET /observations/scopes`, `POST /consolidation-strategies/preview`, `DELETE /memories/{id}/observations`; `GET /observations/tree` is the last task, not the prod path | 01 §2 (table "Observations & consolidation", 75), §4.7; 11 §2.4; 06 §4.4 |
| Webhooks | event matching (env + table; all 4 types, including `memory_defense.triggered`), outbox insert with the Python clock, delivery: headers in Python order, v1/v2 signatures, the body is the bytes of Pydantic `model_dump_json`, schedule `[5,300,1800,7200,18000]` (6 attempts), replacing `result_metadata` (F12), F1 (a blocked URL is retried) as in Python; `url_guard` (SSRF) per the Python 3.12.3 `ipaddress` tables; 5 CRUD routes + deliveries | 07 §2.3, §9; 10 §7; 01 §4.7 |
| TLA+ | `QueueTLA` (claim, retry/defer, cancel, crash/restart/recover, shutdown, shared id, cron), `ConsolidationTLA` (two consolidators, snapshot → write, write-set lock, delete-vs-consolidation); TLC runs with a table of expected results; deterministic Python repros for every counterexample | 07 §13; 06 §5; 11 §5 (HIGH RISK deletion cascade) |
| Stress | a mixed fleet: 3 Go + 1 Python worker, ~1 000 tasks, `kill -9`, invariants I1–I9 every 100 ms, a log of status transitions | 07 §12, §15 item 6 |

### 1.2 Out of scope

- Executing `refresh_mental_model`, `mental_model.refreshed` and the "consolidation → MM refresh" chain
  (`_trigger_mental_model_refreshes`, 06 §2 item 9): phase 5 (12 §2). In phase 4 the dispatcher knows the
  `refresh_mental_model` type (otherwise the Python branch "unknown type → DELETE the row", 10 §5.2, would destroy rows) and
  calls an interface that fails with a fixed error until phase 5; system-tests 30–33, 64b are phase 5.
- Decision model and triage (provider `none` in prod, 17 F2; D9): only the "no model" branch, a 60-line stub
  (06 §10). System-test `22_consolidation_triage` is in the skip list (13 §1.4).
- Tasks `file_convert_retain`, `knowledge_ingest`, transfer (`import_*`/`export_*`/`clone_bank`): D9 and "later";
  the scheduler's attachment sweep is a no-op with a deviations entry.
- `vector_index_maintenance` as work: in prod and in the exact profile an early `no_work` exit (17 §3.6: no such
  rows; phase 2, prerequisite 5). In phase 4 only `_submit_vector_index_maintenance_quietly` after
  consolidation with the same early exit.
- A separate `hindsight-worker` binary as a product: only a `worker` subcommand of the same binary (needed by the
  system-tests with `_WORKER_CMD` and by the stress test), 07 §17.
- Admin CLI (`decommission-worker(s)`), except the SQL function for the stress test (07 §5): "later".
- `loop_watchdog`, `daemon`, `operation_runs` (the sink writes to no persisted table; decision in §6): 07 §10.
- `/metrics` for the queue: not compared (nobody scrapes them, 17 F7).

### 1.3 What was done earlier (phase 4 extends, does not rewrite)

| What | Where | State at the start of phase 4 |
|---|---|---|
| `internal/queue` + `internal/worker` (subset) | P2.31 | submit with bank-lock dedupe, the shared pool, the consolidation reserved pool without tiers, predicates, fold, terminal success/failure UPDATEs, the parent; the list of unfinished work is `internal/worker/doc.go` |
| `internal/operations` | P1.23, P2.29 | lifecycle SQL, parent aggregation, outcome/progress metadata, cancel/retry/list/get routes |
| outbox `retain.completed` | P2.29 | `fire_event_with_conn` for retain; delivery is phase 4 |
| `internal/graphmaint` | P2.32 | relink + prune, hand-off |
| `internal/documents/history` | P1 + P2.29 | `DocumentEvent`, `append_operation_events` |
| `internal/observations/history` (read) | P1.27 | `get_observation_history` (11 §2.7) |
| recall with consolidation options (`interleave`, `_query_embedding`, `include_source_facts`) and `recall_unified` for the dedup probe | phase 3 | `recall.Recall(ctx, Request, Options)` |
| SQL invariants and the `_status_log` trigger | P0.9 | I1–I9, observations, allowed transitions |

A mismatch between plans: phase 2 (§1.2) assigns the "cancel/retry API" to phase 4, phase 1 (P1.23) to itself. Adopted
here: routes and SQL are phase 1, the semantics with a running worker (pre-check, checkpoints, retry of a
parent with children) are phase 4 (task P4.9).

## 2. Prerequisites

From phase 0 (D2, D6):
1. `hsreplay`, `hsdump`, `hsrun`, the `pyoracle` oracle, SQL invariants and `_status_log` (P0.9) are green; the reference
   venv from the prod freeze (17 F1: Python 3.12.3, pydantic 2.14.4, **croniter 7.0.0**). If `pyoracle` cannot
   call functions of `consolidator.py`, `url_guard.py`, `croniter`, this is added in P4.1 (not a blocker).
2. Checked in phase 0 (14 §13.1, row "1e9"): the Python config accepts `*_INTERVAL_SECONDS=1000000000`. If not,
   the exact profile turns the scheduler tasks off with their flags (14 §9), and P4.1 fixes the profile.
3. The Python system-tests baseline (`systest.json`, P0.18) and the prod-mode tolerances (P0.24).
4. The consolidation and dedup prompts are extracted (`prompts/consolidation/*.txt`, 09 §2.2) and golden renders of consolidation
   are in the P0.11 matrix; the Pydantic schemas `_build_fact_response_model` (dynamic enums) and `_DedupDecision`
   are captured in the prod venv (P0.12).

From phases 1–3:
5. Phase 1 is closed (G1.*): a schema with the `async_operations` routes, discovery functions installed verbatim
   (03 §2.1), operations list/get/cancel/retry/delete, reading observation and document history.
6. Phase 2, at least **G2-prod**: worker P2.31, `graph_maintenance` P2.32, `internal/operations`, outbox
   `retain.completed`, MockLLM (an exact port, 08 §7), the OpenRouter provider and embeddings, `internal/llm/jsonschema`
   (dynamic schema variants), `bank_life` (`bind_job_bank`/`assert_job_bank_alive`, 16 §2).
7. Phase 3, at least the internal recall API: `interleave` merge, consolidation options, `recall_unified` with only
   the semantic arm for the dedup probe (06 §3 item 3, §3.2). Without it track C (consolidation) does not start; tracks
   Q, S, W, M (§4) do not depend on phase 3 and can run in parallel with it, but only on the base profile
   `exact-queue.env` with auto-consolidation off. Their "+consolidation" set (§4, preamble) depends on P4.23.
8. The system-tests environment (13 §1.2) sets `RERANKER_PROVIDER=siliconflow` with reranking on and
   `CONSOLIDATION_DECISION_MODEL_PROVIDER=typesafe`; phase 3 defers the Cohere-compatible reranker to phase 5 (its
   Q5). Before G4.7 one of two is needed: (a) the reranker and acceptance of the typesafe config move to phase 3/4 (+≈1 agent-day,
   the user's decision, §8 Q7); (b) **by default**, G4.7 runs on a modified system-tests environment
   (`RERANKER_PROVIDER=rrf`, the typesafe variables are accepted and ignored) for both Python and Go, with
   a re-recorded Python baseline `systest-phase4.json` and row DV4-15.

External resources:
- Java 17+ and `tla2tools.jar` (TLC) with a pinned sha256 in `tools/tla/VERSION`, installed in the sandbox
  (CLOUD-OK if there is access to Maven Central/GitHub releases; otherwise the jar is put into `tools/tla/` by hand).
- An OpenRouter key to re-record fixtures with consolidation enabled (on the Mac or as a secret, D11).
- A copy of the `family` bank for MAC-ONLY tasks (`corpus/private/`, not in git).

## 3. Go packages and line estimate

Production Go without tests; the shared packages of phases 0–1 (`pyfmt`, `pyjson`, `pyre`: phase 1; `clock`: phase 0) and what was already built in phases 1–2
(§1.3) are not counted. Phase 2's share of the queue: P2.31 took ≈1 200 of the ≈2 700 lines of `internal/queue`+`internal/worker`
(phase 2, §3, row "queue + worker").

| Package | Responsibility in phase 4 | Python sources | Go LOC | Basis |
|---|---|---|---|---|
| `internal/queue` (remainder) | reserved claim of non-consolidations, consolidation priority tiers, the reserves parser, prune of terminal rows, decommission SQL (for the stress test) | ops_postgresql.py:1600–2097, ops.py, config.py:1174–1222 | 500 | 07 §14 (1 400) − P2.31's share |
| `internal/worker` (remainder) | `outcome.go` (typed errors, jitter via an injected RNG), `terminal.go` (300 s deadline), wall ceilings (idle timer, excluding the permit wait), `recovery.go`, `stage.go`, stats log | poller.py, backpressure.py, exceptions.py, stage.py | 1 000 | 07 §14 (1 300) − P2.31's share |
| `internal/tasks` (remainder) | the `_dispatch_task` matrix of 10 §5.4, `_is_non_retryable_task_error` (pgx `PgError.Code` class 23 except 23503), consolidation supersede, `on_task_wall_timeout`, the `refresh_mental_model` type as an interface | ME:5201–5550 | 550 | 10 §12 (800) − phase 2's retain/graph dispatcher |
| `internal/maintenance` | the loop, retention, reconcile, the cron task, op cleanup, `cron.go` (croniter subset) | maintenance.py, croniter | 650 | 07 §14 |
| `internal/webhooks` (remainder) | event matching (env + table), delivery, v1/v2 signatures, schedule, `urlguard.go` (3.12 ipaddress tables, inet_aton forms, guarded dialer) | webhooks/manager.py, url_guard.py, models.py, ME:5718–5837 | 500 | 07 §14 (650) − outbox P2.29 (150) |
| `internal/consolidation` | job, fair sampling, groups/batches, bisection, re-ask, scope locks, `_process_memory_batch`, the LLM call, `to_actions`, `_with_earlier_states`, dedup, applying actions, statistics, pending refresh tags | consolidator.py (2 567 lines of code), consolidation/prompts.py (assembly) | 3 600 | 06 §10 |
| `internal/consolidation/triage` | the "no decision model" branch | triage.py | 60 | 06 §10 |
| `internal/store/pg` (observations) | find/count unconsolidated, write-set lock, stale check, insert/rewrite/fold/delete, history insert+trim, stamps | memories/pg/consolidation.py, pg/reads.py, pg/writes.py (parts) | 600 | 06 §10 |
| `internal/observations` (write) | clear, clear-for-memory, retry-failed, scopes, strategy preview, submit consolidation | ME:12879–13138, 24600–24668 | 400 | 11 §3 |
| `internal/httpapi/handlers` (share) | 5 webhook routes + 6 observation/consolidation routes | http.py:9145–9748 | 500 | 01 §7 (4 500 for 102 handlers ≈ 44 per handler; these, with validation, are thicker) |
| `internal/observationtree` | `GET /observations/tree` (G4-full only) | observation_tree.py (444 lines of code) | 650 | 06 §4.4, §10 |
| `internal/vectorindex` (submit) | `_submit_vector_index_maintenance_quietly` with the early `no_work` exit | ME:24763–24900 | 100 | 10 §5.6; phase 2, prerequisite 5 |
| `cmd/hindsight-api` (`worker` subcommand) | a worker-only process: `/health`, `/health/ready`, `/health/live`, two-stage SIGTERM | worker/main.py | 200 | 07 §10, §14 |
| `internal/worker/pyerrors` | a table of Python exception message formats (P4.4, DV4-2) | openai SDK, pydantic, asyncpg | 100 | review RV-13 |
| **Total production** | | | **≈ 9 400** (≈ 8 750 without the observation tree) | |
| Go tests | ported upstream tests, golden SQL, fuzz drivers, PG integration tests | | ≈ 5 800 | 07 §14 (3 000–3 500, minus phase 2's share ≈1 000) + consolidation ≈ 2 500 (by the size of `test_consolidation*.py`, 66+37+34+27+… tests) + webhooks/scheduler ≈ 500 + the in-process consolidation driver and the cache TTL test ≈ 300 |
| TLA+ | `QueueTLA.tla`, `ConsolidationTLA.tla`, `.cfg` files | | ≈ 800 | 07 §13 (≈400) + 06 §5.3 + bounded failure counters |
| Harness tools | fault rules and barriers in `hsreplay`, the `wait_until_parked` step, the `hswebhook` receiver, `hsstress`, Python repros and the consolidation driver | | ≈ 2 000 | estimate from tasks P4.2, P4.20, P4.27, P4.31 |

### 3.1 Effort re-estimate

The source document: phase 4 = **1 week**. Per the notes this is about four times too low:

- consolidation alone is ≈4 260 lines of production Go (06 §10: 3 600 + 60 + 600) and the largest Python module after
  `memory_engine.py` (`consolidator.py`, 4 353 lines, 06 §0); upstream has 59 files and 475 tests for it
  (13 §7, table "By subsystem");
- the queue, scheduler and webhooks are ≈4 700 lines (07 §14), of which phase 2 did only ≈1 350;
- TLA+ and the mixed fleet stress test had no volume at all in the original estimate (07 §13 ≈400 lines of spec, §15 item 6),
  and the table of expected results also requires a Python repro of every counterexample (D12, 07 §13 "Phase-4 gate").

Sum of the section 4 tasks after review: **≈ 59 agent-days sequentially** (37 tasks of 0.5–3 days). The critical path
P4.2 → P4.1 → P4.17 → P4.18 → P4.20 → P4.21 → P4.22a → P4.23 → P4.29 → P4.32 → P4.34 ≈ **19 agent-days**.
With three parallel sessions, **≈ 20–21 working days, 4–4.5 calendar weeks**. Tracks Q, S, W, M are independent
of C and of phase 3 only on the base profile (auto-consolidation off); their "+consolidation" set (Q/M/W with
consolidation on: M02, `consolidation.completed`, consolidation backoff/supersede) waits for P4.23 and
is debugged in P4.29. By the time recall is ready, track C from P4.20, the "+consolidation" set and the gates remain:
≈ 12 agent-days on the critical path (≈ 2.5 weeks).

The **G4-prod** sub-gate (§5) requires ≈ 46 agent-days (without webhooks, cron, the observation tree, the consolidation model,
stress and the full system-tests list; with the P4.27 repros for the Q configurations).

## 4. Tasks

Format: **id — name** [dependencies] [CLOUD-OK/MAC-ONLY, agent-days]. Harness profiles (all inherit
phase 0's `exact.env`, which already sets `WORKER_MAX_SLOTS=1` and `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`; in the phase 4
profiles both variables are repeated explicitly so an edit of `exact.env` does not lose them: with a reserve of 2 and one slot
Python does not start (config.py:5039–5046), and with a reserve of 1 the shared pool is 0 and retain is not claimed, poller.py:597):
- `exact-queue.env` (base) = `exact.env` + `WORKER_MAX_SLOTS=1`, `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`,
  `WEBHOOK_ALLOWED_HOSTS=127.0.0.1` (otherwise `url_guard` blocks the loopback `hswebhook`, 13 §1.2, 14 §7.1),
  `WORKER_MAX_RETRIES=3`, `WORKER_TASK_RETRY_BACKOFF_SECONDS=60`, `CONSOLIDATION_LLM_PARALLELISM=1`,
  **`ENABLE_AUTO_CONSOLIDATION=false`** (as in phase 2: before P4.23 Go neither enqueues nor runs consolidation).
  The base set's Q/M/W scenarios run on it; the LLM is the `openrouter` provider through `hsreplay` with the upstream
  `harness/devstub` (scripted answers from scenario files, like P2.34b), so that P4.2's faults can be injected;
  the built-in MockLLM (`--mode mock`) does not call the proxy and does not fit the Q scenarios.
- `exact-queue-consol.env` = `exact-queue.env` with `ENABLE_AUTO_CONSOLIDATION=true`: the "+consolidation" set
  (C01–C15 and the Q/M/W scenarios that need consolidation: consolidation backoff/supersede, consolidation
  wall timeout, M02 reconcile, W with `consolidation.completed`); depends on P4.23, recordings are P4.3.
- `exact-queue-pools.env` = `exact-queue.env` + `WORKER_MAX_SLOTS=3`, consolidation reserve 2, a priority tier
  map; only for reserved pools and tiers (P4.7); the claim order is compared as a set.

The scenario moves the clock with phase 0 steps (`advance_clock`, `advance_clock_past_retry`; 14 §6.2), otherwise
`next_retry_at` never arrives under frozen time. Phase 0's quiescence (no `pending/processing`, 14 §7.7) is unreachable for
scenarios with retries, defer, consolidation backoff, supersede and F11, so phase 4 adds the step
`wait_until_parked` (P4.2): no proxy request in flight, no `processing`, and no `pending` that can be
claimed (`next_retry_at IS NULL OR ≤` the frozen "now" and the serialization predicates hold); "parked"
rows with a future `next_retry_at` are allowed and are listed in the step's report. Moving the clock is allowed after
`wait_until_parked`. The step `wait_sql: <a query returning one boolean>` (P4.3) polls the harness DB on wall-clock time
until the query returns true (`pg_sleep` does not return under a frozen clock); C14 uses it to wait for the
`llm_requests` trace flush (0.5 s timer) before deleting the bank. The Python side of all comparisons is the prod venv (17 F1),
`PYTHONHASHSEED=0` (phase 0's RP-1).

### Track 0 — input, data, harness

**P4.0 — Phase entry and golden SQL** [phases 1–2] [CLOUD-OK, 1]
- Input: `internal/worker/doc.go` (P2.31's list of unfinished work); 07 §3.5, §4.4, §5, §8; 06 §3 item 11, §3.2, §4.1–4.2.
- Output: `tools/goldens/render_sql_phase4.py` renders into `testdata/sql/phase4/*.sql` all of the phase's SQL with
  real placeholder arguments: claim of reserved pools and priority tiers (with and without a map), prune,
  recovery/release/batch recovery/reconcile, `_schedule_retry`, `_defer_operation`, a retention chunk, calls of
  discovery functions, webhook outbox insert, delivery metadata replacement, consolidation SQL (`find_unconsolidated`,
  `count_unconsolidated`, `lock_consolidation_write_set`, `_sources_changed_since_read`, `lock_live_memory_ids`,
  `insert_observation`, `rewrite_observation`, both fold functions, the delete action, history insert/trim,
  `mark_consolidated` in both modes, `_persist_pending_refresh_tags`, `count_observations_with_tags`).
  The table `docs/port/phase4-entry.md`: what of P2.31 is done, what is not, mismatches with this plan.
- Check: `python -I tools/goldens/render_sql_phase4.py --check`: a re-render equals the committed one byte for byte;
  the number of files = the number of functions in the render manifest (≥ 45).

**P4.1 — Phase 4 scenarios and oracle registration** [P4.0, P4.2] [CLOUD-OK, 2]
- Input: 07 §15 items 2, 5; 06 §11 items 1–2; 10 §15 item 3; 13 §7 (deterministic `consolidation_answers.py`,
  `consolidation_actions.py`); 17 §3.2 (the shape of prod data).
- Output:
  - profiles `harness/profiles/exact-queue{,-consol,-pools}.env` (§4 preamble);
  - `corpus/phase4/queue/Q01…Q13.yaml` (Q13: reserved pools and priority tiers on
    `exact-queue-pools`): retain with a retry on 500, defer on 429 with reset,
    embeddings unavailable, non-retryable (401, IntegrityConstraint), FK violation (retried), append conflict
    (the append is held by a P4.2 barrier on the LLM request, a synchronous retain into the same document, `release`),
    cancel of pending/processing/after the pre-check, `retry_operation` of failed/cancelled/deferred/parent,
    restart with the same `worker_id` (recovery +1 and failure at 3), wall timeout. Store backpressure end to end is not
    a scenario: on pgvector the only real source of markers is the re-embed guard, and the engine classifies it as
    a model change before the backpressure check (memory_engine.py:5376–5392); coverage is a classifier fuzz and a
    Go unit test (DV4-16). Consolidation with infinite backoff and supersede is in the "+consolidation" set;
  - `corpus/phase4/consolidation/C01…C15.yaml`: the Hermes form (`shared`, append), without scopes
    (combined), `per_tag`, `all_combinations`, explicit scopes with glob, strategies, the round limit 100 (≥120 facts),
    `momentary`, a contradiction (earlier-state note), dedup twins, bisection on an invalid answer,
    `no_durable_knowledge` with a repeated question, deletion of a source during consolidation (stale discard) and
    deletion of the bank during the task (`BankDeletedError`), both via a P4.2 barrier on the consolidation LLM request;
    **C15 "seed form"**: facts without `observation_scopes` with overlapping tag sets `builtin-memory:*`,
    `seed:*`, `session:*` ({a}, {a,b}, …) in combined mode (the prod DB form, 17 §3.2);
  - `corpus/phase4/plus-consolidation/`: the Q/M/W scenarios of the "+consolidation" set (Q consolidation with
    backoff and supersede, Q08c, Q10c, M02, W with `consolidation.completed`), profile `exact-queue-consol`;
  - `corpus/phase4/webhooks/W01…W06.yaml` (including `memory_defense.triggered` and `retain.completed`;
    `consolidation.completed` is in the "+consolidation" set), `maintenance/M01…M05.yaml` (retention, reconcile:
    "+consolidation", cron over seeded SQL rows of `mental_models`, op cleanup);
  - registering pure functions in `pyoracle`: everything from the G4.2 list.
- Check: `hsrun validate --scenarios corpus/phase4`: the YAML schema is valid; a startup probe: Python and
  Go start on each of the three profiles, Python claims and completes one retain (`/health` + operation status);
  `hsrun repeat --runs 2 --profile exact-queue --server python --mode record --upstream devstub` over the base
  Q/M/W set → `identical: true`, recordings in `recordings/phase4/qmw/` (no keys). A scenario unstable on
  Python is fixed with a D5 patch or a deviations row before P4.28.

**P4.2 — Fault injection and barriers in `hsreplay`, the `wait_until_parked` step, the `hswebhook` receiver** [—] [CLOUD-OK, 1.5]
- Input: 14 §7.5–7.7; 07 §4.3 (backpressure markers, 429), §9 (headers, redirects); 13 §1.3 (the system-tests' `POST /webhook`
  stub); 06 §3 item 11 (stale discard, `assert_job_bank_alive`); orchestrator.py:2114, 3042 (append
  conflict).
- Output: `faults.yaml` rules in the scenario: a match by step and LLM/embedding `scope`, a response
  `{status, headers, body, times}` (429 with `x-ratelimit-reset`, 500, 401, 403, a body with invalid JSON,
  a truncated response for `OutputTooLongError`); deterministic, without randomness and without a real-time
  `delay`. **Barrier** `hold: <name>`: a matching request is held until a scenario step runs
  `release <name>`; the step `wait_held <name>` waits until the request reaches the barrier (for the interleavings "deletion during
  consolidation", "bank deletion during a task", append conflict). The `wait_until_parked` step in
  `internal/harness/scenario` (definition: §4 preamble). `cmd/hswebhook`: a fixed port from the profile;
  writes `(method, path, query, headers in received order with their original case, body as bytes)` to JSONL;
  programmable responses (2xx, 5xx, 302, timeout) and a "5xx the first N times, then 2xx" mode (for G4.8).
- Check: `go test ./internal/harness/replay -run 'Fault|Barrier'` (each fault kind fires exactly `times`
  times and is written to the request log; a held request gets no answer until `release`); `go test
  ./internal/harness/scenario -run Parked` (a row with a future `next_retry_at` does not block, a claimable row
  does); `go test ./cmd/hswebhook` (header order and case preserved byte for byte).

**P4.3 — Re-recording fixtures with consolidation enabled** [P4.1] [MAC-ONLY or CLOUD-OK with a key as a secret, 1.5]
- Input: 14 §7.5 (`replay-or-record`), phase 2 §1.2 (retain request keys do not change); phase 3's P3.7b recordings (if
  it made them) are already in this directory and are reused, not rewritten.
- Output (profile `exact-queue-consol`): `recordings/phase4/consolidation/` for scenarios C01–C15 (and C10b);
  `recordings/phase4/plus/` for the Q/M/W "+consolidation" set (its scenarios declare `corpus: phase4/plus`);
  the synthetic data and the LoCoMo slice are not copied: the real phase 0 recordings `recordings/{synthetic,locomo}` already contain
  consolidation and are replayed in place. With `--recordings recordings` each scenario finds its corpus.
  The token spend report is `docs/reports/phase-4/P4.3-recording-cost.json` (`runs/` is ignored by git).
- Check: `hsrun repeat --runs 10 --profile exact-queue-consol --mode replay --scenarios
  corpus/phase4/consolidation` and the "+consolidation" set on Python → the sha256 of the dumps is the same in all 10
  (H6 on consolidation); the number of new recordings = the number of misses in the first run, 0 rewritten retain keys.

### Track Q — queue and worker

**P4.4 — Outcome classification** [P4.0] [CLOUD-OK, 2.5]
- Input: 10 §5.4 (branch order matters), §2.2; 07 §4.2–4.4; `worker/backpressure.py`, `worker/exceptions.py`;
  17 F1 (openai 3.60.0 and the other prod venv versions).
- Output: `internal/worker/outcome.go`, `internal/tasks/classify.go`: types `RetryAt`, `Defer`, `StoreBackpressure`,
  `AppendConflict`, `RateLimit`, `WallTimeout`, `BankDeleted`, `NonRetryable`; walking the cause chain like
  `__cause__`/`__context__` (`errors.Unwrap` + an explicit `Context()`); `format_task_error`; consolidation backoff and
  supersede; jitter `U(0.5,1.5)` via an injected RNG. The table `testdata/errors/class_map.tsv` is extended into a
  **table of message formats** per class: the class name and the `str(e)` template: openai `APIStatusError`
  (`Error code: 500 - {…}` with the Python `repr` of the body dict via `pyfmt.Repr`), `APIConnectionError`,
  `RateLimitError`, the pydantic `ValidationError` summary, Hindsight's own `ValueError`/`RuntimeError`, asyncpg/pgx
  constraint errors; generated by `tools/goldens/error_formats.py` in the prod venv. The same strings go into
  `_schedule_retry` (`error_message`, `result_metadata.last_retry_error`). Store backpressure: only a classifier
  unit test and a fuzz over the markers (DV4-16).
- Check: the "task type × error class" matrix (≥ 60 cells) as a Go table test and as a Q-matrix scenario via
  P4.2 on Python and Go: `(status, next_retry_at − T, error_message up to the first "\n\nTraceback", last_retry_error,
  webhook rows, superseded)` equal cell by cell; golden `str(e)` for every row of the format table, byte for byte;
  fuzz of `_consolidation_retry_backoff_seconds`, `_append_conflict_defer_seconds` (RNG = a fixed
  sequence), `_is_non_retryable_task_error`, `is_store_backpressure` (over the error taxonomy and
  markers): 1e5, 0 mismatches.

**P4.5 — Terminal writes, retry and defer** [P4.4] [CLOUD-OK, 1]
- Input: 07 §4.4, §3.7 (`_mark_all_*` on folded rows), §6 (transition table).
- Output: `_schedule_retry`, `_defer_operation` (counters `store_backpressure_defers`, `append_conflict_defers`,
  `rate_limit_defers` in `result_metadata`), `_write_terminal` (backoff 1,2,4…30 s up to 300 s, probe 42P01/3F000,
  then self-stop through the same path as SIGTERM).
- Check: P4.0 golden SQL; an integration test with PG: after every write `_status_log` contains only
  the allowed transitions of 07 §6; a "DB unavailable for 310 s" test → the process exits, the row stays `processing` and
  is returned by recovery after a restart.

**P4.6 — Wall-clock ceilings and stages** [P4.5] [CLOUD-OK, 1.5]
- Input: 07 §4.1; 10 §5.5; `worker/stage.py`; `test_worker_wall_timeout.py` (23 tests).
- Output: `context.WithDeadline` for absolute; an idle timer reset by `SetStage`; excluding the time spent
  waiting for an LLM permit (the phase 2 semaphore reports the start/end of the wait); `describe()` of the message; calling
  `on_task_wall_timeout`; `0` = no ceiling.
- Check: the 23 tests ported to `internal/worker/walltimeout_test.go` (virtual clock `clock.Fake`), all
  green; the error message equals Python's byte for byte on retain and `graph_maintenance` (scenario Q10, base
  profile) and on consolidation (Q10c, the "+consolidation" set, after P4.23).

**P4.7 — Reserved pools, priority tiers, slot accounting** [P4.0] [CLOUD-OK, 1.5]
- Input: 07 §3.1, §3.3–3.5; config.py:1174–1222.
- Output: `_get_available_slots`, `_account_tasks`, `_claim_reserved_tasks`, `_claim_consolidation_tasks` with the priority
  map (`*`→`%`, tiers in descending order, catch-all), the env reserves parser (+ the deprecated `_MAX_SLOTS`), pool order
  = the insertion order of the reserves map.
- Check: fuzz of `_get_available_slots` 1e5 and of the reserves parser 1e5: 0 mismatches; port of
  `test_claim_bank_fairness.py` (10), `test_claim_bank_serialization.py` (18), `test_retain_document_serialization.py`
  (29), `test_worker_claim_connection_reuse.py` (3) as Go integration tests with PG, all green; golden SQL;
  scenario Q13 on the `exact-queue-pools` profile (reserve, priority tiers): the dump equals Python's, the claim order
  as a set (DV4-3).

**P4.8 — Recovery and shutdown** [P4.5] [CLOUD-OK, 1.5]
- Input: 07 §5; F5, F6, F8, F11.
- Output: `recovery.go`: cutoff `SELECT now() AT TIME ZONE 'UTC'`, recovery in parallel with claiming, batch recovery
  regardless of `worker_id`, parent reconcile (a cancelled child counts as "alive", as in Python), release on
  shutdown, drain `worker_shutdown_drain_seconds` (20), task cancellation and a 5 s wait; `worker_id` = hostname;
  `max_retries` in API mode = 3 regardless of env (F8).
- Check: integration tests: (a) `kill -9` with a task in `processing` → restart with the same id → `pending`,
  `retry_count+1`; the third time → `failed` with `exceeded max recovery attempts (retry_count >= 3)`; (b) restart with
  another id → the row stays `processing` (F5, the test pins it); (c) a parent with children {completed, cancelled}
  without rollup → stays `pending` after reconcile (F11, the test pins it); the dumps of (a)–(c) equal Python's (scenario Q11).

**P4.9 — Cancel and retry with a running worker** [P4.5] [CLOUD-OK, 1]
- Input: 07 §7; 12 §6.5; 06 §2.1 (`_check_op_alive` after every LLM batch).
- Output: a status pre-check before execution (DB error → continue), `_check_op_alive` (DB error → "alive") at
  consolidation and retain checkpoints (if P2.31 did not place them, add them in the same places as Python),
  retry of a `batch_retain` parent with children.
- Check: port of `test_op_cancellation.py` (15), `test_operation_status.py` (18), `test_operation_completion.py`
  (4), `test_operation_retry_error_cleared.py` (2), green; scenario Q08 (cancelling a retain at three points, base
  profile, the points are set by a P4.2 barrier): the dump equals Python's, `_status_log` has no `X→{R,C,F}`; cancellation at a
  consolidation checkpoint is Q08c in the "+consolidation" set (after P4.23).
- Clarification after P4.9: the consolidation checkpoint is ready as `consolidation.Cancelled` (Go test
  `TestOpCancellationUpstream/ConsolidationCheckpoint`); calling it after each batch commit and porting
  `test_op_cancellation.py::TestConsolidationCheckpoint` (the test needs `run_consolidation_job`) is done by P4.22a.
  P4.9's check against `test_op_cancellation.py` is 14 of 15.

**P4.10a — Triage of the worker's upstream tests** [P4.4] [CLOUD-OK, 0.5]
- Input: 07 §15 item 3; `tests/test_worker.py` (143), `test_worker_retry_knobs.py` (4), `test_fk_violation_is_retryable.py`
  (2), `test_graph_maintenance_submit_dedup.py` (10), `test_graph_maintenance_queue_race.py` (5),
  `test_graph_maintenance_deadlock.py` (4), `test_bank_lifecycle_deadlock_retry.py` (5).
- Output: `docs/port/upstream-tests-phase4.tsv`: each test function gets a plan `port | covered-by:<go test> |
  skip:<reason>` (skip is allowed only for in-process asyncio details with no observable effect) and a port batch
  number (≤ 40 functions per batch, ordered with tests that have a DB effect first).
- Check: `python -I tools/port/check_upstream_tsv.py --plan`: every function has a status and a batch; the `skip` share
  ≤ 25% for `test_worker.py`.

**P4.10b — Porting the worker's upstream tests in batches** [P4.10a, P4.6, P4.7, P4.8, P4.9] [CLOUD-OK, 2.5]
- Output: Go tests per TSV batch (one session, one or two batches); statuses in the TSV move to `ported`.
- Check: `go test -race -tags integration ./internal/worker/... ./internal/queue/... ./internal/graphmaint/...`
  green; the TSV has no rows in `port` status (except `TestConsolidationCheckpoint`, which P4.22a closes); the
  `skip` share ≤ 25% for `test_worker.py`, each with a reason.

**P4.11 — The `worker` subcommand and signals** [P4.8] [CLOUD-OK, 0.5]
- Input: 07 §10 (`worker/main.py`), 13 §1.5 (system-tests `_WORKER_CMD` with `--http-host/--http-port`).
- Output: `hindsight-api worker --http-host --http-port` (`/health`, `/health/ready` 503 until ready,
  `/health/live` with `worker_id`, `is_shutdown`, `seconds_since_last_poll` rounded to 0.1), two-stage
  SIGINT/SIGTERM, hard exit after 120 s.
- Check: `go test ./cmd/hindsight-api -run Worker`; the `/health/live` responses of Go and Python are equal in keys and types.

### Track S — scheduler

**P4.12 — `MaintenanceLoop`, retention, reconcile, op cleanup** [P4.5] [CLOUD-OK, 1.5]
- Input: 07 §8; 03 §2.1 (call the installed functions, do not rewrite them); 17 §1 (`LLM_TRACE` 1 day,
  `OPERATION_RETENTION_DAYS=0`).
- Output: `internal/maintenance/loop.go` (jitter via RNG, 60 s tick, `_is_due` with the mark set before the run,
  `_any_job_enabled`, stop with 5+5 s), `jobs.go`: retention in chunks of 2 000 up to 1 000 chunks with a 0.25 s pause and
  one cutoff per pass; reconcile → `submit_async_consolidation` when `enable_observations AND
  enable_auto_consolidation`; op cleanup (`prune_terminal_operations`, batch 1 000); attachment sweep is a no-op.
- Check: port of `test_maintenance_loop.py` (26) and `test_maintenance_routines.py` (23); scenarios M01, M04
  (restart after `advance_clock` = a deterministic tick, 14 §9; base profile): the dump equals Python's; M02
  (reconcile enqueues consolidation only with `enable_auto_consolidation`, 07 §8) is in the "+consolidation" set,
  checked in P4.29.

**P4.13 — croniter and the cron task** [P4.12, P4.1] [CLOUD-OK, 2]
- Input: 07 §8.1; `response_models.py:1232–1244`, `mcp_tools.py:280–296` (`is_valid` at the API/MCP input);
  croniter 7.0.0 from the prod venv.
- Output: `internal/maintenance/cron.go`: a subset of 5 fields, lists/ranges/steps, month and day names,
  `@yearly/@annually/@monthly/@weekly/@daily/@midnight/@hourly`, a 6th seconds field (as in croniter); the final
  makeup of the subset is fixed from the fuzzing result; `IsValid` and `GetPrev`; `fired_since`, `full_due`;
  the discovery task via `mental_models_with_cron()` → staleness via the phase 5 interface (only for non-`full`)
  → `submit_async_refresh_mental_model(skip_if_in_flight, automatic)`.
- Output also: a predicate `InSubset(expr)` in two implementations, `internal/maintenance/cron.go` and
  `tools/oracle/cron_subset.py` (the same parse of the subset grammar; the implementations themselves are cross-checked by a fuzz).
- Check: a differential fuzz against croniter 7.0.0: (a) an expression generator from the subset grammar
  ±mutations, 1e5: if `InSubset(expr)`, `is_valid` matches 100%; if not, Go answers `false`, the case
  is counted and goes into the report `out/fuzz/cron-outside.json` (number and examples, DV4-4); Go's and Python's `InSubset`
  match on all 1e5; (b) `get_prev` for 1e5 pairs (expression from the subset, moment) in 2000–2100 UTC:
  a byte-equal ISO result; scenario M03: `mental_models` rows with two `full_refresh_cron` are seeded by
  a direct SQL INSERT (the same bytes on both sides; the MM routes are phase 5, and `POST /mental-models` immediately
  enqueues a refresh, which with the worker off stays `pending` and excludes the model from
  `mental_models_with_cron()`, http.py:6556–6569, 07 §8), restart after a clock shift, worker off: the
  `refresh_mental_model` rows in the dump equal Python's.

### Track W — webhooks

**P4.14 — `url_guard`** [P4.1] [CLOUD-OK, 1.5]
- Input: 07 §9 (SSRF); `webhooks/url_guard.py`; Python 3.12.3 on familyclaw (17 §2): the `ipaddress` tables of that
  version.
- Output: `internal/webhooks/urlguard.go`: `validate_url_syntax` (control characters, scheme, port, host,
  IP literals, `[v6]`, `inet_aton` forms like `2130706433`, `127.1`, `0x7f.1`), classification
  `is_private|is_loopback|is_link_local|is_reserved|is_multicast|is_unspecified` + `100.64.0.0/10`, v4-mapped v6,
  the allowlist (network/host; a host match turns off all checks); `GuardedDialer` (resolve, refuse if any
  address is blocked, dial only checked IPs), `CheckRedirect → ErrUseLastResponse`, `Proxy: nil`.
- Check: a classification fuzz against Python 3.12.3 `-I` on a corpus (all IANA table boundaries ±1, random v4/v6,
  mapped, legacy forms, hosts with an allowlist) 1e6: 0 mismatches; port of `test_webhook_url_guard.py` (34),
  green.

**P4.15 — Webhook delivery** [P4.14, P4.4, P4.2] [CLOUD-OK, 2]
- Input: 07 §2.3, §9; 10 §7; F1, F12; `webhooks/manager.py:22–23`.
- Output: matching (`enabled AND event ∈ event_types`, env webhooks + table; types `consolidation.completed`,
  `retain.completed`, `memory_defense.triggered`, `mental_model.refreshed`), outbox insert with `$ts` from
  `clock`, payload = the bytes of Pydantic `model_dump_json(exclude_none=True)` (pyjson compact, model field order),
  delivery: GET/POST, application headers in Python order (memory_engine.py:5769–5795): user
  headers between `Content-Type` and `X-Hindsight-Event`; a user override of `Content-Type` keeps the
  first position (the dict override in Python is case-sensitive; replicate that too), signatures `sha256=` v1,
  `X-Hub-Signature-256`, v2 `t=<unix>,v1=…`; the transport is `net/http` (it sorts keys and canonicalizes names;
  transport headers differ from aiohttp: DV4-14); replacing `result_metadata` with `{last_status_code,
  last_response_body[:2048 code points], last_attempt_at}`; schedule `[5,300,1800,7200,18000]`, failure at
  `retry_count ≥ 5`; a blocked URL goes into the generic retry (F1).
- Check: port of `test_webhooks.py` (72) per the P4.10a TSV rule; scenarios W01–W06 (base profile) under
  a frozen clock: in the `hswebhook` logs of Go and Python the body, v1/v2 signatures, method, path and
  query are equal byte for byte; the ordered list of application headers is equal (names case-insensitive, values exact);
  the transport headers `Host`, `User-Agent`, `Accept`, `Accept-Encoding`, `Content-Length` are excluded (DV4-14); the
  `async_operations` dump is equal. W with `consolidation.completed` is in the "+consolidation" set (P4.29).

**P4.16 — Webhook routes** [P4.15] [CLOUD-OK, 1]
- Input: 01 §4.7 (http.py:9429–9748), §4.3 (`WebhookResponse`, `WebhookDeliveryResponse.from_async_operation_row`,
  keep-nulls).
- Output: `POST/GET /webhooks`, `DELETE/PATCH /webhooks/{id}`, `GET …/deliveries` (cursor = `created_at`
  of the last one, limit ≤ 200); 400 from `WebhookURLError`, 422 `"Invalid webhook ID"`, 422 on an empty PATCH, 404.
- Check: `tools/httpdiff` on the corpus `testdata/http/webhooks.jsonl` (≥ 80 requests): 0 mismatches; G1.5
  `specdiff` for 5 operations: 0 structural mismatches. The corpus includes `GET /v1/default/banks/{bank}/operations/{id}?include_payload=true`
  for a `webhook_delivery` row (id from the deliveries list): Python returns `task_payload` with `secret` in plain text
  (07 §2.3; memory_engine.py:22946 without a type filter); Go repeats this, fix candidate FC4-14.

### Track C — consolidation

**P4.17 — Pure consolidation core** [P4.1] [CLOUD-OK, 2]
- Input: 06 §2 item 5, §2.1, §3.1 (`to_actions`, `_with_earlier_states`, `_end_sentence`), §3.2 (dedup ties), 09 §2.2.
- Output: `internal/consolidation/core`: `_consolidation_batch_key`, `_resolve_obs_tags_list`, `_expand_scope_globs`
  (`fnmatchcase`, only `*`), `_resolve_write_scopes`, `_scope_sort_key`, `_fair_group_slice`, strategy parsing and
  selection, `_effective_scope_limit`, `_norm_obs_text`, `_latest_time`, `fact_sentence`, `to_actions`,
  `_with_earlier_states` (splitting by lookahead: a hand-written scanner, RE2 cannot do it), `with_real_ids`,
  `_aggregate_source_fields`, `preview_consolidation_strategies`; the dynamic schema `_build_fact_response_model`
  from the P0.12 golden.
- Check: `scripts/gates/phase4-fuzz.sh --only consolidation`: each function 1e5 against the oracle, 0
  mismatches (datetime as ISO with tz, list order exact); port of `test_consolidation_write_scopes.py` (34),
  `test_consolidation_strategy_resolution.py` (27), `test_consolidation_fair_fetch.py` (5),
  `test_consolidation_temporal_merge.py` (6), green. Clarification after P4.17: only the pure tests are
  ported here (fair_fetch 4 of 5, temporal_merge 2 of 6); `test_round_holds_every_waiting_group_not_just_the_oldest`
  moves to P4.22a, three async temporal_merge tests to P4.22b, the store-owned fold is `skip` (DV4-21).

**P4.18 — Prompt assembly and re-ask** [P4.17] [CLOUD-OK, 1.5]
- Input: 09 §2.2 (prompt bytes, 4 JSON modes, `repr`), 06 §3.1 (F/O aliases, `_build_observations_for_llm`,
  `closest existing observations`, ` (stated after this fact)`, capacity), §3.1 `_call_with_one_reask` (pydantic error
  text), §3.2 (`_DEDUP_PROMPT`); 06 §12 R3.
- Output: `internal/prompts/consolidation` (a builder on `pyfmt.Format`), `reask.go`: a response validator with pydantic's
  lax-mode rules for the `_build_fact_response_model` schema (which coercions are accepted) and a table of
  pydantic 2.14.4 messages for the error forms this schema produces (`missing`, `enum`, `string_type`, `list_type`,
  `int_parsing`, …), captured by the generator `tools/goldens/pydantic_errors.py` in the prod venv. `json_invalid` is not
  in the table: invalid JSON (like `OutputTooLongError`) goes to fail fast and bisection per `_classify_batch_failure`, and
  a re-ask happens only after a `ValidationError` (06 §3.1). The `operation=consolidation` branch in `internal/prompts/preview`
  (the P1.31 skeleton, ≈60 lines): responses equal `testdata/golden/preview/` for consolidation.
- Check: the consolidation golden renders from P0.11 (all "consolidation", "consolidation_reask", "dedup" cases),
  byte for byte; `go test ./internal/prompts/consolidation -run Golden`; a fuzz over 1e4 syntactically valid JSON responses
  that violate the schema (a generator from the schema: omissions, extra fields, wrong types, numeric strings, null, outside the enum):
  the "accepted/rejected" decision (lax coercions) and the `reask_messages` bytes match: 0 mismatches with Python
  (an unknown error form → the test fails with its dump instead of staying silent).

**P4.19 — Observation and history SQL** [P4.0] [CLOUD-OK, 1.5]
- Input: 06 §3 item 11, §3.2 (folds: `array_agg(DISTINCT)` gives ids in uuid order), §4.1–4.3; 11 §2.4.
- Output: `internal/store/pg/consolidation.go`: all the consolidation functions from P4.0; `clear_observations*`,
  `requeue_failed_consolidation` (two commands without a transaction, as in Python), `observation_scope_counts`.
- Check: golden SQL; the driver `tools/oracle/store_driver.py` runs a fixed sequence of
  calls on Python and Go over copies of one DB → the `hsdump` dump is equal; a test: `proof_count = count(DISTINCT
  source_memory_ids)` after every call.

**P4.20 — Consolidation LLM layer, dedup and the in-process driver** [P4.18, P4.19, P4.3, phase 3] [CLOUD-OK, 2.5]
- Input: 06 §3.1 (temperature 0.0, `scope="consolidation"`, soft schema, `PromptCachePrefix`, 3 outer attempts,
  `_classify_batch_failure`, backoff `min(2^(a−1),8)`), §3.2 (probe `recall_unified` top-5 semantic only,
  `>=` on a tie, `_DedupDecision`, `sanitize_llm_output(text).strip()`); §3 items 2, 10 (one embedder call
  on the fact texts with `input_type="query"`, one on the action texts with dedup by text).
- Output: `_consolidate_batch_with_llm`, `_call_with_one_reask`, `_validate_items` (dropping one item at a time),
  `_dedup_adjudicate`; an in-process batch driver: Python `tools/oracle/consolidation_driver.py` (modelled on
  P4.19's `store_driver.py`: on a DB snapshot it calls `_process_memory_batch` for given facts under `hsreplay`) and
  a Go mirror `go test -tags driver ./internal/consolidation -run Driver`, without HTTP, the queue and P4.22a/P4.23.
  DB snapshots are dumps of scenarios C01–C08 on Python at the moment before consolidation (from the P4.3 recording).
- Check: the driver on snapshots C01–C06 under `hsreplay` (P4.3 fixtures): the multiset `(endpoint, key)` equals
  Python's; the case with an invalid answer (P4.2) gives the same re-ask request byte for byte; port of
  `test_consolidation_dedup.py` (37), green. End-to-end scenario replay is in P4.29.
- Clarification after P4.20: the driver checks the preparatory half of `_process_memory_batch` (recall per fact,
  pool, capacity, `_settle_skips`, prepared deletes/updates/creates, action embeddings, dedup); it is ready
  as `consolidation.Pass.Prepare`; Python stops before the write transaction. P4.21 adds to `Prepare` the
  transaction, history and the per-fact result; `ApplyDedupCreateFold` already returns the live source ids for
  `note_observation_written`. The tests `test_process_batch_reports_{skipped,created}_*` check the write result and
  move to P4.21 (DV4-27). Snapshot C07 (31 MB) is not stored: the check requires C01–C06.

**P4.21 — `_process_memory_batch` and the write transaction** [P4.19, P4.20] [CLOUD-OK, 2]
- Input: 06 §3 items 1–12, §4.1–4.2, §5.1; 16 §2 (`assert_job_bank_alive`), §5 (`note_observation_written`).
- Output: recall per fact (`budget=low`, `max_tokens=512`, `fact_type=[observation]`, `tags_match`
  `all_strict`/`any`, `include_source_facts`, `reranking="interleave"`, `_connection_budget=1`, a ready vector),
  merging the pool in recall order, capacity, the triage stub, `_settle_skips`, preparing
  deletes/updates/creates (preflight `FOR SHARE` outside the transaction, exact-dup guard, dedup under a semaphore of 8),
  the transaction: write-set lock (documents `FOR SHARE` by id, then rows `FOR NO KEY UPDATE` by id) → bank alive →
  stale discard → deletes → updates + history → creates/folds → merged-away evidence → the
  `consolidated_at` stamp from the Go `clock`; the per-fact result.
- Check: port of `test_consolidation_batch_atomicity.py` (5), `test_consolidation_update_delete_same_observation.py`,
  `test_observation_history.py` (4), `test_observation_history_fk_race.py`, `test_consolidation_current_tags.py` (2),
  green; the P4.20 driver on snapshots C01–C08: the dump of `memory_units` (observation) and `observation_history` after
  the batch equals Python's.

**P4.22a — The consolidation task loop** [P4.21, P4.4] [CLOUD-OK, 2]
- Input: 06 §2 items 1–10, §2.1 (bisection, re-ask on `no_durable_knowledge` up to 2 times, `mark_consolidated(failed=True)`),
  §5.1 (scope locks in sorted order, `_gather_or_cancel`); 10 §5.3, §5.6; 16 §5
  (`record_consolidation_events`).
- Output: `_handle_consolidation` (provider `none` → `skipped`), `run_consolidation_job`, fair sampling
  (`read_limit = limit·5` with parallelism > 1; a stable sort without an id tie-break), groups in order of first
  appearance, batches of 8, parallel dispatch (semaphore + scope mutexes, cancelling siblings on the first
  error and returning the original error), progress, the round limit and re-enqueueing, `pending_refresh_tags`,
  statistics keys in Python order, the MM refresh hook (a phase 5 interface; without MMs, 0), the cancellation
  checkpoint after each batch commit, `consolidation.Cancelled` (ready in P4.9), completion via
  `_mark_operation_completed_and_fire_webhook` with a fallback, `operations.MarkCompletedAndFireWebhook` (ready in P4.9), `bank_stats_cache` invalidation (16 §2), submitting
  vector-index maintenance.
- Check: `test_consolidation_scope_parallelism.py` (12), `test_consolidation_round_limit.py` (2),
  `test_consolidation_reschedule_after_round.py`, `test_consolidation_fair_fetch.py::
  test_round_holds_every_waiting_group_not_just_the_oldest` (from P4.17), `test_op_cancellation.py::TestConsolidationCheckpoint`
  (from P4.9) are ported first, green; a stats cache invalidation test with
  `BANK_STATS_CACHE_TTL_SECONDS=60` (the exact profile has TTL 0, the gates do not see this): `GET …/stats` before and after
  consolidation on Go and Python gives the same observation counters; `go test -race` on the package.

**P4.22b — Porting the consolidation upstream tests** [P4.22a] [CLOUD-OK, 2]
- Input: the P4.10a TSV rule (triage, then batches of ≤ 40 functions).
- Check: port of `test_consolidation.py` (66; `TestMentalModelRefreshAfterConsolidation::test_mental_model_with_trigger_is_refreshed_after_consolidation`
  is ported by P5.19b, the MM refresh trigger, DV4-31), `test_consolidation_failure_recovery.py` (9),
  `test_consolidation_failure_isolation.py` (4), `test_consolidation_batch_failure_visibility.py` (7),
  `test_consolidation_retry_budget.py` (19), `test_consolidation_retry_dedup_by_bank.py` (6), from P4.17,
  `test_consolidation_temporal_merge.py::{test_dedup_create_fold_widens_bounds_of_the_twin,
  test_update_widens_bounds_from_its_source_facts, test_dedup_update_fold_unions_the_bounds_of_both_rows}` (3) and
  `skip` per DV4-21 for `test_store_owned_fold_merges_bounds_like_the_sql_path`, green; the `skip` share
  for `test_consolidation*.py` ≤ 15%.

**P4.23 — Consolidation enqueueing and observation routes** [P4.22a] [CLOUD-OK, 1.5]
- Input: 12 §6.1, §6.3; 07 §2.1 (dedupe only for unscoped, merge of `pending_refresh_tags` as a sorted union); 11 §2.4;
  01 §4.7, §4.3 (response shapes).
- Output: `submit_async_consolidation`; enabling post-retain enqueueing (the phase 2 flag); `POST /consolidate` (an empty
  body is allowed), `POST /consolidation/recover`, `DELETE /observations`, `GET /observations/scopes`,
  `POST /consolidation-strategies/preview`, `DELETE /memories/{id}/observations` (always enqueues consolidation with
  auto-consolidation on, 11 §2.4).
- Check: port of `test_consolidation_submit_atomic_dedup.py` (4); `httpdiff` over `testdata/http/observations.jsonl`
  (≥ 60 requests): 0 mismatches; `specdiff` over 6 operations: 0.

**P4.24 — Observation tree** [P4.19] [CLOUD-OK, 1.5] (G4-full only)
- Input: 06 §4.4.
- Output: `internal/observationtree` (TF-IDF, seeding, assignment, recursive splitting, names, slug, misc by
  months/ISO weeks, OKF markdown); float sums in numpy order (`bincount`, `add.at`), sequentially by
  index.
- Check: golden JSON from Python on a corpus (synthetic data, LoCoMo after consolidation, C scenarios), byte for byte;
  port of `test_observation_tree.py` (18), `test_observation_tree_api.py` (5). If byte equality is unreachable because of
  floats, row DV4-12 with an example and a tolerance on `round(…, 9)` keys.
- Fact (2026-12-12): `internal/observationtree` (numpy order reproduced, `log` correctly rounded), `GET /observations/tree`; golden corpus `testdata/obstree` (49 banks: synthetic data, phase 0 dumps incl. LoCoMo after consolidation, C snapshots): 49/49 byte for byte, oracle 5000 banks: 0 mismatches, `hsrun pair` 18 requests: 0; ported 18 + 3 (2 skip); BLAS order: DV4-12 without a tolerance; report `docs/reports/phase-4/P4.24.md`.

### Track M — TLA+ models

**P4.25 — `QueueTLA` with cron** [—] [CLOUD-OK, 3]
- Input: 07 §13 (constants, variables, actions, properties), §6 (transitions), §5, §7, §8.1, §11 F4; 12 §6.4
  (`dedupe_in_flight_payload_key` without a bank lock: check against the code before modelling), 12 §6.5
  (the parent self-heal in `get_operation_status`).
- Output: `tla/QueueTLA.tla` (actions Submit, ClaimBegin/ClaimCommit with SKIP LOCKED and "strictly older pending",
  PreCheck, Checkpoint, Finish*, EngineTerminalThenRaise, Cancel, RetryOp, Crash, Restart, Recover, Shutdown/
  Release, Decommission, Tick, Discover/StaleCheck/SubmitRefresh/Fire, ParentRollup, Reconcile,
  GetStatusSelfHeal); failures are bounded by counters inside the spec (`MaxTransientFailures` for
  unbounded consolidation retries and append-conflict/rate-limit defers, `MaxCancels`, `MaxRetryOps`), not by
  `CONSTRAINT`: when a counter is exhausted the action is disabled, and liveness is checked honestly; each
  operation has a comment with a Python `file:line` reference; configurations `tla/cfg/Q1…Q9.cfg` (§5 G4.4);
  `tools/tla/run.sh` (TLC with `-workers auto -deadlock`, output to `out/tla/<cfg>.json`: result, property,
  trace length, number of states); counterexample traces → `out/tla/traces/*.txt`.
- Check: `tools/tla/run.sh --check-expected tla/expected.json` → exit code 0 (each configuration gave the expected
  result); each configuration finishes in ≤ 30 min on 4 cores; in `tla/MAPPING.md` every action
  has a code reference.

**P4.26 — `ConsolidationTLA`** [—] [CLOUD-OK, 1.5]
- Input: 06 §5.1–5.3; 11 §5 (deletion cascade and lock order); 06 §4.3 (deleting a source deletes
  observations in the same transaction).
- Output: `tla/ConsolidationTLA.tla`: an observation `{sources, proof}`, consolidators `ReadSnapshot → LLM → Lock →
  Write(snapshot ∪ new) → Unlock`, scope mutexes, the write-set lock, stale discard, `delete_document` with the lock order of
  11 §2.3; properties `NoLostSource`, `ProofEqualsSources`, `NoDeadlock`; configurations K1–K5 and K3s (§5 G4.4; K3 is the prod form with tag groups, 17 §3.2).
- Check: `tools/tla/run.sh --spec ConsolidationTLA --check-expected tla/expected.json` → exit code 0.
- Fact (2026-12-12): `tla/ConsolidationTLA.tla` (one LLM batch = one fact, row and document locks one at a time in id order, a transaction's data visible at its commit), K1–K5 and K3s are `tla/cfg/K*.cfg`, the expectations are `tla/expected.json`: K1, K3 violate NoLostSource, K4 violates NoLostSource and NoDuplicateCreate, the rest hold; new findings N4 (an update skipped, the fact still marked) and N5 (a dangling source after a lost source and a deletion): 19 §ConsolidationTLA, FC4-22/23, no cfg until the P4.27k repro; report `docs/reports/phase-4/P4.26.md`.

**P4.27 — Python repros of counterexamples** [P4.25, P4.26, P4.1] [CLOUD-OK, 1.5]
- Input: TLC traces; D12; the open question in 06 §12 "§5.2 PLAUSIBLE, needs a deterministic repro".
- Output: `tools/repro/*.py`, one per expected counterexample (F2, F3, F6, F7, F11, §5.2 lost source, double
  execution through shutdown-drain), run against the reference with a controlled interleaving (barriers via
  monkeypatch inside a `python -I` driver; this is a harness, not a reference patch); the result is `docs/research/19-queue-findings.md`:
  TLC trace ↔ repro steps ↔ observed DB state; status `confirmed | not-reproducible`. Separately, an audit of the
  reachability of `EngineTerminalThenRaise` (Q6): whether the code has a path "the engine wrote a terminal state, then raised"
  (status `reachable | unreachable` with references).
- Split for the gates: **P4.27q**, repros of the Q configurations (F2, F3, F6, F7, F11, shutdown-drain, the Q6 audit), is part of
  G4-prod; **P4.27k**, repros of the K configurations (§5.2 lost source, K4), is G4-full only.
- Check: `python -I tools/repro/run_all.py --json out/repro.json [--only queue]` → every counterexample
  has a status; every `confirmed` one has a row in `docs/deviations.md` (section "Fix candidates") with
  a reference.
- Fact P4.27q (2026-12-10): `tools/repro/` (the `rig.py` harness, 11 repros, `run_all.py`; task bodies are scripted
  coroutines on barriers, the rest is 1.3.0 code). F2, F3, F5, F6, F7, F11 (Q8 and Q8h), N1, N2, N3 are `confirmed`;
  shutdown-drain (Q7) is `not-reproducible` (cancelling the drain stops the executor in the terminal write too);
  the Q6 audit is `reachable` (C→F). The `violates-unreproduced` entries in `tla/expected.json` were changed to `violates` with
  a repro; report `docs/reports/phase-4/P4.27q.md`, analysis in 19 §P4.27q.
- Fact P4.27k (2026-12-12): `tools/repro/consol.py` (the real 1.3.0 consolidation on the `rig.py` harness; only the
  LLM answer is scripted) and 4 repros (`run_all.py --only consolidation`): K1/K3 (FC4-11), K4 (FC4-2), N4 (FC4-22), N5
  (FC4-23), all `confirmed`; the K2 and N5 controls at parallelism 1 hold. N4 and N5 entered the gates as `K5n` and
  `K3d`; report `docs/reports/phase-4/P4.27k.md`, analysis in 19 §P4.27k.

### Track G — gates and closing

**P4.28 — Queue differential scenario** [P4.10b, P4.2] [CLOUD-OK, 1.5]
- Input: 07 §15 item 5; F10 (`created_at` ties).
- Output: a run of Q01–Q13 (base set, profiles `exact-queue` and `exact-queue-pools`) on Python and Go; the
  `async_operations` dump rule for F10: within groups with equal
  `created_at` the claim order is compared as a set (DV4-3).
- Check: G4.5 on the queue set.
- Fact (2026-12-10): the `queue` set (Q01–Q15 with Q11b, Q13 on `exact-queue-pools`) is the rows of
  `scripts/gates/phase4-replay.tsv`, gate `scripts/gates/phase4-replay.sh --sets queue`; the Q13 recordings are
  `recordings/phase4/pools/` (hsfakellm). The F10 rule is held by the frozen clock, content-based `hsdump` labels and
  `order: time` of the operations list (`TestClaimOrderTiesAsSet`). Q13 was rebuilt: warm and hot are enqueued while all
  slots are busy, and each claim happens at a fixed point; the `llm_requests` trace inserts and the startup
  recovery transactions are counted per run (H-48).

**P4.29 — Replay gate for consolidation and the "+consolidation" set** [P4.3, P4.23] [CLOUD-OK, 2.5]
- A debugging loop until 0 misses and empty diffs on the synthetic data, LoCoMo, C01–C15 and the Q/M/W "+consolidation" set
  (Q consolidation scenarios, Q08c, Q10c, M02, W with `consolidation.completed`; profile `exact-queue-consol`);
  each cause of differences gets a Go fix, a deviations row or a D5 reference patch.
- Check: G4.5 on the consolidation and "+consolidation" sets, G4.6.
- Fact (2026-12-10): the gate is `scripts/gates/phase4-replay.sh`. G4.6 is the files `harness/sql/invariants/*.sql` (one
  check per file, as in G2.5; added `obs_sources_nonempty`, `obs_history_live`, `obs_history_max_entries`),
  there is no separate `phase4.sql`; the gate runs them after every step that ends in quiescence
  (`hsrun run|repeat --invariants-each-step`), on Python and on Go; after a `quiesce: false` step there is no quiescence, and the check
  runs after the next quiet step. The `_status_log` transitions (`status_log_transitions`) are checked in the same place:
  hsrun installs `harness._status_log` at server start, and the invariants run reads the log when the table exists.
  The candidate "sources are stamped" is `obs_sources_stamped` (`verify-first`); the gate writes its rows into the
  scenario's `verify-first.json` and into the result row; on Python 0 rows in all 49 scenarios (405 steps),
  but no scenario goes through the paths where it legitimately breaks, so it stays `verify-first`.
  C07 is rerun with
  `CONSOLIDATION_RECONCILE_INTERVAL_SECONDS=0`: the startup reconcile tick commits at an unpredictable step
  (reconcile is covered by M02).

**P4.30 — Phase system-tests** [P4.23, P4.12, P4.11; for the full list P4.13, P4.16] [CLOUD-OK, 2]
- Input: 13 §1.2, §1.4–1.5 (environment, launcher shim, skip list), 07 §15 item 4, 06 §11 item 5; prerequisite 8.
- Output: `harness/systest/phase4.txt` (file list, §5 G4.7), skip entries with reasons; an environment variant
  `harness/systest/env-phase4.patch` (`RERANKER_PROVIDER=rrf`, the typesafe variables are accepted and ignored)
  and the Python baseline `systest-phase4.json` re-recorded on it (3 runs).
- Check: G4.7.

**P4.31 — Mixed fleet stress test `hsstress`** [P4.11, P4.28, P4.22a] [CLOUD-OK, 2]
- Input: 07 §12, §15 item 6; F6 (different `worker_id`s are mandatory); 14 §9 (prod profile).
- Output: `cmd/hsstress`: one DB, 3 Go `worker` processes + 1 Python `hindsight-worker` (different ids), the API is
  Go; a generator of 1 000 tasks (single and batch retains, append to one document ×16, unscoped and scoped consolidation,
  `graph_maintenance`, webhooks to `hswebhook` in "5xx the first N times, then 2xx" mode), MockLLM (in process,
  bypassing the proxy) + synthetic embeddings through the proxy; P4.2 faults with a probability, only on embeddings and
  only in the window of the first 60 % of the run; `kill -9` of a random worker every 10–30 s with a restart under the same id
  (10 kills per run); the clock is real, so the webhook schedule (up to 18 000 s) and the consolidation backoff (up to
  1 800 s) cannot expire; quiescence is defined per G4.8 item 3; an invariant sampler I1–I9 every 100 ms;
  `_status_log`; the proxy request log.
- Check: G4.8.
- Fact (2026-12-10): the gate is `scripts/gates/phase4-stress.sh` (handover R5, the FC4-21 repro on both sides,
  py/mix/hy × seeds 1–3, `hsstress verify`); the third fleet `hy-<seed>` is the D14 hybrid with consolidation in Go.
  Differences from the text above are H-49 (hsfakellm instead of MockLLM, Go claims only executable types, the API goes through
  `hsfront`, I3 by claim). Found FC4-21 (a lost self-link on a kill between the commit and the checkpoint).

**P4.32 — Prod mode** [P4.29] [CLOUD-OK, 1]
- Input: 14 §9 "Production mode"; P0.24 (tolerances).
- Check: G4.9.

**P4.33 — Private corpus** [P4.29] [MAC-ONLY, 0.5]
- Check: G4.10; a report without private text (counters, labels).
- Fact (2026-12-10): G4.10 is `scripts/gates/phase4-private.sh [--fetch] [--dump FILE]`. The scenario
  `corpus/private/family/F04-family-consolidation.yaml` (generator `rebuild_scenario.py --name … --corpus
  private/family/phase4` from the archive), fixtures `recordings/private/family/phase4/` against `hsfakellm` (D13), profile
  `exact-queue-consol`; G4.5/G4.6 as in P4.29 (rules in `phase4-replay.accepted.tsv`). The "live DB" invariants run on
  a fresh read-only copy (`familyclaw-copy.sh --fetch`, restored into a temporary cluster), not over SSH:
  `hsrun invariants --vector-indexes` over `harness/sql/invariants/` without `_status_log` is the prod-safe
  subset; there is no separate `phase4-prod.sql`.

**P4.34 — Phase closing** [all] [CLOUD-OK, 0.5]
- Output: the `docs/deviations.md` rows from §6 with references to tests; the phase report (gates, P4.3 token spend, the TLC
  and repro results, the user's decisions on fix candidates).
- Output also: `scripts/gates/phase4.sh --prod` with an explicit list of G4-prod targets (G4.1; G4.2, all targets except
  `url_guard`, signatures and croniter; G4.3 without the `webhooks` and `maintenance/cron` packages; G4.4, `--spec QueueTLA`;
  G4.5, the queue, consolidation, "+consolidation" sets without W; G4.6; G4.7, `phase4-prod.txt`; G4.9; G4.10; the
  P4.27q repros) and `--full`.
- Check: `scripts/gates/phase4.sh --full` green in two runs in a row on a clean DB.
- Fact (2026-12-10): `scripts/gates/phase4.sh --prod|--full [--only …] [--jobs 2]`: targets G4.1–G4.10 (G4.6 inside
  G4.5 and G4.9), the P4.27 repros and regressions of the earlier gates on the same commit: `scripts/gate/hybrid.sh` (in G4-prod the hybrid's Go worker
  must claim and run consolidation, phase 6 §0.4–0.5; `hybrid.sh --go-claim executable`, built with
  `-tags hsstress` while `worker.PortedOnly()` lacks consolidation until the P6.2 switch; the deployed claim is
  `R-hybrid-ported`), `phase2-mock.sh`, `phase2-replay.sh`,
  `scripts/p3/gate.sh public`. G4.2 in G4-prod is 8 oracle targets (consolidation and the worker; `url_guard`, signatures and
  croniter are not built). The run results and the phase report are in `docs/reports/phase-4.md`.
- Fact (2026-12-13): `--full` extended: G4.2 adds `url_guard` (1e6), webhook signatures, the observation tree; G4.3 adds
  webhook delivery and routes, the tree; G4.4 adds `ConsolidationTLA`; the P4.27k repros; new targets P4.16 (httpdiff of the webhook
  routes) and P4.24 (the tree, Python against Go); G4.5 adds the maintenance and webhooks sets; G4.7 is
  `harness/systest/phase4-full.txt` (114 tests, the Python baseline re-recorded). The scenarios of phase 2 tasks are not run:
  W03 (P2.33, memory defense) and S21j (P2.30b, reprocess), listed in `phase4-replay.pending.tsv`.

Sum: track 0 — 6, Q — 12.5, S — 3.5, W — 4.5, C — 16.5, M — 6, G — 10 = **59 agent-days** (was 52; +7 from the
review: the Q/M/W profiles and recordings, barriers and `wait_until_parked`, the error format table, the in-process driver,
splitting P4.10 and P4.22, failure counters in TLA+, the "+consolidation" set, the system-tests environment).

"Prod path first" order (D10): G4-prod requires P4.0–P4.12 (with P4.10a/b), P4.17–P4.23 (with P4.22a/b), P4.25,
P4.27q, P4.28–P4.30 (the prod subset), P4.32, P4.33 and `phase4.sh --prod` from P4.34. Webhooks (W), cron (P4.13),
the tree (P4.24), `ConsolidationTLA` and the P4.27k repros (P4.26–P4.27), stress (P4.31) come after and close G4-full.

## 5. Phase gates

Two stages. **G4-prod** (opens the phase 6 shadow together with G2-prod, M3a and milestone 5A, see phase-6 §2; `scripts/gates/phase4.sh --prod`, the target list is in
P4.34): G4.1–G4.6, G4.9, G4.10 on the prod path: consolidation in the `shared` scope, without scopes and in the seed form (C15:
combined, overlapping tag groups), the retain/consolidation/graph_maintenance queue, retention and reconcile;
G4.4 only for `QueueTLA` (Q1–Q9) together with the P4.27q repros; G4.7 is the prod list. **G4-full** (closes the phase): everything,
including webhooks, cron, the observation tree, `ConsolidationTLA`, the P4.27k repros and the G4.8 stress test. The phase is closed when
`scripts/gates/phase4.sh --full` is green in two runs in a row on a clean DB. The exact-run profiles are
`exact-queue{,-consol,-pools}.env` (§4), Postgres under libfaketime (14 §5–6).

### G4.1 Golden SQL (exact)
```
python -I tools/goldens/render_sql_phase4.py --check
go test -count=1 -run 'GoldenSQL' ./internal/queue/... ./internal/worker/... ./internal/maintenance/... \
  ./internal/webhooks/... ./internal/store/pg/... ./internal/consolidation/...
```
Green: each Go SQL text equals `testdata/sql/phase4/*.sql` after collapsing whitespace runs
into one space; no SQL from the P4.0 manifest without a test.

### G4.2 Differential fuzzing (exact)
```
HS_ORACLE="python -I tools/oracle/phase4_oracle.py" scripts/gates/phase4-fuzz.sh
```
Targets and iteration counts (in CI, 1e4 per target):

| Target | Iterations | Note |
|---|---|---|
| `_get_available_slots`, the reserves parser, `max_fold_peers_for_retry` | 1e5 | 07 §3.3, §3.7 |
| `_consolidation_retry_backoff_seconds`, `_append_conflict_defer_seconds` (fixed RNG), `_summarise_child_error_messages`, `_is_non_retryable_task_error` (by taxonomy), `format_task_error` | 1e5 | 10 §15 item 1; 07 §15 item 2 |
| `url_guard`: address classification and `validate_url_syntax` | 1e6 | 07 §9; Python 3.12.3 |
| v1/v2 signatures (fixed secret, body, `t`) | 1e5 | 10 §7 |
| `is_store_backpressure`, `is_append_conflict` (cause chains, markers) | 1e5 | 07 §4.3; DV4-16 |
| croniter `is_valid` and `get_prev`, `fired_since`/`full_due`, `InSubset` | 1e5 + the dictionary `testdata/cron/vectors.txt` | 07 §8.1 |
| the pure consolidation core (17 functions of P4.17), `_build_observations_for_llm`, `preview_consolidation_strategies` | 1e5 | 06 §11 item 1 |
| consolidation response validation (lax coercions) and `reask_messages` on syntactically valid JSON that violates the schema | 1e4 | 06 §3.1 |

Green: 0 mismatches (comparison of JSON output; floats bit for bit, datetimes as ISO with tz); crashers in `testdata/fuzz/`;
the only allowed difference is `is_valid` on expressions where `InSubset(expr)` is false: Go answers `false`, such
cases are counted and go into the DV4-4 report (a mechanical rule instead of a fixed list).

### G4.3 Ported upstream tests (exact)
```
go test -race -count=1 -tags integration ./internal/queue/... ./internal/worker/... ./internal/tasks/... \
  ./internal/maintenance/... ./internal/webhooks/... ./internal/consolidation/... ./internal/observations/... \
  ./internal/graphmaint/... ./cmd/hindsight-api/...
python -I tools/port/check_upstream_tsv.py docs/port/upstream-tests-phase4.tsv
```
Green: all Go tests pass under `-race`; in the TSV every test function of the files from tasks P4.6–P4.24 has a status;
`skip` comes with a reason, and their share is ≤ 25% for `test_worker.py` and ≤ 15% for `test_consolidation*.py`.

### G4.4 TLC (exact, per the table of expected results)
```
tools/tla/run.sh --all --check-expected tla/expected.json        # G4-prod: --spec QueueTLA
```
Default bounds: `Workers = {w1, w2}`, `Tasks` = 3 (Q8: 3 with a parent), `MaxRetries = 3`,
`MaxCrashes = 2`, `WebhookMax = 6` (in the model 3, with the same "≥ limit → fail" logic), `Procs = 2`, `Fires = 2`,
`MaxTransientFailures = 2`, `MaxCancels = 1`, `MaxRetryOps = 1`; symmetry over `Workers` where the ids differ.
Paths unbounded in Python (infinite consolidation backoff and append-conflict/rate-limit defer, F4; the
Cancel/RetryOp cycle `X→P→X`) are bounded by **counters inside the spec**: once exhausted, the action is disabled. No
`CONSTRAINT`/`VIEW` in configurations with liveness: TLC checks liveness under a state constraint unreliably.
Liveness uses weak fairness of all non-crash actions and `◇□alive` (except Q5). In Q1 `Shutdown/Release` and
`EngineTerminalThenRaise` are disabled (their effects are Q7 and Q6): per 07 §13 NoDoubleExecution is violated through shutdown-drain.

| Config | What changes | Property | Expectation | Basis |
|---|---|---|---|---|
| Q1 | base: distinct ids, restart allowed; `Shutdown/Release` and `EngineTerminalThenRaise` disabled | NoDoubleExecution, KeySerial, BankSerial, CancelledStays, CancelledNeverClaimed, OwnedProcessing (I1), RetryBound (non-consolidation ≤ MaxRetries + crashes; webhook ≤ 5 + crashes), AllowedTransitions (07 §6), Liveness | **all hold** | 07 §13 |
| Q2 | cancellation during execution | KeySerialRunning, BankSerialRunning | **violated** (F2) | 07 §11 F2 |
| Q3 | retry backoff on the older peer | KeyFIFO (the older pending of the same key starts first) | **violated** (F3) | 07 §11 F3 |
| Q4 | two workers with a shared id | NoDoubleExecution | **violated** (F6) | 07 §11 F6 |
| Q5 | no restart of the crashed worker | Liveness | **violated** (F5) | 07 §11 F5 |
| Q6 | `EngineTerminalThenRaise` enabled | AllowedTransitions | **violated** (mechanically always: the action is nondeterministic; whether it is a finding is decided by the P4.27q reachability audit, the `reachable/unreachable` status goes into deviations, not into `expected.json`) | 07 §6 row 14 |
| Q7 | shutdown-drain, a task in the terminal phase at Release | NoDoubleExecution | **violated** (confirm in P4.27) | 07 §13 "Properties" |
| Q8 | parent + 2 children, cancel, crash before rollup, reconcile; without `GetStatusSelfHeal` and with it (Hermes polls the status, 12 §6.5) | NoStrandedParent (I9 at quiescence) | **violated** without self-heal (F11); with self-heal the TLC result is fixed in `expected.json` after the P4.27q repro | 07 §11 F11; 12 §6.5 |
| Q9 | cron: 2 processes, 1 model, 2 fires | CronNoConcurrent; CronOnePerFire | **holds**; **violated** (F7) | 07 §11 F7 |
| K1 | one task, scopes `{a}` and `{a,b}` in parallel, a shared observation | NoLostSource, ProofEqualsSources | **violated** NoLostSource; ProofEqualsSources holds | 06 §5.2 item 1 |
| K2 | as K1, `parallelism = 1` | NoLostSource | **holds** | 06 §5.3 |
| K3 | prod form: combined, several overlapping tag groups ({a}, {a,b}), `parallelism = 4` (17 §1, §3.2) | NoLostSource | **violated** (as K1) | 06 §5.2 item 1; 17 §3.2 |
| K3s | one `shared` scope (the Hermes path) | NoLostSource | **holds** | 06 §2.2 |
| K4 | two tasks of one bank through the cancel window (F2) | NoLostSource, NoDuplicateCreate | **violated** | 06 §5.2 item 2 |
| K5 | `delete_document` against consolidation | NoDeadlock, NoDanglingSource, ProofEqualsSources | **hold** | 06 §4.3; 11 §2.3, §5 |
| K5n | K5 constants (N4, found in P4.26) | NoOrphanStamp | **violated** (FC4-22) | 19 §N4 |
| K3d | K3 plus one `delete_document` (N5, found in P4.26) | NoDanglingSource | **violated** (FC4-23) | 19 §N5 |
| K6 | a variant with the fix (merge under the lock), only if the user chooses the fix (§8 Q1) | NoLostSource in K1, K3 and K4 | **holds** | 06 §5.3 |

Green: the result of each configuration (`holds` or `violates:<Property>`) **exactly** equals `tla/expected.json`;
TLC completed the search (not by timeout/memory), each configuration ≤ 30 min on 4 cores; for each `violates`
there is a trace in `out/tla/traces/`, a row in `docs/deviations.md` and a P4.27 status (Q in G4-prod, K in G4-full).
If TLC finds a violation that is not in the table, it is a **new finding**: it is recorded in
`docs/research/19-queue-findings.md`, reproduced on Python (the repro is added to P4.27q/k) and only after
that added to `expected.json` (the gate cannot "turn green" by editing expectations without a repro). For G4-prod
the status `violates-unreproduced` is allowed only with an explicit user sign-off in `tla/expected.json`
(field `signed_off`), so that a new finding does not block the shadow without a task to analyze it.

### G4.5 Replay and differential scenarios (exact)
```
# base Q/M/W set: recordings against devstub (P4.1), no keys
hsrun compare --a python --b go --profile exact-queue --mode replay --python-control 2 \
  --scenarios corpus/phase4/{queue,maintenance,webhooks} \
  --fixtures recordings/phase4/qmw --webhook-sink hswebhook
# Q13: reserved pools and priority tiers
hsrun compare … --profile exact-queue-pools --scenarios corpus/phase4/queue/Q13.yaml \
  --fixtures recordings/phase4/qmw
# C01–C15 and the "+consolidation" set: P4.3 recordings (recordings/phase4/consolidation and recordings/phase4/plus)
hsrun compare --a python --b go --profile exact-queue-consol --mode replay --python-control 2 \
  --scenarios corpus/phase4/{consolidation,plus-consolidation} \
  --fixtures recordings --webhook-sink hswebhook   # recordings/phase4/{consolidation,plus} by the scenario's corpus:
```
Mode per set: all sets are `replay`; P4.2 faults and barriers are layered over the recordings; the built-in MockLLM is not
used in G4.5. Green, per scenario:
1. `misses.jsonl` is empty;
2. Go's multiset `(endpoint, key)` per step equals Python's (including re-ask and dedup requests);
3. the `hsdump` diff is empty per the phase 2 policy (G2.4, table) plus: `observation_history` exact (`content` keys as
   a set, values exact); `async_operations` exact, but the claim order within groups of equal `created_at`
   as a set (DV4-3); `error_message` and `result_metadata.last_retry_error` exact up to the first
   `"\n\nTraceback:\n"` (DV4-1), including the library message text per the P4.4 format table (DV4-2);
   `result_metadata.document_events[*].created_at` and `progress.at` relative to T0 (the harness clock);
4. the `hswebhook` logs of Go and Python: method, path, query, body and v1/v2 signatures equal byte for byte (with a frozen
   clock); the ordered list of application headers is equal (names case-insensitive, values exact);
   the transport headers `Host`, `User-Agent`, `Accept`, `Accept-Encoding`, `Content-Length` are excluded (DV4-14); the
   `hswebhook` port is fixed by the profile;
5. normalized HTTP responses are equal (14 §8.4);
6. control: two Python runs give the same dump; a scenario unstable on Python fails the gate.

### G4.6 DB invariants (exact, empty result)
`hsrun invariants --sql harness/sql/invariants/phase4.sql` after every G4.5 step, after G4.8 and G4.9. The set:
phase 2's G2.5; I1–I9 (07 §12; I3/I4 are snapshots, sampled in the stress test); observations (06 §4.3): `proof_count =
count(DISTINCT source_memory_ids)`, no duplicate sources, sources exist, are in the same bank and are not
observations, no observations without sources (`cardinality(source_memory_ids) > 0`, 06 §11 item 3), history only for
live observations, ≤ 50 history entries per observation; `_status_log` ⊆ the allowed transitions of 07 §6. The candidate "every observation source is stamped" is `verify-first`: first on the Python dumps
of all scenarios; if Python violates it (`_fold_deleted_evidence`, 06 §4.3), it is informational, with a row in
deviations.

### G4.7 System-tests (exact, as a set)
```
HINDSIGHT_SYSTEST_SERVER_CMD="… hindsight-api serve" HINDSIGHT_SYSTEST_WORKER_CMD="… hindsight-api worker" \
  scripts/gates/systest.sh --env-patch harness/systest/env-phase4.patch \
  --list harness/systest/phase4-prod.txt --runs 3     # G4-full: phase4-full.txt
```
The environment follows prerequisite 8: `RERANKER_PROVIDER=rrf` for both sides, the Python baseline
`systest-phase4.json` is re-recorded on the same environment (DV4-15); if the user chooses to port the reranker
(§8 Q7), the environment patch is dropped and the comparison is against P0.18's `systest.json`.
- `phase4-prod.txt`: `test_20_consolidation` (6), `test_21_consolidation_failure` (6),
  `test_22_consolidation_safety_nets` (8), `test_22_observation_merge` (4), `test_23_contradiction` (3),
  `test_25_observation_lifecycle` (5), `test_25b_document_history` (1), `test_25c_consolidation_answer_per_fact` (2),
  `test_26_trigger_consolidation` (4), `test_27_observations_in_recall` (5), `test_28_consolidation_serialisation` (4),
  `test_60_async_operations` (7), `test_62_operation_failures` (4), `test_19_append_contention` (1),
  `test_100_rollout_hands_back_work` (1), `test_65_provider_outages` (6): 67 tests; plus the server variant
  `worker_retry` (`WORKER_MAX_RETRIES=2`, `WORKER_TASK_RETRY_BACKOFF_SECONDS=1`): `test_115_retried_replace…`,
  `test_116_a_blocked_retain_fails_once`, `test_65_provider_auth_rejection` (13 §1.4).
- `phase4-full.txt` adds: `test_24_observation_scopes` (10), `test_24_observation_scope_globs` (3),
  `test_29_consolidation_strategies` (11), `test_45_tag_groups` (6), `test_64_webhooks` (8),
  `test_102_observation_tree_shows_what_each_scope_learned`.
- Skip: `test_22_consolidation_triage` (decision model, D9), `test_64b` and 30–33 (phase 5).

Green: the set of tests that passed on Go **in all 3 runs** ⊇ the set of tests that passed on Python in all
3 baseline runs (`systest-phase4.json`, P4.30; see above); a test that is unstable on Python too does not gate, but its success share
on Go ≥ the share on Python; every skip is a deviations row. The runs use the hook `HINDSIGHT_SYSTEST_INVARIANTS_CMD`
(P0.18): the `always` set after every test; Go has no violations where Python has none (brief, level 6).

### G4.8 Mixed fleet stress (G4-full only; statistics + exact invariants)
```
for s in 1 2 3; do hsstress run --go-workers 3 --py-workers 1 --tasks 1000 --kills 10 --seed $s --out out/stress/mix-$s; done
for s in 1 2 3; do hsstress run --go-workers 0 --py-workers 4 --tasks 1000 --kills 10 --seed $s --out out/stress/py-$s; done
hsstress verify out/stress
```
Green for each mixed run:
1. the sampler (every 100 ms): 0 rows of I1–I5 over the whole run; I6–I9: 0 after quiescence;
2. `_status_log` ⊆ the allowed transitions;
3. quiescence ≤ 10 min after the last restart: no `processing` rows and no `pending` with `next_retry_at IS NULL OR
   ≤ now()` (parked rows with a future `next_retry_at`, webhook retries up to 18 000 s and consolidation backoff up to
   1 800 s, are allowed and counted), except rows explained by confirmed findings (F11); their number ≤
   the maximum over the control Python runs;
4. no double execution: in `_exec_log` (Go: a build with the `hsstress` tag; Python: the harness's `sitecustomize.py`,
   a wrapper of `MemoryEngine.execute_task`, harness patch RP4-1) there are no overlapping execution intervals of
   one `operation_id` on different workers;
5. per document (an exact multiset of facts across runs is impossible: the fold makeup depends on which
   appends are waiting at claim time, 07 §3.7, F3 reorders appends on retries, and MockLLM depends on the bytes of
   the folded request, 08 §7): the content of every accepted append item appears in the final document text
   exactly once; every completed retain has at least one world/experience unit; for single
   (non-append) documents the multiset `(document label, fact_type, text)` exactly equals the control run
   with the same seed;
6. no kind of violation that is absent from the control Python runs (violations in the control are findings in
   the original; they are recorded and do not fail Go).

### G4.9 Prod mode (statistical)
```
hsrun compare --a python --b go --profile prod --env HINDSIGHT_API_LLM_PROVIDER=mock --embeddings synthetic \
  --repeat 5 --scenarios corpus/phase4/consolidation --metrics out/prod4/metrics.json
```
The set must include C15 (the seed form: combined, overlapping tag groups, parallelism 4, the prod form of
17 §3.2).
The `prod` profile: consolidation parallelism 4, `WORKER_MAX_SLOTS=10`, consolidation reserve 2, real clock,
HNSW on. Replay is not used here: with parallel groups the request body depends on observations
written by neighbouring groups (06 §5.2), hence MockLLM. Green: all operations are terminal; all non-failed
facts have `consolidated_at` set; Go's number of observations is within [min, max] of five Python runs, widened by the
P0.24 tolerance (`min − 0.05` relative); the G4.6 invariants are empty.

### G4.10 Private corpus and familyclaw (MAC-ONLY)
```
hsrun compare … --scenarios corpus/private/family --fixtures recordings/private/family/phase4   # as G4.5
hsrun invariants --readonly --ssh familyclaw --sql harness/sql/invariants/phase4-prod.sql            # read only
```
`phase4-prod.sql` is the prod-safe subset of `phase4.sql`: without `_status_log` (the trigger exists only in the test
DB, 07 §12) and without checks that need harness tables. Green: G4.5 and G4.6 on the `family` copy; on the live familyclaw
DB (read-only, as in 17 §3.7), 0 rows for all invariants of the subset except self-link (17 F4, phase 0's
FC-1).

## 6. Deviations the phase expects to record

Each row appears in `docs/deviations.md` before the gate accepts it (D12).

### 6.1 Port deviations

| # | Original | Go | Reason | Pinned by |
|---|---|---|---|---|
| DV4-1 | `_mark_operation_failed` writes `msg + "\n\nTraceback:\n" + traceback` (10 §6) | the same prefix, with the string `"(traceback unavailable)"` instead of the traceback | a Python traceback cannot be reproduced (07 F9, 10 §14 item 3) | G4.5 item 3 |
| DV4-2 | `format_task_error` = `"<PythonClass>: msg"`, where `msg` is library text (openai `Error code: 500 - {…}` with the Python repr of the body, pydantic, asyncpg) | the class name and the `msg` template per the format table `testdata/errors/class_map.tsv` (P4.4); an unknown Go error → the name of the closest Python class from the table, otherwise `"Exception"`, `msg` is Go text | class names and texts are visible in the API and in `last_retry_error` (10 §5.4, 07 §4.4) | P4.4 matrix and golden `str(e)` |
| DV4-3 | claim order with equal `created_at` = Postgres plan/heap (F10) | the same SQL; the harness compares this order as a set | ties without a tie-break (07 §11 F10) | G4.5 item 3 |
| DV4-4 | croniter 7.0.0 accepts all of its syntax | a subset (§4 P4.13); expressions with `InSubset=false` → `is_valid=false` → 422 on MM creation | prod does not need all of croniter (0 MMs, 17 §3.1) | G4.2, report `cron-outside.json` |
| DV4-5 | `ipaddress` of the current interpreter | tables hard-coded per Python 3.12.3 (prod) | the version changes `is_private`/`is_reserved` (07 §9, 17 §2) | G4.2 |
| DV4-6 | `loop_watchdog`, `daemon`, `operation_runs` | not ported | no observable effect in the DB/API (07 §10) | — |
| DV4-7 | attachment sweep in the scheduler | no-op | attachments are deferred (D9) | P4.12 |
| DV4-8 | `asyncio.CancelledError` on cancelling siblings writes nothing (07 §4.3) | `context` cancellation with the same "write nothing" rule | Go's concurrency model | P4.22a tests |
| DV4-9 | pydantic messages in the consolidation re-ask | a table of pydantic 2.14.4 error forms; an unknown form → a generic text and a log line | pydantic is not ported (06 §12 R3) | P4.18 |
| DV4-10 | jitter `random.uniform` (defer, scheduler start) | an injected RNG; 0 in the exact profile | determinism (07 §14 "Design rules") | P4.4 |
| DV4-11 | `hindsight-worker` is a separate console command | a `worker` subcommand of the same binary | 07 §17 | P4.11 |
| DV4-12 | the observation tree on numpy floats | numpy summation order by hand; if the bytes do not match, a tolerance only on `round(…,9)` keys | float sums (06 §4.4) | P4.24 |
| DV4-13 | the `refresh_mental_model` type before phase 5 | known to the dispatcher, execution is the error "not implemented in phase 4" | without it the rows would be deleted as an unknown type (10 §5.2) | removed in phase 5 |
| DV4-14 | webhook delivery through aiohttp: application headers in dict order, original case, `User-Agent: Python/3.12 aiohttp/…`, `Accept: */*`, `Accept-Encoding: gzip, deflate` | `net/http`: `Host` and `User-Agent` first, the other keys sorted, names canonicalized, its own transport headers | writing our own HTTP/1.1 writer for the sake of header byte order is not worth it; receivers do not depend on the order | G4.5 item 4, P4.15 |
| DV4-15 | system-tests in their own environment: the `siliconflow` reranker, the typesafe decision model | G4.7 with `RERANKER_PROVIDER=rrf` for both sides, the Python baseline re-recorded | the reranker is phase 5 (phase 3, Q5), typesafe is D9 | G4.7, prerequisite 8 |
| DV4-16 | store backpressure (markers `fold behind`, `writes are shed`, …) from an external store | the branch is ported, but not checked end to end on pgvector: the real source of markers is the re-embed guard, and the engine classifies it as a model change first (memory_engine.py:5376–5392) | unreachable in the ported scope | G4.2 fuzz, P4.4 unit test |

### 6.2 Reference and harness patches (D5, harness only)

| # | What | Prod consequence |
|---|---|---|
| RP4-1 | the stress test harness's `sitecustomize.py` wraps `MemoryEngine.execute_task` with a write to `_exec_log` | none: only the G4.8 harness |
| RP4-3 | `system-tests` on the `env-phase4.patch` environment (`RERANKER_PROVIDER=rrf`) | none: only G4.7 (DV4-15) |
| RP4-2 | (if P4.1/P4.3 show instability) `find_unconsolidated` and the `_fetch_unconsolidated_rows` sort without an id tie-break give a different order with > `limit` facts of equal `created_at` | do **not** add `ORDER BY …, id`: `id` is a random uuid4, the order would depend on the run; instead Go inserts facts in the same order as Python (phase 2), and the heap order matches (14 §4.1 #6); a patch only if even this does not hold |

### 6.3 Fix candidates (D12: replicated by default, a list for the user)

| # | Original behavior | Where it shows | Recommendation |
|---|---|---|---|
| FC4-1 (F1) | a blocked webhook URL is retried 4 times at 60 s, contrary to the comment | P4.15 test | replicate (harmless) |
| FC4-2 (F2) | cancelling a `processing` row frees the key/bank slot while the task is still running → two writers on a document/bank | TLC Q2, K4; repro P4.27 | fix after the user's decision (§8 Q1) |
| FC4-3 (F3) | the retry backoff of the older peer lets the younger one go first (append order is broken) | TLC Q3 | replicate, document |
| FC4-4 (F4) | consolidation retries forever, a "failed" webhook on every retry | P4.4 | replicate |
| FC4-5 (F5) | no reclaim of other workers' stuck claims | TLC Q5 | replicate (on familyclaw the id is stable) |
| FC4-6 (F6) | a shared hostname id for two processes → double execution | TLC Q4 | replicate (familyclaw has one process, 07 §0) |
| FC4-7 (F7) | `refresh_cron` can run twice for one fire | TLC Q9 | replicate |
| FC4-8 (F8) | the embedded poller ignores `WORKER_MAX_RETRIES` on recovery | P4.8 | replicate (prod configuration) |
| FC4-9 (F11) | reconcile counts a cancelled child as alive → the parent stays `pending` forever; a `GET` of the operation status can "self-heal" the parent with a write (12 §6.5), and Hermes polls the status | TLC Q8 (with and without `GetStatusSelfHeal`) | fix only if the repro confirms it (07 §17); the impact on Hermes per the Q8 result with self-heal |
| FC4-10 (F12) | delivery replaces `result_metadata` entirely | P4.15 | replicate |
| FC4-11 | loss of an observation source with overlapping scopes or tag groups in combined mode (06 §5.2), reachable in prod: facts without `observation_scopes` with tag sets `builtin-memory:*`/`seed:*`, parallelism 4 (17 §3.2) | TLC K1, K3; repro P4.27k; C15 | fix in Go by merging under the lock (K6): equivalent in exact mode, removes the source loss in prod; waits for a decision (§8 Q1, Q6) |
| FC4-12 | `observation_history` reads the global flag instead of the per-bank one (06 §4.2, R6) | P4.21 | replicate |
| FC4-13 | `_upgrade_queued_refresh_to_full` is a read-modify-write without a lock (12 §6.4) | phase 5 | replicate |
| FC4-14 | the webhook signing secret sits in the `task_payload` of the `webhook_delivery` row in plain text and is returned to any reader of the bank via `GET …/operations/{id}?include_payload=true` (the deliveries API does not show it) | P4.16 corpus | replicate (there are no webhooks in prod, 17 §3.1); when webhooks are turned on, fix by masking `secret` in the response (the user's decision, README §4 q.7) |

### 6.4 Harness

| # | On the harness | Reason |
|---|---|---|
| H4-1 | the scheduler ticks only at startup; scenarios "move the clock and restart the server" | ticks on a monotonic clock are nondeterministic (14 §9) |
| H4-2 | `exact-queue{,-consol,-pools}.env`: 1 slot without a reserve (reserve and tiers only in `-pools`, 3 slots, compared as a set), `WEBHOOK_ALLOWED_HOSTS=127.0.0.1`, consolidation parallelism 1, auto-consolidation off in the base profile, 3 retries with a 60 s backoff and an explicit clock shift | determinism + retry coverage; Go does not run consolidation before P4.23 |
| H4-3 | prod-mode consolidation is compared on MockLLM, not on replay | the request body depends on parallel groups (G4.9) |
| H4-4 | the `wait_until_parked` step instead of phase 0's quiescence where rows with a future `next_retry_at` remain; `hold/release` barriers in `hsreplay` for interleavings | phase 0's quiescence is unreachable for such scenarios (14 §7.7), a real-time `delay` is nondeterministic |
| H4-5 | the base set's Q/M/W are recorded against the scripted `harness/devstub` (like P2.34b), not against OpenRouter | faults are injected only in the proxy; MockLLM does not call the proxy |

## 7. Risks and fallbacks

| # | Risk | Level | Sign | Fallback |
|---|---|---|---|---|
| R1 | Consolidation request bytes: F/O aliases, four JSON modes, `closest existing observations`, pydantic error text in the re-ask (06 §3.1, §12 R3; 09 §2.2) | high | replay misses on the C scenarios | P0.11 golden renders before the LLM layer (P4.18 before P4.20); the pydantic error table from the prod venv; an unknown error form fails the test instead of silently falling back to a generic text |
| R2 | Order ties: claiming with equal `created_at` (F10), `find_unconsolidated ORDER BY created_at` with a bulk insert of facts in one transaction, a parent's siblings without `ORDER BY` + `Counter.most_common` (10 §13 a) | high | the dump or the requests differ only in order | the same SQL and the same insertion order (phase 2); 1 slot; comparison as a set within tie groups (DV4-3); RP4-2 only if that is not enough |
| R3 | Recall dependency: consolidation reads recall (`interleave`, `recall_unified`, source facts); a miss in phase 3 gives a different observation pool | medium | differences in the prompt's `O1..Om` | track C starts only after milestone M3a (phase 3's internal recall API, §2 item 7); C scenarios with one fact and an empty pool go first, separating recall errors from consolidation errors |
| R4 | TLC state explosion (2 workers × 3 tasks × 2 crashes × cron) | medium | a configuration > 30 min | symmetry, separate configurations per property, a `ready[t]` abstraction instead of clocks; if not enough, Apalache for safety properties or reducing `Tasks` to 2 with a separate configuration per type |
| R5 | Python and Go on one DB: payload keys (`_retry_count`, `_fold_members`, defer counters), `result_metadata` shapes, `worker_id` (07 §15 HIGH RISK) | medium | G4.8 items 5–6 | `task_payload` and `result_metadata` are written by pyjson in Python key order; a test "a row written by Go is executed by a Python worker and vice versa" in P4.31 before the full stress test |
| R6 | Frozen time and ceilings: under libfaketime `next_retry_at` never arrives, wall ceilings do not fire, `statement_timeout` does not work (14 §6.2) | medium | a scenario hangs | phase 0's `advance_clock`/`advance_clock_past_retry` steps after `wait_until_parked` (H4-4); the wall timeout is checked on Go's virtual clock and in one scenario with real time (Q10, a short ceiling) |
| R7 | Time-sensitive system-tests (waiting for multiples of the poll interval, 13 §11 "low") under the faster Go worker | low | flaky on Go, stable on Python | 3 runs, the G4.7 rule for unstable tests; triage of each flaky test with a record |
| R8 | The phase 6 shadow on the prod DB would start a Go poller that begins claiming prod tasks | high (for phase 6) | — | shadow only on a DB copy or with `WORKER_ENABLED=false`; fix this in the phase 6 plan (§8 Q3) |
| R9 | Volume: porting ≈ 600 upstream tests by hand | medium | P4.10b/P4.22b take more than 2.5 and 2 days | the tasks are already split (triage + batches); the TSV statuses let tests with an observable DB effect go first; duplicate coverage is marked `covered-by` |

## 8. Questions for the user

Only those that change the work; until answered, the plan follows the defaults (in parentheses).

- **Q1. Fix candidates FC4-2 (cancellation frees the slot, F2) and FC4-11 (loss of an observation source).**
  Replicate as in Python or fix in Go? (By default we replicate, D12.) Fixing FC4-11 is equivalent in
  exact mode; in prod the race is reachable for facts without `observation_scopes` with overlapping tag groups
  (17 §3.2, K3), the Hermes path (`shared`) does not touch it. FC4-2 changes the visible behavior of cancellation (a cancelled row
  holds the slot until the task reaches a checkpoint). The answer adds K6 to TLC and ≈ 0.5 day for each.
- **Q2. Will Python and Go ever run on one DB at the same time?** If rollback is "stop Go,
  start Python" without running simultaneously, the mixed fleet stress test (P4.31, 2 days) reduces to a test of
  sequential DB handover (0.5 day). (By default we do the full stress test: the brief requires a "mixed fleet".)
- **Q3. Is the phase 6 shadow on a DB copy?** If the shadow must read the prod DB, Go must start without the poller and
  the scheduler (`WORKER_ENABLED=false`, all maintenance intervals off), and this must be checked in phase 4.
  (By default, a copy.)
- **Q4. Webhooks and `url_guard`.** There are no webhooks in prod (17 §3.1). Keep them in phase 4 (G4-full, ≈ 4.5 days) or
  move them to "later" together with transfer? (By default phase 4, G4-full: system-test 64 and phase 5's webhook MCP tools
  need them.)
- **Q5. Is the croniter subset (DV4-4)** acceptable? There are no mental models in prod; Hermes does not create them.
  (By default, the subset; full croniter compatibility is another ≈ 1.5 days.)
- **Q6. Will facts without `observation_scopes` keep coming into the prod bank** (seed, import, clients other
  than Hermes)? 38 of the 43 world units in prod are like that, with tags `builtin-memory:*`/`seed:*` (17 §3.2). If yes,
  the FC4-11 race remains a prod risk and the fix (Q1) is worth doing right away; if not, it only concerns
  historical data. (By default "yes": C15 and K3 are part of G4-prod.)
- **Q7. Reranker for the system-tests (prerequisite 8).** Move the Cohere-compatible reranker and acceptance of the typesafe config
  to phase 4 (+≈ 1 agent-day; then G4.7 is compared with the original baseline) or run G4.7 on an environment with
  `RERANKER_PROVIDER=rrf` (DV4-15)? (By default, the modified environment.)

## 9. Starter prompt for an autonomous session of this phase

```
You are continuing the Hindsight 1.3.0 port to Go in the repository github.com/nkopylov/hindsight-go-port.
Work from docs/plan/phase-4-queue-consolidation.md. Read §1–§5 in full, then docs/research/07, 06 §2–§5,
10 §5–§7, 16 §2, §5–§6, 17. Start with P4.0 and P4.2, then follow the dependencies; tracks Q, S, W, M can run
in parallel on the base profile exact-queue (auto-consolidation off), their "+consolidation" set after P4.23;
track C from P4.20 only after phase 3 is closed (or its internal recall API is).
Rules: write the TLA+ model from the Python code, every action references file:line; do not change the expectations in tla/expected.json
without a Python repro. All SQL line for line with Python (golden). Clock and RNG only through injection.
Sorts are stable. A gate accepts any mismatch only after a row in docs/deviations.md.
Replicate fix candidates as in Python until the user decides otherwise (§8 Q1).
The phase is closed when scripts/gates/phase4.sh --full is green in two runs in a row. At the end: a report (gates G4.1–G4.10,
TLC and repro results, token spend on recording) and stop.
```

## Appendix A. Decisions to revisit

1. **D10: two gate stages.** Phase 4 adds only consolidation, the queue and retention/reconcile to the prod path; G4-prod
   (≈ 46 agent-days) is enough for the phase 6 shadow to start before webhooks, cron and the stress test. I propose fixing this in the
   overall plan: the shadow is opened by G2-prod + G3 + G4-prod + G5-prod, and G4-full can run in parallel with the shadow.
   *Adopted in the README (overall plan):* the shadow is opened by G2-prod + M3a + G4-prod + milestone 5A (phase-6 §2); G4-full, M3b and
   5B/5C run in parallel with the shadow.
2. **D12 for FC4-11 (source loss).** I recommend fixing it right away: in exact mode the snapshot equals the row under
   the lock, so the replay gate does not change, and in prod the branch is reachable for facts without `observation_scopes` with
   overlapping tag groups at parallelism 4 (17 §3.2; K3). Replicating the original here only preserves
   a data error, and on the prod data shape at that. The decision is the user's (Q1, Q6).
3. **D5 "id tie-break on LIMIT queries"** does not fit `find_unconsolidated` and the queue claim: `id` there is
   a random uuid4 (14 §3), a tie-break on it would make the order depend on the run, while the heap order with
   the same insertion sequence is stable (14 §4.1 #6). For these queries, no patch (RP4-2).
4. **D11: TLC in the cloud.** Java 17+ and `tla2tools.jar` are needed; if the sandbox cannot download them, the jar
   is committed to `tools/tla/` (the MIT license of the TLA+ tools allows this); check the repository policy on
   binary files.
5. **Porting upstream tests as a gate.** 07 §15 item 3 proposes porting all test files of the area; that is ≈ 600
   functions (13 §7, "By subsystem": 475 + 474 for queue/consolidation, with overlaps). I propose gating the skip share
   (G4.3), not 100% porting: many tests check asyncio internals with no DB effect.
6. **The source document's estimate (1 week)** is about 4 times too low by volume (§3.1). If the calendar matters more than completeness,
   the first candidates to move to "later" are webhooks (Q4) and the observation tree (−6 agent-days).

## Review: accepted and rejected findings

Numbers RV-1…RV-17 are the order of the findings of the adversarial review (2026-12-03). Each was checked against the notes and the code
in `reference/`.

| # | Finding | Decision | Reason (one line) |
|---|---|---|---|
| RV-1 | `exact-queue.env`: consolidation reserve 2 with one slot, no `WEBHOOK_ALLOWED_HOSTS` | **partly accepted** | The startup blocker was not confirmed: the profile inherits phase 0's `exact.env`, which already sets `WORKER_CONSOLIDATION_RESERVED_SLOTS=0` (no phase 0 edit needed). Accepted: repeating both variables explicitly, `WEBHOOK_ALLOWED_HOSTS`, the `-pools` profile and the startup probe in P4.1. |
| RV-2 | auto-consolidation in the profile breaks Q/M/W on Go before P4.23 | accepted | Go neither enqueues nor runs consolidation before P4.23 (P4.23 turns on post-retain enqueueing); a base profile with auto-consolidation off, the "+consolidation" set after P4.23, estimates recomputed. |
| RV-3 | `--mode mock` gives no LLM faults; P4.1 without P4.2; Q/M/W without fixtures in G4.5 | accepted | MockLLM is in process and does not call the proxy; Q/M/W are recorded against the scripted devstub (like P2.34b), P4.1 depends on P4.2, G4.5 has an explicit mode and fixtures for each set. |
| RV-4 | the proxy does not reproduce store backpressure and append conflict | accepted | memory_engine.py:5376–5392 and orchestrator.py:2114/3042 confirm it; `hold/release` barriers added, backpressure gets a fuzz and a unit test (DV4-16). |
| RV-5 | prod consolidates not only in one `shared` scope | accepted | 17 §3.2: a scope on 5 of 43 world units, facts with tags `builtin-memory:*`/`seed:*`; added C15, K3 (prod form) and K3s, fixed §1, Q1, A.2, question Q6. |
| RV-6 | byte-exact webhook headers are unreachable on `net/http` | accepted | `net/http` sorts and canonicalizes headers; the gate compares application headers in order, transport headers are excluded (DV4-14), the `hswebhook` port is fixed. |
| RV-7 | TLC expectations for Q1/Q6, liveness under `CONSTRAINT`, the cfg list | accepted | Bounded failure counters inside the spec, Q1 without Shutdown/EngineTerminalThenRaise, Q6 "violated" with a reachability audit, cfg Q1–Q9. |
| RV-8 | G4.8 items 3 and 5 cannot be met | accepted | The fold makeup and retries on the real clock make an exact multiset and "all rows terminal" unreachable; replaced with per-document properties and quiescence without claimable rows. |
| RV-9 | phase 0's quiescence forbids moving the clock with parked rows; the step name | accepted | 14 §7.7 and P0.8 confirm it; added `wait_until_parked`, phase 0 step names (`advance_clock`, `advance_clock_past_retry`). |
| RV-10 | the system-tests environment requires the siliconflow reranker and typesafe | accepted | 13 §1.2 and phase 3's Q5 confirm it; prerequisite 8, DV4-15, RP4-3, question Q7. |
| RV-11 | M03 cannot be created through the MM routes; a fixed `outside_subset.txt` is not mechanical | accepted | http.py:6556–6569 enqueues a refresh at once; M03 is seeded by SQL, the cron gate uses the shared `InSubset` predicate. |
| RV-12 | the P4.20/P4.21 checks require P4.22/P4.23 and P4.3 | accepted | Added an in-process batch driver (Python + Go) on DB snapshots, P4.20 depends on P4.3 and P4.19, end-to-end replay is in P4.29. |
| RV-13 | `error_message` contains library text, not only the class name | accepted | 07 §4.4 and 10 §5.4: `str(e)` and `last_retry_error` are compared exactly; a message format table with `pyfmt.Repr` (P4.4, DV4-2). |
| RV-14 | G4-prod without the P4.27 repros and without `phase4.sh --prod` | accepted | P4.27 split into P4.27q (in G4-prod) and P4.27k; `--prod` with an explicit target list; `violates-unreproduced` only with the user's sign-off. |
| RV-15 | gaps: the stats cache, "no observations without sources", `memory_defense.triggered`, status self-heal, `_status_log` on familyclaw | accepted | Cache invalidation and a test with TTL>0 in P4.22a, an invariant in G4.6, the event in P4.15/W, `GetStatusSelfHeal` in Q8, `phase4-prod.sql` for G4.10. |
| RV-16 | P4.10 and P4.22 do not fit in one session | accepted | Split into P4.10a/b and P4.22a/b (+3 agent-days; +0 on the critical path, since P4.22b runs in parallel). |
| RV-17 | re-ask does not see invalid JSON; a fuzz over "random invalid answers" | accepted | 06 §3.1: JSONDecodeError → fail fast; the fuzz is narrowed to valid JSON that violates the schema, with a check of lax coercions; `json_invalid` removed. |

Result: 16 accepted, 1 partly accepted (the blocker part of RV-1 rejected), 0 fully rejected. Estimate after review:
≈ 59 agent-days (was 52), critical path ≈ 19 agent-days (was 17), with three sessions ≈ 20–21 working days;
G4-prod ≈ 46 agent-days; Go ≈ 9 400 lines of production code, ≈ 5 800 of tests, ≈ 800 of TLA+, ≈ 2 000 of harness tools.
