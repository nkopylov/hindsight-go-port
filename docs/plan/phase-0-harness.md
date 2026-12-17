# Phase 0 — Verification harness

Status: plan (planner draft, 2026-12-03; revision after the adversarial review — section at the end). Input: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12), inputs/research-digest.md, notes docs/research/01–17.

## 1. Goal and scope of the phase

Goal: build a harness on which Python 1.3.0 (the PyPI wheel `hindsight-api-slim==1.3.0`, as in prod; **not** the
submodule sources at 47831d5 — they are 12 api-slim commits ahead of tag v1.3.0, see P0.2) in a configuration
that matches prod runs
deterministically, and every behaviour of it (LLM/embedding requests, DB rows, API responses, prompts, JSON schemas)
is recorded in a form that Go is later compared against. There is no Go server code in this phase (the brief's
starting rule: "no server code until the harness passes on Python twice in a row with identical results").

In scope:

1. Reference install of Python 1.3.0 from the **prod freeze**, not from `uv.lock` (17 F1, Appendix A; 15 §"Version pin
   hazard"): the server itself is the `hindsight-api-slim==1.3.0` wheel from PyPI, checked by sha256 against the
   familyclaw site-packages; a list of note statements that the `v1.3.0..47831d5` delta changes; the prod config of 11 variables (17 §1) and Postgres of the same version as on familyclaw
   (PG 18.7 / pgvector 0.8.7 from pg0-embedded 0.18.1; 03 §4 last item, 17 §2).
2. Frozen time: libfaketime with a shared clock file for CPython and Postgres, direct exec on macOS
   (14 §6.1–6.2); the Go side of the clock is `internal/clock` (`File`/`Fixed`/`Real`), because the clock file
   format is a harness contract (14 §11).
3. `hsreplay` — a recording/replay proxy for LLM and embeddings (14 §7, 08 §14).
4. `hsdump` — a canonical dump of all 30 tables and a comparator (14 §8).
5. `hsrun` — runs Postgres/server/proxy, YAML scenarios, quiescence, comparison of two runs
   (14 §7.7, §11).
6. A set of SQL DB invariants and a status-transition log trigger (07 §6, §12; 03 §11 item 10; 04 §13 item 4;
   06 §4.3; 17 §3.7).
7. Prompt extraction (computed values, sha256 lock, AST completeness check), a golden-render matrix of
   ~400 cases, goldens of Pydantic schemas and tool schemas, MCP `tools/list` and OpenAPI from the prod versions
   of the libraries (09 §5; 08 §8, §14.3; 02; 17 F1).
8. A Python oracle for differential fuzzing (`tools/pyoracle`): a JSON-lines server in the reference venv and a
   thin Go client. The decision on the brief's question — see §1.1.
9. Corpus: ru/de/en synthetics with edge cases (all rows of 04 §13 item 3), the D10 prod path (version probe,
   async retain, operation status and retry), a LoCoMo slice, a private copy of the `family` bank outside git
   (brief "Corpus"; 04 §13 item 3; 14 §7.8; 17 §2, §3.5, F5). The Hermes-path request bodies are captured from the
   real `hindsight-client` 1.3.0, not written by hand (01, digest: explicit nulls inside `include`).
   The phase 4–5 scenarios (deletions, curation, mental model refresh, pages, directives, webhooks, bank
   config, lists) are recorded **by those phases themselves** with the same harness; the MAC-ONLY recording budget
   is ~0.5 agent-day per phase (§3.1). Phase 0 gives them a webhook receiver in `hsrun`.
10. Python-vs-Python determinism gates: H1–H8 from 14 §12 (two and ten identical recordings, a no-delay control),
    calibration of the volatile-field list, D5 reference patches only based on measurements.
11. Baseline quality measurements in the prod config (reranker off, BM25 off): BEIR SciFact, 19 no-LLM recall
    cases, AMB LoCoMo/LongMemEval; "prod mode" calibration (H9) for the phase 6 threshold (13 §4; 14 §12 H9; 17 F6).
12. Empirical checks the notes left for phase 0 (null output, self-links, library versions,
    `encoding_format`, accepting `1e9` in intervals, etc.; full list — tasks P0.16–P0.17).
13. A run of `hindsight-system-tests` **from tag v1.3.0** on the reference (baseline list of passed/failed and
    timing; 13 §1, §11).
14. A nightly read-only invariant run against familyclaw (brief, level 6) — a script and a launchd job on the Mac.

Out of scope (and where it goes):

* The Go packages `internal/pyfmt`, `internal/pyjson`, `internal/pyre`, `internal/tokenizer`, `internal/ids` and
  their fuzz targets — phase 1 (D2; phase 1 is called "Foundation…"). Phase 0 gives them the oracle and corpus seeds.
* The structural OpenAPI diff (`cmd/hsopenapi`, level 1 gate), 422 goldens (G4 from 01 §8), the shared-DB
  "upgrade" test — phase 1 (13 §5.1–5.2; 01 §8). Phase 0 only records which `openapi.json` the reference serves
  with the prod FastAPI version (P0.16, C3).
* The TLA+ queue model — phase 4 (07 §13).
* The mirroring proxy for the shadow on familyclaw — phase 6 (17 F6, F7).
* Changing the familyclaw prod config (D7) — the user's decision only (§8).

### 1.1 Decision: differential fuzzing servers (Python side) — in phase 0

The Python side (`tools/pyoracle`) is part of phase 0, the Go fuzz targets are part of phase 1. Reasons:

1. The oracle must run in the same venv as the reference (Python 3.12.3, pydantic 2.14.4, regex 2026.11.25,
   dateparser 1.5.1, toktok-rs 0.5.0; 17 §2), and that venv is built here (P0.2). Otherwise fuzzing compares
   Go not with prod but with the `uv.lock` environment (17 F1).
2. The D2 gates ("zero diffs") in phase 1 are needed from day one; if the oracle were written there, the first week
   of phase 1 would go to Python tooling, not to Go.
3. The same process serves prompt rendering for free-slot fuzzing (09 §5.2, `render_server.py`) and the MockLLM
   tables (08 §14.3 item 3) — this is the Python reference, not server code; the brief's starting rule is not
   broken.
4. The cost is small (~600 lines of Python + ~250 lines of Go client), the function registry is extensible: phases
   2–3 will add chunker, difflib, trigram, `analyze()` (04 §11, 05 §11) without changing the protocol.

## 2. Preconditions

There are no previous phases. Needed:

| What | Where | For which tasks |
|---|---|---|
| Submodule `reference/` at 47831d5 (read-only; the notes quote it). The behavioural reference is tag `v1.3.0` of the same repository and the PyPI wheel; files from the tag are taken with `git -C reference archive v1.3.0 …` into `/.ref-v1.3.0/` (gitignored), the submodule is not re-pinned | repository | all |
| Notes 01–17 in `docs/research/` | repository | all |
| Linux sandbox: Go ≥ 1.25 with `GOTOOLCHAIN=auto` (pulls 1.26, D1), `uv`, `faketime`/libfaketime, network to PyPI and GitHub | cloud | CLOUD-OK tasks |
| SDK and TLC toolchains for the following phases: Node.js ≥ 20 + npm (network to registry.npmjs.org; TS SDK — `jest`), Rust stable + cargo (network to crates.io; Rust SDK with `build.rs`), Java 17+ (TLC, phase 4). `doctor.sh` (P0.2) checks them and records the versions; with no network to the registries, vendor the dependencies into `/.sdk-cache/` (gitignored) on the Mac and carry them over as an archive | cloud and Mac | G1.7, G3-K, G5.7 (SDK py/ts/go/rust), G4.4 |
| The user's Mac: libfaketime 0.9.13 (Homebrew; 14 §6.1, 15), OrbStack (optional), 1Password SSH agent to familyclaw | Mac | MAC-ONLY tasks |
| OpenRouter key (recording), Gemini key (AMB judge) | Mac or cloud secrets (question Q2) | P0.19a/b, P0.24, P0.25a, P0.26 |
| Budget for recording and evaluations (question Q3) | user | P0.19a/b, P0.24, P0.26 |

## 3. Go packages and line estimate

| Package / directory | Purpose | Design source | Go, lines | Go tests, lines |
|---|---|---|---|---|
| `internal/clock` | `Clock`, `Real`, `Fixed`, `File` (`FAKETIME_TIMESTAMP_FILE` format, UTC, reread on mtime); a linter rule against `time.Now` outside the package | 14 §11, §6.2 item 3 | 150 | 150 |
| `internal/harness/jcs` | RFC 8785 (or a vendored library after checking it on the RFC test vectors) | 14 §11 | 200 | 150 |
| `cmd/hsreplay` + `internal/harness/replay` | proxy: modes, chat canonicalization, UUID labels, embeddings per text with base64 as is, response queue by occurrence, 403 + diff of the nearest recording, LLM reply delay and a reply-order permutation mode, `startup` pseudo-step, refusing a recording when the client drops, `--chat=deny` mode, `/_ctl/*`, session log, token accounting | 14 §7, 08 §14.1–14.2 | 1 850 | 900 |
| `cmd/hsdump` + `internal/harness/dump` | `tables.yaml` for 30 tables, content labels, column transforms, JSONL, comparator with tolerances and groups of equals, API response normalizer | 14 §8, 03 §7, 07 F9 | 1 400 | 700 |
| `cmd/hsrun` + `internal/harness/{scenario,pgctl,proc}` | initdb/PG start under preload, clock file, env profiles, starting the Python reference (later Go), scenario steps, quiescence (automatic after mutating steps, fast failure on `next_retry_at` in the future), webhook receiver, SDK body capture, two-run comparison report, `check-clock` (H1/H2) | 14 §7.1, §7.7, §11, §12 | 1 850 | 750 |
| `internal/harness/invariants` (+ `harness/sql/*.sql`) | running SQL invariants in a read-only transaction, installing the `_status_log` trigger in the `harness` schema, checking allowed transitions, cross-schema references | 07 §6, §12; 03 §11 item 10 | 350 (+~400 SQL) | 250 |
| `internal/harness/oracle` | JSON-lines Go client to `tools/pyoracle` (process pool, timeouts, Python error classes) | 09 §5.2, 04 §11 | 250 | 150 |
| **Total Go** | | | **≈6 050** | **≈3 100** |

Non-Go artifacts of the phase: `tools/prompts/{extract,render_goldens}.py` ~700 lines (09 §7), `tools/schemas/dump_schemas.py`
~250, `tools/pyoracle/` ~600, a copy of system-tests with a launch shim ~150 changed lines (13 §1.5, §10),
evaluation wrappers `harness/evals/` ~250 (13 §10), SDK body capture `tools/sdkcapture/` ~150, AMB cost estimate
~100, scripts `scripts/harness/*.sh` ~350, SQL ~400; data: ~45 prompt
files ≈106 KB (09 §2.6), ~400 golden cases, schema goldens, corpus recordings.

### 3.1 Re-estimate of effort and size

Source document: "0 harness (1 wk)", no separate line estimate for phase 0. By the notes this is about three times
too low:

* The harness alone (`hsreplay`+`hsdump`+`hsrun`+`clock`+`jcs`) is 4.9k lines of Go without tests (14 §11); with
  tests, invariants and the Go oracle client ≈8.1k.
* Prompts: ~45 fragments instead of "25–30", ~400 golden cases, AST completeness check, ~0.7k Python (09 §2.6, §5, §7).
* Prod dependencies differ from `uv.lock` by major versions of fastmcp/mcp/openai (17 F1): the MCP goldens from
  02-mcp-goldens and everything captured from the lock environment must be recaptured — work that the source
  estimate does not have.
* The BEIR baselines in the repository were taken on local models with BM25 and a reranker, and are bimodal on top
  of that — they must be retaken in the prod config N≥5 times (13 §4.1); AMB is not pinned (13 §4.3).
* The determinism gates are not "two runs" but 10 runs + a no-delay control + calibration of the volatile list
  (14 §12 H6–H8) and analysis of mismatches with possible reference patches (04 §10, §13 item 5; D5).
* Prod-mode calibration (H9) is needed because there is almost no organic traffic for the shadow (17 F6).

* The corpus is extended to all rows of 04 §13 item 3 and the D10 prod path, the Hermes-path bodies are captured
  from the SDK; recording happens twice — a pilot (only for H6/H7) and a final one after the D5 patches.

Estimate: **≈34.25 agent-days sequentially** (sum of the §4 tasks), the critical path by the dependency table is
≈16.5 agent-days (P0.1→P0.2→P0.3→P0.6→P0.7→P0.8→P0.14→P0.19a→P0.20→P0.21→P0.19b→P0.22→P0.27; the branch
P0.1→P0.4→P0.5 is shorter and does not delay P0.8). The branches P0.9–P0.13 (invariants, prompts, schemas, oracle),
P0.16–P0.18 (checks, system-tests) and P0.25a/b run in parallel. With 2–3 parallel sessions —
**≈3.5 calendar weeks**, plus waiting for the user on MAC-ONLY tasks (P0.15, P0.19a, P0.19b, P0.22,
P0.24, P0.25a, P0.26: ≈5.5 agent-days). Size: **≈6.05k lines of Go + 3.1k lines of Go tests + ~2.7k lines of
Python/SQL/sh**. Outside this estimate: phases 4–5 record their own scenarios (≈0.5 MAC-ONLY agent-day per phase,
§1 item 9).

## 4. Tasks

Notation. "Estimate" is cycle agent-days (1 d ≈ one autonomous full-day session). All commands
run from the repository root. `$REF_PY` = `.venv-ref/bin/python` (direct exec, not `uv run`; 14 §6.2 item 1).
Env profiles live in `harness/profiles/`:

* `exact.env` — the prod config from 17 §1 (LLM `openrouter` + `openai/gpt-6-luna`; embeddings
  `openai/text-embedding-3-small`; `ENABLE_RERANKING=false`, `RERANKER_PROVIDER=flashrank`,
  `ENABLE_TEXT_SEARCH=false`; the rest default) plus redirection to the proxy and the exact-mode knobs
  from 14 §9 (`LLM_MAX_CONCURRENT=1` and the per-operation `*_LLM_MAX_CONCURRENT=1`,
  `EMBEDDINGS_MAX_CONCURRENT_REQUESTS=1`, `RETAIN_MAX_CONCURRENT=1`, `RETAIN_STORE_MAX_CONCURRENT=1`,
  `CONSOLIDATION_LLM_PARALLELISM=1`, `WORKER_MAX_SLOTS=1`, **`WORKER_CONSOLIDATION_RESERVED_SLOTS=0`**
  (otherwise the default reserve `{consolidation: 2}` gives `shared_pool = max(0, 1−2) = 0`, and retain is never
  claimed; 07 §3.1, §3.3; the other `*_RESERVED_SLOTS` default to 0 — C8 checks this), `WORKER_POLL_INTERVAL_MS=50`,
  `VECTOR_INDEX_MIN_ROWS=1000000000`, `DB_MAX_PARALLEL_WORKERS_PER_GATHER=0`, `DB_STATEMENT_TIMEOUT=0`,
  `LINK_EXPANSION_TIMEOUT=60`, `MAINTENANCE_START_JITTER_SECONDS=0`, maintenance intervals `1000000000`,
  `BANK_STATS_CACHE_TTL_SECONDS=0`), `QUERY_ANALYZER_LANGUAGES=en,ru,de` (D7), `PYTHONHASHSEED=0`, `TZ=UTC`,
  libfaketime variables. Chat retries (`LLM_MAX_RETRIES` and the per-operation ones) — **prod defaults**
  (3): a 200 answer with empty or broken JSON is retried in prod, and the JSON-repair path runs only on the last
  attempt (08 §3.3); a replay miss is a 403, it fails immediately even without `retries=0` (14 §7.5). `WORKER_MAX_RETRIES=0`
  (a task retry moves `next_retry_at` into the future, which under a frozen clock is a hang; P0.8);
  `EMBEDDINGS_MAX_RETRIES=0`
  (in `record`, `hsreplay` itself retries against the upstream, and the embedding answer does not depend on the
  number of attempts).
  Generous timeouts: `LLM_TIMEOUT=900`, `REFLECT_LLM_TIMEOUT=900`, `RETAIN_WALL_TIMEOUT`,
  `CONSOLIDATION_WALL_TIMEOUT`, `REFLECT_WALL_TIMEOUT` = `3600` (by default reflect has 30 s per request and 300 s
  overall, and gpt-6-luna with `max_completion_tokens` ≥ 16000 may not fit; 08 §11.3, 07 §4.1, 14 §4.3);
  none of these knobs reaches the request body (deviation H-3). Embeddings — provider `openai` +
  `EMBEDDINGS_OPENAI_BASE_URL` pointing at the proxy (the `openrouter` provider cannot be redirected; 14 §7.1).
* `prod.env` — for H9 (P0.23–P0.24) and quality measurements (P0.25–P0.26), by variable:
  * as in prod (17 §1): all 11 prod variables; all concurrency, retry, timeout and slot knobs,
    `VECTOR_INDEX_MIN_ROWS`, maintenance intervals and `DB_*` — default; real clock, no libfaketime;
  * keeps the harness deviations: H-1 (embeddings `openai` + proxy base URL — otherwise there is nothing to record and
    replay), H-2 (`QUERY_ANALYZER_LANGUAGES=en,ru,de` — this is the configuration Go reproduces),
    RP-1 (`PYTHONHASHSEED=0`) and `TZ=UTC` (P0.15 checks the prod host TZ);
  * `prod-py.env` = `prod.env` without H-2 (analyzer as in prod) — only if the answer to Q1 is "no": then P0.23 and
    P0.25 are written in two variants, so that the phase 6 shadow knows the spread both against prod Python and
    against the harness variant.
* `exact-mock.env` — `exact.env`, but `LLM_PROVIDER=mock` (the built-in MockLLM, 08 §7) and embeddings through the
  proxy with the `harness/devstub` upstream. Devstub is **not** the system-tests stub: the `lexical.py` algorithm, but
  with a Unicode-aware tokenizer (`\w+` per code point, `casefold`) and extra dimensions from a hash of the full text,
  width 1536, deterministic; otherwise Cyrillic and umlauts fall onto one axis, S10/S11 get identical vectors and mass
  ties (13 §1.3, 14 §9, 05 §9 #3). Needs no keys: it exists to debug the harness in the cloud before recording.

Dependencies (a task starts when the listed ones are done):

| Task | Depends on | Task | Depends on |
|---|---|---|---|
| P0.1 | — | P0.15 | P0.2, P0.9 |
| P0.2 | P0.1 | P0.16 | P0.8, P0.12 |
| P0.3 | P0.2 | P0.17 | P0.3, P0.13 |
| P0.4 | P0.1 | P0.18 | P0.2 |
| P0.5 | P0.4 | P0.19a | P0.8, P0.9, P0.14 (+P0.15 for the private part) |
| P0.6 | P0.3 | P0.20 | P0.19a |
| P0.7 | P0.6 | P0.21 | P0.20 |
| P0.8 | P0.3, P0.5, P0.7 | P0.19b | P0.21 (+P0.15) |
| P0.9 | P0.3 | P0.22 | P0.19b, P0.15 |
| P0.10 | P0.2 | P0.23 | P0.19b |
| P0.11 | P0.10 | P0.24 | P0.19b |
| P0.12 | P0.3 | P0.25a / P0.25b | P0.8, C24 from P0.16 / P0.25a |
| P0.13 | P0.2 | P0.26 | P0.8, P0.19a (cost) |
| P0.14 | P0.8 | P0.27 | all |

### P0.1 Repository skeleton — CLOUD-OK, 0.5 d

* What: `go.mod` (`github.com/nkopylov/hindsight-go-port`, `go 1.26`, D1), directories `cmd/`, `internal/`,
  `tools/`, `harness/`, `scripts/harness/`, `testdata/`, `prompts/`, `corpus/`, `recordings/`, `baselines/`;
  a `Makefile` with targets `test`, `lint`, `phase0-gate`; `.golangci.yml` with `forbidigo` on `time.Now|time.Since|time.Until`
  for server packages only: excluded are `internal/clock`, `cmd/hs*`, `internal/harness/**` (the harness needs
  the real clock: `t_start/t_end` of the proxy log, "LLM idle", the monotonic run timeouts of R5; the 14 §11 rule is
  written for the server); `.gitattributes`: `prompts/** -text`,
  `testdata/**/golden/** -text` (09 §6 item 15). `.gitignore` is extended with: `/runs/`, `/.venv-ref/`, `/.venv-client/`,
  `/.ref-v1.3.0/`, `baselines/**/private*`, `!testdata/prompts/golden/**` (it already has `*.out`, and the P0.11
  goldens are named `.out`). `scripts/harness/guard-private.sh` — a pre-commit check: the index has no
  `corpus/private/`, `recordings/private/`, `*.dump`, **any file under `runs/`**, and the added content has no
  lines whose hashes are in `corpus/private/.text-hashes` (sha256 of normalized sentences of the private corpus,
  written by P0.15; 14 §13.1). Sections "Reference patches" and "Harness" in `docs/deviations.md`.
* Input: D1, D11; 14 §11, §13.1; 09 §6 item 15; `.gitignore` (it already has `/corpus/private/`, `/recordings/private/`,
  so the private recordings live in `recordings/private/`, not in `testdata/private/` from 14 §7.8).
* Output: the files above.
* Check: `go build ./... && go vet ./... && golangci-lint run && scripts/harness/guard-private.sh --self-test`
  (the self-test creates temporary files in `corpus/private/` and `runs/`, runs `git add -n` and expects a refusal; a
  file with a "private" line from the hash fixture is refused too) — all with exit code 0;
  `! git check-ignore -q testdata/prompts/golden/x/1.out` (the golden is not ignored); linter self-test:
  `time.Now()` in a dummy server package `internal/linttest` → `golangci-lint` refuses, the same call in
  `internal/harness/` passes.

### P0.2 Python and Postgres reference environment — CLOUD-OK, 1.5 d

* What: `scripts/harness/setup-ref.sh`:
  1. `uv python install 3.12.3`; `uv venv --python 3.12.3 .venv-ref`;
  2. `harness/ref/requirements-prod.txt` = Appendix A from 17 (187 packages) without the `hindsight-api-slim` line;
     `uv pip install --python .venv-ref --no-deps -r harness/ref/requirements-prod.txt`;
     `uv pip install --python .venv-ref --no-deps hindsight-api-slim==1.3.0` — **the PyPI wheel, as in prod**
     (17 F1, Appendix A), not `./reference/hindsight-api-slim`: the submodule at 47831d5 =
     `v1.3.0` + 12 api-slim commits (including 00c9d19e2 — a new line in the concise extraction prompt, 40d0a89f7 —
     context of neighbouring chunks and the `RETAIN_CHUNK_CONTEXT_TOKENS` knob, e5f2b5e16 — OpenRouter headers);
     `harness/ref/hindsight_api.sha256` — sha256 of every installed file of `hindsight_api/**`;
     compared with `git -C reference archive v1.3.0 hindsight-api-slim/hindsight_api` (differences go to the report;
     the comparison with prod site-packages is MAC-ONLY, in P0.15);
  2a. delta audit: `git -C reference diff v1.3.0 47831d5 -- hindsight-api-slim` → section "Delta v1.3.0..47831d5"
     in `docs/research/18-phase0-checks.md`: every statement of notes 01–16 (line numbers, prompt texts,
     config knobs, behaviour) that the delta changes, with a correction; line numbers in the notes stay from 47831d5;
  3. Postgres: binaries from pg0-embedded 0.18.1 (`pg0 start` once to unpack into
     `~/.pg0/installation/18.7.0/`, then `pg0 stop`; after that the harness starts `bin/postgres` itself; 03 §4);
     fallback — `apt install postgresql-18 postgresql-18-pgvector` from PGDG (14 §10) with the versions recorded;
  4. libfaketime: `apt install faketime` (Linux) / Homebrew (Mac);
  5. `scripts/harness/doctor.sh` prints JSON: Python versions, `hindsight_api.__version__`, `pip freeze` diff
     against `requirements-prod.txt`, `postgres --version`, `vector` version, libfaketime path and version.
* Input: 17 §2, Appendix A, F1; 03 §4; 14 §10; 15 "Version pin hazard".
* Output: `scripts/harness/setup-ref.sh`, `scripts/harness/doctor.sh`, `harness/ref/requirements-prod.txt`,
  `harness/ref/doctor.expected.json`, `harness/ref/hindsight_api.sha256`, the "Delta" section in 18.
* Check: `scripts/harness/setup-ref.sh && scripts/harness/doctor.sh > /tmp/doctor.json &&
  $REF_PY -I -m pip check` — `freeze_diff` is empty (except platform packages listed in
  `doctor.expected.json` with a reason), `hindsight_api` = `1.3.0` from the PyPI wheel (not editable, not a path), PG `18.7`,
  `vector` `0.8.7`; the diff of the installed package against `git archive v1.3.0` is empty or every difference is explained;
  the "Delta" section lists all 12 commits of `git log v1.3.0..47831d5 -- hindsight-api-slim`; if PG is taken from
  PGDG, the version is recorded in the "Harness" deviations.

### P0.3 Clock and the `hsrun` core (H1, H2) — CLOUD-OK, 1.5 d

* What: `internal/clock` (`Real`, `Fixed`, `File`; 14 §11) and `cmd/hsclockprobe` (prints `clock.File.Now()`
  — a stand-in for the "Go stub server" from H1 while there is no Go server). `cmd/hsrun`:
  `internal/harness/pgctl` (initdb, `postgresql.exact.conf` from 14 §5: `timezone=UTC`, `autovacuum=off`,
  `synchronize_seqscans=off`, `max_parallel_workers_per_gather=0`, `jit=off`, all timeouts 0, `fsync=off`;
  no `ALTER DATABASE … SET hnsw.ef_search` — the server itself sets `ef_search=200`,
  `iterative_scan=strict_order`, `max_scan_tuples=4000` on every connection, and in retain `SET LOCAL ef_search=60, iterative_scan=off`,
  so a DB setting has no effect; 05 §3, 03 §5), `internal/harness/proc` (direct exec with `LD_PRELOAD` or
  `DYLD_INSERT_LIBRARIES`+`DYLD_FORCE_FLAT_NAMESPACE=1`, `FAKETIME_TIMESTAMP_FILE`, `FAKETIME_NO_CACHE=1`,
  `FAKETIME_DONT_FAKE_MONOTONIC=1`; no `/bin/sh`, `pg_ctl`, `uv run`; 14 §6.1 #4, §6.2), starting the reference
  `$REF_PY -m hindsight_api.main` from an empty directory with an empty `.env` (13 §8: `load_dotenv(override=True)`),
  waiting for `GET /health`. Subcommands `hsrun doctor`, `hsrun check-clock`.
* Input: 14 §5, §6, §11, §12 H1–H2; 13 §1.2, §8.
* Output: `internal/clock`, `cmd/hsclockprobe`, `cmd/hsrun` (core), `internal/harness/{pgctl,proc}`,
  `harness/pg/postgresql.exact.conf`, `harness/profiles/{exact,prod,exact-mock}.env`.
* Check: `go test ./internal/clock/... ./internal/harness/pgctl/... ./internal/harness/proc/...` and
  `go run ./cmd/hsrun check-clock --profile exact-mock --server python` → exit code 0 and a report: `SELECT now()` = T0,
  `banks.created_at` of the first bank = T0, after `advance 1d` the second bank = exactly T0+1d; the time written by
  Python (the default `event_date` field of a retain without a date) = the time written by the DB, within the step;
  `hsclockprobe` = T0 and T0+1d. H2 negative test: launching through `/bin/sh -c` on macOS (or replacing the preload
  with an empty path on Linux) → `hsrun` refuses to start.

### P0.4 `hsreplay`, part A: keys, storage, modes — CLOUD-OK, 1.5 d

* What: `internal/harness/jcs`; chat canonicalization per 14 §7.3 (remove `prompt_cache_key`, `stream_options`,
  `metadata`; headers are not included; labels for UUIDs and `mm-|kp-|kf-<hex32>` by first appearance; key =
  sha256(JCS)); rewriting UUIDs in the response when recording and substituting them back when replaying,
  a `hallucinated_ids` counter; storage `recordings/<corpus>/<scenario>/chat/<key>.json`,
  `emb/<k>.json`, `session.jsonl` (14 §7.8; texts of the private corpus are not written to `emb/`); modes `record`,
  `replay`, `replay-or-record`; a list of responses per key, n-th occurrence → n-th response, an extra one → a
  `extra_call` miss (14 §7.5). A retry sequence (the same key after an empty/broken answer) is simply the
  next occurrences. The `startup` pseudo-step: requests before `/_ctl/session` and during `restart_server` (the
  `"Say 'ok'"` and embedding `input:["test"]` probes; 09 §2 P.PROBE, 10 §1032–1074, 05 §12) are stored in a shared
  fixture `recordings/<corpus>/_startup/`, the occurrence counter resets on every server start (`/_ctl/server-start`
  from `hsrun`); a probe miss is a miss like any other, even though the server only logs it.
* Input: 14 §7.3, §7.5, §7.8; 08 §14.2.
* Output: `internal/harness/jcs`, `internal/harness/replay` (keys, storage, modes), `cmd/hsreplay` (the
  `/v1/chat/completions` server).
* Check: `go test ./internal/harness/jcs/... ./internal/harness/replay/... -run 'JCS|Key|Label|Store|Occurrence'`:
  RFC 8785 test vectors; the same UUID equality pattern with different values → one key; another pattern →
  another key; `1` and `1.0` → one key; different prompt text (even `", "` vs `","`) → different keys;
  a key repeated three times → responses 1,2,3, the fourth → `extra_call`; `TestStartupPseudoStep`: the probe before
  the session and after two restarts answers from `_startup/` without misses, with a `startup` step in the log.

### P0.5 `hsreplay`, part B: embeddings, misses, delay, control — CLOUD-OK, 2 d

* What: `/v1/embeddings` with a key per text and response assembly per 14 §7.4 (base64 float32 as is;
  when recording — one text per upstream request; a flag if the upstream returned decimal numbers); a miss in
  `replay` → **HTTP 403** `{"error":{"type":"replay_miss",…}}` (the provider retries a 400; 14 §7.5) +
  `misses.jsonl`; the nearest recording by the fingerprint `(endpoint, model, first 120 characters of system)` and
  a unified diff (14 §7.6); `--llm-reply-delay` (chat only); `--reply-order=reverse|perm:<seed>` —
  a deterministic perturbation: chat answers within a window of concurrent requests are returned in reverse arrival
  order (or by a fixed permutation), to prove the D5 patches (P0.21); `--chat=deny` —
  any chat request → 403 and a counter (for P0.25); in `record`, a client dropping the connection before the answer
  (server timeout) marks the recording broken and fails the run, the answer is not stored; `/_ctl/session`,
  `/_ctl/step`, `/_ctl/log`, `/_ctl/misses`, "LLM idle" for quiescence (14 §7.2, §7.7); a log
  `seq, session, step, endpoint, key, occurrence, t_start, t_end, usage`; token totals for the spend
  report; the upstream is set by a flag (`https://openrouter.ai/api/v1`, the key only in the proxy env, never in
  recordings) or `harness/devstub`.
* Input: 14 §7.2, §7.4–7.7; 08 §14.2.
* Output: `internal/harness/replay` (embeddings, misses, control), `harness/devstub/` (~80 lines of Python:
  `/v1/embeddings` with the `lexical.py` algorithm, a Unicode tokenizer and hash dimensions, width 1536;
  `README.md`: this is not the system-tests stub). Devstub test: the ru and de texts of S10/S11 give different
  vectors, a repeat gives byte-identical ones.
* Check: `go test ./internal/harness/replay/... && go test ./internal/harness/replay -run '^$'
  -fuzz=FuzzEmbeddingRebatch -fuzztime=60s` (any split of the same texts into requests gives bit-identical
  vectors); a golden test of the miss diff text; a test "miss → 403, the server does not retry" with a fake client
  (with `max_retries=3`); a test "client dropped the request in `record`" → the run is marked broken, no answer in
  storage; a `--reply-order=reverse` test on three concurrent requests → answer order 3,2,1.

### P0.6 `hsdump`, part A: table policy, labels, transforms — CLOUD-OK, 1.5 d

* What: `harness/dump/tables.yaml` for all 30 tables of 1.3.0 (an unlisted table → error) with the policies
  exact / drained-empty / multiset / excluded (14 §8.1); extraction via `pgx` in a read-only transaction;
  label refinement by content, prefixes `BK DOC E MU OBS MM PG DIR WH OP H`, `U?<n>` for foreign UUIDs
  (14 §8.2); column transforms (14 §8.3): `timestamptz` → `T0+<s>.<6>`, vectors → `vec<n>:<sha256 LE f32>`,
  `jsonb` → JCS with labels inside strings, `tsvector::text`, `worker_id` → `W`; `async_operations.error_message`
  is normalized to the error class (07 F9: Python tracebacks are not reproducible); `chunks.chunk_id` and the ids
  of documents with `retain_|file_` are labelled; index names `idx_mu_emb_*_<uid>` → bank label (03 §7).
* Input: 14 §8.1–8.3; 03 §2, §7, §8; 07 F9; schema `docs/research/03-schema-public-1.3.0-dim1536.sql`.
* Output: `cmd/hsdump dump`, `internal/harness/dump`, `harness/dump/tables.yaml`.
* Check: `go test ./internal/harness/dump/... -run 'Policy|Label|Transform'` on a DB created by the reference
  (the test starts PG via `pgctl` and applies the schema from 03): a completeness test (`SELECT tablename FROM pg_tables
  WHERE schemaname = <profile schema>` = the keys of `tables.yaml`; the `harness` schema from P0.9 is not dumped),
  a golden dump of a small fixture.

### P0.7 `hsdump`, part B: comparator and response normalizer (H4) — CLOUD-OK, 1 d

* What: `hsdump diff A B` — a row-by-row JSONL diff per table; `float_tol` (`|a-b| ≤ 1e-12·max(1,|a|)`) only
  for listed columns; groups of interchangeable rows are compared as multisets; output of the first
  8 differing vector components; the API response normalizer (14 §8.4): lists by score — the same length and
  label order, score ≤ 1e-9, groups of equal score (≤1e-12) as multisets; lists by time with `id` —
  a sequence of groups; the rest exact. Every entry in `volatile`/`float_tol`/`excluded` has a mandatory
  `reason` field. **`hsdump diff` with calibrated policies is the only equality criterion for dumps** in
  all gates (P0.19b, P0.21, G0.8, G0.9, G0.13): row labels from groups of interchangeable rows, equal-score
  groups and `float_tol` columns may differ in bytes while equal under the comparator, so the sha256 of
  `<table>.jsonl` does not serve as a gate. sha256 remains only for byte-deterministic artifacts
  (prompts, goldens, schemas).
* Input: 14 §8.3–8.4, §12 H4; 05 §9 item 1, item 12.
* Output: `cmd/hsdump diff`, `internal/harness/dump/{differ,normalize}`.
* Check: `go test ./internal/harness/dump -run TestDumpInvariance -count=1` — 1000 random permutations of
  all UUIDs + a shift of all times by a constant with T0 moved → `hsdump diff` is empty, and for a fixture without
  groups of interchangeable rows the output is byte-identical (H4);
  `go test ./internal/harness/dump -run TestReasonsPresent` — an empty `reason` fails the test.

### P0.8 Scenarios, quiescence, run comparison — CLOUD-OK, 2 d

* What: a YAML scenario format (steps `http`, `advance_clock`, `advance_clock_past_retry`, `wait_quiescent`,
  `restart_server` (with an env override, e.g. `WORKER_ENABLED=false`), `analyze`, `dump`, `invariants`;
  14 §11); quiescence = no requests in the proxy for 300 ms **and** no `pending/processing` in `async_operations` **and**
  the row counts of all tables unchanged for two polls in a row (14 §7.7). Exact-mode semantics:
  * after **every mutating** `http` step (`POST/PUT/PATCH/DELETE`) `hsrun` waits for quiescence itself; otherwise the
    next step's recall races with background retain/consolidation, and two appends to one document are merged or
    not depending on the 50 ms poll (07 §3.2, §3.7; 04 §9.2, §10 #16); disabled only by an explicit
    `quiesce: false` on the step (for merge scenarios, see P0.14 S15b);
  * a `pending` row with `next_retry_at` > the clock file time — immediate failure with `operation`, `error_message`,
    `retry_count` (under a frozen clock it never matures: consolidation `RetryTaskAt` without a ceiling,
    append-conflict defer and backpressure, poller retries without `WORKER_MAX_RETRIES`; 07 §3.5, §4.2–4.3, F8);
    a scenario that checks retries uses `advance_clock_past_retry` — moving the clock to `max(next_retry_at)+1 s`;
  * webhook receiver: `hsrun` listens on `127.0.0.1:<port>`, the profile sets
    `WEBHOOK_ALLOWED_HOSTS=127.0.0.1`, delivered bodies are written to the step's `webhooks.jsonl` and compared like
    responses (14 §7.1);
  saving `{request,status,body}` of every step; `hsrun run`, `hsrun repeat --runs N`, `hsrun compare` with a report
  (misses, multiset of requests per step, `hsdump diff`, diff of responses and webhooks). The first end-to-end run
  on the `exact-mock` profile with two toy scenarios.
* Input: 14 §7.1, §7.7, §11, §12 H5–H6; 07 §3.2, §3.5, §3.7, §4.2–4.3; 13 §1.3 ("settling").
* Output: `internal/harness/scenario`, `hsrun` subcommands, `corpus/smoke/{S00-bank,S01-retain-recall}.yaml`.
* Check: `go run ./cmd/hsrun repeat --runs 3 --profile exact-mock --scenario corpus/smoke/S01-retain-recall.yaml
  --out runs/smoke` → exit code 0, `runs/smoke/report.json` contains `identical: true`, `misses: 0` (S01 contains a
  `restart_server` step, so that the startup probe path is exercised before recording); a test "row with a future
  `next_retry_at`" → `hsrun` fails in < 5 s with the operation name; a webhook receiver test on a fake delivery.

### P0.9 SQL invariants and the transition log — CLOUD-OK, 1.5 d

* What: `harness/sql/invariants/*.sql`, each file is one query, "green" = 0 rows; the runner
  `hsrun invariants --url … [--phase after-quiescence]` in `BEGIN READ ONLY … ROLLBACK`. The set:
  * queue I1–I9 (07 §12; I2 only for `pending`, 17 F9; I9 only after quiescence);
  * link ends exist and are in the same bank; temporal weights ∈ [0.3,1]; semantic ∈ [0.7,1];
    `caused_by` = 1.0 (04 §13 item 4; 03 §13);
  * self-links: none for `temporal`/`causal`/`entity`; for `semantic` — **exactly one per non-observation
    unit** (behaviour of the original, 17 F4, 04 §8.3; D12 — reproduce, fix candidate);
  * observation sources exist and are in the same bank; `proof_count = cardinality(DISTINCT source_memory_ids)`,
    no duplicates (06 §4.3, 17 §3.7);
  * `vector_dims(embedding)` = the profile dimension (1536); a document's `chunk_index` = 0..n−1; a unit's `chunk_id`
    points to a chunk of the same document; `unit_entities` → entities of the same bank (04 §13 item 4);
  * every bank has exactly 3 `idx_mu_emb_*` indexes with the correct predicate if `VECTOR_INDEX_MIN_ROWS=0`
    (03 §11 item 10); the FK `invalidated_mu_document_fkey` present only in the first schema (03 §5.3) — informational;
  * `documents.content_hash = sha256(_sanitize_text(original_text))` — marked `verify-first` (04 §13 item 4);
  * no cross-schema references (brief, level 6; system-tests use several `DATABASE_SCHEMA`, 13 §1.5 item 2):
    ids in `uuid`/`uuid[]`/`jsonb` columns of schema A (`source_memory_ids`, `result_metadata.document_ids`, etc.)
    resolve within A; runs for every schema with Hindsight tables;
  * only for exact runs after quiescence: no `pending` with `next_retry_at` in the future relative to the clock file.
  `harness/sql/status_log_trigger.sql` — in a separate `harness` schema: the table `harness._status_log`, a function and
  a trigger `AFTER UPDATE OF status OR DELETE` on `async_operations` write
  `(operation_id, old.status, new.status, task_payload IS NULL)`, only in the harness DB; the `harness` schema
  is excluded from `hsdump` and from the `pg_dump --schema-only` comparisons (C23 captures the schema before the
  trigger is installed or with `--exclude-schema=harness`; the trigger on the table itself is excluded from the
  comparison by the name `harness_*`); a check of the allowed set of transitions from 07 §6 (the starred ones —
  only for parents without a payload).
* Input: 07 §6, §12; 03 §11 item 10, §13; 04 §13 item 4; 06 §4.3; 13 §1.5; 17 F4, F9, §3.7.
* Output: `harness/sql/**`, `internal/harness/invariants`, the `invariants` step in scenarios.
* Check: `go test ./internal/harness/invariants/...` — every invariant has a positive and a
  negative fixture (inserting a violating row → exactly 1 row in the result; for the cross-schema one — two schemas
  with a reference from one into the other); the trigger catches the forbidden transition `cancelled→processing`;
  `hsdump` on a DB with the trigger installed passes the completeness test.

### P0.10 Prompt extraction — CLOUD-OK, 1 d

* What: `tools/prompts/extract.py` (in `$REF_PY`): a hand-written `prompts/manifest.yaml` (`id`, `python`, `kind`
  ∈ literal | pyformat-template | fragment, `slots`, `source`); computing the values (not copying the source:
  line continuations, `\\n`, module-level f-strings, `.replace`; 09 §6 item 1) → `prompts/<area>/<id>.txt` without
  an added trailing newline; `prompts/manifest.lock.json` (sha256, length, slots); an AST completeness check over the
  modules from 09 §5.1 item 4 (string constants and literals ≥ 200 bytes outside the manifest and outside the
  `ignore` list with a reason → error); dumps of `get_reflect_tools(...)` for all flag combinations →
  `prompts/reflect/tools/*.json` (`indent=1`, `ensure_ascii=False`; 09 §5.1 item 5). MCP texts (tool descriptions,
  `_EDIT_DOC`, `_INVALIDATE_DOC`) — the same manifest, area `mcp` (09 §2.5).
* Input: 09 §2, §3, §5.1, §6; 02.
* Output: `tools/prompts/extract.py`, `prompts/**`.
* Check: `$REF_PY -I tools/prompts/extract.py --check` → exit code 0 (the lock matches the files, 0 uncovered
  literals); rerunning `extract.py` changes not a single byte (`git diff --exit-code prompts/`);
  `prompts/` contains the 11 system-tests anchor phrases (09 §4) — `grep -rF` over the list from `steps.py`.

### P0.11 Golden-render matrix — CLOUD-OK, 1.5 d

* What: `testdata/prompts/cases.jsonl` (~400 cases over the 09 §5.2 matrix: retain modes × causal × optional
  dims × labels × language × mission with braces/Unicode/spaces × event_date × metadata × context ×
  neighbours; consolidation with 0/1/n observations, capacity, time zones; reflect F.TOOLS all flags × budgets ×
  directives × disposition; delta with truncation by the real tokenizer; re-ask, `tools_via_schema`
  `as_text_messages`/`turn_request`); `tools/prompts/render_goldens.py` renders with the real builders, the clock
  pinned by substituting `reflect.prompts.datetime` (not libfaketime; 09 §5.2) → `testdata/prompts/golden/<builder>/<n>.out`
  (raw bytes; message lists — canonical JSON); expected exceptions (`KeyError` for `{{{c}}}`, 09 §6 item 2)
  are written as `{"error_class": …}`.
* Input: 09 §3, §5.2, §6 (all items); 08 §2.6, §14.3 item 4.
* Output: `tools/prompts/render_goldens.py`, `testdata/prompts/**`.
* Check: `$REF_PY -I tools/prompts/render_goldens.py --check` twice in a row → exit code 0, files byte-identical;
  `jq -s length testdata/prompts/cases.jsonl` ≥ 380; a coverage report: every builder from 09 §5.2 has ≥ 1 case,
  every matrix flag occurs with both values.

### P0.12 Goldens of schemas, tools, MCP — CLOUD-OK, 1 d

* What: `tools/schemas/dump_schemas.py`: for each LLM response model and its variant (retain extraction schema
  by mode/causal/pattern/optional dims/labels; consolidation; reflect `done` with aliases; delta/retraction ops;
  structured output) — `strict_json_schema`, `provider_json_schema` and the `indent=2` text of the soft path
  (08 §8, §14.3 item 1; 04 §13 item 2) → `testdata/schemas/**`; MCP `tools/list` (multi/single/kb) and `initialize` with
  the prod versions fastmcp 4.2.6 / mcp 2.3.0 on the running reference (needs the server from P0.3) in **two variants**:
  the prod default (knowledge banks on, 49 tools on multi; 17 §1) → `testdata/mcp/prod/*.wire.json`
  and `ENABLE_KB=false` → `testdata/mcp/kb-off/*.wire.json`; a diff of both against `docs/research/02-mcp-goldens/`
  (captured on 3.4.11/1.30.0; 17 F1). The `kb-off` variant becomes a Go contract only together with row H-11
  ("MCP KB tools hidden in Go").
* Input: 08 §8, §14.3; 04 §13 item 2; 02; 17 F1.
* Output: `tools/schemas/dump_schemas.py`, `testdata/schemas/**`, `testdata/mcp/**`, the MCP section in
  `docs/research/18-phase0-checks.md` (C4).
* Check: `$REF_PY -I tools/schemas/dump_schemas.py --check` twice → byte-identical; the number of extraction schema
  variants = the product of the matrix axes from 04 §13 item 2 (the script prints and checks it).

### P0.13 The Python oracle `pyoracle` and the Go client — CLOUD-OK, 1.5 d

* What: `tools/pyoracle/server.py` (run as `$REF_PY -I tools/pyoracle/server.py`, JSON-lines protocol:
  `{"id","fn","args"}` → `{"id","ok","result"}` | `{"id","ok":false,"error_class","error_msg"}`), a function
  registry for D2: **pyfmt** (`str.format` with error classes, `escape_for_prompt`, `repr`, `strip`/`isspace`,
  `splitlines`, slicing by code point, `isoformat` variants, `fromisoformat`, a subset of `strftime`, `round`,
  `str(float)`, `title`), **pyjson** (`json.dumps` in all modes from 09 §6 item 4, `default=str`,
  `model_dump_json` for `StructuredDocument`), **pyre** (`re`/`regex` match/findall/sub, classes `\w \b \d \s`
  per code point, `lower`/`casefold`), **tokenizer** (toktok `count`/`truncate` o200k_base), **render**
  (prompt builders by name, 09 §5.2), **mock** (`_build_mock_facts`, `_build_mock_consolidation`,
  `_compliant_tool_call`; 08 §14.3 item 3). A seed generator `tools/pyoracle/seeds.py` → `testdata/oracle/seeds/*.jsonl`
  (CJK, emoji/ZWJ, combining marks, `İ ß ς`, NBSP, `\x1c-\x1f`, `\x85`, U+2028/2029, curly braces; no
  lone surrogates — 09 §5.2, a deviation). `internal/harness/oracle`: process pool, timeout, propagation of
  error classes.
* Input: 09 §5.2, §6; 04 §11; 05 §11 item 1; 08 §14.3; D2.
* Output: `tools/pyoracle/**`, `internal/harness/oracle`, `testdata/oracle/seeds/**`.
* Check: `$REF_PY -I tools/pyoracle/selftest.py` (every registry function answers its seeds,
  including the expected errors) and `go test ./internal/harness/oracle -run TestRoundTrip` (10,000 calls,
  0 protocol failures, restart of a crashed process). Check C19 belongs here too: `strftime('%Y')`/`'%B %d %Y'` for
  a year < 1000 — the result is written to `18-phase0-checks.md` (04 §14 question 7).

### P0.14 Corpus: ru/de/en synthetics, the D10 prod path and a LoCoMo slice — CLOUD-OK, 3 d

* What: YAML scenarios in `corpus/synthetic/` and `corpus/locomo/` (fictional texts, no real names).
  Exact-mode rules (14 §9): one document per retain call (except scenarios that test a batch
  specifically); always `event_date` and `query_timestamp`, except rows about a missing date; always `types` in recall;
  no repeated texts in a bank. Request shape as in Hermes 1.2.4 (17 §2, F5): retain async +
  `update_mode` `replace|append`, `observation_scopes:"shared"`, `event_date` with a `+01:00` offset, string
  `metadata`, tags `kind:id`; recall `types=observation,world`, `budget=mid`, `max_tokens=4096`; reflect
  `budget=mid`.
  **The Hermes-path step bodies are not written by hand.** `tools/sdkcapture/` in a separate `.venv-client` with
  `hindsight-client==1.3.0` (PyPI, as Hermes uses; 17 §2) calls `aretain_batch`/`arecall`/`areflect`/
  `get_operation_status`/`retry_operation` with the arguments of plugin 1.2.4 (source from commit f14cc1eb5; 15) against
  `hsrun capture` (records the method, path, headers without authorization, raw body bytes) → `corpus/sdk-bodies/*.json`;
  steps tagged `hermes: true` refer to these bodies (with text/date substituted into pre-marked fields),
  because the SDK sends explicit `null` inside `include`, and absent vs `null` changes the server defaults (01,
  digest HIGH RISK).
  Scenarios:
  * S10 ru, S11 de, S12 en — short documents with relative dates in the text (`позавчера`, `letzten
    Dienstag`), umlauts, Cyrillic in entity names (05 §9; 13 §1.3 — system-tests do not cover ru/de);
  * S13 a document > 3000 code points (3+ chunks, 04 §9.1); S14 a JSON array of utterances (like the prod seed document:
    34 chunks by utterance, 17 §3.5);
  * S15a append ×2 to one document with quiescence between them (no merging; 17 F5); S15b deterministic
    merging: `restart_server` with `WORKER_ENABLED=false`, two appends (`quiesce: false`), `restart_server` with the
    worker → both `pending` are merged on claim (07 §3.7, `fold.py`); S16 one entity under several
    names in one retain and in different retains (04 §13 item 3); S17 tags and consolidation scopes, an explicit
    consolidation run;
  * S18 moving the clock 3 days between retain and recall (recency, time windows); S19 repeated retain of the same
    body (no-op) and an edit of the tail (delta; 04 §9.3); S20 reflect ×2 (D10; 0 calls in prod — 17 F6);
  * S21+ — the remaining rows of 04 §13 item 3: a document > 10,000 tokens (sub-batches, `full_document_body`); JSONL;
    a batch of several items without `document_id` and with mixed ids; append of a JSON array; append ×N with
    merging (like S15b, N=4); an insertion at the start (all chunks change); truncation (chunks are deleted); an edit of
    metadata/tags only; `reprocess_document`; caller-supplied entities with `resolve_entities=false`; "John Smith"/"Jane
    Smith"; "Room 101"/"Room 102"; Turkish `İ`; a name > 512 characters; `event_date` absent / `null` / naive /
    with a zone; facts without dates; `metadata` with non-string values;
  * S30 the whole D10 prod path: version probe (`/v1/version` → `/version` → `/api/version`, as the plugin does; 15, 17 §2),
    async retain, polling the operation status, a forced failure — on a step directive `hsreplay` returns a 500 error
    for one chat key the required number of times (an `injected_error` record in storage, replayed the same way),
    the operation fails → `retry_operation` → success; then recall and reflect;
  * `corpus/queries/synthetic.yaml` — ≥ 60 ru/de/en recall queries, some with dates.
  * LoCoMo: `reference/hindsight-api-slim/tests/fixtures/locomo_conversation_sample.json` (13 §7; one
    conversation, 218 KB) → slice: the first 6 sessions, one session = one document with the session date as
    `event_date`, the `qa` questions belonging to these sessions → recall queries; CC BY-NC 4.0 attribution in
    `NOTICE.md` (15).
* Input: brief "Corpus"; 01 (null in `include`); 04 §9, §10 #16, §13 item 3; 05 §9; 07 §3.7; 13 §1.3, §7; 14 §9;
  15 (licenses, plugin 1.2.4); 17 §2, F5, F6, §3.5.
* Output: `corpus/{synthetic,locomo,queries,sdk-bodies}/**`, `tools/sdkcapture/`, `corpus/README.md` (corpus
  rules, auto-quiescence semantics, S15a/S15b).
* Check: `go run ./cmd/hsrun lint-corpus corpus/` (YAML schema, exact-mode rules, no
  duplicate texts, `types`/`event_date`/`query_timestamp` present where the row does not exclude them; steps
  `hermes: true` are byte-equal to the captured SDK body after substitution) → exit code 0; a coverage table: every
  row of 04 §13 item 3, except "concurrent append conflict" (prod mode only), has a scenario; running all
  scenarios on `exact-mock` → `hsrun repeat --runs 2` gives an empty `hsdump diff`; in S15b the merge is
  confirmed (one retain task for two appends).

### P0.15 familyclaw: private corpus, reference check, read-only invariants — MAC-ONLY, 1 d

* What: over SSH (`IdentityAgent` launchd, 17 preamble) in read-only mode (`BEGIN READ ONLY`,
  `default_transaction_read_only=on`): `pg_dump -Fc` of the bank into `corpus/private/familyclaw-<date>.dump`
  (phase 1 needs it too, for the "opens DB as is" gates, 03 §11 item 3); an export of 5 documents with `retain_params`,
  `event_date`, order and creation time (17 §3.5) into `corpus/private/family/*.yaml` — a scenario
  "recreate the bank with the same retains"; a query set `corpus/private/queries.yaml`: cron prompt texts from
  the log + ~100 questions about the bank's facts (a shadow on organic traffic is pointless, 17 F6);
  `hsrun invariants` against prod through a tunnel → compare with 17 §3.7 (expected: all 0, except semantic
  self-links, which the new invariant accepts); along the way `systemctl cat hindsight` → `WorkingDirectory` and
  whether `.env` exists (13 §8, the question about `override=True`); host and process time zone (`timedatectl`, `date +%Z`,
  `TZ` from the unit environment, `time.tzname` in the hindsight venv) — the harness keeps `TZ=UTC`, and 14 §2 counts
  83 `datetime.now` calls, some of which may be naive. **Reference check**: `sha256sum` of all `hindsight_api/**` files
  in prod site-packages against `harness/ref/hindsight_api.sha256` from P0.2 — they must match (otherwise the reference
  is reinstalled from the prod files and this is row H-5). `corpus/private/.text-hashes` for `guard-private.sh`.
  Nightly run: `scripts/harness/nightly-familyclaw.sh` (tunnel, read-only `hsrun invariants`, a report with counters
  only in `~/Library/Logs/hindsight-harness/`) and a launchd job `harness/launchd/*.plist`, installed
  on the user's Mac (brief, level 6). The same nightly run checks **reference drift**: `alembic_version` =
  `kbtok1a2b3c4`, sha256 of prod `hindsight_api/**` = `harness/ref/hindsight_api.sha256`, `pip freeze` of the prod
  venv = 17 Appendix A, Hermes plugin version = 1.2.4; any difference is a separate `drift` row in the report
  (upgrading prod mid-project devalues the recordings and the schema fingerprint, README §4 q.34). A night when the
  Mac slept or the 1Password agent did not give the key is written as `skipped`, not as green. Anonymization — per
  the answer to Q4 (default no: the user allowed real data outside git).
* Input: 17 (all of it); 03 §4, §11 item 3; 07 §12; 13 §8; 14 §2.
* Output: `corpus/private/**` (gitignored), `scripts/harness/nightly-familyclaw.sh`, `harness/launchd/*.plist`,
  a row in `18-phase0-checks.md` (counters, versions and the hash check only, no data).
* Check: `scripts/harness/guard-private.sh` → exit code 0; `git status --porcelain corpus/private` is empty;
  invariant report: all 0, semantic self-links = the number of world+experience units; reference hash check
  against prod: 0 differences; `launchctl print` shows the job, the first nightly report exists.

### P0.16 Empirical checks A: API and wire — CLOUD-OK, 1 d

Each check is a script `harness/checks/Cn-*.sh` (or a scenario step) with a machine-checkable expectation;
the result and the conclusion are a row in `docs/research/18-phase0-checks.md` and, if needed, a row in
`docs/deviations.md`.

| id | Check | Expectation / what to do on a different result | Source |
|---|---|---|---|
| C1 | `POST /v1/default/banks/{b}/memories/recall` with `trace:false` on `exact-mock` | the body has `"trace": null` (and other null fields); if not, phase 1 builds `apiresp` with exclude-none per route | 01 §4.4, §8 G2 |
| C2 | retain on `exact-mock` → `SELECT count(*) FROM memory_links WHERE from_unit_id=to_unit_id AND link_type='semantic'` | = the number of world+experience units | 04 §8.3, 17 F4 |
| C3 | `GET /openapi.json` of the reference with FastAPI 0.165.0 against `reference/hindsight-docs/static/openapi.json` (both through JCS) | identical; otherwise a diff in `testdata/openapi/served-vs-committed.diff` and an item in "Decisions to revisit" (what counts as the contract) | 13 §5.1, 17 F1, D3 |
| C4 | MCP `tools/list`/`initialize` on fastmcp 4.2.6 (prod default and `ENABLE_KB=false`) against `02-mcp-goldens` | differences listed; new goldens go to `testdata/mcp/{prod,kb-off}/` (P0.12); 49 tools on multi in the prod variant | 02, 17 §1, F1 |
| C5 | proxy log at startup and retain: the `/embeddings` body | `encoding_format:"base64"`, no `dimensions`; there is a startup probe call `input:["test"]`; the openai 3.60.0 client decodes base64 via numpy | 05 §12, 14 §7.4, §13.1 |
| C6 | `embedding_model_id()` and `SHOW hindsight.embedding_model` for the `openai`+base URL provider and for `openrouter` | identical values; otherwise a harness deviation with a consequence for phase 1 (GUC) | 12 (reembed GUC), 14 §7.1, 17 §3.9 |
| C8 | start with `exact.env` and `exact-mock.env`, output of the resolved config (`GET …/banks/{b}/config` + a dump of `HindsightConfig`) and the startup `[WORKER_STATS]` line | all 14 §9 knobs accepted (including `1e9` in intervals); worker: `max_slots=1`, ΣR=0, `shared_pool=1` (`slots=0/1 shared=0/1`, no `reserved`); chat retries = 3, `LLM_TIMEOUT`/`REFLECT_LLM_TIMEOUT`/`*_WALL_TIMEOUT` = the profile values; otherwise disable the jobs with their flags | 07 §3.1, §3.3; 08 §3.3, §11.3; 14 §13.1; 17 §1 |
| C24 | bank import (`/transfer/import`, SciFact archive) on `exact-mock` with default observations | whether consolidation is enqueued and whether there are chat calls (`hsreplay --chat=deny` counts them); the result decides the P0.25 setup | 12 (import), 13 §4.1, 17 §3.3 |
| C14 | recall on a never-written bank; one `operation_id` in two banks | response codes recorded (expected from the plugin's comments: 404 and 409) | 15 Q, 01 §5 |
| C17 | live Python client tests (`test_main_operations.py`) against the reference on `exact-mock` | number passed/failed; decides whether `mock` is good enough for level 2 in phase 1 | 13 §2 |

* Output: `harness/checks/**`, `docs/research/18-phase0-checks.md` (sections C1–C17, C24).
* Check: `scripts/harness/run-checks.sh A` → exit code 0 (the script fails if a check has no recorded
  result; an "unexpected" result does not fail the task but requires a row in 18 and in §"Decisions to revisit").

### P0.17 Empirical checks B: dates, Postgres, exact search — CLOUD-OK, 1 d

| id | Check | Expectation / consequence | Source |
|---|---|---|---|
| C9 | `DateparserQueryAnalyzer.analyze()` over `tests/data/query_analyzer_golden.json` without the 402 zh keys + corpus queries, `QUERY_ANALYZER_LANGUAGES` = None vs `en,ru,de` | number of differing results and examples → data for Q1 (D7) | 15 §risks, 05 §6, 13 §7 |
| C10 | postgres from pg0 0.18.1 started directly under preload on Linux | `now()` = the clock file, the change follows the file on the next transaction; `vector`, `gen_random_uuid()` work | 03 §14, 14 §6.1 #8 |
| C20 | accuracy of HNSW `idx_mental_models_embedding*` for < 1000 rows **under the server's real session GUCs** (`ef_search=200`, `iterative_scan=strict_order`, `max_scan_tuples=4000`; and `ef_search=60`, `iterative_scan=off` for the retain path) | 200 random queries: top-k by index = top-k by seqscan; otherwise the index is dropped in the exact-mode DB (deviation H-3) | 05 §3, 03 §5, 14 §9, §13.1 |
| C22 | `SHOW` of all `postgresql.exact.conf` settings and the reference's session GUCs (`jit`, `pg_trgm.similarity_threshold`, `hindsight.embedding_model`) | match the expected ones; the table goes to phase 1 (03 §11 item 8) | 03 §6.2, §11 item 8; 14 §5 |
| C23 | reference start on an empty DB under `exact.env`: the DDL sequence (`log_statement=ddl`) and the resulting `pg_dump --schema-only --exclude-schema=harness` (before the `_status_log` trigger is installed) against `03-schema-public-1.3.0-dim1536.sql` (canonicalization 03 §7) | byte-equal; otherwise we record the difference between the prod freeze and the lock | 03 §7, 17 F1 |

* Output: `harness/checks/**`, sections C9–C23 in `18-phase0-checks.md`.
* Check: `scripts/harness/run-checks.sh B` → exit code 0.

### P0.18 System-tests on the reference — CLOUD-OK, 1 d

* What: a copy of `hindsight-system-tests` **from tag v1.3.0** (`git -C reference archive v1.3.0
  hindsight-system-tests`; 47831d5 has stories for fixes after 1.3.0 — #6926 pages 409, #6645
  neighbouring chunk context) in `harness/systest/`; in its `pyproject.toml` the `[tool.uv.sources]` path
  `../hindsight-clients/python` (editable; 13 §1.1) is rewritten to `../../.ref-v1.3.0/hindsight-clients/python`
  (the client from the same tag); a launch shim:
  `server.py` reads `HINDSIGHT_SYSTEST_{SERVER,WORKER,ADMIN}_CMD` instead of `uv run --project …` (13 §1.5 item 1);
  for the reference the command is a direct launch of the prod-freeze venv; a logger of the stub's request bodies
  in JSONL (13 §1.6); an autouse fixture in `conftest.py`: if `HINDSIGHT_SYSTEST_INVARIANTS_CMD` is set, after
  **every test** it runs the `always` set of P0.9 invariants (dimension from the run config — 384, not 1536) against
  the test DB and writes violation rows to `runs/systest-invariants.jsonl` with the test id (brief, level 6 "after
  each test"; phases 4–5 include it in G4.7, G5.6); a run of
  the whole suite; a baseline list `baselines/python-1.3.0/systest.json` (`{test_id: passed|failed|skipped, duration}`)
  and the run time.
* Input: 13 §1, §9, §10; 17 F1 (prod dependencies ≠ lock — some stories may fail already on Python).
* Output: `harness/systest/**`, `baselines/python-1.3.0/systest.json`, `baselines/python-1.3.0/systest-requests.jsonl.zst`.
* Check: `cd harness/systest && HINDSIGHT_SYSTEST_SERVER_CMD="…/.venv-ref/bin/python -m hindsight_api.main"
  uv run pytest tests -q --junitxml=../../runs/systest-python.xml` completes; the number of collected items is
  recounted at tag v1.3.0 (`pytest --collect-only -q | tail -1`; the 501 in 13 §12 was taken at 47831d5) and written to
  `systest.json` as the expected value for G0.12; every item has a status; a second run gives the same `passed` set
  (flakes are marked with a reason, 13 §1.6).

### P0.19a Pilot recording of the reference (for H6/H7) — MAC-ONLY (CLOUD-OK if the key is given as a secret), 0.5 d

* What: H2 on the Mac (`hsrun check-clock --profile exact --server python`); recording of every public scenario
  `corpus/{synthetic,locomo}` **without the D5 patches** in `record` mode against OpenRouter (`hsrun run --mode record
  --upstream https://openrouter.ai/api/v1`) into `recordings/pilot/` (committed, so that the CLOUD-OK tasks P0.20–P0.21
  can replay it; deleted by a commit after P0.19b), then one `replay` attempt on a fresh DB. The pilot serves only as input to P0.20: without the patches
  RP-2/RP-3 the reference may itself produce misses and different dumps (R1), and in `record` the chunk completion
  order is set by the real OpenRouter latency, not by the proxy's 150 ms (14 §7.7). Check C7 on the pilot: the chat
  body has no `temperature` and `seed`, `max_completion_tokens` ≥ 16000, `provider.require_parameters:true`,
  `response_format` `json_object` and the schema in system (soft path) for retain/consolidation, `json_schema` for
  the reflect steps (08 §2.5, §3.2; digest "gpt-6-luna"). The token spend report from the proxy log is the basis for
  the cost estimate of P0.19b and P0.26.
* Input: 14 §7, §10, §12 H5; 08 §3.2, §14; Q2, Q3.
* Output: `recordings/pilot/**`, `baselines/python-1.3.0/recording-cost.json` (pilot), section C7 in 18.
* Check: a recording exists for every scenario; replay misses and mismatches are counted and written to the
  report (there is no record = replay gate here); no recording is marked broken (client drop, P0.5).

### P0.20 Measuring determinism without patches (H6, H7) — CLOUD-OK, 1 d

* What: on the P0.19a pilot recordings: `hsrun repeat --runs 10 --profile exact --mode replay --llm-reply-delay 150ms`
  for every scenario (H6) and `--runs 5 --llm-reply-delay 0` on S13/S14 (H7); every mismatch is sorted into
  one of the classes: (a) a harness defect — fix it; (b) real nondeterminism of a value without a
  semantic effect → `volatile` with a reason; (c) nondeterminism of the reference that affects data or
  LLM requests → a D5 patch candidate. Expected (c) candidates: chunk commit order (04 §10 #1, 14 §4.1 #1),
  tie order of the graph arm (`sorted(score_map)` over a set of random UUIDs, 05 §9 #1) — it changes
  RRF and, through recall inside consolidation and reflect, the LLM request bodies (i.e. it produces replay misses
  in Python itself); the temporal-neighbour SQL `ORDER BY … LIMIT 20` without tie-breaking — it decides which links
  of weight 0.3 are written, and under a frozen clock equal `mentioned_at` within a document are common (04 §10 #5,
  §14); `document_unit_ids … ORDER BY created_at` on the resume path — the unit order for the final ANN
  (04 §10 #14).
* Input: 14 §4, §5, §12 H6–H7; 04 §10, §14; 05 §9.
* Output: `runs/h6/report.json`, `runs/h7/report.json`, a "Determinism" section in 18 with the classification.
* Check: the reports exist; every mismatch has a class; H7 explicitly answers "delay needed / not needed".

### P0.21 Reference patches (D5), volatile calibration, H6 green — CLOUD-OK, 2 d

* What: `harness/refpatch/NN-<slug>.patch` are applied by `scripts/harness/apply-refpatches.sh` to the
  installed `site-packages/hindsight_api` in `.venv-ref` (**not** to `reference/`), the hashes of the patched
  files go to `harness/refpatch/applied.lock`; a `--without NN` flag for re-measuring. A patch is introduced
  only if P0.20 showed class (c) and a test reproduces the mismatch without it. Candidates (D5): RP1
  `PYTHONHASHSEED=0` (env, already in the profile); RP2 chunk commit by `global_idx`; RP3 deterministic tie
  breaking — **by a key that is stable between runs** (not by UUID: 14 §5 — a UUID tie-break is itself random; see
  "Decisions to revisit"), including for the temporal-neighbour SQL and the resume path (04 §10 #5, #14) — the key
  is shared by the patch and Go; if there is no stable key, instead of a patch — a "multiset" policy for
  `temporal` links of weight 0.3 in `tables.yaml` with a reason; RP4 sequential groups of a multi-document retain
  (04 §10 #2) — S21+ now contains a batch without `document_id`, the patch depends on the P0.20 result. For every
  patch — a row in `docs/deviations.md` "Reference patches" with its consequence for prod. Calibration of
  `volatile`/`float_tol`/`excluded` (H8) with reasons.
  Evidence that a patch is needed is **a deterministic perturbation, not chance**: RP-2 — `hsreplay
  --reply-order=reverse` (and `perm:<seed>`) on the retain steps of S13/S14 of the pilot recording (extraction
  requests do not depend on the commit order, there are no misses); RP-3 and SQL ties — two runs with different
  `PYTHONHASHSEED` and with a permuted insertion order (`hsrun --permute-insert-order`, only for this check) on
  `exact-mock`. Criterion: without the patch, under the perturbation `hsdump diff` (or the request multiset) is not
  empty; with the patch, under the same perturbation — empty.
* Input: D5; 04 §10, §14 question 3; 05 §9; 14 §4.1, §7.7, §8.3, §12 H6–H8, §13.1, §13.2 item 4.
* Output: `harness/refpatch/**`, `scripts/harness/apply-refpatches.sh`, an updated `harness/dump/tables.yaml`,
  `runs/refpatch-proof/report.json`.
* Check: a perturbation report for every patch: without the patch — red, with the patch — green; H6 with patches on
  `exact-mock`: `hsrun repeat --runs 10` over all scenarios — `hsdump diff` is empty, the request multisets per
  step and the normalized responses are equal; on the pilot recording with patches every miss is explained by the
  patch changing the request body (P0.19b re-records such scenarios); `go test ./internal/harness/dump -run TestReasonsPresent`.

### P0.19b Final recording with patches and H5/H6 on it — MAC-ONLY for recording (CLOUD-OK for repeats), 1 d

* What: after P0.21 (D5 patches applied, `applied.lock` fixed) — recording of all public scenarios into
  `recordings/{synthetic,locomo}/**` (committed; the pilot is deleted), of the private one — into
  `recordings/private/family/` (P0.22); then `replay` on a fresh DB (H5) and `hsrun repeat --runs 10 --llm-reply-delay 150ms` (H6) for every
  scenario. The token spend report extends `recording-cost.json`.
* Input: P0.19a, P0.21; 14 §12 H5–H6; Q3 (budget for the second recording).
* Output: `recordings/{synthetic,locomo}/**`, `baselines/python-1.3.0/recording-cost.json` (pilot + final).
* Check: for every scenario `hsrun compare runs/<s>-record runs/<s>-replay` → `misses: 0`, `hsdump diff`
  empty, `responses: equal`, webhooks equal; `hallucinated_ids` = 0 or every case analyzed; H6: 10 runs —
  `hsdump diff` pairwise empty, the `(endpoint,key)` multisets per step equal; not a single broken recording.

### P0.22 Determinism on the private corpus — MAC-ONLY, 0.5 d

* What: H5 and H6 (10 runs) on `recordings/private/family` with the same patches and lists.
* Check: as in P0.19b; the report has no data text (counters and hashes only).

### P0.23 Prod-mode calibration, part 1: recall spread on one DB — CLOUD-OK (private part MAC-ONLY), 0.5 d

* What: in the phase 6 shadow Go and Python read copies of one DB, so the "top-10 ≥ 95%" threshold is calibrated by
  the recall spread on identical data. The source DB is built **under prod index settings**: replay of the final
  corpus recording with `exact.env`, but `VECTOR_INDEX_MIN_ROWS=0` (per-bank partial HNSW indexes are created when a
  bank is created, not at instance start; 05 §3.4, 14 §5, 03; prod has 3 per bank, 17 §1) → `pg_dump` → 5 fresh
  instances with the `prod` profile (real clock, normal concurrency, the server's session GUCs `ef_search=200` etc.),
  all `corpus/queries/*` queries (query embeddings — replay) → pairwise top-10 overlap (|A∩B|/10)
  and order agreement. Before the measurement `hsrun invariants` confirms exactly 3 `idx_mu_emb_*` indexes per
  bank. If Q1 = "no", the same again with `prod-py.env`.
* Input: 14 §5, §9 "Production mode", §12 H9; 03 §8 item 5; 05 §3; 17 §1, F6.
* Output: `baselines/python-1.3.0/prodmode-recall-variance.json` (distribution, p1/p5/min, proposed threshold).
* Check: the file exists, ≥ 10 run pairs × all queries; the index invariant is green in the source DB; threshold =
  min(p5 of the pairwise overlap, 0.95) recorded with the formula.

### P0.24 Prod-mode calibration, part 2: spread with a live LLM — MAC-ONLY, 1 d

* What: 3 (per Q3 — up to 5) live runs of the `synthetic` corpus and the private one with `prod.env` (each in
  `record` mode into `recordings/prodmode/run-k/`, the private one — into `recordings/private/prodmode/`): facts per
  document, Jaccard of entity names, number of observations, top-10 overlap per query, invariants.
* Input: 14 §9, §12 H9; 04 §10 "Production mode"; 06 (consolidation is nondeterministic with a live model).
* Output: `baselines/python-1.3.0/prodmode-e2e-variance.json`.
* Check: the file exists, min/median/max and a proposed tolerance for every metric; invariants 0 in all runs.

### P0.25a SciFact and recall cases: embeddings recording — MAC-ONLY (CLOUD-OK if the key is given as a secret), 0.25 d

* What: the reference with `prod.env` without the clock, embeddings through the proxy in `record`, chat — `hsreplay --chat=deny`
  (any chat call → 403 and a counter): import of SciFact (1,812 facts) and the 19 recall-case archives + 50 SciFact
  queries once → `recordings/evals/emb/**` (committed: public data). If C24 showed that import
  enqueues consolidation: for the eval banks, before import, `PATCH …/config` with `enable_observations=false`
  (a bank override, row H-12 in "Harness"); otherwise paid gpt-6-luna calls during recording and misses with
  retries in replay (13 §4.1, 12 import, 17 §3.3).
* Check: number of chat calls = 0; the recording exists; `recording-cost.json` extended.

### P0.25b Quality: BEIR SciFact and 19 recall cases in the prod config — CLOUD-OK, 0.75 d

* What: the same reference and the same bank setting, `hsreplay --mode replay --chat=deny`, 5 runs:
  `cd reference/hindsight-system-evals && HINDSIGHT_EVAL_LLM_PROVIDER=none HINDSIGHT_EVAL_LLM_MODEL=none
  uv run pytest tests evals/recall -k benchmark_beir --api-url $URL --retrieval-output out-k.json` and
  `… uv run pytest evals/recall --full -k test_recall --api-url $URL` (13 §4.1, §9). Plus 2 runs with
  `VECTOR_INDEX_MIN_ROWS=1000000000`, to check whether HNSW explains the bimodality (13 §4.1).
  (The evals run from their own `uv.lock` at tag v1.3.0 — this is the client, not the reference.) If Q1 = "no", the
  5 runs are repeated with `prod-py.env`.
* Input: 13 §4.1, §9; 17 §1 (reranker off, BM25 off); C24.
* Output: `baselines/python-1.3.0/scifact.json` (all metrics × 7 runs), `recall-cases.json`.
* Check: the files exist; for SciFact min/max nDCG@10, MAP@10, Recall@10 over 5 runs are recorded; the number of
  chat calls and misses = 0 in all runs; the upstream thresholds (nDCG@10 ≥ 0.83 etc.) are **not**
  gates — they are only recorded.

### P0.26 Quality: AMB LoCoMo and LongMemEval — MAC-ONLY, 1.25 d

* What: first a **cost estimate** without model calls: `tools/evals/amb_cost.py` counts the dataset tokens per
  split (o200k_base) and multiplies by the tokens per retain chunk measured in P0.19a (input+reasoning+output) and by
  consolidation → `baselines/python-1.3.0/amb-cost-estimate.json` with a dollar sum; the sum goes to Q3, and
  the launch waits for consent (until then — the default size: LoCoMo10 + one LongMemEval category
  `--query-limit 20`). Then: pin the AMB commit (`--amb-ref <sha>`, 13 §4.3); the reference with `prod.env`,
  LLM/embeddings through the proxy in `record` (`recordings/private/amb/` — because of size, not privacy);
  `uv run run-amb --dataset locomo --split locomo10 --api-url $URL --amb-ref <sha>` and `uv run run-amb --dataset
  longmemeval --split s --api-url $URL --amb-ref <sha> -- --category single-session-user --query-limit 20`
  (more — only per Q3); Gemini judge. Stop with a report if the spend exceeds the estimate twofold.
* Input: 13 §4.3; 15 (licenses: LoCoMo CC BY-NC 4.0, AMB without a license — do not vendor); P0.19a (tokens).
* Output: `amb-cost-estimate.json`, `baselines/python-1.3.0/amb-locomo.json`, `amb-longmemeval.json` (per-question
  accuracy, bootstrap 95% CI, AMB sha, token spend).
* Check: the cost estimate exists before the first paid call; the files exist and contain the AMB sha, the number of
  questions, the share correct and the CI; actual spend ≤ 2× the estimate.

### P0.27 Phase gate: double clean run and report — CLOUD-OK (private part MAC-ONLY), 0.5 d

* What: `scripts/harness/phase0-gate.sh` runs all of §5 on a clean clone and writes
  `runs/gate/<ts>/gate-summary.json`; it is run twice; the phase report (gates, token spend, deviations,
  open questions) goes into the PR description.
* Check: `scripts/harness/phase0-gate.sh --twice` → exit code 0 (see §5, G0.13).

## 5. Phase gates

The phase is closed when `scripts/harness/phase0-gate.sh --twice` exits with code 0 on a clean clone in the
Linux sandbox (public corpus) and on the Mac (private corpus, `--private` flag). The script runs items
G0.1–G0.12, writes `gate-summary.json`, then repeats everything from scratch (a new DB directory; a new venv is not
needed) and compares (G0.13).

| # | What | Command | Green if | Comparison type |
|---|---|---|---|---|
| G0.1 | Harness unit/property tests (H3, H4) | `go test ./internal/clock/... ./internal/harness/... ./cmd/...` and `go test ./internal/harness/replay -run '^$' -fuzz=FuzzEmbeddingRebatch -fuzztime=60s` | all tests green; H4: 1000 UUID permutations + a time shift → `hsdump diff` is empty (for a fixture without groups of interchangeable rows — byte for byte) | exact |
| G0.2 | Clock (H1, H2) | `hsrun check-clock --profile exact --server python` (Linux; on the Mac too) | PG `now()` = file = Python = `hsclockprobe`; a 1 d shift is seen exactly by all; launching through `/bin/sh` is refused | exact |
| G0.3 | Reference environment | `scripts/harness/doctor.sh` against `harness/ref/doctor.expected.json` | freeze = prod freeze (17 Appendix A) with the listed exceptions; `hindsight-api-slim` 1.3.0 from the PyPI wheel, file sha256 = `harness/ref/hindsight_api.sha256` (= prod per P0.15) plus the patches' `applied.lock`; PG 18.7, vector 0.8.7 | exact |
| G0.4 | Prompts | `$REF_PY -I tools/prompts/extract.py --check` | lock sha256 = files; 0 uncovered literals ≥ 200 bytes; the 11 anchors from `steps.py` are present | exact (bytes) |
| G0.5 | Golden renders | `$REF_PY -I tools/prompts/render_goldens.py --check` | ≥ 380 cases; regeneration is byte-identical; flag coverage is complete | exact (bytes) |
| G0.6 | Schemas, tools, MCP | `$REF_PY -I tools/schemas/dump_schemas.py --check` | regeneration is byte-identical; number of variants = expected | exact (bytes) |
| G0.7 | Oracle | `$REF_PY -I tools/pyoracle/selftest.py && go test ./internal/harness/oracle` | all registry functions answer; 10,000 calls without a protocol failure | exact |
| G0.8 | Recording = replay (H5) | `hsrun run --mode replay` for every scenario and `hsrun compare` with the recording run | on the P0.19b final recordings: `misses.jsonl` is empty (including the `startup` pseudo-step); `hsdump diff` is empty; responses and webhooks are equal | dumps — `hsdump diff` with the `tables.yaml` policies; responses per 14 §8.4 |
| G0.9 | 10 identical runs (H6) | `hsrun repeat --runs 10 --profile exact --mode replay --llm-reply-delay 150ms` for every scenario | `hsdump diff` pairwise empty in all 10 (this is the only criterion, not the sha256 of files); the `(endpoint,key)` multiset is the same for every step; responses are equal | dumps and request multisets — exact; `memory_links`, `llm_requests` (shortened tuples), groups of interchangeable rows — as multisets; score in responses — tolerance 1e-9, groups of equal score — multisets; `float_tol` columns — 1e-12 rel. |
| G0.10 | Delay (H7) and volatile list (H8) | `hsrun repeat --runs 5 --llm-reply-delay 0 --scenario S13,S14`; `go test ./internal/harness/dump -run TestReasonsPresent` | the H7 report contains the conclusion "needed/not needed"; every `volatile`/`float_tol`/`excluded` entry has a reason; `runs/refpatch-proof/report.json`: every D5 patch under a deterministic perturbation (`--reply-order`, different `PYTHONHASHSEED`, insertion permutation) is red without the patch and green with it | report; exact |
| G0.11 | Invariants | the `invariants` step after every scenario of all G0.8–G0.9 runs + the `_status_log` check | 0 rows for every invariant (semantic self-links — exactly one per non-observation unit; no cross-schema references; no `pending` with a future `next_retry_at`); only allowed status transitions | exact |
| G0.12 | Baselines and checks recorded | `scripts/harness/check-baselines.sh` | exist and pass the JSON schema: `systest.json` (number of items = the count recounted at tag v1.3.0 in P0.18), `scifact.json` (≥ 5 runs), `recall-cases.json`, `amb-cost-estimate.json`, `amb-locomo.json`, `amb-longmemeval.json`, `prodmode-recall-variance.json`, `prodmode-e2e-variance.json`, `recording-cost.json`; `18-phase0-checks.md` has a result for C1–C24 and the "Delta v1.3.0..47831d5" section; every "unexpected" result has a row in `docs/deviations.md` or in "Decisions to revisit" | presence + schema; the numbers themselves are statistical, not thresholds |
| G0.13 | Twice in a row | `phase0-gate.sh --twice` | `hsdump diff` between the dumps of the two runs is empty for every scenario; the number of misses (0) and invariant counters (0) are equal; the sha256 of byte-deterministic artifacts are equal: `prompts/manifest.lock.json`, `testdata/prompts/golden/**`, `testdata/schemas/**`, `testdata/mcp/**` | dumps — `hsdump diff`; artifacts — exact (bytes) |

What is **not** a phase 0 gate, although it is recorded: absolute SciFact/AMB values (the "no worse"
comparison is in phases 3 and 6), upstream thresholds for BEIR (13 §4.1), the system-tests pass rate (this is the
baseline that phases 4–5 compare Go against), prod-mode results (these are input for the phase 6 thresholds).

Statistical values that phase 0 passes on:

* the phase 6 shadow threshold for top-10 = `min(p5 of the pairwise top-10 overlap from P0.23, 0.95)`;
* prod-mode tolerances (facts/entities/observations) — the pairwise `min` from P0.24 minus 0.05;
* "no worse" for SciFact: Go metric ≥ Python `min` over 5 runs; for AMB: Go share correct ≥ the lower bound of
  Python's 95% CI.

## 6. Deviations the phase expects to record

In `docs/deviations.md`, the sections "Harness" (harness only, no effect on prod or the Go server) and "Reference
patches" (D5). Rows appear before the gates accept them (D12).

| # | Section | Original / prod | In the harness | Reason | What pins it |
|---|---|---|---|---|---|
| H-1 | Harness | embeddings via the `openrouter` provider (hard-coded URL) | provider `openai` + `EMBEDDINGS_OPENAI_BASE_URL` pointing at the proxy | `openrouter` cannot be redirected (14 §7.1) | C5, C6 |
| H-2 | Harness | `QUERY_ANALYZER_LANGUAGES` not set (all ~205 locales, 17 F2) | `en,ru,de` in the reference recordings | D7; Go ports only ru/en/de | C9 (number of changed answers) |
| H-3 | Harness | prod concurrency and timeouts | the exact-mode knobs of 14 §9 (concurrency 1, `WORKER_MAX_SLOTS=1` and `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`, embedding and worker retries 0 — chat retries as in prod, `VECTOR_INDEX_MIN_ROWS=1e9`, intervals `1e9`, PG timeouts 0; `LLM_TIMEOUT`/`REFLECT_LLM_TIMEOUT` 900 s and `*_WALL_TIMEOUT` 3600 s; if C20 fails — without `idx_mental_models_embedding*`) | determinism; none of the knobs reaches the request bodies | `exact.env`, C8, C20 |
| H-4 | Harness | — | LLM reply delay of 150 ms in the proxy | chunk completion order (14 §4.1 #1) | H7 |
| H-5 | Harness | venv from `pip` without a lock | venv from the prod freeze; `hindsight-api-slim==1.3.0` from PyPI (not the 47831d5 submodule), sha256 = prod; Python 3.12.3; PG 18.7 from pg0 0.18.1 (or PGDG — then the version) | reference = prod, not `uv.lock` and not HEAD (17 F1, Appendix A) | G0.3, P0.15 |
| H-6 | Harness | — | tables `audit_log`, `bank_stats_cache`, `file_storage`, `attachments`, `kb_*` outside the exact dump; `llm_requests` — multiset; `error_message` — error class | deferred features, TTL cache, Python tracebacks (14 §8.1; 07 F9) | `tables.yaml` with reasons |
| H-7 | Harness | Python accepts lone surrogates | the oracle and fuzzing do not send them | JSON protocol and Go strings (09 §5.2; 04 §11) | oracle seeds |
| H-8 | Harness | the clock in prompt rendering is real | the prompt goldens pin the clock by substituting `reflect.prompts.datetime` | goldens independent of the host (09 §5.2) | G0.5 |
| H-9 | Harness | the MCP goldens in `02-mcp-goldens` were captured on fastmcp 3.4.11 | the contract is the ones captured on the prod version 4.2.6 | 17 F1 | C4, G0.6 |
| H-10 | Harness | 402 zh keys in `query_analyzer_golden.json` | excluded from the checks | Chinese rules are out of scope (brief) | C9 |
| H-11 | Deviation (Go, phase 5) | prod MCP serves 49 tools, including 10 KB tools (17 §1) | Go hides the KB tools; the contract is the golden `testdata/mcp/kb-off/` | knowledge banks are out of scope (D9) | C4, P0.12 |
| H-12 | Harness (if C24 shows consolidation on import) | eval banks with the default `enable_observations` | `enable_observations=false` for the SciFact/recall-case eval banks | no paid and non-reproducible chat calls in the recall measurements | C24, P0.25a |
| H-13 | Harness | system tests at 47831d5 | a copy from tag v1.3.0, client path rewritten | reference = 1.3.0 | P0.18 |
| RP-1 | Reference patches | the Python hash seed is random | `PYTHONHASHSEED=0` | `set`/`frozenset` order (05 §9 #1–2) | profile; effect on prod: none (tie order only) |
| RP-2 | Reference patches (if P0.20 shows it) | chunk commit in completion order | in `global_idx` order | 04 §10 #1; Go always does this | under `--reply-order=reverse` red without the patch, green with it |
| RP-3 | Reference patches (if shown) | ties of the graph arm, temporal-neighbour SQL `LIMIT 20`, `document_unit_ids ORDER BY created_at` and other `LIMIT`s without a tie-break | tie-break by a key stable between runs, shared with Go (or a "multiset" policy for `temporal` of weight 0.3) | 04 §10 #5, #14; 05 §9 #1, #3–4; 14 §5 | with two `PYTHONHASHSEED` values / insertion permutation red without the patch, green with it |
| RP-4 | Reference patches (if needed) | groups of a multi-document retain in parallel (`Semaphore(8)`) | sequentially | 04 §10 #2 | `--reply-order` perturbation on the S21 batch red without the patch, green with it |
| FC-1 | Fix candidates (D12, reproduce by default) | a semantic self-link on every world/experience unit | reproduced; invariant "one per unit" | 17 F4, 04 §8.3 | G0.11 |
| FC-2 | Fix candidates | queue findings F1–F12 | reproduced; in phase 0 only listed with a reference to 07 §11 | D12 | — |

If C1, C3, C23 or C17 give an unexpected result, each such finding becomes a row too (stating
which phase changes the plan).

## 7. Risks and fallbacks

| # | Risk | Probability / weight | Fallback |
|---|---|---|---|
| R1 | Python itself is not reproducible: chunk commit in completion order (04 §10 #1, 14 §4.1 #1) and graph-arm ties by random UUIDs (05 §9 #1) give different dumps and even replay misses in Python (recall inside consolidation and reflect changes the request body). A 150 ms delay may not help on a loaded VM (14 §13.2 item 4) | high / blocks the gates | the pilot recording P0.19a is for measurement only, the record = replay gate runs on the final recording P0.19b after the patches; patches RP-2/RP-3 on the copy in the venv (D5); if the RP-2 patch is unstable — exact gates only on single-chunk documents, multi-chunk ones compared as sets (14 §13.1); the delay is a parameter, H7 measures it |
| R2 | The prod freeze does not install on Linux/aarch64 or macOS (platform wheels: onnxruntime 1.32.0, pg0-embedded, uvloop) or contradicts itself | medium | install with `--no-deps` everything that installs; for missing ones — the nearest version, recorded in H-5; packages critical for behaviour (fastapi, starlette, pydantic, pydantic_core, openai, dateparser, regex, toktok-rs, asyncpg, fastmcp, mcp) — exact versions only, otherwise the task is red |
| R3 | The cloud sandbox has no network to PGDG/OpenRouter, or libfaketime does not work (seccomp, static binaries) | medium | PG from the pg0 wheel; recording only on the Mac, committed recordings go to the cloud; the fallback without libfaketime from 14 §6.2 item 5 (`time-machine` + `harness.now()`), with a deviation recorded |
| R4 | Cost: gpt-6-luna is a reasoning model (`max_completion_tokens` ≥ 16000), two corpus recordings (pilot + final), AMB and H9 with a live model | medium | budget limit (Q3); synthetics first (roughly ~2–5 M tokens per recording of the extended corpus — S21+ and S30 add ~40% to the former ~140 extractions, ~60 consolidations, ~10 reflects; recorded twice); AMB — only after the P0.26 cost estimate from the pilot tokens; H9 — 3 runs instead of 5, LongMemEval one category with `--query-limit 20` |
| R5 | Under a frozen clock PG timeouts do not fire; a hung query hangs the run (14 §6.2 item 4) | medium | run timeouts in `hsrun` on the monotonic clock; scenarios without lock waits |
| R6 | Private data leaking into git (texts in embedding fixtures, dumps, `runs/**` of private runs) | low / severe | `.gitignore` (`/runs/`, `/.venv-ref/`, `baselines/**/private*`), pre-commit `guard-private.sh` (any file under `runs/`, sentence hashes of the private corpus), `emb/*.json` without text for the private corpus (14 §7.8); reports with counters only |
| R7 | Per-request UUID labels break if the model quotes ids that were not in the request (14 §13.1) | low | `hallucinated_ids` counter; every case analyzed in P0.19a/b |
| R8 | The accuracy of HNSW `idx_mental_models_embedding*` under the server's session GUCs (`ef_search=200`/`60`) is not guaranteed | low | C20 under the real GUCs; on failure the index is dropped in the harness DB for exact scenarios (H-3) |
| R13 | The PyPI wheel `hindsight-api-slim==1.3.0` does not match the files on familyclaw by sha256 | low | the reference is built from the prod files (read-only rsync of site-packages), row H-5 |
| R14 | Under a frozen clock a task with `next_retry_at` in the future never matures | medium | fast failure of `hsrun` with the operation name; `advance_clock_past_retry` in retry scenarios; invariant G0.11 |
| R9 | The prod library versions change what the notes captured from the lock: OpenAPI (FastAPI 0.165), MCP (fastmcp 4.2.6), 422, Pydantic 2.14.4 schemas | high that something changes | everything is recaptured on the prod freeze (P0.12, C3, C4, C23); differences are input for phase 1 and "Decisions to revisit" |
| R10 | System-tests partly fail already on Python with the prod freeze (their CI installs the lock) | medium | this is a baseline, not a gate; Go in phases 4–5 is compared with it by the `passed` set |
| R11 | The SciFact bimodality is not explained by HNSW and remains in replay | medium | 5+2 runs; "no worse" is phrased as a range (13 §4.1) |
| R12 | AMB `main` moves ahead (13 §4.3) | high without a pin | `--amb-ref <sha>` in every run; sha in the baselines |

## 8. Questions for the user

Only what changes the work. Until an answer, the plan follows the defaults stated in each item.

1. **Q1 (D7). Switch the familyclaw prod to `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de` now?**
   If yes — prod matches what Go reproduces, and the phase 6 shadow is fair. If no — the reference recordings run
   with `en,ru,de` (H-2), and the shadow compares Go with prod Python, which parses dates differently. C9 gives the
   data for the decision (how many answers change). Default: leave prod alone, reference — `en,ru,de`.
   **Answer: yes, done.** Since 2026-12-04 16:31 UTC familyclaw runs with
   `HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de` (17 §1); prod matches the reference, H-2 stays in
   `docs/deviations.md` for history only.
2. **Q2. Give the OpenRouter and Gemini keys to the cloud sandbox as secrets (and is egress to
   `openrouter.ai` allowed)?** Yes — P0.19a/b, P0.25a (embeddings recording), P0.26 and P0.24 (without the private
   corpus) become CLOUD-OK, the Mac is involved only for the private corpus. No — these tasks wait for a session on
   the Mac. Default: no.
   **Answer: no; recordings run on the Mac with the prod OpenRouter key.** There is no Gemini key: the AMB judge is
   Gemini via OpenRouter, public data only (the user agreed, P0.26).
3. **Q3. Budget for recording and evaluations.** A ceiling in dollars (or tokens) is needed for: two corpus
   recordings (pilot P0.19a and final P0.19b), H9 (3 or 5 live runs), AMB LoCoMo10 in full or a slice, LongMemEval.
   The dollar estimate for AMB will appear in P0.26 (from the pilot tokens) before the first paid call.
   Default: two corpus recordings + 3 H9 runs + LoCoMo10 + one LongMemEval category
   (`single-session-user`, `--query-limit 20`); more — only after an answer; stop with a report if the spend
   exceeds the estimate twofold.
   **Answer: $10 for all of phase 0; raised to $14 on 2026-12-05 (hard, do not raise further).** AMB: LongMemEval —
   default size (20 questions), LoCoMo — 6 of 10 conversations (P0.26, H-29); this is the accepted phase 0 baseline.
4. **Q4. Anonymize the private copy of the `family` bank?** The brief says "anonymized copy", and 17 says that
   real data is allowed outside git. Anonymization (replacing names while keeping ru/de morphology) is a separate
   day of work and changes entity-resolution behaviour. Default: no anonymization, only outside git.
5. **Q5 (D9). Port `/transfer/import` to Go before phase 3?** The SciFact and 19 recall-case gates load
   data through import, and import runs the facts through the retain pipeline (12, 13 §4.1). Options: (a) import in
   Go after phase 2 — then the phase 3 SciFact gates check import too; (b) Python seeds the bank for Go on a shared
   DB — only recall is checked. Phase 0 does not depend on the answer (the baselines are on Python); the plan of
   phases 2–3 changes. Default: (b) for phase 3, import — together with transfer later.

## 9. Starter prompt for an autonomous session

```
You are executing phase 0 of the Hindsight 1.3.0 port to Go. Plan: docs/plan/phase-0-harness.md — read it in full,
then the notes the current task refers to (docs/research/NN-*.md, the § given).
Rules:
- Phase 0 only. Do not write Go server code: only cmd/hs*, internal/clock, internal/harness/**,
  tools/**, harness/**, scripts/harness/**, corpus/**, testdata/**, prompts/**, recordings/**, baselines/** are allowed.
- Never change reference/; reference patches only as harness/refpatch/*.patch applied to the copy in .venv-ref.
- Take the next task P0.k whose dependencies are done; do not start a task marked MAC-ONLY in the cloud.
- A task is closed only when its "Check" has passed; attach the command output to the commit.
- Prompts byte for byte; all sorts stable; time only through internal/clock.
- Any difference is accepted only after a row in docs/deviations.md; the results of the C* checks go to
  docs/research/18-phase0-checks.md.
- Do not commit private data (corpus/private, recordings/private, *.dump); run
  scripts/harness/guard-private.sh before committing.
- The reference is the PyPI wheel hindsight-api-slim==1.3.0 and tag v1.3.0, not the submodule HEAD (47831d5).
- Dump equality only through `hsdump diff`; the record = replay gate only on the final recording P0.19b.
- Write assumptions into the PR description; questions Q1–Q5 from §8 do not block — follow the defaults.
- End of phase: scripts/harness/phase0-gate.sh --twice green; a report (gates G0.1–G0.13, token spend,
  deviations, open questions) — and stop.
```

## Appendix A. Decisions to revisit

1. **D5: "id tie-breakers on LIMIT queries" is not enough.** Breaking ties by `id` is itself random between runs,
   because ids are `gen_random_uuid()`/`uuid4` (14 §5: "an id tiebreak is itself random (UUIDs) across runs").
   Ties that affect data (graph arm → RRF → recall inside consolidation/reflect → LLM request body; 05 §9 #1) need a
   key that is stable between runs (for example `(score, created_at, text)` or a hash of the text), the same in the
   Python patch and in Go. Ties that affect only output order (`ORDER BY created_at, id` in lists) need no patch —
   groups of equals are compared (14 §8.4). I propose rephrasing D5: "deterministic tie-breaks by a key stable
   between runs, and only where P0.20 showed an effect on data or requests".
2. **D5: the chunk commit order patch — by measurement, not up front.** 14 §13.1 prefers a delay in the proxy
   (patching a nested closure requires editing the reference source), 04 §10 #1 prefers a patch. Plan: first H6/H7
   without a patch, the RP-2 patch only if H6 is red; any patch is proven by a deterministic perturbation (red
   without the patch, green with it; P0.21), not by a random `--without` repeat.
3. **D6: Postgres from the pg0 0.18.1 wheel, not apt PGDG.** The same binaries as in prod (PG 18.7, pgvector
   0.8.7; 03 §4, 17 §2), on Linux and Mac, without access to PGDG; PGDG is the fallback. The launch is still direct,
   without `pg0://` and `pg_ctl` (14 §6.2 item 1).
4. **D3 "Serve upstream openapi.json verbatim" — revisit after C3.** Prod runs on FastAPI 0.165.0
   and pydantic 2.14.4, while the committed `openapi.json` was generated by the lock environment (FastAPI 0.136.3).
   If C3 shows a difference, the contract for phase 1 should be the `openapi.json` served by the reference with the
   prod freeze (that is what Hermes sees), not the file from `hindsight-docs`.
5. **D7 and the phase 6 shadow.** Until prod is switched to `en,ru,de` (Q1), the shadow compares Go with Python in a
   different configuration; moreover there is almost no organic traffic (17 F6: 3–5 recalls a day, mostly empty; 0
   reflects). I propose that the phase 6 shadow runs the query set from P0.15/P0.23 against two DB copies, not
   only mirrors traffic; the threshold comes from P0.23, not a fixed 95%.
6. **D10: reflect is not observed in prod** (17 F6: 0 calls ever). In phase 0 it is recorded (S20),
   but for the "prod-path first" order in the following phases reflect can be moved after consolidation and the
   recall shadow — the decision is up to the planners of phases 4–6.
7. **D2: `internal/clock` moves to phase 0** (the other D2 packages — phase 1): the clock file format is a harness
   contract, and H1 must check the Go side already now (14 §12 H1). Size ~150 lines.
8. **Brief: "Phase 0 — 1 wk"** — by the notes ≈34.25 agent-days (≈3.5 calendar weeks with 2–3 parallel
   sessions); rationale — §3.1.
9. **Brief: "reference … pinned at 47831d5 … v1.3.0".** 47831d5 is `v1.3.0` + 12 api-slim commits, prod
   runs on the 1.3.0 wheel. The submodule stays at 47831d5 (the notes' line numbers refer to it), the behavioural
   reference is the PyPI wheel and tag v1.3.0; corrections to the notes — the "Delta" section in 18 (P0.2).
10. **H-C3: which bytes Go serves on `/openapi.json` (C3 outcome for item 4).** C3 showed a difference: prod (FastAPI
    0.165.0) describes four multipart upload fields as `"contentMediaType": "application/octet-stream"`, while the
    committed `hindsight-docs/static/openapi.json` describes them as `"format": "binary"`; the rest, including key
    order, matches (18 §C3, `testdata/openapi/served-vs-committed.diff`). I propose making the phase 1 (G1) contract
    the document served by the reference with the prod freeze (the one prod clients see), not the file from
    `hindsight-docs`; rephrase D3 accordingly. The decision is up to the phase 1 planner.
11. **H-C17: live client tests as level 2 of the phase 1 ladder — only under MockLLM.** Upstream runs
    `hindsight-clients/python/tests/test_main_operations.py` with a real LLM and embedder; on `exact-mock`
    27 of 42 pass (18 §C17): 10 recall tests fail on the devstub lexical vectors under the 0.3 threshold, 2
    structured reflect tests — on MockLLM's `{"mock": true}`, 3 knowledge bank tests — without a local embedder
    (`torch`, D9). I propose: the 27 are the level 2 gate; the 10 recall tests — with `SEMANTIC_MIN_SIMILARITY=0` on
    both servers or on recorded embeddings; structured reflect — on recorded fixtures; knowledge banks — out of scope.
    The decision is up to the phase 1 planner.

## Review: accepted and rejected comments

The R-n numbers are the order of comments in the input review list. Each one was checked against the cited notes
(and, where possible, against `git -C reference` and `.gitignore`).

| id | Where | Decision | Reason (one line) |
|---|---|---|---|
| R-1 (blocker) | P0.2, §1 item 1, H-5 | accepted | `git describe` = `…v2.0.0-1-g47831d5c3`, `git log v1.3.0..HEAD -- hindsight-api-slim` = 12 commits (including prompt 00c9d19e2); the reference is the PyPI 1.3.0 wheel with a sha256 check against prod (P0.15), a delta audit of the notes (P0.2 item 2a), system-tests from the tag; we do not re-pin the submodule, so as not to break the notes' quotes. |
| R-2 (blocker) | P0.19–P0.21, G0.8 | accepted | Without patches R1 produces misses in Python itself, and the patches change request bodies; the recording is split into the pilot P0.19a (measurement only) and the final P0.19b after P0.21 with the record = replay and H6 gates. |
| R-3 | `exact.env` | accepted | 07 §3.1/§3.3: the reserve `{consolidation: 2}` with `max_slots=1` gives `shared_pool=0`; added `WORKER_CONSOLIDATION_RESERVED_SLOTS=0`, C8 checks `[WORKER_STATS]`, H-3 updated. |
| R-4 | P0.8, G0.11 | accepted | 07 §4.2–4.3, F8: `next_retry_at = now+Δ` never matures under a frozen clock; fast failure of `hsrun`, the `advance_clock_past_retry` step, an invariant after quiescence, `WORKER_MAX_RETRIES=0`. |
| R-5 | P0.8, P0.14 S15 | accepted | 07 §3.2/§3.7: append merging depends on the 50 ms poll; auto-quiescence after mutating steps, S15a without merging, S15b with deterministic merging via `WORKER_ENABLED=false` + restart. |
| R-6 | P0.21, G0.9, G0.13 | accepted | The 14 §8.2–8.4 policies allow byte differences with equality under the comparator; the only dump criterion is `hsdump diff`, sha256 only for byte-deterministic artifacts (the first fix option was chosen, group canonicalization is not needed). |
| R-7 | P0.1, R6 | accepted | `.gitignore` contains `*.out` and does not contain `/runs/`, `/.venv-ref/`; added an exception for goldens, new ignores, a ban on `runs/` and a hash check of private lines in `guard-private.sh`, a `git check-ignore` self-test. |
| R-8 | P0.4/P0.5, P0.8, C5 | accepted | 10 §1032–1074 and 05 §12: the `"Say 'ok'"` and `input:["test"]` probes on every start; a `startup` pseudo-step with a separate fixture and a counter reset, a test, `restart_server` in the smoke scenario. |
| R-9 | `exact.env`, P0.5 | accepted | 08 §3.3, §11.3; 14 §4.3, §7.5: chat retries returned to the prod default (a 403 fails immediately anyway), LLM/wall timeouts raised (H-3), a client drop in `record` fails the recording; embeddings and the worker stay at 0 retries. |
| R-10 | P0.14, §1 | partly accepted | All rows of 04 §13 item 3, the D10 prod path (S30 with error injection and `retry_operation`) and the webhook receiver were added to phase 0; the MM/pages/directives/deletions/curation/config/lists scenarios are recorded by phases 4–5 (≈0.5 MAC-ONLY day per phase, §1 item 9, §3.1). |
| R-11 | P0.14 | accepted | 01 and the digest: the SDK sends explicit `null` in `include`; the Hermes-path bodies are captured from `hindsight-client` 1.3.0 via `hsrun capture`, `lint-corpus` compares the bytes. |
| R-12 | P0.21, G0.10 | accepted | 14 §7.7, §13.2 item 4: the delay makes the order likely, not guaranteed; the patches are proven by a deterministic perturbation (`--reply-order`, different `PYTHONHASHSEED`, insertion permutation). |
| R-13 | P0.23 | accepted | 05 §3.4, 14 §5: per-bank HNSW indexes are created when a bank is created; the source DB is built with `VECTOR_INDEX_MIN_ROWS=0`, the "3 indexes per bank" invariant before the measurement, the server's session GUCs. |
| R-14 | P0.3, C20, H-3 | accepted | 05 §3, 03 §5: the server sets `ef_search=200`/`60` on every connection; `ALTER DATABASE … ef_search=1000` removed, C20 under the real GUCs, on failure the index is dropped as a deviation. |
| R-15 | P0.9, P0.6, C23 | accepted | The trigger and `_status_log` moved to the `harness` schema, excluded from `hsdump` and from the `pg_dump` comparison; the completeness test filters `schemaname`. |
| R-16 | P0.20, RP-3 | accepted | 04 §10 #5, #14 and §14: the ties of the temporal-neighbour SQL and the resume path added to the expected candidates and to RP-3 (a stable key shared with Go, or a "multiset" policy). |
| R-17 | `exact-mock.env`, devstub | accepted | 13 §1.3: the `[a-z0-9]` tokenizer collapses Cyrillic/umlauts onto one axis; a devstub with a Unicode tokenizer and hash dimensions, separate from the system-tests stub, with an S10≠S11 test. |
| R-18 | P0.25, §8 | accepted | 17 §3.3 (auto-consolidation on), 12 (import through the retain pipeline): check C24, `--chat=deny`, if needed `enable_observations=false` for the eval banks (H-12), P0.25 split into a MAC-ONLY recording and CLOUD-OK measurements, Q5 about import. |
| R-19 | P0.18 | accepted | `[tool.uv.sources]` in `pyproject.toml` points to `../hindsight-clients/python`, and `git log v1.3.0..HEAD -- hindsight-system-tests` contains #6926; a copy from the tag, path rewritten, the number of items recounted. |
| R-20 | §3.1, dependency table | accepted | The sum of the headings was 29.0, the path did not follow the table; the path and MAC-ONLY recomputed from the new table (16.5 and 5.5 agent-days), P0.12 depends on P0.3. |
| R-21 | P0.1 `.golangci.yml` | accepted | The harness needs the real clock (proxy log, R5); `forbidigo` limited to server packages, a linter self-test added. |
| R-22 | P0.9, §1 | accepted | The brief (level 6) requires a cross-schema invariant and a nightly read-only run; the invariant and the launchd job in P0.15 were added (not deferred — it is a script and a plist). |
| R-23 | §4 `prod.env`, P0.15 | accepted | `prod.env` spelled out by variable (keeps H-1, H-2, RP-1, `TZ=UTC`), a `prod-py.env` variant if Q1 = "no", a check of the prod time zone in P0.15. |
| R-24 | P0.12, C4 | accepted | 17 §1: prod serves the KB tools; goldens in two variants, row H-11 before `kb-off` becomes a Go contract. |

Result: 24 accepted (one partly, R-10), 0 rejected. New phase estimate: ≈34.25 agent-days sequentially,
critical path ≈16.5, MAC-ONLY ≈5.5; ≈6.05k lines of Go + ≈3.1k lines of Go tests + ~2.7k lines of Python/SQL/sh.
