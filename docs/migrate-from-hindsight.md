# Migrate from Hindsight

This guide moves a running Hindsight API server (Python, `hindsight-api` or `hindsight-api-slim`) to this port.
The port serves the same HTTP API and MCP tools on the same Postgres schema, so your clients, SDKs and MCP configs
keep working; only the server process changes. It is an unofficial Go port (fork) of Hindsight, not affiliated
with Hindsight AI.

The steps:
1. [Check](#1-check-before-you-start) your version, your models and the features you use.
2. [Test side by side](#2-test-side-by-side-on-a-copy) on a copy of your database.
3. [Switch](#3-switch), and know [the way back](#4-roll-back).

## 1. Check before you start

One command checks most of this section. It reads your settings and your database, changes nothing, and works while
Hindsight runs. Start it with the environment of your server, in the directory you start the server from:

```sh
hindsight-api check-switch
```

For a service, use `--env-file` and `--working-dir` [as with `check-config`](#configuration). With Docker:

```sh
docker run --rm --network host --env-file hindsight.env ghcr.io/nkopylov/hindsight-go-port check-switch
```

Each line starts with one of these words:

| Word | Meaning |
|---|---|
| `STOP` | the port would refuse to start, or tasks would fail. Solve it first |
| `LOSE` | something you use is missing here: a setting, the embedder of your knowledge banks, or files outside Postgres |
| `note` | worth knowing: a migration, or session turns that will be deleted |
| `ok` | checked, nothing to do |

It exits with 0 when you can switch and 1 when something says `STOP` or the database could not be read. It cannot see
which routes and MCP tools your clients call, and it does not test your models or keys. The rest of this section
explains what it looks at.

### Version and schema

Find the schema revision of your database:

```sh
psql "$HINDSIGHT_API_DATABASE_URL" -c 'SELECT version_num FROM alembic_version'
```

| Revision | Hindsight version | What this port does on start |
|---|---|---|
| `987888d4c7fa` | 1.3.3 to 1.4.1 | uses it as it is |
| `d4f8b2e6a1c9` | 1.3.1, 1.3.2 | migrates it to the schema of 1.3.3 to 1.4.1 |
| `kbtok1a2b3c4` | 1.3.0 | migrates it to the schema of 1.3.3 to 1.4.1 (8 upstream migrations in one transaction) |
| older | before 1.3.0 | refuses to start: run Hindsight 1.3.0 or later once on it first |
| any other | after 1.4.1 | refuses to start ("which this server does not know"): wait for a port release that follows that version |

**The migration is one-way.** Hindsight below 1.3.3 only warns about a schema it does not know and runs on it
anyway, so do not point an older Hindsight at a migrated database. Port releases before v0.3.0 refuse it.

**Coming from 1.4.0, check the retention of session turns.** Hindsight 1.4.0 never deletes them, because of a bug
([#7781](https://github.com/hindsightai/hindsight/issues/7781), fixed in 1.4.1). The port deletes turns older than `HINDSIGHT_API_SESSION_RETENTION_DAYS` (7 by default) soon
after it starts, as 1.3.3 did. Set it to `0` first to keep them.

The port reads one schema, `public` unless `HINDSIGHT_API_DATABASE_SCHEMA` says otherwise. With Hindsight's
`static-keys-tenant` or `supabase-tenant` extension it reads one per user, as Hindsight does
([how](getting-started.md#a-key-per-user)). Another tenant extension needs [a plugin](plugins.md).

### Embeddings model

Your stored memories carry vectors made by your embeddings model. Recall compares the vector of each query with
them, so the port must use **the same model**:
- A model with another dimension is refused at startup while memories exist.
- A different model with the same dimension starts, but recall quality drops without any error, because the two
  models place texts differently.

Check what you run (`HINDSIGHT_API_EMBEDDINGS_PROVIDER` and the model variable of that provider), and the
dimension the database has:

```sh
psql "$HINDSIGHT_API_DATABASE_URL" -c "SELECT format_type(atttypid, atttypmod) FROM pg_attribute
  WHERE attrelid = 'memory_units'::regclass AND attname = 'embedding'"
```

| Hindsight setting | This port |
|---|---|
| unset or `local` (the default: `BAAI/bge-small-en-v1.5`, 384 dimensions) | the same; nothing to set. This repo's compose file sets `openai` instead and has no volume for models: use its `local` profile (`tei` with the same model) there |
| `local` with another `HINDSIGHT_API_EMBEDDINGS_LOCAL_MODEL` | the same for BERT models that use the first token, such as `BAAI/bge-base-en-v1.5`. Other models are refused at startup: use `tei` with [Text Embeddings Inference](https://github.com/huggingface/text-embeddings-inference) serving that model |
| `openai`, `openrouter`, `tei`, `cohere`, `google`, `zeroentropy`, `nvidia`, `litellm`, `requesty`, `hindsight` | the same, with the same model and settings. Those after `tei` were compared with recorded requests and not tried on the live services; see [Hosted embeddings and rerankers](getting-started.md#hosted-embeddings-and-rerankers) |
| settings of their own for queries or stored texts (`HINDSIGHT_API_QUERY_EMBEDDINGS_*`, `HINDSIGHT_API_PASSAGE_EMBEDDINGS_*`) | the same. So are those of knowledge banks (`HINDSIGHT_API_KB_TEXT_EMBEDDINGS_*`) |
| `openai-codex` | the same, with the login of the Codex CLI. Compared with recorded requests, not tried live |
| `onnx`, `litellm-sdk` | not supported; stay on Hindsight |

The port computes the default model's vectors itself. They differ from Hindsight's by at most 4e-7, and a database
moves in both directions: in a test with 306 memories and 67 recalls, both servers gave the same results on one
database, in the same order but for two pairs with nearly equal scores ([report](reports/local-models.md)). The models
come from the same Hugging Face cache, so keep `HF_HOME` and the volume it is on, and nothing is downloaded again.

TEI's vectors for the default model are very close to Hindsight's too: on 7 test texts the largest difference was
1.7e-7, and in one test the port with TEI recalled from a database filled by Hindsight 1.3.0 in the same order for
6 of 6 queries ([report](reports/tei-providers.md)).

### Reranker and LLM

- **Reranker.** The default, `local` (`hindsight-ai/hs-rerank-1`), works, on the CPU. Another local reranker is refused
  at startup unless it is built the same way; use `tei` for it. `rrf` (no model; a different ranking), `cohere`,
  `siliconflow`, `openrouter`, `zeroentropy`, `nvidia`, `google`, `alibaba`, `hindsight` and `litellm` work as in
  Hindsight. `typesafe` works too, but is deprecated in favour of a decision model. `flashrank`, `onnx`, `jina-mlx` and `litellm-sdk` are accepted only with
  `HINDSIGHT_API_ENABLE_RERANKING=false`.
- **Decision model.** All providers (`hindsight`, `typesafe`, `cloudflare`, `openai`, `gemini`) and all operations work, with
  the same settings, bank settings and rows in the call log. A server that had one configured starts using it here, too.
- **LLM provider.** These work: `openai`, `anthropic`, `gemini`, `openrouter`, `groq`, `ollama`, `ollama-cloud`,
  `lmstudio`, `deepseek`, `minimax`, `volcano`, `requesty`, `zai`, `opencode-go`, `atlas`, `meta`,
  `openai-responses`, `fireworks`, `vertexai`, `bedrock`, the subscription providers below, and `none` (no LLM) and
  `mock`. Write them in lower case.
  These are refused at startup: `litellm`, `litellmrouter`, `llamacpp` (a model in the process) and a provider class of your own (`package.module:ClassName`). For a llama.cpp server, or another
  server with an OpenAI-compatible chat API, use `openai` with its URL.
- **Subscription providers.** `openai-codex`, `chatgpt`, `xai-oauth` and `nous` use the logins you have: both programs
  read and write the same files and respect each other's lock. `claude-code`, `cursor`, `antigravity` and
  `github-copilot` start the vendor's program. Hindsight's Python package brings `claude` along; here you install it on
  the server's `PATH`, and the Docker images contain none of these programs. Claude Code and Codex
  were tried with a real account, the others only against recorded requests. [Set-up and risks](getting-started.md#subscriptions).
- **`openai-responses`, `fireworks`, `vertexai` and `bedrock`** take the settings they take in Hindsight. They were
  checked against recorded requests: the port sends what Hindsight sends and reads the same replies the same way.
  They were not tried against the live services. Try yours before you switch.
- **Vertex AI** signs in with the key file or Google's application default credentials. A login that needs a client
  certificate (mTLS) does not work.
- **Bedrock** needs no LiteLLM here, but sends the requests LiteLLM would send to the Converse API. The differences:
  - every model goes through Converse. Hindsight sends some others through different Bedrock APIs, among them GPT-5.6
    and later, Grok and a few old Claude names, so those may behave differently or not work;
  - model names with another route in front (`invoke/`, `mantle/`, `agent/`, ...) are refused at startup;
  - what a model accepts (temperature, reasoning, a native schema, the longest answer) comes from a table made from
    LiteLLM 1.114.2. A newer model gets the behaviour of an unknown one until the port is updated;
  - `HINDSIGHT_API_LLM_EXTRA_BODY` cannot set `aws_...` keys, `thinking`, `reasoning_effort`, `output_config`, `tools`,
    `tool_choice` or `response_format`. Use the `AWS_...` variables and `HINDSIGHT_API_LLM_REASONING_EFFORT`;
  - LiteLLM's own settings (`LITELLM_...`) have no effect.
- **Ollama** works as in Hindsight: calls that need a JSON answer, and every call once `HINDSIGHT_API_LLM_OLLAMA_NUM_CTX`
  is set, go to its own API (`/api/chat`); images are not sent. Versions of the port before 0.4 used Ollama's
  OpenAI-compatible API for everything and ignored the context size. If you upgrade from one, expect the model to
  answer without thinking first; `HINDSIGHT_API_LLM_EXTRA_BODY={"think": true}` turns it back on.
- **A separate LLM for one operation** (`HINDSIGHT_API_RETAIN_LLM_PROVIDER`, `..._REFLECT_...`,
  `..._MENTAL_MODEL_REFRESH_...`, `..._CONSOLIDATION_...`) takes the same names. A provider that does not work here
  stops the startup before the database is touched, and the message names the variable.
- **Several LLMs for one operation** (failover, round-robin, choice by metadata) work as in Hindsight, with the
  providers that work here ([how to](getting-started.md#several-chat-models)).

### Features

These are not ported: Postgres extensions other than pgvector (`VECTOR_EXTENSION`,
`TEXT_SEARCH_EXTENSION` other than the defaults); Oracle.
Every HTTP route of Hindsight is there. The full list of differences is in [`deviations.md`](deviations.md).

**Extensions.** Built in, under the same settings, are the
API-key tenant `ApiKeyTenantExtension`, [`StaticKeysTenantExtension`](getting-started.md#a-key-per-user),
[`SupabaseTenantExtension`](getting-started.md#sign-in-with-supabase),
`MemoryDefenseRegexExtension` and [`BankLLMRoutingExtension`](getting-started.md#a-model-or-key-per-bank). A Python `OperationValidatorExtension` that only
limits keys to tags can become [a setting of the port](getting-started.md#rights-by-tags). Any other class of your own has to be
ported to Go and [compiled in](plugins.md); a skill for coding agents helps with that. Until then its setting stops the start.

Some of these are refused at startup, and [others are ignored with a warning](#settings-that-are-ignored).

`hindsight-admin` has `backup`, `restore`, `run-db-migration`, `repair-bank`, `repair-knowledge-bank`, `rename-bank`, `reembed`,
`export-bank`, `import-bank`, `worker-status`, `decommission-worker` and `decommission-workers`, with the arguments, output and exit codes of
Hindsight's. The differences are in
[`reports/admin-commands.md`](reports/admin-commands.md).

`/metrics` and JSON logs keep the original's names and fields: see [Metrics and logs](#metrics-and-logs).

The worker runs all of Hindsight's task types but one, `vector_index_maintenance` (vector indexes built on demand). A queued
task of this type fails with `task type ... is not ported yet`. `check-switch` names the ones waiting in your queue, and so does this
query; it should return no row before you switch:

```sql
SELECT operation_type, status, count(*) FROM async_operations
WHERE status IN ('pending', 'processing')
  AND operation_type = 'vector_index_maintenance'
GROUP BY 1, 2;
```

The web UI is Hindsight's own: it is in the port's all-in-one image, and a profile in its Compose file
([Web UI](getting-started.md#web-ui)).

#### Knowledge banks

They work with the embedder you already use, unless it is `local`, which is Hindsight's default: that model
(EmbeddingGemma 2) runs only in Python. `check-switch` says so if you have such banks. The server starts anyway, your
documents stay readable, and creating, filling or searching a knowledge bank answers 503. Choose
[another embedder](getting-started.md#knowledge-banks), delete the banks and ingest the documents again, or stay on
Hindsight.

With the same embedder, both servers can fill and search the same bank: the same files gave the same passages, and the
same searches the same order and scores. What differs:
- audio and video work from v0.10.0 on and need the programs `ffmpeg` and `ffprobe` on the server, which the images do not contain
  ([how to add them](getting-started.md#audio-and-video)); `check-switch` says so if you have such files. The pieces have
  the same start and end times;
- HEIC, AVIF, JPEG 2000, ICO and TIFF pictures with JPEG compression or CMYK are refused;
- the picture of a PDF page can differ slightly where the PDF does not contain its fonts;
- ingestion strategies and stores of your own (`KB_INGEST_STRATEGIES`, `KB_STORE_EXTENSION`) are Python classes and are
  refused at startup.

#### Uploaded files

`markitdown`, the converter Hindsight uses by default, is a Python library. The port has its own code for the same file
types. `iris` and `llama_parse` work as in Hindsight; they were tried on a stand-in, not on the live services.

| Files | Compared with markitdown |
|---|---|
| text, Markdown, CSV, JSON, XML, HTML, notebooks, EPUB, ZIP, mail (`.eml`) | the same |
| Word (`.docx`), PowerPoint (`.pptx`), Excel (`.xlsx`, `.xls`) | the same, but for whole numbers of 20 digits and more in Excel |
| PDF | the same words; spaces, line breaks, bullets and ligatures can differ |
| pictures | read by the model, if `FILE_PARSER_MARKITDOWN_OCR_ENABLED` is on |
| `.doc`, `.ppt`, `.msg`, audio | refused by both |

A damaged PDF is refused here; Hindsight may store its source as text. The first PDF after a start takes about 1.5
seconds longer and the server needs about 300 MB for a while: plan for that in a small container.

### Configuration

The port reads the same `HINDSIGHT_API_*` variables, from the same places: the environment, and a `.env` file in the
working directory or the nearest directory above it. As in Hindsight, **the `.env` wins over the environment**. The
log says at startup which file was read and which variables it sets.

Versions of the port before 0.4 did not read `.env`. **If you upgrade from one, look for a forgotten `.env`** in the
directory the server starts in and in every directory above it: it takes effect now. `PYTHON_DOTENV_DISABLED=1`
switches this off.

Check a configuration without starting anything, in the directory you start the server from:

```sh
hindsight-api check-config
```

For a service, name its environment files and its working directory instead:
`check-config --env-file /etc/hindsight.env --working-dir /srv/hindsight`. These files are read as systemd reads
`EnvironmentFile=`: `KEY=VALUE` lines, and a line that starts with `export` is skipped.

`check-config` prints the settings it refuses, or `ok` after a warning for each setting that has no effect.

These are refused, by `check-config` and at startup before the database is touched. Remove them:
- `HINDSIGHT_API_DATABASE_BACKEND=oracle`: the port runs on Postgres only;
- `HINDSIGHT_API_RETAIN_ENTITY_LOOKUP` other than `trigram`, the default;
- `HINDSIGHT_API_TOKENIZER_ENCODING` other than `o200k_base`, the default, and `cl100k_base`;
- `HINDSIGHT_API_RETAIN_MAX_CONCURRENT` below 1;
- `HINDSIGHT_API_KB_INGEST_STRATEGIES` and `HINDSIGHT_API_KB_STORE_EXTENSION`: they name Python classes.

#### Metrics and logs

`/metrics` of the server and of the worker has the series of Hindsight with the same names, labels and
histogram buckets. Every metric in Hindsight's three Grafana dashboards is there. The settings
`METRICS_INCLUDE_BANK_ID`, `METRICS_INCLUDE_TENANT`, `METRICS_BACKLOG_ENABLED`, `METRICS_WORKER_LABEL`,
`RECALL_DIAGNOSTIC_PHASES` and `RECALL_PHASE_SAMPLE_EVERY` work as in Hindsight.

These are missing:
- `hindsight_event_loop_...`, `python_gc_...`, `python_info`: they describe the Python runtime;
- `hindsight_recall_phase_duration_seconds` for the phases `mw_and_routing`, `backend_acquisition` and
  `hydrate_results`: the port has no such steps. `http_to_handler` still covers everything before the handler;
- in `target_info`, the labels that describe the Python OpenTelemetry SDK.

A few values mean something else in another runtime: `hindsight_process_threads` counts the operating system's
threads, and memory and CPU are those of a smaller process, so check alert thresholds on them.

If you upgrade from a version of the port before 0.5: the gauge of requests in progress was named
`hindsight_http_requests_in_progress`. It is `hindsight_http_requests_in_progress_requests` now, as in Hindsight.

With `LOG_FORMAT=json` every log line is a JSON object on stdout with `severity`, `message`, `timestamp`, `logger`
and, inside a request, `tenant`; `LOG_JSON_FIELDS` picks some of them. Three differences:
- the texts of the messages are the port's own;
- `logger` names the port's part of the code, for example `hindsight_api.worker` instead of
  `hindsight_api.worker.poller`;
- there is no `exception` field: the error is in the message.

As in Hindsight, the worker's few start and stop messages stay plain text on stdout, and so does the reason of a
failed start on stderr. Without the setting, logs are text (`time=... level=... msg=...`) on stderr.

#### Tracing, files in a bucket and the Batch API

- **Tracing.** The `OTEL_...` settings work, over OTLP/HTTP as in Hindsight, with the same spans and attributes. What
  differs is what names the software (`telemetry.sdk.*`, the user agent) and the stack trace of an error. `OTEL_PROPAGATORS`
  and span limits have no effect.
- **S3, Google Cloud Storage and Azure** (the last two from v0.10.0 on)**.** A bucket or container is used as it is. As in Hindsight, changing `FILE_STORAGE_TYPE` does not move the files already
  stored: they answer 404 afterwards. `check-switch` tries the bucket. Proxy and timeout variables of Hindsight's
  storage library have no effect. For Azure, `AZURE_USE_AZURE_CLI` and `AZURE_USE_FABRIC_ENDPOINT` are refused at startup.
- **Batch API.** Let running batch retains finish before you switch. The port does not take over a batch that Hindsight
  has submitted: it submits those texts again, and you pay for them twice.

#### Sign-in without a key, database passwords and a read replica

- **`DATABASE_CONNECT_HOOK`** names a Python function, so the server refuses it at startup. Set
  `HINDSIGHT_GO_DATABASE_PASSWORD_COMMAND` instead, a command that prints the password
  ([how](getting-started.md#a-password-that-changes)). It is also used for migrations and by `hindsight-admin`, where
  Hindsight's hook is not. It changes the password or the whole URL, not other options of the connection.
- **`READ_DATABASE_URL`** works as in Hindsight, and so do `READ_DB_POOL_MIN_SIZE` and `READ_DB_POOL_MAX_SIZE`.
- **`azure-entra`** as an API key works in the same places as in Hindsight. The identity can be a service principal,
  a workload identity, a managed identity of a virtual machine, AKS, App Service or Container Apps, or the login of the
  Azure CLI. Not supported: the logins of PowerShell, the Azure Developer CLI and Visual Studio Code, a user name with a
  password, Azure Arc, Service Fabric, Azure ML and Cloud Shell, and certificates that are not PEM or have a password.
- **`ANTHROPIC_FEDERATION_RULE_ID`** works. Profiles of Anthropic's library do not: `ANTHROPIC_PROFILE` and
  `ANTHROPIC_CONFIG_DIR` together with it stop the startup, and `~/.config/anthropic` is not read.
- **`LLM_PROMPT_CACHE_ENABLED`** (on by default) caches the system prompts of Gemini and Vertex AI as in Hindsight. A call
  waits at most 2 seconds for the cache, then goes without it.

#### Settings that are ignored

The port starts with these settings and does nothing with them. `check-config` and the server's log name the ones you
have set, except those with their default value or switched off. All start with `HINDSIGHT_API_`:

| Setting | What you lose |
|---|---|
| `LLM_1_LITELLMROUTER_CONFIG`, and the same for other numbers and operations | nothing by itself: it belongs to a provider that does not work here. A chain with such a provider is refused at startup |
| `LOOP_LAG_...`, `LOOP_WATCHDOG_...`, `PROFILE`, `LLM_HTTP_LOG_LEVEL`, `LLM_DEBUG_DUMP_4XX`, `DB_ACQUIRE_WARN_THRESHOLD_MS` | no such diagnostics |
| `KB_EMBEDDINGS_DEVICE`, `KB_WORKER_MEMORY_MB` | nothing: they belong to Hindsight's local embedder and its worker processes |
| `GRAPH_RETRIEVER` | there is one graph search, `link_expansion`, Hindsight's default |
| `FILE_STORAGE_EXTENSION` | files are kept where `FILE_STORAGE_TYPE` says |
| `EMBEDDINGS_LOCAL_FORCE_CPU`, `..._TRUST_REMOTE_CODE`, `RERANKER_LOCAL_FP16`, `..._BUCKET_BATCHING`, `..._BATCH_SIZE`, `LOCAL_MODELS_SHARED` | local models always run on the CPU with the server's own code, without batches |
| `MIGRATION_ISOLATION`, `MIGRATION_CONCURRENCY`, `BANK_STATS_CACHE_MAX_ENTRIES`, `RETAIN_BATCH_DOCUMENT_WRITES`, `RETAIN_STORE_MAX_CONCURRENT` | nothing in the port uses them |
| settings of a provider or Postgres extension that is not ported (`LLAMACPP_...`, `EMBEDDINGS_ONNX_...`, `RERANKER_FLASHRANK_...` and others) | nothing by themselves |

One more, without a warning:
`OPENAI_ORG_ID`, `OPENAI_PROJECT_ID` and `OPENAI_CUSTOM_HEADERS` apply to the chat model but not to embeddings.

#### Commands and options

- `hindsight-worker` (a separate worker process) is `hindsight-api worker`, with the same options.
- `hindsight-local-mcp` is `hindsight-api local-mcp`. Links to the binary named `hindsight-worker` and
  `hindsight-local-mcp` work like the original commands.
- `--workers N` and `--reload` are ignored with a warning: one process serves all requests.
- `--daemon`, `--proxy-headers` and `--forwarded-allow-ips` work as in Hindsight.

### Bugs of Hindsight that are fixed here

These are open upstream at 1.4.1; those with a number are reported. The port behaves differently on purpose:

| In Hindsight | Here |
|---|---|
| A synchronous request with several documents, together over the same limit: later documents lose the stored text on `append` and keep outdated facts on replace ([#7776](https://github.com/hindsightai/hindsight/issues/7776)) | every document is updated as if it were sent alone |
| When a reply of the model is too long and the text is split, causal links point at the wrong facts ([#7777](https://github.com/hindsightai/hindsight/issues/7777)) | they point at the right ones |
| `retain.completed` is sent several times for one changed document, even if storing it then fails ([#7778](https://github.com/hindsightai/hindsight/issues/7778)) | sent once, when the document is stored |
| One malformed entry in a consolidation reply rejects the whole reply and repeats the calls ([#7780](https://github.com/hindsightai/hindsight/issues/7780)) | only that entry is dropped |
| A failed operation has no end time, so the web UI shows a duration that keeps growing ([#7855](https://github.com/hindsightai/hindsight/issues/7855)) | the end time is set |
| `hindsight-admin rename-bank` deletes the stored files of a knowledge bank ([#7807](https://github.com/hindsightai/hindsight/issues/7807)) | they move with the bank |
| `hindsight-admin reembed`, killed at one point of a second run, later reports `already swapped` and keeps the old vectors ([#7856](https://github.com/hindsightai/hindsight/issues/7856)) | the next run embeds everything |
| With `gemini-embedding-2` on Vertex AI, a knowledge bank fails on a document of more than one passage ([#7854](https://github.com/hindsightai/hindsight/issues/7854)) | every passage is sent on its own |
| With the Batch API, Hindsight remembers one batch per operation: a second document can get the facts of the first, a restart can lose facts of a long document, and a retry after a failed batch always fails ([#7749](https://github.com/hindsightai/hindsight/issues/7749)) | every batch is remembered by its texts |
| With the Batch API of OpenAI and a `gpt-5` or `gpt-6` model, which includes the default model, every request is refused because of its temperature | the temperature is left out, as in ordinary calls |

Data that Hindsight already stored this way is not repaired. Hindsight before 1.4.1 also lost most facts of a text over
10,000 tokens sent with `async: true` and no `document_id` ([#7782](https://github.com/hindsightai/hindsight/issues/7782)). If you have sent long texts without a `document_id`,
`POST /v1/default/banks/{bank_id}/documents/{document_id}/reprocess` extracts their facts again.

### Where your data lives

- **External Postgres** (`HINDSIGHT_API_DATABASE_URL` is set, or upstream's `external-pg` Compose file): the
  port uses the same URL. It needs Postgres with `vector`, `pg_trgm` and `btree_gin`; Postgres 18 with pgvector
  0.8 is the tested combination.
- **Embedded Postgres (`pg0`)**: `pip install hindsight-api` without a database URL, or upstream's all-in-one
  Docker image (data in the volume mounted at `/home/hindsight/.pg0`). The pg0 instance `hindsight` has user,
  password and database `hindsight`; `pg0 info --name hindsight -o json` prints its URL. The port's binary can
  use the same instance (see [Binary](#binary)), and the port's all-in-one image can use the same volume (see
  [All-in-one image](#all-in-one-image)). For the small image, which has no Postgres, dump it into one first.
  pg0 ships `pg_dump` under `~/.pg0/installation/<version>/bin/`.

## 2. Test side by side on a copy

Run the port on a copy of your database, on another port, and compare its answers with your Hindsight server.
Your production database is not touched.

1. **Copy the database.** `pg_dump` from the live database, `pg_restore` into a new one:

   ```sh
   pg_dump -Fc -d "$HINDSIGHT_API_DATABASE_URL" -f hindsight.dump
   createdb -h localhost -U postgres hindsight_copy
   pg_restore -h localhost -U postgres -d hindsight_copy --no-owner hindsight.dump
   ```

   Restore as a role that may create the three extensions, or create them in `hindsight_copy` first.

2. **Start the port on the copy**, with your Hindsight settings, the [model mapping](#embeddings-model) above,
   another port, and the worker off, so that tasks queued in the copy do not call your LLM:

   ```sh
   set -a; . ./hindsight.env; set +a     # your Hindsight settings
   HINDSIGHT_API_DATABASE_URL=postgresql://postgres:secret@localhost:5432/hindsight_copy \
   HINDSIGHT_API_PORT=8890 HINDSIGHT_API_WORKER_ENABLED=false \
     ./hindsight-api
   ```

   With Docker, the same with `docker run --rm -p 8890:8888 --env-file hindsight.env -e HINDSIGHT_API_DATABASE_URL=...
   -e HINDSIGHT_API_WORKER_ENABLED=false ghcr.io/nkopylov/hindsight-go-port:0.13.0`. If your database is below
   1.3.3, the log shows `Running upgrade ...` lines: the copy now has the schema of 1.3.3 to 1.4.1.

3. **Compare recall.** Put queries your agents ask in `queries.txt`, one per line, and compare the ids that each
   server returns (needs `curl` and `jq`):

   ```sh
   A=http://localhost:8888 B=http://localhost:8890 BANK=my-agent
   while IFS= read -r q; do
     body=$(jq -nc --arg q "$q" '{query: $q}')
     a=$(curl -s "$A/v1/default/banks/$BANK/memories/recall" -H 'Content-Type: application/json' -d "$body" | jq -c '[.results[].id]')
     b=$(curl -s "$B/v1/default/banks/$BANK/memories/recall" -H 'Content-Type: application/json' -d "$body" | jq -c '[.results[].id]')
     if [ "$a" = "$b" ]; then echo "same  $q"; else echo "DIFF  $q"; fi
   done < queries.txt
   ```

   Run it with `B=$A` first: Hindsight itself can order results with equal scores differently from one call to
   the next, and a difference that also shows up there is not a port difference. Two other causes of expected
   differences: Hindsight below 1.3.3 finds dates in queries with another method (recall of dated queries
   changes, as it would on a Hindsight upgrade), and a different reranker. Memories written to your live server
   after the dump are only on one side. With the SDKs, compare `client.recall(...).results` the same way.

4. **Try your agent** against `http://localhost:8890`, including its MCP config (`/mcp/<bank>/`). Retain and
   reflect call your LLM; set `HINDSIGHT_API_WORKER_ENABLED=true` (and a `HINDSIGHT_API_WORKER_ID` of its own) to
   see background processing such as consolidation on the copy.

If something differs and is not listed in [`deviations.md`](deviations.md), please open an issue with the
"Differs from Hindsight" template.

### Running both on one database

Hindsight 1.3.3 and the port can also share one live database (not tested with 1.4.0 and 1.4.1): both run workers on the same
queue and claim tasks with `SKIP LOCKED`. Give the port `HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true` and its own
`HINDSIGHT_API_WORKER_ID`, so that it leaves the task types it does not run to Hindsight. `hsfront` (in the release
archives) can sit in front of both: it sends each request to the port, and the routes you list with `-python-routes`
straight to Hindsight. The one production deployment ran this way for nine days, with Hindsight 1.3.0 and earlier port
releases, before it switched. Hindsight must be 1.3.3 or later: an older version on the database the port migrated
runs on a schema it was not written for. Hindsight caches bank settings for a while, so change them through one server
or restart both.

## 3. Switch

1. **Check the queue** with the [query above](#features): no waiting task of a type the port does not run.
2. **Back up** the database:

   ```sh
   pg_dump -Fc -d "$HINDSIGHT_API_DATABASE_URL" -f hindsight-before-switch.dump
   ```

   `hindsight-admin backup FILE.zip` (Hindsight's or the port's; their files are interchangeable) works too.
3. **Stop Hindsight**: the API server and, if you run one, `hindsight-worker`.
4. **Start the port** with the same database URL and your settings, changed as in [step 1](#1-check-before-you-start).
5. **Verify:**
   - `curl localhost:8888/health` answers `{"status":"healthy","database":"connected",...}`;
   - `SELECT version_num FROM alembic_version` is `987888d4c7fa`;
   - the recall comparison above, against your notes or the old answers, gives the same results;
   - your MCP client connects (`claude mcp get hindsight` reports `Connected`);
   - the log has no `LLM connection verification failed` line (a wrong LLM key does not stop the server).

On a copy of the production database, the last step of its switch (from both servers on one database to the
port alone) took 1.4 s of downtime, and 133 of 133 recall answers were the same before and after
([report](reports/phase-6/P6.17a.md)).

### Docker

If you run upstream's `external-pg` Compose file, change the `hindsight` service:

```yaml
  hindsight:
    image: ghcr.io/nkopylov/hindsight-go-port:0.13.0
    ports:
      - "8888:8888"          # for the UI on 9999, add the ui service of this repo's Compose file
    environment:
      - HINDSIGHT_API_LLM_API_KEY=${HINDSIGHT_API_LLM_API_KEY}
      - HINDSIGHT_API_DATABASE_URL=postgresql://${HINDSIGHT_DB_USER:-hindsight_user}:${HINDSIGHT_DB_PASSWORD}@db:5432/${HINDSIGHT_DB_NAME:-hindsight_db}
      - HINDSIGHT_API_WORKER_ID=hindsight
      - HINDSIGHT_API_EMBEDDINGS_PROVIDER=tei
      - HINDSIGHT_API_EMBEDDINGS_TEI_URL=http://tei-embed
      - HINDSIGHT_API_RERANKER_PROVIDER=tei
      - HINDSIGHT_API_RERANKER_TEI_URL=http://tei-rerank
```

and add the `tei-embed` and `tei-rerank` services from this repo's [`docker-compose.yml`](../docker-compose.yml)
(or use `openai` embeddings and `rrf` if that is what you ran). To run the default models in the server instead,
leave the four `tei` lines out and set `HF_HOME` to a volume that user 10001 can write.

#### All-in-one image

The port's `ghcr.io/nkopylov/hindsight-go-port-allinone` (from release 0.4.0 on) reads the volume of Hindsight's
all-in-one image as it is: same path, same user, same Postgres. Test it on a copy of the volume first:

```sh
docker stop -t 60 hindsight
docker volume create hindsight-copy
docker run --rm -v hindsight-data:/from:ro -v hindsight-copy:/to debian:trixie-slim cp -a /from/. /to/
docker start hindsight

docker run -d --name hindsight-go -p 8890:8888 -p 9990:9999 --env-file hindsight.env \
  -v hindsight-copy:/home/hindsight/.pg0 ghcr.io/nkopylov/hindsight-go-port-allinone:latest
```

`hindsight.env` holds your Hindsight settings. The embedding model must be the one the memories were written with.
If you never set one, that is the `local` default, here as in Hindsight; the first start downloads the models to the
volume (400 MB). If you ran Hindsight's `-slim` image, `hindsight.env` names the embeddings provider already; keep it.
With another vector size the server does not start and leaves the data alone.

Never run both containers on one volume at the same time. To switch, stop Hindsight and start the port on the
original volume. The way back is the same if the volume was at Hindsight 1.3.3: this was tested in both directions
with 1.3.3, with the memories and the recall results kept. An older volume is migrated first, and the way back is
your copy.

#### From the all-in-one image to Compose

Dump the database inside the container and restore it into a Postgres with pgvector, for example the `db` service
of this repo's Compose file. Put your settings in `.env` next to that file first: without them, it points the
server at the demo's fake LLM.

```sh
docker exec hindsight sh -c 'PGPASSWORD=hindsight /home/hindsight/.pg0/installation/*/bin/pg_dump \
  -Fc -h 127.0.0.1 -p 5432 -U hindsight -d hindsight' > hindsight.dump
docker stop hindsight
docker compose up -d --wait db
docker compose exec -T db pg_restore -U hindsight -d hindsight --no-owner < hindsight.dump
docker compose up -d --wait
```

### Binary

Download the archive for your platform from [Releases](https://github.com/nkopylov/hindsight-go-port/releases)
and check it against `checksums.txt`. It holds `hindsight-api`, `hindsight-admin` and `hsfront`. Run
`hindsight-api` with the environment your Hindsight unit had (for systemd: the same `EnvironmentFile=`, a new
`ExecStart=`).

With embedded pg0, leave `HINDSIGHT_API_DATABASE_URL` unset, as before: the port starts and stops the same pg0
instance through the pg0 command-line tool. pg0 is not on the `PATH` of a pip install; it is in the virtualenv,
under `site-packages/pg0/bin/pg0`. Copy it out before you remove the virtualenv, and set `PG0_EXECUTABLE` to its
absolute path (or put it in `~/.local/bin/`). The production deployment runs this way.

## 4. Roll back

- **The database was already at 1.3.3 to 1.4.1** (no `Running upgrade` lines in the port's first log): stop the port and
  start Hindsight again on the same database. What the port wrote is in the same tables and format.
- **The port migrated the database** from 1.3.0–1.3.2: either upgrade Hindsight to 1.4.1 and start it on the
  migrated database (the port's migrations produce the same schema as Hindsight 1.4.1's, which is checked by
  comparing the two catalogs), or restore the dump taken before the switch into an empty database and start your
  old version. A restore loses everything written after the dump.

```sh
dropdb hindsight && createdb hindsight      # or a new, empty database
pg_restore -d hindsight --no-owner hindsight-before-switch.dump
```

The upgrade and its rollback were rehearsed on a copy of the production database
([report](reports/catchup/upgrade-drill.md)).
