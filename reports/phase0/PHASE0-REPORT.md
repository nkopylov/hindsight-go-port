# Phase 0 report (harness): gate G0.1–G0.13

Date: 2026-12-05. Host: macOS 26 arm64 (18 cores). The Linux part ran in a local `ubuntu:24.04` linux/arm64
container (OrbStack, 2 CPUs).

**Verdict: the phase is not closed.** `scripts/harness/phase0-gate.sh --twice --private --proof` exits 1.

- Green on both passes: G0.1–G0.7, G0.11 and G0.12.
- Red: G0.8, G0.9, G0.10 and G0.13.
- Budget is not the reason: the gate itself makes no paid calls. The causes are reference nondeterminism that
  needs planner decisions (RP-3g/RP-3h, which P0.19b has left uncommitted) and two new findings below.

Gate run: `runs/gate/20261205T022538Z/gate-summary.json`, on a clean clone of `e68d2fc`. That commit is HEAD
with the gate scripts added; recordings, patches and tables are the same as `2cfa3bb`. The clone used a `.venv-ref`
with patches 01–06, matching the clone's `applied.lock`. The shared `.venv-ref` (01–08) was not touched.

## Gates

| Gate | Mac, pass 1 / pass 2 | Linux container | What decides it |
|---|---|---|---|
| G0.1 unit and property tests, fuzz 60 s | green / green | **red**: `TestMissIs403AndNotRetried` fails (see finding 3) | |
| G0.2 clock H1/H2, exact profile | green / green | green (13 checks, both sabotage refusals) | proxy = replay of P0.19a's H2 startup fixtures |
| G0.3 doctor vs `doctor.expected.json` | green / green | green | Linux venv built from scratch by `setup-ref.sh` |
| G0.4 prompts `--check` | green / green | green | 84 files, 0 uncovered literals, 11 anchors |
| G0.5 golden renders `--check` | green / green | green | 601 cases (≥ 380); byte-identical on Linux |
| G0.6 schemas, tools, MCP `--check` | green / green | green | byte-identical on Linux |
| G0.7 oracle selftest + Go client | green / green | green | Linux shows `pads_year=False` (glibc), which confirms H-21 |
| G0.8 record = replay (H5) | **red** / **red** | **red**, partial (finding 4) | see below |
| G0.9 10 identical runs (H6) | **red** / **red** | not run (2 CPUs) | see below |
| G0.10 H7, volatile reasons, refpatch proofs | **red** / **red** | not run | H7 and `TestReasonsPresent` green; proof of 04 not reproduced |
| G0.11 invariants | green / green (341 scenario runs each, 0 violations) | red (startup failures left 7 runs without the step) | |
| G0.12 baselines and checks recorded | green / green | not run | notes: AMB scopes reduced (budget) |
| G0.13 twice in a row | **red** | — | 29/32 scenario dumps equal; misses (2/2), invariants (0/0) and artifact hashes equal |

Private corpus (`--private`, F01): replay misses 0, requests equal the recording, H6 10/10 identical, invariants 0,
on both passes. G0.8 for F01 is still **incomplete**: no record run with F01's current `session.jsonl` exists
(see G0.8).

### G0.8 (H5)

- **Misses.** Every pass has 2: S19 (`05-retain-edited-tail`) and S21a (`01-retain-huge`), as P0.19b reported.
  The other 29 scenarios replay with 0 misses, 0 hallucinated ids, and request multisets equal to the
  recording's `session.jsonl`.
- **Record-vs-replay dumps and responses could not be compared for any scenario.**
  - The record runs of the committed recordings are gone. P0.19b's re-recording (RP-3a–h, uncommitted) wrote over
    `runs/p019b/rec`.
  - The gate pairs a record run with a recording only when the two `session.jsonl` files are byte-equal. No such
    pair exists.
  - With the misses fixed, G0.8 would therefore be "incomplete", not green.
- **H5 needs the record run, which is not in git.** The phase-0 plan never says where it should be kept.
  Proposal: commit the record run's final dumps (not pgdata) next to each recording, or accept
  replay-vs-replay plus request equality as H5.

### G0.9 (H6), 10 runs × 31 scenarios, 150 ms

| Scenario | Pass 1 | Pass 2 | Cause |
|---|---|---|---|
| L01 | 0/45 pairs identical (response only) | same | temporal spreading `LIMIT 10` tie at `28-locomo-q031` (P0.21 item 1). RP-3h (uncommitted) is meant to fix it |
| S19 | misses in 8/10 runs | same | `array_agg(DISTINCT …)` source order (RP-3g, uncommitted) |
| S21a | misses in 10/10 runs | same | consolidation-internal recall `LIMIT` ties (RP-3h, uncommitted) |
| S15b | 36/45 (one run differs) | 36/45 | **new**, finding 1 |
| S21f | 36/45 (one run differs) | 36/45 | **new**, finding 1 |

### G0.10

- **H7.** 5 runs at 0 ms delay, S13 and S14, identical with 0 misses on both passes. The 150 ms delay is not needed
  for them; it stays, as P0.20 decided.
- **`TestReasonsPresent`.** Green.
- **Refpatch proofs.** Rerun from the clean clone with one process per patch, merged into
  `runs/gate/20261205T022538Z/proof/report.json`.
  - 01, 02, 03, 05 and 06 are proven.
  - **04 is not proven** in the gate run (finding 2). A standalone rerun proves it again, so its "red without"
    half is unstable.

### G0.13

- `hsdump diff` between the two passes is empty for 29 of 32 scenarios, F01 included. The other three are L01, S19
  and S21a, the H6-red scenarios above.
- Misses (2 and 2), invariant counts (0 and 0) and the sha256 of `prompts/manifest.lock.json`,
  `testdata/prompts/golden/**`, `testdata/schemas/**` and `testdata/mcp/**` are equal between the passes.

## New findings (no deviation row added, nothing accepted)

1. **The startup LLM probe's `llm_requests` row is sometimes missing.** In one of 10 runs of S15b and one of S21f,
   on both passes, the dump lacks the `scope=verification` row from `verify_llm_connections`. Each server start
   writes this row.
   - The server logs "Connection verified" before alembic creates `llm_requests`, so the trace write races with
     startup.
   - P0.19b's H6 (10/10) did not show it. The gate ran with 8 shards next to the refpatch proofs and the Linux
     container.
   - Options: wait for the row in hsrun's startup, or exclude `scope=verification` rows (H-6-style, with a row).
     This is a planner decision.
2. **Patch 04's "red without" half is not stable.** Three runs of the same proof gave three different answers;
   the "green with" half held in all of them.

   | Run | S12 without 04 | S21p without 04 | Proven |
   |---|---|---|---|
   | P0.21 | red under both perturbations | red under both | yes |
   | gate (in parallel with five other proofs) | green under both | red under insert-reverse only | **no** |
   | rerun alone (`proof/p04-rerun/report.json`) | red under both | red under hashseed-1 only | yes |

   So without the patch, the tie order of the spreading links depends on more than the two perturbations
   (probably physical row order and timing). Options:
   - accept "red in at least one of N runs" for 04;
   - add a perturbation that reverses the link-insert order deterministically for this query.

   This is a planner decision. G0.10 stays red until then.
3. **Linux: `TestMissIs403AndNotRetried` is flaky.** It fails with "attempts 1 status 403 log 0": the proxy's
   session log entry is not written yet when the client already has its 403. This is a race in the test or the
   proxy (P0.5 code), seen on 2 CPUs. Mac passes.
4. **Linux: the reference hangs at startup under apt libfaketime 0.9.10.**
   - Setup: Ubuntu 24.04 (the prod OS), the `exact` profile, 2 shards on 2 CPUs.
   - 7 of 9 attempted replays never passed "Verifying connection: openrouter/openai/gpt-6-luna": `/health` not
     200 after 3 min.
   - S10 started, but its startup probe never reached the proxy (1 chat request fewer than the recording). Only
     S14 was fully clean.
   - H2 (check-clock) is green on the same container, so the clock file works. The hang is in a timed wait during
     the probe. P0.3 notes say the macOS shim (`darwin_condwait.c`) handles this only on darwin.
   - I stopped the container after 9 scenarios in about 60 min. The partial results are in
     `runs/gate-linux/l1/{gate-summary.json,partial/,platform.txt}`.
   - **The cloud gate (Linux sandbox) is blocked until this is understood.** Candidates: libfaketime 0.9.13 built
     from source as on the Mac, or `FAKETIME_DONT_FAKE_MONOTONIC=1`.
5. **`setup-ref.sh` could not build on Linux.** Its libfaketime check (`ls` of two paths) failed whenever either
   path was missing, so it always tried `sudo apt-get`. Fixed in 25e04eb, found by the Linux gate.

## Spend (OpenRouter, production key, cap $10)

`scripts/harness/spend.sh` before P0.27 and after all gate runs. They are identical: the gate made no paid calls.

```
ledger total: $6.054990 (29244 calls, of it estimated $0.000000); cap $10.00, left $3.945010
key usage: $14.379515916, baseline $8.219890621, delta $6.159625295 (includes production traffic on the same key)
```

Phase 0 by task (ledger):

| Task | USD | Calls |
|---|---|---|
| P0.19a pilot recording (+ H2) | 0.3005 | 3,598 |
| P0.19b final recording, public (two recording passes) | 0.4804 | 5,684 |
| P0.19b private F01 | 0.0288 | 252 |
| P0.23 prod-mode recall | 0.0001 | 254 |
| P0.24 live-LLM variance (3 runs) | 0.7926 | 9,224 |
| P0.25a eval embeddings | 0.0025 | 2,287 |
| P0.26 AMB (reduced scope) | 4.4502 | 7,945 |
| **Total** | **6.0550** | **29,244** |

Tokens (from `recording-cost.json` at HEAD):

- Pilot chat: 1.71 M prompt, 0.24 M completion (0.11 M reasoning); embeddings 0.12 M.
- Final public chat: 1.66 M prompt, 0.23 M completion (0.10 M reasoning); embeddings 0.12 M.
- Final private chat: 0.23 M prompt, 0.04 M completion.

The key's usage delta ($6.16) is $0.10 above the ledger. That difference is familyclaw production traffic on the
same key.

## Deviations recorded in phase 0

All of these rows are in `docs/deviations.md` at HEAD (39 rows):

- **Reference patches (D5):** RP-1 (`PYTHONHASHSEED=0`), RP-3a–RP-3f (patches 01–06). RP-2 and RP-4 were not
  needed: P0.20 measured no chunk-order or retain-group effect under the concurrency-1 knobs.
- **Harness:** H-1 through H-26 (H-11 is a phase-5 Go deviation), H-28, H-29, H-C3, H-C17, H-ST1 and H-ST2.
- **Not committed:** RP-3g, RP-3h and H-27 exist only in P0.19b's uncommitted work tree. The gate did not use them.
- **P0.27 added no row.** No mismatch was accepted.

## Open questions for the user

1. **Spend cap.** $3.95 of $10 is left. The plan's default AMB scope (LoCoMo conv-42…50, LongMemEval questions
   11–20) needs about $7 more (P0.26). Raise the cap, or keep the reduced AMB baseline? Default: keep it reduced.
2. **Disk.** The volume is at 99% (about 9 GB free). `runs/` holds about 73 GB of earlier tasks' scratch, which I
   did not touch. May the agents delete the `runs/` trees of finished tasks?
3. **Q1 (D7), still at its default.** Production stays on all analyzer locales and the reference uses `en,ru,de`
   (H-2). C9 has the data. Change production now?
4. **`recordings/prodmode/` (34 MB, never replayed).** Keep it in git? Default: keep.

Planner decisions, not user decisions:

- RP-3h versus phase-3 §1.3 item 4, which keeps recall-SQL ties unpatched.
- Where H5's record dumps are kept.
- The phase-6 threshold choice from P0.23.
- Findings 1–4 above.

## Next steps to close the phase

1. P0.19b:
   - Finish the RP-3a–h re-recording: about $0.03 for F01 plus any public scenario still missing.
   - Commit patches 07/08, `applied.lock`, the recordings and the dump rules, then run H5 and H6.
   - Keep the record runs' final dumps: G0.8 needs them.
2. Decide findings 1 and 2. Then rerun `scripts/harness/phase0-gate.sh --twice --private --proof` on the Mac.
3. Linux: fix finding 4 (and 3). Then run `scripts/harness/phase0-gate-linux.sh --gates G0.1,…,G0.13` on a
   machine with more than 2 CPUs.
