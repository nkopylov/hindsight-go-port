# INF.1 — Evidence bundles and triage classes

**Result:** done. Evidence bundles let a verifier accept an implementer's run without repeating it. Five verdict
classes keep fix rounds for real defects only.

## Built

- **`scripts/harness/evidence.sh <task-id> -- <command...>`.** It runs the command with output teed. It then writes
  `out/evidence/<task-id>/<head>[-dirty-<diff12>]-<start>-<argv8>[-<n>].json`, schema `evidence/1`. Each run gets
  its own file: `<start>` is the UTC start, `<argv8>` a hash of the argv, and `-<n>` is added on a clash. The file is
  linked in with `ln`, so no run replaces another. It has these fields:
  - `command` (argv) and `cwd`, relative to the repo;
  - `head`, `dirty`, `diff_sha256` (sha256 of `git diff --binary HEAD`), `changed_paths` and `untracked_paths`, all
    at the start;
  - `head_end`, `dirty_end`, `diff_sha256_end`, `changed_paths_end` and `untracked_paths_end`;
  - `start`, `end` (UTC), `duration_s` and `exit_code`;
  - `output_lines` and `output_tail` (the last 200 lines);
  - `summaries`: every `summary.json` newer than the start. The search covers the command's `--out DIR` when it has
    one, else `out/` and `runs/` (depth 4, `out/evidence` excluded, 50 at most). Paths are relative to the repo,
    also for a relative `--out`. A file that is not valid JSON is recorded with `content: null`.

  It prints `evidence: <path>` on stderr. The exit code is the command's, or 2 for a usage error. If the bundle
  cannot be written after a failing command, the command's code is still kept.
- **`scripts/harness/evidence-selftest.sh`.** It runs 20 checks on a throwaway git repository under `runs/`:
  - the exit code passes through: 3, 127 for a missing command, 2 for a usage error or a bad task id;
  - the printed path, the fields, and argv with spaces;
  - the output tail is exactly the last 200 of 250 lines;
  - only new summaries are embedded (an older one and one under `out/evidence` are skipped), and invalid JSON is
    flagged;
  - `--out DIR` limits the search, and a relative `--out` (also one above the cwd) gives repo-relative paths;
  - a dirty run gets its own file with the right name, diff hash and changed paths, and the clean bundle is kept;
  - one failing and three passing runs of the same task and commit leave four files, and three concurrent identical
    runs leave three; no partial file is left;
  - a run that starts clean and edits a tracked file and adds an untracked one shows both in the end-state fields.
- **`docs/process/validation.md`.** It has four sections:
  - the layers, with their tools;
  - the five verdict classes, their evidence, and the rule that only `defect` starts a fix round. `env-flake` needs
    an environmental signature in the failing run. A Go-vs-Python mismatch, or a failure in critical-path or
    concurrency code, stays a `defect` unless the Python-vs-Python control diverged in the same run. Outside
    critical-path and concurrency code, 10 passing repeats under `heavy.sh` also count;
  - the bundle rule for verifiers (one bundle per reported check whose `command` and `cwd` equal the check, a
    failing bundle of the same command and commit classed before a pass counts, bundle made after the commit, end
    state equal to start state, a gate's bundle holds a summary), and when a full re-run is needed;
  - the semaphore (`heavy.sh`, INF.3) and the cache rules shared by INF.2 and INF.4–INF.6.

## Verification

Fix round 2 is commit `a2e21cd7`. The bundle was made after that commit:

```
$ scripts/harness/evidence.sh INF.1 -- scripts/harness/evidence-selftest.sh
ok   exit code passes through
ok   path printed
ok   bundle fields
ok   command argv kept
ok   output tail is the last 200 lines
ok   new summaries only, invalid JSON flagged
ok   --out run exits 0
ok   --out DIR limits the search, paths relative to root
ok   relative --out above the cwd
ok   dirty name
ok   dirty run gets its own file
ok   clean bundle kept
ok   edit during the run shows in the end state
ok   every run kept: later passes do not replace a failure
ok   one file per run
ok   no partial file left
ok   concurrent identical runs keep one file each
ok   missing command
ok   usage error
ok   task id with a path rejected
evidence-selftest: all checks passed
evidence: .../out/evidence/INF.1/a2e21cd718a5017cde23f2a84dc595a3a20362ab-dirty-0465ae0e9e5f-20261211T103320Z-6fa86707.json
```

In the bundle, `command == ["scripts/harness/evidence-selftest.sh"]`, `cwd == "."`, `head == head_end == a2e21cd7`,
`dirty_end == dirty`, `diff_sha256_end == diff_sha256`, no untracked path is new, and `exit_code` is 0. It is the
only bundle of this commit. It is dirty because other agents' uncommitted files were in the shared worktree
(`cmd/hsrun/*.go`, `internal/harness/pgctl/pgctl.go`, `scripts/gate*/*`, `docs/reports/phase-4*`). The self-test
does not read them: it runs in its own throwaway repository and uses only `evidence.sh` and itself, both committed.
The stale bundle of round 1 was deleted. Of the shellcheck findings, only SC2016 info notes remain, on intentional
single-quoted jq programs. No gate or TLC run was needed, so no load was added while P4.34 runs.

## Measured effect

- **Wrapper overhead:** about 1 s per command (`evidence.sh X -- true`: 0.97 s wall). Most of it is
  `git diff`/`ls-files` system time. The `summary.json` search over `out/` and `runs/` takes 0.03 s.
- **Expected saving:** this wave cannot measure it yet. It depends on verifiers using the bundle rule instead of
  re-running every check. The dogfood-2 numbers to compare against are 125 verifier runs and 42 fix runs for 76
  implementers. About a third of the 55 failed verdicts were not defects; under the new classes they would not start
  a fix round.

## Assumptions and open issues

- **Fix round 2:**
  - Bundle names now carry `<start>-<argv8>`, and a clash adds `-<n>`; the old `<head>.json` name is gone. Nothing
    else reads bundle names yet.
  - §3 gets a point 0 (rather than renumbering), so "points 1–4" references stay valid; the stale rule now says
    points 0–4.
  - The 10-repeat `env-flake` exception no longer applies to critical-path and concurrency code: there only a
    diverged Python-vs-Python control counts (the verifier's judgment-call nit, taken because it is the stricter
    reading).
  - A tracked file edited and reverted within one run cannot show in the bundle; `validation.md` now says so.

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
- **Links to INF.2 and INF.4–INF.6:** `validation.md` §4 links INF.3 (committed, `a63035dc`; its default of 2 tokens
  and nested calls without a token match §4) and names the others by id. Each of those tasks adds its link when it
  lands.
