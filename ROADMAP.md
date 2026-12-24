# Roadmap

Updated 2026-12-24, with v0.12.0. This is an order of work, not a promise: there are no dates, and it changes when
users ask for something else.

**The goal is that a Hindsight user can switch to this port without giving anything up.** The port uses the same
Postgres schema, so your data is not what stops you. What can stop you is a setting, a command, a dashboard or a
feature that is missing here. The roadmap removes those first and ports the large features after.

What is missing today: [Differences from Hindsight](README.md#differences-from-hindsight). How large each piece is:
[What is left to full parity](docs/plan/parity-gap.md).

## 0.5.0: run it like Hindsight (done)

- [x] A check that answers "can I switch?": it reads your settings and your database and names everything you use
      that the port does not have.
- [x] Metrics: the model calls, tokens, operations, queues, database pool and recall and retain phases that
      Hindsight reports. Series about Python's event loop have no equivalent.
- [x] Logs in JSON (`HINDSIGHT_API_LOG_FORMAT=json`).
- [x] The admin commands `run-db-migration`, `repair-bank`, `rename-bank` and `reembed`.

## 0.6.0: your settings work (done)

- [x] LLM chains: move to the next model when one fails, share the load, or choose by metadata.
- [x] LLM providers: `openai-responses`, Fireworks, Vertex AI and Bedrock. Not yet tried on the live services.
- [x] The hosted embeddings and rerankers that were missing, such as Cohere and Gemini embeddings. Not yet tried on the
      live services either.

## 0.7.0: moving banks, attachments and files (done)

- [x] Export, import and clone of banks and documents, with archives that Hindsight can read and write.
- [x] Attachments and images for the model. Not yet tried with a real model.
- [x] File upload. The text of a PDF can differ a little from Hindsight's, because its converter is a Python
      library.

[Plan](docs/plan/transfer-and-files-0.7.0.md).

## 0.8.0: knowledge banks (done)

- [x] Hindsight 1.4.1.
- [x] Knowledge banks for text, Office files, PDF and images: documents, search, MCP tools, and the link to reflect. They
      need a hosted embedder, or the memory banks' own for text; Hindsight's built-in default runs only in Python. Not
      yet tried on the live services.

[Plan](docs/plan/knowledge-banks-0.8.0.md).

## 0.9.0: tracing, S3, Batch API, subscriptions (done)

- [x] OpenTelemetry tracing over OTLP/HTTP, with Hindsight's spans.
- [x] Files in S3 and compatible stores. Not yet tried on AWS.
- [x] Retain through the Batch API of OpenAI, Groq, Anthropic, Gemini and Fireworks. Not yet tried on the live services.
- [x] Providers that sign in with a subscription: Codex, ChatGPT, xAI, Nous, Claude Code, Cursor, Antigravity and GitHub
      Copilot. Claude and Codex were tried with real accounts, the others not yet.

## 0.10.0: Google Cloud Storage, Azure, audio and video (done)

- [x] Files in Google Cloud Storage and Azure Blob Storage. Not yet tried on the live services.
- [x] Audio and video in knowledge banks, cut by the `ffmpeg` installed on the server. Not yet tried with a real embedder.

## 0.11.0: keys per project and per user (done)

Hindsight ships these as ready extensions. A Go program cannot load their Python classes, so the port has the same
behaviour inside and takes the same settings.

- [x] A model and a key per bank and operation, with the settings of `bank-llm-routing`.
- [x] The setting that names Hindsight's built-in memory defense no longer stops the start.
- [x] An API key per user, each with a Postgres schema of their own (`static-keys-tenant`).
- [x] Sign-in with Supabase (`supabase-tenant`). Not yet tried on a real project.

## 0.12.0: rights by tags (done)

- [x] Keys that see and write only some tags of a bank, for people who share one
      ([how](docs/getting-started.md#rights-by-tags)). Hindsight has the checks for this but no ready extension, so the setting
      is the port's own.

## 0.13.0: your own code, the decision model, cloud sign-ins (in progress)

- [x] Plugins in Go that you compile into your own server with one command, for every place where Hindsight takes a Python
      class: sign-in, the choice of the model, memory defense, checks of operations, HTTP routes and MCP tools
      ([how](docs/plugins.md)).
- [x] A skill for coding agents that rewrites a Python extension as a plugin, moves its tests and compares both.
- [x] The decision model, with the reranker `typesafe` ([how](docs/getting-started.md#a-decision-model)).
- [x] A read replica for recall, a database password that changes while the server runs, sign-in with Azure Entra and
      Anthropic workload identity, and prompt caching for Gemini.

## When someone asks

The port and the Python server side by side on one database, `llamacpp`, Hindsight's default embedder for knowledge banks
(EmbeddingGemma 2) inside the server, other Postgres extensions, vector indexes on demand, HEIC and AVIF pictures, and
Windows.

## Not planned

- Oracle.
- Loading extensions and validators written in Python: a Go program cannot. [Port them](docs/plugins.md).
- LiteLLM inside the server. Its proxy works today through the `openai` provider and a base URL.
- Databases from before Hindsight 1.3.0. Start Hindsight 1.3.0 on them once, then switch.

## All the time

New Hindsight releases come first: the port follows them in the parts it has.

## Ask for something

[Open an issue](https://github.com/nkopylov/hindsight-go-port/issues) and say what stops you from switching. A feature
someone needs moves ahead of one nobody asked for.
