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
go run ./tools/hsload compare-tables docs/benchmarks/v0.13.0/raw.json docs/benchmarks.md    # writes "Results" below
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
- **The port lacks a few features,** see the [differences](../README.md#differences-from-hindsight). Switching knowledge banks off
  in Python made no difference in a test run.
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

| | v0.3.0 | v0.3.1 | v0.8.0 | v0.9.0 | v0.10.0 | v0.11.0 | v0.12.0 | v0.13.0 |
|---|---|---|---|---|---|---|---|---|
| Recall, no date | 26% slower | 26% faster | 43% faster | 42% faster | 41% faster | 44% faster | 44% faster | 40% faster |
| Recall, with a date | 31% slower | 23% faster | 42% faster | 41% faster | 42% faster | 42% faster | 41% faster | 40% faster |
| Reflect | 50% slower | 30% faster | 44% faster | 44% faster | 44% faster | 45% faster | 44% faster | 45% faster |
| Retain | 26% faster | 29% faster | 34% faster | 33% faster | 34% faster | 30% faster | 34% faster | 37% faster |
| Memory after start | 141 MB | 145 MB | 93 MB | 95 MB | 94 MB | 94 MB | 94 MB | 95 MB |
| Start, database ready | 1.96 s | 1.15 s | 0.2 s | 0.2 s | 0.2 s | 0.2 s | 0.2 s | 0.1 s |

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

Tables from `docs/benchmarks/v0.13.0/raw.json`, which holds every sample.

### Summary

Medians of all rounds; p95 is over all requests of a kind.

| | Hindsight (Python) 1.3.3 | Python, 2 workers | This port | Port against Python |
|---|---|---|---|---|
| Start, database ready | 3.35 s | – | 0.12 s | 26.8× better |
| Memory, idle after start (all processes, RSS) | 361 MB | 874 MB | 95.5 MB | 3.8× better |
| Memory, idle after the load (all processes, RSS) | 458 MB | 1045 MB | 142 MB | 3.2× better |
| Recall, no date, p50 | 50.0 ms | 50.9 ms | 30.1 ms | 1.7× better |
| Recall, no date, p95 | 57.1 ms | 58.5 ms | 36.9 ms | 1.5× better |
| Recall, with a date, p50 | 57.9 ms | 57.2 ms | 34.5 ms | 1.7× better |
| Recall, with a date, p95 | 70.8 ms | 69.2 ms | 44.0 ms | 1.6× better |
| Reflect, p50 | 116 ms | 114 ms | 64.4 ms | 1.8× better |
| Reflect, p95 | 143 ms | 135 ms | 78.8 ms | 1.8× better |
| Retain, p50 | 52.4 ms | 50.9 ms | 33.0 ms | 1.6× better |
| Retain, p95 | 64.9 ms | 63.4 ms | 38.7 ms | 1.7× better |
| Recall, no date, 8 at a time, requests per second | 32.2 | 34.9 | 48.3 | 1.5× better |
| Recall, with a date, 8 at a time, requests per second | 30.0 | 33.2 | 42.0 | 1.4× better |
| Reflect, 8 at a time, requests per second | 13.3 | 16.0 | 28.0 | 2.1× better |
| Retain, 8 at a time, requests per second | 31.2 | 34.0 | 40.5 | 1.3× better |
| CPU time per request: recall, no date | 24.9 ms | 26.2 ms | 10.4 ms | 2.4× better |
| CPU time per request: recall, with a date | 28.9 ms | 28.9 ms | 12.5 ms | 2.3× better |
| CPU time per request: reflect | 70.0 ms | 68.4 ms | 30.6 ms | 2.3× better |
| CPU time per request: retain | 21.6 ms | 20.4 ms | 7.12 ms | 3.0× better |
| Installed size (virtualenv, binary) | 1186 MB | – | 68.1 MB | 17.4× better |
| Image, compressed (upstream's `-slim`, ours) | 526 MB | – | 56.9 MB | 9.3× better |

### Where Python is better

Every figure where the port is behind, however little:

In none of the figures of the summary, nor at p50 and p95 with several requests at a time.

### Machine and versions

- Measured: 2026-12-24T17:14:23Z
- CPU: AMD EPYC 9V45 96-Core Processor, amd64, 4 CPUs
- CPUs of the server: 0,1
- CPUs of Postgres, the fake model and the client: 2,3
- System: Ubuntu 26.04.1 LTS 29.4.2, Linux 7.0.0-1024-azure
- Python server: hindsight-api-slim 1.3.3 on Python 3.11.18
- Port: 415f6d69b0bd35b685da3a1414a8ff0764759f4a, go version go1.26.12 linux/amd64
- Postgres: PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit

### All tables

2026-12-24T17:14:23Z; hindsight-api-slim 1.3.3 on Python 3.11.18; Go port at `415f6d69b0bd35b685da3a1414a8ff0764759f4a`.
AMD EPYC 9V45 96-Core Processor, Docker with 4 CPUs; PostgreSQL 18.7 (Debian 18.7-1.pgdg12+2); 5 rounds.
Bank: 1664 facts and 1123 observations. CPUs of the server: 0,1; of Postgres, the fake model and the client: 2,3. Other running containers: 0. Load average before each round: 1.87, 1.85, 3.03, 2.24, 2.24, 3.25, 2.62, 1.93, 2.57, 2.40, 2.36, 2.24, 2.81, 2.04, 2.59.

**Start to first answer on /health, seconds: median (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| seeded database, 12 starts | 3.35 (3.25–3.43) | 0.12 (0.12–0.13) | – |
| empty database, 5 starts | 3.60 (3.58–3.71) | 0.20 (0.20–0.21) | – |

**Memory, MB (10^6 bytes): median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| idle after start, RSS, all processes | 361 (360–362) | 95 (93–97) | 874 (873–875) |
| idle after start, RSS, main process | 303 (303–304) | 95 (93–97) | 140 (140–140) |
| idle after start, PSS, all processes | 345 (344–345) | 95 (93–97) | 763 (762–763) |
| after the first recall, RSS, all processes | 415 (415–416) | 98 (97–99) | 929 (927–930) |
| after the first recall, RSS, main process | 355 (355–356) | 98 (97–99) | 140 (140–140) |
| after the first recall, PSS, all processes | 399 (398–399) | 98 (97–99) | 818 (816–818) |
| at the end of the load, RSS, all processes | 458 (455–460) | 142 (140–142) | 1045 (1044–1046) |
| at the end of the load, RSS, main process | 397 (395–400) | 142 (140–142) | 140 (140–140) |
| at the end of the load, PSS, all processes | 441 (439–443) | 142 (140–142) | 925 (924–926) |
| idle after the load, RSS, all processes | 458 (455–460) | 142 (140–142) | 1045 (1044–1046) |
| idle after the load, RSS, main process | 397 (395–400) | 142 (140–142) | 140 (140–140) |
| idle after the load, PSS, all processes | 441 (439–443) | 142 (140–142) | 925 (924–926) |

**Latency, one request at a time, ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, p50 of 400 | 50.0 | 30.1 | 50.9 |
| recall, no date, p95 of 400 | 57.1 | 36.9 | 58.5 |
| recall, no date, max of 400 | 80.1 | 51.4 | 84.9 |
| recall, no date, p50 of each round (min–max) | 49.9 (48.8–53.9) | 29.9 (29.4–31.8) | 50.6 (49.5–53.7) |
| recall, with a date, p50 of 400 | 57.9 | 34.5 | 57.2 |
| recall, with a date, p95 of 400 | 70.8 | 44.0 | 69.2 |
| recall, with a date, max of 400 | 92.8 | 65.0 | 95.8 |
| recall, with a date, p50 of each round (min–max) | 58.5 (56.0–58.8) | 34.0 (33.3–37.4) | 57.6 (56.4–58.5) |
| reflect, p50 of 400 | 116.3 | 64.4 | 113.9 |
| reflect, p95 of 400 | 142.8 | 78.8 | 135.3 |
| reflect, max of 400 | 204.6 | 97.0 | 157.5 |
| reflect, p50 of each round (min–max) | 114.7 (113.6–121.0) | 65.2 (63.1–65.6) | 113.3 (109.0–119.5) |
| retain, p50 of 400 | 52.4 | 33.0 | 50.9 |
| retain, p95 of 400 | 64.9 | 38.7 | 63.4 |
| retain, max of 400 | 124.5 | 60.4 | 78.0 |
| retain, p50 of each round (min–max) | 52.6 (48.8–57.7) | 32.5 (31.8–35.5) | 50.2 (49.4–53.8) |
| first recall after a start | 167 (162–184) | 44 (42–50) | 170 (169–190) |

**Concurrency 8: requests per second, median of the rounds (min–max), and latency in ms**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, requests/s | 32 (28–33) | 48 (47–50) | 35 (33–36) |
| recall, no date, p50 | 251.7 | 159.0 | 221.1 |
| recall, no date, p95 | 345.5 | 218.7 | 323.0 |
| recall, with a date, requests/s | 30 (28–32) | 42 (41–44) | 33 (32–33) |
| recall, with a date, p50 | 261.1 | 183.1 | 234.5 |
| recall, with a date, p95 | 354.3 | 258.4 | 329.2 |
| reflect, requests/s | 13 (11–14) | 28 (27–29) | 16 (15–17) |
| reflect, p50 | 593.8 | 282.8 | 486.6 |
| reflect, p95 | 746.4 | 362.0 | 685.0 |
| retain, requests/s | 31 (30–36) | 41 (40–44) | 34 (31–36) |
| retain, p50 | 239.8 | 188.4 | 229.4 |
| retain, p95 | 335.3 | 249.9 | 329.9 |

**How busy the CPUs were at concurrency 8, %: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date, the server's CPUs | 50 (48–50) | 29 (28–29) | 68 (64–69) |
| recall, no date, the CPUs of Postgres, the fake model and the client | 76 (73–81) | 100 (100–100) | 88 (86–90) |
| recall, no date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| recall, with a date, the server's CPUs | 53 (53–54) | 31 (30–32) | 70 (68–71) |
| recall, with a date, the CPUs of Postgres, the fake model and the client | 80 (77–84) | 100 (99–100) | 91 (91–92) |
| recall, with a date, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| reflect, the server's CPUs | 53 (53–54) | 50 (50–50) | 87 (83–88) |
| reflect, the CPUs of Postgres, the fake model and the client | 51 (46–52) | 98 (97–98) | 64 (64–67) |
| reflect, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |
| retain, the server's CPUs | 38 (35–41) | 15 (15–15) | 50 (47–52) |
| retain, the CPUs of Postgres, the fake model and the client | 89 (86–92) | 98 (98–99) | 95 (94–97) |
| retain, taken by other virtual machines, all CPUs | 0 (0–0) | 0 (0–0) | 0 (0–0) |

**CPU time per request, ms: median of the rounds (min–max)**

| | python | go | python-2-workers |
|---|---|---|---|
| recall, no date | 24.9 (24.6–28.3) | 10.4 (10.0–10.8) | 26.2 (25.2–28.3) |
| recall, no date: Postgres, for comparison | 33.7 (32.5–35.0) | 27.5 (27.0–29.9) | 34.1 (32.8–35.4) |
| recall, with a date | 28.9 (27.6–30.4) | 12.5 (12.4–13.7) | 28.9 (27.9–29.9) |
| recall, with a date: Postgres, for comparison | 38.9 (37.8–39.7) | 33.8 (33.0–37.0) | 38.5 (38.0–39.5) |
| reflect | 70.0 (69.6–77.9) | 30.6 (29.7–31.3) | 68.4 (65.4–73.6) |
| reflect: Postgres, for comparison | 42.2 (42.0–43.0) | 35.3 (33.8–35.8) | 42.1 (41.2–43.5) |
| retain | 21.6 (19.6–23.7) | 7.1 (6.9–7.4) | 20.4 (19.6–21.5) |
| retain: Postgres, for comparison | 32.4 (30.5–36.0) | 27.0 (26.3–29.1) | 31.0 (30.7–34.6) |
| recall, no date, concurrency 8 | 29.9 (29.3–34.6) | 11.5 (11.1–11.9) | 37.9 (36.4–39.5) |
| recall, no date, concurrency 8: Postgres, for comparison | 45.2 (43.3–47.8) | 37.9 (36.4–38.9) | 46.8 (46.2–48.8) |
| recall, with a date, concurrency 8 | 34.5 (33.3–37.6) | 14.2 (13.7–14.5) | 41.6 (39.6–42.4) |
| recall, with a date, concurrency 8: Postgres, for comparison | 50.1 (49.5–51.8) | 44.2 (42.2–45.0) | 52.0 (51.0–53.1) |
| reflect, concurrency 8 | 78.1 (74.4–91.8) | 34.8 (33.4–36.0) | 103.5 (99.3–115.1) |
| reflect, concurrency 8: Postgres, for comparison | 54.3 (53.4–57.5) | 45.9 (45.2–48.1) | 56.5 (55.0–60.3) |
| retain, concurrency 8 | 22.0 (20.5–24.2) | 7.4 (7.1–7.6) | 27.5 (25.1–30.9) |
| retain, concurrency 8: Postgres, for comparison | 51.0 (47.2–54.4) | 45.0 (42.3–46.4) | 53.6 (49.6–57.3) |
| idle, ms of CPU per second | 3.2 (2.9–3.6) | 2.3 (2.2–2.3) | 6.3 (5.6–7.5) |

**Same work: the answers compared request by request**

| | requests | identical answer | memories in both, of all (mean) | the same, worst request | the same, first 10 (mean) | memories in both with equal scores |
|---|---|---|---|---|---|---|
| python and go: recall, no date | 1200 | 0.2% | 83.3% | 51.3% | 74.5% | 100.0% |
| python and go: recall, with a date | 1200 | 0.0% | 86.1% | 51.3% | 81.2% | 100.0% |
| python and go: reflect | 1200 | 99.2% |  |  |  |  |
| python and python, two rounds: recall, no date | 960 | 0.1% | 84.1% | 53.5% | 86.3% | 100.0% |
| python and python, two rounds: recall, with a date | 960 | 0.0% | 88.4% | 60.0% | 88.3% | 100.0% |
| python and python, two rounds: reflect | 960 | 99.2% |  |  |  |  |
| python and python-2-workers: recall, no date | 1200 | 0.2% | 84.6% | 53.1% | 87.7% | 100.0% |
| python and python-2-workers: recall, with a date | 1200 | 0.0% | 89.3% | 59.4% | 89.9% | 100.0% |
| python and python-2-workers: reflect | 1200 | 99.2% |  |  |  |  |

**On disk**

| | MB (10^6 bytes) |
|---|---|
| go binary | 68.1 |
| go measured image files | 139.2 |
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
