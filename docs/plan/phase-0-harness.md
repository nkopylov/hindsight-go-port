# Фаза 0 — Стенд проверки (harness)

Статус: план (черновик планировщика, 2026-12-03; ревизия после состязательного ревью — раздел в конце). Вход: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12), inputs/research-digest.md, заметки docs/research/01–17.

## 1. Цель и граница фазы

Цель: собрать стенд, на котором Python 1.3.0 (колесо PyPI `hindsight-api-slim==1.3.0`, как на проде; **не**
исходники сабмодуля на 47831d5 — он на 12 коммитов api-slim впереди тега v1.3.0, см. P0.2) в конфигурации,
совпадающей с продом, прогоняется
детерминированно, а каждое его поведение (запросы к LLM/эмбеддингам, строки БД, ответы API, промпты, JSON-схемы)
записано в виде, с которым потом сравнивается Go. Серверного кода Go в фазе нет (стартовое правило брифа:
«no server code until the harness passes on Python twice in a row with identical results»).

Входит:

1. Эталонная установка Python 1.3.0 из **прод-фриза**, а не из `uv.lock` (17 F1, Appendix A; 15 §«Version pin
   hazard»): сам сервер — колесо `hindsight-api-slim==1.3.0` с PyPI, сверенное по sha256 с site-packages
   familyclaw; список утверждений заметок, которые меняет дельта `v1.3.0..47831d5`; прод-конфиг из 11 переменных (17 §1) и Postgres той же версии, что на familyclaw
   (PG 18.7 / pgvector 0.8.7 из pg0-embedded 0.18.1; 03 §4 последний пункт, 17 §2).
2. Заморозка времени: libfaketime с общим файлом часов для CPython и Postgres, прямой exec на macOS
   (14 §6.1–6.2); Go-сторона часов — `internal/clock` (`File`/`Fixed`/`Real`), потому что формат файла часов —
   это контракт стенда (14 §11).
3. `hsreplay` — прокси записи/воспроизведения LLM и эмбеддингов (14 §7, 08 §14).
4. `hsdump` — канонический дамп всех 30 таблиц и сравнитель (14 §8).
5. `hsrun` — запуск Postgres/сервера/прокси, сценарии YAML, тишина (quiescence), сравнение двух прогонов
   (14 §7.7, §11).
6. Набор SQL-инвариантов БД и триггер журнала переходов статусов (07 §6, §12; 03 §11 п.10; 04 §13 п.4;
   06 §4.3; 17 §3.7).
7. Извлечение промптов (вычисленные значения, sha256-lock, AST-проверка полноты), матрица golden-рендеров
   ~400 случаев, golden'ы Pydantic-схем и схем инструментов, MCP `tools/list` и OpenAPI с прод-версий
   библиотек (09 §5; 08 §8, §14.3; 02; 17 F1).
8. Python-оракул для дифференциального фаззинга (`tools/pyoracle`): сервер JSON-lines в эталонном venv и
   тонкий Go-клиент. Решение по вопросу брифа — см. §1.1.
9. Корпус: синтетика ru/de/en с краевыми случаями (все строки 04 §13 п.3), прод-путь D10 (проба версии,
   async retain, статус и retry операции), срез LoCoMo, приватная копия банка `family` вне git
   (бриф «Corpus»; 04 §13 п.3; 14 §7.8; 17 §2, §3.5, F5). Тела запросов Hermes-пути сняты с настоящего
   `hindsight-client` 1.3.0, а не написаны руками (01, дайджест: явные null внутри `include`).
   Сценарии фаз 4–5 (удаления, курирование, обновление mental models, страницы, директивы, вебхуки, конфиг
   банка, списки) записывают **сами эти фазы** тем же стендом; бюджет MAC-ONLY записи — по ~0.5 агент-дня
   на фазу (§3.1). Фаза 0 даёт для них приёмник вебхуков в `hsrun`.
10. Ворота детерминизма Python-vs-Python: H1–H8 из 14 §12 (две и десять одинаковых записей, контроль без
    задержки), калибровка списка volatile-полей, эталонные патчи D5 только по результатам измерений.
11. Базовые замеры качества в прод-конфиге (reranker off, BM25 off): BEIR SciFact, 19 no-LLM recall-кейсов,
    AMB LoCoMo/LongMemEval; калибровка «прод-режима» (H9) для порога фазы 6 (13 §4; 14 §12 H9; 17 F6).
12. Эмпирические проверки, оставленные заметками на фазу 0 (вывод null, самоссылки, версии библиотек,
    `encoding_format`, приём `1e9` в интервалах и т.д.; полный список — задачи P0.16–P0.17).
13. Прогон `hindsight-system-tests` **с тега v1.3.0** на эталоне (базовый список прошедших/упавших и время;
    13 §1, §11).
14. Ночной read-only прогон инвариантов против familyclaw (бриф, уровень 6) — скрипт и launchd-задание на Mac.

Не входит (и куда уходит):

* Go-пакеты `internal/pyfmt`, `internal/pyjson`, `internal/pyre`, `internal/tokenizer`, `internal/ids` и их
  фазз-цели — фаза 1 (D2; фаза 1 называется «Фундамент…»). Фаза 0 даёт им оракул и семена корпуса.
* Структурный дифф OpenAPI (`cmd/hsopenapi`, ворота уровня 1), golden'ы 422 (G4 из 01 §8), shared-DB
  «upgrade»-тест — фаза 1 (13 §5.1–5.2; 01 §8). Фаза 0 лишь фиксирует, какой `openapi.json` отдаёт эталон
  с прод-версией FastAPI (P0.16, C3).
* TLA+-модель очереди — фаза 4 (07 §13).
* Зеркалирующий прокси для тени на familyclaw — фаза 6 (17 F6, F7).
* Изменение прод-конфига familyclaw (D7) — только решение пользователя (§8).

### 1.1 Решение: серверы дифференциального фаззинга (Python-сторона) — в фазе 0

Python-сторона (`tools/pyoracle`) входит в фазу 0, Go-цели фаззинга — в фазу 1. Причины:

1. Оракул обязан работать в том же venv, что и эталон (Python 3.12.3, pydantic 2.14.4, regex 2026.11.25,
   dateparser 1.5.1, toktok-rs 0.5.0; 17 §2), а этот venv собирается здесь (P0.2). Иначе фаззинг сравнивает
   Go не с продом, а с `uv.lock`-окружением (17 F1).
2. Ворота D2 («zero diffs») в фазе 1 нужны с первого дня; если оракул пишется там же, первая неделя фазы 1
   уходит на Python-инструменты, а не на Go.
3. Тот же процесс отдаёт рендер промптов для фаззинга свободных слотов (09 §5.2, `render_server.py`) и таблицы
   MockLLM (08 §14.3 п.3) — это Python-эталон, а не код сервера; стартовое правило брифа не нарушается.
4. Стоимость мала (~600 строк Python + ~250 строк Go-клиента), реестр функций расширяемый: фазы 2–3 добавят
   chunker, difflib, trigram, `analyze()` (04 §11, 05 §11) без изменения протокола.

## 2. Предусловия

Прошлых фаз нет. Нужно:

| Что | Где | Для каких задач |
|---|---|---|
| Сабмодуль `reference/` на 47831d5 (только чтение; на нём цитаты заметок). Поведенческий эталон — тег `v1.3.0` того же репозитория и колесо PyPI; файлы с тега берутся `git -C reference archive v1.3.0 …` в `/.ref-v1.3.0/` (gitignored), сабмодуль не перепинивается | репозиторий | все |
| Заметки 01–17 в `docs/research/` | репозиторий | все |
| Linux-песочница: Go ≥ 1.25 c `GOTOOLCHAIN=auto` (подтянет 1.26, D1), `uv`, `faketime`/libfaketime, сеть до PyPI и GitHub | облако | CLOUD-OK задачи |
| Тулчейны SDK и TLC для следующих фаз: Node.js ≥ 20 + npm (сеть до registry.npmjs.org; TS SDK — `jest`), Rust stable + cargo (сеть до crates.io; Rust SDK с `build.rs`), Java 17+ (TLC, фаза 4). Проверяет `doctor.sh` (P0.2) и записывает версии; нет сети до реестров — вендорить зависимости в `/.sdk-cache/` (gitignored) на Mac и переносить архивом | облако и Mac | G1.7, G3-K, G5.7 (SDK py/ts/go/rust), G4.4 |
| Mac пользователя: libfaketime 0.9.13 (Homebrew; 14 §6.1, 15), OrbStack (необязательно), SSH-агент 1Password до familyclaw | Mac | MAC-ONLY задачи |
| Ключ OpenRouter (запись), ключ Gemini (судья AMB) | Mac или секреты облака (вопрос Q2) | P0.19a/b, P0.24, P0.25a, P0.26 |
| Бюджет на запись и оценки (вопрос Q3) | пользователь | P0.19a/b, P0.24, P0.26 |

## 3. Пакеты Go и оценка строк

| Пакет / каталог | Назначение | Источник дизайна | Go, строк | Тесты Go, строк |
|---|---|---|---|---|
| `internal/clock` | `Clock`, `Real`, `Fixed`, `File` (формат `FAKETIME_TIMESTAMP_FILE`, UTC, перечитывание по mtime); правило линтера против `time.Now` вне пакета | 14 §11, §6.2 п.3 | 150 | 150 |
| `internal/harness/jcs` | RFC 8785 (или вендор библиотеки после проверки на тест-векторах RFC) | 14 §11 | 200 | 150 |
| `cmd/hsreplay` + `internal/harness/replay` | прокси: режимы, канонизация чата, метки UUID, эмбеддинги по тексту с base64 как есть, очередь ответов по вхождениям, 403 + diff ближайшей записи, задержка ответа LLM и режим перестановки порядка ответов, псевдошаг `startup`, отказ записи при обрыве клиентом, режим `--chat=deny`, `/_ctl/*`, журнал сессии, учёт токенов | 14 §7, 08 §14.1–14.2 | 1 850 | 900 |
| `cmd/hsdump` + `internal/harness/dump` | `tables.yaml` на 30 таблиц, метки по содержимому, преобразования колонок, JSONL, сравнитель с допусками и группами равных, нормализатор ответов API | 14 §8, 03 §7, 07 F9 | 1 400 | 700 |
| `cmd/hsrun` + `internal/harness/{scenario,pgctl,proc}` | initdb/запуск PG под preload, файл часов, профили env, запуск Python-эталона (позже Go), шаги сценария, тишина (автоматическая после мутирующих шагов, быстрый отказ на `next_retry_at` в будущем), приёмник вебхуков, захват тел SDK, отчёт сравнения двух прогонов, `check-clock` (H1/H2) | 14 §7.1, §7.7, §11, §12 | 1 850 | 750 |
| `internal/harness/invariants` (+ `harness/sql/*.sql`) | запуск SQL-инвариантов в read-only транзакции, установка триггера `_status_log` в схеме `harness`, проверка допустимых переходов, межсхемные ссылки | 07 §6, §12; 03 §11 п.10 | 350 (+~400 SQL) | 250 |
| `internal/harness/oracle` | Go-клиент JSON-lines к `tools/pyoracle` (пул процессов, таймауты, классы ошибок Python) | 09 §5.2, 04 §11 | 250 | 150 |
| **Итого Go** | | | **≈6 050** | **≈3 100** |

Не-Go артефакты фазы: `tools/prompts/{extract,render_goldens}.py` ~700 строк (09 §7), `tools/schemas/dump_schemas.py`
~250, `tools/pyoracle/` ~600, копия system-tests с шимом запуска ~150 изменённых строк (13 §1.5, §10),
обёртки оценок `harness/evals/` ~250 (13 §10), захват тел SDK `tools/sdkcapture/` ~150, оценка стоимости AMB
~100, скрипты `scripts/harness/*.sh` ~350, SQL ~400; данные: ~45 файлов
промптов ≈106 KB (09 §2.6), ~400 golden-случаев, golden'ы схем, записи корпуса.

### 3.1 Переоценка трудоёмкости и объёма

Исходный документ: «0 harness (1 wk)», отдельной оценки строк для фазы 0 нет. По заметкам это занижено
примерно втрое:

* Только стенд (`hsreplay`+`hsdump`+`hsrun`+`clock`+`jcs`) — 4.9k строк Go без тестов (14 §11); с тестами,
  инвариантами и Go-клиентом оракула ≈8.1k.
* Промпты: ~45 фрагментов вместо «25–30», ~400 golden-случаев, AST-проверка полноты, ~0.7k Python (09 §2.6, §5, §7).
* Прод-зависимости расходятся с `uv.lock` на мажорные версии fastmcp/mcp/openai (17 F1): golden'ы MCP из
  02-mcp-goldens и всё, что снято с lock-окружения, нужно переснять — работа, которой в исходной оценке нет.
* Базовые замеры BEIR в репозитории сняты на локальных моделях с BM25 и реранкером, к тому же бимодальны —
  их нужно переснять в прод-конфиге N≥5 раз (13 §4.1); AMB не закреплён (13 §4.3).
* Ворота детерминизма — не «два прогона», а 10 прогонов + контроль без задержки + калибровка volatile-списка
  (14 §12 H6–H8) и разбор расхождений с возможными патчами эталона (04 §10, §13 п.5; D5).
* Калибровка прод-режима (H9) нужна потому, что органического трафика для тени почти нет (17 F6).

* Корпус расширен до всех строк 04 §13 п.3 и прод-пути D10, тела Hermes-пути сняты с SDK; запись идёт
  дважды — пилотная (только для H6/H7) и финальная после патчей D5.

Оценка: **≈34.25 агент-дня последовательно** (сумма задач §4), критический путь по таблице зависимостей
≈16.5 агент-дня (P0.1→P0.2→P0.3→P0.6→P0.7→P0.8→P0.14→P0.19a→P0.20→P0.21→P0.19b→P0.22→P0.27; ветка
P0.1→P0.4→P0.5 короче и в P0.8 не задерживает). Ветки P0.9–P0.13 (инварианты, промпты, схемы, оракул),
P0.16–P0.18 (проверки, system-tests) и P0.25a/b идут параллельно. При 2–3 параллельных сессиях —
**≈3.5 календарные недели**, плюс ожидание пользователя для MAC-ONLY задач (P0.15, P0.19a, P0.19b, P0.22,
P0.24, P0.25a, P0.26: ≈5.5 агент-дня). Объём: **≈6.05k строк Go + 3.1k строк тестов Go + ~2.7k строк
Python/SQL/sh**. Вне этой оценки: фазы 4–5 записывают свои сценарии (≈0.5 MAC-ONLY агент-дня на фазу, §1 п.9).

## 4. Задачи

Условные обозначения. «Оценка» — агент-дни цикла (1 д ≈ одна автономная сессия полного дня). Все команды
запускаются из корня репозитория. `$REF_PY` = `.venv-ref/bin/python` (прямой exec, не `uv run`; 14 §6.2 п.1).
Профили env лежат в `harness/profiles/`:

* `exact.env` — прод-конфиг из 17 §1 (LLM `openrouter` + `openai/gpt-6-luna`; эмбеддинги
  `openai/text-embedding-3-small`; `ENABLE_RERANKING=false`, `RERANKER_PROVIDER=flashrank`,
  `ENABLE_TEXT_SEARCH=false`; остальное по умолчанию) плюс перенаправление на прокси и ручки точного режима
  из 14 §9 (`LLM_MAX_CONCURRENT=1` и пооперационные `*_LLM_MAX_CONCURRENT=1`,
  `EMBEDDINGS_MAX_CONCURRENT_REQUESTS=1`, `RETAIN_MAX_CONCURRENT=1`, `RETAIN_STORE_MAX_CONCURRENT=1`,
  `CONSOLIDATION_LLM_PARALLELISM=1`, `WORKER_MAX_SLOTS=1`, **`WORKER_CONSOLIDATION_RESERVED_SLOTS=0`**
  (резерв по умолчанию `{consolidation: 2}` иначе даёт `shared_pool = max(0, 1−2) = 0`, и retain никогда не
  берётся; 07 §3.1, §3.3; остальные `*_RESERVED_SLOTS` по умолчанию 0 — проверяет C8), `WORKER_POLL_INTERVAL_MS=50`,
  `VECTOR_INDEX_MIN_ROWS=1000000000`, `DB_MAX_PARALLEL_WORKERS_PER_GATHER=0`, `DB_STATEMENT_TIMEOUT=0`,
  `LINK_EXPANSION_TIMEOUT=60`, `MAINTENANCE_START_JITTER_SECONDS=0`, интервалы обслуживания `1000000000`,
  `BANK_STATS_CACHE_TTL_SECONDS=0`), `QUERY_ANALYZER_LANGUAGES=en,ru,de` (D7), `PYTHONHASHSEED=0`, `TZ=UTC`,
  переменные libfaketime. Ретраи чата (`LLM_MAX_RETRIES` и пооперационные) — **прод-значения по умолчанию**
  (3): ответ 200 с пустым или битым JSON в проде ретраится, а путь JSON-repair идёт только на последней
  попытке (08 §3.3); промах replay — 403, он падает сразу и без `retries=0` (14 §7.5). `WORKER_MAX_RETRIES=0`
  (ретрай задачи переносит `next_retry_at` в будущее, под замороженными часами это зависание; P0.8);
  `EMBEDDINGS_MAX_RETRIES=0`
  (в `record` повторы к апстриму делает сам `hsreplay`, ответ эмбеддинга от числа попыток не зависит).
  Таймауты с запасом: `LLM_TIMEOUT=900`, `REFLECT_LLM_TIMEOUT=900`, `RETAIN_WALL_TIMEOUT`,
  `CONSOLIDATION_WALL_TIMEOUT`, `REFLECT_WALL_TIMEOUT` = `3600` (по умолчанию reflect — 30 с на запрос и 300 с
  на всё, а gpt-6-luna с `max_completion_tokens` ≥ 16000 может не уложиться; 08 §11.3, 07 §4.1, 14 §4.3);
  в тело запроса ни одна из этих ручек не попадает (отклонение H-3). Эмбеддинги — провайдер `openai` +
  `EMBEDDINGS_OPENAI_BASE_URL` на прокси (провайдер `openrouter` не перенаправляется; 14 §7.1).
* `prod.env` — для H9 (P0.23–P0.24) и замеров качества (P0.25–P0.26), по переменным:
  * как в проде (17 §1): все 11 прод-переменных, все ручки конкурентности, ретраев, таймаутов, слотов,
    `VECTOR_INDEX_MIN_ROWS`, интервалы обслуживания и `DB_*` — по умолчанию; реальные часы, без libfaketime;
  * сохраняет отклонения стенда: H-1 (эмбеддинги `openai` + base URL прокси — иначе нечего записывать и
    воспроизводить), H-2 (`QUERY_ANALYZER_LANGUAGES=en,ru,de` — это конфигурация, которую воспроизводит Go),
    RP-1 (`PYTHONHASHSEED=0`) и `TZ=UTC` (TZ хоста прода проверяет P0.15);
  * `prod-py.env` = `prod.env` без H-2 (анализатор как в проде) — только если ответ на Q1 «нет»: тогда P0.23 и
    P0.25 пишутся в двух вариантах, чтобы тень фазы 6 знала разброс и против прод-Python, и против варианта стенда.
* `exact-mock.env` — `exact.env`, но `LLM_PROVIDER=mock` (встроенный MockLLM, 08 §7) и эмбеддинги через прокси
  с апстримом `harness/devstub`. Devstub — **не** стаб system-tests: алгоритм `lexical.py`, но токенизатор
  Unicode-aware (`\w+` по code point, `casefold`) и дополнительные измерения из хэша полного текста, ширина 1536,
  детерминирован; иначе кириллица и умлауты падают на одну ось, у S10/S11 одинаковые векторы и массовые ничьи
  (13 §1.3, 14 §9, 05 §9 #3). Не требует ключей: нужен, чтобы отлаживать стенд в облаке до записи.

Зависимости (задача начинается, когда готовы перечисленные):

| Задача | Зависит от | Задача | Зависит от |
|---|---|---|---|
| P0.1 | — | P0.15 | P0.2, P0.9 |
| P0.2 | P0.1 | P0.16 | P0.8, P0.12 |
| P0.3 | P0.2 | P0.17 | P0.3, P0.13 |
| P0.4 | P0.1 | P0.18 | P0.2 |
| P0.5 | P0.4 | P0.19a | P0.8, P0.9, P0.14 (+P0.15 для приватной части) |
| P0.6 | P0.3 | P0.20 | P0.19a |
| P0.7 | P0.6 | P0.21 | P0.20 |
| P0.8 | P0.3, P0.5, P0.7 | P0.19b | P0.21 (+P0.15) |
| P0.9 | P0.3 | P0.22 | P0.19b, P0.15 |
| P0.10 | P0.2 | P0.23 | P0.19b |
| P0.11 | P0.10 | P0.24 | P0.19b |
| P0.12 | P0.3 | P0.25a / P0.25b | P0.8, C24 из P0.16 / P0.25a |
| P0.13 | P0.2 | P0.26 | P0.8, P0.19a (стоимость) |
| P0.14 | P0.8 | P0.27 | все |

### P0.1 Каркас репозитория — CLOUD-OK, 0.5 д

* Что: `go.mod` (`github.com/nkopylov/hindsight-go-port`, `go 1.26`, D1), каталоги `cmd/`, `internal/`,
  `tools/`, `harness/`, `scripts/harness/`, `testdata/`, `prompts/`, `corpus/`, `recordings/`, `baselines/`;
  `Makefile` с целями `test`, `lint`, `phase0-gate`; `.golangci.yml` с `forbidigo` на `time.Now|time.Since|time.Until`
  только для серверных пакетов: исключены `internal/clock`, `cmd/hs*`, `internal/harness/**` (стенду нужны
  реальные часы: `t_start/t_end` журнала прокси, «LLM idle», монотонные таймауты прогона R5; 14 §11 правило
  написано для сервера); `.gitattributes`: `prompts/** -text`,
  `testdata/**/golden/** -text` (09 §6 п.15). `.gitignore` дополняется: `/runs/`, `/.venv-ref/`, `/.venv-client/`,
  `/.ref-v1.3.0/`, `baselines/**/private*`, `!testdata/prompts/golden/**` (в нём уже есть `*.out`, а golden'ы
  P0.11 называются `.out`). `scripts/harness/guard-private.sh` — pre-commit-проверка: в индексе нет
  `corpus/private/`, `recordings/private/`, `*.dump`, **любого файла под `runs/`**, и в добавляемом содержимом нет
  строк, чьи хэши есть в `corpus/private/.text-hashes` (sha256 нормализованных предложений приватного корпуса,
  пишет P0.15; 14 §13.1). Раздел «Reference patches» и «Harness» в `docs/deviations.md`.
* Вход: D1, D11; 14 §11, §13.1; 09 §6 п.15; `.gitignore` (там уже `/corpus/private/`, `/recordings/private/`,
  поэтому приватные записи лежат в `recordings/private/`, а не в `testdata/private/` из 14 §7.8).
* Выход: файлы выше.
* Проверка: `go build ./... && go vet ./... && golangci-lint run && scripts/harness/guard-private.sh --self-test`
  (самотест создаёт временные файлы в `corpus/private/` и `runs/`, делает `git add -n` и ожидает отказ; файл с
  «приватной» строкой из фикстуры хэшей тоже отклоняется) — всё с кодом 0;
  `! git check-ignore -q testdata/prompts/golden/x/1.out` (golden не игнорируется); самотест линтера:
  `time.Now()` в фиктивном серверном пакете `internal/linttest` → `golangci-lint` отказывает, тот же вызов в
  `internal/harness/` проходит.

### P0.2 Эталонное окружение Python и Postgres — CLOUD-OK, 1.5 д

* Что: `scripts/harness/setup-ref.sh`:
  1. `uv python install 3.12.3`; `uv venv --python 3.12.3 .venv-ref`;
  2. `harness/ref/requirements-prod.txt` = Appendix A из 17 (187 пакетов) без строки `hindsight-api-slim`;
     `uv pip install --python .venv-ref --no-deps -r harness/ref/requirements-prod.txt`;
     `uv pip install --python .venv-ref --no-deps hindsight-api-slim==1.3.0` — **колесо PyPI, как на проде**
     (17 F1, Appendix A), а не `./reference/hindsight-api-slim`: сабмодуль на 47831d5 =
     `v1.3.0` + 12 коммитов api-slim (в т.ч. 00c9d19e2 — новая строка в concise-промпте извлечения, 40d0a89f7 —
     контекст соседних чанков и ручка `RETAIN_CHUNK_CONTEXT_TOKENS`, e5f2b5e16 — заголовки OpenRouter);
     `harness/ref/hindsight_api.sha256` — sha256 каждого установленного файла `hindsight_api/**`;
     сверка с `git -C reference archive v1.3.0 hindsight-api-slim/hindsight_api` (расхождения — в отчёт; сверка с
     прод site-packages — MAC-ONLY, в P0.15);
  2a. дельта-аудит: `git -C reference diff v1.3.0 47831d5 -- hindsight-api-slim` → раздел «Дельта v1.3.0..47831d5»
     в `docs/research/18-phase0-checks.md`: каждое утверждение заметок 01–16 (номера строк, тексты промптов,
     ручки конфига, поведение), которое дельта меняет, с поправкой; номера строк в заметках остаются от 47831d5;
  3. Postgres: бинарники из pg0-embedded 0.18.1 (`pg0 start` один раз для распаковки в
     `~/.pg0/installation/18.7.0/`, затем `pg0 stop`; дальше стенд запускает `bin/postgres` сам; 03 §4);
     запасной путь — `apt install postgresql-18 postgresql-18-pgvector` из PGDG (14 §10) с записью версий;
  4. libfaketime: `apt install faketime` (Linux) / Homebrew (Mac);
  5. `scripts/harness/doctor.sh` печатает JSON: версии Python, `hindsight_api.__version__`, `pip freeze` diff
     против `requirements-prod.txt`, `postgres --version`, версия `vector`, путь и версия libfaketime.
* Вход: 17 §2, Appendix A, F1; 03 §4; 14 §10; 15 «Version pin hazard».
* Выход: `scripts/harness/setup-ref.sh`, `scripts/harness/doctor.sh`, `harness/ref/requirements-prod.txt`,
  `harness/ref/doctor.expected.json`, `harness/ref/hindsight_api.sha256`, раздел «Дельта» в 18.
* Проверка: `scripts/harness/setup-ref.sh && scripts/harness/doctor.sh > /tmp/doctor.json &&
  $REF_PY -I -m pip check` — `freeze_diff` пуст (кроме платформенных пакетов, перечисленных в
  `doctor.expected.json` с причиной), `hindsight_api` = `1.3.0` из колеса PyPI (не editable, не путь), PG `18.7`,
  `vector` `0.8.7`; diff установленного пакета против `git archive v1.3.0` пуст или каждое отличие объяснено;
  раздел «Дельта» перечисляет все 12 коммитов `git log v1.3.0..47831d5 -- hindsight-api-slim`; если PG взят из
  PGDG — версия записывается в отклонения «Harness».

### P0.3 Часы и ядро `hsrun` (H1, H2) — CLOUD-OK, 1.5 д

* Что: `internal/clock` (`Real`, `Fixed`, `File`; 14 §11) и `cmd/hsclockprobe` (печатает `clock.File.Now()`
  — заменитель «Go stub server» из H1, пока Go-сервера нет). `cmd/hsrun`:
  `internal/harness/pgctl` (initdb, `postgresql.exact.conf` из 14 §5: `timezone=UTC`, `autovacuum=off`,
  `synchronize_seqscans=off`, `max_parallel_workers_per_gather=0`, `jit=off`, все таймауты 0, `fsync=off`;
  без `ALTER DATABASE … SET hnsw.ef_search` — сервер на каждом соединении сам ставит `ef_search=200`,
  `iterative_scan=strict_order`, `max_scan_tuples=4000`, а в retain — `SET LOCAL ef_search=60, iterative_scan=off`,
  так что настройка БД не действует; 05 §3, 03 §5), `internal/harness/proc` (прямой exec с `LD_PRELOAD` или
  `DYLD_INSERT_LIBRARIES`+`DYLD_FORCE_FLAT_NAMESPACE=1`, `FAKETIME_TIMESTAMP_FILE`, `FAKETIME_NO_CACHE=1`,
  `FAKETIME_DONT_FAKE_MONOTONIC=1`; никакого `/bin/sh`, `pg_ctl`, `uv run`; 14 §6.1 #4, §6.2), запуск эталона
  `$REF_PY -m hindsight_api.main` из пустого каталога с пустым `.env` (13 §8: `load_dotenv(override=True)`),
  ожидание `GET /health`. Подкоманды `hsrun doctor`, `hsrun check-clock`.
* Вход: 14 §5, §6, §11, §12 H1–H2; 13 §1.2, §8.
* Выход: `internal/clock`, `cmd/hsclockprobe`, `cmd/hsrun` (ядро), `internal/harness/{pgctl,proc}`,
  `harness/pg/postgresql.exact.conf`, `harness/profiles/{exact,prod,exact-mock}.env`.
* Проверка: `go test ./internal/clock/... ./internal/harness/pgctl/... ./internal/harness/proc/...` и
  `go run ./cmd/hsrun check-clock --profile exact-mock --server python` → код 0 и отчёт: `SELECT now()` = T0,
  `banks.created_at` первого банка = T0, после `advance 1d` второй банк = T0+1d ровно; время, записанное
  Python (поле `event_date` по умолчанию у retain без даты), = время, записанное БД, в пределах шага;
  `hsclockprobe` = T0 и T0+1d. Негативный тест H2: запуск через `/bin/sh -c` на macOS (или подмена preload
  пустым путём на Linux) → `hsrun` отказывается стартовать.

### P0.4 `hsreplay`, часть A: ключи, хранилище, режимы — CLOUD-OK, 1.5 д

* Что: `internal/harness/jcs`; канонизация чата по 14 §7.3 (удалить `prompt_cache_key`, `stream_options`,
  `metadata`; заголовки не входят; метки UUID и `mm-|kp-|kf-<hex32>` по первому появлению; ключ =
  sha256(JCS)); переписывание UUID в ответе при записи и обратная подстановка при воспроизведении,
  счётчик `hallucinated_ids`; хранилище `recordings/<corpus>/<scenario>/chat/<key>.json`,
  `emb/<k>.json`, `session.jsonl` (14 §7.8; тексты приватного корпуса в `emb/` не пишутся); режимы `record`,
  `replay`, `replay-or-record`; список ответов на ключ, n-е вхождение → n-й ответ, лишнее → промах
  `extra_call` (14 §7.5). Последовательность ретраев (тот же ключ после пустого/битого ответа) — это просто
  следующие вхождения. Псевдошаг `startup`: запросы до `/_ctl/session` и во время `restart_server` (пробы
  `"Say 'ok'"` и эмбеддингов `input:["test"]`; 09 §2 P.PROBE, 10 §1032–1074, 05 §12) хранятся в общей фикстуре
  `recordings/<corpus>/_startup/`, счётчик вхождений сбрасывается на каждом старте сервера (`/_ctl/server-start`
  от `hsrun`); промах пробы — такой же промах, хотя сервер его только логирует.
* Вход: 14 §7.3, §7.5, §7.8; 08 §14.2.
* Выход: `internal/harness/jcs`, `internal/harness/replay` (ключи, хранилище, режимы), `cmd/hsreplay` (сервер
  `/v1/chat/completions`).
* Проверка: `go test ./internal/harness/jcs/... ./internal/harness/replay/... -run 'JCS|Key|Label|Store|Occurrence'`:
  тест-векторы RFC 8785; одинаковый шаблон равенства UUID с разными значениями → один ключ; другой шаблон →
  другой ключ; `1` и `1.0` → один ключ; разный текст промпта (даже `", "` против `","`) → разные ключи;
  повтор ключа три раза → ответы 1,2,3, четвёртый → `extra_call`; `TestStartupPseudoStep`: проба до сессии и
  после двух рестартов отвечает из `_startup/` без промахов, в журнале шаг `startup`.

### P0.5 `hsreplay`, часть B: эмбеддинги, промахи, задержка, управление — CLOUD-OK, 2 д

* Что: `/v1/embeddings` с ключом на каждый текст и сборкой ответа по 14 §7.4 (base64 float32 как есть;
  при записи — один текст на запрос к апстриму; флаг, если апстрим вернул десятичные числа); промах в
  `replay` → **HTTP 403** `{"error":{"type":"replay_miss",…}}` (400 провайдер повторяет; 14 §7.5) +
  `misses.jsonl`; ближайшая запись по отпечатку `(endpoint, model, первые 120 символов system)` и
  унифицированный diff (14 §7.6); `--llm-reply-delay` (только чат); `--reply-order=reverse|perm:<seed>` —
  детерминированное возмущение: ответы чата внутри окна одновременных запросов отдаются в обратном порядке
  поступления (или по фиксированной перестановке), для доказательства патчей D5 (P0.21); `--chat=deny` —
  любой запрос чата → 403 и счётчик (для P0.25); в `record` обрыв соединения клиентом до ответа (таймаут
  сервера) помечает запись битой и валит прогон, ответ не сохраняется; `/_ctl/session`, `/_ctl/step`,
  `/_ctl/log`, `/_ctl/misses`, «LLM idle» для тишины (14 §7.2, §7.7); журнал
  `seq, session, step, endpoint, key, occurrence, t_start, t_end, usage`; суммирование токенов для отчёта о
  расходе; апстрим задаётся флагом (`https://openrouter.ai/api/v1`, ключ только в env прокси, никогда в
  записи) или `harness/devstub`.
* Вход: 14 §7.2, §7.4–7.7; 08 §14.2.
* Выход: `internal/harness/replay` (эмбеддинги, промахи, управление), `harness/devstub/` (~80 строк Python:
  `/v1/embeddings` по алгоритму `lexical.py` с Unicode-токенизатором и хэш-измерениями, ширина 1536;
  `README.md`: это не стаб system-tests). Тест devstub: ru- и de-тексты S10/S11 дают разные векторы, повтор —
  побайтно тот же.
* Проверка: `go test ./internal/harness/replay/... && go test ./internal/harness/replay -run '^$'
  -fuzz=FuzzEmbeddingRebatch -fuzztime=60s` (любое разбиение одних и тех же текстов на запросы даёт побитно
  те же векторы); golden-тест текста diff промаха; тест «промах → 403, сервер не ретраит» с фейковым клиентом
  (с `max_retries=3`); тест «клиент оборвал запрос в `record`» → прогон помечен битым, ответа в хранилище нет;
  тест `--reply-order=reverse` на трёх одновременных запросах → порядок ответов 3,2,1.

### P0.6 `hsdump`, часть A: политика таблиц, метки, преобразования — CLOUD-OK, 1.5 д

* Что: `harness/dump/tables.yaml` на все 30 таблиц 1.3.0 (неперечисленная таблица → ошибка) с политиками
  exact / drained-empty / multiset / excluded (14 §8.1); извлечение через `pgx` в read-only транзакции;
  уточнение меток по содержимому, префиксы `BK DOC E MU OBS MM PG DIR WH OP H`, `U?<n>` для чужих UUID
  (14 §8.2); преобразования колонок (14 §8.3): `timestamptz` → `T0+<s>.<6>`, векторы → `vec<n>:<sha256 LE f32>`,
  `jsonb` → JCS с метками внутри строк, `tsvector::text`, `worker_id` → `W`; `async_operations.error_message`
  нормализуется до класса ошибки (07 F9: трассировки Python не воспроизводимы); `chunks.chunk_id` и id
  документов с `retain_|file_` метятся; имена индексов `idx_mu_emb_*_<uid>` → метка банка (03 §7).
* Вход: 14 §8.1–8.3; 03 §2, §7, §8; 07 F9; схема `docs/research/03-schema-public-1.3.0-dim1536.sql`.
* Выход: `cmd/hsdump dump`, `internal/harness/dump`, `harness/dump/tables.yaml`.
* Проверка: `go test ./internal/harness/dump/... -run 'Policy|Label|Transform'` на БД, созданной эталоном
  (тест поднимает PG через `pgctl`, применяет схему из 03): тест полноты (`SELECT tablename FROM pg_tables
  WHERE schemaname = <схема профиля>` = ключи `tables.yaml`; схема `harness` из P0.9 не дампится), golden-дамп
  маленькой фикстуры.

### P0.7 `hsdump`, часть B: сравнитель и нормализатор ответов (H4) — CLOUD-OK, 1 д

* Что: `hsdump diff A B` — построчный diff JSONL по таблицам; `float_tol` (`|a-b| ≤ 1e-12·max(1,|a|)`) только
  для перечисленных колонок; группы взаимозаменяемых строк сравниваются как мультимножества; вывод первых
  8 различающихся компонент вектора; нормализатор ответов API (14 §8.4): списки по score — одинаковая длина и
  порядок меток, score ≤ 1e-9, группы равных score (≤1e-12) как мультимножества; списки по времени с `id` —
  последовательность групп; остальное точно. У каждой записи в `volatile`/`float_tol`/`excluded` обязательное
  поле `reason`. **`hsdump diff` с откалиброванными политиками — единственный критерий равенства дампов** во
  всех воротах (P0.19b, P0.21, G0.8, G0.9, G0.13): метки строк из групп взаимозаменяемых, равные по score
  группы и колонки `float_tol` могут различаться в байтах при равенстве по сравнителю, поэтому sha256
  `<table>.jsonl` воротами не служит. sha256 остаётся только для побайтно детерминированных артефактов
  (промпты, golden'ы, схемы).
* Вход: 14 §8.3–8.4, §12 H4; 05 §9 п.1, п.12.
* Выход: `cmd/hsdump diff`, `internal/harness/dump/{differ,normalize}`.
* Проверка: `go test ./internal/harness/dump -run TestDumpInvariance -count=1` — 1000 случайных перестановок
  всех UUID + сдвиг всех времён на константу с переносом T0 → `hsdump diff` пуст, а для фикстуры без групп
  взаимозаменяемых строк вывод побайтно тот же (H4);
  `go test ./internal/harness/dump -run TestReasonsPresent` — пустой `reason` валит тест.

### P0.8 Сценарии, тишина, сравнение прогонов — CLOUD-OK, 2 д

* Что: формат сценария YAML (шаги `http`, `advance_clock`, `advance_clock_past_retry`, `wait_quiescent`,
  `restart_server` (с переопределением env, напр. `WORKER_ENABLED=false`), `analyze`, `dump`, `invariants`;
  14 §11); тишина = нет запросов в прокси 300 мс **и** нет `pending/processing` в `async_operations` **и**
  счётчики строк всех таблиц не менялись два опроса подряд (14 §7.7). Семантика точного режима:
  * после **каждого мутирующего** `http`-шага (`POST/PUT/PATCH/DELETE`) `hsrun` сам ждёт тишину, иначе recall
    следующего шага гонится с фоновым retain/консолидацией, а два append к одному документу сворачиваются или
    нет в зависимости от 50-мс опроса (07 §3.2, §3.7; 04 §9.2, §10 #16); отключается только явным
    `quiesce: false` у шага (для сценариев свёртки, см. P0.14 S15b);
  * строка `pending` с `next_retry_at` > времени файла часов — немедленный отказ с `operation`, `error_message`,
    `retry_count` (под замороженными часами она не созреет никогда: `RetryTaskAt` консолидации без потолка,
    defer append-конфликта и backpressure, ретраи поллера без `WORKER_MAX_RETRIES`; 07 §3.5, §4.2–4.3, F8);
    сценарий, проверяющий ретраи, делает `advance_clock_past_retry` — сдвиг часов до `max(next_retry_at)+1 с`;
  * приёмник вебхуков: `hsrun` слушает `127.0.0.1:<port>`, профиль ставит
    `WEBHOOK_ALLOWED_HOSTS=127.0.0.1`, доставленные тела пишутся в `webhooks.jsonl` шага и сравниваются как
    ответы (14 §7.1);
  сохранение `{request,status,body}` каждого шага; `hsrun run`, `hsrun repeat --runs N`, `hsrun compare` с отчётом
  (промахи, мультимножество запросов по шагам, `hsdump diff`, diff ответов и вебхуков). Первый сквозной прогон
  на профиле `exact-mock` с двумя игрушечными сценариями.
* Вход: 14 §7.1, §7.7, §11, §12 H5–H6; 07 §3.2, §3.5, §3.7, §4.2–4.3; 13 §1.3 («settling»).
* Выход: `internal/harness/scenario`, подкоманды `hsrun`, `corpus/smoke/{S00-bank,S01-retain-recall}.yaml`.
* Проверка: `go run ./cmd/hsrun repeat --runs 3 --profile exact-mock --scenario corpus/smoke/S01-retain-recall.yaml
  --out runs/smoke` → код 0, `runs/smoke/report.json` содержит `identical: true`, `misses: 0` (S01 содержит шаг
  `restart_server`, чтобы путь стартовых проб был пройден до записи); тест «строка с будущим `next_retry_at`» →
  `hsrun` падает за < 5 с с именем операции; тест приёмника вебхуков на фейковой доставке.

### P0.9 SQL-инварианты и журнал переходов — CLOUD-OK, 1.5 д

* Что: `harness/sql/invariants/*.sql`, каждый файл — один запрос, «зелёный» = 0 строк; раннер
  `hsrun invariants --url … [--phase after-quiescence]` в `BEGIN READ ONLY … ROLLBACK`. Набор:
  * очередь I1–I9 (07 §12; I2 только для `pending`, 17 F9; I9 только после тишины);
  * концы связей существуют и в том же банке; временные веса ∈ [0.3,1]; семантические ∈ [0.7,1];
    `caused_by` = 1.0 (04 §13 п.4; 03 §13);
  * самоссылки: нет для `temporal`/`causal`/`entity`; для `semantic` — **ровно одна на каждую не-observation
    единицу** (поведение оригинала, 17 F4, 04 §8.3; D12 — повторяем, кандидат на исправление);
  * источники наблюдений существуют и в том же банке; `proof_count = cardinality(DISTINCT source_memory_ids)`,
    без дублей (06 §4.3, 17 §3.7);
  * `vector_dims(embedding)` = размерность профиля (1536); `chunk_index` документа = 0..n−1; `chunk_id` единицы
    указывает на чанк того же документа; `unit_entities` → сущности того же банка (04 §13 п.4);
  * у каждого банка ровно 3 индекса `idx_mu_emb_*` с верным предикатом, если `VECTOR_INDEX_MIN_ROWS=0`
    (03 §11 п.10); наличие FK `invalidated_mu_document_fkey` только в первой схеме (03 §5.3) — информационный;
  * `documents.content_hash = sha256(_sanitize_text(original_text))` — помечен `verify-first` (04 §13 п.4);
  * нет межсхемных ссылок (бриф, уровень 6; system-tests используют несколько `DATABASE_SCHEMA`, 13 §1.5 п.2):
    id в `uuid`/`uuid[]`/`jsonb`-колонках схемы A (`source_memory_ids`, `result_metadata.document_ids` и т.п.)
    разрешаются внутри A; запускается для каждой схемы с таблицами Hindsight;
  * только для точных прогонов после тишины: нет `pending` с `next_retry_at` в будущем относительно файла часов.
  `harness/sql/status_log_trigger.sql` — в отдельной схеме `harness`: таблица `harness._status_log`, функция и
  триггер `AFTER UPDATE OF status OR DELETE` на `async_operations` пишут
  `(operation_id, old.status, new.status, task_payload IS NULL)`, только в БД стенда; схема `harness`
  исключена из `hsdump` и из сравнений `pg_dump --schema-only` (C23 снимает схему до установки триггера или
  с `--exclude-schema=harness`; сам триггер на таблице исключается из сравнения по имени `harness_*`);
  проверка допустимого множества переходов из 07 §6 (звёздочные — только для родителей без payload).
* Вход: 07 §6, §12; 03 §11 п.10, §13; 04 §13 п.4; 06 §4.3; 13 §1.5; 17 F4, F9, §3.7.
* Выход: `harness/sql/**`, `internal/harness/invariants`, шаг `invariants` в сценариях.
* Проверка: `go test ./internal/harness/invariants/...` — для каждого инварианта есть позитивная и
  негативная фикстура (вставка нарушающей строки → ровно 1 строка в результате; для межсхемного — две схемы
  со ссылкой из одной в другую); триггер ловит запрещённый переход `cancelled→processing`; `hsdump` на БД с
  установленным триггером проходит тест полноты.

### P0.10 Извлечение промптов — CLOUD-OK, 1 д

* Что: `tools/prompts/extract.py` (в `$REF_PY`): ручной `prompts/manifest.yaml` (`id`, `python`, `kind`
  ∈ literal | pyformat-template | fragment, `slots`, `source`); вычисление значений (не копирование исходника:
  продолжения строк, `\\n`, f-строки уровня модуля, `.replace`; 09 §6 п.1) → `prompts/<area>/<id>.txt` без
  добавочного перевода строки; `prompts/manifest.lock.json` (sha256, длина, слоты); AST-проверка полноты по
  модулям из 09 §5.1 п.4 (строковые константы и литералы ≥ 200 байт вне манифеста и вне `ignore`-списка с
  причиной → ошибка); дампы `get_reflect_tools(...)` по всем комбинациям флагов → `prompts/reflect/tools/*.json`
  (`indent=1`, `ensure_ascii=False`; 09 §5.1 п.5). MCP-тексты (описания инструментов, `_EDIT_DOC`,
  `_INVALIDATE_DOC`) — тот же манифест, область `mcp` (09 §2.5).
* Вход: 09 §2, §3, §5.1, §6; 02.
* Выход: `tools/prompts/extract.py`, `prompts/**`.
* Проверка: `$REF_PY -I tools/prompts/extract.py --check` → код 0 (lock совпадает с файлами, 0 непокрытых
  литералов); повторный запуск `extract.py` не меняет ни байта (`git diff --exit-code prompts/`); в
  `prompts/` есть 11 якорных фраз system-tests (09 §4) — `grep -rF` по списку из `steps.py`.

### P0.11 Матрица golden-рендеров — CLOUD-OK, 1.5 д

* Что: `testdata/prompts/cases.jsonl` (~400 случаев по матрице 09 §5.2: retain-режимы × causal × optional
  dims × labels × язык × миссия со скобками/юникодом/пробелами × event_date × metadata × context ×
  соседи; consolidation 0/1/n наблюдений, ёмкость, часовые пояса; reflect F.TOOLS все флаги × бюджеты ×
  директивы × диспозиция; delta с обрезкой реальным токенайзером; re-ask, `tools_via_schema`
  `as_text_messages`/`turn_request`); `tools/prompts/render_goldens.py` рендерит реальными билдерами, часы
  закреплены подменой `reflect.prompts.datetime` (не libfaketime; 09 §5.2) → `testdata/prompts/golden/<builder>/<n>.out`
  (сырые байты; списки сообщений — канонический JSON); ожидаемые исключения (`KeyError` у `{{{c}}}`, 09 §6 п.2)
  записываются как `{"error_class": …}`.
* Вход: 09 §3, §5.2, §6 (все пункты); 08 §2.6, §14.3 п.4.
* Выход: `tools/prompts/render_goldens.py`, `testdata/prompts/**`.
* Проверка: `$REF_PY -I tools/prompts/render_goldens.py --check` дважды подряд → код 0, файлы побайтно те же;
  `jq -s length testdata/prompts/cases.jsonl` ≥ 380; отчёт покрытия: каждый билдер из 09 §5.2 имеет ≥ 1 случай,
  каждый флаг матрицы встречается в обоих значениях.

### P0.12 Golden'ы схем, инструментов, MCP — CLOUD-OK, 1 д

* Что: `tools/schemas/dump_schemas.py`: для каждой модели ответа LLM и её варианта (схема извлечения retain
  по режиму/causal/pattern/optional dims/labels; consolidation; reflect `done` с алиасами; delta/retraction ops;
  structured output) — `strict_json_schema`, `provider_json_schema` и текст `indent=2` мягкого пути
  (08 §8, §14.3 п.1; 04 §13 п.2) → `testdata/schemas/**`; MCP `tools/list` (multi/single/kb) и `initialize` с
  прод-версиями fastmcp 4.2.6 / mcp 2.3.0 на работающем эталоне (нужен сервер из P0.3) в **двух вариантах**:
  прод по умолчанию (knowledge banks включены, 49 инструментов на multi; 17 §1) → `testdata/mcp/prod/*.wire.json`
  и `ENABLE_KB=false` → `testdata/mcp/kb-off/*.wire.json`; diff обоих против `docs/research/02-mcp-goldens/`
  (сняты на 3.4.11/1.30.0; 17 F1). Контрактом Go вариант `kb-off` становится только вместе со строкой H-11
  («KB-инструменты MCP скрыты в Go»).
* Вход: 08 §8, §14.3; 04 §13 п.2; 02; 17 F1.
* Выход: `tools/schemas/dump_schemas.py`, `testdata/schemas/**`, `testdata/mcp/**`, раздел MCP в
  `docs/research/18-phase0-checks.md` (C4).
* Проверка: `$REF_PY -I tools/schemas/dump_schemas.py --check` дважды → побайтно то же; число вариантов
  схем извлечения = произведение осей матрицы из 04 §13 п.2 (скрипт печатает и сверяет).

### P0.13 Python-оракул `pyoracle` и Go-клиент — CLOUD-OK, 1.5 д

* Что: `tools/pyoracle/server.py` (запуск `$REF_PY -I tools/pyoracle/server.py`, протокол JSON-lines:
  `{"id","fn","args"}` → `{"id","ok","result"}` | `{"id","ok":false,"error_class","error_msg"}`), реестр
  функций для D2: **pyfmt** (`str.format` с классами ошибок, `escape_for_prompt`, `repr`, `strip`/`isspace`,
  `splitlines`, срез по code point, `isoformat` варианты, `fromisoformat`, подмножество `strftime`, `round`,
  `str(float)`, `title`), **pyjson** (`json.dumps` во всех режимах из 09 §6 п.4, `default=str`,
  `model_dump_json` для `StructuredDocument`), **pyre** (`re`/`regex` match/findall/sub, классы `\w \b \d \s`
  по code point, `lower`/`casefold`), **tokenizer** (toktok `count`/`truncate` o200k_base), **render**
  (билдеры промптов по имени, 09 §5.2), **mock** (`_build_mock_facts`, `_build_mock_consolidation`,
  `_compliant_tool_call`; 08 §14.3 п.3). Генератор семян `tools/pyoracle/seeds.py` → `testdata/oracle/seeds/*.jsonl`
  (CJK, emoji/ZWJ, комбинирующие, `İ ß ς`, NBSP, `\x1c-\x1f`, `\x85`, U+2028/2029, фигурные скобки; без
  одиночных суррогатов — 09 §5.2, отклонение). `internal/harness/oracle`: пул процессов, таймаут, проброс
  классов ошибок.
* Вход: 09 §5.2, §6; 04 §11; 05 §11 п.1; 08 §14.3; D2.
* Выход: `tools/pyoracle/**`, `internal/harness/oracle`, `testdata/oracle/seeds/**`.
* Проверка: `$REF_PY -I tools/pyoracle/selftest.py` (каждая функция реестра отвечает на свои семена,
  включая ожидаемые ошибки) и `go test ./internal/harness/oracle -run TestRoundTrip` (10 000 вызовов,
  0 сбоев протокола, перезапуск упавшего процесса). Сюда же проверка C19: `strftime('%Y')`/`'%B %d %Y'` для
  года < 1000 — результат пишется в `18-phase0-checks.md` (04 §14 вопрос 7).

### P0.14 Корпус: синтетика ru/de/en, прод-путь D10 и срез LoCoMo — CLOUD-OK, 3 д

* Что: сценарии YAML в `corpus/synthetic/` и `corpus/locomo/` (тексты вымышленные, без реальных имён).
  Правила точного режима (14 §9): один документ на вызов retain (кроме сценариев, которые проверяют именно
  пакет); всегда `event_date` и `query_timestamp`, кроме строк про отсутствующую дату; всегда `types` в recall;
  нет повторяющихся текстов в банке. Форма запросов как у Hermes 1.2.4 (17 §2, F5): retain async +
  `update_mode` `replace|append`, `observation_scopes:"shared"`, `event_date` со сдвигом `+01:00`, строковые
  `metadata`, теги `kind:id`; recall `types=observation,world`, `budget=mid`, `max_tokens=4096`; reflect
  `budget=mid`.
  **Тела шагов Hermes-пути не пишутся руками.** `tools/sdkcapture/` в отдельном `.venv-client` с
  `hindsight-client==1.3.0` (PyPI, как у Hermes; 17 §2) вызывает `aretain_batch`/`arecall`/`areflect`/
  `get_operation_status`/`retry_operation` с аргументами плагина 1.2.4 (исходник с коммита f14cc1eb5; 15) против
  `hsrun capture` (записывает метод, путь, заголовки без авторизации, сырые байты тела) → `corpus/sdk-bodies/*.json`;
  шаги с тегом `hermes: true` ссылаются на эти тела (с подстановкой текста/даты в заранее отмеченные поля),
  потому что SDK шлёт явные `null` внутри `include`, а отсутствие vs `null` меняет умолчания сервера (01,
  дайджест HIGH RISK).
  Сценарии:
  * S10 ru, S11 de, S12 en — короткие документы с относительными датами в тексте («позавчера», «letzten
    Dienstag»), умлауты, кириллица в именах сущностей (05 §9; 13 §1.3 — system-tests ru/de не покрывают);
  * S13 документ > 3000 code points (3+ чанка, 04 §9.1); S14 JSON-массив реплик (как seed-документ прода:
    34 чанка по репликам, 17 §3.5);
  * S15a append ×2 к одному документу с тишиной между ними (без свёртки; 17 F5); S15b детерминированная
    свёртка: `restart_server` с `WORKER_ENABLED=false`, два append (`quiesce: false`), `restart_server` с
    воркером → оба `pending` сворачиваются при захвате (07 §3.7, `fold.py`); S16 одна сущность под несколькими
    именами в одном и в разных retain (04 §13 п.3); S17 теги и области консолидации, явный запуск консолидации;
  * S18 продвижение часов на 3 дня между retain и recall (рекенси, окна времени); S19 повторный retain того же
    тела (no-op) и правка хвоста (delta; 04 §9.3); S20 reflect ×2 (D10; в проде 0 вызовов — 17 F6);
  * S21+ — остальные строки 04 §13 п.3: документ > 10 000 токенов (под-пакеты, `full_document_body`); JSONL;
    пакет из нескольких элементов без `document_id` и со смешанными id; append JSON-массива; append ×N со
    свёрткой (как S15b, N=4); вставка в начало (все чанки меняются); усечение (чанки удаляются); правка только
    metadata/тегов; `reprocess_document`; сущности вызывающего при `resolve_entities=false`; «John Smith»/«Jane
    Smith»; «Room 101»/«Room 102»; турецкая `İ`; имя > 512 символов; `event_date` отсутствует / `null` / наивная /
    с поясом; факты без дат; `metadata` с нестроковыми значениями;
  * S30 прод-путь D10 целиком: проба версии (`/v1/version` → `/version` → `/api/version`, как плагин; 15, 17 §2),
    async retain, опрос статуса операции, принудительный сбой — `hsreplay` по директиве шага отдаёт на один
    ключ чата ошибку 500 нужное число раз (запись `injected_error` в хранилище, воспроизводится так же),
    операция падает → `retry_operation` → успех; затем recall и reflect;
  * `corpus/queries/synthetic.yaml` — ≥ 60 recall-запросов ru/de/en, часть с датами.
  * LoCoMo: `reference/hindsight-api-slim/tests/fixtures/locomo_conversation_sample.json` (13 §7; один
    разговор, 218 KB) → срез: первые 6 сессий, одна сессия = один документ с датой сессии как `event_date`,
    вопросы `qa`, относящиеся к этим сессиям, → recall-запросы; атрибуция CC BY-NC 4.0 в `NOTICE.md` (15).
* Вход: бриф «Corpus»; 01 (null в `include`); 04 §9, §10 #16, §13 п.3; 05 §9; 07 §3.7; 13 §1.3, §7; 14 §9;
  15 (лицензии, плагин 1.2.4); 17 §2, F5, F6, §3.5.
* Выход: `corpus/{synthetic,locomo,queries,sdk-bodies}/**`, `tools/sdkcapture/`, `corpus/README.md` (правила
  корпуса, семантика автотишины, S15a/S15b).
* Проверка: `go run ./cmd/hsrun lint-corpus corpus/` (схема YAML, правила точного режима, отсутствие
  дублей текста, наличие `types`/`event_date`/`query_timestamp` там, где строка их не исключает; шаги
  `hermes: true` побайтно равны захваченному телу SDK после подстановки) → код 0; таблица покрытия: каждая
  строка 04 §13 п.3, кроме «concurrent append conflict» (только прод-режим), имеет сценарий; прогон всех
  сценариев на `exact-mock` → `hsrun repeat --runs 2` даёт пустой `hsdump diff`; в S15b свёртка
  подтверждена (одна задача retain на два append).

### P0.15 familyclaw: приватный корпус, сверка эталона, read-only инварианты — MAC-ONLY, 1 д

* Что: по SSH (`IdentityAgent` launchd, 17 преамбула) в режиме только чтения (`BEGIN READ ONLY`,
  `default_transaction_read_only=on`): `pg_dump -Fc` банка в `corpus/private/familyclaw-<date>.dump`
  (нужен и фазе 1 для ворот «opens DB as is», 03 §11 п.3); выгрузка 5 документов с `retain_params`,
  `event_date`, порядком и временем создания (17 §3.5) в `corpus/private/family/*.yaml` — сценарий
  «пересоздать банк теми же retain»; набор запросов `corpus/private/queries.yaml`: тексты cron-промптов из
  журнала + ~100 вопросов по фактам банка (тень на органическом трафике бессмысленна, 17 F6);
  `hsrun invariants` против прода через туннель → сравнить с 17 §3.7 (ожидание: всё 0, кроме семантических
  самоссылок, которые новый инвариант принимает); заодно `systemctl cat hindsight` → `WorkingDirectory` и
  наличие `.env` (13 §8, вопрос про `override=True`); часовой пояс хоста и процесса (`timedatectl`, `date +%Z`,
  `TZ` из окружения юнита, `time.tzname` в venv hindsight) — стенд держит `TZ=UTC`, а 14 §2 насчитывает 83 вызова
  `datetime.now`, часть может быть наивной. **Сверка эталона**: `sha256sum` всех файлов `hindsight_api/**` в
  прод site-packages против `harness/ref/hindsight_api.sha256` из P0.2 — должно совпасть (иначе эталон
  переустанавливается из прод-файлов и это строка H-5). `corpus/private/.text-hashes` для `guard-private.sh`.
  Ночной прогон: `scripts/harness/nightly-familyclaw.sh` (туннель, `hsrun invariants` read-only, отчёт только
  счётчиками в `~/Library/Logs/hindsight-harness/`) и launchd-задание `harness/launchd/*.plist`, устанавливаемое
  на Mac пользователя (бриф, уровень 6). Тот же ночной прогон проверяет **дрейф эталона**: `alembic_version` =
  `kbtok1a2b3c4`, sha256 `hindsight_api/**` прода = `harness/ref/hindsight_api.sha256`, `pip freeze` прод-venv =
  17 Appendix A, версия плагина Hermes = 1.2.4; любое отличие — отдельная строка `drift` в отчёте (обновление
  прода посреди проекта обесценивает записи и отпечаток схемы, README §4 в.34). Ночь, когда Mac спал или
  1Password-агент не дал ключ, пишется как `skipped`, а не как зелёная. Анонимизация — по ответу на Q4 (по умолчанию нет:
  пользователь разрешил реальные данные вне git).
* Вход: 17 (весь); 03 §4, §11 п.3; 07 §12; 13 §8; 14 §2.
* Выход: `corpus/private/**` (gitignored), `scripts/harness/nightly-familyclaw.sh`, `harness/launchd/*.plist`,
  строка в `18-phase0-checks.md` (только счётчики, версии и хэш-сверка, без данных).
* Проверка: `scripts/harness/guard-private.sh` → код 0; `git status --porcelain corpus/private` пуст;
  отчёт инвариантов: все 0, семантические самоссылки = числу world+experience единиц; хэш-сверка эталона
  с продом: 0 различий; `launchctl print` показывает задание, первый ночной отчёт существует.

### P0.16 Эмпирические проверки A: API и провод — CLOUD-OK, 1 д

Каждая проверка — скрипт `harness/checks/Cn-*.sh` (или шаг сценария) с машинно проверяемым ожиданием;
результат и вывод — строка в `docs/research/18-phase0-checks.md` и, если нужно, строка в `docs/deviations.md`.

| id | Проверка | Ожидание / что делать при ином результате | Источник |
|---|---|---|---|
| C1 | `POST /v1/default/banks/{b}/memories/recall` с `trace:false` на `exact-mock` | в теле есть `"trace": null` (и другие null-поля); если нет — фаза 1 строит `apiresp` с exclude-none по маршрутам | 01 §4.4, §8 G2 |
| C2 | retain на `exact-mock` → `SELECT count(*) FROM memory_links WHERE from_unit_id=to_unit_id AND link_type='semantic'` | = числу world+experience единиц | 04 §8.3, 17 F4 |
| C3 | `GET /openapi.json` эталона с FastAPI 0.165.0 против `reference/hindsight-docs/static/openapi.json` (оба через JCS) | одинаковы, иначе diff в `testdata/openapi/served-vs-committed.diff` и пункт в «Решения к пересмотру» (что считать контрактом) | 13 §5.1, 17 F1, D3 |
| C4 | MCP `tools/list`/`initialize` на fastmcp 4.2.6 (прод по умолчанию и `ENABLE_KB=false`) против `02-mcp-goldens` | расхождения перечислены; новые golden'ы — в `testdata/mcp/{prod,kb-off}/` (P0.12); на multi в прод-варианте 49 инструментов | 02, 17 §1, F1 |
| C5 | журнал прокси при старте и retain: тело `/embeddings` | `encoding_format:"base64"`, нет `dimensions`; есть стартовый пробный вызов `input:["test"]`; клиент openai 3.60.0 декодирует base64 через numpy | 05 §12, 14 §7.4, §13.1 |
| C6 | `embedding_model_id()` и `SHOW hindsight.embedding_model` для провайдера `openai`+base URL и для `openrouter` | одинаковые значения; иначе отклонение стенда с последствием для фазы 1 (GUC) | 12 (reembed GUC), 14 §7.1, 17 §3.9 |
| C8 | старт с `exact.env` и `exact-mock.env`, вывод разрешённого конфига (`GET …/banks/{b}/config` + дамп `HindsightConfig`) и стартовая строка `[WORKER_STATS]` | все ручки 14 §9 приняты (в т.ч. `1e9` в интервалах); воркер: `max_slots=1`, ΣR=0, `shared_pool=1` (`slots=0/1 shared=0/1`, без `reserved`); ретраи чата = 3, `LLM_TIMEOUT`/`REFLECT_LLM_TIMEOUT`/`*_WALL_TIMEOUT` = значениям профиля; иначе отключать задания их флагами | 07 §3.1, §3.3; 08 §3.3, §11.3; 14 §13.1; 17 §1 |
| C24 | импорт банка (`/transfer/import`, архив SciFact) на `exact-mock` с наблюдениями по умолчанию | ставится ли в очередь консолидация и есть ли чат-вызовы (`hsreplay --chat=deny` считает их); результат решает настройку P0.25 | 12 (import), 13 §4.1, 17 §3.3 |
| C14 | recall по никогда не писавшемуся банку; один `operation_id` в двух банках | коды ответа записаны (ожидание по комментариям плагина: 404 и 409) | 15 Q, 01 §5 |
| C17 | живые тесты Python-клиента (`test_main_operations.py`) против эталона на `exact-mock` | число прошедших/упавших; решает, годится ли `mock` для уровня 2 в фазе 1 | 13 §2 |

* Выход: `harness/checks/**`, `docs/research/18-phase0-checks.md` (разделы C1–C17, C24).
* Проверка: `scripts/harness/run-checks.sh A` → код 0 (скрипт падает, если у проверки нет записанного
  результата; «неожиданный» результат не валит задачу, а требует строки в 18 и в §«Решения к пересмотру»).

### P0.17 Эмпирические проверки B: даты, Postgres, точный поиск — CLOUD-OK, 1 д

| id | Проверка | Ожидание / последствие | Источник |
|---|---|---|---|
| C9 | `DateparserQueryAnalyzer.analyze()` по `tests/data/query_analyzer_golden.json` без 402 zh-ключей + запросы корпуса, `QUERY_ANALYZER_LANGUAGES` = None против `en,ru,de` | число отличающихся результатов и примеры → данные к Q1 (D7) | 15 §риски, 05 §6, 13 §7 |
| C10 | postgres из pg0 0.18.1 запущен напрямую под preload на Linux | `now()` = файл часов, переход по файлу на следующей транзакции; `vector`, `gen_random_uuid()` работают | 03 §14, 14 §6.1 #8 |
| C20 | точность HNSW `idx_mental_models_embedding*` для < 1000 строк **под реальными сессионными GUC сервера** (`ef_search=200`, `iterative_scan=strict_order`, `max_scan_tuples=4000`; и `ef_search=60`, `iterative_scan=off` для пути retain) | 200 случайных запросов: top-k по индексу = top-k seqscan; иначе в БД точного режима индекс удаляется (отклонение H-3) | 05 §3, 03 §5, 14 §9, §13.1 |
| C22 | `SHOW` всех настроек `postgresql.exact.conf` и сессионных GUC эталона (`jit`, `pg_trgm.similarity_threshold`, `hindsight.embedding_model`) | совпадают с ожидаемыми; таблица идёт в фазу 1 (03 §11 п.8) | 03 §6.2, §11 п.8; 14 §5 |
| C23 | старт эталона на пустой БД под `exact.env`: последовательность DDL (`log_statement=ddl`) и итоговый `pg_dump --schema-only --exclude-schema=harness` (до установки триггера `_status_log`) против `03-schema-public-1.3.0-dim1536.sql` (канонизация 03 §7) | побайтно равны; иначе фиксируем расхождение прод-фриза и lock | 03 §7, 17 F1 |

* Выход: `harness/checks/**`, разделы C9–C23 в `18-phase0-checks.md`.
* Проверка: `scripts/harness/run-checks.sh B` → код 0.

### P0.18 System-tests на эталоне — CLOUD-OK, 1 д

* Что: копия `hindsight-system-tests` **с тега v1.3.0** (`git -C reference archive v1.3.0
  hindsight-system-tests`; на 47831d5 есть истории под исправления после 1.3.0 — #6926 страницы 409, #6645
  контекст соседних чанков) в `harness/systest/`; в её `pyproject.toml` путь `[tool.uv.sources]`
  `../hindsight-clients/python` (editable; 13 §1.1) переписан на `../../.ref-v1.3.0/hindsight-clients/python`
  (клиент с того же тега); шим запуска:
  `server.py` читает `HINDSIGHT_SYSTEST_{SERVER,WORKER,ADMIN}_CMD` вместо `uv run --project …` (13 §1.5 п.1);
  для эталона команда — прямой запуск прод-фриз venv; логгер тел запросов стаба в JSONL (13 §1.6); autouse-фикстура
  в `conftest.py`: если задан `HINDSIGHT_SYSTEST_INVARIANTS_CMD`, после **каждого теста** она запускает набор `always`
  инвариантов P0.9 (размерность из конфига прогона — 384, не 1536) против БД теста и пишет строки нарушений в
  `runs/systest-invariants.jsonl` с id теста (бриф, уровень 6 «after each test»; фазы 4–5 включают её в G4.7, G5.6); прогон
  всего набора; базовый список `baselines/python-1.3.0/systest.json` (`{test_id: passed|failed|skipped, duration}`)
  и время прогона.
* Вход: 13 §1, §9, §10; 17 F1 (прод-зависимости ≠ lock — часть историй может упасть уже на Python).
* Выход: `harness/systest/**`, `baselines/python-1.3.0/systest.json`, `baselines/python-1.3.0/systest-requests.jsonl.zst`.
* Проверка: `cd harness/systest && HINDSIGHT_SYSTEST_SERVER_CMD="…/.venv-ref/bin/python -m hindsight_api.main"
  uv run pytest tests -q --junitxml=../../runs/systest-python.xml` завершён; число собранных элементов
  пересчитано на теге v1.3.0 (`pytest --collect-only -q | tail -1`; 501 у 13 §12 снято на 47831d5) и записано в
  `systest.json` как ожидаемое для G0.12; каждый элемент имеет статус; второй прогон даёт тот же набор `passed`
  (флейки помечаются с причиной, 13 §1.6).

### P0.19a Пилотная запись эталона (для H6/H7) — MAC-ONLY (CLOUD-OK, если ключ дан секретом), 0.5 д

* Что: H2 на Mac (`hsrun check-clock --profile exact --server python`); запись каждого публичного сценария
  `corpus/{synthetic,locomo}` **без патчей D5** в режиме `record` против OpenRouter (`hsrun run --mode record
  --upstream https://openrouter.ai/api/v1`) в `recordings/pilot/` (коммитится, чтобы CLOUD-OK задачи P0.20–P0.21
  могли его воспроизводить; удаляется коммитом после P0.19b), затем одна попытка `replay` на свежей БД. Пилот служит только входом P0.20: без патчей
  RP-2/RP-3 эталон может сам давать промахи и разные дампы (R1), а в `record` порядок завершения чанков
  задаёт реальная задержка OpenRouter, а не 150 мс прокси (14 §7.7). Проверка C7 на пилоте: в теле чата нет
  `temperature` и `seed`, `max_completion_tokens` ≥ 16000, `provider.require_parameters:true`, `response_format`
  `json_object` и схема в system (мягкий путь) для retain/consolidation, `json_schema` для шагов reflect
  (08 §2.5, §3.2; дайджест «gpt-6-luna»). Отчёт расхода токенов из журнала прокси — основа оценки стоимости
  P0.19b и P0.26.
* Вход: 14 §7, §10, §12 H5; 08 §3.2, §14; Q2, Q3.
* Выход: `recordings/pilot/**`, `baselines/python-1.3.0/recording-cost.json` (пилот), раздел C7 в 18.
* Проверка: запись существует для каждого сценария; промахи и расхождения replay посчитаны и записаны в
  отчёт (ворот record = replay здесь нет); ни одна запись не помечена битой (обрыв клиентом, P0.5).

### P0.20 Измерение детерминизма без патчей (H6, H7) — CLOUD-OK, 1 д

* Что: на пилотных записях P0.19a: `hsrun repeat --runs 10 --profile exact --mode replay --llm-reply-delay 150ms`
  по каждому сценарию (H6) и `--runs 5 --llm-reply-delay 0` на S13/S14 (H7); разбор каждого расхождения в
  один из классов: (a) дефект стенда — исправить; (b) настоящая недетерминированность значения без
  смыслового эффекта → `volatile` с причиной; (c) недетерминированность эталона, влияющая на данные или
  запросы к LLM → кандидат в патч D5. Ожидаемые кандидаты (c): порядок коммита чанков (04 §10 #1, 14 §4.1 #1),
  порядок ничьих графового плеча (`sorted(score_map)` по множеству случайных UUID, 05 §9 #1) — он меняет
  RRF и, через recall внутри консолидации и reflect, тела запросов к LLM (то есть даёт промахи replay
  у самого Python); SQL временных соседей `ORDER BY … LIMIT 20` без разрыва ничьих — решает, какие связи
  веса 0.3 записываются, а под замороженными часами равные `mentioned_at` внутри документа часты (04 §10 #5,
  §14); `document_unit_ids … ORDER BY created_at` на пути возобновления — порядок единиц для финального ANN
  (04 §10 #14).
* Вход: 14 §4, §5, §12 H6–H7; 04 §10, §14; 05 §9.
* Выход: `runs/h6/report.json`, `runs/h7/report.json`, раздел «Детерминизм» в 18 с классификацией.
* Проверка: отчёты существуют; у каждого расхождения есть класс; H7 явно отвечает «задержка нужна / не нужна».

### P0.21 Патчи эталона (D5), калибровка volatile, H6 зелёный — CLOUD-OK, 2 д

* Что: `harness/refpatch/NN-<slug>.patch` применяются `scripts/harness/apply-refpatches.sh` к
  установленному `site-packages/hindsight_api` в `.venv-ref` (**не** к `reference/`), хэши пропатченных
  файлов — в `harness/refpatch/applied.lock`; флаг `--without NN` для повторного измерения. Патч вводится,
  только если P0.20 показал класс (c) и тест воспроизводит расхождение без него. Кандидаты (D5): RP1
  `PYTHONHASHSEED=0` (env, уже в профиле); RP2 коммит чанков по `global_idx`; RP3 детерминированные разрывы
  ничьих — **по ключу, стабильному между прогонами** (не по UUID: 14 §5 — UUID-разрыв сам случаен; см.
  «Решения к пересмотру»), в том числе для SQL временных соседей и пути возобновления (04 §10 #5, #14) — ключ
  общий для патча и Go; если стабильного ключа нет, вместо патча — политика «множество» для связей
  `temporal` веса 0.3 в `tables.yaml` с причиной; RP4 последовательные группы многодокументного retain
  (04 §10 #2) — S21+ теперь содержит пакет без `document_id`, патч по результату P0.20. Для каждого патча —
  строка в `docs/deviations.md` «Reference patches» с последствием для прода. Калибровка
  `volatile`/`float_tol`/`excluded` (H8) с причинами.
  Доказательство нужности патча — **детерминированное возмущение, а не случай**: RP-2 — `hsreplay
  --reply-order=reverse` (и `perm:<seed>`) на retain-шагах S13/S14 пилотной записи (запросы извлечения от
  порядка коммита не зависят, промахов нет); RP-3 и ничьи SQL — два прогона с разными `PYTHONHASHSEED` и с
  перестановкой порядка вставки (`hsrun --permute-insert-order`, только для этой проверки) на `exact-mock`.
  Критерий: без патча под возмущением `hsdump diff` (или мультимножество запросов) не пуст, с патчем под тем
  же возмущением — пуст.
* Вход: D5; 04 §10, §14 вопрос 3; 05 §9; 14 §4.1, §7.7, §8.3, §12 H6–H8, §13.1, §13.2 п.4.
* Выход: `harness/refpatch/**`, `scripts/harness/apply-refpatches.sh`, обновлённый `harness/dump/tables.yaml`,
  `runs/refpatch-proof/report.json`.
* Проверка: для каждого патча отчёт возмущения: без патча — красный, с патчем — зелёный; H6 с патчами на
  `exact-mock`: `hsrun repeat --runs 10` по всем сценариям — `hsdump diff` пуст, мультимножества запросов по
  шагам и нормализованные ответы равны; на пилотной записи с патчами каждый промах объяснён тем, что патч
  меняет тело запроса (такие сценарии перезаписывает P0.19b); `go test ./internal/harness/dump -run TestReasonsPresent`.

### P0.19b Финальная запись с патчами и H5/H6 на ней — MAC-ONLY для записи (CLOUD-OK для повторов), 1 д

* Что: после P0.21 (патчи D5 применены, `applied.lock` зафиксирован) — запись всех публичных сценариев в
  `recordings/{synthetic,locomo}/**` (коммитятся; пилот удаляется), приватного — в `recordings/private/family/`
  (P0.22); затем `replay` на свежей БД (H5) и `hsrun repeat --runs 10 --llm-reply-delay 150ms` (H6) по каждому
  сценарию. Отчёт расхода токенов дополняет `recording-cost.json`.
* Вход: P0.19a, P0.21; 14 §12 H5–H6; Q3 (бюджет на вторую запись).
* Выход: `recordings/{synthetic,locomo}/**`, `baselines/python-1.3.0/recording-cost.json` (пилот + финал).
* Проверка: для каждого сценария `hsrun compare runs/<s>-record runs/<s>-replay` → `misses: 0`, `hsdump diff`
  пуст, `responses: equal`, вебхуки равны; `hallucinated_ids` = 0 или каждый случай разобран; H6: 10 прогонов —
  `hsdump diff` попарно пуст, мультимножества `(endpoint,key)` по шагам равны; ни одной битой записи.

### P0.22 Детерминизм на приватном корпусе — MAC-ONLY, 0.5 д

* Что: H5 и H6 (10 прогонов) на `recordings/private/family` с теми же патчами и списками.
* Проверка: как в P0.19b; отчёт без текста данных (только счётчики и хэши).

### P0.23 Калибровка прод-режима, часть 1: разброс recall на одной БД — CLOUD-OK (приватная часть MAC-ONLY), 0.5 д

* Что: в тени фазы 6 Go и Python читают копии одной БД, поэтому порог «top-10 ≥ 95%» калибруется разбросом
  recall на одинаковых данных. Исходная БД строится **под прод-настройками индексов**: replay финальной записи
  корпуса с `exact.env`, но `VECTOR_INDEX_MIN_ROWS=0` (per-bank partial HNSW создаются при создании банка, а не
  при старте инстанса; 05 §3.4, 14 §5, 03; у прода их 3 на банк, 17 §1) → `pg_dump` → 5 свежих инстансов с
  профилем `prod` (реальные часы, обычная конкурентность, сессионные GUC сервера `ef_search=200` и т.д.),
  все запросы `corpus/queries/*` (эмбеддинги запросов — replay) → попарное перекрытие top-10 (|A∩B|/10)
  и совпадение порядка. Перед замером `hsrun invariants` подтверждает ровно 3 индекса `idx_mu_emb_*` на
  каждый банк. Если Q1 = «нет», то же ещё раз с `prod-py.env`.
* Вход: 14 §5, §9 «Production mode», §12 H9; 03 §8 п.5; 05 §3; 17 §1, F6.
* Выход: `baselines/python-1.3.0/prodmode-recall-variance.json` (распределение, p1/p5/min, предлагаемый порог).
* Проверка: файл есть, ≥ 10 пар прогонов × все запросы; инвариант индексов зелёный в исходной БД; порог =
  min(p5 попарного перекрытия, 0.95) записан с формулой.

### P0.24 Калибровка прод-режима, часть 2: разброс с живым LLM — MAC-ONLY, 1 д

* Что: 3 (по Q3 — до 5) живых прогона корпуса `synthetic` и приватного с `prod.env` (каждый в режиме
  `record` в `recordings/prodmode/run-k/`, приватный — в `recordings/private/prodmode/`): число фактов на
  документ, Жаккар имён сущностей, число наблюдений, перекрытие top-10 по запросам, инварианты.
* Вход: 14 §9, §12 H9; 04 §10 «Production mode»; 06 (консолидация недетерминирована при живой модели).
* Выход: `baselines/python-1.3.0/prodmode-e2e-variance.json`.
* Проверка: файл есть, по каждой метрике min/median/max и предложенный допуск; инварианты 0 во всех прогонах.

### P0.25a SciFact и recall-кейсы: запись эмбеддингов — MAC-ONLY (CLOUD-OK, если ключ дан секретом), 0.25 д

* Что: эталон с `prod.env` без часов, эмбеддинги через прокси в `record`, чат — `hsreplay --chat=deny`
  (любой вызов чата → 403 и счётчик): импорт SciFact (1 812 фактов) и 19 архивов recall-кейсов + 50 запросов
  SciFact один раз → `recordings/evals/emb/**` (коммитятся: публичные данные). Если C24 показал, что импорт
  ставит консолидацию: для eval-банков перед импортом `PATCH …/config` с `enable_observations=false`
  (переопределение банка, строка в «Harness» H-12), иначе платные вызовы gpt-6-luna в записи и промахи с
  ретраями в replay (13 §4.1, 12 import, 17 §3.3).
* Проверка: число чат-вызовов = 0; запись существует; `recording-cost.json` дополнен.

### P0.25b Качество: BEIR SciFact и 19 recall-кейсов в прод-конфиге — CLOUD-OK, 0.75 д

* Что: тот же эталон и та же настройка банка, `hsreplay --mode replay --chat=deny`, 5 прогонов:
  `cd reference/hindsight-system-evals && HINDSIGHT_EVAL_LLM_PROVIDER=none HINDSIGHT_EVAL_LLM_MODEL=none
  uv run pytest tests evals/recall -k benchmark_beir --api-url $URL --retrieval-output out-k.json` и
  `… uv run pytest evals/recall --full -k test_recall --api-url $URL` (13 §4.1, §9). Плюс 2 прогона с
  `VECTOR_INDEX_MIN_ROWS=1000000000`, чтобы проверить, объясняет ли HNSW бимодальность (13 §4.1).
  (Evals запускаются из своего `uv.lock` с тега v1.3.0 — это клиент, не эталон.) Если Q1 = «нет», 5 прогонов
  повторяются с `prod-py.env`.
* Вход: 13 §4.1, §9; 17 §1 (reranker off, BM25 off); C24.
* Выход: `baselines/python-1.3.0/scifact.json` (все метрики × 7 прогонов), `recall-cases.json`.
* Проверка: файлы есть; для SciFact записаны min/max nDCG@10, MAP@10, Recall@10 по 5 прогонам; число
  чат-вызовов и промахов = 0 во всех прогонах; пороги upstream (nDCG@10 ≥ 0.83 и т.п.) **не** являются
  воротами — лишь записываются.

### P0.26 Качество: AMB LoCoMo и LongMemEval — MAC-ONLY, 1.25 д

* Что: сначала **оценка стоимости** без вызовов модели: `tools/evals/amb_cost.py` считает токены датасетов по
  сплитам (o200k_base) и умножает на измеренные в P0.19a токены на чанк retain (вход+рассуждение+выход) и на
  консолидацию → `baselines/python-1.3.0/amb-cost-estimate.json` с долларовой суммой; сумма идёт в Q3, и
  запуск ждёт согласия (до него — объём по умолчанию: LoCoMo10 + одна категория LongMemEval
  `--query-limit 20`). Затем: закрепить коммит AMB (`--amb-ref <sha>`, 13 §4.3); эталон с `prod.env`,
  LLM/эмбеддинги через прокси в `record` (`recordings/private/amb/` — из-за объёма, не из-за приватности);
  `uv run run-amb --dataset locomo --split locomo10 --api-url $URL --amb-ref <sha>` и `uv run run-amb --dataset
  longmemeval --split s --api-url $URL --amb-ref <sha> -- --category single-session-user --query-limit 20`
  (больше — только по Q3); судья Gemini. Стоп с отчётом, если расход превысил оценку вдвое.
* Вход: 13 §4.3; 15 (лицензии: LoCoMo CC BY-NC 4.0, AMB без лицензии — не вендорить); P0.19a (токены).
* Выход: `amb-cost-estimate.json`, `baselines/python-1.3.0/amb-locomo.json`, `amb-longmemeval.json` (точность
  по вопросам, bootstrap 95% CI, sha AMB, расход токенов).
* Проверка: оценка стоимости существует до первого платного вызова; файлы есть, содержат sha AMB, число
  вопросов, долю верных и CI; фактический расход ≤ 2× оценки.

### P0.27 Ворота фазы: двойной чистый прогон и отчёт — CLOUD-OK (приватная часть MAC-ONLY), 0.5 д

* Что: `scripts/harness/phase0-gate.sh` выполняет §5 целиком на чистом клоне и пишет
  `runs/gate/<ts>/gate-summary.json`; запускается дважды; отчёт фазы (ворота, расход токенов, отклонения,
  открытые вопросы) — в описании PR.
* Проверка: `scripts/harness/phase0-gate.sh --twice` → код 0 (см. §5, G0.13).

## 5. Ворота фазы

Фаза закрыта, когда `scripts/harness/phase0-gate.sh --twice` завершается с кодом 0 на чистом клоне в
Linux-песочнице (публичный корпус) и на Mac (приватный корпус, флаг `--private`). Скрипт выполняет пункты
G0.1–G0.12, пишет `gate-summary.json`, затем повторяет всё с нуля (новый каталог БД, новый venv не нужен) и
сравнивает (G0.13).

| # | Что | Команда | Зелёный, если | Тип сравнения |
|---|---|---|---|---|
| G0.1 | Модульные/свойства стенда (H3, H4) | `go test ./internal/clock/... ./internal/harness/... ./cmd/...` и `go test ./internal/harness/replay -run '^$' -fuzz=FuzzEmbeddingRebatch -fuzztime=60s` | все тесты зелёные; H4: 1000 перестановок UUID + сдвиг времени → `hsdump diff` пуст (для фикстуры без групп взаимозаменяемых строк — побайтно) | точно |
| G0.2 | Часы (H1, H2) | `hsrun check-clock --profile exact --server python` (Linux; на Mac — тоже) | `now()` PG = файл = Python = `hsclockprobe`; сдвиг на 1 д виден всеми ровно; запуск через `/bin/sh` отклоняется | точно |
| G0.3 | Окружение эталона | `scripts/harness/doctor.sh` против `harness/ref/doctor.expected.json` | freeze = прод-фриз (17 Appendix A) с перечисленными исключениями; `hindsight-api-slim` 1.3.0 из колеса PyPI, sha256 файлов = `harness/ref/hindsight_api.sha256` (= прод по P0.15) плюс `applied.lock` патчей; PG 18.7, vector 0.8.7 | точно |
| G0.4 | Промпты | `$REF_PY -I tools/prompts/extract.py --check` | lock sha256 = файлы; 0 непокрытых литералов ≥ 200 байт; 11 якорей из `steps.py` присутствуют | точно (байты) |
| G0.5 | Golden-рендеры | `$REF_PY -I tools/prompts/render_goldens.py --check` | ≥ 380 случаев; повторная генерация побайтно та же; покрытие флагов полное | точно (байты) |
| G0.6 | Схемы, инструменты, MCP | `$REF_PY -I tools/schemas/dump_schemas.py --check` | повторная генерация побайтно та же; число вариантов = ожидаемому | точно (байты) |
| G0.7 | Оракул | `$REF_PY -I tools/pyoracle/selftest.py && go test ./internal/harness/oracle` | все функции реестра отвечают; 10 000 вызовов без сбоя протокола | точно |
| G0.8 | Запись = воспроизведение (H5) | `hsrun run --mode replay` по каждому сценарию и `hsrun compare` с запуском записи | на финальных записях P0.19b: `misses.jsonl` пуст (включая псевдошаг `startup`); `hsdump diff` пуст; ответы и вебхуки равны | дампы — `hsdump diff` с политиками `tables.yaml`; ответы по §8.4 из 14 |
| G0.9 | 10 одинаковых прогонов (H6) | `hsrun repeat --runs 10 --profile exact --mode replay --llm-reply-delay 150ms` по каждому сценарию | `hsdump diff` попарно пуст во всех 10 (критерий только он, не sha256 файлов); мультимножество `(endpoint,key)` по каждому шагу одинаково; ответы равны | дампы и мультимножества запросов — точно; `memory_links`, `llm_requests` (сокращённые кортежи), группы взаимозаменяемых строк — как мультимножества; score в ответах — допуск 1e-9, группы равных score — мультимножества; колонки `float_tol` — 1e-12 отн. |
| G0.10 | Задержка (H7) и список volatile (H8) | `hsrun repeat --runs 5 --llm-reply-delay 0 --scenario S13,S14`; `go test ./internal/harness/dump -run TestReasonsPresent` | отчёт H7 содержит вывод «нужна/не нужна»; у каждой записи `volatile`/`float_tol`/`excluded` есть причина; `runs/refpatch-proof/report.json`: каждый патч D5 под детерминированным возмущением (`--reply-order`, разные `PYTHONHASHSEED`, перестановка вставки) без патча — красный, с патчем — зелёный | отчёт; точно |
| G0.11 | Инварианты | шаг `invariants` после каждого сценария всех прогонов G0.8–G0.9 + проверка `_status_log` | 0 строк по каждому инварианту (семантические самоссылки — ровно одна на не-observation единицу; нет межсхемных ссылок; нет `pending` с будущим `next_retry_at`); только допустимые переходы статусов | точно |
| G0.12 | Базовые замеры и проверки записаны | `scripts/harness/check-baselines.sh` | существуют и проходят JSON-схему: `systest.json` (число элементов = пересчитанному на теге v1.3.0 в P0.18), `scifact.json` (≥ 5 прогонов), `recall-cases.json`, `amb-cost-estimate.json`, `amb-locomo.json`, `amb-longmemeval.json`, `prodmode-recall-variance.json`, `prodmode-e2e-variance.json`, `recording-cost.json`; в `18-phase0-checks.md` есть результат для C1–C24 и раздел «Дельта v1.3.0..47831d5»; для каждого «неожиданного» результата есть строка в `docs/deviations.md` или в «Решениях к пересмотру» | наличие + схема; сами числа — статистические, не пороги |
| G0.13 | Дважды подряд | `phase0-gate.sh --twice` | `hsdump diff` между дампами двух прогонов по каждому сценарию пуст; число промахов (0) и счётчики инвариантов (0) равны; sha256 побайтно детерминированных артефактов равны: `prompts/manifest.lock.json`, `testdata/prompts/golden/**`, `testdata/schemas/**`, `testdata/mcp/**` | дампы — `hsdump diff`; артефакты — точно (байты) |

Что **не** является воротами фазы 0, хотя записывается: абсолютные значения SciFact/AMB (сравнение
«не хуже» — в фазах 3 и 6), пороги upstream для BEIR (13 §4.1), процент прохождения system-tests (это базовая
линия, с которой фаза 4–5 сравнивает Go), результаты прод-режима (это вход для порогов фазы 6).

Статистические величины, которые фаза 0 передаёт дальше:

* порог тени фазы 6 по top-10 = `min(p5 попарного перекрытия top-10 из P0.23, 0.95)`;
* допуски прод-режима (факты/сущности/наблюдения) — `min` попарного значения из P0.24 минус 0.05;
* «не хуже» для SciFact: метрика Go ≥ `min` Python по 5 прогонам; для AMB: доля верных Go ≥ нижней границы
  95% CI Python.

## 6. Отклонения, которые фаза ожидает записать

В `docs/deviations.md`, разделы «Harness» (только стенд, на прод и на Go-сервер не влияют) и «Reference
patches» (D5). Строки появляются до того, как ворота их принимают (D12).

| # | Раздел | Оригинал / прод | На стенде | Причина | Чем закреплено |
|---|---|---|---|---|---|
| H-1 | Harness | эмбеддинги через провайдер `openrouter` (жёсткий URL) | провайдер `openai` + `EMBEDDINGS_OPENAI_BASE_URL` на прокси | `openrouter` нельзя перенаправить (14 §7.1) | C5, C6 |
| H-2 | Harness | `QUERY_ANALYZER_LANGUAGES` не задан (все ~205 локалей, 17 F2) | `en,ru,de` в эталонных записях | D7; Go портирует только ru/en/de | C9 (число изменившихся ответов) |
| H-3 | Harness | прод-конкурентность и таймауты | ручки точного режима 14 §9 (конкурентность 1, `WORKER_MAX_SLOTS=1` и `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`, ретраи эмбеддингов и воркера 0 — ретраи чата как в проде, `VECTOR_INDEX_MIN_ROWS=1e9`, интервалы `1e9`, таймауты PG 0; `LLM_TIMEOUT`/`REFLECT_LLM_TIMEOUT` 900 с и `*_WALL_TIMEOUT` 3600 с; если C20 провалится — без `idx_mental_models_embedding*`) | детерминизм; в тела запросов ни одна ручка не попадает | `exact.env`, C8, C20 |
| H-4 | Harness | — | задержка ответа LLM в прокси 150 мс | порядок завершения чанков (14 §4.1 #1) | H7 |
| H-5 | Harness | venv из `pip` без lock | venv из прод-фриза; `hindsight-api-slim==1.3.0` из PyPI (не сабмодуль 47831d5), sha256 = прод; Python 3.12.3; PG 18.7 из pg0 0.18.1 (или PGDG — тогда версия) | эталон = прод, не `uv.lock` и не HEAD (17 F1, Appendix A) | G0.3, P0.15 |
| H-6 | Harness | — | таблицы `audit_log`, `bank_stats_cache`, `file_storage`, `attachments`, `kb_*` вне точного дампа; `llm_requests` — мультимножество; `error_message` — класс ошибки | отложенные функции, TTL-кэш, трассировки Python (14 §8.1; 07 F9) | `tables.yaml` с причинами |
| H-7 | Harness | Python принимает одиночные суррогаты | оракул и фаззинг их не передают | JSON-протокол и строки Go (09 §5.2; 04 §11) | семена оракула |
| H-8 | Harness | часы в рендере промптов — реальные | golden'ы промптов закрепляют часы подменой `reflect.prompts.datetime` | независимость golden'ов от хоста (09 §5.2) | G0.5 |
| H-9 | Harness | golden'ы MCP в `02-mcp-goldens` сняты на fastmcp 3.4.11 | контракт — снятые на прод-версии 4.2.6 | 17 F1 | C4, G0.6 |
| H-10 | Harness | 402 zh-ключа в `query_analyzer_golden.json` | исключены из проверок | китайские правила вне объёма (бриф) | C9 |
| H-11 | Deviation (Go, фаза 5) | MCP прода отдаёт 49 инструментов, включая 10 KB (17 §1) | Go скрывает KB-инструменты; контракт — golden `testdata/mcp/kb-off/` | knowledge banks вне объёма (D9) | C4, P0.12 |
| H-12 | Harness (если C24 покажет консолидацию при импорте) | eval-банки с `enable_observations` по умолчанию | для eval-банков SciFact/recall-кейсов `enable_observations=false` | без платных и невоспроизводимых вызовов чата в замерах recall | C24, P0.25a |
| H-13 | Harness | системные тесты 47831d5 | копия с тега v1.3.0, путь клиента переписан | эталон = 1.3.0 | P0.18 |
| RP-1 | Reference patches | хэш-сид Python случаен | `PYTHONHASHSEED=0` | порядок `set`/`frozenset` (05 §9 #1–2) | профиль; влияние на прод: нет (только порядок ничьих) |
| RP-2 | Reference patches (если P0.20 покажет) | коммит чанков в порядке завершения | в порядке `global_idx` | 04 §10 #1; Go так делает всегда | под `--reply-order=reverse` без патча красный, с патчем зелёный |
| RP-3 | Reference patches (если покажет) | ничьи графового плеча, SQL временных соседей `LIMIT 20`, `document_unit_ids ORDER BY created_at` и прочие `LIMIT` без разрыва | разрыв по стабильному между прогонами ключу, общему с Go (или политика «множество» для `temporal` веса 0.3) | 04 §10 #5, #14; 05 §9 #1, #3–4; 14 §5 | при двух `PYTHONHASHSEED` / перестановке вставки без патча красный, с патчем зелёный |
| RP-4 | Reference patches (если понадобится) | группы многодокументного retain параллельно (`Semaphore(8)`) | последовательно | 04 §10 #2 | возмущение `--reply-order` на пакете S21 без патча красный, с патчем зелёный |
| FC-1 | Кандидаты на исправление (D12, по умолчанию повторяем) | семантическая самоссылка у каждой world/experience единицы | повторяется; инвариант «одна на единицу» | 17 F4, 04 §8.3 | G0.11 |
| FC-2 | Кандидаты на исправление | находки очереди F1–F12 | повторяются; в фазе 0 только перечислены со ссылкой на 07 §11 | D12 | — |

Если C1, C3, C23 или C17 дадут неожиданный результат, каждая такая находка тоже становится строкой (с
указанием, какая фаза меняет план).

## 7. Риски и запасные пути

| # | Риск | Вероятность / вес | Запасной путь |
|---|---|---|---|
| R1 | Python сам не воспроизводим: коммит чанков в порядке завершения (04 §10 #1, 14 §4.1 #1) и ничьи графового плеча по случайным UUID (05 §9 #1) дают разные дампы и даже промахи replay у Python (recall внутри консолидации и reflect меняет тело запроса). Задержка 150 мс может не помочь на загруженной VM (14 §13.2 п.4) | высокая / блокирует ворота | пилотная запись P0.19a только для измерения, ворота record = replay — на финальной записи P0.19b после патчей; патчи RP-2/RP-3 на копии в venv (D5); если патч RP-2 неустойчив — точные ворота только на одночанковых документах, многочанковые сравниваются множествами (14 §13.1); задержка — параметр, H7 меряет |
| R2 | Прод-фриз не ставится на Linux/aarch64 или macOS (платформенные колёса: onnxruntime 1.32.0, pg0-embedded, uvloop) или противоречит сам себе | средняя | ставить с `--no-deps` всё, что ставится; недостающее — ближайшая версия с записью в H-5; критичные для поведения пакеты (fastapi, starlette, pydantic, pydantic_core, openai, dateparser, regex, toktok-rs, asyncpg, fastmcp, mcp) — только точные версии, иначе задача красная |
| R3 | В облачной песочнице нет сети до PGDG/OpenRouter или libfaketime не работает (seccomp, статические бинарники) | средняя | PG из колеса pg0; запись только на Mac, в облако — закоммиченные записи; запасной путь без libfaketime из 14 §6.2 п.5 (`time-machine` + `harness.now()`), с записью отклонения |
| R4 | Стоимость: gpt-6-luna — модель с рассуждениями (`max_completion_tokens` ≥ 16000), две записи корпуса (пилот + финал), AMB и H9 с живой моделью | средняя | лимит бюджета (Q3); сначала синтетика (грубо ~2–5 млн токенов на одну запись расширенного корпуса — S21+ и S30 добавляют ~40% к прежним ~140 извлечениям, ~60 консолидациям, ~10 reflect; запись дважды); AMB — только после оценки стоимости P0.26 по токенам пилота; H9 — 3 прогона вместо 5, LongMemEval одна категория с `--query-limit 20` |
| R5 | Под замороженными часами не срабатывают таймауты PG; зависший запрос вешает прогон (14 §6.2 п.4) | средняя | таймауты прогона в `hsrun` по монотонным часам; сценарии без ожиданий блокировок |
| R6 | Утечка приватных данных в git (тексты в фикстурах эмбеддингов, дампы, `runs/**` приватных прогонов) | низкая / тяжёлая | `.gitignore` (`/runs/`, `/.venv-ref/`, `baselines/**/private*`), pre-commit `guard-private.sh` (любой файл под `runs/`, хэши предложений приватного корпуса), `emb/*.json` без текста для приватного корпуса (14 §7.8); отчёты только со счётчиками |
| R7 | Метки UUID по запросу ломаются, если модель цитирует id, которых не было в запросе (14 §13.1) | низкая | счётчик `hallucinated_ids`; разбор каждого случая в P0.19a/b |
| R8 | Точность HNSW `idx_mental_models_embedding*` при сессионных GUC сервера (`ef_search=200`/`60`) не гарантирована | низкая | C20 под реальными GUC; при провале индекс удаляется в БД стенда для точных сценариев (H-3) |
| R13 | Колесо PyPI `hindsight-api-slim==1.3.0` не совпадает по sha256 с файлами на familyclaw | низкая | эталон собирается из прод-файлов (rsync site-packages read-only), строка H-5 |
| R14 | Под замороженными часами задача с `next_retry_at` в будущем не созреет никогда | средняя | быстрый отказ `hsrun` с именем операции; `advance_clock_past_retry` в сценариях ретраев; инвариант G0.11 |
| R9 | Прод-версии библиотек меняют то, что заметки сняли с lock: OpenAPI (FastAPI 0.165), MCP (fastmcp 4.2.6), 422, схемы Pydantic 2.14.4 | высокая, что что-то поменяется | всё переснимается на прод-фризе (P0.12, C3, C4, C23); расхождения — вход фазы 1 и «Решения к пересмотру» |
| R10 | System-tests частично падают уже на Python с прод-фризом (их CI ставит lock) | средняя | это базовая линия, а не ворота; Go в фазах 4–5 сравнивается с ней по множеству `passed` |
| R11 | Бимодальность SciFact не объясняется HNSW и остаётся в replay | средняя | 5+2 прогона; «не хуже» формулируется через диапазон (13 §4.1) |
| R12 | AMB `main` уходит вперёд (13 §4.3) | высокая без пина | `--amb-ref <sha>` в каждом прогоне; sha в baselines |

## 8. Вопросы к пользователю

Только то, что меняет работу. До ответа план идёт по умолчаниям, указанным в каждом пункте.

1. **Q1 (D7). Менять ли прод familyclaw на `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de` сейчас?**
   Если да — прод совпадает с тем, что воспроизводит Go, и тень фазы 6 честная. Если нет — записи эталона идут
   с `en,ru,de` (H-2), а тень сравнивает Go с прод-Python, у которого другой разбор дат. Данные для решения даст
   C9 (сколько ответов меняется). По умолчанию: прод не трогаем, эталон — `en,ru,de`.
   **Ответ: да, сделано.** С 2026-12-04 16:31 UTC familyclaw работает с
   `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de` (17 §1); прод совпадает с эталоном, H-2 остаётся в
   `docs/deviations.md` только для истории.
2. **Q2. Давать ли ключи OpenRouter и Gemini облачной песочнице как секреты (и разрешён ли выход на
   `openrouter.ai`)?** Да — P0.19a/b, P0.25a (запись эмбеддингов), P0.26 и P0.24 (без приватного корпуса) становятся
   CLOUD-OK, участие Mac — только приватный корпус. Нет — эти задачи ждут сессии на Mac. По умолчанию: нет.
   **Ответ: нет; записи — на Mac с прод-ключом OpenRouter.** Ключа Gemini нет: судья AMB — Gemini через
   OpenRouter, только публичные данные (пользователь согласен, P0.26).
3. **Q3. Бюджет на запись и оценки.** Нужен потолок в долларах (или токенах) на: две записи корпуса
   (пилот P0.19a и финал P0.19b), H9 (3 или 5 живых прогонов), AMB LoCoMo10 целиком или срез, LongMemEval.
   Долларовая оценка AMB появится в P0.26 (по токенам пилота) до первого платного вызова.
   По умолчанию: две записи корпуса + 3 прогона H9 + LoCoMo10 + одна категория LongMemEval
   (`single-session-user`, `--query-limit 20`); больше — только после ответа; стоп с отчётом, если расход
   превысит оценку вдвое.
   **Ответ: $10 на всю фазу 0; 2026-12-05 поднят до $14 (жёсткий, выше не поднимать).** AMB: LongMemEval —
   объём по умолчанию (20 вопросов), LoCoMo — 6 из 10 бесед (P0.26, H-29); это принятая базовая линия фазы 0.
4. **Q4. Анонимизировать ли приватную копию банка `family`?** Бриф говорит «anonymized copy», а 17 — что
   реальные данные разрешены вне git. Анонимизация (замена имён с сохранением морфологии ru/de) — отдельный
   день работы и меняет поведение разбора сущностей. По умолчанию: без анонимизации, только вне git.
5. **Q5 (D9). Портировать ли `/transfer/import` в Go раньше фазы 3?** Ворота SciFact и 19 recall-кейсов грузят
   данные через импорт, а импорт гоняет факты через retain-конвейер (12, 13 §4.1). Варианты: (а) импорт в Go
   после фазы 2 — тогда ворота SciFact в фазе 3 проверяют и импорт; (б) банк для Go засевает Python на общей
   БД — проверяется только recall. Фаза 0 от ответа не зависит (базовые замеры — на Python), меняется план
   фаз 2–3. По умолчанию: (б) для фазы 3, импорт — вместе с transfer позже.

## 9. Стартовый промпт для автономной сессии

```
Ты выполняешь фазу 0 порта Hindsight 1.3.0 на Go. План: docs/plan/phase-0-harness.md — читай его целиком,
затем заметки, на которые ссылается текущая задача (docs/research/NN-*.md, указанные §).
Правила:
- Только фаза 0. Серверного кода Go не писать: допустимы только cmd/hs*, internal/clock, internal/harness/**,
  tools/**, harness/**, scripts/harness/**, corpus/**, testdata/**, prompts/**, recordings/**, baselines/**.
- reference/ не менять никогда; патчи эталона — только harness/refpatch/*.patch к копии в .venv-ref.
- Бери следующую задачу P0.k, у которой готовы зависимости; задачу с пометкой MAC-ONLY в облаке не начинай.
- Задача закрыта, только когда её «Проверка» прошла; вывод команды приложи к коммиту.
- Промпты — побайтно; все сортировки стабильные; время — только через internal/clock.
- Любое расхождение принимается только после строки в docs/deviations.md; результаты проверок C* —
  в docs/research/18-phase0-checks.md.
- Приватные данные (corpus/private, recordings/private, *.dump) не коммитить; перед коммитом
  scripts/harness/guard-private.sh.
- Эталон — колесо PyPI hindsight-api-slim==1.3.0 и тег v1.3.0, не HEAD сабмодуля (47831d5).
- Равенство дампов — только `hsdump diff`; ворота record = replay — только на финальной записи P0.19b.
- Предположения записывай в описание PR; вопросы Q1–Q5 из §8 не блокируют — иди по умолчаниям.
- Конец фазы: scripts/harness/phase0-gate.sh --twice зелёный; отчёт (ворота G0.1–G0.13, расход токенов,
  отклонения, открытые вопросы) — и стоп.
```

## Приложение A. Решения к пересмотру (Decisions to revisit)

1. **D5: «id tie-breakers on LIMIT queries» недостаточно.** Разрыв ничьих по `id` сам случаен между прогонами,
   потому что id — `gen_random_uuid()`/`uuid4` (14 §5: «an id tiebreak is itself random (UUIDs) across runs»).
   Для ничьих, которые влияют на данные (графовое плечо → RRF → recall внутри консолидации/reflect → тело
   запроса к LLM; 05 §9 #1), нужен ключ, стабильный между прогонами (например, `(score, created_at, text)` или
   хэш текста), одинаковый в патче Python и в Go. Для ничьих, которые влияют только на порядок вывода
   (`ORDER BY created_at, id` в списках), патч не нужен — сравнение групп равных (14 §8.4). Предлагаю
   переформулировать D5: «детерминированные разрывы ничьих по ключу, стабильному между прогонами, и только там,
   где P0.20 показал влияние на данные или запросы».
2. **D5: патч порядка коммита чанков — по измерению, а не заранее.** 14 §13.1 предпочитает задержку в прокси
   (патч вложенного замыкания требует правки исходника эталона), 04 §10 #1 — патч. План: сначала H6/H7 без
   патча, патч RP-2 — только если H6 красный; любой патч доказывается детерминированным возмущением (без
   патча красный, с патчем зелёный; P0.21), а не случайным повтором `--without`.
3. **D6: Postgres из колеса pg0 0.18.1, а не apt PGDG.** Те же бинарники, что в проде (PG 18.7, pgvector
   0.8.7; 03 §4, 17 §2), на Linux и Mac, без доступа к PGDG; PGDG — запасной путь. Запуск по-прежнему прямой,
   без `pg0://` и `pg_ctl` (14 §6.2 п.1).
4. **D3 «Serve upstream openapi.json verbatim» — пересмотреть по итогам C3.** Прод работает на FastAPI 0.165.0
   и pydantic 2.14.4, а закоммиченный `openapi.json` сгенерирован lock-окружением (FastAPI 0.136.3). Если
   C3 покажет разницу, контрактом для фазы 1 должен стать `openapi.json`, который отдаёт эталон с прод-фризом
   (именно его видит Hermes), а не файл из `hindsight-docs`.
5. **D7 и тень фазы 6.** Пока прод не переведён на `en,ru,de` (Q1), тень сравнивает Go с Python в другой
   конфигурации; при этом органического трафика почти нет (17 F6: 3–5 recall в день, в основном пустые; 0
   reflect). Предлагаю, чтобы тень фазы 6 гоняла набор запросов из P0.15/P0.23 против двух копий БД, а не
   только зеркалила трафик; порог — из P0.23, а не фиксированные 95%.
6. **D10: reflect не наблюдается на проде** (17 F6: 0 вызовов за всё время). В фазе 0 он записывается (S20),
   но для порядка «prod-path first» в следующих фазах reflect можно сдвинуть после консолидации и тени
   recall — решение за планировщиками фаз 4–6.
7. **D2: `internal/clock` переносится в фазу 0** (остальные пакеты D2 — фаза 1): формат файла часов — контракт
   стенда, и H1 должен проверить Go-сторону уже сейчас (14 §12 H1). Объём ~150 строк.
8. **Бриф: «Phase 0 — 1 wk»** — по заметкам ≈34.25 агент-дня (≈3.5 календарные недели при 2–3 параллельных
   сессиях); обоснование — §3.1.
9. **Бриф: «reference … pinned at 47831d5 … v1.3.0».** 47831d5 — это `v1.3.0` + 12 коммитов api-slim, прод
   работает на колесе 1.3.0. Сабмодуль оставлен на 47831d5 (на нём номера строк заметок), поведенческий
   эталон — колесо PyPI и тег v1.3.0; поправки к заметкам — раздел «Дельта» в 18 (P0.2).
10. **H-C3: какие байты Go отдаёт на `/openapi.json` (итог C3 к п.4).** C3 показал разницу: прод (FastAPI
    0.165.0) описывает четыре multipart-поля загрузки как `"contentMediaType": "application/octet-stream"`, а
    закоммиченный `hindsight-docs/static/openapi.json` — как `"format": "binary"`; остальное, включая порядок
    ключей, совпадает (18 §C3, `testdata/openapi/served-vs-committed.diff`). Предлагаю контрактом фазы 1 (G1)
    сделать документ, который отдаёт эталон с прод-фризом (его видят клиенты прода), а не файл из
    `hindsight-docs`; D3 переформулировать соответственно. Решение — за планировщиком фазы 1.
11. **H-C17: живые тесты клиента как уровень 2 лестницы фазы 1 — только под MockLLM.** Upstream гоняет
    `hindsight-clients/python/tests/test_main_operations.py` с настоящими LLM и эмбеддером; на `exact-mock`
    проходят 27 из 42 (18 §C17): 10 recall-тестов падают на лексических векторах devstub под порогом 0.3, 2
    теста structured reflect — на `{"mock": true}` MockLLM, 3 теста knowledge banks — без локального эмбеддера
    (`torch`, D9). Предлагаю: 27 — ворота уровня 2; 10 recall — с `SEMANTIC_MIN_SIMILARITY=0` на обоих серверах
    или на записанных эмбеддингах; structured reflect — на записанных фикстурах; knowledge banks — вне объёма.
    Решение — за планировщиком фазы 1.

## Ревью: принятые и отклонённые замечания

Номера R-n — порядок замечаний во входном списке ревью. Каждое сверено с указанными заметками (и, где можно,
с `git -C reference` и `.gitignore`).

| id | Где | Решение | Причина (одна строка) |
|---|---|---|---|
| R-1 (blocker) | P0.2, §1 п.1, H-5 | принято | `git describe` = `…v2.0.0-1-g47831d5c3`, `git log v1.3.0..HEAD -- hindsight-api-slim` = 12 коммитов (в т.ч. промпт 00c9d19e2); эталон — колесо PyPI 1.3.0 с sha256-сверкой против прода (P0.15), дельта-аудит заметок (P0.2 п.2a), system-tests с тега; сабмодуль не перепиниваем, чтобы не сломать цитаты заметок. |
| R-2 (blocker) | P0.19–P0.21, G0.8 | принято | Без патчей R1 даёт промахи у самого Python, а патчи меняют тела запросов; запись разделена на пилот P0.19a (только измерение) и финал P0.19b после P0.21 с воротами record = replay и H6. |
| R-3 | `exact.env` | принято | 07 §3.1/§3.3: резерв `{consolidation: 2}` при `max_slots=1` даёт `shared_pool=0`; добавлен `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`, C8 проверяет `[WORKER_STATS]`, H-3 обновлена. |
| R-4 | P0.8, G0.11 | принято | 07 §4.2–4.3, F8: `next_retry_at = now+Δ` под замороженными часами не созревает; быстрый отказ `hsrun`, шаг `advance_clock_past_retry`, инвариант после тишины, `WORKER_MAX_RETRIES=0`. |
| R-5 | P0.8, P0.14 S15 | принято | 07 §3.2/§3.7: свёртка append зависит от 50-мс опроса; автотишина после мутирующих шагов, S15a без свёртки, S15b с детерминированной свёрткой через `WORKER_ENABLED=false` + рестарт. |
| R-6 | P0.21, G0.9, G0.13 | принято | Политики 14 §8.2–8.4 допускают байтовые различия при равенстве по сравнителю; единственный критерий дампов — `hsdump diff`, sha256 только для побайтно детерминированных артефактов (выбран первый вариант исправления, канонизация групп не нужна). |
| R-7 | P0.1, R6 | принято | `.gitignore` содержит `*.out` и не содержит `/runs/`, `/.venv-ref/`; добавлены исключение для golden'ов, новые игноры, запрет `runs/` и хэш-проверка приватных строк в `guard-private.sh`, самотест `git check-ignore`. |
| R-8 | P0.4/P0.5, P0.8, C5 | принято | 10 §1032–1074 и 05 §12: пробы `"Say 'ok'"` и `input:["test"]` на каждом старте; псевдошаг `startup` с отдельной фикстурой и сбросом счётчика, тест, `restart_server` в смоук-сценарии. |
| R-9 | `exact.env`, P0.5 | принято | 08 §3.3, §11.3; 14 §4.3, §7.5: ретраи чата возвращены к прод-умолчанию (403 и так падает сразу), таймауты LLM/wall подняты (H-3), обрыв клиентом в `record` валит запись; эмбеддинги и воркер остаются с 0 ретраев. |
| R-10 | P0.14, §1 | принято частично | Все строки 04 §13 п.3 и прод-путь D10 (S30 с инъекцией ошибки и `retry_operation`) и приёмник вебхуков добавлены в фазу 0; сценарии MM/страниц/директив/удалений/курирования/конфига/списков записывают фазы 4–5 (≈0.5 MAC-ONLY дня на фазу, §1 п.9, §3.1). |
| R-11 | P0.14 | принято | 01 и дайджест: SDK шлёт явные `null` в `include`; тела Hermes-пути снимаются с `hindsight-client` 1.3.0 через `hsrun capture`, `lint-corpus` сверяет байты. |
| R-12 | P0.21, G0.10 | принято | 14 §7.7, §13.2 п.4: задержка делает порядок вероятным, а не гарантированным; доказательство патчей — детерминированное возмущение (`--reply-order`, разные `PYTHONHASHSEED`, перестановка вставки). |
| R-13 | P0.23 | принято | 05 §3.4, 14 §5: per-bank HNSW создаются при создании банка; исходная БД строится с `VECTOR_INDEX_MIN_ROWS=0`, инвариант «3 индекса на банк» до замера, сессионные GUC сервера. |
| R-14 | P0.3, C20, H-3 | принято | 05 §3, 03 §5: сервер ставит `ef_search=200`/`60` на каждом соединении; `ALTER DATABASE … ef_search=1000` убран, C20 под реальными GUC, при провале — удаление индекса как отклонение. |
| R-15 | P0.9, P0.6, C23 | принято | Триггер и `_status_log` перенесены в схему `harness`, исключённую из `hsdump` и `pg_dump`-сравнения; тест полноты фильтрует `schemaname`. |
| R-16 | P0.20, RP-3 | принято | 04 §10 #5, #14 и §14: ничьи SQL временных соседей и пути возобновления добавлены в ожидаемые кандидаты и в RP-3 (стабильный ключ, общий с Go, или политика «множество»). |
| R-17 | `exact-mock.env`, devstub | принято | 13 §1.3: токенизатор `[a-z0-9]` сводит кириллицу/умлауты на одну ось; devstub с Unicode-токенизатором и хэш-измерениями, отдельный от стаба system-tests, с тестом S10≠S11. |
| R-18 | P0.25, §8 | принято | 17 §3.3 (авто-консолидация включена), 12 (импорт через retain-конвейер): проверка C24, `--chat=deny`, при необходимости `enable_observations=false` для eval-банков (H-12), P0.25 разделена на MAC-ONLY запись и CLOUD-OK замеры, Q5 про импорт. |
| R-19 | P0.18 | принято | `[tool.uv.sources]` в `pyproject.toml` указывает на `../hindsight-clients/python`, а `git log v1.3.0..HEAD -- hindsight-system-tests` содержит #6926; копия с тега, путь переписан, число элементов пересчитывается. |
| R-20 | §3.1, таблица зависимостей | принято | Сумма заголовков была 29.0, путь не следовал таблице; путь и MAC-ONLY пересчитаны по новой таблице (16.5 и 5.5 агент-дня), P0.12 зависит от P0.3. |
| R-21 | P0.1 `.golangci.yml` | принято | Стенду нужны реальные часы (журнал прокси, R5); `forbidigo` ограничен серверными пакетами, добавлен самотест линтера. |
| R-22 | P0.9, §1 | принято | Бриф (уровень 6) требует межсхемный инвариант и ночной read-only прогон; добавлены инвариант и launchd-задание в P0.15 (не откладываем — это скрипт и plist). |
| R-23 | §4 `prod.env`, P0.15 | принято | `prod.env` расписан по переменным (держит H-1, H-2, RP-1, `TZ=UTC`), вариант `prod-py.env` при Q1 = «нет», проверка часового пояса прода в P0.15. |
| R-24 | P0.12, C4 | принято | 17 §1: прод отдаёт KB-инструменты; golden'ы в двух вариантах, строка H-11 до того, как `kb-off` станет контрактом Go. |

Итог: 24 принято (одно — частично, R-10), 0 отклонено. Новая оценка фазы: ≈34.25 агент-дня последовательно,
критический путь ≈16.5, MAC-ONLY ≈5.5; ≈6.05k строк Go + ≈3.1k строк тестов Go + ~2.7k строк Python/SQL/sh.
