# What is left to full parity

**Where it stands on 2026-12-24, with v0.12.0.** Tiers 0, 1 and 2 of the recommendation below are done, and from tier 3 the Batch
API, the subscriptions, S3, Google Cloud Storage and Azure, knowledge banks with audio and video, and Hindsight's three ready extensions. Every HTTP route of
Hindsight 1.4.1 is there except the 5 that Hindsight itself has removed, and 14 of 15 task types run. What is left:

| Left | Effort, ad |
|---|---|
| Decision model, with the reranker `typesafe` | 6–9 |
| Other Postgres extensions, and vector indexes on demand | 7.5–12.5 |
| Read replica, password rotation, Entra and Anthropic workload identity | 2.5–5 |
| Chinese rules of the optional date analyzer | 3–4 |
| Windows | 2–4 |
| `llamacpp` | 1–2, or skip |
| EmbeddingGemma 2 inside the server; HEIC and AVIF pictures | not estimated |

That is about 22–37 ad without the last row, and none of it is on by default in Hindsight except EmbeddingGemma 2, the
embedder of knowledge banks. The table in section 1 is kept up to date; the rest of this page is the estimate as it was written.

---

An estimate, written 2026-12-21 against the port at v0.3.1 and Hindsight 1.3.3. No code was changed for it. Work is
measured in agent-days (ad), the unit of the other plans here.

**Short answer.** Closing everything that can sensibly be closed is about 130–200 ad: roughly half of the original
port, 9–14 days at the pace of this project. Most users do not need it. The largest obstacle to a real drop-in
replacement is that the port refuses upstream's defaults: the `local` embeddings and reranker, and the image with a
database and a UI inside. Fixing that, the native Ollama API, the cheap rows and the catch-up to 1.4.0 (released
2026-12-21) is about 13–22 ad, 2–3 days. The next 50–75 ad buy what upstream switches on by default or documents
prominently: export/import/clone, file upload, the main cloud providers, metrics and tracing.
Knowledge banks, the decision model and the subscription logins should wait for a user who asks. Oracle, Python
extensions, LiteLLM's SDK and byte-equal error texts should be skipped for good. Of the 338 rows in
[`deviations.md`](../deviations.md), 128 stay by nature, 19 are cheap, 41 need a feature below and 150 have no effect
on users.

## How the effort was calibrated

| Work | Estimate | What happened (git dates) |
|---|---|---|
| Original port | ≈310 ad, 17–21 weeks | 2026-11-27 to 12-17: 3 weeks, ≈15 ad per elapsed day |
| Catch-up 1.3.0 → 1.3.3 | ≈45 ad, 3 weeks | 64 hours, ≈17 ad per elapsed day |
| – six code lanes | 34–35 ad | ≈17 hours |
| – gates, fixes, release | 3.5 ad | ≈43 hours, 15 problems found |
| Sessions (3,450 Python lines) | 9–10 ad | ≈6.4 hours, inside the lanes above |
| Anthropic and Gemini providers | 1.5 ad each | both within about 3 hours |

- Sizing rule from the plan: about 375 Python lines per ad, corrected by hand for new dependencies and fragile tests.
- Elapsed days ≈ ad / 15 with 4–6 sessions in parallel, plus about a day of gates and release for each release.
- **Writing code was over-estimated, gates and fixing were under-estimated.** Many small releases therefore cost more
  than the table suggests.
- An ad is a planning unit. The repository does not record agent hours or tokens, so it says nothing about cost.

## 1. What is left, by feature

"Size" is upstream 1.3.3: Python lines / test files / tests. Confidence is in the effort: high means similar work was
done here before, low means a dependency or a quality question is open.

| Feature | Size | What is missing in the port | Effort, ad | Confidence |
|---|---|---|---|---|
| **`local` embeddings and reranker** | ≈2,200 / 10 / 117 | the upstream default; done on 2026-12-21 for the two default models ([report](../reports/local-models.md)) | 4–7 for the two default models | medium |
| **Web UI and all-in-one image** | ≈60,900 lines of TypeScript | no UI, no database in the image | 2–4 to *run* upstream's UI beside the port | medium |
| Ollama native API | ≈300 / 4 / 14 | done, with images since 0.7.0 | – | – |
| Other embeddings and rerankers | ≈100–265 each | done, checked against recorded requests, not the live services (DV-23, P5-DV-19). Left: embeddings `onnx`, `litellm-sdk`; rerankers `typesafe` (with the decision model), `flashrank`, `onnx`, `jina-mlx`, `litellm-sdk` | – | – |
| Export, import, clone | ≈6,500 / 9 / 115 | done in 0.7.0 (DV-63) | – | – |
| Attachments and images to the model | ≈2,300 / 30 / 262 (with conversion) | done in 0.7.0 | – | – |
| File upload and conversion | ≈1,900 (tests above) | done in 0.7.0 (DV-64) | – | – |
| S3, GCS, Azure file storage | in the two rows above | done: Postgres, S3 since 0.9.0 (DV-FS1), Google Cloud Storage and Azure since 0.10.0 (DV-FS3). Not tried on the live services | 0 | medium |
| LLM failover chains | 402 / 4 / 99 | done on 2026-12-22 for the providers the port has, with the Batch API since 0.9.0 (DV-58) | – | – |
| Missing LLM providers | see below | 3 names and `module:Class`; the subscription ones done in 0.9.0, checked against recorded requests; Claude and Codex also with real accounts (DV-80, DV-OA1) | 1–2, or skip | mixed |
| Metrics | 1,424 / 7 / 75 | done in 0.5.0; what is left out describes Python or features not ported (DV-MT1) | – | – |
| OpenTelemetry tracing | 737 / 7 / 61 | done in 0.9.0 (DV-51) | – | – |
| JSON logs | ≈40 | done in 0.5.0 (DV-MT3) | – | – |
| Admin commands | ≈2,550 / 8 / 89 | `run-db-migration`, `repair-bank`, `rename-bank`, `reembed` done in 0.5.0 (`docs/reports/admin-commands.md`); `repair-knowledge-bank` in 0.8.0, the logins in 0.9.0 (DV-OA2) | — | — |
| Knowledge banks: text, Office, PDF, images | 8,446 + ≈360 shared / 10 / 258 (whole feature) | done in 0.8.0 (DV-66 to DV-69). Left: the `local` embedder (EmbeddingGemma 2) | – | – |
| – audio and video | (same) | done in 0.10.0 with the `ffmpeg` of the server (DV-KM1) | – | – |
| Decision model | ≈1,690 / 9 / 202 | off by default (`none`) | 6–9 | medium |
| Batch API | ≈820 / 8 / 82 | done in 0.9.0 (DV-BA1), checked against a fake provider | – | – |
| Other Postgres extensions | ≈1,160 / 6 / 123 | vchord, pgvectorscale, ScaNN; pg_search, pg_textsearch, pgroonga | 6–10 | medium |
| Lazy vector indexes | part of the row above | `vector_index_maintenance`; off by default | 1.5–2.5 | medium |
| Read replica | ≈25 | recall reads from a second pool | 0.5–1 | high |
| Password rotation | small | upstream's hook is a Python function; Go needs a command or built-in IAM login | 1–2 | medium |
| Entra sign-in | 59 / – / 3 | Azure OpenAI without a key | 0.5–1 | medium |
| Windows | – | the build fails in two packages at first try (`pg0`, `worker`: signals, `getrusage`) | 2–4 | low |
| Chinese date rules | 1,845 | only for the optional `dateparser` analyzer; the default one reads Chinese already | 3–4 | medium |
| Schemas older than 1.3.0 | 121 migrations | refused; running Hindsight 1.3.x once is the way round | 4–8 | medium |
| Oracle | 4,385 / 13 / 127 | everything | 25–40 | low |
| Custom extensions, validators | 3,923 / 21 / 285 | Python classes cannot be loaded by Go; `bank-llm-routing` (DV-81), `static-keys-tenant` (DV-82) and `supabase-tenant` (DV-83) are built in since 0.11.0; the tag scopes of a validator are a setting of the port since 0.12.0 (DV-84) | 10+ for a new mechanism | low |

**The missing task type** is `vector_index_maintenance` (lazy indexes). At v0.3.1, of the 150 upstream routes 115 are served, 24 are deferred, 6 are answered
as switched off and 5 are gone upstream too.

### LLM providers, one by one

| Provider | Python lines | Effort, ad | Note |
|---|---|---|---|
| `openai-responses`, `fireworks`, `vertexai`, `bedrock` | – | done | checked against recorded requests, not the live services (DV-59 to DV-61) |
| `openai-codex` | 1,543 | done | subscription |
| `claude-code` | 623 | done | subscription; needs the CLI beside the server |
| `chatgpt` | 1,413 | done | subscription |
| `xai-oauth` | 1,946 | done | subscription |
| `github-copilot` | 711 | done | subscription; a Go SDK exists |
| `cursor` | 478 | done | subscription |
| `nous` | 592 | done | subscription |
| `antigravity` | 199 | done | subscription |
| `llamacpp` | 473 | 1–2, or skip | starts a llama.cpp server; users can start one and use `openai` with its URL |
| `litellm` | 603 | skip | a Python library; its proxy works today through `openai` with a URL |
| `litellmrouter`, `module:Class` | 194 | skip | Python configuration and classes |
| Anthropic workload identity (a sign-in, not a provider) | small | 0.5–1 | |

The eight subscription providers can only be checked with real accounts, and they follow private interfaces
that change without notice.

### Dependencies, checks and risks

"Static" is the present promise: one binary built without CGO.

| Feature | New in Go; still static? | How to verify against Python | Paid calls | Main risk |
|---|---|---|---|---|
| `local` models | inference code; see the experiment below | same texts through Python: vector distance, order after reranking; 2 excluded system tests | no | speed on small amd64 servers; ~0.5–0.9 GB RAM |
| UI, image | none | drive the UI against both servers | no | the UI calls routes the port lacks |
| Embeddings, rerankers, plain-HTTP providers | none | recorded requests, as for today's providers | a few cents each to record | small |
| Bedrock, Vertex (done, but for the live check) | AWS signing, Google login; static | LiteLLM's and google-genai's requests to a fake server; then one live check | cents | Bedrock's table of models ages with LiteLLM's |
| Export, import, clone | none | archives exchanged in both directions, database dumps, ≈18 excluded system tests | no | archive must match upstream's version by version |
| Attachments, file storage | storage SDKs or plain HTTP; static | dumps, HTTP comparison, ≈17 excluded system tests | cents, for images | touches the retain path |
| File conversion | PDF, DOCX, PPTX, XLSX readers; static | compare extracted text by similarity | no | markitdown has no Go equal: the text, and so the facts, will differ |
| Tracing | OpenTelemetry for Go; static | compare spans of one workload | no | low |
| Knowledge banks | PDF: pdfium has a WebAssembly mode without CGO. Audio and video: the `ffmpeg` program of the server | ≈25 excluded system tests, dumps, MCP comparison | cents, if a hosted embedder is used | upstream still changes this area most |
| Decision model, Batch API | extra tokenizers for the first | fakes; ≈23 excluded system tests for the decision model | one small live batch | low use |
| Postgres extensions | none | schema dumps per extension image | no | every upstream migration must then be tested on each |
| Oracle | a pure-Go driver exists; static | a second database in every gate | no | doubles the SQL surface |
| Windows | none; `pg0` needs its own build | a Windows CI machine | no | no Windows machine in CI |

### Experiment: the two default models in pure Go

Tried outside the repository with hugot and GoMLX, `CGO_ENABLED=0`, on a busy Apple arm64 machine limited to 2 threads:

| Model | Result |
|---|---|
| `bge-small-en-v1.5` | 26 ms for a query, 130–160 ms for 8 texts of 330 characters |
| `hs-rerank-1` | 350–410 ms for 32 pairs; by extrapolation 3.5–4 s for 300 candidates |

It is feasible, with four open points. The speed needs Go's experimental SIMD (about 5 times slower without) and Go 1.27
(the port is on 1.26). The linux/amd64 build came out **dynamically linked**; a CUDA package that is not needed
pulls that in, and it has to be cut out. The reranker needed a one-line patch. Scores looked right but were
not compared with Python. The fallback is to ship TEI in the all-in-one image (1–2 ad), which gives up the small image.

## 2. The 338 rows

| Group | Rows | What is in it |
|---|---|---|
| Must stay by nature | **128** | 61 language and library (error texts, SDK headers, SSE framing), 31 upstream bugs and races kept on purpose or fixed, 28 order, float and time, 8 deliberate and safer |
| Cheap to close | **19** | listed below; 3 are already being fixed |
| Only with a feature above | **41** | listed below |
| No effect for users | **150** | 111 about the test harness and its ledger, 20 closed, 12 same result as upstream, 7 optional operations tools |
| **Total** | **338** | |

The split is a judgement, made once by one reader. A few rows could sit in a neighbouring group; the totals would move
by a handful.

**Cheap rows** (≈7–12 ad in total; the first five lines are the useful part, ≈2–3 ad):

| Row | What | Effort, ad |
|---|---|---|
| DV-50 | warn about settings the port ignores | done |
| DV-18 | read `.env` | done |
| DV-56, P2-DV-23, P2-DV-33 | variables the OpenAI and Anthropic SDKs read (`OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL`, …) | done; the embeddings client still sends no organization, project or custom headers |
| P5-DV-21 | one recall limit for HTTP, reflect and MCP | done |
| DV-33, DV-57 | proxy headers, `--daemon`, `hindsight-local-mcp` | done |
| P5-DV-8, DV-48, P3-D18, DV4-38 | log lines | 1–1.5 |
| DV-22 | three more tokenizer vocabularies | 0.5–1 |
| P2-DV-4 | entity lookup `full` | 1–2 |
| P2-DV-2 | merge embedding requests of concurrent callers | 1–2 |
| P2-DV-34 | Gemini context caching (saves users money) | 1.5–2.5 |
| DV-53, DV-54, DV-55 | the settings under "Known problems" of v0.3.1 | fixed separately, not counted |

**Rows that need a feature:** attachments P5-DV-6, P5-DV-23, DV-41, DV-44, P2-DV-6,
P2-DV-27, P3-D14, P3-D17, DV4-7; lazy indexes DV-52; export and import FC5-4; providers DV-49, P5-DV-22; Ollama P2-DV-11, DV-L5C; embeddings and rerankers DV-23, P3-D8, P5-DV-19;
decision model P5-DV-13, DV-L4M2, P3-D16; Batch API P2-DV-5; tracing DV-51, DV-L5A; metrics DV-11,
DV4-11; Postgres and other extensions DV-09, P5-DV-15, DV-S1, DV-S3, DV-B1, P2-DV-30; admin commands DV6-16; old
schemas DV-01; Chinese dates P3-D2.

## 3. How fast upstream moves

**1.4.0 came out on 2026-12-21**, three days after 1.3.3. `main` is 22 commits after `v1.3.3`: 20 in 1.4.0 and 2 of
documentation. There were 12 releases since 2026-10-08.

| Range | Commits touching the server | Server diff | New migrations |
|---|---|---|---|
| 1.3.0 → 1.3.1 | 68 | +3,463/−1,010 | 3 |
| 1.3.1 → 1.3.2 | 50 | +3,286/−1,527 | 0 |
| 1.3.2 → 1.3.3 | 61 | +10,576/−1,437 | 5 |
| 1.3.3 → 1.4.0 | 9 | +960/−132 | 0, one existing edited |

What 1.4.0 means for the port:

| Commit | Change | Ported area? |
|---|---|---|
| `be7e592cf` | a scan append reads only the new turns; new prompt | yes, retain; needs new recordings |
| `54f9f7301` | session thoughts see the work; at most 2 model calls per check | yes, sessions and reflect |
| `58bdaee9d` | `GET …/sessions/activity` | yes, one new route |
| `faa686ead` | session retention per bank, validator hooks | the setting yes, the hooks no |
| `e5856fcd0` | session retention sweep | mostly no |
| `bfcf9b8e7` | edits the existing migration `987888d4c7fa` | schema: it now creates two knowledge-bank tables that databases from upstream's `main` between releases lack. Every release from 1.3.0 has them, so databases already on it do not differ; port the two `CREATE TABLE IF NOT EXISTS` |
| `992dc410a`, `1dbace078` | knowledge banks on Windows, sessions on Oracle | no |
| `cdeaebc53` | release | version only |

**Done on 2026-12-21** ([log](../catchup-log.md)); a check makes at most 3 model calls in the released code, not 2.
The estimate was 3–5 ad, about a day with gates. The steady cost is about 2 ad per day (45 ad for 24 days of
upstream work), some 12% of the pace above. It grows with parity: in the last range 60 of 199 commits were
not ported, mostly because their feature is not here, so full parity would raise the running cost by up to 40%.

## 4. Recommendation

Written before the order was decided. The current one is in the [roadmap](../../ROADMAP.md).

There are no usage numbers. "Typical" below is an **assumption**, drawn from upstream's defaults, its install guide
(one `docker run` with only an OpenAI key; Compose with an external database; Helm), its Compose examples and a search
of its integrations. None of them calls file upload, transfer or attachments; the coding-agent ones use
sessions, pages and recall, which are ported.

| Tier | What | Effort, ad | Why |
|---|---|---|---|
| **0. Now** | 1.4.0; the useful cheap rows | 5–8 | the port is a release behind; ignored settings are the worst surprise for a new user |
| **1. Drop-in for the default install** | `local` models; upstream's UI in Compose and an all-in-one image; Ollama native | 8–14 | today the documented first command cannot be repeated with the port |
| **2. On by default or widely documented** | export/import/clone; attachments and file conversion; tracing; admin commands | 50–76 | one feature at a time, each a release; start with export/import (backup, moving banks) |
| **3. When someone asks** | the decision model; Batch API; subscription logins; `llamacpp`; Postgres extensions and lazy indexes; S3 storage; read replica, password rotation, Entra, workload identity; Windows; Chinese dates; the remaining cheap rows | 65–105 | large or narrow, and checking them needs accounts or machines we do not have |
| **Skip for good** | see below | 45–65 or more saved | |

**Stop after tier 1 and look at what users report.** Tiers 0 and 1 are about a tenth of the full work and remove the
reasons a default install cannot switch.

Skip for good:

- **Oracle:** a second database in every query and gate, for a niche of self-hosters.
- **Python extensions, validators, `module:Class`, connect hooks:** Go cannot load them. If there is demand, design HTTP
  hooks instead of copying the interface.
- **LiteLLM's SDK and router:** its proxy already works through `openai` with a URL.
- **Migrating schemas older than 1.3.0:** starting Hindsight 1.3.x once does it.
- **Rewriting the UI:** upstream's runs as a separate container and takes the API address as a setting.
- **The 128 rows that stay by nature.** Upstream bugs among them are better fixed upstream.

## What was not checked

- Upstream's UI against the port. Its settings allow it, and most routes it calls exist; nobody has clicked through it.
- Speed of the Go models on amd64 or a real 2-CPU server, and their scores against Python's.
- The WebAssembly mode of pdfium, the AWS and Google logins and the Copilot SDK: read about, not tried.
- What the Windows build needs beyond its first compile errors.
- Real usage, and the token cost of any of this.
