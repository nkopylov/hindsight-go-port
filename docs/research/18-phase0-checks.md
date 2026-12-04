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
