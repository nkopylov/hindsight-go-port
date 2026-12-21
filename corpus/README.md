# Corpus

Scenarios that `hsrun run|repeat` plays against the server under test (format: `internal/harness/scenario`,
plan P0.8), and the inputs they reference. All texts are invented; no real people. LoCoMo is a public
dataset under CC BY-NC 4.0 (see `NOTICE.md`).

| Directory | What |
|---|---|
| `smoke/` | S00, S01: harness smoke tests (P0.8) |
| `synthetic/` | S10–S30: ru/de/en retain, chunking, append and fold, delta, entities, dates, tags, reflect, Hermes path |
| `locomo/` | L01: LoCoMo sample, sessions 1–6, one session per document, its qa as recall steps |
| `retain/` | R01–R53: phase-2 retain corpus (P2.1), retain only, no recall steps; see "Retain corpus" |
| `retain-modes/` | RM01–RM13: non-default retain configurations (P2.34); see "Retain corpus" |
| `retain/curation-*` | `PATCH /memories/{id}` and document reprocess (P5.32), one scenario per kind of edit; hand-written, MockLLM gate (G2.3) and hybrid gate only, no recordings |
| `queries/` | recall query sets: `synthetic.yaml` (≥ 60, ru/de/en), `locomo.yaml` (qa of sessions 1–6) |
| `sdk-bodies/` | requests captured from hindsight-client 1.3.0: templates per call shape and `steps/<scenario>.json` |
| `private/` | familyclaw copy and private scenarios (gitignored, P0.15) |

Generated files: `synthetic/S13`, `S14`, `S19`, `S21a`, `S21b`, `S21g`, `S21h`, `locomo/L01` and
`queries/locomo.yaml` come from `tools/corpus/gen.py` (`.venv-ref/bin/python -I tools/corpus/gen.py`).
`retain/` comes from `tools/corpus/gen_retain.py` (same interpreter; `--check` exits 1 when a file is stale).
`sdk-bodies/` comes from `go run ./cmd/hsrun capture` (needs `.venv-client`, `scripts/harness/setup-client.sh`).
Re-run both after changing a generated scenario or a hermes step; `hsrun lint-corpus` fails until you do.

## Rules (exact mode, 14 §9)

`go run ./cmd/hsrun lint-corpus corpus/` checks them. A step that breaks one on purpose names it in
`lint_allow`; an exemption the step does not need is also an error.

| Rule | Exemption | Meaning |
|---|---|---|
| one document per retain call | `multi_item` | items of one call share one `document_id` (batch scenarios S21c, S21d) |
| retain items carry a timestamp | `no_event_date` | the item `timestamp` (stored as `event_date`) is present, not null, not `"unset"` (S21p) |
| recall carries `query_timestamp` | `no_query_timestamp` | otherwise the anchor is "now" |
| recall carries `types` | `no_types` | default types differ by version (05 §9 #2) |
| no repeated text in a bank | `duplicate_text` | identical texts embed identically and tie (S19, S21i, S21q) |

Further checks: every file parses with unknown keys rejected; `corpus:` equals the directory; scenario names
and bank names are unique across the corpus (queries name a bank); every query names a scenario that
retains into its bank, has `types` and `query_timestamp`; every scenario named in the coverage table below
exists; every hermes step equals its concrete SDK capture byte for byte.

Hermes steps are exempt from the `query_timestamp` rule: the plugin sends `"query_timestamp": null`
(the frozen clock is the anchor), and the point of those steps is to send exactly what Hermes sends.

## Retain corpus (phase 2)

The retain gates (G2.3 MockLLM, G2.4 replay) run `retain/` R01–R53 plus the phase-0 scenarios by name:
S10–S19, S21a–S21q, S30 and L01 (`--scenario S13` finds them in any directory, and their recordings stay
under their own corpus). Retain scenarios have no recall steps, so the phase-2 gates do not depend on
phase 3. `hsrun lint-corpus corpus/retain` lints the whole corpus and requires at least 40 scenarios in
`retain/`.

Scenario `tags:` name families. Lint checks three of them:

| Tag | Shape lint requires |
|---|---|
| `fold` | `restart_server` with `HINDSIGHT_API_WORKER_ENABLED=false`; at least two async appends to one document with `quiesce: false` (GETs and clock advances may sit between them); `wait_quiescent`; `restart_server` with the worker on (GETs may come first); `wait_quiescent`; a `dump` after it. S15b and S21f predate the rule, are untagged and keep their recorded steps |
| `webhook` | the first step is `restart_server` with the worker off, `HINDSIGHT_API_WEBHOOK_URL: "${webhook_url}"` (the hsrun receiver) and `HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS=127.0.0.1`; every later restart keeps the worker off; every retain is `async: false`. The `retain.completed` and `memory_defense.triggered` outbox rows stay `pending` and are compared in the dump; so do the work queues, which are `drained-empty` only while a worker runs (H2-03). Setting the webhook URL without the tag is an error |
| `entity-tie` | names with equal lower-cased pg_trgm trigram sets in one bank are an error in every other scenario (the trigram probe orders such ties by random id, P2-DV-15); a tagged scenario must have such a pair. Names are caller `entities` and runs of capitalised words in the content |

`sync` requires every retain to be `async: false`. `hermes`, `append`, `delta`, `entities`, `dates`,
`chunking`, `batch`, `scopes` and `errors` only select families for gate scripts. `restart_server` env values
expand `${var}` like request bodies.

Recordings (P2.2, D13): R01–R53 are recorded by Python against `hsfakellm` (`exact-fake`) into
`recordings/retain/`, with record runs in `recordings/record-runs/R*`. The phase-0 scenarios are recorded
with the local Qwen4-35B-A3B and devstub embeddings under the prod model names (D-4, 1.3.3 catch-up). `recordings/retain-gate.tsv` (`scripts/harness/retain_recordings.py`) lists every
gate scenario with its fixture corpus, source and replay profile. Run gates without `--corpus`. S17 and S30
replay under `exact`, because their consolidate and reflect steps need auto-consolidation.

`retain-faults/` RF01–RF10 (P2.34b) are extraction failures, recorded by Python against `hsfakellm`
(`exact-fake`) into `recordings/retain-faults/` and replayed under `exact-retain`. A
`[[fake-fault:<mode>[:N|:always]]]` marker in an item's text makes the fake break its answer to that chunk:
no envelope, drifted keys, prose, empty and malformed replies, `finish_reason=length` (RF03 puts the marker
across the midpoint where the overflow split cuts the text, so both halves extract), a context-length 400,
401/403, and a failing child of a split batch (RF07). Without a parameter only a first attempt is broken, so
a re-ask succeeds; an identical provider retry is not a re-ask, hence `prose:1` and `empty:1`. 429 and 5xx
come from `inject_error` (RF08): hsreplay's record mode retries those itself, so a fake 429 never reaches
the server.

`retain-modes/` RM01–RM13 (P2.34) and RM14 (1.4.0) run retain outside the production configuration, recorded by Python against
`hsfakellm` (`exact-fake`) into `recordings/retain-modes/` and replayed under `exact-retain`: the verbose,
verbatim, custom (instructions with braces) and chunks modes, provider `none`, strict schema with and without
the string pattern, causal links off, optional dimensions, entity labels (value, multi-values, text,
multi-text, nested map, tag projection, labels-only, legacy keys), `store_document_text=false`, scan chunking with appends and named retain
strategies. Server-wide switches are set by `restart_server` env, bank settings by `PATCH .../config`. The fake
fills a `labels` object from the fact: the allowed values its text names, its entities for free text, one map
object when it has entities. 1.3.0 has no neighbour-chunk context (`retain_chunk_context_tokens` came later),
so there is no scenario for it.

## Quiescence

After every mutating step (POST/PUT/PATCH/DELETE, hermes calls other than GET, clock advances, server
restarts) hsrun waits until the proxy, the queue and all table row counts are quiet (P0.8). A step sets
`quiesce: false` to skip that wait, which only the fold scenarios need. `dump` and `invariants` wait anyway.

* **S15a** (append, no fold): two appends to one document, each followed by the automatic wait. The
  second append is claimed alone; both retain rows have their own `document_events`.
* **S15b** (append, fold): `restart_server` with `HINDSIGHT_API_WORKER_ENABLED=false`, two appends with
  `quiesce: false` (both stay `pending`; quiescence ignores pending rows while the worker is off) and a
  1-minute clock advance between them, then a restart with the worker on. Peers fold in `(created_at,
  operation_id)` order, so appends at one frozen instant would fold in random-UUID order. The poller claims the first and folds the second into the same task
  (07 §3.7). Proof in the dump: of the two `retain` rows only the primary carries `document_events`, the
  folded one keeps its submit-time `result_metadata`, its `batch_retain` parent has no `unit_ids_count`,
  and there is one consolidation. `tools/corpus/check_fold.py <run>/S15b-append-fold` asserts this;
  S21f does the same with four appends. The restarted worker claims the pending retains while hsrun still
  waits for `/health`; hsreplay files only the server's connection probes under the `startup` pseudo-step,
  so that work belongs to the `restart_server` step on whichever side of the window it lands.

## Expected invariant violations

`invariants: {expect_violations: {<invariant>: <deviation id>}}` accepts rows of one invariant in one
scenario: the step fails if that invariant returns no rows (stale entry) or any other gate invariant fails,
and lint requires the id to be a row of `docs/deviations.md`. No scenario uses it now: the units that S19,
S21a, S21g and S21h leave without a semantic self-link (delta re-retains, > 20 identical embeddings) are
part of the rule `links_semantic_self_once` encodes (H-20).

## Hermes path

A step with `hermes:` names a call shape and its arguments; it has no hand-written body:

```yaml
- name: turn-1
  hermes:
    call: retain-turn-append     # corpus/sdk-bodies/retain-turn-append.json
    args: {bank: ..., session_id: ..., document_id: ..., operation_id: ..., timestamp: ..., content: [...]}
```

`tools/sdkcapture/capture.py` makes the call shapes of plugin 1.2.4 (reference commit f14cc1eb5) through
hindsight-client 1.3.0: `retain-turn-append` (session document, `update_mode: append`, `observation_scopes:
"shared"`, string metadata, `session:<id>` tag, async with `operation_id`), `retain-turn-replace` (the
plugin's fallback for servers without append: per-process document id, no `update_mode`), `recall`
(`types: [observation, world]`, `budget: mid`, `max_tokens: 4096`), `reflect` (`budget: mid`),
`operation-status`, `retry-operation`. hsrun keeps one capture per shape with every field set to the
marker `__hs_<field>__`; at run time the markers are replaced by the arguments encoded as Python
`json.dumps` (ensure_ascii) string contents, and `content` given as a message list becomes the plugin's
`json.dumps(messages, ensure_ascii=False)`. `hsrun capture` also captures every hermes step with its real
arguments (`sdk-bodies/steps/`), and lint requires the filled template to equal that capture byte for byte.
The SDK sends explicit nulls (`include.entities: null`, `query_timestamp: null`, `entities: null`, ...),
which change server defaults compared to an absent key (01).

Hermes args take no `${var}`: operation ids are client-generated, as in the plugin.

## Injected errors

`inject_error: {endpoint: chat|embeddings, status: 500, times: N}` on a step makes hsreplay answer the
first N requests to that endpoint in the step with the error instead of the upstream. Only record modes read
the directive; the errors go to `injected.json` of the fixture and replay serves them from there (a replay
request whose keys differ is an `injected_mismatch` miss). S30 injects on embeddings, not chat: under
exact-mock the MockLLM answers chat inside the server, so a chat directive would never fire there.

## Coverage

Rows of 04 §13 p.3 and the P0.14 and P2.1 lists, with the scenarios that cover each.

| Row | Scenario |
|---|---|
| short single text | S12; R01 (en, sync, context), R02 (ru), R03 (de, sync, metadata) |
| text > 3000 code points (multi-chunk) | S13; R04 (ru), R05 (de, sync) |
| text > 10 000 tokens (sub-batches, `full_document_body`) | S21a; R06 (ru) |
| JSON conversation array | S14; R07 (ru), R09 (one chunk, sync) |
| JSONL | S21b; R08 (de) |
| multi-item batch without document ids | S21c; R10 (de) |
| batch with mixed ids | S21d; R11 (ru) |
| append ×1 (with quiescence) | S15a; R13 (ru), R14 (to a new document), R19 (sync) |
| append ×N folded (tag `fold`) | S15b (N=2), S21f (N=4); R15 (N=3, de), R16 (N=5, JSON turns, ru), R45 (Hermes, N=3) |
| append of JSON arrays | S21e, S30; R16, R17 (de), R44 |
| concurrent append conflict | production mode only (not in the exact corpus) |
| re-retain identical body (no-op) | S19; R20 (one chunk) |
| edited tail (delta) | S19; R21 (ru), R48 (with webhook) |
| prefix insertion (all chunks change) | S21g; R22 (de) |
| shrink (chunks removed) | S21h; R23 (ru) |
| metadata/tags-only change | S21i; R24 (multi-chunk, de), R25 (tags only) |
| `reprocess_document` | S21j; R27 (ru, 2 chunks) |
| caller entities with `resolve_entities=false` | S21k; R28 (ru) |
| one entity under several names, in one retain and across retains | S16; R29 (one retain, de), R30 (across retains, ru) |
| "John Smith" / "Jane Smith" | S21l; R31 ("Johann/Johanna Schmidt") |
| "Room 101" / "Room 102" | S21m; R31 ("Raum 101/102") |
| Turkish İ | S21n; R32 (caller entities, lower-case mention) |
| entity name > 512 characters | S21o; R33 (Cyrillic) |
| event_date absent / null / naive / with offset | S21p; R37 (naive, ±offsets, Z, µs, 1957, sync), R38 (absent, null, "", ru) |
| facts without dates | S21p (`"unset"`); R38 |
| ru relative dates, Cyrillic names | S10; R35 |
| de relative dates, umlauts | S11; R36 |
| tags, observation_scopes, explicit consolidation | S17; R39 (all five scope forms), R40 (tags as JSON string, plain string, `document_tags`, empty list) |
| metadata with non-string values | S21q; R41 (nested object 422, unicode, empty) |
| clock advanced 3 days between retain and recall | S18 |
| reflect ×2 | S20 |
| D10 production path: version probe, async retain, status, failure, retry, recall, reflect | S30; R44 (session appends with status, ru), R46 (replace fallback) |
| LoCoMo slice | L01; R49 (sessions 7–10, retain only) |
| append without tags carries the document's tags (#6551) | R18 (async), R50 (sync, then an explicit empty list) |
| one document from several items of one call | R12 (sync) |
| replace a one-chunk document with another body | R26 (ru) |
| replace that strands entities: `graph_maintenance` prunes orphan entities and unwitnessed cooccurrences | R53 (en) |
| entity names with equal trigram sets (tag `entity-tie`) | R34 |
| request validation errors (400/422) | R42, R41 |
| client `operation_id`: a resubmission returns the original operation | R43 |
| webhook outbox `retain.completed` pending in the dump (tag `webhook`) | R47 (sync), R48 (delta path, P2-FC-3) |
| Memory Defense redact and block with `memory_defense.triggered` pending in the dump (tag `webhook`) | R51 |
