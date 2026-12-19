"""Golden observation trees for internal/observationtree (plan P4.24).

Run: .venv-ref/bin/python -I tools/pyoracle/obstree_goldens.py [--dumps runs/p023/dumps] [--only NAME] [--reuse-inputs]

--reuse-inputs rebuilds every existing golden from its stored input (no dumps needed, e.g. after a version bump).

Writes testdata/obstree/<name>.json.gz = {"input": {observations, bank_title, tz}, "output": <body>}, where
<body> is GET /observations/tree's response body from the reference for that input. Corpora:
  syn-*  the banks of the reference's test_observation_tree.py (and zone variants);
  dump-* observations of the phase-0 Python replay dumps (synthetic scenarios and the LoCoMo slice,
         consolidation on), read with pg_restore; private scenarios (F*) are skipped;
  c-*    the last snapshot step of each consolidation scenario C01-C08 (testdata/consolidation/snapshots).
"""

import argparse
import csv
import datetime as dt
import gzip
import importlib.util
import json
import os
import random
import re
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)

import oracle_fns  # noqa: E402,F401
import ns_obstree  # noqa: E402

OUT = os.path.join(ROOT, "testdata", "obstree")
PG_BIN = os.environ.get("HS_PG_BIN", os.path.expanduser("~/.pg0/installation/18.7.0/bin"))
_DATES = ("occurred_start", "occurred_end", "mentioned_at", "updated_at")


def _iso(d):
    return d.isoformat() if d is not None else None


def _from_tree_obs(o):
    return {"id": o.id, "text": o.text, "proof_count": o.proof_count, "entities": list(o.entities),
            "tags": list(o.tags), **{k: _iso(getattr(o, k)) for k in _DATES}}


def _reference_tests():
    path = os.path.join(ROOT, "reference", "hindsight-api-slim", "tests", "test_observation_tree.py")
    spec = importlib.util.spec_from_file_location("ref_test_observation_tree", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def synthetic():
    t = _reference_tests()
    tree = ns_obstree._hs("engine.observation_tree")
    utc = dt.UTC

    def obs(**kw):
        return tree.TreeObservation(**kw)

    def dated(bank, seed):
        rng = random.Random(seed)
        out = []
        for o in bank:
            o = tree.TreeObservation(**{**o.__dict__})
            day = dt.datetime(2026, 1, 1, tzinfo=utc) + dt.timedelta(minutes=rng.randint(0, 400 * 24 * 60))
            k = rng.randint(0, 5)
            if k == 0:
                o.occurred_start, o.occurred_end = day, day + dt.timedelta(days=rng.randint(0, 3))
            elif k == 1:
                o.occurred_end = day
            elif k in (2, 3):
                o.mentioned_at = day
            if rng.random() < 0.5:
                o.updated_at = day + dt.timedelta(hours=rng.randint(0, 999), microseconds=rng.choice([0, 250000]))
            o.proof_count = rng.randint(1, 9)
            out.append(o)
        return out

    months = [obs(id=f"m{i}", text=f"stray {i}", proof_count=1, entities=[f"oneoff-{i}"],
                  mentioned_at=dt.datetime(2026, 9 + i % 3, 1 + i % 28, tzinfo=utc)) for i in range(t.LEAF_MAX * 2)]
    weeks = [obs(id=f"m{i}", text=f"stray {i}", proof_count=1, entities=[f"oneoff-{i}"],
                 mentioned_at=dt.datetime(2026, 11, 2 + i % 14, tzinfo=utc)) for i in range(t.LEAF_MAX * 2)]
    small = [obs(id=f"retry-{i}", text=f"retry fact {i}", proof_count=1, entities=["retryx", "MAX_ATTEMPTS"],
                 mentioned_at=dt.datetime(2026, 9, 3, tzinfo=utc)) for i in range(t.SMALL_TOPIC_MIN)]
    themed = [obs(id=f"{tag}-{i}", text=f"{tag} {i}", proof_count=1, entities=[tag, f"oneoff-{tag}-{i}"],
                  mentioned_at=dt.datetime(2026, month, 1 + i % 28, tzinfo=utc))
              for tag, month in (("alpha", 9), ("beta", 10)) for i in range(t.SMALL_TOPIC_MIN - 1)]
    lone = [obs(id=f"{e}-{i}", text=f"{e} fact {i}", proof_count=1, entities=[e])
            for e in ["Kafka", "Nginx", "Postgres", "Redis"] for i in range(2)]
    lone_more = lone + [obs(id=f"Aardvark-{i}", text=f"Aardvark fact {i}", proof_count=1, entities=["Aardvark"]) for i in range(2)]
    stamps = [obs(id=f"o{i}", text=f"fact {i}", proof_count=1, entities=["Redis"],
                  updated_at=dt.datetime(2026, 10, i + 1, tzinfo=utc)) for i in range(3)]
    stray_bank = t._realistic_bank()
    for o in stray_bank[:: len(stray_bank) // 4][:4]:
        o.entities.append("document")
    stray_bank.append(obs(id="stray", text="delete a document's request history", proof_count=1,
                          entities=["delete_document", "document"]))
    realistic = t._realistic_bank()
    extra = [obs(id=f"new-{o.id}", text=o.text, proof_count=1, entities=o.entities)
             for o in random.Random(3).sample(t._realistic_bank(seed=8), len(realistic) // 100)]
    messy = [obs(id=f"x{i:03d}", text=f"  line {i}\nwith\twhitespace  ", proof_count=i % 3,
                 entities=[n, " user ", "Assistant", "gh-12", "deadbeef1", "k:v", "10.0.0.1", "#7", "42", f"{n}-{i % 4}"],
                 tags=["t", f"g{i % 2}"])
             for i, n in enumerate(["Σίσυφος", "İstanbul", "ß-Straße", "Ünïcödé", "naïve", "Index", "LOG", "misc-x"] * 25)]
    return {
        "syn-bank": t._bank(),
        "syn-bank-berlin": (t._bank(), "Europe/Berlin"),
        "syn-realistic": realistic,
        "syn-realistic-shuffled": random.Random(1).sample(realistic, len(realistic)),
        "syn-realistic-minus1": random.Random(0).sample(realistic, len(realistic) - len(realistic) // 100),
        "syn-realistic-minus5": random.Random(2).sample(realistic, len(realistic) - len(realistic) // 20),
        "syn-realistic-plus1": realistic + extra,
        "syn-realistic-seed8": t._realistic_bank(seed=8),
        "syn-realistic-small": t._realistic_bank(seed=11, size=400),
        "syn-realistic-dated-ny": (dated(t._realistic_bank(seed=5, size=900), 5), "America/New_York"),
        "syn-realistic-dated-utc": dated(t._realistic_bank(seed=6, size=1300), 6),
        "syn-stray": stray_bank,
        "syn-months": months,
        "syn-weeks": weeks,
        "syn-weeks-tokyo": (weeks, "Asia/Tokyo"),
        "syn-small-subject": t._bank() + t._leftovers(t.LEAF_MAX) + small,
        "syn-themed-misc": t._bank() + t._leftovers(t.LEAF_MAX) + themed,
        "syn-reserved": t._subjects(["Index", "Log", "Misc", "Redis"]),
        "syn-nonlatin": t._subjects(["北京", "東京", "서울", "Москва", "हिन्दी"]),
        "syn-lowercase": t._subjects(["Redis", "GPU", "Postgres", "Москва"]),
        "syn-lone": lone,
        "syn-lone-more": lone_more,
        "syn-stamps": stamps,
        "syn-messy": messy,
        "syn-empty": [],
    }


def _ts(s):
    if not s:
        return None
    s = s.replace(" ", "T", 1)
    if re.search(r"[+-]\d\d$", s):
        s += ":00"
    return dt.datetime.fromisoformat(s)


def _pg_array(s):
    """A one-dimensional Postgres text array literal."""
    if s is None:
        return None
    body, out, i = s[1:-1], [], 0
    while i < len(body):
        if body[i] == '"':
            j, buf = i + 1, []
            while body[j] != '"':
                if body[j] == "\\":
                    j += 1
                buf.append(body[j])
                j += 1
            out.append("".join(buf))
            i = j + 2
        else:
            j = body.find(",", i)
            j = len(body) if j < 0 else j
            item = body[i:j]
            out.append(None if item == "NULL" else item)
            i = j + 1
    return out


_COPY_ESC = {"b": "\b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v", "\\": "\\"}


def _copy_field(f):
    if f == "\\N":
        return None
    out, i = [], 0
    while i < len(f):
        c = f[i]
        if c != "\\":
            out.append(c)
            i += 1
            continue
        n = f[i + 1]
        if n in _COPY_ESC:
            out.append(_COPY_ESC[n])
            i += 2
        elif n == "x":
            m = re.match(r"[0-9a-fA-F]{1,2}", f[i + 2 :])
            out.append(chr(int(m.group(), 16)))
            i += 2 + len(m.group())
        elif n.isdigit():
            m = re.match(r"[0-7]{1,3}", f[i + 1 :])
            out.append(chr(int(m.group(), 8)))
            i += 1 + len(m.group())
        else:
            out.append(n)
            i += 2
    return "".join(out)


def _dump_tables(path, tables):
    out = {}
    for table in tables:
        text = subprocess.run([os.path.join(PG_BIN, "pg_restore"), "-f", "-", "--data-only", "-t", table, path],
                              check=True, capture_output=True).stdout.decode("utf-8")
        rows, cols = [], None
        for ln in text.split("\n"):
            if cols is None:
                m = re.match(r"COPY \S+ \((.*)\) FROM stdin;", ln)
                if m:
                    cols = [c.strip().strip('"') for c in m.group(1).split(",")]
                continue
            if ln == "\\.":
                break
            rows.append(dict(zip(cols, (_copy_field(f) for f in ln.split("\t")))))
        out[table] = rows
    return out


def _observations(units, unit_entities, entities):
    """The tree's input for a bank's rows: observations with the entities entity_map_for_units gives
    them (their own, or their source memories' when they have none)."""
    names = {e["id"]: e["canonical_name"] for e in entities}
    by_unit = {}
    for ue in unit_entities:
        ids = by_unit.setdefault(ue["unit_id"], [])
        if ue["entity_id"] not in ids:
            ids.append(ue["entity_id"])
    out = []
    for u in units:
        if u["fact_type"] != "observation":
            continue
        ids = list(by_unit.get(u["id"], []))
        if not ids:
            for src in _pg_array(u["source_memory_ids"]) or []:
                for e in by_unit.get(src, []):
                    if e not in ids:
                        ids.append(e)
        out.append({
            "id": u["id"], "text": u["text"], "proof_count": int(u["proof_count"] or 0) or 1,
            "entities": [names[e] for e in ids if e in names], "tags": _pg_array(u["tags"]) or [],
            **{k: _iso(_ts(u[k])) for k in _DATES},
        })
    return out


def dumps(dirpath):
    cases = {}
    for name in sorted(os.listdir(dirpath)):
        if not name.endswith(".dump") or name.startswith("F"):
            continue
        t = _dump_tables(os.path.join(dirpath, name), ["memory_units", "unit_entities", "entities"])
        for bank in sorted({u["bank_id"] for u in t["memory_units"]}):
            units = [u for u in t["memory_units"] if u["bank_id"] == bank]
            obs = _observations(units, t["unit_entities"], t["entities"])
            if obs:
                cases[f"dump-{name[:-5]}"] = {"observations": obs, "bank_title": bank, "tz": None}
    return cases


def snapshots():
    csv.field_size_limit(10**9)
    base = os.path.join(ROOT, "testdata", "consolidation", "snapshots")
    cases, merged = {}, []
    for scen in sorted(os.listdir(base)):
        steps = sorted(s for s in os.listdir(os.path.join(base, scen)) if s.isdigit())
        if not steps:
            continue
        d = os.path.join(base, scen, steps[-1])
        read = lambda f: list(csv.DictReader(open(os.path.join(d, f), encoding="utf-8")))  # noqa: E731
        units = [{k: (v if v != "" else None) for k, v in u.items()} for u in read("memory_units.csv")]
        obs = _observations(units, read("unit_entities.csv"), read("entities.csv"))
        if obs:
            cases[f"c-{scen}"] = {"observations": obs, "bank_title": scen, "tz": None}
            merged += obs
    cases["c-all"] = {"observations": merged, "bank_title": "c-all", "tz": "Europe/Berlin"}
    return cases


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dumps", default=os.path.join(ROOT, "runs", "p023", "dumps"))
    ap.add_argument("--only")
    ap.add_argument("--reuse-inputs", action="store_true")
    a = ap.parse_args()
    cases = {}
    if a.reuse_inputs:
        for fn in sorted(os.listdir(OUT)):
            if fn.endswith(".json.gz"):
                with gzip.open(os.path.join(OUT, fn)) as f:
                    cases[fn[: -len(".json.gz")]] = json.load(f)["input"]
    for name, v in ({} if a.reuse_inputs else synthetic()).items():
        bank, tz = v if isinstance(v, tuple) else (v, None)
        cases[name] = {"observations": [_from_tree_obs(o) for o in bank], "bank_title": "Memories", "tz": tz}
    if not a.reuse_inputs:
        if os.path.isdir(a.dumps):
            cases.update(dumps(a.dumps))
        cases.update(snapshots())
    os.makedirs(OUT, exist_ok=True)
    for name, inp in sorted(cases.items()):
        if a.only and name != a.only:
            continue
        body = ns_obstree.build_json(inp)
        doc = json.dumps({"input": inp, "output": body}, ensure_ascii=False, sort_keys=True).encode("utf-8")
        with open(os.path.join(OUT, name + ".json.gz"), "wb") as f:
            f.write(gzip.compress(doc, mtime=0))
        print(f"{name}: {len(inp['observations'])} observations, {len(body)} bytes", file=sys.stderr)


if __name__ == "__main__":
    main()
