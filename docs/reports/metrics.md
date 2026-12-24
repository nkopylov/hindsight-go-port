# Metrics and JSON logs (0.5.0)

`/metrics` of the server and the worker, compared with Hindsight 1.4.0. What is left out, and why: DV-MT1 to DV-MT3
in [`deviations.md`](../deviations.md).

## Same calls, both collectors

`testdata/golden/metrics/calls.json` lists 27 calls. `tools/pyoracle/metrics_golden.py` replays them on Python's
collector, `internal/metrics` `TestExpositionGolden` on the port's. Names, HELP, TYPE, labels, bucket bounds and
values are equal, with the default settings and with tenant, bank and backlog labels on and diagnostic phases off.

To make the golden files again, from `testdata/golden/metrics`, with a Python that has `hindsight_api`:

```sh
export HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai HINDSIGHT_API_RERANKER_PROVIDER=rrf
python ../../../tools/pyoracle/metrics_golden.py < calls.json > default.prom
HINDSIGHT_API_METRICS_INCLUDE_TENANT=true HINDSIGHT_API_METRICS_INCLUDE_BANK_ID=true \
  HINDSIGHT_API_METRICS_BACKLOG_ENABLED=true HINDSIGHT_API_RECALL_DIAGNOSTIC_PHASES=false \
  python ../../../tools/pyoracle/metrics_golden.py < calls.json > labels.prom
```

`HS_ORACLE=1 HS_REF_PY=<that python> go test ./internal/metrics ./internal/jsonlog` compares with a live Python.

## Same requests, both servers

Python and the port ran side by side on macOS, each on a new database, with `cmd/hsfakellm -reflect` as LLM and
embeddings and the same requests: retain (new, repeated, several documents, async), recall (plain, with every
include, refused, of a missing bank), reflect, consolidation. Further rounds had separate workers, LLM faults (HTTP
500 once, broken JSON once, HTTP 400 and broken JSON for good) and a client that left during a retain.

| Difference | Why |
|---|---|
| Python only: recall phases `backend_acquisition`, `hydrate_results`, `mw_and_routing` | DV-MT1 |
| Python only: `python_gc_*`, `python_info`, `hindsight_event_loop_*` | the Python runtime |
| Different counts: `hindsight_db_pool_acquire_wait_seconds`, `hindsight_retain_phase_calls_total{phase="pg.acquire"}` | the port takes connections at other moments: 489 and 529 in the first round |
| Different token sums of reflect, below 2 % (output tokens: 53 and 62), and of consolidation, below 0.1 % | the retained texts named different people on the two servers, so that a fault set for one did not count for the other |

Every other series and label was in both, and every other counter that did not depend on polling had the same value:
operations with their outcomes, LLM calls with failed attempts, documents, phases, batch failures with their error
class, and the backlog.

All 16 metrics in the PromQL of the three Grafana dashboards of Hindsight 1.4.0 are in the port's output.

A Prometheus server then scraped the port under load, with a few requests that ended in 404 and 500, and ran the 49
queries of the dashboards, with their variables filled in: all 49 returned data. The dashboards were not opened in
Grafana.

## Cost

`go test -bench . ./internal/metrics` on an Apple M5 Pro: 3.1 µs and 4 allocations for all the series of one recall
(25 phases, 4 connections, the operation, the HTTP request), 0.2 µs for one LLM call. No request makes an additional
database query: the count behind `outcome="no_facts"` was already made. The backlog is counted every 30 seconds, only
with `METRICS_BACKLOG_ENABLED`.
