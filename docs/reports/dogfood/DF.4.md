# DF.4 Hybrid parity gate G6.D1 and live smoke G6.D2 (D14)

familyclaw was touched only by `scripts/gate/familyclaw-copy.sh --fetch` (read-only `pg_dump`). The copy, every run
directory and every recording made from it were deleted at the end. This report gives counts only.

## Built

- **`hsrun run|repeat --server hybrid`** (`cmd/hsrun/hybrid.go`): the dogfood topology as a server under test.
  - Python starts first on the run's port, with its worker on.
  - Go starts on its own port and gets the same env plus three keys: `HINDSIGHT_API_WORKER_ID=hsrun-hybrid-go`,
    `HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true` and its own port.
  - `hsfront` (`--front-bin`, or a build of `./cmd/hsfront`) runs in front of both. The scenario talks to it, and
    its JSONL log goes to `<run>/hsfront.jsonl`.
  - Each start opens its own proxy startup window, so each server's LLM probe is served or recorded like a lone
    server's (H-38).
  - Both servers sit on one Postgres and one clock file, and `ClockChanged` waits for both.
  - On every stop, hsrun writes `<run>/hybrid-workers.json`. It holds the queue by operation type, status and
    worker side (`go`/`python`/`none`) and the claim list from `worker.PortedOnly()`, so the Go worker's types come
    from `execute.go`, not from a hand-written list.
  - `pair`, `drive` and `recall-compare` still accept only `python` and `go`.
- **`hsrun run|repeat --seed DUMP`**: restores a `pg_dump -Fc` archive into each run's database before the first
  start. Under a lazy-vector-index profile it then drops the archive's per-bank HNSW indexes (H-39).
- **Profiles**:
  - `harness/profiles/hybrid-gate.env`: `exact-retain` plus hsfakellm, with auto-consolidation on, nothing held
    and no per-step SQL.
  - `harness/profiles/hybrid-live.env`: the same with the real upstream, for a seeded copy.
- **`scripts/gate/hybrid.sh` (G6.D1)** checks every `corpus/retain` scenario plus the new
  `corpus/dogfood/D01-hermes-hybrid-session`. For each scenario:
  1. Two pure-Python runs: run 1 records against hsfakellm, run 2 replays it. The two must be identical.
  2. One hybrid run replays run 1's fixtures and must have 0 misses.
  3. `hsrun compare` of Python against the hybrid. Every difference line must be a row of
     `scripts/gate/hybrid.accepted.tsv`, and the startup pseudo-step must hold exactly twice Python's probes.
  4. The Go worker claimed only `worker.PortedOnly()` types.
  5. Every hsfront fallback followed a Go 501 and is on a route `docs/routes.tsv` marks `stub-501` or `partial`.

  Scenarios in `phase2-mock.pending.tsv` are reported as pending. The gate fails if no retain ran on the Go worker or
  no consolidation ran at all.
- **`corpus/dogfood/D01-hermes-hybrid-session`**: a Hermes 1.2.4 session with:
  - a `/v1/version` probe;
  - three async appends (ru/de/en) with status polls, each of which queues a consolidation that Python runs;
  - three `observation,world` recalls;
  - reflect, which Go answers 501 and Python then answers 500 under hsfakellm, on both topologies;
  - `GET mental-models` and `GET directives`, which Go answers 501 and Python 200.

  SDK capture: `corpus/sdk-bodies/steps/D01-hermes-hybrid-session.json`.
- **`scripts/gate/hybrid-live.sh` (G6.D2)** runs `corpus/dogfood/D02-hermes-family-live` on the newest
  `corpus/private/familyclaw-*.dump` (`--fetch` takes a fresh one and deletes it on exit). D02 sends six async appends
  of made-up ru/de/en household facts in two sessions to bank `family`, then six Hermes `observation,world` recalls.
  1. Pure Python 1.3.0 records against OpenRouter under `--budget-usd 12.90` on the shared ledger.
  2. The hybrid replays that recording: 0 misses, and the compare must be equal up to `hybrid.accepted.tsv`.
  3. The hybrid runs live once, with fixtures of its own. These checks are structural:
     - every step answered 2xx, and there are 0 failed operations;
     - every `llm_requests` row is a success with input tokens;
     - new facts and observations exist, entities exist, and all 6 recalls are non-empty;
     - the Go worker ran at least one retain, every consolidation ran on Python, and Go served the recalls.

  The key is sourced from `openrouter.env` inside the subshell of the paid `hsrun` only.
- `docs/deviations.md`: H-38 and H-39.

## Verification

```
scripts/gate/hybrid.sh                     (G6.D1, keyless, ~2 h on the Mac)
hybrid: R01-short-en-sync                  pass  python control identical; hybrid equal except accepted H-38; retains go 0/python 0, 1 consolidation(s), 0/3 requests to python, 0 failed op(s)
hybrid: R44-hermes-session-ru              pass  python control identical; hybrid equal except accepted H-38; retains go 1/python 2, 3 consolidation(s), 0/9 requests to python, 0 failed op(s)
hybrid: R53-replace-prune-en               pass  python control identical; hybrid equal except accepted H-38; retains go 3/python 0, 3 consolidation(s), 0/6 requests to python, 0 failed op(s)
...
hybrid: R27-reprocess-ru                   pending  pending in scripts/gate/phase2-mock.pending.tsv
hybrid: R51-webhook-defense                pending  pending in scripts/gate/phase2-mock.pending.tsv
hybrid: D01-hermes-hybrid-session          pass  python control identical; hybrid equal except accepted DV-04,H-38; retains go 1/python 2, 3 consolidation(s), 3/15 requests to python, 0 failed op(s)
hybrid: 52/54 scenarios green, 0 failed, 2 pending; retains go 44/python 43, 101 consolidations, 3/284 requests to python (summary out/hybrid/summary.json)
```

Every green scenario is equal up to H-38. D01 also has the five DV-04 `/v1/version` feature lines. Across the gate:

- **Retains:** the async ones split 44 to Go and 43 to Python. Sync retains run in the Go API and use no worker.
- **Consolidation:** 101 consolidations ran, all on Python. The Go worker claimed only `retain` and
  `graph_maintenance`.
- **Fallback:** the 3 requests that went to Python are D01's reflect, mental-models and directives, each after a
  Go 501.
- **Failures:** 0 failed operations.

With the runner waiting for quiescence after every mutating step, the mixed fleet left no `llm_requests` ordering
difference, so no ordering rows were needed.

```
scripts/gate/hybrid-live.sh --keep        (fresh copy: scripts/gate/familyclaw-copy.sh --fetch, G1.4 0 failed on it)
hybrid-live: archive familyclaw-2026-12-09.dump
PASS python-record: pure Python recorded against OpenRouter
PASS hybrid-replay: hybrid replayed the Python recording, 0 misses
PASS hybrid-equal: Python vs hybrid replay: 7 difference lines, 0 unaccepted     (5 DV-04 /v1/version features, 2 H-38 startup)
PASS hybrid-live: hybrid ran live against OpenRouter
PASS steps: 26 steps, 0 answered outside 2xx
PASS ops-failed: 0 failed operations
PASS llm-rows: 40 llm_requests rows, 0 not a success with input tokens
PASS facts: 6 new facts
PASS observations: 7 new observations
PASS entities: 104 entities
PASS recall: 6 recalls, 0 empty
PASS go-retain: 4 retains executed by the Go worker
PASS consolidation: 14 consolidations completed on Python, 0 on Go
PASS go-recall: 6 of 6 recalls served by Go
info: upstream calls of the live hybrid run: chat 13, embeddings 42
info: Go log: 0 lines mentioning error
hybrid-live: cost python record $0.0076, hybrid live $0.0068, total $0.0144; ledger now $12.4223
hybrid-live: 0 failed
```

The fetch also ran G1.4 on the fresh copy: `familyclaw-copy: 0 failed`. That covers httpdiff on 263 requests with 0
differing, equal schema and fingerprint, and 0 DDL from Go. The copy held 1 bank, 119 memory units, 5 documents,
38 chunks, 92 entities, 27 operations and 4 LLM rows.

Before writing the script I did the same three steps by hand, with the same outcome: 0 misses, an equal dump up to
DV-04 and H-38, and 3 of 6 retains on Go. I also ran a keyless dry run of D02 on the seeded copy against hsfakellm.
That dry run found the HNSW issue behind H-39.

```
scripts/gate/phase2-mock.sh --only R01,R02,R15,R44,R52    (default-off proof: no server code changed; hybrid and seed are opt-in hsrun flags)
  phase2-mock: R01-short-en-sync      pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R02-short-ru           pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R15-append-fold-x3-de  pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R44-hermes-session-ru  pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R52-async-payload      pass  python control identical; go equal
  phase2-mock: 5/5 scenarios green, 0 failed, 0 pending
go test ./cmd/hsrun/                                   -> ok (TestHybridEnv, TestCheckRunKind)
bin/golangci-lint run ./cmd/hsrun/...                  -> 0 issues
shellcheck scripts/gate/hybrid.sh scripts/gate/hybrid-live.sh -> clean
go run ./cmd/hsrun lint-corpus                         -> ok
go run ./tools/devcheck                                -> 42 problems, as before this task (none in DF.4 paths)
```

## Cost (ledger `~/.config/hindsight-go-port/spend.json`)

| run | USD |
|---|---|
| hand-run Python record (`hsrun/live-py`) | 0.0100 |
| `hybrid-live.sh` Python record (`hsrun/py`) | 0.0076 |
| `hybrid-live.sh` hybrid live (`hsrun/live`) | 0.0068 |
| **DF.4 total** | **0.0244** |

The ledger went from $12.3979 to $12.4223, which leaves $0.4777 under the $12.90 cap. The D02 session costs about
$0.007 per topology, so each train wave can afford a G6.D2 run.

## Deviations

- **H-38: the hybrid as a server under test.** Each server start opens its own startup window, so the `startup`
  pseudo-step holds each probe twice. The gate accepts only those lines and checks that the count is exactly double.
- **H-39: seeded runs under a lazy-vector-index profile drop the copy's `idx_mu_emb_*` HNSW indexes.** An HNSW build
  is randomized, so recall over two restores differs between the recording and the replay.
- **DV-04 is cited, no new row:** Go serves `/v1/version` with the five forced-off features (`file_upload_api`,
  `document_import_api`, `document_export_api`, `knowledge_banks`, `mcp`). Hermes reads only `version`.
- **No DF-DV row.** With the retain mix split between both workers, the hybrid wrote what pure Python writes in every
  green scenario. Python ran every consolidation and Go ran none. The mixed-worker interleaving left no `llm_requests`
  difference, because the runner waits for quiescence after each mutating step, so no ordering rows were needed.

## Assumptions

- "Fake-upstream recordings": each scenario is recorded fresh on pure Python against the in-process hsfakellm, and
  the hybrid replays that recording. The committed `recordings/retain` fixtures were recorded with
  auto-consolidation off, so they hold no consolidation calls.
- **The G6.D1 fallback rule is applied in one direction only.** `docs/routes.tsv` still marks `POST …/memories` and
  `POST …/memories/recall` as `stub-501` (it was last regenerated in P1.16), and Go registers handlers at runtime. The
  gate therefore checks only that a fallback follows a Go 501 on a route marked `stub-501` or `partial`, never on a
  route marked implemented. It does not check that every `stub-501` route fell back. See open issue 1.
- **S30-hermes-prod-path is not in G6.D1.** Under hsfakellm, Python's reflect ends in a 500 that S30 does not expect.
  D01 covers the same Hermes shape and expects that 500.
- **The live smoke runs on the frozen-clock exact profile.** Retries happen in the proxy (up to 5 attempts), not in the
  servers. The live run therefore proves real OpenRouter request/response and usage parsing on the Go retain and
  recall paths. It does not exercise Go's own retry or timeout branches; no fault occurred.
- **Which worker takes a retain is a timing race** (both poll every 50 ms here). Over the gate and the live runs, Go
  took a share of the retains; the totals are below. The hybrid gate fails only if Go took none at all.

## Open issues

1. **`docs/routes.tsv` and `routes.gen.go` status lag behind phases 2–3.** Retain and recall are implemented but still
   marked `stub-501`. Until the status is regenerated from the registered handlers, the "fallback count = `stub-501`
   calls" part of G6.D1 cannot be checked exactly. That is also a prerequisite for G6.D4's static check.
2. **Reflect is not covered under hsfakellm.** hsfakellm has no reflect agent model, so G6.D1 sees only Python's 500
   on both sides. Reflect parity in the hybrid is pure Python behind a replay, so the risk is low.
3. **Retain split.** G6.D1 cannot pick which worker runs a given retain. Coverage of Go's worker path in the gate is
   statistical, so see the totals.
