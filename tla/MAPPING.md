# QueueTLA ↔ Hindsight 1.3.0 code

Reference: `reference/hindsight-api-slim/hindsight_api` @ 47831d5 (v1.3.0). Paths are relative to `hindsight_api/`.
ME = `engine/memory_engine.py`, PO = `worker/poller.py`, OPS = `engine/db/ops_postgresql.py`.
One TLA+ step = one SQL statement or one transaction of the original.

## Actions

| Action | Code | Notes |
|---|---|---|
| `Submit(t)` | ME:23830-24092 `_submit_async_operation` (bank row `FOR NO KEY UPDATE` 23924-23931, `dedupe_by_bank` 23933-24012, INSERT 24066-24080); batch parent + children ME:24333-24470 | unscoped consolidation dedupes onto an unscoped pending one (`dd`, no row); tasks are submitted in rank order |
| `ClaimBegin(w)` | OPS:1976-2049 `claim_tasks` (consolidation 1646-1851, reserved 1853-1879, shared pool 1881-1974); predicates `engine/db/ops.py:91-155` (key), `:157-255` (bank); fold PO:844-940, OPS:2070-2097 | locks rows (`FOR UPDATE SKIP LOCKED`); locked rows stay `pending` for every other predicate |
| `ClaimCommit(w)` | OPS:2051-2068 `mark_operations_processing`; PO:775-841; executors PO:1206-1237 | one executor per primary; `doubleExec` records a claim of a row that already has a live executor |
| `PreCheck(w,t)` | ME:5241-5256 | cancelled or missing → skip, return normally; the poller then runs its completion write (PO:1487-1491) |
| `Checkpoint(w,t)` | ME:5850-5870 `_check_op_alive` | a cancelled row stops the job; it returns normally |
| `BodyOK` | ME:5322-5346; ME:5960-6040 (UPDATE 6017-6025); ME:6157-6275 (UPDATE 6196-6198) | guard `NOT IN (completed, failed, cancelled)`, rollup in the same transaction; a refresh stamps `last_refreshed_at` |
| `EngineTerminalThenRaise` | (A) ME:4806-4836 `file_convert_retain` commits `completed`, ME:4841 `submit_task` raises → ME:5402-5410 `_mark_operation_failed`; (B) wall ceiling PO:1271-1294 expires after the engine's completion commit (ME:6017-6025) → PO:1367-1378 `_mark_all_failed` (PO:1001-1009, guard `<> 'cancelled'`) | engine terminal write, then an exception reaches the poller. The audit (P4.27q, `tools/repro/q6_ettr_audit.py`) finds C→F reachable on both paths; the model's C→P (retry) edge has no code path: `RetryTaskAt`/`DeferOperation` are raised only before any engine terminal write |
| `BodyDefer` | ME:5348-5359, 5376-5380 (`DeferOperation`); PO:1424-1474 (429, append conflict) | uncapped in Python; bounded by `MaxTransientFailures` |
| `BodyTransientConsol` | ME:5431-5479; `_find_other_pending_consolidation` ME:23741-23770; `_mark_operation_superseded` ME:23811-23828 | superseded → `cancelled`; else `RetryTaskAt` with uncapped backoff, bounded by `MaxTransientFailures` |
| `BodyTransientOther` | ME:5481-5497; webhook ME:5825-5837 | `RetryTaskAt` while `_retry_count` (claim time) is under the limit, else failed |
| `BodyNonRetryable` | ME:5411-5430 → ME:5917-5958 `_mark_operation_failed` | guard `<> 'cancelled'`, rollup in the same transaction |
| `BodyPollerFail` | PO:1367-1378 (wall ceiling), PO:1399-1423 (backpressure cap), PO:1477-1486 | |
| `FinishWrite(w,t)` | PO:955-971 `_mark_all_*`; PO:973-987 `_mark_completed`; PO:989-1015 `_mark_failed`; PO:1122-1149 `_schedule_retry`; PO:1172-1204 `_defer_operation` | one step over the whole fold group |
| `ParentRollup` (inside the writes above, `RollupSet`) | PO:1017-1120; ME:6276+ | cancelled child counts as done, cancelled parent is skipped |
| `Cancel(t)` | ME:23079-23162 (UPDATE 23136-23140) | rollup is a separate transaction (23151-23155): `CancelRollup` / `CancelRollupLost` |
| `RetryOp(t)` | ME:23164-23300 (row 23194-23220; parent: children 23244-23265, revive 23266-23291) | |
| `Decommission(i)` | `admin/cli.py:1599-1623`, `:1659-1682` | operator precondition: no live process has that id; not fair |
| `Crash(w)` | — | executors gone, open claim transaction rolled back |
| `Restart(w)` | PO:1966-1993 `run` | `started_at = now()`; recovery runs beside claiming |
| `RecoverOwn(w)` | PO:1580-1664, PO:1666-1718 | `claimed_at < started_at` is modelled by a `stale` flag: `Restart` marks the worker's processing rows, a claim clears it |
| `Reconcile(w)` | PO:1837-1964; discovery OPS:133-162; recheck PO:1909 | only completed/failed children count as finished (F11) |
| `Shutdown(w)` | PO:2074-2085; SIGTERM hook `api/http.py:4423` | stop claiming |
| `DrainEnd(w)` | PO:2100-2146 (cancel 2127-2132, wait `_CANCEL_DRAIN_TIMEOUT` 2134-2140) | pre/body executors are cancelled and write nothing; an executor in its terminal write may outlive the 5 s wait. Kept as an over-approximation: the code's comment (PO:2134-2138) wants such an executor to finish its write, but `_write_terminal` (PO:1525-1555) is not shielded, so the cancel stops it, and P4.27q could not reproduce Q7 (`tools/repro/q7_shutdown_drain.py`, not-reproducible). Q7's `violates` is therefore the model's, not a finding (FC4-15 needs no fix); the edge stays so that an executor that does outlive the wait (a blocking call, a slow `except BaseException` cleanup) is still covered |
| `Release(w)` | PO:1720-1755 | own processing rows, no cutoff |
| `Exit(w)` | — | process gone after release |
| `Tick(t)` | — | `next_retry_at <= NOW()` becomes true |
| `GetStatusRead/Write(p)` | ME:22968-23022 | two statements; only completed/failed children count; the UPDATE has no status guard |
| `Fire` | — | a `refresh_cron` boundary passes |
| `Discover(p)` | `engine/maintenance.py:664-709`; routine `mental_models_with_cron()` (alembic `f4d1c2b3a5e6`) | due = a fire after `last_refreshed_at`, no pending/processing refresh |
| `StaleCheck(p)` | `engine/maintenance.py:750-764` | re-read; "stale" = a fire after the last refresh |
| `SubmitRefresh(p)` | `engine/maintenance.py:771-778` → ME:25019-25147 | `dedupe_in_flight_payload_key` with processing, under the bank row lock |

## Abstractions

- One bank. Task attributes (type, key, parent, scoped) per `Shape`; rank = index = `(created_at, operation_id)`.
- `ready[t]` stands for `next_retry_at <= NOW()`; no clock. The claim reads committed state at one instant.
- Slots: `Slots` per worker for every type; no reserved pools and no consolidation priority tiers. The batch is any
  subset of claimable rows within the free slots (the original takes the oldest first; nothing checked depends on it).
- Fold: an executor's group is the primary plus a prefix of the eligible same-key appends (`plan_retain_fold`
  conditions are nondeterministic). Terminal writes over the group are one step (the original loops, one transaction per row).
- `owner`/`stale` are kept only on processing rows; no other writer reads them on other rows.
- `_write_terminal` retries always succeed; the self-SIGTERM path is not modelled.
- Batch-API recovery (`_recover_batch_operations`, rows with `batch_id`), `graph_maintenance`,
  `vector_index_maintenance`, row deletion (prune, unknown type, bank delete) are not modelled.
- Webhook: `WebhookMax` = 3 in the model with the original rule (retry while `retry_count < MAX_ATTEMPTS - 1`, else fail).
- Refresh: one model, `_defer_refresh_within_min_interval` not modelled; staleness = a fire after the last refresh.
- Unbounded loops are bounded inside the spec (`MaxTransientFailures`, `MaxCancels`, `MaxRetryOps`, `MaxCrashes`,
  `MaxDecommissions`); no `CONSTRAINT`/`VIEW`. Shutdown counts against `MaxCrashes`.
- `History`: observer variables `broken` (KeySerial/BankSerial) and `doubleExec` (NoDoubleExecution) are
  recorded only when TRUE; no guard reads them.
- Fairness: weak fairness on claim, pre-check, body end, terminal writes, recovery, reconcile, drain/release/exit,
  restart, tick, submit, cancel rollup, GET self-heal, cron; none on crash, cancel, retry-op, decommission,
  lost rollup, ETTR, shutdown.

## Checked before modelling (12 §6.4)

`dedupe_in_flight_payload_key` does take the bank row lock: `serialize = dedupe_by_bank or
dedupe_in_flight_payload_key is not None` (ME:23924) and `FOR NO KEY UPDATE` is added when `serialize`
(ME:23925-23928). Two concurrent refresh submits for one model are serialized; `SubmitRefresh` is atomic.

## Configurations

Plan defaults (phase-4 plan §5 G4.4) unless the row says otherwise: 2 workers, 2 slots each, `MaxRetries` 3,
`MaxCrashes` 2, `MaxTransientFailures` 2, `MaxCancels` 1, `MaxRetryOps` 1; `Shutdown/Release` and
`EngineTerminalThenRaise` off in Q1*.

| Cfg | Model | Checked |
|---|---|---|
| Q1, Q1c, Q1w, Q1x | retain pair `<<Rk,Rk>>` (one document key) / consolidation pair `<<Cs,Cs>>` (one bank) / webhook pair `<<Wh,Wh>>` / `<<Rk,Cs>>`; worker symmetry | safety (`TypeOK`, `NoDoubleExecution`, `KeySerial`, `BankSerial`, `OwnedProcessing`, `RetryBound`, `CancelledStays`, `CancelledNeverClaimed`, `AllowedTransitions`) |
| Q1n, Q1cn | Q1, Q1c without cancel and retry-op | as Q1 minus the cancel properties; separates N2/N3 from N1 |
| Q1L, Q1cL, Q1wL, Q1xL | Q1, Q1c, Q1w, Q1x on `FastSpec`, without symmetry, `History = FALSE`, `lncheck: final` | `Liveness` |
| Q1Lg, Q1cLg, Q1wLg, Q1xLg | the constants of Q1L, Q1cL, Q1wL, Q1xL on `Spec`; worker symmetry | the `FastSpec` obligations (`FairGuards`, `DroppedDisabled`, `DoneAtQuiescence`, `StepVarsCover`, `FairSteps`) |
| Q2…Q9 | phase-4 plan §4 P4.25 (2 slots per worker) | the expected counterexamples |

R4 mitigations used: `Tasks` = 2 with a configuration per type (plus one mixed pair), worker symmetry for safety,
a separate configuration per property group (safety / liveness), `ready[t]` instead of clocks. The plan's
three-task Q1 passed 150M distinct states in 28 min on 4 cores. TLC does not support symmetry for liveness, so the
liveness configurations run without it; `History = FALSE` drops the observer variables `broken`/`doubleExec`, which
no action reads (the liveness verdict is unchanged, the state count shrinks).
The liveness configurations run with TLC's `-lncheck final` (one temporal check on the full graph instead of
periodic ones) and on `FastSpec` (below), which brings Q1L (43.4M distinct states) from 44–51 min down to
22 min on 4 workers (DV4-22).

### FastSpec

TLC turns `WF_vars(A)` into the edge check `~ENABLED <<A>>_vars \/ <<A>>_vars` and evaluates `ENABLED` (a search
through `A`) on every edge, for each fair action instance (39 in Q1L): with `Spec`, that took about 35 of Q1L's
46 min.
`FastSpec` has the same `Init` and `Next`; each fairness conjunct is `[]<><<~EnA \/ StepA>>_stepVars`, where `EnA`
is a state predicate and `StepA` a cheap step predicate. It checks `Liveness` exactly as `Spec` does when, on
the reachable states, these hold (each one is checked by the `g` configuration with the same constants):

- `FairGuards`: `EnA = ENABLED <<A>>_vars` for every fair action.
- `FairSteps`: on every step where `EnA` holds, `A <=> StepA` (actions without a `Step` predicate keep `A`).
- `StepVarsCover`: every step that changes `vars` changes `stepVars`, so `<<B>>_stepVars = <<B>>_vars` on steps.
- `DroppedDisabled`: the fair actions that get no conjunct (shutdown, cancel rollup without parents, GET
  self-heal, cron fires, by the constants) are never enabled, so their `WF` is true on every behaviour.
- `DoneAtQuiescence`: in a state where no fair action is enabled, every task is done.

Why: `WF_vars(A) = []<>(~ENABLED <<A>>_vars \/ <<A>>_vars)`. On a behaviour with infinitely many non-stuttering
steps, a state where `A` is disabled is left by a non-stuttering step from that state, so with the first three
obligations the two conjuncts agree. They differ only on a behaviour that ends stuttering forever in a state
`s`: `FastSpec` rejects it, `Spec` accepts it as fair exactly when no fair action is enabled in `s`, and then it
violates `Liveness` exactly when some task in `s` is not done, which `DoneAtQuiescence` rules out.
Negative controls on a reduced Q1L (1 slot, `MaxCrashes` 1, `MaxTransientFailures` 1): with `EnableRestart =
FALSE`, `Spec` violates `Liveness` by stuttering, `FastSpec` alone holds and the `g` check violates
`DoneAtQuiescence`; with `StepPreCheck` loosened to `ph' # "idle"`, the `g` check violates `FairSteps`.
`KeySerial`/`BankSerial` are checked at claim commit: `broken` records a commit that takes a row while a peer of
another claim is `processing` (fold members share one claim, so the state-only form needs claim identity).

# ConsolidationTLA ↔ Hindsight 1.3.0 code

Same reference. CON = `engine/consolidation/consolidator.py`, PGC = `engine/memories/pg/consolidation.py`,
PGW = `engine/memories/pg/writes.py`, PGD = `engine/memories/pg/documents.py`, ME = `engine/memory_engine.py`.
One step = one row or document lock, or one transaction's commit (its data changes become visible together).

## Actions

| Action | Code | Notes |
|---|---|---|
| `Fetch(j)` | CON:2010-2030 → CON:1691 `_fetch_unconsolidated_rows`, PGR `find_unconsolidated` (`engine/memories/pg/reads.py:366`) | pending, live facts among the job's candidates; `updated_at` as read (`fver`); a later job starts only when every earlier one is finished or cancelled (bank predicate `engine/db/ops.py:157-255`; F2) |
| `Cancel(j)` | ME:23079-23162 | the run continues to its next `_check_op_alive`; the next job may claim the bank (QueueTLA Q2b) |
| `Start(r)` | CON:2387-2441 | groups in first-seen order (CON:2040-2062); parallel dispatch only with parallelism > 1 and more than one group (CON:2410); serial groups stop after a cancelled one (CON:2433-2441) |
| `SemAcquire(r)`, `Acquire` on `<<"scope", r>>`, `ScopesHeld(r)` | CON:2408-2428 `Semaphore(parallelism)`, per-scope `asyncio.Lock` in `_scope_sort_key` order | scope locks per job (the dict lives in one fetch iteration); write scopes CON:583 `_resolve_write_scopes` |
| `Next_(r)` | CON:2395-2406 `_process_tag_group` | batches of a group serial; scope locks and semaphore released at the end |
| `Read(r)` | CON:2717-2808, CON:3730 `_find_related_observations`; recall tags CON:334 | snapshot of the pool observations' `source_fact_ids`; pool = `tags @> scope` (`all_strict`), or every observation for the empty scope (`any`) |
| `LLM(r)` | CON:3957-4188 (answer); PGC:66-109 `lock_consolidation_write_set` (lock set read unlocked); `engine/bank_life.py:71` `assert_job_bank_alive` (FOR KEY SHARE, `bank_life.py:39`) | the answer is one update of a pool observation or one create; lock queue: documents FOR SHARE in id order, memories FOR NO KEY UPDATE in id order, the bank row FOR KEY SHARE |
| `Write(r)` | CON:3127-3264; CON:730 `_sources_changed_since_read`; CON:3420-3500 `_apply_update_action`; CON:4191-4240 `_apply_create_observation`; PGC:269 `rewrite_observation`, PGC:320 `insert_observation`; CON:3254-3262 `mark_consolidated` | one transaction under the write set: an edited batch fact drops the whole response (stamps included); update: the fact must be live and the observation must exist, sources = snapshot ∪ fact (CON:3484-3485), `proof_count` = their number; create: the fact must be live; every live batch fact is stamped, whether or not its action wrote |
| `Check(r)` | CON:2275-2278 `_check_op_alive` | after each LLM batch |
| `DelStart`, `DelSweep1`, `DelSweep2`, `DelReady`, `DelCommit` | ME:11783-11972 `delete_document`: bank row FOR NO KEY UPDATE (ME:11842-11845), `lock_document_row` FOR UPDATE (ME:11852, `pg/retain.py:139`), sweep #1 (ME:11864-11865), cascade (ME:11878), sweep #2 (ME:11906-11907); sweep PGW:243-355 | a sweep reads the observations citing the facts, locks facts, observations and co-sources in id order FOR NO KEY UPDATE (PGW:308-315), deletes those observations (PGW:319-331) and requeues the surviving co-sources (PGW:341-349); sweep #2 reads with the transaction's own writes |
| `EdStart`, `EdSweep`, `EdReady`, `EdCommit` | ME:11974-12192 `update_document` → PGD:433-560 `retag_document_memories`; PGD:345-356 `current_document_tags` FOR NO KEY UPDATE | a retag that moves the last fact's scopes: sweep with the moved unit, `updated_at = now()` (PGD:518-523), `consolidated_at = NULL` on the moved unit (PGD:548-560) |

## Abstractions

- One bank; one fact per LLM batch and per document; row and document ids are fixed integers (facts `1..NF`,
  observations after them), so every "ORDER BY id" is one fixed order.
- The LLM answers one action per batch fact: update one observation of the batch's pool or create one. Skips,
  deletes, merges, the semantic dedup folds and triage are not modelled; re-asks and bisection do not change
  what is written.
- Row-lock waits have no queue (a request waits only while a holder's mode conflicts); PostgreSQL's tuple-lock
  queue would make a later `FOR SHARE` wait behind a queued writer, which adds waits but no cycle here.
  A lock on a row or document that a committed transaction deleted is skipped (the `SELECT … FOR …` returns
  only live rows).
- The prepare-phase liveness preflight (`_live_source_ids`) is folded into the checks inside the write
  transaction: both drop the action and keep the stamps.
- One fetch per job (no second round); observation history, tags beyond the scope, temporal fields and the
  `pending_refresh_tags` bookkeeping are not modelled.

## Properties

| Property | Meaning |
|---|---|
| `NoLostSource` | a live fact stamped consolidated is a source of every live observation that a committed write attached it to (06 §5.3) |
| `ProofEqualsSources` | `proof_count` = number of sources of every live observation (06 §4.3) |
| `NoDanglingSource` | no live observation cites a deleted fact (06 §4.3) |
| `NoDuplicateCreate` | no fact seeds two live observations of one scope (06 §5.2 item 2) |
| `NoDeadlock` | no cycle in the waits-for graph over row and document locks, scope mutexes and the job semaphore (TLC runs with `-deadlock`, so a stuck state is not reported by itself) |
| `NoOrphanStamp` | a live stamped fact is a source of some live observation (19 §N4) |

## Configurations

| Cfg | Model | Checked |
|---|---|---|
| K1 | `scopes2`: one job, groups `{a}` (fact 2) and `{a,b}` (fact 3), observation 1 tagged `{a,b}` in both pools; parallelism 2 | `NoLostSource` violates; `TypeOK`, `ProofEqualsSources`, `NoDeadlock` hold |
| K2 | K1 with parallelism 1 (serial groups) | all hold |
| K3 | `tags3`: combined mode, groups `{a}`, `{a,b}`, `{b}`, observation 1 tagged `{a,b}`; parallelism 4 (the prod seed form, 17 §3.2) | `NoLostSource` violates; the rest hold |
| K3d | K3 with one `delete_document` | `NoDanglingSource` violates (N5) |
| K3s | `shared`: one scope `{}`, one group, two serial batches (the Hermes path, 06 §2.2) | all hold |
| K4 | `jobs2`: two jobs of the shared scope over facts 2 and 3; the first may be cancelled once, the second claims the bank after the cancel (F2); parallelism 1 | `NoLostSource`, `NoDuplicateCreate` violate; the rest hold |
| K5 | `delete`: one job over fact 2, `delete_document` of document 1 or 2, a retag of fact 2 | `NoDeadlock`, `NoDanglingSource`, `ProofEqualsSources`, `NoLostSource`, `TypeOK` hold |
| K5n | K5 constants | `NoOrphanStamp` violates (N4); `TypeOK` holds |
