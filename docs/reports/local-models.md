# The default `local` models in pure Go

**Result.** The port runs the original's two default models inside the server: `BAAI/bge-small-en-v1.5` for
embeddings and `hindsight-ai/hs-rerank-1` for reranking. The code is our own, in Go and Go assembly, without cgo and
without a framework. The binary stays one static file. Vectors and scores match Python's to float32 noise, and both
servers can work on one database. On two CPUs of linux/arm64 it was not slower than Python and used less memory.

**Not measured: the speed on amd64.** The machine for this work was an arm64 Mac. The workflow
[`local-models.yml`](../../.github/workflows/local-models.yml) measures it, see [below](#measuring-amd64).

## The models

| | embeddings | reranker |
|---|---|---|
| name | `BAAI/bge-small-en-v1.5` | `hindsight-ai/hs-rerank-1` |
| revision | `5c38ec7c405ec4b44b94cc5a9bb96e735b38267a` | `6bc7caf42bfcd5873ed76309cd0785cb1f550f51` |
| license | MIT | MIT |
| kind | BERT, 12 layers, 384 dimensions, first-token pooling, up to 512 tokens | ModernBERT, 8 layers, up to 8192 tokens |

Both licences allow shipping the models in an image, with their notices. Hindsight names no revision; these were the
newest ones on 2026-12-21.

A recall sends the reranker up to 300 candidates (`HINDSIGHT_API_RERANKER_MAX_CANDIDATES`).

## The choice

| | own code | hugot 0.9.1 (GoMLX) |
|---|---|---|
| runs the two models | yes | only with two patches: it refuses the reranker's separator and averages the tokens for the embeddings |
| largest difference to Python, vectors | 3.0e-7 | 8.2e-6 |
| largest difference to Python, scores | 9.5e-6 | 0.062 |
| peak memory | 0.6 GB | 7.8–8.2 GB |
| benchmark program | 6.4–6.9 MB, static | 43–50 MB, dynamically linked |
| Go | 1.26, as now | 1.27 and `GOEXPERIMENT=simd` |

`hindsight-api` grows by 0.2 MB (50.0 MB on linux/amd64, 47.6 MB on linux/arm64) and is statically linked on both.

The matrix kernels are in `internal/nn`: NEON on arm64; AVX2 or AVX-512 on amd64, chosen at start; plain Go elsewhere.

## Speed and memory on linux/arm64

Docker on an Apple silicon Mac, `--cpus=2`, two threads, the versions of the original's `uv.lock` (torch 2.13.0,
sentence-transformers 6.2.0). Runs of the programs alternated; the table has the lowest, the median and the highest run.
**The Mac was busy with other work, so the spread is wide. Read the numbers as a comparison, not as what a server
does.** CPU time is less sensitive to the load than wall time.

| | Go, 5 runs | Python, 3 runs | hugot, 2 runs |
|---|---|---|---|
| embed 1 query | 10 / 13 / 25 ms | 11 / 143 / 213 ms | 14 / 15 ms |
| embed 8 texts | 0.30 / 0.45 / 1.8 s | 0.36 / 1.5 / 3.8 s | 0.37 / 0.39 s |
| embed 64 texts | 2.0 / 3.2 / 11.1 s | 5.4 / 11.2 / 11.3 s | 2.8 / 2.9 s |
| rerank 32 pairs | 0.73 / 0.92 / 3.1 s | 1.1 / 3.8 / 4.5 s | 0.91 / 0.95 s |
| **rerank 300 pairs** | **7.0 / 7.8 / 31.0 s** | **13.7 / 20.7 / 33.4 s** | 8.8 / 9.1 s |
| the same, CPU time | 11.3 / 13.1 / 19.6 s | 21.7 / 29.0 / 32.2 s | 14.4 / 14.6 s |
| rerank 8 long pairs | 4.2 / 7.0 / 24.7 s | 10.8 / 12.2 / 12.4 s | 11.7 / 14.1 s |
| peak memory | 0.59–0.66 GB | 1.58–1.76 GB | 7.8–8.2 GB |

So a recall with a full set of 300 candidates takes seconds on two CPUs, in Python too.

## Same results as Python

- **Tokenizers.** 3861 texts, among them other languages, emoji, control characters and empty ones: 0 differences. Of
  all 1,112,064 code points, the embedding tokenizer treats 568 differently, all newer than the Unicode version of
  Python's library; the reranker's none.
- **Vectors.** Largest difference 3.0e-7, lowest cosine 0.9999998.
- **Scores.** 203 pairs, among them empty texts and texts cut at 8192 tokens: largest difference 1.7e-5.
- **Order.** Of the 44,850 pairs of candidates among 300, none changed places.

`internal/localmodel` has these checks as golden files: small random models that always run, and the real ones with
`HS_LOCAL_MODELS=1`. `tools/localmodels/golden.py` makes the files.

### Two servers, one database

`scripts/harness/local-e2e.sh` starts Hindsight 1.3.3 and the port with only an LLM configured (a fake one), so both
use the default models.

| Check | Result |
|---|---|
| the same texts stored by each on its own database | 306 of 306 memories, vectors differ by at most 2.9e-7 |
| model id each server gives the database | `local:BAAI/bge-small-en-v1.5:384` on both |
| both servers on Python's database, 67 recalls, 13,566 results | the same results; 65 recalls in the same order, 2 with one pair of neighbours swapped, whose scores differ by 4e-6 and 1e-6; scores differ by at most 1.2e-5 |
| both servers on Go's database | the same numbers |
| a memory added by one is found by the other | yes, both ways on both databases |

## Where the models come from

As in Python: the Hugging Face cache, or a directory named as the model. `localmodels download`
(`go run ./tools/localmodels download`) fills the cache, for example for an image. A cache filled by Python works in
Go, and the other way round; both were tried offline. The two default models are pinned: revision and SHA-256.

For an image, fill a cache and set `HF_HOME`, rather than name a directory: the model's name is part of the id
that the server gives the database, so a directory would change it.

## Measuring amd64

Run the workflow "Local models" on GitHub (Actions → Local models → Run workflow; that needs the file on the default
branch), or push a branch named `bench/local-models-<anything>`. It runs the kernel tests and the golden tests with
the real models, then Python and Go in turn, three times, on two CPUs. The numbers are on the run's summary page, below
the CPU's description.

What to look at: `rerank 300 pairs`, Go against Python in the same run; "pairs of candidates in another order"; and which
kernel tests were skipped. The AVX-512 one is skipped on a CPU without it. That kernel has not run anywhere yet; the
AVX2 one passes its tests under emulation.
