# Phase 2 — Retain (Hindsight 1.3.0 → Go)

Status: planner's plan, 2026-12-03. References like `04 §8.3` mean `docs/research/04-retain.md`, section 8.3;
`17 F4` means fact F4 from `docs/research/17-prod-facts.md`.

## 1. Goal and scope of the phase

Goal: the Go server writes memory (`POST /v1/default/banks/{bank_id}/memories`, sync and async, replace and append)
so that, after replaying the recorded LLM and embedding responses, the canonical DB dump matches the Python 1.3.0 dump
on the whole corpus of the phase. This is the Hermes 1.2.4 prod path: retain async + append, `observation_scopes: "shared"`,
`event_date` with an offset (17 F5, 15 §6).

### 1.1 In scope

| Block | What exactly | Notes |
|---|---|---|
| Retain entry | HTTP handler `POST …/memories` (validators `MemoryItem`/`RetainRequest`, grouping by strategy, responses and codes 400/409/422/503), `retain_batch_async`, the sub-batch splitter `_iter_raw_sub_batches`, `_split_contents_into_async_children`, retry on `ConcurrentAppendConflict` | 01 §4.1, §4.7; 10 §9; 12 §6.2 |
| Async retain | `submit_async_retain` (parent `batch_retain` + children `retain`, idempotent `operation_id`), **minimal worker** (see 1.3), append folding at claim (`fold.py`) | 07 §2.2, §3.5–3.7, §4.4–4.5; 12 §6.2 |
| Chunking and tokens | `iter_chunks`/`chunk_text` (code points, recursive splitter, JSON dialogues, JSONL), splitting on `OutputTooLongError`, neighbor context, `compute_chunk_hash`, `build_chunk_id`; the o200k_base tokenizer from phase 0 | 04 §3; 15 §1 |
| Fact extraction | all modes (`concise` by default, `verbose`, `verbatim`, `custom`, `chunks` without LLM), causal on/off, optional dims, ISO pattern, entity labels; soft schema (schema text in the system prompt, `json_object`) and strict (`json_schema`); retry and re-ask loop (`_ENVELOPE_CORRECTION`, `_shape_repair_message`); lenient response parsing; time offsets `i·0.01 s` | 04 §4; 09 §2.1, §3; 08 §2.3–2.4, §3.2, §8 |
| Providers | the `LLMProvider` wrapper (semaphore with a fair queue, sanitization, re-ask), OpenAI-compatible (openrouter, openai, groq, ollama `/v1`), Anthropic, Gemini, **MockLLM — an exact port**, `none`; openai/openrouter embeddings (base64 float32, token truncation, dimension check); `llm_requests` (call tracing) | 08 §2–5, §7, §9, §10 |
| Entities | intake/normalization, pg_trgm trigram probe (≤200 candidates), scoring `0.5·SequenceMatcher + 0.3·cooccurrence + 0.2·recency ≥ 0.6`, clustering within a batch, insert/reassert, `unit_entities`, cooccurrence, stats reset after commit | 04 §6 |
| Links | temporal (neighbors from the DB + within the batch + cap 20), causal, semantic: a final ANN pass (top-20, ≥0.7) in the streaming path and ANN + an in-batch matrix in the delta path; semantic self-links are reproduced (17 F4) | 04 §8 |
| Append and delta | append merge/CAS, stale check, recovery, positional chunk diff, metadata-only path, `reprocess_document` | 04 §9 |
| Side writes | `documents`, `chunks`, `memory_units` (+`text_signals`, `search_vector`), `async_operations.result_metadata` (document_ids, facts_committed*, outcome, `document_events`), the outbox row `retain.completed` in the same transaction, the `graph_maintenance` task (relink + entity prune) | 04 §7, §8.6; 10 §6–7; 16 §5–6 |
| Memory defense | `parse_policy` (if not done in phase 1), the `screen()` call site in the pipeline, the regex editor (46 patterns, Luhn, UUID guard), 422 `MemoryDefenseAllBlockedError` | 16 §8 |
| Related endpoints | `POST …/prompts/preview` and `POST …/memories/dry-run-extract` — use the same prompt builders and are a cheap source of goldens | 09 §1; 01 §3 |
| Handed over by phase 1 | `PATCH /memories/{id}` (`update_memory_unit`: edit/invalidate/reason/revert, entity resolution outside the transaction, re-embedding, SQL `apply_edit`) and the route `POST /documents/{id}/reprocess` (`content_dict` from `retain_params`, `submit_async_retain` with `force_reextract`) — task P2.30b | 11 §2.5, §2.7; phase 1 "Out of scope" |
| Startup probes | `verify_connection` ("Say 'ok'") with `SKIP_LLM_VERIFICATION=false` and the startup embedding probe `input:["test"]` — part of the "server start" step in the request comparison | 09 §2.5 P.PROBE; phase 0 C5 |

### 1.2 Out of scope

- Consolidation and observations (phase 4). In the phase 2 recordings auto-consolidation is off via the harness profile
  (`HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false`, `config.py:1070`); in phase 4 the same corpus is re-recorded
  with consolidation on, and the keys of the retain requests do not change (mode `replay-or-record`, 14 §7.5).
- The full worker: retries/defer, crash recovery, wall-clock ceilings, reserved pools beyond
  the trivial case, the scheduler (`MaintenanceLoop`), webhook delivery, the cancel/retry API (phase 4, 07 §4–§9).
- Recall (phase 3): ANN in retain is only the link-building SQL.
- The providers' Batch API (`retain_batch_enabled`, FX:3025–3615), attachments/placeholders, store-owned paths
  (~1000 lines of ORC), Oracle, `"full"` entity lookup, multi-LLM chains, the `fact_filter`/`llm_request` extensions
  (04 §1, §12; 08 §6, §13; D9).
- Ollama native `/api/chat` (08 §3.3) — only `/v1` (default decision, see §6).
- `CoalescingEmbedder` is not ported (decision, §6 line P2-DV-2).

### 1.3 Worker decision: phase 2 needs a minimal worker

Hermes writes async only (`retain_async`, 17 §2), and the dump compares `async_operations` in full (14 §8.1).
Without a worker neither the prod path, nor append fold, nor `graph_maintenance` (which retain enqueues after
every replace/delta, 04 §8.6) can be checked. So phase 2 builds a subset of `internal/queue` + `internal/worker`:
`_submit_async_operation` for `batch_retain`/`graph_maintenance`, the claim SQL **verbatim** (shared pool with
bank rotation, `bank_serialization_sql`, `key_serialization_sql`, `FOR UPDATE SKIP LOCKED`, two passes per
schema), payload hydration, fold at claim, execution of `retain`/`graph_maintenance`, terminal UPDATEs,
parent aggregation, the `failed` path without retries (in the exact profile `WORKER_MAX_RETRIES=0`, 14 §9). The code is written
directly in the phase 4 target packages (07 §14); phase 4 extends it rather than rewriting it.


## 2. Preconditions

From phases 0 and 1 (harness and foundation, D2/D4/D6):
1. `internal/pyfmt`, `internal/pyjson`, `internal/pyre`, `internal/tokenizer` (phase 1, P1.1–P1.6) and `internal/clock` (phase 0) (o200k_base,
   pkoukk/tiktoken-go with an offline loader, truncation at a character boundary as in toktok) — differential fuzzing
   against CPython with 0 mismatches (10 §14 item 1; 15 §1; 04 §3.1).
2. `hsreplay`, `hsdump`, `hsrun` and gates H1–H9 are green (14 §12). In particular: H6 (10 Python replay runs
   are identical) passes **on a multi-chunk document**; how this was achieved is chosen and recorded in `docs/deviations.md`
   — a delay of LLM responses in the proxy or a reference patch "commit in chunk order" (D5, 14 §13.1).
3. The reference venv is built from the prod freeze (17 F1, Appendix A: pydantic 2.14.4, openai 3.60.0, toktok-rs 0.5.0,
   Python 3.12.3), not from `uv.lock`. All phase 2 schema and request body goldens are generated in it.
4. Prompt extraction (09 §5.1): `prompts/retain/*.txt`, `manifest.yaml`, `manifest.lock.json` with sha256 and
   an AST completeness check. If phase 0 built only the mechanism, filling in the retain part is task P2.4.
5. With `VECTOR_INDEX_MIN_ROWS=1000000000` Python does not exit early: `per_bank_indexes_are_eager()` is false, and
   `submit_async_vector_index_maintenance` plans coverage from the catalog on every retain
   (`memory_engine.py:24763+`), but creates no `vector_index_maintenance` rows and no `idx_mu_emb_*` indexes (checked
   on the phase 0 Python dumps). Per DV-09 phase 1 accepts 0 or ≥ 1e9 (with ≥ 1e9 there are no per-bank indexes and no
   `vector_index_maintenance`); P2.0 only checks this (see P2.0), otherwise Go does not start in any exact gate.
6. Phase 0 artifacts that phase 2 extends rather than recreates: the corpus `corpus/{synthetic,locomo}` (S10–S20),
   the recordings `recordings/{synthetic,locomo}` (P0.19), the oracle registry `tools/pyoracle` (P0.13), the prompt matrix
   `tools/prompts/render_goldens.py` (P0.11, ≈400 cases), the schema goldens `tools/schemas/dump_schemas.py` (P0.12),
   the profiles `harness/profiles/{exact,prod,exact-mock}.env`, lexical embeddings `harness/devstub` (P0.5),
   the reference patches RP-1…RP-4 and the phase 0 fix candidates FC-1/FC-2.

From phase 1 (schema, API, banks, documents):
7. Schema bootstrap, the pgx pool with session settings (`jit=off`, `pg_trgm.similarity_threshold`, the GUC
   `hindsight.embedding_model`, no named statement cache), `Tx.BeforeCommit`, savepoint semantics
   (03 §6.2; 10 §8 item 5).
8. The HTTP skeleton (router, binder, FastAPI-shaped 422), banks and `_ensure_bank_exists`, the bank config
   resolver, operations `GET` (Hermes polls the status), document read/delete.
9. The engine skeleton `internal/engine` with injected `clock.Clock` and `ids`.
10. What phase 1 already built and phase 2 only extends: `internal/config` (parsing of all env, 1 800 lines) and
    `internal/configresolver` with `parse_policy`; `internal/operations` (parent aggregation, the
    `Counter.most_common` tie-break, `_submit_async_operation` with dedupe, enqueueing `graph_maintenance`);
    `internal/documents/history` (`DocumentEvent`, `append_operation_events`); `release_entity_postings`,
    `enqueue_relink_victims`, `enqueue_entity_prune_candidates` (phase 1, P1.14, P1.15, operations, P1.25).

External resources: an OpenRouter key for recording fixtures (on the Mac or as a secret in the cloud, 14 §10); a copy of the bank `family`
from familyclaw only for MAC-ONLY tasks (not in git, `corpus/private/`).

### 2.1 Harness paths and commands (P2.0, 2026-12-07)

Phase 2 artifacts live in the phase 0/1 directories; there are no new top-level directories.

| Phase 2 artifact | Path (phases 0/1) | Who extends it |
|---|---|---|
| retain corpus | `corpus/retain/*.yaml` next to `corpus/{synthetic,locomo,smoke}`; S10–S21q and L01 are included by name (`--scenario S13`) | P2.1 |
| recordings | `recordings/<corpus>/<scenario>/` (`--recordings recordings --corpus retain`), server start — `recordings/<corpus>/_startup`; recording runs — `recordings/record-runs/` | P2.2, P2.34b |
| private | `corpus/private/family/`, `recordings/private/family/` (gitignored) | P2.3, P2.37 |
| oracle | `tools/pyoracle/server.py` + modules `ns_*.py` (function registry, Go client `internal/harness/oracle`) | P2.5 |
| prompts | `prompts/retain/*.txt`, `prompts/manifest.{yaml,lock.json}` (`tools/prompts/extract.py`); render goldens `testdata/prompts/` (`tools/prompts/render_goldens.py`) | P2.4 |
| schemas | `testdata/schemas/` (`tools/schemas/dump_schemas.py`) | P2.4 |
| profiles | `harness/profiles/exact-retain.env`, `exact-retain-mock.env` (= `exact.env`/`exact-mock.env` + `HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false` + `HSRUN_SQL_LOG=all`) | P2.0 |
| keyless embeddings | `harness/devstub/devstub.py` (default upstream for profiles with MockLLM) | — |
| keyless LLM (D13) | `cmd/hsfakellm`, `internal/harness/fakellm`; profiles `exact-fake.env` (= `exact-retain` + `HSRUN_UPSTREAM=fake`), `exact-fake-consolidation.env` (= `exact` + fake); `hsrun --upstream fake` starts it in-process | P2.F |
| reference patches | `harness/refpatch/NN-*.patch` + `applied.lock`, applied to `.venv-ref` by the script `scripts/harness/apply-refpatches.sh` (there is no per-run flag) | P2.23 (RP-5) |
| invariants | `harness/sql/invariants/*.sql` (one file per query; headers `-- source/phase/severity/requires`) | P2.31, P2.35 |
| gate scripts | `scripts/gate/` (in an early revision of the plan — `scripts/gates/`) | P2.35, P2.36, P2.39 |

Commands (already substituted in the plan below):

| The plan had | Actually |
|---|---|
| `hsrun python … --repeat N` | `hsrun repeat --server python --runs N --profile P --scenario S --out D` (pairs of runs are compared automatically) |
| `hsrun python --mode record` | `hsrun run --server python --mode record --upstream <url> --recordings recordings --corpus retain …` |
| `hsrun compare --a python --b go …` | `hsrun repeat --server python --runs 2 … --out D/py` (control) + `hsrun run --server go … --out D/go` + `hsrun compare D/py/run-01/<s> D/go/<s>` |
| `--fixtures recordings/retain` | `--mode replay --recordings recordings --corpus retain` |
| `--python-patches RP-…` | no flag: patches are in `.venv-ref`, `hsrun doctor` checks `applied.lock` |
| `hsrun lint corpus/retain` | `hsrun lint-corpus corpus/retain` |
| `hsrun invariants --sql …/phase2.sql` | the scenario's `invariants` step or `hsrun invariants --url … --phase after-quiescence --lazy-vector-indexes`; queries are files in `harness/sql/invariants/` |
| `--normalize-times`, `--only-explicit-event-date` | flags of `hsrun run`/`repeat` (P2.38, H-62); there is no `--metrics`: metrics are computed by `scripts/gate/phase2_prod_metrics.py` |
| `hsrun drive` | `hsrun drive --a python [--b go] --steps testdata/drive/<group>/<file>.json --profile exact-retain-mock [--out D]` (P2.21b; steps and tags — `internal/retain/drivertest/steps.go`) |

SQL capture: a profile with `HSRUN_SQL_LOG=all` starts Postgres with `log_statement=all` (jsonlog via the
logging collector, `log_parameter_max_length=-1`); the harness connection (`application_name=hsrun`) writes the marker
`SELECT 'hsrun-step:<step>'` at each step boundary; after the run `hsrun` writes `<run>/sql.jsonl`: one line per
server statement `{step, session, sql, params}`, `sql` normalized (whitespace collapsed, the prefix
`statement:`/`execute <name>:` removed, schema → `<schema>`), statements of the harness and of other DBs dropped. `hsrun compare`
does not compare `sql.jsonl` yet: per-step multiset comparison and a filter for statements whose count depends on
timing (the worker's idle poll `SELECT EXISTS(… status = 'pending' …)`, `set_config` when a connection is handed out from
the pool, `jit`, asyncpg type introspection) are added by P2.31 (the first task checked against `sql.jsonl`).


## 3. Go packages and line estimate

The estimates are production Go without tests; sources in the last column. The shared packages of phases 0–1 (`pyfmt`, `pyjson`,
`pyre`, `tokenizer` — phase 1; `clock` — phase 0) are not counted.

| Package | Responsibility | Python sources | Go LOC | Basis |
|---|---|---|---|---|
| `internal/difflib` | `SequenceMatcher.ratio()` with autojunk and the `find_longest_match` rules | CPython difflib | 300 | 04 §12 |
| `internal/retain/chunking` | `iter_chunks`, recursive splitter, JSON/JSONL, neighbors, split on overflow, chunk hash/id | FX:335–381, 783–1001, 1893; chunk_ids.py | 600 | 04 §12 |
| `internal/retain/split` | `_iter_raw_sub_batches`, pack/span/rejoin, `ScreenedDocumentBody`, async children | ME:1430–1688 | 500 | 10 §12 |
| `internal/retain/fold` | `plan_retain_fold`, `max_fold_peers_for_retry`, merge | fold.py | 180 | 04 §12 |
| `internal/prompts/retain` | system prompt (mode × causal × optdims × labels × language), user message, mission, neighbors, reminders, re-ask texts | FX:1060–2127, prompt_utils.py | 550 | 09 §7 |
| `internal/retain/extract` | LLM call per chunk, retry/re-ask loop, auto-split, lenient parsing, temporal inference, causal, offsets, verbatim/chunks, labels | FX (without Batch API), entity_labels.py | 1 750 | 04 §12 (2 300 minus the prompts moved to the line above) |
| `internal/retain/embed` | augmented text, truncation, batches without the coalescer, validation, pgvector encoding | embedding_processing.py, embedding_utils.py, types.py:80 | 400 | 04 §12 (450 − coalescer) |
| `internal/retain/entities` | intake, trigram probe, scoring, clustering, create/reassert SQL, `unit_entities`, statistics | entity_processing.py, pg/entity_resolver.py, trigram.py | 1 300 | 04 §12 |
| `internal/retain/links` | temporal (DB + batch + cap), ANN SQL, in-batch semantic, causal, ordered insert | pg/links.py, link_creation.py, causal_links.py | 800 | 04 §12 |
| `internal/retain/store` | document (lock/upsert/replace/recovery), chunks, facts (`text_signals`, `search_vector`), calls to the phase 1 relink/prune primitives, operation checkpoints | pg/retain.py, pg/writes.py, fact_storage.py, chunk_storage.py | 700 | 04 §12 (900) minus `release_entity_postings`/enqueue from phase 1 (P1.25) |
| `internal/retain/pipeline` | `retain_batch`: contents, retain_params, document groups, effective doc id, append/CAS, stale check, streaming in chunk order, Phase 1/2, final ANN, document events | ORC (without store-owned/Oracle), types.py, memory_budget.py | 1 800 | 04 §12 |
| `internal/retain/delta` | chunk diff, delta batches, metadata-only, freshness recheck | ORC:4030–4920 | 700 | 04 §12 |
| `internal/retain/entry` | `retain_batch_async`, sub-batch execution loop, append retry, outcome, post-retain task enqueueing | ME:7123–8490 | 800 | 10 §12 |
| `internal/graphmaint` | the `graph_maintenance` task: relink pass + entity prune pass + hand-off | graph_maintenance.py, pg/graph.py | 550 | 16 §6 (250) + relink ≈300 (04 §8.6, pg/graph.py:647–730) |
| `internal/llm` (+`semaphore`) | interface, errors, wrapper, sanitization, re-ask, fair semaphore | llm_wrapper.py, _cross_loop.py, llm_interface.py | 1 350 | 08 §16 |
| `internal/llm/openaicompat` | request body, headers, retries, rate limit, reasoning/fences, OpenRouter routing, `verify_connection` | openai_compatible_llm.py and companions | 1 450 | 08 §16; 09 §2.5 P.PROBE |
| `internal/llm/mock` | MockLLM, exact port | mock_llm.py | 350 | 08 §7, §16 |
| `internal/llm/jsonschema` | strict/provider transformations, golden schemas, dynamic variants | structured_output.py | 700 | 08 §8, §16 |
| `internal/llm/jsonparse` | fences, escaping control characters, port of json_repair | llm_wrapper.py:358–474 | 500 | 08 §16 |
| `internal/llm/anthropic` | Messages API without an SDK | anthropic_llm.py | 600 | 08 §4, §16 |
| `internal/llm/gemini` | generateContent, schema transformation, safety | gemini_llm.py | 800 | 08 §5, §16 |
| `internal/embeddings` | openai/openrouter (URL, headers, `provider_name`, `embedding_model_id()`), base64 float32, batches, truncation, startup and health probe | embeddings.py (openai), embedding_utils.py | 650 | 08 §9, §16; 12 (GUC) |
| `internal/llmtrace` | trace context, buffered `llm_requests` writes | llm_trace.py | 600 | 08 §10, §16 |
| `internal/config` (extension) | checks and derived values of LLM/embedding/retain knobs on top of the phase 1 parsing | config.py | 150 | phase 1 P1.14 already parses all env (1 800) |
| `internal/operations` (extension) | guarded complete/failed, `fail_on_extraction_errors`, outcome/progress metadata | ME:5839–6423, operation_metadata.py | 250 | 10 §12 (550) minus phase 1 aggregation and submit |
| `internal/webhooks/outbox` | `fire_event_with_conn` for `retain.completed` (delivery — phase 4) | webhooks/manager.py, ME:5631–5716 | 150 | 07 §2.3; 10 §7 |
| `internal/queue` + `internal/worker` (subset) | submit, claim SQL, serialization predicates, minimal poller, terminal writes, parent | ops_postgresql.py, ops.py, poller.py | 1 200 | 07 §14 (≈2 700 for these two packages; we take ≈45%) |
| `internal/memorydefense` | `parse_policy`, regex editor, Luhn, UUID guard | memory_defense.py, builtin/memory_defense_regex.py | 300 | 16 §8 |
| `internal/httpapi/handlers` (retain) | `POST /memories`, `prompts/preview`, `dry-run-extract`, `PATCH /memories/{id}`, `POST /documents/{id}/reprocess` | http.py:9749–10054, 5298–5400 | 700 | 01 §4.7 (share of 4 500); 11 §2.7 (reprocess ≈250) |
| `internal/memories/curation` | `update_memory_unit` (edit/invalidate/reason/revert), entity resolution outside the transaction, re-embedding, `apply_edit` | ME (11 §2.5), pg/writes.py | 450 | 11 §2.5 |
| **Production total** | | | **≈ 21 100** | sum of the table rows (the previous total of 21 300 was arithmetically too low: the rows summed to 21 750) |
| Go tests | goldens, fuzz drivers, rapid, integration tests with PG | | ≈ 9 500 | 04 §12 (6 000) + 08 (≈2 500 share) + 10 §12 (≈1 000 share) |
| Python tools | retain targets in the `tools/pyoracle` registry, the engine driver, extension of phase 0's `render_goldens.py`/`dump_schemas.py` | `tools/pyoracle/**`, `tools/prompts/`, `tools/schemas/` | ≈ 1 000 | phase 0 mechanisms (P0.11–P0.13) are reused |

### 3.1 Effort re-estimate

Source document: phase 2 = 1.5–2 weeks. That is compatible only with ≈10k lines — the estimate of note 04 alone
(10 480, including the shared pycompat/tokenizer). By the notes the phase's scope is twice as large:

- providers, schemas, MockLLM, tracing, probes: ≈ 7 300 (08 §16, phase 2 share; config is in phase 1);
- retain entry, splitter, operations extension, outbox, curation and reprocess: ≈ 3 000 (10 §12, 11 §2.5, §2.7);
- minimal worker and `graph_maintenance`: ≈ 1 750 (07 §14, 16 §6);
- retain proper without the shared packages: ≈ 8 800 (04 §12 minus the phase 1 primitives).

Sum of the tasks in section 4: **≈ 59 agent-days sequentially** (46 tasks of 0.5–2 days each; after review: +engine driver,
+curation/reprocess, +fault scenarios, +probes, P2.27 and P2.36 split; −≈3 days from reusing the artifacts of
phases 0 and 1). Tracks A (data and goldens), B (providers), C (pure functions) do not depend on each other, and all tasks
except fixture recording and the private corpus are CLOUD-OK. The critical path (P2.0 → P2.4 → P2.7 → P2.9 → P2.25 →
P2.26 → P2.27a → P2.27b → P2.27c → P2.29 → P2.30 → P2.31 → P2.32 → P2.36 → P2.38 → P2.39) is ≈ **20.5 agent-days**;
P2.28 (delta) runs in parallel with P2.29–P2.32 and is among the dependencies of P2.36. With three parallel sessions, accounting for
the task queue, ≈ 23–25, that is **≈ 5 calendar weeks** (if an agent-day ≈ a calendar day of one session).
The original 1.5–2 weeks are 2.5 times too low. It can be cut by dropping Anthropic/Gemini, labels and non-concise
modes until phase 6 (P2.13, P2.14, P2.34 and part of P2.4/P2.7: ≈ −6 agent-days sequentially, ≈ −1 day of critical
path; see Decisions to revisit).


## 4. Tasks

Format: **id — name** [CLOUD-OK|MAC-ONLY, estimate in agent-days]. Input → output → check. Dependencies in
square brackets after the name. The check commands assume the phase 0 tools (`hsrun`, `hsdump`,
`hsreplay`, the oracle `tools/pyoracle`); if the subcommand names differ, P2.0 fixes them in this file before work starts.
A task's check uses only what the task itself or its dependencies provide: until the HTTP handler (P2.30) and the worker
(P2.31), end-to-end checks go through the P2.21b engine driver, not through the §5 gates.

A rule shared by all tasks: every sort is stable and uses the same key as in Python; map iteration does not affect
output/SQL/prompts; `time.Now` is forbidden outside `internal/clock` (14 §11). SQL texts are ported verbatim.
Python SQL texts cannot be obtained by static rendering (f-strings with `fq_table`, conditional pieces, 04 §7–§8,
ME:23777), so golden SQL is captured at runtime: the harness Postgres runs with `log_statement=all`, `hsrun`
collects executed statements per scenario step (normalization: collapse whitespace, remove the prefix
`execute <name>:`, schema name → `<schema>`), and for each step the multiset of Go texts equals Python's (part of G2.4).

### Track 0 — phase entry

**P2.0 — Precondition check, pinning commands and paths** [—] [CLOUD-OK, 1]
- Input: §2 of this file, `docs/deviations.md`, the reports of phases 0 and 1, their artifact and id registries.
- Output: the actual harness subcommand names are substituted in §5; a table mapping phase 2 artifacts to the paths of
  phases 0/1 (corpus `corpus/`, recordings `recordings/`, oracle `tools/pyoracle`, goldens `tools/prompts`/`tools/schemas`,
  profiles `harness/profiles/`) — no new directories are created; `docs/deviations.md` has a line on how
  streaming retain is made deterministic (delay or RP-2); the profile `harness/profiles/exact-retain.env` =
  `exact.env` + `HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false`; the profile `exact-retain-mock.env` = `exact-mock.env`
  + the same; reconciliation with phase 1 DV-09 (already fixed there): `VECTOR_INDEX_MIN_ROWS` is accepted at 0 or ≥ 1e9, with ≥ 1e9 Go does not
  create per-bank indexes and does not enqueue `vector_index_maintenance` (no separate phase 2 deviation);
  per-step SQL capture (`log_statement=all`) in `hsrun`.
- Check: `hsrun repeat --server python --profile exact-retain --scenario S13 --runs 3 --out runs/p2.0/s13`
  gives 3 identical dumps; the Go binary starts with `exact-retain.env`, after a retain scenario on Python and on Go
  `SELECT count(*) FROM pg_indexes WHERE indexname LIKE 'idx_mu_emb_%'` = 0 and there are no `vector_index_maintenance` rows;
  `hsrun` writes `sql.jsonl` per step; `go test ./internal/pyfmt/... ./internal/pyjson/... ./internal/tokenizer/...`
  is green.

### Track A — corpus, fixtures, goldens (no server Go)

**P2.F — Testing without an LLM: `hsfakellm`** [P2.0] [CLOUD-OK, 1] (added 2026-12-07, decision D13)
- Output: `cmd/hsfakellm` + `internal/harness/fakellm` (OpenAI-compatible `/v1/chat/completions` and
  `/v1/embeddings`, deterministic; fact extraction, consolidation, dedup, probe, a minimal schema-conforming response
  for everything else; faults via marker/header/flag; devstub embeddings byte for byte); profiles `exact-fake.env`,
  `exact-fake-consolidation.env`; `hsrun --upstream fake`; D13 in README §3; edits to P2.2, P2.3, P2.34, P2.34b, P2.36
  and P3.7b/P3.8.
- Check: `go test ./internal/harness/fakellm/` (determinism on all recorded phase 0 requests, all golden schemas,
  every fault mode, byte equality with devstub); 3 phase 0 scenarios recorded by Python against fake and replayed twice
  on fresh DBs: 0 misses, identical dumps. Report `docs/reports/phase-2/P2.F.md`.

**P2.1 — Retain scenario corpus** [P2.0] [CLOUD-OK, 1]
- Input: 04 §13 item 3, 14 §9 (corpus rules: one document per call in exact gates, always `event_date`, no
  duplicate texts), 17 F5 (the shape of Hermes requests).
- Output: `corpus/retain/*.yaml` (synthetic en/ru/de, committed; the phase 0 scenarios S10–S19 are not duplicated but
  included by reference): short text; >3000 characters;
  >10 000 tokens (sub-batches, `full_document_body`); JSON dialogue; JSONL; multi-item without ids and with mixed ids;
  append ×1, ×N with folding (tag `fold`, steps below), append of JSON arrays; append without tags to a document with tags
  (`_carry_document_tags_onto_appends`); repeat of an identical body (recovery);
  tail edit (delta); insertion at the start (all chunks changed); shortening (removed); metadata/tags only;
  `reprocess_document`; entities (resolve=false, one entity under several names in the same and in different
  retains, "John Smith"/"Jane Smith", "Room 101"/"Room 102", Turkish İ, a name >512 characters); dates (none / null /
  naive / with offset `+01:00`, ru/de relative dates in the text); tags, `observation_scopes` (all 5 forms),
  metadata with non-string values; the Hermes shape (`retain_async`, `update_mode: append`,
  `observation_scopes: "shared"`, string metadata). Plus a LoCoMo slice from
  `tests/fixtures/locomo_conversation_sample.json` (13 §7).
  Scenarios tagged `fold` are made deterministic like this: `restart_server` with `HINDSIGHT_API_WORKER_ENABLED=false` (config.py:1151)
  → N append requests → `wait_quiescent` → `restart_server` with `WORKER_ENABLED=true` → `wait_quiescent` → `dump`;
  otherwise the number of folded peers depends on how many appends arrived before the next poll tick (07 §3.7).
  The `webhook` family (tag `webhook`): `HINDSIGHT_API_WEBHOOK_URL=<hsrun receiver>`,
  `HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS=127.0.0.1` (14 §7.1), sync retain (`async:false`) with `WORKER_ENABLED=false`
  for the whole scenario: the outbox rows `retain.completed` (incl. delta — FC-3 — and `memory_defense.triggered`) stay
  `pending` and are compared in the dump; async delivery is phase 4.
- Check: `hsrun lint-corpus corpus/retain` (YAML schema, corpus rules; a scenario tagged `fold` must have the steps
  above; `webhook` — a profile with `WORKER_ENABLED=false`; entity names with identical lowercase trigram
  sets in one bank are forbidden, except in scenarios tagged `entity-tie`); the number of new scenarios is ≥ 40.

**P2.2 — Recording synthetic and LoCoMo fixtures** [P2.1, P2.F] [CLOUD-OK (D13: no key), 1]
- Input: P2.1; upstream — `hsfakellm` (D13, P2.F): Python records through the real openrouter provider
  (OpenAICompatibleLLM) with the profile `exact-fake` (= `exact-retain` + `HSRUN_UPSTREAM=fake`), embeddings — devstub
  from the same `hsfakellm`. The phase 0 scenarios (S10–S21q, L01), already recorded with real `gpt-6-luna` responses
  (`recordings/{synthetic,locomo}`), are not re-recorded: G2.4 runs on them too.
- Output: `recordings/retain/<scenario>/` (fake recordings, committed; keys are `exact-retain` keys).
- Check: `hsrun run --server python --profile exact-fake --mode record --recordings recordings --corpus retain …`
  then `hsrun repeat --server python --profile exact-fake --mode replay --runs 3 …`: 0 misses, the three dumps and
  request sets are identical to the recording. Scenarios that do not stabilize are flagged and analyzed, not
  silently excluded.
- Deferred (optional, a user budget decision): a live confirmation recording with `gpt-6-luna` using the profile
  `exact-retain` with `--budget-usd`; the budget is computed before starting from the P0.19 measurements.

**P2.3 — Private corpus `family`** [P2.1] [MAC-ONLY, 0.5]
- Input: the P0.15 export (`corpus/private/`), the `task_payload` of the 8 child `retain` operations of the bank `family`
  (17 §3.5–3.6: the payload is kept for all of them). Anonymization — per phase 0 Q4 (none by default).
- Output: `corpus/private/family/` (gitignored) — a "rebuild the bank" scenario: 8 POSTs in the `created_at` order of the
  child operations, each with the same items, `document_id`, `update_mode`, `event_date`, `observation_scopes`
  and metadata as in `task_payload` (item boundaries and append history are kept); recordings in
  `recordings/private/family/` — against `hsfakellm` with the profile `exact-fake` (D13); the real `family` responses
  stay in the phase 0 recordings (`recordings/private/family`, P0.15), a live re-recording is deferred.
- Check: as in P2.2; before recording, a run on Python gives 38 chunks (34 for the seed document) and 1 append, as in 17 §3.5;
  `git check-ignore corpus/private/family` returns the path.
- Fact (2026-12-07): the scenario `corpus/private/family/F02-family-rebuild.yaml` (generator
  `harness/familyclaw/rebuild_scenario.py` from the archive `corpus/private/familyclaw-*.dump`; `event_date` from
  `task_payload` goes into the API field `timestamp` — phase 0 F01 sent `event_date`, and the API dropped it); recordings —
  `--recordings recordings --corpus private/family/fake` (they do not overlap with `_startup` of the real phase 0 recordings);
  scenario and dump check — `harness/familyclaw/check_rebuild.py`. Report `docs/reports/phase-2/P2.3.md`.

**P2.4 — Prompt, schema and request body goldens from Python (extension of P0.11/P0.12)** [P2.0] [CLOUD-OK, 1]
- Input: 09 §5.1–5.2, 08 §8 and §14.3, 04 §4.2; the venv from the prod freeze.
- Output: `testdata/prompts/golden/<retain-builder>/*` (≈250 cases: mode × causal × optdims × labels{none, enum,
  text, map, labels-only} × language{none, German} × mission{none, ASCII, `{x} {{y}}`, unicode} × event_date × metadata ×
  context × neighbors); `testdata/schemas/*.json` (each response model variant: soft text `indent=2` and
  strict); request bodies per provider (openrouter/openai/groq/ollama, anthropic, the gemini logical request) for
  extract, re-ask and the startup probe `verify_connection` ("Say 'ok'"); the embedding request of the `openrouter` provider
  (URL, headers, body — via a respx/httpx mock, because the URL is hardcoded and is not redirected in the harness) and the string
  `embedding_model_id()` (the value of the GUC `hindsight.embedding_model`) for the prod env 17 §1 and for the harness profile;
  MockLLM tables. New cases are added to `testdata/prompts/cases.jsonl` and to phase 0's `dump_schemas.py` registry,
  not to a separate generator. SQL is not rendered here (see the shared rule: SQL is captured at runtime).
- Check: `$REF_PY -I tools/prompts/render_goldens.py --check` and `$REF_PY -I tools/schemas/dump_schemas.py
  --check` — 0 changes; the phase 0 coverage report shows each retain flag in both values.

**P2.5 — Retain targets in the oracle `tools/pyoracle`** [P2.0] [CLOUD-OK, 0.5]
- Input: the function list 04 §11, 10 §15 item 1, 08 §14.3 item 6, 16 §8; the P0.13 protocol and registry.
- Output: retain functions registered in `tools/pyoracle` (one entry point per function), seeds in
  `testdata/oracle/seeds/`.
- Check: `$REF_PY -I tools/pyoracle/selftest.py` runs all targets on 100 seed inputs; a measurement of the oracle's
  throughput (calls/s per target) is written to the report — the G2.2 budget is set from it.

### Track B — LLM and embedding providers

**P2.6 — The `internal/llm` core** [P2.0] [CLOUD-OK, 1.5]
- Input: 08 §2.1–2.4, §2.7, §15; 16 §4 (`llm_interface.py`).
- Output: interface, `Result`, `TokenUsage` (sum of 5 fields), error taxonomy (`OutputTooLong`, `RateLimitReset`,
  `ContentPolicy`, `Auth`, retryable), retry defaults, `sanitize_text/value` (incl. lone
  surrogates from `\udXXX`), `reask_messages`, the fair semaphore `_FairQueue` (tenant→bank→document, every 4th
  turn goes to the oldest document, background lane, permit hand-off).
- Check: `go test ./internal/llm/...`; fuzz of `sanitize` against the oracle, 1e6 iterations, 0 mismatches; semaphore
  test: the grant order on the scenarios from `_cross_loop` equals the Python table.

**P2.7 — `internal/llm/jsonschema`** [P2.4, P2.6] [CLOUD-OK, 1.5]
- Input: 08 §8, §2.6; the P2.4 goldens.
- Output: golden schema selection by variant; builders of the dynamic variants (labels, optional dims, ISO pattern)
  on ordered structs; the strict transformation; the soft schema text via `pyjson` `indent=2`.
- Check: `go test ./internal/llm/jsonschema/ -run Golden`: 100% of variants are byte-equal.

**P2.8 — `internal/llm/jsonparse`** [P2.5, P2.6] [CLOUD-OK, 1.5]
- Input: 08 §2.3 (`parse_llm_json`: fences → `json.loads` → escaping control characters → `json_repair`).
- Output: a parser with the same order of attempts; a port of json_repair (or an adapter to a library + corrections).
- Check: fuzz against the oracle on truncated/fenced/control-character JSON, 1e6 iterations, 0
  mismatches; if impossible — a line in deviations with examples (last-attempt path only).

**P2.9 — `internal/llm/openaicompat`** [P2.4, P2.7, P2.8] [CLOUD-OK, 2]
- Input: 08 §3 (body construction order, reasoning models, `max_completion_tokens ≥ 16000`, soft/strict,
  `provider.require_parameters` for OpenRouter, `_ensure_json_word_in_user_message`), 16 §4 (cache affinity,
  transport).
- Output: a provider with retries (jitter via an injected RNG), 429 parsing, `finish_reason`, removal of
  reasoning tags and fences; base URL aliases for groq/ollama/openai; `verify_connection` ("Say 'ok'") at startup
  if `SKIP_LLM_VERIFICATION=false` (default, config.py:1122) — for openai-compatible, Anthropic and Gemini (bodies
  per the P2.4 goldens; the Anthropic/Gemini variants are wired in P2.13/P2.14).
- Check: `go test ./internal/llm/openaicompat/ -run 'RequestGolden|ProbeGolden'`: request bodies are JCS-equal to the
  P2.4 goldens for all combinations (provider × soft/strict × reasoning/non-reasoning × json-mode) and for the probe;
  the retry table by code 401/403/429/400/5xx/timeout matches 08 §3.3.

**P2.10 — MockLLM, exact port** [P2.4, P2.6] [CLOUD-OK, 1]
- Input: 08 §7; 09 §4 (dependency on the bytes of R.USER and C.FACTS).
- Output: `internal/llm/mock` (call log, sticky exception, response priorities, `_build_mock_facts` with
  Unicode `\b`/`\s` and splitting without lookbehind, `_build_mock_consolidation`, `call_with_tools` for completeness).
- Check: the P2.4 tables — 100% match; fuzz of `_build_mock_facts` against the oracle 1e6, 0 mismatches.

**P2.11 — `internal/embeddings`** [P2.4, P2.6] [CLOUD-OK, 1.5]
- Input: 08 §9; 04 §5.2; 14 §7.4; phase 0 C5 (the startup probe `input:["test"]`); 12 (`embedding_model_id()`).
- Output: openai/openrouter (for openrouter — the hardcoded URL, headers, `provider_name`), explicit
  `encoding_format: "base64"`, float32 LE decoding, batches of `batch_size` (100) with up to 8 concurrent requests,
  truncation to 8192 tokens with the backend's encoding (cl100k for known OpenAI models, otherwise o200k), checks of
  count/dimension/finiteness, the startup dimension probe `["test"]`, the "backend unavailable" mark and the probe
  `["ping"]`; the value of the GUC `hindsight.embedding_model` from `embedding_model_id()`.
- Check: request bodies (openai, openrouter, startup probe) are JCS-equal to the P2.4 goldens; the GUC for the prod env 17 §1 and
  for the harness profile equals the Python string from P2.4; via `hsreplay` on the phase 0 recordings
  (`recordings/synthetic`, P0.19) the vectors are bit-equal to the recorded ones (sha256 of little-endian float32); a unit test of
  truncation against the oracle.

**P2.12 — `internal/llmtrace`** [P2.6] [CLOUD-OK, 1]
- Input: 08 §10; 14 §8.1 (`llm_requests` is compared as a multiset of reduced tuples).
- Output: trace context, buffered insert (0.5 s / 500 rows), `_safe_json(50000)`, `attach_memory_ids`.
- Check: an integration test on PG: synthetic traces (chat and embeddings, an error, `_safe_json` truncation)
  are written as rows equal to the golden captured from the Python write function via the oracle. The comparison with Python on
  a real retain scenario is in the P2.27c check (the `llm_requests` policy from §5 G2.4).

**P2.13 — Anthropic provider** [P2.7, P2.8] [CLOUD-OK, 1.5]
- Input: 08 §4.
- Output: the Messages API on `net/http`, system blocks with `cache_control`, soft schema `json.dumps(schema, indent=2)`
  (ensure_ascii=True), strict `output_config` with unsupported keys removed, a permanent fallback to soft.
- Check: request bodies are JCS-equal to the P2.4 goldens for extract and re-ask.

**P2.14 — Gemini provider** [P2.7, P2.8] [CLOUD-OK, 1.5]
- Input: 08 §5 (a byte-equal body is unreachable — the key is the logical request).
- Output: generateContent, the `model` role, `response_mime_type`, schema transformation, safety settings from the bank
  config; no CachedContent (16 §10).
- Check: the logical request `{model, system_instruction, contents, generation_config}` equals the P2.4 golden;
  the deviation line P2-DV-12 is recorded.

### Track C — pure retain functions

**P2.15 — `internal/difflib`** [P2.5] [CLOUD-OK, 1]
- Input: 04 §6.2 item 4 (autojunk at length ≥200, the `find_longest_match` tie-breaks).
- Check: fuzz of `ratio(a,b)` against the oracle, 1e6 iterations, 0 mismatches (floats compared bit for bit); rapid
  properties: `ratio ∈ [0,1]`, `ratio(a,a)=1`, `ratio("","")=1`.

**P2.16 — `internal/retain/chunking`** [P2.5] [CLOUD-OK, 2]
- Input: 04 §3.3–3.5, §11; `tests/chunking_reference.py` (the vendored langchain oracle, 13 §7).
- Output: `IterChunks`, `ChunkText`, recursive splitter, conversation/JSONL, `SplitChunkForOutputRetry`,
  `NeighbourContext`, `ComputeChunkHash`, `BuildChunkID`.
- Check: fuzz against the oracle, 1e6 iterations per target, 0 mismatches (strings with CJK, emoji/ZWJ, combining characters,
  NBSP, `\x1c-\x1f`, `\x85`, JSON with `NaN`/large numbers/duplicate keys); rapid: `ChunkText(c)==[c]` for
  each emitted chunk of length ≤ max_chars that is not a JSON array; the halves of an overflow split join back into the input.

**P2.17 — Sub-batch splitter and fold** [P2.16] [CLOUD-OK, 1.5]
- Input: 10 §9.2–9.3; 07 §3.7; 04 §11 (fold).
- Output: `internal/retain/split`, `internal/retain/fold`.
- Check: fuzz of `_iter_raw_sub_batches`, `iter_sub_batches`, `_split_contents_into_async_children`,
  `_pack_native_chunks`, `_span_of_native_chunks`, `_rejoin_native_chunks`, `plan_retain_fold` — 1e5 cases
  each, 0 mismatches; the rapid properties from 10 §15 item 2.

**P2.18 — Retain prompts** [P2.4] [CLOUD-OK, 1.5]
- Input: 09 §2.1, §3, §6 (the `str.format`/`escape_for_prompt` asymmetry, empty lines, `rstrip`); the P2.4 goldens.
- Output: `internal/prompts/retain`: `BuildExtractionPromptAndSchema`, `BuildUserMessage`, mission, neighbors,
  reminders, `ShapeRepairMessage`, `EnvelopeCorrection`.
- Check: `go test ./internal/prompts/retain/ -run Golden`: 100% of cases byte for byte; fuzz of the free slots
  (mission, instructions, chunk, context, metadata) against the Python render server for 1 hour, 0 mismatches, including the
  error class (`KeyError`/`ValueError`).

**P2.19 — Parsing the extraction response** [P2.5] [CLOUD-OK, 2]
- Input: 04 §4.2 (retry loop), §4.3, §4.4; FX:99, 142, 2332–2543, 3771–3837, 3875, 3931.
- Output: `_coerce_fact_response`, lenient parsing (`get_value`, N/A, `str()` of non-string values),
  `_coerce_entity_strings`, `_infer_temporal_date`, `_convert_causal_relations` (incl. the quirk of the second half of an
  overflow split), `_parse_datetime` (= `dateutil.isoparse`), `parse_datetime_flexible` (= `fromisoformat`),
  `_add_temporal_offsets` (half-even to µs), verbatim collapse, labels post-processing, the `chunks` mode.
- Check: fuzz of each function against the oracle 1e6, 0 mismatches.

**P2.20 — Pure parts of entities and embeddings** [P2.15] [CLOUD-OK, 1.5]
- Input: 04 §5.1, §6.1–6.2, §7.3 (`text_signals`), §11.
- Output: `_normalize_entity_name`, `_prepare_entities_for_resolution`, `trigram_set`/similarity (pg_trgm semantics,
  Unicode `[^\W_]+`), `_numbers_in`/`_tokens_are_compatible`, scoring of one mention (extracted into a pure
  function), `_find_intrabatch_similar_pairs` + `_cluster_new_entity_names`, `augment_texts_with_dates`,
  `text_signals`, `embedding_to_pgvector` (`%.9g`).
- Check: fuzz against the oracle 1e6 per target, 0 mismatches; `tests/entity_resolution_cases.jsonl` (68 cases)
  as a table — 100%; rapid: similarity ∈ [0,1], `sim(a,a)=1` iff there is a word character, the clustering pairs
  equal an O(N²) brute force.

**P2.21 — Pure parts of links** [P2.5] [CLOUD-OK, 1]
- Input: 04 §8.2–8.4; pg/links.py:55–160, 752–852, 979–1045.
- Output: `_within_batch_temporal_links`, `_cap_links_per_unit`, `_lock_order_key`, causal link construction,
  `compute_semantic_links_within_batch` (float64, see P2-DV-9).
- Check: fuzz against the oracle 1e6, 0 mismatches for temporal/cap/causal; for within-batch semantic the link sets
  are equal outside the band `|sim − 0.7| ≤ 1e-5` and outside ties at the top-k boundary, weights within 1e-5 (measured in P2.21:
  float32 BLAS at 1536 dimensions diverges from float64 by up to 2.1e-6, 1e-6 is unreachable); rapid:
  temporal weight ∈ [0.3,1], ≤20 outgoing after the cap, no self-links.

### Track D — DB, pipeline, entry, queue

**P2.21b — Engine driver (Go and Python)** [P2.5] [CLOUD-OK, 1]
- Input: 14 §11 (`hsrun`, `hsdump`), P0.13 (the `tools/pyoracle` registry), profiles `exact-retain`/`exact-retain-mock`.
- Output: a Python driver in the `tools/pyoracle` registry (`drivers/retain.py`): from a JSON steps file it calls, on a real
  DB, the `pg/*.py` store helpers in a given sequence, `EntityResolver` on predefined facts, the link SQL,
  `extract_facts_from_contents`, `orchestrator.retain_batch` and `retain_batch_async` with the same arguments, under
  MockLLM or via `hsreplay`, with lexical embeddings from `harness/devstub`. The Go side
  `internal/retain/drivertest` runs the same steps file against Go functions as they appear. After the steps both sides
  take an `hsdump`, the proxy request log and `sql.jsonl`. Command:
  `hsrun drive --a python --b go --steps <file> --profile exact-retain-mock`.
- Check: self-test — the same steps file run twice on Python gives identical dumps; on the Go side a step with
  an unimplemented function is marked `not_implemented`, not skipped.

**P2.22 — `internal/retain/store`** [P2.20, P2.21b] [CLOUD-OK, 1.5]
- Input: 04 §7, 03 §6.2, 16 §6; the phase 1 primitives (P1.25: `release_entity_postings`, relink/prune enqueue).
- Output: SQL for the document (lock/upsert/replace/recovery, `prior_dates`), chunks (upsert with a bank guard, load,
  cascade delete), facts (`INSERT … SELECT unnest … RETURNING id`), calls to the phase 1 primitives via
  `Tx.BeforeCommit`, the `document_ids`/`facts_committed_document_ids` checkpoints. `now()` stays in SQL (Postgres
  under libfaketime, 14 §6.1 #6/#8).
- Check: `hsrun drive` (P2.21b) on `testdata/drive/store/*.json` (fixed sequences of store
  calls): the `hsdump` and the per-step multiset of SQL texts equal Python.

**P2.23 — Entity resolver with the DB** [P2.20, P2.22] [CLOUD-OK, 1.5]
- Input: 04 §6.2 items 1–7.
- Output: the trigram probe in batches of 100 (the input is sorted, although Python takes `set` order — this does not
  affect the result, 04 §10 #13) with the RP-5/P2-DV-15 tie-break (`LOWER(canonical_name), canonical_name` instead of `e.id`) in SQL
  and in picking the best candidate, the cooccurrence fetch, scoring, the create path (`ORDER BY LOWER(name)`, `ON CONFLICT DO
  NOTHING`, `fetch_missing_entity_ids`), reassert, `unit_entities` in `(unit_id, entity_id)` order,
  a per-batch `StatsAccumulator` instead of `id(current_task())`, `flush_pending_stats`.
- Check: an integration test with the 68 cases of `entity_resolution_cases.jsonl` applied to a real DB —
  100%; `hsrun drive` on the 5 entity scenarios of P2.1 with predefined facts (no LLM): the dump of
  `entities`/`unit_entities`/`entity_cooccurrences` equals Python with RP-5; the `entity-tie` scenario (equal candidate
  scores): the Python-vs-Python result without RP-5 goes into the report, with RP-5 Go equals Python.

**P2.24 — Links with the DB** [P2.21, P2.22] [CLOUD-OK, 1]
- Input: 04 §8.1–8.3; ops_postgresql.py:362–428, 1010–1065; pg/links.py:662–750.
- Output: `fetch_temporal_neighbors` (verbatim, no tie-break added, see Decisions to revisit),
  the ANN query with `SET LOCAL` GUCs, a temp table and COPY, an ordered batch insert of 5000.
- Check: `hsrun drive` on a fixed set of rows: the neighbor and ANN results equal the Python result on
  the same DB (both sides run their SQL on one copy), the per-step SQL texts are equal.

**P2.25 — Extraction orchestration** [P2.9, P2.10, P2.11, P2.18, P2.19, P2.21b] [CLOUD-OK, 1.5]
- Input: 04 §4.1–4.2, §2.5, §5.2.
- Output: `ExtractFactsFromContents` (gather over contents, the first error in content order; error classification
  04 §4.1), the per-chunk call with `accept_reply`, re-ask, auto-split on `OutputTooLong` (both halves
  in parallel, facts "first half, then second"), `_extract_and_embed`, `_process_extracted_facts`,
  `_remap_causal_relations`.
- Check: `hsrun drive` with the step `extract_facts_from_contents` under `hsreplay` on the phase 0 recordings
  (`recordings/synthetic` S10–S13, P0.19): the multiset of `(endpoint, key)` requests equals Python, the extracted
  facts are equal; under MockLLM the extraction tables match. The full P2.2 set is in P2.36.

**P2.26 — The `retain_batch` pipeline, part 1: preparation** [P2.22, P2.25] [CLOUD-OK, 1.5]
- Input: 04 §2.1 items 1–11, §2.3, §2.2 (`_build_retain_params`), §9.2.
- Output: `_build_contents`, retain_params/merged_tags, document groups (sequentially, P2-DV-3),
  effective document id (incl. recovery from `result_metadata.document_ids`), append merge (`join_document_parts`,
  `merge_json_array_parts`, `assert_append_extends_stored_body`), stale check, `force_reextract`.
- Check: fuzz of the pure parts (`_build_retain_params`, `_build_contents`, the merge functions) against the oracle 1e5,
  0 mismatches; unit tests of the stale check on a frozen clock.

**P2.27a — `retain_batch`: the Phase 2 transaction and document accounting** [P2.23, P2.24, P2.26] [CLOUD-OK, 1]
- Input: 04 §2.2, §2.4 (Phase 2), §9.2 (CAS).
- Output: Phase 2 in one transaction (document lock, first/subsequent portions, `ConcurrentAppendConflict`,
  `pipeline_aborted` for replace), `_drop_committed_chunks`, fallback document tracking, recovery, the outbox in
  the last transaction or in the fallback transaction.
- Check: `hsrun drive` with a single batch (the single-batch scenarios of P2.1: short, recovery, append ×1) under
  MockLLM + devstub — the dump and per-step SQL equal Python.

**P2.27b — `retain_batch`: the streaming consumer** [P2.27a] [CLOUD-OK, 1]
- Input: 04 §2.4, §10 #1, #12.
- Output: producer (errgroup with the LLM semaphore) → consumer **in `global_idx` order**, batches ≤
  `retain_chunk_batch_size`, memory budget (`estimate_chunk_bytes`), Phase 1 outside the transaction, abort without a commit
  after an error on any chunk.
- Check: `hsrun drive` on multi-chunk scenarios (>3000 characters, JSON dialogue, `retain_chunk_batch_size=2`
  to get several batches) — the dump equals Python with RP-2; a scenario with an error on chunk k (MockLLM's sticky
  exception) — after the error no batch is committed, as with Python.

**P2.27c — `retain_batch`: final ANN and checkpoints** [P2.27b] [CLOUD-OK, 1]
- Input: 04 §8.3 (final ANN), §2.4 (document events, checkpoints).
- Output: the final ANN (`_ANN_PARALLELISM=4`, in the exact profile the result set is the same), document events,
  the `facts_committed` checkpoint, "all ids on content 0" (P2-FC-5).
- Check: `hsrun drive` with the step `retain_batch` on all P2.1 scenarios without append/delta under MockLLM + devstub —
  an empty diff (incl. FC-1 semantic self-links and `llm_requests` per the G2.4 policy); the G2.5 invariants are empty.

**P2.28 — The delta path** [P2.27c] [CLOUD-OK, 2]
- Input: 04 §9.3; ORC:4030–4920.
- Output: `_classify_chunk_diff`, the metadata-only path (with `retry_with_backoff` on deadlock), the freshness
  recheck, delta batches, Phase 1 with ANN (top-50), the `delete_chunks_by_ids` cascade, an outbox on every batch
  (reproduced, P2-FC-3; the repeated rows are visible in the `webhook` family).
- Check: `hsrun drive` (`retain_batch`, then a repeated `retain_batch`) on the
  delta/recovery/metadata-only/prefix-insert/shrink scenarios under MockLLM + devstub — an empty diff (semantic links per
  the P2-DV-9 rule in `tables.yaml`).

**P2.29 — Retain entry and operations** [P2.17, P2.27c] [CLOUD-OK, 1.5]
- Input: 10 §9.1–9.4, §6, §7 (outbox `retain.completed`), 16 §5 (`operation_metadata`).
- Output: `internal/retain/entry` (incl. `_carry_document_tags_onto_appends`), an extension of phase 1's `internal/operations`
  (guarded complete/failed, `fail_on_extraction_errors` and `RetainExtractionErrors` →
  `extraction_errors_count`/`extraction_errors_sample` in `result_metadata`, progress, outcome),
  `internal/webhooks/outbox`; document events via phase 1's `internal/documents/history`; post-retain enqueueing of
  `graph_maintenance` (+ consolidation when the flag is on; the task itself is phase 4; with the flag off it is not
  enqueued) and planning of vector-index maintenance without rows (§2 item 5).
- Check: integration tests of the lifecycle SQL from 10 §15 item 4 (all combinations of 2–3 children) — the dump equals Python;
  `hsrun drive` with the step `retain_batch_async` on the multi-item and >10k-token scenarios and on the `webhook` scenario — the dump
  (incl. pending `webhook_delivery`) equals Python.

**P2.30 — HTTP and async enqueueing** [P2.29] [CLOUD-OK, 1.5]
- Input: 01 §4.1 (`MemoryItem`, `RetainRequest`, `RetainResponse`), §4.7 (handler), 12 §6.2
  (`submit_async_retain`), 07 §2.1–2.2.
- Output: the handler `POST …/memories` (sync through the admission lane `retain` and cancellation on disconnect, async through
  `submit_async_retain`), an idempotent `operation_id` (repeat → stored result, different payload → 409),
  `POST …/prompts/preview` (the `operation=retain` branch in `internal/prompts/preview` on the P1.31 skeleton; responses equal
  `testdata/golden/preview/` for retain), `POST …/memories/dry-run-extract` (flag `ENABLE_DRY_RUN_EXTRACT`).
- Check: a validation table (timestamp forms, `"unset"`, tags as a string, observation_scopes, operation_id in 4
  UUID forms) — responses equal Python by status and body (FastAPI-shaped 422); the `task_payload` of child operations
  equals Python in the dump; the G2.3 sync scenarios (no worker) are green.
- Correction (P2.30): the retain renderer lives in `internal/retain/promptpreview` and registers in the
  `internal/prompts/preview` skeleton via `preview.Register` (the P1.31 skeleton was designed this way: rendering comes from the phases
  that port the prompt builders). Sync scenarios with an append step (R19, R50) enqueue `graph_maintenance` and do not
  go quiet without a worker: they are checked in P2.32, not here (P2-DV-29).

**P2.30b — `PATCH /memories/{id}` and `POST /documents/{id}/reprocess`** [P2.23, P2.31] [CLOUD-OK, 1.5]
- Input: 11 §2.5 (`update_memory_unit`: edit/invalidate/reason/revert, two phases, entity resolution with
  autocommit outside the transaction, re-embedding), 11 §2.7 (`reprocess_document`), the open question 11 about the SQL
  `apply_edit` in `pg/writes.py` (read it before writing code).
- Output: `internal/memories/curation`, the handlers of the two routes (they remove phase 1's 501, its DV-15).
- Check: scenarios `corpus/retain/curation-*.yaml` — one per edit mode and one for reprocess — in G2.3
  (MockLLM + devstub): responses and the dump equal Python.
- Fact (2026-12-13): done in P5.32 (`docs/reports/phase-5/P5.32.md`); scenarios `corpus/retain/curation-*.yaml`.

**P2.31 — Minimal worker** [P2.30] [CLOUD-OK, 1.5]
- Input: 07 §3.1–3.7, §4.4–4.5 (only the success path and `failed`), §14; 03 §6.2 (claim verbatim); phase 1 submit.
- Output: `internal/queue` (claim SQL of the shared pool and of the consolidation reserved pool, serialization predicates, fetching
  fold peers; submit with dedupe — from phase 1), `internal/worker` (loop: two passes, slots, hydration of
  `_retry_count`/`_operation_id`, fold, `_supersede_by_newer_retain_of_same_document` before executing a
  replace retain (ME:4590, 23777; the retry scenario is phase 4), execution, terminal UPDATEs, parent;
  `WORKER_ENABLED`). An explicit list of what is left for phase 4 is at the top of `internal/worker/doc.go`.
- Check: the per-step claim SQL equals Python (`sql.jsonl`); G2.3 on async scenarios (Hermes shape, tag `fold`) —
  the `async_operations` dump is equal; invariants I1, I2, I5–I9 (07 §12) are empty. Async scenarios with append that enqueue
  `graph_maintenance` (R13, R44) are checked in P2.32, not here (P2-DV-32).

**P2.32 — The `graph_maintenance` task** [P2.31] [CLOUD-OK, 1]
- Input: 16 §6, 04 §8.6 (relink pass, pg/graph.py:647–730, 856–923).
- Output: `internal/graphmaint` (relink up to the limits, prune of orphan entities and stale cooccurrences, hand-off
  when the 240 s budget runs out, a result with keys in Python's order).
- Check: G2.3 on replace/delta scenarios: queues are empty after quiescence (drained-empty policy),
  `memory_links`/`entities`/`entity_cooccurrences` equal Python; these include the sync scenarios with append R19 and R50,
  moved from the P2.30 check (P2-DV-29), and the async scenarios R13 and R44 from the P2.31 check (P2-DV-32).

**P2.33 — Memory defense** [P2.27c, P2.30] [CLOUD-OK, 1.5]
- Input: 16 §8; 01 §4.7 item 6 (422 with a dict detail).
- Output: the `screen()` call when `enabled` (`parse_policy` — phase 1), `apply_redaction` (RE2 without lookaround + explicit
  boundary checks, Unicode `\d`), Luhn and the UUID guard, blocking an item, the event `memory_defense.triggered`
  (an outbox row).
- Check: fuzz of `apply_redaction` against the oracle 1e6, 0 mismatches; scenarios with `memory_defense` redact and
  block (incl. the `webhook` family) in G2.3 — the dump equals Python.
- Fact (2026-12-13): done in P5.32 (`docs/reports/phase-5/P5.32.md`).

**P2.34 — Non-standard modes and labels end to end** [P2.27c, P2.13, P2.14] [MAC-ONLY recording + CLOUD-OK Go, 1.5]
- Input: 09 §2.1 (modes), 04 §6.3 (labels), 04 §3.2 (`retain_chunk_context_tokens>0`,
  `store_document_text=false`).
- Output: scenarios `corpus/retain-modes/` (verbose, verbatim, custom with braces in the
  instructions, chunks, provider `none`, strict schema, causal off, optional dims, labels enum/text/map, neighbors,
  no document text) and their fixtures — recorded against `hsfakellm` (D13: it builds a response from the schema of each
  variant; the test `TestGoldenSchemas` covers all 390 golden schema variants); the recording is CLOUD-OK. A live recording is deferred.
- Check: replay gate G2.4 on this set (in P2.36b).
- Fact (2026-12-15): `corpus/retain-modes/` RM01–RM13 and `recordings/retain-modes/`, recorded against `hsfakellm`
  (`docs/reports/phase-2/P2.34.md`). There are no neighbor chunks in 1.3.0 (`retain_chunk_context_tokens` appeared later,
  18-phase0-checks), so there is no scenario for them. The `none` provider was ported in this task.

**P2.34b — Extraction fault scenarios** [P2.31] [CLOUD-OK, 1]
- Input: 04 §4.1–4.2 (retries, `_ENVELOPE_CORRECTION`, `_shape_repair_message`, auto-split, error classification,
  P2-FC-4), 14 §7.5 (an ordered list of responses per key), 14 §9 (retries — a separate scenario), P2-DV-8.
- Output: `corpus/retain-faults/` and `recordings/retain-faults/`: the recordings are captured by Python in `record` mode against
  `hsfakellm` (D13, P2.F) with the profile `exact-fake`, without keys; a fault is set by the marker `[[fake-fault:<mode>[:N|:always]]]`
  in the item text (modes `malformed`, `truncated` with `finish_reason=length`, `wrong_schema`, `drifted_keys`,
  `empty`, `prose`, `context_length`, `http401`/`http403`/`429`/`http5xx`, `slow`, `timeout`; without a parameter the fault
  hits only the first attempt and re-ask gets a normal response; `:N` — the first N identical requests). Cases: no
  envelope; keys "drifted" (less than 80% match); `finish_reason=length` (`OutputTooLong`, auto-split); 400 with
  text about the token limit (`ValueError`); 401/403; an unrecoverable response (operation `failed`); a failure of one of
  the 2–3 children of a batch parent (parent roll-up).
- Check: G2.4 on this set: per-step request sequences, `async_operations` (status, `error_message`
  per P2-DV-8, parent roll-up) and the dump equal Python.

### Track E — gates and closing

**P2.35 — Keyless mock gate** [P2.28, P2.31, P2.32] [CLOUD-OK, 1.5]
- Input: the P2.1 corpus; the profile `exact-retain-mock` (MockLLM, phase 0 lexical embeddings `harness/devstub` —
  they produce real semantic links above 0.7, unlike random vectors); RP-2 on the Python side is always
  on (MockLLM runs in-process, the proxy delay does not apply to it).
- Output: `scripts/gate/phase2-mock.sh`.
  Accepted differences — `scripts/gate/phase2-mock.accepted.tsv`, one line per difference with a reference to an id
  in `docs/deviations.md`. Scenarios outside G2-prod (`retain-modes`, memory defense, curation/reprocess) —
  `scripts/gate/phase2-mock.pending.tsv` with the task that closes them; `--full` (G2-full) runs them too.
- Check: G2.3.

**P2.36 — Replay gate G2-prod: synthetic, LoCoMo, faults** [P2.2, P2.28, P2.31, P2.32, P2.34b] [CLOUD-OK, 2]
- Input (D13): the real phase 0 recordings (`recordings/{synthetic,locomo}`, the phase 0 corpus S10–S21q, L01) and the
  P2.2/P2.34b fake recordings (`recordings/retain`, `recordings/retain-faults`). Each scenario from
  `recordings/retain` runs with the profile `exact-retain` (the keys are the same as for `exact-fake`). The report notes that
  the live confirmation recording with `gpt-6-luna` is deferred.
- Output: `scripts/gate/phase2-replay.sh` (scenario registry — `recordings/retain-gate.tsv`, the replay profile comes from its
  line), accepted differences — `scripts/gate/phase2-replay.accepted.tsv`, scenarios outside G2-prod —
  `scripts/gate/phase2-replay.pending.tsv` (as in P2.35; `--full` runs them too).
- Debug loop until 0 misses and empty diffs. Each source of differences found: a Go fix, or a line in
  `docs/deviations.md`, or a reference patch (D5) with its consequence for prod. `out/triage/phase2.md` is kept (mismatch
  class, scenarios, decision); no more than 0.5 day per class, after that — a separate task or a line in
  deviations.
- Check: G2.4, G2.5 on `corpus/retain` (without `retain-modes`, memory defense and curation) and `corpus/retain-faults`.

**P2.36b — Replay gate G2-full** [P2.30b, P2.33, P2.34, P2.36] [CLOUD-OK, 1]
- Check: G2.1–G2.5 on everything, including `retain-modes`, memory defense, curation/reprocess and the
  Anthropic/Gemini goldens. Triage as in P2.36.
- Fact (2026-12-15): green at `db64d939` (`docs/reports/phase-2/P2.36b.md`): G2.1 — `scripts/gate/phase2-goldens.sh`,
  `anthropic.sh`, `gemini.sh`; G2.2 — the new `scripts/gate/phase2-fuzz.sh` (1e4 and 1e5); G2.3 — `phase2-mock.sh --full`
  59/59; G2.4/G2.5 — `phase2-replay.sh --full` 112/112 (curation-* recorded against `hsfakellm`). New deviation
  P2-DV-35.

**P2.37 — Private replay (sign-off)** [P2.3, P2.36] [MAC-ONLY, 0.5]
- Check: G2.4 on `corpus/private/family`, a report without private text (only counters and labels). It does not block
  G2-prod or the start of phase 3; it runs asynchronously, but before the phase 6 shadow.

**P2.38 — Production mode** [P2.36] [CLOUD-OK, 1]
- Input: 14 §9 "Production mode".
- Output: `scripts/gate/phase2-prod.sh` + `phase2_prod_metrics.py` + `phase2-prod.excluded.tsv`, the profile `prod-retain`,
  the flags `--normalize-times`, `--only-explicit-event-date`; differences from the plan text — H-62.
- Check: G2.6 (the thresholds are computed inside the task from its own 5 Python runs).

**P2.39 — Closing the phase** [all] [CLOUD-OK, 0.5]
- Output: the `docs/deviations.md` lines from §6 with references to tests; the phase report (gates, token spend on recording,
  the list of what is left for phase 4: retries/defer/recovery/webhook delivery/consolidation/the supersede scenario).
- Check: `scripts/gate/phase2.sh --full` (all G2.x) is green twice in a row (G2.2 in these runs is 1e5 per
  target; 1e6 once before closing); P2.37 is done.

Sum: track 0+A 5, B 13, C 10.5, D 24, E 6.5 = **59 agent-days**; the critical path is in §3.1. No task is
longer than 2 agent-days.

The "prod path first" order (D10): P2.13, P2.14, P2.30b, P2.33, P2.34, P2.36b do not block the G2-prod sub-gate (§5)
and come last; if the user decides to defer them (question Q1), phase 3 can start after G2-prod.


## 5. Phase gates

Two stages. **G2-prod** (opens phase 3): G2.1–G2.6 on the prod configuration — mode `concise`, causal on,
soft schema, providers openrouter and mock, corpora synthetic + LoCoMo + `retain-faults` (cloud, CLOUD-OK), without
the `retain-modes` set, memory defense and curation. The private corpus `family` (P2.37, MAC-ONLY) is a sign-off that
runs asynchronously and is required before the phase 6 shadow, but not before phase 3 starts. **G2-full** (closes the phase):
G2.1–G2.6 on everything, including the Anthropic/Gemini goldens, P2.30b, P2.33 and P2.34. The phase is closed when
`scripts/gate/phase2.sh --full` is green for two runs in a row on a clean DB and P2.37 is done.

All exact-profile runs: `harness/profiles/exact-retain.env` (= `exact.env` from 14 §9 + auto-consolidation
off), Postgres under libfaketime with the 14 §5 settings and `log_statement=all`, `PYTHONHASHSEED=0` for
Python. `SKIP_LLM_VERIFICATION` is not set (prod default false): the startup probes are part of the "server start" step.

### G2.1 Goldens (exact, byte for byte)
```
$REF_PY -I tools/prompts/render_goldens.py --check    # the phase 0 generators do not change the committed goldens
$REF_PY -I tools/schemas/dump_schemas.py --check
go test -count=1 -run 'Golden|ManifestLock' ./internal/prompts/... ./internal/llm/... \
  ./internal/embeddings/... ./internal/retain/... ./internal/queue/... ./internal/operations/...
```
Green: 100% of cases equal. What is compared: retain prompts (≥250 cases) — bytes; soft schema texts
(`indent=2`) and strict schemas — bytes; request bodies of the providers, the startup probe and openrouter embeddings —
JCS equality (Gemini — the logical request); the value of the GUC `hindsight.embedding_model` — exact; the MockLLM tables —
exact equality. SQL texts are compared in G2.3/G2.4 from the `log_statement` capture, not here.

### G2.2 Differential fuzzing and properties (exact)
```
HS_ORACLE="$REF_PY -I tools/pyoracle/server.py" scripts/gate/phase2-fuzz.sh --execs 1000000
go test -count=1 -run 'Prop' ./internal/retain/... ./internal/difflib/... -rapid.checks=10000
```
`phase2-fuzz.sh` calls `go test ./<pkg> -run '^$' -fuzz '^FuzzDiff<Name>$' -fuzztime 1000000x` for each target.
Targets (1e6 iterations per target — once before closing the phase; 1e5 in the "twice in a row" runs; 1e4 in CI; the time
budget is computed from the oracle throughput measured in P2.5 and written to the report): `sanitize_value`, `parse_llm_json`, `_build_mock_facts`,
`SequenceMatcher.ratio`, `iter_chunks`, `chunk_text`, `_split_chunk_for_output_retry`, `_neighbour_context`,
`compute_chunk_hash`, `build_chunk_id`, `_iter_raw_sub_batches`, `iter_sub_batches`,
`_split_contents_into_async_children`, `_pack_native_chunks`, `_span_of_native_chunks`, `_rejoin_native_chunks`,
`plan_retain_fold`, `max_fold_peers_for_retry`, `build_chunk_prompt_parts` (free slots), `_coerce_fact_response`,
lenient fact parsing, `_coerce_entity_strings`, `_infer_temporal_date`, `_convert_causal_relations`,
`_remap_causal_relations`, `_drop_committed_chunks`, `isoparse`, `fromisoformat`, `_add_temporal_offsets`,
`augment_texts_with_dates`, `text_signals`, `embedding_to_pgvector`, `_build_retain_params`, `_build_contents`,
`join_document_parts`, `merge_json_array_parts`, `assert_append_extends_stored_body`, `_normalize_entity_name`,
`_prepare_entities_for_resolution`, `trigram_set_similarity`, `_tokens_are_compatible`, mention scoring,
`_find_intrabatch_similar_pairs`+`_cluster_new_entity_names`, `_within_batch_temporal_links`,
`_cap_links_per_unit`, `_lock_order_key`, `apply_redaction`, `estimate_chunk_bytes` (`parse_policy` is checked
by the oracle in phase 1, P1.15).
Green: 0 mismatches (JSON output compared, floats bit for bit); every crasher found is saved in
`testdata/fuzz/` and either fixed or recorded in deviations. The rapid properties come from 04 §11 and 10 §15 item 2.
One exception: `compute_semantic_links_within_batch` is compared per the P2-DV-9 rule.

### G2.3 Keyless end-to-end mock gate (exact)
```
scripts/gate/phase2-mock.sh         # for each scenario <s> from corpus/retain/*.yaml:
hsrun repeat --server python --runs 2 --profile exact-retain-mock --scenario <s> --out out/mock/<s>/py
hsrun run --server go --profile exact-retain-mock --scenario <s> --out out/mock/<s>/go
hsrun compare out/mock/<s>/py/run-01/<s> out/mock/<s>/go/<s>   # + per-step sql.jsonl (P2.31)
# patches RP-1, RP-5 (and RP-2 if needed) — in .venv-ref (scripts/harness/apply-refpatches.sh)
```
Profile `exact-retain-mock`: MockLLM in-process, embeddings — phase 0 lexical `harness/devstub` via the proxy.
The proxy delay does not apply to MockLLM, so RP-2 (commit in chunk order) is always on on the Python side.
Green: for all scenarios the `hsdump` diff is empty, the per-step multiset of SQL texts is equal, the normalized
responses are equal, the G2.5 invariants are empty; control — two Python runs give the same dump (a scenario unstable on Python
fails the gate, as in G2.4 item 5).
It checks MockLLM parity on the real pipeline (MockLLM output depends on the bytes of the user message, 09 §4).

### G2.4 Replay gate (exact)
```
# for each scenario <s> of the retain corpus (then retain-faults; private/family — MAC-ONLY, P2.37):
hsrun repeat --server python --runs 2 --profile exact-retain --mode replay --recordings recordings --corpus retain \
  --scenario <s> --out out/replay/<s>/py
hsrun run --server go --profile exact-retain --mode replay --recordings recordings --corpus retain \
  --scenario <s> --out out/replay/<s>/go
hsrun compare out/replay/<s>/py/run-01/<s> out/replay/<s>/go/<s>
```
Green, per scenario:
1. `misses.jsonl` is empty (no `replay_miss` and no `extra_call`), including the "server start" step (the `verify_connection`
   and embedding probes);
2. the multiset of `(endpoint, key)` for each step in Go equals Python, the start step included;
3. the `hsdump` diff is empty;
3a. the multiset of normalized SQL texts (`log_statement=all`) for each step in Go equals Python;
4. normalized HTTP responses are equal (14 §8.4);
5. control: two repeated Python replays of the same fixtures give the same dump; a scenario where Python itself is unstable
   **fails the gate** (it cannot be silently excluded; it is fixed by a D5 reference patch or a line in deviations).

What is compared in the dump (14 §8.1–8.3): the rows of each table are canonicalized and sorted, that is, row order
does not matter (set/multiset for groups of interchangeable rows), row content is exact.

| Table | Policy | Specifics |
|---|---|---|
| banks, documents, chunks, memory_units, unit_entities, entities, entity_cooccurrences, async_operations | exact | UUID → content-based labels; time `T0+s.µs`; vectors — sha256 of float32; `error_message` per P2-DV-8; `webhook_delivery` rows (`webhook` family) — payload without `secret` and time |
| memory_links (temporal, causal) | exact | weight with tolerance 1e-12 |
| memory_links (semantic) | exact with the P2-DV-9 rule (`tables.yaml`: `float_tol: 1e-5`, reason recorded per H8) | weight with tolerance 1e-5 (Python computes the in-batch weights of the delta path in float32 BLAS, Go in float64; the final ANN weights come from SQL `<=>` and are exactly equal, the tolerance does not affect them); the pair set is compared without pairs whose weight on the Python side (or on the Go side, if Python lacks the pair) is within 1e-5 of 0.7; `hsdump` does not distinguish the origin of a link, so the rule applies to the whole type |
| graph_maintenance_queue, entity_maintenance_queue | drained-empty | empty after quiescence |
| llm_requests, non-embedding scope | multiset of reduced tuples | (bank, operation, scope, status, provider, model, tokens) |
| llm_requests, scope `embedding_*` | sums | per (bank, operation, scope): Σ`input_count` and Σ`input_tokens` (the number of rows depends on batching, P2-DV-2; with text-keyed replay the token sums are equal) |
| audit_log, bank_stats_cache, file_storage, attachments, kb_* | excluded | 14 §8.1 |

### G2.5 DB invariants (exact, empty result)
The `invariants` step of each G2.3/G2.4/G2.6 scenario (or `hsrun invariants --url … --phase after-quiescence
--lazy-vector-indexes`); new queries are files `harness/sql/invariants/*.sql` (in the text below `phase2.sql` = these
files). Already present: `bank_vector_indexes_lazy` (P2.0: with `VECTOR_INDEX_MIN_ROWS ≥ 1e9` there are no `idx_mu_emb_*` and no
`vector_index_maintenance` operations). Queries:
link endpoints exist and are in the same bank; temporal weight ∈ [0.3, 1]; semantic weight ∈ [0.7, 1]; causal only
`caused_by` with weight 1.0; no temporal/causal self-links; **no more than one semantic self-link per unit, and their
count equals Python's** (17 F4, reproduced); `memory_units.chunk_id` refers to a chunk of the same document;
a document's `chunk_index` = 0..n−1 without gaps; `unit_entities` → entities of the same bank; `vector_dims(embedding)=1536`;
`documents.content_hash = sha256(sanitize(original_text))`; queue: I1, I2, I5–I9 from 07 §12 (17 F9: they hold
in prod). The 07 §12 rule: the whole `phase2.sql` is first run on each Python dump of P2.2 and G2.3 (and on the
Python runs of P2.36); a query that fails on Python does not become a gate for Go — it is rewritten into a
comparison "as many violations as Python" or goes into deviations as a line (an FC candidate). The invariants new to
the phase (`chunk_index` without gaps, `chunk_id` of the same document, semantic ∈ [0.7, 1] after relink in
`graph_maintenance` and the delta path) are checked this way first.

### G2.6 Production mode (statistical)
```
scripts/gate/phase2-prod.sh          # 5 Python and 5 Go runs of all scenarios in recordings/retain-gate.tsv (P2.38, H-62)
```
Profile `prod-retain`: default concurrency, real clock, `VECTOR_INDEX_MIN_ROWS=0` (HNSW on), auto-consolidation
off. Only scenarios where every retain has an explicit `event_date`: without it `event_date` = `datetime.now(bank_tz)`
gets into the prompt (14 §2 class A), and with a real clock the replay key misses on every retain. In addition
the proxy's `--normalize-times` is on (14 §7.3, prod mode only). The thresholds are computed in P2.38 from its own
5 Python runs in the same profile (phase 0 H9 calibrates recall top-10, the fact count and entities, but not the Jaccard of
links). Green:
1. 0 replay misses (the per-chunk request body does not depend on order — a miss means a finding);
2. per document, the multiset of `(fact_type, text)` in Go is **exactly** equal to Python;
3. the set of `lower(canonical_name)` of the bank's entities is exactly equal; for 2 and 3, where Python itself depends on the order
   of LLM responses, it equals the Python recording run, which goes in chunk order (P2-DV-25, H-62 (h));
4. the number of links of each type in each Go run is within [min, max] of the five Python runs;
5. for each type t ∈ {temporal, semantic} and each Go run g: `mean_p J_t(g, p) ≥ min_{p<p'} J_t(p, p')`,
   where J is the Jaccard of link sets (by labels), p, p' are the five Python runs (10 pairs); the formula and values are written
   to `out/prod/metrics.json` (verdicts — `out/prod/summary.json`);
6. the G2.5 invariants are empty.


## 6. Deviations the phase expects to record

Each line goes into `docs/deviations.md` before a gate accepts it (D12). The "Prod" column says what changes
for familyclaw.

### 6.1 Port deviations

| id | Original | Go | Prod | Source |
|---|---|---|---|---|
| P2-DV-1 | the streaming consumer assembles batches in the order LLM calls finish | commit in `global_idx` order (one of Python's possible orders) | batch composition and insert order no longer depend on LLM latency; the data is the same | 04 §10 #1; 14 §4.1 #1 |
| P2-DV-2 | `CoalescingEmbedder` merges concurrent embedding requests (4 slots, depends on the scheduler); one `llm_requests` row (`embedding_document`, `input_count`, tokens from the response) per merged request (embedding_coalescer.py:211–215 → embedding_utils.py:163) | no coalescer: per-chunk requests, sliced by `batch_size`; one `llm_requests` row per request | more HTTP requests to OpenRouter and more `llm_requests` rows with fewer tokens each, the sums are the same; texts and vectors are the same; replay is keyed by text; `hsdump` compares the `embedding_*` scope by sums (§5 G2.4); in Python the number of rows depends on timing in prod mode too (14 §4.1 #2) | 04 §5.2; 14 §7.4 |
| P2-DV-3 | the document groups of one call run in parallel (`Semaphore(8)`) | sequentially | multi-document batches are slower; Hermes sends one item at a time | 04 §2.1 item 5, §10 #2 |
| P2-DV-4 | without pg_trgm the resolver switches to `"full"` mode | pg_trgm is required (it is in the schema), `"full"` removed | none (the extension is installed) | 04 §6.2 item 2 |
| P2-DV-5 | `retain_batch_enabled` turns on the provider's Batch API | a config with `true` is rejected at startup | none (false by default) | 04 §4.1; 08 §3.3 |
| P2-DV-6 | `content` can be a list of blocks (text/image/file), attachment placeholders | string only; a block list → 400 with a fixed text; the placeholder check in a string is kept | none (Hermes sends strings) | 01 §4.1, §4.7 item 1; D9 |
| P2-DV-7 | multi-LLM chains, `route_for(metadata)`, the `fact_filter`/`llm_request`/`model_call` extensions | absent; the corresponding env is rejected | none (not set, 17 F2) | 08 §6, §13; 16 §8 |
| P2-DV-8 | `error_message` = message + `\n\nTraceback:\n…`, Python class names | `"<PythonClass>: msg"` per a class mapping table, no traceback; `hsdump` compares the part before `\n\nTraceback:` | error texts in the operations API are shorter | 10 §14 item 3; 07 §14 |
| P2-DV-9 | the delta path's in-batch semantic links in float32 via BLAS | float64; the weight of each such link differs by up to ~2e-6 (measured in P2.21 at 1536 dimensions), at the 0.7 boundary and with top-k ties the sets may differ | a rare difference of one link near the threshold, weights in the 6th digit; the rule in `tables.yaml`: semantic `float_tol: 1e-5`, pairs within 1e-5 of 0.7 are not compared (§5 G2.4) | 04 §8.3, §10 #7 |
| P2-DV-10 | `sanitize_value` removes lone surrogates from `\udXXX` | the own JSON decoder removes them the same way; if full equality cannot be reached, this line describes the remainder | none expected | 08 §2.3; 04 §11 |
| P2-DV-11 | Ollama native `/api/chat` | only `/v1` | none | 08 §3.3 |
| P2-DV-12 | the Gemini request body is built by the SDK | own body; equality at the logical request level | none (Gemini is not in prod) | 08 §5 |
| P2-DV-14 | `json_repair` on the last parse attempt | a port; mismatches found by fuzzing are listed | only on broken LLM responses | 08 §2.3, §17 item 5 |
| P2-DV-15 | the trigram probe and picking the best candidate on equal scores go in the order `similarity DESC, e.id`; `e.id` = `gen_random_uuid()`, so on a tie the choice is random between runs | tie-break `LOWER(canonical_name), canonical_name` instead of `e.id` (one of Python's possible outcomes); patch RP-5 in the recordings | on equal scores of two existing entities Go consistently picks the same one; Python picks a random one | 04 §6.2 items 3–4; 14 §5 |

### 6.2 Reference patches (D5, harness only)

| id | Patch | When needed | Consequence for prod |
|---|---|---|---|
| RP-2 (phase 0) | the streaming retain consumer orders items by `global_idx` | in G2.3 (MockLLM) — always; in replay — if delaying LLM responses in the proxy does not stabilize H6 on multi-chunk documents | none (Go works this way, P2-DV-1) |
| RP-4 (phase 0) | `_GROUP_CONCURRENCY = 1` | if the corpus contains multi-document calls in an exact gate | none (P2-DV-3) |
| RP-3 (phase 0) | content-based tie-break in `fetch_temporal_neighbors` | only if P2.36 finds that Python itself picks neighbors with the same `event_date` unstably | requires the same change in Go → becomes a deviation |
| RP-5 (new) | trigram probe `ORDER BY similarity DESC, LOWER(e.canonical_name), e.canonical_name` and the same candidate order in scoring | always, in all phase 2 recordings | none for prod Python (the patch is harness-only); Go always works this way (P2-DV-15) |

### 6.3 Fix candidates (reproduced; a list for the user)

| id | Behavior of the original | Source |
|---|---|---|
| FC-1 (phase 0) | the final ANN pass writes a semantic self-link for each unit (weight 1.0), which takes 1 of the 20 neighbor slots | 17 F4; 04 §8.3 |
| P2-FC-2 | `is_first_batch = (idx == 1)` is global across different documents in packed sub-batches | 10 §9.2, §14 item 7 |
| P2-FC-3 | the delta path passes the outbox callback into the transaction of every batch (duplicate `retain.completed` rows are possible) | 04 §9.3 item 7 |
| P2-FC-4 | the causal indexes of the second half after an overflow split are computed relative to the half but applied to the whole chunk | 04 §4.1 |
| P2-FC-5 | the streaming path attributes all unit ids to content 0; delta returns per-chunk lists rather than per-item lists | 04 §2.4, §9.3 item 8 |
| P2-FC-6 | the parent error summary: `Counter.most_common` with ties broken by the row order of a query without `ORDER BY` | 10 §6; 07 §4.5 |


## 7. Risks and fallbacks

| # | Risk | Likelihood / cost | Signal | Fallback |
|---|---|---|---|---|
| 1 | Python itself is nondeterministic on part of the corpus: chunk completion order, ties in `fetch_temporal_neighbors` (`ORDER BY event_date LIMIT 20`, many identical `mentioned_at`), entity scoring ties between equal candidates (order `similarity DESC, e.id`, and `id` is random — closed by RP-5/P2-DV-15), `created_at` inside a transaction | high / gate G2.4 unreachable | the `--python-control 2` control in G2.4 diverges | in order: delay LLM responses (14 §7.7); RP-2/RP-4; for ties — check that the same physical insert order gives the same result (autovacuum off, the same SQL, the same insert sequence); otherwise RP-3 + DV; as a last resort — compare temporal links with weight 0.3 as tie groups |
| 2 | Byte drift of LLM requests: the Pydantic schema text (prod pydantic 2.14.4, not 2.12.5 from the lock, 17 F1), `json.dumps`, the `str.format` asymmetry, empty lines in prompts | high / every replay miss | `replay_miss` with a diff against the nearest recording | goldens only from the prod venv (§2 item 3); P2.4 before any pipeline code; the nearest-recording diff (14 §7.6) pinpoints the spot |
| 3 | Scope: ≈21k production lines and 59 agent-days vs 1.5–2 weeks in the original estimate | high / schedule slip | track C not closed by mid-term | the "prod path first" order (G2-prod), moving P2.13/P2.14/P2.33/P2.34 past phase 6 (question Q1) |
| 4 | Delta path: float32 BLAS and an unstable `argpartition` | medium / false `memory_links` diffs | the diff is only in the semantic links of delta scenarios | the P2-DV-9 rule in `hsdump`; if it triggers often — compute in-batch similarity in SQL (`<=>`) on both sides (a reference patch) |
| 5 | Unicode semantics (`\w`, `\b`, `\d`, `\s`, `str.lower`, `str.strip`) in entities, MockLLM, memory defense | medium | fuzzing finds crashers | phase 1's `internal/pyre`; hand-written scanners instead of lookaround; regexp2 only where it cannot be avoided |
| 6 | Fixture recording speed and cost: a reasoning prod model, `max_completion_tokens ≥ 16000` | medium / money and Mac time | long P2.2 recordings | a budget from the P0.19 measurements before starting; record once, commit the synthetic part; the private corpus is small (8 retains, 17 §3.5–3.6) |
| 7 | The minimal worker diverges from the full phase 4 version | low | a rewrite in phase 4 | write directly in the 07 §14 packages, SQL verbatim, the to-do list in `doc.go` |
| 8 | The mock gate's lexical devstub embeddings do not catch real-vector problems (Cyrillic and umlauts drop out of them, 13 §1.3) | low | G2.3 green, G2.4 red on links | G2.4 is mandatory; G2.3 serves fast cloud runs |
| 9 | `INSERT … SELECT unnest … RETURNING` has no order guarantee per the spec | low | id ↔ fact mismatch | the same SQL as Python; `WITH ORDINALITY` only if a test fails (04 §14) |


## 8. Questions for the user

Only what changes the amount of work. Until answered, the "default" values apply.

- **Q1. Non-prod retain features: do them now or after cutover?** Anthropic and Gemini (P2.13, P2.14),
  entity labels and the modes `verbose`/`verbatim`/`custom`/strict schema (P2.34), the memory defense regex editor
  (P2.33; `parse_policy` stays). None of this is turned on in familyclaw (17 F2, F3). Deferring saves
  ≈6–8 agent-days. Default: do them in phase 2, but after G2-prod.
- **Q2. An OpenRouter key as a secret in the cloud sandbox?** If yes, P2.2 and the P2.34 recording become CLOUD-OK and do not
  wait for the Mac. Default: record on the Mac. (If the question was already closed in phase 0, skip it.)
- **Q3. Fix candidates FC-1…P2-FC-6 (§6.3): reproduce or fix?** Default (D12):
  reproduce all. Fixing any one = a reference patch for recording + a Go change + a line in deviations; for FC-1
  (semantic self-links) also recomputing the invariant and the effect on the recall graph in phase 3.

## Decisions to revisit

1. **D5, "id tie-breakers on LIMIT queries".** For retain this gives no determinism between runs: `id`
   is `gen_random_uuid()`, its values differ between two runs (14 §5), so `ORDER BY event_date, id`
   picks different neighbors just as without a tie-break. Proposal for `fetch_temporal_neighbors` (it has no `id` in
   ORDER BY): do not add `id`; rely on the same physical insert order (the same SQL,
   the same sequence, autovacuum off, no parallel plans, 14 §5) and check this with the
   Python-vs-Python control in G2.4. A content-based tie-break (RP-3) only if the control shows instability.
   The trigram probe is different: it already has `ORDER BY similarity(...) DESC, e.id` (04 §6.2 item 3), and the best candidate
   is the first strictly greater one in that order (item 4), so physical order does not help and ties are decided by the random
   `e.id`. For it a name-based tie-break is adopted: RP-5 in the recordings and P2-DV-15 in Go.
2. **An explicit `$now` from Go instead of SQL `now()`** (recommendation of 04 §7.1, §12). Rejected: Postgres under libfaketime
   is frozen on the Mac and on Linux (14 §6.1 #6, #8), so SQL texts can be ported verbatim (03 §6.2) without a
   deviation. Go uses its own `clock` only where Python takes `datetime.now()`.
3. **The boundary between phases 2 and 4 (worker).** The brief puts the queue in phase 4, but the Hermes prod path is async retain only
   (17 §2), and the dump compares `async_operations`. The minimal worker moves to phase 2 (§1.3, P2.31,
   P2.32); phase 4 adds retries, defer, recovery, the scheduler, webhook delivery and TLA+.
4. **D10, prod path first.** A two-stage gate is proposed: G2-prod opens phase 3, G2-full closes phase 2.
   If the user agrees (Q1), the non-prod part moves to a "phase 2b" after phase 6.
5. **D9, memory defense regex "in scope".** In prod the policy is off (17 F2, F3; 16 §8 corrects 10 §3.2).
   Proposal: `parse_policy` is required (via a config PATCH), the editor is part of G2-full, not G2-prod.
6. **Recording the phase 2 fixtures with auto-consolidation off.** This is a difference of the harness profile from the prod config, not of
   server behavior. The alternative — record with consolidation and ignore observations until phase 4 — is worse:
   consolidation changes `memory_units.consolidated_at` and writes observations, and the phase 2 dump would become unreachable.
   Phase 4 re-records the corpus in `replay-or-record` mode (the retain keys will match).
7. **Starting phase 3 in parallel.** Recall reads the DB, not the retain code. Phase 3 can start right after phase 1
   on DBs filled by the Python reference (one schema, 03 §5), rather than after phase 2. This shortens the overall
   calendar by 2–3 weeks. The plan coordinator decides.
8. **The embedding coalescer** (question 04 §14 item 4, 14 §13.2 item 5) is not decided in D1–D12. Decided here: do not port it
   (P2-DV-2). In prod the number of HTTP requests and `llm_requests` rows for embeddings changes (the sums are the same);
   the harness compares the `embedding_*` scope by sums (§5 G2.4). The alternative — an exact port of the coalescer (4 slots,
   `sleep(0)`, FIFO packing) — does not give row equality even for Python-vs-Python in prod mode.
9. **Startup probes.** The harness profiles do not set `SKIP_LLM_VERIFICATION=true`: `verify_connection` and the embedding
   probe are ported (P2.9, P2.11) and compared in the "server start" step. The alternative (turn the probes off in
   both profiles and keep a golden for the probe body) is cheaper, but leaves the prod startup path unchecked.

## 9. Starter prompt for an autonomous session of this phase

```
You are implementing phase 2 (Retain) of the Go port of Hindsight 1.3.0 in the repository
/Users/dev/joy/hindsight-go-port (working copy). Plan: docs/plan/phase-2-retain.md — read all of it,
then docs/deviations.md and the phase 0/1 report. Research — docs/research/ (04, 08, 09, 10, 14, 16, 17).

Rules:
- Start with P2.0. Do not write server code until P2.0 is green. Take tasks in the dependency order of §4;
  one task = one session (up to 2 agent-days; the plan has no longer tasks); a task is closed only when its
  check command is green. Until P2.30/P2.31, end-to-end checks go through `hsrun drive` (P2.21b), not through the gates.
- Extend the phase 0/1 artifacts (corpus/, recordings/, tools/pyoracle, render_goldens.py, dump_schemas.py, profiles,
  internal/config, internal/operations, the P1.25 primitives), do not duplicate them. Ids: P2-DV-n, P2-FC-n, RP-n.
- reference/ is read-only. Prompts and schemas come only from the Python goldens (prod venv), byte for byte.
- All sorts are stable, keys as in Python; time.Now only via internal/clock; maps do not affect output.
- SQL is ported verbatim; golden SQL is the per-step `log_statement=all` capture. Postgres in the harness runs under libfaketime.
- A gate accepts any mismatch with Python only after a line in docs/deviations.md (§6 of the plan).
  If you are not sure a mismatch is acceptable, reproduce the original.
- Do not do MAC-ONLY tasks (P2.3, P2.37) in the cloud; mark them as pending. P2.2 and the P2.34 recording go, per D13, against
  hsfakellm (profile exact-fake) without a key; there are no paid LLM calls.
- G2-prod = synthetic + LoCoMo + retain-faults in the cloud; the private P2.37 is a sign-off on the Mac, it does not block
  the start of phase 3, but is required before the phase 6 shadow.
- The phase is closed when scripts/gate/phase2.sh --full is green twice in a row and P2.37 is done. After G2-prod and
  after G2-full write a report (gates, token spend on fixture recording, assumptions, unanswered questions Q1–Q3)
  and stop.
```

## Review: accepted and rejected findings

The numbers F1–F21 are the order of the findings in the adversarial review of the plan (2026-12-03).

| id | Finding | Decision | Reason and what changed |
|---|---|---|---|
| F1 | task checks refer to gates and drivers that do not exist yet | accepted | added the engine driver P2.21b (`hsrun drive`), it is the check for P2.22–P2.29; G2.3 only from P2.30/P2.31; P2.11 and P2.25 are checked on the phase 0 recordings (P0.19) instead of depending on P2.2; the `llm_requests` comparison from P2.12 moved to P2.27c |
| F2 | G2.6 is unreachable: the real "now" in the prompt and a Jaccard calibration that does not exist | accepted | G2.6 only on scenarios with an explicit `event_date` and with `--normalize-times`; thresholds and the formula are computed in P2.38 from its 5 Python runs (14 §2 class A, §7.3; H9 does not calibrate links) |
| F3 | phase 1's DV-09 does not let Go start with `VECTOR_INDEX_MIN_ROWS=1e9` | accepted | P2.0 edits phase 1's DV-09 (0 or ≥1e9) and checks the startup and the absence of `idx_mu_emb_*`; P2-DV-13 removed; §2 item 5 corrected (Python plans coverage on every retain, ME:24763+) |
| F4 | `PATCH /memories/{id}` and the reprocess route are not planned anywhere | accepted | task P2.30b (+700 lines, 1.5 days), part of G2-full |
| F5 | without the coalescer the `llm_requests` rows change, and G2.4 compares them exactly | accepted | confirmed by the code (embedding_coalescer.py:211–215, embedding_utils.py:163); the `embedding_*` scope is compared by sums, P2-DV-2 and decision 8 extended |
| F6 | the trigram probe breaks ties with a random `e.id` | accepted | confirmed by 04 §6.2 items 3–4; RP-5 + P2-DV-15 (name-based tie-break), a corpus lint rule and the `entity-tie` scenario; decision 1 corrected |
| F7 | the DV-9 rule is uncheckable and contradicts the 1e-12 tolerance | accepted | option (a): semantic `float_tol: 1e-5` (refined by the P2.21 measurement) and exclusion of the band around 0.7 in `tables.yaml`; temporal/causal stay at 1e-12 |
| F8 | the mock gate is nondeterministic, random vectors give no links | accepted | G2.3 on devstub lexical embeddings, `--python-control 2`, RP-2 on Python always |
| F9 | no gate checks the outbox path | accepted | the `webhook` scenario family (sync retain, `WORKER_ENABLED=false`, comparison of pending `webhook_delivery`); delivery is phase 4 |
| F10 | the append fold scenario depends on the poll tick | accepted | steps `WORKER_ENABLED=false` → append ×N → restart with the worker; a lint rule for the `fold` tag |
| F11 | extraction error paths are not checked end to end | accepted | task P2.34b (`corpus/retain-faults`, recordings against a scripted devstub, CLOUD-OK), part of G2-prod |
| F12 | startup probes are not ported | accepted | `verify_connection` and the embedding probe in P2.9/P2.11, the start step is part of G2.4 items 1–2; the alternative is decision 9 |
| F13 | tasks longer than one session | accepted | P2.27 → P2.27a/b/c, P2.36 → P2.36 + P2.36b with a triage timebox; maximum task length 2 days, the rule in the starter prompt refined |
| F14 | "prod path first" contradicts the dependencies, G2-prod requires MAC-ONLY | accepted | P2.33 removed from the P2.36 dependencies; G2-prod = synthetic + LoCoMo + faults; P2.37 is a sign-off before the phase 6 shadow; also added the missing dependency of P2.36 on P2.28 |
| F15 | duplication of phase 0/1 artifacts and id conflicts | accepted | paths moved to `corpus/`, `recordings/`, `tools/pyoracle`, `render_goldens.py`, `dump_schemas.py`, `harness/profiles/`; ids prefixed P2-DV/P2-FC, patches are phase 0's RP-n; the config/operations/history/store lines cut (−1 420 lines); P2.3, P2.4, P2.5, P2.22, P2.29, P2.31 re-estimated (−3 days, not −3…−5: the new scenario families keep P2.1 at 1 day) |
| F16 | a per-document private corpus loses item boundaries and append history | accepted | P2.3 is built from the `task_payload` of the 8 child operations; anonymization per phase 0 Q4; check of 38 chunks and 1 append |
| F17 | Python SQL cannot be rendered statically | accepted | golden SQL is the per-step `log_statement=all` capture, multiset comparison in G2.3/G2.4 |
| F18 | the `openrouter` embedding provider is not checked | accepted | a request golden via an httpx mock and the GUC value in P2.4/P2.11, compared in G2.1 |
| F19 | retain entry behaviors are not named in the tasks | partly accepted | `_carry_document_tags_onto_appends` and `fail_on_extraction_errors` — in P2.29, the append-without-tags scenario — in P2.1; `_supersede_by_newer_retain_of_same_document` is on the execution path (ME:4590), not on the failure path, so it is ported in P2.31, and only the retry scenario moves to phase 4 |
| F20 | the new invariants are not checked on Python | accepted | G2.5: `phase2.sql` first on Python dumps; a query that fails on Python becomes a comparison with Python or a line in deviations |
| F21 | the critical path and the fuzzing and recording budgets are not justified | accepted | P2.28 taken off the critical path (20.5 days); G2.2 — 1e6 once, 1e5 in the repeats, oracle measurement in P2.5; the P2.2 budget from the P0.19 measurements |

Review result: 21 accepted (one partly), 0 rejected. Phase estimate after the edits: ≈ 21 100 lines of production Go
(+≈ 9 500 of tests, ≈ 1 000 of Python tools), 46 tasks, ≈ 59 agent-days sequentially, critical path
≈ 20.5 agent-days, ≈ 5 calendar weeks with three parallel sessions.

