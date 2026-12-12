# Validation infra speed-ups: summary (INF.1-INF.8, measured in INF.7)

**Result.** On the same binaries and host, a warm cache cuts:
- `phase2-mock.sh` from 1416 s to 230 s (-84 %);
- `hybrid.sh` from 1858 s to 884 s (-52 %);
- `p3/gate.sh public` from 2682 s to 2048-2080 s (-22/-24 %, with 3 of 6 G3-D self hits). A fully warm p3 is about 1420 s (-47 %, estimate, not a measured run).

Verdicts equal the last green runs: run F for phase2-mock and p3, the P6.2 run for hybrid. `HS_CACHE_VERIFY=10` re-ran 20 runs fresh, and every one equals its cached result. INF.5 was never used. INF.8 (`1f8bcc93`) put phase4.sh and phase4-replay.sh on the same infra.

## Before / after
Setup: each gate alone under heavy.sh via evidence.sh INF.7, pinned binaries `out/bin/f0e3858fb7bc7497fb20e1e3` (build of 18a37bd8), private runcache empty at start. Host: 18-core Mac shared with 2-3 agents (load 3-6).

| Gate | Before: run E / F (HS_NO_CACHE=1, inside phase4.sh --jobs 2) | Cold | Warm | Warm vs cold | Verdicts |
|---|---|---|---|---|---|
| phase2-mock (53) | 1328 / 1321 s | 1416 s | 230 s | -84 % | 51/53, 2 pending, all status+detail = run F |
| phase2-mock, HS_CACHE_VERIFY=10 | - | - | 407 s | - | same; 20/20 cache-verify equal |
| hybrid.sh (54, deployed claim) | 1801 / 1813 s (pre-P6.2 claim) | 1858 s | 884 s | -52 % | 52/54, 2 pending, = P6.2 run (race counters masked) |
| p3/gate.sh public | 2677 / 2658 s | 2682 s | 2080 s / 2048 s (3/6 hits) | -22/-24 % (about -47 % fully warm, estimated) | public green, all G3 = run F |

- **Token waits:** mock cold 0, mock warm 4, verify 31, hybrid cold 52, hybrid warm 39, p3 cold 0, p3 warm 11, warm2 52 s.
- **What a warm run still does:**
  - phase2-mock: restores 102 results (51 Python + 51 Go), then doctor, compares and jq;
  - hybrid: runs every hybrid run fresh, which is most of its 884 s;
  - p3: restores only the six --self runs (about 210 s each cold); the Python-vs-Go recall-compares, Go tests, generators and lint run fresh.
- **Cold vs no cache:** cold costs about the same as no cache (INF.4: 388 s no-cache vs 364 s cold on R01-R10).
- **Earlier measurements:**
  - TLC: 3 cfgs 33 s -> 1 s; G4.4 about 3260-3900 s -> about 1 s on an unchanged tla/ (INF.4);
  - phase4-replay Q01,C01: 87 s -> 12 s (INF.8);
  - build hit: 1-1.4 s against about 7 s per build (INF.6);
  - pg template: 0-15 % per cluster on the Mac (INF.6, opt-in).
- **Hybrid totals:** Go took 44 of 101 consolidations in both runs (P6.2: 52; runs 5/A/C-F: 39-58). 0/284 requests went to Python.

### Evidence bundles (out/evidence/INF.7/)
| Run | Bundle |
|---|---|
| mock cold | 18a37bd8...-T091540Z-a7f4fc2f |
| mock warm | 1f8bcc93...-T093917Z-5605d931 |
| mock HS_CACHE_VERIFY=10 | 1f8bcc93...-T094308Z-c14f3a14 |
| hybrid cold | 1f8bcc93...-T094956Z-0423afc2 |
| hybrid warm | 8be8caf4...-T102056Z-7b3d92ea |
| p3 cold | 078da01a...-T111516Z-cc6f2feb |
| p3 warm | 126db830...-T115959Z-cc6f2feb |
| p3 warm2 | d4831b20...-T123501Z-cc6f2feb |
| p3, killed (env-flake, collision with INF.8 R-p3) | 94949a68...-T103541Z-9cee9afe |

The bundle heads are not one commit and are dirty with other agents' files: HEAD moved during the series. Binaries were pinned, and 18a37bd8..HEAD touches nothing under scripts/gate, scripts/p3, scripts/harness, harness, corpus/retain, corpus/dogfood, recordings or testdata/recall; only new oracle namespaces under tools/pyoracle. This is a measurement, not a gate acceptance.

## What is cached and how it is keyed
| Cache | Where | Key covers | Stored |
|---|---|---|---|
| Builds (INF.6) | out/bin/<key24> | every file `go list -deps` reads incl. embeds, go.mod/sum, go version + whole go env, CC + C env, SDK, tags, repo path; stat signature on reuse | always; atomic, per-key lock |
| Python results (INF.2) | ~/.cache/hindsight-go-port/runcache | command/flags, resolved profile, scenario/recordings/queries/seed bytes, harness files incl. applied.lock, .venv-ref (interpreter, pip set, hindsight_api bytes), reranker, faketime, PG binary/pgvector/HS_PGTEMPLATE, hsrun sha256, platform; recall --self adds snapshot lock, filters, tools/pyoracle tree | green only |
| Go/hybrid results (INF.4) | same | INF.2 inputs + sha256 of --go-bin/--front-bin, claim, NumCPU | green only; hybrid only with HS_CACHE_HYBRID=1 |
| TLC (INF.4) | ~/.cache/hindsight-go-port/tlccache | cfg, spec closure, jar, java version/env, TLC command line, tlcrun.py, platform | holds/violates only |
| PG template (INF.6) | ~/.cache/hindsight-go-port/pgtemplate | initdb/postgres binaries, share/lib trees, linked libs, locale -a, OS, initdb args (memoised) | opt-in HS_PGTEMPLATE=1 |

- **Wiring:**
  - phase2-mock, phase2-replay, phase5a G5.3 and phase4-replay cache both Python and Go;
  - hybrid caches Python only;
  - p3 G3-D caches the six --self runs;
  - phase4.sh (INF.8) keeps the hsrun and TLC caches on.
- **Semaphore and evidence:** heavy.sh holds 2 tokens host-wide (INF.3); evidence bundles come from INF.1.
- **Size of this series:** the private INF.7 runcache held 154 entries in 18 MB plus 9 recall entries (deleted after the series). The shared runcache was 226 entries in 89 MB on 2026-12-12.

## Bypass and verification
- **Bypass:** HS_NO_CACHE=1 or --no-cache turns off every cache (hsrun, TLC, build.sh, template). Acceptance runs use it.
- **Sampled re-check:** HS_CACHE_VERIFY=N re-runs N random hits fresh and fails on any mismatch.
- **Key and binary checks:** --cache-key; build.sh --verify; HS_PGTEMPLATE=verify.
- **Self-tests:** runcache-selftest.sh, tools/tla/cache-selftest.sh, build.sh --selftest, pgctl Template tests, evidence-selftest.sh, heavy_test.py.
- **Fix rounds only:** affected.sh, HS_TLC_SKIP_NIGHTLY=1, HS_CACHE_HYBRID=1. The wave-end gate uses none of them.

## Remaining gaps
1. **hsrun-binary key:** any server fix misses every Python and Go entry. A source-closure key would be the largest remaining saving.
2. **Recall --self keys on the whole tools/pyoracle tree** (cmd/hsrun/runcache.go). Any oracle namespace another task adds invalidates the p3 entries. Seen twice in 90 min: P5.9 and P5.24 dropped p3 warm from 6/6 to 3/6 hits. Fix: key on the files recall-compare loads.
3. **p3/gate.sh has a fixed out/p3/gate-public and no --out.** Two concurrent runs (e.g. phase4.sh R-p3 and a direct run) clobber each other. This happened in INF.7 and failed INF.8's cold R-p3 (out/inf8/p4-cold, needs a rerun). Needs --out or a lock.
4. **Hybrid runs are never cached by default** (claim race); a warm hybrid still takes about 15 min.
5. **recall-compare vs Go is uncached** (G3-A-C, Python-vs-Go G3-D, G3-E/G3-I).
6. **Not wired:** df1-autocons.sh, familyclaw-copy.sh, make-p1-seed.sh, scripts/p5/*.
7. **No eviction:** out/bin is 8.8 GB in 43 entries (2026-12-12); prune-caches.sh --apply is run by hand.
8. **PG template stays off on the Mac:** Defender scans every clone.
9. **Hit cost:** a runcache hit is 1-5 s idle and 10-28 s at load 20+ (it reads about 100 MB).
10. **heavy.sh has no FIFO,** and an outer wrap holds one token for the whole gate.
11. **The INF.8 report is not written yet.**

## Assumptions
- "phase2-mock.sh (full)" means the whole gate as in run F, not the --full flag that also runs the 2 pending scenarios.
- Cold means an empty private runcache. Builds were a hit in every run; the binaries were pinned so cold and warm ran the same bytes.
- The hybrid baseline is P6.2, not run F, because P6.2 changed the deployed claim. Run F and P6.2 agree once the race counters are masked.
- cache-verify with N=10 was run on phase2-mock, which checks both Python and Go entries.
