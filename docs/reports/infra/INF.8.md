# INF.8 — phase4.sh and phase4-replay.sh on the shared infra

**Result:** the wiring is done and committed. `scripts/gates/phase4.sh` uses the semaphore, one build per run and the result caches, and has `--quick` for fix rounds. Without `--quick` it runs every target and every TLC cfg, whatever `HS_TLC_SKIP_NIGHTLY` says.

**Not measured:** a full warm `phase4.sh` run. There is also no 14/14 run with this wiring: the best is 13/14 (`p4-run1`). The two last cold timing runs were lost to causes outside the INF.8 code. G4-prod acceptance stays with runs E and F (`docs/reports/phase-4.md`).

## Built

| Commit | What | Lines |
|---|---|---|
| `1f8bcc93` | Heavy units of `phase4.sh` take a `heavy.sh` token; G4.5 and the R-* regressions take theirs inside. The hsrun and TLC caches are on (`HS_NO_CACHE=1` turns them off). `--quick` passes `--skip-nightly` to G4.4. `phase4-replay.sh` takes binaries from `build.sh` and caches the Python and Go runs. `summary.json` records `quick`, `caches`, `cache_hybrid` | +48 -24 |
| `a5872ac4` | `phase4.sh` builds once at the start (untagged, plus `hsstress` for R-hybrid) and every target uses those binaries. `HS_BIN_DIR` and `HS_BIN_DIR_HSSTRESS` pass explicit ones. `summary.json` records both directories | +20 -9 |
| `4c5e5af2` | `p3/gate.sh --out DIR` and a scratch Postgres directory per run. The recall `--self` cache key covers the three oracle files recall-compare loads, not the whole `tools/pyoracle` tree; a run whose oracle loads any other file fails. `validation.md` documents `--quick` | +179 -39 |

## Check of the committed code (a4cac899, 0 modified tracked files)

| Check | Result | Evidence (`out/evidence/INF.8/`) |
|---|---|---|
| `HS_ORACLE=1 go test ./cmd/hsrun -run 'TestRecallOracleKey\|TestCheckOracleSources\|TestOracleRecallSources'` | 3/3 pass | `a4cac899…-20261212T212625Z-4c0958d0.json` |
| `HS_TLC_SKIP_NIGHTLY=1 phase4.sh --prod --only G4.4`, TLC cache of the second cold run | pass, 3 s; all 24 cfgs checked, including the nightly Q1L, Q1Lg, Q1xL, Q1xLg | `a4cac899…-20261212T212702Z-8b05d831.json` |
| `phase4.sh` against stub subgates with a hostile env (below) | `--prod` starts 14 targets, `--full` 15 | not bundled |
| `shellcheck -x` on `phase4.sh`, `phase4-replay.sh`, `p3/gate.sh` | clean | not bundled |

**Does the env narrow a run?** No, for target selection and TLC cfgs. The stub run set `HS_TLC_SKIP_NIGHTLY=1`, `HS_CACHE_HYBRID=1`, `quick=1`, `only=,G4.1,` and `mode=prod`. Every target still started, `HS_TLC_SKIP_NIGHTLY` was unset in every child, and `--skip-nightly` was passed only with `--quick`. Only `--only` and `--quick` narrow a run.

The env can still change how a target gets its result:
- `HS_NO_CACHE`, `HS_CACHE_VERIFY` and `HS_CACHE_HYBRID` choose fresh or cached results. `HS_CACHE_HYBRID=1` is not cleared, only recorded in `summary.json`, so acceptance runs must not set it.
- `HS_BIN_DIR` and `HS_BIN_DIR_HSSTRESS` choose the binaries; both are recorded.
- Generic tool variables such as `GOFLAGS` and `PYTEST_ADDOPTS` were not checked.

Earlier INF.8 bundles in the same directory:

| Run | Bundle |
|---|---|
| the same three key tests | `4c5e5af2…-T161353Z-d80b9c93` |
| `runcache-selftest --only 11` | `4c5e5af2…-T161524Z-a77c322e` |
| two concurrent `p3/gate.sh --only G3-D-E2,G3-F,G3-H` runs, one with `--out`, both green | `4683687c…-T162008Z-1cbc376f`, `…-ebe29a6b` |
| `p4-run1` | `00c62eaf…-T130952Z-6ce7e185` |

The killed runs have no bundle; their logs are in `out/inf8/`.

## Cold runs next to E and F

All runs are `--prod --jobs 2`; times are wall seconds. E and F ran on `4532cb15` with `HS_NO_CACHE=1`. Runs a1 and 2 had the caches on, starting empty (`out/inf8/cold-a1`, `out/inf8/cold`). "wait" is time spent queueing for a `heavy.sh` token, where the logs show it.

| Target | E | F | cold-a1 (`2ad120c7`) | cold 2 (`0bac1199`, 2 modified files) |
|---|---|---|---|---|
| G4.1 | pass 5 | pass 5 | pass 385 (wait 372) | pass 97 (wait 77) |
| G4.2 | pass 69 | pass 70 | pass 112 | pass 103 (wait 20) |
| G4.3 | pass 188 | pass 188 | pass 207 | pass 259 |
| G4.4 | pass 3259 | pass 3258 | pass 3857 (wait 141) | pass 3807 |
| P4.27 | pass 43 | pass 41 | pass 57 | pass 50 (wait 8) |
| G4.5 | pass 1562 | pass 1554 | pass 7562 (waits 5566) | killed; 24 of 38 scenarios done, all pass |
| G4.7 | pass 685 | pass 692 | pass 686 | not started |
| G4.9 | pass 832 | pass 837 | stopped, see below | not started |
| G4.10 | pass 139 | pass 136 | pass 196 | pass 137 |
| R-p3 | pass 2677 | pass 2658 | **fail** 3207 (waits 186) | killed; every gate up to G3-D-E5 passed |
| R-phase2-mock | pass 1328 | pass 1321 | stopped after R01 (pass) | not started |
| R-hybrid | pass 1836 | pass 1831 | not started | not started |
| R-hybrid-ported | pass 1801 | pass 1813 | not started | not started |
| R-phase2-replay | pass 2838 | pass 2824 | not started | not started |
| Whole run | 2 h 39 min | 2 h 38 min | stopped after 2 h 28 min | killed after about 2 h |

**The cold times are not a fair comparison with E/F.** Up to three other agents were taking tokens. Net of waits, G4.5 in cold-a1 is about 2000 s against 1554-1562 s. G4.4 is 14-17 % slower than E/F net of waits; host load is the likely cause, not proven.

### Why the two runs were lost

- **cold-a1, R-p3:** G3-D-E1 to E5 failed with `field_diff=180` and E5b with 181; all six Python self-controls passed. The reported samples are `trace: object vs <nil>`. The binaries were built at 17:38. At 18:18 `b50c69cd` (P5.30) ported the trace payload and removed the `trace` row from `harness/recall/volatile.yaml`. R-p3 started at 18:58, so it judged old binaries by new rules. This is the LIVE TREE case, not a regression.
- **cold-a1, G4.9:** C10 also failed at the end (Python run 4, Go runs 4 and 5). The logs of both run-04s show an SQL type error in the invariant `pages_tree_acyclic`. That file was P5.22's uncommitted work at 20:06 (committed at 20:47 in `452f19af`). It failed on Python as well as Go. G4.9 was not rerun on the committed version here.
- **cold 2:** killed by the session restart during R-p3 and G4.5. No finished target had failed.

## Earlier full runs with this wiring

| Run | Result |
|---|---|
| `p4-cold` (before `a5872ac4`) | Stopped in R-phase2-replay. R-p3 failed because a second p3 run shared `out/p3/gate-public`. R-hybrid failed because the sources changed during the build three times. These led to `--out` and to the single build. G4.5 pass 7106 s, waits 5504 |
| `p4-run1` (`00c62eaf`, pinned binaries, HEAD moved to `ebc41952`) | **13/14 in 2 h 36 min** (9339 s). TLC cache warm, all 74 hsrun lookups in G4.5 missed |

`p4-run1` per target, in seconds, all pass unless noted:

| G4.1 | G4.2 | G4.3 | G4.4 | P4.27 | G4.5 | G4.7 | G4.9 | G4.10 | R-p3 | R-phase2-mock | R-phase2-replay | R-hybrid-ported | R-hybrid |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 8 | 82 | 194 | 0 (cached) | 42 | 2119 (waits 521) | 696 | 834 | 137 | 3650 | 2862 | 5130 | 2364 | **fail** 22 |

R-hybrid failed in its route-table test, which reads the live tree: the mental-model refresh handlers were registered while `tools/routesgen/scope.tsv` still said stub-501. No scenario ran.

## Warm numbers already measured

| What | Cold | Warm | Source |
|---|---|---|---|
| `phase4-replay.sh --only Q01,C01` | 87 s | 12 s | `1f8bcc93` message, not bundled; `HS_CACHE_VERIFY=1` equal |
| G4.4 from the TLC cache | 3255-3857 s | 0 s (`p4-run1`), 3 s (this check); 28 s in `p4-run2`, not explained | `out/inf8` |
| G4.1 and G4.4 with `--quick`, cold TLC cache | G4.4 801 s instead of about 3260 s | - | `out/inf8/p4-quick` |
| `phase2-mock.sh` | 1416 s | 230 s | INF.7 summary |
| `hybrid.sh` | 1858 s | 884 s | INF.7 summary |
| `p3/gate.sh public` | 2682 s | 2080 / 2048 s with 3 of 6 self hits | INF.7 summary |

A fully warm p3 (about 1420 s) is INF.7's estimate. The key change in `4c5e5af2` removes the cause of the missed hits, but 6/6 hits were not measured.

**A full warm `phase4.sh` run is not measured.** The attempt (`p4-run2`) was terminated during R-p3, with G4.5 unfinished. G4.1, G4.2, G4.3, G4.7, G4.9, G4.10 and P4.27 have no result cache, so they cost the same warm or cold.

## Deviations

None.

## Open issues

1. **`phase4.sh --full` cannot go green.** `t_G4.2` always returns 1 in full mode with "not built (P4.13-P4.15)", but those tasks are committed. `phase4-fuzz.sh` has the `cron` area; `url_guard` and webhook signatures have oracle tests in `internal/webhooks` but no area. Needed for G4-full.
2. **Gates read the live tree.** Building once does not protect a run from edits to rules, invariants or route tables. Three targets failed this way on 2026-12-12 (R-p3 and G4.9 in cold-a1, R-hybrid in p4-run1). A run counts only on one unmoved HEAD; a separate checkout per gate run would remove the problem.
3. **The G4.2 summary line undercounts.** The three cron targets run and pass, but their output format is not matched, so the total stays 2 210 000. The verdict uses the exit status and is not affected.
4. **`p3/gate.sh --only` in the default directory** computes M3a/M3b over older result files too. `phase4.sh` is not affected: its output directory is always fresh.
5. **`R-phase2-mock` and `R-phase2-replay` still write fixed directories** (`out/mock`, `out/replay`): one `phase4.sh` at a time.
6. **`docs/reports/infra/summary.md`** still lists gaps 2 (recall key), 3 (p3 `--out`) and 11 (this report) as open. All three are closed.

## LLM sources

No paid call in this session's checks. The gate runs use the same sources as `docs/reports/phase-4.md`: committed recordings, hsfakellm and the system-tests stub.

## Cleanup

Deleted `runs/inf8`, `out/inf8/cache`, `out/inf8/cache2` and `/tmp/inf8-keys.txt`. The run logs and results in `out/inf8/` are kept as evidence.
