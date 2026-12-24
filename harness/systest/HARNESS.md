# Go-port harness copy of hindsight-system-tests (plan P0.18)

Source: `git -C reference archive v1.4.1 hindsight-system-tests` (tag v1.4.1).
`scripts/harness/setup-systest.sh` checks that the copy differs from the tag only in these files:

| File | Change |
|---|---|
| `pyproject.toml`, `uv.lock` | client path `../hindsight-clients/python` → `../../.ref-v1.4.1/hindsight-clients/python` (same tag); `addopts` loads `-p hindsight_system_tests.harness` |
| `hindsight_system_tests/server.py` | server, worker and admin commands come from `HINDSIGHT_SYSTEST_{SERVER,WORKER,ADMIN}_CMD` (shlex-split, required) instead of `uv run --project hindsight-api-slim …`; `HINDSIGHT_SYSTEST_ENV_PATCH`; `HINDSIGHT_SYSTEST_PG0` (a fixed `name:port`, where upstream names the instance after the checkout, picks a free port and keeps its data in `.local-db/systest`) |
| `hindsight_system_tests/stub_server.py` | `install_request_log(app)` |
| `tests/conftest.py` | `BANK_LLM_ROUTING_EXTENSION_DIR` → `.ref-v1.4.1/hindsight-extensions/bank-llm-routing` (same tag; upstream points at the monorepo's `hindsight-extensions/`, story 98) |
| `hindsight_system_tests/harness.py` (new) | pytest plugin: stub request log, invariants after each test body, results file |
| `HARNESS.md` (new) | this file |
| `phase4-prod.txt`, `phase4-skip.tsv`, `phase4-racy.tsv`, `env-phase4.patch` (new) | G4.7 (plan phase 4 §5): the prod list, its skip rows, its race rows (a listed test may fail in one run with its known race only, DV4-35), and the environment patch (`RERANKER_PROVIDER=rrf`, DV4-15), run by `scripts/gates/systest.sh` |
| `scope.yaml`, `scope.lock` (new) | G5.6 (plan phase 5 §5): `in_scope` or `out_of_scope` with its deviation row for every collected element, and the sha256 that freezes it; read by `tools/systestcmp`, run by `scripts/p5/systest.sh` |
| `plugins/` (new) | the extension classes of `server_extensions/` as Go plugins under the Python names; the tests that load them pass on a server built with `go run ./cmd/hindsight-build --server . --with ./harness/systest/plugins` |

Environment (all optional except the commands; `HINDSIGHT_SYSTEST_DATABASE_URL`, upstream's, overrides the pg0 URL):

| Variable | Meaning |
|---|---|
| `HINDSIGHT_SYSTEST_SERVER_CMD` / `_WORKER_CMD` / `_ADMIN_CMD` | argv prefix; the worker gets `--http-host/--http-port` appended, admin gets its subcommand |
| `HINDSIGHT_SYSTEST_REQUEST_LOG` | JSONL of every request the provider stub receives: `seq`, `test` (nodeid), `method`, `path`, `query`, `status`, `headers` (minus `host`, `content-length`), `body` |
| `HINDSIGHT_SYSTEST_INVARIANTS_CMD` | run at the end of each test's call phase (before its bank is deleted) once a server has started; `{url}` → `postgresql://hindsight:hindsight@127.0.0.1:<pg0 port>/hindsight`, `{dim}` → `384`; every non-empty stdout line is a violation (JSON or text); exit ≠ 0 with no output is recorded as an error row |
| `HINDSIGHT_SYSTEST_INVARIANTS_LOG` | default `runs/systest-invariants.jsonl` (`{"test", "violation"}` per line) |
| `HINDSIGHT_SYSTEST_ENV_PATCH` | a file of `HINDSIGHT_API_*=value` lines (`#` comments) applied over the stub environment of every server, worker and admin command; a fixture's own variables still win |
| `HINDSIGHT_SYSTEST_PG0` | `name:port` of the pg0 instance (default `hindsight-systest:15499`); the cross-run lock is per instance, so a run on its own instance is not disturbed by other runs (or by their servers stopping the shared instance on exit) |
| `HINDSIGHT_SYSTEST_RESULTS` | JSON `{collected, exitstatus, wall_seconds, tests: {nodeid: {status, duration, when?, message?}}}`; status ∈ passed, failed, skipped (xfail counts as skipped); `message` is a failure's crash message (≤ 2000 characters) |

Run: `scripts/harness/setup-systest.sh` once, then `scripts/harness/run-systest.sh [--runs N] [--baseline] [-- pytest args]`
(defaults to the reference venv `.venv-ref`, direct exec).
