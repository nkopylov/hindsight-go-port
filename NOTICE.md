# Third-party notices

## Hindsight

This project is a port of Hindsight (https://github.com/hindsightai/hindsight),
`hindsight-api-slim` 1.3.3, commit b4d4232574d8c9065118b011e4aab92bb3ea6131.
LLM prompts, schema and API contract are taken from it unchanged.

Copyright (c) 2025 Vectorize AI, Inc. Licensed under the MIT License
(full text in `LICENSE` and in `reference/LICENSE`).

## text2date

`internal/text2date` is a Go port of text2date 0.1.3 (https://github.com/hindsightai/text2date) and ships its
model weights (hs-date-1) and holiday table unchanged. Copyright (c) 2026 Vectorize AI, Inc. Licensed under the
MIT License (full text in `third_party/text2date/LICENSE`).

## Local models

The server downloads `BAAI/bge-small-en-v1.5` (https://huggingface.co/BAAI/bge-small-en-v1.5) and
`hindsight-ai/hs-rerank-1` (https://huggingface.co/hindsight-ai/hs-rerank-1), both under the MIT License; this
repository does not contain their weights. `testdata/localmodels/tiny-bert` and `tiny-modernbert` have random weights
and a small cut of the two models' tokenizer files.

## All-in-one image

`ghcr.io/nkopylov/hindsight-go-port-allinone` also contains, unchanged:

- Hindsight's web UI (`hindsight-control-plane` 1.3.3, from Hindsight's own image, without the unused `sharp`
  library). Copyright (c) 2025 Vectorize AI, Inc. MIT License, the text in `LICENSE`.
- pg0 0.18.1 (https://github.com/vectorize-io/pg0), MIT License. It carries PostgreSQL 18.7 (PostgreSQL License) and
  pgvector 0.8.5 (PostgreSQL License), and unpacks them with their notices to `~/.pg0/installation/`.
- Node.js 24 (license in `/usr/share/doc/node/LICENSE`) and Debian packages (licenses in `/usr/share/doc/`).

## LoCoMo

`corpus/locomo/` and `corpus/queries/locomo.yaml` contain a slice of the LoCoMo dataset
(https://github.com/snap-research/locomo): the sample conversation shipped as
`hindsight-api-slim/tests/fixtures/locomo_conversation_sample.json`, sessions 1–6 and the qa items
answerable from them. Changes: each session's turns are joined as `Speaker: text` lines into one
document dated by the session's date; image fields are dropped; qa questions become recall queries.

LoCoMo is by Maharana et al., "Evaluating Very Long-Term Conversational Memory of LLM Agents" (2024),
licensed under CC BY-NC 4.0 (https://creativecommons.org/licenses/by-nc/4.0/). Non-commercial use only.
