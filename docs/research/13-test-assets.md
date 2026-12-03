# 13 — Reusable upstream test & eval assets (Hindsight 1.3.0 → Go)

Scope: every upstream test/eval asset that can be pointed at an external server URL or mined as spec for the Go
port. Paths relative to `reference/` unless stated (server files relative to `hindsight-api-slim/hindsight_api/`).
Adjacent notes: 14 (record/replay harness, dump, exact-mode knobs), 08 (providers incl. `mock`), 07 (queue).

## 0. TL;DR

* **System tests** (126 files, 495 functions, **501 collected**) are black-box, keyless, Docker-free (CI: ubuntu,
  20 min budget) and the strongest behavioural spec for phases 4–5. To aim them at Go, change one line of the
  launcher (`hindsight_system_tests/server.py:348`, `uv run --project … hindsight-api`) to an env-selected command and
  handle `pg0://`. The stub matches prompts **by substring anchors** (`steps.py:22-54`) and validates requests strictly.
  So the suite proves behaviour, not byte equality. Its lexical embeddings drop Cyrillic and umlauts, so ru/de
  cannot be tested there. 380 stories fit the Go scope (362 on the default
  server, 9 raw-HTTP/lifecycle, 9 server-level env variants). 24 need Python extension classes, and 91 hit deferred
  or dropped features (KB, attachments, transfer, reembed, ONNX, TypeSafe/decision model, split embeddings, ChatGPT).
* **Client SDK suites**: totals py 205 / ts 157 / go 30 / rust 6 (the brief's numbers hold), but only **≈83 tests hit a
  server** (py 43, ts ≈24, go 15, rust 1). They were written for a real LLM; make them deterministic with record/replay,
  or with the `mock` provider plus lexical-stub embeddings.
* **MCP e2e**: only 4 tests (StreamableHTTP at `{URL}/mcp/`, tools `retain`/`recall`/`create_bank`/`list_banks`,
  10-way concurrency). Not enough for 49-tool parity.
* **check_openapi_compatibility.py** only checks removed endpoints, newly required request fields, and removed
  top-level 200/201 response properties. It checks no types, parameters or nested schemas, so it is too weak for gate 1;
  use a canonical structural diff against upstream openapi.json (verified 103 paths / 132 ops / 235 schemas).
* **Evals**: `--api-url` / `HINDSIGHT_EVAL_API_URL` works for everything. The **no-LLM** pieces (19 recall cases,
  BEIR SciFact ~2.5 min) need **bank/document import** on Go, or a DB seeded by Python. The BEIR Python baseline is
  bimodal and was measured with local models, so re-baseline it on the prod embedder. AMB tracks `main`: pin it.
* **Upgrade tests** (v0.3.0→HEAD, real LLM) give the pattern for the shared-DB/rollback gate (Python↔Go on one DB).
* **api-slim unit tests**: 756 files / 8,571 functions, white-box. The direct wins are the golden files:
  `query_analyzer_golden.json` (2,538 date cases incl. 276 ru, ~72 de, 402 zh), `entity_resolution_cases.jsonl`
  (68), and the vendored langchain chunker oracle.
* Everything above runs in a Linux sandbox without Docker (pg0 or apt Postgres). Keys are needed only for live-LLM
  client runs, judged evals and AMB. Only the base-path reverse-proxy test needs Docker.

## 1. hindsight-system-tests (`reference/hindsight-system-tests`)

### 1.1 Shape and counts
* 126 test files, **495 `def test_` functions** (`grep -rhE "^\s*(async )?def test_" tests | wc -l` → 495). 6 of them
  are `@pytest.mark.parametrize`d (`test_12_append_document.py:309,333`, `test_41_reflect_failures.py:87`,
  `test_24_observation_scopes.py:107`, `test_85_…:49`, `test_65_provider_auth_rejection.py:36`), so the collected
  item count is higher than 495 (collect-only result in §12).
* Blackbox only: driven through the editable Python client `hindsight-client` (`pyproject.toml` `[tool.uv.sources]`
  → `../hindsight-clients/python`, editable), plus a few raw-`httpx` calls on `hindsight_server.url`
  (`test_114_mcp_server_instructions.py`, `test_18_retain_disconnect.py`, `test_47_reflect_disconnect.py`).
  README: "No engine imports, no SQL, no internals" (`README.md:3-4`).
* CI job `test-system` (`.github/workflows/test.yml:3715-3769`): `ubuntu-latest`, `timeout-minutes: 20`, **no
  Docker, no secrets**; `uv sync --frozen --extra embedded-db` in api-slim, `uv sync --frozen` in system-tests,
  `uv run pytest tests -v`. pytest addopts `--timeout 300 -v` (`pyproject.toml`).
* Runs **serially** (one fixed pg0 port; `-n` accepted and ignored, `tests/conftest.py:36-50`); a cross-process
  `flock` on `~/.pg0/hindsight-systest.lock` serialises concurrent runs (`hindsight_system_tests/server.py:267-295`).

### 1.2 How the server is started (exact)
`server.py:_start` (`:335-359`):
```
cwd   = <tmp>/run   (holds an empty .env — the server calls load_dotenv(find_dotenv(usecwd=True), override=True))
argv  = ["uv","run","--project", <repo>/hindsight-api-slim, "hindsight-api"]                     # server.py:222,348
        ["uv","run","--project", …, "hindsight-worker","--http-host","127.0.0.1","--http-port",P]  # :237 split worker
        ["uv","run","--project", …, "hindsight-admin", *args]  (subprocess.run, e.g. reembed)       # :253
env   = os.environ minus HINDSIGHT_API_* and ANTHROPIC_*                                           # :303-308
        + stub_environment(stub_url) (:139-213) + extra_env
        + DATABASE_URL=pg0://hindsight-systest:15499, LOG_LEVEL=info                               # :318-331
        + HINDSIGHT_API_HOST=127.0.0.1, HINDSIGHT_API_PORT=<free port>                              # :221
start_new_session=True; ready = GET {url}/health == 200, poll 0.5 s, 180 s timeout                  # :362-371
stop  = SIGTERM to `uv run`, wait grace 30 s, then SIGKILL the process group                        # :113-131
```
Session start deletes every bank whose id starts with `systest-` (`conftest.py:795-804`); each test gets
`bank_id = "systest-" + uuid4().hex[:12]`, deleted at teardown (`conftest.py:779-792`).

`stub_environment` (`server.py:145-213`) — **the Go binary must honour every one of these names** (prefix
`HINDSIGHT_API_` omitted):

| Env | Value | Go implication |
|---|---|---|
| `LLM_PROVIDER/MODEL/API_KEY/BASE_URL` | `openai`, `stub-model`, `stub-key`, `{stub}/v1` | OpenAI-compatible provider with base URL |
| `EMBEDDINGS_PROVIDER=openai`, `EMBEDDINGS_OPENAI_{API_KEY,BASE_URL,MODEL}`, `EMBEDDINGS_OPENAI_DIMENSIONS=384` | | **vector width 384, not 1536** → Go schema bootstrap must size vector columns from config (prod is 1536) |
| `RERANKER_PROVIDER=siliconflow`, `RERANKER_SILICONFLOW_{API_KEY,BASE_URL,MODEL}` | Cohere-style `POST {base}/rerank` | Go needs a Cohere-compatible reranker even though prod has reranking OFF, or every rank-order story is re-baselined |
| `RECENCY_ALPHA=0.2` | | scoring constant pinned |
| `CONSOLIDATION_DECISION_MODEL_{PROVIDER=typesafe,API_KEY,BASE_URL}`, `CONSOLIDATION_USE_DECISION_MODEL=false` | | Go must at least accept (ignore) typesafe config |
| `LLM_MAX_RETRIES=0`, `EMBEDDINGS_MAX_RETRIES=0`, `RERANKER_MAX_RETRIES=0`, `WORKER_MAX_RETRIES=0` | | retry knobs must exist |
| `WORKER_POLL_INTERVAL_MS=500` | | story 33 waits multiples of it |
| `BANK_STATS_CACHE_TTL_SECONDS=0`, `MAINTENANCE_START_JITTER_SECONDS=0`, `CONSOLIDATION_RECONCILE_INTERVAL_SECONDS=5` | | |
| `WEBHOOK_ALLOWED_HOSTS=127.0.0.1` | | SSRF allowlist; story 64 asserts other loopback/private targets refused |
| `KB_EMBEDDINGS_PROVIDER=text` | | knowledge banks (deferred) — ignore |
| `DATABASE_URL=pg0://hindsight-systest:15499` | | **pg0 URL scheme** (`hindsight_api/pg0.py:188-260`; starts embedded PG through the `pg0-embedded` wheel). Go: implement `pg0://` or let the harness pre-start PG and pass `postgresql://` |

### 1.3 The deterministic stubs (`hindsight_system_tests/stub_server.py`, in-process FastAPI/uvicorn on a free port)
Endpoints (`stub_server.py:91-370`): `GET /health`; `POST /v1/chat/completions` (OpenAI); `POST /v1/messages` +
`POST /v1/oauth/token` (Anthropic + WIF exchange); `POST /v1/embeddings`; `POST /rerank` (Cohere/SiliconFlow);
`POST /v1/systemone` (TypeSafe typed questions: rerank / decision model / triage); `POST /webhook` (records headers +
body). Note: this is **not** the server's built-in `mock` provider (the brief's 508-line MockLLM); system tests go
through the real `openai` provider over HTTP.

* **Chat rules match on prompt substrings** of `all_text` (all message texts concatenated), first match wins in
  declaration order, optional `tool=` / `requires_tools` / call `budget` (`rulebook.py:121-153, 468-476`). Unmatched
  → HTTP **400** `code=no_stub_rule` (non-retryable) and recorded; autouse fixture `_no_unstubbed_calls` fails the
  test with a paste-able rule (`conftest.py:716-746`). Built-in rule `connection_probe` ("Say 'ok'") → `"ok"`
  (`rulebook.py:413-419`): the server pings the LLM before reporting healthy.
* **Pipeline step detection** = one anchor phrase per prompt (`steps.py:22-54`). These must stay byte-identical in Go:

| step | anchor substring |
|---|---|
| extract_facts | `Extract facts from the following chunk.` |
| consolidate | `### Existing observations` |
| reflect | `CRITICAL: You MUST ONLY use information from retrieved tool results.` |
| reflect_answer | `You are a thoughtful assistant that synthesizes answers from retrieved memories.` |
| reflect_closing | ``Stop retrieving. Call the `done` tool`` |
| reflect_structured | `You are a precise data extraction assistant.` |
| reflect_trim | `Rewrite the user's text so it fits within the requested token budget.` |
| reflect_round_query | `You write search queries for a memory bank.` |
| mental_model_delta | `You are integrating *new information* into an existing structured document.` |
| mental_model_retraction | `You are removing *retracted information* from an existing structured document.` |
| connection_probe | `Say 'ok'` |

  Tests also use `on_chat(contains=…)` with their own substrings and assert on `llm.prompts_for(step)` / `llm.calls`
  (what the server *sent*), so prompt assembly (directives, disposition, sources) is under test, not just anchors.
* **Tool calls travel as response schemas, not `tools`**: a "free" tool turn is recognised by
  `response_format.json_schema.schema.properties == {"call"}` with `anyOf` options, a "forced" turn by a last user
  line ``Call `<name>` now`` (`stub_server.py:43-80`; server side `providers/tools_via_schema.py`). Go's reflect
  agent must reproduce this protocol or every reflect story fails.
* **Strict request validation** (`validation.py`): allowlisted chat fields (`:22-59`); no two consecutive `user` turns
  (`:85-89`); `response_format.type ∈ {text,json_object,json_schema}`, non-empty `json_schema.name`, strict schemas
  need `additionalProperties=false` on every object (`:106-160`); embeddings fields
  `{model,input,dimensions,encoding_format,user}` (`:61`); rerank allowlist (`:63`); systemone shape (`:212-238`).
  A rejection → 400 and the test fails via `stubs.rejected_requests`. Useful as a Go provider-request linter too.
* **Embeddings** (`lexical.py:39-81`), exact algorithm: tokens = regex `[a-z0-9]+|[CJK char]` over `text.lower()`;
  per token `v = int.from_bytes(blake2b(token, digest_size=8), "big")`; `vec[v % dim] += 1.0`;
  `vec[(v >> 32) % dim] += 0.5`; L2-normalise; empty → `vec[0] = 1.0`. Width = request `dimensions` (default 384).
  **Cyrillic and umlaut letters are not tokens** (ASCII `[a-z0-9]` only): ru/de words vanish (`"Müller"` → `m`,`ller`),
  pure-Cyrillic text embeds onto the fallback axis. `test_90_multilingual.py` covers Chinese only (`:34-99`). The
  system suite therefore cannot test ru/de retrieval; that needs the record/replay corpus (note 14).
* **Rerank** = clamp(cosine(lexical(q), lexical(doc)), 0, 1), sorted desc (`lexical.py:88-91`, `stub_server.py:348-370`).
* **Hold**: `llm.hold(step)` parks matching calls after rule resolution until released — lets a story assert while an
  operation is `processing` (`rulebook.py:334-389, 438-466`).
* **Settling**: `wait_until_settled` polls `list_operations(status=failed|pending|processing, limit=100)` every 0.2 s,
  needs 2 consecutive quiet polls, 90 s timeout, fails on any failed op or busy op with `error_message`
  (`waiting.py:17-87`) → Go must reproduce operation `status`/`task_type`/`error_message` and list filtering exactly.

### 1.4 Which stories are portable to the Go scope
Per-file counts + special fixtures: command in §12. Classification against the approved scope:

| Bucket | Files (tests) | Notes |
|---|---|---|
| Core, default server only | 01–17, 12b, 18_timezones, 19_append_contention, 19_over_cap_query, 20–46 (excl. 34b), 47_expanded_source_provenance, 48_reflect_native_tool_calls, 50, 51, 54, 55, 56, 60, 62, 64, 64b, 65_provider_outages, 70_entities_and_graph, 72, 74, 75, 80, 81, 86, 90, 92, 92b, 95, 96, 101, 102, 116_memory_defense, 116_page_unsays, 117 — 82 files, **362 tests** (computed by excluding every file named in the other rows; 22_consolidation_triage counted under TypeSafe) | phase 4–5 gate target |
| Raw HTTP / process lifecycle | 18_retain_disconnect (2), 47_reflect_disconnect (1), 100_rollout (1, SIGTERM + second server), 114_mcp_server_instructions (4), 95c_document_delete_traces (1, own schema + `LLM_TRACE_DELETE_WITH_DOCUMENT`) | launcher swap only |
| Server-level env variants, in scope | 19_reranker_failover (1: `RERANKER_1_PROVIDER=rrf`, `RECALL_TRACE_RERANKER_PROVIDER`), 115_retried_replace / 116_blocked_retain / 65_provider_auth_rejection (worker_retry_server: `WORKER_MAX_RETRIES=2`, `WORKER_TASK_RETRY_BACKOFF_SECONDS=1`), 97 (retrying_server: `RETAIN_LLM_MAX_RETRIES=1`), 65d (echo_primary: `LLM_STRATEGY={"mode":"failover"}`, `LLM_1_*`), 99_anthropic_workload_identity (WIF via `ANTHROPIC_FEDERATION_RULE_ID` etc. — only if WIF kept) | each is a second Go process on the same DB, `WORKER_ENABLED=false` except worker_retry |
| Python plugin classes (`PYTHONPATH` + `module:Class`) — **cannot run against Go** | scoped_server (`OPERATION_VALIDATOR_EXTENSION=tag_scope_validator:UserTagScope`): 71 (6), 82 (6), 83 (1), 84 (1), 85 (1); 34b (2, publication_rules_validator); 95d (1, memory_review_validator); 95b (1, `ModelCallExtension` jsonl_model_calls + split worker); 98 (4, bank-llm-routing extension + split worker); 99b (1, custom LLM class) | brief keeps only API-key auth → skip; optionally re-implement tag_scope as a Go test-only validator (deviation) |
| Dropped / deferred features | knowledge banks 110, 111, 112, 113, 115_knowledge_bank_over_mcp (26); attachments 63, 93, 94 (17); transfer 52, 53 (17); reembed 57 (1, `hindsight-admin reembed`); ONNX 76, 77 (2); TypeSafe / decision model 22_consolidation_triage (4), 47_decision_orchestrated (5), 48_delta_gate (3), 70_typesafe (4), 73 (10); split query embeddings 78 (1); ChatGPT provider 65c (1) | skip list in the harness copy; record in deviations.md |

The bucket is file-level: a "core" file can still touch a deferred feature in a single test. Generate the real skip list
by running the suite against Go and triaging, not from this table.

### 1.5 What must change to point the suite at a Go binary (copy to `harness/systest/`; never edit reference/)
1. `server.py:_start` argv: replace `["uv","run","--project",API_DIR,*command]` (`:348`) with env-selected commands,
   e.g. `HINDSIGHT_SYSTEST_SERVER_CMD`, `…_WORKER_CMD` (needs `--http-host/--http-port`), `…_ADMIN_CMD`. Go must exit
   within the 30 s SIGTERM grace and hand back claimed work (story 100: "rollout hands back work").
2. `DATABASE_URL`: teach Go `pg0://name:port` (resolve by invoking pg0, the way `pg0.py:248-...` does) or start PG once
   and pass `postgresql://`. `HINDSIGHT_API_DATABASE_SCHEMA` must work (schemas `systest_worker_retry`, scoped,
   publishing, keyed, reembed, 95c): Go must create the full 1.3.0 schema in a non-`public` schema on startup
   (note 03).
3. `GET /health` → 200 only when DB is ready; the stub has a built-in rule for the LLM connection probe, so Go may
   or may not probe.
4. `PYTHONPATH` / `module:Class` extension env: Go rejects them at startup → those stories are skipped.
5. Config names: Go reads the same `HINDSIGHT_API_*` names, including numbered failover `LLM_1_*`, `RERANKER_1_*`.
6. The suite drives the Python client generated from upstream openapi.json → OpenAPI diff (gate 1) first.
Everything else is HTTP; the stub server and rulebook stay Python and need no change.

### 1.6 Value and limits for the Go port
* Best black-box behavioural spec of queue / consolidation / refresh / reflect composition; deterministic without
  any LLM key; runs on plain Linux. Gate for phases 4–5.
* **Not** a byte-equivalence check: rules match substrings, so Go may send a differently worded prompt that still
  contains the anchor. Byte equality is the job of record/replay (note 14) + the prompt byte diff (note 09).
  Cheap hardening: a stub hook that logs every request body to JSONL, run once on Python and once on Go, and diff
  (works because the stub is deterministic and the suite is serial).
* Runtime: CI budget is 20 min including installs (`test.yml:3727`); pytest wall time not measured here
  (unverified; estimate 10–15 min).
* Known flakiness sources: story 33 failed ~1/50 before `hold` (README); keep-alive race #6298 (`server.py:81-86`);
  concurrent-run race #6432 (`server.py:271-276`); a second server's worker stealing queued work
  (`conftest.py:100-105`). A faster Go worker can expose timing assumptions (stories waiting "a few poll intervals").

## 2. hindsight-clients test suites (py / ts / go / rust)

**Most client tests do not hit a server.** They mock the generated transport and check wrapper mapping
(camelCase → snake_case, defaults, deprecations). Only a minority are live tests against `HINDSIGHT_API_URL`, and
those were written for a **real LLM**: CI uses `openai`-compatible `gemma-4-26b-a4b` on a Vectorize dev GPU with
`LLM_MAX_RETRIES=8`, plus local `BAAI/bge-small-en-v1.5` embeddings and the `hindsight-ai/hs-rerank-1` cross-encoder
(`.github/workflows/test.yml:2321-2393`). The server is started with `./scripts/dev/start-api.sh` and the job waits
for `curl -sf http://localhost:8888/health` (`test.yml:2411-2426`). All client jobs are gated on `has_secrets`.

| Client | Total tests | Live (need `HINDSIGHT_API_URL`) | Command (as CI) | Count evidence |
|---|---|---|---|---|
| Python | **205** `def test_` in 39 files | **43**: `tests/test_main_operations.py` (42, of which 4 knowledge-bank tests `:939-1020`) + `test_attachment_download.py` (1). Files that only name `localhost:8888` mock the API (e.g. `test_version.py:3-5` "mock the underlying MonitoringApi so no running server is required") | `cd hindsight-clients/python && uv sync --frozen --extra test && HINDSIGHT_API_URL=… uv run pytest tests -v` (`test.yml:2367-2430`) | `grep -rhE "^\s*(async )?def test_" tests \| wc -l` → 205 |
| TypeScript | **157** `it(`/`test(` in 25 files (jest) | **≈24** in `tests/main_operations.test.ts` (43 tests; the ones at `:22-480` use `HINDSIGHT_API_URL` from `:10`; later ones mock `../generated/sdk.gen`; `:769-850` = 4 knowledge-bank live tests) | `npm ci && npm run build && HINDSIGHT_API_URL=… npm test` (`test.yml:2562`); Deno: `npm run test:deno` = only `main_operations.test.ts` (`package.json:21`) | `grep -cE '^\s*(it\|test)(\.each\(…\))?\('` summed → 157 |
| Go | **30** `func Test`: 15 in `integration_test.go` (`//go:build integration`), 7 unit (`content_marshal_test.go` 3, `null_test.go` 1, `trace_test.go` 1, `unknown_values_test.go` 2), 8 generated stubs in `test/` that all `t.Skip("skip test")` | **15** (`integration_test.go:38-423`: retain ×5, recall ×3, reflect ×2, create/list/delete bank + mission ×4, complete workflow) | `cd hindsight-clients/go && HINDSIGHT_API_URL=… go test -v -tags=integration` (`test.yml:3439`) | `grep -c "^func Test"` per file |
| Rust | **6** in `src/lib.rs` | **1**: `test_memory_lifecycle` (`lib.rs:147`, 120 s HTTP timeout) | `cd hindsight-clients/rust && HINDSIGHT_API_URL=… cargo test --lib` (`test.yml:3310`) | `grep -c "#\[test\]\|#\[tokio::test\]"` → 6 |

The brief's "py ~208, ts ~152, go ~30, rust ~6" are totals (actual 205/157/30/6), but the **server surface they
exercise is ≈83 live tests** (43 + 24 + 15 + 1): retain (sync/batch/tags/context), recall (budget, types, tags
any/all/strict, include entities/chunks/trace), reflect (context, max_tokens, structured output, tags), list memories
(pagination), documents get/delete, entities list/get, operations list, bank stats, bank CRUD + mission, async
variants. The mocked tests verify the clients, not the server; for the port they are only documentation of request
shapes.

Making the live ones deterministic for Go vs Python:
* They assert loosely (non-empty results, fields present, counts after retain), so any LLM works. Options:
  (a) the **record/replay proxy** (note 14) — record Python once with the real LLM, replay for Go; exact.
  (b) **`HINDSIGHT_API_LLM_PROVIDER=mock`**, the server's built-in `engine/providers/mock_llm.py` (508 lines; facts =
  one per sentence >10 chars, cap 10, entities = capitalised words, cap 5, `:382-424`; consolidation = one
  observation per `[F<n>]` fact, `:426-450`), with embeddings from the system-tests lexical stub run standalone (no
  torch). Requires Go to port MockLLM exactly (the brief already plans that). **Unverified**: whether
  reflect/structured-output tests pass under `mock` (its tool path `:214-380` returns canned calls) — needs one trial
  run on Python.
* Knowledge-bank (4 py + 4 ts) and attachment (1 py) live tests are out of scope → skip.
* Cloud Linux sandbox: needs only the four toolchains; no Docker. With the CI setup they need an LLM key and the
  sentence-transformers models (≈130 MB download) or an OpenAI-compatible embeddings endpoint.

## 3. hindsight-integration-tests (incl. MCP e2e)

`reference/hindsight-integration-tests/tests/` (865 lines, 3 files):

| File | Tests | Needs | Use for Go |
|---|---|---|---|
| `test_mcp_e2e.py` (219 lines) | 4: tools list contains `retain`/`recall` + call both (`:32-73`); `create_bank` + `list_banks` (`:76-123`); 10 concurrent `recall` in one session, ≥8 must succeed (`:126-172`); rapid-fire race (`:175-219`) | running server at `HINDSIGHT_API_URL`, MCP at `{url}/mcp/` via **StreamableHTTP** (`mcp.client.streamable_http`, `:17-23`); `retain` needs an LLM (real or mock) | Gate for MCP transport + 3 tools. Thin: 49-tool parity must come from elsewhere (note 02; `tools/list` schema diff Go vs Python) |
| `test_base_path_deployment.py` (493 lines) | 4: no base path (`:236`), `HINDSIGHT_API_BASE_PATH` direct (`:256`), nginx reverse proxy via docker compose (`:289`, skipif no Docker), full retain/recall workflow under base path (`:390`) | starts its own servers on 18888-18891 with `uv run --directory <api> hindsight-api --host 0.0.0.0 --port P` (`:89-99`); Docker only for `:289` | 3 of 4 runnable without Docker after swapping the command; checks `BASE_PATH` support (decide if Go keeps it) |
| `test_hermes_embedded_smoke.py` (152 lines) | Hermes plugin `local_embedded` mode, needs Hermes venv + `HINDSIGHT_LLM_API_KEY` (README §3), not in CI | — | **Relevant to production**: Hermes plugin 1.2.4 runs `local_external` on familyclaw; a copy pointed at the Go URL is a cheap smoke for the real client (unverified that it supports external mode) |

Command (README): `cd hindsight-integration-tests && HINDSIGHT_API_URL=http://localhost:8888 uv run pytest tests/test_mcp_e2e.py -v`
(pytest `--timeout 120`, `pyproject.toml` addopts). CI job `test-integration` (`test.yml:3593-…`) runs
`uv run pytest tests/ -v` against a real-LLM server (secrets-gated). Linux sandbox: yes for MCP e2e; base-path
proxy test needs Docker.

## 4. hindsight-system-evals (`reference/hindsight-system-evals`)

Quality evals: real model, judged (Gemini by default), only meaningful as rates (README:1-30). Package scripts
`run-amb`, `eval-table` (`pyproject.toml:44-48`).

**Pointing at an external server**: `--api-url URL` or `HINDSIGHT_EVAL_API_URL` (+ `HINDSIGHT_EVAL_API_KEY`)
(`evals/conftest.py:129-136`, `hindsight_system_evals/target.py:31-63`). Without it the run starts its own server:
`uv run --project hindsight-api-slim hindsight-api` on a fresh pg0 instance, `HINDSIGHT_API_ENABLE_KB=true`,
`LLM_TRACE_MAX_CHARS=1000000`, model from `HINDSIGHT_EVAL_LLM_*`, A/B overrides `HINDSIGHT_EVAL_SET_<X>` →
`HINDSIGHT_API_<X>` (`server.py:134-247`). Remote mode: the server's model is read back, banks are deleted after the
run unless `--keep-banks` (`target.py:8-19`). Judge: `HINDSIGHT_EVAL_JUDGE_MODEL` default `gemini-2.5-flash`, key
`HINDSIGHT_EVAL_JUDGE_API_KEY` or `GEMINI_API_KEY`, else Vertex; 2 confirmations at temperature 0.5
(`judge.py:31-75`).

Test functions per operation (`grep -rhE "^\s*(async )?def test_"`): consolidation 1, hermes 1, knowledge 2, misc 7,
recall 4, reflect 5, refresh-pages 7, retain 3 (each parametrised over many cases: retain 35 capability cases + language
+ no-invention; recall 19 capability cases; consolidation ≈30 scenarios), plus 39 runner unit tests in `tests/`
(CI job `test-system-evals-unit`, no model, `test.yml:3771-3807`). `--full` runs all cases, default is
"minimum acceptance" (subset).

### 4.1 Assets that need **no LLM** (most valuable for the port)
| Asset | Command | What it measures | Go prerequisite |
|---|---|---|---|
| Recall capability cases (19) | `HINDSIGHT_EVAL_LLM_PROVIDER=none HINDSIGHT_EVAL_LLM_MODEL=none uv run pytest evals/recall --full -k test_recall --api-url URL` (README "replay (no LLM)") | ranking on frozen extracted memories (`fixtures/recall-cases/*.zip`, 20 files incl. `manifest.json`) among a ~300-memory haystack (`recall_haystack.py`); graded deterministically (word in top results, A above B) | archives are loaded with `client.document_transfer.import_documents(bank_id, zip)` (`recall_capabilities.py:111`) → **Go needs the document-import endpoint** (transfer is "later/partial" in the brief) — or seed the DB through the Python server and point Go at the same DB |
| BEIR SciFact benchmark | `HINDSIGHT_EVAL_LLM_PROVIDER=none HINDSIGHT_EVAL_LLM_MODEL=none uv run pytest tests evals/recall -k benchmark_beir --api-url URL` (~2.5 min per README; add `--retrieval-output FILE` for the metric JSON) | nDCG/MAP/Recall/P/MRR/Hit@{1,3,5,10,20,100}, R-precision over 50 queries × 500 docs (1,812 facts, `fixtures/beir-scifact-bank.json`: gemini-3.1-flash-lite, `concise`) | `client.aimport_bank(…)` (`retrieval.py:222`) → **Go needs bank import** (same workaround). Importer **re-embeds** (export leaves embeddings out), so the embedder is a variable |

BEIR floors (`evals/recall/test_recall.py:337-343`): nDCG@1 ≥ 0.74, nDCG@10 ≥ 0.83, MAP@10 ≥ 0.80, Recall@10 ≥ 0.88,
Hit@10 ≥ 0.88, R-precision ≥ 0.74, plus mean documents returned > 100. Measured Python baseline is **bimodal**
(nDCG@10 0.887 vs 0.874, "two states, never between", cause unexplained, suspected entity-link rebuild on import,
`test_recall.py:301-335`) on the *default local embedder and cross-encoder reranker* with BM25 on (per-arm candidates
semantic 1000 / bm25 87 / graph 360). Consequences for Go:
* Go has no local models → baseline must be **re-measured on Python with the same remote embedder** Go will use
  (prod: `text-embedding-3-small`, 1536) and reranker off/RRF (prod has reranking OFF and `ENABLE_TEXT_SEARCH=false`).
  Re-embedding 1,812 facts + 50 queries is cheap but not free (needs an embeddings key).
* The bimodality means "not worse" must be stated as: Go result within Python's observed range over N≥5 runs each.
* Import-then-recall goes through link rebuilding, so the import path itself is under test; if Go seeds via Python,
  only recall is tested (simpler, and enough for phase 3).

### 4.2 Assets that need a real LLM + judge
`evals/retain`, `evals/consolidation`, `evals/reflect`, `evals/refresh-pages`, `evals/hermes`, `evals/misc`
(coding-agent metric), `evals/knowledge` (out of scope). Command shape:
`GEMINI_API_KEY=… uv run pytest evals/<op> [--full] --api-url URL --output run.json` then
`uv run eval-table python.json go.json`. They read the server's **LLM trace** API (consolidation cost/twin checks,
"stores no facts" diagnosis — README §Retain, §Consolidation) → Go must implement the LLM-trace endpoints for these to
work. Statistical noise is explicit in the README (single red run = re-run). Use as phase-6 "not worse" rates,
not as gates per commit. Some cases use `HINDSIGHT_EVAL_SET_*` server knobs, which only apply to a server the
run starts; against `--api-url` those cases measure the remote config instead.

### 4.3 AMB (LoCoMo, LongMemEval, BEAM, …)
`uv run run-amb --dataset locomo --split locomo10 --api-url URL` /
`uv run run-amb --dataset longmemeval --split s --api-url URL -- --category single-session-user --query-limit 20`
(`hindsight_system_evals/amb.py:13-16`, README:892-896). It clones `vectorize-io/agent-memory-benchmark` into
`~/.cache/hindsight/amb` at **`AMB_REF` = `main`** (file content verified) — **not pinned**; for Python-vs-Go
comparisons pin a commit (`--amb-ref <sha>` / `AMB_REF=`). Needs `GEMINI_API_KEY` (AMB answers and judges with
Gemini, README:906-907), Python 3.12 (AMB's `.python-version`), network to GitHub + dataset downloads. AMB's
`hindsight-http` provider ingests through the HTTP API, so the target's own LLM (OpenRouter key) pays extraction.
Runtime and cost unmeasured here (LoCoMo10 = 10 conversations; LongMemEval-s is large — use `--query-limit`).

## 5. hindsight-dev (`reference/hindsight-dev`)

### 5.1 `check_openapi_compatibility.py` (308 lines) — **too weak to be gate 1 on its own**
Command: `cd hindsight-dev && uv sync --frozen && uv run check-openapi-compatibility OLD.json NEW.json`
(`pyproject.toml:38`; CI `test.yml:5807-5870` diffs merge-base vs PR spec). Exit 1 on any "error". What it actually
checks (`check_openapi_compatibility.py:34-201`):
* removed `path METHOD` pairs (error);
* request body: only when both sides are a top-level `$ref` under `application/json`; error if `required` gained names;
* responses: only `200`/`201`, only top-level `$ref`; error if top-level property names were removed; warnings for
  required↔optional changes.
It does **not** check types (despite the docstring `:41`), nested/inline schemas, parameters (path/query/header),
enums, status codes other than 200/201, extra endpoints, or `multipart/form-data`. So for the port:
* Use it as a smoke check, but make gate 1 a **canonical structural diff**: Go's served spec vs
  `hindsight-docs/static/openapi.json` (OpenAPI 3.1.0, `info.version` 1.3.0, **103 paths, 132 operations, 235 component
  schemas** — verified with `json.load`), JSON-canonicalised (sorted keys), with a short allowlist file for
  intentional deviations (dropped knowledge/attachments routes). `oasdiff` (Go tool) in both directions is a good
  second opinion; it is not in upstream.
* Python generates the spec from the FastAPI app with one post-process `_restore_binary_format`
  (`hindsight_dev/generate_openapi.py:16-63`: `contentMediaType: application/octet-stream` → `format: binary`). If Go
  serves an embedded copy of upstream openapi.json, gate 1 degenerates to "routes and handlers match the spec"; then
  the real check is request/response validation of every SDK/system-test call against the spec (kin-openapi
  middleware in test mode).

### 5.2 `upgrade_tests/` (799 lines)
`UPGRADE_PATHS = [("v0.3.0","HEAD")]` (`test_upgrade.py:21-23`); 3 tests (`:30, :150, :238`): retain/recall/reflect,
documents and bank profile survive "old server writes → new server migrates and reads". `VersionRunner`
(`version_runner.py:33-160`) does `git clone --depth 1 --branch <tag>` + `uv venv` + install, runs
`<venv>/bin/hindsight-api` with `DATABASE_URL`, `LLM_*`, `SKIP_LLM_VERIFICATION=true`; DB = pg0 instance
`hindsight-upgrade-test:5560` (`conftest.py:36-50`). Real LLM required (`llm_config`, `conftest.py:90-120`).
Command: `cd hindsight-dev && uv sync --frozen --extra test && uv run pytest upgrade_tests/ -v --tb=short`
(`test.yml:5629-5651`). **Reuse pattern, not code**: the port's "shared DB / rollback" gate is exactly this shape —
(a) Python 1.3.0 writes → Go reads (retain/recall/reflect/documents/profile); (b) Go writes → Python 1.3.0 reads
(rollback promise in the brief). Swap `VersionRunner` for two launchers (Python venv binary, Go binary). Go must
**not** run migrations on a 1.3.0 DB and must refuse to start on an unknown alembic revision (note 03).

### 5.3 Benchmarks (`benchmarks/`)
| Benchmark | Mode | Against Go? |
|---|---|---|
| `perf/system_perf.py` (2,747 lines; `./scripts/benchmarks/run-perf-test.sh [--scale tiny\|small\|medium\|large] [--suite retain\|recall] [--output F]`) | **in-process** (imports `hindsight_api.worker.poller`, `engine.consolidation`, … `:458-1383`), MockLLM + pg0 | No (Python baseline only) |
| `perf/recall_perf.py` (1,516 lines) | `generate` in-process with mocked LLM, `benchmark --api-url URL` over HTTP (`:1-37`, `:1128-1188`) | **Yes**: generate the bank with Python into a DB, point Go at the same DB, compare recall latency (scales up to `very-large`; temporal-arm repro PR #1958) |
| `perf/retain_perf.py` (810) | HTTP retain of a file/dir (`:1-15`) | Yes (real LLM or replay) |
| `consolidation/consolidation_benchmark.py` (330), `obs/obs_benchmark.py` | in-process | No |
| `document_evolution/`, `multimodal_retain/` | HTTP (`runner.py:97-107`), LLM-judged, baseline_report.json committed | document_evolution: yes (real LLM + judge); multimodal: out of scope |
| `micro/*` (entity_resolver, token_counting, vector_serialization, …) | in-process micro-benchmarks | No; but they name the hot pure functions worth Go benchmarks |
| LoCoMo / LongMemEval | moved to AMB (README:15-30) | via `run-amb --api-url` (§4.3) |
`hindsight-dev/tests/` (10 files) test the dev tools themselves — irrelevant to the port.

## 6. hindsight-integration-tests
Covered in §3 (MCP e2e, base path, Hermes smoke).

## 7. hindsight-api-slim unit tests as executable spec (`reference/hindsight-api-slim/tests`)

**Counts**: 756 `test_*.py` files, **8,571 `def test_` functions** (`find . -name "test_*.py" | wc -l`;
`grep -rhE "^\s*(async )?def test_" --include="test_*.py" . | wc -l`). The brief's "~8600" is right.
They are white-box (import `hindsight_api.*`), so none runs against Go. Value = executable spec to transcribe into Go
table tests, plus golden data files to reuse directly.

**DB vs pure** (heuristic: file uses any of the fixtures `memory`, `memory_real_llm`, `memory_no_llm_verify`,
`api_client`, `pg0_db_url`, `fresh_db_url`, `db_url`, `embeddings`, `cross_encoder`): 324 files / 4,481 tests DB-backed
(the `memory` fixture is a real `MemoryEngine` on pg0 with `memory_llm_provider="mock"`, `conftest.py:721-748`; local
sentence-transformers embeddings/cross-encoder, skipped without the `local-ml` extra, `conftest.py:633-715`); 432
files / 4,090 tests without those fixtures (mostly pure functions, prompt assembly, provider transport with stubs).
Markers (`pyproject.toml:209-216`): `hs_llm_core`/`hs_llm_mat` (58 files; real LLM + judge), `oracle`, `integration`,
`slow`, `memory_backend_incompatible`. Default addopts `--timeout 300 -n 8 --dist loadgroup` (`pyproject.toml:208`);
CI shards 4 ways, `-m "not hs_llm_mat and not hs_llm_core" -n 6` (`test.yml:1816-1960`, line 1934).

**By subsystem** (filename buckets; first match wins, so approximate):

| Bucket | Files | Tests | Port relevance |
|---|---|---|---|
| providers (llm/embeddings/openai/anthropic/gemini/…) | 116 | 1,138 | keep only openai-compatible/anthropic/gemini/mock files; most are dropped providers |
| reflect / mental models / pages / directives | 60 | 851 | high (phase 5) |
| banks / documents / tags / memories | 53 | 649 | high (phase 1) |
| recall / search / rerank / fusion / temporal / graph / links | 69 | 647 | high (phase 3) |
| http / api / auth / tenant / extensions | 38 | 611 | medium (extensions mostly dropped) |
| retain / fact extraction / chunking | 63 | 548 | high (phase 2) |
| consolidation / observations | 59 | 475 | high (phase 4) |
| queue / worker / operations / webhooks / scheduler | 24 | 474 | high (phase 4, TLA+ inputs) |
| db / schema / migrations / vector / index | 36 | 396 | medium (no migration history in Go) |
| mcp | 10 | 373 | high (phase 5) |
| entities | 21 | 254 | high (phase 2) |
| config | 13 | 188 | medium |
| knowledge / attachments / files / parsers | 38 | 489 | skip (deferred) |
| transfer / export / import / admin | 12 | 141 | later |
| oracle | 10 | 125 | skip |
| other | 134 | 1,212 | triage |

**Best mined first (golden data / differential oracles that Go can consume directly):**
* `tests/data/query_analyzer_golden.json` — **2,538** `(reference datetime \x1f query) → [start,end] | null` cases
  (1,914 non-null), 6 reference datetimes, 276 Cyrillic + 402 Chinese + ~72 German keys (my count). Produced by
  `test_temporal_extraction.py:75-153` (regenerate with `HS_REGEN_GOLDEN=1`; inputs in `query_analyzer_corpus.py`,
  462 lines, `REFERENCE_DATE = 2026-08-12T14:30:45.123456`). → Go date parser gate: byte-equal on every non-Chinese
  key (drop the 402 zh keys as a recorded deviation).
* `tests/chunking_reference.py` (133 lines) — vendored langchain `RecursiveCharacterTextSplitter` oracle, verified
  byte-for-byte on 20,000 fuzzed docs (`:1-30`); with `test_chunking.py` (26), `test_chunking_matches_legacy.py` (6),
  `test_chunking_streams.py` (10), `test_batch_chunking.py` (17) → Go chunker differential fuzz target.
* `tests/entity_resolution_cases.jsonl` — 68 cases `{existing, mentions, expect, pins}` incl. Turkish dotted-İ
  lower-casing (line 3) → Go entity resolver table test as is.
* `tests/fixtures/locomo_conversation_sample.json` — LoCoMo sample for retain.
* Pure scoring/budget files: `test_combined_scoring.py` (41), `test_recall_budget_config.py` (26),
  `test_fact_budget_selection.py` (10), `test_fusion_cap.py` (6), `test_interleave_fusion.py` (5),
  `test_recall_min_score.py` (14), `test_recall_scoring_time.py` (6), `test_reranker_score_normalization.py` (9),
  `test_link_expansion_scoring.py` (3), `test_query_analyzer.py` (55), `test_multilingual_bm25.py` (31, BM25 off in prod
  but tsvector query building still matters), `test_consolidation_dedup.py` (37), `test_consolidation_retry_budget.py`
  (19), `test_prompt_brace_escape.py` (13), `test_prompt_timezone.py` (6), `test_reflect_prompt_builder.py` (28),
  `test_format_facts_for_prompt.py` (4), `test_delta_prompt_schema_parity.py` (6) → transcribe as Go table tests,
  and expose the same functions to the Python↔Go differential fuzzer (note 14 / brief level 4).
* Deterministic scripts: `consolidation_answers.py`, `reflect_script.py`, `consolidation_actions.py` — canned LLM
  answers the DB tests use with MockLLM; reusable as replay fixtures.

How upstream runs them: `cd hindsight-api-slim && uv run pytest tests/` (CLAUDE.md "API Server"); `-n 8` by default
uses pg0 per xdist worker (`conftest.py:258-362`). Linux without Docker: yes (CI is ubuntu-latest without services
for `test-api`); local-ml extra pulls torch (~2 GB) — skip it, the affected fixtures skip themselves.

## 8. Upstream dev conventions (root `CLAUDE.md`, `AGENTS.md`, CI)
* `AGENTS.md` is 3 lines: "See CLAUDE.md". `.python-version` = `3.11`.
* Package manager `uv` everywhere (`uv sync --frozen [--extra …]`, `uv run …`); each test package has its own
  `pyproject.toml` + `uv.lock`; system-tests depend on the client by **editable path**.
* Server start for dev/CI: `./scripts/dev/start-api.sh` = `source .env` then `uv run hindsight-api "$@"`
  (`scripts/dev/start-api.sh:1-21`). Health: `GET /health`.
* The server loads `.env` from cwd upwards with `override=True` (#2961, `system-tests server.py:335-344`) — every
  harness must run Python from a dir with an empty `.env`. Go should **not** copy this behaviour (or should, if
  familyclaw relies on it — check the systemd unit; recorded as an open question).
* Embedded Postgres = pg0 (`pg0-embedded` wheel, extra `embedded-db`); default dev DB when `DATABASE_URL` unset
  (CLAUDE.md "Common server settings"). No Docker anywhere in system-tests/client/upgrade CI jobs.
* Testing policy (CLAUDE.md "Testing"): deterministic mechanics via MockLLM/pure tests; model behaviour via real LLM +
  LLM-as-judge (`hs_llm_core`), judge defaults to Gemini; user-facing capabilities need a system-tests story.
* Specs/clients: `./scripts/generate-openapi.sh` → `hindsight-docs/static/openapi.json`;
  `./scripts/generate-clients.sh` regenerates Python/TS/Rust/Go (openapi-generator 7.10 per
  `generate_openapi.py:16-31`; the Go client is the one the brief plans to reuse).

## 9. Asset matrix (command, prereqs, runtime, flakiness, cloud-without-Docker)

`URL` = the server under test (Go or Python). "Cloud" = Linux sandbox with network, no Docker.

| Asset | Exact command against an external server | Prereqs | Runtime | Flakiness | Cloud w/o Docker | Ladder level / phase |
|---|---|---|---|---|---|---|
| system-tests (501 items) | not URL-driven: copy to `harness/systest/`, set `HINDSIGHT_SYSTEST_SERVER_CMD` / `_WORKER_CMD`, then `uv run pytest tests -v` (§1.5) | uv, Python 3.11, pg0 wheel (or PG 18 + pgvector), Go binary, client editable | CI budget 20 min incl. installs; pytest wall time **unmeasured** | low; timing-sensitive stories (33, 100, holds) | **yes** (CI is ubuntu-latest, no services) | L3, phases 4–5 (subsets earlier) |
| Python client live (43) | `cd hindsight-clients/python && uv sync --frozen --extra test && HINDSIGHT_API_URL=URL uv run pytest tests/test_main_operations.py tests/test_attachment_download.py -v` | LLM (real/replay/mock) + embeddings on the server | minutes (LLM-bound) | medium with real LLM | yes | L2, phase 1 (CRUD) → 3 |
| Python client mocked (162) | same, other files | none | <1 min | none | yes | not a server test |
| TS client (157, ≈24 live) | `cd hindsight-clients/typescript && npm ci && npm run build && HINDSIGHT_API_URL=URL npm test` | Node, npm | minutes | medium | yes | L2 |
| Go client (15 live) | `cd hindsight-clients/go && HINDSIGHT_API_URL=URL go test -v -tags=integration` | Go | minutes | medium | yes | L2 |
| Rust client (1 live) | `cd hindsight-clients/rust && HINDSIGHT_API_URL=URL cargo test --lib` | Rust toolchain | minutes (compile) | low | yes | L2 |
| MCP e2e (4) | `cd hindsight-integration-tests && HINDSIGHT_API_URL=URL uv run pytest tests/test_mcp_e2e.py -v` | `mcp` Python SDK; LLM for `retain` | <1 min + retain | low (≥8/10 concurrency threshold) | yes | L2, phase 5 |
| base-path test (4) | swap `uv run --directory … hindsight-api` (`test_base_path_deployment.py:89-99`) | Docker for 1 of 4 | minutes | low | 3 of 4 | optional |
| OpenAPI compat | `cd hindsight-dev && uv run check-openapi-compatibility hindsight-docs/static/openapi.json go-openapi.json` + full structural diff | spec from Go (`GET /openapi.json`) | seconds | none | yes | L1, phase 1 |
| upgrade-style shared-DB test | pattern of `hindsight-dev/upgrade_tests` with Python-1.3.0 and Go launchers | LLM, pg0 | ~minutes | medium | yes | phase 1 gate "opens familyclaw DB as is" + rollback |
| recall capability eval (19) | `HINDSIGHT_EVAL_LLM_PROVIDER=none HINDSIGHT_EVAL_LLM_MODEL=none uv run pytest evals/recall --full -k test_recall --api-url URL` | Go document-import endpoint **or** seed via Python on shared DB; embeddings | minutes | low (frozen archives) | yes | L8, phase 3 |
| BEIR SciFact | `HINDSIGHT_EVAL_LLM_PROVIDER=none HINDSIGHT_EVAL_LLM_MODEL=none uv run pytest tests evals/recall -k benchmark_beir --api-url URL --retrieval-output out.json` | Go bank import or shared-DB seed; embeddings key for the remote embedder | ~2.5 min (README) | **bimodal in Python** (nDCG@10 0.874/0.887) | yes | L8, phase 3/6 |
| judged evals | `GEMINI_API_KEY=… uv run pytest evals/<op> --full --api-url URL --output run.json`; `uv run eval-table a.json b.json` | LLM on server, Gemini judge, LLM-trace API in Go | tens of minutes+, paid | high (rates) | yes (keys) | L8, phase 6 |
| AMB LoCoMo / LongMemEval | `uv run run-amb --dataset locomo --split locomo10 --api-url URL --amb-ref <sha>` | GitHub access, Python 3.12, `GEMINI_API_KEY`, server LLM | long, paid (unmeasured) | high (rates) | yes | L8, phase 6 |
| recall_perf | `uv run python hindsight-dev/benchmarks/perf/recall_perf.py generate --bank-id B --scale small` (Python, in-process) then `… benchmark --bank-id B --query "…" --iterations 5 --api-url URL` | shared DB | minutes | latency noise | yes | perf, phase 3/6 |
| api-slim unit tests | not runnable against Go; transcribe | — | — | — | — | L4 inputs |

## 10. Go-side work implied (packages, est LOC)

Server-side requirements that these assets impose (beyond the feature port itself):
1. Read all `HINDSIGHT_API_*` names listed in §1.2 and the per-story variants in §1.4, incl. numbered failover
   (`LLM_1_*`, `RERANKER_1_*`), `WORKER_POLL_INTERVAL_MS`, `WORKER_MAX_RETRIES`, `WORKER_TASK_RETRY_BACKOFF_SECONDS`,
   `WORKER_ENABLED`, `DATABASE_SCHEMA`, `WEBHOOK_ALLOWED_HOSTS`, `BANK_STATS_CACHE_TTL_SECONDS`,
   `MAINTENANCE_START_JITTER_SECONDS`, `CONSOLIDATION_RECONCILE_INTERVAL_SECONDS`, `RECENCY_ALPHA`,
   `EMBEDDINGS_OPENAI_DIMENSIONS`, `SKIP_LLM_VERIFICATION`; accept-and-ignore typesafe/KB variables.
2. Vector width from config at schema bootstrap (384 in system tests, 1536 in prod).
3. Cohere-style reranker client (`siliconflow`) + `rrf` "reranker" failover, or rank-order stories get re-baselined.
4. Tool calls through response schemas exactly as `providers/tools_via_schema.py` (``Call `name` now`` wording).
5. Connection probe `Say 'ok'` (`openai_compatible_llm.py:1142`, `anthropic_llm.py:308`) unless
   `SKIP_LLM_VERIFICATION=true`.
6. `hindsight-worker` equivalent (`serve --http-host --http-port` for a worker-only process) and graceful SIGTERM.
7. `pg0://` URL handling or a documented harness substitution (note 03 §4).
8. `mock` LLM provider ported 1:1 (brief) — makes client/MCP/upgrade tests keyless.
9. Document/bank import (at least) before the recall/BEIR evals can target Go directly; LLM-trace endpoints before
   judged consolidation evals.

Harness packages (complementing note 14's `cmd/hsrun`, `cmd/hsreplay`, `cmd/hsdump`):

| Package / dir | Responsibility | Est. LOC |
|---|---|---|
| `harness/systest/` (Python, copied from upstream at the pinned SHA) | system-tests with a launcher shim: `server.py` patched to read `HINDSIGHT_SYSTEST_{SERVER,WORKER,ADMIN}_CMD`; `skip_go.txt` (story ids + reason → deviations.md); optional request-body JSONL logger in the stub for Python-vs-Go wire diff | ~150 Python changed lines + skip list |
| `harness/clients/run.sh` | runs the 4 client suites' live subsets against `URL` with JUnit output | ~120 sh |
| `cmd/hsopenapi` (Go) | fetch Go spec, canonicalise, structural diff vs upstream openapi.json with allowlist; also runs upstream `check-openapi-compatibility` | ~400 |
| `cmd/hsupgrade` or pytest copy of `upgrade_tests` | Python→Go and Go→Python shared-DB round trips | ~300 Python |
| `internal/testdata/golden/` + Go tests | `query_analyzer_golden.json` (minus zh), `entity_resolution_cases.jsonl`, chunking fuzz via vendored `chunking_reference.py` run as a Python oracle | ~600 Go test code |
| `harness/evals/` scripts | wrappers for recall/BEIR/AMB with pinned refs, N-run stats and Python baseline storage | ~250 sh/Python |

## 11. Risks and open questions

**Risks**
* (high) **System tests ≠ equivalence.** Substring rules let a Go prompt drift and still pass. Mitigation: prompt byte
  diff (note 09) + stub request JSONL diff + record/replay (note 14).
* (high) **Lexical embeddings ignore Cyrillic/umlauts** (`lexical.py:39`): ru/de behaviour, the production language
  mix, is untested by the system suite. Mitigation: ru/de scenarios only in record/replay; optionally extend the
  harness copy's tokenizer with `\p{L}` (changes all vectors → only in the Go-port harness, both servers see the same).
* (medium) **Python extension classes** in 24 stories cannot load into Go. Mitigation: skip list; re-implement the
  tag-scope validator only if auth scoping is in scope.
* (medium) **Evals' data loading goes through transfer/import**, which the brief defers. Mitigation: seed through
  Python on a shared DB (also exercises the "same DB" promise) or pull bank import forward into phase 1–3.
* (medium) **BEIR baseline is bimodal and built on local models** Go will not have. Mitigation: re-baseline Python
  with the prod embedder and reranker-off, ≥5 runs each side, compare ranges.
* (medium) **AMB_REF = `main`** (unpinned external repo). Mitigation: always pass `--amb-ref <sha>`.
* (low) Client live tests assume a real LLM; with `mock` some reflect/structured-output asserts may fail
  (unverified) → use replay.
* (low) Timing-sensitive stories may break against a faster Go worker (poll-interval multiples, holds).

**Open questions**
* Real pytest wall time of the system suite on the Mac and in a Linux sandbox (run once on Python in phase 0).
* Does any production path (familyclaw systemd unit) rely on `.env` discovery with `override=True`?
* Is TypeSafe/decision-model and Anthropic WIF in scope? (decides 26 + 1 stories).
* Should Go serve upstream's openapi.json verbatim (embedded) or generate its own? Changes what gate 1 proves.
* Does the Hermes plugin 1.2.4 smoke (`test_hermes_embedded_smoke.py`) support `local_external` mode against a URL?

## 12. Claims checked
See the structured summary; commands used: `grep -rhE "^\s*(async )?def test_"` per directory; `uv run --frozen
pytest tests --collect-only -q` in `hindsight-system-tests` with `UV_PROJECT_ENVIRONMENT=/tmp/h13/systest-venv`
→ **501 tests collected** (495 functions + parametrize expansion); `json.load` on `hindsight-docs/static/openapi.json`
→ 103 paths / 132 ops / 235 schemas, OpenAPI 3.1.0, version 1.3.0; `find tests -name "test_*.py" | wc -l` → 756 in
api-slim; per-file fixture grep for the §1.4 table.
