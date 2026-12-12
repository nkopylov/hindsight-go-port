# Phase 4 entry: P2.31 state and the golden SQL manifest

Written by P4.0 on 2026-12-09, against branch `dogfood-2` (DF.1–DF.4 merged).

## Golden SQL

`tools/goldens/render_sql_phase4.py` runs the real 1.3.0 functions from `.venv-ref` on a fake asyncpg connection
and writes one file per manifest entry to `testdata/sql/phase4/<name>.sql`: 68 entries.

- Each file lists the statements in execution order. Every statement has a header
  `-- statement <n> <method> <args JSON>`, followed by the SQL text exactly as Python sent it. The SQL runs up to
  the next header, without the final newline.
- The clocks (`datetime.now` in maintenance, memory_engine, webhooks, consolidator and poller) are frozen at
  `2026-03-14T12:00:00Z`.
- `uuid4` is a counter that restarts for each entry.
- `--check` renders again and compares the result byte for byte with the files on disk. It also requires the
  same set of files as the manifest, and at least 45 entries.

The plan's `python -I …` works with any interpreter: if `hindsight_api` cannot be imported, the script re-execs
itself under `.venv-ref/bin/python -I`. This Mac has no `python` on PATH, so the command is `python3 -I …`.

The venv is the refpatched one, so `fetch_unconsolidated_*` carry RP-3b
(`ORDER BY created_at ASC, event_date, text COLLATE "C", chunk_id COLLATE "C"`). That is the Go rule for
consolidation candidates (docs/deviations.md RP-3b). `count_unconsolidated` keeps the 1.3.0 text. No other refpatch
touches the rendered functions.

Table names are rendered as Python writes them for the default schema:

- The poller and ops paths get `schema=None`, so the name is bare: `async_operations`.
- Engine, consolidation and store paths get `public.<table>`.
- Discovery routines and explicit-schema paths get `"public".<routine>`.

Go tests compare after collapsing whitespace. Where Go quotes the schema (DV-07), they map `"public".` back to
`public.`.

| Area | Entries | Python source | Go owner (task) |
|---|---|---|---|
| Claim: reserved, shared, consolidation plain/like/not-like (with and without exclusions), full `claim_tasks` with pools, with a priority map, and with a catch-all-only map; `mark_operations_processing`; `fetch_foldable_retain_peers` | 15 | ops_postgresql.py | `internal/queue` (P2.31 done; P4.7) |
| Prune of terminal operations | 1 | ops_postgresql.py `prune_terminal_operations` | `internal/queue` (P4.12) |
| Schema scan: `pg_proc` probe plus `schemas_with_pending_work()`, or per-schema EXISTS | 2 | poller.py `_scan_active_schemas` | `internal/worker` (P4.8) |
| Terminal writes: mark completed/failed with parent roll-up to completed, failed or cancelled; `_schedule_retry`; `_defer_count`; `_defer_operation`; dropped-table probe | 7 | poller.py | `internal/queue`, `internal/worker` (P4.5) |
| Recovery: reclaim own (with and without `claimed_before`), `release_own_tasks`, `recover_own_tasks`, batch recovery, `_reconcile_orphaned_parents` (completed, failed, childless) | 8 | poller.py, ops_postgresql.py | `internal/queue` (P4.8) |
| Stats log: pending breakdown, processing per worker, waiting backends | 1 | poller.py `_log_progress_if_due` | `internal/worker` (P4.5) |
| Engine operation helpers: `_check_op_alive`, `_delete_operation_record`, `_write_operation_progress`, `_mark_operation_failed`, `_mark_operation_completed_and_fire_webhook` (`consolidation.completed` outbox in the same transaction), `_update_webhook_delivery_metadata` | 6 | memory_engine.py | `internal/operations`, `internal/tasks` (P4.4, P4.9, P4.23, P4.15) |
| Webhooks: `fire_event_with_conn` (dispatch read plus outbox insert), `insert_webhook_delivery_task`, `get_webhooks_for_dispatch` | 3 | webhooks/manager.py, ops_postgresql.py | `internal/webhooks` (P4.14) |
| Maintenance: retention for `audit_log` and `llm_requests` (`schemas_with_expired_rows` plus a chunk), op cleanup (`schemas_with_expired_operations`, export-archive read, prune), reconcile (`banks_needing_consolidation`), scheduled MM refresh (`mental_models_with_cron` plus the MM row read) | 5 | maintenance.py | `internal/maintenance` (P4.12, P4.13) |
| Consolidation store and job: fetch unconsolidated (unscoped, scoped), count unconsolidated (unscoped, scoped), `lock_consolidation_write_set`, `_sources_changed_since_read`, `lock_live_memory_ids`, `lock_observation_tags`, `count_observations_with_tags`, `insert_observation`, `rewrite_observation`, both folds, delete action (row plus history), history insert and trim, `mark_consolidated` (stamp, failed, requeue), `_persist_pending_refresh_tags`, `_read_pending_refresh_tags` | 20 | consolidator.py, memories/pg/{consolidation,reads}.py | `internal/store/pg`, `internal/consolidation` (P4.19–P4.21) |

These statements are not in the manifest, and are covered elsewhere:

- `run_consolidation_job`'s inline bank read (`SELECT bank_id, name FROM banks`). It cannot run without the whole
  job, so P4.23 covers it with the runtime capture (`sql.jsonl`, `log_statement=all`, H2-01).
- `submit_async_consolidation`. It is the `_submit_async_operation` insert from P1.23/P2.31, already gated there.
- `count_consolidation_backlog`. It runs only for store-owned banks, and the Postgres store owns none.
- `_trigger_mental_model_refreshes`. It belongs to phase 5.
- The `observation_sources` writes. They are Oracle only (`uses_observation_sources_table` is False on PG).

## What P2.31 left (internal/worker/doc.go) against this plan

| Item | State on entry | Where in phase 4 |
|---|---|---|
| Shared-pool claim with bank rotation, reserved pools, consolidation tiers with a priority map, `mark_operations_processing`, retain fold | done (`internal/queue/claim.go`); text matches the claim goldens on inspection | P4.7 adds golden tests |
| Terminal UPDATEs: completed, failed, retry, defer | done (`internal/queue/terminal.go`); texts match `mark_*`, `schedule_retry` and `defer_operation` | P4.5: 300 s deadline, self-SIGTERM, dropped-table probe |
| Defer counters and backoff (append conflict, rate limit, store backpressure), embedding-mismatch defer | not done | P4.4 |
| Wall-clock ceilings and `on_task_wall_timeout` | not done | P4.6 |
| Recovery: reclaim own, batch recovery, orphaned-parent reconcile | done (`internal/queue/recovery.go`) | P4.8: run beside the claim, `release_own_tasks`, drain |
| Tenant schemas and schema rotation; `schemas_with_pending_work` probe | not done: one schema is polled | P4.8 (the probe SQL is in the manifest) |
| Stage holders, progress and stats log | not done | P4.5 |
| Task types other than batch_retain and graph_maintenance | not done (`NotPortedError`); the DF.2 claim filter keeps Go from claiming them | P4.4 dispatcher (`refresh_mental_model` as an interface, DV4-13), P4.23 consolidation, P4.15 webhook delivery |
| Standalone worker process | not done | P4.11 |
| Maintenance loop | not done | P4.12, P4.13 |

## Differences from the plan found on entry

1. **Pattern order of the priority map.** Python visits `consolidation_bank_priority` in dict insertion order, which
   is the order of the env JSON. That order sets the order of the `LIKE ANY($1::text[])` and
   `NOT LIKE ALL($1::text[])` arrays. Go (`claimConsolidation`) sorts the patterns instead, and its config parses
   them into a `map[string]int`. The rows claimed are the same, but the arguments differ, so an argument-level
   golden test fails. In `claim_tasks_priority`, Python's catch-all statement binds
   `["shadow-%", "prod-%", "vip-%"]`, while Go's sorted order would bind `["prod-%", "shadow-%", "vip-%"]`.
   - P4.7 keeps the insertion order: an ordered map in config and in `queue.ClaimTasks`. No deviation row,
     because this is to be fixed.
2. **Order of the reserved pools.** Python visits `slot_reservations` in dict order. Go visits
   `config.WorkerSlotTypes()`. P4.7 checks that both orders are the same for env-parsed reservations.
3. **How the goldens are captured.** Phase 2 (F17) captures golden SQL at runtime. The phase-4 plan asks for a static
   render, and this file does it with a fake connection, the same way as `tools/pyoracle/gen_recall_sql.py`.
   Both captures stay: the render covers branches that scenarios do not reach (priority tiers, parent roll-ups,
   folds), and `sql.jsonl` covers the inline statements listed above.
4. **The plan's command.** The plan says `python -I tools/goldens/render_sql_phase4.py --check`. There is no
   `python` on the Mac PATH, so the real command is `python3 -I …`, which re-execs into `.venv-ref`.
