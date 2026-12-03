# Фаза 1 — Фундамент, схема, API, банки, документы

Статус: план (планировщик, 2026-12-03), все разделы заполнены. Вход: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12), inputs/research-digest.md, заметки docs/research/01–17.

Сокращения ссылок: `NN §x` = `docs/research/NN-*.md`, раздел x. `ME` = `hindsight_api/engine/memory_engine.py`.
Все пути к Python — относительно `reference/hindsight-api-slim/hindsight_api/`.

## 1. Цель и граница фазы

**Цель.** Поставить фундамент, на котором строятся все следующие фазы, и довести до паритета с Python 1.3.0
ту часть HTTP API, которая не требует LLM: схема БД, банки, документы, чтение памяти, операции, статистика.
В конце фазы Go-сервер открывает копию production-БД familyclaw без единого DDL и отвечает на все
маршруты фазы так же, как Python.

**Входит.**

1. Фундамент (D2), каждый пакет проверен дифференциальным фаззингом против CPython с нулём расхождений:
   `internal/pyfmt`, `internal/pyjson`, `internal/pyre`, `internal/pyiso`, `internal/ids`,
   `internal/tokenizer` (14 §11, 10 §12, 08 §16, 01 §7, 15 §1/§7, 16 §7). `internal/clock`, `tools/pyoracle`,
   `internal/harness/oracle`, `go.mod`, `.golangci.yml` и `hsrun` уже сделаны в фазе 0 (P0.1, P0.3, P0.13);
   фаза 1 их только расширяет.
2. Конфигурация: сохраняемые env-переменные (08 §11.2) плюс все 64 поля `_CONFIGURABLE_FIELDS` (08 §11.1), в том
   числе поля отброшенных возможностей (их значения инертны, но видны в `GET /config`); разбор с Python-семантикой,
   резолвер global ← bank (08 §12), проверка `memory_defense` через `parse_policy` (16 §8).
   Определение размерности эмбеддингов и `embedding_model_id` на старте (таблица `MODEL_DIMENSIONS`,
   `EMBEDDINGS_OPENAI_DIMENSIONS`, пробный запрос `["test"]`), без которых нельзя создать `vector(N)` и
   GUC `hindsight.embedding_model` (P1.35).
3. Аутентификация по API-ключу и режим без аутентификации (08 §13, 01 §4.4).
4. Схема (D8): встроенный bootstrap-DDL из `pg_dump` Python 1.3.0, проверка ревизии и отпечатка, advisory
   lock, сверка размерности и native text search, процедуры, per-bank HNSW-индексы (03 §2.2, §3, §5).
5. Пул pgx + GUC на каждом соединении, включая `hindsight.embedding_model` (03 §5, 10 §8, 12 §0).
6. Соглашения слоя хранения `internal/store/pg` (03 §6, 11 §5 риск 1, 16 §6).
7. HTTP-каркас (D3): упорядоченный Starlette-совместимый роутер, FastAPI-совместимый биндер/валидатор,
   золотые 422, X-Ignored-Params, алиасы банков, admission, gzip, errmap, `BASE_PATH` (префикс маршрутов);
   `/openapi.json`, `/docs`, `/docs/oauth2-redirect`, `/redoc` отдают те же байты, что запущенный эталон
   (снимок проверки C3 фазы 0, по варианту `BASE_PATH`), а не закоммиченный `hindsight-docs/static/openapi.json`
   (01 §3, §3.4, §4.4, §6, §7).
8. Структуры ответов с `null` и порядком полей pydantic (01 §4.4, 15 §3).
9. Маршруты фазы (≈52 операции из 132 в `openapi.json` + скрытый `GET /v1/version`):
   - мониторинг: `/health`, `/health/ready`, `/health/live`, `/version`, `/v1/version`, `/metrics` (01 §2, 17 §1);
   - банки: список, PUT/PATCH/DELETE, `DELETE /memories` (очистка), stats, memories-timeseries, aliases (4),
     config (3), `/v1/bank-template-schema`, 410-заглушки profile/background, `POST /health/llm` при выключенном флаге
     (01 §2, §4.6, §4.7; 11 §2.4, §2.8; 12 §4; 16 §2);
   - документы: список, GET, PATCH (теги/scopes), DELETE с каскадом, chunks, chunk по id, history, `/tags`
     (01 §4.6; 11 §2.3, §2.7; 16 §5);
   - память: `/memories/list`, `/memories/{id}`, `/memories/{id}/history`, `/graph` (11 §2.6, §2.7; 16 §6);
   - сущности: список, деталь, граф сущностей, 410 на regenerate (12 §1; 16 §6);
   - операции: list/get/cancel/retry/delete (12 §6.5, 10 §6);
   - журнал LLM-запросов и аудит: чтение + запись аудита декоратором (11 §2.7, 01 §4.3);
   - `POST /prompts/preview` — только каркас: модель запроса, валидация, 404 банка, разрешение конфига;
     рендер подключается в фазах 2/4/5 (11 §2.6, 09 §1);
   - `GET /document-transfer` (410);
   - отложенные возможности с флагом в конфиге принудительно выключены в Go (DV-04), и маршруты отвечают так же,
     как Python с выключенным флагом: 22 knowledge-bank → 404 `{"detail":"Not Found"}` (`knowledge/routes.py`
     `_require_enabled`); `files/retain` → 404 с текстом про `ENABLE_FILE_UPLOAD_API`; шесть L-маршрутов
     (`POST /document-transfer`, `POST /document-transfer/export`, `POST /transfer/export`, `POST /transfer/import`,
     `POST /clone`, `GET /v1/default/files/download/{key:path}`) → 404 с фиксированными текстами
     export/import/clone (01 §4.6; `http.py` ~8645, 8700, 8780, 8878, 8982, 9093), в том же месте обработчика,
     что в Python (после зависимостей); `GET /attachments/{id}` (флага нет) → 404 `Attachment not found`
     (01 §2, §4.4, §4.6; D9).
10. Каскады удаления, которые требуют общих примитивов будущих фаз: зачистка устаревших наблюдений
    (`delete_stale_observations_for_memories`, `pg/writes.py:240-335`), очереди relink/entity-prune с
    декрементом `mention_count`, постановка consolidation/graph_maintenance/refresh в `async_operations`
    в порядке Python (11 §2.3, §2.4; 16 §6; 06 §4.3; 04 §7.1; 12 §6.1, §6.3).

**Не входит** (куда уходит):

- retain, `PATCH /memories/{id}` (curation с эмбеддингами), reprocess, dry-run-extract, рендер prompt preview
  для retain → фаза 2 (11 §2.5, §2.6; 04);
- recall, tokenize_query-валидатор `RecallRequest` → фаза 3 (05; 01 §4.1);
- воркер/поллер, webhooks (CRUD и доставка), observations-обслуживание (`/observations*`, `/consolidat*`,
  `DELETE /memories/{id}/observations`, `/observations/tree`) → фаза 4 (07; 11 §2.4; 12 §1);
- reflect, mental models, pages, directives, импорт/экспорт шаблонов банка (`/import`, `/export`), MCP → фаза 5
  (06; 12 §2–§5; 02);
- transfer, admin CLI → «позже» (12 §7–§8); knowledge banks, attachments, file parsers → отложены (D9).
  Решение D9 по transfer: в фазе 1 — только ответы «флаг выключен» (см. выше); полная реализация — «позже»;
  SciFact-гейт засевает банк через Python на общей БД (фаза 6, DV6-06). Вопрос В6 (§8).

**Состояние воркера.** В фазе 1 поллер не запускается: операции, которые ставят каскады, остаются `pending`.
Это осознанно: минимальный воркер (retain, graph_maintenance) подключает фаза 2 (P2.31–P2.32), консолидацию и
остальные типы задач — фаза 4. Python-сравнения фазы 1 идут с профилем
`harness/profiles/p1-ref.env` (§4.0): воркер и цикл обслуживания выключены (01 §4.4 lifespan; 13 §1.4; 07 §8).

## 2. Предусловия

Из фазы 0 (гейт фазы 0 зелёный):

1. Эталонный Python-venv собран из prod-freeze (17 Приложение A как constraints, Python 3.12.3), **не** из
   `uv.lock`: fastapi 0.165.0, starlette 1.10.0, pydantic 2.14.4, dateparser 1.5.1, toktok-rs 0.5.0 (17 F1, §2).
   Все золотые файлы фазы 1 (422, openapi, ответы) снимаются с этого venv.
2. pg0-embedded 0.18.1 (PG 18.7, pgvector 0.8.7) работает на Mac и в облачной песочнице (03 §4, 17 §2).
3. Гейт G2 фазы 0 подтвердил политику null: Python 1.3.0 отдаёт `"trace": null` в recall (01 §4.4, §8 G2).
   Если гейт показал обратное, задача P1.18 переключается на exclude-none по таблице маршрутов (01 §4.1).
4. `hsdump` (14 §8) с политикой для всех 30 таблиц, включая `bank_stats_cache` (16 §2) и
   `async_operations.result_metadata.document_events` (16 §5).
5. Автономный стенд `mock`-LLM + лексические эмбеддинги (стаб из system-tests, запущенный отдельно, 13 §1.3, §2)
   поднимает Python-сервер без ключей.
6. `docs/deviations.md` содержит раздел «Reference patches» (D5).
7. Есть процедура read-only `pg_dump` с familyclaw (префиксы `$SSH`/`$PSQL` из 17 вступление).
8. Артефакты фазы 0, которые фаза 1 **расширяет, а не создаёт заново**: P0.1 (`go.mod`, `Makefile`,
   `.golangci.yml` с `forbidigo`, `scripts/harness/guard-private.sh`, приватные пути `corpus/private/`,
   `recordings/private/`, `*.dump`); P0.3 (`internal/clock` Real/Fixed/File, `cmd/hsrun`, профили
   `harness/profiles/{exact,prod,exact-mock}.env`); P0.6–P0.8 (`hsdump`, нормализатор ответов, сценарии);
   P0.13 (`tools/pyoracle/server.py`, `internal/harness/oracle`). Переменная эталона — `$REF_PY` фазы 0.
9. Результаты проверок фазы 0 в `docs/research/18-phase0-checks.md`: C3 (снимок `GET /openapi.json` эталона,
   `testdata/openapi/`), C5 (тело стартового пробного запроса эмбеддингов), C6 (`SHOW hindsight.embedding_model`
   для `openai`+base URL и `openrouter`). Если C3 не снял `/docs`, `/redoc` и вариант с `BASE_PATH`, их снимает
   P1.16.

Если пункт 5 не готов, задача P1.32 делает его сама (+0.5 дня).

## 3. Пакеты Go и оценка строк

Оценка — строки Go, написанные руками; сгенерированный код и SQL-ассет считаются отдельно. Источник —
оценки заметок, урезанные до объёма фазы 1.

| Пакет | Что внутри | Прод | Тесты | Источник оценки |
|---|---|---|---|---|
| `internal/ids` (`internal/clock` — из P0.3) | UUID/hex с инъекцией | 60 | 50 | 14 §11 |
| `internal/embeddings/dimension` | `MODEL_DIMENSIONS`, `EMBEDDINGS_OPENAI_DIMENSIONS`, пробный запрос, `provider_name`, `embedding_model_id` | 250 | 150 | 08; 12 §0; 14 §7.4 |
| `internal/pyfmt` | `str.format` + `escape_for_prompt`, strip/isspace, split/splitlines, срезы по code point, lower/casefold, isoformat, strftime-подмножество, round-half-even, repr | 700 | 500 | 10 §12, §14; 09 (digest HIGH RISK) |
| `internal/pyjson` | упорядоченный кодер `json.dumps` (separators, indent, ensure_ascii, float repr, default=str), `OrderedMap`, декодер с сохранением порядка | 500 | 300 | 08 §16, §17; 10 §7 |
| `internal/pyre` | Unicode `\w \b \d \s`, обёртка regexp2 для lookaround | 300 | 200 | 05 (digest HIGH RISK), 16 §8 |
| `internal/pyiso` | `datetime.fromisoformat` Python 3.12 + три варианта обработки `Z` + placeholder-годы | 250 | 200 | 01 §4.1, §7 |
| `internal/tokenizer` | pkoukk/tiktoken-go, o200k/cl100k, `Count/Truncate/TruncateMany` | 120 | 250 | 15 §1, §7 |
| `internal/config` (+ сгенерированная таблица полей) | разбор env, дефолты, `StaticConfig` / `BankConfig` (все 64 настраиваемых поля), принудительно выключенные флаги, отказ на неподдерживаемые бэкенды | 1 950 (+~1 500 ген.) | 700 | 08 §11, §16 |
| `internal/configresolver` | merge, валидация обновлений, persist/reset, `parse_policy` | 1 000 | 500 | 08 §12, 16 §8 |
| `internal/db/{dburl,pg0,pool,tx,fq}` | URL, pg0 CLI, pgxpool + GUC, savepoints, `BeforeCommit`, `RetryTx` | 1 300 | 700 | 03 §10, 16 §3 |
| `internal/db/schema` (+ SQL-ассет ~1.7k строк) | bootstrap/verify/lock/dim/text-search/routines, per-bank индексы | 1 100 | 600 | 03 §10 |
| `internal/store/pg` (часть фазы 1) | banks, documents, curation, counts, operations, tags, time filter, graph view, sweep/enqueue | 2 400 | в интеграционных | 16 §6, §7; 11 §2.3–§2.7; 03 §6.2 |
| `internal/httpapi/{router,middleware,admission,errmap,binding}` | каркас HTTP, `BASE_PATH`, снимки `/openapi.json`/`/docs`/`/redoc` | 2 150 | 1 500 | 01 §7 |
| `internal/httpapi/apireq` | oapi-codegen v2.9 `nullable-type` (~9.5k ген.) + `ApplyDefaults`/`Validate` | 800 | в binding | 01 §6, §7 |
| `internal/httpapi/apiresp` | генерация из снимка C3 (`testdata/openapi/served.json`) в порядке свойств (~4k ген.) + ручные OpenRow | 300 | 200 | 01 §4.2, 15 §3 |
| `internal/httpapi/handlers` (≈60 из 102) | обработчики маршрутов фазы + ответы «флаг выключен» для transfer/files | 2 450 | в httpdiff | 01 §7 (4 500 на все) |
| `internal/auth/apikey`, `internal/engine` (каркас) | ключ, ленивый `Authenticate`, типизированные ошибки, health | 720 | 300 | 08 §16, 10 §12 |
| `internal/banks` (+aliases, caches, bank_life, config glue) | lazy create, delete/clear, list, update, aliases, кэши | 1 900 | 800 | 11 §3, 12 §10, 16 §2 |
| `internal/operations` (+metadata, submit-подмножество) | list/get/cancel/retry/delete, агрегация родителя, enqueue | 1 300 | 600 | 12 §10, 10 §6, 16 §5 |
| `internal/documents` (+history read) | get/list/chunks/chunk/history/PATCH/DELETE | 1 000 | 500 | 11 §3, 16 §5 |
| `internal/memories`, `internal/observations/history` | list/get, история наблюдения | 300 | 200 | 11 §2.7, 16 §6 |
| `internal/entities`, `internal/graphview` | список/деталь/граф сущностей, `/graph` | 600 | 300 | 10 §2.21, 12 §1, 16 §6 |
| `internal/tags` | `TagsMatch`, union `TagGroup`, SQL-построители, fuzzy-резолюция, триграммы | 600 | 300 | 05 §7, §10 |
| `internal/stats` (+ листинг тегов) | stats + кэш-таблица, timeseries, `/tags` | 650 | 300 | 12 §4, §10; 16 §6 |
| `internal/llmtrace`, `internal/audit` | чтение + декоратор записи аудита | 700 | 300 | 11 §2.7, 01 §4.3 |
| `internal/prompts/preview` (каркас) | модель, валидация, конфиг | 150 | 100 | 11 §2.6 |
| `cmd/hindsight-api` | флаги, pre-bind probe, сигналы, порядок старта | 300 | 100 | 01 §1.1 |
| `tools/*` | реестры `pyoracle` (расширение P0.13), `schemasnap`, `schemadump`, `routesgen`, `genresp`, `configscan`, `specdiff`, `httpdiff` (+ классы формы времени), `splitproxy`, `funcscan`, Go-режим `hsrun` | 2 750 | — | 03 §10, 01 §8, 13 §5.1 |
| **Итого** | | **≈26 050** (прод ≈23 300 + tools ≈2 750) | **≈8 450** | |

Сгенерированный код ≈15k строк (oapi-codegen + `genresp` + таблица конфига) и SQL-ассет ≈1.7k не входят в итог.

**Переоценка против исходного документа.** Исходная оценка фазы 1 — 0.5–1 неделя (brief, «Phases & gates»).
Она занижена в 3–4 раза:

- только HTTP-слой по 01 §7 — 8 100 строк + 3 000 тестов; только слой БД по 03 §10 — 7 400; конфиг по 08 §16 —
  2 900; заметка 16 §11 добавила 3 300 строк, которых не было в 01–15, и большая их часть (aliases, кэши,
  curation SQL, counts, document history, time filter) нужна именно в фазе 1;
- фаза 1 по этому плану — ≈34.5k строк руками (прод + tools + тесты), то есть треть всего диапазона 70–100k;
  исходный план отводил ей около 10 % времени;
- темп исходного документа (70–100k за 6–9 недель ≈ 1.3–1.9k строк на день цикла) даёт для 34.5k строк
  18–27 дней цикла; оценка снизу по задачам (§4) — ≈39 дней цикла последовательно (после ревью: −0.75 дня за
  счёт того, что фаза 0 уже дала каркас, часы и оракул; +2.75 дня на определение размерности эмбеддингов,
  Go-режим `hsrun` и профиль `p1-ref`, 64 поля конфига, transfer-ответы, `BASE_PATH`, генератор списка функций,
  рецепт засева).

**Итог: ≈39 дней цикла последовательно; при трёх параллельных сессиях (фундамент / БД+конфиг / HTTP-каркас,
затем домены) критический путь ≈20–22 дня цикла ≈ 4 календарные недели.** Веха 1A (прод-путь, см. §4 и
Приложение A) — ≈14–15 дней критического пути: до P1.20 ≈8.5 дня (треки D+C и H с P1.19 в 1A).

Побочный вывод для общей оценки: если фаза 1 — ≈34.5k, итог порта будет у верхней границы 70–100k или выше.

Допущение: «день цикла» = 8 часов работы автономного агента с проверками; оценки задач в §4 даны в днях
цикла и строках.

## 4. Задачи

### 4.0 Общие соглашения для всех задач

- Переменные окружения тестов: `$REF_PY` — python эталонного venv фазы 0 (имя из фазы 0); `HS_PG_URL` —
  тестовый Postgres (pg0 0.18.1); `HS_PY_URL` / `HS_GO_URL` — запущенные Python- и Go-серверы. Теги сборки:
  `oracle` (дифференциальные тесты против CPython через `internal/harness/oracle`), `integration` (нужен Postgres).
- **Профиль эталона фазы 1** `harness/profiles/p1-ref.env` (создаёт P1.19) = `exact-mock.env` фазы 0 плюс:
  `HINDSIGHT_API_WORKER_ENABLED=false`; `CONSOLIDATION_RECONCILE_INTERVAL_SECONDS=0`,
  `RETENTION_SWEEP_INTERVAL_SECONDS=0`, `OPERATION_CLEANUP_INTERVAL_SECONDS=0`, `ATTACHMENT_SWEEP_INTERVAL_SECONDS=0`,
  `MENTAL_MODEL_REFRESH_TICK_SECONDS=0` (тогда `MaintenanceLoop._any_job_enabled()` ложно и цикл не стартует,
  `engine/maintenance.py:214-226`; интервалы `1e9` из `exact.env` этого не дают — стартовый тик всё равно
  выполняется, 14 §9); `MCP_ENABLED=false`, `ENABLE_KB=false`, `ENABLE_FILE_UPLOAD_API=false`,
  `ENABLE_DOCUMENT_EXPORT_API=false`, `ENABLE_DOCUMENT_IMPORT_API=false`; `BANK_INFO_CACHE_TTL_SECONDS=0`,
  `BANK_ALIAS_CACHE_TTL_SECONDS=0`, `BANK_STATS_CACHE_TTL_SECONDS=0`; `VECTOR_INDEX_MIN_ROWS=0` (фазе 1 нужен
  eager-путь индексов; recall в фазе нет); `PYTHONHASHSEED=0`, `TZ=UTC`. Вариант `p1-ref-noindex.env` = то же +
  `VECTOR_INDEX_MIN_ROWS=1000000000`. Go читает тот же файл. Старт эталона проверяет, что цикл выключен:
  `hsrun` ждёт строку `Maintenance loop not started: no jobs enabled` (уровень debug) или вызывает
  `_any_job_enabled()` через оракул — иначе отказ. Если валидатор конфига не принимает 0 для какого-то
  интервала, это фиксируется в P1.19, и профиль подбирает значение, при котором `_any_job_enabled()` ложно.
- **Как сравниваются Python и Go.** Каждое сравнение Python↔Go (`httpdiff`, `TestScenarioVsPython`,
  `TestCascadePrimitivesVsPython`, G1.4–G1.9) идёт через `hsrun` с профилем `p1-ref` (или `p1-ref-noindex`):
  два экземпляра Postgres под libfaketime с **одним** файлом часов, оба восстановлены из одного `pg_dump`-сида;
  Python запускается прямым exec (14 §6.2), Go — с `HINDSIGHT_GO_CLOCK_FILE` на тот же файл. Тесты и `httpdiff`
  серверы сами не запускают. Времена в `hsdump` и ответах — `T0+<s>` (14 §8.3). Исключение — G1.4 (копия прода,
  реальные часы): времена по политике прод-режима `R<rank>` (14 §8.3).
- Каждая функция, перенесённая из Python, получает строку в `docs/port-map.tsv`
  (`go_symbol \t python_file:line \t task_id`). Ссылки на Python в комментарии кода не пишутся.
- SQL переносится дословно (03 §6.2); единственное разрешённое изменение — имя схемы всегда в кавычках
  (03 §3.3, отклонение DV-07). `ORDER BY`-тайбрейкеры не добавляются без записи в deviations (11 §5 риск 8).
- Все сортировки стабильные, ключ как в Python; итерация по map Go не влияет на вывод (14 §11 правила 1–2).
- `time.Now`, `time.Since`, `uuid.New` запрещены вне `internal/clock` и `internal/ids` (правило `forbidigo`
  из P0.1, расширенное в P1.1).
- Метки: **[1A]** — прод-путь и каркас (веха 1A), **[1B]** — остальные маршруты фазы. Метка места:
  **CLOUD-OK** или **MAC-ONLY** (D11).
- Расхождение с Python, принятое задачей, сначала попадает строкой в `docs/deviations.md` (D12).

### 4.1 Трек F — фундамент (D2)

**P1.1 Расширение каркаса фазы 0** [1A] CLOUD-OK — 0.25 дня, ~150 строк (сессия F).
Сделать (каркас `go.mod`, `Makefile`, `.golangci.yml`, `guard-private.sh` уже есть из P0.1 — не пересоздавать):
добавить `uuid.New`/`uuid.NewString` в правило `forbidigo` (разрешено в `internal/ids`); цели `Makefile`
`test-oracle`, `test-integration`, `gate-p1-cloud`, `gate-p1-mac`, `gate-p1a`; `NOTICE` с MIT Vectorize, если P0.1
его не создал; `tools/funcscan` — механический список функций фазы: обход AST/вызовов от обработчиков маршрутов
фазы 1 в `api/http.py` в `memory_engine.py` и `memories/pg/*.py` (диапазоны 11 §2) → `docs/plan/phase-1-functions.tsv`
плюс ручной `docs/plan/phase-1-functions.exclude.tsv` (функция, причина: отложено/отброшено/другая фаза).
Приватные данные фазы 1 лежат только в путях фазы 0 (`corpus/private/`, `recordings/private/`, `*.dump`).
Вход: P0.1; 14 §11; 11 §2. Выход: правки `.golangci.yml`, `Makefile`, `tools/funcscan`, два TSV.
Проверка: `make lint test` → exit 0; файл-приманка с `uuid.New()` в `internal/x` даёт ошибку линтера;
`go run ./tools/funcscan --check` воспроизводит `phase-1-functions.tsv` побайтно.

**P1.2 Реестры оракула фазы 1** [1A] CLOUD-OK — 0.25 дня, ~150 строк Python (сессия F).
Сделать: в существующий `tools/pyoracle/server.py` (P0.13) добавить пространства реестра `pyfmt.*`, `pyjson.*`,
`pyre.*`, `pyiso.*`, `tokenizer.*`, `tags.*`, `config.*`, `routing.*` (заготовки; функции наполняют задачи-владельцы).
Go-сторона — существующий `internal/harness/oracle`; второй клиент не заводится.
Вход: P0.13; 15 §1, §4. Выход: правки `tools/pyoracle/**`.
Проверка: `$REF_PY -I tools/pyoracle/selftest.py` и `go test ./internal/harness/oracle -run TestRoundTrip` зелёные.

**P1.3 `internal/ids`** [1A] CLOUD-OK — 0.25 дня, ~60 + 50 строк (сессия F).
Сделать: `ids.NewUUID/NewHex` с инъекцией источника. `internal/clock` (Real/Fixed/File, `HINDSIGHT_GO_CLOCK_FILE`)
берётся из P0.3 без изменений.
Вход: 14 §11; P0.3. Выход: `internal/ids`.
Проверка: `go test ./internal/ids` — детерминированный источник даёт заданную последовательность.

**P1.4 `internal/pyfmt`, часть 1: `str.format` и `escape_for_prompt`** [1A] CLOUD-OK — 1.25 дня, ~400 + 300 строк.
Сделать: движок `Format(template, args, kwargs)` с семантикой CPython: `{{`/`}}`, позиционные/именованные поля,
атрибуты и индексы, `!r/!s/!a`, мини-язык формата для str/int/float, виды ошибок `KeyError`, `IndexError`,
`ValueError` с текстом Python; `EscapeForPrompt` с асимметрией, описанной в 09 (digest: `{{y}}` → `{y}` в
consolidation, `{{{c}}}` → KeyError).
Вход: 09 (раздел про `prompt_utils`, digest HIGH RISK 1), 10 §14 п.1. Выход: `internal/pyfmt/format.go`, `escape.go`.
Проверка: `go test -tags oracle ./internal/pyfmt -run 'TestOracle/(Format|Escape)' -oracle.n=100000` →
0 расхождений по байтам результата и по типу ошибки; корпус включает фигурные скобки в каждой позиции,
кириллицу, эмодзи, `{0!r:>10}`.

**P1.5 `internal/pyfmt`, часть 2: текстовые, временные и числовые примитивы** [1A] CLOUD-OK — 1.25 дня, ~300 + 200 строк.
Сделать: `Strip/LStrip/RStrip` (набор `str.isspace`, включая U+001C–U+001F), `Split()`, `SplitLines`,
срезы по code point, `Lower/Upper/CaseFold` (таблицы Python, `"İ".lower()` = 2 code point, `"ß".casefold()` = `ss`),
`Isoformat` (datetime/date/time, микросекунды опускаются при нуле, смещение `+00:00`), подмножество `strftime`
(форматы, найденные `grep -rn "strftime(" hindsight_api/` по сохраняемому коду), `RoundHalfEven` для `round(x)` и
`round(x, n)` (корректно округлённая десятичная семантика CPython), `Repr` для str/list/dict/float/None/bool,
`FloatRepr` (кратчайший round-trip).
Вход: 10 §2.4, §14 п.1; 11 §2.5, §5 риски 3, 5; 05 §7 (casefold). Выход: файлы в `internal/pyfmt`.
Проверка: `go test -tags oracle ./internal/pyfmt -run TestOracle -oracle.n=100000` → 0 расхождений по каждой
цели (строки печати: цель, случаев, расхождений); `RoundHalfEven` проверяется на сгенерированных `x.5`-случаях
(10 §15 п.1).

**P1.6 `internal/pyjson`** [1A] CLOUD-OK — 1 день, ~500 + 300 строк.
Сделать: `OrderedMap`, `Dumps(v, Options{Separators, Indent int|string, EnsureASCII, DefaultStr})` с поведением
`json.dumps`: float repr (`1e+20`, `Infinity`, `NaN`), без HTML-экранирования, `U+2028/2029` как в Python,
`default=str` для datetime (`str(datetime)` = isoformat через пробел), порядок вставки; декодер, сохраняющий
порядок ключей (`json.Decoder.Token`). Политика одиночных суррогатов фиксируется здесь по оракулу (DV-12).
Вход: 08 §16, §17 п.2; 10 §7; 02 (digest HIGH RISK). Выход: `internal/pyjson`.
Проверка: `go test -tags oracle ./internal/pyjson -run TestOracle -oracle.n=100000` → 0 расхождений на случайных
JSON-деревьях с Unicode, вложенностью ≤ 6, float из `struct.unpack('d', random_bytes)`, во всех режимах
(`separators` по умолчанию и `(",", ":")`, `indent` 1/2, `ensure_ascii` True/False).

**P1.7 `internal/pyre`** [1B] CLOUD-OK — 0.75 дня, ~300 + 200 строк.
Сделать: Unicode-классы как в модуле `re` Python (`\w` = `str.isalnum()` или `_`, `\d` = Nd, `\s`, `\b`),
`FindAllWords`, `SubNonWord` (для `tokenize_query`: `re.sub(r"[^\w\s]", " ", q.lower()).split()`), обёртка
`regexp2` для паттернов с lookaround (нужна позже для memory defense, 16 §8). Перевода конкретных
паттернов в этой задаче нет.
Вход: 05 (digest HIGH RISK о RE2), 16 §7 (tokenize_query), 16 §8. Выход: `internal/pyre`.
Проверка: `go test -tags oracle ./internal/pyre -run TestOracle -oracle.n=100000` на случайном Unicode
(все плоскости BMP + эмодзи) → 0 расхождений для `\w+`, `\d+`, `\s+`, `\b`-разбиения и `tokenize_query`.

**P1.8 `internal/pyiso`** [1A] CLOUD-OK — 0.5 дня, ~250 + 200 строк.
Сделать: грамматика `datetime.fromisoformat` Python 3.12.3 (17 F1), три обработки `Z`
(`_parse_iso_datetime` — только хвостовой `Z`; retain/recall — `replace("Z", "+00:00")` везде), naive → UTC там,
где так делает Python, `is_placeholder_date`, тексты ошибок 400/422 из 01 §4.1.
Вход: 01 §4.1, §7, §8 G5. Выход: `internal/pyiso`.
Проверка: `go test -tags oracle ./internal/pyiso -run TestOracle -oracle.n=100000` → совпадают accept/reject и
байты `isoformat()` результата, 0 расхождений.

**P1.9 `internal/tokenizer`** [1B] CLOUD-OK — 0.5 дня, ~120 + 250 строк.
Сделать: обёртка `pkoukk/tiktoken-go` v0.1.8 + offline loader; `Count`, `Truncate` (обрезка по границе символа,
отрицательный бюджет → 0), `TruncateMany`; `o200k_base` по умолчанию, `cl100k_base` только для точных имён из
`MODEL_DIMENSIONS`; неизвестная кодировка — ошибка старта.
Вход: 15 §1, §3, §7. Выход: `internal/tokenizer` + корпус в `testdata/tokenizer/`.
Проверка: `go test -tags oracle ./internal/tokenizer -run TestOracle -oracle.n=100000` против toktok 0.5.0:
0 расхождений в `Count` (o200k, cl100k) и `Truncate` при бюджетах {0, 1, 5, 64, 8192} (гейт 15 §7 п.1, перенесён
сюда из фазы 2 по D2).

### 4.2 Трек D — схема и БД (D8)

**P1.10 Инструменты снимка схемы** [1A] CLOUD-OK — 1 день, ~400 строк.
Сделать: `tools/schemasnap` — запускает `run_migrations_for_schemas` эталонного venv на чистом pg0 0.18.1 для
матрицы {dim 384, 1536} × {настроенная схема `public`, дополнительная схема `tenant_a`, мигрированная второй},
снимает `pg_dump --schema-only --no-owner --no-privileges`, чистит (`\restrict`, `SET`, комментарии) и превращает в
шаблоны `internal/db/schema/ddl/*.sql.tmpl` (схема и размерность — параметры). `cmd/schemadump` — канонизатор из
03 §7 (замена `idx_mu_emb_*_<uid>` на `<bank_id>` через `banks.internal_id`) и печать отпечатка каталога.
Вход: 03 §3.1, §3.2, §5, §5.3, §7, §9 (рецепт запуска). Выход: два инструмента, шаблоны, `testdata/schema/*.canon.sql`.
Проверка: `make schema-snapshot && git diff --exit-code internal/db/schema/ddl` (повторный запуск воспроизводит
шаблоны); `go run ./cmd/schemadump --url $PY_1536 | diff - docs/research/03-schema-public-1.3.0-dim1536.sql`
после той же канонизации → пусто.

**P1.11 Пул, транзакции, URL, pg0** [1A] CLOUD-OK — 1.25 дня, ~1 300 + 700 строк.
Сделать: `internal/db/dburl` (нормализация `postgresql+asyncpg`, `ssl`→`sslmode`, формы `pg0…`); `internal/db/pg0`
(exec CLI `start/info/stop`, «already running», 5 повторов с backoff 4 с ×2, остановка только если запускали
сами, `PG0_EXECUTABLE`); `internal/db/pool` (pgxpool min 5 / max 100, acquire 30 с, `QueryExecModeExec` для всех
запросов, `AfterConnect` с одним `SELECT set_config(...)` и кэшем отвергнутых GUC (42704/42602), GUC из 03 §5:
`hnsw.ef_search=200`, `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`, `statement_timeout`,
`pg_trgm.similarity_threshold`, `jit=off`, `hindsight.embedding_model=<provider>:<model>:<dim>`; `TimeZone`
не задаётся (11 §5 риск 4); после отменённого запроса `SELECT 1`); `internal/db/tx` (вложенные транзакции =
savepoint, `BeforeCommit(key, ids, fn)` с объединением и сортировкой, rows-affected, unnest bulk insert);
`internal/db/fq` (схема из context, `Table`, `StoreTable`, `Routine`); `RetryTx` и `AcquireWithRetry` с набором
ошибок из 16 §3 (40P01, 53300, обрывы соединения).
Вход: 03 §4, §5, §6.2; 10 §8 п.5; 16 §3; 12 §0 (reembed-guard). Зависит от P1.10, P1.14 (значения GUC из
конфига: `hnsw.*`, `statement_timeout`, порог `pg_trgm` из `entity_trgm_probe_threshold`), P1.35
(`embedding_model_id`). Выход: пять пакетов.
Проверка: `go test -tags integration ./internal/db/...`: `SHOW` каждого GUC на соединении из пула равен значению,
которое ставит Python (таблица снята в оракуле из `_init_connection` при том же конфиге); отвергнутый GUC не
ломает acquire; `BeforeCommit` выполняется последним и в сортированном порядке ключей; savepoint-откат не
удаляет id (03 §6.2); `pg0://hs-go-test:55499` поднимает и останавливает экземпляр.

**P1.12 Старт схемы: bootstrap / verify / reconcile** [1A] CLOUD-OK — 2 дня, ~1 100 + 600 строк.
Сделать: `internal/db/schema` по алгоритму 03 §5: session advisory lock `int.from_bytes(sha256(schema)[:8]) % 2**31`
(1466012922 для `public`) с опросом 0.5 с и `COMMIT` между опросами; расширения в `public`; ревизия:
нет таблицы → bootstrap из шаблона и `INSERT alembic_version 'kbtok1a2b3c4'`; head → verify по отпечатку каталога
(без `idx_mu_emb_*`, с вариантом имени индекса mental_models); известная старая (121 id из DAG 03 §9) → отказ с
текстом «run hindsight-api 1.3.0 once»; неизвестная или >1 строки → отказ (DV-01, DV-02); правило имени
индекса 384 (03 §3.2); FK `invalidated_mu_document_fkey` только если такого ограничения нет нигде в БД (03 §5.3,
DV-03); сверка размерности с точными текстами ошибок (03 §3.2); сверка native text search (03 §3.1 п.4);
процедуры: установить в настроенной схеме, удалить в остальных; per-bank индексы `create_index_without_queueing`
(savepoint, `lock_timeout = 2*deadlock_timeout`, backoff 0.1→2 с, бюджет 300 с) и удаление
`DROP INDEX CONCURRENTLY` на autocommit-соединении (03 §2.2). Отказ при `VECTOR_EXTENSION`≠pgvector,
`TEXT_SEARCH_EXTENSION`≠native (03 §9; DV-09). `VECTOR_INDEX_MIN_ROWS`: `0` — eager-индексы, как в проде;
`≥ 1000000000` (значение всех exact-профилей: 14 §9, `exact.env`, `exact-mock.env`) — Go стартует, не создаёт
per-bank индексы в `_ensure_bank_exists` и не ставит `vector_index_maintenance` (Python при этом пороге тоже
не строит индексов и не создаёт строк: `per_bank_indexes_are_eager()` ложно, а счётчики строк ниже порога;
`_vector_index.py:283`, ME ~24802, 24920); `0 < N < 1000000000` — ленивые индексы реально строились бы → отказ на
старте (подслучай DV-09; источник отказа — 16 §10). Строка DV-09 поэтому правится в фазе 1, а не в P2.0.
Размерность и `embedding_model_id` берутся из P1.35; на пустой БД bootstrap создаёт `vector(N)` с этой
размерностью. `RUN_MIGRATIONS_ON_STARTUP=false` → только verify (никакого bootstrap и DDL; пустая БД → отказ с
текстом, который запишет DV-17), `true` (по умолчанию) → алгоритм выше.
Вход: 03 §2–§5, §7, §9, §11; 01 §1 (`server.py`, `run_migrations_on_startup`). Зависит от P1.11, P1.14, P1.35.
Для ранней проверки отпечатка familyclaw используется уже снятый 03 §3.4 результат: schema-only дамп familyclaw
после канонизации имён `idx_mu_emb_*` равен свежему 1.3.0 (разница — только три per-bank индекса и заголовок
версии `pg_dump`). В `testdata/schema/familyclaw.fingerprint` коммитится только отпечаток каталога (без строк данных),
построенный из `docs/research/03-schema-public-1.3.0-dim1536.sql` и трёх строк индексов из 03 §3.4 с канонизированными
именами; SSH для P1.12 не нужен, задача остаётся CLOUD-OK. Полная проверка на данных — только в P1.33. Выход: `internal/db/schema`.
Проверка: `make gate-schema` (матрица G1.3 из §5) → все ячейки пусты; отпечаток bootstrap-схемы плюс три
канонических per-bank индекса равен `familyclaw.fingerprint`; дополнительно
`go test -tags integration ./internal/db/schema -run 'TestRevisionGuard|TestDimReconcile|TestConcurrentStart'`:
5 случаев ревизии дают bootstrap/ok/отказ/отказ/отказ; тексты ошибок размерности совпадают с Python байт в байт;
одновременный старт Python и Go на пустой БД — схема создана один раз, оба процесса живы.

**P1.13 Соглашения слоя хранения, теги и time filter** [1A] CLOUD-OK — 1 день, ~700 + 300 строк.
Сделать: пакет `internal/store/pg` с файлами по модулям Python (`banks.go`, `documents.go`, `curation.go`,
`counts.go`, `writes.go`, `graph.go`, `ops.go`), общий рендер строк в упорядоченные структуры; таймстемпы для полей ответа типа `str`
(например `created_at: str` банка, `http.py:2082`) — через `pyfmt.Isoformat` (`+00:00`, нулевые микросекунды
опускаются), для полей типа `datetime` — как сериализует pydantic в JSON-режиме (`Z` для UTC, P1.18); правило: таблицы `STORE_TABLES` трогает только этот пакет (03 §3.3). Перенести
`build_tags_where_clause(_simple)`, `build_tag_groups_where_clause`, union `TagGroup` (`left_to_right`), `TagsMatch`
(05 §7) и `time_filter` (whitelist полей, тексты `ValueError`, правило `IS NOT NULL`, `ORDER BY <col> DESC, id`,
16 §7).
Вход: 03 §3.3, §6.2; 05 §7; 16 §6, §7. Зависит от P1.5. Ведёт сессия F после фундамента (P1.24, P1.27–P1.29
от неё зависят). Выход: каркас `internal/store/pg`, `internal/tags/sql.go`, `internal/store/pg/timefilter.go`.
Проверка: `go test -tags oracle ./internal/tags ./internal/store/pg -run TestOracleSQL` — текст SQL и порядок
параметров совпадают с Python-построителями на сетке ≥ 10 000 входов (все 5 режимов, деревья групп глубиной ≤ 4,
пустые теги, все поля времени) — 0 расхождений.

### 4.3 Трек C — конфигурация

**P1.14 `internal/config`** [1A] CLOUD-OK — 1.75 дня, ~1 950 + 700 строк (+ ~1 500 сгенерированных) (сессия D+C).
Сделать: `tools/configscan` (AST `config.py`: имена `ENV_*`, дефолты, тип, `_CONFIGURABLE_FIELDS`,
`_CREDENTIAL_FIELDS`, функция разбора) → `internal/config/fields.gen.go`; список сохраняемых переменных из
08 §11.2 + переменные остальных областей, нужные фазам 1–5, **плюс все 64 поля `_CONFIGURABLE_FIELDS`** (08 §11.1)
с env-именем, дефолтом и разборщиком — включая поля отброшенных и отложенных возможностей
(`*_use_decision_model`, `knowledge_banks`, `mcp_enabled_tools`, `mcp_server_instructions`, `retain_strategies` …,
17 §3.3): их значения инертны, но `GET/PATCH /config` их показывает и валидирует; разбор с множествами истинности
конкретного поля (08 §11.3); типы `StaticConfig` и `BankConfig` (08 §11.3).
Политика отложенных/отброшенных возможностей:
(1) возможность выключается флагом конфига → Go **принудительно** считает флаг `false` при любом env:
`ENABLE_KB`, `ENABLE_FILE_UPLOAD_API`, `ENABLE_DOCUMENT_EXPORT_API`, `ENABLE_DOCUMENT_IMPORT_API`, а до фазы 5 и
`MCP_ENABLED`; `/version` отдаёт принудительные значения (DV-04); маршруты отвечают как Python с выключенным флагом;
(2) отброшенная возможность выключена в env (prod: `RERANKER_PROVIDER=flashrank` при `ENABLE_RERANKING=false`,
17 §1) → принять и игнорировать;
(3) отказ на старте — только для настроек без «выключенного» эквивалента: `VECTOR_EXTENSION`≠pgvector,
`TEXT_SEARCH_EXTENSION`≠native, `VECTOR_INDEX_MIN_ROWS` в `(0, 1e9)` (P1.12), сторонние `*_EXTENSION=module:Class`
кроме ApiKeyTenantExtension, `EXTERNALLY_OWNED_ROUTINES` (DV-09).
Старт и env: `.env` Go **не** читает (Python делает `load_dotenv(find_dotenv(usecwd=True), override=True)`,
13 §8; в проде `.env` нет — systemd задаёт env; DV-18); `BASE_PATH` читается и передаётся в HTTP-каркас (P1.16);
`RUN_MIGRATIONS_ON_STARTUP` — в P1.12.
Вход: 08 §11, §12, §13; 17 §1 (prod env), §3.3; 13 §1.2 (env system-tests), §8. Выход: пакет + генератор.
Проверка: `go test -tags oracle ./internal/config -run TestOracleProfiles` — для профилей {пустой, prod из 17 §1,
system-tests stub env из 13 §1.2, `exact.env`, `exact-mock.env`, `p1-ref.env`, `p1-ref-noindex.env`} разрешённые
значения всех сохраняемых полей и всех 64 настраиваемых полей равны `HindsightConfig.from_env()` (сравнение JSON по
полям, точное), кроме принудительно выключенных флагов из (1), которые сравниваются с `false`; Go стартует во всех
этих профилях и отказывает ровно в профилях из таблицы отказов (3).

**P1.15 `internal/configresolver` и `parse_policy`** [1A] CLOUD-OK — 1.5 дня, ~1 000 + 500 строк.
Сделать: `resolve_full_config` (global ← tenant(no-op) ← bank; `null` в overrides = удалить ключ; коэрсия
сохранённых значений), `validate_bank_config_updates` (кредентиалы и статические поля отвергаются; ключи как имя
поля или `HINDSIGHT_API_*`; коэрсия; entity_labels, стратегии, recall budget, длина MCP-инструкций, timezone,
disposition 1–5; кросс-валидация на проекции), `_persist_bank_config` (`FOR UPDATE` + `config || $1`,
`updated_at=now()`), reset, `parse_policy` для `memory_defense` (16 §8), проекция дефолтного шаблона для ещё
несуществующего банка (11 §2.8).
Вход: 08 §12; 11 §2.8; 16 §8. Выход: пакет. Зависит от P1.11, P1.14.
Проверка: `go test -tags 'oracle integration' ./internal/configresolver -run TestOracleUpdates` — ≥ 300
сгенерированных `updates` (валидные, неверный тип, кредентиал, статическое поле, env-имя, `null`-tombstone,
memory_defense с неизвестным exclude; генератор покрывает **каждый** из 64 настраиваемых ключей, включая ключи
отброшенных возможностей): совпадают принят/отвергнут, текст ошибки и итоговый разрешённый конфиг (JSON, точно,
множество ключей разрешённого конфига равно Python).

**P1.35 Размерность эмбеддингов и `embedding_model_id`** [1A] CLOUD-OK — 0.75 дня, ~250 + 150 строк
(сессия D+C; новая после ревью, номер в конце, чтобы не сдвигать ссылки; выполняется после P1.14 и до P1.11).
Сделать: минимальный `internal/embeddings/dimension`: таблица `MODEL_DIMENSIONS` (только голые имена
`text-embedding-3-small/-large`, `text-embedding-ada-002`, `engine/embeddings.py:1001-1005`), приоритет
`EMBEDDINGS_OPENAI_DIMENSIONS` → таблица → пробный запрос `{"model": …, "input": ["test"]}` (+ `extra_body`) с тем же
телом, что Python (`encoding_format: "base64"` по C5), с ретраями как `acall_with_retry` (`:1120-1127`);
`provider_name` для `openai` и `openrouter` и `embedding_model_id = <provider_name>:<model>:<dim>`
(`:2560-2567`). Прод-модель `openai/text-embedding-3-small` в таблице нет — прод-Python пробует OpenRouter при каждом
старте (17 §1: «auto-detected 1536»); Go делает так же. Жёстко прописывать 1536 нельзя.
Вход: 08 (провайдеры эмбеддингов); 10 §8 п.2 (`init_embeddings` в `initialize`); 03 §5 (GUC); 12 §0; 14 §7.4;
C5, C6 фазы 0. Зависит от P1.14. Выход: `internal/embeddings/dimension`.
Проверка: `go test -tags integration ./internal/embeddings/dimension` через `hsrun` с `p1-ref`: тело пробного
запроса в журнале `hsreplay` у Go и Python побайтно равно (C5); `SHOW hindsight.embedding_model` на соединении Go
равно значению из C6 для `openai`+base URL и для `openrouter` (второй случай — по таблице C6, без сети).
Следствие для G1.4: на копии familyclaw пробный запрос идёт в OpenRouter (ключ из 1Password, MAC-ONLY) или задаётся
`EMBEDDINGS_OPENAI_DIMENSIONS=1536` как отклонение стенда (если класс `openrouter` его читает — проверить в P1.33).

### 4.4 Трек H — HTTP-каркас (D3)

**P1.16 Реестр маршрутов, роутер, middleware, admission, errmap** [1A] CLOUD-OK — 1.75 дня, ~1 250 + 800 строк (сессия H).
Сделать: `tools/routesgen` — выгружает из Python `app.routes` (в порядке регистрации, включая knowledge-router)
метод, regex пути, имя обработчика, известные query/path/body-параметры (с под-зависимостями и алиасами,
01 §3.1), `status_code`, модель ответа → `internal/httpapi/routes.gen.go` и `docs/routes.tsv` с колонками
`phase`, `status ∈ {implemented, stub-501, flag-off, deferred-404, gone-410, partial}` (каждый из 7 L-маршрутов —
строка со статусом `flag-off` или `gone-410`). Роутер (01 §3.4): первый полный матч по
порядку, `:path` = `.*`, матч по декодированному пути, 404/405+`Allow`/307. Middleware: observability (шаблон
маршрута, `x-ignored-params` с санацией `' '..'~'`), gzip ≥ 1024 (01 §4.4), разбор `Authorization`,
отмена по отключению клиента. Admission: 4 полосы, формула с банковским округлением, 503 + `Retry-After`, 499
(01 §1.2). Errmap: таблица 01 §4.1 через `errors.As`, SQLSTATE 22021/22P05 → 400. `/openapi.json`, `/docs`,
`/docs/oauth2-redirect`, `/redoc` — байты, которые отдаёт запущенный эталон (снимок C3 фазы 0 в `testdata/openapi/`;
если C3 снял только `/openapi.json`, `tools/specdiff capture` дотягивает остальные), по варианту `BASE_PATH`
(`""` и тестовый `/hs`; с `root_path` FastAPI добавляет `servers`). Закоммиченный
`reference/hindsight-docs/static/openapi.json` (indent 2, `_restore_binary_format`, lock-версия FastAPI) остаётся
только для генерации SDK; `apireq`/`genresp` строятся из снимка C3 (при сбое oapi-codegen на `contentMediaType` —
то же преобразование `_restore_binary_format` только на входе генератора). `BASE_PATH`: префикс всех маршрутов как
`root_path` Starlette (01 §4.4). Маршруты вне фазы отвечают 501 `{"detail":"Not implemented yet"}` (временно; не
отклонение, фазы закроют), отложенные — ответы «флаг выключен» или 404 (§1 п.9, DV-04).
Вход: 01 §1.2, §1.4, §2, §3, §4.1, §4.4; C3 фазы 0. Выход: `internal/httpapi/{router,middleware,admission,errmap}`,
генератор, `testdata/openapi/served*.{json,html}`.
Проверка: `go test -tags oracle ./internal/httpapi/router -run TestOracleRouting` — для всех 133 маршрутов и
≥ 500 враждебных путей (`/documents/a/b/chunks`, `/documents//chunks`, `%2F`, хвостовой `/`, неверный метод) статус,
выбранный маршрут и параметры совпадают с Starlette-роутером эталонного venv; `go test ./internal/httpapi/admission`
(формула, 503/499, полоса выключена при отрицательном env, 01 §8 G6); тест роутинга повторяется с
`BASE_PATH=/hs`.

**P1.17 Биндер, валидатор, 422** [1A] CLOUD-OK — 2 дня, ~1 700 + 1 000 строк (+ ~9.5k сгенерированных).
Сделать: `apireq` — oapi-codegen v2.9.0 только `models`, `nullable-type: true` (01 §6); `ApplyDefaults()` из
`default` в спецификации и `Validate()` — ~40 правил из 01 §4.1–§4.3 для моделей маршрутов фазы 1 (остальные
модели — заготовки); query-биндер FastAPI (повторяющиеся ключи, bool `true/false/1/0/yes/no/on/off`, int без
float, enum, ge/le, усечение до лимита, 01 §4.5); JSON-тело с отслеживанием присутствия и lax-коэрсиями
Pydantic (`"5"`→5, теги строкой JSON, `datetime|str`, 01 §6 пробелы 1–4); порядок «JSON-парс → зависимости
(admission/flags) → сбор всех ошибок в один 422» (01 §3.4); построитель 422 формата Pydantic v2; детектор
неизвестных параметров. `tools/g4capture` — прогоняет набор G4 (01 §8) против эталонного Python и сохраняет
золотые ответы в `testdata/golden/422/*.json`.
Вход: 01 §3.1, §3.4, §4.1–§4.7, §6, §8 G4; 17 F1 (версии fastapi/pydantic). Выход: `internal/httpapi/{apireq,binding}`,
инструмент, золотые файлы.
Проверка: `go test ./internal/httpapi/binding -run TestGolden422` — для каждого маршрута фазы 1 и каждого случая
G4: статус и строковый `detail` — точно; для списочного `detail` — точное совпадение списка `[{type, loc}]`;
доля совпавших `msg` печатается, целевое значение 100 % на 15 частых типах; каждое несовпадение `msg`, `ctx`,
`url` — строка в deviations (DV-05).

**P1.18 Структуры ответов** [1A] CLOUD-OK — 1 день, ~300 + 200 строк (+ ~4k сгенерированных).
Сделать: `tools/genresp` — Go-структуры ответов из `components.schemas` в порядке свойств снимка C3 `served.json`
(это порядок полей pydantic), без `omitempty`, nullable → указатель с выводом `null`, алиасы (`async`),
`OpenRowModel` (`extra="allow"`) → структура + упорядоченные «лишние» ключи (01 §4.2). Время: поля со схемой
`format: date-time` (тип `datetime` в модели, например `occurred_start`, `http.py:821`) → тип `apiresp.PydanticTime`,
который пишет как pydantic в JSON-режиме (`Z` для UTC, микросекунды только ненулевые); поля типа `str` с временем
внутри (например `created_at: str`, `http.py:2082`) → строка, которую сформировал движок через `pyfmt.Isoformat`
(`+00:00`). Список ручных исключений (`BankConfigResponse` с устаревшим ключом, 01 §4.2; `/graph` — сырой dict
движка, 01 §4.5).
Вход: 01 §4.2–§4.4, §6; 15 §3; снимок спецификации C3. Выход: `internal/httpapi/apiresp`.
Проверка: `go test -tags oracle ./internal/httpapi/apiresp -run TestOracleShapes` — для каждой схемы ответа
фазы 1 оракул строит экземпляр pydantic (все поля заданы; все необязательные `None`), сериализует через
FastAPI-путь; Go декодирует и кодирует обратно → байты равны (порядок ключей и `null` совпадают); среди случаев —
поля `datetime` с нулевыми и ненулевыми микросекундами, UTC и не-UTC смещением.

**P1.19 Инструменты гейтов: `specdiff`, `httpdiff`, Go-режим `hsrun`, профиль `p1-ref`** [1A] CLOUD-OK — 1.75 дня, ~1 300 строк (сессия H).
Сделать: `harness/profiles/p1-ref.env` и `p1-ref-noindex.env` (§4.0) с проверкой «цикл обслуживания выключен»;
Go-режим `hsrun` (`--server go`: запуск бинаря с `HINDSIGHT_GO_CLOCK_FILE`, тем же env-профилем и своим
экземпляром Postgres под тем же файлом часов; `hsrun pair` — два сервера из одного `pg_dump`-сида).
`tools/specdiff` (G1.5) работает по **наблюдениям**, а не по реестру Go (реестр сгенерирован из того же
`app.routes`, сравнение с ним тавтологично): (1) полнота `docs/routes.tsv` против операций снимка C3; (2) для
каждой реализованной операции — наблюдённые в `httpdiff` параметры (принятые/отвергнутые 422, `x-ignored-params`),
коды и тела Go и Python проверяются по снимку C3: тела — по JSON Schema 2020-12 (`santhosh-tekuri/jsonschema/v6`),
множество ключей = свойствам схемы, коды ⊆ объявленным ∪ {422, кодов errmap}. `tools/httpdiff` (G1.6):
воспроизводит корпус запросов через `hsrun pair` (серверы сам не запускает), нормализует (UUID → порядковые метки,
время как в hsdump 14 §8.3–§8.4), сравнивает статус, подмножество заголовков {content-type, retry-after,
x-ignored-params, content-disposition, allow, location} и JSON семантически; для каждой строки со временем
**точно** сравнивает класс формы (`Z` или `+00:00`, есть ли микросекунды, разделитель `T`/пробел), нормализуя
только сам момент времени; для не-JSON ответов (`/openapi.json` — побайтно, `/docs`, `/redoc`) — сравнение байтов;
списки с нестабильным порядком в SQL сравнивает как мультимножества по таблице `docs/unstable-orders.tsv`
(11 §4 g, l; 12 §6.5; 16 §6 link_counts).
Вход: 01 §8 G1, G3; 13 §5.1; 14 §8.3, §8.4; P0.3, P0.7, P0.8. Зависит от P1.18 и `hsrun` фазы 0. Выход: два
инструмента, профили, Go-режим `hsrun`.
Проверка: `hsrun pair --profile p1-ref --server python,python` + оба инструмента дают пустой отчёт; специально
испорченный Go-ответ (лишний ключ, неверный статус, `+00:00` вместо `Z`) ловится; эталон, стартовавший с
включённым циклом обслуживания, отклоняется `hsrun`.

### 4.5 Домены

**P1.20 Каркас движка, аутентификация, мониторинг, `cmd/hindsight-api`** [1A] CLOUD-OK — 1 день, ~1 300 + 400 строк.
Сделать: `internal/engine` (структура сервиса, ленивый `Authenticate` в начале каждого метода — порядок
404/405 → 422 → 401 → 404 банка, 01 §4.4; типизированные ошибки `ErrValidation{Status,Reason}`, `ErrValue`,
`ErrNotFound`); `internal/auth/apikey` (Bearer без учёта регистра или «сырой» ключ, `.strip()`, 401
`{"detail":"Authentication failed: Invalid API key"}`, без `WWW-Authenticate`, 08 §13); `/health`, `/health/ready`
(форма `health_check`, 10 §8), `/health/live`, `/version` и скрытый `/v1/version` (оба 200 с
`api_version: "1.3.0"`: так отвечает prod, 17 §1; утверждение 15 §6 о 404 на `/v1/version` неверно; `features`
из конфига с принудительно выключенными флагами P1.14 (1)), `/api/version` → 404; `/metrics`
(`prometheus/client_golang`, HTTP-счётчики, 16 §9); `cmd/hindsight-api`: флаги 01 §1.1, pre-bind probe, порядок
старта config → {pg0, размерность эмбеддингов P1.35} (в Python — параллельно внутри `initialize`, 10 §8 п.2) →
схема (P1.12) → пул с GUC → engine → HTTP, SIGTERM → `Shutdown(5s)`, `IdleTimeout 30s`; `--workers` принимается и
игнорируется (DV-10); `.env` не читается (DV-18).
Вход: 01 §1.1, §4.4, §4.5; 08 §13; 10 §8; 16 §1, §9; 17 §1. Зависит от P1.12, P1.15, P1.18, P1.19, P1.35.
Выход: пакеты + бинарь.
Проверка: `go test ./internal/engine ./internal/auth/...`; `tools/httpdiff --corpus testdata/http/monitoring.jsonl`
против Python (`hsrun pair --profile p1-ref`, а также с `BASE_PATH=/hs`) → пусто (поля `db_acquire_ms`, `db_pool_*`
исключены, 10 §8); корпус включает `/v1/version`, `/version`, `/api/version`, `/openapi.json`, `/docs`,
`/docs/oauth2-redirect`, `/redoc`; набор G8 (01 §8): без ключа и с неверным ключом 401 на маршрутах движка,
`/health*`, `/version`, `/metrics`, 410-заглушки без аутентификации.

**P1.21 Банки I: создание, профиль, удаление, список** [1A] CLOUD-OK — 1.75 дня, ~1 300 + 550 строк (сессия домены-1).
Сделать: `_ensure_bank_exists` (`validate_new_bank_id`, `id_problem` 10 §11, запрет `_` в начале, отказ алиасу
409, `internal_id` из `ids`, INSERT `ON CONFLICT DO NOTHING`, три индекса в той же транзакции только при
`VECTOR_INDEX_MIN_ROWS=0`, при `≥ 1e9` — без индексов, P1.12; 11 §2.8);
профиль с наложением disposition/mission из конфига (10 §2.19); `_require_bank_exists` (кэш) и
`_raise_if_bank_deleted` (без кэша); кэши `bank_info` (TTL 30 с, отрицательные не хранятся) и общий TTL+LRU
(16 §2); `bank_life` (16 §2); PUT/PATCH банка (`get_config_updates`, приоритет `reflect_mission or mission or
background` по Python-истинности, 01 §4.2, §4.6; 12 §1 `update_bank`); `list_banks` (SQL 16 §6 `pg/banks.py`,
порядок `list_banks_page` закрепить тестом против Python, 16 Q); `DELETE` банка (порядок `purge_bank_rows`,
`llm_requests`, `DELETE banks RETURNING internal_id`, `DROP INDEX CONCURRENTLY` с `retry_with_backoff(7, 10 с)`,
текст `Failed to delete agent data: {type}: {e}`, 11 §2.4; ветка 2b, без зачистки наблюдений); `DELETE /memories`
без `type` (очистка всего банка с сохранением строки банка, `delete_bank_profile=False`); типизированная очистка
`DELETE /memories?type=` (ветка 2a: зачистка #1/#2 и `submit_async_consolidation`) перенесена в P1.26, после
примитивов P1.25; отказ банкам `kind='knowledge'` 400 (12 §9); 410-заглушки profile/background (01 §4.6).
Вход: 11 §2.4, §2.8; 16 §2, §6; 01 §4.2, §4.6, §4.7; 03 §2.2. Зависит от P1.20. Выход: `internal/banks`,
`internal/store/pg/banks.go`.
Проверка: `go test -tags integration ./internal/banks -run TestScenarioVsPython` через `hsrun pair` с `p1-ref` и
`p1-ref-noindex` — сценарии {создать, создать дважды параллельно ×50, PUT с mission, список с `q`, удалить,
очистить весь банк, удалить несуществующий} на Go и на Python по одинаковым стартовым БД: дамп `hsdump` после
каждого шага равен, HTTP-ответы равны через `httpdiff`; инварианты G1.9 с учётом профиля (`p1-ref`: по 3
`idx_mu_emb_*` на банк; `p1-ref-noindex`: 0; после удаления нет строк и индексов).

**P1.22 Банки II: config, aliases, шаблон-схема, маршруты «флаг выключен»** [1A] CLOUD-OK — 1.5 дня, ~850 + 300 строк (сессия домены-1).
Сделать: `GET/PATCH/DELETE /config` (флаг `ENABLE_BANK_CONFIG_API` → 404 с точным текстом, 01 §4.7; ответ
`BankConfigResponse` с ключом `knowledge_page_default_trigger`, 01 §4.2); aliases list/create(201)/set-primary/
delete с SQL и текстами 16 §2; переписывание алиаса в конвейере маршрута до разбора параметров и отказ
knowledge-банкам для путей `/v1/default/banks/{bank_id}` (01 §3.2); кэш алиасов (TTL 10 с, промахи кэшируются);
`GET /v1/bank-template-schema` — золотой JSON из Python (D4); `POST /health/llm` при выключенном флаге → 404.
Маршруты «флаг выключен» (§1 п.9): шесть L-маршрутов transfer/clone/files-download и `files/retain` с текстами
Python, проверкой флага в том же месте обработчика (после зависимостей и аутентификации) и правилом clone «нужны
оба флага»; KB-маршруты → 404 `Not Found`; `GET /attachments/{id}` → 404 `Attachment not found`. Строки в
`docs/routes.tsv` со статусом `flag-off` (L) или `deferred-404` (D).
Вход: 01 §3.2, §4.2, §4.6, §4.7; 16 §2; 11 §2.8; `knowledge/routes.py:551-555`. Выход: `internal/banks/{config,aliases}`,
обработчики flag-off.
Проверка: `httpdiff` по корпусу `testdata/http/banks2.jsonl` (валидные/невалидные PATCH по каждому из 64 ключей,
алиас = себе 400, занятый алиас 409, запрос по алиасу к каждому маршруту фазы; `GET /config` на банке по
умолчанию и на банке с прод-конфигом `{}` из 17 §3.3 — множество ключей сравнивается **точно**) и
`testdata/http/flagoff.jsonl` (каждый L/D-маршрут: без ключа, с несуществующим банком, с валидным телом) → пусто.

**P1.23 Операции и постановка в очередь** [1A] CLOUD-OK — 1.5 дня, ~1 300 + 600 строк (сессия домены-1).
Сделать: list (фильтры, `exclude_parents`, лимит усечён до 100, порядок `created_at DESC` без тайбрейка),
get (`include_payload`, агрегация детей по `sub_batch_index`, самоисцеление родителя записью, `status:"not_found"`),
cancel (только pending/processing, иначе 409; затем `_maybe_update_parent_operation` в отдельной транзакции),
retry (условный UPDATE, ветка batch-родителя, 409 при NULL payload), delete (только терминальные); 400
`Invalid operation_id format: <id>`; ValueError → 404 (01 §4.6; 12 §6.5; 10 §6). Типы `result_metadata` (16 §5
`operation_metadata`). Общий `_submit_async_operation` (dedupe по банку под `FOR NO KEY UPDATE`, по ключу payload,
`serialization_key`, 12 §6.1) — нужен каскадам P1.25.
Вход: 10 §6; 12 §6.1, §6.5; 16 §5; 07 (таблица переходов). Выход: `internal/operations`, `internal/operations/submit`.
Проверка: `go test -tags integration ./internal/operations -run 'TestParentAggregation|TestScenarioVsPython'`:
все сочетания 2–3 детей в {completed, failed, cancelled, processing} дают тот же статус/`error_message`
родителя, что Python (тай-брейк `Counter.most_common` сравнивается как множество допустимых значений, 10 §6 п.5);
`httpdiff` на строках `async_operations`, скопированных из прогона Python (batch-родитель + дети, failed,
cancelled) → пусто; Hermes-проба: GET статуса и retry на тех же строках равны Python.

**Веха 1A** = P1.1–P1.6, P1.8, P1.10–P1.23, P1.35 закрыты, частичный гейт G1A (§5) зелёный. После неё фаза 2
может стартовать в отдельной сессии (Приложение A, п.1).

**P1.24 Документы: чтение и сид фазы 1** [1B] CLOUD-OK — 1.5 дня, ~600 + 300 строк (сессия домены-1).
Сделать: список (`q`, теги с дефолтом `any_strict` в движке, `time_field`, окно дат, `total_is_estimate`, 11 §2.7),
GET (`get_document_with_counts`, подсчёт наблюдений через `_observations_via_source_match_sql`
`pg/documents.py:231` — прочитать и перенести, в 11 §2.3 помечено unverified; форма ответа 11 §2.3; нулевые
`original_text`/`content_hash` остаются `null`, 01 §4.2), chunks (по `chunk_index`), chunk по id
(`/v1/default/chunks/{chunk_id:path}`, `parse_chunk_id`, банк строки, `created_at` или `""`), history
(`list_document_events`: выборка операций по `document_events @>`, пересортировка событий, 16 §5).
Сид `testdata/seed/p1.dump` (CLOUD-OK, коммитится, данные синтетические): `scripts/gate/make-p1-seed.sh` —
(1) Python под `hsrun` с `exact-mock.env` и **включённым** воркером: retain документов (один многочанковый
> 3000 символов, append-документ, документ с `/` в id, ru/de тексты) и consolidation до тишины — так появляются
наблюдения и `observation_history`; (2) SQL-фикстура `testdata/seed/p1-mm.sql`: строки `mental_models` (и при
необходимости `mental_model_history`) с `based_on`/цитатами на факты из шага 1, колонки по схеме 1.3.0 — MockLLM
для reflect/refresh не используется (13 §2: путь не проверен); строки помечены как синтетические в
`docs/deviations.md` (раздел «Harness»); (3) строки `async_operations` (batch-родитель + дети, failed, cancelled),
`llm_requests`, `audit_log`; (4) `pg_dump -Fc`. Повторный запуск даёт тот же `hsdump`.
Вход: 11 §2.3, §2.7; 16 §5; 01 §4.6; 13 §2. Зависит от P1.13, P1.23. Выход: `internal/documents` (чтение),
`internal/store/pg/documents.go`, сид и скрипт.
Проверка: `scripts/gate/make-p1-seed.sh --check` (два запуска → равный `hsdump`); `httpdiff` по
`testdata/http/documents-read.jsonl` на сиде → пусто.

**P1.25 Примитивы каскадов удаления** [1B] CLOUD-OK — 1.5 дня, ~800 + 400 строк.
Сделать: `delete_stale_observations_for_memories` (`retain/fact_storage.py:146` → `pg/writes.py:243`: удалить
наблюдения, цитирующие факты, их историю, сбросить `consolidated_at` выживших источников, 06 §4.3);
`delete_unit_links` с порядком блокировок (03 §6.2); `enqueue_relink_victims` через `BeforeCommit`;
`enqueue_entity_prune_candidates` / `release_entity_postings` (чанки по 500, декремент `mention_count`, 16 §6);
`submit_async_consolidation` (dedupe только без scope, 12 §6.3), `submit_async_graph_maintenance` (предпроверка
очередей, dedupe с processing), vector-index maintenance → `no_work` и без строк при `VECTOR_INDEX_MIN_ROWS=0`
(eager) и при `≥ 1e9` (P1.12; 12 §1);
`_submit_refreshes_for_retracted_grounding` (запрос по mental models, цитирующим удалённые факты, + постановка
refresh с ключом `mental_model:<id>`, 12 §2.9, §6.4); `append_operation_events` / `DocumentEvent` (время из `clock`,
16 §5).
Вход: 11 §2.3; 16 §5, §6; 06 §4.3; 12 §2.9, §6.1–§6.4; 03 §6.2. Выход: `internal/store/pg/writes.go`, `graph.go`,
`internal/operations/submit` (расширение), `internal/documents/history`.
Зависит от P1.23, P1.24 (сид).
Проверка: `go test -tags integration ./internal/store/pg -run TestCascadePrimitivesVsPython` — на сиде P1.24
(факты + наблюдения из консолидации + синтетические mental models с цитатами), каждый примитив, вызванный в
Go и через оракул в Python на копиях: дамп `hsdump` равен; созданные строки `async_operations` равны по типу,
payload и порядку.

**P1.26 Документы: DELETE и PATCH; типизированная очистка банка** [1B] CLOUD-OK — 1.75 дня, ~600 + 350 строк (сессия домены-1).
Сделать: `delete_document` в точном порядке 11 §2.3 (банк `FOR NO KEY UPDATE` → блок документа → источники →
зачистка #1 → relink/prune → удаление связей и строки → `llm_requests` при `LLM_TRACE_DELETE_WITH_DOCUMENT` →
зачистка #2 → `attachments` DELETE), повтор целиком `retry_with_backoff`, постановки после коммита в порядке
consolidation → refresh → graph_maintenance → vector-index; `update_document` (теги: `tags` XOR
`add/remove`, арифметика с сохранением порядка, сравнение множеств, `_retagged`, `_rescoped`,
`retag_document_memories`, событие RETAG, 422-строка при пустом PATCH, 01 §4.6, 11 §2.3); `DELETE /memories?type=`
(перенесено из P1.21: `delete_bank` ветка 2a — зачистка #1 → `delete_bank_memories_of_type` → история наблюдений →
зачистка #2 → `submit_async_consolidation` после коммита, 11 §2.4 п.2a, п.6; текст сообщения 01 §4.7).
Вход: 11 §2.3, §2.4; 01 §4.6, §4.7; 16 §5. Зависит от P1.25. Выход: `internal/documents` (запись), `internal/banks` (clear).
Проверка: сценарии {удалить документ с наблюдениями, удалить несуществующий, retag add/remove, replace tags,
rescope, PATCH без полей, очистить world/experience/observation} на Go и Python по копиям засеянной БД: `hsdump` равен после каждого шага; строки
`async_operations` равны по типу и порядку; `httpdiff` ответов пуст; гонка «delete_document против
consolidation» из 11 §6 п.7 откладывается до фазы 4 (нет воркера).

**P1.27 Память: list/get/history и `/graph`** [1B] CLOUD-OK — 1.25 дня, ~800 + 300 строк (сессия домены-2).
Сделать: `list_memory_units` (условия в порядке 16 §6, архивная таблица для `state=invalidated`, имена сущностей
через `", "`, порядок по умолчанию `mentioned_at DESC NULLS LAST, created_at DESC, id`), `get_memory_unit`
(сначала живая таблица, затем архив; ключи и порядок 16 §6; источники наблюдений без тайбрейка),
`get_observation_history` по алгоритму 11 §2.7; `/graph` — `graph_view` (SQL в `memories/pg/*graph*`, в 11 §2.6
не прочитан: прочитать и перенести) + `_assemble_graph_data` (10 §2.21, сравнение через оракул), дефолт
`tags_match=all_strict`, ответ — сырой dict (01 §4.5).
Вход: 16 §6; 11 §2.6, §2.7; 10 §2.21; 01 §4.5. Зависит от P1.13, P1.21, P1.24 (сид). Выход: `internal/memories`,
`internal/observations/history`, `internal/graphview`.
Проверка: `go test -tags oracle ./internal/graphview -run TestOracleAssemble -oracle.n=20000` → 0 расхождений;
`httpdiff` по `testdata/http/memories-read.jsonl` (все фильтры, `consolidation_state`, неверный `entity_id`,
окна времени, архивный факт) → пусто.

**P1.28 Сущности и fuzzy-резолюция тегов** [1B] CLOUD-OK — 1.25 дня, ~700 + 300 строк (сессия домены-2).
Сделать: `list_entities` (без фильтра: `ILIKE`, порядок `mention_count DESC, last_seen DESC, id`; с фильтром
тегов — `visible_entity_mentions_sql`, 16 §6), деталь сущности (UUID-проверка, `Entity {id} not found`),
граф сущностей (`min_count`), fuzzy-резолюция групп тегов (casefold+strip, порог триграмм 0.45 в пределах
namespace, > 32 комбинаций → 422, 05 §7) и `internal/tags` триграммы на `pyre`.
Вход: 16 §6; 12 §1; 05 §7; 01 §4.5. Зависит от P1.7, P1.13, P1.21. Выход: `internal/entities`, `internal/tags/fuzzy.go`.
Проверка: `go test -tags oracle ./internal/tags -run TestOracleFuzzy -oracle.n=20000` → 0 расхождений;
`httpdiff` по `testdata/http/entities.jsonl` → пусто.

**P1.29 Статистика, timeseries, листинг тегов** [1B] CLOUD-OK — 1 день, ~650 + 300 строк (сессия домены-2).
Сделать: `_compute_bank_stats` (источники и ключи 12 §4.1, `links_breakdown` с дефолтами, 01 §4.5) и
`DistributedBankStatsCache` (TTL, `force_refresh`, глотание ошибок, 16 §2); `consolidation_freshness`,
`link_counts` (производный `entity`, 16 §6); timeseries (периоды 12 §4.2, SQL `date_trunc(... AT TIME ZONE 'UTC')`
по исправлению 16 §6, один отсчёт `clock`); `/tags` (`source ∈ {memories, mental_models}`, `*`→`%`,
`COUNT(DISTINCT)`, порядок `count DESC, tag ASC`, 12 §1).
Вход: 12 §1, §4; 16 §2, §6; 01 §4.5, §4.6. Зависит от P1.13, P1.21. Выход: `internal/stats`, `internal/store/pg/counts.go`.
Проверка: `httpdiff` по `testdata/http/stats.jsonl` через `hsrun pair --profile p1-ref` (общий файл часов,
`BANK_STATS_CACHE_TTL_SECONDS=0`) → пусто (ключи `link_counts` сравниваются как map).

**P1.30 Журнал LLM-запросов и аудит** [1B] CLOUD-OK — 0.75 дня, ~700 + 300 строк (сессия домены-2).
Сделать: `/llm-requests` (динамический WHERE в порядке 11 §2.7, плоский и групповой режим), `/llm-requests/stats`
и `/audit-logs/stats` (окна от `clock`, свёртка по корзинам, 11 §2.7), `/audit-logs` и `/audit-logs/{id}`
(неверный UUID → 404); декоратор `@audited` для мутирующих маршрутов (запись при `audit_log_enabled` банка,
`request` по именам полей, а не алиасам; строка лога destructive-op, 01 §4.3).
Вход: 11 §2.7; 01 §4.3, §4.7. Выход: `internal/llmtrace` (чтение), `internal/audit`.
Проверка: `httpdiff` по `testdata/http/trace-audit.jsonl` на сиде P1.24 (`llm_requests`/`audit_log`; в `p1-ref`
retention sweep выключен, строки не исчезают) → пусто; порядок при равных `started_at` — мультимножество; сценарий PATCH банка с `audit_log_enabled=true` даёт
равные строки `audit_log` в `hsdump`.

**P1.31 Каркас prompt preview** [1B] CLOUD-OK — 0.5 дня, ~150 + 100 строк (сессия домены-2).
Сделать: `POST /prompts/preview` — модель запроса, валидация, 404 банка, разрешение конфига (retain:
`_resolve_retain_config`, `strategy`, отсортированный список стратегий; иначе `resolve_full_config`), интерфейс
`Renderer` по операции; без рендера маршрут отвечает 501 и помечен `partial` в `docs/routes.tsv`. Инструмент
`tools/previewcapture` снимает с Python золотые ответы preview для матрицы конфигов — их используют фазы 2/4/5
как ранний гейт промптов (11 §6 п.4).
Вход: 11 §2.6, §6 п.4; 09 §1. Выход: `internal/prompts/preview`, инструмент, `testdata/golden/preview/`.
Проверка: золотые 422/404 для preview совпадают (`go test ./internal/httpapi/binding -run TestGolden422/preview`);
`previewcapture` воспроизводимо снимает ≥ 50 случаев.

### 4.6 Гейт

**P1.32 Разделяющий прокси и SDK-прогоны** CLOUD-OK — 1 день, ~300 строк.
Сделать: `tools/splitproxy` — маршруты `POST …/memories` (retain), `…/memories/recall`, `…/reflect` идут в
Python, всё остальное — в Go; оба сервера на одной БД и с одним профилем `p1-ref` (воркер и цикл обслуживания
выключены, кэши TTL 0, LLM `mock`, эмбеддинги devstub через прокси; 13 §2 вариант b). Скрипты запуска списков
SDK-тестов G1.7.
Вход: 13 §2; 15 §6. Выход: прокси, `scripts/gate/sdk-p1.sh`.
Проверка: сам G1.7 (§5).

**P1.33 Копия familyclaw: открыть как есть** MAC-ONLY — 0.75 дня.
Сделать: read-only `pg_dump -Fc` с familyclaw (префиксы 17), восстановление в два локальных экземпляра pg0 0.18.1
(`hs-fc-go`, `hs-fc-py`), запуск Go с `pg0://…?log_statement=ddl` и эталонного Python на второй копии. Env обеих
сторон: прод-env из 17 §1 + переопределения `p1-ref` (воркер, цикл обслуживания, MCP, KB, file/transfer-флаги
выключены, кэши TTL 0), реальные часы, `LLM_PROVIDER=mock` (GET-маршрутам LLM не нужен; так нет платной
стартовой проверки LLM); эмбеддинги — провайдер прода `openrouter` с ключом из 1Password (один пробный запрос на
старт), либо `EMBEDDINGS_OPENAI_DIMENSIONS=1536` как отклонение стенда, если класс `openrouter` его читает;
`SHOW hindsight.embedding_model` на Go равен значению на Python той же копии (в 17 GUC не снят; ожидаемое значение
даёт C6 фазы 0 — `provider_name` класса `openrouter` пока открытый вопрос 12). Обход всех GET-маршрутов фазы
по сгенерированному списку параметров (`banks/family/*`, все документы, 20 фактов, все строки `async_operations`
дампа — их число печатается). Дамп лежит в `corpus/private/` (путь фазы 0 под `guard-private.sh`), в git не
попадает.
Вход: 03 §3.4, §7, §11 п.3; 17 §1, §3; 10 §8 п.2. Выход: `scripts/gate/familyclaw-copy.sh`, отчёт.
Проверка: сам G1.4 (§5).

**P1.34 Прогон гейта и отчёт** CLOUD-OK (+ результат P1.33) — 0.5 дня.
Сделать: две цели: `make gate-p1-cloud` (G1.1–G1.3, G1.5–G1.10; CLOUD-OK) и `make gate-p1-mac` (G1.4 =
`scripts/gate/familyclaw-copy.sh`; MAC-ONLY). Отчёт `docs/reports/phase-1.md`: результат каждого гейта, число
отклонений, расход токенов; сверка, что каждое принятое расхождение есть в `docs/deviations.md` (включая строку
«уровень 1 брифа: `check_openapi_compatibility.py` заменён на G1.5 `specdiff` по наблюдениям», 13 §5.1). В облаке G1.4
записывается как `pending-MAC`, фаза остаётся **открытой**.
Проверка: `make gate-p1-cloud` → exit 0; закрытие фазы — ещё и `make gate-p1-mac` → exit 0 на Mac.

### 4.7 Зависимости и критический путь

```
P1.1 → P1.2 → {P1.3, P1.4, P1.5, P1.6, P1.7, P1.8, P1.9} ; P1.5 → P1.13   (трек F, сессия F)
P1.1 → P1.14 → P1.35 ; P1.1 → P1.10 ; P1.10 + P1.14 + P1.35 → P1.11 → P1.12 ; P1.11 + P1.14 → P1.15
                                                                         (трек D+C, сессия D+C)
P1.6 + P1.8 → P1.16 → P1.17 → P1.18 → P1.19                              (трек H, сессия H; P1.19 теперь 1A)
P1.12 + P1.15 + P1.18 + P1.19 + P1.35 → P1.20 → P1.21 → P1.22 → P1.23  = веха 1A (сессия домены-1)
P1.13 + P1.23 → P1.24 → P1.25 → P1.26                                    (домены-1)
P1.13 + P1.21 → {P1.27 (+P1.24 сид), P1.28 (+P1.7), P1.29, P1.30 (+P1.24 сид), P1.31}   (домены-2)
все → P1.32 → P1.34 (gate-p1-cloud) ; P1.33 → gate-p1-mac
```

Сумма оценок: ≈39 дней цикла. Трек D+C последовательно: P1.1 0.25 + P1.10 1 + P1.14 1.75 + P1.35 0.75 +
P1.11 1.25 + P1.12 2 + P1.15 1.5 ≈ 8.5 дня; трек H после P1.6 и P1.8 (сессия F, ≈ 2 дня) — P1.16–P1.19 ≈ 6.5 дня,
итого тоже ≈ 8.5. Оба трека определяют старт P1.20 (≈ 8.5 дня); раньше путь считался только по треку H. Цепочка 1A после этого: P1.20 1 + P1.21 1.75 + P1.22 1.5 +
P1.23 1.5 + прогон G1A ≈ 0.25 ≈ 6 дней → **веха 1A ≈ 14–15 дней**. Дальше домены-1: P1.24 1.5 + P1.25 1.5 +
P1.26 1.75, затем P1.32 1 + P1.34 0.5 ≈ 6.25 дня → **критический путь фазы ≈ 20–22 дня** при трёх сессиях до P1.20
и двух после (домены-1 ведёт цепочку документов и каскадов, домены-2 — P1.27–P1.31 параллельно; сессия F после
фундамента берёт P1.13 и P1.7/P1.9). Новые задачи ревью: P1.35 — сессия D+C; профиль `p1-ref` и Go-режим `hsrun`
(в P1.19) — сессия H; сид P1.24 — домены-1; `tools/funcscan` (в P1.1) — сессия F.

## 5. Ворота фазы

Фаза зелёная, когда **обе** цели возвращают exit 0: `make gate-p1-cloud` (G1.1–G1.3, G1.5–G1.10; CLOUD-OK) и
`make gate-p1-mac` (G1.4, `scripts/gate/familyclaw-copy.sh`; MAC-ONLY). Пока G1.4 не прогнан на Mac, фаза открыта.
Статистических сравнений в фазе 1 нет: всё сравнивается точно или как множество (мультимножество).
Эталон — Python 1.3.0 в prod-venv (§2 п.1) с профилем `harness/profiles/p1-ref.env` (или `p1-ref-noindex.env`)
из §4.0, запущенный через `hsrun pair` на той же версии pg0 (0.18.1, PG 18.7) под общим файлом часов; G1.4 — прод-env
с переопределениями `p1-ref` и реальными часами (P1.33).

| Гейт | Команда | Вход | Критерий зелёного | Сравнение |
|---|---|---|---|---|
| **G1.1** Фундамент (D2) | `go test -tags oracle -count=1 ./internal/pyfmt/... ./internal/pyjson/... ./internal/pyre/... ./internal/pyiso/... ./internal/tokenizer/... ./internal/tags/... ./internal/graphview/... -oracle.n=100000` | генераторы корпусов в каждом пакете, сид печатается; корпус токенизатора 15 §1 (3 011 строк) + случайные | 0 расхождений на каждой цели, ≥ 100 000 случаев на цель (graphview, fuzzy-теги ≥ 20 000), повтор с сидом из CI-лога воспроизводим | точно, байты и тип ошибки |
| **G1.2** Конфиг | `go test -tags 'oracle integration' -count=1 ./internal/config/... ./internal/configresolver/...` | профили env (P1.14), ≥ 300 `updates` (P1.15) | 0 расхождений | точно, JSON по полям; текст ошибки точно |
| **G1.3** Схема (D8) | `make gate-schema` (= `go run ./tools/schemagate -matrix full`) | чистые экземпляры pg0 | (а) 24 ячейки {py, go} × {384, 1536} × {`public`, `tenant_a`} × {без банка, 1 банк, банк создан и удалён}: `diff -u` канонических дампов (03 §7) пуст; (б) откат: Python 1.3.0 стартует на БД после Go — 0 строк `Running upgrade`, нет `Embedding dimension mismatch` / `Text search mismatch` (`migrations.py:687`, `:1366`), дамп не изменился; (в) 5 случаев ревизии → bootstrap / ok / отказ / отказ / отказ; (г) тексты ошибок размерности (в т.ч. dim > 2000) равны Python; (д) одновременный старт Python+Go ×10 прогонов — 10/10 успешны, схема создана один раз; (е) 50 параллельных create/delete банка — 0 ошибок deadlock снаружи, `pg_get_indexdef` per-bank индексов равен Python; (ж) `SHOW` всех GUC равен Python, включая `hindsight.embedding_model` (размерность и `embedding_model_id` из P1.35, а не константа); (з) Go стартует с `exact.env`, `exact-mock.env`, `p1-ref-noindex.env` (`VECTOR_INDEX_MIN_ROWS=1e9`): после создания банка 0 строк `idx_mu_emb_*` и 0 строк `vector_index_maintenance`, как у Python; с `VECTOR_INDEX_MIN_ROWS=1000` — отказ на старте (DV-09); (и) `RUN_MIGRATIONS_ON_STARTUP=false`: на head — старт без DDL, на пустой БД — отказ (DV-17) | (а)–(г), (е)–(и) точно, текст |
| **G1.4** familyclaw как есть (MAC-ONLY) | `scripts/gate/familyclaw-copy.sh` | свежий `pg_dump -Fc` familyclaw (`corpus/private/`), две копии в pg0 0.18.1; env по P1.33 | 0 строк DDL (`statement: (CREATE\|ALTER\|DROP\|COMMENT\|GRANT)`) в логе pg0 после старта Go; канонический дамп схемы до и после старта Go равен; `verify` по отпечатку прошёл; `SHOW hindsight.embedding_model` Go = Python; `httpdiff` GET-корпуса (все маршруты фазы, банк `family`, все документы, 20 фактов, все строки `async_operations` дампа — число печатается) Go↔Python пуст, времена по политике прод-режима `R<rank>` (14 §8.3); `hsdump` до/после обхода равен на обеих копиях, кроме `bank_stats_cache` и строк `llm_requests`, записанных после старта | точно; `bank_stats_cache` и новые `llm_requests` исключены |
| **G1.5** Контракт OpenAPI | `go run ./tools/specdiff -spec testdata/openapi/served.json -routes docs/routes.tsv -observed out/httpdiff/` | снимок `GET /openapi.json` эталона (C3, по варианту `BASE_PATH`), наблюдения G1.6 обеих сторон | байты `/openapi.json`, `/docs`, `/docs/oauth2-redirect`, `/redoc` у Go равны ответам Python (через `httpdiff`, для `BASE_PATH` `""` и `/hs`); каждая из 132 операций снимка есть в `routes.tsv` со статусом (`implemented`, `stub-501`, `flag-off`, `deferred-404`, `gone-410`, `partial`), и наоборот (+ скрытый `GET /v1/version`); для `status=implemented` по наблюдениям: 0 нарушений JSON Schema в телах ответов Go, множество ключей ответа = множество свойств схемы (кроме OpenRow), наблюдённые коды ⊆ объявленным ∪ {422, коды errmap}; реестр Go со спецификацией не сравнивается (оба из `app.routes`) | точно; ключи как множество |
| **G1.6** HTTP-дифференциал | `go run ./cmd/hsrun pair --profile p1-ref --seed testdata/seed/p1.dump -- go run ./tools/httpdiff -corpus 'testdata/http/*.jsonl'` | ≥ 1 500 запросов: корпуса задач P1.20–P1.31, набор G4 (01 §8) по каждому маршруту фазы, `hermes.jsonl` (version-проба `/v1/version` → `/version` → `/api/version`, статус операции, retry, `GET /config` банка, 17 §4), `flagoff.jsonl`, `/openapi.json`, `/docs`, `/redoc` | 0 расхождений | статус и заголовки {content-type, retry-after, x-ignored-params, content-disposition, allow, location} — точно; JSON — семантически (float 1e-9 отн., UUID/время по hsdump 14 §8.3–§8.4: `T0+<s>` под общим файлом часов); класс формы времени (`Z`/`+00:00`, наличие микросекунд, разделитель) — точно; порядок ключей — точно для моделей ответа; списки из `docs/unstable-orders.tsv` — мультимножество; 5xx — только статус; списочный `detail` 422 — `[{type, loc}]` точно |
| **G1.7** SDK | `scripts/gate/sdk-p1.sh` | см. ниже | 0 failed, 0 error; число skipped равно зафиксированному; 3 прогона подряд зелёные | pass/fail |
| **G1.8** Auth и admission | `go test ./internal/httpapi/admission/... ./internal/auth/...` + `httpdiff -corpus testdata/http/auth.jsonl` с `HINDSIGHT_API_TENANT_EXTENSION=hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension` на обеих сторонах | набор G8 (01 §8) | 0 расхождений; 401 с точным телом, без `WWW-Authenticate` | точно |
| **G1.9** Состояние БД | `go test -tags integration -count=1 ./internal/... -run 'TestScenarioVsPython\|TestCascadePrimitivesVsPython'` | сценарии P1.21–P1.30 через `hsrun pair` с `p1-ref` и `p1-ref-noindex`, сид P1.24 | дамп `hsdump` после каждого шага равен; строки `async_operations` равны по типу, payload, порядку создания; инварианты 03 §11 п.10 — 0 нарушений с учётом профиля (по 3 `idx_mu_emb_*` на банк только при `VECTOR_INDEX_MIN_ROWS=0`, при `1e9` — 0) | точно по политике hsdump |
| **G1.10** Гигиена | `make lint test` + `go run ./tools/devcheck` | дерево, `docs/deviations.md`, `docs/port-map.tsv` | lint/vet/unit зелёные; каждый класс расхождений, принятый гейтами G1.5–G1.9, имеет строку в deviations; `tools/funcscan --check` воспроизводит `docs/plan/phase-1-functions.tsv` (механический обход от обработчиков фазы, P1.1); каждая функция из него, кроме перечисленных в `phase-1-functions.exclude.tsv` с причиной, имеет строку в port-map | точно |

**Состав G1.7.**

- Прямо в Go (ретейн не нужен): Go SDK `cd reference/hindsight-clients/go && HINDSIGHT_API_URL=$HS_GO_URL go test -v
  -tags=integration -run '^(TestCreateBank|TestSetMission|TestListBanks|TestDeleteBank)$'`; Python
  `pytest tests/test_main_operations.py -k 'TestMission'`; TS `-t 'set mission|the profile endpoint is gone'`
  (13 §2; тесты читаются из `reference/` без изменений, запуск из временной копии).
- Через `splitproxy` (retain/recall/reflect → Python, остальное → Go, 13 §2 вариант b): Python
  `-k 'TestListMemories or TestBankStats or TestOperations or TestDocuments or TestEntities or TestDeleteBank or
  TestAsyncDeleteBank or TestRetainWithTags'`; Go SDK `-run '^(TestRetain.*|TestCreateBank|TestSetMission|TestListBanks|TestDeleteBank)$'`;
  TS `-t 'list all memories|list with pagination|get bank stats|list operations|delete document|get document|list entities|get entity|delete bank'`.
- Recall/reflect/KB/attachment тесты, `TestEndToEndWorkflow`, Rust не входят (фазы 3/5, D9).
- Предусловие: те же списки против чистого Python на той же конфигурации зелёные; тест, падающий на Python,
  исключается с записью причины в `scripts/gate/sdk-p1.lst`.

**Частичный гейт G1A (веха 1A):** G1.1 для `pyfmt`, `pyjson`, `pyiso`; G1.2; G1.3 полностью; G1.5 и G1.6 на
маршрутах мониторинга, банков, config, aliases, операций, flag-off, `hermes.jsonl`; G1.7 — только «прямой» список; G1.8.
Команда: `make gate-p1a`.

## 6. Отклонения, которые фаза ожидает записать

Каждая строка попадает в `docs/deviations.md` до того, как гейт её примет (D12). «Врем.» — закрывается
следующей фазой, в финальном списке не остаётся.

| # | Область | Python 1.3.0 | Go | Причина / источник | Тест |
|---|---|---|---|---|---|
| DV-01 | Схема | старую известную ревизию доводит миграциями до head | отказ на старте: «run hindsight-api 1.3.0 once» | D8, 03 §5, §12 | G1.3 (в) |
| DV-02 | Схема | неизвестная ревизия или > 1 строки `alembic_version` — поведение alembic | отказ на старте | D8, 03 §11 п.4 | G1.3 (в) |
| DV-03 | Схема, **кандидат на исправление** | FK `invalidated_mu_document_fkey` создаётся только в первой мигрированной схеме | повторяется | 03 §5.3; D12 | G1.3 (а) |
| DV-04 | Маршруты, конфиг | при флагах по умолчанию (прод: все `true`, 17 §1) работают 22 knowledge-bank маршрута, `files/retain`, transfer/clone/files-download, MCP; attachments отдаются | флаги `ENABLE_KB`, `ENABLE_FILE_UPLOAD_API`, `ENABLE_DOCUMENT_EXPORT_API`, `ENABLE_DOCUMENT_IMPORT_API` (и `MCP_ENABLED` до фазы 5) принудительно `false` при любом env; маршруты отвечают побайтно как Python с выключенным флагом (KB → 404 `Not Found`, тексты file-upload/export/import/clone); `/version` отдаёт принудительные `false`; `GET /attachments/{id}` → 404 `Attachment not found` | D9; 17 §1 features; 01 §4.6 | G1.5 (`flag-off`/`deferred-404`), G1.6 (`flagoff.jsonl`, `hermes.jsonl` — 0 расхождений, т.к. `p1-ref` выключает те же флаги у Python) |
| DV-05 | 422 | текст `msg`, `ctx`, `url`, `input` Pydantic 2.14.4 | `type` и `loc` точно, `msg` стремится к 100 % на частых типах, остальное — лучшее усилие | 01 §8 G4; 17 F1 | G1.6 |
| DV-06 | 5xx | тело `{"detail": str(exc)}` с текстом внутреннего исключения | тот же статус, текст Go-ошибки | 01 §4.1 | G1.6 (только статус) |
| DV-07 | SQL | имя схемы в кавычках только если нужно | всегда в кавычках | 03 §3.3 | G1.3 |
| DV-08 | Порядок | `list_operations`, `llm_requests`, `bank_page_rows`, источники наблюдений, `link_counts` — без тайбрейка; порядок при равенстве задаёт план PG | тот же SQL; порядок при равенстве не гарантирован равным | 11 §4, 12 §6.5, 16 §6 | G1.6 (мультимножества) |
| DV-09 | Конфиг | работают `VECTOR_EXTENSION`≠pgvector, `TEXT_SEARCH_EXTENSION`≠native, `EXTERNALLY_OWNED_ROUTINES`, сторонние `*_EXTENSION`; `VECTOR_INDEX_MIN_ROWS`>0 включает ленивые индексы и `vector_index_maintenance` | отказ на старте для этих настроек; подслучай `VECTOR_INDEX_MIN_ROWS`: `0` и `≥ 1e9` принимаются (при `≥ 1e9` нет per-bank индексов и строк `vector_index_maintenance`, как у Python ниже порога), `0 < N < 1e9` → отказ; отброшенная возможность в выключенном состоянии принимается молча | D9; 03 §9; 08 §11; 16 §10; 14 §9 | G1.2, G1.3 (з) |
| DV-10 | CLI | `--workers N` запускает N процессов uvicorn | флаг принимается, один процесс | 01 §1.1; 16 §9 (`metrics_multiworker`) | unit `cmd` |
| DV-11 | `/metrics` | OTel-имена `hindsight_*` | подмножество имён фазы 1; набор и метки отличаются | 16 §9; 17 F7 (не скрапится) | нет (не сравнивается) |
| DV-12 | JSON-вход | одиночный суррогат `\ud800` проходит в `str`, падает в PG (22P05 → 400) или где-то раньше | точное поведение фиксирует P1.6 по оракулу; если Go не может воспроизвести — 400 с тем же телом на входе | 01 §4.1 (22P05) | G1.1, G1.6 |
| DV-13 | health | `db_acquire_ms`, `db_pool_*` — asyncpg-семантика | те же ключи, значения из pgxpool | 10 §8 | G1.6 (поля исключены) |
| DV-14 | Врем. | `POST /prompts/preview` рендерит промпт | 501, пока P2.30 (retain), P4.18 (consolidation) и P5.14b (reflect) не подключат рендеры | §1, P1.31 | — |
| DV-15 | Врем. | маршруты фаз 2–5 работают; `/mcp` смонтирован | 501 `{"detail":"Not implemented yet"}`; `/mcp` → 404 | §1 | G1.5 (список stub-501) |
| DV-16 | Врем. | постановки после удаления исполняет воркер | строки `async_operations` создаются и остаются `pending` до фазы 2 (retain, graph_maintenance) и фазы 4 (остальное) | §1 «Состояние воркера» | G1.9 |
| DV-17 | Старт | `RUN_MIGRATIONS_ON_STARTUP=false` пропускает миграции, пустая БД всплывает ошибками запросов | `false` = только verify; пустая или не-head БД → отказ на старте | 01 §1 (`server.py`); D8 | G1.3 (и) |
| DV-18 | Старт | `load_dotenv(find_dotenv(usecwd=True), override=True)` — `.env` из cwd и выше перекрывает env | `.env` не читается; env только из процесса (в проде `.env` нет, systemd) | 13 §8; 01 §1 | unit `cmd` |
| RP-01 | Эталон (D5) | хеш-рандомизация | `PYTHONHASHSEED=0` в эталоне; последствий для prod нет; это RP-1 фазы 0, не новый патч | D5 | — |
| H1-01 | Стенд | эталон в проде: цикл обслуживания и воркер включены, MCP/KB/transfer-флаги `true` | профиль `p1-ref`: всё выключено (§4.0), чтобы сравнения не дрейфовали; на копии familyclaw — `LLM_PROVIDER=mock` и, если нужно, `EMBEDDINGS_OPENAI_DIMENSIONS=1536` | §4.0, P1.33 | — |
| H1-02 | Стенд | строки `mental_models` в сиде создаёт reflect/refresh | синтетические строки SQL-фикстуры `p1-mm.sql` (P1.24) | 13 §2 (mock-путь reflect не проверен) | — |

**Кандидаты на исправление, которые фаза повторяет без изменений (D12):** DV-03; семантические self-links
(45/45 фактов, 17 F4) — видны в `/graph` и `link_counts`, инвариант «нет self-links» в G1.9 заменён на «ровно
один semantic self-link на факт»; ничья в `Counter.most_common` в `_summarise_child_error_messages` (10 §6 п.5);
`list_banks_page`/`bank_page_rows` без `ORDER BY` (16 §6).

## 7. Риски и запасные пути

| # | Риск | Вес | Признак | Запасной путь |
|---|---|---|---|---|
| R1 | Паритет 422/биндера с FastAPI 0.165 + Pydantic 2.14.4 (prod), а не с версиями `uv.lock`: lax-коэрсии, порядок ошибок, `loc` для алиасов, union `datetime\|str` | высокий | P1.17: доля совпадений `[{type, loc}]` < 100 % после 2 дней | золотые файлы только с prod-venv (17 F1); для оставшихся случаев сузить сравнение до `type` + первой ошибки и записать DV-05; не писать ручные правила на каждый случай — генерировать их из `routesgen` |
| R2 | Схема не открывает prod: отпечаток каталога familyclaw отличается от bootstrap (история миграций, pg0 18.7 vs локальный, `fsync=off`, расширения) | средний (03 §3.4: schema-only дамп familyclaw уже совпал со свежим 1.3.0, кроме трёх per-bank индексов и заголовка версии) | P1.33 падает на `verify` | отпечаток `testdata/schema/familyclaw.fingerprint` из уже снятого результата 03 §3.4 сверяется в P1.12 без SSH (задача остаётся CLOUD-OK); флаг `--schema-verify=warn` только для диагностики (не для prod); второй вариант отпечатка «prod-history» в ассете, если расхождение безвредно и записано |
| R3 | Объём: каскады удаления и SDK-гейт опираются на примитивы retain/consolidation (фазы 2/4); оценка ×3–4 от исходной | высокий | к 15-му дню цикла веха 1A не закрыта | разрезать фазу на 1A/1B (Приложение A п.1): 1A — каркас + прод-путь, 1B — идёт параллельно фазе 2; split-proxy держит SDK-гейт без Go-retain |
| R4 | Типы pgx против asyncpg: `float4` (`confidence`, `proof_count` …) в Python превращается в float64 с «хвостом» (`0.8999999761581421`), `timestamptz` → `isoformat`, `numeric`, `jsonb` | средний | расхождения float в `httpdiff` | единый слой рендера строк в `internal/store/pg` (P1.13) с правилом «float4 → float64 через float32», тест на все колонки 30 таблиц по типам из дампа |
| R5 | GET-маршруты пишут: самоисцеление родителя операции, upsert `bank_stats_cache`, `last_used` в кэшах | средний | shadow/read-only копия меняется | повторяем поведение; в G1.4 `bank_stats_cache` исключён; для shadow (фаза 6) отметить в протоколе |
| R6 | Пропускная способность оракула: 100k случаев × ~15 целей; холодный старт venv | средний | `make test-oracle` > 20 мин | пакетная отправка (P1.2), запуск целей параллельно, ночной полный прогон, в PR — 10k |
| R7 | Часовой пояс: `date_trunc` в timeseries и stats зависит от сессионного `TimeZone`, Python его не задаёт | средний | различия корзин на машинах с разным TZ | Go не ставит `TimeZone`; гейт запускает оба сервера против одного экземпляра pg0; тест с `TZ=Europe/Berlin` и `UTC` |
| R8 | Токенизатор: 0 расхождений проверены на 3 011 строках (15 §1), не на 100k | низкий | G1.1 находит расхождение | форк `tiktoken-go` с исправлением или собственная BPE-реализация на загруженных рангах (~400 строк) |
| R9 | Конфликты параллельных сессий в общих пакетах (`store/pg`, `apiresp`, `routes.gen.go`) | средний | частые конфликты слияния | владельцы пакетов по трекам; генерируемые файлы пересобираются, не правятся руками |

## 8. Вопросы к пользователю

Только то, что меняет работу. До ответа сессия идёт по умолчанию, указанному в скобках.

1. **В1.** Можно ли снять read-only `pg_dump` familyclaw на Mac для P1.33 (данные остаются в
   `corpus/private/`, в git не попадают, удаляются после гейта)? (По умолчанию: да, только локально в P1.33.
   Для P1.12 коммитится только отпечаток каталога, построенный из результата 03 §3.4 — без данных и без SSH.)
2. **В2.** Кандидаты на исправление (§6): FK-баг порядка схем, semantic self-links, ничья в сводке ошибок.
   Повторять или исправлять в Go? (По умолчанию: повторять, D12.)
3. **В3.** Разрез фазы на 1A/1B, чтобы фаза 2 стартовала после вехи 1A (≈14–15 дней), а не после всей фазы
   (≈20–22 дня)? (По умолчанию: да, Приложение A п.1.)
4. **В4.** Кто управляет pg0 в prod после переключения: Go через URL `pg0://…` (как Python сейчас) или systemd
   `ExecStartPre`? Влияет на то, насколько промышленным делать `internal/db/pg0` в P1.11. (По умолчанию: как в
   Python.)
5. **В5.** Нужны ли в Go мульти-схемы (`DATABASE_SCHEMA` ≠ `public`, тенанты) и `BASE_PATH`? В prod их нет
   (17 F2, F9). Без них матрица G1.3 сокращается вдвое, а P1.12 — на ~0.5 дня. (По умолчанию: поддерживать,
   их требуют system-tests, 13 §1.5; `BASE_PATH` реализуется в P1.16 и проверяется в G1.5/G1.6.)
6. **В6.** Transfer (D9): в фазе 1 шесть transfer/clone/download маршрутов отвечают «флаг выключен», а SciFact в
   фазе 6 засевается через Python (DV6-06). Нужен ли полноценный `/transfer/import` в Go раньше (≈2–3 дня в
   отдельной фазе)? (По умолчанию: нет, «позже».)
7. **В7.** Флаги отложенных возможностей (`ENABLE_KB`, file upload, document export/import) в Go принудительно
   выключены, и после переключения прод-`/version` покажет `false` вместо нынешних `true`. Hermes 1.2.4 из ответа
   проверки версии берёт только `version`/`api_version` (15 §6, `__init__.py:190-231`). Устраивает? (По умолчанию: да, DV-04.)

Вопрос D7 (языки анализатора на prod) касается фазы 3 и здесь работу не меняет.

## 9. Стартовый промпт для автономной сессии

```
Ты исполняешь фазу 1 порта Hindsight 1.3.0 на Go. План: docs/plan/phase-1-foundation-schema-api.md
(читай целиком), решения D1–D12: docs/plan/README.md §3, заметки:
docs/research/NN-*.md (ссылки в плане вида "NN §x").
Порядок: задачи P1.k по графу из §4.7; бери ближайшую задачу без незакрытых зависимостей твоего трека
(<F|D+C|H|домены — указывает оркестратор>). Для каждой задачи: прочитай указанные разделы заметок и код
Python в reference/ (не изменяй его), напиши тест проверки из задачи, затем код, пока проверка не зелёная.
Любое принятое расхождение с Python — сначала строка в docs/deviations.md. Без комментариев-пересказов в коде.
Не используй time.Now/uuid.New вне internal/clock и internal/ids. Артефакты фазы 0 (internal/clock, hsrun,
tools/pyoracle, internal/harness/oracle, профили harness/profiles) расширяй, не создавай заново. Все сравнения
с Python — через hsrun с профилем p1-ref (§4.0). Приватные данные только в corpus/private/ и recordings/private/;
перед коммитом scripts/harness/guard-private.sh. Закончив задачу, обнови docs/reports/phase-1.md (задача, команда
проверки, результат, строки кода). Фаза закрыта, только когда зелёные ОБЕ цели: make gate-p1-cloud и
make gate-p1-mac (G1.4, MAC-ONLY). В облаке: доведи gate-p1-cloud до exit 0, запиши G1.4 как pending-MAC в
docs/reports/phase-1.md и остановись — фаза остаётся открытой.
```

## Приложение A. Решения к пересмотру (Decisions to revisit)

1. **Порядок «сначала прод-путь» (D10).** Фаза 1 в объёме брифа — ≈20–22 дня критического пути. Предложение:
   веха 1A (каркас + схема + банки/config/aliases + операции + мониторинг: всё, что Hermes вызывает помимо
   retain/recall/reflect, 17 §4) закрывает гейт G1A, после чего фаза 2 (retain) стартует в отдельной сессии,
   а 1B (документы, память, сущности, статистика, журналы, preview) идёт параллельно. Документы и каскады
   удаления 1B нужны фазе 2 только как `delete_stale_observations` и постановки в очередь, а они в P1.25.
2. **D3, структуры ответов «руками».** 01 §6 предлагает генерацию. Порядок свойств в `openapi.json` совпадает с
   порядком полей pydantic (схема строится из модели), поэтому план генерирует структуры (`tools/genresp`) и
   правит руками только исключения; P1.18 проверяет это побайтно через оракул. Экономия ≈3k строк ручного кода.
   Если оракул найдёт модель, где порядок расходится, она уходит в список ручных.
3. **SDK-гейт фазы 1 требует retain** (почти все живые SDK-тесты сначала пишут память, 13 §2). Без изменения
   гейта он недостижим до фазы 2. План использует разделяющий прокси с Python-retain на mock-LLM (P1.32, 13 §2
   вариант b) и «прямой» список из 5 тестов без retain.
4. **Оценка фазы.** Исходные 0.5–1 неделя → ≈39 дней цикла последовательно, ≈20–22 дня критического пути при
   трёх сессиях (§3). Общий бюджет порта стоит пересмотреть: фаза 1 одна даёт ≈34.5k строк.
5. **Утверждение 15 §6 о версии неверно.** 15 §6: сервер отдаёт только `/version`, `/v1/version` → 404. Факт
   prod (17 §1) и 01 §2 (`http.py:5067`, `include_in_schema=False`): `/v1/version` отвечает 200. Go отдаёт оба;
   «исправление» Hermes-проб не требуется.
6. **API-ключ не на прод-пути** (17 F2: аутентификации нет). Задача дешёвая (~120 строк) и нужна для G8 и
   system-tests, поэтому оставлена в 1A, но может уйти в 1B без вреда.
7. **Каркас prompt preview в фазе 1** почти ничего не проверяет: валидация и 404. Предложение: перенести
   P1.31 целиком в фазу 2, где появятся рендеры и золотая матрица D4; `tools/previewcapture` полезен как ранний
   гейт промптов, но принадлежит D4.
8. **D2 «до любой серверной функции».** `pyre` и `tokenizer` фазе 1 почти не нужны (только fuzzy-теги и
   `tokenize_query`); план держит их в треке F, но они не блокируют веху 1A.

## Ревью: принятые и отклонённые замечания

Состязательное ревью от 2026-12-03, 18 замечаний: 18 принято, 0 отклонено. Каждое сверено с заметками и кодом
`reference/`. Номера идут в порядке списка ревью.

| # | Серьёзность | Где | Решение | Причина (одна строка) |
|---|---|---|---|---|
| R-01 | blocker | P1.12, DV-09, P1.14 | принято | 14 §9 и `exact*.env` фазы 0 ставят `VECTOR_INDEX_MIN_ROWS=1e9`. `per_bank_indexes_are_eager()` (`_vector_index.py:283`) ниже порога не строит индексы, поэтому `0` и `≥1e9` принимаются, а `0<N<1e9` получает отказ. Добавлены G1.3 (з) и G1.9 по профилю; правка DV-09 из P2.0 теперь делается в фазе 1 |
| R-02 | blocker | P1.20, P1.11, P1.12 | принято | `embeddings.py:1001-1005,1120-1127,2560-2567`: прод-модели нет в `MODEL_DIMENSIONS`, Python отправляет пробный запрос. Новая задача P1.35 стоит перед P1.11 и P1.12 и проверяется через C5/C6 |
| R-03 | major | §5, P1.21–P1.32 | принято | `maintenance.py:214-226`: при интервалах `1e9` цикл всё равно стартует (стартовый тик), только `0` его выключает. Профиль `p1-ref.env` и проверка выключенного цикла описаны в §4.0 |
| R-04 | major | P1.1–P1.3 | принято | P0.1, P0.3 и P0.13 уже дают каркас, часы и оракул. P1.1–P1.3 переписаны в задачи расширения, используются `$REF_PY` и приватные пути фазы 0; оценка −0.75 дня (а не −1.5: `ids`, `funcscan` и реестры остаются) |
| R-05 | major | §4.0, P1.21–P1.30, G1.6/G1.9 | принято | 14 §8.3: метки `T0+<s>` работают только при общих замороженных часах. Все сравнения идут через `hsrun pair` с одним файлом часов, у G1.4 — политика `R<rank>` |
| R-06 | major | §1 п.7, P1.16, G1.5 | принято | Закоммиченный `openapi.json` отформатирован с indent 2, прошёл `_restore_binary_format` и снят на lock-версии FastAPI. Go отдаёт снимок C3, `/docs` и `/redoc` попали в корпус, G1.5 переведён на наблюдения |
| R-07 | major | P1.14, DV-04, G1.6 | принято | 17 §1: в проде все флаги `true`. Флаги принудительно выключены, ответы «флаг выключен» совпадают побайтно, `p1-ref` выключает те же флаги у Python. Отказ на старте оставлен только для настроек без выключенного эквивалента |
| R-08 | major | §1 п.9, DV-04, routes.tsv | принято | 01 §2: L = 7. Шесть маршрутов отвечают текстами Python «флаг выключен» (`http.py` ~8645–9093), правило clone «нужны оба флага» перенесено. Решение D9 записано, вопрос В6 добавлен |
| R-09 | major | §4.7 | принято | P1.19 перенесён в 1A и стал предпосылкой P1.20. Типизированная очистка перенесена в P1.26, после P1.25 (11 §2.4 п.2a, п.6). Добавлены рёбра P1.14 → P1.35 → P1.11 → P1.12 и P1.13 → {P1.24, P1.27–P1.29}; путь пересчитан |
| R-10 | major | §9, P1.34, §5 | принято | Цели разделены на `gate-p1-cloud` и `gate-p1-mac`. В облаке G1.4 пишется как `pending-MAC`, фаза остаётся открытой (бриф: «opens familyclaw DB as is») |
| R-11 | major | P1.14, P1.15, P1.22 | принято | 17 §3.3 и 08 §11.1: `GET /config` отдаёт все 64 поля, включая отброшенные. `configscan` и оракул покрывают все 64, ключи `/config` сравниваются точно |
| R-12 | minor | G1.6, P1.13, P1.18 | принято | `http.py:821` (`datetime`) и `:2082` (`str`) дают на проводе разные формы времени. Добавлены `PydanticTime` и точная проверка класса формы в `httpdiff` |
| R-13 | minor | P1.24, P1.25 | принято | 13 §2: путь mock-reflect не проверен. Сид собирается так: воркер включён на `exact-mock` для retain и consolidation, MM — синтетическая SQL-фикстура (H1-02) |
| R-14 | minor | G1.10, P1.1 | принято | Список функций теперь генерирует `tools/funcscan` от обработчиков фазы. Исключения лежат в отдельном файле с причинами |
| R-15 | minor | G1.4, P1.33 | принято | Число 27 (17 §3.6) устареет. Теперь «все строки дампа, число печатается»; env копии задан (`mock` LLM, ключ или `DIMENSIONS`), новые `llm_requests` исключены |
| R-16 | minor | R2, В1, P1.12 | принято | 03 §3.4 уже показал совпадение схем. R2 понижен до «средний», отпечаток строится из закоммиченного дампа 03 без SSH, P1.12 остаётся CLOUD-OK |
| R-17 | minor | P1.14, P1.16, В5 | принято | 13 §8 (`.env`), 01 §4.4 (`root_path`), 01 §1 (`run_migrations_on_startup`): заведены DV-18 (`.env` не читается) и DV-17 (только verify), `BASE_PATH` реализован в P1.16 и вошёл в G1.5/G1.6 |
| R-18 | minor | §3, §4.7 | принято | Треки D+C и H (с P1.19 в 1A) ≈ 8.5 дня каждый определяют старт P1.20. Новая оценка: 1A ≈ 14–15 дней, фаза ≈ 20–22 дня критического пути, ≈ 39 дней последовательно; владельцы новых задач названы в §4.7 |

Допущения, принятые без вопроса пользователю:

- Если валидатор конфига не примет `0` для интервалов обслуживания, P1.19 подбирает другое значение, при котором
  `_any_job_enabled()` ложно.
- Порог отказа для `VECTOR_INDEX_MIN_ROWS` взят как в фазе 2 (`≥1e9`), а не `≥1e6`, как предлагало ревью: так
  фазы согласованы.
- Значение GUC `hindsight.embedding_model` для `openrouter` берётся из C6 фазы 0; в 17 оно не снято.
