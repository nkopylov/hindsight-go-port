# DF4.2: Go serves MCP on prod

Status: **done**. The next deploy sends `/mcp` to Go. Python keeps serving it only if
`HINDSIGHT_GO_SERVE_MCP=false` is set again.

Commit: `827e3e75`.

## What changed

- **`deploy/familyclaw/env/hindsight-go.env`** no longer has `HINDSIGHT_GO_SERVE_MCP=false`. Go's default
  (`HINDSIGHT_API_MCP_ENABLED` true, stateful, no token) matches prod Python (17 §2).
- **The deploy checks now assert which side served MCP.** `remote/common.sh` has two new helpers:
  - `mcp_expected_side` gives `python` when Go's env files (the Python env, `~/.hindsight-go/env`, `worker.env`; the
    last assignment wins, as in the unit) set the flag to false or 0. Otherwise it gives `go`.
  - `mcp_side SINCE` reads the side of the last `/mcp/family/` line in the hsfront journal since that second. It
    retries for up to 10 s.
- **`activate.sh`** fails the activation, and so rolls back, when the side differs. Its last line now says
  `MCP 200 served by <side>`.
- **`status.sh`** prints `front_mcp_side_8888`, which is a failure under `--expect hybrid` when it differs.
- **The way back is one line** (README, section "MCP"): append the flag to `~/.hindsight-go/env` and restart Go. That
  holds until the next deploy, which installs the env file again. To keep MCP on Python across deploys, put the line
  back into `env/hindsight-go.env`.
- **`scripts/p5/mcp-e2e.sh --front`** now runs the deployed topology: hsfront in front, and Go must answer every
  `/mcp` request (side `go`, no `go_status`). `--front-python` is the old check, with the flag off and every
  request a Go 501 that Python answered.
- **The deploy tests:**
  - `test/container/stub.py`: the Go stand-in answers `/mcp` 200 unless the flag is false.
  - `test/systemd.sh`:
    - after the install, MCP is served by Go, in the activation and in status;
    - with the flag appended but Go not yet restarted, status fails with `front_mcp_side_8888 go (want python)`;
    - after the Go restart, Python serves MCP after a Go 501, and status is green;
    - the next install drops the flag, and Go serves MCP again.
  - `test/rehearse.sh`: with the real binaries and the real env file, it runs initialize, `notifications/initialized`
    and `tools/list` on `/mcp/` through hsfront. All three must be Go's, with 39 tools.
  - `test/dry-run.sh`: the activation calls `mcp_side`, and the staged env file has no flag.

## Checks

Bundles in `out/evidence/DF4.2/`. All are on `827e3e75`, run in a clean `git clone --shared` of the commit under
`/private/tmp`. `reference` was a shared clone at its pinned commit. `.venv-ref`, `.ref-v1.3.0`,
`harness/systest/.venv` and `runs/cache` were linked in. No tracked change at start or end, and HEAD did not move.

| Check | Result | Bundle |
|---|---|---|
| `heavy.sh -- scripts/p5/mcpdiff.sh` | `/mcp/`: 330 calls, `/mcp/<bank>/`: 301 calls; 0 differences, 0 coverage gaps, 0 pending | `827e3e75…-20261215T003516Z-80cc736d` |
| `heavy.sh -- scripts/p5/mcp-e2e.sh` | 4/4 on Python, 4/4 on Go | `…T003644Z-b3d700c7` |
| `heavy.sh -- scripts/p5/mcp-e2e.sh --front` | 4/4 through hsfront; 154 `/mcp` requests, all served by Go | `…T003904Z-63c2e38a` |
| `heavy.sh -- scripts/p5/mcp-e2e.sh --front-python` | 4/4; 129 `/mcp` requests, all a Go 501 that Python answered | `…T003931Z-65e49a4d` |
| `deploy/familyclaw/test/lint.sh` | shellcheck clean | `…T003948Z-3e2bf06d` |
| `deploy/familyclaw/test/dry-run.sh` | 0 failed | `…T003950Z-2b8a7e9b` |
| `heavy.sh -- deploy/familyclaw/test/systemd.sh` | 0 failed, all four MCP checks pass | `…T004250Z-2a9c5c4a` |
| `heavy.sh -- deploy/familyclaw/test/rehearse.sh` | 0 failed; MCP through hsfront served by Go with 39 tools | `…T004106Z-9f15b10b` |
| `heavy.sh -- go test -p 3 ./internal/mcp/... ./internal/httpapi/handlers/ ./cmd/hsfront/` | ok | `…T004142Z-9511970b` |

**Failing bundle:** `…T003955Z-2a9c5c4a`, the first `systemd.sh` run. One check failed:
`invariants: a check without a report still leaves an alert`. That check is P6.9's, and the four MCP checks passed in
the same run. It is not a DF4.2 defect, but a likely race in P6.9's test.

- **Likely cause:** `inv_run` waits only while `hindsight-invariants-alert.service` is `activating`. Right after
  `systemctl start` fails, the `OnFailure=` job can still be queued with the unit `inactive`. The loop then exits
  before the alert is written, and the check reads the previous alert, which has exit status 1, not 127.
- **What I did:** the rerun on the same commit passed. I did not change P6.9's test. Its owner should wait for the
  alert file's mtime or `ActiveExitTimestamp` instead.

The 129 against 154 requests count the clients' HTTP requests: the e2e client sends more GET and DELETE session
requests to Go's server than to Python's. Both runs pass the same 4 tests, and mcpdiff compares the payloads.

## Effect on prod (for the coordinator's deploy)

- **After `install.sh`, MCP clients get 39 tools on `/mcp/` and 36 on `/mcp/<bank>/`, instead of 49 and 36.** The 10
  knowledge-bank tools are gone (H-11, D9). Nobody has used MCP on prod since 2026-11-26.
- **The activation fails, and rolls back to pure Python, if Go does not serve the MCP initialize.** After it,
  `status.sh --expect hybrid` must show `front_mcp_side_8888 go`.
- **No new task type.** Go's MCP has no file or knowledge-bank tool, so it queues none of the task types that only
  Python's worker runs (README, "Refresh and delivery switch").

## Deviations

None new. H-11 already covers the hidden knowledge-bank tools.

The "Accepted" cell of row P5-DV-20 still says that prod MCP goes to Python. `docs/deviations.md` is append-only for
me, so I left it; the coordinator may want to update it.

## Open issues

- **`cmd/hsstress/handover8.go` still sets `HINDSIGHT_GO_SERVE_MCP=false`** for its Go members. That is DF4.1's
  harness, and it does not test MCP, so I left it.
- The P6.9 race in `systemd.sh` described above.

## Size

About 100 changed lines:

- `remote/`: about 30;
- deploy tests and the stub: about 30;
- `mcp-e2e.sh`: 24;
- README: 29.

No Go code changed.

## LLM sources

The scripted stub (mcpdiff, e2e) and hsfakellm (rehearse) only. No paid call.
