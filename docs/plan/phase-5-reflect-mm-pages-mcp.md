# Фаза 5 — Reflect, mental models, pages, directives, шаблоны банка, MCP (Hindsight 1.3.0 → Go)

Статус: план планировщика, 2026-12-03. Вход: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12),
inputs/research-digest.md, заметки `docs/research/01–17`. Ссылки вида `06 §6.2` означают `docs/research/06-consolidation-reflect.md`,
раздел 6.2; `17 F6` — факт F6 из `docs/research/17-prod-facts.md`.

## 1. Цель и граница фазы

Цель: Go-сервер исполняет всё, что в Python 1.3.0 стоит поверх retain/recall/консолидации: агент reflect, mental
models с конвейером обновления (refresh), pages, directives, импорт/экспорт шаблонов банка и MCP-сервер, так что
(а) каждый запрос к LLM, который Go отправляет на этих путях, побайтно (после JCS и UUID-меток, 14 §7.3) равен запросу
Python на том же состоянии БД; (б) канонические дампы таблиц `mental_models`, `mental_model_history`,
`knowledge_pages`, `directives`, `async_operations` после каждого шага сценария равны; (в) черный ящик upstream —
system-tests, SDK-тесты и MCP e2e — зелёный в той же мере, что и на Python.

Reflect — единственная часть фазы на прод-пути Hermes 1.2.4 (`areflect`, budget `mid`; 06 §9; 15 §6), но в проде он
не вызывался ни разу (17 F6). Mental models, pages, directives, шаблоны и MCP на прод-пути не стоят (06 §9; 02 §9;
17 F2: MCP включён, но плагин им не пользуется). Поэтому фаза разбита на три вехи, и только 5A предлагается делать до
тени фазы 6 (Приложение A, A1):

| Веха | Содержимое | Зачем отдельно |
|---|---|---|
| 5A | протокол tools-via-schema, промпты reflect, презентер, инструменты reflect, агентный цикл, `reflect_async`, `POST /reflect` | прод-путь Hermes (D10) |
| 5B | structured doc, delta ops, ретракции, mental models (CRUD, refresh, staleness, dry-run), pages, directives, шаблоны банка | system-tests 30–39, 43, 54, 56, 116_page, 117 |
| 5C | MCP (39 инструментов, multi/single), реранкер для system-tests, прогоны system-tests/SDK/MCP e2e | ворота фазы |

### 1.1 Входит

| Блок | Что именно | Заметки |
|---|---|---|
| Протокол инструментов | `call_with_tools` (лестница: 2 коррекции × 2 попытки, ресэмпл при `OutputTooLong`, текст без вызова при `JSONDecodeError`), `tools_via_schema`: `_closed`, `response_schema` (NAMED / `next_call` c `anyOf`), `turn_request`, `as_text_messages` (блок `## Functions` через `json.dumps(indent=1, ensure_ascii=False)`, `Result of \`name\``, склейка user-ходов), `calls_from_reply`, `reply_violation`, `SchemaFormat` | 08 §2.5, §2.6; 09 §2.3 |
| Промпты reflect | F.TOOLS, F.AGENT_USER, F.DIRECTIVES, F.DONE_REQ, F.FINAL_SYS/USER, F.CLAIMS_SYS/USER, F.REDUCE_USER, F.MM_CONTEXT, F.STRUCT_OUT_SYS/USER, F.TRIM (текст/документ + re-ask), F.LOOP-строки, F.TOOLDEFS с «хирургией» схем (markdown, язык, directives, `answer_ready`), `_with_cited_handles` | 09 §2.3, §6; 06 §6.2, §8.1 |
| Промпты delta | M.DELTA_SYS/USER, M.RETRACT_SYS/USER, подгонка под токены `_fit_structured_delta_prompt_parts`, M.CORRECTION, M.UNREACHABLE (`repr()` строки) | 09 §2.4 |
| Агент reflect | цикл `_run_reflect_agent_inner` (принудительные шаги `search_mental_models?` → `search_observations?` → `recall?`, `tool_choice`, лимит итераций 5/10/20 с последней итерацией под `done`, компакция контекста, потолок аргументов, параллельные инструменты с выдачей в порядке вызовов, `answer_ready`/`answer_found`, `_SEARCH_FIRST_ERROR`, выдуманные инструменты, уникальные id вызовов, освобождение принуждения свежими MM), `_finish`/`done` (enum алиасов, re-ask пустого ответа и формы документа), принудительный синтез (один вызов или map/reduce), переписывание под длину, `drop_unseen_ids`, структурный вывод (динамическая pydantic-схема из схемы вызывающего), стена 300 с | 06 §6.1–6.2; 11 §2.9; 09 §2.3 |
| Инструменты reflect | `search_observations` (со счётчиком свежести), `recall`, `search_mental_models`, `read_mental_models`, `expand`; `_prune_nulls`, `_drop_unread_fields`; презентер (алиасы `f/o/p/c`, `already_shown`, `compact_timestamp`, `resolve`/`resolve_text`) | 06 §6.4; 11 §2.9 п.9 |
| `reflect_async` | санитизация, `ensure_bank_profile` (автосоздание банка), разрешение опций (`None`-only), включение инструментов, загрузка directives, `has_mental_models`, сборка `based_on` и гидратация доказательств, отображение ошибок в HTTP (400/500/504) | 11 §2.9; 01 §4.5 |
| Structured doc | `StructuredDocument` v2, `slugify_heading`, `make_block_id` (sha1), `split_markdown` (`str.splitlines`, ATX, ограды), `render_*`, `promote_embedded_headings`, `document_from_sections`, `canonical_document`, `structured_document_from_stored`, `model_dump_json` | 06 §7.1 |
| Delta ops и ретракции | 8 операций, `parse_delta_operation_list`, `request_delta_operations` (re-ask, ресенд), `apply_operations`, `partition_retracted`, `prune_based_on`, `drop_inline_citations` (сканеры вместо lookaround) | 06 §7.2–7.4 |
| Mental models | list/get/history/create (pinned insert, эмбеддинг `"{name} {content}"`)/update (динамический SET, повторный эмбеддинг под `FOR UPDATE`)/clear/delete, обрезка истории, staleness (одиночная и пакетная), пауза | 12 §2.1–2.2, §2.7–2.10 |
| Refresh | `_execute_mental_model_refresh` (снимок времени БД, full/delta с причинами отката, ретракции, watermark, siblings, delta-ветка, выбор одного из 5 исходов), `refresh_mental_model` (до 3 редрафтов, запись, отказ и пауза), `dry_run_refresh_mental_model` (`difflib.unified_diff`), `submit_async_refresh_mental_model` (дедуп, `serialization_key`, апгрейд в full, снятие парковки), обработчик задачи воркера `_handle_refresh_mental_model` (отсрочка `_defer_refresh_within_min_interval` по `_resolve_min_refresh_interval`, отображение ошибок и пауза, `MentalModelRefreshError.retryable`, ветка refresh в `on_task_wall_timeout`), событие `mental_model.refreshed` | 12 §2.3–2.6, §6.4; 10 §2.20, §5.4–5.6; 07 §3; 16 §5 (`mental_model_refresh.py`, `operation_metadata.py`) |
| Цепочка «консолидация → refresh MM» | `_trigger_mental_model_refreshes` (consolidator.py:2608–2715): SQL кандидатов с `_MM_SCOPE_REACHES_UNTAGGED` / `tags && consolidated_tags` (тот же текст, без `ORDER BY` — порядок кучи), `compute_mental_model_is_stale` на кандидата, submit `skip_if_in_flight` + `automatic`, пропуск на паузе, проглатывание исключений по модели; интерфейс staleness для cron-обнаружения фазы 4 | 06 §2 п.9; phase-4 §1.2, P4.13; код (заметки не описывают) |
| Prompt preview reflect | `POST …/prompts/preview` с `operation=reflect` (профиль банка, активные directives `list_directives(active_only=True, isolation_mode=True)`), закрытие DV-14 фазы 1 | 11 §2.6; 09 §1; phase-1 P1.31, DV-14 |
| Pages | дерево (папки `kf-`, страницы `mm-`/`kp-`), `_merge_trigger`, блокировка банка, проверка цикла, `search_pages` (RRF k=60, норма 61; BM25-ветка при `enable_text_search`), экспорт (`page_markdown`), 8 устаревших маршрутов-алиасов | 12 §3; 16 §5; 01 §4.5 |
| Directives | CRUD, теговые правила, порядок `priority DESC, created_at DESC, id DESC` | 12 §5; 06 §8.1 |
| Шаблоны банка | манифест v1, `validate_bank_template` (тексты ошибок — API), `POST /import` (с `dry_run`), `GET /export`, применение `HINDSIGHT_API_DEFAULT_BANK_TEMPLATE` при создании банка | 06 §8.3; 01 §4.6; 11 §2.8 |
| MCP | `/mcp/` (multi, 39 инструментов) и `/mcp/{bank}/` (single, 36), streamable HTTP, stateful по умолчанию и `MCP_STATELESS`, legacy-токен и API-key auth, GET-проба, исправление `Accept`, алиасы банков, 7 переименованных инструментов, `MCP_ENABLED_TOOLS`, `mcp_enabled_tools` банка, `MCP_INSTRUCTIONS`, инструкции банка на `initialize`, лаксное приведение аргументов, два кодировщика результата, аудит | 02 §1–§9 |
| Реранкер для system-tests | Cohere-совместимый `/rerank` (`siliconflow`, `cohere`), цепочка failover → `rrf` | 05 §5.4; 13 §1.2; phase-3 §1.2 (A7) |
| Ворота | system-tests (элементы `in_scope` из `scope.yaml`, P5.31), SDK-тесты py/ts/go/rust (live-часть), `test_mcp_e2e.py`, replay-сценарии фазы | 13 §1–§3 |

### 1.2 Не входит

- Decision model / System One (`typesafe`, `hindsight`, `cloudflare`): оркестрированный reflect (06 §6.3), delta gate
  (12 §2.5), `_prune_reflect_evidence`. Остаётся интерфейс `internal/decision` с нулевой реализацией: все потребители
  идут по ветке «модели нет» (06 §8.2). В проде провайдер `none` (17 F2).
- Knowledge banks: 10 KB-инструментов MCP скрыты (как `ENABLE_KB=false`), `/mcp/kb/{bank}/` не обслуживается,
  `kb_images` = 0, `include_documents` reflect всегда `False` (02 §3; 11 §2.9 п.9; D9).
- MCP-расширение (`MCP_EXTENSION`), `OperationValidator.filter_mcp_tools`, предавторизация шаблонов валидатором
  (02 §5 п.4; 11 §2.8). Точки вызова остаются интерфейсами-заглушками.
- `reflect/observations.py` (мёртвый код, 06 §6.4), `DELTA_SYSTEM_PROMPT`, путь think (`search/think_utils.py`,
  кроме `build_disposition_description`) (09 §2.3).
- Индекс страниц вне Postgres (`_index_page`, `reconcile_page_index` и т.д. — no-op на PG), vchord `search_vector`
  (12 §1, §2.7).
- Консолидация, очередь, планировщик, `refresh_cron`, вебхук-доставка — фаза 4. Фаза 4 явно отдаёт фазе 5 исполнение
  `refresh_mental_model`, `mental_model.refreshed` и `_trigger_mental_model_refreshes` (phase-4 §1.2, DV4-13), поэтому
  они в области этой фазы: P5.19 (обработчик задачи) и P5.19b (цепочка), подключаемые к точкам расширения фазы 4.
- Transfer, admin backup/restore/reembed, attachments (D9; 12 §7–§8).
- Observation tree (`GET …/observations/tree`, 06 §4.4) — по умолчанию фаза 4; если она его не сделала, задача
  P5.34 здесь (system-test 102, 2 теста).

## 2. Предусловия

Из фазы 0 (phase-0-harness.md):
1. `hsrun`/`hsreplay`/`hsdump`, профили `exact`/`exact-mock`, UUID-метки в ключах и ответах (14 §7.3), ожидание
   «тишины» (нет запросов в прокси 300 мс и нет активных `async_operations`) — нужно перед каждым reflect, потому что
   счётчик `pending_consolidation` попадает в результат `search_observations` (06 §6.1 п.8).
2. Промпты в `prompts/` (манифест + sha256-lock), включая `prompts/reflect/tools/*.json` (дампы `get_reflect_tools`
   по всем комбинациям флагов) и MCP-тексты (`_EDIT_DOC`, `_INVALIDATE_DOC`) (P0.10).
3. Golden-рендеры промптов `testdata/prompts/golden/**` с закреплёнными часами, включая F.* и M.* (P0.11; 09 §5.2).
4. Golden-схемы `testdata/schemas/**`: `done` с алиасами, delta/retraction ops, MCP `tools/list` multi/single с
   `ENABLE_KB=false` на прод-версиях fastmcp 4.2.6 / mcp 2.3.0 → `testdata/mcp/kb-off/**` (P0.12; 17 F1).
5. Python-оракул `pyoracle` (P0.13) и копия system-tests `harness/systest/` с шимом запуска и логгером тел запросов
   стаба; базовая линия `baselines/python-1.3.0/systest.json` (501 элемент) и `systest-requests.jsonl.zst` (P0.18).
6. Сценарий S20 (reflect ×2, budget `mid`) записан на реальной модели (P0.14, P0.19).

Из фазы 1: `internal/pyfmt` (`Format`, `EscapeForPrompt`, `Repr`, `SplitLines`, `Strip`, срезы по code point,
`isoformat`, `strftime`), `internal/pyjson` (режимы `indent=1/2/None`, `ensure_ascii` True/False, `default=str`,
pydantic `to_json`/`model_dump_json`), `internal/pyre`, `internal/pyiso` (`fromisoformat` 3.12), `internal/tokenizer`,
`internal/ids`; из фазы 0: `internal/clock`; HTTP-каркас (роутер, биндер с golden-422, `apiresp`); `internal/banks` (ленивое
создание с хуком шаблона по умолчанию), `internal/configresolver`, `internal/tags`, `internal/operations`,
`internal/stats` (включая `reflect_freshness`), `/tags?source=mental_models`; постановка refresh при удалении
цитированных фактов (`_submit_refreshes_for_retracted_grounding`, phase-1 §4.5); инструменты `httpdiff`, `specdiff`.

Из фазы 2: `internal/llm` (обёртка, ошибки, re-ask, семафор), `internal/llm/openaicompat` (soft/strict
`json_schema`), `internal/llm/jsonschema` (golden-схемы, strict-преобразование), `internal/llm/jsonparse`,
`internal/llm/mock` (включая `call_with_tools` MockLLM), `internal/embeddings` (`input_type="query"`),
`internal/llmtrace`, `internal/difflib` (`SequenceMatcher`), минимальный воркер.

Из фазы 3: `recall.Recall(ctx, Request, Options)` с опциями reflect (`_connection_budget=1`, `_quiet`, fact types,
`include_entities`, `include_chunks`, `include_source_facts`, `created_after/before`) (phase-3 §1.1), `internal/tags`
fuzzy-резолюция.
Долг фазы 3 (ответ на Q4, P3-D15): payload `trace=true` (`SearchTracer.finalize()`/`SearchTrace`, детали фаз) не
перенесён — `internal/recall/trace` пишет только тайминги фаз и строки лога. Порт payload'а, снятие ключа `trace`
из `harness/recall/volatile.yaml` и закрытие P3-D15 — в этой фазе (проверка P3.20: `recall-compare --filter trace=true`).

Из фазы 4: очередь и воркер со всеми типами задач (диспетчер знает тип `refresh_mental_model` и вызывает
интерфейс-заглушку, DV4-13), `on_task_wall_timeout` с точкой регистрации обратного вызова по типу задачи,
планировщик (`mental_models_with_cron`, staleness через интерфейс), точка вызова цепочки «консолидация → MM» в
консолидации (без MM — 0), доставка вебхуков любого типа события через outbox, инварианты очереди I1–I9. Реализации
за этими интерфейсами — задачи P5.19 и P5.19b, не предусловия.

Проверяется задачей P5.0. Если чего-то нет, задача фазы 5, которая от этого зависит, остаётся открытой; фаза 5 не
дописывает чужие пакеты молча (кроме явно перечисленных «если не сделано в фазе N» задач P5.30 и P5.34).

## 3. Пакеты Go и оценка строк

Production Go без тестов. Общие пакеты фаз 0–2 (`pyfmt`, `pyjson`, `pyre`, `pyiso`, `tokenizer`, `clock`, `llm/*`)
не учтены, кроме перечисленных дополнений. Коэффициент заметок: Go ≈ 1.3–1.5 × строк кода Python минус тексты
промптов (06 §10).

| Пакет | Ответственность | Python-источники | Go LOC | Основание |
|---|---|---|---|---|
| `internal/llm/toolschema` | `tools_via_schema` + лестница `CallWithTools` в обёртке | providers/tools_via_schema.py (418), llm_wrapper.py:1599–1742 | 600 | 08 §2.5, §2.6, §16 (450) + лестница ≈150 |
| `internal/llm/jsonschema` (доп.) | динамическая схема `StructuredResponse` из схемы вызывающего (вложенные модели, `list[T]`, `Optional` с `None`, заголовки pydantic) | reflect/agent.py:313–355 | 250 | оценка по коду; D4 исключение (Приложение A, A3) |
| `internal/prompts/reflect` | F.TOOLS, agent user, directives section/reminder, disposition, final system/user, done request, claims/reduce, `split_context_history`, structured output, trim, строки цикла, MM refresh context | reflect/prompts.py:31–1214, agent.py (части промптов), think_utils.py:15–50 | 900 | 09 §7 |
| `internal/prompts/reflect/tools` | встроенные JSON-определения инструментов, хирургия markdown/язык/directives/`answer_ready`, `_with_cited_handles` | reflect/tools_schema.py | 300 | 09 §7 |
| `internal/prompts/delta` | delta/retraction user-промпты, подгонка под токены, correction-промпты | reflect/prompts.py:1419–1827, delta_ops.py:418–498 | 350 | 09 §7 |
| `internal/doc` | structured doc, split/render, delta ops parse/validate/apply, ретракции (сканеры) | reflect/structured_doc.py (264 код), delta_ops.py (505), retractions.py (111) | 1 300 | 06 §10 |
| `internal/reflect` | `Reflect` (оркестрация, опции, закрытия инструментов, directives, `based_on`), агентный цикл, `_finish`, принудительный синтез, переписывание под длину, структурный вывод, ошибки | memory_engine.py:16232–17008, reflect/agent.py (1851 код), reflect/models.py (133) | 3 600 | 06 §10 (11 §3 «800» — подмножество этой же строки) |
| `internal/reflect/present` | алиасы, `present/resolve/resolve_text/drop_unseen_ids`, `compact_timestamp`, `_prune_nulls`, `_drop_unread_fields` | reflect/presentation.py (131), tools.py:85–128 | 350 | 06 §10 |
| `internal/reflect/tools` | тела инструментов поверх recall/MM/expand; JSON-результаты через `pyjson` | reflect/tools.py (520), tools_schema.py (353, без определений) | 1 000 | 06 §10 |
| `internal/decision` | интерфейс + нулевая реализация | decision_model.py | 80 | 06 §8.2, §10 |
| `internal/mentalmodels` | CRUD, маппинг строк и уровни detail, история и обрезка, clear/delete, текст эмбеддинга, pinned insert | ME 17806–18084, 18310–18498, 20108–20783, 22122–22195 | 1 400 | 12 §10 |
| `internal/mentalmodels/refresh` | конвейер §2.3, watermark, siblings, delta-ветка, выбор исхода, редрафты, отказ и пауза, dry-run, submit | ME 18500–20106, 20560–20622, 25019–25270 + хелперы 2117–2477 | 2 400 | 12 §10 (2 200) + submit-доля 12 §10 (≈200) |
| `internal/mentalmodels/refresh` (обработчик задачи) | `_handle_refresh_mental_model`, min-interval отсрочка, отображение ошибок, обратный вызов стены | ME 4939–5199, 5499–5550 | 250 | 10 §2.20, §5.4–5.6 |
| `internal/mentalmodels/autorefresh` | `_trigger_mental_model_refreshes` + интерфейс staleness для cron | consolidator.py:2605–2715 | 200 | оценка по коду (≈110 строк Python) |
| `internal/prompts/preview` (доля reflect) | ветка `operation=reflect` | prompt_preview.py (reflect), ME 13907–13968 | 120 | 11 §2.6 |
| `internal/mentalmodels/staleness` | is_stale (одиночная/пакетная) | ME 21866–22120 | 200 | 12 §10 (300) минус часть фазы 1 |
| `internal/mentalmodels/refreshtypes` | перечисления и модели refresh, порядок полей `model_dump(mode="json")` | mental_model_refresh.py (379) | 200 | 16 §5 |
| `internal/difflib` (доп.) | `unified_diff(lineterm="")` для dry-run | CPython difflib | 120 | 12 §1 (20013–20106) |
| `internal/pages` (+`markdown`) | дерево, триггер, блокировка, цикл, RRF-поиск, экспорт, рендер markdown | ME 20785–21864, page_markdown.py (192) | 1 430 | 12 §10 (1 300) + 16 §5 (130) |
| `internal/directives` | CRUD и теговые правила | ME 22385–22780 | 350 | 12 §10 |
| `internal/banktemplate` | модели манифеста, валидация, apply/export, шаблон по умолчанию | bank_templates.py (684 код) | 900 | 06 §8.3, §10 |
| `internal/httpapi/handlers` (доля фазы 5) | reflect (1), mental models (9), pages (8 + 8 алиасов), directives (5), import/export (2) | api/http.py:5793–7392, 8393–8571 | 1 200 | 01 §7 (4 500 на 102 обработчика ≈ 44 на обработчик) |
| `internal/mcp/{server,catalog,args,tools}` | HTTP-обёртка + go-sdk, golden-каталог, лаксные аргументы, 39 обработчиков, два кодировщика | mcp_tools.py (≈4 800 без KB), api/mcp.py (714) | 2 750 | 02 §10 (3 050 минус `pyjson` фазы 1) |
| `internal/rerank/cohere` (+ failover) | Cohere-совместимый `/rerank`, `MultiCrossEncoder` → `rrf` | cross_encoder.py:767–857, 1031–1070, 2171 | 400 | 05 §5.4 (оценка по коду) |
| **Итого production** | | | **≈ 20 800** | |
| `internal/observationtree` (условно, P5.34) | TF-IDF-кластеризация для `/observations/tree` | observation_tree.py (444 код) | 650 | 06 §10 |
| Тесты Go | голдены, фазз-драйверы, rapid, интеграционные с PG, перенесённые MCP-тесты, таблица исходов refresh | | ≈ 8 800 | 02 §10 (3 500), 11 §3 (доля 2 500), остальное — пропорционально |
| Python-инструменты | регистрации оракула, сценарные рулбуки стаба, генераторы голденов | `tools/pyoracle/*`, `harness/scripted/*` | ≈ 800 | |

### 3.1 Переоценка трудозатрат

Исходный документ: фаза 5 = 0.5–1 неделя. Заметки опровергают это трижды:

1. 06 §0 и §12 R8: «Phase 5 reflect/MM/pages/MCP: 0.5–1 week → ~9k Go LOC on the prod path alone; 3–4 weeks
   realistic». Но 06 §10 считает в «≈11–13k» и консолидацию (≈4 300 строк, это фаза 4), а MCP, HTTP-обработчики,
   промпты, шаблоны и pages из 12 — нет.
2. Сумма по пакетам выше — ≈20.8k строк production плюс ≈8.8k тестов, то есть больше фазы 2 по production-коду
   (phase-2-retain.md §3: 21.1k включая провайдеры). Для сравнения, исходная оценка всего порта — 70–100k.
3. Ворота «495 system-tests» недостижимы по определению: ≈117 функций вне области порта (13 §1.4, файловая
   разметка; точное множество элементов фиксирует `scope.yaml`, см. §5 G5.6), а остальные проверяют и фазы 1–4 —
   их падения всплывут здесь и потребуют чинить чужой код.

Сумма задач раздела 4: **≈ 61 агент-день последовательно** (40 задач по 0.5–3 дня; без условных P5.30 и P5.34 ≈ 58).
Треки независимы в большой мере: 5A (протокол, промпты, презентер, агент), 5B (doc, MM, pages, directives, шаблоны)
и 5C-MCP сходятся только в задачах ворот (MCP-обработчики пишутся против интерфейса движка с фейками и ждут
реальные MM/pages только в P5.29). Сценарии 5A используют MM и directives, созданные через Go, поэтому 5A включает
P5.7, P5.16 и P5.17. Критический путь P5.0 → P5.2 → P5.4 → P5.17 → P5.11 → P5.12 → P5.13 → P5.14 →
P5.18 → P5.19 → P5.20 → P5.22/P5.29 → P5.31 → P5.32 → P5.35 ≈ **27 агент-дней** (ветка P5.1 → P5.3 → P5.10 приходит к P5.11 с запасом ≈0.5 дня, P5.8 — параллельно P5.10–P5.11);
при трёх параллельных сессиях с учётом очереди задач ≈ 29–31 день, то есть **≈ 6–6.5 календарных недель**
(агент-день ≈ календарный день одной сессии). Одна сессия — ≈ 12 недель. Исходные 0.5–1 неделя занижены в 6–12 раз;
«3–4 недели» из 06 занижены примерно в 1.6 раза, потому что не считают MCP, HTTP, шаблоны и прогон system-tests.

Веха 5A (прод-путь reflect) отдельно: P5.0–P5.4 (без P5.0b), P5.7, P5.8, P5.10–P5.15, P5.15m, P5.16, P5.17 ≈ 22 агент-дня, критический
путь ≈ 14.5 (P5.0 → P5.2 → P5.4 → P5.17 → P5.11 → P5.12 → P5.13 → P5.14 → P5.15) — ≈ 3 календарные недели при двух
сессиях.

## 4. Задачи

### 4.0 Общие соглашения

- Формат: `P5.k — название` [зависимости] [CLOUD-OK | MAC-ONLY, агент-дни]; затем вход (заметка §), выход,
  проверка (команда + критерий). Одна задача = одна автономная сессия; задача закрыта только с зелёной проверкой.
- Оракул: `go test -tags oracle ./<pkg> -run TestOracle -oracle.n=<N>` — Go-реализация против Python-функции через
  `pyoracle` (P0.13), критерий «0 расхождений» (байты строк, биты float64, классы и тексты ошибок). Ошибки Python
  сравниваются как пара `(тип исключения, str(e))`, если в §6 не записано иное.
- Replay: `hsrun run --server {python|go} --profile exact --mode replay --scenario <id> --out runs/<server>/<id>` и
  `hsrun compare runs/python/<id> runs/go/<id>`; зелёный = `misses.jsonl` пуст, дифф дампов пуст, ответы равны по
  14 §8.4 (списки по score — порядок меток, допуск 1e-9; группы равных score — мультимножества). Маскируются
  только поля, перечисленные в списках `volatile`/`float_tol`/`excluded` политики дампа (P0.6, P0.21) и в §6 этой фазы (`tool_trace[].duration_ms`,
  `started_at_ms`, `llm_trace[]` тайминги, `reflect_response.duration_ms`). Строгий replay не допускает промахов
  «по отклонению»: тексты ошибок, которые Python вставляет в запросы (pydantic `loc: msg`, `json.JSONDecodeError`
  в M.CORRECTION `What failed: {error}`), обязаны совпадать для каждого класса, встречающегося хотя бы в одной кассете
  или логе стаба; `scripts/p5/correction-classes.sh` сканирует все кассеты `testdata/cassettes/**` и
  `systest-requests.jsonl.zst` на correction-промпты и падает, если класс не покрыт таблицей P5.5/P5.21.
- Профиль `prod` (обычная конкурентность) никогда не сравнивает ключи запросов: оба сервера ходят в
  детерминированный стаб как в живой апстрим (`hsreplay` в режиме pass-through/record, без строгих промахов),
  сравниваются инварианты, множество исходов операций и мультимножество сработавших шагов стаба
  (якорь шага + имя инструмента). Строгий replay — только для профилей `exact`/`exact-mock`.
- **Сценарный апстрим (новое в фазе 5).** Пути reflect и refresh, которые реальная модель не выбирает по заказу
  (компакция, map/reduce, выдуманный инструмент, пустой `done`, невалидные delta ops), записываются против
  детерминированного стаба: `harness/scripted/` запускает `stub_server` из system-tests отдельно с рулбуком на
  сценарий (правила по якорям `steps.py` и подстрокам, 13 §1.3); `hsreplay record --upstream http://127.0.0.1:<stub>`
  пишет кассету с Python, Go проигрывает её в строгом режиме. Ключи не нужны — CLOUD-OK. Кассеты с реальной моделью
  (MAC-ONLY или CLOUD-OK с ключом-секретом) остаются для «естественных» путей.
- Запрещено: `encoding/json` и `map[string]any` для байтов, уходящих в промпт или в MCP-текст (только `pyjson`);
  `regexp` для паттернов с lookaround (сканеры или `pyre`); `time.Now`/`uuid.New` вне `internal/clock|ids`
  (линтер фазы 1); несортированный обход map там, где порядок виден.

### 4.1 Трек 0 — вход в фазу

**P5.0 — Предполётная проверка и переснятие голденов фазы** [—] [CLOUD-OK, 0.5]
- Вход: §2; 17 F1 (fastmcp 4.2.6, pydantic 2.14.4 на проде).
- Выход: `scripts/p5/preflight.sh`; отчёт `runs/p5/preflight.json`.
- Проверка: `scripts/p5/preflight.sh` → код 0: ворота фаз 1–4 зелёные по их `gate-summary.json`;
  `$REF_PY -I tools/prompts/extract.py --check`, `render_goldens.py --check`, `tools/schemas/dump_schemas.py --check`
  зелёные; в `testdata/mcp/kb-off/` (P0.12) есть `tools/list` multi/single для fastmcp 4.2.6 и
  варианты с `MCP_INSTRUCTIONS`/`MCP_ENABLED_TOOLS`; число инструментов 39/36; в `prompts/reflect/tools/` есть все
  комбинации флагов из 09 §2.3 (F.TOOLDEFS); интерфейсы фазы 4 для refresh (диспетчер, обратный вызов стены,
  точка вызова в консолидации, staleness для cron) существуют. Недостающее — в отчёт и в P0.12-досъёмку, а не в обход.

**P5.0b — Поведение MCP на прод-фризе (fastmcp 4.2.6 / mcp 2.3.0)** [P5.0] [CLOUD-OK, 1]
- Вход: 02 §1–§8 (сняты на 3.4.11 / 1.30.0), `02-mcp-goldens/calls-edge-cases.sse.txt`; 17 F1; P0.12/C4.
- Выход: `tools/mcpcapture/edge_cases.py` — корпус краевых случаев 02 через настоящий `MCPMiddleware` на venv
  прод-фриза (неизвестный/переименованный/скрытый инструмент, ошибка валидации, ошибка инструмента, строковые
  аргументы с приведением, GET-проба, нет `Accept`, 401-тела, согласование версии протокола, SSE-кадры, инструкции
  банка на `initialize`) → `testdata/mcp/kb-off/edge-cases/*.wire`; дифф против `02-mcp-goldens` в
  `runs/p5/mcp-prodfreeze-diff.md`; прогон api-slim `tests/test_mcp_*.py` (47831d5) на том же venv →
  `runs/p5/mcp-unit-prodfreeze.xml`, список тестов, падающих на прод-фризе, — `testdata/mcp/unit-prodfreeze-fail.txt`.
- Проверка: скрипт дважды → побайтно те же файлы; каждое расхождение с 02 помечено «меняет P5.24/P5.25/P5.26» или
  «не влияет»; P5.24–P5.28 берут ожидания только из этих голденов и не переносят тесты из списка падающих.

**P5.1 — Сценарный апстрим и кассеты фазы** [P5.0] [CLOUD-OK, 1.75]
- Вход: 13 §1.3 (стаб, рулбук, якоря), 14 §7.3, 06 §11 п.2, 12 §11 п.1.
- Выход: `harness/scripted/run_stub.py` (стаб из `harness/systest` отдельно, порт/рулбук из аргументов),
  `harness/scripted/rulebooks/{R01..R21,M01..M16}.py`, сценарии `corpus/p5/*.yaml`, кассеты
  `testdata/cassettes/p5/<id>/` с Python. Сценарии reflect: R01 low/только наблюдения; R02 mid с MM, свежие MM
  освобождают принуждение (`_FRESH_PAGES_GUIDANCE`); R03 high, `expand`, `read_mental_models`; R04 два directive
  с разным priority → `directive_compliance`; R05 `answer_ready` с `answer_found=false` до recall; R06 `answer_ready`
  до поиска → `_SEARCH_FIRST_ERROR`; R07 выдуманный инструмент и повторяющиеся id; R08 нарушение формата → лестница
  re-ask; R09 компакция (малый `REFLECT_MAX_CONTEXT_TOKENS`) → синтез одним вызовом; R10 map/reduce; R11 нет `done` и
  пустой `done` → re-ask и синтез; R12 переписывание под длину; R13 структурный вывод с вложенными объектами и
  массивами; R14 упор в лимит итераций (low = 5); R15 ошибка LLM → повтор на месте, переполнение контекста → синтез;
  R16 отказ эмбеддинга запроса внутри инструмента → `ReflectToolExecutionError` (500); R17 теги/tag_groups/fuzzy, `fact_types` без наблюдений; R18 `llm_output_language`; R19 миссия с `{x}`/`{{y}}` и
  ненейтральная диспозиция; R20 reflect по несуществующему банку (автосоздание без шаблона по умолчанию; вариант с
`DEFAULT_BANK_TEMPLATE` — в M14, веха 5B); R21
  `pending_consolidation` > 0 (автоконсолидация выключена). MM/pages: M01 create → full → `content_written`; M02
  повтор → `content_unchanged` и `content_preserved_no_new_facts`; M03 новая память → delta → `content_written`;
  M04 все ops пропущены → `delta_ops_all_skipped`; M05 невалидные ops → correction, затем unreachable-correction
  (`repr`); M06 удалённый цитируемый факт → ретракция; M07 пустой кандидат → отказ, строка истории, пауза,
  автоматический submit → `{"paused": true}`; M08 `source_query_changed` и `no_baseline_content`; M09 dry-run c
  diff; M10 refresh с `response_schema`; M11 обрезка истории; M12 pages (папки, 409, цикл, перенос, поиск с BM25 и
  без, экспорт, удаление поддерева); M13 directives CRUD; M14 импорт шаблона (`dry_run`, применение, повтор),
  экспорт, шаблон по умолчанию (создание банка и reflect по несуществующему банку); M15 `refresh_after_consolidation`
  через консолидацию (несколько MM с разными тегами, одна на паузе, одна в полёте) + вебхук `mental_model.refreshed`;
  M16 автоматический refresh внутри `min_refresh_interval` → отсрочка с `next_retry_at` (интервал из триггера и из
  банка, строковое число), ошибка LLM → пауза, transient-ошибка → без паузы, стена refresh на стадии `.queued` → без
  паузы.
- Проверка: `hsrun repeat --runs 2 --server python --profile exact --mode replay --scenario 'p5/*'` — оба прогона
  дают одинаковые дампы и 0 промахов; `jq` по логу стаба: каждый рулбук сработал, ни одного `no_stub_rule`; для
  каждого R*/M* в логе Python есть ожидаемая ветка (по якорю шага и маркеру в `runs/python/<id>/trace.jsonl`).

**P5.2 — Регистрации оракула для чистых функций фазы** [P5.0] [CLOUD-OK, 1.25]
- Вход: 06 §11 п.1; 12 §11 п.2; 02 §6; 16 §5 (`page_markdown`).
- Выход: `tools/pyoracle/registry/p5.py` — вызовы Python-функций: `tools_via_schema.*`, `presentation.*`,
  `_resolve_tool_arg_ceiling`, `_with_cited_handles`, `_count_messages_tokens`, `split_context_history`,
  `structured_doc.*`, `delta_ops.parse_delta_operation_list/apply_operations/_correction_prompt/
  _unreachable_correction_prompt`, `retractions.*`, `_drop_ids_from_text`, `_is_context_overflow_error`,
  `_merge_trigger`, `_resolve_refresh_tag_filtering`, `page_markdown.*`, `_page_snippet`, RRF страниц, генератор
  схемы `StructuredResponse`, `mcp_tools.build_content_dict`, `_make_tools_tolerant`-преобразование аргументов;
  чистые хелперы ME из 10 §6: `_count_retrieved_facts`, `_summarize_refresh_tool_calls`, `_operation_details`,
  `_delta_failure_reason`, `_scope_mental_model_trigger`, `_mental_model_stale_scope`, `_page_rows_in_tag_scope`,
  `_prune_page_rows`, `_page_tree_sort_key`, `_resolve_min_refresh_interval` (их гоняют P5.17–P5.20);
  тексты `json.JSONDecodeError` для P5.5 берутся из оракула `jsonparse` фазы 2;
  генераторы случайных входов (Unicode, `\r`, `\x1c`, U+2028, ограды, таблицы, пустые секции).
- Проверка: `$REF_PY -I tools/pyoracle/selftest.py --registry p5` → все функции отвечают; 10 000 вызовов на функцию
  без сбоя протокола.

### 4.2 Трек A (веха 5A) — протокол, промпты, reflect

**P5.3 — `internal/llm/toolschema` и `CallWithTools`** [P5.0, P5.1, P5.2] [CLOUD-OK, 1.5]
- Вход: 08 §2.5, §2.6; 09 §6 п.4, п.19.
- Выход: `_closed` (необязательные → `anyOf [..., null]`, `additionalProperties:false`, `reason` последним),
  `ResponseSchema`, `TurnRequest` (`purpose = description.split(". ")[0].strip().rstrip(".")`), `AsTextMessages`,
  `CallsFromReply` (id через `internal/ids`), `ReplyViolation`; лестница в `internal/llm` (2 коррекции × 2 попытки,
  ресэмпл `OutputTooLong`, `JSONDecodeError` → текст без вызова, `strict_schema` по умолчанию true); маршрут в
  MockLLM.
- Проверка: `go test -tags oracle ./internal/llm/toolschema -run TestOracle -oracle.n=100000` → 0 расхождений;
  `go test ./internal/llm -run TestCallWithToolsGolden` — тела запросов JCS-равны голденам из кассет R01, R08
  (включая re-ask) для провайдеров openrouter soft/strict и mock.

**P5.4 — `internal/doc`: structured document** [P5.2] [CLOUD-OK, 1.5]
- Вход: 06 §7.1 (прочитать `promote_embedded_headings`, `document_from_sections`, `canonical_document`,
  `structured_document_from_stored` построчно — 06 §7.1 отмечает, что они не прочитаны); 09 §8 (golden
  `model_dump_json`).
- Выход: модели с `extra=forbid`-проверкой, `SlugifyHeading`, `MakeUniqueID`, `MakeBlockID` (sha1), `SplitMarkdown`
  (через `pyfmt.SplitLines`), `RenderSection/RenderDocument`, `PromoteEmbeddedHeadings`, `DocumentFromSections`
  (`DocumentSectionsInvalidError` с ошибками по полям), `CanonicalDocument`, `FromStored`, `ModelDumpJSON`.
- Проверка: `go test -tags oracle ./internal/doc -run 'TestOracle/(Split|Render|Canonical|FromSections|Promote|Dump)'
  -oracle.n=1000000` → 0 расхождений; rapid: `render(split(render(d))) == render(d)` для валидных `d`.

**P5.5 — `internal/doc`: delta operations** [P5.4] [CLOUD-OK, 2.25]
- Вход: 06 §7.2; 09 §2.4, §6 п.7, п.14; схема `DeltaOperationList` из `testdata/schemas/**` (P0.12).
- Выход: 8 операций; `ParseDeltaOperationList` (объект/массив/текст, `_extract_balanced_json_object`,
  `jsonparse` фазы 2, лишний ключ → ошибка, любая невалидная операция отклоняет весь ответ); таблица текстов
  pydantic-ошибок `loc: msg` для классов ошибок, которые реально возникают (снята с Python генератором в P5.2),
  и формы сообщений `json.JSONDecodeError` (`Expecting value: line 1 column 1 (char 0)` и т.д., из оракула
  `jsonparse` фазы 2);
  `ApplyOperations` (резерв id, `resolve_section_anchor`, пропуски с причинами, склейка табличных строк,
  `promote_embedded_headings`); `RequestDeltaOperations` (re-ask через `reask_messages`, correction или
  unreachable-correction, повтор при `OutputTooLong`).
- Проверка: `go test -tags oracle ./internal/doc -run 'TestOracle/(ParseDelta|Apply|Correction|Unreachable)'
  -oracle.n=1000000` → 0 расхождений (документ, `applied`, `skipped`, тексты промптов); перенесены таблицы из
  `tests/test_delta_ops*.py` (13 §7) — все зелёные; `scripts/p5/correction-classes.sh` (§4.0) зелёный — каждый
  класс ошибки из кассет и логов стаба покрыт; непокрытые классы, которых нет ни в одной кассете, перечислены в §6
  (P5-D6).

**P5.6 — `internal/doc`: ретракции** [P5.4] [CLOUD-OK, 1]
- Вход: 06 §7.3, §7.4.
- Выход: `BasedOnFactIDs`, `PartitionRetracted`, `PruneBasedOn`, `DropInlineCitations` — ~10 подстановок
  `_drop_ids_from_text` как ручные сканеры с Python-семантикой `\w` (Unicode), `IGNORECASE`, `MULTILINE`, NUL-заглушки.
- Проверка: `go test -tags oracle ./internal/doc -run 'TestOracle/(Retract|DropIds)' -oracle.n=1000000` → 0
  расхождений на входах с кириллицей, умлаутами, `\r\n`, повторами id, id в скобках/списках.

**P5.7 — `page_markdown`, типы refresh, метаданные операций refresh** [P5.2] [CLOUD-OK, 0.75]
- Вход: 16 §5 (`page_markdown.py`, `mental_model_refresh.py`, `operation_metadata.py`).
- Выход: `internal/pages/markdown` (`PageType`, frontmatter с экранированием, `RenderDocument`, `RenderIndex`,
  `RenderLog`), `internal/mentalmodels/refreshtypes` (перечисления строк, модели с порядком полей
  `model_dump(mode="json")`), `RefreshMentalModelOutcomeMetadata` (`outcome` опускается при `None`,
  `failure_reason` пишется `null`).
- Проверка: `go test -tags oracle ./internal/pages/markdown ./internal/mentalmodels/refreshtypes -run TestOracle
  -oracle.n=100000` → 0 расхождений (байты markdown и JSON).

**P5.8 — `internal/prompts/reflect` и определения инструментов** [P5.3] [CLOUD-OK, 2]
- Вход: 09 §2.3, §3, §6 (все 19 пунктов); 06 §6.2, §8.1; `prompts/reflect/**`.
- Выход: построители F.TOOLS (условные секции, пустые строки как элементы списка, часы из `internal/clock` с
  минутной точностью, `str.title()` предвычислен), F.AGENT_USER, F.DIRECTIVES/напоминание, F.DONE_REQ (+форма
  документа, длина, язык), F.FINAL_SYS (`.format` через `pyfmt.Format` с `EscapeForPrompt`)/F.FINAL_USER (бюджет
  токенов, история новыми вперёд), F.CLAIMS_*, F.REDUCE_USER, F.MM_CONTEXT (full/delta), F.STRUCT_OUT_*, F.TRIM,
  строки цикла; `GetReflectTools(flags)` (копия golden-JSON + хирургия с сохранением порядка ключей),
  `WithCitedHandles` (enum алиасов, `maxItems`, required), `done` с directives (`directive_compliance`).
- Проверка: `go test ./internal/prompts/reflect/... -run Golden` — 100% случаев F.* и F.TOOLDEFS из
  `testdata/prompts/golden/**` побайтно; `go test -tags oracle ./internal/prompts/reflect -run
  'TestOracle/(CitedHandles|SplitHistory|CountTokens)' -oracle.n=100000` → 0 расхождений; фазз свободных слотов
  (миссия, контекст, directives, язык) против render-сервера P0.11 — 1e5 случаев, 0 расхождений, включая `{`, `}`,
  `{{`, `{{{c}}}` (класс ошибки совпадает).

**P5.9 — `internal/prompts/delta`** [P5.4, P5.8] [CLOUD-OK, 1]
- Вход: 09 §2.4, §6 п.7, п.8, п.13.
- Выход: M.DELTA_USER (факты `- [{type}:{id}] …`, подсказки бюджета документа и вывода, примечание об усечении,
  подгонка `_fit_structured_delta_prompt_parts` через `tokenizer.Truncate`), M.RETRACT_USER; системные промпты —
  константы из `prompts/`.
- Проверка: `go test ./internal/prompts/delta -run Golden` — 100% M.* побайтно, включая случаи, где срабатывает
  бюджет (EXCEEDED, ≥80%, усечение); `-tags oracle -run TestOracle/Fit -oracle.n=100000` → 0 расхождений.

**P5.10 — `internal/reflect/present`** [P5.3] [CLOUD-OK, 1]
- Вход: 06 §6.4; 09 §6 п.5.
- Выход: таблица алиасов `f/o/p/c` со счётчиками, `already_shown` по `(list, id, has content)`, `Present`,
  `Resolve` (кроме `query`/`reason`), `ResolveText` (`_ALIAS_IN_TEXT_RE` сканером), `DropUnseenIDs`
  (`[unverified id]`), `CompactTimestamp` (`%Y-%m-%d %H:%M` в tz банка), `PruneNulls`, `DropUnreadFields`
  (`truncate_context_for_prompt`).
- Проверка: `go test -tags oracle ./internal/reflect/present -run TestOracle -oracle.n=1000000` → 0 расхождений
  на последовательностях вызовов (состояние презентера сравнивается после каждого шага).

**P5.11 — `internal/reflect/tools`** [P5.1, P5.10, P5.16, P5.17] [CLOUD-OK, 2]
- Вход: 06 §6.4; 11 §2.9 п.9–11; 12 §2.1 (чтения MM); phase-3 внутренний API recall.
- Выход: `SearchObservations` (`freshness ∈ {up_to_date, slightly_stale(<10), stale}`, `source_facts` только при
  `reflect_source_facts_max_tokens != -1`), `Recall` (чанки с `mentioned_at` первого факта), `SearchMentalModels`
  (эмбеддинг запроса, полные страницы до 16000 токенов, `exclude_ids`), `ReadMentalModels`, `Expand`,
  `ReturnedMemories`; JSON-вывод `pyjson.Dumps(default=str, ensure_ascii=False)`.
- Проверка: `HS_PG_URL=… go test -tags 'oracle integration' ./internal/reflect/tools -run TestOracleOnSnapshot` —
  на снапшоте БД после R02/R03 (лексические эмбеддинги стаба, ширина 384; MM и directives созданы через Go-маршруты
  P5.16/P5.17) вывод каждого инструмента для 200 запросов побайтно равен Python (`pyoracle` вызывает `tool_*` на той
  же БД); эмбеддинги запросов обе стороны берут у того же стаба; `pyoracle` запущен под тем же файлом `FAKETIME`,
  Go-сторона — с `internal/clock`, закреплённым на нём (recency в `_recall_scoring_now`, 14 §2 класс C).

**P5.12 — Агентный цикл** [P5.1, P5.8, P5.11] [CLOUD-OK, 2]
- Вход: 06 §6.2 (п.1–11); 09 §2.3; 14 §8 (параллельные инструменты, 16 нет — 14 §4.1 строка 8).
- Выход: `internal/reflect/agent.go`: итерации, `forced_sequence` и `forced_steps_done` (растёт только при вызове),
  `tool_choice` (named/required/recall при absence), последняя итерация → `_finish`, компакция
  (`_COMPACTED_TOOL_RESULT`, `_count_messages_tokens`), `call_ceiling = clamp(1000, 16000, …)`, повтор вызова LLM на
  месте и переполнение контекста, `errgroup` с записью результатов по индексу вызова, обработка `answer_ready`,
  выдуманных имён, `_unique_tool_call_ids`, освобождение принуждения, `context_history`, отмена.
- Проверка: `go test ./internal/reflect -run TestAgentTable` (таблица переходов из 06 §6.2 «Termination summary»,
  на MockLLM-сценариях); `scripts/p5/replay.sh R01 R02 R03 R05 R06 R07 R08 R14 R15` → для каждого `hsrun compare`
  зелёный (0 промахов = каждый запрос к LLM байт-в-байт).

**P5.13 — `_finish`, синтез, длина, структурный вывод** [P5.12, P5.4, P5.16] [CLOUD-OK, 2]
- Вход: 06 §6.2 (`_finish`, `_forced_final_synthesis`, `_process_done_tool`); 09 §2.3 (F.FINAL_*, F.CLAIMS_*,
  F.REDUCE, F.TRIM, F.STRUCT_OUT); reflect/agent.py:288–420 (динамическая модель).
- Выход: `_ask_for_done` (только после результата инструмента), re-ask пустого ответа и формы документа,
  `ForcedFinalSynthesis` (`split_context_history`; map-вызовы `final_map_{i}` параллельно с выдачей по индексу,
  temp 0; reduce), `ProcessDoneTool` (markdown → `SplitMarkdown` + `RenderDocument`), `RewriteToLengthBudget`,
  `DropUnseenIDs`, `_cited_ids`, `GenerateStructuredOutput` с построителем схемы `StructuredResponse` в
  `internal/llm/jsonschema` (вложенные модели → `$defs`, `Optional` → `anyOf null` + `default: null`, заголовки
  `Title Case`), промпт с `json.dumps(response_schema, indent=2, ensure_ascii=False)` в порядке ключей запроса.
- Проверка: `go test -tags oracle ./internal/llm/jsonschema -run TestOracle/StructuredResponse -oracle.n=100000`
  (случайные схемы вызывающего: типы × вложенность ≤ 3 × required × имена с `_`/цифрами) → 0 расхождений;
  `scripts/p5/replay.sh R04 R09 R10 R11 R12 R13 R18 R19` → все `hsrun compare` зелёные.

**P5.14 — `Reflect` (оркестрация) и `POST /reflect`** [P5.13] [CLOUD-OK, 1.5]
- Вход: 11 §2.9 (п.1–16); 06 §6.1; 01 §4.2 (`ReflectRequest`, budget по умолчанию `low`), §4.5 (обработчик,
  ошибки 400/500/504, `include.facts`, `include.tool_calls`), §1.3 (отмена при разрыве).
- Выход: `internal/reflect/reflect.go` (санитизация, `ensure_bank_profile`, `int()`-усечение лимита итераций,
  опции `None`-only, включение инструментов, directives, `has_mental_models` по всем строкам, контекст с дедлайном
  `reflect_wall_timeout` и текстом `TimeoutError`, `based_on` в порядке ключей world/experience/opinion/observation/
  mental-models/directives, гидратация одним чтением, выбор LLM для refresh); обработчик и модели ответа в порядке
  полей pydantic; проверка `response_schema` через порт `engine/structured_output.validate_response_schema` →
  422 с текстом Python (01 §4.2).
- Проверка: `scripts/p5/replay.sh R16 R17 R20 R21 S20` → зелёные; `tools/httpdiff --corpus testdata/http/reflect.jsonl`
  (валидные/невалидные тела, budget вне перечисления, пустой запрос, `include` absent/null/value, несуществующий банк,
  невалидные `response_schema` по каждой ветке `validate_response_schema`)
  → 0 различий в статусах и телах (с масками таймингов); `harness/systest` истории 40, 41, 44, 45_reflect_length_budget,
  46, 47_expanded_source_provenance, 47_reflect_disconnect, 48_reflect_native_tool_calls → проходят там же, где на
  Python.

**P5.14b — Prompt preview для reflect** [P5.8, P5.16] [CLOUD-OK, 0.5]
- Вход: 11 §2.6 (`preview_prompt`, ветка reflect: профиль банка + `list_directives(active_only=True,
  isolation_mode=True)`); `engine/prompt_preview.py` (прочитать — заметки его не читали); phase-1 P1.31, DV-14.
- Выход: ветка `operation=reflect` в `internal/prompts/preview` и маршруте `POST …/prompts/preview`; DV-14 закрыта
  для reflect (строка в `docs/deviations.md` обновлена).
- Проверка: `tools/previewcapture` (P1.31) — golden-ответы Python для reflect (миссия/диспозиция/directives/язык)
  равны Go побайтно; `tools/httpdiff --corpus testdata/http/preview-reflect.jsonl` → 0 различий.

**P5.15 — Ворота вехи 5A: reflect на естественных кассетах (публичная часть)** [P5.14] [CLOUD-OK с ключом-секретом
(иначе MAC-ONLY), 1]
- Вход: S20 (P0.19); 06 §11 п.2; 17 F6.
- Выход: кассеты N02 (reflect mid с MM и directives на синтетике), N03 (refresh full + delta, используется в P5.22);
  `scripts/gates/phase5a.sh`.
- Проверка: `scripts/gates/phase5a.sh` → код 0: все R*-кассеты и S20/N02 проигрываются Go с 0 промахов и пустым
  диффом; `make lint` и `go test -race` по `./internal/{llm,prompts,reflect,doc}/...` и импортируемым ими пакетам
  (не `./...`: треки B/C идут параллельно) зелёные; отчёт стоимости записи (токены, $) в `runs/p5/recording-cost.json`.

**P5.15m — Ворота вехи 5A: приватная кассета** [P5.15] [MAC-ONLY, 0.5]
- Выход: кассета N04 (reflect ru/de на приватном банке `family`, только локально, не в git).
- Проверка: `scripts/gates/phase5a.sh --private` → код 0, N04 проигрывается Go с 0 промахов и пустым диффом.
- Факт (2026-12-10): `--private` добавляет ворота G5.3p (`--only G5.3p` — только они). Сценарий
  `corpus/private/family/N04-family-reflect-ru-de.yaml` пишет `harness/familyclaw/reflect_scenario.py` (банк `family`
  пересобран как в F02 из retain-операций архива, затем reflect ru `mid` и de `low`); запись —
  `scripts/p5/record-private.sh --fetch` (свежая read-only копия через `familyclaw-copy.sh --fetch` с
  `FC_FETCH_DUMP`, удаляется в конце; профиль `exact`, OpenRouter, потолок ledger+$0.30), кассета
  `recordings/private/family/p5/`.

### 4.3 Трек B (веха 5B) — directives, mental models, refresh, pages, шаблоны

**P5.16 — `internal/directives` и маршруты** [P5.0] [CLOUD-OK, 1]
- Вход: 12 §5; 06 §8.1; 01 §4.5 (`tags` алиас, `tags_match ∈ {any, all, exact}`, `active_only`, `limit` ≥1 с
  обрезкой 1000), §4.3 (диапазон priority → 422).
- Выход: `List` (нетегированные применяются всегда, `isolation_mode`, `active_only`, порядок `priority DESC,
  created_at DESC, id DESC`), `Get` (проверка UUID), `Create` (`_check_directive_priority`, `_ensure_bank_exists`,
  id — по умолчанию БД; проверить `gen_random_uuid()` в DDL фазы 1 — 12 Q), `Update` (динамический SET +
  `updated_at=now()`), `Delete`; 5 обработчиков.
- Проверка: `tools/httpdiff --corpus testdata/http/directives.jsonl` → 0 различий; `HS_PG_URL=… go test -tags
  'oracle integration' ./internal/directives -run TestOracleList` — на засеянной БД (directives со смешанными тегами,
  priority, равными `created_at`, `is_active`) списки id (с порядком) от Go и Python `list_directives` совпадают для
  500 комбинаций фильтров (текст SQL не сравнивается, 12 §2.7 п.4); `scripts/p5/replay.sh M13` зелёный.

**P5.17 — `internal/mentalmodels`: CRUD, история, staleness** [P5.4, P5.7] [CLOUD-OK, 2]
- Вход: 12 §2.1, §2.2, §2.7–2.10, §1 (строки 17806–18084, 18310–18498, 20108–20783, 22122–22195); 01 §4.5
  (detail по умолчанию: список `metadata`, GET `full`; `exclude_pages` и устаревший `exclude_knowledge_pages`).
- Выход: `List` (COUNT, затем страница `ORDER BY last_refreshed_at DESC, id DESC`, NULL первыми — без пересортировки
  в Go), `Get` (вне тег-области = нет; `is_stale` при `full`; вложения `based_on` — пусто, D9), `History`
  (`changed_at DESC, id DESC`, поля строк отказа), `Create` (`mm-{hex}`, 409-текст, эмбеддинг `"{name} {content}"`,
  `canonical_document`, `description=' '`, шаблон по умолчанию при создании банка), `Update` (динамический SET,
  `_merge_trigger`, повторный эмбеддинг под `FOR UPDATE`, история при изменении содержимого), `Clear` (эмбеддинг
  `"{name} "`), `Delete`, обрезка истории по видам, `ComputeIsStale`/`ComputeAreStale`, `_MM_REFRESH_PAUSED_SQL`;
  7 обработчиков (без refresh и dry-run).
- Проверка: `go test -tags oracle ./internal/mentalmodels -run
  'TestOracle/(ScopeTrigger|StaleScope|PageRowsInTagScope)' -oracle.n=100000` → 0 расхождений;
  `tools/httpdiff --corpus testdata/http/mental-models.jsonl` на БД после M01–M03 (записанной Python) →
  0 различий; `HS_PG_URL=… go test -tags integration ./internal/mentalmodels -run 'TestHistoryTrim|TestUpdateRace'`
  (две вставки истории в одной транзакции обрезаются по `id`; конкурентное переименование + правка содержимого
  даёт повторный эмбеддинг как в 12 §2.7 п.3); system-тест 37 проходит там же, где на Python.

**P5.18 — Ядро refresh: `ExecuteRefresh` как чистая функция над портами** [P5.5, P5.6, P5.9, P5.14, P5.17] [CLOUD-OK, 2.5]
- Вход: 12 §2.3 (п.1–12), §2.4, §2.5 (только ветка «модели нет»); 16 §5 (перечисления исходов и причин); 09 §2.4.
- Выход: `internal/mentalmodels/refresh/execute.go` — `ExecuteRefresh(ctx, deps, mm, trigger, forcedMode,
  rejection) (RefreshRun, error)`, где `deps` — интерфейсы (store, reflect, LLM, clock); разбор триггера с
  умолчаниями; пригодность delta (`no_baseline_content`, `source_query_changed`); ретракции (отложить при
  незавершённой консолидации, `grounding_gone`); `_resolve_refresh_tag_filtering`; `exclude_ids` отсортированы;
  срез `SELECT current_timestamp`; `newest_memory_updated_at`; `_siblings_are_a_source`; reflect с
  `answer_as_document`; слияние `based_on` (прочитать ME:19100–19300 и зафиксировать порядок, 12 Q);
  delta-ветка (`doc_max_tokens`, бюджет `max(2048, int(1.5·…))`, unsay → `drop_inline_citations` → `prune_based_on`,
  `delta_ops_all_skipped`, `delta_ops_failed`, проброс transient/rate-limit); выбор исхода строго в порядке 12 §2.3
  п.11; payload диагностики (`duration_ms` из монотонных часов — маскируется).
- Проверка: `go test ./internal/mentalmodels/refresh -run TestOutcomeTable` — таблица ≥ 40 строк (каждый исход ×
  каждая причина отката × delta/full × наличие источников/сиблингов/ретракций) на фейковых портах; ожидаемые значения
  написаны в Go по 12 §2.3 п.11 (без Python-харнесса с фейковым asyncpg — он дороже самой задачи), а паритет с Python
  доказывается DB-backed: у каждой строки таблицы с исходом или причиной отката есть сценарий из M01–M11/M16, и
  `scripts/p5/refresh-coverage.sh` проверяет, что каждый исход и причина встретились в `result_metadata` кассет
  Python и в дампах Go одинаково; `go test -tags oracle ./internal/mentalmodels/refresh -run
  'TestOracle/(MergeTrigger|TagFiltering|Watermark|CountRetrieved|SummarizeToolCalls|OperationDetails|DeltaFailureReason)'
  -oracle.n=100000` → 0 расхождений.

**P5.19 — Оркестрация refresh, submit, dry-run, задача воркера** [P5.18] [CLOUD-OK, 2.5]
- Вход: 12 §2.6, §2.8, §2.10, §6.4, §1 (20013–20106 dry-run); 07 §3 (`refresh_mental_model`: дедуп,
  `serialization_key`, стена 300 с без ожидания разрешения LLM), §4.1, строка 354; 10 §2.20, §5.4–5.6
  (`_handle_refresh_mental_model` ME:5044–5199, `on_task_wall_timeout` ME:5499–5550); 14 §2 класс C (ME:5034);
  16 §5 (`operation_metadata`); 07 §7 (событие `mental_model.refreshed`).
- Выход: `Refresh` (до 3 редрафтов, без валидатора — один проход; отказ → `_record_mental_model_refresh_failure`
  с паузой для не-transient; `keep_trace`; структурный вывод; `_preserve_and_fail`; успешная запись через `Update`
  с watermark/`refresh_completed`/`full_refresh_completed`), `DryRun` (`difflib.UnifiedDiff(fromfile="current",
  tofile="preview", lineterm="")`, `would_persist`), `SubmitRefresh` (провайдер `none` → `LLMNotAvailableError`,
  пауза → `{"paused": true}`, `dedupe_in_flight_payload_key`, `_upgrade_queued_refresh_to_full` — как в Python, без
  блокировки, `_clear_refresh_park`), обработчик задачи в диспетчере воркера фазы 4 с метаданными исхода:
  для `_automatic` — `_defer_refresh_within_min_interval` (`SELECT last_refreshed_at, trigger`, интервал
  `_resolve_min_refresh_interval`: `trigger.min_refresh_interval_seconds`, иначе банковый
  `mental_model_min_refresh_interval_seconds`, `int()`-усечение, числовые строки принимаются; сравнение с
  `internal/clock`, не `time.Now`) → `DeferOperation(due, msg)`; ошибки: `MentalModelRefreshError` → метаданные
  отказа и проброс (`retryable` питает `_is_non_retryable_task_error`), `OperationCancelledError` /
  `ProviderRateLimitResetError` → проброс, прочие → `(refresh_failed_error, unexpected_error)` +
  `_record_mental_model_refresh_failure(pause_automatic = not is_transient_remote_error(e))`; результат `None` →
  `ValueError` с текстом Python; обратный вызов refresh для `on_task_wall_timeout` фазы 4
  (`pause_automatic = not stage.endswith((".backoff", ".queued"))` + вебхук отказа), регистрируется в диспетчере;
  маршруты `POST …/refresh` (ValueError → 404) и `…/dry-run-refresh`; `internal/difflib.UnifiedDiff`.
- Проверка: `go test -tags oracle ./internal/difflib -run TestOracle/UnifiedDiff -oracle.n=100000` → 0
  расхождений; `go test -tags oracle ./internal/mentalmodels/refresh -run TestOracle/MinRefreshInterval
  -oracle.n=100000` → 0 расхождений; `scripts/p5/replay.sh M01 M02 M03 M04 M05 M06 M07 M08 M09 M10 M11 M16` → все
  `hsrun compare` зелёные
  (сравниваются `mental_models` целиком, `mental_model_history`, `reflect_response` минус тайминги,
  `async_operations` включая `result_metadata`); system-тесты 30, 31, 32, 33, 34, 39, 116_page_unsays, 117 — там же,
  где на Python.

**P5.19b — Цепочка «консолидация → refresh MM»** [P5.17, P5.19] [CLOUD-OK, 1]
- Вход: consolidator.py:2600–2715 (`_MM_SCOPE_REACHES_UNTAGGED`, `_trigger_mental_model_refreshes` — прочитать
  построчно, заметки описывают её одной строкой: 06 §2 п.9); phase-4 §1.2, P4.13 (точка вызова в консолидации и
  интерфейс staleness для cron-обнаружения); 12 §2.10 (`compute_mental_model_is_stale`).
- Выход: `internal/mentalmodels/autorefresh` — SQL кандидатов дословно тем же текстом (без `ORDER BY`, поэтому
  порядок submit = порядок кучи, как в Python), префильтр по тегам (`_MM_SCOPE_REACHES_UNTAGGED` против
  `tags && consolidated_tags`), `ComputeIsStale` на кандидата, пропуск моделей на паузе, `SubmitRefresh` с
  `skip_if_in_flight` + `automatic`, проглатывание исключений по модели с логом, счётчик
  `stats["mental_models_refreshed"]`; реализация интерфейса staleness для cron фазы 4; событие
  `mental_model.refreshed` идёт через outbox фазы 4.
- Проверка: `scripts/p5/replay.sh M15` зелёный (дамп `async_operations` с порядком submit, вебхуки); system-тесты
  31 и 64b — там же, где на Python; `HS_PG_URL=… go test -tags integration ./internal/mentalmodels/autorefresh`
  (теги/без тегов/`tag_groups`, пауза, модель в полёте, исключение одной модели не прерывает остальные);
  перенос `test_consolidation.py::TestMentalModelRefreshAfterConsolidation::test_mental_model_with_trigger_is_refreshed_after_consolidation`
  (строка `port` в `docs/port/upstream-tests-phase4.tsv`, передана из P4.22b) на стенде `internal/consolidation`
  (`newStack`) — `ported`.

**P5.20 — `internal/pages`** [P5.7, P5.17, P5.19] [CLOUD-OK, 2]
- Вход: 12 §3.1–3.4, §1 (20785–21864); 01 §4.5 (409-текст, `q` min_length 1, `limit` с обрезкой 50, экспорт
  `PageBundleResponse`, 8 маршрутов-алиасов, зависимость `_page_tag_filter` в `Depends()`); 16 §5.
- Выход: `PAGE_DEFAULT_TRIGGER` + `_merge_trigger` с банковым `page_default_trigger`; `CreateFolder` (`kf-`),
  `CreatePage` (одна транзакция: `_ensure_bank_exists` → `_kp_lock_bank` → проверка родителя → insert MM → insert
  `knowledge_pages`, `uq_kp_folder_pagename` → 409) + постановка refresh; `ListNodes` (сортировка в Go по
  `(sort_order is None, sort_order or 0, name or "")`, prune, staleness); `GetPage`; `SearchPages` (`limit`
  clamp [1,50], `fetch = min(max(limit·4, 40), 200)`, векторное плечо, BM25-плечо при `enable_text_search`, RRF k=60 /
  норма 61, тай-брейк — проверить SQL, `_page_snippet` `[:280].strip()` / `EMPTY_PAGE_NOTICE`); `UpdateNode`
  (`KEEP_PARENT`, проверка цикла, вложенный `Update` MM в той же транзакции); `DeleteNode` (DFS с visited);
  `Export`; 8 + 8 обработчиков.
- Проверка: `go test -tags oracle ./internal/pages -run 'TestOracle/(RRF|Snippet|Sort|TreeSortKey|PruneRows)'
  -oracle.n=100000` → 0
  расхождений; `scripts/p5/replay.sh M12` зелёный (дамп `knowledge_pages`, `mental_models`; ответы поиска по
  14 §8.4); `tools/httpdiff --corpus testdata/http/pages.jsonl` (включая алиасы и экспорт побайтно) → 0 различий;
  system-тесты 35, 36, 38 — там же, где на Python.

**P5.21 — `internal/banktemplate`, `/import`, `/export`** [P5.16, P5.17] [CLOUD-OK, 1.5]
- Вход: 06 §8.3; 01 §4.6 (400 `Template schema validation failed: …`, `Template validation failed: …`, 409
  конфликт persist, экспорт MM с `detail="config"`); 11 §2.8 (`_apply_default_bank_template`,
  `projected_bank_overrides`, ошибки шаблона по умолчанию логируются, не поднимаются); 13 §7 (тесты шаблонов в
  api-slim как спецификация).
- Выход: модели манифеста v`"1"`, `Validate` (строки ошибок побайтно; тексты pydantic `ValidationError` через
  таблицу, как в P5.5), `Apply` (создание банка, конфиг, upsert MM/directives по id/имени), `Export`, хук шаблона по
  умолчанию в `internal/banks`.
- Проверка: `go test -tags oracle ./internal/banktemplate -run TestOracle/Validate -oracle.n=50000` (случайные
  манифесты, в т.ч. битые) → 0 расхождений в списке ошибок; каждый текст 400 из корпуса
  `testdata/http/templates.jsonl` покрыт таблицей (иначе — строка P5-D6 только для классов вне корпуса);
  `scripts/p5/replay.sh M14` зелёный; system-тесты 54, 56 — там же, где на Python.

**P5.22 — Ворота вехи 5B** [P5.19, P5.19b, P5.20, P5.21] [CLOUD-OK, 2]
- Вход: 12 §11, §6.1; 14 §8.4; 17 F4; N03 (P5.15).
- Выход: `scripts/gates/phase5b.sh`; новые инварианты в `harness/sql/invariants/phase5.sql`: не более одной `pending`
  refresh-задачи на `mental_model_id`; число строк истории каждого вида ≤ лимита конфига; дерево страниц ацикличное;
  страница → MM того же банка; у `subtype='pinned'` MM `description=' '`. До включения в ворота каждый новый или
  расширенный инвариант (включая «ровно одна семантическая самоссылка на не-observation единицу», 17 F4)
  прогоняется на Python: БД system-tests P0.18, прогоны Python P5.1, прогон Python в профиле `prod`
  (`runs/p5/invariants-python.json`). Инвариант, красный на Python, ослабляется в воротах и становится кандидатом
  на исправление (D12). Вопрос 12 §6.1 (двойная вставка при конкурентном submit refresh) — попытка воспроизвести на
  Python двумя параллельными `POST …/refresh`; результат — строка F-P5-9.
- Проверка: `scripts/gates/phase5b.sh` → код 0: M01–M16 и N03 зелёные в `hsrun compare`; инварианты p5 и фаз 0–4
  пусты после каждого шага; `runs/p5/invariants-python.json` есть и каждый инвариант ворот на Python пуст;
  `go test -race ./internal/mentalmodels/... ./internal/pages/...` зелёный.

### 4.4 Трек C (веха 5C) — MCP

**P5.23 — `internal/mcp/catalog`** [P5.0b] [CLOUD-OK, 1]
- Вход: 02 §3, §4, §5; `testdata/mcp/kb-off/**` (fastmcp 4.2.6, `ENABLE_KB=false`; P0.12, P5.0b).
- Выход: `//go:embed` каталогов multi/single (`json.RawMessage` на инструмент с исходным порядком ключей), порядок
  регистрации, множества read-only/destructive/unaudited, карта 7 переименований, набор single-bank, глобальный
  allowlist (канонизация старых имён), дописывание `"\n\nAdditional instructions: " + strip(text)` к описаниям
  `retain` и `recall`; тест покрытия: поля Go-структуры аргументов каждого инструмента = `properties` golden
  (имена, required, умолчания).
- Проверка: `go test ./internal/mcp/catalog` — для профилей {по умолчанию, `MCP_INSTRUCTIONS`, `MCP_ENABLED_TOOLS`}
  сериализованный список равен golden как разобранный JSON с упорядоченными массивами; тест покрытия зелёный для 39
  инструментов.

**P5.24 — `internal/mcp/args`** [P5.23] [CLOUD-OK, 1.5]
- Вход: 02 §6 (лаксные приведения, JSON-строка → массив/объект, срез неизвестных ключей, обрезка лимитов 1000/100,
  `MentalModelTriggerInput` с `extra=forbid`), §3 (`build_content_dict`, `_validate_mental_model_inputs`);
  phase-1 `internal/pyiso`; расхождения прод-фриза из `runs/p5/mcp-prodfreeze-diff.md` (P5.0b) имеют приоритет
  над 02; оракул запускается на venv прод-фриза.
- Выход: декодер аргументов по схеме инструмента; bool-набор pydantic проверить на Python (02 §6 «not probed») до
  реализации; ошибки валидации → `isError: true` с собственным текстом (P5-D9).
- Проверка: `go test -tags oracle ./internal/mcp/args -run TestOracle -oracle.n=200000` — принять/отклонить и
  нормализованное значение совпадают с Python (`TypeAdapter` функции инструмента после `_make_tools_tolerant`), 0
  расхождений; перенесены `test_mcp_string_coercion.py` (36) — зелёные.

**P5.25 — `internal/mcp/server`** [P5.23] [CLOUD-OK, 2]
- Вход: 02 §1, §2, §5, §7a, §9; краевые голдены прод-фриза `testdata/mcp/kb-off/edge-cases/` (P5.0b); go-sdk
  v1.9.x (`AddTool` низкого уровня, `NewStreamableHTTPHandler`, receiving middleware).
- Выход: `http.Handler` как `MCPMiddleware` (префикс без 307, GET без сессии → `200 {}`, `Bearer`, legacy
  `MCP_AUTH_TOKEN` с 401-телами `json.dumps`-формы, иначе API-key `AuthenticateMCP`, маршрут multi/single,
  `X-Bank-Id` → `HINDSIGHT_MCP_BANK_ID` → `default`, алиас банка один раз на входе, замена `Accept`, отказ
  `/mcp/kb/…`); два `*mcp.Server` с `SupportedProtocolVersions` = список прод-версии mcp 2.3.0, `GetSessionID` →
  32 hex из `internal/ids`, `Stateless` из `MCP_STATELESS`; middleware: `tools/list` в порядке каталога с гейтом
  `_tool_gate` по банку сессии и `mcp_enabled_tools` банка, `tools/call` для неизвестных/скрытых/переименованных
  (`Unknown tool: '<name>'`, `isError: true`), `initialize` с `instructions` банка на single; пустые
  `prompts/list`, `resources/list`, `resources/templates/list`; журнал и аудит вызова (`response.result` — P5-D8).
- Проверка: перенесены `test_mcp_routing.py` (19), `test_mcp_endpoint_routing.py` (8), `test_mcp_server_instructions.py`
  (8), `test_mcp_server_version.py` (1), 2–3 теста `mcp_enabled_tools` из `test_mcp_tool_filtering.py` — зелёные;
  `tools/mcpdiff --only initialize,tools/list,unknown` против Python на одной БД → 0 различий в разобранном JSON
  (кроме записанных P5-D1…P5-D4).

**P5.26 — `internal/mcp/tools`, часть 1: память, банки, документы, операции** [P5.24, P5.25] [CLOUD-OK, 2]
- Вход: 02 §3 строки 1–6, 17–32, §6 (кодировщики: multi — `json.dumps(indent=2 | None, ensure_ascii=True,
  default=str)`, multi `recall` — `model_dump_json()`, multi `reflect` — `json.dumps(json.loads(model_dump_json(indent=2)),
  indent=2)`; single — pydantic `to_json` + `structuredContent`; ошибки как успешные `{"error": …, **extra}`).
- Выход: общий `runTool` (разрешение банка, отказ KB-банку, политики ValueError, `error_extra`), 20 обработчиков:
  `retain`, `sync_retain`, `recall` (budget по умолчанию `high`, неизвестный → HIGH; `types=None` → порядок
  frozenset — взять тот же, что HTTP-маршрут фазы 3), `reflect` (неизвестный budget → LOW), `list_banks`, `create_bank`,
  `list_memories`, `get_memory`, `update_memory`, `invalidate_memory`, `list_documents`, `get_document`,
  `delete_document`, `list_operations`, `get_operation`, `cancel_operation`, `list_tags`, `get_bank`,
  `get_bank_stats`, `update_bank`, `delete_bank`, `clear_memories`.
- Проверка: таблицы из `tests/test_mcp_tools.py` для этих инструментов (аргументы движка, тексты результатов,
  ошибки) — зелёные на фейковом `Engine`; `go test -tags oracle ./internal/mcp/tools -run TestOracleEncode
  -oracle.n=100000` — оба кодировщика побайтно равны Python на случайных вложенных значениях (datetime, UUID, float
  `1e+20`, кириллица, `—`).

**P5.27 — `internal/mcp/tools`, часть 2: MM, directives, pages** [P5.26] [CLOUD-OK, 1.5]
- Вход: 02 §3 строки 7–16, 33–39, проекция `_page_node_json`.
- Выход: 19 обработчиков (`list/get/create/update/delete/refresh/clear_mental_model`, `list/create/delete_directive`,
  `get_page_tree`, `search_pages`, `get_page`, `create_page_folder`, `create_page` + постановка refresh,
  `update_page_node` + условная постановка refresh, `delete_page_node`).
- Проверка: таблицы `tests/test_mcp_tools.py` для этих инструментов зелёные (включая патч-семантику триггера и
  границы списков); `test_mcp_error_payloads.py` перенесён и зелёный.

**P5.28 — Перенос MCP-юнит-тестов (остаток)** [P5.27] [CLOUD-OK, 2]
- Вход: 02 §8 (376 юнит-тестов MCP; переносятся те, что не про KB, расширения и валидатор);
  `testdata/mcp/unit-prodfreeze-fail.txt` (P5.0b).
- Выход: `internal/mcp/**/ported_*_test.go` — таблицы из `test_mcp_tools.py` (274), которые не вошли в P5.26–27;
  список непереносимых с причиной в `docs/deviations.md` (P5-D10).
- Проверка: `go test ./internal/mcp/...` зелёный; `scripts/p5/mcp-ported-count.sh` печатает
  перенесено/исключено и счётчики по классам причины {KB, extension, validator, fails-on-prod-freeze,
  superseded-by-golden}; критерий «перенесено + исключено = 376», у каждого исключённого теста есть класс.

**P5.29 — Дифференциальный корпус MCP и e2e** [P5.28, P5.14, P5.16, P5.19, P5.20, P5.21] [CLOUD-OK, 2]
- Вход: 02 §7a, §8, §10 «Gates» п.1–5; 13 §3; 14 §8.2 (ординальные метки).
- Выход: `tools/mcpdiff` (Python-клиент `mcp` на прод-версии гоняет одинаковые сессии против Python и Go),
  корпус `testdata/mcp/calls.yaml`: 39 инструментов × {multi, single (где есть)} × {успех, не найдено, ошибка
  валидации, ошибка движка}. Механика: засеянная БД `seed` — шаблон; перед каждой группой сессий каждый сервер
  получает свою копию (`CREATE DATABASE … TEMPLATE seed`), так что записи одного сервера не видны другому; воркер
  выключен (`WORKER_ENABLED=false`) — асинхронные инструменты сравниваются по ответу постановки и строке
  `async_operations`, а не по исполнению; синхронные вызовы с LLM/эмбеддингами (`sync_retain`, `recall`, `reflect`)
  идут в детерминированный стаб (`harness/scripted`, рулбук `mcp.py`) как в живой апстрим, общий для обоих серверов;
  id `mm-`/`kp-`/`kf-` hex и UUID операций нормализуются той же разметкой, что `hsdump` (14 §8.2); вызовы в корпусе
  упорядочены так, что зависящие от состояния идут после своих подготовительных. Профиль `audit`
  (`AUDIT_LOG_ENABLED=true`): после корпуса дамп `audit_log` обоих серверов с маской `response.result` (P5-D8) и
  времён по `hsdump`, сравнение строк (02 §10 п.4).
- Проверка: `tools/mcpdiff --corpus testdata/mcp/calls.yaml` → 0 различий: multi `content[0].text` побайтно,
  single `structuredContent` глубоко равен и `content[0].text` побайтно, `isError` равен; тексты pydantic и
  Postgres-ошибок исключены по P5-D5/P5-D9 (сравнивается наличие ключа `error`); `tools/mcpdiff --profile audit`
  → 0 различий в строках `audit_log`;
  `cd harness/integration && HINDSIGHT_API_URL=http://127.0.0.1:$GO_PORT uv run pytest tests/test_mcp_e2e.py -q`
  (копия `reference/hindsight-integration-tests` на 47831d5, сделанная в этой задаче; reference/ не трогается;
  сервер Go запущен с LLM и эмбеддингами из стаба `harness/scripted` (рулбук `mcp.py`, провайдер `openai` + base URL,
  02 §8), env фиксируется в `scripts/p5/mcp-e2e.env`; тот же прогон на Python — 4/4) → 4/4; system-тест 114 (стаб
  system-tests, env набора) → 4/4; smoke Claude Code
  (`claude mcp add --transport http hs http://127.0.0.1:$GO_PORT/mcp/<bank>/`, list + call) — вручную, MAC-ONLY,
  необязателен для ворот.

### 4.5 Трек D — system-tests, SDK, закрытие

**P5.30 — Cohere-совместимый реранкер и failover (если не сделан в фазе 3/4)** [P5.0] [CLOUD-OK, 1]
- Вход: 05 §5.2, §5.4; 13 §1.2 (`RERANKER_PROVIDER=siliconflow`, `RERANKER_SILICONFLOW_*`); phase-3 §1.2 (A7).
- Выход: `internal/rerank/cohere` (тело `/rerank`, `max_tokens_per_candidate`, нормализация оценок, ретраи с
  `RERANKER_MAX_RETRIES`), `MultiCrossEncoder` с хвостом `rrf` (`RERANKER_1_PROVIDER`); приём (и игнор) конфигурации
  `typesafe` для decision model.
- Проверка: тела запросов JCS-равны голденам Python (P0.12-досъёмка); system-тесты 19_reranker_failover и
  рангозависимые истории фазы 3 (02, 03, 04, 09) проходят там же, где на Python.
- Факт (2026-12-12): истории 02, 04, 07, 08, 19 читают `trace`, поэтому payload `trace=true` (долг P3-D15, §2 «Из
  фазы 3») перенесён здесь же; список — `harness/systest/p5-rerank.txt`, отчёт `docs/reports/phase-5/P5.30.md`.

**P5.31 — Прогон system-tests против Go и разметка области** [P5.22, P5.29, P5.30] [CLOUD-OK, 2]
- Вход: 13 §1.2–§1.6; baseline P0.18.
- Выход: `harness/systest/scope.yaml` — ключ = id собранного элемента pytest (nodeid, с параметрами), не функция;
  каждый из 501 элемента: `in_scope` или `out_of_scope` с причиной и ссылкой на D9/§1.2/строку P5-D/P2-DV.
  Стартовая разметка — файловая из §5 (13 §1.4), затем поэлементный разбор: 13 §1.4 прямо говорит, что файловые
  корзины неточны и реальный список даёт триаж. Множество `out_of_scope` замораживается до первого прогона Go:
  `harness/systest/scope.lock` (sha256 `scope.yaml`) коммитится вместе с отчётом ревью разметки
  `runs/p5/scope-review.md`; после этого элемент переводится в `out_of_scope` только новой строкой отклонения.
  `tools/systestcmp`, прогон `runs/systest-go.xml`, логи стаба Go
  `runs/systest-go-requests.jsonl.zst`, `runs/p5/systest-triage.md` (каждое расхождение → задача-исправление с
  владельцем-фазой или строка в `docs/deviations.md`).
- Проверка: `cd harness/systest && HINDSIGHT_SYSTEST_SERVER_CMD="$REPO/bin/hindsight-api"
  HINDSIGHT_SYSTEST_WORKER_CMD=<команда воркера фазы 4> uv run pytest tests -q --junitxml=../../runs/systest-go.xml`
  завершается; `go run ./tools/systestcmp --python baselines/python-1.3.0/systest.json --go runs/systest-go.xml
  --scope harness/systest/scope.yaml` печатает таблицу; критерий закрытия задачи — таблица и триаж готовы (ворота —
  P5.32).
- Факт (2026-12-13): набор тега v1.3.0 собирает 499 элементов, а не 501: 390 в области, 109 вне (P5-DV-22). Прогон —
  `scripts/p5/systest.sh`; `runs/` не коммитится, поэтому ревью и триаж лежат в `docs/reports/phase-5/P5.31-*.md`
  (копии в `runs/p5/`). 18 регрессий: 16 ждут P2.30b, 1 — P2.33, 1 (T3) чинит P5.32. До P2.30b и P2.33 G5.6 не
  станет зелёным.

**P5.32 — Цикл исправлений по system-tests** [P5.31] [CLOUD-OK, 3 — бюджет]
- Вход: `runs/p5/systest-triage.md`.
- Выход: исправления в пакетах фаз 1–5 (каждое с тестом-регрессией в пакете-владельце), повторные прогоны.
- Проверка: условие G5.6 выполнено; дифф логов стаба Python ↔ Go по историям фазы 5 (30–48, 54, 56, 64b, 114,
  116_page, 117) после UUID-меток пуст, кроме строк `docs/deviations.md`. Если бюджет 3 дня исчерпан, а G5.6 красный,
  фаза остаётся открытой, остаток — отдельными задачами P5.32.n с оценкой.
- Факт (2026-12-13): все 18 регрессий закрыты здесь. T1 и T2 — это объём P2.30b и P2.33, поэтому обе задачи фазы 2
  сделаны в составе P5.32. Дифф логов стаба — `scripts/p5/stublog_diff.py`: запросы Go сверяются с семью прогонами
  Python (H-60), `scripts/p5/systest.sh` запускает его на полном наборе. Отчёт — `docs/reports/phase-5/P5.32.md`.

**P5.33 — SDK-тесты против Go** [P5.31] [CLOUD-OK, 1.5]
- Вход: 13 §2 (live: py 43, ts ≈24, go 15, rust 1); 01 §5.
- Выход: рулбук `harness/scripted/rulebooks/sdk.py` (общие правила для extract/consolidate/reflect/closing/
  structured/trim); `scripts/p5/sdk.sh` поднимает сервер со стабом `harness/scripted` как живым апстримом LLM и
  эмбеддингов (без строгих кассет: живые тесты делают retain и сразу reflect при включённой автоконсолидации, и
  байты запросов зависят от таймингов, 06 §6.1 п.8, 14 §4.1) и гоняет 4 набора; список исключённых (KB: py 4, ts 4;
  вложения: py 1).
- Проверка: `scripts/p5/sdk.sh --server python` и `--server go` дают одинаковые множества `passed` по каждому
  языку; ожидаемо py 38, ts ≈20, go 15, rust 1 (точные числа фиксируются прогоном Python и становятся порогом).
- Факт (2026-12-13): прогон Python дал py 37, ts 23, go 15, rust 1 — порог в `baselines/python-1.3.0/sdk.json`
  (множества имён). KB-тестов в py 5, а не 4; исключённое — `scripts/p5/sdk.lst`, отличия стенда — H-58.

**P5.34 — Observation tree (если не сделан в фазе 4)** [P5.0] [CLOUD-OK, 1.5]
- Вход: 06 §4.4; 12 §1 (17064–17140).
- Выход: `internal/observationtree` (TF-IDF по сущностям, кластеры, `_ID_LIKE` сканером, tz банка), маршрут.
- Проверка: `go test -tags oracle ./internal/observationtree -run TestOracle -oracle.n=20000` — JSON дерева
  побайтно, float — с допуском 1e-12 отн.; system-тест 102 → 2/2.

**P5.35 — Ворота фазы и отчёт** [P5.14b, P5.15, P5.15m, P5.22, P5.29, P5.32, P5.33] [CLOUD-OK, 0.5]
- Выход: `scripts/gates/phase5.sh` (G5.1–G5.10), `runs/p5/gate-summary.json`, отчёт фазы (ворота, токены записи,
  список отклонений, оставшиеся кандидаты на исправление).
- Проверка: `scripts/gates/phase5.sh --twice` → код 0, `gate-summary.json` обоих прогонов равны.
- Факт (2026-12-13): здесь же написаны недостающие `scripts/p5/oracle.sh` (пакеты 5B и 5C; 5A — `phase5a.sh`) и
  `scripts/p5/prodmode.sh` (G5.11: 36 сценариев, M16 не идёт — H-61). Исключения инвариантов в G5.6 —
  `scripts/p5/invariants-python.accepted.tsv`, строки красные и на Python. Результат — `docs/reports/phase-5.md`.

### 4.6 Зависимости и параллельность

- Вход: P5.0 → P5.1, P5.2 (параллельно); P5.3 ждёт обе.
- Трек A: P5.3 → P5.8 и P5.3 → P5.10; P5.11 ждёт P5.10 и P5.16/P5.17 (MM и directives сценариев R02–R04, N02
  создаются через Go); P5.12 ждёт P5.8 и P5.11 → P5.13 (+P5.16) → P5.14 → P5.15 → P5.15m. P5.4 и P5.9 параллельно
  с P5.8. P5.14b — после P5.8 и P5.16, вне ворот 5A.
- Трек B: P5.4 → P5.5, P5.6; P5.2 → P5.7; (P5.4, P5.7) → P5.17; P5.16 с P5.0 — P5.16 и P5.17 идут первыми, потому что
  их ждёт трек A; P5.18 (ждёт P5.14) → P5.19 → P5.19b, P5.20; P5.21 → P5.22.
- Трек C: P5.0b → P5.23 → P5.24, P5.25 → P5.26 → P5.27 → P5.28 (обработчики против фейкового движка) → P5.29 (ждёт
  реальные reflect, MM, pages, directives, шаблоны: P5.14, P5.16, P5.19–P5.21).
- Трек D: P5.30 и P5.34 — с первого дня; P5.31 → P5.32 → P5.35; P5.33 после P5.31.
- Три сессии: A (критический путь), B (P5.16, P5.17 первыми, затем doc до встречи с A на P5.18), C (MCP P5.0b,
  P5.23–P5.28, затем P5.30, P5.34, P5.33-подготовка рулбука) — так сходится оценка ≈ 29–31 день в §3.1.

## 5. Ворота фазы

Фаза закрыта, когда `scripts/gates/phase5.sh --twice` завершается с кодом 0 в Linux-песочнице (публичные кассеты) и
на Mac с флагом `--private` (кассета N04 на банке `family`). Скрипт выполняет G5.1–G5.11, пишет
`runs/p5/gate-summary.json`, затем повторяет всё на чистой БД и сравнивает. Вехи 5A и 5B имеют собственные
подворота (`phase5a.sh` = G5.1–G5.3 для reflect + G5.10, суженная до `./internal/{llm,prompts,reflect,doc}/...` и
импортируемых ими пакетов; `phase5b.sh` = G5.4, G5.5 для MM/pages/directives/шаблонов + G5.9), чтобы 5A могла
закрыться раньше и открыть тень фазы 6 (Приложение A, A1).

| # | Что | Команда | Зелёный, если | Тип сравнения |
|---|---|---|---|---|
| G5.1 | Голдены промптов, схем инструментов, MCP-каталога | `go test ./internal/prompts/reflect/... ./internal/prompts/delta/... ./internal/llm/toolschema/... ./internal/mcp/catalog/... -run 'Golden\|Catalog' -count=1` | 100% случаев из `testdata/prompts/golden/**` (F.*, M.*), `prompts/reflect/tools/*.json`, `done` с алиасами и directives, `testdata/mcp/kb-off/**` (3 профиля) | точно: байты; MCP-каталог — разобранный JSON с упорядоченными массивами (P5-D1) |
| G5.2 | Дифференциальный фаззинг | `scripts/p5/oracle.sh` (все `TestOracle` пакетов фазы; N: 1e6 для `doc`, `present`; 2e5 для `mcp/args`; 1e5 для остальных; 5e4 для `banktemplate`) | 0 расхождений по каждому пакету; `ulp_allow.txt` фазы пуст | точно: байты строк, тексты/классы ошибок; float — побитно (observation tree — 1e-12 отн.) |
| G5.3 | Replay reflect | `scripts/p5/replay.sh R01..R21 S20 N02` (+ `N04` с `--private`) | для каждого: `misses.jsonl` пуст (каждый запрос к LLM и эмбеддингам Go = запрос Python после JCS и UUID-меток); дифф дампов пуст; ответы `POST /reflect` равны | запросы — точно; дампы — точно (кроме списков `volatile`/`excluded` P0.21); ответ — точно, `based_on` по 14 §8.4, тайминги маскируются (P5-D13) |
| G5.4 | Replay MM/pages/directives/шаблоны | `scripts/p5/replay.sh M01..M16 N03`; `scripts/p5/correction-classes.sh` | как G5.3 (промахи «по отклонению» не допускаются: каждый класс ошибки из кассет покрыт таблицей, §4.0); дампы `mental_models` (с векторами из кассеты), `mental_model_history`, `knowledge_pages`, `directives`, `async_operations` (+`result_metadata`), `banks.config` равны | точно; `list_operations` — группы равного `created_at` как мультимножества (12 §6.5) |
| G5.5 | HTTP-контракт маршрутов фазы | `tools/httpdiff --corpus testdata/http/{reflect,mental-models,pages,directives,templates,preview-reflect}.jsonl`; `tools/specdiff --routes phase5` | 0 различий в статусах, заголовках из allowlist, телах; наблюдённые ответы валидны по `openapi.json` и множество ключей = свойствам схемы | точно |
| G5.6 | System-tests | дважды: `cd harness/systest && HINDSIGHT_SYSTEST_SERVER_CMD=… uv run pytest tests -q --junitxml=../../runs/systest-go-{1,2}.xml`; затем `go run ./tools/systestcmp --python baselines/python-1.3.0/systest.json --go runs/systest-go-1.xml,runs/systest-go-2.xml --scope harness/systest/scope.yaml --strict` | `scope.yaml` (ключ — id собранного элемента) покрывает все 501 элемент; каждый `out_of_scope` ссылается на D9, §1.2 или строку P5-D/P2-DV; `sha256(scope.yaml)` = `scope.lock`, закоммиченному до первого прогона Go (ревью P5.31); фиксированного числа нет; для каждого элемента `in_scope`, прошедшего в обоих прогонах Python, Go прошёл в обоих своих прогонах | множества: `pass_py ∩ in_scope ⊆ pass_go₁ ∩ pass_go₂` |
| G5.7 | SDK-тесты | `scripts/p5/sdk.sh --server go` и `--server python` (стаб как живой апстрим, P5.33) | по каждому языку множество `passed` Go = множеству Python; Python-числа фиксированы в `baselines/python-1.3.0/sdk.json` | множества, по языкам |
| G5.8 | MCP | `tools/mcpdiff --corpus testdata/mcp/calls.yaml` и `--profile audit`; `pytest tests/test_mcp_e2e.py` (копия integration-tests, `HINDSIGHT_API_URL` → Go, стаб по `scripts/p5/mcp-e2e.env`); system-тест 114; `go test ./internal/mcp/...`; `scripts/p5/mcp-ported-count.sh` | 0 различий (правила P5.29), включая строки `audit_log` без `response.result`; e2e 4/4; 114 4/4; юнит-тесты зелёные; «перенесено + исключено = 376» | multi-текст — точно (байты); single — `structuredContent` глубокое равенство + текст побайтно; протокольные мелочи — разобранный JSON (P5-D1…D4) |
| G5.9 | Инварианты БД | шаг `invariants` после каждого шага G5.3–G5.4, после каждого прогона G5.6 (фазы 0–4 + `harness/sql/invariants/phase5.sql`) и набор `always` после каждого теста G5.6 через хук `HINDSIGHT_SYSTEST_INVARIANTS_CMD` (P0.18; `runs/systest-invariants.jsonl` пуст для тестов, у которых он пуст на Python) | 0 строк по каждому инварианту (семантические самоссылки — ровно одна на не-observation единицу, 17 F4); в воротах только инварианты, пустые на Python (`runs/p5/invariants-python.json`, P5.22) | точно |
| G5.10 | Сборка и гонки | `make lint && go test -race ./... -count=1` | всё зелёное | точно |
| G5.11 | Прод-режим (обычная конкурентность) | `scripts/p5/prodmode.sh R01..R21 M01..M16` — оба сервера, стаб `harness/scripted` с рулбуком сценария как живой апстрим (`hsreplay` pass-through, §4.0) | инварианты пусты; множество исходов операций (`async_operations.status`, `result_metadata.outcome`) Go = Python; мультимножество сработавших шагов стаба (якорь шага + имя инструмента) Go = Python; ключи запросов не сравниваются | множественно: исходы и шаги стаба, не порядок и не байты |

Стартовая разметка `out_of_scope` для G5.6 (файловая, 13 §1.4; файлы — `reference/hindsight-system-tests/tests/`;
числа — функции, ориентир, а не порог: параметризованные 41, 85, 65_provider_auth_rejection и др. дают больше
элементов, и поэлементный триаж P5.31 может добавить или убрать элементы до заморозки `scope.lock`):
- Python-классы расширений (24): 71_entity_tag_scope (6), 82_tag_scoped_access (6), 83 (1), 84 (1), 85 (1),
  34b_refresh_publication_rules (2), 95d (1), 95b (1), 98_bank_llm_routing (4), 99b_custom_llm_provider (1).
- Knowledge banks (26): 110 (11), 111 (7), 112 (1), 113 (4), 115_knowledge_bank_over_mcp (3).
- Вложения (17): 63 (1), 93 (13), 94 (3). Transfer (17): 52 (8), 53 (9). Reembed (1): 57.
- ONNX (2): 76, 77. Decision model / TypeSafe (26): 22_consolidation_triage (4), 47_decision_orchestrated_reflect (5),
  48_delta_gate (3), 70_typesafe_reranker (4), 73_decision_model_recall (10). Split embeddings (1): 78.
  ChatGPT (1): 65c.
- Мульти-LLM цепочка (1): 65d_unusable_reply_failover — сервер стартует с `LLM_STRATEGY={"mode":"failover"}` и
  `LLM_1_*`, а Go отклоняет эти env (D9, P2-DV-7); 13 §1.4 ошибочно числит его «в области».
- Anthropic WIF (1): 99_anthropic_workload_identity — ни одна фаза не портирует workload identity federation
  (P5-D16).

Итого стартовая разметка ≈ 117 функций вне области. В области — остальные ≈ 378 функций (13 §1.4 считал 380, включая
65d и 99); из них
непосредственно фазу 5 проверяют ≈110: 30 (7), 31 (8), 32 (6), 33 (3), 34 (3), 35 (11), 36 (5), 37 (3), 38 (5),
39 (2), 40 (6), 41 (4), 42 (6), 43 (6), 44 (5), 45_reflect_length_budget (4), 46 (2), 47_expanded (1),
47_reflect_disconnect (1), 48_reflect_native_tool_calls (2), 54 (11), 56 (1), 64b (1), 114 (4), 116_page_unsays (2),
117 (1). Падения остальных ≈270 — регрессии фаз 1–4, их чинит P5.32 в пакете-владельце.

Что не является воротами, но записывается: стоимость естественных кассет (`runs/p5/recording-cost.json`), время
прогона system-tests на Go и Python, smoke Claude Code по MCP.

## 6. Отклонения, которые фаза ожидает записать

### 6.1 Отклонения порта (строки `docs/deviations.md` до принятия ворот)

| id | Что отличается | Почему | Как ворота это учитывают | Заметка |
|---|---|---|---|---|
| P5-D1 | порядок ключей объекта инструмента в `tools/list` (go-sdk: `_meta, annotations, description, inputSchema, name, outputSchema`) | `Result` go-sdk нельзя заменить своим типом | сравнение разобранного JSON; внутренние `inputSchema` — исходные байты | 02 §9 п.3 |
| P5-D2 | capabilities: нет `experimental:{}`, `resources.subscribe:false`, `extensions` UI | поля go-sdk `omitempty` | `initialize` сравнивается без этих ключей | 02 §9 п.4 |
| P5-D3 | SSE-кадры: `\n` вместо `\r\n`, есть `id:` | реализация go-sdk | клиенты не различают; сравнение по разобранным JSON-RPC | 02 §9 п.6 |
| P5-D4 | список версий протокола, если go-sdk не позволяет повторить прод mcp 2.3.0 | ограничения SDK | проверяется P5.25; строка пишется только при несовпадении | 02 §9 п.5; 17 F1 |
| P5-D5 | тексты ошибок БД в `{"error": …}` (pgx против asyncpg) | разные драйверы | сравнивается наличие ключа `error` | 02 §6 |
| P5-D6 | тексты pydantic-ошибок в re-ask промптах delta ops и в 400 шаблонов — для классов, которых нет в таблице P5.5/P5.21 | pydantic не переносится | таблица обязана покрыть каждый класс, встречающийся в любой кассете или логе стаба (`correction-classes.sh`, §4.0) — иначе это промах replay, который ворота не принимают; строка допустима только для классов, отсутствующих во всех кассетах | 06 §12 R3; 09 §2.4, §6 п.14 |
| P5-D7 | 10 KB-инструментов скрыты, `/mcp/kb/{bank}/` не обслуживается | D9 | голдены сняты с `ENABLE_KB=false` | 02 §3 |
| P5-D8 | аудит MCP: `response.result` — компактный текст контента (≤4096), а не Python `repr(ToolResult)` | repr FastMCP не воспроизводим | сравнение строк аудита без этого поля | 02 §7a |
| P5-D9 | тексты ошибок валидации аргументов MCP (`isError: true`) | pydantic-специфичны, содержат версию pydantic | проверяется только `isError` | 02 §6 |
| P5-D10 | непереносимые MCP-юнит-тесты (KB, `MCP_EXTENSION`, `OperationValidator`) | вне области | отчёт P5.28 | 02 §8 |
| P5-D11 | decision model не портирован: delta gate, оркестрированный reflect, triage, typesafe-реранкер | прод `none` (17 F2) | 26 system-tests вне области; конфиг `typesafe` принимается и игнорируется | 06 §6.3, §8.2; 12 §2.5 |
| P5-D12 | не портированы мёртвые/неприменимые на PG части: `reflect/observations.py`, `DELTA_SYSTEM_PROMPT`, think-путь, индекс страниц вне PG, vchord `search_vector`, `hindsight-local-mcp` | недостижимы в 1.3.0 на Postgres | — | 06 §6.4; 09 §2.3; 12 §1; 02 §7 |
| P5-D13 | тайминги `tool_trace[].duration_ms/started_at_ms`, `llm_trace[]`, `reflect_response.duration_ms` | стеночные часы | маскируются в дампах и ответах | 06 §6.1 п.15; 12 §2.3 п.12 |
| P5-D14 | `MCP_EXTENSION`, `OPERATION_VALIDATOR_EXTENSION` и прочие `module:Class` → отказ старта | Python-плагины невозможны в Go | 24 system-tests вне области | 02 §5 п.4; 13 §1.4 |
| P5-D16 | Anthropic workload identity federation (`ANTHROPIC_FEDERATION_RULE_ID` и т.д.) не портирована | ни одна фаза её не берёт; прод — OpenRouter (17 F2) | system-тест 99 вне области | 13 §1.4 |
| P5-D15 | system-tests вне области порта (стартовая разметка §5, ≈117 функций; точное множество элементов — `scope.yaml` + `scope.lock`) | D9, D11 выше | `scope.yaml`, заморожен до прогона Go | 13 §1.4 |

### 6.2 Патчи референса (D5, только стенд)

Новых патчей фаза не планирует. Порядок `types=None` в MCP `recall` и HTTP recall зависит от `PYTHONHASHSEED`
(02 §3), он уже закреплён `PYTHONHASHSEED=0` стенда; Go берёт тот же порядок, что выбрала фаза 3. Если P5.1 покажет
недетерминизм Python в reflect (например, порядок результатов `asyncio.gather` в map-синтезе — по коду он по индексу,
06 §6.2), патч добавляется по правилу фазы 0 (доказательство прогоном `--without`).

### 6.3 Кандидаты на исправление (воспроизводятся как есть, список для пользователя; D12)

| id | Поведение оригинала | Риск | Заметка |
|---|---|---|---|
| F-P5-1 | `_upgrade_queued_refresh_to_full` — чтение-изменение-запись без блокировки: воркер может взять строку между чтением и записью, апгрейд до full теряется | редкий пропуск полного refresh | 12 §6.4 |
| F-P5-2 | гейт MCP в multi-режиме смотрит на банк сессии, а не на аргумент `bank_id` | инструмент, выключенный для банка сессии, недоступен для любого банка и наоборот | 02 §5 п.3 |
| F-P5-3 | `MCP_AUTH_TOKEN` сравнивается `!=`, не за постоянное время | тайминговая атака на токен (в проде токен не задан, 17 F2) | 02 §2 |
| F-P5-4 | `has_mental_models` считает все строки `mental_models` банка, включая страницы и чужие теги | лишний инструмент `search_mental_models` в промпте | 06 §6.1 п.10 |
| F-P5-5 | лимиты reflect (`max_iterations`, контекст, стена) читаются из глобального конфига, банковые переопределения игнорируются | неожиданность для пользователя | 06 §6.1 п.6, R6 |
| F-P5-6 | reflect по несуществующему банку создаёт банк (и применяет шаблон по умолчанию) | мусорные банки при опечатке | 11 §2.9 п.5 |
| F-P5-7 | `escape_for_prompt` + `.format` оставляет `{{x}}` удвоенным в роли F.FINAL_SYS | искажённая миссия в синтезе | 09 §6 п.2 |
| F-P5-8 | ветка `build_content_dict` для строковых `tags` мертва по MCP (pydantic отклоняет раньше) | нет | 02 §6 |
| F-P5-9 | **опровергнуто на Python (P5.22):** `_submit_async_operation` берёт строку банка `FOR NO KEY UPDATE` и для `dedupe_in_flight_payload_key`; 8 параллельных `POST …/refresh`, остановленных на этой блокировке, и 50 раундов без неё оставляют одну `pending`-строку. Две `pending`-строки одной MM дают другие пути: `POST …/operations/{id}/retry` и backoff повтора рядом с новым submit (FC5-1) | дублирующий refresh (исполнение сериализует `serialization_key`) | 12 §6.1; `tools/repro/r1_refresh_submits.py` |

Исправление любого пункта — только по решению пользователя и с новой строкой в `docs/deviations.md`.

## 7. Риски и запасные пути

| # | Риск | Вероятность / влияние | Признак | Запасной путь |
|---|---|---|---|---|
| 1 | Побайтная сборка запросов reflect: алиасы презентера, enum алиасов в `done`, хирургия схем инструментов, режимы `pyjson`, счётчик свежести, часы в промпте — любая мелочь даёт промах replay на каждом ходу | высокая / блокирует G5.3 | промахи с диффом в одном поле | голдены P0.11/P0.12 до кода; оракул презентера на последовательностях; сценарный апстрим даёт короткие воспроизводимые кассеты; дифф ближайшей записи из `hsreplay` (06 §12 R1; 09 §6) |
| 2 | Ветвистость refresh (5 исходов, 6 причин отката, редрафты, ретракции) и побайтность `canonical_document`: расхождение ветки молча меняет сохранённый контент и исход | высокая / G5.4 | разный `outcome` или контент в дампе | чистая `ExecuteRefresh` с таблицей исходов против Python на тех же фейках (P5.18); фаззинг structured doc 1e6 (P5.4); сценарий на каждую ветку (12 §12) |
| 3 | System-tests как ворота: их падения — часто регрессии фаз 1–4, тайминги стаба против быстрого Go-воркера, реранкер/typesafe-конфиг, прод-фриз Python сам что-то роняет (17 F1) | высокая / сроки | много красного в P5.31 | бюджет P5.32 и правило «открыто, пока не зелено»; сравнение только с множеством, прошедшим на Python; флейки — по двум прогонам; реранкер P5.30 раньше, в фазе 4 (Приложение A, A4) |
| 4 | fastmcp 4.2.6 / mcp 2.3.0 на проде вместо 3.4.11 / 1.30.0 из заметки 02: другие схемы, capabilities, версии протокола | средняя / G5.8 | P0.12 и P5.0b показывают дифф с `02-mcp-goldens` | голдены и краевые случаи только с прод-фриза (P5.0b — до P5.23); перенос юнит-тестов только тех, что зелёные на прод-фризе; несовпадения go-sdk — строки P5-D1…D4; если расхождений больше, чем закрывает middleware, — свой транспорт ≈700–900 строк, +2 дня (02 §9) |
| 5 | Динамическая схема `StructuredResponse` (pydantic `create_model` из схемы вызывающего) уходит в промпт soft-пути; генерация pydantic 2.14.4 не тривиальна | средняя / R13, M10, system-test 44 | оракул P5.13 находит расхождения на вложенных схемах | ограничить фаззинг типами, которые реально строит `_python_type_for` (6 веток); остаток — строка в deviations с примерами |
| 6 | Регулярки с lookaround и Unicode-семантикой Python (`_ALIAS_IN_TEXT_RE`, `_drop_ids_from_text`, `_ID_LIKE`) | средняя | оракул P5.6/P5.10 | ручные сканеры (06 §7.4), не regexp2 |
| 7 | Естественные кассеты reflect дороги (gpt-6-luna рассуждает, до 10 итераций, `max_completion_tokens` ≥ 16000) и требуют ключа | средняя / стоимость | `recording-cost.json` | основная масса путей — сценарный апстрим без ключей; естественных кассет 3 (N02–N04) |
| 8 | Отсутствие ключевых пакетов или точек расширения из фаз 2–4 (`call_with_tools` в MockLLM, интерфейс `refresh_mental_model` в диспетчере, обратный вызов стены, точка вызова в консолидации; сами обработчик и цепочка — P5.19/P5.19b) | средняя | P5.0 красный | задача остаётся открытой; дописывается в пакете-владельце с тестом; не обход |
| 9 | Заметки не прочитали построчно `promote_embedded_headings`, `document_from_sections`, `canonical_document`, `structured_document_from_stored` (06 §7.1) и слияние `based_on` (12 Q) | средняя | оракул краснеет | чтение кода — первый шаг P5.4/P5.18; оценка учитывает |

## 8. Вопросы к пользователю

Только то, что меняет работу; у каждого вопроса есть умолчание, по которому автономная сессия идёт без ответа.

1. **Порядок вех.** Reflect — на пути Hermes, но в проде 0 вызовов (17 F6); MM, pages, directives, шаблоны и MCP на
   прод-пути нет. Можно ли открыть тень фазы 6 после вехи 5A (reflect), а 5B/5C делать параллельно тени или после
   переключения? Умолчание: да, 5A → тень; 5B/5C параллельно; переключение плагина — только после полных ворот G5.
2. **MCP — точность провода.** Достаточно равенства разобранного JSON (go-sdk + middleware + отклонения P5-D1…D4),
   или нужен побайтный провод (свой транспорт, +≈800 строк, +2 агент-дня)? Умолчание: разобранный JSON.
3. **Пользуетесь ли MCP familyclaw** (например, Claude Code к `/mcp/`)? Если нет, веху 5C можно отложить за
   переключение; если да — какие клиенты, чтобы добавить их в smoke. Умолчание: делаем 5C в фазе 5, smoke Claude Code.
4. **Hermes 2.0.0.** Плагин 2.0.0 (reference) читает mental models и pages (`aget_mental_model`, `asearch_pages`,
   `aget_page`, `aget_page_tree`; 01 §5). Планируется ли переход? Если да, MM/pages попадают на прод-путь и в тень, а
   5B идёт до тени. Умолчание: остаёмся на 1.2.4.
5. **Decision model / TypeSafe не портируется** (26 system-tests вне области, P5-D11). Подтвердите. Умолчание: да.
6. **Кандидаты на исправление F-P5-1…F-P5-8** — какие исправлять в Go (каждое = строка отклонения). Умолчание:
   воспроизводить все.
7. **Бюджет на естественные кассеты** (N02–N04 на gpt-6-luna через OpenRouter, оценка — в
   `runs/p5/recording-cost.json` после первой записи). Умолчание: не более бюджета, установленного в фазе 0 (Q3
   фазы 0).

## 9. Стартовый промпт для автономной сессии

```
Ты ведёшь фазу 5 порта Hindsight 1.3.0 на Go (reflect, mental models, pages, directives, шаблоны банка, MCP).
План: docs/plan/phase-5-reflect-mm-pages-mcp.md — следуй ему; заметки docs/research/NN-*.md — источник истины
по поведению Python, цитируй их (заметка §). Начни с P5.0; если он красный — отчёт и стоп.
Правила: reference/ не трогать; эталон — работающий Python 1.3.0 на прод-фризе, а не документация; промпты и
голдены только из prompts/ и testdata/ (побайтно, не переписывать руками); JSON для промптов и MCP — только
internal/pyjson; часы и id — только internal/clock и internal/ids; все сортировки стабильные; lookaround — сканеры.
Любое расхождение с Python принимается только строкой в docs/deviations.md (id P5-Dn) до прохождения ворот;
находки в оригинале воспроизводятся и попадают в «кандидаты на исправление».
Одна задача = одна сессия; задача закрыта, когда её «Проверка» зелёная. Порядок — §4.6; вехи 5A → 5B → 5C,
5A можно закрыть раньше (phase5a.sh). Без ответа пользователя иди по умолчаниям §8 и записывай допущения в отчёт.
В конце фазы: scripts/gates/phase5.sh --twice, отчёт (ворота, токены и стоимость записи, отклонения, кандидаты на
исправление), затем стоп. Фаза, не прошедшая ворота, остаётся открытой.
```

## Приложение A. Решения к пересмотру (Decisions to revisit)

1. **A1 — D10 «prod-path first»: разбить фазу 5 на вехи и открыть тень после 5A.** Ворота брифа для фазы 5 («495
   system tests, SDK tests, MCP e2e») требуют всего: MM, pages, MCP, плюс регрессий фаз 1–4. Если тень фазы 6 ждёт
   эти ворота, прод-путь (retain, recall, консолидация, reflect) ждёт ≈5 недель работы, которая на прод не влияет
   (06 §9; 17 F2, F6). Предложение: подворота `phase5a.sh` (reflect) — вход в тень; полные ворота G5 — вход в
   переключение плагина. Reflect в проде не вызывался ни разу (17 F6), поэтому при желании даже 5A можно сдвинуть
   за тень recall/консолидации (вопрос 1 §8).
2. **A2 — «495 system tests» как ворота невыполнимы по построению.** ≈117 функций проверяют то, что D9 исключает,
   или Python-плагины (13 §1.4). Ворота сформулированы как множество: всё в области, что проходит на Python, проходит
   на Go (G5.6). Это та же граница, что в D9, а не ослабление.
3. **A3 — D4 «Go never re-derives schemas» требует трёх исключений.** (а) Схема `StructuredResponse` строится в
   runtime из `response_schema` вызывающего через pydantic `create_model` (reflect/agent.py:313–355) — заранее её не
   снять; (б) `_with_cited_handles` вписывает в схему `done` enum алиасов, выданных в этом reflect (06 §6.2);
   (в) `done` с directives вписывает нумерованные правила в описания (06 §8.1). Предложение: базовые схемы — golden
   (как D4), а эти три преобразования — Go-построители с упорядоченными структурами, доказанные оракулом (P5.8,
   P5.13), а не голденами.
4. **A4 — Реранкер для system-tests — в фазу 4, а не 5.** Phase-3 §1.2 отложила Cohere-совместимый реранкер до
   фазы 5 (A7 фазы 3), но system-tests гоняют `RERANKER_PROVIDER=siliconflow` всегда (13 §1.2), значит
   рангозависимые истории фаз 3–4 без него не проверить. P5.30 сформулирована как «если не сделано раньше»;
   предлагаю перенести её в фазу 4.
   *Решение README (общий план):* владелец остаётся P5.30; фаза 4 гоняет G4.7 на окружении с `RERANKER_PROVIDER=rrf`
   (DV4-15), перенос в фазу 4 — только если пользователь ответит «да» на вопрос о реранкере (README §4).
5. **A5 — D6: «сценарный апстрим» как штатный режим стенда.** Для путей reflect/refresh, которые реальная модель
   не выбирает по заказу (компакция, map/reduce, невалидные delta ops, пустой `done`), запись Python идёт против
   детерминированного стаба system-tests как апстрима `hsreplay` (§4.0). Это расширение D6, а не отклонение:
   кассеты — те же, проигрывание — то же строгое. Плюс: ключи не нужны, задачи CLOUD-OK. Минус: стаб отвечает
   неестественно, поэтому 3 естественные кассеты (N02–N04) остаются.
6. **A6 — Оценка фазы.** Бриф: 0.5–1 неделя; заметка 06: 3–4 недели; этот план: ≈61 агент-день, ≈20.8k строк
   production + ≈8.8k тестов, ≈6–6.5 календарных недель при трёх сессиях (§3.1). Если сроки важнее полноты,
   кандидаты на перенос за переключение: 5C-MCP целиком (P5.0b, P5.23–P5.29, ≈13 агент-дней), шаблоны банка (P5.21), observation tree
   (P5.34), перенос остатка MCP-юнит-тестов (P5.28).
7. **A7 — D9: MCP stateless.** 02 оставляет вопрос открытым; go-sdk даёт `Stateless` одной опцией, поэтому план
   поддерживает оба режима (P5.25) без отклонения. Пересмотреть, только если stateless окажется несовместим с
   middleware порядка `tools/list`.

## Ревью: принятые и отклонённые замечания

Номера — порядок замечаний в состязательном ревью (2026-12-03). Принято 16 из 16, отклонено 0.

| # | Замечание | Решение | Причина и что изменено |
|---|---|---|---|
| 1 | G5.6 невыполним: 115/380 по функциям при ключе по элементам, 65d требует мульти-LLM env, 99 условен, корзины файловые | принято | 13 §1.4 сам требует триажа, 65d стартует с `LLM_STRATEGY`/`LLM_1_*`, которые Go отклоняет (P2-DV-7). `scope.yaml` теперь по nodeid, замораживается `scope.lock` до прогона Go; фиксированных чисел в G5.6 нет; 65d и 99 вне области (P5-D16) |
| 2 | Трек 5A не самодостаточен: MM/directives/шаблон из трека B, нет зависимости от P5.1, неверный критический путь | принято | R02–R04, N02 создают MM и directives через Go. Добавлены зависимости P5.1 → P5.3/P5.11/P5.12, P5.16/P5.17 → P5.11, P5.16 → P5.13; шаблон по умолчанию из R20 перенесён в M14; 5A ≈ 22 агент-дня, путь пересчитан |
| 3 | `_trigger_mental_model_refreshes` никому не принадлежит | принято | phase-4 §1.2 явно отдаёт его фазе 5, заметки описывают функцию одной строкой. Новая задача P5.19b, предусловия §2 заменены на точки расширения фазы 4 |
| 4 | Обработчик refresh в воркере неполон (min-interval, ошибки, пауза, стена) | принято | 10 §2.20, §5.4–5.6 и 07 строка 354 подтверждают. P5.19 расширена, добавлен сценарий M16 и оракул `_resolve_min_refresh_interval` |
| 5 | G5.11 и SDK-ворота требуют строгого replay для зависящих от таймингов запросов | принято | 06 §6.1 п.8, 14 §4.1, бриф (prod-режим — только инварианты и множества). Профиль `prod` и SDK теперь работают со стабом как живым апстримом, сравниваются исходы и шаги стаба |
| 6 | P5-D6 несовместимо со строгим replay | принято | Тексты ошибок входят в ключ (09 §2.4). Обязательное покрытие классов из кассет (`correction-classes.sh`), тексты `JSONDecodeError` добавлены в P5.5, P5-D6 сужено до классов вне кассет |
| 7 | MCP-поведение снято на fastmcp 3.4.11, прод — 4.2.6 | принято | 02 (шапка) и 17 F1 подтверждают. Новая задача P5.0b: краевые случаи и юнит-тесты api-slim на venv прод-фриза до P5.23; P5.24–P5.28 опираются на неё |
| 8 | Механика `mcpdiff` и e2e не определена | принято | P5.29: копия БД из шаблона на сервер, воркер выключен, стаб для синхронных LLM-вызовов, общая разметка id, упорядоченный корпус, бэкенд и env для e2e и теста 114 |
| 9 | Оракул без хелперов ME; Python-таблица исходов refresh дорога | принято | 10 §6 перечисляет хелперы как цели фаззинга. Они добавлены в P5.2 и проверки P5.17–P5.20; таблица исходов P5.18 пишется в Go по 12 §2.3 п.11, паритет доказывают сценарии и `refresh-coverage.sh` (+0.5 дня) |
| 10 | Нет reflect prompt preview (DV-14) и проверки `response_schema` | принято | phase-1 DV-14, 11 §2.6, 01 §4.2. Новая задача P5.14b; `validate_response_schema` добавлен в P5.14 и корпус httpdiff |
| 11 | P5.11: нет эмбеддингов для новых запросов, смесь размерностей, pyoracle вне faketime | принято | Оракул идёт на снапшоте R02/R03 со стабом как источником эмбеддингов, под общим `FAKETIME` |
| 12 | Новые инварианты не проверены на Python | принято | 12 §6.1 и 17 F4 (только прод) подтверждают. P5.22 прогоняет инварианты на Python до включения в ворота; добавлен F-P5-9 |
| 13 | Сравнение текста SQL `list_directives` хрупко | принято | Цитата 12 §2.7 п.4 относится к `update_mental_model`, но принцип «текст SQL не сравнивается» в 12 общий. Заменено на сравнение списков id на засеянной БД |
| 14 | Уравнение подсчёта MCP-тестов противоречиво | принято | KB/extension вычитались дважды. Теперь «перенесено + исключено = 376» со счётчиками по классам причины |
| 15 | P5.15 смешивает CLOUD-OK и MAC-ONLY; `-race ./...` в 5A | принято | D11. Разбито на P5.15 (публичные кассеты) и P5.15m (N04, `--private`); race и lint для 5A сужены до пакетов вехи |
| 16 | Нет проверки строк аудита MCP | принято | 02 §10 п.4. Добавлен профиль `mcpdiff --profile audit` в P5.29 и G5.8 |

Итог после ревью: ≈61 агент-день последовательно (40 задач; ≈58 без условных P5.30, P5.34), критический путь
≈27 агент-дней, ≈6–6.5 календарных недель при трёх сессиях; веха 5A ≈22 агент-дня (путь ≈14.5). Код: ≈20.8k строк
production Go, ≈8.8k строк тестов, ≈0.8k строк Python-инструментов.
