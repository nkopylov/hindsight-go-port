# TEI providers and the compose `local` profile

**Result:** the port has the original's `tei` embeddings provider (`RemoteTEIEmbeddings`) and `tei` reranker
(`RemoteTEICrossEncoder`). Both also work as reranker failover members. The compose `local` profile runs
the original's default local models in Text Embeddings Inference (TEI). Against a real TEI server, 1.3.0 and the
port stored byte-equal vectors and recalled in the same order for every query. The two remaining differences
are in rows P5-DV-26 and P5-DV-27 of `docs/deviations.md`.

## Built

| Path | What |
|---|---|
| `internal/tei` | the shared HTTP client: retries on 429, 5xx and the transport errors of `tei_retry`, `Retry-After`, the 5 s cap with jitter, aiohttp's one resend of a GET after a disconnect |
| `internal/embeddings/tei.go`, `embeddings.go` | `TEIBackend`: startup probe (`GET /info`, `POST /embed ["test"]`), `/embed` batches, error texts, model id `tei::<dim>` |
| `internal/rerank/tei.go`, `rerank.go`, `wrapper.go`, `failover.go`, `member.go` | `TEI`: process-wide FIFO request limit, grouping by query, batches, `X-Hindsight-Bank-Id`, score mapping; startup initialization with the failover chain's tolerance of failed members |
| `internal/config/reranker.go` | `RERANKER_{n}_TEI_URL`, `_TEI_BATCH_SIZE`, `_TEI_MAX_CONCURRENT`, `_TEI_HTTP_TIMEOUT` for failover members |
| `cmd/hindsight-api` | the server initializes the reranker at startup next to the embeddings probe, as 1.3.0 does |
| `tools/pyoracle` | oracle `embeddings.tei_remote`; `recall.rerank_remote` drives `tei` too |
| `scripts/harness/tei-e2e.sh`, `tei_e2e.py` | the comparison against a real TEI server below |
| `docker-compose.yml` | services `tei-embed` and `tei-rerank` under the `local` profile |

The configuration fields already existed in `internal/config/fields.gen.go`; `tools/configscan/dropped.tsv` is
unchanged.

## Parity

| Check | Result |
|---|---|
| `HS_ORACLE=1 go test ./internal/embeddings -run 'TestGoldenTEI\|TestOracleTEI\|TestTEIRetryDelay'` | 26 goldens pass; 1000 random scripted servers (seed 1964528065667338553), 0 mismatches; `test_tei_retry.py` cases pass |
| `HS_ORACLE=1 go test ./internal/rerank -run 'TestGoldenRemote\|TestOracleRemote\|TestTEI'` | 72 goldens (36 `tei`) pass; 2000 random failover chains with `tei` members (seed 7948532785311651289), 0 mismatches; batch limit test passes |
| `go test ./internal/tei` | pass: a truncated body is retried (from `test_tei_embeddings.py`); socket errors follow the errno set for the reranker; a GET is resent once after a disconnect |
| `HS_ORACLE=1 go test -tags oracle ./internal/config` | pass; `TestOracleRerankerMembers` accepted 1024 of 1500 random environments with TEI member settings, same as Python |

The goldens and the oracle compare request bodies and headers, sleeps, error classes and texts, `llm_requests`
rows and the health note. They do not cover a 2xx answer that is not JSON. 1.3.0 parses `/embed` with orjson,
whose error text differs from the port's (P5-DV-26).

### Against a real TEI server

`scripts/harness/tei-e2e.sh` starts TEI with `BAAI/bge-small-en-v1.5` and `hindsight-ai/hs-rerank-1`, one
pgvector database each for 1.3.0 (`.venv-ref`) and the port, and `cmd/hsfakellm` as the LLM. It retains the
same 8 items on both servers, compares the stored vectors in SQL, then runs 6 recalls with the `tei` reranker
and compares the order and the cross-encoder scores in the trace. A full run with its own containers took 49 s
with the models already in the `hstei-e2e-cache` volume.

```sh
TEI_IMAGE=ghcr.io/huggingface/text-embeddings-inference:cpu-arm64-1.9.4 TEI_PLATFORM=linux/arm64 \
  scripts/harness/tei-e2e.sh    # report in runs/tei-e2e/report.json
```

| Measure | Result |
|---|---|
| memories stored | 8 and 8, the same texts |
| vectors | 384 dimensions, 8 of 8 byte-equal, max abs difference 0 |
| recall order | the same for 6 of 6 queries, 8 results each, in both runs |
| cross-encoder scores | 48 compared per run, max abs difference 2.2e-10 and 8.3e-11 in two runs |

The score difference comes from TEI. The same pair sent 16 times in parallel got scores up to 4e-11 apart, while
alone and in a batch it scored the same. The script's default image is the original's `cpu-1.9.3`
(linux/amd64); the runs above used `cpu-arm64-1.9.4` on an arm64 host.

### Databases from the original's `local` embeddings

The original's default `local` provider runs `BAAI/bge-small-en-v1.5` with sentence-transformers. I checked
whether a database built that way works with the port and TEI:
- **Vectors:** sentence-transformers 6.3.0 (`encode_document`, as `LocalSTEmbeddings` calls it) and TEI
  `cpu-arm64-1.9.4` on 7 texts. Max abs difference 1.7e-7, lowest cosine similarity 0.99999998, 0 of 7
  byte-equal.
- **Server:** 1.3.0 with `EMBEDDINGS_PROVIDER=local` and reranker `rrf` retained the 8 items into a fresh
  database (a copy of `.venv-ref` with sentence-transformers added). The port with `tei` then started on that
  database (`Schema startup: [verify] (dimension 384, tei::384)`). It recalled the same order as 1.3.0 for
  6 of 6 queries, and retained and recalled a new item.

## Compose `local` profile

`tei-embed` and `tei-rerank` use `${HINDSIGHT_TEI_IMAGE:-ghcr.io/huggingface/text-embeddings-inference:cpu-1.9.3}`
with `--model-id <model> --auto-truncate`, as in the original's docs. Both have `read_only`, `cap_drop: [ALL]`,
`no-new-privileges`, a `/tmp` tmpfs and the `tei-models` volume on `/data`. The server's `depends_on` waits for
them when the profile is active (`required: false` otherwise).

**arm64:** `cpu-1.9.3` is published for linux/amd64 only, and so are `cpu-1.8.3`, `cpu-1.9.4` and `cpu-latest`.
TEI publishes arm64 CPU builds as `cpu-arm64-*`: `1.9`, `1.9.4`, `1.10`, `1.10.0`, `1.10.1`, `latest`, with no
`1.9.3`. The TEI README lists `cpu-arm64-1.10` for arm64. This profile documents `cpu-arm64-1.9.4`, the arm64 build closest
to the original's 1.9.3, and that is the tag tested here. Under
emulation on the same host, `cpu-1.9.3` served the embeddings model after 154 s (download included). Its
reranker was still warming up after 9 minutes, next to a second TEI container, so it was stopped.

Verification, with images built from this branch (tag `tei-dev`) and the arm64 TEI image:

```sh
HINDSIGHT_PORT=18892 HINDSIGHT_VERSION=tei-dev \
HINDSIGHT_TEI_IMAGE=ghcr.io/huggingface/text-embeddings-inference:cpu-arm64-1.9.4 HINDSIGHT_TEI_PLATFORM=linux/arm64 \
HINDSIGHT_API_EMBEDDINGS_PROVIDER=tei HINDSIGHT_API_RERANKER_PROVIDER=tei \
  docker compose -p hstei --profile demo --profile local up -d --wait
# smoke test: health, bank, retain, recall, MCP tools/list against http://127.0.0.1:18892
docker compose -p hstei --profile demo --profile local down -v
```

- **Smoke test:** health, bank, retain and recall passed, and MCP listed 39 tools.
- **Server log:** `Reranker: TEI provider initialized (model: hindsight-ai/hs-rerank-1)` and
  `Embeddings: TEI provider initialized (model: BAAI/bge-small-en-v1.5, dim: 384)`. The recall's phases show
  `reranking=227ms`.
- **Restart:** after restarting both TEI containers, recall worked again with no server restart.

Docker Desktop on Apple silicon, 2 CPUs and 16 GB for the VM, empty `tei-models` volume, images already pulled:

| | `tei-embed` | `tei-rerank` |
|---|---|---|
| start to ready, first start | 12 s (download 1.4 s) | 61 s (download 4.2 s, warm-up 46 s) |
| RAM after the smoke test | 299 MiB | 6.0 GiB (TEI defaults) |
| RAM after a restart | 267 MiB | 4.6 GiB (TEI defaults) |

With `--max-batch-tokens 2048 --max-client-batch-size 128` (now in the compose file), a standalone `tei-rerank`
(`cpu-arm64-1.9.4`) was ready in about 10 s and stayed at 578–608 MiB: after 3 short reranks, after one request
with 128 short documents (200 in 1.4 s) and after one with 32 documents of 6,000 words each (200 in 57 s,
truncated to 2,048 tokens). `/info` reports `max_input_length` 2048 for hs-rerank-1. Without
`--max-client-batch-size 128`, 128 documents got 422 `batch size 128 > maximum allowed batch size 32`; the
server's `RERANKER_TEI_BATCH_SIZE` default is 128, as in the original. `--max-batch-tokens 512` brought RAM to
312 MiB but is below the model's input limit, so it is not used.

`up --wait` returned after 71 s on the first start and 27 s on a restart of the TEI containers. The models
take 329 MB in the volume. The arm64 image is 343 MB and the amd64 one 686 MB.

## Not done

- A real LLM in `.env` with the `local` profile was not run (no paid calls). The profile only adds the TEI
  services and the two URL defaults, independent of the LLM settings.
- The amd64 image was not run on an amd64 host.
- `cmd/hsfakellm` has no `/embed` or `/rerank`: the oracle tests use scripted `httptest` servers, so CI does not
  need TEI.
