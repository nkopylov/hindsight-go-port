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


FILES = {
    "short.json": short_file,
    "recovery.json": recovery_file,
    "append.json": append_file,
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
