"""Writes testdata/drive/entry/*.json, the hsrun drive steps files of plan task P2.29 (the retain entry
retain_batch_async and the async_operations lifecycle).

python3 -I tools/drivesteps/gen_entry.py [--check]

--check fails when a file on disk differs from what this writes.
"""

import importlib.util
import itertools
import json
import pathlib
import sys

HERE = pathlib.Path(__file__).resolve().parent
OUT = HERE.parents[1] / "testdata" / "drive" / "entry"
ROOT = HERE.parents[1]

_spec = importlib.util.spec_from_file_location("gen_retain", HERE / "gen_retain.py")
gen_retain = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gen_retain)

step, sql, clock, dt = gen_retain.step, gen_retain.sql, gen_retain.clock, gen_retain.dt

WEBHOOK_ENV = {
    "HINDSIGHT_API_WEBHOOK_URL": "http://127.0.0.1:9/hook",
    "HINDSIGHT_API_WEBHOOK_EVENT_TYPES": "retain.completed",
    "HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS": "127.0.0.1",
}

FAIL_MSG = "RuntimeError: boom"
FAIL_TB = "Traceback line"
FAILED_TEXT = FAIL_MSG + "\n\nTraceback:\n" + FAIL_TB


def op_id(n):
    return f"00000000-0000-4000-8000-{n:012x}"


def q(s):
    return "'" + s.replace("'", "''") + "'"


def processing_op(name, bank, op, op_type="retain", metadata="{}"):
    return sql(name, "INSERT INTO async_operations (operation_id, bank_id, operation_type, status, worker_id, claimed_at, "
               f"task_payload, result_metadata) VALUES ('{op}', '{bank}', '{op_type}', 'processing', 'drive', now(), "
               f"'{{}}'::jsonb, {q(metadata)}::jsonb)")


def mark_completed(name, op):
    return step(name, "engine._mark_operation_completed", operation_id=op)


def mark_failed(name, op):
    return step(name, "engine._mark_operation_failed", operation_id=op, error_message=FAIL_MSG, error_traceback=FAIL_TB)


STATES = ["completed", "failed", "cancelled", "processing"]


def lifecycle_cases():
    n = 0
    for size in (2, 3):
        for states in itertools.product(STATES, repeat=size):
            yield n, size, states
            n += 1


def lifecycle_seed(bank):
    rows = []
    for n, size, states in lifecycle_cases():
        parent = op_id(0x1000 * (n + 1))
        rows.append(f"('{parent}', '{bank}', 'batch_retain', 'pending', "
                    f"'{{\"items_count\": {size}, \"total_tokens\": 30, \"num_sub_batches\": {size}, \"is_parent\": true}}', "
                    "NULL, NULL, NULL, NULL)")
        for k, s in enumerate(states):
            child = op_id(0x1000 * (n + 1) + k + 1)
            md = {"items_count": 1, "parent_operation_id": parent, "sub_batch_index": k + 1, "total_sub_batches": size}
            if s == "completed":
                md.update({"unit_ids_count": k + 2, "extraction_errors_count": k % 2, "extraction_errors_sample": [f"e{k}"]})
            if s == "processing":
                md.update({"extraction_errors_count": 1, "extraction_errors_sample": [f"p{k}"]})
            err = q(FAILED_TEXT) if s == "failed" else "NULL"
            worker, claimed = ("NULL", "NULL") if s == "cancelled" else ("'w'", "now()")
            completed = "now()" if s == "completed" else "NULL"
            rows.append(f"('{child}', '{bank}', 'retain', '{s}', {q(json.dumps(md))}, {err}, {worker}, {claimed}, {completed})")
    return ("INSERT INTO async_operations (operation_id, bank_id, operation_type, status, result_metadata, error_message, "
            "worker_id, claimed_at, completed_at) VALUES\n" + ",\n".join(rows))


def lifecycle_file(name, env, description):
    bank = "op-life"
    steps = [step("bank", "ensure_bank", bank_id=bank), sql("seed", lifecycle_seed(bank), dump=True)]
    for n, size, states in lifecycle_cases():
        first = None
        for k, s in enumerate(states):
            if s != "processing":
                continue
            child = op_id(0x1000 * (n + 1) + k + 1)
            if (n + k) % 2 == 0:
                steps.append(mark_completed(f"c{n:02d}-k{k}-complete", child))
            else:
                steps.append(mark_failed(f"c{n:02d}-k{k}-fail", child))
            first = first or child
        if first:
            steps.append(mark_completed(f"c{n:02d}-again", first))
    single = op_id(0xF0001)
    steps += [
        processing_op("single-op", bank, single,
                      metadata='{"items_count": 2, "extraction_errors_count": 2, "extraction_errors_sample": ["x", "y"]}'),
        step("single-progress", "engine._write_operation_progress", operation_id=single, stage="storing", processed=1,
             total=2, detail={"facts_committed": 3}),
        step("single-outcome", "engine._write_retain_outcome_metadata", operation_id=single,
             unit_ids=[["00000000-0000-4000-8000-0000000a0001"], []]),
        step("alive-processing", "engine._check_op_alive", operation_id=single),
        mark_completed("single-complete", single),
        mark_completed("single-complete-again", single),
        mark_failed("single-fail-after", single),
        step("alive-missing", "engine._check_op_alive", operation_id=op_id(0xFFFFF)),
        step("alive-cancelled", "engine._check_op_alive", operation_id=op_id(0x1000 * 3 + 1)),
        step("alive-bad-id", "engine._check_op_alive", operation_id="not-a-uuid"),
        mark_completed("missing-complete", op_id(0xFFFFE)),
        step("outcome-no-op", "engine._write_retain_outcome_metadata", operation_id=None, unit_ids=[["x"]]),
        step("dump", "dump"),
    ]
    for i, s in enumerate(steps, 1):
        s["name"] = f"{i:03d}-{s['name']}"
    out = {"name": name, "description": description, "steps": steps}
    if env:
        out["env"] = env
    return out


def lifecycle():
    return lifecycle_file(
        "entry-lifecycle", None,
        "P2.29 (10 §15 p.4): every combination of 2-3 children in {completed, failed, cancelled, processing} under a "
        "pending batch_retain parent; each processing child is marked completed or failed (alternating), then the "
        "first one is marked completed again (guarded, no second rollup). All failed children carry one message, so "
        "the parent's summary has no tie. Then one operation: progress, outcome metadata merged over the recorded "
        "extraction errors, completion, the guards, liveness of live/missing/cancelled/bad ids.")


def lifecycle_fail_on_errors():
    return lifecycle_file(
        "entry-lifecycle-fail-on-errors", {"HINDSIGHT_API_FAIL_ON_EXTRACTION_ERRORS": "true"},
        "P2.29: the lifecycle file with HINDSIGHT_API_FAIL_ON_EXTRACTION_ERRORS=true: a child or operation whose "
        "result_metadata counts extraction errors is marked failed (with completed_at) instead of completed.")


ENTRY_CORPUS = ["R04", "R06", "R07", "R10", "R11", "R12", "R18", "R47", "R50"]


def corpus_file(path):
    import yaml

    sc = yaml.safe_load(path.read_text(encoding="utf-8"))
    steps, banks, n = [], [], 0
    env = None
    if "webhook" in (sc.get("tags") or []):
        env = WEBHOOK_ENV

    def add(s):
        nonlocal n
        n += 1
        s["name"] = f"{n:02d}-{s['name']}"
        steps.append(s)

    ops = set()
    for name, bank, body in gen_retain.corpus_retains(sc):
        if name == "clock":
            add(clock("clock", body))
            continue
        if body.get("operation_id") is not None:
            if body["operation_id"] in ops:
                continue
            ops.add(body["operation_id"])
        if bank not in banks:
            banks.append(bank)
            add(step("bank", "ensure_bank", bank_id=bank))
        kw = {"outbox": True}
        if body.get("document_tags") is not None:
            kw["document_tags"] = body["document_tags"]
        op = None
        if body.get("async"):
            op = body.get("operation_id") or op_id(int(sc["name"][1:3]) * 1000 + n)
            add(processing_op("operation", bank, op))
            kw["operation_id"] = op
        else:
            kw["return_usage"] = True
        add(step(name, "retain_batch_async", dump=True, bank_id=bank, contents=gen_retain.content_dicts(body["items"]), **kw))
        if op:
            add(mark_completed("complete", op))
    add(step("invariants", "invariants"))
    out = {
        "name": "entry-corpus-" + sc["name"],
        "description": f"P2.29: the accepted retain requests of corpus/retain/{path.name} through retain_batch_async "
        "with the retain.completed outbox factory, as the worker (async: a processing operation row, then completion) "
        "and the sync HTTP path (return_usage) call it; then the invariants.",
        "steps": steps,
    }
    if env:
        out["env"] = env
    return out


def corpus_files():
    out = {}
    for path in sorted((ROOT / "corpus" / "retain").glob("R*.yaml")):
        if path.name[:3] in ENTRY_CORPUS:
            out[f"corpus/{path.name[:3]}.json"] = lambda p=path: corpus_file(p)
    return out


NOTES = [
    "Ilse Brandt repainted the fence of the allotment garden on Saturday.",
    "Jonas Weber borrowed the lawn mower from the allotment shed.",
    "The allotment club meets every first Monday in the community room.",
    "Mira Koch planted three rows of beans next to the compost heap.",
    "Rainwater from the shed roof now fills two blue barrels.",
]


def long_doc(n):
    return gen_retain.long_text(gen_retain.CHRONICLE, n, "garden")


def split_file():
    bank = "en-split"
    op = op_id(0xE0001)
    cancelled = op_id(0xE0002)
    cancelled_groups = op_id(0xE0003)
    return {
        "name": "entry-split",
        "description": "P2.29 (10 §9.1-9.3, §15 p.6): retain_batch_tokens=300 so retain_batch_async splits. Packed "
        "multi-item sub-batches, an oversized single item sliced per chunk run under one operation (progress, "
        "checkpoints, outcome), an oversized append onto a stored document (append base, prepended chunk count), "
        "items sharing a document id (one pass per document, a webhook row per document), batch-level document_id "
        "and document_tags, sanitized items and blank caller entities, a cancelled operation (no writes, no outcome) "
        "in both paths, an append without a document id (InvalidRetainRequestError), and malformed caller entities "
        "(AttributeError, TypeError).",
        "env": {"HINDSIGHT_API_RETAIN_BATCH_TOKENS": "300", **WEBHOOK_ENV},
        "steps": [
            step("01-bank", "ensure_bank", bank_id=bank),
            step("02-packed", "retain_batch_async", dump=True, bank_id=bank, outbox=True, return_usage=True, contents=[
                {"content": (t + " ") * 6, "event_date": dt(f"2026-04-0{i + 1}T09:00:00+02:00"), "document_id": f"note-{i}",
                 "tags": ["garden"]} for i, t in enumerate(NOTES)]),
            clock("03-clock", "1h"),
            processing_op("04-operation", bank, op),
            step("05-oversized", "retain_batch_async", dump=True, bank_id=bank, outbox=True, operation_id=op, contents=[
                {"content": long_doc(3), "event_date": dt("2026-04-10T09:00:00+02:00"), "document_id": "garden-log",
                 "context": "log"}]),
            mark_completed("06-complete", op),
            clock("07-clock", "1h"),
            step("08-oversized-append", "retain_batch_async", dump=True, bank_id=bank, outbox=True, contents=[
                {"content": long_doc(2), "event_date": dt("2026-04-11T09:00:00+02:00"), "document_id": "garden-log",
                 "update_mode": "append"}]),
            clock("09-clock", "1h"),
            step("10-shared-documents", "retain_batch_async", dump=True, bank_id=bank, outbox=True, contents=[
                {"content": NOTES[0], "document_id": "shed"},
                {"content": NOTES[1]},
                {"content": NOTES[2], "document_id": "shed", "tags": ["club"]},
                {"content": NOTES[3], "document_id": "beans"}]),
            clock("11-clock", "1h"),
            step("12-batch-document-id", "retain_batch_async", dump=True, bank_id=bank, outbox=True,
                 document_id="minutes", document_tags=["club"], contents=[
                     {"content": "Minutes: Ilse\u0000 Brandt chairs the meeting.", "entities": [
                         {"text": "Ilse Brandt", "type": None}, {"text": "  ", "type": "PERSON"}, {"text": None}]},
                     {"content": None, "document_id": None},
                     {"content": NOTES[4]}]),
            processing_op("13-cancelled-op", bank, cancelled),
            sql("14-cancel", f"UPDATE async_operations SET status = 'cancelled' WHERE operation_id = '{cancelled}'"),
            step("15-cancelled-split", "retain_batch_async", dump=True, bank_id=bank, outbox=True, operation_id=cancelled,
                 contents=[{"content": long_doc(2), "document_id": "never"}]),
            processing_op("16-cancelled-op-2", bank, cancelled_groups),
            sql("17-cancel-2", f"UPDATE async_operations SET status = 'cancelled' WHERE operation_id = '{cancelled_groups}'"),
            step("18-cancelled-groups", "retain_batch_async", dump=True, bank_id=bank, outbox=True,
                 operation_id=cancelled_groups,
                 contents=[{"content": NOTES[0], "document_id": "dup"}, {"content": NOTES[1], "document_id": "dup"}]),
            {**step("19-append-without-id", "retain_batch_async", bank_id=bank, contents=[
                {"content": NOTES[2], "update_mode": "append"}]), "expect": "error"},
            step("20-empty", "retain_batch_async", bank_id=bank, contents=[]),
            {**step("21-entity-not-object", "retain_batch_async", bank_id=bank, contents=[
                {"content": NOTES[0], "entities": [{"text": "Ilse Brandt"}, "Ilse"]}]), "expect": "error"},
            {**step("22-entity-text-not-string", "retain_batch_async", bank_id=bank, contents=[
                {"content": NOTES[0], "entities": [{"text": 7}]}]), "expect": "error"},
            {**step("23-entities-not-iterable", "retain_batch_async", bank_id=bank, contents=[
                {"content": NOTES[0], "entities": 7}]), "expect": "error"},
            step("24-invariants", "invariants"),
        ],
    }


FILES = {
    "lifecycle.json": lifecycle,
    "lifecycle-fail-on-errors.json": lifecycle_fail_on_errors,
    "split.json": split_file,
    **corpus_files(),
}


def main():
    check = "--check" in sys.argv[1:]
    stale = []
    for name, build in FILES.items():
        text = json.dumps(build(), ensure_ascii=False, indent=1) + "\n"
        path = OUT / name
        path.parent.mkdir(parents=True, exist_ok=True)
        if check:
            if not path.exists() or path.read_text(encoding="utf-8") != text:
                stale.append(name)
        else:
            path.write_text(text, encoding="utf-8")
    if stale:
        print("stale: " + ", ".join(stale), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
