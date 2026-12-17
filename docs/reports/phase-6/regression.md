# Regression before the dogfood-4 release (plan phase 6 §5)

The gates of phases 1 to 5, the hybrid gate and the deploy kit's checks, on the macOS host, before
the release `2a0e9e2d` went to familyclaw on 2026-12-17. Bundles: `out/evidence/REG/`.

**Result: green.**
- Every target passed, either in the first run or in a rerun on a quiet host.
- One real problem was found and fixed: the phase-1 hygiene target (below).
- The server code did not change during the regression.

## Runs

All runs used commit `66291096` unless the table says otherwise; "first" is the run of 2026-12-16 (`reg.sh`).

| Gate | First run | Rerun | Bundle of the green run |
|---|---|---|---|
| Phase 1 cloud (`make gate-p1-cloud`) | exit 2: `gate-hygiene` red | `make gate-hygiene` on `2b34d0cf`, exit 0 | `2b34d0cf…-20261217T090718Z-0e65c82a.json` |
| Phase 3 public (`scripts/p3/gate.sh public`) | exit 1: oracle timeouts at host load ≈ 40 | exit 0 | `66291096…-20261216T174702Z-*.json` |
| Phase 4 full (`phase4.sh --full`) | 14/17; G4.3, G4.4 and R-p3 red | `--only G4.3,G4.4,R-p3`: 3/3, exit 0 | `66291096…-20261216T182907Z-*.json` |
| Phase 5 (`phase5.sh`) | 11/11, exit 0 | — | `66291096…-20261216T143637Z-*.json` |
| Hybrid (`scripts/gate/hybrid.sh`) | exit 0 | — | `66291096…-20261216T165149Z-*.json` |
| Deploy kit: `lint.sh`, `dry-run.sh`, `systemd.sh` | exit 0 each | — | `66291096…-20261216T1730*.json` |
| Deploy kit: `rehearse.sh` | exit 1: port 8890 held by another program | on ports 18888–18890 (`HS_REHEARSE_PORT_BASE`), 0 failed | `2a0e9e2d…-20261217T203123Z-*.json` |

Phase 2 was closed separately on `95dae945` (G2-full twice, and the 1e6 G2.2 run 60/60):
`docs/reports/phase-2/P2.39.md`.

## Causes of the red first runs

- **Phase-1 hygiene (defect, fixed in `2b34d0cf`).** `tools/devcheck` was written in phase 1 and had not run over
  the whole deviations table since.
  - It rejected the id families added in phases 2 to 6 (141 rows).
  - It also found 12 broken rows: unescaped `|` inside code spans, and two rows with an extra cell.
  - Fix: devcheck accepts those families, and the rows are repaired. devcheck now reports 0 problems; CI runs it.
- **Phase 3 and phase 4, first run (env-flake).**
  - The host ran a 1e6 fuzz run and the regression together, next to other sessions' builds; load reached about 40.
    The Python oracle calls hit their 30 s timeout.
  - The phase-4 rerun first failed on macOS SysV shared memory: `kern.sysv.shmmni` is 32, and orphaned Postgres
    segments of killed runs filled it. 26 orphan segments were removed, and the rerun passed.
- **rehearse.sh (env).** Another project's test server held port 8890. The rehearsal takes its ports from
  `HS_REHEARSE_PORT_BASE` now (`4ca19e88`).

## Not covered here

- The Linux run of the same gates is a separate task (`LINUX`, ubuntu 24.04 container). Its platform differences
  are harness-only so far, rows H-67 to H-71.
- The run is slow because the container is limited to 2 CPUs, and it continues after the release.
