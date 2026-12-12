------------------------------ MODULE QueueTLA ------------------------------
(***************************************************************************)
(* The async_operations queue of Hindsight 1.3.0, modelled from the Python *)
(* code (reference/hindsight-api-slim/hindsight_api @ 47831d5).  Paths in  *)
(* the comments are relative to hindsight_api/; ME = engine/memory_engine.py*)
(* PO = worker/poller.py, OPS = engine/db/ops_postgresql.py.               *)
(* One step = one SQL statement or one transaction.  tla/MAPPING.md lists  *)
(* every action with its code reference and the abstractions taken.       *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, Sequences, TLC

CONSTANTS
    Workers,              \* worker processes (embedded pollers)
    Procs,                \* processes running the MaintenanceLoop
    None,                 \* model value: NULL
    NoKey,                \* model value: serialization_key IS NULL
    Shape,                \* which task set (see TaskList)
    SharedId,             \* TRUE: every process uses the same worker id (F6)
    Slots,                \* free slots per worker
    MaxRetries,           \* worker_max_retries / poller max_retries
    WebhookMax,           \* webhook MAX_ATTEMPTS (modelled smaller, same rule)
    MaxCrashes,           \* crashes plus graceful shutdowns
    MaxTransientFailures, \* uncapped consolidation retries and uncapped defers
    MaxCancels,
    MaxRetryOps,
    MaxDecommissions,
    Fires,                \* cron fires of the one mental model
    EnableRestart,
    EnableShutdown,
    EnableETTR,           \* EngineTerminalThenRaise (07 sec. 6 row 14)
    EnableFold,
    EnableSelfHeal,       \* GET operation status heals stranded parents
    History               \* FALSE: broken/doubleExec stay unrecorded (no guard reads them)

-----------------------------------------------------------------------------
(* Task sets.  Order in the tuple = (created_at, operation_id) rank.        *)
(* Fields: type, key, parent index (0 = none), scoped (consolidation only). *)
Rk  == [type |-> "retain",  key |-> "k",  parent |-> 0, scoped |-> FALSE]
Cs  == [type |-> "consol",  key |-> NoKey, parent |-> 0, scoped |-> TRUE]
Wh  == [type |-> "webhook", key |-> NoKey, parent |-> 0, scoped |-> FALSE]
Par == [type |-> "parent",  key |-> NoKey, parent |-> 0, scoped |-> FALSE]
Ch(p) == [type |-> "retain", key |-> NoKey, parent |-> p, scoped |-> FALSE]
Rf  == [type |-> "refresh", key |-> "mm", parent |-> 0, scoped |-> FALSE]

TaskList ==
    CASE Shape = "keys"   -> << Rk, Rk, Cs >>
      [] Shape = "banks"  -> << Cs, Cs, Wh >>
      [] Shape = "pair"   -> << Rk, Rk >>
      [] Shape = "consol2"  -> << Cs, Cs >>
      [] Shape = "webhook2" -> << Wh, Wh >>
      [] Shape = "one"    -> << Rk, Cs >>
      [] Shape = "parent" -> << Par, Ch(1), Ch(1) >>
      [] Shape = "cron"   -> << Rf, Rf, Rf >>

Tasks == 1..Len(TaskList)
Type(t)   == TaskList[t].type
KeyOf(t)  == TaskList[t].key
Parent(t) == TaskList[t].parent
Scoped(t) == TaskList[t].scoped
Children(p) == {c \in Tasks : Parent(c) = p}
Parents == {p \in Tasks : Type(p) = "parent"}
Payload(t) == Type(t) # "parent"                  \* parents have task_payload NULL
Keyed(t)   == KeyOf(t) # NoKey                    \* key_serialization_sql, ops.py:91
BankSer(t) == Type(t) = "consol"                  \* bank_serialization_sql, ops.py:157
RefreshTasks == {t \in Tasks : Type(t) = "refresh"}

Id(w) == IF SharedId THEN CHOOSE x \in Workers : TRUE ELSE w
Ids == {Id(w) : w \in Workers}

Statuses == {"none", "dd", "P", "R", "C", "F", "X"}  \* dd = submit deduplicated, no row
Done == {"dd", "C", "F", "X"}
Phases == {"idle", "pre", "body", "tC", "tR", "tD", "tF"}

-----------------------------------------------------------------------------
VARIABLES
    status, owner, stale, retry, ready, broken,
    ctx, ph, rc, grp,
    alive, shut, recov,
    crashes, transients, cancels, retryOps, decoms,
    rollupPending, heal, doubleExec,
    fired, lastRef, snap, stage, refreshFor

rowVars    == <<status, owner, stale, retry, ready, broken>>
execVars   == <<ctx, ph, rc, grp>>
procVars   == <<alive, shut, recov>>
budgetVars == <<crashes, transients, cancels, retryOps, decoms>>
miscVars   == <<rollupPending, heal, doubleExec>>
cronVars   == <<fired, lastRef, snap, stage, refreshFor>>
vars == <<rowVars, execVars, procVars, budgetVars, miscVars, cronVars>>

TypeOK ==
    /\ status \in [Tasks -> Statuses]
    /\ owner \in [Tasks -> Ids \cup {None}]
    /\ retry \in [Tasks -> Nat]
    /\ ready \in [Tasks -> BOOLEAN]
    /\ ph \in [Workers -> [Tasks -> Phases]]
    /\ grp \in [Workers -> [Tasks -> SUBSET Tasks]]
    /\ alive \in [Workers -> BOOLEAN]
    /\ shut \in [Workers -> {"no", "drain", "cancelled", "released"}]
    /\ recov \in [Workers -> {"own", "reconcile", "done"}]

Init ==
    /\ status = [t \in Tasks |-> "none"]
    /\ owner = [t \in Tasks |-> None]
    /\ stale = [t \in Tasks |-> FALSE]
    /\ retry = [t \in Tasks |-> 0]
    /\ ready = [t \in Tasks |-> TRUE]
    /\ broken = {}
    /\ ctx = [w \in Workers |-> {}]
    /\ ph = [w \in Workers |-> [t \in Tasks |-> "idle"]]
    /\ rc = [w \in Workers |-> [t \in Tasks |-> 0]]
    /\ grp = [w \in Workers |-> [t \in Tasks |-> {}]]
    /\ alive = [w \in Workers |-> TRUE]
    /\ shut = [w \in Workers |-> "no"]
    /\ recov = [w \in Workers |-> "done"]
    /\ crashes = 0 /\ transients = 0 /\ cancels = 0 /\ retryOps = 0 /\ decoms = 0
    /\ rollupPending = {}
    /\ heal = [t \in Tasks |-> "none"]
    /\ doubleExec = FALSE
    /\ fired = 0 /\ lastRef = 0
    /\ snap = [p \in Procs |-> 0]
    /\ stage = [p \in Procs |-> "idle"]
    /\ refreshFor = [t \in Tasks |-> 0]

-----------------------------------------------------------------------------
(* Helpers *)
Locked(t) == \E w \in Workers : \E e \in ctx[w] : t \in e[2]
Active(w, p) == ph[w][p] # "idle"
Running(t) == \E w \in Workers, p \in Tasks : Active(w, p) /\ t \in grp[w][p]

\* Serialization peers: same bank (one bank in the model), same type, same key.
Peer(u, t) == u # t /\ Type(u) = Type(t) /\ (BankSer(t) \/ (Keyed(t) /\ KeyOf(u) = KeyOf(t)))
\* A peer blocks t if processing, or pending, claimable and strictly older (ops.py:91-255).
Blocks(u, t) == status[u] = "R" \/ (status[u] = "P" /\ Payload(u) /\ ready[u] /\ u < t)
Claimable(t) ==
    /\ status[t] = "P" /\ Payload(t) /\ ready[t]
    /\ ~Locked(t)                                              \* FOR UPDATE SKIP LOCKED
    /\ (Keyed(t) \/ BankSer(t)) => ~\E u \in Tasks : Peer(u, t) /\ Blocks(u, t)

\* Fold peers (PO:844-940, OPS:2070-2097): pending, ready, unlocked same-key appends.
FoldEligible(t) ==
    IF EnableFold /\ Type(t) = "retain" /\ Keyed(t)
    THEN {u \in Tasks : u # t /\ Type(u) = "retain" /\ KeyOf(u) = KeyOf(t)
                        /\ status[u] = "P" /\ ready[u] /\ ~Locked(u)}
    ELSE {}
\* plan_retain_fold takes a contiguous prefix of the peers in (created_at, id) order.
FoldPrefixes(E) == {{}} \cup {{u \in E : u <= x} : x \in E}

\* Parent rollup (PO:1017-1120, ME:6276+): cancelled counts as done; a cancelled
\* parent is skipped.
AggStatus(st, p) ==
    IF \E k \in Children(p) : st[k] = "F" THEN "F"
    ELSE IF \E k \in Children(p) : st[k] = "X" THEN "X"
    ELSE "C"
RollupSet(st, C) ==
    LET Ps == {Parent(c) : c \in C} \ {0}
    IN [x \in Tasks |->
          IF x \in Ps /\ st[x] # "X" /\ Children(x) # {}
             /\ \A k \in Children(x) : st[k] \in {"C", "F", "X"}
          THEN AggStatus(st, x) ELSE st[x]]

\* Row writes.  Owner/stale are kept only while a row is processing: no
\* other writer reads them (recovery and decommission filter on status).
SetRows(M, s) ==
    /\ status' = [t \in Tasks |-> IF t \in M THEN s ELSE status[t]]
    /\ owner' = [t \in Tasks |-> IF t \in M THEN None ELSE owner[t]]
    /\ stale' = [t \in Tasks |-> IF t \in M THEN FALSE ELSE stale[t]]
SetRowsRollup(M, s) ==
    /\ status' = RollupSet([t \in Tasks |-> IF t \in M THEN s ELSE status[t]], M)
    /\ owner' = [t \in Tasks |-> IF t \in M THEN None ELSE owner[t]]
    /\ stale' = [t \in Tasks |-> IF t \in M THEN FALSE ELSE stale[t]]

ClearExec(w, p) ==
    /\ ph' = [ph EXCEPT ![w][p] = "idle"]
    /\ grp' = [grp EXCEPT ![w][p] = {}]
    /\ rc' = [rc EXCEPT ![w][p] = 0]

\* Recovery/release of own processing rows (PO:1580-1664).
ReclaimOwn(M) ==
    LET back == {t \in M : retry[t] < MaxRetries}
        fail == M \ back
    IN /\ status' = RollupSet([t \in Tasks |->
                       IF t \in back THEN "P" ELSE IF t \in fail THEN "F" ELSE status[t]], fail)
       /\ owner' = [t \in Tasks |-> IF t \in M THEN None ELSE owner[t]]
       /\ stale' = [t \in Tasks |-> IF t \in M THEN FALSE ELSE stale[t]]
       /\ retry' = [t \in Tasks |-> IF t \in back THEN retry[t] + 1 ELSE retry[t]]

-----------------------------------------------------------------------------
(* Enqueue *)

\* ME:23830-24092 _submit_async_operation (bank row FOR NO KEY UPDATE, 23924-23931;
\* dedupe_by_bank pending-only, unscoped rows win, 23933-24012); batch parent and
\* children in one transaction ME:24333-24470.  Tasks are submitted in rank order.
Submit(t) ==
    /\ status[t] = "none"
    /\ Type(t) # "refresh" /\ Parent(t) = 0
    /\ \A u \in Tasks : (u < t /\ Parent(u) = 0 /\ Type(u) # "refresh") => status[u] # "none"
    /\ IF Type(t) = "consol" /\ ~Scoped(t)
          /\ \E u \in Tasks : Type(u) = "consol" /\ status[u] = "P" /\ ~Scoped(u)
       THEN status' = [status EXCEPT ![t] = "dd"]
       ELSE status' = [x \in Tasks |-> IF x = t \/ Parent(x) = t THEN "P" ELSE status[x]]
    /\ UNCHANGED <<owner, stale, retry, ready, broken, execVars, procVars, budgetVars,
                   miscVars, cronVars>>

-----------------------------------------------------------------------------
(* Claim *)

\* OPS:1976-2049 claim_tasks (reserved pools 1646-1879, shared pool 1881-1974),
\* predicates ops.py:91-255, fold PO:844-940.  The claim transaction locks the
\* chosen rows; they stay 'pending' to everyone else until ClaimCommit.
ClaimBegin(w) ==
    /\ alive[w] /\ shut[w] = "no" /\ ctx[w] = {}
    /\ LET free == Slots - Cardinality({p \in Tasks : Active(w, p)})
           Cand == {t \in Tasks : Claimable(t)}
       IN \E S \in SUBSET Cand :
            /\ S # {} /\ Cardinality(S) <= free
            /\ \E F \in [S -> UNION {FoldPrefixes(FoldEligible(t)) : t \in S}] :
                 /\ \A t \in S : F[t] \in FoldPrefixes(FoldEligible(t))
                 /\ ctx' = [ctx EXCEPT ![w] = {<<t, {t} \cup F[t]>> : t \in S}]
    /\ UNCHANGED <<rowVars, ph, rc, grp, procVars, budgetVars, miscVars, cronVars>>

\* OPS:2051-2068 mark_operations_processing (status, worker_id, claimed_at) and
\* the fold UPDATE; commit.  The poller then spawns one executor per primary
\* (PO:1206-1237, _active_tasks keyed by operation_id).
ClaimCommit(w) ==
    /\ ctx[w] # {}
    /\ LET Rows == UNION {e[2] : e \in ctx[w]}
           Prims == {e[1] : e \in ctx[w]}
           G(p) == (CHOOSE e \in ctx[w] : e[1] = p)[2]
       IN /\ status' = [t \in Tasks |-> IF t \in Rows THEN "R" ELSE status[t]]
          /\ owner' = [t \in Tasks |-> IF t \in Rows THEN Id(w) ELSE owner[t]]
          /\ stale' = [t \in Tasks |-> IF t \in Rows THEN FALSE ELSE stale[t]]
          /\ broken' = IF ~History THEN broken ELSE broken
                \cup (IF \E t \in Rows, u \in Tasks \ Rows :
                          Keyed(t) /\ Type(u) = Type(t) /\ KeyOf(u) = KeyOf(t) /\ status[u] = "R"
                      THEN {"key"} ELSE {})
                \cup (IF \E t \in Rows, u \in Tasks \ Rows :
                          BankSer(t) /\ BankSer(u) /\ status[u] = "R"
                      THEN {"bank"} ELSE {})
          /\ doubleExec' = (History /\ (doubleExec \/ \E t \in Rows : Running(t)))
          /\ ph' = [ph EXCEPT ![w] = [p \in Tasks |-> IF p \in Prims THEN "pre" ELSE ph[w][p]]]
          /\ grp' = [grp EXCEPT ![w] = [p \in Tasks |-> IF p \in Prims THEN G(p) ELSE grp[w][p]]]
          /\ rc' = [rc EXCEPT ![w] = [p \in Tasks |-> IF p \in Prims THEN retry[p] ELSE rc[w][p]]]
          /\ ctx' = [ctx EXCEPT ![w] = {}]
    /\ UNCHANGED <<retry, ready, procVars, budgetVars, rollupPending, heal, cronVars>>

-----------------------------------------------------------------------------
(* Execution: engine side *)

\* ME:5241-5256: SELECT status; missing or cancelled -> skip and return normally,
\* after which the poller runs its completion write (PO:1487-1491).
PreCheck(w, t) ==
    /\ ph[w][t] = "pre"
    /\ ph' = [ph EXCEPT ![w][t] = IF status[t] = "X" THEN "tC" ELSE "body"]
    /\ UNCHANGED <<rowVars, ctx, rc, grp, procVars, budgetVars, miscVars, cronVars>>

\* ME:5850-5870 _check_op_alive at a checkpoint: a cancelled row stops the job,
\* which returns normally.
Checkpoint(w, t) ==
    /\ ph[w][t] = "body" /\ status[t] = "X"
    /\ ph' = [ph EXCEPT ![w][t] = "tC"]
    /\ UNCHANGED <<rowVars, ctx, rc, grp, procVars, budgetVars, miscVars, cronVars>>

\* Engine success write: ME:6017-6025 (_mark_operation_completed) and
\* ME:6196-6198 (consolidation/refresh with outbox): guard NOT IN terminal,
\* parent rollup in the same transaction.  A refresh stamps last_refreshed_at.
EngineComplete(t) ==
    /\ IF status[t] \notin {"C", "F", "X"}
       THEN /\ status' = RollupSet([status EXCEPT ![t] = "C"], {t})
            /\ owner' = [owner EXCEPT ![t] = None]
            /\ stale' = [stale EXCEPT ![t] = FALSE]
       ELSE UNCHANGED <<status, owner, stale>>
    /\ lastRef' = IF Type(t) = "refresh" THEN fired ELSE lastRef

\* Outcome of the handler (ME:5271-5497).
BodyOK(w, t) ==
    /\ ph[w][t] = "body" /\ ~Locked(t)
    /\ EngineComplete(t)
    /\ ph' = [ph EXCEPT ![w][t] = "tC"]
    /\ UNCHANGED <<retry, ready, broken, ctx, rc, grp, procVars, budgetVars, miscVars,
                   fired, snap, stage, refreshFor>>

\* The engine terminalises the row, then an exception reaches the poller, which
\* writes retry or failed over it: ME:4806-4841 -> ME:5402-5410 (file_convert_retain),
\* PO:1271-1294 ceiling after ME:6017-6025 -> PO:1367-1378.  Only C->F has a code path.
EngineTerminalThenRaise(w, t) ==
    /\ EnableETTR
    /\ ph[w][t] = "body" /\ ~Locked(t)
    /\ EngineComplete(t)
    /\ \E nxt \in {"tR", "tF"} : ph' = [ph EXCEPT ![w][t] = nxt]
    /\ UNCHANGED <<retry, ready, broken, ctx, rc, grp, procVars, budgetVars, miscVars,
                   fired, snap, stage, refreshFor>>

\* DeferOperation (rate-limit reset ME:5348-5350, embeddings down 5351-5359,
\* model mismatch 5376-5380) and the poller's uncapped defers (429 PO:1424-1443,
\* append conflict PO:1449-1474).  Bounded by MaxTransientFailures.
BodyDefer(w, t) ==
    /\ ph[w][t] = "body"
    /\ Type(t) \in {"retain", "consol", "refresh"}
    /\ transients < MaxTransientFailures
    /\ transients' = transients + 1
    /\ ph' = [ph EXCEPT ![w][t] = "tD"]
    /\ UNCHANGED <<rowVars, ctx, rc, grp, procVars, crashes, cancels, retryOps, decoms,
                   miscVars, cronVars>>

\* Transient error, consolidation (ME:5431-5479): superseded by another pending
\* consolidation of the bank (find ME:23741-23770, write ME:23811-23828, guard
\* NOT IN terminal), else RetryTaskAt with uncapped backoff.
BodyTransientConsol(w, t) ==
    /\ ph[w][t] = "body" /\ Type(t) = "consol" /\ ~Locked(t)
    /\ IF \E u \in Tasks : u # t /\ Type(u) = "consol" /\ status[u] = "P"
       THEN /\ IF status[t] \notin {"C", "F", "X"}
               THEN /\ status' = [status EXCEPT ![t] = "X"]
                    /\ owner' = [owner EXCEPT ![t] = None]
                    /\ stale' = [stale EXCEPT ![t] = FALSE]
               ELSE UNCHANGED <<status, owner, stale>>
            /\ ph' = [ph EXCEPT ![w][t] = "tC"]
            /\ UNCHANGED transients
       ELSE /\ transients < MaxTransientFailures
            /\ transients' = transients + 1
            /\ ph' = [ph EXCEPT ![w][t] = "tR"]
            /\ UNCHANGED <<status, owner, stale>>
    /\ UNCHANGED <<retry, ready, broken, ctx, rc, grp, procVars, crashes, cancels, retryOps,
                   decoms, miscVars, cronVars>>

\* Transient error, other types: webhook delivery raises RetryTaskAt itself while
\* retry_count < MAX_ATTEMPTS-1 (ME:5825-5837), else the original error, which
\* fails (5 >= worker_max_retries).  Others: RetryTaskAt while retry_count <
\* worker_max_retries (ME:5481-5491), else re-raise and the poller fails the row.
BodyTransientOther(w, t) ==
    /\ ph[w][t] = "body" /\ Type(t) \notin {"consol"}
    /\ LET lim == IF Type(t) = "webhook" THEN WebhookMax - 1 ELSE MaxRetries
       IN ph' = [ph EXCEPT ![w][t] = IF rc[w][t] < lim THEN "tR" ELSE "tF"]
    /\ UNCHANGED <<rowVars, ctx, rc, grp, procVars, budgetVars, miscVars, cronVars>>

\* Non-retryable error: ME:5411-5430 -> _mark_operation_failed ME:5917-5958
\* (guard <> 'cancelled', rollup in the same transaction), return normally.
BodyNonRetryable(w, t) ==
    /\ ph[w][t] = "body" /\ ~Locked(t)
    /\ IF status[t] # "X"
       THEN /\ status' = RollupSet([status EXCEPT ![t] = "F"], {t})
            /\ owner' = [owner EXCEPT ![t] = None]
            /\ stale' = [stale EXCEPT ![t] = FALSE]
       ELSE UNCHANGED <<status, owner, stale>>
    /\ ph' = [ph EXCEPT ![w][t] = "tC"]
    /\ UNCHANGED <<retry, ready, broken, ctx, rc, grp, procVars, budgetVars, miscVars, cronVars>>

\* Poller-side failure: wall ceiling (PO:1367-1378), store backpressure past its
\* cap, any other exception (PO:1477-1486).  No wall ceiling for webhooks.
BodyPollerFail(w, t) ==
    /\ ph[w][t] = "body" /\ Type(t) # "webhook"
    /\ ph' = [ph EXCEPT ![w][t] = "tF"]
    /\ UNCHANGED <<rowVars, ctx, rc, grp, procVars, budgetVars, miscVars, cronVars>>

BodyEnd(w, t) ==
    \/ BodyOK(w, t)
    \/ BodyDefer(w, t)
    \/ BodyTransientConsol(w, t)
    \/ BodyTransientOther(w, t)
    \/ BodyNonRetryable(w, t)
    \/ BodyPollerFail(w, t)

-----------------------------------------------------------------------------
(* Execution: poller terminal writes, fanned out over the fold group *)

\* PO:973-987 _mark_completed (status='processing'), PO:989-1015 _mark_failed
\* (<> 'cancelled'), PO:1122-1149 _schedule_retry (<> 'cancelled', retry+1),
\* PO:1172-1204 _defer_operation (<> 'cancelled'); _mark_all_* PO:955-971.
FinishWrite(w, t) ==
    /\ ph[w][t] \in {"tC", "tR", "tD", "tF"}
    /\ LET G == grp[w][t]
           NotX == {m \in G : status[m] # "X"}
       IN /\ ~\E m \in G : Locked(m)
          /\ CASE ph[w][t] = "tC" ->
                    /\ SetRowsRollup({m \in G : status[m] = "R"}, "C")
                    /\ UNCHANGED <<retry, ready>>
               [] ph[w][t] = "tR" ->
                    /\ SetRows(NotX, "P")
                    /\ retry' = [m \in Tasks |-> IF m \in NotX THEN retry[m] + 1 ELSE retry[m]]
                    /\ ready' = [m \in Tasks |-> IF m \in NotX THEN FALSE ELSE ready[m]]
               [] ph[w][t] = "tD" ->
                    /\ SetRows(NotX, "P")
                    /\ ready' = [m \in Tasks |-> IF m \in NotX THEN FALSE ELSE ready[m]]
                    /\ UNCHANGED retry
               [] ph[w][t] = "tF" ->
                    /\ SetRowsRollup(NotX, "F")
                    /\ UNCHANGED <<retry, ready>>
    /\ ClearExec(w, t)
    /\ UNCHANGED <<broken, ctx, procVars, budgetVars, miscVars, cronVars>>

-----------------------------------------------------------------------------
(* Operator / API actions *)

\* ME:23079-23162 cancel_operation: UPDATE ... WHERE status IN (pending,
\* processing) (23136-23140); the parent rollup runs afterwards in its own
\* transaction, best-effort (23151-23155).
Cancel(t) ==
    /\ cancels < MaxCancels
    /\ status[t] \in {"P", "R"} /\ ~Locked(t)
    /\ cancels' = cancels + 1
    /\ SetRows({t}, "X")
    /\ ready' = [ready EXCEPT ![t] = TRUE]
    /\ rollupPending' = IF Parent(t) # 0 THEN rollupPending \cup {t} ELSE rollupPending
    /\ UNCHANGED <<retry, broken, execVars, procVars, crashes, transients, retryOps,
                   decoms, heal, doubleExec, cronVars>>

CancelRollup(t) ==
    /\ t \in rollupPending
    /\ status' = RollupSet(status, {t})
    /\ rollupPending' = rollupPending \ {t}
    /\ UNCHANGED <<owner, stale, retry, ready, broken, execVars, procVars, budgetVars,
                   heal, doubleExec, cronVars>>

\* The rollup raised (logged and swallowed) or the process died first.
CancelRollupLost(t) ==
    /\ t \in rollupPending
    /\ rollupPending' = rollupPending \ {t}
    /\ UNCHANGED <<rowVars, execVars, procVars, budgetVars, heal, doubleExec, cronVars>>

\* ME:23164-23300 retry_operation: conditional UPDATE (23194-23220); for a
\* payload-less batch_retain parent: re-queue eligible children (23244-23265),
\* then revive the parent if a child is not completed (23266-23291).
Retryable(t) == status[t] \in {"F", "X"} \/ (status[t] = "P" /\ ~ready[t])
RetryOp(t) ==
    /\ retryOps < MaxRetryOps
    /\ retryOps' = retryOps + 1
    /\ IF Payload(t)
       THEN /\ Retryable(t) /\ ~Locked(t)
            /\ SetRows({t}, "P")
            /\ retry' = [retry EXCEPT ![t] = 0]
            /\ ready' = [ready EXCEPT ![t] = TRUE]
       ELSE LET E == {k \in Children(t) : Retryable(k)}
            IN /\ E # {}
               /\ status' = [x \in Tasks |->
                               IF x \in E \/ x = t THEN "P" ELSE status[x]]
               /\ owner' = [x \in Tasks |-> IF x \in E THEN None ELSE owner[x]]
               /\ stale' = [x \in Tasks |-> IF x \in E THEN FALSE ELSE stale[x]]
               /\ retry' = [x \in Tasks |-> IF x \in E \/ x = t THEN 0 ELSE retry[x]]
               /\ ready' = [x \in Tasks |-> IF x \in E THEN TRUE ELSE ready[x]]
    /\ UNCHANGED <<broken, execVars, procVars, crashes, transients, cancels, decoms,
                   miscVars, cronVars>>

\* admin/cli.py:1599-1623, 1659-1682: processing rows of a worker id back to
\* pending without a retry bump.  Operator precondition: that worker is down.
Decommission(i) ==
    /\ decoms < MaxDecommissions
    /\ \A w \in Workers : Id(w) = i => ~alive[w]
    /\ LET M == {t \in Tasks : status[t] = "R" /\ owner[t] = i}
       IN /\ M # {}
          /\ SetRows(M, "P")
    /\ decoms' = decoms + 1
    /\ UNCHANGED <<retry, ready, broken, execVars, procVars, crashes, transients, cancels,
                   retryOps, miscVars, cronVars>>

\* ME:22968-23022 get_operation_status self-heal: read the children (done =
\* completed|failed only), then an unconditional UPDATE in a separate statement.
GetStatusRead(p) ==
    /\ EnableSelfHeal /\ p \in Parents /\ heal[p] = "none"
    /\ status[p] = "P"
    /\ \A k \in Children(p) : status[k] \in {"C", "F"}
    /\ heal' = [heal EXCEPT ![p] = IF \E k \in Children(p) : status[k] = "F" THEN "F" ELSE "C"]
    /\ UNCHANGED <<rowVars, execVars, procVars, budgetVars, rollupPending, doubleExec, cronVars>>

GetStatusWrite(p) ==
    /\ heal[p] # "none"
    /\ status' = [status EXCEPT ![p] = heal[p]]
    /\ heal' = [heal EXCEPT ![p] = "none"]
    /\ UNCHANGED <<owner, stale, retry, ready, broken, execVars, procVars, budgetVars,
                   rollupPending, doubleExec, cronVars>>

-----------------------------------------------------------------------------
(* Processes: crash, restart, recovery, shutdown *)

\* kill -9: executors and the open claim transaction (rolled back) are gone.
Crash(w) ==
    /\ alive[w] /\ crashes < MaxCrashes
    /\ crashes' = crashes + 1
    /\ alive' = [alive EXCEPT ![w] = FALSE]
    /\ shut' = [shut EXCEPT ![w] = "no"]
    /\ recov' = [recov EXCEPT ![w] = "done"]
    /\ ctx' = [ctx EXCEPT ![w] = {}]
    /\ ph' = [ph EXCEPT ![w] = [p \in Tasks |-> "idle"]]
    /\ grp' = [grp EXCEPT ![w] = [p \in Tasks |-> {}]]
    /\ rc' = [rc EXCEPT ![w] = [p \in Tasks |-> 0]]
    /\ UNCHANGED <<rowVars, transients, cancels, retryOps, decoms,
                   miscVars, cronVars>>

\* PO:1966-1993 run(): started_at = SELECT now(); recovery runs in the
\* background while the poll loop already claims.
Restart(w) ==
    /\ EnableRestart /\ ~alive[w]
    /\ alive' = [alive EXCEPT ![w] = TRUE]
    /\ stale' = [t \in Tasks |-> IF status[t] = "R" /\ owner[t] = Id(w) THEN TRUE ELSE stale[t]]
    /\ recov' = [recov EXCEPT ![w] = "own"]
    /\ UNCHANGED <<status, owner, retry, ready, broken, execVars, shut, budgetVars,
                   miscVars, cronVars>>

\* PO:1580-1664 _reclaim_own_processing_tasks(claimed_before=started_at),
\* called from recover_own_tasks PO:1666-1718.
RecoverOwn(w) ==
    /\ alive[w] /\ recov[w] = "own"
    /\ ReclaimOwn({t \in Tasks : status[t] = "R" /\ owner[t] = Id(w)
                                 /\ stale[t]})
    /\ recov' = [recov EXCEPT ![w] = "reconcile"]
    /\ UNCHANGED <<ready, broken, execVars, alive, shut, budgetVars,
                   miscVars, cronVars>>

\* PO:1837-1964 _reconcile_orphaned_parents; discovery OPS:133-162 and the locked
\* recheck PO:1909 treat only completed|failed children as finished (F11).
Reconcile(w) ==
    /\ alive[w] /\ recov[w] = "reconcile"
    /\ LET Cand == {p \in Parents : status[p] = "P"
                                    /\ \A k \in Children(p) : status[k] \in {"C", "F"}}
       IN status' = [x \in Tasks |->
                       IF x \in Cand
                       THEN IF Children(x) = {} \/ \E k \in Children(x) : status[k] = "F"
                            THEN "F" ELSE "C"
                       ELSE status[x]]
    /\ recov' = [recov EXCEPT ![w] = "done"]
    /\ UNCHANGED <<owner, stale, retry, ready, broken, execVars, alive, shut,
                   budgetVars, miscVars, cronVars>>

\* PO:2074-2085 begin_shutdown (SIGTERM hook http.py:4423): stop claiming.
Shutdown(w) ==
    /\ EnableShutdown /\ alive[w] /\ shut[w] = "no" /\ crashes < MaxCrashes
    /\ crashes' = crashes + 1
    /\ shut' = [shut EXCEPT ![w] = "drain"]
    /\ UNCHANGED <<rowVars, execVars, alive, recov, transients, cancels,
                   retryOps, decoms, miscVars, cronVars>>

\* PO:2100-2146: drain until in-flight = 0 or the timeout, then cancel what is
\* left.  An executor that is still inside its terminal write when cancelled is
\* not stopped by the 5 s wait (_CANCEL_DRAIN_TIMEOUT) and keeps going.
DrainEnd(w) ==
    /\ shut[w] = "drain" /\ ctx[w] = {}
    /\ LET Stop == {p \in Tasks : ph[w][p] \in {"pre", "body"}}
       IN /\ ph' = [ph EXCEPT ![w] = [p \in Tasks |-> IF p \in Stop THEN "idle" ELSE ph[w][p]]]
          /\ grp' = [grp EXCEPT ![w] = [p \in Tasks |-> IF p \in Stop THEN {} ELSE grp[w][p]]]
          /\ rc' = [rc EXCEPT ![w] = [p \in Tasks |-> IF p \in Stop THEN 0 ELSE rc[w][p]]]
    /\ shut' = [shut EXCEPT ![w] = "cancelled"]
    /\ recov' = [recov EXCEPT ![w] = "done"]
    /\ UNCHANGED <<rowVars, ctx, alive, budgetVars, miscVars, cronVars>>

\* PO:1720-1755 release_own_tasks: the same reclaim without a cutoff.
Release(w) ==
    /\ shut[w] = "cancelled"
    /\ ReclaimOwn({t \in Tasks : status[t] = "R" /\ owner[t] = Id(w)})
    /\ shut' = [shut EXCEPT ![w] = "released"]
    /\ UNCHANGED <<ready, broken, execVars, alive, recov, budgetVars,
                   miscVars, cronVars>>

Exit(w) ==
    /\ shut[w] = "released"
    /\ alive' = [alive EXCEPT ![w] = FALSE]
    /\ shut' = [shut EXCEPT ![w] = "no"]
    /\ ph' = [ph EXCEPT ![w] = [p \in Tasks |-> "idle"]]
    /\ grp' = [grp EXCEPT ![w] = [p \in Tasks |-> {}]]
    /\ rc' = [rc EXCEPT ![w] = [p \in Tasks |-> 0]]
    /\ UNCHANGED <<rowVars, ctx, recov, budgetVars, miscVars, cronVars>>

\* next_retry_at <= NOW() becomes true.
Tick(t) ==
    /\ status[t] = "P" /\ ~ready[t]
    /\ ready' = [ready EXCEPT ![t] = TRUE]
    /\ UNCHANGED <<status, owner, stale, retry, broken, execVars, procVars, budgetVars,
                   miscVars, cronVars>>

-----------------------------------------------------------------------------
(* Scheduled mental-model refresh (engine/maintenance.py:643-797), one model. *)
(* A fire brings new facts, so "stale" = a fire after the last refresh.      *)

Fire ==
    /\ fired < Fires
    /\ fired' = fired + 1
    /\ UNCHANGED <<rowVars, execVars, procVars, budgetVars, miscVars,
                   lastRef, snap, stage, refreshFor>>

InFlightRefresh == \E r \in RefreshTasks : status[r] \in {"P", "R"}

\* maintenance.py:664-709: mental_models_with_cron() (no pending/processing
\* refresh) and fired_since(refresh_cron, last_refreshed_at).
Discover(p) ==
    /\ stage[p] = "idle" /\ RefreshTasks # {}
    /\ fired > lastRef /\ ~InFlightRefresh
    /\ snap' = [snap EXCEPT ![p] = fired]
    /\ stage' = [stage EXCEPT ![p] = "disc"]
    /\ UNCHANGED <<rowVars, execVars, procVars, budgetVars, miscVars, fired, lastRef, refreshFor>>

\* maintenance.py:750-764: re-read the row, compute_mental_model_is_stale.
StaleCheck(p) ==
    /\ stage[p] = "disc"
    /\ stage' = [stage EXCEPT ![p] = IF lastRef < fired THEN "stale" ELSE "idle"]
    /\ UNCHANGED <<rowVars, execVars, procVars, budgetVars, miscVars, fired, lastRef, snap,
                   refreshFor>>

\* maintenance.py:771-778 -> ME:25019-25147 submit_async_refresh_mental_model:
\* dedupe_in_flight_payload_key with processing included, under the bank row
\* lock (ME:23924-23928, 24013-24065), serialization_key mental_model:<id>.
SubmitRefresh(p) ==
    /\ stage[p] = "stale"
    /\ stage' = [stage EXCEPT ![p] = "idle"]
    /\ IF InFlightRefresh
       THEN UNCHANGED <<status, refreshFor>>
       ELSE \E r \in RefreshTasks :
              /\ status[r] = "none"
              /\ \A u \in RefreshTasks : u < r => status[u] # "none"
              /\ status' = [status EXCEPT ![r] = "P"]
              /\ refreshFor' = [refreshFor EXCEPT ![r] = snap[p]]
    /\ UNCHANGED <<owner, stale, retry, ready, broken, execVars, procVars, budgetVars,
                   miscVars, fired, lastRef, snap>>

-----------------------------------------------------------------------------
Next ==
    \/ \E t \in Tasks : Submit(t) \/ Tick(t) \/ Cancel(t) \/ CancelRollup(t)
                        \/ CancelRollupLost(t) \/ RetryOp(t)
                        \/ GetStatusRead(t) \/ GetStatusWrite(t)
    \/ \E w \in Workers :
          \/ ClaimBegin(w) \/ ClaimCommit(w)
          \/ Crash(w) \/ Restart(w) \/ RecoverOwn(w) \/ Reconcile(w)
          \/ Shutdown(w) \/ DrainEnd(w) \/ Release(w) \/ Exit(w)
          \/ \E t \in Tasks : PreCheck(w, t) \/ Checkpoint(w, t) \/ BodyEnd(w, t)
                              \/ EngineTerminalThenRaise(w, t) \/ FinishWrite(w, t)
    \/ \E i \in Ids : Decommission(i)
    \/ Fire
    \/ \E p \in Procs : Discover(p) \/ StaleCheck(p) \/ SubmitRefresh(p)

\* Weak fairness on every action that is not a crash, an operator/API call, an
\* injected failure or ETTR.  Restart is fair when enabled (<>[]alive).
Fairness ==
    /\ \A w \in Workers :
          /\ WF_vars(ClaimBegin(w)) /\ WF_vars(ClaimCommit(w))
          /\ WF_vars(Restart(w)) /\ WF_vars(RecoverOwn(w)) /\ WF_vars(Reconcile(w))
          /\ WF_vars(DrainEnd(w)) /\ WF_vars(Release(w)) /\ WF_vars(Exit(w))
          /\ \A t \in Tasks : WF_vars(PreCheck(w, t)) /\ WF_vars(BodyEnd(w, t))
                              /\ WF_vars(FinishWrite(w, t))
    /\ \A t \in Tasks : WF_vars(Submit(t)) /\ WF_vars(Tick(t)) /\ WF_vars(CancelRollup(t))
                        /\ WF_vars(GetStatusRead(t)) /\ WF_vars(GetStatusWrite(t))
    /\ WF_vars(Fire)
    /\ \A p \in Procs : WF_vars(Discover(p)) /\ WF_vars(StaleCheck(p)) /\ WF_vars(SubmitRefresh(p))

Spec == Init /\ [][Next]_vars /\ Fairness

-----------------------------------------------------------------------------
(* FastSpec: Spec with Fairness in a form TLC checks per edge without        *)
(* ENABLED.  Used by the liveness configurations; the Q1*Lg configurations   *)
(* check the obligations below that make FastSpec + Liveness equal to        *)
(* Spec + Liveness (tla/MAPPING.md, "FastSpec").                             *)

\* Exact enabling conditions of the fair actions (FairGuards).
EnClaimBegin(w) ==
    /\ alive[w] /\ shut[w] = "no" /\ ctx[w] = {}
    /\ Cardinality({p \in Tasks : Active(w, p)}) < Slots
    /\ \E t \in Tasks : Claimable(t)
EnClaimCommit(w) == ctx[w] # {}
EnRestart(w) == EnableRestart /\ ~alive[w]
EnRecoverOwn(w) == alive[w] /\ recov[w] = "own"
EnReconcile(w) == alive[w] /\ recov[w] = "reconcile"
EnDrainEnd(w) == shut[w] = "drain" /\ ctx[w] = {}
EnRelease(w) == shut[w] = "cancelled"
EnExit(w) == shut[w] = "released"
EnPreCheck(w, t) == ph[w][t] = "pre"
EnBodyEnd(w, t) == ph[w][t] = "body"
EnFinishWrite(w, t) ==
    ph[w][t] \in {"tC", "tR", "tD", "tF"} /\ ~\E m \in grp[w][t] : Locked(m)
EnSubmit(t) ==
    /\ status[t] = "none" /\ Type(t) # "refresh" /\ Parent(t) = 0
    /\ \A u \in Tasks : (u < t /\ Parent(u) = 0 /\ Type(u) # "refresh") => status[u] # "none"
EnTick(t) == status[t] = "P" /\ ~ready[t]
EnCancelRollup(t) == t \in rollupPending
EnGetStatusRead(p) ==
    /\ EnableSelfHeal /\ p \in Parents /\ heal[p] = "none" /\ status[p] = "P"
    /\ \A k \in Children(p) : status[k] \in {"C", "F"}
EnGetStatusWrite(p) == heal[p] # "none"
EnFire == fired < Fires
EnDiscover(p) == stage[p] = "idle" /\ RefreshTasks # {} /\ fired > lastRef /\ ~InFlightRefresh
EnStaleCheck(p) == stage[p] = "disc"
EnSubmitRefresh(p) ==
    stage[p] = "stale" /\ (InFlightRefresh \/ \E r \in RefreshTasks : status[r] = "none")

\* Step predicates equal to their action wherever it is enabled (FairSteps).
StepClaimBegin(w) == ctx[w] = {} /\ ctx'[w] # {}
StepClaimCommit(w) == ctx[w] # {} /\ ctx'[w] = {} /\ alive'[w]
StepRestart(w) == ~alive[w] /\ alive'[w]
StepRecoverOwn(w) == recov[w] = "own" /\ recov'[w] = "reconcile"
StepReconcile(w) ==
    recov[w] = "reconcile" /\ recov'[w] = "done" /\ alive'[w] /\ shut'[w] = shut[w]
StepDrainEnd(w) == shut[w] = "drain" /\ shut'[w] = "cancelled"
StepRelease(w) == shut[w] = "cancelled" /\ shut'[w] = "released"
StepExit(w) == shut[w] = "released" /\ shut'[w] = "no" /\ crashes' = crashes
StepPreCheck(w, t) == ph[w][t] = "pre" /\ ph'[w][t] \in {"tC", "body"}
StepFinishWrite(w, t) ==
    ph[w][t] \in {"tC", "tR", "tD", "tF"} /\ ph'[w][t] = "idle" /\ alive'[w]
StepSubmit(t) == status[t] = "none" /\ status'[t] # "none"
StepTick(t) ==
    status[t] = "P" /\ ~ready[t] /\ ready'[t] /\ status'[t] = "P" /\ retryOps' = retryOps

\* Fair actions that the constants keep disabled get no conjunct (DroppedDisabled).
ShutWorkers == IF EnableShutdown THEN Workers ELSE {}
RollupTasks == {t \in Tasks : Parent(t) # 0}
HealTasks == IF EnableSelfHeal THEN Parents ELSE {}
FireOnce == IF Fires > 0 THEN {0} ELSE {}

\* Every non-stuttering step of Next changes stepVars (StepVarsCover).
stepVars == <<ph, status, ctx, ready, alive, shut, recov, rollupPending, heal, fired, stage>>

FastFairness ==
    /\ \A w \in Workers :
          /\ []<><<~EnClaimBegin(w) \/ StepClaimBegin(w)>>_stepVars
          /\ []<><<~EnClaimCommit(w) \/ StepClaimCommit(w)>>_stepVars
          /\ []<><<~EnRestart(w) \/ StepRestart(w)>>_stepVars
          /\ []<><<~EnRecoverOwn(w) \/ StepRecoverOwn(w)>>_stepVars
          /\ []<><<~EnReconcile(w) \/ StepReconcile(w)>>_stepVars
          /\ \A t \in Tasks :
                /\ []<><<~EnPreCheck(w, t) \/ StepPreCheck(w, t)>>_stepVars
                /\ []<><<~EnBodyEnd(w, t) \/ BodyEnd(w, t)>>_stepVars
                /\ []<><<~EnFinishWrite(w, t) \/ StepFinishWrite(w, t)>>_stepVars
    /\ \A w \in ShutWorkers :
          /\ []<><<~EnDrainEnd(w) \/ StepDrainEnd(w)>>_stepVars
          /\ []<><<~EnRelease(w) \/ StepRelease(w)>>_stepVars
          /\ []<><<~EnExit(w) \/ StepExit(w)>>_stepVars
    /\ \A t \in Tasks :
          /\ []<><<~EnSubmit(t) \/ StepSubmit(t)>>_stepVars
          /\ []<><<~EnTick(t) \/ StepTick(t)>>_stepVars
    /\ \A t \in RollupTasks : []<><<~EnCancelRollup(t) \/ CancelRollup(t)>>_stepVars
    /\ \A t \in HealTasks :
          /\ []<><<~EnGetStatusRead(t) \/ GetStatusRead(t)>>_stepVars
          /\ []<><<~EnGetStatusWrite(t) \/ GetStatusWrite(t)>>_stepVars
    /\ \A f \in FireOnce : []<><<~EnFire \/ Fire>>_stepVars
    /\ \A p \in Procs :
          /\ []<><<~EnDiscover(p) \/ Discover(p)>>_stepVars
          /\ []<><<~EnStaleCheck(p) \/ StaleCheck(p)>>_stepVars
          /\ []<><<~EnSubmitRefresh(p) \/ SubmitRefresh(p)>>_stepVars

FastSpec == Init /\ [][Next]_vars /\ FastFairness

\* Obligations, checked by Q1*Lg on the state space of the matching Q1*L.
FairGuards ==
    /\ \A w \in Workers :
          /\ EnClaimBegin(w) = ENABLED <<ClaimBegin(w)>>_vars
          /\ EnClaimCommit(w) = ENABLED <<ClaimCommit(w)>>_vars
          /\ EnRestart(w) = ENABLED <<Restart(w)>>_vars
          /\ EnRecoverOwn(w) = ENABLED <<RecoverOwn(w)>>_vars
          /\ EnReconcile(w) = ENABLED <<Reconcile(w)>>_vars
          /\ EnDrainEnd(w) = ENABLED <<DrainEnd(w)>>_vars
          /\ EnRelease(w) = ENABLED <<Release(w)>>_vars
          /\ EnExit(w) = ENABLED <<Exit(w)>>_vars
          /\ \A t \in Tasks :
                /\ EnPreCheck(w, t) = ENABLED <<PreCheck(w, t)>>_vars
                /\ EnBodyEnd(w, t) = ENABLED <<BodyEnd(w, t)>>_vars
                /\ EnFinishWrite(w, t) = ENABLED <<FinishWrite(w, t)>>_vars
    /\ \A t \in Tasks :
          /\ EnSubmit(t) = ENABLED <<Submit(t)>>_vars
          /\ EnTick(t) = ENABLED <<Tick(t)>>_vars
          /\ EnCancelRollup(t) = ENABLED <<CancelRollup(t)>>_vars
          /\ EnGetStatusRead(t) = ENABLED <<GetStatusRead(t)>>_vars
          /\ EnGetStatusWrite(t) = ENABLED <<GetStatusWrite(t)>>_vars
    /\ EnFire = ENABLED <<Fire>>_vars
    /\ \A p \in Procs :
          /\ EnDiscover(p) = ENABLED <<Discover(p)>>_vars
          /\ EnStaleCheck(p) = ENABLED <<StaleCheck(p)>>_vars
          /\ EnSubmitRefresh(p) = ENABLED <<SubmitRefresh(p)>>_vars

DroppedDisabled ==
    /\ \A w \in Workers \ ShutWorkers : ~EnDrainEnd(w) /\ ~EnRelease(w) /\ ~EnExit(w)
    /\ \A t \in Tasks \ RollupTasks : ~EnCancelRollup(t)
    /\ \A t \in Tasks \ HealTasks : ~EnGetStatusRead(t) /\ ~EnGetStatusWrite(t)
    /\ FireOnce = {} => ~EnFire

Quiescent ==
    /\ \A w \in Workers :
          /\ ~EnClaimBegin(w) /\ ~EnClaimCommit(w) /\ ~EnRestart(w) /\ ~EnRecoverOwn(w)
          /\ ~EnReconcile(w) /\ ~EnDrainEnd(w) /\ ~EnRelease(w) /\ ~EnExit(w)
          /\ \A t \in Tasks : ~EnPreCheck(w, t) /\ ~EnBodyEnd(w, t) /\ ~EnFinishWrite(w, t)
    /\ \A t \in Tasks : ~EnSubmit(t) /\ ~EnTick(t) /\ ~EnCancelRollup(t)
                        /\ ~EnGetStatusRead(t) /\ ~EnGetStatusWrite(t)
    /\ ~EnFire
    /\ \A p \in Procs : ~EnDiscover(p) /\ ~EnStaleCheck(p) /\ ~EnSubmitRefresh(p)

\* A behaviour that stutters forever is fair under Fairness only in a quiescent state.
DoneAtQuiescence == Quiescent => \A t \in Tasks : status[t] \in Done

StepVarsCover == [][stepVars' = stepVars => vars' = vars]_vars

FairSteps ==
    [][/\ \A w \in Workers :
             /\ EnClaimBegin(w) => (ClaimBegin(w) <=> StepClaimBegin(w))
             /\ EnClaimCommit(w) => (ClaimCommit(w) <=> StepClaimCommit(w))
             /\ EnRestart(w) => (Restart(w) <=> StepRestart(w))
             /\ EnRecoverOwn(w) => (RecoverOwn(w) <=> StepRecoverOwn(w))
             /\ EnReconcile(w) => (Reconcile(w) <=> StepReconcile(w))
             /\ EnDrainEnd(w) => (DrainEnd(w) <=> StepDrainEnd(w))
             /\ EnRelease(w) => (Release(w) <=> StepRelease(w))
             /\ EnExit(w) => (Exit(w) <=> StepExit(w))
             /\ \A t \in Tasks :
                   /\ EnPreCheck(w, t) => (PreCheck(w, t) <=> StepPreCheck(w, t))
                   /\ EnFinishWrite(w, t) => (FinishWrite(w, t) <=> StepFinishWrite(w, t))
       /\ \A t \in Tasks :
             /\ EnSubmit(t) => (Submit(t) <=> StepSubmit(t))
             /\ EnTick(t) => (Tick(t) <=> StepTick(t))]_vars

\* Worker symmetry: only for safety configurations with distinct worker ids.
WorkerSym == Permutations(Workers)

-----------------------------------------------------------------------------
(* Properties (07 sec. 13) *)

\* No row is executed by two executors at once (F6, shutdown drain).
NoDoubleExecution == ~doubleExec

\* One processing claim per key / per bank (I3/I4): a claim never commits a row
\* while a peer of another claim is processing (fold members share one claim).
KeySerial == "key" \notin broken
BankSerial == "bank" \notin broken

\* The same, counted over executors still doing the work (F2).
ExecsWith(P(_)) == {<<w, p>> \in Workers \X Tasks :
                      ph[w][p] \in {"pre", "body"} /\ \E m \in grp[w][p] : P(m)}
KeySerialRunning ==
    \A k \in {KeyOf(t) : t \in {x \in Tasks : Keyed(x)}} :
        Cardinality(ExecsWith(LAMBDA m : KeyOf(m) = k)) <= 1
BankSerialRunning == Cardinality(ExecsWith(LAMBDA m : BankSer(m))) <= 1

OwnedProcessing == \A t \in Tasks : status[t] = "R" => owner[t] # None

RetryBound ==
    \A t \in Tasks :
        /\ Type(t) \in {"retain", "refresh"} => retry[t] <= MaxRetries + crashes
        /\ Type(t) = "webhook" => retry[t] <= (WebhookMax - 1) + crashes

CancelledStays ==
    [][\A t \in Tasks : status[t] = "X" =>
          (status'[t] = "X" \/ (status'[t] = "P" /\ retryOps' = retryOps + 1))]_vars

CancelledNeverClaimed == [][\A t \in Tasks : status[t] = "X" => status'[t] # "R"]_vars

\* 07 sec. 6 allowed set; starred transitions only for payload-less parents.
AllowedAll == {<<"none", "P">>, <<"none", "dd">>, <<"P", "R">>, <<"P", "X">>,
               <<"R", "C">>, <<"R", "F">>, <<"R", "P">>, <<"R", "X">>,
               <<"F", "P">>, <<"X", "P">>}
AllowedParent == {<<"P", "C">>, <<"P", "F">>, <<"F", "C">>, <<"F", "F">>, <<"C", "C">>}
AllowedTransitions ==
    [][\A t \in Tasks : status'[t] # status[t] =>
          <<status[t], status'[t]>> \in (IF Payload(t) THEN AllowedAll
                                         ELSE AllowedAll \cup AllowedParent)]_vars

\* F3: an older same-key append that is pending starts before a newer one.
KeyFIFO ==
    [][\A t \in Tasks : (Keyed(t) /\ Type(t) = "retain" /\ status[t] = "P" /\ status'[t] = "R"
                         /\ \E w \in Workers : ctx'[w] = {} /\ \E e \in ctx[w] : e[1] = t)
          => ~\E u \in Tasks : u < t /\ Type(u) = "retain" /\ KeyOf(u) = KeyOf(t)
                               /\ status'[u] = "P"]_vars

\* Every submitted operation ends terminal (needs restart: F5).
Liveness == \A t \in Tasks : <>[](status[t] \in Done)

\* I9 at quiescence: a parent whose children are all done is terminal (F11).
ChildrenDone(p) == \A k \in Children(p) : status[k] \in {"C", "F", "X"}
NoStrandedParent == \A p \in Parents : <>[](ChildrenDone(p) => status[p] \in {"C", "F", "X"})

\* F7: never two concurrent refreshes of one model; at most one run per fire.
CronNoConcurrent == Cardinality({r \in RefreshTasks : status[r] = "R"}) <= 1
CronOnePerFire == \A f \in 1..Fires : Cardinality({r \in RefreshTasks : refreshFor[r] = f}) <= 1

=============================================================================
