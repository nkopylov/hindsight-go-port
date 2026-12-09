# DF.2 Worker claim filter and front proxy `hsfront` (D14)

No LLM was called and no paid embeddings were used. The spend ledger is unchanged. familyclaw was not touched.

## Built

- **Worker claim filter** (off by default).
  - `queue.Allow{OperationTypes, WithoutPayloadKeys}` is a new argument of `queue.ClaimTasks`. A nil filter
    leaves the claim byte-identical to before. A set filter appends
    `AND o.operation_type IN (...) AND NOT (o.task_payload ? '<key>')` to Python's claim text in the reserved and
    shared claims. It also skips the reserved pools and the consolidation tail of any type outside the list.
  - `internal/worker/execute.go` has a `ported` table: operation type, task type, unported payload keys and the
    runner. `dispatch` runs tasks from this table, and `worker.PortedOnly()` builds the filter from it, so the
    claim list cannot drift from what the executor runs. Today the filter covers `retain` (= `batch_retain`
    tasks) and `graph_maintenance`, excluding payloads that carry `_file_metadata`.
  - `cmd/hindsight-api` reads `HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY` (`strconv.ParseBool`; unset or false means
    off). When it is `true` and the worker is enabled, startup refuses to run without `HINDSIGHT_API_WORKER_ID`.
    Both sides default the id to the hostname, and each worker's startup recovery would then take back the other
    worker's `processing` rows.
- **`cmd/hsfront`**:
  - **Flags:** `-listen 127.0.0.1:8888 -go http://127.0.0.1:8890 -python http://127.0.0.1:8889 -log - -max-body-mb 600 -response-header-timeout 10m -health-timeout 5s`.
  - **Request flow:** the front reads the body into memory (the limit gives 413), then sends the request to Go
    through `httputil.ReverseProxy`.
  - **Replay on 501:** `ModifyResponse` turns a 501 into a replay. The front drops the Go response and sends the
    same request, with the buffered body, through the Python proxy. Any other Go status is final, 5xx included.
  - **Streaming:** `FlushInterval: -1`, so SSE and MCP streams pass through unbuffered.
  - **Backend failures:** a backend that is down gives 502, with the error in the log. There is no failover.
  - **Timeouts:** there is no total deadline; the client's own timeout governs (Hermes: 120 s, idle 300 s). Server
    settings are `ReadHeaderTimeout 30s` and `IdleTimeout 5m`. Graceful shutdown takes up to 30 s.
  - **Log:** one JSON line per request, with no bodies: `time, side (go|python|front), method, route (Go router
    template or "unmatched"), path, status, go_status (501 on a replay), ms, go_ms, error`.
  - **`GET /healthz`:** checks `GET /health` on both backends at the same time. It returns 200 `{"status":"ok",…}`,
    or 503 `degraded` with each side's status or error. These checks are not logged.
  - The code reuses splitproxy's layout (`Rewrite` with `SetURL` and kept `Host`, and the flushing status
    writer). That code is copied, not imported, because splitproxy is a `main` package.
- `tools/devcheck` accepts `DF-DV-n` ids.

## The 501-before-side-effects claim (checked in code)

The Go server produces 501 in exactly three places (`grep -rn "Not implemented yet" internal`):

1. **`router.ServeHTTP` for a route without a handler.** The middleware in front of it is recover,
   observability (in-memory metrics), disconnect, gzip and Authorization header parsing. None of them writes to
   the database. Binding, the bank-alias hook and the audit wrapper exist only on registered handlers, so a stub
   writes nothing. `TestReplayOnGoRouterStub` puts the real router and middleware stack behind `hsfront`.
2. **`POST …/prompts/preview`, for operations without a renderer.** Before it answers 501 it runs Authenticate
   (no tenant extension in Go), `ResolveAlias` (a read plus Go's in-process alias cache), `RequireBankExists` and
   the config resolution. All of these are reads. The route is not audited.
3. **`POST …/health/llm`, with the flag on.** It answers 501 right after the flag check. The route is not audited.

The invariant for later waves: a handler may answer 501 only before its first write. A new 501 site must be
added to this list.

## Verification

```
go test -race -count=5 ./cmd/hsfront                      -> ok
go test ./internal/queue ./internal/worker ./cmd/hindsight-api ./tools/devcheck -> ok
go test -tags integration -count=1 -run TestPortedOnlyLeavesTheRestPending -v ./internal/worker
  --- PASS: TestPortedOnlyLeavesTheRestPending (1.37s)
bin/golangci-lint run ./cmd/hsfront/... ./cmd/hindsight-api/... ./internal/worker/... ./internal/queue/...  -> 0 issues
bin/golangci-lint run --build-tags integration ./internal/worker/...                                       -> 0 issues
go run ./tools/devcheck   -> 42 problems, as before this task (none in the DF.2 paths)
scripts/gate/phase2-mock.sh --only R01,R02,R15,R44,R52    (default-off proof: filter and front unused)
  phase2-mock: R01-short-en-sync      pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R02-short-ru           pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R15-append-fold-x3-de  pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R44-hermes-session-ru  pass  python control identical; go equal except accepted P2-DV-31
  phase2-mock: R52-async-payload      pass  python control identical; go equal
  phase2-mock: 5/5 scenarios green, 0 failed, 0 pending
```

What the tests pin:

- **`TestPortedOnlyLeavesTheRestPending`** (real Postgres, schema bootstrapped). There are five pending rows on
  five banks: retain, retain with `_file_metadata`, graph_maintenance, consolidation and export_bank, with a
  consolidation reservation.
  - The ported-only worker claims exactly the retain and graph_maintenance rows.
  - The other three stay `pending` with no `worker_id`, and a second ported-only claim takes nothing.
  - A worker without the filter (standing in for Python) then claims the three.
- **`TestReplayOn501`**: for a 501 replay, Python receives the same body bytes, request line (including `%2F` and
  the query), Host, `Content-Type`, `Authorization`, `X-Custom`, `Content-Length` and `User-Agent` that Go
  received. A Go 200 and a Go 500 are final, and Python sees nothing. The log lines are checked too.
- **Other `hsfront` tests:**
  - `TestEmptyBodyReplay`: a request with an empty body is replayed.
  - `TestStreamingPassesThrough`: the first SSE chunk reaches the client before the backend finishes.
  - `TestBodyTooLarge`: an oversized body gets 413 from the front and reaches neither backend.
  - `TestBackendDown`: a backend that is down gives 502 with `error` in the log.
  - `TestHealthz`: returns 200, and 503 `degraded` when one side is down.

## Deviations

- **DF-DV-21:** the claim filter, including the `_file_metadata` exclusion and the required worker id.
- **DF-DV-22:** the front proxy: replay rule, the three 501 sites, chunked to `Content-Length`, the 600 MiB limit
  (413), 502 without failover, `/healthz`, and the replay's added latency.

The ids start at 21 so that they do not collide with the rows DF.1 adds at the same time.

## Assumptions

- The filter matches on the row's `operation_type`, which is the column Python's claim SQL uses. A `batch_retain`
  task's row has `operation_type = 'retain'`, while its parent row has `batch_retain` and no payload, so the
  parent is never claimed.
- The `_file_metadata` exclusion goes beyond "plus an operation_type filter". Without it, Go would claim the
  retain child of a file conversion and silently skip `record_document_file`. Hermes does not upload files, so
  the cost is nil today.
- The replay trigger is the status (501) alone, not the body. Every Go 501 is the stub body.
- Go never ran here against the real LLM; that is DF.4.

## Open issues

- **Route allowlist:** plan §0.4 also names a "route allowlist" for partial rollback of a route. It was not in
  this task's brief. The cheap version is an `hsfront` flag that lists route templates to send straight to
  Python (the `route` label is already computed per request).
- **No failover when Go is down:** while Go restarts, requests get 502 until systemd brings it back. Retrying on
  connection-refused only would be safe (nothing was sent), but it was not asked for.
- **Body buffering:** bodies are buffered in memory up to 600 MiB per request. That is fine for Hermes traffic.
  File uploads are forced off in Go (DV-04), so they reach Python through a 501 replay and are buffered first.
- **Deploy (DF.3):** the units must set `HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true` and a distinct
  `HINDSIGHT_API_WORKER_ID` (for example `familyclaw-go`) on the Go side. Python keeps its hostname id.
