# Upgrade drill: familyclaw go-only v0.2.1 → v0.3.0 → back (catch-up stage 3)

This drill rehearses the v0.3.0 rollout of plan stage 4 on a fresh family copy, and its rollback (D-3). It uses
`deploy/familyclaw/test/drill.sh --dump FILE --upgrade` (steps in `test/drill/upgrade.sh`). familyclaw was only
read: one read-only `pg_dump -Fc` (the command of `scripts/gate/familyclaw-copy.sh --fetch`) and one read-only
`status.sh --expect go-only`. No LLM call was made: `hsfakellm` served chat and embeddings, and OpenRouter cost $0.
The runbook is in `deploy/familyclaw/README.md`, "Release upgrade with a migration (v0.3.0)".

## Environment

- **Container:** the P6.17a drill container: Ubuntu 24.04, real systemd, user `openclaw`, a prober on `:8888`
  every 200 ms.
- **Prod state since P6.17:** the drill copies pg0 0.18.1 to `~openclaw/.hindsight-go/bin/pg0` and writes the
  `go-only` marker. Then it deletes the Python venv and `hindsight.service`. `hsfront.service` was never installed.
  `~/.hindsight-server/env` stays.
- **Data:** the family copy of 2026-12-20: 1 bank, 141 memory units, 30 tables, alembic `kbtok1a2b3c4`.
  `test/drill/reembed.sh` re-embedded it with hsfakellm.
- **v0.2.1:** the published release archive (`install.sh --release v0.2.1`, checksums verified).
- **v0.3.0 candidate:** `v0.3.0-rc1`, built from `origin/sync/1.3.3` at `21c78f3b` (the kit branches change no Go
  code). It is a release archive with `checksums.txt`, named as goreleaser names it and with the same `-X
  version.Build` ldflag. `install.sh --release v0.3.0-rc1` reads it through `DF_RELEASE_BASE=file://…`.
- **Recall snapshot:** 133 queries (`corpus/private/queries.yaml`), `observation,world`, ids and types in order, as in
  P6.17a.
- **Invariants:** the nightly check (`hindsight-invariants.service`, 37 invariants). Its `hsinvariants` binary is
  built from this tree.

## Results (third run: 27/27 checks, `summary.json` ok)

| Step | Downtime on `:8888` (prober, s) | Result |
|---|---|---|
| 1. `install.sh --release v0.2.1` into go-only without Python | — (prober starts after it) | `status.sh --expect go-only` 0 failures: release v0.2.1, alembic `kbtok1a2b3c4`, `hindsight.service_enabled` and `hsfront.service_enabled` `not-found`. The activation did not re-create `hsfront.service` or the Python drop-in |
| 2. Snapshot | — | 133 recalls, 87 with results; invariants 37/37 pass (quiescent); row counts of 29 tables (`llm_requests` left out, as in P6.17a) |
| 3. Pre-deploy dump (`install.sh`'s own, `pre-v0.3.0-rc1`) | — | `pg_restore --list` ok; its `alembic_version` is `kbtok1a2b3c4` |
| 4. `install.sh --release v0.3.0-rc1` | **1.0** | Go ran 8 migrations on start, `kbtok1a2b3c4 → b7e4c1a9d2f6 → … → 987888d4c7fa`, in 12 ms, then `Schema startup: [upgrade]`. `status.sh --expect go-only` 0 failures, alembic `987888d4c7fa` |
| 5. Compare, canary | — | Row counts: all 29 tables equal; 3 new tables, empty (`sessions`, `session_turns`, `session_moments`). Invariants 37/37, rows per invariant equal step 2's. Recall: 20 of 133 answers differ, none failed or newly empty (below). `canary.sh`: Go ran retain, consolidation and refresh; bank deleted |
| 7. v0.2.1 on the migrated schema | (Go down while it loops) | Refused at every start: `schema "public" is at alembic revision 987888d4c7fa, which hindsight-api 1.3.0 does not know (head kbtok1a2b3c4); refusing to start`. 3 restarts in 25 s (`Restart=always`, `RestartSec=5`), `:8888` never answered. Plain `pg_dump` hashes before and after are equal (with Go stopped, pg0 started by its CLI, rows of `llm_requests` excluded) |
| 6. Rollback: `restore.sh --yes --release v0.2.1 <pre-deploy dump>` | **4.1** (script: 5.0) | release v0.2.1, alembic `kbtok1a2b3c4`. Row counts, all 133 recall answers and the invariants report equal step 2 |
| 8. Failed activation after the migration (MCP off by `worker.env`) | 2.5 | `install.sh` exits 1. The activation fails with `MCP initialize answered 501` after v0.3.0 has migrated. `install.sh` then restores its own pre-deploy dump with v0.2.1 (script: 5.0 s). Row counts and recall equal step 2 |

No prober sample saw two postmasters. The Go unit used 96 MB on v0.2.1 and 128 MB on v0.3.0 after the snapshot
(one `MemoryCurrent` sample each, on an idle copy; the unit limit is 1200M).

### The 20 recall answers that differ (v0.2.1 → v0.3.0)

The drill traced all 20 on both releases (`trace: true`: the temporal constraint and the hits of each arm):

- **12 queries: the date finder (D-1, `text2date`).**
  - In 10 queries, v0.3.0 finds a date where v0.2.1's dateparser found none (or, in one, reads another window, July
    2027 → December 2026). The temporal arm adds 3–16 results. Every result of v0.2.1 is still there, and the new
    ids come only from the temporal arm.
  - In one query, dateparser read a year and `text2date` reads no date. The temporal arm is gone, and 2 of 103
    results go with it.
  - In one query, v0.3.0 adds a 2025 window. The set stays the same and only the order changes.
- **8 queries: same constraint, same hits in every arm, different order.** The fusion and scoring changes of 1.3.2
  and 1.3.3 (lane L3: every arm's score kept in fusion, temporal distance, `proof_count`) reorder results that both
  releases find. The sets are the same.

Two v0.3.0 answers are not stable across runs on the same rows. These are ties, not migration effects:
- **One query: a near tie on recency.** Ranks 6 and 7 differ by 3.5e-6 in `combined_score`. Rank 7's recency
  decays with the clock, so the two swap after a few minutes.
- **One query: a tie at the cut of the temporal arm.** 7 of its 10 kept results score 1.0. Which candidates
  survive the cut depends on the pool order (`ORDER BY embedding <=> $1 LIMIT` over the HNSW index). It changed
  when a restore rebuilt the table and its index.

v0.2.1's answers were identical in all three runs (steps 2, 6, 8).

### Earlier runs

- **Run 1** stopped at step 1: `install.sh` could not take its pre-deploy dump (`connection refused`). In go-only,
  pg0 runs only while Go runs, and nothing ran yet. On prod the same happens when Go is down and a fix needs
  deploying. Fixed in `remote/backup-now.sh`.
- **Run 2:** 26/27. Step 8 had worked, but its check used `grep -q` on `docker exec` output under `pipefail` (the
  P6.17a pitfall). Fixed in the drill.

## Kit fixes found by the drill and by reading the kit

| Script | Before | Now |
|---|---|---|
| `status.sh --expect go-only` | On prod it failed with 2 failures (`hindsight.service_enabled not-found (want disabled)`, the same for hsfront) since P6.17 removed the units | Accepts `disabled` or `not-found`; prints `alembic_version` |
| `install.sh` preflight | `hindsight.service is not installed` in every topology: no deploy to prod was possible | Not required in go-only |
| `install.sh`, failed activation in go-only | Went back to the hybrid, which needs Python | Restores the pre-deploy dump with the previous release (`restore.sh`); proven in step 8 |
| `install.sh` pre-deploy dump in go-only with Go stopped | `connection refused`, no deploy | pg0 started by its CLI for the dump, then stopped |
| `restore.sh` | Restores into the current release; after a migration v0.3.0 would migrate the dump again | `--release R` points `current` at R before Go starts: the D-3 rollback in one command (step 6) |
| `rollback.sh`, `rollback-to-hybrid.sh` | Stopped Go, then failed to start the deleted Python: prod down | Refuse with nothing changed when the venv or unit is missing or the schema is not at `kbtok1a2b3c4` |
| activation in go-only | Re-created `hsfront.service` and the Python drop-in on every deploy | Only when Python's unit still exists (the kit keeps both) |
| `install.sh --release` | GitHub only | `DF_RELEASE_BASE` (a `file://` candidate in the drill) |

`test/dry-run.sh` has 6 new checks and 1 changed one for these (0 failed). `test/lint.sh` is clean. It was red before this work:
shellcheck 0.11 wanted one quote in `rehearse.sh`. The systemd container test (`test/systemd.sh`) and the
P6.17a drill (pure Python → hybrid → go-only) were not run again. Their paths need Python, which prod no longer has.
The only change to `drill.sh`'s P6.17a path is its final tally, which moved into a function.

## Differences from prod

- arm64 (OrbStack), not x86_64; the v0.2.1 archive was the `linux_arm64` one.
- Memory embeddings re-embedded with hsfakellm (P6.17a). Recall differences on prod come from the same causes but
  will not be these 20.
- The canary ran on hsfakellm; on prod it uses the production LLM.
- The candidate is `v0.3.0-rc1` from `21c78f3b`, not the v0.3.0 release, which does not exist yet.
