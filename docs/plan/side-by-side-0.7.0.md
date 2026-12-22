# Plan for v0.7.0: the port and Hindsight side by side

**Goal.** Someone who uses knowledge banks, attachments, file upload, export, import or clone can switch now. The port
answers everything it can; Hindsight 1.4.0 runs behind it on the same database and answers the rest. The client sees one
server on one address.

**Measure of success.** Hindsight's own system tests for 1.4.0 against the pair: from 455 of 569 to about 517.

| Group of the 114 tests that are out of scope today | Tests | In v0.7.0 |
|---|---|---|
| Knowledge banks, also over MCP and in reflect | 27 | yes |
| Export, import, clone | 18 | yes |
| Attachments and file upload | 17 | yes |
| Extensions written in Python | 19 | no: they decide inside every request |
| Decision model, `typesafe` reranker | 27 | no: a server setting that changes recall, reflect and consolidation, so Python would answer nearly everything |
| Local ONNX models, three LLM sign-ins, tracing | 6 | no |

## What exists

- `hsfront`, a proxy in front of both servers. It sends a request to Python when the port answers 501. The family server ran
  this way until 2026-12-18.
- A worker that takes only the tasks it can run (`HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY`), tested under load and with kills
  next to a Python worker.

What is missing:

1. The port answers 404 or "switched off" on 30 routes, not 501. Nothing reaches Python unless each route is listed by hand.
2. Some requests are missing only in part: a retain with an image, a reflect that reads a knowledge bank, a recall whose
   memories have attachments. Today these are refused or answered without the attachment.
3. It takes three processes and several settings that must agree.
4. No test runs the pair on 1.4.0.

## Decision: the proxy moves into the server

One new setting, `HINDSIGHT_GO_PYTHON_URL=http://127.0.0.1:8889`. If it is set, the port sends what it lacks to that address.
Without it nothing changes.

| | In the server (chosen) | `hsfront` as today |
|---|---|---|
| Processes | 2 | 3 |
| Choice of side | from the route table and the request, before any work | try the port, repeat on 501 |
| Large uploads | streamed | held in memory, up to 600 MB |
| Partly supported requests | possible, the server knows the bank | not possible |

`hsfront` stays for one more release, then it goes.

## Rules

- **One side per request.** The choice is made before the first write. A request is never repeated on the other side.
- **Python is down:** its routes answer 502 with a clear text, everything else works. `/health` stays the port's own.
- **Same version only.** At startup the port asks Python's `/version`. Another version than 1.4.0 is an error that names both.
- **One owner per background job.** The port runs the tasks and sweeps it has. Python runs the other 8 task types and the
  sweep of attachments.
- **Sign-in is checked by the side that answers.** The headers are passed on unchanged.

## Stages

**0. Measure first.** Run the 62 tests above, and the 455, against the pair with `hsfront` and all 30 routes listed. This shows
which tests need more than routing, before any code is written.
→ Done when each failing test has a cause.

**1. Whole routes.** The setting, the streaming proxy, the 30 routes, `/mcp/kb/…`, the version check, 502.
→ Done when the tests of export, import, clone and knowledge banks pass, and the 455 still pass.

**2. Requests that are missing in part.** Retain and its dry run with content blocks; reads, recall and reflect in a bank that has
attachments; reflect and mental models that use a knowledge bank. A bank without attachments must not pay for the check.
→ Done when the attachment tests pass and the benchmark shows no slower recall.

**3. Background work.** The worker limits itself when the setting is on; a consolidation or refresh that needs something missing goes
to Python; sweeps have one owner; deleting a document or a bank also removes its files.
→ Done when the load test with kills passes on 1.4.0 with all 15 task types and no task is lost or run twice.

**4. Switching.** `/version` reports the features of the pair, so the web UI shows its hidden pages. `check-switch` says "goes to
Python" where it says "you lose" today. A profile in the Compose file starts the pair. A chapter in the migration guide, with
the way back.
→ Done when a fresh Compose start and a switch of an existing database both work by following the guide.

**5. Release.** All checks, a benchmark with and without the setting, notes.

Stages 1 and 2 touch the same code and run one after the other. Stage 3 can run next to them. Stage 4 needs 1 to 3.

## Risks

- **Caches.** Python caches a bank's settings for a while. A change made through the port reaches Python late. To measure in
  stage 0; the fix may be to send settings changes to both.
- **Memory.** The pair needs Python's 360 to 450 MB on top. The guide has to say so: this is a bridge, not a saving.
- **Connections.** Both servers keep a pool on one Postgres. The guide gives numbers for both.
- **Consolidation of memories with attachments** may need Python for whole banks. Stage 0 shows how often.

## Not in this release

The features themselves. Each one ported later takes its routes back from Python, and the last one makes the second server
unnecessary.
