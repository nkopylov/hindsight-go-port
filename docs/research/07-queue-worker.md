# 07 — Task queue, worker poller, scheduler (maintenance loop), webhooks, cancellation

Reference: `reference/hindsight-api-slim/hindsight_api` @ 47831d5 (v1.3.0). All paths below are relative to `hindsight_api/`.
Everything here comes from reading the code. Items I could not prove from the code are marked **UNVERIFIED**.

## 0. Scope and inventory

| File | Lines | Role |
|---|---|---|
| `worker/poller.py` | 2564 | `WorkerPoller`: claim loop, slot accounting, execution, terminal writes, recovery, shutdown, stats logging |
| `worker/main.py` | 526 | `hindsight-worker` CLI (standalone worker process plus a small FastAPI health/metrics app) |
| `worker/backpressure.py` | 116 | Classifies exceptions as "defer, don't fail" (store shed, append conflict, upstream 429) |
| `worker/exceptions.py` | 43 | `RetryTaskAt`, `DeferOperation`, `format_task_error` |
| `worker/stage.py` | 69 | Stage breadcrumbs (contextvar `StageHolder`), progress hook for the idle wall ceiling |
| `worker/background.py` | 29 | contextvar flag "running inside a background task" (gives the LLM semaphore its priority) |
| `engine/db/ops.py` | 1087 | Serialization predicates (`key_serialization_sql`, `bank_serialization_sql`), claim API |
| `engine/db/ops_postgresql.py` (claim part) | ~1600–2097 | Exact claim SQL, consolidation tiers, shared-pool DRR, fold-peer fetch, prune |
| `engine/task_backend.py` | 297 | Broker/Worker/Sync task backends (submit is mostly a no-op now) |
| `engine/maintenance.py` | 797 | `MaintenanceLoop`: the leaderless scheduler (retention, reconcile, cron refresh, op cleanup, attachment sweep) |
| `engine/retain/fold.py` | 228 | Claim-time coalescing of queued appends to one document |
| `webhooks/manager.py` | 246 | Fan-out of events into `webhook_delivery` rows (outbox), HMAC signatures |
| `webhooks/url_guard.py` | 337 | SSRF guard plus the only HTTP client used for delivery |
| `webhooks/models.py` | 125 | Event and config models |
| `operation_runs.py` | 216 | In-memory per-operation timing records (contextvars) |
| `cancellation.py` | 85 | Cooperative `CancellationToken` (recall/HTTP disconnect; not the queue's cancel) |
| `liveness.py` | 112 | DB-free liveness payloads |
| `loop_watchdog.py` | 163 | Off-loop thread that detects event-loop stalls |
| `daemon.py` | 146 | `--daemon` re-exec detach |
| `memory_engine.py` (queue parts) | — | `_submit_async_operation` 23830–24092, `execute_task`/`_dispatch_task` 5202–5497, `on_task_wall_timeout` 5499, webhook delivery 5718–5837, mark helpers 5917–6060, 6157–6275, parent rollup 6276+, `cancel_operation` 23079, `retry_operation` 23164, superseded 23811 |
| `api/http.py` | — | Embedded poller start 4557–4583, SIGTERM hook 4423, webhook URL validation 9431 |
| `admin/cli.py` | — | `decommission-worker(s)`, `worker-status` 1599–1790 |

**Deployment shape that matters for familyclaw.** One process: the API with an embedded poller (`DEFAULT_WORKER_ENABLED = True`, config.py:2360; started in http.py:4557–4581) plus the maintenance loop (memory_engine.py:6891). The worker id defaults to the hostname (http.py:4562), which is stable on a VM, so restart recovery matches. The standalone `hindsight-worker` is not used there.

---

## 1. Data model (`async_operations`, one per schema)

Columns used by the queue (from initial schema plus migrations `l7g8h9i0j1k2`, `e4f5a6b7c8d9`, `d9c1a7b4e2f6`, `i4j5k6l7m8n9`):

| column | type | notes |
|---|---|---|
| operation_id | uuid PK, default gen_random_uuid() | always supplied by code (uuid4) |
| bank_id | text NOT NULL, FK → banks (cascade delete, `e5f6g7h8i9j0`) | |
| operation_type | text NOT NULL | the slot/serialization axis: `retain`, `batch_retain` (parent), `consolidation`, `graph_maintenance`, `vector_index_maintenance`, `refresh_mental_model`, `webhook_delivery`, `file_convert_retain`, `import_documents`, `export_documents`, `import_bank`, `export_bank`, `clone_bank`, `knowledge_ingest` |
| status | text NOT NULL default 'pending', CHECK IN ('pending','processing','completed','failed','cancelled') | |
| created_at / updated_at | timestamptz default now() | `now()` is the **transaction start**, so every child of one batch shares the same `created_at` |
| completed_at | timestamptz null | not set consistently (see §6) |
| error_message | text | truncated to 5000 chars by most writers |
| result_metadata | jsonb NOT NULL default '{}' | parent link `parent_operation_id`, `batch_id`, defer counters, `last_retry_error`, `superseded_by`, `progress`, webhook `last_status_code` … |
| worker_id | text | set only by the claim |
| claimed_at | timestamptz | set only by the claim |
| retry_count | int NOT NULL default 0 | |
| task_payload | jsonb | NULL = not executable (batch parent, restored record) |
| next_retry_at | timestamptz | retry/defer gate |
| serialization_key | text | document id (single-doc retain child) or `mental_model:<id>` |

Indexes used by the claim: `idx_async_operations_pending_claim (status, created_at) WHERE status='pending' AND task_payload IS NOT NULL`; `idx_async_operations_status_retry (status, next_retry_at)`; `idx_async_operations_serialization_key (bank_id, serialization_key) WHERE serialization_key IS NOT NULL AND status IN ('pending','processing')`; worker_id partial index. The schema agent owns the full list; Go must not create its own.

The only statement that writes `status='processing'` is `mark_operations_processing` (ops_postgresql.py:2051–2068): `SET status='processing', worker_id=$1, claimed_at=now(), updated_at=now()`. So `processing ⇒ worker_id, claimed_at NOT NULL` holds by construction (checked with grep over every `SET status = 'processing'` site, §15).

---

## 2. Enqueue paths

### 2.1 `_submit_async_operation` (memory_engine.py:23830–24092)
Runs in one transaction:
1. `serialize = dedupe_by_bank or dedupe_in_flight_payload_key is not None`.
2. `SELECT 1 FROM banks WHERE bank_id=$1 [FOR NO KEY UPDATE if serialize]`. No row → `OperationValidationError(404)`. The `FOR NO KEY UPDATE` bank-row lock is what makes check-then-insert atomic across processes, and it does not conflict with the FK's `FOR KEY SHARE` taken by other inserts (comment at 23907–23915).
3. `dedupe_by_bank`: `SELECT operation_id, task_payload, status WHERE bank_id AND operation_type AND status='pending'` (or `IN ('pending','processing')` when `dedupe_by_bank_includes_processing`). It skips the row equal to `dedupe_excludes_operation_id`. The first row whose payload has `observation_scopes IS NULL` wins. If the incoming payload carries `pending_refresh_tags`, they are merged into that row's payload: sorted set union, written back with UPDATE. Returns `{operation_id: existing, deduplicated: True}`.
4. `dedupe_in_flight_payload_key` (must be an identifier): `SELECT operation_id … AND status filter AND task_payload->>'<key>' = $3 ORDER BY created_at LIMIT 1`, then the same return.
5. `INSERT (operation_id, bank_id, operation_type, result_metadata, status='pending', task_payload, serialization_key)`. The payload is `{"type", "operation_id", "bank_id", **task_payload}` serialized with `json.dumps(default=_json_default)`. **Key order matters if payload bytes are diffed** (Python dict insertion order).
6. After commit: `task_backend.submit_task(full_payload)`. Broker: `UPDATE … SET task_payload WHERE operation_id AND task_payload IS NULL`, which is a no-op. Worker: no-op. Sync: runs the task inline.

Dedupe policy per type:

| type | dedupe | serialization_key | source |
|---|---|---|---|
| consolidation | `dedupe_by_bank = (observation_scopes is None)`, pending only | none (bank-serialized at claim) | 24600–24668 |
| graph_maintenance | by bank, includes processing, excludes self | none (bank-serialized) | 24746 |
| vector_index_maintenance | by bank, includes processing | none | 24885 |
| refresh_mental_model | in-flight on `mental_model_id`; processing counts only if `skip_if_in_flight` (automatic triggers) | `mental_model:<id>` | 25125–25135 |
| file_convert_retain, export/import/clone | none | none | 24582, 8563–9533 |
| retain child | none; inserted with parent in one txn | `document_id` if the child covers exactly one document | 24333–24445 |
| webhook_delivery | none (one row per matched webhook) | none | webhooks/manager.py:126–151 |

### 2.2 Batch retain (memory_engine.py:24333–24470)
In one transaction: `_ensure_bank_exists`, then INSERT parent (`operation_type='batch_retain'`, **no task_payload**, status pending), then one child per sub-batch (`operation_type='retain'`, payload `type='batch_retain'`, `result_metadata.parent_operation_id`, `serialization_key=document_id|NULL`). The parent is a pure status aggregator and is never claimed.

### 2.3 Webhook outbox (webhooks/manager.py)
`fire_event_with_conn` runs inside the caller's transaction (consolidation completion, refresh completion, retain.completed callback). `fire_event` acquires its own connection and swallows errors. Matching rule: `webhook.enabled AND event.value ∈ event_types`, over `global_webhooks (env) + SELECT … FROM webhooks WHERE (bank_id=$1 OR bank_id IS NULL) AND enabled` (ops_postgresql.py:1477–1485). Insert (1544–1556): `(operation_id, bank_id, 'webhook_delivery', 'pending', payload::jsonb, '{}', $ts, $ts)` with `$ts = datetime.now(UTC)` from Python, not DB `now()`. Payload: `{type, operation_id, event_id, bank_id, url, secret, event_type, payload: event.model_dump_json(exclude_none=True), webhook_id, http_config}`. **The secret is stored in the task payload in clear text**, and the deliveries list API returns `task_payload`. Check the API agent's redaction before porting byte-for-byte.

---

## 3. The poll loop (worker/poller.py)

### 3.1 Parameters
`max_slots` (default 10, config.py:2366). `slot_reservations` (default `{consolidation: 2}`: `WORKER_SLOT_TYPE_DEFAULTS` config.py:1174–1187, only entries > 0 kept, `_parse_worker_slot_reservations` 1190–1222; env `HINDSIGHT_API_WORKER_<TYPE>_RESERVED_SLOTS`, deprecated `_MAX_SLOTS` alias). `poll_interval_ms` 500. `max_retries` (poller default 3; see finding F8). `consolidation_bank_priority` (optional pattern → int map).

### 3.2 Loop (`_poll_loop` 2003–2072)
```
while not shutdown:
  slot_freed.clear()
  tasks = claim_batch(); last_poll_at = monotonic()
  for t in tasks: execute_task(t)          # spawns a background task
  if tasks: continue                       # re-claim immediately
  wait(first of: shutdown, slot_freed, timeout=poll_interval)
  _log_progress_if_due()                   # every 30 s
  on exception: log, sleep 1 s
```
A new submit deliberately does **not** wake the loop (comment 461–464). Latency from submit to claim is up to 500 ms, and that waiting is what lets repeated submits fold into one pending row.

### 3.3 Slot accounting (`_get_available_slots` 571–601)
```
reserved_available[t] = max(0, R[t] - inflight[t])
tasks_in_reserved     = Σ min(R[t], inflight[t])
shared_pool           = max(0, max_slots - Σ R)
shared_available      = max(0, shared_pool - max(0, total_inflight - tasks_in_reserved))
```
In-flight counters are incremented in `execute_task` (1223–1234) and decremented by a done-callback that schedules `_cleanup_task` (1237–1250), which also sets `slot_freed`. Accounting by claimed type (`_account_tasks` 705–712): a task counts against its type's reserve while that reserve is > 0, otherwise against the shared pool.

### 3.4 Multi-tenant rotation (`_claim_batch_on_conn` 671–757)
- One pooled connection for the whole cycle. Each schema's claim is its own transaction.
- Active schemas: `public.schemas_with_pending_work()` if installed (probed once via pg_proc, optional_routines.py), otherwise per-schema `SELECT EXISTS(… status='pending' AND task_payload IS NOT NULL)`. Errors are swallowed (565–568). With a single schema this is one EXISTS query.
- Rotate from `_next_schema_idx`. **Pass 1:** for each active schema, claim with `{t: min(1, v)}` reserved and `min(1, shared)`. **Pass 2:** for schemas that yielded work in pass 1, claim with all remaining capacity. Advance `_next_schema_idx` past the last schema serviced, or by 1 if nothing was claimed.
- familyclaw has one schema, so this reduces to pass 1 with a quantum of 1 per pool, then pass 2 with the remainder. Two claim transactions per cycle when there is work. Go must reproduce the two-transaction shape, because it changes which rows the first claim takes.

### 3.5 Claim SQL — `claim_tasks` (ops_postgresql.py:1976–2049)
Order inside one transaction:
1. **Reserved pools** (dict iteration order of `reserved_limits`): `consolidation` → `_claim_consolidation_tasks`; any other type → `_claim_reserved_tasks`.
2. **Shared pool** (if > 0): (2a) `_claim_shared_tasks` (all non-consolidation types, rotation + FIFO). `next_bank_cursor = bank_id of the first tier-0 row, else ""`. (2b) If capacity remains, `_claim_consolidation_tasks` with the remaining shared capacity.
3. `UPDATE … SET status='processing', worker_id, claimed_at=now(), updated_at=now() WHERE operation_id = ANY($ids)`.
4. Back in the poller, still in the transaction: `_fold_retain_peers` for each row (§3.7). Commit.

Common claimable predicate:
```sql
o.status = 'pending' AND o.task_payload IS NOT NULL
AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
AND <bank_serialization_sql> AND <key_serialization_sql>    -- key part not on consolidation queries
AND o.operation_id != ALL($claimed_ids::uuid[])              -- when earlier phases claimed rows
```

**Shared pool** (1881–1974), verbatim structure:
```sql
WITH rot AS (
  SELECT o.operation_id, 0 AS tier, o.created_at FROM T o
  WHERE <claimable> AND o.operation_type != 'consolidation' AND o.bank_id > $1   -- $1 = bank_cursor
  ORDER BY o.bank_id LIMIT 1
), fifo AS (
  SELECT o.operation_id, 1 AS tier, o.created_at FROM T o
  WHERE <claimable> AND o.operation_type != 'consolidation'
    AND NOT EXISTS (SELECT 1 FROM rot WHERE rot.operation_id = o.operation_id)
  ORDER BY o.created_at LIMIT $n
), cand AS (SELECT * FROM rot UNION ALL SELECT * FROM fifo)
SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count,
       o.serialization_key, o.bank_id, o.created_at, c.tier
FROM cand c JOIN T o ON o.operation_id = c.operation_id
WHERE <claimable> AND o.operation_type != 'consolidation'
ORDER BY c.tier, c.created_at LIMIT $n
FOR UPDATE OF o SKIP LOCKED
```
This is deficit round robin with a quantum of one row across banks: one row for the first bank after the cursor, the rest oldest-first. The predicates are re-checked in the outer query so that, under `FOR UPDATE`, rows another worker claimed in between drop out.

**Reserved (non-consolidation)** (1853–1879): `… AND o.operation_type = $1 AND bank_ser AND key_ser ORDER BY o.created_at LIMIT $2 FOR UPDATE SKIP LOCKED`.

**Consolidation** (1646–1851). Without a priority map: `… operation_type='consolidation' AND bank_serialization_sql(…, 'consolidation') ORDER BY o.created_at LIMIT n FOR UPDATE SKIP LOCKED`. With a map, tiered: specific patterns (`*` → `%`) grouped by priority. Priorities are walked in descending order. At each level the `bank_id LIKE ANY($pats)` tier runs first, then, if the level equals the catch-all priority (default 1, or the `*` entry), the `bank_id NOT LIKE ALL($all_specific)` tier. `claimed_ids` grows between tiers.

**Serialization predicates** (ops.py:91–255):
```sql
-- key (retain/refresh)
(a.serialization_key IS NULL OR NOT EXISTS (SELECT 1 FROM T doc_peer
   WHERE doc_peer.bank_id = a.bank_id AND doc_peer.serialization_key = a.serialization_key
     AND doc_peer.operation_type = a.operation_type
     AND (doc_peer.status = 'processing'
          OR (doc_peer.status = 'pending' AND doc_peer.task_payload IS NOT NULL
              AND (doc_peer.next_retry_at IS NULL OR doc_peer.next_retry_at <= NOW())
              AND (doc_peer.created_at < a.created_at
                   OR (doc_peer.created_at = a.created_at AND doc_peer.operation_id < a.operation_id))))))
-- bank (consolidation, graph_maintenance); mixed-type form:
(a.operation_type NOT IN ('graph_maintenance','consolidation') OR NOT EXISTS (… bank_peer.bank_id = a.bank_id
   AND bank_peer.operation_type = a.operation_type AND (same processing / strictly-older-claimable-pending arms)))
```
The single-type form (`operation_type='consolidation'`) drops the candidate guard and compares against the literal type. The "strictly older pending" arm is what stops one claim batch from taking two peers: inside the claim transaction, rows already locked by this transaction are still `pending` in the snapshot, so they block newer peers. Under READ COMMITTED a concurrent worker also sees the other worker's uncommitted claim rows as `pending`/older and stands down.

**Bank cursor** (`_next_bank_cursor[schema]`, poller.py:494, 800–806). Initial value `""`; an empty rotation tier resets it to `""`.

### 3.6 Payload hydration (poller.py:816–841)
`task_dict = json.loads(task_payload)`, then injects `_retry_count = row.retry_count`, `_operation_id`, `bank_id = row.bank_id`, `operation_id`, and `operation_type` (from the DB column if not null). Before execution: `_schema` is set (non-default schema) or removed (1360–1363).

### 3.7 Claim-time retain folding (poller.py:844–940, fold.py)
Applies only when the row has `serialization_key` and `operation_type == 'retain'`. `max_peers = 16 >> retry_count` (16 at retry 0, then 8, 4, 2; 0 from retry 5 on, since `16>>5 = 0`). Peers (ops_postgresql.py:2070–2097): `status='pending' AND task_payload NOT NULL AND operation_type='retain' AND bank_id AND serialization_key AND next_retry_at ready ORDER BY created_at, operation_id LIMIT max_peers FOR UPDATE SKIP LOCKED`.

`plan_retain_fold` takes the longest contiguous prefix of peers that satisfy all of these:
- the peer is append-only (every item has `update_mode='append'`) and carries no `_file_metadata`;
- it has the same `_tenant_id`/`_api_key_id`, sorted `document_tags` and `strategy` as the primary;
- the running token total `Σ count_tokens(item.content)` stays ≤ `retain_batch_tokens`;
- `len(members) ≤ max_peers`.

A non-append primary folds nothing. Peers in the plan are marked processing with the same UPDATE. `task_dict.contents` becomes the concatenation in member order, and `task_dict._fold_members = [{operation_id, items_count}]`. Every terminal write fans out over `[primary, *folded]` (`_mark_all_*` 955–971). Any exception falls back to running unfolded, and the folded peers stay pending.

---

## 4. Execution and outcome classification

### 4.1 Wall-clock ceilings (poller.py:97–141, 1252–1295)

| task type (payload `type`) | config | default | semantics |
|---|---|---|---|
| retain, batch_retain, file_convert_retain | `retain_wall_timeout` | 3600 s | absolute |
| consolidation | `consolidation_wall_timeout` | 7200 s | idle: every `set_stage` reschedules the deadline to now+T |
| refresh_mental_model | `reflect_wall_timeout` | 300 s | absolute, but time spent waiting for an LLM permit is excluded (`excluding_permit_wait`) |
| others | — | unbounded | |

A value of `0` disables the ceiling. When the timeout fires, `_WallTimeoutExceeded` is raised. The row is marked failed with the message from `describe()` (211–224), then `on_wall_timeout(task_dict, schema, message, stage)` runs (`MemoryEngine.on_task_wall_timeout`, memory_engine.py:5499): it records the refresh failure (and pauses automatic triggers unless the stage ends in `.backoff`/`.queued`) and fires the failure webhooks.

### 4.2 Engine-side classification (`_dispatch_task` memory_engine.py:5271–5497)
- Pre-check (5242–5256): `SELECT status`. If the row is missing or `cancelled`, the task is skipped and returns normally. A DB error here means processing continues.
- `_TASKS_BOUND_TO_BANK` (1752–1762): `BankDeletedError` drops the task.
- Unknown `type`: **DELETE the row** (5315–5320).
- On success the engine marks the row completed itself. Consolidation and refresh use `_mark_operation_completed_and_fire_webhook`, which runs the UPDATE and the outbox insert in one transaction, with a fallback (6157–6275). `file_convert_retain` marks itself.
- `ProviderRateLimitResetError` → `DeferOperation(e.retry_at)`. `EmbeddingsUnavailableError` → defer 60 s. Embedding-model mismatch → defer 60 s.
- knowledge_ingest with an upstream 429, or store backpressure → re-raised for the poller.
- `file_convert_retain` (any error), or knowledge_ingest with a ValueError → `_mark_operation_failed`, then return normally.
- `_is_non_retryable_task_error` (1764–1793: InvalidRetainRequest, IntegrityConstraintViolation except FK violation, invalid embedding dims, content policy, auth 401/403, non-retryable MentalModelRefreshError) → fire failure webhooks, `_mark_operation_failed`, return normally.
- consolidation (transient): if another *pending* consolidation exists for the bank → `_mark_operation_superseded` (status **cancelled**, `completed_at`, `superseded_by`) and return. Otherwise fire the failure webhook and raise `RetryTaskAt(now + min(5·2^retry_count, 1800))`. **There is no retry cap.**
- other transient errors: `retry_count < worker_max_retries` (default 3) → `RetryTaskAt(now + worker_task_retry_backoff_seconds (60))`. Otherwise (a refresh fires its failure webhook first) re-raise, and the poller marks the row failed.

### 4.3 Poller-side classification (`_execute_task_inner` 1314–1505)

| caught | action |
|---|---|
| `_WallTimeoutExceeded` | mark all failed (message), then notify |
| `DeferOperation` | `_defer_all(exec_date, reason)` |
| `RetryTaskAt` | `_schedule_retry_all(retry_at, str(e))` |
| other, `is_store_backpressure` (substring markers `fold behind`, `write bound`, `StatusCode.UNAVAILABLE`, `writes are shed` anywhere in the cause/context chain) | `defers = result_metadata->>'store_backpressure_defers' + 1`. If ≤ 180: defer `now + backpressure_defer_seconds (120)` with metadata `{store_backpressure_defers: n}`. Otherwise fall through to fail, prefixing the message |
| other, type in `{knowledge_ingest}` and 429 in the chain | defer `now + min(15·2^(n-1), 300)·U(0.5, 1.5)`, counter `rate_limit_defers`, uncapped |
| other, `ConcurrentAppendConflict`/`StoreWriteConflict` in the chain | defer `now + min(2·2^(n-1), 300)·U(0.5, 1.5)`, counter `append_conflict_defers`, uncapped |
| other | mark all failed with `format_task_error(e)` (`"<Class>: <msg>"`, or the class name alone). After a store-backpressure cap, also call `on_wall_timeout(…, "store_backpressure.backoff")` |
| no exception | mark all completed (guarded, usually a no-op because the engine already marked it) |

`asyncio.CancelledError` (a BaseException) escapes every handler, so a cancelled execution writes nothing.

### 4.4 Terminal SQL (poller.py)
```sql
-- _mark_completed 978–987 (then parent rollup if a row changed)
UPDATE T SET status='completed', error_message=NULL, completed_at=now(), updated_at=now()
WHERE operation_id=$1 AND status='processing'
-- _mark_failed 1003–1015 (msg[:5000]; skip rollup if 0 rows)
UPDATE T SET status='failed', error_message=$2, completed_at=now(), updated_at=now()
WHERE operation_id=$1 AND status <> 'cancelled'
-- _schedule_retry 1131–1145
UPDATE T SET status='pending', next_retry_at=$2, worker_id=NULL, claimed_at=NULL,
  retry_count=retry_count+1, error_message=$3, updated_at=now(),
  result_metadata = COALESCE(result_metadata,'{}') || {"last_retry_error": $3}
WHERE operation_id=$1 AND status <> 'cancelled'
-- _defer_operation 1188–1200 (no retry_count bump, error_message untouched)
UPDATE T SET status='pending', next_retry_at=$2, worker_id=NULL, claimed_at=NULL, updated_at=now(),
  result_metadata = COALESCE(result_metadata,'{}') || $3
WHERE operation_id=$1 AND status <> 'cancelled'
```
Engine writes for comparison:
- `_mark_operation_failed` (5934–5946): `status='failed', error_message = (msg + "\n\nTraceback:\n" + tb)[:5000], updated_at` — **no `completed_at`** — `WHERE status <> 'cancelled'`.
- `_mark_operation_completed` (6017–6025): `WHERE status NOT IN ('completed','failed','cancelled')`, sets `completed_at`. With `fail_on_extraction_errors` it writes failed with `completed_at` instead.

`_write_terminal` (1507–1555) retries the write with backoff 1, 2, 4, … capped at 30 s, up to a 300 s deadline. A missing relation (42P01/3F000) confirmed by a probe of the operations table drops the task. When the deadline passes the worker sends itself `SIGTERM` (`_exit_process`), and startup recovery returns the row later.

### 4.5 Parent aggregation (poller.py:1017–1120; engine twin 6276+)
In the child's transaction:
1. Read the child's `parent_operation_id`.
2. `SELECT … FOR UPDATE` the parent `WHERE bank_id AND status <> 'cancelled'`.
3. Load siblings with `result_metadata @> {"parent_operation_id": …}`.
4. If every sibling is in {completed, failed, cancelled}: any failed → parent `failed`, with error = the most common non-empty child error (`Counter.most_common(1)`; ties go to first insertion, so the order of the sibling query matters), no `completed_at`. Otherwise any cancelled → `cancelled`, no `completed_at`. Otherwise → `completed` with `completed_at`.

Errors are logged and swallowed.

---

## 5. Crash recovery, shutdown and stale claims

- **Startup** (`run` 1966–1993): `started_at = SELECT now() AT TIME ZONE 'UTC'`, then a background `recover_own_tasks(claimed_before=started_at)` runs **in parallel with** claiming. Per schema:
  1. `_recover_batch_operations`: rows `processing AND result_metadata ? 'batch_id' AND payload NOT NULL AND claimed_at < cutoff` are reset to pending **regardless of worker_id**, without a retry bump.
  2. `_reclaim_own_processing_tasks` (1580–1664): `WHERE status='processing' AND worker_id=$me AND result_metadata->>'batch_id' IS NULL AND (claimed_at IS NULL OR claimed_at < cutoff)`. Rows with `retry_count < max_retries` → pending with `retry_count+1`. Rows with `≥ max_retries` → failed, `error_message='exceeded max recovery attempts (retry_count >= N)'`, `completed_at`, then the parent rollup per row.
  3. `_reconcile_orphaned_parents` (1837–1964): candidates are pending `batch_retain` parents with no payload and no child outside {completed, failed}, matched by `->>` (ops_postgresql.py:133–162). Each candidate is re-checked under `FOR UPDATE`. No children → failed with the orphan message and `completed_at`. Any failed → failed (summarised message, no `completed_at`). Otherwise completed. **Note:** this recheck treats `cancelled` children as not finished (1909), unlike the aggregator.
- **Shutdown** (`shutdown_graceful` 2087–2153): `begin_shutdown` (also triggered from SIGTERM in API mode, http.py:4423) stops claiming. Wait up to `worker_shutdown_drain_seconds` (default 20) counted from `begin_shutdown`. Then cancel the remaining tasks and wait 5 s, cancel the recovery task, and run `release_own_tasks` over the schemas this process claimed in (same SQL as step 2, no cutoff). The worker CLI adds a hard exit after 120 s (main.py:56, 431).
- **No timeout-based reclaim of another worker's stale claims exists.** A row held by a dead worker whose id never comes back stays `processing` forever and keeps its serialization key or bank blocked. The only remedies are a restart with the same id, `DELETE /operations/{id}` (cancel), or `hindsight-admin decommission-worker(s)` (admin/cli.py:1599–1680: `UPDATE … SET status='pending', worker_id=NULL, claimed_at=NULL WHERE [worker_id=$1 AND] status='processing'`, without a retry bump).

---

## 6. Status state machine (all writers)

States: `P` pending, `R` processing, `C` completed, `F` failed, `X` cancelled, `⊥` deleted.

| # | from → to | writer (file:line) | guard |
|---|---|---|---|
| 1 | ∅ → P | `_submit_async_operation` 24066; batch 24369/24427; webhook 1544; legacy broker insert task_backend.py:247 | bank exists (FK) |
| 2 | P → R | `mark_operations_processing` ops_postgresql.py:2060 (claim and fold) | locked by SKIP LOCKED in the claim txn |
| 3 | R → C | poller `_mark_completed` 980; engine 6021, 6197, 6250, 4832 | `status='processing'` (poller) / not terminal (engine) |
| 4 | R → F | poller `_mark_failed` 1006; engine 5939, 5997; recovery 1633 | `<> 'cancelled'` |
| 5 | R → P | retry 1135; defer 1192; recovery 1613; batch recovery 1817; admin 1613/1673 | `<> 'cancelled'` / `= 'processing'` |
| 6 | R → X | `cancel_operation` 23137; superseded 23822 | `IN (pending, processing)` / not terminal |
| 7 | P → X | `cancel_operation`; parent aggregator 1100; prune cascade 1607 (pending parent whose cancelled child is pruned) | |
| 8 | P → P | `retry_operation` on a deferred row (`next_retry_at > now()`) 23197; defer/retry SQL has no `processing` guard | |
| 9 | P → C / F | parent aggregator 1088/1110 and reconcile 1916–1939 (payload-less parents only) | parent not cancelled |
| 10 | F → P, X → P | `retry_operation` 23197–23290 (`retry_count=0`, clears `next_retry_at`/`worker_id`/`claimed_at`/`completed_at`/`error_message`); batch children likewise | `task_payload NOT NULL` |
| 11 | F → C, C → C, F → F | re-aggregation of a parent after a child retry (parent row is not cancelled) | |
| 12 | {C, F, X} → ⊥ | `prune_terminal_operations` 1559–1644 (`updated_at < cutoff`, SKIP LOCKED); bank delete cascade | |
| 13 | R → ⊥ | unknown task type, memory_engine.py:5319 | |
| 14 | C → F, C → P, F → P (theoretical) | poller `_mark_failed`/`_schedule_retry`/`_defer` guard only `<> 'cancelled'`, so they would overwrite C/F if the engine terminalised the row and then raised | **UNVERIFIED** whether any code path does this. Model it in TLA+ as a nondeterministic "engine-terminal-then-raise" action |

Allowed-transition set for the DB invariant (record via a test-only trigger, §12): {∅→P, P→R, P→P, P→X, P→C\*, P→F\*, R→C, R→F, R→P, R→X, R→⊥, F→P, X→P, F→C\*, F→F\*, C→C\*, {C,F,X}→⊥}. Starred transitions are only allowed for payload-less parents. Anything else is a violation, including X→{R, C, F}, which no guard allows.

---

## 7. Cancellation semantics

- `DELETE /…/operations/{id}` → `cancel_operation` (memory_engine.py:23079–23162). It requires status in {pending, processing} (otherwise 409), runs `UPDATE … SET status='cancelled' WHERE status IN ('pending','processing') RETURNING` (a concurrent terminal write also gives 409), then rolls up the parent best-effort. It does not set `completed_at` or clear `worker_id`/`claimed_at`.
- The running task is **not** interrupted. `_check_op_alive` (5850–5870) is polled at checkpoints (after each committed batch and similar); on a DB error it assumes the task is alive. The start-of-task pre-check covers "cancelled while pending or claimed".
- Every non-cancel status write in the poller and engine is guarded by `<> 'cancelled'` or a stronger condition, so a task that runs past the flip cannot resurrect the row. Only `retry_operation` turns X back into P.
- Race with a claim: the claim holds the row lock (`FOR UPDATE`), and the cancel UPDATE waits for it. After the claim commits (R), the cancel re-evaluates `IN (pending, processing)` and still matches, so the row ends X. The engine pre-check then sees X and skips, and the poller's completion is a no-op (`status='processing'` guard).
- `cancellation.py` (`CancellationToken`) is a separate mechanism: an in-process cooperative token on `RequestContext`, used by recall on client disconnect. `OperationCancelledError` is an `Exception` subclass on purpose (31–40). The queue's cancel does not use it.

---

## 8. Scheduler: `MaintenanceLoop` (engine/maintenance.py)

- It runs in **every** API and worker process. There is no leader election (module docstring 35–58).
- Loop: wait `U(0, maintenance_start_jitter_seconds=60)` before the first tick. Tick every 60 s (`_TICK_SECONDS`). `_is_due(job, interval)` uses a per-process monotonic `last_run` that is stamped *before* the job runs, so each job runs at the first tick and then on its interval. Exceptions are logged per tick. `stop()` gives 5 s of grace, then cancels and waits 5 s.
- Postgres only (`_is_oracle` → no start). It starts only if some job is enabled (`_any_job_enabled` 214–225).

| job | default interval | discovery | work and idempotency |
|---|---|---|---|
| retention | 3600 s | `schemas_with_expired_rows(table, ts_col, days)` | chunked `WITH expired AS (SELECT id … WHERE ts < $cutoff ORDER BY ts LIMIT 2000 FOR UPDATE SKIP LOCKED) DELETE …`, ≤ 1000 chunks, 0.25 s pause, one cutoff per sweep (358–395). audit_log (`audit_log_retention_days`) and llm_requests (if `llm_trace_enabled`) |
| consolidation reconcile | 300 s | `banks_needing_consolidation()` (unconsolidated experience/world facts, auto-consolidation not false, no pending/processing consolidation) plus store-owned banks | only known tenant schemas; `resolve_full_config`, requires `enable_observations AND enable_auto_consolidation` → `submit_async_consolidation` (dedupe by bank, pending only) |
| scheduled mental-model refresh | 300 s | `mental_models_with_cron()` (models with refresh_cron or full_refresh_cron and **no pending/processing refresh**) | §8.1 |
| operation cleanup | 900 s, only if `operation_retention_days > 0` (default **0 = off**) | `schemas_with_expired_operations(days)` | purge export archives, then `prune_terminal_operations` with batch 1000 |
| attachment sweep | 86400 s | `banks_with_attachments_in_window(after, before)` | out of scope (attachments deferred) |

The discovery routine bodies live in alembic migrations (latest bodies: `c8b4e2a71f95`, `d4f7a2c9e1b5`, and `b2429c65cc20` for the hybrid probe). Go must call the existing routines, not reimplement them, because it opens the DB as is.

### 8.1 Cron due computation (474–639)
```
now = datetime.now(UTC)
prev_fire(cron) = croniter(cron, now).get_prev(datetime)    # cached per expression; Value/KeyError → invalid, warn once, skip
fired_since(cron, last) = cron and prev_fire is valid and (last is None or prev_fire > last)
full_due = fired_since(full_refresh_cron, last_full_refreshed_at)
           and (last_full is None or last_refreshed_at is None or last_refreshed_at > last_full)
due if full_due or fired_since(refresh_cron, last_refreshed_at)
```
For each due row, in a known schema:
1. If not `full`, re-read the `mental_models` row and skip it unless `compute_mental_model_is_stale` is true.
2. Call `submit_async_refresh_mental_model(skip_if_in_flight=True, automatic=True, mode='full' if full else None)`.
3. Read the result: `paused` → skipped_paused, `deduplicated` → skipped_in_flight, otherwise submitted.

Automatic refreshes also pass through `_defer_refresh_within_min_interval` at execution time, which raises a DeferOperation until `last_refreshed_at + min_interval` (4981–5042).

---

## 9. Webhooks

- Event types: `consolidation.completed`, `retain.completed`, `memory_defense.triggered`, `mental_model.refreshed`. Global default `HINDSIGHT_API_WEBHOOK_EVENT_TYPES = "consolidation.completed"` (config.py:2614).
- Delivery (`_handle_webhook_delivery` memory_engine.py:5740–5837):
  - Headers, in order: `Content-Type: application/json`, then the user's headers, then `X-Hindsight-Event`. Optional: `X-Hindsight-Event-Id`, `X-Hindsight-Delivery-Id` (= operation_id). With a secret: `X-Hindsight-Signature: sha256=<hmac(secret, body)>`, the identical `X-Hub-Signature-256`, and `X-Hindsight-Signature-V2: t=<unix>,v1=<hmac(secret, "<t>." + body)>`.
  - Body: `payload_bytes = json.dumps(payload).encode()` if the payload is a dict, else `str(payload).encode()`. In practice it is the stored `model_dump_json` string, so the bytes are Pydantic's compact JSON. **This is byte-sensitive** for signatures and receiver tests.
  - Method: GET (no body, params) or POST.
  - Each attempt overwrites `result_metadata` with `{last_status_code, last_response_body[:2048], last_attempt_at}`. This is a **replace**, not a merge (5733), so `last_retry_error` from the previous retry is lost and re-added by `_schedule_retry`.
  - Retries: `RETRY_DELAYS = [5, 300, 1800, 7200, 18000]`, `MAX_ATTEMPTS = 6` (manager.py:22–23). `retry_count >= 5` → re-raise (then the generic path, `5 < 3` is false, so failed). Otherwise `RetryTaskAt(now + RETRY_DELAYS[retry_count])`.
- SSRF guard (`url_guard.py`):
  - At registration (http.py:9431–9447): `validate_url_syntax`. The URL is rejected (400) if it contains control characters (ord < 0x20 or 0x7F), fails to parse, has an invalid port, a scheme other than http/https, no host, or an IP-literal host in a blocked range. Literal detection covers `ipaddress` forms, `[v6]`, and `inet_aton` legacy forms (`2130706433`, `127.1`, `0x7f.1`).
  - Blocked ranges: `is_private | is_loopback | is_link_local | is_reserved | is_multicast | is_unspecified`, plus `100.64.0.0/10`. IPv4-mapped IPv6 addresses are judged on the embedded v4.
  - Allowlist (`webhook_allowed_hosts`): each entry parses as an IP/CIDR network or else becomes a lowercase hostname. A hostname match skips every check, including resolved addresses.
  - At delivery: the same literal check, then `GuardedResolver` resolves via getaddrinfo and **rejects the whole answer if any address is blocked**. It returns all validated addresses (numeric host flags, so nothing is re-resolved), with the DNS cache off. `allow_redirects=False` (a 3xx counts as failure), `trust_env=False` (no proxies), per-phase timeout = `http_config.timeout_seconds` (default 30). A non-2xx response raises `UpstreamHTTPError(status, body)`.
  - Go: `net.Dialer.Control`/custom `DialContext` that resolves, validates and dials only validated IPs; `CheckRedirect` returns `ErrUseLastResponse`; `Proxy: nil`. Python's `ipaddress` flags must be reproduced exactly per Python 3.12/3.13 tables. The **interpreter version on familyclaw changes `is_private`/`is_reserved` results** for some ranges; Go needs a hard-coded table matching the production interpreter (**UNVERIFIED**: which Python runs on familyclaw).

---

## 10. Small modules

- `operation_runs.py`: a `timed_operation(op, bank)` contextvar-scoped run record (uuid4 id, parent id, task id/queued_at from the `worker_task` context, model/store call counters, phase ms) handed to a sink (the model-call extension). There is no DB I/O here. In Go: `context.Context` values plus a sink interface. It is only needed if the llm_requests/operation-run tables are written (check the engine agent's notes).
- `liveness.py`: `/health/live` → `{status:"alive", version, uptime_seconds}`. The worker adds `worker_id, is_shutdown, seconds_since_last_poll` (rounded to 0.1). It never touches the DB.
- `loop_watchdog.py`: a thread that pings the loop every 250 ms and warns if not serviced within 1 s. **No Go equivalent is needed** (goroutine scheduling). Optionally a goroutine-stall detector; otherwise drop and record in deviations.
- `daemon.py`: `--daemon` re-exec with `_HINDSIGHT_DAEMON_CHILD=1`, stdio to `~/.hindsight/daemon.log`; `--idle-timeout` is ignored. Go: optional, and systemd on familyclaw makes it moot.
- `worker/main.py`: standalone worker with `/health`, `/health/ready` (503 unless healthy), `/health/live`, `/metrics`, `/`; two-stage SIGINT/SIGTERM; `--max-retries`/`--log-level` ignored with a message. The standalone worker **does** pass `max_retries=config.worker_max_retries`; the embedded API poller does not (finding F8).

---

## 11. Findings (behaviours of the original that a faithful port must decide on)

- **F1 — Blocked webhook URLs are retried, contrary to the code comment.** `WebhookURLError` (a ValueError) raised at memory_engine.py:5815–5820 lands in `_dispatch_task`'s generic `except Exception`. It is not file_convert, not knowledge_ingest and not in `_is_non_retryable_task_error`, so it becomes `RetryTaskAt(+60 s)` while `retry_count < worker_max_retries` (5481–5491). Net result: a blocked delivery runs 4 times at 60 s spacing before it fails. Port faithfully and add a regression test.
- **F2 — Cancelling a processing row releases its serialization slot while the task still runs.** The key and bank predicates count only `status='processing'` peers (ops.py:137–146, 236–244). After `cancel_operation` flips R→X, a queued retain for the same document (or a second consolidation for the bank) becomes claimable at once while the cancelled run continues until its next checkpoint. Two writers on one document are possible. TLA+ should show this; record it as a known deviation candidate.
- **F3 — A retry-blocked peer does not hold back newer peers.** The pending arm requires `next_retry_at <= NOW()`. An older append waiting out a retry or defer lets a newer append for the same document run first, so submission order is not preserved across retries. The fold planner shares the predicate.
- **F4 — Several "retries ≤ limit" assumptions are false by design:**
  - consolidation retries forever (5468–5479; backoff 5, 10, …, 1800);
  - webhooks get 6 attempts, independent of `worker_max_retries`;
  - append-conflict and rate-limit defers are uncapped;
  - store backpressure is capped at 180;
  - startup recovery adds +1 per crash and fails at ≥ max_retries for every type, including consolidation;
  - `retry_operation` resets `retry_count` to 0.
- **F5 — No stale-claim reclaim exists** (§5). Liveness ("every task eventually terminal") holds only if crashed workers come back with the same id or an operator intervenes.
- **F6 — Two processes on one host with the default hostname worker id share a worker id.** Example: the API with its embedded poller plus a `hindsight-worker`. One process's startup recovery returns the other's live processing rows (claimed before its start) to pending, and a third claim runs them twice. Python warns only in containers (utils.py:55–79). Not relevant to familyclaw (one process), but the TLA+ model should include a "shared id" configuration.
- **F7 — `refresh_cron` can run twice for one cron fire.** Concurrent runs per model are prevented (dedupe including processing under the bank-row lock, plus `serialization_key`). But process B's discovery snapshot can predate A's completed refresh: A completes between B's staleness re-read and B's submit, B's dedupe sees nothing in flight, and it inserts a second refresh. The second run is usually a cheap no-new-facts outcome. Model property: "never two concurrent refreshes of one model" (should hold) and "at most one run per fire" (expect a counterexample; record it).
- **F8 — The embedded API poller ignores `HINDSIGHT_API_WORKER_MAX_RETRIES` for recovery.** `WorkerPoller(...)` at http.py:4567–4580 does not pass `max_retries`, so the default 3 applies (poller.py:396). The engine's retry gate does read the config (5487). This is the production configuration.
- **F9 — Timestamps and fields differ by writer.** Engine `_mark_operation_failed` writes no `completed_at` and puts a Python traceback in `error_message`. Poller failures write `completed_at` and `"<Class>: msg"`. Parent failed or cancelled → no `completed_at`. A canonical DB dump must normalise `error_message` (tracebacks cannot match in Go) and keep the `completed_at` NULL/non-NULL pattern.
- **F10 — Claim order has no tie-break on `created_at`.** Reserved and consolidation queries use `ORDER BY o.created_at`, and the shared pool uses `ORDER BY c.tier, c.created_at`. The rotation row is the first by `bank_id`, with index order inside a bank. Children of one batch share `created_at` (transaction `now()`), so their claim order is planner/heap order. For exact-replay mode, Go issues the same SQL text against the same DB, so Postgres decides identically **only if** the plans and heap layout match. Safer: in exact mode run one slot and one child at a time, compare by set, and record this.
- **F11 — The reconcile recheck treats a `cancelled` child as live** (poller.py:1909), unlike the aggregator, which treats it as done (1077). A parent whose children are {completed, cancelled} and whose rollup was skipped stays pending forever after restart.
- **F12 — `_update_webhook_delivery_metadata` replaces all of `result_metadata`** (5733), dropping any other keys the delivery row had.

---

## 12. DB invariants (SQL that must return no rows; run after each test and read-only on familyclaw)
```sql
-- I1 processing rows are owned
SELECT operation_id FROM async_operations WHERE status='processing' AND (worker_id IS NULL OR claimed_at IS NULL);
-- I2 non-processing rows are not owned (every writer nulls them; verify on familyclaw first)
SELECT operation_id FROM async_operations WHERE status='pending' AND (worker_id IS NOT NULL OR claimed_at IS NOT NULL);
-- I3 one run per key
SELECT bank_id, operation_type, serialization_key FROM async_operations
WHERE status='processing' AND serialization_key IS NOT NULL GROUP BY 1,2,3 HAVING count(*)>1;
-- I4 one run per bank for bank-serialized types
SELECT bank_id, operation_type FROM async_operations
WHERE status='processing' AND operation_type IN ('consolidation','graph_maintenance') GROUP BY 1,2 HAVING count(*)>1;
-- I5 payload-less rows are never processing
SELECT operation_id FROM async_operations WHERE task_payload IS NULL AND status='processing';
-- I6 completed rows have completed_at and no error
SELECT operation_id FROM async_operations WHERE status='completed' AND (completed_at IS NULL OR error_message IS NOT NULL);
-- I7 retry_count sane
SELECT operation_id FROM async_operations WHERE retry_count < 0;
-- I8 children point at a same-bank parent (or it was pruned: allow missing only if retention is on)
SELECT c.operation_id FROM async_operations c
LEFT JOIN async_operations p ON p.operation_id::text = c.result_metadata->>'parent_operation_id'
WHERE c.result_metadata ? 'parent_operation_id' AND (p.operation_id IS NULL OR p.bank_id <> c.bank_id);
-- I9 a parent whose children are all done must be terminal (after quiescence only)
SELECT p.operation_id FROM async_operations p
WHERE p.operation_type='batch_retain' AND p.task_payload IS NULL AND p.status IN ('pending','processing')
  AND EXISTS (SELECT 1 FROM async_operations c WHERE c.result_metadata->>'parent_operation_id'=p.operation_id::text)
  AND NOT EXISTS (SELECT 1 FROM async_operations c WHERE c.result_metadata->>'parent_operation_id'=p.operation_id::text
                  AND c.status IN ('pending','processing'));
```
Transition invariant (test DB only): an `AFTER UPDATE OF status OR DELETE` trigger writes `(operation_id, old.status, new.status, task_payload IS NULL)` into `_status_log`. After the test, check the log against the allowed set in §6. I3/I4 are snapshot checks; they can be sampled in a loop during concurrency tests. Run all of these on Python first: if one fails on the original, it becomes a recorded deviation, not a gate.

---

## 13. TLA+ model (spec `QueueTLA`, written from Python first)

**Constants:**
- `Workers` (2–3, each with a `WorkerId`; optionally two workers sharing one id, F6)
- `Tasks` (3–4), each with static `type ∈ {Retain, Consolidation, Refresh, Webhook}`, `bank`, `key ∈ Keys ∪ {NULL}`, `order` (the `(created_at, operation_id)` rank)
- `MaxRetries = 3`, `MaxCrashes = 2`, `WebhookMax = 6`, `Procs` (processes running the maintenance loop, 2), `Fires` (cron fires, 2)

**Variables:**
- `status[t] ∈ {"none","P","R","C","F","X","del"}`, `owner[t] ∈ WorkerId ∪ {NULL}`, `claimedAt[t] ∈ Nat ∪ {NULL}`, `retry[t] ∈ Nat`, `ready[t] ∈ BOOLEAN` (abstracts `next_retry_at <= now`)
- `locks[t] ∈ Workers ∪ {NULL}` (row lock held by an open claim transaction), `claimTx[w]` (set of rows locked in w's open claim transaction)
- `running[w]` (set of tasks whose executor is alive in w's process), `phase[w][t] ∈ {"prechk","body","terminal"}`
- `alive[w] ∈ BOOLEAN`, `startedAt[w]` (DB clock at recovery start), `clock ∈ Nat` (a monotone DB clock), `crashes ∈ Nat`
- `runs[t] ∈ Nat` (how many times the body executed: the history variable for no-double-execution and retry bounds)
- Cron: `lastRefreshed[m]`, `snapshot[p]` (the discovery result p read), `fired ∈ 0..Fires`, `refreshRuns[m][fire]`

**Actions** (each maps to code; atomicity = one SQL statement or one transaction):
- `Submit(t)`: none→P under the bank lock with the dedupe rule of the type (23896–24080).
- `ClaimBegin(w)`: w alive, not shut down. Choose up to its free slots from rows that satisfy the claimable predicate **evaluated on committed state**, where rows locked by others count as P for the predicates but are skipped as candidates (SKIP LOCKED). Lock them. Within one ClaimBegin the strictly-older-pending arm sees the worker's own locked rows as pending (one per key/bank per batch). Folding: also lock contiguous same-key retain peers.
- `ClaimCommit(w)`: locked rows → R, `owner=id(w)`, `claimedAt=clock`; add them to `running[w]`; release the locks.
- `PreCheck(w,t)`: if `status[t] ∈ {X, del}` → drop from running (5250). Otherwise the body starts, `runs[t]++`.
- `Checkpoint(w,t)`: if `status[t]=X` → stop.
- `FinishOK / FinishRetry / FinishDefer / FinishFail(w,t)`: the guarded writes of §4.4. The retry rule per type: consolidation always retries; webhook while `retry < 5`; others while `retry < MaxRetries`, then fail.
- `EngineTerminalThenRaise(w,t)` (F4/§6 row 14, nondeterministic, optional).
- `Cancel(t)`: P|R → X (23137).
- `RetryOp(t)`: F|X|(P ∧ ¬ready) → P with `retry=0`.
- `Crash(w)`: `alive=FALSE`, `running[w]=∅`, open claim transaction rolled back (locks freed), `crashes++ ≤ MaxCrashes`.
- `Restart(w)`: `alive=TRUE`, `startedAt=clock`. Claiming is enabled immediately.
- `Recover(w)`: interleaved, per row: `R ∧ owner=id(w) ∧ claimedAt < startedAt` → P with `retry+1`, or F when `retry ≥ MaxRetries`.
- `Shutdown(w)`: stop claiming → drain → cancel running (a task may still be in "terminal" phase) → `Release(w)` (same as Recover without the cutoff).
- `Decommission(id)`: the admin command.
- `Tick`: `clock++`, and some `ready[t]` may become TRUE.
- Cron per process p: `Discover(p)` reads the models without an in-flight refresh into `snapshot[p]` → `StaleCheck(p,m)` → `SubmitRefresh(p,m)` (bank-lock dedupe including processing); a refresh completion updates `lastRefreshed[m]`. A `Fire` action advances `fired`.

**Properties:**
- `NoDoubleExecution ≜ ∀t: Cardinality({w : t ∈ running[w]}) ≤ 1`. Expected to **hold** with distinct ids and **fail** with a shared id (F6), and also through the shutdown-drain path if the task is in its terminal phase when released.
- `KeySerial ≜ ∀k: Cardinality({t : key[t]=k ∧ status[t]="R"}) ≤ 1` (holds). `KeySerialRunning` (count tasks in any `running[w]`): expected **fails** via Cancel (F2).
- `BankSerial` for consolidation, same pair.
- `CancelledStays ≜ □(status[t]="X" ⇒ (status'[t] ∈ {"X","del"} ∨ RetryOp(t)))` (holds). `CancelledNeverClaimed ≜` ClaimCommit never sets R from X (holds).
- `RetryBound ≜ ∀t ∈ NonConsolidation: retry[t] ≤ MaxRetries + crashes`; for webhooks ≤ 5 + crashes. No bound for consolidation, which is expected and documented (F4).
- `OwnedProcessing ≜ status[t]="R" ⇒ owner[t] ≠ NULL` (I1).
- Liveness `◇(status[t] ∈ {C, F, X, del})` under weak fairness of all non-crash actions and `◇□alive` for crashed workers: holds. It fails without restart (F5); check this as a separate config.
- `CronNoConcurrent ≜ ∀m: at most one refresh of m in R` (holds). `CronOnePerFire` (expected counterexample, F7).
- Phase-4 gate: TLC is clean on the "holds" set. Each expected counterexample has a trace recorded in `docs/deviations.md` with the decision (replicate or fix).

---

## 14. Go package design

```
internal/queue/            (≈ 1,400 LOC)
  ops.go          — async_operations row type, submit (dedupe + bank lock), guarded status writes, parent rollup
  claim.go        — claim SQL (string-for-string with ops_postgresql.py), consolidation tiers, DRR cursor, fold peer fetch
  fold.go         — plan_retain_fold, max_fold_peers_for_retry (pure; fuzz vs Python)
  serialization.go— key/bank predicate builders (pure; golden SQL text tests)
internal/worker/           (≈ 1,300 LOC)
  poller.go       — loop, slot accounting, schema rotation, execute, wall ceilings (context deadlines;
                    idle ceiling = resettable timer fed by stage changes; permit-wait exclusion)
  outcome.go      — exception→outcome classification (typed errors: RetryAt, Defer, StoreBackpressure,
                    AppendConflict, RateLimit, WallTimeout); defer counters and jitter (injectable RNG)
  terminal.go     — write-with-retry (300 s deadline, then self-shutdown)
  recovery.go     — startup recover (claimed_before), release on shutdown, batch recovery, orphaned parents
  stage.go        — stage holder in context; stats/stuck logging (log format kept, not byte-gated)
internal/maintenance/      (≈ 650 LOC)
  loop.go         — jitter, 60 s tick, per-job due, stop grace
  jobs.go         — retention chunks, reconcile, cron refresh, op cleanup (attachment sweep stubbed: feature deferred)
  cron.go         — croniter-compatible get_prev (≈ 250 LOC incl. tests vectors) — no Go lib matches croniter exactly
internal/webhooks/         (≈ 650 LOC)
  manager.go      — fan-out/outbox insert, signatures v1/v2
  deliver.go      — delivery handler, retry schedule, metadata replace
  urlguard.go     — Python-ipaddress-compatible classification, inet_aton legacy forms, guarded dialer, no redirects/proxy
internal/opsapi/           (≈ 250 LOC) cancel_operation, retry_operation (the HTTP layer belongs to the API agent)
internal/runs/             (≈ 150 LOC) operation_runs equivalent (if the sink is kept)
cmd/hindsight-worker/      (≈ 200 LOC) optional standalone worker, health/live/metrics
liveness (≈ 60 LOC), cancellation token (≈ 40 LOC; context.Context covers most of it)
```
Estimated production Go: **≈ 4,700 LOC**, plus ≈ 3,000–3,500 LOC of tests, plus ≈ 400 lines of TLA+.

Design rules:
- Every clock goes through the injectable `Clock`. DB `now()` stays in SQL; Python-side `datetime.now(UTC)` sites (defer/retry times, webhook insert timestamp, cron `now`, retention cutoff, V2 signature `t`) use the Go `Clock`.
- Randomness (defer jitter `U(0.5, 1.5)`, maintenance start jitter) goes through an injectable RNG. In exact mode set jitter to 0 and fix the RNG.
- Concurrency in exact mode: `max_slots=1`, no reservations, a single process, maintenance jobs triggered explicitly by the harness instead of the timer (or interval 0 plus manual `Tick()`).
- Errors: Go cannot reproduce Python tracebacks. Error-message equivalence is checked on the `"<Class>: msg"` prefix only, with a canonical class-name map in a test fixture.

---

## 15. Tests and gates for this area

1. **Golden SQL:** the claim, predicate, prune and terminal-write SQL strings, normalized for whitespace, equal Python's rendered text (render the Python strings once through a small script; keep them in testdata).
2. **Pure function fuzz (Go vs Python, byte-exact):** `plan_retain_fold`, `max_fold_peers_for_retry`, `_append_conflict_defer_seconds` with fixed RNG, `_consolidation_retry_backoff_seconds`, `_summarise_child_error_messages` (tie order), `_get_available_slots`, the `url_guard` classification over a corpus of hosts/IPs (including v4-mapped, legacy numeric, CGNAT, the allowlist), signatures v1/v2, the croniter `get_prev` corpus (5/6-field, ranges, steps, names, `@daily`…), and the `fired_since`/`full_due` logic.
3. **Port the upstream unit tests as Go integration tests against real Postgres** (the files exist in `hindsight-api-slim/tests`): `test_worker.py`, `test_claim_bank_fairness.py`, `test_claim_bank_serialization.py`, `test_retain_document_serialization.py`, `test_worker_wall_timeout.py`, `test_worker_retry_knobs.py`, `test_worker_claim_connection_reuse.py`, `test_consolidation_retry_budget.py`, `test_consolidation_retry_dedup_by_bank.py`, `test_op_cancellation.py`, `test_operation_completion.py`, `test_operation_status.py`, `test_operation_retry_error_cleared.py`, `test_maintenance_loop.py`, `test_maintenance_routines.py`, `test_webhooks.py`, `test_webhook_url_guard.py`, `test_mental_model_refreshed_webhook.py`, `test_fk_violation_is_retryable.py`, `test_graph_maintenance_submit_dedup.py`.
4. **System tests:** `test_60_async_operations.py`, `test_62_operation_failures.py`, `test_64_webhooks.py`, `test_64b_mental_model_refreshed_webhook.py`, `test_26_trigger_consolidation.py`, `test_28_consolidation_serialisation.py`, `test_20/21/22_*consolidation*` (all in `hindsight-system-tests/tests`).
5. **Differential queue scenario (record/replay):** the same scripted sequence (submits, cancels, retries, injected failures via the mock LLM, forced defers) on Python and Go with frozen clocks and one slot. The dump of `async_operations` (UUIDs → ordinals, times relative to the frozen clock, `error_message` normalized) must be equal.
6. **Production-mode stress:** 3 Go workers plus 1 Python worker against one DB, 1k mixed tasks, random kill -9. Invariants I1–I9 are sampled every 100 ms, and the transition-log trigger is checked at the end. Mixing in a Python worker proves both can share the DB, which the rollback plan needs.
7. **TLC:** the properties of §13 with the expected-pass/expected-fail table.

---

## 16. Claims from the brief checked here

| claim | brief | actual | evidence |
|---|---|---|---|
| claim uses FOR UPDATE SKIP LOCKED | yes | yes, on all 5 claim queries plus fold peers plus prune plus retention | ops_postgresql.py:1745, 1765, 1806, 1848, 1876, 1969, 2094, 1596; maintenance.py:378 |
| retries via next_retry_at | yes | yes; also used by defers (no retry bump); the claim gate is `next_retry_at IS NULL OR <= NOW()` | poller.py:1135, 1192; ops_postgresql.py claimable |
| serialization_key gives one retain per document | yes | one *processing* row per (bank, operation_type, key), oldest-first. It does not hold across a cancel (F2) or a retry backoff (F3). Also used for `mental_model:<id>` | ops.py:91–154; memory_engine.py:24440, 25134 |
| scheduler in every process without leader election | yes | yes: the maintenance loop starts in every engine; enqueue idempotency comes from the bank-row lock dedupe | maintenance.py:35–58; memory_engine.py:6891 |
| "processing tasks have worker_id + claimed_at" | invariant | holds by construction: one write site sets status processing | grep `SET status = 'processing'` → only ops_postgresql.py:2063 (and the Oracle twin) |
| "retries ≤ limit" | property | false for consolidation (unbounded), webhook (6 attempts), defers; recovery cap fixed at 3 in API mode | memory_engine.py:5468–5479; manager.py:22–23; http.py:4567–4580; poller.py:396 |
| "cancelled never starts" | property | a cancelled *pending* row is never claimed; a row cancelled after claim but before the pre-check is skipped; a row cancelled after the pre-check keeps running until a checkpoint | memory_engine.py:5242–5253, 5850–5870, 23137 |
| "refresh_cron never double-runs" | property | no concurrent double run (dedupe incl. processing plus key); a sequential double run per fire is possible (F7) | maintenance.py:474–639; memory_engine.py:25125–25135 |
| worker crash holding a task | model action | handled only by same-id restart, cancel or admin; no stale reclaim | poller.py:1580–1718; admin/cli.py:1599–1680 |
| 87 now() calls (whole server) | — | not counted for the whole server here. In this area: poller.py 16 SQL `now()`, 19 Python clock/random calls; maintenance.py 1 SQL `now()`, 8 Python | `grep -ci 'now()'`, `grep -c 'datetime.now\|time.monotonic\|perf_counter\|random\.'` |

---

## 17. Open questions
- Which Python version runs on familyclaw? `ipaddress` `is_private`/`is_reserved` tables changed in 3.13, which decides url_guard equivalence.
- Is `public.schemas_with_pending_work()` installed on familyclaw? Expected not (single schema). Check with `SELECT proname FROM pg_proc WHERE proname='schemas_with_pending_work'`.
- Do I2 and I9 hold on the familyclaw DB today? (pending rows with worker_id; stranded parents.)
- Port F1, F2, F7, F8, F11 faithfully, or fix them as recorded deviations? Suggested: keep F1 and F8 (observable, harmless), fix F11 only if TLC or a test shows a stuck parent, document F2/F3/F7.
- Does the deliveries API redact `secret` from `task_payload`? (API agent.)
- Is the standalone `hindsight-worker` binary in scope? Suggested: same binary with a `worker` subcommand; low cost.
