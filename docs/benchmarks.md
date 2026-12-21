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
go run ./tools/hsload compare-tables docs/benchmarks/v1.3.3/raw.json docs/benchmarks.md    # writes "Results" below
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

- **The port has fewer features.** Python also loads its knowledge banks, file conversion, exports, tracing and many model
  providers. This costs it start time, memory and disk space. Switching knowledge banks off made no difference in
  a test run.
- **In favour of Python:** its code is compiled to bytecode when the image is built, which upstream's image does
  not do, and the embedded Postgres that upstream's image contains is left out.
- **In favour of the port:** 2 CPUs are more than one Python process can use, see `python-2-workers`.
- **In favour of Python, on two threads of one core:** they are slower together than two cores. The port spreads its work
  over both, one Python process mostly uses one.
- **A model that answers at once** makes the server's own time visible. With a real model, retain and reflect take
  seconds on both servers, and most of the difference disappears.

## Results

Tables from `docs/benchmarks/v1.3.3/raw.json`, which holds every sample.

### Summary

Medians of all rounds; p95 is over all requests of a kind.

| | Hindsight (Python) 1.3.3 | Python, 2 workers | This port | Port against Python |
|---|---|---|---|---|
| Start, database ready | 3.09 s | – | 1.15 s | 2.7× better |
| Memory, idle after start (all processes, RSS) | 361 MB | 875 MB | 145 MB | 2.5× better |
| Memory, idle after the load (all processes, RSS) | 461 MB | 1049 MB | 190 MB | 2.4× better |
| Recall, no date, p50 | 51.7 ms | 49.4 ms | 38.5 ms | 1.3× better |
| Recall, no date, p95 | 59.4 ms | 58.2 ms | 46.6 ms | 1.3× better |
| Recall, with a date, p50 | 58.5 ms | 58.0 ms | 44.9 ms | 1.3× better |
| Recall, with a date, p95 | 71.6 ms | 71.3 ms | 57.3 ms | 1.2× better |
| Reflect, p50 | 116 ms | 117 ms | 80.9 ms | 1.4× better |
| Reflect, p95 | 139 ms | 141 ms | 97.1 ms | 1.4× better |
| Retain, p50 | 50.6 ms | 53.4 ms | 35.8 ms | 1.4× better |
| Retain, p95 | 66.1 ms | 67.8 ms | 44.1 ms | 1.5× better |
| Recall, no date, 8 at a time, requests per second | 31.5 | 35.1 | 38.7 | 1.2× better |
| Recall, with a date, 8 at a time, requests per second | 29.9 | 33.1 | 34.0 | 1.1× better |
| Reflect, 8 at a time, requests per second | 13.8 | 16.2 | 22.0 | 1.6× better |
| Retain, 8 at a time, requests per second | 33.3 | 33.1 | 39.7 | 1.2× better |
| CPU time per request: recall, no date | 25.9 ms | 24.7 ms | 14.4 ms | 1.8× better |
| CPU time per request: recall, with a date | 29.2 ms | 29.7 ms | 16.9 ms | 1.7× better |
| CPU time per request: reflect | 69.4 ms | 70.4 ms | 40.3 ms | 1.7× better |
| CPU time per request: retain | 19.8 ms | 21.7 ms | 7.93 ms | 2.5× better |
| Installed size (virtualenv, binary) | 1186 MB | – | 49.8 MB | 23.8× better |
| Image, compressed (upstream's `-slim`, ours) | 526 MB | – | 29.8 MB | 17.7× better |

### Where Python is better

Every figure where the port is behind, however little:

In none of the figures of the summary, nor at p50 and p95 with several requests at a time.

### Machine and versions

- Measured: 2026-12-21T14:17:58Z
- CPU: AMD EPYC 9V45 96-Core Processor, amd64, 4 CPUs
- CPUs of the server: 0,1
- CPUs of Postgres, the fake model and the client: 2,3
- System: Ubuntu 26.04.1 LTS 29.4.2, Linux 7.0.0-1024-azure
- Python server: hindsight-api-slim 1.3.3 on Python 3.11.18
- Port: 702574f01a50fa5eb7627f469d4472d68c82985a, go version go1.26.12 linux/amd64
- Postgres: PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit

### All tables

2026-12-21T14:17:58Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `702574f01a50fa5eb7627f469d4472d68c82985a`.
AMD EPYC 9V45 96-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1120 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.36, 1.25, 2.40, 2.53, 2.12, 2.87, 2.27, 1.83, 2.72, 2.43, 2.14, 2.89, 2.93, 2.63, 2.78.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.09 (2.94–3.45) | 1.15 (1.09–1.22) | – |
| empty database, 5 starts | 3.33 (3.30–3.45) | 1.22 (1.22–1.28) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (360–361) | 145 (136–156) | 875 (874–875) |
| idle after start, RSS, main process | 303 (303–303) | 145 (136–156) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 145 (136–156) | 763 (762–763) |
| after the first recall, RSS, all processes | 415 (415–416) | 146 (142–161) | 929 (928–930) |
| after the first recall, RSS, main process | 355 (355–356) | 146 (142–161) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (398–399) | 146 (142–161) | 817 (817–818) |
| at the end of the load, RSS, all processes | 461 (460–461) | 190 (189–192) | 1049 (1048–1049) |
| at the end of the load, RSS, main process | 400 (400–401) | 190 (189–192) | 140 (140–140) |
| at the end of the load, PSS, all processes | 444 (443–445) | 190 (189–192) | 928 (927–928) |
| idle after the load, RSS, all processes | 461 (460–461) | 190 (189–192) | 1049 (1048–1049) |
| idle after the load, RSS, main process | 400 (400–401) | 190 (189–192) | 140 (140–140) |
| idle after the load, PSS, all processes | 444 (443–445) | 190 (189–192) | 928 (927–928) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 51.7 | 38.5 | 49.4 |
| recall, no date, p95 of 400 | 59.4 | 46.6 | 58.2 |
| recall, no date, max of 400 | 78.1 | 60.9 | 101.2 |
| recall, no date, p50 of each round (min–max) | 52.0 (47.4–55.9) | 38.7 (37.6–39.4) | 49.2 (46.4–52.5) |
| recall, with a date, p50 of 400 | 58.5 | 44.9 | 58.0 |
| recall, with a date, p95 of 400 | 71.6 | 57.3 | 71.3 |
| recall, with a date, max of 400 | 94.9 | 70.5 | 93.7 |
| recall, with a date, p50 of each round (min–max) | 59.4 (52.7–61.7) | 45.4 (43.1–47.3) | 59.5 (54.2–61.1) |
| reflect, p50 of 400 | 116.1 | 80.9 | 116.7 |
| reflect, p95 of 400 | 139.2 | 97.1 | 141.2 |
| reflect, max of 400 | 196.0 | 151.0 | 191.0 |
| reflect, p50 of each round (min–max) | 116.9 (105.3–120.5) | 81.1 (78.0–84.7) | 118.1 (108.3–122.3) |
| retain, p50 of 400 | 50.6 | 35.8 | 53.4 |
| retain, p95 of 400 | 66.1 | 44.1 | 67.8 |
| retain, max of 400 | 120.0 | 132.5 | 94.6 |
| retain, p50 of each round (min–max) | 50.1 (48.0–53.9) | 35.2 (34.1–40.1) | 53.9 (47.6–56.0) |
| first recall after a start | 174 (155–191) | 52 (50–56) | 167 (162–174) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 32 (31–35) | 39 (38–40) | 35 (34–38) |
| recall, no date, p50 | 244.1 | 201.2 | 211.5 |
| recall, no date, p95 | 335.8 | 266.3 | 308.9 |
| recall, with a date, requests/s | 30 (29–32) | 34 (33–35) | 33 (32–35) |
| recall, with a date, p50 | 260.7 | 227.8 | 235.6 |
| recall, with a date, p95 | 347.7 | 302.6 | 329.1 |
| reflect, requests/s | 14 (13–15) | 22 (21–23) | 16 (15–17) |
| reflect, p50 | 579.6 | 363.4 | 494.0 |
| reflect, p95 | 716.5 | 455.0 | 663.2 |
| retain, requests/s | 33 (32–36) | 40 (37–41) | 33 (32–36) |
| retain, p50 | 229.5 | 203.8 | 231.0 |
| retain, p95 | 321.1 | 264.2 | 318.0 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 49 (48–50) | 31 (31–33) | 67 (62–68) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 78 (77–82) | 99 (99–99) | 90 (87–91) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 52 (50–54) | 33 (32–34) | 69 (66–70) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 81 (80–84) | 99 (99–99) | 91 (90–94) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 53 (52–54) | 52 (51–52) | 85 (82–87) |
| reflect, the CPUs of Postgres, the fake model and the client | 55 (52–57) | 96 (95–97) | 68 (67–70) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 36 (36–38) | 15 (15–16) | 47 (47–50) |
| retain, the CPUs of Postgres, the fake model and the client | 91 (85–92) | 100 (99–100) | 97 (96–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 25.9 (23.2–28.7) | 14.4 (14.1–15.0) | 24.7 (22.8–27.1) |
| recall, no date: Postgres, for comparison | 35.0 (32.2–36.5) | 35.7 (34.6–36.3) | 33.3 (31.3–36.0) |
| recall, with a date | 29.2 (26.2–30.8) | 16.9 (16.3–17.6) | 29.7 (26.5–30.9) |
| recall, with a date: Postgres, for comparison | 39.7 (35.9–41.0) | 40.0 (38.5–42.4) | 39.8 (36.5–41.3) |
| reflect | 69.4 (62.3–72.1) | 40.3 (38.9–42.0) | 70.4 (64.1–75.3) |
| reflect: Postgres, for comparison | 43.5 (39.8–44.1) | 44.0 (40.9–45.2) | 43.9 (41.0–44.8) |
| retain | 19.8 (18.7–21.5) | 7.9 (7.7–8.4) | 21.7 (18.6–22.4) |
| retain: Postgres, for comparison | 31.9 (30.4–35.3) | 29.1 (28.7–32.6) | 34.9 (30.5–36.1) |
| recall, no date, concurrency 8 | 29.8 (27.9–32.3) | 16.1 (15.6–16.6) | 35.1 (33.1–39.3) |
| recall, no date, concurrency 8: Postgres, for comparison | 45.8 (43.4–46.7) | 47.8 (46.7–48.7) | 46.3 (43.4–48.9) |
| recall, with a date, concurrency 8 | 33.8 (31.3–36.9) | 19.0 (18.5–19.6) | 41.6 (38.9–43.1) |
| recall, with a date, concurrency 8: Postgres, for comparison | 52.3 (47.7–52.5) | 55.0 (52.7–56.7) | 52.0 (50.9–53.7) |
| reflect, concurrency 8 | 75.3 (72.1–83.2) | 46.0 (44.2–47.7) | 103.1 (97.2–112.4) |
| reflect, concurrency 8: Postgres, for comparison | 54.4 (53.6–58.1) | 60.4 (58.2–62.5) | 57.6 (54.6–59.6) |
| retain, concurrency 8 | 20.6 (20.0–22.2) | 8.2 (7.7–8.6) | 27.7 (25.5–28.9) |
| retain, concurrency 8: Postgres, for comparison | 50.2 (47.3–51.6) | 46.4 (45.2–50.3) | 54.3 (49.7–57.0) |
| idle, ms of CPU per second | 2.4 (1.2–3.4) | 2.4 (2.0–2.4) | 5.4 (3.1–6.5) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.1% | 79.7% | 49.4% | 71.1% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 83.3% | 46.8% | 79.4% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.2% | 84.3% | 54.2% | 88.3% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 89.1% | 62.2% | 90.2% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 84.0% | 53.6% | 88.1% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 88.6% | 63.5% | 89.2% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 49.8 |
| go measured image files | 66.0 |
| go published image compressed | 29.8 |
| go published image files | 66.0 |
| python measured image files | 1355.6 |
| python published full image compressed | 1978.4 |
| python published slim image compressed | 526.3 |
| python published slim image files | 1308.9 |
| python venv | 1185.6 |

Failed requests: map[go:0 python:0 python-2-workers:0]. No sample is dropped except the warm-up requests and the first start of each server; all are in `raw.json`.

## The same run again

The same code was measured a second time on the same day, on another machine (AMD EPYC 9V74;
[tables](benchmarks/v1.3.3-repeat/tables.md), [samples](benchmarks/v1.3.3-repeat/raw.json)). Median time of the port against
Python 1.3.3:

| | Run under Results | Second run |
|---|---|---|
| Recall, no date | 26% faster | 23% faster (47.8 / 62.2 ms) |
| Recall, with a date | 23% faster | 21% faster (56.5 / 71.1 ms) |
| Reflect | 30% faster | 30% faster (100 / 143 ms) |
| Retain | 29% faster | 27% faster (43.9 / 60.4 ms) |

**One figure where Python was better in the second run:** retain with 8 requests at a time, p95: 356 ms for Python, 454 ms for
the port. In the first run it was 321 and 264 ms. Postgres is the limit there.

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

## Not measured

- Machines other than the one named under Results; long runs of hours; banks much larger than a few thousand memories.
- Start with cold disk caches, for example the first start after a reboot.
- MCP requests, background consolidation, and a real model.
