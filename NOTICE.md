# Third-party notices

## Hindsight

This project is a port of Hindsight (https://github.com/hindsightai/hindsight),
`hindsight-api-slim` 1.3.0, commit 47831d5c39010a5c30e9ac2aa16145f7048e930f.
LLM prompts, schema and API contract are taken from it unchanged.

Copyright (c) 2025 Vectorize AI, Inc. Licensed under the MIT License
(full text in `LICENSE` and in `reference/LICENSE`).

## text2date

`internal/text2date` is a Go port of text2date 0.1.3 (https://github.com/hindsightai/text2date) and ships its
model weights (hs-date-1) and holiday table unchanged. Copyright (c) 2026 Vectorize AI, Inc. Licensed under the
MIT License (full text in `third_party/text2date/LICENSE`).

## LoCoMo

`corpus/locomo/` and `corpus/queries/locomo.yaml` contain a slice of the LoCoMo dataset
(https://github.com/snap-research/locomo): the sample conversation shipped as
`hindsight-api-slim/tests/fixtures/locomo_conversation_sample.json`, sessions 1–6 and the qa items
answerable from them. Changes: each session's turns are joined as `Speaker: text` lines into one
document dated by the session's date; image fields are dropped; qa questions become recall queries.

LoCoMo is by Maharana et al., "Evaluating Very Long-Term Conversational Memory of LLM Agents" (2024),
licensed under CC BY-NC 4.0 (https://creativecommons.org/licenses/by-nc/4.0/). Non-commercial use only.
