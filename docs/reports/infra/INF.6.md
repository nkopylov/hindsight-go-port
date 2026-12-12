# INF.6 — Shared per-source builds and template Postgres clusters

**Result:** done, with one finding that changes the plan for (b). Gates outside `phase4*.sh` now share one build per
source state. The Postgres template is correct (the cloned cluster is identical to an `initdb` one) but saves
little on the dev Mac, because Microsoft Defender scans every cloned file when it is first opened. It stays opt-in
(`HS_PGTEMPLATE=1`). The prune script is dry-run by default.

## Built

### (a) `scripts/harness/build.sh`

- Builds every `./cmd/*` plus `./tools/httpdiff` with `go build -buildvcs=false` into `out/bin/<key>/` and prints
  the absolute directory. 13 binaries, ≈ 210 MB per key.
- **Key** (24 hex of sha256). It covers:
  - the sha256 of every file the build reads in the main module, tracked or not, committed or not. The set comes
    from `go list -e -deps [-tags T]` over the built packages: for every main-module package its Go, cgo, C/C++,
    assembly, syso, **embedded** and ignored files. Today that spans `cmd/`, `internal/`, `prompts/` and `tools/`
    (132 packages). `go.mod` and `go.sum` are hashed as well; other modules are pinned by `go.sum`;
  - `go version` and the whole `go env` output (GOFIPS140, every `CGO_*FLAGS`, GOARM64/GOAMD64, GOROOT,
    GOMODCACHE, …). Two lines are adjusted: GOMOD is dropped, because the repository path is already in the key
    and builds always run in it, and the random `go-build<N>` temp path in GOGCCFLAGS is normalised;
  - `$(go env CC) --version` (cgo is in the build: `runtime/cgo` and `prometheus/client_golang`), the C toolchain
    env vars that `go env` does not show (`MACOSX_DEPLOYMENT_TARGET`, `SDKROOT`, `DEVELOPER_DIR`, `CPATH`,
    `C_INCLUDE_PATH`, `CPLUS_INCLUDE_PATH`, `LIBRARY_PATH`, `PKG_CONFIG_PATH`, `PKG_CONFIG_LIBDIR`,
    `PKG_CONFIG_SYSROOT_DIR`), and on macOS the `xcrun` SDK path and the sha256 of its `SDKSettings.json`;
  - `--tags`, the package list and the repository path.

  A `go.work` workspace is refused (`GOWORK` must be empty or `off`), because files of other workspace modules
  would not be in the file set. Computing the key takes ≈ 0.5 s idle; a cache hit costs 1.0–1.4 s wall at load
  10–12 and up to ≈ 4 s under heavier load (`go list` dominates).
- **Atomic and shared.** The build goes into `out/bin/.tmp-<key>-*`. The script then recomputes the key and
  discards the result if the sources changed during the build; it then recomputes the key and tries again, up to
  3 attempts, before failing. Last, it renames the directory into place. Callers with the same key queue on
  `out/bin/.lock-<key>`: `flock` on Linux, `lockf` on macOS. A miss takes an INF.3 `heavy.sh` token before the
  lock (a caller that already holds one, `HS_HEAVY_HELD`, goes straight to the lock), so tokens are always taken
  before build locks and the two cannot deadlock. A hit takes neither and touches the directory, so prune sees
  when it was last used.
- **Stat signature.** Each build records name, size, mtime, ctime and inode of every binary in `.stat`. A
  directory is reused only while they match; a binary changed in place after the build makes `build.sh` fail
  ("changed after the build") instead of handing it out. `--verify` also checks `.sha256`. Running the binaries
  (macOS adds `com.apple.provenance` at creation) leaves the signature unchanged (checked).
- **Bypass and overrides.**
  - `HS_NO_CACHE=1` or `--no-cache` builds into a fresh `out/bin/nocache.*`.
  - `HS_BIN_DIR=<dir>` passes explicit binaries: the script prints the directory and builds nothing. With
    `hybrid.sh --go-claim executable`, that directory must also hold the `-tags hsstress` `hindsight-api`.
- **`--verify`** rebuilds into a temp directory and fails unless every binary is byte-identical to the cached one.
  Builds are reproducible with `-buildvcs=false`.
- **`--selftest`** works on a copy of the top-level directories `go list` names. It checks that each of these
  changes the key: an edit under `internal/`, an untracked file under `cmd/`, an embedded prompt under `prompts/`,
  an embedded file under `internal/` (`expected.fingerprint`), `go.sum`, `tools/httpdiff`, a deleted file, a
  renamed file, `--tags`, and each of `GOFIPS140=v1.0.0`, `CGO_CPPFLAGS`, `CGO_CXXFLAGS`, `CGO_FFLAGS`,
  `GOARM64=v8.0,lse`, `MACOSX_DEPLOYMENT_TARGET` and `PKG_CONFIG_PATH`. It checks that a `go.work` is refused, that
  a build whose sources change under it returns the retry code (75), and that a copy of the cache directory is
  a hit until one byte is appended to `hsrun`, after which it reports `changed`. It then runs `--verify`.
- **Gates switched.** `scripts/gate/{phase2-mock,phase2-replay,df1-autocons,hybrid,hybrid-live}.sh`,
  `scripts/gates/phase5a.sh` and `scripts/p3/gate.sh`. `hybrid.sh` takes `hsrun` and `hsfront` from the untagged
  key and `hindsight-api` from the `--tags hsstress` key when `--go-claim executable`. `phase2-mock.sh` gained
  `--out DIR`, default `out/mock`, so a check run cannot collide with a running gate.
  - All edits replaced the files atomically (new inode), because the running P4.34 `phase4.sh` calls three of
    them.
  - Nothing under `scripts/gates/phase4*.sh` changed.
  - Not switched: scripts that build only tools (`sdk-p1.sh`, `sdk-recall.sh`), private or one-off scripts
    (`familyclaw-copy.sh`, `make-p1-seed.sh`, `scripts/p5/*`, the phase-0 scripts), and `phase0-gate.sh`, which
    builds in a clean clone on purpose.

### (b) `internal/harness/pgctl` template clusters

- `Initdb` is unchanged by default. Its behaviour depends on two env vars:

  | Env | What `Initdb` does |
  | --- | --- |
  | unset (default) | runs `initdb` as before |
  | `HS_PGTEMPLATE=1` | clones a cached `initdb` output |
  | `HS_PGTEMPLATE=verify` | clones a cached `initdb` output, and also runs a fresh `initdb` and compares the two first |
  | `HS_NO_CACHE=1` | forces `initdb` |

  The harness conf include is appended after cloning, as before. `postgres -c` settings are passed at start, as
  before, so they are not template inputs.
- **Template:** `~/.cache/hindsight-go-port/pgtemplate/<key>` (`HS_PGTEMPLATE_DIR` overrides).
  - The key is a sha256 over:
    - the `initdb` and `postgres` binaries;
    - the whole share tree (`postgres.bki`, `extension/`, `timezone/`, `tsearch_data/`, …) and the whole lib
      tree (`pg_config --libdir`/`--pkglibdir`; on the pg0 build that holds the bundled ICU 79 dylibs and the
      modules such as `plpgsql`);
    - every shared library `initdb` and `postgres` load, transitively (`otool -L` with `@loader_path`/`@rpath`
      resolved on darwin, `ldd` on Linux). On Linux that is the system libc and libicu; on darwin system
      libraries live in the dyld shared cache, so their names are hashed and the OS build is covered by `sw_vers`;
    - the output of `locale -a` (the libc collations `initdb` imports), `uname -srvm`, `sw_vers` on darwin;
    - the `initdb` args and env (user, locale, encoding, auth, `--no-sync`, TZ, LC_ALL) and GOOS/GOARCH.
  - Hashing ≈ 63 MB in ≈ 1,000 files costs 0.6–2 s on this Mac, more than the clone saves. The content key is
    therefore memoised in `<template root>/keys/<inputs>.json` together with the lstat signature (mode, device,
    inode, size, mtime, ctime) of every hashed file and the linked-library list. A memo is used only while every
    signature and the `uname`/`sw_vers`/`locale -a` output are unchanged; ctime cannot be set from user space,
    so any write or replacement invalidates it. The signature is taken before and after hashing and the memo is
    written only if they agree. A memo hit costs ≈ 45–70 ms. On other OSes there is no memo.
  - The template is created once. The script runs `initdb` into a temp directory, then `initdb --sync-only`,
    then a rename (the first rename wins).
  - A cluster is cloned with `cp -c -pR` (APFS clonefile) on darwin. Elsewhere it uses
    `cp -pR --reflink=auto`, and plain `cp -pR` as the fallback.
- **Verify** (`VerifyTemplate`, `CompareDataDirs`):
  - The file trees must match: same paths and modes.
  - Every file must be byte-identical, except `global/pg_control`, `pg_stat/pgstat.stat` and `pg_wal/*`.
  - `pg_controldata` must be equal apart from the system identifier, the mock-auth nonce and two timestamps.
  - Two fresh `initdb` runs differ in exactly those places (measured).
- **Prewarm:** after a clone, 16 goroutines read every file except `base/4` (template0); see "Measured effect".
- **Tests** (`template_test.go`):
  - `TestTemplateClusterMatchesInitdb` starts four clusters: initdb, template miss, template hit and template
    verify. Each is checked in `postgres` and `hindsight` for `pg_settings` (all rows; `port` and file paths
    excluded or normalised), `pg_database`, `pg_collation`, `pg_extension`, `pg_available_extension_versions`,
    `pg_namespace`, the `pg_class` count and max oid, version, encoding and lc_*. All four are equal.
  - `TestTemplateBypassAndVerify` checks three things:
    - `HS_NO_CACHE=1` never touches the template root;
    - a fresh template verifies;
    - a tampered template (one line appended to `postgresql.conf`) makes `Initdb` fail under
      `HS_PGTEMPLATE=verify` with `postgresql.conf: contents differ`, before anything is cloned from it.
  - `TestTemplateKeyInputs` checks the key on an APFS clone of the whole installation. Locale and user change it;
    data dir and port do not. A byte appended to each of these changes it, and after each change the memoised
    key equals a fresh content hash: `bin/initdb`, `bin/postgres`, `share/postgres.bki`,
    `share/extension/plpgsql--1.0.sql`, `share/timezone/Europe/Berlin`, `share/tsearch_data/danish.stop`,
    `lib/libicudata.79.dylib`, `lib/libicui18n.79.dylib`, `lib/libicuuc.79.dylib`.
  - `TestTemplateKeyMemo`: a miss writes one memo, and the miss, the memo hit and a fresh content hash agree.
  - `TestParseLinkedLibs`: `ldd` (with `=>`, bare loader and vdso lines) and `otool -L` parsing and
    `@loader_path` resolution.
  - `TestClusterOnHarnessClock` (faketime preload, clock check, sabotage) also passes with `HS_PGTEMPLATE=1`.

### (c) `scripts/harness/prune-caches.sh`

Dry run by default; `--apply` removes. It handles three kinds of cache:

- **`out/bin`.** It keeps the 5 most recently used keys (`--keep-bins`), plus any directory used within 24 h or
  whose path appears in the command line of a running process; older `nocache.*` directories go too. Stale
  `.tmp-*`, `.verify-*` and `.selftest-*` directories go after 60 min unused. Lock files go with their key.
- **Go build cache.** It runs `go clean -cache` when the cache is over `--gocache-max-gb` (20). It does not clean
  while any `go build|test|run|vet|install|list` or toolchain process runs.
- **`runs/`.** It removes top-level entries with nothing modified for `--runs-days` (3) days. It skips an entry
  when a running process names it, when `lsof +D` finds an open file in it, or when it is `runs/cache`. It also
  skips any `runs/<name>` that tracked scripts or code name, such as default binaries like `runs/p019b/bin/hsrun`.

## Verification

Fix round 2. Every check below ran under `scripts/harness/evidence.sh INF.6 --` with exactly the command shown,
from the repository root; bundles are in `out/evidence/INF.6/4173af01…-*.json` (marked dirty by this round's own
edits and by other agents' uncommitted files; the post-commit bundles are listed under "Fix round 2").

```
$ scripts/harness/heavy.sh scripts/harness/build.sh --selftest                                   (…110116Z-97b41936)
build.sh: selftest: key covers edits, untracked, deleted and renamed files, embedded prompts/ and internal/ files, go.sum, tools/, tags, go env (GOFIPS140, CGO_*FLAGS, GOARM64), C toolchain env; refuses go.work; a build whose sources change returns 75 (copied: cmd internal prompts tools )
build.sh: selftest: a binary changed in place after the build is detected
build.sh: verify: out/bin/0f3a2949e75f7cab0cb62586 equals a fresh build (13 binaries)
$ scripts/harness/heavy.sh scripts/harness/build.sh --verify                                     (…110758Z-76f0b8c3)
build.sh: verify: out/bin/0f3a2949e75f7cab0cb62586 equals a fresh build (13 binaries)
$ build.sh --key; GOFIPS140=v1.0.0 build.sh --key; CGO_CPPFLAGS=-DX=1 build.sh --key             (no bundle; selftest covers it)
0f3a2949e75f7cab0cb62586 / 4473276fb0a33cda609cac2e / 2120ec25e6754482f2a44d14
$ out/inf6/concurrent.sh            (3 concurrent `build.sh --tags hsstress` on a new key, then HS_NO_CACHE=1) (…110920Z-569b0e97)
      3 out/bin/79ba65093f4131a5de167177
temp dirs left: 0; complete: out/bin/79ba65093f4131a5de167177/.complete
HS_NO_CACHE=1 -> out/bin/nocache.20261211120957.2Pg27N
nocache build equals the cached one: yes
$ HS_RUNCACHE_DIR=out/inf6/rc-a scripts/harness/heavy.sh scripts/gate/phase2-mock.sh --only R01,R35 --out out/inf6/mock-a --keep   (…110300Z-d02f7ef8)
phase2-mock: 2/2 scenarios green, 0 failed, 0 pending
$ HS_PGTEMPLATE=1 HS_PGTEMPLATE_DIR=out/inf6/tmpl HS_RUNCACHE_DIR=out/inf6/rc-b scripts/harness/heavy.sh scripts/gate/phase2-mock.sh --only R01,R35 --out out/inf6/mock-b --keep   (…110620Z-b20f8855)
phase2-mock: 2/2 scenarios green, 0 failed, 0 pending
(out/inf6/tmpl was empty before; afterwards it holds template 7acdcace…, so side b cloned every cluster)
$ out/inf6/compare-ab.sh                                                                          (…110731Z-6c0bc4f5)
R01-short-en-sync py/run-01|py/run-02|go initdb-vs-template identical=true; result/control/compare.json same
R35-dates-relative-ru py/run-01|py/run-02|go initdb-vs-template identical=true; result/control/compare.json same
summary.json same
$ shellcheck -x -S warning scripts/harness/build.sh scripts/harness/prune-caches.sh scripts/gate/hybrid-live.sh   (…111017Z-966b35c7)
(clean)
$ scripts/harness/prune-caches.sh                                                                 (…111115Z-802f8843)
keep     recent out/bin/79ba6509…   (then 0f3a2949…, 4dfb89c8…, 6fee16e9…, a4bcd3df…: newest first by mtime)
prune-caches: dry run; --apply removes the entries above
```

Failing bundles of this round, classed:

- `…110535Z-6c0bc4f5` `out/inf6/compare-ab.sh`, exit 1: `harness-bug` in the scratch script, which passed
  `<side>/<scenario>/go` to `hsrun compare` instead of the run directory `<side>/<scenario>/go/<scenario>`, so
  `identical` was empty. Fixed path, same command passes (`…110555Z`, `…110731Z`).
- `…110814Z-569b0e97` `out/inf6/concurrent.sh`, exit 1: `harness-bug` in the scratch script (`wait -n` is not in
  macOS bash 3.2); the three builds still ran to the end and printed one directory. Replaced with a `jobs -p`
  loop, removed the key directory, same command passes (`…110920Z`).
- `…111020Z-802…` `scripts/harness/prune-caches.sh`, exit 141: SIGPIPE from my `| head`; rerun without it passes.

The `pgctl` Go code did not change in this round; its bundle from round 1 (`87aff32f…-dirty-0ccf7ccaf616-…`)
stands.

Fix round 1 (outputs below are from the round-1 code; the first-round lines that still hold are kept):

```
$ heavy.sh -- go test -p 3 -count=1 -v ./internal/harness/pgctl      (TLC + P4.34 load on the host)
--- PASS: TestClusterOnHarnessClock (6.34s)
--- PASS: TestTemplateClusterMatchesInitdb (20.13s)   initdb 1.694s, template-miss 7.363s, template-hit 2.181s, verify 6.73s
--- PASS: TestTemplateBypassAndVerify (25.62s)
--- PASS: TestTemplateKeyInputs (25.26s)
--- PASS: TestTemplateKeyMemo (16.62s)
--- PASS: TestParseLinkedLibs (0.00s)
$ bin/golangci-lint run ./internal/harness/pgctl/...      (darwin and GOOS=linux)
0 issues.
$ GOOS=freebsd go build ./internal/harness/pgctl          (statsig_other.go)
ok
$ heavy.sh -- scripts/harness/build.sh --selftest
build.sh: selftest: key covers edits, untracked, deleted and renamed files, embedded prompts/ and internal/ files, go.sum, tools/, tags (copied: cmd internal prompts tools )
build.sh: verify: out/bin/a4bcd3df270e2418169d1d5a equals a fresh build (13 binaries)
$ heavy.sh -- scripts/harness/build.sh --verify          (live tree, incl. other agents' edits)
build.sh: verify: out/bin/6fee16e99fac386e62248e22 equals a fresh build (13 binaries)
$ shellcheck -x -S warning build.sh prune-caches.sh + the 7 gates (working tree and the committed INF.6-only versions)
clean
```

First round, still valid:

```
$ HS_PGTEMPLATE=1 go test -count=1 -run TestClusterOnHarnessClock ./internal/harness/pgctl
ok
$ scripts/harness/build.sh --tags hsstress --verify
build.sh: verify: out/bin/635e02cd0d9e70d63cc0af05 equals a fresh build (13 binaries)
$ printf x >> out/bin/635e…/hsclockprobe; scripts/harness/build.sh --tags hsstress --verify
build.sh: verify: hsclockprobe differs from …/hsclockprobe        exit 1
$ 3 concurrent `build.sh --tags hsstress` on a new key
all three exit 0 and print out/bin/635e02cd0d9e70d63cc0af05; one build
$ HS_BIN_DIR=/nonexistent scripts/harness/build.sh
build.sh: HS_BIN_DIR=/nonexistent has no hsrun        exit 1
```

### phase2-mock A/B: `initdb` against template

`phase2-mock.sh --only R01,R04,R13,R21,R35 --keep` ran twice under `heavy.sh`: side a with `initdb`, side b with
`HS_PGTEMPLATE=1`. Both sides used the same pinned binaries (`HS_BIN_DIR`, key `a4bcd3df…`, final `template.go`),
because other agents edited `cmd/hsrun` during the run. Each side also had its own empty INF.2 run cache
(`HS_RUNCACHE_DIR`), so every Python run was fresh: 5 misses and 5 stores per side. `HS_NO_CACHE=1` was not an
option, because it also turns the template off. Side b created template `7acdcace…` at its start (11:39:50)
and cloned every cluster from it.

```
side a (initdb):   5/5 scenarios green, 0 failed, 0 pending
side b (template): 5/5 scenarios green, 0 failed, 0 pending
$ out/inf6/compare-ab.sh      (hsrun compare per run; JSON with the mock-a/mock-b paths normalised)
R01-short-en-sync py/run-01 initdb-vs-template identical=true
R01-short-en-sync py/run-02 initdb-vs-template identical=true
R01-short-en-sync go initdb-vs-template identical=true
R01-short-en-sync result.json same / control.json same / compare.json same
R04-multichunk-ru  (same 6 lines: identical=true ×3, result/control/compare same)
R13-append-x1-ru   (same)
R21-delta-tail-ru  (same)
R35-dates-relative-ru (same)
summary.json same
exit 0
```

R01, R04, R13 and R21 pass with "go equal except accepted P2-DV-31"; R35 passes with "go equal". The template
changes no verdict and no run artifact.

## Measured effect

- **Builds.**
  - Before: every gate built `hsrun` and `hindsight-api` into its own directory, about 7 s each on a warm Go
    cache, and a test run per agent per gate.
  - Now: the first caller pays one build, ≈ 7 s for all 13 binaries on a warm Go cache. Every later caller on
    the same sources pays the key and the stat check: ≈ 0.5 s idle, 1.0–1.4 s at load 10–12 (`go list -deps`).
  - A docs-only commit keeps the key, because the key is content-based, not HEAD-based. The binaries are also
    byte-reproducible, so INF.2/INF.4 can key Go-side results on their sha256.
- **Postgres startup** is measured as `Initdb` + `Start`, which includes `CREATE DATABASE hindsight`. Each row is
  the mean of 7 runs with the TLC and P4.34 gate load on the host:

  | variant | Initdb | Start | total |
  | --- | --- | --- | --- |
  | initdb (default) | 0.72–1.03 s | 0.22–0.25 s | 0.93–1.28 s |
  | clone, no prewarm | 0.31 s | 1.55 s | 1.86 s |
  | clone + prewarm of all files | 0.68 s | 0.25 s | 0.93 s |
  | clone + prewarm without template0 (shipped) | 0.70 s | 0.32 s | 1.01 s (initdb in the same run: 1.17 s) |

  - Why: `cp -c` takes 0.2 s for the 39 MB, 970-file data directory. However, the first `open` of each cloned
    file is serialised by the Microsoft Defender endpoint-security extension. Reading `base/1` takes 0.48 s the
    first time and 0.01 s after that. A plain `cp -pR` copy has the same cost. Files that `initdb` itself writes
    do not.
  - Measured with `psql`: `CREATE DATABASE` takes 0.10–0.13 s on a fresh `initdb` and 0.67–2.49 s on a clone.
  - On this Mac the template saves ≈ 0–15 % per cluster. On Linux (no Defender) the clone cost is only the copy.

- **A/B wall time.** Side a (`initdb`) took 298 s and side b (template) 170 s. The host load from the P4.34
  gate and TLC changed between the two sides, so the difference is not a measure of the template. The per-cluster
  numbers above are the measurement.

## Assumptions and decisions

- **The key hashes content, not HEAD.** The task text says "HEAD sha + hash of uncommitted changes". A content key
  is at least as strict: every input byte is in it. It also reuses builds across commits that do not touch
  `cmd/`, `internal/`, `tools/` or `go.mod`/`go.sum`.
- **Embeds.** The first round claimed that all `go:embed` sources are under `internal/`. That was wrong:
  the top-level `prompts` package embeds the prompt `.txt` and `.json` files into `hindsight-api` and `hsrun`.
  The key now takes its file set from `go list -deps`, so any package and embed the binaries pull in is covered,
  wherever it lives. Files outside the build (for example `tools/` scripts that `httpdiff` does not import) no
  longer change the key.
- **`-buildvcs=false`.** Nothing reads the VCS stamp: no `ReadBuildInfo`, no `-X`. The flag makes the binaries a
  pure function of the key.
- **The template is opt-in.** Rule 3 allows library code the P4.34 gate calls to change only behind new
  flags or env. Turning it on by default would also buy little on this Mac (see above).
- **Template contents.** The template holds the raw `initdb` output only. The harness conf and
  `CREATE DATABASE` run after cloning, as before. All clones share one system identifier and mock-auth nonce. No
  harness path uses replication or SCRAM mock auth.

## Fix round 1

| Finding | Fix |
| --- | --- |
| Key missed `prompts/` (embedded prompts) | File set from `go list -e -deps`, including `EmbedFiles`; selftest cases for a prompt and an `internal/` embed |
| A/B never completed | Ran to the end with pinned binaries and fresh run caches; results above |
| Template key missed ICU dylibs, share subtrees, Linux libc/ICU/locales | Key hashes the whole share and lib trees, every transitively linked library (`otool -L`/`ldd`), `locale -a` and `sw_vers`; stat-validated memo keeps it cheap |
| Nit: C compiler not in key | `$(go env CC) --version`, plus CXX and GOWORK |
| Nit: prune race on `nocache.*` and old keys | Removed only when unused for 24 h as well as not named by a process |
| Commit plan would take INF.2's hunks | The 7 gate scripts are committed with the INF.6 hunks only (see below) |

**Commit scope.** The 7 gate scripts also carry the INF.2 run-cache hunks (`runcache-lib.sh`, `runcache_pick`,
`runcache_flags`, `rc_flags`) of another agent. The commit stages, for each, HEAD plus the INF.6 hunks only (blob
written with `git hash-object -w`, staged with `git update-index --cacheinfo`); the working tree keeps both.
`heavy=scripts/harness/heavy.sh` was already at HEAD before INF.6; no INF.6 hunk adds a `heavy.sh` call.

## Fix round 2

| Finding | Fix |
| --- | --- |
| Key took a hand-picked `go env` list: missed GOFIPS140 (changes the binary) and CGO_CPPFLAGS/CXXFLAGS/FFLAGS | Key hashes the whole `go env` (GOMOD dropped, GOGCCFLAGS temp path normalised), C toolchain env vars and the macOS SDK; selftest cases for each, GOFIPS140 included |
| Nit: GOWORK path hashed, not go.work contents; other workspace modules not in the file set | A `go.work` workspace is refused (fail closed); selftest case |
| Nit: reuse never checked `.sha256` | `.stat` signature (size, mtime, ctime, inode) checked on every hit; changed binaries fail the build call; `--verify` also checks `.sha256` |
| Nit: sources changing during a build fail the gate | Bounded retry: up to 3 attempts with a recomputed key (exit 75 from the locked build) |
| Nit: first build ran outside `heavy.sh` | A miss takes a `heavy.sh` token before the build lock; hits take none |
| Nit: dead `bin=$out/bin` in `hybrid-live.sh` | Removed |
| Nit: `find -exec ls -dt {} +` order can break when split | `stat` mtime of every entry, then one `sort -rn` |
| Nit: no bundles for selftest, verify, A/B | Bundles for every check above; A/B re-run on R01 and R35 under evidence |

The 5-scenario A/B of round 1 is not repeated: `pgctl` did not change, and the 2-scenario re-run under evidence
exercises the new `build.sh` inside a gate as well.

## Incident

While testing `prune-caches.sh --apply` I ran `go clean -cache` on the shared Go build cache. That was 27 GB
(over the 20 GB default), and I had meant to exercise only the `out/bin` pruning.

- **Effect.** Correctness is unaffected, because the Go cache is content-addressed. The next builds of every agent
  are cold, at a one-off CPU cost. One `go clean` warning (`unlinkat …: directory not empty`) shows that a
  concurrent build was writing at that moment. A build running at that instant could have failed transiently.
  Repeated, it passes (`env-flake` in `docs/process/validation.md`).
- **Fix.** `prune-caches.sh` now skips `go clean -cache` while any Go command or toolchain process runs.

## Open issues

- **Gates build all 13 binaries.** A compile error in an unrelated `cmd/*` now fails every gate, where it used to
  fail only the gates that built that command. Kept so that every gate shares one build directory; a per-gate
  package subset would split the cache. Revisit if it bites.
- **`go clean -cache` in `prune-caches.sh --apply`** is still check-then-act: a build can start between the
  process check and the clean. The Go cache is content-addressed, so the worst case is one failed build that
  passes on retry. Run `--apply` when no agent builds.
- **`TestTemplateKeyInputs` is slow on the Mac** (25–100 s): Defender scans every file of the cloned 63 MB
  installation each time the key re-hashes it.

- **Template default on Linux CI.** Consider turning `HS_PGTEMPLATE=1` on by default for Linux CI after P4.34
  lands. Prove it there with `TestTemplateClusterMatchesInitdb` and a full `phase2-mock.sh` A/B run.
- **Template default on the Mac.** Keep it off unless a Defender exclusion for the template root and for the
  `runs/` and `out/` data directories is possible. That is the user's call: it is an endpoint-security setting.
- **Hit cost.** A hit now also stats the 13 binaries and runs `xcrun`, `go env` and `env`: 1.0–1.4 s wall at load
  10–12 (was ≈ 0.5–0.6 s idle). `go list -deps` still dominates.
- **Retry path end to end.** The selftest proves the locked build returns 75 when the sources change under it;
  the 3-attempt loop around it was reviewed, not provoked on the live tree (that would mean editing other agents'
  sources mid-build).
- **Heavy tokens on contention.** Concurrent callers on one new key each take a `heavy.sh` token while they wait
  for the build lock, so they can hold tokens briefly just to find a hit.
- **Unswitched scripts.** `familyclaw-copy.sh`, `make-p1-seed.sh` and `scripts/p5/*` still build their own
  binaries. Switch them when they are next touched; `HS_BIN_DIR` keeps them overridable.
- **Disk.** Each `out/bin/<key>` is ≈ 210 MB. Run `prune-caches.sh --apply` from a periodic job, or by hand, to
  keep the last 5.
