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
| `deploy/familyclaw/rollback.sh [--dry-run]` | Stops and disables hsfront and Go and removes the drop-in. Python then serves `:8888` again. The DB is not touched. |

On the server:

| Path | Contents |
|---|---|
| `/etc/systemd/system/hindsight-go.service` | Go unit (`User=openclaw`, `MemoryMax=400M`; `Requires=` and `After=hindsight.service`) |
| `/etc/systemd/system/hsfront.service` | hsfront unit; its log goes to journald (`journalctl -u hsfront -o cat`) |
| `/etc/systemd/system/hindsight.service.d/hybrid-port.{conf,env}` | Python on 8889; the drop-in has nothing else |
| `/home/openclaw/.hindsight-go/env` | Go's settings on top of `/home/openclaw/.hindsight-server/env` |
| `/home/openclaw/.hindsight-go/hsfront.env` | `HSFRONT_PYTHON_ROUTES`: routes pinned to Python. The first deploy installs it empty, and later deploys leave it alone. `pin.sh` changes it. |
| `hindsight-backup.{service,timer}`, `/usr/local/sbin/hindsight-backup` | Daily at 03:00 UTC: `pg_dump -Fc` into `/root/backups/hindsight`, keeps 14 of each kind |

Tests (local, no server, no keys):

```
deploy/familyclaw/test/lint.sh        # shellcheck, remote scripts with common.sh
deploy/familyclaw/test/dry-run.sh     # no remote call; order of steps and restarts
deploy/familyclaw/test/systemd.sh     # real systemd in a container: install, status, failed-install rollback, rollback
deploy/familyclaw/test/rehearse.sh    # real binaries on the Mac: hsfront + Go + Python/pg0 + hsfakellm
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
