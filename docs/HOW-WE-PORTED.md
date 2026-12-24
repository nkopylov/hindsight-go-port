# How the port was built and checked

This is the method behind the port, for engineers who want to port a working system to another language with
coding agents and want evidence that the result behaves the same. Every number below comes from a file in this
repository, which is named next to it. The repository does not record the agents' token cost or agent-hours, so
this document gives neither.

The short version: code written by agents is cheap, so most of the effort went into the harness that judges it.
The Python original is the specification. Each claim of parity is a check that runs the original next to the
port, and each check leaves a file that someone else can inspect.

The user documentation ([README](../README.md), [getting started](getting-started.md),
[migration guide](migrate-from-hindsight.md)) avoids the project's own terms. This document and the reports use
them; they are defined here.

## Terms

- **Reference.** The Python original at the pinned upstream version: the `reference/` submodule (source) and
  `.venv-ref` (the installed package the checks run). Every check runs against it.
- **Phase, task, gate.** The [plan](plan/README.md) splits the port into phases 0–6, each into tasks. Task ids
  read `P3.15` (phase 3, task 15); dogfooding tasks are `DF*`, infrastructure tasks `INF*`. A gate (ids such as
  `G4.2`) is a script that closes a phase; it must pass twice in a row from a clean tree.
- **Plan decisions.** `D1`–`D14` are the decisions recorded in the plan (for example D9: what is not ported,
  D13: no paid LLM in tests). The 1.3.3 catch-up plan has its own, `D-1`–`D-5`.
- **Deviation.** A row in [`deviations.md`](deviations.md): an accepted difference from the original, with the
  test that pins it. `DV-*` and `P<n>-DV-*` are behaviour differences, `FC4-*` races of the original that the port
  keeps on purpose, `H-*` differences that exist only in the test harness.
- **Reference patch (refpatch).** A patch applied only to the installed reference copy to make it deterministic
  (rows `RP-*`); `reference/` itself is never changed.
- **Oracle.** A function of the original that Go tests call with generated inputs, through `tools/pyoracle`, to
  compare results.
- **Golden.** A file with the original's exact output (a prompt render, a JSON schema, a 422 body) that Go must
  reproduce byte for byte.
- **Recording, cassette.** Real LLM answers saved once and replayed (`recordings/`, `testdata/cassettes/`), so that
  tests make no paid calls.
- **HTTP diff.** One request corpus sent to both servers; the answers are compared.
- **`hsrun`.** The harness command (`cmd/hsrun`) that starts both servers, runs scenarios and compares the
  results. The other `cmd/hs*` commands are harness tools too.
- **Hybrid, `hsfront`.** Go in front of Python on one database: `hsfront` sends each request to Go and replays it
  to Python when Go answers 501 (not ported yet). Both workers share the queue.
- **Dogfooding.** Running the port in the owner's own small production instead of shadowing production traffic.
- **Evidence bundle.** The JSON record of one check run (command, commit, output, result files).
- **H6.** The determinism check: the same scenarios run twice on the reference must give identical database dumps.
- **Catch-up, drift map, stage, lane.** A catch-up follows a new upstream release. Its drift map is the list of
  checks that fail when only the reference moves to the new release, each traced to the upstream commit that
  caused it: the work list. The [catch-up plan](plan/catchup-1.3.3.md) runs in stages (0: triage, 1: schema,
  1b: re-recording, 2: port, 3: integration, 4: release), and stage 2 in parallel lanes (L1 retain, L2
  consolidation, L3 recall, L4 reflect, L5 API and platform, L6 sessions).

## 1. Setup

### Freeze the reference that production runs

For the first port, the `reference/` submodule pinned upstream commit `47831d5` (1.3.0), because the research
notes cite its line numbers. The behaviour reference was different: the PyPI wheel `hindsight-api-slim==1.3.0`,
installed from the production `pip freeze` ([plan](plan/README.md) §1 and §3). For v0.3.0 both were 1.3.3 (tag
`v1.3.3`, `b4d4232`), now they are 1.4.1 (`v1.4.1`, `7dcd90ed`), see [Following upstream](#5-following-upstream).

This mattered at once. Production was not running the `uv.lock` pins: FastAPI 0.165.0 instead of 0.136.3, and
fastmcp 4.2.6 instead of 3.4.11 ([17-prod-facts](research/17-prod-facts.md) F1). Goldens built from the lock
environment would have described a server that nobody runs. A `doctor` check compares the reference environment
with the freeze ([P0.2](../reports/phase0/P0.2.md)). The production freeze had 187 packages and did
not change during the project ([P6.0](reports/phase-6/P6.0.md)). The owner also agreed to keep production on
1.3.0 until the switch (plan §4, question 34).

The platform is part of the reference too. Python's `strftime` calls the C library. On macOS it prints year 999
as `0999`, on production's glibc as `999`. Go follows glibc, and fuzz cases with a year below 1000 are compared
only against a Linux oracle ([deviations](deviations.md) H-21). It came back on 2026-12-17: two
LongMemEval facts dated 184–205 AD printed "January 0184" on the Mac reference and "January 184" on Go and on
production Python ([P6.15b](reports/phase-6/P6.15b.md)).

### Make the original deterministic

Two runs of the original must give the same database before any comparison means something. Phase 0 built:

- a shared frozen clock (libfaketime under Python, `internal/clock` in Go);
- `PYTHONHASHSEED=0` (patch RP-1);
- eight tie-break patches to a copy of the reference (RP-3a–h). Each one is proven: a deterministic perturbation
  turns the run red without the patch, and the run is green with it
  ([PHASE0-REPORT](../reports/phase0/PHASE0-REPORT.md));
- `hsdump`, a canonical dump of the database that two runs can compare row by row.

The result: 310 runs gave 1,395 of 1,395 identical pairs, on the Mac and in a Linux container (PHASE0-REPORT,
G0.9).

### Research, then a plan with gates

Agents first wrote maps of every subsystem of the original, with `file:line` references
([`docs/research/`](research)). The plan was built from them ([`docs/plan/`](plan/README.md)): phase 0 (the
harness) and six phases. Each phase file has the same sections:

- tasks, each with a "check" that must pass before the task is closed;
- a gate: a script that must pass twice in a row from a clean tree;
- the deviations the phase expects to record;
- risks, questions for the owner with a default answer, and decisions to revisit;
- §9, a starter prompt for an autonomous session.

The starter prompt carries the rules. For phase 0, for example: write only harness paths; never change
`reference/`; a task is closed only when its check passed; accept a mismatch only after a row in
[`deviations.md`](deviations.md); put assumptions in the PR description; questions do not block, take the
default; end with the gate green twice and a report, then stop.

The plan records its decisions as D1–D14; D13 and D14 are below. It estimated about 310 agent-days and 17–21
weeks with 3–5 parallel sessions (plan §1). The git history runs from 2026-11-27 to 2026-12-17, 525 commits.

### D13: tests without a paid LLM

The owner's instruction on 2026-12-07 was to test "without an LLM: mock answers or something like that" (plan
D13). LLM answers come from three sources, in this order:

1. **Recordings.** Phase 0 recorded real model answers once. `hsreplay` replays them; a request that is not in
   the recording gets a 403, so a changed prompt fails loudly.
2. **`hsfakellm`.** A deterministic OpenAI-compatible server. It recognises fact extraction, consolidation and
   dedup prompts by their response schema and builds valid answers from the request text. Python records against
   it through its real provider code, and Go replays the recording. Fault markers in the text inject errors.
3. **Python's own MockLLM**, for the cases it covers.

The spend ledger shows what this cost. Phase 0 spent $12.40 over 37,633 calls, most of it on the AMB baselines
(PHASE0-REPORT). Phases 1 to 5 added about $0.10 together, most of it for a few natural reflect cassettes
([P5.15](reports/phase-5/P5.15.md), [P5.15m](reports/phase-5/P5.15m.md)). The ledger stood at $12.50 until the
LongMemEval run on both servers added $0.44, for $12.94 in all ([P6.15b](reports/phase-6/P6.15b.md)). The 1.3.3
run with 50 questions added $5.53, for $18.47 ([report](reports/quality-1.3.3.md)).

## 2. Verification layers

In short. Upstream's own tests are from the current version against 1.4.1, the other numbers from the last run of all gates
together, v0.3.0 against 1.3.3 ([final run](reports/catchup/stage3.md#final-run)):

- **Function oracles.** `tools/pyoracle` exposes 378 functions of the original. The standard run is 100,000
  generated cases per target, closing runs use 1,000,000, and every closing run had 0 mismatches.
- **HTTP diffs.** Phase 1: 1,440 requests; MCP: 1,338 calls; 1,369 validation-error cases. Answers are compared
  byte for byte after documented normalizations.
- **Recorded LLM traffic.** Scenarios replay recorded answers or use the deterministic fake LLM
  (`cmd/hsfakellm`); the resulting databases are dumped and compared row by row. The harness itself is
  deterministic: 1,395 of 1,395 repeated runs gave identical dumps.
- **Upstream tests.** 392 of the original's queue and consolidation tests and 338 of its MCP tests are ported to
  Go. Of upstream's 572 system tests of 1.4.1, 568 run against Go and pass ([report](reports/systest-1.4.1.md)). The
  Python, TypeScript and Go SDK suites give the same results on both servers ([report](reports/sdk-1.4.1.md)).
- **Formal models.** The queue and consolidation protocols are modelled in TLA+ (`tla/`, 32 configurations, checked
  with TLC).
- **Mixed fleet.** Python and Go workers share one queue while workers are killed (`cmd/hsstress`): 34 of 34
  handover runs, 60 of 60 hybrid-gate checks.
- **Invariants.** 37 SQL invariants (queue states, links, observation sources) are checked nightly against the
  production database (`cmd/hsinvariants`).

CI runs lint (gofmt, vet, golangci-lint, govulncheck, shellcheck, actionlint), unit tests with the race detector
and the documentation checks. The gates need the Python reference environment and run locally; see
[`CONTRIBUTING.md`](../CONTRIBUTING.md).

[`docs/process/validation.md`](process/validation.md) lists the layers. The main ones, with one measured result
each:

| Layer | What it shows | One result | Source |
|---|---|---|---|
| Function oracles | a Go function returns what the Python function returns on the same input | 18 targets, about 7.45 million cases, 0 mismatches (G4.2) | [phase-4](reports/phase-4.md) |
| Goldens | prompts, schemas and 422 bodies are byte-equal | 601 golden renders (G0.5) | PHASE0-REPORT |
| HTTP diffs | both servers answer a request corpus the same | 1,440 requests, 0 differing; 1,369 validation cases | [phase-1](reports/phase-1.md) |
| Two-server scenarios | same scenario, same dump, same SQL per step, same answers | 112 replayed retain scenarios (G2.4) | [phase-2](reports/phase-2.md) |
| TLA+ | the queue and consolidation protocols keep their safety properties | 32 configurations equal `tla/expected.json` | phase-4 |
| Repros | each race the model found is reproduced on Python 1.3.0 | 15 repros, 0 problems | phase-4 |
| Mixed fleet | Python and Go workers share one queue under `kill -9` | 34 of 34 handover scenarios | [DF4.1](reports/dogfood/DF4.1.md) |
| Hybrid gate | `hsfront` → Go with Python fallback ends in the same dump as Python alone | 60 of 60 | DF4.1 |
| Upstream tests | the original's own system tests run against Go | 387 of 387 required elements | phase-5 |
| Invariants | SQL invariants hold after every scenario and on production | 37 of 37 on a restored production copy | [P6.9](reports/phase-6/P6.9.md) |
| Quality | retrieval and answer quality match | SciFact nDCG@10 0.5229 on both; LongMemEval 15/20 vs 13/20 | [P6.15a](reports/phase-6/P6.15a.md), P6.15b |

### Function oracles

`tools/pyoracle` is a JSON-lines server that runs inside the reference environment. Go tests send
`{"fn", "args"}` and compare the answer, error class and message included. Floats travel as their exact bits
([P0.13](../reports/phase0/P0.13.md)). The standard run is 100,000 cases per target; the closing runs use 1e6
([P2.39](reports/phase-2/P2.39.md)).

The oracles caught things a reader would not:

- The fuzzer sent a date-offset walk into an endless loop. The cause was Go's `time.Location.ZoneBounds`, which
  can return a stale end bound at a year boundary (year 7777, `Europe/Berlin`). The walk now steps forward
  ([P2.19](reports/phase-2/P2.19.md)).
- An integer timestamp beyond int64 got pydantic's `datetime_type` error in Go, `datetime_parsing` in Python. The
  binding oracle found it at 100,000 cases ([P5.32](reports/phase-5/P5.32.md)).
- The research note said an MCP `trigger` sent as a JSON string would be parsed. The oracle showed Python
  refuses it ([P5.24](reports/phase-5/P5.24.md)). The note was wrong; the oracle was the spec.

Oracles also decided build-or-borrow questions. An adapter to an existing Go date parser matched Python on 87.46 %
of the rows, under the 95 % threshold set beforehand ([P3.14](reports/phase-3/P3.14.md)). The port got its own
en/ru/de date search instead, which matches all 3,022 rows ([P3.15](reports/phase-3/P3.15.md)).

### TLA+ where tests do not reach

The queue (`tla/QueueTLA.tla`) and consolidation (`tla/ConsolidationTLA.tla`) are modelled one SQL statement per
step, and each action is mapped to the Python code ([MAPPING](../tla/MAPPING.md)). TLC checks 32 configurations;
G4.4 takes about 3,270 s ([phase-4](reports/phase-4.md)).

The models found races in the original, not only the ones expected. Examples
([19-queue-findings](research/19-queue-findings.md), [deviations](deviations.md) FC4-*):

- **N1 (FC4-17).** Cancel, then retry, of a running operation: a second claim runs it twice, or the old executor
  marks the re-queued row completed and the retry never runs.
- **N2 (FC4-18).** Two workers can hold `processing` rows for one document or bank, without any cancel. This one
  matters for the hybrid, where Python and Go both claim.
- **N4, N5 (FC4-22, FC4-23).** Consolidation can stamp a fact into no observation, or leave an observation citing
  a deleted fact.

Every violation is either reproduced against Python 1.3.0 by a script in `tools/repro/`, or recorded as a sound
over-approximation (Q7, FC4-15). The port keeps these races on purpose: the default is to replicate the
original's behaviour and let the owner decide on fixes (plan D12). `tla/expected.json` pins every verdict, so a
change in the model or the code that changes one fails the gate.

### Mixed fleet and handover

`hsstress` runs Python and Go workers on one queue and kills them. G4.8 runs 3 seeds × 3 fleets, with 10
`kill -9` in each mixed and hybrid run ([phase-4](reports/phase-4.md)). Before each task type moved to Go, a
handover check ran each scenario on the mixed fleet and on a pure-Python control: 15 of 15 for consolidation
([P6.2](reports/phase-6/P6.2.md)), then 34 of 34 for mental-model refresh and webhook delivery (DF4.1).

### Evidence bundles

`scripts/harness/evidence.sh <task> -- <command>` runs a check and writes a JSON file: the command, HEAD at the
start and the end, whether the tree was dirty and the hash of the diff, the exit code, the last 200 lines of
output, and every `summary.json` the run wrote ([INF.1](reports/infra/INF.1.md)). No run replaces another, so a
failing run stays next to a later passing one.

Implementers commit first and then run the bundled checks. A verifier reads the bundles before running anything:
same command, same commit, no file changed during the run, green summaries
([validation](process/validation.md) §3). It re-runs in full only gates, critical-path code (claim, queue,
transactions, pipelines, the fallback) and concurrency code. The wrapper costs about 1 s per command (INF.1).

## 3. How the agents were organized

A coordinator handed out tasks in waves ([phase-6 plan](plan/phase-6-shadow-cutover.md) §0). Each task had an
implementer agent and, separately, a verifier agent; a failed verdict started a fix round. Every task wrote a report to
[`docs/reports/`](reports). The coordinator deployed to production; agents did not.

All of this ran on one 18-core Mac with a shared worktree. That caused most of the friction:

- **Verifiers repeated work and failed for the wrong reasons.** In the dogfood-2 wave there were 125 verifier runs
  and 42 fix runs for 76 implementers. About a third of the 55 failed verdicts were not defects (INF.1). Five
  verdict classes followed: `defect`, `out-of-scope`, `needs-later-task`, `env-flake`, `verifier-incomplete`. Only
  `defect` starts a fix round. A Go-vs-Python mismatch in critical-path or concurrency code stays a `defect`
  unless the Python-vs-Python control diverged in the same run (validation §2).
- **Load broke timing-sensitive checks.** A Python control missed its own 2 s wall limit at host load about 24
  ([phase-4](reports/phase-4.md), run B). A regression run hit oracle timeouts at load about 40
  ([regression](reports/phase-6/regression.md)). `heavy.sh` now limits heavy commands to 2 host-wide tokens, and
  `go test` runs with `-p 3` ([INF.3](reports/infra/INF.3.md)).
- **Shared files.** Another agent edited gate scripts during a gate run (phase-4, run B). A commit carried another
  task's changes ([P5.14](reports/phase-5/P5.14.md)). Bundles record changed and untracked paths for this reason.
- **Gates were slow.** Result caches keyed on every input cut `phase2-mock` from 1,416 s to 230 s and `hybrid.sh`
  from 1,858 s to 884 s ([INF summary](reports/infra/summary.md)). Acceptance runs turn every cache off
  (`HS_NO_CACHE=1`).
- **Checks drifted.** `devcheck`, which checks the deviations table, had not run over it since phase 1. In the
  final regression it rejected 141 newer rows and found 12 broken ones. CI runs it now (regression).

A "Go defect" was often the original's behaviour. In the stress gate, Go fleets violated
`links_semantic_self_once` while the Python controls were clean. A deterministic repro then showed the same on
Python, and later rounds hit the Python controls too: 3 of 10 Go-including runs, 2 of 5 Python controls
([P4.31](reports/phase-4/P4.31.md), FC4-21). In phase 5, a check of system-test request counts failed on Go. In
40 repeats the same thing happened 7 times on Python and once on Go; the check had known only seven Python runs
([phase-5](reports/phase-5.md)); its reference set now holds 39 Python runs. Hence the rule in validation §2: a
mismatch is judged against a Python-vs-Python control in the same run, not against a belief about Python.

## 4. Dogfooding (D14)

The plan first had a production shadow of at least 14 days. The owner dropped it on 2026-12-09: the server is a
personal assistant with "two requests a week" in production (plan D14). The replacement:

- **Synthetic parallel runs on every wave:** the phase gates, plus a hybrid gate that runs the same session
  through `hsfront` into Go with a Python fallback, and separately into Python alone; the dumps must match.
- **Hybrid in production:** `hsfront` on `:8888` sends each request to Go; on a 501 (route not ported) it
  replays the buffered request to Python 1.3.0. Both workers share the queue with distinct worker ids. Task types
  and routes move to Go wave by wave.
- **Safety:** a daily `pg_dump` checked with `pg_restore --list`, a dump before each deploy, one-command
  rollback, and nightly invariants on the production database at 03:30 UTC (P6.9).

The hybrid ran from 2026-12-09. Over 7 days before 2026-12-15, 47 of 49 requests went to Go; the other 2 were the
deploy's own MCP check ([P6.0](reports/phase-6/P6.0.md)). From 2026-12-17 Go also ran every task type it
supports. On 2026-12-18 Go took over alone and Python was removed from the host; the switch was rehearsed first on
a copy of the production database: 1.4 s of downtime, 133 of 133 recall answers unchanged
([P6.17a](reports/phase-6/P6.17a.md)). The upgrade to v0.3.0, which migrates the schema, and its rollback were
rehearsed the same way ([upgrade drill](reports/catchup/upgrade-drill.md)). The deploy kit is in
[`deploy/`](../deploy).

## 5. Following upstream

- The port follows one upstream release at a time; `reference/` pins it.
- [`catchup.md`](catchup.md) is the monthly routine:
  1. `go run ./tools/upstreamdiff` lists the upstream commits since the pin and flags changes to schema
     migrations, prompts, the OpenAPI spec and configuration.
  2. Each commit gets a decision: port, defer or skip, recorded in [`catchup-log.md`](catchup-log.md).
  3. Ported changes come with their oracle cases, goldens and re-recorded cassettes.
- New upstream migrations are hand-written SQL in an overlay (`internal/db/schema/migrations/`), rehearsed with
  `tools/schemagate`: Go's migrated schema must dump equal to the one Python's alembic produces
  ([P6.20](reports/phase-6/P6.20.md)).
- A user-visible difference without a row in `deviations.md` is a bug. Use the "Differs from Hindsight" issue
  template.

The plan measured 233 upstream commits in 30 days. Full parity would cost about 10–20 agent-days a month; triage
about 0.5–1 day (plan §1).

**The first full sync, 1.3.0 → 1.3.3** ([plan](plan/catchup-1.3.3.md), [log](catchup-log.md),
[reports](reports/catchup)). 199 upstream commits: `upstreamdiff` proposed 147 port, 41 defer, 11 skip, with 8 new
migrations and 30 changed prompts. Stage 0 moved the reference to 1.3.3 with Go unchanged and wrote the drift map.
Stage 1 ported the migrations; stage 1b re-recorded the LLM traffic with Python 1.3.3 on a local model. Six lanes
ported the code in parallel, each closing when its drift-map rows were green. Stage 3 ran the full gate set on the
integrated branch with no LLM calls ([final run](reports/catchup/stage3.md#final-run)), and v0.3.0 was released
([notes](releases/v0.3.0.md)). The estimate was about 45 agent-days.

## 6. Honest limits

- **Not ported:** non-Postgres backends, extensions written in Python, and some smaller things
  ([list](../README.md#differences-from-hindsight)). The first plan (D9) also left out knowledge banks, files, export and import,
  local models, LLM chains and the Batch API; v0.4.0 to v0.13.0 added them. Go runs 14 of 15 task types.
- **Production is small.** One bank, 119 memory units, 27 queue operations, none in the 14 days before 2026-12-15
  (P6.0). Production use is a smoke test; the gates are the evidence.
- **Speed was checked late.** Until December 2026 latency had been compared only with Python 1.3.0. The first side-by-side
  benchmark against 1.3.3 showed that v0.3.0 used more CPU than Python for recall and reflect. The causes (token
  counting, a sort key, the date model) are fixed in v0.3.1 ([log](catchup-log.md), [earlier benchmarks](benchmarks/history.md)).
- **The models are bounded.** One bank, 2 workers with 2 slots, bounded crashes and retries; graph maintenance,
  Batch-API recovery and row deletion are not modelled ([MAPPING](../tla/MAPPING.md)). TLC proves the model, and
  `MAPPING.md` is the argument that the model matches the code.
- **Known races are kept.** FC4-2, FC4-11 and FC4-15 to FC4-23 behave as in Python until the owner decides
  ([phase-4](reports/phase-4.md)).
- **Some paths never met the real service.** The providers with a key of their own (Anthropic, Gemini, Bedrock, Vertex AI and others),
  most hosted embedders and rerankers, and the file stores were compared with recorded or fake services. The logins of Claude
  Code and Codex were tried with real accounts. The planned live confirmation recording of the phase-2 corpus was not made.
- **Quality evidence is thin.** LongMemEval used 50 questions of one category: Python 1.3.3 42, Go 43, the same verdict on
  49 ([report](reports/quality-1.3.3.md)). With 1.3.0 and 20 questions it was 15 and 13 (P6.15b). LoCoMo and the judged
  evals on Go are not run. The search itself was compared on 1.4.1: the same scores for each of 50 SciFact queries, and the same 11 of 19
  recall cases passed ([report](reports/quality-1.4.1.md)).
- **Platforms.** The phase-5 gate closed on the Mac; its Linux run was not made then (phase-5). For v0.3.0 the
  Linux platform workflow, the live hybrid run and the gates on the private corpus were not run
  ([stage 3](reports/catchup/stage3.md)).
- **Not measured:** LoCoMo on Go, banks of more than a few thousand memories, runs of many hours.

## 7. How it was built

The port was written by AI coding agents (Claude Code, many agents working in parallel) under one human's
direction. The first port took about three weeks, from 2026-11-27 to 2026-12-17: 525 commits, about 295,000
lines of Go, of which 104,000 are tests. Agents wrote the code and the checks; independent agents verified each
task before it was accepted. The plan, the decisions and every report are in the repository.

The approach, in order:
1. **Research** ([`docs/research/`](research)): maps of every subsystem of the original, with file and line
   references.
2. **Plan** ([`docs/plan/`](plan/README.md)): phases with tasks, acceptance checks and gates, and the decisions
   D1–D14: what not to port, how to test without paying for an LLM, dogfooding instead of shadow traffic.
3. **Phase 0, harness:** the pinned reference environment, a deterministic clock and ids, recording and replay of
   LLM traffic, comparable database dumps, oracle bindings to the original's functions.
4. **Phase 1, foundation:** configuration, schema, HTTP routing, error bodies, read APIs.
5. **Phases 2–5, behaviour:** retain, recall, the queue with consolidation, and reflect with mental models, pages
   and MCP. Each phase was proven against the original with oracles, HTTP diffs and recorded scenarios; the queue
   and consolidation also with TLA+ models.
6. **Phase 6 and dogfooding:** the production rollout behind `hsfront`, task types moved from Python to Go one at
   a time, nightly invariants, and the tooling for the final switch.

Every map from a Go symbol to its Python source (`file:line`) is in [`port-map.tsv`](port-map.tsv).

## 8. Repository layout

| Path | What |
|---|---|
| `cmd/hindsight-api` | the server |
| `cmd/hsfront` | the front proxy for running next to Python |
| `cmd/hindsight-admin` | backup, restore, migrations, bank repair and rename, re-embedding, worker administration |
| `cmd/hs*`, `tools/` | the test harness: runners, diff tools, fake LLM, stress and invariant checks |
| `internal/` | the port, one package per subsystem of the original |
| `reference/` | the upstream source at the ported commit (git submodule) |
| `corpus/`, `recordings/`, `testdata/` | scenarios, recorded LLM traffic, oracle cases |
| `tla/` | TLA+ models of the queue and consolidation |
| `docs/` | research, plan, deviations, reports |
| `deploy/` | the deploy kit of the one production setup |
