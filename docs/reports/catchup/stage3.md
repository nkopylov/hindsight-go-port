# Stage 3: integration gates on `sync/1.3.3`

**Result:** on `sync/1.3.3` at `a64bd181`, with every lane merged, the gates find 15 problems. 10 are fixed in
PRs #56–#65 (one topic each, all into `sync/1.3.3`). 5 are still open:

- the system-test suite and its Python baseline are still at 1.3.0 (G4.7, G5.6);
- P4.27 N5 (L2);
- the page-search `min_scores` 400 text (L4);
- the mental-model `relevance` on Python-written rows (L4);
- one oracle function without a seed.

Some red runs were the shared host, not the port: a full disk, the SysV shared-memory limit, one R39 Python hang,
and timeouts under load. Those were run again. Each fix was rerun on its own and is green there. The full gates
were not run again on a branch with all ten PRs merged.

Stage 3 of `docs/plan/catchup-1.3.3.md`, 2026-12-19/20. `hybrid-live` and familyclaw are the coordinator's and
were not run here.

## How it was measured

- A fresh clone at `origin/sync/1.3.3` (`a64bd181`).
- Python: the shared 1.3.3 `.venv-ref`; `scripts/harness/doctor.sh` ok (refpatches 01–10 equal to
  `harness/refpatch/applied.lock`). libfaketime from `scripts/harness/build-faketime.sh`.
- Snapshots `public-noindex` and `public-hnsw` from stage 1b.
- Every gate ran with `HS_NO_CACHE=1`, one at a time. The host was shared with other jobs (load average 9–17
  during most runs), which matters for three findings below.
- `reference` is a local `git clone --shared` of the stage-0 checkout at `b4d42325` (v1.3.3), not a symlink. With
  a symlink, `git status` fails ("expected submodule path 'reference' not to be a symbolic link"), and so does every
  `go build` that `hsrun` starts (VCS stamping): the first `gate-p1-cloud` run lost gate-http, gate-spec,
  gate-http-hs, gate-sdk, gate-auth, gate-db and `TestRecallHTTPGolden` to that.
- The disk was full for about an hour (0.2–2 GB free). G3-D E3 and E4 failed with "No space left on device" and
  were run again.
- No LLM calls; no recording was needed.

Run times are wall-clock seconds on that host. Evidence paths are local to the run directory (`out/`, `runs/` are
not committed).

## Results

| Gate | Command | Result | Time (s) | Evidence |
|---|---|---|---|---|
| G1 cloud | `make -k gate-p1-cloud` | red: only gate-config, `configresolver` `TestOracleUpdates` case 56 → **#56**. Green: oracles N=100000 (0 mismatches), schemagate 42/42, httpdiff 13 corpora (0 differing), specdiff 0, http-hs 0, sdk, auth (403 requests, 0 differing), db-p1 (8 packages × 2 profiles), golangci-lint 0 issues, `go test ./...`, devcheck 0 problems, funcscan ok | 847 | `runs/stage3/gate-p1-cloud.log` |
| G2.3 | `scripts/gate/phase2-mock.sh` | green, 59/59 | 1765 | `out/mock/summary.json` |
| G2.4/2.5 | `scripts/gate/phase2-replay.sh` | green, 112/112 | 3939 | `out/replay/summary.json` |
| G3 public | `scripts/p3/gate.sh public` | red: G3-A (oracle call timeout) → **#58**; D-E3 and D-E4 disk full, green when run again. Green: B, C, D-E1, E2, E3, E4, E5, E5b (each self and Python–Go; deviated rows are the 4 Chinese `uc-017` queries, P3-D2), E, F, G, H, I, J, K, M3a-graph-order | 3450 + 1460 | `out/p3/gate-public/`, `out/p3/gate-public-rerun/` |
| G3-A | `scripts/p3/gate.sh public --only G3-A` with #58 | green | 433 | `runs/stage3/p3-G3-A-fix.log` |
| G3 family | `scripts/p3/gate.sh family` | not run: needs the private corpus (familyclaw) | — | — |
| G4.4 | `phase4.sh --full` | red: Q1L `Liveness=timeout` at 1801.7 s, every other verdict as expected → **#62** | 5092 | `out/phase4-full/G4.4.log` |
| G4.4 Q1L | `tools/tla/run.sh --spec QueueTLA --cfg Q1L --timeout-min 90 --check-expected tla/expected.json` | green, `Liveness=holds` after 2211.3 s | 2212 | `runs/stage3/tla-Q1L.log` |
| G4.3 | `phase4.sh --full` | red: `go test -race` green; `check_upstream_tsv.py` 21 errors → **#59** | 290 | `out/phase4-full/G4.3.log` |
| G4.1 | `phase4.sh --full` | green, 9 GoldenSQL tests | 20 | `out/phase4-full/G4.1.log` |
| G4.2 | `phase4.sh --full` | red: worker-outcomes `TestOracleDispatchMatrix`, `TestOracleBackoff` → **#60**; the other fuzz targets green | 258 | `out/phase4-full/G4.2.log` |
| P4.27 | `phase4.sh --full` | red: 14 of 15 repros as recorded; `n5_dangling_source` errors (see "Still red") | 102 | `out/phase4-full/repro.json` |
| P4.16 | `phase4.sh --full` | green, specdiff 0 violations | 28 | `out/phase4-full/P4.16.log` |
| P4.24 | `phase4.sh --full` | green, 18 requests, 0 differing | 17 | `out/phase4-full/P4.24.log` |
| G4.5 | `phase4.sh --full` | green, 80/80 | 5043 | `out/phase4-full/replay/summary.json` |
| G4.7 | `phase4.sh --full --only G4.7` | red: 112 of 113 in all 3 runs; `test_115` (see "Still red"). The first attempt stopped at the missing `.ref-v1.3.0` client (`setup-systest.sh` had not run in the fresh clone) | 991 | `out/phase4-g47/G4.7.log` |
| G4.8 | `phase4.sh --full` | green | 1494 | `out/phase4-full/stress/verify.json` |
| G4.9 | `phase4.sh --full` | red: C01 in all 10 runs, "expected invariant violations not seen" → **#61**; C02–C15 green | 1597 | `out/phase4-full/prod4/metrics.json` |
| G4.9 C01 | `phase4-prod.sh --only C01-hermes-shared-append` with #61 | green | 142 | `runs/stage3/phase4-prod-C01-fix.log` |
| G4.10 | — | not run: needs a familyclaw copy | — | — |
| R-hybrid-ported | `scripts/gate/hybrid.sh` (in `phase4.sh`) | green, 60/60, 0 of 375 requests to Python | 2767 | `out/phase4-full/hybrid-ported/summary.json` |
| R-hybrid | `scripts/gate/hybrid.sh --go-claim executable` (in `phase4.sh`) | 59/60: R39's first Python control run timed out on `/health` at `advance_clock`; R39 alone green | 4259 + 113 | `out/phase4-full/hybrid/summary.json`, `out/hybrid-r39/summary.json` |
| R-phase2-*, R-p3 | — | not repeated inside `phase4.sh`: the same gates ran above | — | — |
| G5.10 | `scripts/gates/phase5.sh` | green: lint 0 issues, `go test -race` on 134 packages | 702 | `out/p5gate/pass-1/G5.10.log` |
| G5.1 | `phase5.sh` | green, 11 golden and catalog tests | 5 | `out/p5gate/pass-1/G5.1.log` |
| G5.2 | `phase5.sh` | red: P5.24 `mcp/args` panics → **#63**; P5.32b `TestOracleBinding` 1516 mismatches → **#64** (to 1079), rest open; 20 other oracle runs green | 4695 | `out/p5gate/pass-1/G5.2/` |
| G5.3 | `phase5.sh` | green, 23 scenarios | 708 | `out/p5gate/pass-1/G5.3.log` |
| G5.4 | `phase5.sh` | red: M16 `task_payload._mode` → **#65**; 16 of 17 green | 736 | `out/p5gate/pass-1/G5.4/5b/G5.4/replay.txt` |
| G5.4 | `phase5b.sh --only G5.4` with #65 | green, 17/17 | 753 | `runs/stage3/phase5b-G5.4-fix.log` |
| G5.5 | `phase5.sh` | green: 9 httpdiff runs, 0 differing; specdiff 0 | 179 | `out/p5gate/pass-1/G5.5.log` |
| G5.6 | `phase5.sh` | red: 379 of 387 required tests pass in both Go runs; 8 regressions against the stored `python-1.3.0` baseline (see "Still red") | 4044 | `out/p5gate/pass-1/G5.6.log` |
| G5.7 | `phase5.sh` | green: py 37, ts 23, go 15, rust 1 on both | 127 | `out/p5gate/pass-1/G5.7.log` |
| G5.8 | `phase5.sh` | green: mcpdiff 1338 calls, 0 differences | 143 | `out/p5gate/pass-1/G5.8.log` |
| G5.9 | `phase5.sh` | green: 38 invariants on Python, Go inside the accepted rows | 1854 | `out/p5gate/pass-1/G5.9.log` |
| G5.11 | `phase5.sh` | green, 36 scenarios | 1712 | `out/p5gate/pass-1/G5.11.log` |
| H6 pass 1 | `scripts/harness/h6-repeat.sh --runs 10 --jobs 4` (exact-mock, 31 scenarios × 10 runs) | green: 1395 of 1395 pairs identical, 0 replay misses, 0 failed runs; L01 identical with 35 of its 45 pairs under the accepted H-72 tie | 1458 | `runs/h6-pass1/report.json` |
| H6 pass 2 | the same | green, the same counts | 1486 | `runs/h6-pass2/report.json` |
| integration | `go test -tags integration ./...` | 130 packages ok; 13 failed because Postgres could not get a SysV shared-memory segment (`kern.sysv.shmmni` is 32 and other jobs held 18). With `-p 1`, 12 of the 13 pass. `internal/reflect` `TestAgentReplay` first needs `scripts/p5/agent-snapshot.sh` (295 s); then 16 of 17 pass and R05 fails (see "Still red") | 360 + 203 + 38 | `runs/stage3/go-test-integration*.log` |
| seeds | `tools/pyoracle/seeds.py --check` | green, 2240 seeds in 45 files (2335 in 49 with #57) | 30 | `runs/stage3/tools_pyoracle_seeds.py.log` |
| selftest | `tools/pyoracle/selftest.py` | red: 36 failures → **#57**: 1 left (`recall.consolidation_recall`) | 26 | `runs/stage3/selftest.log` |
| schemas | `tools/schemas/dump_schemas.py --check` | green | 55 | `runs/stage3/tools_schemas_dump_schemas.py.log` |
| prompt goldens | `tools/prompts/render_goldens.py --check`; `tools/prompts/extract.py --check` | green: 805 cases; 95 prompt files | 2, 3 | `runs/stage3/tools_prompts_*.log` |

The reflect `done-default-*` and `next-call-default` goldens that #53 regenerated are Python 1.3.3 output:
`dump_schemas.py --check` renders them again from the 1.3.3 venv in a temporary directory and compares bytes (ok),
and 1.3.3's `engine/reflect/tools_schema.py` has no `depth` argument, like the goldens.

## PRs (into `sync/1.3.3`)

| PR | Gate | Cause | Change |
|---|---|---|---|
| #56 | gate-config | `configresolver` compared a bank or strategy chunk size in characters to the completion budget in tokens; 1.3.3 converts at 4 chars per token (`89c47b2c5`). The startup check had it since #44 | `validateCompletionBudget` in tokens, with the 1.3.3 message |
| #57 | selftest | 34 registry functions had no seed that answers ok; 32 render seeds printed the wall clock to the minute, so two server runs differed across a minute boundary (2 of 5 runs) | 95 new seeds for 33 functions; the render seeds pin `now` |
| #58 | G3-A | 8 packages in parallel, each with GOMAXPROCS oracle processes: on a loaded host the first call of a fresh process (imports, dateparser load) passes the 30 s call timeout | `go test -p 1` for G3-A |
| #59 | G4.3 | 20 upstream tests new in 1.3.3 had no row in `docs/port/upstream-tests-phase4.tsv`; one was renamed | 20 `covered-by` rows pointing at the lanes' Go tests |
| #60 | G4.2 | `0d8e4017a` removed the knowledge-ingest 429 deferral; the catch-up log had triaged it as "Go never had it", but Go had it | the deferral and its 15 s backoff removed; matrix golden regenerated |
| #61 | G4.9 | stage 1b's `expect_violations` H-20 on C01 holds only on the frozen clock; on the real clock the violation does not occur and the gate called the expectation stale | on the real clock, only expectations that are seen are kept |
| #62 | G4.4 | Q1L hit TLC's 30-minute default under load (1561 s quiet, 2211 s here) | `\* timeout-min: 60` in `tla/cfg/Q1L.cfg` |
| #63 | G5.2 P5.24 | the oracle normal form had no case for the interface field `observation_scopes` (new retain-tool parameter) and panicked | test helper only |
| #64 | G5.2 P5.32b | pydantic reads `+4`, `5.`, `.5` as Unix timestamps; Go said `input is too short`. Seen on the new `sessions/search` datetime parameters | `timestampOf`/`floatOf` take a sign and an end dot |
| #65 | G5.4 M16 | an explicit full refresh that folds into a parked one released the park, then added `_mode=full`; Go's worker claimed the row in between | upgrade first, then release |

## Still red

1. **The system-test suite is still at 1.3.0** (G4.7, G5.6). `harness/systest` is the v1.3.0 copy
   (`scripts/harness/setup-systest.sh` `TAG=v1.3.0`, the client path `.ref-v1.3.0/hindsight-clients/python` in
   `harness/systest/pyproject.toml`), and G5.6 compares Go 1.3.3 with the stored `baselines/python-1.3.0` runs.
   `hindsight-system-tests` changed in 76 files between v1.3.0 and v1.3.3. The 8 G5.6 regressions:
   - `test_115_retried_replace_keeps_the_newer_version`, which also fails in G4.7. The 1.3.0 test asserts that the
     older retain is still pending while the newer one runs. Go now follows `d61be0d44` (#7557, "a retry holds the
     line"), and 1.3.3 rewrote this test to assert that order.
   - `test_35_pages` (2) and `test_38_page_tag_filter` (3): the 1.3.0 client's `PageSearchResult` rejects the 1.3.3
     response ("2 validation errors").
   - `test_19_reranker_failover`: the failover warning's id must match the recall's start line.
   - `test_34_refresh_failure_pause`: "a refresh failed by a reranker outage runs again on the next consolidation"
     (`assert 1 == 0`).

   The last two need a look against the 1.3.3 suite before anyone calls them Go bugs: both areas changed in 1.3.3
   (`8fcc7d992` and #7456 for the pause). Work: move the suite, the client and the extension export to v1.3.3,
   re-record the Python baseline (`scripts/harness/systest_baseline.py`), then run G4.7 and G5.6 again. This is
   larger than a stage-3 fix.
2. **P4.27 `n5_dangling_source`** (`tools/repro/n5_dangling_source.py`, FC4-23). The control arm times out at
   `r.answer("J1", "f1", "create")`. Python 1.3.3 rejects the scripted answer "update o1" ("Batch consolidation:
   rejected update — observation … not in the recall pool"). After that, f1's batch never reaches the LLM barrier.
   The seeded `o1` (tags `{a,b}`, mode `combined`) is no longer in the recall pool of the fact's scope. The likely
   cause is `9965684c9` ("a scope only finds and rewrites its own observations"). The repro has to seed its
   observation in the scope 1.3.3 searches, and then show whether the counterexample still reproduces. Owner L2.
3. **Page and mental-model search `min_scores` 400 text** (L4; `internal/httpapi/handlers/pages.go`
   `pageMinScoresQuery`). Python decodes the parameter with `MinScores.model_validate_json`, so a JSON syntax
   error carries pydantic's jiter error. Go reports Python's `json.loads` message instead:
   - Python: `[{'type': 'json_invalid', …, 'msg': 'Invalid JSON: expected value at line 1 column 1', …}]`
   - Go: `Expecting value: line 1 column 1 (char 0)`

   Go needs jiter's messages (`expected value`, `trailing characters`, `EOF while parsing a value`, … with line
   and column). There is also a test gap. The binding comparison server (`compare_test.go` `goServer`) installs
   only the `tag_groups` dependency hook, not the handlers' `refuseBadTagGroups`. So `TestGolden422` cases 054,
   071 and 072 and the binding oracle do not see this 400. With the real hook, the 1079 remaining P5.32b
   mismatches are all this class, and `TestGolden422` fails on those three cases until the messages match. The
   hook change waits for the message port.
4. **`internal/reflect` `TestAgentReplay` R05-absent-before-recall** (integration tag, L4). The test replays on
   Python's agent snapshot through the in-process tools (`agent_replay_test.go`), and Go's
   `search_mental_models` gives the one hit `relevance` 0.5 where the recording has Python's 1.0. That is 2 replay
   misses at step `05-reflect-absent`. G5.3 replays the same scenario through the Go server on a database Go built,
   and it is green there. So the 0.5 shows up when Go searches mental models that Python wrote. That points at the
   mixed-fleet case (Python-written rows, Go search), not only at the test. Not investigated further: a likely
   place is how the keyword arm of mental-model search reads Python-written rows (#41, `3373e945`).
5. **`selftest.py`**: `recall.consolidation_recall` has no ok seed. It needs a database with a bank. Either the
   self-test exempts database-only functions, or the function gets a `dsn: null` mode like `recall.arms` (#57
   lists both).

## Found on the way, not changed

- A float timestamp in milliseconds keeps its fraction as seconds in Go's datetime binding. pydantic gives
  `1700000000000.5` → `…:20.000500`, Go gives `…:20.5`. This predates 1.3.3.
- `TestOracleWords` and `TestOracle/SplitHistory` (`prompts/reflect`) are slow, not stuck. SplitHistory runs
  about 18 ms per case in Go, 1848 s for N=100000 under load.
- The hsrun `go build` uses VCS stamping. A `reference` symlink, which the lane brief suggests, breaks every
  hsrun pair. A `git clone --shared` checkout works.

## Not run here

`hybrid-live` (OpenRouter), G3 family and G4.10 (familyclaw), the family-copy rehearsal, the Linux platform
workflow.

## Final run

**Result:** on `sync/1.3.3` at `a8ffc25a` (PRs #56–#76 merged), every gate below is green except G5.9. G5.9 failed
on two system tests that are new in the 1.3.3 suite. The violation is H-59, and Python shows it on the same two
tests, so the accepted-rows file was missing them. #77 adds them to the H-59 row. G5.6 and
G5.9 then ran again on the #77 branch and are green. No Go code changed. The tree is ready to merge into `main` once
#77 is merged.

Measured 2026-12-20, 14:18–23:38, in a fresh clone set up as in "How it was measured": `reference` a
`git clone --shared` at v1.3.3, `.venv-ref` a symlink, `build-faketime.sh`, `setup-systest.sh` (suite at v1.3.3),
`agent-snapshot.sh` (302 s), `doctor.sh` ok, and the stage-1b snapshots. `HS_NO_CACHE=1`, one gate script at a
time; `phase4.sh` and `phase5.sh` ran with `--jobs 2`. Load average 4–15. There were no LLM calls and no
recordings. Evidence paths are in the run directory.

| Gate | Command | Result | Time (s) | Evidence |
|---|---|---|---|---|
| G1 cloud | `make -k gate-p1-cloud` | green: gate-config included; schemagate 42/42; httpdiff 13 corpora, 0 differing; specdiff 0; http-hs 0; sdk; auth 403 requests, 0 differing; db-p1 8 packages × 2 profiles; golangci-lint 0 issues; devcheck 0 problems; funcscan ok | 880 | `runs/s3final/gate-p1-cloud.log` |
| G2.3 | `scripts/gate/phase2-mock.sh` | green, 59/59 | 1680 | `out/mock/summary.json` |
| G2.4/2.5 | `scripts/gate/phase2-replay.sh` | green, 112/112 | 3724 | `out/replay/summary.json` |
| G3 public | `scripts/p3/gate.sh public` | green: A (20 tests), B, C, D-E1…E5b (self and Python–Go; deviated rows are the 4 `uc-017` queries, P3-D2), E, F, G, H, I, J, K, M3a-graph-order | 3436 | `runs/s3final/p3-public.log`, `out/p3/gate-public/` |
| G4.4 | `phase4.sh --full` | green; slowest cfg 1642 s | 3962 | `out/phase4-full/G4.4.log` |
| G4.3 | `phase4.sh --full` | green: 16 packages under `-race`; `check_upstream_tsv.py` 558 rows, 0 errors | 332 | `out/phase4-full/G4.3.log` |
| G4.1 | `phase4.sh --full` | green, 9 GoldenSQL tests | 16 | `out/phase4-full/G4.1.log` |
| G4.2 | `phase4.sh --full` | green: 18 oracle targets, 7 292 486 cases; the one target with mismatches is the IDNA-host deviation (DV4-40, reported, not gated) | 217 | `out/phase4-full/G4.2.log` |
| P4.27 | `phase4.sh --full` | green, 15 repros, 0 problems (N5 included) | 84 | `out/phase4-full/P4.27.log` |
| P4.16 | `phase4.sh --full` | green, specdiff 0 violations | 11 | `out/phase4-full/P4.16.log` |
| P4.24 | `phase4.sh --full` | green, 18 requests, 0 differing | 11 | `out/phase4-full/P4.24.log` |
| G4.5 | `phase4.sh --full` | green, 80/80 | 3903 | `out/phase4-full/replay/summary.json` |
| G4.8 | `phase4.sh --full` | green | 1327 | `out/phase4-full/stress/verify.json` |
| G4.9 | `phase4.sh --full` | green, C01–C15, 5 runs each | 983 | `out/phase4-full/prod4/metrics.json` |
| R-hybrid-ported | `phase4.sh --full` | green, 60/60, 0 of 375 requests to Python | 2386 | `out/phase4-full/hybrid-ported/summary.json` |
| R-hybrid | `phase4.sh --full` | green, 60/60 (R39 included), 74 of 130 consolidations by Go | 2378 | `out/phase4-full/hybrid/summary.json` |
| phase4 total | `phase4.sh --full --jobs 2 --only` the 12 targets above | 12/12 green | 8606 | `out/phase4-full/summary.json` |
| G4.7 | `phase4.sh --full --only G4.7` | green: 3 runs, 121 passed in every run, as in the 1.3.3 baseline (122 tests, 1 deselected) | 971 | `out/phase4-g47/G4.7.log` |
| G5.10 | `phase5.sh` | green: lint 0 issues, `go test -race` 134 packages | 443 | `out/p5gate/pass-1/G5.10.log` |
| G5.1 | `phase5.sh` | green, 11 tests | 3 | `out/p5gate/pass-1/G5.1.log` |
| G5.2 | `phase5.sh` | green: 22 oracle runs, 0 mismatches, no ULP allowance (P5.24 and P5.32b included) | 4848 | `out/p5gate/pass-1/G5.2/` |
| G5.3 | `phase5.sh` | green, 23 scenarios | 741 | `out/p5gate/pass-1/G5.3.log` |
| G5.4 | `phase5.sh` | green, 17 scenarios, 366 steps | 750 | `out/p5gate/pass-1/G5.4.log` |
| G5.5 | `phase5.sh` | green: 9 httpdiff runs, 0 differing; specdiff 0; reflect 406 observations, 0 differing | 177 | `out/p5gate/pass-1/G5.5.log` |
| G5.6 | `phase5.sh` | green on the 1.3.3 suite: 446 required, 446 passed in both Go runs, 0 regressions; stub requests of 30 stories, 0 differences | 2337 | `out/p5gate/pass-1/G5.6.log` |
| G5.7 | `phase5.sh` | green: py 37, ts 23, go 15, rust 1 | 121 | `out/p5gate/pass-1/G5.7.log` |
| G5.8 | `phase5.sh` | green: mcpdiff 1338 calls, 0 differences | 130 | `out/p5gate/pass-1/G5.8.log` |
| G5.9 | `phase5.sh` | red: the Python proof is green (38 invariants), but each Go run has 2 `links_semantic_self_once` rows outside the accepted rows → **#77** | 1906 | `out/p5gate/pass-1/G5.9.log` |
| G5.11 | `phase5.sh` | green, 36 scenarios | 1656 | `out/p5gate/pass-1/G5.11.log` |
| G5.6 + G5.9 | `phase5.sh --only G5.6,G5.9` on the #77 branch | green: G5.6 446/446 in both Go runs, 0 regressions; G5.9: each Go run has 8 violations, all inside accepted rows, 0 other. The Python proof is the one the first G5.9 built in this clone (`phase5b.sh` reuses `runs/p5/invariants-python.json` while the invariant SQL is unchanged) | 2376 + 7 | `out/p5gate-g59/` |
| H6 | `scripts/harness/h6-repeat.sh --runs 10 --jobs 4` | green: 31 scenarios × 10 runs, 1395/1395 pairs identical, 0 misses, 0 errors; L01 35 of 45 under H-72 | 1429 | `runs/h6-final/report.json` |
| integration | `go test -count=1 -tags integration -p 1 ./...` | green: 143 packages ok, 0 failed (`internal/reflect` `TestAgentReplay` included) | 921 | `runs/s3final/go-test-integration.log` |
| lint | `make lint` | 0 issues | 16 | `runs/s3final/lint.log` |
| devcheck | `go run ./tools/devcheck` | 0 problems (328 deviation rows) | 4 | `runs/s3final/devcheck.log` |
| funcscan | `go run ./tools/funcscan --check` | ok, 330 functions | 2 | `runs/s3final/funcscan.log` |
| seeds | `tools/pyoracle/seeds.py --check` | up to date, 2342 seeds in 49 files | 9 | `runs/s3final/seeds.log` |
| selftest | `tools/pyoracle/selftest.py` | ok: 2342 seeds, 378 functions answered | 44 | `runs/s3final/selftest.log` |
| schemas | `tools/schemas/dump_schemas.py --check` | ok | 35 | `runs/s3final/dump_schemas.log` |
| prompt goldens | `render_goldens.py --check`; `extract.py --check` | ok: 805 cases; 95 prompt files, 0 uncovered literals | 4, 5 | `runs/s3final/render_goldens.log`, `runs/s3final/extract.log` |

The 1.3.3 suite added two tests to `test_15_memory_curation.py`: `test_the_curated_memory_comes_back_typed`
(#7124) and `test_a_cleanup_invalidates_many_memories_in_one_call` (#7708). The G5.9 violations are on these two.
Both tests invalidate a memory, and an invalidation deletes the fact's semantic self-link (H-59). On Python 1.3.3,
`run-systest.sh --label py-t15 -- tests/test_15_memory_curation.py` passes 8 tests and shows the same 5
`links_semantic_self_once` rows as Go: the 3 tests the H-59 row already named and these 2.

Not run: `hybrid-live` (dropped by the coordinator: prod is go-only); G3 family, G4.10 and the family-copy
rehearsal, all three need familyclaw. `phase4.sh` did not repeat R-phase2-mock, R-phase2-replay and R-p3: they ran
on the same commit above.
