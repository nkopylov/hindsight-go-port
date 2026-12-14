# Фаза 4 — Очередь, планировщик, consolidation, вебхуки (Hindsight 1.3.0 → Go)

Статус: план планировщика, 2026-12-03. Ссылки вида `07 §4.3` означают `docs/research/07-queue-worker.md`,
раздел 4.3; `17 F9` — факт F9 из `docs/research/17-prod-facts.md`; `F1…F12` без номера заметки — находки
очереди из 07 §11.

## 1. Цель и граница фазы

Цель: фоновая часть Go-сервера (поллер, планировщик, задачи `consolidation`/`graph_maintenance`/
`webhook_delivery`) ведёт себя как Python 1.3.0: те же SQL захвата и терминальных записей, те же правила
retry/defer/fail, тот же результат консолидации (наблюдения, `proof_count`, история) под replay, те же доставки
вебхуков. Корректность очереди доказывается не только дифференциально, но и моделью TLA+, написанной **с
Python**, и стресс-тестом смешанного парка Go+Python на одной БД (бриф, уровни 6–7; 07 §13, §15).

Прод-путь (D10): Hermes 1.2.4 после каждого retain получает задачу `consolidation` (17 F5, 06 §9). Hermes шлёт
`observation_scopes: "shared"` (одна группа, 06 §2.2), но в прод-БД scope задан только у 5 из 43 world- и 2 из 2
experience-единиц; остальные факты (сид и импорт, теги `builtin-memory:*`, `seed:*`) консолидировались в режиме
combined — группа на набор тегов, параллелизм 4 (17 §1, §3.2; 59 из 74 наблюдений с тегами). Значит, в проде
достижимы обе формы: одна группа `shared` и несколько групп тегов параллельно, включая перекрывающиеся наборы
(гонка 06 §5.2 п.1). Python пишет `observation_history` при каждом update (06 §4.2), а планировщик раз в час чистит `llm_requests` (LLM_TRACE
включён с хранением 1 день, 17 §1) и каждые 300 s сверяет банки без консолидации (07 §8). Вебхуков в проде нет
(`webhooks` = 0 строк, 17 §3.1), mental models нет (0 строк), поэтому cron-обновление и доставка вебхуков —
не прод-путь. Отсюда две ступени ворот (§5): **G4-prod** открывает тень фазы 6, **G4-full** закрывает фазу.

### 1.1 Входит

| Блок | Что именно | Заметки |
|---|---|---|
| Очередь: захват | дополнение кода фазы 2: резервные пулы (по умолчанию `consolidation: 2`, env `WORKER_<TYPE>_RESERVED_SLOTS` и устаревший `_MAX_SLOTS`), уровни приоритета консолидации по шаблонам банков, учёт слотов `_get_available_slots`, два прохода на схему, курсор банков; SQL **строка в строку** с `ops_postgresql.py` | 07 §3.1–3.5; 03 §2.1 (`schemas_with_pending_work` — только fallback) |
| Предикаты сериализации | `key_serialization_sql`, `bank_serialization_sql` (одно- и многотипная формы) — уже из фазы 2; в фазе 4 — проверка на всех путях захвата, включая резервные и уровни приоритета | 07 §3.5; 06 §5.1 |
| Классификация исходов | движок (`_dispatch_task`: rate-limit → defer, embeddings unavailable → defer 60 s, non-retryable → failed, consolidation → backoff `min(5·2^n,1800)` без лимита или supersede, прочее → retry +60 s до `worker_max_retries`) и поллер (`_execute_task_inner`: store backpressure ≤180, append conflict и 429 без лимита с jitter, wall timeout, generic fail) | 07 §4.2–4.3; 10 §2.2, §5.4 |
| Терминальные записи | `_schedule_retry`, `_defer_operation` со счётчиками в `result_metadata`, `_write_terminal` (ретраи до 300 s, затем self-SIGTERM), fan-out на склеенных участников | 07 §4.4 |
| Wall-clock потолки | absolute (retain 3600 s), idle (consolidation 7200 s, сброс на `set_stage`), absolute без ожидания LLM-пермита (refresh 300 s), `on_task_wall_timeout` | 07 §4.1; 10 §5.5 |
| Восстановление | `recover_own_tasks(claimed_before)` параллельно захвату, batch recovery, `_reconcile_orphaned_parents` (F11 — как в Python), `release_own_tasks` при остановке, drain 20 s, SIGTERM-хук, `max_retries=3` в API-режиме (F8); нет reclaim чужих захватов (F5) | 07 §5 |
| Cancel/retry | кооперативная отмена: pre-check статуса, `_check_op_alive` в контрольных точках consolidation (и retain — проверить, что фаза 2 их поставила), guard `<> 'cancelled'` во всех записях, `retry_operation` (включая родителей); HTTP-маршруты уже из P1.23 | 07 §7; 12 §6.5 |
| Планировщик | `MaintenanceLoop`: jitter, тик 60 s, `_is_due` с монотонным `last_run`, задачи retention (audit_log, llm_requests), consolidation reconcile, cron-обновление MM (вычисление «due» и постановка; staleness-проверка — интерфейс фазы 5), op cleanup (по умолчанию выключен), attachment sweep — no-op | 07 §8, §8.1; 03 §2.1 |
| croniter | `get_prev` и `is_valid`, совместимые с croniter **7.0.0** (версия прода, 17 Appendix A; `uv.lock` пинит 6.2.2) на согласованном подмножестве | 07 §8.1, §15 п.2; 10 §14 п.5 |
| `graph_maintenance` | задача построена в P2.32; в фазе 4 — dedupe с `processing` и `dedupe_excludes_operation_id`, hand-off при бюджете 240 s, взаимодействие с отменой и восстановлением, и место в TLA+ (bank-serialized тип) | 16 §6; 07 §2.1 |
| Консолидация | `_handle_consolidation` → `run_consolidation_job`: честная выборка, группы и пакеты по 8, бисекция, re-ask `no_durable_knowledge`, блокировки scope, `_process_memory_batch` (recall по факту, triage выключен — decision model `none`, 17 F2), LLM-вызов с одним re-ask, `to_actions`, семантический dedup 0.97, одна транзакция записи под `lock_consolidation_write_set`, `assert_job_bank_alive`, сброс устаревшего ответа, `proof_count`, штампы `consolidated_at` по часам Python, прогресс, повторная постановка по лимиту раунда, `pending_refresh_tags`, события документа, завершение с outbox `consolidation.completed` в той же транзакции, инвалидация `bank_stats_cache` после консолидации | 06 §2–§3, §4.1–4.3; 10 §5.3, §6; 16 §2 (`bank_life`, `bank_stats_cache`), §5 (`document_history`) |
| Наблюдения и история | `insert_observation`, `rewrite_observation`, folds, удаление с историей, `observation_history` insert + trim до 50 (глобальный флаг, а не банковский — как в Python, 06 §4.2) | 06 §4 |
| Маршруты наблюдений | `POST /consolidate`, `POST /consolidation/recover`, `DELETE /observations`, `GET /observations/scopes`, `POST /consolidation-strategies/preview`, `DELETE /memories/{id}/observations`; `GET /observations/tree` — последняя задача, не прод-путь | 01 §2 (табл. «Observations & consolidation», 75), §4.7; 11 §2.4; 06 §4.4 |
| Вебхуки | матчинг событий (env + таблица; все 4 типа, включая `memory_defense.triggered`), вставка outbox с часами Python, доставка: заголовки в порядке Python, подписи v1/v2, тело — байты Pydantic `model_dump_json`, расписание `[5,300,1800,7200,18000]` (6 попыток), замена `result_metadata` (F12), F1 (заблокированный URL ретраится) — как в Python; `url_guard` (SSRF) по таблицам `ipaddress` Python 3.12.3; 5 маршрутов CRUD + deliveries | 07 §2.3, §9; 10 §7; 01 §4.7 |
| TLA+ | `QueueTLA` (захват, retry/defer, cancel, crash/restart/recover, shutdown, общий id, cron), `ConsolidationTLA` (два консолидатора, снимок → запись, write-set lock, delete-vs-consolidation); прогоны TLC с таблицей ожидаемых результатов; детерминированные Python-репро для каждого контрпримера | 07 §13; 06 §5; 11 §5 (HIGH RISK каскад удаления) |
| Стресс | смешанный парк: 3 Go + 1 Python воркера, ~1 000 задач, `kill -9`, инварианты I1–I9 каждые 100 ms, журнал переходов статусов | 07 §12, §15 п.6 |

### 1.2 Не входит

- Исполнение `refresh_mental_model`, `mental_model.refreshed` и цепочка «консолидация → обновление MM»
  (`_trigger_mental_model_refreshes`, 06 §2 п.9) — фаза 5 (12 §2). В фазе 4 диспетчер знает тип
  `refresh_mental_model` (иначе Python-ветка «неизвестный тип → DELETE строки», 10 §5.2, уничтожила бы строки) и
  вызывает интерфейс, который до фазы 5 падает с фиксированной ошибкой; system-tests 30–33, 64b — фаза 5.
- Decision model и triage (провайдер `none` в проде, 17 F2; D9): только ветка «модели нет», заглушка 60 строк
  (06 §10). System-test `22_consolidation_triage` — в skip-списке (13 §1.4).
- Задачи `file_convert_retain`, `knowledge_ingest`, transfer (`import_*`/`export_*`/`clone_bank`) — D9 и «позже»;
  attachment sweep планировщика — no-op с записью в deviations.
- `vector_index_maintenance` как работа: в проде и в exact-профиле ранний выход `no_work` (17 §3.6 — таких
  строк нет; фаза 2, предусловие 5). В фазе 4 — только `_submit_vector_index_maintenance_quietly` после
  консолидации с тем же ранним выходом.
- Отдельный бинарь `hindsight-worker` как продукт: только подкоманда `worker` того же бинаря (нужна
  system-tests с `_WORKER_CMD` и стресс-тесту), 07 §17.
- Admin CLI (`decommission-worker(s)`), кроме SQL-функции для стресс-теста (07 §5) — «позже».
- `loop_watchdog`, `daemon`, `operation_runs` (sink не пишется ни в одну сохраняемую таблицу — решение в §6) — 07 §10.
- Метрики `/metrics` для очереди: не сравниваются (никто не скрейпит, 17 F7).

### 1.3 Что уже сделано раньше (фаза 4 расширяет, а не переписывает)

| Что | Где | Состояние на входе фазы 4 |
|---|---|---|
| `internal/queue` + `internal/worker` (подмножество) | P2.31 | submit с bank-lock dedupe, общий пул, резервный пул консолидации без уровней, предикаты, fold, терминальные UPDATE успеха/провала, родитель; список недоделанного — `internal/worker/doc.go` |
| `internal/operations` | P1.23, P2.29 | lifecycle SQL, агрегация родителя, outcome/progress metadata, cancel/retry/list/get маршруты |
| outbox `retain.completed` | P2.29 | `fire_event_with_conn` для retain; доставка — фаза 4 |
| `internal/graphmaint` | P2.32 | relink + prune, hand-off |
| `internal/documents/history` | P1 + P2.29 | `DocumentEvent`, `append_operation_events` |
| `internal/observations/history` (чтение) | P1.27 | `get_observation_history` (11 §2.7) |
| recall с опциями консолидации (`interleave`, `_query_embedding`, `include_source_facts`) и `recall_unified` для dedup-пробы | фаза 3 | `recall.Recall(ctx, Request, Options)` |
| SQL-инварианты и `_status_log`-триггер | P0.9 | I1–I9, наблюдения, допустимые переходы |

Расхождение между планами: фаза 2 (§1.2) относит «cancel/retry API» к фазе 4, фаза 1 (P1.23) — к себе. Здесь
принято: маршруты и SQL — фаза 1, семантика при работающем воркере (pre-check, контрольные точки, ретрай
родителя с детьми) — фаза 4 (задача P4.9).

## 2. Предусловия

Из фазы 0 (D2, D6):
1. `hsreplay`, `hsdump`, `hsrun`, оракул `pyoracle`, SQL-инварианты и `_status_log` (P0.9) зелёные; референсный
   venv из прод-фриза (17 F1: Python 3.12.3, pydantic 2.14.4, **croniter 7.0.0**). Если `pyoracle` не умеет
   вызывать функции `consolidator.py`, `url_guard.py`, `croniter` — это добавляется в P4.1 (не блокер).
2. Проверено в фазе 0 (14 §13.1, строка «1e9»): конфиг Python принимает `*_INTERVAL_SECONDS=1000000000`. Если нет —
   exact-профиль отключает задачи планировщика их флагами (14 §9), и P4.1 правит профиль.
3. Базовая линия system-tests на Python (`systest.json`, P0.18) и допуски прод-режима (P0.24).
4. Промпты консолидации и dedup извлечены (`prompts/consolidation/*.txt`, 09 §2.2) и golden-рендеры консолидации
   есть в матрице P0.11; Pydantic-схемы `_build_fact_response_model` (динамические enum) и `_DedupDecision`
   сняты в прод-venv (P0.12).

Из фаз 1–3:
5. Фаза 1 закрыта (G1.*): схема с маршрутами `async_operations`, discovery-функции установлены дословно
   (03 §2.1), операции list/get/cancel/retry/delete, чтение истории наблюдения и документа.
6. Фаза 2, минимум **G2-prod**: воркер P2.31, `graph_maintenance` P2.32, `internal/operations`, outbox
   `retain.completed`, MockLLM (точный порт, 08 §7), провайдер OpenRouter и эмбеддинги, `internal/llm/jsonschema`
   (динамические варианты схем), `bank_life` (`bind_job_bank`/`assert_job_bank_alive`, 16 §2).
7. Фаза 3, минимум внутренний API recall: `interleave`-слияние, опции консолидации, `recall_unified` с только
   семантическим плечом для dedup-пробы (06 §3 п.3, §3.2). Без этого трек C (консолидация) не стартует; треки
   Q, S, W, M (§4) от фазы 3 не зависят и могут идти параллельно ей — но только на базовом профиле
   `exact-queue.env` с выключенной автоконсолидацией. Их набор «+consolidation» (§4, преамбула) зависит от P4.23.
8. Окружение system-tests (13 §1.2) ставит `RERANKER_PROVIDER=siliconflow` с включённым реранком и
   `CONSOLIDATION_DECISION_MODEL_PROVIDER=typesafe`; фаза 3 откладывает Cohere-совместимый реранкер до фазы 5 (её
   Q5). До G4.7 нужно одно из двух: (а) реранкер и приём typesafe-конфига перенесены в фазу 3/4 (+≈1 агент-день,
   решение пользователя, §8 В7); (б) **по умолчанию** — G4.7 идёт на изменённом окружении system-tests
   (`RERANKER_PROVIDER=rrf`, typesafe-переменные принимаются и игнорируются) и для Python, и для Go, с
   перезаписанной базовой линией Python `systest-phase4.json` и строкой DV4-15.

Внешние ресурсы:
- Java 17+ и `tla2tools.jar` (TLC) с зафиксированным sha256 в `tools/tla/VERSION` — ставится в песочнице
  (CLOUD-OK, если есть доступ к Maven Central/GitHub releases; иначе jar кладётся в `tools/tla/` вручную).
- Ключ OpenRouter для перезаписи фикстур с включённой консолидацией (на Mac или секретом, D11).
- Копия банка `family` для MAC-ONLY задач (`corpus/private/`, не в git).

## 3. Пакеты Go и оценка строк

Production Go без тестов; общие пакеты фаз 0–1 (`pyfmt`, `pyjson`, `pyre` — фаза 1; `clock` — фаза 0) и уже построенное в фазах 1–2
(§1.3) не учтены. Доля фазы 2 в очереди: P2.31 взяла ≈1 200 из ≈2 700 строк `internal/queue`+`internal/worker`
(фаза 2, §3, строка «queue + worker»).

| Пакет | Ответственность в фазе 4 | Python-источники | Go LOC | Основание |
|---|---|---|---|---|
| `internal/queue` (остаток) | резервный захват не-консолидаций, уровни приоритета консолидации, парсер резервов, prune терминальных, SQL decommission (для стресса) | ops_postgresql.py:1600–2097, ops.py, config.py:1174–1222 | 500 | 07 §14 (1 400) − доля P2.31 |
| `internal/worker` (остаток) | `outcome.go` (типизированные ошибки, jitter через инъекцию RNG), `terminal.go` (300 s дедлайн), wall-потолки (idle-таймер, исключение ожидания пермита), `recovery.go`, `stage.go`, stats-лог | poller.py, backpressure.py, exceptions.py, stage.py | 1 000 | 07 §14 (1 300) − доля P2.31 |
| `internal/tasks` (остаток) | матрица `_dispatch_task` 10 §5.4, `_is_non_retryable_task_error` (pgx `PgError.Code` класс 23 кроме 23503), supersede консолидации, `on_task_wall_timeout`, тип `refresh_mental_model` как интерфейс | ME:5201–5550 | 550 | 10 §12 (800) − retain/graph-диспетчер фазы 2 |
| `internal/maintenance` | цикл, retention, reconcile, cron-задача, op cleanup, `cron.go` (croniter-подмножество) | maintenance.py, croniter | 650 | 07 §14 |
| `internal/webhooks` (остаток) | матчинг событий (env + таблица), доставка, подписи v1/v2, расписание, `urlguard.go` (ipaddress-таблицы 3.12, inet_aton-формы, guarded dialer) | webhooks/manager.py, url_guard.py, models.py, ME:5718–5837 | 500 | 07 §14 (650) − outbox P2.29 (150) |
| `internal/consolidation` | job, честная выборка, группы/пакеты, бисекция, re-ask, scope-блокировки, `_process_memory_batch`, LLM-вызов, `to_actions`, `_with_earlier_states`, dedup, применение действий, статистика, pending refresh tags | consolidator.py (2 567 строк кода), consolidation/prompts.py (сборка) | 3 600 | 06 §10 |
| `internal/consolidation/triage` | ветка «нет decision model» | triage.py | 60 | 06 §10 |
| `internal/store/pg` (наблюдения) | find/count unconsolidated, write-set lock, stale check, insert/rewrite/fold/delete, история insert+trim, штампы | memories/pg/consolidation.py, pg/reads.py, pg/writes.py (части) | 600 | 06 §10 |
| `internal/observations` (запись) | clear, clear-for-memory, retry-failed, scopes, strategy preview, submit consolidation | ME:12879–13138, 24600–24668 | 400 | 11 §3 |
| `internal/httpapi/handlers` (доля) | 5 маршрутов вебхуков + 6 маршрутов наблюдений/консолидации | http.py:9145–9748 | 500 | 01 §7 (4 500 на 102 хендлера ≈ 44 на хендлер; эти с валидацией толще) |
| `internal/observationtree` | `GET /observations/tree` (только G4-full) | observation_tree.py (444 строки кода) | 650 | 06 §4.4, §10 |
| `internal/vectorindex` (submit) | `_submit_vector_index_maintenance_quietly` с ранним выходом `no_work` | ME:24763–24900 | 100 | 10 §5.6; фаза 2, предусловие 5 |
| `cmd/hindsight-api` (подкоманда `worker`) | worker-only процесс: `/health`, `/health/ready`, `/health/live`, двухступенчатый SIGTERM | worker/main.py | 200 | 07 §10, §14 |
| `internal/worker/pyerrors` | таблица форматов сообщений Python-исключений (P4.4, DV4-2) | openai SDK, pydantic, asyncpg | 100 | ревью РВ-13 |
| **Итого production** | | | **≈ 9 400** (≈ 8 750 без дерева наблюдений) | |
| Тесты Go | перенос upstream-тестов, golden SQL, фазз-драйверы, интеграционные с PG | | ≈ 5 800 | 07 §14 (3 000–3 500, минус доля фазы 2 ≈1 000) + консолидация ≈ 2 500 (по объёму `test_consolidation*.py`, 66+37+34+27+… тестов) + вебхуки/планировщик ≈ 500 + in-process драйвер консолидации и тест TTL кэша ≈ 300 |
| TLA+ | `QueueTLA.tla`, `ConsolidationTLA.tla`, `.cfg`-файлы | | ≈ 800 | 07 §13 (≈400) + 06 §5.3 + счётчики ограниченных сбоев |
| Инструменты стенда | правила сбоев и барьеры в `hsreplay`, шаг `wait_until_parked`, приёмник `hswebhook`, `hsstress`, Python-репро и драйвер консолидации | | ≈ 2 000 | оценка по задачам P4.2, P4.20, P4.27, P4.31 |

### 3.1 Переоценка трудозатрат

Исходный документ: фаза 4 = **1 неделя**. По заметкам это занижено примерно вчетверо:

- одна консолидация — ≈4 260 строк production Go (06 §10: 3 600 + 60 + 600) и самый большой Python-модуль после
  `memory_engine.py` (`consolidator.py` 4 353 строки, 06 §0); на неё в upstream 59 файлов и 475 тестов
  (13 §7, таблица «By subsystem»);
- очередь, планировщик и вебхуки — ≈4 700 строк (07 §14), из которых фаза 2 сделала только ≈1 350;
- TLA+ и стресс смешанного парка в исходной оценке не имели объёма вовсе (07 §13 ≈400 строк спецификации, §15 п.6),
  а таблица ожидаемых результатов требует ещё и Python-репро каждого контрпримера (D12, 07 §13 «Phase-4 gate»).

Сумма задач раздела 4 после ревью: **≈ 59 агент-дней последовательно** (37 задач по 0.5–3 дня). Критический путь
P4.2 → P4.1 → P4.17 → P4.18 → P4.20 → P4.21 → P4.22a → P4.23 → P4.29 → P4.32 → P4.34 ≈ **19 агент-дней**.
При трёх параллельных сессиях — **≈ 20–21 рабочий день, 4–4.5 календарные недели**. Треки Q, S, W, M не зависят
от C и от фазы 3 только на базовом профиле (автоконсолидация выключена); их набор «+consolidation» (Q/M/W со
включённой консолидацией: M02, `consolidation.completed`, backoff/supersede консолидации) ждёт P4.23 и
отлаживается в P4.29. К моменту готовности recall остаётся трек C от P4.20, набор «+consolidation» и гейты:
≈ 12 агент-дней на критическом пути (≈ 2.5 недели).

Подворота **G4-prod** (§5) требуют ≈ 46 агент-дней (без вебхуков, cron, дерева наблюдений, модели консолидации,
стресса и полного списка system-tests; с репро P4.27 для Q-конфигураций).

## 4. Задачи

Формат: **id — название** [зависимости] [CLOUD-OK/MAC-ONLY, агент-дни]. Профили стенда (все наследуют
`exact.env` фазы 0, где уже стоят `WORKER_MAX_SLOTS=1` и `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`; в профилях
фазы 4 обе переменные повторены явно, чтобы правка `exact.env` их не потеряла — при резерве 2 и одном слоте
Python не стартует (config.py:5039–5046), а при резерве 1 общий пул равен 0 и retain не берётся, poller.py:597):
- `exact-queue.env` (базовый) = `exact.env` + `WORKER_MAX_SLOTS=1`, `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`,
  `WEBHOOK_ALLOWED_HOSTS=127.0.0.1` (иначе `url_guard` блокирует loopback-`hswebhook`, 13 §1.2, 14 §7.1),
  `WORKER_MAX_RETRIES=3`, `WORKER_TASK_RETRY_BACKOFF_SECONDS=60`, `CONSOLIDATION_LLM_PARALLELISM=1`,
  **`ENABLE_AUTO_CONSOLIDATION=false`** (как в фазе 2: Go до P4.23 не ставит и не исполняет консолидацию).
  Q/M/W-сценарии базового набора идут на нём; LLM — провайдер `openrouter` через `hsreplay` с апстримом
  `harness/devstub` (скриптовые ответы по файлам сценария, как P2.34b), чтобы сбои P4.2 были инъецируемы;
  встроенный MockLLM (`--mode mock`) прокси не вызывает и для Q-сценариев не годится.
- `exact-queue-consol.env` = `exact-queue.env` с `ENABLE_AUTO_CONSOLIDATION=true` — набор «+consolidation»
  (C01–C15 и Q/M/W-сценарии, которым нужна консолидация: backoff/supersede консолидации, wall-timeout
  консолидации, M02 reconcile, W с `consolidation.completed`); зависит от P4.23, записи — P4.3.
- `exact-queue-pools.env` = `exact-queue.env` + `WORKER_MAX_SLOTS=3`, резерв консолидации 2, карта уровней
  приоритета — только для резервных пулов и уровней (P4.7); сравнение порядка захвата — как множество.

Часы двигает сценарий шагами фазы 0 (`advance_clock`, `advance_clock_past_retry`; 14 §6.2), иначе
`next_retry_at` под замороженным временем не наступает. Тишина фазы 0 (нет `pending/processing`, 14 §7.7) для
сценариев с ретраями, defer, backoff консолидации, supersede и F11 недостижима, поэтому фаза 4 добавляет шаг
`wait_until_parked` (P4.2): нет запроса в прокси в полёте, нет `processing`, и нет `pending`, которую можно
забрать (`next_retry_at IS NULL OR ≤` замороженного «сейчас» и предикаты сериализации выполнены); «припаркованные»
строки с будущим `next_retry_at` допустимы и перечисляются в отчёте шага. Сдвиг часов разрешён после
`wait_until_parked`. Шаг `wait_sql: <запрос одного boolean>` (P4.3) опрашивает базу стенда по стенному времени,
пока запрос не вернёт true (`pg_sleep` под замороженными часами не возвращается); C14 ждёт им сброс трассы
`llm_requests` (таймер 0.5 с) перед удалением банка. Python-сторона всех сравнений — прод-venv (17 F1),
`PYTHONHASHSEED=0` (RP-1 фазы 0).

### Трек 0 — вход, данные, стенд

**P4.0 — Вход в фазу и golden SQL** [фазы 1–2] [CLOUD-OK, 1]
- Вход: `internal/worker/doc.go` (список недоделанного P2.31); 07 §3.5, §4.4, §5, §8; 06 §3 п.11, §3.2, §4.1–4.2.
- Выход: `tools/goldens/render_sql_phase4.py` рендерит в `testdata/sql/phase4/*.sql` все SQL фазы с
  реальными аргументами-плейсхолдерами: захват резервных пулов и уровней приоритета (с картой и без), prune,
  recovery/release/batch recovery/reconcile, `_schedule_retry`, `_defer_operation`, retention-чанк, вызовы
  discovery-функций, вставка outbox вебхука, замена metadata доставки, SQL консолидации (`find_unconsolidated`,
  `count_unconsolidated`, `lock_consolidation_write_set`, `_sources_changed_since_read`, `lock_live_memory_ids`,
  `insert_observation`, `rewrite_observation`, обе fold-функции, delete-действие, история insert/trim,
  `mark_consolidated` в обоих режимах, `_persist_pending_refresh_tags`, `count_observations_with_tags`).
  Таблица `docs/port/phase4-entry.md`: что из P2.31 сделано, что нет, расхождения с этим планом.
- Проверка: `python -I tools/goldens/render_sql_phase4.py --check` — повторный рендер побайтно равен
  закоммиченному; число файлов = числу функций в манифесте рендера (≥ 45).

**P4.1 — Сценарии фазы 4 и регистрация в оракуле** [P4.0, P4.2] [CLOUD-OK, 2]
- Вход: 07 §15 п.2, п.5; 06 §11 п.1–2; 10 §15 п.3; 13 §7 (детерминированные `consolidation_answers.py`,
  `consolidation_actions.py`); 17 §3.2 (форма прод-данных).
- Выход:
  - профили `harness/profiles/exact-queue{,-consol,-pools}.env` (преамбула §4);
  - `corpus/phase4/queue/Q01…Q13.yaml` (Q13 — резервные пулы и уровни приоритета на
    `exact-queue-pools`): retain с ретраем по 500, defer по 429 с reset,
    embeddings unavailable, non-retryable (401, IntegrityConstraint), FK-violation (ретраится), append conflict
    (append удерживается барьером P4.2 на LLM-запросе, синхронный retain в тот же документ, `release`),
    отмена pending/processing/после pre-check, `retry_operation` failed/cancelled/отложенной/родителя,
    рестарт с тем же `worker_id` (recovery +1 и провал на 3), wall-timeout. Store backpressure end-to-end не
    сценарий: на pgvector настоящий источник маркеров — только защита re-embed, а её движок классифицирует как
    смену модели раньше проверки backpressure (memory_engine.py:5376–5392); покрытие — фазз классификатора и
    Go unit-тест (DV4-16). Консолидация с бесконечным backoff и supersede — в наборе «+consolidation»;
  - `corpus/phase4/consolidation/C01…C15.yaml`: Hermes-форма (`shared`, append), без scopes
    (combined), `per_tag`, `all_combinations`, явные scopes с glob, стратегии, лимит раунда 100 (≥120 фактов),
    `momentary`, противоречие (earlier-state note), dedup-близнецы, бисекция по невалидному ответу,
    `no_durable_knowledge` с повторным вопросом, удаление источника во время консолидации (stale discard) и
    удаление банка во время задачи (`BankDeletedError`) — оба через барьер P4.2 на LLM-запросе консолидации;
    **C15 «seed-форма»**: факты без `observation_scopes` с перекрывающимися наборами тегов `builtin-memory:*`,
    `seed:*`, `session:*` ({a}, {a,b}, …) в режиме combined (форма прод-БД, 17 §3.2);
  - `corpus/phase4/plus-consolidation/` — Q/M/W-сценарии набора «+consolidation» (Q-консолидация с
    backoff и supersede, Q08c, Q10c, M02, W с `consolidation.completed`), профиль `exact-queue-consol`;
  - `corpus/phase4/webhooks/W01…W06.yaml` (включая `memory_defense.triggered` и `retain.completed`;
    `consolidation.completed` — в наборе «+consolidation»), `maintenance/M01…M05.yaml` (retention, reconcile —
    «+consolidation», cron по засеянным SQL-строкам `mental_models`, op cleanup);
  - регистрация чистых функций в `pyoracle`: всё из списка G4.2.
- Проверка: `hsrun validate --scenarios corpus/phase4` — схема YAML валидна; стартовая проба: Python и
  Go стартуют на каждом из трёх профилей, Python берёт и завершает один retain (`/health` + статус операции);
  `hsrun repeat --runs 2 --profile exact-queue --server python --mode record --upstream devstub` по базовому
  набору Q/M/W → `identical: true`, записи — в `recordings/phase4/qmw/` (без ключей). Нестабильный на
  Python сценарий чинится патчем D5 или строкой в deviations до P4.28.

**P4.2 — Инъекция сбоев и барьеры в `hsreplay`, шаг `wait_until_parked`, приёмник `hswebhook`** [—] [CLOUD-OK, 1.5]
- Вход: 14 §7.5–7.7; 07 §4.3 (маркеры backpressure, 429), §9 (заголовки, редиректы); 13 §1.3 (`POST /webhook`
  стаба system-tests); 06 §3 п.11 (stale discard, `assert_job_bank_alive`); orchestrator.py:2114, 3042 (append
  conflict).
- Выход: правила `faults.yaml` в сценарии: совпадение по шагу и `scope` LLM/эмбеддингов, ответ
  `{status, headers, body, times}` (429 с `x-ratelimit-reset`, 500, 401, 403, тело с невалидным JSON,
  обрезанный ответ для `OutputTooLongError`); детерминированно, без случайности и без `delay` по реальному
  времени. **Барьер** `hold: <name>`: подходящий запрос удерживается, пока шаг сценария не выполнит
  `release <name>`; шаг `wait_held <name>` ждёт, что запрос дошёл до барьера (для чередований «удаление во
  время консолидации», «удаление банка во время задачи», append conflict). Шаг `wait_until_parked` в
  `internal/harness/scenario` (определение — преамбула §4). `cmd/hswebhook`: фиксированный порт из профиля;
  пишет `(method, path, query, заголовки в порядке получения с исходным регистром, тело байтами)` в JSONL;
  программируемые ответы (2xx, 5xx, 302, таймаут) и режим «5xx первые N раз, затем 2xx» (для G4.8).
- Проверка: `go test ./internal/harness/replay -run 'Fault|Barrier'` (каждый вид сбоя срабатывает ровно `times`
  раз и записан в журнал запроса; удержанный запрос не отвечается до `release`); `go test
  ./internal/harness/scenario -run Parked` (строка с будущим `next_retry_at` не мешает, claimable-строка —
  мешает); `go test ./cmd/hswebhook` (порядок и регистр заголовков сохранены побайтно).

**P4.3 — Перезапись фикстур с включённой консолидацией** [P4.1] [MAC-ONLY или CLOUD-OK с ключом-секретом, 1.5]
- Вход: 14 §7.5 (`replay-or-record`), фаза 2 §1.2 (ключи retain-запросов не меняются); записи P3.7b фазы 3 (если
  она их делала) уже лежат в этом каталоге и переиспользуются, не перезаписываются.
- Выход (профиль `exact-queue-consol`): `recordings/phase4/consolidation/` для сценариев C01–C15 (и C10b);
  `recordings/phase4/plus/` для Q/M/W-набора «+consolidation» (его сценарии объявляют `corpus: phase4/plus`);
  синтетика и срез LoCoMo не копируются — реальные записи фазы 0 `recordings/{synthetic,locomo}` уже содержат
  консолидацию и проигрываются на месте. С `--recordings recordings` каждый сценарий находит свой корпус.
  Отчёт расхода токенов — `docs/reports/phase-4/P4.3-recording-cost.json` (`runs/` игнорируется git).
- Проверка: `hsrun repeat --runs 10 --profile exact-queue-consol --mode replay --scenarios
  corpus/phase4/consolidation` и набор «+consolidation» на Python → sha256 дампов одинаков во всех 10
  (H6 на консолидации); число новых записей = числу промахов первого прогона, 0 перезаписанных retain-ключей.

### Трек Q — очередь и воркер

**P4.4 — Классификация исходов** [P4.0] [CLOUD-OK, 2.5]
- Вход: 10 §5.4 (порядок веток важен), §2.2; 07 §4.2–4.4; `worker/backpressure.py`, `worker/exceptions.py`;
  17 F1 (openai 3.60.0 и прочие версии прод-venv).
- Выход: `internal/worker/outcome.go`, `internal/tasks/classify.go`: типы `RetryAt`, `Defer`, `StoreBackpressure`,
  `AppendConflict`, `RateLimit`, `WallTimeout`, `BankDeleted`, `NonRetryable`; обход цепочки причин как
  `__cause__`/`__context__` (`errors.Unwrap` + явный `Context()`); `format_task_error`; consolidation backoff и
  supersede; jitter `U(0.5,1.5)` через инъекцию RNG. Таблица `testdata/errors/class_map.tsv` расширена до
  **таблицы форматов сообщений** по классу: имя класса и шаблон `str(e)` — openai `APIStatusError`
  (`Error code: 500 - {…}` с Python-`repr` dict тела через `pyfmt.Repr`), `APIConnectionError`,
  `RateLimitError`, сводка pydantic `ValidationError`, `ValueError`/`RuntimeError` самого Hindsight, asyncpg/pgx
  ошибки ограничений; генерируется `tools/goldens/error_formats.py` в прод-venv. Те же строки идут в
  `_schedule_retry` (`error_message`, `result_metadata.last_retry_error`). Store backpressure: только unit-тест
  классификатора и фазз по маркерам (DV4-16).
- Проверка: матрица «тип задачи × класс ошибки» (≥ 60 клеток) как Go table test и как сценарий Q-матрицы через
  P4.2 на Python и Go: `(status, next_retry_at − T, error_message до первого «\n\nTraceback», last_retry_error,
  webhook-строки, superseded)` равны поклеточно; golden `str(e)` для каждой строки таблицы форматов — побайтно;
  фазз `_consolidation_retry_backoff_seconds`, `_append_conflict_defer_seconds` (RNG = фиксированная
  последовательность), `_is_non_retryable_task_error`, `is_store_backpressure` (по таксономии ошибок и
  маркерам) — 1e5, 0 расхождений.

**P4.5 — Терминальные записи, retry и defer** [P4.4] [CLOUD-OK, 1]
- Вход: 07 §4.4, §3.7 (`_mark_all_*` на склеенных), §6 (таблица переходов).
- Выход: `_schedule_retry`, `_defer_operation` (счётчики `store_backpressure_defers`, `append_conflict_defers`,
  `rate_limit_defers` в `result_metadata`), `_write_terminal` (бэкофф 1,2,4…30 s до 300 s, проба 42P01/3F000,
  затем самоостановка через тот же путь, что SIGTERM).
- Проверка: golden SQL P4.0; интеграционный тест с PG: после каждой записи `_status_log` содержит только
  разрешённые переходы 07 §6; тест «БД недоступна 310 s» → процесс завершается, строка остаётся `processing` и
  возвращается recovery после рестарта.

**P4.6 — Wall-clock потолки и стадии** [P4.5] [CLOUD-OK, 1.5]
- Вход: 07 §4.1; 10 §5.5; `worker/stage.py`; `test_worker_wall_timeout.py` (23 теста).
- Выход: `context.WithDeadline` для absolute; idle-таймер, переставляемый `SetStage`; исключение времени
  ожидания LLM-пермита (семафор фазы 2 сообщает начало/конец ожидания); `describe()` сообщения; вызов
  `on_task_wall_timeout`; `0` = без потолка.
- Проверка: перенос 23 тестов в `internal/worker/walltimeout_test.go` (виртуальные часы `clock.Fake`), все
  зелёные; сообщение об ошибке побайтно равно Python на retain и `graph_maintenance` (сценарий Q10, базовый
  профиль) и на консолидации (Q10c, набор «+consolidation», после P4.23).

**P4.7 — Резервные пулы, уровни приоритета, учёт слотов** [P4.0] [CLOUD-OK, 1.5]
- Вход: 07 §3.1, §3.3–3.5; config.py:1174–1222.
- Выход: `_get_available_slots`, `_account_tasks`, `_claim_reserved_tasks`, `_claim_consolidation_tasks` с картой
  приоритетов (`*`→`%`, уровни по убыванию, catch-all), парсер env резервов (+ устаревший `_MAX_SLOTS`), порядок
  пулов = порядок вставки карты резервов.
- Проверка: фазз `_get_available_slots` 1e5 и парсера резервов 1e5 — 0 расхождений; перенос
  `test_claim_bank_fairness.py` (10), `test_claim_bank_serialization.py` (18), `test_retain_document_serialization.py`
  (29), `test_worker_claim_connection_reuse.py` (3) как Go-интеграционных тестов с PG — все зелёные; golden SQL;
  сценарий Q13 на профиле `exact-queue-pools` (резерв, уровни приоритета) — дамп равен Python, порядок захвата
  — как множество (DV4-3).

**P4.8 — Восстановление и остановка** [P4.5] [CLOUD-OK, 1.5]
- Вход: 07 §5; F5, F6, F8, F11.
- Выход: `recovery.go`: cutoff `SELECT now() AT TIME ZONE 'UTC'`, recovery параллельно захвату, batch recovery
  без учёта `worker_id`, reconcile родителей (cancelled-ребёнок считается «живым», как в Python), release при
  остановке, drain `worker_shutdown_drain_seconds` (20), отмена задач и ожидание 5 s; `worker_id` = hostname;
  `max_retries` в API-режиме = 3 независимо от env (F8).
- Проверка: интеграционные тесты: (а) `kill -9` с задачей в `processing` → рестарт с тем же id → `pending`,
  `retry_count+1`; третий раз → `failed` с `exceeded max recovery attempts (retry_count >= 3)`; (б) рестарт с
  другим id → строка остаётся `processing` (F5, тест закрепляет); (в) родитель с детьми {completed, cancelled}
  без rollup → остаётся `pending` после reconcile (F11, тест закрепляет); дампы (а)–(в) равны Python (сценарий Q11).

**P4.9 — Cancel и retry при работающем воркере** [P4.5] [CLOUD-OK, 1]
- Вход: 07 §7; 12 §6.5; 06 §2.1 (`_check_op_alive` после каждого LLM-пакета).
- Выход: pre-check статуса перед исполнением (ошибка БД → продолжаем), `_check_op_alive` (ошибка БД → «жив») в
  контрольных точках консолидации и retain (если P2.31 не поставил — добавить в тех же местах, что Python),
  ретрай родителя `batch_retain` с детьми.
- Проверка: перенос `test_op_cancellation.py` (15), `test_operation_status.py` (18), `test_operation_completion.py`
  (4), `test_operation_retry_error_cleared.py` (2) — зелёные; сценарий Q08 (отмена retain в трёх точках, базовый
  профиль, точки задаются барьером P4.2) — дамп равен Python, в `_status_log` нет `X→{R,C,F}`; отмена в контрольной
  точке консолидации — Q08c в наборе «+consolidation» (после P4.23).
- Уточнение после P4.9: контрольная точка консолидации готова как `consolidation.Cancelled` (Go-тест
  `TestOpCancellationUpstream/ConsolidationCheckpoint`); её вызов после коммита каждого пакета и перенос
  `test_op_cancellation.py::TestConsolidationCheckpoint` (тесту нужен `run_consolidation_job`) выполняет P4.22a.
  Проверка P4.9 по `test_op_cancellation.py` — 14 из 15.

**P4.10a — Триаж upstream-тестов воркера** [P4.4] [CLOUD-OK, 0.5]
- Вход: 07 §15 п.3; `tests/test_worker.py` (143), `test_worker_retry_knobs.py` (4), `test_fk_violation_is_retryable.py`
  (2), `test_graph_maintenance_submit_dedup.py` (10), `test_graph_maintenance_queue_race.py` (5),
  `test_graph_maintenance_deadlock.py` (4), `test_bank_lifecycle_deadlock_retry.py` (5).
- Выход: `docs/port/upstream-tests-phase4.tsv` — каждая тестовая функция: план `port | covered-by:<go test> |
  skip:<причина>` (skip допустим только для in-process деталей asyncio без наблюдаемого эффекта) и номер пакета
  переноса (≤ 40 функций в пакете, порядок — сначала тесты с эффектом в БД).
- Проверка: `python -I tools/port/check_upstream_tsv.py --plan` — у каждой функции есть статус и пакет; доля `skip`
  ≤ 25% по `test_worker.py`.

**P4.10b — Перенос upstream-тестов воркера пакетами** [P4.10a, P4.6, P4.7, P4.8, P4.9] [CLOUD-OK, 2.5]
- Выход: Go-тесты по пакетам TSV (одна сессия — один-два пакета); статусы в TSV переходят в `ported`.
- Проверка: `go test -race -tags integration ./internal/worker/... ./internal/queue/... ./internal/graphmaint/...`
  зелёный; в TSV нет строк в статусе `port` (кроме `TestConsolidationCheckpoint` — её закрывает P4.22a); доля
  `skip` ≤ 25% по `test_worker.py`, каждая с причиной.

**P4.11 — Подкоманда `worker` и сигналы** [P4.8] [CLOUD-OK, 0.5]
- Вход: 07 §10 (`worker/main.py`), 13 §1.5 (system-tests `_WORKER_CMD` с `--http-host/--http-port`).
- Выход: `hindsight-api worker --http-host --http-port` (`/health`, `/health/ready` 503 до готовности,
  `/health/live` с `worker_id`, `is_shutdown`, `seconds_since_last_poll` округлённым до 0.1), двухступенчатый
  SIGINT/SIGTERM, жёсткий выход через 120 s.
- Проверка: `go test ./cmd/hindsight-api -run Worker`; ответы `/health/live` Go и Python равны по ключам и типам.

### Трек S — планировщик

**P4.12 — `MaintenanceLoop`, retention, reconcile, op cleanup** [P4.5] [CLOUD-OK, 1.5]
- Вход: 07 §8; 03 §2.1 (вызывать установленные функции, не переписывать); 17 §1 (`LLM_TRACE` 1 день,
  `OPERATION_RETENTION_DAYS=0`).
- Выход: `internal/maintenance/loop.go` (jitter через RNG, тик 60 s, `_is_due` с отметкой до запуска,
  `_any_job_enabled`, stop с 5+5 s), `jobs.go`: retention чанками по 2 000 до 1 000 чанков с паузой 0.25 s и
  одним cutoff на проход; reconcile → `submit_async_consolidation` при `enable_observations AND
  enable_auto_consolidation`; op cleanup (`prune_terminal_operations`, пакет 1 000); attachment sweep — no-op.
- Проверка: перенос `test_maintenance_loop.py` (26) и `test_maintenance_routines.py` (23); сценарии M01, M04
  (рестарт после `advance_clock` = детерминированный тик, 14 §9; базовый профиль) — дамп равен Python; M02
  (reconcile ставит консолидацию только при `enable_auto_consolidation`, 07 §8) — в наборе «+consolidation»,
  проверяется в P4.29.

**P4.13 — croniter и cron-задача** [P4.12, P4.1] [CLOUD-OK, 2]
- Вход: 07 §8.1; `response_models.py:1232–1244`, `mcp_tools.py:280–296` (`is_valid` на входе API/MCP);
  croniter 7.0.0 из прод-venv.
- Выход: `internal/maintenance/cron.go`: подмножество — 5 полей, списки/диапазоны/шаги, имена месяцев и дней,
  `@yearly/@annually/@monthly/@weekly/@daily/@midnight/@hourly`, 6-е поле секунд (как в croniter) — финальный
  состав подмножества фиксируется по результату фаззинга; `IsValid` и `GetPrev`; `fired_since`, `full_due`;
  задача обнаружения через `mental_models_with_cron()` → staleness через интерфейс фазы 5 (только для не-`full`)
  → `submit_async_refresh_mental_model(skip_if_in_flight, automatic)`.
- Выход также: предикат `InSubset(expr)` в двух реализациях — `internal/maintenance/cron.go` и
  `tools/oracle/cron_subset.py` (один и тот же разбор грамматики подмножества; сами реализации сверяются фаззом).
- Проверка: дифференциальный фазз против croniter 7.0.0: (а) генератор выражений по грамматике подмножества
  ±мутации, 1e5 — если `InSubset(expr)`, то `is_valid` совпадает 100%; если нет — Go отвечает `false`, случай
  считается и попадает в отчёт `out/fuzz/cron-outside.json` (число и примеры, DV4-4); `InSubset` Go и Python
  совпадают на всех 1e5; (б) `get_prev` для 1e5 пар (выражение из подмножества, момент) в 2000–2100 UTC —
  побайтно равный ISO-результат; сценарий M03: строки `mental_models` с двумя `full_refresh_cron` засеваются
  прямым SQL-INSERT (одинаковые байты на обеих сторонах; маршруты MM — фаза 5, а `POST /mental-models` сразу
  ставит refresh, который при выключенном воркере остаётся `pending` и исключает модель из
  `mental_models_with_cron()`, http.py:6556–6569, 07 §8), рестарт после сдвига часов, воркер выключен — строки
  `refresh_mental_model` в дампе равны Python.

### Трек W — вебхуки

**P4.14 — `url_guard`** [P4.1] [CLOUD-OK, 1.5]
- Вход: 07 §9 (SSRF); `webhooks/url_guard.py`; Python 3.12.3 на familyclaw (17 §2) — таблицы `ipaddress` этой
  версии.
- Выход: `internal/webhooks/urlguard.go`: `validate_url_syntax` (управляющие символы, схема, порт, хост,
  IP-литералы, `[v6]`, формы `inet_aton` вроде `2130706433`, `127.1`, `0x7f.1`), классификация
  `is_private|is_loopback|is_link_local|is_reserved|is_multicast|is_unspecified` + `100.64.0.0/10`, v4-mapped v6,
  allowlist (сеть/хост, совпадение хоста отключает все проверки); `GuardedDialer` (резолв, отказ при любом
  заблокированном адресе, набор только проверенных IP), `CheckRedirect → ErrUseLastResponse`, `Proxy: nil`.
- Проверка: фазз классификации против Python 3.12.3 `-I` на корпусе (все границы IANA-таблиц ±1, случайные v4/v6,
  mapped, legacy-формы, хосты с allowlist) 1e6 — 0 расхождений; перенос `test_webhook_url_guard.py` (34) —
  зелёные.

**P4.15 — Доставка вебхуков** [P4.14, P4.4, P4.2] [CLOUD-OK, 2]
- Вход: 07 §2.3, §9; 10 §7; F1, F12; `webhooks/manager.py:22–23`.
- Выход: матчинг (`enabled AND event ∈ event_types`, env-вебхуки + таблица; типы `consolidation.completed`,
  `retain.completed`, `memory_defense.triggered`, `mental_model.refreshed`), вставка outbox с `$ts` из
  `clock`, payload = байты Pydantic `model_dump_json(exclude_none=True)` (pyjson compact, порядок полей модели),
  доставка: GET/POST, прикладные заголовки в порядке Python (memory_engine.py:5769–5795): пользовательские
  заголовки между `Content-Type` и `X-Hindsight-Event`, переопределение `Content-Type` пользователем сохраняет
  первую позицию (dict-override в Python регистрозависим — повторить и это), подписи `sha256=` v1,
  `X-Hub-Signature-256`, v2 `t=<unix>,v1=…`; транспорт — `net/http` (он сортирует ключи и канонизирует имена;
  транспортные заголовки отличаются от aiohttp — DV4-14); замена `result_metadata` на `{last_status_code,
  last_response_body[:2048 кодовых точек], last_attempt_at}`; расписание `[5,300,1800,7200,18000]`, провал при
  `retry_count ≥ 5`; заблокированный URL идёт в общий ретрай (F1).
- Проверка: перенос `test_webhooks.py` (72) по TSV-правилу P4.10a; сценарии W01–W06 (базовый профиль) под
  замороженными часами: в журналах `hswebhook` Go и Python побайтно равны тело, подписи v1/v2, метод, путь и
  query; упорядоченный список прикладных заголовков равен (имена без учёта регистра, значения точно);
  транспортные `Host`, `User-Agent`, `Accept`, `Accept-Encoding`, `Content-Length` исключены (DV4-14); дамп
  `async_operations` равен. W с `consolidation.completed` — в наборе «+consolidation» (P4.29).

**P4.16 — Маршруты вебхуков** [P4.15] [CLOUD-OK, 1]
- Вход: 01 §4.7 (http.py:9429–9748), §4.3 (`WebhookResponse`, `WebhookDeliveryResponse.from_async_operation_row`,
  keep-nulls).
- Выход: `POST/GET /webhooks`, `DELETE/PATCH /webhooks/{id}`, `GET …/deliveries` (cursor = `created_at`
  последнего, limit ≤ 200); 400 из `WebhookURLError`, 422 `"Invalid webhook ID"`, 422 пустого PATCH, 404.
- Проверка: `tools/httpdiff` на корпусе `testdata/http/webhooks.jsonl` (≥ 80 запросов) — 0 расхождений; G1.5
  `specdiff` для 5 операций — 0 структурных расхождений. Корпус включает `GET /v1/default/banks/{bank}/operations/{id}?include_payload=true`
  для строки `webhook_delivery` (id из списка deliveries): Python отдаёт `task_payload` с `secret` открытым текстом
  (07 §2.3; memory_engine.py:22946 без фильтра по типу) — Go повторяет, кандидат FC4-14.

### Трек C — консолидация

**P4.17 — Чистое ядро консолидации** [P4.1] [CLOUD-OK, 2]
- Вход: 06 §2 п.5, §2.1, §3.1 (`to_actions`, `_with_earlier_states`, `_end_sentence`), §3.2 (ничьи dedup), 09 §2.2.
- Выход: `internal/consolidation/core`: `_consolidation_batch_key`, `_resolve_obs_tags_list`, `_expand_scope_globs`
  (`fnmatchcase` только `*`), `_resolve_write_scopes`, `_scope_sort_key`, `_fair_group_slice`, разбор и выбор
  стратегий, `_effective_scope_limit`, `_norm_obs_text`, `_latest_time`, `fact_sentence`, `to_actions`,
  `_with_earlier_states` (разбиение по lookahead — ручной сканер, RE2 его не умеет), `with_real_ids`,
  `_aggregate_source_fields`, `preview_consolidation_strategies`; динамическая схема `_build_fact_response_model`
  из golden P0.12.
- Проверка: `scripts/gates/phase4-fuzz.sh --only consolidation` — каждая функция 1e5 против оракула, 0
  расхождений (datetime — ISO с tz, порядок списков точно); перенос `test_consolidation_write_scopes.py` (34),
  `test_consolidation_strategy_resolution.py` (27), `test_consolidation_fair_fetch.py` (5),
  `test_consolidation_temporal_merge.py` (6) — зелёные. Уточнение после P4.17: здесь переносятся только чистые
  тесты (fair_fetch 4 из 5, temporal_merge 2 из 6); `test_round_holds_every_waiting_group_not_just_the_oldest`
  переходит в P4.22a, три async-теста temporal_merge — в P4.22b, store-owned fold — `skip` (DV4-21).

**P4.18 — Сборка промптов и re-ask** [P4.17] [CLOUD-OK, 1.5]
- Вход: 09 §2.2 (байты промптов, 4 режима JSON, `repr`), 06 §3.1 (алиасы F/O, `_build_observations_for_llm`,
  `closest existing observations`, ` (stated after this fact)`, ёмкость), §3.1 `_call_with_one_reask` (текст
  ошибок pydantic), §3.2 (`_DEDUP_PROMPT`); 06 §12 R3.
- Выход: `internal/prompts/consolidation` (билдер на `pyfmt.Format`), `reask.go`: валидатор ответа с правилами
  lax-режима pydantic для схемы `_build_fact_response_model` (какие коэрсии принимаются) и таблица сообщений
  pydantic 2.14.4 для форм ошибок, встречающихся у этой схемы (`missing`, `enum`, `string_type`, `list_type`,
  `int_parsing`, …), снятая генератором `tools/goldens/pydantic_errors.py` в прод-venv. `json_invalid` в таблицу не
  входит: невалидный JSON (как и `OutputTooLongError`) по `_classify_batch_failure` идёт в fail fast и бисекцию, а
  re-ask бывает только после `ValidationError` (06 §3.1). Ветка `operation=consolidation` в `internal/prompts/preview`
  (каркас P1.31, ≈60 строк) — ответы равны `testdata/golden/preview/` для consolidation.
- Проверка: golden-рендеры консолидации из P0.11 (все случаи «consolidation», «consolidation_reask», «dedup») —
  побайтно; `go test ./internal/prompts/consolidation -run Golden`; фазз по 1e4 синтаксически валидным JSON-ответам,
  нарушающим схему (генератор от схемы: пропуски, лишние поля, неверные типы, строки-числа, null, вне enum):
  совпадают решение «принят/отклонён» (lax-коэрсии) и байты `reask_messages` — 0 расхождений с Python
  (неизвестная форма ошибки → тест падает с её дампом, а не молчит).

**P4.19 — SQL наблюдений и истории** [P4.0] [CLOUD-OK, 1.5]
- Вход: 06 §3 п.11, §3.2 (folds: `array_agg(DISTINCT)` даёт id в порядке uuid), §4.1–4.3; 11 §2.4.
- Выход: `internal/store/pg/consolidation.go` — все функции из P4.0 для консолидации; `clear_observations*`,
  `requeue_failed_consolidation` (две команды без транзакции — как в Python), `observation_scope_counts`.
- Проверка: golden SQL; драйвер `tools/oracle/store_driver.py` выполняет фиксированную последовательность
  вызовов на Python и Go по копиям одной БД → дамп `hsdump` равен; тест: `proof_count = count(DISTINCT
  source_memory_ids)` после каждого вызова.

**P4.20 — LLM-слой консолидации, dedup и in-process драйвер** [P4.18, P4.19, P4.3, фаза 3] [CLOUD-OK, 2.5]
- Вход: 06 §3.1 (температура 0.0, `scope="consolidation"`, soft-схема, `PromptCachePrefix`, 3 внешние попытки,
  `_classify_batch_failure`, бэкофф `min(2^(a−1),8)`), §3.2 (проба `recall_unified` top-5 только semantic,
  `>=` при ничьей, `_DedupDecision`, `sanitize_llm_output(text).strip()`); §3 п.2, п.10 (один вызов
  эмбеддера на тексты фактов с `input_type="query"`, один — на тексты действий с дедупом по тексту).
- Выход: `_consolidate_batch_with_llm`, `_call_with_one_reask`, `_validate_items` (выброс по одному элементу),
  `_dedup_adjudicate`; in-process драйвер пакета: Python `tools/oracle/consolidation_driver.py` (по образцу
  `store_driver.py` P4.19: на снимке БД вызывает `_process_memory_batch` для заданных фактов под `hsreplay`) и
  Go-зеркало `go test -tags driver ./internal/consolidation -run Driver` — без HTTP, очереди и P4.22a/P4.23.
  Снимки БД — дампы сценариев C01–C08 на Python в момент перед консолидацией (из записи P4.3).
- Проверка: драйвер на снимках C01–C06 под `hsreplay` (фикстуры P4.3): мультимножество `(endpoint, key)` равно
  Python; случай с невалидным ответом (P4.2) даёт тот же re-ask-запрос побайтно; перенос
  `test_consolidation_dedup.py` (37) — зелёные. Сквозной replay сценариев — в P4.29.
- Уточнение после P4.20: драйвер проверяет подготовительную половину `_process_memory_batch` (recall по фактам,
  пул, ёмкость, `_settle_skips`, prepared deletes/updates/creates, эмбеддинги действий, dedup) — она готова
  как `consolidation.Pass.Prepare`; Python останавливается перед транзакцией записи. P4.21 добавляет к `Prepare`
  транзакцию, историю и результат на факт; `ApplyDedupCreateFold` уже возвращает живые id источников для
  `note_observation_written`. Тесты `test_process_batch_reports_{skipped,created}_*` проверяют результат записи и
  переходят в P4.21 (DV4-27). Снимок C07 (31 МБ) не хранится: проверка требует C01–C06.

**P4.21 — `_process_memory_batch` и транзакция записи** [P4.19, P4.20] [CLOUD-OK, 2]
- Вход: 06 §3 п.1–12, §4.1–4.2, §5.1; 16 §2 (`assert_job_bank_alive`), §5 (`note_observation_written`).
- Выход: recall по каждому факту (`budget=low`, `max_tokens=512`, `fact_type=[observation]`, `tags_match`
  `all_strict`/`any`, `include_source_facts`, `reranking="interleave"`, `_connection_budget=1`, готовый вектор),
  объединение пула в порядке recall, ёмкость, triage-заглушка, `_settle_skips`, подготовка
  deletes/updates/creates (preflight `FOR SHARE` вне транзакции, exact-dup guard, dedup под семафором 8),
  транзакция: write-set lock (документы `FOR SHARE` по id, затем строки `FOR NO KEY UPDATE` по id) → bank alive →
  stale discard → deletes → updates + история → creates/folds → merged-away evidence → штамп
  `consolidated_at` часами Go-`clock`; результат на факт.
- Проверка: перенос `test_consolidation_batch_atomicity.py` (5), `test_consolidation_update_delete_same_observation.py`,
  `test_observation_history.py` (4), `test_observation_history_fk_race.py`, `test_consolidation_current_tags.py` (2)
  — зелёные; драйвер P4.20 на снимках C01–C08 — дамп `memory_units` (observation), `observation_history` после
  пакета равен Python.

**P4.22a — Цикл задачи консолидации** [P4.21, P4.4] [CLOUD-OK, 2]
- Вход: 06 §2 п.1–10, §2.1 (бисекция, re-ask `no_durable_knowledge` до 2 раз, `mark_consolidated(failed=True)`),
  §5.1 (scope-блокировки в отсортированном порядке, `_gather_or_cancel`); 10 §5.3, §5.6; 16 §5
  (`record_consolidation_events`).
- Выход: `_handle_consolidation` (provider `none` → `skipped`), `run_consolidation_job`, честная выборка
  (`read_limit = limit·5` при параллелизме > 1; стабильная сортировка без id-тайбрейка), группы в порядке первого
  появления, пакеты по 8, параллельная диспетчеризация (семафор + мьютексы scope, отмена соседей при первой
  ошибке с возвратом исходной ошибки), прогресс, лимит раунда и повторная постановка, `pending_refresh_tags`,
  ключи статистики в порядке Python, хук обновления MM (интерфейс фазы 5; без MM — 0), контрольная точка
  отмены после коммита каждого пакета — `consolidation.Cancelled` (готова в P4.9), завершение
  `_mark_operation_completed_and_fire_webhook` с fallback — `operations.MarkCompletedAndFireWebhook` (готово в P4.9), инвалидация `bank_stats_cache` (16 §2), submit
  vector-index maintenance.
- Проверка: `test_consolidation_scope_parallelism.py` (12), `test_consolidation_round_limit.py` (2),
  `test_consolidation_reschedule_after_round.py`, `test_consolidation_fair_fetch.py::
  test_round_holds_every_waiting_group_not_just_the_oldest` (из P4.17), `test_op_cancellation.py::TestConsolidationCheckpoint`
  (из P4.9) перенесены первыми — зелёные; тест инвалидации кэша статистики при
  `BANK_STATS_CACHE_TTL_SECONDS=60` (в exact-профиле TTL 0, гейты этого не видят): `GET …/stats` до и после
  консолидации на Go и Python дают одинаковые счётчики наблюдений; `go test -race` на пакете.

**P4.22b — Перенос upstream-тестов консолидации** [P4.22a] [CLOUD-OK, 2]
- Вход: TSV-правило P4.10a (триаж, затем пакеты ≤ 40 функций).
- Проверка: перенос `test_consolidation.py` (66; `TestMentalModelRefreshAfterConsolidation::test_mental_model_with_trigger_is_refreshed_after_consolidation`
  переносит P5.19b — триггер refresh MM, DV4-31), `test_consolidation_failure_recovery.py` (9),
  `test_consolidation_failure_isolation.py` (4), `test_consolidation_batch_failure_visibility.py` (7),
  `test_consolidation_retry_budget.py` (19), `test_consolidation_retry_dedup_by_bank.py` (6), из P4.17 —
  `test_consolidation_temporal_merge.py::{test_dedup_create_fold_widens_bounds_of_the_twin,
  test_update_widens_bounds_from_its_source_facts, test_dedup_update_fold_unions_the_bounds_of_both_rows}` (3) и
  `skip` по DV4-21 для `test_store_owned_fold_merges_bounds_like_the_sql_path` — зелёные; доля `skip`
  по `test_consolidation*.py` ≤ 15%.

**P4.23 — Постановка консолидации и маршруты наблюдений** [P4.22a] [CLOUD-OK, 1.5]
- Вход: 12 §6.1, §6.3; 07 §2.1 (dedupe только для unscoped, merge `pending_refresh_tags` sorted union); 11 §2.4;
  01 §4.7, §4.3 (формы ответов).
- Выход: `submit_async_consolidation`; включение пост-retain постановки (флаг фазы 2); `POST /consolidate` (пустое
  тело допустимо), `POST /consolidation/recover`, `DELETE /observations`, `GET /observations/scopes`,
  `POST /consolidation-strategies/preview`, `DELETE /memories/{id}/observations` (всегда ставит консолидацию при
  автоконсолидации, 11 §2.4).
- Проверка: перенос `test_consolidation_submit_atomic_dedup.py` (4); `httpdiff` по `testdata/http/observations.jsonl`
  (≥ 60 запросов) — 0 расхождений; `specdiff` по 6 операциям — 0.

**P4.24 — Дерево наблюдений** [P4.19] [CLOUD-OK, 1.5] (только G4-full)
- Вход: 06 §4.4.
- Выход: `internal/observationtree` (TF-IDF, посев, назначение, рекурсивное деление, имена, slug, misc по
  месяцам/неделям ISO, OKF-markdown); суммы float — в порядке numpy (`bincount`, `add.at`) — последовательно по
  индексу.
- Проверка: golden JSON от Python на корпусе (синтетика, LoCoMo после консолидации, C-сценарии) — побайтно;
  перенос `test_observation_tree.py` (18), `test_observation_tree_api.py` (5). Если побайтность недостижима из-за
  float — строка DV4-12 с примером и допуск на `round(…, 9)`-ключах.
- Факт (2026-12-12): `internal/observationtree` (порядок numpy воспроизведён, `log` корректно округлён), `GET /observations/tree`; golden-корпус `testdata/obstree` (49 банков: синтетика, дампы фазы 0 вкл. LoCoMo после консолидации, C-снимки) — 49/49 побайтно, oracle 5000 банков — 0 расхождений, `hsrun pair` 18 запросов — 0; перенос 18 + 3 (2 skip); BLAS-порядок — DV4-12 без допуска; отчёт `docs/reports/phase-4/P4.24.md`.

### Трек M — модели TLA+

**P4.25 — `QueueTLA` с cron** [—] [CLOUD-OK, 3]
- Вход: 07 §13 (константы, переменные, действия, свойства), §6 (переходы), §5, §7, §8.1, §11 F4; 12 §6.4
  (`dedupe_in_flight_payload_key` без блокировки банка — проверить по коду до моделирования), 12 §6.5
  (self-heal родителя в `get_operation_status`).
- Выход: `tla/QueueTLA.tla` (действия Submit, ClaimBegin/ClaimCommit с SKIP LOCKED и «строго старшим pending»,
  PreCheck, Checkpoint, Finish*, EngineTerminalThenRaise, Cancel, RetryOp, Crash, Restart, Recover, Shutdown/
  Release, Decommission, Tick, Discover/StaleCheck/SubmitRefresh/Fire, ParentRollup, Reconcile,
  GetStatusSelfHeal); ограниченность сбоев — счётчиками внутри спецификации (`MaxTransientFailures` на
  неограниченные ретраи консолидации и defer append-конфликта/rate-limit, `MaxCancels`, `MaxRetryOps`), а не
  `CONSTRAINT`: при исчерпании счётчика действие выключается, и liveness проверяется честно; каждая
  операция — комментарий со ссылкой `file:line` Python; конфигурации `tla/cfg/Q1…Q9.cfg` (§5 G4.4);
  `tools/tla/run.sh` (TLC с `-workers auto -deadlock`, вывод в `out/tla/<cfg>.json`: результат, свойство,
  длина трассы, число состояний); трассы контрпримеров → `out/tla/traces/*.txt`.
- Проверка: `tools/tla/run.sh --check-expected tla/expected.json` → код 0 (каждая конфигурация дала ожидаемый
  результат); каждая конфигурация заканчивается за ≤ 30 мин на 4 ядрах; в `tla/MAPPING.md` у каждого действия
  есть ссылка на код.

**P4.26 — `ConsolidationTLA`** [—] [CLOUD-OK, 1.5]
- Вход: 06 §5.1–5.3; 11 §5 (каскад удаления и порядок блокировок); 06 §4.3 (удаление источника удаляет
  наблюдения в той же транзакции).
- Выход: `tla/ConsolidationTLA.tla`: наблюдение `{sources, proof}`, консолидаторы `ReadSnapshot → LLM → Lock →
  Write(snapshot ∪ new) → Unlock`, scope-мьютексы, write-set lock, stale discard, `delete_document` с порядком
  блокировок 11 §2.3; свойства `NoLostSource`, `ProofEqualsSources`, `NoDeadlock`; конфигурации K1–K5 и K3s (§5 G4.4; K3 — прод-форма с группами тегов, 17 §3.2).
- Проверка: `tools/tla/run.sh --spec ConsolidationTLA --check-expected tla/expected.json` → код 0.
- Факт (2026-12-12): `tla/ConsolidationTLA.tla` (одна LLM-партия = один факт, блокировки строк и документов по одной в порядке id, данные транзакции видны в её commit), K1–K5 и K3s — `tla/cfg/K*.cfg`, ожидания — `tla/expected.json`: K1, K3 нарушают NoLostSource, K4 — NoLostSource и NoDuplicateCreate, остальное держится; новые находки N4 (обновление пропущено, факт всё равно помечен) и N5 (висячий источник после потери источника и удаления) — 19 §ConsolidationTLA, FC4-22/23, без cfg до репро P4.27k; отчёт `docs/reports/phase-4/P4.26.md`.

**P4.27 — Python-репро контрпримеров** [P4.25, P4.26, P4.1] [CLOUD-OK, 1.5]
- Вход: трассы TLC; D12; 06 §12 открытый вопрос «§5.2 PLAUSIBLE, нужен детерминированный репро».
- Выход: `tools/repro/*.py` — по одному на ожидаемый контрпример (F2, F3, F6, F7, F11, §5.2 lost source, двойное
  исполнение через shutdown-drain), запуск против референса с управляемым чередованием (барьеры через
  monkeypatch внутри `python -I`-драйвера; это харнес, не патч референса); итог — `docs/research/19-queue-findings.md`:
  трасса TLC ↔ шаги репро ↔ наблюдаемое состояние БД; статус `confirmed | not-reproducible`. Отдельно — аудит
  достижимости `EngineTerminalThenRaise` (Q6): есть ли в коде путь «движок записал терминал, затем бросил»
  (статус `reachable | unreachable` со ссылками).
- Разбиение для ворот: **P4.27q** — репро Q-конфигураций (F2, F3, F6, F7, F11, shutdown-drain, аудит Q6) входит в
  G4-prod; **P4.27k** — репро K-конфигураций (§5.2 lost source, K4) — только G4-full.
- Проверка: `python -I tools/repro/run_all.py --json out/repro.json [--only queue]` → для каждого контрпримера
  есть статус; у каждого `confirmed` есть строка в `docs/deviations.md` (раздел «Кандидаты на исправление») со
  ссылкой.
- Факт P4.27q (2026-12-10): `tools/repro/` (стенд `rig.py`, 11 репро, `run_all.py`; тела задач — скриптовые
  корутины на барьерах, остальное — код 1.3.0). F2, F3, F5, F6, F7, F11 (Q8 и Q8h), N1, N2, N3 — `confirmed`;
  shutdown-drain (Q7) — `not-reproducible` (отмена дренажа останавливает исполнителя и в терминальной записи);
  аудит Q6 — `reachable` (C→F). Записи `violates-unreproduced` в `tla/expected.json` переведены в `violates` с
  репро; отчёт `docs/reports/phase-4/P4.27q.md`, разбор — 19 §P4.27q.
- Факт P4.27k (2026-12-12): `tools/repro/consol.py` (настоящая консолидация 1.3.0 на стенде `rig.py`; скриптовый
  только ответ LLM) и 4 репро (`run_all.py --only consolidation`): K1/K3 (FC4-11), K4 (FC4-2), N4 (FC4-22), N5
  (FC4-23) — все `confirmed`; контроли K2 и N5 при параллелизме 1 держатся. N4 и N5 вошли в ворота как `K5n` и
  `K3d`; отчёт `docs/reports/phase-4/P4.27k.md`, разбор — 19 §P4.27k.

### Трек G — гейты и закрытие

**P4.28 — Дифференциальный сценарий очереди** [P4.10b, P4.2] [CLOUD-OK, 1.5]
- Вход: 07 §15 п.5; F10 (ничьи `created_at`).
- Выход: прогон Q01–Q13 (базовый набор, профили `exact-queue` и `exact-queue-pools`) на Python и Go; правило
  дампа `async_operations` для F10 — внутри групп с равным
  `created_at` порядок захвата сравнивается как множество (DV4-3).
- Проверка: G4.5 на наборе queue.
- Факт (2026-12-10): набор `queue` (Q01–Q15 с Q11b, Q13 на `exact-queue-pools`) — строки
  `scripts/gates/phase4-replay.tsv`, гейт `scripts/gates/phase4-replay.sh --sets queue`; записи Q13 —
  `recordings/phase4/pools/` (hsfakellm). Правило F10 держат замороженные часы, метки `hsdump` по содержимому и
  `order: time` списка операций (`TestClaimOrderTiesAsSet`). Q13 перестроен: warm и hot ставятся, пока заняты все
  слоты, и каждый захват — в фиксированной точке; вставки трассы `llm_requests` и транзакции стартового
  восстановления считаются по прогону (H-48).

**P4.29 — Replay-гейт консолидации и набора «+consolidation»** [P4.3, P4.23] [CLOUD-OK, 2.5]
- Цикл отладки до 0 промахов и пустых диффов на синтетике, LoCoMo, C01–C15 и Q/M/W-наборе «+consolidation»
  (Q-сценарии консолидации, Q08c, Q10c, M02, W с `consolidation.completed`; профиль `exact-queue-consol`);
  каждая причина различий — исправление Go, строка deviations или патч референса D5.
- Проверка: G4.5 на наборах consolidation и «+consolidation», G4.6.
- Факт (2026-12-10): гейт — `scripts/gates/phase4-replay.sh`. G4.6 — файлы `harness/sql/invariants/*.sql` (по
  проверке на файл, как G2.5; добавлены `obs_sources_nonempty`, `obs_history_live`, `obs_history_max_entries`),
  отдельного `phase4.sql` нет; гейт запускает их после каждого шага, который кончается покоем
  (`hsrun run|repeat --invariants-each-step`), на Python и на Go; после шага `quiesce: false` покоя нет, проверка
  идёт после следующего спокойного шага. Переходы `_status_log` (`status_log_transitions`) проверяются там же:
  hsrun ставит `harness._status_log` при старте сервера, а прогон инвариантов читает журнал, когда таблица есть.
  Кандидат «источники проштампованы» — `obs_sources_stamped` (`verify-first`); гейт пишет его строки в
  `verify-first.json` сценария и в строку результата; на Python 0 строк во всех 49 сценариях (405 шагов),
  но пути, где он законно ломается, ни один сценарий не проходит, поэтому он остаётся `verify-first`.
  C07 перезапускается с
  `CONSOLIDATION_RECONCILE_INTERVAL_SECONDS=0`: стартовый тик reconcile коммитится в непредсказуемом шаге
  (reconcile покрыт M02).

**P4.30 — System-tests фазы** [P4.23, P4.12, P4.11; для полного списка P4.13, P4.16] [CLOUD-OK, 2]
- Вход: 13 §1.2, §1.4–1.5 (окружение, лаунчер-шим, skip-список), 07 §15 п.4, 06 §11 п.5; предусловие 8.
- Выход: `harness/systest/phase4.txt` (список файлов, §5 G4.7), записи skip с причинами; вариант окружения
  `harness/systest/env-phase4.patch` (`RERANKER_PROVIDER=rrf`, typesafe-переменные принимаются и игнорируются)
  и перезаписанная на нём базовая линия Python `systest-phase4.json` (3 прогона).
- Проверка: G4.7.

**P4.31 — Стресс смешанного парка `hsstress`** [P4.11, P4.28, P4.22a] [CLOUD-OK, 2]
- Вход: 07 §12, §15 п.6; F6 (разные `worker_id` обязательны); 14 §9 (прод-профиль).
- Выход: `cmd/hsstress`: одна БД, 3 Go-процесса `worker` + 1 Python `hindsight-worker` (разные id), API —
  Go; генератор 1 000 задач (retain одиночные и batch, append в один документ ×16, консолидация unscoped и scoped,
  `graph_maintenance`, вебхуки на `hswebhook` в режиме «5xx первые N раз, затем 2xx»), MockLLM (в процессе,
  мимо прокси) + синтетические эмбеддинги через прокси; сбои P4.2 с вероятностью — только на эмбеддингах и
  только в окне первых 60 % прогона; `kill -9` случайного воркера каждые 10–30 s с рестартом под тем же id
  (10 убийств за прогон); часы реальные, поэтому расписание вебхуков (до 18 000 s) и backoff консолидации (до
  1 800 s) не успевают истечь — покой определяется по G4.8 п.3; сэмплер инвариантов I1–I9 каждые 100 ms;
  `_status_log`; журнал запросов прокси.
- Проверка: G4.8.
- Факт (2026-12-10): гейт — `scripts/gates/phase4-stress.sh` (handover R5, репро FC4-21 на обеих сторонах,
  py/mix/hy × сиды 1–3, `hsstress verify`); третий парк `hy-<seed>` — гибрид D14 с консолидацией в Go.
  Отличия от текста выше — H-49 (hsfakellm вместо MockLLM, Go берёт только исполняемые типы, API через
  `hsfront`, I3 по захвату). Найдено FC4-21 (потеря self-link при kill между коммитом и чекпоинтом).

**P4.32 — Прод-режим** [P4.29] [CLOUD-OK, 1]
- Вход: 14 §9 «Production mode»; P0.24 (допуски).
- Проверка: G4.9.

**P4.33 — Приватный корпус** [P4.29] [MAC-ONLY, 0.5]
- Проверка: G4.10; отчёт без приватного текста (счётчики, метки).
- Факт (2026-12-10): G4.10 — `scripts/gates/phase4-private.sh [--fetch] [--dump FILE]`. Сценарий
  `corpus/private/family/F04-family-consolidation.yaml` (генератор `rebuild_scenario.py --name … --corpus
  private/family/phase4` из архива), фикстуры `recordings/private/family/phase4/` против `hsfakellm` (D13), профиль
  `exact-queue-consol`; G4.5/G4.6 как в P4.29 (правила `phase4-replay.accepted.tsv`). Инварианты «живой БД» идут на
  свежей read-only копии (`familyclaw-copy.sh --fetch`, восстановленной во временный кластер), а не по SSH:
  `hsrun invariants --vector-indexes` по `harness/sql/invariants/` без `_status_log` и есть прод-безопасное
  подмножество, отдельного `phase4-prod.sql` нет.

**P4.34 — Закрытие фазы** [все] [CLOUD-OK, 0.5]
- Выход: строки `docs/deviations.md` из §6 со ссылками на тесты; отчёт фазы (гейты, расход токенов P4.3, итог
  TLC и репро, решения пользователя по кандидатам на исправление).
- Выход также: `scripts/gates/phase4.sh --prod` с явным списком целей G4-prod (G4.1; G4.2 — все цели, кроме
  `url_guard`, подписей и croniter; G4.3 без пакетов `webhooks` и `maintenance/cron`; G4.4 — `--spec QueueTLA`;
  G4.5 — наборы queue, consolidation, «+consolidation» без W; G4.6; G4.7 — `phase4-prod.txt`; G4.9; G4.10; репро
  P4.27q) и `--full`.
- Проверка: `scripts/gates/phase4.sh --full` зелёный два прогона подряд на чистой БД.
- Факт (2026-12-10): `scripts/gates/phase4.sh --prod|--full [--only …] [--jobs 2]` — цели G4.1–G4.10 (G4.6 внутри
  G4.5 и G4.9), репро P4.27 и регрессии прежних ворот на том же коммите: `scripts/gate/hybrid.sh` (в G4-prod Go-воркер
  гибрида обязан брать и исполнять консолидацию — §0.4–0.5 фазы 6; `hybrid.sh --go-claim executable`, сборка
  `-tags hsstress`, пока `worker.PortedOnly()` без консолидации до переключателя P6.2; развёрнутый захват —
  `R-hybrid-ported`), `phase2-mock.sh`, `phase2-replay.sh`,
  `scripts/p3/gate.sh public`. G4.2 в G4-prod — 8 целей оракула (консолидация и воркер; `url_guard`, подписи и
  croniter не построены). Итог прогонов и отчёт фазы — `docs/reports/phase-4.md`.
- Факт (2026-12-13): `--full` дополнен: G4.2 — `url_guard` (1e6), подписи вебхуков, дерево наблюдений; G4.3 —
  доставка и маршруты вебхуков, дерево; G4.4 — `ConsolidationTLA`; репро P4.27k; новые цели P4.16 (httpdiff маршрутов
  вебхуков) и P4.24 (дерево Python против Go); G4.5 — наборы maintenance и webhooks; G4.7 —
  `harness/systest/phase4-full.txt` (114 тестов, базовая линия Python перезаписана). Не запускаются сценарии задач
  фазы 2: W03 (P2.33, memory defense) и S21j (P2.30b, reprocess) — `phase4-replay.pending.tsv`.

Сумма: трек 0 — 6, Q — 12.5, S — 3.5, W — 4.5, C — 16.5, M — 6, G — 10 = **59 агент-дней** (было 52; +7 по
ревью: профили и запись Q/M/W, барьеры и `wait_until_parked`, таблица форматов ошибок, in-process драйвер,
разбиение P4.10 и P4.22, счётчики сбоев в TLA+, набор «+consolidation», окружение system-tests).

Порядок «прод-путь первым» (D10): G4-prod требует P4.0–P4.12 (с P4.10a/b), P4.17–P4.23 (с P4.22a/b), P4.25,
P4.27q, P4.28–P4.30 (прод-подмножество), P4.32, P4.33 и `phase4.sh --prod` из P4.34. Вебхуки (W), cron (P4.13),
дерево (P4.24), `ConsolidationTLA` и репро P4.27k (P4.26–P4.27), стресс (P4.31) идут после и закрывают G4-full.

## 5. Ворота фазы

Две ступени. **G4-prod** (открывает тень фазы 6 вместе с G2-prod, M3a и вехой 5A, см. phase-6 §2; `scripts/gates/phase4.sh --prod`, список целей —
P4.34): G4.1–G4.6, G4.9, G4.10 на прод-пути — консолидация в scope `shared`, без scopes и в seed-форме (C15:
combined, перекрывающиеся группы тегов), очередь retain/consolidation/graph_maintenance, retention и reconcile;
G4.4 только для `QueueTLA` (Q1–Q9) вместе с репро P4.27q; G4.7 — прод-список. **G4-full** (закрывает фазу): всё,
включая вебхуки, cron, дерево наблюдений, `ConsolidationTLA`, репро P4.27k и стресс G4.8. Фаза закрыта, когда
`scripts/gates/phase4.sh --full` зелёный два прогона подряд на чистой БД. Профили точных прогонов —
`exact-queue{,-consol,-pools}.env` (§4), Postgres под libfaketime (14 §5–6).

### G4.1 Golden SQL (точно)
```
python -I tools/goldens/render_sql_phase4.py --check
go test -count=1 -run 'GoldenSQL' ./internal/queue/... ./internal/worker/... ./internal/maintenance/... \
  ./internal/webhooks/... ./internal/store/pg/... ./internal/consolidation/...
```
Зелёное: каждый SQL-текст Go равен `testdata/sql/phase4/*.sql` после схлопывания пробельных последовательностей
в один пробел; ни одного SQL из манифеста P4.0 без теста.

### G4.2 Дифференциальный фаззинг (точно)
```
HS_ORACLE="python -I tools/oracle/phase4_oracle.py" scripts/gates/phase4-fuzz.sh
```
Цели и число итераций (в CI — 1e4 на цель):

| Цель | Итераций | Заметка |
|---|---|---|
| `_get_available_slots`, парсер резервов, `max_fold_peers_for_retry` | 1e5 | 07 §3.3, §3.7 |
| `_consolidation_retry_backoff_seconds`, `_append_conflict_defer_seconds` (фикс. RNG), `_summarise_child_error_messages`, `_is_non_retryable_task_error` (по таксономии), `format_task_error` | 1e5 | 10 §15 п.1; 07 §15 п.2 |
| `url_guard`: классификация адресов и `validate_url_syntax` | 1e6 | 07 §9; Python 3.12.3 |
| подписи v1/v2 (фикс. секрет, тело, `t`) | 1e5 | 10 §7 |
| `is_store_backpressure`, `is_append_conflict` (цепочки причин, маркеры) | 1e5 | 07 §4.3; DV4-16 |
| croniter `is_valid` и `get_prev`, `fired_since`/`full_due`, `InSubset` | 1e5 + словарь `testdata/cron/vectors.txt` | 07 §8.1 |
| чистое ядро консолидации (17 функций P4.17), `_build_observations_for_llm`, `preview_consolidation_strategies` | 1e5 | 06 §11 п.1 |
| валидация ответа консолидации (lax-коэрсии) и `reask_messages` на синтаксически валидном JSON, нарушающем схему | 1e4 | 06 §3.1 |

Зелёное: 0 расхождений (сравнение JSON-вывода; float — побитно, datetime — ISO с tz); крэшеры в `testdata/fuzz/`;
единственное допустимое отличие — `is_valid` на выражениях, где `InSubset(expr)` ложно: Go отвечает `false`, такие
случаи считаются и попадают в отчёт DV4-4 (механическое правило вместо фиксированного списка).

### G4.3 Перенесённые upstream-тесты (точно)
```
go test -race -count=1 -tags integration ./internal/queue/... ./internal/worker/... ./internal/tasks/... \
  ./internal/maintenance/... ./internal/webhooks/... ./internal/consolidation/... ./internal/observations/... \
  ./internal/graphmaint/... ./cmd/hindsight-api/...
python -I tools/port/check_upstream_tsv.py docs/port/upstream-tests-phase4.tsv
```
Зелёное: все Go-тесты проходят под `-race`; в TSV у каждой тестовой функции файлов из задач P4.6–P4.24 есть статус;
`skip` — с причиной, и их доля по `test_worker.py` ≤ 25%, по `test_consolidation*.py` ≤ 15%.

### G4.4 TLC (точно, по таблице ожидаемых результатов)
```
tools/tla/run.sh --all --check-expected tla/expected.json        # G4-prod: --spec QueueTLA
```
Ограничения по умолчанию: `Workers = {w1, w2}`, `Tasks` = 3 (Q8 — 3 с родителем), `MaxRetries = 3`,
`MaxCrashes = 2`, `WebhookMax = 6` (в модели — 3 с той же логикой «≥ лимита → fail»), `Procs = 2`, `Fires = 2`,
`MaxTransientFailures = 2`, `MaxCancels = 1`, `MaxRetryOps = 1`; симметрия по `Workers` там, где id различны.
Неограниченные в Python пути (бесконечный backoff консолидации и defer append-конфликта/rate-limit, F4; цикл
Cancel/RetryOp `X→P→X`) ограничены **счётчиками внутри спецификации**: после исчерпания действие выключено. Никаких
`CONSTRAINT`/`VIEW` в конфигурациях с liveness — TLC проверяет liveness под ограничением состояния ненадёжно.
Liveness — с weak fairness всех не-crash действий и `◇□alive` (кроме Q5). В Q1 выключены `Shutdown/Release` и
`EngineTerminalThenRaise` (их эффекты — Q7 и Q6): по 07 §13 NoDoubleExecution нарушается через shutdown-drain.

| Конф. | Что меняется | Свойство | Ожидание | Основание |
|---|---|---|---|---|
| Q1 | базовая: различные id, рестарт разрешён; `Shutdown/Release` и `EngineTerminalThenRaise` выключены | NoDoubleExecution, KeySerial, BankSerial, CancelledStays, CancelledNeverClaimed, OwnedProcessing (I1), RetryBound (не-консолидация ≤ MaxRetries + crashes; вебхук ≤ 5 + crashes), AllowedTransitions (07 §6), Liveness | **все держатся** | 07 §13 |
| Q2 | отмена во время исполнения | KeySerialRunning, BankSerialRunning | **нарушается** (F2) | 07 §11 F2 |
| Q3 | retry-backoff у старшего пира | KeyFIFO (старший pending того же ключа стартует раньше) | **нарушается** (F3) | 07 §11 F3 |
| Q4 | два воркера с общим id | NoDoubleExecution | **нарушается** (F6) | 07 §11 F6 |
| Q5 | без рестарта упавшего воркера | Liveness | **нарушается** (F5) | 07 §11 F5 |
| Q6 | включено `EngineTerminalThenRaise` | AllowedTransitions | **нарушается** (механически всегда: действие недетерминированно; находка ли это — решает аудит достижимости P4.27q, статус `reachable/unreachable` идёт в deviations, а не в `expected.json`) | 07 §6 строка 14 |
| Q7 | shutdown-drain, задача в фазе terminal при Release | NoDoubleExecution | **нарушается** (подтвердить в P4.27) | 07 §13 «Properties» |
| Q8 | родитель + 2 ребёнка, cancel, crash до rollup, reconcile; без `GetStatusSelfHeal` и с ним (Hermes опрашивает статус, 12 §6.5) | NoStrandedParent (I9 в покое) | **нарушается** без self-heal (F11); с self-heal — результат TLC фиксируется в `expected.json` после репро P4.27q | 07 §11 F11; 12 §6.5 |
| Q9 | cron: 2 процесса, 1 модель, 2 срабатывания | CronNoConcurrent; CronOnePerFire | **держится**; **нарушается** (F7) | 07 §11 F7 |
| K1 | одна задача, scopes `{a}` и `{a,b}` параллельно, общее наблюдение | NoLostSource, ProofEqualsSources | **нарушается** NoLostSource; ProofEqualsSources держится | 06 §5.2 п.1 |
| K2 | как K1, `parallelism = 1` | NoLostSource | **держится** | 06 §5.3 |
| K3 | прод-форма: combined, несколько групп тегов с перекрытием ({a}, {a,b}), `parallelism = 4` (17 §1, §3.2) | NoLostSource | **нарушается** (как K1) | 06 §5.2 п.1; 17 §3.2 |
| K3s | один scope `shared` (Hermes-путь) | NoLostSource | **держится** | 06 §2.2 |
| K4 | две задачи одного банка через окно отмены (F2) | NoLostSource, NoDuplicateCreate | **нарушаются** | 06 §5.2 п.2 |
| K5 | `delete_document` против консолидации | NoDeadlock, NoDanglingSource, ProofEqualsSources | **держатся** | 06 §4.3; 11 §2.3, §5 |
| K5n | константы K5 (N4, найдено в P4.26) | NoOrphanStamp | **нарушается** (FC4-22) | 19 §N4 |
| K3d | K3 плюс один `delete_document` (N5, найдено в P4.26) | NoDanglingSource | **нарушается** (FC4-23) | 19 §N5 |
| K6 | вариант с исправлением (слияние под блокировкой) — только если пользователь выберет исправление (§8 В1) | NoLostSource в K1, K3 и K4 | **держится** | 06 §5.3 |

Зелёное: результат каждой конфигурации (`holds` или `violates:<Property>`) **точно** равен `tla/expected.json`;
TLC завершил обход (не по таймауту/памяти), каждая конфигурация ≤ 30 мин на 4 ядрах; для каждого `violates`
есть трасса в `out/tla/traces/`, строка в `docs/deviations.md` и статус P4.27 (Q — в G4-prod, K — в G4-full).
Если TLC нашёл нарушение, которого нет в таблице, это **новая находка**: записывается в
`docs/research/19-queue-findings.md`, воспроизводится на Python (репро добавляется в P4.27q/k) и только после
этого добавляется в `expected.json` (гейт не может «зеленеть» правкой ожиданий без репро). Для G4-prod
допустим статус `violates-unreproduced` только с явной подписью пользователя в `tla/expected.json`
(поле `signed_off`), чтобы новая находка не блокировала тень без задачи на её разбор.

### G4.5 Replay и дифференциальные сценарии (точно)
```
# базовый набор Q/M/W: записи против devstub (P4.1), без ключей
hsrun compare --a python --b go --profile exact-queue --mode replay --python-control 2 \
  --scenarios corpus/phase4/{queue,maintenance,webhooks} \
  --fixtures recordings/phase4/qmw --webhook-sink hswebhook
# Q13: резервные пулы и уровни приоритета
hsrun compare … --profile exact-queue-pools --scenarios corpus/phase4/queue/Q13.yaml \
  --fixtures recordings/phase4/qmw
# C01–C15 и набор «+consolidation»: записи P4.3 (recordings/phase4/consolidation и recordings/phase4/plus)
hsrun compare --a python --b go --profile exact-queue-consol --mode replay --python-control 2 \
  --scenarios corpus/phase4/{consolidation,plus-consolidation} \
  --fixtures recordings --webhook-sink hswebhook   # recordings/phase4/{consolidation,plus} по corpus: сценария
```
Режим по наборам: все наборы — `replay`; сбои и барьеры P4.2 накладываются поверх записей; встроенный MockLLM в
G4.5 не используется. Зелёное, по каждому сценарию:
1. `misses.jsonl` пуст;
2. мультимножество `(endpoint, key)` по шагам у Go равно Python (включая re-ask и dedup-запросы);
3. дифф `hsdump` пуст по политике фазы 2 (G2.4, таблица) плюс: `observation_history` — exact (ключи `content` как
   множество, значения точно); `async_operations` — exact, но порядок захвата внутри групп равного `created_at`
   — как множество (DV4-3); `error_message` и `result_metadata.last_retry_error` — до первого
   `"\n\nTraceback:\n"` точно (DV4-1), включая текст сообщений библиотек по таблице форматов P4.4 (DV4-2);
   `result_metadata.document_events[*].created_at` и `progress.at` — относительно T0 (часы стенда);
4. журналы `hswebhook` Go и Python: побайтно равны метод, путь, query, тело и подписи v1/v2 (при замороженных
   часах); упорядоченный список прикладных заголовков равен (имена без учёта регистра, значения точно);
   транспортные `Host`, `User-Agent`, `Accept`, `Accept-Encoding`, `Content-Length` исключены (DV4-14); порт
   `hswebhook` фиксирован профилем;
5. нормализованные HTTP-ответы равны (14 §8.4);
6. контроль: два Python-прогона дают тот же дамп; нестабильный на Python сценарий валит гейт.

### G4.6 Инварианты БД (точно, пустой результат)
`hsrun invariants --sql harness/sql/invariants/phase4.sql` после каждого шага G4.5, после G4.8 и G4.9. Набор:
G2.5 фазы 2; I1–I9 (07 §12; I3/I4 — снимки, в стрессе сэмплируются); наблюдения (06 §4.3): `proof_count =
count(DISTINCT source_memory_ids)`, нет дублей источников, источники существуют, в том же банке и не
observation, нет наблюдений без источников (`cardinality(source_memory_ids) > 0`, 06 §11 п.3), история только у
живых наблюдений, ≤ 50 записей истории на наблюдение; `_status_log` ⊆ допустимых переходов 07 §6. Кандидат «каждый источник наблюдения проштампован» — `verify-first`: сначала на Python-дампах
всех сценариев; если Python его нарушает (`_fold_deleted_evidence`, 06 §4.3) — информационный, со строкой в
deviations.

### G4.7 System-tests (точно, как множество)
```
HINDSIGHT_SYSTEST_SERVER_CMD="… hindsight-api serve" HINDSIGHT_SYSTEST_WORKER_CMD="… hindsight-api worker" \
  scripts/gates/systest.sh --env-patch harness/systest/env-phase4.patch \
  --list harness/systest/phase4-prod.txt --runs 3     # G4-full: phase4-full.txt
```
Окружение — по предусловию 8: `RERANKER_PROVIDER=rrf` для обеих сторон, базовая линия Python
`systest-phase4.json` перезаписана на том же окружении (DV4-15); если пользователь выберет перенос реранкера
(§8 В7), патч окружения снимается и сравнение идёт с `systest.json` P0.18.
- `phase4-prod.txt`: `test_20_consolidation` (6), `test_21_consolidation_failure` (6),
  `test_22_consolidation_safety_nets` (8), `test_22_observation_merge` (4), `test_23_contradiction` (3),
  `test_25_observation_lifecycle` (5), `test_25b_document_history` (1), `test_25c_consolidation_answer_per_fact` (2),
  `test_26_trigger_consolidation` (4), `test_27_observations_in_recall` (5), `test_28_consolidation_serialisation` (4),
  `test_60_async_operations` (7), `test_62_operation_failures` (4), `test_19_append_contention` (1),
  `test_100_rollout_hands_back_work` (1), `test_65_provider_outages` (6) — 67 тестов; плюс серверный вариант
  `worker_retry` (`WORKER_MAX_RETRIES=2`, `WORKER_TASK_RETRY_BACKOFF_SECONDS=1`): `test_115_retried_replace…`,
  `test_116_a_blocked_retain_fails_once`, `test_65_provider_auth_rejection` (13 §1.4).
- `phase4-full.txt` добавляет: `test_24_observation_scopes` (10), `test_24_observation_scope_globs` (3),
  `test_29_consolidation_strategies` (11), `test_45_tag_groups` (6), `test_64_webhooks` (8),
  `test_102_observation_tree_shows_what_each_scope_learned`.
- Skip: `test_22_consolidation_triage` (decision model, D9), `test_64b` и 30–33 (фаза 5).

Зелёное: множество тестов, прошедших на Go **во всех 3 прогонах**, ⊇ множества тестов, прошедших на Python во всех
3 прогонах базовой линии (`systest-phase4.json`, P4.30; см. выше); тест, нестабильный и на Python, не гейтит, но его доля успехов
на Go ≥ доли на Python; каждый skip — строка deviations. Прогоны идут с хуком `HINDSIGHT_SYSTEST_INVARIANTS_CMD`
(P0.18): набор `always` после каждого теста, нарушений у Go нет там, где их нет у Python (бриф, уровень 6).

### G4.8 Стресс смешанного парка (только G4-full; статистика + точные инварианты)
```
for s in 1 2 3; do hsstress run --go-workers 3 --py-workers 1 --tasks 1000 --kills 10 --seed $s --out out/stress/mix-$s; done
for s in 1 2 3; do hsstress run --go-workers 0 --py-workers 4 --tasks 1000 --kills 10 --seed $s --out out/stress/py-$s; done
hsstress verify out/stress
```
Зелёное для каждого смешанного прогона:
1. сэмплер (каждые 100 ms): 0 строк I1–I5 за весь прогон; I6–I9 — 0 после покоя;
2. `_status_log` ⊆ допустимых переходов;
3. покой ≤ 10 мин после последнего рестарта: нет строк `processing` и нет `pending` с `next_retry_at IS NULL OR
   ≤ now()` (припаркованные с будущим `next_retry_at` — ретраи вебхуков до 18 000 s, backoff консолидации до
   1 800 s — допустимы и считаются), кроме строк, объяснённых подтверждёнными находками (F11); их число ≤
   максимума по контрольным Python-прогонам;
4. нет двойного исполнения: в `_exec_log` (Go — сборка с тегом `hsstress`; Python — `sitecustomize.py`
   стенда, обёртка `MemoryEngine.execute_task`, харнес-патч RP4-1) нет пересекающихся интервалов исполнения
   одной `operation_id` на разных воркерах;
5. по документам (точное мультимножество фактов между прогонами невозможно: состав fold зависит от того, какие
   append ждут в момент захвата, 07 §3.7, F3 переставляет append при ретраях, а MockLLM зависит от байтов
   склеенного запроса, 08 §7): содержимое каждого принятого append-элемента входит в итоговый текст документа
   ровно один раз; у каждого завершённого retain есть хотя бы одна world/experience-единица; у одиночных
   (не-append) документов мультимножество `(document label, fact_type, text)` точно равно контрольному прогону
   с тем же seed;
6. ни одного вида нарушения, которого нет в контрольных Python-прогонах (нарушения в контроле — находки
   оригинала, записываются, Go не валят).

### G4.9 Прод-режим (статистически)
```
hsrun compare --a python --b go --profile prod --env HINDSIGHT_API_LLM_PROVIDER=mock --embeddings synthetic \
  --repeat 5 --scenarios corpus/phase4/consolidation --metrics out/prod4/metrics.json
```
Набор обязательно включает C15 (seed-форма: combined, перекрывающиеся группы тегов, параллелизм 4 — прод-форма
17 §3.2).
Профиль `prod`: параллелизм консолидации 4, `WORKER_MAX_SLOTS=10`, резерв консолидации 2, реальные часы,
HNSW включён. Replay здесь не используется: при параллельных группах тело запроса зависит от наблюдений,
записанных соседними группами (06 §5.2), поэтому MockLLM. Зелёное: все операции терминальны; у всех не-failed
фактов `consolidated_at` задан; число наблюдений у Go в [min, max] пяти Python-прогонов, расширенном на допуск
P0.24 (`min − 0.05` относительно); инварианты G4.6 пусты.

### G4.10 Приватный корпус и familyclaw (MAC-ONLY)
```
hsrun compare … --scenarios corpus/private/family --fixtures recordings/private/family/phase4   # как G4.5
hsrun invariants --readonly --ssh familyclaw --sql harness/sql/invariants/phase4-prod.sql            # только чтение
```
`phase4-prod.sql` — прод-безопасное подмножество `phase4.sql`: без `_status_log` (триггер есть только в тестовой
БД, 07 §12) и без проверок, требующих таблиц стенда. Зелёное: G4.5 и G4.6 на копии `family`; на живой БД
familyclaw (read-only, как 17 §3.7) — 0 строк по всем инвариантам подмножества, кроме self-link (17 F4, FC-1
фазы 0).

## 6. Отклонения, которые фаза ожидает записать

Каждая строка появляется в `docs/deviations.md` до того, как гейт её принимает (D12).

### 6.1 Отклонения порта

| # | Оригинал | Go | Причина | Чем закреплено |
|---|---|---|---|---|
| DV4-1 | `_mark_operation_failed` пишет `msg + "\n\nTraceback:\n" + traceback` (10 §6) | тот же префикс, вместо трейсбека — строка `"(traceback unavailable)"` | Python-трейсбек невоспроизводим (07 F9, 10 §14 п.3) | G4.5 п.3 |
| DV4-2 | `format_task_error` = `"<PythonClass>: msg"`, где `msg` — текст библиотек (openai `Error code: 500 - {…}` с Python-repr тела, pydantic, asyncpg) | имя класса и шаблон `msg` по таблице форматов `testdata/errors/class_map.tsv` (P4.4); неизвестная ошибка Go → имя ближайшего Python-класса из таблицы, иначе `"Exception"`, `msg` — текст Go | имена классов и тексты видны в API и `last_retry_error` (10 §5.4, 07 §4.4) | P4.4 матрица и golden `str(e)` |
| DV4-3 | порядок захвата при равном `created_at` = план/heap Postgres (F10) | тот же SQL; стенд сравнивает такой порядок как множество | ничьи без тайбрейка (07 §11 F10) | G4.5 п.3 |
| DV4-4 | croniter 7.0.0 принимает весь свой синтаксис | подмножество (§4 P4.13); выражения с `InSubset=false` → `is_valid=false` → 422 на создании MM | объём croniter не нужен проду (0 MM, 17 §3.1) | G4.2, отчёт `cron-outside.json` |
| DV4-5 | `ipaddress` текущего интерпретатора | таблицы зашиты по Python 3.12.3 (прод) | версия меняет `is_private`/`is_reserved` (07 §9, 17 §2) | G4.2 |
| DV4-6 | `loop_watchdog`, `daemon`, `operation_runs` | не портируются | нет наблюдаемого эффекта в БД/API (07 §10) | — |
| DV4-7 | attachment sweep в планировщике | no-op | вложения отложены (D9) | P4.12 |
| DV4-8 | `asyncio.CancelledError` при отмене соседей не пишет ничего (07 §4.3) | отмена `context` с тем же правилом «ничего не пишем» | модель конкурентности Go | P4.22a тесты |
| DV4-9 | сообщения pydantic в re-ask консолидации | таблица форм ошибок pydantic 2.14.4; неизвестная форма → общий текст и лог | pydantic не портируется (06 §12 R3) | P4.18 |
| DV4-10 | jitter `random.uniform` (defer, старт планировщика) | инъекция RNG; в exact-профиле 0 | детерминизм (07 §14 «Design rules») | P4.4 |
| DV4-11 | `hindsight-worker` — отдельная консольная команда | подкоманда `worker` того же бинаря | 07 §17 | P4.11 |
| DV4-12 | дерево наблюдений на numpy float | порядок суммирования numpy вручную; если байты не сходятся — допуск только на ключах `round(…,9)` | float-суммы (06 §4.4) | P4.24 |
| DV4-13 | тип `refresh_mental_model` до фазы 5 | известен диспетчеру, исполнение — ошибка «not implemented in phase 4» | без него строки удалялись бы как неизвестный тип (10 §5.2) | снимается в фазе 5 |
| DV4-14 | доставка вебхука через aiohttp: прикладные заголовки в порядке dict, исходный регистр, `User-Agent: Python/3.12 aiohttp/…`, `Accept: */*`, `Accept-Encoding: gzip, deflate` | `net/http`: `Host` и `User-Agent` первыми, остальные ключи отсортированы, имена канонизированы, свои транспортные заголовки | писать свой HTTP/1.1-писатель ради порядка байтов заголовков нецелесообразно; получатели не зависят от порядка | G4.5 п.4, P4.15 |
| DV4-15 | system-tests в своём окружении: реранкер `siliconflow`, typesafe decision model | G4.7 на `RERANKER_PROVIDER=rrf` для обеих сторон, базовая линия Python перезаписана | реранкер — фаза 5 (фаза 3, Q5), typesafe — D9 | G4.7, предусловие 8 |
| DV4-16 | store backpressure (маркеры `fold behind`, `writes are shed`, …) от внешнего стора | ветка портирована, но end-to-end на pgvector не проверяется: настоящий источник маркеров — защита re-embed, а её движок классифицирует как смену модели раньше (memory_engine.py:5376–5392) | недостижимо в сохранённом объёме | G4.2 фазз, unit-тест P4.4 |

### 6.2 Патчи референса и стенда (D5, только харнес)

| # | Что | Последствие для прода |
|---|---|---|
| RP4-1 | `sitecustomize.py` стенда стресс-теста оборачивает `MemoryEngine.execute_task` записью в `_exec_log` | нет: только стенд G4.8 |
| RP4-3 | `system-tests` на окружении `env-phase4.patch` (`RERANKER_PROVIDER=rrf`) | нет: только G4.7 (DV4-15) |
| RP4-2 | (если P4.1/P4.3 покажут нестабильность) `find_unconsolidated` и сортировка `_fetch_unconsolidated_rows` без id-тайбрейка дают разный порядок при > `limit` фактов с равным `created_at` | **не** добавлять `ORDER BY …, id`: `id` — случайный uuid4, порядок станет зависеть от прогона; вместо этого Go вставляет факты в том же порядке, что Python (фаза 2), и heap-порядок совпадает (14 §4.1 #6); патч — только если и это не держит |

### 6.3 Кандидаты на исправление (D12: по умолчанию повторяем, список пользователю)

| # | Поведение оригинала | Видно где | Рекомендация |
|---|---|---|---|
| FC4-1 (F1) | заблокированный URL вебхука ретраится 4 раза по 60 s вопреки комментарию | P4.15 тест | повторить (безвредно) |
| FC4-2 (F2) | отмена `processing` освобождает слот ключа/банка, пока задача ещё работает → два писателя на документ/банк | TLC Q2, K4; репро P4.27 | исправить после решения пользователя (§8 В1) |
| FC4-3 (F3) | retry-backoff старшего пира пропускает вперёд младшего (порядок append нарушается) | TLC Q3 | повторить, задокументировать |
| FC4-4 (F4) | консолидация ретраится бесконечно, «failed»-вебхук на каждом ретрае | P4.4 | повторить |
| FC4-5 (F5) | нет reclaim чужих зависших захватов | TLC Q5 | повторить (на familyclaw id стабилен) |
| FC4-6 (F6) | общий hostname-id у двух процессов → двойное исполнение | TLC Q4 | повторить (на familyclaw один процесс, 07 §0) |
| FC4-7 (F7) | `refresh_cron` может выполниться дважды за одно срабатывание | TLC Q9 | повторить |
| FC4-8 (F8) | встроенный поллер игнорирует `WORKER_MAX_RETRIES` при recovery | P4.8 | повторить (прод-конфигурация) |
| FC4-9 (F11) | reconcile считает cancelled-ребёнка живым → родитель навсегда `pending`; `GET` статуса операции может «самоизлечить» родителя записью (12 §6.5), а Hermes статус опрашивает | TLC Q8 (с и без `GetStatusSelfHeal`) | исправить только если репро подтвердит (07 §17); влияние на Hermes — по результату Q8 с self-heal |
| FC4-10 (F12) | доставка заменяет `result_metadata` целиком | P4.15 | повторить |
| FC4-11 | потеря источника наблюдения при перекрывающихся scopes или группах тегов в режиме combined (06 §5.2) — в проде достижимо: факты без `observation_scopes` с наборами тегов `builtin-memory:*`/`seed:*`, параллелизм 4 (17 §3.2) | TLC K1, K3; репро P4.27k; C15 | исправить в Go слиянием под блокировкой (K6) — эквивалентно в exact-режиме, в проде убирает потерю источника; ждёт решения (§8 В1, В6) |
| FC4-12 | `observation_history` читает глобальный флаг вместо банковского (06 §4.2, R6) | P4.21 | повторить |
| FC4-13 | `_upgrade_queued_refresh_to_full` — read-modify-write без блокировки (12 §6.4) | фаза 5 | повторить |
| FC4-14 | секрет подписи вебхука лежит в `task_payload` строки `webhook_delivery` открытым текстом и отдаётся любому читателю банка через `GET …/operations/{id}?include_payload=true` (deliveries-API его не показывает) | P4.16 корпус | повторить (в проде вебхуков нет, 17 §3.1); при включении вебхуков — исправить маскировкой `secret` в ответе (решение пользователя, README §4 в.7) |

### 6.4 Харнес

| # | На стенде | Причина |
|---|---|---|
| H4-1 | планировщик тикает только при старте; сценарии «двигают часы и перезапускают сервер» | тики по монотонным часам недетерминированы (14 §9) |
| H4-2 | `exact-queue{,-consol,-pools}.env`: 1 слот без резерва (резерв и уровни — только `-pools`, 3 слота, сравнение как множество), `WEBHOOK_ALLOWED_HOSTS=127.0.0.1`, параллелизм консолидации 1, автоконсолидация выключена в базовом профиле, ретраи 3 с backoff 60 s и явным сдвигом часов | детерминизм + покрытие ретраев; Go до P4.23 не исполняет консолидацию |
| H4-3 | прод-режим консолидации сравнивается на MockLLM, не на replay | тело запроса зависит от параллельных групп (G4.9) |
| H4-4 | шаг `wait_until_parked` вместо тишины фазы 0 там, где остаются строки с будущим `next_retry_at`; барьеры `hold/release` в `hsreplay` для чередований | тишина фазы 0 для таких сценариев недостижима (14 §7.7), `delay` по реальному времени недетерминирован |
| H4-5 | Q/M/W базового набора записываются против скриптового `harness/devstub` (как P2.34b), а не против OpenRouter | сбои инъецируются только в прокси; MockLLM прокси не вызывает |

## 7. Риски и запасные пути

| # | Риск | Уровень | Признак | Запасной путь |
|---|---|---|---|---|
| R1 | Байты запроса консолидации: алиасы F/O, четыре режима JSON, `closest existing observations`, текст ошибок pydantic в re-ask (06 §3.1, §12 R3; 09 §2.2) | высокий | промахи replay на C-сценариях | golden-рендеры P0.11 до LLM-слоя (P4.18 раньше P4.20); таблица ошибок pydantic из прод-venv; неизвестная форма ошибки валит тест, а не уходит в общий текст молча |
| R2 | Ничьи порядка: захват при равном `created_at` (F10), `find_unconsolidated ORDER BY created_at` при массовой вставке фактов в одной транзакции, siblings родителя без `ORDER BY` + `Counter.most_common` (10 §13 a) | высокий | дамп или запросы различаются только порядком | одинаковый SQL и одинаковый порядок вставки (фаза 2); 1 слот; сравнение как множество внутри групп ничьих (DV4-3); RP4-2 — только если не хватит |
| R3 | Recall-зависимость: консолидация читает recall (`interleave`, `recall_unified`, источник-факты); промах в фазе 3 даёт иной пул наблюдений | средний | различия в `O1..Om` промпта | трек C стартует только после вехи M3a (внутренний recall API фазы 3, §2 п.7); C-сценарии с одним фактом и пустым пулом идут первыми, отделяя ошибки recall от ошибок консолидации |
| R4 | Взрыв состояний TLC (2 воркера × 3 задачи × 2 краша × cron) | средний | конфигурация > 30 мин | симметрия, раздельные конфигурации на свойство, абстракция `ready[t]` вместо часов; если мало — Apalache для safety-свойств или уменьшение `Tasks` до 2 с отдельной конфигурацией на каждый тип |
| R5 | Python и Go на одной БД: ключи payload (`_retry_count`, `_fold_members`, счётчики defer), формы `result_metadata`, `worker_id` (07 §15 HIGH RISK) | средний | G4.8 п.5–6 | `task_payload` и `result_metadata` пишутся pyjson в порядке ключей Python; тест «строка, записанная Go, исполняется Python-воркером и наоборот» в P4.31 до полного стресса |
| R6 | Замороженное время и потолки: под libfaketime `next_retry_at` не наступает, wall-ceilings не срабатывают, `statement_timeout` не работает (14 §6.2) | средний | сценарий висит | шаги `advance_clock`/`advance_clock_past_retry` фазы 0 после `wait_until_parked` (H4-4); wall-timeout проверяется на виртуальных часах Go и одном сценарии с реальным временем (Q10, коротким потолком) |
| R7 | Временно-чувствительные system-tests (ожидание кратных poll interval, 13 §11 «low») под более быстрым Go-воркером | низкий | flaky на Go, стабильно на Python | 3 прогона, правило G4.7 для нестабильных; разбор каждого flaky с записью |
| R8 | Тень фазы 6 на прод-БД запустит Go-поллер, который начнёт забирать прод-задачи | высокий (для фазы 6) | — | тень только на копии БД или с `WORKER_ENABLED=false`; зафиксировать в плане фазы 6 (§8 В3) |
| R9 | Объём: перенос ≈ 600 upstream-тестов вручную | средний | P4.10b/P4.22b больше 2.5 и 2 дней | задачи уже разделены (триаж + пакеты); TSV-статусы позволяют брать сначала тесты с наблюдаемым эффектом в БД; дубли покрытия помечаются `covered-by` |

## 8. Вопросы к пользователю

Только те, что меняют работу; до ответа план идёт по умолчаниям (в скобках).

- **В1. Кандидаты на исправление FC4-2 (отмена освобождает слот, F2) и FC4-11 (потеря источника наблюдения).**
  Повторять как в Python или исправить в Go? (По умолчанию повторяем, D12.) Исправление FC4-11 эквивалентно в
  exact-режиме; в проде гонка достижима для фактов без `observation_scopes` с перекрывающимися группами тегов
  (17 §3.2, K3), Hermes-путь (`shared`) её не задевает. FC4-2 меняет видимое поведение отмены (cancelled-строка
  держит слот, пока задача не дошла до контрольной точки). Ответ добавляет K6 в TLC и ≈ 0.5 дня на каждое.
- **В2. Будут ли Python и Go когда-либо одновременно работать на одной БД?** Если откат — это «остановить Go,
  запустить Python» без одновременной работы, стресс смешанного парка (P4.31, 2 дня) сводится к тесту
  последовательной передачи БД (0.5 дня). (По умолчанию — делаем полный стресс: бриф требует «mixed fleet».)
- **В3. Тень фазы 6 — на копии БД?** Если тень должна читать прод-БД, Go обязан стартовать без поллера и
  планировщика (`WORKER_ENABLED=false`, все maintenance-интервалы выключены), и это нужно проверить в фазе 4.
  (По умолчанию — копия.)
- **В4. Вебхуки и `url_guard`.** В проде вебхуков нет (17 §3.1). Оставить их в фазе 4 (G4-full, ≈ 4.5 дня) или
  перенести в «позже» вместе с transfer? (По умолчанию — фаза 4, G4-full: system-test 64 и MCP-инструменты
  вебхуков фазы 5 их требуют.)
- **В5. Подмножество croniter (DV4-4)** приемлемо? Mental models в проде нет; Hermes их не создаёт.
  (По умолчанию — подмножество; полное соответствие croniter — ещё ≈ 1.5 дня.)
- **В6. Будут ли в прод-банк и дальше приходить факты без `observation_scopes`** (сид, импорт, другие клиенты
  кроме Hermes)? 38 из 43 world-единиц прода — такие, с тегами `builtin-memory:*`/`seed:*` (17 §3.2). Если да —
  гонка FC4-11 остаётся прод-риском и исправление (В1) стоит делать сразу; если нет — она касается только
  исторических данных. (По умолчанию — «да»: C15 и K3 входят в G4-prod.)
- **В7. Реранкер для system-tests (предусловие 8).** Перенести Cohere-совместимый реранкер и приём typesafe-конфига
  в фазу 4 (+≈ 1 агент-день; тогда G4.7 сравнивается с исходной базовой линией) или гонять G4.7 на окружении с
  `RERANKER_PROVIDER=rrf` (DV4-15)? (По умолчанию — изменённое окружение.)

## 9. Стартовый промпт для автономной сессии этой фазы

```
Ты продолжаешь порт Hindsight 1.3.0 на Go в репозитории github.com/nkopylov/hindsight-go-port.
Работай по docs/plan/phase-4-queue-consolidation.md. Прочитай §1–§5 целиком, затем docs/research/07, 06 §2–§5,
10 §5–§7, 16 §2, §5–§6, 17. Начни с P4.0 и P4.2, дальше по зависимостям; треки Q, S, W, M можно вести
параллельно на базовом профиле exact-queue (автоконсолидация выключена), их набор «+consolidation» — после P4.23;
трек C от P4.20 — только после закрытия фазы 3 (или её внутреннего API recall).
Правила: TLA+-модель пишется с Python-кода, каждое действие ссылается на file:line; ожидания в tla/expected.json
не меняются без Python-репро. Все SQL — строка в строку с Python (golden). Часы и RNG — только через инъекцию.
Сортировки стабильные. Любое расхождение принимается гейтом только после строки в docs/deviations.md.
Кандидаты на исправление повторяем как в Python, пока пользователь не решил иначе (§8 В1).
Фаза закрыта, когда scripts/gates/phase4.sh --full зелёный два прогона подряд. В конце: отчёт (гейты G4.1–G4.10,
итог TLC и репро, расход токенов на запись) и остановка.
```

## Приложение A. Решения к пересмотру (Decisions to revisit)

1. **D10 — две ступени ворот.** Фаза 4 вносит в прод-путь только консолидацию, очередь и retention/reconcile; G4-prod
   (≈ 46 агент-дней) достаточно, чтобы тень фазы 6 стартовала до вебхуков, cron и стресса. Предлагаю закрепить в
   общем плане: тень открывают G2-prod + G3 + G4-prod + G5-prod, а G4-full может идти параллельно тени.
   *Принято в README (общий план):* тень открывают G2-prod + M3a + G4-prod + веха 5A (phase-6 §2); G4-full, M3b и
   5B/5C идут параллельно тени.
2. **D12 для FC4-11 (потеря источника).** Рекомендую исправлять сразу: в exact-режиме снимок равен строке под
   блокировкой, поэтому replay-гейт не меняется, а в проде ветка достижима для фактов без `observation_scopes` с
   перекрывающимися группами тегов при параллелизме 4 (17 §3.2; K3). Повторение оригинала здесь сохраняет только
   ошибку данных, причём на прод-форме данных. Решение — за пользователем (В1, В6).
3. **D5 «id-тайбрейк на LIMIT-запросах»** — не подходит для `find_unconsolidated` и захвата очереди: `id` там —
   случайный uuid4 (14 §3), тайбрейк по нему сделает порядок зависящим от прогона, тогда как heap-порядок при
   одинаковой последовательности вставок стабилен (14 §4.1 #6). Для этих запросов — без патча (RP4-2).
4. **D11 — TLC в облаке.** Нужны Java 17+ и `tla2tools.jar`; если в песочнице нет доступа к загрузке, jar
   коммитится в `tools/tla/` (MIT-лицензия TLA+ tools это позволяет) — проверить политику репозитория на
   бинарные файлы.
5. **Перенос upstream-тестов как гейт.** 07 §15 п.3 предлагает перенести все тестовые файлы области; это ≈ 600
   функций (13 §7, «By subsystem»: 475 + 474 на очередь/консолидацию с пересечениями). Предлагаю гейтить долю skip
   (G4.3), а не 100% переноса: многие тесты проверяют внутренности asyncio без эффекта в БД.
6. **Оценка исходного документа (1 неделя)** занижена ≈ в 4 раза по объёму (§3.1). Если календарь важнее полноты,
   первым кандидатом на перенос в «позже» являются вебхуки (В4) и дерево наблюдений (−6 агент-дней).

## Ревью: принятые и отклонённые замечания

Номера РВ-1…РВ-17 — порядок замечаний состязательного ревью (2026-12-03). Каждое сверено с заметками и кодом
`reference/`.

| # | Замечание | Решение | Причина (одна строка) |
|---|---|---|---|
| РВ-1 | `exact-queue.env`: резерв консолидации 2 при одном слоте, нет `WEBHOOK_ALLOWED_HOSTS` | **принято частично** | Блокер старта не подтвердился: профиль наследует `exact.env` фазы 0, где уже стоит `WORKER_CONSOLIDATION_RESERVED_SLOTS=0` (правка фазы 0 не нужна). Приняты явное повторение обеих переменных, `WEBHOOK_ALLOWED_HOSTS`, профиль `-pools` и стартовая проба в P4.1. |
| РВ-2 | автоконсолидация в профиле ломает Q/M/W на Go до P4.23 | принято | Go до P4.23 не ставит и не исполняет консолидацию (P4.23 включает пост-retain постановку); базовый профиль с выключенной автоконсолидацией, набор «+consolidation» — после P4.23, оценки пересчитаны. |
| РВ-3 | `--mode mock` не даёт LLM-сбоев; P4.1 без P4.2; Q/M/W без фикстур в G4.5 | принято | MockLLM в процессе, прокси не вызывается; Q/M/W записываются против скриптового devstub (как P2.34b), P4.1 зависит от P4.2, у G4.5 явный режим и фикстуры на каждый набор. |
| РВ-4 | store backpressure и append conflict прокси не воспроизводит | принято | memory_engine.py:5376–5392 и orchestrator.py:2114/3042 подтверждают; добавлены барьеры `hold/release`, backpressure — фазз и unit-тест (DV4-16). |
| РВ-5 | прод консолидирует не только в одном scope `shared` | принято | 17 §3.2: scope у 5 из 43 world-единиц, факты с тегами `builtin-memory:*`/`seed:*`; добавлены C15, K3 (прод-форма) и K3s, исправлены §1, В1, A.2, вопрос В6. |
| РВ-6 | побайтные заголовки вебхуков недостижимы на `net/http` | принято | `net/http` сортирует и канонизирует заголовки; гейт сравнивает прикладные заголовки по порядку, транспортные исключены (DV4-14), порт `hswebhook` фиксирован. |
| РВ-7 | ожидания TLC для Q1/Q6, liveness под `CONSTRAINT`, список cfg | принято | Счётчики ограниченных сбоев внутри спецификации, Q1 без Shutdown/EngineTerminalThenRaise, Q6 «нарушается» с аудитом достижимости, cfg Q1–Q9. |
| РВ-8 | G4.8 п.3 и п.5 невыполнимы | принято | Состав fold и ретраи по реальным часам делают точное мультимножество и «все строки терминальны» недостижимыми; заменено на свойства по документам и покой без claimable-строк. |
| РВ-9 | тишина фазы 0 запрещает сдвиг часов при припаркованных строках; имя шага | принято | 14 §7.7 и P0.8 подтверждают; добавлен `wait_until_parked`, имена шагов фазы 0 (`advance_clock`, `advance_clock_past_retry`). |
| РВ-10 | окружение system-tests требует siliconflow-реранкер и typesafe | принято | 13 §1.2 и Q5 фазы 3 подтверждают; предусловие 8, DV4-15, RP4-3, вопрос В7. |
| РВ-11 | M03 нельзя создать маршрутами MM; фиксированный `outside_subset.txt` не механичен | принято | http.py:6556–6569 ставит refresh сразу; M03 засевается SQL, гейт cron — общий предикат `InSubset`. |
| РВ-12 | проверки P4.20/P4.21 требуют P4.22/P4.23 и P4.3 | принято | Добавлен in-process драйвер пакета (Python + Go) на снимках БД, P4.20 зависит от P4.3 и P4.19, сквозной replay — в P4.29. |
| РВ-13 | `error_message` содержит текст библиотек, не только имя класса | принято | 07 §4.4 и 10 §5.4: `str(e)` и `last_retry_error` сравниваются точно; таблица форматов сообщений с `pyfmt.Repr` (P4.4, DV4-2). |
| РВ-14 | G4-prod без репро P4.27 и без `phase4.sh --prod` | принято | P4.27 разделён на P4.27q (в G4-prod) и P4.27k; `--prod` с явным списком целей; `violates-unreproduced` только с подписью пользователя. |
| РВ-15 | пропуски: кэш статистики, «нет наблюдений без источников», `memory_defense.triggered`, self-heal статуса, `_status_log` на familyclaw | принято | Инвалидация кэша и тест при TTL>0 в P4.22a, инвариант в G4.6, событие в P4.15/W, `GetStatusSelfHeal` в Q8, `phase4-prod.sql` для G4.10. |
| РВ-16 | P4.10 и P4.22 не помещаются в одну сессию | принято | Разделены на P4.10a/b и P4.22a/b (+3 агент-дня; на критическом пути +0 — P4.22b идёт параллельно). |
| РВ-17 | re-ask не видит невалидный JSON; фазз по «случайным невалидным ответам» | принято | 06 §3.1: JSONDecodeError → fail fast; фазз сужен до валидного JSON, нарушающего схему, с проверкой lax-коэрсий; `json_invalid` убран. |

Итог: 16 приняты, 1 принято частично (блокерная часть РВ-1 отклонена), 0 отклонены полностью. Оценка после ревью:
≈ 59 агент-дней (было 52), критический путь ≈ 19 агент-дней (было 17), при трёх сессиях ≈ 20–21 рабочий день;
G4-prod ≈ 46 агент-дней; Go ≈ 9 400 строк production, ≈ 5 800 тестов, ≈ 800 TLA+, ≈ 2 000 инструментов стенда.
