# Catch-up to upstream 1.3.3

Plan for the first full sync after the port: from the pin `v1.3.0` to `v1.3.3` (released 2026-12-18). It follows
the runbook `docs/catchup.md` and changes its order where that saves work. Decisions go to `docs/catchup-log.md`.

## Scope

Upstream `v1.3.0..v1.3.3` (`tools/upstreamdiff`, two ranges):

| | 1.3.0 → 1.3.2 | 1.3.2 → 1.3.3 |
|---|---|---|
| commits (server, Hermes plugin, openapi) | 131 (95 port, 26 defer, 10 skip) | 68 (52 port, 15 defer, 1 skip) |
| server files | 93, +6,701/−2,489 | 99, +10,576/−1,437 |
| alembic revisions | 3 (head `d4f8b2e6a1c9`) | 5 (head `987888d4c7fa`) |
| prompts with changed pin text | 24 | 6 more, plus 24 that differ at both ends |
| openapi operations | 3 added, 12 implemented changed | 11 added (7 sessions), 9 changed |
| config keys | +6, one default changed | +19 |

In scope: every change to an area the port covers, every migration (including D9 ones: Go must open the schema),
and the new **sessions** feature (`engine/sessions/*`, about 3,450 Python lines, 7 routes, on by default in 1.3.3,
used by Hermes plugin 2.x). Also `text2date`, the new default date finder of recall (D-1 below).

Out of scope (D9, unchanged): knowledge banks, file upload and conversion, export/import/clone, multi-LLM chains,
LiteLLM, the decision model, subscription LLM bridges, Azure Entra sign-in, local in-process models. Their
commits are triaged `skip`; their migrations are ported.

## Principles

1. **One target, 1.3.3.** One reference bump, one prompt-lock change, one re-recording, one migration rollout and
   one full gate run. Syncing to 1.3.2 first would do the expensive harness work twice.
2. **The drift map is the work list.** After the reference bump and before any Go change, the existing checks run
   against Python 1.3.3: oracles, httpdiff, specdiff, mcpdiff, recall goldens, replays, schema. Every failure is a
   test that already encodes the new behaviour; each is mapped to an upstream commit. A lane is done when its
   failures are green, not when its commits look ported.
3. **Recordings do not wait for Go.** Cassettes and goldens are Python's behaviour. They are re-recorded right
   after the bump, in parallel with the schema work.
4. **Schema first.** Migrations are the critical path: every lane tests against a database at the new head.
5. **Lanes by package, at most 4 heavy agents.** Lanes own disjoint `internal/` packages, so they merge without
   conflicts. Each lane ports the upstream tests of its commits first, then the code.
6. **Cheap checks per lane, full gates once.** A lane closes with its own gate subset; the full set runs once on
   the integrated branch.
7. **Integration branch.** Lanes merge into `sync/1.3.3` (CI on every PR); `main` keeps shipping fixes and merges
   into the branch daily. `sync/1.3.3` merges into `main` when stage 3 is green.

## Stages

Agent-days (ad): one agent-session day; the port's measured pace is about 375 Python lines a day.

### Stage 0. Triage, reference, drift map (≈ 2 ad, coordinator plus 1 agent)

- `upstreamdiff --from v1.3.0 --to v1.3.3`; add the 7 unknown files to `harness/upstream/area-map.yaml`
  (sessions, `shared_models.py`, `azure_entra.py`); a `docs/catchup-log.md` section with one decision per commit.
- Reference: `reference` submodule, `setup-ref.sh`, `.venv-ref` with the prod-freeze constraints (fastmcp 4 on
  prod against `fastmcp<4` upstream), the CI cache key.
- Prompts: `extract.py --check`, then the new lock and `render_goldens.py`.
- Drift map: run the checks listed in principle 2 with Go unchanged; write `docs/reports/catchup/drift-1.3.3.md`
  (failure → commit → lane). Run H6 (determinism) twice on the new reference.

Exit: triage table complete, drift map written, H6 green twice.

### Stage 1. Schema (≈ 2 ad, critical path) — in parallel with 1b

- Eight overlay files `internal/db/schema/migrations/0001…0008` (`docs/catchup.md` §5), including the edited
  revision `c9a1b2d3e4f5` and the tenant-schema cascade fix.
- `tools/schemasnap` writes the fingerprint for the chain head; new `expected.fingerprint` at `987888d4c7fa`.
- Overlay rehearsal `v1.3.0..v1.3.3`; G1.3 matrix against Python 1.3.3 (0 `Running upgrade`).

Exit: Go migrates a 1.3.0 database to the head, and the canonical dump equals Python's.

### Stage 1b. Re-recording (≈ 3 ad; local model, D-4)

`hsreplay --mode replay-or-record` with Python 1.3.3: retain (`recordings/retain`, `retain-modes`,
`retain-faults`), phase 4 (`recordings/phase4`, `prodmode`), phase 5 (`testdata/cassettes/p5`), recall goldens
(`proof_count` is in every result), `record-runs`, `synthetic`, `phase5a.platform.tsv` rows. Spend goes through
the ledger.

Exit: every Python-against-Python replay passes twice.

### Stage 2. Port, in lanes (≈ 34 ad, about 10 calendar days on 4 slots)

| Lane | Packages | Content | ad |
|---|---|---|---|
| L1 retain | `internal/retain`, `internal/prompts/retain` | 1.3.2: neighbouring-chunk context, decision/order rules, speaker per fact, append re-cut, deadlock order and retry. 1.3.3: scan chunking for conversations, queued appends in arrival order, a re-run append adds text once, redact only the new tail, reprocess resume, braces in bank text | 5 |
| L2 consolidation | `internal/consolidation`, observations | outage → retry later (needs the migration), dedup order, re-ask, fair rounds, liveness without row locks; 1.3.3: scope-local observations, "model judges what, code judges when", mission notes, entity inheritance, capped pending log | 4 |
| L3 recall | `internal/recall`, `internal/store/pg`, `internal/temporal` | `proof_count`, fusion keeps every arm's score, temporal distance, empty query, context cap before rerank, BM25 ceiling, literal `%`/`_`, materialized CTE; `text2date` (D-1) | 4.5 |
| L4 reflect | `internal/reflect`, `internal/mentalmodels`, `internal/pages` | the changed reflect and delta prompts, delta refresh rules and watermark, abstain as a flag, page ranking keyword + vector, `min_scores`, rename → 409, refresh pause after retries | 4.5 |
| L5 API and platform | `internal/httpapi`, `internal/mcp`, `internal/llm*`, `internal/worker`, `cmd/hindsight-admin` | new routes (`stats/summary`, `memories/get`, `mental-models/search`, `llm-requests/{id}`, bulk `documents/delete`, bulk `memories/invalidate`), changed schemas, operation timing, document cursor; MCP `search_mental_models`, `update_document`, bank-timezone dates; LLM: OpenRouter headers, JSON repair, one span per retried attempt, metadata-only trace; worker retry budget; zip64 backup; per-operation LLM config (D-5) | 7 |
| L6 sessions | new `internal/sessions` | storage and the 7 routes, turns, settings and search; the watcher and its "thoughts"; MCP and retain hooks; `ENABLE_SESSIONS` | 9–10 |

Slots: A = L6 for the whole stage; B = L1 → L3; C = L2 → L4; D = L5. L6 starts after stage 1.

Lane exit: its drift-map failures green, replay misses 0 for its scenarios, its gate subset green (L1 phase-2
replay, L2 phase 4, L3 p3, L4 phase 5, L5 p1 cloud plus mcpdiff, L6 a new session corpus Python vs Go), rows in
`docs/port-map.tsv`, accepted mismatches in `docs/deviations.md`.

### Stage 3. Integration and gates (≈ 3 ad)

On `sync/1.3.3`: `make gate-p1-cloud`, `phase2-mock`, `phase2-replay`, `p3/gate.sh`, `phase4.sh`, `phase5.sh`,
`hybrid.sh`, H6, the Linux platform workflow, then `hybrid-live` under the spend cap. Family-copy rehearsal: a
copy of the prod database, Go v0.3.0 migrates it, recall snapshot and the 37 invariants compared with before.

Exit: every gate green; `sync/1.3.3` merges into `main`.

### Stage 4. Release and rollout (≈ 0.5 ad)

Release v0.3.0 (Hindsight API 1.3.3). familyclaw (go-only): pre-deploy dump, `install.sh --release v0.3.0`,
migrations on start, `status.sh --expect go-only`, canary. Rollback after the migration is the dump plus v0.2.1
(v0.2.1 refuses the new head), D-3.

## Estimate

| | ad |
|---|---|
| Stage 0 | 2 |
| Stage 1 + 1b | 5 |
| Stage 2 | 34–35 |
| Stage 3 + 4 | 3.5 |
| **Total** | **≈ 45** |

Calendar: about 3 weeks with 4 slots. Critical path: stage 0 → stage 1 → L6 (sessions) → stage 3.
Without sessions: ≈ 35 ad, about 2 weeks (the longest lane becomes L5).

## Decisions (user, 2026-12-18)

| | Question | Decision |
|---|---|---|
| D-1 | `text2date` or keep dateparser | port (2.5 ad); upstream measures German 48% → 98%, Russian 53% → 95% |
| D-2 | sessions | port |
| D-3 | rollback after the first Go migration | the pre-deploy dump plus v0.2.1; the Python 1.3.0 venv is removed from familyclaw at rollout |
| D-4 | LLM spend for re-recording and `hybrid-live` | $10 more on OpenRouter (ledger cap: the total at the decision, $12.94, plus $10); bulk re-recording on a local model (llama.cpp `qwen4-35b-a3b`, or Ollama `gemma4` if re-pulled) at no cost; OpenRouter for `hybrid-live` and the prod-model samples |
| D-5 | per-operation LLM config | in L5 (1 ad) |

## Risks

- First real migration: a failure mid-chain rolls back as one transaction; the family-copy rehearsal runs it on
  prod data first.
- Upstream keeps moving: a 1.3.4 during the sync is triaged at stage 3 and ported only if it fixes the prod path.
- Re-recording varies across models: the D13 budget and twice-run replays catch nondeterminism before Go work
  depends on it.
- fastmcp: the reference venv pins fastmcp 4 like prod; upstream caps `<4`, so MCP goldens record under 4.
