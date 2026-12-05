# G1A: milestone-1A partial gate

`make gate-p1a` is green. First round: three runs, once before the last two Makefile fixes (exit 0) and twice on the
final Makefile (exit 0 both times, 2 min 48 s each). Fix round (G1.8 401 coverage, below): two more runs on the final
tree, exit 0 both times (3 min 07 s and 2 min 57 s).

## Fix round: G1.8 now checks 401

The first round's `auth.jsonl` held only unauthenticated routes (health, version, docs, 410 stubs), so the auth pair
saw no 401 at all (200×72, 410×45, 422×18 per side) and the G1.8 criterion "401 with the exact body, no
`WWW-Authenticate`" was not checked.

- **`testdata/http/auth.jsonl`** +121 requests (now 256). It creates bank `auth-eng` with the right key, then sends 29
  engine-route requests in four groups: no key, `Bearer wrong`, `Bearer hs-test-keyx` (key prefix) and the right key.
  It ends with `DELETE` of the bank in each group. Routes: list banks; bank PUT/PATCH; config GET (also on a missing
  bank), PATCH, DELETE; aliases POST/GET/PATCH/DELETE; the template schema; operations list/get/cancel/retry/delete,
  plus a malformed id; attachments; flag-off `transfer/export` and `clone`; `DELETE /memories`. Each group also
  carries 422 variants (`limit=abc`, `disposition_empathy: 0`, missing `updates`/`alias`, `primary: "x"`). They
  check the order: validation runs before auth, so a wrong key with an invalid body gives 422 on both sides.
  Per side: 401×57, 200×89, 422×50, 410×45, 404×10, 400×4, 201×1. Every 401 body is
  `{"detail":"Authentication failed: Invalid API key"}`. Both sides answer without auth on the template schema (200),
  the malformed operation id (400, checked before auth), flag-off export (404) and `clone` without
  `target_bank_id` (422).
- **`internal/harness/httpdiff`**: `www-authenticate` added to the compared headers (`run.go` `Headers`), so a
  `WWW-Authenticate` on either side is a difference. The test came first: `TestCorruptedAnswersAreCaught` case
  "www-authenticate on 401" failed before the change and passes after it.
- **`gate-auth`** also runs `go test -count=1 ./internal/httpapi/handlers -run '^TestAuthOrder$'`, which asserts the
  Go 401 has no `WWW-Authenticate`.
- **New deviation H1-05**: a `stub-501` route answers 501 straight from the router, before binding and auth. So with
  `ApiKeyTenantExtension` a wrong key gives 501 on Go and 401 on Python (e.g. `GET /v1/default/banks/nope/stats`).
  This is temporary and ends route by route as the 1B handlers land, because handlers bind and authenticate first.
  `auth.jsonl` sends requests only to routes that have a handler.

No task package needed a fix in this round either. Go agreed with Python on all 121 new requests on the first run.

## What was built or fixed

- **Makefile**
  - `gate-p1a` runs G1.1 (`pyfmt`, `pyjson`, `pyiso`), G1.2, G1.3, G1.5 + G1.6 (corpora monitoring, banks, banks2,
    operations, flagoff, hermes; then BASE_PATH `/hs`), G1.7 (direct list) and G1.8.
  - G1.6 in 1A runs **without a seed** (`P1_SEED=`). The seed `testdata/seed/p1.dump` belongs to P1.24 (1B) and does
    not exist yet. Every 1A corpus creates its own data. `HSPAIR` now passes `--seed` only when `P1_SEED` is set.
    Before this change an empty seed would have made `--seed` eat the `--`.
  - New target `gate-http-hs`, also added to `gate-p1-cloud`. G1.5 asks for the bytes of `/openapi.json`, `/docs`,
    `/docs/oauth2-redirect` and `/redoc` under BASE_PATH `""` and `/hs`. The `""` case is in `monitoring.jsonl`.
    The `/hs` case is a second pair with `HINDSIGHT_API_BASE_PATH=/hs`, running `testdata/http/openapi.jsonl` through
    `httpdiff -base-path /hs`, then `specdiff` against `served-hs.json`.
  - `test-oracle` runs with `-v`, so the log shows each target's seed and case count. G1.1 says "the seed is
    printed". Before this change the seed was only in `t.Logf`, which a run without `-v` hides.
  - `gate-auth`: `go test -count=1`. Before this change the run-1 log showed the admission and auth tests as
    `(cached)`.
  - `HTTP_OUT` defaults to `runs/httpdiff`, which is gitignored. The old default `out/` was not ignored.
- **`scripts/gate/sdk-p1.sh`** (new, the G1.7 runner). P1.32 will add the split-proxy lists to it.
  - `--direct [--runs N]`. Without `--direct` the script refuses, because the split-proxy lists need
    `tools/splitproxy` (P1.32). So `gate-p1-cloud` stays red on G1.7 until P1.32 lands.
  - Setup (idempotent):
    - Copies `reference/hindsight-clients/{go,python,typescript}` unchanged into `.sdk-cache/` (gitignored).
    - Python 3.12.3 venv with the client, its `[test]` extra and `pytest-timeout`.
    - `npm install` for the TypeScript client and `go mod download` for the Go client.
  - Runs inside one `hsrun pair --profile p1-ref --server python,go`. Each run goes Go SDK → Python SDK → TS SDK,
    first against side A (Python, the precondition), then side B (Go, the gate).
  - Counts passed, failed and skipped, and compares them with `scripts/gate/sdk-p1.lst`:
    - Go 4/0;
    - Python 1/0;
    - TS 2 passed, 41 skipped (the unselected tests of `main_operations.test.ts`).
  - Three consecutive runs by default. Logs of a failed run are kept under `runs/sdk-p1.*`.
  - Negative check: with both URLs pointing to a dead port, every suite is reported as failed and the script exits 1.
  - shellcheck reports 0 findings.
- **`testdata/http/hermes.jsonl`** (new, 18 requests). The prod Hermes 1.2.4 call shapes and headers:
  - the urllib version probe `/v1/version` → `/version` → `/api/version` (UA `hindsight-hermes/1.2.4`, also with a
    Bearer key);
  - SDK-header (`hindsight-hermes/1.2.4 hindsight-client-python/1.3.0`) `GET /config` on a missing, then a created,
    then a deleted bank, plus an encoded bank id;
  - operation status and retry: unknown id, malformed id, missing bank;
  - list operations; delete bank.
- **`testdata/http/openapi.jsonl`** (new, 11 requests). OpenAPI (plain, gzip, HEAD), docs, oauth2-redirect, redoc,
  version, health/live and banks. This is the corpus of the `/hs` run.

No task package needed a fix. Every gate was green on its first run against the existing code.

## Results (fix-round runs 1 and 2, identical; G1.1-G1.7 also identical to the first round)

| Gate | Command | Result |
|---|---|---|
| G1.1 pyfmt/pyjson/pyiso | `make test-oracle ORACLE_PKGS="pyfmt pyjson pyiso"` (`-oracle.n=100000`) | `ok` ×3. 36 targets, each ≥ 100 000 cases (Unicode primitives 1 112 067), 0 mismatches, 28 seeds printed |
| G1.2 config | `make gate-config` | `internal/config` ok, `internal/configresolver` ok, no skips |
| G1.3 schema | `make gate-schema` (`schemagate -matrix full`) | `schemagate: 42 checks passed, 0 failed`. (а) 24 cells, (б) 12, (в)(г)(и) 13 tests, (д) 10/10 (5 bootstrapped by Go, 5 by Python), (е), (ж), (з) |
| G1.6 HTTP | `hsrun pair --profile p1-ref -- httpdiff` over 6 corpora | `630 requests, 0 differing; 422 msg equal 57/57` |
| G1.5 OpenAPI | `specdiff` on the G1.6 observations | `0 route-table violations; 1260 observations, 854 checked on 22 operations (536 bodies validated, 62 unrouted), 0 violations` |
| G1.5 BASE_PATH `/hs` | `make gate-http-hs` | `httpdiff: 11 requests, 0 differing`; `specdiff … 0 violations` |
| G1.7 direct | `scripts/gate/sdk-p1.sh --direct` | `direct list green on Python and Go, 3 consecutive runs` (Go 4, Python 1, TS 2 + 41 skipped, both sides) |
| G1.8 auth | `make gate-auth` | admission, apikey and handlers `TestAuthOrder` `ok` (uncached); `httpdiff: 256 requests, 0 differing; 422 msg equal 68/68`, 57 of them 401 per side, no `WWW-Authenticate` |

The 62 unrouted observations in G1.5 are the hidden routes (`/openapi.json`, `/docs*`, `/redoc`, `/v1/version`), the
404 probes and the flag-off knowledge-bank paths, which are not in the schema. G1.5 compares their bytes through
`httpdiff`.

Tail of fix-round run 2:

```
schemagate: 42 checks passed, 0 failed
httpdiff: 630 requests, 0 differing; 422 msg equal 57/57
specdiff: 0 route-table violations; 1260 observations, 854 checked on 22 operations (536 bodies validated, 62 unrouted), 0 violations
httpdiff: 11 requests, 0 differing
specdiff: 0 route-table violations; 22 observations, 6 checked on 3 operations (6 bodies validated, 16 unrouted), 0 violations
sdk-p1: direct list green on Python and Go, 3 consecutive runs
ok  	github.com/nkopylov/hindsight-go-port/internal/httpapi/admission	0.358s
ok  	github.com/nkopylov/hindsight-go-port/internal/auth/apikey	0.493s
ok  	github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers	0.322s
httpdiff: 256 requests, 0 differing; 422 msg equal 68/68
make gate-p1a HTTP_OUT=runs/g1a-scratch/run2  190.34s user 68.03s system 145% cpu 2:57.48 total
exit=0
```

## Deviations

- **New: H1-04**, the SDK gate harness. The suites run from copies in `.sdk-cache/`. pytest's `addopts` are
  replaced by `--timeout 300 -v` (no xdist). Dependencies come from the package ranges, with no lock. jest runs only
  `main_operations.test.ts`. Side A of the same pair is the precondition.
- **New: H1-05**, temporary. `stub-501` routes answer 501 before binding and auth (see the fix round).
- **Accepted by the gates in this run (already recorded by their tasks):**

  | Group | Deviations |
  |---|---|
  | Flags, 422 and 5xx | DV-04 (forced-off flags; flagoff/hermes 0 differences), DV-05 (422 `[{type, loc}]`), DV-06 (5xx status only) |
  | Comparison and corpus | DV-08 (unstable orders as multisets), DV-13 (`/health` pool fields ignored), H1-01 (`p1-ref`), H1-03 (comparison rules) |
  | Schema (G1.3) | DV-01, DV-02, DV-07, DV-09, DV-17, DV-27 |
  | Domain tasks P1.20–P1.23 | DV-10/11/32/33 (P1.20), DV-34 (P1.21), DV-35/36 (P1.22), DV-37/38/39 (P1.23) |

- No mismatch was accepted without a row.

## LOC

- `scripts/gate/sdk-p1.sh`: 132 lines.
- `sdk-p1.lst`: 7 lines.
- Corpora: 29 lines.
- Makefile: +14/−6.
- deviations: +2 rows (H1-04, H1-05).
- Fix round: `auth.jsonl` +121 lines, `httpdiff` `run.go` +2/−1 and test +4, Makefile +1.

## Open items for 1B

1. **G1.7 split-proxy lists** (P1.32): `tools/splitproxy`, then the Python, Go and TS lists through it in
   `sdk-p1.sh`, with their counts in `sdk-p1.lst`. Until then `make gate-sdk` without `--direct` exits 2 on purpose.
2. **Seed for G1.6** (P1.24): `testdata/seed/p1.dump` does not exist. `gate-p1a` runs without a seed. `gate-p1-cloud`
   keeps `P1_SEED ?= testdata/seed/p1.dump` and fails until P1.24 commits it.
3. **Hermes on real operation rows.** No 1A route enqueues an operation in Go: `submit.Submit` is not wired to a
   route, and `/consolidate` and retain are 501. So `hermes.jsonl` covers only the not-found, malformed and
   missing-bank status/retry paths. Status/retry on real rows is covered today by `TestScenarioVsPython` of
   `internal/operations` (Hermes captures from `corpus/sdk-bodies`, G1.9 territory). Once the P1.24 seed carries
   `async_operations` rows, add their ids to `hermes.jsonl`.
4. **Default `HTTP_CORPUS` glob in `gate-p1-cloud`.** `testdata/http/*.jsonl` also picks up `auth.jsonl` (meant for
   the tenant-extension pair), `openapi.jsonl` and `p119-smoke.jsonl`. P1.34 should give the cloud gate an explicit
   corpus list, as `gate-p1a` has.
5. **`.sdk-cache/` (167 MB, gitignored)** stays as the gate's dependency cache. Delete it to force a fresh install.
   TS and Python test dependencies are resolved from ranges, so a new upstream release can change them (H1-04).
6. **Auth on stub routes (H1-05).** As each 1B handler replaces a `stub-501`, add its route to `auth.jsonl` (no key,
   wrong key, wrong key with invalid input, right key). The alternative is to authenticate in the router before the
   501.
7. **The G1.7 Go SDK tests name banks with `time.Now().UnixNano()`** in the test process. It runs on real time
   outside the pair's clock, so this has no effect on the comparison.
