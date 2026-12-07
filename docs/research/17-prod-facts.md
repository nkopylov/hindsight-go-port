# 17. Production facts (familyclaw), collected 2026-12-03

Read-only collection. Nothing was written, restarted or installed on the server. SQL ran with
`PGOPTIONS="-c default_transaction_read_only=on"` inside `BEGIN READ ONLY … ROLLBACK`
(`SHOW transaction_read_only` → `on`). Secrets are shown as `<set>`. Personal values from
`retain_params.metadata` (chat names, user ids) are left out on purpose.

SSH prefix used for every command below (abbreviated as `$SSH`):
`ssh -o BatchMode=yes -o IdentityAgent=/var/run/com.apple.launchd.<id>/Listeners familyclaw '…'`
psql prefix (abbreviated as `$PSQL`):
`PGPASSWORD=hindsight PGOPTIONS="-c default_transaction_read_only=on" /home/openclaw/.pg0/installation/18.7.0/bin/psql -X -h 127.0.0.1 -p 5432 -U hindsight -d hindsight`
(SQL files piped on stdin; pg0 default credentials from `pg0.py:14-16`, see 03-schema-db.md §3.4).

## Facts that change the plan (summary)

| # | Fact | Consequence for the plan |
|---|------|--------------------------|
| F1 | Prod Python deps are **not** the `uv.lock` pins: fastapi 0.165.0 (lock 0.136.3), starlette 1.10.0 (1.3.1), pydantic 2.14.4 (2.12.5), **fastmcp 4.2.6 (3.4.11), mcp 2.3.0 (1.30.0)**, openai 3.60.0 (2.24.0), dateparser 1.5.1 (1.5.0), uvicorn 0.54.0 (0.38.0), pg0-embedded 0.18.1 (0.17.0), Python 3.12.3. Installed with `pip`, no lock. | The phase-0 reference venv must be built from the prod freeze (Appendix A as a constraints file), not from `uv.lock`. Goldens made from the lock env (422 shapes, OpenAPI, MCP tool schemas in 02-mcp-goldens) must be regenerated or diffed against a prod-pinned env; fastmcp/mcp are a major version apart. |
| F2 | Only 11 env vars were set on 2026-12-03 (12 since 2026-12-04, see §1). Everything else is default: no tenant extension / API key (no auth), BASE_PATH "", WORKERS 1, MCP enabled stateful at `/mcp`, no MCP auth token, QUERY_ANALYZER_LANGUAGES unset until 2026-12-04 (= all ~205 dateparser locales; `en,ru,de` since then, Q1), LLM_TRACE on with 1-day retention, decision model provider `none`, STRICT_SCHEMA false, SEND_BANK_AS_USER false, VECTOR_INDEX_MIN_ROWS 0, consolidation parallelism 4. | API-key auth is not on the prod path (can move later). D7 (en,ru,de analyzer) was a real behaviour change for prod; the user made it on prod on 2026-12-04 (Q1), so prod now matches the reference (H-2). Decision-model `*_use_decision_model=true` in bank config is inert (provider `none`): D9 drop is safe. |
| F3 | Bank `family` config row is `{}` (all defaults; no mission, no memory_defense, `retain_extraction_mode=concise`, `retain_chunk_size=3000`, `entity_labels=null`, `enable_text_search=false` and `enable_reranking=false` from env). | Only default config paths are exercised in prod. |
| F4 | **Every non-observation unit has a semantic self-link** (45/45: 43 world + 2 experience, weight 1.0, `from_unit_id = to_unit_id`). Non-self semantic links: 14. | Invariant "no self-links" fails on the original. Per D12: replicate faithfully, list as fix candidate; the invariant must exclude `link_type='semantic'` self-links (or assert exactly one per unit). |
| F5 | Retain from Hermes sends `observation_scopes: "shared"` and `event_date` with `+01:00` offset, plus string-valued metadata; one document was extended in append mode (updated_at > created_at). 5 world units carry `observation_scopes = "shared"`. | Observation scopes ("shared") and append mode are on the prod critical path (D10), not optional. |
| F6 | Traffic is tiny: 66 recalls since 2026-11-26 (33 on day 1, then 3–5/day, now mostly cron-job prompts), **0 reflect calls ever**, last retain 2026-11-28 20:31 (8 retain ops total). Recent recalls return **0 results** (`semantic=0`): long cron prompts fall under `semantic_min_similarity=0.3`. | Phase-6 shadow on organic traffic gives ~3–5 mostly empty recalls/day: not enough for a "top-10 match ≥ 95%" gate in 1–2 weeks. Shadow needs a replayed/synthetic query set against the copied bank; reflect is not on the observed prod path. |
| F7 | No access logs (uvicorn access log not in journal); `/metrics` exists (Prometheus format, `hindsight_*` + `http_server_*` + `process_*`) but **nothing scrapes it** (no Prometheus/Grafana/agent; port 8888 is bound to 127.0.0.1; tailscale serve only proxies 9119). | Metric names need not be preserved; `/metrics` can be a later/low-fidelity item. Shadow must capture its own traffic (mirroring proxy), journal has no request log. |
| F8 | `llm_requests` holds only the last 24 h (3 rows, all `recall/embedding_query`); note 03 saw 96 rows on 2026-11-27. | Past LLM prompts/replies of prod are gone; the corpus must be re-recorded through the proxy, not mined from `llm_requests`. |
| F9 | Queue invariants I1, I2, I5–I9 all hold (0 rows). All 27 ops `completed`; completed rows keep `worker_id`/`claimed_at` (19/19 owned types), `batch_retain` parents have no payload and no worker. `schemas_with_pending_work()` is **not installed**; single schema `public`. | I2 as written (pending only) is fine; do not extend it to completed rows. Per-schema EXISTS poll path is the one prod uses. |
| F10 | RSS of hindsight 459 MB (RssAnon 388 MB), onnxruntime + tokenizers loaded although reranking is off; pg0 ~230 MB total; host available 2.0 GB of 3.8 GB, swap 1 MB used of 2 GB. | Running a Go shadow next to Python on familyclaw is memory-feasible (budget ~2 GB). |

---

## 1. Hindsight env file

Command: `$SSH 'awk -F= … /home/openclaw/.hindsight-server/env'` (prints NAME=value, replaces values of names
matching KEY|TOKEN|SECRET|PASSWORD and any URL with credentials by `<set>`); cross-checked with
`tr "\0" "\n" < /proc/<pid>/environ | cut -d= -f1` (same names, nothing else from systemd). Unit:
`systemctl cat hindsight` → `EnvironmentFile=/home/openclaw/.hindsight-server/env`,
`ExecStart=…/venv/bin/hindsight-api`, `MemoryHigh=1300M`, `MemoryMax=1600M`, `User=openclaw`.

| Variable | Value |
|---|---|
| HINDSIGHT_API_HOST | 127.0.0.1 |
| HINDSIGHT_API_PORT | 8888 |
| HINDSIGHT_API_LLM_PROVIDER | openrouter |
| HINDSIGHT_API_LLM_API_KEY | `<set>` |
| HINDSIGHT_API_LLM_MODEL | openai/gpt-6-luna |
| HINDSIGHT_API_EMBEDDINGS_PROVIDER | openrouter |
| HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL | openai/text-embedding-3-small |
| HINDSIGHT_API_RERANKER_PROVIDER | flashrank |
| HINDSIGHT_API_ENABLE_RERANKING | false |
| HINDSIGHT_API_ENABLE_TEXT_SEARCH | false |
| HF_HOME (not HINDSIGHT_*) | /home/openclaw/.hindsight-server/hf-cache (directory does not exist) |
| HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES | en,ru,de — added 2026-12-04 16:31 UTC (Q1, user decision); not set when this note was collected |

Since 2026-12-04 16:31 UTC the env file has 12 variables: the 11 above plus `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES`.

Not set → defaults from `reference/hindsight-api-slim/hindsight_api/config.py`:

| Setting | Effective value | Source |
|---|---|---|
| LLM base URL | OpenRouter default `https://openrouter.ai/api/v1` (journal: `POST https://openrouter.ai/api/v1/chat/completions`, `/embeddings`) | journal |
| Embedding dimensions | auto-detected 1536 (column `vector(1536)`, all 119 rows `vector_dims=1536`) | DB |
| ENABLE_TEXT_SEARCH | false (env); recall log still prints `bm25=0` arm | env, journal |
| ENABLE_RERANKING / RERANKER_PROVIDER | false / flashrank; log shows `Reranking [rrf-passthrough]` | env, journal |
| QUERY_ANALYZER_LANGUAGES | until 2026-12-04: unset → `None` → all dateparser locales; since 2026-12-04 16:31 UTC set to `en,ru,de` (table above) | config.py:5152-5156 |
| TENANT_EXTENSION / TENANT_API_KEY | unset → no auth | env |
| DECISION_MODEL_* | unset → provider `none` (config.py:1815) | default |
| LLM_TRACE_ENABLED / RETENTION_DAYS / MAX_CHARS | true / 1 / 50000 (config.py:2503-2507); `/v1/version` reports `llm_trace: true`; journal: `Retention sweep public.llm_requests: DELETE N` hourly | default |
| LLM_STRICT_SCHEMA | false (config.py:1386) | default |
| LLM_SEND_BANK_AS_USER | false (config.py:1443) | default |
| DEFAULT_BANK_TEMPLATE | None | default |
| MEMORY_DEFENSE | none at server level; bank `memory_defense: null` | GET bank config |
| VECTOR_INDEX_MIN_ROWS | 0 (per-bank HNSW indexes exist: 3, all valid) | default, DB |
| WORKERS | 1; worker enabled, slots 10 (`[WORKER_STATS] slots=0/10 reserved consolidation=0/2 shared=0/8`) | default, journal |
| BASE_PATH | "" | default |
| MCP | enabled, stateful (`stateless_http=False`), at `/mcp/`, all tools, no auth token, no instructions | journal, default |
| observation_scopes | DEFAULT_OBSERVATION_SCOPES unset; bank `default_observation_scopes: null`; client sends `"shared"` per retain | DB |
| consolidation parallelism | `consolidation_llm_parallelism: 4`, `consolidation_llm_batch_size: 8`, `consolidation_max_memories_per_round: 100` | GET bank config |
| GZIP_MIN_SIZE | 1024 | default |
| AUDIT_LOG | off (`/v1/version` features `audit_log: false`) | default |
| OPERATION_RETENTION_DAYS | 0 (all 27 ops since 2026-11-26 kept) | default, DB |
| semantic_min_similarity | 0.3 (config.py:1565) | default |
| Database | `HINDSIGHT_API_DATABASE_URL` unset → `pg0`; pg0 CLI starts postgres with `-F` (fsync off), shared_buffers 256MB, work_mem 64MB, TimeZone UTC | ps, pg_settings |

`GET /v1/version` (`$SSH 'curl -s http://127.0.0.1:8888/v1/version'`):
`{"api_version":"1.3.0","features":{"observations":true,"mcp":true,"worker":true,"bank_config_api":true,"bank_llm_health":false,"file_upload_api":true,"document_export_api":true,"document_import_api":true,"knowledge_banks":true,"audit_log":false,"llm_trace":true,"store_document_text":true}}`

## 2. Versions

Commands: `$SSH 'V=/home/openclaw/.hindsight-server/venv; $V/bin/python3 -V; cat $V/pyvenv.cfg; PYTHONDONTWRITEBYTECODE=1 $V/bin/python3 -m pip freeze'`.

Hindsight venv: Python **3.12.3** (`/usr/bin/python3.12`, plain `python3 -m venv`, pip 26.3), 187 packages.

| Package | Prod | `reference/uv.lock` |
|---|---|---|
| hindsight-api-slim | 1.3.0 | (source) |
| fastapi | 0.165.0 | 0.136.3 |
| starlette | 1.10.0 | 1.3.1 |
| pydantic / pydantic_core | 2.14.4 / 2.50.5 | 2.12.5 / 2.41.5 |
| fastmcp (+ fastmcp-slim) | 4.2.6 | 3.4.11 |
| mcp (+ mcp-types) | 2.3.0 | 1.30.0 |
| dateparser | 1.5.1 | 1.5.0 |
| toktok-rs | 0.5.0 | 0.5.0 |
| tiktoken | 0.14.0 | 0.12.0 |
| openai | 3.60.0 | 2.24.0 |
| asyncpg | 0.32.0 | 0.32.0 |
| uvicorn | 0.54.0 | 0.38.0 |
| pg0-embedded | 0.18.1 (PG 18.7, pgvector 0.8.7) | 0.17.0 |
| regex | 2026.11.25 | 2026.9.3 |
| litellm | 1.111.0 | 1.104.0 |
| FlashRank / onnxruntime | 0.2.10 / 1.32.0 (loaded in process) | — |

Full freeze: Appendix A.

Hermes side (commands: `find / -xdev -name "hindsight_client*"`, `ls site-packages | grep hindsight`,
`cat ~/.hermes/plugins/hindsight/plugin.yaml`, python json dump of config with key redaction):

| Item | Value |
|---|---|
| Hermes package env | `/home/openclaw/.hermes/installs/…/environments/…/venv`, Python 3.14.9 |
| hindsight-client | **1.3.0** (also hindsight-embed 1.3.0, unused in local_external mode) |
| Plugin | `~/.hermes/plugins/hindsight`, `plugin.yaml version: 1.2.4`, pyproject requires `hindsight-client>=0.10.1,<2` |
| `~/.hermes/hindsight/config.json` | `{"mode":"local_external","api_url":"http://127.0.0.1:8888","bank_id":"family","timeout":60,"recall_budget":"mid","recall_types":"observation,world","recall_indicator":false,"retain_indicator":false}` (no keys present) |

Plugin 1.2.4 client calls (`grep -o "client\.[a-z_.]*(" __init__.py embedded.py setup.py | sort | uniq -c`):
`arecall` (query, budget, max_tokens=4096 default, types; tags/min_scores only if configured — not configured),
`areflect` (1 call site; never observed in prod logs), `aretain_batch` (document_id, context, tags `kind:id`,
update_mode incl. `append`, retain_async, metadata, event timestamp),
`operations.get_operation_status`, `operations.retry_operation`, plus raw version probe
`/v1/version` → `/version` → `/api/version`. No bank create/config calls.

## 3. DB shape

Commands: `$SSH "$PSQL" < prod-q1.sql`, `< prod-q2.sql`, `< prod-q3.sql` (all `BEGIN READ ONLY … ROLLBACK`).
Alembic head `kbtok1a2b3c4`. Only schema `public`. DB size 15 MB. One bank (`family`, kind `memory`).

### 3.1 Row counts (exact `count(*)`)

| Table | Rows | Table | Rows |
|---|---|---|---|
| banks | 1 | audit_log | 0 |
| memory_units | 119 (all `family`) | invalidated_memory_units | 0 |
| memory_links | 571 | mental_models / mental_model_history | 0 / 0 |
| entities | 92 | directives | 0 |
| unit_entities | 159 | knowledge_pages | 0 |
| entity_cooccurrences | 222 | webhooks | 0 |
| documents | 5 | attachments / file_storage | 0 / 0 |
| chunks | 38 | bank_aliases | 0 |
| async_operations | 27 | bank_stats_cache | 0 |
| observation_history | 18 | entity_maintenance_queue / graph_maintenance_queue | 0 / 0 |
| llm_requests | 3 | kb_* (5 tables) | 0 |
| alembic_version | 1 | | |

### 3.2 memory_units by fact_type

| fact_type | n | embedded (1536) | consolidated_at set | observation_scopes set | tagged | document_id NULL | text_signals | proof_count | avg sources |
|---|---|---|---|---|---|---|---|---|---|
| world | 43 | 43 | 43 | 5 (`"shared"`) | 43 | 0 | 43 | 1 | 0 |
| experience | 2 | 2 | 2 | 2 | 2 | 0 | 2 | 1 | 0 |
| observation | 74 | 74 | 0 | 0 | 59 | 74 | 0 | 1–3 | 1.26 |

Tag kinds (`split_part(tag,':',1)`): builtin-memory 98, seed 97, session 5, and single tags. No `edited_at`, no `consolidation_failed_at`.

### 3.3 Bank config

`banks.config` = `{}`; `disposition` = default `{"empathy":3,"literalism":3,"skepticism":3}`; mission empty;
`last_consolidated_at` NULL. Resolved config (`curl -s http://127.0.0.1:8888/v1/default/banks/family/config`, `overrides: {}`), relevant fields:

| Field | Value | Field | Value |
|---|---|---|---|
| retain_extraction_mode | concise | retain_chunk_size | 3000 |
| retain_structured_chunk_size | null | retain_chunk_batch_size | 100 |
| retain_custom_instructions / retain_mission | null / null | retain_strategies / retain_default_strategy | null / null |
| entity_labels | null | entities_allow_free_form | true |
| enable_text_search / enable_reranking | false / false | enable_graph_retrieval / enable_temporal_retrieval | true / true |
| enable_observations / enable_auto_consolidation | true / true | memory_defense | null |
| recall_budget_function | fixed (low 100 / mid 300 / high 1000) | recall_max_tokens (server default) | 2048 (client sends 4096) |
| recall_include_chunks / recall_chunks_max_tokens | true / 1000 | recall_prefer_observations | false |
| consolidation_llm_parallelism / batch_size | 4 / 8 | consolidation_source_facts_max_tokens | 4096 (per obs 256) |
| *_use_decision_model (consolidation, reflect, MM) | true (inert: provider none) | default_timezone | UTC |
| default_observation_scopes / observation_scope_limits | null / null | max_observations_per_scope | -1 |
| store_document_text | true | audit_log_enabled | false |
| mcp_enabled_tools / mcp_server_instructions | null / null | knowledge_banks | null |

### 3.4 Links

| link_type | n | self-links | weight min–max | entity_id set |
|---|---|---|---|---|
| semantic | 59 | **45** (43 world, 2 experience; weight 1.0) | 0.702–1.0 (non-self 0.702–0.866) | 0 |
| temporal | 511 | 0 | 0.3–1.0 | 0 |
| caused_by | 1 | 0 | 1.0 | 0 |

No `entity` links at all; observations have no links. Every world/experience unit has exactly one semantic self-link.

### 3.5 Documents and chunks

| doc (shape) | len | chunks | units | retain_params |
|---|---|---|---|---|
| seed (UUID id), 2026-11-26 | 3489 | **34** | 38 | `{}` |
| session id `YYYYMMDD_HHMMSS_hex`, appended (updated 3 h later) | 2226 | 1 | 3 | metadata, event_date (+01:00), observation_scopes "shared" |
| UUID id ×2, session-id ×1 (2026-11-27/28) | 61–246 | 1 each | 1–2 | same keys + turn_index, retained_at, message_count (all strings) |

Only one document has more than one chunk (the seed, 34 chunks from 3489 chars, so chunking split by turn/line, not by size). Max chunk 2226 chars, avg 164. `retain_params` keys seen: `context, event_date, observation_scopes, metadata`.

### 3.6 async_operations

| operation_type | status | n | task_payload NULL | worker_id set | errors | max retry |
|---|---|---|---|---|---|---|
| batch_retain | completed | 8 | 8 | 0 | 0 | 0 |
| retain | completed | 8 | 0 | 8 | 0 | 0 |
| consolidation | completed | 8 | 0 | 8 | 0 | 0 |
| graph_maintenance | completed | 3 | 0 | 3 | 0 | 0 |

Range 2026-11-26 19:07 → 2026-11-28 20:31. `result_metadata` keys: num_sub_batches, facts_committed, extraction_errors_count, total_tokens, document_id, document_events, facts_committed_document_ids, total_sub_batches, is_parent, unit_ids_count, document_ids, items_count, parent_operation_id, progress, sub_batch_index.

### 3.7 Invariants (07-queue-worker.md §12 and brief level 6)

| Check | Rows |
|---|---|
| I1 processing owned | 0 |
| I2 pending not owned | 0 |
| I5 payload-less never processing | 0 |
| I6 completed has completed_at, no error | 0 |
| I7 retry_count ≥ 0 | 0 |
| I8 child → same-bank parent | 0 |
| I9 no stranded batch parent | 0 |
| observation sources exist, same bank | 0 |
| link ends exist / same bank | 0 / 0 |
| temporal weight outside [0.3,1] | 0 |
| observation proof_count ≠ cardinality(source_memory_ids) | 0 |
| **no self-links** | **45 (fails)** |
| vector dims = 1536 | all 119 |

(I3/I4 are snapshot checks of `processing` rows; nothing is processing.)

### 3.8 Routines

`SELECT count(*) FROM pg_proc WHERE proname='schemas_with_pending_work'` → **0** (not installed).
Hindsight functions present in `public`: `banks_needing_consolidation`, `banks_with_attachments_in_window`,
`mental_models_with_cron`, `schemas_with_expired_operations`, `schemas_with_expired_rows` (plus pgvector/pg_trgm/btree_gin).

### 3.9 llm_requests

3 rows, all `operation=recall, scope=embedding_query, provider=openai, model=openai/text-embedding-3-small`, from the last 24 h. Older rows were removed by the hourly retention sweep.

## 4. Is /metrics scraped?

Commands: `systemctl list-units --type=service --all | grep -iE "prom|grafana|alloy|telegraf|otel|netdata|node.exporter|victoria|datadog"`, `ps -eo user,cmd | grep …`, `docker ps` (not installed), `ss -ltnp`, `tailscale serve status`, `journalctl -u hindsight --since -7d | grep -c "GET /metrics"`, `curl -s http://127.0.0.1:8888/metrics`.

**No.** No scraper service, process or container; hindsight listens on 127.0.0.1:8888 only; tailscale serve proxies only `127.0.0.1:9119` (Hermes dashboard). `/metrics` answers 200 (~120 KB) with families `hindsight_db_pool_*`, `hindsight_http_*`, `hindsight_llm_*`, `hindsight_operation_*`, `hindsight_recall_phase_duration_seconds`, `hindsight_process_*`, `http_server_*`, `process_*`, `python_*`, `target_info`. Uvicorn access logging is not in the journal, so there is no per-route request log either.

## 5. Memory

Commands: `ps -o pid,rss,vsz,etime,cmd -p $(systemctl show -p MainPID --value hindsight)`, `grep -E "VmRSS|VmHWM|RssAnon|RssFile|VmSwap" /proc/<pid>/status`, `systemctl show hindsight -p MemoryCurrent -p MemoryPeak -p NRestarts`, `free -m`, `grep .so /proc/<pid>/maps`.

| Item | Value |
|---|---|
| hindsight-api RSS | 459 MB (VmRSS 469520 kB = HWM; RssAnon 388 MB, RssFile 71 MB), swap 0, uptime 1d13h (started 2026-12-02 06:08) |
| cgroup MemoryCurrent / Peak | 443 MiB / 447 MiB (limits High 1300M, Max 1600M), NRestarts 0 |
| native libs loaded | onnxruntime, tokenizers, toktok, pydantic_core, orjson, regex (onnxruntime/flashrank import despite reranking off) |
| pg0 postgres | postmaster 36 MB + 5 idle backends 18–29 MB + aux ≈ 230 MB total |
| host (`free -m`) | total 3814 MB, used 1776, free 390, buff/cache 1975, **available 2038**; swap 2047 MB, 1 MB used |

## 6. Activity (journal, since 2026-11-26)

Command: `journalctl -u hindsight --since 2026-11-26 -o short-iso | grep "RRF merge" | cut -c1-10 | uniq -c` and grep for `reflect`, `Parallel retrieval`.

| Day | recalls |
|---|---|
| 11-26 | 33 (setup/testing) |
| 11-27 | 10 |
| 11-28 … 12-03 | 4, 4, 5, 4, 3, 3 |

Reflect: 0 calls (only alembic lines mention it). Recalls on 12-03 are cron prompts (`[IMPORTANT: You are running as a scheduled cron jo…`, budget=300, max_tokens=4096) and return 0 facts. Journal also shows startup failures on 2026-11-26 setup (`flashrank is required…`, `CannotConnectNowError`) — none since.

## Appendix A. pip freeze of /home/openclaw/.hindsight-server/venv (Python 3.12.3)

```
agent-detector==2.0.0 aiofile==3.12.3 aiohappyeyeballs==2.7.1 aiohttp==3.14.5 aiosignal==1.4.0 alembic==1.20.1
annotated-doc==0.0.7 annotated-types==0.8.0 anthropic==2.14.0 anyio==4.16.0 asgiref==3.13.0 asyncpg==0.32.0
attrs==26.1.0 Authlib==1.9.10 beartype==0.23.1 beautifulsoup4==4.15.0 boto3==1.44.12 botocore==1.44.12
cachetools==8.0.3 caio==0.12.10 certifi==2026.11.20 cffi==2.1.1 charset-normalizer==3.5.3 claude-agent-sdk==0.2.189
click==8.5.1 cobble==0.1.4 cohere==7.3.2 croniter==7.0.0 cryptography==50.0.2 cyclopts==5.5.3 dateparser==1.5.1
defusedxml==0.7.1 detect-installer==0.2.1 distro==1.9.0 dnspython==2.9.2 docstring_parser==0.18.0
email-validator==2.4.0 et_xmlfile==2.0.0 exceptiongroup==1.3.2 fastapi==0.165.0 fastapi-cli==0.0.34
fastapi-cloud-cli==0.28.1 fastar==0.12.0 fastavro==1.13.1 fastmcp==4.2.6 fastmcp-slim==4.2.6 fastuuid==0.14.0
filelock==4.3.1 FlashRank==0.2.10 flatbuffers==25.12.19 frozenlist==1.8.0 fsspec==2026.9.0 github-copilot-sdk==1.0.35
google-auth==2.63.1 google-genai==3.6.1 googleapis-common-protos==1.76.0 greenlet==3.3.2 griffelib==2.4.1 h11==0.16.0
h2==4.4.1 hf-xet==1.8.0 hindsight-api-slim==1.3.0 hpack==4.2.0 httpcore==1.0.9 httpcore2==2.16.2 httptools==0.9.0
httpx==0.29.0 httpx2==2.16.2 huggingface_hub==2.5.0 hyperframe==6.1.0 idna==3.20 importlib_metadata==8.9.0
Jinja2==3.1.6 jiter==0.19.0 jmespath==1.1.0 joserfc==1.8.0 json_repair==0.64.9 jsonref==1.1.0 jsonschema==4.26.0
jsonschema-path==0.5.0 jsonschema-specifications==2025.9.1 litellm==1.111.0 lxml==6.1.3 magika==1.0.3 Mako==1.4.3
mammoth==1.13.0 markdown-it-py==4.3.0 markdownify==1.2.4 markitdown==0.1.9 MarkupSafe==3.0.4 mcp==2.3.0
mcp-types==2.3.0 mdurl==0.1.2 multidict==7.2.1 numpy==2.5.5 obstore==0.12.1 onnxruntime==1.32.0 openai==3.60.0
openapi-pydantic==0.6.0 openpyxl==3.1.5 opentelemetry-api==1.45.2 opentelemetry-exporter-http-transport==0.66b2
opentelemetry-exporter-otlp-common==0.66b2 opentelemetry-exporter-otlp-proto-common==1.45.2
opentelemetry-exporter-otlp-proto-http==1.45.2 opentelemetry-exporter-prometheus==0.66b2
opentelemetry-instrumentation==0.66b2 opentelemetry-instrumentation-asgi==0.66b2
opentelemetry-instrumentation-fastapi==0.66b2 opentelemetry-proto==1.45.2 opentelemetry-sdk==1.45.2
opentelemetry-semantic-conventions==0.66b2 opentelemetry-util-http==0.66b2 orjson==3.13.0 packaging==26.4 pandas==3.1.1
pathable==0.6.0 pdfminer.six==20260107 pdfplumber==0.11.11 pg0-embedded==0.18.1 pgvector==0.5.1 pillow==13.0.0
platformdirs==4.14.8 prometheus_client==0.26.0 propcache==0.5.4 protobuf==7.36.2 psycopg2-binary==2.9.13
py-key-value-aio==0.5.0 pyasn1==0.6.5 pyasn1_modules==0.4.2 pycparser==3.12 pydantic==2.14.4
pydantic-extra-types==2.11.1 pydantic-settings==2.16.3 pydantic_core==2.50.5 Pygments==2.21.0 PyJWT==2.15.1
pypdfium2==5.15.2 pyperclip==1.11.0 python-dateutil==2.9.0.post0 python-dotenv==1.2.4 python-multipart==0.0.34
python-pptx==1.0.2 pytz==2026.6 PyYAML==6.0.4 referencing==0.37.0 regex==2026.11.25 requests==2.34.2 rich==15.0.0
rich-rst==2.2.0 rich-toolkit==0.20.6 rignore==0.8.1 rpds-py==2026.9.1 s3transfer==0.19.3 safetensors==0.8.0
sentry-sdk==3.0.1 shellingham==1.5.4 six==1.17.0 sniffio==1.3.1 soupsieve==4.1.3 SQLAlchemy==2.0.58
sse-starlette==3.7.1 starlette==1.10.0 tenacity==9.1.4 tiktoken==0.14.0 tokenizers==0.23.3 toktok-rs==0.5.0
tqdm==4.70.1 transformers==5.24.1 truststore==0.10.5 typer==0.29.3 types-requests==2.33.0.20261030
typing-inspection==0.4.5 typing_extensions==4.16.0 tzlocal==5.4.5 uncalled-for==0.6.2 urllib3==2.8.0 uvicorn==0.54.0
uvloop==0.23.0 watchfiles==1.3.0 websockets==17.4 wrapt==2.5.2 wsproto==1.3.2 xlrd==2.0.2 xlsxwriter==3.3.4
yarl==1.25.1 zipp==4.1.2
```
