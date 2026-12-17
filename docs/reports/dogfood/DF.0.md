# DF.0: plan amendment D14 "Dogfood early instead of a prod shadow"

## Built

- `docs/plan/README.md`:
  - §1: the third proof layer is now "synthetic parallel runs plus dogfood". The totals drop from ≈ 318 to
    ≈ 310 agent-days, with phase 6 at 27.25 instead of 35. Tools are ≈ 14k Go (was 16k) and tests ≈ 41k
    (was 42k).
  - §1 calendar: Go serves the family from DF.5, about 6 plan-weeks earlier than the old cutover P6.17. Python
    removal lands at about 17–18 weeks, roughly one week later than the old phase-6 close, because the 14-day
    window now comes after phase 5.
  - §1 money: the shadow synthetics, the 48 h calibration and the judge are gone. The live smoke runs under the
    shared $12.90 budget, which leaves ≤ $0.50.
  - §2: new mermaid (DF wave → DF.5 → release train → Python removal) and a new order list. The old items 5–7
    are struck through, not deleted.
  - §3: D14 with the user's words, what replaces the shadow, what is kept, the risks, the numbers and the
    superseded tasks. The "no concurrent Python/Go on one DB" and "shadow threshold" revisions are struck
    through.
  - §4: questions 10, 18, 19, 22, 24, 27, 28 and 33 are annotated or struck. New row 35 records D14 as answered.
  - §5 and §6: the MAC-ONLY row and the gate row for phase 6 are updated, and the DF-DV- prefix is added. Open
    gaps 2 and 3 are annotated.
- `docs/plan/phase-6-shadow-cutover.md`:
  - new §0 (the current plan of the phase):
    - 0.1: the decision and the reasons;
    - 0.2: the hybrid topology `hsfront` :8888 → Go :8890, falling back to Python :8889 on a 501. Go uses pg0
      directly. The Go worker claims only the types listed in `execute.go`, and its worker id is not the
      hostname;
    - 0.3: a status table for every P6.k (kept, reframed or superseded);
    - 0.4: DF.0–DF.5 and the release train, with estimates and the agent-day arithmetic;
    - 0.5: dependencies and the critical path (≈ 3 agent-days to the first deploy);
    - 0.6: gates G6.D1 (hybrid parity), G6.D2 (budgeted live smoke), G6.D3 (deploy) and G6.D4 (Python removal);
    - 0.7: risks D-R1..D-R10;
    - 0.8: the expected DF-DV rows.
  - The headings of superseded tasks, gates, appendix sections and other sections are marked "dropped D14" or
    "rethought D14". Nothing is deleted.

## Agent-day arithmetic (phase 6)

| | agent-days |
|---|---|
| old phase 6 (sum of tasks) | 34.75 |
| superseded: P6.4 2, P6.5 1, P6.6 1, P6.7 1.75, P6.8 1, P6.10 1.75, P6.11 1.75, P6.13 0.5, P6.14 observation 3.5 | −14.25 |
| P6.12 cut to a backup/restore and rollback drill | −0.75 |
| new: DF.0 0.25, DF.1 1, DF.2 1, DF.3 1.75, DF.4 1.5, DF.5 0.5, release train 6 × 0.25 | +7.5 |
| **new phase 6** | **27.25 (−7.5)** |

## Verification

```
grep -n -E "^### (P6|B)\.|dropped D14\) \|" docs/plan/phase-6-shadow-cutover.md
```

Every P6.0–P6.20 heading carries its D14 status. G6.6, G6.7, G6.8, G6.10 and G6.11 are marked "dropped D14". B.1
and B.2 are marked superseded, and B.3 is replaced by `rollback.sh`. Each sum in §0.3 and §0.4 was checked by
hand: 19.75 kept, plus 14.25 superseded, plus 0.75 cut, equals 34.75. Nothing else needs running, since this is a
docs-only change.

## Assumptions

- DF.1–DF.5 are numbered by this amendment: DF.1 covers gaps a and b, DF.2 gap c, DF.3 gap d and DF.4 gap e plus
  the hybrid gate. If the coordinator numbered the wave differently, the coordinator's numbers win (§0.4 says so).
- The estimates for DF.1–DF.5 and the release train (6 waves × 0.25) are my own; the phase plans do not give them.
- The Python-removal rule: the user's request gives "phases 4–5 ported + 0 Python-served requests for 14 days".
  G6.D4 adds a static check, 0 `stub-501` routes in scope and no unported task types in the Go worker. It also
  says honestly that the 14-day window alone is weak at about two sessions a week.
- The calendar claims are in plan-weeks from the README estimates, not real dates.

## Deviations

None in `docs/deviations.md`. §0.8 lists the DF-DV rows that DF.1–DF.3 are expected to write.

## Open issues

- P4.31 (mixed-fleet stress) and P6.2 are now prerequisites before Go claims consolidation. The phase-4 plan file
  is not edited; §0.4 and §0.5 of phase 6 record the dependency.
- Bank-config caches: Python keeps a TTL cache, so a config write made through Go stays stale in Python until the
  TTL expires (D-R2). This is a dogfood operating rule; it is not fixed in code.
