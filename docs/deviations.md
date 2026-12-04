# Deviations from Hindsight 1.3.0 (47831d5)

Every intentional behavioural difference between this port and the Python original.
An entry is required before a gate may accept a mismatch.

| # | Area | Original behaviour | Port behaviour | Reason | Test that pins it |
|---|------|--------------------|----------------|--------|-------------------|

## Reference patches

Patches applied only to the reference copy in `.venv-ref` (D5); never to `reference/`.

| # | Area | Original behaviour | Port behaviour | Reason | Test that pins it |
|---|------|--------------------|----------------|--------|-------------------|

## Harness

Harness-only differences from production; they do not change production or the Go server.

| # | Area | Original behaviour | Port behaviour | Reason | Test that pins it |
|---|------|--------------------|----------------|--------|-------------------|
| H-5 | Reference environment | prod venv: `python3 -m venv` + `pip install`, no lock; Ubuntu CPython 3.12.3; PG 18.7 / pgvector 0.8.7 from pg0-embedded 0.18.1 | `.venv-ref` built by `uv` from the prod freeze (17 Appendix A, `--no-deps`, pip 26.3 seeded) with `hindsight-api-slim==1.3.0` as the PyPI wheel (not the submodule at 47831d5); uv-managed CPython 3.12.3 (python-build-standalone); PG 18.7 / pgvector 0.8.7 unpacked by pg0 0.18.1; installer recorded as `uv` | reference = prod, not `uv.lock` and not HEAD (17 F1, Appendix A); wheel files = `git archive v1.3.0` (18, P0.2) | `scripts/harness/doctor.sh` vs `harness/ref/doctor.expected.json` (G0.3), `harness/ref/hindsight_api.sha256`; prod sha256 in P0.15 |
