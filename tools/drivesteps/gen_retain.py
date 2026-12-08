"""Writes testdata/drive/retain/*.json, the hsrun drive steps files of plan tasks P2.27a+ (retain_batch).

python3 -I tools/drivesteps/gen_retain.py [--check]

The recovery document is longer than one 3000-character chunk, so the files are generated rather than written
by hand. --check fails when a file on disk differs from what this writes.
"""

import json
import pathlib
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


FILES = {
    "short.json": short_file,
    "recovery.json": recovery_file,
    "append.json": append_file,
    "multichunk.json": multichunk_file,
    "chunkfail.json": chunkfail_file,
}


def main():
    check = "--check" in sys.argv[1:]
    OUT.mkdir(parents=True, exist_ok=True)
    stale = []
    for name, build in FILES.items():
        text = json.dumps(build(), ensure_ascii=False, indent=1) + "\n"
        path = OUT / name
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
