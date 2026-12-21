# familyclaw deploy kit (D14 hybrid)

```
Hermes ─► hsfront 127.0.0.1:8888 ─► Go hindsight-api 127.0.0.1:8890 ──┐ (worker: every type it runs, id familyclaw-go)
                     └─ Go answered 501 ─► Python 1.3.0 127.0.0.1:8889 ┤ (worker: every type; starts pg0)
                                                                       └─► pg0 127.0.0.1:5432 "hindsight"
```

Everything runs from the Mac, from the repo root. `ssh familyclaw` (root) goes through the launchd agent
(`scripts/harness/familyclaw-lib.sh`).

| Command | What it does |
|---|---|
| `deploy/familyclaw/install.sh [--dry-run] [--release vX.Y.Z]` | Builds linux/amd64 into `out/deploy/<stamp>` (stamp = commit, plus `-dirty-<hash>` when `cmd/`, `internal/`, `go.mod` or `go.sum` has local changes). Then a read-only preflight (among other things, no `.env` in `~openclaw/.hindsight-go` or above) and the upload to `/root/hindsight-df/<stamp>`. Then the `pg_dump -Fc` backup `/root/backups/hindsight/hindsight-<ts>-pre-<stamp>.dump`, checked with `pg_restore --list`. Then the activation: release in `~openclaw/.hindsight-go/releases/<stamp>` with `current` pointing at it, units, the Python port drop-in, and restarts Python → Go → hsfront. It checks `/healthz`, a recall on `family` that Go must serve, and an MCP initialize that the expected side must serve (see "MCP"). A failed activation runs the rollback; in go-only it restores that pre-deploy dump with the previous release (`restore.sh --release`), because the new release may have migrated the schema. `--release` installs the binaries of a GitHub release (checksums verified); `DF_RELEASE_BASE` replaces the download URL (`file:///dir` for a candidate). Running it again with the same build is idempotent. |
| `deploy/familyclaw/status.sh [--expect hybrid\|go-only\|python] [--hours 24]` | Shows units, health, release, the schema's `alembic_version`, last backup and memory, and which side served an MCP initialize through hsfront (`front_mcp_side_8888`). Then queue and consolidation lag (`remote/status.sql`, read-only) and the hsfront log: requests per side, 5xx, replays per route. With `--expect`, it exits 1 on a mismatch or on a failed operation in the window. |
| `deploy/familyclaw/pin.sh [--dry-run] 'ROUTES'` | Sends the listed routes straight to Python, without trying Go, and restarts hsfront only. ROUTES is comma-separated `METHOD TEMPLATE`, as in the hsfront log's `method` and `route`. `''` unpins all. The list is checked with `hsfront -check` before the restart. If hsfront is not healthy within 60 s, the previous list comes back. A deploy keeps the list. |
| `deploy/familyclaw/canary.sh [--dry-run] [TRIES]` | Retains into bank `hs-canary` through hsfront until the Go worker has run one retain and one consolidation of it (up to TRIES, default 8; the two workers race for each row). An observation must exist and an `observation,world` recall of the last note must find it. Then it creates a mental model about the note and refreshes it until the Go worker has run one refresh that wrote content (up to TRIES again). The bank is deleted at the end. Uses the production LLM (a few calls, about five more per refresh). |
| `deploy/familyclaw/rollback.sh [--dry-run]` | Stops and disables hsfront and Go and removes the drop-in and the topology marker. Python then serves `:8888` again (from go-only too). The DB is not touched. Refuses with nothing changed when the venv or `hindsight.service` is gone (prod since P6.17) or the schema is not at the 1.3.0 head `kbtok1a2b3c4`; `rollback-to-hybrid.sh` does the same. |
| `deploy/familyclaw/cutover.sh [--dry-run] [--window-days N] [--queries FILE]` | hybrid → go-only (below). |
| `deploy/familyclaw/rollback-to-hybrid.sh [--dry-run]` | go-only → hybrid (below). |
| `deploy/familyclaw/restore.sh [--dry-run] --yes [--release R] DUMP\|latest` | Restores a dump of `/root/backups/hindsight` into an empty pg0 instance, in either topology (below). `--release R` (go-only) points `current` at `releases/R` before Go starts: the way back after a migration (see "Release upgrade with a migration"). |

On the server:

| Path | Contents |
|---|---|
| `/etc/systemd/system/hindsight-go.service` | Go unit (`User=openclaw`, `MemoryMax=400M`; `Requires=` and `After=hindsight.service`) |
| `/etc/systemd/system/hsfront.service` | hsfront unit; its log goes to journald (`journalctl -u hsfront -o cat`) |
| `/etc/systemd/system/hindsight.service.d/hybrid-port.{conf,env}` | Python on 8889; the drop-in has nothing else |
| `/home/openclaw/.hindsight-go/env` | Go's settings on top of `/home/openclaw/.hindsight-server/env`. Deploys install it again. See "MCP" below for `HINDSIGHT_GO_SERVE_MCP` |
| `/home/openclaw/.hindsight-go/worker.env` | Optional, not installed by deploys and kept by them: `HINDSIGHT_GO_WORKER_SKIP_TYPES` (see the consolidation switch below) |
| `/home/openclaw/.hindsight-go/hsfront.env` | `HSFRONT_PYTHON_ROUTES`: routes pinned to Python. The first deploy installs it empty, and later deploys leave it alone. `pin.sh` changes it. |
| `/etc/tmpfiles.d/hindsight-flashrank.conf` | Keeps `/tmp/ms-marco-MiniLM-L-12-v2` out of the 30-day `/tmp` cleaning. Python does not start when that directory exists without its model |
| `hindsight-backup.{service,timer}`, `/usr/local/sbin/hindsight-backup` | Daily at 03:00 UTC: `pg_dump -Fc` into `/root/backups/hindsight`, keeps 14 of each kind |
| `hindsight-invariants{,-alert}.service`, `hindsight-invariants.timer`, `/usr/local/sbin/{hindsight-invariants,hsinvariants}` | Daily at 03:30 UTC, after the backup: the read-only invariants check (below) as `openclaw` |
| `/var/lib/hindsight-invariants/{results,alerts}/`, `last.json` | Its reports and alerts (files only, 60 of each kept) |

Tests (local, no server, no keys):

```
deploy/familyclaw/test/lint.sh        # shellcheck, remote scripts with common.sh
deploy/familyclaw/test/dry-run.sh     # no remote call; order of steps and restarts
deploy/familyclaw/test/systemd.sh     # real systemd in a container: install, status, failed-install rollback, rollback
deploy/familyclaw/test/rehearse.sh    # real binaries on the Mac: hsfront + Go + Python/pg0 + hsfakellm
deploy/familyclaw/test/handover.sh --dump FILE --old-bin DIR   # P6.2: the consolidation switch on a copy of the bank
deploy/familyclaw/test/invariants-copy.sh --fetch               # P6.9: the nightly check on a fresh read-only family copy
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
- Restore: `deploy/familyclaw/restore.sh --yes DUMP` (see "Go-only topology").

## Nightly invariants (P6.9)

`hindsight-invariants.timer` runs `hsinvariants` (`cmd/hsinvariants`, a static binary with the SQL of
`harness/sql/invariants` embedded; `hsrun invariants --prod` is the same check) at 03:30 UTC. It opens a read-only
session (`default_transaction_read_only=on`) and checks every invariant in one `REPEATABLE READ READ ONLY`
snapshot. The set and its differences from the harness run are in `docs/deviations.md` H-64. Invariants that only
hold on an idle queue run only when the snapshot shows no `processing` row and no due `pending` row with a payload;
otherwise they are `skipped_not_quiescent`. The rule "one semantic self-link per fact" (FC-1) is reported only
(`info`); the gate is "at most one" (`links_semantic_self_max_one`).

- Report: `/var/lib/hindsight-invariants/results/<time>-prod.json` (`ok`, `summary`, `quiescent`, per invariant
  `rows` and up to 5 sample rows of ids); `last.json` links the newest one.
- Exit 1 when a gate invariant has rows, 2 when the check could not run (Postgres down for 2 min, an SQL error). Either
  fails the unit, and `OnFailure=` writes `/var/lib/hindsight-invariants/alerts/<date>-prod.json`: the service result,
  the exit status and the report (`null` when there is none). Nothing else is sent.
- `status.sh` prints `last_invariants` (summary and age) and `invariants_alerts`. A failed unit or a report with
  `"ok": false` is `last_invariants FAILED: …` and, with `--expect`, a failure of the status.
- Run it now (for example after a deploy, G6.D3): `ssh familyclaw "systemctl start hindsight-invariants.service"`, then
  `status.sh`. A green run clears the `FAILED` state; the alert files stay.
- Known rows that are the original's own state (D12), not a Go defect: a completed batch parent that keeps the
  error of a retried child (`queue_i6_completed_clean`, FC5-3), and an observation citing a deleted fact
  (`obs_sources_exist`, FC4-23). Two `processing` rows of one key or bank (`queue_i3`/`queue_i4`) are the claim race
  FC4-18.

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

- The Go journal says `Worker claims only operation types retain, graph_maintenance, consolidation` (since DF4.1 also
  `refresh_mental_model, webhook_delivery`)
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
`go_worker_skip_types`. The Go journal then names the claim without `consolidation`. A
consolidation Go was running when it restarted is finished in Go's shutdown drain or handed back, and Python runs
everything queued after that.

Full rollback: `deploy/familyclaw/rollback.sh`. Python serves `:8888` alone, Go and hsfront are stopped, and the DB is
not touched. If Go left rows `processing`, it prints the `decommission-worker familyclaw-go` command. Python then
runs every type, consolidation included.

## Refresh and delivery switch (DF4.1)

The release that adds `refresh_mental_model` and `webhook_delivery` to `worker.PortedOnly()` makes the Go worker claim
them next to Python's worker. `hsstress handover8` checks both directions, with `kill -9` in the middle
(`docs/reports/dogfood/DF4.1.md`). The steps are those of the consolidation switch:

1. Pre-checks 1, 2, 4 and 5 above. `status.sh` must also show no `ops_processing_oldest_s_refresh_mental_model` above
   600 and no old `ops_processing_oldest_s_webhook_delivery`.
2. `install.sh`, then `status.sh --expect hybrid`, `canary.sh` (its `canary_refreshes` line must have `go 1` or more)
   and `status.sh --expect hybrid --hours 1`, which shows `ops_done_window_go_refresh_mental_model`.
3. The Go journal says `Worker claims only operation types retain, graph_maintenance, consolidation,
   refresh_mental_model, webhook_delivery`.

The canary sends no webhook: production has none. A worker killed during a delivery leaves the row to its own next
start, which sends it again under the same `X-Hindsight-Delivery-Id`, as Python does.

Pin both back to Python: the `worker.env` command above with
`HINDSIGHT_GO_WORKER_SKIP_TYPES=refresh_mental_model,webhook_delivery`.

Task types that only Python's worker runs: `file_convert_retain` and the retain it queues (`_file_metadata` in the
payload), `import_documents`, `export_documents`, `export_bank`, `import_bank`, `clone_bank`,
`vector_index_maintenance`, `knowledge_ingest`. No request to `:8888` queues one with the production env, as long as:

- no route of theirs is pinned to Python (`pin.sh`): file retain, document transfer, bank transfer, clone, knowledge
  banks. Go answers these 404; Python would queue the task;
- `HINDSIGHT_API_KB_INGEST_STRATEGIES` stays unset. Go's MCP has no knowledge-bank tools, but with
  `HINDSIGHT_GO_SERVE_MCP=false` Python serves MCP, and its `ingest_knowledge_text` queues a
  `knowledge_ingest` only for a file that an ingestion strategy splits;
- `HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS` stays unset.

Python's own port `:8889` (loopback) still accepts all of them. Before Python is removed, this read-only query must
return no row:

```
SELECT operation_type, status, count(*) FROM async_operations
WHERE operation_type NOT IN ('retain', 'batch_retain', 'graph_maintenance', 'consolidation', 'refresh_mental_model', 'webhook_delivery')
   OR task_payload ? '_file_metadata' GROUP BY 1, 2;
```

## MCP (DF4.2)

Since DF4.2 Go serves `/mcp` (39 memory tools on `/mcp/`, 36 on `/mcp/<bank>/`). Python 1.3.0 lists 10 more, the
knowledge-bank tools, because `HINDSIGHT_API_ENABLE_KB` defaults to true there; Go hides them (H-11, D9).

`activate.sh` and `status.sh` send an MCP initialize to `/mcp/family/` through hsfront and read the side that served
it from the hsfront journal. The expected side is `python` when Go's env files set `HINDSIGHT_GO_SERVE_MCP=false` (or
`0`), else `go`. `status.sh` prints it as `front_mcp_side_8888`; with `--expect hybrid` a mismatch fails, and so
does the activation.

Way back to Python, one line, until the next deploy (Go then answers 501 on `/mcp`, and hsfront replays to Python):

```
ssh familyclaw "echo HINDSIGHT_GO_SERVE_MCP=false >>/home/openclaw/.hindsight-go/env && systemctl restart hindsight-go.service"
```

A deploy installs `env/hindsight-go.env` again and drops the line. To keep MCP on Python across deploys, add
`HINDSIGHT_GO_SERVE_MCP=false` to `deploy/familyclaw/env/hindsight-go.env`. Then `status.sh --expect hybrid` shows
`front_mcp_side_8888 python`.

## Go-only topology (P6.17a)

```
Hermes ─► Go hindsight-api 127.0.0.1:8888 (worker: every type it runs, id familyclaw-go; starts and stops pg0)
                     └─► pg0 127.0.0.1:5432 "hindsight" (postmaster in hindsight-go.service's cgroup)
Python 1.3.0 (venv, hindsight.service, its env file) and hsfront: on disk, stopped and disabled
```

The marker `/home/openclaw/.hindsight-go/topology` holds `go-only`; without it the topology is the hybrid. Every
activation keeps the units and env files of both topologies in `/root/hindsight-df/kit`, and `install.sh` deploys
in the topology the marker names (in go-only: only Go restarts, and Postgres with it). `rollback.sh` (to pure
Python) works from both and removes the marker, as long as Python is still on disk.

| File | Hybrid | go-only |
|---|---|---|
| `/etc/systemd/system/hindsight-go.service` | `units/hindsight-go.service`: `Requires=`/`After=hindsight.service`, `:8890`, `MemoryMax=400M` | `units/go-only/hindsight-go.service`: `Conflicts=hindsight.service`, no Python edge, `MemoryHigh=1000M`, `MemoryMax=1200M` (Postgres counts too), `TimeoutStopSec=90` |
| `/home/openclaw/.hindsight-go/env` | `env/hindsight-go.env`: `DATABASE_URL` to 5432, port 8890 | `env/go-only.env`: no `DATABASE_URL` (so `pg0`, as Python), port 8888, `PG0_EXECUTABLE=/home/openclaw/.hindsight-go/bin/pg0` |
| `/home/openclaw/.hindsight-go/bin/pg0` | — | copy of the venv's pg0 0.18.1, made by `cutover.sh` |
| `hindsight.service`, `hsfront.service` | enabled, active | disabled, inactive; the Python port drop-in stays |

Go starts pg0 with the CLI calls Python made (same instance, port 5432 from `instance.json`, same postmaster
command line) and stops it at shutdown. A Go killed with SIGKILL takes the postmaster down with its cgroup, and the
restart starts it again. A postmaster that dies under Go is seen within 2 s: Go shuts down, exits 4, and its restart
starts pg0 with crash recovery (DF-DV-38).

A `.env` in the service's working directory or above it would override the units' env files, since Go reads one as
Python does. The preflight of a deploy and the cutover pre-checks stop on it. One that appears later takes effect at
the next restart, with a warning in the journal that names the file and its variables.

### Cutover

```
deploy/familyclaw/install.sh                       # the release with P6.17a (keeps the kit on the server)
deploy/familyclaw/status.sh --expect hybrid
deploy/familyclaw/cutover.sh                       # pre-checks, then the switch; exit 0 = go-only
deploy/familyclaw/status.sh --expect go-only
deploy/familyclaw/canary.sh                        # Go alone runs retain, consolidation, refresh
```

Pre-checks (`remote/cutover-pre.sh`, read-only; any failure stops here with nothing changed): the hybrid healthy
and pg0 in `hindsight.service`; the kit of the current release; no `.env` in `~openclaw/.hindsight-go` or above; `check-config` of
Python's env plus `go-only.env`;
no pinned route, no skipped task type, MCP on Go; the hsfront log covers 14 days (`--window-days`) and holds no
request served by Python; no `pending` or `processing` operation and none of a type only Python runs; a backup less
than 25 h old; 1 GB free.

The switch (`remote/cutover.sh`, a transient unit `hindsight-df-cutover-<time>` with its log in
`/root/hindsight-df/run/`, so a dropped ssh does not stop it half-way): recall snapshot of the query file through
hsfront, invariants check, `pg_dump` `pre-cutover-<time>`, the pg0 copy, hsfront stops (Hermes gets connection
refused from here), the queue drains, Go and Python stop (Python stops pg0), go-only unit and env, Python and hsfront
disabled, Go starts. Checks: Python and hsfront inactive, the `:8888` listener is Go's main process, the only
postmaster is in `hindsight-go.service`, Go's journal shows it starting pg0, `/v1/version` and an MCP initialize 200,
the recall snapshot again (no failed or newly empty answer; same/differ counts are printed), invariants not worse.
Any failed check after the first stop runs `to_hybrid` and exits 1; exit 3 means that return failed too. The
snapshots stay in `/root/hindsight-df/cutover-<time>/` (private).

### Back to the hybrid

`deploy/familyclaw/rollback-to-hybrid.sh`: Go stops (and pg0 with it), the hybrid unit and env come back from the kit,
Python starts pg0 on `:8889`, Go starts on `:8890`, hsfront on `:8888`; then `/v1/version`, MCP and a recall served by
Go through hsfront. `install.sh` does the same with the previous release when an activation in go-only fails.

### Backup and restore

`hindsight-backup.timer` and `hindsight-invariants.timer` are the same in both topologies (they now also order after
`hindsight-go.service`). `deploy/familyclaw/restore.sh --yes DUMP` (a file name in `/root/backups/hindsight`, or
`latest`): the owner of pg0 stops it (go-only: Go; hybrid: hsfront, Go, Python), `instances/hindsight` moves to
`instances/hindsight.pre-restore-<time>`, the pg0 CLI creates the instance anew on 5432, `pg_restore` loads the dump,
the CLI stops it, the services start and the owner starts pg0. A failure before the services start brings the old
instance back. Delete the old directory by hand once the restore is confirmed.

## Release upgrade with a migration (v0.3.0)

v0.3.0 (Hindsight API 1.3.3) migrates the schema from `kbtok1a2b3c4` to `987888d4c7fa` when Go starts (8 revisions,
one transaction; 12 ms on the family copy). v0.2.1 and Python 1.3.0 refuse the new head, so the way back is the
pre-deploy dump plus v0.2.1 (plan D-3). Rehearsed on a family copy: `test/drill.sh --dump FILE --upgrade`,
`docs/reports/catchup/upgrade-drill.md` (downtime 1.0 s for the upgrade, 4.1 s for the rollback). Run every command
from a checkout that has this section: the kit's scripts are sent from the Mac, and older kits fail on a server
without Python.

Pre-checks (all read-only):

1. `deploy/familyclaw/status.sh --expect go-only` exits 0 and shows `release v0.2.1`, `alembic_version
   kbtok1a2b3c4`, `ops_failed_window 0`, no `ops_processing_oldest_s_*` line, `last_invariants` with 37 pass and a
   `last_backup` under 24 h.
2. No bank `hs-canary` is left (`canary.sh` refuses otherwise).
3. The GitHub release v0.3.0 has `hindsight-go-port_0.3.0_linux_amd64.tar.gz` and `checksums.txt`.

Deploy and checks:

```
deploy/familyclaw/install.sh --release v0.3.0
# prints: backup /root/backups/hindsight/hindsight-<ts>-pre-v0.3.0.dump (...), pg_restore --list ok  <- the rollback dump
ssh familyclaw "journalctl -u hindsight-go.service -o cat --since '15 min ago' | grep -E 'Running upgrade|Schema startup'"
#   8 lines "Running upgrade kbtok1a2b3c4 -> b7e4c1a9d2f6 ..." up to "-> 987888d4c7fa", then "Schema startup: [upgrade]"
deploy/familyclaw/status.sh --expect go-only       # exit 0, release v0.3.0, alembic_version 987888d4c7fa
deploy/familyclaw/canary.sh                        # Go retain, consolidation, refresh; bank deleted
ssh familyclaw "systemctl start hindsight-invariants.service" && deploy/familyclaw/status.sh --expect go-only
```

- `install.sh` exits 1 when the activation fails. It has then restored the pre-deploy dump with v0.2.1 already:
  `status.sh --expect go-only` shows `release v0.2.1` and `alembic_version kbtok1a2b3c4`. The log names the cause.
- Recall answers may change for queries with a date in them: 1.3.3 finds dates with `text2date` (D-1). The drill
  saw 20 of 133 answers change, none fail or come back empty.
- Three new tables, empty until Hermes uses sessions: `sessions`, `session_turns`, `session_moments`.

Rollback (D-3), at any time after the upgrade, with the dump `install.sh` printed:

```
deploy/familyclaw/restore.sh --yes --release v0.2.1 hindsight-<ts>-pre-v0.3.0.dump
deploy/familyclaw/status.sh --expect go-only       # exit 0, release v0.2.1, alembic_version kbtok1a2b3c4
```

- Everything written after the pre-deploy dump is lost. Decide within the first days, while that is little; later
  fix forward with v0.3.x.
- `backup.sh` keeps the 14 newest `pre-*` dumps; copy the v0.3.0 one aside if more deploys follow before the
  decision.
- The old instance stays at `/home/openclaw/.pg0/instances/hindsight.pre-restore-<time>`; delete it once the
  rollback is confirmed.

Do not:

- `install.sh --release v0.2.1` on the migrated schema. v0.2.1 refuses to start (`... is at alembic revision
  987888d4c7fa, which hindsight-api 1.3.0 does not know ...; refusing to start`) and restarts every 5 s without
  changing the database. After 300 s the activation fails, and `install.sh` restores its own pre-deploy dump, which
  is at the new head, with v0.3.0 again.
- `rollback.sh` or `rollback-to-hybrid.sh`: Python is gone, and both refuse with nothing changed.
