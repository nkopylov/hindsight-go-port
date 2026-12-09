# 19 — Queue findings: TLC traces and Python repros

TLC results of `tla/QueueTLA.tla` (P4.25) and their Python repros (P4.27q). Configurations: `tla/cfg/*.cfg`.
Expected verdicts: `tla/expected.json`. Code map and abstractions: `tla/MAPPING.md`. Traces:
`tools/tla/run.sh --cfg <cfg>` writes `out/tla/traces/<cfg>-<property>.txt`.
Paths below are relative to `reference/hindsight-api-slim/hindsight_api/` (ME = `engine/memory_engine.py`,
PO = `worker/poller.py`).

Repro status column: filled by P4.27q (`confirmed | not-reproducible`).

## Expected counterexamples (07 §11, phase-4 plan §5 G4.4)

| Finding | Config.Property | Trace (actions) | Repro |
|---|---|---|---|
| F2 cancel frees the key/bank slot while the task runs | Q2.KeySerialRunning, Q2b.BankSerialRunning | Submit, Submit, ClaimBegin, ClaimCommit, Cancel, ClaimBegin, ClaimCommit | P4.27q |
| F3 a retry-blocked older append lets a newer one run first | Q3.KeyFIFO | Submit ×2, claim t1, BodyDefer, FinishWrite (t1 pending, not ready), claim t2 | P4.27q |
| F5 no reclaim of a dead worker's rows | Q5.Liveness | claim, Crash, stuttering (row stays `processing`) | P4.27q |
| F6 two processes, one worker id | Q4.NoDoubleExecution | Crash w2, claim by w1, Restart w2, RecoverOwn w2 (resets w1's live row), claim again | P4.27q |
| §6 row 14 engine terminal, then raise | Q6.AllowedTransitions | claim, EngineTerminalThenRaise (C), FinishWrite retry (C→P) | P4.27q reachability audit |
| shutdown drain | Q7.NoDoubleExecution | claim, Shutdown, body ends with a retry write pending, DrainEnd keeps the executor, Release (R→P), second claim | P4.27q |
| F11 cancelled child strands the parent | Q8.NoStrandedParent, Q8h.NoStrandedParent | child 1 fails, child 2 cancelled, cancel rollup lost: children {failed, cancelled}, parent `pending` forever; reconcile (PO:1909) and the GET self-heal (ME:23003) both count only completed/failed children | P4.27q |
| F7 two refreshes for one cron fire | Q9.CronOnePerFire | Fire, Discover p1, Discover p2, StaleCheck p1, SubmitRefresh p1, refresh runs, StaleCheck p2 (before completion), refresh completes, SubmitRefresh p2 (nothing in flight) | P4.27q |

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
Hermes does neither; the HTTP routes exist (P1.23). Fix candidate FC4-17.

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
bank) has the same window. Go replicates the SQL (D12), so the window is the original's. Fix candidate FC4-18.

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
bounded by the number of same-key peers. Fix candidate FC4-19.
