# Getting started

This page takes you from nothing to an agent with long-term memory. It covers the models to configure, how
to connect MCP clients and SDKs, and how to run the server. The examples were first run against v0.1.0 on macOS
(arm64). The README's [quick start](../README.md#quick-start) has the shortest path to a running server. Moving
from a running Hindsight server: [`migrate-from-hindsight.md`](migrate-from-hindsight.md).

## One command

With an OpenAI key, this starts everything in one container: the server, a Postgres and Hindsight's web UI. The
image comes with releases from 0.4.0 on. The first start downloads two small models (400 MB) and takes longer.

```sh
export OPENAI_API_KEY=sk-...

docker run -it --name hindsight --restart unless-stopped -p 8888:8888 -p 9999:9999 \
  -e HINDSIGHT_API_LLM_API_KEY=$OPENAI_API_KEY \
  -v hindsight-data:/home/hindsight/.pg0 \
  ghcr.io/nkopylov/hindsight-go-port-allinone:latest
```

The API is on http://localhost:8888, the web UI on http://localhost:9999. This is the command of Hindsight's own
README with another image name: the ports, the volume path and the variables are the same.

- **Models.** Only the chat model is remote, OpenAI's by default; for another provider pass the variables of
  [Configure the models](#configure-the-models) with `-e` or `--env-file`. The embeddings and the reranker
  [run inside the server](#models-inside-the-server), as in Hindsight's image, and are kept in the volume. Without a
  volume they are downloaded again for every new container.
- **Data** is in the volume `hindsight-data`. `docker rm` keeps it, `docker volume rm hindsight-data` deletes it. A
  host directory works too if it belongs to UID 1000.
- **Stop** with `docker stop hindsight`; `docker start hindsight` starts it again. After Ctrl-C it keeps running in the
  background, because of `--restart unless-stopped`.
- **Backup**: `docker exec hindsight hindsight-admin backup /tmp/b.zip`, then `docker cp hindsight:/tmp/b.zip .`.
- **Upgrade**: back up, `docker stop hindsight && docker rm hindsight`, `docker pull` the new image, run the
  command again.
- **Security.** Anyone who reaches the ports can read and change the memories. On a shared network publish them on
  your machine only (`-p 127.0.0.1:8888:8888 -p 127.0.0.1:9999:9999`), or
  [require an API key](#require-an-api-key) and give the UI the key and a password:
  `-e HINDSIGHT_CP_DATAPLANE_API_KEY=<the API key> -e HINDSIGHT_CP_ACCESS_KEY=<a password>`.
- **Your own Postgres**: set `HINDSIGHT_API_DATABASE_URL`, and the one in the image is not started.

The other image, `ghcr.io/nkopylov/hindsight-go-port`, is the server alone. The rest of this page uses it with
Compose and a separate Postgres, the better setup for a server that others depend on.

## What you need

- **Postgres 18 with pgvector 0.8**, plus the `pg_trgm` and `btree_gin` extensions. This is the tested
  combination; the compose file uses the `pgvector/pgvector:0.8.7-pg18` image. On first start the server runs
  `CREATE EXTENSION` for all three. If its database role may not do that, create them once as a superuser:
  `CREATE EXTENSION vector; CREATE EXTENSION pg_trgm; CREATE EXTENSION btree_gin;`
- **A chat model** for fact extraction and reflect.
- **Embeddings and a reranker: nothing to set up.** As in the original, the server runs its own small models for both
  and downloads them on the first start ([Models inside the server](#models-inside-the-server)). You can use an
  OpenAI-compatible `/embeddings` endpoint instead: OpenAI, OpenRouter, or a model on your own machine through Ollama
  or LM Studio.
- **Linux or macOS**, amd64 or arm64. There is no Windows build, and Windows is not tested.

The all-in-one image above has the first of these inside.

Set `HINDSIGHT_API_DATABASE_URL`. Without it the server tries to start an embedded Postgres (`pg0`, as
upstream does), retries for about a minute, and exits if `pg0` is not installed.

## Configure the models

The server reads the original's `HINDSIGHT_API_*` variables from the environment and from a `.env` file in the
directory it starts in, or the nearest directory above. The file wins over the environment, and the log says which
file was read. The main ones:

| Variable | What | Values |
|---|---|---|
| `HINDSIGHT_API_LLM_PROVIDER` | chat model API | `openai` (default), `openrouter`, `anthropic`, `gemini`, `ollama`, `lmstudio`, `groq`, `deepseek` and other OpenAI-compatible ones |
| `HINDSIGHT_API_LLM_BASE_URL` | chat API base URL | for example `https://api.openai.com/v1`, `https://openrouter.ai/api/v1`, `https://api.anthropic.com` (no `/v1`), `http://localhost:11434/v1` |
| `HINDSIGHT_API_LLM_API_KEY` | chat API key | not needed for `ollama` and `lmstudio` |
| `HINDSIGHT_API_LLM_MODEL` | chat model | default per provider, `gpt-6-luna` for `openai` |
| `HINDSIGHT_API_EMBEDDINGS_PROVIDER` | embeddings | `local` (default, a model inside the server), `openai` (any OpenAI-compatible endpoint), `openrouter`, `tei` or one of the [other hosted ones](#hosted-embeddings-and-rerankers) |
| `HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL`, `_MODEL`, `_API_KEY` | for `openai` | default `https://api.openai.com/v1`, `text-embedding-3-small`; the key defaults to `HINDSIGHT_API_LLM_API_KEY` |
| `HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL`, `_API_KEY` | for `openrouter` | the key defaults to `HINDSIGHT_API_LLM_API_KEY` |
| `HINDSIGHT_API_EMBEDDINGS_TEI_URL` | for `tei` | the TEI server, for example `http://tei-embed` in compose |
| `HINDSIGHT_API_RERANKER_PROVIDER` | reranker | `local` (default, a model inside the server), `rrf` (no model), `tei`, `cohere`, `siliconflow`, `openrouter`, `zeroentropy` or one of the [other hosted ones](#hosted-embeddings-and-rerankers) |
| `HINDSIGHT_API_RERANKER_TEI_URL` | for `tei` | the TEI server, for example `http://tei-rerank` in compose |

Pick the embedding model before you store anything. The first start fixes the vector dimension in the schema
(384 for the `local` default, 1536 for `text-embedding-3-small`, 768 for `nomic-embed-text`). A later start with a
model of another dimension is refused while memories exist. Changing the model also means starting from an empty
database.

`hindsight-api check-config` checks the configuration without starting the server: the environment and the `.env` of
the current directory, or only a file with `--env-file FILE`. It warns about settings that have no effect.
A wrong chat key does not stop the server: it logs `LLM connection verification failed` and starts, and retain fails later.
Look for that line in the log after the first start.

The examples below are `.env` files for the compose setup. The binary reads them too when it starts in the same
directory; then use `localhost` instead of `host.docker.internal`. With compose, always set both base URLs: the
compose file points them at the demo's fake LLM when they are unset.

**Everything on your machine, with [Ollama](https://ollama.com).** Run `ollama pull qwen3.5:0.8b` (1.2 GB) first. The
all-in-one image runs the embeddings and the reranker itself, so no key is needed:

```sh
docker run -it --name hindsight --restart unless-stopped -p 8888:8888 -p 9999:9999 \
  --add-host host.docker.internal:host-gateway \
  -e HINDSIGHT_API_LLM_PROVIDER=ollama \
  -e HINDSIGHT_API_LLM_BASE_URL=http://host.docker.internal:11434/v1 \
  -e HINDSIGHT_API_LLM_MODEL=qwen3.5:0.8b \
  -e HINDSIGHT_API_LLM_OLLAMA_NUM_CTX=16384 \
  -v hindsight-data:/home/hindsight/.pg0 \
  ghcr.io/nkopylov/hindsight-go-port-allinone:latest
```

`NUM_CTX` is the model's context window in tokens; without it Ollama uses its own default and cuts longer prompts. Retain,
recall and reflect were tried this way on an Apple silicon Mac. It shows that the setup works; for real use take a larger
model, a small one misses facts. On Linux, Ollama must listen on more than localhost (`OLLAMA_HOST`).

As in Hindsight, calls that need a JSON answer go to Ollama's own API (`/api/chat`), which holds the model to the
schema, with the model's thinking switched off. With `HINDSIGHT_API_LLM_OLLAMA_NUM_CTX` all calls do. Without it, a model
that thinks can fail the connection check at startup ("LLM output exceeded token limits"), in Hindsight too; the server
starts and works anyway. To turn thinking on:

```sh
# thinking back on, and any other option of Ollama
HINDSIGHT_API_LLM_EXTRA_BODY={"think": true, "options": {"seed": 1}}
```

The hosted examples below were checked with `check-config` and a server start against the real API with a
placeholder key. No model was called with them.

**OpenAI** for both: [`.env.example`](../.env.example) as it is, with your key.

**OpenRouter** for both:

```sh
HINDSIGHT_API_LLM_PROVIDER=openrouter
HINDSIGHT_API_LLM_BASE_URL=https://openrouter.ai/api/v1
HINDSIGHT_API_LLM_API_KEY=YOUR_OPENROUTER_KEY
HINDSIGHT_API_LLM_MODEL=openai/gpt-4o-mini
HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter
HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL=openai/text-embedding-3-small
HINDSIGHT_API_RERANKER_PROVIDER=rrf
```

The server asks the embeddings endpoint for the vector size at startup when it does not know the model. It
does not start if that request fails.

**Anthropic** for chat, OpenAI for embeddings. Anthropic has no embeddings API, so the embeddings key must be
set on its own:

```sh
HINDSIGHT_API_LLM_PROVIDER=anthropic
HINDSIGHT_API_LLM_BASE_URL=https://api.anthropic.com
HINDSIGHT_API_LLM_API_KEY=sk-ant-...
HINDSIGHT_API_LLM_MODEL=claude-haiku-5-5
HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai
HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=https://api.openai.com/v1
HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=sk-...
HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=text-embedding-3-small
HINDSIGHT_API_RERANKER_PROVIDER=rrf
```

For a llama.cpp server, use `HINDSIGHT_API_LLM_PROVIDER=openai` with its URL. The `llamacpp` provider, which
loads a model into the server process in the original, is refused at startup, and so is `litellm`.

The four below were checked against recorded requests of the original and a local fake server, not against the live
services. They are for chat only: embeddings need their own settings, as with Anthropic above, or the default local
model.

**OpenAI's Responses API**, with the same key as for `openai`:

```sh
HINDSIGHT_API_LLM_PROVIDER=openai-responses
HINDSIGHT_API_LLM_API_KEY=sk-...
HINDSIGHT_API_LLM_MODEL=gpt-5.6
```

**Fireworks:**

```sh
HINDSIGHT_API_LLM_PROVIDER=fireworks
HINDSIGHT_API_LLM_API_KEY=...
HINDSIGHT_API_LLM_MODEL=accounts/fireworks/models/deepseek-v4-flash
```

**Google Vertex AI:**

```sh
HINDSIGHT_API_LLM_PROVIDER=vertexai
HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID=my-project
HINDSIGHT_API_LLM_VERTEXAI_REGION=us-central1
HINDSIGHT_API_LLM_MODEL=google/gemini-3.1-flash-lite
# the key file of a service account; in a container, mount it
HINDSIGHT_API_LLM_VERTEXAI_SERVICE_ACCOUNT_KEY=/secrets/vertex.json
```

Without the key file the server uses Google's application default credentials: `GOOGLE_APPLICATION_CREDENTIALS`, the
login of `gcloud auth application-default login`, or the service account of the machine it runs on.

**Amazon Bedrock:**

```sh
HINDSIGHT_API_LLM_PROVIDER=bedrock
HINDSIGHT_API_LLM_MODEL=us.amazon.nova-2-lite-v1:0
AWS_REGION=us-east-1
AWS_ACCESS_KEY_ID=...
AWS_SECRET_ACCESS_KEY=...
```

The AWS credentials can come from anywhere the AWS command line finds them: variables, a profile (`AWS_PROFILE`), SSO,
or the role of the container or machine. A Bedrock API key works too, as `HINDSIGHT_API_LLM_API_KEY` or
`AWS_BEARER_TOKEN_BEDROCK`. `HINDSIGHT_API_LLM_BEDROCK_SERVICE_TIER` is `flex`, `priority` or `reserved`.
[Differences from the original](migrate-from-hindsight.md#reranker-and-llm).

**Gemini and Vertex AI keep the long system prompts in the provider's prompt cache**, which makes repeated calls cheaper;
the provider also charges for storing them. Prompts too short to be cached are sent as usual, and so are all when the
cache fails or the model has no such cache. Gemini 4 has only its own automatic one. `HINDSIGHT_API_LLM_PROMPT_CACHE_ENABLED=false` switches it off.

### Sign in without an API key

**Azure OpenAI and Foundry, with Microsoft Entra ID.** Write `azure-entra` where the key would be:

```sh
HINDSIGHT_API_LLM_PROVIDER=openai
HINDSIGHT_API_LLM_BASE_URL=https://my-resource.openai.azure.com/openai/v1
HINDSIGHT_API_LLM_MODEL=my-deployment
HINDSIGHT_API_LLM_API_KEY=azure-entra
```

It also works in `HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY`, `HINDSIGHT_API_RERANKER_COHERE_API_KEY` and
`HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_API_KEY`. The server takes the first identity it finds:

| Identity | Variables |
|---|---|
| Service principal | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID` and `AZURE_CLIENT_SECRET`, or `AZURE_CLIENT_CERTIFICATE_PATH` (a PEM file with the certificate and its key, without a password) |
| Workload identity (AKS) | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_FEDERATED_TOKEN_FILE`; AKS sets them |
| Managed identity | none; `AZURE_CLIENT_ID` for a user-assigned one |
| Azure CLI (`az login`) | none; the program `az` must be on the `PATH`, which it is not in the images |

`AZURE_TOKEN_CREDENTIALS` chooses one: `prod` (the first three), `dev` (the CLI), or a name such as
`ManagedIdentityCredential`. The identity needs the role *Cognitive Services User* on the resource.

**Anthropic, with Workload Identity Federation.** Leave `HINDSIGHT_API_LLM_API_KEY` unset. The server exchanges the
identity token of your platform for a short-lived access token and renews it:

```sh
HINDSIGHT_API_LLM_PROVIDER=anthropic
HINDSIGHT_API_LLM_MODEL=claude-sonnet-5-6
ANTHROPIC_FEDERATION_RULE_ID=fdrl_...
ANTHROPIC_ORGANIZATION_ID=...
ANTHROPIC_SERVICE_ACCOUNT_ID=svac_...
# for example a projected service account token of Kubernetes; the file is read again for each renewal
ANTHROPIC_IDENTITY_TOKEN_FILE=/var/run/secrets/anthropic/token
```

Both were tested against fake servers and the vendors' own libraries, not against the live services.

### Subscriptions

Eight providers use a subscription instead of an API key. Leave `HINDSIGHT_API_LLM_API_KEY` empty where the table does not
name a token.

| `HINDSIGHT_API_LLM_PROVIDER` | Sign in, as the user that runs the server |
|---|---|
| `openai-codex` | with the Codex CLI; `HINDSIGHT_API_LLM_CODEX_HOME` names another directory for its login |
| `chatgpt` | `hindsight-admin chatgpt login` |
| `xai-oauth` | `hindsight-admin xai-oauth login` |
| `nous` | with Hermes: `hermes portal` |
| `claude-code` | install `claude` on the server's `PATH` and sign in with it, or put its token in `HINDSIGHT_API_LLM_API_KEY` |
| `cursor` | install `cursor-agent`; its key in `HINDSIGHT_API_LLM_API_KEY` |
| `antigravity` | install `agy` and sign in with it; its home directory must persist |
| `github-copilot` | a token in `COPILOT_GITHUB_TOKEN` or `GH_TOKEN`; the program is found through `COPILOT_CLI_PATH` or in Copilot's cache |

Read this first:

- **Your account carries the risk.** As in Hindsight, `openai-codex` signs its requests as the Codex CLI, and `xai-oauth`
  and `nous` use the client ids of the Grok CLI and Hermes. The vendor may block this or see it as a breach of its terms.
  Check them; an API key avoids the question.
- **You may still pay per token.** If the server's environment has `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`, the vendor's
  program can use it instead of the subscription. Hindsight does the same. Remove the variable if you do not want this.
- **Keep the login file writable.** Refresh tokens work once, so the server must be able to store the next one.
- **The Docker images contain none of the vendors' programs.** Add the one you need to an image of your own.
- **Two of the eight were tried with a real account:** `claude-code` and `openai-codex`, with one retain, recall and reflect each.
  The others were compared with Hindsight on recorded requests only.

### Batch API

`HINDSIGHT_API_RETAIN_BATCH_ENABLED=true` extracts facts through the provider's cheaper Batch API. It works with `openai`,
`groq`, `anthropic`, `gemini` and `fireworks` (which also needs `HINDSIGHT_API_FIREWORKS_ACCOUNT_ID`). Only retains with
`async=true` are accepted then. A retain keeps its worker slot until the batch is done, which can take hours, and
`HINDSIGHT_API_RETAIN_WALL_TIMEOUT` still applies. The documents of one call are sent one after another, each when the
batch before it has ended, so retain documents in separate calls to have their batches wait side by side.
Tested against a fake provider, not the live services.

### Hosted embeddings and rerankers

Set `HINDSIGHT_API_EMBEDDINGS_PROVIDER` or `HINDSIGHT_API_RERANKER_PROVIDER` to the name in the first column. The
variables below follow `HINDSIGHT_API_EMBEDDINGS_` or `HINDSIGHT_API_RERANKER_`, unless they are given in full. They
are the original's, with the same defaults.

| Embeddings | Needed | Optional (default) |
|---|---|---|
| `cohere` | `COHERE_API_KEY` | `COHERE_MODEL` (`embed-english-v3.0`), `COHERE_BASE_URL`, `COHERE_OUTPUT_DIMENSIONS` |
| `google`, Gemini API | `GEMINI_API_KEY` | `GEMINI_MODEL` (`gemini-embedding-001`), `GEMINI_OUTPUT_DIMENSIONALITY` (768), `GEMINI_BATCH_SIZE` (100), `GEMINI_FORCE_IPV4` |
| `google`, Vertex AI | `VERTEXAI_PROJECT_ID` | `VERTEXAI_REGION` (`us-central1`), `VERTEXAI_SERVICE_ACCOUNT_KEY` (a key file; without it, Google's application default credentials), and the `GEMINI_` ones above |
| `zeroentropy` | `ZEROENTROPY_API_KEY` | `ZEROENTROPY_MODEL` (`zembed-1`), `ZEROENTROPY_DIMENSIONS` (1280), `ZEROENTROPY_BASE_URL`, `ZEROENTROPY_ENCODING_FORMAT` (`float`), `ZEROENTROPY_LATENCY`, `ZEROENTROPY_BATCH_SIZE` (100) |
| `nvidia` | `NVIDIA_API_KEY` | `NVIDIA_MODEL` (`nvidia/llama-nemotron-embed-vl-1b-v2`), `NVIDIA_DIMENSIONS` (1024), `NVIDIA_BASE_URL`, `NVIDIA_BATCH_SIZE` (100) |
| `litellm` (a LiteLLM proxy) | | `LITELLM_API_BASE` (`http://localhost:4000`), `LITELLM_API_KEY`, `LITELLM_MODEL` (`text-embedding-3-small`), `LITELLM_DIMENSIONS` |
| `requesty` | `REQUESTY_API_KEY` | `REQUESTY_MODEL` (`openai/text-embedding-3-small`) |
| `hindsight` (Hindsight's own service) | `HINDSIGHT_API_KEY` | |

| Reranker | Needed | Optional (default) |
|---|---|---|
| `nvidia` | `NVIDIA_API_KEY` | `NVIDIA_MODEL` (`nvidia/llama-nemotron-rerank-vl-1b-v2`), `NVIDIA_BASE_URL`, `NVIDIA_BATCH_SIZE` (512), `NVIDIA_MAX_CONCURRENT` (8), `NVIDIA_TIMEOUT` |
| `google` (Discovery Engine) | `GOOGLE_PROJECT_ID` | `GOOGLE_MODEL` (`semantic-ranker-default-004`), `GOOGLE_SERVICE_ACCOUNT_KEY` (as above), `GOOGLE_TIMEOUT` |
| `alibaba` | `ALIBABA_API_KEY` | `ALIBABA_MODEL` (`qwen3-rerank`), `ALIBABA_BASE_URL`, `ALIBABA_INSTRUCT`, `ALIBABA_TIMEOUT` |
| `litellm` (a LiteLLM proxy) | | `LITELLM_API_BASE` (`http://localhost:4000`), `LITELLM_API_KEY`, `LITELLM_MODEL` (`cohere/rerank-english-v3.0`), `LITELLM_TIMEOUT` |
| `hindsight` (Hindsight's own service) | `HINDSIGHT_API_KEY` | |

- **How this was tested.** The requests, answers and errors of the providers in these two tables were compared with
  Hindsight's own code against recorded and scripted answers. They were **not** tried on the live services. If one does
  not work for you, please open an issue.
- **Shared keys.** `HINDSIGHT_API_COHERE_API_KEY`, `HINDSIGHT_API_REQUESTY_API_KEY`, `HINDSIGHT_API_LITELLM_API_KEY` and
  `HINDSIGHT_API_LITELLM_API_BASE` serve where the longer name is not set, for ZeroEntropy embeddings
  `ZEROENTROPY_API_KEY`. Gemini and Requesty embeddings fall back to `HINDSIGHT_API_LLM_API_KEY`, the Google settings to
  `HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID`, `_REGION` and `_SERVICE_ACCOUNT_KEY`. `hindsight` also takes the key that
  `hindsight-admin cloud login` saves in `~/.hindsight/cloud`.
- **Different settings for queries and stored texts.** `HINDSIGHT_API_QUERY_EMBEDDINGS_*` applies to the texts you search
  with and `HINDSIGHT_API_PASSAGE_EMBEDDINGS_*` to the stored ones, for example
  `HINDSIGHT_API_QUERY_EMBEDDINGS_PROVIDER`. What you leave out is taken from `HINDSIGHT_API_EMBEDDINGS_*`. Both sides must
  make vectors of the same model family and size.

### Models inside the server

Without any embeddings or reranker setting, the server runs the original's two default models itself, on the CPU:
`BAAI/bge-small-en-v1.5` for embeddings (384 dimensions) and `hindsight-ai/hs-rerank-1` for reranking. An LLM and a
database are all you have to configure.

- **First start.** The server downloads about 400 MB from huggingface.co to the Hugging Face cache, by default
  `~/.cache/huggingface`; set `HF_HOME` to put it elsewhere. An interrupted download goes on at the next start. The
  start fails if it takes longer than `HINDSIGHT_API_MODEL_INIT_TIMEOUT` (300 s). In a container, put `HF_HOME` on a
  volume that the server's user can write (10001 in this project's image). This
  repo's compose file has no such volume and starts with other providers; use its TEI profile, below.
- **A cache from the original** is used as it is.
- **Without internet access.** Copy the cache of a computer that has the models and set `HF_HUB_OFFLINE=1`. Or put
  the files of a model in a directory and name it in `HINDSIGHT_API_EMBEDDINGS_LOCAL_MODEL` or
  `HINDSIGHT_API_RERANKER_LOCAL_MODEL`.
- **Memory.** About 0.6 GB for both models.
- **Speed.** A recall reranks up to 300 memories, which takes seconds on two CPU cores ([measurements](reports/local-models.md);
  about as fast as the original on Linux, slower on macOS). If that is too slow, lower
  `HINDSIGHT_API_RERANKER_MAX_CANDIDATES`, or set `HINDSIGHT_API_RERANKER_PROVIDER=rrf` to rank without a model.
- **Other models.** `HINDSIGHT_API_EMBEDDINGS_LOCAL_MODEL` also takes models built like the default, for example
  `BAAI/bge-base-en-v1.5`. The server refuses any other kind and says so; run it in TEI, below. Changing the
  embedding model means starting from an empty database.

`HINDSIGHT_API_EMBEDDINGS_LOCAL_MAX_CONCURRENT` (4), `HINDSIGHT_API_RERANKER_LOCAL_MAX_CONCURRENT` (4) and
`HINDSIGHT_API_RERANKER_LOCAL_TIMEOUT` (300 s) work as in the original. The settings for a GPU, half precision and
batches have no effect.

### Local models (TEI)

The server can also call these and other models through
[Text Embeddings Inference](https://github.com/huggingface/text-embeddings-inference) (TEI) with the original's
`tei` providers. The compose `local` profile starts two TEI containers: `tei-embed` with `BAAI/bge-small-en-v1.5`
(384 dimensions) and `tei-rerank` with `hindsight-ai/hs-rerank-1`, the original's default local models. The
models are downloaded into the `tei-models` volume on the first start.

Select them in `.env` or in the shell:

```sh
HINDSIGHT_API_EMBEDDINGS_PROVIDER=tei
HINDSIGHT_API_RERANKER_PROVIDER=tei
```

Then add `--profile local`. With the fake LLM, and no `.env`:

```sh
HINDSIGHT_API_EMBEDDINGS_PROVIDER=tei HINDSIGHT_API_RERANKER_PROVIDER=tei \
  docker compose --profile demo --profile local up -d --wait
```

With a real LLM, keep its settings in `.env`, add the two lines above, and run
`docker compose --profile local up -d --wait`. The compose file points `HINDSIGHT_API_EMBEDDINGS_TEI_URL` and
`HINDSIGHT_API_RERANKER_TEI_URL` at the two containers when they are unset. A TEI server elsewhere works too:
set those URLs and leave out the profile.

The image is `ghcr.io/huggingface/text-embeddings-inference:cpu-1.9.3`, the tag in the original's docs. It is
published for linux/amd64 only. On arm64 hosts (Apple silicon, Graviton) use the arm64 build of the next patch
release:

```sh
HINDSIGHT_TEI_IMAGE=ghcr.io/huggingface/text-embeddings-inference:cpu-arm64-1.9.4
HINDSIGHT_TEI_PLATFORM=linux/arm64
```

Measured on Docker Desktop on Apple silicon (2 CPUs, 16 GB for the VM), arm64 image, images already pulled:

| | `tei-embed` | `tei-rerank` |
|---|---|---|
| first start to ready, model download included | 12 s (download 1.4 s) | about 10 s |
| RAM after a retain and a recall | 299 MiB | 578–608 MiB |

The models take 329 MB
in the volume; the arm64 image is 343 MB, the amd64 one 686 MB. The amd64 image under emulation on the same
machine served the embeddings model after 154 s, but the reranker was not ready after 9 minutes of warm-up,
so use the arm64 image there.

The compose file starts the reranker with `--max-batch-tokens 2048` (the model's input limit; TEI's default
of 16384 made it take 6 GiB of RAM and 60 s to warm up) and `--max-client-batch-size 128`. The second flag is
needed on any TEI you run yourself: the server sends up to 128 documents per rerank request, and TEI's default
limit of 32 answers 422 `batch size 128 > maximum allowed batch size 32`. The `docker run` example in the
original's docs has the same gap.

Other settings, with the original's defaults: `HINDSIGHT_API_EMBEDDINGS_TEI_BATCH_SIZE` (32),
`HINDSIGHT_API_EMBEDDINGS_MAX_CONCURRENT_REQUESTS` (8), `HINDSIGHT_API_RERANKER_TEI_BATCH_SIZE` (128),
`HINDSIGHT_API_RERANKER_TEI_MAX_CONCURRENT` (8) and `HINDSIGHT_API_RERANKER_TEI_HTTP_TIMEOUT` (30 s). A reranker
failover member takes the same settings as `HINDSIGHT_API_RERANKER_<n>_TEI_URL` and so on.

A database that Hindsight 1.3.0 filled with its default `local` embeddings (`BAAI/bge-small-en-v1.5`, 384
dimensions) works with `tei` and the same model: the dimension matches, so the server starts on it. TEI's
vectors are not byte-equal to the original's sentence-transformers ones. On 7 test texts the largest difference
was 1.7e-7 and the lowest cosine similarity 0.99999998. In one test, the port with TEI recalled from such a
database in the same order as 1.3.0 for 6 of 6 queries ([report](reports/tei-providers.md)).

### A decision model

A decision model answers small questions, such as "would this memory help?", much faster than a chat model. It is
optional. With one, recall ranks its results with it, and consolidation, reflect and page refreshes need fewer calls to
the chat model. Choose a provider and give it a key:

```sh
HINDSIGHT_API_DECISION_MODEL_PROVIDER=typesafe
HINDSIGHT_API_DECISION_MODEL_API_KEY=...
```

| Provider | Default model | Note |
|---|---|---|
| `hindsight` | `hs-decide-1-flash` | instead of a key, you can sign in with `hindsight-admin cloud login`; the model can also run on your own GPU (set `DECISION_MODEL_BASE_URL`; see "Run it yourself" in Hindsight's page on decision models) |
| `typesafe` | `jev-latest` | |
| `cloudflare` | `clef` | needs `DECISION_MODEL_BASE_URL` |
| `openai` | `gpt-6-luna` | |
| `gemini` | `gemini-decision-1` | uses `HINDSIGHT_API_LLM_API_KEY` if your chat model is on `gemini` too |

- **If it is down,** consolidation, reflect and page refreshes go on without it. A recall fails, unless you set
  `HINDSIGHT_API_RECALL_DECISION_MODEL_FALLBACK=true`: then your usual reranker ranks it.
- **Not for every operation.** `HINDSIGHT_API_RECALL_DECISION_MODEL_PROVIDER=none` keeps recall on the reranker; the same
  works with `CONSOLIDATION` and with `REFLECT`, which covers page refreshes too. For one bank, set
  `consolidation_use_decision_model`, `reflect_use_decision_model`, `mental_model_refresh_use_decision_model` or
  `mental_model_delta_use_decision_model` to `false` in the bank's settings.
- **Fewer results in recall.** `HINDSIGHT_API_RECALL_DECISION_MODEL_PRUNE=true` drops memories that are no help,
  `HINDSIGHT_API_RECALL_DECISION_MODEL_DEDUP=true` drops repeats. A request can choose for itself with `rerank.prune` and
  `rerank.dedup`.
- **Through OpenRouter.** Use the provider `typesafe` with `HINDSIGHT_API_DECISION_MODEL_BASE_URL=https://openrouter.ai/api`
  and `HINDSIGHT_API_DECISION_MODEL_MODEL=~typesafe/jev-latest`. The provider `openai` does not work there: OpenRouter's
  `/v1/decisions` takes another format.
- **How this was tested.** `typesafe` ran live, through OpenRouter, next to Hindsight 1.4.1. For all providers, requests,
  answers and failures were compared with Hindsight's own code against scripted answers. `hindsight`, `cloudflare`,
  `openai` and `gemini` were **not** tried live.

### Several chat models

An operation can have more than one chat model: a second one for when the first fails, or several that share the
load. The `HINDSIGHT_API_LLM_*` settings are model 0. Add the others with a number, and say how to choose:

```sh
HINDSIGHT_API_LLM_PROVIDER=openrouter
HINDSIGHT_API_LLM_API_KEY=...
HINDSIGHT_API_LLM_MODEL=...

HINDSIGHT_API_LLM_1_PROVIDER=ollama
HINDSIGHT_API_LLM_1_BASE_URL=http://host.docker.internal:11434/v1
HINDSIGHT_API_LLM_1_MODEL=...

HINDSIGHT_API_LLM_STRATEGY={"mode": "failover"}
```

| Strategy | What happens |
|---|---|
| `{"mode": "failover"}` | model 0 answers; when it fails or its reply cannot be used, the next one is asked |
| `{"mode": "round-robin", "weights": [3, 1]}` | the models take turns, here three calls to one; a failed call goes to the next model. Without `weights` all get the same share |
| `{"mode": "metadata", "routes": [{"key": "tier", "value": "gold", "member": 1}]}` | retain only: an item whose metadata has `tier` = `gold` goes to model 1, everything else to model 0. No failover |

- A model that failed is asked last for 60 seconds, then for twice as long after each further failure, up to an hour.
  `"cooldown_seconds"` in the strategy changes the 60; 0 switches this off.
- Numbers start at 1 without gaps. Each model takes `_PROVIDER`, `_API_KEY`, `_MODEL`, `_BASE_URL`,
  `_REASONING_EFFORT`, `_EXTRA_BODY`, `_DEFAULT_HEADERS`, `_TIMEOUT`, `_MAX_RETRIES`, `_CACHE_AFFINITY`,
  `_GEMINI_SERVICE_TIER`, `_BEDROCK_SERVICE_TIER`, `_VERTEXAI_PROJECT_ID`, `_VERTEXAI_REGION` and
  `_VERTEXAI_SERVICE_ACCOUNT_KEY`. A key, base URL, extra body or Bedrock tier is not taken over from model 0. The
  `AWS_...` variables hold for all models.
- A model is retried `HINDSIGHT_API_LLM_MAX_RETRIES` times before the next one is asked. A lower number, or a shorter
  `_TIMEOUT`, makes the switch faster.
- One operation can have its own models and strategy: `HINDSIGHT_API_RETAIN_LLM_1_PROVIDER`,
  `HINDSIGHT_API_RETAIN_LLM_STRATEGY`, and the same with `REFLECT`, `CONSOLIDATION` and `MENTAL_MODEL_REFRESH`.
- The strategy and the numbered models are needed together. With only one of them, only model 0 is called, and as in
  Hindsight nothing warns about it.

### A model or key per bank

From v0.11.0 on. Hindsight's `bank-llm-routing` extension is built in: it picks the model, or only the key, of each call by its bank and
operation. With an LLM gateway in front, a key per bank shows what each project spends.

```sh
HINDSIGHT_API_LLM_REQUEST_EXTENSION=hindsight_ext_bank_llm_routing:BankLLMRoutingExtension
HINDSIGHT_API_LLM_REQUEST_ROUTES='[
  {"bank": "acme-*", "operation": "reflect", "llm": {"provider": "openai", "model": "gpt-6.2-sol", "api_key": "sk-1"}},
  {"bank": "acme-*", "api_key": "sk-acme"},
  {"bank": "globex-*", "api_key": "sk-globex", "headers": {"x-team": "globex"}}
]'
```

The first route that matches wins. `bank`, `operation` and `model` are patterns (`*`, `?`, `[ab]`, case-sensitive);
`provider` and `schema` must be equal. A route sets at least one of `llm`, `api_key` and `headers`; an `llm` gets none of
the server's credentials.

- **A bank without a route is refused**, so nothing is billed to the server's key by mistake.
  `HINDSIGHT_API_LLM_REQUEST_UNMATCHED=server` sends it to the server's model instead.
- **Give the server and every separate worker the same settings.**
- A key or headers alone work with OpenAI-compatible providers and `anthropic`. For the others, route to a whole `llm`.
- With [several chat models](#several-chat-models) each model asks for itself. Add `provider` or `model` to a route
  whose key belongs to one of them.
- `HINDSIGHT_API_RETAIN_BATCH_ENABLED=true` stops the start. Embeddings and the reranker keep their own keys, and the
  model check at startup uses the server's.

## Knowledge banks

A knowledge bank keeps documents word for word and finds passages in them. No chat model is involved, only an embedder,
and you must choose it: Hindsight's default runs only in Python. Until you do, the server works, and a request to a
knowledge bank answers with an error that names the setting.

| `HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER` | Embeds | Needs |
|---|---|---|
| `text` | text, with the embedder of your memory banks | nothing |
| `openai` | text; images, audio and video if the server behind the URL takes them: name them in `HINDSIGHT_API_KB_EMBEDDINGS_MODALITIES`, which is `text,image` if not set | `..._BASE_URL` and `..._MODEL`, and `..._API_KEY` if the server asks for one |
| `gemini` | text, images, audio and video | `..._API_KEY` |
| `vertex` | text, images, audio and video | `HINDSIGHT_API_EMBEDDINGS_VERTEXAI_PROJECT_ID` and a Google login, as for the `vertexai` chat provider |
| `voyage` | text, images and video | `..._API_KEY` |
| `cohere` | text and images | `..._API_KEY` |

`...` is `HINDSIGHT_API_KB_EMBEDDINGS`. All knowledge banks share one embedder. Vectors of different models cannot be
mixed: after changing it, delete the knowledge banks and ingest the documents again. The hosted ones were checked against recorded requests, not on the
live services.

```sh
B=http://localhost:8888/v1/default/knowledge-banks
curl -X POST $B -H 'Content-Type: application/json' -d '{"bank_id":"handbook"}'
curl -X POST $B/handbook/ingest -H 'Content-Type: application/json' \
  -d '{"items":[{"document_id":"travel","text":"Flights over six hours may be booked in premium economy."}]}'
curl -X POST $B/handbook/search -H 'Content-Type: application/json' -d '{"query":"Which class for a long flight?"}'
```

Files go to `$B/handbook/files/ingest`: text, Office files, PDF and images. With `text`, a PDF is found by its text
only. HEIC and AVIF pictures are refused. **Memory:** a PDF of 200 pages takes the server to about 500 MB, one of
200 scanned pages to about 1.1 GB, and so does one very large picture.

Over MCP, `http://localhost:8888/mcp/kb/handbook/` has the tools of one knowledge bank. A memory bank can be linked to
knowledge banks; its `reflect` then searches them too.

### Audio and video

From v0.10.0 on. The server needs the programs `ffmpeg` and `ffprobe` on its `PATH`; it starts them itself. With a binary, install them
with `apt-get install ffmpeg`, `apk add ffmpeg` or `brew install ffmpeg`. No setting and no restart is needed. The images
do not contain them. Build your own from the small one:

```dockerfile
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates ffmpeg && rm -rf /var/lib/apt/lists/*
COPY --from=ghcr.io/nkopylov/hindsight-go-port:latest /usr/local/bin/ /usr/local/bin/
USER 10001:10001
EXPOSE 8888
ENTRYPOINT ["/usr/local/bin/hindsight-api"]
```

or from the all-in-one image:

```dockerfile
FROM ghcr.io/nkopylov/hindsight-go-port-allinone:latest
USER root
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg && rm -rf /var/lib/apt/lists/*
USER hindsight
```

A separate worker needs `ffmpeg` too, as it does the cutting. Without it, such a file is accepted, and its document
fails with an error that says what to install.

A file is cut into overlapping pieces, and each piece is found and downloaded on its own, with its start and end time:

| Variable | Default | |
|---|---|---|
| `HINDSIGHT_API_KB_AUDIO_WINDOW_SECONDS` | 60 | length of a piece of audio |
| `HINDSIGHT_API_KB_VIDEO_WINDOW_SECONDS` | 30 | length of a piece of video |
| `HINDSIGHT_API_KB_MEDIA_OVERLAP_SECONDS` | 5 | how much neighbours share |
| `HINDSIGHT_API_KB_MAX_MEDIA_SECONDS` | 7200 | longer files are refused |
| `HINDSIGHT_API_KB_MAX_VIDEO_WORK_SECONDS` | 7200 | videos that take more computing than this many seconds of 1080p video at 30 frames a second are refused; 0 is no limit |

The first four can also be set for one bank. Cutting uses at most two `ffmpeg` processes at a time.

The model must take sound or video as well. EmbeddingGemma 2, Hindsight's default, does. To use it here, serve it with
[vLLM](https://docs.vllm.ai) and set `openai`, the address of that server, the model's name, and
`HINDSIGHT_API_KB_EMBEDDINGS_MODALITIES=text,image,audio,video`. This is how Hindsight itself reaches a separate server
for that model. The requests were compared with Hindsight's; the real model was not tried. Text Embeddings Inference
1.10.1 does not support EmbeddingGemma 2, audio or video.

## Files in S3, Google Cloud Storage or Azure

Uploaded files are kept in Postgres. Files already there are not moved when you change this.

### S3

Or a compatible store:

```sh
HINDSIGHT_API_FILE_STORAGE_TYPE=s3
HINDSIGHT_API_FILE_STORAGE_S3_BUCKET=my-bucket
HINDSIGHT_API_FILE_STORAGE_S3_REGION=eu-central-1
# only for a store that is not AWS; http:// is allowed
HINDSIGHT_API_FILE_STORAGE_S3_ENDPOINT=https://s3.example.com
HINDSIGHT_API_FILE_STORAGE_S3_ACCESS_KEY_ID=...
HINDSIGHT_API_FILE_STORAGE_S3_SECRET_ACCESS_KEY=...
```

Without the two keys, the server uses the `AWS_...` variables, web identity, or the role of the container or machine, but
not `~/.aws`. Tested with SeaweedFS, not with AWS.

### Google Cloud Storage

From v0.10.0 on.

```sh
HINDSIGHT_API_FILE_STORAGE_TYPE=gcs
HINDSIGHT_API_FILE_STORAGE_GCS_BUCKET=my-bucket
# the content of a service account's key file
HINDSIGHT_API_FILE_STORAGE_GCS_SERVICE_ACCOUNT_KEY='{"type": "service_account", ...}'
```

Without the key, the server uses Google's Application Default Credentials: the file in `GOOGLE_APPLICATION_CREDENTIALS`,
`gcloud auth application-default login`, workload identity, or the service account of the machine. Exports need a
service account, to sign their download links. If its key is not on the machine, Google signs them, and the account needs the role
*Service Account Token Creator* on itself.

### Azure Blob Storage

From v0.10.0 on.

```sh
HINDSIGHT_API_FILE_STORAGE_TYPE=azure
HINDSIGHT_API_FILE_STORAGE_AZURE_CONTAINER=my-container
HINDSIGHT_API_FILE_STORAGE_AZURE_ACCOUNT_NAME=myaccount
HINDSIGHT_API_FILE_STORAGE_AZURE_ACCOUNT_KEY=...
```

Without the key, the server uses the first of these that is set, else the managed identity of the machine:

| Sign-in | Variables |
|---|---|
| Workload identity | `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_FEDERATED_TOKEN_FILE` |
| Client secret | `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_CLIENT_SECRET` |
| Shared access signature | `AZURE_STORAGE_SAS_TOKEN`. Exports fail with it: it cannot sign their download links |

`AZURE_CREDENTIAL_TYPE` chooses one of them. The login of the Azure CLI is not used. An identity needs the role
*Storage Blob Data Contributor*, and *Storage Blob Delegator* for download links.

Google Cloud Storage and Azure were tested against fake servers and Hindsight's own client, not against the live services.

## The database

### A read replica

```sh
HINDSIGHT_API_READ_DATABASE_URL=postgresql://hindsight:...@replica:5432/hindsight
```

The searches of recall, reflect and consolidation then read from the replica; everything else stays on the main database.
`HINDSIGHT_API_READ_DB_POOL_MIN_SIZE` (5) and `..._MAX_SIZE` (100) are the size of its pool.

- A replica that is behind gives older results: a memory just stored can be missing from a recall, and
  consolidation can miss an observation it has just written.
- There is no way back to the main database. While the replica is down, recall answers 500, and a server that is started
  then stops with an error. `/health` looks only at the main database, so watch the replica yourself.

### A password that changes

Some databases want a new password every few minutes. Give the server a command that prints the current one, as a JSON
list of the program and its arguments. No shell reads it. `{host}`, `{port}`, `{user}` and `{database}` are filled in.

```sh
HINDSIGHT_API_DATABASE_URL=postgresql://hindsight@db.example.com:5432/hindsight?sslmode=require
# Amazon RDS and Aurora, IAM
HINDSIGHT_GO_DATABASE_PASSWORD_COMMAND='["aws", "rds", "generate-db-auth-token", "--hostname", "{host}", "--port", "{port}", "--username", "{user}", "--region", "eu-central-1"]'
# Google Cloud SQL, IAM
HINDSIGHT_GO_DATABASE_PASSWORD_COMMAND='["gcloud", "sql", "generate-login-token"]'
# Azure Database for PostgreSQL, Entra ID
HINDSIGHT_GO_DATABASE_PASSWORD_COMMAND='["az", "account", "get-access-token", "--resource-type", "oss-rdbms", "--query", "accessToken", "--output", "tsv"]'
# a file that something else renews
HINDSIGHT_GO_DATABASE_PASSWORD_COMMAND='["cat", "/run/secrets/db-password"]'
```

The command may also print a whole `postgresql://` URL, which then replaces the server, user and database. An answer is
used for one minute, and the command is asked again when the database refuses it. Open connections stay open. The setting
covers the read replica, the worker, migrations and `hindsight-admin`. The command has 30 seconds.

The small image contains no other programs, not even `cat`. Build your own with the program in it, like
[the one with `ffmpeg`](#audio-and-video). The three cloud commands are from the vendors' documentation and were not
tried on the live services.

## Tracing

```sh
HINDSIGHT_API_OTEL_TRACES_ENABLED=true
HINDSIGHT_API_OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318
```

The server and the worker send the spans of Hindsight over OTLP/HTTP: requests, retain, recall, reflect, consolidation and
every model call. **The spans of model calls contain the prompts and the answers**, so send them only where your memories
may go.

## Web UI

The all-in-one image has it. With Compose, add the `ui` profile:

```sh
docker compose --profile ui up -d --wait                  # with your .env
docker compose --profile demo --profile ui up -d --wait   # with the fake LLM
```

It is on http://localhost:9999 (`HINDSIGHT_UI_PORT` changes the port). If the server asks for an API key, set
`HINDSIGHT_CP_DATAPLANE_API_KEY` in `.env`. `HINDSIGHT_CP_ACCESS_KEY` puts a password on the UI.

This is Hindsight's own UI, unchanged, in the version that matches the server's API. Its pages and actions were
compared on this server and on Hindsight 1.3.3 with the same data, and they show the same, except for the features
the port does not have. The UI hides those by itself.

## Require an API key

The API is open by default. On any server others can reach, set:

```sh
HINDSIGHT_API_TENANT_EXTENSION=hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension
HINDSIGHT_API_TENANT_API_KEY=choose-a-long-random-key
```

Then every request to `/v1/...` and `/mcp/...` needs `Authorization: Bearer <key>`; without it the answer is
401. `/health` stays open, so the compose healthcheck keeps working.

`HINDSIGHT_API_MCP_AUTH_TOKEN` is a different, older switch. It protects only `/mcp/`; the HTTP API stays
open.

### A key per user

From v0.11.0 on. With one key everybody sees every bank. To separate people, give each of them a key of their own instead:

```sh
HINDSIGHT_API_TENANT_EXTENSION=hindsight_ext_static_keys_tenant:StaticKeysTenantExtension
HINDSIGHT_API_TENANT_USERS=ada:long-random-key-1,ada:long-random-key-2,bruno:long-random-key-3
```

This is Hindsight's `static-keys-tenant` extension, built in. Each user's memories live in a Postgres schema of their own
(`user_ada`, `user_bruno`), so two users can have banks of the same name and neither sees the other's, over HTTP and MCP.
A user can have several keys.

- **Existing banks stay in the old schema**, `public`, and no user sees them. Export a bank before the change and import it
  with the user's key.
- **Give the server and every separate worker the same settings.** A worker without them leaves the users' work undone.
- The web UI sends one key, so it shows the banks of one user.
- To add or remove a user, change the setting and restart. The schema of a removed user stays in the database.
- User names are not case-sensitive, and `-` counts as `_`. Keys must be ASCII and contain no comma.
  `HINDSIGHT_API_TENANT_SCHEMA_PREFIX` changes `user`.
- The server creates the schemas at its start, or at a user's first request with
  `HINDSIGHT_API_RUN_MIGRATIONS_ON_STARTUP=false`. `hindsight-admin run-db-migration` does all of them at once.

### Rights by tags

From v0.12.0 on. People can also share one bank, where each key reads and writes only some tags. For example, everybody has notes of their own
and all read the team's rules:

```sh
HINDSIGHT_API_TENANT_EXTENSION=hindsight_go_port:KeyRights
HINDSIGHT_API_TENANT_KEYS='[
  {"key": "admin-key"},
  {"key": "dan-key",  "read": ["user:dan", "kind:rule"],  "write": ["user:dan"]},
  {"key": "kate-key", "read": ["user:kate", "kind:rule"], "write": ["user:kate", "kind:rule"]}
]'
```

A key without `read` and `write` has no limits. Keep one for the administrator. A limited key works like this:

- **It reads** what carries at least one of its `read` tags: memories, documents, entities, mental models, pages and directives,
  in lists, recall and reflect alike. Everything else looks as if it did not exist.
- **It writes** an item only when every tag of the item matches `write`, where `topic:*` stands for all tags that begin with
  `topic:`. `"write": []` makes the key read-only.
- **Items without tags are not visible to it**, and it cannot write them, so every item it stores needs a tag. Directives
  without tags still apply to everybody.
- **The whole bank is closed to it:** statistics, the lists of operations, the audit log and the log of model requests, webhooks,
  aliases, configuration changes, export, import, clone, clearing and deleting. The answer is 403. It still sees the bank's name and
  configuration, and the names of all banks.
- **Knowledge banks and coding-agent sessions are closed to it** too.

The rights are the same in every bank, over HTTP and MCP. To change them, change the setting and restart.

For rules that a list of keys cannot say, write [a plugin](plugins.md). This setting belongs to the port. Hindsight has the same rules, but a server there needs a Python class of its own for them. If you go
back to Hindsight with this setting, it does not start, so nobody gets in without limits by accident.

### Sign in with Supabase

From v0.11.0 on. If your application already has users in [Supabase](https://supabase.com) Auth, they can use Hindsight with the token they
have:

```sh
HINDSIGHT_API_TENANT_EXTENSION=hindsight_ext_supabase_tenant:SupabaseTenantExtension
HINDSIGHT_API_TENANT_SUPABASE_URL=https://your-project.supabase.co
```

This is Hindsight's `supabase-tenant` extension, built in. A client sends the user's token as `Authorization: Bearer …`,
and each user gets a Postgres schema of their own at the first request (`user_` and the user's id). What is said above about
[existing banks and separate workers](#a-key-per-user) holds here too.

- Tokens are checked in the server with the project's public keys. **Projects with the older HS256 signing** have none: set
  `HINDSIGHT_API_TENANT_SUPABASE_SERVICE_KEY` to the `service_role` key, and the server asks Supabase about every request.
- If Supabase cannot be reached at the start and there is no service key, the server does not start.
- The start checks the schema of every user, about 20 ms each. With thousands of users set
  `HINDSIGHT_API_RUN_MIGRATIONS_ON_STARTUP=false` and run `hindsight-admin run-db-migration` after an update.

### Your own sign-in or checks

Company sign-in, quotas, rules of your own: write them in Go and [compile them into the server](plugins.md).

## Keep secrets out of memories

A bank can remove keys, card numbers and similar from what it is given, or refuse the item. It is off until you set it
for the bank:

```sh
curl -X PATCH http://localhost:8888/v1/default/banks/my-agent/config -H 'Content-Type: application/json' \
  -d '{"updates": {"memory_defense": {"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact"}]}}}'
```

`redact` writes `[REDACTED:openai_key]` in place of the value, `block` refuses the item. `"exclude": ["credit_card"]` in the
rule leaves one kind alone. It finds known patterns only, the same ones as in Hindsight.

## Connect an agent over MCP

The server speaks MCP over streamable HTTP on its own port:

| Endpoint | Tools | Bank |
|---|---|---|
| `http://localhost:8888/mcp/{bank_id}/` | 41 | fixed by the URL; use this for one agent |
| `http://localhost:8888/mcp/` | 54, 10 of them for knowledge banks | the tool's `bank_id` argument, else the `X-Bank-Id` header, else the bank `default` |
| `http://localhost:8888/mcp/kb/{bank_id}/` | 8 | one knowledge bank, fixed by the URL |

A bank is one agent's or one user's memory. The first retain into a bank creates it.

**Claude Code:**

```sh
claude mcp add --transport http hindsight http://localhost:8888/mcp/my-agent/
# with an API key:
claude mcp add --transport http hindsight http://localhost:8888/mcp/my-agent/ \
  --header "Authorization: Bearer YOUR_KEY"
```

`claude mcp get hindsight` should report `Connected`. If the server needs a key and none is sent, Claude Code
tries OAuth instead and reports `Dynamic Client Registration rejected (HTTP 404)`.

**Clients that read an `mcpServers` file with HTTP servers.** This is the `.mcp.json` that Claude Code writes.
Other clients, such as Cursor, use the same `url`, but their file and key names vary (not tested here):

```json
{
  "mcpServers": {
    "hindsight": {
      "type": "http",
      "url": "http://localhost:8888/mcp/my-agent/",
      "headers": { "Authorization": "Bearer YOUR_KEY" }
    }
  }
}
```

Leave out `headers` when the server has no key.

**Claude Desktop and other clients that start only local (stdio) servers.** Bridge with
[`mcp-remote`](https://github.com/punkpeye/mcp-remote) (needs Node.js). The bridge was tested with
`initialize` and `tools/list`; Claude Desktop itself was not:

```json
{
  "mcpServers": {
    "hindsight": {
      "command": "npx",
      "args": ["-y", "mcp-remote", "http://localhost:8888/mcp/my-agent/",
               "--header", "Authorization:${AUTH_HEADER}"],
      "env": { "AUTH_HEADER": "Bearer YOUR_KEY" }
    }
  }
}
```

Leave out the `--header` pair and `env` when the server has no key.

The tools an agent uses most:
- `retain`: store something to remember. It returns at once and is processed in the background, so a
  `recall` right after may not see it for a few seconds. `sync_retain` waits until it is stored.
- `recall`: search memories for a query.
- `reflect`: answer a question from memory with the chat model.

The other tools manage banks, mental models, directives, documents and pages.

## Use the official SDKs

The HTTP API is the original's, so the official clients work unchanged. The base URL is the server root,
without `/v1`. These were run against v0.1.0: retain, recall and reflect, with and without an API key. The
Go client's test suite and one Rust test pass against the server too.

Python, `pip install hindsight-client` (1.3.2 tested):

```python
from hindsight_client import Hindsight

client = Hindsight(base_url="http://localhost:8888", api_key=None)  # or api_key="YOUR_KEY"
client.retain(bank_id="my-agent", content="The user prefers short answers and lives in Lisbon.")
print([r.text for r in client.recall(bank_id="my-agent", query="Where does the user live?").results])
print(client.reflect(bank_id="my-agent", query="How should I answer this user?").text)
client.close()
```

TypeScript, `npm install @vectorize-io/hindsight-client` (1.3.2 tested):

```js
import { HindsightClient } from '@vectorize-io/hindsight-client';

const client = new HindsightClient({ baseUrl: 'http://localhost:8888' }); // apiKey: 'YOUR_KEY'
await client.retain('my-agent', 'The user works on a Rust compiler.');
console.log((await client.recall('my-agent', 'What does the user work on?')).results.map((r) => r.text));
console.log((await client.reflect('my-agent', 'What does the user do?')).text);
```

For everything else, see the [Hindsight documentation](https://github.com/hindsightai/hindsight). What the port does not
have is in the README's [Differences from Hindsight](../README.md#differences-from-hindsight).

## Run it

**Data.** With compose, everything is in the Postgres volume `pgdata`. `docker compose down` keeps it;
`docker compose down -v` deletes it. With the binary, everything is in the database you point it at.

**Backup and restore.** Either use `pg_dump`. With compose:

```sh
docker compose exec -T db pg_dump -U hindsight -Fc hindsight > hindsight.dump
# restore into an empty volume:
docker compose down -v && docker compose up -d --wait db
docker compose exec -T db pg_restore -U hindsight -d hindsight --clean --if-exists < hindsight.dump
docker compose up -d --wait
```

Or use `hindsight-admin backup FILE.zip` and `hindsight-admin restore FILE.zip`, with
`HINDSIGHT_API_DATABASE_URL` set. Their files are interchangeable with the Python original's.

**Other maintenance.** Run these with the server's settings (`docker compose exec hindsight hindsight-admin …`),
after a backup:

- `hindsight-admin rename-bank --from OLD --to NEW` gives a bank another id and keeps everything in it. Stop the
  clients of the bank first. `--dry-run` shows what would move.
- `hindsight-admin repair-bank --all` rebuilds missing vector indexes and removes observations whose source memory is
  gone. `--dry-run` only reports.
- `hindsight-admin reembed --schema public` moves the stored vectors to another embedding model. Run it with the
  **new** model's `HINDSIGHT_API_EMBEDDINGS_*` settings (`docker compose exec -e NAME=VALUE …`) while
  the server still runs with the old ones. Then restart the server with the new settings and run
  `hindsight-admin reembed --schema public --finish`. Between the two, the database refuses new vectors from a
  server on the old model. If the command is interrupted, run it again.
- `hindsight-admin run-db-migration` applies the schema changes that the server otherwise applies at startup.

**Upgrade.** The compose file runs the `latest` image unless `HINDSIGHT_VERSION` is set in `.env`. To control
upgrades, pin a version (`HINDSIGHT_VERSION=0.13.0`). Then back up, change the version, and run
`docker compose pull && docker compose up -d --wait`. The server applies schema changes at startup. Release
notes are on the [Releases](https://github.com/nkopylov/hindsight-go-port/releases) page.

From 0.2.x to 0.3.x, take the `pg_dump` above first. 0.3.x migrates the schema to Hindsight 1.3.3 at startup, and
0.2.x refuses the migrated schema: the way back is the dump restored into an empty volume with 0.2.x
([release notes](releases/v0.3.0.md#upgrade)).

From 0.1.0 to 0.1.1, also download the new `docker-compose.yml`: the 0.1.1 image has no shell, so the old
file's `wget` healthchecks fail, and the demo fake LLM moved to its own image.

**Resources.** The server takes about 95 MB after the start and 140 MB under load ([measurements](benchmarks.md)); models
inside the server add about 0.6 GB. Large files need more for a while: see [Knowledge banks](#knowledge-banks).

**Health.** `GET /health` returns `{"status":"healthy","database":"connected",...}`.

## What is different from Hindsight

The port serves the same API but leaves out some features, such as non-Postgres backends. The short list is in the README's
[Differences from Hindsight](../README.md#differences-from-hindsight), and every behaviour difference is in
[`deviations.md`](deviations.md). If you find a difference that is not listed there, open an issue with the
"Differs from Hindsight" template.
