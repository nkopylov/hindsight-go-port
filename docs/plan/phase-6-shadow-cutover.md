# Phase 6 — Shadow on familyclaw, cutover, rollback, upstream catch-up

Status: plan (planner's draft, 2026-12-03). Inputs: inputs/estimate-brief.md, inputs/planning-defaults.md (D1–D12), inputs/research-digest.md, notes
docs/research/01–17, the plans of phases 0–3 (docs/plan/phase-0…3-*.md).

**Revision D14 (2026-12-09): the shadow is dropped; it is replaced by synthetic parallel runs and dogfooding on familyclaw.**
The current plan of the phase is §0. Sections §1–§9 and the appendices below are the previous revision; the dropped parts are marked "dropped
D14" and kept for history and for links from other files.

## 0. Revision D14: dogfood instead of shadow

### 0.1 Decision and reasons

The user on 2026-12-09: "Go ahead. It's a home assistant, let's dogfood it all the way? And keep improving and updating it
there in parallel… My prod traffic is next to nothing, I'm not sure prod shadowing in particular will be useful here.
Synthetic data and synthetic parallel runs — yes. Prod — there are two requests a week there".

The prod facts confirm this (§1, 17 F6): 66 recalls a week (almost all of them empty cron prompts), 0 reflects,
8 retain operations of all time. The ≥ 14-day shadow rested on synthetic data, a Python twin, `tee`, calibration and
a judge (P6.4–P6.8, P6.11, the P6.14 observation ≈ 12 agent-days), not on prod. Code quality is checked by the exact gates
of the phases: under `hsreplay`/`hsfakellm` (D13) they are stricter than the shadow's statistical thresholds. What remains is the question of whether Go works in
the real environment. The family assistant itself answers it, if Go serves it right now.

Decision D14:
1. **Synthetic parallel runs on every wave.** These are the exact phase gates (Python against Go on the same
   input) plus the new hybrid parity gate G6.D1 (DF.4).
2. **Dogfood on familyclaw in the §0.2 hybrid topology with a release train.** Merged wave → gates green →
   rollout → more routes and task types move from Python to Go.
3. **Removing Python.** When phases 4–5 are ported and the fallback log for 14 days in a row contains no requests
   served by Python (G6.D4).

What phase 6 keeps: the rollout kit (now DF.3), backups and the backup/restore drill, one-command rollback,
monitoring and the daily report, handover (now a mixed fleet), offline quality P6.15, catch-up P6.19–P6.20.

### 0.2 Hybrid topology on familyclaw

```
Hermes 1.2.4 ──► hsfront 127.0.0.1:8888 ──► Go hindsight-api 127.0.0.1:8890 ──────────────┐
  (api_url unchanged)    │  Go answered 501 (route not ported, DV-15)                     │ pgx pool
                         └─► the same buffered request ──► Python 1.3.0 127.0.0.1:8889    │
                                                                │ starts pg0              ▼
                                                                └──────────► pg0 "hindsight" 127.0.0.1:5432
LLM and embeddings for both: OpenRouter, openai/gpt-6-luna and text-embedding-3-small
```

Rules:
- **`hsfront`** (DF.2) buffers the body and forwards the request to Go. If Go answered 501, the same request byte for byte
  (method, path, query, body, headers except hop-by-hop) is repeated to Python, and the client gets Python's response.
  Any other Go response is returned as is. The retry is safe because the router returns 501 before binding,
  authentication and the handler (H1-05, DV-15), i.e. before any side effect. DF.2 checks this against the router
  code and pins it with a test. Log (JSONL, without bodies): time, method, route template, Go status, who served it
  (`go`/`python`), latencies. The daily report and G6.D4 work off this log.
- **Go** connects to pg0 at `postgresql://hindsight:hindsight@127.0.0.1:5432/hindsight` and does not manage pg0.
  The Go worker is on and takes only the task types Go executes. The list is derived from
  `internal/worker/execute.go`, not set by hand; as of 2026-12-09 it is `batch_retain` and `graph_maintenance`.
  Go's worker id differs from the hostname, so that recovery at the start of each side touches only its own rows
  (07 §5, F6).
- **Python 1.3.0** runs from the same frozen venv (question 34), only the port changes (`:8889`). The worker
  is on, worker id — hostname. Python starts pg0, serves the fallback routes and executes consolidation and
  all types Go does not take. Python can take `batch_retain` too: this is a mixed fleet on `SKIP LOCKED`, the rows
  are the same.
- **Prod config** is the same for both: `ENABLE_RERANKING=false`, `ENABLE_TEXT_SEARCH=false`,
  `QUERY_ANALYZER_LANGUAGES=en,ru,de`, auto consolidation on (the default). Hermes does recall with
  `types: observation,world` against the `family` bank.
- **Dogfood-only features** (`hsfront`, the Go route allowlist) are off by default: the gates of phases 0–5 run
  unchanged.
- **Memory:** Python ≈ 459 MB, pg0 ≈ 230 MB, free ≈ 2.0 GB of 3.8 GB (17 F10). Go with the P6.1 limit
  (VmHWM ≤ 256 MB) and `hsfront` fit; Go's `MemoryMax` is set by DF.3.

### 0.3 Status of the previous revision's tasks

| Task | Was, agent-days | D14 | Replaced by or what changes |
|---|---|---|---|
| P6.0 preflight check | 0.75 | kept | input of DF.3 (prod env, permissions, pg0, `.env`) |
| P6.1 Go memory | 1 | kept | limits for the DF.3 unit; in prod, RSS in the daily report |
| P6.2 handover | 2.5 | kept, rethought | not in turns but a mixed fleet at the same time; H1–H8 are mandatory before Go takes a new task type (together with phase-4 P4.31) |
| P6.3 `hindsight-admin` in Go | 2 | kept | needed for removing Python; until then the Python CLI from the venv works |
| P6.4 `hsshadow proxy` | 2 | **dropped** | `hsfront` (DF.2): no mirror, queues, `hold` or operation polling |
| P6.5 `tee` mode | 1 | **dropped** | there are no live parallel runs; synthetic data runs under replay/fake (D13) |
| P6.6 synthetic driver | 1 | **dropped** | a Hermes-shaped session inside G6.D1 (DF.4) |
| P6.7 `hsshadow report` | 1.75 | **dropped** | exact dump comparison in G6.D1; the daily report in DF.3 |
| P6.8 reflect judge | 1 | **dropped** | reflect quality — the exact gates of phase 5 (5A) and P6.15; question 33 dropped |
| P6.9 nightly invariants and backup | 1 | kept | the `pg_dump` timer moves to DF.3 (before the first rollout); prod invariants — here |
| P6.10 shadow kit | 1.75 | **dropped** | DF.3: three hybrid services instead of seven shadow units |
| P6.11 calibration | 1.75 | **dropped** | there are no shadow thresholds |
| P6.12 rehearsal on the Mac | 1.75 | cut to 1 | backup/restore and rollback drill on a familyclaw copy: `rollback.sh`, `pg_restore`, `backup-xcompat --source familyclaw-copy` |
| P6.13 bringing up the shadow | 0.5 | **dropped** | DF.5 — the first rollout |
| P6.14 14-day observation | 3.5 + 4 reserve | observation **dropped**, reserve of 4 kept | reserve — for the fixes dogfood and G6.D1 will find |
| P6.15 offline quality | 2.75 | kept | synthetic, unchanged |
| P6.16 cutover decision | 0.5 | rethought | the decision to remove Python: G6.D4 and a regression of the exact gates on the commit of the deployed binary |
| P6.17 cutover | 0.75 | rethought | removing Python: pg0 ownership (question 10: Go via `PG0_EXECUTABLE` or a systemd unit), stopping and disabling Python, `hsfront` is removed or stays transparent |
| P6.18 reverse shadow | 1 | rethought | 7 days of observation after removal via the daily report; the rollback window — question Q5 |
| P6.19–P6.20 catch-up | 2.5 | kept | unchanged |

### 0.4 DF wave and release train

The numbers DF.1–DF.5 are this edit's plan. If the wave coordinator gave the tasks other numbers, the coordinator's numbers are correct.
Reports are written to `docs/reports/dogfood/<id>.md`, deviation rows with id `DF-DV-n`.

| Id | What | Check (short) | Agent-days |
|---|---|---|---|
| DF.0 | this plan edit | — | 0.25 |
| DF.1 | after retain, Go queues consolidation the same way Python does: with the bank's `enable_observations` and `enable_auto_consolidation`, next to the already ported queuing of `graph_maintenance` (P2.32), with the same payload and row order. The Go worker stops taking consolidation and other unported types (right now it takes them and fails with `NotPortedError`) | exact phase-2 gates with auto consolidation: `async_operations` rows = Python; the test "Go does not take an unported type, Python executes it" | 1 |
| DF.2 | `hsfront`: buffer, retry on 501, log without bodies; a Go route allowlist (off by default) | the response to the client is byte-equal to the response of the side that served it; the retry is byte-equal to the original request; 501 before side effects — a test against the router | 1 |
| DF.3 | rollout kit `deploy/familyclaw/`: Go and `hsfront` units, a Python port overlay, `install.sh` (cross-build, `--dry-run`), daily `pg_dump -Fc` with `pg_restore --list` (14 days) and a dump before every rollout, `status.sh --expect hybrid`, the daily report, one-command `rollback.sh` | `shellcheck`, `systemd-analyze verify`, a run in a container with a fake `systemctl` (`install` → `status` → `rollback`) | 1.75 |
| DF.4 | hybrid parity gate G6.D1 on every wave; budgeted live smoke test G6.D2; a run on a familyclaw copy (`scripts/gate/familyclaw-copy.sh`, read-only, MAC-ONLY) | §0.6 | 1.5 |
| DF.5 | the first rollout on familyclaw (coordinator): backup → `install.sh` → smoke test → dogfood | G6.D3 | 0.5 |
| train | rollout of every following wave: G2-full, M3b, G4-prod, G4-full, 5A, 5B/5C (≈ 6 × 0.25) | G6.D1 + the wave's gates + G6.D3 | 1.5 |

The train. Every merged wave passes its phase gates and G6.D1, then rolls out per G6.D3. A route moves to
Go on its own once it has a handler: there is no 501 any more, and the fallback does not fire. A task type moves when
it gets into the list of executed types in `execute.go`. For consolidation (phase 4), P6.2 and P4.31 (mixed
fleet) are needed first. Partial rollback of a route — the DF.2 allowlist; of a task type — rolling back the rollout.

Phase 6 effort summary:
- kept and rethought — 19.75 agent-days (table §0.3);
- dropped — 14.25: P6.4 2, P6.5 1, P6.6 1, P6.7 1.75, P6.8 1, P6.10 1.75, P6.11 1.75, P6.13 0.5, the P6.14 observation
  3.5;
- the P6.12 cut — 0.75;
- new — 7.5 (DF.0–DF.5 — 6, train — 1.5).

Phase 6 is now ≈ 27.25 agent-days instead of 34.75 ≈ 35, savings ≈ 7.5. Size: Go ≈ 1.1k in the server and ≈ 2.4k in
tools instead of 4.2k (minus the proxy, the driver, the comparison and `tee`; plus `hsfront` and G6.D1), ≈ 1.75k of tests instead of
2.45k, ≈ 1.0k of sh/SQL/Py instead of 1.7k (minus the judge and the shadow units). The money for shadow synthetic data, calibration and
the Gemini judge also falls away. The calendar until Python is removed is not shorter: the 14-day window comes after phase 5, not in parallel with it
(README §1). The main gain — Go serves the family from DF.5, not from P6.17.

### 0.5 Dependencies

```
G2-prod + M3a ─► DF.1 ─┬─► DF.4 ─┬─► DF.5 ─► train (G2-full, M3b, G4-prod*, G4-full, 5A, 5B/5C) ─► P6.16 ─► P6.17 ─► P6.18
                 DF.2 ─┘         │             * consolidation in Go — only after P6.2 + P4.31
        P6.0 ─► DF.3 ────────────┘
P6.9, P6.1, P6.3, P6.12, P6.15, P6.19─P6.20 — in parallel with the train, all before P6.16
```

Critical path to the first rollout: (DF.1 ∥ DF.2) → DF.4 → DF.5 ≈ 1 + 1.5 + 0.5 ≈ 3 agent-days; DF.3 (1.75) runs
in parallel. With three sessions this is ≈ 1 week.

### 0.6 Gates in revision D14

In force: G6.1 (tools, without the dropped ones), G6.2, G6.3, G6.4 (only the load part of P6.1), G6.5 (as the P6.12
drill), G6.9, G6.12. Dropped: G6.6, G6.7, G6.8, G6.10, G6.11. New:

| Id | When | Green if |
|---|---|---|
| **G6.D1** hybrid parity (DF.4) | every wave, CLOUD-OK; plus a run on a familyclaw copy (MAC-ONLY) | A Hermes 1.2.4-shaped session (async append-retain, operation polling, recall `observation,world`, reflect, at least one call to a not-yet-ported route) goes through `hsfront` into the hybrid (Go and Python, both workers, one DB) and separately into Python alone, under `hsfakellm`/`hsreplay`. Required: the `hsdump` of both results are equal up to the `docs/deviations.md` rows; responses are equal under `httpdiff` normalization; the number of fallback hits = the number of calls to routes with status `stub-501` in `docs/routes.tsv`; 0 `failed` operations; the Go worker took only types from the `execute.go` list. Plus `scripts/gate/phase2-mock.sh --only` on 5 scenarios unchanged (dogfood features are off by default) |
| **G6.D2** live smoke test (DF.4) | once in DF.4 and in every wave that changes the LLM path | Go with real `gpt-6-luna` and `text-embedding-3-small` via `hsreplay --budget-usd 12.90` on the shared spend ledger: retain → `completed`, recall non-empty, consolidation (Python) creates observations, 0 LLM response parse errors. The key lives only in the `hsreplay` wrapper |
| **G6.D3** rollout | DF.5 and every train rollout | The pre-rollout dump is readable by `pg_restore --list`; `status.sh --expect hybrid` = 0 (services active, `/v1/version` via `:8888` = 200, Go sees the DB); a canary retain in `hs-canary` → `completed`, the bank is deleted after the queue is empty; prod invariants = 0; `rollback.sh --dry-run` = 0 |
| **G6.D4** removing Python (P6.16) | once | Phases 4–5 are ported: `docs/routes.tsv` has 0 `stub-501` routes within D9 scope, the Go worker has no unported types. The `hsfront` log for 14 days in a row contains 0 requests served by Python. A regression of the exact gates on the commit of the deployed binary is green (P6.16). P6.2, P6.3, P6.15 are green. With two sessions a week the window by itself is weak, so the first item decides and the window confirms it |

### 0.7 D14 risks

| # | Risk | Protection |
|---|---|---|
| D-R1 | a Go bug corrupts the family's memory | daily `pg_dump -Fc` (14 days) and a dump before every rollout, both checked with `pg_restore --list`; one-command rollback `rollback.sh`: Python back on `:8888`, Go and `hsfront` stopped, Go's `processing` rows are released by Python's `hindsight-admin decommission-worker <go-id>`; Go's rows are identical to Python's (G2-prod, M3a, G6.D1), so Python can take over the work at any moment; the extreme case — `pg_restore --clean` from the last dump (≤ 1 day is lost, Hermes resends only the current session) |
| D-R2 | Python and Go at the same time on one DB (previously forbidden, A.6; 03 §4; 07 F6) | different worker ids; Go takes only the types it executes; P6.2 and P4.31 before Go takes consolidation; Python's bank config caches live until TTL after a config write through Go — bank config changes in dogfood are made through Python or with a restart |
| D-R3 | pg0 belongs to Python: restarting Python stops pg0 (03 §4) | the Go pool reconnects; the Go unit is ordered after Python (DF.3); connection errors are visible in the daily report |
| D-R4 | `hsfront` is a new point of failure in the Hermes path | no logic except the retry on 501; `Restart=always`; `rollback.sh` takes it out of the path |
| D-R5 | the retry on 501 doubles a side effect | the router returns 501 before binding and authentication (H1-05); DF.2 pins this with a test; the body is buffered, the retry is byte-exact |
| D-R6 | retain through Go without consolidation: Hermes reads `observation,world`, new observations do not appear | DF.1 is mandatory before DF.5 |
| D-R7 | Go has never talked to a real LLM | G6.D2 before DF.5 |
| D-R8 | little traffic, dogfood finds little | the main signal is synthetic data (exact gates, G6.D1); the user uses the assistant deliberately |
| D-R9 | Hermes plugin auto-update (R7) | `User-Agent` in the `hsfront` log; a change stops the train and raises question Q7 |
| D-R10 | changing the Python port (`:8888` → `:8889`) is a prod config change | only the unit overlay changes, the venv is not touched; `rollback.sh` restores the port |

### 0.8 Expected deviations (the DF tasks write the rows)

- *Operations, DF.2:* Hermes talks to `hsfront`, not directly to the server; on 501 the request is repeated to Python.
- *Operations, DF.3:* two workers on one DB; Go's worker id ≠ hostname. This replaces DV6-07.
- *Server, DF.1:* the Go worker takes a subset of task types, and Python takes all of them.
- *Operations, DF.3:* Go does not manage pg0, Python starts it. This replaces DV6-11 until P6.17.

DV6-01…DV6-05, DV6-14, DV6-15 are dropped together with the shadow.

### 0.9 How to read the rest of the file

§1.3, §3 (shadow rows), the tasks with status "dropped" in §0.3, §5.1, G6.6–G6.8, G6.10–G6.11, the DV6 rows above, risks
R1, R4, R10, R11, R13, R16, questions Q1, Q2 (the shadow part), Q4 and Appendix B §B.1–B.2 describe the dropped shadow. B.3
(rollback) is replaced by `rollback.sh` (§0.7 D-R1), B.4 (catch-up) is in force. The §9 starter prompt is in force with a correction: part B
is the DF wave and the train, not the shadow.

## 1. Goal and scope of the phase

Goal: prove on the real machine (familyclaw: 4 GB RAM, systemd, pg0 PG 18.7 / pgvector 0.8.7; 17 §1–§5) that
the Go server can replace hindsight-api-slim 1.3.0 for the Hermes plugin 1.2.4 without a loss of quality; switch
the plugin to Go; keep Python ready for rollback; start the monthly upstream catch-up cycle.

The key facts that define the shape of the phase:

* There is almost no organic traffic: 66 recalls a week (after the first day 3–5 a day, these are cron prompts with
  an **empty** result because of `semantic_min_similarity=0.3`), **0 reflects** of all time, the last retain
  2026-11-28, 8 retain operations in total (17 F6, §3.6, §6). A shadow "on the traffic mirror only" over 1–2 weeks will not give
  a sample for the top-10 threshold. So shadow = mirror of organic traffic (compatibility) **plus** synthetic load in
  Hermes shape against two shadow servers (quality).
* Prod-Python and Go with different DBs diverge for two reasons: a live LLM at non-zero temperature and different
  processing moments. Comparing Go with prod-Python directly is pointless; we compare Go with a **Python twin**
  (same venv, same snapshot, same input), and calibrate the twin's divergence from itself (P6.11).
* Go and Python must not run **at the same time** on one DB (03 §4; worker id collision via hostname, 07 F6),
  but must work **in turns** on one DB: cutover and rollback (13 §5.2 — the upgrade_tests template; 03 §11
  item 2). This is checked before prod (P6.2).
* Prod-Python takes 459 MB RSS, pg0 ≈ 230 MB, free ≈ 2.0 GB of 3.8 GB (17 F10, §5). A shadow on the same
  machine fits, but with memory limits and a kill switch.
* Nobody reads `/metrics`, there is no request log (17 F7): the shadow writes its own log through the proxy.

### 1.1 In scope

1. Preflight check: the prod env (11 variables, 17 §1) is accepted by Go without edits (`RERANKER_PROVIDER=flashrank`
   with the reranker off, `EMBEDDINGS_PROVIDER=openrouter`, `HF_HOME`), the architecture and versions on familyclaw
   have not changed (17 §2), the plugin is still 1.2.4 (15 §6).
2. Measuring Go memory (RSS, VmHWM, leaks) under a Hermes-shaped load; choosing `GOMEMLIMIT` and `MemoryMax`.
3. The handover suite: Python → Go and Go → Python on one DB for all operation types of
   the prod path (07 §1–§5, §3.6–§3.7; 12 §11 item 7), including a crash with `processing` rows.
4. `admin backup` / `restore` / `decommission-worker(s)` / `worker-status` in Go and cross-compatibility of
   backups in 4 directions (12 §8.1, §8.2, §11 item 5).
5. A mirroring proxy `cmd/hsshadow` in front of prod-Python (15 §6, §7; 17 F7) and a `tee` mode in `hsreplay`
   (a shared LLM cache for the twin and Go; 14 §7.3–§7.5).
6. A synthetic driver shaped like Hermes 1.2.4 (retain/recall/reflect bodies from 15 §6, 17 F5), comparison and
   a report with gates (`hsshadow report`), a pairwise LLM judge for reflect (06 §11 item 6, R2; 13 §4.2).
7. Nightly read-only invariants on prod and on the shadow DBs (07 §12; 03 §11 item 10; 17 §3.7, F4, F9) and a nightly
   `pg_dump` of prod (03 §12: `fsync=off`, no backups).
8. The deployment kit: systemd units, env overlays, scripts `shadow-up/down`, `cutover`, `rollback`,
   `status`, a kill switch; a rehearsal on the Mac on a familyclaw copy.
9. Calibration of Python-vs-Python thresholds in shadow mode (`tee`) and judge control.
10. Shadow on familyclaw ≥ 14 days, gates, cutover, 7 days of reverse shadow, closing.
11. Offline quality: BEIR SciFact, 19 recall cases, AMB LoCoMo/LongMemEval, judged evals (13 §4.1–§4.3)
    against the phase-0 baselines (phase-0 G0.12).
12. The upstream catch-up kit: a diff classifier, a mechanism of hand-written SQL migrations on top of the 1.3.0 snapshot
    with a check of equality with the dump of Python of the same version (03 §9), a runbook, a rehearsal on a real diff.

### 1.2 Out of scope

* New server features. Mismatches found by the shadow are fixed in the code of phases 1–5 (time reserve — P6.14), but
  the scope of those phases is not planned here.
* `reembed`, transfer (bank export/import), knowledge banks, attachments (D9; 12 §7–§9). Exception: if
  Go cannot do `/transfer/import` by the start of the phase, SciFact is seeded through Python on the shared DB (13 §4.1).
* Changing the Python prod config (D7, analyzer languages) — only by the user's decision (§8, Q3).
* Porting `/transfer/import`. Without it the judged `reflect` eval (banks are loaded by import) is excluded from gate G6.9
  (DV6-13); reflect quality is covered by G6.8.
* Moving Hermes to plugin 2.0.0 (released 2026-11-26, `integrations/hermes/v2.0.0`): its surface has not been
  researched (06 §12 open questions). The shadow and the cutover are for 1.2.4.
* The monthly catch-up cycle itself after the phase is closed — that is operations; the phase delivers the tools, the runbook and
  one rehearsal.

### 1.3 Shadow topology (decision on "how to duplicate traffic") — dropped D14

Replaced by the §0.2 hybrid topology.

Chosen: an **HTTP proxy with mirroring**, not a plugin change:

* The plugin is upstream code in the Hermes environment; it updates independently (2.0.0 is already out), it has its own retries,
  version probe and cache (15 §6 rows 1–2): a double call from inside the plugin would have to be maintained as a fork.
* The proxy changes one line of the Hermes config (`api_url` in `~/.hermes/hindsight/config.json`, 17 §2) and does not
  touch prod-Python. Rolling back the shadow — restore the line.
* The same proxy becomes the "switch" at cutover: its main address `127.0.0.1:8888` is first taken by
  Python, after the cutover by Go; Hermes is not touched at cutover.

```
Hermes 1.2.4 ──► hsshadow :8890 ──(synchronous, response returned to Hermes)──► primary :8888 (prod-Python → later Go)
                     │                                                    └─ pg0 "hindsight" :5432 (prod DB)
                     ├─(asynchronous, mirror)──► hindsight-go-shadow :8891 ─┐
                     └─(asynchronous, mirror)──► hindsight-py-twin   :8892 ─┴─ pg0 "hindsight-shadow" :5433
                                                                             DBs hs_go and hs_py (snapshot T0)
hsshadow drive (timer) ──► :8891 and :8892 at the same time (synthetic, bank shadow-synth and a copy of family)
:8891 and :8892 ──LLM/embeddings──► hsreplay --mode tee :8893 ──► OpenRouter   (prod-Python goes direct)
```

Mirror rules (from 15 §6 "Shadow design consequences", with the phase-1 correction about `/v1/version`):

| Hermes route (15 §6) | Primary | Mirror to Go and the twin | Comparison |
|---|---|---|---|
| `GET /v1/version` (→ `/version`, `/api/version`) | yes | once an hour, as a separate probe | status and body (except the build version) |
| `POST …/banks/{b}/memories` (retain, async, `operation_id`, `update_mode=append`) | yes | yes, with the same body (and the same `operation_id`, if present); per-bank order is preserved | status, response keys; then the final operation status and the `result_metadata` keys (without `document_id`/`document_ids`) |
| `GET …/operations/{id}` | yes | no (the proxy itself polls the shadow servers until a terminal status) | terminal status, `error_message IS NULL` |
| `POST …/operations/{id}/retry` | yes | **no** (on the shadow servers the operation may not have failed) | — |
| `POST …/memories/recall` | yes | yes, after bank synchronization (below) | top-10 `results[].text`/`type` (§5 G6.7) |
| `POST …/reflect` | yes | yes, after bank synchronization (below) | judge (§5 G6.8) |
| other (setup wizard: export/import) | yes | no | — |

Two clarifications to 15 §6:

* **Bank synchronization before recall/reflect.** Hermes waits for its retains to finish only on the primary (15 §6
  row 4). Before sending a recall/reflect to a target, the proxy waits until all earlier mirrored retains
  of this bank on **this** target are terminal (limit 120 s). On timeout the pair is marked `unsynced`;
  it goes into the log, but not into R1 (G6.7) and G6.8; the `unsynced` share is report metric M1.
* **Tool-retain without `operation_id` and `document_id`** (15 §6 row 3): each server issues its own ids. The proxy
  polls each target by the `operation_id` from **its** response; `document_id`/`document_ids` and operation ids are not part of the
  comparison keys.

Why the twin, not prod-Python, is the comparison reference: (1) synthetic data cannot be poured into the prod bank `family`;
(2) prod-Python and Go get different live LLM answers; (3) prod-Python works with all ~205 dateparser locales,
and Go with en/ru/de (D7; 17 F2): the twin runs with the same setting as Go. The D7 effect for Q3
is measured not by the shadow (the prod-Python and twin DBs diverge), but on one snapshot: phase 3's `out/p3/d7-impact.json` plus
the P6.11 item 5 run. The prod-Python ↔ twin difference on organic traffic (M9) is report-only.

The twin and the calibration's `py-a`/`py-b` (P6.11) are **unpatched** prod-Python: without the D5 reference patches (RP-1 `PYTHONHASHSEED`,
RP-3, chunk commit order), `PYTHONHASHSEED` not set, as in prod (row DV6-14). Go is deterministic by
itself; Python's noise in the order of equals enters both the calibration and the comparison equally.

Why `tee`: the twin and Go talk to the LLM through a shared `hsreplay` in "record the first, serve the second" mode.
If Go's prompt is byte-equal to the twin's prompt, Go gets the same LLM answer, and their DBs diverge only because of
real code differences and processing order. The key hit rate is itself a prompt-parity metric
(14 §7.6 gives the diff of the nearest record for every miss).

## 2. Preconditions

The phase is split into part **A** (preparation, almost all CLOUD-OK), **B** (shadow and cutover, MAC-ONLY) and **C**
(catch-up, CLOUD-OK). A and C start as soon as there is a phase-1 Go binary; B — by the milestones below.

| What | From | Needed for |
|---|---|---|
| The phase-0 harness: `hsreplay`, `hsdump`, `hsrun`, `hsrun invariants` + `harness/sql/invariants/*.sql`, the reference venv from the prod freeze, the corpus (synthetic, LoCoMo, `corpus/private/**`, `corpus/private/queries.yaml`) | phase-0 P0.3–P0.15 | all tasks |
| Python baselines: `prodmode-recall-variance.json` (P0.23), `prodmode-e2e-variance.json` (P0.24), `scifact.json`, `recall-cases.json` (P0.25), `amb-*.json` (P0.26) | phase-0 G0.12 | P6.11, P6.15, gates G6.7, G6.9 |
| Phase 1 closed, incl. G1.3 (schema rollback), G1.4 (familyclaw opens as is), `/version` and `/v1/version` | phase-1 §5 | P6.0, P6.2 |
| `httpdiff`, `splitproxy` | phase-1 P1.19, P1.32 | P6.4 (response normalization), P6.7 |
| Phase 2 — sub-gate **G2-prod** (retain concise, async, append, minimal worker, `graph_maintenance`) | phase-2 §5 | shadow start (P6.13) |
| Phase 3 — milestone **M3a** (prod-path recall exact on one DB, Hermes body byte for byte) | phase-3 §5.2 | shadow start |
| Phase 4 — sub-gate **G4-prod** (consolidation, queue, retries/defer/recovery after a crash, retention, TLC `QueueTLA`; `scripts/gates/phase4.sh --prod`) and task **P4.2** (fault injection `faults.yaml`, `hold` barriers) | phase-4 §5, P4.2 | shadow start; P6.2 (P4.2) |
| Phase 5 — milestone **5A** (prod-path reflect; `scripts/gates/phase5a.sh`) | phase-5 §1 (milestone table), P5.15/P5.15m | shadow start |
| Phase 5 in full (MCP, mental models, pages) | phase-5 plan | **only** the cutover, if the answer to Q6 is "MCP is used" |
| SSH access to familyclaw (1Password agent, the `$SSH`/`$PSQL` prefixes from 17), OpenRouter keys (separate, Q2) and Gemini (judge) | user | MAC-ONLY tasks |

**Dropped D14:** there is no shadow; the first rollout comes after G2-prod + M3a and the DF wave (§0.5). Previous text:
**Condition for opening the shadow (the only place where it is defined):** G2-prod + M3a + G4-prod + 5A. Appendix A item 1
of phase 4 requires the full G3; the mismatch is resolved this way: phase 6 requires M3a, and the fact that track C of phase 4 (consolidation)
starts only after G3 (phase-4 R3) is an internal rule of phase 4 that G4-prod already accounts for. P6.0 checks the
list against the phase reports and fixes this section before part B starts.

## 3. Go packages and line estimate

| Package / directory | Purpose | Design source | Go, lines | Go tests, lines |
|---|---|---|---|---|
| `cmd/hsshadow` + `internal/shadow/proxy` | reverse proxy: synchronous forwarding to the primary without changing bytes, mirroring per the §1.3 table, a per-target queue with per-bank order, polling operations on the shadow servers, bank synchronization before recall/reflect, `hold` mode, JSONL log (bodies, statuses, UA, latencies), `/healthz`, queue limits | 15 §6, §7 (`cmd/shadowproxy` 400/150); 17 F7 | 950 | 450 |
| `internal/shadow/drive` (`hsshadow drive`) | Hermes-shaped synthetic load: sessions from the corpus → retain (JSON array of messages, string `metadata`, `observation_scopes:"shared"`, `update_mode:"append"`, `timestamp` with `+01:00`), recall (body 15 §6 row 6), reflect; schedule; sending to both shadow servers at the same time | 15 §6; 17 F5, §3.5 | 450 | 150 |
| `internal/shadow/compare` + `gates` (`hsshadow report`) | metrics M1–M9 (§5), top-10 overlap, "retained since the snapshot" strata, bootstrap intervals, power calculation, windows from rollouts and `resolved.yaml`, gate evaluation per `harness/shadow/gates.yaml`, a report without private text | 14 §9 "Production mode"; phase-0 §5 (threshold formula) | 900 | 400 |
| `internal/harness/replay` (extension) | `tee` mode: singleflight per key, a per-client occurrence counter (by the API key header), a time mask in the key, a hit log per scope | 14 §7.3, §7.5 | 250 | 150 |
| `tools/hsload` | Hermes-shaped load + a sampler of `/proc/<pid>/status` (VmRSS, VmHWM) + `pprof` capture | 17 §5 (measurement method) | 300 | 50 |
| `tools/hshandover` | Python↔Go handover scenarios on one DB in exact mode, recording a Python→Python reference with the same stop, comparison | 07 §5, §15 items 5–6; 13 §5.2; 12 §11 item 7; phase-4 P4.2 | 700 | 300 |
| `internal/admin` + subcommands `hindsight-api admin …` | `backup`/`restore` (manifest v2, binary COPY, dropping extra columns, syncing identity sequences), `decommission-worker(s)`, `worker-status` | 12 §8.1, §8.2 | 750 | 450 |
| `internal/db/schema` (extension) | applying hand-written SQL migrations on top of the 1.3.0 snapshot: revision list, expected head, applying under the same advisory lock | 03 §5, §9; D8 | 300 | 250 |
| `tools/upstreamdiff` | classifying the upstream diff by area and Go package; flags "prompt", "migration", "openapi", "config", "Hermes plugin" | 03 §9; 09 §7 (prompt lock) | 450 | 150 |
| `hsrun invariants` (extension) | `--prod` mode: read-only, JSON, exit codes, the prod set (self-links, 3 per-bank indexes per bank), the `always`/`quiescent` sets | 07 §12; 03 §11 item 10; 17 §3.7, F4 | 180 (+120 SQL) | 100 |
| server: `HINDSIGHT_GO_PPROF_ADDR` | `net/http/pprof` on a separate loopback port, off by default | — | 60 | — |
| **Total Go** | | | **≈5 300** | **≈2 450** |

Of this, ≈1.1k lines go into the server binary (`internal/admin`, migration overlay, pprof); the rest are
tools. Non-Go: `tools/judge/pairwise.py` ~350 lines of Python, `scripts/p6/seed-then-recall.py` ~250,
`deploy/familyclaw/**` (systemd units, env overlays, scripts, `install-root.sh`) ~1 000 lines, SQL ~120,
`harness/shadow/*.yaml`.

### 3.1 Re-estimate of effort and size

The source document: "6 shadow on familyclaw (1–2 wk)", no line count given. Per the notes this is underestimated:

* 1–2 weeks is only the wall-clock time of the shadow. For it to prove anything, it needs synthetic data and a twin
  (17 F6: organic traffic is empty and rare; 0 reflects), threshold calibration specifically for shadow mode (the phase-0 threshold from
  P0.23 was captured on one DB and does not apply to diverged DBs, see Appendix A item 2), a cutover and rollback rehearsal
  on a copy (17 §1: pg0 is started by the Python wrapper and stops together with it, 03 §4), the handover suite
  (07 F5, F6; 12 §11 item 7), backups (03 §12).
* The proxy is estimated in 15 §7 at 400/150 lines; with the log, per-bank order, operation polling, bank synchronization,
  `hold` mode and the kill switch — ≈950/450.
* Backup/restore (12 §8.1) is put by the brief under "later/partial", but the phase's focus requires cross-compatibility;
  that is ≈1.2k lines with tests.
* The monthly catch-up: the brief says "1–3 days a month". Measurement (`git log --since=2026-10-27 --until=2026-11-27
  --shortstat -- hindsight-api-slim/hindsight_api`, read-only): **233 commits, +29.4k/−12.6k lines** in
  server code; of them in the port's areas (retain, search, consolidation, reflect, `memory_engine.py`, worker,
  api) **138 commits, +7.5k/−3.6k**; 8 commits in `alembic/versions` (03 §13 counted 6 new files);
  ~9 commits in prompt files; 4 server releases in 3 weeks (v1.2.1 11-10, v1.2.2/v1.2.3 11-19, v1.3.0 11-24).
  At the pace of the phase-2 plan (≈21k lines in 56 agent-days, ≈375 lines/day) full parity with every month of upstream
  costs **≈10–20 agent-days a month**, not 1–3. A realistic policy is triage (0.5–1 day a month) plus
  porting only what is selected (Appendix A item 5, question Q8).

Phase estimate (the sum of §4, after the review): **≈35 agent-days**, of them 4 are the initial reserve for fixes following
the shadow (P6.14; recomputed after the first 3 days) and ≈8 are MAC-ONLY (another ≈4.5 if the keys are not given to the cloud as
secrets: P6.11, P6.15). Part A (≈19 agent-days) with three parallel sessions takes ≈2 calendar weeks
(critical path P6.0 → P6.4 → P6.6 → P6.7 → P6.11 → P6.12 ≈ 9 agent-days plus ≈ 48 h of wall-clock calibration
run); part B — **≥ 3 weeks of wall-clock time** (14 days of shadow + cutover + 7 days of reverse shadow) with
≈13 agent-days of work including the reserve; part C (≈2.5 days) runs in parallel with A. In total **≈6–7 calendar weeks** against
1–2 in the source estimate. Size: **≈5.3k lines of Go + 2.45k lines of tests + ~1.7k lines of Python/sh/SQL**.

## 4. Tasks

Format: `### P6.k Title — CLOUD-OK|MAC-ONLY, estimate`; dependencies in square brackets. All private data
(request bodies, proxy logs, `tee` records, `family` dumps) lives only on familyclaw or in the gitignored
`corpus/private/`; only counters and labels go into the repository. Notation: `$SSH`, `$PSQL` — prefixes from
17 (introduction); `$FC` = `/home/openclaw`; `$GO_BIN` = the built `hindsight-api` for the familyclaw architecture.

### Part A — preparation

### P6.0 Preflight check and refresh of the prod facts — MAC-ONLY (items 1, 2, 4 CLOUD-OK), 0.75 agent-days [phase 1] — kept (D14, §0.3)

* What:
  1. `testdata/prod.env` — the 11 variables from 17 §1 with placeholders instead of secrets (this is not private data:
     only names and non-secret values). The subcommand `hindsight-api check-config --env-file testdata/prod.env`
     (if phase 1 does not have it — add it, ~80 lines: load the config as at startup, do not open the DB) must
     accept `RERANKER_PROVIDER=flashrank` with `ENABLE_RERANKING=false`, `EMBEDDINGS_PROVIDER=openrouter`,
     an extra `HF_HOME`. If Go rejects `flashrank` (D9 removed local models), that is a cutover blocker:
     either accept and ignore it (deviation DV6-08), or change the prod env (the user's decision).
  2. Checking prod-path readiness against the reports of phases 1–5 (`docs/reports/phase-*.md`): the §2 list; edit §2 of this file.
  3. Over SSH, read-only: `uname -m` (architecture for the cross-build), `free -m`, `systemctl cat hindsight`,
     env names (as in 17 §1), `pip freeze` of the prod venv and comparison with 17 Appendix A, the plugin version
     (`plugin.yaml`), `hindsight-client` in the Hermes venv, Hermes's `config.json` (keys without secret values),
     `SELECT version_num FROM public.alembic_version`, the path to `pg0` in the venv
     (`$FC/.hindsight-server/venv/lib/python3.12/site-packages/pg0/bin/pg0`), who owns pg0 (whether the postmaster's parent is
     the hindsight process or not; this decides whether pg0 stops together with Python, 03 §4), how Hermes
     re-reads `config.json` (whether it needs a restart), whether Hermes plugins auto-update (if so — where).
     Permissions: `sudo -n true; echo $?` (whether `openclaw` has passwordless sudo; 17 worked without sudo), how
     Hermes is started (`systemctl status` system unit / `systemctl --user` / other) and `loginctl show-user openclaw -p Linger`.
     The `.env` file: `systemctl show -p WorkingDirectory hindsight` and `test -f <wd>/.env` (Python reads it with
     `override=True`, 13 §8; the phase-0 P0.15 result is reused if it is fresh).
  4. `check-config` gets a `--working-dir <wd>` flag: if there is a `.env` there and Go does not read it — exit ≠ 0 with
     the list of keys (the Go unit then gets them via an explicit `EnvironmentFile=`).
* Input: 17 §1–§2, §5; 15 §6; 03 §4; phase-1 §5.
* Output: `testdata/prod.env`, `docs/reports/phase-6-preflight.md` (only facts, without secrets and personal data).
* Check: `go run ./cmd/hindsight-api check-config --env-file testdata/prod.env; echo $?` → `0`;
  `scripts/p6/preflight-diff.sh` (compares fresh facts with 17 by a list of keys) → exit 0, or every
  changed fact is listed in the report with its consequence for the plan. The report states explicitly whether there is root/sudo (input for
  Q10) and whether a `.env` was found.

### P6.1 Go memory: measurement and limits — CLOUD-OK, 1 agent-day [phase 3 M3a, phase 4 prod path] — kept (D14)

* What: `tools/hsload` — a Hermes-shaped load against Go on a bank of `family` size ×10 (≈1.2k units,
  17 §3.1) in the phase-0 `exact-mock` profile without clocks and with prod concurrency: LLM — the built-in `mock` provider
  (MockLLM, 08 §7), embeddings — `harness/devstub` (deterministic, no recordings). `replay` mode does not fit:
  unrecorded requests get 403 (14 §7.5), and the measurement would fail on misses, not on memory. (a) idle 30 min;
  (b) recall 2 rps × 30 min; (c) a batch of 50 retains in append mode + consolidation; (d) 6 h of mixed load to
  estimate leaks. Every 5 s the sampler writes `VmRSS`, `VmHWM`, `RssAnon`, `RssFile`, goroutine count, `GOGC` statistics
  to CSV; at the end — a `pprof` heap and the `inuse_space` top 20. Separately `go test -run TestTokenizerFootprint`: heap growth
  after loading `o200k_base` (pkoukk/tiktoken-go keeps the dictionary in memory; 15 §1) — the main candidate for
  "we do not fit into 30–60 MB".
* Input: 17 §5 (measurement method, 459 MB for Python), 15 §1, §3.
* Output: `tools/hsload`, `out/p6/mem/{idle,recall,retain,soak}.csv`, `docs/reports/phase-6-memory.md` with the choice of
  `GOMEMLIMIT` (default 200MiB) and `MemoryMax` (default 512M) for the units.
* Check: `go run ./tools/hsload --suite all --out out/p6/mem && go run ./tools/hsload check out/p6/mem`
  → exit 0 if: VmHWM ≤ 256 MB in all scenarios; idle RSS after 30 min ≤ 100 MB; RSS slope in the soak
  (linear regression over the last 4 h) ≤ 2 MB/h. The idle RSS value relative to the 30–60 MB target is recorded,
  but is not a condition (§5 G6.4).

### P6.2 Python ↔ Go handover on one DB — CLOUD-OK, 2.5 agent-days [G4-prod, phase-4 P4.2, P6.3] — kept, mixed fleet (D14, §0.3)

* What: `tools/hshandover` on the phase-0 harness (exact mode, shared clock file, `hsreplay`).
  * Step 0 — recording. Every scenario is first recorded **Python → Python**: the same switch point, the same way of
    stopping (SIGTERM or `kill -9`), the same clock shift, `hsreplay --mode replay-or-record` with the phase-4
    `faults.yaml` rules and `hold` barriers (P4.2): H4 — a 500 response from `faults.yaml`, H5 — a barrier holds the LLM response
    until `kill -9`, the repeated request after recovery is recorded as the second occurrence of the key. Recordings —
    `harness/handover/rec/H*/` (without keys).
  * The scenario reference is the dump of **Python → Python with the same stop/crash** (for H5 it also contains
    `retry_count+1`, 07 §5), not "Python only without a stop". The run "with a switch" (Python → Go, Go → Python)
    runs in `replay` against these recordings; the `hsdump` dump must match the reference.
  * At the switch moment the server stops gracefully (SIGTERM, waiting for the drain 07 §5) or with `kill -9`. The worker id
    of both processes is the hostname (as Python by default, 07 §0).
  * H1 Python accepts 3 async retains (`WORKER_ENABLED=false` → `pending` rows), stop; Go with the worker finishes them.
  * H2 the reverse of H1.
  * H3 three append-retains of one document in `pending` (folding at claim, 07 §3.7) — handover in both directions.
  * H4 an operation with a scheduled retry (`next_retry_at` in the future; a 500 error from a recorded
    `hsreplay` sequence, 14 §7.5) — handover, clock shift, the other side performs the retry.
  * H5 crash: `kill -9` during `processing` (the proxy holds the LLM response), the other side starts with the same worker id →
    recovery at startup returns the row to `pending` with `retry_count+1` (07 §5) and finishes it. Control H5′:
    a different worker id → the row stays `processing` (07 F5) → `hindsight-admin decommission-worker <id>` (P6.3)
    releases it. The conclusion of H5′ is the runbook rule "the same worker id" (Appendix B).
  * H6 a `pending` consolidation and a `graph_maintenance` queue — handover in both directions.
  * H7 a `batch_retain` parent created by Python, children completed by Go (and vice versa) → the parent is terminal (07 §4.5, I9);
    `GET /operations/{id}` after the handover (parent self-healing, 12 §11 item 7) is the same on both.
  * H8 `llm_requests` and `bank_stats_cache` rows written by one side are read by the other's API (phase-1 `httpdiff`
    on `GET …/llm-requests`, `…/stats`).
* Input: 07 §3.6–§3.7, §4.5, §5, §6, F5, F6; 12 §11 item 7; 13 §5.2; 03 §11 item 2.
* Output: `tools/hshandover`, `harness/handover/H*.yaml`, `out/p6/handover/report.json`.
* Check: `go run ./tools/hshandover --all --profile exact --out out/p6/handover` → exit 0 if for every
  scenario H1–H8 (both sides): the "with a switch" dump = the dump of the Python→Python reference with the same stop (exact, the phase-0 `hsdump`
  policy); `hsrun invariants` = 0 rows; the `_status_log` journal contains only transitions from 07 §6; H5′ gives
  the expected stuck row before `decommission-worker` and 0 after.
* Fact (2026-12-11, D14): instead of `tools/hshandover` — the mixed fleet `hsstress handover8` (H1–H8, plus H5c —
  a held consolidation, and H5′; 15 scenarios on one DB, Python and Go workers in turns, the reference — the same steps on
  the Python control), before and after the switch; the switch rehearsal on a copy of `family` —
  `deploy/familyclaw/test/handover.sh`. The switch is `consolidation` in `worker.PortedOnly()`, pinning a task type without
  a rollback — `HINDSIGHT_GO_WORKER_SKIP_TYPES` (DF-DV-35), the harness's differences from the text above — H-52, runbook —
  `deploy/familyclaw/README.md`, report — `docs/reports/phase-6/P6.2.md`.

### P6.3 `hindsight-admin` in Go: backup/restore/decommission and cross-compatibility — CLOUD-OK, 2 agent-days [phase 1] — kept, for removing Python (D14)

* What: `internal/admin` and `cmd/hindsight-admin` (the same name as Python's, `pyproject.toml:183`) with the commands
  `backup <file.zip> [--schema]`, `restore <file.zip> [--schema] [--yes]`, `decommission-worker <id>`,
  `decommission-workers`, `worker-status`. The semantics of 12 §8.1–§8.2 verbatim: 28 `BACKUP_TABLES` tables in FK order,
  one `REPEATABLE READ` transaction, columns from `pg_attribute` without generated ones, `COPY … (FORMAT binary)` with an explicit
  column list, zip `ZIP_DEFLATED`, manifest `{version:"2", created_at, schema, tables{rows,size_bytes,
  columns[{name,type_name}]}}`; restore: manifest version check, exact `format_type` comparison (otherwise
  a fatal error with Python's text), dropping columns that the target does not have (`_strip_binary_copy_fields`),
  `TRUNCATE … CASCADE` in reverse order, `COPY FROM` in forward order, syncing identity sequences
  (`setval(max, true)` or a restart with `seqstart` on an empty table). 12 marks the exact SQL of `admin_truncate_tables`
  as unchecked — capture it from Python before implementing.
* Input: 12 §8.1, §8.2, §11 item 5; 07 §5 (decommission); `reference/hindsight-api-slim/hindsight_api/admin/cli.py:63, 130-180, 505-640, 1599-1680`.
* Output: `internal/admin/**`, `cmd/hindsight-admin`, `scripts/p6/backup-xcompat.sh`.
* Check: `go test ./internal/admin/... -count=1` (fuzzing of the binary COPY stripper against the phase-0 Python oracle:
  0 mismatches on 10 000 cases) and `scripts/p6/backup-xcompat.sh --source synthetic` → exit 0 if for every
  direction {py→py, py→go, go→py, go→go}: the `hsdump` of the restored DB = the `hsdump` of the source (exact);
  the `last_value` of both identity sequences are equal; the manifests are equal as JSON, except `created_at`; restoring
  a backup with an extra column (mixed into the manifest and the stream) succeeds on both, and with a changed type it fails on
  both with the same text. The `--source familyclaw-copy` run is in P6.12.

### P6.4 Mirroring proxy `hsshadow proxy` — CLOUD-OK, 2 agent-days [phase 1 (`httpdiff`)] — **dropped D14** → DF.2 `hsfront`

* What: a Go proxy per the §1.3 table. Requirements:
  1. Primary: byte-for-byte forwarding (method, path, query, body, headers except hop-by-hop), the response to Hermes
     unchanged; primary timeout = 65 s (Hermes has 60 s, 17 §2). An error produced by the proxy itself (not the primary)
     returns 502 and is counted in `proxy_errors`.
  2. Mirror: after the primary's response arrives, the request is queued for each target; one goroutine per (target, bank)
     preserves retain order (append depends on order, 07 F3); the queue is bounded (1 000), overflow
     is counted in `mirror_dropped`, prod does not wait.
  3. For a mirrored retain, the proxy polls `GET …/operations/{id}` on every shadow target (1 s, then
     exponentially up to 30 s, limit 30 min) and records the terminal status, `error_message`, the
     `result_metadata` keys. The `operation_id` is taken from **this** target's response (tool-retain does not have it in the request, §1.3).
     A recall/reflect goes to the target only after all earlier retains of the bank on this target are terminal
     (limit 120 s → the pair is `unsynced`, §1.3).
  4. Version probe: once an hour `GET /v1/version`, `/version` on all targets.
  5. Log: `$STATE/log/YYYY-MM-DD.jsonl` — one record per request: id, time, route, bank, `User-Agent`,
     request body, and for each target status/body/latency; retention 30 days. A `--redact-bodies` flag for
     runs outside familyclaw.
  6. The proxy's `GET /healthz` (not proxied), `SIGHUP` — re-read the target list (switching without a restart).
  7. Kill switch: the file `$STATE/mirror.off` or `MemAvailable < --min-mem-available` (default
     500 MB, `/proc/meminfo`) — the mirror turns off, forwarding to the primary continues.
  8. Maintenance mode `hsshadow hold on|off` (via the control socket `$STATE/ctl.sock`): incoming Hermes requests
     are held in a queue up to `--hold-max` (default 50 s — less than the Hermes timeout of 60 s, 17 §2) and
     after `off` go to the primary in arrival order; at the limit — 503 with `Retry-After: 5`
     (the client retries 429/503 with Retry-After, 15 §6 row 6). While `hold` is on, the primary receives not a single
     request. Used in `cutover.sh` and `rollback.sh` (Appendix B).
* Input: 15 §6 (routes and bodies, "Do not mirror retry"), §7; 17 F7; phase-1 P1.19 (`httpdiff` normalization),
  P1 Appendix A item 5 (`/v1/version` answers 200).
* Output: `cmd/hsshadow`, `internal/shadow/proxy`.
* Check: `go test ./internal/shadow/proxy/... -count=1 -race` (the response to Hermes is byte-equal to the primary's response on
  the corpus of bodies from 15 §6; per-bank mirror order is preserved with 100 parallel clients; `retry` is not
  mirrored; the switch fires; with the shadows unavailable, the primary's latency grows by ≤ 2 ms at p99;
  a recall after a slow retain on a target waits for its terminal status, on timeout — `unsynced`; a tool-retain without
  `operation_id` is polled by the id from the target's response; in `hold` the primary receives 0 requests, after `off` — all of them in
  arrival order, at the limit — 503 with `Retry-After`) and
  `scripts/p6/proxy-e2e.sh` — the Python client `hindsight-client` 1.3.0 (as Hermes uses, 17 §2) runs the session
  from 15 §6 (version probe, 5 retains async+append, polling, recall, reflect) through the proxy to the Python primary and two
  shadow servers: exit 0, `proxy_errors=0`, `mirror_dropped=0`.

### P6.5 `tee` mode in `hsreplay` — CLOUD-OK, 1 agent-day [phase 0 `hsreplay`] — **dropped D14**

* What: a new mode on top of `replay-or-record` (14 §7.5): (1) singleflight — a second request with the same key waits for
  the first one instead of going to the LLM; (2) a key occurrence counter **per client** (client = the value of the API key placeholder:
  `dummy-go`, `dummy-py`), the n-th occurrence for any client gets the n-th recorded response; (3) `--mask-times` —
  ISO-8601 and `YYYY-MM-DD HH:MM` are replaced by a label in the key only (the original body goes to the LLM; 14 §7.3
  "--normalize-times"); (4) a hit log per `scope` (from the body/step: retain-extraction, consolidation, reflect,
  embeddings); (5) the record store is on the familyclaw disk, lifetime = the duration of the shadow.
* Input: 14 §7.3–§7.6.
* Output: an extension of `internal/harness/replay`, flags of `cmd/hsreplay`.
* Check: `go test ./internal/harness/replay/... -run 'TestTee' -count=1 -race` → two clients with identical
  bodies: 1 request to the fake upstream per key, both get the same response; different bodies: 2 requests;
  bodies differing only in time give one key with `--mask-times`; the 3rd occurrence for a client with 2 records
  goes to the upstream and is appended.

### P6.6 Hermes-shaped synthetic driver — CLOUD-OK, 1 agent-day [P6.4] — **dropped D14** → G6.D1 (DF.4)

* What: `hsshadow drive`:
  1. A converter of the phase-0 corpus (synthetic ru/de/en, a LoCoMo slice; P0.14) into Hermes 1.2.4 sessions: `content` —
     `json.dumps` of the array `[{"role","content"}]` with `ensure_ascii=False` (15 §6 row 2), `metadata` — strings
     (`retained_at`, `message_count`, `turn_index`), `timestamp` with `+01:00`, `document_id` = session id,
     `update_mode:"append"`, `tags:["session:<id>"]`, `observation_scopes:"shared"` (17 F5), `async:true`,
     `operation_id` = uuid4 (the same for both targets).
  2. Query sets: recall — the phase-0 corpus queries and `corpus/private/queries.yaml` for the `family` copy
     (P0.15); body — 15 §6 row 6 (`types:["observation","world"]`, `budget:"mid"`, `max_tokens:4096`).
     Reflect — ≥ 150 questions (the same sources + generation from the template "what is known about <entity>" over the corpus
     entities), body 15 §6 row 7; each synthetic question keeps a list of source sessions (for
     the P6.8 judge context). The G6.8 sample size is collected as (question, day) pairs: ≥ 150 questions × ≥ 2 days;
     P6.11 sets the exact n from the variance of `J0`.
  3. Schedule (`harness/shadow/schedule.yaml`): hourly a batch of sessions, then recall queries 10 min after
     both targets' queues go quiet; reflect — the whole set once a day. The retain rate is not taken from prod (there are 8
     retain operations of all time, 17 §3.6; the 33 on the first day are recalls, 17 §6): P6.11 derives it from the required
     R1/G6.8 size and recomputes the cost from phase 0's `recording-cost.json` (input to Q2); until then — 24 sessions/day
     as a placeholder. Every request goes to both targets at the same time (send difference ≤ 50 ms).
  4. The synthetic bank `shadow-synth` is created by the first retain (as with Hermes; 15 §6 "Not called by 1.2.4").
* Input: 15 §6; 17 F5, F6, §3.5, §6; phase-0 P0.14, P0.15.
* Output: `internal/shadow/drive`, `harness/shadow/schedule.yaml`, `testdata/shadow/sessions/*.jsonl`
  (public part), `corpus/private/shadow/` (the `family` part).
* Check: `go test ./internal/shadow/drive/... -count=1` (the bodies match byte for byte the bodies that
  `hindsight-client` 1.3.0 builds for the same arguments — the reference is generated by the Python script
  `tools/shadow/client_bodies.py` in the client's venv) and `hsshadow drive --once --targets <py>,<py>` on the harness →
  all operations `completed` on both targets.

### P6.7 Comparison and gates `hsshadow report` — CLOUD-OK, 1.75 agent-days [P6.4, P6.6] — **dropped D14** → G6.D1, daily report DF.3

* What: reading the proxy and driver logs, the `tee` log, the memory CSVs and the invariant reports; computing the §5 metrics
  (M1–M9) and the gate verdict per `harness/shadow/gates.yaml` (thresholds and minimum sample sizes; the threshold values
  are written by P6.11). Response normalization — the phase-1 `httpdiff` rules (UUID → labels, time). Top-10 overlap:
  fact key = (`type`, NFC + `strip` + collapsed whitespace of `text`); `overlap = |A∩B| / max(|A|,|B|)`, when both
  are empty — a separate counter `both_empty` (not part of the gate metric, 17 F6: empty responses would inflate
  the match). This formula is the **only** one for M5, C0, C1 and R0: the calibrators are recomputed from the raw top-10s
  (P6.11), the P0.23 threshold numbers (`|A∩B|/10`) are not used directly. Every pair is tagged with a "retained since
  the snapshot" stratum (0, 1–50, 51–150, 151–300, > 300 retain operations in the bank), R1 is compared with C1 per stratum.
  `unsynced` pairs (§1.3) are not part of R1. Order — RBO(p=0.9) and Kendall τ on the intersection (report-only). Intervals — bootstrap over queries,
  10 000 resamples, fixed seed. The report `report.json` + `report.md` — only counters, query ids and labels,
  without fact texts.
* Input: 14 §9 "Production mode"; phase-0 §5 (threshold formula); 13 §4.1 ("not worse" statistics).
* Output: `internal/shadow/compare`, `internal/shadow/gates`, `harness/shadow/gates.yaml`.
* Check: `go test ./internal/shadow/... -run 'TestCompare|TestGates' -count=1` on generated logs
  with a known answer (identical targets → all gates green; a target with one fact removed from every top-10 → G6.7
  red; an extra key in a response → G6.6 red; empty responses do not change `overlap_mean`) and
  `hsshadow report --check-determinism` — two runs over the same logs give a byte-identical `report.json`.

### P6.8 Pairwise reflect judge — CLOUD-OK (code and selftest on the cache; live runs with a Gemini key — in P6.11/P6.14), 1 agent-day [P6.6] — **dropped D14**

* What: `tools/judge/pairwise.py` (in a separate venv, `google-genai`): for every question — two answers
  (Go and the twin) and a "known facts" context = the union of the top-20 recall of **both** servers for the same question
  (by the P6.7 fact key, sorted by key) plus, for synthetic questions, the text of the source sessions (P6.6 item 2);
  one server's context would bias the verdict in its favour. `J0` is built by the same rule; the judge is
  `gemini-2.5-flash` (as the default `HINDSIGHT_EVAL_JUDGE_MODEL`, 13 §4), temperature 0, two orders (A/B and
  B/A); verdict per question: a win if both orders favour one answer; otherwise a tie. The scale in the prompt: accuracy
  against the facts, completeness, no fabrication; the answer is strict JSON. Control mode: twin against twin
  (two reflect calls of the same server) — the judge's noise. Verdict cache by sha256(judge prompt).
  **Privacy.** Pairs from the `family` bank (prod copy, `corpus/private/queries.yaml`, Hermes mirror) carry the family's
  facts; in prod this data goes only to OpenRouter → OpenAI, while the judge would send it to Google. Until the user
  agrees (README §4 q.33) the judge gets only `shadow-synth` and public corpus pairs, `family` pairs
  are counted in the report as `unjudged`, and G6.8 collects its sample on synthetic data (P6.11 item 4 recomputes n). The verdict cache
  with private pairs lives in `corpus/private/shadow/`, not in git.
* Input: 06 §11 item 6, §12 R2; 13 §4, §4.2.
* Output: `tools/judge/**`, `out/p6/judge/*.jsonl`.
* Check: `python -I tools/judge/pairwise.py --selftest` — without network, on the committed verdict cache and
  a mock judge (on 20 built-in pairs: identical answers → a tie in 100%; JSON parsing, the two-orders rule, the sha256
  cache, swapping A/B changes only the order fields) → exit 0. The live judge check ("an answer with a made-up fact
  loses ≥ 90%" on the same 20 pairs, `--live`) is part of P6.11 (needs a Gemini key).

### P6.9 Nightly invariants and prod backup — CLOUD-OK, 1 agent-day [phase 0 `hsrun invariants`] — kept; backup — in DF.3 (D14)

* What: (1) `hsrun invariants --prod --url … --out <json>`: read-only (`PGOPTIONS=-c
  default_transaction_read_only=on`, `BEGIN READ ONLY … ROLLBACK`, as in the 17 introduction), the set 07 §12 I1–I9 +
  the data from 17 §3.7 (observation sources exist and are in the same bank; link ends exist, same bank;
  temporal weight in [0.3, 1]; `vector_dims = 1536`; `proof_count = cardinality(source_memory_ids)`) + 03 §11 item 10
  (exactly 3 `idx_mu_emb_*` per bank with the right predicate; references to an existing bank). Rule FC-1 (exactly one semantic
  self-link per world/experience unit, 17 F4) is **report-only** for now: it is an observation on 45
  units, not a property of the code (link probing goes through HNSW with `ef_search=60`, `iterative_scan=off`, 05 §3, and may
  not find its own vector). It enters the gate only if it holds on all P0.24 DBs and the P6.11 calibration
  (P6.11 item 6); otherwise the gate keeps "self-links only `semantic` and at most one per unit".
  The set is split into `always` (I1, I2, I5–I8 and the 17 §3.7 data) and `quiescent` (I3, I4 — snapshots; I9 — only after
  quiet, 07 §12).
  (2) `deploy/familyclaw/units/hs-invariants@.{service,timer}` — 03:30 Europe/Berlin for `prod`, `hs_go`, `hs_py`.
  For the shadow DBs the unit first pauses the driver (`$STATE/drive.pause`) and waits for both targets' queues to go quiet
  per the 14 §7.7 rule (no `pending`/`processing`, except rows with a future `next_retry_at`; limit 30 min); if it does
  not get there — `quiescent` is skipped with the mark `skipped_not_quiescent` (not an error), `always` runs. For
  `prod`, `quiescent` runs only if the queue is empty. On a non-zero result — `OnFailure=` writes
  `$STATE/alerts/<date>-<db>.json` (where else to report — Q9).
  (3) `hs-backup.{service,timer}` — 03:00, `pg_dump -Fc` of the prod DB into `$FC/.hindsight-backups/`, 14-day retention,
  a `pg_restore --list` check after writing.
* Input: 07 §12; 03 §11 item 10, §12; 17 §3.7, F4, F9; phase-0 P0.9–P0.10.
* Output: an extension of `internal/harness/invariants`, `harness/sql/invariants/prod/*.sql`, units in `deploy/familyclaw/units/`.
* Check: `go test ./internal/harness/invariants/... -run TestProdSet -count=1` (a positive and a negative
  case per invariant; the session is really read-only: an `INSERT` attempt inside fails with 25006; with
  a non-empty queue `quiescent` gives `skipped_not_quiescent`, not rows) and
  `systemd-analyze verify deploy/familyclaw/units/*` → exit 0.

### P6.10 familyclaw deployment kit — CLOUD-OK (except the test in real systemd — MAC-ONLY), 1.75 agent-days [P6.1, P6.4, P6.5, P6.9] — **dropped D14** → DF.3

* What: `deploy/familyclaw/`:
  * Units (`User=openclaw`, `Restart=on-failure`):
    `hindsight-go.service` (prod Go: `127.0.0.1:8888`, `EnvironmentFile=$FC/.hindsight-server/env` — the same file
    as Python's, + `EnvironmentFile=$FC/.hindsight-go/env.override` with `GOMEMLIMIT`, `PG0_EXECUTABLE`, worker id;
    `Conflicts=hindsight.service`, `MemoryMax` from P6.1);
    `hindsight-go-shadow.service` (`:8891`, DB `hs_go` on pg0 `hindsight-shadow:5433`, LLM/embeddings → `:8893`
    with the placeholder key `dummy-go`, `OOMScoreAdjust=500`);
    `hindsight-py-twin.service` (the same venv, `:8892`, DB `hs_py`, embeddings via the `openai` provider + base URL
    `:8893` — `openrouter` is not redirected (14 §7.1), placeholder key `dummy-py`, `MemoryMax=800M`,
    `OOMScoreAdjust=500`); `hsreplay-tee.service` (`:8893`, the real OpenRouter key from an `EnvironmentFile` 0600);
    `hsshadow.service` (`:8890`); `hs-shadow-pg0.service` (`Type=oneshot`, `RemainAfterExit=yes`, `ExecStart=pg0
    start --name hindsight-shadow --port 5433 -c shared_buffers=64MB`, `ExecStop=pg0 stop --name hindsight-shadow`;
    without `RemainAfterExit` systemd would kill the daemonized postgres together with the unit's cgroup, 03 §4); the P6.9 timers and
    `hsshadow-drive.timer`, `hsshadow-report.timer` (daily 07:00).
  * The env overlays of the twin and the shadow Go limit the DB pools: `HINDSIGHT_API_DB_POOL_MIN_SIZE=1`,
    `HINDSIGHT_API_DB_POOL_MAX_SIZE=8`, `HINDSIGHT_API_READ_DB_POOL_MAX_SIZE=4` (default 100, `config.py:2297`;
    a pg0 backend is 18–29 MB, 17 §5) and the same limit for Go; `max_connections=30` on the shadow pg0.
  * Permissions (per the answer of P6.0 and Q10): the **root** variant — system units in `/etc/systemd/system`, installed by
    `deploy/familyclaw/install-root.sh` (only copying units, `daemon-reload`, `enable`; the user runs
    it themselves via `sudo` if `openclaw` has no sudo); the **user** variant — `systemctl --user` units and `loginctl
    enable-linger openclaw` (also root once). In the user variant `Conflicts=hindsight.service` and stopping
    the system `hindsight.service` do not work, and `MemoryMax`/`OOMScoreAdjust` apply only if memory controller
    delegation to the user is enabled; then `cutover.sh`/`rollback.sh` stop
    `hindsight.service` via `install-root.sh stop-python|start-python` (one sudo command from the user).
    All scripts check permissions at the start (`sudo -n true` or `systemctl --user`) and exit with code 3 and the text
    "root needed: run …", instead of failing halfway.
  * Scripts (all with `--dry-run`, print every command; idempotent): `install.sh` (cross-build for the `uname -m`
    from P6.0, layout in `$FC/.hindsight-go/`, a copy of `pg0` from the venv into `$FC/.hindsight-go/bin/pg0`), `shadow-up.sh`
    (backup → `pg_dump -Fc` of prod → `createdb hs_go`, `hs_py` → `pg_restore` into both → check that the shadow units
    point at port 5433 (`SELECT inet_server_port(), current_database()`) → start the shadow → change Hermes's `api_url` to
    `:8890` with a backup of `config.json`), `shadow-down.sh` (the reverse), `cutover.sh`, `rollback.sh` (Appendix B),
    `status.sh` (unit state, queue, latest alerts, RSS).
  * Switch threshold: `MemAvailable < 500 MB` → `hsshadow` stops mirroring, and `shadow-guard.timer` (once a
    minute) stops `hindsight-py-twin` and `hindsight-go-shadow`.
* Input: 17 §1, §2, §5; 03 §4 (pg0, "only if it started it"); 07 §0 (worker id = hostname), F6; 14 §7.1.
* Output: `deploy/familyclaw/**`.
* Check: `systemd-analyze verify deploy/familyclaw/units/*` → exit 0; `shellcheck deploy/familyclaw/*.sh` → 0
  findings; `deploy/familyclaw/test/run-in-container.sh --fake-systemctl` (CLOUD-OK) — all scripts in `--dry-run` and
  in "live" mode with a fake `systemctl`, pg0 0.18.1, the reference Python and Go: `shadow-up` → `drive --once` →
  `report` → `cutover` → `rollback` → `shadow-down` → exit 0. The variant with real systemd (`--systemd`: an OrbStack VM
  on the Mac, MAC-ONLY) is part of P6.12: after `hs-shadow-pg0` exits its postgres is alive, `systemctl stop` shuts it down.

### P6.11 Threshold calibration in shadow mode — CLOUD-OK with secret keys, otherwise MAC-ONLY, 1.75 agent-days [P6.5, P6.6, P6.7, P6.8] — **dropped D14**

* What:
  1. The same topology as on familyclaw, but both targets are **unpatched prod-Python** (`py-a`, `py-b`; `PYTHONHASHSEED`
     not set, without the D5 patches, §1.3, DV6-14), both on copies of one snapshot (synthetic bank + a copy of `family`,
     if MAC-ONLY), `tee` through `hsreplay`, the `prod` profile (real clocks, prod concurrency, HNSW).
  2. **Volume as in the gate window.** The P6.6 schedule with the same number of retain operations and consolidations that the shadow will collect
     in 14 days (compressed in time only, ≈ 48 h), so that `C1` covers all "retained since the snapshot" strata
     (P6.7). `C1` is stored per stratum; R1 is compared with it per stratum.
  3. `C0`: a "same snapshot" pair without retain (queries only) in the shadow topology and recomputing the raw P0.23 top-10s
     (`prodmode-recall-variance.json` must store the lists; if it stores only numbers, P0.23 is rerun)
     with the P6.7 formula. The P0.23 threshold number (`|A∩B|/10`) is not used.
  4. **Power.** From the calibration, estimate the variances and derive the minimum sample sizes for `gates.yaml`:
     G6.8 — the sd of the verdict `{−1,0,1}` from `J0` (corrected for clustering by question), n such that with a true
     `d = 0` the upper 95% bound is ≤ 0.10 with 80% power: `n ≥ ((1.96 + 0.84)·sd / 0.10)²` (with sd ≈ 0.63 — ≈ 310
     "question × day" pairs); G6.7 R1 — the same for `mean(S) − mean(C1)` with a margin of 0.02 by the overlap sd in `C1`
     (both samples contribute variance). If the required n cannot be collected in 14 days at an acceptable cost (Q2) —
     widen the margin to a value reachable with the window's n, and write this into `gates.yaml` and the report for P6.16
     (the user's decision), not silently.
  5. **The D7 effect for Q3** (on one snapshot, without the shadow): Python with all locales against Python with `en,ru,de`
     on `corpus/private/queries.yaml` over the T0 dump (or a fresh familyclaw dump before T0), the P6.7 formula; together with
     phase 3's `out/p3/d7-impact.json` → `out/p6/d7-same-snapshot.json`.
  6. FC-1: check "exactly one semantic self-link" on all calibration DBs and P0.24; the result decides whether
     FC-1 enters the gate (P6.9).
  7. Judge control `J0` (twin against twin) on the full reflect set and a live judge selftest
     (`pairwise.py --selftest --live`, P6.8).
* Input: phase-0 P0.23, P0.24, §5 (formula `min(p5, 0.95)`); 14 §9 "Calibrate its thresholds from
  Python-vs-Python runs"; 06 §12 R2 (reflect at temperature 0.9); phase-3 P3.x (`d7-impact.json`).
* Output: `baselines/python-1.3.0/shadow-calibration.json` (C0, C1 per stratum, H, J0, variances, derived n),
  a filled-in `harness/shadow/gates.yaml` (every value with a reference to the calibration field),
  `out/p6/d7-same-snapshot.json`.
* Check: `hsshadow report --calibrate out/p6/calib --write harness/shadow/gates.yaml && go test
  ./internal/shadow/gates -run TestGatesFromCalibration` → exit 0; the calibration has ≥ the derived n of recall pairs
  "not both empty" and of reflect pairs; every R1 stratum has ≥ 30 pairs in `C1`; the judge control's 95% interval of
  `(losses−wins)/n` contains 0; live judge selftest: a made-up fact loses ≥ 90%;
  `TestGatesFromCalibration` checks that with `d = 0` and the sd from `J0`, simulating 1 000 samples of size n gives
  a green G6.8 in ≥ 80% of cases (the same for R1).

### P6.12 Rehearsal on the Mac on a familyclaw copy — MAC-ONLY, 1.75 agent-days [P6.2, P6.3, P6.10, P6.11] — cut to a backup/restore and rollback drill, 1 agent-day (D14)

* What: a fresh read-only `pg_dump -Fc` of familyclaw (as phase-1 P1.33) → a Linux VM on the Mac (OrbStack, **real
  systemd**, not a container with a stub) with the same `$FC` layout, the same prod venv (from the 17 Appendix A freeze), the same
  permissions variant (root/user, P6.10) and the P6.10 units. Run:
  `install` → `shadow-up` → 2 h of synthetic load → `report` → `cutover` → 1 h of synthetic load on Go → `rollback` → 1 h on
  Python → a second `cutover` → `shadow-down`. Plus `scripts/p6/backup-xcompat.sh --source familyclaw-copy`
  (P6.3). Measuring cutover/rollback downtime (the time between the last response of the old server and the first response of the new
  server to a `/v1/version` probe every 200 ms).
* Input: Appendix B; 03 §4, §11 items 2–3; phase-1 P1.33.
* Output: `docs/reports/phase-6-rehearsal.md` (timings, deviations from the runbook, script fixes).
* Check: `deploy/familyclaw/rehearse.sh` → exit 0 if: every runbook step completed; after every
  switch in both directions the `corpus/private/queries.yaml` query set against the new server gives top-10s that match
  **as sets** the responses of the old server a minute before the stop: `p5(overlap) ≥ min(p5(C0), 0.95)` (the P6.7
  formula); if Q3 ≠ "yes" — without the queries flagged in `out/p3/d7-impact.json`. Exact order is not required here:
  unpatched prod-Python without `PYTHONHASHSEED`, with live query embeddings, `utcnow` in recency and all locales
  (05 §9 item 1, §5.3; 17 F2) does not reproduce the order even against itself. Exact order is checked separately, offline:
  `go run ./cmd/hsrun recall-compare --profile recall-E2 --snapshot <copy dump> --queries
  corpus/private/recall/queries.jsonl --out out/p6/rehearsal-E2` (the phase-3 harness: patched reference, `PYTHONHASHSEED=0`,
  frozen clocks, recorded embeddings) → all mismatch counters 0. Further: `hsrun invariants --prod` = 0
  after every step; the Python log after rollback has 0 `Running upgrade` lines and no `dimension mismatch`
  (03 §11 item 2); downtime ≤ 60 s per switch (Hermes requests during this time are held by `hsshadow hold`, not
  one gets a 502); `hs-shadow-pg0` survives the exit of `ExecStart` and is shut down by `systemctl stop`;
  `backup-xcompat` on the copy is green.

### Part B — shadow, cutover, observation (dropped D14; replaced by the DF wave and the train, §0.4)

### P6.13 Bringing up the shadow on familyclaw — MAC-ONLY, 0.5 agent-days [P6.12, §2 milestones, answers to Q1, Q2, Q10] — **dropped D14** → DF.5

* What: `install.sh` → `hs-backup` by hand (the first backup) → `shadow-up.sh`. Hermes re-reads `config.json`
  (how exactly — found out in P6.0; if a Hermes restart is needed, it is done in the same go). Smoke test: one real
  Hermes session (or a manual `hindsight-client` call through `:8890`), `status.sh`.
* Input: Appendix B §B.1.
* Output: a running shadow, an entry in `docs/reports/phase-6-shadow.md` (time T0, snapshot sha256, versions).
* Check: `deploy/familyclaw/status.sh --expect shadow` → exit 0 if all 7 units are `active`, the proxy's `/healthz` is
  200, `GET /v1/version` through `:8890` = the `:8888` response byte for byte, `hsshadow drive --once` completed operations on both
  shadows, `hsrun invariants --prod` for `prod`, `hs_go`, `hs_py` = 0, `MemAvailable ≥ 900 MB` (with the P6.10 DB pools;
  if less — the shadow is not brought up, variant B from R2).

### P6.14 Shadow ≥ 14 days: observation, analysis, fixes — MAC-ONLY (fixes CLOUD-OK), 3.5 + 4 reserve agent-days [P6.13] — observation **dropped D14**, the reserve of 4 goes to dogfood fixes

* What: daily — `hsshadow report` (timer), reviewing alerts and `status.sh`. Every mismatch:
  class (Go bug / non-determinism / D7 / deviation) → a fix in Go with a regression test in the source phase
  (CLOUD-OK) or a `docs/deviations.md` row. After a fix is rolled out to the shadow: the shadow clock is **not** reset, but
  every gate window counts from its last rollout: compatibility (G6.6) — from the last rollout that touched
  the HTTP layer, the queue or the worker; quality (G6.7, G6.8) — from the last rollout that touched retain, recall,
  consolidation or reflect; both windows must collect the minimum sample again. A compatibility mismatch before
  the fixing rollout counts as **resolved** if in the analysis log it refers to a commit with a regression
  test or to a `docs/deviations.md` row (`harness/shadow/resolved.yaml`: request id → commit/row).
  The constancy of `User-Agent: hindsight-hermes/1.2.4` is checked (a plugin update in the middle of the shadow — stop and
  decide, R7). Daily, the counters-only `report.json` (without bodies and texts) is copied to `out/p6/shadow/` on the Mac — this is
  the input of `gate.sh` (P6.16).
  Estimate: analysis ≈ 0.25 agent-days per shadow day (≈ 3.5 for 14 days). The reserve of 4 agent-days is the initial one; after the first
  3 days it is recomputed as "number of red mismatch classes × 1–2 agent-days" and written into the report
  (growth of the reserve moves P6.16, R13).
* Input: §5; 07 §11 (findings F1–F12 — reproduced, not "fixed" during the shadow); D12.
* Output: `docs/reports/phase-6-shadow.md` (a daily row of counters), fixes, deviation rows.
* Check: `hsshadow report --gate shadow --since T0 --resolved harness/shadow/resolved.yaml` → exit 0 (this is
  gates G6.6–G6.8, §5; every window is taken from its own rollout).

### P6.15 Offline quality of Go against the Python baselines — CLOUD-OK with secret keys, otherwise MAC-ONLY, 2.75 agent-days [phases 3–5] — kept (D14)

* What: in the prod config (reranker off, BM25 off, 17 §1), embeddings through `hsreplay` (phase-0 recordings where available).
  The evals load banks **inside** the test function (`retrieval.py:209-226` `restore_bank` → `aimport_bank`;
  `evals/reflect/test_reflect.py:410-412`), and remote runs delete banks after the test without `--keep-banks`
  (`evals/conftest.py:90`). So "seed with Python, hand recall to Go" cannot be done with flags — we need our own runner:
  1. `scripts/p6/seed-then-recall.py` (≈250 lines of Python, in the evals venv): for k = 1…5 — a **separate** Python
     seeding with `--keep-banks` (5 independent imports; SciFact's bimodality is linked to the import and to link
     rebuilding, 13 §4.1), then the recall part of the test (queries and metrics from `hindsight_system_evals.retrieval`, without
     `restore_bank`) against Python and against Go **on the same seeded bank** (Python stopped, Go on the same DB,
     in turns, G6.2); paired comparison by k. If by the start of P6.15 Go has `/transfer/import`, the runner is not needed
     for SciFact — Go seeds itself (5 runs, as phase-0 P0.25b).
  2. BEIR SciFact and the 19 recall cases `--full` — through the item-1 runner (DV6-06).
  3. AMB LoCoMo (locomo10) and LongMemEval (`--query-limit 20`) at the `--amb-ref` pinned in P0.26, Gemini judge:
     **Go and Python anew in one window** (≤ 2 days), so that drift of the OpenRouter model and the judge does not enter the comparison;
     P0.26 is for reference only. Cost — Q2.
  4. Judged evals `retain`, `consolidation` — 3 Go runs and 3 Python runs on the same day (`uv run pytest
     evals/<op> --api-url $URL --output run-k.json`; 13 §4.2), comparison by `eval-table`. Needs the LLM-trace API in Go
     (phase-1 P1.30). `evals/reflect` — only if Go can do `/transfer/import` (banks are loaded by import), otherwise
     excluded (DV6-13; reflect quality — G6.8). `evals/hermes` is excluded from the gate: it runs the real
     `hermes` with the plugin from the checkout (2.0.0 at 47831d5, not 1.2.4; 15 §6), requires a Hermes login and Docker
     (`evals/hermes/test_hermes.py:1-24`). Optionally — a MAC-ONLY run with the plugin pinned at `f14cc1eb5`
     (1.2.4), report only.
* Input: 13 §4.1–§4.3, §9; phase-0 P0.25, P0.26, §5; the evals files above.
* Output: `scripts/p6/seed-then-recall.py`, `baselines/go/{scifact,recall-cases,amb-locomo,amb-longmemeval,evals-*}.json`,
  `baselines/python-1.3.0/{amb-*,evals-*}-p6.json` (Python rerun), `out/p6/quality/report.json`.
* Check: `python -I scripts/p6/seed-then-recall.py --selftest` (Python against Python on one seeding gives
  identical metrics) and `scripts/p6/quality-gate.sh` → exit 0 (gate G6.9, §5).

### P6.16 Cutover decision — CLOUD-OK on exported counters (collecting the inputs — MAC-ONLY), 0.5 agent-days [P6.14, P6.15, P6.1, P6.12] — rethought D14: the decision to remove Python (G6.D4)

* What: `scripts/p6/gate.sh pre-cutover --inputs out/p6/` assembles G6.1–G6.9 **from files**, not by rerunning:
  G6.5 — the `report.json` of the P6.12 rehearsal, G6.6–G6.8 — the shadow's counters-only `report.json` (P6.14), G6.4 — the P6.1 CSVs and
  the M8 report; the private proxy and `tee` logs do not leave familyclaw. The script can rerun the CLOUD-OK parts (G6.1–G6.3)
  itself (`--rerun-cloud`). It checks that every accepted mismatch has a row in
  `docs/deviations.md`, writes `docs/reports/phase-6-cutover-decision.md` (green/red gates, open
  deviations, fix candidates, answers to Q3/Q6/Q10, margins widened in P6.11 item 4). The cutover
  happens only after an explicit "yes" from the user on this report.
  **Regression of the exact gates on the commit being rolled out.** The P6.14 fixes change packages of phases 1–5, and their gates
  were closed on earlier commits. `gate.sh pre-cutover` requires `out/p6/regression-<sha>.json` — the result of
  `make gate-p1-cloud`, `scripts/gates/phase2.sh --full`, `scripts/p3/gate.sh public`,
  `scripts/gates/phase4.sh --full`, `scripts/gates/phase5.sh` (or `phase5a.sh`, if per Q6 the cutover goes without
  5B/5C) on the commit the shadow binary was built from; `<sha>` = `hindsight-api --version` on familyclaw. The private
  parts (`gate-p1-mac`, `p3/gate.sh family`, `phase5a.sh --private`) — MAC-ONLY, on the same commit.
* Check: `scripts/p6/gate.sh pre-cutover --inputs out/p6/` → exit 0; a missing or stale (older than
  48 h for the shadow) `report.json` — exit ≠ 0 with the file name; `regression-<sha>.json` missing, red, or its
  `<sha>` ≠ the binary version on familyclaw — exit ≠ 0.

### P6.17 Cutover to Go — MAC-ONLY, 0.75 agent-days [P6.16 + the user's consent] — rethought D14: removing Python and pg0 ownership

* What: on cutover day — an offline check of exact order (B.2 item 0: fresh dump → Mac → `recall-compare`
  E2), then `deploy/familyclaw/cutover.sh` per Appendix B §B.2 (`hsshadow hold`, backups, queue drain,
  a "response snapshot" of Python on the query set, stop Python, start Go on the same DB, compare responses as sets,
  release `hold`, Hermes smoke test). The proxy stays in the path, its primary is now Go; mirroring to the twin continues
  (reverse shadow).
* Check: gate G6.10 (§5): `deploy/familyclaw/cutover.sh` finished with exit 0 and
  `deploy/familyclaw/status.sh --expect go-primary` → exit 0.

### P6.18 Reverse shadow for 7 days and closing — MAC-ONLY, 1 agent-day [P6.17] — rethought D14: 7 days of observation after removing Python

* What: 7 days with Go as primary and the Python twin as the mirror; daily report, nightly invariants, RSS. The rollback criteria
  (Appendix B §B.3) are checked automatically by `status.sh` hourly (a signal only, not an automatic rollback).
  At the end: `shadow-down.sh --keep-rollback` — Hermes `api_url` back to `:8888` (Go), the shadow and the proxy
  stopped and disabled, prod-Python (`hindsight.service`) **disabled but not removed** (venv, unit, env in place —
  the rollback window, Q5), `tee` records and proxy logs deleted on schedule.
* Check: gate G6.11 (§5): `scripts/p6/gate.sh post-cutover` → exit 0; `deploy/familyclaw/status.sh --expect
  go-only` → exit 0.

### Part C — upstream catch-up

### P6.19 Diff classifier and catch-up runbook — CLOUD-OK, 1 agent-day [—] — kept (D14)

* What: `tools/upstreamdiff --from <ref> --to <ref>` (read-only git): the list of commits and files of
  `hindsight-api-slim/hindsight_api/**`, a map of files to Go packages (`harness/upstream/area-map.yaml`,
  built from notes 01–16: which Python file lives in which package), flags: prompt changed (the phase-0 sha256 lock
  does not match after `tools/prompts/extract.py` on the new version; 09 §7), new alembic revision (03 §9),
  `openapi.json` change (structural diff by the phase-1 `tools/specdiff`), new/changed `config.py` keys,
  Hermes plugin changes (`hindsight-integrations/hermes/**`), changes in out-of-scope areas (D9 —
  marked "skip"). Output: `upstream-<from>-<to>.md` — a table "commit → area → prod path yes/no →
  proposal (port / skip / defer)". Runbook `docs/catchup.md` (Appendix B §B.4).
* Input: 03 §9; 09 §7; 13 §5.1; D9; the §3.1 measurement.
* Output: `tools/upstreamdiff`, `harness/upstream/area-map.yaml`, `docs/catchup.md`.
* Check: `go run ./tools/upstreamdiff --from v1.2.1 --to v1.3.0 --out out/p6/upstream` → exit 0; the report
  lists exactly 3 new alembic revisions (`300fe58170e9`, `k7b1c2d3e4f5`, `kbtok1a2b3c4` — all about knowledge
  banks, marked "outside D9 scope, but the schema is mandatory"); every changed file of `hindsight_api/**` is assigned to
  an area (0 "unknown", or they are listed in `area-map.yaml` as `unmapped` with a reason);
  `go test ./tools/upstreamdiff/... -count=1`.

### P6.20 SQL migration overlay and cycle rehearsal — CLOUD-OK, 1.5 agent-days [P6.19, phase 1 G1.3] — kept (D14)

* What: (1) a mechanism in `internal/db/schema`: `migrations/<NNNN>_<revision>.sql` (hand-written SQL, transactional or
  marked `-- hs:no-transaction` for `CONCURRENTLY`), a chain of expected revisions on top of `kbtok1a2b3c4`; at startup Go,
  under the same advisory lock (03 §3.1, id 1466012922 for `public`), applies the missing files and writes
  `alembic_version`; a head outside the chain → refusal, as in D8. This changes D8 ("Go has no migrations") — Appendix A
  item 10. (2) A rehearsal of the mechanism: the Python **v1.2.1** schema snapshot + hand-written SQL of the three revisions v1.2.1→v1.3.0 → the dump
  equals the 1.3.0 snapshot. Both sides of the comparison are captured **anew by the same `pg_dump` of pg0 0.18.1 (PG 18.7)**:
  the committed `03-schema-public-1.3.0-dim1536.sql` was captured by PG 18.1 (03 §9), and a raw comparison with it would give version
  noise (03 §7: compare with a single `pg_dump` version).
  This checks the tool on real upstream migrations; it does not change server behaviour (Go still
  opens only 1.3.0). (3) A triage rehearsal on the real diff `v1.3.0..47831d5` (56 commits, 12 server
  files, +333/−118, 0 migrations): the P6.19 report and the "what to port" decision in `docs/catchup-log.md` — without porting.
* Input: 03 §5, §7, §9, §11 items 1–2; D8.
* Output: an extension of `internal/db/schema`, `testdata/schema/rehearsal-1.2.1/`, `docs/catchup-log.md`.
* Check: `go run ./tools/schemagate -rehearse-overlay v1.2.1..v1.3.0` → the canonical dump (03 §7) after
  the overlay = the 1.3.0 snapshot, `diff` is empty; a repeated start applies 0 files; `go test ./internal/db/schema
  -run 'TestOverlay' -count=1` (order, refusal on a foreign head, `no-transaction`, concurrent start of two
  processes — the migration is applied once).

### 4.1 Dependencies and critical path (previous revision; the current one is §0.5)

```
P6.0 ─┬─ P6.1 ───────────────────┐ (memory limits → P6.10)
      ├─ P6.3 ─ P6.2 ────────────┤ (H5′ needs decommission-worker; P6.2 also waits for phase-4 P4.2)
      └─ P6.4 ─ P6.6 ─ P6.7 ─ P6.10 ─ P6.12 ─ P6.13 ─ P6.14 ─┐
P6.5 ─────────────────────┘ (tee → P6.10)     │               ├─ P6.16 ─ P6.17 ─ P6.18
P6.9 ─────────────────────┘                   │               │
P6.5 + P6.6 + P6.7 + P6.8 ─ P6.11 (thresholds, C0) ┴───────────┤
P6.15 (offline quality, after phases 3–5) ────────────────────┘
P6.19 ─ P6.20   (in parallel, does not block B)
```

Critical path of part A: P6.0 → P6.4 → P6.6 → P6.7 → P6.11 → P6.12 ≈ 9 agent-days (+ ≈ 48 h of calibration
run); part B — wall-clock time (14 + 7 days). Sum of tasks: A 19.25, B 9 + 4 reserve, C 2.5 →
**≈ 35 agent-days**.

## 5. Phase gate

**D14:** the current set of gates is §0.6. G6.6–G6.8, G6.10, G6.11 and the §5.1 metrics are dropped together with the shadow.

The phase is closed when `scripts/p6/gate.sh all` returns 0. The script runs the commands below, reads the `report.json`
of every step, checks thresholds against `harness/shadow/gates.yaml` (values from P6.11, each with a reference to the calibration
field) and checks that every accepted mismatch refers to a `docs/deviations.md` row. Stages:
`pre-shadow` (G6.1–G6.5), `pre-cutover` (G6.1–G6.9), `post-cutover` (G6.10–G6.11), `catchup` (G6.12).

### 5.1 Shadow metrics (`hsshadow report`)

| Id | Metric | How it is computed |
|---|---|---|
| M1 | proxy availability | `proxy_errors` (responses produced by the proxy itself), `mirror_dropped`, time with the mirror switched off, share of `unsynced` pairs (report-only), requests held by `hold` |
| M2 | response compatibility | for every mirrored request: Go status = twin status; the set of JSON key paths (arrays — by element types) is equal, except the keys in `harness/shadow/volatile.yaml` (each with a reason); number of Go 5xx and timeouts |
| M3 | operation life cycle | for mirrored retains: Go's terminal status = the twin's; the set of `result_metadata` keys is equal (without document and operation ids); time to terminal status (report-only) |
| M4 | `tee` hits | per scope (`retain-extraction`, `consolidation`, `reflect`, `embeddings`): the share of Go requests whose key the twin already had or that matched in flight; every miss — the diff of the nearest record (14 §7.6) |
| M5 | recall top-10 | `overlap = \|A∩B\| / max(\|A\|,\|B\|)` by key (`type`, normalized `text`) — one formula for M5, C0, C1, R0 and the cutover; "both empty" and `unsynced` pairs — separately; the "retained since the snapshot" stratum (P6.7); RBO(0.9), Kendall τ — report-only |
| M6 | reflect, judge | per (question, day) pair: Go win / twin win / tie (two orders, P6.8); `d = (losses − wins)/n`; bootstrap clustered by question |
| M7 | invariants | number of rows of every P6.9 invariant per DB per night; the `quiescent` set — only when quiet (otherwise `skipped_not_quiescent`); FC-1 — report-only until P6.11 item 6 confirms it |
| M8 | Go memory | `VmRSS`, `VmHWM` every 5 min; median, maximum, slope |
| M9 | prod-Python ↔ twin (report-only) | M5 between prod-Python and the twin on organic recalls. It mixes D7 with DB drift (synthetic data, different LLM answers), so Q3 is decided not by it but by `out/p6/d7-same-snapshot.json` (P6.11 item 5) and `out/p3/d7-impact.json` |

Calibration notation (P6.11; unpatched prod-Python everywhere): `C0` — the `overlap` distribution of Python-vs-Python on
one snapshot (from the raw top-10s of this calibration and P0.23, with the P6.7 formula); `C1` — the same after synthetic load in
`tee` mode, per "retained since the snapshot" stratum; `H` — the `tee` hit shares Python-vs-Python per scope; `J0` —
judge control; `n_R1`, `n_G68` — minimum sample sizes from the power calculation (P6.11 item 4).

### 5.2 Gates

| Id | Command | Input | Green if | How it is compared |
|---|---|---|---|---|
| **G6.1** tools | `make gate-p6-tools` (= `go test ./cmd/hsshadow/... ./internal/shadow/... ./internal/admin/... ./internal/harness/... ./tools/... -count=1 -race`; `python -I tools/judge/pairwise.py --selftest`; `systemd-analyze verify deploy/familyclaw/units/*`; `shellcheck deploy/familyclaw/*.sh`; `deploy/familyclaw/test/run-in-container.sh --fake-systemctl`) — all CLOUD-OK, without network and keys (the judge — on the cache) | code and units | all commands — exit 0 | exact |
| **G6.2** handover | `go run ./tools/hshandover --all --profile exact --out out/p6/handover` | scenarios H1–H8, the phase-0 corpus, `hsreplay` recordings | the "with a process switch" dump = the dump of the Python→Python reference with the same stop/crash for every scenario in both directions; 0 `replay` misses; invariants 0; status transitions ⊆ 07 §6; H5′ is resolved by `decommission-worker` | dumps — exact (`hsdump` policy); transitions — as a set |
| **G6.3** backups | `scripts/p6/backup-xcompat.sh --source synthetic` (CLOUD-OK) and `--source familyclaw-copy` (MAC-ONLY, in P6.12) | synthetic DB, familyclaw copy | 4 directions: `hsdump` of the restored DB = of the source; the sequences' `last_value` are equal; manifests are equal as JSON without `created_at`; an extra column — skipped by both, a changed type — the same error | exact; manifest — as JSON |
| **G6.4** memory | `go run ./tools/hsload check out/p6/mem` and `hsshadow report --metric M8 --since T0` | P6.1; the shadow sampler | load: VmHWM ≤ 256 MB, idle RSS ≤ 100 MB, soak slope ≤ 2 MB/h; shadow: Go VmHWM ≤ 256 MB, median RSS ≤ 100 MB, slope ≤ 5 MB/day. Idle RSS against the 30–60 MB target — in the report (not a condition) | thresholds |
| **G6.5** rehearsal | `deploy/familyclaw/rehearse.sh` (MAC-ONLY, a VM with real systemd) and `hsrun recall-compare --profile recall-E2` on the copy's dump | familyclaw copy | all steps of Appendix B; after every switch, the top-10 of the old and new server on the query set: `p5(overlap) ≥ min(p5(C0), 0.95)` (without the `d7-impact.json` queries, if Q3 ≠ "yes"); offline E2 — all mismatch counters 0; invariants 0; Python after rollback — 0 `Running upgrade`; downtime ≤ 60 s, 0 Hermes 502 responses | live responses — as top-10 sets; E2 — exact (the patched phase-3 reference); downtime — threshold |
| **G6.6** shadow compatibility (dropped D14) | `hsshadow report --gate compat --since T0 --resolved harness/shadow/resolved.yaml` | logs ≥ 14 days from T0; the "clean" window — from the last rollout that touched the HTTP layer, the queue or the worker | M1: `proxy_errors = 0`, `mirror_dropped = 0` outside kill-switch periods, switch ≤ 5% of the time; M2/M3 over the whole time since T0: every mismatch of status, key set, Go 5xx or timeout is either absent or resolved (`resolved.yaml` → a commit with a regression test or a `docs/deviations.md` row); M2/M3 in the clean window: 100% match of statuses, key sets and terminal statuses, 0 5xx responses and 0 timeouts from Go, window ≥ 7 days and ≥ 50 mirrored Hermes requests + ≥ 500 synthetic; M4: `retain-extraction` and `embeddings` ≥ `min(0.99, H − 0.01)`, every miss classified (bug fixed or a deviation row); M7: `hs_go` — 0 rows every night in the `always` set and in `quiescent` when it ran, ≥ 10 nights with `quiescent` run; the `User-Agent` of all Hermes requests = `hindsight-hermes/1.2.4` | statuses and keys — exact; keys — as sets; shares — thresholds |
| **G6.7** recall top-10 (dropped D14) | `hsshadow report --gate recall --since <last rollout of recall/retain/consolidation>` | R0: the whole query set on `hs_go`/`hs_py` at T0 before any write; R1: all comparisons after T0 (mirror of organic traffic with a non-empty response from at least one side + synthetic) | R0: `p5(overlap) ≥ min(p5(C0), 0.95)` and `mean ≥ mean(C0) − 0.01`, n ≥ 100. R1 (without `unsynced`): n ≥ max(300, `n_R1`) "not both empty" pairs; for every "retained since the snapshot" stratum `p5(overlap) ≥ min(p5(C1_stratum), 0.95)`; the lower bound of the 95% bootstrap interval of `mean(S) − mean(C1)`, weighted by strata, ≥ −0.02 (or the margin derived in P6.11 item 4 and accepted by the user in P6.16); the share of "one empty, the other not" ≤ the share in `C1` + 0.01 | statistical (quantiles, bootstrap 10 000, fixed seed); facts — as top-10 sets |
| **G6.8** reflect (dropped D14) | `hsshadow report --gate reflect` (P6.8 verdicts) | ≥ max(300, `n_G68`) (question, day) pairs from ≥ 150 questions after the last reflect/recall rollout, without `unsynced` | the upper bound of the 95% clustered bootstrap interval of `d` ≤ 0.10 (or the margin from P6.11 item 4 accepted by the user); the `J0` control interval contains 0; non-200 Go responses = 0 | statistical (non-inferiority; power ≥ 80% at `d = 0` checked in P6.11) |
| **G6.9** offline quality | `scripts/p6/quality-gate.sh` | P6.15, phase-0 baselines | SciFact (the `seed-then-recall` runner, 5 separate seedings): Go's median over 5 ≥ Python's min over 5 on the same seedings (nDCG@10, MAP@10, Recall@10 — each); recall cases: the set passed by Go ⊇ the set of cases passed by Python **in all** runs (P0.25b and P6.15); AMB LoCoMo and LongMemEval (Go and Python anew in one window): Go's accuracy ≥ the lower bound of Python's 95% CI for this window; judged evals `retain`, `consolidation` (and `reflect`, only if Go has `/transfer/import`): Go's mean over 3 ≥ Python's min over 3 on the same day; `evals/hermes` is not included (DV6-13) | statistical; recall cases — as a set |
| **G6.10** cutover (dropped D14) | `deploy/familyclaw/cutover.sh` (MAC-ONLY) | prod | all §B.2 checks: offline `recall-compare --profile recall-E2` on the cutover day's dump — all counters 0 (B.2 item 0); `hold` on before the drain and released after item 7; backups readable; queue empty before Python stops; Go's `GET /v1/version` and `/version` = 200 with `api_version` "1.3.0"; query set — top-10 of Go and Python (a minute before the stop): `p5(overlap) ≥ min(p5(C0), 0.95)`, without the `d7-impact.json` queries if Q3 ≠ "yes"; the canonical schema dump before and after = `schema-pre.sql` (including after the canary is deleted); a Hermes-shaped canary retain → `completed` ≤ 120 s, the `hs-canary` bank's queue is empty before `DELETE`; invariants 0 | E2 — exact (one DB, patched reference); live responses — as top-10 sets; the rest — thresholds |
| **G6.11** reverse shadow (dropped D14) | `scripts/p6/gate.sh post-cutover` | 7 days after G6.10 | Go primary has 0 5xx responses; prod invariants 0 rows every night; M2/M3 as G6.6 (Go — primary, twin — mirror); M8 as G6.4; not a single §B.3 rollback criterion fired; 7 successful nightly backups | exact and thresholds |
| **G6.12** catch-up | `go run ./tools/upstreamdiff --from v1.2.1 --to v1.3.0 --out out/p6/upstream` and `go run ./tools/schemagate -rehearse-overlay v1.2.1..v1.3.0` | upstream in `reference/` | 3 revisions found and classified, 0 unassigned files (or in `unmapped` with a reason); the dump after the overlay = the 1.3.0 snapshot; a repeated start — 0 files | exact |

What is **not** a gate: the absolute upstream thresholds for BEIR (13 §4.1), RSS ≤ 60 MB (the brief's target, not
confirmed by measurement), time to terminal operation status, RBO/τ, M9, the share of `unsynced` pairs, the FC-1 rule
(until P6.11 item 6 confirms it).

## 6. Deviations the phase expects to record

**D14:** DV6-01…DV6-05, DV6-14, DV6-15 are dropped together with the shadow; DV6-07 and DV6-11 are replaced until Python is removed by
DF-DV rows (§0.8).

Rows appear in `docs/deviations.md` before the gates accept them (D12). Sections: "Shadow" (shadow
harness only, they do not affect server behaviour), "Operations" (deployment), "Server" (Go behaviour).

| # | Section | Original / prod | In phase 6 | Reason | Pinned by |
|---|---|---|---|---|---|
| DV6-01 | Shadow | Hermes talks to `127.0.0.1:8888` | `api_url` → proxy `:8890` for the duration of the shadow and the reverse shadow | mirroring without forking the plugin (§1.3) | G6.6 M1 |
| DV6-02 | Shadow | embeddings via the `openrouter` provider | the twin and the shadow Go use `openai` + the `hsreplay` base URL (as phase-0 H-1) | `openrouter` is not redirected (14 §7.1) | P6.10, G6.6 M4 |
| DV6-03 | Shadow | the LLM request key without normalization | in `tee` mode time is masked in the key | the twin and Go take time independently (14 §7.3) | P6.5 |
| DV6-04 | Shadow | — | the shadow Go and the twin run on DB copies (`hs_go`, `hs_py`), not on the prod DB | running at the same time on one DB is forbidden (03 §4; 07 F6) | `shadow-up.sh` port 5433 check |
| DV6-05 | Shadow | prod-Python: all ~205 dateparser locales | twin and Go: `QUERY_ANALYZER_LANGUAGES=en,ru,de` (until Q3 is answered) | D7; an apples-to-apples comparison; the effect is measured on one snapshot (P6.11 item 5) | G6.7, `d7-same-snapshot.json` |
| DV6-06 | Shadow (if needed) | SciFact and recall cases are loaded via `/transfer/import` inside the test | our own runner `seed-then-recall.py`: 5 separate Python seedings with `--keep-banks`, the recall part against Python and Go on the same seeding | transfer is out of scope (D9; 13 §4.1); the evals import the bank inside the test | G6.9 |
| DV6-07 | Operations | one process, worker id = hostname (07 §0) | Go-prod uses the same worker id; `Conflicts=hindsight.service` rules out running at the same time | rollback after a crash: recovery at startup returns "its own" rows (07 §5, H5) | G6.2 H5/H5′ |
| DV6-08 | Server (if P6.0 finds it) | Python accepts `RERANKER_PROVIDER=flashrank` and ignores it with the reranker off | Go accepts the value and ignores it; enabling the reranker with `flashrank` is a startup error | local models are out of scope (D9), we do not change the prod env | P6.0 `check-config` |
| DV6-09 | Server | `hindsight-admin backup`: Python's zip and manifest | Go writes the same format; the zip bytes (entry times, compression) and `created_at` differ | compatibility is defined by content (12 §8.1) | G6.3 |
| DV6-10 | Server | only alembic revisions up to `kbtok1a2b3c4` (D8) | after catch-up Go applies hand-written SQL on top of the snapshot and accepts the new head (revision of D8 — Appendix A item 10) | catch-up cycle (03 §9) | G6.12, then dump equality with Python of the same version |
| DV6-11 | Operations | pg0 starts and stops together with Python (03 §4) | Go does the same via `PG0_EXECUTABLE` (a copy of the binary from the venv); on rollback Python owns pg0 again | continuity across the cutover | G6.5, G6.10 |
| DV6-12 | Server (if found) | process memory and Python's `/metrics` families (`python_*`, `process_*`, 17 §4) | Go has its own | nobody reads `/metrics` (17 F7) | — |
| DV6-13 | Shadow | the quality gate includes all judged evals | `evals/reflect` — only with `/transfer/import` in Go; `evals/hermes` excluded (runs plugin 2.0.0 from the checkout, needs a Hermes login and Docker) | the reflect-eval banks are loaded by import; the prod plugin is 1.2.4 | G6.9; reflect quality — G6.8 |
| DV6-14 | Shadow | the reference for the phase 0–5 recordings is with the D5 patches (`PYTHONHASHSEED=0`, RP-3 etc.) | the twin, `py-a`/`py-b` and Python in the live cutover checks are unpatched prod-Python without `PYTHONHASHSEED` | calibration and comparison must reflect prod; exact order is checked offline by E2 (phase 3) | P6.11, G6.5, G6.10 |
| DV6-15 | Operations | Hermes talks to the server without an intermediary | during cutover and rollback the proxy holds requests (`hsshadow hold`, ≤ 50 s, then 503 + `Retry-After`) | input freeze: the drain and the response snapshot must not change before the comparison (B.2) | G6.5, G6.10 |

Fix candidates (D12; by default we reproduce, the user decides after the cutover): FC-1
semantic self-links (17 F4), queue findings F1–F12 (07 §11), the consolidation lost-source race (06 §12 R4).
The shadow does not "fix" them; if Go has already fixed them by a decision of earlier phases, the mismatch shows in M3/M7 and must refer
to the corresponding row.

## 7. Risks and fallbacks

**D14:** hybrid risks — §0.7. R1, R4, R10, R11, R13, R16 concerned the shadow and are dropped.

| # | Risk | Probability / impact | Sign | Fallback |
|---|---|---|---|---|
| R1 | Organic traffic gives no sample (17 F6: empty cron recalls, 0 reflects, a retain every few days) | high / gates unreachable | the G6.7/G6.8 counters do not grow | built in: P6.6 synthetic load and the twin; if not enough — raise the rate in `schedule.yaml` (LLM cost, Q2) |
| R2 | Host memory 4 GB: the twin (≈460 MB) + shadow pg0 + Go + proxy next to prod-Python and pg0 (17 F10) | medium / OOM hits prod | `MemAvailable < 500 MB`, `oom-kill` in the log | `MemoryMax`, `OOMScoreAdjust=500` on the shadow units, DB pools ≤ 8 connections, the P6.10 switch; variant B — the twin and shadow Go on the Mac/cloud, the proxy mirrors over tailscale (the Mac is not always on — a shadow with gaps) |
| R3 | The proxy is a new point of failure in the Hermes path | low / Hermes without memory | `/healthz` does not answer, `proxy_errors` grows | `Restart=always`; `shadow-down.sh --bypass` restores `api_url` in one step; the proxy has no comparison logic on the hot path |
| R4 | A live LLM makes mismatches uninformative | medium / weak gates | `C1` wide, M4 low for Python itself | `tee` mode (P6.5); if `H` for retain-extraction on Python is < 0.9 — look for the source of non-determinism in the prompt (time, order) and add a mask; the extreme case — gate R1 only on "same snapshot" + offline quality |
| R5 | pg0 at cutover: the Python that started pg0 stops it on exit (03 §4) | medium / Go does not start | `CannotConnectNowError`/connection refused after Python stops | Go starts pg0 itself (`pg0` URL, phase-1 P1.11, `PG0_EXECUTABLE`); rehearsal G6.5; fallback — a separate `hindsight-pg0.service` unit (phase-1 question Q4) |
| R6 | Go does not accept the prod env (`flashrank`, `openrouter` embeddings, unknown keys) | medium / cutover impossible | P6.0 `check-config` ≠ 0 | accept-and-ignore (DV6-08) or an env edit by the user's decision |
| R7 | Hermes updates the plugin to 2.0.0 in the middle of the shadow (released 2026-11-26) | unknown / a different surface | `User-Agent` ≠ `hindsight-hermes/1.2.4` | stop the shadow, question Q7; the 2.0.0 surface has not been researched |
| R8 | Rollback breaks on rows written by Go (queue payload, `result_metadata`, `retain_params`) | low after G6.2 / data loss | the Python worker fails on a task after rollback | G6.2 before prod; runbook: drain the queue before every switch; `pg_dump` before the cutover |
| R9 | `fsync=off` on pg0 and no backups (03 §12, 17 §1) | low / DB loss | — | P6.9 nightly `pg_dump` with a check — **before** the shadow is brought up |
| R10 | The judge is noisy or biased by position | medium / false verdict | the `J0` interval does not contain 0 | two orders, temperature 0, cache; if the control fails — another judge model or 3 judges by majority |
| R11 | A shadow server is connected to the prod DB by mistake | low / writes to prod | `inet_server_port() = 5432` on a shadow unit | check in `shadow-up.sh` and in `status.sh`; separate DBs `hs_go`/`hs_py` on port 5433 |
| R12 | Catch-up costs 5–10 times more than the brief (§3.1) | high / the port lags upstream | the "port" queue grows | triage policy (Appendix A item 5, Q8); prod stays at 1.3.0 parity until porting is needed |
| R13 | Fixes following the shadow touch phases 2–5 and reset the quality sample | medium / a longer shadow | frequent rollouts | reserve of 4 agent-days; rollouts in batches every 3–4 days |
| R14 | The familyclaw architecture is not the one we built for | low | `uname -m` in P6.0 | `GOOS=linux GOARCH=<arch>` in `install.sh` |
| R15 | `openclaw` has no root/sudo: system units cannot be installed, `hindsight.service` cannot be stopped | medium / shadow and cutover impossible | P6.0 `sudo -n true` ≠ 0 | Q10: the user runs `install-root.sh` themselves; the user-unit variant with linger (without `Conflicts=` against the system unit and possibly without memory limits) |
| R16 | The quality gates are unreachable by power: reflect noise (temperature 0.9) and overlaps wider than the margins | medium / false red | P6.11 item 4: the derived n cannot be collected in 14 days | more shadow days, more questions (cost, Q2) or a wider margin — the user's decision in P6.16 |

## 8. Questions for the user

**D14:** Q1 dropped (no shadow, the hybrid on familyclaw approved 2026-12-09); Q2 — only the G6.D2 live smoke test within the shared
budget and the P6.15 offline evals; Q4 — the window of every train rollout; Q6 does not matter for the rollout (fallback).

Only what changes the work. Until an answer, the session follows the default in brackets.

1. **Q1. Shadow on familyclaw itself.** May the proxy be put in the Hermes path (changing `api_url` in
   `~/.hermes/hindsight/config.json` and, if needed, restarting Hermes) and a Python twin, a shadow Go and
   a second pg0 instance be run next to it (+≈0.8–1 GB RAM out of the free ≈2 GB, with a kill switch)? (Default: yes. Otherwise — variant B
   from R2: shadow on the Mac, only while it is on.)
2. **Q2. Costs and keys.** A separate OpenRouter key for the shadow and a budget for synthetic load (the retain rate and the reflect
   volume are derived by P6.11 from the power calculation — ≥ 300 reflect pairs and ≥ 300 recall pairs per window; with `tee` — roughly
   one payment for the two; P6.11 computes the sum from phase 0's `recording-cost.json`), for the 48-hour P6.11 calibration and for
   the offline evals (AMB anew for Go **and** Python in one window, judged evals: tens of dollars); a Gemini key for the judge. May
   the keys be given to a cloud session as secrets (then P6.11, P6.15 are CLOUD-OK)? (Default: a separate key with a limit, keys
   only on the Mac.)
3. **Q3 (D7, from phase 3 Q1).** Should prod be switched to `QUERY_ANALYZER_LANGUAGES=en,ru,de` before the cutover? The number of
   queries where this changes the response will be shown by `out/p3/d7-impact.json` and the single-snapshot run
   `out/p6/d7-same-snapshot.json` (P6.11 item 5); M9 is for reference only. Without the switch, the cutover is also a change of
   behaviour on these queries. (Default: decide after P6.11, before P6.16.)
   **Answer: yes, done 2026-12-04** (familyclaw has run with `en,ru,de` since 16:31 UTC, 17 §1; H-2): prod-Python,
   the twin and Go parse dates the same way, the "if Q3 ≠ "yes"" conditions below do not fire.
4. **Q4. Window and consent for the cutover.** The cutover (P6.17) happens only after a "yes" on the P6.16 report. Is
   ≈1 min of downtime and a canary retain into a separate bank `hs-canary` in the prod DB acceptable (the bank is deleted right away)? (Default:
   yes to both, the window — daytime Berlin time.)
5. **Q5. Rollback window.** How long to keep prod-Python (venv, unit, env) disabled but ready? (Default:
   30 days and until the first catch-up cycle that changes the schema.)
6. **Q6. Who else talks to the server.** Is MCP on `/mcp` used (enabled, without a token, 17 F2), or other clients
   besides Hermes? If not — the cutover can be done after the prod path of phases 4–5, without waiting for MCP/mental models/pages.
   (Default: we wait for all of phase 5.)
7. **Q7. Hermes plugin.** Pin 1.2.4 for the duration of the shadow (disable auto-update, if there is one)? Is a move to
   2.0.0 planned? (Default: pin; 2.0.0 is a separate task after the phase.)
8. **Q8. Catch-up policy.** Full parity every month (≈10–20 agent-days/month per the measurement) or triage
   (0.5–1 day/month) porting only prod-path fixes, prompts and mandatory migrations? Should
   the rollback Python be updated in sync with Go? (Default: triage; the rollback Python is updated together with any schema migration.)
9. **Q9. Where to report failures.** Nightly invariants/backups and rollback criteria write to the log and `$STATE/alerts/`.
   Is delivery needed (for example, a message via Hermes cron)? (Default: files only + the daily report.)
10. **Q10. Root permissions on familyclaw.** System units, stopping/disabling `hindsight.service`,
   `MemoryMax`/`OOMScoreAdjust` and restarting Hermes need root. Should `openclaw` get sudo (a restricted
   `systemctl` for the listed units is possible), or do you run the prepared `deploy/familyclaw/install-root.sh` yourself
   (installing units, `stop-python`/`start-python` at cutover and rollback)? The variant without root is user units with
   linger, but then `Conflicts=` against the system `hindsight.service` and memory limits may not work. (Default:
   you run `install-root.sh`; the P6.0 answer decides whether it is needed.)

## 9. Starter prompt for an autonomous session

**D14:** the prompt below is for the previous revision. Part B is now the DF wave, the train and removing Python (§0); the tasks with
status "dropped" in §0.3 are not executed.

```
You execute phase 6 of the Hindsight 1.3.0 port to Go: shadow on familyclaw, cutover, rollback, upstream catch-up.
Plan: docs/plan/phase-6-shadow-cutover.md (read it in full, including Appendices A and B), decisions D1–D12:
docs/plan/README.md §3, notes docs/research/NN-*.md (references like "NN §x"),
prod facts: docs/research/17-prod-facts.md.
Order: tasks P6.k per the §4.1 graph; parts A and C — right away, part B — only when the §2 milestones are closed and there are answers
to Q1, Q2 and Q10. For every task: read the listed sections, write the check from the task, then code until the check
is green. Do not modify reference/. Any accepted mismatch — first a row in docs/deviations.md.
MAC-ONLY tasks (P6.0 item 3, P6.10 test in systemd, P6.12, P6.13, P6.14, collecting the P6.16 inputs, P6.17, P6.18;
P6.11/P6.15 without keys) — do not execute them without access to familyclaw
and the keys; note it in the report. On familyclaw: read-only until P6.13; P6.17 (cutover) — only after
an explicit "yes" from the user on the P6.16 report. Private data (bodies, proxy logs, tee records, family dumps) must not
leave familyclaw and must not be committed; reports contain only counters and labels.
When a task is done, update docs/reports/phase-6.md (task, check command, result, lines of code, token spend).
The phase is closed when scripts/p6/gate.sh all gives exit 0. At the end — report and stop.
```

## Appendix A. Decisions to revisit

1. **Brief, level 9: "plugin traffic duplicated to Go, compare recall top-10".** On organic traffic this does not work
   (17 F6). Proposal: the organic mirror is only the compatibility gate (G6.6); quality is Hermes-shaped synthetic load
   against a Python twin (G6.7, G6.8) and offline evaluations (G6.9). The twin is mandatory: synthetic data cannot be poured into the
   prod bank, and prod-Python diverges from Go because of the live LLM and D7.
2. **Brief: "recall top-10 match ≥ 95%" and the phase-0 formula `min(p5(P0.23), 0.95)`.** P0.23 calibrates the spread on
   **one** snapshot (HNSW, concurrency) — that is gate R0. For diverged DBs (after retain and consolidation)
   the Python-vs-Python spread is different and depends on `tee`; a second calibrator `C1` (P6.11) and a "not worse" comparison
   with a margin are needed, not a fixed 95%. "Both empty" pairs are excluded from the metric, otherwise the empty cron recalls (17 F6)
   inflate the match.
3. **D10, phase order.** The shadow can be brought up after the prod path of phases 2–5 (G2-prod, M3a, phase-4 consolidation and retries,
   the phase-5 agent reflect), not after all the gates of phases 4–5. The cutover waits for the full phase 5 only if
   someone uses MCP or other routes (Q6). This moves the start of the 3-week wall-clock window 2–4 weeks
   earlier.
4. **D9: "Admin backup/restore/reembed later".** Proposal: move `backup`/`restore`/`decommission-worker(s)`/
   `worker-status` into phase 6 (≈1.2k lines, 12 §8.1–§8.2): backup cross-compatibility and releasing stuck claims
   (07 F5) are part of rollback safety. `reembed` and transfer stay out of scope. The alternative is to use
   the Python `hindsight-admin` from the rollback venv while it is alive (then G6.3 reduces to Python→Python, and after the venv
   is removed there are no backups in the "native" format; `pg_dump` stays the main backup in any case).
5. **Brief: "monthly catch-up 1–3 days/month".** The §3.1 measurement (233 commits and +29.4k/−12.6k lines of server code in
   30 days; 138 commits in the port's areas; 4 server releases in 3 weeks) gives ≈10–20 agent-days a month for full
   parity. Proposal: a triage policy: monthly `upstreamdiff` + a decision (0.5–1 day), porting only
   prod-path fixes, prompt changes (quality) and the migrations without which the rollback Python cannot be updated;
   full sync with a release — by the user's decision (Q8). As long as Go has not accepted a single migration, rollback to
   Python 1.3.0 stays possible; any accepted migration obliges updating the rollback Python to the same version and
   repeating G1.3 (schema rollback) with it.
6. **03 §4: "Go and Python must not share one DB unless Go writes nothing".** Clarification: they must not run
   **at the same time** (worker id collision, bank caches, a double scheduler), but working in turns on one DB is
   the basis of cutover and rollback and is proven by G6.2. Running at the same time (if it is ever needed)
   requires different worker ids, and then "orphaned" `processing` rows are released only by `decommission-worker` (07 F5).
7. **15 §6: "`/v1/version` → 404".** Wrong (phase-1 Appendix A item 5: prod answers 200 on `/v1/version`).
   The proxy compares the version probe in full, so any mismatch will be visible in G6.6.
8. **D11 and MAC-ONLY.** The shadow is MAC-ONLY by nature (SSH and prod), but ≈80% of the phase's work (tools, handover,
   backups, calibration, offline evaluations with secret keys) runs in the cloud. The P6.12 rehearsal could also move to the cloud
   if the user allows taking a copy of `family` there (currently not: the data is outside git and outside the Mac/familyclaw).
9. **Brief: Go RSS ≈30–60 MB.** No note has a measurement; the `o200k_base` dictionary in pkoukk/tiktoken-go
   is kept in memory (15 §1) and alone may take tens of MB. The gate is a host-safe limit
   (VmHWM ≤ 256 MB, idle ≤ 100 MB, no leaks), and 30–60 MB is a report-only target (P6.1).
10. **D8: "Go has no migrations; older revisions are refused".** P6.20 introduces an overlay of hand-written SQL migrations: at
   startup Go applies the missing files of the chain on top of `kbtok1a2b3c4` and so accepts a DB with an older revision
   **from the chain** (outside the chain — still a refusal). While the chain is empty (Go opens only 1.3.0), D8's behaviour
   does not change; the very first accepted migration changes it (DV6-10). An alternative that keeps D8: migrations
   are applied by a separate command `hindsight-admin migrate` in runbook B.4 item 5, and the server still refuses to
   start on a foreign revision. The decision is the user's, at the first catch-up cycle with a migration (Q8).
11. **Phase-3 G3-D "the same order on one DB" in prod.** Exact order holds only on the phase-3 harness
   (`PYTHONHASHSEED=0`, patch RP-3, frozen clocks, `en,ru,de`, recorded embeddings; phase-3 §1.3, §5.1).
   Prod-Python has none of this (17 F2; 05 §9 item 1, §5.3), so the checks at cutover and rollback
   (G6.5, G6.10) are top-10 sets with the `C0` threshold, and exact order is checked offline (E2) on the same day's dump.

## Appendix B. Runbooks (cutover, rollback, catch-up)

All steps are implemented in `deploy/familyclaw/*.sh` with `--dry-run`; here are the order and the checks the scripts
must perform. `$STATE` = `$FC/.hindsight-shadow`. SQL — via `$PSQL` (read-only), except explicitly named
server actions. `systemctl` on system units (`hindsight`, `hindsight-go`) needs root: the script calls
`sudo -n systemctl …` or, without sudo, stops and asks the user to run `install-root.sh
stop-python|start-python|start-go|stop-go` (P6.10, Q10), then continues from the same step (`--resume <step>`).

### B.1 Bringing up the shadow (`shadow-up.sh`) — dropped D14

1. `systemctl start hs-backup` → the new `pg_dump -Fc` of prod is readable by `pg_restore --list` (R9).
2. `hs-shadow-pg0` → `createdb hs_go`, `createdb hs_py` → `pg_restore` of one and the same fresh dump (T0) into both.
   Check: `SELECT inet_server_port(), current_database()` on each shadow DSN = (5433, `hs_*`).
3. Start `hsreplay-tee`, `hindsight-go-shadow`, `hindsight-py-twin`; both have `/health/ready` 200; Go's log has
   0 DDL after startup (as G1.4).
4. Gate R0: the query set on both shadows before any writes (`hsshadow report --gate recall-r0`).
5. Start `hsshadow` (primary `:8888`, shadows `:8891`, `:8892`); `GET :8890/v1/version` = `GET :8888/v1/version`.
6. Back up `~/.hermes/hindsight/config.json` → `api_url` = `http://127.0.0.1:8890` → have Hermes re-read its config
   (the method from P6.0). Check: the very first Hermes request is visible in the proxy log with `User-Agent: hindsight-hermes/1.2.4`.
7. Enable the timers `hsshadow-drive`, `hsshadow-report`, `hs-invariants@{prod,hs_go,hs_py}`, `shadow-guard`.

`shadow-down.sh` — the reverse order; `--bypass` performs only step 6 in reverse (emergency bypass of the proxy).

### B.2 Cutover (`cutover.sh`) — dropped D14 (removing Python is P6.17 in revision D14)

Preconditions: `scripts/p6/gate.sh pre-cutover` = 0, the user's "yes" (Q4), `status.sh --expect shadow` = 0.

0. On the same day, before step 1 (MAC-ONLY): a fresh read-only `pg_dump -Fc` of prod → Mac → `go run ./cmd/hsrun
   recall-compare --profile recall-E2 --snapshot <dump> --queries corpus/private/recall/queries.jsonl --out
   out/p6/cutover-E2` (the patched phase-3 reference against the same Go binary) → all mismatch counters 0. The path to
   `report.json` is passed as `cutover.sh --exact-report …`; without it the script does not start.
1. Backups: `pg_dump -Fc` of prod and `hindsight-admin backup $STATE/cutover/pre.zip` (the Python CLI from the venv);
   both are checked (`pg_restore --list`; `unzip -t`).
2. Canonical schema dump (03 §7) → `$STATE/cutover/schema-pre.sql`.
3. Drain: wait until `SELECT count(*) FROM async_operations WHERE status IN ('pending','processing')` = 0
   (poll every 5 s, limit 10 min; otherwise — stop with exit 2, retry later; G6.2 allows a handover with a non-empty
   queue too, but the runbook takes the conservative path). Then `hsshadow hold on` (input freeze, P6.4 item 8) and
   a repeated queue check = 0 (if a retain arrived before `hold` — wait again, `hold` stays on). From this
   moment until step 7 not a single Hermes request reaches the primary, and the DB does not change between the snapshot and the comparison.
4. Python response snapshot: `hsshadow snapshot --target http://127.0.0.1:8888 --queries corpus/private/queries.yaml
   --out $STATE/cutover/py.jsonl` (recall only, Hermes body).
5. `systemctl stop hindsight` (SIGTERM, drain up to 20 s, 07 §5) → make sure the process is gone and pg0 is stopped
   (Python started it, 03 §4) → `systemctl disable hindsight`.
6. `systemctl enable --now hindsight-go` (`Conflicts=hindsight.service`; Go starts pg0 via `PG0_EXECUTABLE`) →
   `/health/ready` 200 within ≤ 60 s.
7. Checks (G6.10): `/v1/version`, `/version` → 200, `api_version` "1.3.0"; `hsshadow snapshot … --compare
   $STATE/cutover/py.jsonl --mode set --threshold-from harness/shadow/gates.yaml` → top-10 as sets:
   `p5(overlap) ≥ min(p5(C0), 0.95)` (the P6.7 formula; if Q3 ≠ "yes" — without the queries from `out/p3/d7-impact.json`;
   exact order was already checked in item 0); `hsrun invariants --prod` = 0; canonical schema dump = `schema-pre.sql`.
   Then `hsshadow hold off` — the held requests go to Go in arrival order. Failure of any check → `hold`
   stays on, and B.3 (rollback) runs immediately, after which `hold off`.
8. Canary: a Hermes-shaped retain into the `hs-canary` bank via `:8888` → `completed` within ≤ 120 s → recall finds the fact →
   wait until the `hs-canary` bank has no `pending`/`processing` operations (consolidation and `graph_maintenance`
   are queued by every retain, 17 §3.6; limit 10 min) → `DELETE /v1/default/banks/hs-canary` → the schema dump again =
   `schema-pre.sql` (the canary's per-bank indexes are dropped). The pg0 DDL log is not used: prod pg0 runs without
   `log_statement=ddl` (17 §1), and turning it on means changing the prod config.
9. Proxy: the primary stays `127.0.0.1:8888` (now Go), the mirror goes only to the twin (`SIGHUP` with a new target
   list; the shadow Go is stopped — its role is done). An entry in `docs/reports/phase-6-shadow.md`.

Hermes requests between steps 3 and 7 are held by `hold`. The target is a `hold` window ≤ 120 s (snapshot, stop, start, comparison;
measured in G6.5). A request waiting longer than 50 s gets 503 with `Retry-After` (the client retries, 15 §6 row 6); a retain
that never got through is kept by the plugin in its tail and resent with the next retain under the same `operation_id`
(up to 5 attempts, `_RETAIN_MAX_ATTEMPTS`, Hermes 1.2.4 `_run_retains`). No 502 from the proxy is expected in this window.

### B.3 Rollback (`rollback.sh`) — replaced D14: one-command `deploy/familyclaw/rollback.sh` (§0.7 D-R1, DF.3)

Criteria (any one; `status.sh` checks hourly and writes an alert; the rollback is started by a human or by a session at their word):
Go-primary 5xx responses ≥ 3 per day; nightly prod invariants > 0 (the `always` set; `quiescent` — only if
it ran with an empty queue, P6.9); an operation `failed` on Go while `completed` on
the twin for the same input; `hindsight-go` restarts ≥ 3 per day; VmHWM ≥ 90% of `MemoryMax`; an M2 status mismatch
in the reverse shadow; a user complaint about Hermes's behaviour.

1. `hsshadow hold on`, then a backup: `pg_dump -Fc` of prod (the state after Go).
2. `systemctl stop hindsight-go` (drain up to 20 s; after 120 s — `kill`).
3. `SELECT operation_id, worker_id FROM async_operations WHERE status='processing'`: rows with worker id = hostname
   are returned to the queue by Python's recovery at startup (07 §5, G6.2 H5); rows with a foreign id —
   `hindsight-admin decommission-worker <id> --yes` (07 F5).
4. `systemctl disable hindsight-go && systemctl enable --now hindsight` → `/health/ready` 200; the Python log has
   0 `Running upgrade` lines, no `Embedding dimension mismatch` and no `Text search mismatch` (03 §11 item 2).
5. `hsrun invariants --prod` = 0; proxy — the primary is the same address (now Python); `hsshadow hold off`; canary
   as in B.2 item 8 (waiting for the bank's queue to be empty before deleting).
6. Record the reason in `docs/reports/phase-6-shadow.md`; a repeated cutover — only after a new run of
   G6.6–G6.8 on the fixed version (shadow ≥ 3 days, if the fix does not touch retain).

The extreme case (data corruption): stop the server, `pg_restore --clean` from the B.2 item 1 backup into pg0 (the
writes after the cutover are lost; Hermes resends only the current session).

Rollback to Python 1.3.0 is possible as long as Go has not applied a single migration beyond `kbtok1a2b3c4`. After the first migration
(B.4) the rollback Python must be the same upstream version.

### B.4 Monthly catch-up (`docs/catchup.md`)

1. A catch-up session in a separate branch: update `reference/` to the chosen release (state-changing git — only in
   this session), `go run ./tools/upstreamdiff --from <current pin> --to <release>`.
2. Triage (Q8): a table "commit → area → prod path → port/skip/defer" in `docs/catchup-log.md`;
   migrations and prompt changes on the prod path — always "port" or an explicit "defer" with its consequence.
3. Reference: build a venv of the new version with the prod-freeze constraints (as phase-0 P0.2); if prompts change —
   `tools/prompts/extract.py` → a new lock; re-record the affected scenarios with `hsreplay --mode replay-or-record`;
   the phase-0 determinism gate (H6) on the new reference twice.
4. Porting: for every selected change — Go code and ported upstream tests; replay misses — down to 0.
5. Migrations: `migrations/<NNNN>_<rev>.sql` by hand; the G1.3 matrix against Python of the new version (dump equality; Python
   of the new version starts on the DB after Go with 0 `Running upgrade`).
6. Gates: `make gate-p1-cloud`, the gate scripts of phases 2–5, `scripts/p6/gate.sh pre-shadow`; if the changes touched retain,
   recall, consolidation or reflect — a short shadow (3–7 days, B.1) with the thresholds from `gates.yaml`.
7. Rollout: as B.2, but Go → Go; the rollback Python is updated in advance to the same version (pip with the freeze constraints).
8. Summary in `docs/catchup-log.md`: what was ported and skipped, agent-days spent, deviations.

## Review: accepted and rejected comments

Adversarial review 2026-12-03, 22 comments; each was checked against the cited notes and files. Accepted 22,
rejected 0. Order — as in the review (1 — blocker, 2–12 — major, 13–22 — minor).

| # | Where | Decision | Reason (one line) |
|---|---|---|---|
| 1 | G6.10, B.2 item 7, G6.5/P6.12 | accepted | The exact order of phase-3 E2 rests on `PYTHONHASHSEED=0`, RP-3, clocks and `en,ru,de` (phase-3 §1.3, §5.1); prod-Python has none of this (17 F2) → live checks are sets with the `C0` threshold, exact order — offline E2 (B.2 item 0). |
| 2 | P6.0, P6.10, B, §8 | accepted | `hindsight.service` is a system unit (17 §1), 17 worked without sudo; added the `sudo -n` check, `install-root.sh`, the user-unit variant, Q10, R15. |
| 3 | G6.6 / P6.14 | accepted | A single fixed bug would keep G6.6 red forever; added `resolved.yaml` and a clean window of ≥ 7 days from the last HTTP/queue rollout. |
| 4 | P6.2, G6.2 | accepted | In `replay` the repeat after `kill -9` is an `extra_call` (14 §7.5), H4 needs a 500 injection, H5's reference has `retry_count+1` (07 §5) → step 0 recording Python→Python with the P4.2 `faults.yaml`, a dependency on P4.2. |
| 5 | P6.15, G6.9, DV6-06 | accepted | The evals import the bank inside the test and delete it (`retrieval.py:209-226`, `test_reflect.py:410-412`, `conftest.py:90`), `evals/hermes` runs plugin 2.0.0 and needs Docker → the `seed-then-recall.py` runner, `evals/reflect` only with transfer, `evals/hermes` excluded (DV6-13). |
| 6 | G6.8, P6.11 | accepted | With sd ≈ 0.63 and n = 100 the half-width is ≈ 0.12 > 0.10 (06 §12 R2: temperature 0.9) → a power calculation in P6.11 item 4, (question, day) pairs ≥ max(300, n), the same for R1. |
| 7 | P6.7/M5 vs P0.23 | accepted | P0.23 divides the intersection by 10, P6.7 by the size of the larger list (phase-0 P0.23) → one formula, `C0` is recomputed from the raw lists. |
| 8 | P6.11 vs G6.7 R1 | accepted | A 24 h calibration covered ≈ half of the window's volume; added volume as in the window, the "retained since the snapshot" strata and an explicit "the twin and the calibration are unpatched Python" (DV6-14). |
| 9 | B.2 items 3–6, P6.4 | accepted | A retain between the drain/snapshot and the stop changes the DB, and the plugin resends a 502 only with the next retain (`_run_retains`, `_RETAIN_MAX_ATTEMPTS = 5`) → the `hsshadow hold` mode during cutover and rollback (DV6-15). |
| 10 | §1.3, P6.4 | accepted | Hermes waits for retains only on the primary (15 §6 row 4), tool-retain without `operation_id`/`document_id` (row 3) → bank synchronization per target, `unsynced`, polling by the id from the target's response, document ids out of the keys. |
| 11 | P6.16, G6.1, P6.10 | accepted | `gate.sh pre-cutover` read MAC-ONLY data, the judge selftest required live Gemini, nspawn in a sandbox without Docker is doubtful → counter inputs, selftest on the cache (live — in P6.11), real systemd — MAC-ONLY in P6.12. |
| 12 | P6.9, M7, G6.11, B.3 | accepted | I9 — only after quiet, I3/I4 are snapshots (07 §12), link probing on HNSW `ef_search=60` (05 §3) → `always`/`quiescent` sets with a driver pause, FC-1 report-only until checked in P6.11 item 6. |
| 13 | P6.8 | accepted | A context from the recall of only the twin biases the verdict → the union of both servers' top-20 + source session texts, the same for `J0`. |
| 14 | M9 / Q3 | accepted | The prod-Python and twin DBs diverge (synthetic data, different LLM answers), organic traffic is almost empty (17 F6) → Q3 by `d7-impact.json` and the single-snapshot run (P6.11 item 5), M9 for reference. |
| 15 | P6.1 | accepted | `replay` answers 403 to unrecorded requests (14 §7.5) → the `exact-mock` profile (MockLLM + devstub). |
| 16 | §2, §4.1 | accepted | The phase-4 plan exists (G4-prod, P4.2), phase 5 has milestone 5A, the shadow-opening condition is put in one place; added the edge P6.3 → P6.2. |
| 17 | G6.10, B.2 item 8 | accepted | Prod pg0 has no `log_statement=ddl` (17 §1), turning it on means changing prod → the DDL log check is removed (schema dump equality remains), the canary is deleted after the bank's queue is empty. |
| 18 | P6.10, P6.13 | accepted | A oneshot without `RemainAfterExit` loses the daemonized postgres; added `RemainAfterExit=yes`/`ExecStop`, DB pool limits (default 100, `config.py:2297`), a test in real systemd in P6.12. |
| 19 | P6.14, P6.6 | accepted | 17 §6 counts recalls (33 on the first day), there are only 8 retains (17 §3.6); analysis recomputed as 0.25 agent-days per shadow day, the reserve is recomputed after 3 days, the synthetic rate is derived from power. |
| 20 | P6.20, DV6-10, D8 | accepted | The migration overlay changes D8, and the 1.3.0 snapshot was captured by PG 18.1 (03 §9) → Appendix A item 10, both sides of the dump by one `pg_dump` 18.7. |
| 21 | P6.0 | accepted | Python reads `.env` with `override=True` (13 §8), Go only `EnvironmentFile` → a `WorkingDirectory`/`.env` check and a `check-config` refusal. |
| 22 | G6.9 | accepted | AMB P0.26 is a single run from weeks ago, model and judge drift enter the comparison → Python AMB anew in one window with Go; the Python set for recall cases — those passed in all runs. |

Result of the re-estimate after the review: ≈35 agent-days (was ≈29), ≈6–7 calendar weeks; ≈5.3k lines of Go + 2.45k lines of
tests + ~1.7k lines of Python/sh/SQL (was 4.9k + 2.35k + 1.4k).
