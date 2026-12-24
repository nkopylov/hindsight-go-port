# Benchmarks: Hindsight (Python) and this port, side by side

Hindsight 1.4.1 and v0.13.2 of this port run over the same database with the same settings, on the same machine, one
after the other. The benchmark measures start time, memory, latency, throughput, CPU time and disk size. It does
not measure the quality of answers, and it uses no real model.

## Run it

You need Docker, Go (the version in `go.mod`) and about 5 GB of free disk. No API key is needed, and nothing is
sent to a paid service.

```sh
go run ./tools/hsload compare            # the full run, about 40 minutes; writes runs/hsload-compare/full/
go run ./tools/hsload compare --quick    # 3 minutes; shows only that everything works
go run ./tools/hsload compare-tables docs/benchmarks/v0.13.2/raw.json docs/benchmarks.md    # writes "Results" below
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

Earlier versions are in the [history](benchmarks/history.md).

## Results

Tables from `docs/benchmarks/v0.13.2/raw.json`, which holds every sample.

### Summary

Medians of all rounds; p95 is over all requests of a kind.

| | Hindsight (Python) 1.4.1 | Python, 2 workers | This port | Port against Python |
|---|---|---|---|---|
| Start, database ready | 3.73 s | – | 0.14 s | 25.9× better |
| Memory, idle after start (all processes, RSS) | 361 MB | 876 MB | 83.9 MB | 4.3× better |
| Memory, idle after the load (all processes, RSS) | 457 MB | 1046 MB | 136 MB | 3.4× better |
| Recall, no date, p50 | 66.2 ms | 65.5 ms | 35.7 ms | 1.9× better |
| Recall, no date, p95 | 75.1 ms | 74.3 ms | 43.9 ms | 1.7× better |
| Recall, with a date, p50 | 75.2 ms | 74.6 ms | 41.9 ms | 1.8× better |
| Recall, with a date, p95 | 90.9 ms | 90.0 ms | 54.0 ms | 1.7× better |
| Reflect, p50 | 149 ms | 148 ms | 79.1 ms | 1.9× better |
| Reflect, p95 | 170 ms | 171 ms | 95.6 ms | 1.8× better |
| Retain, p50 | 65.4 ms | 67.3 ms | 44.1 ms | 1.5× better |
| Retain, p95 | 117 ms | 190 ms | 106 ms | 1.1× better |
| Recall, no date, 8 at a time, requests per second | 25.9 | 28.0 | 38.0 | 1.5× better |
| Recall, with a date, 8 at a time, requests per second | 24.1 | 25.8 | 33.0 | 1.4× better |
| Reflect, 8 at a time, requests per second | 10.9 | 12.8 | 21.7 | 2.0× better |
| Retain, 8 at a time, requests per second | 26.9 | 26.2 | 28.0 | about equal |
| CPU time per request: recall, no date | 34.0 ms | 33.4 ms | 10.8 ms | 3.2× better |
| CPU time per request: recall, with a date | 38.0 ms | 38.5 ms | 13.1 ms | 2.9× better |
| CPU time per request: reflect | 90.2 ms | 89.1 ms | 34.2 ms | 2.6× better |
| CPU time per request: retain | 25.2 ms | 25.1 ms | 9.39 ms | 2.7× better |
| Installed size (virtualenv, binary) | 1186 MB | – | 68.1 MB | 17.4× better |
| Image, compressed (upstream's `-slim`, ours) | 515 MB | – | 64.4 MB | 8.0× better |

### Where Python is better

Every figure where the port is behind, however little:

- Retain, 8 at a time, p95: Python 433 ms, the port 462 ms.
- Retain, 8 at a time, p95: Python with 2 workers 458 ms, the port 462 ms.

### Machine and versions

- Measured: 2026-12-24T22:07:24Z
- CPU: AMD EPYC 9V74 80-Core Processor, amd64, 4 CPUs
- CPUs of the server: 0,1
- CPUs of Postgres, the fake model and the client: 2,3
- System: Ubuntu 26.04.1 LTS 29.4.2, Linux 7.0.0-1024-azure
- Python server: hindsight-api-slim 1.4.1 on Python 3.11.18
- Port: 3ee8b222a0a856c00acba4d95af8daf7c0a561bb, go version go1.26.12 linux/amd64
- Postgres: PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit

### All tables

2026-12-24T22:07:24Z; hindsight-api-slim 1.4.1 on Python 3.11.18; Go port at `3ee8b222a0a856c00acba4d95af8daf7c0a561bb`.
AMD EPYC 9V74 80-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1114 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.37, 2.17, 2.96, 2.01, 2.72, 2.74, 2.19, 3.91, 3.22, 2.57, 2.52, 2.28, 2.70, 1.87, 2.94.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.73 (3.65–3.78) | 0.14 (0.14–0.20) | – |
| empty database, 5 starts | 4.17 (4.00–4.19) | 0.25 (0.24–0.26) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–362) | 84 (83–84) | 876 (875–876) |
| idle after start, RSS, main process | 303 (303–304) | 84 (83–84) | 141 (140–141) |
| idle after start, PSS, all processes | 345 (344–345) | 84 (83–84) | 764 (763–764) |
| after the first recall, RSS, all processes | 416 (415–416) | 90 (89–90) | 930 (930–931) |
| after the first recall, RSS, main process | 356 (355–356) | 90 (89–90) | 141 (140–141) |
| after the first recall, PSS, all processes | 399 (399–399) | 90 (89–90) | 818 (818–819) |
| at the end of the load, RSS, all processes | 457 (455–457) | 136 (134–137) | 1046 (1045–1047) |
| at the end of the load, RSS, main process | 396 (395–397) | 136 (134–137) | 141 (140–141) |
| at the end of the load, PSS, all processes | 440 (439–441) | 136 (134–137) | 925 (925–926) |
| idle after the load, RSS, all processes | 457 (455–457) | 136 (134–137) | 1046 (1045–1047) |
| idle after the load, RSS, main process | 396 (395–397) | 136 (134–137) | 141 (140–141) |
| idle after the load, PSS, all processes | 440 (439–441) | 136 (134–137) | 925 (925–926) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 66.2 | 35.7 | 65.5 |
| recall, no date, p95 of 400 | 75.1 | 43.9 | 74.3 |
| recall, no date, max of 400 | 81.1 | 52.0 | 83.2 |
| recall, no date, p50 of each round (min–max) | 66.4 (65.2–67.5) | 35.8 (35.1–36.2) | 65.3 (63.4–68.1) |
| recall, with a date, p50 of 400 | 75.2 | 41.9 | 74.6 |
| recall, with a date, p95 of 400 | 90.9 | 54.0 | 90.0 |
| recall, with a date, max of 400 | 116.7 | 66.3 | 105.6 |
| recall, with a date, p50 of each round (min–max) | 75.1 (73.8–75.8) | 42.3 (41.2–42.9) | 74.7 (73.1–77.0) |
| reflect, p50 of 400 | 149.3 | 79.1 | 147.8 |
| reflect, p95 of 400 | 170.4 | 95.6 | 170.8 |
| reflect, max of 400 | 207.3 | 105.4 | 202.1 |
| reflect, p50 of each round (min–max) | 149.2 (147.9–150.8) | 79.2 (77.4–81.5) | 147.6 (143.3–154.2) |
| retain, p50 of 400 | 65.4 | 44.1 | 67.3 |
| retain, p95 of 400 | 117.0 | 106.1 | 189.6 |
| retain, max of 400 | 220.5 | 306.2 | 420.2 |
| retain, p50 of each round (min–max) | 65.3 (64.5–66.1) | 44.3 (42.9–45.6) | 64.9 (63.0–71.3) |
| first recall after a start | 208 (206–214) | 57 (56–58) | 212 (202–222) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 26 (25–27) | 38 (38–39) | 28 (26–29) |
| recall, no date, p50 | 294.6 | 203.1 | 270.1 |
| recall, no date, p95 | 418.7 | 286.7 | 410.8 |
| recall, with a date, requests/s | 24 (24–25) | 33 (32–33) | 26 (25–26) |
| recall, with a date, p50 | 316.2 | 233.1 | 296.8 |
| recall, with a date, p95 | 430.0 | 326.7 | 422.7 |
| reflect, requests/s | 11 (10–11) | 22 (21–22) | 13 (13–14) |
| reflect, p50 | 734.6 | 367.0 | 635.1 |
| reflect, p95 | 863.6 | 464.9 | 846.1 |
| retain, requests/s | 27 (23–28) | 28 (25–32) | 26 (23–29) |
| retain, p50 | 287.8 | 259.9 | 287.9 |
| retain, p95 | 433.5 | 462.5 | 458.3 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 53 (51–56) | 23 (23–24) | 67 (65–69) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 81 (79–83) | 100 (99–100) | 90 (86–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 56 (55–57) | 24 (24–26) | 68 (67–69) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 84 (83–85) | 100 (100–100) | 91 (89–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 56 (56–56) | 43 (42–44) | 85 (83–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 54 (52–56) | 99 (98–99) | 67 (65–68) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 35 (31–38) | 12 (12–14) | 44 (38–49) |
| retain, the CPUs of Postgres, the fake model and the client | 89 (75–92) | 82 (75–95) | 92 (75–95) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 34.0 (33.1–34.4) | 10.8 (10.6–10.8) | 33.4 (32.5–35.6) |
| recall, no date: Postgres, for comparison | 43.6 (42.9–43.9) | 34.3 (33.8–34.8) | 43.0 (42.1–44.2) |
| recall, with a date | 38.0 (37.4–39.0) | 13.1 (12.9–13.2) | 38.5 (37.2–39.9) |
| recall, with a date: Postgres, for comparison | 49.7 (48.8–49.7) | 43.5 (42.2–43.8) | 48.7 (47.7–50.4) |
| reflect | 90.2 (88.8–93.6) | 34.2 (33.4–35.6) | 89.1 (86.8–94.5) |
| reflect: Postgres, for comparison | 53.3 (52.4–53.8) | 43.4 (42.3–44.8) | 52.3 (51.5–53.8) |
| retain | 25.2 (25.1–26.0) | 9.4 (9.2–9.6) | 25.1 (24.0–28.2) |
| retain: Postgres, for comparison | 40.4 (39.4–41.4) | 35.0 (34.1–35.7) | 40.9 (38.9–44.5) |
| recall, no date, concurrency 8 | 40.0 (39.2–41.5) | 11.9 (11.7–12.4) | 47.2 (45.4–48.9) |
| recall, no date, concurrency 8: Postgres, for comparison | 58.5 (58.4–59.8) | 48.4 (47.5–48.8) | 59.8 (58.7–60.9) |
| recall, with a date, concurrency 8 | 44.6 (44.2–46.4) | 14.3 (14.2–14.6) | 51.9 (49.1–55.2) |
| recall, with a date, concurrency 8: Postgres, for comparison | 65.2 (64.7–66.4) | 56.7 (55.9–57.8) | 67.3 (64.5–68.8) |
| reflect, concurrency 8 | 100.6 (97.4–104.7) | 38.1 (37.8–39.3) | 132.5 (123.1–136.9) |
| reflect, concurrency 8: Postgres, for comparison | 70.3 (69.3–71.1) | 59.7 (58.2–62.1) | 71.8 (70.2–73.0) |
| retain, concurrency 8 | 25.5 (24.7–26.2) | 9.4 (9.3–9.5) | 32.1 (29.8–34.8) |
| retain, concurrency 8: Postgres, for comparison | 61.2 (59.7–62.5) | 54.6 (52.7–54.7) | 60.7 (59.8–69.5) |
| idle, ms of CPU per second | 3.5 (3.4–3.6) | 2.7 (2.7–2.8) | 6.9 (6.4–8.0) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 82.5% | 50.2% | 76.4% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 85.2% | 46.3% | 80.5% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.0% | 81.2% | 54.6% | 83.9% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 86.3% | 62.9% | 84.7% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.3% | 86.8% | 58.1% | 90.3% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 91.1% | 63.3% | 92.0% | 100.0% |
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
