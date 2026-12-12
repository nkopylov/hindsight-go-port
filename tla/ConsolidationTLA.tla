--------------------------- MODULE ConsolidationTLA ---------------------------
(***************************************************************************)
(* Observation writes of Hindsight 1.3.0 consolidation, modelled from the  *)
(* Python code (reference/hindsight-api-slim/hindsight_api @ 47831d5).     *)
(* CON = engine/consolidation/consolidator.py, PGC = engine/memories/pg/   *)
(* consolidation.py, PGW = engine/memories/pg/writes.py, PGD = engine/     *)
(* memories/pg/documents.py, ME = engine/memory_engine.py.                 *)
(* One LLM batch holds one fact.  Row locks of one statement are taken one *)
(* row per step in id order; data changes of a transaction become visible *)
(* at its commit step.  tla/MAPPING.md lists every action with its code    *)
(* reference and the abstractions taken.                                   *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, Sequences, TLC

CONSTANTS
    Shape,        \* which facts, observations and jobs (see JobFacts)
    Parallelism,  \* consolidation_llm_parallelism
    MaxCancels,   \* cancels of a running job; each opens the F2 window for the next job
    Deleter,      \* TRUE: one delete_document transaction on a nondeterministic document
    Editor        \* TRUE: one retag transaction that moves the last fact's scopes

-----------------------------------------------------------------------------
(* Setups.  Fact 1 is the consolidated source of observation 1; the other  *)
(* facts are pending.  ScopeOf(f) is the tag set a fact writes and recalls *)
(* under: the fact's tags in combined mode, its declared scope in scope    *)
(* mode, {} under `shared` (CON:583 _resolve_write_scopes).               *)
NF == CASE Shape = "scopes2" -> 3
        [] Shape = "tags3"   -> 4
        [] Shape = "shared"  -> 3
        [] Shape = "jobs2"   -> 3
        [] Shape = "delete"  -> 2

Facts == 1..NF
Docs == Facts                       \* one document per fact
DocOf(f) == f

ScopeOf(f) ==
    CASE Shape = "scopes2" -> << {"a", "b"}, {"a"}, {"a", "b"} >>[f]
      [] Shape = "tags3"   -> << {"a", "b"}, {"a"}, {"a", "b"}, {"b"} >>[f]
      [] OTHER             -> {}

\* Each job's fetch candidates in created_at order (engine/memories/pg/reads.py:366 ORDER BY created_at).
JobFacts ==
    CASE Shape = "scopes2" -> << <<2, 3>> >>
      [] Shape = "tags3"   -> << <<2, 3, 4>> >>
      [] Shape = "shared"  -> << <<2, 3>> >>
      [] Shape = "jobs2"   -> << <<2, 3>>, <<2, 3>> >>
      [] Shape = "delete"  -> << <<2>> >>

NJ == Len(JobFacts)
Jobs == 1..NJ

RECURSIVE Dedup(_, _)
Dedup(s, seen) ==
    IF s = <<>> THEN <<>>
    ELSE IF Head(s) \in seen THEN Dedup(Tail(s), seen)
    ELSE <<Head(s)>> \o Dedup(Tail(s), seen \cup {Head(s)})

\* Groups of a job, first-seen order (CON:2040-2062 group by _consolidation_batch_key).
Keys(j) == Dedup([i \in 1..Len(JobFacts[j]) |-> ScopeOf(JobFacts[j][i])], {})

RECURSIVE RL(_)
RL(j) == IF j > NJ THEN <<>> ELSE [k \in 1..Len(Keys(j)) |-> <<j, Keys(j)[k]>>] \o RL(j + 1)
RunnerList == RL(1)

NR == Len(RunnerList)
Runners == 1..NR                    \* one runner per (job, group)
RJob(r) == RunnerList[r][1]
RKey(r) == RunnerList[r][2]
RFacts(r) == SelectSeq(JobFacts[RJob(r)], LAMBDA f : ScopeOf(f) = RKey(r))
RunnersOf(j) == {r \in Runners : RJob(r) = j}
PrevRunner(r) == IF r > 1 /\ RJob(r - 1) = RJob(r) THEN r - 1 ELSE 0

RECURSIVE SumLen(_)
SumLen(j) == IF j > NJ THEN 0 ELSE Len(JobFacts[j]) + SumLen(j + 1)
NO == 1 + SumLen(1)                 \* observation 1 plus one slot per possible create
Obs == 1..NO
Row(o) == NF + o                    \* row id of an observation; facts are rows 1..NF

DelP == NR + 1
EdP == NR + 2
EF == NF                            \* the fact the Editor retags
Procs == Runners \cup (IF Deleter THEN {DelP} ELSE {}) \cup (IF Editor THEN {EdP} ELSE {})

\* recall with tags = scope: tags_match "all_strict" (tags @> scope, untagged excluded),
\* empty scope: tags_match "any" (CON:334).
Covers(otags, scope) == scope = {} \/ scope \subseteq otags

-----------------------------------------------------------------------------
(* Locks.  A resource is <<kind, id>>.  Row and document modes follow      *)
(* PostgreSQL's row-lock table; "X" is an asyncio.Lock (scope mutex).      *)
Bank == <<"bank", 0>>
ConflictPairs == {<<"KS", "U">>, <<"S", "NK">>, <<"S", "U">>, <<"NK", "NK">>,
                  <<"NK", "U">>, <<"U", "U">>, <<"X", "X">>}
Conflict(a, b) == <<a, b>> \in ConflictPairs \/ <<b, a>> \in ConflictPairs

RECURSIVE Ascending(_)
Ascending(S) ==
    IF S = {} THEN <<>>
    ELSE LET m == CHOOSE x \in S : \A y \in S : x <= y IN <<m>> \o Ascending(S \ {m})

Reqs(kind, S, mode) == LET s == Ascending(S) IN [i \in 1..Len(s) |-> <<<<kind, s[i]>>, mode>>]

VARIABLES
    pc, lq, locks, semH,
    jst, todo, fver, par, cancelled, cancels,
    mine, bi, pool, snap, act, stopped,
    alive, stamped, ver, ex, used, src, proof, otags, bscope, born, cited,
    dDoc, dU, dA, dC, eA, eC

procVars == <<pc, lq, locks, semH>>
jobVars  == <<jst, todo, fver, par, cancelled, cancels>>
runVars  == <<mine, bi, pool, snap, act, stopped>>
dataVars == <<alive, stamped, ver, ex, used, src, proof, otags, bscope, born, cited>>
txVars   == <<dDoc, dU, dA, dC, eA, eC>>
vars == <<procVars, jobVars, runVars, dataVars, txVars>>

RowLive(i) == IF i <= NF THEN alive[i] ELSE ex[i - NF]
ResLive(res) ==
    CASE res[1] = "row" -> RowLive(res[2])
      [] res[1] = "doc" -> alive[res[2]]
      [] OTHER          -> TRUE

Blocked(p, req) == \E l \in locks : l[1] # p /\ l[2] = req[1] /\ Conflict(l[3], req[2])
Release(p) == {l \in locks : l[1] # p}
ReleaseDb(p) == {l \in locks : l[1] # p \/ l[2][1] = "scope"}

Sources(A) == UNION {src[o] : o \in A}
Citing(F) == {o \in Obs : ex[o] /\ src[o] \cap F # {}}

LockPhases == {"scope", "lock", "dlock1", "dlock2", "dlock3", "elock1", "elock2"}

TypeOK ==
    /\ pc \in [Procs -> STRING]
    /\ alive \in [Facts -> BOOLEAN]
    /\ stamped \in [Facts -> BOOLEAN]
    /\ ex \in [Obs -> BOOLEAN]
    /\ \A o \in Obs : ex[o] => used[o]
    /\ src \in [Obs -> SUBSET Facts]
    /\ proof \in [Obs -> Nat]
    /\ cited \in [Facts -> SUBSET Obs]
    /\ \A j \in Jobs : Cardinality(semH[j]) <= Parallelism

Init ==
    /\ pc = [p \in Procs |-> "idle"]
    /\ lq = [p \in Procs |-> <<>>]
    /\ locks = {}
    /\ semH = [j \in Jobs |-> {}]
    /\ jst = [j \in Jobs |-> "idle"]
    /\ todo = [j \in Jobs |-> {}]
    /\ fver = [j \in Jobs |-> [f \in Facts |-> 0]]
    /\ par = [j \in Jobs |-> FALSE]
    /\ cancelled = [j \in Jobs |-> FALSE]
    /\ cancels = 0
    /\ mine = [r \in Runners |-> <<>>]
    /\ bi = [r \in Runners |-> 1]
    /\ pool = [r \in Runners |-> {}]
    /\ snap = [r \in Runners |-> [o \in Obs |-> {}]]
    /\ act = [r \in Runners |-> <<"none", 0>>]
    /\ stopped = [r \in Runners |-> FALSE]
    /\ alive = [f \in Facts |-> TRUE]
    /\ stamped = [f \in Facts |-> f = 1]
    /\ ver = [f \in Facts |-> 0]
    /\ ex = [o \in Obs |-> o = 1]
    /\ used = [o \in Obs |-> o = 1]
    /\ src = [o \in Obs |-> IF o = 1 THEN {1} ELSE {}]
    /\ proof = [o \in Obs |-> IF o = 1 THEN 1 ELSE 0]
    /\ otags = [o \in Obs |-> IF o = 1 THEN ScopeOf(1) ELSE {}]
    /\ bscope = [o \in Obs |-> IF o = 1 THEN ScopeOf(1) ELSE {}]
    /\ born = [o \in Obs |-> IF o = 1 THEN {1} ELSE {}]
    /\ cited = [f \in Facts |-> IF f = 1 THEN {1} ELSE {}]
    /\ dDoc = 0 /\ dU = {} /\ dA = {} /\ dC = {} /\ eA = {} /\ eC = {}

-----------------------------------------------------------------------------
(* Generic lock step: take the head request of lq, or skip it when its row *)
(* or document is gone (a committed delete; SELECT ... FOR ... returns     *)
(* only live rows).  The phase advances in the action that empties lq.    *)
Acquire(p) ==
    /\ pc[p] \in LockPhases
    /\ lq[p] # <<>>
    /\ LET req == Head(lq[p]) IN
         IF ResLive(req[1])
         THEN /\ ~Blocked(p, req)
              /\ locks' = locks \cup {<<p, req[1], req[2]>>}
         ELSE UNCHANGED locks
    /\ lq' = [lq EXCEPT ![p] = Tail(lq[p])]
    /\ UNCHANGED <<pc, semH, jobVars, runVars, dataVars, txVars>>

-----------------------------------------------------------------------------
(* Job: claim, fetch, cancel.  A later job of the bank may start only when *)
(* every earlier one is finished or cancelled: the bank predicate counts   *)
(* only processing peers (engine/db/ops.py:157-255), so a cancel frees the *)
(* bank while the run continues to its next checkpoint (07 F2, QueueTLA Q2b). *)
JobFinished(j) == jst[j] = "run" /\ \A r \in RunnersOf(j) : pc[r] = "done"

\* CON:2010-2030 _fetch_unconsolidated_rows: consolidated_at IS NULL, updated_at as read.
Fetch(j) ==
    /\ jst[j] = "idle"
    /\ \A k \in Jobs : k < j => (JobFinished(k) \/ (jst[k] = "run" /\ cancelled[k]))
    /\ LET T == {f \in Facts : alive[f] /\ ~stamped[f]} \cap {JobFacts[j][i] : i \in 1..Len(JobFacts[j])}
           M == [r \in RunnersOf(j) |-> SelectSeq(RFacts(r), LAMBDA f : f \in T)]
           G == {r \in RunnersOf(j) : M[r] # <<>>}
       IN /\ todo' = [todo EXCEPT ![j] = T]
          /\ fver' = [fver EXCEPT ![j] = ver]
          /\ mine' = [r \in Runners |-> IF r \in RunnersOf(j) THEN M[r] ELSE mine[r]]
          \* CON:2410 parallel dispatch only with parallelism > 1 and more than one group
          /\ par' = [par EXCEPT ![j] = Parallelism > 1 /\ Cardinality(G) > 1]
    /\ jst' = [jst EXCEPT ![j] = "run"]
    /\ UNCHANGED <<procVars, cancelled, cancels, bi, pool, snap, act, stopped, dataVars, txVars>>

\* ME:23079-23162 cancel_operation of the processing row
Cancel(j) ==
    /\ j < NJ
    /\ cancels < MaxCancels
    /\ jst[j] = "run" /\ ~JobFinished(j) /\ ~cancelled[j]
    /\ cancelled' = [cancelled EXCEPT ![j] = TRUE]
    /\ cancels' = cancels + 1
    /\ UNCHANGED <<procVars, jst, todo, fver, par, runVars, dataVars, txVars>>

-----------------------------------------------------------------------------
(* Runner: one tag group of a job.                                         *)
\* CON:2410-2441: parallel groups take the semaphore, then their scope locks in
\* _scope_sort_key order; serial groups run one after another and stop after a cancelled one.
Start(r) ==
    /\ pc[r] = "idle"
    /\ jst[RJob(r)] = "run"
    /\ LET q == PrevRunner(r) IN
         CASE par[RJob(r)] /\ mine[r] = <<>> ->
                pc' = [pc EXCEPT ![r] = "done"] /\ UNCHANGED stopped
           [] par[RJob(r)] ->
                pc' = [pc EXCEPT ![r] = "sem"] /\ UNCHANGED stopped
           [] q # 0 /\ pc[q] # "done" ->
                FALSE
           [] q # 0 /\ stopped[q] ->
                pc' = [pc EXCEPT ![r] = "done"] /\ stopped' = [stopped EXCEPT ![r] = TRUE]
           [] mine[r] = <<>> ->
                pc' = [pc EXCEPT ![r] = "done"] /\ UNCHANGED stopped
           [] OTHER ->
                pc' = [pc EXCEPT ![r] = "next"] /\ UNCHANGED stopped
    /\ UNCHANGED <<lq, locks, semH, jobVars, mine, bi, pool, snap, act, dataVars, txVars>>

SemAcquire(r) ==
    /\ pc[r] = "sem"
    /\ Cardinality(semH[RJob(r)]) < Parallelism
    /\ semH' = [semH EXCEPT ![RJob(r)] = @ \cup {r}]
    /\ pc' = [pc EXCEPT ![r] = "scope"]
    /\ lq' = [lq EXCEPT ![r] = << << <<"scope", r>>, "X" >> >>]
    /\ UNCHANGED <<locks, jobVars, runVars, dataVars, txVars>>

ScopesHeld(r) ==
    /\ pc[r] = "scope" /\ lq[r] = <<>>
    /\ pc' = [pc EXCEPT ![r] = "next"]
    /\ UNCHANGED <<lq, locks, semH, jobVars, runVars, dataVars, txVars>>

\* CON:2395-2406 _process_tag_group: batches of a group run serially.
Next_(r) ==
    /\ pc[r] = "next"
    /\ IF bi[r] > Len(mine[r])
       THEN /\ pc' = [pc EXCEPT ![r] = "done"]
            /\ locks' = Release(r)
            /\ semH' = [semH EXCEPT ![RJob(r)] = @ \ {r}]
       ELSE /\ pc' = [pc EXCEPT ![r] = "read"]
            /\ UNCHANGED <<locks, semH>>
    /\ UNCHANGED <<lq, jobVars, runVars, dataVars, txVars>>

\* CON:2717-2808 _process_memory_batch: one recall per fact (CON:3730 _find_related_observations);
\* the snapshot carries each observation's source_fact_ids as read.
Read(r) ==
    /\ pc[r] = "read"
    /\ LET f == mine[r][bi[r]]
           P == {o \in Obs : ex[o] /\ Covers(otags[o], ScopeOf(f))}
       IN /\ pool' = [pool EXCEPT ![r] = P]
          /\ snap' = [snap EXCEPT ![r] = [o \in Obs |-> IF o \in P THEN src[o] ELSE {}]]
    /\ pc' = [pc EXCEPT ![r] = "llm"]
    /\ UNCHANGED <<lq, locks, semH, jobVars, mine, bi, act, stopped, dataVars, txVars>>

\* CON:3957-4188 the LLM answers: update one pool observation or create one.  Then
\* PGC:66-109 lock_consolidation_write_set: get_memories on the touched observations
\* (no lock), documents of every touched memory ORDER BY d.id FOR SHARE, then the
\* memories ORDER BY id FOR NO KEY UPDATE; then bank_life.py:71 assert_job_bank_alive
\* (FOR KEY SHARE on the bank row, bank_life.py:39).
LLM(r) ==
    /\ pc[r] = "llm"
    /\ \E a \in {<<"create", 0>>} \cup {<<"update", o>> : o \in pool[r]} :
         LET f == mine[r][bi[r]]
             T == IF a[1] = "update" /\ ex[a[2]] THEN {a[2]} ELSE {}
             U == {f} \cup Sources(T)
             D == {DocOf(x) : x \in {y \in U : alive[y]}}
             R == U \cup {Row(o) : o \in T}
         IN /\ act' = [act EXCEPT ![r] = a]
            /\ lq' = [lq EXCEPT ![r] = Reqs("doc", D, "S") \o Reqs("row", R, "NK") \o << <<Bank, "KS">> >>]
    /\ pc' = [pc EXCEPT ![r] = "lock"]
    /\ UNCHANGED <<locks, semH, jobVars, mine, bi, pool, snap, stopped, dataVars, txVars>>

LockDone(r) ==
    /\ pc[r] = "lock" /\ lq[r] = <<>>
    /\ pc' = [pc EXCEPT ![r] = "write"]
    /\ UNCHANGED <<lq, locks, semH, jobVars, runVars, dataVars, txVars>>

\* CON:3127-3264, one transaction under the write set:
\*  CON:3149-3157 + CON:730 _sources_changed_since_read: an edited fact drops the whole response;
\*  update CON:3420-3500 _apply_update_action: liveness FOR SHARE (CON:3455), lock_observation_tags
\*    (gone -> skip, CON:3468-3472), source ids = snapshot source_fact_ids + live (CON:3484-3485),
\*    PGC:269 rewrite_observation sets proof_count = len(source ids);
\*  create CON:4191-4240 _apply_create_observation: liveness (CON:4226-4229), PGC:320 insert,
\*    proof_count = len(live);
\*  CON:3254-3262 mark_consolidated(stamp_ids): every batch fact, whether or not its action wrote.
Write(r) ==
    /\ pc[r] = "write"
    /\ LET j == RJob(r)
           f == mine[r][bi[r]]
           a == act[r]
           stale == ver[f] # fver[j][f]
           doUpd == ~stale /\ a[1] = "update" /\ alive[f] /\ ex[a[2]]
           doNew == ~stale /\ a[1] = "create" /\ alive[f]
           n == CHOOSE o \in Obs : ~used[o] /\ \A o2 \in Obs : ~used[o2] => o <= o2
           t == IF doUpd THEN a[2] ELSE n
           S == snap[r][a[2]] \cup {f}
       IN /\ IF doUpd
             THEN /\ src' = [src EXCEPT ![t] = S]
                  /\ proof' = [proof EXCEPT ![t] = Cardinality(S)]
                  /\ otags' = [otags EXCEPT ![t] = @ \cup ScopeOf(f)]
                  /\ cited' = [cited EXCEPT ![f] = @ \cup {t}]
                  /\ UNCHANGED <<ex, used, bscope, born>>
             ELSE IF doNew
             THEN /\ ex' = [ex EXCEPT ![t] = TRUE]
                  /\ used' = [used EXCEPT ![t] = TRUE]
                  /\ src' = [src EXCEPT ![t] = {f}]
                  /\ proof' = [proof EXCEPT ![t] = 1]
                  /\ otags' = [otags EXCEPT ![t] = ScopeOf(f)]
                  /\ bscope' = [bscope EXCEPT ![t] = ScopeOf(f)]
                  /\ born' = [born EXCEPT ![t] = {f}]
                  /\ cited' = [cited EXCEPT ![f] = @ \cup {t}]
             ELSE UNCHANGED <<ex, used, src, proof, otags, bscope, born, cited>>
          /\ stamped' = IF ~stale /\ alive[f] THEN [stamped EXCEPT ![f] = TRUE] ELSE stamped
    /\ locks' = ReleaseDb(r)
    /\ pc' = [pc EXCEPT ![r] = "check"]
    /\ UNCHANGED <<lq, semH, jobVars, runVars, alive, ver, txVars>>

\* CON:2275-2278 _check_op_alive after each LLM batch; a cancelled job stops its group.
Check(r) ==
    /\ pc[r] = "check"
    /\ IF cancelled[RJob(r)]
       THEN /\ pc' = [pc EXCEPT ![r] = "done"]
            /\ stopped' = [stopped EXCEPT ![r] = TRUE]
            /\ locks' = Release(r)
            /\ semH' = [semH EXCEPT ![RJob(r)] = @ \ {r}]
            /\ UNCHANGED bi
       ELSE /\ pc' = [pc EXCEPT ![r] = "next"]
            /\ bi' = [bi EXCEPT ![r] = @ + 1]
            /\ UNCHANGED <<stopped, locks, semH>>
    /\ UNCHANGED <<lq, jobVars, mine, pool, snap, act, dataVars, txVars>>

-----------------------------------------------------------------------------
(* delete_document (ME:11783-11972), one transaction:                      *)
(*  ME:11842-11845 bank row FOR NO KEY UPDATE; ME:11852 lock_document_row  *)
(*  (pg/retain.py:139 FOR UPDATE); ME:11864-11865 sweep #1; ME:11878       *)
(*  cascade; ME:11906-11907 sweep #2.  A sweep (PGW:243-355) reads the     *)
(*  observations citing the facts, locks facts, observations and co-sources *)
(*  ORDER BY id FOR NO KEY UPDATE (PGW:308-315), deletes the observations  *)
(*  and their history (PGW:319-331), requeues the co-sources (PGW:341-349).*)
DelStart ==
    /\ Deleter /\ pc[DelP] = "idle"
    /\ \E d \in Docs :
         /\ dDoc' = d
         /\ lq' = [lq EXCEPT ![DelP] = << <<Bank, "NK">>, << <<"doc", d>>, "U" >> >>]
    /\ pc' = [pc EXCEPT ![DelP] = "dlock1"]
    /\ UNCHANGED <<locks, semH, jobVars, runVars, dataVars, dU, dA, dC, eA, eC>>

DelSweep1 ==
    /\ Deleter /\ pc[DelP] = "dlock1" /\ lq[DelP] = <<>>
    /\ IF alive[dDoc]
       THEN LET U == {f \in Facts : DocOf(f) = dDoc /\ alive[f]}
                A == Citing(U)
                C == Sources(A) \ U
            IN /\ dU' = U /\ dA' = A /\ dC' = C
               /\ lq' = [lq EXCEPT ![DelP] = Reqs("row", U \cup C \cup {Row(o) : o \in A}, "NK")]
               /\ pc' = [pc EXCEPT ![DelP] = "dlock2"]
       ELSE \* the document is gone: nothing to delete
            /\ pc' = [pc EXCEPT ![DelP] = "dcommit"]
            /\ UNCHANGED <<lq, dU, dA, dC>>
    /\ UNCHANGED <<locks, semH, jobVars, runVars, dataVars, dDoc, eA, eC>>

\* Sweep #2 reads with the transaction's own writes: sweep #1's observations are gone.
DelSweep2 ==
    /\ Deleter /\ pc[DelP] = "dlock2" /\ lq[DelP] = <<>>
    /\ LET A2 == Citing(dU) \ dA
           C2 == Sources(A2) \ dU
       IN /\ dA' = dA \cup A2 /\ dC' = dC \cup C2
          /\ lq' = [lq EXCEPT ![DelP] = Reqs("row", C2 \cup {Row(o) : o \in A2}, "NK")]
    /\ pc' = [pc EXCEPT ![DelP] = "dlock3"]
    /\ UNCHANGED <<locks, semH, jobVars, runVars, dataVars, dDoc, dU, eA, eC>>

DelReady ==
    /\ Deleter /\ pc[DelP] = "dlock3" /\ lq[DelP] = <<>>
    /\ pc' = [pc EXCEPT ![DelP] = "dcommit"]
    /\ UNCHANGED <<lq, locks, semH, jobVars, runVars, dataVars, txVars>>

DelCommit ==
    /\ Deleter /\ pc[DelP] = "dcommit"
    /\ ex' = [o \in Obs |-> ex[o] /\ o \notin dA]
    /\ src' = [o \in Obs |-> IF o \in dA THEN {} ELSE src[o]]
    /\ proof' = [o \in Obs |-> IF o \in dA THEN 0 ELSE proof[o]]
    /\ stamped' = [f \in Facts |-> IF f \in dC \ dU THEN FALSE ELSE stamped[f]]
    /\ alive' = [f \in Facts |-> alive[f] /\ f \notin dU]
    /\ locks' = Release(DelP)
    /\ pc' = [pc EXCEPT ![DelP] = "done"]
    /\ UNCHANGED <<lq, semH, jobVars, runVars, ver, used, otags, bscope, born, cited, txVars>>

-----------------------------------------------------------------------------
(* Retag of the last fact's document that moves its scopes (ME:11974-12192 *)
(* update_document -> PGD:433-560 retag_document_memories): the document   *)
(* row FOR NO KEY UPDATE (PGD:345-356 current_document_tags), a sweep with *)
(* the moved unit (PGW:243), tags with updated_at = now() (PGD:518-523),   *)
(* consolidated_at = NULL on the moved unit (PGD:548-560).                 *)
EdStart ==
    /\ Editor /\ pc[EdP] = "idle"
    /\ lq' = [lq EXCEPT ![EdP] = << << <<"doc", DocOf(EF)>>, "NK" >> >>]
    /\ pc' = [pc EXCEPT ![EdP] = "elock1"]
    /\ UNCHANGED <<locks, semH, jobVars, runVars, dataVars, txVars>>

EdSweep ==
    /\ Editor /\ pc[EdP] = "elock1" /\ lq[EdP] = <<>>
    /\ IF alive[EF]
       THEN LET A == Citing({EF})
                C == Sources(A) \ {EF}
            IN /\ eA' = A /\ eC' = C
               /\ lq' = [lq EXCEPT ![EdP] = Reqs("row", {EF} \cup C \cup {Row(o) : o \in A}, "NK")]
               /\ pc' = [pc EXCEPT ![EdP] = "elock2"]
       ELSE \* document not found: update_document returns False
            /\ pc' = [pc EXCEPT ![EdP] = "ecommit"]
            /\ UNCHANGED <<lq, eA, eC>>
    /\ UNCHANGED <<locks, semH, jobVars, runVars, dataVars, dDoc, dU, dA, dC>>

EdReady ==
    /\ Editor /\ pc[EdP] = "elock2" /\ lq[EdP] = <<>>
    /\ pc' = [pc EXCEPT ![EdP] = "ecommit"]
    /\ UNCHANGED <<lq, locks, semH, jobVars, runVars, dataVars, txVars>>

EdCommit ==
    /\ Editor /\ pc[EdP] = "ecommit"
    /\ IF alive[EF]
       THEN /\ ex' = [o \in Obs |-> ex[o] /\ o \notin eA]
            /\ src' = [o \in Obs |-> IF o \in eA THEN {} ELSE src[o]]
            /\ proof' = [o \in Obs |-> IF o \in eA THEN 0 ELSE proof[o]]
            /\ stamped' = [f \in Facts |-> IF f \in eC \cup {EF} THEN FALSE ELSE stamped[f]]
            /\ ver' = [ver EXCEPT ![EF] = @ + 1]
       ELSE UNCHANGED <<ex, src, proof, stamped, ver>>
    /\ locks' = Release(EdP)
    /\ pc' = [pc EXCEPT ![EdP] = "done"]
    /\ UNCHANGED <<lq, semH, jobVars, runVars, alive, used, otags, bscope, born, cited, txVars>>

-----------------------------------------------------------------------------
Next ==
    \/ \E p \in Procs : Acquire(p)
    \/ \E j \in Jobs : Fetch(j) \/ Cancel(j)
    \/ \E r \in Runners :
         Start(r) \/ SemAcquire(r) \/ ScopesHeld(r) \/ Next_(r) \/ Read(r) \/ LLM(r)
         \/ LockDone(r) \/ Write(r) \/ Check(r)
    \/ DelStart \/ DelSweep1 \/ DelSweep2 \/ DelReady \/ DelCommit
    \/ EdStart \/ EdSweep \/ EdReady \/ EdCommit

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Properties.                                                             *)

\* 06 sec. 5.3: a live fact stamped consolidated is a source of every live observation
\* that a committed write attached it to.
NoLostSource ==
    \A f \in Facts, o \in Obs :
        (alive[f] /\ stamped[f] /\ ex[o] /\ o \in cited[f]) => f \in src[o]

\* 06 sec. 4.3: every writer sets proof_count to the number of distinct sources.
ProofEqualsSources == \A o \in Obs : ex[o] => proof[o] = Cardinality(src[o])

\* 06 sec. 4.3: no observation cites a deleted fact.
NoDanglingSource == \A o \in Obs : ex[o] => src[o] \subseteq {f \in Facts : alive[f]}

\* 06 sec. 5.2 item 2: one fact is not the seed of two live observations of one scope.
NoDuplicateCreate ==
    \A o1, o2 \in Obs :
        (o1 # o2 /\ ex[o1] /\ ex[o2] /\ bscope[o1] = bscope[o2]) => born[o1] \cap born[o2] = {}

\* Not gated (19 sec. N4): a live stamped fact is a source of some live observation.
NoOrphanStamp ==
    \A f \in Facts : (alive[f] /\ stamped[f]) => \E o \in Obs : ex[o] /\ f \in src[o]

\* Waits-for graph over row/document locks, scope mutexes and the job semaphore.
WaitsFor(p, q) ==
    \/ /\ pc[p] \in LockPhases /\ lq[p] # <<>>
       /\ LET req == Head(lq[p]) IN
            ResLive(req[1]) /\ \E l \in locks : l[1] = q /\ q # p /\ l[2] = req[1] /\ Conflict(l[3], req[2])
    \/ /\ p \in Runners /\ q \in Runners /\ pc[p] = "sem"
       /\ Cardinality(semH[RJob(p)]) >= Parallelism /\ q \in semH[RJob(p)]

WF == {pq \in Procs \X Procs : WaitsFor(pq[1], pq[2])}

RECURSIVE Closure(_, _)
Closure(R, n) ==
    IF n = 0 THEN R
    ELSE Closure(R \cup {pq \in Procs \X Procs : \E m \in Procs : <<pq[1], m>> \in R /\ <<m, pq[2]>> \in R}, n - 1)

NoDeadlock == \A p \in Procs : <<p, p>> \notin Closure(WF, Cardinality(Procs))
=============================================================================
