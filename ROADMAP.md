# Roadmap

Updated 2026-12-27, with v0.13.3. This is an order of work, not a promise: there are no dates, and it changes when
users ask for something else.

**The goal is that a Hindsight user can switch to this port without giving anything up.** The port uses the same
Postgres schema, so your data is not what stops you. What can stop you is a setting, a command, a dashboard or a
feature that is missing here. The roadmap removes those first.

What is missing today: [Differences from Hindsight](README.md#differences-from-hindsight). How large each piece is:
[What is left to full parity](docs/plan/parity-gap.md).

## Now

Of what Hindsight 1.4.1 has on by default, only the built-in embedder of knowledge banks is missing. The [releases](https://github.com/nkopylov/hindsight-go-port/releases)
say what came when. Next:

- [ ] Try on live services what was only compared with recorded requests: the Batch API of providers other than OpenAI, S3, Google Cloud Storage, Azure,
      Bedrock, Vertex AI, Supabase, and the subscriptions other than Claude and Codex. Reports from users help here.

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
