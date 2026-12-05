# Phase 0 report (harness): gate G0.1–G0.13

Date: 2026-12-05. Host: macOS 26 arm64 (18 cores). The Linux part ran in a local `ubuntu:24.04` linux/arm64
container (OrbStack, 2 CPUs).

**Verdict: the Mac gate passes.** `scripts/harness/phase0-gate.sh --twice --private --proof` exits 0.

- G0.1–G0.13 are green on both passes, private F01 included.
- Gate run: `runs/gate/20261205T061802Z/gate-summary.json`, on a clean clone of `238ec22`.
- The clone used its own `.venv-ref` with patches 01–08, matching the clone's `applied.lock`. The shared
  `.venv-ref` was not touched.
- Linux (container, one pass): G0.1–G0.7, G0.9, G0.11 and G0.12 are green; G0.9 is green on Linux for the first
  time (310 runs). Two gates are not green:
  - G0.10 is incomplete by design: the proofs run on the Mac only.
  - G0.8's record-vs-replay half is red. It compares a Linux replay with the Mac record runs, and pgvector's
    float results differ between the platforms at about 1e-7. That needs a planner decision (open question 4).
  - The Linux gate cannot run twice here: 2 CPUs, and the disk does not hold it next to the Mac gate.
- No gate result is faked. G0.12 is green with two baselines reduced by budget (AMB); its notes say so.

## Gates

| Gate | Mac, pass 1 / pass 2 | Linux container (2 CPUs, one pass) | What decides it |
|---|---|---|---|
| G0.1 unit and property tests, fuzz 60 s | green / green | green (944ec3b; red on 238ec22: `TestReplyOrderReverse` flake, fixed) | |
| G0.2 clock H1/H2, exact profile | green / green | green | proxy = replay of P0.19a's H2 startup fixtures |
| G0.3 doctor vs `doctor.expected.json` | green / green | green | Linux venv built from scratch by `setup-ref.sh` |
| G0.4 prompts `--check` | green / green | green | |
| G0.5 golden renders `--check` | green / green | green | 601 cases (≥ 380), 30 builders |
| G0.6 schemas, tools, MCP `--check` | green / green | green | |
| G0.7 oracle selftest + Go client | green / green | green | |
| G0.8 record = replay (H5) | green / green | **red, cross-platform**: replay half green (31/31, 0 misses, requests = recording, 0 hallucinated ids); vs the Mac record runs 7/31 identical, 24 differ only in pgvector floats (open question 4) | 31/31 scenarios: 0 misses, 0 hallucinated ids, requests = recording, `hsrun compare` record vs replay identical; F01 identical to its record run |
| G0.9 10 identical runs (H6) | green / green | green: 310 runs, 1395/1395 pairs, 0 misses (41 min on 2 shards) | 310 runs, 1395/1395 pairs identical, 0 misses; F01 45/45 |
| G0.10 H7, volatile reasons, refpatch proofs | green / green | incomplete by design: H7 and `TestReasonsPresent` green; proofs run on the Mac only | proofs 01–08 proven (Mac only, once before the passes); H7: the 150 ms delay is not needed for S13/S14 |
| G0.11 invariants | green / green | green (341 scenario runs, 0 violations) | 341 scenario runs per pass, 0 violations; F01 11 runs, 0 |
| G0.12 baselines and checks recorded | green / green | green (same notes) | notes: AMB LoCoMo 3 of 10 conversations, LongMemEval 10 of 70 questions (reduced, budget) |
| G0.13 twice in a row | green | — | 32/32 scenario dumps equal between passes (F01 included); misses 0/0, invariants and artifact sha256 equal |

Refpatch proofs: each patch is red without it under at least one perturbation (`insert-reverse`, `hashseed-1`,
`unordered-reverse`) and green with it under all three.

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

## How the gate went from red to green (P0.27)

The first run (`bbffe34`, clone of `e68d2fc`) had G0.8, G0.9, G0.10 and G0.13 red. Details per fix are in
`reports/phase0/P0.27.md` and `docs/research/18-phase0-checks.md` (P0.27).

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
   - `TestMissIs403AndNotRetried` race fixed.
   - The reference hung at startup under Ubuntu's libfaketime 0.9.10 (`time.sleep` in a thread → EINVAL). The
     fix is 0.9.13 from source, MT build.

## Spend (OpenRouter, production key, cap $10)

`scripts/harness/spend.sh` before this P0.27 pass and after it:

```
before: ledger total: $6.054990; cap $10.00, left $3.945010
after:  ledger total: $6.088110 (29499 calls, of it estimated $0.000000); cap $10.00, left $3.911890
        key usage: $14.412635801, baseline $8.219890621, delta $6.192745180 (includes production traffic on the same key)
```

P0.27 spent $0.033120: the F01 re-recording on RP-3a–h. The gate runs are replays and make no paid calls.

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
| P0.26 AMB (reduced scope) | 4.4502 | 7,945 |
| **Total** | **6.0881** | **29,499** |

The key's usage delta ($6.19) is $0.10 above the ledger. That difference is familyclaw production traffic on the
same key.

## Deviations recorded in phase 0

All rows are in `docs/deviations.md` at HEAD (43 rows):

- **Reference patches (D5):** RP-1 (`PYTHONHASHSEED=0`), RP-3a–RP-3h (patches 01–08). RP-2 and RP-4 were not
  needed.
- **Harness:** H-1 through H-30 (H-11 is a phase-5 Go deviation), H-C3, H-C17, H-ST1 and H-ST2.
- **P0.27 added H-30** and committed P0.19b's RP-3g, RP-3h and H-27.
- The libfaketime fix is not a deviation: it is a harness bug, and the reference's behaviour is unchanged.

## Open questions for the user

1. **Spend cap.** $3.91 of $10 is left. The plan's default AMB scope (LoCoMo conv-42…50, LongMemEval questions
   11–20) needs about $7 more (P0.26). Raise the cap, or keep the reduced AMB baseline? Default: keep it reduced.
2. **Disk.** The volume is at 99% (10–13 GB free). `runs/` holds tens of GB of earlier tasks' scratch, which I did
   not touch.
   - The Mac gate and the Linux container do not fit at the same time, so the Linux gate ran after the Mac gate.
   - May the agents delete the `runs/` trees of finished tasks?
3. **OrbStack CPUs.** The VM is capped at 2 CPUs (your setting; I left it). With 2 CPUs, the Linux G0.9 takes
   41 min (the Mac: about 19 min with 8 shards). More CPUs, or a cloud Linux runner, would make the Linux gate
   practical to run twice.
4. **Cross-platform floats (planner).** Linux replays of Mac recordings give the same requests, ids and links,
   but pgvector's cosine values differ from the Mac's by about 1e-7:
   - S11 `06-recall-birthday` `scores.semantic`: 0.7394572236905597 on the Mac vs 0.7394570097903649 on Linux.
   - S21a: 903 `memory_links.weight` values.

   The comparison tolerance is 1e-9. Options:
   - a float tolerance of about 1e-6 for cross-platform comparisons only (a deviation row);
   - Linux-made record runs.

   This also bears on phase 1, where the Go server on Linux is compared with Mac baselines.
5. **Q1 (D7), still at its default.** Production stays on all analyzer locales and the reference uses `en,ru,de`
   (H-2). C9 has the data. Change production now?
6. **`recordings/prodmode/` (34 MB, never replayed)** and the new `recordings/record-runs/` (56 MB). Keep both in
   git? Default: keep.

Planner decisions, not user decisions:

- RP-3h versus phase-3 §1.3 item 4, which keeps recall-SQL ties unpatched.
- The phase-6 threshold choice from P0.23.
