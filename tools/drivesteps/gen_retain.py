"""Writes testdata/drive/retain/*.json, the hsrun drive steps files of plan tasks P2.27a+ (retain_batch).

python3 -I tools/drivesteps/gen_retain.py [--check]

The recovery document is longer than one 3000-character chunk, so the files are generated rather than written
by hand. --check fails when a file on disk differs from what this writes.
"""

import datetime
import json
import pathlib
import re
import sys

OUT = pathlib.Path(__file__).resolve().parents[2] / "testdata" / "drive" / "retain"


def dt(s):
    return {"$dt": s}


def step(name, op, dump=False, **args):
    s = {"name": name, "op": op, "args": args}
    if dump:
        s["dump"] = True
    return s


def retain(name, bank, contents, dump=True, **kw):
    return step(name, "retain_batch", dump=dump, bank_id=bank, contents=contents, **kw)


def clock(name, by):
    return step(name, "advance_clock", by=by)


def sql(name, text, dump=False):
    return step(name, "sql", dump=dump, sql=text)


def short_file():
    bank = "rb-short"
    return {
        "name": "retain-short",
        "description": "P2.27a: one-batch retain_batch of short items (R02, R01 shape): a named document with tags "
        "and context, a document id generated for an item without one, then a replace of the named document with an "
        "undated item (delta falls back to streaming, prior chunk dates are read, the old units are swept).",
        "steps": [
            step("01-bank", "ensure_bank", bank_id=bank),
            retain("02-retain", bank, [{
                "content": "Вера Мельник договорилась с соседом Глебом Ткачом, что он будет поливать её помидоры, "
                "пока она в отпуске в Казани.",
                "event_date": dt("2026-02-26T19:05:00+03:00"), "document_id": "garden-ru", "tags": ["garden"],
                "context": "chat"}]),
            retain("03-retain-no-id", bank, [{
                "content": "Martin Keller repaired the bakery oven on Tuesday. The bakery reopened on Wednesday morning.",
                "event_date": dt("2026-03-03T08:30:00+01:00"), "metadata": {"source": "note"}}]),
            clock("04-clock", "1h"),
            retain("05-replace", bank, [{
                "content": "Вера Мельник вернулась из Казани. Глеб Ткач отдал ей ключи от теплицы.",
                "document_id": "garden-ru", "tags": ["garden"]}]),
        ],
    }


BAKERY = [
    "Анна Соколова открыла маленькую пекарню на улице Гоголя в Твери весной две тысячи двадцать пятого года",
    "Её брат Павел Соколов помогал с ремонтом помещения и собрал прилавок из старых дубовых досок",
    "Первые недели покупателей было мало, и Анна раздавала пробные булочки прохожим у остановки",
    "Летом пекарня начала поставлять хлеб в соседнее кафе, которым владеет Ирина Белова",
    "Осенью Анна наняла помощника по имени Тимур Ахметов, который раньше работал кондитером в Казани",
]


def bakery_text():
    out, i = [], 0
    while sum(len(s) + 1 for s in out) < 3600:
        out.append(f"{BAKERY[i % len(BAKERY)]} (запись {i + 1}).")
        i += 1
    return " ".join(out)


def recovery_file():
    bank = "rb-rec"
    item = {"content": bakery_text(), "event_date": dt("2026-01-15T10:00:00+03:00"), "document_id": "bakery"}
    return {
        "name": "retain-recovery",
        "description": "P2.27a: a two-chunk document whose second chunk is removed as if the retain died after the "
        "first batch; the resumed slice (is_first_batch=false, same body) skips the stored chunk and writes the "
        "other under the recovery upsert, and a second resume finds every chunk stored and only refreshes the "
        "document row in the fallback transaction.",
        "steps": [
            step("01-bank", "ensure_bank", bank_id=bank),
            retain("02-retain", bank, [item]),
            sql("03-drop-units", "DELETE FROM memory_units WHERE chunk_id = 'rb-rec_bakery_1'"),
            sql("04-drop-chunk", "DELETE FROM chunks WHERE chunk_id = 'rb-rec_bakery_1'", dump=True),
            clock("05-clock", "1h"),
            retain("06-resume", bank, [item], is_first_batch=False),
            retain("07-resume-again", bank, [item], is_first_batch=False),
        ],
    }


def append_file():
    bank = "rb-app"
    return {
        "name": "retain-append",
        "description": "P2.27a: append x1 (R13): the stored text is prepended, the single chunk changes so delta "
        "falls back to streaming, and the first write checks the append base under the row lock; then an append to "
        "a document that does not exist yet (R14, base __pending__).",
        "steps": [
            step("01-bank", "ensure_bank", bank_id=bank),
            retain("02-retain", bank, [{
                "content": "Дневник поездки: Дарья Гончар забронировала гостиницу в Суздале на майские праздники.",
                "event_date": dt("2026-02-20T21:00:00+03:00"), "document_id": "suzdal-trip", "tags": ["trip"]}]),
            clock("03-clock", "1h"),
            retain("04-append", bank, [{
                "content": "Дневник поездки: Егор Марчук поедет с ней и возьмёт машину у брата.",
                "event_date": dt("2026-02-20T22:00:00+03:00"), "document_id": "suzdal-trip", "tags": ["trip"],
                "update_mode": "append"}]),
            retain("05-append-new", bank, [{
                "content": "Packing list: Lena Hoffmann brings the tent and the stove.",
                "event_date": dt("2026-02-21T09:00:00+01:00"), "document_id": "packing", "update_mode": "append"}]),
        ],
    }


CHRONICLE = [
    "Olga Berg restored the old mill on the Wupper river in the spring",
    "Her cousin Felix Berg rebuilt the water wheel from oak he bought in Solingen",
    "The village council under mayor Hans Kremer granted the mill a heritage permit",
    "In summer the mill hosted a market where Clara Novak sold rye bread",
    "By autumn Olga Berg trained two apprentices, Jonas Weber and Mira Schulz",
    "A storm in November damaged the roof and Felix Berg repaired it within a week",
    "The regional paper Rheinische Post wrote a long article about the mill",
]


def paragraph(lines, start, tag, size=1400):
    out, i = [], start
    while sum(len(s) + 1 for s in out) < size:
        out.append(f"{lines[i % len(lines)]} ({tag} {i + 1}).")
        i += 1
    return " ".join(out), i


def long_text(lines, chunks, tag, mark=None):
    """Two ~1400-character paragraphs per 3000-character chunk; mark opens the paragraphs of chunk 1."""
    paras, i = [], 0
    for c in range(chunks):
        for _ in range(2):
            p, i = paragraph(lines, i, tag)
            if mark is not None and c == 1:
                p = f"{mark}. {p}"
            paras.append(p)
    return "\n\n".join(paras)


def dialog_text(turns):
    speakers = ["Lena Hoffmann", "Tom Richter"]
    out = []
    for i in range(turns):
        out.append({"role": "user" if i % 2 == 0 else "assistant",
                    "content": f"{speakers[i % 2]}: {CHRONICLE[i % len(CHRONICLE)]}, and we talked about it again on "
                    f"day {i + 1} of the trip while walking from the station to the harbour past the old warehouses."})
    return json.dumps(out, ensure_ascii=False)


def batch_size(name, bank, n):
    return sql(name, f"UPDATE banks SET config = '{{\"retain_chunk_batch_size\": {n}}}'::jsonb WHERE bank_id = '{bank}'")


def multichunk_file():
    bank = "rb-multi"
    return {
        "name": "retain-multichunk",
        "description": "P2.27b: streaming retain of documents longer than one chunk with retain_chunk_batch_size=2, "
        "so the consumer writes several batches in chunk order: 5 chunks (batches 2+2+1, the last one is_last), "
        "a JSON dialog split into conversation chunks, and 4 chunks (the last batch lands on the boundary, so "
        "document tracking and the outbox run in their own transactions after the consumer).",
        "steps": [
            step("01-bank", "ensure_bank", bank_id=bank),
            batch_size("02-batch-size", bank, 2),
            retain("03-five-chunks", bank, [{
                "content": long_text(CHRONICLE, 5, "entry"), "event_date": dt("2026-03-10T09:00:00+01:00"),
                "document_id": "mill-chronicle", "tags": ["mill"], "context": "chronicle"}]),
            clock("04-clock", "1h"),
            retain("05-dialog", bank, [{
                "content": dialog_text(40), "event_date": dt("2026-03-11T18:00:00+01:00"),
                "document_id": "trip-dialog", "context": "conversation"}]),
            clock("06-clock", "1h"),
            retain("07-four-chunks", bank, [{
                "content": long_text(CHRONICLE[3:] + CHRONICLE[:3], 4, "note"),
                "event_date": dt("2026-03-12T07:30:00+01:00"), "document_id": "mill-notes"}]),
        ],
    }


def chunkfail_file():
    bank = "rb-fail"
    failing = retain("06-replace-fails", bank, [{
        "content": long_text(CHRONICLE[2:] + CHRONICLE[:2], 5, "rev", mark="MARKER-FAIL"),
        "event_date": dt("2026-04-02T10:00:00+02:00"), "document_id": "mill", "tags": ["mill"]}])
    failing["expect"] = "error"
    return {
        "name": "retain-chunkfail",
        "description": "P2.27b: a chunk that fails to extract (MockLLM sticky exception from the call whose prompt "
        "carries the marker, chunk 1 of 5, batch size 2) fails the retain and no batch is written after it: the "
        "replaced document keeps its previous version; after the mock is reset the same replace goes through.",
        "steps": [
            step("01-bank", "ensure_bank", bank_id=bank),
            batch_size("02-batch-size", bank, 2),
            retain("03-retain", bank, [{
                "content": long_text(CHRONICLE, 3, "entry"), "event_date": dt("2026-04-01T10:00:00+02:00"),
                "document_id": "mill", "tags": ["mill"]}]),
            clock("04-clock", "1h"),
            step("05-fail-on", "mock_llm_fail_on", marker="MARKER-FAIL", message="mock: extraction failed"),
            failing,
            step("07-reset", "mock_llm_reset"),
            clock("08-clock", "1h"),
            retain("09-replace", bank, [{
                "content": long_text(CHRONICLE[2:] + CHRONICLE[:2], 5, "rev"),
                "event_date": dt("2026-04-02T10:00:00+02:00"), "document_id": "mill", "tags": ["mill"]}]),
        ],
    }


def ann_parallel_file():
    bank = "rb-ann"
    return {
        "name": "retain-ann-parallel",
        "description": "P2.27c: one document of 110 chunks, more than 1000 committed units, so the final semantic ANN "
        "runs its seeds in two probes (1000 + the rest) at once, each on its own connection.",
        "steps": [
            step("01-bank", "ensure_bank", bank_id=bank),
            retain("02-retain", bank, [{
                "content": long_text(CHRONICLE, 110, "log"), "event_date": dt("2026-05-04T08:00:00+02:00"),
                "document_id": "mill-log"}]),
            step("03-invariants", "invariants"),
        ],
    }


def delta_text(chunks, edited=(), tag="entry"):
    """Two ~1400-character paragraphs per 3000-character chunk; the paragraphs of the chunks in edited are
    rewritten, so those chunks change and the others keep their text."""
    paras, i = [], 0
    for c in range(chunks):
        for _ in range(2):
            p, i = paragraph(CHRONICLE, i, tag)
            if c in edited:
                p, _ = paragraph(CHRONICLE[3:] + CHRONICLE[:3], i, "rev")
            paras.append(p)
    return "\n\n".join(paras)


def delta_file():
    bank = "rb-delta"
    base = {"event_date": dt("2026-06-01T09:00:00+02:00"), "document_id": "mill-ledger", "tags": ["mill"],
            "context": "ledger"}
    relabelled = {**base, "tags": ["mill", "ledger"], "observation_scopes": "per_tag"}
    short = "Hanna Vogt repaired the sluice gate of the mill pond in June."
    tail = "Hanna Vogt also oiled the wheel bearings."
    return {
        "name": "retain-delta",
        "description": "P2.28: the delta path with retain_chunk_batch_size=2. A 4-chunk document, then the same with "
        "chunks 1 and 3 rewritten and two chunks added (changed [1, 3], new [4, 5]: two delta batches that each "
        "commit their chunks and facts, the last one moving the document); the same body with other tags, metadata "
        "and observation scopes (metadata-only: the survivors are relabelled and rescoped); the last chunk dropped "
        "(removed only: one empty batch that deletes it); a one-chunk document retained as the first slice of an "
        "oversized body that strictly appends it (no chunk unchanged: metadata-only, the stored chunk kept).",
        "steps": [
            step("01-bank", "ensure_bank", bank_id=bank),
            batch_size("02-batch-size", bank, 2),
            retain("03-retain", bank, [{"content": delta_text(4), **base}]),
            clock("04-clock", "1h"),
            retain("05-delta-two-batches", bank, [{"content": delta_text(6, edited=(1, 3)), **base}]),
            clock("06-clock", "1h"),
            retain("07-metadata-only", bank, [{"content": delta_text(6, edited=(1, 3)), **relabelled,
                                               "metadata": {"source": "scan", "gap": None}}]),
            clock("08-clock", "1h"),
            retain("09-shrink", bank, [{"content": delta_text(5, edited=(1, 3)), **relabelled}]),
            clock("10-clock", "1h"),
            retain("11-short", bank, [{"content": short, "event_date": dt("2026-06-02T09:00:00+02:00"),
                                       "document_id": "sluice"}]),
            clock("12-clock", "1h"),
            retain("13-oversized-strict-append", bank, [{"content": tail, "event_date": dt("2026-06-02T10:00:00+02:00"),
                                                         "document_id": "sluice"}],
                   full_document_body=short + "\n" + tail),
            step("14-invariants", "invariants"),
        ],
    }


ROOT = OUT.parents[2]
# Every P2.1 scenario except R51 (Memory Defense, P2.33). R47 and R48 run without their webhook
# restart: the drive op has no outbox callback (P2.29); R27's reprocess call is not a retain
# request (P2.30b); the fold scenarios run each append as its own call (the fold is P2.31's).
CORPUS_SKIP_TAGS = set()
CORPUS_SKIP = {"R51-webhook-defense"}
MEMORIES = re.compile(r"^/v1/default/banks/([^/]+)/memories$")


def coerce_tags(v):
    if isinstance(v, str):
        try:
            parsed = json.loads(v)
            if isinstance(parsed, list):
                return parsed
        except ValueError:
            pass
        return [v]
    return v


def event_date(ts):
    """MemoryItem.timestamp as api_retain hands it to the engine; a naive one stays a string,
    which the engine reads in the bank timezone as it reads the naive datetime."""
    if ts == "unset":
        return None
    ts = ts.replace("Z", "+00:00")
    parsed = datetime.datetime.fromisoformat(ts)
    return ts if parsed.tzinfo is None else dt(ts)


def content_dicts(items):
    """api_retain's content dict of each item (one strategy group: the corpus sets no strategy)."""
    out = []
    for it in items:
        c = {"content": it["content"]}
        ts = it.get("timestamp")
        if ts is not None and ts != "":
            c["event_date"] = event_date(ts)
        for k in ("context", "metadata", "document_id"):
            if it.get(k):
                c[k] = it[k]
        if it.get("entities"):
            c["entities"] = [{"text": e["text"], "type": e.get("type") or "CONCEPT"} for e in it["entities"]]
            c["resolve_entities"] = it.get("resolve_entities", True)
        tags = coerce_tags(it.get("tags"))
        if tags:
            c["tags"] = tags
        for k in ("observation_scopes", "update_mode"):
            if it.get(k) is not None:
                c[k] = it[k]
        if it.get("strategy"):
            raise ValueError("strategy groups are not converted")
        out.append(c)
    return out


def corpus_retains(sc):
    """(step name, bank, body) of each accepted retain request of a corpus scenario, plus clock steps."""
    captures = ROOT / "corpus" / "sdk-bodies" / "steps" / (sc["name"] + ".json")
    hermes = json.loads(captures.read_text(encoding="utf-8")) if captures.exists() else {}
    for i, st in enumerate(sc["steps"], 1):
        if "advance_clock" in st:
            yield "clock", None, st["advance_clock"]["by"]
            continue
        if "hermes" in st:
            cap = hermes[f"{i:02d}-{st['name']}"]
            body = json.loads(cap["body"]) if cap["body"] is not None else None
            http = {"method": cap["method"], "path": cap["path"], "body": body}
        else:
            http = st.get("http")
        if not http or http["method"] != "POST" or http.get("expect", 200) >= 300:
            continue
        m = MEMORIES.match(http["path"])
        if m:
            yield st["name"], m.group(1), http["body"]


def corpus_file(path):
    import yaml

    sc = yaml.safe_load(path.read_text(encoding="utf-8"))
    steps, banks, n = [], [], 0

    def add(s):
        nonlocal n
        n += 1
        s["name"] = f"{n:02d}-{s['name']}"
        steps.append(s)

    ops = set()
    for name, bank, body in corpus_retains(sc):
        if name == "clock":
            add(clock("clock", body))
            continue
        if body.get("operation_id") is not None:
            # A resubmitted operation_id is answered from the stored operation and runs nothing.
            if body["operation_id"] in ops:
                continue
            ops.add(body["operation_id"])
        if bank not in banks:
            banks.append(bank)
            add(step("bank", "ensure_bank", bank_id=bank))
        kw = {}
        if body.get("document_tags") is not None:
            kw["document_tags"] = body["document_tags"]
        if body.get("async"):
            op = body.get("operation_id") or f"00000000-0000-4000-8000-{int(sc['name'][1:3]) * 1000 + n:012d}"
            add(sql("operation", "INSERT INTO async_operations (operation_id, bank_id, operation_type, status, "
                    f"worker_id, claimed_at, task_payload) VALUES ('{op}', '{bank}', 'retain', 'processing', "
                    "'drive', now(), '{}'::jsonb)"))
            kw["operation_id"] = op
        add(retain(name, bank, content_dicts(body["items"]), **kw))
    add(step("invariants", "invariants"))
    return {
        "name": "retain-corpus-" + sc["name"],
        "description": f"P2.27c: the accepted retain requests of corpus/retain/{path.name} as retain_batch calls "
        "(api_retain's content dicts; an async request gets a processing operation row so the facts_committed "
        "checkpoint lands), then the invariants.",
        "steps": steps,
    }


def corpus_files():
    out = {}
    for path in sorted((ROOT / "corpus" / "retain").glob("R*.yaml")):
        import yaml

        sc = yaml.safe_load(path.read_text(encoding="utf-8"))
        if CORPUS_SKIP_TAGS & set(sc.get("tags") or []) or sc["name"] in CORPUS_SKIP:
            continue
        out[f"corpus/{sc['name'][:3]}.json"] = lambda p=path: corpus_file(p)
    return out


FILES = {
    "short.json": short_file,
    "recovery.json": recovery_file,
    "append.json": append_file,
    "multichunk.json": multichunk_file,
    "chunkfail.json": chunkfail_file,
    "annparallel.json": ann_parallel_file,
    "delta.json": delta_file,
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
