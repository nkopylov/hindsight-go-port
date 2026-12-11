# INF.3 — Heavy-command semaphore

**Result:** done. `scripts/harness/heavy.sh` limits how many heavy commands run at once on the host, across every
agent and shell. Gates outside `phase4*.sh` take a token per heavy unit. A gate checks the same things with or
without the semaphore: a unit may only start later.

## Built

- **`scripts/harness/heavy.sh [--tokens N] [--] <command...>`** (`heavy.py`, Python stdlib `fcntl`, no build step).
  - **Tokens.** There are N tokens (`--tokens`, else `$HS_HEAVY_TOKENS`, else 2). A token is an exclusive `flock`
    on `~/.cache/hindsight-go-port/heavy/token-<i>.lock` (`$HS_HEAVY_DIR` overrides the directory, used by the
    tests). Callers with different N share tokens `0..N-1`.
  - **Waiting.** The wrapper polls every 0.5 s. It prints the holders (pid, start time, cwd, command) on stderr when
    it starts waiting and whenever they change, and prints `token i acquired after S s` when it gets one.
  - **Release.** The lock is held by the wrapper process, never by the command: the command runs as a child without
    the lock fd. The token is therefore freed when the command exits, when the wrapper dies (even by SIGKILL), and a
    daemon the command leaves behind does not keep it.
  - **Signals.** SIGINT, SIGTERM, SIGHUP and SIGQUIT are forwarded to the command. A signal that arrives while the
    wrapper waits ends it with 128+sig, and the command never runs. A signal the caller ignores (`nohup`, or
    `trap '' INT` in a background lane) is left ignored: the wrapper installs no handler for it, and the command
    inherits the ignore, as it would without the wrapper.
  - **Exit status.** The command's status passes through. If the command dies by a signal, the wrapper kills itself
    with the same signal. A missing command gives 127, and a usage error gives 2.
  - **Nesting.** The command runs with `HS_HEAVY_HELD=<lock path>`. A nested `heavy.sh` sees it and `exec`s its
    command directly, so `heavy.sh -- scripts/gate/hybrid.sh` holds one token for the whole gate and does not
    deadlock.
  - **Fail-open.** If the lock directory cannot be used, the command runs without a token and a warning is
    printed. The semaphore only limits load, so it never fails a gate.
- **`scripts/harness/heavy_test.py`** (`python3 -I scripts/harness/heavy_test.py`) has 13 tests:
  - two holders with N=1 do not overlap, and the waiter prints the holder;
  - two holders with N=2 overlap;
  - with five holders and N=2, the peak concurrency is exactly 2;
  - the exit status passes through (7), and a missing command gives 127;
  - SIGTERM is forwarded (the command's trap runs, exit 143) and frees the token;
  - a command killed by a signal kills the wrapper with that signal;
  - SIGKILL of the wrapper frees the token at once;
  - a background child left by the command does not keep the token;
  - a signal while waiting exits 143 and the command does not run;
  - an inherited ignore of SIGHUP and of SIGINT stays in force: either signal leaves the command running, exit 0;
  - a nested call does not deadlock with N=1 and sees `HS_HEAVY_HELD`;
  - an unusable lock directory falls back to running without a token;
  - usage errors give exit 2.
- **Wiring** (the heavy units only; builds are left to INF.6 `build.sh`, which another agent was editing in the same
  files):
  - `scripts/gate/phase2-mock.sh` and `phase2-replay.sh`: the Python control `hsrun repeat` and the Go `hsrun run`
    of each scenario;
  - `scripts/gate/hybrid.sh`: the routes `go test`, and per scenario the Python `repeat` and the hybrid `run`;
  - `scripts/gate/hybrid-live.sh`: the two paid runs (inside the subshell that holds the key) and the hybrid replay;
  - `scripts/p3/gate.sh`: every `gotest_gate` command, every `recall-compare`, the G3-B generator and golden test,
    the G3-I lint, and G3-K `sdk-recall.sh`;
  - `scripts/gates/phase5a.sh`: the `gotest` array (G5.1, G5.2 oracles, G5.10 race), `tools-snapshot.sh`, the
    G5.3 and G5.3p replays, and both lint runs.

  `hsrun compare`, jq and the other light steps run without a token. `scripts/gates/phase4*.sh` are not touched.
  `phase4.sh` calls phase2-mock, phase2-replay, hybrid and p3/gate, so in a `phase4.sh` run their units now take
  tokens too. Only the start time of each unit can change: a unit waits for a token, and then runs exactly as before.

## TLC (tools/tla)

`tools/tla/run.sh` is **not** wired. `phase4.sh` G4.4 calls it directly (`TLC_WORKERS=4 tools/tla/run.sh …`), so a
token there would change when the running P4.34 gate starts TLC. For an ad-hoc run, wrap it from outside:
`scripts/harness/heavy.sh -- tools/tla/run.sh …`.

For the P4.34 follow-up, the simplest wiring is one line in `phase4.sh` `t_G4.4`:
`TLC_WORKERS=4 scripts/harness/heavy.sh -- tools/tla/run.sh …`. TLC is a single long Java process (Q1L takes
≈ 45–50 min with 4 workers). If the host should count it as more than one unit, it can take `--tokens 1` instead.
That makes it exclusive among N=1 callers, and with N=2 it shares the host with one other heavy unit.

## Verification

```
$ python3 -I scripts/harness/heavy_test.py
............
Ran 12 tests in 10.184s
OK                      (also 3 consecutive runs of the first 11 tests: OK, OK, OK)

$ HS_HEAVY_TOKENS=1 HS_HEAVY_DIR=runs/inf3/locks; heavy.sh -- sleep 25 &; hybrid.sh (wired) --only R01 --out …
build.log: heavy: all 1 tokens busy, waiting; holders:
           heavy:   token 0: {"pid": 61121, …, "cmd": "sleep 25"}
           heavy: token 0 acquired after 24 s
hybrid: R01-short-en-sync   pass  python control identical; hybrid equal except accepted H-38; …

$ phase5a.sh --only G5.1    unwired (HEAD copy, whole gate under one heavy.sh) vs wired
{"gate":"G5.1","status":"pass","detail":"4 golden tests (reflect prompts, tool definitions, CallWithTools bodies)"}
{"gate":"G5.1","status":"pass","detail":"4 golden tests (reflect prompts, tool definitions, CallWithTools bodies)"}
```

```
$ hybrid.sh --only R01,R03,R05 --out …   unwired (HEAD copy, under one heavy.sh) vs wired (with INF.6 build.sh)
head rc=1   live rc=1      (same gate verdict: a sync-only subset runs no retain on the Go worker)
R01-short-en-sync       pass  python control identical; hybrid equal except accepted H-38; …   (both)
R03-short-de-sync       pass  …                                                               (both)
R05-multichunk-de-sync  pass  …                                                               (both)
per-scenario detail strings byte-identical

wired run, live tokens shared with two other INF agents:
heavy: all 2 tokens busy, waiting; holders:
heavy:   token 0: {… "cmd": "scripts/harness/runcache-selftest.sh --keep"}
heavy:   token 1: {… "cwd": "/private/tmp/inf6v-snap", "cmd": "nice -n 10 bash scripts/harness/build.sh --selftest"}
heavy: token 1 acquired after 405 s
```

**Fix round 1** (verifier defect: an ignored HUP/INT was replaced by the forwarding handler, so the command ran with
the default action). The new test fails on the a63035dc code and passes on the fix:

```
$ python3 -I runs/inf3fix/heavy_test.py HeavyTest.test_ignored_signals_stay_ignored   # a63035dc heavy.py
AssertionError: -1 != 0 : 1                     (command killed by SIGHUP)
$ python3 -I scripts/harness/heavy_test.py      # fixed, 3 consecutive runs
Ran 13 tests in 14.328s  OK
Ran 13 tests in 13.190s  OK
Ran 13 tests in 13.806s  OK

$ sh runs/inf3fix/repro.sh      # sleep 2, signal after 0.7 s
none  nohup+HUP rc=0     ignored-INT+INT rc=0     TERM rc=143
fixed nohup+HUP rc=0     ignored-INT+INT rc=0     TERM rc=143
head  nohup+HUP rc=129   ignored-INT+INT rc=130   TERM rc=143

$ perl probe of inherited dispositions (caller ignores HUP and PIPE)
unwrapped PIPE=IGNORE HUP=IGNORE
wrapped   PIPE=default HUP=IGNORE
```

The environment of the wrapped command equals the caller's except for `HS_HEAVY_HELD` (`env` diffed directly,
through the wrapper, and through a nested no-op).

## Measured effect

- **Overhead:** 0.04 s CPU per call (sh plus Python startup). Wall time is ≈ 0.1 s on an idle host. During this
  wave it was 2.8 s, while another job's `stress.sh` ran 54 `yes` processes and the load average was 88. That is
  noise next to a scenario run (40 s or more).
- **Expected saving:** this wave cannot measure it yet. Contention-only failures need several agents running gates
  at once: in dogfood-2, C07 Python-vs-Python diverged under load, and 10x replays did not finish. The default of 2
  tokens on 18 cores bounds the gate units to about two `hsrun` stacks (Python plus Go plus Postgres each), whatever
  the number of agents.

## Assumptions and open issues

- **Granularity:** a token is taken per `hsrun` invocation, not per gate. Between a scenario's Python control and
  its Go run, another agent's unit may take the token. This is fair and keeps the gates from blocking each other for
  hours. A caller that wants one token for the whole gate wraps the gate in `heavy.sh`.
- **No FIFO:** tokens are polled, not queued, so a waiter can in principle be overtaken many times. Not seen in
  the tests. A ticket queue can be added if it shows up.
- **Double signal:** a process-group kill reaches the command directly and again through forwarding. `hsrun` uses
  `signal.NotifyContext`, which absorbs the second one, and `go test` handles a repeated SIGINT.
- **Inherited SIGPIPE ignore is not kept** (pre-existing, not changed by fix round 1): Python ignores SIGPIPE
  when it starts and `subprocess` resets it to the default in the child, so a caller that ignores SIGPIPE runs the
  command with the default action. Gates start with SIGPIPE at its default (checked in the agents' Bash tool and in a
  bash child of it), so this does not change their behaviour today. Fixing it would need `heavy.sh` to pass
  the caller's disposition through to `heavy.py`.
- **Hybrid claim race (pre-existing, not INF.3):** with `--only R02`, which of the two workers claims the single
  async retain depends on start timing. The unwired HEAD script gave Python in all 7 runs, and the wired script gave Go in all 4
  (including a run where the wrapper was a no-op `exec` through `HS_HEAVY_HELD`). The HEAD script with only a
  100 ms `sleep` added before the hybrid run gave 1 Go and 2 Python, so the start delay alone decides the race. The scenario verdict is `pass` either way. Only the
  gate-level "no retain ran on the Go worker" check of a one-scenario subset flips, and a full run has many async
  retains. This is worth knowing for verifiers who run `hybrid.sh --only` on a single scenario.
- **Shared worktree:** INF.6 had uncommitted edits in the same six scripts. The INF.3 commit carries only its own
  hunks (applied to the index from a patch against HEAD). The working-tree files carry both sets of edits, and they
  were replaced by atomic rename, because the running `phase4.sh` executes these scripts.
- **Environment events during the wave** (not caused by INF.3): the Go build cache was emptied mid-run (49 MB left,
  `crypto/ecdh is not in std` build failures for a few minutes). Another job also ran a CPU stress test with 54
  `yes` processes (load average 88) while the P4.34 gate ran. Both can turn P4.34 runs into `env-flake`s.
