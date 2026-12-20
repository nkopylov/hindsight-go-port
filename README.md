# hindsight-go-port

[![CI](https://github.com/nkopylov/hindsight-go-port/actions/workflows/ci.yml/badge.svg)](https://github.com/nkopylov/hindsight-go-port/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/nkopylov/hindsight-go-port)](https://github.com/nkopylov/hindsight-go-port/releases/latest)
[![Go version](https://img.shields.io/github/go-mod/go-version/nkopylov/hindsight-go-port)](go.mod)
[![License: MIT](https://img.shields.io/github/license/nkopylov/hindsight-go-port)](LICENSE)

An unofficial Go port of [Hindsight](https://github.com/hindsightai/hindsight), the agent memory server by
Hindsight AI (formerly Vectorize). It ports `hindsight-api-slim` **1.3.0** (upstream commit `47831d5`).

The Go server serves the same HTTP API and MCP tools as the original, on the same Postgres schema. Clients and
SDKs written for Hindsight work against it unchanged. It can share one database with a running Python server
and take over task types one by one.

> **This is a port, not a fork or a rewrite.** The Python code is the specification, and every known
> difference is listed in [`docs/deviations.md`](docs/deviations.md). It is not affiliated with Hindsight AI (formerly Vectorize). For
> Hindsight itself (features, docs, cloud), go to the [original](https://github.com/hindsightai/hindsight).

**Status (December 2026).**
- All six phases of the [plan](docs/plan/README.md) passed their gates.
- One deployment serves a family assistant on a 4 GB host.
  - Since 2026-12-09 it has run in a hybrid setup: Go serves the requests, and Python 1.3.0 runs next to it as
    a fallback.
  - Since 2026-12-17 Go also runs every task type it supports.
- The plan is to remove the Python fallback after 14 days in which no request falls back to it.
- That is a small production: expect rough edges at higher load.

## Go vs Python at a glance

| | Python 1.3.0 | Go port | Source |
|---|---|---|---|
| Server memory in production (RSS, same host, same bank) | 429–484 MB | 59–83 MB | [P6.0](docs/reports/phase-6/P6.0.md), status 2026-12-17 |
| Memory under load (2-CPU container, fake LLM) | 360–517 MB | 112 MB idle, 200 MB peak | [P6.1](docs/reports/phase-6/P6.1.md) |
| Memory growth, 6 h soak | — | 0.39 MB/h, 0 failed of 14,738 requests | P6.1 |
| On disk | 1.6 GB virtualenv | one 51 MB static binary (`CGO_ENABLED=0`) | P6.0 |
| Retain, synchronous (median of 30, stub LLM) | 113 ms | 69 ms | [P5.36](docs/reports/phase-5/P5.36.md) |
| Reflect (median of 30, stub LLM) | 296 ms | 207 ms | P5.36 |
| Recall p50 / p99 at 2 rps (8,683 memories) | not measured | 15.6 / 36.8 ms | P6.1 |
| Retrieval quality (SciFact nDCG@10, 5 seeds) | 0.5229 | 0.5229 | [P6.15a](docs/reports/phase-6/P6.15a.md) |
| LongMemEval, 20 questions (same window, same judge) | 15/20 | 13/20, same verdict on 18 | [P6.15b](docs/reports/phase-6/P6.15b.md) |

Notes on these numbers:
- The latencies exclude LLM time: a stub answers instantly. With a real LLM, the model call dominates retain and
  reflect, and both servers spend the same time waiting for it.
- The Go server's memory floor is about 80 MB of live heap: the multilingual date parser's locale tables and the
  tokenizer.
- LongMemEval on 20 questions is a small sample: the 95% intervals are [0.55, 0.90] and [0.45, 0.85].
  - On the two questions where the verdicts differ, Go's answer contains the right answer with extra detail.
  - On one of them, both servers recalled byte-identical context.
- Not measured yet: startup time, CPU per request, and LoCoMo on the Go side (it needs paid LLM calls; Python's
  number is in [`reports/phase0`](reports/phase0/PHASE0-REPORT.md)).

## What is ported

| Area | Status |
|---|---|
| HTTP API | 102 of 137 upstream routes. Another 6 answer exactly as Python does with their feature flag off, 5 are retired upstream too (410), and 24 are not ported (404). List: [`docs/routes.tsv`](docs/routes.tsv) |
| MCP | 39 tools on `/mcp/`, 36 on `/mcp/{bank}/`, same JSON-RPC content |
| Retain | fact extraction (all modes), entities, links, chunking, delta retain, curation, reprocess, memory defense |
| Recall | semantic, text, graph and temporal retrieval, RRF, rerankers (`rrf`, `tei`, `cohere`, `siliconflow`, `openrouter`, `zeroentropy`), tag groups, temporal windows, budgets |
| Reflect | the agent loop with its tools, directives, response schemas |
| Consolidation | observations, the observation tree, scheduled and auto consolidation |
| Mental models, pages, bank templates, webhooks | all routes and tasks |
| Worker | 5 of 13 task types: `batch_retain`, `graph_maintenance`, `consolidation`, `refresh_mental_model`, `webhook_delivery` |
| LLM providers | OpenAI-compatible (`openai`, `openrouter`, `groq`, `ollama`, `lmstudio`, `deepseek`, and others), Anthropic, Gemini |
| Embeddings | `openai`, `openrouter` (any OpenAI-compatible endpoint), `tei` (Text Embeddings Inference) |
| Schema | the same Postgres schema at the 1.3.0 head. Go creates a fresh database; it does not run Python's migrations on an older one |
| Admin CLI | `backup`, `restore`, `decommission-worker(s)`, `worker-status`; backups are interchangeable with Python's |

## What is not ported

These are out of scope by decision (D9 in the [plan](docs/plan/README.md)):
- knowledge banks;
- file upload, conversion and attachments;
- document and bank export, import and clone;
- local embedding and reranker models in the server process (serve them with Text Embeddings Inference and the `tei`
  providers instead);
- Oracle and other non-Postgres backends;
- per-operation LLM routing;
- the Batch API.

Go answers these routes 404, or exactly what Python answers with the feature flag off. A Python server next to it
can still serve them (see [Running next to Python](#running-next-to-python)).

The most noticeable intentional differences (all in [`docs/deviations.md`](docs/deviations.md)):
- `HINDSIGHT_API_EMBEDDINGS_PROVIDER=local`, the upstream default, is refused at startup; use `tei`, `openai` or
  `openrouter`. The compose `local` profile runs the original's default models in TEI.
- In-process rerankers (`local`, flashrank and others) are accepted only with reranking off; `tei` serves the
  same default model.
- No `.env` file is read; configuration comes from the process environment.
- A database below schema 1.3.0 is refused. Run Hindsight 1.3.0 once to migrate it.
- MCP error texts and SSE framing come from the Go MCP SDK.

## Quick start

[`docs/getting-started.md`](docs/getting-started.md) has the rest: model settings for OpenAI, OpenRouter,
Anthropic and a local Ollama, MCP client configs, the SDKs, API keys, backup and upgrade.

### Docker Compose

The compose file runs Postgres 18 with pgvector and the server; the server creates the schema on first start.
To try it without an API key, the `demo` profile adds `hsfakellm` (image
`ghcr.io/nkopylov/hindsight-go-port-fakellm`), the test harness's deterministic fake LLM and embeddings server.
Its answers are mechanical, not a model's.

```sh
curl -fsSLO https://raw.githubusercontent.com/nkopylov/hindsight-go-port/main/docker-compose.yml
docker compose --profile demo up -d --wait

curl -X PUT localhost:8888/v1/default/banks/demo -H 'Content-Type: application/json' -d '{"name":"Demo"}'
curl -X POST localhost:8888/v1/default/banks/demo/memories -H 'Content-Type: application/json' \
  -d '{"items":[{"content":"Alice moved to Berlin in March 2026 and works as a nurse."}]}'
curl -X POST localhost:8888/v1/default/banks/demo/memories/recall -H 'Content-Type: application/json' \
  -d '{"query":"Where does Alice live?"}'
```

With a real provider, put the settings in `.env` next to the compose file:

```sh
curl -fsSL -o .env https://raw.githubusercontent.com/nkopylov/hindsight-go-port/main/.env.example
# set HINDSIGHT_API_LLM_API_KEY; for other providers see docs/getting-started.md
docker compose down -v   # drop the demo data: its embeddings come from the fake
docker compose up -d --wait
```

The `local` profile adds two [Text Embeddings Inference](https://github.com/huggingface/text-embeddings-inference)
containers with the original's default models, `BAAI/bge-small-en-v1.5` and `hindsight-ai/hs-rerank-1`. Set
`HINDSIGHT_API_EMBEDDINGS_PROVIDER=tei` and `HINDSIGHT_API_RERANKER_PROVIDER=tei` and add `--profile local`; it
combines with `demo` or with a real LLM in `.env`. The reranker needs several GB of RAM. Details and the arm64
image are in [Local models (TEI)](docs/getting-started.md#local-models-tei).

The data lives in the `pgdata` volume; `docker compose down -v` deletes it.

### Binary from Releases

[Releases](https://github.com/nkopylov/hindsight-go-port/releases) have archives for Linux and macOS (amd64 and
arm64) with `hindsight-api`, `hindsight-admin` and `hsfront`, and `checksums.txt`. They need:
- Postgres 18 with `vector` (pgvector 0.8), `pg_trgm` and `btree_gin`. This is the tested combination.
- An LLM and an embeddings endpoint (OpenAI-compatible, or Text Embeddings Inference). There is no built-in
  embedding model.
- `HINDSIGHT_API_DATABASE_URL`. Without it the server looks for the embedded `pg0` Postgres and exits after
  about a minute if it is missing.

There is no Windows build.

```sh
export HINDSIGHT_API_DATABASE_URL=postgresql://hindsight:secret@localhost:5432/hindsight
export HINDSIGHT_API_LLM_PROVIDER=openrouter
export HINDSIGHT_API_LLM_MODEL=openai/gpt-4o-mini
export HINDSIGHT_API_LLM_API_KEY=...
export HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter
export HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL=openai/text-embedding-3-small
export HINDSIGHT_API_RERANKER_PROVIDER=rrf
./hindsight-api            # listens on :8888, like the original
```

`hindsight-api check-config --env-file FILE` checks a configuration without starting the server.

### Build from source

With Go 1.26:

```sh
git clone https://github.com/nkopylov/hindsight-go-port
cd hindsight-go-port
CGO_ENABLED=0 go build -trimpath -o bin/ ./cmd/hindsight-api ./cmd/hsfront ./cmd/hindsight-admin
```

The `reference/` submodule is needed only for the tests; see [`CONTRIBUTING.md`](CONTRIBUTING.md).

Configuration uses the original's `HINDSIGHT_API_*` variables. Go-only switches start with `HINDSIGHT_GO_`. The
API is open by default, as in the original; see [`SECURITY.md`](SECURITY.md) to require a key.

## Use as an MCP server

The server speaks MCP over streamable HTTP on the same port as the API:
- `http://localhost:8888/mcp/`: 39 tools; each tool takes an optional `bank_id` (default: the bank `default`).
- `http://localhost:8888/mcp/{bank_id}/`: 36 tools bound to one bank.

Start it with the compose file above, or with `docker run` against a Postgres you already have:

```sh
docker run -d -p 8888:8888 \
  -e HINDSIGHT_API_DATABASE_URL=postgresql://hindsight:secret@host.docker.internal:5432/hindsight \
  -e HINDSIGHT_API_LLM_API_KEY=... \
  -e HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai \
  -e HINDSIGHT_API_RERANKER_PROVIDER=rrf \
  ghcr.io/nkopylov/hindsight-go-port:0.1.1
```

Client configuration (Claude Code's `.mcp.json`; clients that start only local servers need a bridge, see
below):

```json
{
  "mcpServers": {
    "hindsight": {
      "type": "http",
      "url": "http://localhost:8888/mcp/"
    }
  }
}
```

In Claude Code: `claude mcp add --transport http hindsight http://localhost:8888/mcp/`. With an API key set
(see [`SECURITY.md`](SECURITY.md)), clients send `Authorization: Bearer <key>`. Configs for other clients,
with and without a key: [`docs/getting-started.md`](docs/getting-started.md#connect-an-agent-over-mcp).

## Running next to Python

The setup in production (`deploy/familyclaw/` is that deployment's kit: systemd units, install, canary, rollback):

```
client → hsfront :8888 → Go :8890
                           └─ answers 501 → Python 1.3.0 :8889   (one Postgres for both)
```

Both servers run workers on the same queue:
- They claim with `SKIP LOCKED` under distinct worker ids.
- `HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true` makes Go claim only the task types it runs.
- `hsfront` can pin chosen routes to Python.
- Rollback means stopping Go and `hsfront`; Python then serves the same database.

## How parity is checked

The Python original runs next to the Go code in the test harness; recorded answers stand in for any LLM call.

- **Function oracles.** `tools/pyoracle` exposes 361 functions of the original. Go tests call them on generated
  inputs and compare the results exactly:
  - 100,000 cases per target as the standard;
  - 1,000,000 cases for the closing runs;
  - 0 mismatches in every closing run.
- **HTTP diffs.** Request corpora are replayed against both servers and the answers compared byte for byte
  (after documented normalizations):
  - phase 1: 1,440 requests;
  - MCP: 1,262 calls;
  - 1,369 validation-error cases.
- **Recorded LLM traffic.** Scenarios replay recorded LLM answers (`recordings/`, `testdata/cassettes`), or use a
  deterministic fake LLM (`cmd/hsfakellm`). The resulting databases are dumped and compared row by row.
  - The harness itself is deterministic: 1,395 of 1,395 repeated runs gave identical dumps.
  - The whole project spent about $12.94 on real LLM calls: recordings, plus $0.44 for the LongMemEval comparison.
- **Upstream tests.**
  - 392 of the original's queue and consolidation tests and 338 of its MCP tests are ported.
  - The upstream system tests (v1.3.3) pass: 446 of 446 required checks.
  - The Python, TypeScript, Go and Rust SDK suites pass against the Go server.
- **Formal models.** The queue and consolidation protocols are modelled in TLA+ (`tla/`, 32 configurations,
  checked with TLC). They found races that exist in the original too. These are reproduced against Python (15
  repro scripts) and kept as is in the port (rows `FC4-*` in `docs/deviations.md`), so both servers behave the same.
- **Mixed fleet.** Python and Go workers share one queue while workers are killed (`cmd/hsstress`):
  - 34 of 34 handover runs;
  - 60 of 60 hybrid-gate checks.
- **Invariants.** 37 SQL invariants (queue states, links, observation sources) are checked nightly against the
  production database (`cmd/hsinvariants`).
- **Gates.** Each phase closes on a gate script that runs all of the above twice from a clean tree and writes an
  evidence bundle (`out/evidence/`). Reports: [`docs/reports/`](docs/reports).

CI runs lint (gofmt, vet, golangci-lint, govulncheck, shellcheck, actionlint), unit tests with the race detector, and the
documentation checks. The gates need the Python reference
environment and run locally; see [`CONTRIBUTING.md`](CONTRIBUTING.md).

## How parity will be kept

- The port follows one upstream release at a time; `reference/` pins it.
- [`docs/catchup.md`](docs/catchup.md) is the monthly routine:
  1. `go run ./tools/upstreamdiff` lists the upstream commits since the pinned one and flags changes to schema
     migrations, prompts, the OpenAPI spec and configuration.
  2. Each commit gets a decision: port, defer or skip.
  3. Ported changes come with their oracle cases and re-recorded cassettes.
- New upstream migrations are added as an overlay (`internal/db/schema/migrations/`) and rehearsed with
  `tools/schemagate`.
- A rehearsal over `v1.3.0..47831d5` (23 commits) is in [`docs/catchup-log.md`](docs/catchup-log.md).
- A user-visible difference is a bug unless it has a row in `docs/deviations.md`. Use the "Differs from Hindsight"
  issue template.

## How it was built

The port was written by AI coding agents (Claude Code, many agents working in parallel) under one human's
direction. It took about three weeks, from 2026-11-27 to 2026-12-17: 525 commits, about 295,000 lines of Go, of
which 104,000 are tests. Agents wrote the code and the checks; independent agents verified each task before it
was accepted. The plan, the decisions and every report are in the repository.

The method, with its numbers and limits: [`docs/HOW-WE-PORTED.md`](docs/HOW-WE-PORTED.md).

The approach, in order:
1. **Research** ([`docs/research/`](docs/research)): maps of every subsystem of the original, with file and line
   references.
2. **Plan** ([`docs/plan/`](docs/plan/README.md)): six phases. Each has tasks with acceptance checks
   and closes on a gate that must pass twice. The plan also records the decisions D1–D14: what not to port, how to
   test without paying for an LLM, dogfooding instead of shadow traffic.
3. **Phase 0, harness.**
   - A pinned Python reference environment.
   - A deterministic clock and ids.
   - Recording and replay of LLM traffic.
   - Database dumps that can be compared.
   - Oracle bindings to the original's functions.
4. **Phase 1, foundation:** configuration, schema, HTTP routing, error bodies, read APIs.
5. **Phases 2–5, behaviour.** Retain, recall, the queue with consolidation, and reflect with mental models, pages
   and MCP. Each phase was proven against the original with oracles, HTTP diffs and recorded scenarios; the queue
   and consolidation also with TLA+ models.
6. **Phase 6 and dogfooding.** Production rollout behind `hsfront`, task types moved from Python to Go one at a
   time, nightly invariants, and the tooling for the final switch.

Every map from a Go symbol to its Python source (`file:line`) is in [`docs/port-map.tsv`](docs/port-map.tsv),
2,683 rows.

## Repository layout

| Path | What |
|---|---|
| `cmd/hindsight-api` | the server |
| `cmd/hsfront` | the front proxy for running next to Python |
| `cmd/hindsight-admin` | backup, restore, worker administration |
| `cmd/hs*`, `tools/` | the test harness: runners, diff tools, fake LLM, stress and invariant checks |
| `internal/` | the port, one package per subsystem of the original |
| `reference/` | the upstream source at the ported commit (git submodule) |
| `corpus/`, `recordings/`, `testdata/` | scenarios, recorded LLM traffic, oracle cases |
| `tla/` | TLA+ models of the queue and consolidation |
| `docs/` | research, plan, deviations, reports |
| `deploy/familyclaw/` | the deploy kit of the one production setup |

## License

MIT, see [`LICENSE`](LICENSE). The port is a derivative work of Hindsight, Copyright (c) 2025 Vectorize AI, Inc.,
used under the MIT License. Third-party data has its own terms: the recordings derived from LoCoMo are CC BY-NC
4.0. See [`NOTICE.md`](NOTICE.md).
