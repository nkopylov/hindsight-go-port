# Hindsight's 1.4.1 system tests on the port

Run on 2026-12-24 with v0.13.2, on macOS. **All 568 pass.**

The suite `hindsight-system-tests` of tag v1.4.1 has 572 tests. They start real servers and workers, answer for the model
with a stub, and talk to the server only through Hindsight's Python client. 4 were not run, because they need features
that the port does not have: a Python class that sees every model call, a Python class as the LLM provider, and local ONNX
models (2). The 14 tests with other extension classes ran against a server with the same classes written in Go
([`harness/systest/plugins`](../../harness/systest/plugins)).
[`harness/systest/scope.yaml`](../../harness/systest/scope.yaml) names the reason for each.

The six tests of `test_82_tag_scoped_access.py` also pass when the port's setting for
[rights by tags](../getting-started.md#rights-by-tags) takes the place of their Python validator.

No file of the suite was changed. It starts servers with `uv run --project DIR hindsight-api`; a script named `uv`, first
in the `PATH`, started the port's binaries instead. The tests ran in three groups at once, each with its own copy of the
suite and its own database (`HINDSIGHT_SYSTEST_DATABASE_URL`), in about 5 minutes.
