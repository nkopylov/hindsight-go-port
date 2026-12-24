# Benchmarks: Hindsight (Python) and this port, side by side

Both servers run Hindsight 1.3.3's API over the same database with the same settings, on the same machine, one
after the other. The benchmark measures start time, memory, latency, throughput, CPU time and disk size. It does
not measure the quality of answers, and it uses no real model.

## Run it

You need Docker, Go (the version in `go.mod`) and about 5 GB of free disk. No API key is needed, and nothing is
sent to a paid service.

```sh
go run ./tools/hsload compare            # the full run, about 40 minutes; writes docs/benchmarks/v1.3.3/
go run ./tools/hsload compare --quick    # 3 minutes; shows only that everything works
go run ./tools/hsload compare-tables docs/benchmarks/v0.11.0/raw.json docs/benchmarks.md    # writes "Results" below
```

The workflow [Benchmark](../.github/workflows/benchmark.yml) does the full run on a GitHub runner (linux/amd64, 4 CPUs) and
keeps `raw.json` and `tables.md` as an artifact. It starts by hand or with a push to a branch `bench/run-*`.

`--rev COMMIT` measures another version of the port, `--help` lists the other options. The first run also builds
the Python image and downloads the data set.

For numbers worth quoting:
- Give Docker 4 CPUs or more. The server then has 2 CPUs of its own, and Postgres, the fake model and the client
  use the others. With fewer CPUs they all share, and the run says so.
- Stop other containers and heavy programs. The system load at the start and end of each round is recorded.

### Where the time goes

```sh
go run ./tools/hsload compare --profile    # about 15 minutes; writes runs/hsload-compare/profile/
```

This does not measure, it explains. For each kind of request it counts the statements, the round trips to Postgres and the calls
of the model on both servers, and how long each request waits for them. It also takes CPU and allocation profiles of the port.
The servers then reach Postgres and the fake model through a relay, and the port runs with `HINDSIGHT_GO_DEBUG_ADDR`; a normal
run has neither.

## What is compared

| | Hindsight (Python) | This port |
|---|---|---|
| Server | `hindsight-api-slim==1.3.3`, the unmodified wheel from PyPI | built from this repository with the flags of a release |
| Dependencies | the versions of upstream's own lock file for 1.3.3 ([list](../tools/hsload/compare/requirements.txt)) | `go.mod` |
| Image | `python:3.11-slim`, the base image upstream uses ([Dockerfile](../tools/hsload/compare/python.Dockerfile)) | the release image ([Dockerfile](../Dockerfile)) |
| Limits | 2 CPUs, 2 GB of memory | the same |

A third column, `python-2-workers`, is the Python server with `HINDSIGHT_API_WORKERS=2`. The default is one
process, which uses little more than one CPU. Two processes are the fairer opponent at 8 requests at a time, and they need
more memory.

**Settings.** Both servers get exactly these variables; everything else is at its default:

| Variable | Value |
|---|---|
| `HINDSIGHT_API_HOST`, `HINDSIGHT_API_PORT`, `TZ` | `0.0.0.0`, `8888`, `UTC` |
| `HINDSIGHT_API_DATABASE_URL` | the benchmark's Postgres |
| `HINDSIGHT_API_WORKER_ID` | `benchmark` |
| `HINDSIGHT_API_LLM_PROVIDER`, `_MODEL`, `_API_KEY`, `_BASE_URL` | `openai`, `gpt-4o-mini`, `benchmark`, the fake model |
| `HINDSIGHT_API_EMBEDDINGS_PROVIDER`, `_OPENAI_MODEL`, `_OPENAI_API_KEY`, `_OPENAI_BASE_URL` | `openai`, `text-embedding-3-small`, `benchmark`, the fake model |
| `HINDSIGHT_API_RERANKER_PROVIDER` | `rrf` (no model) |
| `HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION` | `false`, so that background work started by one measurement does not run into the next |

**Postgres** is the `pgvector/pgvector:0.8.7-pg18` image with its default settings, the same container for all servers.

**The fake model** answers chat and embedding requests over HTTP at once and always the same way. Neither server loads a
model for text or embeddings in its own process. Both do run Hindsight's small built-in date model: Python in a
child process, the port in the server process.

**Data.** Conversations 1 to 5 of [LoCoMo](https://github.com/snap-research/locomo) (long chats between two people,
made for testing agent memory; CC BY-NC 4.0, downloaded and not part of this repository). The Python server stores
them once in one bank and consolidates them. That database is dumped and restored once, and every start gets a file
copy of it, so both servers see the same rows, indexes and statistics. The queries are the data set's own questions
about these conversations: those that name a month or a year count as "with a date". The texts that are stored during
the measurement are pieces of six messages from the other conversations.

## How it is measured

- **Order.** Python, Go, Python with 2 workers, then again from the start, so that a slow drift of the machine hits all of them. Each
  round starts the server anew on a fresh copy of the database.
- **Start.** From the moment the server program is executed to the first answer 200 on `/health`, asked every
  5 ms. The database is already at the 1.3.3 schema; a second row starts on an empty one. The files are in the
  disk cache: the first start of each server is discarded.
- **Memory.** Read from Linux for every process in the server's container. RSS counts a page shared by two
  processes twice, PSS splits it. Python has at least two processes, so both numbers and the main process alone are given.
- **Latency.** From sending a request to the last byte of the answer, on one kept-alive connection over loopback.
  10 requests before each measurement are discarded.
- **Concurrency.** 8 clients, each sending its next request when it has the answer to the last one.
- **CPUs.** The server's 2 CPUs are the two threads of one core where the machine has such cores, so no other container
  runs on the same core. With 4 CPUs, Postgres, the fake model and the client share the 2 others. That does not disturb
  the server, and with one request at a time there is little to wait for. With 8 at a time Postgres can be the
  limit instead of the server, which hides a part of the difference between the servers. The tables show how busy both groups of CPUs
  were: where the second group is near 100%, requests/s measure Postgres and not the server.
- **CPU time.** User and system time of the server's container during a measurement, divided by its requests.
  Postgres is counted separately. Background work of the server is included; the idle row shows how much that is.
- **Same work.** Every recall and reflect answer is compared between the servers, request by request. Equal scores are
  common in recall, and Hindsight leaves their order to chance or to the order of the database rows, which changes what
  fits into the answer. The port orders them by their content. So no two processes return quite the same memories, and the
  table also compares Python with itself. The port differs from Python more than Python from itself, because some of
  Python's order repeats on copies of one database.
  To check that nothing else differs, the benchmark was also run once with Python patched to order equal scores by content
  ([patches](../harness/refpatch), hash seed 0; 2 rounds on a Mac): all 480 recall answers and all 240 reflect answers of the
  two servers were identical.
- Nothing is dropped except the warm-up. Failed requests are counted, and one is enough to fail the run.

## What is not equal

- **The versions differ.** Python is 1.3.3, the port follows 1.4.1. Only knowledge banks were measured against 1.4.1
  ([v0.8.0](releases/v0.8.0.md#speed)).
- **The port lacked a few features** when this was measured, such as the decision model. Switching knowledge banks off in Python made no difference in
  a test run.
- **The size of the published image** was read from the registry for v0.9.0. The benchmark of v0.4.0 to v0.9.0 pulled the image of
  v0.3.0 by mistake, so their tables say 29.8 MB.
- **In favour of Python:** its code is compiled to bytecode when the image is built, which upstream's image does
  not do, and the embedded Postgres that upstream's image contains is left out.
- **In favour of the port:** 2 CPUs are more than one Python process can use, see `python-2-workers`.
- **In favour of Python, on two threads of one core:** they are slower together than two cores. The port spreads its work
  over both, one Python process mostly uses one.
- **A model that answers at once** makes the server's own time visible. With a real model, retain and reflect take
  seconds on both servers, and most of the difference disappears.

## Earlier versions

Median time of each version against Python 1.3.3 in the same run. The machines differ, so compare the percentages and not the
milliseconds of different runs. All tables are in [`benchmarks/`](benchmarks).

| | v0.3.0 | v0.3.1 | v0.8.0 | v0.9.0 | v0.10.0 | v0.11.0 |
|---|---|---|---|---|---|---|
| Recall, no date | 26% slower | 26% faster | 43% faster | 42% faster | 41% faster | 44% faster |
| Recall, with a date | 31% slower | 23% faster | 42% faster | 41% faster | 42% faster | 42% faster |
| Reflect | 50% slower | 30% faster | 44% faster | 44% faster | 44% faster | 45% faster |
| Retain | 26% faster | 29% faster | 34% faster | 33% faster | 34% faster | 30% faster |
| Memory after start | 141 MB | 145 MB | 93 MB | 95 MB | 94 MB | 94 MB |
| Start, database ready | 1.96 s | 1.15 s | 0.2 s | 0.2 s | 0.2 s | 0.2 s |

v0.3.1 was measured twice on one day, on two machines ([first](benchmarks/v1.3.3/tables.md),
[second](benchmarks/v1.3.3-repeat/tables.md)); the second gave 23%, 21%, 30% and 27%. In that run Python was better in one
figure: retain with 8 requests at a time, p95, 356 ms against 454 ms. Postgres is the limit there.

## The release v0.3.0

v0.3.0 is **slower than Python** at recall and reflect. The same benchmark, with the port built from the tag `v0.3.0`
(2026-12-21, AMD EPYC 7763; [tables](benchmarks/v0.3.0/tables.md), [samples](benchmarks/v0.3.0/raw.json)):

| | Hindsight (Python) 1.3.3 | Port v0.3.0 | Port against Python |
|---|---|---|---|
| Recall, no date, p50 | 81.1 ms | 102 ms | 26% slower |
| Recall, with a date, p50 | 92.8 ms | 122 ms | 31% slower |
| Reflect, p50 | 190 ms | 284 ms | 50% slower |
| Retain, p50 | 81.8 ms | 60.4 ms | 26% faster |
| CPU time per recall, no date / with a date | 43.0 / 47.7 ms | 67.4 / 80.0 ms | 1.6 / 1.7 times as much |
| CPU time per reflect | 115 ms | 232 ms | 2.0 times as much |
| CPU time per retain | 32.9 ms | 16.6 ms | half |
| Memory, idle after start | 360 MB | 141 MB | 2.6× better |
| Start, database ready | 4.48 s | 1.96 s | 2.3× better |

This machine is slower than the one under Results, so compare the columns of one table, not the two tables. The
[catch-up log](catchup-log.md#l3-text2date) lists what was changed since.

## Results

Tables from `docs/benchmarks/v0.11.0/raw.json`, which holds every sample.

### Summary

Medians of all rounds; p95 is over all requests of a kind.

| | Hindsight (Python) 1.3.3 | Python, 2 workers | This port | Port against Python |
|---|---|---|---|---|
| Start, database ready | 4.25 s | – | 0.17 s | 25.0× better |
| Memory, idle after start (all processes, RSS) | 361 MB | 875 MB | 94.1 MB | 3.8× better |
| Memory, idle after the load (all processes, RSS) | 458 MB | 1046 MB | 140 MB | 3.3× better |
| Recall, no date, p50 | 80.1 ms | 79.6 ms | 44.9 ms | 1.8× better |
| Recall, no date, p95 | 91.0 ms | 91.9 ms | 55.5 ms | 1.6× better |
| Recall, with a date, p50 | 92.7 ms | 92.3 ms | 53.5 ms | 1.7× better |
| Recall, with a date, p95 | 111 ms | 111 ms | 69.9 ms | 1.6× better |
| Reflect, p50 | 182 ms | 182 ms | 100.0 ms | 1.8× better |
| Reflect, p95 | 206 ms | 207 ms | 118 ms | 1.7× better |
| Retain, p50 | 77.8 ms | 78.3 ms | 54.7 ms | 1.4× better |
| Retain, p95 | 90.7 ms | 90.5 ms | 64.5 ms | 1.4× better |
| Recall, no date, 8 at a time, requests per second | 21.5 | 23.0 | 30.7 | 1.4× better |
| Recall, with a date, 8 at a time, requests per second | 19.2 | 20.5 | 26.3 | 1.4× better |
| Reflect, 8 at a time, requests per second | 8.84 | 10.3 | 18.0 | 2.0× better |
| Retain, 8 at a time, requests per second | 22.5 | 22.7 | 26.1 | 1.2× better |
| CPU time per request: recall, no date | 40.9 ms | 41.4 ms | 17.3 ms | 2.4× better |
| CPU time per request: recall, with a date | 46.6 ms | 46.7 ms | 21.3 ms | 2.2× better |
| CPU time per request: reflect | 110 ms | 112 ms | 48.4 ms | 2.3× better |
| CPU time per request: retain | 28.4 ms | 29.0 ms | 11.4 ms | 2.5× better |
| Installed size (virtualenv, binary) | 1186 MB | – | 66.0 MB | 18.0× better |
| Image, compressed (upstream's `-slim`, ours) | 526 MB | – | 56.9 MB | 9.3× better |

### Where Python is better

Every figure where the port is behind, however little:

In none of the figures of the summary, nor at p50 and p95 with several requests at a time.

### Machine and versions

- Measured: 2026-12-24T13:23:45Z
- CPU: INTEL(R) XEON(R) PLATINUM 8573C, amd64, 4 CPUs
- CPUs of the server: 0,1
- CPUs of Postgres, the fake model and the client: 2,3
- System: Ubuntu 26.04.1 LTS 29.4.2, Linux 7.0.0-1024-azure
- Python server: hindsight-api-slim 1.3.3 on Python 3.11.18
- Port: e52a9149ed7a39ba00aa01562737a917765c3d0d, go version go1.26.12 linux/amd64
- Postgres: PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit

### All tables

2026-12-24T13:23:45Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `e52a9149ed7a39ba00aa01562737a917765c3d0d`.
INTEL(R) XEON(R) PLATINUM 8573C, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1125 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 2.24, 2.46, 2.67, 2.25, 2.36, 3.05, 3.02, 2.93, 2.85, 2.53, 2.15, 3.04, 2.36, 2.82, 2.96.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.25 (4.23–4.40) | 0.17 (0.17–0.18) | – |
| empty database, 5 starts | 4.68 (4.63–4.69) | 0.28 (0.28–0.29) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–361) | 94 (94–95) | 875 (875–876) |
| idle after start, RSS, main process | 303 (303–304) | 94 (94–95) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 94 (94–95) | 763 (763–764) |
| after the first recall, RSS, all processes | 415 (415–416) | 96 (95–97) | 930 (929–930) |
| after the first recall, RSS, main process | 355 (355–356) | 96 (95–97) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (398–399) | 96 (95–97) | 817 (817–818) |
| at the end of the load, RSS, all processes | 458 (457–458) | 140 (139–142) | 1046 (1045–1048) |
| at the end of the load, RSS, main process | 397 (397–398) | 140 (139–142) | 140 (140–140) |
| at the end of the load, PSS, all processes | 441 (441–442) | 140 (139–142) | 925 (924–927) |
| idle after the load, RSS, all processes | 458 (457–458) | 140 (139–142) | 1046 (1045–1048) |
| idle after the load, RSS, main process | 397 (397–398) | 140 (139–142) | 140 (140–140) |
| idle after the load, PSS, all processes | 441 (441–442) | 140 (139–142) | 925 (924–927) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 80.1 | 44.9 | 79.6 |
| recall, no date, p95 of 400 | 91.0 | 55.5 | 91.9 |
| recall, no date, max of 400 | 118.5 | 76.9 | 113.2 |
| recall, no date, p50 of each round (min–max) | 79.7 (78.8–81.8) | 44.9 (44.1–46.3) | 79.4 (78.8–80.9) |
| recall, with a date, p50 of 400 | 92.7 | 53.5 | 92.3 |
| recall, with a date, p95 of 400 | 111.4 | 69.9 | 110.5 |
| recall, with a date, max of 400 | 131.3 | 74.2 | 123.8 |
| recall, with a date, p50 of each round (min–max) | 92.7 (91.3–94.5) | 53.6 (52.3–54.5) | 91.7 (90.2–95.0) |
| reflect, p50 of 400 | 182.0 | 100.0 | 182.5 |
| reflect, p95 of 400 | 206.2 | 118.3 | 206.5 |
| reflect, max of 400 | 258.5 | 146.2 | 220.2 |
| reflect, p50 of each round (min–max) | 180.6 (179.4–189.2) | 100.0 (98.0–101.8) | 182.6 (180.3–186.4) |
| retain, p50 of 400 | 77.8 | 54.7 | 78.3 |
| retain, p95 of 400 | 90.7 | 64.5 | 90.5 |
| retain, max of 400 | 162.5 | 77.1 | 119.6 |
| retain, p50 of each round (min–max) | 77.3 (76.7–80.7) | 54.6 (53.8–56.2) | 77.5 (77.0–80.3) |
| first recall after a start | 270 (258–273) | 68 (65–70) | 268 (262–278) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 22 (21–22) | 31 (30–31) | 23 (21–23) |
| recall, no date, p50 | 359.2 | 252.0 | 329.8 |
| recall, no date, p95 | 507.8 | 340.9 | 503.5 |
| recall, with a date, requests/s | 19 (19–20) | 26 (26–27) | 21 (20–21) |
| recall, with a date, p50 | 399.6 | 292.6 | 381.2 |
| recall, with a date, p95 | 547.3 | 404.1 | 532.8 |
| reflect, requests/s | 9 (8–9) | 18 (18–18) | 10 (10–10) |
| reflect, p50 | 903.2 | 445.6 | 812.5 |
| reflect, p95 | 1047.1 | 555.8 | 1079.2 |
| retain, requests/s | 22 (22–23) | 26 (25–27) | 23 (22–23) |
| retain, p50 | 344.9 | 300.5 | 347.0 |
| retain, p95 | 456.2 | 380.0 | 452.8 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 56 (53–56) | 29 (29–32) | 69 (62–71) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 85 (83–86) | 99 (99–100) | 91 (84–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 56 (55–58) | 32 (32–33) | 69 (64–74) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 86 (85–87) | 100 (99–100) | 92 (88–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 57 (57–57) | 49 (49–51) | 87 (80–88) |
| reflect, the CPUs of Postgres, the fake model and the client | 54 (52–54) | 98 (98–99) | 64 (60–65) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 34 (33–34) | 16 (15–16) | 43 (41–44) |
| retain, the CPUs of Postgres, the fake model and the client | 94 (90–95) | 99 (99–99) | 97 (96–98) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 40.9 (40.8–42.0) | 17.3 (16.7–17.4) | 41.4 (40.5–42.4) |
| recall, no date: Postgres, for comparison | 52.1 (51.1–52.3) | 41.3 (40.2–41.8) | 51.8 (51.2–52.5) |
| recall, with a date | 46.6 (46.0–48.0) | 21.3 (21.1–21.6) | 46.7 (45.6–48.3) |
| recall, with a date: Postgres, for comparison | 60.4 (60.0–61.6) | 53.3 (52.1–54.5) | 60.2 (59.5–61.6) |
| reflect | 110.4 (109.6–115.1) | 48.4 (47.9–48.7) | 111.6 (109.2–114.7) |
| reflect: Postgres, for comparison | 63.0 (62.8–65.2) | 50.5 (49.4–51.2) | 63.9 (62.5–64.7) |
| retain | 28.4 (28.0–29.9) | 11.4 (11.1–12.4) | 29.0 (28.3–30.1) |
| retain: Postgres, for comparison | 49.1 (48.8–51.2) | 45.2 (43.9–46.6) | 50.0 (49.8–51.0) |
| recall, no date, concurrency 8 | 50.2 (49.1–51.4) | 18.2 (18.0–18.8) | 59.2 (57.1–61.4) |
| recall, no date, concurrency 8: Postgres, for comparison | 73.1 (72.4–74.3) | 59.9 (59.6–60.7) | 74.5 (73.3–74.6) |
| recall, with a date, concurrency 8 | 56.5 (55.4–58.4) | 23.2 (22.8–23.6) | 65.9 (64.4–69.4) |
| recall, with a date, concurrency 8: Postgres, for comparison | 83.9 (83.5–84.4) | 71.0 (70.2–71.8) | 84.7 (83.4–85.4) |
| reflect, concurrency 8 | 126.8 (125.4–131.5) | 53.1 (52.1–54.0) | 166.3 (161.9–173.3) |
| reflect, concurrency 8: Postgres, for comparison | 87.8 (87.5–89.5) | 73.3 (72.7–75.1) | 88.1 (86.9–90.5) |
| retain, concurrency 8 | 28.4 (28.1–28.9) | 11.2 (11.1–11.3) | 36.9 (34.5–37.8) |
| retain, concurrency 8: Postgres, for comparison | 77.1 (75.7–78.8) | 71.3 (68.1–73.9) | 80.2 (78.5–81.1) |
| idle, ms of CPU per second | 4.0 (3.7–4.4) | 3.0 (3.0–3.2) | 7.9 (7.7–8.6) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 79.9% | 46.9% | 74.9% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 83.7% | 50.9% | 79.4% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.3% | 85.7% | 54.5% | 92.2% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 90.9% | 61.3% | 94.1% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.1% | 84.4% | 53.6% | 89.3% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 88.8% | 62.7% | 90.4% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 66.0 |
| go measured image files | 123.9 |
| go published image compressed | 56.9 |
| go published image files | 123.4 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.

## Not measured

- Machines other than the one named under Results; long runs of hours; banks much larger than a few thousand memories.
- Start with cold disk caches, for example the first start after a reboot.
- MCP requests, background consolidation, and a real model.
