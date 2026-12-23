# Hindsight's 1.4.1 system tests on the port

Run on 2026-12-23 for v0.8.0, on macOS: **520 of 520 pass**. For v0.7.0 it was 490 of 490, with the [suite of 1.4.0](systest-1.4.0.md).

The suite `hindsight-system-tests` of tag v1.4.1 has 572 tests. They start real servers and workers, answer for the model
with a stub, and talk to the server only through Hindsight's Python client. 52 were not run, because they need features
that the port does not have: extension classes written in Python (19), the decision model (15) and its reranker
`typesafe` (12), and single tests for other providers, local ONNX models and tracing (6).
[`harness/systest/scope.yaml`](../../harness/systest/scope.yaml) names the reason for each.

No file of the suite was changed. It starts servers with `uv run --project DIR hindsight-api`; a script named `uv`, first
in the `PATH`, started the port's binaries instead. The tests ran in four groups at once, each with its own copy of the
suite and its own database (`HINDSIGHT_SYSTEST_DATABASE_URL`), in about 3 minutes.
