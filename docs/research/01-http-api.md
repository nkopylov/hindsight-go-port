# 01 — HTTP API surface (Hindsight 1.3.0, hindsight-api-slim)

Paths below are relative to `reference/hindsight-api-slim/hindsight_api/` unless noted.
Status: complete for the 1.3.0 reference (pinned 47831d5). Items marked **unverified** need a phase-0 check against a running Python server. Sections: 0 numbers · 1 files/CLI/admission · 2 route inventory · 3 cross-cutting (unknown params, alias, metrics, routing) · 4 per-chunk notes on http.py (4.1–4.7) · 5 Hermes · 6 oapi-codegen · 7 Go layout · 8 gates · 9 risks.

## 0. Numbers (verified)

| Claim (brief) | Value found | Evidence |
|---|---|---|
| 133 routes | 133 = 111 decorators in `api/http.py` + 22 in `knowledge/routes.py` | `grep -cE "@(app|router)\.(get|post|put|patch|delete)\(" api/http.py` → 111; same on `knowledge/routes.py` → 22 |
| 132 ops in openapi.json | 132 (= 133 − 1 hidden: `GET /v1/version`, `include_in_schema=False`, `api/http.py:5067`) | python count over `paths[*][method]` |
| 103 paths | 103 | same script |
| 235 schemas | 235 | `len(components.schemas)` |
| OpenAPI version | **3.1.0**, info.version 1.3.0 | `reference/hindsight-docs/static/openapi.json` (identical copy at `reference/skills/hindsight-docs/references/openapi.json`, `cmp` equal) |

## 1. Files and process layout

| File | Lines | Role |
|---|---|---|
| `api/http.py` | 10483 | All Pydantic request/response models (lines ~54–~4990), `create_app` (FastAPI app, middleware, exception handlers, lifespan), and 111 route handlers (first decorator at 5001, last at 10442). |
| `knowledge/routes.py` | (22 routes) | Knowledge-bank routes, mounted via `include_router` (DEFERRED in the port). |
| `api/__init__.py` | 138 | `create_app(memory, http_api_enabled, mcp_api_enabled, mcp_mount_path="/mcp")` — wraps the HTTP app; when MCP enabled adds `MCPMiddleware` intercepting `/mcp*` (no Starlette Mount → no 307 for `/mcp`) and chains 3 MCP lifespans (multi-bank, single-bank, knowledge-bank) around the app lifespan (`api/__init__.py:73-107`). |
| `api/unknown_params.py` | 257 | `UnknownParamsRoute(APIRoute)`: per-route bank-alias resolution, knowledge-bank refusal, unknown-param detection → `X-Ignored-Params`. |
| `api/observability.py` | 170 | Pure-ASGI `HttpObservabilityMiddleware`: metrics by route template + injects `x-ignored-params`. |
| `api/disconnect.py` | 123 | Pure-ASGI `ClientDisconnectCancellationMiddleware` for recall/reflect/retain/graph/kb-search. |
| `api/admission.py` | 320 | Per-operation admission lanes (semaphore + bounded wait → 503 + Retry-After / 499). |
| `api/gzip_offload.py` | 62 | GZip middleware, compresses bodies ≥64 KiB in a thread. |
| `api/passthrough_headers.py` | 56 | Allow-listed request headers forwarded to extensions. |
| `api/content_disposition.py` | 19 | RFC 6266/5987 `Content-Disposition` builder. |
| `api/mcp.py` | 714 | MCP transport (out of scope for this note; see MCP reader). |
| `server.py` | 94 | `uvicorn hindsight_api.server:app` entrypoint (module-level app; loads `.env`, OPERATION_VALIDATOR & TENANT extensions, `MemoryEngine(run_migrations=config.run_migrations_on_startup)`, `create_app(..., mcp_api_enabled=config.mcp_enabled)`). |
| `main.py` | 506 | CLI `hindsight-api`: argparse flags, daemon mode, pre-bind probe, uvicorn.run. |
| `pagination.py` | 21 | `MAX_PAGE_LIMIT=1000`, `MAX_GRAPH_LIMIT=5000`; `limit` above cap is **trimmed, not rejected** (`AfterValidator(min(v,cap))`). |
| `provider_auth.py` | 57 | `requires_api_key(provider)`: false for custom `pkg.mod:Class` (contains `:`), for anthropic when `ANTHROPIC_FEDERATION_RULE_ID` set, and for 17 key-less providers (ollama, lmstudio, …, mock, none, vertexai, bedrock …). |

### 1.1 CLI (`main.py`) — what Go `cmd/hindsight-api` must accept
Flags (`main.py:190-275`): `--host` (default `config.host or DEFAULT_HOST`, env `HINDSIGHT_API_HOST`), `--port` (env `HINDSIGHT_API_PORT`), `--log-level {critical,error,warning,info,debug,trace}`, `--reload`, `--workers N`, `--access-log/--no-access-log`, `--proxy-headers`, `--forwarded-allow-ips`, `--ssl-keyfile`, `--ssl-certfile`, `--daemon` (forces host 127.0.0.1 unless explicit/configured, port `DEFAULT_DAEMON_PORT` unless explicit; `main.py:120-138`), `--idle-timeout` (ignored, prints warning).
- Pre-bind probe: bind (SO_REUSEADDR, no listen) and retry EADDRINUSE every 0.5 s for 5 s; on failure print `Error: cannot bind host:port: …` and exit 1 (`main.py:141-180, 327-330`). Done *before* engine init to avoid restart storms.
- uvicorn: `timeout_keep_alive=30` (longer than aiohttp's 15 s client keep-alive), `timeout_graceful_shutdown=5` (`main.py:~445`). Go: `http.Server{IdleTimeout: 30s}`, `Shutdown` ctx 5 s.
- SIGINT/SIGTERM → stop embedded pg0 then exit(0) (`main.py:94-111`). Go must stop pg0 too if it ever manages it (prod uses embedded pg0 — see brief).
- `ENV_WORKERS` is exported to env (`os.environ[ENV_WORKERS]=…`) and admission limits are per process. Go: single process; treat `--workers` as accepted-and-ignored (record as deviation) or use it only for the admission formula.

### 1.2 Admission control (`api/admission.py`, config.py:1978-2004, 3535-3564, 5840-5880)
Lanes: `recall`, `reflect`, `retain`, `kb_search`. Each `LaneConfig(max_in_flight, max_wait_seconds)`.
- `max_in_flight = admission_in_flight_for(env, per_core, workers)`: env>0 → env; env<0 → 0 (lane off); env==0 (default) → `max(per_core, round(per_core * cpu_count/ max(1,workers)))`. per_core: recall 16, reflect 16, retain 32, kb_search 16. Python `round` = banker's rounding (Go `math.RoundToEven`).
- `max_wait`: env ms/1000; defaults recall 30000 ms, reflect 5000 ms, retain 2000 ms, kb_search 30000 ms. `max_wait<=0` → timeout 0.001 s ("never queue").
- Implemented as a yield-dependency on routes (`admit_for(op)`), resolved before body deserialisation. Outcomes: timeout → **503** `{"detail": "Server is at capacity for '<lane>' (<limit> concurrent); try again shortly."}` + `Retry-After: max(1, round(waited))` (or 1 if waited==0) (`admission.py:91-93, 290-295`); client disconnected while queued → **499** `client disconnected while queued` (`admission.py:286-289`).
- Go: `golang.org/x/sync/semaphore.Weighted.Acquire(ctx with timeout)` — ctx cancellation from `r.Context()` gives the disconnect race for free. Stats (`LaneStats`) are only logged/inspected; not exposed via API (unverified whether /metrics exports them — check `metrics.py`).

### 1.3 Disconnect cancellation (`api/disconnect.py:51-72`)
Monitored when path ends with `/memories/recall` or `/reflect`; `GET …/graph`; `/v1/default/knowledge-banks/*/search`; `POST …/memories` (retain). A pump task drains ASGI `receive`; on `http.disconnect` trips a `CancellationToken` stored at `scope["hindsight.cancellation_token"]`. Note: docstring says the pump queue is bounded at one message but the code uses an unbounded `asyncio.Queue()` (`disconnect.py:98`) — irrelevant for Go. Go equivalent: `r.Context().Done()` (net/http cancels ctx on client close for HTTP/1.1 once body is read). Cancellation of handler work is the behaviour to keep.

### 1.4 GZip (`api/gzip_offload.py`)
Starlette GZip semantics: only when `Accept-Encoding` contains `gzip`; `minimum_size` and `compresslevel` set in `create_app` (see §4). Large bodies compressed off-loop — irrelevant in Go. Go: `github.com/klauspost/compress/gzhttp` with same min size; byte-identical gzip output is NOT required (clients decompress), but `Content-Encoding`/`Vary: Accept-Encoding` headers should match.


## 2. Route inventory (by group, with Go scope)

Source: decorator scan of `api/http.py` (script: walks every `@app.<method>(` decorator, records path, handler, `response_model`, `status_code`, `precheck_for`/`admit_for` deps, `@audited`). 111 decorators = **102 handler functions** + 9 stacked alias decorators (8 deprecated `/knowledge-base/*` page aliases at 6795-7162 + hidden `/v1/version` at 5067). Plus 22 knowledge-bank routes in `knowledge/routes.py`. Starlette matches **in registration order** (first full match wins), so the Go router must preserve order for overlapping patterns (see §3.4).

Scope legend: **P** = port in phase 1–5; **410** = always-410 stub (trivial port); **D** = deferred per brief (knowledge banks, attachments/file parsers) → Go answers 404 `{"detail":"Not Found"}`, record deviation; **L** = later/partial (transfer, clone).

| Group | Routes (method path → handler line) | Scope | Notes |
|---|---|---|---|
| Monitoring (6) | GET `/health` 5001, GET `/health/ready` 5018 (both: `memory.health_check()` dict, 200 if `status=="healthy"` else 503, raw JSONResponse), GET `/health/live` 5035 (`liveness_response()`, no DB), GET `/version` 5054 + hidden GET `/v1/version` 5067 (VersionResponse from raw config), GET `/metrics` 5100 (Prometheus text, `CONTENT_TYPE_LATEST`) | P | No auth on any. Hermes probes `/v1/version` → `/version` → `/api/version`. |
| Memory core (12) | GET `/graph` 5126 (raw `orjson.dumps(engine dict)`, bypasses response_model; disconnect-cancel), GET `/memories/list` 5187, POST `/memories/dry-run-extract` 5298 (flag `ENABLE_DRY_RUN_EXTRACT` else 404; precheck), POST `/prompts/preview` 5356, GET/PATCH `/memories/{memory_id}` 5421/5453, GET `/memories/{memory_id}/history` 5515, POST `/memories/recall` 5546 (precheck+admit recall), POST `/reflect` 5793 (precheck+admit reflect), POST `/memories` 9749 (retain; precheck+admit retain), DELETE `/memories` 10225, DELETE `/memories/{memory_id}/observations` 9268 | P | all paths prefixed `/v1/default/banks/{bank_id}` |
| Files retain (1) | POST `/files/retain` 10056 (multipart: `files[]` + `request` JSON string form field) | D | file parsers deferred |
| Banks (20) | GET `/v1/default/banks` 5980, GET `/stats` 6012, POST `/health/llm` 6072 (flag `enable_bank_llm_health` else 404), GET `/stats/memories-timeseries` 6107, PUT/PATCH/DELETE `/{bank_id}` 8270/8315/8361, GET/PUT `/profile` 8088/8101 (410), POST `/background` 8116 (410), GET/POST `/aliases` 8153/8176 (201), PATCH/DELETE `/aliases/{alias}` 8207/8242, GET/PATCH/DELETE `/config` 9301/9330/9367 (writes gated by `ENABLE_BANK_CONFIG_API` → 404), POST `/import` 8393, GET `/export` 8480 (bank template), GET `/v1/bank-template-schema` 9133 | P | |
| Entities (5) | GET `/entities` 6142, GET `/observations/tree` 6194, GET `/entities/graph` 6242, GET `/entities/{entity_id}` 6291, POST `/entities/{entity_id}/regenerate` 6348 (410 "This endpoint is deprecated. Entity observations are no longer supported.") | P | |
| Mental models (9) | GET/POST `/mental-models` 6373/6537, GET/PATCH/DELETE `/mental-models/{id}` 6449/6712/6755, GET `…/history` 6506, POST `…/refresh` 6584, POST `…/dry-run-refresh` 6626, POST `…/clear` 6676 | P | Hermes: `get_mental_model` |
| Pages (8 + 8 deprecated aliases) | GET `/pages/tree` 6795, POST `/pages/folders` 6834 (201), POST `/pages` 6878 (201), GET `/pages/export` 6943, GET `/pages/search` 6996, GET `/pages/{page_id}` 7045, PATCH/DELETE `/pages/nodes/{node_id}` 7082/7162; aliases under `/knowledge-base/{tree,folders,pages,export,search,pages/{page_id},nodes/{node_id}}` share handlers | P | Hermes: page tree/get/search (falls back to the `knowledge-base` names on old servers) |
| Directives (5) | GET/POST `/directives` 7203/7288, GET/PATCH/DELETE `/directives/{id}` 7256/7323/7362 | P | |
| Documents & chunks (9) | GET `/documents` 7394, GET `/documents/{document_id:path}/chunks` 7477, GET `…/history` 7537, POST `…/reprocess` 7582, GET/PATCH/DELETE `/documents/{document_id:path}` 7625/7772/7837, GET `/tags` 7662, GET `/v1/default/chunks/{chunk_id:path}` 7733 | P | `:path` converters (doc ids may contain `/`) |
| Operations (5) | GET `/operations` 7880, GET/DELETE `/operations/{operation_id}` 7932/7970, POST `…/retry` 8007, DELETE `…/delete` 8040 | P | Hermes: get_operation_status, retry_operation |
| Observations & consolidation (5) | DELETE `/observations` 9145, GET `/observations/scopes` 9170, POST `/consolidation-strategies/preview` 9208, POST `/consolidation/recover` 9243, POST `/consolidate` 9394 | P | |
| Webhooks (5) | POST/GET `/webhooks` 9457 (201)/9518, DELETE/PATCH `/webhooks/{id}` 9585/9616, GET `…/deliveries` 9699 | P | |
| Audit / LLM trace (5) | GET `/audit-logs` 10271, `/audit-logs/stats` 10314, `/audit-logs/{log_id}` 10347, GET `/llm-requests` 10374, `/llm-requests/stats` 10442 | P | read-only over `audit_logs` / llm trace tables |
| Transfer (6) | GET `/document-transfer` 8577 (410), POST `/document-transfer/export` 8607 (202), POST `/document-transfer` 8671 (202, multipart ZIP), POST `/transfer/export` 8745 (202), POST `/transfer/import` 8829 (202, multipart ZIP), POST `/clone` 8936 (202) | L (410 stub = P) | async ops + ZIP format |
| Attachments / files (2) | GET `/attachments/{attachment_id}` 9018, GET `/v1/default/files/download/{key:path}` 9072 (StreamingResponse; used for transfer-export downloads) | D / L | |
| Knowledge banks (22) | `/v1/default/knowledge-banks/**` (knowledge/routes.py) | D | |

Totals: P = 102 decorators (6+12+20+5+9+16+5+9+5+5+5+5; incl. 8 page aliases, 1 hidden `/v1/version`, 4 always-410 stubs in P groups), L = 7 (6 transfer incl. the 410 stub + files/download), D = 24 (files/retain, attachments, 22 knowledge-bank) → 133 ✓. (Exact per-route scope to be kept in a generated `docs/routes.tsv` in phase 1.)


## 3. Cross-cutting behaviour (middleware, errors, auth, headers)

### 3.1 Unknown params → `X-Ignored-Params` (`api/unknown_params.py`, `api/observability.py`)
Per route, computed once at startup (`unknown_params.py:86-108`): known query names = all `query_params` of the dependant **and its sub-dependencies** (name + alias); path param names; known body names = request-model `model_fields` keys + their `alias` (e.g. `async_` ↔ `async`). Per request (`unknown_params.py:204-224`):
1. every query key not in known-query ∪ path-params → ignored (in query order, duplicates kept as many times as `request.query_params` iterates — Starlette `QueryParams` iteration yields unique keys? **unverified**; check with a test).
2. if body model exists and method ∈ {POST,PUT,PATCH} and `content-type` contains `application/json`: parse JSON (malformed → skip, FastAPI reports 422); if dict, every top-level key not known → ignored (insertion order). Nested unknown keys are NOT reported.
3. joined with `", "`, logged at WARNING `Unknown parameters ignored: [%s] for %s %s`, stashed on scope; observability middleware appends header `x-ignored-params` on **every** response incl. errors; value sanitised: chars outside `' '..'~'` → `?` (`observability.py:120-129`).
Important: unknown body fields are **ignored, not rejected** (Pydantic default `extra="ignore"` — verify per model in models chunk; some models may use `extra="forbid"`). Go: decode with a map of known keys per route (generated list), `encoding/json` default ignores unknowns — matches.

### 3.2 Bank alias resolution and knowledge-bank refusal (`unknown_params.py:138-202`)
For every route with a `bank_id` path param, after routing and before parameter extraction: `canonical = app.state.resolve_bank_alias(request, bank_id)`; if different, rewrite path param and set `scope["hindsight.resolved_alias"]=alias`. Errors: `AuthenticationError` → skip silently; any other exception → WARNING and keep id. Then, only for paths starting with `/v1/default/banks/{bank_id}`: `app.state.refuse_knowledge_bank(request, bank_id)`; `OperationValidationError` → `HTTPException(e.status_code, e.reason)` (status from the error; expected 400 per docstring); auth error / other exception → let through. Go: chi middleware on the `/v1/default/banks/{bank_id}` subrouter, rewriting `chi.RouteContext(r.Context()).URLParams` before handlers read it.

### 3.4 Routing semantics (Starlette) the Go router must reproduce
- **Order-sensitive first match** over the registration order of §2 (handler line order in http.py, knowledge router included at 4907 *before* all `@app` routes). Overlaps that matter: `/documents/{document_id:path}/chunks|/history|/reprocess` are registered before `/documents/{document_id:path}` (7477-7625), so `GET …/documents/a/b/chunks` hits *chunks* with `document_id="a/b"`; `{x:path}` compiles to `(?P<x>.*)` (greedy, may be empty? Starlette `path` convertor regex is `.*` — so `/documents//chunks` matches with empty id; unverified, test it). `/memories/list`, `/memories/recall`, `/memories/dry-run-extract` are registered before `/memories/{memory_id}` → literal wins by order; `/entities/graph` (6242) before `/entities/{entity_id}` (6291); `/pages/tree|export|search` before `/pages/{page_id}`; `/operations/{id}/delete` vs `/operations/{id}` distinct by segment count.
- Plain `{x}` params match `[^/]+` against the **percent-decoded** path (`scope["path"]`), so `%2F` inside a bank id cannot match. Go: match on `r.URL.Path` (decoded) — same behaviour; do not use `RawPath`.
- Go 1.22 `ServeMux` cannot express `{id...}` mid-path and chi param segments stop at `/` ⇒ **hand-written ordered regexp router** (~200 LOC) mirroring Starlette: per route `^…$` regex, method set; no match → 404 `{"detail":"Not Found"}`; path matched but method not → 405 `{"detail":"Method Not Allowed"}` + `Allow` header; `redirect_slashes`: if nothing matches and toggling the trailing `/` would match, 307 redirect to that URL (Starlette Router default).
- FastAPI built-ins also exposed: `GET /openapi.json`, `/docs`, `/docs/oauth2-redirect`, `/redoc` (not counted in 133). Go: serve the committed `openapi.json` byte-for-byte at `/openapi.json` (plus `root_path` → `servers` handling when `HINDSIGHT_API_BASE_PATH` set — unverified detail); `/docs`/`/redoc` optional.
- Body handling (FastAPI): JSON body parsed regardless of `Content-Type` unless it is a non-JSON type? (**unverified** — FastAPI ≥0.100 parses JSON when content-type is missing or `application/json`/`+json`; otherwise passes raw bytes and validation fails with 422 `model_attributes_type`). Empty body on a required-body route → 422 `{"type":"missing","loc":["body"],"msg":"Field required","input":null}`; malformed JSON → 422 `{"type":"json_invalid","loc":["body",<pos>],"msg":"JSON decode error","input":{},"ctx":{"error":"…"}}`.
- Validation precedence per request (FastAPI `get_request_handler`, from memory of FastAPI source — verify with tests): path match → raw body read + JSON parse (malformed JSON → 422 `json_invalid` immediately, before any dependency) → dependencies in signature order (`get_request_context`, `precheck_for`, `admit_for`, feature-flag deps like `_require_dry_run_enabled`) → query/path/body validation errors are **collected together** into one 422 (FastAPI solves all params then raises once) — note admission (`admit_for`) runs *before* body validation, so a 503 can preempt a 422. Then the handler, where engine auth (401) happens.

### 3.5 Metrics (`observability.py:93-170`)
Label `endpoint` = route template (`path_format`, converters stripped, e.g. `{document_id:path}` → `{document_id}`), `unmatched` when nothing matches, `unknown_route` for template-less; first FULL match else first PARTIAL (405). Status defaults to 500 if the app raised before `http.response.start`. Records into `metrics_collector.record_http_request(method, endpoint, status)` (see metrics reader). Go: chi `RoutePattern()` gives the same template (`/v1/default/banks/{bank_id}/documents/{document_id}`) — ensure the `:path` converter routes are mapped to a chi wildcard but labelled `{document_id}`.


## 4. Per-chunk notes on api/http.py

### 4.1 Lines 1–1500: helpers, error mapping, recall/retain models

**Null-dropping route class `ExcludeNoneRoute` (http.py:105-188) — wire-shape rule #1.**
Every route with a `response_model` gets `response_model_exclude_none=True` **unless** the model (recursively) (a) is an `OpenRowModel` subclass, or (b) has a field that is *required and nullable* (`X | None` without default). Such routes keep emitting `null`s. Explicit `response_model_exclude_none` on the decorator wins.
- `OpenRowModel` (http.py:105-120): `extra="allow"` (unknown keys from the store are passed through) and `additionalProperties` is stripped from the published schema. Used by entity-graph rows (899-935) and others (find list in later chunks).
- **Superseded by §4.4: the override at http.py:4702 means this class is not in effect on 1.3.0 routes; nulls are emitted.** The text below only applies if the phase-0 curl shows otherwise.
- Go consequence (only if exclude-none were active): the JSON encoder must be per-route switchable: "omit nil" vs "emit null". Recommended: generate Go structs with pointer fields + `omitempty`-like custom marshal driven by a per-route flag; simplest is a reflection-based `marshalExcludeNone(v)` that walks the struct and drops nil pointers/nil maps/nil slices (Pydantic `exclude_none` drops only `None`, **not** empty lists/dicts, and it recurses into nested models and lists of models but NOT into `dict[str, Any]` values). The keep-nulls decision must be computed per response model at build time (generate a table from the Python app: route → exclude_none bool; dump it with a 10-line script over `app.routes` → `route.response_model_exclude_none`). **Gate**: that table is a committed fixture and a Go test asserts equality.
- Note also Pydantic `exclude_none` applies to extras in `OpenRowModel` too, but those routes don't exclude.

**Error mapping `_internal_error(exc, where)` (http.py:302-340)** — used by ~72 route catch-alls:
| Condition (walks `__cause__`/`__context__` chain) | Status | detail |
|---|---|---|
| `OperationValidationError` (not chain-walked) | `exc.status_code` | `exc.reason` |
| `StoreWriteUnavailable` in chain | 503 + `Retry-After: <exc.retry_after>` | `str(exc)` |
| embedding-model mismatch in chain (`is_embedding_model_mismatch`) | 503 + `Retry-After: 30` | `str(exc)` |
| asyncpg `sqlstate` ∈ {`22021` (NUL), `22P05`} or `UnicodeEncodeError` "surrogates not allowed" | 400 | `Input contains text that cannot be stored: {cur}` |
| `ProviderContentPolicyError` in chain | 422 (WARN log) | `str(cur)` |
| anything else | 500 (ERROR log w/ traceback) | `str(exc)` |
`_expected_failure` (388) = same minus validator and 500. Go: one `mapError(err) *HTTPError` using `errors.As` over wrapped chain; pgx `*pgconn.PgError.Code`. Note `str(exc)` of a Python exception will differ from Go error strings — 500 bodies cannot be byte-equal; tests must compare status only for 5xx.

**Error body shape.** FastAPI `HTTPException` → `{"detail": <str|any>}` with optional headers. (Global exception handlers in `create_app` — see later chunk.)

**`tag_groups` as GET query param (258-282):** JSON-encoded list of `TagGroup`; blank → none; invalid → 400 `Invalid tag_groups: {pydantic errors list repr}` (Python repr of `e.errors(include_url=False)` — not byte-reproducible; compare status + prefix only). With non-empty `tags` → 400 `'tags' and 'tag_groups' are mutually exclusive. Use 'tag_groups' for compound filtering.`

**`_parse_iso_datetime(value, param)` (418-447):** trailing `Z` → `+00:00`; `datetime.fromisoformat` (Py ≥3.11 grammar: `YYYY-MM-DD`, `YYYYMMDD`, `T` or space sep, fractional secs, `±HH[:MM[:SS]]`, week dates `2024-W01-1`…); naive → UTC; error 400 `Invalid {param}: '{value}' is not an ISO-8601 datetime.` Go: need a `pyiso.Parse` that accepts exactly Python 3.11+'s `fromisoformat` grammar (fuzz against Python — ladder level 4). Which Python version runs prod is relevant (check `pyproject` requires-python; unverified).

**Status constants:** 499 for client closed (467); `_BANK_NOT_FOUND_RESPONSES = {404: …}` only documents 404 in OpenAPI.

**Disconnect helpers (478-569):** `run_cancellable_on_disconnect` (recall/reflect): attach token to `RequestContext.cancellation`, run as task; `OperationCancelledError` → 499 `detail=e.reason`. `run_task_cancellable_on_disconnect` (sync retain): race task vs token; on disconnect cancel task, await it, 499 `detail="client disconnected"`. Go: pass `r.Context()` down; on `ctx.Err()` respond 499 (nobody reads it; only metrics/logs care).

**Recall request (`RecallRequest`, 611-724)** — defaults the Go struct must reproduce:
`query` (required; validator: `tokenize_query(query)` must be non-empty → else 422 "Value error, query must contain at least one word character after normalization"), `types` null, `prefer_observations` null, `rerank` null, `budget` `"mid"` (enum low/mid/high), `max_tokens` 4096, `trace` false, `query_timestamp` null (str), `include` default `{entities:{max_tokens:500}, chunks:null, source_facts:null}` (`IncludeOptions`, 595-608: `entities` default present → entity inclusion ON by default; `chunks.max_tokens` default 8192; `source_facts.max_tokens` 4096, `max_tokens_per_observation` -1), `tags` null, `tags_match` `"any"` (any/all/any_strict/all_strict/exact), `tag_groups` null, `min_scores` null, `temporal_window` null. Model validator: `tags` and `tag_groups` both non-null → 422.
- Subtle: "explicitly null" vs "absent" matters for `include.entities` (null disables). Go structs need tri-state (absent / null / value) for such fields — use `json.RawMessage` or an `Optional[T]{Set, Null, V}` type. This is the main reason plain oapi-codegen structs are insufficient for request decoding (see §6).

**Recall response (`RecallResult` 727-775, `RecallResponse` 1030-1090):** `results[]{id,text,type,entities,context,occurred_start,occurred_end,mentioned_at,document_id,metadata(dict[str,str]),chunk_id,tags,source_fact_ids,scores,attachments}`, `trace` (free dict), `entities` map, `chunks` map (`ChunkData`), `source_facts` map, `source_facts_truncated`. All optional → exclude-none applies (absent keys instead of nulls) unless a nested model forces keep-nulls (check `RecallScores`, `ChunkData` in response_models — to verify via the generated table above).
- `chunk_attachments_of` returns None for empty → `attachments` key absent.
- `bank_attachment_url` = `/v1/default/banks/{urlquote(bank_id, safe='')}/attachments/{id}`.

**Retain request (`MemoryItem` 1297-1435, `RetainRequest` 1437-1486):**
- `content`: `str | list[block]` (text/image base64 blocks; attachments DEFERRED in port — keep accepting the plain string; decide whether to 400 on blocks: record as deviation).
- `timestamp`: `datetime|str|null`; before-validator: `None`/`""` → null; `"unset"` (case-insens.) → "unset"; otherwise `fromisoformat(v.replace("Z","+00:00"))` (**replaces every Z**, unlike `_parse_iso_datetime`); invalid → 422 `Invalid timestamp/event_date format: '<v>'. Expected ISO format …`; placeholder year (`is_placeholder_date`) → 422; non-str/non-datetime → 422.
- `tags` before-validator: a string → JSON-parse; if list use it, else `[v]`.
- `observation_scopes`: `"per_tag"|"combined"|"all_combinations"|"shared"|list[list[str]]|null`; `update_mode`: `"replace"|"append"|null`; `resolve_entities` default true; `context`, `metadata dict[str,str]`, `document_id`, `entities[]`, `strategy`.
- `RetainRequest`: `items` (required), `async` (alias of `async_`, default false), `document_tags` (deprecated), `operation_id` (validated as UUID and **normalised** to canonical lower-case hyphenated `str(uuid.UUID(v))` — Python accepts braces/urn/no-hyphen forms; Go `uuid.Parse` from google/uuid accepts the same 4 forms → `.String()` matches).
- Sync retain → admission lane `retain` + disconnect cancel; async → enqueue.

### 4.2 Lines 1500–3000: reflect, bank, config, graph/list row models

**RetainResponse (1568-1602):** `success`, `bank_id`, `items_count`, `async` (field `is_async`, alias+serialization_alias `async`, **required**), `operation_id?`, `operation_ids?` (mixed per-item strategies → several ops; `operation_id` = first), `usage?` (TokenUsage; sync only). FastAPI serialises by alias (`response_model_by_alias=True` default) → key is `async`.

**ReflectRequest (1652-1759)** extends `ReflectDefaultOptions` (engine/response_models.py — fields not re-listed here): `query` (req), `budget` default **`low`** (recall's default is `mid`), `context` (deprecated; appended to query), `max_tokens` 4096, `include` default `{facts:null, tool_calls:null}` (`{}` enables; `tool_calls.output` default true), `response_schema` (dict; validated by `engine/structured_output.validate_response_schema` → 422 on failure), `tags`, `tags_match` any, `tag_groups`, `apply_all_directives` false, `fact_types` (list of world/experience/observation; `[]` → 422 "fact_types must not be empty. Use null to include all fact types."), `exclude_mental_models` false, `exclude_mental_model_ids`. Validators: blank `query` and blank `context` → 422 "'query' must not be empty or whitespace-only."; tags+tag_groups → 422.
**Reflect response models (1761-1923):** `ReflectFact`, `ReflectDirective`, `ReflectMentalModel`, `ReflectToolCall` (`duration_ms` int with `format: int64`), `ReflectLLMCall`, `ReflectBasedOn`, `ReflectTrace`, `ReflectResponse` — shapes in openapi.json.

**Bank models:**
- `DispositionTraits` (1925-1932): skepticism/literalism/empathy int 1..5 (ge/le → 422).
- `BankListItem` (2075-2115): `bank_id, name?, disposition (required), mission?, created_at?, updated_at?, fact_count=0, last_document_at?, last_write_at?, display_alias?, matched_aliases=[]`.
- `CreateBankRequest` (2149-2302): all deprecated/optional; `get_config_updates()` precedence: `reflect_mission or mission or background` (**Python truthiness**: `""` falls through to the next; if all are `""` the result is `""`, which is still written since it is not None); per-trait `disposition_*` beats `disposition{}`; 12 passthrough config keys written only when not None.
- `BankConfigUpdate` (2304-2323): `updates: dict[str, Any]` — keys accept python field names OR env-var names (`HINDSIGHT_API_*`); only hierarchical fields allowed (validation in config resolver — see config reader).
- `BankConfigResponse` (2325-2362): `bank_id, config (resolved), overrides`; model validator **adds deprecated key `knowledge_page_default_trigger`** copying `page_default_trigger` into both `config` and `overrides` when present.

**Open row models (all `OpenRowModel` ⇒ route keeps nulls, extras pass through):** `MemoryGraphNodeData/Node/EdgeData/Edge/TableRow` (2364-2424; camelCase keys `linkType`, `entityName`, `lineStyle`; `entities` is a comma-joined string with literal `'None'` when empty; `context` `'N/A'` when absent in table rows), `MemoryUnitListItem` (2539-2572: defaults `text=""`, `context=""`, `date=""`, `entities=""`, `proof_count=1`, `tags=[]`, `metadata={}`, `state="valid"`, `source_memory_ids=[]`), `DocumentListItem` (2795-2816: `bank_id=""`, `created_at=""`, `updated_at=""`, `text_length=0`, `memory_unit_count=0`, `tags=[]`, `matched_fields=[]` of `id|original_text`). Because they are built from engine dicts with `extra="allow"`, **any extra key the engine dict carries is emitted** — the Go port must reproduce the engine's exact dict keys for these routes (the schema alone is not enough). Verify per route by diffing live responses (gate in §8).

**DocumentResponse (2887-2934):** `original_text: str | None` and `content_hash: str | None` are **required + nullable** ⇒ route keeps nulls (no exclude_none) — `original_text` is null when `HINDSIGHT_API_STORE_DOCUMENT_TEXT=false`. Also `nodes_by_fact_type`, `tags=[]`, `document_metadata`, `retain_params`, `observation_scopes (str | list[list[str]])`, `attachments`.

**UpdateDocumentRequest (2936-2973):** `tags` (full replace; `[]` clears) | `add_tags` + `remove_tags` (remove applied before add; `tags` cannot combine with add/remove — enforced in handler, see later), `observation_scopes` (same union as retain). **UpdateMemoryRequest (2981-…):** `text?`, `state? ('valid'|'invalidated')`, `reason?`; at least one of text/state.

**JSON key order caveat:** Pydantic emits model fields in declaration order; `dict[str, Any]` values (config, metadata, trace, retain_params) keep Python insertion order. Go `encoding/json` sorts map keys. ⇒ Equivalence tests must compare JSON **semantically** (parsed, key-order-insensitive), never bytes. Clients don't depend on order.

### 4.3 Lines 3000–4445: ops/docs/mental-model/page/webhook models, audit decorator

**More keep-nulls routes (required+nullable fields):** `OperationResponse.error_message: str|None` (required) ⇒ list-operations route keeps nulls; `WebhookResponse.bank_id: str|None` (required) and `WebhookDeliveryResponse.webhook_id: str|None` (required) ⇒ webhook routes keep nulls. (Full table: generate from Python app, §8 gate G2.)

**UpdateMemoryRequest validator (3052-3075):** fields `text, context, occurred_start, occurred_end, mentioned_at, fact_type, entities, state, reason`. Requires ≥1 non-null of text/context/dates/fact_type/entities/state **or** any of the three date fields explicitly present in the body (even `null` → "clear the date"; uses `model_fields_set`) — Go needs presence tracking. `state ∉ {valid, invalidated}` → 422; `fact_type ∉ {world, experience}` → 422. Messages: "Provide at least one field to update.", "state must be 'valid' or 'invalidated'.", "fact_type must be 'world' or 'experience'."

**Constraint ranges (→ 422 via Pydantic):** directive `priority` in `[DIRECTIVE_PRIORITY_MIN, DIRECTIVE_PRIORITY_MAX]` (engine/response_models.py; Postgres INT range per comment at response_models.py:33); page `max_tokens` 256..8192 (3612, 3634); mental model `max_tokens` default 2048, 256..8192 (3824, 3858); `CreateMentalModelRequest.id` validated by `check_mental_model_id` unless empty (3827-3831); consolidation preview `sample_limit` default 5, 0..50 (2512).

**Small response shapes:** `DeleteResponse{success, message?, deleted_count?}`, `ClearMemoryObservationsResponse{deleted_count}`, `RecoverConsolidationResponse{retried_count}`, `ConsolidationRequest{observation_scopes: list[list[str]]?}` → `ConsolidationResponse{operation_id, deduplicated=false}`, `AsyncOperationSubmitResponse`, `CancelOperationResponse`, `RetryOperationResponse`, `DeleteOperationResponse`, `OperationStatusResponse` (with `ChildOperationStatus`), `OperationProgress{stage, at, processed?, total?, detail?: dict[str,int]}`. `OperationResponse` also duplicates `id`→`operation_id` and `task_type`→`operation_type`.
**VersionResponse (4187-4222):** `{api_version, features: FeaturesInfo{observations, mcp, worker, bank_config_api, bank_llm_health, file_upload_api, document_export_api, document_import_api, knowledge_banks=false, audit_log, llm_trace, store_document_text}}`.
**Webhooks (4224-4339):** `CreateWebhookRequest{url, secret?, event_types=["consolidation.completed"], enabled?, http_config=WebhookHttpConfig()}`; `WebhookDeliveryResponse.from_async_operation_row` builds deliveries from **`async_operations` rows** (`task_payload` JSON: event_id, webhook_id, url, event_type; `result_metadata` JSON: attempts/last_error/last_response_status/…; `last_response_body` only when `expose_response_body`). See 07-queue-worker for the row format.

**Audit decorator `_make_audited_http` (4341-4420):** `@audited("action", request_param=…)` on mutating/LLM routes. If an `AuditLogger` exists: always emits a one-line "destructive op" log (`destructive_op`, not gated); if `action_allowed(action)` (env `HINDSIGHT_API_AUDIT_LOG_ACTIONS`, empty = all) and `should_log` (hierarchical `audit_log_enabled`, default **False**, config.py:2493) → writes an `AuditEntry{action, transport:"http", bank_id, started_at, ended_at, request: model_dump(mode="json"), response_json: model_dump_json()}` fire-and-forget into `audit_logs`. Prod has audit off by default (verify prod env) ⇒ low priority, but the table is in the schema, so for DB-dump equivalence either keep it off in all recorded scenarios or port it faithfully (request dump uses field names, not aliases: `async_` not `async` — Pydantic `model_dump` default `by_alias=False`).

**SIGTERM (4423-4442):** wraps uvicorn's handler so the embedded worker poller stops claiming immediately (`poller.begin_shutdown`) before HTTP drain. Go: on SIGTERM, first cancel the poller's claim loop ctx, then `server.Shutdown(5s)`, then wait for in-flight tasks (see 07-queue-worker).

### 4.4 Lines 4445–5000: `create_app`, middleware stack, auth, precheck, global handlers

**App construction (4645-4740):** `FastAPI(title="Hindsight HTTP API", version=__version__, root_path=config.base_path)` (`HINDSIGHT_API_BASE_PATH`, default `""`; Go: strip prefix / prefix all routes). Route class `ExcludeNoneRoute` then **overwritten** by `UnknownParamsRoute` at 4702 — hmm: `app.router.route_class = UnknownParamsRoute` replaces `ExcludeNoneRoute` (UnknownParamsRoute subclasses `APIRoute`, not `ExcludeNoneRoute`). ⇒ **finding: `ExcludeNoneRoute` is dead in the real app.** FastAPI picks `router.route_class` at decorator time (`_register_routes` runs at 4709, after the override at 4702), so every route is an `UnknownParamsRoute` with `response_model_exclude_none=False`. `grep -rn "ExcludeNoneRoute\|response_model_exclude_none\|route_class"` over `hindsight_api/` and `tests/`: the only explicit `response_model_exclude_none=True` are three knowledge-bank routes (`knowledge/routes.py:654,669,688`), and the tests (`tests/test_response_exclude_none.py`, `tests/test_list_row_models.py:235`) build `ExcludeNoneRoute` on a bare `FastAPI()`, never via `create_app` — so nothing catches the override. **Conclusion (high confidence from reading the code; confirm with one curl against Python 1.3.0 in phase 0, e.g. `POST /memories/recall` and look for `"trace": null`): every 1.3.0 memory-bank route emits all model fields, `None` as `null`.** Go: plain structs, no `omitempty` on nullable fields, pointer = null. That is simpler than the exclude-none table; keep the phase-0 curl as gate G2.
- No CORS middleware anywhere (`grep CORS api/http.py` → none). No `RequestValidationError` handler ⇒ **422 bodies are FastAPI defaults**: `{"detail":[{"type","loc","msg","input","ctx"?,"url"?}]}` (Pydantic v2 shape; OpenAPI `ValidationError` patched to include `input`, `ctx`, `url`, 4683-4694). Go must emit the same shape; `msg`/`type` strings follow Pydantic v2 (`"Field required"`/`missing`, `"Input should be a valid integer…"`/`int_parsing`, `"Value error, <msg>"`/`value_error`, `less_than_equal`…). Byte-exact parity is costly; recommend: same status + same `loc` + same `type` for the 10–15 common error types, `msg` best-effort; record as deviation.

**Middleware order** (Starlette: last added = outermost): [OTel ASGI instrumentation if `otel_traces_enabled && otel_exporter_otlp_endpoint`] → `HttpObservabilityMiddleware` (metrics, `x-ignored-params`) → `ClientDisconnectCancellationMiddleware` → `OffloadingGZipMiddleware(minimum_size=gzip_min_size)` (only if `HINDSIGHT_API_GZIP_MIN_SIZE >= 0`, default **1024**; config.py:2010) → ExceptionMiddleware → router. GZip default compresslevel = Starlette's 9.

**HTTP extension (4711-4726):** `HINDSIGHT_API_HTTP_EXTENSION` router mounted at `/ext` + optional root router. Out of scope (brief: extensions = API-key auth only).

**Auth (`get_request_context`, 4839-4872):** `Authorization: Bearer <key>` (case-insensitive prefix, `[7:].strip()`) or raw `<key>`.strip(); builds `RequestContext(api_key, extra_headers)` memoised on `request.state`. HTTP layer does **not** authenticate itself: the engine calls the tenant extension (`_authenticate_tenant`) on each operation; built-ins (`extensions/builtin/tenant.py`): `DefaultTenantExtension` (no auth, schema = `HINDSIGHT_API_DATABASE_SCHEMA`, default `public`) and `ApiKeyTenantExtension` (`HINDSIGHT_API_TENANT_EXTENSION=hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension`, `HINDSIGHT_API_TENANT_API_KEY`, optional `…_TENANT_MCP_AUTH_DISABLED`): `api_key != expected` → `AuthenticationError("Invalid API key")`.
- Global handler (4977-4982): `AuthenticationError` → **401** `{"detail": "Authentication failed: Invalid API key"}` (str(exc) prefixes "Authentication failed: "). `exc.headers` (e.g. `WWW-Authenticate`) are **not** forwarded. No `WWW-Authenticate` header.
- Consequence: routes that never reach the engine (`/health*`, `/version`, `/metrics`, `/v1/bank-template-schema`, `/v1/version`) are unauthenticated. Go: an auth middleware on `/v1/*` would change which error wins (e.g. 401 before 422/404); to be faithful, authenticate lazily at the first engine call, or in a middleware but only *after* body validation… Simplest faithful approach: `engine.Authenticate(ctx, rc)` called at the start of each service method, exactly as Python does. Precedence observed in Python: unknown route 404 / 405 → body 422 (FastAPI validates body before the handler) → 401 (engine) → 404 bank.
- Prod (brief): Hermes in `local_external` mode on 127.0.0.1 — check whether prod sets a tenant API key (unverified; read prod env during phase 0).

**Global `StoreWriteUnavailable` handler (4987-4993):** 503, `Retry-After: exc.retry_after or 30`.

**`precheck_for(operation)` (4909-4974):** dependency on billable POST routes; no-op unless an `OPERATION_VALIDATOR` extension is configured (port: no-op; keep the hook as an interface). If present: authenticate tenant, parse `Content-Length`, call `validator.precheck` → reject with `result.status_code` / `result.reason or "Operation not allowed"`.

**Bank alias resolver / knowledge-bank refusal** wired via `app.state` (4874-4903) → engine `resolve_bank_alias`, `refuse_knowledge_bank` (see engine notes). Knowledge router included unconditionally (4905-4907); deferred in the port ⇒ Go must return **404** for `/v1/default/knowledge-banks/*` (FastAPI 404 body `{"detail":"Not Found"}`) — record as deviation (Python returns real data / feature-flag errors).

**Lifespan (4482-4638):** metrics init (OTel Prometheus reader), tracing init, `memory.initialize()` (migrations if enabled), DB pool metrics, loop watchdog, **embedded WorkerPoller** when `config.worker_enabled` (worker_id = `HINDSIGHT_API_WORKER_ID` or hostname; schema None when default), tenant-extension `on_startup`. Shutdown: poller `shutdown_graceful(worker_shutdown_drain_seconds)`, extension hooks, `memory.close()`, tracing flush.

### 4.5 Lines 5000–7480: monitoring, memory core, recall/reflect, banks list/stats, entities, mental models, pages, directives, documents list

**Canonical handler skeleton** (repeated ~100×; Go: one `wrap(handler)` + per-route error table):
```
try: data = await engine.X(...); return Model(**data)
except ValueError → 400 str(e)              # most routes; refresh_mental_model maps ValueError → 404 (6617-6618)
except OperationValidationError → e.status_code, e.reason   # engine's 404 "Bank 'x' not found" etc.
except (AuthenticationError, HTTPException) → re-raise      # 401 via global handler
except LLMNotAvailableError → 400                           # reflect, mental-model refresh/dry-run
except Exception → _internal_error(e, where)                # 503/400/422/500 table in §4.1
```
Engine-side "not found" is `OperationValidationError(msg, status_code=404)` (engine/memory_engine.py:15374, 15401, 23414 …, message `Bank '<id>' not found`; `Document '<id>' not found`; `Memory '<id>' not found`; `Page node '<id>' not found`). Route-side `None` results become 404 with route-specific text (`Mental model '<id>' not found`, `Directive '<id>' not found`, `Page '<id>' not found`, `Entity <id> not found` (no quotes, 6325), `Mental model <id> not found` (no quotes, dry-run 6661)). The Go engine should return typed errors (`ErrValidation{Status, Reason}`, `ErrValue{Msg}`, `ErrLLMNotAvailable`, …) and each handler keeps Python's mapping; generate a per-route mapping table from this file as a test fixture.
Status-code census of literal `status_code=` in http.py: 400×62, 404×56, 409×3, 410×5, 422×7, 503×4, 504×2 (`grep -n "status_code=…" | sort | uniq -c`).

**Health:** `/health` and `/health/ready` return `memory.health_check()` dict verbatim (shape owned by engine; check the engine reader's note) with 200/503. `/health/live` → `liveness.liveness_response()` (no DB). `/metrics` → Prometheus exposition; byte-equality impossible (different metric names/libs) — keep metric *names* only if anything scrapes them (prod: nothing known; unverified).

**`/version`:** `api_version = hindsight_api.__version__` ("1.3.0"; Go must report the Python version it emulates, since Hermes gates features on it — `hermes/__init__.py:261-365` compares `packaging.version`), `features` from raw config.

**Graph GET (5126-5185):** query `type?`, `limit` (ge=0, default 1000, trimmed to 5000), `q?`, `tags` (repeated), `tags_match` default **`all_strict`** (differs from list's `any`), `document_id?`, `chunk_id?`. Returns engine dict via `orjson.dumps` — no model validation, so the engine's exact dict (keys, nulls, number formatting) is the contract. orjson float formatting = shortest repr (same as Go `strconv.FormatFloat(f,'g',-1,64)`? orjson uses ryu shortest; Go `encoding/json` uses shortest too but switches to exponent for <1e-6 or ≥1e21 — orjson prints e.g. `1e-7` as `1e-7`; Go prints `1e-07`). Semantic JSON compare avoids this.

**Memories list (5187-5285):** query `type, q, consolidation_state (failed|pending|done), state, document_id, entity_id, tags[], tags_match (any), time_field (MemoryTimeField enum), start_date, end_date (via _parse_iso_datetime → 400), limit (ge=0, default 100, trim 1000), offset (ge=0)`. `ValueError` → 400. Then `_attach_to_memories` (attachments; deferred → no-op returning no `attachments` key).

**Recall handler (5546-5790)** — exact mapping into engine call:
- `fact_types = request.types if request.types else VALID_RECALL_FACT_TYPES` (empty list ⇒ all).
- `query_timestamp`: `fromisoformat(ts.replace("Z","+00:00"))`; error → **400** `Invalid query_timestamp format. Expected ISO format (e.g., '2023-05-30T23:40:00'): <python ValueError text>` (tail not reproducible; compare prefix). Naive timestamps stay naive here (unlike `_parse_iso_datetime`) — the engine decides.
- include flags: `include_entities = include.entities is not None` (default ON, `max_entity_tokens` default 500), chunks (8192), source_facts (4096, per-obs -1).
- `prune/dedup` from `rerank`; `tags, tags_match, tag_groups, min_scores, temporal_window` passed through.
- Response assembly: `RecallResult` per fact (fields listed in §4.1); `chunks` only if engine returned any (`ChunkData{id,text,chunk_index,truncated,attachments}`), `entities` map name → `EntityStateResponse{entity_id, canonical_name, observations[{text, mentioned_at}]}`, `source_facts` map, `source_facts_truncated`.
- Errors: `TimeoutError` → **504** "Request timed out while searching memories. Try a shorter or more specific query."; other → `_expected_failure` else 500 `str(e)`.
- `RecallResult.metadata` is `dict[str,str]`: a non-string metadata value from the engine would fail model validation → 500. Keep the same type in Go.

**Reflect handler (5793-5978):** `query = request.query` + `context` appended (deprecated); `include.facts` → `based_on` grouped by type incl. `directives` and `mental-models` keys; `include.tool_calls` → tool trace (`output` nulled when `output=false`). Errors: `LLMNotAvailableError` 400, `ReflectNoAnswerError` / `ReflectToolCallError` 500, `ReflectToolExecutionError` → expected-failure or 500, `TimeoutError` 504.

**Banks list (5980-6010):** query `q?` (case-insensitive substring on id/name/aliases), `limit` (default ?, trim 1000), `offset`; `BankListResponse(**engine_dict)`.
**Stats (6012-6070):** query `refresh: bool`; builds `links_breakdown` defaulting missing fact types. **LLM health (6072-6105):** 404 unless `enable_bank_llm_health`.

**Entities (6142-6370):** list (`limit` trim 1000, `offset`, `tags[]`, `tags_match` any, `tag_groups` JSON string), observation tree (returns pre-encoded JSON `Response`, model `ObservationTreeFolder`), entity graph (`min_count` default 1), get entity (`None` → 404 `Entity {id} not found`), regenerate → 410.

**Mental models (6373-6790):** list query `tags` (alias of `tags_filter`), `tags_match ∈ {any, all, exact}` (narrower than `TagsMatch`), `detail ∈ {metadata, content, full}` (list default — check 6386; GET default **`full`**), `limit`, `offset`, `exclude_pages` (+ deprecated `exclude_knowledge_pages`). GET by id resolves attachments of `reflect_response.based_on`. Create → `{mental_model_id, operation_id}`; refresh → `AsyncOperationSubmitResponse{operation_id, status:"queued"}`.

**Pages (6795-7200):** create page duplicate name → **409** `A page named '<name>' already exists in this folder`; search `q` required `min_length=1`, `limit` ge=1 trimmed to 50; export → `PageBundleResponse{files[{path, content}]}` built from `engine/page_markdown.py` (`INDEX_FILENAME`, `render_index`) — byte-exact markdown required (port page_markdown verbatim). Tag filter dependency `_page_tag_filter` (3746) declares query params inside a `Depends()` — the unknown-params code walks sub-dependants for this reason.

**Directives (7203-7392):** list `tags` alias, `tags_match ∈ {any, all, exact}`, `active_only` default true, `limit` ge=1 trim 1000.

**Documents list (7394-7476):** `q`, `tags[]`, `tags_match`, `time_field (DocumentTimeField)`, `start_date`/`end_date` (→ `_parse_iso_datetime`), `limit` ge=0 trim 1000, `offset`.

**Query-param conventions (FastAPI):** `list[str]` params are repeated keys (`?tags=a&tags=b`); bools accept `true/false/1/0/yes/no/on/off` (case-insensitive) else 422 `bool_parsing`; ints reject floats (`int_parsing`); enum mismatch → 422 `literal_error`/`enum`. Go needs a small FastAPI-compatible query binder (≈300 LOC) — oapi-codegen's binder differs (e.g. bool parsing via `strconv.ParseBool` accepts `t/T/TRUE` and rejects `yes/on`).

### 4.6 Lines 7477–9000: documents/chunks, tags, operations, profile stubs, aliases, bank CRUD, templates, transfer

- Defaults to remember: mental-model **list** `detail` default `metadata` (6386), **GET by id** default `full`; banks list `limit` default (trim 1000).
- **Document routes** use `{document_id:path}` (ids may contain `/`): chunks (`limit` ge=1 trim 1000, `offset`), history (`limit` ge=1 trim 1000, `offset` "in operations"), reprocess (→ `ReprocessDocumentResponse`), GET (404 "Document not found"), PATCH, DELETE (→ `DeleteDocumentResponse`). PATCH with no field → **422 with a string detail** `"At least one field (tags, add_tags, remove_tags, observation_scopes) must be provided"` (7813-7816), *not* the Pydantic list shape. Chunk GET `/v1/default/chunks/{chunk_id:path}` (no bank in path! bank resolution inside engine) → 404 "Chunk not found".
- **Tags list (7662-7731):** `q?`, `source ∈ {memories, mental_models}` (default memories), `limit` ge=0 trim 1000, `offset`.
- **Operations (7880-8068):** list query `status?`, `type?`, `limit` ge=1 **trim 100**, `offset`, `exclude_parents=false`; `OperationsListResponse{…, operations:[OperationResponse]}`. GET/cancel/retry/delete validate `uuid.UUID(operation_id)` → **400** `Invalid operation_id format: <id>`; cancel/retry/delete map engine `ValueError` → **404** `str(e)`. GET supports `include_payload=false`.
- **Profile/background (8088-8146):** always **410** (no engine call ⇒ no auth, but body still validated first on PUT/POST ⇒ invalid JSON gives 422 before 410). `_PROFILE_RETIRED_DETAIL` constant text must be copied verbatim.
- **Aliases (8153-8268):** list/create (201)/set-primary/delete all answer the full `BankAliasesResponse{bank_id, aliases[{alias, primary}]}`; missing alias → 404 `Bank '<bank>' has no alias '<alias>'`.
- **PUT bank (8270-8313):** `config_updates = get_config_updates()` (§4.2) or None → `engine.update_bank(bank_id, name, config_updates)` (creates if missing) → `BankProfileResponse{bank_id, name, disposition, mission: mission or "", background: mission}`. PATCH bank (8315-8358) similar. DELETE bank → `DeleteResponse`.
- **Bank template import (8393-8478):** query `dry_run=false`; Pydantic `ValidationError` → 400 `Template schema validation failed: <'; '-joined errors>`; semantic → 400 `Template validation failed: …`; `BankConfigPersistenceConflictError` → **409** `Bank '<id>' changed or was deleted during template import; retry the import.` Export (8480-8571): 404 if bank missing; mental models exported with `detail="config"`.
- **Transfer (8577-9016, scope L):** feature flags → 404 with fixed texts (`ENABLE_DOCUMENT_EXPORT_API`, `ENABLE_DOCUMENT_IMPORT_API`, clone needs both); multipart `file: UploadFile` for imports; query enums validated by hand (400 `Invalid on_conflict '<x>' (expected skip|replace|new-id)`, `Invalid mode '<x>' (expected restore|merge)`, …); all answer **202** `{operation_id}`.

### 4.7 Lines 9000–10483: attachments, downloads, observations, config, consolidate, webhooks, retain, files, clear, audit, llm-requests

- **Download (9072-9131, L):** only when `enable_document_export_api`; key must be `tenants/{schema}/banks/{bank}/…` (len>4) or `banks/{bank}/…` (len>2), no `..` segment, else 404 "File not found"; streams `application/zip` with `Content-Disposition: attachment; filename="<bank>-documents.zip"; filename*=UTF-8''<pct>` (`api/content_disposition.py`: fallback replaces `[^A-Za-z0-9._-]` with `_`; `quote(name, safe='')`) and `Content-Length` when known. Only streaming route in the API besides MCP; no SSE anywhere (`grep StreamingResponse` → one use at 9121).
- **Bank attachment (9018-9070, D):** raw bytes `Response` with headers (content-type/disposition).
- **Observations:** DELETE `/observations` → `DeleteResponse`; GET `/observations/scopes` (`limit` ge=0 trim 1000, `offset`); POST `/consolidation-strategies/preview` (body `ConsolidationStrategiesPreviewRequest`); POST `/consolidation/recover` → `{retried_count}`; DELETE `/memories/{id}/observations` → `{deleted_count}` (ValueError → 400).
- **Config (9301-9392):** GET always allowed → `BankConfigResponse(bank_id, config=state.config, overrides=state.overrides)`; PATCH/DELETE → 404 `Bank configuration API is disabled. Set HINDSIGHT_API_ENABLE_BANK_CONFIG_API=true to re-enable.` when `enable_bank_config_api=false` (default true per reference/CLAUDE.md). PATCH `ValueError` → 400 (invalid/static keys).
- **Consolidate (9394-9427):** body **optional** (`ConsolidationRequest | None = None` → empty body allowed) → `engine.submit_async_consolidation(caller_requested=True)` → `{operation_id, deduplicated}`.
- **Webhooks (9429-9748):** `_validate_webhook_destination` (SSRF syntactic check, `webhooks/url_guard.validate_url_syntax` with `webhook_allowed_hosts` allowlist) → 400 `str(WebhookURLError)`; `_parse_webhook_id` → **422** `"Invalid webhook ID"` (string detail); create 201; list `limit` ge=0 trim 1000; PATCH with no fields → 422 "No fields provided to update"; missing → 404 "Webhook not found"; deliveries `limit` ge=1 trim 200, `cursor` = created_at of last item.
- **Retain (9749-10054)** — the Hermes write path:
  1. Attachment pre-pass (items with `document_id` whose string content *looks like* it has placeholders → load existing attachment ids) — deferred feature; for plain text `contains_placeholder_like` must still be ported (it decides whether a placeholder-looking string is rejected by `canonicalize_item_content` → 400). Port `attachment_content.validate_and_canonicalize_content` for the **string** case at least (string passes through untouched per its docstring; verify placeholder rejection rules).
  2. `item_document_ids[i] = item.document_id or ("retain_" + uuid4() if canonical.attachments else None)`.
  3. **Strategy grouping:** `strategy_groups` = ordered dict keyed by `item.strategy` (None is a key), insertion order of first appearance. Each item → `content_dict` built **only with truthy fields**, key order: `content`, `attachment_filenames?`, `event_date` (None when timestamp=="unset"; datetime when set; key absent when null), `context?` (truthy), `metadata?` (truthy), `document_id?`, `entities?` = `[{"text", "type": type or "CONCEPT"}]` + `resolve_entities`, `tags?` (truthy), `observation_scopes?` (not None), `update_mode?` (not None), `strategy?` (truthy). This dict is what lands in `async_operations.task_payload` for async retains → **must be byte-equivalent for DB-dump diffs** (JSON key order inside JSONB is normalised by Postgres jsonb, so order doesn't matter there; values and presence do).
  4. `async=true`: `operation_id` with >1 strategy group → 400 `operation_id requires all retain items to resolve to a single strategy`; one `submit_async_retain(bank, contents, document_tags, strategy, operation_id, ingress_attachments)` per group; response `{success:true, bank_id, items_count: Σ result.items_count, async:true, operation_id: ids[0] or null, operation_ids: ids if >1 else null}` (`usage` null).
  5. `async=false`: if `retain_batch_enabled` (default False, config.py:2110) → 400 (long fixed text 9937-9940). Else per group `retain_batch_async(..., return_usage=True, outbox_callback_factory=…)` inside `run_task_cancellable_on_disconnect`; `items_count = Σ len(contents)`; `usage` = summed `TokenUsage`.
  6. Errors: `RetainOperationConflictError` → **409** str(e) (operation_id reuse); `VisionNotSupportedError` → 422; `EmbeddingsUnavailableError` → **503 + Retry-After: 60**; `ValueError` → 400; `MemoryDefenseAllBlockedError` → **422 with dict detail** `{"violations":[…]}`; else expected-failure / 500.
- **Files retain (10056-10223, D):** multipart `files[]` + `request` (JSON string form field); flag `ENABLE_FILE_UPLOAD_API`; batch count/size limits; parser allowlist. Deferred.
- **Clear memories (10225-10262):** DELETE `/memories?type=` → `engine.delete_bank(bank, fact_type=type, delete_bank_profile=False)` → `DeleteResponse{success:true, message:"Cleared {n} memory unit(s){ of type 'x'} from bank '<bank>'", deleted_count:n}` where n=`memory_units_deleted`.
- **Audit logs / LLM requests (10271-10483):** list filters (`action`, `transport`, dates via `_parse_iso_datetime`, `limit` ge=1 trim 500, `offset`); stats `period ∈ 1d|7d|30d` default 7d; llm-requests filters (`status`, `operation`, `scope`, `call_type: LLMCallType`, `provider`, `trace_id`, `document_id`, `memory_id`, `group: bool`, dates, `limit` trim 500); stats `split_by: LLMStatsSplit`. Engine returns typed models; `None` → 404 `Bank '<id>' not found`. LLM trace is **enabled by default** (config.py:2503) ⇒ `llm_requests` rows are written on every LLM call — relevant for DB-dump equivalence (see 08-providers-llm).

## 5. Hermes plugin & SDK usage

**Version caveat:** `reference/hindsight-integrations/hermes` is plugin **2.0.0** (`plugin.yaml`, `pyproject.toml:3`); prod runs **1.2.4** (brief). The route set below comes from 2.0.0, so treat it as an upper bound; confirm the 1.2.4 set from prod (enable uvicorn `--access-log` on familyclaw for a day in phase 0, or read the installed plugin's sources). Hermes talks to the server through `hindsight_client.Hindsight` (generated Python SDK, aiohttp) plus one raw `urllib` probe.

| Hermes call (`hermes/__init__.py`) | SDK method (`hindsight-clients/python/hindsight_client/hindsight_client.py`) | HTTP route |
|---|---|---|
| version probe 298-330 (urllib, tries in order) | — | `GET /v1/version` → `/version` → `/api/version` |
| `client.arecall` 2156-2158 (primary + extra banks) | `arecall` 1395 → `recall_memories` | `POST /v1/default/banks/{bank}/memories/recall` |
| `client.areflect` 2200 | `areflect` 1541 → `reflect` | `POST /v1/default/banks/{bank}/reflect` |
| `client.aretain_batch` 2393 (`items=[item]`, `document_id`, `retain_async`, `operation_id` only when async) | `aretain_batch` 1246 → `retain_memories` | `POST /v1/default/banks/{bank}/memories` |
| `client.operations.get_operation_status` 1454, 1498 | generated `OperationsApi` | `GET /v1/default/banks/{bank}/operations/{op}` |
| `client.operations.retry_operation` 1478 | generated | `POST /v1/default/banks/{bank}/operations/{op}/retry` |
| `client.aget_mental_model(detail="content")` 2084 | `aget_mental_model` 1800 → `get_mental_model` | `GET /v1/default/banks/{bank}/mental-models/{id}?detail=content` |
| `hindsight_search_pages` tool 2681 (`asearch_pages`, fallback `asearch_knowledge_base`) | `asearch_pages` 2210 | `GET …/pages/search` (old servers: `…/knowledge-base/search`) |
| `hindsight_read_page` (`aget_page`, fallback `aget_knowledge_page`) | `aget_page` 2177 | `GET …/pages/{page_id}` |
| `hindsight_list_pages` 2709 (`aget_page_tree(bank_id)` only) | `aget_page_tree` 2032 | `GET …/pages/tree` |

Request shapes Hermes sends (2120-2200): recall `{query, budget, max_tokens (split across banks), tags | tag_groups (incl. {"not": {"tags": [...], "match": "any_strict"}}), tags_match, types (prod: observation,world), min_scores}`; reflect `{query, budget, tags?, tags_match?}`; retain `{items:[{content, …}], async, document_id?, operation_id?}`.

**Absent vs `null` matters for Hermes.** The SDK's `IncludeOptions.to_dict()` (`hindsight_client_api/models/include_options.py`) emits `null` for nullable fields that were *set*. So `arecall(include_entities=False)` (the default) sends `"include": {"entities": null, "chunks": null, "source_facts": null}`, which turns entity inclusion off. An absent `include` turns it on with 500 tokens. The Go decoder must tell absent from `null` for `include.*` (and for the `UpdateMemoryRequest` date fields).

SDK test suites usable as gates (ladder level 2): `reference/hindsight-clients/{python/tests, typescript, go/integration_test.go, rust}` against `HINDSIGHT_API_URL`. Upstream generates the Python/Go/Rust clients with **openapi-generator** (Docker, pinned; `scripts/generate-clients.sh:118-130, 626-629`) and TS with `@hey-api/openapi-ts`, then patches generator bugs with sed (`generate-clients.sh:655-719`).

## 6. oapi-codegen feasibility

**Spec facts** (`reference/hindsight-docs/static/openapi.json`, analysed with a 60-line script):
- `openapi: 3.1.0`.
- 737 `anyOf`, of which **723 are `anyOf:[X, {"type":"null"}]`** (3.1-style nullable). There are no `type: [..]` arrays, no `$defs` and no `nullable`.
- 7 `const`: the block `type` tags, `LivenessResponse.status="alive"`, `operation_type`, `mode="full"`.
- 1 `discriminator` + 1 `oneOf`, both for the retain `Content` blocks (text | image | file).
- 2 `not`, used as a *property name* in `TagGroupNot-*`, not as the keyword.
- Recursive unions `TagGroupLeaf | TagGroupAnd | TagGroupOr | TagGroupNot`, each split into `-Input`/`-Output` twins by Pydantic.
- 5 nullable two-way unions: `observation_scopes` (str-enum | list[list[str]]), `MemoryItem.timestamp` (date-time | string), `DocumentResponse.observation_scopes`, `BankTemplateConfig.default_observation_scopes`.
- Formats: date-time 21, binary 6, int64 4.
- Media types: 34 JSON request bodies, 4 multipart; responses are 255 JSON + 1 `application/zip` + 1 `application/octet-stream`.
- Every operation declares an `authorization` **header parameter** (126 header params), and there are **no `securitySchemes`**.

**Experiment** (done in a /tmp scratch dir, nothing committed):
- `go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -generate types -package api openapi.json` on the **unmodified 3.1 spec** exits 0 and writes 9,695 lines with 520 types. The output **compiles** (`go build` OK). v2.9.0 requires Go ≥ 1.26; the toolchain switched to go1.26.11 automatically.
- Nullable `anyOf[X,null]` becomes `*X` with `json:"x"` (no omitempty). That matches Python's emit-nulls behaviour for responses.
- With `output-options: nullable-type: true`, the same spec yields 518 `nullable.Nullable[T]` fields (`json:",omitempty"`). That gives three states: absent, null, value. This variant also compiles.
- Unions (`TagGroups_Item`, `Content`, `ObservationScopes`, `Timestamp`) become `struct{ union json.RawMessage }` with `As*/From*` helpers.

**Verdict:** use oapi-codegen v2.9.0 **for types only** (`generate: models: true`) and run it twice:
- (a) an `apiresp` package in pointer style, so responses emit nulls (matches §4.4).
- (b) an `apireq` package with `nullable-type: true`, so requests keep absent and `null` apart.

Do **not** use its server or strict-server generators. The spec's paths have the `:path` converters stripped (`/documents/{document_id}/chunks`), so a generated router would mis-route ids that contain `/`. FastAPI-specific behaviour needs hand-written code anyway: the 422 shape, lax coercion, the unknown-param header, the alias rewrite and the admission ordering.

Gaps to hand-write:
1. Pydantic **lax-mode coercions** on input that encoding/json rejects: numeric strings → int (`"5"`), `"true"`/`1` → bool, `MemoryItem.tags` sent as a JSON string (custom before-validator), and `datetime | str` timestamps.
2. **Field validators** (§4.1-4.3), about 40 rules: query tokenization, tags/tag_groups exclusivity, non-empty fact_types, operation_id UUID normalisation, blank reflect query, the UpdateMemoryRequest rules, ge/le ranges.
3. The **422 error document** builder in Pydantic v2 format.
4. **Default filling.** The generated types carry no Pydantic defaults (`budget=mid`, `max_tokens=4096`, `include={entities:{max_tokens:500}}`). Write `ApplyDefaults()` per request type, or generate a table from the spec's `default` keys.

Unverified: whether kin-openapi (used by oapi-codegen) *validates* 3.1-only keywords. We only generate, never validate. For response-conformance testing use **schemathesis**, which supports 3.1, instead of kin-openapi's validator.

## 7. Go package layout + LOC

Module `github.com/nkopylov/hindsight-go-port`. Engine package names come from the other notes (`internal/engine/...`, queue, llm). The HTTP layer only calls an `Engine` interface.

| Package | Responsibility | Python sources | Est. Go LOC |
|---|---|---|---|
| `cmd/hindsight-api` | CLI flags (§1.1), pre-bind probe, signals (SIGTERM → stop poller claims → `Shutdown(5s)`), wiring | main.py, server.py, api/__init__.py | 300 |
| `internal/httpapi/router` | ordered Starlette-compatible regexp router, 404/405/307, `:path` params, base_path | Starlette semantics, http.py decorators | 250 |
| `internal/httpapi/middleware` | observability (route-template label, `x-ignored-params` header sanitising), gzip (min 1024), disconnect → ctx, request-context/auth-header parsing, passthrough headers | observability.py, gzip_offload.py, disconnect.py, passthrough_headers.py, http.py:4839-4872 | 450 |
| `internal/httpapi/admission` | 4 lanes, semaphore + bounded wait, 503 Retry-After / 499, per-core formula with banker's rounding | admission.py, config.py:3535-3564 | 200 |
| `internal/httpapi/binding` | FastAPI-compatible query binder (repeated keys, lax bool/int, enums, ge/le, trim-to-cap), JSON body decode with presence tracking + Pydantic lax coercions, per-route known-param sets for unknown-param detection, 422 builder (Pydantic v2 `type/loc/msg/input/ctx/url`) | unknown_params.py, pagination.py, FastAPI/Pydantic behaviour | 900 |
| `internal/httpapi/apireq`, `apiresp` | oapi-codegen models (2 runs, §6) + hand-written `Validate()`/`ApplyDefaults()` (~40 validators) | http.py models 572-4340, engine/response_models.py | ~9,500 generated + 800 hand |
| `internal/httpapi/errmap` | typed engine errors → status/detail (§4.1 table, chain walk via `errors.As`, pgconn SQLSTATE 22021/22P05, 503 Retry-After), per-route overrides (ValueError → 400 or 404) | http.py:302-415 | 250 |
| `internal/httpapi/handlers` | 102 handlers in files by group: monitoring, memory (recall/reflect/retain/list/graph), banks, entities, mentalmodels, pages (+aliases), directives, documents, operations, observations, config, webhooks, audit, llmtrace, transfer stubs, 410s | http.py:5001-10483 | 4,500 |
| `internal/httpapi/audit` | `@audited` wrapper → AuditEntry (request dumped by field name, response JSON), destructive-op log line | http.py:4341-4420, engine/audit.py | 200 |
| `internal/pyiso` | exact Python 3.11+ `datetime.fromisoformat` grammar + the three `Z` handlings (`_parse_iso_datetime` trailing-Z only; retain/recall `replace("Z", …)` every Z) | http.py:418-447, 1413-1435, 5577 | 250 |
| `internal/httpapi/contentdisp` | RFC 6266 header | content_disposition.py | 20 |
| tests | router table, binder/422 goldens, errmap, admission, pyiso fuzz vs Python | — | 3,000 |

Total HTTP layer ≈ **8,100 hand-written + ~9,500 generated + 3,000 test lines**. Knowledge-bank and file/attachment handlers are excluded (deferred).

Request flow in Go:
1. `net/http` → observability middleware (start timer, route label) → gzip middleware → router (regex match, params).
2. Per-route pipeline: for `/v1/default/banks/{bank_id}*`, bank-alias rewrite and knowledge-bank refusal → unknown-param scan (stashed) → feature-flag checks → precheck hook (no-op) → admission lane.
3. Bind and validate, collecting all 422 errors.
4. Handler → engine, which authenticates the tenant lazily; ctx carries cancellation.
5. errmap → JSON encode (`apiresp` structs, nulls kept) → observability middleware adds `x-ignored-params` and records metrics.

## 8. Equivalence tests / gates

- **G1 Contract:** Go serves the committed `openapi.json` byte-identical at `/openapi.json`. A CI test asserts that every (method, path) in the spec is routed to a Go handler or to an explicit deferred-404 list, and the reverse: 132 ops + hidden `/v1/version`. Keep `check_openapi_compatibility.py` (hindsight-dev, 308 lines), but it is weak: it only checks removed endpoints and coarse request/response breaks (`_check_removed_endpoints`, `_check_request_compatibility`, `_check_response_compatibility`).
- **G2 Null policy (phase 0, blocking):** curl Python 1.3.0 `POST /memories/recall` with `trace:false` and confirm that `"trace": null` / `"entities": null` are present (the §4.4 finding). If they are absent, switch `apiresp` to exclude-none per route.
- **G3 Differential HTTP replay:** for every SDK/system-test request against Python, record the status, a header subset {content-type, retry-after, x-ignored-params, content-disposition, allow, location} and the JSON body. Replay on Go and compare the JSON **semantically**: key order ignored, floats to 1e-9 relative, UUIDs and timestamps normalised as in the brief's DB-dump rules. For 5xx, compare status only.
- **G4 Error-shape suite** (table-driven, run on both servers), per route:
  - unknown query param + unknown body key (header value must match);
  - malformed JSON; missing required field;
  - wrong type (`"5"` for an int, i.e. lax coercion);
  - out of range (`limit=-1`; `limit=100000` gets trimmed);
  - enum mismatch;
  - `tags` + `tag_groups` together (body → 422, query → 400);
  - invalid ISO dates (`start_date=2024-13-01`, naive vs `Z`);
  - invalid UUID for operation_id (400) and webhook id (422);
  - 410 stubs and feature-flag 404s;
  - nonexistent bank (404 detail text);
  - `:path` ids containing `/` and `%2F`; trailing slash (307); wrong method (405 + Allow).

  Compare `status` and `detail` exactly: the string, or `[{type, loc}]` for list details. `msg` is best-effort.
- **G5 pyiso fuzz:** a go-fuzz corpus of ISO strings with Python `datetime.fromisoformat` (subprocess) as the oracle. Accept/reject must agree, and the `isoformat()` output must match byte for byte.
- **G6 Admission:** unit tests for the formula (cores × per_core, banker's rounding), the 503 + `Retry-After` value, 499 on disconnect while queued, and a lane disabled by a negative env value.
- **G7 Hermes smoke:** run the Hermes 1.2.4 plugin (the prod version) against Go: recall, async retain, operation polling, mental model, pages. Then the phase-6 shadow comparison.
- **G8 Auth:** with `ApiKeyTenantExtension` env set, a missing or invalid key gives 401 `{"detail":"Authentication failed: Invalid API key"}` on engine-backed routes. `/health*`, `/version`, `/metrics` and the 410 stubs stay unauthenticated, as in Python.

## 9. Risks / open questions

Risks (severity → mitigation):
- **H** The null-emission policy is misjudged (the ExcludeNoneRoute dead-code finding), which would put every response shape off. Mitigation: G2 in phase 0, before generating `apiresp`.
- **H** Pydantic lax coercion and validator semantics differ from encoding/json: the 422 shape, `msg` texts, `"5"`→5, JSON-string tags, `datetime|str`. Clients would see different 422/400 responses. Mitigation: the `binding` package with G4 golden tests; record `msg`/`ctx` texts that cannot be reproduced as deviations.
- **H** Losing the absent-vs-null distinction in requests flips the `include.entities` default and changes Hermes recall output (the SDK sends explicit nulls). Mitigation: `apireq` with `nullable.Nullable`; G3 includes SDK-generated bodies.
- **M** Open row models (`extra="allow"`) emit whatever keys the engine dict has (graph, memories/list, documents list), so Go must mirror the engine dict keys, not just the schema. Mitigation: the G3 semantic diff includes key sets.
- **M** Starlette routing quirks (`:path` greed, order, 307 slash redirect, 405) need a custom router. Mitigation: router table tests generated from Python `app.routes`.
- **M** Python's `fromisoformat` grammar (3.11+) and the three different `Z` handlings. Mitigation: `pyiso` + fuzz (G5).
- **M** The route sets of Hermes 1.2.4 (prod) and 2.0.0 (reference) differ. Mitigation: phase-0 access-log capture on familyclaw.
- **L** Audit log (off by default) and `/metrics` naming: port only if prod enables or scrapes them.
- **L** Deferred knowledge-bank and attachment routes answer 404 instead of real data; the `knowledge_banks` flag in `/version` must report false.

Open questions:
1. Does prod set `HINDSIGHT_API_TENANT_EXTENSION` (ApiKeyTenantExtension), `HINDSIGHT_API_BASE_PATH`, `GZIP_MIN_SIZE`, `AUDIT_LOG_ENABLED` or `ENABLE_BANK_CONFIG_API`? Read the prod env / systemd unit.
2. Partly answered: `reference/uv.lock` pins fastapi **0.136.3**, starlette **1.3.1**, pydantic **2.12.5** (pydantic-core 2.41.5), lines 1019-1020, 4090-4091, 4110-4111, 5261-5262. Prod's pip-installed 1.3.0 wheel may resolve to other versions: run `pip freeze` on familyclaw. FastAPI 0.136 is older than 0.137, so included routers are still copied flat (see the `observability.py:59-70` comment). Still to confirm against these versions: whether the 422 `url` field is present, `redirect_slashes`, and JSON parsing when the content-type is wrong.
3. Which Python version runs prod? `requires-python = ">=3.11"` (`hindsight-api-slim/pyproject.toml:11`), so the 3.11+ `fromisoformat` grammar applies, but 3.11/3.12/3.13 differ in small ways. Check the prod interpreter.
4. Does Starlette `QueryParams` iteration yield a duplicated key once? This affects the `X-Ignored-Params` value for `?foo=1&foo=2`.
5. Should Go keep the deprecated `knowledge-base/*` page aliases? Hermes 2.0.0 falls back to them only on old servers. Recommendation: keep them, they are trivial.
