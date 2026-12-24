# Benchmarks: Hindsight (Python) and this port, side by side

Hindsight 1.4.1 and v0.13.1 of this port run over the same database with the same settings, on the same machine, one
after the other. The benchmark measures start time, memory, latency, throughput, CPU time and disk size. It does
not measure the quality of answers, and it uses no real model.

## Run it

You need Docker, Go (the version in `go.mod`) and about 5 GB of free disk. No API key is needed, and nothing is
sent to a paid service.

```sh
go run ./tools/hsload compare            # the full run, about 40 minutes; writes runs/hsload-compare/full/
go run ./tools/hsload compare --quick    # 3 minutes; shows only that everything works
go run ./tools/hsload compare-tables docs/benchmarks/v0.13.1/raw.json docs/benchmarks.md    # writes "Results" below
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
| Server | `hindsight-api-slim==1.4.1`, the unmodified wheel from PyPI | built from this repository with the flags of a release |
| Dependencies | the versions of upstream's own lock file for 1.4.1 ([list](../tools/hsload/compare/requirements.txt)) | `go.mod` |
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
  5 ms. The database is already at the current schema; a second row starts on an empty one. The files are in the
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
  ([patches](../harness/refpatch), hash seed 0; 2 rounds on a Mac, with Hindsight 1.3.3): all 480 recall answers and all 240 reflect answers of the
  two servers were identical.
- Nothing is dropped except the warm-up. Failed requests are counted, and one is enough to fail the run.

## What is not equal

- **The port lacks a few features,** see the [differences](../README.md#differences-from-hindsight). Switching knowledge banks off
  in Python made no difference in a test run.
- **In favour of Python:** its code is compiled to bytecode when the image is built, which upstream's image does
  not do, and the embedded Postgres that upstream's image contains is left out.
- **In favour of the port:** 2 CPUs are more than one Python process can use, see `python-2-workers`.
- **In favour of Python, on two threads of one core:** they are slower together than two cores. The port spreads its work
  over both, one Python process mostly uses one.
- **A model that answers at once** makes the server's own time visible. With a real model, retain and reflect take
  seconds on both servers, and most of the difference disappears.

Earlier versions, all measured against Hindsight 1.3.3, are in the [history](benchmarks/history.md).

## Results

Tables from `docs/benchmarks/v0.13.1/raw.json`, which holds every sample.

### Summary

Medians of all rounds; p95 is over all requests of a kind.

| | Hindsight (Python) 1.4.1 | Python, 2 workers | This port | Port against Python |
|---|---|---|---|---|
| Start, database ready | 4.01 s | – | 0.15 s | 26.1× better |
| Memory, idle after start (all processes, RSS) | 361 MB | 876 MB | 94.2 MB | 3.8× better |
| Memory, idle after the load (all processes, RSS) | 459 MB | 1048 MB | 143 MB | 3.2× better |
| Recall, no date, p50 | 63.5 ms | 62.7 ms | 35.3 ms | 1.8× better |
| Recall, no date, p95 | 72.4 ms | 71.8 ms | 43.7 ms | 1.7× better |
| Recall, with a date, p50 | 71.6 ms | 71.2 ms | 41.2 ms | 1.7× better |
| Recall, with a date, p95 | 86.3 ms | 87.4 ms | 52.8 ms | 1.6× better |
| Reflect, p50 | 144 ms | 144 ms | 78.9 ms | 1.8× better |
| Reflect, p95 | 181 ms | 171 ms | 92.8 ms | 2.0× better |
| Retain, p50 | 63.6 ms | 64.3 ms | 41.8 ms | 1.5× better |
| Retain, p95 | 78.5 ms | 80.2 ms | 49.3 ms | 1.6× better |
| Recall, no date, 8 at a time, requests per second | 26.1 | 28.3 | 39.6 | 1.5× better |
| Recall, with a date, 8 at a time, requests per second | 24.8 | 26.3 | 34.2 | 1.4× better |
| Reflect, 8 at a time, requests per second | 10.7 | 13.3 | 22.5 | 2.1× better |
| Retain, 8 at a time, requests per second | 27.6 | 27.6 | 33.7 | 1.2× better |
| CPU time per request: recall, no date | 32.0 ms | 31.4 ms | 12.6 ms | 2.5× better |
| CPU time per request: recall, with a date | 34.9 ms | 36.3 ms | 15.8 ms | 2.2× better |
| CPU time per request: reflect | 87.5 ms | 87.5 ms | 38.0 ms | 2.3× better |
| CPU time per request: retain | 25.2 ms | 25.3 ms | 9.07 ms | 2.8× better |
| Installed size (virtualenv, binary) | 1186 MB | – | 68.1 MB | 17.4× better |
| Image, compressed (upstream's `-slim`, ours) | 515 MB | – | 64.4 MB | 8.0× better |

### Where Python is better

Every figure where the port is behind, however little:

In none of the figures of the summary, nor at p50 and p95 with several requests at a time.

### Machine and versions

- Measured: 2026-12-24T20:12:50Z
- CPU: AMD EPYC 9V45 96-Core Processor, amd64, 4 CPUs
- CPUs of the server: 0,1
- CPUs of Postgres, the fake model and the client: 2,3
- System: Ubuntu 26.04.1 LTS 29.4.2, Linux 7.0.0-1024-azure
- Python server: hindsight-api-slim 1.4.1 on Python 3.11.18
- Port: 4ebc7301f02ed6bc140874d6f822f79b4407003f, go version go1.26.12 linux/amd64
- Postgres: PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit

### All tables

2026-12-24T20:12:50Z; hindsight-api-slim 1.4.1 on Python 3.11.18; Go port at `4ebc7301f02ed6bc140874d6f822f79b4407003f`.
AMD EPYC 9V45 96-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1118 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.61, 2.08, 2.84, 2.69, 2.49, 3.25, 3.24, 1.88, 4.48, 3.20, 2.63, 2.62, 2.26, 3.22, 2.66.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.01 (3.78–4.30) | 0.15 (0.15–0.17) | – |
| empty database, 5 starts | 4.41 (4.33–4.54) | 0.25 (0.24–0.25) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–361) | 94 (93–96) | 876 (875–876) |
| idle after start, RSS, main process | 303 (303–303) | 94 (93–96) | 141 (141–141) |
| idle after start, PSS, all processes | 344 (344–345) | 94 (93–96) | 764 (763–764) |
| after the first recall, RSS, all processes | 416 (415–416) | 97 (96–98) | 930 (930–931) |
| after the first recall, RSS, main process | 356 (356–356) | 97 (96–98) | 141 (141–141) |
| after the first recall, PSS, all processes | 399 (399–399) | 97 (96–98) | 819 (818–819) |
| at the end of the load, RSS, all processes | 459 (458–459) | 143 (139–143) | 1048 (1047–1049) |
| at the end of the load, RSS, main process | 398 (397–399) | 143 (139–143) | 141 (141–141) |
| at the end of the load, PSS, all processes | 442 (441–443) | 143 (139–143) | 928 (927–929) |
| idle after the load, RSS, all processes | 459 (458–459) | 143 (139–143) | 1048 (1047–1049) |
| idle after the load, RSS, main process | 398 (397–399) | 143 (139–143) | 141 (141–141) |
| idle after the load, PSS, all processes | 442 (441–443) | 143 (139–143) | 928 (927–929) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 63.5 | 35.3 | 62.7 |
| recall, no date, p95 of 400 | 72.4 | 43.7 | 71.8 |
| recall, no date, max of 400 | 83.3 | 52.3 | 80.2 |
| recall, no date, p50 of each round (min–max) | 63.9 (59.9–67.0) | 34.8 (34.1–37.6) | 61.7 (59.9–66.4) |
| recall, with a date, p50 of 400 | 71.6 | 41.2 | 71.2 |
| recall, with a date, p95 of 400 | 86.3 | 52.8 | 87.4 |
| recall, with a date, max of 400 | 100.4 | 58.8 | 108.4 |
| recall, with a date, p50 of each round (min–max) | 70.9 (69.9–75.0) | 41.4 (40.4–42.0) | 71.7 (68.2–74.3) |
| reflect, p50 of 400 | 144.0 | 78.9 | 143.6 |
| reflect, p95 of 400 | 181.3 | 92.8 | 171.4 |
| reflect, max of 400 | 199.7 | 102.5 | 199.1 |
| reflect, p50 of each round (min–max) | 144.1 (136.6–150.2) | 79.0 (77.4–81.0) | 144.1 (137.2–152.4) |
| retain, p50 of 400 | 63.6 | 41.8 | 64.3 |
| retain, p95 of 400 | 78.5 | 49.3 | 80.2 |
| retain, max of 400 | 168.9 | 143.4 | 192.9 |
| retain, p50 of each round (min–max) | 63.6 (61.0–66.0) | 42.0 (41.0–43.2) | 62.7 (61.3–68.0) |
| first recall after a start | 234 (200–241) | 54 (52–57) | 213 (205–213) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 26 (24–28) | 40 (39–40) | 28 (27–29) |
| recall, no date, p50 | 298.6 | 193.8 | 272.0 |
| recall, no date, p95 | 423.5 | 270.7 | 407.6 |
| recall, with a date, requests/s | 25 (22–25) | 34 (33–35) | 26 (25–28) |
| recall, with a date, p50 | 318.1 | 225.3 | 296.0 |
| recall, with a date, p95 | 428.9 | 311.3 | 422.7 |
| reflect, requests/s | 11 (10–11) | 23 (22–23) | 13 (12–14) |
| reflect, p50 | 740.7 | 353.9 | 620.6 |
| reflect, p95 | 900.5 | 447.0 | 878.9 |
| retain, requests/s | 28 (26–28) | 34 (33–34) | 28 (26–30) |
| retain, p50 | 292.6 | 236.5 | 280.0 |
| retain, p95 | 377.6 | 292.9 | 383.1 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 51 (49–52) | 28 (28–29) | 66 (64–67) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 78 (74–83) | 100 (100–100) | 86 (85–88) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 54 (53–55) | 31 (30–32) | 70 (66–71) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 83 (77–85) | 100 (99–100) | 90 (86–90) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 54 (54–54) | 50 (49–50) | 86 (81–88) |
| reflect, the CPUs of Postgres, the fake model and the client | 52 (46–54) | 98 (98–98) | 65 (60–67) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 39 (37–40) | 15 (14–16) | 51 (47–51) |
| retain, the CPUs of Postgres, the fake model and the client | 91 (89–92) | 99 (99–99) | 96 (95–96) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 32.0 (30.2–34.0) | 12.6 (12.2–12.9) | 31.4 (30.6–34.1) |
| recall, no date: Postgres, for comparison | 42.3 (40.2–45.2) | 32.3 (31.7–35.3) | 41.8 (40.2–43.3) |
| recall, with a date | 34.9 (34.2–38.7) | 15.8 (15.4–16.0) | 36.3 (33.8–37.9) |
| recall, with a date: Postgres, for comparison | 47.4 (46.8–49.6) | 42.0 (40.5–43.0) | 47.5 (45.8–49.9) |
| reflect | 87.5 (82.4–97.5) | 38.0 (37.5–38.0) | 87.5 (84.3–93.2) |
| reflect: Postgres, for comparison | 53.3 (50.6–53.9) | 42.7 (41.4–43.7) | 52.4 (50.7–55.1) |
| retain | 25.2 (24.4–26.8) | 9.1 (8.9–9.4) | 25.3 (24.8–28.1) |
| retain: Postgres, for comparison | 39.4 (37.7–40.7) | 34.7 (33.8–35.5) | 40.4 (38.5–41.9) |
| recall, no date, concurrency 8 | 36.8 (35.9–41.8) | 14.0 (13.5–14.2) | 45.1 (43.8–49.1) |
| recall, no date, concurrency 8: Postgres, for comparison | 55.7 (54.2–57.8) | 46.2 (45.4–47.4) | 55.6 (55.0–59.7) |
| recall, with a date, concurrency 8 | 42.1 (41.4–47.8) | 17.5 (17.1–18.4) | 50.2 (47.5–55.6) |
| recall, with a date, concurrency 8: Postgres, for comparison | 63.5 (61.6–65.3) | 54.3 (53.6–56.9) | 63.4 (61.1–67.8) |
| reflect, concurrency 8 | 96.8 (93.7–110.8) | 42.6 (41.7–43.4) | 128.8 (121.3–138.4) |
| reflect, concurrency 8: Postgres, for comparison | 69.2 (66.8–70.1) | 58.1 (57.6–59.8) | 69.3 (67.5–73.0) |
| retain, concurrency 8 | 26.7 (26.5–28.9) | 9.2 (9.0–9.3) | 34.6 (32.1–37.2) |
| retain, concurrency 8: Postgres, for comparison | 62.2 (60.6–66.0) | 54.9 (54.0–55.7) | 64.4 (60.4–68.1) |
| idle, ms of CPU per second | 3.7 (3.5–4.1) | 2.7 (2.6–2.7) | 7.6 (7.0–8.0) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 80.0% | 53.2% | 74.6% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.0% | 51.4% | 79.2% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.2% | 84.6% | 54.6% | 89.5% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 89.6% | 62.3% | 90.0% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.3% | 85.3% | 54.1% | 90.8% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 90.2% | 61.4% | 91.1% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 68.1 |
| go measured image files | 139.2 |
| go published image compressed | 64.4 |
| go published image files | 139.2 |
| python measured image files | 1355.7 |
| python published full image compressed | 1967.6 |
| python published slim image compressed | 515.4 |
| python published slim image files | 1309.0 |
| python venv | 1185.7 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.

## Not measured

- Machines other than the one named under Results; long runs of hours; banks much larger than a few thousand memories.
- Start with cold disk caches, for example the first start after a reboot.
- MCP requests, background consolidation, and a real model.
