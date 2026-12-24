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
go run ./tools/hsload compare-tables docs/benchmarks/v0.12.0/raw.json docs/benchmarks.md    # writes "Results" below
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

| | v0.3.0 | v0.3.1 | v0.8.0 | v0.9.0 | v0.10.0 | v0.11.0 | v0.12.0 |
|---|---|---|---|---|---|---|---|
| Recall, no date | 26% slower | 26% faster | 43% faster | 42% faster | 41% faster | 44% faster | 44% faster |
| Recall, with a date | 31% slower | 23% faster | 42% faster | 41% faster | 42% faster | 42% faster | 41% faster |
| Reflect | 50% slower | 30% faster | 44% faster | 44% faster | 44% faster | 45% faster | 44% faster |
| Retain | 26% faster | 29% faster | 34% faster | 33% faster | 34% faster | 30% faster | 34% faster |
| Memory after start | 141 MB | 145 MB | 93 MB | 95 MB | 94 MB | 94 MB | 94 MB |
| Start, database ready | 1.96 s | 1.15 s | 0.2 s | 0.2 s | 0.2 s | 0.2 s | 0.2 s |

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

Tables from `docs/benchmarks/v0.12.0/raw.json`, which holds every sample.

### Summary

Medians of all rounds; p95 is over all requests of a kind.

| | Hindsight (Python) 1.3.3 | Python, 2 workers | This port | Port against Python |
|---|---|---|---|---|
| Start, database ready | 4.39 s | – | 0.18 s | 23.9× better |
| Memory, idle after start (all processes, RSS) | 360 MB | 873 MB | 94.1 MB | 3.8× better |
| Memory, idle after the load (all processes, RSS) | 454 MB | 1041 MB | 139 MB | 3.3× better |
| Recall, no date, p50 | 80.2 ms | 80.0 ms | 45.1 ms | 1.8× better |
| Recall, no date, p95 | 90.8 ms | 93.2 ms | 55.2 ms | 1.6× better |
| Recall, with a date, p50 | 92.1 ms | 93.9 ms | 54.4 ms | 1.7× better |
| Recall, with a date, p95 | 112 ms | 113 ms | 70.8 ms | 1.6× better |
| Reflect, p50 | 182 ms | 183 ms | 102 ms | 1.8× better |
| Reflect, p95 | 209 ms | 209 ms | 119 ms | 1.8× better |
| Retain, p50 | 81.9 ms | 79.9 ms | 54.0 ms | 1.5× better |
| Retain, p95 | 101 ms | 96.1 ms | 65.0 ms | 1.6× better |
| Recall, no date, 8 at a time, requests per second | 20.1 | 21.5 | 29.0 | 1.4× better |
| Recall, with a date, 8 at a time, requests per second | 18.6 | 19.7 | 24.6 | 1.3× better |
| Reflect, 8 at a time, requests per second | 8.90 | 10.1 | 16.6 | 1.9× better |
| Retain, 8 at a time, requests per second | 22.4 | 22.1 | 26.4 | 1.2× better |
| CPU time per request: recall, no date | 40.7 ms | 41.7 ms | 16.9 ms | 2.4× better |
| CPU time per request: recall, with a date | 45.8 ms | 47.3 ms | 22.1 ms | 2.1× better |
| CPU time per request: reflect | 108 ms | 111 ms | 48.7 ms | 2.2× better |
| CPU time per request: retain | 32.7 ms | 31.7 ms | 12.9 ms | 2.5× better |
| Installed size (virtualenv, binary) | 1186 MB | – | 66.2 MB | 17.9× better |
| Image, compressed (upstream's `-slim`, ours) | 526 MB | – | 56.9 MB | 9.3× better |

### Where Python is better

Every figure where the port is behind, however little:

In none of the figures of the summary, nor at p50 and p95 with several requests at a time.

### Machine and versions

- Measured: 2026-12-24T14:29:21Z
- CPU: AMD EPYC 7763 64-Core Processor, amd64, 4 CPUs
- CPUs of the server: 0,1
- CPUs of Postgres, the fake model and the client: 2,3
- System: Ubuntu 26.04.1 LTS 29.4.2, Linux 7.0.0-1024-azure
- Python server: hindsight-api-slim 1.3.3 on Python 3.11.18
- Port: a1f217276a0d8b83f11040226c86ecd4e2306c4e, go version go1.26.12 linux/amd64
- Postgres: PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit

### All tables

2026-12-24T14:29:21Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `a1f217276a0d8b83f11040226c86ecd4e2306c4e`.
AMD EPYC 7763 64-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1117 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.94, 1.88, 2.77, 2.93, 2.38, 3.00, 2.73, 2.52, 2.49, 2.90, 2.50, 2.54, 2.67, 2.32, 2.83.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 4.39 (4.33–4.47) | 0.18 (0.18–0.20) | – |
| empty database, 5 starts | 4.83 (4.81–4.98) | 0.32 (0.31–0.33) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 360 (360–360) | 94 (92–95) | 873 (873–874) |
| idle after start, RSS, main process | 303 (302–303) | 94 (92–95) | 140 (139–140) |
| idle after start, PSS, all processes | 344 (344–344) | 94 (92–95) | 763 (762–763) |
| after the first recall, RSS, all processes | 414 (414–414) | 96 (96–97) | 927 (927–928) |
| after the first recall, RSS, main process | 355 (355–355) | 96 (96–97) | 140 (139–140) |
| after the first recall, PSS, all processes | 398 (398–398) | 96 (96–97) | 817 (817–817) |
| at the end of the load, RSS, all processes | 454 (454–456) | 139 (138–141) | 1041 (1040–1042) |
| at the end of the load, RSS, main process | 394 (394–395) | 139 (138–141) | 140 (139–140) |
| at the end of the load, PSS, all processes | 438 (438–439) | 139 (138–141) | 922 (921–923) |
| idle after the load, RSS, all processes | 454 (454–456) | 139 (138–141) | 1041 (1040–1042) |
| idle after the load, RSS, main process | 394 (394–395) | 139 (138–141) | 140 (139–140) |
| idle after the load, PSS, all processes | 438 (438–439) | 139 (138–141) | 922 (921–923) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 80.2 | 45.1 | 80.0 |
| recall, no date, p95 of 400 | 90.8 | 55.2 | 93.2 |
| recall, no date, max of 400 | 102.2 | 69.6 | 101.7 |
| recall, no date, p50 of each round (min–max) | 79.6 (78.7–82.8) | 45.0 (43.6–47.0) | 81.3 (77.9–82.1) |
| recall, with a date, p50 of 400 | 92.1 | 54.4 | 93.9 |
| recall, with a date, p95 of 400 | 112.2 | 70.8 | 113.0 |
| recall, with a date, max of 400 | 132.8 | 77.0 | 147.7 |
| recall, with a date, p50 of each round (min–max) | 92.1 (90.7–94.8) | 54.7 (54.0–55.6) | 93.9 (92.6–95.8) |
| reflect, p50 of 400 | 182.1 | 101.8 | 183.4 |
| reflect, p95 of 400 | 209.1 | 119.1 | 209.2 |
| reflect, max of 400 | 245.6 | 143.9 | 260.3 |
| reflect, p50 of each round (min–max) | 179.7 (179.3–186.5) | 101.6 (100.2–103.6) | 183.4 (180.7–186.3) |
| retain, p50 of 400 | 81.9 | 54.0 | 79.9 |
| retain, p95 of 400 | 100.8 | 65.0 | 96.1 |
| retain, max of 400 | 117.0 | 86.2 | 114.1 |
| retain, p50 of each round (min–max) | 82.4 (78.5–85.0) | 54.2 (52.3–55.7) | 78.9 (78.5–82.0) |
| first recall after a start | 239 (235–253) | 67 (66–69) | 247 (237–259) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 20 (19–21) | 29 (28–29) | 22 (21–22) |
| recall, no date, p50 | 384.1 | 264.3 | 354.9 |
| recall, no date, p95 | 552.9 | 362.7 | 501.8 |
| recall, with a date, requests/s | 19 (18–19) | 25 (24–25) | 20 (19–20) |
| recall, with a date, p50 | 416.5 | 315.2 | 394.9 |
| recall, with a date, p95 | 569.4 | 431.4 | 526.2 |
| reflect, requests/s | 9 (8–9) | 17 (16–17) | 10 (10–10) |
| reflect, p50 | 904.3 | 483.4 | 765.5 |
| reflect, p95 | 1073.8 | 604.4 | 1008.7 |
| retain, requests/s | 22 (22–23) | 26 (26–28) | 22 (22–23) |
| retain, p50 | 349.5 | 297.2 | 349.5 |
| retain, p95 | 449.9 | 370.6 | 468.9 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 55 (50–56) | 28 (28–39) | 64 (63–72) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 85 (82–91) | 100 (100–100) | 92 (91–93) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 53 (51–54) | 32 (30–41) | 65 (63–66) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 89 (88–89) | 100 (100–100) | 95 (93–96) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 56 (55–57) | 46 (46–47) | 85 (85–86) |
| reflect, the CPUs of Postgres, the fake model and the client | 58 (56–60) | 99 (99–99) | 70 (69–72) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 38 (37–38) | 17 (16–26) | 49 (48–52) |
| retain, the CPUs of Postgres, the fake model and the client | 93 (92–94) | 99 (99–99) | 96 (96–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 40.7 (40.1–42.7) | 16.9 (16.9–17.5) | 41.7 (39.9–43.2) |
| recall, no date: Postgres, for comparison | 53.4 (53.2–55.0) | 42.2 (41.0–43.9) | 54.4 (53.1–54.9) |
| recall, with a date | 45.8 (44.9–47.3) | 22.1 (21.8–22.5) | 47.3 (46.5–48.4) |
| recall, with a date: Postgres, for comparison | 61.9 (60.3–63.1) | 55.5 (55.1–56.1) | 62.8 (62.3–63.9) |
| reflect | 107.7 (106.8–112.4) | 48.7 (47.8–49.9) | 110.5 (109.5–112.7) |
| reflect: Postgres, for comparison | 65.8 (64.2–66.8) | 52.2 (51.8–52.4) | 66.1 (65.1–68.3) |
| retain | 32.7 (31.1–34.9) | 12.9 (12.4–13.1) | 31.7 (30.7–33.8) |
| retain: Postgres, for comparison | 51.3 (48.8–52.8) | 44.3 (42.6–46.4) | 49.4 (49.3–51.8) |
| recall, no date, concurrency 8 | 49.4 (47.8–50.5) | 18.5 (18.4–19.2) | 58.0 (57.2–61.6) |
| recall, no date, concurrency 8: Postgres, for comparison | 78.0 (76.7–80.2) | 63.3 (62.8–64.8) | 79.7 (78.2–81.1) |
| recall, with a date, concurrency 8 | 54.8 (53.6–57.8) | 24.2 (23.9–24.6) | 64.0 (62.8–65.3) |
| recall, with a date, concurrency 8: Postgres, for comparison | 90.0 (88.6–92.1) | 75.7 (75.2–77.3) | 91.7 (89.5–91.9) |
| reflect, concurrency 8 | 122.6 (119.3–131.7) | 54.6 (54.0–55.7) | 165.1 (163.0–168.3) |
| reflect, concurrency 8: Postgres, for comparison | 92.8 (92.1–95.0) | 77.9 (76.5–80.1) | 95.5 (94.7–96.3) |
| retain, concurrency 8 | 32.0 (30.0–33.4) | 13.0 (12.6–13.1) | 42.0 (39.9–43.1) |
| retain, concurrency 8: Postgres, for comparison | 77.2 (75.0–80.0) | 70.0 (66.6–71.3) | 80.8 (77.0–81.9) |
| idle, ms of CPU per second | 3.9 (3.2–4.0) | 3.2 (3.1–3.2) | 7.5 (7.2–8.8) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 81.4% | 52.1% | 72.7% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 84.3% | 51.1% | 78.1% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 82.6% | 52.9% | 85.4% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 87.5% | 63.7% | 88.4% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 86.0% | 54.6% | 88.2% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 89.5% | 62.0% | 90.6% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 66.2 |
| go measured image files | 124.1 |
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
