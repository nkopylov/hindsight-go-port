# Phase 5 — Reflect, mental models, pages, directives, bank templates, MCP (Hindsight 1.3.0 → Go)

Status: planner's plan, 2026-12-03. Inputs: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12),
inputs/research-digest.md, notes `docs/research/01–17`. References like `06 §6.2` mean `docs/research/06-consolidation-reflect.md`,
section 6.2; `17 F6` is fact F6 from `docs/research/17-prod-facts.md`.

## 1. Goal and scope of the phase

Goal: the Go server executes everything that Python 1.3.0 layers on top of retain/recall/consolidation: the reflect agent, mental
models with their refresh pipeline, pages, directives, bank template import/export and the MCP server, so that
(a) every LLM request that Go sends on these paths is byte-equal (after JCS and UUID labels, 14 §7.3) to Python's request
on the same DB state; (b) the canonical dumps of the tables `mental_models`, `mental_model_history`,
`knowledge_pages`, `directives`, `async_operations` are equal after every scenario step; (c) the upstream black box —
system-tests, SDK tests and MCP e2e — is green to the same extent as on Python.

Reflect is the only part of the phase on the Hermes 1.2.4 prod path (`areflect`, budget `mid`; 06 §9; 15 §6), but in prod it
has never been called (17 F6). Mental models, pages, directives, templates and MCP are not on the prod path (06 §9; 02 §9;
17 F2: MCP is enabled, but the plugin does not use it). So the phase is split into three milestones, and only 5A is proposed to be done before
the phase-6 shadow (Appendix A, A1):

| Milestone | Contents | Why separate |
|---|---|---|
| 5A | tools-via-schema protocol, reflect prompts, presenter, reflect tools, agent loop, `reflect_async`, `POST /reflect` | Hermes prod path (D10) |
| 5B | structured doc, delta ops, retractions, mental models (CRUD, refresh, staleness, dry-run), pages, directives, bank templates | system-tests 30–39, 43, 54, 56, 116_page, 117 |
| 5C | MCP (39 tools, multi/single), reranker for system-tests, system-tests/SDK/MCP e2e runs | phase gate |

### 1.1 In scope

| Block | What exactly | Notes |
|---|---|---|
| Tool protocol | `call_with_tools` (ladder: 2 corrections × 2 attempts, resample on `OutputTooLong`, text without a call on `JSONDecodeError`), `tools_via_schema`: `_closed`, `response_schema` (NAMED / `next_call` with `anyOf`), `turn_request`, `as_text_messages` (the `## Functions` block via `json.dumps(indent=1, ensure_ascii=False)`, `Result of \`name\``, merging of user turns), `calls_from_reply`, `reply_violation`, `SchemaFormat` | 08 §2.5, §2.6; 09 §2.3 |
| Reflect prompts | F.TOOLS, F.AGENT_USER, F.DIRECTIVES, F.DONE_REQ, F.FINAL_SYS/USER, F.CLAIMS_SYS/USER, F.REDUCE_USER, F.MM_CONTEXT, F.STRUCT_OUT_SYS/USER, F.TRIM (text/document + re-ask), F.LOOP strings, F.TOOLDEFS with schema "surgery" (markdown, language, directives, `answer_ready`), `_with_cited_handles` | 09 §2.3, §6; 06 §6.2, §8.1 |
| Delta prompts | M.DELTA_SYS/USER, M.RETRACT_SYS/USER, token fitting `_fit_structured_delta_prompt_parts`, M.CORRECTION, M.UNREACHABLE (`repr()` of a string) | 09 §2.4 |
| Reflect agent | the loop `_run_reflect_agent_inner` (forced steps `search_mental_models?` → `search_observations?` → `recall?`, `tool_choice`, iteration limit 5/10/20 with the last iteration under `done`, context compaction, argument ceiling, parallel tools with output in call order, `answer_ready`/`answer_found`, `_SEARCH_FIRST_ERROR`, made-up tools, unique call ids, release of forcing by fresh MMs), `_finish`/`done` (alias enum, re-ask on an empty answer and on document shape), forced synthesis (one call or map/reduce), rewriting for length, `drop_unseen_ids`, structured output (dynamic pydantic schema from the caller's schema), 300 s wall | 06 §6.1–6.2; 11 §2.9; 09 §2.3 |
| Reflect tools | `search_observations` (with a freshness counter), `recall`, `search_mental_models`, `read_mental_models`, `expand`; `_prune_nulls`, `_drop_unread_fields`; presenter (aliases `f/o/p/c`, `already_shown`, `compact_timestamp`, `resolve`/`resolve_text`) | 06 §6.4; 11 §2.9 item 9 |
| `reflect_async` | sanitization, `ensure_bank_profile` (automatic bank creation), option resolution (`None`-only), tool enabling, loading directives, `has_mental_models`, building `based_on` and hydrating evidence, mapping errors to HTTP (400/500/504) | 11 §2.9; 01 §4.5 |
| Structured doc | `StructuredDocument` v2, `slugify_heading`, `make_block_id` (sha1), `split_markdown` (`str.splitlines`, ATX, fences), `render_*`, `promote_embedded_headings`, `document_from_sections`, `canonical_document`, `structured_document_from_stored`, `model_dump_json` | 06 §7.1 |
| Delta ops and retractions | 8 operations, `parse_delta_operation_list`, `request_delta_operations` (re-ask, resend), `apply_operations`, `partition_retracted`, `prune_based_on`, `drop_inline_citations` (scanners instead of lookaround) | 06 §7.2–7.4 |
| Mental models | list/get/history/create (pinned insert, embedding `"{name} {content}"`)/update (dynamic SET, re-embedding under `FOR UPDATE`)/clear/delete, history trimming, staleness (single and batch), pause | 12 §2.1–2.2, §2.7–2.10 |
| Refresh | `_execute_mental_model_refresh` (DB time snapshot, full/delta with fallback reasons, retractions, watermark, siblings, delta branch, choice of one of 5 outcomes), `refresh_mental_model` (up to 3 redrafts, write, refusal and pause), `dry_run_refresh_mental_model` (`difflib.unified_diff`), `submit_async_refresh_mental_model` (dedup, `serialization_key`, upgrade to full, unparking), the worker task handler `_handle_refresh_mental_model` (deferral `_defer_refresh_within_min_interval` by `_resolve_min_refresh_interval`, error mapping and pause, `MentalModelRefreshError.retryable`, the refresh branch in `on_task_wall_timeout`), the `mental_model.refreshed` event | 12 §2.3–2.6, §6.4; 10 §2.20, §5.4–5.6; 07 §3; 16 §5 (`mental_model_refresh.py`, `operation_metadata.py`) |
| The "consolidation → MM refresh" chain | `_trigger_mental_model_refreshes` (consolidator.py:2608–2715): candidate SQL with `_MM_SCOPE_REACHES_UNTAGGED` / `tags && consolidated_tags` (same text, no `ORDER BY` — heap order), `compute_mental_model_is_stale` per candidate, submit `skip_if_in_flight` + `automatic`, skip when paused, swallowing exceptions per model; staleness interface for phase-4 cron discovery | 06 §2 item 9; phase-4 §1.2, P4.13; code (the notes do not describe it) |
| Reflect prompt preview | `POST …/prompts/preview` with `operation=reflect` (bank profile, active directives `list_directives(active_only=True, isolation_mode=True)`), closing phase-1 DV-14 | 11 §2.6; 09 §1; phase-1 P1.31, DV-14 |
| Pages | tree (folders `kf-`, pages `mm-`/`kp-`), `_merge_trigger`, bank lock, cycle check, `search_pages` (RRF k=60, norm 61; BM25 branch with `enable_text_search`), export (`page_markdown`), 8 deprecated alias routes | 12 §3; 16 §5; 01 §4.5 |
| Directives | CRUD, tag rules, order `priority DESC, created_at DESC, id DESC` | 12 §5; 06 §8.1 |
| Bank templates | manifest v1, `validate_bank_template` (error texts are API), `POST /import` (with `dry_run`), `GET /export`, applying `HINDSIGHT_API_DEFAULT_BANK_TEMPLATE` on bank creation | 06 §8.3; 01 §4.6; 11 §2.8 |
| MCP | `/mcp/` (multi, 39 tools) and `/mcp/{bank}/` (single, 36), streamable HTTP, stateful by default and `MCP_STATELESS`, legacy token and API-key auth, GET probe, `Accept` fix, bank aliases, 7 renamed tools, `MCP_ENABLED_TOOLS`, the bank's `mcp_enabled_tools`, `MCP_INSTRUCTIONS`, bank instructions on `initialize`, lax argument coercion, two result encoders, audit | 02 §1–§9 |
| Reranker for system-tests | Cohere-compatible `/rerank` (`siliconflow`, `cohere`), failover chain → `rrf` | 05 §5.4; 13 §1.2; phase-3 §1.2 (A7) |
| Gates | system-tests (the `in_scope` items from `scope.yaml`, P5.31), SDK tests py/ts/go/rust (live part), `test_mcp_e2e.py`, the phase's replay scenarios | 13 §1–§3 |

### 1.2 Out of scope

- Decision model / System One (`typesafe`, `hindsight`, `cloudflare`): orchestrated reflect (06 §6.3), delta gate
  (12 §2.5), `_prune_reflect_evidence`. What remains is the `internal/decision` interface with a null implementation: all consumers
  take the "no model" branch (06 §8.2). In prod the provider is `none` (17 F2).
- Knowledge banks: the 10 MCP KB tools are hidden (as with `ENABLE_KB=false`), `/mcp/kb/{bank}/` is not served,
  `kb_images` = 0, reflect's `include_documents` is always `False` (02 §3; 11 §2.9 item 9; D9).
- The MCP extension (`MCP_EXTENSION`), `OperationValidator.filter_mcp_tools`, template pre-authorization by the validator
  (02 §5 item 4; 11 §2.8). The call sites stay as stub interfaces.
- `reflect/observations.py` (dead code, 06 §6.4), `DELTA_SYSTEM_PROMPT`, the think path (`search/think_utils.py`,
  except `build_disposition_description`) (09 §2.3).
- The page index outside Postgres (`_index_page`, `reconcile_page_index` etc. — no-op on PG), vchord `search_vector`
  (12 §1, §2.7).
- Consolidation, the queue, the scheduler, `refresh_cron`, webhook delivery — phase 4. Phase 4 explicitly hands phase 5 the execution of
  `refresh_mental_model`, `mental_model.refreshed` and `_trigger_mental_model_refreshes` (phase-4 §1.2, DV4-13), so
  they are in scope of this phase: P5.19 (task handler) and P5.19b (chain), plugged into phase 4's extension points.
- Transfer, admin backup/restore/reembed, attachments (D9; 12 §7–§8).
- Observation tree (`GET …/observations/tree`, 06 §4.4) — phase 4 by default; if it did not do it, task
  P5.34 is here (system-test 102, 2 tests).

## 2. Preconditions

From phase 0 (phase-0-harness.md):
1. `hsrun`/`hsreplay`/`hsdump`, profiles `exact`/`exact-mock`, UUID labels in keys and responses (14 §7.3), waiting for
   "quiet" (no requests in the proxy for 300 ms and no active `async_operations`) — needed before every reflect, because
   the `pending_consolidation` counter ends up in the `search_observations` result (06 §6.1 item 8).
2. Prompts in `prompts/` (manifest + sha256 lock), including `prompts/reflect/tools/*.json` (dumps of `get_reflect_tools`
   over all flag combinations) and MCP texts (`_EDIT_DOC`, `_INVALIDATE_DOC`) (P0.10).
3. Golden prompt renders `testdata/prompts/golden/**` with pinned clocks, including F.* and M.* (P0.11; 09 §5.2).
4. Golden schemas `testdata/schemas/**`: `done` with aliases, delta/retraction ops, MCP `tools/list` multi/single with
   `ENABLE_KB=false` on the prod versions fastmcp 4.2.6 / mcp 2.3.0 → `testdata/mcp/kb-off/**` (P0.12; 17 F1).
5. The Python oracle `pyoracle` (P0.13) and a copy of system-tests `harness/systest/` with a launch shim and a stub request
   body logger; the baseline `baselines/python-1.3.0/systest.json` (501 items) and `systest-requests.jsonl.zst` (P0.18).
6. Scenario S20 (reflect ×2, budget `mid`) recorded on a real model (P0.14, P0.19).

From phase 1: `internal/pyfmt` (`Format`, `EscapeForPrompt`, `Repr`, `SplitLines`, `Strip`, code-point slices,
`isoformat`, `strftime`), `internal/pyjson` (modes `indent=1/2/None`, `ensure_ascii` True/False, `default=str`,
pydantic `to_json`/`model_dump_json`), `internal/pyre`, `internal/pyiso` (`fromisoformat` 3.12), `internal/tokenizer`,
`internal/ids`; from phase 0: `internal/clock`; the HTTP skeleton (router, binder with golden 422, `apiresp`); `internal/banks` (lazy
creation with the default-template hook), `internal/configresolver`, `internal/tags`, `internal/operations`,
`internal/stats` (including `reflect_freshness`), `/tags?source=mental_models`; queuing a refresh when
cited facts are deleted (`_submit_refreshes_for_retracted_grounding`, phase-1 §4.5); the tools `httpdiff`, `specdiff`.

From phase 2: `internal/llm` (wrapper, errors, re-ask, semaphore), `internal/llm/openaicompat` (soft/strict
`json_schema`), `internal/llm/jsonschema` (golden schemas, strict conversion), `internal/llm/jsonparse`,
`internal/llm/mock` (including the `call_with_tools` MockLLM), `internal/embeddings` (`input_type="query"`),
`internal/llmtrace`, `internal/difflib` (`SequenceMatcher`), a minimal worker.

From phase 3: `recall.Recall(ctx, Request, Options)` with the reflect options (`_connection_budget=1`, `_quiet`, fact types,
`include_entities`, `include_chunks`, `include_source_facts`, `created_after/before`) (phase-3 §1.1), `internal/tags`
fuzzy resolution.
Phase-3 debt (answer to Q4, P3-D15): the `trace=true` payload (`SearchTracer.finalize()`/`SearchTrace`, phase details) was not
ported — `internal/recall/trace` writes only phase timings and log lines. Porting the payload, removing the `trace` key
from `harness/recall/volatile.yaml` and closing P3-D15 are in this phase (check P3.20: `recall-compare --filter trace=true`).

From phase 4: the queue and the worker with all task types (the dispatcher knows the `refresh_mental_model` type and calls
a stub interface, DV4-13), `on_task_wall_timeout` with a registration point for a callback per task type,
the scheduler (`mental_models_with_cron`, staleness via an interface), the call site of the "consolidation → MM" chain in
consolidation (without MMs — 0), webhook delivery of any event type through the outbox, queue invariants I1–I9. The implementations
behind these interfaces are tasks P5.19 and P5.19b, not preconditions.

Checked by task P5.0. If something is missing, the phase-5 task that depends on it stays open; phase 5 does not
silently finish other packages (except the explicitly listed "if not done in phase N" tasks P5.30 and P5.34).

## 3. Go packages and line estimate

Production Go without tests. Shared packages of phases 0–2 (`pyfmt`, `pyjson`, `pyre`, `pyiso`, `tokenizer`, `clock`, `llm/*`)
are not counted, except for the listed additions. The notes' factor: Go ≈ 1.3–1.5 × Python code lines minus prompt
texts (06 §10).

| Package | Responsibility | Python sources | Go LOC | Basis |
|---|---|---|---|---|
| `internal/llm/toolschema` | `tools_via_schema` + the `CallWithTools` ladder in the wrapper | providers/tools_via_schema.py (418), llm_wrapper.py:1599–1742 | 600 | 08 §2.5, §2.6, §16 (450) + ladder ≈150 |
| `internal/llm/jsonschema` (add.) | dynamic `StructuredResponse` schema from the caller's schema (nested models, `list[T]`, `Optional` with `None`, pydantic titles) | reflect/agent.py:313–355 | 250 | estimate from code; D4 exception (Appendix A, A3) |
| `internal/prompts/reflect` | F.TOOLS, agent user, directives section/reminder, disposition, final system/user, done request, claims/reduce, `split_context_history`, structured output, trim, loop strings, MM refresh context | reflect/prompts.py:31–1214, agent.py (prompt parts), think_utils.py:15–50 | 900 | 09 §7 |
| `internal/prompts/reflect/tools` | built-in JSON tool definitions, markdown/language/directives/`answer_ready` surgery, `_with_cited_handles` | reflect/tools_schema.py | 300 | 09 §7 |
| `internal/prompts/delta` | delta/retraction user prompts, token fitting, correction prompts | reflect/prompts.py:1419–1827, delta_ops.py:418–498 | 350 | 09 §7 |
| `internal/doc` | structured doc, split/render, delta ops parse/validate/apply, retractions (scanners) | reflect/structured_doc.py (264 code), delta_ops.py (505), retractions.py (111) | 1 300 | 06 §10 |
| `internal/reflect` | `Reflect` (orchestration, options, tool closures, directives, `based_on`), agent loop, `_finish`, forced synthesis, rewriting for length, structured output, errors | memory_engine.py:16232–17008, reflect/agent.py (1851 code), reflect/models.py (133) | 3 600 | 06 §10 (11 §3 "800" is a subset of this same row) |
| `internal/reflect/present` | aliases, `present/resolve/resolve_text/drop_unseen_ids`, `compact_timestamp`, `_prune_nulls`, `_drop_unread_fields` | reflect/presentation.py (131), tools.py:85–128 | 350 | 06 §10 |
| `internal/reflect/tools` | tool bodies on top of recall/MM/expand; JSON results via `pyjson` | reflect/tools.py (520), tools_schema.py (353, without definitions) | 1 000 | 06 §10 |
| `internal/decision` | interface + null implementation | decision_model.py | 80 | 06 §8.2, §10 |
| `internal/mentalmodels` | CRUD, row mapping and detail levels, history and trimming, clear/delete, embedding text, pinned insert | ME 17806–18084, 18310–18498, 20108–20783, 22122–22195 | 1 400 | 12 §10 |
| `internal/mentalmodels/refresh` | the §2.3 pipeline, watermark, siblings, delta branch, outcome choice, redrafts, refusal and pause, dry-run, submit | ME 18500–20106, 20560–20622, 25019–25270 + helpers 2117–2477 | 2 400 | 12 §10 (2 200) + submit share 12 §10 (≈200) |
| `internal/mentalmodels/refresh` (task handler) | `_handle_refresh_mental_model`, min-interval deferral, error mapping, wall callback | ME 4939–5199, 5499–5550 | 250 | 10 §2.20, §5.4–5.6 |
| `internal/mentalmodels/autorefresh` | `_trigger_mental_model_refreshes` + staleness interface for cron | consolidator.py:2605–2715 | 200 | estimate from code (≈110 Python lines) |
| `internal/prompts/preview` (reflect share) | the `operation=reflect` branch | prompt_preview.py (reflect), ME 13907–13968 | 120 | 11 §2.6 |
| `internal/mentalmodels/staleness` | is_stale (single/batch) | ME 21866–22120 | 200 | 12 §10 (300) minus the phase-1 part |
| `internal/mentalmodels/refreshtypes` | refresh enums and models, field order of `model_dump(mode="json")` | mental_model_refresh.py (379) | 200 | 16 §5 |
| `internal/difflib` (add.) | `unified_diff(lineterm="")` for dry-run | CPython difflib | 120 | 12 §1 (20013–20106) |
| `internal/pages` (+`markdown`) | tree, trigger, lock, cycle, RRF search, export, markdown render | ME 20785–21864, page_markdown.py (192) | 1 430 | 12 §10 (1 300) + 16 §5 (130) |
| `internal/directives` | CRUD and tag rules | ME 22385–22780 | 350 | 12 §10 |
| `internal/banktemplate` | manifest models, validation, apply/export, default template | bank_templates.py (684 code) | 900 | 06 §8.3, §10 |
| `internal/httpapi/handlers` (phase-5 share) | reflect (1), mental models (9), pages (8 + 8 aliases), directives (5), import/export (2) | api/http.py:5793–7392, 8393–8571 | 1 200 | 01 §7 (4 500 for 102 handlers ≈ 44 per handler) |
| `internal/mcp/{server,catalog,args,tools}` | HTTP wrapper + go-sdk, golden catalog, lax arguments, 39 handlers, two encoders | mcp_tools.py (≈4 800 without KB), api/mcp.py (714) | 2 750 | 02 §10 (3 050 minus phase-1 `pyjson`) |
| `internal/rerank/cohere` (+ failover) | Cohere-compatible `/rerank`, `MultiCrossEncoder` → `rrf` | cross_encoder.py:767–857, 1031–1070, 2171 | 400 | 05 §5.4 (estimate from code) |
| **Total production** | | | **≈ 20 800** | |
| `internal/observationtree` (conditional, P5.34) | TF-IDF clustering for `/observations/tree` | observation_tree.py (444 code) | 650 | 06 §10 |
| Go tests | goldens, fuzz drivers, rapid, PG integration tests, ported MCP tests, refresh outcome table | | ≈ 8 800 | 02 §10 (3 500), 11 §3 (share 2 500), the rest proportional |
| Python tools | oracle registrations, stub scenario runbooks, golden generators | `tools/pyoracle/*`, `harness/scripted/*` | ≈ 800 | |

### 3.1 Effort re-estimate

The source document: phase 5 = 0.5–1 week. The notes refute this three times:

1. 06 §0 and §12 R8: "Phase 5 reflect/MM/pages/MCP: 0.5–1 week → ~9k Go LOC on the prod path alone; 3–4 weeks
   realistic". But 06 §10 counts consolidation in its "≈11–13k" (≈4 300 lines, that is phase 4), and does not count MCP, HTTP handlers,
   prompts, templates and the pages from 12.
2. The sum over the packages above is ≈20.8k lines of production plus ≈8.8k of tests, i.e. more than phase 2 in production code
   (phase-2-retain.md §3: 21.1k including providers). For comparison, the source estimate of the whole port is 70–100k.
3. The "495 system-tests" gate is unreachable by definition: ≈117 functions are outside the port's scope (13 §1.4, file
   tagging; the exact set of items is fixed by `scope.yaml`, see §5 G5.6), and the rest also test phases 1–4 —
   their failures will surface here and will require fixing other phases' code.

The sum of the tasks in section 4: **≈ 61 agent-days sequentially** (40 tasks of 0.5–3 days; without the conditional P5.30 and P5.34 ≈ 58).
The tracks are largely independent: 5A (protocol, prompts, presenter, agent), 5B (doc, MM, pages, directives, templates)
and 5C-MCP meet only in the gate tasks (MCP handlers are written against the engine interface with fakes and wait for
the real MM/pages only in P5.29). The 5A scenarios use MMs and directives created through Go, so 5A includes
P5.7, P5.16 and P5.17. Critical path P5.0 → P5.2 → P5.4 → P5.17 → P5.11 → P5.12 → P5.13 → P5.14 →
P5.18 → P5.19 → P5.20 → P5.22/P5.29 → P5.31 → P5.32 → P5.35 ≈ **27 agent-days** (the branch P5.1 → P5.3 → P5.10 reaches P5.11 with ≈0.5 day of slack, P5.8 runs in parallel with P5.10–P5.11);
with three parallel sessions, accounting for task queueing, ≈ 29–31 days, i.e. **≈ 6–6.5 calendar weeks**
(agent-day ≈ calendar day of one session). One session — ≈ 12 weeks. The source 0.5–1 week is underestimated 6–12 times;
the "3–4 weeks" from 06 is underestimated about 1.6 times, because it does not count MCP, HTTP, templates and the system-tests run.

Milestone 5A (reflect prod path) on its own: P5.0–P5.4 (without P5.0b), P5.7, P5.8, P5.10–P5.15, P5.15m, P5.16, P5.17 ≈ 22 agent-days, critical
path ≈ 14.5 (P5.0 → P5.2 → P5.4 → P5.17 → P5.11 → P5.12 → P5.13 → P5.14 → P5.15) — ≈ 3 calendar weeks with two
sessions.

## 4. Tasks

### 4.0 Common conventions

- Format: `P5.k — title` [dependencies] [CLOUD-OK | MAC-ONLY, agent-days]; then input (note §), output,
  check (command + criterion). One task = one autonomous session; a task is closed only with a green check.
- Oracle: `go test -tags oracle ./<pkg> -run TestOracle -oracle.n=<N>` — the Go implementation against the Python function via
  `pyoracle` (P0.13), criterion "0 mismatches" (string bytes, float64 bits, error classes and texts). Python errors
  are compared as the pair `(exception type, str(e))`, unless §6 records otherwise.
- Replay: `hsrun run --server {python|go} --profile exact --mode replay --scenario <id> --out runs/<server>/<id>` and
  `hsrun compare runs/python/<id> runs/go/<id>`; green = `misses.jsonl` is empty, the dump diff is empty, the responses are equal per
  14 §8.4 (score-ordered lists — order of labels, tolerance 1e-9; groups of equal score — multisets). Only
  the fields listed in the `volatile`/`float_tol`/`excluded` lists of the dump policy (P0.6, P0.21) and in §6 of this phase are masked (`tool_trace[].duration_ms`,
  `started_at_ms`, `llm_trace[]` timings, `reflect_response.duration_ms`). Strict replay allows no misses
  "by deviation": the error texts Python inserts into requests (pydantic `loc: msg`, `json.JSONDecodeError`
  in M.CORRECTION `What failed: {error}`) must match for every class that appears in at least one cassette
  or stub log; `scripts/p5/correction-classes.sh` scans all cassettes `testdata/cassettes/**` and
  `systest-requests.jsonl.zst` for correction prompts and fails if a class is not covered by the P5.5/P5.21 table.
- The `prod` profile (normal concurrency) never compares request keys: both servers talk to the
  deterministic stub as to a live upstream (`hsreplay` in pass-through/record mode, without strict misses);
  what is compared is invariants, the set of operation outcomes and the multiset of fired stub steps
  (step anchor + tool name). Strict replay is only for the `exact`/`exact-mock` profiles.
- **Scripted upstream (new in phase 5).** The reflect and refresh paths that a real model does not take on demand
  (compaction, map/reduce, made-up tool, empty `done`, invalid delta ops) are recorded against
  a deterministic stub: `harness/scripted/` runs the `stub_server` from system-tests separately with a runbook per
  scenario (rules by `steps.py` anchors and substrings, 13 §1.3); `hsreplay record --upstream http://127.0.0.1:<stub>`
  writes a cassette with Python, Go replays it in strict mode. No keys needed — CLOUD-OK. Cassettes with a real model
  (MAC-ONLY or CLOUD-OK with a secret key) stay for the "natural" paths.
- Forbidden: `encoding/json` and `map[string]any` for bytes that go into a prompt or into MCP text (only `pyjson`);
  `regexp` for patterns with lookaround (scanners or `pyre`); `time.Now`/`uuid.New` outside `internal/clock|ids`
  (phase-1 linter); unsorted map iteration where the order is visible.

### 4.1 Track 0 — entering the phase

**P5.0 — Preflight check and re-capture of the phase goldens** [—] [CLOUD-OK, 0.5]
- Input: §2; 17 F1 (fastmcp 4.2.6, pydantic 2.14.4 in prod).
- Output: `scripts/p5/preflight.sh`; report `runs/p5/preflight.json`.
- Check: `scripts/p5/preflight.sh` → exit 0: the gates of phases 1–4 are green per their `gate-summary.json`;
  `$REF_PY -I tools/prompts/extract.py --check`, `render_goldens.py --check`, `tools/schemas/dump_schemas.py --check`
  are green; `testdata/mcp/kb-off/` (P0.12) has `tools/list` multi/single for fastmcp 4.2.6 and
  variants with `MCP_INSTRUCTIONS`/`MCP_ENABLED_TOOLS`; tool count 39/36; `prompts/reflect/tools/` has all
  flag combinations from 09 §2.3 (F.TOOLDEFS); the phase-4 interfaces for refresh (dispatcher, wall callback,
  call site in consolidation, staleness for cron) exist. Anything missing goes to the report and to a P0.12 re-capture, not around it.

**P5.0b — MCP behaviour on the prod freeze (fastmcp 4.2.6 / mcp 2.3.0)** [P5.0] [CLOUD-OK, 1]
- Input: 02 §1–§8 (captured on 3.4.11 / 1.30.0), `02-mcp-goldens/calls-edge-cases.sse.txt`; 17 F1; P0.12/C4.
- Output: `tools/mcpcapture/edge_cases.py` — the corpus of edge cases from 02 through the real `MCPMiddleware` on the
  prod-freeze venv (unknown/renamed/hidden tool, validation error, tool error, string
  arguments with coercion, GET probe, no `Accept`, 401 bodies, protocol version negotiation, SSE frames, bank
  instructions on `initialize`) → `testdata/mcp/kb-off/edge-cases/*.wire`; diff against `02-mcp-goldens` in
  `runs/p5/mcp-prodfreeze-diff.md`; a run of api-slim `tests/test_mcp_*.py` (47831d5) on the same venv →
  `runs/p5/mcp-unit-prodfreeze.xml`, the list of tests failing on the prod freeze — `testdata/mcp/unit-prodfreeze-fail.txt`.
- Check: the script twice → byte-identical files; every mismatch with 02 is marked "changes P5.24/P5.25/P5.26" or
  "no effect"; P5.24–P5.28 take expectations only from these goldens and do not port the tests from the failing list.

**P5.1 — Scripted upstream and phase cassettes** [P5.0] [CLOUD-OK, 1.75]
- Input: 13 §1.3 (stub, runbook, anchors), 14 §7.3, 06 §11 item 2, 12 §11 item 1.
- Output: `harness/scripted/run_stub.py` (the stub from `harness/systest` run separately, port/runbook from arguments),
  `harness/scripted/rulebooks/{R01..R21,M01..M16}.py`, scenarios `corpus/p5/*.yaml`, cassettes
  `testdata/cassettes/p5/<id>/` with Python. Reflect scenarios: R01 low/observations only; R02 mid with MMs, fresh MMs
  release the forcing (`_FRESH_PAGES_GUIDANCE`); R03 high, `expand`, `read_mental_models`; R04 two directives
  with different priority → `directive_compliance`; R05 `answer_ready` with `answer_found=false` before recall; R06 `answer_ready`
  before search → `_SEARCH_FIRST_ERROR`; R07 made-up tool and repeated ids; R08 format violation → the re-ask
  ladder; R09 compaction (small `REFLECT_MAX_CONTEXT_TOKENS`) → synthesis in one call; R10 map/reduce; R11 no `done` and
  empty `done` → re-ask and synthesis; R12 rewriting for length; R13 structured output with nested objects and
  arrays; R14 hitting the iteration limit (low = 5); R15 LLM error → retry in place, context overflow → synthesis;
  R16 query embedding failure inside a tool → `ReflectToolExecutionError` (500); R17 tags/tag_groups/fuzzy, `fact_types` without observations; R18 `llm_output_language`; R19 mission with `{x}`/`{{y}}` and
  a non-neutral disposition; R20 reflect on a non-existent bank (automatic creation without a default template; the variant with
`DEFAULT_BANK_TEMPLATE` is in M14, milestone 5B); R21
  `pending_consolidation` > 0 (auto consolidation off). MM/pages: M01 create → full → `content_written`; M02
  repeat → `content_unchanged` and `content_preserved_no_new_facts`; M03 new memory → delta → `content_written`;
  M04 all ops skipped → `delta_ops_all_skipped`; M05 invalid ops → correction, then unreachable-correction
  (`repr`); M06 deleted cited fact → retraction; M07 empty candidate → refusal, history row, pause,
  automatic submit → `{"paused": true}`; M08 `source_query_changed` and `no_baseline_content`; M09 dry-run with
  diff; M10 refresh with `response_schema`; M11 history trimming; M12 pages (folders, 409, cycle, move, search with BM25 and
  without, export, subtree deletion); M13 directives CRUD; M14 template import (`dry_run`, apply, repeat),
  export, default template (bank creation and reflect on a non-existent bank); M15 `refresh_after_consolidation`
  through consolidation (several MMs with different tags, one paused, one in flight) + webhook `mental_model.refreshed`;
  M16 automatic refresh within `min_refresh_interval` → deferral with `next_retry_at` (interval from the trigger and from
  the bank, a string number), LLM error → pause, transient error → no pause, refresh wall at stage `.queued` → no
  pause.
- Check: `hsrun repeat --runs 2 --server python --profile exact --mode replay --scenario 'p5/*'` — both runs
  give identical dumps and 0 misses; `jq` over the stub log: every runbook fired, not a single `no_stub_rule`; for
  every R*/M* the Python log has the expected branch (by step anchor and marker in `runs/python/<id>/trace.jsonl`).

**P5.2 — Oracle registrations for the phase's pure functions** [P5.0] [CLOUD-OK, 1.25]
- Input: 06 §11 item 1; 12 §11 item 2; 02 §6; 16 §5 (`page_markdown`).
- Output: `tools/pyoracle/registry/p5.py` — calls to Python functions: `tools_via_schema.*`, `presentation.*`,
  `_resolve_tool_arg_ceiling`, `_with_cited_handles`, `_count_messages_tokens`, `split_context_history`,
  `structured_doc.*`, `delta_ops.parse_delta_operation_list/apply_operations/_correction_prompt/
  _unreachable_correction_prompt`, `retractions.*`, `_drop_ids_from_text`, `_is_context_overflow_error`,
  `_merge_trigger`, `_resolve_refresh_tag_filtering`, `page_markdown.*`, `_page_snippet`, page RRF, the
  `StructuredResponse` schema generator, `mcp_tools.build_content_dict`, the `_make_tools_tolerant` argument conversion;
  pure ME helpers from 10 §6: `_count_retrieved_facts`, `_summarize_refresh_tool_calls`, `_operation_details`,
  `_delta_failure_reason`, `_scope_mental_model_trigger`, `_mental_model_stale_scope`, `_page_rows_in_tag_scope`,
  `_prune_page_rows`, `_page_tree_sort_key`, `_resolve_min_refresh_interval` (run by P5.17–P5.20);
  the `json.JSONDecodeError` texts for P5.5 come from the phase-2 `jsonparse` oracle;
  random input generators (Unicode, `\r`, `\x1c`, U+2028, fences, tables, empty sections).
- Check: `$REF_PY -I tools/pyoracle/selftest.py --registry p5` → all functions respond; 10 000 calls per function
  without a protocol failure.

### 4.2 Track A (milestone 5A) — protocol, prompts, reflect

**P5.3 — `internal/llm/toolschema` and `CallWithTools`** [P5.0, P5.1, P5.2] [CLOUD-OK, 1.5]
- Input: 08 §2.5, §2.6; 09 §6 item 4, item 19.
- Output: `_closed` (optional → `anyOf [..., null]`, `additionalProperties:false`, `reason` last),
  `ResponseSchema`, `TurnRequest` (`purpose = description.split(". ")[0].strip().rstrip(".")`), `AsTextMessages`,
  `CallsFromReply` (ids via `internal/ids`), `ReplyViolation`; the ladder in `internal/llm` (2 corrections × 2 attempts,
  resample on `OutputTooLong`, `JSONDecodeError` → text without a call, `strict_schema` true by default); a route in
  MockLLM.
- Check: `go test -tags oracle ./internal/llm/toolschema -run TestOracle -oracle.n=100000` → 0 mismatches;
  `go test ./internal/llm -run TestCallWithToolsGolden` — request bodies are JCS-equal to the goldens from cassettes R01, R08
  (including re-ask) for the providers openrouter soft/strict and mock.

**P5.4 — `internal/doc`: structured document** [P5.2] [CLOUD-OK, 1.5]
- Input: 06 §7.1 (read `promote_embedded_headings`, `document_from_sections`, `canonical_document`,
  `structured_document_from_stored` line by line — 06 §7.1 notes that they were not read); 09 §8 (golden
  `model_dump_json`).
- Output: models with an `extra=forbid` check, `SlugifyHeading`, `MakeUniqueID`, `MakeBlockID` (sha1), `SplitMarkdown`
  (via `pyfmt.SplitLines`), `RenderSection/RenderDocument`, `PromoteEmbeddedHeadings`, `DocumentFromSections`
  (`DocumentSectionsInvalidError` with per-field errors), `CanonicalDocument`, `FromStored`, `ModelDumpJSON`.
- Check: `go test -tags oracle ./internal/doc -run 'TestOracle/(Split|Render|Canonical|FromSections|Promote|Dump)'
  -oracle.n=1000000` → 0 mismatches; rapid: `render(split(render(d))) == render(d)` for valid `d`.

**P5.5 — `internal/doc`: delta operations** [P5.4] [CLOUD-OK, 2.25]
- Input: 06 §7.2; 09 §2.4, §6 item 7, item 14; the `DeltaOperationList` schema from `testdata/schemas/**` (P0.12).
- Output: 8 operations; `ParseDeltaOperationList` (object/array/text, `_extract_balanced_json_object`,
  phase-2 `jsonparse`, an extra key → error, any invalid operation rejects the whole reply); a table of
  pydantic error texts `loc: msg` for the error classes that actually occur (captured from Python by the generator in P5.2),
  and the message forms of `json.JSONDecodeError` (`Expecting value: line 1 column 1 (char 0)` etc., from the phase-2
  `jsonparse` oracle);
  `ApplyOperations` (id reservation, `resolve_section_anchor`, skips with reasons, merging of table rows,
  `promote_embedded_headings`); `RequestDeltaOperations` (re-ask via `reask_messages`, correction or
  unreachable-correction, retry on `OutputTooLong`).
- Check: `go test -tags oracle ./internal/doc -run 'TestOracle/(ParseDelta|Apply|Correction|Unreachable)'
  -oracle.n=1000000` → 0 mismatches (document, `applied`, `skipped`, prompt texts); the tables from
  `tests/test_delta_ops*.py` (13 §7) are ported — all green; `scripts/p5/correction-classes.sh` (§4.0) is green — every
  error class from the cassettes and stub logs is covered; uncovered classes that are not in any cassette are listed in §6
  (P5-D6).

**P5.6 — `internal/doc`: retractions** [P5.4] [CLOUD-OK, 1]
- Input: 06 §7.3, §7.4.
- Output: `BasedOnFactIDs`, `PartitionRetracted`, `PruneBasedOn`, `DropInlineCitations` — ~10 substitutions of
  `_drop_ids_from_text` as hand-written scanners with Python semantics of `\w` (Unicode), `IGNORECASE`, `MULTILINE`, NUL placeholders.
- Check: `go test -tags oracle ./internal/doc -run 'TestOracle/(Retract|DropIds)' -oracle.n=1000000` → 0
  mismatches on inputs with Cyrillic, umlauts, `\r\n`, repeated ids, ids in brackets/lists.

**P5.7 — `page_markdown`, refresh types, refresh operation metadata** [P5.2] [CLOUD-OK, 0.75]
- Input: 16 §5 (`page_markdown.py`, `mental_model_refresh.py`, `operation_metadata.py`).
- Output: `internal/pages/markdown` (`PageType`, frontmatter with escaping, `RenderDocument`, `RenderIndex`,
  `RenderLog`), `internal/mentalmodels/refreshtypes` (string enums, models with the field order of
  `model_dump(mode="json")`), `RefreshMentalModelOutcomeMetadata` (`outcome` is omitted when `None`,
  `failure_reason` is written as `null`).
- Check: `go test -tags oracle ./internal/pages/markdown ./internal/mentalmodels/refreshtypes -run TestOracle
  -oracle.n=100000` → 0 mismatches (markdown and JSON bytes).

**P5.8 — `internal/prompts/reflect` and tool definitions** [P5.3] [CLOUD-OK, 2]
- Input: 09 §2.3, §3, §6 (all 19 items); 06 §6.2, §8.1; `prompts/reflect/**`.
- Output: builders for F.TOOLS (conditional sections, empty strings as list elements, clocks from `internal/clock` with
  minute precision, `str.title()` precomputed), F.AGENT_USER, F.DIRECTIVES/reminder, F.DONE_REQ (+document
  shape, length, language), F.FINAL_SYS (`.format` via `pyfmt.Format` with `EscapeForPrompt`)/F.FINAL_USER (token
  budget, history newest first), F.CLAIMS_*, F.REDUCE_USER, F.MM_CONTEXT (full/delta), F.STRUCT_OUT_*, F.TRIM,
  loop strings; `GetReflectTools(flags)` (a copy of the golden JSON + surgery preserving key order),
  `WithCitedHandles` (alias enum, `maxItems`, required), `done` with directives (`directive_compliance`).
- Check: `go test ./internal/prompts/reflect/... -run Golden` — 100% of the F.* and F.TOOLDEFS cases from
  `testdata/prompts/golden/**` byte for byte; `go test -tags oracle ./internal/prompts/reflect -run
  'TestOracle/(CitedHandles|SplitHistory|CountTokens)' -oracle.n=100000` → 0 mismatches; fuzzing of the free slots
  (mission, context, directives, language) against the P0.11 render server — 1e5 cases, 0 mismatches, including `{`, `}`,
  `{{`, `{{{c}}}` (the error class matches).

**P5.9 — `internal/prompts/delta`** [P5.4, P5.8] [CLOUD-OK, 1]
- Input: 09 §2.4, §6 item 7, item 8, item 13.
- Output: M.DELTA_USER (facts `- [{type}:{id}] …`, document and output budget hints, a truncation note,
  fitting `_fit_structured_delta_prompt_parts` via `tokenizer.Truncate`), M.RETRACT_USER; system prompts are
  constants from `prompts/`.
- Check: `go test ./internal/prompts/delta -run Golden` — 100% of M.* byte for byte, including the cases where the
  budget kicks in (EXCEEDED, ≥80%, truncation); `-tags oracle -run TestOracle/Fit -oracle.n=100000` → 0 mismatches.

**P5.10 — `internal/reflect/present`** [P5.3] [CLOUD-OK, 1]
- Input: 06 §6.4; 09 §6 item 5.
- Output: the `f/o/p/c` alias table with counters, `already_shown` by `(list, id, has content)`, `Present`,
  `Resolve` (except `query`/`reason`), `ResolveText` (`_ALIAS_IN_TEXT_RE` as a scanner), `DropUnseenIDs`
  (`[unverified id]`), `CompactTimestamp` (`%Y-%m-%d %H:%M` in the bank's tz), `PruneNulls`, `DropUnreadFields`
  (`truncate_context_for_prompt`).
- Check: `go test -tags oracle ./internal/reflect/present -run TestOracle -oracle.n=1000000` → 0 mismatches
  on call sequences (the presenter state is compared after every step).

**P5.11 — `internal/reflect/tools`** [P5.1, P5.10, P5.16, P5.17] [CLOUD-OK, 2]
- Input: 06 §6.4; 11 §2.9 items 9–11; 12 §2.1 (MM reads); phase-3 internal recall API.
- Output: `SearchObservations` (`freshness ∈ {up_to_date, slightly_stale(<10), stale}`, `source_facts` only when
  `reflect_source_facts_max_tokens != -1`), `Recall` (chunks with the `mentioned_at` of the first fact), `SearchMentalModels`
  (query embedding, full pages up to 16000 tokens, `exclude_ids`), `ReadMentalModels`, `Expand`,
  `ReturnedMemories`; JSON output `pyjson.Dumps(default=str, ensure_ascii=False)`.
- Check: `HS_PG_URL=… go test -tags 'oracle integration' ./internal/reflect/tools -run TestOracleOnSnapshot` —
  on the DB snapshot after R02/R03 (the stub's lexical embeddings, width 384; MMs and directives created through the Go routes of
  P5.16/P5.17) the output of every tool for 200 queries is byte-equal to Python (`pyoracle` calls `tool_*` on the same
  DB); both sides take query embeddings from the same stub; `pyoracle` runs under the same `FAKETIME` file,
  the Go side with `internal/clock` pinned to it (recency in `_recall_scoring_now`, 14 §2 class C).

**P5.12 — Agent loop** [P5.1, P5.8, P5.11] [CLOUD-OK, 2]
- Input: 06 §6.2 (items 1–11); 09 §2.3; 14 §8 (parallel tools, 16 none — 14 §4.1 row 8).
- Output: `internal/reflect/agent.go`: iterations, `forced_sequence` and `forced_steps_done` (grows only on a call),
  `tool_choice` (named/required/recall when absent), last iteration → `_finish`, compaction
  (`_COMPACTED_TOOL_RESULT`, `_count_messages_tokens`), `call_ceiling = clamp(1000, 16000, …)`, retrying the LLM call in
  place and context overflow, `errgroup` with results written by call index, handling of `answer_ready`,
  made-up names, `_unique_tool_call_ids`, release of forcing, `context_history`, cancellation.
- Check: `go test ./internal/reflect -run TestAgentTable` (transition table from 06 §6.2 "Termination summary",
  on MockLLM scenarios); `scripts/p5/replay.sh R01 R02 R03 R05 R06 R07 R08 R14 R15` → `hsrun compare` green for each
  (0 misses = every LLM request byte for byte).

**P5.13 — `_finish`, synthesis, length, structured output** [P5.12, P5.4, P5.16] [CLOUD-OK, 2]
- Input: 06 §6.2 (`_finish`, `_forced_final_synthesis`, `_process_done_tool`); 09 §2.3 (F.FINAL_*, F.CLAIMS_*,
  F.REDUCE, F.TRIM, F.STRUCT_OUT); reflect/agent.py:288–420 (dynamic model).
- Output: `_ask_for_done` (only after a tool result), re-ask on an empty answer and on document shape,
  `ForcedFinalSynthesis` (`split_context_history`; map calls `final_map_{i}` in parallel with output by index,
  temp 0; reduce), `ProcessDoneTool` (markdown → `SplitMarkdown` + `RenderDocument`), `RewriteToLengthBudget`,
  `DropUnseenIDs`, `_cited_ids`, `GenerateStructuredOutput` with the `StructuredResponse` schema builder in
  `internal/llm/jsonschema` (nested models → `$defs`, `Optional` → `anyOf null` + `default: null`, titles
  `Title Case`), a prompt with `json.dumps(response_schema, indent=2, ensure_ascii=False)` in the request's key order.
- Check: `go test -tags oracle ./internal/llm/jsonschema -run TestOracle/StructuredResponse -oracle.n=100000`
  (random caller schemas: types × nesting ≤ 3 × required × names with `_`/digits) → 0 mismatches;
  `scripts/p5/replay.sh R04 R09 R10 R11 R12 R13 R18 R19` → all `hsrun compare` green.

**P5.14 — `Reflect` (orchestration) and `POST /reflect`** [P5.13] [CLOUD-OK, 1.5]
- Input: 11 §2.9 (items 1–16); 06 §6.1; 01 §4.2 (`ReflectRequest`, default budget `low`), §4.5 (handler,
  errors 400/500/504, `include.facts`, `include.tool_calls`), §1.3 (cancellation on disconnect).
- Output: `internal/reflect/reflect.go` (sanitization, `ensure_bank_profile`, `int()` truncation of the iteration limit,
  `None`-only options, tool enabling, directives, `has_mental_models` over all rows, a context with the deadline
  `reflect_wall_timeout` and the `TimeoutError` text, `based_on` in the key order world/experience/opinion/observation/
  mental-models/directives, hydration in one read, LLM choice for refresh); the handler and response models in pydantic
  field order; `response_schema` validation via a port of `engine/structured_output.validate_response_schema` →
  422 with Python's text (01 §4.2).
- Check: `scripts/p5/replay.sh R16 R17 R20 R21 S20` → green; `tools/httpdiff --corpus testdata/http/reflect.jsonl`
  (valid/invalid bodies, budget outside the enum, empty query, `include` absent/null/value, non-existent bank,
  invalid `response_schema` for every branch of `validate_response_schema`)
  → 0 differences in statuses and bodies (with timing masks); `harness/systest` stories 40, 41, 44, 45_reflect_length_budget,
  46, 47_expanded_source_provenance, 47_reflect_disconnect, 48_reflect_native_tool_calls → pass where they pass on
  Python.

**P5.14b — Prompt preview for reflect** [P5.8, P5.16] [CLOUD-OK, 0.5]
- Input: 11 §2.6 (`preview_prompt`, reflect branch: bank profile + `list_directives(active_only=True,
  isolation_mode=True)`); `engine/prompt_preview.py` (read it — the notes did not); phase-1 P1.31, DV-14.
- Output: the `operation=reflect` branch in `internal/prompts/preview` and in the `POST …/prompts/preview` route; DV-14 is closed
  for reflect (the row in `docs/deviations.md` is updated).
- Check: `tools/previewcapture` (P1.31) — Python's golden responses for reflect (mission/disposition/directives/language)
  equal Go byte for byte; `tools/httpdiff --corpus testdata/http/preview-reflect.jsonl` → 0 differences.

**P5.15 — Milestone 5A gate: reflect on natural cassettes (public part)** [P5.14] [CLOUD-OK with a secret key
(otherwise MAC-ONLY), 1]
- Input: S20 (P0.19); 06 §11 item 2; 17 F6.
- Output: cassettes N02 (reflect mid with MMs and directives on synthetic data), N03 (refresh full + delta, used in P5.22);
  `scripts/gates/phase5a.sh`.
- Check: `scripts/gates/phase5a.sh` → exit 0: all R* cassettes and S20/N02 replay on Go with 0 misses and an empty
  diff; `make lint` and `go test -race` over `./internal/{llm,prompts,reflect,doc}/...` and the packages they import
  (not `./...`: tracks B/C run in parallel) are green; a recording cost report (tokens, $) in `runs/p5/recording-cost.json`.

**P5.15m — Milestone 5A gate: private cassette** [P5.15] [MAC-ONLY, 0.5]
- Output: cassette N04 (reflect ru/de on the private `family` bank, local only, not in git).
- Check: `scripts/gates/phase5a.sh --private` → exit 0, N04 replays on Go with 0 misses and an empty diff.
- Fact (2026-12-10): `--private` adds gate G5.3p (`--only G5.3p` — only it). The scenario
  `corpus/private/family/N04-family-reflect-ru-de.yaml` is written by `harness/familyclaw/reflect_scenario.py` (the `family` bank
  is rebuilt as in F02 from the archive's retain operations, then reflect ru `mid` and de `low`); recording —
  `scripts/p5/record-private.sh --fetch` (a fresh read-only copy via `familyclaw-copy.sh --fetch` with
  `FC_FETCH_DUMP`, deleted at the end; profile `exact`, OpenRouter, ceiling ledger+$0.30), cassette
  `recordings/private/family/p5/`.

### 4.3 Track B (milestone 5B) — directives, mental models, refresh, pages, templates

**P5.16 — `internal/directives` and routes** [P5.0] [CLOUD-OK, 1]
- Input: 12 §5; 06 §8.1; 01 §4.5 (`tags` alias, `tags_match ∈ {any, all, exact}`, `active_only`, `limit` ≥1 with
  clipping at 1000), §4.3 (priority range → 422).
- Output: `List` (untagged ones always apply, `isolation_mode`, `active_only`, order `priority DESC,
  created_at DESC, id DESC`), `Get` (UUID check), `Create` (`_check_directive_priority`, `_ensure_bank_exists`,
  id — DB default; check `gen_random_uuid()` in the phase-1 DDL — 12 Q), `Update` (dynamic SET +
  `updated_at=now()`), `Delete`; 5 handlers.
- Check: `tools/httpdiff --corpus testdata/http/directives.jsonl` → 0 differences; `HS_PG_URL=… go test -tags
  'oracle integration' ./internal/directives -run TestOracleList` — on a seeded DB (directives with mixed tags,
  priority, equal `created_at`, `is_active`) the id lists (with order) from Go and Python `list_directives` match for
  500 filter combinations (SQL text is not compared, 12 §2.7 item 4); `scripts/p5/replay.sh M13` is green.

**P5.17 — `internal/mentalmodels`: CRUD, history, staleness** [P5.4, P5.7] [CLOUD-OK, 2]
- Input: 12 §2.1, §2.2, §2.7–2.10, §1 (lines 17806–18084, 18310–18498, 20108–20783, 22122–22195); 01 §4.5
  (default detail: list `metadata`, GET `full`; `exclude_pages` and the deprecated `exclude_knowledge_pages`).
- Output: `List` (COUNT, then a page `ORDER BY last_refreshed_at DESC, id DESC`, NULLs first — no re-sorting
  in Go), `Get` (outside the tag scope = none; `is_stale` with `full`; `based_on` attachments — empty, D9), `History`
  (`changed_at DESC, id DESC`, refusal row fields), `Create` (`mm-{hex}`, 409 text, embedding `"{name} {content}"`,
  `canonical_document`, `description=' '`, default template on bank creation), `Update` (dynamic SET,
  `_merge_trigger`, re-embedding under `FOR UPDATE`, history on content change), `Clear` (embedding
  `"{name} "`), `Delete`, history trimming by kind, `ComputeIsStale`/`ComputeAreStale`, `_MM_REFRESH_PAUSED_SQL`;
  7 handlers (without refresh and dry-run).
- Check: `go test -tags oracle ./internal/mentalmodels -run
  'TestOracle/(ScopeTrigger|StaleScope|PageRowsInTagScope)' -oracle.n=100000` → 0 mismatches;
  `tools/httpdiff --corpus testdata/http/mental-models.jsonl` on the DB after M01–M03 (recorded by Python) →
  0 differences; `HS_PG_URL=… go test -tags integration ./internal/mentalmodels -run 'TestHistoryTrim|TestUpdateRace'`
  (two history inserts in one transaction are trimmed by `id`; a concurrent rename + content edit
  gives a re-embedding as in 12 §2.7 item 3); system-test 37 passes where it passes on Python.

**P5.18 — Refresh core: `ExecuteRefresh` as a pure function over ports** [P5.5, P5.6, P5.9, P5.14, P5.17] [CLOUD-OK, 2.5]
- Input: 12 §2.3 (items 1–12), §2.4, §2.5 (only the "no model" branch); 16 §5 (outcome and reason enums); 09 §2.4.
- Output: `internal/mentalmodels/refresh/execute.go` — `ExecuteRefresh(ctx, deps, mm, trigger, forcedMode,
  rejection) (RefreshRun, error)`, where `deps` are interfaces (store, reflect, LLM, clock); trigger parsing with
  defaults; delta eligibility (`no_baseline_content`, `source_query_changed`); retractions (postpone while
  consolidation is unfinished, `grounding_gone`); `_resolve_refresh_tag_filtering`; `exclude_ids` sorted;
  the `SELECT current_timestamp` snapshot; `newest_memory_updated_at`; `_siblings_are_a_source`; reflect with
  `answer_as_document`; merging of `based_on` (read ME:19100–19300 and pin the order, 12 Q);
  the delta branch (`doc_max_tokens`, budget `max(2048, int(1.5·…))`, unsay → `drop_inline_citations` → `prune_based_on`,
  `delta_ops_all_skipped`, `delta_ops_failed`, passing through transient/rate-limit); outcome choice strictly in the order of 12 §2.3
  item 11; diagnostics payload (`duration_ms` from monotonic clocks — masked).
- Check: `go test ./internal/mentalmodels/refresh -run TestOutcomeTable` — a table of ≥ 40 rows (each outcome ×
  each fallback reason × delta/full × presence of sources/siblings/retractions) on fake ports; the expected values
  are written in Go from 12 §2.3 item 11 (without a Python harness with a fake asyncpg — it costs more than the task itself), and parity with Python
  is proven DB-backed: every table row with an outcome or a fallback reason has a scenario from M01–M11/M16, and
  `scripts/p5/refresh-coverage.sh` checks that every outcome and reason appeared identically in the `result_metadata` of the Python
  cassettes and in the Go dumps; `go test -tags oracle ./internal/mentalmodels/refresh -run
  'TestOracle/(MergeTrigger|TagFiltering|Watermark|CountRetrieved|SummarizeToolCalls|OperationDetails|DeltaFailureReason)'
  -oracle.n=100000` → 0 mismatches.

**P5.19 — Refresh orchestration, submit, dry-run, worker task** [P5.18] [CLOUD-OK, 2.5]
- Input: 12 §2.6, §2.8, §2.10, §6.4, §1 (20013–20106 dry-run); 07 §3 (`refresh_mental_model`: dedup,
  `serialization_key`, 300 s wall without waiting for the LLM permit), §4.1, line 354; 10 §2.20, §5.4–5.6
  (`_handle_refresh_mental_model` ME:5044–5199, `on_task_wall_timeout` ME:5499–5550); 14 §2 class C (ME:5034);
  16 §5 (`operation_metadata`); 07 §7 (the `mental_model.refreshed` event).
- Output: `Refresh` (up to 3 redrafts, without a validator — one pass; refusal → `_record_mental_model_refresh_failure`
  with a pause for non-transient; `keep_trace`; structured output; `_preserve_and_fail`; a successful write via `Update`
  with watermark/`refresh_completed`/`full_refresh_completed`), `DryRun` (`difflib.UnifiedDiff(fromfile="current",
  tofile="preview", lineterm="")`, `would_persist`), `SubmitRefresh` (provider `none` → `LLMNotAvailableError`,
  pause → `{"paused": true}`, `dedupe_in_flight_payload_key`, `_upgrade_queued_refresh_to_full` — as in Python, without
  locking, `_clear_refresh_park`), the task handler in the phase-4 worker dispatcher with outcome metadata:
  for `_automatic` — `_defer_refresh_within_min_interval` (`SELECT last_refreshed_at, trigger`, interval
  `_resolve_min_refresh_interval`: `trigger.min_refresh_interval_seconds`, otherwise the bank's
  `mental_model_min_refresh_interval_seconds`, `int()` truncation, numeric strings accepted; comparison with
  `internal/clock`, not `time.Now`) → `DeferOperation(due, msg)`; errors: `MentalModelRefreshError` → refusal
  metadata and re-raise (`retryable` feeds `_is_non_retryable_task_error`), `OperationCancelledError` /
  `ProviderRateLimitResetError` → re-raise, others → `(refresh_failed_error, unexpected_error)` +
  `_record_mental_model_refresh_failure(pause_automatic = not is_transient_remote_error(e))`; a `None` result →
  `ValueError` with Python's text; a refresh callback for phase 4's `on_task_wall_timeout`
  (`pause_automatic = not stage.endswith((".backoff", ".queued"))` + refusal webhook), registered in the dispatcher;
  routes `POST …/refresh` (ValueError → 404) and `…/dry-run-refresh`; `internal/difflib.UnifiedDiff`.
- Check: `go test -tags oracle ./internal/difflib -run TestOracle/UnifiedDiff -oracle.n=100000` → 0
  mismatches; `go test -tags oracle ./internal/mentalmodels/refresh -run TestOracle/MinRefreshInterval
  -oracle.n=100000` → 0 mismatches; `scripts/p5/replay.sh M01 M02 M03 M04 M05 M06 M07 M08 M09 M10 M11 M16` → all
  `hsrun compare` green
  (compared: `mental_models` in full, `mental_model_history`, `reflect_response` minus timings,
  `async_operations` including `result_metadata`); system-tests 30, 31, 32, 33, 34, 39, 116_page_unsays, 117 — pass where
  they pass on Python.

**P5.19b — The "consolidation → MM refresh" chain** [P5.17, P5.19] [CLOUD-OK, 1]
- Input: consolidator.py:2600–2715 (`_MM_SCOPE_REACHES_UNTAGGED`, `_trigger_mental_model_refreshes` — read it
  line by line, the notes describe it in one line: 06 §2 item 9); phase-4 §1.2, P4.13 (the call site in consolidation and
  the staleness interface for cron discovery); 12 §2.10 (`compute_mental_model_is_stale`).
- Output: `internal/mentalmodels/autorefresh` — candidate SQL with literally the same text (no `ORDER BY`, so the
  submit order = heap order, as in Python), tag prefilter (`_MM_SCOPE_REACHES_UNTAGGED` against
  `tags && consolidated_tags`), `ComputeIsStale` per candidate, skipping paused models, `SubmitRefresh` with
  `skip_if_in_flight` + `automatic`, swallowing exceptions per model with a log, the counter
  `stats["mental_models_refreshed"]`; an implementation of the staleness interface for phase-4 cron; the
  `mental_model.refreshed` event goes through the phase-4 outbox.
- Check: `scripts/p5/replay.sh M15` is green (the `async_operations` dump with submit order, webhooks); system-tests
  31 and 64b — pass where they pass on Python; `HS_PG_URL=… go test -tags integration ./internal/mentalmodels/autorefresh`
  (tags/no tags/`tag_groups`, pause, a model in flight, an exception in one model does not interrupt the others);
  port of `test_consolidation.py::TestMentalModelRefreshAfterConsolidation::test_mental_model_with_trigger_is_refreshed_after_consolidation`
  (the `port` row in `docs/port/upstream-tests-phase4.tsv`, handed over from P4.22b) on the `internal/consolidation` harness
  (`newStack`) — `ported`.

**P5.20 — `internal/pages`** [P5.7, P5.17, P5.19] [CLOUD-OK, 2]
- Input: 12 §3.1–3.4, §1 (20785–21864); 01 §4.5 (409 text, `q` min_length 1, `limit` with clipping at 50, export
  `PageBundleResponse`, 8 alias routes, the `_page_tag_filter` dependency in `Depends()`); 16 §5.
- Output: `PAGE_DEFAULT_TRIGGER` + `_merge_trigger` with the bank's `page_default_trigger`; `CreateFolder` (`kf-`),
  `CreatePage` (one transaction: `_ensure_bank_exists` → `_kp_lock_bank` → parent check → insert MM → insert
  `knowledge_pages`, `uq_kp_folder_pagename` → 409) + queuing a refresh; `ListNodes` (sorting in Go by
  `(sort_order is None, sort_order or 0, name or "")`, prune, staleness); `GetPage`; `SearchPages` (`limit`
  clamp [1,50], `fetch = min(max(limit·4, 40), 200)`, the vector arm, the BM25 arm with `enable_text_search`, RRF k=60 /
  norm 61, tie-break — check the SQL, `_page_snippet` `[:280].strip()` / `EMPTY_PAGE_NOTICE`); `UpdateNode`
  (`KEEP_PARENT`, cycle check, nested MM `Update` in the same transaction); `DeleteNode` (DFS with visited);
  `Export`; 8 + 8 handlers.
- Check: `go test -tags oracle ./internal/pages -run 'TestOracle/(RRF|Snippet|Sort|TreeSortKey|PruneRows)'
  -oracle.n=100000` → 0
  mismatches; `scripts/p5/replay.sh M12` is green (dump of `knowledge_pages`, `mental_models`; search responses per
  14 §8.4); `tools/httpdiff --corpus testdata/http/pages.jsonl` (including aliases and the export byte for byte) → 0 differences;
  system-tests 35, 36, 38 — pass where they pass on Python.

**P5.21 — `internal/banktemplate`, `/import`, `/export`** [P5.16, P5.17] [CLOUD-OK, 1.5]
- Input: 06 §8.3; 01 §4.6 (400 `Template schema validation failed: …`, `Template validation failed: …`, 409
  persist conflict, MM export with `detail="config"`); 11 §2.8 (`_apply_default_bank_template`,
  `projected_bank_overrides`, default-template errors are logged, not raised); 13 §7 (template tests in
  api-slim as the specification).
- Output: manifest models v`"1"`, `Validate` (error strings byte for byte; pydantic `ValidationError` texts via
  a table, as in P5.5), `Apply` (bank creation, config, upsert of MMs/directives by id/name), `Export`, the default-template
  hook in `internal/banks`.
- Check: `go test -tags oracle ./internal/banktemplate -run TestOracle/Validate -oracle.n=50000` (random
  manifests, including broken ones) → 0 mismatches in the error list; every 400 text from the corpus
  `testdata/http/templates.jsonl` is covered by the table (otherwise — a P5-D6 row only for classes outside the corpus);
  `scripts/p5/replay.sh M14` is green; system-tests 54, 56 — pass where they pass on Python.

**P5.22 — Milestone 5B gate** [P5.19, P5.19b, P5.20, P5.21] [CLOUD-OK, 2]
- Input: 12 §11, §6.1; 14 §8.4; 17 F4; N03 (P5.15).
- Output: `scripts/gates/phase5b.sh`; new invariants in `harness/sql/invariants/phase5.sql`: at most one `pending`
  refresh task per `mental_model_id`; the number of history rows of each kind ≤ the config limit; the page tree is acyclic;
  page → MM of the same bank; MMs with `subtype='pinned'` have `description=' '`. Before being included in the gate, every new or
  extended invariant (including "exactly one semantic self-link on a non-observation unit", 17 F4)
  is run on Python: the system-tests DB from P0.18, the Python runs of P5.1, a Python run in the `prod` profile
  (`runs/p5/invariants-python.json`). An invariant that is red on Python is relaxed in the gate and becomes a fix
  candidate (D12). Question 12 §6.1 (double insert on concurrent refresh submit) — an attempt to reproduce it on
  Python with two parallel `POST …/refresh`; the result is row F-P5-9.
- Check: `scripts/gates/phase5b.sh` → exit 0: M01–M16 and N03 are green in `hsrun compare`; the p5 and phase 0–4 invariants
  are empty after every step; `runs/p5/invariants-python.json` exists and every gate invariant is empty on Python;
  `go test -race ./internal/mentalmodels/... ./internal/pages/...` is green.

### 4.4 Track C (milestone 5C) — MCP

**P5.23 — `internal/mcp/catalog`** [P5.0b] [CLOUD-OK, 1]
- Input: 02 §3, §4, §5; `testdata/mcp/kb-off/**` (fastmcp 4.2.6, `ENABLE_KB=false`; P0.12, P5.0b).
- Output: `//go:embed` of the multi/single catalogs (`json.RawMessage` per tool with the original key order), registration
  order, the read-only/destructive/unaudited sets, the map of 7 renames, the single-bank set, the global
  allowlist (canonicalization of old names), appending `"\n\nAdditional instructions: " + strip(text)` to the descriptions of
  `retain` and `recall`; a coverage test: the fields of each tool's Go argument struct = the golden `properties`
  (names, required, defaults).
- Check: `go test ./internal/mcp/catalog` — for the profiles {default, `MCP_INSTRUCTIONS`, `MCP_ENABLED_TOOLS`}
  the serialized list equals the golden as parsed JSON with ordered arrays; the coverage test is green for 39
  tools.

**P5.24 — `internal/mcp/args`** [P5.23] [CLOUD-OK, 1.5]
- Input: 02 §6 (lax coercions, JSON string → array/object, dropping unknown keys, clipping limits at 1000/100,
  `MentalModelTriggerInput` with `extra=forbid`), §3 (`build_content_dict`, `_validate_mental_model_inputs`);
  phase-1 `internal/pyiso`; the prod-freeze mismatches from `runs/p5/mcp-prodfreeze-diff.md` (P5.0b) take priority
  over 02; the oracle runs on the prod-freeze venv.
- Output: an argument decoder per tool schema; check pydantic's bool set on Python (02 §6 "not probed") before
  implementing; validation errors → `isError: true` with our own text (P5-D9).
- Check: `go test -tags oracle ./internal/mcp/args -run TestOracle -oracle.n=200000` — accept/reject and
  the normalized value match Python (`TypeAdapter` of the tool function after `_make_tools_tolerant`), 0
  mismatches; `test_mcp_string_coercion.py` (36) ported — green.

**P5.25 — `internal/mcp/server`** [P5.23] [CLOUD-OK, 2]
- Input: 02 §1, §2, §5, §7a, §9; prod-freeze edge goldens `testdata/mcp/kb-off/edge-cases/` (P5.0b); go-sdk
  v1.9.x (low-level `AddTool`, `NewStreamableHTTPHandler`, receiving middleware).
- Output: an `http.Handler` as `MCPMiddleware` (prefix without 307, GET without a session → `200 {}`, `Bearer`, legacy
  `MCP_AUTH_TOKEN` with 401 bodies in `json.dumps` form, otherwise API-key `AuthenticateMCP`, multi/single route,
  `X-Bank-Id` → `HINDSIGHT_MCP_BANK_ID` → `default`, bank alias once at entry, `Accept` replacement, refusing
  `/mcp/kb/…`); two `*mcp.Server` with `SupportedProtocolVersions` = the list of the prod version mcp 2.3.0, `GetSessionID` →
  32 hex from `internal/ids`, `Stateless` from `MCP_STATELESS`; middleware: `tools/list` in catalog order with the
  `_tool_gate` gate by the session's bank and the bank's `mcp_enabled_tools`, `tools/call` for unknown/hidden/renamed
  (`Unknown tool: '<name>'`, `isError: true`), `initialize` with the bank's `instructions` on single; empty
  `prompts/list`, `resources/list`, `resources/templates/list`; call log and audit (`response.result` — P5-D8).
- Check: ported `test_mcp_routing.py` (19), `test_mcp_endpoint_routing.py` (8), `test_mcp_server_instructions.py`
  (8), `test_mcp_server_version.py` (1), 2–3 `mcp_enabled_tools` tests from `test_mcp_tool_filtering.py` — green;
  `tools/mcpdiff --only initialize,tools/list,unknown` against Python on one DB → 0 differences in parsed JSON
  (except the recorded P5-D1…P5-D4).

**P5.26 — `internal/mcp/tools`, part 1: memory, banks, documents, operations** [P5.24, P5.25] [CLOUD-OK, 2]
- Input: 02 §3 rows 1–6, 17–32, §6 (encoders: multi — `json.dumps(indent=2 | None, ensure_ascii=True,
  default=str)`, multi `recall` — `model_dump_json()`, multi `reflect` — `json.dumps(json.loads(model_dump_json(indent=2)),
  indent=2)`; single — pydantic `to_json` + `structuredContent`; errors as successful `{"error": …, **extra}`).
- Output: a shared `runTool` (bank resolution, refusal for a KB bank, ValueError policies, `error_extra`), 20 handlers:
  `retain`, `sync_retain`, `recall` (default budget `high`, unknown → HIGH; `types=None` → frozenset
  order — take the same as the phase-3 HTTP route), `reflect` (unknown budget → LOW), `list_banks`, `create_bank`,
  `list_memories`, `get_memory`, `update_memory`, `invalidate_memory`, `list_documents`, `get_document`,
  `delete_document`, `list_operations`, `get_operation`, `cancel_operation`, `list_tags`, `get_bank`,
  `get_bank_stats`, `update_bank`, `delete_bank`, `clear_memories`.
- Check: the tables from `tests/test_mcp_tools.py` for these tools (engine arguments, result texts,
  errors) — green on a fake `Engine`; `go test -tags oracle ./internal/mcp/tools -run TestOracleEncode
  -oracle.n=100000` — both encoders byte-equal to Python on random nested values (datetime, UUID, float
  `1e+20`, Cyrillic, `—`).

**P5.27 — `internal/mcp/tools`, part 2: MM, directives, pages** [P5.26] [CLOUD-OK, 1.5]
- Input: 02 §3 rows 7–16, 33–39, the `_page_node_json` projection.
- Output: 19 handlers (`list/get/create/update/delete/refresh/clear_mental_model`, `list/create/delete_directive`,
  `get_page_tree`, `search_pages`, `get_page`, `create_page_folder`, `create_page` + queuing a refresh,
  `update_page_node` + conditional queuing of a refresh, `delete_page_node`).
- Check: the `tests/test_mcp_tools.py` tables for these tools are green (including the trigger's patch semantics and
  list bounds); `test_mcp_error_payloads.py` ported and green.

**P5.28 — Porting the MCP unit tests (remainder)** [P5.27] [CLOUD-OK, 2]
- Input: 02 §8 (376 MCP unit tests; the ones not about KB, extensions and the validator are ported);
  `testdata/mcp/unit-prodfreeze-fail.txt` (P5.0b).
- Output: `internal/mcp/**/ported_*_test.go` — the tables from `test_mcp_tools.py` (274) not covered in P5.26–27;
  the list of non-portable ones with a reason in `docs/deviations.md` (P5-D10).
- Check: `go test ./internal/mcp/...` is green; `scripts/p5/mcp-ported-count.sh` prints
  ported/excluded and counters per reason class {KB, extension, validator, fails-on-prod-freeze,
  superseded-by-golden}; criterion "ported + excluded = 376", every excluded test has a class.

**P5.29 — MCP differential corpus and e2e** [P5.28, P5.14, P5.16, P5.19, P5.20, P5.21] [CLOUD-OK, 2]
- Input: 02 §7a, §8, §10 "Gates" items 1–5; 13 §3; 14 §8.2 (ordinal labels).
- Output: `tools/mcpdiff` (the Python `mcp` client at the prod version runs identical sessions against Python and Go),
  corpus `testdata/mcp/calls.yaml`: 39 tools × {multi, single (where available)} × {success, not found, validation
  error, engine error}. Mechanics: the seeded DB `seed` is a template; before every group of sessions each server
  gets its own copy (`CREATE DATABASE … TEMPLATE seed`), so the writes of one server are not visible to the other; the worker
  is off (`WORKER_ENABLED=false`) — asynchronous tools are compared by the enqueue response and the
  `async_operations` row, not by execution; synchronous calls with LLM/embeddings (`sync_retain`, `recall`, `reflect`)
  go to the deterministic stub (`harness/scripted`, runbook `mcp.py`) as to a live upstream shared by both servers;
  `mm-`/`kp-`/`kf-` hex ids and operation UUIDs are normalized by the same labelling as `hsdump` (14 §8.2); the calls in the corpus
  are ordered so that the state-dependent ones come after their setup calls. The `audit` profile
  (`AUDIT_LOG_ENABLED=true`): after the corpus, a dump of `audit_log` of both servers with a mask on `response.result` (P5-D8) and
  times per `hsdump`, row comparison (02 §10 item 4).
- Check: `tools/mcpdiff --corpus testdata/mcp/calls.yaml` → 0 differences: multi `content[0].text` byte for byte,
  single `structuredContent` deeply equal and `content[0].text` byte for byte, `isError` equal; pydantic and
  Postgres error texts are excluded per P5-D5/P5-D9 (the presence of the `error` key is compared); `tools/mcpdiff --profile audit`
  → 0 differences in the `audit_log` rows;
  `cd harness/integration && HINDSIGHT_API_URL=http://127.0.0.1:$GO_PORT uv run pytest tests/test_mcp_e2e.py -q`
  (a copy of `reference/hindsight-integration-tests` at 47831d5, made in this task; reference/ is not touched;
  the Go server runs with LLM and embeddings from the `harness/scripted` stub (runbook `mcp.py`, provider `openai` + base URL,
  02 §8), the env is pinned in `scripts/p5/mcp-e2e.env`; the same run on Python — 4/4) → 4/4; system-test 114 (the
  system-tests stub, the suite's env) → 4/4; Claude Code smoke test
  (`claude mcp add --transport http hs http://127.0.0.1:$GO_PORT/mcp/<bank>/`, list + call) — manual, MAC-ONLY,
  not required for the gate.

### 4.5 Track D — system-tests, SDK, closing

**P5.30 — Cohere-compatible reranker and failover (if not done in phase 3/4)** [P5.0] [CLOUD-OK, 1]
- Input: 05 §5.2, §5.4; 13 §1.2 (`RERANKER_PROVIDER=siliconflow`, `RERANKER_SILICONFLOW_*`); phase-3 §1.2 (A7).
- Output: `internal/rerank/cohere` (`/rerank` body, `max_tokens_per_candidate`, score normalization, retries with
  `RERANKER_MAX_RETRIES`), `MultiCrossEncoder` with an `rrf` tail (`RERANKER_1_PROVIDER`); accepting (and ignoring) the
  `typesafe` configuration for the decision model.
- Check: request bodies are JCS-equal to Python's goldens (P0.12 re-capture); system-tests 19_reranker_failover and
  the rank-dependent phase-3 stories (02, 03, 04, 09) pass where they pass on Python.
- Fact (2026-12-12): stories 02, 04, 07, 08, 19 read `trace`, so the `trace=true` payload (debt P3-D15, §2 "From
  phase 3") was ported here as well; list — `harness/systest/p5-rerank.txt`, report `docs/reports/phase-5/P5.30.md`.

**P5.31 — System-tests run against Go and scope tagging** [P5.22, P5.29, P5.30] [CLOUD-OK, 2]
- Input: 13 §1.2–§1.6; baseline P0.18.
- Output: `harness/systest/scope.yaml` — key = the id of the collected pytest item (nodeid, with parameters), not the function;
  each of the 501 items: `in_scope` or `out_of_scope` with a reason and a reference to D9/§1.2/a P5-D/P2-DV row.
  The starting tagging is the per-file one from §5 (13 §1.4), then item-by-item review: 13 §1.4 says plainly that the file
  buckets are imprecise and that triage gives the real list. The `out_of_scope` set is frozen before the first Go run:
  `harness/systest/scope.lock` (sha256 of `scope.yaml`) is committed together with the tagging review report
  `runs/p5/scope-review.md`; after that an item moves to `out_of_scope` only with a new deviation row.
  `tools/systestcmp`, the run `runs/systest-go.xml`, the Go stub logs
  `runs/systest-go-requests.jsonl.zst`, `runs/p5/systest-triage.md` (every mismatch → a fix task with
  an owning phase or a row in `docs/deviations.md`).
- Check: `cd harness/systest && HINDSIGHT_SYSTEST_SERVER_CMD="$REPO/bin/hindsight-api"
  HINDSIGHT_SYSTEST_WORKER_CMD=<phase-4 worker command> uv run pytest tests -q --junitxml=../../runs/systest-go.xml`
  completes; `go run ./tools/systestcmp --python baselines/python-1.3.0/systest.json --go runs/systest-go.xml
  --scope harness/systest/scope.yaml` prints the table; the task's closing criterion is that the table and the triage are ready (the gate is
  P5.32).
- Fact (2026-12-13): the v1.3.0 tag suite collects 499 items, not 501: 390 in scope, 109 out (P5-DV-22). Run —
  `scripts/p5/systest.sh`; `runs/` is not committed, so the review and the triage live in `docs/reports/phase-5/P5.31-*.md`
  (copies in `runs/p5/`). 18 regressions: 16 wait for P2.30b, 1 for P2.33, 1 (T3) is fixed by P5.32. Until P2.30b and P2.33 G5.6 will not
  turn green.

**P5.32 — System-tests fix loop** [P5.31] [CLOUD-OK, 3 — budget]
- Input: `runs/p5/systest-triage.md`.
- Output: fixes in the packages of phases 1–5 (each with a regression test in the owning package), reruns.
- Check: the G5.6 condition holds; the Python ↔ Go stub log diff for the phase-5 stories (30–48, 54, 56, 64b, 114,
  116_page, 117) after UUID labels is empty, except for the `docs/deviations.md` rows. If the 3-day budget is used up and G5.6 is red,
  the phase stays open, the remainder goes into separate tasks P5.32.n with an estimate.
- Fact (2026-12-13): all 18 regressions were closed here. T1 and T2 are the scope of P2.30b and P2.33, so both phase-2 tasks
  were done as part of P5.32. The stub log diff is `scripts/p5/stublog_diff.py`: Go's requests are checked against seven
  Python runs (H-60), `scripts/p5/systest.sh` runs it on the full suite. Report — `docs/reports/phase-5/P5.32.md`.

**P5.33 — SDK tests against Go** [P5.31] [CLOUD-OK, 1.5]
- Input: 13 §2 (live: py 43, ts ≈24, go 15, rust 1); 01 §5.
- Output: the runbook `harness/scripted/rulebooks/sdk.py` (shared rules for extract/consolidate/reflect/closing/
  structured/trim); `scripts/p5/sdk.sh` brings up the server with the `harness/scripted` stub as a live upstream for LLM and
  embeddings (without strict cassettes: the live tests do retain and immediately reflect with auto consolidation on, and
  the request bytes depend on timings, 06 §6.1 item 8, 14 §4.1) and runs the 4 suites; the list of excluded ones (KB: py 4, ts 4;
  attachments: py 1).
- Check: `scripts/p5/sdk.sh --server python` and `--server go` give identical `passed` sets for each
  language; expected py 38, ts ≈20, go 15, rust 1 (the exact numbers are pinned by the Python run and become the threshold).
- Fact (2026-12-13): the Python run gave py 37, ts 23, go 15, rust 1 — the threshold is in `baselines/python-1.3.0/sdk.json`
  (sets of names). There are 5 KB tests in py, not 4; the excluded ones — `scripts/p5/sdk.lst`, harness differences — H-58.

**P5.34 — Observation tree (if not done in phase 4)** [P5.0] [CLOUD-OK, 1.5]
- Input: 06 §4.4; 12 §1 (17064–17140).
- Output: `internal/observationtree` (TF-IDF over entities, clusters, `_ID_LIKE` as a scanner, bank tz), route.
- Check: `go test -tags oracle ./internal/observationtree -run TestOracle -oracle.n=20000` — the tree JSON
  byte for byte, floats with a relative tolerance of 1e-12; system-test 102 → 2/2.

**P5.35 — Phase gate and report** [P5.14b, P5.15, P5.15m, P5.22, P5.29, P5.32, P5.33] [CLOUD-OK, 0.5]
- Output: `scripts/gates/phase5.sh` (G5.1–G5.10), `runs/p5/gate-summary.json`, the phase report (gates, recording tokens,
  list of deviations, remaining fix candidates).
- Check: `scripts/gates/phase5.sh --twice` → exit 0, the `gate-summary.json` of both runs are equal.
- Fact (2026-12-13): the missing `scripts/p5/oracle.sh` (packages 5B and 5C; 5A — `phase5a.sh`) and
  `scripts/p5/prodmode.sh` (G5.11: 36 scenarios, M16 does not run — H-61) were written here as well. Invariant exceptions in G5.6 —
  `scripts/p5/invariants-python.accepted.tsv`, the rows are red on Python too. Result — `docs/reports/phase-5.md`.

### 4.6 Dependencies and parallelism

- Input: P5.0 → P5.1, P5.2 (in parallel); P5.3 waits for both.
- Track A: P5.3 → P5.8 and P5.3 → P5.10; P5.11 waits for P5.10 and P5.16/P5.17 (the MMs and directives of scenarios R02–R04, N02
  are created through Go); P5.12 waits for P5.8 and P5.11 → P5.13 (+P5.16) → P5.14 → P5.15 → P5.15m. P5.4 and P5.9 in parallel
  with P5.8. P5.14b — after P5.8 and P5.16, outside the 5A gate.
- Track B: P5.4 → P5.5, P5.6; P5.2 → P5.7; (P5.4, P5.7) → P5.17; P5.16 with P5.0 — P5.16 and P5.17 go first, because
  track A waits for them; P5.18 (waits for P5.14) → P5.19 → P5.19b, P5.20; P5.21 → P5.22.
- Track C: P5.0b → P5.23 → P5.24, P5.25 → P5.26 → P5.27 → P5.28 (handlers against a fake engine) → P5.29 (waits for
  the real reflect, MM, pages, directives, templates: P5.14, P5.16, P5.19–P5.21).
- Track D: P5.30 and P5.34 — from day one; P5.31 → P5.32 → P5.35; P5.33 after P5.31.
- Three sessions: A (critical path), B (P5.16, P5.17 first, then doc until meeting A at P5.18), C (MCP P5.0b,
  P5.23–P5.28, then P5.30, P5.34, P5.33 runbook preparation) — this is how the ≈ 29–31 day estimate in §3.1 comes out.

## 5. Phase gate

The phase is closed when `scripts/gates/phase5.sh --twice` exits 0 in the Linux sandbox (public cassettes) and
on the Mac with the `--private` flag (cassette N04 on the `family` bank). The script runs G5.1–G5.11, writes
`runs/p5/gate-summary.json`, then repeats everything on a clean DB and compares. Milestones 5A and 5B have their own
sub-gates (`phase5a.sh` = G5.1–G5.3 for reflect + G5.10, narrowed to `./internal/{llm,prompts,reflect,doc}/...` and
the packages they import; `phase5b.sh` = G5.4, G5.5 for MM/pages/directives/templates + G5.9), so that 5A can
close earlier and open the phase-6 shadow (Appendix A, A1).

| # | What | Command | Green if | Comparison type |
|---|---|---|---|---|
| G5.1 | Goldens of prompts, tool schemas, MCP catalog | `go test ./internal/prompts/reflect/... ./internal/prompts/delta/... ./internal/llm/toolschema/... ./internal/mcp/catalog/... -run 'Golden\|Catalog' -count=1` | 100% of the cases from `testdata/prompts/golden/**` (F.*, M.*), `prompts/reflect/tools/*.json`, `done` with aliases and directives, `testdata/mcp/kb-off/**` (3 profiles) | exact: bytes; MCP catalog — parsed JSON with ordered arrays (P5-D1) |
| G5.2 | Differential fuzzing | `scripts/p5/oracle.sh` (all `TestOracle` of the phase's packages; N: 1e6 for `doc`, `present`; 2e5 for `mcp/args`; 1e5 for the rest; 5e4 for `banktemplate`) | 0 mismatches for every package; the phase's `ulp_allow.txt` is empty | exact: string bytes, error texts/classes; float — bit for bit (observation tree — 1e-12 relative) |
| G5.3 | Reflect replay | `scripts/p5/replay.sh R01..R21 S20 N02` (+ `N04` with `--private`) | for each: `misses.jsonl` is empty (every Go request to the LLM and embeddings = Python's request after JCS and UUID labels); the dump diff is empty; the `POST /reflect` responses are equal | requests — exact; dumps — exact (except the P0.21 `volatile`/`excluded` lists); response — exact, `based_on` per 14 §8.4, timings masked (P5-D13) |
| G5.4 | MM/pages/directives/templates replay | `scripts/p5/replay.sh M01..M16 N03`; `scripts/p5/correction-classes.sh` | as G5.3 (misses "by deviation" are not allowed: every error class from the cassettes is covered by the table, §4.0); the dumps of `mental_models` (with vectors from the cassette), `mental_model_history`, `knowledge_pages`, `directives`, `async_operations` (+`result_metadata`), `banks.config` are equal | exact; `list_operations` — groups of equal `created_at` as multisets (12 §6.5) |
| G5.5 | HTTP contract of the phase's routes | `tools/httpdiff --corpus testdata/http/{reflect,mental-models,pages,directives,templates,preview-reflect}.jsonl`; `tools/specdiff --routes phase5` | 0 differences in statuses, allowlisted headers, bodies; the observed responses are valid per `openapi.json` and the key set = the schema properties | exact |
| G5.6 | System-tests | twice: `cd harness/systest && HINDSIGHT_SYSTEST_SERVER_CMD=… uv run pytest tests -q --junitxml=../../runs/systest-go-{1,2}.xml`; then `go run ./tools/systestcmp --python baselines/python-1.3.0/systest.json --go runs/systest-go-1.xml,runs/systest-go-2.xml --scope harness/systest/scope.yaml --strict` | `scope.yaml` (key — the id of the collected item) covers all 501 items; every `out_of_scope` refers to D9, §1.2 or a P5-D/P2-DV row; `sha256(scope.yaml)` = `scope.lock`, committed before the first Go run (review P5.31); there is no fixed number; for every `in_scope` item that passed in both Python runs, Go passed in both of its runs | sets: `pass_py ∩ in_scope ⊆ pass_go₁ ∩ pass_go₂` |
| G5.7 | SDK tests | `scripts/p5/sdk.sh --server go` and `--server python` (stub as a live upstream, P5.33) | for each language the Go `passed` set = the Python set; the Python numbers are pinned in `baselines/python-1.3.0/sdk.json` | sets, per language |
| G5.8 | MCP | `tools/mcpdiff --corpus testdata/mcp/calls.yaml` and `--profile audit`; `pytest tests/test_mcp_e2e.py` (copy of integration-tests, `HINDSIGHT_API_URL` → Go, stub per `scripts/p5/mcp-e2e.env`); system-test 114; `go test ./internal/mcp/...`; `scripts/p5/mcp-ported-count.sh` | 0 differences (P5.29 rules), including the `audit_log` rows without `response.result`; e2e 4/4; 114 4/4; unit tests green; "ported + excluded = 376" | multi text — exact (bytes); single — `structuredContent` deep equality + text byte for byte; protocol details — parsed JSON (P5-D1…D4) |
| G5.9 | DB invariants | the `invariants` step after every step of G5.3–G5.4, after every G5.6 run (phases 0–4 + `harness/sql/invariants/phase5.sql`) and the `always` set after every G5.6 test via the `HINDSIGHT_SYSTEST_INVARIANTS_CMD` hook (P0.18; `runs/systest-invariants.jsonl` is empty for the tests where it is empty on Python) | 0 rows for every invariant (semantic self-links — exactly one per non-observation unit, 17 F4); the gate has only invariants that are empty on Python (`runs/p5/invariants-python.json`, P5.22) | exact |
| G5.10 | Build and races | `make lint && go test -race ./... -count=1` | all green | exact |
| G5.11 | Prod mode (normal concurrency) | `scripts/p5/prodmode.sh R01..R21 M01..M16` — both servers, the `harness/scripted` stub with the scenario runbook as a live upstream (`hsreplay` pass-through, §4.0) | invariants empty; the set of operation outcomes (`async_operations.status`, `result_metadata.outcome`) Go = Python; the multiset of fired stub steps (step anchor + tool name) Go = Python; request keys are not compared | set-based: outcomes and stub steps, not order and not bytes |

The starting `out_of_scope` tagging for G5.6 (per file, 13 §1.4; files — `reference/hindsight-system-tests/tests/`;
numbers are functions, a guide and not a threshold: the parametrized 41, 85, 65_provider_auth_rejection etc. give more
items, and the item-by-item triage of P5.31 may add or remove items before `scope.lock` is frozen):
- Python extension classes (24): 71_entity_tag_scope (6), 82_tag_scoped_access (6), 83 (1), 84 (1), 85 (1),
  34b_refresh_publication_rules (2), 95d (1), 95b (1), 98_bank_llm_routing (4), 99b_custom_llm_provider (1).
- Knowledge banks (26): 110 (11), 111 (7), 112 (1), 113 (4), 115_knowledge_bank_over_mcp (3).
- Attachments (17): 63 (1), 93 (13), 94 (3). Transfer (17): 52 (8), 53 (9). Reembed (1): 57.
- ONNX (2): 76, 77. Decision model / TypeSafe (26): 22_consolidation_triage (4), 47_decision_orchestrated_reflect (5),
  48_delta_gate (3), 70_typesafe_reranker (4), 73_decision_model_recall (10). Split embeddings (1): 78.
  ChatGPT (1): 65c.
- Multi-LLM chain (1): 65d_unusable_reply_failover — the server starts with `LLM_STRATEGY={"mode":"failover"}` and
  `LLM_1_*`, and Go rejects these env vars (D9, P2-DV-7); 13 §1.4 wrongly counts it as "in scope".
- Anthropic WIF (1): 99_anthropic_workload_identity — no phase ports workload identity federation
  (P5-D16).

In total the starting tagging is ≈ 117 functions out of scope. In scope — the other ≈ 378 functions (13 §1.4 counted 380, including
65d and 99); of them
≈110 test phase 5 directly: 30 (7), 31 (8), 32 (6), 33 (3), 34 (3), 35 (11), 36 (5), 37 (3), 38 (5),
39 (2), 40 (6), 41 (4), 42 (6), 43 (6), 44 (5), 45_reflect_length_budget (4), 46 (2), 47_expanded (1),
47_reflect_disconnect (1), 48_reflect_native_tool_calls (2), 54 (11), 56 (1), 64b (1), 114 (4), 116_page_unsays (2),
117 (1). Failures of the other ≈270 are regressions of phases 1–4, P5.32 fixes them in the owning package.

What is not a gate but is recorded: the cost of the natural cassettes (`runs/p5/recording-cost.json`), the
system-tests run time on Go and Python, the Claude Code smoke test over MCP.

## 6. Deviations the phase expects to record

### 6.1 Port deviations (rows of `docs/deviations.md` before the gate is accepted)

| id | What differs | Why | How the gate accounts for it | Note |
|---|---|---|---|---|
| P5-D1 | key order of the tool object in `tools/list` (go-sdk: `_meta, annotations, description, inputSchema, name, outputSchema`) | go-sdk's `Result` cannot be replaced with our own type | parsed JSON comparison; the inner `inputSchema` — original bytes | 02 §9 item 3 |
| P5-D2 | capabilities: no `experimental:{}`, `resources.subscribe:false`, UI `extensions` | go-sdk fields are `omitempty` | `initialize` is compared without these keys | 02 §9 item 4 |
| P5-D3 | SSE frames: `\n` instead of `\r\n`, an `id:` is present | go-sdk implementation | clients do not distinguish them; comparison by parsed JSON-RPC | 02 §9 item 6 |
| P5-D4 | the protocol version list, if go-sdk does not allow repeating prod mcp 2.3.0 | SDK limitations | checked by P5.25; the row is written only on a mismatch | 02 §9 item 5; 17 F1 |
| P5-D5 | DB error texts in `{"error": …}` (pgx vs asyncpg) | different drivers | the presence of the `error` key is compared | 02 §6 |
| P5-D6 | pydantic error texts in the delta ops re-ask prompts and in template 400s — for classes not in the P5.5/P5.21 table | pydantic is not ported | the table must cover every class that appears in any cassette or stub log (`correction-classes.sh`, §4.0) — otherwise it is a replay miss, which the gate does not accept; the row is allowed only for classes absent from all cassettes | 06 §12 R3; 09 §2.4, §6 item 14 |
| P5-D7 | 10 KB tools hidden, `/mcp/kb/{bank}/` not served | D9 | goldens captured with `ENABLE_KB=false` | 02 §3 |
| P5-D8 | MCP audit: `response.result` is a compact content text (≤4096), not Python's `repr(ToolResult)` | FastMCP's repr is not reproducible | audit rows compared without this field | 02 §7a |
| P5-D9 | MCP argument validation error texts (`isError: true`) | pydantic-specific, contain the pydantic version | only `isError` is checked | 02 §6 |
| P5-D10 | non-portable MCP unit tests (KB, `MCP_EXTENSION`, `OperationValidator`) | out of scope | P5.28 report | 02 §8 |
| P5-D11 | decision model not ported: delta gate, orchestrated reflect, triage, typesafe reranker | prod `none` (17 F2) | 26 system-tests out of scope; the `typesafe` config is accepted and ignored | 06 §6.3, §8.2; 12 §2.5 |
| P5-D12 | dead/inapplicable-on-PG parts not ported: `reflect/observations.py`, `DELTA_SYSTEM_PROMPT`, the think path, the page index outside PG, vchord `search_vector`, `hindsight-local-mcp` | unreachable in 1.3.0 on Postgres | — | 06 §6.4; 09 §2.3; 12 §1; 02 §7 |
| P5-D13 | timings `tool_trace[].duration_ms/started_at_ms`, `llm_trace[]`, `reflect_response.duration_ms` | wall clocks | masked in dumps and responses | 06 §6.1 item 15; 12 §2.3 item 12 |
| P5-D14 | `MCP_EXTENSION`, `OPERATION_VALIDATOR_EXTENSION` and other `module:Class` → startup refusal | Python plugins are impossible in Go | 24 system-tests out of scope | 02 §5 item 4; 13 §1.4 |
| P5-D16 | Anthropic workload identity federation (`ANTHROPIC_FEDERATION_RULE_ID` etc.) not ported | no phase takes it; prod is OpenRouter (17 F2) | system-test 99 out of scope | 13 §1.4 |
| P5-D15 | system-tests outside the port's scope (starting tagging §5, ≈117 functions; the exact set of items — `scope.yaml` + `scope.lock`) | D9, D11 above | `scope.yaml`, frozen before the Go run | 13 §1.4 |

### 6.2 Reference patches (D5, harness only)

The phase plans no new patches. The order of `types=None` in MCP `recall` and HTTP recall depends on `PYTHONHASHSEED`
(02 §3); it is already pinned by the harness's `PYTHONHASHSEED=0`; Go takes the same order phase 3 chose. If P5.1 shows
Python non-determinism in reflect (for example, the order of `asyncio.gather` results in map synthesis — per the code it is by index,
06 §6.2), a patch is added under the phase-0 rule (evidence by a `--without` run).

### 6.3 Fix candidates (reproduced as is, a list for the user; D12)

| id | Original behaviour | Risk | Note |
|---|---|---|---|
| F-P5-1 | `_upgrade_queued_refresh_to_full` is a read-modify-write without a lock: the worker can take the row between the read and the write, the upgrade to full is lost | a rare missed full refresh | 12 §6.4 |
| F-P5-2 | the MCP gate in multi mode looks at the session's bank, not at the `bank_id` argument | a tool disabled for the session's bank is unavailable for any bank and vice versa | 02 §5 item 3 |
| F-P5-3 | `MCP_AUTH_TOKEN` is compared with `!=`, not in constant time | timing attack on the token (in prod the token is not set, 17 F2) | 02 §2 |
| F-P5-4 | `has_mental_models` counts all `mental_models` rows of the bank, including pages and other tags | an extra `search_mental_models` tool in the prompt | 06 §6.1 item 10 |
| F-P5-5 | reflect limits (`max_iterations`, context, wall) are read from the global config, bank overrides are ignored | surprising for the user | 06 §6.1 item 6, R6 |
| F-P5-6 | reflect on a non-existent bank creates the bank (and applies the default template) | junk banks on a typo | 11 §2.9 item 5 |
| F-P5-7 | `escape_for_prompt` + `.format` leaves `{{x}}` doubled in the F.FINAL_SYS role | a distorted mission in synthesis | 09 §6 item 2 |
| F-P5-8 | the `build_content_dict` branch for string `tags` is dead over MCP (pydantic rejects earlier) | none | 02 §6 |
| F-P5-9 | **refuted on Python (P5.22):** `_submit_async_operation` takes the bank row `FOR NO KEY UPDATE` for `dedupe_in_flight_payload_key` too; 8 parallel `POST …/refresh` stopped on this lock, and 50 rounds without it, leave one `pending` row. Two `pending` rows of one MM come from other paths: `POST …/operations/{id}/retry` and a retry backoff next to a new submit (FC5-1) | a duplicate refresh (execution is serialized by `serialization_key`) | 12 §6.1; `tools/repro/r1_refresh_submits.py` |

Fixing any item — only by the user's decision and with a new row in `docs/deviations.md`.

## 7. Risks and fallbacks

| # | Risk | Probability / impact | Sign | Fallback |
|---|---|---|---|---|
| 1 | Byte-exact assembly of reflect requests: presenter aliases, the alias enum in `done`, tool schema surgery, `pyjson` modes, the freshness counter, clocks in the prompt — any detail gives a replay miss on every turn | high / blocks G5.3 | misses with a diff in one field | P0.11/P0.12 goldens before code; presenter oracle on sequences; the scripted upstream gives short reproducible cassettes; diff of the nearest record from `hsreplay` (06 §12 R1; 09 §6) |
| 2 | Refresh branching (5 outcomes, 6 fallback reasons, redrafts, retractions) and byte-exactness of `canonical_document`: a branch mismatch silently changes the saved content and the outcome | high / G5.4 | different `outcome` or content in the dump | a pure `ExecuteRefresh` with an outcome table against Python on the same fakes (P5.18); structured doc fuzzing 1e6 (P5.4); a scenario per branch (12 §12) |
| 3 | System-tests as a gate: their failures are often phase 1–4 regressions, stub timings against a fast Go worker, the reranker/typesafe config, the prod-freeze Python itself breaks something (17 F1) | high / schedule | lots of red in P5.31 | the P5.32 budget and the "open until green" rule; comparison only with the set that passed on Python; flakes — by two runs; reranker P5.30 earlier, in phase 4 (Appendix A, A4) |
| 4 | fastmcp 4.2.6 / mcp 2.3.0 in prod instead of 3.4.11 / 1.30.0 from note 02: different schemas, capabilities, protocol versions | medium / G5.8 | P0.12 and P5.0b show a diff against `02-mcp-goldens` | goldens and edge cases only from the prod freeze (P5.0b — before P5.23); port only the unit tests that are green on the prod freeze; go-sdk mismatches — rows P5-D1…D4; if there are more mismatches than the middleware can close — our own transport ≈700–900 lines, +2 days (02 §9) |
| 5 | The dynamic `StructuredResponse` schema (pydantic `create_model` from the caller's schema) goes into the soft-path prompt; pydantic 2.14.4 generation is not trivial | medium / R13, M10, system-test 44 | the P5.13 oracle finds mismatches on nested schemas | limit fuzzing to the types `_python_type_for` actually builds (6 branches); the rest — a deviations row with examples |
| 6 | Regexes with lookaround and Python Unicode semantics (`_ALIAS_IN_TEXT_RE`, `_drop_ids_from_text`, `_ID_LIKE`) | medium | P5.6/P5.10 oracle | hand-written scanners (06 §7.4), not regexp2 |
| 7 | Natural reflect cassettes are expensive (gpt-6-luna reasons, up to 10 iterations, `max_completion_tokens` ≥ 16000) and need a key | medium / cost | `recording-cost.json` | the bulk of the paths is the scripted upstream without keys; there are 3 natural cassettes (N02–N04) |
| 8 | Key packages or extension points from phases 2–4 are missing (`call_with_tools` in MockLLM, the `refresh_mental_model` interface in the dispatcher, the wall callback, the call site in consolidation; the handler and the chain themselves are P5.19/P5.19b) | medium | P5.0 red | the task stays open; it is finished in the owning package with a test; no workaround |
| 9 | The notes did not read `promote_embedded_headings`, `document_from_sections`, `canonical_document`, `structured_document_from_stored` (06 §7.1) and the `based_on` merge (12 Q) line by line | medium | the oracle turns red | reading the code is the first step of P5.4/P5.18; the estimate accounts for it |

## 8. Questions for the user

Only what changes the work; every question has a default by which an autonomous session proceeds without an answer.

1. **Milestone order.** Reflect is on the Hermes path, but has 0 calls in prod (17 F6); MM, pages, directives, templates and MCP are not on
   the prod path. Can the phase-6 shadow be opened after milestone 5A (reflect), with 5B/5C done in parallel with the shadow or after
   the cutover? Default: yes, 5A → shadow; 5B/5C in parallel; the plugin cutover only after the full G5 gate.
2. **MCP — wire precision.** Is equality of parsed JSON enough (go-sdk + middleware + deviations P5-D1…D4),
   or is a byte-exact wire needed (our own transport, +≈800 lines, +2 agent-days)? Default: parsed JSON.
3. **Do you use familyclaw's MCP** (for example, Claude Code against `/mcp/`)? If not, milestone 5C can be postponed past
   the cutover; if yes — which clients, so they can be added to the smoke test. Default: we do 5C in phase 5, Claude Code smoke test.
4. **Hermes 2.0.0.** Plugin 2.0.0 (reference) reads mental models and pages (`aget_mental_model`, `asearch_pages`,
   `aget_page`, `aget_page_tree`; 01 §5). Is a move planned? If yes, MM/pages land on the prod path and in the shadow, and
   5B goes before the shadow. Default: we stay on 1.2.4.
5. **Decision model / TypeSafe is not ported** (26 system-tests out of scope, P5-D11). Confirm. Default: yes.
6. **Fix candidates F-P5-1…F-P5-8** — which ones to fix in Go (each = a deviation row). Default:
   reproduce all.
7. **Budget for natural cassettes** (N02–N04 on gpt-6-luna via OpenRouter, the estimate is in
   `runs/p5/recording-cost.json` after the first recording). Default: no more than the budget set in phase 0 (phase 0
   Q3).

## 9. Starter prompt for an autonomous session

```
You run phase 5 of the Hindsight 1.3.0 port to Go (reflect, mental models, pages, directives, bank templates, MCP).
Plan: docs/plan/phase-5-reflect-mm-pages-mcp.md — follow it; the notes docs/research/NN-*.md are the source of truth
for Python's behaviour, cite them (note §). Start with P5.0; if it is red — report and stop.
Rules: do not touch reference/; the reference is the running Python 1.3.0 on the prod freeze, not the documentation; prompts and
goldens only from prompts/ and testdata/ (byte for byte, do not rewrite by hand); JSON for prompts and MCP — only
internal/pyjson; clocks and ids — only internal/clock and internal/ids; all sorts stable; lookaround — scanners.
Any mismatch with Python is accepted only as a row in docs/deviations.md (id P5-Dn) before the gate passes;
findings in the original are reproduced and go into "fix candidates".
One task = one session; a task is closed when its "Check" is green. Order — §4.6; milestones 5A → 5B → 5C,
5A can be closed earlier (phase5a.sh). Without an answer from the user, follow the §8 defaults and record assumptions in the report.
At the end of the phase: scripts/gates/phase5.sh --twice, report (gates, recording tokens and cost, deviations, fix
candidates), then stop. A phase that has not passed its gate stays open.
```

## Appendix A. Decisions to revisit

1. **A1 — D10 "prod-path first": split phase 5 into milestones and open the shadow after 5A.** The brief's gate for phase 5 ("495
   system tests, SDK tests, MCP e2e") requires everything: MM, pages, MCP, plus the phase 1–4 regressions. If the phase-6 shadow waits for
   this gate, the prod path (retain, recall, consolidation, reflect) waits ≈5 weeks for work that does not affect prod
   (06 §9; 17 F2, F6). Proposal: the `phase5a.sh` sub-gate (reflect) is the entry to the shadow; the full G5 gate is the entry to the
   plugin cutover. Reflect has never been called in prod (17 F6), so if desired even 5A can be moved
   past the recall/consolidation shadow (question 1 §8).
2. **A2 — "495 system tests" as a gate is infeasible by construction.** ≈117 functions test what D9 excludes,
   or Python plugins (13 §1.4). The gate is phrased as a set: everything in scope that passes on Python passes
   on Go (G5.6). This is the same boundary as in D9, not a relaxation.
3. **A3 — D4 "Go never re-derives schemas" needs three exceptions.** (a) The `StructuredResponse` schema is built at
   runtime from the caller's `response_schema` via pydantic `create_model` (reflect/agent.py:313–355) — it cannot be
   captured in advance; (b) `_with_cited_handles` writes the enum of aliases issued in this reflect into the `done` schema (06 §6.2);
   (c) `done` with directives writes numbered rules into the descriptions (06 §8.1). Proposal: the base schemas are golden
   (as D4), and these three transformations are Go builders with ordered structures, proven by the oracle (P5.8,
   P5.13), not by goldens.
4. **A4 — The reranker for system-tests goes to phase 4, not 5.** Phase-3 §1.2 postponed the Cohere-compatible reranker to
   phase 5 (phase-3 A7), but system-tests always run `RERANKER_PROVIDER=siliconflow` (13 §1.2), so
   the rank-dependent stories of phases 3–4 cannot be checked without it. P5.30 is phrased as "if not done earlier";
   I propose moving it to phase 4.
   *README decision (overall plan):* the owner stays P5.30; phase 4 runs G4.7 in an environment with `RERANKER_PROVIDER=rrf`
   (DV4-15), the move to phase 4 happens only if the user answers "yes" to the reranker question (README §4).
5. **A5 — D6: the "scripted upstream" as a regular harness mode.** For the reflect/refresh paths that a real model
   does not take on demand (compaction, map/reduce, invalid delta ops, empty `done`), Python is recorded against
   the deterministic system-tests stub as the `hsreplay` upstream (§4.0). This is an extension of D6, not a deviation:
   the cassettes are the same, replay is the same strict one. Pro: no keys needed, the tasks are CLOUD-OK. Con: the stub answers
   unnaturally, so 3 natural cassettes (N02–N04) remain.
6. **A6 — Phase estimate.** Brief: 0.5–1 week; note 06: 3–4 weeks; this plan: ≈61 agent-days, ≈20.8k lines of
   production + ≈8.8k of tests, ≈6–6.5 calendar weeks with three sessions (§3.1). If schedule matters more than completeness,
   candidates to move past the cutover: all of 5C-MCP (P5.0b, P5.23–P5.29, ≈13 agent-days), bank templates (P5.21), observation tree
   (P5.34), porting the rest of the MCP unit tests (P5.28).
7. **A7 — D9: MCP stateless.** 02 leaves the question open; go-sdk provides `Stateless` as a single option, so the plan
   supports both modes (P5.25) without a deviation. Revisit only if stateless turns out to be incompatible with
   the `tools/list` ordering middleware.

## Review: accepted and rejected comments

Numbers are the order of the comments in the adversarial review (2026-12-03). Accepted 16 of 16, rejected 0.

| # | Comment | Decision | Reason and what changed |
|---|---|---|---|
| 1 | G5.6 is infeasible: 115/380 by function while keyed by item, 65d needs the multi-LLM env, 99 is conditional, the buckets are per file | accepted | 13 §1.4 itself requires triage, 65d starts with `LLM_STRATEGY`/`LLM_1_*`, which Go rejects (P2-DV-7). `scope.yaml` is now by nodeid, frozen by `scope.lock` before the Go run; there are no fixed numbers in G5.6; 65d and 99 are out of scope (P5-D16) |
| 2 | Track 5A is not self-contained: MMs/directives/template from track B, no dependency on P5.1, wrong critical path | accepted | R02–R04, N02 create MMs and directives through Go. Added dependencies P5.1 → P5.3/P5.11/P5.12, P5.16/P5.17 → P5.11, P5.16 → P5.13; the default template from R20 moved to M14; 5A ≈ 22 agent-days, path recomputed |
| 3 | `_trigger_mental_model_refreshes` belongs to no one | accepted | phase-4 §1.2 explicitly hands it to phase 5, the notes describe the function in one line. New task P5.19b, the §2 preconditions are replaced with phase-4 extension points |
| 4 | The worker's refresh handler is incomplete (min-interval, errors, pause, wall) | accepted | 10 §2.20, §5.4–5.6 and 07 line 354 confirm. P5.19 extended, scenario M16 and the `_resolve_min_refresh_interval` oracle added |
| 5 | G5.11 and the SDK gate require strict replay for timing-dependent requests | accepted | 06 §6.1 item 8, 14 §4.1, the brief (prod mode — only invariants and sets). The `prod` profile and SDK now work with the stub as a live upstream, outcomes and stub steps are compared |
| 6 | P5-D6 is incompatible with strict replay | accepted | Error texts are part of the key (09 §2.4). Mandatory coverage of the classes from cassettes (`correction-classes.sh`), the `JSONDecodeError` texts added to P5.5, P5-D6 narrowed to classes outside the cassettes |
| 7 | MCP behaviour was captured on fastmcp 3.4.11, prod is 4.2.6 | accepted | 02 (header) and 17 F1 confirm. New task P5.0b: edge cases and api-slim unit tests on the prod-freeze venv before P5.23; P5.24–P5.28 rely on it |
| 8 | The mechanics of `mcpdiff` and e2e are undefined | accepted | P5.29: a DB copy from the template per server, worker off, a stub for synchronous LLM calls, shared id labelling, an ordered corpus, backend and env for e2e and test 114 |
| 9 | The oracle has no ME helpers; a Python refresh outcome table is expensive | accepted | 10 §6 lists the helpers as fuzzing targets. They were added to P5.2 and to the checks of P5.17–P5.20; the P5.18 outcome table is written in Go from 12 §2.3 item 11, parity is proven by scenarios and `refresh-coverage.sh` (+0.5 day) |
| 10 | No reflect prompt preview (DV-14) and no `response_schema` validation | accepted | phase-1 DV-14, 11 §2.6, 01 §4.2. New task P5.14b; `validate_response_schema` added to P5.14 and to the httpdiff corpus |
| 11 | P5.11: no embeddings for new queries, mixed dimensions, pyoracle outside faketime | accepted | The oracle runs on the R02/R03 snapshot with the stub as the embedding source, under a shared `FAKETIME` |
| 12 | New invariants are not checked on Python | accepted | 12 §6.1 and 17 F4 (prod only) confirm. P5.22 runs the invariants on Python before including them in the gate; F-P5-9 added |
| 13 | Comparing the SQL text of `list_directives` is fragile | accepted | The quote 12 §2.7 item 4 refers to `update_mental_model`, but the principle "SQL text is not compared" is general in 12. Replaced with a comparison of id lists on a seeded DB |
| 14 | The MCP test count equation is contradictory | accepted | KB/extension were subtracted twice. Now "ported + excluded = 376" with counters per reason class |
| 15 | P5.15 mixes CLOUD-OK and MAC-ONLY; `-race ./...` in 5A | accepted | D11. Split into P5.15 (public cassettes) and P5.15m (N04, `--private`); race and lint for 5A narrowed to the milestone's packages |
| 16 | No check of the MCP audit rows | accepted | 02 §10 item 4. Added the `mcpdiff --profile audit` profile in P5.29 and G5.8 |

Result after the review: ≈61 agent-days sequentially (40 tasks; ≈58 without the conditional P5.30, P5.34), critical path
≈27 agent-days, ≈6–6.5 calendar weeks with three sessions; milestone 5A ≈22 agent-days (path ≈14.5). Code: ≈20.8k lines of
production Go, ≈8.8k lines of tests, ≈0.8k lines of Python tools.
