# 09 — Prompt inventory (Hindsight 1.3.0, hindsight_api/)

Status: complete for the kept scope. Scratch scripts (not part of the port): `tools/spikes/prompts/consts.py` (AST constant
sizes), `tools/spikes/prompts/render.py` (renders consolidation/reflect prompts with stubbed imports and a frozen clock),
`tools/spikes/prompts/measure.py` (static prompt bytes per area).

Paths below are relative to `reference/hindsight-api-slim/hindsight_api/` unless prefixed.

## 1. Call-site map (every place a chat request is built)

Found with `grep -rn '"role": "system"\|"role": "user"\|\.call(\|call_with_tools('` outside providers/tests.

| scope (trace) | builder → call | file:line |
|---|---|---|
| `retain_extract_facts` | `build_chunk_prompt_parts` → `llm_config.call` (batch API: `_build_request_body`) | retain/fact_extraction.py:2179-2283, 2027-2038 |
| `consolidation` | `build_consolidation_system_prompt` + `build_consolidation_input` → `_call_with_one_reask` | consolidation/consolidator.py:4051-4111, 3928-3954 |
| `consolidation_dedup` | `_DEDUP_PROMPT.format` → `call` | consolidator.py:363-369 |
| `reflect` (tool loop) | `build_system_prompt_for_tools` + `build_agent_user_prompt` → `call_with_tools` | reflect/agent.py:693-708, 1439 |
| `reflect` (closing) | `build_done_request_prompt` appended → `call_with_tools(tool_choice=done)` | agent.py:915-937 |
| `reflect` (forced synthesis / map / reduce / round query) | `_tracked_llm_call` | agent.py:807-849, 1044-1096, 1385-1397 |
| `reflect_structured` | inline f-string | agent.py:377-418 |
| `reflect` (length rewrite) | inline | agent.py:2262-2340 |
| `mental_model_retraction_ops` / `mental_model_delta_ops` | `build_structured_*_prompt` → `request_delta_operations` | memory_engine.py:19329-19343, 19428-19482; reflect/delta_ops.py:518-604 |
| startup probe | `"Say 'ok'"` | providers/openai_compatible_llm.py:1142 etc. |
| all structured calls (re-ask) | `reask_messages` | llm_wrapper.py:477-497 |
| all tool calls | `tools_via_schema.as_text_messages` / `turn_request` | providers/tools_via_schema.py:136-373; llm_wrapper.py:1650-1730 |

Not LLM chat (out of this inventory): decision model (System One typed questions), T5 query analyzer (unused),
`think_utils.reflect` (dead), `prompt_preview.py` (renders the same builders for the
`POST …/prompt-preview` endpoint, api/http.py:5370-5400 — it must be ported with them and is itself a convenient
golden source: it returns the exact text the real call sends, split into blocks).

## 2. Prompt inventory

Sizes are UTF-8 bytes of the *evaluated* Python constant (AST `literal_eval`, script `tools/spikes/prompts/consts.py`), not
source bytes. `══` rule lines are 74 x U+2550 (3 bytes each = 222 bytes per rule line), so byte counts are ~2x char
counts in the retain prompts.

### 2.1 Retain — fact extraction (`engine/retain/fact_extraction.py`), scope `retain_extract_facts`

Request: `messages=[system: P_sys, user: P_user]` (fact_extraction.py:2257-2260), `response_format=<pydantic model>`,
`skip_validation=True`, `prompt_cache=PromptCachePrefix(system_instruction=P_sys, response_schema=...)` (2222).
Batch-API path builds the identical pair in `_build_request_body` (2027-2038). Built by `build_chunk_prompt_parts`
(1773-1817), the same builder the prompt-preview endpoint calls (`engine/prompt_preview.py:373`).

| id | file:line | bytes | role | notes |
|---|---|---|---|---|
| R.BASE `_BASE_FACT_EXTRACTION_PROMPT` | 1090-1150 | 5025 | system template | slots `{language_section}{retain_mission_section}{extraction_guidelines}` ... `{examples}` |
| R.CONCISE_GUIDE `_CONCISE_GUIDELINES` | 1153-1174 | 1610 | fragment | ✅/❌ emoji (4 bytes each) |
| R.CONCISE_EX `_CONCISE_EXAMPLES` | 1177-1210 | 2688 | fragment | starts with `\n\n` |
| R.CONCISE `CONCISE_FACT_EXTRACTION_PROMPT` | 1213-1218 | ~9.3 KB | system (default mode) | **two-stage format**: BASE.format(guidelines, examples, and re-inserts literal `"{language_section}"`, `"{retain_mission_section}"`) at import; formatted again per config (1649) |
| R.CUSTOM `CUSTOM_FACT_EXTRACTION_PROMPT` | 1221-1226 | ~5.0 KB+instr | system (mode=custom with instructions) | guidelines slot = `{custom_instructions}`, examples = "" |
| R.VERBATIM_GUIDE `_VERBATIM_GUIDELINES` | 1229-1241 | 1151 | fragment | |
| R.VERBATIM `VERBATIM_FACT_EXTRACTION_PROMPT` | 1243-1248 | ~6.2 KB | system (mode=verbatim) | |
| R.VERBOSE `VERBOSE_FACT_EXTRACTION_PROMPT` | 1252-1368 | 8643 | system (mode=verbose) | own template, slots `{language_section}{retain_mission_section}` |
| R.CAUSAL `CAUSAL_RELATIONSHIPS_SECTION` | 1372-1384 | 916 | appended | when `retain_extract_causal_links` and mode != verbatim (1657-1661) |
| R.OPTDIM `OPTIONAL_DIMENSIONS_SECTION` | 1538-1547 | 672 | appended | when `retain_optional_fact_dimensions`; prompt first passes `_null_instead_of_na` (1550-1561: `'N/A'`/`"N/A"` → `null`) |
| R.LABELS `_build_labels_prompt_section` | 1427-1512 | dyn | appended | built from bank `entity_labels` config; `"\n".join(lines)`; first line begins `\n\n══…`; sub-builder `_append_map_fields_prompt` 1387-1405 (recursive, indent += 4, bullet `•`) and `build_free_form_entities_instruction` 1408-1424 (2 variants) |
| R.LANG_RULE `_DEFAULT_LANGUAGE_RULE` | 1069 | ~160 | system slot `language_section` | via `default_language_section(rule, lang)` = `rule+"\n\n"` if no output language else `""` (prompt_utils.py) |
| R.OUTLANG `output_language_directive(lang)` | prompt_utils.py | dyn | appended last (1720) | `""` when unset; else `\n\nIMPORTANT: Respond exclusively in {L}. Translate any source content into {L}. All output text — including fact text, observations, entity names, and the final response — must be in {L}.` |
| R.USER `_build_user_message` | 1918-2024 | dyn | user | f-string, see 3.1 |
| R.MISSION `_retain_mission_preamble` | 1825-1842 | dyn | user prefix | `══…\nFOCUS — What to retain for this bank (takes priority over the general guidelines)\n══…\n\n{mission}\n\n`; NOT brace-escaped (not formatted) |
| R.NEIGH `_NEIGHBOUR_RULE/_REMINDER/_BEFORE_HEADER/_AFTER_HEADER` | 1870-1884 | 261/361/+ | user | only when neighbour context on (`context_before/after` non-empty) |
| R.ATTACH attachment section | 1980-2003 | 1724 (+N) | user | only when chunk has attachment placeholders; `_numbering_phrase` → `"1"` or `"1 to N"` (1865-1867) — attachments deferred in port scope, keep text anyway |
| R.LANG_REM `_LANGUAGE_REMINDER` | 1077 | 66 | user tail | via `default_language_section(...).rstrip()` |
| R.CUSTOM_REM `_CUSTOM_INSTRUCTIONS_REMINDER` | 1083-1085 | 109 | user tail | only custom mode with instructions |
| R.SHAPE_REPAIR `_shape_repair_message` | 2094-2120 | dyn | re-ask user turn | `Keys you used: ` + `', '.join(sorted(observed))`, `Valid keys…: ` schema field order |
| R.ENVELOPE `_ENVELOPE_CORRECTION` | 2123-2127 | ~230 | re-ask user turn | when reply has no `facts` envelope (2306) |
| R.SCHEMA response models | 177-571 (`ExtractedFact` 277, `FactExtractionResponse` 319, `ExtractedFactVerbose` 384, `…NoCausal` 483, `VerbatimExtractedFact` 533) + dynamic `create_model` 1533/1590/1675/1690/1744/1753 | — | `response_format` | 60 `description=` strings in this file: every description reaches the wire (strict json_schema or pasted as soft schema text, see 08 §8). Variants: mode x causal x string_pattern x optional_dims x labels x free_form |

Re-ask: `reask_messages(messages, reply, correction)` (llm_wrapper.py:477-497) appends
`{"role":"assistant","content":<reply serialized>}` + `{"role":"user","content":correction}`; reply serialization:
BaseModel → `model_dump_json()`, dict/list → `json.dumps(reply, ensure_ascii=False, default=str)` (default separators
`", "`/`": "`), else `str()`.

Mode selection (1637-1653): `custom` **and** non-empty `retain_custom_instructions` → R.CUSTOM with
`custom_instructions=escape_for_prompt(instr)`; `verbose` → R.VERBOSE; `verbatim` → R.VERBATIM; anything else
(incl. custom with empty instructions) → R.CONCISE. `chunks` mode never calls an LLM (prompt_preview.py:55-66).
Assembly order of P_sys: template.format(...) → [+CAUSAL] → [_null_instead_of_na(...) + OPTDIM] → [+LABELS] →
+OUTLANG.

### 2.2 Consolidation (`engine/consolidation/prompts.py`, `consolidator.py`), scope `consolidation`

Request (consolidator.py:4088-4111): `[system: C_sys, user: C_user]`, `response_format=_build_fact_response_model(ids)`
(1501-1520, enum of this batch's `F1..Fn`, effect/adds/kind enums), `skip_validation=True` on the first call,
`prompt_cache=PromptCachePrefix(system_instruction=C_sys)`.

| id | file:line | bytes | role | notes |
|---|---|---|---|---|
| C.SYS `build_consolidation_system_prompt` | prompts.py:233-257 | ~13.5 KB | system | concatenation of role line + mission-priority line + `language_section` + `_TIME_RULE` + `_RULES` + `_INPUT_FORMAT` + `_OUTPUT_SECTION` + `output_language_directive(L)`, then **`template.format()` with no args** (257) → every `{{`/`}}` in `_RULES`/`_OUTPUT_SECTION` collapses to `{`/`}` |
| C.LANG `_DEFAULT_LANGUAGE_RULE` | prompts.py:26-30 | 559 | system | `## LANGUAGE` section, dropped when output language set |
| C.OBS_FIELDS `_OBSERVATION_FIELDS` | prompts.py:32-37 | 885 | in `_INPUT_FORMAT` | |
| C.RULES `_RULES` | prompts.py:112-150 | 5727 | system | contains one `{{…}}` JSON example (deletes) |
| C.TIME `_TIME_RULE` | prompts.py:156-162 | 1136 | system | |
| C.OUTPUT `_OUTPUT_SECTION` | prompts.py:164-217 | 3980 (source, pre-collapse) | system | worked example with `{{`-escaped JSON |
| C.INFMT `_INPUT_FORMAT` | prompts.py:220-231 | 866 (+885) | system | module-level **f-string** embedding `_OBSERVATION_FIELDS` |
| C.USER `build_consolidation_input` | prompts.py:68-93 | dyn | user | `## MISSION\n\n{escape_for_prompt(mission or _DEFAULT_MISSION)}\n\n` + [`## CAPACITY CONSTRAINT\n\n{escape(note)}\n\n`] + `## TIMEZONE\n\nEvery time below is local time in {tz or 'UTC'}, offset included. When the text states a date or a time of day, write that local one as shown.\n\n` + `_SPLIT_INPUT_SECTION` (prompts.py:42-50); then `.format(facts_text=, observations_text=)` |
| C.MISSION_DEFAULT `_DEFAULT_MISSION` | prompts.py:13-16 | ~150 | user | |
| C.CAPACITY notes | consolidator.py:4029-4042 | dyn | user | two variants: `OBSERVATION LIMIT REACHED (M/M). …` (slots==0) or `This scope has R observation slot(s) remaining (out of M): …` (0<R<=len(batch)) |
| C.FACTS facts_text | consolidator.py:4004-4026 | dyn | user | per fact `[F{i}] {text}` + ` (occurred_start=…, occurred_end=…, mentioned_at=…)` + optional `\n  closest existing observations: O3, O1 (stated after this fact)`; joined `\n`; facts sorted oldest-first by `_latest_time` (stable `sorted`, None → datetime.min UTC) |
| C.OBS observations_text | consolidator.py:3816-3860, 3991-4002 | dyn | user | `"[\n" + ",\n".join(json.dumps(o, ensure_ascii=False)) + "\n]"` or `"[]"`; dict key order: `id, text, proof_count, occurred_start?, occurred_end?, mentioned_at?, newer_than_input_facts?, source_memories?` (source: `text, occurred_*?, mentioned_at?`) |
| C.REASK `_call_with_one_reask` correction | consolidator.py:3943-3954 | dyn | re-ask user | embeds **pydantic error list**: `- {'.'.join(loc) or '(top level)'}: {msg}` for first 10 `exc.errors()` |
| C.DEDUP `_DEDUP_PROMPT` | consolidator.py:204-224 | 792 | single user msg, scope `consolidation_dedup` | `.format(new=anchor_text, existing=best_text)`; uses `\`-newline continuations (source ≠ value); response_format `_DedupDecision` (173) |

Times in consolidation prompts: `_prompt_time` (consolidator.py:1620-1637) =
`dt.astimezone(bank_tz).isoformat(timespec="minutes").replace("+00:00","Z")` → `2026-10-21T09:48Z` /
`2026-11-08T14:35+08:00`.

Rendered sizes (defaults, `tools/spikes/prompts/render.py`): C.SYS = 13 334 bytes (no output language) / 12 973 (with one);
minimal C.USER = 363 bytes.

### 2.3 Reflect agent (`engine/reflect/prompts.py`, `agent.py`, `tools_schema.py`), scope `reflect`

Tool loop request: `[system: F.TOOLS, user: F.AGENT_USER]` (agent.py:693-708), then `call_with_tools`, which on the
wire becomes text turns via `tools_via_schema.as_text_messages` (providers/tools_via_schema.py:321-373): the system
message gets `"\n\n## Functions\n\nYou act by calling these functions:\n\n" + json.dumps(functions,
ensure_ascii=False, indent=1)` appended (314-318), every tool result becomes a user turn
``Result of `{name}`:\n{content}``, consecutive user turns are joined with `"\n\n"`, and a final user turn
`turn_request(...)` (136-165) asks for the call.

| id | file:line | bytes (rendered, defaults) | role | notes |
|---|---|---|---|---|
| F.TOOLS `build_system_prompt_for_tools` | prompts.py:213-636 | 11 818 (MM+obs, budget mid); 10 453 (obs only, no budget) | system | `"\n".join(parts)`; conditional sections: directives (after line 1), role = `mission.strip()` or `_DEFAULT_ROLE` (31), `_TOOLS_LANGUAGE_RULE` (137-143, dropped when output language set), fixed CRITICAL/Reasoning/`_GROUNDING_BOUNDARY` (674-683)/Temporal/Conflicts/Showing-reasoning blocks (282-339), retrieval levels (346-441: 1-3 levels x 4 recall_body variants), `## Search Plan` (447-467, uses Python `str.title()` on headers), `## Query Strategy`, budget low/mid/high (497-539, lower-cased), `## Workflow` numbered steps (541-576), output format plain vs document (578-610), `_current_datetime_section(tz)` (52-56; **clock**), `bank_name_line` (172-179), `Mission: {mission}` (raw, not stripped), `bank_disposition_line` (182-210: plain `Disposition: a=1, …` when all neutral, else + `build_disposition_description` from search/think_utils.py:21-50), `\n## Additional Context\n{context}`, `build_directives_reminder` (102-129) |
| F.AGENT_USER `build_agent_user_prompt` | prompts.py:146-169 | dyn | user | `query + ["\n\n## Bank mission (it governs what you search and how you answer)\n" + mission.strip()] + output_language_directive(L)` |
| F.DIRECTIVES `build_directives_section` | prompts.py:70-99 | dyn | system | rules `**{name}**: {content}` or `content` (59-67) |
| F.DONE_REQ `build_done_request_prompt` | prompts.py:984-1011 | 848 (q="Q?") | closing user turn (agent.py:918-923) | + `_DOCUMENT_SHAPE_INSTRUCTIONS` (973-981) in document mode, `_length_directive` (882-901), output language |
| F.FINAL_SYS `build_final_system_prompt` | prompts.py:1171-1210 | 2 729 | system of forced synthesis | `_FINAL_SYSTEM_PROMPT_BASE` (1117-1147) `.format(role_section=escape_for_prompt(mission.strip()) or _DEFAULT_FINAL_ROLE, grounding_boundary, no_ids_rule)`; parts `.strip()`ed, empties dropped, joined `"\n\n"`; `_FINAL_LANGUAGE_RULE` (1162-1168); **clock** last |
| F.FINAL_USER `build_final_prompt` | prompts.py:904-961 | dyn | user of forced synthesis | `_bank_identity_section` (856-879) + `## Retrieved Data` blocks `_render_history_block` (711-721: `\n### From {tool}:\n```json\n{json.dumps(output, default=str, ensure_ascii=False)}\n````) newest-first under a token budget, `## Question`, `## Instructions` + `_FINAL_INSTRUCTIONS` (700-708), length directive, output language |
| F.CLAIMS_SYS / F.CLAIMS_USER | prompts.py:1038-1051 / 1054-1066 | 862 / dyn | split-synthesis map call (agent.py:1072-1083), temp 0 | history split by `split_context_history` (752-853; token counting) |
| F.REDUCE_USER `build_reduce_prompt` | prompts.py:1069-1114 | dyn | split-synthesis reduce (agent.py:1086-1096) | system = F.FINAL_SYS |
| F.ROUND_QUERY_SYS | prompts.py:1021-1029 | 649 | system of decision-orchestrated query distillation (agent.py:1385-1397) | user = `query` or `query + "\n\n## Context\n" + context` |
| F.MM_CONTEXT `build_mental_model_refresh_context` | prompts.py:1501-1539 | 839 / 927 | reflect `context` of a mental-model refresh (memory_engine.py:19031) → lands in F.TOOLS `## Additional Context` | full vs delta variant |
| F.STRUCT_OUT_SYS + F.STRUCT_OUT_USER | agent.py:404-409 / 377-401 | ~270 + dyn | scope `reflect_structured` | f-string with `"""` around the answer; `json.dumps(response_schema, indent=2, ensure_ascii=False)` of the **caller's JSON schema in request key order**; per-field lines `- {name} ({type}) (REQUIRED|optional): {desc}`; response_format = `create_model("StructuredResponse", ...)` from the caller schema (agent.py:345-363) |
| F.TRIM (text) | agent.py:2269-2274 | ~200 + dyn | length rewrite | user `Target budget: {max_tokens} tokens.\n\nText to rewrite:\n{answer}` |
| F.TRIM (document) | agent.py:2262-2268, re-ask 2326-2338 | ~340 + dyn | length rewrite, doc mode | |
| F.PICTURES `_PICTURES_NOTE` | agent.py:1961-1964 | ~170 | user part | knowledge-bank pictures (deferred) |
| F.LOOP feedback strings | agent.py:173 `_COMPACTED_TOOL_RESULT`; 490 `_FRESH_PAGES_GUIDANCE` (a `guidance` key in a tool result, 1893); 863-866 / 988 done re-ask (`{"error": ...}` tool message); 2381 `_SEARCH_FIRST_ERROR` (sent 1550); 1718 and 2732-2809 tool errors | small | tool-result turns | |
| F.TOOLDEFS reflect tool descriptions | tools_schema.py:18-420 (`TOOL_SEARCH_MENTAL_MODELS` 18, `…OBSERVATIONS` 51, `TOOL_RECALL` 82, `TOOL_READ_MENTAL_MODELS` 117, `TOOL_EXPAND` 149, `TOOL_DONE_ANSWER` 216, markdown 272-298, output language 301-316, directives 319-377, `TOOL_ANSWER_READY` 385) | 6 738 as declared in the system turn (default 6 tools) | system (declarations) + response schema | `copy.deepcopy` + dict surgery; **property order is load-bearing** (`_done_tool_for_markdown_document` reorders keys) |
| F.TURN_REQ `turn_request` + violation re-ask | tools_via_schema.py:136-165, 195-228; llm_wrapper.py:1720-1730 | small | user | `purpose = description.split(". ")[0].strip().rstrip(".")`; re-ask `That reply does not fit the required format: {violation}. ` + request |

Dead in the server (only tests import them): `DELTA_SYSTEM_PROMPT` (prompts.py:1830-1851), the `FINAL_SYSTEM_PROMPT`
constant (1214), and the whole think path in `search/think_utils.py` (`build_think_prompt`, `get_system_message`,
`reflect`, scope `memory_think`) — only `build_disposition_description` is live (grep: no non-test importer). Do
not port them; record "not ported: unreachable" in deviations.

### 2.4 Mental-model (page) delta refresh (`reflect/prompts.py`, `reflect/delta_ops.py`, `memory_engine.py`)

| id | file:line | bytes | role | notes |
|---|---|---|---|---|
| M.DELTA_SYS `STRUCTURED_DELTA_SYSTEM_PROMPT` | prompts.py:1217-1417 | 13 419 | system, scope `mental_model_delta_ops` (memory_engine.py:19474-19482) | constant; source `\\n` → value backslash-n |
| M.DELTA_USER `build_structured_delta_prompt` | prompts.py:1542-1668 | dyn | user | `## Topic`, `## CURRENT DOCUMENT …` + json fence of `current_doc.model_dump_json()` (memory_engine.py:19429), facts `- [{type}:{id}] {text, \n→space}` or `(no supporting facts retrieved)`, document-budget hint (EXCEEDED / >=80%, uses `count_prompt_tokens(current_content)`), output-budget hint, truncation note, task footer (1625-1643); token-fitted by `_fit_structured_delta_prompt_parts` (1454-1498) with `truncate_to_tokens` |
| M.RETRACT_SYS `STRUCTURED_RETRACTION_SYSTEM_PROMPT` | prompts.py:1671-1744 | 4 292 | system, scope `mental_model_retraction_ops` (memory_engine.py:19329-19343) | |
| M.RETRACT_USER `build_structured_retraction_prompt` | prompts.py:1747-1827 | dyn | user | facts `- [{type}] {text}`; `(none)` / `(none listed)` |
| M.CORRECTION `_correction_prompt` | delta_ops.py:418-442 | dyn | re-ask user turn | `json.dumps(op, ensure_ascii=False, default=str)[:600]` (code-point slice); `What failed: {error}` = `str(exception)` |
| M.UNREACHABLE `_unreachable_correction_prompt` | delta_ops.py:455-498 | dyn | re-ask user turn | `- {block.id}: {block.text[:80]!r}` = **Python `repr()`** of a str |

Request: `request_delta_operations` (delta_ops.py:518-604): `response_format=DeltaOperationList`,
`skip_validation=True`, one re-ask via `reask_messages`, plus one identical resend on `OutputTooLongError`
(`_call_resampling_a_runaway`, 501-515).

### 2.5 Other prompts

| id | file:line | bytes | port | notes |
|---|---|---|---|---|
| P.PROBE `"Say 'ok'"` | providers/openai_compatible_llm.py:1142, anthropic_llm.py:308, gemini_llm.py:333 (+4 dropped providers) | 8 | keep | startup `verify_connection` |
| P.SCHEMA_SOFT `_SCHEMA_INSTRUCTION` + schema dump | openai_compatible_llm.py:86-89 (see 08 §3.2) | ~130 + schema | keep | soft path (production default `LLM_STRICT_SCHEMA=false`, config.py:1386): first system message += `"\n\n" + instr + "\n" + json.dumps(schema, indent=2, ensure_ascii=False)` |
| P.ANTHROPIC_SOFT | anthropic_llm.py (08 §4) | ~50 + schema | keep | `"You must respond with valid JSON matching this schema:\n" + json.dumps(schema, indent=2)` (ensure_ascii default True!) |
| P.DECISION instructions | decision_model.py:276-299, decision_rerank_interface.py:40, 52, 133 | ~1.3 KB | drop | decision-model provider default `none` (config.py:1815); typed System One questions, not chat |
| P.T5 query analyzer | query_analyzer.py:661-668 | 339 | drop | only `TransformerQueryAnalyzer`; server builds `DateparserQueryAnalyzer` (memory_engine.py:3166) |
| P.OCR `DEFAULT_FILE_PARSER_MARKITDOWN_OCR_PROMPT` | config.py:2120 | 499 | defer | file parsers deferred |
| P.MCP texts | config.py:2589/2600, mcp_tools.py:3787 `_EDIT_DOC`, 3918 `_INVALIDATE_DOC`, tool docstrings | — | keep (MCP area) | not sent to an LLM by the server; MCP clients read them; copy verbatim |
| P.KNOWLEDGE | knowledge/** | — | defer | knowledge banks deferred |

### 2.6 Totals (verifies the brief's "~25-30 prompts, ~150 KB")

* Static prompt text in kept scope, evaluated, literals >= 20 chars, docstrings/log/raise strings excluded
  (`tools/spikes/prompts/measure.py`): retain 33 953 B, consolidation 15 152 B, reflect 30 919 B, mental-model delta
  25 805 B → **~106 KB**. Dead `DELTA_SYSTEM_PROMPT` adds 1 929 B. Dropped/deferred (decision model, T5, OCR,
  knowledge) ~2-3 KB more. The brief's ~150 KB is high: it matches source-file bytes of the prompt modules
  (reflect/prompts.py alone is 100 017 B with comments), not prompt text. Add per-request Pydantic schema text
  (soft path, 08 §8) on top: that is generated, not authored, and belongs to the schema goldens.
* Count: **19 distinct LLM call kinds** in kept scope (retain extract; retain envelope re-ask; retain shape re-ask;
  consolidation; consolidation schema re-ask; consolidation dedup; reflect tool-loop turn; tool-loop format re-ask;
  closing `done` request; forced synthesis; split map; split reduce; round query; structured output; trim text;
  trim document (+re-ask); delta ops; retraction ops; delta re-ask x2 variants) plus the startup probe, built from
  **~45 templates/fragments** (tables above). "25-30" is right only if you count top-level templates (system/user
  builders + constants) and not fragments. Planning number: ~45 files in `prompts/`.

## 3. Dynamic slots and templating mechanisms

Mechanisms in use (each needs an exact Go equivalent):

| mechanism | where | Go |
|---|---|---|
| module-level literal (incl. implicit adjacent-literal concatenation, `\`-newline continuation, `\\n` escapes) | everywhere | embedded file = evaluated value |
| module-level f-string evaluated at import | `_INPUT_FORMAT` (cons. prompts.py:220), `_NEIGHBOUR_*_HEADER` (fact_extraction.py:1883-1884), `_READY_SUFFICIENCY_GATE` = `.replace(...)` (tools_schema.py:380) | extract the evaluated value as its own file |
| two-stage `str.format` (stage 1 at import re-inserts literal `{slot}` text, stage 2 per config) | retain CONCISE/CUSTOM/VERBATIM (fact_extraction.py:1213-1248, 1649-1653) | store stage-1 result; stage 2 via `pyfmt.Format` |
| `str.format()` over a concatenated template (collapses `{{`) | consolidation system (prompts.py:257), consolidation user (93), dedup (consolidator.py:364), final system (reflect prompts.py:1200) | `pyfmt.Format` with Python semantics incl. errors |
| f-strings inside builders | all user messages, reflect sections | Go `+`/`strings.Builder`, mirroring the Python line by line |
| `"\n".join(parts)` with conditional list items | reflect F.TOOLS, directives, labels section, delta correction | same list-then-join in Go (empty strings are kept as blank lines!) |
| `"\n\n".join(p.strip() for p in parts if p.strip())` | F.FINAL_SYS (prompts.py:1210) | `pyfmt.Strip` (Python whitespace set) |
| JSON injection | consolidation observations (`json.dumps(o, ensure_ascii=False)` per line), history blocks (`default=str, ensure_ascii=False`), tool declarations (`indent=1`), structured-output schema (`indent=2`), soft schema (`indent=2`), re-ask replies, `model_dump_json()` of the structured doc | one Python-compatible encoder (ordered keys, separators, indent, ensure_ascii, float repr, `default=str`) |
| `repr()` | delta_ops.py:487 | `pyfmt.Repr(str)` |
| `str.title()` | reflect prompts.py:448 | constant inputs only (three level headers) → precompute or `pyfmt.Title` |
| `.replace` post-processing | `_null_instead_of_na` (fact_extraction.py:1550-1561), `_prompt_time` `+00:00`→`Z` | `strings.ReplaceAll` (same semantics) |
| `escape_for_prompt` | retain custom instructions, consolidation mission/capacity, final-system mission | regex with lookbehind → hand-written scanner |

Dynamic slots and their sources:

| slot | prompt | value source |
|---|---|---|
| `language_section` / output-language directive | R.SYS, C.SYS, F.TOOLS, F.FINAL_SYS, users of reflect/retain | bank config `llm_output_language` (resolved per bank, config_resolver) |
| `custom_instructions` | R.CUSTOM | bank config `retain_custom_instructions` (only when mode=`custom`), escaped then inserted as a value (braces stay doubled) |
| causal / optional dims / labels / free-form | R.SYS | bank config `retain_extract_causal_links` (default True, config.py:2053), `retain_optional_fact_dimensions` (False, 2066), `entity_labels`, `entities_allow_free_form` |
| retain mission | R.USER prefix | bank config `retain_mission`, raw |
| chunk, chunk index/total, event date, context, metadata, agent name | R.USER | retain request item + chunker (`_sanitize_text` applied to chunk/context); event date rendered `strftime('%A, %B %d, %Y') + ' (' + isoformat() + ')'` or `Unknown`; context `none` when empty; metadata `\nMetadata:\n  k: v` lines in dict order |
| neighbour context | R.USER | `retain_chunk_context_tokens` (default 0 = off, config.py:2052), token-trimmed neighbours |
| observations mission, capacity note, timezone | C.USER | bank config `observations_mission` (or default), `max_observations_per_scope` + remaining slots, `default_timezone` (default `UTC`, config.py:2196) |
| facts_text / observations_text | C.USER | consolidation batch (F/O aliases, `_prompt_time` in bank tz, closest-observation recall) |
| bank name, mission, disposition, directives, context, budget, flags, now | F.TOOLS | bank profile, directives table, request (`budget`, `context`, document mode), tool availability (`has_mental_models`, `include_observations`), clock |
| query, mission, output language | F.AGENT_USER | request |
| history blocks | F.FINAL_USER / F.CLAIMS_USER | tool outputs as presented by `reflect/presentation.py` (aliases f1/o1/p1/c1, minute timestamps) |
| answer, schema | F.STRUCT_OUT_USER | final answer + caller JSON schema (key order as sent) |
| document JSON, facts, budgets | M.DELTA_USER / M.RETRACT_USER | `StructuredDocument.model_dump_json()`, supporting/retracted facts, `delta_max_tokens`, `stored_max_tokens`, token counts (o200k_base default) |

## 4. System-test / mock-LLM detection phrases

The system-test stub has no scope on the wire; it identifies a pipeline step by a substring of the prompt
(`reference/hindsight-system-tests/hindsight_system_tests/steps.py:22-55`, used by `rulebook.py:421-433`). An
unmatched call returns HTTP 400 `no_stub_rule` (stub_server.py:110-120), so a byte drift in an anchor fails the
test loudly.

| step | anchor phrase | prompt / location |
|---|---|---|
| `extract_facts` | `Extract facts from the following chunk.` | R.USER fact_extraction.py:2017 |
| `consolidate` | `### Existing observations` | C.USER `_SPLIT_INPUT_SECTION` cons. prompts.py:48 (also in C.SYS `_INPUT_FORMAT` 232) |
| `reflect` | `CRITICAL: You MUST ONLY use information from retrieved tool results.` | F.TOOLS prompts.py:257 and F.FINAL_SYS 1117 |
| `reflect_answer` | `You are a thoughtful assistant that synthesizes answers from retrieved memories.` | `_DEFAULT_FINAL_ROLE` prompts.py:32 (absent when the bank has a reflect mission) |
| `reflect_closing` | ``Stop retrieving. Call the `done` tool`` | F.DONE_REQ prompts.py:1000 |
| `reflect_structured` | `You are a precise data extraction assistant.` | agent.py:407 |
| `reflect_trim` | `Rewrite the user's text so it fits within the requested token budget.` | agent.py:2270 |
| `reflect_round_query` | `You write search queries for a memory bank.` | prompts.py:1022 |
| `mental_model_delta` | `You are integrating *new information* into an existing structured document.` | prompts.py:1217 |
| `mental_model_retraction` | `You are removing *retracted information* from an existing structured document.` | prompts.py:1671 |
| `connection_probe` | `Say 'ok'` | provider `verify_connection` |

Other prompt substrings asserted directly by system tests: `DIRECTIVES (MANDATORY)` (test_43_directives.py:85,98 →
prompts.py:83); `local time in Asia/Shanghai`, `2026-11-08T07:10+08:00` (test_18_timezones.py:109-110 → cons.
prompts.py:71, `_prompt_time`); `Asia/Shanghai (UTC+08:00)`, `2026-11-08 07:10` (test_18:121-122 → prompts.py:49,
presentation.py); `search for information first` (test_40_reflect.py:124 → agent.py:2382); `Target budget: 40 tokens`
(test_45_reflect_length_budget.py:59 → agent.py:2274); `skepticism=3`, `critically examine`, absence of
`your disposition traits` (test_42_disposition.py:65-102 → prompts.py:188-210, think_utils.py:28,47); stub rule
helper ``Result of `<tool>`:`` (rulebook.py:62 → tools_via_schema.py:364); stub tool-turn detection needs the reply
schema `properties == {"call"}` with `anyOf` (stub_server.py:68-80 → tools_via_schema.py:98-123).
`prompts_for(step)` is used 45 times across tests (consolidate 15, reflect 12, extract_facts 10, …).

In-process MockLLM (`engine/providers/mock_llm.py`) keys on `scope`, not phrases, but two outputs depend on prompt
bytes: `_build_mock_facts` (382-) splits the **whole first user message** (scaffold included: `Extract facts from
the following chunk.`, `Event Date: Unknown`, `Context: none`, the language reminder, all > 10 chars) into facts,
so any byte change in R.USER changes mock facts, entities and DB dumps; `_build_mock_consolidation` parses
`^\[(F\d+)\]\s*(.+?)(?:\n|$)` over the user text, so the C.FACTS line format is load-bearing.

## 5. Byte-for-byte extraction design

Principle: the shared files hold the **evaluated Python values**, never text copied from source, and every
conditional assembly stays as Go code that mirrors the Python builder; only real `str.format` templates are
filled by a Python-compatible formatter. Go `text/template` is not used (its `{{ }}` delimiters collide with the
Python-escaped braces, and the Python builders are code, not templates).

### 5.1 `tools/prompts/extract.py` (Python, runs in a uv venv of hindsight-api-slim 1.3.0)

1. Import the modules for real (`uv sync --frozen` in `reference/hindsight-api-slim`; the stub-package loader in
   `tools/spikes/prompts/render.py` shows reflect/consolidation prompts also load with light stubs, but the generator should
   use the real venv so Pydantic and toktok match production).
2. A hand-written manifest `prompts/manifest.yaml`: `id`, `python` (dotted path or expression, e.g.
   `hindsight_api.engine.retain.fact_extraction.CONCISE_FACT_EXTRACTION_PROMPT`), `kind`
   (`literal | pyformat-template | fragment`), `slots` (for templates: the field names `string.Formatter().parse`
   reports), `source` (file:line).
3. For each entry: evaluate, write `prompts/<area>/<id>.txt` as raw UTF-8 bytes (no newline added), record
   `sha256`, byte length and slot list in `prompts/manifest.lock.json`.
4. Completeness check: AST-walk the kept modules (`fact_extraction.py`, `consolidation/prompts.py`,
   `consolidator.py`, `reflect/prompts.py`, `reflect/agent.py`, `reflect/tools_schema.py`, `reflect/delta_ops.py`,
   `providers/tools_via_schema.py`, `prompt_utils.py`) for module-level `str` constants >= 200 bytes and for
   string literals >= 200 bytes inside functions; fail if one is neither in the manifest nor in an explicit
   `ignore` list (with reason). This is what keeps the monthly upstream catch-up honest.
5. Tool definitions: dump `get_reflect_tools(...)` for every flag combination (`include_*` x document x
   language x answer_ready; directives with a fixed rule list) to `prompts/reflect/tools/<variant>.json`
   (ordered, `indent=1`, `ensure_ascii=False`) — Go embeds the base tools and re-implements the 3 surgery
   functions, checked against these.

### 5.2 `tools/prompts/render_goldens.py` (Python) + `internal/prompts/golden_test.go` (Go)

* One case file `testdata/prompts/cases.jsonl`: `{"builder": "retain.chunk_parts", "args": {...}}` with JSON
  args only (configs as dicts, datetimes as ISO strings, tz names). Python renders each case through the real
  builder (`build_chunk_prompt_parts`, `_build_extraction_prompt_and_schema`, `build_consolidation_system_prompt`,
  `build_consolidation_input`, `_consolidate_batch_with_llm`'s inner formatting via a thin wrapper,
  `build_system_prompt_for_tools`, `build_agent_user_prompt`, `build_final_*`, `build_done_request_prompt`,
  `build_chunk_claims_prompt`, `build_reduce_prompt`, `split_context_history`, `build_structured_*_prompt`,
  `_correction_prompt`, `_unreachable_correction_prompt`, `_shape_repair_message`, `reask_messages`,
  `tools_via_schema.as_text_messages/turn_request`) and writes `testdata/prompts/golden/<builder>/<n>.out`
  (raw bytes; message lists as canonical JSON). The clock is pinned by patching `reflect.prompts.datetime`
  (as in render.py) — not libfaketime — so the golden is independent of the host.
* Case matrix (~400 cases): retain {concise, verbose, verbatim, custom(+empty)} x causal x optional-dims x
  {no labels, classification labels, map labels, labels-only} x {no language, "German"} x mission {none, ASCII,
  braces `{x} {{y}}`, unicode, trailing whitespace} x event date {None, naive, tz-aware, microseconds} x metadata x
  agent name x context x neighbours; consolidation {0/1/n observations, sources, newer flag, closest + stated-after,
  capacity 0 / partial, tz UTC/Asia/Shanghai/fixed offset}; reflect F.TOOLS all 2x2 tool combos x budget
  {None, low, MID, high, junk} x document x answer_ready x directives {0,1,3, nameless} x disposition {absent,
  all-3, mixed, partial} x context x mission; delta with/without truncation (needs real tokenizer).
* Go test: for each case decode args, call the Go builder, `bytes.Equal`; on mismatch print first differing
  byte offset, 80 bytes of context, rune/line/column, and a unified diff. Plus a test that every
  `manifest.lock.json` entry's sha256 equals the embedded file (guards editors, git hooks, CRLF).
* Differential fuzz (level 4 of the ladder): a Python JSON-lines render server (`render_server.py`, stdin/stdout)
  driven by Go `testing.F` / rapid over the free-text slots (mission, instructions, chunk, query, directive
  content, labels descriptions, fact texts, block texts): random Unicode incl. braces, `\r`, U+2028, U+00A0,
  `\x1c`, emoji, combining marks. Python exceptions (`KeyError`/`ValueError` from format) must map to the same
  Go error class. Lone surrogates cannot cross JSON — exclude them (record in deviations).

### 5.3 Equivalence gates for this area
1. `go test ./internal/prompts/...`: 100% of goldens byte-equal; manifest sha check green; completeness check green.
2. Fuzz 1h per builder, 0 diffs.
3. Record/replay (level 5): every Go request hits a recorded key — prompts are the bulk of the key, so this is the
   end-to-end proof; a miss prints the message diff against the nearest key of the same scope.
4. System tests: the 11 anchors + the asserted substrings above (section 4) — 495 tests green.
5. MockLLM-backed tests: mock facts/observations equal (depends on R.USER and C.FACTS bytes).

## 6. Pitfalls (each verified in code unless marked)

1. **Source ≠ value.** `\`-newline continuations (`_DEDUP_PROMPT`, consolidator.py:204-224), `\\n`/`\\\\` in
   triple-quoted strings (STRUCTURED_* prompts), implicit concatenation, import-time f-strings and `.replace`.
   Always extract by evaluation.
2. **`str.format` asymmetry (verified by running prompt_utils):** escaped text inserted as a *value* keeps doubled
   braces (`escape_for_prompt("{x}")` → `{{x}}` stays `{{x}}` in F.FINAL_SYS role line and in R.CUSTOM
   instructions), while text concatenated *into* the template is unescaped by the later `.format` (consolidation
   mission). `escape_for_prompt` leaves an existing `{{` alone, so a mission containing `{{y}}` reaches the
   consolidation prompt as `{y}`, and `{{{c}}}` raises `KeyError: 'c'` (consolidation fails for that bank). An
   output-language value containing `{` breaks `C.SYS` `.format()` the same way. Go `pyfmt.Format` must
   reproduce outputs and raise the same error class (or the deviation must be recorded).
3. `escape_for_prompt` uses look-behind/look-ahead (`(?<!\{)\{(?!\{)`, prompt_utils.py:5-6): RE2 has no
   look-around → scanner.
4. **JSON encodings differ per site**: Python default separators `", "`/`": "` with `ensure_ascii=False`
   (observations, history blocks, re-ask replies), `indent=1` (tool declarations), `indent=2` (schemas),
   `ensure_ascii=True` default in the Anthropic soft-schema dump, Pydantic `model_dump_json()` (compact `,`/`:`,
   raw UTF-8) for the structured document. Go `encoding/json` differs in: key order of maps, HTML escaping of
   `<>&`, **always escaping U+2028/U+2029**, float formatting (`1.0` vs `1`, `1e-05` vs `1e-5`), `NaN`. Use the
   shared ordered encoder (08 `internal/llm/jsonschema`) with Python modes; never `map[string]any` for prompt
   JSON.
5. `default=str` in dumps: Python `str(datetime)` = `2026-01-02 03:04:05.123456+00:00` (space, µs only when
   non-zero), `str(UUID)` lower-case hyphenated.
6. **Key order of caller data**: reflect structured output dumps the caller's schema with `indent=2` and lists
   fields in `properties` order (agent.py:365-374) → Go must decode the request preserving object key order.
7. Python `repr()` of block text (delta_ops.py:487): quote selection (`'` unless the string contains `'` and not
   `"`), `\n \r \t \\` escapes, `\xNN` for other C0/C1 and DEL, non-printable Unicode → `\uXXXX`/`\UXXXXXXXX`,
   printable non-ASCII kept.
8. Code-point slicing `[:600]`, `[:80]`, `[:200]` and `len()` → slice `[]rune`, not bytes.
9. Whitespace semantics: Python `str.strip()`/`isspace` include `\x1c-\x1f` and `\x85`; Go `strings.TrimSpace`
   does not include `\x1c-\x1f`. `.split()`, `.splitlines()` likewise. Use `pyfmt.Strip`.
10. Dates: `strftime('%A, %B %d, %Y')` (C-locale English names, zero-padded day), `isoformat()` (µs only when
    non-zero, `+00:00`), `isoformat(timespec="minutes")`, `%z` → `+0800`, `str(tz)` → IANA key for `ZoneInfo`,
    `UTC` for `timezone.utc`, `UTC+08:00` for a fixed `timezone` (prompts.py:46-49 branch).
11. **Clock in prompts**: `_current_datetime` (prompts.py:45) is in F.TOOLS and F.FINAL_SYS; minute precision →
    inject the clock; replay must freeze it.
12. `str.title()` on level headers (prompts.py:448) — constant inputs, precompute.
13. Token-count–dependent bytes: `split_context_history`, `build_final_prompt` budget walk,
    `_fit_structured_delta_prompt_parts`, `_cut_entry_to_budget`, document-budget hint use `count_prompt_tokens`
    / `truncate_to_tokens` (toktok, `o200k_base` default, token_encoding.py:31-38). Bytes only diverge when a
    budget triggers, so goldens must include triggering cases with the real tokenizer.
14. Failure-path text quotes library messages: Pydantic `exc.errors()` `loc`/`msg` (consolidation re-ask),
    `str(ValidationError)` / `json.JSONDecodeError` message (`Expecting value: line 1 column 1 (char 0)`) in the
    delta correction. Port the message shapes for the error types the validators can raise; record any gap.
15. Files on disk: no trailing newline, trailing spaces exist in no extracted constant checked so far
    (C.SYS: 0 lines with trailing whitespace) but must be protected anyway: `.gitattributes` `prompts/** -text`
    (no EOL conversion), exclusion from `end-of-file-fixer`/`trailing-whitespace` hooks, and the sha gate.
16. Non-ASCII everywhere (`═` U+2550 rules, ✅/❌, `→`, `—`, `«»`, `•`): byte sizes ≈ 1.3-2x char counts; never
    NFC-normalize.
17. Conditional blank lines: F.TOOLS keeps `""` list entries as blank lines; `default_language_section` returns
    `rule + "\n\n"` or `""`; user reminders use `.rstrip()` (fact_extraction.py:2007). Off-by-one blank lines are
    the most likely Go bug; the matrix covers every flag.
18. `_sanitize_text` (fact_extraction.py:138-140; regex llm_wrapper.py:245) strips control chars and lone
    surrogates from chunk/context before they enter R.USER.
19. Tool-call ids `call_{name}_{uuid4().hex[:12]}` (tools_via_schema.py:192) are random but do not reach the
    wire text: `as_text_messages` renders calls as `{"call": {...}}` and results as ``Result of `name` `` (verified
    in tools_via_schema.py:340-365).

## 7. Go package design, LOC, gates

| package | responsibility | Python sources | est. Go LOC |
|---|---|---|---|
| `prompts/` (data, repo root) | ~45 evaluated `.txt` fragments + `reflect/tools/*.json` + `manifest.yaml` + `manifest.lock.json`; `//go:embed` | all of section 2 | 0 (≈106 KB data) |
| `internal/prompts` | embed loader, sha self-check, ids as typed constants | — | 150 |
| `internal/pyfmt` (shared, see 05/10) | add: `Format` (named-field `str.format` incl. `{{}}` and error kinds), `EscapeForPrompt`, `Repr`, `Title`, `Strip/IsSpace`, rune slicing, `strftime` subset, `isoformat` variants | prompt_utils.py | +350 |
| `internal/prompts/retain` | system prompt assembly (mode/causal/optional/labels/language), labels section + map fields, user message, mission preamble, neighbour/attachment sections, shape-repair and envelope messages | fact_extraction.py:1060-2127 | 550 |
| `internal/prompts/consolidation` | system prompt, user input, fact lines, observation JSON lines, capacity notes, `_prompt_time`, dedup prompt, schema re-ask text | consolidation/prompts.py, consolidator.py:204-224, 1620-1648, 3816-3860, 3940-4060 | 350 |
| `internal/prompts/reflect` | F.TOOLS, agent user, directives section/reminder, disposition lines, final system/user, done request, claims/reduce, `split_context_history`, round query, structured output, trim prompts, loop feedback strings, MM refresh context | reflect/prompts.py:31-1214, agent.py (prompt parts), think_utils.py:15-50 | 900 |
| `internal/prompts/reflect/tools` | base tool defs (embedded JSON), markdown/language/directive/answer_ready surgery, ordered | tools_schema.py | 300 |
| `internal/prompts/delta` | delta/retraction user prompts, token fitter, correction prompts | reflect/prompts.py:1419-1827, delta_ops.py:418-498 | 350 |
| `internal/llm/toolschema` (08) | declarations, `turn_request`, `as_text_messages` | tools_via_schema.py | (in 08) |
| tests | golden runner, manifest gate, fuzz harness client | — | 500 |
| `tools/prompts/*.py` | extract.py, render_goldens.py, render_server.py | — | 700 Python |

Total ≈ 3.0k Go LOC + 0.5k test LOC + 0.7k Python tooling + ~106 KB prompt data.

Ordering inside the phases: `internal/pyfmt` + ordered JSON encoder in phase 0 (needed by the harness), retain +
consolidation prompt packages in phase 2 (gate: retain/consolidation goldens + replay hits), reflect + delta in
phase 5. The prompt goldens are cheap (no DB, no LLM) and should be the first gate inside each phase.

## 8. Open questions
* Pydantic `model_dump_json()` for `StructuredDocument` (delta prompts): field order and float/None rendering need
  a golden of their own (owner: structured-doc port).
* Whether to keep `retain_extraction_mode=verbose/verbatim/custom` at all for the family bank (production uses
  defaults; config is per bank) — they cost only templates, recommend keeping.
* MCP tool descriptions/instructions belong to the MCP reader; they are not LLM prompts of the server but must be
  copied verbatim the same way (same manifest mechanism recommended).

