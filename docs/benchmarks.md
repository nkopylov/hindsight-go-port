# Benchmarks: Hindsight (Python) and this port, side by side

Hindsight 1.4.1 and v0.13.3 of this port run over the same database with the same settings, on the same machine, one
after the other. The benchmark measures start time, memory, latency, throughput, CPU time and disk size. It does
not measure the quality of answers, and it uses no real model.

## Run it

You need Docker, Go (the version in `go.mod`) and about 5 GB of free disk. No API key is needed, and nothing is
sent to a paid service.

```sh
go run ./tools/hsload compare            # the full run, about 40 minutes; writes runs/hsload-compare/full/
go run ./tools/hsload compare --quick    # 3 minutes; shows only that everything works
go run ./tools/hsload compare-tables docs/benchmarks/v0.13.3/raw.json docs/benchmarks.md    # writes "Results" below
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

Tables from `docs/benchmarks/v0.13.3/raw.json`, which holds every sample.

### Summary

Medians of all rounds; p95 is over all requests of a kind.

| | Hindsight (Python) 1.4.1 | Python, 2 workers | This port | Port against Python |
|---|---|---|---|---|
| Start, database ready | 3.40 s | – | 0.14 s | 24.6× better |
| Memory, idle after start (all processes, RSS) | 361 MB | 875 MB | 83.5 MB | 4.3× better |
| Memory, idle after the load (all processes, RSS) | 457 MB | 1044 MB | 135 MB | 3.4× better |
| Recall, no date, p50 | 63.4 ms | 63.4 ms | 30.1 ms | 2.1× better |
| Recall, no date, p95 | 70.8 ms | 72.6 ms | 37.5 ms | 1.9× better |
| Recall, with a date, p50 | 72.8 ms | 72.5 ms | 33.3 ms | 2.2× better |
| Recall, with a date, p95 | 86.7 ms | 87.7 ms | 45.5 ms | 1.9× better |
| Reflect, p50 | 143 ms | 144 ms | 76.8 ms | 1.9× better |
| Reflect, p95 | 160 ms | 163 ms | 93.5 ms | 1.7× better |
| Retain, p50 | 62.5 ms | 62.4 ms | 39.5 ms | 1.6× better |
| Retain, p95 | 130 ms | 153 ms | 119 ms | 1.1× better |
| Recall, no date, 8 at a time, requests per second | 26.8 | 29.2 | 40.1 | 1.5× better |
| Recall, with a date, 8 at a time, requests per second | 25.3 | 26.5 | 36.0 | 1.4× better |
| Reflect, 8 at a time, requests per second | 11.5 | 13.5 | 22.2 | 1.9× better |
| Retain, 8 at a time, requests per second | 28.2 | 27.2 | 34.3 | 1.2× better |
| CPU time per request: recall, no date | 32.1 ms | 32.5 ms | 10.8 ms | 3.0× better |
| CPU time per request: recall, with a date | 36.6 ms | 37.1 ms | 13.0 ms | 2.8× better |
| CPU time per request: reflect | 85.2 ms | 85.9 ms | 33.4 ms | 2.6× better |
| CPU time per request: retain | 24.0 ms | 24.3 ms | 8.70 ms | 2.8× better |
| Installed size (virtualenv, binary) | 1186 MB | – | 68.1 MB | 17.4× better |
| Image, compressed (upstream's `-slim`, ours) | 515 MB | – | 64.4 MB | 8.0× better |

### Where Python is better

Every figure where the port is behind, however little:

- Retain, 8 at a time, p95: Python 412 ms, the port 439 ms.

### Machine and versions

- Measured: 2026-12-27T11:33:35Z
- CPU: AMD EPYC 9V74 80-Core Processor, amd64, 4 CPUs
- CPUs of the server: 0,1
- CPUs of Postgres, the fake model and the client: 2,3
- System: Ubuntu 26.04.1 LTS 29.4.2, Linux 7.0.0-1024-azure
- Python server: hindsight-api-slim 1.4.1 on Python 3.11.18
- Port: 94d5bf9ddd4fb4348a0ecb179a9c4885f9b09da2, go version go1.26.12 linux/amd64
- Postgres: PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit

### All tables

2026-12-27T11:33:35Z; hindsight-api-slim 1.4.1 on Python 3.11.18; Go port at `94d5bf9ddd4fb4348a0ecb179a9c4885f9b09da2`.
AMD EPYC 9V74 80-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1120 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.34, 2.21, 2.73, 2.61, 1.51, 2.72, 2.34, 2.29, 2.79, 2.55, 1.76, 2.64, 2.49, 2.33, 2.61.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.40 (3.38–3.44) | 0.14 (0.13–0.14) | – |
| empty database, 5 starts | 3.76 (3.73–3.78) | 0.24 (0.23–0.32) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (361–362) | 83 (83–84) | 875 (875–876) |
| idle after start, RSS, main process | 303 (303–303) | 83 (83–84) | 141 (140–141) |
| idle after start, PSS, all processes | 345 (344–345) | 83 (83–84) | 764 (763–764) |
| after the first recall, RSS, all processes | 416 (415–416) | 90 (88–90) | 930 (930–931) |
| after the first recall, RSS, main process | 356 (355–356) | 90 (88–90) | 141 (140–141) |
| after the first recall, PSS, all processes | 399 (399–400) | 90 (88–90) | 818 (817–819) |
| at the end of the load, RSS, all processes | 457 (456–459) | 135 (134–138) | 1044 (1043–1046) |
| at the end of the load, RSS, main process | 396 (396–398) | 135 (134–138) | 141 (140–141) |
| at the end of the load, PSS, all processes | 440 (439–443) | 135 (134–138) | 924 (923–925) |
| idle after the load, RSS, all processes | 457 (456–459) | 135 (134–138) | 1044 (1043–1046) |
| idle after the load, RSS, main process | 396 (396–398) | 135 (134–138) | 141 (140–141) |
| idle after the load, PSS, all processes | 440 (439–443) | 135 (134–138) | 924 (923–925) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 63.4 | 30.1 | 63.4 |
| recall, no date, p95 of 400 | 70.8 | 37.5 | 72.6 |
| recall, no date, max of 400 | 76.5 | 41.5 | 78.1 |
| recall, no date, p50 of each round (min–max) | 63.6 (63.1–64.2) | 30.3 (29.5–31.0) | 63.6 (63.3–63.8) |
| recall, with a date, p50 of 400 | 72.8 | 33.3 | 72.5 |
| recall, with a date, p95 of 400 | 86.7 | 45.5 | 87.7 |
| recall, with a date, max of 400 | 95.7 | 51.1 | 108.8 |
| recall, with a date, p50 of each round (min–max) | 72.5 (72.2–73.7) | 33.7 (32.8–33.8) | 72.5 (72.4–72.6) |
| reflect, p50 of 400 | 142.6 | 76.8 | 143.7 |
| reflect, p95 of 400 | 159.6 | 93.5 | 163.3 |
| reflect, max of 400 | 183.9 | 103.9 | 173.6 |
| reflect, p50 of each round (min–max) | 142.9 (140.9–143.6) | 77.0 (75.7–78.2) | 143.9 (141.8–144.4) |
| retain, p50 of 400 | 62.5 | 39.5 | 62.4 |
| retain, p95 of 400 | 129.9 | 119.1 | 152.7 |
| retain, max of 400 | 229.1 | 445.5 | 443.2 |
| retain, p50 of each round (min–max) | 62.6 (61.3–75.9) | 39.7 (39.0–40.4) | 61.7 (61.2–65.1) |
| first recall after a start | 197 (194–200) | 51 (49–52) | 201 (195–202) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 27 (26–28) | 40 (40–40) | 29 (28–30) |
| recall, no date, p50 | 289.4 | 192.8 | 257.3 |
| recall, no date, p95 | 393.5 | 272.9 | 393.5 |
| recall, with a date, requests/s | 25 (25–26) | 36 (36–36) | 26 (26–27) |
| recall, with a date, p50 | 304.4 | 214.4 | 294.6 |
| recall, with a date, p95 | 413.9 | 296.7 | 411.2 |
| reflect, requests/s | 12 (11–12) | 22 (22–22) | 13 (13–14) |
| reflect, p50 | 693.3 | 358.0 | 608.2 |
| reflect, p95 | 796.1 | 454.2 | 815.6 |
| retain, requests/s | 28 (26–29) | 34 (27–37) | 27 (24–29) |
| retain, p50 | 276.0 | 226.1 | 282.6 |
| retain, p95 | 412.1 | 438.8 | 464.7 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 53 (50–56) | 24 (23–24) | 64 (61–69) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 82 (80–86) | 100 (100–100) | 90 (86–94) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 56 (55–56) | 26 (25–28) | 67 (64–67) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 86 (86–88) | 100 (100–100) | 91 (90–91) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 55 (55–56) | 43 (42–43) | 82 (76–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 56 (55–57) | 99 (99–99) | 68 (64–70) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 35 (31–37) | 14 (12–16) | 42 (37–47) |
| retain, the CPUs of Postgres, the fake model and the client | 88 (81–92) | 91 (73–98) | 90 (75–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 32.1 (31.8–32.5) | 10.8 (10.6–10.8) | 32.5 (32.2–32.9) |
| recall, no date: Postgres, for comparison | 41.7 (41.1–42.1) | 43.0 (42.8–43.1) | 41.7 (41.5–42.8) |
| recall, with a date | 36.6 (36.5–37.5) | 13.0 (12.9–13.0) | 37.1 (36.5–37.5) |
| recall, with a date: Postgres, for comparison | 47.7 (47.5–47.9) | 52.0 (51.4–52.8) | 48.0 (47.4–48.6) |
| reflect | 85.2 (84.4–85.3) | 33.4 (32.9–33.8) | 85.9 (85.4–86.8) |
| reflect: Postgres, for comparison | 51.3 (51.0–52.0) | 42.4 (41.2–42.8) | 51.8 (51.5–52.5) |
| retain | 24.0 (23.4–24.3) | 8.7 (8.6–8.9) | 24.3 (24.2–25.2) |
| retain: Postgres, for comparison | 38.7 (38.5–39.2) | 31.8 (31.2–32.4) | 40.1 (38.3–40.8) |
| recall, no date, concurrency 8 | 37.5 (37.1–38.5) | 11.6 (11.5–11.7) | 43.8 (42.6–44.4) |
| recall, no date, concurrency 8: Postgres, for comparison | 57.0 (56.0–57.1) | 45.9 (45.7–46.5) | 57.4 (56.6–58.4) |
| recall, with a date, concurrency 8 | 42.7 (42.4–43.5) | 13.9 (13.8–14.1) | 49.0 (47.2–49.6) |
| recall, with a date, concurrency 8: Postgres, for comparison | 64.2 (63.7–64.6) | 51.5 (51.1–52.1) | 64.8 (64.5–65.0) |
| reflect, concurrency 8 | 94.4 (93.4–95.1) | 37.2 (37.0–37.4) | 120.6 (116.4–123.8) |
| reflect, concurrency 8: Postgres, for comparison | 68.7 (68.5–68.9) | 58.3 (57.2–58.8) | 70.2 (68.3–70.9) |
| retain, concurrency 8 | 23.3 (23.2–24.1) | 8.9 (8.8–9.0) | 30.2 (28.7–30.5) |
| retain, concurrency 8: Postgres, for comparison | 58.6 (57.6–59.2) | 49.0 (48.4–49.2) | 60.0 (59.1–61.3) |
| idle, ms of CPU per second | 3.1 (3.0–3.1) | 2.7 (2.6–2.8) | 6.6 (6.5–7.1) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 80.3% | 50.3% | 72.4% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.3% | 50.6% | 77.9% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.2% | 84.9% | 56.2% | 88.8% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 89.5% | 62.8% | 90.5% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.3% | 86.6% | 55.9% | 90.8% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 90.9% | 62.2% | 92.8% | 100.0% |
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
