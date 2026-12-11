# Phase 4 report: queue, scheduler, consolidation (Hindsight 1.3.0 → Go) — G4-prod part

**G4-prod is not green.** Every phase-4 target of `scripts/gates/phase4.sh --prod` (G4.1–G4.7, G4.9, G4.10, the
P4.27q repros) passed in two consecutive full runs on a clean database. One target is still red: the hybrid
regression `R-hybrid`. The plan (phase 6 §0.4–§0.5) requires the Go worker of the D14 hybrid to claim and run
consolidation before G4-prod opens. Consolidation runs in Go, but it is not yet in `worker.PortedOnly()`. Adding it
is the P6.2 switch, and P6.2 has not landed. `hybrid.sh` itself is green: 52/54 scenarios, 2 pending, as in DF.4.
G4-full (`--full`) is not attempted: tracks W and S, the observation tree, `ConsolidationTLA` and P4.27k are not built.

Runs, all on the Mac (18 cores, shared with other agents), `--jobs 2`:

| Run | Commit | Wall time | Result |
|---|---|---|---|
| 1 (stopped after 6 targets) | `9f202cf6` | 1 h 40 min | G4.5 failed on Q13's Python control (hsreplay barrier race, fixed in `388bf17b`). G4.7 and G4.9 passed. R-hybrid failed (P6.2). Stopped and restarted on the fixed commit |
| 2 | `e8bd8b2d` | 2 h 16 min | 11/13. R-p3 failed on G3-I (an unstable sort added by P4.19, fixed in `9eb094f4`). R-hybrid failed (P6.2) |
| 3 | `869874f2` | 2 h 12 min | 12/13: every phase-4 target and R-p3 green; R-hybrid failed (P6.2) |
| 4 (`--only R-p3`) | `869874f2` | 44 min | R-p3 green again (`gate: public green`), so every target except R-hybrid has two consecutive greens |

## Gate results (run 3; run 2 gave the same lines except R-p3)

| Target | Run 3 | Run 2 | Seconds (run 3) | Detail (run 3) |
|---|---|---|---|---|
| G4.1 | pass | pass | 6 | 71 SQL files identical to the goldens; 8 GoldenSQL tests passed |
| G4.2 | pass | pass | 69 | 8 oracle targets, 2 210 000 cases, 0 mismatches |
| G4.3 | pass | pass | 199 | 12 packages ok under `-race`; `check_upstream_tsv.py`: 382 rows, 0 errors |
| G4.4 | pass | pass | 3550 | `check-expected: exit 0`; 24 configurations, 83 checks `ok`; slowest Q1L 1412 s (run 2: 1627 s) |
| P4.27 | pass | pass | 43 | `run_all: 11 repros, 0 problems` |
| G4.5 | pass | pass | 1689 | 37/38 scenarios green, 0 failed, 1 pending (WC1, track W). Python controls identical, Go equal up to accepted rows, G4.6 after every quiescent step |
| G4.7 | pass | pass | 713 | 3 runs; 73 tests, 72 passed in all runs (baseline 72), 1 skip row; problems: none |
| G4.9 | pass | pass | 882 | 16 scenarios, 5 + 5 runs each, all green; Go observation counts inside the Python range (tolerance 0.05) |
| G4.10 | pass | pass | 142 | record, two Python replays, Go replay, compare (0 difference lines), rebuild check, invariants on the restored copy (0 with rows); 0 failed |
| R-hybrid | fail | fail | 1836 | `hybrid.sh`: 52/54 green, 0 failed, 2 pending; retains Go 41 / Python 46, 101 consolidations (all Python), 0/284 requests to Python. **Fail**: Go claim `graph_maintenance,retain`, 0 consolidations completed by Go (P6.2) |
| R-phase2-mock | pass | pass | 1315 | 51/53 green, 0 failed, 2 pending |
| R-phase2-replay | pass | pass | 2798 | 88/93 green, 0 failed, 5 pending |
| R-p3 | pass | fail | 2625 | `gate: public green` (G3-A…G3-K, M3a); run 2: G3-I failed, fixed in `9eb094f4` |

What each target runs (`scripts/gates/phase4.sh`):

| Target | Command | Scope in G4-prod |
|---|---|---|
| G4.1 | `render_sql_phase4.py --check`; `go test -tags integration -run GoldenSQL` on queue, worker, maintenance, webhooks, store/pg, consolidation | all |
| G4.2 | `scripts/gates/phase4-fuzz.sh` at 1e5 cases per target (reask 1e4) | consolidation core, batch prompt, reask; worker slots, dispatch matrix, error predicates, pydantic formats, backoff. `url_guard`, signatures and croniter are G4-full (P4.13–P4.15, not built) |
| G4.3 | `go test -race -count=1 -tags integration` + `check_upstream_tsv.py docs/port/upstream-tests-phase4.tsv` | queue, worker, tasks, maintenance, consolidation, observations, graphmaint, `cmd/hindsight-api`, `webhooks/outbox` (no webhook delivery or cron package exists) |
| G4.4 | `TLC_WORKERS=4 tools/tla/run.sh --spec QueueTLA --check-expected tla/expected.json` | `QueueTLA`, 24 configurations |
| P4.27 | `tools/repro/run_all.py --only queue` | the 11 P4.27q repros |
| G4.5 + G4.6 | `scripts/gates/phase4-replay.sh --sets queue,consolidation,plus-consolidation` | Q01–Q15 with Q11b and Q13 (pools), C01–C15 with C10b, M02, Q08c, Q10c, QC1, QC2. WC1 is pending (track W). G4.6 runs after every quiescent step on both sides |
| G4.7 | `scripts/gates/systest.sh --env-patch harness/systest/env-phase4.patch --list harness/systest/phase4-prod.txt --runs 3` | 73 items, 1 skip row (`test_25b`, P4.30) |
| G4.9 | `scripts/gates/phase4-prod.sh --runs 5` | C01–C15 with C10b, 5 Python + 5 Go runs each, prod-consol profile |
| G4.10 | `scripts/gates/phase4-private.sh --fetch` | fresh read-only familyclaw copy, deleted at the end |
| R-hybrid | `scripts/gate/hybrid.sh`, plus: the Go claim includes `consolidation` and the Go worker completed ≥ 1 | corpus/retain + D01 |
| R-phase2-mock / R-phase2-replay | `scripts/gate/phase2-mock.sh`, `scripts/gate/phase2-replay.sh` | G2-prod sets |
| R-p3 | `scripts/p3/gate.sh public` | G3-A…G3-K, M3a |

## TLC and repros

- `QueueTLA`: 24 configurations, 83 property checks. `--check-expected` exits 0, so every result equals
  `tla/expected.json`. Every `violates` entry has a confirmed P4.27q repro or the recorded audit (Q6 reachable as C→F; Q7
  not reproducible, kept as a sound over-approximation, FC4-15). Slowest configuration: Q1L at 23.5 min (run 3) and 27.1 min (run 2), under
  the 30-min budget since P4.25 fix 6 (DV4-22, `FastSpec`). Whole spec: 59-60 min on 4 workers.
- P4.27q repros, `run_all: 11 repros, 0 problems`: F2, F3, F5, F6, F7, F11 (Q8, Q8h), N1, N2 and N3 are confirmed on
  Python 1.3.0. Q6 is reachable. Q7 is not reproducible.
- `ConsolidationTLA` (K1–K6) and the P4.27k repros are G4-full and not built.

## Token spend (P4.3) and LLM sources

- P4.3 recorded the consolidation and "+consolidation" sets against the in-process `hsfakellm` (D13), paying $0.00
  (`docs/reports/phase-4/P4.3-recording-cost.json`; ledger after P4.3: $12.42). The synthetic and LoCoMo scenarios
  replay the phase-0 `gpt-6-luna` recordings.
- These gate runs made no paid call. G4.5 replays committed fixtures (`recordings/phase4/**`, hsfakellm).
  G4.9 and G4.10 use the live in-process `hsfakellm`. G4.7 uses the system-tests stub. The regressions replay their
  own recordings, or record against `hsfakellm` (hybrid). The spend ledger is unchanged.

## Fixes made while closing

| Commit | What | Why |
|---|---|---|
| `388bf17b` | `internal/harness/replay`: a request let go by `Release` stops counting as held at once (`heldCount` skips released barriers). Test: `TestReleasedBarrierIsNotHeld`, red before the fix | Run 1: Q13's Python control failed at step `17-release` with "request held at an hsreplay barrier: 1 request(s)". The released request's goroutine had not woken yet under load. The harness was wrong, not Python or Go |
| `9eb094f4` | `internal/store/pg/consolidation.go:309`: `slices.SortStableFunc` | Run 2: G3-I of the phase-3 regression rejects `slices.SortFunc` in `internal/store/pg`. The order is unchanged, because the ids are distinct after `Compact` |
| `869874f2` | `phase4.sh` G4.10 removes `runs/fc-copy` | `familyclaw-copy.sh` keeps its private run directory when its own G1.4 fingerprint check fails (the known P4.33 open issue) |

## Deviations

The plan's §6 rows, mapped to `docs/deviations.md`:

| Plan id | Row | State |
|---|---|---|
| DV4-1 | DV4-1 (P2-DV-8's stand-in is used, not `"(traceback unavailable)"`) | added by P4.34 |
| DV4-2, DV4-3, DV4-7–DV4-11, DV4-15, DV4-16 | same ids | present |
| DV4-6, DV4-13 | same ids | added by P4.34 |
| DV4-4, DV4-5, DV4-12, DV4-14 | — | G4-full (croniter, `url_guard`, observation tree, webhook delivery are not built) |
| RP4-1, RP4-3 | same ids | present; RP4-2 was not needed |
| H4-1, H4-2, H4-5 | H-50 | added by P4.34 |
| H4-3, H4-4 | H-46; H-40, H-41 | present |
| FC4-2, 3, 5, 6, 7, 9 | same ids | present, with repros |
| FC4-4, 8, 11, 12 | same ids | added by P4.34 |
| FC4-1, 10, 13, 14 | — | tracks W and phase 5 |
| FC4-15–FC4-21 | same ids | found during the phase (P4.25, P4.27q, P4.1, P4.31) |

## Decisions waiting for the user

1. **§8 В1: fix or replicate.** The candidates are FC4-2 (cancel frees the slot), FC4-11 (lost observation source;
   reachable in prod for facts without `observation_scopes`), and the new FC4-15–FC4-21. All are replicated today
   (D12). FC4-18 (N2, concurrent claims of one key) matters once two workers claim the same type. That happens in
   the hybrid (retain today, consolidation after P6.2).
2. **P6.2.** The last red target of G4-prod is the consolidation switch: `consolidation` in `worker.PortedOnly()`,
   proven by `hybrid.sh` and on a fresh family copy. P4.31's G4.8 stress (the `hy-<seed>` fleets) already ran the
   hybrid with consolidation in Go.

## Open issues

- R-hybrid stays red until P6.2. Re-run with `scripts/gates/phase4.sh --prod --only R-hybrid`.
- G4-full: P4.13–P4.16 (cron, webhooks), P4.24 (observation tree), P4.26–P4.27k (`ConsolidationTLA` and its repros)
  and `harness/systest/phase4-full.txt` do not exist. `--full` reports each as failed.
- `familyclaw-copy.sh` G1.4 fingerprint check fails on the current production catalog (P4.33 open issue, unchanged).
  It does not affect G4.10.
