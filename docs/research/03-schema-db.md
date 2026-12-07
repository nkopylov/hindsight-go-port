# 03 — Schema, DB layer, migrations (Hindsight 1.3.0 → Go)

Scope: `hindsight_api/alembic/**`, `migrations.py`, `pg0.py`, `db_url.py`, `schema_context.py`,
`_vector_index.py`, `_pg_extensions.py`, `_text_search.py`, `engine/schema.py`, `engine/db/**`
(PostgreSQL only; Oracle dropped), `engine/sql/**`, `engine/storage/**`.

All paths below are relative to `reference/hindsight-api-slim/hindsight_api/` unless stated.

Ground truth for the schema is not the migration code but a real run of it. I ran the
1.3.0 migration chain against an embedded pg0 Postgres (pg0-embedded 0.17.0 → PG 18.1.0,
pgvector 0.8.5) and dumped the result. I also took a read-only `pg_dump --schema-only` of
the production database on familyclaw (pg0-embedded 0.18.1 → PG 18.7.0, pgvector 0.8.7) and
diffed the two. The canonical dump is committed next to this note:
`docs/research/03-schema-public-1.3.0-dim1536.sql` (1,915 lines; `\restrict` lines stripped).

---

## 1. Headline facts

| Fact | Value | Evidence |
|---|---|---|
| Migration files | 122, one base `5a366d414dce`, one head `kbtok1a2b3c4`, 9 merge revisions | `ls alembic/versions \| wc -l` → 122; DAG script (sec. 9) |
| Tables in a migrated schema | **30** = 29 app tables + `alembic_version` | `information_schema.tables` on fresh DB; familyclaw `pg_stat_user_tables` → 30 rows |
| Extensions | `vector` (pgvector), `pg_trgm`, `btree_gin`, all in schema `public` (+ `plpgsql`) | dump lines 1–6; familyclaw `pg_extension` |
| Functions | 5 plpgsql "discovery routines", only in the *configured* schema | dump; `alembic/versions/b6d2f8a4c1e7_*.py:63-82` |
| Triggers, views, mat. views, custom types, policies | none | `grep CREATE TRIGGER/VIEW/TYPE` on dump → 0 |
| Sequences | 2 identity columns (`mental_model_history.id`, `observation_history.id`) | dump |
| Indexes (static) | 80 (incl. PK/unique) + 3 per bank (`idx_mu_emb_*`) | `grep -c "CREATE (UNIQUE )?INDEX"` → 80 fresh, 83 familyclaw (1 bank) |
| alembic head on familyclaw | `kbtok1a2b3c4` | `SELECT version_num FROM public.alembic_version` |
| familyclaw schema vs fresh 1.3.0 (dim 1536) | **identical** except the 3 per-bank HNSW indexes for bank `family` | diff in sec. 3.4 |
| Embedding columns | `memory_units.embedding vector(1536)`, `mental_models.embedding vector(1536)`; kb tables untyped `vector` | dump |
| Text search | `memory_units.search_vector tsvector` plain (filled on INSERT), `mental_models.search_vector` GENERATED `to_tsvector('english', name ‖ ' ' ‖ content)`; both GIN | dump; `ops_postgresql.py:71-106` |

---

## 2. The 30 tables (1.3.0, schema `public`, dim 1536)

Full DDL: `03-schema-public-1.3.0-dim1536.sql`. Summary per table (cols = live attributes;
"dropped" = `attisdropped` holes left by history, invisible to pg_dump; idx = indexes incl. PK).

| Table | cols | idx | PK | FKs (all ON DELETE CASCADE) | Notes / port scope |
|---|---|---|---|---|---|
| alembic_version | 1 | 1 | `version_num` (`alembic_version_pkc`) | – | single row `kbtok1a2b3c4` |
| async_operations | 15 | 11 | `operation_id uuid default gen_random_uuid()` | bank_id→banks | CHECK status ∈ {pending,processing,completed,failed,cancelled}; queue |
| attachments | 10 | 2 | (bank_id, document_id, attachment_hash) | bank_id→banks | deferred feature, keep table |
| audit_log | 9 | 4 | id uuid | – | |
| bank_aliases | 4 | 3 | alias | bank_id→banks | unique partial `(bank_id) WHERE is_primary` |
| bank_stats_cache | 3 | 1 | bank_id | – | |
| banks | 11 (1 dropped) | 3 | bank_id | – | `internal_id uuid default gen_random_uuid()` UNIQUE (names per-bank indexes); `kind` default 'memory'; disposition default `{"empathy":3,"literalism":3,"skepticism":3}` with legacy NOT NULL name `banks_personality_not_null` |
| chunks | 7 | 3 | chunk_id (global!) | (document_id,bank_id)→documents | upsert guarded against cross-bank overwrite |
| directives | 9 | 4 | id uuid | bank_id→banks | |
| documents | 11 (1 dropped) | 2 | (id, bank_id) | **none** | no FK to banks |
| entities | 8 | 5 | id uuid | **none** | CHECK entity_kind ∈ {regular,label}; UNIQUE `(bank_id, lower(canonical_name))`; GIN trgm partial `(bank_id, lower(canonical_name) gin_trgm_ops) WHERE entity_kind <> 'label'` (needs btree_gin) |
| entity_cooccurrences | 4 | 4 | (entity_id_1, entity_id_2) | both →entities | CHECK entity_id_1 < entity_id_2 |
| entity_maintenance_queue | 3 | 2 | (bank_id, entity_id) | – | |
| file_storage | 2 | 1 | storage_key | – | bytea, 4 MiB chunk rows + manifest (`engine/storage/postgresql.py:17-43`); deferred |
| graph_maintenance_queue | 4 | 2 | (bank_id, unit_id) | – | claimed_at stamp protocol (`ops_postgresql.py:540-630`) |
| invalidated_memory_units | 27 (3 dropped) | 2 | none (UNIQUE idx on id) | (document_id,bank_id)→documents **only in the first schema migrated** (bug, sec. 5.3) | created `LIKE memory_units`, so NOT NULL names are `memory_units_*_not_null` |
| kb_documents | 16 (1 dropped) | 4 | (bank_id, document_id) | bank_id→banks | knowledge banks: deferred |
| kb_passage_vectors | 6 | 1 | (bank_id,document_id,idx,role,n) | →kb_passages | untyped `vector` |
| kb_passages | 11 | 3 | (bank_id,document_id,idx) | →kb_documents | untyped `vector`; `search_vector tsvector` GIN ('simple') |
| kb_staged_passage_vectors | 6 | 1 | 5-col | →kb_staged_passages | |
| kb_staged_passages | 10 | 1 | 3-col | →kb_documents | |
| knowledge_pages | 10 | 3 | id varchar(64) | bank→banks, (mental_model_id,bank_id)→mental_models, parent_id→self | CHECK kind ∈ {folder,page}; unique partial page name per folder (lower(name)) |
| llm_requests | 23 | 5 | id uuid | – | PG-only table |
| memory_links | 7 | 5 | none; UNIQUE `(from,to,link_type,COALESCE(entity_id,'0000…'))` | from/to→memory_units **DEFERRABLE INITIALLY DEFERRED**, entity_id→entities | CHECK link_type ∈ {temporal,semantic,entity,causes,caused_by,enables,prevents}; CHECK weight ∈ [0,1] |
| memory_units | 25 (4 dropped) | 19 static + 3/bank | id uuid | chunk_id→chunks, (document_id,bank_id)→documents | CHECK fact_type ∈ {world,experience,observation}; no FK to banks; no global vector index |
| mental_model_history | 5 | 2 | id bigint identity | (mental_model_id,bank_id)→mental_models | |
| mental_models | 24 (1 dropped) | 8 | (bank_id, id) | bank_id→banks | `id text default gen_random_uuid()`; CHECK subtype ∈ {structural,emergent,pinned,learned}; legacy NOT NULL names `pinned_reflections_*`; generated search_vector; HNSW global index |
| observation_history | 5 | 2 | id bigint identity | – | |
| unit_entities | 2 | 3 | (unit_id, entity_id) | both CASCADE | |
| webhooks | 9 | 2 | id uuid | bank_id→banks | |

Port scope: Go must create and keep **all 30** (Python must be able to take the DB back),
but only touches the kb_*, attachments and file_storage tables when those features are ported.

Database-generated values (matter for the record/replay dump diff): 35 columns `DEFAULT now()`,
10 `DEFAULT gen_random_uuid()` (incl. `banks.internal_id`, which leaks into index *names*),
2 identity sequences. Separately, the server's own SQL calls `now()`/`NOW()` ~130 times
(`grep -rnoiE "[^.a-z_]now\(\)" engine api worker webhooks` minus Oracle files → 130). These are
the **database's** clock, not the Python process clock: libfaketime on the API process alone does
not freeze them (sec. 8).

### 2.1 Functions (cross-tenant discovery routines)

Installed by migrations only when the run targets the configured schema
(`HINDSIGHT_API_DATABASE_SCHEMA`, default `public`); every other target schema has them dropped
(`alembic/versions/b6d2f8a4c1e7_*.py:63-90`). Called through `fq_routine(name)` =
`"<database_schema>".name` (`engine/schema.py:64-78`). All are `LANGUAGE plpgsql STABLE`, loop over
`pg_class` rows named like a Hindsight table across **all** schemas, run a per-schema dynamic
query with `format(%I/%L)`, set `lock_timeout=250ms` locally and swallow
`undefined_table | invalid_schema_name | undefined_column | lock_not_available | deadlock_detected`.

| Routine | Signature | Purpose |
|---|---|---|
| banks_needing_consolidation | `() RETURNS TABLE(schema_name text, bank_id text)` | banks with unconsolidated world/experience facts, no pending/processing consolidation, auto-consolidation not disabled; hybrid probe over newest 100 + failed-count comparison |
| banks_with_attachments_in_window | `(p_after timestamptz, p_before timestamptz) RETURNS TABLE(schema_name, bank_id)` | attachment sweep; skips empty tables via `pg_relation_size` |
| mental_models_with_cron | `() RETURNS TABLE(schema_name, bank_id, mental_model_id, refresh_cron, last_refreshed_at, full_refresh_cron, last_full_refreshed_at)` | cron mental-model refresh; excludes models with a pending/processing `refresh_mental_model` |
| schemas_with_expired_operations | `(p_days int) RETURNS SETOF text` | terminal async_operations older than N days; `p_days<=0` → empty |
| schemas_with_expired_rows | `(p_table text, p_ts_col text, p_days int) RETURNS SETOF text` | generic retention probe |

The bodies are part of the schema (pg_dump prints them byte-for-byte from `pg_proc.prosrc`), so the
Go bootstrap must install them **verbatim** (copy from the dump, not re-typed).
`HINDSIGHT_API_EXTERNALLY_OWNED_ROUTINES` (comma list) makes migrations skip a routine
(`alembic/_owned.py:59-91`) — drop this knob in Go (not needed on familyclaw), record as deviation.

Optional routine `public.schemas_with_pending_work()` is never installed by Hindsight; the poller
probes `pg_proc` once and falls back to per-schema `EXISTS` (`engine/db/optional_routines.py:82-180`).
Go: implement the fallback only.

### 2.2 Dynamic per-bank objects (not created by migrations)

For pgvector (the only kept backend) `uses_per_bank_vector_indexes("pgvector") == True`
(`_vector_index.py:251-253`), so `memory_units` has **no global vector index**; instead each bank
gets 3 partial HNSW indexes at bank-create time (eager because `HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS`
default 0, `config.py:2569`, `_vector_index.py:283-298`):

```sql
-- ops_postgresql.py:1369-1393, retain/bank_utils.py:33-47
-- uid = replace(internal_id::text,'-','')[:16]; order: world, experience, observation
CREATE INDEX IF NOT EXISTS idx_mu_emb_worl_<uid> ON public.memory_units USING hnsw (embedding vector_cosine_ops)
  WHERE fact_type = 'world' AND bank_id = '<bank_id with '' escaping>';
CREATE INDEX IF NOT EXISTS idx_mu_emb_expr_<uid> ... WHERE fact_type = 'experience' AND bank_id = '...';
CREATE INDEX IF NOT EXISTS idx_mu_emb_obsv_<uid> ... WHERE fact_type = 'observation' AND bank_id = '...';
```

- Runs **inside the bank-create transaction**, plain (not CONCURRENTLY), through
  `create_index_without_queueing` (`ops_postgresql.py:30-68`): per attempt a savepoint, sets
  `lock_timeout = 2*deadlock_timeout` locally, runs the DDL, restores the previous `lock_timeout`;
  on `LockNotAvailable` backs off 0.1 s ×2 up to 2 s, budget 300 s, then re-raises. Plus an
  in-process `asyncio.Lock` per table (`ops_postgresql.py:112-127`).
- Bank delete: `DROP INDEX CONCURRENTLY IF EXISTS "<schema>".idx_mu_emb_*` on an autocommit
  connection after the delete transaction commits (`ops_postgresql.py:1395-1422`).
- With `VECTOR_INDEX_MIN_ROWS>0` a `vector_index_maintenance` operation builds/drops them lazily
  (`engine/vector_index_health.py`) — not used on familyclaw; port later or reject the setting.

Other runtime DDL (out of scope for v1, listed so nothing surprises the planners): knowledge store
pins `kb_*` vector dimension and builds its index on first use (`knowledge/store.py`), re-embed
installs a write-guard trigger and rebuilds indexes (`admin/reembed.py`), admin CLI can toggle FK
deferrability (`admin/cli.py:1095`).

---

## 3. How migrations run on startup (what Go replaces)

### 3.1 Call chain

`MemoryEngine.initialize()` (`engine/memory_engine.py:6638-6671`):
1. `tenants = tenant_extension.list_tenants()` → default `[Tenant(schema=config.database_schema)]`
   (`extensions/builtin/tenant.py:39-41`), i.e. `["public"]` on familyclaw.
2. `run_migrations_for_schemas(db_url, schemas, concurrency=migration_concurrency(1), embedding_dimension=<model dim>,
   vector_extension, text_search_extension, ensure_extensions=True, store_owned_memories=False)`
   (`memory_engine.py:6425-6445`), off the event loop.
3. `_migrate_base_schema`: if the configured schema is not among the tenants, migrate it too
   (never fatal) (`memory_engine.py:6447-6470`).
4. Only then the asyncpg pool is created (`memory_engine.py:6753-6761`).

Per schema, strictly sequential (`migrations.py:1512-1555`):

1. **`run_migrations(url, schema=s)`** (`migrations.py:412-631`)
   - optional subprocess isolation (`HINDSIGHT_API_MIGRATION_ISOLATION`), default off.
   - URL: `migration_database_url or database_url`, normalized by `to_libpq_url` (`db_url.py:28-64`:
     `postgresql+asyncpg|postgres(+asyncpg)` → `postgresql`, `?ssl=` → `?sslmode=`).
   - **advisory lock** id = `int.from_bytes(sha256(schema)[:8],'big') % 2**31`
     (`migrations.py:200-209`); `public` → **1466012922** (the constant `123456789` is used only when
     `schema is None`, which the runtime never passes). Acquired with `pg_try_advisory_lock` in a
     0.5 s poll loop with `COMMIT` between polls (so no snapshot blocks `CREATE INDEX CONCURRENTLY`);
     holder diagnostics after 5 s, then every 30 s; released in `finally` after a rollback.
   - extension bootstrap (`migrations.py:84-129`, `_pg_extensions.py`): ensure `vector` exists (create
     if missing; tolerate permission error if it exists elsewhere), relocate any managed extension
     that is not in `public` via `ALTER EXTENSION … SET SCHEMA public`, `create_extension` pins
     `search_path=public` for the statement and skips already-installed extensions (no DDL on a
     read-only session).
   - `alembic command.upgrade(cfg, "heads")` under a process-wide `threading.Lock`
     (`migrations.py:330-352`). Unknown DB revision (`ResolutionError`) → **warning and return**
     ("newer revision during rolling deploy").
   - env.py (`alembic/env.py:125-212`): `SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE`;
     `CREATE SCHEMA IF NOT EXISTS "<s>"`; `SET search_path TO "<s>", public[, stranded ext schemas]`;
     `version_table_schema=<s>`; for a brand-new schema (no `"<s>".alembic_version`) all
     `CREATE/DROP INDEX CONCURRENTLY` naming that schema are rewritten to plain
     (`alembic/_new_schema_indexes.py`).
2. **`ensure_embedding_dimension(url, dim, schema)`** (`migrations.py:769-840`), see 3.2.
3. **`ensure_vector_extension`** (`migrations.py:842-1081`): for pgvector this is effectively a no-op
   on 1.3.0: `memory_units` is skipped (per-bank backend) and the other two listed tables
   (`learnings`, `pinned_reflections`) no longer exist. Logs a warning if a global vector index on
   `memory_units` survives.
4. **`ensure_text_search_extension(native)`** (`migrations.py:1207-1509`): checks
   `search_vector` column udt (`tsvector`) and index `idx_<table>_text_search` access method (`gin`)
   on `memory_units` and `mental_models`. Column right + index missing → rebuild index
   `CREATE INDEX IF NOT EXISTS idx_<t>_text_search ON <s>.<t> USING gin(search_vector)`. Mismatch
   with data → RuntimeError; mismatch on empty table → drop/recreate column (mental_models as
   GENERATED english expression).

### 3.2 Embedding-dimension reconcile (must be ported exactly)

`_migrate_table_embedding_dimension` (`migrations.py:640-716`):

```
current = atttypmod of <schema>.<table>.embedding        -- typmod == dimension for pgvector
if current is NULL: skip
if current == required: ok
n = SELECT COUNT(*) FROM <schema>.<table> WHERE embedding IS NOT NULL
if n > 0: raise "Cannot change embedding dimension from {cur} to {req}: {table} table contains {n} rows with embeddings. ..."
drop every vector index on <table>.embedding (catalog query on pg_am IN hnsw/vchordrq/diskann/scann)
ALTER TABLE <schema>.<table> ALTER COLUMN embedding TYPE vector(<req>)
if table == memory_units: no index (per-bank backend)
else: if req > 2000 -> raise (pgvector HNSW limit)
      CREATE INDEX IF NOT EXISTS idx_<table>_embedding_hnsw ON <schema>.<table> USING hnsw (embedding vector_cosine_ops)
```

Then, if `mental_models` has no vector index at all, build it with the same name
(`migrations.py:825-835`). Migrations create the column as `vector(384)` and the mental-models
index as `idx_mental_models_embedding` (renamed down the chain from
`idx_pinned_reflections_embedding`). Consequence verified by running both:

| Model dimension at first boot | mental_models vector index name |
|---|---|
| 384 (system tests' stub, `hindsight_system_tests/lexical.py:25`) | `idx_mental_models_embedding` |
| anything else, e.g. 1536 (familyclaw) | `idx_mental_models_embedding_hnsw` |

Only the name differs (`diff schema_1536 schema_384` → 2 column typmods + this index name). The Go
bootstrap must reproduce this rule to keep the dump diff empty.

### 3.3 Multi-tenant mechanics

- One Postgres database, one schema per tenant, identical table sets; tenant chosen per request
  by the tenant extension (`TenantContext.schema_name`), stored in contextvar
  `_current_schema` (`schema_context.py:13-26`); default = `config.database_schema`.
- Runtime never uses `search_path` for tables: every statement is fully qualified.
  Quoting is **inconsistent and must be copied as-is** if SQL text matters (e.g. for replay keys —
  it does not, SQL is not sent to the LLM):
  - `fq_table`/`fq_store_table` → `public.memory_units` (unquoted) (`engine/schema.py:46-61`)
  - `fq_table_explicit`/`fq_store_table_explicit` → `"public".memory_units` (`engine/schema.py:81-98`)
  - `fq_routine` → `"public".banks_needing_consolidation` (`engine/schema.py:64-78`)
  So schema names with upper case or special characters break the unquoted form; Go should quote
  always (harmless deviation, behaviour identical for lowercase names).
- Extensions live once, in `public`; the runtime session keeps the default `"$user", public`
  search path so `vector`, `%` (pg_trgm) resolve.
- Discovery routines live only in the configured schema (2.1). Migrating a non-configured schema
  drops any copy there.
- Store tables guard: `STORE_TABLES` (memory_units, memory_links, unit_entities, documents, chunks,
  entities, entity_cooccurrences, invalidated_memory_units) may only be named by the memories store
  (`engine/schema.py:16-38`). This is a code-organization rule, no DB effect; mirror it as a Go
  package boundary (`store/pg` owns those tables).
- Tenant schema migrated after `public` in the same DB: dump is identical to `public` minus the
  5 functions **and minus `invalidated_mu_document_fkey`** (sec. 5.3).

### 3.4 familyclaw vs fresh (verified 2026-11-27, read-only)

```
$ diff <(grep -v '^\\restrict\|^\\unrestrict' schema_fresh_1536.sql) <(grep -v '^\\restrict\|^\\unrestrict' schema_familyclaw.sql)
< -- Dumped from database version 18.1 / pg_dump 18.1
> -- Dumped from database version 18.7 / pg_dump 18.7
> CREATE INDEX idx_mu_emb_expr_e6fe866115164bbc ON public.memory_units USING hnsw (embedding public.vector_cosine_ops) WHERE ((fact_type = 'experience'::text) AND (bank_id = 'family'::text));
> CREATE INDEX idx_mu_emb_obsv_e6fe866115164bbc ... 'observation' ... 'family'
> CREATE INDEX idx_mu_emb_worl_e6fe866115164bbc ... 'world' ... 'family'
```

familyclaw details: pg0 instance `/home/openclaw/.pg0/instances/hindsight` (port 5432, user/db
`hindsight`), pg0-embedded **0.18.1**, PG **18.7.0**, pgvector **0.8.7**, pg_trgm 1.6, btree_gin 1.3,
`default_text_search_config=pg_catalog.english`, collation `en_US.UTF-8` (libc provider),
`TimeZone=UTC`, **`fsync=off`** (pg0 passes it on the command line; verified locally:
`fsync=off (command line)`). Row counts: banks 1, memory_units 97, memory_links 458, entities 82,
entity_cooccurrences 188, unit_entities 131, chunks 34, documents 2, llm_requests 96,
observation_history 9, async_operations 3, mental_models 0. Env:
`HINDSIGHT_API_DATABASE_URL` unset → default `pg0` (`config.py:1333`).

---

## 4. pg0 (embedded Postgres) and whether Go can use it

- `pg0-embedded` is a PyPI wheel bundling a Rust CLI `pg0` (`site-packages/pg0/bin/pg0`, ~19 MB).
  The Python wrapper only shells out: `pg0 start --name N --username U --password P --database D
  [--port P] [-c k=v …]`, `pg0 info --name N -o json`, `pg0 stop --name N`
  (`site-packages/pg0/__init__.py:180-300`). Binary lookup order: `PG0_EXECUTABLE` (absolute),
  bundled, `$PATH`, `~/.local/bin/pg0` (`__init__.py:102-140`).
- On first start pg0 unpacks PostgreSQL into `~/.pg0/installation/<pgver>/` (18.1.0 for 0.17.0,
  18.7.0 for 0.18.1) and initdb's `~/.pg0/instances/<name>/data`. It writes
  `~/.pg0/instances/<name>/instance.json` = `{pid, port, data_dir, installation_dir, username,
  password, database, version}`. Postgres listens on `localhost` TCP; started with `fsync=off`,
  `TimeZone=UTC` on the command line; pgvector, pg_trgm, btree_gin are available out of the box.
- Hindsight URL forms (`pg0.py:188-244`): `pg0` | `pg0?k=v` | `pg0://name` | `pg0://name:port` |
  `pg0://user:pwd@name:port?k=v` (query = postgresql.conf settings). Defaults user/pwd/db
  `hindsight` (`pg0.py:14-16`). `resolve_database_url` starts the instance (5 retries, backoff
  4 s ×2) and returns `info.uri`; "already running" → use the running instance
  (`pg0.py:70-131`). The engine stops pg0 on shutdown **only if it started it**
  (`memory_engine.py:6509-6514, 7099-7102`).
- **Go can connect**: it is ordinary PostgreSQL. Options, in order of preference:
  1. Support the same `pg0…` URL syntax by exec'ing the pg0 CLI exactly like the Python wrapper
     (start → on "already running" use `info`), and stop it on shutdown only if Go started it.
     Needed because system tests pass `HINDSIGHT_API_DATABASE_URL=pg0://hindsight-systest:15499`
     (`hindsight-system-tests/hindsight_system_tests/server.py:34-36,320`).
  2. Accept a plain `postgresql://hindsight:hindsight@127.0.0.1:5432/hindsight` (read port from
     `instance.json`) for familyclaw, with pg0 started by systemd `ExecStartPre`.
  The pg0 binary is not on familyclaw's PATH; it lives in
  `/home/openclaw/.hindsight-server/venv/lib/python*/site-packages/pg0/bin/pg0`. Go needs either that
  path in `PG0_EXECUTABLE` or the standalone pg0 release.
- Shadow phase: Go and Python must **not** share one DB unless Go writes nothing. Use
  `pg_dump | pg_restore` into a second pg0 instance (`pg0 start --name hindsight-go --port 5433`).
- Pin the harness to production versions: pg0-embedded **0.18.1** (not the 0.17.0 in `uv.lock`),
  so PG 18.7 / pgvector 0.8.7 match familyclaw.

---

## 5. What the Go server must do on startup

Go has no migration history. Proposed algorithm (package `internal/db/schema`), per schema in
`tenants ∪ {database_schema}`:

```
lock := pg_try_advisory_lock(schemaLockID(s))   // same id as Python → Go and Python never run DDL on one schema concurrently
                                               // poll 0.5 s, COMMIT between polls; session lock on a dedicated non-pooled conn
ensureExtensionsInPublic()                     // vector, pg_trgm, btree_gin; CREATE EXTENSION with search_path pinned to public; skip if present
v := SELECT version_num FROM "<s>".alembic_version  (to_regclass check first)
switch {
case table missing:      bootstrap(s, dim)    // fresh schema: CREATE SCHEMA IF NOT EXISTS; apply embedded DDL; INSERT alembic_version 'kbtok1a2b3c4'
case v == "kbtok1a2b3c4": verify(s)           // catalog fingerprint vs embedded expectation (ignore idx_mu_emb_*, mm index name variant, vector typmod)
case v known-older (in the 121-id list):   fail "schema at <v>; run hindsight-api 1.3.0 once to migrate, then start the Go server"
default (unknown/newer): fail unless HINDSIGHT_GO_ALLOW_NEWER_SCHEMA=true   // deviation: Python warns and continues
}
ensureEmbeddingDimension(s, dim)                // sec. 3.2, exact messages
ensureNativeTextSearch(s)                       // verify tsvector + gin; rebuild missing gin index only
if s == database_schema: ensureRoutines(s) else dropRoutines(s)   // only on bootstrap; on verify just check presence
unlock
```

- `bootstrap` DDL source: generate it **from the Python run**, not by hand. Take
  `pg_dump --schema-only --no-owner --no-privileges -n <s>` of a Python-migrated schema at dim
  N, strip `SET`/`SELECT pg_catalog.set_config`/comments/`\restrict`, template the schema name and
  `vector(N)`, embed via `go:embed`. Emit the mm vector index with name per the 384 rule (3.2).
  Keep the legacy NOT NULL constraint names (`pinned_reflections_*_not_null`,
  `memory_units_*_not_null` on invalidated_memory_units, `banks_personality_not_null`) — PG 18
  dumps them, so dropping them breaks the dump diff.
- Fresh schemas must be supported: system tests create `systest_scoped`, `systest_publishing`,
  `systest_llmkeys`, `systest_worker_retry` schemas on a fresh pg0
  (`hindsight-system-tests/tests/conftest.py:357-549`), and `test_57_reembed.py` changes dimension.
- After bootstrap, Python 1.3.0 must start on the same DB with zero migrations applied
  (alembic sees head; ensure_* see matching dimension/index types) — this is the rollback gate.
- Statement/connection session setup Go must replicate on every pooled connection
  (`memory_engine.py:6685-6746`, `engine/db/postgresql.py:44-96`), as one
  `SELECT set_config($1,$2,false), …`, falling back to one-by-one and permanently skipping a GUC
  the server rejects with 42704/42602:
  `hnsw.ef_search=200`, `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`
  (`config.py:1851,1860`; dropped when `ann_iterative_scan=false`), `statement_timeout=600s`
  (`config.py:2301`), `pg_trgm.similarity_threshold=<entity_trgm_probe_threshold>` (default derived
  from 0.3, `config.py:2338,4707`), `jit=off`, optional `max_parallel_workers_per_gather`,
  `hindsight.embedding_model=<provider>:<model>:<dim>` (`engine/embeddings.py:2539-2567`), plus
  `application_name` from the DSN. Retain link probing uses `SET LOCAL hnsw.ef_search=60,
  hnsw.iterative_scan=off` (`_vector_index.py:133-135`).
- Pool: min 5, max 100, command timeout 60 s, acquire timeout 30 s (`config.py:2296-2299`);
  no reset query on release (`postgresql.py:209-253`), but after a cancelled query send `SELECT 1`
  to close the implicit transaction (#6613). pgx: use `AfterRelease`/`BeforeAcquire` hooks.
- Advisory locks are used **only** for migrations; runtime code bans them (`ops_postgresql.py:112-124`).

### 5.3 Upstream schema bug to decide on

`c9a1b2d3e4f5_add_invalidated_memory_units.py:80-90` guards the FK with
`IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'invalidated_mu_document_fkey')`
without a namespace filter, so only the **first** schema migrated in a database gets the FK.
Verified: `public` has it, `tenant_a` migrated second does not. Effect: in later schemas, deleting a
document does not cascade to its archived (invalidated) facts. familyclaw (single schema) is
unaffected. System tests run several schemas in one DB, so replicate it (FK only if no constraint
of that name exists anywhere in the DB) for dump equality, and record it in `docs/deviations.md` as
"replicated upstream bug"; fixing it is a later, deliberate deviation.

---

## 6. DB layer: what exists and how it maps to Go

### 6.1 Python structure

| Python | Role | Keep in Go? |
|---|---|---|
| `engine/db/base.py` (419) | `DatabaseConnection` ABC: execute/fetch/fetchrow/fetchval/executemany/copy, `transaction()` (outermost tx or savepoint), `execute_rows_affected` (parse last token of command tag), `parse_json`, `bulk_insert_from_arrays` (unnest), **`add_before_commit(key, ids, flush)`** | yes (thin) |
| `engine/db/postgresql.py` (441) | asyncpg pool, session-setup, `_NoResetConnection`, connect hook, acquire timeout | yes → pgxpool |
| `engine/db/ops.py` (1087) | `DataAccessOps` ABC + shared SQL builders: `key_serialization_sql`, `bank_serialization_sql`, `MEMORY_UNIT_COLUMNS`, `UpdatedWindow` | yes, flatten (no ABC: one backend) |
| `engine/db/ops_postgresql.py` (2097) | ~45 multi-statement ops: chunks upsert, document lock, facts batch insert, links insert/delete, entity insert/reassert, graph/entity maintenance queues, prune, temporal neighbours, link-expansion CTEs, per-bank vector indexes, webhooks, task claiming | yes, 1:1 SQL text |
| `engine/db/optional_routines.py` (190) | pg_proc probe cache | fallback only |
| `engine/db/pool_instrumentation.py` (149), `result.py` (104) | slow-acquire logs, Row protocol | minimal |
| `engine/db/oracle.py`, `ops_oracle.py`, `engine/sql/oracle.py` | Oracle | **drop** |
| `engine/sql/base.py`, `postgresql.py` (488) | `SQLDialect` fragments; `build_semantic_arm`, `build_bm25_arm`, `page_bm25_arm`, `prepare_bm25_text`, `bm25_score_gate` | keep pgvector + native branches only |
| `_vector_index.py` (397) | backend dispatch, ANN GUCs, per-bank policy | keep pgvector branch |
| `_pg_extensions.py` (208) | extension placement in `public` | keep `create_extension` + relocation check |
| `_pg_search.py`, `_text_search.py` | ParadeDB columns; mental_models document expr | drop `_pg_search`; keep the expr constant |
| `engine/storage/*` | file storage (native bytea chunked, s3/gcs/azure, extension) | defer; native only when attachments are ported |

### 6.2 Semantics Go must keep (non-obvious)

- **`add_before_commit`** (`engine/db/base.py:121-148`): writes registered under a key are
  merged (sorted union of ids) and flushed as the **last statements before COMMIT**, keys in sorted
  order; with no outer transaction they flush immediately. Used to take queue-row locks late
  (#6417). A rolled-back savepoint does not remove ids. Go: `Tx.BeforeCommit(key, ids, fn)`.
- **Nested `transaction()`** = savepoint (asyncpg semantics). before-commit hooks only run at the
  outermost commit (`postgresql.py:111-121`).
- **Deadlock-avoidance ordering is part of the SQL**: entity insert `ORDER BY LOWER(name)`
  (`ops_postgresql.py:439-461`); link delete orders by `LEAST/GREATEST/link_type/COALESCE(entity)/from`
  then `FOR UPDATE` (`:316-360`); link insert locks endpoints `FOR KEY SHARE ORDER BY id` in the same
  statement because the FKs are DEFERRABLE (`:362-428`); graph queue enqueue sorts unit ids and
  `ON CONFLICT DO UPDATE SET claimed_at=NULL` (`:540-573`). Port the SQL text verbatim.
- **Chunk upsert cross-bank guard**: `ON CONFLICT (chunk_id) DO UPDATE … WHERE chunks.bank_id =
  EXCLUDED.bank_id RETURNING chunk_id`; fewer rows returned → `ChunkIdOwnedByAnotherBank`
  (`:165-201`).
- **Document lock**: `INSERT … VALUES ($1,$2,'', '__pending__') ON CONFLICT (id,bank_id) DO UPDATE SET
  content_hash = documents.content_hash RETURNING content_hash` (`:203-225`); `'__pending__'` means
  "new row".
- **Fact batch insert** (`:227-314`): one `INSERT … SELECT FROM unnest($2::text[], $3::vector[], …,
  $16::jsonb[])`; tags and attachment ids travel as JSON arrays and are unpacked with
  `jsonb_array_elements_text`; `search_vector = to_tsvector('<native_language>'::regconfig,
  COALESCE(text,'') || ' ' || COALESCE(context,'') || ' ' || COALESCE(text_signals,''))` is written
  **regardless of `ENABLE_TEXT_SEARCH`**. Embeddings are bound as text (pgvector literal
  `'[0.1,0.2,…]'`), so the float formatting of that literal is what lands in the DB → Go must format
  float32 identically to Python's `str(list)`/numpy path (check in the retain note) or bind binary
  `pgvector.Vector`; the stored float4 values are identical either way as long as the parsed value
  is the same float32.
- **Task claim** (`:1646-2068`) and the two serialization predicates (`ops.py:91-254`): port
  verbatim; `ORDER BY created_at` has **no tiebreak** (see sec. 8).
- **Text-search arm for native** (`engine/sql/postgresql.py:450-462`):
  `ts_rank_cd(search_vector, to_tsquery('<lang>', $q)) DESC, id` with filter
  `search_vector @@ to_tsquery('<lang>', $q)`; query text = `" | ".join(tokens[:max_query_terms])`
  (`:475-488`). Page search always uses `'english'` (`:177-196`).
- **Semantic arm** inlines `min_similarity` and `fact_type` into SQL text (`:322-351`);
  `1 - (embedding <=> $e::vector) >= {min_similarity}` ORDER BY `embedding <=> $e::vector` LIMIT n.
  The per-bank partial HNSW index can be used only if the planner proves its predicate
  `fact_type = '<x>' AND bank_id = '<bank>'` from the WHERE clause. `fact_type` is a literal, but
  `bank_id` is a bind parameter, so that proof works only in a custom plan built with the value
  (asyncpg runs with `statement_cache_size=0`, i.e. unnamed statements, which are planned with the
  bound values). **pgx must not use
  cached prepared statements for these queries** (use `QueryExecModeExec`/`SimpleProtocol` or
  `CacheDescribe`), or generic plans may skip the per-bank index. Verify with EXPLAIN in phase 3.

---

## 7. Canonical schema dump and comparison (gate tooling)

```
pg_dump --schema-only --no-owner --no-privileges [-n <schema>] "$URL" \
 | sed -E '/^\\(un)?restrict /d; /^-- Dumped (from|by) /d' \
 | perl -pe 's/idx_mu_emb_(worl|expr|obsv)_[0-9a-f]{16}/idx_mu_emb_$1_<BANKUID>/g' \
 > canon.sql
```

- PG 18 `pg_dump` emits a random `\restrict <token>` / `\unrestrict` pair per dump → strip.
- Per-bank index names embed `banks.internal_id` (random) → replace with a label; better: map
  uid → bank_id via `SELECT replace(internal_id::text,'-',''), bank_id FROM banks` so the diff also
  proves each bank has exactly its 3 indexes.
- Compare with the same pg_dump major/minor (18.7 for familyclaw).
- Determinism verified: two fresh Python migrations into two databases → byte-identical dumps.
- Equality matrix for the phase-1 gate: {Python, Go} × {dim 384, 1536} × {configured schema,
  extra tenant schema} × {no bank, 1 bank, bank created then deleted}. Expected diffs: none.
- Supplementary catalog fingerprint for Go's own startup `verify` (cheaper than pg_dump, no binary):
  per table ordered `(attname, format_type(atttypid, atttypmod), attnotnull, pg_get_expr(adbin),
  attgenerated)`, plus `pg_get_constraintdef` per constraint, `pg_get_indexdef` per index (excluding
  `idx_mu_emb_*`), `md5(prosrc)` per routine. Hash and compare against an embedded expected value per
  (dim-class, configured/unconfigured).
- Runtime-DDL check on familyclaw copy: start Go with `log_statement=ddl` on the instance
  (`pg0://…?log_statement=ddl`) and assert zero DDL lines in the pg0 log after startup when the
  schema is at head.

---

## 8. Nondeterminism sources in this layer (for record/replay and exact mode)

1. **DB clock**: 35 `DEFAULT now()` columns + ~130 `now()` calls in SQL (claims, `next_retry_at <=
   NOW()`, `updated_at = now()`, retention). `now()` is the *transaction start* time, so all rows
   written in one transaction share a timestamp. Freezing only the API process (libfaketime) leaves
   these live. Either run the pg0 postgres under libfaketime too (pg0 spawns postgres as a child;
   inheriting `LD_PRELOAD`/`FAKETIME` is unverified, macOS DYLD injection unverified) or normalize
   DB-written times in the dump to "relative order + equality classes".
2. **`gen_random_uuid()`** defaults: 10 columns incl. `banks.internal_id` (→ index names),
   `async_operations.operation_id`, `entities.id`, `memory_units.id`, `mental_models.id` when not
   supplied. Dump canonicalizer: UUID → ordinal label by first appearance in a deterministic order.
3. **Identity sequences** (`mental_model_history.id`, `observation_history.id`): concurrency-dependent.
4. **Ties without tiebreak**: task claims `ORDER BY o.created_at` (`ops_postgresql.py:1747,1764,1805,
   1847,1874,1960,1969`) — ties are common because one transaction's inserts share `now()`;
   `claim_graph_maintenance_batch ORDER BY enqueued_at` (`:591-595`); `bulk_insert_entities
   RETURNING` order and `fetch_missing_entity_ids` (no ORDER BY, `:464-483`). In exact mode
   (concurrency 1) document these; do not "fix" silently.
5. **HNSW is approximate and its build is randomized** (layer assignment): per-bank partial indexes
   make semantic-arm results depend on index state. Exact mode: drop `idx_mu_emb_*` and
   `idx_mental_models_embedding*` in the test DB, or `SET enable_indexscan=off` for the semantic arm,
   so ordering is exact by distance (tie → heap order; ties are rare with real embeddings, common with
   stub embeddings — check).
6. Unnamed/custom vs generic plans (6.2) can change which index answers a query → different
   approximate results. Match asyncpg (`statement_cache_size=0`).
7. `ts_rank_cd` ties are resolved by `id` on native (already deterministic), page arm has no id
   tiebreak (`engine/sql/postgresql.py:193-196`).

---

## 9. Migration chain facts (for the catch-up loop)

- DAG (script below): 122 revisions, base `5a366d414dce`, single head `kbtok1a2b3c4`, merges
  `8c6fa6f7230b, c1d2e3f4a5b6, c2d3e4f5g6h7, c3d4e5f6g7h8, d6e7f8a9b0c1, e1f2a3b4c5d6, e5b1c7d3a902,
  h3i4j5k6l7m8, m3rg3h3ad5f6`. All 122 use `run_for_dialect`; 93 have no Oracle slot; 15 use
  `CONCURRENTLY`; 10 install routines through `execute_unless_owned`.
- Migrations read env/config at migration time (`HINDSIGHT_API_TEXT_SEARCH_EXTENSION`,
  `HINDSIGHT_API_VECTOR_EXTENSION`, pg_search tokenizer, `database_schema`), so the produced schema
  depends on config: the snapshot is valid for `vector_extension=pgvector`,
  `text_search_extension=native` only. Go must refuse other values.
- Extensions can add their own alembic trees (own head, own row in `alembic_version`,
  `extensions/loader.py:188-230`); familyclaw has none (`alembic_version` has 1 row). Go: refuse if
  `alembic_version` has more than one row.
- Monthly catch-up: write the new upstream revision's effect as hand-written SQL on top of the
  snapshot, bump the expected head, re-run the dump-equality matrix against Python of the same version.

DAG script used (run with any Python):

```python
import re,os,sys,collections
d=sys.argv[1]; revs={}
for f in sorted(os.listdir(d)):
    if not f.endswith('.py'): continue
    s=open(os.path.join(d,f)).read()
    r=re.search(r'^revision(?:: str)?\s*=\s*["\']([^"\']+)',s,re.M).group(1)
    downs=re.findall(r'["\']([^"\']+)["\']',re.search(r'^down_revision[^=]*=\s*(.+)$',s,re.M).group(1))
    revs[r]=downs
kids=collections.Counter(x for ds in revs.values() for x in ds)
print(len(revs),[r for r in revs if r not in kids],[r for r,ds in revs.items() if not ds])
```

Reproducing the canonical schema (what I ran):

```
uv venv -p 3.12 venv && uv pip install --python venv/bin/python -r <copy of hindsight-api-slim/pyproject.toml>
pg0 start --name hsgoport-schema --port 55432 -u hindsight -P hindsight -n hindsight -d /tmp/hs-schema/pgdata
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=reference/hindsight-api-slim venv/bin/python -B -c '
from hindsight_api.migrations import run_migrations_for_schemas
run_migrations_for_schemas(URL, ["public"], embedding_dimension=1536, vector_extension="pgvector",
                           text_search_extension="native", ensure_extensions=True)'
~/.pg0/installation/18.1.0/bin/pg_dump --schema-only --no-owner --no-privileges URL
```

(23 s wall for a fresh schema; a second run applies 0 revisions.)

---

## 10. Go package design and size

| Package | Responsibility | Python source | Go LOC (est.) |
|---|---|---|---|
| `internal/db/dburl` | URL normalization (`postgresql+asyncpg`→`postgresql`, `ssl`→`sslmode`), pg0 URL parsing | `db_url.py`, `pg0.py:171-244` | 120 |
| `internal/db/pg0` | exec pg0 CLI: start/info/stop, "already running" handling, retries, instance.json fallback | `pg0.py` | 200 |
| `internal/db/pool` | pgxpool setup, per-acquire session GUCs with reject cache, application_name, acquire timeout, cancel → `SELECT 1`, slow-acquire log | `engine/db/postgresql.py`, `pool_instrumentation.py`, `memory_engine.py:6685-6761` | 450 |
| `internal/db/tx` | Conn/Tx wrapper: savepoints, `BeforeCommit`, rows-affected, unnest bulk insert, JSON decode | `engine/db/base.py`, `result.py` | 300 |
| `internal/db/fq` | schema context (context.Context value), `Table`, `StoreTable`, `Routine` naming; store-table guard as package boundary | `schema_context.py`, `engine/schema.py` | 100 |
| `internal/db/schema` | embedded DDL snapshot (templated), bootstrap, verify fingerprint, advisory lock, extension placement, embedding-dimension reconcile, native text-search reconcile, routines install/drop, per-bank index create/drop with `create_index_without_queueing` | `migrations.py`, `alembic/env.py`, `_pg_extensions.py`, `_vector_index.py`, `retain/bank_utils.py:33-200`, `ops_postgresql.py:30-68,1369-1422` | 1,100 Go + ~1,700 lines SQL asset |
| `internal/db/sqlfrag` | semantic/bm25(native)/page arms, `prepare_bm25_text`, `bm25_score_gate`, serialization predicates, `MEMORY_UNIT_COLUMNS` | `engine/sql/*.py`, `ops.py:41-254` | 400 |
| `internal/store/pg/ops` | the ~45 PG ops, SQL verbatim (shared ownership with retain/recall/queue planners) | `ops_postgresql.py`, `ops.py` | 2,600 |
| `cmd/schemadump` (tool) | canonical dump + per-bank uid→bank mapping + diff; catalog fingerprint printer | new | 300 |
| tests | bootstrap/verify matrix, dimension reconcile, lock interplay, pg0 URL, SQL-fragment golden tests vs Python | new | 1,800 |
| **total** | | | **~7,400 Go** (+1.7k SQL asset) |

Storage (`engine/storage`, native bytea chunking) adds ~350 Go LOC when attachments are ported.

---

## 11. Tests / gates that prove equivalence for this area

1. **Dump equality matrix** (sec. 7) — Go bootstrap vs Python migration, empty diff.
2. **Rollback gate**: Go-bootstrapped DB → start Python 1.3.0 → log shows 0 `Running upgrade`, no
   "dimension mismatch", no "Text search mismatch"; dump unchanged.
3. **Open-as-is gate**: restore familyclaw dump into a scratch pg0 0.18.1 instance → Go starts,
   zero DDL in `log_statement=ddl`, verify fingerprint passes, `banks`/`memory_units` readable.
4. **Revision guard**: `alembic_version` ∈ {missing, head, older known, unknown, 2 rows} → bootstrap /
   ok / refuse / refuse (or allow with flag) / refuse.
5. **Dimension reconcile**: empty tables + new dim → column retyped, mm index rebuilt as
   `idx_mental_models_embedding_hnsw`, memory_units has none; non-empty → error text identical to
   Python; dim > 2000 → error identical.
6. **Concurrency**: Python and Go started at the same moment on a fresh DB → both succeed, schema
   created once (same advisory lock id 1466012922 for `public`).
7. **Per-bank indexes**: create bank → 3 indexes with Python's exact DDL (compare
   `pg_get_indexdef` against a Python-created bank); delete bank → gone; 50 parallel creates/deletes
   finish without deadlock errors escaping.
8. **Session settings**: `SHOW` each GUC on a pooled connection equals Python's; a missing GUC is
   skipped without failing acquire.
9. **SQL fragment golden tests**: render `build_semantic_arm`, `build_bm25_arm(native)`,
   `page_bm25_arm(native)`, `key/bank_serialization_sql`, `claim_tasks` statements in Python and Go for
   a grid of inputs; byte-identical text (cheap differential fuzz, level 4 of the ladder).
10. **Invariant SQL** additions from the schema: `invalidated_memory_units` FK presence per schema
    (documents the 5.3 bug), every bank has exactly 3 `idx_mu_emb_*` with matching predicate,
    `memory_units`/`documents`/`entities` rows reference an existing bank (no FK enforces it),
    `source_memory_ids` elements exist in the same bank (no FK).

---

## 12. Risks

| Risk | Sev | Mitigation |
|---|---|---|
| Go cannot open DBs at older revisions (no history) | high | refuse with instruction "run Python 1.3.0 once"; familyclaw already at head |
| Schema shape depends on history and config (mm index name by first dim, routines per configured schema, FK bug per schema order, migration-time env) | high | snapshot generated from Python runs for each variant; rules in 3.2/5.3; refuse non-default vector/text backends |
| pgx prepared-statement caching → generic plans skip per-bank partial HNSW indexes → slower or different ANN results | high | exec mode without cached prepared statements for recall SQL; EXPLAIN test |
| DB-side `now()`/`gen_random_uuid()` defeat frozen-clock replay | high | fake postgres clock too, or canonicalize DB-generated values; decide in phase 0 |
| pg0 lifecycle: Python stops pg0 on exit only if it started it; Go must start it or rely on systemd | medium | implement pg0 URL support identical to Python; systemd ExecStartPre alternative |
| Version drift pg0 0.17.0 (uv.lock) vs 0.18.1 prod (PG 18.1 vs 18.7, pgvector 0.8.5 vs 0.8.7) | medium | pin harness to 0.18.1 |
| `fsync=off` on the production pg0 (data loss on power cut) | medium | not a port bug; take `pg_dump` backups before shadow/cutover (memory note says "No backup of pg0 yet") |
| Legacy NOT NULL constraint names (PG 18) lost if DDL is re-typed | low | use pg_dump-derived DDL |
| Unquoted `fq_table` schema names | low | Go always quotes; identical for lowercase schemas |
| Upstream bug in `invalidated_mu_document_fkey` | low | replicate, record deviation |

---

## 13. Claims from the brief checked

| Claim | Brief | Actual | Evidence |
|---|---|---|---|
| Migration count | 122 | 122 | `ls alembic/versions/*.py \| wc -l` |
| Table count | 30 | 30 incl. `alembic_version` (29 app tables) | fresh DB + familyclaw `pg_stat_user_tables` |
| Dims on familyclaw | 1536 | `vector(1536)` on memory_units and mental_models | familyclaw `pg_dump --schema-only` |
| Production DB | embedded pg0 at ~/.pg0/instances/hindsight | `/home/openclaw/.pg0/instances/hindsight`, port 5432, PG 18.7.0, pg0-embedded 0.18.1 | `instance.json`, `pip show` |
| "4 alternative BM25" | 4 | vchord, pg_textsearch, pgroonga, pg_search (+ native kept) | `migrations.py:1255-1274` |
| Vector backends to drop | vchord/scann/diskann | pgvectorscale(diskann), pg_diskann alias, vchord, scann | `_vector_index.py:16-21` |
| "9 migrations in 30 days" | 9 | 6 files added with author date ≥ 2026-10-27 (kbtok1a2b3c4, 300fe58170e9, k7b1c2d3e4f5, 05867433a58c, d3e8a1f5c7b2, d3f8a1c6e9b2); not reproduced | `git log --diff-filter=A --format=%ad` on versions/ |
| ENABLE_TEXT_SEARCH=false, reranking off | yes | `HINDSIGHT_API_ENABLE_TEXT_SEARCH=false`, `ENABLE_RERANKING=false` (provider flashrank configured) | familyclaw env file |
| "no cross-tenant-schema refs" invariant | – | all FKs are schema-local by construction; routines are the only cross-schema code | dump |
| "vector dims == 1536" invariant | – | enforced by column typmod for memory_units/mental_models; kb tables untyped | dump |
| "temporal link weight in [0.3,1]" | – | schema enforces only `weight ∈ [0,1]` (CHECK); 0.3 floor is app logic, not schema | `memory_links_weight_check` |
| "processing tasks have worker_id+claimed_at" | – | not enforced by schema (only status CHECK); set together by `mark_operations_processing` | `ops_postgresql.py:2051-2068` |

## 14. Open questions

- Can libfaketime be injected into pg0's postgres (Linux `LD_PRELOAD` through `pg0 start`; macOS
  DYLD on `~/.pg0/installation/*/bin/postgres`)? Untested.
- Should Go keep `HINDSIGHT_API_DATABASE_SCHEMA` ≠ public and multi-tenant extensions at all for v1?
  System tests need multiple schemas via `DATABASE_SCHEMA`; real multi-tenant extensions are out of scope.
- `VECTOR_INDEX_MIN_ROWS>0` (lazy per-bank indexes + `vector_index_maintenance` op): port or reject?
- Is the exact pgvector text format of bound embeddings relevant (stored float4 identical either way)?
  Owned by the retain note.
- Who owns runtime DDL for knowledge banks (`kb_passages` dimension pinning) when that feature lands?
