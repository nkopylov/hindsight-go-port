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
| H-7 | Python oracle (D2 fuzzing) | Python accepts lone surrogates (`"\ud800"` from JSON) in every string function | the oracle refuses them as `ProtocolError` in requests and `OracleEncodeError` in results; seeds and fuzz inputs are valid UTF-8 only | Go strings cannot carry them and the JSON-lines protocol would turn them into U+FFFD (09 §5.2; 04 §11); the HTTP-layer handling is open question 01 | `tools/pyoracle/selftest.py` (protocol case `\ud800`), `testdata/oracle/seeds/**` |
| H-C19 | Python oracle, `strftime` | prod (CPython 3.12.3, Ubuntu glibc) prints `%Y` unpadded below year 1000 (`March 07 999`) | the macOS reference venv pads (`March 07 0999`); the oracle reports `strftime_pads_year` in `_ctl.info`; Go follows glibc, and `strftime` fuzz with year < 1000 is compared only against a Linux oracle | CPython delegates `strftime` to the platform libc (C19, 18 §P0.13) | `tools/pyoracle/selftest.py` C19 line; phase-1 `pyfmt` fuzz gate |
| H-4 | Record/replay proxy, LLM latency | chat answers arrive whenever OpenRouter finishes | `hsreplay --llm-reply-delay 150ms` in exact-mode replays: a chat answer leaves no earlier than 150 ms after arrival (embeddings immediate); the delay never enters a request body | makes chunk extraction in the streaming retain complete in submission order (14 §4.1 #1, §7.7); whether it is load-bearing is measured by H7 (P0.20) | `internal/harness/replay` `TestReplyDelayChatOnly`; G0.9 / G0.10 (H6, H7) |
| H-8 | Prompt goldens, clock | reflect prompts read the wall clock (`datetime.now(tz)` in `_current_datetime`, minute precision) | `tools/prompts/render_goldens.py` replaces `reflect.prompts.datetime` with a frozen subclass: `now` from the case, default `2026-11-08T06:35:27.123456Z`; no libfaketime | goldens must not depend on the host or the run time (09 §5.2) | G0.5 `render_goldens.py --check` |
