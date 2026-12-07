# 18. Phase-0 checks

Results of the phase-0 checks (C1–C24) and the v1.3.0..47831d5 delta audit; one section per task.

## P0.2 Reference environment and the v1.3.0..47831d5 delta

### Wheel vs tag

`scripts/harness/setup-ref.sh` installs `hindsight-api-slim==1.3.0` from PyPI (wheel only, `--no-deps`) into
`.venv-ref` on top of the prod freeze (17 Appendix A). The sha256 of all 399 files under `hindsight_api/**` is
`harness/ref/hindsight_api.sha256`. The same manifest computed over
`git -C reference archive v1.3.0 hindsight-api-slim/hindsight_api` is **identical** (399 files, 0 missing, 0 extra,
0 changed; `runs/setup-ref/archive-diff.txt` empty). So the v1.3.0 tag is the source of the PyPI wheel, and the
tag can be quoted wherever the wheel is meant. The check against prod site-packages is P0.15 (MAC-ONLY).

`pip freeze` of `.venv-ref` equals Appendix A byte for byte (187 lines, macOS arm64, 2026-12-04); `pip check`:
"No broken requirements found"; pip 26.3 as on prod. Not yet run on Linux.

### Дельта v1.3.0..47831d5

`git -C reference log v1.3.0..47831d5 -- hindsight-api-slim` = 12 commits. Notes 01–16 quote 47831d5; their line
numbers stay as they are. A claim below marked **changed** is wrong for the reference (1.3.0 / prod) and the
correction applies. Everything else in the notes holds for 1.3.0.

| Commit | Subject | Server files | Effect on 1.3.0 (prod) |
|---|---|---|---|
| 4bf1fdaa0 | feat(mcp): let search_knowledge_bank ask for the rerank (enable_reranking) | mcp_tools.py | 1.3.0 tool has no `enable_reranking` parameter |
| ada0d95ba | test(admin): export-bank missing-bank test no longer depends on the local-ml extra | config.py | error text only: 1.3.0 hint says `HINDSIGHT_API_RERANKER_PROVIDER=none (or tei)` |
| c494ba4d2 | fix(dry-run): ignore the deprecated agent_name | api/http.py, memory_engine.py | 1.3.0 dry run **honours** `agent_name` as narrator |
| 61c01ecbe | fix(pg0): an instance another process already started is used | pg0.py | 1.3.0 fails after 5 attempts on "already running" |
| 6636f4f8a | docs(memories): list_banks_by_write may name banks of any kind | engine/memories/base.py | docstring only |
| 40d0a89f7 | fix(retain): extract a chunk with its neighbouring chunks as context | config.py, fact_extraction.py, orchestrator.py, retain/types.py | no neighbour context and no `RETAIN_CHUNK_CONTEXT_TOKENS` in 1.3.0 |
| d5a860261 | fix(docker): cuda-onnx compose sets an invalid reranker provider | tests only | none |
| e5f2b5e16 | fix(llm): send Hindsight attribution headers to OpenRouter by default | openai_compatible_headers.py, openai_compatible_llm.py | 1.3.0 sends no OpenRouter attribution headers |
| 27cf37f56 | fix(hermes): a reply that relays a page or video is not stored as own experience | tests only | none |
| 00c9d19e2 | fix(retain): an order for the task at hand is stored as a decision | fact_extraction.py | concise prompt is 177 bytes shorter in 1.3.0 |
| 5184b14b5 | fix(pages): renaming or moving a page onto a taken name answers 409, not 500 | memory_engine.py | 1.3.0 answers **500** |
| 720ba3454 | fix(knowledge): audio/video ingest works with PyAV 19 | knowledge/media.py | KB media only; prod has no `av` installed |

Claims in notes 01–16 that the delta changes:

1. **Concise extraction prompt (09 §2 R.CONCISE_GUIDE / R.CONCISE; 04 §2).** **Changed.** 1.3.0 has no line
   `   An instruction for the task at hand is a decision, not a preference: keep what it was for (e.g., "For the
   billing service, user chose Postgres", not "User prefers Postgres")` after `✅ Preferences: …` (47831d5
   fact_extraction.py:1160). Measured on the wheel: `_CONCISE_GUIDELINES` = **1433** bytes (09 says 1610 = 47831d5),
   `CONCISE_FACT_EXTRACTION_PROMPT` = **9113** bytes (47831d5: 9290). The range 09 quotes as 1153-1174 is 1152-1172 in 1.3.0. This is
   the prod default mode (F3), so prompt extraction (P0.10) and goldens must come from the wheel, never from
   `reference/`.
2. **Neighbour context (04 §2 producer ORC:3058-3177, `extract_facts_from_text`, user message, §3 table
   FX:1893, `internal/retain/chunking`, risk row "o200k … chunk neighbour context", open question 1; 09 R.NEIGH,
   `_NEIGHBOUR_*_HEADER` in the import-time f-string list, the "neighbour context" knob row, the case-matrix axis
   "neighbours", `internal/prompts/retain`).** **Changed.** 1.3.0 has no `retain_chunk_context_tokens`,
   `HINDSIGHT_API_RETAIN_CHUNK_CONTEXT_TOKENS`, `_NEIGHBOUR_RULE/_REMINDER/_BEFORE_HEADER/_AFTER_HEADER`,
   `_neighbour_context`, `_chunk_neighbours`, `RetainContent.context_before/after`, and the delta path does not
   pass neighbours. The 1.3.0 user message is
   `Context: {sanitized_context}{metadata_section}{narrator_section}{attachment_section}` then
   `Content:\n{sanitized_chunk}{reminders_section}` (no before/after/reminder sections). With the default 0 the
   47831d5 bytes are the same, so prod prompts are unaffected, but Go must **not** implement or read the knob and
   the golden matrix has no "neighbours" axis.
3. **OpenRouter headers (08 §3.1; 14 §7.3 key note).** **Changed.** 1.3.0 `openai_compatible_headers.py` has only
   `with_openai_compatible_user_agent`; no `HTTP-Referer: https://github.com/vectorize-io/hindsight` /
   `X-OpenRouter-Title: Hindsight` are added. Prod (provider `openrouter`) sends `User-Agent` +
   `LLM_DEFAULT_HEADERS` + SDK headers only. Headers are not part of the replay key (14 §7.3), so recordings are
   unaffected; a Go wire-header golden must not include them.
4. **Dry-run extract and `agent_name` (01 §2 `/memories/dry-run-extract`; 11 §2.6 `extract_dry_run`; 04 §2
   "`narrator_section` only with `agent_name` (never set by retain)").** **Changed.** In 1.3.0
   `POST /memories/dry-run-extract` passes `agent_name=body.agent_name` to `extract_dry_run`, which forwards it
   to extraction, so a dry run with `agent_name` renders a `narrator_section` that real retain never sends. The
   `DryRunExtractRequest.agent_name` description in 1.3.0 is "Deprecated: describe the speaker in `context`
   instead. Narrator override (memory owner) primed in the prompt; still honored for backwards compatibility."
   (OpenAPI bytes differ from 47831d5). The narrator section is therefore part of the 1.3.0 prompt surface (dry
   run only) and belongs in the golden matrix for that endpoint.
5. **pg0 "already running" (03 §4, §10 `internal/db/pg0` row).** **Changed.** 1.3.0 `EmbeddedPostgres.start`
   does not special-case "already running": the error is retried 5 times with backoff and the start fails. Using
   the running instance is 47831d5 behaviour. Prod starts pg0 once per process (single worker), so it is not on
   the prod path; Go may keep the friendlier behaviour as a deviation if it ever matters (only for `pg0://` URLs).
6. **Page rename/move onto a taken name (12 §3.4 "A violation of `uq_kp_folder_pagename` → 409"; 01 §2 PATCH
   `/pages/nodes/{node_id}`; 02 tool 38 `update_page_node`).** **Changed.** In 1.3.0 `update_page_node` does not
   catch `asyncpg.UniqueViolationError`; a rename or move onto a taken name surfaces as **500** (HTTP, `_internal_error` in the PATCH route) / a tool
   error (MCP). The 409 `A page named '<name>' already exists in this folder` is 1.3.0 behaviour only for
   **create** (01 §2 Pages, 12 §3.2). Go replicates the 500 or records a deviation (D12, fix candidate).
7. **MCP `search_knowledge_bank` (02 tools 40-49; `02-mcp-goldens/tools-list-kb.wire.json`,
   `tools-list-multi.wire.json`).** **Changed.** 1.3.0 has no `enable_reranking` argument in either the
   single-bank or multi-bank variant; the goldens in 02-mcp-goldens (taken at 47831d5 with fastmcp 3.4.11) contain
   it. P0.12 regenerates them from the wheel under fastmcp 4.2.6 (H-9). KB is out of scope (D9, H-11), but the
   prod `tools/list` still lists the tool.
8. **Config error text (no note quotes it).** 1.3.0 `HindsightConfig` local-ML hint ends with
   `HINDSIGHT_API_RERANKER_PROVIDER=none (or tei)`, not `=rrf (or tei)`.
9. **Unit tests (13 §6 counts).** 13 counts `hindsight-api-slim/tests` at 47831d5 (756 test files). v1.3.0 has
   749 files and 29 fewer `def test_` lines (5470 vs 5499); the 7 added files are
   `test_chunk_neighbour_context{,_llm}.py`, `test_conversation_format.py`, `test_openrouter_attribution.py`,
   `test_pg0_url.py`, `test_relayed_content_attribution.py`, `test_task_scoped_instruction_llm.py` — tests for
   47831d5 behaviour, not to be transcribed for 1.3.0.
10. No change: `memories/base.py` (docstring), `knowledge/media.py` (PyAV 19; KB media is out of scope and prod has
    no `av`), `d5a860261` and `27cf37f56` (tests only).

Line numbers: the notes quote 47831d5. To find the same line in the v1.3.0 tag/wheel, add the offset for the
first threshold not above the line (inside a changed hunk the position is approximate; files not listed are
unchanged):

| File (`hindsight_api/…`) | 47831d5 line ≥ N → v1.3.0 = line + offset |
|---|---|
| api/http.py | ≥5343: +1 |
| config.py | ≥957: −1; ≥2053: −3; ≥4093: −4; ≥5940: −7 |
| engine/memories/base.py | ≥1780: −6 |
| engine/memory_engine.py | ≥13993: +1; ≥14120: +0; ≥14128: +1; 21612-21723: rewritten hunk (page update), ≥21724: −13 |
| engine/providers/openai_compatible_headers.py | ≥18: function `with_openrouter_attribution` absent (file ends at 17) |
| engine/providers/openai_compatible_llm.py | ≥66: −3; ≥1071: −6 |
| engine/retain/fact_extraction.py | ≥39: −1; ≥1161: −2; ≥1786: −4; ≥1812: −6; ≥1918: −54; ≥1931: −56; ≥2017: −62; ≥2164: −64; ≥2191: −66; ≥2669: −68; ≥2717: −70; ≥2760: −72; ≥2776: −74; ≥2806: −76; ≥2876: −80; ≥2897: −82; ≥3148: −85; ≥3167: −87; ≥3741: −89 |
| engine/retain/orchestrator.py | ≥3078: −2; ≥3127: −7; ≥3134: −12; ≥5022: −15 |
| engine/retain/types.py | ≥201: −5 |
| knowledge/media.py | ≥246: +2; ≥970: −10 |
| mcp_tools.py | ≥5008: −1; ≥5026: −6; ≥5046: −7; ≥5064: −9; ≥5083: −18; ≥5101: −19; ≥5118: −21; ≥5136: −30 |
| pg0.py | ≥121: −13 |

Example: 04's `_build_user_message` FX:1918-2024 is fact_extraction.py:1864-1962 in 1.3.0.

## P0.13 Python oracle

### C19 `strftime` for years below 1000 (04 §14 question 7)

Probe: `datetime(y, 3, 7, 4, 5).strftime(fmt)` for `%Y`, `%B %d %Y`, `%A, %B %d, %Y`, `f"{d:%Y-%m-%d %H:%M}"`
(the forms in retain text signals and the reflect prompts), CPython 3.12.3 on both platforms; the oracle
reports the platform bit as `strftime_pads_year` in `_ctl.info`, and `tools/pyoracle/selftest.py` prints it.

| Year | macOS arm64 (`.venv-ref`, libSystem) | Linux aarch64 (`python:3.12.3-slim`, glibc 2.36) |
|---|---|---|
| 1 | `0001`, `March 07 0001`, `0001-03-07 04:05` | `1`, `March 07 1`, `1-03-07 04:05` |
| 999 | `0999`, `March 07 0999`, `Thursday, March 07, 0999` | `999`, `March 07 999`, `Thursday, March 07, 999` |
| 1000, 2026 | 4 digits | 4 digits (same as macOS) |

`isoformat()` always gives 4 digits (`0999-03-07T04:05:00`) on both. `%C`/`%G` differ the same way. Prod is
CPython 3.12.3 on Ubuntu (glibc), so **prod prints the year unpadded below 1000**; Go must do the same (a
`strftime` port that zero-pads `%Y` is wrong for prod). The macOS reference venv is the odd one out: oracle
answers for `strftime` with year < 1000 are only valid from a Linux oracle. Row H-21 in `docs/deviations.md`.

### Oracle surface (for phase 1)

`tools/pyoracle/server.py` registers 42 functions: `pyfmt.*` (format, escape_for_prompt, repr, str, strip,
isspace, char_props, split, splitlines, slice, len, title, isoformat, fromisoformat, strftime subset
`aAbBdHIjmMpSyYzZf%`, round, str_float, format_spec), `pyjson.*` (dumps with every keyword mode, tagged
datetime/UUID/float values for `default=str`; `model_dump_json` of `StructuredDocument`), `pyre.*` (re/regex
match, search, fullmatch, findall, finditer, sub, split, per-code-point `\w \d \s` + `\b` positions,
lower/upper/casefold), `tokenizer.*` (hindsight `count_tokens`/`truncate_to_tokens`/`truncate_many_to_tokens`,
o200k_base by default), `render.call` (any sync builder of the prompt modules by name, clock pinned via
`reflect.prompts.datetime`), `mock.*` (`_build_mock_facts`, `_build_mock_consolidation` with the prod
`_build_fact_response_model`, `_compliant_tool_call`), and `_ctl.*`. Observations from the seeds:

* `re` and `regex` disagree on combining marks: `\w` matches U+0301 under `regex`, not under `re`; trigram
  (`[^\W_]+` with `re`) therefore splits `e\u0301` — Go `pyre` needs both tables.
* `escape_for_prompt` + `str.format`: a mission `{x} {{y}} {{{z}}} }{` makes
  `build_consolidation_system_prompt` raise `KeyError` (09 §6 p.2 confirmed through the oracle).
* toktok `truncate("hello 🧠", 2)` = `"hello "` with `original_tokens` 4 (char-boundary cut, 04 §11).

## P0.3 Clock and hsrun core (H1, H2)

`go run ./cmd/hsrun check-clock --profile exact-mock --server python` (macOS 26 arm64, libfaketime 0.9.13,
PG 18.7 from pg0, 2026-12-04): all 13 checks equal, 11 s wall. T0 = `2026-03-01 09:00:00`: `SELECT now()`,
`hsclockprobe`, the Python HTTP `Date` header, `banks.created_at`, and the first `memory_units.event_date` of an
undated retain all equal T0; after writing T0+1d to the clock file every reader shows T0+1d, including a pooled
backend. Launching Python or Postgres through `/bin/sh -c` makes `hsrun` refuse with `clock mismatch` (Python
`Date` and PG `now()` show real 2026-12-04). Report: `runs/check-clock/report.json`.

Findings the notes did not have:

1. **macOS CPython under libfaketime spins.** CPython 3.12 on macOS has no `pthread_condattr_setclock`, so every
   timed wait (GIL hand-off, `Lock.acquire(timeout)`, `Event.wait`) takes its absolute deadline from
   `CLOCK_REALTIME`, which libfaketime freezes in the past; the kernel sees an expired deadline. `Event.wait(0.5)`
   returned after 0 s, an idle server burned 120% CPU in `_PyThread_cond_after → fake_clock_gettime →
   read_config_file → open` (one clock-file read per call with `FAKETIME_NO_CACHE=1`), three CPU threads took
   >120 s instead of 0.13 s, and an undated retain did not finish in 10 min. 14 §6.1 probes were single-threaded
   and did not see it. Fix: `harness/faketime/darwin_condwait.c`, a second `DYLD_INSERT_LIBRARIES` entry that
   `__interpose`s `pthread_cond_timedwait` and waits `deadline − faked now` with
   `pthread_cond_timedwait_relative_np` (what libfaketime does itself only on Linux). Flat-namespace symbol
   override was not enough: the shim's own `clock_gettime` then bound to the real clock. With it the three-thread
   test takes 0.13 s and `Event.wait(0.3)` waits 0.3 s on the frozen clock. Linux CPython uses
   `CLOCK_MONOTONIC` conds and needs no shim (`FAKETIME_DONT_FAKE_MONOTONIC=1`).
2. **libfaketime caches never expire on a frozen clock.** With `FAKETIME_CACHE_DURATION=1` instead of
   `FAKETIME_NO_CACHE=1`, a rewritten clock file was not seen after 2.3 s. Follow-file mode (`FAKETIME=%`,
   `FAKETIME_FOLLOW_FILE`, mtime) is cheaper (3.3 µs vs 18 µs per call) but once served a `Date` 1 s before the
   file's mtime (cause not found); not used. `FAKETIME_NO_CACHE=1` + timestamp file stays (14 §6.2).
3. **FlashRank downloads its model at startup even with `ENABLE_RERANKING=false`** (`cross_encoder.py:1317`,
   default cache `/tmp`); under the frozen clock TLS fails ("certificate is not yet valid") and startup exits 3.
   `hsrun` pre-fetches `ms-marco-MiniLM-L-12-v2` on the real clock into `runs/cache/flashrank` and the profiles set
   `RERANKER_FLASHRANK_CACHE_DIR` (H-14).
4. **Python offsets fact times by 10 ms per fact** (`fact_extraction.py` `SECONDS_PER_FACT = 0.01`, applied to
   `occurred_*`/`mentioned_at`); an undated retain stores fact i at `now() + i·10 ms`. H1's "Python time = DB
   time" holds for fact 0 only; the Go port must reproduce the offsets.
5. The exact profile names exist in the 1.3.0 `config.py` (`hsrun doctor`), except
   `WORKER_CONSOLIDATION_RESERVED_SLOTS`, which `config.py:1199` builds at runtime
   (`HINDSIGHT_API_WORKER_{op}_RESERVED_SLOTS`).
6. macOS libc `en_US.UTF-8` collation differs from glibc (`ä` sorts first, spaces and hyphens count at the first
   level): text `ORDER BY` in a Mac cluster can differ from prod and from Linux replays (H-15).

## P0.18 System tests on the reference

Setup: `harness/systest/` = `hindsight-system-tests` from tag v1.3.0 plus the harness shim (H-13); server, worker
and admin are direct execs of `.venv-ref` (`python -m hindsight_api.{main,worker.main,admin.cli}`), stub embeddings
384-d, `pg0://hindsight-systest:15499`. macOS arm64, 2026-12-04, six full runs (three pairs of
`scripts/harness/run-systest.sh --runs 2`: implementer, verifier, fix round); `systest.json` is built from all six.

* **Collected items on v1.3.0: 499** (13 §12's 501 is 47831d5). The two extra items at HEAD are
  `test_35_pages.py::test_moving_a_page_onto_a_taken_name_is_refused_and_changes_nothing` (#6926, the 409 fix) and
  `test_113_knowledge_search_reranked.py::test_an_agents_mcp_search_asks_for_the_rerank_like_an_http_search` (#6871).
  499 is the expected count for G0.12 (`systest.json` `collected_expected`).
* **Result: 495 passed, 2 failed, 2 skipped in 5 of 6 runs**; the `passed` set is the same in all six runs except
  for one flaky item. Wall time 668-694 s (pytest; 13 §1.6 guessed 10-15 min). Slowest: test_57 reembed 54 s,
  test_21 recovery 43 s.
* **Flaky (1 of 6 runs failed): `test_95_model_call_traces.py::test_embedding_and_rerank_calls_are_in_request_history`**,
  `StopIteration` at line 42. This is a race in the upstream test, not in the server. Trace rows are flushed in 0.5 s
  batches. The poll lists embedding rows, then rerank rows, in two requests, and stops once any `embedding_query`
  and any rerank row exist. The consolidation's own `embedding_query` row (operation `consolidation`,
  `consolidator.py:2778`) satisfies the embedding check. So when the recall's batch commits between the two reads,
  the loop exits with an embedding list that lacks the recall row. The reason is in
  `baselines/python-1.3.0/systest-flaky.json` and in that item's `flaky` field; row H-ST2. `systest_baseline.py` now
  exits 1 when the passed sets differ in an item without a reason (`same_passed_set_except_flaky`: true).
* **Failed (prod freeze ≠ lock, 17 F1): story 114**, `test_a_connecting_client_receives_the_banks_instructions` and
  `test_an_oversized_text_is_refused_and_the_old_one_stays` (`KeyError: 'instructions'`). 1.3.0 puts the bank's
  `mcp_server_instructions` on `ServerSession._init_options`; the prod freeze has mcp 2.3.0, whose `ServerSession`
  has no such attribute, so the middleware is a silent no-op: prod sends no per-bank MCP instructions. The other
  two test_114 items (no instructions, multi-bank endpoint) pass. Row H-ST1; decision for Go in phase 5.
* **Skipped: test_76 (ONNX embeddings) and test_77 (ONNX reranker)**: `skipif` without a local ONNX model; both are out
  of scope (D9, local models).
* Stories that start extra processes all pass on the reference: worker split (95b, 98), `hindsight-admin reembed` (57),
  second servers with `PYTHONPATH` extensions (34b, 71, 82-85, 95d, 98, 99b), rollout SIGTERM (100). Story 98 needs
  the `bank-llm-routing` extension from the tag (`.ref-v1.3.0/hindsight-extensions/`), which the upstream conftest
  expects at the monorepo root.
* Stub request log (`baselines/python-1.3.0/systest-requests.jsonl.zst`, run 1): 6,338 requests from 462 items
  (chat 3,128; embeddings 2,978; rerank 162; systemone 59; webhook 7; Anthropic messages 2, token exchange 2);
  64.6 MB raw, 178 KB zstd -19.

## P0.12 Schemas, tools, MCP (C4)

Script: `tools/schemas/dump_schemas.py` (`$REF_PY -I … --check` regenerates into `runs/schemas/` and compares
bytes; two consecutive `--check` runs: exit 0, tree unchanged).

### Response-model schemas

* 184 variants in `testdata/schemas/` (163 distinct files of 368): retain 160 = the 04 §13 p.2 matrix
  (5 modes x causal x string pattern x optional dims x labels {none, enum, text, map}; the script prints and
  checks the product), 3 labels-only retain extras, consolidation `facts-{0,1,8}` + dedup, `DeltaOperationList`,
  12 reflect `done` turns (done variants default/directives/document/language x handles none/one-fact/mixed),
  one reflect loop turn (`next_call`), 3 reflect structured-output models.
* For every variant the script also captures the request of the real `OpenAICompatibleLLM` (openrouter) in both
  modes: the strict `response_format.json_schema.schema` = `strict.json` and the soft-path text after
  `_SCHEMA_INSTRUCTION` = `provider.json`, byte for byte. Production sends the soft path (`LLM_STRICT_SCHEMA`
  default false, 17 §1), so `provider.json` is the schema text inside production retain/consolidation/reflect
  system prompts.
* Observed: `custom` and `chunks` modes give the concise schema (only the prompt differs; `chunks` makes no
  LLM call); `verbatim` ignores the causal axis; any labels config switches the model to `LabelsResponse`,
  whose `facts` field has no description (the plain models carry one).

### C4: MCP `initialize` / `tools/list` on fastmcp 4.2.6 / mcp 2.3.0

Captured from a running reference server (`-m hindsight_api.main`, 1.3.0 wheel, prod env of 17 §1 with DB on
a scratch pg0, embeddings/LLM base URL on devstub, real clock). Goldens in `testdata/mcp/{prod,kb-off}/`,
full diff in `testdata/mcp/vs-02-goldens.txt`.

| Variant | `/mcp/` | `/mcp/b1/` | `/mcp/kb/k1/` |
|---|---|---|---|
| prod (KB on, default) | 49 | 36 | 8 |
| `ENABLE_KB=false` | 39 | 36 | 0 (initialize and tools/list still answer 200) |

Expected 49 on prod multi: **as expected**. Differences against 02-mcp-goldens (fastmcp 3.4.11 / mcp 1.30.0 on
47831d5), all **unexpected for note 02** and now carried by H-9:

1. Every tool gains `"title"` = name title-cased (`"retain"` → `"Retain"`, `"list_banks"` → `"List Banks"`).
2. Tool object keys are alphabetical: `_meta, annotations, description, inputSchema, name, [outputSchema,] title`
   (02: `name, description, inputSchema, [outputSchema,] annotations, _meta`). `annotations` keys alphabetical
   too; `inputSchema` is `properties, [required,] type, additionalProperties` (02: `additionalProperties` first);
   `outputSchema` is `{"type":"object","additionalProperties":true}`. Property order, property schemas and all
   descriptions are unchanged.
3. `initialize` capabilities are `{"logging":{},"prompts":{"listChanged":true},"resources":{"subscribe":false,"listChanged":true},"tools":{"listChanged":true}}`:
   no `experimental`, no `extensions` (02 §1). `protocolVersion` echoes `2025-06-18`, `serverInfo` unchanged.
4. `search_knowledge_bank` has no `enable_reranking` (delta commit 4bf1fdaa0, not the library).
5. HTTP framing unchanged: one SSE event `event: message\r\ndata: <json>\r\n\r\n`, headers `cache-control: no-cache,
   no-transform`, `connection: keep-alive`, `content-type: text/event-stream`, `mcp-session-id`,
   `x-accel-buffering: no`, plus uvicorn's `date`, `server: uvicorn`, `transfer-encoding: chunked`.

Consequence for phase 5: note 02's statements on tool-object key order and capabilities are wrong for prod; Go
serves the bytes of `testdata/mcp/kb-off/` (H-11) and not those of 02-mcp-goldens.

## P0.17 Empirical checks B: dates, Postgres, exact search (C9, C10, C20, C22, C23)

`scripts/harness/run-checks.sh B` runs `harness/checks/{C9,C10,C20,C22,C23}-*.sh`; each writes
`runs/checks/<ID>/result.json`. Host: macOS 26 arm64, 2026-12-04; reference `.venv-ref` (prod freeze, wheel 1.3.0),
PG 18.7 / pgvector 0.8.7 from pg0 0.18.1, libfaketime 0.9.13. No LLM traffic: C22 uses MockLLM (`exact-mock`),
C23 `exact` against a local sink (sha256 embeddings, chat answers `ok` to the startup verification).

### C9 Query analyzer: all locales (prod) vs `en,ru,de`

`$REF_PY -I harness/checks/c9_query_analyzer.py`: `extract_temporal_constraint` (the recall entry point) with
`DateparserQueryAnalyzer()` and `DateparserQueryAnalyzer(languages=["en","ru","de"])` on the v1.3.0
`tests/data/query_analyzer_golden.json` without its 402 Han-script keys (H-10): 2,136 cases = 356 queries × 6
reference dates (46 queries with Cyrillic, 4 with umlauts/ß). dateparser 1.5.1 (prod freeze).

* **All locales vs the golden: 0 differences.** The golden (generated on the lock's dateparser 1.5.0) holds on the
  prod freeze's 1.5.1 for every non-Han key, so phase 3 can use it as is for the all-locales behaviour.
* **`en,ru,de` vs all locales: 60 of 2,136 cases differ = 10 queries × 6 dates; none of them Cyrillic or German.**
  * lost (48): es/it/pt/fr dates — `10 de julio de 2026`, `reunión del 10 de julio de 2026`, `3 marzo 2025`,
    `riunione del 3 marzo 2025`, `réunion du 3 mars 2025`, `hace 5 días`, `5 giorni fa`,
    `o que aconteceu há 5 dias`: prod finds the date, the restricted analyzer finds none;
  * changed (6): `il y a 5 jours` — prod: ref − 5 d; `en,ru,de`: the day 5 January of the reference year;
  * gained (6): **`next week`** — prod detects the query as Dutch (`best_language` → `nl`) and finds no date;
    with `en,ru,de` it is English and gives the single day ref + 7 d.
* Corpus queries: 0 in the first run (`corpus/` was empty until P0.14); the script reads every `query` string
  under `corpus/**/*.{yaml,yml,json,jsonl}` (`--private` adds `corpus/private`).

Rerun with the corpus (FIXUPS-A, 2026-12-04, same host and venv; `C9-query-analyzer.sh --out runs/checks/C9-public`
and `--private --out runs/checks/C9-private`; private outputs stay under `runs/`, only counts here):

| Run | Corpus queries (Cyrillic / umlaut / other) | Corpus cases | Corpus cases with a date (all locales) | Corpus cases `en,ru,de` ≠ all | Total cases | Total differ |
|---|---|---|---|---|---|---|
| public (P0.14 synthetic + LoCoMo) | 162 (25 / 14 / 123) | 972 | 90 | 0 | 3,108 | 60 |
| `--private` (+ P0.15 family corpus) | 290 (134 / 18 / 138) | 1,740 | 174 | 0 | 3,876 | 60 |

The private corpus adds 128 queries (109 Cyrillic), 84 of whose 768 cases carry a date. All 60 differing cases
are still the 10 golden queries above.

Data for Q1 (D7): **0 of 1,740 corpus cases (0 of 290 queries, public and family) change with `en,ru,de`**; on
the v1.3.0 golden 60 of 2,136 cases (10 of 356 queries) change, all es/it/pt/fr dates plus English "next week".
H-2 changes no answer on this project's own (ru/de/en) traffic.

### C10 pg0 postgres under libfaketime on Linux

`harness/checks/C10-pg-linux.sh`: on Linux it probes the local pg0 install; on this Mac it ran in a fresh
`ubuntu:24.04` container (OrbStack, `ubuntu@sha256:168a88cc61bd…`, Ubuntu 24.04.5 aarch64) with `faketime` from apt
(libfaketime 0.9.10-2.1) and `pg0-embedded==0.18.1` from PyPI unpacking PG 18.7 / pgvector 0.8.7; postgres exec'd
directly (`LD_PRELOAD`, `FAKETIME_TIMESTAMP_FILE`, `FAKETIME_NO_CACHE=1`, `FAKETIME_DONT_FAKE_MONOTONIC=1`,
`TZ=UTC`), initdb locale `en_US.UTF-8`. **All 9 checks as expected**: `now()`, `clock_timestamp()`,
`statement_timestamp()` = file (`2026-03-01 09:00:00`); after rewriting the file the next transaction's `now()` =
the new value; `CREATE EXTENSION vector`, `vector(3)` round trip and `<=>`; a `DEFAULT now()` row gets the file
time; `gen_random_uuid()` is v4 and distinct per call. Confirms 14 §6.1 #8 with the pg0 0.18.1 build instead of the
PGDG image. Not covered: x86_64 (prod's architecture); the cloud sandbox runs the same probe natively.

### C20 HNSW `idx_mental_models_embedding_hnsw` for < 1000 rows

`go run ./cmd/hscheck c20`: schema = the committed 1.3.0 dump (C23: equal to a fresh start), rows inserted one by one
into `mental_models` (index present, as in prod), 1536-d unit vectors from a seeded PRNG. Query = the reflect tool's
`search_mental_models` (`WHERE bank_id = $1 AND embedding IS NOT NULL ORDER BY embedding <=> $2::vector LIMIT $3`,
unnamed statement with bound values, as asyncpg). Oracle: the same query with index scans off. 5 layouts (1 bank ×
999 rows gaussian / clustered, 4 banks × 249 gaussian / clustered, 1 bank × 100) × k ∈ {5, 10, 50} × 200 queries,
under the two GUC sets C22 saw: pool `high_recall` (`ef_search=200`, `iterative_scan=strict_order`,
`max_scan_tuples=4000`) and retain `low_latency` (`ef_search=60`, `iterative_scan=off`).

* **The planner never picks the HNSW index at this size: 60/60 cells exact.** Without ANALYZE (the exact-mode state:
  autovacuum off) it scans the btree `idx_mental_models_subtype (bank_id, subtype)` and sorts; after ANALYZE it uses a
  seq scan (1 bank) or `idx_mental_models_bank_id` (4 banks) and sorts.
* **When the HNSW scan is used (forced: `enable_seqscan/bitmapscan/sort=off`) it is not exact.** `high_recall`:
  k = 5 exact in every layout; k = 10: 0–1 of 200 queries differ (4-bank layouts); k = 50: 2–8 of 200 differ (three runs)
  (min recall 0.96–0.98); 100 rows: exact. `low_latency`: 55–200 of 200 differ for 999 or 4×249 rows; with 4 banks
  and k = 50 every result is short (the filter removes most of the 60 candidates and the scan does not resume).
* **The forced-HNSW counts change from run to run** (7 vs 8 at one cell, 3 vs 4 and 57 vs 55 at others): pgvector draws HNSW levels at random
  per build, so even two Python runs would disagree whenever the planner chose the index.

Result: the plan's expectation (index top-k = seq scan) does not hold, so the fallback applies: the exact-mode
database runs without `idx_mental_models_embedding_hnsw` (row H-16). Python rebuilds the index on **every** start
(`migrations.py:825-835`, C23 below), so `hsrun` must drop it after each server start and before the first step,
for Python and Go alike (P0.8). With the planner choices above this changes no result at < 1000 rows; it removes
the dependence on the cost model and on random HNSW builds.

### C22 Postgres settings and the reference's session GUCs

`go run ./cmd/hscheck c22`: cluster with `postgresql.exact.conf` + `log_statement=all`, reference under `exact-mock`,
one bank and a two-item retain; GUCs parsed from the log (`set_config` parameters from the `DETAIL` lines,
`SET LOCAL` statements), then each applied with `set_config` on a fresh connection and read back with
`current_setting`.

* All 16 `postgresql.exact.conf` settings read back as written (`timezone=UTC`, `log_timezone=UTC`,
  `autovacuum=off`, `synchronize_seqscans=off`, `max_parallel_workers_per_gather=0`, `jit=off`, the five
  timeouts `0`, `fsync/full_page_writes/synchronous_commit=off`, `shared_buffers=256MB`, `work_mem=64MB`).
* Pool connections (asyncpg `init` and `setup`, i.e. **on every acquire**: 51 times in this run) send one statement,
  in this order:
  `SELECT set_config($1, $2, false), …, set_config($13, $14, false)` with
  `hnsw.ef_search=200`, `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`,
  `pg_trgm.similarity_threshold=0.3`, `jit=off`, `max_parallel_workers_per_gather=0`,
  `hindsight.embedding_model=openai:openai/text-embedding-3-small:1536`. SHOW gives the same strings.
  `statement_timeout` is absent (`DB_STATEMENT_TIMEOUT=0` skips it); `max_parallel_workers_per_gather` is there only
  because the exact profile sets `DB_MAX_PARALLEL_WORKERS_PER_GATHER=0` (prod default: not sent).
* Retain's link probe, inside its transaction: `SET LOCAL hnsw.ef_search = 60`, `SET LOCAL hnsw.iterative_scan = off`.
* Startup migrations only: `SET LOCAL lock_timeout = '10s'` (alembic `e8c1a4f7b2d9`, `f2a6d8c4b1e9`) and
  `set_config('search_path', …)` as plain statements.
* Table for phase 1 (03 §11 item 8): the Go pool's `AfterConnect`/acquire hook sends exactly the seven pairs above in
  this order (with `hindsight.embedding_model` from C6), and retain's probe the two `SET LOCAL`s.

### C23 Startup DDL and schema dump under `exact.env`

`go run ./cmd/hscheck c23`: empty database, `log_statement=ddl`, reference under `exact` (frozen clock, sink as
upstream), stop, `pg_dump --schema-only --no-owner --no-privileges --exclude-schema=harness`, canonicalised per 03 §7.

* **The canonical dump (1,913 lines) is byte-equal to `03-schema-public-1.3.0-dim1536.sql`**: the prod freeze and
  pg0 0.18.1 (PG 18.7) create the same schema as the note's lock-environment run on PG 18.1.
* First start: 122 migrations, **350 DDL statements**, sha256 `a7003bced94d…` identical in four runs
  (`runs/checks/C23/ddl.sql`). It ends with the dimension reconcile: `DROP INDEX IF EXISTS
  "public"."idx_mental_models_embedding"` and `CREATE INDEX IF NOT EXISTS idx_mental_models_embedding_hnsw …`.
* **Restart on the same database (schema at head): 1 DDL statement**, `CREATE SCHEMA IF NOT EXISTS "public"`. A
  phase-1 "zero DDL after startup" check (03 §7) must allow this one statement for Python.
* **Restart after `DROP INDEX idx_mental_models_embedding_hnsw`: the index is back** (`CREATE INDEX IF NOT EXISTS …`
  from `ensure_embedding_dimension`, 2 DDL statements). Hence the per-start drop in C20 / H-16; the Go port must
  rebuild a missing index at startup the same way.

## P0.15 familyclaw: private corpus, reference vs prod, read-only invariants

Collected 2026-12-04 over SSH, read-only (`PGOPTIONS=-c default_transaction_read_only=on`, `BEGIN READ ONLY`,
`transaction_read_only = on`; state.db opened `mode=ro`; prod venv run with `-I`, `PYTHONDONTWRITEBYTECODE=1`).
Only counters, versions and hashes are listed here; the data is in `corpus/private/` (gitignored).

### Reference vs prod

| Check | Result |
|---|---|
| sha256 of `hindsight_api/**` in prod site-packages vs `harness/ref/hindsight_api.sha256` | **identical**: 399 files, 0 changed, 0 missing, 0 extra. The PyPI wheel = tag v1.3.0 = prod; H-5 stands, no reinstall from prod files |
| `pip freeze` of the prod venv vs `harness/ref/requirements-prod.txt` + `hindsight-api-slim==1.3.0` | identical (187 packages) |
| `alembic_version` | `kbtok1a2b3c4` |
| Hermes plugin `hindsight` | 1.2.4 |

### Unit and time zone (13 §8, 14 §2)

* `systemctl cat hindsight`: `WorkingDirectory=/home/openclaw/.hindsight-server`, `EnvironmentFile=…/env`. The
  working directory holds `env` and `venv/` only: **no `.env`**, so the `load_dotenv(override=True)` question of
  13 §8 does not arise on prod.
* Host `Etc/UTC` (`timedatectl`), `date +%Z` = UTC, the hindsight process has no `TZ` in its environment, and
  `time.tzname` in the prod venv = `('UTC', 'UTC')`. Naive `datetime.now()` calls therefore give UTC on prod,
  the same as the harness `TZ=UTC`.

### Invariants on prod (`hsrun invariants --vector-indexes` through a tunnel)

All 28 invariants of `harness/sql/invariants` return 0 rows, both without and with `--phase after-quiescence`
(I9 and the future `next_retry_at` check included). `links_semantic_self_once` = 0: semantic self-links **45** =
world+experience units **45** (17 F4 / FC-1 hold exactly). This matches 17 §3.7 except the old "no self-links"
check, which the new invariant replaces.

### Private corpus (`scripts/harness/familyclaw-export.sh`)

| Artifact | Content (counts only) |
|---|---|
| `corpus/private/familyclaw-2026-12-04.dump` | `pg_dump -Fc` of database `hindsight` (PG 18.7, 30 table-data entries, 0.96 MB) |
| `corpus/private/family/0N-<doc>.yaml` | 5 documents: `retain_params`, times, `content_hash`, chunk/unit counts, full text, the retain calls that built each |
| `corpus/private/family/rebuild.yaml` | scenario F01: the **8** prod retain calls in prod order (1 seed batch of 34 items; 4 appends to one session document; 3 single items), each `async: true` after `advance_clock` to its prod time; items are `async_operations.task_payload.contents` |
| `corpus/private/queries.yaml` | 133 recall queries: 1 cron + 23 chat (all 56 journal recalls on bank `family`, full text) + 103 fact questions with expected unit ids + 6 negatives |
| `corpus/private/.text-hashes` | 296 segment hashes (documents, retain item contents, unit texts, chat and fact queries); 0 hits in the 1,714 tracked files |

Journal recall texts: the journal keeps only 50 characters of a query. Full texts come from Hermes `state.db`
(20 user messages, 6 `hindsight_recall` tool calls), 14 are shorter than the cut. **Every cron recall since
2026-11-26 sends the same 800 characters**: the Hermes 0.23 cron hint (`_CRON_HINT`, 1,127 chars) cut at the
plugin's `recall_max_input_chars=800` (10 of 10 cron runs found in state.db are byte-equal to it; the other 16
cron runs are filled with it). This is why prod cron recalls return 0 facts (17 F6): the query never contains the
job's own prompt.

Nightly: `scripts/harness/nightly-familyclaw.sh` (launchd `org.alpenware.hindsight-harness.nightly-familyclaw`,
03:30 local) writes counters to `~/Library/Logs/hindsight-harness/`; first run 2026-12-04 green, `drift: []`.

## P0.8 Scenarios, quiescence, run comparison

`go run ./cmd/hsrun repeat --runs 3 --profile exact-mock --scenario corpus/smoke/S01-retain-recall.yaml --out runs/smoke`
(macOS 26 arm64, 2026-12-04): exit 0, `report.json` `identical: true`, `misses: 0`, 3 of 3 pairs equal, ~36 s for
three runs. Run 1 records embeddings through `hsreplay` from `harness/devstub` (chat is MockLLM; `--chat=deny`
catches any chat request that leaks to the proxy), runs 2–3 replay them: 33 embedding requests per run, 2 of them
startup probes (one per server start). S01 has a sync and an async retain, a recall, a webhook registered on the
`hsrun` receiver, a `restart_server` and a one-hour `advance_clock`; S00-bank (config read/patch, list, stats)
is equal over two runs too.

Findings the notes did not have (each now handled in `harness/dump/tables.yaml`, row H-18):

1. `result_metadata.document_events[].observations_{created,updated,removed}.ids` is `sorted(set(ids))` over random
   observation UUIDs (`document_history.ObservationIdSample.of`), so two Python runs list the same observations in
   a different order; with more than `MAX_IDS = 100` ids even the kept subset depends on the UUID values.
2. Recall `results[].entities` (entity names of a fact) has no stable order: `pg/graph._entity_rows_for_units_sql`
   has no `ORDER BY`. Seen in the first repeat: `["Alice","Berlin","March"]` vs `["Berlin","March","Alice"]`.
3. A sync retain's `retain.completed` webhook names its operation as `uuid.hex` without dashes, an id with no
   `async_operations` row (the async path sends the dashed child operation id). It is stored in the delivery
   row's `task_payload.payload`; hsdump now labels bare 32-hex ids.
4. Under the exact profile with `WORKER_MAX_SLOTS=1` each retain is followed by a consolidation and by one
   `webhook_delivery` per subscribed event, all inside the step's quiescence wait; delivery order was stable
   (retain.completed, then consolidation.completed).

## P0.14 Corpus: synthetic ru/de/en, D10 production path, LoCoMo slice

Observations made while building the corpus (`corpus/README.md`; runs under `exact-mock`).

1. **Hermes request bodies (hindsight-client 1.3.0 from PyPI, plugin 1.2.4 call shapes).** The SDK serialises
   with Python `json.dumps` defaults (`ensure_ascii=True`, separators `", "` / `": "`), in model field order,
   and sends every field the client sets explicitly, including nulls:
   - retain item: `"resolve_entities": true`, `"entities": null`, `"strategy": null`; request `"document_tags": null`.
     The plugin's fallback item (no append support) has no `update_mode` key in its dict, but the client passes
     `update_mode=item.get("update_mode")`, so the body carries `"update_mode": null`.
   - recall: `"trace": false`, `"include": {"entities": null, "chunks": null, "source_facts": null}`,
     `"tags_match": "any"`, and `null` for `prefer_observations`, `rerank`, `query_timestamp`, `tags`,
     `tag_groups`, `min_scores`, `temporal_window`.
   - reflect: `"budget": "mid"`, `"tags_match": "any"`, nulls for the three `reflect_search_*` knobs,
     `context`, `response_schema`, `tags`, `tag_groups`, `fact_types`, `exclude_mental_model_ids`.
   - `retry_operation`: POST without a body but with `Content-Type: application/json`.
   - headers: `User-Agent: hindsight-hermes/1.2.4 hindsight-client-python/1.3.0`, `Accept: application/json`,
     `Accept-Encoding: gzip, deflate`.
   The message array inside `content` is the plugin's `json.dumps(..., ensure_ascii=False)`, so non-ASCII text
   is escaped once (outer body) and not in the inner JSON. `hsrun lint-corpus` checks every hermes step's
   filled template against a concrete SDK capture byte for byte (10 steps of S30 equal).
2. **Version probe.** The 1.3.0 wheel answers `GET /v1/version` with 200 and `api_version: "1.3.0"`, so the
   plugin's probe stops at the first URL; 15 §6 ("404 on /v1/version") is wrong, as the phase-1 plan already
   notes. S30 probes `/v1/version` only.
3. **Failed retain and retry.** With `WORKER_MAX_RETRIES=0` and `EMBEDDINGS_MAX_RETRIES=0`, one injected
   embeddings 500 in an async retain makes the operation `failed` at once (`error_message` "Exception: Failed
   to generate batch embeddings: Error code: 500 ..."); `retry_operation` answers `{"success": true, "message":
   "Operation … queued for retry"}`, the operation completes and keeps `retry_count` 0. No `next_retry_at` in the
   future is left behind, so no `advance_clock_past_retry` is needed.
4. **Claim-time fold (S15b, S21f).** With the worker off, appends to one document stay `pending`; after a
   restart the poller folds them. In the dump only the primary `retain` row has `document_events` in
   `result_metadata`, the folded rows keep their submit-time metadata, the folded rows' `batch_retain` parents
   have no `unit_ids_count`, and one consolidation follows. `tools/corpus/check_fold.py` asserts this; S15a
   (appends with quiescence between them) is the negative control (two retain passes).
5. **metadata with non-string values** is a 422 (`metadata` is `dict[str, str]`); S21q pins the error body.
6. **Semantic self-links are not universal (H-20, decision to revisit for FC-1 / G0.11).** Units without a
   semantic self-link, from the dumps of `hsrun repeat --runs 2` on exact-mock (identical in both runs):
   S19 10 of 30, S21g 10 of 30, S21h 10 of 20 — in each case exactly the units the second (delta) retain
   created for the re-extracted chunk; S21a 6 of 220 — boilerplate facts of chunks 20-21 whose embedding 21
   other units share (MockLLM turns the prompt's "Context: none" etc. into a fact per chunk), so the final
   ANN's `top_k` 20 drops the unit's own row. Every other scenario has exactly one per unit. The P0.9
   invariant stays strict; these four scenarios declare the violation (`expect_violations`, corpus/README.md).
7. **Startup window race (harness bug, fixed).** After `restart_server` with the worker on, the poller claims
   the pending appends before hsrun sees `/health` 200. hsreplay used to file every request of that window
   under the shared `startup` pseudo-step, so the record run stored S15b's retain embeddings in `_startup` and
   a replay where the work arrived after the window missed them (14 misses, `batch_retain` failed on the 403,
   `GET /documents/session-s15b` 404; 2 of ~9 verifier runs). Now only the connection probes (embeddings
   input `["test"]`, chat `Say 'ok'`) go to `startup`; other requests in the window belong to the current step.
8. **Exact-mock repeat: the remaining dump differences are reference ties (input for P0.20).** With the
   unpatched reference, `memory_links` of type `temporal` differ between two runs in S13, S14, S19, S21b,
   S21g, S21h and L01: under MockLLM fact *i* of every chunk gets the same `mentioned_at` (offsets of 10 ms
   per fact from the document date), so units of one multi-chunk document tie on `time_diff_hours`, and
   `fetch_temporal_neighbors` (`ROW_NUMBER() … ORDER BY time_diff_hours`, `LIMIT 20` per side) plus
   `_cap_links_per_unit` keep a tie set that depends on row order (04 §10 #5). Downstream, the graph arm and
   consolidation see other neighbours: recall rank and score differences (beyond 1e-9) in those scenarios,
   `llm_requests` input tokens of consolidation embeddings in S21g and S21h, and one consolidation embedding
   request (`Context: none`, 3 vs 2) in S21h.
   This is the RP-3 candidate the plan already lists; P0.14 cannot remove it without a reference patch, so
   the P0.14 criterion "empty `hsdump diff`" holds only for the other 24 of 31 scenarios until P0.21.

## P0.16 Empirical checks A: API and wire (C1–C6, C8, C14, C17, C24)

`scripts/harness/run-checks.sh A` runs `harness/checks/{C1,C2,C3,C4,C5,C6,C8,C24,C14,C17}-*.sh`; all but C4
and the C17 venv step are `go run ./cmd/hscheck <id>`. Each check starts its own cluster on the clock file
(`2026-03-01 09:00:00`), the reference from `.venv-ref` under a profile, and a capturing sink as the
embeddings/LLM upstream: it keeps every request body as sent and forwards embeddings to `harness/devstub`
(chat: the fixed `ok` of hscheck's sink, or 403 where a check denies chat). No LLM or OpenRouter traffic.
Host: macOS 26 arm64, 2026-12-04.

### C1 `None` fields as `null` (01 §4.4, §8 G2)

**As expected.** `POST …/memories/recall` with `trace:false` answers `"trace":null` in the raw bytes, both
with the minimal body and with the Hermes body (`include` entities/chunks/source_facts set to null). All
nullable fields are present as null: top level `trace`, `entities`, `chunks`, `source_facts`,
`source_facts_truncated`; per result `occurred_start`, `occurred_end`, `source_fact_ids`, `attachments`,
`scores.keyword`, `scores.reranker`, and `entities` when the request turned entities off. Other routes do the
same: retain (`operation_id`, `operation_ids` null on a sync retain), `GET …/config` (23 null fields), the bank
list (`display_alias`). Phase 1: plain structs, no `omitempty` on nullable fields; no exclude-none table.

### C2 Semantic self-links (04 §8.3, 17 F4)

**As expected.** Sync retain of two items plus an async Hermes-shaped retain (`observation_scopes:"shared"`,
`event_date` with `+01:00`) under MockLLM: 16 world units, 16 semantic self-links (weight 1.0), every
world/experience unit has exactly one, observations (16) have none, no temporal/causal self-link; 14 non-self
semantic links. FC-1 stands: Go reproduces one semantic self-link per world/experience unit.

### C3 Served `openapi.json` vs the committed one (13 §5.1, 17 F1, D3)

**Unexpected.** Served (1.3.0 wheel, FastAPI 0.165.0; 439,121 bytes compact, JCS sha256
`be6f699f…adfae`) vs `hindsight-docs/static/openapi.json` at v1.3.0 (written with the lock's FastAPI
0.136.3): equal except the four multipart upload fields, where the committed `"format": "binary"` is served as
`"contentMediaType": "application/octet-stream"` (`Body_file_retain.files.items`, `Body_import_bank_transfer.file`,
`Body_import_documents.file`, `Body_ingest_knowledge_files.files.items`; in the two `file` fields the new key
also sits first, before `description`). Download responses keep `format: binary`. Key order is otherwise the
same, and the committed file is `json.dumps(indent=2)` of the same document (ASCII escapes, no final newline).
Against the submodule's file (47831d5) one more hunk: the dry-run `agent_name` description of delta commit
c494ba4d2. Diffs: `testdata/openapi/served-vs-committed.diff` (v1.3.0, 40 lines),
`served-vs-committed-47831d5.diff`. Row H-C3; decision to revisit for phase 1 (G1): which bytes Go serves at
`/openapi.json`.

### C4 MCP goldens (02, 17 §1, F1)

**As expected.** Results are in §P0.12 C4 above. This check reruns `dump_schemas.py --check --only mcp`
(regenerates both variants from a live reference and compares bytes: equal) and counts the tools in the goldens:
prod 49 / 36 / 8 (`/mcp/`, `/mcp/b1/`, `/mcp/kb/k1/`), kb-off 39 / 36 / 0. Differences from 02-mcp-goldens stay
in `testdata/mcp/vs-02-goldens.txt` (H-9).

### C5 `/embeddings` request bodies (05 §12, 14 §7.4, §13.1)

**As expected.** Five bodies (startup probe, retain, recall), all
`{"model":"openai/text-embedding-3-small","input":[…],"encoding_format":"base64"}` byte for byte in this key
order and with compact separators; no `dimensions`, no `user`. The first one is the startup probe
`input:["test"]` (the model id is not in `MODEL_DIMENSIONS`). openai 3.60.0 adds `encoding_format` itself when
the caller passes none (`lib/_parsing/_embeddings.py`, key order `model, input, user, dimensions,
encoding_format`) and, with numpy 2.5.5 present, decodes by `np.frombuffer(…, "float32").tolist()`: the same
values as `array("f")`, i.e. exact float32→float64 widening (`c5_openai_sdk.py`).

### C6 `embedding_model_id()` and `hindsight.embedding_model` (12, 14 §7.1, 17 §3.9)

**As expected.** `openai:openai/text-embedding-3-small:1536` for both the harness provider (openai + base URL,
H-1) and the prod provider (`openrouter`, which builds the same `OpenAIEmbeddings` with provider name `openai`):
in-process (`create_embeddings_from_env()` + `initialize()` with the probe; for openrouter only the transport
is pointed at the sink) and from a live server, as the `set_config('hindsight.embedding_model', …)` value in
the Postgres log. The live openrouter server got `EMBEDDINGS_OPENAI_DIMENSIONS=1536` (no probe) and a dead
`HTTPS_PROXY`, so nothing left the host. H-1 does not change the GUC; Go sets this value on every connection.

### C8 Resolved configuration under `exact` and `exact-mock` (07 §3, 08 §3.3, §11.3, 14 §13.1)

**As expected.** Both profiles start. Every `HINDSIGHT_API_*` variable with a same-named `HindsightConfig`
field (41 per profile, secrets skipped) resolves to the profile value, `1000000000` intervals included
(`c8_config.py`). Not same-named: `WORKER_CONSOLIDATION_RESERVED_SLOTS` (→ `worker_slot_reservations = {}`) and
`RERANKER_FLASHRANK_CACHE_DIR` (reranker sub-config, H-14). Chat retries: `llm_max_retries = 3`, the per-operation
fields are null and fall back to it (`fact_extraction.py:2160`). Worker: `starting polling loop (max_slots=1,
reservations=[none], shared_pool=1)` and the first `[WORKER_STATS] … slots=0/1 | reserved: [none] | shared=0/1`.
Bank config: `consolidation_llm_parallelism = 1`, text search and reranking off.

### C14 Status codes the Hermes plugin relies on (15 Q, 01 §5)

**As expected.** Recall on a never-written bank: **404** `{"detail":"Bank 'never-written' not found"}`, and
the bank is not created. Async retain with the same `operation_id`: in the same bank again **200** (same
operation id, idempotent); in another bank **409** `{"detail":"operation_id … is already in use"}`.
Not in the notes: `GET …/operations/{id}` for an unknown id (unknown bank, or the id of another bank) is
**200** with `"status":"not_found"` and all other fields null, not 404. The plugin's "404 = settled" branch is
therefore never taken by 1.3.0; phase 4/5 Go copies the 200 body.

### C17 Python client live tests on `exact-mock` (13 §2)

**Unexpected.** v1.3.0 `hindsight-clients/python/tests/test_main_operations.py` (42 items), client from the
tag, pytest 9.0.3 / pytest-asyncio 1.3.0 as in the v1.3.0 `uv.lock`, the client's ini options without xdist:
**27 passed, 15 failed**. With `SEMANTIC_MIN_SIMILARITY=0` (diagnostic run on the same server): 37 passed, 5
failed. Causes:

* 10 recall tests (`test_recall_basic`, the four `TestTags` recalls, `test_retain_with_tags`,
  `test_complete_workflow`, three `TestAsyncRecall`): the facts are stored (MockLLM keeps the item text as the
  fact), but devstub's lexical vectors put paraphrased queries (`What does Alice like?` vs `Alice loves
  programming in Python`) under `semantic_min_similarity` 0.3. All pass at 0.
* 2 reflect structured-output tests: MockLLM answers `{"mock": true}`, not the requested schema.
* 3 knowledge-bank tests: ingest needs the local embedder (`ModuleNotFoundError: torch`), which the prod freeze
  does not have; knowledge banks are out of scope (D9).

So MockLLM serves level 2 for retain, recall, list, documents, entities, operations, banks, mission and
unstructured reflect; structured reflect and knowledge banks need recorded fixtures. Row H-C17.

### C24 Bank import and consolidation (12 §7.2, 13 §4.1, 17 §3.3)

**Unexpected (for P0.25 only).** `POST /v1/default/banks/{host}/transfer/import?target_bank_id={host}-beir` with
the BEIR SciFact archive (500 documents, 1812 facts; blob identical at v1.3.0): 15 s, 30 embedding requests,
`import_bank` on the host plus the archive's 31 completed `retain`/`batch_retain` rows restored on the target;
**no consolidation queued and no chat call** in all four variants (MockLLM with default host config; host with
observations off as the eval sets it; `exact` profile with chat denied after startup; and the same with
`include_bank_config=false`). The archive's bank config (`enable_observations:false`,
`enable_auto_consolidation:false`) is restored onto the target by default. All 1812 imported units keep
`consolidated_at = NULL`, so with `include_bank_config=false` (target on default config) the next consolidation
reconcile tick (every server start; every 300 s in prod) queues a consolidation for the target and it calls the
chat model (one denied request, operation failed). The evals turn observations off themselves (`retrieval.py`
`restore_bank`, `recall_capabilities.py` before `import_documents`), so their path costs no chat call. Row H-12.
6. **Semantic self-links are not "exactly one" on every path** (17 F4 / FC-1 hold only for the plain path).
   - Delta re-retain (S19, S21g, S21h): every unit of the re-extracted chunk has no semantic self-link.
     `_drop_committed_chunks` (retain/orchestrator.py) remaps only the source of each phase-1 ANN link to the
     new placeholder index (`new_pos[lnk[0]]`); the target placeholder keeps its pre-drop index, so the in-batch
     self-link turns into a link to another position or is lost.
   - Streaming retain (S21a, > 20 identical MockLLM facts across chunks): the final ANN pass uses `top_k=20`,
     so when more than 20 units share one embedding the self-link can fall outside the top 20 (3 units in
     each of the last two chunks).
   `links_semantic_self_once` now checks "at most one, none on observations or units without an embedding"
   (P0.14). Fix candidate for the Go port (remap both ends); until then Go replicates both behaviours.
7. **Async batch with a repeated `document_id` is a 400** ("Batch contains duplicate document_ids: ['ropewalk'] ...
   send the batch synchronously (async=false)"). S21d pins the 400 and then sends the same batch with `async: false`,
   which folds the two items into one document.
8. **Repeat under exact-mock (`hsrun repeat --runs 2`, all 31 scenarios, misses 0).** 15 are identical
   (S10–S12, S15a, S15b, S17, S20, S21c–e, S21f, S21i, S21j, S21q, S30; S15b and S21f after a 1-minute clock
   advance between appends: peers fold in `ORDER BY created_at, operation_id`, so appends at one frozen instant
   fold in random-UUID order and the document text differs). The other 16 differ only where the reference breaks
   ties by random UUIDs, the P0.20 candidates (c) and output-order ties:
   - temporal neighbours with equal `mentioned_at` inside one document (`memory_links` temporal rows with equal
     weight and another target): S13, S14, S19, S21b, S21g, S21h, L01;
   - recall rank ties (rank-based final scores; candidates reached only through the graph or temporal arm, or
     tied in one arm, swap places): S13, S14, S16, S18, S19, S21a, S21g, S21h, S21p, L01;
   - `GET /entities` (`ORDER BY mention_count DESC, last_seen DESC, id`): entities from one MockLLM sentence
     tie on all three keys (S16, S21k–S21o);
   - consolidation order in S19 (`llm_requests` embedding rows of the consolidation swap inputs).
   MockLLM makes these ties frequent: every chunk yields the same prompt-boilerplate facts ("Write each fact in
   the language the Content above ...", "Context: none") and their entities.

## P0.19a Pilot recording (C7)

The pilot was recorded against live OpenRouter on macOS 26 arm64 on 2026-12-04. It used profile `exact` on the
**unpatched** reference: a clone of `.venv-ref` under `runs/pilot/venv-ref`, with the RP-3 files restored to
v1.3.0. The hindsight_api manifest of that clone equals `harness/ref/hindsight_api.sha256`. The recording covers
all 31 public scenarios (30 synthetic plus L01) and is stored in `recordings/pilot/`. It cost $0.30 (ledger) for
401 chat and 2,696 embedding requests; `baselines/python-1.3.0/recording-cost.json` has the breakdown. H2
(`hsrun check-clock --profile exact`, through a recording hsreplay) passed.

### C7 chat wire shape on gpt-6-luna (08 §2.5, §3.2)

**As expected, with three details that 08 did not pin.** `harness/checks/C7-chat-wire.sh` checked the 356
distinct recorded chat bodies and found 0 violations. Each body is attributed to a prompt file by its first
message.

| Prompt (first message) | Bodies | `response_format` | `max_completion_tokens` | Schema |
|---|---|---|---|---|
| `retain/base_fact_extraction` | 117 | `json_object` | 64000 | soft, appended to system |
| `consolidation/system_head` | 99 | `json_object` | **absent** | soft, appended to system |
| `consolidation/dedup` | 126 | `json_object` | **absent** | soft, in the only (user) message, after the JSON hint |
| `reflect/final_system_base`: tool steps | 9 | `json_schema` `response`, `strict: true` | 16000 | strict |
| `reflect/final_system_base`: final answer | 3 | `json_schema` `response`, `strict: true` | **absent** | strict |
| `other/probe` (`Say 'ok'`) | 2 | none | 16000 | none |

The table only covers prompt kinds that this corpus reaches. Rules that held for every body:

- No `temperature`, `seed` or `max_tokens`.
- `model` is `openai/gpt-6-luna`.
- Every body with a `response_format` carries `provider: {"require_parameters": true}`.

All 368 recorded answers are HTTP 200 with `finish_reason: stop`. There are no `length` answers and no retries.

The three details 08 did not pin:

1. **The 16000 floor applies only when the caller passes a limit.** Consolidation and the reflect final answer
   pass none, so their body has no `max_completion_tokens`. Retain passes 64000 (`RETAIN_MAX_COMPLETION_TOKENS`).
2. **The JSON hint is prepended, not appended.** `_ensure_json_word_in_user_message` adds
   `Return valid json only.` *before* the last user message. That message's content becomes
   `Return valid json only.\n\n` + `\n\n<instruction>\n<schema>` + `\n\n` + prompt. The check for the word
   `json` is case-sensitive, and the schema text only has `JSON`. This affects the consolidation dedup verdict,
   which has no system message. The schema goes into the first message, which is that user message. 08 §3.2 says
   "appends"; Go must prepend.
3. **The reflect agent sends no `tools`.** Every step is a `json_schema` structured output, and the tool choice is
   in the schema: `call` / `query, reason, max_tokens[, max_chunk_tokens]` / the `answer…` final schema.

### Pilot replay (input to P0.20)

The pilot was replayed once on a fresh DB on the same unpatched reference (`scripts/harness/pilot-replay.sh`,
`hsrun compare` of record against replay). There is no gate here. Totals:

- 13 of 31 scenarios are identical: S12, S15a, S15b, S17, S18, S21c–f, S21i, S21j, S21p, S21q.
- 8 more differ only in recall responses (order ties): S10, S14, S16, S21k–o.
- 10 scenarios have 20 chat `replay_miss` between them: L01 5, S19 3, S20 2, S21g 2, S21h 2, S30 2, S11 1, S13 1,
  S21a 1, S21b 1. There are no embedding misses, no hallucinated ids and no broken recordings.
- S20 and S30 fail at their reflect step, which gets a 500 on the miss.

No miss is in retain extraction. Every first miss in a scenario is one of these candidate (c) causes:

- **Consolidation neighbour context.** The order or choice of `closest existing observations` and of the
  `Existing observations` list differs (L01, S11, S13, S19, S21a, S21b, S21g, S21h). These are recall ties inside
  consolidation (05 §9 #1) plus the candidate order that RP-3b fixes.
- **Consolidation batch fact order.** The `[F1]…` list differs (S19, S21g, S21h). This is RP-3b.
- **Reflect tool results.** The `entities` order inside a recall observation differs (S20, S30). The order follows
  random UUIDs, the same class as H-18, but here it reaches the LLM request body.

A second replay of S10 had one consolidation miss, while the replay of all 31 had none, so these misses vary from
run to run. Later misses in the same scenario cascade from the first.

## P0.20 Determinism on the pilot (H6, H7)

The pilot recordings (`recordings/pilot`, unpatched, P0.19a) were replayed on macOS 26 arm64 on 2026-12-04, with no
upstream calls. Each measurement ran on two references:

- **unpatched**: the clone `runs/pilot/venv-ref`, whose hindsight_api manifest equals
  `harness/ref/hindsight_api.sha256` (as the plan asks);
- **patched**: the shared `.venv-ref` with RP-3a/3b.

`scripts/harness/determinism-measure.sh` runs the measurements and `scripts/harness/determinism_report.py`
classifies them into `runs/h6/report.json` and `runs/h7/report.json`. Every difference has a cause; the report's
`unclassified` list is empty.

- **H6** is `hsrun repeat --runs 10 --profile exact --mode replay --llm-reply-delay 150ms` over all 31 scenarios:
  310 runs and 1,395 pairs per reference.
- **H7** is `--runs 5 --llm-reply-delay 0` on S13 and S14.

### Result

**H6 is red on both references.** Only 11 of 31 scenarios have all 45 pairs identical: S15a, S15b, S17, S18,
S21c–f, S21i, S21j, S21q.

| | unpatched | patched |
|---|---|---|
| clean runs (no miss, no error) | 210 / 310 | 198 / 310 |
| replay misses (first misses + cascades) | 200 (100 + 100) | 212 (112 + 100) |
| runs with error (reflect 500 on a miss: S20, S30) | 20 | 20 |
| clean pairs identical | 556 / 920 | 557 / 867 |
| dump or request-multiset differences between two clean runs | 0 | 0 |

No retain-extraction request ever missed. Between two clean runs, only API responses differed; no dump and no
request multiset differed.

### Classification

| Cause | Class | Where (H6) | Evidence |
|---|---|---|---|
| Graph-arm ties inside the consolidation recall (05 §9 #1: `link_expansion` builds `score_map` from a `set` of random-UUID strings and sorts by score only; `tanh(0.5)=0.4621` ties are common). The "closest existing observations" line or the `Existing observations` list of the consolidation prompt differs. | (c) | first miss of L01, S10 (5/10 unpatched, 6/10 patched), S11 (5/10, 6/10), S13, S19 (7/10), S21a, S21b, S21g, S21h (unpatched 10/10 each). Patched: 49 first misses. | a diagnostic hook in a venv clone logged the per-arm trace of every consolidation recall. On S13, 4 of 4 runs differed only in `graph/observation` order among equal 0.4621 scores, at the recall whose prompt then missed. The missing observation was a different one in each run (O12, O14, …). |
| Graph-arm ties in recall responses (same source) | (c) | S11 `06-recall-birthday`, S14 `02-recall-tools` (45/45 clean pairs) | recall `trace: true` in scenario copies: `graph/observation` order among 0.4621 ties, then RRF ranks and `scores.final` differ |
| Temporal-arm spreading ties in recall responses (05 §9 #5: the LATERAL link query `ORDER BY weight DESC LIMIT` and the outer select have no tiebreak; `ranked_targets` is a stable sort by the propagated score). Neighbours reached over 0.3 links share 0.21. | (c) | S10 `08-recall-last-week`, S12 `08-recall-tomorrow`, S21p `12-recall` (4–24 of 45 pairs) | trace: `temporal/world` order among equal 0.21 scores; RRF ranks and `scores.final` change |
| Reflect recall tool result: `entities` order per fact (05 §9 #7, H-18 class: `pg/graph._entity_rows_for_units_sql` has no ORDER BY). It is part of the next reflect request body. | (c) | S20 `03-reflect-saturday`, S30 `13-reflect`: 10/10 runs on both references, 500 on the miss | miss diff: the same names in another order, e.g. `["part","Fenna","oven","rye"]` vs `["Fenna","part","rye","oven"]` |
| Consolidation candidate order (`find_unconsolidated`, RP-3b): the `[F1]…` list differs | (c), patched by RP-3b | unpatched S19 3/10 | miss diff |
| RP-3b changes the consolidation batch order against the unpatched recording | explained (P0.19b re-records) | patched: S14 10/10, S19 3/10, S21a, S21b, S21g 10/10 | miss diff `[F…]` order; retain-phase embedding multisets are equal, only their order changes |
| `GET /entities`: equal `(mention_count, last_seen)` come in `id` order (`pg/curation.list_entities … ORDER BY mention_count DESC, last_seen DESC, id ASC`). The id is a random UUID, and `last_seen` ties under the frozen clock. | (b) | S16, S21k–o: 36–45 of 45 pairs | output order only, not in any LLM request. A tie-group policy (`order: time`, `by: [mention_count, last_seen]`) on a temp copy of `tables.yaml` made every such pair identical. |
| Later misses in a run that already missed | consequence | L01 (4 per run), S19 (2), S20/S30 (1), S21g/S21h (1); 100 per reference | the first miss's 403 fails that consolidation; leftover facts change later batches |
| (a) harness defects | none | — | — |

The plan expected some candidates that did not show up:

- **Chunk commit order (04 §10 #1).** Retain-extraction chat calls came in the recorded order in 750 of 750
  step-runs at 150 ms and in 10 of 10 at 0 ms. The recording had real OpenRouter latency.
- **RP-3a temporal-neighbour ties.** On the unpatched reference, no clean pair differed in `memory_links`.
  - S14, which RP-3a changed under MockLLM, was clean in 10 of 10 runs.
  - The other RP-3a scenarios (S13, S19, S21b, S21g, S21h, L01) always missed first, so H6 cannot judge them.
- **`document_unit_ids … ORDER BY created_at` (04 §10 #14).** No difference was seen.

### H7: the delay is not needed (but it stays)

At delay 0, S13 and S14 behave as they do at 150 ms:

- Retain-extraction chat order and retain-phase embedding order equal the recording in 10 of 10 runs.
- S13 misses at the same consolidation recall in every run, at both delays.
- S14 is clean in 5 of 5 runs on the unpatched reference.

`hsrun compare` of the delay-0 run k against the 150 ms run k (k = 1–3) shows no dump difference. The only
differences are the known recall ties and S13's miss key.

The order is fixed by `LLM_MAX_CONCURRENT=1` and the other concurrency-1 knobs of `exact.env`: at most one chat
call is in flight (from the proxy log's `t_start`/`t_end` for S13 and S14), so chunks complete in submission order. Within a retain, the
interleaving of chat and embedding calls does vary between runs, but per kind the order is fixed. The 150 ms delay
(H-4) stays, as 14 §12 asks. It costs little, and it guards against record mode and any later change to the
concurrency knobs.

### Inputs for P0.21

1. **Graph part of RP-3** (`graph_tie_key`, phase-3 §1.3 item 2). It is needed now: it causes most first misses
   on the patched reference.
2. **Reflect entity order.** This needs a content order of the per-fact entity names in the reflect recall tool
   output, for example `canonical_name COLLATE "C"`. H-18 covers only the API side.
3. **Temporal spreading ties.** These need a content tiebreak, or a decision that they stay. Phase-3 §1.3 item 4
   leaves recall-SQL ties unpatched because Python and Go share one DB there, but H6 compares two DBs. P0.21 has
   to decide whether H6 gets a `--without` exemption or a patch.
4. **`GET /entities` tie-group policy** for `tables.yaml`, as shown above.
5. **Re-measure after these patches.** Cascades hide later independent causes: S21h `03`, L01 `03–06`, S19 `05`.

## P0.21 Reference patches and H6 on exact-mock

Host: macOS 26 arm64, 2026-12-04. No upstream call. The patches, their proofs and the Go rules are rows RP-3a–RP-3f
and H-24 of `docs/deviations.md`; the report is `reports/phase0/P0.21.md`.

### Patches (D5)

| Patch | Row | Where | Shown by |
|---|---|---|---|
| `01-rp3-temporal-neighbour-ties` | RP-3a | retain temporal links | P0.14 (earlier part of P0.21) |
| `02-rp3-consolidation-candidate-ties` | RP-3b | consolidation candidates | P0.14 (earlier part of P0.21) |
| `03-rp3-graph-arm-ties` | RP-3c | recall graph arm, Python | P0.20: most first misses (consolidation recall) |
| `04-rp3-temporal-spreading-ties` | RP-3d | recall temporal spreading, Python | P0.20: S10, S12, S21p responses |
| `05-rp3-entity-name-order` | RP-3e | per-fact entity names | P0.20: S20, S30 reflect misses |
| `06-rp3-semantic-arm-ties` | RP-3f | recall semantic arm, Python | P0.21 H6: S17, S21h responses |

No recall SQL is changed (phase-3 §1.3 item 4). The tie key of 03, 04 and 06 is phase-3's `graph_tie_key` with the
sorted tags inserted before `id`: S17 holds observations with the same text in two tag scopes, so the key did
reach `id`. RP-2 (chunk commit order) and RP-4 (multi-document groups) are not added: P0.20 saw neither, and H6
below is green without them.

### Proofs (`runs/refpatch-proof/report.json`, proven: true)

`scripts/harness/refpatch_proof.py` now runs on a clone of `.venv-ref` (the shared venv is never reverted), counts
every `hsrun compare` difference as red (responses and webhooks too, the H6 criterion), and its
`--permute-insert-order` perturbation also reverses the insert order of `memory_links` (it already reversed the
`memory_units` batches). One run per patch, in parallel:

| Patch | Scenarios | Without (red under) | With |
|---|---|---|---|
| 01 | L01, S13, S14, S19, S21b, S21g, S21h | `memory_links` dump, both perturbations | green |
| 02 | L01, S21g, S21h | `memory_units`/`llm_requests`/`async_operations` dumps, request multisets (insert-reverse) | green |
| 03 | L01, S13, S14, S19 | recall responses (hashseed-1; insert-reverse except S14) | green |
| 04 | S12, S21p (pilot replay, exact profile) | recall responses, both perturbations | green |
| 05 | `harness/refpatch/proof/P05-reflect-tool-trace.yaml` | reflect tool-trace entity order, both perturbations | green |
| 06 | S14, S21h | recall responses (S14 insert-reverse; S21h both) | green |

Some scenarios were dropped from a patch's proof set because they were not red without the patch under the
deterministic perturbations:

- S11 for 03: under MockLLM its graph ties do not reach a response.
- S10 for 04: on exact-mock no spreading tie arises, which is why 04 is proven on the pilot.
- S17 for 06: it was red in one attempt only. Its tied observations are written by consolidation, which the
  insert perturbation does not reorder.

Before `memory_links` was perturbed, 04 was red only by chance (S21p in one of two attempts), because link heap
order otherwise follows the random-UUID sort of `bulk_insert_links`.

### H6 on exact-mock

`scripts/harness/h6-repeat.sh --runs 10 --jobs 8` (`hsrun repeat --runs 10 --profile exact-mock --drop-pgdata`
over all 31 scenarios, sharded by scenario) on the shared `.venv-ref` with patches 01–06: 310 runs, 1,395 pairs,
all identical (dumps by `hsdump diff`, per-step request multisets, normalised responses, webhooks), 0 misses,
0 errors.

Before patch 06, the same run had two scenarios with response differences only: S17 `09-recall-family-strict`
(9 of 45 pairs) and S21h `04-recall` (43 of 45). Both were semantic-arm ties over identical embeddings, which led to
RP-3f. Before H-24, S21a `02-recall-weir` differed in 2-run repeats. Recall `trace: true` showed what each arm kept:

- graph/world and graph/observation differed in members (84 vs 83 items);
- semantic/observation differed in tie order.

The graph CTEs' `LIMIT budget` and the semantic fetch `LIMIT` cut among equal scores in heap order. Those are
recall-SQL ties, so H-24 compares that one response by length only.

`tables.yaml` calibration (H8):

- `GET …/entities` gets a tie-group rule (`order: time`, `by: [mention_count, last_seen]`; P0.20 input 4).
- The S21a recall gets the bank-scoped `order: unchecked` rule (H-24).
- No volatile, `float_tol` or excluded entry was added or removed. H6 found no other value that differs between runs.
- `go test ./internal/harness/dump -run TestReasonsPresent` passes.

### Pilot recordings with the patches

`h6-repeat.sh --runs 3 --recordings recordings/pilot` (exact profile, replay, 150 ms) on the patched reference:

- 19 of 31 scenarios have no miss, and all their pairs are identical.
- 12 scenarios miss: L01, S10, S11, S13, S14, S19, S20, S21a, S21b, S21g, S21h, S30. In each of them the miss keys
  are identical in all three runs (`misses_same_in_every_run`), so each miss is a deterministic request body that
  the patches changed against the unpatched pilot:
  - 02 and 03 change the order of consolidation candidates and of observations;
  - 05 changes the entity order in reflect tool results (S20, S30).
- P0.19b re-records all of these.
- L01 (one of the 12) also differs between runs in `28-locomo-q031`, in the response only: temporal/world holds
  the same 15 facts at 0.21 in another order. A fact cut by one source's spreading `LIMIT 10` (a recall-SQL tie) in hop 1 comes back in hop 2.
  Exact-mock does not produce this shape; the final recording will, unless P0.19b exempts the step or the plan
  accepts a recall-SQL patch (see the P0.21 report).

## P0.19b Final recording with the patches, H5 and H6

First pass (superseded by the fix-up below; its recordings were replaced):

Reference: shared `.venv-ref` with RP-3a–RP-3f (`applied.lock`), profile `exact`, record against OpenRouter
(`scripts/harness/final-record.sh`, `--quiesce-timeout 60m`), 2026-12-04. All 31 public scenarios and the private
F01 recorded on the first attempt: 0 broken, 0 misses, 0 hallucinated ids in every record run. S20 was recorded a
second time (see below). C7 on `recordings/{synthetic,locomo}`: 312 chat bodies, 0 violations.

### H5 (one replay on a fresh DB, `hsrun compare` record vs replay)

| Result | Scenarios |
|---|---|
| identical (28 of 31) | 24 at once; S13, S21g, S21h after H-25 (capped id sample); S20 on its second recording |
| response only | L01 `28-locomo-q031` (temporal spreading `LIMIT 10` tie, RP-3d remainder) |
| chat miss | S19 `05-retain-edited-tail` (1), S21a `01-retain-huge` (1) |
| private F01 | 0 misses, 0 hallucinated ids, final `hsdump diff` empty after H-25/H-26 |

### H6 (`h6-repeat.sh --runs 10 --recordings recordings`, 150 ms)

28 of 31 scenarios identical in all 45 pairs (S20 on its second recording). Red:

- **L01**: `28-locomo-q031` response in 45/45 pairs, nothing else. The cause is the one P0.21 predicted (class c, recall SQL).
- **S21a**: a consolidation miss in 10/10 runs, a different key in each. The "closest existing observations" of the
  consolidation prompt differ: the consolidation-internal recall cuts equal-score candidates at its SQL `LIMIT`s
  (H-24's cause, now inside consolidation, so it reaches the LLM body). Class (c), recall SQL.
- **S19**: a miss in 8/10 runs at the same recorded request, permuting `source_memories` of observations with two or
  more sources. Cause: `memories/pg/consolidation.py` stores observation sources as
  `(SELECT array_agg(DISTINCT e) FROM unnest(source_memory_ids || $2::uuid[]) e)`, which orders them by random UUID
  value; `consolidator._build_observations_for_llm` shows them in that order. Class (c), new: not covered by RP-3.
  A Python-only fix would order each observation's `source_memories` by the tie key T in
  `_build_observations_for_llm`. It changes consolidation bodies, so every scenario would need a new recording.

The first S20 recording missed `03-reflect-saturday` in 10/10 replays with one fixed key (the reflect recall tool
result had a different second memory). The replays agreed with each other, so the record run was the outlier. A
second recording replays clean: H5 identical, 10/10 H6 pairs identical. The cause of the record-only divergence was
not traced.

### Fix-up: RP-3g, RP-3h, H-27 and a second full recording

The three red scenarios of the first pass, and S20, which a verifier saw miss in 2 of 11 replays, were taken up
again (unattended; the decisions are in `reports/phase0/P0.19b.md`).

- **S19 → RP-3g (patch 07).** The cause above is confirmed. The fix sits in recall, not in
  `_build_observations_for_llm`: `memory_engine` reads each observation's sources in `array_agg(DISTINCT)` order
  and uses that order for `source_fact_ids`, for the source-fact token budget and, through
  `recall_result.source_facts`, for the consolidation prompt. Patch 07 sorts each observation's sources by `T`
  after the rows are read. With 07 on the first-pass recording, S19 replayed with 0 misses in 3 of 3 runs, and every
  pair was identical once the dump compared `source_memory_ids` as a set (H-27): the stored array keeps UUID order.
- **S21a → RP-3h (patch 08).** The S21a misses differ in the observation pool of one consolidation prompt (`O70`
  is one of two observations of the same source fact). A temporal-spreading tiebreak alone left the miss key varying
  (4 of 4 runs, 3 different keys). With the graph-expansion CTE tiebreaks added, all 4 runs missed at one key (the
  first-pass recording predates the patch), so the replay is deterministic. Neither of the UUID-ordered caps
  (per-entity `LIMIT 200`, observation `connected_sources`) binds: S21a's largest entity has 58 units.
- **L01 → RP-3h.** The spreading `LIMIT 10` tie P0.21 predicted; patch 08 orders it by content.
- **S20.** On the first-pass recording, 85 more replays had no miss: 8 sequential, 3 under perturbations
  (`--permute-insert-order reverse` and `perm:7`, `--reply-order reverse`), 2 with 2 s and 4 s reply delays
  (whole run past the 30 s bank cache), 20 under load (10 parallel processes), 52 with a recall probe of the same
  query (`trace: true`). The verifier's 2 misses are real: in them the reflect recall put `Fenna Okonkwo-Hart's rye
  loaf…` second. The trace shows why that order is one step away: `half rye` scores RRF 1/62 + 1/61 = 0.032522,
  `sells out` 1/61 + 1/63 = 0.032266; if `sells out` took temporal rank 2 (it ties `opened a bakery` at 0.21),
  the two would tie exactly, and the first-seen order puts `sells out` first. What swaps the two 0.21 targets was
  not found: same server log, same proxy sequence, autovacuum off, and the spreading ties are ordered by RP-3d.


## P0.22 Determinism on the private corpus (H5, H6)

`scripts/harness/private-determinism.sh` replays `recordings/private/family/F01-family-rebuild` 10 times
(`hsrun repeat`, exact, 150 ms, `--drop-pgdata`) and writes counts and hashes only. The recording that exists (P0.19b
first pass) was made on RP-3a–f, so the runs used a clone of the reference with 07 and 08 reverted
(`runs/p022/venv-ref-af`, `refpatch apply --without 07 --without 08`). The shared `.venv-ref` was not touched.

| Check | Result |
|---|---|
| H5: misses, hallucinated ids, errors | 0, 0, 0 in all 10 runs |
| H5: request multiset (step, endpoint, key, occurrence) = recording's `session.jsonl` (chat 54, embeddings 216) | 10/10 |
| H6: pairs identical (`hsdump diff`, request multisets, responses, webhooks) | 45/45 |
| canonical final dumps (without `labels.json`) | 1 distinct sha256 in 10 runs |
| same recording on the shared reference (RP-3a–h), one replay | 7 chat misses, one per retain step 2–8 |

The S19 cause (observation-source order, RP-3g) gave no miss in this corpus on RP-3a–f. The final-patch-set check
needs F01 recorded again on RP-3a–h (P0.19b), then the same script with `--record` on the shared reference
(`reports/phase0/P0.22.md`).

## P0.27 Phase gate: fixes found by the gate runs

The P0.19b fix-up (f8133ec: patches 07/08, all 31 public scenarios recorded again on RP-3a–h) checked before
commit: every record run's `session.jsonl` equals its recording; one replay of each on the shared `.venv-ref`
(01–08) has 0 misses, 0 hallucinated ids, and `hsrun compare` record vs replay identical for 31/31. F01 was
recorded again on RP-3a–h ($0.033120); its replay is identical to its record run.

| Gate finding | Cause | Fix |
|---|---|---|
| G0.8: no record run to compare with | record runs lived only in `runs/` and were overwritten | `recordings/record-runs/<scenario>/` (56 MB, no pgdata) from `scripts/harness/record_runs.py`; F01's under `recordings/private/record-runs` |
| G0.9: S15b, S21f 1/10 runs without the `scope=verification` row of `llm_requests` | the startup LLM check's trace row waits for a 0.5 s flush that is skipped or fails before the migrations | H-30: `exclude_rows` in `tables.yaml` |
| G0.10: proof of 04 unstable | with 08 the spreading SQL orders by content, so the old perturbations no longer move the tie | `hsrun --reverse-unordered spreading,obs-sources`; 04 is red without only under it, every run |
| G0.9 (second run): S21p 1/10 runs miss at `09-retain-zulu` | libfaketime 0.9.13 thread race: `read_config_file` clears the static file name; a thread that checks it then reads no file and parses `+0`, i.e. real time. The query analyzer's `datetime.now()` gave 2026-12-05 06:08 instead of 2026-03-01 09:04, recall lost its temporal arm | the MT library (`PTHREAD_SINGLETHREADED_TIME`), built by `scripts/harness/build-faketime.sh`; S21p 3/96 → 0/96 runs on the same load |
| Linux G0.1: `TestMissIs403AndNotRetried` flaky | the proxy logs the miss after the 403 is sent | the test waits for the log entry (200 runs, `-cpu 1,2`) |
| Linux: reference hangs at startup | Ubuntu's libfaketime 0.9.10: `time.sleep` in a thread fails with EINVAL | 0.9.13 from source, sha256-pinned, in the container |
| Linux G0.1: `TestReplyOrderReverse` control flaky | requests 2 ms apart, answers 300 ms after each, could reach the client in either order | 50 ms between arrivals |
| Linux G0.8: record (Mac) vs replay (Linux) differ in 24/31 scenarios | pgvector cosine values differ by about 1e-7 between the platforms (`scores.semantic`, `memory_links.weight`); requests, ids and links are equal | open: cross-platform tolerance or Linux record runs (planner) |

Refpatch proofs on the final recordings (red without under at least one perturbation, green with under all):
01 (S13, S14, S19, S21b, S21g, S21h, L01), 02 (S21g, S21h, L01), 03 (L01, S13, S14, S19), 04 (S12, S21p:
`unordered-reverse` only), 05 (P05 trace), 06 (S14, S21h), 07 (S21a, L01: the only public recordings with
multi-source observations), 08 (S21a, L01).
