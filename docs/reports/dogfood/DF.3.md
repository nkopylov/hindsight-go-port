# DF.3 Deploy kit `deploy/familyclaw/` (D14 hybrid)

I did not touch familyclaw: no ssh and no deploy. I made no LLM calls and no paid embedding calls, so the spend
ledger is unchanged. All tests ran on the Mac or in a local container.

## Built

- **Units** (`deploy/familyclaw/units/`):
  - **`hindsight-go.service`**:
    - Runs as `User=openclaw` on `127.0.0.1:8890` with `MemoryMax=400M`, `Restart=always` and `TimeoutStopSec=60`.
      The stop timeout covers the 20 s worker drain.
    - Ordering: `Requires=` and `After=hindsight.service`. An `ExecStartPre` waits for Python's `/health` on
      `:8889`. Python owns pg0, so a restart of Python also restarts Go.
    - Env: `EnvironmentFile=/home/openclaw/.hindsight-server/env` first, then `/home/openclaw/.hindsight-go/env`.
      Provider, model, key and flags come from the one Python file. The Go file holds only the delta
      (`env/hindsight-go.env`): port 8890, `postgresql://hindsight:hindsight@127.0.0.1:5432/hindsight`,
      `HINDSIGHT_API_WORKER_ID=familyclaw-go`, `HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true`, DB pool 2–10 and
      `GOMEMLIMIT=320MiB`.
  - **`hsfront.service`**: listens on `127.0.0.1:8888` and forwards to Go `:8890`, or to Python `:8889` when Go
      answers 501. Its JSONL log goes to journald. `Wants=hindsight-go.service`, `Restart=always`.
  - **`hindsight.service.d/hybrid-port.{conf,env}`**: the drop-in adds a second `EnvironmentFile` with only
    `HINDSIGHT_API_PORT=8889`. A plain `Environment=` line does not work, and I checked this in the systemd
    container: it loses to the port in the unit's own env file, and Python stayed on 8888.
  - **`hindsight-backup.{service,timer}`**: runs daily at 03:00 UTC (`Persistent=true`). The service runs
    `/usr/local/sbin/hindsight-backup` (`remote/backup.sh`):
    - `pg_dump -Fc` with `/home/openclaw/.pg0/installation/18.7.0/bin/pg_dump` against `127.0.0.1:5432`, user
      `hindsight`;
    - checks the dump with `pg_restore --list`, then renames it from `.part`;
    - writes to `/root/backups/hindsight/hindsight-<ts>-{daily|pre-<stamp>}.dump` and keeps the 14 newest of each
      kind.
    - The existing `…-pre-go.dump` counts as a pre-deploy dump.
- **`install.sh [--dry-run]`** runs these steps in order:
  1. A local build with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 -trimpath` of `hindsight-api` and `hsfront`. The
     build adds `SHA256SUMS` and a `VERSION` file (stamp, commit, dirty flag, build time, Go version). The stamp is
     the commit, plus `-dirty-<hash>` when `cmd/`, `internal/`, `go.mod` or `go.sum` has local changes.
  2. A read-only preflight (`remote/preflight.sh`). It checks the arch, `hindsight.service`, the env file (and that
     it has no `DATABASE_URL`, so pg0 stays Python's), the pg tools, curl and the user. It also records the current
     release.
  3. Upload of one tar of the stage to `/root/hindsight-df/<stamp>`.
  4. The pre-deploy backup.
  5. Activation (`remote/activate.sh`):
     - installs the release into `releases/<stamp>`, skipped when `sha256sum -c` already matches, then swaps the
       `current` symlink;
     - installs env, units, drop-in and backup timer, then runs `daemon-reload` and `enable`;
     - stops hsfront, then restarts Python and waits for `:8889/health`, then Go (`:8890/health`), then hsfront
       (`:8888/healthz`);
     - checks that all three units are active, that `GET /v1/version` through `:8888` answers 200, and that a recall
       on bank `family` (`"deploy health check"`, `observation,world`) answers 200 with `"side":"go"` in the hsfront
       log;
     - removes the stage and keeps 5 releases.

     If the activation fails, `install.sh` runs `remote/rollback.sh <previous release>`, which goes back to pure
     Python on `:8888`, and exits 1.
- **`rollback.sh [--dry-run]`** (`remote/rollback.sh`):
  - disables and stops hsfront and Go, removes the drop-in, runs `daemon-reload`, restarts Python and waits for
    `:8888/health`;
  - does not touch the DB: its one read-only `SELECT` counts the `processing` rows left by `familyclaw-go`, and if
    there are any it prints the `hindsight-admin decommission-worker familyclaw-go --yes` command.
- **`status.sh [--expect hybrid|python] [--hours N] [--dry-run]`**:
  - **Server state:** unit states, `MemoryCurrent`, release, backup timer, last backup and its age, and health on
    each port.
  - **Queue** (`remote/status.sql`, read-only through `FC_PGENV`): operations per status, failed operations in the
    window (also per type), due pending operations and the oldest one's age, `processing` rows per worker, and
    completed operations in the window split into `go`/`python` × type. It also shows consolidation backlog, lag
    (age of the oldest unconsolidated `world`/`experience` unit) and time since the last consolidation, per bank.
  - **hsfront log:** the window's journal is summarised locally by `hsfront-summary.jq`: requests, per side, 5xx
    per route, replays per route, Go routes and errors.
  - **Exit code:** with `--expect`, it exits 1 on a topology mismatch or on a failed operation in the window.
- **Shared code:** `lib.sh` reuses `scripts/harness/familyclaw-lib.sh`, so it uses the same `fc_ssh`, the launchd
  `IdentityAgent` and the read-only psql env. `FAMILYCLAW_HOST=docker:<name>` runs the same scripts through
  `docker exec`, which is how the container test drives them. Every remote step is `remote/common.sh` plus one
  script piped into `sh -s`, and `--dry-run` prints exactly those scripts.
- **`README.md`**: a runbook for DF.5.

## Verification

```
deploy/familyclaw/test/lint.sh
  lint: shellcheck clean                  (each remote script checked as it runs: common.sh + script)

deploy/familyclaw/test/dry-run.sh         (PATH shims for ssh/scp/docker record any call)
  PASS no remote call was made
  PASS build is linux/amd64
  PASS order: preflight < upload < backup < activate
  PASS backup runs pg_dump -Fc and pg_restore --list
  PASS restart order: Python < Go < hsfront
  PASS units change only after the backup
  PASS health: /healthz and a recall on bank family
  PASS staged files include both binaries, units and the drop-in
  PASS rollback: stop hsfront and Go before restarting Python
  PASS rollback: one psql call, read-only, a SELECT
  PASS rollback: hindsight-admin only inside the printed hint
  PASS status: read-only SQL and the hsfront journal
  dry-run: 0 failed

deploy/familyclaw/test/systemd.sh         (ubuntu:24.04 with real systemd as PID 1; prod hindsight.service and
                                           env-file shape around a stub; pg tool stubs; Go binary replaced by a stub
                                           via a test drop-in; the real hsfront built for linux/arm64)
  PASS stand-in Python serves :8888 before the deploy
  PASS install exits 0
  PASS verify: systemd-analyze verify of the installed units
  PASS drop-in moves Python to :8889 (EnvironmentFile wins over the unit's own)
  PASS Python's other settings unchanged
  PASS Go env: Python env plus the Go delta (port, DB, worker id, claim filter)
  PASS Go unit: MemoryMax 400M, runs as openclaw
  PASS hsfront: recall served by Go, reflect replayed to Python
  PASS status.sh --expect hybrid exits 0
  PASS restarting Python restarts Go (Requires=)
  PASS pre-deploy dump exists
  PASS backup timer enabled and waiting
  PASS daily backup run keeps the 14 newest daily dumps
  PASS re-install of the same build is idempotent
  PASS a failed activation exits 1 and rolls back
  PASS after the failed activation: status --expect python exits 0
  PASS install again after a rollback
  PASS rollback.sh exits 0
  PASS status --expect python exits 0; Python back on :8888
  PASS status --expect hybrid fails after the rollback
  systemd: 0 failed

deploy/familyclaw/test/rehearse.sh        (Mac, real binaries: hsfront :8888, Go :8890, Python 1.3.0 .venv-ref :8889
                                           starting its own pg0 instance, hsfakellm for chat and embeddings; env files
                                           layered as on the server)
  PASS Python listens on :8889 (hybrid-port.env layered last)
  PASS the pg0 instance started empty
  PASS Go worker id and claim filter from env/hindsight-go.env
  PASS GET /v1/version through hsfront is 200
  rehearse: retain executions by worker: go=6 python=6
  PASS a retain sent through hsfront was executed by the Go worker (12 retains sent: go=6 python=6 )
  PASS every retain completed
  PASS that retain queued a consolidation row while it ran (Go retain path)
  PASS the Python worker executed every consolidation; Go claimed none
  PASS consolidation produced observations
  PASS the Go worker claimed only ported types
  PASS recall through hsfront: 200 with results
  PASS recall was served by Go
  rehearse: reflect through hsfront answered 500
  PASS reflect fell back to Python (Go 501, replayed)
  PASS status.sql: no failed operation, nothing processing
  PASS rollback: Python alone on :8888 serves recall from the hybrid's DB
  PASS reflect through hsfront answered as Python alone does (500; hsfakellm has no reflect agent model)
  PASS rollback: no processing rows left by the Go worker
  rehearse: 0 failed

scripts/gate/phase2-mock.sh --only R01,R02,R15,R44,R52   (default-off proof; DF.3 changes no Go code)
  phase2-mock: R01-short-en-sync      pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R02-short-ru           pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R15-append-fold-x3-de  pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R44-hermes-session-ru  pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R52-async-payload      pass  python control identical; go equal
  phase2-mock: 5/5 scenarios green, 0 failed, 0 pending

go run ./tools/devcheck   -> 128 deviation rows, 42 problems, as before (none in DF-DV-31..33)
```

## Deviations

These are new rows in `docs/deviations.md`:

- **DF-DV-31:** two workers share one queue (replaces DV6-07). `batch_retain` goes to whichever worker claims it
  first, and everything else goes to Python.
- **DF-DV-32:** Go does not manage pg0; Python still starts it (replaces DV6-11 until P6.17).
- **DF-DV-33:** the hybrid's config. Python's port moves through a second env file; Go's env is the Python file plus
  a delta, with a pool of 2–10, `GOMEMLIMIT` and `MemoryMax=400M`.

The ids start at 31 so that they do not collide with DF.2 (21–22) or with rows that DF.4 might add.

## Assumptions

- **"Allowlist changes" in the Go env:** I read this as the worker claim filter (`HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY`
  plus a worker id). DF.2 did not build a route allowlist for `hsfront`, so there is nothing to set.
- **Go env as a delta file:** "derived from the Python env" is done by layering: the unit reads the Python env file,
  then the Go delta. I did not generate a copy. A key rotation in the Python file then reaches Go on its next
  restart, and the Go file holds no secrets.
- **Backups run as root:** `hindsight-backup` connects over TCP with the default pg0 credentials, which is what
  `familyclaw-lib.sh` already uses. It does not use `sudo -u openclaw`.
- **Failed install:** a failed activation always rolls back to pure Python, even on a later train deploy that had a
  healthy Go release before it. The `current` symlink returns to the previous release. Going back to the previous
  Go release means re-running `install.sh` from that commit.
- **Live smoke:** the recall during activation uses the real embeddings once per deploy, a fraction of a cent on
  prod's key. Each Go start also makes the startup LLM probe that Python makes too. The canary retain in `hs-canary`
  (G6.D3) is left to DF.5, as the brief asked only for `/healthz` and a recall.
- **Bank name:** the bank (`family`) and the worker id (`familyclaw-go`) are constants, not flags.

## Rehearsal fidelity

These are the places where the local rehearsal differs from familyclaw:

- Python runs a named pg0 instance on a free port (`pg0://df3-rehearsal:<port>`), because Homebrew Postgres holds
  5432 on the Mac. On the server it is the default instance on 5432.
- Embeddings use the `openai` provider plus a base URL (as in H-1), and chat uses `openrouter` plus a base URL. Both
  point to hsfakellm.
- `.venv-ref` is the harness reference venv, not the prod venv.
- In the systemd container, Go is a stub. The real Go binary needs pg0 with pgvector, and the rehearsal covers it
  instead.

## Open issues

- **Retain split in prod:** Go and Python both poll every 500 ms, so which worker runs a retain depends on timing.
  - Without random pauses, my first loop sent each retain right after Python finished a consolidation, and Python
    won 6 of 6. With random pauses the split was 5/7 and then 6/6.
  - Hermes traffic is not synchronised with either worker, so a roughly even split is likely. Still, Go's retain
    worker may run less often in dogfood than "Go serves retain" suggests.
  - `status.sh` reports the split as `ops_done_window_{go,python}_retain`.
- **Reflect has no positive end-to-end check:** hsfakellm has no model for the reflect agent, so Python's reflect
  answers 500 both through hsfront and alone. The rehearsal checks the fallback (Go 501 replayed, then Python) and
  that both answers are the same. A reflect that answers 200 is left for G6.D2 and DF.4.
- **hsfront memory:** hsfront has no `MemoryMax`, and it buffers bodies up to 600 MiB (DF.2).
- **Connection limit:** pg0 `max_connections` on prod is not recorded in 17. Python's pool defaults to 100 and Go's
  is now capped at 10, so in the worst case the two together can exceed 100. Traffic makes that unrealistic, but P6.0
  should read `SHOW max_connections`.
- **14-day window:** G6.D4 needs 14 days of hsfront journal. journald retention on familyclaw is unchecked. If it is
  shorter, set `SystemMaxUse` or switch hsfront to `-log <file>` with logrotate.
- **Downtime per deploy:** `:8888` is down from the Python restart until hsfront is up, usually under a minute
  because pg0 starts with Python. If `install.sh` is interrupted mid-activation, the server can be left half
  switched; run `status.sh`, then `rollback.sh` or `install.sh` again.
- **First deploy (DF.5):** run `install.sh --dry-run`, then `install.sh`, then `status.sh --expect hybrid`. The
  coordinator owns this step.
