# Hindsight's 1.4.0 system tests on the port

Run on 2026-12-23 for v0.7.0, on macOS: **490 of 490 pass**. For v0.6.0 it was 455 of 455, for v0.5.0 452 of 452.

The suite `hindsight-system-tests` of tag v1.4.0 has 569 tests. They start real servers and workers, answer for the model
with a stub, and talk to the server only through Hindsight's Python client. 79 were not run, because they need features
that the port does not have (knowledge banks, the decision model, custom extensions and the like);
[`harness/systest/scope.yaml`](../../harness/systest/scope.yaml) names the reason for each. Against the list made for 1.3.3,
the five new tests of 1.4.0 and `test_57_reembed` were added. New in v0.6.0 are `test_65d` and `test_123` (the next model is
asked) and `test_78` (separate embeddings for queries); new in v0.7.0 are 35 for export, import, clone, attachments and files.

No file of the suite was changed. It starts servers with `uv run --project DIR hindsight-api`; a script named `uv`, first
in the `PATH`, started the port's binaries instead. The tests ran in four groups at once, each with its own copy of the
suite and its own database (`HINDSIGHT_SYSTEST_DATABASE_URL`), in 3 to 4 minutes.

The first run for v0.5.0 had one failure, a bug of the port: the trace of a session's check listed a search before the model call that
asked for it, because both had started in the same millisecond. It is fixed in v0.5.0, and a second
full run passed. The runs for v0.6.0 and v0.7.0 had no failure.
