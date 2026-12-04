# FIXUPS-A: follow-ups left by the Wave A verifiers

Host: macOS 26 arm64, 2026-12-04. No LLM traffic (MockLLM + devstub only).

## 1. `oracle.Start` hung when a spawn failed

`Start` called `Close` after a failed `spawn`; `Close` drains `cap(slots)` entries and blocked forever on the
slots never filled. `Start` now stops only the processes it already started and returns the error.

- `internal/harness/oracle/oracle.go` (`Start`).
- Regression test `TestStartSpawnFailureReturnsPromptly` (`HS_REF_PY=/nonexistent`, `Procs: 3`, must return an
  error within 5 s). With the old code it fails after 5 s; with the fix it passes in 0.00 s.

```
$ go test -count=1 -v -run TestStartSpawnFailureReturnsPromptly ./internal/harness/oracle/
--- PASS: TestStartSpawnFailureReturnsPromptly (0.00s)
$ go test -count=1 ./internal/harness/oracle/      # ok 4.9 s (full suite against .venv-ref)
```

## 2. H-16: drop `idx_mental_models_embedding_hnsw` after every server start

P0.8 already does it: `cmd/hsrun/scenario.go` `pyServer.Start` runs `DROP INDEX IF EXISTS
<schema>.idx_mental_models_embedding_hnsw` after every start. Scenario runs only accept profiles with
`HSRUN_CLOCK=file` (`exact`, `exact-mock`), so the drop applies to exactly the exact profiles. The other
`proc.StartServer` callers (`hscheck` C20/C23, `hsrun check-clock`) measure the index on purpose or never
search, so they are left alone.

Scenario evidence: `hsrun run --profile exact-mock --scenario corpus/smoke/S01-retain-recall.yaml --out
runs/fixups-a/smoke` (two server starts: `python-1`, `restart_server` → `python-2`; identical: true). I opened
the run's `pgdata` afterwards. `pg_indexes` has no HNSW index at all, and `mental_models` has only its 7
non-vector indexes. C23 showed the server rebuilds a dropped index on restart, so its absence after
`python-2` shows that the drop also ran after the restart.

## 3. Invariants wired into scenarios and system tests

Scenarios: already live after P0.8/P0.9. `pyServer.Start` installs `harness._status_log` after the first server
start (`invariants.InstallStatusLog`), and the `invariants` step runs `invariants.Run` (`after-quiescence`, `Now` from
the clock file). New: `hsrun lint-corpus` requires each scenario to end with an `invariants` step (G0.11:
"after each scenario"), so the gate cannot be skipped silently. All 33 corpus scenarios already comply. The rule is
covered in `TestLintRules`.

- `internal/harness/scenario/lint.go`, `internal/harness/scenario/hermes_test.go`.
- S01 run above: `steps/11-invariants/invariants.json` `ok: true`, 29 results, `status_log_transitions` 0 rows
  (the trigger was installed), `bank_vector_indexes` skipped (`needs VECTOR_INDEX_MIN_ROWS=0`).

System tests: `scripts/harness/run-systest.sh` now builds `bin/hsrun` and defaults
`HINDSIGHT_SYSTEST_INVARIANTS_CMD="$root/bin/hsrun invariants --url {url} --dims {dim} --violations"`. Set it
empty to skip the checks. Each run writes `runs/systest/<label>-<i>.invariants.jsonl` (removed before the run).

```
$ scripts/harness/run-systest.sh --label fixups-a -- tests/test_01_retain_and_recall.py \
    tests/test_02_retrieval_strategies.py tests/test_10_documents.py tests/test_16_clear_memories.py \
    tests/test_50_banks_and_config.py
17 passed in 21.79s          # no fixups-a-1.invariants.jsonl: zero violations
$ # same hook wrapped in `sh -c` that logs each call, on test_01 + test_10:
6 passed in 11.53s; 6 hook calls (one per test), all on postgresql://hindsight:hindsight@127.0.0.1:15499/hindsight
```

## 4. C9 rerun with the corpus (Q1)

`harness/checks/C9-query-analyzer.sh --out runs/checks/C9-public` and `--private --out runs/checks/C9-private`
(both gitignored; `runs/checks/C9` refreshed with the public run). Only counts are in
`docs/research/18-phase0-checks.md` §C9.

| Run | Corpus queries | Corpus cases | `en,ru,de` ≠ all (corpus) | Total differ |
|---|---|---|---|---|
| public | 162 | 972 | 0 | 60 / 3,108 |
| `--private` | 290 (134 Cyrillic) | 1,740 | 0 | 60 / 3,876 |

Answer for Q1: with `en,ru,de` instead of all locales, 0 of 290 corpus queries (0 of 1,740 cases) change. The only
changes are the 10 es/it/pt/fr / "next week" golden queries already reported (60 of 2,136 golden cases).

## 5. Plan Appendix A: H-C3 and H-C17

`docs/plan/phase-0-harness.md` Appendix A, items 10 (H-C3: phase 1 should serve the bytes the prod-freeze
reference serves at `/openapi.json`, which differ from `hindsight-docs` in 4 multipart fields) and 11 (H-C17:
level-2 client tests under MockLLM, 27/42 as the gate, plus handling of the other 15). Same numbered
format as before.

## 6. Typo

`internal/harness/replay/proxy.go`: "keeps mand appends" → "keeps m and appends".

## 7. H-C19 → H-21

H-21 is the next free number (H-1…H-20 are taken). Renamed in `docs/deviations.md`,
`docs/research/18-phase0-checks.md`, `reports/phase0/P0.11.md` and `reports/phase0/P0.13.md`. No other references
(`grep -rn H-C19` is empty outside `reference/`).

## Checks

`gofmt -l` clean; `go vet` and `go test -count=1` on `internal/harness/{oracle,scenario,replay}` and
`cmd/hsrun` pass; `bin/golangci-lint run` on oracle and scenario: 0 issues; `hsrun lint-corpus`: ok.

## Assumptions and open issues

- `invariants.Options.VectorIndexes` is not wired into the scenario runner. Scenario runs accept only the exact
  profiles, which set `VECTOR_INDEX_MIN_ROWS=1000000000`, so it would always be false. P0.23 (built with
  `VECTOR_INDEX_MIN_ROWS=0`) has to set it, for example from the restart overrides.
- `InstallStatusLog` runs once, after the first server start. A schema that a scenario creates later (a tenant)
  would not get the trigger. No current scenario creates one.
- The systest hook runs without `--vector-indexes`, so `bank_vector_indexes` is skipped there. I did not check
  which `VECTOR_INDEX_MIN_ROWS` the systest server uses.
- Not touched: `harness/refpatch/**` and scenario determinism (RP-3, another agent).
