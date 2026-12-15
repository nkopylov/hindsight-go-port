# DF4.1 refresh_mental_model and webhook_delivery move to the Go worker

familyclaw was not touched: no ssh, no copy of the bank, no deploy. LLM sources: the in-process `hsfakellm` and the `hsfakellm` binary only. No recording and no paid call was made.

**Result:** the Go worker now claims every task type it runs: `retain`, `graph_maintenance`, `consolidation`, `refresh_mental_model`, `webhook_delivery`. `hsstress handover8` is green on 34 of 34 scenarios before and after the switch, each against a pure-Python control. `hybrid.sh` is green on 60 of 60 with the new claim. No request to `:8888` can queue one of the remaining task types with the production env. Three operator settings could change that; they are listed below.

## Built

- **The switch** (`internal/worker/execute.go`): both types are rows of the `ported` table, from which `PortedOnly()` is derived. `ExecutableOnly()` now equals it. Without a refresher, a refresh fails as `NotPortedError`, as consolidation does without a runner.
- **Wiring** (`cmd/hindsight-api` `wireRefresh`): a refresher that cannot be built (a separate refresh LLM) drops `refresh_mental_model` from a narrowed claim with a warning, so Python keeps it. Before, the claim would have kept a type that always fails.
- **`hsstress handover8`**: 19 new scenarios (18 for the two types, and N1). `cmd/hsstress/handover8_tasks.go`, `handover8_unported.go`.
- **`fakellm.Server.WithReflect`, `hsfakellm -reflect`**: answers the reflect turns of a refresh. Each search asks the model's question, and the answer lists the texts found, sorted. It is off by default, so older gates see the same replies as before.
- **`canary.sh`**: after the recall, it creates a mental model about the last note and refreshes it until the Go worker has run one refresh that wrote content. Each submit is shifted against the workers' 0.5 s polls (see Findings).
- **Deploy kit tests**: `rehearse.sh` now runs `canary.sh`; `dry-run.sh` checks the refresh step; `handover.sh` expects the new claim lines.
- **Docs**: the README section "Refresh and delivery switch (DF4.1)"; deviations DF-DV-36 and H-63, and updates to DF-DV-35 and DV4-13.

## Scenarios

Compared with the control per scenario:

- operations (type, status, retry_count), facts and observations;
- the models' content, outcome, evidence texts, failure mark and history;
- the result metadata of refreshes and deliveries;
- every request at the webhook receiver, with its signature, body and answer.

No operation may finish twice, every operation must complete, and the invariant suite must be empty. A Go role whose type the Go claim lacks is played by Python (note `go_role`), so a scenario ends the same before and after the switch.

| Name | What |
|---|---|
| M1-py-go / M1-go-py | two refreshes queued through one side, run and reported by the other |
| M2-py-go / M2-go-py | a refresh parked on an embeddings 500, retried by the other side |
| M3-py-go / M3-go-py | an automatic refresh deferred by the minimum interval (retry_count stays 0), run by the other side when due |
| M4 | Go's consolidation queues the refresh of a stale model; all three event types are delivered |
| M5-py-go / M5-go-py | `kill -9` in a held LLM call of a refresh; the other side recovers it under the same worker id |
| W1-py-go / W1-go-py | a delivery queued by one side's retain, sent by the other |
| W2-py-go / W2-go-py | a delivery parked on a 503, sent by the other side |
| W3-py-go / W3-go-py | `kill -9` while the receiver holds the request: it arrives twice, as in the control |
| W4-py-go / W4-go-py | `kill -9` after the receiver's 200 and before the outcome is written: delivered twice, as in the control |
| X1 | both workers at once over 8 refreshes, then the deliveries of 6 retains; the worker holding a task is killed in each half and comes back under its own id |
| N1 | the requests that make Python queue a task Go does not run, sent through hsfront |

A delivery reached the receiver more than once only in W2 (the 503 and its retry), W3, W4 and X1 (the kills). Each time the Python control did the same.

In X1 after the switch, Go finished 1 refresh and 2 deliveries, and Python 7 and 13. The killed worker was Go in the runs I inspected, so Python did most of the rest.

## Task types Go does not run

Types: `file_convert_retain` and the retain it queues (`_file_metadata`), `import_documents`, `export_documents`, `export_bank`, `import_bank`, `clone_bank`, `vector_index_maintenance`, `knowledge_ingest`.

Paths into Python: hsfront sends a request to Python only after a Go 501 or for a pinned route. With the production env the 501s are `/mcp` (`HINDSIGHT_GO_SERVE_MCP=false`). `POST .../health/llm` answers 404 while its flag is off, and it queues nothing. So Python's queueing code is reachable only through MCP.

| Type | Where Python queues it (`engine/memory_engine.py` unless named) | Why `:8888` cannot |
|---|---|---|
| `file_convert_retain` | :24584, called only by `POST .../files/retain` (`http.py:10206`) | Go answers 404 (`handlers/flagoff.go`); no MCP tool calls it |
| retain with `_file_metadata` | :4785, only inside the `file_convert_retain` task | it needs that task first |
| `export_documents`, `import_documents` | :8565, :9535, from document-transfer and bank transfer (`http.py:8653, 8709, 8804, 8909`) | Go answers 404 |
| `export_bank`, `import_bank`, `clone_bank` | :8604, :8683, :8746 (`http.py:8810, 8913, 8997`) | Go answers 404 |
| `vector_index_maintenance` | :24887 | returns before any query while `VECTOR_INDEX_MIN_ROWS` is 0 (`per_bank_indexes_are_eager`); Go has the same check and refuses 1 to 1e9-1 at startup |
| `knowledge_ingest` | `knowledge/service.py:1145` (async ingest) and `:1924` (files an ingestion strategy splits) | Go answers the knowledge-bank routes 404. MCP `ingest_knowledge_text` is reachable, but it calls `ingest(wait=True)`, so :1145 is not taken, and :1924 needs a strategy from `HINDSIGHT_API_KB_INGEST_STRATEGIES`, which is unset |

`POST .../operations/{id}/retry` only re-queues a row that already exists.

N1 confirms this on running servers. The control, Python behind the same front, queued `clone_bank`, `export_bank`, `export_documents`, `file_convert_retain` and `knowledge_ingest`. The hybrid queued none, with both MCP knowledge-bank tools succeeding. The two imports have no positive control: N1 sends no real archive, so Python answers them 400. For them and for `vector_index_maintenance` the proof is the code.

**What can still create one:**

- a route of these types pinned to Python with `pin.sh`;
- `HINDSIGHT_API_KB_INGEST_STRATEGIES` set on the server;
- `HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS` set above 0;
- a request to Python's own port `:8889` (loopback).

The production values come from `docs/research/17-prod-facts.md`; I did not read the server. The README has a read-only query that must return no row before Python is removed.

## Verification

Long runs used a clean shared clone (`/private/tmp/hs-df41`, deleted). Bundles: `out/evidence/DF4.1/<commit>-<start>-<argv8>.json`. "Before" is Go built from 33dbf396, the parent of the switch.

| Check | Commit | Result | Bundle |
|---|---|---|---|
| unit tests: worker, hindsight-api, hsstress, hsfakellm, hsrun, fakellm | f5b14ae4 | ok | 205212Z-21b3173f |
| integration tests: worker, hindsight-api | f5b14ae4 | ok | 233458Z-b0176eb8 |
| handover8, after | f5b14ae4 | 34/34 | 205226Z-1b138404 |
| handover8, before | f5b14ae4 | 34/34 | 211456Z-0431d69c |
| handover8 `--only` M5, W3, W4, X1, three runs | f5b14ae4 | 7/7 each | 212932Z-2c72b352, 222559Z-c4eb9f54, 233822Z-1b14daf7 |
| `hybrid.sh` | f5b14ae4 | 60/60, 0 pending; retains go 48/python 50; consolidations 130 (go 67); 0/375 requests to Python | 224221Z-aa0c0196 |
| `rehearse.sh` | f5b14ae4 | 0 failed; canary needed 8 of 8 refreshes | 233326Z-9f15b10b |
| `lint.sh`, `dry-run.sh` | 92bd4e4f | clean; 0 failed | 234243Z-3e2bf06d, 234245Z-2b8a7e9b |
| `rehearse.sh`, four runs | 92bd4e4f | 0 failed; canary refresh tries 1, 2, 4, 1 | 234249Z, 234415Z, 234540Z, 234624Z (-9f15b10b) |

golangci-lint on the touched packages: 0 issues (before the first commit, not bundled). 92bd4e4f changes only `deploy/familyclaw/remote/canary.sh` among this task's files, which neither handover8 nor hybrid.sh reads.

Bundles of 14bf3870:

- **203151Z-0431d69c, exit 1:** handover8 before the switch, 33/34. In X1 the receiver held whichever delivery came first, and two workers send their first ones in either order, so the held document differed from the control's. Class: `defect` of the harness. f5b14ae4 holds one named delivery.
- **204944Z-9f15b10b, exit 0:** does not count, because the clone's HEAD moved during it.
- The other five are green and superseded by f5b14ae4.

**What hybrid.sh does not show:** none of its scenarios creates a mental model or a webhook. It proves the claim and that nothing else changed. The two types are proven by handover8 and by the canary in `rehearse.sh`.

## Findings

- **The canary could fail by chance.** Its 1 s waits kept every submit in phase with both workers' 0.5 s polls, so one worker won try after try: one rehearsal needed all 8 refreshes. A changing pause before each submit spreads them. If `canary_refreshes` still shows `go 0`, run it again with more TRIES.
- No mismatch between Go and Python was found.

## Deviations

- **DF-DV-36** (new): the hybrid's Go worker claims every type it runs; what Python alone still runs.
- **H-63** (new): how the new scenarios reach their states without real waiting, and `hsfakellm -reflect`.
- **DF-DV-35**, **DV4-13**: updated to the new claim.

## Assumptions

- "Before the switch" means a Go worker with the claim deployed since P6.2, built from the parent commit and not taken from the deployed release.
- In N1 Python runs with `HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=text`, because the reference venv has no torch.

## Open issues

- `deploy/familyclaw/test/handover.sh` was edited for the new claim and not run: it needs a private copy of the bank and the old release.
- The canary's refresh has run only against hsfakellm. On the server it uses the production LLM, about five calls per refresh.
- `internal/harness/fakellm/reflect.go` and its test are this task's files, but they entered the history in dad92c08 (P2.14), whose commit picked them up.
- The message of 14bf3870 says 19 scenarios for the two types plus N1; it is 18 plus N1.

## LOC

| File | Lines |
|---|---|
| `internal/worker/execute.go`, `cmd/hindsight-api/main.go` | 35, 31 (diff) |
| `cmd/hsstress/handover8_tasks.go`, `handover8_unported.go` | 645, 164 |
| `cmd/hsstress/handover8.go`, `stack.go`, `handover8_test.go` | 40, 26, 39 (diff) |
| `internal/harness/fakellm/reflect.go`, test | 134, 68 |
| `deploy/familyclaw/remote/canary.sh`, README | 41, 49 (diff) |

## Scratch

Deleted: the clones, `out/df41`, `runs/df3-rehearsal`. Kept: the bundles.
