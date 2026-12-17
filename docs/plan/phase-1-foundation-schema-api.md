# Phase 1 — Foundation, schema, API, banks, documents

Status: plan (planner, 2026-12-03), all sections filled in. Input: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12), inputs/research-digest.md, notes docs/research/01–17.

Reference shorthand: `NN §x` = `docs/research/NN-*.md`, section x. `ME` = `hindsight_api/engine/memory_engine.py`.
All Python paths are relative to `reference/hindsight-api-slim/hindsight_api/`.

## 1. Goal and scope of the phase

**Goal.** Lay the foundation that all later phases build on, and bring to parity with Python 1.3.0 the part of the
HTTP API that needs no LLM: DB schema, banks, documents, memory reads, operations, statistics.
At the end of the phase the Go server opens a copy of the familyclaw production DB without a single DDL statement
and answers every route of the phase the same way Python does.

**In scope.**

1. Foundation (D2); each package is checked by differential fuzzing against CPython with zero mismatches:
   `internal/pyfmt`, `internal/pyjson`, `internal/pyre`, `internal/pyiso`, `internal/ids`,
   `internal/tokenizer` (14 §11, 10 §12, 08 §16, 01 §7, 15 §1/§7, 16 §7). `internal/clock`, `tools/pyoracle`,
   `internal/harness/oracle`, `go.mod`, `.golangci.yml` and `hsrun` were already built in phase 0 (P0.1, P0.3, P0.13);
   phase 1 only extends them.
2. Configuration: the kept env variables (08 §11.2) plus all 64 fields of `_CONFIGURABLE_FIELDS` (08 §11.1),
   including fields of dropped features (their values are inert but visible in `GET /config`); parsing with Python
   semantics, the global ← bank resolver (08 §12), validation of `memory_defense` via `parse_policy` (16 §8).
   Detection of the embedding dimension and `embedding_model_id` at startup (the `MODEL_DIMENSIONS` table,
   `EMBEDDINGS_OPENAI_DIMENSIONS`, a probe request `["test"]`); without them `vector(N)` and the
   GUC `hindsight.embedding_model` cannot be created (P1.35).
3. API key authentication and the no-authentication mode (08 §13, 01 §4.4).
4. Schema (D8): embedded bootstrap DDL from a `pg_dump` of Python 1.3.0, revision and fingerprint check, advisory
   lock, dimension and native text search reconciliation, routines, per-bank HNSW indexes (03 §2.2, §3, §5).
5. pgx pool + GUCs on every connection, including `hindsight.embedding_model` (03 §5, 10 §8, 12 §0).
6. Conventions of the storage layer `internal/store/pg` (03 §6, 11 §5 risk 1, 16 §6).
7. HTTP skeleton (D3): an ordered Starlette-compatible router, a FastAPI-compatible binder/validator,
   golden 422s, X-Ignored-Params, bank aliases, admission, gzip, errmap, `BASE_PATH` (route prefix);
   `/openapi.json`, `/docs`, `/docs/oauth2-redirect`, `/redoc` serve the same bytes as the running reference
   (the phase 0 check C3 snapshot, per `BASE_PATH` variant), not the committed `hindsight-docs/static/openapi.json`
   (01 §3, §3.4, §4.4, §6, §7).
8. Response structs with `null` and pydantic field order (01 §4.4, 15 §3).
9. Routes of the phase (≈52 operations out of 132 in `openapi.json` + the hidden `GET /v1/version`):
   - monitoring: `/health`, `/health/ready`, `/health/live`, `/version`, `/v1/version`, `/metrics` (01 §2, 17 §1);
   - banks: list, PUT/PATCH/DELETE, `DELETE /memories` (clear), stats, memories-timeseries, aliases (4),
     config (3), `/v1/bank-template-schema`, 410 stubs for profile/background, `POST /health/llm` with the flag off
     (01 §2, §4.6, §4.7; 11 §2.4, §2.8; 12 §4; 16 §2);
   - documents: list, GET, PATCH (tags/scopes), DELETE with cascade, chunks, chunk by id, history, `/tags`
     (01 §4.6; 11 §2.3, §2.7; 16 §5);
   - memory: `/memories/list`, `/memories/{id}`, `/memories/{id}/history`, `/graph` (11 §2.6, §2.7; 16 §6);
   - entities: list, detail, entity graph, 410 on regenerate (12 §1; 16 §6);
   - operations: list/get/cancel/retry/delete (12 §6.5, 10 §6);
   - LLM request log and audit: reads + audit writes via a decorator (11 §2.7, 01 §4.3);
   - `POST /prompts/preview` — skeleton only: request model, validation, bank 404, config resolution;
     rendering is wired in phases 2/4/5 (11 §2.6, 09 §1);
   - `GET /document-transfer` (410);
   - deferred features behind a config flag are forced off in Go (DV-04), and the routes answer the same way
     as Python with the flag off: 22 knowledge-bank routes → 404 `{"detail":"Not Found"}` (`knowledge/routes.py`
     `_require_enabled`); `files/retain` → 404 with the text about `ENABLE_FILE_UPLOAD_API`; six L routes
     (`POST /document-transfer`, `POST /document-transfer/export`, `POST /transfer/export`, `POST /transfer/import`,
     `POST /clone`, `GET /v1/default/files/download/{key:path}`) → 404 with the fixed
     export/import/clone texts (01 §4.6; `http.py` ~8645, 8700, 8780, 8878, 8982, 9093), at the same point in the
     handler as in Python (after the dependencies); `GET /attachments/{id}` (no flag) → 404 `Attachment not found`
     (01 §2, §4.4, §4.6; D9).
10. Delete cascades that need shared primitives of later phases: cleanup of stale observations
    (`delete_stale_observations_for_memories`, `pg/writes.py:240-335`), relink/entity-prune queues with
    a `mention_count` decrement, enqueueing consolidation/graph_maintenance/refresh in `async_operations`
    in Python's order (11 §2.3, §2.4; 16 §6; 06 §4.3; 04 §7.1; 12 §6.1, §6.3).

**Out of scope** (where it goes):

- retain, `PATCH /memories/{id}` (curation with embeddings), reprocess, dry-run-extract, prompt preview rendering
  for retain → phase 2 (11 §2.5, §2.6; 04);
- recall, the `RecallRequest` tokenize_query validator → phase 3 (05; 01 §4.1);
- worker/poller, webhooks (CRUD and delivery), observations maintenance (`/observations*`, `/consolidat*`,
  `DELETE /memories/{id}/observations`, `/observations/tree`) → phase 4 (07; 11 §2.4; 12 §1);
- reflect, mental models, pages, directives, bank template import/export (`/import`, `/export`), MCP → phase 5
  (06; 12 §2–§5; 02);
- transfer, admin CLI → "later" (12 §7–§8); knowledge banks, attachments, file parsers → deferred (D9).
  D9 decision on transfer: in phase 1 only the "flag off" responses (see above); the full implementation is "later";
  the SciFact gate seeds the bank through Python on the shared DB (phase 6, DV6-06). Question Q6 (§8).

**Worker state.** In phase 1 the poller does not start: operations enqueued by cascades stay `pending`.
This is deliberate: the minimal worker (retain, graph_maintenance) comes with phase 2 (P2.31–P2.32), consolidation and
the other task types with phase 4. Phase 1 Python comparisons run with the profile
`harness/profiles/p1-ref.env` (§4.0): the worker and the maintenance loop are off (01 §4.4 lifespan; 13 §1.4; 07 §8).

## 2. Preconditions

From phase 0 (the phase 0 gate is green):

1. The reference Python venv is built from the prod freeze (17 Appendix A as constraints, Python 3.12.3), **not** from
   `uv.lock`: fastapi 0.165.0, starlette 1.10.0, pydantic 2.14.4, dateparser 1.5.1, toktok-rs 0.5.0 (17 F1, §2).
   All phase 1 golden files (422, openapi, responses) are captured from this venv.
2. pg0-embedded 0.18.1 (PG 18.7, pgvector 0.8.7) works on the Mac and in the cloud sandbox (03 §4, 17 §2).
3. Phase 0 gate G2 confirmed the null policy: Python 1.3.0 returns `"trace": null` in recall (01 §4.4, §8 G2).
   If the gate showed the opposite, task P1.18 switches to exclude-none per the route table (01 §4.1).
4. `hsdump` (14 §8) with a policy for all 30 tables, including `bank_stats_cache` (16 §2) and
   `async_operations.result_metadata.document_events` (16 §5).
5. The standalone harness of a `mock` LLM + lexical embeddings (the stub from system-tests, run separately, 13 §1.3, §2)
   brings up the Python server without keys.
6. `docs/deviations.md` has a "Reference patches" section (D5).
7. There is a procedure for a read-only `pg_dump` from familyclaw (the `$SSH`/`$PSQL` prefixes from the 17 intro).
8. Phase 0 artifacts that phase 1 **extends rather than recreates**: P0.1 (`go.mod`, `Makefile`,
   `.golangci.yml` with `forbidigo`, `scripts/harness/guard-private.sh`, the private paths `corpus/private/`,
   `recordings/private/`, `*.dump`); P0.3 (`internal/clock` Real/Fixed/File, `cmd/hsrun`, the profiles
   `harness/profiles/{exact,prod,exact-mock}.env`); P0.6–P0.8 (`hsdump`, the response normalizer, scenarios);
   P0.13 (`tools/pyoracle/server.py`, `internal/harness/oracle`). The reference variable is phase 0's `$REF_PY`.
9. Results of the phase 0 checks in `docs/research/18-phase0-checks.md`: C3 (snapshot of the reference's `GET /openapi.json`,
   `testdata/openapi/`), C5 (body of the startup embedding probe request), C6 (`SHOW hindsight.embedding_model`
   for `openai`+base URL and `openrouter`). If C3 did not capture `/docs`, `/redoc` and the `BASE_PATH` variant, P1.16
   captures them.

If item 5 is not ready, task P1.32 does it itself (+0.5 day).

## 3. Go packages and line estimate

The estimate is hand-written Go lines; generated code and the SQL asset are counted separately. Source: the
notes' estimates, cut down to the phase 1 scope.

| Package | Contents | Prod | Tests | Estimate source |
|---|---|---|---|---|
| `internal/ids` (`internal/clock` comes from P0.3) | UUID/hex with injection | 60 | 50 | 14 §11 |
| `internal/embeddings/dimension` | `MODEL_DIMENSIONS`, `EMBEDDINGS_OPENAI_DIMENSIONS`, probe request, `provider_name`, `embedding_model_id` | 250 | 150 | 08; 12 §0; 14 §7.4 |
| `internal/pyfmt` | `str.format` + `escape_for_prompt`, strip/isspace, split/splitlines, code point slices, lower/casefold, isoformat, strftime subset, round-half-even, repr | 700 | 500 | 10 §12, §14; 09 (digest HIGH RISK) |
| `internal/pyjson` | ordered `json.dumps` encoder (separators, indent, ensure_ascii, float repr, default=str), `OrderedMap`, order-preserving decoder | 500 | 300 | 08 §16, §17; 10 §7 |
| `internal/pyre` | Unicode `\w \b \d \s`, regexp2 wrapper for lookaround | 300 | 200 | 05 (digest HIGH RISK), 16 §8 |
| `internal/pyiso` | Python 3.12 `datetime.fromisoformat` + three ways of handling `Z` + placeholder years | 250 | 200 | 01 §4.1, §7 |
| `internal/tokenizer` | pkoukk/tiktoken-go, o200k/cl100k, `Count/Truncate/TruncateMany` | 120 | 250 | 15 §1, §7 |
| `internal/config` (+ generated field table) | env parsing, defaults, `StaticConfig` / `BankConfig` (all 64 configurable fields), forced-off flags, refusal of unsupported backends | 1 950 (+~1 500 gen.) | 700 | 08 §11, §16 |
| `internal/configresolver` | merge, update validation, persist/reset, `parse_policy` | 1 000 | 500 | 08 §12, 16 §8 |
| `internal/db/{dburl,pg0,pool,tx,fq}` | URL, pg0 CLI, pgxpool + GUC, savepoints, `BeforeCommit`, `RetryTx` | 1 300 | 700 | 03 §10, 16 §3 |
| `internal/db/schema` (+ SQL asset ~1.7k lines) | bootstrap/verify/lock/dim/text-search/routines, per-bank indexes | 1 100 | 600 | 03 §10 |
| `internal/store/pg` (phase 1 part) | banks, documents, curation, counts, operations, tags, time filter, graph view, sweep/enqueue | 2 400 | in integration tests | 16 §6, §7; 11 §2.3–§2.7; 03 §6.2 |
| `internal/httpapi/{router,middleware,admission,errmap,binding}` | HTTP skeleton, `BASE_PATH`, snapshots of `/openapi.json`/`/docs`/`/redoc` | 2 150 | 1 500 | 01 §7 |
| `internal/httpapi/apireq` | oapi-codegen v2.9 `nullable-type` (~9.5k gen.) + `ApplyDefaults`/`Validate` | 800 | in binding | 01 §6, §7 |
| `internal/httpapi/apiresp` | generated from the C3 snapshot (`testdata/openapi/served.json`) in property order (~4k gen.) + hand-written OpenRow | 300 | 200 | 01 §4.2, 15 §3 |
| `internal/httpapi/handlers` (≈60 of 102) | handlers of the phase's routes + "flag off" responses for transfer/files | 2 450 | in httpdiff | 01 §7 (4 500 for all) |
| `internal/auth/apikey`, `internal/engine` (skeleton) | key, lazy `Authenticate`, typed errors, health | 720 | 300 | 08 §16, 10 §12 |
| `internal/banks` (+aliases, caches, bank_life, config glue) | lazy create, delete/clear, list, update, aliases, caches | 1 900 | 800 | 11 §3, 12 §10, 16 §2 |
| `internal/operations` (+metadata, submit subset) | list/get/cancel/retry/delete, parent aggregation, enqueue | 1 300 | 600 | 12 §10, 10 §6, 16 §5 |
| `internal/documents` (+history read) | get/list/chunks/chunk/history/PATCH/DELETE | 1 000 | 500 | 11 §3, 16 §5 |
| `internal/memories`, `internal/observations/history` | list/get, observation history | 300 | 200 | 11 §2.7, 16 §6 |
| `internal/entities`, `internal/graphview` | entity list/detail/graph, `/graph` | 600 | 300 | 10 §2.21, 12 §1, 16 §6 |
| `internal/tags` | `TagsMatch`, `TagGroup` union, SQL builders, fuzzy resolution, trigrams | 600 | 300 | 05 §7, §10 |
| `internal/stats` (+ tag listing) | stats + cache table, timeseries, `/tags` | 650 | 300 | 12 §4, §10; 16 §6 |
| `internal/llmtrace`, `internal/audit` | reads + audit write decorator | 700 | 300 | 11 §2.7, 01 §4.3 |
| `internal/prompts/preview` (skeleton) | model, validation, config | 150 | 100 | 11 §2.6 |
| `cmd/hindsight-api` | flags, pre-bind probe, signals, startup order | 300 | 100 | 01 §1.1 |
| `tools/*` | `pyoracle` registries (extension of P0.13), `schemasnap`, `schemadump`, `routesgen`, `genresp`, `configscan`, `specdiff`, `httpdiff` (+ time shape classes), `splitproxy`, `funcscan`, Go mode of `hsrun` | 2 750 | — | 03 §10, 01 §8, 13 §5.1 |
| **Total** | | **≈26 050** (prod ≈23 300 + tools ≈2 750) | **≈8 450** | |

Generated code ≈15k lines (oapi-codegen + `genresp` + config table) and the SQL asset ≈1.7k are not in the total.

**Re-estimate against the source document.** The original phase 1 estimate was 0.5–1 week (brief, "Phases & gates").
It is 3–4 times too low:

- the HTTP layer alone per 01 §7 is 8 100 lines + 3 000 tests; the DB layer alone per 03 §10 is 7 400; config per 08 §16 is
  2 900; note 16 §11 added 3 300 lines that were not in 01–15, and most of them (aliases, caches,
  curation SQL, counts, document history, time filter) are needed precisely in phase 1;
- phase 1 under this plan is ≈34.5k hand-written lines (prod + tools + tests), a third of the whole 70–100k range;
  the original plan gave it about 10 % of the time;
- the pace of the source document (70–100k in 6–9 weeks ≈ 1.3–1.9k lines per cycle-day) gives 18–27 cycle-days for
  34.5k lines; the bottom-up estimate by task (§4) is ≈39 cycle-days sequentially (after review: −0.75 day because
  phase 0 already delivered the skeleton, clocks and oracle; +2.75 days for embedding dimension detection,
  the Go mode of `hsrun` and the `p1-ref` profile, 64 config fields, transfer responses, `BASE_PATH`, the function list generator,
  the seed recipe).

**Result: ≈39 cycle-days sequentially; with three parallel sessions (foundation / DB+config / HTTP skeleton,
then domains) the critical path is ≈20–22 cycle-days ≈ 4 calendar weeks.** Milestone 1A (prod path, see §4 and
Appendix A) is ≈14–15 days of critical path: ≈8.5 days up to P1.20 (tracks D+C and H, with P1.19 in 1A).

Side conclusion for the overall estimate: if phase 1 is ≈34.5k, the port total will land at the upper bound of 70–100k or above.

Assumption: "cycle-day" = 8 hours of work of an autonomous agent with checks; the task estimates in §4 are in
cycle-days and lines.

## 4. Tasks

### 4.0 Shared conventions for all tasks

- Test environment variables: `$REF_PY` — the python of the phase 0 reference venv (name from phase 0); `HS_PG_URL` —
  the test Postgres (pg0 0.18.1); `HS_PY_URL` / `HS_GO_URL` — the running Python and Go servers. Build tags:
  `oracle` (differential tests against CPython via `internal/harness/oracle`), `integration` (needs Postgres).
- **Phase 1 reference profile** `harness/profiles/p1-ref.env` (created by P1.19) = phase 0's `exact-mock.env` plus:
  `HINDSIGHT_API_WORKER_ENABLED=false`; `CONSOLIDATION_RECONCILE_INTERVAL_SECONDS=0`,
  `RETENTION_SWEEP_INTERVAL_SECONDS=0`, `OPERATION_CLEANUP_INTERVAL_SECONDS=0`, `ATTACHMENT_SWEEP_INTERVAL_SECONDS=0`,
  `MENTAL_MODEL_REFRESH_TICK_SECONDS=0` (then `MaintenanceLoop._any_job_enabled()` is false and the loop does not start,
  `engine/maintenance.py:214-226`; the `1e9` intervals from `exact.env` do not achieve this — the startup tick still
  runs, 14 §9); `MCP_ENABLED=false`, `ENABLE_KB=false`, `ENABLE_FILE_UPLOAD_API=false`,
  `ENABLE_DOCUMENT_EXPORT_API=false`, `ENABLE_DOCUMENT_IMPORT_API=false`; `BANK_INFO_CACHE_TTL_SECONDS=0`,
  `BANK_ALIAS_CACHE_TTL_SECONDS=0`, `BANK_STATS_CACHE_TTL_SECONDS=0`; `VECTOR_INDEX_MIN_ROWS=0` (phase 1 needs
  the eager index path; there is no recall in the phase); `PYTHONHASHSEED=0`, `TZ=UTC`. Variant `p1-ref-noindex.env` = the same +
  `VECTOR_INDEX_MIN_ROWS=1000000000`. Go reads the same file. Reference startup checks that the loop is off:
  `hsrun` waits for the line `Maintenance loop not started: no jobs enabled` (debug level) or calls
  `_any_job_enabled()` via the oracle — otherwise it refuses. If the config validator does not accept 0 for some
  interval, this is recorded in P1.19, and the profile picks a value for which `_any_job_enabled()` is false.
- **How Python and Go are compared.** Every Python↔Go comparison (`httpdiff`, `TestScenarioVsPython`,
  `TestCascadePrimitivesVsPython`, G1.4–G1.9) goes through `hsrun` with the `p1-ref` (or `p1-ref-noindex`) profile:
  two Postgres instances under libfaketime with **one** clock file, both restored from the same `pg_dump` seed;
  Python is started by direct exec (14 §6.2), Go with `HINDSIGHT_GO_CLOCK_FILE` pointing at the same file. Tests and `httpdiff`
  do not start servers themselves. Times in `hsdump` and responses are `T0+<s>` (14 §8.3). The exception is G1.4 (prod copy,
  real clock): times follow the prod-mode policy `R<rank>` (14 §8.3).
- Every function ported from Python gets a line in `docs/port-map.tsv`
  (`go_symbol \t python_file:line \t task_id`). References to Python are not written in code comments.
- SQL is ported verbatim (03 §6.2); the only allowed change is that the schema name is always quoted
  (03 §3.3, deviation DV-07). `ORDER BY` tiebreakers are not added without an entry in deviations (11 §5 risk 8).
- All sorts are stable, with the same key as in Python; Go map iteration does not affect output (14 §11 rules 1–2).
- `time.Now`, `time.Since`, `uuid.New` are forbidden outside `internal/clock` and `internal/ids` (the `forbidigo` rule
  from P0.1, extended in P1.1).
- Labels: **[1A]** — prod path and skeleton (milestone 1A), **[1B]** — the other routes of the phase. Location label:
  **CLOUD-OK** or **MAC-ONLY** (D11).
- A deviation from Python accepted by a task first goes into `docs/deviations.md` as a line (D12).

### 4.1 Track F — foundation (D2)

**P1.1 Extending the phase 0 skeleton** [1A] CLOUD-OK — 0.25 day, ~150 lines (session F).
Do (the `go.mod`, `Makefile`, `.golangci.yml`, `guard-private.sh` skeleton already exists from P0.1 — do not recreate it):
add `uuid.New`/`uuid.NewString` to the `forbidigo` rule (allowed in `internal/ids`); `Makefile` targets
`test-oracle`, `test-integration`, `gate-p1-cloud`, `gate-p1-mac`, `gate-p1a`; a `NOTICE` with the Vectorize MIT license if P0.1
did not create it; `tools/funcscan` — a mechanical list of the phase's functions: an AST/call walk from the phase 1 route
handlers in `api/http.py` into `memory_engine.py` and `memories/pg/*.py` (ranges in 11 §2) → `docs/plan/phase-1-functions.tsv`
plus a hand-written `docs/plan/phase-1-functions.exclude.tsv` (function, reason: deferred/dropped/other phase).
Phase 1 private data lives only in the phase 0 paths (`corpus/private/`, `recordings/private/`, `*.dump`).
Input: P0.1; 14 §11; 11 §2. Output: edits to `.golangci.yml`, `Makefile`, `tools/funcscan`, two TSVs.
Check: `make lint test` → exit 0; a bait file with `uuid.New()` in `internal/x` produces a linter error;
`go run ./tools/funcscan --check` reproduces `phase-1-functions.tsv` byte for byte.

**P1.2 Phase 1 oracle registries** [1A] CLOUD-OK — 0.25 day, ~150 lines of Python (session F).
Do: in the existing `tools/pyoracle/server.py` (P0.13) add the registry namespaces `pyfmt.*`, `pyjson.*`,
`pyre.*`, `pyiso.*`, `tokenizer.*`, `tags.*`, `config.*`, `routing.*` (placeholders; the owning tasks fill in the functions).
The Go side is the existing `internal/harness/oracle`; no second client is created.
Input: P0.13; 15 §1, §4. Output: edits to `tools/pyoracle/**`.
Check: `$REF_PY -I tools/pyoracle/selftest.py` and `go test ./internal/harness/oracle -run TestRoundTrip` are green.

**P1.3 `internal/ids`** [1A] CLOUD-OK — 0.25 day, ~60 + 50 lines (session F).
Do: `ids.NewUUID/NewHex` with an injectable source. `internal/clock` (Real/Fixed/File, `HINDSIGHT_GO_CLOCK_FILE`)
is taken from P0.3 unchanged.
Input: 14 §11; P0.3. Output: `internal/ids`.
Check: `go test ./internal/ids` — a deterministic source yields the given sequence.

**P1.4 `internal/pyfmt`, part 1: `str.format` and `escape_for_prompt`** [1A] CLOUD-OK — 1.25 days, ~400 + 300 lines.
Do: a `Format(template, args, kwargs)` engine with CPython semantics: `{{`/`}}`, positional/named fields,
attributes and indexes, `!r/!s/!a`, the format mini-language for str/int/float, the error kinds `KeyError`, `IndexError`,
`ValueError` with Python's text; `EscapeForPrompt` with the asymmetry described in 09 (digest: `{{y}}` → `{y}` in
consolidation, `{{{c}}}` → KeyError).
Input: 09 (the `prompt_utils` section, digest HIGH RISK 1), 10 §14 item 1. Output: `internal/pyfmt/format.go`, `escape.go`.
Check: `go test -tags oracle ./internal/pyfmt -run 'TestOracle/(Format|Escape)' -oracle.n=100000` →
0 mismatches in result bytes and error type; the corpus includes braces in every position,
Cyrillic, emoji, `{0!r:>10}`.

**P1.5 `internal/pyfmt`, part 2: text, time and numeric primitives** [1A] CLOUD-OK — 1.25 days, ~300 + 200 lines.
Do: `Strip/LStrip/RStrip` (the `str.isspace` set, including U+001C–U+001F), `Split()`, `SplitLines`,
code point slices, `Lower/Upper/CaseFold` (Python tables, `"İ".lower()` = 2 code points, `"ß".casefold()` = `ss`),
`Isoformat` (datetime/date/time, microseconds omitted when zero, offset `+00:00`), a `strftime` subset
(the formats found by `grep -rn "strftime(" hindsight_api/` in the kept code), `RoundHalfEven` for `round(x)` and
`round(x, n)` (CPython's correctly rounded decimal semantics), `Repr` for str/list/dict/float/None/bool,
`FloatRepr` (shortest round-trip).
Input: 10 §2.4, §14 item 1; 11 §2.5, §5 risks 3, 5; 05 §7 (casefold). Output: files in `internal/pyfmt`.
Check: `go test -tags oracle ./internal/pyfmt -run TestOracle -oracle.n=100000` → 0 mismatches for each
target (print lines: target, cases, mismatches); `RoundHalfEven` is checked on generated `x.5` cases
(10 §15 item 1).

**P1.6 `internal/pyjson`** [1A] CLOUD-OK — 1 day, ~500 + 300 lines.
Do: `OrderedMap`, `Dumps(v, Options{Separators, Indent int|string, EnsureASCII, DefaultStr})` with the behavior of
`json.dumps`: float repr (`1e+20`, `Infinity`, `NaN`), no HTML escaping, `U+2028/2029` as in Python,
`default=str` for datetime (`str(datetime)` = isoformat with a space), insertion order; a decoder that keeps
key order (`json.Decoder.Token`). The lone surrogate policy is fixed here from the oracle (DV-12).
Input: 08 §16, §17 item 2; 10 §7; 02 (digest HIGH RISK). Output: `internal/pyjson`.
Check: `go test -tags oracle ./internal/pyjson -run TestOracle -oracle.n=100000` → 0 mismatches on random
JSON trees with Unicode, nesting ≤ 6, floats from `struct.unpack('d', random_bytes)`, in all modes
(default `separators` and `(",", ":")`, `indent` 1/2, `ensure_ascii` True/False).

**P1.7 `internal/pyre`** [1B] CLOUD-OK — 0.75 day, ~300 + 200 lines.
Do: Unicode classes as in Python's `re` module (`\w` = `str.isalnum()` or `_`, `\d` = Nd, `\s`, `\b`),
`FindAllWords`, `SubNonWord` (for `tokenize_query`: `re.sub(r"[^\w\s]", " ", q.lower()).split()`), a
`regexp2` wrapper for patterns with lookaround (needed later for memory defense, 16 §8). Translating specific
patterns is not part of this task.
Input: 05 (digest HIGH RISK on RE2), 16 §7 (tokenize_query), 16 §8. Output: `internal/pyre`.
Check: `go test -tags oracle ./internal/pyre -run TestOracle -oracle.n=100000` on random Unicode
(all BMP planes + emoji) → 0 mismatches for `\w+`, `\d+`, `\s+`, `\b` splitting and `tokenize_query`.

**P1.8 `internal/pyiso`** [1A] CLOUD-OK — 0.5 day, ~250 + 200 lines.
Do: the grammar of Python 3.12.3 `datetime.fromisoformat` (17 F1), the three ways of handling `Z`
(`_parse_iso_datetime` — only a trailing `Z`; retain/recall — `replace("Z", "+00:00")` everywhere), naive → UTC where
Python does so, `is_placeholder_date`, the 400/422 error texts from 01 §4.1.
Input: 01 §4.1, §7, §8 G5. Output: `internal/pyiso`.
Check: `go test -tags oracle ./internal/pyiso -run TestOracle -oracle.n=100000` → accept/reject and
the bytes of the result's `isoformat()` match, 0 mismatches.

**P1.9 `internal/tokenizer`** [1B] CLOUD-OK — 0.5 day, ~120 + 250 lines.
Do: a wrapper over `pkoukk/tiktoken-go` v0.1.8 + an offline loader; `Count`, `Truncate` (cut at a character boundary,
negative budget → 0), `TruncateMany`; `o200k_base` by default, `cl100k_base` only for exact names from
`MODEL_DIMENSIONS`; an unknown encoding is a startup error.
Input: 15 §1, §3, §7. Output: `internal/tokenizer` + a corpus in `testdata/tokenizer/`.
Check: `go test -tags oracle ./internal/tokenizer -run TestOracle -oracle.n=100000` against toktok 0.5.0:
0 mismatches in `Count` (o200k, cl100k) and `Truncate` with budgets {0, 1, 5, 64, 8192} (gate 15 §7 item 1, moved
here from phase 2 per D2).

### 4.2 Track D — schema and DB (D8)

**P1.10 Schema snapshot tools** [1A] CLOUD-OK — 1 day, ~400 lines.
Do: `tools/schemasnap` — runs the reference venv's `run_migrations_for_schemas` on a clean pg0 0.18.1 for the
matrix {dim 384, 1536} × {configured schema `public`, additional schema `tenant_a`, migrated second},
takes `pg_dump --schema-only --no-owner --no-privileges`, cleans it (`\restrict`, `SET`, comments) and turns it into
templates `internal/db/schema/ddl/*.sql.tmpl` (schema and dimension are parameters). `cmd/schemadump` — the canonicalizer from
03 §7 (replaces `idx_mu_emb_*_<uid>` with `<bank_id>` via `banks.internal_id`) and prints the catalog fingerprint.
Input: 03 §3.1, §3.2, §5, §5.3, §7, §9 (run recipe). Output: two tools, templates, `testdata/schema/*.canon.sql`.
Check: `make schema-snapshot && git diff --exit-code internal/db/schema/ddl` (a rerun reproduces the
templates); `go run ./cmd/schemadump --url $PY_1536 | diff - docs/research/03-schema-public-1.3.0-dim1536.sql`
after the same canonicalization → empty.

**P1.11 Pool, transactions, URL, pg0** [1A] CLOUD-OK — 1.25 days, ~1 300 + 700 lines.
Do: `internal/db/dburl` (normalization of `postgresql+asyncpg`, `ssl`→`sslmode`, `pg0…` forms); `internal/db/pg0`
(exec of the CLI `start/info/stop`, "already running", 5 retries with backoff 4 s ×2, stop only if we started it
ourselves, `PG0_EXECUTABLE`); `internal/db/pool` (pgxpool min 5 / max 100, acquire 30 s, `QueryExecModeExec` for all
queries, `AfterConnect` with a single `SELECT set_config(...)` and a cache of rejected GUCs (42704/42602), GUCs from 03 §5:
`hnsw.ef_search=200`, `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`, `statement_timeout`,
`pg_trgm.similarity_threshold`, `jit=off`, `hindsight.embedding_model=<provider>:<model>:<dim>`; `TimeZone`
is not set (11 §5 risk 4); `SELECT 1` after a cancelled query); `internal/db/tx` (nested transactions =
savepoint, `BeforeCommit(key, ids, fn)` with merging and sorting, rows-affected, unnest bulk insert);
`internal/db/fq` (schema from context, `Table`, `StoreTable`, `Routine`); `RetryTx` and `AcquireWithRetry` with the set of
errors from 16 §3 (40P01, 53300, dropped connections).
Input: 03 §4, §5, §6.2; 10 §8 item 5; 16 §3; 12 §0 (reembed guard). Depends on P1.10, P1.14 (GUC values from
config: `hnsw.*`, `statement_timeout`, the `pg_trgm` threshold from `entity_trgm_probe_threshold`), P1.35
(`embedding_model_id`). Output: five packages.
Check: `go test -tags integration ./internal/db/...`: `SHOW` of each GUC on a pooled connection equals the value
Python sets (the table is captured in the oracle from `_init_connection` with the same config); a rejected GUC does not
break acquire; `BeforeCommit` runs last and in sorted key order; a savepoint rollback does not
delete the id (03 §6.2); `pg0://hs-go-test:55499` starts and stops an instance.

**P1.12 Schema startup: bootstrap / verify / reconcile** [1A] CLOUD-OK — 2 days, ~1 100 + 600 lines.
Do: `internal/db/schema` per the algorithm in 03 §5: session advisory lock `int.from_bytes(sha256(schema)[:8]) % 2**31`
(1466012922 for `public`) with 0.5 s polling and `COMMIT` between polls; extensions in `public`; revision:
no table → bootstrap from the template and `INSERT alembic_version 'kbtok1a2b3c4'`; head → verify by catalog fingerprint
(without `idx_mu_emb_*`, with the mental_models index name variant); a known old one (121 ids from the DAG in 03 §9) → refusal with
the text "run hindsight-api 1.3.0 once"; unknown or >1 row → refusal (DV-01, DV-02); the index name rule
for 384 (03 §3.2); FK `invalidated_mu_document_fkey` only if no such constraint exists anywhere in the DB (03 §5.3,
DV-03); dimension reconciliation with the exact error texts (03 §3.2); native text search reconciliation (03 §3.1 item 4);
routines: install in the configured schema, drop in the others; per-bank indexes `create_index_without_queueing`
(savepoint, `lock_timeout = 2*deadlock_timeout`, backoff 0.1→2 s, budget 300 s) and dropping with
`DROP INDEX CONCURRENTLY` on an autocommit connection (03 §2.2). Refusal when `VECTOR_EXTENSION`≠pgvector,
`TEXT_SEARCH_EXTENSION`≠native (03 §9; DV-09). `VECTOR_INDEX_MIN_ROWS`: `0` — eager indexes, as in prod;
`≥ 1000000000` (the value of all exact profiles: 14 §9, `exact.env`, `exact-mock.env`) — Go starts, does not create
per-bank indexes in `_ensure_bank_exists` and does not enqueue `vector_index_maintenance` (Python at this threshold also
builds no indexes and creates no rows: `per_bank_indexes_are_eager()` is false, and the row counts are below the threshold;
`_vector_index.py:283`, ME ~24802, 24920); `0 < N < 1000000000` — lazy indexes would actually be built → refusal at
startup (a sub-case of DV-09; the source of the refusal is 16 §10). That is why the DV-09 line is edited in phase 1, not in P2.0.
Dimension and `embedding_model_id` come from P1.35; on an empty DB bootstrap creates `vector(N)` with that
dimension. `RUN_MIGRATIONS_ON_STARTUP=false` → verify only (no bootstrap and no DDL; empty DB → refusal with
the text that DV-17 records), `true` (default) → the algorithm above.
Input: 03 §2–§5, §7, §9, §11; 01 §1 (`server.py`, `run_migrations_on_startup`). Depends on P1.11, P1.14, P1.35.
For an early check of the familyclaw fingerprint, the result already captured in 03 §3.4 is used: the schema-only familyclaw dump,
after canonicalizing the `idx_mu_emb_*` names, equals a fresh 1.3.0 (the only differences are three per-bank indexes and the
`pg_dump` version header). Only the catalog fingerprint (no data rows) is committed in `testdata/schema/familyclaw.fingerprint`,
built from `docs/research/03-schema-public-1.3.0-dim1536.sql` and the three index lines from 03 §3.4 with canonicalized
names; P1.12 needs no SSH and stays CLOUD-OK. The full check on data happens only in P1.33. Output: `internal/db/schema`.
Check: `make gate-schema` (the G1.3 matrix from §5) → all cells empty; the bootstrap schema fingerprint plus the three
canonical per-bank indexes equals `familyclaw.fingerprint`; additionally
`go test -tags integration ./internal/db/schema -run 'TestRevisionGuard|TestDimReconcile|TestConcurrentStart'`:
the 5 revision cases give bootstrap/ok/refusal/refusal/refusal; the dimension error texts match Python byte for byte;
a simultaneous start of Python and Go on an empty DB — the schema is created once, both processes stay alive.

**P1.13 Storage layer conventions, tags and time filter** [1A] CLOUD-OK — 1 day, ~700 + 300 lines.
Do: the `internal/store/pg` package with files following the Python modules (`banks.go`, `documents.go`, `curation.go`,
`counts.go`, `writes.go`, `graph.go`, `ops.go`), shared rendering of rows into ordered structs; timestamps for response fields of type `str`
(for example the bank's `created_at: str`, `http.py:2082`) go through `pyfmt.Isoformat` (`+00:00`, zero microseconds
omitted), for fields of type `datetime` — as pydantic serializes them in JSON mode (`Z` for UTC, P1.18); rule: only this package touches the `STORE_TABLES` tables (03 §3.3). Port
`build_tags_where_clause(_simple)`, `build_tag_groups_where_clause`, the `TagGroup` union (`left_to_right`), `TagsMatch`
(05 §7) and `time_filter` (field whitelist, `ValueError` texts, the `IS NOT NULL` rule, `ORDER BY <col> DESC, id`,
16 §7).
Input: 03 §3.3, §6.2; 05 §7; 16 §6, §7. Depends on P1.5. Session F takes it after the foundation (P1.24, P1.27–P1.29
depend on it). Output: the `internal/store/pg` skeleton, `internal/tags/sql.go`, `internal/store/pg/timefilter.go`.
Check: `go test -tags oracle ./internal/tags ./internal/store/pg -run TestOracleSQL` — the SQL text and the parameter
order match the Python builders on a grid of ≥ 10 000 inputs (all 5 modes, group trees of depth ≤ 4,
empty tags, all time fields) — 0 mismatches.

### 4.3 Track C — configuration

**P1.14 `internal/config`** [1A] CLOUD-OK — 1.75 days, ~1 950 + 700 lines (+ ~1 500 generated) (session D+C).
Do: `tools/configscan` (AST of `config.py`: `ENV_*` names, defaults, type, `_CONFIGURABLE_FIELDS`,
`_CREDENTIAL_FIELDS`, the parse function) → `internal/config/fields.gen.go`; the list of kept variables from
08 §11.2 + variables of the other areas needed by phases 1–5, **plus all 64 fields of `_CONFIGURABLE_FIELDS`** (08 §11.1)
with env name, default and parser — including fields of dropped and deferred features
(`*_use_decision_model`, `knowledge_banks`, `mcp_enabled_tools`, `mcp_server_instructions`, `retain_strategies` …,
17 §3.3): their values are inert, but `GET/PATCH /config` shows and validates them; parsing with the truth sets
of the specific field (08 §11.3); the `StaticConfig` and `BankConfig` types (08 §11.3).
Policy for deferred/dropped features:
(1) the feature is turned off by a config flag → Go **forces** the flag to `false` under any env:
`ENABLE_KB`, `ENABLE_FILE_UPLOAD_API`, `ENABLE_DOCUMENT_EXPORT_API`, `ENABLE_DOCUMENT_IMPORT_API`, and until phase 5 also
`MCP_ENABLED`; `/version` returns the forced values (DV-04); the routes answer like Python with the flag off;
(2) a dropped feature is turned off in env (prod: `RERANKER_PROVIDER=flashrank` with `ENABLE_RERANKING=false`,
17 §1) → accept and ignore;
(3) refusal at startup — only for settings with no "off" equivalent: `VECTOR_EXTENSION`≠pgvector,
`TEXT_SEARCH_EXTENSION`≠native, `VECTOR_INDEX_MIN_ROWS` in `(0, 1e9)` (P1.12), third-party `*_EXTENSION=module:Class`
other than ApiKeyTenantExtension, `EXTERNALLY_OWNED_ROUTINES` (DV-09).
Startup and env: Go does **not** read `.env` (Python does `load_dotenv(find_dotenv(usecwd=True), override=True)`,
13 §8; in prod there is no `.env` — systemd sets the env; DV-18); `BASE_PATH` is read and passed to the HTTP skeleton (P1.16);
`RUN_MIGRATIONS_ON_STARTUP` — in P1.12.
Input: 08 §11, §12, §13; 17 §1 (prod env), §3.3; 13 §1.2 (system-tests env), §8. Output: package + generator.
Check: `go test -tags oracle ./internal/config -run TestOracleProfiles` — for the profiles {empty, prod from 17 §1,
system-tests stub env from 13 §1.2, `exact.env`, `exact-mock.env`, `p1-ref.env`, `p1-ref-noindex.env`} the resolved
values of all kept fields and all 64 configurable fields equal `HindsightConfig.from_env()` (JSON comparison per
field, exact), except the forced-off flags from (1), which are compared with `false`; Go starts in all
these profiles and refuses exactly in the profiles from the refusal table (3).

**P1.15 `internal/configresolver` and `parse_policy`** [1A] CLOUD-OK — 1.5 days, ~1 000 + 500 lines.
Do: `resolve_full_config` (global ← tenant (no-op) ← bank; `null` in overrides = delete the key; coercion of
stored values), `validate_bank_config_updates` (credentials and static fields are rejected; keys as the field
name or `HINDSIGHT_API_*`; coercion; entity_labels, strategies, recall budget, MCP instruction length, timezone,
disposition 1–5; cross-validation on the projection), `_persist_bank_config` (`FOR UPDATE` + `config || $1`,
`updated_at=now()`), reset, `parse_policy` for `memory_defense` (16 §8), projection of the default template for a
bank that does not exist yet (11 §2.8).
Input: 08 §12; 11 §2.8; 16 §8. Output: package. Depends on P1.11, P1.14.
Check: `go test -tags 'oracle integration' ./internal/configresolver -run TestOracleUpdates` — ≥ 300
generated `updates` (valid, wrong type, credential, static field, env name, `null` tombstone,
memory_defense with an unknown exclude; the generator covers **each** of the 64 configurable keys, including keys
of dropped features): accepted/rejected, the error text and the final resolved config match (JSON, exact;
the key set of the resolved config equals Python's).

**P1.35 Embedding dimension and `embedding_model_id`** [1A] CLOUD-OK — 0.75 day, ~250 + 150 lines
(session D+C; new after review, numbered at the end so references do not shift; runs after P1.14 and before P1.11).
Do: a minimal `internal/embeddings/dimension`: the `MODEL_DIMENSIONS` table (only the bare names
`text-embedding-3-small/-large`, `text-embedding-ada-002`, `engine/embeddings.py:1001-1005`), priority
`EMBEDDINGS_OPENAI_DIMENSIONS` → table → probe request `{"model": …, "input": ["test"]}` (+ `extra_body`) with the same
body as Python (`encoding_format: "base64"` per C5), with retries like `acall_with_retry` (`:1120-1127`);
`provider_name` for `openai` and `openrouter` and `embedding_model_id = <provider_name>:<model>:<dim>`
(`:2560-2567`). The prod model `openai/text-embedding-3-small` is not in the table — prod Python probes OpenRouter at every
startup (17 §1: "auto-detected 1536"); Go does the same. Hardcoding 1536 is not allowed.
Input: 08 (embedding providers); 10 §8 item 2 (`init_embeddings` in `initialize`); 03 §5 (GUC); 12 §0; 14 §7.4;
phase 0 C5, C6. Depends on P1.14. Output: `internal/embeddings/dimension`.
Check: `go test -tags integration ./internal/embeddings/dimension` via `hsrun` with `p1-ref`: the probe request
body in the `hsreplay` log is byte-equal between Go and Python (C5); `SHOW hindsight.embedding_model` on a Go connection
equals the value from C6 for `openai`+base URL and for `openrouter` (the second case from the C6 table, no network).
Consequence for G1.4: on the familyclaw copy the probe request goes to OpenRouter (key from 1Password, MAC-ONLY) or
`EMBEDDINGS_OPENAI_DIMENSIONS=1536` is set as a harness deviation (if the `openrouter` class reads it — check in P1.33).

### 4.4 Track H — HTTP skeleton (D3)

**P1.16 Route registry, router, middleware, admission, errmap** [1A] CLOUD-OK — 1.75 days, ~1 250 + 800 lines (session H).
Do: `tools/routesgen` — dumps from Python's `app.routes` (in registration order, including the knowledge router)
the method, path regex, handler name, known query/path/body parameters (with sub-dependencies and aliases,
01 §3.1), `status_code`, response model → `internal/httpapi/routes.gen.go` and `docs/routes.tsv` with the columns
`phase`, `status ∈ {implemented, stub-501, flag-off, deferred-404, gone-410, partial}` (each of the 7 L routes is a
line with status `flag-off` or `gone-410`). Router (01 §3.4): first full match in
order, `:path` = `.*`, match on the decoded path, 404/405+`Allow`/307. Middleware: observability (route
template, `x-ignored-params` with `' '..'~'` sanitization), gzip ≥ 1024 (01 §4.4), `Authorization` parsing,
cancellation on client disconnect. Admission: 4 lanes, formula with banker's rounding, 503 + `Retry-After`, 499
(01 §1.2). Errmap: the 01 §4.1 table via `errors.As`, SQLSTATE 22021/22P05 → 400. `/openapi.json`, `/docs`,
`/docs/oauth2-redirect`, `/redoc` — the bytes the running reference serves (the phase 0 C3 snapshot in `testdata/openapi/`;
if C3 captured only `/openapi.json`, `tools/specdiff capture` fetches the rest), per `BASE_PATH` variant
(`""` and the test value `/hs`; with `root_path` FastAPI adds `servers`). The committed
`reference/hindsight-docs/static/openapi.json` (indent 2, `_restore_binary_format`, lock version of FastAPI) is kept
only for SDK generation; `apireq`/`genresp` are built from the C3 snapshot (if oapi-codegen fails on `contentMediaType`,
the same `_restore_binary_format` transformation is applied only at the generator input). `BASE_PATH`: prefix of all routes like
Starlette's `root_path` (01 §4.4). Out-of-phase routes answer 501 `{"detail":"Not implemented yet"}` (temporary; not a
deviation, later phases close them), deferred ones give "flag off" responses or 404 (§1 item 9, DV-04).
Input: 01 §1.2, §1.4, §2, §3, §4.1, §4.4; phase 0 C3. Output: `internal/httpapi/{router,middleware,admission,errmap}`,
generator, `testdata/openapi/served*.{json,html}`.
Check: `go test -tags oracle ./internal/httpapi/router -run TestOracleRouting` — for all 133 routes and
≥ 500 hostile paths (`/documents/a/b/chunks`, `/documents//chunks`, `%2F`, trailing `/`, wrong method) the status,
the selected route and the parameters match the Starlette router of the reference venv; `go test ./internal/httpapi/admission`
(formula, 503/499, lane off with a negative env, 01 §8 G6); the routing test is repeated with
`BASE_PATH=/hs`.

**P1.17 Binder, validator, 422** [1A] CLOUD-OK — 2 days, ~1 700 + 1 000 lines (+ ~9.5k generated).
Do: `apireq` — oapi-codegen v2.9.0 `models` only, `nullable-type: true` (01 §6); `ApplyDefaults()` from
`default` in the spec and `Validate()` — ~40 rules from 01 §4.1–§4.3 for the phase 1 route models (the other
models are placeholders); the FastAPI query binder (repeated keys, bool `true/false/1/0/yes/no/on/off`, int without
float, enum, ge/le, truncation to the limit, 01 §4.5); JSON body with presence tracking and Pydantic lax coercions
(`"5"`→5, tags as a JSON string, `datetime|str`, 01 §6 gaps 1–4); the order "JSON parse → dependencies
(admission/flags) → collect all errors into one 422" (01 §3.4); a Pydantic v2 format 422 builder; an
unknown parameter detector. `tools/g4capture` — runs the G4 set (01 §8) against the reference Python and stores
golden responses in `testdata/golden/422/*.json`.
Input: 01 §3.1, §3.4, §4.1–§4.7, §6, §8 G4; 17 F1 (fastapi/pydantic versions). Output: `internal/httpapi/{apireq,binding}`,
tool, golden files.
Check: `go test ./internal/httpapi/binding -run TestGolden422` — for each phase 1 route and each
G4 case: status and string `detail` — exact; for a list `detail` — exact match of the `[{type, loc}]` list;
the share of matching `msg` is printed, target 100 % on the 15 common types; every `msg`, `ctx`,
`url` mismatch is a line in deviations (DV-05).

**P1.18 Response structs** [1A] CLOUD-OK — 1 day, ~300 + 200 lines (+ ~4k generated).
Do: `tools/genresp` — Go response structs from `components.schemas` in the property order of the C3 snapshot `served.json`
(this is pydantic field order), no `omitempty`, nullable → pointer that outputs `null`, aliases (`async`),
`OpenRowModel` (`extra="allow"`) → struct + ordered "extra" keys (01 §4.2). Time: fields with schema
`format: date-time` (type `datetime` in the model, for example `occurred_start`, `http.py:821`) → type `apiresp.PydanticTime`,
which writes as pydantic does in JSON mode (`Z` for UTC, microseconds only when non-zero); fields of type `str` holding a time
(for example `created_at: str`, `http.py:2082`) → a string the engine formed via `pyfmt.Isoformat`
(`+00:00`). A list of hand-written exceptions (`BankConfigResponse` with the obsolete key, 01 §4.2; `/graph` — the engine's raw dict,
01 §4.5).
Input: 01 §4.2–§4.4, §6; 15 §3; the C3 spec snapshot. Output: `internal/httpapi/apiresp`.
Check: `go test -tags oracle ./internal/httpapi/apiresp -run TestOracleShapes` — for each phase 1 response
schema the oracle builds a pydantic instance (all fields set; all optional ones `None`), serializes it via
the FastAPI path; Go decodes and re-encodes → bytes are equal (key order and `null` match); the cases include
`datetime` fields with zero and non-zero microseconds, UTC and non-UTC offsets.

**P1.19 Gate tools: `specdiff`, `httpdiff`, Go mode of `hsrun`, `p1-ref` profile** [1A] CLOUD-OK — 1.75 days, ~1 300 lines (session H).
Do: `harness/profiles/p1-ref.env` and `p1-ref-noindex.env` (§4.0) with the "maintenance loop off" check;
the Go mode of `hsrun` (`--server go`: start the binary with `HINDSIGHT_GO_CLOCK_FILE`, the same env profile and its own
Postgres instance under the same clock file; `hsrun pair` — two servers from one `pg_dump` seed).
`tools/specdiff` (G1.5) works from **observations**, not from the Go registry (the registry is generated from the same
`app.routes`, so comparing with it is tautological): (1) completeness of `docs/routes.tsv` against the operations of the C3 snapshot; (2) for
each implemented operation — the parameters observed in `httpdiff` (accepted/rejected with 422, `x-ignored-params`),
the codes and bodies of Go and Python are checked against the C3 snapshot: bodies against JSON Schema 2020-12 (`santhosh-tekuri/jsonschema/v6`),
key set = schema properties, codes ⊆ declared ∪ {422, errmap codes}. `tools/httpdiff` (G1.6):
replays a request corpus via `hsrun pair` (does not start servers itself), normalizes (UUID → ordinal labels,
time as in hsdump 14 §8.3–§8.4), compares status, the header subset {content-type, retry-after,
x-ignored-params, content-disposition, allow, location} and JSON semantically; for each string holding a time it
**exactly** compares the shape class (`Z` or `+00:00`, whether microseconds are present, the `T`/space separator), normalizing
only the instant itself; for non-JSON responses (`/openapi.json` — byte for byte, `/docs`, `/redoc`) — a byte comparison;
lists with unstable SQL order are compared as multisets per the table `docs/unstable-orders.tsv`
(11 §4 g, l; 12 §6.5; 16 §6 link_counts).
Input: 01 §8 G1, G3; 13 §5.1; 14 §8.3, §8.4; P0.3, P0.7, P0.8. Depends on P1.18 and phase 0's `hsrun`. Output: two
tools, profiles, Go mode of `hsrun`.
Check: `hsrun pair --profile p1-ref --server python,python` + both tools give an empty report; a deliberately
broken Go response (extra key, wrong status, `+00:00` instead of `Z`) is caught; a reference started with the
maintenance loop on is rejected by `hsrun`.

### 4.5 Domains

**P1.20 Engine skeleton, authentication, monitoring, `cmd/hindsight-api`** [1A] CLOUD-OK — 1 day, ~1 300 + 400 lines.
Do: `internal/engine` (service struct, lazy `Authenticate` at the start of each method — order
404/405 → 422 → 401 → bank 404, 01 §4.4; typed errors `ErrValidation{Status,Reason}`, `ErrValue`,
`ErrNotFound`); `internal/auth/apikey` (case-insensitive Bearer or a "raw" key, `.strip()`, 401
`{"detail":"Authentication failed: Invalid API key"}`, no `WWW-Authenticate`, 08 §13); `/health`, `/health/ready`
(the `health_check` shape, 10 §8), `/health/live`, `/version` and the hidden `/v1/version` (both 200 with
`api_version: "1.3.0"`: this is how prod answers, 17 §1; the claim in 15 §6 of a 404 on `/v1/version` is wrong; `features`
from config with the P1.14 (1) forced-off flags), `/api/version` → 404; `/metrics`
(`prometheus/client_golang`, HTTP counters, 16 §9); `cmd/hindsight-api`: the 01 §1.1 flags, pre-bind probe, startup
order config → {pg0, embedding dimension P1.35} (in Python — in parallel inside `initialize`, 10 §8 item 2) →
schema (P1.12) → pool with GUCs → engine → HTTP, SIGTERM → `Shutdown(5s)`, `IdleTimeout 30s`; `--workers` is accepted and
ignored (DV-10); `.env` is not read (DV-18).
Input: 01 §1.1, §4.4, §4.5; 08 §13; 10 §8; 16 §1, §9; 17 §1. Depends on P1.12, P1.15, P1.18, P1.19, P1.35.
Output: packages + binary.
Check: `go test ./internal/engine ./internal/auth/...`; `tools/httpdiff --corpus testdata/http/monitoring.jsonl`
against Python (`hsrun pair --profile p1-ref`, and also with `BASE_PATH=/hs`) → empty (the fields `db_acquire_ms`, `db_pool_*`
are excluded, 10 §8); the corpus includes `/v1/version`, `/version`, `/api/version`, `/openapi.json`, `/docs`,
`/docs/oauth2-redirect`, `/redoc`; the G8 set (01 §8): without a key and with a wrong key, 401 on engine routes,
`/health*`, `/version`, `/metrics`, 410 stubs without authentication.

**P1.21 Banks I: create, profile, delete, list** [1A] CLOUD-OK — 1.75 days, ~1 300 + 550 lines (session domains-1).
Do: `_ensure_bank_exists` (`validate_new_bank_id`, `id_problem` 10 §11, no leading `_`, refusal for an alias with
409, `internal_id` from `ids`, INSERT `ON CONFLICT DO NOTHING`, three indexes in the same transaction only with
`VECTOR_INDEX_MIN_ROWS=0`, with `≥ 1e9` — no indexes, P1.12; 11 §2.8);
the profile with disposition/mission overlaid from config (10 §2.19); `_require_bank_exists` (cached) and
`_raise_if_bank_deleted` (uncached); caches `bank_info` (TTL 30 s, negatives not stored) and the shared TTL+LRU
(16 §2); `bank_life` (16 §2); bank PUT/PATCH (`get_config_updates`, priority `reflect_mission or mission or
background` by Python truthiness, 01 §4.2, §4.6; 12 §1 `update_bank`); `list_banks` (SQL 16 §6 `pg/banks.py`,
pin the `list_banks_page` order with a test against Python, 16 Q); bank `DELETE` (order `purge_bank_rows`,
`llm_requests`, `DELETE banks RETURNING internal_id`, `DROP INDEX CONCURRENTLY` with `retry_with_backoff(7, 10 s)`,
text `Failed to delete agent data: {type}: {e}`, 11 §2.4; branch 2b, no observation cleanup); `DELETE /memories`
without `type` (clear the whole bank while keeping the bank row, `delete_bank_profile=False`); the typed clear
`DELETE /memories?type=` (branch 2a: cleanup #1/#2 and `submit_async_consolidation`) is moved to P1.26, after
the P1.25 primitives; refusal for banks with `kind='knowledge'` 400 (12 §9); 410 stubs for profile/background (01 §4.6).
Input: 11 §2.4, §2.8; 16 §2, §6; 01 §4.2, §4.6, §4.7; 03 §2.2. Depends on P1.20. Output: `internal/banks`,
`internal/store/pg/banks.go`.
Check: `go test -tags integration ./internal/banks -run TestScenarioVsPython` via `hsrun pair` with `p1-ref` and
`p1-ref-noindex` — scenarios {create, create twice in parallel ×50, PUT with mission, list with `q`, delete,
clear the whole bank, delete a nonexistent one} on Go and on Python from identical starting DBs: the `hsdump` after
each step is equal, HTTP responses are equal via `httpdiff`; G1.9 invariants per profile (`p1-ref`: 3
`idx_mu_emb_*` per bank; `p1-ref-noindex`: 0; after deletion no rows and no indexes).

**P1.22 Banks II: config, aliases, template schema, "flag off" routes** [1A] CLOUD-OK — 1.5 days, ~850 + 300 lines (session domains-1).
Do: `GET/PATCH/DELETE /config` (flag `ENABLE_BANK_CONFIG_API` → 404 with the exact text, 01 §4.7; response
`BankConfigResponse` with the key `knowledge_page_default_trigger`, 01 §4.2); aliases list/create(201)/set-primary/
delete with the SQL and texts of 16 §2; alias rewriting in the route pipeline before parameter parsing and refusal for
knowledge banks on the `/v1/default/banks/{bank_id}` paths (01 §3.2); alias cache (TTL 10 s, misses are cached);
`GET /v1/bank-template-schema` — golden JSON from Python (D4); `POST /health/llm` with the flag off → 404.
"Flag off" routes (§1 item 9): the six L routes transfer/clone/files-download and `files/retain` with Python's
texts, the flag check at the same point in the handler (after dependencies and authentication) and the clone rule "both
flags needed"; KB routes → 404 `Not Found`; `GET /attachments/{id}` → 404 `Attachment not found`. Lines in
`docs/routes.tsv` with status `flag-off` (L) or `deferred-404` (D).
Input: 01 §3.2, §4.2, §4.6, §4.7; 16 §2; 11 §2.8; `knowledge/routes.py:551-555`. Output: `internal/banks/{config,aliases}`,
flag-off handlers.
Check: `httpdiff` on the corpus `testdata/http/banks2.jsonl` (valid/invalid PATCH for each of the 64 keys,
alias = itself 400, taken alias 409, a request by alias to each route of the phase; `GET /config` on the default
bank and on a bank with the prod config `{}` from 17 §3.3 — the key set is compared **exactly**) and
`testdata/http/flagoff.jsonl` (each L/D route: without a key, with a nonexistent bank, with a valid body) → empty.

**P1.23 Operations and enqueueing** [1A] CLOUD-OK — 1.5 days, ~1 300 + 600 lines (session domains-1).
Do: list (filters, `exclude_parents`, limit truncated to 100, order `created_at DESC` without a tiebreak),
get (`include_payload`, child aggregation by `sub_batch_index`, parent self-healing via a write, `status:"not_found"`),
cancel (only pending/processing, otherwise 409; then `_maybe_update_parent_operation` in a separate transaction),
retry (conditional UPDATE, the batch parent branch, 409 on NULL payload), delete (terminal only); 400
`Invalid operation_id format: <id>`; ValueError → 404 (01 §4.6; 12 §6.5; 10 §6). The `result_metadata` types (16 §5
`operation_metadata`). The shared `_submit_async_operation` (dedupe per bank under `FOR NO KEY UPDATE`, by payload key,
`serialization_key`, 12 §6.1) — needed by the P1.25 cascades.
Input: 10 §6; 12 §6.1, §6.5; 16 §5; 07 (transition table). Output: `internal/operations`, `internal/operations/submit`.
Check: `go test -tags integration ./internal/operations -run 'TestParentAggregation|TestScenarioVsPython'`:
all combinations of 2–3 children in {completed, failed, cancelled, processing} give the same parent status/`error_message`
as Python (the `Counter.most_common` tie-break is compared as a set of allowed values, 10 §6 item 5);
`httpdiff` on `async_operations` rows copied from a Python run (batch parent + children, failed,
cancelled) → empty; Hermes probe: status GET and retry on the same rows equal Python.

**Milestone 1A** = P1.1–P1.6, P1.8, P1.10–P1.23, P1.35 closed, partial gate G1A (§5) green. After it phase 2
can start in a separate session (Appendix A, item 1).

**P1.24 Documents: reads and the phase 1 seed** [1B] CLOUD-OK — 1.5 days, ~600 + 300 lines (session domains-1).
Do: list (`q`, tags with the default `any_strict` in the engine, `time_field`, date window, `total_is_estimate`, 11 §2.7),
GET (`get_document_with_counts`, observation count via `_observations_via_source_match_sql`
`pg/documents.py:231` — read and port it, marked unverified in 11 §2.3; response shape 11 §2.3; null
`original_text`/`content_hash` stay `null`, 01 §4.2), chunks (by `chunk_index`), chunk by id
(`/v1/default/chunks/{chunk_id:path}`, `parse_chunk_id`, the row's bank, `created_at` or `""`), history
(`list_document_events`: select operations by `document_events @>`, re-sort events, 16 §5).
Seed `testdata/seed/p1.dump` (CLOUD-OK, committed, synthetic data): `scripts/gate/make-p1-seed.sh` —
(1) Python under `hsrun` with `exact-mock.env` and the worker **on**: retain of documents (one multi-chunk
> 3000 characters, an append document, a document with `/` in its id, ru/de texts) and consolidation until quiet — this is how
observations and `observation_history` appear; (2) the SQL fixture `testdata/seed/p1-mm.sql`: `mental_models` rows (and if
needed `mental_model_history`) with `based_on`/citations to facts from step 1, columns per the 1.3.0 schema — MockLLM
is not used for reflect/refresh (13 §2: the path is unverified); the rows are marked as synthetic in
`docs/deviations.md` (section "Harness"); (3) `async_operations` rows (batch parent + children, failed, cancelled),
`llm_requests`, `audit_log`; (4) `pg_dump -Fc`. A rerun gives the same `hsdump`.
Input: 11 §2.3, §2.7; 16 §5; 01 §4.6; 13 §2. Depends on P1.13, P1.23. Output: `internal/documents` (reads),
`internal/store/pg/documents.go`, the seed and the script.
Check: `scripts/gate/make-p1-seed.sh --check` (two runs → equal `hsdump`); `httpdiff` on
`testdata/http/documents-read.jsonl` on the seed → empty.

**P1.25 Delete cascade primitives** [1B] CLOUD-OK — 1.5 days, ~800 + 400 lines.
Do: `delete_stale_observations_for_memories` (`retain/fact_storage.py:146` → `pg/writes.py:243`: delete
observations that cite the facts, their history, reset `consolidated_at` of the surviving sources, 06 §4.3);
`delete_unit_links` with the lock order (03 §6.2); `enqueue_relink_victims` via `BeforeCommit`;
`enqueue_entity_prune_candidates` / `release_entity_postings` (chunks of 500, `mention_count` decrement, 16 §6);
`submit_async_consolidation` (dedupe only without scope, 12 §6.3), `submit_async_graph_maintenance` (pre-check of
the queues, dedupe with processing), vector-index maintenance → `no_work` and no rows with `VECTOR_INDEX_MIN_ROWS=0`
(eager) and with `≥ 1e9` (P1.12; 12 §1);
`_submit_refreshes_for_retracted_grounding` (query for mental models that cite deleted facts, + enqueueing a
refresh with the key `mental_model:<id>`, 12 §2.9, §6.4); `append_operation_events` / `DocumentEvent` (time from `clock`,
16 §5).
Input: 11 §2.3; 16 §5, §6; 06 §4.3; 12 §2.9, §6.1–§6.4; 03 §6.2. Output: `internal/store/pg/writes.go`, `graph.go`,
`internal/operations/submit` (extension), `internal/documents/history`.
Depends on P1.23, P1.24 (seed).
Check: `go test -tags integration ./internal/store/pg -run TestCascadePrimitivesVsPython` — on the P1.24 seed
(facts + observations from consolidation + synthetic mental models with citations), each primitive, called in
Go and via the oracle in Python on copies: the `hsdump` is equal; the created `async_operations` rows are equal by type,
payload and order.

**P1.26 Documents: DELETE and PATCH; typed bank clear** [1B] CLOUD-OK — 1.75 days, ~600 + 350 lines (session domains-1).
Do: `delete_document` in the exact order of 11 §2.3 (bank `FOR NO KEY UPDATE` → document lock → sources →
cleanup #1 → relink/prune → delete links and the row → `llm_requests` when `LLM_TRACE_DELETE_WITH_DOCUMENT` →
cleanup #2 → `attachments` DELETE), the whole thing retried via `retry_with_backoff`, post-commit enqueues in the order
consolidation → refresh → graph_maintenance → vector-index; `update_document` (tags: `tags` XOR
`add/remove`, order-preserving arithmetic, set comparison, `_retagged`, `_rescoped`,
`retag_document_memories`, the RETAG event, the 422 string on an empty PATCH, 01 §4.6, 11 §2.3); `DELETE /memories?type=`
(moved from P1.21: `delete_bank` branch 2a — cleanup #1 → `delete_bank_memories_of_type` → observation history →
cleanup #2 → `submit_async_consolidation` after commit, 11 §2.4 item 2a, item 6; message text 01 §4.7).
Input: 11 §2.3, §2.4; 01 §4.6, §4.7; 16 §5. Depends on P1.25. Output: `internal/documents` (writes), `internal/banks` (clear).
Check: scenarios {delete a document with observations, delete a nonexistent one, retag add/remove, replace tags,
rescope, PATCH without fields, clear world/experience/observation} on Go and Python on copies of the seeded DB: `hsdump` is equal after each step;
`async_operations` rows are equal by type and order; `httpdiff` of responses is empty; the race "delete_document vs
consolidation" from 11 §6 item 7 is deferred to phase 4 (no worker).

**P1.27 Memory: list/get/history and `/graph`** [1B] CLOUD-OK — 1.25 days, ~800 + 300 lines (session domains-2).
Do: `list_memory_units` (conditions in the order of 16 §6, the archive table for `state=invalidated`, entity names
joined with `", "`, default order `mentioned_at DESC NULLS LAST, created_at DESC, id`), `get_memory_unit`
(live table first, then the archive; keys and order per 16 §6; observation sources without a tiebreak),
`get_observation_history` per the algorithm in 11 §2.7; `/graph` — `graph_view` (SQL in `memories/pg/*graph*`, not read in 11 §2.6:
read and port it) + `_assemble_graph_data` (10 §2.21, compared via the oracle), default
`tags_match=all_strict`, the response is a raw dict (01 §4.5).
Input: 16 §6; 11 §2.6, §2.7; 10 §2.21; 01 §4.5. Depends on P1.13, P1.21, P1.24 (seed). Output: `internal/memories`,
`internal/observations/history`, `internal/graphview`.
Check: `go test -tags oracle ./internal/graphview -run TestOracleAssemble -oracle.n=20000` → 0 mismatches;
`httpdiff` on `testdata/http/memories-read.jsonl` (all filters, `consolidation_state`, invalid `entity_id`,
time windows, an archived fact) → empty.

**P1.28 Entities and fuzzy tag resolution** [1B] CLOUD-OK — 1.25 days, ~700 + 300 lines (session domains-2).
Do: `list_entities` (without a filter: `ILIKE`, order `mention_count DESC, last_seen DESC, id`; with a tag
filter — `visible_entity_mentions_sql`, 16 §6), entity detail (UUID check, `Entity {id} not found`),
entity graph (`min_count`), fuzzy resolution of tag groups (casefold+strip, trigram threshold 0.45 within a
namespace, > 32 combinations → 422, 05 §7) and `internal/tags` trigrams on top of `pyre`.
Input: 16 §6; 12 §1; 05 §7; 01 §4.5. Depends on P1.7, P1.13, P1.21. Output: `internal/entities`, `internal/tags/fuzzy.go`.
Check: `go test -tags oracle ./internal/tags -run TestOracleFuzzy -oracle.n=20000` → 0 mismatches;
`httpdiff` on `testdata/http/entities.jsonl` → empty.

**P1.29 Statistics, timeseries, tag listing** [1B] CLOUD-OK — 1 day, ~650 + 300 lines (session domains-2).
Do: `_compute_bank_stats` (sources and keys 12 §4.1, `links_breakdown` with defaults, 01 §4.5) and
`DistributedBankStatsCache` (TTL, `force_refresh`, swallowing errors, 16 §2); `consolidation_freshness`,
`link_counts` (derived `entity`, 16 §6); timeseries (periods 12 §4.2, SQL `date_trunc(... AT TIME ZONE 'UTC')`
per the fix in 16 §6, a single `clock` reading); `/tags` (`source ∈ {memories, mental_models}`, `*`→`%`,
`COUNT(DISTINCT)`, order `count DESC, tag ASC`, 12 §1).
Input: 12 §1, §4; 16 §2, §6; 01 §4.5, §4.6. Depends on P1.13, P1.21. Output: `internal/stats`, `internal/store/pg/counts.go`.
Check: `httpdiff` on `testdata/http/stats.jsonl` via `hsrun pair --profile p1-ref` (shared clock file,
`BANK_STATS_CACHE_TTL_SECONDS=0`) → empty (`link_counts` keys are compared as a map).

**P1.30 LLM request log and audit** [1B] CLOUD-OK — 0.75 day, ~700 + 300 lines (session domains-2).
Do: `/llm-requests` (dynamic WHERE in the order of 11 §2.7, flat and grouped mode), `/llm-requests/stats`
and `/audit-logs/stats` (windows from `clock`, bucketing, 11 §2.7), `/audit-logs` and `/audit-logs/{id}`
(invalid UUID → 404); the `@audited` decorator for mutating routes (writes when the bank's `audit_log_enabled` is set,
`request` by field names, not aliases; the destructive-op log line, 01 §4.3).
Input: 11 §2.7; 01 §4.3, §4.7. Output: `internal/llmtrace` (reads), `internal/audit`.
Check: `httpdiff` on `testdata/http/trace-audit.jsonl` on the P1.24 seed (`llm_requests`/`audit_log`; in `p1-ref`
the retention sweep is off, rows do not disappear) → empty; the order for equal `started_at` is a multiset; a bank PATCH scenario with `audit_log_enabled=true` gives
equal `audit_log` rows in `hsdump`.

**P1.31 Prompt preview skeleton** [1B] CLOUD-OK — 0.5 day, ~150 + 100 lines (session domains-2).
Do: `POST /prompts/preview` — request model, validation, bank 404, config resolution (retain:
`_resolve_retain_config`, `strategy`, the sorted list of strategies; otherwise `resolve_full_config`), a per-operation
`Renderer` interface; without a renderer the route answers 501 and is marked `partial` in `docs/routes.tsv`. The tool
`tools/previewcapture` captures golden preview responses from Python for a config matrix — phases 2/4/5 use them
as an early prompt gate (11 §6 item 4).
Input: 11 §2.6, §6 item 4; 09 §1. Output: `internal/prompts/preview`, the tool, `testdata/golden/preview/`.
Check: golden 422/404 for preview match (`go test ./internal/httpapi/binding -run TestGolden422/preview`);
`previewcapture` reproducibly captures ≥ 50 cases.

### 4.6 Gate

**P1.32 Split proxy and SDK runs** CLOUD-OK — 1 day, ~300 lines.
Do: `tools/splitproxy` — the routes `POST …/memories` (retain), `…/memories/recall`, `…/reflect` go to
Python, everything else to Go; both servers on one DB and with one `p1-ref` profile (worker and maintenance loop
off, caches TTL 0, `mock` LLM, devstub embeddings through the proxy; 13 §2 variant b). Scripts that run the
G1.7 SDK test lists.
Input: 13 §2; 15 §6. Output: the proxy, `scripts/gate/sdk-p1.sh`.
Check: G1.7 itself (§5).

**P1.33 familyclaw copy: open as is** MAC-ONLY — 0.75 day.
Do: a read-only `pg_dump -Fc` from familyclaw (the 17 prefixes), restore into two local pg0 0.18.1 instances
(`hs-fc-go`, `hs-fc-py`), start Go with `pg0://…?log_statement=ddl` and the reference Python on the second copy. Env of both
sides: the prod env from 17 §1 + the `p1-ref` overrides (worker, maintenance loop, MCP, KB, file/transfer flags
off, caches TTL 0), real clock, `LLM_PROVIDER=mock` (GET routes need no LLM; this way there is no paid
startup LLM check); embeddings — the prod provider `openrouter` with a key from 1Password (one probe request at
startup), or `EMBEDDINGS_OPENAI_DIMENSIONS=1536` as a harness deviation if the `openrouter` class reads it;
`SHOW hindsight.embedding_model` on Go equals the value on Python for the same copy (17 did not capture the GUC; the expected value
comes from phase 0 C6 — `provider_name` of the `openrouter` class is still open question 12). Walk all GET routes of the phase
from the generated parameter list (`banks/family/*`, all documents, 20 facts, all `async_operations` rows of
the dump — their count is printed). The dump lives in `corpus/private/` (the phase 0 path under `guard-private.sh`) and does not
go into git.
Input: 03 §3.4, §7, §11 item 3; 17 §1, §3; 10 §8 item 2. Output: `scripts/gate/familyclaw-copy.sh`, a report.
Check: G1.4 itself (§5).

**P1.34 Gate run and report** CLOUD-OK (+ the P1.33 result) — 0.5 day.
Do: two targets: `make gate-p1-cloud` (G1.1–G1.3, G1.5–G1.10; CLOUD-OK) and `make gate-p1-mac` (G1.4 =
`scripts/gate/familyclaw-copy.sh`; MAC-ONLY). The report `docs/reports/phase-1.md`: the result of each gate, the number of
deviations, token spend; a check that every accepted mismatch is in `docs/deviations.md` (including the line
"brief level 1: `check_openapi_compatibility.py` replaced by G1.5 `specdiff` from observations", 13 §5.1). In the cloud G1.4
is recorded as `pending-MAC`, and the phase stays **open**.
Check: `make gate-p1-cloud` → exit 0; closing the phase also needs `make gate-p1-mac` → exit 0 on the Mac.

### 4.7 Dependencies and critical path

```
P1.1 → P1.2 → {P1.3, P1.4, P1.5, P1.6, P1.7, P1.8, P1.9} ; P1.5 → P1.13   (track F, session F)
P1.1 → P1.14 → P1.35 ; P1.1 → P1.10 ; P1.10 + P1.14 + P1.35 → P1.11 → P1.12 ; P1.11 + P1.14 → P1.15
                                                                         (track D+C, session D+C)
P1.6 + P1.8 → P1.16 → P1.17 → P1.18 → P1.19                              (track H, session H; P1.19 is now 1A)
P1.12 + P1.15 + P1.18 + P1.19 + P1.35 → P1.20 → P1.21 → P1.22 → P1.23  = milestone 1A (session domains-1)
P1.13 + P1.23 → P1.24 → P1.25 → P1.26                                    (domains-1)
P1.13 + P1.21 → {P1.27 (+P1.24 seed), P1.28 (+P1.7), P1.29, P1.30 (+P1.24 seed), P1.31}   (domains-2)
all → P1.32 → P1.34 (gate-p1-cloud) ; P1.33 → gate-p1-mac
```

Sum of estimates: ≈39 cycle-days. Track D+C sequentially: P1.1 0.25 + P1.10 1 + P1.14 1.75 + P1.35 0.75 +
P1.11 1.25 + P1.12 2 + P1.15 1.5 ≈ 8.5 days; track H after P1.6 and P1.8 (session F, ≈ 2 days) — P1.16–P1.19 ≈ 6.5 days,
also ≈ 8.5 in total. Both tracks determine the start of P1.20 (≈ 8.5 days); earlier the path was counted from track H only. The 1A chain after that: P1.20 1 + P1.21 1.75 + P1.22 1.5 +
P1.23 1.5 + G1A run ≈ 0.25 ≈ 6 days → **milestone 1A ≈ 14–15 days**. Then domains-1: P1.24 1.5 + P1.25 1.5 +
P1.26 1.75, then P1.32 1 + P1.34 0.5 ≈ 6.25 days → **critical path of the phase ≈ 20–22 days** with three sessions up to P1.20
and two after (domains-1 runs the document and cascade chain, domains-2 runs P1.27–P1.31 in parallel; session F after
the foundation takes P1.13 and P1.7/P1.9). New tasks from the review: P1.35 — session D+C; the `p1-ref` profile and the Go mode of `hsrun`
(in P1.19) — session H; the P1.24 seed — domains-1; `tools/funcscan` (in P1.1) — session F.

## 5. Phase gates

The phase is green when **both** targets return exit 0: `make gate-p1-cloud` (G1.1–G1.3, G1.5–G1.10; CLOUD-OK) and
`make gate-p1-mac` (G1.4, `scripts/gate/familyclaw-copy.sh`; MAC-ONLY). Until G1.4 has run on the Mac, the phase is open.
There are no statistical comparisons in phase 1: everything is compared exactly or as a set (multiset).
The reference is Python 1.3.0 in the prod venv (§2 item 1) with the profile `harness/profiles/p1-ref.env` (or `p1-ref-noindex.env`)
from §4.0, started via `hsrun pair` on the same pg0 version (0.18.1, PG 18.7) under a shared clock file; G1.4 uses the prod env
with the `p1-ref` overrides and a real clock (P1.33).

| Gate | Command | Input | Green criterion | Comparison |
|---|---|---|---|---|
| **G1.1** Foundation (D2) | `go test -tags oracle -count=1 ./internal/pyfmt/... ./internal/pyjson/... ./internal/pyre/... ./internal/pyiso/... ./internal/tokenizer/... ./internal/tags/... ./internal/graphview/... -oracle.n=100000` | corpus generators in each package, the seed is printed; the tokenizer corpus from 15 §1 (3 011 lines) + random | 0 mismatches on each target, ≥ 100 000 cases per target (graphview, fuzzy tags ≥ 20 000), a rerun with the seed from the CI log is reproducible | exact, bytes and error type |
| **G1.2** Config | `go test -tags 'oracle integration' -count=1 ./internal/config/... ./internal/configresolver/...` | env profiles (P1.14), ≥ 300 `updates` (P1.15) | 0 mismatches | exact, JSON per field; error text exact |
| **G1.3** Schema (D8) | `make gate-schema` (= `go run ./tools/schemagate -matrix full`) | clean pg0 instances | (a) 24 cells {py, go} × {384, 1536} × {`public`, `tenant_a`} × {no bank, 1 bank, bank created and deleted}: `diff -u` of canonical dumps (03 §7) is empty; (b) rollback: Python 1.3.0 starts on the DB after Go — 0 `Running upgrade` lines, no `Embedding dimension mismatch` / `Text search mismatch` (`migrations.py:687`, `:1366`), the dump has not changed; (c) 5 revision cases → bootstrap / ok / refusal / refusal / refusal; (d) dimension error texts (incl. dim > 2000) equal Python; (e) simultaneous Python+Go start ×10 runs — 10/10 succeed, the schema is created once; (f) 50 parallel bank create/delete — 0 deadlock errors visible outside, `pg_get_indexdef` of per-bank indexes equals Python; (g) `SHOW` of all GUCs equals Python, including `hindsight.embedding_model` (dimension and `embedding_model_id` from P1.35, not a constant); (h) Go starts with `exact.env`, `exact-mock.env`, `p1-ref-noindex.env` (`VECTOR_INDEX_MIN_ROWS=1e9`): after creating a bank 0 `idx_mu_emb_*` rows and 0 `vector_index_maintenance` rows, as with Python; with `VECTOR_INDEX_MIN_ROWS=1000` — refusal at startup (DV-09); (i) `RUN_MIGRATIONS_ON_STARTUP=false`: on head — start without DDL, on an empty DB — refusal (DV-17) | (a)–(d), (f)–(i) exact, text |
| **G1.4** familyclaw as is (MAC-ONLY) | `scripts/gate/familyclaw-copy.sh` | a fresh `pg_dump -Fc` of familyclaw (`corpus/private/`), two copies in pg0 0.18.1; env per P1.33 | 0 DDL lines (`statement: (CREATE\|ALTER\|DROP\|COMMENT\|GRANT)`) in the pg0 log after Go starts; the canonical schema dump before and after Go starts is equal; fingerprint `verify` passed; `SHOW hindsight.embedding_model` Go = Python; `httpdiff` of the GET corpus (all routes of the phase, bank `family`, all documents, 20 facts, all `async_operations` rows of the dump — the count is printed) Go↔Python is empty, times per the prod-mode policy `R<rank>` (14 §8.3); `hsdump` before/after the walk is equal on both copies, except `bank_stats_cache` and `llm_requests` rows written after startup | exact; `bank_stats_cache` and new `llm_requests` excluded |
| **G1.5** OpenAPI contract | `go run ./tools/specdiff -spec testdata/openapi/served.json -routes docs/routes.tsv -observed out/httpdiff/` | snapshot of the reference's `GET /openapi.json` (C3, per `BASE_PATH` variant), G1.6 observations of both sides | the bytes of `/openapi.json`, `/docs`, `/docs/oauth2-redirect`, `/redoc` from Go equal the Python responses (via `httpdiff`, for `BASE_PATH` `""` and `/hs`); each of the 132 operations in the snapshot is in `routes.tsv` with a status (`implemented`, `stub-501`, `flag-off`, `deferred-404`, `gone-410`, `partial`), and vice versa (+ the hidden `GET /v1/version`); for `status=implemented`, from observations: 0 JSON Schema violations in Go response bodies, response key set = schema property set (except OpenRow), observed codes ⊆ declared ∪ {422, errmap codes}; the Go registry is not compared with the spec (both come from `app.routes`) | exact; keys as a set |
| **G1.6** HTTP differential | `go run ./cmd/hsrun pair --profile p1-ref --seed testdata/seed/p1.dump -- go run ./tools/httpdiff -corpus 'testdata/http/*.jsonl'` | ≥ 1 500 requests: the corpora of tasks P1.20–P1.31, the G4 set (01 §8) for each route of the phase, `hermes.jsonl` (version probe `/v1/version` → `/version` → `/api/version`, operation status, retry, the bank's `GET /config`, 17 §4), `flagoff.jsonl`, `/openapi.json`, `/docs`, `/redoc` | 0 mismatches | status and headers {content-type, retry-after, x-ignored-params, content-disposition, allow, location} — exact; JSON — semantic (float 1e-9 rel., UUID/time per hsdump 14 §8.3–§8.4: `T0+<s>` under a shared clock file); time shape class (`Z`/`+00:00`, presence of microseconds, separator) — exact; key order — exact for response models; lists from `docs/unstable-orders.tsv` — multiset; 5xx — status only; list `detail` of 422 — `[{type, loc}]` exact |
| **G1.7** SDK | `scripts/gate/sdk-p1.sh` | see below | 0 failed, 0 error; skipped count equals the recorded one; 3 green runs in a row | pass/fail |
| **G1.8** Auth and admission | `go test ./internal/httpapi/admission/... ./internal/auth/...` + `httpdiff -corpus testdata/http/auth.jsonl` with `HINDSIGHT_API_TENANT_EXTENSION=hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension` on both sides | the G8 set (01 §8) | 0 mismatches; 401 with the exact body, no `WWW-Authenticate` | exact |
| **G1.9** DB state | `go test -tags integration -count=1 ./internal/... -run 'TestScenarioVsPython\|TestCascadePrimitivesVsPython'` | scenarios P1.21–P1.30 via `hsrun pair` with `p1-ref` and `p1-ref-noindex`, the P1.24 seed | the `hsdump` after each step is equal; `async_operations` rows are equal by type, payload, creation order; invariants 03 §11 item 10 — 0 violations taking the profile into account (3 `idx_mu_emb_*` per bank only with `VECTOR_INDEX_MIN_ROWS=0`, with `1e9` — 0) | exact per the hsdump policy |
| **G1.10** Hygiene | `make lint test` + `go run ./tools/devcheck` | the tree, `docs/deviations.md`, `docs/port-map.tsv` | lint/vet/unit green; each mismatch class accepted by gates G1.5–G1.9 has a line in deviations; `tools/funcscan --check` reproduces `docs/plan/phase-1-functions.tsv` (mechanical walk from the phase handlers, P1.1); each function from it, except those listed with a reason in `phase-1-functions.exclude.tsv`, has a line in port-map | exact |

**Contents of G1.7.**

- Directly against Go (no retain needed): Go SDK `cd reference/hindsight-clients/go && HINDSIGHT_API_URL=$HS_GO_URL go test -v
  -tags=integration -run '^(TestCreateBank|TestSetMission|TestListBanks|TestDeleteBank)$'`; Python
  `pytest tests/test_main_operations.py -k 'TestMission'`; TS `-t 'set mission|the profile endpoint is gone'`
  (13 §2; the tests are read from `reference/` unchanged and run from a temporary copy).
- Through `splitproxy` (retain/recall/reflect → Python, the rest → Go, 13 §2 variant b): Python
  `-k 'TestListMemories or TestBankStats or TestOperations or TestDocuments or TestEntities or TestDeleteBank or
  TestAsyncDeleteBank or TestRetainWithTags'`; Go SDK `-run '^(TestRetain.*|TestCreateBank|TestSetMission|TestListBanks|TestDeleteBank)$'`;
  TS `-t 'list all memories|list with pagination|get bank stats|list operations|delete document|get document|list entities|get entity|delete bank'`.
- Recall/reflect/KB/attachment tests, `TestEndToEndWorkflow`, Rust are not included (phases 3/5, D9).
- Precondition: the same lists are green against plain Python with the same configuration; a test that fails on Python
  is excluded, with the reason recorded in `scripts/gate/sdk-p1.lst`.

**Partial gate G1A (milestone 1A):** G1.1 for `pyfmt`, `pyjson`, `pyiso`; G1.2; G1.3 in full; G1.5 and G1.6 on
the monitoring, banks, config, aliases, operations, flag-off routes and `hermes.jsonl`; G1.7 — only the "direct" list; G1.8.
Command: `make gate-p1a`.

## 6. Deviations the phase expects to record

Each line goes into `docs/deviations.md` before a gate accepts it (D12). "Temp." — closed by
the next phase, does not remain in the final list.

| # | Area | Python 1.3.0 | Go | Reason / source | Test |
|---|---|---|---|---|---|
| DV-01 | Schema | migrates an old known revision up to head | refusal at startup: "run hindsight-api 1.3.0 once" | D8, 03 §5, §12 | G1.3 (c) |
| DV-02 | Schema | unknown revision or > 1 row in `alembic_version` — alembic behavior | refusal at startup | D8, 03 §11 item 4 | G1.3 (c) |
| DV-03 | Schema, **fix candidate** | FK `invalidated_mu_document_fkey` is created only in the first migrated schema | reproduced | 03 §5.3; D12 | G1.3 (a) |
| DV-04 | Routes, config | with the default flags (prod: all `true`, 17 §1) the 22 knowledge-bank routes, `files/retain`, transfer/clone/files-download, MCP work; attachments are served | the flags `ENABLE_KB`, `ENABLE_FILE_UPLOAD_API`, `ENABLE_DOCUMENT_EXPORT_API`, `ENABLE_DOCUMENT_IMPORT_API` (and `MCP_ENABLED` until phase 5) are forced to `false` under any env; the routes answer byte for byte like Python with the flag off (KB → 404 `Not Found`, the file-upload/export/import/clone texts); `/version` returns the forced `false`; `GET /attachments/{id}` → 404 `Attachment not found` | D9; 17 §1 features; 01 §4.6 | G1.5 (`flag-off`/`deferred-404`), G1.6 (`flagoff.jsonl`, `hermes.jsonl` — 0 mismatches, because `p1-ref` turns off the same flags for Python) |
| DV-05 | 422 | Pydantic 2.14.4 text of `msg`, `ctx`, `url`, `input` | `type` and `loc` exact, `msg` aims for 100 % on common types, the rest is best effort | 01 §8 G4; 17 F1 | G1.6 |
| DV-06 | 5xx | body `{"detail": str(exc)}` with the internal exception text | same status, Go error text | 01 §4.1 | G1.6 (status only) |
| DV-07 | SQL | schema name quoted only when needed | always quoted | 03 §3.3 | G1.3 |
| DV-08 | Order | `list_operations`, `llm_requests`, `bank_page_rows`, observation sources, `link_counts` — no tiebreak; the order on ties is set by the PG plan | same SQL; the order on ties is not guaranteed to be equal | 11 §4, 12 §6.5, 16 §6 | G1.6 (multisets) |
| DV-09 | Config | `VECTOR_EXTENSION`≠pgvector, `TEXT_SEARCH_EXTENSION`≠native, `EXTERNALLY_OWNED_ROUTINES`, third-party `*_EXTENSION` work; `VECTOR_INDEX_MIN_ROWS`>0 turns on lazy indexes and `vector_index_maintenance` | refusal at startup for these settings; `VECTOR_INDEX_MIN_ROWS` sub-case: `0` and `≥ 1e9` are accepted (with `≥ 1e9` there are no per-bank indexes and no `vector_index_maintenance` rows, as with Python below the threshold), `0 < N < 1e9` → refusal; a dropped feature in the off state is accepted silently | D9; 03 §9; 08 §11; 16 §10; 14 §9 | G1.2, G1.3 (h) |
| DV-10 | CLI | `--workers N` starts N uvicorn processes | the flag is accepted, one process | 01 §1.1; 16 §9 (`metrics_multiworker`) | unit `cmd` |
| DV-11 | `/metrics` | OTel names `hindsight_*` | a subset of phase 1 names; the set and labels differ | 16 §9; 17 F7 (not scraped) | none (not compared) |
| DV-12 | JSON input | a lone surrogate `\ud800` passes into `str`, fails in PG (22P05 → 400) or somewhere earlier | the exact behavior is fixed by P1.6 from the oracle; if Go cannot reproduce it — 400 with the same body at input | 01 §4.1 (22P05) | G1.1, G1.6 |
| DV-13 | health | `db_acquire_ms`, `db_pool_*` — asyncpg semantics | same keys, values from pgxpool | 10 §8 | G1.6 (fields excluded) |
| DV-14 | Temp. | `POST /prompts/preview` renders the prompt | 501 until P2.30 (retain), P4.18 (consolidation) and P5.14b (reflect) wire in the renderers | §1, P1.31 | — |
| DV-15 | Temp. | the routes of phases 2–5 work; `/mcp` is mounted | 501 `{"detail":"Not implemented yet"}`; `/mcp` → 404 | §1 | G1.5 (stub-501 list) |
| DV-16 | Temp. | the worker executes enqueues after deletion | `async_operations` rows are created and stay `pending` until phase 2 (retain, graph_maintenance) and phase 4 (the rest) | §1 "Worker state" | G1.9 |
| DV-17 | Startup | `RUN_MIGRATIONS_ON_STARTUP=false` skips migrations, an empty DB surfaces as query errors | `false` = verify only; an empty or non-head DB → refusal at startup | 01 §1 (`server.py`); D8 | G1.3 (i) |
| DV-18 | Startup | `load_dotenv(find_dotenv(usecwd=True), override=True)` — a `.env` from cwd and above overrides env | `.env` is not read; env comes only from the process (in prod there is no `.env`, systemd) | 13 §8; 01 §1 | unit `cmd` |
| RP-01 | Reference (D5) | hash randomization | `PYTHONHASHSEED=0` in the reference; no consequences for prod; this is phase 0's RP-1, not a new patch | D5 | — |
| H1-01 | Harness | the reference in prod: maintenance loop and worker on, MCP/KB/transfer flags `true` | profile `p1-ref`: everything off (§4.0) so that comparisons do not drift; on the familyclaw copy — `LLM_PROVIDER=mock` and, if needed, `EMBEDDINGS_OPENAI_DIMENSIONS=1536` | §4.0, P1.33 | — |
| H1-02 | Harness | the `mental_models` rows in the seed are created by reflect/refresh | synthetic rows from the SQL fixture `p1-mm.sql` (P1.24) | 13 §2 (the mock reflect path is unverified) | — |

**Fix candidates the phase reproduces unchanged (D12):** DV-03; semantic self-links
(45/45 facts, 17 F4) — visible in `/graph` and `link_counts`; the invariant "no self-links" in G1.9 is replaced by "exactly
one semantic self-link per fact"; the tie in `Counter.most_common` in `_summarise_child_error_messages` (10 §6 item 5);
`list_banks_page`/`bank_page_rows` without `ORDER BY` (16 §6).

## 7. Risks and fallbacks

| # | Risk | Weight | Signal | Fallback |
|---|---|---|---|---|
| R1 | 422/binder parity with FastAPI 0.165 + Pydantic 2.14.4 (prod), not with the `uv.lock` versions: lax coercions, error order, `loc` for aliases, the `datetime\|str` union | high | P1.17: share of matching `[{type, loc}]` < 100 % after 2 days | golden files only from the prod venv (17 F1); for the remaining cases narrow the comparison to `type` + the first error and record DV-05; do not write a hand rule per case — generate them from `routesgen` |
| R2 | The schema does not open prod: the familyclaw catalog fingerprint differs from bootstrap (migration history, pg0 18.7 vs local, `fsync=off`, extensions) | medium (03 §3.4: the schema-only familyclaw dump already matched a fresh 1.3.0, except three per-bank indexes and the version header) | P1.33 fails on `verify` | the fingerprint `testdata/schema/familyclaw.fingerprint` from the already captured 03 §3.4 result is checked in P1.12 without SSH (the task stays CLOUD-OK); the flag `--schema-verify=warn` is for diagnostics only (not for prod); a second "prod-history" fingerprint variant in the asset if the difference is harmless and recorded |
| R3 | Scope: delete cascades and the SDK gate rely on retain/consolidation primitives (phases 2/4); the estimate is ×3–4 the original | high | milestone 1A not closed by cycle-day 15 | split the phase into 1A/1B (Appendix A item 1): 1A — skeleton + prod path, 1B — runs in parallel with phase 2; the split proxy keeps the SDK gate working without Go retain |
| R4 | pgx vs asyncpg types: `float4` (`confidence`, `proof_count` …) becomes a float64 with a "tail" in Python (`0.8999999761581421`), `timestamptz` → `isoformat`, `numeric`, `jsonb` | medium | float mismatches in `httpdiff` | a single row rendering layer in `internal/store/pg` (P1.13) with the rule "float4 → float64 via float32", a test on all columns of the 30 tables by type from the dump |
| R5 | GET routes write: operation parent self-healing, `bank_stats_cache` upsert, `last_used` in caches | medium | the shadow/read-only copy changes | reproduce the behavior; `bank_stats_cache` is excluded in G1.4; note it in the protocol for shadow (phase 6) |
| R6 | Oracle throughput: 100k cases × ~15 targets; cold venv start | medium | `make test-oracle` > 20 min | batched sending (P1.2), running targets in parallel, a nightly full run, 10k in PRs |
| R7 | Time zone: `date_trunc` in timeseries and stats depends on the session `TimeZone`, Python does not set it | medium | bucket differences on machines with different TZ | Go does not set `TimeZone`; the gate runs both servers against one pg0 instance; a test with `TZ=Europe/Berlin` and `UTC` |
| R8 | Tokenizer: 0 mismatches verified on 3 011 lines (15 §1), not on 100k | low | G1.1 finds a mismatch | a fork of `tiktoken-go` with a fix or an own BPE implementation on the loaded ranks (~400 lines) |
| R9 | Conflicts between parallel sessions in shared packages (`store/pg`, `apiresp`, `routes.gen.go`) | medium | frequent merge conflicts | package owners per track; generated files are regenerated, not edited by hand |

## 8. Questions for the user

Only what changes the work. Until answered, the session proceeds with the default given in parentheses.

1. **Q1.** May a read-only `pg_dump` of familyclaw be taken on the Mac for P1.33 (the data stays in
   `corpus/private/`, does not go into git, is deleted after the gate)? (Default: yes, only locally in P1.33.
   For P1.12 only the catalog fingerprint is committed, built from the 03 §3.4 result — no data and no SSH.)
2. **Q2.** Fix candidates (§6): the schema order FK bug, semantic self-links, the tie in the error summary.
   Reproduce or fix in Go? (Default: reproduce, D12.)
3. **Q3.** Split the phase into 1A/1B so that phase 2 starts after milestone 1A (≈14–15 days) rather than after the whole phase
   (≈20–22 days)? (Default: yes, Appendix A item 1.)
4. **Q4.** Who manages pg0 in prod after cutover: Go via a `pg0://…` URL (as Python does now) or systemd
   `ExecStartPre`? This affects how production-grade `internal/db/pg0` should be in P1.11. (Default: as in
   Python.)
5. **Q5.** Does Go need multi-schema (`DATABASE_SCHEMA` ≠ `public`, tenants) and `BASE_PATH`? Prod has neither
   (17 F2, F9). Without them the G1.3 matrix halves, and P1.12 shrinks by ~0.5 day. (Default: support them,
   system-tests require them, 13 §1.5; `BASE_PATH` is implemented in P1.16 and checked in G1.5/G1.6.)
6. **Q6.** Transfer (D9): in phase 1 the six transfer/clone/download routes answer "flag off", and SciFact in
   phase 6 is seeded through Python (DV6-06). Is a full `/transfer/import` in Go needed earlier (≈2–3 days in
   a separate phase)? (Default: no, "later".)
7. **Q7.** The flags of deferred features (`ENABLE_KB`, file upload, document export/import) are forced off in Go,
   and after cutover prod `/version` will show `false` instead of today's `true`. Hermes 1.2.4 takes only
   `version`/`api_version` from the version check response (15 §6, `__init__.py:190-231`). Acceptable? (Default: yes, DV-04.)

Question D7 (analyzer languages in prod) concerns phase 3 and does not change the work here.

## 9. Starter prompt for an autonomous session

```
You are executing phase 1 of the Go port of Hindsight 1.3.0. Plan: docs/plan/phase-1-foundation-schema-api.md
(read all of it), decisions D1–D12: docs/plan/README.md §3, notes:
docs/research/NN-*.md (references in the plan of the form "NN §x").
Order: tasks P1.k following the graph in §4.7; take the nearest task with no open dependencies in your track
(<F|D+C|H|domains — set by the orchestrator>). For each task: read the listed note sections and the Python code
in reference/ (do not change it), write the task's check test, then the code, until the check is green.
Any accepted mismatch with Python first becomes a line in docs/deviations.md. No restating comments in the code.
Do not use time.Now/uuid.New outside internal/clock and internal/ids. Extend the phase 0 artifacts (internal/clock, hsrun,
tools/pyoracle, internal/harness/oracle, the harness/profiles profiles), do not recreate them. All comparisons
with Python go through hsrun with the p1-ref profile (§4.0). Private data only in corpus/private/ and recordings/private/;
run scripts/harness/guard-private.sh before committing. When a task is done, update docs/reports/phase-1.md (task, check
command, result, lines of code). The phase is closed only when BOTH targets are green: make gate-p1-cloud and
make gate-p1-mac (G1.4, MAC-ONLY). In the cloud: bring gate-p1-cloud to exit 0, record G1.4 as pending-MAC in
docs/reports/phase-1.md and stop — the phase stays open.
```

## Appendix A. Decisions to revisit

1. **The "prod path first" order (D10).** Phase 1 at the brief's scope is ≈20–22 days of critical path. Proposal:
   milestone 1A (skeleton + schema + banks/config/aliases + operations + monitoring: everything Hermes calls besides
   retain/recall/reflect, 17 §4) closes gate G1A, after which phase 2 (retain) starts in a separate session,
   and 1B (documents, memory, entities, statistics, logs, preview) runs in parallel. Phase 2 needs the 1B documents and delete
   cascades only as `delete_stale_observations` and enqueueing, and those are in P1.25.
2. **D3, response structs "by hand".** 01 §6 proposes generation. The property order in `openapi.json` matches
   pydantic field order (the schema is built from the model), so the plan generates the structs (`tools/genresp`) and
   hand-edits only the exceptions; P1.18 checks this byte for byte via the oracle. Saves ≈3k lines of hand-written code.
   If the oracle finds a model where the order differs, it goes into the hand-written list.
3. **The phase 1 SDK gate requires retain** (almost all live SDK tests write memory first, 13 §2). Without changing
   the gate it is unreachable until phase 2. The plan uses a split proxy with Python retain on a mock LLM (P1.32, 13 §2
   variant b) and a "direct" list of 5 tests without retain.
4. **Phase estimate.** The original 0.5–1 week → ≈39 cycle-days sequentially, ≈20–22 days of critical path with
   three sessions (§3). The overall port budget should be revisited: phase 1 alone is ≈34.5k lines.
5. **The version claim in 15 §6 is wrong.** 15 §6: the server serves only `/version`, `/v1/version` → 404. The prod
   fact (17 §1) and 01 §2 (`http.py:5067`, `include_in_schema=False`): `/v1/version` answers 200. Go serves both;
   no "fix" of the Hermes probes is needed.
6. **The API key is not on the prod path** (17 F2: no authentication). The task is cheap (~120 lines) and needed for G8 and
   system-tests, so it stays in 1A, but it can move to 1B without harm.
7. **The prompt preview skeleton in phase 1** checks almost nothing: validation and 404. Proposal: move
   P1.31 entirely to phase 2, where the renderers and the D4 golden matrix appear; `tools/previewcapture` is useful as an early
   prompt gate, but belongs to D4.
8. **D2 "before any server function".** Phase 1 barely needs `pyre` and `tokenizer` (only fuzzy tags and
   `tokenize_query`); the plan keeps them in track F, but they do not block milestone 1A.

## Review: accepted and rejected findings

Adversarial review of 2026-12-03, 18 findings: 18 accepted, 0 rejected. Each was checked against the notes and the code in
`reference/`. Numbers follow the order of the review list.

| # | Severity | Where | Decision | Reason (one line) |
|---|---|---|---|---|
| R-01 | blocker | P1.12, DV-09, P1.14 | accepted | 14 §9 and phase 0's `exact*.env` set `VECTOR_INDEX_MIN_ROWS=1e9`. `per_bank_indexes_are_eager()` (`_vector_index.py:283`) builds no indexes below the threshold, so `0` and `≥1e9` are accepted, while `0<N<1e9` is refused. Added G1.3 (h) and per-profile G1.9; the DV-09 edit from P2.0 is now done in phase 1 |
| R-02 | blocker | P1.20, P1.11, P1.12 | accepted | `embeddings.py:1001-1005,1120-1127,2560-2567`: the prod model is not in `MODEL_DIMENSIONS`, Python sends a probe request. The new task P1.35 comes before P1.11 and P1.12 and is checked via C5/C6 |
| R-03 | major | §5, P1.21–P1.32 | accepted | `maintenance.py:214-226`: with `1e9` intervals the loop still starts (startup tick), only `0` turns it off. The `p1-ref.env` profile and the loop-off check are described in §4.0 |
| R-04 | major | P1.1–P1.3 | accepted | P0.1, P0.3 and P0.13 already provide the skeleton, clocks and oracle. P1.1–P1.3 are rewritten as extension tasks, using `$REF_PY` and the phase 0 private paths; estimate −0.75 day (not −1.5: `ids`, `funcscan` and the registries remain) |
| R-05 | major | §4.0, P1.21–P1.30, G1.6/G1.9 | accepted | 14 §8.3: `T0+<s>` labels work only with a shared frozen clock. All comparisons go through `hsrun pair` with one clock file; G1.4 uses the `R<rank>` policy |
| R-06 | major | §1 item 7, P1.16, G1.5 | accepted | The committed `openapi.json` is formatted with indent 2, went through `_restore_binary_format` and was captured on the lock version of FastAPI. Go serves the C3 snapshot, `/docs` and `/redoc` are in the corpus, G1.5 moved to observations |
| R-07 | major | P1.14, DV-04, G1.6 | accepted | 17 §1: in prod all flags are `true`. The flags are forced off, the "flag off" responses match byte for byte, `p1-ref` turns off the same flags for Python. Refusal at startup remains only for settings without an off equivalent |
| R-08 | major | §1 item 9, DV-04, routes.tsv | accepted | 01 §2: L = 7. Six routes answer with Python's "flag off" texts (`http.py` ~8645–9093), the clone rule "both flags needed" is ported. The D9 decision is recorded, question Q6 added |
| R-09 | major | §4.7 | accepted | P1.19 moved to 1A and became a prerequisite of P1.20. The typed clear moved to P1.26, after P1.25 (11 §2.4 item 2a, item 6). Added edges P1.14 → P1.35 → P1.11 → P1.12 and P1.13 → {P1.24, P1.27–P1.29}; path recomputed |
| R-10 | major | §9, P1.34, §5 | accepted | Targets split into `gate-p1-cloud` and `gate-p1-mac`. In the cloud G1.4 is recorded as `pending-MAC`, the phase stays open (brief: "opens familyclaw DB as is") |
| R-11 | major | P1.14, P1.15, P1.22 | accepted | 17 §3.3 and 08 §11.1: `GET /config` returns all 64 fields, including dropped ones. `configscan` and the oracle cover all 64, `/config` keys are compared exactly |
| R-12 | minor | G1.6, P1.13, P1.18 | accepted | `http.py:821` (`datetime`) and `:2082` (`str`) give different time shapes on the wire. Added `PydanticTime` and an exact shape class check in `httpdiff` |
| R-13 | minor | P1.24, P1.25 | accepted | 13 §2: the mock reflect path is unverified. The seed is built like this: worker on with `exact-mock` for retain and consolidation, MMs are a synthetic SQL fixture (H1-02) |
| R-14 | minor | G1.10, P1.1 | accepted | The function list is now generated by `tools/funcscan` from the phase handlers. Exclusions live in a separate file with reasons |
| R-15 | minor | G1.4, P1.33 | accepted | The number 27 (17 §3.6) will go stale. Now "all rows of the dump, the count is printed"; the copy's env is set (`mock` LLM, key or `DIMENSIONS`), new `llm_requests` excluded |
| R-16 | minor | R2, Q1, P1.12 | accepted | 03 §3.4 already showed the schemas match. R2 lowered to "medium", the fingerprint is built from the committed 03 dump without SSH, P1.12 stays CLOUD-OK |
| R-17 | minor | P1.14, P1.16, Q5 | accepted | 13 §8 (`.env`), 01 §4.4 (`root_path`), 01 §1 (`run_migrations_on_startup`): added DV-18 (`.env` is not read) and DV-17 (verify only), `BASE_PATH` implemented in P1.16 and included in G1.5/G1.6 |
| R-18 | minor | §3, §4.7 | accepted | Tracks D+C and H (with P1.19 in 1A) at ≈ 8.5 days each determine the start of P1.20. New estimate: 1A ≈ 14–15 days, phase ≈ 20–22 days of critical path, ≈ 39 days sequentially; owners of the new tasks named in §4.7 |

Assumptions made without asking the user:

- If the config validator does not accept `0` for the maintenance intervals, P1.19 picks another value for which
  `_any_job_enabled()` is false.
- The refusal threshold for `VECTOR_INDEX_MIN_ROWS` is taken as in phase 2 (`≥1e9`), not `≥1e6` as the review proposed: this keeps
  the phases consistent.
- The value of the GUC `hindsight.embedding_model` for `openrouter` is taken from phase 0 C6; 17 did not capture it.
