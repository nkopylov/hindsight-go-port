# Фаза 3 — Recall (Hindsight 1.3.0 → Go)

Статус: план планировщика, 2026-12-03. Вход: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12), inputs/research-digest.md, заметки
`docs/research/01–17`. Ссылки вида `05 §3.3` означают `docs/research/05-recall-search.md`, раздел 3.3;
`17 F6` — факт F6 из `docs/research/17-prod-facts.md`.

## 1. Цель и граница фазы

Цель: Go-сервер отвечает на `POST /v1/default/banks/{bank_id}/memories/recall` так же, как Python 1.3.0:
на одном и том же снапшоте БД и одних и тех же эмбеддингах запроса — тот же список фактов в том же порядке,
те же оценки (допуск 1e-9), тот же JSON ответа, и тот же текст SQL, отправленный в Postgres. Recall — часть
прод-пути Hermes 1.2.4 (D10; 15 §6 строка 6), а его внутренний API нужен консолидации (фаза 4) и reflect
(фаза 5) (05 §1).

Прод-конфигурация, которую фаза обязана воспроизвести в первую очередь (17 §1, §3.3; 05 §0):
`types=[observation, world]`, `budget=mid` (thinking budget 300), `max_tokens=4096`,
`include={entities:null, chunks:null, source_facts:null}` (сущности выключены явным `null`, 01 §5),
BM25 выключен (`ENABLE_TEXT_SEARCH=false` убирает BM25-ветки из SQL и сдвигает нумерацию параметров, 05 §3.1),
реранкер выключен через `ENABLE_RERANKING=false` при `RERANKER_PROVIDER=flashrank` (журнал: `Reranking
[rrf-passthrough]`, 17 §1), то есть итоговый порядок = RRF по {semantic, graph, temporal} → оценка из ранга
`1 - 0.9·i/(n-1)` × бусты recency/temporal/proof → стабильная сортировка → бюджет токенов (05 §0, §5.3).

### 1.1 Входит

| Блок | Что именно | Заметки |
|---|---|---|
| Вход recall | `recall_async`: `sanitize_text`, обрезка запроса до 500 токенов, умолчание/валидация `types`, разрешение thinking budget (fixed 100/300/1000, adaptive с банковским округлением), `reranker_max_candidates`, флаги банка, `reranking` → `rrf` при выключенном реранкере, семафор, 3 повтора при ошибках соединения, 404 на несуществующий банк, повторная проверка удаления банка на пустом результате | 05 §2; 11 §2.2 |
| Арм semantic (+BM25) | SQL `UNION ALL` по типам фактов с инлайном `fact_type` и `min_similarity` (Python `str(float)`), BM25 native (`ts_rank_cd`, `to_tsquery('english')`, обёртка порога), `tokenize_query` (Unicode `\w`), IDF-отбор термов через `pg_stats`, группировка строк по `source`, graph seeds | 05 §3.1; 16 §7 (`retrieval.py`) |
| Арм temporal | пул 60 по окну, выбор с покрытием 10/8 корзин, близость по времени с арифметикой `timedelta` в микросекундах, BFS-распространение по связям с бустами причинности и затуханием 0.7 | 05 §3.2 |
| Арм graph | `LinkExpansionRetriever`: combined CTE (entity/semantic/causal) для world/experience, fused CTE для observation, фолбэк по таймауту, слияние `tanh`/max, фильтр тегов после бюджета | 05 §3.3 |
| Слияние и обрезка | RRF k=60, interleave (нужен консолидации), `cap_per_source`, `trim_merged_candidates` с бустами стратегий, `HINDSIGHT_API_RECALL_STRATEGY_BOOSTS` | 05 §4 |
| Реранк | passthrough: `ENABLE_RERANKING=false` → `reranking="rrf"`; `RERANKER_PROVIDER=rrf` → путь `cross_encoder` через обёртку `CrossEncoderReranker._rerank` (текст документа `"{context}: {text}"` с префиксом `[Date: %B %d, %Y (%Y-%m-%d)]`, усечение `max_tokens_per_candidate` через toktok, contextvar `_served_provider`, определение «все в [0,1]» vs sigmoid, неоценённые → 0.0, стабильная сортировка; ветки prune/dedup decision-model — нет) с `RRFPassthroughCrossEncoder` (0.5, `served_provider="rrf"`); `min_scores.reranker` для `rrf` не отбрасывается (`rrf` ∉ `RANK_SCORE_PROVIDERS`) | 05 §5.1, §5.2, §5.4; 11 §2.2 |
| Комбинированная оценка | `apply_combined_scoring` (ранговое зерно, recency с календарными периодами, temporal, proof), `apply_post_rerank_boost`, пороги `min_scores` (включительно), `prefer_observations` | 05 §5.3, §8; 11 §2.2 |
| Бюджеты и обогащение | бюджет фактов (с правилом «пола»), чанки (порядок слотов, усечение по токенам, `break`), source facts, сущности (словарь по `canonical_name`), чтения `recall_chunks`, `recall_observation_chunk_ids`, `recall_observation_sources`, `recall_source_facts`, `entity_map_for_units` | 05 §3.5, §8; 11 §2.2 |
| Теги | SQL-билдеры, `TagsMatch`, `TagGroup` и fuzzy-разрешение уже сделаны в фазе 1 (`internal/tags`, P1.13, P1.28) — фаза 3 их только вызывает; своё: Python-зеркальные фильтры для graph (`filter_results_by_tags`, `filter_results_by_tag_groups`, `_match_group`) и проверка «SQL = зеркало» | 05 §7 |
| Анализатор запроса | `extract_period` (en/ru/de + слова es/it/fr; китайские правила удаляются), `_query_can_score`, `_date_match_score`, CJK-заглушка, определение языка для {en, ru, de}, замена dateparser для поиска дат, окно дня `00:00:00`–`23:59:59.999999` | 05 §6; 15 §2 |
| Trace | `SearchTracer` всегда (phase metrics для строки лога), полный payload при `trace=true` с тем же набором ключей, что в OpenAPI-схеме | 16 §7 (`trace.py`, `tracer.py`) |
| БД-слой recall | исполнение в `QueryExecModeDescribeExec` (безымянное выражение, типы параметров выводит сервер, бинарный bind — как asyncpg describe-then-bind при `statement_cache_size=0`; кастомные планы), проверка сеансовых GUC (`hnsw.ef_search=200`, `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`), EXPLAIN-тест на использование per-bank HNSW | 03 §6.2, §8 п.5–6; 05 §3 |
| HTTP | хендлер `POST …/memories/recall`, тело с тремя состояниями (`absent/null/value`) для `include.*`, умолчания, валидаторы (422/400), поля `rerank.{prune,dedup}` (present/null/absent, умолчания из конфига банка), 504 «Request timed out while searching memories…» на `TimeoutError`, 499 при разрыве клиента, правило `metadata: dict[str,str]` → 500, `RecallResponse` в порядке полей pydantic с `null`; переключение маршрута recall в `splitproxy` фазы 1 на Go и SDK-тесты recall | 01 §1.3, §4.1, §4.5, §5; 05 §1, §2 шаг 11 |
| Внутренний API | `recall.Recall(ctx, Request, Options)` с точной формой вызова консолидации (`consolidator.py:3766-3810`: `fact_type=[observation]`, `tags` исходного факта с `tags_match="all_strict"` либо пустые теги с `any`, `budget=consolidation_recall_budget`, `max_tokens=consolidation_max_tokens`, `include_source_facts=True`, `max_source_facts_tokens`/`_per_observation` из конфига банка (прод 4096/256), `reranking="interleave"`, `_connection_budget=1`, `_quiet`, `_query_embedding`) и reflect (`_connection_budget=1`, `_quiet`) | 05 §1; 17 §3.2, §3.3 |
| Стенд | `hsrun recall-compare` (два сервера на одной БД), корпус запросов, снапшоты, захват SQL-журнала Postgres, Python-оракул для чистых функций | 14 §8.4, §9; 05 §11 |

### 1.2 Не входит

- Реальные реранкеры: Cohere-совместимый клиент (`siliconflow`/`cohere`/`openrouter`), цепочка
  `MultiCrossEncoder`, `typesafe`/`decision_model` (05 §5.4). Они нужны только system-тестам (13 §1); решение —
  в фазе 5 (Приложение A, A7). `local`/`onnx`/`flashrank`/`jina-mlx`/`tei` и прочие удаляются (05 §5.4).
- `store.full_recall` и расширение memories (на Postgres возвращает `None`), ветка knowledge-bank
  `documents_task`, `_candidate_embeddings` для decision-model дедупа (11 §2.2; D9).
- Альтернативные BM25/векторные бэкенды, Oracle-фолбэк DRG-10599 (05 §3.1; D9).
- `TransformerQueryAnalyzer` (T5) и `chinese_temporal_periods.py` (1845 строк), кроме
  `is_embedded_cjk_dateparser_match` (05 §6.4).
- MCP-инструменты recall (фаза 5), recall-инструменты reflect (фаза 5) — они используют внутренний API этой фазы.
- Эмбеддинг-клиент и запись `llm_requests` — делает фаза 2 (`internal/embeddings`, `internal/llmtrace`,
  phase-2-retain.md §3). Фаза 3 только вызывает `EmbedQuery` с `input_type="query"` (11 §2.2), но **сравнивает**
  строки `llm_requests`, которые пишет recall (`operation=recall`, scope `embedding_query`; единственная таблица,
  которую прод ещё наполняет, 17 §3.9), — счётчик `llmtrace_diff` в G3-D.
- Ленивое построение per-bank индексов (`VECTOR_INDEX_MIN_ROWS>0`, операция `vector_index_maintenance`) —
  вне фазы (03 §2.2); recall лишь читает то, что есть.
- Оценки качества (BEIR, LoCoMo/AMB) — фаза 6; на одном снапшоте с точным совпадением ответов они дали бы
  те же числа по построению.

### 1.3 Политика hash seed и тай-брейков (обязательна до любого сравнения порядка)

Без неё ворота «тот же порядок» бессмысленны: Python сам недетерминирован (05 §9).

1. Все запуски Python — с `PYTHONHASHSEED=0` (14 §9).
2. **Патч эталона RP-3 фазы 0, часть graph (D5; phase-0-harness.md, строка RP-3).** Отдельного id патча
   фаза 3 не вводит. Арм graph строит `seed_ids = list({…})` и `score_map` по `set` строковых id
   (`pg/link_expansion.py:203`, `:262-268`); порядок равных оценок зависит от hash seed (воспроизведено с
   `PYTHONHASHSEED=1,2,3`, 05 §9 п.1). Ключ тай-брейка — **контентный, стабильный между БД**, а не id: id —
   случайные UUID (14 §0, §5), а фазы 2 и 4 сравнивают Python и Go на разных БД, где recall внутри консолидации
   попадает в промпты (05 §1). Ключ `graph_tie_key = (text, fact_type, occurred_start ISO | "", mentioned_at
   ISO | "", id)`; `id` — последний резерв, в корпусе до него не доходит (в банке нет дублей текстов, 14 §9).
   Патч (только стенд, `harness/pyref/patches/recall_ties.py`, подключается через `sitecustomize`,
   `reference/` не меняется) заменяет метод ретривера копией, в которой seeds упорядочены по `graph_tie_key`
   строки seed, а `score_map` строится по `sorted(all_ids, key=graph_tie_key(row_map[id]))`. Go делает то же:
   контентный ключ по возрастанию, затем стабильная сортировка по убыванию оценки. Если фаза 0 оформила RP-3
   иначе, P3.0 приводит строку RP-3 в `docs/deviations.md` к этому ключу (одна запись на все фазы).
   Прод-последствие: прод-Python запускается без `PYTHONHASHSEED` (17 §1), порядок равных там случаен в каждом
   процессе; порядок Go — один из возможных, наблюдаемой регрессии нет.
3. Порядок типов фактов при отсутствии `types` (`list(VALID_RECALL_FACT_TYPES)`, frozenset,
   `response_models.py:22`; 05 §9 п.2; 11 §2.2): Go использует порядок, который даёт CPython 3.12.3 при
   `PYTHONHASHSEED=0`; он измеряется в P3.0 и фиксируется константой с тестом. Hermes всегда шлёт `types`
   (15 §6), так что прод-путь от этого не зависит.
4. **SQL-тай-брейки recall — по правилу RP-3h (`docs/deviations.md`, строка RP-3h; патч эталона
   `harness/refpatch/08-rp3-recall-sql-ties.patch`).** Ворота фазы 0 на Mac показали, что без него `LIMIT`
   четырёх CTE расширения графа (`entity_expanded` и `semantic_expanded` в `_expand_combined`,
   `observation_entity_expanded` и `semantic_expanded` в `expand_observations`) и LATERAL temporal spreading
   `ORDER BY ml.weight DESC LIMIT 10` оставляют подмножество равных кандидатов в порядке кучи/плана (S21a, L01;
   доказательство патча 08 в `phase0-gate.sh --proof`, P0.27). Go реализует правило RP-3h всегда (фаза 3,
   консолидация фаз 2/4, прод), без режима «как 1.3.0»: CTE — `ORDER BY score DESC, text COLLATE "C",
   occurred_start NULLS FIRST, mentioned_at NULLS FIRST, id`; LATERAL — join `memory_units mt` и `ORDER BY
   ml.weight DESC, mt.text COLLATE "C", mt.fact_type, mt.occurred_start NULLS FIRST, mt.mentioned_at NULLS FIRST,
   ml.link_type, ml.to_unit_id`. Эталон фазы 3 работает с полным набором патчей фазы 0 (01–08, `applied.lock`),
   без `--without 08`; голдены SQL P3.4/P3.5 генерируются на нём, так что текст SQL Go сравнивается с
   патченным. Остальные `ORDER BY … LIMIT` без тай-брейка (semantic-арм `ORDER BY embedding <=> $1 LIMIT n` —
   RP-3f упорядочивает уже выбранное, temporal pool, каузальные CTE `DISTINCT ON … ORDER BY mu.id`, кап
   `ORDER BY ue_target.unit_id DESC LIMIT 200`) не патчатся: их детерминирует то, что Python и Go обращаются к
   **одному экземпляру Postgres с одними данными**, одинаковым текстом SQL и кастомными планами (§5, G3-D).
   Прод-последствие (строка RP-3h): Go в проде оставляет контентно-первое подмножество равных кандидатов, а не
   порядок кучи; лишние ключи сортировки стоят инкрементальной сортировки по группам равных.
5. Все сортировки в Go — `slices.SortStableFunc` с тем же ключом; Python `sorted(..., reverse=True)` сохраняет
   исходный порядок равных, Go-компаратор пишется как `cmp.Compare(b.k, a.k)` без инверсии стабильности
   (14 §11 правило 1). Словари Python с порядком вставки — упорядоченный срез рядом с map (14 §11 правило 2).
6. Время: в корпусе почти всегда передаётся `query_timestamp`; остальные запросы идут под замороженными часами
   (`internal/clock` читает файл часов стенда, 14 §11). `_recall_scoring_now` в Go вычисляется один раз на
   запрос (в Python — четыре раза, разница ≪1e-9; 11 §2.2, §4).
7. Сумма RRF считается в порядке армов (05 §4); трансцендентные функции (`tanh`, `log`, `exp`, `pow`) могут
   расходиться с libm на 1 ULP (05 §9 п.12) — измеряется в G3-A. Эталон для всех побайтных сравнений —
   Python на **Linux/glibc** (как прод); macOS libm в эталон не берётся.
8. Кэши банка. Кэши `bank_info` (30 с) и `bank_aliases` (10 с) живут на `time.monotonic()`
   (`bank_stats_cache.py:63`), который libfaketime не замораживает (14 §0): без TTL=0 наличие чтений `banks`/
   `bank_aliases` в журнале SQL зависит от реального времени между запросами. Все профили `recall-E*` задают
   `HINDSIGHT_API_BANK_INFO_CACHE_TTL_SECONDS=0`, `HINDSIGHT_API_BANK_ALIAS_CACHE_TTL_SECONDS=0`,
   `HINDSIGHT_API_BANK_STATS_CACHE_TTL_SECONDS=0`; Go читает те же ключи (кэши `internal/banks` фазы 1).

## 2. Предусловия

Из фазы 0 (phase-0-harness.md §1):
1. Эталонный venv Python 1.3.0 из прод-фриза (17 F1, Appendix A): Python 3.12.3, **dateparser 1.5.1,
   regex 2026.11.25**, toktok-rs 0.5.0, openai 3.60.0. Оракул проверяет версии при старте. Postgres 18.7 +
   pgvector 0.8.7, как на familyclaw (17 §2).
2. `hsreplay` (эмбеддинги по тексту, base64 как есть, 14 §7.4), `hsrun`, файл часов, профили env
   `exact`/`prod` (14 §9), ворота H1–H8 зелёные.
3. `tools/pyoracle` с расширяемым реестром функций (phase-0-harness.md §1.1); фаза 3 добавляет в него свои
   функции.
4. Корпус фазы 0: синтетика ru/de/en, срез LoCoMo, приватная копия `family` вне git (`corpus/private/`).
   Для фазы 3 нужны записи **с включённой консолидацией** (recall читает `observation`); если фаза 0 записала
   без неё — P3.7 дописывает (ключ OpenRouter, живые вызовы `gpt-6-luna`; подшаг P3.7b с отдельным бюджетом токенов).
4a. `harness/pg/postgresql.exact.conf` фазы 0 (P0.3: `synchronize_seqscans=off`,
   `max_parallel_workers_per_gather=0`, `autovacuum=off`, `jit=off`, таймауты 0) и инструмент перестановки UUID
   из H4 фазы 0 (14 §12).

Из фазы 1 (D2 и фундамент):
5. `internal/pyfmt` (`repr` float, `isoformat`, банковское округление, срезы по кодовым точкам),
   `internal/pyre` (Unicode `\w`/`\b`/`\d`, `lower`, `casefold`, **`SubNonWord` для `tokenize_query`**, P1.7),
   `internal/pyiso` (`datetime.fromisoformat` 3.12.3 и три обработки `Z`, P1.8), `internal/pyjson`,
   `internal/tokenizer` (o200k_base, `Count`/`Truncate` как toktok, 15 §1), **`internal/tags`** (SQL-билдеры,
   `TagsMatch`, `TagGroup`, fuzzy-разрешение и триграммы, P1.13, P1.28) — с нулевым дифференциальным
   расхождением (G1.1). Фаза 3 их не переписывает; найденный в них дефект чинится в пакете фазы 1 с повторным
   прогоном G1.1.
6. Бутстрап схемы; пул pgx с сеансовыми GUC (03 §6.2) и **без кэша именованных выражений**; HTTP-каркас
   (роутер, биндер с `absent/null/value`, 422 в форме FastAPI, кодировщик ответов с `null`); банки
   (`_require_bank_exists`, резолвер конфигурации банка с env-умолчаниями `enable_text_search`,
   `enable_reranking`, `enable_graph_retrieval`, `enable_temporal_retrieval`, `recall_*`; кэши `bank_info`/
   `bank_aliases` с ключами TTL); `list_tags` (нужен fuzzy-разрешению тегов, 05 §2 шаг 8); `tools/splitproxy`
   (P1.32), где recall пока идёт в Python. Текст SQL этих выражений в фазе 1 воротами не сверялся — это делает
   сетка C (P3.5).

Из фазы 2 (только трек провайдеров, не весь retain):
7. `internal/embeddings` (openai/openrouter, `encoding_format:"base64"`, float32 → float64, 08 §9) и
   `internal/llmtrace` (строка `llm_requests` со scope `embedding_query`, 17 §3.9). Если фаза 3 стартует раньше
   (Приложение A, A1), эти два пакета берутся первой задачей трека B фазы 2.

Внешние ресурсы: ключ OpenRouter — только для записи эмбеддингов новых запросов корпуса (P3.7, P3.8); копия
банка `family` и SSH до familyclaw — только для MAC-ONLY задач.

## 3. Пакеты Go и оценка строк

Production Go без тестов. Общие пакеты фаз 0–2 (`pyfmt`, `pyre`, `pyjson`, `tokenizer`, `clock`,
`embeddings`, `llmtrace`) не учтены, кроме явных добавлений.

| Пакет | Ответственность | Python-источники | Go LOC | Основание |
|---|---|---|---|---|
| `internal/recall` | `Recall` (вход, валидация, бюджет, флаги, семафор, повторы), стадии 1–9 `_search_with_retries`, типы `RetrievalResult`/`MergedCandidate`/`ScoredResult`/`ArmScores`, опции для консолидации/reflect | `memory_engine.py:9727-11714`, ME 1706-1980, `search/retrieval.py`, `search/types.py` | 1 400 | 05 §10 (1 300); 16 §7 (`types.py` ~120) |
| `internal/recall/fusion` | RRF, interleave, cap, boosted trim, stage-2 additive, разбор бустов | `search/fusion.py`, `search/recall_boost.py`, `config._parse_strategy_boosts` | 300 | 05 §10 |
| `internal/recall/scoring` | combined scoring, recency (календарные периоды), proof norm, ранговое зерно passthrough | `search/reranking.py:1-334` | 250 | 05 §10 |
| `internal/recall/budget` | бюджет фактов, source facts, цикл чанков | `fact_budget.py`, `source_facts.py`, ME 11190-11300 | 200 | 05 §10 |
| `internal/recall/trace` | `SearchTracer` (phases_only и полный), модели trace | `search/tracer.py`, `search/trace.py` | 480 | 16 §7 (30 + 450) |
| `internal/tags` (добавления) | Python-зеркальные фильтры `filter_results_by_tags`/`filter_results_by_tag_groups`/`_match_group`; билдеры, `TagGroup` и fuzzy — фаза 1 (P1.13, P1.28) | `search/tags.py` (часть) | 200 | 05 §10 (700) минус пакет фазы 1 |
| `internal/store/pg` (`recall.go`, `recall_temporal.go`, `link_expansion.go`, `recall_reads.go`, `bm25_terms.go`) | SQL армов и чтений recall, дословно; исполнение в режиме без кэша выражений | `pg/recall.py`, `pg/link_expansion.py`, `sql/postgresql.py`, `db/ops_postgresql.py:1070-1357`, recall-части `pg/documents.py`, `pg/graph.py` | 1 500 | 05 §10 |
| `internal/temporal` | `ExtractPeriod`, `QueryCanScore`, `DateMatchScore`, CJK-заглушка, `Analyze`, `BestLanguage` для {en, ru, de} | `temporal_periods.py`, `query_analyzer.py`, `temporal_language_detection.py`, `search/temporal_extraction.py` | 850 | 05 §10 (часть 1 500–2 300); 15 §2 (~150 на `best_language`) |
| `internal/temporal/dateparse` | поиск и разбор дат en/ru/de с `PREFER_DATES_FROM=past` (обёртка go-dateparser + патчи 1.5.x **или** собственный код — решает P3.14) | dateparser 1.5.1 `search`, `freshness_date_parser` | 400–1 500 | 15 §7 |
| `internal/rerank` | интерфейс, passthrough `rrf`, обёртка `CrossEncoderReranker._rerank` без prune/dedup decision-model (текст документа с датой, усечение toktok, `served_provider`, нормализация [0,1]/sigmoid, неоценённые → 0.0), приём отключённых провайдеров в конфиге | `cross_encoder.py:1189-1224`, `search/reranking.py:323-599`, ME 1858-1867 | 320 | 05 §5.1, §5.2 (подмножество 700 из 05 §10) |
| `internal/pyfmt` (добавления) | арифметика `timedelta` в мкс с округлением half-even, `ReprFloatList` (`str(list[float])` для `$1::vector`), инлайн `str(float)` в SQL, если его ещё нет; `fromisoformat` берётся из `internal/pyiso`, `tokenize_query` — из `pyre.SubNonWord` (фаза 1) | — | 100 | 05 §1, §3.1, §3.2; `memory_engine.py:10505` |
| `internal/httpapi/handlers` (recall) | `POST …/memories/recall`, `RecallRequest` с тремя состояниями (вкл. `rerank.{prune,dedup}`), умолчания, валидаторы, 504/499/500, `RecallResponse`/`MemoryFact`/trace-модели в порядке pydantic | `api/http.py:611-724`, `:5547-5640`, `response_models.py:357-490` | 450 | 01 §4.1, §4.5 |
| **Итого production** | | | **≈ 6 450–7 550** | |
| Тесты Go | перенесённые таблицы, фазз-драйверы, SQL-голдены, rapid, интеграция с PG | | ≈ 3 500 | 05 §10 (3 000+) + голдены |
| Инструменты | `hsrun recall-compare` (Go, ≈1 000: два Python-процесса в `--self`, `--go-self`, счётчики `deviated_requests`/`llmtrace_diff`, сравнение байтов с нормализацией float), функции `tools/pyoracle` и генераторы голденов SQL (сетки A–C)/корпуса (Python, ≈900) | | ≈ 1 900 | 14 §11; 05 §11 |

### 3.1 Переоценка трудозатрат

Исходный документ: фаза 3 = 0.5–1 неделя, отдельной оценки строк нет. По заметкам это занижено: по трудозатратам
в 6–12 раз (≈30 агент-дней против 2.5–5), по календарю в 3–6 раз (≈3 недели при трёх сессиях, ≈6 недель в одну
сессию). Причины:

- Объём кода: 05 §10 даёт 7.5–8.5k строк production только на recall; после выноса реальных реранкеров
  (−580), пересчёта trace по 16 §7, переноса тегов/`fromisoformat`/`tokenize_query` в пакеты фазы 1 (−600) и
  добавления обёртки `_rerank` для E4 (+200) остаётся ≈6.5–7.6k плюс ≈3.5k тестов и ≈1.9k инструментов.
- Замена dateparser — неизвестная величина: go-dateparser следует dateparser 1.4.3, а прод работает на 1.5.1,
  где `search_dates` сильно изменился (15 §2; 17 §2); собственный поиск — 1.2–2k строк плюс таблицы (05 §6.4),
  полный порт — 3–5k (15 §2). P3.14 ограничен по времени (1 агент-день); P3.15+P3.16 планируются по пути B —
  **≥5 агент-дней** (путь A — 3).
- Python-эталон недетерминирован (hash seed в graph-арме и frozenset типов, LIMIT без тай-брейков, кэши банка
  на реальном monotonic; 05 §9, 14 §0) — нужны патч эталона, проверка Python×2 в двух процессах и стенд «два
  сервера на одной БД» (P3.0, P3.9). В исходной оценке этого нет.
- Ворота требуют дифференциального корпуса дат 5k запросов (15 §7 п.3), SQL-голденов (05 §11 п.2) и
  EXPLAIN-теста (03 §12) — это отдельные задачи, не «проверка в конце».
- Первый сквозной прогон с нулевыми расхождениями на ≥600 запросах вскрывает дефекты всех предыдущих
  компонентов: под это заложен отдельный буфер P3.24 (2 агент-дня) между P3.17–P3.23 и P3.21.

Сумма задач §4: **≈ 30.5 агент-дня последовательно** по пути B (≈ 28.5 по пути A); 25 задач по 0.5–2.5 дня.
Это тот же темп, что в плане фазы 2 (≈600 строк кода+тестов в агент-день). Треки P (чистые функции P3.1–P3.3),
S (SQL и армы P3.4–P3.6, P3.10–P3.11), T (даты P3.12–P3.16) и H (корпус и стенд P3.7–P3.9) не зависят друг от
друга до P3.17; P3.17 проверяется без строк пути dateparser, поэтому трек T нужен только к P3.24. При трёх
параллельных сессиях критический путь — P3.0 → P3.4 → P3.5 → P3.10 → P3.11 → P3.17 → P3.18 → P3.23 →
P3.24 → P3.21 → P3.22 ≈ 14 агент-дней; трек T (P3.0 → P3.12 → … → P3.16 ≈ 9 агент-дней по пути B) идёт
параллельно и заканчивается раньше P3.24. Итого **≈ 3 календарные недели при трёх сессиях**. Веха прод-пути
M3a (§5.2) экономит ≈3 агент-дня: BM25-вариант (E3), trace (P3.20) и обёртка `_rerank` для E4 (P3.23)
переходят в M3b; теги остаются в M3a (консолидация вызывает recall с `all_strict`).

Итого по фазе: **≈7.0k строк Go (диапазон 6.5–7.6k) + ≈3.5k строк тестов + ≈1.9k строк инструментов;
≈30 агент-дней (28.5–30.5); ≈3 календарные недели при трёх сессиях** против исходных 0.5–1 недели.

## 4. Задачи

Соглашения для команд проверки:
- `HS_ORACLE=1` включает тесты против `tools/pyoracle` в эталонном venv (phase-0-harness.md §1.1);
  `HS_ORACLE_CASES` — число случайных случаев на функцию (по умолчанию в воротах 100000).
- `HS_PG_URL` — Postgres стенда (PG 18.7 + pgvector 0.8.7); `HS_SNAPSHOT=<имя>` — снапшот из P3.7/P3.8.
- Сравнение float в чистых функциях — по битам (`math.Float64bits`); допуск 1e-12 (отн.) только для функций
  из `internal/recall/scoring/ulp_allow.txt` (вызывающих `tanh`/`log`/`exp`/`pow`), с подсчётом случаев.
- Каждая задача добавляет свои строки в `docs/deviations.md` до того, как её проверка примет расхождение (D12).
- Проверки `recall-compare` в P3.17–P3.20 и P3.23 запускаются с `--exclude analyzer_path=dateparser` (стадия
  анализатора Python из оракула P3.12): до P3.16 Go не даёт окна на этих строках. Полный корпус без исключения —
  P3.24 и ворота (P3.21).

Зависимости: P3.0 → всё остальное. Теговые SQL-билдеры, нужные сетке A (P3.4), приходят из фазы 1 (P1.13),
поэтому P3.4 от P3.3 не зависит. Трек P: P3.1 → P3.2; P3.3 независима. Трек S: P3.4 → P3.5 → P3.6;
P3.10 ← {P3.4, P3.7}; P3.11 ← {P3.3, P3.5, P3.10} (зеркальные фильтры тегов в graph). Трек H: P3.7 → P3.7b →
P3.9; P3.8 ← P3.7. Трек T: P3.12 → P3.13 → P3.14 → P3.15 → P3.16. Сходятся: P3.17 ← {P3.1, P3.2, P3.5 (сетка C),
P3.9, P3.11, P3.12, P3.13} (проверка P3.17 исключает строки пути dateparser, поэтому P3.14–P3.16 ей не нужны);
P3.18 ← {P3.3, P3.17}; P3.19 ← P3.17; P3.20 ← P3.17; P3.23 ← P3.17; P3.24 ← {P3.16, P3.18, P3.19, P3.20, P3.23};
P3.21 ← P3.24 (и всё, кроме P3.8); P3.22 ← {P3.8, P3.21}.

### P3.0 Предполётная проверка, патч тай-брейков, реестр оракула — CLOUD-OK, 1 агент-день
- Что: (1) `scripts/p3/preflight.sh`: версии venv (Python 3.12.3, dateparser 1.5.1, regex 2026.11.25,
  toktok-rs 0.5.0), PG 18.7/pgvector 0.8.7, платформа эталона Linux/glibc, наличие пакетов из §2;
  (2) graph-часть патча RP-3 с контентным ключом (§1.3 п.2) и его тест; (3) замер `list(VALID_RECALL_FACT_TYPES)`
  при `PYTHONHASHSEED=0` → константа `internal/recall/facttypes.go`; (4) регистрация в `tools/pyoracle` функций
  из 05 §11 п.1 (скелеты; тела добавляют задачи P3.1–P3.13); (5) строки P3-D4, P3-D5 в `docs/deviations.md`
  (строка RP-3 раздела «Reference patches» приводится к контентному ключу); (6) предзагрузка модели FlashRank
  (`ms-marco-MiniLM-L-12-v2`) в закреплённый каталог `$HS_CACHE/flashrank`: профили `recall-E1/E2/E3/E5` задают
  `HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR` на него, preflight падает, если модели нет (иначе Python-сервер E1
  при старте качает модель — в песочнице без выхода в сеть он не поднимется, 17 F10, §6; `cross_encoder.py:1286-1300`);
  если песочница вообще не может получить модель — E1/E2/E3/E5 Python-стороны идут MAC-ONLY, это пишется в отчёт.
- Вход: 05 §9, §11; 14 §9; D5; phase-0-harness.md §1.1.
- Выход: `harness/pyref/patches/recall_ties.py`, `harness/pyref/patches/test_recall_ties.py`,
  `tools/pyoracle/recall/__init__.py`, `internal/recall/facttypes.go`, `scripts/p3/fetch-flashrank.sh`.
- Проверка: `scripts/p3/preflight.sh` → код 0; `python -I harness/pyref/patches/test_recall_ties.py
  --snapshot <любая БД корпуса фазы 0 с семантическими связями>` запускает graph-арм на ≥100 запросах при
  `PYTHONHASHSEED=0,1,2,3` с патчем и на копии той же БД с переставленными UUID (инструмент H4) — выходы,
  переведённые в контентные метки, идентичны (без патча тот же тест обязан найти ≥1 расхождение, иначе тест не
  чувствителен); `HS_ORACLE=1 go test ./internal/recall -run TestDefaultFactTypeOrder -count=1` зелёный.

### P3.1 Типы recall и слияние — CLOUD-OK, 0.75 агент-дня
- Что: структуры `RetrievalResult`, `ArmScores`, `MergedCandidate`, `ScoredResult` с нейтральными 0.5
  (16 §7 `types.py`); RRF k=60 с позиционными именами армов и перезаписью ранга дубликата; interleave
  (`rrf_score = n - pos`); `cap_per_source`; `trim_merged_candidates` (identity при `len <= cap`, иначе
  стабильная сортировка на месте); `boosted_rrf_score`, `additive_strategy_boost`, разбор
  `RECALL_STRATEGY_BOOSTS` (05 §4).
- Вход: 05 §4; 16 §7.
- Выход: `internal/recall/types.go`, `internal/recall/fusion/*.go`.
- Проверка: `HS_ORACLE=1 go test ./internal/recall/fusion -run 'TestOracle|TestPorted|TestProp' -count=1` —
  0 расхождений (id, ранги, `*_rank`, биты float64); перенесены таблицы `tests/test_fusion_cap.py` (6),
  `test_interleave_fusion.py` (5), `test_recall_boost.py`, чистая часть `test_recall_boost_pipeline.py`;
  rapid: мультимножество RRF-оценок не зависит от перестановки армов (|Δ| ≤ 1e-15), trim — тождество при
  `len <= cap`.

### P3.2 Оценки, бюджеты, время — CLOUD-OK, 0.75 агент-дня
- Что: `apply_combined_scoring` (ранговое зерно `1 - 0.9·i/max(1,n-1)`, recency с календарными периодами,
  `compute_recency_decay` linear/exponential/none, proof norm, порядок умножения), `apply_post_rerank_boost`,
  фильтры `min_scores` (включительно), `_resolve_thinking_budget` (fixed/adaptive с банковским округлением,
  clamp [20, 2000]), `_resolve_reranker_max_candidates`, `select_facts_within_budget` (пропуск, пол),
  `select_source_facts_within_budget`, цикл чанков как чистая функция, `_recall_scoring_now` (разбор времени —
  `internal/pyiso` фазы 1); добавления `pyfmt`: `timedelta` в микросекундах (`total_seconds = float64(us)/1e6`, деление на 2
  с half-even на мкс), `ReprFloatList` для `$1::vector` (`str(query_embedding)`, `memory_engine.py:10505`).
- Вход: 05 §2 шаги 9–10, §3.2 (арифметика времени), §5.3, §8; 11 §2.2.
- Выход: `internal/recall/scoring`, `internal/recall/budget`, `internal/pyfmt/{timedelta,reprlist}.go`.
- Проверка: `HS_ORACLE=1 go test ./internal/recall/scoring ./internal/recall/budget ./internal/pyfmt -run
  'TestOracle|TestPorted|TestProp' -count=1` — 0 расхождений; случаи из `ulp_allow.txt` выводятся счётчиком
  (если >0 — строка P3-D11); перенесены `test_combined_scoring.py` (41), `test_recall_budget_config.py` (26),
  `test_fact_budget_selection.py` (10), `test_recall_scoring_time.py` (6), чистые части
  `test_recall_min_score.py` (14) и `test_reranker_score_normalization.py` (9) (13 §7); rapid: бюджет
  превышается только когда выбран ровно один факт (05 §8), `combined/ce_norm` в пределах 05 §11 п.6.

### P3.3 Теги: зеркальные фильтры — CLOUD-OK, 0.5 агент-дня
- Что: `filter_results_by_tags`, `filter_results_by_tag_groups`, `_match_group` поверх типов `internal/tags`
  фазы 1 (`TagsMatch`, `TagGroup`, билдеры и fuzzy-разрешение уже там — P1.13, P1.28; здесь не переписываются).
- Вход: 05 §7; 16 §7 (`retrieval.py`: Unicode `\w`).
- Выход: `internal/tags/mirror.go`.
- Проверка: `HS_ORACLE=1 go test ./internal/tags -run 'TestOracleMirror|TestPorted' -count=1` — 0 расхождений на
  100k случаях (результаты фильтров для всех 5 режимов и деревьев групп); 
  `HS_PG_URL=… go test ./internal/tags -run TestPropSQLMatchesMirror -count=1` — на 10k случайных наборов
  тегов SQL-предикат в Postgres и Go-зеркало дают одно и то же множество (05 §11 п.6).

### P3.4 SQL-билдеры A и генератор SQL-голденов — CLOUD-OK, 1 агент-день
- Что: Python-генератор `tools/pyoracle/gen_recall_sql.py`: вызывает настоящие функции recall с
  **поддельным соединением asyncpg**, которое записывает `(sql, args)` и отдаёт заготовленные строки; так
  захватываются и чистые билдеры (`build_semantic_arm`, `build_bm25_arm`), и f-строки внутри `pg/recall.py`.
  Сетка A ≥1 000 комбинаций: подмножества типов фактов × `tags`/`tags_match` × `tag_groups` × окно
  `created_after/before` × `min_scores.semantic/keyword` × text search on/off × graph on/off (влияет на
  `semantic_fetch`). Go: билдеры semantic и BM25 (+обёртка порога; теговые части — билдеры `internal/tags`
  фазы 1), раскладка параметров с BM25 и без (`$3` limit vs `$3` tags), `tokenize_query` через
  `pyre.SubNonWord` фазы 1 (своей реализации нет), текст tsquery `" | ".join(tokens[:16])`, SQL отбора термов по
  `pg_stats`, SQL temporal pool и соседей BFS.
- Вход: 05 §3.1, §3.2; 03 §6.2 (BM25 native).
- Выход: `tools/pyoracle/gen_recall_sql.py`, `testdata/recall/sql/a/*.json`, `internal/store/pg/recall.go`,
  `internal/store/pg/recall_temporal.go` (только текст SQL), `internal/store/pg/bm25_terms.go`.
- Проверка: `python -I tools/pyoracle/gen_recall_sql.py --grid a --out testdata/recall/sql/a && git diff
  --exit-code testdata/recall/sql/a` (голдены воспроизводимы); `go test ./internal/store/pg -run
  TestRecallSQLGolden/a -count=1` — побайтное равенство текста и JSON параметров на всех комбинациях;
  `HS_ORACLE=1 go test ./internal/store/pg -run TestOracleTokenizeQuery -count=1` — вызывает функцию фазы 1
  (`pyre.SubNonWord` + split), 0 расхождений на 100k случайных Unicode-строк (кириллица, умлауты,
  комбинирующие знаки, emoji); голдены генерируются с активным набором патчей эталона и без него — равны
  (§1.3 п.4).

### P3.5 SQL-билдеры B и C: graph, чтения обогащения, выражения банка — CLOUD-OK, 1.5 агент-дня
- Что: `_expand_combined` (entity/semantic/causal CTE, `per_entity_limit=200` инлайном, фолбэк без entity CTE
  по таймауту), fused CTE для observation (комментарии в SQL переносятся дословно — от них зависит план,
  05 §3.3 п.4), `_find_semantic_seeds`; чтения `recall_chunks`, `recall_observation_chunk_ids`,
  `recall_observation_sources`, `recall_source_facts`, `entity_map_for_units`, `get_memories`,
  `visible_document_ids`. Сетка B ≥1 000 комбинаций (тип факта × окно × бюджет × фолбэк × набор seeds).
  Сетка C (≥100 комбинаций) — выражения, которые recall выполняет, но код которых написан в фазе 1:
  `_require_bank_exists`, разрешение конфига банка, `_raise_if_bank_deleted`, alias-проба
  (`get_bank_profile_if_exists`), `list_tags(limit=5000)` для fuzzy-тегов (05 §2 шаги 7, 8, 13; 16 §2). Правка
  SQL в пакетах фазы 1 разрешена при условии повторного прогона ворот фазы 1 (`make gate-p1-cloud`).
- Вход: 05 §2, §3.3, §3.5; 16 §2.
- Выход: `testdata/recall/sql/{b,c}/*.json`, `internal/store/pg/link_expansion.go`, `internal/store/pg/recall_reads.go`,
  при необходимости правки `internal/banks`/`internal/store/pg/banks.go`.
- Проверка: как в P3.4 с `--grid b`, `--grid c` и `TestRecallSQLGolden/{b,c}`; при правках кода фазы 1 —
  `make gate-p1-cloud` зелёный.

### P3.6 Режим исполнения pgx, сеансовые GUC, EXPLAIN-тест — CLOUD-OK, 0.75 агент-дня
- Что: recall-запросы идут через общий пул фазы 1, но с режимом `QueryExecModeDescribeExec`, переданным
  аргументом запроса: безымянное выражение, Parse без типов → Describe → Bind с типами, выведенными сервером
  (бинарный формат для известных типов), кастомный план с привязанным `bank_id` — так же, как asyncpg при
  `statement_cache_size=0` (03 §6.2). `QueryExecModeExec` фазы 1 не годится: он шлёт параметры текстом без
  describe, и в журнале `parameters:` оказывается клиентская строка, а не вывод функции типа (поломка
  сравнения `(текст, параметры)` в G3-D). Тест режима; тест OID типов параметров; тест сеансовых GUC;
  EXPLAIN-тест с отрицательным контролем.
- Вход: 03 §2.2, §6.2, §8 п.5–6, §12; 05 §3.
- Выход: `internal/store/pg/recall_exec.go`, `internal/store/pg/recall_plan_test.go`.
- Проверка: `HS_PG_URL=… go test ./internal/store/pg -run
  'TestRecallUsesPerBankIndex|TestRecallSessionGUCs|TestRecallUnnamedStatements|TestRecallParamOIDs' -count=1`:
  (a) банк с per-bank HNSW (`VECTOR_INDEX_MIN_ROWS=0`), 5 000 строк в нём и 20 000 в других банках,
  `EXPLAIN (FORMAT JSON)` semantic-арма через пул в рабочем режиме содержит `idx_mu_emb_worl_<uid>`;
  тот же запрос как `PREPARE` + `SET plan_cache_mode=force_generic_plan` индекс **не** использует (иначе тест
  не чувствителен — падает); (b) `SHOW` на соединении пула: `hnsw.ef_search=200`,
  `hnsw.iterative_scan=strict_order`, `hnsw.max_scan_tuples=4000`, `jit=off`; (c) при `log_statement=all`
  выражения Go-recall в журнале — `execute <unnamed>`, ни одного именованного; (d)
  `TestRecallParamOIDs`: для каждого выражения из голденов A–C OID типов параметров из `pgconn.Prepare("")`
  равны OID, которые видит asyncpg (`(await conn.prepare(sql)).get_parameters()` через оракул).

### P3.7 Публичный корпус запросов и снапшоты — CLOUD-OK (D13: P3.7b без ключа; настоящие эмбеддинги новых текстов — только в пределах бюджета), 1 + 0.5 агент-дня
- Что: генератор `tools/recallcorpus/gen.py` (фиксированное зерно) → `testdata/recall/queries/public.jsonl`:
  ≥600 базовых запросов (вопросы LoCoMo к срезу; синтетика ru/de/en, из них ≥200 с датами, ≥50 длиннее 500
  токенов, ≥20 с краевыми Unicode/управляющими символами, ≥10 без словесных символов → 422, ≥5 к
  несуществующему банку → 404); матрица вариантов: профиль `hermes` (тело 15 §6 строка 6) для всех,
  профиль `sdk-default` (без `include` и `types`) для всех, выборка ≥1 500 вариантов: `budget` low/high,
  `max_tokens` ∈ {1, 50, 300, 4096}, `include.entities/chunks/source_facts`, `prefer_observations`,
  `min_scores`, все 5 `tags_match`, `tag_groups` (в т.ч. fuzzy), `temporal_window`, `query_timestamp`
  naive/aware/`Z`, `trace=true` (~10%), `rerank.{prune,dedup}` present/null/absent, `min_scores.reranker`
  (для среза E4). Снапшоты строятся **один раз** Python-прогоном сценариев корпуса фазы 0 **с консолидацией**
  (`public-noindex` при `VECTOR_INDEX_MIN_ROWS=1000000000`, `public-hnsw` при 0): фазе 3 снапшот нужен только
  как общая фикстура обоих серверов, повторяемость построения (детерминизм консолидации) — задача фазы 4.
  `pg_dump -Fc` каждого снапшота публикуется вне git (release-артефакт или кэш стенда), его sha256 и sha256
  канонического `hsdump` — в `testdata/recall/fixtures/snapshots.lock` (в git). В git также сценарий
  `testdata/recall/scenarios/public-build.yaml` и фикстуры. Эмбеддинги всех текстов запросов записываются
  Python-прогоном через `hsreplay` в режиме `record` (D13): векторы уже записанных текстов — replay; для новых
  текстов запросов — devstub (`hsfakellm`/`harness/devstub`), если точные ворота не требуют настоящих векторов;
  настоящие `text-embedding-3-small` — только с `--budget-usd 12.50` на общем журнале (остаток ≈$0.10), ключ
  загружается только в оболочку `hsreplay`. Снапшот и его запросы должны быть записаны одним источником
  эмбеддингов (devstub или настоящие), смешивать нельзя.
- P3.7b (подшаг, D13: без ключа, CLOUD-OK): консолидация при построении снапшота берётся из записей фазы 0
  (`recordings/{synthetic,locomo}`, записаны с консолидацией и настоящими ответами `gpt-6-luna`); чего там нет —
  записывается против `hsfakellm` профилем `exact-fake-consolidation` (= `exact` + `HSRUN_UPSTREAM=fake`).
  Платных вызовов LLM нет; живая запись консолидации `gpt-6-luna` — отложенный необязательный шаг (бюджет решает
  пользователь), отчёт фазы отмечает её как отложенную. P3.9 ждёт P3.7b. Записи кладутся в
  `recordings/phase4/consolidation/`: владелец этого каталога — P4.3, которая в режиме `replay-or-record`
  дописывает только промахи, а не пишет заново.
- Вход: 14 §7.4, §9 (правила корпуса: всегда `types` в точных воротах, без дублей текстов); 13 §4; 15 §6.
- Выход: `tools/recallcorpus/gen.py`, `testdata/recall/queries/public.jsonl`, `testdata/recall/scenarios/`,
  `testdata/recall/fixtures/public/`.
- Проверка: `python -I tools/recallcorpus/gen.py --check` — минимумы по категориям выполнены;
  `go run ./cmd/hsrun snapshot restore --name public-noindex --verify testdata/recall/fixtures/snapshots.lock`
  (и `public-hnsw`) — sha256 файла дампа и sha256 канонического `hsdump` восстановленной БД равны записанным;
  `go run ./cmd/hsreplay verify --fixtures testdata/recall/fixtures/public --texts
  testdata/recall/queries/public.jsonl` — 0 отсутствующих эмбеддингов.

### P3.8 Приватный корпус `family` — MAC-ONLY, 0.5 агент-дня
- Что: read-only снапшот БД familyclaw (префиксы `$SSH`/`$PSQL` и `BEGIN READ ONLY` из 17 §0;
  `pg_dump -Fc`) → `corpus/private/recall/family.dump` (анонимизация — по политике корпуса фазы 0);
  запросы: восстановимые прод-запросы (журнал, `llm_requests` за сутки, 17 §3.9, §6) + ≥200 синтетических
  ru/de/en запросов по фактам банка (с датами вокруг дат фактов) + длинные cron-подобные промпты (17 F6);
  запись эмбеддингов через `hsreplay` (D13): векторы фактов в снапшоте настоящие (из прода), поэтому запросы к
  нему тоже нужны с настоящими векторами — `text-embedding-3-small` через OpenRouter только с `--budget-usd 12.50`
  на общем журнале (≈$0.02 за 1M токенов; 200 коротких запросов — доли цента); если остатка не хватает, набор
  запросов урезается до бюджета, а не выходит за него.
- Вход: 17 §0, §3, §6, F6; 14 §13.1 (приватные фикстуры).
- Выход: `corpus/private/recall/{family.dump,queries.jsonl,fixtures/}` (вне git).
- Проверка: `git check-ignore -q corpus/private/recall/family.dump` (код 0); `python -I
  tools/recallcorpus/gen.py --check --private`; `hsreplay verify` — 0 отсутствующих.

### P3.9 Стенд `hsrun recall-compare` — CLOUD-OK, 1.75 агент-дня
- Что: подкоманда, которая (1) восстанавливает снапшот в свежую БД с конфигом `harness/pg/postgresql.exact.conf`
  фазы 0 (`synchronize_seqscans=off` — у части чтений recall нет `ORDER BY`: `entity_map_for_units`,
  `recall_observation_chunk_ids`, соседи temporal, 14 §5, 05 §9 п.5, 7, 8; `max_parallel_workers_per_gather=0`,
  `autovacuum=off`) и пишет `SHOW` этих настроек в отчёт; `--drop-vector-indexes` для вариантов `*-noindex`,
  один `ANALYZE` до запуска серверов; (2) поднимает `hsreplay` (replay), **оба сервера одновременно на одной
  БД** с одинаковым профилем env (`WORKER_ENABLED=false`, интервалы обслуживания 1e9, `LINK_EXPANSION_TIMEOUT=60`,
  TTL кэшей банка 0, 14 §9, §1.3 п.8) и общим файлом часов; разные `application_name` (`hs-py`, `hs-go`);
  (3) для каждого запроса шлёт маркер `SELECT 'hsrun:<req-id>'` своим соединением, затем запрос в Python,
  затем в Go. В режиме `--self` вместо Go поднимается **второй отдельный Python-процесс** (`hs-py-b`), и каждый
  запрос идёт в оба процесса — сравниваются два одинаковых состояния, а не холодный и тёплый кэш одного
  процесса; в режиме `--go-self` так же сравниваются два Go-процесса (`hs-go-a`, `hs-go-b`; рандомизация
  итерации map в Go своя в каждом процессе); (4) захватывает журнал Postgres (`log_statement=all`, `log_parameter_max_length=-1`,
  `log_line_prefix='%m [%p] %a '`) и относит выражения к запросу по маркерам и `application_name`, оставляя
  только выражения к таблицам recall (`memory_units`, `memory_links`, `unit_entities`, `entities`, `chunks`,
  `documents`, `banks`, `bank_aliases`, `pg_stats`); (5) сравнивает: статус; список `results[].id` — точная
  последовательность; поля-оценки — |Δ| ≤ 1e-9; остальное JSON — точно, кроме ключей из
  `harness/recall/volatile.yaml` (каждый с причиной; изначально только длительности trace); SQL — мультимножество
  `(текст, параметры)` на запрос, точно; с `--bytes` — байты тела после нормализации float (§5.3 G3-E);
  (5a) **классификация временных отклонений**: для каждого запроса берёт окно анализатора Python из оракула
  (`analyze_staged`, P3.12, тот же `ref`) и окно Go; если они различаются и пара `(query, ref)` есть в
  `testdata/temporal/accepted.jsonl` или запрос подпадает под предикат CJK P3-D2 — запрос считается
  `deviated` и исключается из `order/score/field/sqllog`; иное различие окон — `temporal_diff`. Ожидаемый
  список `deviated` вычисляется заранее (`out/p3/deviated-expected.jsonl` = корпус ∩ принятые классы), фактический
  обязан совпасть с ним точно; (5b) **`llm_requests`**: выражения `INSERT INTO llm_requests` (пишутся буфером
  с задержкой, к маркерам запроса не привязываются) относятся к серверу по `application_name` и сравниваются
  по всему прогону мультимножеством редуцированных кортежей фазы 2 `(bank, operation, scope, status, provider,
  model, токены)` (phase-2-retain.md §5 G2.4); перед сравнением серверы останавливаются штатно
  (`flush_on_shutdown`); (6) пишет `report.json` со счётчиками `requests`, `status_diff`, `order_diff`,
  `score_diff`, `field_diff`, `sqllog_diff`, `temporal_diff`, `deviated_requests`, `deviated_mismatch`,
  `llmtrace_diff`, `bytes_diff_raw`, `bytes_diff`, `python_self_diff`, `go_self_diff` и примерами. Фильтры
  `--filter`/`--exclude` по полям корпуса и по `analyzer_path` (стадия анализатора Python из оракула:
  `extract_period` / `dateparser` / `none`).
- Вход: 14 §7.7, §8.4, §9, §11; 03 §8; 05 §9.
- Выход: `cmd/hsrun` (подкоманда), `internal/harness/recallcmp`, `harness/recall/volatile.yaml`,
  `harness/profiles/recall-E{1..5}.env`.
- Проверка: `go test ./internal/harness/recallcmp -count=1` (сравниватель ловит подстроенные дефекты:
  перестановку двух результатов, оценку +2e-9, лишнее/пропавшее SQL-выражение, другой параметр, **лишнее чтение
  `banks` у одной стороны (кэш vs без кэша)**, `deviated`-запрос вне ожидаемого списка, лишнюю строку
  `llm_requests`, различие байтов не во float);
  `go run ./cmd/hsrun recall-compare --self --profile recall-E1 --snapshot public-noindex --queries
  testdata/recall/queries/public.jsonl --out out/p3/self-E1` → `python_self_diff == 0`. Если не 0 —
  до любой Go-работы политика §1.3 расширяется (новый патч D5 + строка deviations.md).

### P3.10 Армы A: semantic, BM25, temporal — CLOUD-OK, 1.25 агент-дня
- Что: исполнение UNION-запроса, группировка по `source`, `semantic_fetch = max(limit, 20 если seeds)`,
  `semantic = candidates[:limit]`, graph seeds (порог 0.3, ≤20); отбор термов BM25 по `pg_stats` (фолбэк на
  первые 16 при любой ошибке); temporal: пул 60, `_select_with_temporal_coverage` (10/8 корзин, порядок
  вставки корзин), близость, кварк `node_scores[id] = (similarity, 1.0)`, BFS (пакеты 20, ≤10 на источник,
  ≤5 итераций, без даты → 0.3, порог 0.2); `retrieve_all_fact_types_parallel` (graph по типам параллельно,
  результаты в порядке типов); конкатенация по `request.fact_type` и стабильные сортировки армов; бюджет
  соединений 4.
- Вход: 05 §2 (стадии 2–2c, бюджет соединений `recall_connection_budget=4`), §3.1, §3.2.
- Выход: `internal/store/pg/recall.go`, `recall_temporal.go` (исполнение), `internal/recall/arms.go`.
- Проверка: `HS_ORACLE=1 HS_SNAPSHOT=public-noindex go test ./internal/store/pg -run
  'TestArmsOracle/(semantic|bm25|temporal)' -count=1` — оракул вызывает настоящий `recall_unified` Python на
  той же БД; ≥500 случаев (запрос × параметры) из корпуса; id в точном порядке, оценки |Δ| ≤ 1e-9,
  0 расхождений.

### P3.11 Арм B: graph — CLOUD-OK, 1.25 агент-дня
- Что: `LinkExpansionRetriever`: seeds из P3.10 или собственный ANN (`min_scores.semantic > 0.3`), seeds
  по `graph_tie_key` (RP-3, §1.3 п.2), combined/observation CTE, слияние `entity = tanh(0.5·count)`, max для
  semantic/causal, сумма, порядок кандидатов по `graph_tie_key` + стабильная сортировка по убыванию, срез по
  бюджету, `activation`; Python-фильтры тегов после среза (P3.3); таймаут: для world/experience — фолбэк без
  entity CTE, для observation — пустой результат (`link_expansion.py:347-363`, `:437-441`); точка инъекции
  таймаута для тестов.
- Вход: 05 §3.3; §1.3 п.2.
- Выход: `internal/store/pg/link_expansion.go` (исполнение), `internal/recall/graph.go`.
- Проверка: `HS_ORACLE=1 HS_SNAPSHOT=public-noindex go test ./internal/store/pg -run 'TestArmsOracle/graph'
  -count=1` — ≥500 случаев, 0 расхождений; `TestGraphTimeoutFallback`: таймаут вводится детерминированно —
  тестовый хук на обеих сторонах заставляет основной fetch сразу вернуть `TimeoutError` (Python — подмена через
  оракул, Go — точка инъекции), без реального 1 мс и гонки с отменой; сравниваются только текст и параметры
  выражения фолбэка и результат; отдельно проверяется, что для `observation` таймаут даёт `[]` без фолбэка;
  `TestGraphOrderAcrossUUIDs`: Go-арм на снапшоте и на его копии с переставленными UUID (инструмент H4) даёт
  одинаковый порядок в контентных метках на тех же ≥500 случаях.

### P3.12 Корпус дат и оракул анализатора — CLOUD-OK, 1 агент-день
- Что: `tools/temporalcorpus/gen.py` → `testdata/temporal/corpus.jsonl`, ≥5 000 строк: (a) все не-китайские
  ключи `tests/data/query_analyzer_golden.json` (2 538 ключей, из них 402 zh; 6 опорных дат; 13 §7);
  (b) входы `tests/query_analyzer_corpus.py` по всем категориям; (c) шаблоны en/ru/de × 20 опорных дат (концы
  месяцев и лет, 29 февраля, воскресенье/понедельник, около полуночи, naive и aware со смещениями +01:00/−05:00):
  числовые даты DMY/MDY/ISO, ru месяцы в родительном и именительном, de «5. März», «N дней назад»/«vor N
  Tagen»/«N days ago», дни недели с last/next/this, время «в 15:30»/«10am», числительные словами, периоды;
  (d) нетемпоральный текст и длинные cron-подобные промпты; (e) zh-подмножество — только для отчёта.
  Оракул `analyze_staged(q, ref)` отдаёт стадии: результат `extract_period`, `can_score`, `best_language`,
  сырые совпадения dateparser `(span, date)`, их оценки, итоговое окно — дважды: с языками `[en, ru, de]` и со
  всеми локалями (замер влияния D7). Тот же `analyze_staged` использует `recall-compare` (P3.9): стадия даёт
  фильтр `analyzer_path`, итоговое окно — классификацию `deviated` (§5.3).
- Вход: 05 §6; 15 §2, §7 п.3; 13 §7; 17 §2 (dateparser 1.5.1).
- Выход: `tools/temporalcorpus/gen.py`, `tools/pyoracle/temporal.py`, `testdata/temporal/{corpus,expected.en-ru-de,expected.all-locales}.jsonl`,
  `out/p3/d7-impact.json` (число и примеры запросов, где выбор языков меняет окно).
- Проверка: `python -I tools/temporalcorpus/gen.py --check` (≥5 000 строк, ≥1 000 на каждый язык, ≥1 500 на
  пути dateparser); два прогона оракула → `cmp` ожидаемых файлов без различий.

### P3.13 `extract_period`, скоринг, определение языка — CLOUD-OK, 1 агент-день
- Что: порт 1:1 правил `temporal_periods.py` в порядке «первое совпадение» (`lower()` до NFKC, Unicode `\b`
  через `pyre`/regexp2, субботняя логика, месяц+год, год-только в `[max(1, y−120), y+20]`, год 0 →
  `NO_TEMPORAL_CONSTRAINT`); китайские правила не переносятся (P3-D2); `_query_can_score`,
  `_date_match_score` (ASCII-цифры +100 с исключением одиночного 4-значного числа, месяц +50, относительные
  +50, день недели +30, период +20; токены `[a-z0-9]+`), `is_embedded_cjk_dateparser_match`, выбор
  `max((score, len))` с первым максимумом; `BestLanguage` для {en, ru, de} (`_character_check`, счёт
  применимости, тай-брейк по native-счётам, 15 §2); окно дня; каркас `Analyze` с интерфейсом поиска дат.
- Вход: 05 §6.2–6.4; 15 §2.
- Выход: `internal/temporal/*.go`.
- Проверка: `go test ./internal/temporal -run 'TestCorpus/(period|nosignal|language)' -count=1` — 100%
  совпадение на строках, где у Python сработал `extract_period` или `can_score=false`, и для `best_language`
  на всех строках; `HS_ORACLE=1 go test ./internal/temporal -run TestOracle -count=1` — 0 расхождений на 100k
  случайных Unicode-строк для `extract_period`, `_query_can_score`, `_date_match_score`.

### P3.14 Спайк замены dateparser и решение — CLOUD-OK, 1 агент-день (жёсткий лимит: по истечении — решение по собранным данным, при неполных данных — путь B)
- Что: адаптер к `github.com/markusmobius/go-dateparser` v1.4.8 (языки en/ru/de, `CurrentTime=ref`,
  `PreferredDateSource=past`, отбрасывание location для naive); прогон строк пути dateparser; классификация
  расхождений (разбиение спанов, DMY/MDY, относительные слова, числительные, время, изменения 1.5.0/1.5.1 из
  15 §2); проверка графа зависимостей; латентность p99.
- Правило решения (механическое): **путь A** — вендорить урезанный до en/ru/de форк в `third_party/go-dateparser`
  (BSD-3) и патчить дельту 1.5.x, если совпадение итогового окна на строках пути dateparser ≥ 95% и все
  расхождения укладываются в ≤ 10 классов; **путь B** — собственный поиск en/ru/de в объёме 05 §6.4 (go-dateparser
  только как справочник) в остальных случаях. При любом пути `go list -deps ./cmd/hindsight-api | grep -E
  'go-git|cobra'` должен быть пуст.
- Вход: 15 §2, §3, §7; 05 §6.4.
- Выход: `internal/temporal/dateparse/spike_test.go`, `out/p3/dateparse-spike.json` (доля совпадений, классы,
  p99), запись решения в Приложение B этого файла.
- Проверка: `go test ./internal/temporal/dateparse -run TestSpikeReport -count=1` создаёт отчёт с полями
  `match_rate`, `classes[]`, `p99_ms`; решение и числа записаны в Приложение B.

### P3.15 Поиск дат, часть 1: спаны с цифрами — CLOUD-OK, 1.5 агент-дня (путь A) / 2.5 (путь B, по нему планируется календарь)
- Что: ISO и числовые даты с порядком локали (ru/de DMY, en MDY, правило YMD 1.5.0), месяцы словами
  (ru именительный/родительный, de с «5.»), годы, время, «N единиц назад»/«vor N …»/«N … назад», лимиты 1.5.1
  (16 слов / 8 дат, точки внутри дат), `PREFER_DATES_FROM=past`.
- Вход: 05 §6.4; 15 §2; Приложение B (решение P3.14).
- Выход: `internal/temporal/dateparse/*.go` (или `third_party/go-dateparser` + патчи).
- Проверка: `go test ./internal/temporal/... -run 'TestCorpus/dateparser/digits' -count=1` — совпадение ≥ 99%
  на строках с цифрами в выбранном спане; остаток — в черновике `testdata/temporal/accepted.jsonl` с классом.

### P3.16 Поиск дат, часть 2: английские слова, выбор спана, ворота дат — CLOUD-OK, 1.5 агент-дня (путь A) / 2.5 (путь B)
- Что: английские выражения без цифр, которые проходят скоринг (yesterday/today/tomorrow-типа, last/next/this
  + день недели с правилом 1.5.0, «two weeks ago», числительные 13–99, fortnight/century, this morning),
  эвристики разбиения/склейки спанов, чтобы `(score, len)` выбирал тот же спан; финализация
  `accepted.jsonl` и строк P3-D3; файлы лицензий `third_party/dateparser/LICENSE` (BSD-3, Scrapinghub) и
  уведомление CLDR, если перенесены данные локалей (15 §2).
- Вход: 05 §6.4; 15 §2.
- Выход: `internal/temporal/dateparse/*.go`, `testdata/temporal/accepted.jsonl`, `third_party/…`.
- Проверка: ворота G3-C (§5) целиком.

### P3.17 Оркестрация recall: вход и стадии 1–6 — CLOUD-OK, 1.5 агент-дня
- Что: `recall.Recall`: `sanitize_text`, обрезка до 500 токенов (`len(query) <= 500` символов — пропуск),
  `types` (умолчание из P3.0, удаление `opinion`, 422 с отсортированными именами), флаги банка, бюджет,
  `reranking` (`cross_encoder` → `rrf` при `enable_reranking=false`; `RERANKER_PROVIDER=rrf` → путь
  `cross_encoder` с обёрткой из P3.23; отключённый `flashrank` в конфиге принимается без загрузки, включённый
  удалённый провайдер → ошибка старта, P3-D8), параллельно эмбеддинг запроса и анализатор (errgroup, результаты
  не зависят от порядка, 11 §2.2), армы, слияние, trim, passthrough, combined scoring, `min_scores`,
  `top_scored = scored[:2·budget]`, бюджет фактов, `MemoryFact` (isoformat), `RecallScores.reranker = null`
  для passthrough; семафор `recall_max_concurrent=32`; повторы при ошибках соединения (`0.5·2^attempt`,
  4 попытки, текст ошибки); пустой результат → повторная проверка удаления банка; обёртка 500. Минимальная
  проводка HTTP-хендлера для тела профиля `hermes` (полная поверхность — P3.19).
- Вход: 05 §2; 11 §2.2; 17 §1.
- Выход: `internal/recall/recall.go`, `internal/rerank/*.go`, хендлер-заготовка.
- Проверка: `go test ./internal/recall ./internal/rerank -run 'TestPorted|TestPipeline' -count=1` (перенесены
  `test_recall_pipeline_toggles.py`, `test_recall_invalid_fact_types.py`, `test_recall_query_token_cap.py`,
  `test_recall_error_propagation.py`, `test_recall_config.py`); `go run ./cmd/hsrun recall-compare --profile
  recall-E1 --snapshot public-noindex --queries testdata/recall/queries/public.jsonl --filter profile=hermes
  --exclude analyzer_path=dateparser --out out/p3/E1-hermes` → все счётчики расхождений 0, кроме
  `deviated_requests`: в нём допускаются только CJK-запросы P3-D2 (как в G3-D), `deviated_mismatch = 0`
  (поправка 2026-12-07: проверка требовала `deviated_requests = 0`, хотя P3-D2 делает такие запросы
  `deviated` и без пути dateparser).

### P3.18 Обогащение и внутренние опции — CLOUD-OK, 1.5 агент-дня
- Что: `prefer_observations` (только `scored[:2·budget]`, перечитывание `source_memory_ids`, удаление из всего
  `scored`, затем срез), чанки (порядок слотов, раскрытие observation на месте, фильтр
  `visible_document_ids`, усечение и `break`), source facts (бюджеты на observation/общий, `truncated`,
  порядок из SQL при перечитывании), сущности (список на факт, словарь по `canonical_name`, последний
  выигрывает); опции консолидации — точная форма вызова `consolidator.py:3766-3810`: `fact_type=[observation]`,
  `tags` исходного факта с `tags_match="all_strict"` (непустые теги) или `any` (пустые), `budget` из
  `consolidation_recall_budget` (low), `max_tokens=consolidation_max_tokens` (512),
  `include_source_facts=True`, `max_source_facts_tokens`/`max_source_facts_tokens_per_observation` из конфига
  банка (прод 4096/256, 17 §3.3), `reranking="interleave"` → `weight=rrf_score` без пересортировки,
  `_connection_budget=1`, `_quiet`, `_query_embedding`; опции reflect (`_connection_budget=1`, `_quiet`).
  В проде все world-факты с тегами (17 §3.2), поэтому прод-консолидация идёт через `all_strict`, зеркальный
  фильтр graph-арма и бюджет source facts на observation.
- Вход: 05 §1, §3.5, §8; 11 §2.2; 17 §3.2, §3.3; `consolidation/consolidator.py:3766-3810`.
- Выход: `internal/recall/enrich.go`, `internal/recall/options.go`.
- Проверка: `recall-compare --profile recall-E1 --filter 'include|prefer'` → 0 расхождений;
  `HS_ORACLE=1 HS_SNAPSHOT=public-noindex go test ./internal/recall -run TestOracleConsolidationRecall
  -count=1` — вызовы точной формы консолидации (запрос и вектор — из фактов снапшота, теги — теги этих фактов):
  ≥100 случаев с непустыми тегами (`all_strict`) и ≥100 с пустыми (`any`), `budget=low`, `max_tokens=512`,
  source facts 4096/256, `_connection_budget=1`; Python `recall_async(...)` с теми же аргументами совпадает с
  Go точно (id, порядок, source facts, `source_facts_truncated`, 1e-9); тест также сверяет список аргументов
  с вызовом в `consolidator.py` (AST-проверка имён ключевых аргументов), чтобы форма не разошлась молча.
- Поправка (2026-12-08, исправление P3.18): в `public-noindex` всего 10 world/experience-фактов с тегами
  в банках с observations, поэтому теговые случаи — эти 10 фактов со своими тегами плюс заимствованные:
  каждая пара (банк, теги) тегированной единицы — область, в которой текст и вектор других единиц снапшота
  (сначала своего банка) идут с тегами области (`all_strict`); всего ≥100 теговых случаев. Тест печатает,
  сколько случаев со своими тегами. Проверка `recall-compare`, по общему правилу §4 для P3.17–P3.20, идёт с
  `--exclude analyzer_path=dateparser`.

### P3.19 HTTP-поверхность recall и переключение splitproxy — CLOUD-OK, 1.25 агент-дня
- Что: `RecallRequest` с `absent/null/value` для `include.*` и умолчаниями (`budget=mid`, `max_tokens=4096`,
  `include.entities.max_tokens=500`, chunks 8192, source facts 4096/−1), валидаторы (пустой `tokenize_query` →
  422 «Value error, query must contain at least one word character after normalization»; `tags`+`tag_groups` →
  422; `temporal_window` end<start → 422, naive → UTC; `query_timestamp` не парсится → 400), 404 для
  несуществующего банка, `rerank.{prune,dedup}` (present/null/absent, умолчания из конфига банка), 504
  «Request timed out while searching memories. Try a shorter or more specific query.» на `TimeoutError`, 499 при
  разрыве клиента (recall — отслеживаемый путь, 01 §1.3), `metadata` не `dict[str,str]` → 500, `RecallResponse`
  в порядке полей pydantic с `null` (`trace: null`), словарь `entities`. Маршрут `…/memories/recall` в
  `tools/splitproxy` фазы 1 переключается на Go (retain и reflect остаются на Python).
- Вход: 01 §1.3, §4.1 (`RecallRequest`, absent vs null), §4.5, §5; 05 §1, §2 шаг 11; phase-1 P1.32.
- Выход: `internal/httpapi/handlers/recall.go`, модели ответа, `testdata/recall/http/*.json`, правка
  маршрутов `tools/splitproxy`, `scripts/p3/sdk-recall.sh` (+ список `scripts/p3/sdk-recall.lst`).
- Проверка: `go test ./internal/httpapi/handlers -run TestRecallHTTPGolden -count=1` — ≥150 случаев тела
  запроса (в т.ч. ошибочных; среди них 504 через инъекцию таймаута на обеих сторонах, 499 через ранний разрыв
  соединения клиентом, `rerank.prune/dedup` present/null/absent), записанных с Python
  (`tools/pyoracle/record_http.py`): статус и тело побайтно равны (для общих 422 pydantic — по политике фазы 1);
  затем `recall-compare --profile recall-E1` на публичном корпусе с `--exclude analyzer_path=dateparser`;
  `scripts/p3/sdk-recall.sh` (G3-K) — 0 failed.

### P3.20 Trace — CLOUD-OK, 0.75 агент-дня
- Что: `SearchTracer` всегда (phase metrics для строки лога), полный payload при `trace=true`: query (в т.ч.
  `timestamp = _recall_scoring_now`), entry points, visits, `retrieval_results` по армам, `rrf_merged`,
  `reranked`, `phase_metrics`, `summary`; ключи как в OpenAPI-схеме.
- Вход: 16 §7 (`trace.py`, `tracer.py`); 05 §9 п.13.
- Выход: `internal/recall/trace/*.go`.
- Проверка: `recall-compare --profile recall-E1 --filter trace=true` → 0 расхождений с учётом
  `volatile.yaml` (только длительности; каждое добавление — с причиной и строкой P3-D10).
- Поправка (2026-12-07, ответ пользователя на Q4): payload перенесён в фазу 5 (P3-D15, §«Из фазы 3» плана фазы 5).
  В фазе 3 задача — трейсер фаз для каждого recall и строки лога (`Query`, `[phases]`, `[phases:subsets]`,
  `Complete`); `trace=true` отвечает `trace: null`. Ключ `trace` (P3-D15) в `volatile.yaml` — единственное
  исключение из «только длительности»; снимается вместе с P3-D15 в фазе 5.

### P3.23 Обёртка `CrossEncoderReranker._rerank` для E4 — CLOUD-OK, 1 агент-день
- Что: порт `search/reranking.py:323-599` без веток decision-model (prune/dedup отключаются так же, как в
  Python при `is_decision_model=false`): текст документа `"{context}: {text}"` и префикс `[Date: %B %d, %Y
  (%Y-%m-%d)]` (английские имена месяцев независимо от локали), усечение `max_tokens_per_candidate` через
  `internal/tokenizer` (05 §5.4), установка/сброс `served_provider`, выбор «все в [0,1]» против sigmoid,
  неоценённые → 0.0, стабильная сортировка; `min_scores.reranker` применяется для `rrf` (не входит в
  `RANK_SCORE_PROVIDERS`, 11 §2.2).
- Вход: 05 §5.1, §5.2, §5.4; 11 §2.2.
- Выход: `internal/rerank/wrapper.go`.
- Проверка: `HS_ORACLE=1 go test ./internal/rerank -run 'TestOracleRerankDocText|TestOracleRerankNormalize' -count=1`
  — 0 расхождений на 20k случаях (тексты документов с датами/без, длинные кандидаты под усечение, наборы оценок
  в [0,1] и вне); `recall-compare --profile recall-E4 --filter 'min_scores.reranker|profile=hermes' --exclude
  analyzer_path=dateparser` → 0 расхождений.

### P3.24 Первый сквозной разбор на полном корпусе — CLOUD-OK, 2 агент-дня
- Что: первый прогон `recall-compare` E1 на всём публичном корпусе (вкл. путь dateparser после P3.16) и
  `--self`/`--go-self`; разбор расхождений, которые вскрываются только сквозь все компоненты, исправление в
  пакетах-владельцах с повторной проверкой их задач; классификация `deviated` по `accepted.jsonl`.
- Выход: исправления, `out/p3/triage-E1/report.json`, при необходимости новые строки P3-Dn.
- Проверка: `recall-compare --profile recall-E1 --snapshot public-noindex --queries
  testdata/recall/queries/public.jsonl` — все счётчики расхождений 0, `deviated_mismatch = 0`.

### P3.21 Прогон ворот на публичном корпусе — CLOUD-OK, 1.25 агент-дня
- Что: G3-A…G3-K (§5) на `public-noindex`/`public-hnsw`, профили E1–E5; разбор и исправление расхождений;
  проверка, что каждый принятый класс имеет строку в `docs/deviations.md`.
- Выход: `scripts/p3/gate.sh` (выполняет команды §5.3 и проверяет пороги по `report.json`), `out/p3/gate-public/*.json`,
  обновлённый `docs/deviations.md`.
- Проверка: `scripts/p3/gate.sh public` → код 0 (скрипт выполняет команды §5 и проверяет пороги).

### P3.22 Прогон ворот на `family` и тело Hermes — MAC-ONLY, 0.75 агент-дня
- Что: G3-D на `family` (E1, E2), G3-E (тело Hermes 1.2.4, байты после нормализации float), сводка
  `out/p3/d7-impact.json` по реальным запросам для вопроса Q1. Эталон — Linux/glibc (§1.3 п.7): оба сервера и
  PG работают в Linux-VM на Mac (lima/OrbStack — выбор исполнителя), приватный дамп копируется в VM и не
  покидает Mac; familyclaw для прогона не используется (4 GB RAM под продом, 17 F10).
- Проверка: `scripts/p3/gate.sh family` → код 0.

## 5. Ворота фазы

Фаза закрыта, когда `scripts/p3/gate.sh public` (CLOUD-OK) и `scripts/p3/gate.sh family` (MAC-ONLY)
завершаются с кодом 0. Скрипт выполняет команды ниже и проверяет пороги по `report.json`; любое принятое
расхождение должно ссылаться на строку `docs/deviations.md` (проверяет G3-J).

### 5.1 Профили окружения для G3-D

Общее для всех (`harness/profiles/recall-E*.env`, обе стороны одинаково): `PYTHONHASHSEED=0` (только Python),
graph-часть RP-3 (§1.3 п.2), `TZ=UTC`, файл часов стенда, `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de` (D7),
`WORKER_ENABLED=false`, интервалы обслуживания 1e9, `LINK_EXPANSION_TIMEOUT=60`,
`HINDSIGHT_API_BANK_INFO_CACHE_TTL_SECONDS=0`, `HINDSIGHT_API_BANK_ALIAS_CACHE_TTL_SECONDS=0`,
`HINDSIGHT_API_BANK_STATS_CACHE_TTL_SECONDS=0` (§1.3 п.8), `HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR=$HS_CACHE/flashrank`
(Python, P3.0), `DB_MAX_PARALLEL_WORKERS_PER_GATHER=0`, `DB_STATEMENT_TIMEOUT=0`, `LLM_TRACE_ENABLED=true`
(прод-умолчание, 17 §1), эмбеддинги через `openai` + base URL `hsreplay` (14 §7.1, §9). PG стенда —
`postgresql.exact.conf` фазы 0. Эталон Python — Linux/glibc.

| Профиль | Отличия | Снапшоты | Что проверяет |
|---|---|---|---|
| E1 prod-exact | `ENABLE_TEXT_SEARCH=false`, `ENABLE_RERANKING=false`, `RERANKER_PROVIDER=flashrank` (как прод, 17 §1), `VECTOR_INDEX_MIN_ROWS=1000000000` | `public-noindex`, `family-noindex` (после восстановления `idx_mu_emb_*` удаляются) | основной прод-путь, точный top-k |
| E2 prod-hnsw | как E1, но `VECTOR_INDEX_MIN_ROWS=0` (прод-умолчание) | `public-hnsw`, `family` (с 3 per-bank HNSW, как в проде, 03 §2.2; 17 §1) | кастомные планы и тот же HNSW-индекс у обоих серверов |
| E3 bm25-on | `ENABLE_TEXT_SEARCH=true`, `BM25_SELECTIVE_TERMS` по умолчанию | `public-noindex` | BM25-ветки, отбор термов по `pg_stats` (одна и та же статистика у обоих) |
| E4 rrf-provider | `ENABLE_RERANKING=true`, `RERANKER_PROVIDER=rrf` | `public-noindex` | путь `cross_encoder` через обёртку `_rerank` с passthrough (05 §5.1, §5.2; P3.23), срез `min_scores.reranker` |
| E5 toggles | `enable_graph_retrieval=false` и отдельно `enable_temporal_retrieval=false` (env-умолчания) | `public-noindex` | выключение армов, сдвиг RRF-позиций |

### 5.2 Вехи

- **M3a (прод-путь, разблокирует тень фазы 6 и консолидацию фазы 4):** G3-A (функции P3.1–P3.3), G3-B,
  G3-C, G3-D на E1/E2 с профилями запросов `hermes`, `TestOracleConsolidationRecall` (P3.18: точная форма
  вызова консолидации, ≥100 случаев `all_strict` и ≥100 `any`), G3-E, G3-F, `TestGraphOrderAcrossUUIDs` (P3.11).
- **M3b (полная фаза):** все ворота ниже на всех профилях и вариантах запросов.

### 5.3 Ворота

| Id | Команда | Вход | Зелёное, если | Как сравнивается |
|---|---|---|---|---|
| G3-A чистые функции (уровень 4) | `HS_ORACLE=1 HS_ORACLE_CASES=100000 go test ./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/pyfmt/... -run TestOracle -count=1` | генераторы случаев из семян корпуса + случайный Unicode | 0 расхождений; для функций из `ulp_allow.txt` расхождения ≤1e-12 (отн.) выводятся счётчиком и покрыты строкой P3-D11 | точно (биты float64); исключение — список ULP |
| G3-B SQL-голдены | `python -I tools/pyoracle/gen_recall_sql.py --grid all --out testdata/recall/sql && git diff --exit-code testdata/recall/sql && go test ./internal/store/pg -run TestRecallSQLGolden -count=1` | ≥2 100 комбинаций (сетки a+b+c) | все тексты SQL и JSON параметров побайтно равны | точно |
| G3-C даты | `go test ./internal/temporal/... -run TestAnalyzerCorpus -count=1` | `testdata/temporal/corpus.jsonl` (≥5 000) и `expected.en-ru-de.jsonl` | (1) путь `extract_period` и путь «нет сигнала»: 100%; (2) путь dateparser: совпадение или строка в `accepted.jsonl` с классом, покрытым строкой P3-D3; принятых ≤ 1.0% строк пути dateparser; (3) zh-строки только в отчёте | точно (`[start,end]` ISO или `null`) |
| G3-D recall на одной БД | `go run ./cmd/hsrun recall-compare --profile recall-E{1..5} --snapshot <снапшот> --queries <корпус> --out out/p3/<профиль>`; перед этим тот же запуск с `--self` (два отдельных Python-процесса) | публичный корпус (≥600 базовых, ≥3 000 запросов в E1, ≥600 в каждом из E2–E5); `family` (все базовые, E1 и E2) | `python_self_diff = 0`, `status_diff = 0`, `temporal_diff = 0`, `deviated_mismatch = 0` (фактический список `deviated` = ожидаемому из `accepted.jsonl` и P3-D2), `order_diff = score_diff = field_diff = sqllog_diff = 0` на всех запросах, кроме `deviated`, `llmtrace_diff = 0`, `requests` = ожидаемому числу; в отчёт — настройки PG (`synchronize_seqscans=off`, `max_parallel_workers_per_gather=0`) и `n_mod_since_analyze` до/после только по таблицам, которые recall читает (не `llm_requests`) | порядок `results` — точно; оценки — \|Δ\| ≤ 1e-9; остальной JSON — точно, кроме `volatile.yaml`; SQL — мультимножество `(текст, параметры)` на запрос, точно; `llm_requests` — мультимножество редуцированных кортежей по прогону |
| G3-E тело Hermes | `go run ./cmd/hsrun recall-compare --profile recall-E1 --snapshot family --queries corpus/private/recall/queries.jsonl --filter profile=hermes --bytes` и то же на `public-noindex` (CLOUD-OK часть); эталон Python — Linux/glibc | тело 15 §6 строка 6 + запрос к несуществующему банку | `bytes_diff = 0`: тела равны побайтно после нормализации float — тот же порядок ключей, те же байты строк и чисел, кроме float, отличающихся не более чем на 1e-9 (такое число подставляется из ответа Python); `bytes_diff_raw` (сырые байты) — в отчёт, каждый случай должен быть float-only и покрыт P3-D11; 404 на несуществующий банк у обоих | точно (байты) с нормализацией float |
| G3-F план и режим pgx | `HS_PG_URL=… go test ./internal/store/pg -run 'TestRecallUsesPerBankIndex\|TestRecallSessionGUCs\|TestRecallUnnamedStatements\|TestRecallParamOIDs' -count=1` | синтетический банк P3.6; голдены A–C | per-bank индекс в плане; отрицательный контроль срабатывает; GUC равны; только `<unnamed>`; OID типов параметров равны Python | точно |
| G3-G перенесённые тесты | `go test ./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/rerank/... -run TestPorted -count=1` | таблицы из файлов, перечисленных в P3.1–P3.3, P3.17 | все зелёные; число перенесённых случаев ≥ суммы, указанной в задачах (тест `TestPortedCount`) | точно |
| G3-H свойства | `go test ./internal/recall/... ./internal/tags/... -run TestProp -count=1 -rapid.checks=10000` | rapid | RRF-мультимножество инвариантно к перестановке армов (≤1e-15); бюджет превышается только при одном выбранном факте; trim — тождество при `len <= cap`; ранговое зерно монотонно; SQL тегов = зеркало | свойства |
| G3-I статический контроль и Go×2 | `golangci-lint run ./internal/recall/... ./internal/tags/... ./internal/temporal/... ./internal/store/pg/...`; `go run ./cmd/hsrun recall-compare --go-self --profile recall-E1 --snapshot public-noindex --queries testdata/recall/queries/public.jsonl --out out/p3/goself-E1` | правила `forbidigo` из фазы 0/1; публичный корпус | нет `time.Now`/`time.Since` вне `internal/clock`, нет `sort.Slice`/`slices.SortFunc` (только стабильные); `go_self_diff = 0` — два Go-процесса (своя рандомизация итерации map в каждом) дают одинаковые ответы и SQL-журналы; это исполняемая замена правила «нет итерации по map в выводе», которое линтер проверить не может | точно |
| G3-J учёт отклонений | `go test ./internal/harness/recallcmp -run TestAcceptedHaveDeviation -count=1` | `accepted.jsonl`, `volatile.yaml`, `ulp_allow.txt`, `docs/deviations.md` | каждый класс/ключ ссылается на существующий id строки P3-Dn | точно |
| G3-K SDK recall (уровень 2) | `scripts/p3/sdk-recall.sh` (splitproxy: recall → Go, retain/reflect → Python; подмножества recall-тестов SDK py/ts/go из `scripts/p3/sdk-recall.lst`) | `reference/hindsight-clients/{python,typescript,go}` | 0 failed, 0 error; число skipped равно зафиксированному в `.lst` | pass/fail |

Что сравнивается как множество: только SQL-выражения внутри одного запроса (graph-армы по типам фактов идут
параллельно на разных соединениях, 05 §3) и строки `llm_requests` за прогон (пишутся буфером, 17 §3.9).
Связь G3-C и G3-D механическая: принятое в G3-C расхождение окна (или CJK-запрос по P3-D2) делает recall-запрос
`deviated`, и G3-D требует, чтобы множество таких запросов в точности равнялось ожидаемому; остальные запросы
сравниваются с нулём расхождений. Статистических сравнений в воротах фазы 3 нет: на одной БД ответы
обязаны совпадать точно; статистика качества — фаза 6.

## 6. Отклонения, которые фаза ожидает записать

Строки `docs/deviations.md` с id `P3-Dn`. Каждая — до того, как ворота примут соответствующее расхождение.

| Id | Оригинал | Порт | Основание | Чем закреплено |
|---|---|---|---|---|
| P3-D1 | анализатор выбирает язык среди ~205 локалей dateparser (прод: `QUERY_ANALYZER_LANGUAGES` не задан, 17 §1) | только en/ru/de; эталонные записи тоже с `en,ru,de` | D7; 15 §2 | G3-C; `out/p3/d7-impact.json` |
| P3-D2 | при CJK в запросе — китайские правила периодов | китайские правила удалены; CJK-запрос не проходит правила периодов | brief «drop Chinese rules»; 05 §6.4 | G3-C (zh-строки в отчёте) |
| P3-D3 | dateparser 1.5.1 | собственный/вендорный поиск en/ru/de; классы оставшихся расхождений из `accepted.jsonl` | 15 §2, §7 | G3-C, G3-J |
| P3-D4 | порядок равных в graph-арме по `set` (hash seed) | контентный ключ `graph_tie_key` по возрастанию; эталон с graph-частью патча RP-3 фазы 0 (раздел «Reference patches»), SQL-часть RP-3 в recall не применяется | D5; 05 §9 п.1; 14 §5 | P3.0, P3.11 (`TestGraphOrderAcrossUUIDs`), G3-D |
| P3-D5 | порядок типов при отсутствии `types` — порядок frozenset (случаен в каждом прод-процессе) | фиксированный порядок CPython 3.12.3 при `PYTHONHASHSEED=0` | 05 §9 п.2; 11 §2.2 | `TestDefaultFactTypeOrder` |
| P3-D6 | `_recall_scoring_now` вычисляется 4 раза за запрос | один раз | 11 §2.2, §4, §5 п.9 | G3-D (разница ≪1e-9) |
| P3-D7 | 500: `Failed to search memories (<PyClass>): <repr>` | статус и префикс совпадают, хвост — Go-текст | 11 §2.2, §5 п.3 | тест хендлера |
| P3-D8 | при старте загружается настроенный реранкер даже при `ENABLE_RERANKING=false` (прод грузит flashrank/onnxruntime, 17 F10; без пакета — падение старта, 17 §6) | выключенный провайдер из удалённого списка принимается без загрузки; включённый удалённый провайдер → ошибка старта | 05 §5.4; D9 | тест конфигурации |
| P3-D9 | `full_recall`, расширение memories, `documents_task` knowledge-bank, `_candidate_embeddings` | отсутствуют | 11 §2.2; D9 | — |
| P3-D10 | trace: длительности и тайминги фаз | не сравниваются (ключи в `volatile.yaml`) | 05 §9 п.13; 16 §7 | G3-D, G3-J |
| P3-D11 | `tanh`/`log`/`exp`/`pow` из glibc libm (эталон — Linux, как прод) | Go `math` (возможна разница в 1 ULP; на observation через `ln(proof_count)` в `proof_norm`, 05 §5.3) — только если G3-A её найдёт | 05 §9 п.12 | G3-A счётчик; G3-E `bytes_diff_raw` |
| P3-D12 | `recall_id` из времени и uuid4 (только логи) | любой уникальный id | 11 §2.2 | — |

Кандидаты на исправление (D12: воспроизводятся как есть, список для пользователя):
1. `causal_expanded` режет `LIMIT $3` по порядку uuid, а не по весу (05 §3.3 п.3).
2. Точка входа temporal-арма распространяет temporal 1.0, а не свою близость (05 §3.2 п.4).
3. В expansion-SQL графа нет предиката `bank_id` (полагается на seeds из банка) (05 §3.3 п.3).
4. Словарь `entities` ответа по `canonical_name`: две сущности с одним именем затирают друг друга (05 §8; 11 §2.2).
5. Бюджет токенов может быть превышен «полом» — первый факт целиком (05 §8).
6. Отбор термов BM25 зависит от состояния `ANALYZE` (05 §3.1) — в проде BM25 выключен.
7. Длинные cron-промпты Hermes всегда дают 0 результатов из-за `semantic_min_similarity=0.3` (17 F6) —
   это конфигурация, а не код; фиксируется для тени фазы 6.

## 7. Риски и запасные пути

| Риск | Серьёзность | Мера | Запасной путь |
|---|---|---|---|
| Замена dateparser не доходит до порога G3-C: go-dateparser следует 1.4.3, а `search_dates` в 1.5.0/1.5.1 заметно изменился (15 §2) | высокая | спайк P3.14 с механическим правилом выбора; корпус ≥5 000 со стадиями оракула, чтобы видеть, где именно расходится | сузить объём до спанов, которые реально влияют на результат (цифры и английские слова, 05 §6.4) и поднять вопрос Q2 о пороге; не переходить к Python-сайдкару |
| Python нестабилен сам с собой и после graph-части RP-3 (`python_self_diff > 0`) | средняя | P3.9 `--self` до любой Go-работы; 05 §9 перечисляет 13 источников | новый патч эталона по D5 + строка deviations.md; сравнение такой группы как множества с явным счётчиком |
| Предпосылка «одна БД» нарушается: autovacuum/ANALYZE между запросами меняет `pg_stats` или планы; синхронизированный seq scan начинает чтение с середины heap и меняет порядок строк без `ORDER BY` | средняя | `postgresql.exact.conf` фазы 0 (`autovacuum=off`, `synchronize_seqscans=off`, `max_parallel_workers_per_gather=0`), `SHOW` в отчёте; один `ANALYZE` до старта, запросы к обоим серверам подряд по одному; `n_mod_since_analyze` проверяется до и после прогона по таблицам, которые recall читает (`llm_requests` пишется каждым recall и исключён) | перезапуск прогона с восстановлением снапшота на каждый профиль |
| Кэши банка на реальном `time.monotonic()` делают наличие чтений `banks`/`bank_aliases` зависимым от времени (14 §0) | высокая | TTL=0 в профилях с обеих сторон (§1.3 п.8); `--self` на двух процессах; тест сравнивателя на лишнее чтение | — |
| Go на arm64 сливает `x*y+z` в FMA (спецификация Go это разрешает), Python — нет: расхождение битов в скоринге между Mac-VM (arm64) и облаком (amd64) | средняя | в `scoring`/`fusion` промежуточные произведения явно приводятся `float64(…)` (запрещает слияние); G3-A прогоняется на обеих архитектурах, где они доступны | — |
| pgx строит generic-план и не использует per-bank HNSW (03 §6.2, §12) | высокая | `QueryExecModeDescribeExec` (безымянное выражение — всегда кастомный план); G3-F с отрицательным контролем и сверкой OID параметров; E2 сравнивает результаты на HNSW-снапшоте | `QueryExecModeSimpleProtocol` как запасной путь **не** используется: он подставляет литералы в текст SQL (в журнале `statement:` вместо `execute <unnamed>` + `parameters:`), и G3-D/G3-F ломаются по построению; если понадобится — только со строкой отклонения и отдельным сравнивателем журнала |
| Unicode-семантика `\w`/`\b`/`lower`/`casefold` в Go RE2 отличается (05 §0, §7) | высокая | только `pyre`/regexp2 и `x/text/cases`; фазз 100k случайных Unicode-строк (G3-A) | ручные токенизаторы с явной проверкой границ (05 §10) |
| Арифметика `timedelta` (мкс, half-even) и `fromisoformat` расходятся с Go `time` (05 §3.2) | средняя | функции в `pyfmt`, фазз против CPython | — |
| В корпусе фазы 0 нет снапшотов с консолидацией (recall читает `observation`) | средняя | P3.7 строит их replay'ем; запись нужна один раз | MAC-ONLY запись на Mac пользователя |
| Органических запросов `family` мало и они пустые (66 за неделю, cron-промпты, 17 F6) | низкая | синтетические запросы по фактам банка (P3.8) | только публичный корпус + Hermes-тело на `family` |
| Порядок завершения graph-армов по типам (параллельно) влияет на журнал SQL | низкая | SQL сравнивается мультимножеством в пределах запроса | — |
| Trace даёт много мелких расхождений при малой ценности (Hermes не шлёт `trace=true`) | низкая | только ключи длительностей в `volatile.yaml` | перенос payload в фазу 5 (Q4) |
| Версии Python-библиотек эталона расходятся с продом (17 F1) | средняя | preflight P3.0 и проверка версий оракулом при старте | пересобрать venv из фриза |

## 8. Вопросы к пользователю

Только то, что меняет работу.

1. **Q1 (D7).** Менять ли прод-конфиг familyclaw на `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de`? Без этого
   Go будет отличаться от прод-Python на запросах, где dateparser выбирает другую локаль (uk/bg/nl и т.п.).
   P3.12/P3.22 дадут число таких запросов на корпусе и на реальных запросах `family` до решения.
   **Ответ: да, сделано 2026-12-04** (17 §1; H-2): прод совпадает с эталоном.
2. **Q2.** Порог для пути dateparser: допустимо ли ≤1% задокументированных расхождений (план по умолчанию), или
   нужен 0? Ноль может добавить 1–2 недели на дотягивание редких форм. Принятые строки не ослабляют G3-D: такие
   recall-запросы учитываются отдельным счётчиком `deviated_requests` (§5.3).
3. **Q3.** Согласны ли с graph-частью патча эталона RP-3 (контентный тай-брейк в graph-арме) и фиксированным
   порядком `types` по умолчанию? Без патча точные ворота на graph-арме невозможны: равные оценки меняют ранги graph
   и через RRF — итоговый порядок; останется сравнение множествами, это слабее.
4. **Q4.** Нужен ли полный payload `trace=true` в фазе 3 (≈480 строк, 0.75 агент-дня)? Hermes его не шлёт;
   можно отложить до фазы 5 (тогда до неё `trace` = `null` при `trace=true` — отклонение).
5. **Q5.** Реранкеры для system-тестов (`siliconflow` по умолчанию в их окружении, failover на `rrf`,
   `typesafe` в 26 историях; 05 §5.4, 13 §1): переносить Cohere-совместимый клиент и цепочку (~300–400 строк,
   фаза 5) или менять окружение system-тестов и записать отклонение? D9 сейчас удаляет `typesafe`.

## 9. Стартовый промпт для автономной сессии

```
Ты выполняешь фазу 3 (Recall) порта Hindsight 1.3.0 на Go. План: docs/plan/phase-3-recall.md — прочитай
целиком, затем заметки, на которые ссылается задача (docs/research/05, 11, 14, 15, 16, 03, 17).
Правила: reference/ только читать; все сортировки стабильные; время только через internal/clock;
SQL recall дословно как в Python (ворота G3-B); любое принятое расхождение — сначала строка в
docs/deviations.md (P3-Dn), потом ворота. Начни с P3.0 и P3.9 --self: пока python_self_diff != 0,
Go-код сравнения не пишется. Задачи бери по порядку зависимостей (§4, треки P/S/T/H; P3.23 и P3.24 идут перед
P3.21); каждую закрывай её командой проверки. MAC-ONLY задачи (P3.8, P3.22) не выполняй без доступа — оставь их и сообщи. По D13 платных вызовов LLM нет: P3.7b —
записи фазы 0 и hsfakellm; настоящие эмбеддинги — только в пределах --budget-usd 12.50. Решение по dateparser (P3.14) запиши в Приложение B. Фаза закрыта только когда
scripts/p3/gate.sh public и family дают код 0. В конце: отчёт (ворота, счётчики report.json,
отклонения, расход токенов) и стоп.
```

## Приложение A. Решения к пересмотру (Decisions to revisit)

- **A1 (D10, порядок фаз).** Recall можно начинать сразу после фазы 1, параллельно фазе 2: ворота фазы 3
  сравнивают Python и Go на снапшотах, построенных Python, поэтому паритет retain для них не нужен. Нужны только
  `internal/embeddings` и `internal/llmtrace` из трека провайдеров фазы 2 — их стоит поставить первыми в фазе 2.
  Это приближает тень фазы 6 (recall + retain — основной трафик Hermes, 17 F6).
- **A2 (D8).** «pgx без кэша именованных выражений для recall SQL» стоит распространить на весь пул: asyncpg в
  Python работает с `statement_cache_size=0` для всех запросов (03 §6.2, §8 п.6), а план фазы 2 уже
  предполагает это для пула целиком. Режим при этом — `QueryExecModeDescribeExec`, а не `QueryExecModeExec`
  фазы 1 (P3.6: типы параметров выводит сервер, как у asyncpg). Пока фаза 1 не сменила режим пула, recall
  передаёт `DescribeExec` аргументом запроса; второй пул не вводится.
- **A3 (D5), пересмотрено после фазы 0.** Recall-SQL эталона несёт тай-брейки RP-3h (патч 08): без них ворота
  фазы 0 красные (S21a, L01). Go выдаёт тот же текст SQL, голдены P3.4/P3.5 генерируются на эталоне с патчами
  01–08 (§1.3 п.4). Остальные `LIMIT` без тай-брейка детерминирует сравнение на одной БД.
- **A4 (D6).** «Точный режим без HNSW» для recall не обязателен: на одной БД оба сервера читают один и тот же
  HNSW-индекс, поэтому E2 (с индексами, как в проде) тоже сравнивается точно и сильнее ловит ошибки планов.
  `VECTOR_INDEX_MIN_ROWS=1e9` остаётся для E1 и для фаз 2/4, где БД у серверов разные.
- **A5 (D7).** Решение о прод-конфиге принимать по данным P3.12/P3.22 (сколько запросов меняют окно при
  сужении языков), а не заранее.
- **A6 (свойства из брифа).** «Token-budget selection never exceeds budget» и «RRF independent of arm order»
  ложны в формулировке брифа (05 §8, §4, §12); в G3-H они заменены на точные формулировки.
- **A7 (D9).** Удаление `typesafe` и реальных реранкеров противоречит окружению system-тестов (13 §1;
  05 §5.4) — решить до фазы 5 (Q5). *Решение README:* Cohere-совместимый реранкер — P5.30 фазы 5; фаза 4 гоняет
  system-tests на `RERANKER_PROVIDER=rrf` (DV4-15).

## Приложение B. Журнал решений фазы

(заполняется исполнителем: решение P3.14 с `match_rate`, классами и выбранным путём A/B.)

**B1. P3.14, 2026-12-07: путь B.** Адаптер к `github.com/markusmobius/go-dateparser` v1.4.8 (один язык из
`BestLanguage` P3.13, `CurrentTime` = стенные часы `ref`, `PreferredDateSource=Past`, результат — naive) на 3 022
строках пути dateparser из `testdata/temporal/expected.en-ru-de.jsonl`: `match_rate` итогового окна **0.8746**
(2 643 / 3 022; en 0.815, ru 0.944, de 0.990), списки совпадений равны на 2 588 строках. Порог пути A (≥ 0.95)
не достигнут, поэтому решение B не зависит от числа классов (их 10). Классы расхождений (строк):
`dotted-numeric-date` 168 (точки внутри дат, 1.5.1: `15.01.2024` → только `2024`; `DD.MM.YY` не находится),
`day-part-words` 44 (`this morning`, `tonight`), `this-next-weekday` 40 (1.5.0: this/next + день недели без
PREFER past), `am-pm-time` 35 (`at 11am` → месяц 11), `dates-joined-by-words` 28 (1.5.0: `between X and Y`),
`number-words-13-99` 24 (1.5.0), `fortnight-century` 20 (1.5.0), `extra-match-not-a-date` 9 (1.5.0: числа, не
дающие даты, → None; `year` в одиночку), `span-split` 8 (`31 february 2020`), `time-of-day-past` 3 (время с aware
`ref`). Даже полный патч крупнейшего класса даёт 0.930 < 0.95. p50 0.14 мс, p99 4.1 мс, max 23 мс (Apple M5 Pro, один
поток). Граф зависимостей: `go list -deps ./cmd/hindsight-api | grep -E 'go-git|cobra'` пуст; пакеты
go-dateparser тянут только `go-dateutil/v2/relativedelta` (не go-git, cobra, go-re2, wazero). Дальше: P3.15 и
P3.16 пишут собственный поиск en/ru/de в объёме 05 §6.4 (go-dateparser — справочник), классы выше — их чек-лист;
go-dateparser остаётся тестовой зависимостью `spike_test.go` и в бинарь не попадает. Отчёт:
`docs/reports/phase-3/P3.14.md`, `docs/reports/phase-3/P3.14-dateparse-spike.json`.

## Ревью: принятые и отклонённые замечания

Источник: состязательное ревью плана фазы 3, 2026-12-03. Номера — порядок замечаний в ревью (F1–F19).

| Id | Суть | Решение | Причина / где исправлено |
|---|---|---|---|
| F1 (blocker) | кэши `bank_info`/`bank_aliases` на реальном monotonic | принято | подтверждено: `bank_stats_cache.py:63` (`time.monotonic()`), TTL 30/10 с (`config.py:2033`, `:2043`); фаза 1 уже ставит эти TTL=0. §1.3 п.8, §5.1, P3.9 (`--self` = два процесса, тест на лишнее чтение `banks`), риск в §7 |
| F2 (blocker) | G3-C допускает принятые расхождения, а G3-D требует нулей | принято | связь сделана механической: `deviated_requests`/`deviated_mismatch`/`temporal_diff` в P3.9 (5a), G3-D, текст под §5.3, Q2 |
| F3 (major) | P3.17 проверяется на полном корпусе без трека T | принято, вариант (a) | проверки P3.17–P3.20, P3.23 — с `--exclude analyzer_path=dateparser`, полный корпус — P3.24 и P3.21; зависимости §4 и критический путь §3.1 пересчитаны |
| F4 (major) | тай-брейк по UUID не переносится между БД, конфликт с RP-3 фазы 0 | принято | подтверждено 14 §0, §5 и строкой RP-3 фазы 0. Контентный `graph_tie_key`, один id патча (RP-3, graph-часть), SQL-часть RP-3 не трогает recall-SQL (проверка в P3.0/P3.4); тесты на копии с переставленными UUID в P3.0 и P3.11 (`TestGraphOrderAcrossUUIDs`); P3-D4, A3 |
| F5 (major) | SimpleProtocol ломает G3-D/G3-F; `Exec` шлёт параметры текстом | принято | P3.6: `QueryExecModeDescribeExec` аргументом запроса, `TestRecallParamOIDs` (через `pgconn.Prepare` и asyncpg `get_parameters()`, т.к. безымянные выражения не видны в `pg_prepared_statements`); SimpleProtocol убран из запасных путей; A2 |
| F6 (major) | G3-E «байты» против допуска 1 ULP; эталон на macOS | принято, вариант нормализации | G3-E = байты после нормализации float (≤1e-9), сырые байты — счётчик `bytes_diff_raw` под P3-D11; эталон Linux/glibc (§1.3 п.7, P3.0, P3.22 в Linux-VM на Mac). Порт glibc-`log`/`tanh` отклонён как несоразмерный |
| F7 (major) | журнал SQL покрывает выражения фазы 1 без голденов | принято | сетка C в P3.5 (банк/конфиг/удаление/alias/`list_tags`; `get_memories` и `visible_document_ids` уже в сетке B), P3.17 ← сетка C, правки фазы 1 — с `make gate-p1-cloud`; G3-B |
| F8 (major) | неполная форма вызова консолидации | принято | подтверждено `consolidator.py:3766-3810` и 17 §3.2–3.3. §1.1, P3.18 (≥100 `all_strict` + ≥100 `any`, AST-сверка аргументов), M3a |
| F9 (major) | E4 идёт через `CrossEncoderReranker._rerank`, который не портируется | принято | подтверждено `reranking.py:394-599`, `RANK_SCORE_PROVIDERS={typesafe,decision_model}`. Новая задача P3.23, срез `min_scores.reranker` в корпусе (P3.7), `internal/rerank` 120 → 320 строк, E4 в §5.1 |
| F10 (major) | оценки занижены | принято | P3.14 с жёстким лимитом, P3.15+P3.16 = 5 агент-дней по пути B, буфер P3.24 (2 дня); итог ≈30 агент-дней, ≈3 недели при трёх сессиях (§3.1) |
| F11 (minor) | P3.4 зависит от теговых билдеров P3.3 | принято в изменённом виде | билдеры уже в фазе 1 (P1.13), поэтому P3.4 зависит от предусловия фазы 1, а не от P3.3; P3.11 ← P3.3 (зеркальные фильтры) |
| F12 (minor) | P3.7 требует двух одинаковых построений снапшота | принято | снапшот строится один раз, sha256 дампа и канонического `hsdump` в `snapshots.lock`; запись консолидации — подшаг P3.7b (секрет или MAC-ONLY, свой бюджет токенов), P3.9 ← P3.7b. Проверку «replay с 0 промахов» не добавлял: она снова требовала бы детерминизма консолидации |
| F13 (minor) | нет `synchronize_seqscans=off`; `n_mod_since_analyze` ловит `llm_requests` | принято | P3.9 (1) использует `postgresql.exact.conf` фазы 0 и пишет `SHOW` в отчёт; проверка `n_mod_since_analyze` только по таблицам, которые читает recall; §2 п.4a, §7 |
| F14 (minor) | FlashRank качает модель при старте Python E1 | принято | подтверждено `cross_encoder.py:1286-1300`, `config.py:1697`, 17 F10/§6. P3.0 (6): предзагрузка в `$HS_CACHE/flashrank`, ключ cache dir в профилях, preflight падает без модели; MAC-ONLY как запасной путь |
| F15 (minor) | строки `llm_requests` от recall не сравниваются | принято в изменённом виде | записи буферизуются (`llm_trace.py:866-900`), поэтому сравнение идёт по всему прогону, а не по запросу: INSERT из журнала по `application_name`, кортежи фазы 2, счётчик `llmtrace_diff` (P3.9 (5b), G3-D, §1.2) |
| F16 (minor) | тест таймаута graph на 1 мс нестабилен | принято | подтверждено `link_expansion.py:347-363`, `:437-441`. P3.11: детерминированный хук `TimeoutError`, сравнение только выражения фолбэка, отдельная проверка `[]` для observation |
| F17 (minor) | повторная реализация `fromisoformat`/`tokenize_query` из фазы 1 | принято и расширено | подтверждено phase-1 P1.7, P1.8. Кроме `pyiso` и `pyre.SubNonWord` фаза 1 уже делает `internal/tags` (билдеры P1.13, fuzzy P1.28) — P3.3 сокращена до зеркальных фильтров; `pyfmt` 200 → 100, `tags` 700 → 200 строк; §2, §3, P3.2, P3.3, P3.4 |
| F18 (minor) | нет 504/499/`rerank.{prune,dedup}`/`metadata` и SDK-прогона recall | принято | подтверждено 01 §4.5 (504), §1.3. P3.19 (случаи в голденах, переключение splitproxy), G3-K |
| F19 (minor) | «нет итерации по map в выводе» линтером не проверить | принято | G3-I: `recall-compare --go-self` (два Go-процесса), `go_self_diff = 0`; пункт убран из критериев линтера |

Дополнительно в ходе правки (не из ревью): риск FMA-слияния на arm64 (§7), так как P3.22 гоняет Go в
Linux-VM на Mac (arm64), а облако — amd64.

Допущения, принятые при правке: Linux-VM на Mac (lima/OrbStack) доступна для P3.22; модель FlashRank
можно один раз скачать в песочницу или принести как кэш; строка RP-3 в `docs/deviations.md` фазы 0 будет
приведена к контентному ключу задачей P3.0, если фаза 0 оформила её иначе.
