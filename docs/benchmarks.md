# Benchmarks: Hindsight (Python) and this port, side by side

> **No final numbers yet.** The tables below are empty until the release build is measured on a quiet machine. The
> benchmark itself is complete and can be run as described here.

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
  common in recall, and Hindsight orders them by chance, differently in each process, which changes what fits into the
  answer. The port orders them by their content. So no two processes return quite the same memories, and the table
  also compares Python with itself. The scores of the memories that both return must be equal.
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

To be filled in from the first full run.

## Not measured

- Machines other than the one named under Results; long runs of hours; banks much larger than a few thousand memories.
- Start with cold disk caches, for example the first start after a reboot.
- MCP requests, background consolidation, and a real model.
