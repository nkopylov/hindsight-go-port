# Phase 1 report: foundation, schema, HTTP API (Hindsight 1.3.0 → Go)

**Phase 1 is green.** Plan §5 asks for both targets to exit 0, and they did on the Mac on 2026-12-06:

- `make gate-p1-cloud` (G1.1–G1.3, G1.5–G1.10): exit 0 twice, 522 s and 525 s. After the rework that added H1-09
  and fixed a report that cited an id with no row, exit 0 twice again on commit 24cbdaf, 520 s and 517 s.
- `make gate-p1-mac` (G1.4): exit 0 twice, 13 s each, on the read-only familyclaw dump of 2026-12-06 (P1.33). It
  cannot be rerun now that the dump is deleted (see Data handling). The rework did not touch anything G1.4 reads.
- `make gate-p1a`, rerun to confirm milestone 1A is still green: exit 0, 204 s.

Gate fixes made in this run are listed in `docs/reports/phase-1/P1.34.md`. G1.6 now uses one pair per corpus. G1.9 used
to skip every test, and now really runs them under both profiles. `tools/devcheck` is new. No task package changed.

## Gate results (rework cloud run 2; the other three cloud runs match line for line, apart from the random oracle seeds)

| Gate | Command | Result |
|---|---|---|
| G1.1 foundation | `make test-oracle` (`-oracle.n=100000`, 7 packages) | `ok` for pyfmt, pyjson, pyre, pyiso, tokenizer, tags, graphview. 66 targets report `0 mismatches`, each at ≥ 100 000 cases (Unicode primitives 1 112 067). Seeds are printed with `-v` |
| G1.2 config | `make gate-config` | `internal/config` ok, `internal/configresolver` ok |
| G1.3 schema | `make gate-schema` | `schemagate: 42 checks passed, 0 failed`: (а) 24 cells, (б) rollback, (в)(г)(и), (д) 10/10 concurrent starts, (е), (ж), (з) |
| G1.4 familyclaw (Mac) | `make gate-p1-mac` | 10 PASS, 0 failed. `httpdiff` 263 requests (27 on `async_operations` rows), 0 differing. hsdump A, B and A↔B equal. Schema equal (1 934 lines). Verify path taken. Production fingerprint equals the asset. 0 DDL among 1 587 Go statements. `hindsight.embedding_model` equal (`openai:openai/text-embedding-3-small:1536`) |
| G1.5 OpenAPI | `make gate-spec`, `make gate-http-hs` | `0 route-table violations; 2880 observations, 2406 checked on 43 operations (1702 bodies validated, 94 unrouted), 0 violations`. BASE_PATH `/hs`: 11 requests, 0 differing; specdiff 0 violations |
| G1.6 HTTP differential | `make gate-http` | `TestGolden422` ok (G4 set, 1 369 golden cases). 13 corpora on the seed, one pair each: 1 440 requests, 0 differing |
| G1.7 SDK | `make gate-sdk` | `direct list green on Python and Go, 3 consecutive runs`; `split list green on Python and Go, 3 consecutive runs` (counts equal `sdk-p1.lst`) |
| G1.8 auth | `make gate-auth` | admission, apikey, `TestAuthOrder` ok. `auth.jsonl` under `ApiKeyTenantExtension`: 357 requests, 0 differing |
| G1.9 DB state | `make gate-db` (`scripts/gate/db-p1.sh`) | `6 packages green under p1-ref and p1-ref-noindex`: audit, documents, store/pg on the seed; banks, operations, stats on an empty database (H1-09) |
| G1.10 hygiene | `make gate-hygiene` | golangci-lint `0 issues`; `go test ./...` ok; `devcheck: 100 deviation rows, 56 cited ids, 8 unstable orders; port-map covers 246 of 246 phase-1 functions (78 excluded); 0 problems`; `funcscan: 324 functions … ok` |

Over the cloud gate, `httpdiff` compared 1 808 requests (1 440 + 11 + 357), with 0 differing. 422 messages were equal
in 208 of 208 cases. G1.4 adds 263 requests.

`gate-p1a` (1A subset, `P1_SEED=` and the six 1A corpora) gave:

- `schemagate` 42/0;
- `httpdiff` 631 requests, 0 differing;
- `specdiff` 1 262 observations, 0 violations;
- `/hs` with 0 differing;
- the SDK direct list green 3/3;
- auth with 357 requests, 0 differing.

## Deviations

`docs/deviations.md` has **100 rows**. Phase 1 recorded 56 of them: DV-01 to DV-47, and H1-01 to H1-09. The other 44
are phase-0 rows: 35 H and 9 RP.

**Cross-check: every accepted mismatch has a row.** `devcheck` makes this a gate check (G1.10). Every `DV-`/`H1-` id
cited by a corpus, script, profile, report or source file has a row, and every plan-§6 id has a row. Every
`docs/unstable-orders.tsv` row cites one (DV-08). The classes the gates accept, by gate:

| Gate | Mismatch classes accepted | Rows |
|---|---|---|
| G1.1 | lone surrogates, `str.format` limits, tokenizer encodings | DV-12, DV-21, DV-22 |
| G1.2 | refused and dropped config, random-env counting, bank-config errors | DV-09, DV-19, DV-20, DV-29, DV-30, DV-31 |
| G1.3 | revision guard, schema qualification, replicated FK bug, startup modes | DV-01, DV-02, DV-03, DV-07, DV-17, DV-27 |
| G1.4 | the stand (mock LLM, `DIMENSIONS=1536`, harness clusters, statement log, second restore) | H1-01, H1-07, plus DV-04, DV-08, DV-11, DV-13 |
| G1.5 | **brief level 1: `check_openapi_compatibility.py` replaced by `specdiff` on observations** (13 §5.1), stub and flag-off route statuses | **H1-08**, DV-04, DV-15, H1-03 |
| G1.6 | forced-off flags, 422 `msg`, 5xx text, unstable orders, health pool fields, gzip, temporary preview 501, `tag_groups` 400 text, attachments, stored-event validation | DV-04, DV-05, DV-06, DV-08, DV-13, DV-14, DV-24, DV-32, DV-40, DV-41, DV-42, DV-44, H1-03 |
| G1.7 | SDK harness, split proxy, one Python-failing test excluded | H1-04, H1-06, DV-16 |
| G1.8 | 501 before auth on stub routes | H1-05 |
| G1.9 | synthetic mental-model rows in the seed, pending operations (no worker), metadata integers, temporary audit rows, default template, event append, retag scopes, label keys, audit writer | H1-02, H1-09, DV-16, DV-34, DV-36, DV-37, DV-38, DV-43, DV-45, DV-46, DV-47 |
| not compared by a gate | `--workers`, CLI flags, `.env`, `/metrics` body, embeddings startup, malformed request lines, form bodies, DB URL layer, bank LLM health, export archive delete | DV-10, DV-33, DV-18, DV-11, DV-23, DV-25, DV-28, DV-26, DV-35, DV-39 |

This run added three rows:

- **DV-16**, the plan-§6 id. It was cited as recorded but had no row.
- **H1-08**, the specdiff row.
- **H1-09**, the G1.9 stand: three packages run on an empty database, and on the seed `bank_vector_indexes` is not
  checked under `p1-ref`.

Two rows (RP-3g, DV-40) had unescaped pipes inside code spans; these are now escaped. No mismatch that a gate
accepts lacks a row. Plan §6 also names the reference profile **RP-01**; it is the phase-0 row **RP-1**, which is
present.

The temporary rows (DV-14, DV-15, DV-16, DV-34, DV-35, DV-36, DV-38, DV-39, H1-05) close in phases 2–5 as their
routes or workers land.

## Token spend

- **Phase 1 made 0 paid calls.** Every phase-1 comparison ran with the mock LLM and devstub embeddings.
- **P1.33 made no probe either.** The `openrouter` embeddings class reads `EMBEDDINGS_OPENAI_DIMENSIONS=1536`, so
  neither side probed, and the OpenRouter key was not used (P1.33 report).
- **The spend ledger has no phase-1 entries.** `scripts/harness/spend.sh --no-live` (offline) shows
  `~/.config/hindsight-go-port/spend.json` at $12.397227 over 37 633 calls. Its newest entry is a phase-0 AMB QA
  replay (`hsreplay/amb-qa/locomo/conv-44`, 2026-12-05T18:03Z). That total is above the phase-0 cap of $10 and
  belongs to phase 0.

## Data handling

- The G1.4 dump `corpus/private/familyclaw-2026-12-06.dump` and its catalog fingerprint
  `familyclaw-2026-12-06.fingerprint` were deleted after the two `gate-p1-mac` runs (В1). The older
  `familyclaw-2026-12-04.dump` belongs to P0.15 and stays.
- `familyclaw-copy.sh` removes `runs/fc-copy` after each green run. Nothing private was committed:
  `guard-private.sh` passed before each commit.
- **G1.4 cannot be rerun without a new dump.** Without `--dump`, `familyclaw-copy.sh` now takes the P0.15 dump of
  2026-12-04, which has no fingerprint, so the gate fails its fingerprint check. A rerun needs
  `scripts/gate/familyclaw-copy.sh --fetch` (a new read-only dump of production).

## Open items carried out of phase 1

1. **The seed is built under `exact-mock`, without eager per-bank indexes.** So G1.9 runs banks, operations and
   stats on an empty database rather than the seed (H1-09). To fix this, re-record the seed under `p1-ref` (P1.34
   report).
2. **DV-39**: deleting an export operation that Python created leaves its archive in storage. Check whether
   production has export rows with a `storage_key`.
3. **`dburl.ToLibpqURL` encodes a space as `+`** (P1.33 open issue, owner P1.11).
4. **G1A items still open:**
   - Hermes status and retry on real operation rows: the seed now carries `async_operations`, and their ids can go
     into `hermes.jsonl`.
   - `auth.jsonl` should cover each new 1B route (H1-05).
5. **The split SDK lists test Go only on the non-retain half of each flow** until phases 2, 3 and 5 move retain,
   recall and reflect to Go (P1.32).
