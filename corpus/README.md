# Corpus

Scenarios that `hsrun run|repeat` plays against the server under test (format: `internal/harness/scenario`,
plan P0.8), and the inputs they reference. All texts are invented; no real people. LoCoMo is a public
dataset under CC BY-NC 4.0 (see `NOTICE.md`).

| Directory | What |
|---|---|
| `smoke/` | S00, S01: harness smoke tests (P0.8) |
| `synthetic/` | S10–S30: ru/de/en retain, chunking, append and fold, delta, entities, dates, tags, reflect, Hermes path |
| `locomo/` | L01: LoCoMo sample, sessions 1–6, one session per document, its qa as recall steps |
| `queries/` | recall query sets: `synthetic.yaml` (≥ 60, ru/de/en), `locomo.yaml` (qa of sessions 1–6) |
| `sdk-bodies/` | requests captured from hindsight-client 1.3.0: templates per call shape and `steps/<scenario>.json` |
| `private/` | familyclaw copy and private scenarios (gitignored, P0.15) |

Generated files: `synthetic/S13`, `S14`, `S19`, `S21a`, `S21b`, `S21g`, `S21h`, `locomo/L01` and
`queries/locomo.yaml` come from `tools/corpus/gen.py` (`.venv-ref/bin/python -I tools/corpus/gen.py`).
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

Rows of 04 §13 p.3 and the plan's P0.14 list, with the scenario that covers each.

| Row | Scenario |
|---|---|
| short single text | S12 |
| text > 3000 code points (multi-chunk) | S13 |
| text > 10 000 tokens (sub-batches, `full_document_body`) | S21a |
| JSON conversation array | S14 |
| JSONL | S21b |
| multi-item batch without document ids | S21c |
| batch with mixed ids | S21d |
| append ×1 (with quiescence) | S15a |
| append ×N folded | S15b (N=2), S21f (N=4) |
| append of JSON arrays | S21e, S30 |
| concurrent append conflict | production mode only (not in the exact corpus) |
| re-retain identical body (no-op) | S19 |
| edited tail (delta) | S19 |
| prefix insertion (all chunks change) | S21g |
| shrink (chunks removed) | S21h |
| metadata/tags-only change | S21i |
| `reprocess_document` | S21j |
| caller entities with `resolve_entities=false` | S21k |
| one entity under several names, in one retain and across retains | S16 |
| "John Smith" / "Jane Smith" | S21l |
| "Room 101" / "Room 102" | S21m |
| Turkish İ | S21n |
| entity name > 512 characters | S21o |
| event_date absent / null / naive / with offset | S21p |
| facts without dates | S21p (`"unset"`) |
| ru relative dates, Cyrillic names | S10 |
| de relative dates, umlauts | S11 |
| tags, observation_scopes, explicit consolidation | S17 |
| metadata with non-string values | S21q |
| clock advanced 3 days between retain and recall | S18 |
| reflect ×2 | S20 |
| D10 production path: version probe, async retain, status, failure, retry, recall, reflect | S30 |
| LoCoMo slice | L01 |
