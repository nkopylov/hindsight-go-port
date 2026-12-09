# DF2.2 Per-route pin to Python in hsfront

I did not touch familyclaw: no ssh and no deploy. I made no LLM calls (no fixture is involved), so the spend
ledger is unchanged. Tests ran on the Mac and in the local systemd container (`test/systemd.sh`).

## Built

- **`cmd/hsfront`**:
  - New flag `-python-routes`, default `$HSFRONT_PYTHON_ROUTES`. It takes a comma-separated list of
    `METHOD TEMPLATE`, the log's `method` and `route` fields, for example
    `POST /v1/default/banks/{bank_id}/memories/recall`.
  - A request whose method and route template (`router.Label`) are in the set goes straight to Python. It does
    not try Go first. The body is buffered as before, so the 413 limit and the error paths stay the same.
  - The log line is `"side":"python","reason":"pinned"`, with no `go_status`. `reason` is `omitempty`, so lines
    for unpinned requests are byte-identical to before.
  - `New` rejects an entry that is not the `METHOD TEMPLATE` of a declared route in `httpapi.Routes`. Methods are
    case-sensitive, and a concrete path is not a template. A typo therefore fails at start and does not silently
    send the route to Go.
  - New flag `-check`: validates the flags and exits. `pin.sh` uses it before restarting hsfront.
  - An empty list (the default) keeps today's behaviour.
- **`deploy/familyclaw`**:
  - `env/hsfront.env` holds `HSFRONT_PYTHON_ROUTES=""`. `hsfront.service` reads it through
    `EnvironmentFile=-/home/openclaw/.hindsight-go/hsfront.env`.
  - `activate.sh` installs the file only when it is missing, so a deploy keeps an existing pin.
  - The activation recall check now also accepts `"side":"python","reason":"pinned"`. Before this, a deploy with
    recall pinned would have failed and rolled back.
  - `pin.sh [--dry-run] 'ROUTES'` (`''` unpins all) does the following:
    - It checks the list locally against a safe character set before quoting it.
    - On the server, it runs `remote/pin.sh` with the list in the environment. That script runs
      `hsfront -check`, rewrites the line in `hsfront.env`, and restarts `hsfront.service` only.
    - It waits up to 60 s for `/healthz`. If hsfront is not healthy by then, it restores the previous file and
      restarts hsfront again.
  - `status.sh` shows `hsfront_pinned_to_python`. The hsfront summary (`hsfront-summary.jq`) adds
    `pinned <route>\t<count>` lines.
  - The README has the one-liners:
    `deploy/familyclaw/pin.sh 'POST /v1/default/banks/{bank_id}/memories/recall'` and
    `deploy/familyclaw/pin.sh ''`.

## Verification

```
$ go test -race -count=1 -p 4 ./cmd/hsfront/ -v | grep -E '^(--- |ok)'
--- PASS: TestReplayOn501 / TestReplayOnGoRouterStub / TestEmptyBodyReplay / TestStreamingPassesThrough
--- PASS: TestBodyTooLarge / TestBackendDown / TestHealthz
--- PASS: TestPinnedRouteServedByPython (0.01s)
--- PASS: TestPythonRoutesRejected (0.08s)
ok  	github.com/nkopylov/hindsight-go-port/cmd/hsfront	2.065s
```

The new tests check the following:

- **`TestPinnedRouteServedByPython`**:
  - A pinned recall through the front returns the same status, body and headers as the same request sent to
    Python directly. Python receives the same URI (`fam%20ily`, query kept), body and auth.
  - Go receives nothing for the pinned route.
  - An unpinned route is served by Go, and reflect is still replayed on 501.
  - The log has exactly one `"reason"`, on the pinned line: `"side":"python","reason":"pinned"`.
- **`TestPythonRoutesRejected`**: rejects a misspelled template, a wrong method, a missing method, a lowercase
  method and a concrete path. Empty lists and lists of only commas are accepted.

```
$ deploy/familyclaw/test/lint.sh      -> lint: shellcheck clean
$ deploy/familyclaw/test/dry-run.sh   -> dry-run: 0 failed  (new: pin passes the list in env, -check before the
                                         restart, restarts hsfront only, refuses a quote)
$ deploy/familyclaw/test/systemd.sh   -> systemd: 0 failed
  PASS hsfront.env installed with no pinned route
  PASS pin.sh recall: Python serves it, log side=python reason=pinned, only hsfront restarted
  PASS pin.sh rejects an unknown route before touching hsfront
  PASS status.sh shows the pinned route and its requests
  PASS re-install of the same build is idempotent
  PASS a deploy keeps the pin; activation accepts a pinned recall
  PASS pin.sh '': recall back on Go
  ... (all earlier DF.3 checks still pass)
```

"Only hsfront restarted" compares the `InvocationID` of each of the three units before and after the pin.

## LOC

- `cmd/hsfront`: main.go +48/−6, main_test.go +81.
- Deploy kit, existing files: +60/−7.
- New files: `pin.sh` (30 lines), `remote/pin.sh` (23) and `env/hsfront.env` (4).

## Deviations

None. Pinning is front-only tooling and does not change how either server behaves. No `docs/deviations.md` or
`docs/port-map.tsv` rows were needed.

## Open issues and assumptions

- **A deploy keeps the pin.** It does not reset it. A pin is a rollback for a Go bug, and a new build that does not
  fix the bug should not quietly unpin. `status.sh` shows the pin so it is not forgotten. Unpin with
  `pin.sh ''`.
- **Matching uses the route template, not the concrete path.** Pinning one bank only is not supported.
- **A pinned route skips Go completely.** No shadow call is made to Go.
- **The deploy scripts write the list in double quotes**, for example `HSFRONT_PYTHON_ROUTES="..."`. systemd strips
  the quotes; the container test confirms it.

## LLM sources

None (no LLM-dependent fixture).
