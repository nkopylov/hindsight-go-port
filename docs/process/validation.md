# Validation: layers, verdicts, evidence

How the Hindsight 1.3.0 → Go port is checked, and how implementers and verifiers split the work. The plan
(`docs/plan/README.md`, D13 and D14) and the phase files define *what* each gate checks. This file describes how the
checks are run and judged. No layer makes paid LLM calls, except the live smoke (D13).

## 1. Layers

| Layer | What it proves | Tools |
|---|---|---|
| Oracle | A Go function returns what the Python 1.3.0 function returns on the same input. | `internal/harness/oracle`, `tools/pyoracle/server.py` (D2) |
| Goldens | Rendered prompts, 422 bodies and previews are byte-equal to Python's. | `testdata/prompts/golden`, `testdata/golden` |
| Two-server scenarios | Python and Go run the same YAML scenario on the harness clock and must match in the canonical dump, in the per-step SQL multisets and in the HTTP answers. | `hsrun`, `internal/harness/scenario`, `hsdump`, `httpdiff`/`specdiff`, `hsrun recall-compare` |
| LLM stand-ins | The scenarios above run without a live LLM: phase-0 recordings are replayed, `hsfakellm` is a deterministic upstream, and the profile `exact-retain-mock` uses Python's MockLLM. | `hsreplay`, `hsfakellm`, `scripts/gate/phase2-{mock,replay}.sh` |
| Invariants | The harness SQL invariants hold after every scenario, and on prod. | `harness/sql/invariants/*.sql`, `internal/harness/invariants` |
| TLA+ | The queue and worker protocol satisfies its safety and liveness properties. | `tla/`, `tools/tla/run.sh` (TLC) |
| Repros | Each bug that was found stays reproduced on Python and stays fixed (or accepted) on Go. | `tools/repro/run_all.py`, `hsstress repro-*` |
| Stress | A mixed Python and Go fleet with `kill -9` keeps the invariants, and no task runs twice. | `hsstress` (G4.8) |
| Hybrid gate | `hsfront` → Go, with a fallback to Python, ends in the same dump as Python alone. | `scripts/gate/hybrid.sh` (G6.D1) |
| Live smoke | A real-LLM session on a copy of familyclaw passes the structural checks. This layer is paid and runs only under the spend cap. | `scripts/gate/hybrid-live.sh` (G6.D2) |
| Canary and status on prod | After each rollout, the services are up, the canary retain in `hs-canary` completes, and the prod invariants are 0. | `deploy/familyclaw/status.sh --expect hybrid` (G6.D3) |

Gates combine these layers per phase: `scripts/gate/phase2-*.sh`, `scripts/p3/gate.sh`, `scripts/gates/phase4.sh`
and `scripts/gates/phase5a.sh`. Each gate writes a `summary.json`.

## 2. Verifier verdict classes

Each failed criterion gets exactly one class, with its evidence. **Only `defect` triggers a fix round.**

| Class | Meaning | Required evidence | What happens |
|---|---|---|---|
| `defect` | The task's own code or harness is wrong against Python 1.3.0 or against the task's criterion. | A failing command, the diff from Python, and the code location. | Fix round. |
| `out-of-scope` | Read literally, the criterion covers behaviour that another task or a deviation row owns. | The owning task id or the `docs/deviations.md` row. | Recorded in the report. No fix. |
| `needs-later-task` | The criterion depends on a task that is not built yet (plan ordering). | The task id that it waits for. | Recorded. Checked again when that task lands. |
| `env-flake` | The failure comes from the environment, not from the code under test. | An environmental signature in the failing run: a timeout, a port collision, OOM or a full disk, a missing tool, or the Python-vs-Python control diverging in the same run. A rerun that passes is not a signature. | Repeat under `heavy.sh`. If it fails again with the same signature on an idle host, it is a `defect`. |
| `verifier-incomplete` | The verifier could not finish: time ran out, a tool was missing, or a replay series did not complete. | What was not run. | The verification is run again, and the code is not changed. |

A Go-vs-Python mismatch (dump, SQL multisets, HTTP answers, invariants), or any failure in critical-path or
concurrency code (§3), is a `defect` even when it shows up only under load. It may be classed `env-flake` only when
the Python-vs-Python control diverged in the same run, or, outside critical-path and concurrency code, when 10
repeats under `heavy.sh` on the same commit all pass. Ten passes can miss a rare race, so for critical-path and
concurrency code only the diverged control counts.

## 3. Evidence bundles

Implementers run every check they report through `scripts/harness/evidence.sh <task-id> -- <command...>`. Each run
writes its own file, `out/evidence/<task-id>/<head>[-dirty-<diff12>]-<start>-<argv8>.json`, and no run replaces
another (`-dirty-` when tracked files differ from HEAD; `<argv8>` is a hash of the argv; `-<n>` is added on a clash).
The bundle records:

- the command (argv) and the cwd;
- HEAD at the start and at the end;
- the dirty flag, the sha256 of `git diff --binary HEAD`, the changed and the untracked paths;
- the start, end and duration;
- the exit code;
- the last 200 lines of output;
- every `summary.json` the run wrote: under `--out DIR` when the command has one, else under `out/` and `runs/`.

The bundle also records the end state: `head_end`, `dirty_end`, `diff_sha256_end`, `changed_paths_end` and
`untracked_paths_end`. The exit code passes through. The file name reflects tracked changes only; untracked files
show only in the path lists. A tracked file edited and reverted within the run does not show: only the start and
end states are recorded.

Implementers commit first and then run the bundled checks, so the bundle's `head` is the commit under review. The
report commit that follows may touch only `docs/`. The task report lists, for each reported check, its bundle path,
and also every failing bundle of the same commit and check.

The verifier reads the bundles before it runs anything:

0. Each reported check has its own bundle, and the bundle's `command` and `cwd` equal that check exactly. All
   bundles of the commit are listed with `ls out/evidence/<task-id>/<head>*`. If any bundle of the same command
   failed, that failure is classed by §2 before the passing run counts. A later pass does not erase it.
1. `head == head_end ==` the commit under review. Later commits of the same task may touch only `docs/`.
2. `dirty_end == dirty` and `diff_sha256_end == diff_sha256`: no tracked file changed during the run.
3. `changed_paths`, `untracked_paths` and `untracked_paths_end` are empty, or hold only files the check does not
   build or read. Other agents' uncommitted docs are fine. An uncommitted `.go`, `.sql`, scenario or script is not.
4. `exit_code` is 0, and the embedded summaries are green. A gate's bundle holds at least one summary.
5. The verifier then reviews the code itself.

The verifier runs the check again in full only for:

- **Gates:** `scripts/gate/*`, `scripts/gates/*` and `scripts/p3/gate.sh`.
- **Critical-path code:** the worker claim, the queue and the slots, the store transactions and the locks, the
  retain, consolidation and recall pipelines, and the `hsfront` fallback.
- **Concurrency code:** goroutines, barriers, and the waiting for quiescence.
- **A bundle that is missing or stale:** one that fails points 0–4.

Bundles live under `out/`, which is never committed.

## 4. Heavy commands and caches

- **Semaphore ([INF.3](../reports/infra/INF.3.md)):** wrap every heavy command (gates, `go test` of harness or integration packages, TLC,
  `hsstress`, replay series) in `scripts/harness/heavy.sh -- <command>`, and keep `go test -p 3`. It holds one of
  `$HS_HEAVY_TOKENS` host-wide tokens, which are 2 by default. Nested calls do not take a second token. Load
  flakes (§2 `env-flake`) are judged only on runs made under it. A bundled heavy run is
  `evidence.sh <id> -- heavy.sh -- <command>`.
- **Caches (INF.2, INF.4–INF.6):** each cache rule is in its report, `docs/reports/infra/INF.<n>.md`. Every cache
  follows these rules:
  - A cache key covers every input that can change the output: scenario and recording bytes, the profile env,
    `applied.lock`, the `.venv-ref` versions, the `hsrun`/`hsdump` version, the faketime build, the PG version and
    settings, the Go binary sha256 for Go-side results, and the spec, cfg and `tla2tools` version for TLC.
  - Each cache has a self-test that proves a cache hit equals a fresh run.
  - `HS_NO_CACHE=1` (or `--no-cache`) bypasses every cache.
  - A cache-verify mode recomputes a random sample and fails on any mismatch.
  - With and without caches, a gate reports the same verdicts. A cache changes only how long the gate takes.
  - Verifiers judging a `defect` on a cached result confirm it with `HS_NO_CACHE=1` before a fix round starts.
- **Fix rounds ([INF.4](../reports/infra/INF.4.md)):** `scripts/harness/affected.sh <base-ref>` lists the gates a diff
  can affect; a fix round may rerun only those. TLC may skip its nightly set (`tools/tla/nightly.txt`, the long
  liveness cfgs) with `HS_TLC_SKIP_NIGHTLY=1`; in `scripts/gates/phase4.sh` that is `--quick` ([INF.8](../reports/infra/INF.8.md)),
  and without `--quick` phase4.sh runs every cfg whatever the env says. Hybrid runs are cached only with `HS_CACHE_HYBRID=1`. The wave-end
  gate runs every gate in full, without `HS_TLC_SKIP_NIGHTLY` and without `HS_CACHE_HYBRID`.
