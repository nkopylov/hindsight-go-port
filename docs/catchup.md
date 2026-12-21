# Monthly upstream catch-up

Runbook for following upstream Hindsight after the port (plan phase 6, Appendix A p.5, Appendix B §B.4). The
policy is triage, not full parity: once a month, classify the upstream range and port only what the family
server needs. The user decides on a full sync to a release (Q8).

The pin is the upstream commit the port matches: the `reference` submodule and `prompts/manifest.lock.json`
(`package.version`, now `1.4.0`, tag `v1.4.0`). Every decision goes into `docs/catchup-log.md`.

## 1. Classify the range

Use a separate branch and session, because this is the only step that changes `reference/`:

```sh
git -C reference fetch --tags origin
go run ./tools/upstreamdiff --from v1.4.0 --to <release> --out out/p6/upstream
```

`tools/upstreamdiff` only reads git. It writes `out/p6/upstream/upstream-<from>-<to>.md` (the triage table) and a
`.json` with the same data. It does not move the submodule: run the classification before
`git -C reference checkout <release>`.

- **Exit 1 with "files outside harness/upstream/area-map.yaml"**: upstream added files. Give each one an area
  under `files` in `harness/upstream/area-map.yaml`, or list it under `unmapped` with a reason. Then rerun. The
  report is written either way and lists the files under "Unknown files".
- The area map gives each area its Go packages, whether it is on the familyclaw path (`prod`, from
  `docs/research/17-prod-facts.md`) and its scope: `port`, `d9` (out of scope by D9), `python-only` (Python
  process plumbing) or `client` (the Hermes plugin). The first matching glob wins, so put D9 globs first.
  `go test ./tools/upstreamdiff/...` checks that every server file of the compared releases has an area and that
  every Go package named exists.

What the report flags:

| Flag | Meaning | Source |
|---|---|---|
| `migration` | an alembic revision was added or edited; the "Alembic revisions" table lists new revisions parents first, with the head before and after | `alembic/versions/*.py`, `revision`/`down_revision` |
| `prompt:<id>` | the text the prompt `<id>` was extracted from at the pin is at one end of the change and not at the other | `prompts/manifest.lock.json` source line ranges, read at the pin tag |
| `prompt-module` | a file in the manifest's `check_modules`, or one with function-sourced prompts, changed; it can hold new prompt text that is not in the lock | `prompts/manifest.yaml` |
| `openapi` | `hindsight-docs/static/openapi.json` changed; the "openapi.json" table lists each operation that was added, removed or changed, or that reaches a changed component schema, with its `docs/routes.tsv` status | structural JSON diff |
| `config:<names>` | env names (`ENV_*`) or defaults (`DEFAULT_*`) of `config.py` changed | `config.py` |
| `hermes` | the Hermes plugin changed (`hindsight-integrations/hermes/**`) | — |
| `d9` | the commit touches an out-of-scope area | area map |

Proposals (one per file, and the strongest one per commit):

| Proposal | When |
|---|---|
| port | a file on the prod path; every new or edited alembic revision, including D9 ones ("out of scope (D9), but the schema is required": Go must open the schema Python leaves, and the overlay needs every revision, P6.20); an `openapi.json` operation whose route is `implemented`, `partial`, `flag-off` or `status` |
| defer | in scope but not on the prod path; the Hermes plugin; an operation that is not in `docs/routes.tsv`; a file a commit changed but that is equal at both ends of the range |
| skip | `d9` and `python-only` areas; operations that are `deferred-404` or `gone-410` |

The prompt check compares source lines and is a heuristic. A change outside the locked line ranges, such as a
new prompt string, shows up only as `prompt-module`. The authoritative check is `extract.py --check` in step 3.

## 2. Triage

Copy the commit table into a new `docs/catchup-log.md` section (`## <from>..<to>, <date>`) and add a decision
per commit. A decision can override the proposal, but it must say why. Rules:

- Migrations: always "port" (`internal/db/schema/migrations/<NNNN>_<revision>.sql`, P6.20), or "defer" with the
  consequence written down: Go refuses a database at that head, so Python can be upgraded past it only after the
  overlay exists.
- Prompt changes on the prod path (`retain`, `consolidation`, `prompts`, `llm`): port, or defer with the
  consequence. A prompt change alters what the family server stores.
- `prod: true` fixes: port. In-scope fixes off the prod path: defer, then batch them into a release sync.
- `hermes`: check whether familyclaw updated the plugin (D-R9, the `User-Agent` in the `hsfront` log). If it did,
  compare the routes the new plugin calls with `docs/routes.tsv`.
- `d9` and `python-only`: skip.

## 3. Reference

Only when something is ported:

1. `git -C reference checkout <release>`, and build a venv of the new version with the prod-freeze constraints,
   the same way as phase-0 P0.2.
2. Prompts: with that venv, run `python -I tools/prompts/extract.py --check`. Its failures are the real
   list of prompt changes. If it fails, rerun it without `--check` to write the new `prompts/**` and lock,
   then run `tools/prompts/render_goldens.py` for new goldens, and re-record the affected scenarios with
   `hsreplay --mode replay-or-record` (D13 budget).
3. Run the phase-0 determinism gate (H6) twice on the new reference.

## 4. Port

For each change chosen in step 2: write the Go code and port the upstream tests that cover it, until replay misses
are 0. Mapping rows go into `docs/port-map.tsv`, and accepted mismatches into `docs/deviations.md`.

## 5. Migrations

Each new alembic revision becomes one hand-written file, `internal/db/schema/migrations/<NNNN>_<revision>.sql`
(P6.20, DV6-10), numbered from 0001 without gaps in the order of the chain (the `upstreamdiff` report lists the
revisions parents first). The file is a `text/template` of `ddl.Params`: write `{{.Schema}}.<table>` where the
revision writes `{schema}<table>` (`{{.Dim}}` is the dimension the schema was bootstrapped at). Copy the
revision's PostgreSQL statements verbatim and in order, including steps whose effect a later revision undoes
(a column added and then dropped): the catalog keeps the trace and the dump must match.

- At startup Go takes the migration lock, reads `alembic_version` and applies the files after it. Consecutive
  files share one transaction, as alembic runs them, and each is followed by alembic's `UPDATE alembic_version`.
  A failure rolls them all back. A fresh schema is bootstrapped at `kbtok1a2b3c4` and then takes the whole chain.
  A revision outside the chain is still refused (DV-01, DV-02).
- A revision that uses `CREATE/DROP INDEX CONCURRENTLY` (alembic `autocommit_block`) gets the line
  `-- hs:no-transaction`. Such a file commits the work before it and runs statement by statement in autocommit,
  so it must be safe to run again (`IF [NOT] EXISTS`).
- The bootstrap templates and `ddl.Head` stay at `kbtok1a2b3c4`, the base of the chain. After the chain Go
  verifies the catalog against `internal/db/schema/expected.fingerprint`, which describes the chain head (its
  first line, `# revision <head>`). `base.fingerprint` describes `kbtok1a2b3c4`; Go uses it only for a chain
  whose head is not the embedded one (tests, the 1.2.1 rehearsal). With the reference at the new release:
  - `go run ./tools/schemasnap -head` migrates fresh databases to the reference's head, which must be the last
    file's revision, and writes `testdata/schema/py-*.canon.sql` and `expected.fingerprint`;
  - `go run ./tools/schemasnap` migrates them to `kbtok1a2b3c4` with the new reference's revisions and writes
    the templates and `base.fingerprint`. Run it when the range edits a revision at or below the base.
- An edit to a revision at or below `kbtok1a2b3c4` (already released) gets no overlay file. alembic never runs
  a revision again on a schema past it, so the edit only changes fresh schemas: it goes into the bootstrap
  templates (`tools/schemasnap`), and schemas that ran the old text stay as they are. If upstream adds a repair
  for them, that is a new revision and gets its file. Write the decision into the catch-up log
  (`c9a1b2d3e4f5` in v1.3.0..v1.3.3 is the first case).
- Checks: the overlay rehearsal for the new range, `go run ./tools/schemagate -rehearse-overlay FROM..TO`. Its
  directory `testdata/schema/rehearsal-<FROM>/` holds the FROM snapshot and, for a range that is not the
  embedded chain, the files in `migrations/` (as `rehearsal-1.2.1/`); without `migrations/` it rehearses the
  embedded chain (`rehearsal-1.3.0/`). It migrates a database with the old reference, applies the files, and
  compares the canonical dump with a database the new reference migrated, both dumped by the same
  `pg_dump`. Then run the G1.3 matrix against Python of the new version. Python must start on the database Go
  migrated with 0 `Running upgrade`.

After the first migration Go accepts, Python 1.3.0 can no longer be the rollback target (phase-6 Appendix A p.10,
DV6-10). Since v1.3.0..v1.3.3 the rollback is the pre-deploy dump plus the previous Go release (D-3).

## 6. Gates

Run `make gate-p1-cloud`, `scripts/gate/phase2-mock.sh`, `scripts/gate/phase2-replay.sh`, `scripts/p3/gate.sh`,
`scripts/gates/phase4.sh`, `scripts/gates/phase5.sh` and the hybrid gate `scripts/gate/hybrid.sh` (G6.D1), all
through `scripts/harness/evidence.sh` (docs/process/validation.md). If the change touches the LLM path, also
run the live smoke `scripts/gate/hybrid-live.sh` (G6.D2) under the spend cap.

## 7. Rollout

The coordinator rolls out with `deploy/familyclaw/install.sh` and checks it by G6.D3. If Python is still
installed, upgrade its rollback venv to the same upstream version first (pip with the freeze constraints).

## 8. Log

In `docs/catchup-log.md`, record what was ported, skipped and deferred, the agent-days spent, and the new
deviation rows.
