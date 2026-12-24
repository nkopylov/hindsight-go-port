# Catch-up log

One section per catch-up cycle (`docs/catchup.md`, step 2 and step 8).

## v1.4.0..v1.4.1, 2026-12-23

The `reference` submodule moves to `v1.4.1` (`7dcd90ed7`), one commit. `go run ./tools/upstreamdiff --from v1.4.0 --to v1.4.1`:
10 server files +207/−33, 0 unknown files, 0 alembic revisions (head stays `987888d4c7fa`), 0 changed prompts, 2 openapi
operations (knowledge banks).

| Change | Decision | What the port did before |
|---|---|---|
| any `entity_labels` key works (#7779) | port | refused such a key with 400 when the bank config was saved |
| a text over the token budget without `document_id` is one document (#7782) | port | the same, under a random id: now `uuid5(operation id, item index)`, so a rerun does not depend on the operation's metadata |
| the session sweep reads the server's own retention (#7781) | nothing to port | deleted expired turns already (DV-S5) |
| `KB_EMBED_EXCLUDE_TAGS` | port the setting, refused at startup when it does not compile | — |
| `has_original` on a knowledge-bank document | the models and `openapi.json` | — |
| `knowledge/**` | ported with the knowledge banks | — |
| hermes plugin | defer | plugin; familyclaw runs 1.2.4 (D-R9) |

#7776, #7777, #7778 and #7780 are not fixed in 1.4.1.

The system tests move from v1.3.3 to v1.4.1 (`harness/systest`: 572 tests, 493 in scope); their Python baselines stay at
1.3.3 (`baselines/python-1.3.3`). Reference patch 07 moves by 12 lines. No recording was touched.

## v1.3.3..v1.4.0, 2026-12-21

One lane, no stages. The `reference` submodule moves to `v1.4.0` (`cdeaebc53`).

Input: `go run ./tools/upstreamdiff --from v1.3.3 --to v1.4.0 --out out/p6/upstream`. 12 commits in the areas of
the map (7 port, 4 defer, 1 skip proposed), 22 server files +960/−132, 0 unknown files, 0 new alembic revisions
(head stays `987888d4c7fa`) and that one edited, 1 new prompt (`retain/scan_relate`), 5 openapi operations (1 new).

### Decisions

| Commit | Subject | Proposal | Decision | Why |
|---|---|---|---|---|
| `54f9f7301` | sessions: checks see the work, a cap on LLM calls, independent sessions (#7720) | port | port | the decision-model part is not ported (P5-DV-13): Go has no decision model |
| `e5856fcd0` | sessions: the retention sweep expires turns a memories store keeps (#7667) | port | skip | store-owned turns belong to a memories extension (DV-S3, DV-09) |
| `befc11dc1`, `9503ca47c`, `924e61eed` | hermes 2.1.0 and 2.1.1 | defer | defer | plugin; familyclaw runs 1.2.4 (D-R9) |
| `992dc410a` | knowledge: Linux-only worker setup on Windows (#7732) | skip | skip | knowledge banks (D9) |
| `1dbace078` | sessions on Oracle (#7718) | defer | port in part | Oracle is D9; the request file is now written by its own `UPDATE` on Postgres too, and Go follows |
| `bfcf9b8e7` | `987888d4c7fa` creates the staged knowledge-bank tables an early schema lacks (#7746) | port | port | see Migration |
| `faa686ead` | sessions: validator hooks, session retention per bank (#7734) | port | port the setting | the hooks need an operation validator (DV-S1) |
| `58bdaee9d` | `GET .../sessions/activity`, trace ids and tokens on a check (#7767) | port | port | the UI parts are not in the server |
| `be7e592cf` | a scan append reads only the new turns, with the earlier turns they go back to (#7736, #7771) | port | port | prod path, only for banks with `retain_chunking=scan` |
| `cdeaebc53` | release 1.4.0 | port | port | version, openapi |

### What was ported

- **Scan append** (`internal/retain/scan`, `extract`, `pipeline`). A last chunk past 4,000 characters is frozen and the
  new turns start a chunk of their own. The call `retain_scan_relate` picks earlier turns by outline (80 turns, 8,000
  characters), and extraction gets them as its only context, also with `RETAIN_CHUNK_CONTEXT_TOKENS=0`.
- **Reflect call cap** (`internal/reflect/callcap.go`). `Request.MaxLLMCalls` counts every call into the provider; the
  last one is kept for the answer. Session checks pass 3. The commit title says 2: 3 is what 1.4.0 ships.
- **Session checks** (`internal/sessions`). Each check has its own trace id, a trace step carries the tokens of its LLM
  call, the file a request points to comes right after the request, and a session no longer inherits what an
  earlier one with the same request set aside (`found_wrong` and `_inherit` are gone).
- **Activity** (`GET .../sessions/activity`): turns by role and thoughts by verdict per bucket of 1 to 60 minutes.
- **Session retention per bank**. `session_retention_days` is the 70th configurable field. The sweep reads the banks
  with a value of their own, purges the others by the server's window, then each own window.
- **Migration**. `0008_987888d4c7fa.sql` has the two `CREATE TABLE IF NOT EXISTS` before the `ALTER`s. The revision id did
  not change, so a database already at it runs nothing. The head fingerprint did not change either.
- **Reflect trace**. `llm_calls` of a dry-run refresh and `llm_trace` of the MCP reflect tool carry `input_tokens`
  and `output_tokens`. `mcpdiff` found the second one missing.

### Recordings

No model was called, local or paid.

- The scan append is `corpus/retain-modes/RM14-scan-append.yaml`, recorded by Python 1.4.0 against `hsfakellm`, which
  now answers the split and the relate call.
- `S40-session-thoughts`: the call cap changes one request per check, the closing one. The answers the local model gave
  to those requests on 1.3.3 are stored under the new requests; the 7 chat and 2 embedding recordings nothing asks
  for any more are removed.
- No other prompt changed, and no other recording was touched.

### Not ported, and why

- Validator hooks and the `session_check` operation (DV-S1), expiry in a turn store (DV-S3), the decision model in
  session checks (P5-DV-13).
- Upstream tests: `test_scan_relate_llm.py` (a live model with an LLM judge), `test_reflect_decision_orchestrated.py`
  (decision model), the validator and turn-store tests of `test_sessions.py`, `test_oracle_sessions.py`,
  `test_knowledge_banks.py`.
- The system tests, their client and their baselines stay at v1.3.3 (`harness/systest`, `baselines/python-1.3.3`), and so
  do the benchmark and the LongMemEval numbers.

New deviations: DV-S4 and DV-S5. Changed: DV-S1, DV-S3.

DV-S5 is a bug of 1.4.0: with sessions on, which is the default, its retention sweep raises on every run and no session
turn is ever deleted. Upstream's tests call the purge directly and do not see it. The port deletes them.

### Checks

All against Python 1.4.0 from `harness/ref`.

| Check | Result |
|---|---|
| Refpatches | the 10 patches apply to 1.4.0 |
| Schema: `schemagate -matrix full`; overlay rehearsal from 1.3.0 | 42 of 42 checks; 6 of 6, Python 1.4.0 starts on the overlaid database and changes nothing |
| HTTP (13 corpora of `make gate-http`, `/hs`, auth, sessions, reflect, templates, refresh) | 0 differing |
| `phase5b.sh` G5.5 (mental models, pages, directives, templates) with specdiff | 0 differing, 0 violations |
| `mcpdiff`, default and audit profiles | 349 and 320 calls each, 0 differences |
| Strict replay of reflect (`phase5a.sh` G5.3) and refresh (`phase5b.sh` G5.4) | 23 of 23 and 17 of 17 |
| Strict replay of retain: 48 of the 113 scenarios of `phase2-replay.sh --full`: appends, deltas, restarts, long documents, scan | green; new accepted lines: DV-S5 |
| `S40-session-thoughts` | green |
| Oracles of the changed packages | green |

Not run: the system tests, the other 65 retain scenarios, the consolidation and recall replays, and the live and
private gates. `RM05`, `M02` and the maintenance scenarios `M01`–`M05` start with sessions off, because the jobs they cover do
not run on Python 1.4.0 otherwise (DV-S5). With that, the maintenance set (`--full --sets maintenance`, not in the
Linux workflow) is 5 of 5 green.

## v1.3.0..v1.3.3, 2026-12-18

The first full sync (plan `docs/plan/catchup-1.3.3.md`, stage 0). The `reference` submodule moves to `v1.3.3`
(`b4d423257`). Go is unchanged in this stage: the checks that now fail are the work list,
`docs/reports/catchup/drift-1.3.3.md`.

Input: `go run ./tools/upstreamdiff --from v1.3.0 --to v1.3.3 --out out/p6/upstream`. 199 commits (147 port,
41 defer, 11 skip proposed), 132 server files +17,265/−3,914, 7 unknown files before the area-map change, 8 new
alembic revisions (head `kbtok1a2b3c4` → `987888d4c7fa`) and one edited (`c9a1b2d3e4f5`), 30 prompts with
changed pin text, 36 openapi operations, 25 new config keys and one changed default (`DEFAULT_LLM_MODEL`
`gpt-5-nano` → `gpt-6-luna`), 21 Hermes plugin files.

Area map: `engine/sessions/**` is a new area `sessions` (scope port, lane L6). Its `go` list stays empty until
`internal/sessions` exists, because `TestAreaMapCoversReleases` checks that every listed Go package exists.
`engine/shared_models.py` goes to `local-models` and `engine/azure_entra.py` to `multi-llm` (both D9).

User decisions applied (plan, D-1..D-5): `text2date` is ported (D-1, lane L3), sessions are ported (D-2, L6),
per-operation LLM config is ported (D-5, L5; it is not an upstream commit of this range). Reflect, mental models
and MCP are in scope: commits the tool proposes to defer because those areas are `prod: false` are ported. D9
areas are skipped, but every migration is ported.

Lanes (plan, stage 2): L1 retain, L2 consolidation and observations, L3 recall, L4 reflect, mental models and
pages, L5 API, MCP, LLM, worker and admin, L6 sessions. S1 marks a commit whose only port is a migration
(stage 1). A commit that also adds a migration names its lane, and its migration goes to S1 as well.

### Decisions

| Commit | Subject | Proposal | Decision | Lane | Why |
|---|---|---|---|---|---|
| `966089d23` | feat(hermes): recall_max_tokens_mode=split shares the token budget across recall banks | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `2a6131085` | fix(hermes): batch of small fixes from issue triage | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `4bf1fdaa0` | feat(mcp): let search_knowledge_bank ask for the rerank (enable_reranking) | defer | skip | — | the tool belongs to knowledge banks (D9) |
| `ab6304542` | feat(hermes): dated recall lines, recall_query_strip_patterns, session_context | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `ada0d95ba` | test(admin): export-bank missing-bank test no longer depends on the local-ml extra | port | skip | — | a test; the config change is a local-ml warning Go does not print |
| `0d4c55773` | feat(hermes): mirror_builtin_memory: false keeps built-in memory writes out of the bank | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `e20ee1eef` | feat(hermes): support Hermes' strict pre-compress checkpoint (API v2) | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `2a06f0558` | fix(hermes): label turns written by another agent; exclude tags from recall (#5374, #5375) | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `bfd9c57a3` | feat(hermes): page tools (search, read, list; create opt-in) | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `7b027d5b0` | feat(hermes): per-chat settings with a chats map, {chat}/{thread} placeholders | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `bd816192f` | feat(hermes): tell the model to store corrections when a memory is wrong | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `c494ba4d2` | fix(dry-run): ignore the deprecated agent_name so the dry run builds the real retain prompt | port | port | L1 | dry-run builds the real retain prompt; `dry-run-extract` is implemented |
| `61c01ecbe` | fix(pg0): an instance another process already started is used, not a startup failure | port | port | L5 | Go owns pg0 in go-only (DF-DV-38) |
| `6636f4f8a` | docs(memories): list_banks_by_write may name banks of any kind | port | skip | — | a docstring |
| `40d0a89f7` | fix(retain): extract a chunk with its neighbouring chunks as context | port | port | L1 | prod path; inert at the default 0, prompt lock gains the new strings |
| `e5f2b5e16` | fix(llm): send Hindsight attribution headers to OpenRouter by default | port | port | L5 | prod calls OpenRouter; request headers only |
| `27cf37f56` | fix(hermes): a reply that relays a page or video is not stored as the agent's or user's own experience | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `00c9d19e2` | fix(retain): an order for the task at hand is stored as a decision, not a standing preference | port | port | L1 | prompt change on the prod path (`retain/concise_guidelines`) |
| `151ed2f10` | fix(hermes): keep retains unsent at exit on disk and send them next session | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `5184b14b5` | fix(pages): renaming or moving a page onto a taken name answers 409, not 500 | port | port | L4 | pages are ported; Go answers 500 like 1.3.0 |
| `bc2e5ff2e` | feat(hermes): the first message of a session recalls its own memories | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `720ba3454` | fix(knowledge): audio/video ingest works with PyAV 19 | skip | skip | — | D9 (knowledge banks) |
| `0aca9f80e` | release(hermes): v2.0.0 | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `24ceb27dc` | feat(recall): return proof_count on observations, and show it on injected memory | port | port | L3 | `proof_count` is in every recall result |
| `9686205b1` | feat(api): stats summary, a bank's window summed up by the server | port | port | L5 | new route `stats/summary`; the Oracle part is D9 |
| `8a4563fde` | feat(recall): text2date finds the dates in a recall query by default; dateparser stays as an option | port | port | L3 | D-1: text2date is the default date finder |
| `3e2fd7cfd` | feat(api): detail=basic skips the staleness check on page tree and mental model list | port | port | L4 | `detail=basic` on page tree and mental-model list |
| `b96249ee0` | fix(reflect): read a Claude call sent as a JSON string, so the closing done is kept | port | port | L4 | reflect tool-call parsing |
| `a5c7feca3` | fix: knowledge tests stop re-pinning the vector column, and text2date 0.1.2 stays fast under load | port | port | L3 | text2date runs in a child process; D-1 (the KB test part is D9) |
| `dd746618c` | fix(llm): a tool turn with no call and no text moves to the fallback model | skip | skip | — | D9 (multi-LLM fallback) |
| `10dbdc474` | fix(mcp): legacy static-token 401s carry a WWW-Authenticate Bearer challenge | defer | port | L5 | MCP is ported; 401 header |
| `96745927a` | fix(recall): fusion keeps every arm's score on the merged fact, so a date in the query reaches the rerank | port | port | L3 | recall fusion on the prod path |
| `39b1d3ad1` | fix(api): a failed retain no longer logs the memory text | port | port | L5 | failed retain log line |
| `0d8e4017a` | fix(knowledge-banks): an embedder 429 spends a retry like a retain's instead of deferring forever | port | port | stage 3 | Go had the 429 deferral (`tasks.RateLimitDeferredTasks`, `rate_limit_defers`); removed, found by G4.2 `TestOracleDispatchMatrix` |
| `31c52125f` | fix(retain): a turn too long for one chunk keeps its role and timestamp in every chunk | port | port | L1 | retain chunking on the prod path |
| `9fda87c69` | fix(llm): read the call from Groq's tool_use_failed 400 instead of retrying it | port | port | L5 | Groq is an OpenAI-compatible provider in Go |
| `cc0d35cae` | fix(vchord): keep extension schemas we cannot relocate on the runtime search_path | port | skip | — | vchord extension (D9 backends) |
| `b46dfa705` | feat(recall): opt-in document-frequency ceiling prunes common terms from short native BM25 queries | port | port | L3 | opt-in setting; default off |
| `1b19d8e1a` | feat(tracing): link background operations and their model calls both ways | port | port | L5 | llm-requests and operations link fields |
| `b073c1f7f` | fix(litellmrouter): record the deployment that answered, not 'default' | skip | skip | — | D9 (LiteLLM router) |
| `aac54f7f1` | fix(pg0): stop the embedded pg0 we started when startup fails | port | port | L5 | Go owns pg0 startup |
| `111be3e4c` | fix(llm): build OpenAI client timeouts with openai.Timeout so openai 3.x starts | port | skip | — | openai Python SDK 3.x only |
| `4dc5e8379` | feat(knowledge): knowledge banks honour the text-search and vector extensions | port | skip | — | knowledge banks with text-search extensions (D9) |
| `7e66cef14` | fix(kb): mark async knowledge-ingest parent operations as parents | port | port | S1 | migration `b7e4c1a9d2f6` (D9 data, schema required) |
| `42301f766` | fix(knowledge-banks): document routes accept ids containing '/' | port | skip | — | knowledge-bank routes are deferred-404 (D9) |
| `23f493be6` | fix(llm): failover defers to the earliest member reset, not the last one tried | skip | skip | — | D9 (multi-LLM failover) |
| `d4d825b55` | fix(llm): send prompt-injected response schemas as compact JSON | port | port | L5 | request bytes for prompt-schema providers |
| `651d57f60` | feat(operations): show when an operation started, ended and how long it ran | port | port | L5 | operation started/ended/duration in responses |
| `9c40e7861` | fix: per-model vision flags, stuck consolidations, observation tree on large banks | port | port | L2 | stuck consolidations (migration `c0a5f7e2d913` in S1), vision flags (L5), observation tree on large banks |
| `10521d596` | chore: reference container images as images.hindsight.ai | skip | skip | — | container image names |
| `28bce11df` | fix(worker): a clean stop no longer spends a task's retry budget | port | port | L5 | worker retry budget |
| `b39c4871d` | fix(transfer): a restore's retry deletes only its own bank, and its refusals are not retried | port | skip | — | D9 (transfer restore) |
| `f07e00275` | perf(transfer): don't hold a pool connection while import decodes and prepares rows | skip | skip | — | D9 (transfer) |
| `26c4f842e` | fix(knowledge): a backend switch over stored passages refuses to start, as memory banks do | port | skip | — | knowledge-bank backend switch (D9); the BM25 helper change is shared, recheck in L3 |
| `14d512b0f` | fix(retain): a re-retain keeps the tags filter_retain_facts gave a memory | port | port | L1 | re-retain tags |
| `966363819` | feat(llm-traces): a model call records the distributed trace it ran in | port | port | L5 | trace id on llm-requests |
| `11684f727` | perf(stats): let the Memories ingested chart use the updated_at index | port | port | L5 | stats query plan |
| `268d862d9` | Move web addresses to hindsight.ai (merge at Dec 1 cutover) | port | skip | — | URLs of D9 providers and the plugin |
| `1d7bfdc9c` | fix(consolidation): date an observation's earlier-state note in the bank's time zone | port | port | L2 | prod path |
| `ddd9317cc` | fix(consolidation): liveness preflight reads without row locks | port | port | L2 | prod path |
| `e88bb71c0` | fix(consolidation): dedup verdict keys follow Ollama's alphabetical order, so consolidation stops stalling | port | port | L2 | prompt change on the prod path (`consolidation/dedup`) |
| `f1af22707` | fix(consolidation): recover clears failed facts in short batches instead of one bank-wide update | port | port | L2 | prod path |
| `2536b1ac7` | feat(llm-requests): chart time spent in calls and failed calls, overall and per model or operation | port | port | L5 | llm-requests stats schema |
| `d7ed512f1` | fix(consolidation): a newer fact's change with no new text is asked again, not written with the old text | port | port | L2 | prompt change on the prod path (`consolidation/reask`) |
| `85f5e34be` | fix(consolidation): a page citing a memory deleted while consolidation was pending gets refreshed, whatever tags the run had | port | port | L2 | prod path |
| `da27ef6c5` | fix(consolidation): a provider outage retries the operation later instead of marking facts failed | port | port | L2 | prod path: an OpenRouter outage must not fail facts |
| `f3eecc0f5` | fix(consolidation): a fact left for a re-ask is stamped by the re-ask, not by the response that skipped it | port | port | L2 | prod path |
| `8f2d43853` | fix(reflect): with the decision model, reflect stops searching once it has the answer | defer | skip | — | D9 (decision model) |
| `393f9e37b` | fix(observation-tree): one build per bank at a time, and an abandoned build stops its thread | port | port | L2 | observation tree |
| `efc7e7b17` | fix(import): state how a store tells a chunkless document from missing chunks | port | skip | — | D9 (import); a docstring in memories/base.py |
| `9ea72760e` | fix(consolidation): a null trigger.tag_groups no longer makes a tagged mental model a refresh candidate | port | port | L2 | mental-model refresh candidates after consolidation |
| `91525810c` | fix(api): type the 200 response of GET and PATCH /memories/{memory_id} | port | port | L5 | response schema |
| `3f87ebc95` | fix(tracing): queued consolidation opens its hindsight.consolidation span | port | skip | — | Python OpenTelemetry span; Go has none |
| `cef0e155e` | fix(llm): read an array or object field a model sent as a JSON string | port | port | L5 | LLM output repair on the prod path |
| `3b7c5fa0e` | fix(consolidation): top up a short fair round across groups instead of returning it short | port | port | L2 | prod path |
| `16c8de46f` | fix(api): derive request contexts without dropping extension-set attributes | port | skip | — | Python extension attributes on RequestContext |
| `de093996c` | fix(consolidation): bound the outage retry per fact | port | port | L2 | outage retry bound (migration `d4f8b2e6a1c9` in S1); the Oracle part is D9 |
| `cc6e62cd4` | fix(llm): retry chatgpt server_is_overloaded stream failures | skip | skip | — | D9 (chatgpt provider) |
| `f964e8428` | fix(mcp): send bank mcp_server_instructions on fastmcp 4 / MCP SDK 2; cap fastmcp<4 | defer | port | L5 | MCP instructions under fastmcp 4, which the reference and prod run |
| `b19995fd6` | test: fix 8 flaky CI tests | skip | skip | — | tests only |
| `931ace5ed` | Release v1.3.1 | port | port | L5 | release: version 1.3.1 |
| `368d402da` | perf(memories): page the memory scan by keyset, not offset | port | port | L5 | memory list paging |
| `f913d3434` | perf(documents): walk the document list with a cursor, not offset | port | port | L5 | document list cursor |
| `d8d03e044` | fix(retain): an append keeps the stored chunks and re-cuts only the last one | port | port | L1 | append re-cuts the last chunk |
| `4b8dfb644` | fix(reflect): leave recall out of the prompt when the call does not offer it | defer | port | L4 | reflect prompt (tool offers) |
| `9f3ab14b8` | perf(transfer): write a store-owned restore one document batch at a time | port | skip | — | D9 (transfer restore) |
| `8d2fd7d0b` | fix(llm): default the openai model to gpt-6-luna before gpt-5-nano shuts down | port | port | L5 | default model; the plugin part is deferred |
| `c7a5d560e` | feat(mental-models): hybrid search over mental models | port | port | L5 | new route `mental-models/search` (plan: L5 owns new routes) |
| `3685ffa08` | fix(recall): score temporal proximity by distance to the window, not its midpoint | port | port | L3 | prod path |
| `8c3486b26` | fix(admin): stream backup and restore instead of holding each table in memory | defer | port | L5 | admin backup and restore stay interchangeable (zip64) |
| `dcfd4b767` | fix(retain): take shared rows in id order so concurrent retains stop deadlocking | port | port | L1 | deadlock fix on the prod path |
| `2701666b0` | fix(mental-models): an emptied page with a response_schema refreshes instead of failing forever | port | port | L4 | mental-model refresh |
| `410035a1f` | fix(reflect): treat Ollama's context overflow as an overflow; size the reflect budget from num_ctx | port | port | L4 | reflect budget |
| `d9e87067e` | fix(knowledge): repair-knowledge-bank moves stored passages onto the configured backends | port | skip | — | D9 (knowledge repair) |
| `cedce9774` | fix(reflect): cap done's cited-id maxItems at 256 for grammar-compiling servers | defer | port | L4 | reflect tool schema |
| `9d94be480` | feat(mcp): search_mental_models tool | defer | port | L5 | MCP tool `search_mental_models` |
| `2a8c23f06` | fix(reflect): stop the closing prompt contradicting the call it is in | defer | port | L4 | 5 reflect prompts change |
| `f8d9915d1` | fix(llm): send images to Ollama's native API in its own shape | port | port | L5 | Ollama is an LLM provider in Go |
| `aa615783d` | fix(reflect): a search that matched only already-shown items no longer reads as empty | defer | port | L4 | reflect prompt |
| `f0c89ac28` | fix(banks): apply the default bank template whatever write creates the bank | port | port | L5 | bank template on any write |
| `e82ed1eec` | fix(recall): a query with no words finds nothing instead of failing | port | port | L3 | empty query |
| `fd1d0a5c6` | fix(mcp): send each recall context once instead of on every fact | defer | port | L5 | MCP recall output |
| `8dfee9fbc` | fix(reflect): offer expand only when some id has a chunk or document behind it | port | port | L4 | reflect tool offers |
| `0bf8178a2` | fix(recall): cap each memory's context before reranking | port | port | L3 | prod path |
| `e046e8165` | perf(entities): resolve known names by exact lookup before fuzzy matching | port | port | L1 | entity resolution during retain |
| `101264a2d` | fix(retain): an event placed only by its order gets no date of its own | port | port | L1 | prompt change on the prod path |
| `fb48894f1` | perf(consolidation): under strict schema, ask each verdict only for the fields it uses | port | port | L2 | prompt change under strict schema |
| `cb97c9ebc` | fix(reflect): give the length rewrite the question, so it keeps what was asked | defer | port | L4 | 4 reflect prompts change |
| `cda8717ea` | fix(retain): label each chunk with its place in its document, not 1/1 | port | port | L1 | chunk label in the retain prompt |
| `7c9b4a8dc` | fix(decision-model): stop asking an endpoint that is down for 30s | skip | skip | — | D9 (decision model) |
| `e88c9942f` | fix(consolidation): one person named two ways is one subject; report merges | port | port | L2 | prod path |
| `5e470a87c` | fix(knowledge): no title for a file named by a hex ID that holds a run of letters | skip | skip | — | D9 (knowledge) |
| `e1f043f10` | fix(recall): a date range covering the asked day scores as on time | port | port | L3 | prod path |
| `bff870f88` | fix(retain): a deadlocked write runs again without paying for extraction again | port | port | L1 | deadlock retry on the prod path |
| `3ecff919d` | fix(reflect): an unusable page edit or closing done fails over to the next chain member | port | port | L4 | only the single-model part; chains are D9 |
| `9d58fe9a8` | fix(server): run on winloop on Windows instead of uvicorn's Proactor loop | port | skip | — | Windows event loop |
| `55ac52f90` | fix(reflect): a timed-out reflect logs where its time went | port | port | L4 | reflect timeout log |
| `6e15d9121` | docs: move examples off retired models (gpt-4o-mini, gpt-4.1-mini, claude-3.x, gemini-2.0-flash, groq llama-3.1) | defer | skip | — | docstrings of D9 providers |
| `919d6ff35` | fix(retain): the extraction prompt no longer asks for two things at once | port | port | L1 | 5 retain prompts change |
| `c6087e251` | perf(recall): rank link expansion on ids, fetch wide columns for the kept rows only | port | port | L3 | link expansion query |
| `a8778f4a7` | feat(documents): accept tag_groups on the document list | port | port | L5 | `tag_groups` on the document list |
| `d567b4207` | feat(api): fetch several memory units by ID in one request | port | port | L5 | new route `memories/get` |
| `08ee81773` | perf(consolidation): dedup probe skips the keyword arm it never reads | port | port | L2 | dedup probe |
| `705c34aa0` | fix(mental-models): drop the delta refresh's time rule that contradicts the system prompt | port | port | L4 | delta refresh prompt |
| `bfee3a376` | fix(mental-models): a full refresh empties a page whose source is gone | port | port | L4 | page refresh |
| `919ed3ef3` | fix(api): cancel page and mental-model search when the client disconnects | port | port | L5 | cancel on disconnect |
| `fd955188b` | fix(consolidation): "stated after" means said later, not a later event date | port | port | L2 | prompt text on the prod path |
| `ba61e60bf` | fix(retain): every extracted fact names who said it | port | port | L1 | prompt change on the prod path (`retain/concise_examples`) |
| `4125649a1` | perf(memories): read a by-id batch of memory units in one store call | port | port | L5 | by-id batch read |
| `bef849030` | fix(llm): keep reflect's cached prompt across tool turns on prompt-schema providers | port | port | L5 | reflect prompt caching on prompt-schema providers |
| `a37f1f3bc` | Release v1.3.2 | port | port | L5 | release: version 1.3.2 |
| `440c158da` | fix(hermes): recall and tool calls survive a reranker failover, a hung server and a dropped connection | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `ee7510a60` | fix(hermes): keep injected recall, attachment bodies and agent paths out of retains; one document per Kanban task (#7265, #7249, #7211) | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `10a1d6233` | fix(api): recall and reflect no longer log the user's query or answer at INFO | port | port | L5 | log lines |
| `afa7cb684` | fix(hermes): gateway sessions use their project folder's bank; cheap availability check | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `a7a8c628d` | feat(api): configurable OpenCode gateway hosts for the x-opencode-session header | port | port | L5 | Go sends `x-opencode-session` |
| `dc5905d35` | feat(reranker): send operator JSON with OpenRouter rerank requests (provider routing, ZDR) | port | port | L5 | the OpenRouter reranker is ported |
| `556ba98f8` | fix(tracing): every retried attempt leaves a span with its own usage | port | port | L5 | one span per retried attempt in llm-requests; the D9 providers are skipped |
| `f31d0d5b5` | fix(gemini): pin the Gemini API client to v1beta so context caching works on google-genai 3.x | defer | port | L5 | check the API version Go's Gemini client uses |
| `f90ee71c0` | feat(reranker): Alibaba reranker takes a configurable URL, native DashScope format and instruct | port | skip | — | Go has no Alibaba reranker |
| `0481ae722` | feat(decision-model): ship hs-decide-1-flash as an image, and refuse vLLM's own /v1/systemone | port | skip | — | D9 (decision model) |
| `e34faa3d2` | fix(hermes): saves that fail on a wrong endpoint are kept, found again and reported | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `1e7c24a7d` | fix(codex): long replies no longer hit the stream size limit; system prompt sent where the backend caches it | skip | skip | — | D9 (codex provider) |
| `ed466f937` | fix(llm): every provider repairs small JSON slips before retrying | port | port | L5 | JSON repair before retry; the D9 providers are skipped |
| `ef871e9bf` | fix(decision-model): recall uses the global decision model; the recall setting is only an override | port | skip | — | D9 (decision model config) |
| `3be733c5f` | fix(decision-model): every decision request names its bank when attribution is on | port | skip | — | D9 (decision model) |
| `babef1f73` | fix(retain): a queued append that runs again adds its text once | port | port | L1 | queued append runs once |
| `49085270b` | fix(decision-model): split requests at the endpoint's question cap, 64 for Clef | port | skip | — | D9 (decision model) |
| `0f6f5c64c` | feat(decision-model): Gemini Decisions API provider, for every operation | port | skip | — | D9 (decision model) |
| `40a2d6948` | feat(sessions): live thoughts — a memory watcher beside coding agents (hidden by default) | port | port | L6 | D-2: sessions (migration `f3a9c2d7e4b1` in S1); the D9 parts are skipped |
| `a047b408e` | fix(retain): redact only the new tail of an oversized append | port | port | L1 | redaction of an oversized append |
| `385cf0266` | feat(llm-trace): metadata-only mode for request history | port | port | L5 | metadata-only trace mode |
| `014ab790f` | fix(api): audit page create, update and delete routes | port | port | L5 | audit rows for page routes |
| `8120aa7d8` | fix(observations): inherit entities only from sources inside the observation's scope | port | port | L2 | observation entities |
| `f459ff68d` | fix(webhooks): retain.completed carries the operation id the async retain returned | port | port | L5 | webhook payload |
| `daa7c3c30` | feat(decision-model): reflect and pages run on OpenAI and Cloudflare decision models too | port | skip | — | D9 (decision model) |
| `4e8166c42` | feat(mcp): bank-timezone recall dates, observation_scopes on retain, update_document tool | defer | port | L5 | MCP: bank-timezone dates, observation_scopes, `update_document` |
| `29ef9d922` | feat(sessions): let the memories store keep a bank's session turns | port | port | L6 | D-2: sessions in the memories store (the transfer part is D9) |
| `81382cc6c` | fix(api): lock a memory before deleting its links so removing it can't deadlock graph maintenance | port | port | L5 | memory delete lock order |
| `0e62a9a3a` | fix(admin): repair-bank works with vchord outside the vchord-suite image | defer | skip | — | vchord (D9 backends) |
| `c2aac0584` | fix(mental-models): a refresh in flight no longer undoes a clear or edit | port | port | L4 | mental-model refresh race |
| `063e396f1` | fix(mental-model): keep the delta watermark below still-open writes | port | port | L4 | delta watermark |
| `9da82330b` | fix(mental-models): a blank delta reply no longer advances the refresh watermark | defer | port | L4 | delta watermark |
| `8fcc7d992` | fix(mental-models): pause automatic refresh only once retries run out | port | port | L4 | refresh pause |
| `d61be0d44` | fix(retain): queued appends land in arrival order — a cancel or a retry never drops or reorders a turn | port | port | L1 | queued appends in arrival order; the Oracle part is D9 |
| `f8ce494de` | fix(api): llm-requests list returns previews; add GET for one request | port | port | L5 | llm-requests previews and new route `llm-requests/{id}` |
| `75e6af0c0` | feat(documents): bulk document delete as one batched async operation | port | port | L5 | new route: bulk document delete |
| `d2e5e416e` | fix(reflect): rank pages by keyword + vector, like the page search API | port | port | L4 | page ranking in reflect |
| `3f0792309` | fix(pages): show fact dates to the delta edit, fix opening-summary wording and same-anchor section order | port | port | L4 | 2 delta prompts change |
| `39803fb54` | feat(dev): isolate local checkouts — own databases and ports per worktree, optional shared local models | port | skip | — | dev-checkout isolation and shared local models (D9) |
| `6793f4b37` | fix(consolidation): log a capped pending count as a floor, not a total | port | port | L2 | log line |
| `f61278adf` | fix(retain): a re-run append adds its text once on banks whose store owns the documents | port | port | L1 | re-run append |
| `6eb213c93` | fix(sessions): date a session save by its first turn, under the key retain reads | defer | port | L6 | D-2: sessions |
| `97d3722b7` | fix(hermes): date live-session messages with Hermes' event time | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `f9ab2f2d8` | feat(knowledge): one search result for views an ingest extension marks as one thing | port | port | S1 | migration `987888d4c7fa` (D9 table, schema required) |
| `cf1536c47` | fix(recall): keep the observation candidates CTE materialized so scoring stays a hash join | port | port | L3 | recall SQL |
| `66a1d4d7f` | fix(observations): re-read citing observations under the lock so a racing consolidation can't orphan one | port | port | L2 | observation lock |
| `3056f383e` | fix(consolidation): the model judges what a fact says, the code judges when | port | port | L2 | 2 consolidation prompts change |
| `e06ec7614` | feat(pages): min_scores floors on page and mental-model search | port | port | L4 | `min_scores` on page and mental-model search (MCP part in L5) |
| `9965684c9` | fix(consolidation): a scope only finds and rewrites its own observations | port | port | L2 | scope-local observations |
| `5a1f659e4` | feat(sessions): sessions on by default; Hermes and coding agents save through them, thoughts stay opt-in | port | port | L6 | D-2: sessions on by default |
| `ecde418f2` | fix(llm): apply cache affinity on the openai-responses and chatgpt providers | port | skip | — | D9 providers (openai-responses, chatgpt) |
| `691880e5f` | fix(recall): bound vchord, pgroonga and pg_search searches on large tables | port | port | L3 | the similarity floor moves out of the ANN scan on every vector backend (recall arm, graph seeds, temporal pool; found by the drift map, G3-B); the vchord, pgroonga and pg_search parts are D9; the one-line sessions part is in L6 |
| `a70a6b22d` | test: fix the nine open flaky-test issues | defer | port | L4 | a reflect prompt changes (the subject says test) |
| `dbc78b46d` | fix(search): treat % and _ in search text as literal text everywhere | port | port | L3 | literal `%` and `_` in search text; attachments and KB parts are D9 |
| `89c47b2c5` | fix(config): compare retain chunk size to the token budget in tokens, not characters | port | port | L1 | chunk-size check in tokens |
| `111c24e53` | feat(reflect): abstain is a flag on ordinary reflect, and thoughts read like reflect | port | port | L4 | abstain as a flag; the decision-model part is D9 |
| `ba941e30c` | refactor: rename the old "live session note" wording to "thought" | defer | port | L6 | thought wording in sessions; the plugin part is deferred |
| `f7b90153f` | fix(hermes): require hindsight-client/embed 1.3.2 so old installs leave the broken daemon | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `c059205af` | fix(hermes): one cleanup for every way a turn is saved; Hermes notices are not the user's words | defer | defer | — | plugin; familyclaw runs 1.2.4 (D-R9) |
| `939cb51cc` | test: fix the open flaky-test issues (#7615, #7645) | defer | port | L4 | a reflect prompt changes (the subject says test) |
| `7ff344e46` | fix(retain): a reprocess resumed after a worker restart skips the sub-batches it already committed | port | port | L1 | reprocess resume |
| `6038a52c4` | feat(memories): bulk invalidate endpoint for many memories in one call | port | port | L5 | new route: bulk invalidate |
| `fa38f77f7` | feat(api): sign in to Azure OpenAI / Foundry with Microsoft Entra ID | port | skip | — | Azure Entra sign-in (D9); ported on 2026-12-24 (DV-AZ1) |
| `8c67c156b` | feat(retain): scan chunking for conversations, and a concise prompt that keeps threads whole | port | port | L1 | scan chunking and a concise prompt |
| `2c4fa7689` | fix(prompts): bank text with braces reaches the model as written | port | port | L1 | bank text with braces in retain, consolidation and reflect prompts |
| `157ad86da` | fix(migrations): add the archive -> documents cascade in every tenant schema | port | port | S1 | edits revision `c9a1b2d3e4f5` and adds the tenant cascade |
| `d88fb250d` | fix(consolidation): an older fact adds no raw note to an observation under a mission | port | port | L2 | consolidation under a mission |
| `b4d423257` | Release v1.3.3 | port | port | L5 | release: version 1.3.3 |

Summary: port 138, defer 20 (all Hermes plugin), skip 41.

| Lane | Port commits |
|---|---|
| L1 retain | 21 |
| L2 consolidation | 23 |
| L3 recall | 13 |
| L4 reflect, mental models, pages | 25 |
| L5 API and platform | 48 |
| L6 sessions | 5 |
| S1 migration only | 3 |

Migrations (stage 1, all port): `b7e4c1a9d2f6`, `c0a5f7e2d913`, `d4f8b2e6a1c9`, `f3a9c2d7e4b1`,
`b5d1e8a3c7f2`, `c7e2a9d4f1b3`, `d8f3b1a6c2e9`, `987888d4c7fa`, plus the edit of `c9a1b2d3e4f5` by `157ad86da`
(the archive → documents cascade in every tenant schema).

Two commits whose subject says "test" change reflect prompt text (`a70a6b22d`, `939cb51cc`); they are ports.

### Reference

- `reference` at `v1.3.3`. `.venv-ref` keeps the prod freeze and adds `harness/ref/requirements-added.txt`
  (the 7 packages 1.3.3 needs beyond it: `text2date`, `azure-identity` and their dependencies). fastmcp stays
  at 4.2.6 as on prod, while 1.3.3 caps `fastmcp<4` (`f964e8428`); `pip check` reports that one line, which
  `harness/ref/doctor.expected.json` allows. `doctor.sh` is green.
- Reference patches: 1.3.3 shifts lines in every patched file. 05 (entity order) and 08 (recall SQL ties) are
  rewritten for the new code: since `c6087e251` the expansion arms rank ids in `*_scored` CTEs with an `id`
  tie-break, so 08 puts the content key before that `id`. The others only move.
- Prompts (`extract.py --check`, then a new lock): 26 prompt texts change, 10 are new (retain entity and source
  sections, the neighbouring-chunk headers and reminder, reflect synthesis and done instructions, the tools
  language rule for banks with directives), 1 is removed (`reflect/mm_refresh_context_delta`, `705c34aa0`),
  226 of 256 reflect tool variants and both MCP tool-description dumps change. `render_goldens.py` follows
  three changed signatures (`_shape_repair_message`, `build_system_prompt_for_tools` without `tz`,
  `_rewrite_to_length_budget` with `question`) and four brace cases that no longer raise (`2c4fa7689`);
  597 of 805 goldens change.
- Go is unchanged. With the new prompts, Go built from this branch panics at init in 12 packages: it embeds
  `reflect/mm_refresh_context_delta` (`705c34aa0`, L4) and the old `retain/user_message` slots (`cda8717ea`,
  `40d0a89f7`, L1). These two ports go first, as one small PR, before the other lanes.
- Function inventory: `docs/plan/phase-1-functions.tsv` is regenerated from 1.3.3 (330 functions).
  `docs/port-map.tsv` and `phase-1-functions.exclude.tsv` are re-keyed from the 47831d5 lines to the 1.3.3 lines
  by qualified name. 30 port-map rows name a function 1.3.3 removed and keep their old location until their lane
  ports the commit. Six new phase-1 functions are excluded as pending, with their lane and commit
  (`f8ce494de`, `8120aa7d8`, `dcfd4b767`).

### Drift map

`docs/reports/catchup/drift-1.3.3.md`: every failing check with Go unchanged, mapped to commits and lanes.
It moved `691880e5f` from skip to port (L3).

### Stage 1: schema

The 8 new revisions are the overlay `internal/db/schema/migrations/0001`…`0008`, parents first:
`b7e4c1a9d2f6`, `c0a5f7e2d913`, `d4f8b2e6a1c9`, `f3a9c2d7e4b1`, `b5d1e8a3c7f2`, `c7e2a9d4f1b3`, `d8f3b1a6c2e9`,
`987888d4c7fa`. Each file copies the PostgreSQL statements of its revision in order. None uses
`CONCURRENTLY`, so all 8 run in one transaction. `0005` writes the `btree_gin` form of the session-turn text
index. Go requires `btree_gin` at bootstrap (DV-27 b), so the fallback without it is not ported.

The edited revision `c9a1b2d3e4f5` (`157ad86da`, the archive → documents FK in every tenant schema) gets no
overlay file. It is below the bootstrap revision `kbtok1a2b3c4`, and alembic never runs a revision again on a
schema past it. So the edit changes only schemas created from now on, and upstream says that schemas which ran
the old text are not repaired. The port does the same:

- `tools/schemasnap` (default mode) now migrates to `kbtok1a2b3c4` with the 1.3.3 revisions. `tenant_a` then has
  the FK, so the bootstrap template adds it in every schema, and the `DocFK` switch is gone (DV-03).
- No file repairs existing schemas. `verify` still accepts a schema without the FK. familyclaw has one schema
  (`public`), and that schema already has the FK.
- If upstream adds a repair later, it will be a new revision and get its own file. The rule is in
  `docs/catchup.md` §5.

Fingerprints and snapshots:

- `go run ./tools/schemasnap -head` migrates to the reference's head, checks that it equals the chain head
  `987888d4c7fa`, and writes `testdata/schema/py-*.canon.sql` and `internal/db/schema/expected.fingerprint`.
  The fingerprint now starts with `# revision <rev>`.
- The `kbtok1a2b3c4` fingerprint moved to `base.fingerprint`. Go checks it only for a chain whose head is not
  the embedded one (overlay tests, the 1.2.1 rehearsal).
- `testdata/schema/familyclaw.fingerprint` now describes the 03 dump after Go's chain. `TestFamilyclawFingerprint`
  checks that a fresh Go schema with bank `family` gives the same fingerprint.

Go changes that come with the migrations:

- `harness/dump/tables.yaml` lists `sessions`, `session_turns` and `session_moments` as `exact`. No current
  scenario writes them (only the session routes do), so they dump empty on both sides; L6 adds rules if the
  session corpus needs any.
- 1.3.0 dumps are no longer supported. Every gate dumps a database after a server has started on it, and both
  sides then migrate to the head. The dump and scenario unit tests restore the 03 dump and let Go migrate it.
- `internal/admin.BackupTables` gains the three session tables at the end, in the order of 1.3.3 `admin/cli.py`
  (from `40a2d6948`). Restoring an older backup truncates them and leaves them empty, as before.
- Startup errors: a schema at a revision of the chain with `RUN_MIGRATIONS_ON_STARTUP=false` names the pending
  migration. An older revision still points to 1.3.0 and the bootstrap revision. The texts no longer name
  1.3.0 as the head.
- Left to L6 (`40a2d6948`): the 1.3.3 text-search reconcile also rebuilds a missing `idx_session_turns_text_search`
  (and `kb_passages`, D9). Go's verify refuses a schema without that index instead. Only a manual `DROP INDEX`
  reaches this.

Checks, run on this branch (no LLM calls):

| Check | Result |
|---|---|
| `go run ./tools/schemagate -rehearse-overlay v1.3.0..v1.3.3` (`testdata/schema/rehearsal-1.3.0/`, embedded chain) | 6/6. r1: the 1.3.0 snapshot is equal. r2: 8 files applied. r3: the dump equals the 1.3.3 one (65,058 bytes) and equals `py-1536.canon.sql`, at `987888d4c7fa` on both sides. r4: 0 files. r5: Python 1.3.3 runs 0 revisions on the Go-migrated database |
| `go run ./tools/schemagate -rehearse-overlay v1.2.1..v1.3.0` (regression) | 5/5 |
| Negative control: `0005` without `WITH (fastupdate = off)` | r2, r3 and r4 fail (2 catalog lines, dump diff); not committed |
| `go run ./tools/schemagate -matrix full` (G1.3, Python 1.3.3) | 42/42. Drift map: 7 of 42 |
| p3 G3-K `scripts/p3/sdk-recall.sh` (Python 1.3.3 and Go on one database, `sync/unblock` fix applied locally) | green: SDK counts as listed on both sides, 12 recalls answered by Go, 0 Go 5xx |
| `go test -tags integration ./internal/db/schema/...` | ok. The ddl build test checks bootstrap + chain against the four 1.3.3 dumps |
| `go test ./internal/harness/dump ./internal/harness/scenario ./internal/harness/invariants ./internal/admin` (DB parts) | ok |
| `go test ./...` | the remaining failures are all drift-map items: init panics, prompt goldens, pyoracle bindings. With the `sync/unblock` fix applied locally (not committed), the DB-using packages (`cmd/...`, `httpapi`, `worker`, `store`, `operations`, `queue`, `documents`, `banks`, …) pass, except prompt-only tests in `reflect` and `consolidation` (L4, L2) |

Rollback (D-3): the first Go release with this chain migrates familyclaw's schema in place. From then on, the
rollback is the pre-deploy dump plus v0.2.1. v0.2.1 refuses `987888d4c7fa`, and Python 1.3.0 is no longer a
target (DV6-10).

### L1: retain prompts and chunk context (PR 1)

- `2c4fa7689`: `escape_for_prompt` is gone. Retain custom instructions, the consolidation mission and capacity
  note and the reflect final-system role reach the model as written; the consolidation INPUT section is the only
  part formatted, and its system prompt adds the language directive after formatting. `pyfmt.EscapeForPrompt`,
  its oracle binding, fuzz target and 26 seeds are removed. This also fixes 21 consolidation and reflect
  goldens (L2, L4 rows of the drift map) that failed on braces.
- `919d6ff35`: a labels-only bank drops the free-form entity rules and the examples' `entities=[...]`
  (`retain/verbatim_entities_rule` is extracted for that); the shape-repair turn counts the unreadable facts and
  lists only the keys outside the schema; `ParseFacts` counts them (`Unreadable`).
- `40d0a89f7`, `cda8717ea`: `RETAIN_CHUNK_CONTEXT_TOKENS` (default 0) shows each chunk's neighbours as CONTEXT
  ONLY, trimmed to that many tokens on each side, on the streaming and delta paths; each chunk is labelled with
  its place in its document, "N of a longer document" for a slice of an oversized one.
- Tests: retain goldens 117 of 117; oracles `extract.parse_facts` (new loop), `extract.assemble`,
  `extract.chunk_neighbours`, `retain.build_contents` and `retain.build_delta_contents` (new fields), the
  prompt fuzz with unknown totals. Ported: the deterministic half of `test_chunk_neighbour_context.py`, its two
  engine tests and the three of `test_chunk_position_label.py` (integration, MockLLM).
- Not ported: the `_llm` tests (live model), `test_batch_api.py` (Batch API, P2-DV-5).

### L1: retain lock order, exact entity lookup, deadlock retry (PR 2)

- `dcfd4b767`: retain writes its temporal, semantic and causal links in one sorted insert
  (`links.CreateRetainLinks`); a link batch above the chunk size takes `FOR KEY SHARE` on every endpoint first;
  the entity stats flush locks every entity it touches ascending `FOR NO KEY UPDATE`, in its own transaction;
  document delete and chunk delete lock their memories ascending first. `CausalLinks` now raises for any fact
  without a unit id, as `_causal_links` does; the `retain.causal_links` binding calls `_causal_links`.
- `e046e8165`: every entity text is looked up by exact lowercased name first (`ProbeExactEntities`, which
  replaces `ProbeLabelEntities`); a regular text's hit skips the trigram probe, and co-occurrence is read only
  for probed candidates plus exact hits an undecided mention names as nearby.
- `bff870f88`: a streaming or delta write that dies as a deadlock victim runs again in place, up to 3 more
  times (`pool.RetryIf` with `pool.IsDeadlock`); a new document is marked tracked only after its commit.
- Tests: seeds `retain.causal_links` 3; oracle `retain.causal_links`; ported `test_entity_resolver_exact_first.py`
  (4, SQL tracer), `test_retain_write_deadlock_retry.py` (2, a trigger raises 40P01 once) and the
  `retry_if=is_deadlock` cases of `test_db_utils.py`. `phase2-replay --only R01` is green.
- Not ported: `test_retain_lock_order_deadlocks.py` (concurrent-writer timing tests), the Oracle paths.

### L1: chunk size in tokens, scan split prompt (PR 3)

- `89c47b2c5`: `RETAIN_MAX_COMPLETION_TOKENS` is compared to the chunk size converted at ~4 chars per token
  (rounded up), and the startup message names both (`3000 chars ≈ 750 tokens`). `TestOracleStartupErrors` is green.
- `8c67c156b` (start only): `engine/retain/scan.py` joins the prompt check modules and `SPLIT_PROMPT` is extracted
  as `retain/scan_split`. The scan chunker itself is PR 6.

### L1: queued appends, frozen append chunks, structured entry split, tail-only redaction (PR 4)

Branch `sync/l1-append`. Ported:

| Commit | Go change | Tests |
|---|---|---|
| `d61be0d44` | an older pending retain on the same document holds the line while it waits out a retry (`KeySerializationSQL`, the claim SQL); the fold reads peers with a `ready` column and stops at the first one still waiting; a cancelled member of a fold defers the fold (`DeferOperation`) instead of completing its live peers; every fold member's cancel is checked | `a_retain_waiting_out_a_retry_holds_the_line`, `fold_stops_at_a_peer_waiting_out_a_retry`, `TestFoldMemberCancelUpstream`; `internal/queue/testdata/serialization.json`; phase-4 claim SQL goldens |
| `babef1f73` | each append item carries its `append_operation_id`; an append already applied (`appended_document_ids` or `facts_committed_document_ids` in the operation's `result_metadata`) is dropped before the merge; the mark is written with the document (`store.PersistAppendApplied`) on the full, recovery and delta paths; `submittedOperationIDs` reads `result_metadata` like `_submitted_operation_ids` | `TestAppendRetryAppliesOnceUpstream`, `TestOversizedAppendRetryUpstream` (the Postgres cases of `test_append_retry_applies_once.py`) |
| `d8d03e044` | an append keeps the stored chunks and re-cuts only the last one with the new tail (`frozenAppendChunks`, `ChunkEndsBody`); a re-cut chunk of an undated append keeps the date of the facts it held (`firstRetainedDate`) | `TestAppendFreezesStoredChunksUpstream` (the engine cases of `test_append_freezes_stored_chunks.py`), `TestChunkEndsBodyShapesUpstream`; oracle `retain.chunk_ends_body` |
| `31c52125f` | an oversized conversation turn, JSONL line or lone object is split into entries that keep its other fields (`splitStructuredEntry`); plain text split when the envelope would take over a quarter of a piece | `entrysplit_test.go` (`test_chunking_split_entry.py`); chunking oracle (`iter_chunks`, `chunk_text`) |
| `a047b408e` | an oversized append redacts only its tail and joins it to the stored body after screening (`RawSubBatch.ItemBody`/`AppendBase`) | `TestAppendUnderRedactionUpstream`, `TestScreeningAnAppendRedactsOnlyTheTail`; oracle `iter_raw_sub_batches`, `iter_sub_batches` |

Not ported: `f61278adf` and the store-owned cases of `test_append_retry_applies_once.py` and
`test_memories_extension.py` (store-owned documents refuse startup, DV-09); the HTTP and queued transports of
`test_append_freezes_stored_chunks.py` (the engine cases cover the same path); `test_92c`/`test_92d` (live-model
system tests). Replays R02, R04, R06, R07 and R08 are green (only P2-DV-31 accepted).
The phase-4 SQL renderer (`tools/goldens/render_sql_phase4.py`) stops at 1.3.3 on
`_record_mental_model_refresh_failure(pause_automatic=…)` (L4); the claim goldens were rendered one by one.

### L1: reprocess resume, re-retain tags, dry-run narrator (PR 5)

| Commit | Go change | Tests |
|---|---|---|
| `7ff344e46` | a re-extraction run again by the operation that already committed the document (`FactsAlreadyCommitted`) reads the recovery hashes of its own chunk positions only (`RecoveryChunkHashes(…, chunkIndices)`) and skips the chunks it committed before the restart | `TestReprocessResumeSubBatchesUpstream` (both cases of `test_reprocess_resume_subbatches.py`; red before the change: 216 → 408 units); drive step `10b-recovery-some` in `testdata/drive/store/chunks.json` |
| `14d512b0f` | a unit that is not extracted again gets the document's tag change only: dropped tags leave unless the label config claims them, added tags join, the rest stays (`entitylabels.RelabelledUnitTags`, replaces `CarriedLabelTags`); used by the delta relabel and the tags PATCH | `TestRelabelledUnitTagsRule` (`test_relabelled_unit_tags_rule`); oracle `obscopes.relabelled_unit_tags` (100k cases, 0 differing) |
| `c494ba4d2` | the dry run ignores `agent_name` | `TestDryRunIgnoresDeprecatedAgentName` (red before the change) |

`DocumentBase` now carries `applied_append_operation_ids` (always empty on Postgres), so the
`read_document_base` drive step matches 1.3.3; `hsrun drive --a python --b go` of `store/chunks.json` and
`store/document.json` is identical.
Not ported: the hook cases of `test_memory_review_hooks.py` and `test_95d` (no operation validator, DV-09).

### L1: scan chunking (PR 6)

- `8c67c156b`: `internal/retain/scan` cuts a conversation (JSON lines, or one JSON array of turns with a
  `content`) into pieces of work: an outline of one line per turn, one `retain_scan_split` call per window of 1000
  turns (`retain/scan_split`, response model `Split`), pieces with no gaps, none under 3 turns, none over 40,000
  characters. On a bank with `retain_chunking=scan` (not in `chunks` mode, not with batch extraction) the
  streaming and delta paths store a conversation as one chunk (2,000,000-character chunk size), the sub-batch
  split leaves such a retain whole, and the extractor extracts each piece as one chunk and maps the facts back
  to their item (`Extractor.fromContentsScan`). A split reply that misses the schema is asked again, up to 5 times.
  Prose on the same bank is chunked as before. The dry run keeps fixed chunking, as upstream does.
- Tests: the cases of `test_retain_scan.py` (`internal/retain/scan`, `TestScanExtractionReadsEachPieceWholeAndMapsItsFactsBack`),
  `test_scan_chunking_keeps_a_conversation_whole_and_chunks_prose_as_usual`, and
  `TestScanBankKeepsAConversationWholeUpstream` (integration, MockLLM: one stored chunk, 1 split call, 2 extraction
  calls; 3 chunks without the sub-batch check). Oracle `TestOracleScan`: `turn_lines`, `parse_turns`, `outline`,
  `pieces_from_starts`, `Split` validation, `split_pieces` (prompts included), `reads_whole_document`, 20,000
  cases each, 0 differing. Golden `testdata/schemas/scan/split` (`jsonschema.ScanSplit`, `TestGolden`).
- `tools/schemas/dump_schemas.py --check` passes again: it writes the `scan/split` golden, the reflect `done` and
  `next-call-default` goldens are regenerated from 1.3.3 (they still held the 1.3.0 `depth` argument; Go checks
  them by transform only), and the MCP README header says 1.3.3 as the committed file already did.
- Not ported: `test_scan_split_llm.py`, `test_concise_keeps_threads_llm.py` (live model), the control-plane and
  client changes.

### L5 LLM layer

Branch `sync/l5-llm`. Ported: 8d2fd7d0b (default model `gpt-6-luna`), the version bump 931ace5ed/a37f1f3bc/b4d423257
(`version.API` 1.3.3, request, embedding, rerank, observation-tree and MCP initialize goldens), f8ce494de and
2536b1ac7 (`GET …/llm-requests/{request_id}`, previews in the list, time and failures in the stats), 966363819
(the `otel_trace_id` filter; no call stores the id, DV-L5A), 1b19d8e1a (a queued task's calls carry
`operation_id`; the filter matches its child operations), 385cf0266 (`LLM_TRACE_DETAIL=metadata`), 556ba98f8 for
embeddings and rerankers (one row per retried attempt), dc5905d35 (OpenRouter rerank extra body, DV-L5B), and
the provider commits e5f2b5e16, 9fda87c69, d4d825b55, cef0e155e, ed466f937, bef849030, f31d0d5b5,
a7a8c628d and the provider side of 556ba98f8. f8d9915d1 (Ollama native images) is not ported (DV-L5C).
Gemini calls `/v1beta`; `harness/fakellm` and the replay proxy accept that path.

D-5: `HINDSIGHT_API_{RETAIN,REFLECT,CONSOLIDATION,MENTAL_MODEL_REFRESH}_LLM_*` no longer refuse startup.
`providers.ForOperation` builds each operation's settings as `MemoryEngine` does; they are static env, not bank
settings. `TestOracleOperationLLMs` compares them with the engine for fixed and random envs, and
`TestOperationModelsReachUpstream` shows each operation's model in the upstream request.

Gates: `make gate-config` 9 failing tests before, 2 after (`TestOracleStartupErrors` on
`RETAIN_MAX_COMPLETION_TOKENS`, L1; `TestOracleZone`, a tzdata directory in the venv). httpdiff `trace-audit`
185 requests, 0 differing (55 + 10 llm-requests rows differed before); the llm-requests rows of `auth` are
equal. specdiff over those runs: 0 violations (30 before).

### L5 worker and admin

Seven commits of lane L5: pg0, worker, admin, log lines and the webhook payload. No LLM calls.

| Commit | Go change | Tests |
|---|---|---|
| `61c01ecbe` pg0, instance already running | none: `pg0.Instance.Start` has used a running instance since P1.11 | `TestStartUsesInstanceAlreadyRunning`; new `TestStartAlreadyRunningWithFailingStatusCheckRetries` (a failing status check falls through to the retry) |
| `aac54f7f1` pg0, stop on failed startup | `startEngine` resolves pg0 under the process context, not the model-init timeout, so a start that outlives the timeout finishes and is then stopped; a timeout now fails the startup even when every init step returned. Every other failure path already stopped the instance it started, and one that was already running is left alone. Upstream's `stop_sync` for atexit has no Go counterpart: Go stops pg0 in a deferred call | `TestStartEngineTimeoutStopsThePg0ItStarted` (fake pg0 CLI; failed before: the start was killed halfway and never stopped) |
| `28bce11df` worker retry budget | `Poller.Shutdown` hands rows back with `queue.ReleaseOwnProcessingTasks` (no `retry_count` change, nothing failed). Only `Poller.exitSelf`, the self-exit after a terminal write that never lands (upstream `_exit_process`), keeps the charging reclaim. Startup recovery is unchanged | `TestShutdownReleasesCancelledTask` and `TestShutdownCancelWaitIsBounded` want `retry_count` 0; new `TestShutdownSignalledStopHandsBackRowAtRetryBudget`, `TestShutdownSelfExitCountsAgainstRetryBudget`; `TestShutdownFailsRowOverRetryBudget` runs on a self-exit |
| `8c3486b26` admin streaming | backup streams COPY into the zip member, restore streams the member into COPY; `WriteStrippedCopy` (upstream `_iter_stripped_copy`) rewrites a dropped-column stream through a pipe in ~1 MiB writes. Error texts follow 1.3.3 (`Backup stream ends mid-tuple`), so `StructError` is gone. The oracle function `admin.strip_binary_copy_fields` is replaced by `admin.iter_stripped_copy` (chunk boundaries compared too) | `TestOracleIterStrippedCopy` 10,000 cases, 0 mismatches; upstream chunk-size and truncation tests; `TestDBBackupRestoreMemoryDoesNotGrowWithTableSize` (24 × 1 MiB rows; before: 76, 56 and 193 MB allocated for backup, restore and stripping restore, limit 6 MB); `scripts/p6/backup-xcompat.sh` 14/14 |
| `39b1d3ad1` retain error log | none: Go's 500 log line never had the input summary (DV-48) | — |
| `10a1d6233` recall/reflect log lines | lengths instead of text in `trace.StartLine`, `trace.QueryLine`, the reflect start, wall-clock timeout and summary lines and the tool summaries; DEBUG previews (`trace.QueryPreviewLine`, reflect start, reflect summary). Only log lines change in `internal/recall` and `internal/reflect` | `trace_test.go` (length lines, preview); `TestSummarizeInputCarriesQueryLength` |
| `f459ff68d` webhook operation id | `Executor.batchRetain` maps each item to its queued operation (the fold members' ids, else the task's) and that to the parent the caller was given (`submittedOperationIDs`, from `result_metadata.parent_operation_id`); `entry.RetainOutboxFactoryItems` gives a folded execution one event id per item | `TestRetainCompletedWebhookUpstream`: `test_async_retain_webhook_reports_the_returned_operation_id/{1,2}` and `test_folded_retains_each_report_their_own_operation_id` (all three failed before); the old Go-only check that the event carried the child id now checks one id per batch, as upstream |

Decisions:

- `backup-xcompat` restores the 1.3.0 synthetic dump `testdata/seed/p1.dump`, so it now migrates it to the
  schema head with Go's chain (at the dump's own embedding dimension) before `xcompat-extra.sql`, which now also
  fills `sessions`, `session_turns` and `session_moments`. Without this the check stopped on the missing
  `public.sessions`.
- `tools/pyoracle/seeds.py` stops at `ns_webhooks`, which has no `seeds()` (before this lane). The admin seeds
  were written from `ns_admin.seeds()` with the same rendering; the other seed files are unchanged.
- The `done` tool line of upstream's reflect summary has no Go counterpart: the Go agent never logged it.
- `harness/familyclaw/journal_queries.py` reads the query from the old `[RECALL …] Query: '…'` line. Against a
  Go release with this change it finds no queries; it is not changed here.

### L5: routes and schemas

The route table, request models, response models and served spec come from the 1.3.3 openapi
(`tools/routesgen`, oapi-codegen, `tools/bindgen`, `tools/genresp`, `hscheck c3served`). A new route is
`stub-501` in `tools/routesgen/scope.tsv` until its handler lands. The seven session routes have the `L6`
phase. `genresp` maps a `oneOf` to `Any`; only `SessionTurnsResponse` uses it.

Ported:

- Operations report `started_at` (the earliest child `claimed_at` for a parent) and `completed_at`, over HTTP and MCP (`651d57f60`).
- Documents: `next_cursor` and `cursor` (urlsafe base64 JSON with `served`, `total`, `total_is_estimate`, `after`) and `tag_groups` (`f913d3434`, `a8778f4a7`).
- `POST memories/get`: up to 100 ids, `items` keyed by id and `missing` (`d567b4207`, `4125649a1`).
- The memory scan is paged by keyset `(created_at, id)` and no longer by offset (`368d402da`).
- `GET stats/summary` (`9686205b1`). The `created_at` timeseries also bounds `updated_at` (`11684f727`).
- `GET mental-models/search` shares one body with page search (`c7a5d560e`).
- A client disconnect cancels page search (both prefixes), mental-model search and the observation tree. The two searches answer 499 (`919ed3ef3`).
- Page create, update and delete routes write the audit log (`014ab790f`).
- `POST documents/delete`: bulk document delete by `document_ids`, `id_prefix`, `tags` with `tags_match`, and `metadata`. `dry_run` answers the counts. Otherwise the route queues one `delete_documents` operation, which the Go worker runs 100 documents per transaction, with the progress counts in `result_metadata` and one graph maintenance at the end. An empty selector answers 422. `delete_documents` is a slot type, a destructive audit action and an audited route (`75e6af0c0`).
- `POST memories/invalidate`: up to 1000 ids in one transaction, each id `invalidated`, `already_invalidated`, `not_found` or `not_curatable`, audited as `invalidate_memories`. The single and the bulk invalidate take the bank row first (`6038a52c4`, `75e6af0c0`).
- A memory is locked before its links are deleted: on document delete, replace-on-retain, the fact-type clear and invalidate (`81382cc6c`). The bulk delete path drops the links first, as upstream 1.3.3 does. DV-B1 lists the extension hooks the bulk routes do not run.
- The default bank template is applied whatever write creates the bank. A page folder as a bank's first write did not get it. Directive, mental model, page, folder, webhook and async-retain writes now share `banks.Service.WriteInBank`, which retries the whole transaction and applies the template after the commit, so webhooks and async retain also get the deadlock retry. A source scan keeps `EnsureBankExists` on a caller's transaction inside `WriteInBank` (`f0c89ac28`).

Not ported as tests: `test_bulk_document_delete_store_defaults.py` and `test_bulk_invalidate_store_default.py`
test the defaults an external memories store inherits, and the port has no store extension. The deadlock
test runs only the paths with a Go route (`delete_one` and `delete_many` have none). httpdiff
`testdata/http/bulk.jsonl`: 31 cases, 0 differing.

Not ported as tests: upstream `test_memories_timeseries_counts_every_row_in_the_window` needs retain and
consolidation with an LLM. The stats corpus covers the summary instead (19 cases, all equal to Python).

### L6: retention and the session turn index (PR 4 of 4)

- Maintenance: with sessions on and `SESSION_RETENTION_DAYS` > 0 (default 7), the retention sweep removes
  `session_moments` older than the window by `at` and `session_turns` by `created_at`. Both are keyed by
  `(bank_id, session_id, seq)`. A turn not yet saved into its session's document stays, unless the session
  has `document` off. The session row and its counts stay. The chunk SQL matches the 1.3.3 render
  (`testdata/sql/phase4/retention_session_{moments,turns}.sql`, two new cases in `render_sql_phase4.py`).
  `test_retention_removes_old_moments_and_saved_turns_never_an_unsaved_one` and
  `test_retention_removes_old_turns_of_a_session_that_does_not_save` are ported as
  `TestSessionRetention`, and the gate (sessions on, days > 0) as `TestSessionRetentionRunsOnlyWithSessionsOn`.
- Startup: a missing `idx_session_turns_text_search` is rebuilt the way `create_session_turns_native_index`
  builds it (GIN on `(bank_id, search_vector)`, `fastupdate = off`), as 1.3.3's text-search reconcile
  does. Verify no longer refuses that schema. Like 1.3.3, the reconcile skips a table that does not exist.
  `expected.fingerprint` was regenerated (`schemasnap -head`): the index moves to the optional section.
  `TestVerifyRebuildsIndexes` drops it too. This closes the Stage 1 note above.
- Session config: all 11 `HINDSIGHT_API_*SESSION*` keys of 1.3.3 are parsed with the same defaults and used.
  With this PR, `SESSION_RETENTION_DAYS` is used too.

### L6: the memory check (PR 3 of 4)

`internal/sessions.Service.check` ports `_check`: one reflect per settled moment (budget low, 600 tokens,
mental models excluded, 120 s), then the filters (`says_no_problem`, `retells_instructions`, `is_repeat`,
`_from_this_session`), `_source_of` for the quote, the bank-wide thought number under the bank row lock, and
the moment record with its trace. `runChecks` sets `checking_since` and runs the check after the take.
The handlers give the service the reflect service, `memories.Get` and `documents.GetChunk`.

- DV-S2 changes: the check runs; what is left is reflect's `abstain` and text-only evidence (L4, `111c24e53`).
- MCP: `internal/mcp/tools.SessionTools` holds the bodies of `list_sessions`, `search_sessions` and
  `get_session` (`_list_sessions`, `_search_sessions`, `_get_session`, `_clip_turn`, `_aware`). The catalog
  entries and the tools/list goldens are L5's (MCP registry); the three `register` lines follow them.
- Retain hooks: the `retain` outbox and "retain session" of 1.3.3 belong to store-owned memories
  (`MemoriesExtension`, D9), not to live sessions. `test_retain_outbox_session.py` is not ported.
- Ported tests: the check, source and numbering tests of `test_sessions.py` (`check_integration_test.go`: 21 tests
  for 22 Python ones) and `test_mcp_session_tools_list_search_and_read_within_hatchery_limits`. Not ported:
  `test_oracle_sessions.py` (Oracle, D9), `test_session_turn_store_routing.py` (extension turn stores, D9;
  `turn_snippet` is `ts_headline` in Go), `test_session_watch_question_behaviour.py` (a live model and an LLM
  judge on the 1.3.3 reflect with `abstain`, L4).
- Replay: `corpus/synthetic/S40-session-thoughts.yaml` (a rule, a request, an edit against it). Recorded
  against Python 1.3.3 with the local `qwen4-35b-a3b` through stage 1b's `local_upstream.py` (D-4, no
  spend): 12 chat and 7 embedding recordings. `hsrun repeat --server python --mode replay --runs 2`: identical,
  0 misses. Go misses on the retain chat (L1) and, after that, on reflect (L4).
- `harness/dump/tables.yaml`: `ms` is volatile (moment and trace-step durations) and `trace.steps` is
  unordered (`_trace_steps` sorts by start time in ms, which ties).

### L5: MCP

The catalogue follows 1.3.3: 44 tools on `/mcp/` and 41 on `/mcp/{bank}/`. The three session tools are
listed here; their bodies are L6's. The tools-list goldens and the edge-case corpus
(`tools/mcpcapture/edge_cases.py`) are recorded on 1.3.3. The 12 initialize goldens stay at 1.3.0 until
the version bump.

Ported:

- `search_mental_models`, over the same search as `GET mental-models/search` (`9d94be480`).
- `update_document`, destructive, over `documents.Service.Update` (`4e8166c42`).
- `observation_scopes` on `retain` and `sync_retain`, on the item only when given (`4e8166c42`).
- MCP recall shows the fact dates in the bank's `default_timezone`; HTTP recall stays UTC (`4e8166c42`).
- MCP recall sends each context once, in `contexts`, and a fact names it by `context_ref` (`fd1d0a5c6`).
- `/mcp/{bank}/` `initialize` carries the bank's `mcp_server_instructions` again (`f964e8428`, H-ST1).
- A legacy static-token 401 carries `WWW-Authenticate` (`10dbdc474`).
- `min_scores` on `search_pages` and `search_mental_models` is validated but not applied (`e06ec7614`,
  DV-M1; the engine side is L4's).

mcpdiff (both profiles): 25 of the 1.3.0 corpus's calls differ per mode, down from 43. The recall
`contexts` differences are gone. What is left belongs to other lanes: `proof_count` (L3), reflect
`abstained` and prompt token counts (L4), `search_pages` `scores` (L4), the empty-query recall and two
temporal recalls (engine), and `llm_requests` token counts in the dump. Of the 15 new calls for the new
tools and arguments, 11 are equal; the four searches with hits differ only on `scores` (L4).

Agent-days: 1. New deviation rows: DV-M1.

### L4: reflect, mental models and pages

- `cb97c9ebc` (length rewrite): an answer over its `max_tokens` budget made Go panic with
  `KeyError: 'question'`. The 1.3.3 trim prompts (`reflect/trim_text_user`, `reflect/trim_document_user`) have
  a `{question}` slot, and `LengthRewriteMessages` did not fill it. Python 1.3.3 does not crash: its f-strings
  pass the query (`_rewrite_to_length_budget(..., question=query)` on the done path and after the forced final
  synthesis). Go now passes `Params.Query` on both paths. Ported tests: the three `Question:\n…` asserts of
  `test_reflect_agent.py` (text rewrite after the synthesis, document trim); `reflect.length_rewrite`
  goldens 5/5. No deviation.

Reflect prompts, tools and the abstain loop (PR 2):

| Commit | Go | Tests |
|---|---|---|
| `4b8dfb644`, `2a8c23f06`, `aa615783d`, `a70a6b22d`, `939cb51cc` prompt text | `SystemPromptForTools` takes `IncludeRecall` and `IncludeExpand`: recall's level, workflow steps and `is_stale` line appear only when recall is offered; a single level gets its own header; the datetime section moved to `AgentUserPrompt`. `GetReflectTools` swaps the five recall-assuming sentences (`withoutRecall`). `ToolsLanguageRule(hasDirectives)`; the final system prompt adds the directive-precedence line and no longer escapes the mission (`2c4fa7689`) | `reflect` prompt goldens (805 cases, `render_goldens.py --check`), `TestGoldenTools` (256 variants), `toolschema` 226 hashes, `TestOracle` n=3000 |
| `8dfee9fbc` expand | offered only when `store_document_text` and recall (or observations with source facts) can give it an id with a chunk behind it; `expand` takes ids only (no `depth`, no document fetch) and a result is presented with aliases (`presentExpansion`) | present `TestOracle` n=30000; 4 ported `test_reflect_presentation.py` tests |
| `111c24e53` abstain and text-only evidence | `Request.Abstain` / `EvidenceTextOnly`, `ReflectResult.Abstained`; the abstain directive in the user prompt; a `done` that says nothing (free turn, closing call, empty synthesis) returns `abstained` with empty text; `based_on` then lists only the directives. HTTP `abstain` keeps `context` apart and returns `abstained`; MCP reflect dumps it. The sessions check sets both flags (DV-S2) | 5 tests of `test_reflect_abstain.py` (the two that need `evidence_is_sufficient_fn` are decision-model, D9); `text_only` presenter test |
| `55ac52f90` interrupted run | a timeout or cancel logs the completion line as `interrupted` with the agent turns so far; the wall-clock line carries `validate`, `profile`, `config`, `freshness`, `directives_and_pages`, `agent` timings | `test_wall_timeout_logs_the_trace_so_far` |
| `cedce9774`, `b96249ee0` (agent part), `410035a1f` (agent part) | `done`'s cited ids cap `maxItems` at 256; the warning for a closing reply with no `done`; Ollama and llama.cpp overflow wording | `structured_output` goldens, `TestIsContextOverflowErrorOllamaAndLlamaCpp` |

`testdata/golden/preview` is recaptured from Python 1.3.3 (`scripts/gate/previewcapture.sh`, 61 cases in `base`
and `lang`, both servers equal); this also refreshes the retain and consolidation preview files. The decision-model
providers of the reflect preview are 1.3.3's (`openai` and `gemini` added). Not in L4's packages and not done here:
the `tools_via_schema` JSON-string call (`b96249ee0`) and the `num_ctx` reflect budget in config (`410035a1f`).

Gates on this branch: G5.3 22 of 23 scenarios green; N02 differs only in the stored mental-model
`reflect_response` (its `based_on` facts lack their dates, `3f0792309`, the L4 refresh PR). `TestOracleOnSnapshot`
(`internal/reflect/tools`, the 1.3.3 snapshots of the pages PR): 3000 cases, 0 mismatches, against `expand` and
`search_observations` mismatches before. mcpdiff default and audit, multi and single: 0 differences. S40
(`scripts/p5/replay.sh S40`, `P5_PROFILE=exact-retain`, the profile it was recorded on): Python and Go 0 misses,
equal dumps and answers; `hsrun compare` differs only in SQL statement counts of retain (L1) and the worker claim
(L5). DV-S2 is closed.

### L3 recall (PR 1): proof_count, literal search text, recall SQL, wordless query, rerank context

| Commit | Go | Tests |
|---|---|---|
| `24ceb27dc` proof_count | HTTP `RecallResult`, MCP `MemoryFact` (recalled and source facts) and the reflect tools' fact dump carry an observation's stored `proof_count`; other types send null (`recall.RetrievalResult.ObservationProofCount`) | `TestRecallResultProofCountOnObservationsOnly` (port of `test_recall_proof_count.py`) |
| `dbc78b46d` literal `%` and `_` | `internal/db/like.Escape` with `ESCAPE '!'` on the memory list, graph view, entity list (both paths), the two tag lists and the bank and alias search; document search, bulk selection and stored-file deletion use the helper. Sessions (L6) and knowledge banks (D9) are not here | `like.TestEscape`; httpdiff `memories-read` |
| `691880e5f` floor outside the ANN scan | semantic arm, graph seeds and temporal pool apply the similarity floor to the nearest rows. The vchord, pgroonga and pg_search parts are D9 | recall SQL goldens |
| `c6087e251` id-first link expansion | `entity_scored`, `semantic_scored`, `causal_scored` rank ids, the `*_expanded` steps join the wide columns (refpatch 08 tie order) | recall SQL goldens, grid b |
| `cf1536c47` materialized candidates | the observation `candidates` CTE is `MATERIALIZED` and carries ids only | recall SQL goldens, grid b |
| `8120aa7d8` (SQL part only) | `EntityRowsForUnitsSQL`: an observation inherits entities only from sources inside its tag scope. The statement is shared by recall, graph view and curation; the graph view assembly and the rest of the commit stay with L2 | recall SQL goldens (`entity_map`) |
| `8a4563fde` tzdata (config part) | DV-31: a key naming a `tzdata` directory (`Europe`) raises in Python 1.3.3 (HTTP 500); Go keeps the 400 | `TestOracleZone` |
| `e82ed1eec` wordless query | the validator rejects a blank query only (`query must not be blank`); the engine answers a query with no words with the empty result after the bank check | `TestRecallQueryNotEmpty`, `TestPipelineWordlessQueryFindsNothing` (port of `test_recall_wordless_query.py`) |
| `0bf8178a2` rerank context cap | `rerank.Pairs` caps the context with `TruncateContextForPrompt` | `TestPortedPairsCapContext` |

`tools/pyoracle/gen_recall_sql.py` follows the new graph-seed text; `testdata/recall/sql` is regenerated from 1.3.3
(grids a, b, c). Checks: `go test ./internal/store/pg` (recall SQL goldens equal); httpdiff `memories-read`: 12 of
216 differ, all graph-view entity order (L2, `8120aa7d8`), and the `q=%` / `q=_` rows are equal; mcpdiff
(default, single, the 31 recall and reflect calls): 25 recall calls equal, the 6 reflect differences are
`abstained` and prompt token counts (L4); `TestOracleZone` green. `testdata/recall/http/main.json` still has the
1.3.0 422 message for a wordless query; stage 1b re-records it.

### L3 text2date

`8a4563fde` and `a5c7feca3` (D-1): recall's default date finder is text2date 0.1.3, ported to Go as
`internal/text2date` (pure Go, no cgo). It loads the shipped hs-date-1 weights (`go:embed`, 9.7 MB, F16 read as
float32), folds the LayerNorms and the attention scale into the matrices as `Parser._fold` does, and runs the
byte encoder and greedy decoder op for op (conv1d, LayerNorm without affine, fused qkv attention, cached decoder,
lowest token probability, 256 bytes, 24 steps). `resolve.py` is ported whole, with `holidays.json` and the
southern-hemisphere zones of `_is_southern` (`tools/text2date/data.py --check`). `temporal.NewQueryAnalyzer`
is `create_query_analyzer`: `HINDSIGHT_API_QUERY_ANALYZER=dateparser` keeps the dateparser analyzer, anything else
gives `temporal.Text2DateAnalyzer` (first range, both ends, whole naive days, read on the reference's wall-clock
day), with upstream's warning when `QUERY_ANALYZER_LANGUAGES` is set. `pipeline.Deps.Analyzer` is now the
`temporal.QueryAnalyzer` interface; the recall and reflect handlers, consolidation's runtime and the retain
driver test build it from the config. Config logs upstream's `Invalid query analyzer` warning.
`TEXT2DATE_MIN_CONFIDENCE` is honoured (default 0.5); `TEXT2DATE_WEIGHTS` is not (DV-L3T3). The child process
and its 10 s kill are not ported: Go runs the model in the calling goroutine (DV-L3T1).

Tests:

- Ported upstream `test_text2date_query_analyzer.py` (all but the two child-process tests) as
  `internal/temporal/text2date_test.go` and `internal/config/query_analyzer_test.go`.
- Corpus `testdata/text2date/` (`tools/text2date/corpus.py --check`): 8,662 rows: the 6,857 queries of
  `testdata/temporal/corpus.jsonl`, the 105 README examples, and 1,700 rows in the 16 languages text2date names
  (`tools/text2date/phrases.py`). Go equals Python 0.1.3 on all 8,964 pieces (chunks, codes, ranges): 100%.
  The largest difference of the lowest token probability is 4.95e-6. `accepted.jsonl` is empty (DV-L3T2).
- Oracle `tools/pyoracle/ns_text2date.py`, `HS_ORACLE=1 go test ./internal/text2date -run TestOracle`:
  chunks, encode, decode and resolve 100,000 generated cases each, 0 mismatches; code, parse and analyze
  10,000 each, 0 differences.
- `BenchmarkParse` (Apple M5 Pro, one goroutine): 5.0 ms for "what did I decide last week", 4.2 ms with no date,
  45 ms for a 260-byte text. Python 0.1.3 on the same machine (Accelerate): 1.1, 0.9 and 3.5 ms. The Go
  matrix kernel is scalar float32 (7.7 GMAC/s); a SIMD kernel would close most of the gap. The loaded parser
  holds 19.7 MiB of heap, once per process.
- After v0.3.0 the kernel became SIMD (`internal/text2date/kernel_*.s`, NEON and AVX with FMA3, 64 outputs per
  pass; a Go fallback for older amd64 CPUs). Profile before: 83% of the time in the scalar `matmul`. Same M5 Pro,
  macOS: 4.05 to 1.09 ms for "what did I decide last week", 3.2 to 0.92 ms with no date, 35.5 to 8.2 ms for a
  260-byte text; Python (Accelerate, which uses Apple's matrix coprocessor) 0.74, 0.64 and 2.2 ms. In a Linux arm64
  container on the same machine: Go 1.12, 0.93 and 8.5 ms, Python (OpenBLAS) 1.81, 1.40 and 7.2 ms. On amd64
  (EPYC 7763, GitHub runner): Go 1.74, 1.44 and 13.2 ms, Python 3.96, 3.07 and 11.5 ms. Taking 128 inputs at a
  time, to stay in the L1 cache, gave 20 to 27% there (EPYC 9V74); a hand-written `exp` gave 4 to 7% and was
  dropped. Rust was considered and not used: it would run the same vector instructions and need cgo, which ends the static binary.
  Corpus: 0 differences from Python with each kernel; `TestCorpus` checks every row under `-race` again.
- The first side-by-side benchmark against Python 1.3.3 showed more CPU per recall and reflect in Go. Changes, none
  of which alters an answer: a hand-written token splitter instead of `regexp2` (`internal/tokenizer/split.go`,
  505 to 44 us for 4 KB), `recall.CompareTieKey` stops at the first difference (it formatted dates and sorted tags
  on every comparison), JSON strings written in runs (95 to 26 us for 19 KB), gzip writers reused, and no
  reasoning-tag regular expressions on replies without the tag. Checked with the tokenizer, `pyjson` and
  `openaicompat` oracles (0 mismatches; every code point for the splitter).

### L3 recall (PR 2): fusion, temporal proximity, BM25 ceiling

| Commit | Go | Tests |
|---|---|---|
| `96745927a` fusion keeps every arm's score | RRF and interleave fill the fields the first-seen row lacks from the other arms' rows (`fusion.mergeRetrieval`, first non-nil wins, on a copy) | `TestPortedMergedCandidateCarriesEveryArmsScore`; `TestOracleFusion` now compares the merged row's similarity, bm25, activation and temporal proximity (fails without the change) |
| `3685ffa08` distance to the window | `windowProximity`: 1 inside the window, decay from the nearest edge, 0 outside a window of no length | ported `test_temporal_window_proximity.py` (pure parts); oracle `recall.row_proximity`, 50 000 cases, 0 mismatches |
| `e1f043f10` a span covering the day is on time | `rowProximity` replaces the midpoint best date | as above |
| `b46dfa705`, `26c4f842e` (BM25 part) | `text_search_extension_native_max_term_doc_freq` (default 1.0, off) drops common native query terms, keeping the rarest; the range check is in config validation | ported ceiling cases of `test_bm25_term_selection.py` |

`TestRecallHTTPGolden` (stage-1b `public-noindex` snapshot) on PR 1 + PR 2: 1 of 180 bodies differs (`en-0130`, a
German date only text2date finds); with the text2date PR merged as well, 0 of 180.

### L3 recall (PR 3): the H6 L01 tie

Stage 1b found L01 `28-locomo-q031` and `29-locomo-q033` not identical under H6. MockLLM extracts the same fact
from neighbouring chunks of one session (`session~5F3_0` and `_1`), so the RP-3 key reached the random id.
`chunk_id` (`COLLATE "C"`, `NULLS FIRST`) now goes before `id` in refpatches 03, 04, 06, 07 and 08 and in the Go
mirror (`recall.CompareTieKey`, the expansion CTEs, the spreading LATERAL). The recall SQL goldens are regenerated
and `applied.lock` is updated. The shared reference venv has to be re-patched (`scripts/harness/apply-refpatches.sh`)
after the merge.

| H6 L01, exact-mock | before | after |
|---|---|---|
| runs, pairs | 4, 6 | 6, 15 |
| `28-locomo-q031` differs | 6 of 6 | 0 of 15 |
| `29-locomo-q033` differs | 5 of 6 | 11 of 15 |
| replay misses | 0 | 0 |

The rest of q033 is a second tie. Consolidation turns the two twin facts into two observations (`OBS33` from `MU28`,
`OBS34` from `MU34`) that are equal in every field the key reads: text, times, tags, and a `chunk_id` that is NULL.
Only their sources differ. Whichever one wins the id tie also decides which graph expansion follows, so results
below rank 53 change. A content key would need the sources' chunks, which takes a join in every arm. This stays open
(see the PR).

`scripts/p3/gate.sh public` on this branch (base with #36, #37 and #40):

| Gate | Result | Cause | Owner |
|---|---|---|---|
| G3-B, C, F, G, H, J, K, M3a-graph-order, D-E5, D-E5b | pass | | |
| G3-A | fail | `TestOracleConsolidationRecall`: Go still scopes consolidation recall with all_strict/any, but 1.3.3 uses `exact` (`9965684c9`). It fails on the base branch as well | L2 |
| G3-D-E1…E4 (self), G3-E | fail | the Python reference against itself: in 1 to 4 of 4300 requests, a relative date resolves from the real wall clock instead of the frozen one (`sy-ru-13.sdk` "three days ago" gives 2026-12-16 against 2026-02-26; `dt-0036.hermes` "2 weeks ago" is the same). libfaketime falls through to real time now and then | harness |
| G3-I | fail | lint 0 issues; the unstable-sort check flags `slices.SortFunc` in `internal/store/pg/bulkdelete.go:240` (`81382cc6c`) | L5 |

### L2: consolidation prompts and pure functions (PR 1)

Branch `sync/l2-prompts`. Ported:

| Commit | Go change | Tests |
|---|---|---|
| `2c4fa7689` (consolidation side) | the mission and capacity note are joined after the input section is formatted, and the output-language directive after the system prompt is: braces in bank text reach the model as written | consolidation goldens; `render.call` and `render_batch` seeds now `ok` |
| `3056f383e` | no `(stated after this fact)` marks and no `newer_than_input_facts`; a change or end of an observation stated after the fact is its earlier state whatever the model wrote (`ToActions` lost its `marked` argument) | `TestAnOlderChangeNeverOverwritesALaterObservation` and three more `to_actions` tests; oracle `to_actions` |
| `fd955188b` | "stated after" compares `mentioned_at` cut to the minute (`core.StatedAt` replaces `LatestTime`); facts are ordered by full-precision `mentioned_at` | `TestAnEventDateOrASubMinuteGapDoesNotMarkAnObservationLater`; oracle `stated_at` |
| `1d7bfdc9c` | the earlier-state note is dated in the bank's time zone | `TestAnEarlierStateNoteIsDatedInTheBankZone` |
| `d88fb250d` | under a mission an older fact's change writes no note; the observation keeps its text and cites the fact | `TestAnOlderFactAddsNoNoteUnderAMission`; oracle `to_actions` with `earlier_state_notes` |
| `d7ed512f1` | a newer fact's change or end with no text is asked again (`Batch.BlankCorrections`, the re-ask's `{why}`); still blank, the batch fails fast (`IncompleteAnswerError`); a blank newer change is never written. The first reply goes through `llm.ValidateReply` (fields sent as JSON strings are decoded) | `TestANewerChangeWithNoTextIsAskedAgain`, `…LeftBlankTwiceFailsTheBatch`, `TestAnOlderFactLeftBlankIsNotAskedAgain`; oracle `call_with_one_reask` with `incomplete` |
| `e88bb71c0` | `_DedupDecision` keys `action`, `reason`, `text` (schema, model JSON, error order) | `TestDedupKeyOrderSurvivesOllamaAlphabeticalSort`; `llm/mock` goldens |
| `fb48894f1` | under strict schema the request carries one entry shape per verdict (`jsonschema.ConsolidationFactsStrict`); DV-L2A | `testdata/schemas/consolidation/facts-strict-{0,1,8}` |
| `3b7c5fa0e` | a fair round the quota cannot fill is topped up, one skipped fact per group in turn | `TestFairGroupSliceUpstream` (1.3.3 cases); oracle `fair_group_slice` |
| `6793f4b37` | a pending count at the 100,000 cap is logged as `N+`, and the round-limit line says `at least N` | `TestFmtPendingMarksTheCap` |

Harness: `tools/schemas/dump_schemas.py` compares the soft path's schema after parsing it (1.3.3 pastes it compact,
`d4d825b55`) and dumps the strict facts variants; only the consolidation schema files are regenerated here.
`tools/pyoracle/seeds.py` skips a namespace without `seeds()`; only `consolidation.jsonl` and `render.jsonl` are
regenerated. The consolidation prompt-preview goldens are recaptured (`scripts/gate/previewcapture.sh`, 61 cases a
variant, both Python servers equal). The retain and reflect preview goldens also differ at 1.3.3 and are left to L1
and L4.

### L4: pages and page search

Ported:

- Reflect's `search_mental_models` ranks with the page search ranking: BM25 over the whole page text fused
  with the page vector, the tag scope and `exclude_ids` pushed into each arm, `max_results` held to 1-50, and
  the bank's `enable_text_search` reaching the ranking. `pages.Ranker` is the shared body of
  `_rank_mental_models`; reflect calls it on the connection it holds (`d2e5e416e`). The tool-schema text of
  that commit is the L4 lead's.
- `min_scores` on page and mental-model search: `semantic` gates the vector arm and `keyword` the BM25 arm,
  each only its own arm, on the fused, vector-only and BM25-only paths; `reranker` or `final` is a 400. Each
  hit carries `scores` (`final`, `semantic`, `keyword`) instead of `score`. Over HTTP the floors arrive as a
  JSON-encoded query parameter, checked before the route's own parameters as `_page_min_scores` is; the MCP
  tools hand them on, which closes DV-M1 (`e06ec7614`).
- Renaming or moving a page onto a taken name answers 409 `A page named '<name>' already exists in this
  folder`, and the whole patch rolls back (`5184b14b5`).
- `detail=basic` on the page tree and the mental-model list skips the staleness check; on a single mental
  model it reads as `metadata` (`3e2fd7cfd`).

Ported tests: of `test_pages.py`, `TestSearchMinScores` (5 tests),
`test_move_onto_a_taken_page_name_is_a_conflict`, `test_rename_onto_a_taken_page_name_is_a_conflict` and
`test_detail_basic_skips_the_staleness_check`, in `internal/httpapi/handlers/pages_catchup_integration_test.go`
with a bag-of-words embeddings endpoint; of `test_reflect_tools.py`,
`test_tool_search_mental_models_finds_an_answer_deep_in_a_long_page`,
`test_tool_search_mental_models_honours_the_keyword_switch_and_clamps_the_limit` and the reworked
`test_tool_search_mental_models_exact_empty_scope_selects_global_models`, in
`internal/reflect/tools/search_integration_test.go`. The `test_mcp_tools.py` tests of these commits were
already ported by L5 (`TestPortedSearchMinScores`, `test_update_onto_a_taken_name_is_a_tool_error`); their
fixtures now carry `scores`. Not ported: the SQL-text tests of `test_page_search_text_search_disabled.py`
(the httpdiff entries below run each path), `test_store_owned_bank_refuses_floors` and
`test_rank_mental_models_hands_the_tag_scope_to_an_external_store` (extensions are refused at
startup, DV-09), `test_reflect_ranks_pages_like_the_page_search_does` and the other system tests (they need LLM
recordings), and the client, CLI and docs parts.

Checks: `TestOracleOnSnapshot` (`internal/reflect/tools`, snapshots rebuilt on 1.3.3 with
`scripts/p5/tools-snapshot.sh`): `search_mental_models` 0 of 600 cases differ, against 495 before this
change; the `expand` and `search_observations` mismatches there are other L4 work. httpdiff
`testdata/http/pages.jsonl`: 252 requests, 0 differing (41 new: floors on each path, refusals, bad input,
`detail=basic`, conflicts); `testdata/http/mental-models.jsonl`: 101, 0 differing. mcpdiff on the page and
search tools (`--only`, both modes): 0 differences, with four new calls. The `search_pages` `scores` row of
the drift map is green.

New deviation rows: DV-L4P1 (the bad-JSON text of `min_scores`). DV-M1 is closed.

Stage 3b closed DV-L4P1: `pyjson.JiterError` gives jiter's message for bad `min_scores` JSON (pyjson oracle
`Jiter`, 100000 cases, 0 differ).

### L2: observation scope and sweep locks (PR 2)

Branch `sync/l2-observations`. Ported:

| Commit | Go change | Tests |
|---|---|---|
| `8120aa7d8` (rest of it) | the graph view takes an observation's entities from the store's scoped rows (`EntityRowsForUnitsSQL`) and no longer copies its sources' rows; the entity list's observation rows (`VisibleEntityMentionsSQL`) inherit only from sources in scope (`SourceInObservationScopeSQL`) | `TestObservationEntitiesStayInScope` (memory view, graph view, entity list); graphview oracle 20000 cases; httpdiff `memories-read` 0 of 216 differ, `entities` 0 of 136 |
| `9965684c9` | dedup and consolidation's recall match observations of exactly the fact's scope (`tags_match="exact"`; the empty scope reads untagged observations only) | `TestObservationSearchMatchesTheScopeExactly`; oracle `TestOracleConsolidationCall` |
| `08ee81773` | the dedup probe reads the dense arm only (no keyword arm) | `TestDedupProbeSkipsKeywordArmAndMatchesTheScopeExactly` |
| `66a1d4d7f` | the stale-observation sweep reads the citing observations again after locking, until a read finds nothing new to lock | `TestStaleSweepCatchesObservationCommittedAfterItsRead` |
| `ddd9317cc` | the liveness preflight before the embed reads without row locks (`Store.LiveSourceIDs`) | `TestLivenessPreflightTakesNoRowLocks` |
| `9ea72760e` | `tag_groups` makes a tagged model a refresh candidate only when it holds a list | `TestNullTagGroupsModelNotACandidateForUntaggedRun` |

Harness notes:
- The race test does not monkeypatch the read as upstream does. The sweep's lock waits on the racing
  transaction's `FOR SHARE`, and that transaction commits its observation once the sweep waits. This
  is the same interleaving; it fails on the old sweep.
- The null `tag_groups` test checks the candidate predicate directly, where upstream spies on the
  staleness check.
- The `test_observation_entities_scope.py` recall and tree cases share `EntityRowsForUnitsSQL`,
  which L3 already scoped; they are covered by the store test.

### L4: mental-model refresh

Refresh semantics and the delta refresh of 1.3.3. Upstream tests were ported first, then the code.

- `705c34aa0`: the delta synthesis context has no time rule. The prompt came with #21, and the
  `memory_engine` change is a comment only. Ported: `test_refresh_context_gives_time_advice_to_full_refresh_only`
  (`refresh.TestRefreshContextGivesTimeAdviceToFullRefreshOnly`).
- `bfee3a376`: the grounding lookup runs in both modes. A full refresh with nothing left in scope empties a page
  whose whole source is gone. A kept page keeps its `based_on`, and a partly retracted one needs no unsay.
  Ported as `execute_test.go` rows (`full/source-gone-empties-page`, `full/kept-page-*`, `full/partly-retracted-*`).
- `2701666b0`: an emptied page with a `response_schema` skips structured-output extraction and succeeds.
  Ported: `TestEmptiedPageWithAResponseSchemaRefreshes`.
- `c2aac0584`: the refresh write is a compare-and-set on the content it started from
  (`mentalmodels.Update.RefreshBaseline`, `refuseIfMoved`). A clear or edit made while the LLM runs defers the
  task (`tasks.DeferOperation`), and `HandleTask` records no failure for it. Ported: `TestChangeDuringRefreshSurvives`
  (clear and edit, with a real and an empty answer) and `TestUnchangedPageStillRefreshes`.
- `063e396f1`: the watermark stays below the oldest still-open write (`PGStore.OpenWritesFloor` over
  `pg_stat_activity`, `capBelowOpenWrites`). The `mm.scope_watermark` oracle takes the floor. Ported:
  `TestOpenWritesFloorSeesAnOpenWrite`, `TestDeltaRefreshKeepsAWriteThatCommitsOutOfOrder` and the
  `watermark/*` rows.
- `9da82330b`: a blank delta reply, or one without `operations`, is refused and asked again. A second blank
  reply fails the refresh with the document and watermark untouched. Ported: the `internal/doc` blank-reply
  cases and `TestBlankDeltaReplyPreservesDocumentAndWatermark`.
- `8fcc7d992`: an attempt no longer pauses automatic refresh. `tasks.Classify` pauses through the new
  `Effects.PauseAutomaticRefresh` once no retry is left, unless the failure is temporary (`transientRemote`).
  The wall timeout pauses on its own. The `worker.dispatch` oracle records the pause, and the 27
  `refresh_mental_model` cells of `testdata/errors/dispatch_matrix.json` are regenerated. Ported:
  `TestRefreshPausesOnlyOnceRetriesRunOut`; `TestHandleTaskRecordsFailures` no longer expects a pause.
- `3f0792309`: fact dates go into `based_on` and onto the delta fact lines, in the bank's `default_timezone`
  (`delta.FactDates`, `DeltaPrompt.TZ`). Sections added at the same anchor keep the order they were sent in. The
  `DeltaOperationList` schema description is updated in `testdata/schemas/delta/operations`. Goldens:
  `TestGoldenSystemPrompts` (prompt size 13830), with the `deltap` oracle drawing dates and zones.
- `3ecff919d`: nothing changes for one model, because `RequestDeltaOperations` already refuses what `_refusal`
  refuses. The chain failover (`accept_reply`, `multi_llm`) is D9 (DV-L4M2).

Skipped:

- The delta-gate part of `3f0792309` and `test_mental_model_delta_gate.py`: there is no gate (P5-DV-13, DV-L4M2).
- The `_evidence_line` refactor in `reflect/agent.py`, which belongs to the L4 lead.
- The 9 `knowledge_ingest` cells of the dispatch matrix that differ at 1.3.3 (D9). They keep the old golden.
- `internal/prompts/preview`: there is no delta part. `TestReflectGolden` (reflect system prompt) belongs to the
  L4 lead and `TestConsolidationGolden` to L2.
- `tools/schemas/dump_schemas.py --check --only schemas` fails at 1.3.3 on the 1.3.0-era `_wire_schemas` check
  (retain, "the provider's request differs"). The delta schema was dumped without that check. This is open for stage 0 or L1.

Outside L4, each a minimal change: `internal/httpapi/handlers/mmrefresh.go` passes the bank zone;
`internal/tasks/classify.go`, `internal/worker/{execute,walltimeout}.go` and `tools/pyoracle/ns_worker.py`
carry the pause. Agent-days: 1. New deviation rows: DV-L4M1, DV-L4M2.

### L2: merges, re-ask stamps, retracted pages, observation tree (PR 2b)

Branch `sync/l2-consolidation-2b`. Ported:

| Commit | Go change | Tests |
|---|---|---|
| `e88c9942f` | a create folded into its twin is reported `merged`, not `created`; an update whose rewrite folds into a twin is `multiple` (updated 1, merged 1); scope passes add up `merged` too, so `observations_merged` is no longer always 0. The prompt part ("Marta" / "Marta Ruiz") came with the stage-0 prompts | `TestProcessBatchReportsMergedWhenCreateFoldsIntoTwin`, `TestUpdateFoldedIntoTwinIsAnUpdateAndAMerge` |
| `f3eecc0f5` | the job passes the facts it may ask again (`Pass.ProcessReaskable`); the write transaction leaves unstamped those the response did not address. On the multi-scope path a fact an earlier scope acted on is not held back, and the last scope's skip reason wins | `TestUnaddressedReaskableFactIsNotStamped`; `TestReaskStampUpstream` (the four tests of `test_consolidation_reask_stamp.py`, all fail without the change) |
| `85f5e34be` | after a run, every `refresh_after_consolidation` page the tag prefilter skipped is asked whether its grounding cites a memory that is gone, and refreshed if so (`submit.HasRetractedGrounding`, shared with the delete sweep) | `TestConsolidationHookRefreshesATaggedPageWhoseGroundingIsGone` (fails without the change) |
| `9c40e7861` (tree, submit) | the tree build is sparse: per-node feature slices, seed overlap only against seeds sharing a row, sparse assignment, parent entity counts once per folder, related topics through an entity index with ties to the lower leaf; the dense centroids, `argsortNP` and `pairwiseSum` are gone. Entities are read 5,000 observations a query, the entity map dedupes with a set. The bank-wide consolidation dedupe ignores a pending row without `task_payload` | `TestALargeBankWithManySmallSubjectsBuildsInSeconds` (20,000 observations: 40.5 s and 1.4 GB RSS before, 0.18 s and 0.23 GB after); `TestObservationTreeIsTheSameWhenEntitiesAreReadInPages`; `TestConsolidationSubmitAtomicDedup/APendingRowWithoutATaskDoesNotSwallowTheNextSubmit` |
| `393f9e37b` | one build per bank at a time (`Service.lock`, a waiter whose request ends leaves the queue); the build stops with the request context (`BuildContext`), checked per node split and per related-topic leaf | `TestTreeBuildsOneAtATimePerBank`, `TestAStoppedBuildReturnsInsteadOfFinishing` |

Checks: tree oracle against 1.3.3, 5,000 random banks and the new `TestOracleLargeBank` (3,000, 8,000 and
20,000 observations): 0 mismatches. The old dense Go build also matched on these banks, so the change is
speed and memory, not output. The tree's 499 on disconnect was already in the L5 middleware.

Not ported: the job-level merge-stats tests (`test_dedup_create_fold_is_reported_as_a_merge` and the job part
of the update one) need a dedup probe and verdict scripted through the job; the job's `merged` counter was
already there and the batch result is covered by the unit tests. The LLM evals of `e88c9942f` and the system
story of `85f5e34be` need recordings. Vision flags and the OpenAI timeout of `9c40e7861` are L5's.

### L2: a provider outage retries the operation later (PR 3)

| Commit | Go |
|---|---|
| `f1af22707` | `RequeueFailedConsolidation` reads the failed ids, then clears them 1,000 ids per `UPDATE` (`pg.RequeueBatchSize`) and returns the rows it cleared |
| `de093996c` | a single-fact batch that still fails on a transient error or a 402 returns `BatchLLMResult.Outage`; `Pass.recordOutage` counts it (`RecordConsolidationOutage`, at most once per 1,800 s) and returns the error while the count is below `consolidation_max_outage_retries`, so the worker retries the operation; past the bound the fact fails as before. `mark_consolidated` (not failed), requeue, restore and edit clear the two outage columns |
| `da27ef6c5` | first version: a single fact failing on an outage is not marked failed (the batcher raised it); `de093996c` replaced the raise with the result field above |

- Worker side: no change. `tasks.Classify` already retries any consolidation error that is not 401/403 or a
  refused credential with the 5 s to 1,800 s backoff, and a 402 is not in that set.
- Tests: `TestProviderOutageDefersUpstream` (5xx, timeout, 429 without reset, 402, a 400 still fails the fact,
  an outage mid-run keeps the committed half, recover across batches),
  `TestAFactThatAlwaysFailsOnAnOutageGivesUpAfterTheBound`,
  `TestOutageCountsAtMostOncePerIntervalAndResetsWhenTheFactConsolidates`,
  `TestConsolidateBatchReportsAnOutageOnOneFact`. The defer and bound tests fail without the check.
  The bound test moves `consolidation_outage_at` back an hour between runs; upstream patches the interval to 0.
- `render_sql_phase4.py`: `_record_mental_model_refresh_failure` lost `pause_automatic` in 1.3.3, so the
  case no longer passes it. Re-rendered here: `mark_consolidated`, `mark_consolidated_requeue`.
- Not ported: `test_consolidation_outage_count_oracle.py` (Oracle backend) and
  `test_21b_consolidation_outage.py` (embed system story).
- Also fixed: `upstream_consolidation_p422b_integration_test.go` did not build after L4 dropped `depth` from
  `tools.Expand`.

### L2: phase-4 goldens and gates (PR 4)

- `render_sql_phase4.py --check` renders every 1.3.3 golden again (the `pause_automatic` fix is in PR 3). Four
  files changed after L1's #50: `release_own_tasks` (a signalled stop spends no retry, `#7060`; Go already had
  `queue.ReleaseOwnProcessingTasks`), `record_mental_model_refresh_failure` (the pause moved to the worker; Go
  already did that with L4, so `TestGoldenSQLRefreshFailure` now reads two statements), and
  `retention_audit_log` / `retention_llm_requests`, whose CTE bodies 1.3.3 writes on one line. Go's purge SQL
  (`maintenance.retentionChunkSQL`) now uses the same text; only whitespace changed.
- Gates, on this branch (PR 2b, PR 3 and `origin/sync/1.3.3` at `5281d7de`, with the thread-safe
  libfaketime of #54, `HS_NO_CACHE=1`):

| Gate | Result |
|---|---|
| `phase4.sh --prod --quick --only G4.1` | pass: golden SQL files identical, 9 GoldenSQL tests |
| `phase4-replay.sh --sets consolidation,plus-consolidation` | 22 of 22 green, 0 misses |
| `phase4-replay.sh --sets queue,maintenance,webhooks` | 27 of 27 green, 0 misses |
| `phase4-replay.sh --sets synthetic,locomo` | 30 of 31 green, 0 misses. `S21j-reprocess` differs by one SQL line: in `03-reprocess` Python reads `result_metadata` 5 times, Go 4. The extra read is `_operation_committed_document` of `7ff344e46` (reprocess resume, triaged port, L1), not ported yet |

- `go test -tags driver ./internal/consolidation/`: every pair identical, 0 misses (snapshots c01 to c06, re-ask,
  process c01 to c08, process writes; 1,175 s).

### L2: exit

Drift-map rows of L2 (`docs/reports/catchup/drift-1.3.3.md`), measured again on this branch:

| Row | Before | After |
|---|---|---|
| `consolidation` TestDedupPromptContractRequestsJSONNotKeyValue, TestCallWithOneReaskAsksOnceWithTheErrors | fail | pass (PR 1) |
| `llm/mock` TestGolden (`_DedupDecision` key order) | fail | pass (PR 1) |
| `prompts/consolidation` TestValidateReplyErrors, TestReaskListsTenErrors | fail | pass (PR 1) |
| `prompts/reflect` TestGolden, consolidation rows | 40 goldens | pass |
| `prompts/preview` TestConsolidationGolden | fail | pass |
| `harness/oracle` TestSeeds `consolidation.latest_time`, `build_observations_for_llm` | 2 | pass |
| `graphview` TestOracleAssemble | 9147 of 20000 | 0 (PR 2) |
| httpdiff graph `entities` / `entityName` | 12 requests | 0 (PR 2: `memories-read` 0 of 216, `entities` 0 of 136) |
| phase4-replay | 15 of 18 reached scenarios miss (prompts) | 0 misses in 80 scenarios; 79 green, `S21j-reprocess` waits on L1 (`7ff344e46`) |

Lane PRs: #38 (PR 1), #45 (PR 2), #49 (PR 2b), #52 (PR 3), this PR (PR 4). Deviations: DV-L2A (PR 2); none
added after it. Not ported, listed in the PR sections: job-level merge-stats tests, the LLM evals and the
system story of `e88c9942f` / `85f5e34be`, the Oracle-backend outage count test, and `test_21b_consolidation_outage.py`.

### Leftovers: the LLM and config parts of `b96249ee0` and `410035a1f`

| Commit | Go | Tests |
|---|---|---|
| `b96249ee0` (`tools_via_schema` part) | `toolschema.CallsFromReply` reads a `call` sent as a JSON string as the first object of the stripped string, whatever trails it (`decodedCall`, `pyjson.RawDecodeString`); a string that is no object stays a violation | `TestACallSentAsAStringWithAStrayBraceIsReadAsTheCall` (free, forced) and `TestACallSentAsAStringThatIsNoObjectIsCorrectedOnce` (ports of the two new `test_tools_via_schema.py` tests; both fail before); the `toolschema` oracle draws string calls with stray text: 30,000 cases, 0 mismatches (with the change undone it fails) |
| `410035a1f` (config part) | with no explicit `REFLECT_MAX_CONTEXT_TOKENS` and an `LLM_OLLAMA_NUM_CTX`, the budget is `max(1, min(100000, int((num_ctx - reply) * 0.9)))`, `reply` the completion cap or a quarter of the window, when the reflect or refresh provider or any `LLM_`, `REFLECT_LLM_`, `MENTAL_MODEL_REFRESH_LLM_<n>_PROVIDER` member is Ollama (case-insensitive); the "leaves no room" warning. The port runs no chains (D9); only the budget reads the member providers | the four new `test_config_validation.py` tests (`reflect_budget_test.go`); `TestOracleReflectBudget` (600 environments against `from_env`, 0 differences; 39 with the step removed) |

The Ollama native path's 4xx retry rule of `410035a1f` has no Go counterpart: Go never uses the native path
(P2-DV-11, amended). Its test `test_ollama_native_retries_only_what_can_succeed` is not ported.

### Leftovers: oracle seeds, the H6 L01 tie, the frozen clock

- `tools/pyoracle/seeds.py --check` failed on the tree. Since P4.15 `ns_webhooks` had no `seeds()`: the tool
  stopped there, so its two `webhooks.deliver` seeds were written by hand and later namespaces never reached the
  files. `ns_webhooks.seeds()` returns those two cases (`webhooks.jsonl` unchanged). Regenerated, none of it 1.3.3
  lane work: `anthropic`, `gemini`, `mcpargs` (new files; P2.13, P2.14, P5.24), `difflib`, `mm`, `pages` (p5gen,
  P5.18-P5.20), `embeddings` (TEI, #16), `jsonschema` (P5.13), `recall` (P5.30). `TestSeeds`: 2228 seeds, each
  with its expected class. `tools/pyoracle/selftest.py` now gets past the stale check and lists 27 registered
  functions with no successful seed (text2date 7, reflectp 6, mcpencode 4, others); not fixed here.
- H6 L01 `29-locomo-q033` is a known tie (H-72), not a reference patch: `harness/dump/tables.yaml`
  `accepted_steps` moves that step's response diffs to the pair report's `accepted` list. H6 L01 (exact-mock,
  6 runs, 15 pairs), three times: identical, 0 misses; the step was accepted in 9, 12 and 11 of 15 pairs (the third on the MT libfaketime).
- The G3-D/G3-E Python self-diffs came from the plain libfaketime (H-73). On the Mac `FindFaketime` fell back to
  Homebrew's library unless `build-faketime.sh` had been run, and only `phase0-gate.sh` ran it. The plain build's
  `read_config_file` races between threads, so a thread now and then reads real time (8 threads x 20,000
  `datetime.now(UTC)`: 12 to 15 real reads, 0 with the MT build). `FindFaketime` now refuses the plain library;
  `setup-ref.sh` builds the MT one. `scripts/p3/gate.sh public --only G3-D-E1,G3-D-E2,G3-D-E3,G3-D-E4,G3-E`
  (`HS_NO_CACHE=1`), twice: all 9 gates pass, `python_self_diff` 0 in each self run (before: 1, 4, 1, 1 and G3-E
  red). The S30 `13-reflect` replay miss of stage 1b fits the same cause (the reflect prompt carries the time);
  it was not re-run here.

### Stage 3: the system tests at 1.3.3 (G4.7, G5.6)

- `harness/systest` is the v1.3.3 `hindsight-system-tests` (76 files changed since v1.3.0; 564 elements, 499
  before) plus the harness changes of H-13. Upstream 1.3.3 names its pg0 instance after the checkout and picks a
  free port; the harness keeps the fixed `HINDSIGHT_SYSTEST_PG0=name:port`, which the gates drop and the
  invariants hook connects to. `setup-systest.sh` exports the client and `bank-llm-routing` from v1.3.3 to
  `.ref-v1.3.3/`.
- The systest baselines move to `baselines/python-1.3.3/` (the other files of `baselines/python-1.3.0/` stay).
  `systest.json`: 6 runs on the 1.3.3 wheel, 562 passed and 2 skipped (ONNX) in each; no flaky test, since
  1.3.3 fixed the test_95 race (#7228, H-ST2) and story 114 now passes on the freeze (H-ST1).
  `systest-phase4.json`: `phase4-full.txt`, 122 passed in each of 3 runs.
- Scope (`scope.yaml`, P5-DV-22): the 66 new elements are in scope except 9, which name existing rows:
  knowledge banks (`test_110` 1, `test_113` 1, `test_118` ingest; DV-04), the page-edit chain (`test_123`;
  DV-19), the review extension (`test_95d` 1; DV-09), reflect abstain on the decision-model server
  (`test_47_reflect_abstain` 3; P3-D8) and the caller's OpenTelemetry trace (`test_119`; DV-L5A). 446 in
  scope, 118 out.
- G4.7 lists (`phase4-prod.txt`, `phase4-full.txt`) add the 1.3.3 queue and consolidation stories 21b, 125
  (retried append, scope entities), 127 (wider scope) and 128 (missioned scope).
- `scripts/p5/stublog_diff.py` also compares stories 120, 121, 126 and 127, and masks the session ids of
  `test_47_live_session` (`live-<8 hex>` and the like, made by the test).
- Of the 8 G5.6 regressions of the stage-3 report, 7 were the 1.3.0 suite: `test_115` (rewritten for
  `d61be0d44`), the 5 `PageSearchResult` parse failures (the 1.3.0 client) and `test_19` (1.3.3 logs
  `query_length=` instead of the query). `test_34` reranker outage was Go: the refresh error dropped its cause, so
  the last-attempt pause check did not see the 503 (#68).
- `systest-p5-requests.jsonl.zst` (H-60) is collected from 18 Python 1.3.3 runs: the 6 full runs and 12 runs
  of the phase-5 stories (4 at the suite's 500 ms poll interval, 2 each at 250, 120, 60 and 20 ms).
- Results with #68, `HS_NO_CACHE=1`, one heavy run at a time: G5.6 (`scripts/p5/systest.sh --runs 2
  --strict`) required 446, passed in both Go runs 446, regressions 0; the stub requests of the phase-5 stories
  differ from the 18 Python runs in 0 places in either Go run. G4.7 (`phase4.sh --full --only G4.7`, 3 runs of
  `phase4-full.txt`): 121 of 121 baseline tests pass in every run, 1 deselected by its skip row, no problems.

### Stage 4: the Linux recall job (PR #80)

- `linux-platform.yml` `recall` failed on PR #80. Every scenario after L01 stopped at its startup check: a
  consolidation of L01 was waiting for `next_retry_at`, with the error `Failed to generate batch embeddings:
  ... replay_miss`. That error came from the Python reference: the snapshot is built by Python only. L01 had 4
  chat misses on Linux. Its 1.3.3 consolidation prompt lists each fact's closest observations in recall order,
  and two of them were near-tied (H-31). With the 1.3.3 outage retry (L2, #52) the failed consolidation stays
  pending instead of failing, and the next scenario's worker picked it up under that scenario's recordings.
  The startup check was right.
- Matching the prompts up to the closest-id order and the O1..On numbering (tried on the branch, not kept) got
  the first 11 of 31 scenarios through. S19 still missed: one observation fewer made its list on Linux. The
  real-LLM recordings cannot be recorded again in CI, so the job now restores the Mac build of public-noindex,
  committed as `testdata/recall/fixtures/public-noindex.dump` (2.4 MB, public recordings only), and checks it
  against the lock (H-74), as `scripts/p3/gate-linux.sh` already did.

## v1.3.0..47831d5, 2026-12-15 (rehearsal, P6.20)

A triage rehearsal on a real range. Nothing was ported. `47831d5` is upstream `main`, not a release: no tag
follows `v1.3.0`. The prod Python, the Go rollback target and every gate stay at 1.3.0. A real cycle starts
from the next release and repeats this triage on the full range.

Input: `go run ./tools/upstreamdiff --from v1.3.0 --to 47831d5 --out out/p6/upstream`. 23 commits (8 port,
14 defer, 1 skip proposed), 12 server files +333/−118, 0 unknown files, 0 alembic revisions (head stays
`kbtok1a2b3c4`), 2 prompts with changed pin text, 1 openapi operation, 1 new config key, 14 Hermes plugin files.

### Decisions

| Commit | Subject | Proposal | Decision | Why, and the consequence |
|---|---|---|---|---|
| `966089d23` | hermes: recall_max_tokens_mode=split | defer | defer | familyclaw runs plugin 1.2.4 (D-R9) |
| `2a6131085` | hermes: small fixes from issue triage | defer | defer | plugin |
| `4bf1fdaa0` | mcp: `search_knowledge_bank` enable_reranking | defer | skip | the tool belongs to knowledge banks (D9) |
| `ab6304542` | hermes: dated recall lines, strip patterns, session_context | defer | defer | plugin |
| `ada0d95ba` | admin test; local-ml warning names `rrf` instead of `none` | port | skip | the warning is about local models, which Go does not have (D9); Go prints no such warning |
| `0d4c55773` | hermes: mirror_builtin_memory | defer | defer | plugin |
| `e20ee1eef` | hermes: pre-compress checkpoint (API v2) | defer | defer | plugin |
| `2a06f0558` | hermes: label turns of another agent | defer | defer | plugin |
| `bfd9c57a3` | hermes: page tools | defer | defer | plugin; Go already serves the pages routes (P5.20) |
| `7b027d5b0` | hermes: per-chat settings | defer | defer | plugin |
| `bd816192f` | hermes: store corrections | defer | defer | plugin |
| `c494ba4d2` | dry-run ignores the deprecated `agent_name` | port | port | `POST …/memories/dry-run-extract` is implemented (`docs/routes.tsv`); the response for a request with `agent_name` changes, so the dry-run corpus cases that send it are re-recorded |
| `61c01ecbe` | pg0: an instance already running is used | port | port | Go owns pg0 in the go-only topology (DF-DV-38); low risk, startup path only |
| `6636f4f8a` | docstring of `list_banks_by_write` | port | skip | a comment, no behaviour |
| `40d0a89f7` | retain: neighbouring chunks as context, `RETAIN_CHUNK_CONTEXT_TOKENS` | port | port | prod path; the new setting defaults to 0, where the user message is byte-identical (the new sections are empty), so cassettes do not change; the prompt lock still needs the new strings (`extract.py --check`), and a case with the setting on |
| `e5f2b5e16` | llm: OpenRouter attribution headers | port | port | prod calls OpenRouter (17-prod-facts); only request headers change |
| `27cf37f56` | hermes: relayed pages are not own experience | defer | defer | plugin |
| `00c9d19e2` | retain: a task order is a decision, not a preference | port | port | prompt change on the prod path (`retain/concise_guidelines`): new lock and goldens, and every retain cassette of phases 2, 4 and 5 is re-recorded (D13 budget); defer it and the family server keeps storing task orders as preferences, which upstream measured as 43/45 against 45/45 retain evals |
| `151ed2f10` | hermes: unsent retains kept on disk | defer | defer | plugin |
| `5184b14b5` | pages: rename onto a taken name answers 409 | port | port | pages are ported (P5.20) and Go follows 1.3.0, which answers 500 |
| `bc2e5ff2e` | hermes: first message recalls its own memories | defer | defer | plugin |
| `720ba3454` | knowledge: PyAV 19 | skip | skip | D9 |
| `0aca9f80e` | hermes v2.0.0 release | defer | defer | plugin; if familyclaw moves to 2.0.0, compare the routes it calls with `docs/routes.tsv` first |

Summary: port 6, defer 13, skip 4. Migrations: none. Prompt changes: 2 on the prod path, both port; one is
inert at the default setting. Estimated port effort, if this range shipped as a release: about 2.5 agent-days,
most of it the re-recording that `00c9d19e2` forces.

### Overlay rehearsal

The same session rehearsed the migration overlay on the last real revisions, `v1.2.1..v1.3.0`
(`go run ./tools/schemagate -rehearse-overlay v1.2.1..v1.3.0`, files in `testdata/schema/rehearsal-1.2.1/`):
the three knowledge-bank revisions written as SQL bring a v1.2.1 schema to a dump equal to the one 1.3.0
creates. Report: `docs/reports/phase-6/P6.20.md`.

Agent-days: 0.25 (triage). New deviation rows: none.
