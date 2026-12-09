# DF.1: consolidation trigger after retain

## Finding

The trigger was already ported, but nothing had checked it. Go has carried the submit since P1.25
(`submit.Consolidation`: the payload, unscoped dedupe on pending rows only, the scoped and caller-requested
variants, checked against Python by `TestCascadePrimitivesVsPython`). Go has also carried the post-insert call since
P2.29 (`entry.Service.submitPostInsertMaintenance`). The order is the same as Python's: consolidation first, but only
when the bank has `enable_observations` and `enable_auto_consolidation` on; then `graph_maintenance` (no work when
both queues are empty); then the vector-index plan. A failed submit is logged and never fails the retain.

The gap was coverage: every phase-2 profile runs with auto-consolidation off (`exact-retain.env`, plan phase 2 §5). This
task adds the end-to-end check. It found no difference, so no Go engine code changed apart from naming the gate.

Call sites, Python 1.3.0 → Go:

| Python | trigger | gate | Go |
|---|---|---|---|
| `memory_engine.py:7544` `retain_batch_async` → `_submit_post_insert_maintenance` (:7625, :7651) | every retain, sync or async (worker) | observations ∧ auto | `entry.submitPostInsertMaintenance` → `autoConsolidates` (P2.29; DF.1 names the gate) |
| `:9680` `_run_import_documents` → same | document import | observations ∧ auto | not ported (`import_documents`, phase 4) |
| `:11948` `delete_document` | invalidated observations > 0 | auto | `documents.Service.Delete` → `consolidateAfter` (P1.25/P1.26) |
| `:12185` `update_document` (retag) | observations removed by the retag | auto | `documents.Service.Update` → `consolidateAfter` |
| `:12860` `delete_bank` (bank delete / clear memories) | invalidated observations > 0 | auto | `banks.Service` clear path → `SubmitConsolidation` (P1) |
| `:12323`, `:12549`, `:13135`, `:13726` (memory-unit delete/update, clear memory observations) | invalidated observations | auto (`:13135` none) | routes are `stub-501` in Go (`docs/routes.tsv`); in the hybrid topology Python serves them and queues the row |
| `maintenance.py:594` consolidation reconcile | periodic scan `banks_needing_consolidation()` | observations ∧ auto | not ported (maintenance loop, phase 4). In the hybrid topology Python runs it |
| `consolidation/consolidator.py:2492` round-limit re-queue | inside a consolidation run | — | phase 4 |

Request context: Python adds `_tenant_id`/`_api_key_id` to the payload only when the request context carries them.
Without a tenant extension (DV-09) they are always unset, so both payloads are `{"type", "operation_id", "bank_id"}`.

## Built

- **H-37, held operation types (harness only).** The profile key `HSRUN_HOLD_OPS` maps to `scenario.Runner.Held`.
  - After the first boot, `scenario.InstallHold` adds a `BEFORE INSERT` trigger `harness_hold_ops` on
    `async_operations`. It gives held types `next_retry_at = 9999-12-31`, so neither worker's claim
    (`next_retry_at <= NOW()`) takes the row.
  - Quiescence treats held pending rows as settled, and `advance_clock_past_retry` ignores them.
  - `queue_no_future_retry.sql` leaves them out via the new `harness.held_ops` setting (`invariants.Options.HeldOps`).
  - hsrun refuses `HSRUN_HOLD_OPS` on a real-clock profile.
  - No reference patch.
- **Profile `harness/profiles/exact-retain-autocons.env`:** `exact-retain.env` with
  `HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=true` and `HSRUN_HOLD_OPS=consolidation`, with no per-step SQL capture.
  Both workers poll the held row a timing-dependent number of times, so the per-step SQL would differ from run to run.
- **`scripts/gate/df1-autocons.sh`:** for every `retain` row of `recordings/retain-gate.tsv` it runs:
  - two Python replays, which must be identical;
  - one Go replay, whose `hsrun compare` against Python must be identical (dumps, responses, requests), with no
    accepted rows;
  - a count of the consolidation rows. A scenario whose Python dump has facts but no consolidation row fails, so the
    check cannot pass on empty data.

  Scenarios in `phase2-replay.pending.tsv` are reported as pending.
- `internal/retain/entry.autoConsolidates`: the gate, named so it can be unit-tested (`TestAutoConsolidates`).
- Tests: `TestHeldOperations` covers the trigger value, settled quiescence, the clock-advance choice and the invariant.
  `TestHeldOffByDefault` shows that no trigger is installed when no types are held.

## Verification

```
scripts/gate/df1-autocons.sh --keep
...
df1-autocons: R50-carry-tags-sync-ru             pass  python control identical; go identical; 1 consolidation row(s), 3 memory unit(s)
df1-autocons: R51-webhook-defense                pending  pending in scripts/gate/phase2-replay.pending.tsv
df1-autocons: R52-async-payload                  pass  python control identical; go identical; 0 consolidation row(s), 0 memory unit(s)
df1-autocons: R53-replace-prune-en               pass  python control identical; go identical; 1 consolidation row(s), 3 memory unit(s)
df1-autocons: 51/53 scenarios green, 0 failed, 2 pending, 50 consolidation rows (summary out/df1/summary.json)
```

- 50 scenarios hold exactly one pending consolidation row per bank. Every retain after the first reuses that row,
  as Python's pending-only dedupe does.
- R52 has none on either side: its retains stay queued with the worker off, so no fact is inserted.
- The pending R27 and R51 wait on P2.30b and P2.33.
- The rows match on every column: payload, `result_metadata = {}`, `serialization_key` NULL, status, timestamps,
  and the sentinel `next_retry_at` on both sides.

The existing gates are unchanged. The hold is off unless a profile sets it, and the invariant setting is empty by
default:

```
scripts/gate/phase2-mock.sh --only R01,R13,R43,R52,R53
phase2-mock: R01-short-en-sync                  pass  python control identical; go equal except accepted P2-DV-31
phase2-mock: R13-append-x1-ru                   pass  python control identical; go equal except accepted P2-DV-31
phase2-mock: R43-operation-id                   pass  python control identical; go equal except accepted P2-DV-31
phase2-mock: R52-async-payload                  pass  python control identical; go equal
phase2-mock: R53-replace-prune-en               pass  python control identical; go equal except accepted P2-DV-31
phase2-mock: 5/5 scenarios green, 0 failed, 0 pending (summary out/mock/summary.json)

go test ./internal/harness/scenario/ ./internal/harness/invariants/ ./internal/retain/entry/ ./cmd/hsrun/
ok  (all four)
```

## Interaction with the `graph_maintenance` hand-off (P2.32)

- **Independent submits.** A retain queues consolidation and then `graph_maintenance` as two separate submits. The
  `graph_maintenance` job and its hand-off (budget exhausted, or work arrived during the run) only ever submit
  `graph_maintenance` follow-ups; neither Python's `graph_maintenance.py` nor Go's `graphmaint` submits
  consolidation. Graph maintenance never triggers consolidation, and consolidation never triggers graph maintenance.
- **Different dedupe.** Consolidation reuses only a *pending* unscoped row. `graph_maintenance` reuses a pending *or
  processing* row, except its own id when it hands off.
  - R53 shows both in one dump: three retains of one bank leave one pending consolidation (OP8) next to one completed
    `graph_maintenance`.
  - In the hybrid topology Python claims consolidation. While a run is processing, the next retain therefore queues a
    new pending row, at most one per bank, which is Python's behaviour too.
- **Separate claim serialization.** The claim's bank serialization is per operation type, so a bank's
  `graph_maintenance` (Go worker) and consolidation (Python worker) can run at the same time. This is the same as a
  Python fleet: both use the same SQL and the same SKIP LOCKED.
- **Deletes.** A replace or a delete that invalidates observations queues consolidation (`consolidateAfter`) and
  then `graph_maintenance` with `force_sweep`. That path needs observations, which only exist once consolidation
  has run. Here every consolidation is held, so this check does not exercise that branch (open issue 1).

## Deviations

- H-37 (harness only), recorded above. There is no DF-DV row: Go writes what Python writes.

## Open issues

1. The consolidation submits on the delete, retag and curation paths fire only when invalidated observations are
   above 0. Covering them needs observations, so they are checked when consolidation runs (phase 4 G4, or a profile
   that runs Python's consolidation and holds nothing).
2. The plan row for DF.1 (phase-6 §0.4) also covers "the Go worker stops claiming not-ported types". This wave gives
   that to the claim-filter task (DF-DV-21), so DF.1 does not touch the worker.
3. Import (`import_documents`) and the maintenance-loop reconcile are not ported. In the hybrid topology Python serves
   import (501 fallback) and runs the reconcile loop, so nothing is lost.
