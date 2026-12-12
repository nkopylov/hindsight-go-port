# Phase 4 report: queue, scheduler, consolidation (Hindsight 1.3.0 → Go) — G4-prod part

**G4-prod is green.** The acceptance evidence is two consecutive full runs, E and F, of `scripts/gates/phase4.sh
--prod` on the committed tree `4532cb15` (0 modified tracked files at start and end), each with every result cache off
(`HS_NO_CACHE=1`) under the host semaphore (`heavy.sh`): 14/14 targets green in both (E 2h39m, F 2h38m;
`out/p434-run{E,F}/summary.json`). The earlier runs C and D, detailed below, were green too, but run C used one cached
Python result on a tree with uncommitted harness edits. The targets are:
- the plan's G4-prod list: G4.1–G4.7, G4.9, G4.10 and the P4.27q repros;
- the regressions of the earlier gates, on the same commit.

The hybrid regression `R-hybrid` runs the D14 hybrid with the Go worker claiming every type it executes,
consolidation included, as plan phase 6 §0.4–§0.5 asks. In every run the hybrid stayed equal to pure Python on all
52 scenarios that run. The Go worker completed 44–58 of the 101 consolidations in each run.

The deployed claim, `worker.PortedOnly()`, still leaves consolidation to Python. Adding it is P6.2's switch.
`R-hybrid-ported` keeps that configuration under test.

G4-full (`--full`, the plan block's literal check) cannot be green yet. Its tasks are not built: P4.13–P4.16, P4.24,
P4.26, P4.27k and `harness/systest/phase4-full.txt`.

## Runs

All runs used `--jobs 2` on the Mac (18 cores, shared with other agents).

| Run | Commit | Wall time | Result |
|---|---|---|---|
| 1–4 (first pass) | `9f202cf6` … `869874f2` | — | R-hybrid red: Go claimed only `retain,graph_maintenance`. By the end, every other target was green twice |
| 5 | `2fecab57` | 2 h 45 min | 14/14 green. R-hybrid: Go completed 47 of 101 consolidations |
| 6 (stopped after G4.5) | `2fecab57` | — | G4.5 failed on QC2: a harness step-attribution race of a worker claim (H-51, fixed in `2110109d`). Stopped |
| A | `2110109d`, clean tree | 2 h 46 min | 14/14 green |
| B (stopped after G4.1–G4.4) | `2110109d` | — | G4.5 failed on Q10's **Python control**: both pure-Python runs hit Q10's own 2 s retain wall limit before the LLM barrier (host load about 24). The `env-flake` signature of `docs/process/validation.md` §2. Another agent was also editing shared gate scripts during the run. Stopped. Q10 then passed 3/3 under `heavy.sh` |
| **C** | `a63035dc` + uncommitted INF.2–INF.6 harness edits (12 files) | 3 h 15 min | **14/14 green** |
| **D** | `b50b2abf`, clean except these two reports; `HS_NO_CACHE=1 heavy.sh` | 2 h 52 min | **14/14 green** |

Between `2110109d` and `b50b2abf` only harness infrastructure changed: INF.1–INF.6's build cache, initdb template,
result caches, semaphore and evidence bundles. The server code did not change. Every file under `internal/` and
`cmd/` outside `internal/harness` and `cmd/hsrun` is identical (`git diff --stat 2110109d b50b2abf` on those paths
is empty).

In run C, one Python reference result came from the INF.2 cache: phase2-mock R01's pure-Python control. Every other
lookup was a miss and ran fresh, and the Go side always ran fresh. Run D used no cache.

## Gate results (runs C and D)

| Target | C | D | Seconds C / D | Detail (D; C the same unless noted) |
|---|---|---|---|---|
| G4.1 | pass | pass | 19 / 9 | 71 SQL files identical to the goldens; 8 GoldenSQL tests passed |
| G4.2 | pass | pass | 91 / 76 | 8 oracle targets, 2 210 000 cases, 0 mismatches |
| G4.3 | pass | pass | 225 / 202 | 12 packages ok under `-race`; `check_upstream_tsv.py`: 382 rows, 0 errors |
| G4.4 | pass | pass | 3944 / 3633 | `check-expected: exit 0`; 24 configurations; slowest Q1L 1510 s (C: 1561 s) |
| P4.27 | pass | pass | 62 / 46 | `run_all: 11 repros, 0 problems` |
| G4.5 | pass | pass | 2426 / 1791 | 37/38 scenarios green, 0 failed, 1 pending (WC1, track W). Python controls identical; Go equal up to accepted rows; G4.6 after every quiescent step |
| G4.7 | pass | pass | 814 / 718 | 3 runs; 73 tests, 72 passed in all runs (baseline 72), 1 skip row; problems: none |
| G4.9 | pass | pass | 1287 / 852 | 16 scenarios, 5 Python + 5 Go runs each, all green |
| G4.10 | pass | pass | 157 / 140 | fresh read-only familyclaw copy: record, two Python replays, Go replay, compare, invariants; 0 failed; the copy is deleted |
| R-hybrid | pass | pass | 3222 / 2014 | Go claim `retain, graph_maintenance, consolidation`: 52/54 green, 2 pending; **58 of 101 consolidations completed by Go** (C: 44); retains Go 46 / Python 41; 0/284 requests to Python |
| R-hybrid-ported | pass | pass | 2206 / 1814 | Go claim `worker.PortedOnly()`: 52/54 green, 2 pending; 101 consolidations, all by Python; retains Go 48 / Python 39 |
| R-phase2-mock | pass | pass | 1923 / 1400 | 51/53 green, 0 failed, 2 pending |
| R-phase2-replay | pass | pass | 3585 / 3013 | 88/93 green, 0 failed, 5 pending |
| R-p3 | pass | pass | 3053 / 2989 | `gate: public green` (G3-A…G3-K, M3a) |

Runs 5 and A gave the same lines. In R-hybrid, Go completed 47 (run 5) and 52 (run A) of the 101 consolidations.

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
| R-hybrid | `scripts/gate/hybrid.sh --go-claim executable` | corpus/retain + D01. The Go server is built with `-tags hsstress` and runs with `HSSTRESS_GO_CLAIM=executable`, so the Go worker claims `PortedOnly()` plus `consolidation`. Fails unless Go completes at least one consolidation |
| R-hybrid-ported | `scripts/gate/hybrid.sh` | the deployed claim (`HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true`) |
| R-phase2-mock / R-phase2-replay | `scripts/gate/phase2-mock.sh`, `scripts/gate/phase2-replay.sh` | G2-prod sets |
| R-p3 | `scripts/p3/gate.sh public` | G3-A…G3-K, M3a |

## Why R-hybrid uses a gate-only claim

Plan phase 6 §0.4–§0.5 requires the hybrid gate to run with consolidation executed by Go before the Go worker takes
consolidation on prod. P6.2 is the task that puts consolidation into `worker.PortedOnly()`, and P6.2 itself depends
on G4-prod. Requiring the prod switch inside G4-prod would be a cycle.

R-hybrid breaks the cycle. The gate runs the hybrid with the claim the switch will produce: `PortedOnly()` plus
`consolidation`. It uses the existing G4.8 `hsstress` build hook, so the prod binary is unchanged. With both workers
claiming consolidation, the hybrid was equal to pure Python on all 52 scenarios that run, in runs 5, A, C and D.

For P6.2: `newPoller` in `cmd/hindsight-api/main.go` wires the consolidation runner only when the claim filter is
nil. The switch must also wire it under `HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true`. Otherwise the Go worker would
claim consolidation and then fail it as not ported.

## TLC and repros

- **`QueueTLA`:** 24 configurations. `--check-expected` exits 0, so every result equals `tla/expected.json`.
  - Every `violates` entry has a confirmed P4.27q repro or the recorded audit: Q6 is reachable as C→F, and Q7 is not
    reproducible and is kept as a sound over-approximation (FC4-15).
  - The slowest configuration is Q1L: 25.2 min (D), 26.0 min (C) and 23.1 min (A). That is under the 30-min budget
    set by P4.25 fix 6 (DV4-22, `FastSpec`).
  - The whole spec takes 57–66 min on 4 workers.
- **P4.27q repros,** `run_all: 11 repros, 0 problems`. F2, F3, F5, F6, F7, F11 (Q8, Q8h), N1, N2 and N3 are confirmed
  on Python 1.3.0. Q6 is reachable. Q7 is not reproducible.
- `ConsolidationTLA` (K1–K6) and the P4.27k repros are G4-full and not built.

## Token spend (P4.3) and LLM sources

- P4.3 recorded the consolidation and "+consolidation" sets against the in-process `hsfakellm` (D13), paying $0.00
  (`docs/reports/phase-4/P4.3-recording-cost.json`).
- These gate runs made no paid call. G4.5 replays committed fixtures (`recordings/phase4/**`, hsfakellm). G4.9, G4.10
  and both hybrids use the live in-process `hsfakellm`. G4.7 uses the system-tests stub. The phase-2 and phase-3
  regressions replay their own recordings: phase-0 `gpt-6-luna` and hsfakellm.
- Ledger: `scripts/harness/spend.sh --no-live` gives $12.502550 of the $13.50 cap. Its latest entry is from
  2026-12-10 06:11 UTC (P5.15 natural cassettes, `hsrun/rec`), before P4.34 started. The "$12.42" in the first
  version of this report was the figure after P4.3, not the current total.

## Fixes made while closing

| Commit | What | Why |
|---|---|---|
| `388bf17b` | `internal/harness/replay`: a request let go by `Release` stops counting as held at once. Test: `TestReleasedBarrierIsNotHeld` | Run 1: Q13's Python control failed at `17-release` under load. The harness was wrong |
| `9eb094f4` | `internal/store/pg/consolidation.go:309` uses `slices.SortStableFunc` | Run 2: G3-I rejects `slices.SortFunc` in `internal/store/pg`. The order is the same |
| `869874f2` | `phase4.sh` G4.10 removes `runs/fc-copy` | `familyclaw-copy.sh` keeps its private run directory when its own G1.4 check fails |
| `2fecab57` | `hsrun run --hybrid-go-claim ported\|executable`; `hybrid.sh --go-claim` and `--out`; consolidations counted on both sides, plus `go_consolidations`; R-hybrid on the executable claim, plus R-hybrid-ported. Tests: `TestHybridEnv`, `TestHybridGoClaims` | Verifier: R-hybrid could not go green while the Go claim had no consolidation (the cycle above) |
| `2110109d` | `StepResult.NoWait` in `run.json`. `SQLMultisets` counts a worker claim committed in a step that does not wait in the next step that does (H-51). Test: `TestSQLMultisetsMovesAClaimOutOfAStepThatDoesNotWait` | Run 6: QC2's `03-consolidate` (`quiesce: false`) ended at its response, and Go's 50 ms poll committed the claim before step 04's marker. Both Python replays had it in 04: the same SQL in a different step. Run 6's pair, with `no_wait` added, compares identical |

## Deviations

The plan's §6 rows, mapped to `docs/deviations.md`:

| Plan id | Row | State |
|---|---|---|
| DV4-1 | DV4-1 (P2-DV-8's stand-in is used, not `"(traceback unavailable)"`) | added by P4.34 |
| DV4-2, DV4-3, DV4-7–DV4-11, DV4-15, DV4-16 | same ids | present |
| DV4-6, DV4-13 | same ids | added by P4.34 |
| DV4-4, DV4-5, DV4-12, DV4-14 | — | G4-full (croniter, `url_guard`, observation tree and webhook delivery are not built) |
| RP4-1, RP4-3 | same ids | present; RP4-2 was not needed |
| H4-1, H4-2, H4-5 | H-50 | added by P4.34 |
| H4-3, H4-4 | H-46; H-40, H-41 | present |
| — | H-51 (a claim after a step that does not wait) | added by P4.34 |
| FC4-2, 3, 5, 6, 7, 9 | same ids | present, with repros |
| FC4-4, 8, 11, 12 | same ids | added by P4.34 |
| FC4-1, 10, 13, 14 | — | tracks W and phase 5 |
| FC4-15–FC4-21 | same ids | found during the phase (P4.25, P4.27q, P4.1, P4.31) |

## Decisions waiting for the user

1. **§8 В1: fix or replicate.** The candidates are:
   - FC4-2: cancel frees the slot;
   - FC4-11: lost observation source, reachable in prod for facts without `observation_scopes`;
   - the new FC4-15–FC4-21.

   All of them are replicated today (D12). FC4-18 (N2, concurrent claims of one key) matters once two workers claim
   the same type. In the hybrid that is true for retain today, and for consolidation after P6.2.
2. **P6.2 switch.** G4-prod is green with consolidation executed by Go in the hybrid gate, using a gate-only claim.
   Moving prod is P6.2's job:
   - `consolidation` in `worker.PortedOnly()`;
   - the runner wiring described above;
   - H1–H8 and a fresh family copy;
   - the familyclaw procedure.

   P4.31 (the G4.8 stress) is green.

## Open issues

- **G4-full is not built.** P4.13–P4.16 (cron, webhooks), P4.24 (observation tree), P4.26–P4.27k (`ConsolidationTLA`
  and its repros) and `harness/systest/phase4-full.txt` do not exist. `phase4.sh --full` fails those targets; for
  example, `--full --only G4.7` reports "no harness/systest/phase4-full.txt". The phase closes only when `--full` is
  green twice.
- **familyclaw-copy.sh.** Its G1.4 fingerprint check fails on the current production catalog (the P4.33 open issue,
  unchanged). It does not affect G4.10.
- **Q10 under heavy load.** Q10 caps retain at 2 s of wall clock (P4.6). At host load around 24, Python itself
  misses that limit. Heavy gates should run under `heavy.sh` (INF.3).
