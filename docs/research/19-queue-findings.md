# 19 — Queue findings: TLC traces and Python repros

TLC results of `tla/QueueTLA.tla` (P4.25) and their Python repros (P4.27q); `tla/ConsolidationTLA.tla` (P4.26) and its repros (P4.27k) at the end. Configurations: `tla/cfg/*.cfg`.
Expected verdicts: `tla/expected.json`. Code map and abstractions: `tla/MAPPING.md`. Traces:
`tools/tla/run.sh --cfg <cfg>` writes `out/tla/traces/<cfg>-<property>.txt`.
Paths below are relative to `reference/hindsight-api-slim/hindsight_api/` (ME = `engine/memory_engine.py`,
PO = `worker/poller.py`).

Repro status column: filled by P4.27q (`confirmed | not-reproducible`; the Q6 audit: `reachable | unreachable`). Run: `python -I tools/repro/run_all.py --json out/repro.json --only queue`; details in §P4.27q repros below.

## Expected counterexamples (07 §11, phase-4 plan §5 G4.4)

| Finding | Config.Property | Trace (actions) | Repro |
|---|---|---|---|
| F2 cancel frees the key/bank slot while the task runs | Q2.KeySerialRunning, Q2b.BankSerialRunning | Submit, Submit, ClaimBegin, ClaimCommit, Cancel, ClaimBegin, ClaimCommit | **confirmed** `f2_cancel_frees_slot.py` |
| F3 a retry-blocked older append lets a newer one run first | Q3.KeyFIFO | Submit ×2, claim t1, BodyDefer, FinishWrite (t1 pending, not ready), claim t2 | **confirmed** `f3_retry_lets_newer_first.py` |
| F5 no reclaim of a dead worker's rows | Q5.Liveness | claim, Crash, stuttering (row stays `processing`) | **confirmed** `f5_no_reclaim.py` |
| F6 two processes, one worker id | Q4.NoDoubleExecution | Crash w2, claim by w1, Restart w2, RecoverOwn w2 (resets w1's live row), claim again | **confirmed** `f6_shared_worker_id.py` |
| §6 row 14 engine terminal, then raise | Q6.AllowedTransitions | claim, EngineTerminalThenRaise (C), FinishWrite retry (C→P) | **reachable** (C→F) `q6_ettr_audit.py` |
| shutdown drain | Q7.NoDoubleExecution | claim, Shutdown, body ends with a retry write pending, DrainEnd keeps the executor, Release (R→P), second claim | **not-reproducible** `q7_shutdown_drain.py` |
| F11 cancelled child strands the parent | Q8.NoStrandedParent, Q8h.NoStrandedParent | child 1 fails, child 2 cancelled, cancel rollup lost: children {failed, cancelled}, parent `pending` forever; reconcile (PO:1909) and the GET self-heal (ME:23003) both count only completed/failed children | **confirmed** (Q8 and Q8h) `f11_stranded_parent.py` |
| F7 two refreshes for one cron fire | Q9.CronOnePerFire | Fire, Discover p1, Discover p2, StaleCheck p1, SubmitRefresh p1, refresh runs, StaleCheck p2 (before completion), refresh completes, SubmitRefresh p2 (nothing in flight) | **confirmed** `f7_cron_double_refresh.py` |

## New findings (not in 07 §11)

### N1 — cancel + retry of a running operation runs it twice, or loses the retry

Cancel flips `processing` to `cancelled` (ME:23136-23140) while the executor keeps running until its next
checkpoint (ME:5850-5870). `retry_operation` then turns the row back into `pending` (ME:23194-23220: `status IN
('failed','cancelled')`, no check for a live executor). From there:

- another claim runs it while the first executor still runs: two executions of one operation
  (Q1.NoDoubleExecution), and for a keyed/bank-serialized type two `processing` rows of one key or bank
  (Q1.KeySerial, Q1c.BankSerial; Q1w and Q1x show the same for webhook and mixed pairs);
- or the first executor finishes first: its engine completion (ME:6021-6024, guard `NOT IN
  ('completed','failed','cancelled')`) marks the re-queued `pending` row `completed`, so the requested retry never
  runs (P→C, Q1.AllowedTransitions); the pre-check (ME:5241-5256) reads `pending`, not `cancelled`, and lets it
  through;
- with both executors alive, each decides retry-or-fail on its own claim-time `retry_count` and the poller's
  `_schedule_retry` adds one in SQL (PO:1122-1149), so the count passes the retry limit (Q1.RetryBound, trace:
  Submit, claim, Cancel, RetryOp, transient error of the old run, claim of the re-queued row, then alternating
  transient errors of both runs until `retry_count` = `worker_max_retries` + 1).

Trigger: an operator (or client) cancels and retries one operation before its executor reaches a checkpoint.
Hermes does neither; the HTTP routes exist (P1.23). Fix candidate FC4-17. Repro: **confirmed**, `tools/repro/n1_cancel_retry_running.py`.

### N2 — two claim transactions can put two rows of one key or bank into `processing`

The serialization predicates (`engine/db/ops.py:91-255`) block a candidate on a `processing` peer or on an older
claimable `pending` peer. Under READ COMMITTED a claim transaction A that has locked a younger peer still shows
it as `pending`. If the older peer becomes claimable before A commits (its `next_retry_at` passes, or a retry
re-queues it), claim B evaluates the older one: the younger, locked peer is `pending` and younger, so it does not
block, and B takes the older row. Both commit: two `processing` rows for one document key or one bank
(Q1n.KeySerial with no operator action: older append deferred, A locks the younger, Tick, B claims the older;
Q1cn.BankSerial is the same with two consolidations of one bank, the older one deferred).

Trigger: two claiming processes on one database and a retry/defer of the older peer ending inside the other
process's claim transaction (milliseconds). One process with one poll loop never claims concurrently (PO:2003-2072).
**Production relevance:** the hybrid deployment (D14, DF-DV-31) runs a Python and a Go worker on one queue, and
both claim `retain`; once consolidation is claimable in Go, the bank-serialization arm (two consolidations of one
bank) has the same window. Go replicates the SQL (D12), so the window is the original's. Fix candidate FC4-18. Repro: **confirmed**, `tools/repro/n2_claim_race.py`.

### N3 — a folded append's retry count follows its primary's decision

A transient error of a folded retain execution re-queues the whole group: `_schedule_retry_all` (PO:969-971) runs
`_schedule_retry` (PO:1122-1149, `retry_count = retry_count + 1`) for every member. The retry-or-fail decision
(ME:5481-5491) reads only the primary's `retry_count` from the claim. A member that is folded under primaries with
low counts gains a count above `worker_max_retries` and more attempts than `worker_max_retries + 1`; when it is
primary itself it fails on its first transient error (Q1n.RetryBound, no cancel or retry, 27 states: Submit ×2;
claim of t1 with t2 folded, transient error, both re-queued with count 1; while t1 waits out its `next_retry_at`
t2 is claimed alone twice (F3) and fails transiently, count 3; t1 is claimed with t2 folded, its count 1 decides
retry, and t2's `retry_count` becomes 4 with `worker_max_retries` = 3).

Trigger: two or more same-document appends pending together while the LLM provider errors. The extra attempts are
bounded by the number of same-key peers. Fix candidate FC4-19. Repro: **confirmed** by another path, `tools/repro/n3_fold_retry_count.py` (§P4.27q repros).

## P4.27q repros

`tools/repro/*.py`, one per counterexample, run by `python -I tools/repro/run_all.py --json out/repro.json --only
queue` (each in `.venv-ref/bin/python -I`, about 5 s each). The rig (`tools/repro/rig.py`) runs the reference in
process: a throwaway Postgres 18.7 cluster with pgvector under `runs/p427q/` (removed afterwards), a `MemoryEngine`
with MockLLM, and `WorkerPoller`s driven step by step (`claim_batch`, `execute_task`, `shutdown_graceful`,
`_run_recovery`) instead of their poll loops. What the harness replaces:

- task bodies: `_handle_batch_retain`, `_handle_consolidation`, `_handle_refresh_mental_model` and the webhook
  client's HTTP call are scripted coroutines that wait on a barrier and then return or raise the outcome the step
  asks for. The pre-check, the dispatch classification (`RetryTaskAt`, `DeferOperation`, failure), the engine's
  completion and failure writes, the poller's terminal writes, the claim SQL and the cancel/retry/status APIs are
  the original code;
- `Tick` (`next_retry_at` passes) is `UPDATE … SET next_retry_at = now() - 1 s` on that one row;
- barriers at existing await points where an interleaving needs one (named per repro below).

No LLM call is made (MockLLM, scripted bodies; F7 stubs the mental model's embedding with zero vectors).
The reference venv carries the harness refpatches 01-10 (tie-breaks in recall and consolidation); none touches the
queue, the poller or the operation APIs.

| Finding | Repro steps (Python) | Observed DB state | Status |
|---|---|---|---|
| F2 key (Q2) | 2 retains of `doc-1`; w1 claims A, body held; w2 claims nothing; `cancel_operation(A)`; w2 claims B, body starts | A `cancelled` (w1's body still running), B `processing` (w2): two bodies on one document | confirmed |
| F2 bank (Q2b) | scoped consolidation C1 claimed, body held; C2 submitted (scoped, no dedupe); w2 claims nothing; cancel C1; w2 claims C2 | C1 `cancelled` (body running), C2 `processing`: two consolidations of one bank | confirmed |
| F3 (Q3) | append t1 claimed alone, t2 submitted, t1 fails transiently (`RetryTaskAt`, next_retry_at in an hour), claim | t1 `pending` retry_count 1 while t2 is claimed and `completed` first | confirmed |
| F5 (Q5) | w1 claims, body held, w1 crashes (executor cancelled: no terminal write); w2 runs startup recovery (incl. reconcile) and polls 3× | row stays `processing`, worker `w1`; w2 claims nothing | confirmed |
| F6 (Q4) | process A (id `host`) claims, body held; process B (id `host`) starts: `_run_recovery(now)`; B claims | A's live row reset to `pending` (retry_count 1), claimed again: two bodies of one operation | confirmed |
| Q6 audit | static audit + demonstration of path B: retain with a 2 s wall ceiling; the release of the completion's pool connection takes 3 s (barrier) | row `completed` after the engine's commit, then `failed` ("Task exceeded the 2s wall-clock limit…") by the poller | reachable |
| shutdown drain (Q7) | w1 body ends with a transient error while a harness transaction holds the row lock, so `_schedule_retry` waits; `shutdown_graceful(timeout=0.3)`; lock released once the executor ended; w2 claims | the executor ended 0.52 s after shutdown began (drain 0.3 s + cancel); at that point only `release_own_tasks`' UPDATE waits on the lock; the row is handed back once (`pending`, retry_count 1, no `error_message`), w2's run is the only one and no late write lands | not-reproducible |
| F11 (Q8, Q8h) | batch retain split into 2 children (`RETAIN_BATCH_TOKENS=8`); child 1 fails (`WORKER_MAX_RETRIES=0`); child 2 cancelled while its rollup transaction fails (fault injected in `_maybe_update_parent_operation`); w2 startup recovery; GET status of the parent | parent `pending` after reconcile; GET answers `pending` with children `[failed, cancelled]` and leaves the row | confirmed |
| F7 (Q9) | model with `refresh_cron: * * * * *`, last refreshed an hour ago, one memory written since; two `MaintenanceLoop._run_scheduled_mm_refresh` runs held before their submit (barrier on `submit_async_refresh_mental_model`); p1 submits, the refresh runs and completes; p2 submits | two refresh operations for one fire: R1 `completed`, R2 `pending` | confirmed |
| N1 | retain: claim, cancel, `retry_operation`, second claim; then the first body ends; a peer retain is claimed. Same with scoped consolidations and with `webhook_delivery`. Lost retry: cancel + retry, then the first body ends. Retry bound: cancel + retry, then alternating transient failures of the older live execution | two bodies of one operation (retain, consolidation, webhook); the first execution's completion marks the re-claimed row `completed`, so a peer of the same document / bank is claimed beside the second execution; lost retry: re-queued `pending` → `completed`, no claim follows; retry_count 1, 2, 3, 4 (retain, limit 3) and 1…6 (webhook, limit 5) | confirmed |
| N2 (Q1n, Q1cn) | older peer deferred (`ProviderRateLimitResetError`, an hour); younger submitted; w1's claim transaction locks the younger and is held before commit (barrier after `ops.claim_tasks`); Tick of the older; w2 claims; w1 commits | both rows `processing` (older by w2, younger by w1), both bodies run at once — retains of one document and scoped consolidations of one bank | confirmed |
| N3 (Q1n) | append t1 deferred (quota, no retry spent); append t2 alone fails transiently 3× (retry_count 3); t1 back, t2 folds under it, the execution fails transiently; both back, claimed and completed | t2 retry_count 4 (> 3) after the folded failure, still `pending`; t2 ran 5 times | confirmed |

### Notes per finding

- **F2, N1 and the checkpoints.** A cancelled run stops only at `_check_op_alive` (ME:5850-5870): between documents
  (ME:7436) and between sub-batches (ME:7978) of a retain, after each consolidation batch (consolidator.py:2276). A
  one-document, one-sub-batch retain passes its only checkpoint before extraction, so a cancel during the LLM call
  does not stop its write. After `retry_operation` the row is `pending`/`processing`, not `cancelled`, so the old
  run's checkpoints pass too (N1).
- **F11.** The parent strands only when the cancel's own rollup (which counts `cancelled` as done) is lost: a DB
  error in that second transaction, or the API process ending between the two transactions. Every other rollup
  (poller ME/PO `_maybe_update_parent_operation`) also counts `cancelled`, so a child cancelled before its sibling
  finished is rolled up by the sibling. Hermes never cancels; the GET self-heal it polls does not help.
- **Q6.** Paths (`tools/repro/q6_ettr_audit.py`, `PATHS`):
  (A) `file_convert_retain` commits its own `completed` (ME:4806-4836), then `submit_task` (ME:4841, a DB write in
  API mode) raises → `_mark_operation_failed` (ME:5402-5410, guard `<> 'cancelled'`): C→F. Not the prod path (D9).
  (B) the wall ceiling (PO:1271-1294) expires after the engine's completion commit and before the executor
  returns: the ceiling's `CancelledError` escapes `_mark_operation_completed`'s `except Exception`, and the poller's
  `_mark_all_failed` (PO:1367-1378, PO:1003-1008) turns C into F. Reachable on prod in principle; the window is the
  few awaits between the COMMIT and the executor's return, at the moment a 3600 s (retain) / 7200 s idle
  (consolidation) ceiling ends. (C) engine completion followed by `RetryTaskAt`/`DeferOperation` (the model's C→P):
  **unreachable**, those are raised only from the except clauses, before any engine terminal write. (D) shutdown
  after the engine's completion: no write. So the model's C→P edge has no code path; C→F has two.
- **Shutdown drain (Q7).** In the code the drain's `bg_task.cancel()` (PO:2127-2140) reaches an executor in every
  phase: inside `_write_terminal` the `CancelledError` (a BaseException) leaves its `except Exception` retry loop
  (PO:1525-1555), and asyncpg cancels the UPDATE it was waiting on, on the server. The executor is gone before
  `release_own_tasks` runs, whose UPDATE is then the only write. The model's `DrainEnd` keeps a terminal-phase
  executor alive past the 5 s wait; that is an over-approximation of the code (the comment at PO:2134-2138 expects
  an executor to finish its write, but cancellation stops it). Not tried: an executor that ignores cancellation for
  more than 5 s (a blocking call on the event loop also blocks the drain itself; awaits in `except BaseException`
  cleanups — `write_batch.abort()`, consolidator.py:3262 — only roll back and re-raise). Expected TLC verdict
  unchanged (`violates`; it is the model's); FC4-15 needs no fix.
- **N3.** TLC's 27-state trace re-queues t1 and t2 together and then makes t2 ready before t1. In the code
  `_schedule_retry_all` gives every member the same `retry_at`, so both become ready together and t1 claims with t2
  folded again; that order needs t1's `next_retry_at` to differ, which a deferral (quota reset, embeddings down,
  append conflict) gives. The property violation (a member's count past the limit, extra attempts) is the same.
- **N2.** Both arms need two claiming processes. On the hybrid (D14) the Python and the Go worker both claim
  `retain` now; the bank arm (scoped consolidations, the Hermes form) opens once Go claims consolidation (P6.2).
  The window is one claim transaction (milliseconds) overlapping a deferred peer becoming ready.

### Expected verdicts

`tla/expected.json`: the 17 `violates-unreproduced` entries (N1, N2, N3 in Q1, Q1c, Q1w, Q1x, Q1n, Q1cn; F11 with
self-heal in Q8h) are now `violates` with their repro; Q6 and Q7 name their audit/repro. No expectation turned a
violation into `holds`.

## ConsolidationTLA (P4.26)

`tla/ConsolidationTLA.tla`, configurations `tla/cfg/K*.cfg`, code map `tla/MAPPING.md` §ConsolidationTLA. Paths:
CON = `engine/consolidation/consolidator.py`, PGW = `engine/memories/pg/writes.py`. Run:
`tools/tla/run.sh --spec ConsolidationTLA --check-expected tla/expected.json`.

### Expected counterexamples (phase-4 plan §5 G4.4)

| Finding | Config.Property | Trace (actions) | Repro |
|---|---|---|---|
| 06 §5.2 item 1, lost source (FC4-11) | K1.NoLostSource, K3.NoLostSource | groups `{a}` (fact 2) and `{a,b}` (fact 3) hold disjoint scope locks; both `Read` observation 1 (sources {1}); group 1 writes {1,2} and stamps 2; group 2 writes its snapshot ∪ {3} = {1,3} and stamps 3: fact 2 is consolidated and no longer a source (CON:3484-3485 builds the sources from the snapshot) | **confirmed** `k1_lost_source.py` |
| 06 §5.2 item 2, two jobs (FC4-2) | K4.NoDuplicateCreate | job 1 fetches {2,3}, is cancelled; job 2 claims the bank and fetches {2,3}; both answer "create" for fact 2: two observations seeded by fact 2 | **confirmed** `k4_two_jobs.py` |
| 06 §5.2 item 2, two jobs (FC4-2 + FC4-11) | K4.NoLostSource | job 2 creates observation 2 from fact 2; job 1 (still on fact 2) reads observation 2 ({2}); job 2 updates it with fact 3 ({2,3}); job 1 writes its snapshot ∪ {2} = {2}: fact 3 lost. Reachable on the Hermes `shared` scope once two jobs overlap | **confirmed** `k4_two_jobs.py` |

K2 (K1 at parallelism 1), K3s (`shared`, one group) and K5 (`delete_document` of either document and a retag of
the pending fact against the job) hold every checked property; K1, K3 and K4 hold `NoDeadlock` and
`ProofEqualsSources`.

### New findings (not in the plan's table)

Both are reproduced on Python (§P4.27k repros) and gated by K5n and K3d.

### N4 — a skipped update still stamps its fact

Config K5n (constants of K5), property `NoOrphanStamp` (a live stamped fact is a source of some live observation). Trace: the
job reads observation 1 (sources {1}) for fact 2 and answers "update 1"; `delete_document` of document 1 commits
first: sweep #1 deletes observation 1 and requeues its surviving sources (only fact 1's, now deleted); the job's
write transaction finds the observation gone (`lock_observation_tags` → None, CON:3468-3472, skip) and still runs
`mark_consolidated(stamp_ids)` (CON:3254-3262): fact 2 is consolidated in no observation and is never fetched
again. `NoLostSource` (06 §5.3, "cited by a committed write") holds, because the update never committed. Fix
candidate FC4-22. Repro: **confirmed** `n4_skipped_update_stamp.py`.

### N5 — a lost source plus a delete leaves a dangling source

Config K3d (constants of K3 with `Deleter = TRUE`), property `NoDanglingSource`. Trace: group `{a}` writes {1,2}; group `{a,b}`
reads {1,2}; group `{b}` (snapshot {1}) writes {1,4}, dropping 2 (FC4-11, as in K1); `delete_document` of document 2 reads
the observations citing fact 2 (none), locks fact 2, sees none in sweep #2; group `{a,b}` writes its snapshot ∪ {3}
= {1,2,3} (its locks cover fact 3, observation 1 and the current sources {1,4}, not fact 2); the delete commits:
observation 1 cites the deleted fact 2. The merge under the lock (K6) removes it together with FC4-11. Fix candidate FC4-23.
Repro: **confirmed** `n5_dangling_source.py`.

### Controls

Run on scratch copies of the spec (not committed), constants of the named cfg:

| Check | Result |
|---|---|
| reachability witnesses: two scope locks held at once (K1); jobs 1 and 2 inside a batch at once (K4); on K5: a stale response dropped, an update skipped because its observation is gone, the delete waiting on the job, the job waiting on the delete and on the retag, the retag and the delete waiting on each other | each reached (the negated predicate is violated) |
| mutant: `delete_document` locks its rows before its document | K5.NoDeadlock violates |
| mutant: update sources = row read under the lock ∪ fact (K6, the FC4-11 fix) | K1, K3, K4 NoLostSource hold; K4.NoDuplicateCreate still violates |
| K1 constants with delete and retag; K4 constants with delete and retag | NoDanglingSource and NoDeadlock hold (K1 + delete: NoOrphanStamp violates, N4) |
| K3 constants with delete | NoDeadlock holds; NoDanglingSource violates (N5) |

## P4.27k repros

`tools/repro/{k1_lost_source,k4_two_jobs,n4_skipped_update_stamp,n5_dangling_source}.py`, run by `python -I
tools/repro/run_all.py --json out/repro.json --only consolidation`. The rig is `tools/repro/consol.py` on top of
`rig.py`: the worker claim, `_handle_consolidation`, the fetch, the grouping, the semaphore and scope mutexes, the
recall, the write transaction, the stamps, the cancel checkpoint and `delete_document` are the original 1.3.0 code.
What the harness replaces:

- the LLM call of a batch (`_consolidate_batch_with_llm`) waits on a barrier, then answers the one update or create
  the step asks for;
- an optional barrier before a batch's recall (`Read`), and one in `delete_document` after its second sweep;
- embeddings are one constant unit vector, so recall returns every observation of the scope; the dedup threshold is
  1.0 and the LLM batch size 1 (the model's one fact per batch);
- the facts f1..fn (one document each, f1 consolidated) and the observation o1 = {f1} are SQL rows.

`consolidated` below means `consolidated_at` is set.

| Finding | Repro steps (Python) | Observed DB state | Status |
|---|---|---|---|
| FC4-11 (K1) | f2 scopes `[["a"]]`, f3 scopes `[["a","b"]]`, o1 tags `a,b`, parallelism 2; both batches recall o1 = {f1}; f2's update is written, then f3's | o1 = {f1,f2}, then {f1,f3}; f2 consolidated and in no observation | confirmed |
| FC4-11 (K3) | no `observation_scopes`, f2 tags `a`, f3 `a,b`, f4 `b`, parallelism 4; three recalls of o1 = {f1}; three updates | o1 = {f1,f4}; f2 and f3 consolidated and in no observation | confirmed |
| control K2 | K1 at parallelism 1 | f3's recall shows o1 = {f1,f2}; o1 = {f1,f2,f3} | holds |
| FC4-2 (K4, NoDuplicateCreate) | `shared`, f2 and f3 pending; J1 claimed by w1, its f2 batch in the LLM call; w2 claims nothing; cancel J1; J2 claimed by w2 fetches f2, f3; both answer "create" for f2 | o2 = {f2,f3} and o3 = {f2}; J1 `cancelled`, J2 `completed` | confirmed |
| FC4-2 + FC4-11 (K4, NoLostSource) | as above, J1 held before its recall; J2 creates o2 from f2; J1 recalls o2 = {f2}; J2 updates o2 with f3; J1 updates o2 with f2 | o2 = {f2,f3}, then {f2}; f3 consolidated and in no observation | confirmed |
| N4 (K5n) | `shared`, f2 recalls o1 = {f1}; `delete_document(doc-1)` commits (f1 and o1 gone); the answer is "update o1" | the batch result is `skipped`; f2 consolidated, no observation left, 0 pending facts; with "create" instead, o2 = {f2} | confirmed |
| N5 (K3d) | facts of K3; f4 recalls {f1}; f2 writes {f1,f2}; f3 recalls {f1,f2}; f4 writes {f1,f4}; `delete_document(doc-2)`: both sweeps find nothing; f3 writes, once before the delete commits (the TLC trace) and once after it | o1 = {f1,f2,f3} with f2 deleted, in both orders | confirmed |
| control N5 | the same facts at parallelism 1, delete of doc-2 during f3's LLM call | the sweep removes o1 = {f1,f2} and requeues f1; no dangling source; f3's update is skipped and f3 is stamped (N4 again) | holds |

### Notes

- **K1/K3.** A lost fact stays lost: it is consolidated, so no later fetch offers it. The observation text may
  still carry it (the LLM wrote it), but the next update starts from the new sources.
- **N5** needs no overlap of transactions: a delete that commits before the stale write gives the same row, because
  the write's liveness filter covers only the batch's own facts and the rest of the snapshot is written unchecked.
- **N4** needs neither parallel groups nor a cancel: one job on the `shared` scope (the Hermes path) and one
  `delete_document`, or any other caller of the sweep, during the batch's LLM call.
- None of the four raises an error or a warning in Python: the rows differ, the operation completes.

### Expected verdicts

`tla/expected.json`: the K entries name their repro file. New configurations K5n (`NoOrphanStamp`, N4) and K3d
(`NoDanglingSource`, N5) gate the two new findings. K3d checks that one property: with `TypeOK`,
`ProofEqualsSources` and `NoDeadlock` added (all hold, 1.6 M states) it takes 14 min instead of seconds. No expectation turned a violation into `holds`.
