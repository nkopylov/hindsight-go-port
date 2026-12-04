# Deviations from Hindsight 1.3.0 (47831d5)

Every intentional behavioural difference between this port and the Python original.
An entry is required before a gate may accept a mismatch.

| # | Area | Original behaviour | Port behaviour | Reason | Test that pins it |
|---|------|--------------------|----------------|--------|-------------------|

## Reference patches

Patches applied only to the reference copy in `.venv-ref` (D5); never to `reference/`.

| # | Area | Original behaviour | Port behaviour | Reason | Test that pins it |
|---|------|--------------------|----------------|--------|-------------------|
| RP-1 | Python hash seed | prod: random `PYTHONHASHSEED`, so `set`/`frozenset` iteration order varies per process | `PYTHONHASHSEED=0` in every reference profile (`harness/profiles/{exact,exact-mock,prod}.env`) | tie order of `set` iteration (05 §9 #1-2); no effect on prod beyond tie order | `internal/harness/proc` `TestRepoProfiles`; H6 |

## Harness

Harness-only differences from production; they do not change production or the Go server.

| # | Area | Original behaviour | Port behaviour | Reason | Test that pins it |
|---|------|--------------------|----------------|--------|-------------------|
| H-5 | Reference environment | prod venv: `python3 -m venv` + `pip install`, no lock; Ubuntu CPython 3.12.3; PG 18.7 / pgvector 0.8.7 from pg0-embedded 0.18.1 | `.venv-ref` built by `uv` from the prod freeze (17 Appendix A, `--no-deps`, pip 26.3 seeded) with `hindsight-api-slim==1.3.0` as the PyPI wheel (not the submodule at 47831d5); uv-managed CPython 3.12.3 (python-build-standalone); PG 18.7 / pgvector 0.8.7 unpacked by pg0 0.18.1; installer recorded as `uv` | reference = prod, not `uv.lock` and not HEAD (17 F1, Appendix A); wheel files = `git archive v1.3.0` (18, P0.2) | `scripts/harness/doctor.sh` vs `harness/ref/doctor.expected.json` (G0.3), `harness/ref/hindsight_api.sha256`; prod sha256 in P0.15 |
| H-7 | Python oracle (D2 fuzzing) | Python accepts lone surrogates (`"\ud800"` from JSON) in every string function | the oracle refuses them as `ProtocolError` in requests and `OracleEncodeError` in results; seeds and fuzz inputs are valid UTF-8 only | Go strings cannot carry them and the JSON-lines protocol would turn them into U+FFFD (09 §5.2; 04 §11); the HTTP-layer handling is open question 01 | `tools/pyoracle/selftest.py` (protocol case `\ud800`), `testdata/oracle/seeds/**` |
| H-C19 | Python oracle, `strftime` | prod (CPython 3.12.3, Ubuntu glibc) prints `%Y` unpadded below year 1000 (`March 07 999`) | the macOS reference venv pads (`March 07 0999`); the oracle reports `strftime_pads_year` in `_ctl.info`; Go follows glibc, and `strftime` fuzz with year < 1000 is compared only against a Linux oracle | CPython delegates `strftime` to the platform libc (C19, 18 §P0.13) | `tools/pyoracle/selftest.py` C19 line; phase-1 `pyfmt` fuzz gate |
| H-4 | Record/replay proxy, LLM latency | chat answers arrive whenever OpenRouter finishes | `hsreplay --llm-reply-delay 150ms` in exact-mode replays: a chat answer leaves no earlier than 150 ms after arrival (embeddings immediate); the delay never enters a request body | makes chunk extraction in the streaming retain complete in submission order (14 §4.1 #1, §7.7); whether it is load-bearing is measured by H7 (P0.20) | `internal/harness/replay` `TestReplyDelayChatOnly`; G0.9 / G0.10 (H6, H7) |
| H-8 | Prompt goldens, clock | reflect prompts read the wall clock (`datetime.now(tz)` in `_current_datetime`, minute precision) | `tools/prompts/render_goldens.py` replaces `reflect.prompts.datetime` with a frozen subclass: `now` from the case, default `2026-11-08T06:35:27.123456Z`; no libfaketime | goldens must not depend on the host or the run time (09 §5.2) | G0.5 `render_goldens.py --check` |
| H-1 | Embeddings transport | provider `openrouter` with the hard-coded `https://openrouter.ai/api/v1` | provider `openai`, `EMBEDDINGS_OPENAI_MODEL=openai/text-embedding-3-small`, `EMBEDDINGS_OPENAI_BASE_URL` = proxy (`harness/profiles/*.env`) | `openrouter` cannot be redirected; `openai` builds the same request (14 §7.1) | C5, C6; `hsrun doctor` (names exist in 1.3.0 `config.py`) |
| H-2 | Query analyzer locales | `QUERY_ANALYZER_LANGUAGES` unset (all dateparser locales, 17 F2) | `en,ru,de` in all reference profiles | D7: Go ports ru/en/de only; user decision Q1 open | C9 |
| H-3 | Exact-mode knobs | prod concurrency, retries, timeouts, maintenance intervals, per-bank HNSW | `harness/profiles/exact.env`: concurrency 1, `WORKER_MAX_SLOTS=1` + `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`, `WORKER_MAX_RETRIES=0`, `EMBEDDINGS_MAX_RETRIES=0` (chat retries at the prod default), `VECTOR_INDEX_MIN_ROWS=1e9`, maintenance intervals `1e9`, `DB_STATEMENT_TIMEOUT=0`, `LLM_TIMEOUT`/`REFLECT_LLM_TIMEOUT` 900 s, `*_WALL_TIMEOUT` 3600 s; Postgres `harness/pg/postgresql.exact.conf` (14 §5, plus pg0's `shared_buffers=256MB`, `work_mem=64MB`) | determinism (14 §9); none of these reaches a request body | `hsrun doctor`, `pgctl` `TestClusterOnHarnessClock`, C8, C20 |
| H-14 | Frozen clock support (P0.3) | prod starts on the real clock: FlashRank downloads its model over TLS into `/tmp` even with reranking off; CPython timed waits run normally | `RERANKER_FLASHRANK_CACHE_DIR` = `runs/cache/flashrank`, pre-fetched by `hsrun` on the real clock (a frozen clock fails TLS: "certificate is not yet valid"); on macOS a second preload `harness/faketime/darwin_condwait.c` turns `pthread_cond_timedwait` deadlines back into relative waits against the faked clock | without it macOS CPython takes GIL/`Lock.acquire(timeout)` deadlines from the frozen (past) wall clock and spins: retain did not finish in 10 min, with it `check-clock` takes 11 s (18 §P0.3); reranking stays off, so the model is never used | `hsrun check-clock` (G0.2), `proc` `TestPythonUnderPreload` (`Event.wait(0.3)` waits 0.3 s) |
| H-15 | Postgres collation on macOS | prod: glibc `en_US.UTF-8` | same locale name via `initdb --locale=en_US.UTF-8`, but macOS libc collates UTF-8 differently from glibc | the harness also runs on the Mac (MAC-ONLY recording) | text `ORDER BY` in recordings made on macOS may differ from Linux replays; compare Linux vs Mac dumps in P0.19a/P0.20 before trusting cross-platform replays |
