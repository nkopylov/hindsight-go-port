# BUDGET: hard spend cap for paid phase-0 calls

Host: macOS 26 arm64, 2026-12-04. No paid calls made. Every check ran against a fake upstream on loopback,
plus one free `GET /api/v1/key` from `spend.sh`.

User decisions (2026-12-04): recordings run on this Mac with the production OpenRouter key (Q2). Phase 0 as a
whole has a hard cap of $10 (Q3). Key usage before phase 0 (baseline) was $8.219890621.

## What was built

- `internal/harness/replay/budget.go`
  - `Ledger`: the JSON spend file (default `~/.config/hindsight-go-port/spend.json`). It has a total, a call
    count and a per-run breakdown (`usd`, `calls`, `estimated_usd`/`estimated_calls`, `refused`, `first`,
    `last`).
  - Updates are a read-modify-write under `flock` on `<ledger>.lock`. The new content goes to a temp file
    (mode 0600, fsync) that is renamed over the ledger. The directory is created 0700.
  - Reads take no lock, because the rename makes them atomic. A missing file counts as $0. A corrupt file
    refuses every call (fails closed).
- `BudgetUpstream`: a wrapper around any `Upstream`.
  - Before each upstream call it reads the ledger. If `total >= cap`, it refuses the call: the error goes
    through the proxy's existing pass-through path as HTTP 402
    `{"error":{"type":"budget_exceeded",...}}`, nothing is stored, the log gets the line
    `hsreplay: BUDGET EXCEEDED: refusing <path>: ledger total $X >= cap $Y (<ledger>, run <label>)`, and
    `refused` goes up by one.
  - After each answer, `CallCost` charges the ledger. The amount is OpenRouter's `usage.cost` when present.
    Otherwise it is an estimate, logged and marked `estimated`:
    - `usage` tokens × public prices: gpt-6-luna $0.10/M prompt and $0.50/M completion,
      text-embedding-3-small $0.02/M. Any other model is priced at $10/M prompt and $40/M completion.
    - With no `usage` at all: request and answer bytes / 2 as tokens.
    - A non-200 answer without `usage` is free.
  - If a ledger write fails, the wrapper stops all further calls.
- Replay never touches the ledger:
  - In `--mode replay`, no upstream (and so no wrapper) is built.
  - Answers that replay serves from the store never reach the wrapper. A test checks that the ledger bytes stay
    the same.
- `cmd/hsreplay`: new flags `--budget-usd`, `--budget-ledger` (default above) and `--budget-run` (default
  `hsreplay/<corpus>[/<run-dir name>]`).
  - A record mode against a non-loopback upstream without `--budget-usd` is a fatal error.
  - On loopback (devstub), the cap is optional.
- `cmd/hsrun` (`run`, `repeat`): new flags `--budget-usd` (default `$HSRUN_BUDGET_USD`) and `--budget-ledger`.
  - The proxy runs inside hsrun, so hsrun wraps its own upstream; there is no hsreplay child process to pass
    the flags to.
  - A record mode against a paid (non-loopback) upstream refuses to start without a cap. The run label is
    `hsrun/<out dir name>`.
  - devstub and other loopback upstreams are not charged, so MockLLM runs keep working without a cap.
- `scripts/harness/spend.sh` (→ `spend.py`): prints the ledger total, cap and remaining amount, the per-run
  breakdown, and the live key usage and its delta against the baseline.
  - The key comes from the env file and goes only into the request header. Only numbers are printed; on an
  error, only the exception class.
  - Options: `--no-live`, and the env vars `SPEND_LEDGER`, `OPENROUTER_ENV_FILE`, `SPEND_BASELINE_USD` and
    `SPEND_CAP_USD`.
- `scripts/harness/guard_private.py`: every staged blob, binary ones included, is refused when it contains
  the OpenRouter key prefix or the literal key value. The key value is read from
  `~/.config/hindsight-go-port/openrouter.env`, or from `GUARD_PRIVATE_KEY_ENV`, and is never printed.
  - The prefix constant in the source is split so the file passes its own check.
  - The self-test has 3 new cases and checks, for every case, that the key is not printed.

## Verification

```
$ go test -count=1 -race ./internal/harness/replay/ ./cmd/hsrun/ ./cmd/hsreplay/
ok  	.../internal/harness/replay	6.830s
ok  	.../cmd/hsrun	1.287s
$ go test -count=1 -v -run 'CallCost|Ledger|Budget|Loopback|RecordNeedsBudget' ./internal/harness/replay/ ./cmd/hsrun/
--- PASS: TestCallCost                    (cost / token estimate / byte estimate / unknown model / free errors)
--- PASS: TestLedgerConcurrentProcesses   (3 processes x 4 goroutines x 25 charges = 300 calls, $3.00 exact; 0600/0700; no temp files left)
--- PASS: TestLedgerCorruptFailsClosed
--- PASS: TestBudgetCapTripsMidRun        (fake HTTP upstream at $0.40/answer, cap $1: calls 1-3 200, call 4 and an embeddings call 402,
                                           upstream hit 3 times, ledger $1.20, refused=2, nothing stored; replay over the cap: 200, ledger unchanged)
--- PASS: TestBudgetSharedAcrossProxies   (two proxies, one ledger: both stop once the total reaches the cap)
--- PASS: TestIsLoopbackURL
--- PASS: TestRecordNeedsBudget           (HSRUN_BUDGET_USD default; paid upstream without cap refused; loopback not charged)
$ scripts/harness/guard-private.sh --self-test | tail -1
guard-private self-test: ok
```

End to end, with the built `hsreplay` binary against a fake upstream on loopback that charges $0.40 per answer,
`--budget-usd 1` and a temp ledger:

```
call 1: 200
call 2: 200
call 3: 200
call 4: 402
hsreplay: spend cap $1.00, ledger /tmp/budget-e2e.i0sN/spend.json, run e2e
hsreplay: BUDGET EXCEEDED: refusing /chat/completions: ledger total $1.200000 >= cap $1.00 (/tmp/budget-e2e.i0sN/spend.json, run e2e)
ledger total: $1.200000 (3 calls, of it estimated $0.000000); cap $10.00, left $8.800000
  e2e   $1.200000  calls 3  estimated 0  refused 1
-rw------- spend.json
-rw------- spend.json.lock
```

Spend (real ledger and key):

```
$ scripts/harness/spend.sh
ledger: ~/.config/hindsight-go-port/spend.json
ledger total: $0.000000 (0 calls, of it estimated $0.000000); cap $10.00, left $10.000000
key usage: $8.219890621, baseline $8.219890621, delta $0.000000000 (includes production traffic on the same key)
```

## How to run a paid recording

```
set -a; . ~/.config/hindsight-go-port/openrouter.env; set +a; \
  go run ./cmd/hsreplay --corpus synthetic --mode record --budget-usd 10 --run-dir runs/rec-x ...
HSRUN_BUDGET_USD=10 hsrun run --profile exact --mode record ...   # same env loading in the same command
scripts/harness/spend.sh                                          # before and after
```

## Decisions and open issues

- **Overshoot.** The check happens before each call. Calls already in flight when the total crosses the cap
  still finish and are charged. The overshoot is at most one answer per concurrent call, about $0.001 each with
  gpt-6-luna at the exact profile's concurrency, so tiny next to $10.
  - Upstream retries (5xx/429) happen inside `HTTPUpstream`, below the wrapper. A retried call is checked once
    and charged once, on its final answer.
- **Calls the ledger cannot see.** A call that fails after OpenRouter has billed it is not charged: a client
  abort, or a network error after the request was sent. The live key delta in `spend.sh` is the cross-check.
- **Live delta includes production.** The key also serves familyclaw, so the live delta counts its traffic
  too. The hard cap applies to the ledger, not to the key.
- **No `/generation` fallback.** The fallback for a missing `usage.cost` is the conservative estimate, not
  `GET /api/v1/generation?id=`. That endpoint lags behind the answer and would need the key inside the proxy's
  cost path. OpenRouter returns `usage.cost` on every chat and embeddings answer, so the estimate should
  rarely apply. When it does, the log shows it and `estimated_*` in the ledger counts it.
- **Loopback upstreams are never charged.** In `hsrun`, a loopback upstream is never charged and never needs a
  cap. In `hsreplay`, an explicit `--budget-usd` charges any upstream, which the end-to-end check above relies
  on.
- No deviations rows: no reference behaviour was compared.
