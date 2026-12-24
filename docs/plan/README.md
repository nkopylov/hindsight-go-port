# Plan for porting Hindsight 1.3.0 to Go — entry point

Phase files:
[phase-0-harness.md](phase-0-harness.md),
[phase-1-foundation-schema-api.md](phase-1-foundation-schema-api.md),
[phase-2-retain.md](phase-2-retain.md),
[phase-3-recall.md](phase-3-recall.md),
[phase-4-queue-consolidation.md](phase-4-queue-consolidation.md),
[phase-5-reflect-mm-pages-mcp.md](phase-5-reflect-mm-pages-mcp.md),
[phase-6-shadow-cutover.md](phase-6-shadow-cutover.md) (since 2026-12-09 in the D14 revision: dogfood instead of
shadow, §0 of the phase file).
After the port: [catchup-1.3.3.md](catchup-1.3.3.md), the full sync to upstream 1.3.3 (2026-12-18).
What is left to full parity, with effort: [parity-gap.md](parity-gap.md) (2026-12-21).
The plan for v0.7.0: [transfer-and-files-0.7.0.md](transfer-and-files-0.7.0.md) (2026-12-22).
The plan for v0.8.0: [knowledge-banks-0.8.0.md](knowledge-banks-0.8.0.md) (2026-12-23).
Research: `docs/research/01..17`, prod facts: `docs/research/17-prod-facts.md`, deviation register:
`docs/deviations.md`. Planning inputs (condensed estimate, default decisions D1–D12, notes digest; D13–D14 were
adopted later, §3):
`docs/plan/inputs/`.

## 1. Summary

We build a Go server `cmd/hindsight-api` (module `github.com/nkopylov/hindsight-go-port`). It behaves like the
Python `hindsight-api-slim` 1.3.0 running on familyclaw with the prod dependency freeze (17 F1). The server opens
the same pg0 database as is, without migrations, and serves the HTTP API, retain, recall, consolidation, the queue,
reflect, mental models, pages and MCP. Signature parts and parts forbidden to port are excluded per D9.

The evidence is built in three layers:
- **Phase 0 harness:** `hsreplay` (recording and replay of LLM and embeddings, miss → 403), `hsdump`
  (canonical dump of 30 tables), `hsrun`, a shared frozen clock.
- **Exact gates of each phase:** Go dump = Python dump under replay, byte-for-byte prompts and request bodies,
  differential fuzzing with 0 mismatches, TLC for the queue and consolidation, system-tests, SDK and MCP.
- **Synthetic parallel runs and dogfood (D14, since 2026-12-09):** exact gates plus the hybrid parity gates DF.4
  on every wave; Go serves the family on familyclaw in a hybrid with a Python fallback and takes over routes and
  task types wave by wave. The shadow of ≥ 14 days and the reverse shadow of 7 days (the former third layer) are
  dropped: prod sees a couple of Hermes sessions a week, so there is no sample for them.

Size by the sum of the phase estimates:
- ≈ 83k lines of production Go in the server: 23.3k + 21.1k + 7.0k + 9.4k + 20.8k + 1.1k.
- ≈ 14k Go in the harness tools (was ≈ 16k: the shadow tools were dropped by D14).
- ≈ 41k Go in tests.
- ≈ 15k of generated code on top of that.

The source document gave 70–100k lines. The server fits that range, but the source estimate did not count tests and
the harness, and together they make ≈ 138k lines of hand-written Go.

Effort is ≈ 310 agent-days: 34.25 + 39 + 59 + 30.5 + 59 + 61 + 27.25. Before D14 it was ≈ 318 (phase 6 — 35);
the −7.5 agent-day breakdown is in phase-6 §0.4. How this maps onto the calendar:
- **3 parallel sessions:** bound by capacity, ≈ 20–21 weeks (was ≈ 21–22).
- **4–5 sessions:** bound by the critical path. Go serves the family's prod path from the first DF.5 rollout, right
  after G2-prod + M3a (actually reached 2026-12-09; on the plan's calendar this is week ≈ 10 against ≈ 16 for the
  former P6.17 cutover). Python is removed after the full phase 5 and 14 days without fallback, ≈ 17–18 weeks.
  This is about a week later than the former close of phase 6 (≈ 17 weeks with 14 + 7 days of observation): the
  14-day window now comes after phase 5, not in parallel with it. D14 does not shorten the calendar up to Python
  removal; the gain is Go in prod ≈ 6 weeks earlier and ≈ 7.5 agent-days.
- **The original 6–9 weeks** are 2–3 times too low. Reasons:
  - phases 1, 2, 4 and 5 are estimated at 0.5–2 weeks in the source, but by the notes each takes 4–6 weeks
    (phase 5 — 6–6.5);
  - the harness is ≈ 3.5 weeks, not 1;
  - the shadow is calendar waiting, not work (dropped by D14; waiting remains only in the 14-day window before
    Python removal).

Money means external LLM tokens, mostly `gpt-6-luna` via OpenRouter. The order of magnitude is tens of millions
of tokens for the whole project:
- 2 phase 0 corpus recordings of ≈ 2–5 M each;
- 3 live H9 runs;
- top-up recordings in phases 2–5 (P2.2, P3.7b/P4.3, N02–N04);
- ~~shadow synthetics (≥ 300 reflect pairs and ≥ 300 recall pairs)~~ and ~~48-hour calibration~~ — dropped by D14;
- AMB for Python and for Go;
- dogfood (D14): the DF.4 live smoke within the shared ledger (`--budget-usd 12.90`, $12.398 spent as of
  2026-12-09, i.e. ≤ $0.50); live Go prod traffic runs on the family's prod key, as Python does now (a couple of
  sessions a week), and is not part of the project budget.

The notes give no dollar prices: the first exact sum will appear in `baselines/python-1.3.0/recording-cost.json`
(P0.19a) and `amb-cost-estimate.json` (P0.26). Each phase writes its spend into its report and stops if the spend
exceeds the estimate twofold. Monthly upstream catch-up costs ≈ 10–20 agent-days for full parity (phase 6
measurement: 233 commits in 30 days) or 0.5–1 day for triage. The source document gave 1–3 days.

Calculation assumptions:
- 1 agent-day = 1 working day of one autonomous session.
- Week = 5 working days.
- Phase durations come from their §3/§4, with no reserve for user answers.

| Phase | Agent-days | Crit. path, days | Prod Go | Tests | Tools / other | Phase calendar |
|---|---|---|---|---|---|---|
| 0 Harness | 34.25 | 16.5 | — | 3.1k | 6.05k Go + 2.7k Py/SQL/sh | ≈ 3.5 wk |
| 1 Foundation, schema, API | 39 | 20–22 (1A: 14–15) | 23.3k | 8.45k | 2.75k Go, ≈ 15k gen., 1.7k SQL | ≈ 4–4.5 wk |
| 2 Retain | 59 | 20.5 | 21.1k | 9.5k | 1k Py | ≈ 5 wk |
| 3 Recall | 30.5 | 14 | 7.0k | 3.5k | 1.9k | ≈ 3 wk |
| 4 Queue, consolidation | 59 | 19 | 9.4k | 5.8k | 2k + 0.8k TLA+ | 4–4.5 wk |
| 5 Reflect, MM, pages, MCP | 61 | 27 (5A: 14.5) | 20.8k | 8.8k | — | 6–6.5 wk |
| 6 Dogfood, backups, Python removal (D14; was "Shadow and cutover", 35) | 27.25 | DF to first rollout ≈ 3 + 14-day window before Python removal | 1.1k (+2.4k tools) | 1.75k | 1.0k sh/SQL/Py | DF wave ≈ 1 wk; the rest alongside phases 4–5 |
| **Total** | **≈ 310** (was ≈ 318) | **≈ 83 working days with ≥ 4 sessions** | **≈ 83k** | **≈ 41k** | **≈ 14k Go** | **≈ 17–21 wk** |

## 2. Phase order

Phase numbers do not change. The "prod path first" order (D10) is set by milestones inside phases, not by
renumbering: this way the P*N*.k references in all files stay valid.

```mermaid
flowchart TD
  P0["Phase 0: harness<br/>G0: phase0-gate.sh --twice"]
  P1A["Phase 1, milestone 1A<br/>skeleton, schema, banks, config, operations"]
  P1B["Phase 1, milestone 1B<br/>documents, memory, entities, tags, preview skeleton"]
  P2B["Phase 2, track B first<br/>P2.11 embeddings, P2.12 llmtrace"]
  P2P["Phase 2 → G2-prod<br/>prod-path retain, minimal worker P2.31–P2.32"]
  P2F["Phase 2 → G2-full<br/>Anthropic, Gemini, modes, labels, defense"]
  P3A["Phase 3 → M3a<br/>prod-path recall, Hermes body byte for byte"]
  P3B["Phase 3 → M3b<br/>full G3 gates"]
  P4P["Phase 4 → G4-prod<br/>queue, consolidation, retention, QueueTLA"]
  P4F["Phase 4 → G4-full<br/>webhooks, cron, observation tree, stress"]
  P5A["Phase 5, milestone 5A<br/>reflect"]
  P5BC["Phase 5, milestones 5B/5C<br/>MM, pages, directives, templates, MCP"]
  DF["DF wave (D14): DF.1–DF.4<br/>consolidation after retain, hsfront,<br/>rollout kit, hybrid gates"]
  DEP{{"DF.5: first rollout on familyclaw<br/>Go + Python fallback, dogfood"}}
  TRAIN["Release train: wave → gates → rollout<br/>routes and task types move to Go"]
  P6K["Phase 6, remainder<br/>handover, backup/restore, offline quality, catch-up"]
  RM["Python removal (P6.16–P6.18, D14)<br/>phases 4–5 ported + 14 days without fallback"]

  P0 --> P1A --> P1B
  P1A --> P2B --> P2P --> P2F
  P1B --> P3A
  P2B --> P3A --> P3B
  P2P --> P4P
  P3A -->|track C| P4P --> P4F
  P2P --> P5A
  P3A --> P5A
  P4P -.->|reflect_async, refresh| P5A
  P5A --> P5BC
  P4P --> P5BC
  P2P --> DF
  P3A --> DF
  DF --> DEP --> TRAIN
  P2F --> TRAIN
  P3B --> TRAIN
  P4P --> TRAIN
  P4F --> TRAIN
  P5A --> TRAIN
  P5BC --> TRAIN
  P1B --> P6K
  TRAIN --> RM
  P6K --> RM
```

Recommendation for D10 — adopt "prod path first" in this form:
1. **All of phase 0.** No server until H1–H9 are green on Python twice in a row.
2. **Phase 1, milestone 1A.** Phase 2 starts right after it: track B first (P2.11 `internal/embeddings`,
   P2.12 `internal/llmtrace`). 1B runs in parallel.
3. **Phase 3 after all of phase 1, in parallel with phase 2.** Its gates compare the servers on snapshots built
   by Python, so they do not need retain parity (phase-3 A1).
4. **After G2-prod and M3a**, in parallel: phase 4 (consolidation track C needs M3a; tracks Q/S/W/M go earlier on
   a profile without auto-consolidation) and milestone 5A.
5. ~~**The shadow opens at G2-prod + M3a + G4-prod + 5A.**~~ Dropped by D14 (2026-12-09).
6. ~~**Parts A and C of phase 6** (shadow tools, deployment kit, backup) start right after phase 1.~~
   Dropped by D14: the shadow tools are not built, the rollout kit is DF.3; the remaining phase 6 tasks (P6K in the
   diagram, phase-6 §0.3) run in parallel with phases 4–5.
7. ~~**Cutover.**~~ Dropped by D14: there is no one-step cutover.

Order after D14 (critical path — phase-6 §0.5):
5. **DF wave right after G2-prod + M3a.** DF.1 (Go enqueues consolidation after retain, as Python does; the Go
   worker claims only the task types it executes), DF.2 (`hsfront`), DF.3 (rollout kit), DF.4 (hybrid parity gates
   and a budgeted live smoke). Then DF.5 — the first rollout on familyclaw (done by the coordinator).
6. **Release train.** Each merged wave → gates green (the gates of its phase + DF.4) → rollout → more routes and
   task types move from Python to Go. A route moves by itself once it has a handler (it no longer returns 501,
   DV-15); a task type moves when it enters the executable list in `internal/worker/execute.go`.
   G2-full, M3b, phase 4, 5A and 5B/5C are ordinary train waves.
7. **Python removal** — after phases 4–5 are ported and the `hsfront` fallback log contains no request served by
   Python for 14 days in a row (phase-6 §0.6).

The former rationale for 5A as a shadow condition (reflect is a Hermes 1.2.4 call, D10) now applies to the train:
5A is the first wave after which Go serves Hermes reflect; before it, reflect goes to Python through the fallback.

## 3. ADR D1–D14 (final revision)

Notation: "phase N, A.k" — item k of the "Decisions to revisit" section in the phase file.

- **D1. Go 1.26 and layout.** Module `github.com/nkopylov/hindsight-go-port`, `cmd/hindsight-api`,
  `cmd/hs*` (harness), `internal/...`, `tools/`, `harness/`, `testdata/`, `prompts/`, `corpus/`, `recordings/`,
  `baselines/` (P0.1). Not revisited.
- **D2. Foundation packages.** Built before server functions and pass differential fuzzing against
  CPython with 0 mismatches.
  - `internal/clock` (P0.3) and the Python side `tools/pyoracle` (P0.13) — phase 0 (phase 0, A.7).
  - `internal/pyfmt`, `pyjson`, `pyre`, `pyiso`, `ids`, `tokenizer` (pkoukk/tiktoken-go, o200k_base
    offline) — phase 1, P1.1–P1.6.
  - `pyre` and `tokenizer` do not block milestone 1A (phase 1, A.8).
- **D3. HTTP.** oapi-codegen v2.9 generates request types. Response structs are generated too
  (`tools/genresp`) in pydantic field order, with manual exceptions and a byte-for-byte check through the oracle
  (phase 1, A.2). Own router and binder, 422 in FastAPI form. The contract is the `openapi.json` served by the
  reference with the prod freeze (FastAPI 0.165), not the file from `hindsight-docs`, if check C3 shows a difference
  (phase 0, A.4). `/v1/version` answers 200 (phase 1, A.5).
- **D4. Prompts.** Byte for byte. The extraction mechanism and the base matrix of golden renders (≈ 400 cases) —
  P0.10–P0.12. Extensions:
  - retain — P2.4;
  - consolidation — P4.18;
  - reflect and delta — phase 5.

  Go takes JSON schemas and tool schemas from golden files. Three exceptions are built at run time
  (phase 5, A3).
- **D5. Reference patches.** For the harness only, each one is a row in "Reference patches" in `docs/deviations.md`.
  - Ties are broken by stable content, not by `id`: a random `id` fixes nothing between runs
    (phase 0, A.1; phase 2, A.1; phase 3, A3; phase 4, A.3).
  - Chunk commit order is fixed by a delay in the proxy or by a patch — depending on the measurement (phase 0, A.2).
  - Active patches:
    - RP-1 `PYTHONHASHSEED=0`;
    - RP-2 chunk commit;
    - RP-3 deterministic ties (the graph part applies in recall with `graph_tie_key`, the SQL part does not apply
      in recall);
    - RP-4;
    - RP-5 (trigram tie-break by name, phase 2);
    - RP4-1..3 (phase 4).
- **D6. Linux-first harness.** Postgres comes from the pg0 0.18.1 wheel (PG 18.7, pgvector 0.8.7), as in prod,
  not from PGDG (phase 0, A.3). libfaketime is an external tool. The "scripted upstream" (the system-tests stub
  behind `hsreplay`) is the standard mode for reflect branches the model does not pick on demand (phase 5, A5).
- **D7. Query analyzer `en,ru,de`.** Applied to the reference. Switching prod is the user's decision (§4,
  question 1); P3.12, P3.22 and P6.11 provide the data for it (phase 3, A5). The shadow runs a query set against
  two DB copies, not only organic traffic (phase 0, A.5; phase 6, A.1–A.2).
- **D8. Schema without migrations.** Built-in bootstrap DDL, alembic head fingerprint `kbtok1a2b3c4`, refusal on
  foreign revisions. Recall SQL runs with `QueryExecModeDescribeExec` as a query argument (unnamed statement →
  custom plan, per-bank HNSW works). The rest of the pool stays on `QueryExecModeExec`, there is no second pool
  (phase 3, A2). After cutover, P6.20 introduces an overlay of manual SQL migrations from the chain (phase 6, A.10).
- **D9. Out of scope.** Knowledge banks (`kb_*` tables are opened and backed up, routes refuse),
  attachments, Oracle, alternative backends, multi-LLM, decision model and the typesafe reranker (config
  is accepted and ignored, P5-D11), local models, Batch API.

  Revisited:
  - `/transfer/import` in Go — "later". Python seeds SciFact (phase 0, Q5; phase 1, Q6; DV6-06).
  - A Cohere-compatible reranker for system-tests — P5.30. Phase 4 runs G4.7 on `RERANKER_PROVIDER=rrf`
    (DV4-15; phase 3, A7; phase 5, A4).
  - `backup`/`restore`/`decommission-worker` — in phase 6 (phase 6, A.4).
  - MCP is stateless (phase 5, A7).
  - The embeddings coalescer is not ported (P2-DV-2; phase 2, A.8).
- **D10. Prod path** — Hermes 1.2.4 calls. Revisited as milestones inside phases (§2): 1A, G2-prod, M3a,
  G4-prod, 5A, with the shadow after them (phase 1, A.1; phase 2, A.4; phase 4, A.1; phase 5, A1; phase 6, A.3). The
  minimal worker (retain, graph_maintenance) moved from phase 4 to phase 2 (P2.31–P2.32; phase 2, A.3).
- **D11. CLOUD-OK / MAC-ONLY.** Every task is tagged. The shadow is MAC-ONLY by nature, but ≈ 80% of phase 6 work
  is cloud work (phase 6, A.8). TLC in the cloud needs Java 17+ (phase 4, A.4). See §5.
- **D12. Deviations.** Every intended difference is a row in `docs/deviations.md` before the gate that accepts it.
  Findings in the original are reproduced by default and go into the candidate list (§6). The exception proposed
  by phase 4, fixing FC4-11 right away (phase 4, A.2), is moved to the questions.
- **D13. Testing without LLM** (user decision 2026-12-07: "test without an LLM — mocked answers or something like
  that"). There are no paid LLM calls in the work of phases 2–3. Sources of LLM answers, in order of preference:
  1. phase 0 recordings with real `gpt-6-luna` answers (`recordings/{synthetic,locomo}/**`, recording runs
     `recordings/record-runs/`, consolidation on) — replay through `hsreplay`, free;
  2. `hsfakellm` (P2.F, `cmd/hsfakellm`, `internal/harness/fakellm`): a deterministic local
     OpenAI-compatible upstream. From the response schema (soft — text in the prompt, strict — `response_format`) it
     recognizes fact extraction (concise/verbose/verbatim/custom, labels, optional dims), consolidation, dedup and
     the "Say 'ok'" probe, and builds schema-valid JSON from the request text: sentences → facts, entities (Unicode,
     ru/de/en), explicit and relative dates → `occurred_start/end`, causal links by cause markers, consolidation
     actions (repeats/changes/new). Any other request gets a documented minimal valid answer. Embeddings — the
     `harness/devstub` algorithm byte for byte. Faults: a marker `[[fake-fault:<mode>[:always|:N]]]` in the text,
     the `X-Fake-Fault` header or `--fault`. Python records against it through a real provider (`hsrun --profile
     exact-fake`, i.e. `exact-retain` + `HSRUN_UPSTREAM=fake`, or `hsreplay --mode record --upstream <hsfakellm
     url>`), Go replays the recording. This replaces the paid recordings in P2.2, P2.3, P2.34 and P3.7b;
  3. in-process MockLLM (`exact-retain-mock`, G2.3) — as in the plan.

  Embeddings: recorded vectors via replay. For new texts (new recall queries, new retain texts), real
  `text-embedding-3-small` calls through `hsreplay` are allowed only with `--budget-usd 12.50` on the shared
  ledger `~/.config/hindsight-go-port/spend.json` ($12.397 as of 2026-12-07, i.e. no more than ≈$0.10).
  The key `~/.config/hindsight-go-port/openrouter.env` is loaded only into the `hsreplay` shell. When real
  vectors are not required, `harness/devstub` embeddings are used (`hsfakellm` serves them too). Gates that the
  plan defines on `recordings/retain` run on the fake recordings and on the real phase 0 recordings. A live
  confirming `gpt-6-luna` recording is a deferred optional step: it needs budget and the user decides; reports mark
  it as deferred.
- **D14. Dogfood right away instead of a prod shadow** (user decision 2026-12-09). Details, task breakdown and
  runbook — phase-6 §0.
  - **Why.** The user's words: "This is a home assistant, let's dogfood it fully… and keep improving and updating it
    there in parallel"; "My prod traffic is next to nothing, I'm not sure prod shadowing is useful here";
    "Synthetics and synthetic parallel runs — yes. Prod — that's two requests a week". This agrees with 17 F6:
    organic traffic is empty and rare, and the 14-day shadow rested on synthetics, a twin, calibration and a judge
    (≈ 12 agent-days of tools and observation), not on prod.
  - **What replaces the shadow.**
    1. *Synthetic parallel runs on every wave:* the exact phase gates (Python vs Go under
       `hsreplay`/`hsfakellm`, D13) plus the new hybrid parity gates DF.4. A Hermes-shaped session goes through
       `hsfront` into the Go + Python-fallback hybrid and separately into Python alone; the final `hsdump` dumps must
       match.
    2. *Dogfood on familyclaw in the hybrid topology:* `hsfront` on `127.0.0.1:8888` (the Hermes 1.2.4 address
       does not change) sends the request to Go (`:8890`), and on a 501 answer (route not ported yet, DV-15) replays
       the same buffered request to Python 1.3.0 (`:8889`, venv frozen, worker on, it starts pg0). Go
       connects to pg0 directly and does not manage pg0. The Go worker claims only executable task types; the rest,
       including consolidation before phase 4, is executed by Python. Release train: merged wave → gates green →
       rollout → more routes and task types move to Go.
    3. *Python removal:* once phases 4–5 are ported and the fallback log contains no requests served by Python for
       14 days.
  - **What remains of phase 6:** the rollout kit (now DF.3), backups and a backup/restore drill, one-command
    rollback, monitoring and a daily report, handover (now a mixed fleet), offline quality P6.15,
    upstream catch-up.
  - **Risks.** The main one is a Go bug corrupting the family's memory. Protection:
    - a daily `pg_dump -Fc` checked with `pg_restore --list` (14 days) and a dump before every rollout;
    - one-command rollback (`deploy/familyclaw/rollback.sh`: Python back on `:8888`, Go and `hsfront` off,
      Go `processing` rows are released by Python `hindsight-admin decommission-worker`);
    - the DB rows Go writes are identical to Python's rows (exact gates G2-prod/M3a and DF.4), so Python
      can take over the work at any moment.

    The second is Python and Go working on one DB at the same time. This used to be forbidden (phase-6 A.6), now it
    is the standard mode: distinct worker ids (Go's is not the hostname), P6.2 and P4.31 become mandatory before Go
    takes a new task type. Other risks — phase-6 §0.7.
  - **Numbers:** phase 6 — ≈ 27.25 agent-days instead of 35 (−7.5), the whole plan — ≈ 310 instead of ≈ 318; the
    paid LLM runs for shadow, calibration and judge are not needed.
  - **Tasks** P6.4–P6.8, P6.10, P6.11, P6.13, observation P6.14 and gates G6.6–G6.8, G6.10–G6.11 are marked
    "dropped by D14" and not deleted.

Other revisions of the source document:
- The reference is the PyPI 1.3.0 wheel and tag `v1.3.0`, not 47831d5. The latter is v1.3.0 + 12 api-slim commits
  (phase 0, A.9).
- ~~The shadow threshold is derived from calibration (P0.23, P6.11), not set at a fixed 95% (phase 6, A.2).~~
  Dropped by D14: there is no shadow.
- ~~Python and Go do not work on one DB at the same time, but may work in turns (phase 6, A.6).~~ Revisited by
  D14: in the hybrid they work at the same time with distinct worker ids (a mixed fleet on `SKIP LOCKED`).
- Go RSS ≈ 30–60 MB is not confirmed by a measurement; the o200k_base vocabulary takes a noticeable part of the
  heap (phase 6, A.9).

## 4. Questions for the user (consolidated list)

Until an answer arrives, autonomous sessions work with the defaults. If the user answers differently, the plan
changes in the listed tasks.

| # | Question | Default | What it blocks / changes | Sources |
|---|---|---|---|---|
| 1 | Switch prod to `QUERY_ANALYZER_LANGUAGES=en,ru,de`? | **Answer: yes, done 2026-12-04** (since 16:31 UTC familyclaw runs with `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de`, 17 §1); prod = reference, H-2 is no longer a deviation from prod | the shadow compares Go with the prod config without a D7 correction; `prod-py.env` is not needed | ph0 Q1, ph3 Q1, ph6 Q3 |
| 2 | Give the OpenRouter and Gemini keys to the cloud session as secrets? | **Answer for phase 0: no; recordings run on the Mac with the prod OpenRouter key.** For the shadow — default: a separate key with a limit | P0.19a/b, P0.24–P0.26 stayed MAC-ONLY; CLOUD-OK for P2.2, P2.34, P3.7b, P4.3, P6.11, P6.15 — only with a different answer | ph0 Q2, ph2 Q2, ph6 Q2 |
| 3 | LLM spend ceiling: recordings, H9, AMB, LongMemEval, phase 5 cassettes, shadow synthetics, offline evals | **Answer for phase 0: $10, raised to $14 on 2026-12-05** (all phase 0 spend, prod key, hard). AMB: LongMemEval — default size, LoCoMo — 6 of 10 conversations (P0.26, H-29); this is the accepted phase 0 baseline. Phases 5–6 — default, within a separate answer; stop when the estimate is exceeded twofold | P0.19, P0.24, P0.26, N02–N04, P6.11, P6.15 | ph0 Q3, ph5 q.7, ph6 Q2 |
| 4 | Anonymize the copy of the `family` bank? | no, only outside git | +1 day and different entity-resolution behaviour | ph0 Q4 |
| 5 | May a read-only `pg_dump` of familyclaw be taken on the Mac? | yes, local only, delete after the gates | P0.15, P1.33, P3.8, P6.12 | ph1 Q1 |
| 6 | `/transfer/import` in Go earlier? | no: Python seeds SciFact, import is "later" | the SciFact gates check only recall; +2–3 days if "yes" | ph0 Q5, ph1 Q6 |
| 7 | Fix candidates (§6): reproduce or fix? | reproduce (D12) | each fix is a reference patch, a Go change, a deviation row; FC4-2 and FC4-11 add K6 to TLC (+0.5 day each) | ph1 Q2, ph2 Q3, ph4 Q1, ph5 q.6 |
| 8 | Will facts without `observation_scopes` reach the prod bank (seed, import, other clients)? | yes: C15/K3 are part of G4-prod, FC4-11 is a real prod risk | urgency of the FC4-11 fix | ph4 Q6 |
| 9 | Split phase 1 into 1A/1B? | yes | phase 2 starts after ≈ 14–15 days instead of 20–22 | ph1 Q3 |
| 10 | Who manages pg0 after cutover: Go via `pg0://` or systemd? | as in Python (Go). **D14:** until Python removal, Python starts pg0 and Go connects to `127.0.0.1:5432`; the question is settled in P6.17 (D14 revision) | depth of `internal/db/pg0` (P1.11), P6.10 units | ph1 Q4 |
| 11 | Are multi-schemas and `BASE_PATH` needed? | yes (system-tests need them) | G1.3 matrix, P1.12, P1.16 | ph1 Q5 |
| 12 | Is `false` for the deferred flags in `/version` acceptable? | yes (DV-04) | nothing for Hermes 1.2.4 | ph1 Q7 |
| 13 | Non-prod retain features (Anthropic, Gemini, labels, modes, defense editor) — now or after cutover? | in phase 2, after G2-prod | −6–8 agent-days if deferred | ph2 Q1 |
| 14 | dateparser mismatch threshold: ≤ 1% with documentation, or 0? | ≤ 1% | +1–2 weeks for 0 | ph3 Q2 |
| 15 | Agreement to the graph part of RP-3 and a fixed `types` order | yes | without it the graph-arm gates compare only as sets | ph3 Q3 |
| 16 | Full `trace=true` in phase 3? | no: in phase 5, a deviation until then | 0.75 agent-day | ph3 Q4 |
| 17 | Reranker for system-tests: move earlier or run on `rrf`? | P5.30 in phase 5; G4.7 on `rrf` (DV4-15) | +≈ 1 day in phase 4 if moved | ph3 Q5, ph4 Q7 |
| 18 | Will Python and Go work on one DB at the same time? | **D14 answer: yes**, this is the standard hybrid on familyclaw; the full mixed-fleet stress is mandatory before Go takes consolidation | P4.31: 2 days or 0.5 | ph4 Q2 |
| 19 | ~~Shadow on a DB copy?~~ Dropped by D14 (no shadow; Go runs on the prod DB) | yes, copies `hs_go`/`hs_py` (settled by the phase 6 design) | if on the prod DB — Go without a poller, check in phase 4 | ph4 Q3 |
| 20 | Webhooks and `url_guard` in phase 4? | yes, in G4-full | ≈ 4.5 days | ph4 Q4 |
| 21 | Is the croniter subset (DV4-4) acceptable? | yes | +1.5 days for full conformance | ph4 Q5 |
| 22 | ~~Open the shadow after 5A and do 5B/5C in parallel?~~ Dropped by D14 | yes | the shadow opens earlier by the length of 5B/5C | ph5 q.1 |
| 23 | MCP: equality of parsed JSON or byte-for-byte wire? | parsed JSON | +800 lines and +2 days for byte-for-byte | ph5 q.2 |
| 24 | Is MCP used on familyclaw, and are there clients other than Hermes? | assume "yes": cutover after all of phase 5. **D14:** irrelevant for rollout, unported parts go to Python through the fallback; the answer shows in the `hsfront` log | whether cutover is possible without 5B/5C | ph5 q.3, ph6 Q6 |
| 25 | Hermes 2.0.0: is an upgrade planned? Pin 1.2.4 for the shadow period? | stay on 1.2.4, auto-update off | MM/pages land on the prod path and in the shadow if "yes" | ph5 q.4, ph6 Q7 |
| 26 | Not port decision model / typesafe? | yes | 26 system-tests out of scope | ph5 q.5 |
| 27 | ~~Put the shadow on familyclaw itself (+0.8–1 GB RAM, change Hermes `api_url`)?~~ Dropped by D14: hybrid on familyclaw, Hermes `api_url` does not change | yes | otherwise the shadow runs only on the Mac while it is on | ph6 Q1 |
| 28 | Cutover window, downtime ≈ 1 min, canary bank `hs-canary` | yes, daytime Berlin time. **D14:** every train rollout has a window (restart of Go and `hsfront`), the canary is in the DF.5 smoke | P6.17 | ph6 Q4 |
| 29 | Rollback window | 30 days and up to the first schema migration in catch-up | P6.18, phase 6 Appendix B | ph6 Q5 |
| 30 | Upstream catch-up policy | triage 0.5–1 day/month; the rollback Python is updated with every migration | 10–20 agent-days/month for full parity | ph6 Q8 |
| 31 | Alert delivery | files and the daily report only | P6.9 | ph6 Q9 |
| 32 | root on familyclaw | you run `deploy/familyclaw/install-root.sh` | P6.10, P6.13, P6.17 | ph6 Q10 |
| 33 | ~~(dropped by D14: no judge)~~ May reflect pairs of the `family` bank (family facts, answers) be sent to the Gemini judge, i.e. to Google? Today this data goes only to OpenRouter → OpenAI | no: the judge sees only `shadow-synth` and public corpora, `family` pairs are `unjudged` | scope and meaning of G6.8: without `family`, reflect quality is checked only on synthetics | P6.8, P6.11 (completeness critic); for phase 0 AMB the user agreed: Gemini judge via OpenRouter, public data only (P0.26) |
| 34 | Pin `hindsight-api-slim` 1.3.0 and the prod venv on familyclaw until cutover (no `pip install -U`, no schema migration)? | **Answer: yes** — prod is frozen at 1.3.0 until cutover; the P0.15 nightly run catches drift | an upgrade mid-project devalues the phase 0 recordings, the D8 schema fingerprint and G1.4; Go will refuse to open a DB on a new alembic revision | P0.15, P6.0 (completeness critic) |
| 35 | Dogfood right away (Go + Python-fallback hybrid on familyclaw) instead of a shadow of ≥ 14 days? | **Answer: yes, 2026-12-09 (D14)** | phase-6 §0; DF wave; shadow and judge dropped | D14 |

## 5. Cloud and Mac (D11)

Rule: MAC-ONLY is a task that needs SSH to familyclaw (1Password agent), the private `family` corpus, the user's
keys (unless given as a secret, question 2) or the shadow. Everything else runs in a Linux sandbox without
Docker.

| Phase | MAC-ONLY tasks | Conditionally cloud (with keys as secrets) | Launch |
|---|---|---|---|
| 0 | P0.15, P0.22, P0.24, P0.26; private parts of P0.23, P0.27 | P0.19a/b (recording), P0.25a | [starter prompt §9](phase-0-harness.md) |
| 1 | P1.33 (familyclaw copy), `make gate-p1-mac` | — | [§9](phase-1-foundation-schema-api.md) |
| 2 | P2.3, P2.37 | P2.2, P2.34 recording | [§9](phase-2-retain.md) |
| 3 | P3.8, P3.22 | embeddings recording P3.7, P3.7b | [§9](phase-3-recall.md) |
| 4 | P4.33 | P4.3 | [§9](phase-4-queue-consolidation.md) |
| 5 | P5.15m (N04 cassette) | cassettes N02–N04 | [§9](phase-5-reflect-mm-pages-mcp.md) |
| 6 (D14) | P6.0 (item 3), P6.12 drill, P6.16 input assembly, P6.17, P6.18; live smoke G6.D2 and the run on the familyclaw copy in DF.4; rollout DF.5 and every train rollout — the coordinator | P6.15 | [§9](phase-6-shadow-cutover.md) |

How to run a phase:
1. Open a session in a working copy of the repository and paste the block from §9 of the phase file (the starter
   prompt). It refers to the phase file, to this README (decisions D1–D12, §3) and to `docs/research/`.
2. In the cloud, the session takes only CLOUD-OK tasks. When it reaches a MAC-ONLY one, it writes a report and
   stops. MAC-ONLY parts run with the same prompt on the Mac, with the tasks named explicitly.
3. A phase is closed when its gates are green and the report is written (gates, token spend, deviations). The next
   phase starts by checking the preconditions (P2.0, P3.0, P4.0, P5.0, P6.0).

Gate commands (paths differ by phase; this is deliberately not unified):

| Phase | Gates |
|---|---|
| 0 | `scripts/harness/phase0-gate.sh --twice` (G0.1–G0.13) |
| 1 | `make gate-p1a`, `make gate-p1-cloud`, `make gate-p1-mac` (G1.1–G1.10) |
| 2 | `scripts/gates/phase2.sh` (G2-prod), `scripts/gates/phase2.sh --full` |
| 3 | `scripts/p3/gate.sh public`, `scripts/p3/gate.sh family` (G3-A..K; M3a/M3b) |
| 4 | `scripts/gates/phase4.sh --prod`, `scripts/gates/phase4.sh --full` |
| 5 | `scripts/gates/phase5a.sh [--private]`, `scripts/gates/phase5b.sh`, `scripts/gates/phase5.sh --twice` |
| 6 | hybrid gates DF.4 (DF.4 sets the script name) on every wave; `scripts/p6/gate.sh all` in the D14 revision (G6.1–G6.5, G6.9, G6.12 and G6.D1–G6.D4, phase-6 §0.6) |

## 6. Findings in the original and expected deviations

Fix candidates. By default all are reproduced (D12); the decision is question 7.

- **Data and graph:**
  - FC-1: a semantic self-link on every unit, 45/45 in prod (17 F4);
  - DV-03: FK `invalidated_mu_document_fkey` is created only in the first schema;
  - P2-FC-2..6: `is_first_batch` is global across documents; duplicate `retain.completed` on the delta path;
    causal indexes after an overflow split; unit ids of the streaming path are attributed to content 0; a tie in
    `Counter.most_common` of the error summary;
  - `list_banks_page` without `ORDER BY`.
- **Recall** (phase-3 §6):
  - `causal_expanded` cuts LIMIT by uuid;
  - the temporal entry propagates 1.0;
  - the expansion SQL has no `bank_id`;
  - the response `entities` are overwritten by `canonical_name`;
  - the "floor" exceeds the token budget;
  - BM25 selection depends on `ANALYZE`;
  - long Hermes cron prompts always give 0 results because of `semantic_min_similarity=0.3` — this is
    configuration, not code.
- **Queue and consolidation** (FC-2 = F1–F12, FC4-1..13):
  - FC4-2: cancellation frees the slot while the task is still running;
  - FC4-11: loss of an observation source — reachable in prod; phase 4 recommends fixing it;
  - FC4-9: reconcile with a cancelled child leaves the parent `pending`;
  - endless consolidation retries;
  - double `refresh_cron`;
  - `observation_history` reads a global flag;
  - FC4-14: webhook secret in plain text in `task_payload`, visible through `include_payload=true`;
  - the rest — in phase-4 §6.
- **Reflect, MM and MCP** (F-P5-1..9):
  - refresh upgrade to full without locking (= FC4-13);
  - the MCP gate looks at the session's bank;
  - `MCP_AUTH_TOKEN` is not compared in constant time;
  - `has_mental_models` counts pages;
  - reflect limits ignore bank overrides;
  - reflect creates a nonexistent bank;
  - doubled `{{x}}` in F.FINAL_SYS;
  - dead branch for string `tags`;
  - a possible double `pending` on refresh dedupe.
- **Documentation:** 15 §6 wrongly states that `/v1/version` returns 404; prod answers 200.

Expected deviations (full tables are in the phases' §6; everything is collected in `docs/deviations.md`):
- **Visible in prod (few, all on non-prod paths):**
  - deferred flags `false` in `/version` (DV-04);
  - refusal on foreign alembic revisions (D8);
  - knowledge banks refused on memory routes;
  - transfer routes are off;
  - typesafe and decision model are ignored (P5-D11);
  - MCP is equal by parsed JSON, not byte for byte (P5-D1..D4);
  - croniter subset (DV4-4);
  - Go breaks ties deterministically where Python is random (RP-3/RP-5 describe this from the reference side);
  - `D7` — until prod is switched to `en,ru,de`.
- **Harness only:**
  - reference patches RP-1..5 and RP4-1..3;
  - exact profiles (concurrency 1, `VECTOR_INDEX_MIN_ROWS=1e9`, consolidation reserve 0);
  - phase 2 recordings without auto-consolidation;
  - system-tests on `rrf` (DV4-15);
  - harness changes H-1..13 and H4-1..5.
- **Temporary (closed by later phases):**
  - DV-14 (`prompts/preview` → 501, closed by P2.30, P4.18, P5.14b);
  - DV-16 (tasks stay `pending` until the worker of phases 2 and 4);
  - `trace=null` until phase 5, if the answer to question 16 is "no".
- **Deviation id prefixes:**
  - H-, RP-, FC- (phase 0);
  - DV- (1);
  - P2-DV-, P2-FC- (2);
  - P3-D (3);
  - DV4-, RP4-, FC4-, H4- (4);
  - P5-D, F-P5- (5);
  - DV6- (6);
  - DF-DV- (dogfood, D14).

## 7. Licenses and prohibitions

Licenses (15 §5):
- **Hindsight:** server, prompts, MockLLM, system-tests, clients and the Hermes plugin — MIT, "Copyright (c) 2025
  Vectorize AI, Inc.". The port keeps this notice in `LICENSE`/`NOTICE`.
- **dateparser** (rules and locales, if translated) — BSD-3 (Scrapinghub), `third_party/dateparser/LICENSE`.
  go-dateparser — BSD-3. The `dateutil.isoparse` logic — Apache-2.0 / BSD-3.
- **Go dependencies:** pgx, pgvector-go, pkoukk/tiktoken-go (+ loader) — MIT; oapi-codegen — Apache-2.0;
  MCP go-sdk — Apache-2.0 + MIT; google/uuid — BSD-3. When distributing the binary — `go-licenses report` →
  `third_party/NOTICES`.
- **External tools** are not linked and not shipped: libfaketime (GPL-2.0-only), TLA+ tools (MIT),
  Apalache (Apache-2.0).
- **Datasets:**
  - LoCoMo — CC BY-NC 4.0, non-commercial use only, attribution for the committed slice;
  - LongMemEval — MIT, do not commit (AMB downloads it);
  - BEIR SciFact — CC BY 4.0 / ODC-By, the slice is already in upstream.

Never commit:
- **The `family` corpus and recordings:** `corpus/private/**` (including `corpus/private/recall/`,
  `corpus/private/shadow/`, `.text-hashes` — only as a filter), `recordings/private/**`, any `*.dump` (snapshots
  are published outside git, git holds only the sha256 in `*.lock`), `runs/`, `out/` with private data,
  `baselines/**/private*`. Protection — `.gitignore` and `scripts/harness/guard-private.sh` (pre-commit, P0.1).
  From phase 6 only counters and labels go into the repository.
- **AMB** (`vectorize-io/agent-memory-benchmark`): there is no license, so all rights are reserved. Do not vendor
  code or prompts; clone at a pinned SHA when running.
- **Keys and credentials:** OpenRouter, Gemini, SSH, `.env`, configs with tokens. Keys are passed only as session
  secrets or live on the Mac; headers are not part of `hsreplay` keys and recordings (P0.4), the SDK capture writes
  them without authorization (P0.14).
- **Files kept for history:** `reference/` is read-only, do not change it; venvs `/.venv-ref/`, `/.venv-client/`,
  `/.ref-v1.3.0/`.

## Fixed cross-phase inconsistencies

The changes were made in the phase files while consolidating the plan:

1. **Ownership of the foundation packages.** `pyfmt`/`pyjson`/`pyre`/`tokenizer` — phase 1, `clock` — phase 0.
   - phase-2 §2 item 1: was "From phase 0";
   - phase-2 §3: was "phase 0 packages";
   - phase-2 §7 risk 5: was "`internal/pyre` of phase 0";
   - phase-4 §3: was "phase 0 packages";
   - phase-5 §2: was "From phase 1: … `internal/clock`".
2. **DV-09.** Phase 1 already accepts `VECTOR_INDEX_MIN_ROWS` = 0 or ≥ 1e9. In phase-2 §2 item 5 and P2.0 the
   change is replaced by a check.
3. **Minimal worker.** This is phase 2 (P2.31–P2.32). Updated phase-1 §1 "Worker state" and DV-16: was
   "until phase 4".
4. **Prompt preview.** The skeleton is P1.31. Branches: retain — P2.30, consolidation — P4.18 (branch added,
   consolidation had no owner), reflect — P5.14b. DV-14 in phase-1 names these tasks.
5. **Consolidation recording.** P3.7b writes to `recordings/phase4/consolidation/`. The directory owner is P4.3:
   it only appends misses and does not re-record. Notes were added to both tasks.
6. **Reranker for system-tests.** The owner is P5.30, phase 4 runs G4.7 on `rrf` (DV4-15). The decision is
   recorded in phase-3 A7 and phase-5 A4.
7. **Shadow opening condition** — G2-prod + M3a + G4-prod + 5A.
   - phase-4 §5 (was "together with G5-prod"): fixed;
   - phase-4 R3 (was "after G3", now "after M3a"): fixed;
   - phase-4 Appendix A item 1: decision added;
   - phase-6 §2: the remark about "G5-prod" removed.
8. **Private paths.** `testdata/private/` → `corpus/private/` in phase-3, phase-4, phase-6. Phase 4 private
   fixtures → `recordings/private/family/phase4`. P0.1 layout: `.gitignore` and `guard-private.sh` know only
   `corpus/private/` and `recordings/private/`.
9. **Phase 4 public scenarios and recordings.**
   - `testdata/scenarios/phase4` → `corpus/phase4`;
   - `testdata/fixtures/{phase4/qmw,consolidation}` → `recordings/phase4/{qmw,consolidation}`.

   The same as `corpus/retain` and `recordings/retain` in phase 2.
10. **SQL invariants.** Everything lives in `harness/sql/invariants/` (P0.9).
    - phase-2: was `testdata/invariants/phase2.sql`;
    - phase-4: was `testdata/invariants/phase4*.sql`;
    - phase-5: was `harness/invariants/p5.sql`, now `phase5.sql`.
11. **Phase-1 RP-01** is marked as phase 0's RP-1, not a new patch.
12. **Phase-5 §3.1:** the reference to the phase 2 size is corrected from 21.3k to 21.1k.
13. **Phase-6:** `make gate-p1` → `make gate-p1-cloud`; the `phase5a.sh` path is given in full.
14. **The starter prompts of phases 1 and 6** referred to a temporary file outside the repository
    (`~/.claude/jobs/.../plan-brief.md`). Now they refer to §3 of this README.

Deliberately not fixed:
- different gate script directories (table in §5);
- different deviation id prefixes (list in §6);
- the phase-6 §2 remark about the mismatch with phase-4 A.1 — it explains why the condition became M3a.

## Open gaps

Result of the completeness check of the whole plan (2026-12-03). Changes made directly in the phase files:
- phase-0 §2: the Node/npm, Rust/cargo and Java 17 toolchains for the SDK gates G1.7, G3-K, G5.7 and TLC (G4.4);
- phase-0 P0.15: the nightly run catches prod drift (alembic, sha256 of `hindsight_api`, `pip freeze`, plugin 1.2.4)
  and records missed nights as `skipped`;
- phase-0 P0.18, phase-4 G4.7, phase-5 G5.9: invariants after **every** system test (brief level 6), not only
  after the run;
- phase-4 P4.16 and §6.3: candidate FC4-14 (webhook secret in `task_payload` visible through `include_payload=true`);
- phase-6 P6.8: by default the judge does not get private `family` pairs (question 33);
- phase-6 P6.16: before cutover, the exact gates of phases 1–5 are rerun on the commit of the binary being rolled
  out;
- phase-1 P1.34: the deviations row about replacing `check_openapi_compatibility.py` with G1.5 (item 5 below);
- §4: questions 33 (private data at the Gemini judge) and 34 (pinning the prod version until cutover).

What is still open. These items have no owner or need a user decision:

1. **The lag behind upstream at cutover time is not estimated.** The reference is frozen at 1.3.0 (2026-11-26),
   and cutover comes in ≈ 17–22 weeks. At a pace of 233 commits in 30 days, ≈ 1,000+ commits and probably several
   migrations will pile up by then. P6.19 and Appendix B §B.4 estimate only the monthly cycle (10–20 agent-days),
   and the first catch-up is not estimated. Proposal: add a run of `upstreamdiff v1.3.0..<HEAD>` and an estimate of
   the first cycle to P6.16 as an input to the cutover decision. Related to question 30.
2. **"Later" has no owner.** This covers transfer export/import, `reembed`, admin `rename`/`repair`,
   knowledge banks and attachments (D9, phase-6 §1.2). After P6.18 Python is off, and these operations are
   available only through Python `hindsight-admin` with Go stopped: the schema is shared. The runbook for this
   procedure is not written. There is also no backlog phase after cutover. To decide: is a "Python admin with Go
   stopped" runbook needed in phase 6 Appendix B, and where does the backlog go. **D14:** until Python removal these
   routes are served by Python through the `hsfront` fallback, so the question is deferred to P6.16 (D14 revision).
3. **The nightly invariants of phases 0–5 depend on the Mac.** The P0.15 launchd job does not fire if the Mac
   sleeps or the 1Password agent asks for confirmation. A miss is now visible as `skipped`, but level 6 coverage in
   these months may have holes. Proposal: put the read-only part of P6.9 (`prod`, the `always` set) on familyclaw
   as a user-level systemd timer right after P0.15. This needs `Linger` for `openclaw` (P6.0 item 3) and the user's
   consent — adjacent to question 32. **D14:** DF.3 installs the daily `pg_dump` and the daily report on familyclaw
   before the first rollout, and the prod nightly invariants (P6.9) go there too, so the Mac dependency goes away
   with them.
4. **Prod drift between the nightly checks and phase 6 is only detected, not handled.** If the answer to
   question 34 is "no" or prod is upgraded anyway, a plan is needed: re-record phase 0 on the new version, repeat
   G1.3/G1.4, revise all goldens. This is effectively an unplanned catch-up (§B.4). The steps and the budget are
   not described.
5. **Brief level 1 (`check_openapi_compatibility.py`) is deliberately not run.** G1.5 (`specdiff` over
   observations) is stricter (13 §5.1), and Go serves the reference's `openapi.json` snapshot byte for byte, so the
   script would give a trivial 0. This is not a gap. The row about the tool replacement in `docs/deviations.md` is
   now written by P1.34.
