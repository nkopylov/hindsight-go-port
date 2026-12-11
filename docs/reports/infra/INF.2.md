# INF.2 — Python reference result cache

**Result:** done. A Python 1.3.0 run on the harness clock is a pure function of its inputs. `hsrun` now stores a
green Python result under the sha256 of every input, and restores it byte for byte instead of running Python
again. The gates outside `phase4*.sh` use the cache by default. A hit gives the same verdict as a fresh run.

## Built

- **`internal/harness/runcache`**, the store.
  - **Key.** A `Key` collects named inputs: a value, a file's bytes, a tree, or a tree's metadata. A file or tree
    that is missing is an input of its own (`absent`).
    - `Tree` hashes every regular file below a directory: the relative path, the executable bit and the bytes, in
      sorted order. It skips `__pycache__` and `*.pyc`. A symlink to a file counts as that file. A symlink to a
      directory is an error, so the run is not cached.
    - `Stat` hashes metadata only (path, mode, size, mtime). It is used for the large installed Postgres trees,
      whose content is keyed by their version and binaries.
    - The key is the sha256 of the schema (`runcache/1`) and the inputs sorted by name.
  - **Entry.** `<dir>/<key[:2]>/<key>.tar.gz` holds `meta.json` first (key, time, origin, argv, inputs, file count),
    then the files under `out/`.
    - `Put` writes a temp file and renames it into place, so a concurrent reader sees the old entry or the new
      one, never a partial one. With two writers of the same key, the last rename wins, and both entries are
      equal.
    - `Get` checks the gzip CRC, the member names (no `..`, no absolute paths), that the meta names this key, and
      the file count. An entry that fails any check is deleted and counts as a miss.
- **`hsrun run` and `hsrun repeat`**, for `--server python`.
  - `--cache DIR` is off when empty, which is the default. The gates pass `~/.cache/hindsight-go-port/runcache`.
  - `--no-cache` and `HS_NO_CACHE=1` bypass the cache.
  - `--cache-verify N`: on a hit, N randomly chosen scenarios of the invocation run fresh into
    `<out>.cache-verify`. Each must equal its cached first run under `scenario.Compare` plus `CompareSQL` (the
    gates' `hsrun compare`), with no error and 0 misses. In a record mode the recorded fixtures must also be
    equal: every file byte for byte, and `session.jsonl` as a multiset of lines without `seq` and the request
    times. A mismatch deletes the entry, keeps the fresh runs and fails the command.
  - `--cache-key` prints the key and its inputs as JSON and exits.
- **`hsrun recall-compare --self`** (`--run-cache DIR`; `--cache` already names the snapshot directory there),
  with the same `--no-cache`, `--cache-verify N` and `--cache-key`. The entry is the output directory without
  `postgres-sql.json` (527 MB of raw statement log that nothing reads after the run). `--cache-verify` re-runs the
  same command with `--no-cache` and needs an equal `report.json`, with its `extra` section (timings, proxy
  stats, PG settings) left out.
- **Gates** (`scripts/harness/runcache-lib.sh`, sourced): `runcache_flags <scenario>` sets the cache flags of one
  Python run. `HS_RUNCACHE_DIR` overrides the directory. `HS_CACHE_VERIFY=N` picks N random scenarios of the gate,
  and those get `--cache-verify 1`.
  - `scripts/gate/phase2-mock.sh` and `phase2-replay.sh`: the Python control `repeat --runs 2`;
  - `scripts/gate/hybrid.sh`: the Python control (its fixtures feed the hybrid replay);
  - `scripts/gates/phase5a.sh` G5.3: the Python replay of each scenario (G5.3p is private and never cached);
  - `scripts/p3/gate.sh` G3-D: the six `recall-compare --self` runs.
- **`scripts/harness/runcache-selftest.sh`**, the self-test. Its output is under `runs/runcache-selftest/`, and
  `HSRUN=<binary>` tests a copy of that binary.

### Key inputs

| Input | Covers |
|---|---|
| `command`, `flags` | run or `repeat --runs N`; profile name, server, resolved mode, corpus, resolved upstream, reply order and delay, quiesce timeout, locale, hash seed and perturbation flags and env, `--drop-pgdata`, `--invariants-each-step`, whether fixtures are recorded into `--out` |
| `profile` | every resolved `KEY=value` of the profile, includes applied, in order |
| `scenario/NN/<file>` | the bytes of each scenario file. Scenarios include no other files. The templates they use are `corpus/sdk-bodies`. |
| `recordings/NN/<corpus>/<scenario>`, `…/_startup` | replay mode: the fixture trees the proxy reads |
| `queries/NN`, `seed` | `--queries` files and the `--seed` archive |
| `harness/{dump,sql,pg,devstub,refpatch,faketime}`, `corpus/sdk-bodies` | the harness files `hsrun` reads at run time, including `refpatch/applied.lock` and `perturb/` |
| `venv/*` | `pyvenv.cfg`, the interpreter binary, the name-and-version of every installed distribution (the `pip freeze` set), every file of `hindsight_api` (the refpatched package), the top-level files of `site-packages` |
| `flashrank` | the reranker model the server loads |
| `faketime`, `faketime-shim` | the preload libraries |
| `pg/*` | `postgres --version`, the server binary, pgvector (library and control file), the metadata of `bin/`, `pkglibdir` and `sharedir`, and `HS_PGTEMPLATE` (INF.6 template clusters) |
| `hsrun` | the sha256 of the running binary (dump, invariants, proxy, hsfakellm and the scenario runner are all in it) |
| `platform` | GOOS/GOARCH, `uname -sr`, and `HOME` (the only ambient variable besides `PATH` the server sees) |

`recall-compare --self` adds the snapshot lock entry (with the archive sha256, which is checked before the key),
t0, the filters, `--limit`, `--set`, the query, accepted and volatile files, the fixture session, and
`tools/pyoracle`.

### What is cached, and what is not

- **Cached:** a result is stored only when it is green. For `repeat`, that means no error, 0 misses, and every
  pair identical, so a Python control that was not identical is never stored. For `run`, it means no error and
  0 misses. On a hit, `report.json` is rebuilt from the restored runs by the same code a fresh run uses (it names
  the output directory, so it is not stored).
- **Not cached, with the reason printed:**
  - Go and hybrid runs;
  - real-clock profiles;
  - runs without `--drop-pgdata`;
  - record modes against anything but devstub or the in-process hsfakellm, or recording outside `--out`;
  - a spend cap in a record mode;
  - private corpora or scenarios;
  - `hsrun pair`. It is not keyed: it serves a live pair to an external command, so the result is the command's.
- **Defaults:** `hsrun` without `--cache` behaves exactly as before. `scripts/gates/phase4-replay.sh` calls `hsrun`
  directly and is unchanged. `phase4.sh` calls phase2-mock, phase2-replay, hybrid and p3/gate. Through them, its
  `R-*` targets now use the cache. `HS_NO_CACHE=1` turns it off for a whole `phase4.sh` run.

## Verification

Code commit `4173af01`. The final self-test ran on that code, built fresh by the script:

```
$ scripts/harness/evidence.sh INF.2 -- scripts/harness/heavy.sh -- scripts/harness/runcache-selftest.sh
ok   1 R01-short-en-sync: hit restores 133 files byte for byte (fresh 15 s, hit 1 s)       repeat, MockLLM record
ok   2 R09-json-dialogue-short-sync: hit restores 134 files byte for byte (fresh 11 s, hit 1 s)
ok   3 R02-short-ru: hit restores 127 files byte for byte (fresh 12 s, hit 1 s)            repeat, replay of recordings
ok   4 R03-short-de-sync: hit restores 125 files byte for byte (fresh 13 s, hit 1 s)
ok   5 R05-multichunk-de-sync: hit restores 215 files byte for byte (fresh 19 s, hit 3 s)  repeat, hsfakellm record
ok   6 D01-hermes-hybrid-session: hit restores 186 files byte for byte (fresh 56 s, hit 5 s)   (corpus dogfood)
ok   7 S12-en: hit restores 67 files byte for byte (fresh 14 s, hit 1 s)                  run, replay (synthetic)
ok   8 S20-reflect: hit restores 63 files byte for byte (fresh 11 s, hit 1 s)
ok   9 R01-low-observations: hit restores 63 files byte for byte (fresh 11 s, hit 1 s)    run, replay of cassettes (p5)
ok   10 N02-reflect-mm-directives: hit restores 66 files byte for byte (fresh 14 s, hit 1 s)
     (each case also: ok   N <scenario>: --cache-verify 1 equal)
ok   key of a copy of the inputs equals the repository's (2e22260e…)
ok   a changed scenario byte changes the key; reverted, the key is back
ok   a changed recording byte changes the key; reverted, the key is back
ok   a changed profile variable changes the key; reverted, the key is back
ok   a changed refpatch lock changes the key; reverted, the key is back
ok   --no-cache runs fresh and stores nothing
ok   HS_NO_CACHE=1 runs fresh and stores nothing
ok   a failed run (replay without fixtures: misses) is not stored
ok   an altered entry is served without --cache-verify, fails it and is deleted
ok   11 recall-compare --self: hit restores 13 files byte for byte
ok   11 recall-compare --self: --cache-verify 1 equal
runcache-selftest: all checks passed
evidence: out/evidence/INF.2/3f910783…-dirty-537204ea0ff7-20261211T114058Z-73b13436.json   (exit 0, 453 s)
```

What the checks mean:

- **"Byte for byte"** is `diff -r` of the hit's output directory against the fresh run that stored it, with
  `report.json` left out. `report.json` itself must be equal once the output path is replaced.
- **The copy of the inputs** is a scratch root holding copies of `harness/`, the scenario, its recordings, the
  model and the faketime libraries. Its key must equal the repository's key, which shows the key does not depend
  on paths. Each change is then made in the copy, never in the shared worktree.
- **The altered entry** changes a value in the last `memory_units` row of both runs, so the cached pair stays
  self-consistent. Deleting a row is caught earlier: the dump manifest's row count no longer matches.
- **A failed run** is a replay with no fixtures, which ends in misses.

Unit tests:

- `go test ./internal/harness/runcache` covers:
  - key sensitivity (bytes, renames, the executable bit, new empty files, absent against empty, pycache
    ignored, symlinked directories refused);
  - the order of inputs not mattering, and duplicate input names refused;
  - restores byte for byte with modes, and skip rules;
  - a corrupt, truncated or foreign entry being a miss and deleted;
  - bad keys, and `Stat`.
- `go test ./cmd/hsrun` (the whole package, `ok`) covers:
  - only green results stored (a differing control, misses and errors are not stored), and no `report.json` in
    the entry;
  - the fixture comparison;
  - every uncacheable case: go and hybrid, real clock, no `--drop-pgdata`, private store, private corpus or path,
    paid record, recording outside `--out`, spend cap.

Lint: `golangci-lint run ./cmd/hsrun/... ./internal/harness/runcache/...` gave 0 issues, and
`shellcheck -x` is clean on the five gates and the two new scripts. `guard-private.sh` passed before the commit.

## Measured effect

Both gates ran under `heavy.sh`, through `evidence.sh`, on a shared host. The P4.34 `phase4.sh` run and other
agents' jobs ran at the same time (load average 8 to 23). Each gate used a private cache directory
(`HS_RUNCACHE_DIR`), and the warm runs used the cold run's binaries (`HS_BIN_DIR=runs/inf2/mockbin`, the
`build.sh` output of the cold run).

| Gate | Cold | Warm | Python step cold → warm | Verdicts |
|---|---|---|---|---|
| `phase2-mock.sh` (full: 53 scenarios, 2 pending) | 1971 s | 839 s (−57 %) | 1368 s → 99 s (51 controls; 26 s → 2 s each) | 51/53 green, 2 pending in both; every `result.json` status and detail equal |
| `hybrid.sh --only R01..R10` | 389 s | 174 s (−55 %) | 225 s → 17 s | 10/10 green in both, same accepted ids |

- **Bundles** (all exit 0), under `out/evidence/INF.2/`:
  - `eaa6c67e…-20261211T104330Z-1e462bbe.json`: mock, cold;
  - `3f910783…-20261211T111639Z-92f2ea7b.json`: mock, warm;
  - `…T113103Z-c614521e.json`: hybrid, cold;
  - `…T113733Z-3d62f7b4.json`: hybrid, warm.

  They are dirty: the cold mock run came before the code commit, and the others carry other agents' uncommitted
  docs.
- **Python step time** is the time from the scenario directory's creation to the last write of its `py.log`.
- **What remains of a warm gate run** is the Go (or hybrid) run, the two compares and the jq checks.
- **Hybrid detail strings:** three scenarios differ between the cold and the warm run, in which worker
  claimed the async retain (`retains go 1/python 0` against `go 0/python 1`). The hybrid run is never cached.
  This is the claim race INF.3 recorded: start timing decides it. The verdicts are equal.
- **Entries:** 79–576 KB each, median 147 KB. The 51 phase2-mock controls take 8.6 MB. A `recall-compare --self`
  entry of 4300 requests leaves out the 527 MB `postgres-sql.json` and keeps about 15 MB of logs before
  compression.
- **Hit cost:** the key reads about 100 MB (the hsrun binary, `hindsight_api`, the reranker model, the
  Postgres server binary). In the final self-test a hit took 1–5 s from start to `report.json`. With 18 cores
  at load 20 or more, the same hits took 10–28 s, almost all of it waiting for a CPU (1.2 s user time).
- **p3 gate (not measured here):** the six G3-D `--self` runs take 183–222 s each (`out/p3/gate-public`, this
  morning). On a warm cache, a p3 gate run therefore saves about 20 minutes.
- **Across fix rounds:** an entry stays valid while the `hsrun` binary is byte-identical. INF.6's `build.sh`
  builds with `-buildvcs=false`, so commits that change only docs or scripts, and a verifier's re-run on the
  implementer's commit, hit. A change to any Go package that `hsrun` links misses everywhere (see below).

## Assumptions and open issues

- **Scope of "pair".** The task lists `hsrun pair`, but its result is the external command's run against two
  live servers, not a function of the Python inputs, so it is not cached. `hsrun compare` needs no cache. It
  reads the restored directories, which are byte-identical to the stored ones.
- **hsrun's default is off** (`--cache ""`), not the cache directory. Rule 3 says that `phase4-replay.sh`, which
  calls `hsrun repeat --server python` directly, must not change. The gates pass the directory explicitly.
  `phase4.sh` calls phase2-mock, phase2-replay, hybrid and p3/gate, and so uses the cache in its `R-*` targets
  (P4.34 run 9 stored its first entries during this wave). `HS_NO_CACHE=1` restores the old behaviour for a
  whole run. The coordinator may want P4.34 to state which one it used.
- **Key granularity: the whole hsrun binary.** `hsrun` links about 90 packages of the port (`cmd/hsrun` imports
  the retain drivers and the recall comparison), so a fix in, say, `internal/retain/extract` misses every entry.
  The code a Python run executes is much smaller: `internal/harness/{scenario,replay,dump,invariants,proc,pgctl,
  fakellm,jcs}`, `internal/{clock,pyfmt,pyjson,pyre,tokenizer}` and `cmd/hsrun`. Keying on that source closure
  would keep hits across Go fix rounds. It needs two things:
  - a build-time id embedded in the binary, because the shared worktree changes under a running build;
  - a check that no new run-path import escapes the closure.

  That is left as a follow-up because it trades exactness for hit rate.
- **What `--cache-verify` compares.** Two fresh Python runs are not byte-identical: `run.json` timings,
  `session.jsonl` request times, and `labels.json` differ. A hit is therefore checked against a fresh run with
  the gates' own comparator, plus the fixture rule above. Byte-for-byte equality is what a restore guarantees:
  the self-test diffs every restored file against the run that stored it.
- **What the key reads by content and by metadata.**
  - By version or metadata only: the other installed Python distributions (their name-and-version, as asked),
    and Postgres `lib/` and `share/` (path, size, mtime).
  - By content: `hindsight_api`, the interpreter, the Postgres server binary, pgvector, libfaketime, the shim,
    the reranker model and `hsrun`.

  A hand edit inside another installed package would not be seen. `.venv-ref` is built by `setup-ref.sh`, and its
  only patches are the refpatches, which are keyed by `applied.lock` and the `hindsight_api` bytes.
- **No eviction.** Entries are small, and nothing prunes `~/.cache/hindsight-go-port/runcache`. Deleting it at
  any time is safe. INF.6's `prune-caches.sh` could take it over.
- **Concurrency.** Two agents missing on the same key both run Python and both store. The last rename wins, and
  the two entries are equal by the key's premise. Readers never see a partial entry.
- **Measurement noise.** The cold and warm runs did not see the same host load. The Python-step totals are the
  more direct measure of what the cache removes.
- **Binaries of the measurement.** The measured runs used the cold run's `build.sh` binaries. They came from the
  INF.2 sources before three late changes (a field rename, `HS_PGTEMPLATE` in the key, and deleting an unreadable
  entry on a hit). The final self-test ran on the committed code.
