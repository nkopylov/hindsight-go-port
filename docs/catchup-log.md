# Catch-up log

One section per catch-up cycle (`docs/catchup.md`, step 2 and step 8).

## v1.3.0..47831d5, 2026-12-15 (rehearsal, P6.20)

A triage rehearsal on a real range. Nothing was ported. `47831d5` is upstream `main`, not a release: no tag
follows `v1.3.0`. The prod Python, the Go rollback target and every gate stay at 1.3.0. A real cycle starts
from the next release and repeats this triage on the full range.

Input: `go run ./tools/upstreamdiff --from v1.3.0 --to 47831d5 --out out/p6/upstream`. 23 commits (8 port,
14 defer, 1 skip proposed), 12 server files +333/−118, 0 unknown files, 0 alembic revisions (head stays
`kbtok1a2b3c4`), 2 prompts with changed pin text, 1 openapi operation, 1 new config key, 14 Hermes plugin files.

### Decisions

| Commit | Subject | Proposal | Decision | Why, and the consequence |
|---|---|---|---|---|
| `966089d23` | hermes: recall_max_tokens_mode=split | defer | defer | familyclaw runs plugin 1.2.4 (D-R9) |
| `2a6131085` | hermes: small fixes from issue triage | defer | defer | plugin |
| `4bf1fdaa0` | mcp: `search_knowledge_bank` enable_reranking | defer | skip | the tool belongs to knowledge banks (D9) |
| `ab6304542` | hermes: dated recall lines, strip patterns, session_context | defer | defer | plugin |
| `ada0d95ba` | admin test; local-ml warning names `rrf` instead of `none` | port | skip | the warning is about local models, which Go does not have (D9); Go prints no such warning |
| `0d4c55773` | hermes: mirror_builtin_memory | defer | defer | plugin |
| `e20ee1eef` | hermes: pre-compress checkpoint (API v2) | defer | defer | plugin |
| `2a06f0558` | hermes: label turns of another agent | defer | defer | plugin |
| `bfd9c57a3` | hermes: page tools | defer | defer | plugin; Go already serves the pages routes (P5.20) |
| `7b027d5b0` | hermes: per-chat settings | defer | defer | plugin |
| `bd816192f` | hermes: store corrections | defer | defer | plugin |
| `c494ba4d2` | dry-run ignores the deprecated `agent_name` | port | port | `POST …/memories/dry-run-extract` is implemented (`docs/routes.tsv`); the response for a request with `agent_name` changes, so the dry-run corpus cases that send it are re-recorded |
| `61c01ecbe` | pg0: an instance already running is used | port | port | Go owns pg0 in the go-only topology (DF-DV-38); low risk, startup path only |
| `6636f4f8a` | docstring of `list_banks_by_write` | port | skip | a comment, no behaviour |
| `40d0a89f7` | retain: neighbouring chunks as context, `RETAIN_CHUNK_CONTEXT_TOKENS` | port | port | prod path; the new setting defaults to 0, where the user message is byte-identical (the new sections are empty), so cassettes do not change; the prompt lock still needs the new strings (`extract.py --check`), and a case with the setting on |
| `e5f2b5e16` | llm: OpenRouter attribution headers | port | port | prod calls OpenRouter (17-prod-facts); only request headers change |
| `27cf37f56` | hermes: relayed pages are not own experience | defer | defer | plugin |
| `00c9d19e2` | retain: a task order is a decision, not a preference | port | port | prompt change on the prod path (`retain/concise_guidelines`): new lock and goldens, and every retain cassette of phases 2, 4 and 5 is re-recorded (D13 budget); defer it and the family server keeps storing task orders as preferences, which upstream measured as 43/45 against 45/45 retain evals |
| `151ed2f10` | hermes: unsent retains kept on disk | defer | defer | plugin |
| `5184b14b5` | pages: rename onto a taken name answers 409 | port | port | pages are ported (P5.20) and Go follows 1.3.0, which answers 500 |
| `bc2e5ff2e` | hermes: first message recalls its own memories | defer | defer | plugin |
| `720ba3454` | knowledge: PyAV 19 | skip | skip | D9 |
| `0aca9f80e` | hermes v2.0.0 release | defer | defer | plugin; if familyclaw moves to 2.0.0, compare the routes it calls with `docs/routes.tsv` first |

Summary: port 6, defer 13, skip 4. Migrations: none. Prompt changes: 2 on the prod path, both port; one is
inert at the default setting. Estimated port effort, if this range shipped as a release: about 2.5 agent-days,
most of it the re-recording that `00c9d19e2` forces.

### Overlay rehearsal

The same session rehearsed the migration overlay on the last real revisions, `v1.2.1..v1.3.0`
(`go run ./tools/schemagate -rehearse-overlay v1.2.1..v1.3.0`, files in `testdata/schema/rehearsal-1.2.1/`):
the three knowledge-bank revisions written as SQL bring a v1.2.1 schema to a dump equal to the one 1.3.0
creates. Report: `docs/reports/phase-6/P6.20.md`.

Agent-days: 0.25 (triage). New deviation rows: none.
