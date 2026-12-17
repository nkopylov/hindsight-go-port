# Standalone repros for Hindsight server bugs

Each script runs an installed `hindsight_api` in-process against a throwaway Postgres cluster and prints one JSON
object: `status` (`confirmed` or `not-reproducible`), what it observed, and the steps. No LLM key and no network:
the LLM provider is `mock`, and embeddings are either not called or replaced by a constant vector. Task bodies are
replaced by coroutines held on barriers where a script needs to stop a task at a chosen point; the claim SQL,
completion writes, poller writes and the cancel/retry/status APIs are the installed code.

```sh
uv venv --python 3.12 /tmp/hs
uv pip install --python /tmp/hs/bin/python hindsight-api-slim==1.3.2   # or: ./hindsight-api-slim from a checkout
/tmp/hs/bin/python -I f2_cancel_frees_slot.py
/tmp/hs/bin/python -I run_all.py /tmp/hs-out        # all of them; one JSON file per script in /tmp/hs-out
```

Postgres: a bin directory with `initdb`, `postgres`, `pg_isready`, `createdb` and pgvector installed. The rig takes
`PG_BIN`, or the newest pg0 install under `~/.pg0/installation/*/bin`. It listens on a free localhost port and
removes its data directory when it stops.

| Script | Bug |
|--------|-----|
| `f2_cancel_frees_slot.py`, `k4_two_jobs.py` | cancel frees the document/bank slot while the run continues |
| `n1_cancel_retry_running.py` | retry of a cancelled operation that still runs |
| `b1_mission_braces.py`, `m1_wall_ceiling_stage.py` | mission braces; wall ceiling recorded as backoff |
| `g1_bank_deleted_during_retain.py` | retain writes under a bank deleted mid-call |
| `n4_skipped_update_stamp.py` | fact stamped although its update was skipped |
| `c1_checkpoint_gap.py` | crash before the retain checkpoint loses semantic links |
| `d1_fk_first_schema_only.py` | `invalidated_mu_document_fkey` only in the first schema |
| `r1_refresh_submits.py` | two pending refreshes of one mental model |
| `p1_parent_keeps_error.py` | completed batch parent keeps its error |
| `e1_embedded_recovery_cap.py` | embedded worker ignores `WORKER_MAX_RETRIES` in recovery |
| `f11_stranded_parent.py` | batch parent stranded with a cancelled child |
| `n2_bank_only.py` (uses `n2_claim_race.py`) | two consolidations of one bank claimed at once |

`rig.py` is the shared queue rig and `consol.py` the consolidation rig.
