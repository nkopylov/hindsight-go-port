# Phase 2 report: retain (Hindsight 1.3.0 → Go)

**G2-full is green twice in a row.** `scripts/gate/phase2.sh --full --twice --private --jobs 2` ran all 10 gates in
both passes with every result cache off, on the committed tree `95dae945` (0 modified tracked files at the start and
the end), and the two summaries are equal. G2.2 ran at the gate's N of 1e5; the plan's single 1e6 run before the
closure is green too (60/60 targets, `docs/reports/phase-2/P2.39.md`). Phase 2 is closed.

## Acceptance run

`HS_NO_CACHE=1 scripts/harness/heavy.sh -- scripts/gate/phase2.sh --full --twice --private --jobs 2` in a clean
shared clone of `95dae945`, 2026-12-16 00:14–07:13 UTC, exit 0. Evidence bundle:
`out/evidence/P2.39/95dae945…-20261216T001451Z-050e0e7a.json` (head = head_end, not dirty at start or end).

| Gate | Pass 1 | Pass 2 |
|---|---|---|
| build | gofmt clean on 1170 files, go vet green under 6 tag sets | same |
| G2.1 | 3/3 (prompts, schemas, go) | 3/3 |
| G2.1-anthropic | 60/60 checks and scenarios | 60/60 |
| G2.1-gemini | 57/57 checks and scenarios | 57/57 |
| G2.2 | 60/60: 21 oracle runs, 38 FuzzDiff targets, rapid; 1e5 executions per target | 60/60 |
| G2.3 | 59/59 scenarios, 0 pending | 59/59 |
| G2.4 | 112/112 scenarios, 0 pending | 112/112 |
| G2.4-private | 2/2 | 2/2 |
| G2.6 | 104 scenarios over 5 Python and 5 Go runs | 104 |
| G2.5 | 277 scenario runs ended their invariants steps with 0 violations | 277 |

## What phase 2 built

Go writes memory as Python 1.3.0 does: `POST /v1/default/banks/{bank_id}/memories`, sync and async, replace and append,
the minimal worker that runs `batch_retain`, `retain` and `graph_maintenance`, and the side endpoints
(`prompts/preview`, `memories/dry-run-extract`, `PATCH /memories/{id}`, `POST /documents/{id}/reprocess`). The task
reports are in `docs/reports/phase-2/` (P2.0 to P2.39). P2.30b and P2.33 were done in P5.32
(`docs/reports/phase-5/P5.32.md`).

| Area | Tasks |
|---|---|
| Entry, corpus, fixtures, goldens, oracle | P2.0, P2.F (`hsfakellm`), P2.1–P2.5 |
| Providers | P2.6–P2.12 (wrapper, OpenAI-compatible, MockLLM, embeddings, `llm_requests`), P2.13 Anthropic, P2.14 Gemini |
| Pure retain functions | P2.15–P2.22 (chunking, sub-batches, extraction, entities, links, delta, fold) |
| Database, pipeline, entry, queue | P2.23–P2.32, P2.30b, P2.33, P2.34 (modes, labels, strict schema), P2.34b (fault corpus) |
| Gates | P2.35 (G2.3), P2.36 and P2.36b (G2.4), P2.37 (private G2.4), P2.38 (G2.6), P2.39 (`phase2.sh`) |

On production since 2026-12-14 (D14, release `c40e053be34d`), Go serves retain and its worker runs `retain`,
`graph_maintenance` and consolidation.

## Gates

| Gate | Command | What it checks |
|---|---|---|
| build | inside `phase2.sh` | `gofmt` is clean on every tracked Go file; `go vet` passes under each build-tag set |
| G2.1 | `scripts/gate/phase2-goldens.sh`, `anthropic.sh`, `gemini.sh` | prompts, schemas, request bodies, MockLLM tables byte-equal to the Python goldens; the Anthropic and Gemini goldens and scenarios |
| G2.2 | `scripts/gate/phase2-fuzz.sh --execs N` | 21 oracle runs, 38 `FuzzDiff` targets and the rapid properties against `tools/pyoracle` |
| G2.3 | `scripts/gate/phase2-mock.sh --full` | 59 scenarios under MockLLM: dump, per-step SQL, answers; Python control |
| G2.4 | `scripts/gate/phase2-replay.sh --full`, `phase2-private.sh` | 112 replayed scenarios and the 2 private ones: no miss, same requests, dump, SQL and answers; Python control |
| G2.5 | the `invariants` step of every scenario | the SQL invariants of `harness/sql/invariants/` after quiescence |
| G2.6 | `scripts/gate/phase2-prod.sh` | production mode, 5 Python and 5 Go runs per scenario, thresholds from the Python runs |

## Deviations of plan §6

Every row of plan §6 is in `docs/deviations.md`, with the test that pins it:

| Plan row | Written as |
|---|---|
| P2-DV-1 (commit in chunk order) | P2-DV-25; H2-02 (no reference patch was needed under the exact knobs) |
| P2-DV-2 to P2-DV-9, P2-DV-11, P2-DV-12, P2-DV-14, P2-DV-15 | the same ids |
| P2-DV-10 (lone surrogates) | DV-12 (phase 1) and H-7 |
| RP-2 | not built: H2-02 shows that no control diverged without it |
| RP-3 | RP-3a (temporal neighbour ties) |
| RP-4, RP-5 | the same ids |
| FC-1 (semantic self-links) | H-20 |
| P2-FC-2, P2-FC-6 | **written only now** (P2.39); both are replicated as they are in Python |
| P2-FC-3, P2-FC-4, P2-FC-5 | the same ids |

Found during the phase beyond §6: P2-DV-16 to P2-DV-35, H2-01 to H2-03, H-32 to H-36 and H-62.

## Candidates for a fix (your decision, D12)

All are replicated as they are in Python.

| Id | Behaviour |
|---|---|
| FC-1 (H-20) | The final ANN pass writes a semantic self-link (weight 1.0) for each unit, which takes 1 of its 20 neighbour slots |
| P2-FC-2 | `is_first_batch` is true only for sub-batch 1, also for a second document packed into a later sub-batch |
| P2-FC-3 | The delta path writes `retain.completed` once per delta batch |
| P2-FC-4 | After an overflow split, the second half's causal indices point into the whole chunk |
| P2-FC-5 | The delta path returns unit ids per chunk, not per item |
| P2-FC-6 | On a tie, the failed parent's error is the first child error in an unordered SQL read |

## Recording spend

Phase 2 recorded no fixture against a paid model. Its own recordings (`recordings/retain`, `retain-faults`,
`retain-modes`, curation, private F02) were made against `hsfakellm` (D13), at no cost. G2.4 also replays the phase-0
live recordings of `openai/gpt-6-luna` (`baselines/python-1.3.0/recording-cost.json`):

| Recording | Chat tokens (prompt / completion / reasoning) | Embedding tokens | Requests | Cost |
|---|---|---|---|---|
| S10–S21q, S30, L01 (`final`, 31 scenarios) | 1 676 714 / 234 134 / 101 910 | 114 777 | 371 chat, 2657 embedding | $0.241 a pass; ledger $0.480 for both passes |
| private F01 (`final_private`) | 241 276 / 38 796 / 23 226 | 13 563 | 54 chat, 223 embedding | $0.033 |

The spend ledger (`~/.config/hindsight-go-port/spend.json`) stands at $12.50 of the $13.50 cap; phase 2 added nothing
to it.

## Left for phase 4, and where it went

Plan §1.2 left these to phase 4: retries, defer, recovery after a crash, wall-clock ceilings, the scheduler, webhook
delivery, cancel and retry, consolidation, and the supersede scenario. Phase 4 closed on 2026-12-13 with G4-full green
twice (`docs/reports/phase-4.md`). Two phase-4 scenarios waited for phase-2 tasks, W03 (P2.33) and S21j (P2.30b);
P5.32 closed both.

## Open issues and assumptions

- **Closed after the verification:** the single 1e6 G2.2 run (60/60) and the evidence for H-66 (a 25-run RM13 sweep); both in `phase-2/P2.39.md`.
- No pending scenario is left in G2.3 or G2.4: the retain modes, memory defense, curation and reprocess all run.
- G2.6 leaves out RF07 (H-65) and RM13 (H-66): concurrent child retains race on the real clock in Python too.
- The Anthropic and Gemini providers have never called the real APIs; they are checked against the installed Python
  SDKs, golden bodies and scripted upstreams.
- The live `gpt-6-luna` confirmation recording of the phase-2 corpus (D13) was never made. The phase-0 live
  recordings are replayed in G2.4.

## LLM sources

MockLLM (G2.3), the committed phase-0 live recordings and the `hsfakellm` recordings (G2.4, G2.6, private replay),
the scripted stub behind `hsfakellm` (Anthropic, Gemini). No paid call in phase 2.
