# Phase 5 report: reflect, mental models, pages, directives, bank templates, MCP (Hindsight 1.3.0 → Go)

**The phase-5 gate is green twice in a row on the Mac, with the private cassette.** One command,
`scripts/gates/phase5.sh --twice --private`, ran all 11 gates two times with every result cache off. All 22 verdicts are
green and the two summaries are equal.

Two parts of the plan's closing condition are not met:

- **The Linux sandbox run was not made.** Plan §5 asks for a green public run there too.
- **The phase-4 and hybrid gates were not rerun on the final commit.** See "Before the next deploy".

`docs/reports/phase-5/gate-summary.json` is the gate's own output.

## Before the next deploy

- **Rerun `phase4.sh --prod`.** Its last run, on `fd4cebd6` (P5.36), was 13/14: `R-p3` failed in G3-A. P5.36's bundles
  show the same gate green with `TZ=UTC`. I did not look into it.
- **This task changed seven production Go files** for the linter, none with an intended change in behaviour: `webhooks/client.go`,
  `webhooks/idna.go`, `maintenance/jobs.go`, `observationtree/tree.go`, `httpapi/binding/retain_validators.go`,
  `httpapi/handlers/dryrun.go` and `retain/entities/intrabatch.go`. `embeddings.go` got only a comment. The oracles of the webhook, tree and binding packages
  pass after the change.
- **`refresh_mental_model` stays out of `worker.PortedOnly()`.** Go executes it, and it is green in G5.3, G5.4 and G5.11,
  but the mixed-fleet handover check (phase 6, P6.2 §0.4) does not exist for it. `webhook_delivery` waits for the same
  check. No task type was added to the deployed claim.
- **MCP stays on Python.** `HINDSIGHT_GO_SERVE_MCP=false` makes Go answer 501. Without that line, clients lose the 10
  knowledge-bank tools (H-11).

## Acceptance run

`HS_NO_CACHE=1 heavy.sh -- phase5.sh --twice --private --jobs 2` on `3dfb9067`, 2026-12-14, 01:54–04:59 UTC. No tracked
file was modified at the start or the end, and HEAD did not move. Bundle:
`out/evidence/P5.35/3dfb9067…-20261214T015453Z-e91c8b07.json`, exit 0.

| Gate | Result, equal in both passes | Seconds, pass 1 / 2 |
|---|---|---|
| G5.1 goldens | 11 golden and catalog tests | 2 / 2 |
| G5.2 oracles | 22 oracle runs at the plan's N, 0 mismatches, no ULP allowance | 4739 / 4693 |
| G5.3 reflect replay | 23 scenarios green on pure Go, 0 pending; private N04 equal, 0 misses | 754 / 766 |
| G5.4 mental models, pages, directives, templates | 17 scenarios equal; invariants empty after 366 steps per side | 727 / 702 |
| G5.5 HTTP contract | 11 httpdiff runs, 0 differing; specdiff on the observations, 0 violations | 151 / 156 |
| G5.6 system tests | 2 runs per pass: 387 of 387 required elements pass | 1947 / 1903 |
| G5.7 SDKs | py 37, ts 23, go 15, rust 1, the same tests as on Python | 116 / 93 |
| G5.8 MCP | 1262 calls, 0 differences; e2e 4/4 on both servers; 374 unit tests ported or excluded | 128 / 126 |
| G5.9 invariants | 38 proven on Python; Go violates only what Python violates in the same tests | 19 / 7 |
| G5.10 lint and race | `make lint` 0 issues; `go test -race ./...` green on 122 packages | 333 / 326 |
| G5.11 production mode | 36 scenarios: equal operation outcomes and stub steps | 1692 / 1770 |

R02, R03, R05 and N02 are green on pure Go. Their rows had already left `phase5a.pending.tsv` with P5.22, and
`phase5.sh` now fails if that file is not empty.

**Differences from the plan's text:**

- **G5.8, test 114:** the plan asks for 4/4. Two of the four tests fail on Python as well (H-ST1), so the gate compares with Python.
- **G5.9:** the proof on Python is reused while the invariant files are unchanged, so these two passes did not rebuild it.
- **G5.11:** M16 does not run and M07 uses a 30 s refresh interval (H-61). G5.4 compares both in full.

## The two red runs before it

| Run | Failure | Class | Fix |
|---|---|---|---|
| 1, `8cc27e98`, bundle `…20261213T201438Z-e91c8b07`, exit 1 | Pass 2, G5.6: all elements passed, but story 47_expanded sent 4 requests fewer than any recorded Python run. G5.9 fell with it, because the files it reads were not copied | `defect` of the harness | `afe61549` |
| 2, `afe61549`, bundle `…20261214T000345Z-e91c8b07`, exit 143 (I stopped it) | Pass 2, G5.10: two harness tests missed their own time limits at host load 17 | `defect` of the tests | `3dfb9067` |

**Run 1 was not a Go defect; Python does the same.** The worker's poll tick can fall between the test's two retains, and
then their facts are consolidated one by one instead of together. In 40 repeats this happened 7 times on Python and once
on Go. The check knew only seven Python runs, and none of them showed it.

The reference set now holds 39 Python runs: the old seven, 20 more, and 12 with the worker polling every 20 to 250 ms.
**The check still finds real defects:** it reports the same 17 differences on each of the two P5.31 runs (defect T3) as before,
and none on the seven later Go runs.

## What this task built

- **`scripts/gates/phase5.sh`**: the 11 gates in one or two lanes, `--twice`, `--private`, `--only`.
- **`scripts/p5/oracle.sh`**: the oracles of milestones 5B and 5C. `phase5a.sh` has those of 5A.
- **`scripts/p5/prodmode.sh`** and `prodmode_compare.py`, with a test: gate G5.11, which did not exist.
- **`scripts/p5/systest_invariants.py`**: the invariants in the system-test runs. The four new accepted cases were red in three of
  three Python runs (bundle `8649a9a4…20261213T193140Z-34a8e416`).
- **`phase5a.sh`**: `--out`, and the invariants after every step of G5.3.
- **Lint**: 44 findings fixed (the commit message says 43). `make lint` had shown only 29 of them, because it caps repeated
  messages; its other 6 were in `out/`, which it no longer reads.

Size: scripts and tests about 500 lines; no new production Go.

## The phase in numbers

- **Production Go:** about 23 200 lines in the phase's packages (the plan estimated 20 800), and 20 200 lines of tests.
- **System tests:** 499 elements, 390 in scope, 387 required.

| Natural cassette | Chat calls | Tokens in + out | USD |
|---|---|---|---|
| N02 reflect | 16 | 83 192 + 4 432 | 0.0088 |
| N03 refresh | 17 | 85 051 + 3 473 | 0.0092 |
| S20 (phase 0) | 12 | 53 509 + 2 767 | 0.0045 |

N04 is private and not in the table; P5.15m recorded it. **This task made no paid call.** The ledger stands at $12.50 of
$13.50.

## Deviations

| Plan row | Written as |
|---|---|
| P5-D1, D2, D4, D6 | not needed: the port matches (P5.23, P5.25, P5.5, P5.21) |
| P5-D3 | P5-DV-10 |
| P5-D5 | P5-DV-24, **written only now** |
| P5-D7 | H-11 |
| P5-D8 / D9 / D10 | P5-DV-11 / P5-DV-12 and 14 / P5-DV-16 |
| P5-D11 | DV-19 |
| P5-D12 | no row of its own: dead code that cannot be reached on Postgres |
| P5-D13 | P5-DV-25, **written only now** |
| P5-D14, D15, D16 | DV-09, P5-DV-22 |

The gates already accepted P5-D5 and P5-D13 before their rows existed. I added the rows after the acceptance run; nothing
the gates compare has changed.

Found during the phase: P5-DV-1 to P5-DV-25 (P5-DV-20 is closed), FC5-1 to FC5-4, H-54 to H-56 and H-58 to H-61. New here: H-61, P5-DV-24 and
P5-DV-25. H-60 was extended.

## Candidates for a fix (your decision, D12)

All are replicated as they are in Python, except FC5-4, which is in code that was not ported.

| Id | Behaviour |
|---|---|
| F-P5-1 | An upgrade of a queued refresh to a full one can be lost |
| F-P5-2 | In multi-bank MCP the tool gate looks at the session's bank, not at `bank_id` |
| F-P5-3 | The MCP token comparison is not constant-time |
| F-P5-4 | `has_mental_models` also counts pages and models with other tags |
| F-P5-5 | Reflect limits ignore bank overrides |
| F-P5-6 | A reflect on a missing bank creates the bank |
| F-P5-7 | `{{x}}` stays doubled in one reflect prompt |
| F-P5-8 | Dead branch for string `tags` over MCP (no effect) |
| P5.24 | An MCP `trigger` sent as a JSON string is refused, unlike the other tolerant parameters |
| FC5-1 | A retry beside a newer submit leaves two refreshes of one model, and both are paid |
| FC5-2 | The wall-clock ceiling never pauses a model whose LLM request hangs |
| FC5-3 | A completed batch parent keeps its error text |
| FC5-4 | Imported facts have no semantic self-link |

F-P5-9 (duplicate concurrent refreshes) was refuted on Python.

## Open issues

1. The Linux run of `phase5.sh --twice` (without `--private`).
2. `phase4.sh --prod` on this commit, and the G3-A failure outside UTC.
3. The handover checks for `refresh_mental_model` and `webhook_delivery`.
4. `internal/retain/fold` does not compile its tests with the `oracle` and `integration` tags together. No gate builds it so.
5. Five Go files are not `gofmt`-clean, for example `internal/retain/store/checkpoints.go`. The linter does not check this.
6. `POST /recall` has its own recall limit, beside the one of reflect and MCP (P5-DV-21).
7. The optional Claude Code smoke over MCP was not run.

## LLM sources

The scripted stub, committed cassettes, the system-test stub and MockLLM. The private N04 cassette was replayed locally;
only its counts appear here.
