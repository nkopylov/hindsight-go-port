# hindsight-go-port

Go port of the [Hindsight](https://github.com/vectorize-io/hindsight) memory server
(`hindsight-api-slim` 1.3.0, upstream commit `47831d5`), compatible with the original
over HTTP API, MCP and the Postgres schema.

- `reference/` — upstream Hindsight pinned at `47831d5` (git submodule, read-only).
  Clone with `git clone --recurse-submodules`.
- `docs/plan/` — implementation plan: phases, tasks and gates.
- `docs/research/` — subsystem maps of the Python original that the plan is built on.
- `docs/deviations.md` — every intentional difference from the original.

The estimate and verification strategy live in the Claude Docs document
"Порт Hindsight на Go: оценка и план проверки".

## License

MIT, see `LICENSE`. This is a derivative work of Hindsight,
Copyright (c) 2025 Vectorize AI, Inc., used under the MIT License; see `NOTICE.md`.
