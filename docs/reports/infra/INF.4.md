# INF.4 — Go-side result cache, affected-gate listing, TLC cache and nightly set

**Result:** done. A Go or hybrid `hsrun` run is now stored and restored like a Python run (INF.2), keyed in addition
on the sha256 of every binary it starts. `scripts/harness/affected.sh <base-ref>` lists the gates a diff can affect.
`tools/tla/run.sh` stores each configuration's TLC result under the sha256 of its inputs and restores it unless
`HS_NO_CACHE=1`, and a nightly set holds the long liveness configurations. The self-tests show that a hit equals a
fresh run, and the measured gates report the same verdicts with and without the caches.

## Built

### (a) Go and hybrid results in the runcache (`cmd/hsrun/runcache.go`)

- `hsrun run` and `repeat` with `--cache DIR` now also cache `--server go` and `--server hybrid`.
- **Extra key inputs** (`goKey`), on top of every INF.2 input:
  - `go/hindsight-api`: the sha256 of the `--go-bin` binary (the `-tags hsstress` build is a different binary);
  - `go/hsfront`: the sha256 of `--front-bin`, hybrid only;
  - `go/ncpu`: `runtime.NumCPU()`, because the Go server sizes defaults by the CPU count;
  - `hybrid_go_claim` in `flags`, hybrid only. Python keys are unchanged, so INF.2 entries stay valid.
  - The INF.2 inputs stay in the key: the `hsrun` binary (driver, dump, proxy, in-process hsfakellm), harness
    files, profile, scenario, recordings, Postgres, faketime, and also `.venv-ref` (a hybrid run starts Python; a
    go run does not, so that input only makes the key stricter).
- **Not cached:** a go or hybrid run without `--go-bin` (or hybrid without `--front-bin`). The default builds
  the worktree during the run, and the key must name the bytes that ran. The INF.2 exclusions still apply (real
  clock, no `--drop-pgdata`, paid record modes, private corpora). `--cache-key` on a run that cannot be cached
  now fails with the reason instead of running it.
- **Stored only when green:** no error, 0 misses (and an identical pair for `repeat`), as in INF.2. A Go run that is
  green in `hsrun` but differs from Python is stored. Its `compare` against Python then gives the same verdict
  again, because the restored run is byte-identical.
- **`--cache-verify N`** reruns N scenarios fresh and compares them with `scenario.Compare` plus `CompareSQL`.
  Hybrid runs leave out `CompareSQL`, because the per-step SQL depends on which worker wins a claim.
- **Gates** (`scripts/harness/runcache-lib.sh`):
  - `phase2-mock.sh` and `phase2-replay.sh`: the Go run gets the same `rc_flags` as its Python control, so it
    is cached by default, and `HS_CACHE_VERIFY=N` picks scenarios for both sides;
  - `phase5a.sh` G5.3: python and go runs are cached; hybrid runs go through `runcache_hybrid_flags`;
  - `hybrid.sh`: the hybrid run is cached **only with `HS_CACHE_HYBRID=1`** (`runcache_hybrid_flags`). See
    the assumptions below.
- **Self-test:** `scripts/harness/runcache-selftest.sh` has new cases `g1`–`g3` (go: MockLLM record, replay of
  recordings, replay of cassettes) and `h1` (hybrid replaying case 5's fixtures). They check:
  - fresh, then a hit that matches byte for byte, then `--cache-verify 1`;
  - that a copy of hindsight-api keys the same, a changed byte changes the key, and reverting it restores the key;
  - that a changed hsfront byte changes a hybrid key;
  - that a go run without `--go-bin` is refused.

  `HS_BIN_DIR=<dir>` runs it on `build.sh` binaries.
- **Unit tests:**
  - `TestUncacheable`: go without `--go-bin`, and hybrid without `--front-bin`, are not cached; both are cached
    with them.
  - `TestGoKey`: the key follows the binaries; hsfront is not an input of a go run; a Python run's key is
    unchanged; a missing binary keys differently.

### `scripts/harness/affected.sh [--committed] <base-ref>`

- Diffs `<base-ref>` against the working tree plus untracked source files. With `--committed` it diffs against
  HEAD.
- It puts every changed path in one class:

| Class | Paths | Affects |
|---|---|---|
| `binary` | in the `go list -deps` closure of a `./cmd/*` binary (hindsight-api also with `-tags hsstress`), or `go.mod`/`go.sum` | every script that names the binary |
| `test` | `_test.go`, `testdata/`, Go code no binary links | `go test` of the package, plus the scripts naming the path or package directory |
| `harness` | named by a script: the full path; the file name, from a script in the same directory; a parent directory, below `corpus/ recordings/ testdata/ harness/ tla/ tools/ prompts/` | those scripts. `harness/**` also reaches every hsrun gate, and `tla/**` reaches `tools/tla/run.sh` |
| `tool` | `scripts/**` or `tools/**` that no script names | nothing |
| `docs` | `*.md` or `docs/**` that no script names | nothing. `docs/deviations.md` and `docs/routes.tsv` are named by gates, so they are `harness` |
| `other` | anything else | every gate |

- Affected scripts propagate: a script that names an affected script is affected too. So `phase4.sh` comes in
  through `phase2-mock.sh`, and `heavy.sh` through `heavy.py`.
- The output lists the gates with their reasons, the `go test` packages, and what the change does to the result
  caches: an hsrun change misses every entry; a server or hsfront change misses the Go and hybrid entries.
- It is a guide for fix rounds and over-approximates by design. Full gate runs stay mandatory at wave end.
- Examples on this branch:
  - `3f910783..e880b233` (a report only): `docs`, gates: none.
  - `87aff32f..e880b233` (INF.2): 18 gates. Every hsrun gate, `phase4.sh` through phase2-mock, phase2-replay,
    hybrid and p3, and `systest.sh` through `run-systest.sh`. `go test ./cmd/hsrun ./internal/harness/runcache`.
- Run time is 3–25 s, almost all of it in `go list`.

### (b) TLC result cache and nightly set (`tools/tla/tlcrun.py`, `run.sh`)

- **Key** (`tlccache/1`, per cfg), from these inputs:
  - the cfg bytes;
  - the sha256 of the spec module and of every `tla/` module it EXTENDS or INSTANCEs, transitively (standard
    modules come from the jar);
  - the sha256 of the tla2tools jar;
  - `java -version` and `JAVA_TOOL_OPTIONS`, `_JAVA_OPTIONS`, `JDK_JAVA_OPTIONS`, `JAVA_HOME`;
  - the TLC command line itself (`tlc_cmd`: `-XX:+UseParallelGC`, `-workers`, `-lncheck`, `-checkpoint 0`,
    `-deadlock`), plus `os.cpu_count()` when workers is `auto`;
  - the effective timeout;
  - the sha256 of `tlcrun.py` (its verdict logic);
  - the platform (uname system, release, machine).
- **Entry:** `$HS_TLCCACHE_DIR` (default `~/.cache/hindsight-go-port/tlccache`), at `<key[:2]>/<key>/`.
  - It holds `result.json` and `tlc.log` (the files a fresh run writes), the counterexample traces, and
    `meta.json` with the key, its inputs and a sha256 of each file.
  - It is written to a temp directory and renamed into place.
  - Only results whose every verdict is `holds` or `violates` are stored. A timeout, an error or an
    unattributed temporal violation runs again every time.
  - On read, the meta, key, cfg name and every file sha256 are checked. A damaged entry is deleted and the cfg
    runs fresh.
- **Hit:** writes `out/tla/<cfg>.json`, `.log` and the traces byte for byte as stored. It prints the usual line
  plus `(cached <key12>, stored <time>)`, and `--check-expected` sees the same results. `phase4.sh` reads only
  the exit code and these files.
- **Bypass and checks:**
  - `--no-cache` or `HS_NO_CACHE=1` bypasses the cache;
  - `--cache-verify N` (default `$HS_CACHE_VERIFY`) runs N random hits fresh. It fails (exit 1, entry deleted)
    unless the verdicts and the distinct-state counts of every run that held are equal. Traces and state counts
    of violating runs depend on the worker count, so they are not compared;
  - `--cache-key` prints the keys and exits;
  - `--tla-dir` (hidden) is for the self-test.
- **Nightly set:** `tools/tla/nightly.txt` lists Q1L, Q1Lg, Q1xL and Q1xLg. They are the liveness cfgs over
  200 s, and together take 2937 s of about 3900 s at `TLC_WORKERS=4` in `out/phase4-prod-9`.
  - `--nightly` selects them.
  - `--skip-nightly` or `HS_TLC_SKIP_NIGHTLY=1` drops them from any selection. It prints
    `NIGHTLY SET SKIPPED: …` to stderr and `check-expected: nightly set not checked: …`.
  - The env variable lets a fix round skip them inside `phase4.sh` G4.4 without editing it. The wave-end gate
    runs without it. `phase4*.sh` is unchanged; `docs/process/validation.md` §4 records the rule.
- **Self-test:** `tools/tla/cache-selftest.sh [--cfg Q1n,Q8,Q9]` uses a private cache under
  `runs/tlc-selftest/`.

### Docs

`docs/process/validation.md` §4 has a new item, "Fix rounds": `affected.sh`, `HS_TLC_SKIP_NIGHTLY=1` and
`HS_CACHE_HYBRID=1` are for fix rounds only, and the wave-end gate runs in full without them.

## Verification

Code commit `8e694b3a`. Every heavy command ran under `heavy.sh` and through `evidence.sh`. The bundles are in
`out/evidence/INF.4/`. They are dirty only from this task's files before the commit and from the P4.34 lane's
report edits.

```
$ HS_BIN_DIR=out/bin/544d6607… evidence.sh INF.4 -- heavy.sh -- scripts/harness/runcache-selftest.sh --only 5,g1,g2,g3,h1 --keep
ok   5 R05-multichunk-de-sync: hit restores 215 files byte for byte (fresh 17 s, hit 1 s)
ok   5 R05-multichunk-de-sync: --cache-verify 1 equal
ok   key of a copy of the inputs equals the repository's (98737cc1…)
ok   a changed scenario byte / recording byte / profile variable / refpatch lock changes the key; reverted, back
ok   g1 R01-short-en-sync: hit restores 71 files byte for byte (fresh 6 s, hit 2 s)      go, MockLLM record
ok   g1 R01-short-en-sync: --cache-verify 1 equal
ok   g2 R02-short-ru: hit restores 64 files byte for byte (fresh 6 s, hit 1 s)           go, replay of recordings
ok   g2 R02-short-ru: --cache-verify 1 equal
ok   g3 R01-low-observations: hit restores 63 files byte for byte (fresh 11 s, hit 1 s)  go, replay of cassettes
ok   g3 R01-low-observations: --cache-verify 1 equal
ok   h1 R05-multichunk-de-sync: hit restores 67 files byte for byte (fresh 10 s, hit 1 s) hybrid, replay of case 5
ok   h1 R05-multichunk-de-sync: --cache-verify 1 equal
ok   go key: a copy of hindsight-api keys like the original (c19d6881…)
ok   go key: a changed hindsight-api byte changes the key; reverted, the key is back
ok   hybrid key: a changed hsfront byte changes the key
ok   a go run without --go-bin is not cached
runcache-selftest: all checks passed
evidence: …-20261211T124610Z-8e2f434d.json   (exit 0, 123 s)

$ evidence.sh INF.4 -- heavy.sh -- tools/tla/cache-selftest.sh            (Q1n, Q8, Q9; TLC_WORKERS=2)
fresh (--no-cache) 33 s exit 0; cold (store) 31 s exit 0; warm (hit) 1 s exit 0
ok   cold run stored 3 entries
ok   check-expected exit code equal (fresh, cold, warm: 0)
ok   warm run served 3 cfgs from the cache
ok   Q1n: hit restores json and log byte for byte
ok   Q1n: cached verdicts equal the fresh run's: {"AllowedTransitions":"holds","BankSerial":"holds","KeySerial":"violates",…,"RetryBound":"violates"}
ok   Q8: … {"NoStrandedParent":"violates"}      Q9: … {"CronNoConcurrent":"holds","CronOnePerFire":"violates"}
ok   traces restored byte for byte (4 files)
ok   per-cfg verdict lines equal (timings and cache notes aside)
ok   check-expected lines equal
ok   --cache-verify 3: every fresh run equals its cached one
ok   HS_NO_CACHE=1 and --no-cache run TLC and store nothing
ok   key of a copy of tla/ equals the repository's; a changed cfg byte, spec byte, EXTENDS-included module byte,
     worker count, workers auto, timeout, JAVA_TOOL_OPTIONS, tlcrun.py each change the key; reverted, it is back
ok   a damaged entry is deleted, run fresh and stored again
ok   a forged entry is served without --cache-verify, fails it (exit 1) and is deleted
ok   --nightly selects Q1L Q1Lg Q1xL Q1xLg
ok   --skip-nightly and HS_TLC_SKIP_NIGHTLY=1 drop exactly the nightly set
tlc cache-selftest: all checks passed
evidence: …-20261211T124823Z-ab3102c5.json   (exit 0, 136 s)
```

- **Unit tests and lint:**
  - `go test -p 3 -count=1 ./cmd/hsrun ./internal/harness/runcache`: ok;
  - `bin/golangci-lint run ./cmd/hsrun/...`: 0 issues;
  - `shellcheck -x` is clean on the changed gates and the new scripts;
  - `guard-private.sh` passed on the staged commit.
- **Determinism of Go runs:** two fresh `hsrun run --server go` runs of R01 under exact-retain-mock gave
  `compare` `identical: true`.

## Measured effect

Each gate used a private cache (`HS_RUNCACHE_DIR=runs/inf4/cache`) and the binaries of `out/bin/544d6607…`. The
P4.34 `phase4.sh --prod --jobs 2` run went on at the same time (load 6–10), so part of every time below is
waiting for a `heavy.sh` token.

| Gate | `HS_NO_CACHE=1` | cold | warm | heavy.sh wait (warm) | Verdicts |
|---|---|---|---|---|---|
| `phase2-mock.sh --only R01..R10` | 388 s | 364 s | 202 s | 159 s | 10/10 in all three; every `status` and `detail` equal |
| `hybrid.sh --only R01..R05` with `HS_CACHE_HYBRID=1` | 213 s | 210 s | 97 s | — | 5/5 in all three; every `status` and `detail` equal |

- **Warm phase2-mock** served all 20 runs from the cache: 10 Python controls and 10 Go runs, `cache: hit` in
  every `py.log` and `go.log`. Of its 202 s, 159 s were waits for a token held by the P4.34 lanes, so about
  43 s of actual work remain: build lookup, doctor, 20 restores, 20 compares and the jq checks. Without the Go
  cache, the 10 Go runs add about 6–11 s each plus their own token waits.
- **TLC:** three cfgs took 33 s fresh and 1 s warm. G4.4 at `TLC_WORKERS=4` takes about 3900 s for the 24
  QueueTLA cfgs (`out/phase4-prod-9/tla`). When `tla/` and `tools/tla/` are unchanged, a fix round's G4.4
  becomes a restore of about 1 s (key computation: 0.24 s for all 24 cfgs). When the spec changes, every cfg
  reruns. `HS_TLC_SKIP_NIGHTLY=1` then cuts a fresh run to about 960 s, because the nightly set is 2937 s of the
  3900 s.
- **The hybrid race, seen during the measurement.** One more `hybrid.sh --only R01..R05` run used the default
  (Python cached, hybrid fresh). Its five scenario verdicts were green as before. But the async retains went to
  the Python worker (`retains go 0/python 2`, against `go 2/python 0` in the other runs). The gate's summary rule
  "at least one retain on the Go worker" then failed on this 5-scenario subset (exit 1;
  bundle `…T131528Z-4ef43e60.json`). This race is not introduced here; INF.2 saw it too. It is the reason hybrid
  results are not cached by default: a cached hybrid run would keep returning `go 2/python 0`, and the gate
  would stop sampling the outcome that fails. The full gate sums the retains over 54 scenarios, so a subset
  `--only` run is far more exposed to this than the full gate.
- **Bundles** (exit 0 unless noted), under `out/evidence/INF.4/`:
  - mock: `…T125054Z-2c26245c` (no cache), `…T125722Z-232ba826` (cold), `…T130326Z-c562e1cf` (warm);
  - hybrid: `…T130648Z-ba45f4d9` (no cache), `…T131020Z-20284d4f` (cold), `…T131351Z-17ed70fb` (warm),
    `…T131528Z-4ef43e60` (default, exit 1 on the race above).

## Assumptions and open issues

- **Hybrid caching is opt-in, which departs from the task text.** Which worker claims an async task in a hybrid
  run is a start-timing race: INF.2 saw three of ten scenarios flip between `go 1/python 0` and `go 0/python 1`.
  A cached hybrid run freezes one sample, so a re-run would no longer sample the race, which a fresh gate run
  does. Rule 2 (same verdicts with and without the cache) cannot hold by construction for a racy run. So
  `hybrid.sh` and `phase5a.sh` cache hybrid runs only with `HS_CACHE_HYBRID=1`, a fix-round option. `hsrun`
  supports it fully (key, store, verify), and the self-test covers it. Go-only runs are deterministic under
  `compare`: two fresh R01 runs are identical, and every gate already requires Go to equal the deterministic
  Python control. They are cached by default.
- **Hybrid cache-verify leaves out SQL.** The per-step SQL multiset of a hybrid run depends on the claim winner,
  so `--cache-verify` compares the dump, the responses and the proxy requests only.
- **A changed hsrun binary misses every entry (Go and Python).** This is the INF.2 open issue. hsrun links about
  90 port packages, so most server fixes also change hsrun, and then Python entries miss too. In practice:
  - a server fix misses everything;
  - a change to scripts, docs, accepted TSVs or tla misses nothing;
  - a verifier's re-run of the implementer's commit hits everything.

  The task expects Go-input changes to rerun only Go scenarios. That needs the source-closure key INF.2
  proposed for the Python side. Not done here.
- **Phase-4 interplay.** `phase4.sh` (unchanged) gets:
  - Go caching through `phase2-mock.sh` and `phase2-replay.sh` (R-phase2-mock, R-phase2-replay);
  - the TLC cache in G4.4;
  - TLC cache-verify, when `HS_CACHE_VERIFY` is set;
  - none of it with `HS_NO_CACHE=1`.

  R-hybrid and R-hybrid-ported keep fresh hybrid runs. The P4.34 lane should say which mode its final run used.
- **The TLC verdict is keyed on the worker count, although TLC's verdicts do not depend on it.** Keying on it is
  stricter than needed. `phase4.sh` always passes `TLC_WORKERS=4`, so its runs share entries; a manual run with
  `auto` gets its own.
- **Not covered:**
  - `recall-compare` against Go (p3 gate G3-A..C, E-runs) stays uncached. Its Go-self and Python-vs-Go modes
    would need the same binary key in `recallCacheKey`;
  - `df1-autocons.sh` does not source `runcache-lib.sh`.
- **No eviction** for either cache. Both can be deleted at any time.
