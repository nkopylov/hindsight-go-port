# INF.1 — Evidence bundles and triage classes

**Result:** done. Evidence bundles let a verifier accept an implementer's run without repeating it. Five verdict
classes keep fix rounds for real defects only.

## Built

- **`scripts/harness/evidence.sh <task-id> -- <command...>`.** It runs the command with output teed. It then writes
  `out/evidence/<task-id>/<head>.json`, schema `evidence/1`, with these fields:
  - `command` (argv) and `cwd`, relative to the repo;
  - `head`, `dirty`, `diff_sha256` (sha256 of `git diff --binary HEAD`), `changed_paths` and `untracked_paths`, all
    at the start;
  - `head_end`, `dirty_end`, `diff_sha256_end`, `changed_paths_end` and `untracked_paths_end`;
  - `start`, `end` (UTC), `duration_s` and `exit_code`;
  - `output_lines` and `output_tail` (the last 200 lines);
  - `summaries`: every `summary.json` newer than the start. The search covers the command's `--out DIR` when it has
    one, else `out/` and `runs/` (depth 4, `out/evidence` excluded, 50 at most). A file that is not valid JSON is
    recorded with `content: null`.

  It prints `evidence: <path>` on stderr. The exit code is the command's, or 2 for a usage error. If the bundle
  cannot be written after a failing command, the command's code is still kept.
- **`scripts/harness/evidence-selftest.sh`.** It runs 14 checks on a throwaway git repository under `runs/`:
  - the exit code passes through: 3, 127 for a missing command, 2 for a usage error or a bad task id;
  - the printed path, the fields, and argv with spaces;
  - the output tail is exactly the last 200 of 250 lines;
  - only new summaries are embedded (an older one and one under `out/evidence` are skipped), and invalid JSON is
    flagged;
  - `--out DIR` limits the search;
  - a dirty run gets its own file with the right diff hash and changed paths, and the clean bundle is kept;
  - a run that starts clean and edits a tracked file and adds an untracked one shows both in the end-state fields.
- **`docs/process/validation.md`.** It has four sections:
  - the layers, with their tools;
  - the five verdict classes, their evidence, and the rule that only `defect` starts a fix round. `env-flake` needs
    an environmental signature in the failing run. A Go-vs-Python mismatch, or a failure in critical-path or
    concurrency code, stays a `defect` unless the Python-vs-Python control diverged in the same run or 10 repeats
    under `heavy.sh` pass;
  - the bundle rule for verifiers (bundle made after the commit, end state equal to start state, a gate's bundle
    holds a summary), and when a full re-run is needed;
  - the semaphore (`heavy.sh`, INF.3) and the cache rules shared by INF.2 and INF.4–INF.6.

## Verification

Fix round 1 is commit `1cfca875`. The bundle was made after that commit:

```
$ scripts/harness/evidence.sh INF.1 -- scripts/harness/evidence-selftest.sh
ok   exit code passes through
ok   path printed
ok   bundle fields
ok   command argv kept
ok   output tail is the last 200 lines
ok   new summaries only, invalid JSON flagged
ok   --out run exits 0
ok   --out DIR limits the search, cwd relative to root
ok   dirty run gets its own file
ok   clean bundle kept
ok   edit during the run shows in the end state
ok   missing command
ok   usage error
ok   task id with a path rejected
evidence-selftest: all checks passed
evidence: .../out/evidence/INF.1/1cfca875b2cc2fe1d9940e420763063e6a04bc0b-dirty-ab7c9f408169.json
```

In the bundle, `head == head_end == 1cfca875`, `dirty_end == dirty`, `diff_sha256_end == diff_sha256`, no untracked
path is new, and `exit_code` is 0. It is dirty because other agents' uncommitted files were in the shared worktree
(`cmd/hsrun/*.go`, `internal/harness/pgctl/pgctl.go`, `scripts/gate*/*`, `docs/reports/phase-4*`). The self-test
does not read them: it runs in its own throwaway repository and uses only `evidence.sh` and itself, both committed.
The stale pre-fix bundle was deleted. Of the shellcheck findings, only SC2016 info notes remain, on intentional
single-quoted jq programs. No gate or TLC run was needed, so no load was added while P4.34 runs.

## Measured effect

- **Wrapper overhead:** about 1 s per command (`evidence.sh X -- true`: 0.97 s wall). Most of it is
  `git diff`/`ls-files` system time. The `summary.json` search over `out/` and `runs/` takes 0.03 s.
- **Expected saving:** this wave cannot measure it yet. It depends on verifiers using the bundle rule instead of
  re-running every check. The dogfood-2 numbers to compare against are 125 verifier runs and 42 fix runs for 76
  implementers. About a third of the 55 failed verdicts were not defects; under the new classes they would not start
  a fix round.

## Assumptions and open issues

- **Fix round 1:**
  - The repeat count that lets a load-only mismatch be classed `env-flake` is 10, the replay-series size used
    elsewhere. The verifier asked for "N, not one".
  - `cwd` is now resolved with `pwd -P`, so a symlinked path such as `/tmp` gives a path relative to the repo.
  - A command whose `--out` names a file, or that writes `summary.json` deeper than depth 4, still gets
    `summaries: []`. §3 point 4 now makes such a gate bundle stale instead of trivially green.
  - Untracked-only changes still give a clean-looking `<head>.json` name, and their content is not hashed. §3 point
    3 catches them through `untracked_paths`, and `validation.md` now says the name reflects tracked changes only.

- **Bundle name:** a dirty run is written as `<head>-dirty-<diff12>.json` rather than `<head>.json`. A dirty run
  therefore never overwrites the clean bundle of the same commit.
- **Shared worktree:** HEAD moves and other agents' files are uncommitted, so the dirty flag alone is too strict. The
  bundle lists `changed_paths` and `untracked_paths`, and `validation.md` §3 says which paths make a bundle stale.
- **Summary search:** without `--out`, a parallel agent's `summary.json` written in the same window can be embedded.
  The paths are recorded, so a verifier can tell. Gates that take `--out` avoid this.
- **Background processes:** a command that leaves a background process holding its stdout keeps `tee` (and the
  wrapper) waiting. Gates already stop their clusters.
- **Links to INF.2 and INF.4–INF.6:** `validation.md` §4 links the reports by id, and states the cache rules from the
  wave's hard rules. Each task adds its one-line pointer when it lands. The `heavy.sh` details (default 2 tokens, no
  token for nested calls) are taken from the INF.3 work in progress and must be checked when INF.3 is committed.
