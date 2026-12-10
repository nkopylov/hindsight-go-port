# DF2.1 Routes table truth

## Built

- `router.(*Router).Registered(i)`: whether route `i` has a handler.
- `internal/httpapi/handlers/routetable_integration_test.go` (`-tags integration`),
  `TestRouteTableMatchesRegistration`. It builds the production server: a real pool on a temporary pg0 via
  `dbtest.URL`, plus an openai embeddings client that is never called, `rrf` reranker and a dummy LLM key. Then it
  requires, for every route, `stub-501` in `tools/routesgen/scope.tsv` exactly when no handler is registered. On
  drift it fails and prints the scope rows to fix. The chain is: registration → this test → `scope.tsv` →
  `routesgen --check` → `docs/routes.tsv` + `internal/httpapi/routes.gen.go`. `partial` (a registered handler that
  can still answer 501: prompt preview, bank LLM health) stays hand-kept, because registration cannot tell it from
  `implemented`.
- Drift found and fixed: `POST .../memories` (retain), `POST .../memories/recall` and
  `POST .../memories/dry-run-extract` were `stub-501`. They are now `implemented`, and the files are regenerated
  (137 routes).
- G4 422 goldens: `g4.PhaseRoutes()` selects routes by status, so the three routes joined the suite.
  `go run ./tools/g4capture` re-recorded every route from the Python reference. The 59 existing files are
  byte-identical, and three new ones were added (`034-api_dry_run_extract`, `039-api_recall`, `129-api_retain`).
  The Go binding passes them.
- `scripts/gate/hybrid.sh`:
  - New pre-step: `routesgen --check` plus `TestRouteTableMatchesRegistration`. The gate fails if either one
    fails.
  - The routing check now goes both ways. A request on a `stub-501` route that Go answered is wrong. So is a
    fallback without a Go 501, or a fallback on a route that is neither `stub-501` nor `partial`, or a request
    hsfront answered itself.
  - Per-scenario stats and `summary.json` totals now list `fallback_routes`.

## Verification

```
go test -p 4 -tags integration -count=1 -run TestRouteTableMatchesRegistration ./internal/httpapi/handlers
  before the scope fix: FAIL, 3 rows (dry-run-extract, recall, retain: stub-501, want implemented or partial)
  after: ok
go test -p 4 -count=1 ./internal/httpapi/...        ok (binding incl. TestGolden422 with 62 golden files)
routing() on a synthetic hsfront log of 10 lines     flags exactly the 4 wrong ones (stub-501 answered by Go,
                                                     implemented fell back, pinned fallback without 501, front side)
scripts/gate/hybrid.sh --only R01,D01
  hybrid: R01-short-en-sync          pass  ... 0/3 requests to python, 0 failed op(s)
  hybrid: D01-hermes-hybrid-session  pass  ... 3/15 requests to python, 0 failed op(s)
  hybrid: 2/2 scenarios green, 0 failed, 0 pending; retains go 1/python 2, 4 consolidations, 3/18 requests to python
  fallback_routes: GET .../directives, GET .../mental-models, POST .../reflect (all stub-501)
```

## Routes still stub-501 (the hybrid's remaining Python dependency)

At HEAD b4ff43b5 (2026-12-10), after P5.16 (directives, 5 routes) and P5.17 (mental-model CRUD, 7 routes) flipped
their rows, there are 35 left (it was 47 at 64ceacf9):

- Phase 2:
  - `PATCH /memories/{memory_id}`
  - `POST /documents/{document_id:path}/reprocess`
- Phase 4:
  - `GET /observations/tree`, `GET /observations/scopes` and `DELETE /observations`
  - `DELETE /memories/{memory_id}/observations`
  - `POST /consolidate`, `POST /consolidation/recover` and `POST /consolidation-strategies/preview`
  - webhooks: `POST`, `GET`, `PATCH /{id}`, `DELETE /{id}` and `GET /{id}/deliveries`
- Phase 5:
  - `POST /reflect`
  - mental models: `POST /{id}/refresh` and `POST /{id}/dry-run-refresh`
  - knowledge-base and pages (both prefixes): tree, folders, pages create, export, search, page get, and patch and
    delete of nodes
  - `POST /import` and `GET /export`

All paths are under `/v1/default/banks/{bank_id}`. `docs/routes.tsv` is the authority. Two more routes are
`partial` (registered, may still answer 501 and fall back): `POST /prompts/preview` and `POST /health/llm`.

Re-verification at b4ff43b5:

```
go run ./tools/routesgen --check                      routesgen: 137 routes ok
go test -tags integration -run TestRouteTableMatchesRegistration ./internal/httpapi/handlers
                                                      --- PASS (not skipped)
scripts/gate/hybrid.sh --only R01,D01
  hybrid: 2/2 scenarios green, 0 failed, 0 pending; retains go 1/python 2, 4 consolidations, 1/18 requests to python
  fallback_routes: POST .../reflect (stub-501)
```

## LOC

- Go: router +3, test 72.
- Script: hybrid.sh +16/−5.
- Data: scope.tsv, routes.tsv and routes.gen.go 3 rows each; 3 golden files (1507 lines, generated).

## Deviations

None. Python behaviour is unchanged.

## Open issues

- Any agent that registers a new handler (for example reflect in 5A, or the phase-4 routes) must flip its row in
  `tools/routesgen/scope.tsv` and run `go run ./tools/routesgen`. Otherwise `TestRouteTableMatchesRegistration`,
  and with it `hybrid.sh`, fails. That failure is intended. If the route is newly non-501 in `g4.PhaseRoutes()`,
  they must also run `go run ./tools/g4capture`.
- The registration check needs Postgres binaries (dbtest), so it skips where pg0 is missing. `hybrid.sh` already
  needs them.

## LLM sources

- The gate replays hsfakellm recordings made in the same run (profile hybrid-gate).
- The G4 capture uses the p1-ref mock LLM.
- No paid calls.
