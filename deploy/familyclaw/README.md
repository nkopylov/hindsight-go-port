# familyclaw deploy kit (D14 hybrid)

```
Hermes ─► hsfront 127.0.0.1:8888 ─► Go hindsight-api 127.0.0.1:8890 ──┐ (worker: ported types only, id familyclaw-go)
                     └─ Go answered 501 ─► Python 1.3.0 127.0.0.1:8889 ┤ (worker: everything else; starts pg0)
                                                                       └─► pg0 127.0.0.1:5432 "hindsight"
```

Everything runs from the Mac, from the repo root. `ssh familyclaw` (root) goes through the launchd agent
(`scripts/harness/familyclaw-lib.sh`).

| Command | What it does |
|---|---|
| `deploy/familyclaw/install.sh [--dry-run]` | Builds linux/amd64 into `out/deploy/<stamp>` (stamp = commit, plus `-dirty-<hash>` when `cmd/`, `internal/`, `go.mod` or `go.sum` has local changes). Then a read-only preflight and the upload to `/root/hindsight-df/<stamp>`. Then the `pg_dump -Fc` backup `/root/backups/hindsight/hindsight-<ts>-pre-<stamp>.dump`, checked with `pg_restore --list`. Then the activation: release in `~openclaw/.hindsight-go/releases/<stamp>` with `current` pointing at it, units, the Python port drop-in, and restarts Python → Go → hsfront. It checks `/healthz` and a recall on `family` that Go must serve. A failed activation runs the rollback. Running it again with the same build is idempotent. |
| `deploy/familyclaw/status.sh [--expect hybrid\|python] [--hours 24]` | Shows units, health, release, last backup and memory. Then queue and consolidation lag (`remote/status.sql`, read-only) and the hsfront log: requests per side, 5xx, replays per route. With `--expect`, it exits 1 on a mismatch or on a failed operation in the window. |
| `deploy/familyclaw/pin.sh [--dry-run] 'ROUTES'` | Sends the listed routes straight to Python, without trying Go, and restarts hsfront only. ROUTES is comma-separated `METHOD TEMPLATE`, as in the hsfront log's `method` and `route`. `''` unpins all. The list is checked with `hsfront -check` before the restart. If hsfront is not healthy within 60 s, the previous list comes back. A deploy keeps the list. |
| `deploy/familyclaw/canary.sh [--dry-run] [TRIES]` | Retains into bank `hs-canary` through hsfront until the Go worker has run one retain and one consolidation of it (up to TRIES, default 8; the two workers race for each row). An observation must exist, an `observation,world` recall of the last note must find it, and the bank is deleted. Uses the production LLM (a few calls). |
| `deploy/familyclaw/rollback.sh [--dry-run]` | Stops and disables hsfront and Go and removes the drop-in. Python then serves `:8888` again. The DB is not touched. |

On the server:

| Path | Contents |
|---|---|
| `/etc/systemd/system/hindsight-go.service` | Go unit (`User=openclaw`, `MemoryMax=400M`; `Requires=` and `After=hindsight.service`) |
| `/etc/systemd/system/hsfront.service` | hsfront unit; its log goes to journald (`journalctl -u hsfront -o cat`) |
| `/etc/systemd/system/hindsight.service.d/hybrid-port.{conf,env}` | Python on 8889; the drop-in has nothing else |
| `/home/openclaw/.hindsight-go/env` | Go's settings on top of `/home/openclaw/.hindsight-server/env`. `HINDSIGHT_GO_SERVE_MCP=false` makes Go answer 501 on `/mcp`, so hsfront sends MCP to Python (P5-DV-20) |
| `/home/openclaw/.hindsight-go/worker.env` | Optional, not installed by deploys and kept by them: `HINDSIGHT_GO_WORKER_SKIP_TYPES` (see the consolidation switch below) |
| `/home/openclaw/.hindsight-go/hsfront.env` | `HSFRONT_PYTHON_ROUTES`: routes pinned to Python. The first deploy installs it empty, and later deploys leave it alone. `pin.sh` changes it. |
| `/etc/tmpfiles.d/hindsight-flashrank.conf` | Keeps `/tmp/ms-marco-MiniLM-L-12-v2` out of the 30-day `/tmp` cleaning. Python does not start when that directory exists without its model |
| `hindsight-backup.{service,timer}`, `/usr/local/sbin/hindsight-backup` | Daily at 03:00 UTC: `pg_dump -Fc` into `/root/backups/hindsight`, keeps 14 of each kind |

Tests (local, no server, no keys):

```
deploy/familyclaw/test/lint.sh        # shellcheck, remote scripts with common.sh
deploy/familyclaw/test/dry-run.sh     # no remote call; order of steps and restarts
deploy/familyclaw/test/systemd.sh     # real systemd in a container: install, status, failed-install rollback, rollback
deploy/familyclaw/test/rehearse.sh    # real binaries on the Mac: hsfront + Go + Python/pg0 + hsfakellm
deploy/familyclaw/test/handover.sh --dump FILE --old-bin DIR   # P6.2: the consolidation switch on a copy of the bank
```

To roll back one route without rolling back Go (for example, Go's recall has a bug):

```
deploy/familyclaw/pin.sh 'POST /v1/default/banks/{bank_id}/memories/recall'   # pin: Python serves recall
deploy/familyclaw/pin.sh ''                                                    # unpin: back to Go first
```

Pinned requests are logged with `"side":"python","reason":"pinned"`. `status.sh` shows the list as
`hsfront_pinned_to_python` and the requests per route as `pinned`.

Operating rules (plan phase 6 §0.7):
- Change bank config through Python, or restart both servers afterwards; Python caches bank config until its TTL
  expires (D-R2).
- Go's leftover `processing` rows after a crash: `rollback.sh` prints the `hindsight-admin decommission-worker
  familyclaw-go` command.
- Restore: stop all three, `pg_restore --clean` from `/root/backups/hindsight`, then start Python.

## Consolidation switch (P6.2)

The release that adds `consolidation` to `worker.PortedOnly()` makes the Go worker claim consolidation next to
Python's worker; Python keeps claiming it too. The switch was rehearsed on a copy of the family bank
(`docs/reports/phase-6/P6.2.md`, `test/handover.sh`).

Pre-checks; all must hold before `install.sh`:

1. `deploy/familyclaw/status.sh --expect hybrid` exits 0 and prints `go_worker_skip_types none`.
2. Its queue section has no `ops_processing_oldest_s_consolidation` above 600. On this bank a consolidation takes
   seconds, so one running for more than 10 min is stuck; find out why before restarting. It also shows
   `ops_failed_window 0`.
3. `mental_models_refresh_after_consolidation 0`, only for a release without P5.19b, whose consolidation queues no
   mental-model refreshes: if it is not 0, deploy, then pin consolidation to Python (below) right away. From P5.19b
   on any count is fine; Go queues the refreshes and Python's worker runs them.
4. `last_backup` is less than 24 h old. `install.sh` also takes its own dump before the activation.
5. No bank `hs-canary` is left from an earlier canary; `canary.sh` refuses to start otherwise. The copy of
   2026-12-11 had one (3 memory units). Delete it through the front:
   `ssh familyclaw "curl -s -X DELETE http://127.0.0.1:8888/v1/default/banks/hs-canary"`.

Deploy and post-checks:

```
deploy/familyclaw/install.sh                       # the activation restarts Python -> Go -> hsfront
deploy/familyclaw/status.sh --expect hybrid        # exit 0
deploy/familyclaw/canary.sh                        # hs-canary: Go retain, Go consolidation, observation, recall; bank deleted
deploy/familyclaw/status.sh --expect hybrid --hours 1
```

- The Go journal says `Worker claims only operation types retain, graph_maintenance, consolidation`
  (`ssh familyclaw "journalctl -u hindsight-go -o cat | grep 'Worker claims' | tail -n 1"`).
- `status.sh --hours 1` shows `ops_done_window_go_consolidation` (the canary's at least), `ops_failed_window 0`, and
  no `ops_processing_oldest_s_*` above a few minutes.
- A consolidation Python was running when it restarted is handed back to `pending` by Python's shutdown drain
  (20 s). It then runs once more, on either worker, and ends `completed` with `retry_count` 1.

Pin consolidation back to Python without a rollback (routes stay on Go, only Go restarts):

```
ssh familyclaw "printf 'HINDSIGHT_GO_WORKER_SKIP_TYPES=consolidation\n' >/home/openclaw/.hindsight-go/worker.env &&
  chown openclaw:openclaw /home/openclaw/.hindsight-go/worker.env && systemctl restart hindsight-go.service"
ssh familyclaw "rm -f /home/openclaw/.hindsight-go/worker.env && systemctl restart hindsight-go.service"   # unpin
```

`HINDSIGHT_GO_WORKER_SKIP_TYPES` is a comma-separated list of operation types, empty by default, that the Go worker
leaves out of its claim. It needs `HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true`, and Go refuses to start with a type
its claim does not have. The unit reads `worker.env` if it exists, and deploys keep the file. `status.sh` shows it as
`go_worker_skip_types`. The Go journal then says `Worker claims only operation types retain, graph_maintenance`. A
consolidation Go was running when it restarted is finished in Go's shutdown drain or handed back, and Python runs
everything queued after that.

Full rollback: `deploy/familyclaw/rollback.sh`. Python serves `:8888` alone, Go and hsfront are stopped, and the DB is
not touched. If Go left rows `processing`, it prints the `decommission-worker familyclaw-go` command. Python then
runs every type, consolidation included.
