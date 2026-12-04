# Go-port harness copy of hindsight-system-tests (plan P0.18)

Source: `git -C reference archive v1.3.0 hindsight-system-tests` (tag v1.3.0, not the submodule HEAD 47831d5).
`scripts/harness/setup-systest.sh` checks that the copy differs from the tag only in these files:

| File | Change |
|---|---|
| `pyproject.toml`, `uv.lock` | client path `../hindsight-clients/python` → `../../.ref-v1.3.0/hindsight-clients/python` (same tag); `addopts` loads `-p hindsight_system_tests.harness` |
| `hindsight_system_tests/server.py` | server, worker and admin commands come from `HINDSIGHT_SYSTEST_{SERVER,WORKER,ADMIN}_CMD` (shlex-split, required) instead of `uv run --project hindsight-api-slim …` |
| `hindsight_system_tests/stub_server.py` | `install_request_log(app)` |
| `tests/conftest.py` | `BANK_LLM_ROUTING_EXTENSION_DIR` → `.ref-v1.3.0/hindsight-extensions/bank-llm-routing` (same tag; upstream points at the monorepo's `hindsight-extensions/`, story 98) |
| `hindsight_system_tests/harness.py` (new) | pytest plugin: stub request log, invariants after each test body, results file |
| `HARNESS.md` (new) | this file |

Environment (all optional except the commands):

| Variable | Meaning |
|---|---|
| `HINDSIGHT_SYSTEST_SERVER_CMD` / `_WORKER_CMD` / `_ADMIN_CMD` | argv prefix; the worker gets `--http-host/--http-port` appended, admin gets its subcommand |
| `HINDSIGHT_SYSTEST_REQUEST_LOG` | JSONL of every request the provider stub receives: `seq`, `test` (nodeid), `method`, `path`, `query`, `status`, `headers` (minus `host`, `content-length`), `body` |
| `HINDSIGHT_SYSTEST_INVARIANTS_CMD` | run at the end of each test's call phase (before its bank is deleted) once a server has started; `{url}` → `postgresql://hindsight:hindsight@127.0.0.1:15499/hindsight`, `{dim}` → `384`; every non-empty stdout line is a violation (JSON or text); exit ≠ 0 with no output is recorded as an error row |
| `HINDSIGHT_SYSTEST_INVARIANTS_LOG` | default `runs/systest-invariants.jsonl` (`{"test", "violation"}` per line) |
| `HINDSIGHT_SYSTEST_RESULTS` | JSON `{collected, exitstatus, wall_seconds, tests: {nodeid: {status, duration, when?}}}`; status ∈ passed, failed, skipped (xfail counts as skipped) |

Run: `scripts/harness/setup-systest.sh` once, then `scripts/harness/run-systest.sh [--runs N] [--baseline] [-- pytest args]`
(defaults to the reference venv `.venv-ref`, direct exec).
