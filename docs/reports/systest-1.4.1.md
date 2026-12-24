# Hindsight's 1.4.1 system tests on the port

Run on 2026-12-24 for v0.12.0, on macOS: **526 of 526 pass**, the same as for v0.11.0. For v0.9.0 and v0.10.0 it was 522 of 522, without the four tests of a
model or key per bank. For v0.8.0 it was 520 of 520; for v0.7.0 it was 490 of 490, with the [suite of 1.4.0](systest-1.4.0.md).

The suite `hindsight-system-tests` of tag v1.4.1 has 572 tests. They start real servers and workers, answer for the model
with a stub, and talk to the server only through Hindsight's Python client. 46 were not run, because they need features
that the port does not have: extension classes written in Python (15), the decision model (15) and its reranker
`typesafe` (12), and single tests for other sign-ins, provider classes and local ONNX models (4).
[`harness/systest/scope.yaml`](../../harness/systest/scope.yaml) names the reason for each.

Six of those not run, `test_82_tag_scoped_access.py`, pass when the port's setting for
[rights by tags](../getting-started.md#rights-by-tags) takes the place of their Python validator.

No file of the suite was changed. It starts servers with `uv run --project DIR hindsight-api`; a script named `uv`, first
in the `PATH`, started the port's binaries instead. The tests ran in four groups at once, each with its own copy of the
suite and its own database (`HINDSIGHT_SYSTEST_DATABASE_URL`), in about 5 minutes.
