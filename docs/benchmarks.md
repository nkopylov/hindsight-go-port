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
go run ./tools/hsload compare-tables docs/benchmarks/v0.10.0/raw.json docs/benchmarks.md    # writes "Results" below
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
- **The port lacks a few features**, such as the decision model. Switching knowledge banks off in Python made no difference in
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

| | v0.3.0 | v0.3.1 | v0.8.0 | v0.9.0 | v0.10.0 |
|---|---|---|---|---|---|
| Recall, no date | 26% slower | 26% faster | 43% faster | 42% faster | 41% faster |
| Recall, with a date | 31% slower | 23% faster | 42% faster | 41% faster | 42% faster |
| Reflect | 50% slower | 30% faster | 44% faster | 44% faster | 44% faster |
| Retain | 26% faster | 29% faster | 34% faster | 33% faster | 34% faster |
| Memory after start | 141 MB | 145 MB | 93 MB | 95 MB | 94 MB |
| Start, database ready | 1.96 s | 1.15 s | 0.2 s | 0.2 s | 0.2 s |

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

Tables from `docs/benchmarks/v0.10.0/raw.json`, which holds every sample.

### Summary

Medians of all rounds; p95 is over all requests of a kind.

| | Hindsight (Python) 1.3.3 | Python, 2 workers | This port | Port against Python |
|---|---|---|---|---|
| Start, database ready | 4.45 s | – | 0.19 s | 24.0× better |
| Memory, idle after start (all processes, RSS) | 360 MB | 873 MB | 94.3 MB | 3.8× better |
| Memory, idle after the load (all processes, RSS) | 454 MB | 1041 MB | 139 MB | 3.3× better |
| Recall, no date, p50 | 80.7 ms | 81.0 ms | 47.7 ms | 1.7× better |
| Recall, no date, p95 | 94.8 ms | 90.6 ms | 58.2 ms | 1.6× better |
| Recall, with a date, p50 | 94.1 ms | 93.8 ms | 54.5 ms | 1.7× better |
| Recall, with a date, p95 | 112 ms | 113 ms | 71.1 ms | 1.6× better |
| Reflect, p50 | 185 ms | 184 ms | 103 ms | 1.8× better |
| Reflect, p95 | 205 ms | 208 ms | 126 ms | 1.6× better |
| Retain, p50 | 81.1 ms | 81.2 ms | 53.8 ms | 1.5× better |
| Retain, p95 | 95.0 ms | 99.7 ms | 62.2 ms | 1.5× better |
| Recall, no date, 8 at a time, requests per second | 20.7 | 21.6 | 28.3 | 1.4× better |
| Recall, with a date, 8 at a time, requests per second | 18.7 | 19.3 | 24.6 | 1.3× better |
| Reflect, 8 at a time, requests per second | 8.95 | 10.1 | 16.4 | 1.8× better |
| Retain, 8 at a time, requests per second | 22.2 | 22.3 | 26.1 | 1.2× better |
| CPU time per request: recall, no date | 41.2 ms | 42.0 ms | 18.2 ms | 2.3× better |
| CPU time per request: recall, with a date | 47.1 ms | 47.5 ms | 23.1 ms | 2.0× better |
| CPU time per request: reflect | 108 ms | 109 ms | 50.2 ms | 2.2× better |
| CPU time per request: retain | 31.8 ms | 32.4 ms | 13.0 ms | 2.4× better |
| Installed size (virtualenv, binary) | 1186 MB | – | 65.9 MB | 18.0× better |
| Image, compressed (upstream's `-slim`, ours) | 526 MB | – | 56.9 MB | 9.3× better |

### Where Python is better

Every figure where the port is behind, however little:

In none of the figures of the summary, nor at p50 and p95 with several requests at a time.

### Machine and versions

- Measured: 2026-12-24T10:11:14Z
- CPU: AMD EPYC 7763 64-Core Processor, amd64, 4 CPUs
- CPUs of the server: 0,1
- CPUs of Postgres, the fake model and the client: 2,3
- System: Ubuntu 26.04.1 LTS 29.4.2, Linux 7.0.0-1024-azure
- Python server: hindsight-api-slim 1.3.3 on Python 3.11.18
- Port: 4f021fc23531f4c084c64921dc7196ddbe7ec5dc, go version go1.26.12 linux/amd64
- Postgres: PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit

### All tables

2026-12-24T10:11:14Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `4f021fc23531f4c084c64921dc7196ddbe7ec5dc`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1119 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.78, 2.51, 3.21, 3.54, 2.23, 2.50, 3.33, 1.97, 2.38, 2.40, 2.79, 2.96, 3.08, 2.72, 3.15.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.45 (4.42–4.56) | 0.19 (0.18–0.22) | – |
| empty database, 5 starts | 4.92 (4.88–4.93) | 0.32 (0.32–0.32) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 360 (360–361) | 94 (93–95) | 873 (872–874) |
| idle after start, RSS, main process | 303 (303–303) | 94 (93–95) | 140 (140–140) |
| idle after start, PSS, all processes | 344 (344–345) | 94 (93–95) | 762 (762–763) |
| after the first recall, RSS, all processes | 414 (414–415) | 97 (95–97) | 928 (927–928) |
| after the first recall, RSS, main process | 355 (355–355) | 97 (95–97) | 140 (140–140) |
| after the first recall, PSS, all processes | 398 (398–399) | 97 (95–97) | 817 (816–817) |
| at the end of the load, RSS, all processes | 454 (454–457) | 139 (136–141) | 1041 (1040–1043) |
| at the end of the load, RSS, main process | 395 (394–396) | 139 (136–141) | 140 (140–140) |
| at the end of the load, PSS, all processes | 438 (438–440) | 139 (136–141) | 922 (921–924) |
| idle after the load, RSS, all processes | 454 (454–457) | 139 (136–141) | 1041 (1040–1043) |
| idle after the load, RSS, main process | 395 (394–396) | 139 (136–141) | 140 (140–140) |
| idle after the load, PSS, all processes | 438 (438–440) | 139 (136–141) | 922 (921–924) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 80.7 | 47.7 | 81.0 |
| recall, no date, p95 of 400 | 94.8 | 58.2 | 90.6 |
| recall, no date, max of 400 | 121.3 | 70.7 | 99.5 |
| recall, no date, p50 of each round (min–max) | 80.3 (79.8–82.1) | 47.6 (46.7–49.9) | 81.2 (80.5–81.8) |
| recall, with a date, p50 of 400 | 94.1 | 54.5 | 93.8 |
| recall, with a date, p95 of 400 | 111.7 | 71.1 | 113.2 |
| recall, with a date, max of 400 | 146.4 | 76.9 | 143.4 |
| recall, with a date, p50 of each round (min–max) | 93.7 (93.3–96.8) | 54.3 (53.4–56.3) | 93.5 (92.5–95.6) |
| reflect, p50 of 400 | 184.9 | 103.5 | 183.6 |
| reflect, p95 of 400 | 204.8 | 126.2 | 207.7 |
| reflect, max of 400 | 270.2 | 153.8 | 246.7 |
| reflect, p50 of each round (min–max) | 185.0 (183.3–185.8) | 102.9 (102.2–105.6) | 183.2 (182.7–184.8) |
| retain, p50 of 400 | 81.1 | 53.8 | 81.2 |
| retain, p95 of 400 | 95.0 | 62.2 | 99.7 |
| retain, max of 400 | 114.5 | 77.9 | 113.1 |
| retain, p50 of each round (min–max) | 80.7 (80.2–84.0) | 53.6 (52.9–55.5) | 81.1 (79.4–82.8) |
| first recall after a start | 247 (241–249) | 70 (70–72) | 245 (241–249) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 21 (20–21) | 28 (28–29) | 22 (21–22) |
| recall, no date, p50 | 375.8 | 271.4 | 352.3 |
| recall, no date, p95 | 515.2 | 381.1 | 507.9 |
| recall, with a date, requests/s | 19 (18–19) | 25 (24–25) | 19 (19–20) |
| recall, with a date, p50 | 415.0 | 312.5 | 400.4 |
| recall, with a date, p95 | 555.8 | 424.4 | 556.6 |
| reflect, requests/s | 9 (9–9) | 16 (16–16) | 10 (10–10) |
| reflect, p50 | 892.2 | 489.4 | 807.9 |
| reflect, p95 | 1037.5 | 613.0 | 1118.5 |
| retain, requests/s | 22 (22–23) | 26 (25–27) | 22 (22–23) |
| retain, p50 | 351.1 | 302.7 | 351.0 |
| retain, p95 | 456.0 | 379.0 | 470.9 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 51 (50–51) | 28 (28–28) | 63 (58–67) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 87 (86–88) | 100 (100–100) | 93 (88–95) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 53 (53–59) | 31 (31–39) | 65 (60–69) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 89 (89–92) | 100 (100–100) | 94 (93–96) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 56 (55–58) | 47 (47–48) | 82 (76–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 59 (59–60) | 99 (98–99) | 70 (67–70) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 37 (36–46) | 17 (17–26) | 47 (42–53) |
| retain, the CPUs of Postgres, the fake model and the client | 94 (93–94) | 99 (99–99) | 97 (97–98) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 41.2 (41.0–42.8) | 18.2 (18.1–18.5) | 42.0 (41.2–42.2) |
| recall, no date: Postgres, for comparison | 53.8 (53.7–55.3) | 44.1 (42.7–44.7) | 54.3 (54.1–54.6) |
| recall, with a date | 47.1 (46.6–48.5) | 23.1 (22.4–23.2) | 47.5 (47.0–49.4) |
| recall, with a date: Postgres, for comparison | 62.4 (61.7–64.1) | 54.7 (53.9–57.2) | 62.8 (62.0–64.1) |
| reflect | 108.2 (107.5–110.3) | 50.2 (49.4–50.7) | 108.9 (107.9–111.4) |
| reflect: Postgres, for comparison | 66.5 (66.2–67.6) | 53.0 (50.8–56.3) | 66.7 (66.3–67.9) |
| retain | 31.8 (31.7–33.2) | 13.0 (12.8–13.5) | 32.4 (31.9–33.0) |
| retain: Postgres, for comparison | 50.4 (50.1–51.3) | 43.5 (42.9–47.6) | 50.2 (49.9–51.5) |
| recall, no date, concurrency 8 | 48.0 (47.1–48.3) | 19.3 (19.1–19.8) | 56.2 (54.5–58.5) |
| recall, no date, concurrency 8: Postgres, for comparison | 78.4 (78.1–78.7) | 64.6 (63.9–65.9) | 80.8 (79.1–81.3) |
| recall, with a date, concurrency 8 | 54.9 (54.3–56.5) | 24.7 (24.5–25.0) | 64.3 (60.0–65.7) |
| recall, with a date, concurrency 8: Postgres, for comparison | 90.0 (89.6–90.6) | 75.6 (74.8–77.5) | 91.5 (91.0–92.1) |
| reflect, concurrency 8 | 121.1 (120.2–124.5) | 55.7 (55.7–56.1) | 160.6 (153.7–166.3) |
| reflect, concurrency 8: Postgres, for comparison | 93.3 (93.2–94.7) | 79.3 (78.3–80.0) | 95.8 (94.5–95.9) |
| retain, concurrency 8 | 31.1 (30.6–32.1) | 13.3 (13.1–13.6) | 39.2 (35.3–40.2) |
| retain, concurrency 8: Postgres, for comparison | 78.6 (77.6–79.8) | 70.8 (69.0–72.7) | 80.3 (79.5–82.1) |
| idle, ms of CPU per second | 3.3 (3.3–3.5) | 3.3 (3.2–3.4) | 7.3 (7.1–7.3) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 82.3% | 48.1% | 76.6% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 85.4% | 52.7% | 82.0% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.3% | 87.4% | 53.7% | 89.6% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 91.5% | 64.0% | 93.4% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.1% | 85.6% | 51.8% | 88.2% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 89.0% | 62.1% | 89.3% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 65.9 |
| go measured image files | 123.6 |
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
