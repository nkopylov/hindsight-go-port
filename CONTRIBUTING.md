# Contributing

This is a port: the Python server [Hindsight](https://github.com/hindsightai/hindsight) 1.4.1 is the
specification. A change is correct when the Go server does what the original does, or when the
difference is deliberate and written down in [`docs/deviations.md`](docs/deviations.md).

Behaviour that is the same in the original is not a bug here: report it
[upstream](https://github.com/hindsightai/hindsight/issues).

Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## Setup

- Go: the version in `go.mod`.
- Postgres 18 with pgvector 0.8 for anything that touches a database.
- `git clone --recurse-submodules`: `reference/` is the upstream source at the ported commit. Tools
  and checks read it.

For the checks that run the original next to the port (oracle tests, HTTP diffs, phase gates):

```
scripts/harness/setup-ref.sh      # .venv-ref: Python 3.12.11, hindsight-api-slim==1.4.1, Postgres via pg0, libfaketime
scripts/harness/setup-client.sh   # .venv-client: the Python SDK, for SDK-driven scenarios
```

macOS and Linux (amd64, arm64) are supported. The gates are tuned on macOS; Linux differences are
listed in `docs/deviations.md` (H-67 to H-71).

## Checks

| What | Command | Needs |
|---|---|---|
| Unit tests, race detector | `go test -race ./...` | `.venv-ref` (it also brings Postgres 18.7 with pgvector) |
| Lint (also bans `time.Now` and `uuid.New` outside `internal/clock`, `internal/ids`) | `make lint` | Go |
| Deviations table and function inventory | `make gate-hygiene` | submodule |
| Go function vs the Python original, fuzzed | `make test-oracle` | `.venv-ref` |
| Integration tests | `go test -tags integration ./...` | `.venv-ref`, Postgres |
| A phase gate | `scripts/gates/phase5.sh`, `scripts/gate/phase2.sh`, ... | `.venv-ref` |

CI runs the first three on every pull request, with `.venv-ref` built by `setup-ref.sh`, plus gofmt, `go vet`, govulncheck, shellcheck
and actionlint. Run the oracle tests and the gate of the area you
changed before you ask for review, and say in the pull request which ones you ran.

A weekly workflow (`.github/workflows/linux-platform.yml`) runs the platform-sensitive part of the gates on
linux/amd64: HTTP and MCP diffs, Python-vs-Go recall, scenario replays, a short hybrid run and the oracles at
small N (`scripts/harness/linux-platform.sh`). TLA+, the large oracle runs and the private gates are not in it;
they run locally.

No check calls a paid LLM: scenarios replay recorded LLM answers, or use the deterministic fake
(`cmd/hsfakellm`).

## Rules for changes

- **Parity first.** Port what the Python code does, including its edge cases, the order of
  results, and error bodies. If the Go server must differ, add a row to `docs/deviations.md` in
  the same pull request; `go run ./tools/devcheck` checks the table.
- **A test before the fix.** For a parity bug, the failing test is an oracle case, an HTTP diff
  request or a scenario that shows the original's answer.
- **Time and ids** go through `internal/clock` and `internal/ids`, so that recorded runs replay.
- **No private data** in commits: memory content, recordings of real banks, keys. Test data is
  synthetic. `scripts/harness/guard-private.sh` is a pre-commit check for this.
- Comments explain what a reader would otherwise get wrong. History and investigations go into the
  commit message.

## Following upstream

The port targets one upstream release at a time (`reference/` pins it). A new release is a
separate piece of work: diff `reference/` against the new tag, update the oracle and the recorded
cassettes, port the changes, and run all gates. See [`docs/plan/`](docs/plan/README.md).

## License

Contributions are under the MIT license of this repository (see `LICENSE` and `NOTICE.md`).
