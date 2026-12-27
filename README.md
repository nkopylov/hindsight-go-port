# hindsight-go-port

[![CI](https://github.com/nkopylov/hindsight-go-port/actions/workflows/ci.yml/badge.svg)](https://github.com/nkopylov/hindsight-go-port/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/nkopylov/hindsight-go-port)](https://github.com/nkopylov/hindsight-go-port/releases/latest)
[![Go version](https://img.shields.io/github/go-mod/go-version/nkopylov/hindsight-go-port)](go.mod)
[![License: MIT](https://img.shields.io/github/license/nkopylov/hindsight-go-port)](LICENSE)

An unofficial Go port (fork) of [Hindsight](https://github.com/hindsightai/hindsight), the agent memory server by
Hindsight AI. It replaces Hindsight's API server (`hindsight-api-slim` 1.4.1): the same API
and MCP tools and the same Postgres schema, in a smaller and faster server. It runs the same algorithms and the same
prompts as the original. A few features are [not ported](#differences-from-hindsight); the [roadmap](ROADMAP.md) says
what comes next.

What it does: an agent stores what it learns with `retain`, finds it again with `recall`, and asks questions of
its memory with `reflect`. Memories are kept per bank (one agent or one user), grouped into facts, observations
and mental models. Several people can share a server, each with [a key and memories of their own](docs/getting-started.md#a-key-per-user). Knowledge banks, a second kind of bank, keep documents word for word (text, Office files, PDF,
images, audio and video) and find the right passage in them. Upstream describes Hindsight as "an agent memory system built to create smarter agents that
learn over time" and reports state-of-the-art results on the LongMemEval benchmark. Those are their claims, measured
on their Python server; what was measured on this port is below.

> Not affiliated with Hindsight AI. For Hindsight itself (documentation, integrations, Hindsight Cloud), go to the
> [original](https://github.com/hindsightai/hindsight).

## Why use it

Hindsight 1.4.1 and v0.13.3 of this port, with the same database, settings and limits (2 CPUs, 2 GB) on a GitHub runner
(linux/amd64), and a fake model that answers at once. [All numbers](docs/benchmarks/v0.13.3/tables.md),
[the method and how to repeat it](docs/benchmarks.md).

| | Hindsight 1.4.1 (Python) | This port, v0.13.3 |
|---|---|---|
| Memory after start / after load | 361 / 457 MB | 84 / 135 MB |
| Start, until the first healthy answer | 3.4 s | 0.1 s |
| Recall, median | 63.4 ms | 30.1 ms |
| Recall with a date in the query, median | 72.8 ms | 33.3 ms |
| Reflect, median | 143 ms | 76.8 ms |
| Retain, synchronous, median | 62.5 ms | 39.5 ms |
| Server CPU per recall / reflect / retain | 32.1 / 85.2 / 24.0 ms | 10.8 / 33.4 / 8.7 ms |
| Installed size | 1.2 GB virtualenv | one static binary, 68 MB |
| Retrieval quality, SciFact nDCG@10 ([report](docs/reports/quality-1.4.1.md)) | 0.5303 | 0.5303 |
| Hindsight's own recall cases passed, of 19 (same report) | 11 | 11 |

What these numbers mean:
- **Speed with a real model.** A real model takes seconds for retain and reflect, and both servers wait for it equally.
  What you save is the server's own part, tens of milliseconds per request.
- **Under load** (8 requests at once) the port answers 1.4 to 1.9 times as many recalls and reflects per second, and 1.2 times as
  many retains, whose slowest twentieth took a little longer than in Python (439 against 412 ms). Postgres does most of the work
  and is the limit.
- **Memory.** The first PDF after a start takes the server to about 450 MB for a while.
- **Quality.** For each of the 50 SciFact queries both servers got the same score, the same rank of the first hit and the same
  number of results, and they passed and failed the same recall cases. This compares the search, on stored embeddings and without a chat model.
- **Not measured:** the quality of answers with a real model on this version, banks of more than a few thousand memories, and
  runs of many hours.

## Differences from Hindsight

The user-visible ones. Every known difference is in [`docs/deviations.md`](docs/deviations.md).

- **Not ported:** the `llamacpp` provider (a chat model inside the
  server process); Oracle and other non-Postgres backends, and Postgres extensions other than pgvector; the LLM provider LiteLLM. Every HTTP route of Hindsight is there ([`docs/routes.tsv`](docs/routes.tsv)).
- **Extensions are compiled in.** Hindsight loads Python classes; here
  [your own code is a Go package](docs/plugins.md) in your own build of the server, and a skill for coding agents helps to
  port a Python class. Ready in the ordinary server: one API key, [a key per
  user](docs/getting-started.md#a-key-per-user), [Supabase sign-in](docs/getting-started.md#sign-in-with-supabase), memory defense,
  [a model or key per bank](docs/getting-started.md#a-model-or-key-per-bank), and the port's own
  [rights by tags](docs/getting-started.md#rights-by-tags) for people who share a bank.
- **Knowledge banks need one setting.** Hindsight's default embedder for them, EmbeddingGemma 2, runs only in Python.
  Set `HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER` to `text` (the embeddings your memory banks use; text only) or to `openai`,
  `gemini`, `vertex`, `voyage` or `cohere` ([how](docs/getting-started.md#knowledge-banks)). Audio and video need
  `ffmpeg` on the server, which the images do not contain ([how to add it](docs/getting-started.md#audio-and-video)).
- **Subscriptions instead of an API key** (Codex, ChatGPT, xAI, Nous, Claude Code, Cursor, Antigravity, GitHub Copilot)
  work as in Hindsight, and so do the risks: some sign in under the name of the vendor's own program, which the vendor may
  not allow ([read this first](docs/getting-started.md#subscriptions)). Claude and Codex were tried with
  real accounts, the others only against recorded requests.
- **A database password that changes** is read from a command, not from a Python function
  ([how](docs/getting-started.md#a-password-that-changes)).
- **Sign-in without a key** at Azure (`azure-entra`) and Anthropic (Workload Identity Federation) was compared with the
  requests of the vendors' own libraries, not tried on the live services.
- **Files in S3, Google Cloud Storage or Azure** were tested against fake services and one S3-compatible
  store (SeaweedFS), not against the live services. So was Supabase sign-in. The Batch API was tried live only with OpenAI.
- **Bedrock, Vertex AI, Fireworks and `openai-responses`** were checked against the requests the original sends, not
  against the live services. [Bedrock differs in some points](docs/migrate-from-hindsight.md#reranker-and-llm).
- **Embeddings and reranker.** Upstream's default, `local`, works: the same two models run inside the server, on the
  CPU only, and are downloaded on the first start. Other local models must be of the same two kinds; serve the rest
  with [Text Embeddings Inference](https://github.com/huggingface/text-embeddings-inference) and the `tei` providers.
  The hosted providers work too ([the list](docs/getting-started.md#hosted-embeddings-and-rerankers)); some of them were
  not tried on the live services. Not ported: the embeddings `onnx` and `litellm-sdk`, the rerankers `flashrank`, `onnx`, `jina-mlx` and
  `litellm-sdk`.
- **Decision model.** All five providers and every operation work ([how](docs/getting-started.md#a-decision-model)). They
  were compared with Hindsight's own code against scripted answers. Only `typesafe` was tried live, through OpenRouter.
- **Configuration** is the original's, `.env` file included. Settings of features that are not ported have no effect:
  for example a custom file store. The server and
  `check-config` name the ones you have set.
  [The list](docs/migrate-from-hindsight.md#settings-that-are-ignored).
- **Schema.** The same as in Hindsight 1.4.1. A database of an older Hindsight, back to 1.3.0, is migrated on start, and
  that step is one-way ([which versions](docs/migrate-from-hindsight.md#version-and-schema)). A newer one is refused.
- **Background tasks.** The worker runs 14 of the 15 task types; the other builds vector indexes on demand.
- **Text of uploaded files.** Hindsight converts files with a Python library, the port with its own code. Text, HTML and
  Office files give the same result. The text of a PDF can differ in spaces, line breaks and bullets
  ([details](docs/migrate-from-hindsight.md#uploaded-files)).
- **Web UI.** Not ported: Hindsight's own runs beside the port, in the all-in-one image or as a Compose profile
  ([how](docs/getting-started.md#web-ui)). It hides what the port does not have.
- **Admin commands.** `hindsight-admin` has backup, restore, `run-db-migration`, `repair-bank`, `rename-bank`,
  `repair-knowledge-bank`, `reembed`, `export-bank`, `import-bank` and the worker commands, with Hindsight's arguments
  and exit codes, and the login commands `chatgpt`, `cloud` and `xai-oauth`.
- **Monitoring and errors.** `/metrics` has the original's series, and its Grafana dashboards work; missing are only
  those of the Python runtime and of features not ported
  ([the list](docs/migrate-from-hindsight.md#metrics-and-logs)). JSON logs have the original's fields, but the texts
  of log lines differ. OpenTelemetry tracing sends the same spans over OTLP/HTTP. MCP error texts and SSE framing come from the Go MCP SDK.
- **Fixed here, still open upstream.** Nine bugs of the original, three of which lose data without an error: a large
  synchronous retain of several documents loses appended text or keeps outdated facts, a retain through the Batch API can
  store the facts of another document, and `rename-bank` deletes the files of a knowledge bank. [The list](docs/migrate-from-hindsight.md#bugs-of-hindsight-that-are-fixed-here).
- **Platforms.** Linux and macOS, amd64 and arm64. No Windows build.

## Quick start

With an OpenAI key, one container with the server, a Postgres and the web UI
([details and other models](docs/getting-started.md#one-command)):

```sh
docker run -it --name hindsight --restart unless-stopped -p 8888:8888 -p 9999:9999 \
  -e HINDSIGHT_API_LLM_API_KEY=$OPENAI_API_KEY \
  -v hindsight-data:/home/hindsight/.pg0 \
  ghcr.io/nkopylov/hindsight-go-port-allinone:latest
```

With Docker Compose (Postgres 18 with pgvector, and the server). The `demo` profile adds a deterministic fake
LLM, so no API key is needed; its answers are mechanical, not a model's.

```sh
curl -fsSLO https://raw.githubusercontent.com/nkopylov/hindsight-go-port/main/docker-compose.yml
docker compose --profile demo up -d --wait

curl -X POST localhost:8888/v1/default/banks/demo/memories -H 'Content-Type: application/json' \
  -d '{"items":[{"content":"Alice moved to Berlin in March 2026 and works as a nurse."}]}'
curl -X POST localhost:8888/v1/default/banks/demo/memories/recall -H 'Content-Type: application/json' \
  -d '{"query":"Where does Alice live?"}'
```

With a real model, put its settings in `.env` next to the compose file (start from
[`.env.example`](.env.example)), drop the demo data with `docker compose down -v`, and run
`docker compose up -d --wait`.

With a binary from [Releases](https://github.com/nkopylov/hindsight-go-port/releases) (Linux and macOS, amd64
and arm64) and a Postgres 18 with `vector`, `pg_trgm` and `btree_gin`:

```sh
export HINDSIGHT_API_DATABASE_URL=postgresql://hindsight:secret@localhost:5432/hindsight
export HINDSIGHT_API_LLM_API_KEY=sk-...                  # OpenAI by default
export HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai          # text-embedding-3-small
export HINDSIGHT_API_RERANKER_PROVIDER=rrf
./hindsight-api                                          # listens on :8888, like the original
```

[`docs/getting-started.md`](docs/getting-started.md) has the rest: OpenRouter, Anthropic, Ollama and local models,
API keys, the SDKs, backup and upgrade. The API is open by default, as in the original; see
[`SECURITY.md`](SECURITY.md) to require a key.

## Use from agents (MCP)

The server speaks MCP over streamable HTTP on the API port:
- `http://localhost:8888/mcp/{bank_id}/`: 41 tools bound to one memory bank;
- `http://localhost:8888/mcp/`: 54 tools, 10 of them for knowledge banks; each takes a `bank_id`;
- `http://localhost:8888/mcp/kb/{bank_id}/`: 8 tools bound to one knowledge bank.

```sh
claude mcp add --transport http hindsight http://localhost:8888/mcp/my-agent/
```

Clients that read an `mcpServers` file:

```json
{ "mcpServers": { "hindsight": { "type": "http", "url": "http://localhost:8888/mcp/my-agent/" } } }
```

The tools an agent uses most are `retain`, `recall` and `reflect`. Configs for other clients and for a server
with an API key: [Connect an agent over MCP](docs/getting-started.md#connect-an-agent-over-mcp). The official
Hindsight SDKs work unchanged: their Python, TypeScript and Go test suites give the same results here as on
Hindsight.

## Coming from Hindsight

[`docs/migrate-from-hindsight.md`](docs/migrate-from-hindsight.md) covers what to check first, how to test this
server next to yours on a copy of your database, how to switch, and how to roll back. `hindsight-api check-switch`
does most of the check for you: it reads your settings and your database, changes nothing, and names what you use that
is missing here.

## Status

v0.13.3 (December 2026) follows Hindsight 1.4.1. Before each release the port is checked against the Python original:
the same requests to both servers, the same scenarios with recorded model answers, and upstream's own system tests and
SDK test suites. Of the 572 system tests of 1.4.1, the 568 that do not need a missing feature all pass
([report](docs/reports/systest-1.4.1.md)). The [SDK suites of 1.4.1](docs/reports/sdk-1.4.1.md) give the
same results on both servers. One small production
deployment, a personal assistant with one bank on a 4 GB host, has run on it alone since 2026-12-18. Expect rough edges at
higher load.

## More

- [Roadmap](ROADMAP.md): what comes next, and what is not planned.
- [How the port was built and checked](docs/HOW-WE-PORTED.md): the method, the parity checks, the numbers.
- [Documentation index](docs/README.md), [contributing](CONTRIBUTING.md), [security](SECURITY.md).
- License: MIT, see [`LICENSE`](LICENSE). The port is a derivative work of Hindsight, Copyright (c) 2025 Vectorize
  AI, Inc., used under the MIT License. The recordings derived from LoCoMo are CC BY-NC 4.0; see
  [`NOTICE.md`](NOTICE.md).
