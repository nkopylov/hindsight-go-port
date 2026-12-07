# Phase 0 report (harness): gate G0.1–G0.13

Date: 2026-12-05. Host: macOS 26 arm64 (18 cores). The Linux part ran in a local `ubuntu:24.04` linux/arm64
container (OrbStack, 2 CPUs).

**Verdict: the phase-0 gate passes on the Mac and on Linux.** Both ran on clean clones of `6babdfa`.

- **Mac:** `scripts/harness/phase0-gate.sh --twice --private --proof` exits 0.
  - G0.1–G0.13 are green on both passes, private F01 included.
  - Summary: `runs/gate/c2b/gate-summary.json`.
  - The clone used its own `.venv-ref` with patches 01–08, matching its `applied.lock`. The shared `.venv-ref`
    was not touched.
- **Linux:** `scripts/harness/phase0-gate-linux.sh --gates all --twice --proof --jobs 2` exits 0.
  - G0.1–G0.13 are green on both passes, on the public corpus (plan §5).
  - Summary: `runs/gate-linux/c2b/gate-summary.json`.
  - G0.8 compares the Linux replays with the Mac record runs in cross-platform mode (D-XPLAT, H-31), on 31/31
    scenarios.
  - The refpatch proofs 01–08 ran in the container too, and all are proven.
- No gate result is faked. G0.12 is green. One baseline is still reduced by budget: AMB LoCoMo, 6 of 10
  conversations. LongMemEval now has the plan-default scope. The G0.12 note says so; see "After the gate: AMB extension".

## Gates

| Gate | Mac, pass 1 / pass 2 | Linux container, pass 1 / pass 2 | What decides it |
|---|---|---|---|
| G0.1 unit and property tests, fuzz 60 s | green / green | green / green | |
| G0.2 clock H1/H2, exact profile | green / green | green / green | proxy = replay of the committed H2 startup fixtures (`testdata/h2-fixtures`) |
| G0.3 doctor vs `doctor.expected.json` | green / green | green / green | Linux venv built from scratch by `setup-ref.sh` |
| G0.4 prompts `--check` | green / green | green / green | |
| G0.5 golden renders `--check` | green / green | green / green | 601 cases (≥ 380), 30 builders |
| G0.6 schemas, tools, MCP `--check` | green / green | green / green | |
| G0.7 oracle selftest + Go client | green / green | green / green | |
| G0.8 record = replay (H5) | green / green: 31/31 identical to the record runs; F01 identical | green / green: 31/31 identical to the Mac record runs in cross-platform mode | 31 scenarios: 0 misses, 0 hallucinated ids, requests = recording, `hsrun compare` record vs replay identical |
| G0.9 10 identical runs (H6) | green / green; F01 45/45 | green / green | 310 runs, 1395/1395 pairs identical, 0 misses |
| G0.10 H7, volatile reasons, refpatch proofs | green / green | green / green | proofs 01–08 proven (once per gate, before the passes); H7: the 150 ms delay is not needed for S13/S14; `TestReasonsPresent` ok |
| G0.11 invariants | green / green; F01 11 runs, 0 | green / green | 341 scenario runs per pass, 0 violations |
| G0.12 baselines and checks recorded | green / green | green / green | input: committed `baselines/python-1.3.0/check-results.json`; notes at gate time: AMB LoCoMo 3 of 10 conversations, LongMemEval 10 of 70 questions. After the AMB extension (re-run of G0.12 alone, green): one note, LoCoMo 6 of 10 conversations (reduced, budget); LongMemEval at plan default, no note |
| G0.13 twice in a row | green: 32/32 dumps equal (F01 included) | green: 31/31 dumps equal | misses 0/0; invariants and artifact sha256 equal between the passes |

**Cross-platform mode (D-XPLAT).** On the Mac, G0.8 compares at 1e-9, as every same-platform comparison does (G0.9,
G0.13 on both hosts). Off the Mac, the gate passes `--cross-platform` to G0.8's record-vs-replay compare. That
mode accepts pgvector-derived floats up to 1e-6 absolute: `scores.*` in responses and `memory_links.weight`. Ids,
links, order, requests and every other value stay exact. C1 measured the largest delta at 8.1e-7 (S21a
`memory_links.weight`). Phase 1 should re-check that margin when Go on Linux is first compared with the Mac
baselines.

Refpatch proofs: each patch is red without it under at least one perturbation (`insert-reverse`, `hashseed-1`,
`unordered-reverse`) and green with it under all three. That holds on both platforms.

| Patch | Scenarios | Red without under |
|---|---|---|
| 01 RP-3a | S13, S14, S19, S21b, S21g, S21h, L01 | per scenario, at least one |
| 02 RP-3b | S21g, S21h, L01 | ditto |
| 03 RP-3c | L01, S13, S14, S19 | ditto |
| 04 RP-3d | S12, S21p | `unordered-reverse` only (deterministic since the new perturbation) |
| 05 RP-3e | P05 reflect tool trace | all three |
| 06 RP-3f | S14, S21h | S14 `insert-reverse`; S21h all three |
| 07 RP-3g | S21a, L01 | all three |
| 08 RP-3h | S21a, L01 | all three |

## How the gate went from red to green

The first run (`bbffe34`, clone of `e68d2fc`) had G0.8, G0.9, G0.10 and G0.13 red. Details per fix are in
`reports/phase0/P0.27.md`, `C1.md`, `C2.md` and `docs/research/18-phase0-checks.md` (P0.27).

1. **P0.19b's uncommitted fix-up** (patches 07/08, all recordings on RP-3a–h) was checked (H5 31/31 identical)
   and committed (`f8133ec`). It fixed L01, S19 and S21a.
2. **G0.8 record runs** are kept in git: `recordings/record-runs/` (56 MB). F01's are under the gitignored
   `recordings/private/record-runs`.
3. **S15b/S21f**: the startup LLM check's `llm_requests` row exists by timing. It is left out of dumps (H-30).
4. **Proof 04** became deterministic with a perturbation that reverses the rows of the spreading query
   (`--reverse-unordered`). Proofs 07 and 08 were added.
5. **S21p (second run)**: libfaketime 0.9.13's plain library let a thread read the real clock. The MT library
   fixes it (`238ec22`).
6. **Linux**:
   - `TestMissIs403AndNotRetried` race fixed; `TestReplyOrderReverse`'s control spaced wider (`944ec3b`).
   - The reference hung at startup under Ubuntu's libfaketime 0.9.10 (`time.sleep` in a thread → EINVAL). The
     fix is 0.9.13 from source, MT build.
7. **C1**: cross-platform mode for G0.8 (H-31). The H2 fixtures and the check results are committed, so the gate
   needs nothing from the source worktree's `runs/`.
8. **C2**:
   - The refpatch proofs run in the Linux gate (`02959f4`).
   - G0.13 no longer aborts a gate run without `--private` (`6babdfa`). Before that fix, the first two-pass Linux
     run had both passes green but stopped before its summary.

## Spend (OpenRouter, production key, cap $10, raised to $14 on 2026-12-05)

`scripts/harness/spend.sh` after both gates:

```
ledger total: $6.088110 (29499 calls, of it estimated $0.000000); cap $10.00, left $3.911890
key usage: $14.412647421, baseline $8.219890621, delta $6.192756800 (includes production traffic on the same key)
```

The C1 and C2 gate runs are replays and make no paid calls; the ledger was unchanged since P0.27.

After the AMB extension (`SPEND_CAP_USD=14 scripts/harness/spend.sh`):

```
ledger total: $12.397227 (37633 calls, of it estimated $0.000000); cap $14.00, left $1.602773
key usage: $20.786285761, baseline $8.219890621, delta $12.566395140 (includes production traffic on the same key)
```

Phase 0 by task (ledger):

| Task | USD | Calls |
|---|---|---|
| P0.19a pilot recording (+ H2) | 0.3005 | 3,598 |
| P0.19b final recording, public (two recording passes) | 0.4804 | 5,684 |
| P0.19b private F01, first pass | 0.0288 | 252 |
| P0.27 private F01 on RP-3a–h | 0.0331 | 255 |
| P0.23 prod-mode recall | 0.0001 | 254 |
| P0.24 live-LLM variance (3 runs) | 0.7926 | 9,224 |
| P0.25a eval embeddings | 0.0025 | 2,287 |
| P0.26 AMB, first pass (cap $10) | 4.4502 | 7,945 |
| P0.26 AMB, extension (cap $14) | 6.3091 | 8,134 |
| **Total** | **12.3972** | **37,633** |

The key's usage delta is about $0.17 above the ledger. That difference is familyclaw production traffic on the same
key.

## Deviations recorded in phase 0

All rows are in `docs/deviations.md` at HEAD (44 rows):

- **Reference patches (D5):** RP-1 (`PYTHONHASHSEED=0`), RP-3a–RP-3h (patches 01–08). RP-2 and RP-4 were not
  needed. RP-3h stays, and phase 3 implements its tie-break in Go (phase-3 §1.3 item 4).
- **Harness:** H-1 through H-31 (H-11 is a phase-5 Go deviation), H-C3, H-C17, H-ST1 and H-ST2.
  - H-2 has matched production since 2026-12-04 (Q1); the row is kept for history.
  - H-31 is the cross-platform float tolerance (C1).
- The libfaketime fix is not a deviation: it is a harness bug, and the reference's behaviour is unchanged.

## After the gate: AMB extension (cap $14, P0.26)

The user raised the phase-0 cap to $14 (hard) for the plan-default AMB scope. Details are in `reports/phase0/P0.26.md`.

- **Corrected estimate first.** It was committed in `db4dde3` before the first extension call, with Gemini answer and judge
  x2.3 and retain x0.5. The plan default costs $15.25. The part not yet run cost $11.01 against $7.91 available, so it did
  not fit. The earlier "about $7 more" was wrong.
- **LongMemEval: plan default.** single-session-user `--query-limit 20`: 20 questions, accuracy **0.65** (95% CI
  0.45–0.85). Spend $1.63 in all, 0.93x the corrected estimate.
- **LoCoMo10: 6 of 10 conversations** (conv-26…44), 885 questions, accuracy **0.838** (95% CI 0.814–0.862).
  Spend $9.08 in all, 1.17x corrected.
  - AMB aborted conv-42 on one answer that stayed unparseable after every retry (Gemini ran away). Its result was
    rebuilt from the recorded judge calls; the same rebuild reproduces AMB on 385/385 questions of the other conversations.
  - From conv-43 on, a runtime fix scores such an answer as wrong instead of aborting (H-29).
  - conv-47 did not fit under the cap with the 1.25x margin. conv-47…50 would need about $6 more.
- `scripts/harness/phase0-gate.sh --gates G0.12` re-run after the extension: green, with one note (LoCoMo
  reduced).

## Open questions for the user

1. **OrbStack CPUs (optional speed-up).** The VM is capped at 2 CPUs (your setting; left as is). The two-pass Linux
   gate with proofs takes about 2 h 15 min: proofs 48 min, then about 45 min per pass (the Mac: about 76 min). More CPUs would make it faster. Nothing depends on it.

For the planner (not a user question): the phase-6 threshold choice from P0.23.
