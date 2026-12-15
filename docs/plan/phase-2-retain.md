# Фаза 2 — Retain (Hindsight 1.3.0 → Go)

Статус: план планировщика, 2026-12-03. Ссылки вида `04 §8.3` означают `docs/research/04-retain.md`, раздел 8.3;
`17 F4` означает факт F4 из `docs/research/17-prod-facts.md`.

## 1. Цель и граница фазы

Цель: Go-сервер записывает память (`POST /v1/default/banks/{bank_id}/memories`, sync и async, replace и append)
так, что после replay записанных ответов LLM и эмбеддингов канонический дамп БД совпадает с дампом Python 1.3.0
на всём корпусе фазы. Это прод-путь Hermes 1.2.4: retain async + append, `observation_scopes: "shared"`,
`event_date` со смещением (17 F5, 15 §6).

### 1.1 Входит

| Блок | Что именно | Заметки |
|---|---|---|
| Вход retain | HTTP-хендлер `POST …/memories` (валидаторы `MemoryItem`/`RetainRequest`, группировка по strategy, ответы и коды 400/409/422/503), `retain_batch_async`, сплиттер подпакетов `_iter_raw_sub_batches`, `_split_contents_into_async_children`, повтор при `ConcurrentAppendConflict` | 01 §4.1, §4.7; 10 §9; 12 §6.2 |
| Async retain | `submit_async_retain` (родитель `batch_retain` + дети `retain`, идемпотентный `operation_id`), **минимальный воркер** (см. 1.3), склейка append при захвате (`fold.py`) | 07 §2.2, §3.5–3.7, §4.4–4.5; 12 §6.2 |
| Чанкинг и токены | `iter_chunks`/`chunk_text` (кодовые точки, рекурсивный сплиттер, JSON-диалоги, JSONL), разбиение при `OutputTooLongError`, контекст соседей, `compute_chunk_hash`, `build_chunk_id`; токенизатор o200k_base из фазы 0 | 04 §3; 15 §1 |
| Извлечение фактов | все режимы (`concise` по умолчанию, `verbose`, `verbatim`, `custom`, `chunks` без LLM), causal on/off, optional dims, ISO-pattern, entity labels; soft-схема (текст схемы в system-промпте, `json_object`) и strict (`json_schema`); цикл повторов и re-ask (`_ENVELOPE_CORRECTION`, `_shape_repair_message`); lenient-парсинг ответа; временные смещения `i·0.01 s` | 04 §4; 09 §2.1, §3; 08 §2.3–2.4, §3.2, §8 |
| Провайдеры | обёртка `LLMProvider` (семафор с честной очередью, санитизация, re-ask), OpenAI-совместимый (openrouter, openai, groq, ollama `/v1`), Anthropic, Gemini, **MockLLM — точный порт**, `none`; эмбеддинги openai/openrouter (base64 float32, усечение по токенам, проверка размерности); `llm_requests` (трассировка вызовов) | 08 §2–5, §7, §9, §10 |
| Сущности | intake/нормализация, trigram-проба pg_trgm (≤200 кандидатов), скоринг `0.5·SequenceMatcher + 0.3·cooccurrence + 0.2·recency ≥ 0.6`, кластеризация внутри пакета, вставка/reassert, `unit_entities`, cooccurrence, сброс статистики после коммита | 04 §6 |
| Связи | temporal (соседи из БД + внутри пакета + cap 20), causal, semantic: финальный ANN-проход (top-20, ≥0.7) в стриминговом пути и ANN + внутрипакетная матрица в delta-пути; самосвязи semantic воспроизводятся (17 F4) | 04 §8 |
| Append и delta | append merge/CAS, stale-check, восстановление (recovery), позиционный diff чанков, metadata-only путь, `reprocess_document` | 04 §9 |
| Побочные записи | `documents`, `chunks`, `memory_units` (+`text_signals`, `search_vector`), `async_operations.result_metadata` (document_ids, facts_committed*, outcome, `document_events`), outbox-строка `retain.completed` в той же транзакции, задача `graph_maintenance` (relink + prune сущностей) | 04 §7, §8.6; 10 §6–7; 16 §5–6 |
| Memory defense | `parse_policy` (если не сделано в фазе 1), точка вызова `screen()` в пайплайне, regex-редактор (46 шаблонов, Luhn, UUID-guard), 422 `MemoryDefenseAllBlockedError` | 16 §8 |
| Сопутствующие эндпоинты | `POST …/prompts/preview` и `POST …/memories/dry-run-extract` — используют те же билдеры промптов и являются дешёвым источником голденов | 09 §1; 01 §3 |
| Переданное фазой 1 | `PATCH /memories/{id}` (`update_memory_unit`: edit/invalidate/reason/revert, резолюция сущностей вне транзакции, переэмбеддинг, SQL `apply_edit`) и маршрут `POST /documents/{id}/reprocess` (`content_dict` из `retain_params`, `submit_async_retain` с `force_reextract`) — задача P2.30b | 11 §2.5, §2.7; фаза 1 «Не входит» |
| Стартовые пробы | `verify_connection` («Say 'ok'») при `SKIP_LLM_VERIFICATION=false` и стартовая проба эмбеддингов `input:["test"]` — часть шага «старт сервера» в сравнении запросов | 09 §2.5 P.PROBE; фаза 0 C5 |

### 1.2 Не входит

- Консолидация и наблюдения (фаза 4). В записях фазы 2 автоконсолидация выключена профилем харнеса
  (`HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false`, `config.py:1070`); в фазе 4 тот же корпус перезаписывается
  с включённой консолидацией, ключи retain-запросов при этом не меняются (режим `replay-or-record`, 14 §7.5).
- Полноценный воркер: ретраи/defer, восстановление после падения, wall-clock потолки, резервные пулы кроме
  тривиального случая, планировщик (`MaintenanceLoop`), доставка вебхуков, cancel/retry API (фаза 4, 07 §4–§9).
- Recall (фаза 3): ANN в retain — только SQL построения связей.
- Batch API провайдеров (`retain_batch_enabled`, FX:3025–3615), вложения/плейсхолдеры, store-owned пути
  (~1000 строк ORC), Oracle, `"full"` entity lookup, мульти-LLM цепочки, расширения `fact_filter`/`llm_request`
  (04 §1, §12; 08 §6, §13; D9).
- Ollama native `/api/chat` (08 §3.3) — только `/v1` (решение по умолчанию, см. §6).
- `CoalescingEmbedder` не портируется (решение, §6 строка P2-DV-2).

### 1.3 Решение по воркеру: минимальный воркер нужен в фазе 2

Hermes пишет только async (`retain_async`, 17 §2), а дамп сравнивает `async_operations` целиком (14 §8.1).
Без воркера нельзя проверить ни прод-путь, ни append-fold, ни `graph_maintenance`, который retain ставит после
каждого replace/delta (04 §8.6). Поэтому фаза 2 строит подмножество `internal/queue` + `internal/worker`:
`_submit_async_operation` для `batch_retain`/`graph_maintenance`, SQL захвата **дословно** (общий пул с
ротацией банков, `bank_serialization_sql`, `key_serialization_sql`, `FOR UPDATE SKIP LOCKED`, два прохода на
схему), гидратация payload, fold при захвате, исполнение `retain`/`graph_maintenance`, терминальные UPDATE,
агрегация родителя, путь `failed` без ретраев (в exact-профиле `WORKER_MAX_RETRIES=0`, 14 §9). Код пишется
сразу в целевых пакетах фазы 4 (07 §14), фаза 4 его расширяет, а не переписывает.


## 2. Предусловия

Из фаз 0 и 1 (харнес и фундамент, D2/D4/D6):
1. `internal/pyfmt`, `internal/pyjson`, `internal/pyre`, `internal/tokenizer` (фаза 1, P1.1–P1.6) и `internal/clock` (фаза 0) (o200k_base,
   pkoukk/tiktoken-go с оффлайн-загрузчиком, усечение по границе символа как в toktok) — дифференциальный фаззинг
   против CPython с 0 расхождений (10 §14 п.1; 15 §1; 04 §3.1).
2. `hsreplay`, `hsdump`, `hsrun` и гейты H1–H9 зелёные (14 §12). В частности: H6 (10 прогонов Python replay
   одинаковы) проходит **на многочанковом документе**; выбрано и записано в `docs/deviations.md`, чем это
   достигнуто — задержкой ответов LLM в прокси или патчем референса «коммит в порядке чанков» (D5, 14 §13.1).
3. Референсный venv собран из прод-фриза (17 F1, Appendix A: pydantic 2.14.4, openai 3.60.0, toktok-rs 0.5.0,
   Python 3.12.3), а не из `uv.lock`. Все голдены схем и тел запросов фазы 2 генерируются в нём.
4. Извлечение промптов (09 §5.1): `prompts/retain/*.txt`, `manifest.yaml`, `manifest.lock.json` с sha256 и
   AST-проверкой полноты. Если фаза 0 сделала только механизм, наполнение retain-части — задача P2.4.
5. При `VECTOR_INDEX_MIN_ROWS=1000000000` Python не выходит рано: `per_bank_indexes_are_eager()` ложно, и
   `submit_async_vector_index_maintenance` на каждом retain планирует покрытие по каталогу
   (`memory_engine.py:24763+`), но строк `vector_index_maintenance` и индексов `idx_mu_emb_*` не создаёт (проверяется
   на Python-дампах фазы 0). Фаза 1 по DV-09 принимает 0 или ≥ 1e9 (при ≥ 1e9 per-bank индексов и
   `vector_index_maintenance` нет); P2.0 только проверяет это (см. P2.0), иначе Go не стартует ни в одном exact-гейте.
6. Артефакты фазы 0, которые фаза 2 расширяет, а не создаёт заново: корпус `corpus/{synthetic,locomo}` (S10–S20),
   записи `recordings/{synthetic,locomo}` (P0.19), реестр оракула `tools/pyoracle` (P0.13), матрица промптов
   `tools/prompts/render_goldens.py` (P0.11, ≈400 случаев), голдены схем `tools/schemas/dump_schemas.py` (P0.12),
   профили `harness/profiles/{exact,prod,exact-mock}.env`, лексические эмбеддинги `harness/devstub` (P0.5),
   патчи референса RP-1…RP-4 и кандидаты FC-1/FC-2 фазы 0.

Из фазы 1 (схема, API, банки, документы):
7. Бутстрап схемы, пул pgx с сеансовыми настройками (`jit=off`, `pg_trgm.similarity_threshold`, GUC
   `hindsight.embedding_model`, без кэша именованных выражений), `Tx.BeforeCommit`, savepoint-семантика
   (03 §6.2; 10 §8 п.5).
8. HTTP-каркас (роутер, биндер, 422 в форме FastAPI), банки и `_ensure_bank_exists`, resolver конфигурации
   банка, `GET` операций (Hermes опрашивает статус), чтение/удаление документов.
9. Движок-скелет `internal/engine` с инъекцией `clock.Clock` и `ids`.
10. Что фаза 1 уже построила и фаза 2 только расширяет: `internal/config` (разбор всех env, 1 800 строк) и
    `internal/configresolver` с `parse_policy`; `internal/operations` (агрегация родителя, тай-брейк
    `Counter.most_common`, `_submit_async_operation` с dedupe, постановка `graph_maintenance`);
    `internal/documents/history` (`DocumentEvent`, `append_operation_events`); `release_entity_postings`,
    `enqueue_relink_victims`, `enqueue_entity_prune_candidates` (фаза 1, P1.14, P1.15, операции, P1.25).

Внешние ресурсы: ключ OpenRouter для записи фикстур (на Mac или секретом в облаке, 14 §10); копия банка `family`
с familyclaw только для MAC-ONLY задач (не в git, `corpus/private/`).

### 2.1 Пути и команды харнеса (P2.0, 2026-12-07)

Артефакты фазы 2 живут в каталогах фаз 0/1; новых корневых каталогов нет.

| Артефакт фазы 2 | Путь (фазы 0/1) | Кто расширяет |
|---|---|---|
| корпус retain | `corpus/retain/*.yaml` рядом с `corpus/{synthetic,locomo,smoke}`; S10–S21q и L01 подключаются по имени (`--scenario S13`) | P2.1 |
| записи | `recordings/<corpus>/<scenario>/` (`--recordings recordings --corpus retain`), старт сервера — `recordings/<corpus>/_startup`; прогоны записи — `recordings/record-runs/` | P2.2, P2.34b |
| приватное | `corpus/private/family/`, `recordings/private/family/` (gitignored) | P2.3, P2.37 |
| оракул | `tools/pyoracle/server.py` + модули `ns_*.py` (реестр функций, клиент Go `internal/harness/oracle`) | P2.5 |
| промпты | `prompts/retain/*.txt`, `prompts/manifest.{yaml,lock.json}` (`tools/prompts/extract.py`); голдены рендеров `testdata/prompts/` (`tools/prompts/render_goldens.py`) | P2.4 |
| схемы | `testdata/schemas/` (`tools/schemas/dump_schemas.py`) | P2.4 |
| профили | `harness/profiles/exact-retain.env`, `exact-retain-mock.env` (= `exact.env`/`exact-mock.env` + `HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false` + `HSRUN_SQL_LOG=all`) | P2.0 |
| эмбеддинги без ключа | `harness/devstub/devstub.py` (апстрим по умолчанию для профилей с MockLLM) | — |
| LLM без ключа (D13) | `cmd/hsfakellm`, `internal/harness/fakellm`; профили `exact-fake.env` (= `exact-retain` + `HSRUN_UPSTREAM=fake`), `exact-fake-consolidation.env` (= `exact` + fake); `hsrun --upstream fake` поднимает его в процессе | P2.F |
| патчи референса | `harness/refpatch/NN-*.patch` + `applied.lock`, применяются к `.venv-ref` скриптом `scripts/harness/apply-refpatches.sh` (флага на прогон нет) | P2.23 (RP-5) |
| инварианты | `harness/sql/invariants/*.sql` (по файлу на запрос; заголовки `-- source/phase/severity/requires`) | P2.31, P2.35 |
| гейт-скрипты | `scripts/gate/` (в ранней редакции плана — `scripts/gates/`) | P2.35, P2.36, P2.39 |

Команды (в плане ниже уже подставлены):

| В плане было | Фактически |
|---|---|
| `hsrun python … --repeat N` | `hsrun repeat --server python --runs N --profile P --scenario S --out D` (пары прогонов сравниваются сами) |
| `hsrun python --mode record` | `hsrun run --server python --mode record --upstream <url> --recordings recordings --corpus retain …` |
| `hsrun compare --a python --b go …` | `hsrun repeat --server python --runs 2 … --out D/py` (контроль) + `hsrun run --server go … --out D/go` + `hsrun compare D/py/run-01/<s> D/go/<s>` |
| `--fixtures recordings/retain` | `--mode replay --recordings recordings --corpus retain` |
| `--python-patches RP-…` | нет флага: патчи в `.venv-ref`, `hsrun doctor` сверяет `applied.lock` |
| `hsrun lint corpus/retain` | `hsrun lint-corpus corpus/retain` |
| `hsrun invariants --sql …/phase2.sql` | шаг `invariants` сценария или `hsrun invariants --url … --phase after-quiescence --lazy-vector-indexes`; запросы — файлы в `harness/sql/invariants/` |
| `--normalize-times`, `--only-explicit-event-date` | флаги `hsrun run`/`repeat` (P2.38, H-62); `--metrics` нет: метрики считает `scripts/gate/phase2_prod_metrics.py` |
| `hsrun drive` | `hsrun drive --a python [--b go] --steps testdata/drive/<group>/<file>.json --profile exact-retain-mock [--out D]` (P2.21b; шаги и теги — `internal/retain/drivertest/steps.go`) |

Захват SQL: профиль с `HSRUN_SQL_LOG=all` запускает Postgres с `log_statement=all` (jsonlog через
logging collector, `log_parameter_max_length=-1`); соединение харнеса (`application_name=hsrun`) пишет маркер
`SELECT 'hsrun-step:<шаг>'` на каждой границе шага; после прогона `hsrun` пишет `<run>/sql.jsonl`: по строке на
выражение сервера `{step, session, sql, params}`, `sql` нормализован (пробелы схлопнуты, префикс
`statement:`/`execute <name>:` снят, схема → `<schema>`), выражения харнеса и других БД отброшены. `hsrun compare`
`sql.jsonl` пока не сравнивает: сравнение мультимножеств по шагам и фильтр выражений, число которых зависит от
тайминга (холостой опрос воркера `SELECT EXISTS(… status = 'pending' …)`, `set_config` при выдаче соединения из
пула, `jit`, интроспекция типов asyncpg), добавляет P2.31 (первая задача, проверяемая по `sql.jsonl`).


## 3. Пакеты Go и оценка строк

Оценки — production Go без тестов; источники в последнем столбце. Общие пакеты фаз 0–1 (`pyfmt`, `pyjson`,
`pyre`, `tokenizer` — фаза 1; `clock` — фаза 0) не учтены.

| Пакет | Ответственность | Python-источники | Go LOC | Основание |
|---|---|---|---|---|
| `internal/difflib` | `SequenceMatcher.ratio()` с autojunk и правилами `find_longest_match` | CPython difflib | 300 | 04 §12 |
| `internal/retain/chunking` | `iter_chunks`, рекурсивный сплиттер, JSON/JSONL, соседи, split при overflow, hash/id чанка | FX:335–381, 783–1001, 1893; chunk_ids.py | 600 | 04 §12 |
| `internal/retain/split` | `_iter_raw_sub_batches`, pack/span/rejoin, `ScreenedDocumentBody`, async children | ME:1430–1688 | 500 | 10 §12 |
| `internal/retain/fold` | `plan_retain_fold`, `max_fold_peers_for_retry`, merge | fold.py | 180 | 04 §12 |
| `internal/prompts/retain` | system-промпт (режим × causal × optdims × labels × язык), user-сообщение, миссия, соседи, напоминания, re-ask тексты | FX:1060–2127, prompt_utils.py | 550 | 09 §7 |
| `internal/retain/extract` | вызов LLM на чанк, цикл повторов/re-ask, auto-split, lenient-парсинг, temporal inference, causal, смещения, verbatim/chunks, labels | FX (без Batch API), entity_labels.py | 1 750 | 04 §12 (2 300 минус промпты, вынесенные в строку выше) |
| `internal/retain/embed` | augmented text, усечение, батчи без коалесцера, валидация, кодирование pgvector | embedding_processing.py, embedding_utils.py, types.py:80 | 400 | 04 §12 (450 − коалесцер) |
| `internal/retain/entities` | intake, trigram-проба, скоринг, кластеризация, create/reassert SQL, `unit_entities`, статистика | entity_processing.py, pg/entity_resolver.py, trigram.py | 1 300 | 04 §12 |
| `internal/retain/links` | temporal (БД + пакет + cap), ANN SQL, внутрипакетная semantic, causal, упорядоченная вставка | pg/links.py, link_creation.py, causal_links.py | 800 | 04 §12 |
| `internal/retain/store` | документ (lock/upsert/replace/recovery), чанки, факты (`text_signals`, `search_vector`), вызовы примитивов relink/prune фазы 1, чекпойнты операции | pg/retain.py, pg/writes.py, fact_storage.py, chunk_storage.py | 700 | 04 §12 (900) минус `release_entity_postings`/enqueue из фазы 1 (P1.25) |
| `internal/retain/pipeline` | `retain_batch`: contents, retain_params, группы документов, effective doc id, append/CAS, stale-check, стриминг в порядке чанков, Phase 1/2, финальный ANN, события документа | ORC (без store-owned/Oracle), types.py, memory_budget.py | 1 800 | 04 §12 |
| `internal/retain/delta` | diff чанков, delta-пакеты, metadata-only, перепроверка свежести | ORC:4030–4920 | 700 | 04 §12 |
| `internal/retain/entry` | `retain_batch_async`, цикл исполнения подпакетов, append-retry, outcome, пост-ретейн постановка задач | ME:7123–8490 | 800 | 10 §12 |
| `internal/graphmaint` | задача `graph_maintenance`: relink pass + entity prune pass + hand-off | graph_maintenance.py, pg/graph.py | 550 | 16 §6 (250) + relink ≈300 (04 §8.6, pg/graph.py:647–730) |
| `internal/llm` (+`semaphore`) | интерфейс, ошибки, обёртка, санитизация, re-ask, честный семафор | llm_wrapper.py, _cross_loop.py, llm_interface.py | 1 350 | 08 §16 |
| `internal/llm/openaicompat` | тело запроса, заголовки, ретраи, rate-limit, reasoning/fences, OpenRouter routing, `verify_connection` | openai_compatible_llm.py и спутники | 1 450 | 08 §16; 09 §2.5 P.PROBE |
| `internal/llm/mock` | MockLLM, точный порт | mock_llm.py | 350 | 08 §7, §16 |
| `internal/llm/jsonschema` | strict/provider преобразования, golden-схемы, динамические варианты | structured_output.py | 700 | 08 §8, §16 |
| `internal/llm/jsonparse` | fences, экранирование управляющих, порт json_repair | llm_wrapper.py:358–474 | 500 | 08 §16 |
| `internal/llm/anthropic` | Messages API без SDK | anthropic_llm.py | 600 | 08 §4, §16 |
| `internal/llm/gemini` | generateContent, преобразование схемы, safety | gemini_llm.py | 800 | 08 §5, §16 |
| `internal/embeddings` | openai/openrouter (URL, заголовки, `provider_name`, `embedding_model_id()`), base64 float32, батчи, усечение, стартовая и health-проба | embeddings.py (openai), embedding_utils.py | 650 | 08 §9, §16; 12 (GUC) |
| `internal/llmtrace` | контекст трассировки, буферизованная запись `llm_requests` | llm_trace.py | 600 | 08 §10, §16 |
| `internal/config` (расширение) | проверки и производные значения LLM/эмбеддингов/retain-ручек поверх разбора фазы 1 | config.py | 150 | фаза 1 P1.14 уже разбирает все env (1 800) |
| `internal/operations` (расширение) | guarded complete/failed, `fail_on_extraction_errors`, outcome/progress metadata | ME:5839–6423, operation_metadata.py | 250 | 10 §12 (550) минус агрегация и submit фазы 1 |
| `internal/webhooks/outbox` | `fire_event_with_conn` для `retain.completed` (доставка — фаза 4) | webhooks/manager.py, ME:5631–5716 | 150 | 07 §2.3; 10 §7 |
| `internal/queue` + `internal/worker` (подмножество) | submit, claim SQL, предикаты сериализации, poller-минимум, терминальные записи, родитель | ops_postgresql.py, ops.py, poller.py | 1 200 | 07 §14 (≈2 700 на эти два пакета; берём ≈45%) |
| `internal/memorydefense` | `parse_policy`, regex-редактор, Luhn, UUID-guard | memory_defense.py, builtin/memory_defense_regex.py | 300 | 16 §8 |
| `internal/httpapi/handlers` (retain) | `POST /memories`, `prompts/preview`, `dry-run-extract`, `PATCH /memories/{id}`, `POST /documents/{id}/reprocess` | http.py:9749–10054, 5298–5400 | 700 | 01 §4.7 (доля 4 500); 11 §2.7 (reprocess ≈250) |
| `internal/memories/curation` | `update_memory_unit` (edit/invalidate/reason/revert), резолюция сущностей вне транзакции, переэмбеддинг, `apply_edit` | ME (11 §2.5), pg/writes.py | 450 | 11 §2.5 |
| **Итого production** | | | **≈ 21 100** | сумма строк таблицы (прежний итог 21 300 был арифметически занижен: строки давали 21 750) |
| Тесты Go | голдены, фазз-драйверы, rapid, интеграционные с PG | | ≈ 9 500 | 04 §12 (6 000) + 08 (≈2 500 доля) + 10 §12 (≈1 000 доля) |
| Python-инструменты | retain-цели в реестре `tools/pyoracle`, драйвер движка, расширение `render_goldens.py`/`dump_schemas.py` фазы 0 | `tools/pyoracle/**`, `tools/prompts/`, `tools/schemas/` | ≈ 1 000 | механизмы фазы 0 (P0.11–P0.13) переиспользуются |

### 3.1 Переоценка трудозатрат

Исходный документ: фаза 2 = 1.5–2 недели. Это совместимо только с ≈10k строк — оценкой одной заметки 04
(10 480, включая общие pycompat/tokenizer). По заметкам объём фазы вдвое больше:

- провайдеры, схемы, MockLLM, трассировка, пробы: ≈ 7 300 (08 §16, доля фазы 2; конфиг — в фазе 1);
- вход retain, сплиттер, расширение операций, outbox, curation и reprocess: ≈ 3 000 (10 §12, 11 §2.5, §2.7);
- минимальный воркер и `graph_maintenance`: ≈ 1 750 (07 §14, 16 §6);
- собственно retain без общих пакетов: ≈ 8 800 (04 §12 минус примитивы фазы 1).

Сумма задач раздела 4: **≈ 59 агент-дней последовательно** (46 задач по 0.5–2 дня; после ревью: +драйвер движка,
+curation/reprocess, +fault-сценарии, +пробы, P2.27 и P2.36 разбиты; −≈3 дня за счёт переиспользования артефактов
фаз 0 и 1). Треки A (данные и голдены), B (провайдеры), C (чистые функции) не зависят друг от друга, и все задачи,
кроме записи фикстур и приватного корпуса, — CLOUD-OK. Критический путь (P2.0 → P2.4 → P2.7 → P2.9 → P2.25 →
P2.26 → P2.27a → P2.27b → P2.27c → P2.29 → P2.30 → P2.31 → P2.32 → P2.36 → P2.38 → P2.39) ≈ **20.5 агент-дня**;
P2.28 (delta) идёт параллельно с P2.29–P2.32 и входит в зависимости P2.36. При трёх параллельных сессиях с учётом
очереди задач ≈ 23–25, то есть **≈ 5 календарных недель** (если агент-день ≈ календарный день одной сессии).
Исходные 1.5–2 недели занижены в 2.5 раза. Сократить можно отказом от Anthropic/Gemini, labels и не-concise
режимов до фазы 6 (P2.13, P2.14, P2.34 и часть P2.4/P2.7: ≈ −6 агент-дней последовательно, ≈ −1 день критического
пути; см. Decisions to revisit).


## 4. Задачи

Формат: **id — название** [CLOUD-OK|MAC-ONLY, оценка в агент-днях]. Вход → выход → проверка. Зависимости в
квадратных скобках после названия. Команды проверки предполагают инструменты фазы 0 (`hsrun`, `hsdump`,
`hsreplay`, оракул `tools/pyoracle`); если имена подкоманд другие, P2.0 правит их в этом файле до начала работы.
Проверка задачи использует только то, что даёт она сама или её зависимости: до HTTP-хендлера (P2.30) и воркера
(P2.31) end-to-end проверки идут через драйвер движка P2.21b, а не через гейты §5.

Общее правило всех задач: любая сортировка стабильная и с тем же ключом, что в Python; итерация по map не влияет
на вывод/SQL/промпты; `time.Now` запрещён вне `internal/clock` (14 §11). SQL-тексты переносятся дословно.
Python-тексты SQL нельзя получить статическим рендером (f-строки с `fq_table`, условные куски, 04 §7–§8,
ME:23777), поэтому golden SQL снимается в рантайме: Postgres харнеса работает с `log_statement=all`, `hsrun`
собирает исполненные выражения по шагам сценария (нормализация: схлопнуть пробелы, убрать префикс
`execute <name>:`, имя схемы → `<schema>`), и для каждого шага мультимножество текстов Go равно Python (часть G2.4).

### Трек 0 — вход в фазу

**P2.0 — Проверка предусловий, закрепление команд и путей** [—] [CLOUD-OK, 1]
- Вход: §2 этого файла, `docs/deviations.md`, отчёты фаз 0 и 1, их реестры артефактов и id.
- Выход: в §5 подставлены фактические имена подкоманд харнеса; таблица соответствия артефактов фазы 2 путям
  фаз 0/1 (корпус `corpus/`, записи `recordings/`, оракул `tools/pyoracle`, голдены `tools/prompts`/`tools/schemas`,
  профили `harness/profiles/`) — новые каталоги не заводятся; в `docs/deviations.md` есть строка о способе
  детерминизации стримингового retain (задержка или RP-2); профиль `harness/profiles/exact-retain.env` =
  `exact.env` + `HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false`; профиль `exact-retain-mock.env` = `exact-mock.env`
  + то же; сверка DV-09 фазы 1 (уже исправлена там): `VECTOR_INDEX_MIN_ROWS` принимается при 0 или ≥ 1e9, при ≥ 1e9 Go не
  создаёт per-bank индексы и не ставит `vector_index_maintenance` (без отдельного отклонения фазы 2);
  захват SQL (`log_statement=all`) в `hsrun` по шагам.
- Проверка: `hsrun repeat --server python --profile exact-retain --scenario S13 --runs 3 --out runs/p2.0/s13`
  даёт 3 идентичных дампа; Go-бинарь стартует с `exact-retain.env`, после retain-сценария на Python и на Go
  `SELECT count(*) FROM pg_indexes WHERE indexname LIKE 'idx_mu_emb_%'` = 0 и строк `vector_index_maintenance` нет;
  `hsrun` пишет `sql.jsonl` по шагам; `go test ./internal/pyfmt/... ./internal/pyjson/... ./internal/tokenizer/...`
  зелёный.

### Трек A — корпус, фикстуры, голдены (без серверного Go)

**P2.F — Тестирование без LLM: `hsfakellm`** [P2.0] [CLOUD-OK, 1] (добавлена 2026-12-07, решение D13)
- Выход: `cmd/hsfakellm` + `internal/harness/fakellm` (OpenAI-совместимые `/v1/chat/completions` и
  `/v1/embeddings`, детерминированные; извлечение фактов, консолидация, dedup, проба, минимальный ответ по схеме
  для остального; сбои маркером/заголовком/флагом; эмбеддинги devstub побайтно); профили `exact-fake.env`,
  `exact-fake-consolidation.env`; `hsrun --upstream fake`; D13 в README §3; правки P2.2, P2.3, P2.34, P2.34b, P2.36
  и P3.7b/P3.8.
- Проверка: `go test ./internal/harness/fakellm/` (детерминизм на всех записанных запросах фазы 0, все golden-схемы,
  каждый режим сбоя, побайтное равенство с devstub); 3 сценария фазы 0 записаны Python против fake и дважды
  воспроизведены на свежих БД: 0 промахов, дампы идентичны. Отчёт `docs/reports/phase-2/P2.F.md`.

**P2.1 — Корпус сценариев retain** [P2.0] [CLOUD-OK, 1]
- Вход: 04 §13 п.3, 14 §9 (правила корпуса: один документ на вызов в exact-гейтах, всегда `event_date`, нет
  дублирующихся текстов), 17 F5 (форма запросов Hermes).
- Выход: `corpus/retain/*.yaml` (синтетика en/ru/de, коммитится; сценарии фазы 0 S10–S19 не дублируются, а
  подключаются по ссылке): короткий текст; >3000 символов;
  >10 000 токенов (подпакеты, `full_document_body`); JSON-диалог; JSONL; multi-item без id и со смешанными id;
  append ×1, ×N со склейкой (тег `fold`, шаги ниже), append JSON-массивов; append без тегов к документу с тегами
  (`_carry_document_tags_onto_appends`); повтор идентичного тела (recovery);
  правка хвоста (delta); вставка в начало (все чанки changed); укорочение (removed); только метаданные/теги;
  `reprocess_document`; сущности (resolve=false, одна сущность под несколькими именами в одном и в разных
  retain, «John Smith»/«Jane Smith», «Room 101»/«Room 102», турецкое İ, имя >512 символов); даты (нет / null /
  наивная / со смещением `+01:00`, ru/de относительные даты в тексте); теги, `observation_scopes` (все 5 форм),
  metadata с нестроковыми значениями; Hermes-форма (`retain_async`, `update_mode: append`,
  `observation_scopes: "shared"`, строковая metadata). Плюс срез LoCoMo из
  `tests/fixtures/locomo_conversation_sample.json` (13 §7).
  Сценарии с тегом `fold` детерминированы так: `restart_server` с `HINDSIGHT_API_WORKER_ENABLED=false` (config.py:1151)
  → N append-запросов → `wait_quiescent` → `restart_server` с `WORKER_ENABLED=true` → `wait_quiescent` → `dump`;
  иначе число склеенных пиров зависит от того, сколько append успело прийти до следующего тика опроса (07 §3.7).
  Семейство `webhook` (тег `webhook`): `HINDSIGHT_API_WEBHOOK_URL=<приёмник hsrun>`,
  `HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS=127.0.0.1` (14 §7.1), sync retain (`async:false`) при `WORKER_ENABLED=false`
  на всём сценарии: outbox-строки `retain.completed` (вкл. delta — FC-3 — и `memory_defense.triggered`) остаются
  `pending` и сравниваются в дампе; async-доставка — фаза 4.
- Проверка: `hsrun lint-corpus corpus/retain` (схема YAML, правила корпуса; сценарий с тегом `fold` обязан иметь шаги
  выше; `webhook` — профиль с `WORKER_ENABLED=false`; запрет имён сущностей с совпадающими lower-триграммными
  множествами в одном банке, кроме сценариев с тегом `entity-tie`); число новых сценариев ≥ 40.

**P2.2 — Запись фикстур синтетики и LoCoMo** [P2.1, P2.F] [CLOUD-OK (D13: без ключа), 1]
- Вход: P2.1; апстрим — `hsfakellm` (D13, P2.F): Python пишет через настоящий провайдер openrouter
  (OpenAICompatibleLLM) профилем `exact-fake` (= `exact-retain` + `HSRUN_UPSTREAM=fake`), эмбеддинги — devstub
  из того же `hsfakellm`. Сценарии фазы 0 (S10–S21q, L01), уже записанные с настоящими ответами `gpt-6-luna`
  (`recordings/{synthetic,locomo}`), не перезаписываются: G2.4 идёт и на них.
- Выход: `recordings/retain/<scenario>/` (fake-записи, коммитятся; ключи — ключи `exact-retain`).
- Проверка: `hsrun run --server python --profile exact-fake --mode record --recordings recordings --corpus retain …`
  затем `hsrun repeat --server python --profile exact-fake --mode replay --runs 3 …`: 0 промахов, три дампа и
  множества запросов идентичны записи. Сценарии, которые не стабилизируются, помечаются и разбираются, а не
  исключаются молча.
- Отложено (необязательно, решение пользователя по бюджету): живая подтверждающая запись `gpt-6-luna` профилем
  `exact-retain` с `--budget-usd`; бюджет считается до старта по замерам P0.19.

**P2.3 — Приватный корпус `family`** [P2.1] [MAC-ONLY, 0.5]
- Вход: выгрузка P0.15 (`corpus/private/`), `task_payload` 8 дочерних операций `retain` банка `family`
  (17 §3.5–3.6: payload сохранён у всех). Анонимизация — по Q4 фазы 0 (по умолчанию нет).
- Выход: `corpus/private/family/` (gitignored) — сценарий «пересоздать банк»: 8 POST в порядке `created_at`
  дочерних операций, каждый с теми же items, `document_id`, `update_mode`, `event_date`, `observation_scopes`
  и metadata, что в `task_payload` (границы items и история append сохраняются); записи в
  `recordings/private/family/` — против `hsfakellm` профилем `exact-fake` (D13); настоящие ответы `family`
  остаются в записях фазы 0 (`recordings/private/family`, P0.15), живая перезапись отложена.
- Проверка: как в P2.2; до записи прогон на Python даёт 38 чанков (34 у seed-документа) и 1 append, как в 17 §3.5;
  `git check-ignore corpus/private/family` возвращает путь.
- Факт (2026-12-07): сценарий `corpus/private/family/F02-family-rebuild.yaml` (генератор
  `harness/familyclaw/rebuild_scenario.py` из архива `corpus/private/familyclaw-*.dump`; `event_date` из
  `task_payload` уходит в поле API `timestamp` — F01 фазы 0 слал `event_date`, и API его отбрасывал); записи —
  `--recordings recordings --corpus private/family/fake` (не пересекаются с `_startup` настоящих записей фазы 0);
  проверка сценария и дампов — `harness/familyclaw/check_rebuild.py`. Отчёт `docs/reports/phase-2/P2.3.md`.

**P2.4 — Голдены промптов, схем и тел запросов из Python (расширение P0.11/P0.12)** [P2.0] [CLOUD-OK, 1]
- Вход: 09 §5.1–5.2, 08 §8 и §14.3, 04 §4.2; venv из прод-фриза.
- Выход: `testdata/prompts/golden/<retain-builder>/*` (≈250 случаев: режим × causal × optdims × labels{none, enum,
  text, map, labels-only} × язык{нет, German} × миссия{нет, ASCII, `{x} {{y}}`, unicode} × event_date × metadata ×
  контекст × соседи); `testdata/schemas/*.json` (каждый вариант модели ответа: soft-текст `indent=2` и
  strict); тела запросов на провайдер (openrouter/openai/groq/ollama, anthropic, gemini-логический запрос) для
  extract, re-ask и стартовой пробы `verify_connection` («Say 'ok'»); запрос эмбеддингов провайдера `openrouter`
  (URL, заголовки, тело — через respx/httpx-мок, т.к. URL жёсткий и в харнесе не перенаправляется) и строка
  `embedding_model_id()` (значение GUC `hindsight.embedding_model`) для прод-env 17 §1 и для профиля харнеса;
  таблицы MockLLM. Новые случаи добавляются в `testdata/prompts/cases.jsonl` и реестр `dump_schemas.py` фазы 0,
  а не в отдельный генератор. SQL здесь не рендерится (см. общее правило: SQL снимается в рантайме).
- Проверка: `$REF_PY -I tools/prompts/render_goldens.py --check` и `$REF_PY -I tools/schemas/dump_schemas.py
  --check` — 0 изменений; отчёт покрытия фазы 0 показывает каждый retain-флаг в обоих значениях.

**P2.5 — Retain-цели в оракуле `tools/pyoracle`** [P2.0] [CLOUD-OK, 0.5]
- Вход: список функций 04 §11, 10 §15 п.1, 08 §14.3 п.6, 16 §8; протокол и реестр P0.13.
- Выход: retain-функции зарегистрированы в `tools/pyoracle` (по одной точке входа на функцию), семена в
  `testdata/oracle/seeds/`.
- Проверка: `$REF_PY -I tools/pyoracle/selftest.py` прогоняет все цели на 100 сид-входах; замер пропускной
  способности оракула (вызовов/с на цель) записан в отчёт — по нему задаётся бюджет G2.2.

### Трек B — провайдеры LLM и эмбеддингов

**P2.6 — Ядро `internal/llm`** [P2.0] [CLOUD-OK, 1.5]
- Вход: 08 §2.1–2.4, §2.7, §15; 16 §4 (`llm_interface.py`).
- Выход: интерфейс, `Result`, `TokenUsage` (сумма 5 полей), таксономия ошибок (`OutputTooLong`, `RateLimitReset`,
  `ContentPolicy`, `Auth`, retryable), значения по умолчанию ретраев, `sanitize_text/value` (вкл. одиночные
  суррогаты из `\udXXX`), `reask_messages`, честный семафор `_FairQueue` (tenant→bank→document, каждый 4-й
  ход — самый старый документ, фоновая полоса, передача разрешения).
- Проверка: `go test ./internal/llm/...`; фазз `sanitize` против оракула 1e6 итераций, 0 расхождений; тест
  семафора: порядок выдачи на сценариях из `_cross_loop` равен Python-таблице.

**P2.7 — `internal/llm/jsonschema`** [P2.4, P2.6] [CLOUD-OK, 1.5]
- Вход: 08 §8, §2.6; голдены P2.4.
- Выход: выбор golden-схемы по варианту; построители динамических вариантов (labels, optional dims, ISO pattern)
  на упорядоченных структурах; strict-преобразование; текст soft-схемы через `pyjson` `indent=2`.
- Проверка: `go test ./internal/llm/jsonschema/ -run Golden`: 100% вариантов побайтно равны.

**P2.8 — `internal/llm/jsonparse`** [P2.5, P2.6] [CLOUD-OK, 1.5]
- Вход: 08 §2.3 (`parse_llm_json`: fences → `json.loads` → экранирование управляющих → `json_repair`).
- Выход: парсер с тем же порядком попыток; порт json_repair (или адаптер к библиотеке + коррекции).
- Проверка: фазз против оракула на усечённом/обрамлённом/с управляющими символами JSON, 1e6 итераций, 0
  расхождений; при невозможности — строка в deviations с примерами (только путь последней попытки).

**P2.9 — `internal/llm/openaicompat`** [P2.4, P2.7, P2.8] [CLOUD-OK, 2]
- Вход: 08 §3 (порядок построения тела, reasoning-модели, `max_completion_tokens ≥ 16000`, soft/strict,
  `provider.require_parameters` для OpenRouter, `_ensure_json_word_in_user_message`), 16 §4 (cache affinity,
  transport).
- Выход: провайдер с ретраями (джиттер через инъектируемый RNG), разбором 429, `finish_reason`, удалением
  reasoning-тегов и fences; алиасы base URL для groq/ollama/openai; `verify_connection` («Say 'ok'») при старте,
  если `SKIP_LLM_VERIFICATION=false` (дефолт, config.py:1122), — для openai-совместимых, Anthropic и Gemini (тела
  по голденам P2.4; Anthropic/Gemini-варианты подключаются в P2.13/P2.14).
- Проверка: `go test ./internal/llm/openaicompat/ -run 'RequestGolden|ProbeGolden'`: тела запросов JCS-равны
  голденам P2.4 для всех сочетаний (provider × soft/strict × reasoning/не-reasoning × json-mode) и для пробы;
  таблица ретраев по кодам 401/403/429/400/5xx/таймаут совпадает с 08 §3.3.

**P2.10 — MockLLM, точный порт** [P2.4, P2.6] [CLOUD-OK, 1]
- Вход: 08 §7; 09 §4 (зависимость от байтов R.USER и C.FACTS).
- Выход: `internal/llm/mock` (лог вызовов, липкое исключение, приоритеты ответа, `_build_mock_facts` с
  Unicode-`\b`/`\s` и разбиением без lookbehind, `_build_mock_consolidation`, `call_with_tools` для полноты).
- Проверка: таблицы P2.4 — 100% совпадение; фазз `_build_mock_facts` против оракула 1e6, 0 расхождений.

**P2.11 — `internal/embeddings`** [P2.4, P2.6] [CLOUD-OK, 1.5]
- Вход: 08 §9; 04 §5.2; 14 §7.4; фаза 0 C5 (стартовая проба `input:["test"]`); 12 (`embedding_model_id()`).
- Выход: openai/openrouter (для openrouter — жёсткий URL, заголовки, `provider_name`), явный
  `encoding_format: "base64"`, декодирование float32 LE, батчи по `batch_size` (100) до 8 одновременных запросов,
  усечение до 8192 токенов кодировкой бэкенда (cl100k для известных моделей OpenAI, иначе o200k), проверка
  числа/размерности/конечности, стартовая проба размерности `["test"]`, отметка «бэкенд недоступен» и проба
  `["ping"]`; значение GUC `hindsight.embedding_model` из `embedding_model_id()`.
- Проверка: тела запросов (openai, openrouter, стартовая проба) JCS-равны голденам P2.4; GUC для прод-env 17 §1 и
  для профиля харнеса равен строке Python из P2.4; через `hsreplay` на записях фазы 0
  (`recordings/synthetic`, P0.19) векторы побитно равны записанным (sha256 little-endian float32); юнит-тест
  усечения против оракула.

**P2.12 — `internal/llmtrace`** [P2.6] [CLOUD-OK, 1]
- Вход: 08 §10; 14 §8.1 (`llm_requests` сравнивается мультимножеством редуцированных кортежей).
- Выход: контекст трассы, буферизованная вставка (0.5 s / 500 строк), `_safe_json(50000)`, `attach_memory_ids`.
- Проверка: интеграционный тест на PG: синтетические трассы (чат и эмбеддинги, ошибка, обрезка `_safe_json`)
  записываются строками, равными голдену, снятому с Python-функции записи через оракул. Сравнение с Python на
  реальном retain-сценарии — в проверке P2.27c (политика `llm_requests` из §5 G2.4).

**P2.13 — Провайдер Anthropic** [P2.7, P2.8] [CLOUD-OK, 1.5]
- Вход: 08 §4.
- Выход: Messages API на `net/http`, system-блоки с `cache_control`, soft-схема `json.dumps(schema, indent=2)`
  (ensure_ascii=True), strict `output_config` с удалением неподдерживаемых ключей, перманентный откат на soft.
- Проверка: тела запросов JCS-равны голденам P2.4 для extract и re-ask.

**P2.14 — Провайдер Gemini** [P2.7, P2.8] [CLOUD-OK, 1.5]
- Вход: 08 §5 (побайтное тело недостижимо — ключ по логическому запросу).
- Выход: generateContent, роль `model`, `response_mime_type`, преобразование схемы, safety settings из конфига
  банка; без CachedContent (16 §10).
- Проверка: логический запрос `{model, system_instruction, contents, generation_config}` равен голдену P2.4;
  строка отклонения P2-DV-12 записана.

### Трек C — чистые функции retain

**P2.15 — `internal/difflib`** [P2.5] [CLOUD-OK, 1]
- Вход: 04 §6.2 п.4 (autojunk при длине ≥200, тай-брейки `find_longest_match`).
- Проверка: фазз `ratio(a,b)` против оракула 1e6 итераций, 0 расхождений (сравнение float побитно); свойства
  rapid: `ratio ∈ [0,1]`, `ratio(a,a)=1`, `ratio("","")=1`.

**P2.16 — `internal/retain/chunking`** [P2.5] [CLOUD-OK, 2]
- Вход: 04 §3.3–3.5, §11; `tests/chunking_reference.py` (вендоренный оракул langchain, 13 §7).
- Выход: `IterChunks`, `ChunkText`, рекурсивный сплиттер, conversation/JSONL, `SplitChunkForOutputRetry`,
  `NeighbourContext`, `ComputeChunkHash`, `BuildChunkID`.
- Проверка: фазз против оракула 1e6 итераций на цель, 0 расхождений (строки с CJK, emoji/ZWJ, комбинирующими,
  NBSP, `\x1c-\x1f`, `\x85`, JSON с `NaN`/большими числами/дубликатами ключей); rapid: `ChunkText(c)==[c]` для
  каждого выданного чанка длиной ≤ max_chars и не JSON-массива; половины overflow-split склеиваются во вход.

**P2.17 — Сплиттер подпакетов и fold** [P2.16] [CLOUD-OK, 1.5]
- Вход: 10 §9.2–9.3; 07 §3.7; 04 §11 (fold).
- Выход: `internal/retain/split`, `internal/retain/fold`.
- Проверка: фазз `_iter_raw_sub_batches`, `iter_sub_batches`, `_split_contents_into_async_children`,
  `_pack_native_chunks`, `_span_of_native_chunks`, `_rejoin_native_chunks`, `plan_retain_fold` — 1e5 случаев
  каждая, 0 расхождений; свойства rapid из 10 §15 п.2.

**P2.18 — Промпты retain** [P2.4] [CLOUD-OK, 1.5]
- Вход: 09 §2.1, §3, §6 (асимметрия `str.format`/`escape_for_prompt`, пустые строки, `rstrip`); голдены P2.4.
- Выход: `internal/prompts/retain`: `BuildExtractionPromptAndSchema`, `BuildUserMessage`, миссия, соседи,
  напоминания, `ShapeRepairMessage`, `EnvelopeCorrection`.
- Проверка: `go test ./internal/prompts/retain/ -run Golden`: 100% случаев побайтно; фазз свободных слотов
  (миссия, инструкции, чанк, контекст, metadata) против Python render-сервера 1 час, 0 расхождений, включая класс
  ошибки (`KeyError`/`ValueError`).

**P2.19 — Разбор ответа извлечения** [P2.5] [CLOUD-OK, 2]
- Вход: 04 §4.2 (retry loop), §4.3, §4.4; FX:99, 142, 2332–2543, 3771–3837, 3875, 3931.
- Выход: `_coerce_fact_response`, lenient-парсинг (`get_value`, N/A, `str()` нестроковых значений),
  `_coerce_entity_strings`, `_infer_temporal_date`, `_convert_causal_relations` (вкл. причуду второй половины
  overflow-split), `_parse_datetime` (= `dateutil.isoparse`), `parse_datetime_flexible` (= `fromisoformat`),
  `_add_temporal_offsets` (half-even до µs), verbatim collapse, labels post-processing, режим `chunks`.
- Проверка: фазз каждой функции против оракула 1e6, 0 расхождений.

**P2.20 — Чистые части сущностей и эмбеддингов** [P2.15] [CLOUD-OK, 1.5]
- Вход: 04 §5.1, §6.1–6.2, §7.3 (`text_signals`), §11.
- Выход: `_normalize_entity_name`, `_prepare_entities_for_resolution`, `trigram_set`/similarity (семантика pg_trgm,
  Unicode `[^\W_]+`), `_numbers_in`/`_tokens_are_compatible`, скоринг одного упоминания (вынесенный в чистую
  функцию), `_find_intrabatch_similar_pairs` + `_cluster_new_entity_names`, `augment_texts_with_dates`,
  `text_signals`, `embedding_to_pgvector` (`%.9g`).
- Проверка: фазз против оракула 1e6 на цель, 0 расхождений; `tests/entity_resolution_cases.jsonl` (68 случаев)
  как таблица — 100%; rapid: similarity ∈ [0,1], `sim(a,a)=1` iff есть словарный символ, пары кластеризации
  равны перебору O(N²).

**P2.21 — Чистые части связей** [P2.5] [CLOUD-OK, 1]
- Вход: 04 §8.2–8.4; pg/links.py:55–160, 752–852, 979–1045.
- Выход: `_within_batch_temporal_links`, `_cap_links_per_unit`, `_lock_order_key`, построение causal-связей,
  `compute_semantic_links_within_batch` (float64, см. P2-DV-9).
- Проверка: фазз против оракула 1e6, 0 расхождений для temporal/cap/causal; для within-batch semantic — множества
  связей равны вне полосы `|sim − 0.7| ≤ 1e-5` и вне ничьих на границе top-k, веса в пределах 1e-5 (измерено в P2.21:
  float32 BLAS при 1536 измерениях расходится с float64 до 2.1e-6, 1e-6 недостижим); rapid:
  вес temporal ∈ [0.3,1], ≤20 исходящих после cap, нет самосвязей.

### Трек D — БД, пайплайн, вход, очередь

**P2.21b — Драйвер движка (Go и Python)** [P2.5] [CLOUD-OK, 1]
- Вход: 14 §11 (`hsrun`, `hsdump`), P0.13 (реестр `tools/pyoracle`), профили `exact-retain`/`exact-retain-mock`.
- Выход: Python-драйвер в реестре `tools/pyoracle` (`drivers/retain.py`): по JSON-файлу шагов вызывает на реальной
  БД store-хелперы `pg/*.py` в заданной последовательности, `EntityResolver` на заранее заданных фактах, SQL связей,
  `extract_facts_from_contents`, `orchestrator.retain_batch` и `retain_batch_async` с теми же аргументами, под
  MockLLM или через `hsreplay`, с лексическими эмбеддингами `harness/devstub`. Go-сторона
  `internal/retain/drivertest` исполняет тот же файл шагов против Go-функций по мере их появления. Обе стороны
  после шагов снимают `hsdump`, журнал запросов прокси и `sql.jsonl`. Команда:
  `hsrun drive --a python --b go --steps <file> --profile exact-retain-mock`.
- Проверка: самотест — один и тот же файл шагов дважды на Python даёт одинаковые дампы; на Go-стороне шаг с
  нереализованной функцией помечается `not_implemented`, а не пропускается.

**P2.22 — `internal/retain/store`** [P2.20, P2.21b] [CLOUD-OK, 1.5]
- Вход: 04 §7, 03 §6.2, 16 §6; примитивы фазы 1 (P1.25: `release_entity_postings`, relink/prune enqueue).
- Выход: SQL документа (lock/upsert/replace/recovery, `prior_dates`), чанков (upsert с guard по банку, load,
  cascade delete), фактов (`INSERT … SELECT unnest … RETURNING id`), вызов примитивов фазы 1 через
  `Tx.BeforeCommit`, чекпойнты `document_ids`/`facts_committed_document_ids`. `now()` остаётся в SQL (Postgres
  под libfaketime, 14 §6.1 #6/#8).
- Проверка: `hsrun drive` (P2.21b) на `testdata/drive/store/*.json` (фиксированные последовательности вызовов
  store): дамп `hsdump` и мультимножество SQL-текстов по шагам равны Python.

**P2.23 — Резолвер сущностей с БД** [P2.20, P2.22] [CLOUD-OK, 1.5]
- Вход: 04 §6.2 п.1–7.
- Выход: trigram-проба пакетами по 100 (вход отсортирован, хотя Python берёт порядок `set` — на результат не
  влияет, 04 §10 #13) с тай-брейком RP-5/P2-DV-15 (`LOWER(canonical_name), canonical_name` вместо `e.id`) в SQL
  и в выборе лучшего кандидата, выборка cooccurrence, скоринг, create-путь (`ORDER BY LOWER(name)`, `ON CONFLICT DO
  NOTHING`, `fetch_missing_entity_ids`), reassert, `unit_entities` в порядке `(unit_id, entity_id)`,
  `StatsAccumulator` на пакет вместо `id(current_task())`, `flush_pending_stats`.
- Проверка: интеграционный тест с 68 случаями `entity_resolution_cases.jsonl`, применёнными к реальной БД —
  100%; `hsrun drive` на 5 сценариях сущностей P2.1 с заранее заданными фактами (без LLM): дамп
  `entities`/`unit_entities`/`entity_cooccurrences` равен Python с RP-5; сценарий `entity-tie` (равные оценки
  кандидатов): результат Python-vs-Python без RP-5 — в отчёт, с RP-5 Go равен Python.

**P2.24 — Связи с БД** [P2.21, P2.22] [CLOUD-OK, 1]
- Вход: 04 §8.1–8.3; ops_postgresql.py:362–428, 1010–1065; pg/links.py:662–750.
- Выход: `fetch_temporal_neighbors` (дословно, без добавления tie-break, см. Decisions to revisit),
  ANN-запрос с `SET LOCAL` GUC, temp-таблицей и COPY, упорядоченная пакетная вставка по 5000.
- Проверка: `hsrun drive` на зафиксированном наборе строк: результат соседей и ANN равен Python-результату на
  той же БД (обе стороны выполняют свой SQL на одной копии), SQL-тексты по шагам равны.

**P2.25 — Оркестрация извлечения** [P2.9, P2.10, P2.11, P2.18, P2.19, P2.21b] [CLOUD-OK, 1.5]
- Вход: 04 §4.1–4.2, §2.5, §5.2.
- Выход: `ExtractFactsFromContents` (gather по контентам, первая ошибка по порядку контента; классификация
  ошибок 04 §4.1), вызов на чанк с `accept_reply`, re-ask, auto-split на `OutputTooLong` (обе половины
  параллельно, факты «первая половина, затем вторая»), `_extract_and_embed`, `_process_extracted_facts`,
  `_remap_causal_relations`.
- Проверка: `hsrun drive` шагом `extract_facts_from_contents` под `hsreplay` на записях фазы 0
  (`recordings/synthetic` S10–S13, P0.19): мультимножество запросов `(endpoint, key)` равно Python, извлечённые
  факты равны; под MockLLM таблицы извлечения совпадают. Полный набор P2.2 — в P2.36.

**P2.26 — Пайплайн `retain_batch`, часть 1: подготовка** [P2.22, P2.25] [CLOUD-OK, 1.5]
- Вход: 04 §2.1 п.1–11, §2.3, §2.2 (`_build_retain_params`), §9.2.
- Выход: `_build_contents`, retain_params/merged_tags, группы документов (последовательно, P2-DV-3),
  effective document id (вкл. восстановление из `result_metadata.document_ids`), append merge (`join_document_parts`,
  `merge_json_array_parts`, `assert_append_extends_stored_body`), stale-check, `force_reextract`.
- Проверка: фазз чистых частей (`_build_retain_params`, `_build_contents`, merge-функции) против оракула 1e5,
  0 расхождений; юнит-тесты stale-check на замороженных часах.

**P2.27a — `retain_batch`: транзакция Phase 2 и учёт документа** [P2.23, P2.24, P2.26] [CLOUD-OK, 1]
- Вход: 04 §2.2, §2.4 (Phase 2), §9.2 (CAS).
- Выход: Phase 2 в одной транзакции (lock документа, первая/последующие порции, `ConcurrentAppendConflict`,
  `pipeline_aborted` для replace), `_drop_committed_chunks`, fallback document tracking, recovery, outbox в
  последней транзакции или в fallback-транзакции.
- Проверка: `hsrun drive` с одним пакетом (однопакетные сценарии P2.1: короткий, recovery, append ×1) под
  MockLLM + devstub — дамп и SQL по шагам равны Python.

**P2.27b — `retain_batch`: стриминговый consumer** [P2.27a] [CLOUD-OK, 1]
- Вход: 04 §2.4, §10 #1, #12.
- Выход: producer (errgroup с семафором LLM) → consumer **в порядке `global_idx`**, пакеты ≤
  `retain_chunk_batch_size`, бюджет памяти (`estimate_chunk_bytes`), Phase 1 вне транзакции, отказ без коммита
  после ошибки любого чанка.
- Проверка: `hsrun drive` на многочанковых сценариях (>3000 символов, JSON-диалог, `retain_chunk_batch_size=2`
  ради нескольких пакетов) — дамп равен Python с RP-2; сценарий с ошибкой на чанке k (липкое исключение
  MockLLM) — после ошибки ни один пакет не закоммичен, как у Python.

**P2.27c — `retain_batch`: финальный ANN и чекпойнты** [P2.27b] [CLOUD-OK, 1]
- Вход: 04 §8.3 (финальный ANN), §2.4 (события документа, чекпойнты).
- Выход: финальный ANN (`_ANN_PARALLELISM=4`, в exact-профиле результат-множество одинаково), события документа,
  `facts_committed` чекпойнт, «все id на контент 0» (P2-FC-5).
- Проверка: `hsrun drive` шагом `retain_batch` на всех сценариях P2.1 без append/delta под MockLLM + devstub —
  пустой дифф (вкл. semantic-самосвязи FC-1 и `llm_requests` по политике G2.4); инварианты G2.5 пусты.

**P2.28 — Delta-путь** [P2.27c] [CLOUD-OK, 2]
- Вход: 04 §9.3; ORC:4030–4920.
- Выход: `_classify_chunk_diff`, metadata-only путь (с `retry_with_backoff` на deadlock), перепроверка
  свежести, delta-пакеты, Phase 1 с ANN (top-50), `delete_chunks_by_ids` каскад, outbox на каждом пакете
  (воспроизводится, P2-FC-3; повторные строки видны в семействе `webhook`).
- Проверка: `hsrun drive` (`retain_batch`, затем повторный `retain_batch`) на сценариях
  delta/recovery/metadata-only/prefix-insert/shrink под MockLLM + devstub — пустой дифф (semantic-связи по
  правилу P2-DV-9 в `tables.yaml`).

**P2.29 — Вход retain и операции** [P2.17, P2.27c] [CLOUD-OK, 1.5]
- Вход: 10 §9.1–9.4, §6, §7 (outbox `retain.completed`), 16 §5 (`operation_metadata`).
- Выход: `internal/retain/entry` (вкл. `_carry_document_tags_onto_appends`), расширение `internal/operations`
  фазы 1 (guarded complete/failed, `fail_on_extraction_errors` и `RetainExtractionErrors` →
  `extraction_errors_count`/`extraction_errors_sample` в `result_metadata`, progress, outcome),
  `internal/webhooks/outbox`; события документа через `internal/documents/history` фазы 1; пост-ретейн постановка
  `graph_maintenance` (+ консолидация при включённом флаге, сама задача — фаза 4; при выключенном флаге не
  ставится) и планирование vector-index maintenance без строк (§2 п.5).
- Проверка: интеграционные тесты lifecycle SQL из 10 §15 п.4 (все сочетания 2–3 детей) — дамп равен Python;
  `hsrun drive` шагом `retain_batch_async` на multi-item и >10k-токенных сценариях и на сценарии `webhook` — дамп
  (вкл. pending `webhook_delivery`) равен Python.

**P2.30 — HTTP и async-постановка** [P2.29] [CLOUD-OK, 1.5]
- Вход: 01 §4.1 (`MemoryItem`, `RetainRequest`, `RetainResponse`), §4.7 (хендлер), 12 §6.2
  (`submit_async_retain`), 07 §2.1–2.2.
- Выход: хендлер `POST …/memories` (sync через полосу admission `retain` и отмену по disconnect, async через
  `submit_async_retain`), идемпотентный `operation_id` (повтор → сохранённый результат, иной payload → 409),
  `POST …/prompts/preview` (ветка `operation=retain` в `internal/prompts/preview` на каркасе P1.31; ответы равны
  `testdata/golden/preview/` для retain), `POST …/memories/dry-run-extract` (флаг `ENABLE_DRY_RUN_EXTRACT`).
- Проверка: таблица валидации (timestamp-формы, `"unset"`, теги-строка, observation_scopes, operation_id в 4
  формах UUID) — ответы равны Python по статусу и телу (422 в форме FastAPI); `task_payload` дочерних операций
  равен Python в дампе; sync-сценарии G2.3 (без воркера) зелёные.
- Поправка (P2.30): рендерер retain живёт в `internal/retain/promptpreview` и регистрируется в каркасе
  `internal/prompts/preview` через `preview.Register` (каркас P1.31 так и задуман: рендеринг приходит из фаз,
  портирующих билдеры промптов). Sync-сценарии с шагом append (R19, R50) ставят `graph_maintenance` и без воркера
  не затихают: они проверяются в P2.32, не здесь (P2-DV-29).

**P2.30b — `PATCH /memories/{id}` и `POST /documents/{id}/reprocess`** [P2.23, P2.31] [CLOUD-OK, 1.5]
- Вход: 11 §2.5 (`update_memory_unit`: edit/invalidate/reason/revert, двухфазность, резолюция сущностей с
  автокоммитом вне транзакции, переэмбеддинг), 11 §2.7 (`reprocess_document`), открытый вопрос 11 о SQL
  `apply_edit` в `pg/writes.py` (прочитать до кода).
- Выход: `internal/memories/curation`, хендлеры двух маршрутов (снимают 501 фазы 1, её DV-15).
- Проверка: сценарии `corpus/retain/curation-*.yaml` — по одному на режим правки и на reprocess — в G2.3
  (MockLLM + devstub): ответы и дамп равны Python.
- Факт (2026-12-13): сделана в P5.32 (`docs/reports/phase-5/P5.32.md`); сценарии `corpus/retain/curation-*.yaml`.

**P2.31 — Минимальный воркер** [P2.30] [CLOUD-OK, 1.5]
- Вход: 07 §3.1–3.7, §4.4–4.5 (только успешный путь и `failed`), §14; 03 §6.2 (claim дословно); submit фазы 1.
- Выход: `internal/queue` (claim SQL общего пула и резервного пула консолидации, предикаты сериализации, fetch
  fold-пиров; submit с dedupe — из фазы 1), `internal/worker` (цикл: два прохода, слоты, гидратация
  `_retry_count`/`_operation_id`, fold, `_supersede_by_newer_retain_of_same_document` перед исполнением
  replace-retain (ME:4590, 23777; сценарий с ретраем — фаза 4), исполнение, терминальные UPDATE, родитель;
  `WORKER_ENABLED`). Явный список недоделанного для фазы 4 — в начале `internal/worker/doc.go`.
- Проверка: SQL захвата по шагам равен Python (`sql.jsonl`); G2.3 на async-сценариях (Hermes-форма, тег `fold`) —
  дамп `async_operations` равен; инварианты I1, I2, I5–I9 (07 §12) пусты. Async-сценарии с append, ставящие
  `graph_maintenance` (R13, R44), проверяются в P2.32, не здесь (P2-DV-32).

**P2.32 — Задача `graph_maintenance`** [P2.31] [CLOUD-OK, 1]
- Вход: 16 §6, 04 §8.6 (relink pass, pg/graph.py:647–730, 856–923).
- Выход: `internal/graphmaint` (relink до лимитов, prune сиротских сущностей и устаревших cooccurrence, hand-off
  при исчерпании бюджета 240 s, результат с ключами в порядке Python).
- Проверка: G2.3 на replace/delta сценариях: очереди пусты после затишья (политика drained-empty),
  `memory_links`/`entities`/`entity_cooccurrences` равны Python; в их числе sync-сценарии с append R19 и R50,
  перенесённые из проверки P2.30 (P2-DV-29), и async-сценарии R13 и R44 из проверки P2.31 (P2-DV-32).

**P2.33 — Memory defense** [P2.27c, P2.30] [CLOUD-OK, 1.5]
- Вход: 16 §8; 01 §4.7 п.6 (422 с dict-detail).
- Выход: вызов `screen()` при `enabled` (`parse_policy` — фаза 1), `apply_redaction` (RE2 без lookaround + явные
  проверки границ, Unicode `\d`), Luhn и UUID-guard, блокировка элемента, событие `memory_defense.triggered`
  (outbox-строка).
- Проверка: фазз `apply_redaction` против оракула 1e6, 0 расхождений; сценарии с `memory_defense` redact и
  block (вкл. семейство `webhook`) в G2.3 — дамп равен Python.
- Факт (2026-12-13): сделана в P5.32 (`docs/reports/phase-5/P5.32.md`).

**P2.34 — Нестандартные режимы и labels end-to-end** [P2.27c, P2.13, P2.14] [MAC-ONLY запись + CLOUD-OK Go, 1.5]
- Вход: 09 §2.1 (режимы), 04 §6.3 (labels), 04 §3.2 (`retain_chunk_context_tokens>0`,
  `store_document_text=false`).
- Выход: сценарии `corpus/retain-modes/` (verbose, verbatim, custom с фигурными скобками в
  инструкциях, chunks, provider `none`, strict schema, causal off, optional dims, labels enum/text/map, соседи,
  без текста документа) и их фикстуры — записаны против `hsfakellm` (D13: он строит ответ по схеме каждого
  варианта, тест `TestGoldenSchemas` покрывает все 390 вариантов golden-схем); запись CLOUD-OK. Живая запись — отложена.
- Проверка: replay-гейт G2.4 на этом наборе (в P2.36b).
- Факт (2026-12-15): `corpus/retain-modes/` RM01–RM13 и `recordings/retain-modes/`, записаны против `hsfakellm`
  (`docs/reports/phase-2/P2.34.md`). Соседних чанков в 1.3.0 нет (`retain_chunk_context_tokens` появился позже,
  18-phase0-checks), поэтому сценария для них нет. Провайдер `none` портирован в этой задаче.

**P2.34b — Сценарии сбоев извлечения** [P2.31] [CLOUD-OK, 1]
- Вход: 04 §4.1–4.2 (повторы, `_ENVELOPE_CORRECTION`, `_shape_repair_message`, auto-split, классификация ошибок,
  P2-FC-4), 14 §7.5 (упорядоченный список ответов на ключ), 14 §9 (ретраи — отдельным сценарием), P2-DV-8.
- Выход: `corpus/retain-faults/` и `recordings/retain-faults/`: записи снимает Python в режиме `record` против
  `hsfakellm` (D13, P2.F) профилем `exact-fake`, без ключей; сбой задаёт маркер `[[fake-fault:<mode>[:N|:always]]]`
  в тексте элемента (режимы `malformed`, `truncated` с `finish_reason=length`, `wrong_schema`, `drifted_keys`,
  `empty`, `prose`, `context_length`, `http401`/`http403`/`429`/`http5xx`, `slow`, `timeout`; без параметра сбой
  бьёт только первую попытку, re-ask получает нормальный ответ; `:N` — первые N одинаковых запросов). Случаи: нет
  конверта; ключи «уплыли» (меньше 80% совпадения); `finish_reason=length` (`OutputTooLong`, auto-split); 400 с
  текстом про лимит токенов (`ValueError`); 401/403; неисправимый ответ (операция `failed`); сбой одного из
  2–3 детей batch-родителя (свёртка родителя).
- Проверка: G2.4 на этом наборе: последовательности запросов по шагам, `async_operations` (статус, `error_message`
  по P2-DV-8, свёртка родителя) и дамп равны Python.

### Трек E — гейты и закрытие

**P2.35 — Mock-гейт без ключей** [P2.28, P2.31, P2.32] [CLOUD-OK, 1.5]
- Вход: корпус P2.1; профиль `exact-retain-mock` (MockLLM, лексические эмбеддинги `harness/devstub` фазы 0 —
  они дают настоящие semantic-связи выше 0.7, в отличие от случайных векторов); RP-2 на стороне Python включён
  всегда (MockLLM работает в процессе, задержка прокси на него не действует).
- Выход: `scripts/gate/phase2-mock.sh`.
  Допущенные различия — `scripts/gate/phase2-mock.accepted.tsv`, по строке на различие со ссылкой на id
  в `docs/deviations.md`. Сценарии вне G2-prod (`retain-modes`, memory defense, curation/reprocess) —
  `scripts/gate/phase2-mock.pending.tsv` с задачей, которая их закрывает; `--full` (G2-full) гоняет и их.
- Проверка: G2.3.

**P2.36 — Replay-гейт G2-prod: синтетика, LoCoMo, сбои** [P2.2, P2.28, P2.31, P2.32, P2.34b] [CLOUD-OK, 2]
- Вход (D13): настоящие записи фазы 0 (`recordings/{synthetic,locomo}`, корпус фазы 0 S10–S21q, L01) и
  fake-записи P2.2/P2.34b (`recordings/retain`, `recordings/retain-faults`). Каждый сценарий из
  `recordings/retain` гоняется профилем `exact-retain` (ключи те же, что у `exact-fake`). Отчёт отмечает, что
  живая подтверждающая запись `gpt-6-luna` отложена.
- Выход: `scripts/gate/phase2-replay.sh` (реестр сценариев — `recordings/retain-gate.tsv`, профиль replay — из его
  строки), допущенные различия — `scripts/gate/phase2-replay.accepted.tsv`, сценарии вне G2-prod —
  `scripts/gate/phase2-replay.pending.tsv` (как в P2.35; `--full` гоняет и их).
- Цикл отладки до 0 промахов и пустых диффов. Каждый найденный источник различий: исправление Go, или строка в
  `docs/deviations.md`, или патч референса (D5) с последствием для прода. Ведётся `out/triage/phase2.md` (класс
  расхождения, сценарии, решение); на один класс не больше 0.5 дня, дальше — отдельная задача или строка в
  deviations.
- Проверка: G2.4, G2.5 на `corpus/retain` (без `retain-modes`, memory defense и curation) и `corpus/retain-faults`.

**P2.36b — Replay-гейт G2-full** [P2.30b, P2.33, P2.34, P2.36] [CLOUD-OK, 1]
- Проверка: G2.1–G2.5 на всём, включая `retain-modes`, memory defense, curation/reprocess и голдены
  Anthropic/Gemini. Триаж как в P2.36.
- Факт (2026-12-15): зелёный на `db64d939` (`docs/reports/phase-2/P2.36b.md`): G2.1 — `scripts/gate/phase2-goldens.sh`,
  `anthropic.sh`, `gemini.sh`; G2.2 — новый `scripts/gate/phase2-fuzz.sh` (1e4 и 1e5); G2.3 — `phase2-mock.sh --full`
  59/59; G2.4/G2.5 — `phase2-replay.sh --full` 112/112 (curation-* записаны против `hsfakellm`). Новое отклонение
  P2-DV-35.

**P2.37 — Приватный replay (подпись)** [P2.3, P2.36] [MAC-ONLY, 0.5]
- Проверка: G2.4 на `corpus/private/family`, отчёт без приватного текста (только счётчики и метки). Не блокирует
  G2-prod и начало фазы 3; выполняется асинхронно, но до тени фазы 6.

**P2.38 — Production-режим** [P2.36] [CLOUD-OK, 1]
- Вход: 14 §9 «Production mode».
- Выход: `scripts/gate/phase2-prod.sh` + `phase2_prod_metrics.py` + `phase2-prod.excluded.tsv`, профиль `prod-retain`,
  флаги `--normalize-times`, `--only-explicit-event-date`; отличия от текста плана — H-62.
- Проверка: G2.6 (пороги считаются внутри задачи из её собственных 5 Python-прогонов).

**P2.39 — Закрытие фазы** [все] [CLOUD-OK, 0.5]
- Выход: строки `docs/deviations.md` из §6 со ссылками на тесты; отчёт фазы (гейты, расход токенов на запись,
  список недоделанного для фазы 4: ретраи/defer/recovery/доставка вебхуков/консолидация/сценарий supersede).
- Проверка: `scripts/gate/phase2.sh --full` (все G2.x) зелёный дважды подряд (G2.2 в этих прогонах — 1e5 на
  цель; 1e6 — один раз перед закрытием); P2.37 выполнена.

Сумма: трек 0+A 5, B 13, C 10.5, D 24, E 6.5 = **59 агент-дней**; критический путь — в §3.1. Ни одна задача не
длиннее 2 агент-дней.

Порядок «прод-путь первым» (D10): P2.13, P2.14, P2.30b, P2.33, P2.34, P2.36b не блокируют подворота G2-prod (§5)
и идут последними; если пользователь решит отложить их (вопрос Q1), фаза 3 может стартовать после G2-prod.


## 5. Ворота фазы

Две ступени. **G2-prod** (открывает фазу 3): G2.1–G2.6 на прод-конфигурации — режим `concise`, causal on,
soft-схема, провайдеры openrouter и mock, корпуса синтетика + LoCoMo + `retain-faults` (облако, CLOUD-OK), без
набора `retain-modes`, memory defense и curation. Приватный корпус `family` (P2.37, MAC-ONLY) — подпись, которая
выполняется асинхронно и обязательна до тени фазы 6, но не до начала фазы 3. **G2-full** (закрывает фазу):
G2.1–G2.6 на всём, включая Anthropic/Gemini-голдены, P2.30b, P2.33 и P2.34. Фаза закрыта, когда
`scripts/gate/phase2.sh --full` зелёный два прогона подряд на чистой БД и P2.37 выполнена.

Все прогоны exact-профиля: `harness/profiles/exact-retain.env` (= `exact.env` из 14 §9 + выключенная
автоконсолидация), Postgres под libfaketime с настройками 14 §5 и `log_statement=all`, `PYTHONHASHSEED=0` для
Python. `SKIP_LLM_VERIFICATION` не задаётся (прод-дефолт false): стартовые пробы входят в шаг «старт сервера».

### G2.1 Голдены (точно, побайтно)
```
$REF_PY -I tools/prompts/render_goldens.py --check    # генераторы фазы 0 не меняют закоммиченные голдены
$REF_PY -I tools/schemas/dump_schemas.py --check
go test -count=1 -run 'Golden|ManifestLock' ./internal/prompts/... ./internal/llm/... \
  ./internal/embeddings/... ./internal/retain/... ./internal/queue/... ./internal/operations/...
```
Зелёное: 100% случаев равны. Что сравнивается: промпты retain (≥250 случаев) — байты; тексты soft-схем
(`indent=2`) и strict-схем — байты; тела запросов провайдеров, стартовой пробы и openrouter-эмбеддингов —
JCS-равенство (Gemini — логический запрос); значение GUC `hindsight.embedding_model` — точно; таблицы MockLLM —
точное равенство. SQL-тексты сравниваются в G2.3/G2.4 по захвату `log_statement`, а не здесь.

### G2.2 Дифференциальный фаззинг и свойства (точно)
```
HS_ORACLE="$REF_PY -I tools/pyoracle/server.py" scripts/gate/phase2-fuzz.sh --execs 1000000
go test -count=1 -run 'Prop' ./internal/retain/... ./internal/difflib/... -rapid.checks=10000
```
`phase2-fuzz.sh` для каждой цели вызывает `go test ./<pkg> -run '^$' -fuzz '^FuzzDiff<Name>$' -fuzztime 1000000x`.
Цели (1e6 итераций на цель — один раз перед закрытием фазы; 1e5 в прогонах «дважды подряд»; в CI 1e4; бюджет
времени считается по пропускной способности оракула из P2.5 и записывается в отчёт): `sanitize_value`, `parse_llm_json`, `_build_mock_facts`,
`SequenceMatcher.ratio`, `iter_chunks`, `chunk_text`, `_split_chunk_for_output_retry`, `_neighbour_context`,
`compute_chunk_hash`, `build_chunk_id`, `_iter_raw_sub_batches`, `iter_sub_batches`,
`_split_contents_into_async_children`, `_pack_native_chunks`, `_span_of_native_chunks`, `_rejoin_native_chunks`,
`plan_retain_fold`, `max_fold_peers_for_retry`, `build_chunk_prompt_parts` (свободные слоты), `_coerce_fact_response`,
lenient-парсинг факта, `_coerce_entity_strings`, `_infer_temporal_date`, `_convert_causal_relations`,
`_remap_causal_relations`, `_drop_committed_chunks`, `isoparse`, `fromisoformat`, `_add_temporal_offsets`,
`augment_texts_with_dates`, `text_signals`, `embedding_to_pgvector`, `_build_retain_params`, `_build_contents`,
`join_document_parts`, `merge_json_array_parts`, `assert_append_extends_stored_body`, `_normalize_entity_name`,
`_prepare_entities_for_resolution`, `trigram_set_similarity`, `_tokens_are_compatible`, скоринг упоминания,
`_find_intrabatch_similar_pairs`+`_cluster_new_entity_names`, `_within_batch_temporal_links`,
`_cap_links_per_unit`, `_lock_order_key`, `apply_redaction`, `estimate_chunk_bytes` (`parse_policy` проверяется
оракулом в фазе 1, P1.15).
Зелёное: 0 расхождений (сравнение JSON-вывода, float — побитно); каждый найденный крэшер сохранён в
`testdata/fuzz/` и либо исправлен, либо записан в deviations. Свойства rapid — из 04 §11 и 10 §15 п.2.
Исключение одно: `compute_semantic_links_within_batch` сравнивается по правилу P2-DV-9.

### G2.3 Mock-гейт end-to-end без ключей (точно)
```
scripts/gate/phase2-mock.sh         # для каждого сценария <s> из corpus/retain/*.yaml:
hsrun repeat --server python --runs 2 --profile exact-retain-mock --scenario <s> --out out/mock/<s>/py
hsrun run --server go --profile exact-retain-mock --scenario <s> --out out/mock/<s>/go
hsrun compare out/mock/<s>/py/run-01/<s> out/mock/<s>/go/<s>   # + sql.jsonl по шагам (P2.31)
# патчи RP-1, RP-5 (и RP-2, если понадобится) — в .venv-ref (scripts/harness/apply-refpatches.sh)
```
Профиль `exact-retain-mock`: MockLLM в процессе, эмбеддинги — лексические `harness/devstub` фазы 0 через прокси.
Задержка прокси на MockLLM не действует, поэтому на стороне Python всегда включён RP-2 (коммит в порядке чанков).
Зелёное: для всех сценариев дифф `hsdump` пуст, мультимножество SQL-текстов по шагам равно, нормализованные
ответы равны, инварианты G2.5 пусты; контроль — два Python-прогона дают одинаковый дамп (нестабильный у Python
сценарий валит гейт, как в G2.4 п.5).
Проверяет MockLLM-паритет на реальном пайплайне (вывод MockLLM зависит от байтов user-сообщения, 09 §4).

### G2.4 Replay-гейт (точно)
```
# для каждого сценария <s> корпуса retain (затем retain-faults; private/family — MAC-ONLY, P2.37):
hsrun repeat --server python --runs 2 --profile exact-retain --mode replay --recordings recordings --corpus retain \
  --scenario <s> --out out/replay/<s>/py
hsrun run --server go --profile exact-retain --mode replay --recordings recordings --corpus retain \
  --scenario <s> --out out/replay/<s>/go
hsrun compare out/replay/<s>/py/run-01/<s> out/replay/<s>/go/<s>
```
Зелёное, по каждому сценарию:
1. `misses.jsonl` пуст (нет `replay_miss` и `extra_call`), включая шаг «старт сервера» (пробы `verify_connection`
   и эмбеддингов);
2. мультимножество `(endpoint, key)` по каждому шагу у Go равно Python, шаг старта включён;
3. дифф `hsdump` пуст;
3a. мультимножество нормализованных SQL-текстов (`log_statement=all`) по каждому шагу у Go равно Python;
4. нормализованные HTTP-ответы равны (14 §8.4);
5. контроль: два повторных Python-replay тех же фикстур дают тот же дамп; сценарий, где Python сам нестабилен,
   **валит гейт** (его нельзя молча исключить; лечится патчем референса D5 или строкой в deviations).

Что сравнивается в дампе (14 §8.1–8.3): строки каждой таблицы канонизированы и отсортированы, то есть порядок
строк не важен (множество/мультимножество для групп взаимозаменяемых строк), содержимое строки — точно.

| Таблица | Политика | Особенности |
|---|---|---|
| banks, documents, chunks, memory_units, unit_entities, entities, entity_cooccurrences, async_operations | exact | UUID → метки по содержимому; время `T0+s.µs`; векторы — sha256 float32; `error_message` по P2-DV-8; `webhook_delivery`-строки (семейство `webhook`) — payload без `secret` и времени |
| memory_links (temporal, causal) | exact | вес с допуском 1e-12 |
| memory_links (semantic) | exact с правилом P2-DV-9 (`tables.yaml`: `float_tol: 1e-5`, причина записана по H8) | вес с допуском 1e-5 (внутрипакетные веса delta-пути Python считает в float32 BLAS, Go — в float64; веса финального ANN приходят из SQL `<=>` и равны точно, допуск им не мешает); множество пар сравнивается без пар, у которых вес у Python (или у Go, если пары нет у Python) в пределах 1e-5 от 0.7; происхождение связи `hsdump` не различает, поэтому правило действует на весь тип |
| graph_maintenance_queue, entity_maintenance_queue | drained-empty | пусты после затишья |
| llm_requests, не-embedding scope | мультимножество редуцированных кортежей | (bank, operation, scope, status, provider, model, токены) |
| llm_requests, scope `embedding_*` | суммы | по (bank, operation, scope): Σ`input_count` и Σ`input_tokens` (число строк зависит от батчинга, P2-DV-2; при replay по тексту суммы токенов равны) |
| audit_log, bank_stats_cache, file_storage, attachments, kb_* | excluded | 14 §8.1 |

### G2.5 Инварианты БД (точно, пустой результат)
Шаг `invariants` каждого сценария G2.3/G2.4/G2.6 (или `hsrun invariants --url … --phase after-quiescence
--lazy-vector-indexes`); новые запросы — файлы `harness/sql/invariants/*.sql` (в тексте ниже `phase2.sql` = эти
файлы). Уже есть: `bank_vector_indexes_lazy` (P2.0: при `VECTOR_INDEX_MIN_ROWS ≥ 1e9` нет `idx_mu_emb_*` и
операций `vector_index_maintenance`). Запросы:
концы связей существуют и в одном банке; temporal weight ∈ [0.3, 1]; semantic weight ∈ [0.7, 1]; causal только
`caused_by` с весом 1.0; нет самосвязей temporal/causal; **semantic-самосвязей не больше одной на unit, и их
число равно числу у Python** (17 F4, воспроизводим); `memory_units.chunk_id` ссылается на чанк того же документа;
`chunk_index` документа = 0..n−1 без дыр; `unit_entities` → сущности того же банка; `vector_dims(embedding)=1536`;
`documents.content_hash = sha256(sanitize(original_text))`; очередь: I1, I2, I5–I9 из 07 §12 (17 F9: на проде
держатся). Правило 07 §12: весь `phase2.sql` сначала прогоняется на каждом Python-дампе P2.2 и G2.3 (и на
Python-прогонах P2.36); запрос, который падает на Python, не становится гейтом для Go — он переписывается в
сравнение «столько же нарушений, сколько у Python» или уходит строкой в deviations (кандидат FC). Новые для
фазы инварианты (`chunk_index` без дыр, `chunk_id` того же документа, semantic ∈ [0.7, 1] после relink в
`graph_maintenance` и delta-пути) проверяются так в первую очередь.

### G2.6 Production-режим (статистически)
```
scripts/gate/phase2-prod.sh          # 5 Python- и 5 Go-прогонов всех сценариев recordings/retain-gate.tsv (P2.38, H-62)
```
Профиль `prod-retain`: конкуренция по умолчанию, реальные часы, `VECTOR_INDEX_MIN_ROWS=0` (HNSW включён), автоконсолидация
выключена. Только сценарии, где у каждого retain явный `event_date`: без него `event_date` = `datetime.now(bank_tz)`
попадает в промпт (14 §2 класс A), и при реальных часах ключ replay промахивается на каждом retain. Дополнительно
включён `--normalize-times` прокси (14 §7.3, только для прод-режима). Пороги считаются в P2.38 из её собственных
5 Python-прогонов в том же профиле (H9 фазы 0 калибрует recall top-10, число фактов и сущности, но не Жаккар
связей). Зелёное:
1. 0 промахов replay (тело запроса на чанк не зависит от порядка — промах означает находку);
2. на каждый документ мультимножество `(fact_type, text)` у Go **точно** равно Python;
3. множество `lower(canonical_name)` сущностей банка точно равно; для 2 и 3 там, где Python сам зависит от порядка
   ответов LLM, — равно Python-прогону записи, идущему в порядке чанков (P2-DV-25, H-62 (h));
4. число связей каждого типа у каждого Go-прогона в диапазоне [min, max] пяти Python-прогонов;
5. для каждого типа t ∈ {temporal, semantic} и каждого Go-прогона g: `mean_p J_t(g, p) ≥ min_{p<p'} J_t(p, p')`,
   где J — Жаккар множеств связей (по меткам), p, p' — пять Python-прогонов (10 пар); формула и значения пишутся
   в `out/prod/metrics.json` (вердикты — `out/prod/summary.json`);
6. инварианты G2.5 пусты.


## 6. Отклонения, которые фаза ожидает записать

Каждая строка попадает в `docs/deviations.md` до того, как гейт её примет (D12). Столбец «Прод» — что изменится
для familyclaw.

### 6.1 Отклонения порта

| id | Оригинал | Go | Прод | Источник |
|---|---|---|---|---|
| P2-DV-1 | стриминговый consumer собирает пакеты в порядке завершения LLM-вызовов | коммит в порядке `global_idx` (один из допустимых порядков Python) | состав пакетов и порядок вставки больше не зависят от задержек LLM; данные те же | 04 §10 #1; 14 §4.1 #1 |
| P2-DV-2 | `CoalescingEmbedder` склеивает конкурентные запросы эмбеддингов (4 слота, зависит от планировщика); одна строка `llm_requests` (`embedding_document`, `input_count`, токены из ответа) на склеенный запрос (embedding_coalescer.py:211–215 → embedding_utils.py:163) | без коалесцера: запросы на чанк, нарезка по `batch_size`; строка `llm_requests` на запрос | больше HTTP-запросов к OpenRouter и больше строк `llm_requests` с меньшими токенами, суммы те же; тексты и векторы те же; replay ключуется по тексту; `hsdump` сравнивает scope `embedding_*` суммами (§5 G2.4); у Python число строк зависит от тайминга и в прод-режиме (14 §4.1 #2) | 04 §5.2; 14 §7.4 |
| P2-DV-3 | группы документов одного вызова идут параллельно (`Semaphore(8)`) | последовательно | многодокументные батчи медленнее; Hermes шлёт по одному элементу | 04 §2.1 п.5, §10 #2 |
| P2-DV-4 | без pg_trgm резолвер переходит в режим `"full"` | pg_trgm обязателен (он в схеме), `"full"` удалён | нет (расширение установлено) | 04 §6.2 п.2 |
| P2-DV-5 | `retain_batch_enabled` включает Batch API провайдера | конфиг с `true` отклоняется при старте | нет (по умолчанию false) | 04 §4.1; 08 §3.3 |
| P2-DV-6 | `content` может быть списком блоков (текст/изображение/файл), плейсхолдеры вложений | только строка; список блоков → 400 с фиксированным текстом; проверка плейсхолдеров в строке сохранена | нет (Hermes шлёт строки) | 01 §4.1, §4.7 п.1; D9 |
| P2-DV-7 | мульти-LLM цепочки, `route_for(metadata)`, расширения `fact_filter`/`llm_request`/`model_call` | отсутствуют; соответствующие env отклоняются | нет (не заданы, 17 F2) | 08 §6, §13; 16 §8 |
| P2-DV-8 | `error_message` = сообщение + `\n\nTraceback:\n…`, имена классов Python | `"<PythonClass>: msg"` по таблице соответствия классов, без трейсбэка; `hsdump` сравнивает часть до `\n\nTraceback:` | текст ошибок в API операций короче | 10 §14 п.3; 07 §14 |
| P2-DV-9 | внутрипакетные semantic-связи delta-пути в float32 через BLAS | float64; вес каждой такой связи отличается до ~2e-6 (измерено в P2.21 на 1536 измерениях), на границе 0.7 и при ничьих top-k множества могут различаться | редкое различие одной связи около порога, веса в 6-м знаке; правило в `tables.yaml`: semantic `float_tol: 1e-5`, пары в полосе 1e-5 от 0.7 не сравниваются (§5 G2.4) | 04 §8.3, §10 #7 |
| P2-DV-10 | `sanitize_value` удаляет одиночные суррогаты из `\udXXX` | собственный декодер JSON удаляет их так же; если полного равенства не достичь — эта строка описывает остаток | ожидается нет | 08 §2.3; 04 §11 |
| P2-DV-11 | Ollama native `/api/chat` | только `/v1` | нет | 08 §3.3 |
| P2-DV-12 | тело запроса Gemini строит SDK | собственное тело; равенство на уровне логического запроса | нет (Gemini не в проде) | 08 §5 |
| P2-DV-14 | `json_repair` на последней попытке разбора | порт; найденные фаззингом расхождения перечисляются | только на испорченных ответах LLM | 08 §2.3, §17 п.5 |
| P2-DV-15 | trigram-проба и выбор лучшего кандидата при равных оценках идут в порядке `similarity DESC, e.id`; `e.id` = `gen_random_uuid()`, поэтому при ничьей выбор случаен между прогонами | тай-брейк `LOWER(canonical_name), canonical_name` вместо `e.id` (один из допустимых исходов Python); в записях — патч RP-5 | при равных оценках двух существующих сущностей Go стабильно выбирает одну и ту же; Python — случайную | 04 §6.2 п.3–4; 14 §5 |

### 6.2 Патчи референса (D5, только харнес)

| id | Патч | Когда нужен | Последствие для прода |
|---|---|---|---|
| RP-2 (фаза 0) | consumer стримингового retain упорядочивает элементы по `global_idx` | в G2.3 (MockLLM) — всегда; в replay — если задержка ответов LLM в прокси не стабилизирует H6 на многочанковых документах | нет (Go так и работает, P2-DV-1) |
| RP-4 (фаза 0) | `_GROUP_CONCURRENCY = 1` | если корпус содержит многодокументные вызовы в exact-гейте | нет (P2-DV-3) |
| RP-3 (фаза 0) | контентный tie-break в `fetch_temporal_neighbors` | только если P2.36 найдёт нестабильность выбора соседей с одинаковым `event_date` у самого Python | требует такой же правки в Go → становится отклонением |
| RP-5 (новый) | trigram-проба `ORDER BY similarity DESC, LOWER(e.canonical_name), e.canonical_name` и тот же порядок кандидатов в скоринге | всегда во всех записях фазы 2 | нет для прода Python (патч только в харнесе); Go так работает всегда (P2-DV-15) |

### 6.3 Кандидаты на исправление (воспроизводятся, список для пользователя)

| id | Поведение оригинала | Источник |
|---|---|---|
| FC-1 (фаза 0) | финальный ANN-проход пишет semantic-самосвязь каждому unit (вес 1.0), она занимает 1 из 20 слотов соседей | 17 F4; 04 §8.3 |
| P2-FC-2 | `is_first_batch = (idx == 1)` глобально для разных документов в упакованных подпакетах | 10 §9.2, §14 п.7 |
| P2-FC-3 | delta-путь передаёт outbox-колбэк в транзакцию каждого пакета (возможны дубли `retain.completed`) | 04 §9.3 п.7 |
| P2-FC-4 | индексы causal второй половины после overflow-split считаются от половины, а применяются ко всему чанку | 04 §4.1 |
| P2-FC-5 | стриминговый путь приписывает все unit id контенту 0; delta возвращает списки по чанкам, а не по элементам | 04 §2.4, §9.3 п.8 |
| P2-FC-6 | сводка ошибки родителя: `Counter.most_common` с ничьей по порядку строк запроса без `ORDER BY` | 10 §6; 07 §4.5 |


## 7. Риски и запасные пути

| # | Риск | Вероятность / цена | Признак | Запасной путь |
|---|---|---|---|---|
| 1 | Сам Python недетерминирован на части корпуса: порядок завершения чанков, ничьи в `fetch_temporal_neighbors` (`ORDER BY event_date LIMIT 20`, много одинаковых `mentioned_at`), ничьи скоринга сущностей при равных кандидатах (порядок `similarity DESC, e.id`, а `id` случаен — закрывается RP-5/P2-DV-15), `created_at` внутри транзакции | высокая / гейт G2.4 недостижим | контроль `--python-control 2` в G2.4 расходится | по порядку: задержка ответов LLM (14 §7.7); RP-2/RP-4; для ничьих — проверить, что одинаковый физический порядок вставки даёт одинаковый результат (autovacuum off, тот же SQL, та же последовательность вставок); иначе RP-3 + DV; в последнюю очередь — сравнение temporal-связей с весом 0.3 как групп ничьих |
| 2 | Байтовый дрейф запросов LLM: текст Pydantic-схемы (прод pydantic 2.14.4, а не 2.12.5 из lock, 17 F1), `json.dumps`, асимметрия `str.format`, пустые строки в промптах | высокая / каждый промах replay | `replay_miss` с diff по ближайшей записи | голдены только из прод-venv (§2 п.3); P2.4 перед любым кодом пайплайна; дифф ближайшей записи (14 §7.6) локализует место |
| 3 | Объём: ≈21k строк production и 59 агент-дней против 1.5–2 недель в исходной оценке | высокая / срыв графика | к середине срока не закрыт трек C | порядок «прод-путь первым» (G2-prod), перенос P2.13/P2.14/P2.33/P2.34 за фазу 6 (вопрос Q1) |
| 4 | Delta-путь: float32 BLAS и `argpartition` без стабильности | средняя / ложные диффы `memory_links` | дифф только в semantic-связях delta-сценариев | правило P2-DV-9 в `hsdump`; при частых срабатываниях — вычислять внутрипакетное сходство в SQL (`<=>`) на обеих сторонах (патч референса) |
| 5 | Unicode-семантика (`\w`, `\b`, `\d`, `\s`, `str.lower`, `str.strip`) в сущностях, MockLLM, memory defense | средняя | фаззинг находит крэшеры | `internal/pyre` фазы 1; ручные сканеры вместо lookaround; regexp2 только где без него нельзя |
| 6 | Скорость записи фикстур и стоимость: прод-модель reasoning, `max_completion_tokens ≥ 16000` | средняя / деньги и время на Mac | долгие записи P2.2 | бюджет по замерам P0.19 до старта; записывать один раз, коммитить синтетику; приватный корпус маленький (8 retain, 17 §3.5–3.6) |
| 7 | Минимальный воркер разойдётся с полной версией фазы 4 | низкая | переписывание в фазе 4 | писать сразу в пакетах 07 §14, SQL дословно, список недоделанного в `doc.go` |
| 8 | Лексические эмбеддинги devstub mock-гейта не ловят проблемы реальных векторов (кириллица и умлауты в них выпадают, 13 §1.3) | низкая | G2.3 зелёный, G2.4 красный в связях | G2.4 обязателен; G2.3 служит для быстрых облачных прогонов |
| 9 | `INSERT … SELECT unnest … RETURNING` без гарантии порядка по спецификации | низкая | несоответствие id ↔ факт | тот же SQL, что у Python; `WITH ORDINALITY` только если тест упадёт (04 §14) |


## 8. Вопросы к пользователю

Только то, что меняет объём работы. До ответа действуют значения «по умолчанию».

- **Q1. Не-прод функции retain: делать сейчас или после переключения?** Anthropic и Gemini (P2.13, P2.14),
  entity labels и режимы `verbose`/`verbatim`/`custom`/strict schema (P2.34), regex-редактор memory defense
  (P2.33; `parse_policy` остаётся). На familyclaw ничего из этого не включено (17 F2, F3). Отложить — минус
  ≈6–8 агент-дней. По умолчанию: делаем в фазе 2, но после G2-prod.
- **Q2. Ключ OpenRouter секретом в облачной песочнице?** Если да, P2.2 и запись P2.34 становятся CLOUD-OK и не
  ждут Mac. По умолчанию: запись на Mac. (Если вопрос уже закрыт в фазе 0 — пропустить.)
- **Q3. Кандидаты на исправление FC-1…P2-FC-6 (§6.3): воспроизводить или чинить?** По умолчанию (D12)
  воспроизводим все. Починка любого = патч референса для записи + правка Go + строка в deviations; для FC-1
  (самосвязи semantic) ещё и пересчёт инварианта и влияние на граф recall в фазе 3.

## Decisions to revisit (решения к пересмотру)

1. **D5, «id tie-breakers on LIMIT queries».** Для retain это не даёт детерминизма между прогонами: `id`
   — это `gen_random_uuid()`, его значения в двух прогонах разные (14 §5), поэтому `ORDER BY event_date, id`
   выбирает разных соседей так же, как без tie-break. Предложение для `fetch_temporal_neighbors` (там `id` в
   ORDER BY нет): не добавлять `id`; опираться на одинаковый физический порядок вставки (тот же SQL,
   та же последовательность, autovacuum off, без параллельных планов, 14 §5) и проверять это контролем
   Python-vs-Python в G2.4. Контентный tie-break (RP-3) — только если контроль покажет нестабильность.
   Trigram-проба другая: в ней уже стоит `ORDER BY similarity(...) DESC, e.id` (04 §6.2 п.3), и лучший кандидат
   — первый строго больший в этом порядке (п.4), так что физический порядок не помогает и ничьи решает случайный
   `e.id`. Для неё принят тай-брейк по имени: RP-5 в записях и P2-DV-15 в Go.
2. **Явный `$now` из Go вместо SQL `now()`** (рекомендация 04 §7.1, §12). Отклонить: Postgres под libfaketime
   заморожен на Mac и Linux (14 §6.1 #6, #8), значит SQL-тексты можно переносить дословно (03 §6.2) без
   отклонения. Go использует свой `clock` только там, где Python берёт `datetime.now()`.
3. **Граница фаз 2 и 4 (воркер).** Бриф относит очередь к фазе 4, но прод-путь Hermes — только async retain
   (17 §2), а дамп сравнивает `async_operations`. Минимальный воркер переносится в фазу 2 (§1.3, P2.31,
   P2.32); фаза 4 добавляет ретраи, defer, восстановление, планировщик, доставку вебхуков и TLA+.
4. **D10, прод-путь первым.** Предлагается двухступенчатый гейт: G2-prod открывает фазу 3, G2-full закрывает фазу 2.
   Если пользователь согласится (Q1), не-прод часть уходит в «фазу 2b» после фазы 6.
5. **D9, memory defense regex «в объёме».** На проде политика выключена (17 F2, F3; 16 §8 исправляет 10 §3.2).
   Предложение: `parse_policy` обязателен (через PATCH конфигурации), редактор — часть G2-full, а не G2-prod.
6. **Запись фикстур фазы 2 с выключенной автоконсолидацией.** Это отличие профиля харнеса от прод-конфига, а не
   поведения сервера. Альтернатива — записывать с консолидацией и игнорировать наблюдения до фазы 4 — хуже:
   консолидация меняет `memory_units.consolidated_at` и пишет observations, и дамп фазы 2 стал бы недостижим.
   Фаза 4 перезаписывает корпус в режиме `replay-or-record` (ключи retain совпадут).
7. **Параллельный старт фазы 3.** Recall читает БД, а не retain-код. Фазу 3 можно начинать сразу после фазы 1
   на БД, наполненных Python-референсом (одна схема, 03 §5), а не после фазы 2. Это сокращает общий
   календарь на 2–3 недели. Решение за координатором планов.
8. **Коалесцер эмбеддингов** (вопрос 04 §14 п.4, 14 §13.2 п.5) в D1–D12 не решён. Здесь принято: не портировать
   (P2-DV-2). На проде меняется число HTTP-запросов и строк `llm_requests` по эмбеддингам (суммы те же);
   харнес сравнивает scope `embedding_*` суммами (§5 G2.4). Альтернатива — точный порт коалесцера (4 слота,
   `sleep(0)`, FIFO-упаковка) — не даёт равенства строк и у Python-vs-Python в прод-режиме.
9. **Пробы при старте.** Профили харнеса не задают `SKIP_LLM_VERIFICATION=true`: `verify_connection` и проба
   эмбеддингов портируются (P2.9, P2.11) и сравниваются в шаге «старт сервера». Альтернатива (выключить пробы в
   обоих профилях и держать golden на тело пробы) дешевле, но оставляет прод-путь старта непроверенным.

## 9. Стартовый промпт для автономной сессии этой фазы

```
Ты реализуешь фазу 2 (Retain) порта Hindsight 1.3.0 на Go в репозитории
/Users/dev/joy/hindsight-go-port (рабочая копия). План: docs/plan/phase-2-retain.md — читай целиком,
затем docs/deviations.md и отчёт фазы 0/1. Исследования — docs/research/ (04, 08, 09, 10, 14, 16, 17).

Правила:
- Начни с P2.0. Не пиши серверный код, пока P2.0 не зелёная. Бери задачи в порядке зависимостей §4;
  одна задача = одна сессия (до 2 агент-дней; длиннее задач в плане нет); задача закрыта только когда её
  команда проверки зелёная. До P2.30/P2.31 end-to-end проверки — через `hsrun drive` (P2.21b), не через гейты.
- Артефакты фаз 0/1 (corpus/, recordings/, tools/pyoracle, render_goldens.py, dump_schemas.py, профили,
  internal/config, internal/operations, примитивы P1.25) расширяй, а не дублируй. Id: P2-DV-n, P2-FC-n, RP-n.
- reference/ только читать. Промпты и схемы — только из Python-голденов (прод-venv), побайтно.
- Все сортировки стабильные, ключи как в Python; time.Now только через internal/clock; map не влияет на вывод.
- SQL переносится дословно; golden SQL — захват `log_statement=all` по шагам. Postgres в харнесе под libfaketime.
- Любое расхождение с Python принимается гейтом только после строки в docs/deviations.md (§6 плана).
  Если не уверен, что расхождение допустимо, — воспроизводи оригинал.
- MAC-ONLY задачи (P2.3, P2.37) не делай в облаке; отметь их как ожидающие. P2.2 и запись P2.34 по D13 идут против
  hsfakellm (профиль exact-fake) без ключа; платных вызовов LLM нет.
- G2-prod = синтетика + LoCoMo + retain-faults в облаке; приватный P2.37 — подпись на Mac, не блокирует
  начало фазы 3, но обязательна до тени фазы 6.
- Фаза закрыта, когда scripts/gate/phase2.sh --full зелёный дважды подряд и P2.37 выполнена. После G2-prod и
  после G2-full напиши отчёт (гейты, расход токенов на запись фикстур, предположения, вопросы Q1–Q3 без ответа)
  и остановись.
```

## Ревью: принятые и отклонённые замечания

Номера F1–F21 — порядок замечаний в адверсариальном ревью плана (2026-12-03).

| id | Замечание | Решение | Причина и что изменено |
|---|---|---|---|
| F1 | проверки задач ссылаются на гейты и драйверы, которых ещё нет | принято | добавлен драйвер движка P2.21b (`hsrun drive`), он — проверка P2.22–P2.29; G2.3 только с P2.30/P2.31; P2.11 и P2.25 проверяются на записях фазы 0 (P0.19) вместо зависимости от P2.2; сравнение `llm_requests` из P2.12 перенесено в P2.27c |
| F2 | G2.6 недостижим: реальное «now» в промпте и несуществующая калибровка Жаккара | принято | G2.6 только на сценариях с явным `event_date` и с `--normalize-times`; пороги и формула считаются в P2.38 из её 5 Python-прогонов (14 §2 класс A, §7.3; H9 связи не калибрует) |
| F3 | DV-09 фазы 1 не даёт Go стартовать с `VECTOR_INDEX_MIN_ROWS=1e9` | принято | P2.0 правит DV-09 фазы 1 (0 или ≥1e9) и проверяет старт и отсутствие `idx_mu_emb_*`; P2-DV-13 удалён; §2 п.5 исправлен (Python планирует покрытие на каждом retain, ME:24763+) |
| F4 | `PATCH /memories/{id}` и reprocess-маршрут нигде не запланированы | принято | задача P2.30b (+700 строк, 1.5 дня), часть G2-full |
| F5 | без коалесцера меняются строки `llm_requests`, которые G2.4 сравнивает точно | принято | подтверждено кодом (embedding_coalescer.py:211–215, embedding_utils.py:163); scope `embedding_*` сравнивается суммами, P2-DV-2 и решение 8 дополнены |
| F6 | trigram-проба рвёт ничьи случайным `e.id` | принято | подтверждено 04 §6.2 п.3–4; RP-5 + P2-DV-15 (тай-брейк по имени), lint корпуса и сценарий `entity-tie`; решение 1 исправлено |
| F7 | правило DV-9 непроверяемо и противоречит допуску 1e-12 | принято | вариант (a): semantic `float_tol: 1e-5` (уточнено замером P2.21) и исключение полосы у 0.7 в `tables.yaml`; temporal/causal остаются на 1e-12 |
| F8 | mock-гейт недетерминирован, случайные векторы не дают связей | принято | G2.3 на лексических эмбеддингах devstub, `--python-control 2`, RP-2 на Python всегда |
| F9 | outbox-путь не проверяется ни одним гейтом | принято | семейство сценариев `webhook` (sync retain, `WORKER_ENABLED=false`, сравнение pending `webhook_delivery`); доставка — фаза 4 |
| F10 | сценарий склейки append зависит от тика опроса | принято | шаги `WORKER_ENABLED=false` → append ×N → рестарт с воркером; правило lint для тега `fold` |
| F11 | пути ошибок извлечения не проверяются end-to-end | принято | задача P2.34b (`corpus/retain-faults`, записи против скриптового devstub, CLOUD-OK), входит в G2-prod |
| F12 | стартовые пробы не портированы | принято | `verify_connection` и проба эмбеддингов в P2.9/P2.11, шаг старта входит в G2.4 п.1–2; альтернатива — решение 9 |
| F13 | задачи длиннее одной сессии | принято | P2.27 → P2.27a/b/c, P2.36 → P2.36 + P2.36b с таймбоксом триажа; максимум задачи — 2 дня, правило в стартовом промпте уточнено |
| F14 | «прод-путь первым» противоречит зависимостям, G2-prod требует MAC-ONLY | принято | P2.33 убран из зависимостей P2.36; G2-prod = синтетика + LoCoMo + faults; P2.37 — подпись до тени фазы 6; заодно добавлена недостающая зависимость P2.36 от P2.28 |
| F15 | дублирование артефактов фаз 0/1 и конфликт id | принято | пути переведены на `corpus/`, `recordings/`, `tools/pyoracle`, `render_goldens.py`, `dump_schemas.py`, `harness/profiles/`; id с префиксом P2-DV/P2-FC, патчи — RP-n фазы 0; строки config/operations/history/store урезаны (−1 420 строк); P2.3, P2.4, P2.5, P2.22, P2.29, P2.31 переоценены (−3 дня, а не −3…−5: новые семейства сценариев оставляют P2.1 в 1 дне) |
| F16 | приватный корпус по документам теряет границы items и историю append | принято | P2.3 строится из `task_payload` 8 дочерних операций; анонимизация — по Q4 фазы 0; проверка 38 чанков и 1 append |
| F17 | SQL Python нельзя отрендерить статически | принято | golden SQL — захват `log_statement=all` по шагам, сравнение мультимножеств в G2.3/G2.4 |
| F18 | провайдер `openrouter` для эмбеддингов не проверяется | принято | golden запроса через httpx-мок и значение GUC в P2.4/P2.11, сравнение в G2.1 |
| F19 | поведения входа retain не названы в задачах | принято частично | `_carry_document_tags_onto_appends` и `fail_on_extraction_errors` — в P2.29, сценарий append без тегов — в P2.1; `_supersede_by_newer_retain_of_same_document` стоит на пути исполнения (ME:4590), а не на пути сбоя, поэтому портируется в P2.31, а в фазу 4 уходит только сценарий с ретраем |
| F20 | новые инварианты не проверены на Python | принято | G2.5: `phase2.sql` сначала на Python-дампах; падающий на Python запрос становится сравнением с Python или строкой в deviations |
| F21 | критический путь и бюджеты фаззинга и записи не обоснованы | принято | P2.28 убран с критического пути (20.5 дня); G2.2 — 1e6 один раз, 1e5 в повторах, замер оракула в P2.5; бюджет P2.2 по замерам P0.19 |

Итог ревью: 21 принято (одно частично), 0 отклонено. Оценка фазы после правок: ≈ 21 100 строк production Go
(+≈ 9 500 тестов, ≈ 1 000 Python-инструментов), 46 задач, ≈ 59 агент-дней последовательно, критический путь
≈ 20.5 агент-дня, ≈ 5 календарных недель при трёх параллельных сессиях.

