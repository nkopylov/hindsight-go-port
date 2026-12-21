# Drift map: Go unchanged against Python 1.3.3

**Result:** with the Go code of `sync/1.3.3` (`4042e579`) and the reference moved to v1.3.3, every
failing check maps to a 1.3.3 commit that `docs/catchup-log.md` (section `v1.3.0..v1.3.3`) triages as
port. No failure is unmapped. Two H6 findings are mapped to their likely commit, and the lane confirms them. The drift map moved one commit from skip to port: `691880e5f`
now goes to L3. Two harness inputs block whole gates until stage 1 and 1b:

- `hsdump` does not know the three session tables.
- The recordings miss on the new prompts.

Stage 0, plan `docs/plan/catchup-1.3.3.md`, 2026-12-18.

## How it was measured

- Python: `.venv-ref` from `scripts/harness/setup-ref.sh` at 1.3.3, with the prod freeze plus
  `harness/ref/requirements-added.txt` and fastmcp 4.2.6. Reference patches 01–10 are applied.
- Go: binaries built from `origin/sync/1.3.3` before this stage (`HS_BIN_DIR`, `--go-bin`). With the regenerated
  prompts, the Go tree in this branch panics at init (see "Go at init" below), so in-tree `go test` runs
  also used a scratch tree. It holds this branch plus the two prompt files Go 1.3.0 embeds:
  `reflect/mm_refresh_context_delta.txt` and the old `retain/user_message.txt`. That tree was not committed.
- There were no LLM calls. Replays use the existing recordings, and nothing was re-recorded.
- Time box: 45 min per gate. phase2-replay and phase4-replay hit it and are reported on the scenarios they
  reached. The other gates finished inside it.

## Per lane

Cases count what each check reports: failing subtests, differing requests or calls, and missing scenarios.

| Lane | Failing checks | Cases | Commits |
|---|---|---|---|
| L1 retain | go test (init panic, prompts/retain, oracle seeds), test-oracle `pyfmt/Escape`, gate-config, httpdiff/specdiff (config keys), phase2-replay, H6 | 12 packages panic at init; 117 retain goldens; 36 oracle seeds; 1 startup message; 1 new config key; 66 of 72 phase2 scenarios miss on the first retain chat; 3 H6 append scenarios break `links_semantic_self_once` | `cda8717ea`, `40d0a89f7`, `919d6ff35`, `2c4fa7689`, `8c67c156b`, `89c47b2c5`, `dcfd4b767` |
| L2 consolidation | go test (consolidation, prompts/consolidation, llm/mock, oracle seeds), test-oracle `graphview` assemble, httpdiff graph | 4 tests and `mock.call` 2; 40 consolidation goldens; 9147 of 20000 assemble cases; 12 graph requests | `8120aa7d8`, `e88bb71c0`, `fb48894f1`, `d7ed512f1`, `fd955188b`, `3056f383e` |
| L3 recall | gate-config `TestOracleZone`, httpdiff memories list, mcpdiff recall `proof_count`, p3 G3-B, H6 | 1; 2; 3 per mode; recall SQL generator stops; H6 L01 recall ties | `8a4563fde`, `dbc78b46d`, `24ceb27dc`, `691880e5f` |
| L4 reflect, MM, pages | go test (init panic, prompts/reflect, delta, preview, toolschema, reflect), mcpdiff reflect and pages, G5.3, G5.4 | init panic; 145 reflect goldens; tool-schema variants; 2 preview goldens; 11 + 3 calls per mode; G5.3 23 of 23 and G5.4 17 of 17 scenarios miss | `705c34aa0`, `111c24e53`, `cb97c9ebc`, `3f0792309`, `e06ec7614`, `a70a6b22d`, `939cb51cc` |
| L5 API and platform | gate-config, go test (admin, config, specdiff, oracle seeds), httpdiff, specdiff, http-hs, auth, mcpdiff | 3 config tests; `admin`, `config`, `specdiff` 1 test each and 5 oracle seeds; about 145 requests; 98 spec violations; 25 MCP calls per mode | `8d2fd7d0b`, `75e6af0c0`, `8c3486b26`, `651d57f60`, `f913d3434`, `f8ce494de`, `2536b1ac7`, `91525810c`, `fd1d0a5c6`, `b4d423257` |
| L6 sessions | gate-config (new keys), httpdiff, http-hs, auth (bank config, template schema, `features.sessions`) | 5 config keys in every bank-config response (147 of 300 in `banks2`) | `40a2d6948` |
| S1 migrations and harness | schemagate G1.3, p3 G3-K, every pair gate that dumps a 1.3.3 database (mcpdiff multi, phase2-replay, H6) | 35 of 42 schemagate checks; Go refuses the 1.3.3 schema; `hsdump` stops on `session_moments`, `session_turns`, `sessions` | the 8 migrations, `157ad86da` |

Unmapped failures: none. Mapped to a likely commit, to be confirmed in the lane: the two H6 findings.

## Per check

### `go test ./...`

In this branch: 22 packages fail. 12 of them panic at init, because Go embeds prompt files the new lock no
longer has:

- `prompts: reflect/mm_refresh_context_delta is not embedded`: `705c34aa0`, L4.
- `retain prompts: fragment format: KeyError: 'chunk_place'`: `user_message` has new slots, from `cda8717ea` and
  `40d0a89f7`, L1.

The packages are `cmd/hindsight-api`, `cmd/hsrun`, `httpapi/binding`, `httpapi/handlers`, `mentalmodels/refresh`,
`prompts/preview`, `prompts/reflect`, `prompts/retain`, `reflect`, `retain/drivertest`, `retain/extract` and `worker`.

In the scratch tree (old prompt files restored): 114 packages pass. These tests fail:

| Test | Cases | Commit | Lane |
|---|---|---|---|
| `admin` TestOracleStripBinaryCopyFields | `admin.cli._strip_binary_copy_fields` is gone | `8c3486b26` | L5 |
| `config` TestAllOperationTypesHaveSlotReservationConfig | op type `delete_documents` | `75e6af0c0` | L5 |
| `consolidation` TestDedupPromptContractRequestsJSONNotKeyValue | dedup prompt | `e88bb71c0`, `fb48894f1` | L2 |
| `consolidation` TestCallWithOneReaskAsksOnceWithTheErrors | `KeyError: 'why'` | `d7ed512f1` | L2 |
| `llm/mock` TestGolden | `mock.call` 2: `_DedupDecision` key order | `e88bb71c0` | L2 |
| `prompts/consolidation` TestValidateReplyErrors, TestReaskListsTenErrors | reask text | `d7ed512f1` | L2 |
| `prompts/retain` TestGolden | `retain.extraction_prompt` 95, `retain.chunk_parts` 21, `retain.shape_repair` 1 | `919d6ff35`, `40d0a89f7`, `cda8717ea` | L1 |
| `prompts/reflect` TestGolden | `reflect.system_for_tools` 86, `done_request` 16, `agent_user` 16, `final_system` 11, `final_prompt` 6, `structured_output` 4, `reduce_prompt` 3, `mm_refresh_context` 2, `length_rewrite` 1; `consolidation.batch` 20, `.input` 9, `.reask` 6, `.system` 5 | `111c24e53`, `cb97c9ebc`, `705c34aa0` (L4); consolidation rows `d7ed512f1`, `e88bb71c0`, `2c4fa7689` | L4, L2 |
| `prompts/delta` TestGoldenSystemPrompts | system prompt 13830 vs 13419 bytes | `3f0792309` | L4 |
| `prompts/preview` TestConsolidationGolden, TestReflectGolden | preview text | as above | L2, L4 |
| `llm/toolschema` TestGoldenReflectTools | reflect tool variants | `111c24e53` | L4 |
| `reflect` TestAnswerStep | `KeyError: 'question'` | `cb97c9ebc` | L4 |
| `harness/specdiff` TestOpenRowsMatchReference | `MemoryUnitResponse`, `MemoryUnitSourceMemory` are now `OpenRowModel` | `91525810c` | L5 |
| `harness/oracle` TestSeeds | `pyfmt.escape_for_prompt` 26 (`2c4fa7689`, L1); `admin.strip_binary_copy_fields` 5 (`8c3486b26`, L5); `retain.causal_links` 3 (`dcfd4b767`, L1); `extract.assemble` 3, `extract.parse_facts` 2 (`919d6ff35`, L1); `render.call` 1 and `consolidation.render_batch` 1 (`2c4fa7689`, L1); `reflectp.system_for_tools` 1 (`111c24e53`, L4); `consolidation.latest_time` 1 (`fd955188b`, L2); `consolidation.build_observations_for_llm` 1 (`3056f383e`, L2) | | |
| `prompts` TestEmbeddedFilesMatchLock | only in the scratch tree (the two restored files) | none | — |

`TestPoolAnswers` timed out once in this branch under load and passed in the scratch tree. It is not drift.

### `make test-oracle ORACLE_N=2000`

| Target | Cases | Commit | Lane |
|---|---|---|---|
| `pyfmt` TestOracle/Escape | `prompt_utils.escape_for_prompt` is gone (AttributeError) | `2c4fa7689` | L1 |
| `graphview` TestOracleAssemble | 9147 of 20000 cases: node and edge entity names now come only from sources inside the observation's scope | `8120aa7d8` | L2 |

`pyjson`, `pyre`, `pyiso`, `tokenizer` and `tags` pass.

### `make gate-config`

| Test | Cases | Commit | Lane |
|---|---|---|---|
| TestOracleProfiles, TestOracleRerankerMembers, TestOracleRandomEnv | `*_llm_model` default `gpt-6-luna` (Go `gpt-5-nano`) | `8d2fd7d0b` | L5 |
| TestOracleStartupErrors | `RETAIN_MAX_COMPLETION_TOKENS` message compares in tokens (`3000 chars ≈ 750 tokens`) | `89c47b2c5` | L1 |
| TestOracleFacts, TestOracleUpdates, TestOracleBatch (679 differences in 200 cases) | new bank keys `session_thoughts`, `session_document`, `session_index_tool_output`, `session_drop_saved_turns` (L6, `40a2d6948`) and `retain_chunking` (L1, `8c67c156b`) | | L6, L1 |
| TestAllOperationTypesHaveSlotReservationConfig | `delete_documents` | `75e6af0c0` | L5 |
| TestOracleZone | `zone_valid("Europe")` raises `IsADirectoryError`: `tzdata`, now installed as a `text2date` dependency, is read before the system zoneinfo | `8a4563fde` | L3 |

### httpdiff corpora (`gate-http`)

The 13 corpora have 1440 requests; 310 differ. `banks`, `entities`, `stats`, `flagoff` and `preview` pass. The
422 messages are equal in every corpus.

| Difference | Requests | Commit | Lane |
|---|---|---|---|
| `features.sessions` in `/version`; `api_version`/`version` 1.3.3 in `/version`, `/health/live` | 14 | `40a2d6948`, `b4d423257` | L6, L5 |
| `/openapi.json` bytes | 5 | many (36 changed operations) | L5 |
| bank config: 5 new keys in GET, PATCH and DELETE `/config` | 148 | `40a2d6948`, `8c67c156b` | L6, L1 |
| `/v1/bank-template-schema`: the same 5 properties | 2 | `40a2d6948`, `8c67c156b` | L6, L1 |
| operation status `started_at` | 20 | `651d57f60` | L5 |
| document list `next_cursor` | 41 | `f913d3434` | L5 |
| memory list `q=%` and `q=_` match literally | 2 | `dbc78b46d` | L3 |
| graph `entities` / `entityName` | 12 | `8120aa7d8` | L2 |
| llm-requests list: `input` is a preview object; tie order among equal `started_at` changes with the new query | 55 | `f8ce494de` | L5 |
| llm-requests stats: `duration_ms`, `errors` per bucket and series | 10 | `2536b1ac7` | L5 |

### specdiff (`gate-spec`)

There are 98 violations out of 2456 checked observations, and 0 route-table violations. Every violation is a 1.3.3 field
that is missing from the 1.3.0 spec:

| Violation | Count | Commit | Lane |
|---|---|---|---|
| `next_cursor` (ListDocumentsResponse) | 41 | `f913d3434` | L5 |
| `started_at` (OperationStatusResponse) | 20 | `651d57f60` | L5 |
| `duration_ms`, `errors` (LLMRequestStatsBucket, LLMRequestSeriesSums) | 30 | `2536b1ac7` | L5 |
| `features.sessions` (FeaturesInfo) | 7 | `40a2d6948` | L6 |

### `gate-http-hs`, `gate-auth`

- `/hs`: 5 of 11 requests differ. The causes are the version fields, `features.sessions`, the bank-config keys and `/openapi.json`.
- `auth`: 44 of 403 requests differ. The causes are the same five rows plus operation `started_at`.

The 422 messages are equal in both (106 of 106 in `auth`).

### mcpdiff (G5.8), profiles `default` and `audit`

Each mode makes 301 calls, and 43 differ per mode. Both profiles show the same differences:

| Difference | Calls | Commit | Lane |
|---|---|---|---|
| reflect `abstained` (and prompt token counts) | 11 | `111c24e53` | L4 |
| recall `contexts` once per response, `context_ref` per fact | 11 + 3 | `fd1d0a5c6` | L5 |
| recall and reflect `proof_count` | 4 | `24ceb27dc` | L3 |
| `search_pages` `scores` | 3 | `e06ec7614` | L4 |
| `get_operation` / `list_operations` `started_at`, `completed_at` | 9 | `651d57f60` | L5 |
| `list_documents` `next_cursor` | 2 | `f913d3434` | L5 |

The multi mode then stops at the dump: `hsdump: table "session_moments" is not listed in tables.yaml` (S1).

### Schema G1.3 (`tools/schemagate -matrix full`)

7 checks pass and 35 fail, as expected before stage 1:

- (a), (b): the dumps differ, and the reference runs 8 × `Running upgrade` on the port's database.
- (c): `internal/db/schema` tests.
- (e): concurrent start. Go refuses revision `987888d4c7fa` ("1.3.0 does not know").

(f), (g) and (h) pass.

After stage 1 (`docs/catchup-log.md`, "Stage 1: schema"): 42 of 42, and the S1 row is green. G3-K passes, the
overlay rehearsal `v1.3.0..v1.3.3` passes 6 of 6, and `hsdump` lists the three session tables.

### p3 public gate

| Gate | Result | Cause | Lane |
|---|---|---|---|
| G3-A | fail | `TestOracleConsolidationRecall` needs the `public-noindex` snapshot | 1b |
| G3-B | fail | `gen_recall_sql.py` meets a new statement: the semantic seed query now wraps the ANN scan and applies the floor outside it | L3 (`691880e5f`) |
| G3-D E1–E5b, G3-E | fail | no `public-noindex` snapshot. Building one replays the phase-0 recordings through Python 1.3.3, and those miss on the new prompts | 1b |
| G3-K | fail | Go refuses the 1.3.3 schema | S1 |
| G3-I | not measured | the scratch tree has no `bin/golangci-lint`; lint runs on the branch itself | — |
| G3-C, F, G, H, J | pass | | |

Recall goldens and `recall-compare` read the same snapshot. They wait for stage 1b (plan: "recall goldens
(`proof_count` is in every result)").

### Replay gates

Each replay gate stops a run at its first miss, so the counts below show which scenarios miss, not how
many requests do. All of these miss on Python's side, because the prompts changed. Stage 1b re-records them.

| Gate | Measured | Result | Lane |
|---|---|---|---|
| phase2-replay | 72 of 112 scenarios (stopped at the 45 min box) | 66 miss on the first retain chat request; the other 6 fail only at the dump (session tables) | L1 (S1 for the dump) |
| phase4-replay | 18 of 84 scenarios (stopped at the 45 min box) | 15 miss on the first chat request; Q09, Q10 and Q11b replay on Python and fail only at the Go dump | L1, L5 (S1 for the dump) |
| phase5a G5.3 | 23 of 23 scenarios | every Python replay misses on its first reflect chat request (`hsreplay: replay_miss`) | L4 |
| phase5b G5.4 | 17 of 17 scenarios | every Python replay misses on refresh chat requests (2 or 3 per scenario); `refresh-coverage` cannot run without them | L4 |

During these runs, the scratch tree listed the three session tables in `harness/dump/tables.yaml`, so the Python
dumps worked. The Go dumps then failed with `table "session_moments" from tables.yaml is missing in the schema`.
The policy file has to match both schemas, so the entries land with the stage 1 migrations, when Go's schema
has the tables too.

### H6 determinism

`scripts/harness/h6-repeat.sh --runs 10 --jobs 6` on exact-mock (Python against itself, 31 scenarios, 1395 pairs a
pass) ran twice in the scratch tree. That tree also listed the session tables in `tables.yaml`. A first attempt in
this branch stopped every run at the dump (`session_moments` not listed), which gives the S1 row above. The two
passes agree:

| | Pass 1 | Pass 2 |
|---|---|---|
| scenarios with 45 of 45 identical pairs | 27 | 27 |
| replay misses | 0 | 0 |
| failed runs | 30 | 30 |

- `S15a-append`, `S21e-append-json-array` and `S30-hermes-prod-path` fail every run on the invariant
  `links_semantic_self_once`. Embedded world facts of an append get no semantic self-link (8 rows in S15a); the
  1.3.0 rule in `harness/sql/invariants/links_semantic_self_once.sql` expects one. The likely cause is `dcfd4b767`
  (L1), which writes temporal, semantic and causal links in one insert. The L1 port confirms it and updates the
  invariant.
- `L01-locomo-sessions-1-6`: 1 of 45 pairs identical in pass 1, 0 in pass 2. Only recall steps `28-locomo-q031`
  and `29-locomo-q033` differ: equal facts from two neighbouring chunks of one session (`session~5F3_0` and
  `_1`, `~5F4_0` and `_1`) swap places, because the order falls through to the random id. This is new in 1.3.3.
  The likely source is the neighbouring-chunk context (`40d0a89f7`, L1), which makes the mock extract the same
  fact from both chunks. It needs a tie rule (a reference patch or an hsdump response rule) before stage 1b
  records recall goldens. The tie rule belongs to L3.

So H6 is not green on 1.3.3. The other 27 scenarios are deterministic in both passes.

## Passed unchanged

- `go test`: 114 packages in the scratch tree, among them `retain/links`, `recall`, `store/pg`,
  `pyfmt` unit tests, `httpapi/binding` TestGolden422 and `tools/*`.
- test-oracle: `pyjson`, `pyre`, `pyiso`, `tokenizer`, `tags`.
- gate-config: the `prod-17`, `systest-stub`, `exact`, `exact-mock` and `p1-ref` profiles (588 fields each).
- httpdiff: `banks`, `entities`, `stats`, `flagoff`, `preview`. The 422 messages are equal everywhere.
- specdiff: 0 route-table violations.
- schemagate (f), (g), (h); p3 G3-C, F, G, H, J.
- `go run ./tools/devcheck`, `go run ./tools/funcscan --check`, `tools/prompts/extract.py --check`,
  `tools/prompts/render_goldens.py --check` (after this stage's updates).

## Harness work the gates need (not Go behaviour)

- `harness/dump/tables.yaml`: add policies for `sessions`, `session_turns` and `session_moments` (stage 1).
  Until then, every pair gate that dumps a 1.3.3 database stops at the dump.
- Recordings and snapshots: retain chat requests miss on the first call of every scenario, and exact-mock
  embeddings miss where retain now embeds other text. These are stage 1b.
- `tools/pyoracle`: the bindings for removed or renamed functions (`escape_for_prompt`,
  `_strip_binary_copy_fields`, `_write_causal_links_batch`, `_latest_time`, the `_lenient_parse` copy) and
  `gen_recall_sql.py` change with their lanes.
- `harness/sql/invariants/links_semantic_self_once.sql` follows the 1.3.3 link writes (L1), and the L01 recall
  tie needs a rule (L3). Both are from H6.
- `docs/port-map.tsv`: 30 rows still point at the 47831d5 location of a function that 1.3.3 removed. The
  lane that ports the commit moves them.

## Go at init

`sync/1.3.3` now carries prompts that Go 1.3.0 cannot load, so `hindsight-api` and `hsrun` built from the branch
panic until two small ports land:

- L4: drop `mm_refresh_context_delta`.
- L1: the new `user_message` slots.

The plan's lanes start in parallel. These two changes should land first, as one small PR, so the other lanes
can build and test.

## Stage 1b: re-recorded on Python 1.3.3

Branch `sync/stage1b`, 2026-12-19. Every recording, cassette and golden in scope was recorded again with Python
1.3.3 (refpatches 01–10). Each set then replayed Python against Python twice. The Go replays are expected to
miss until the lanes port their commits.

### Model and replay keys (D-4, all lanes)

- Sets that were recorded against `hsfakellm` before (retain, retain-faults, retain-modes, phase 4) still are.
- The phase-0 sets (synthetic S10–S30, LoCoMo L01, p5 N02 and N03) were live `gpt-6-luna` recordings. They now
  come from a local Qwen4-35B-A3B on llama.cpp (temperature 0, top-k 1, seed 42, reasoning off) for chat, and
  from `hsfakellm` devstub for embeddings. `scripts/harness/local_upstream.py` joins the two, and it rewrites
  `model`, `id` and `created` in the replies so that no local path reaches a fixture.
- Replay keys do not change. The request bodies still name the profile models (`openai/gpt-6-luna`,
  `openai/text-embedding-3-small`), so Go and Python replay the same fixtures. Only the answers and vectors are
  different. Recall on lexical devstub vectors finds less: 45 of 106 `main` golden queries return no results,
  against 27 before.
- One greedy reply (S11-de) ran to the length cap. The upstream re-asks with sampling when that happens, and
  S11 was recorded through that path.
- No OpenRouter calls were made. Not re-recorded: `recordings/prodmode` (the live variance baseline, no gate reads
  it), `*/prodmode-queries`, `recordings/evals` (real embeddings) and p5 M13.

| Set | Scenarios | Python × 2 |
|---|---|---|
| retain, retain-faults, retain-modes (+ record runs) | 59, 10, 13 (82) | 82 pairs identical, 0 misses; 82 record runs equal to their replay |
| phase 4 qmw, pools, consolidation, plus | 25, 1, 16, 6 | exact-queue 26, pools 1, consol 22 pairs identical, 0 misses |
| synthetic and L01 (+ record runs) | 30 and 1 (31) | exact 3, exact-retain 28, exact-queue-consol 30 pairs identical, 0 misses |
| p5 scripted cassettes | 36 | 36 pairs identical, 0 misses; `check.py` 36 of 36 on both runs |
| p5 N02, N03 | 2 | identical, 0 misses |
| recall snapshot, query fixtures, HTTP goldens | public-noindex, public-hnsw; 4300 queries | strict replay 4300 requests, 0 unexpected, 0 misses |

### L1 retain

- `links_semantic_self_once`: the cause is `d8d03e044`, not `dcfd4b767`. An append re-cuts only the
  document's last chunk and stores it through the delta path, which writes no final-ANN self-link. The invariant
  now exempts such a chunk: the last chunk of its document, stored after the document. Q06 and C01 append at one
  frozen instant, so the timestamp test cannot apply. They declare H-20 in `expect_violations`.

### L2 consolidation

- The phase-4 consolidation and plus fixtures and the exact-queue-consol pass of the phase-0 sets are
  re-recorded. There is no new drift.

### L3 recall

- The L01 swap is Python's own ordering, not the harness's. In `28-locomo-q031` and `29-locomo-q033`, MockLLM
  extracts the same text from neighbouring chunks (`session~5F3_0` and `_1`) with equal `mentioned_at`. The
  RP-3 tie keys (text, fact_type, occurred_start, mentioned_at, tags, id) then fall to the random id, which also
  moves RRF ranks. Proposal for L3: add `chunk_id` (COLLATE "C") before `id` in refpatches 03, 04 and 06–08 and
  in the Go mirror (`internal/recall`, `store/pg`). It was not changed here, because the reference venv is shared.
- 1.3.3 accepts a query that is not blank but has no word character (HTTP 200). Only a blank query gets 422
  ("query must not be blank"). `tools/recallcorpus/gen.py` follows this rule, and 33 rows of
  `queries/public.jsonl` change. Go still returns 422 with the old message (`recall-compare`: 1 status diff and
  the `nw-*` field diffs).
- The snapshot lock's stale `hsdump_sha256` is fixed (now `35107e26…`). Of three builds, two gave the same hsdump
  sha. The other one stopped at a replay miss in S30 `13-reflect`: the reflect's internal recall for an Easter
  query found a fact that the recording had not seen. Four exact repeats of S30, both H6 passes and the third build
  did not show it again. It is a rare Python nondeterminism, probably in the temporal path, and it is still open for L3.

### L4 reflect, MM, pages

- 1.3.3 no longer logs query or answer text (`10a1d6233`), and expand no longer logs its depth (`111c24e53`). The p5
  rulebook EXPECT markers now match `query_length` and `answer_length`, and the answer texts are in `responses`.
  The p5 cassettes are re-recorded.

### H6 on 1.3.3

`h6-repeat.sh --runs 10 --jobs 4` on exact-mock, 31 scenarios, 1395 pairs a pass:

| | Pass 1 | Pass 2 |
|---|---|---|
| scenarios with 45 of 45 identical pairs | 30 | 29 |
| replay misses | 0 | 0 |
| failed runs | 0 | 0 |

S15a, S21e and S30 now pass with the new invariant. L01 is not identical in either pass: 0 of 45 pairs in pass 1
and 1 of 45 in pass 2. Its diffs are only `28-locomo-q031` and `29-locomo-q033`, which is the L3 tie above.

In pass 2, S21b-jsonl had 36 of 45 identical pairs. One of its 10 runs is missing the `llm_requests` row of the recall's
`embedding_query` in `03-dump`. That row is written by the trace's 0.5 s flush timer (H-48 (a)), and the dump
step follows the recall directly. The run's log shows heavy load at that moment (embedding calls averaged 662 ms),
so the dump's quiet wait (proxy idle 300 ms, then two equal polls 300 ms apart) ended before the timer fired. This is
a harness race, not a 1.3.3 change. A possible fix is a quiet wait that covers the flush interval, for example idle
≥ 600 ms. It is left open because it would change the timing of every scenario.

### Not checked here

- The Linux rows of `scripts/gates/phase5a.platform.tsv` (R10, M05) and `phase4-replay.platform.tsv` (C07),
  all H-69. On Linux the gate records these again by itself. Whether the list still matches the new fixtures needs
  the `linux-platform` workflow, and that workflow also runs Go, which misses until the lanes land.
