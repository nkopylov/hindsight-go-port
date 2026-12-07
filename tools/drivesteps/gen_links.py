"""Writes testdata/drive/links/*.json, the hsrun drive steps files of plan task P2.24 (link SQL).

python3 -I tools/drivesteps/gen_links.py [--check]

Embeddings are 1536-dimensional sparse vectors written out in full; --check fails when a file on disk
differs from what this writes.
"""

import json
import pathlib
import re
import sys

OUT = pathlib.Path(__file__).resolve().parents[2] / "testdata" / "drive" / "links"
DIM = 1536
MU = "public.memory_units"
VECS = {}


def vec(*parts):
    """A sparse vector: (index, value) pairs; returns a placeholder the renderer expands."""
    key = len(VECS)
    VECS[key] = parts
    return f"@@vec:{key}@@"


def expand(key):
    v = [0.0] * DIM
    for i, x in VECS[key]:
        v[i] = x
    return v


def dt(s):
    return {"$dt": s}


def var(name):
    return {"$var": name}


def fact(text, emb, *, fact_type="world", occurred_start=None, mentioned_at="2024-05-01T12:00:00+00:00"):
    return {"$type": "retain.types.ProcessedFact", "fields": {
        "fact_text": text,
        "fact_type": fact_type,
        "embedding": emb,
        "occurred_start": dt(occurred_start) if occurred_start else None,
        "occurred_end": None,
        "mentioned_at": dt(mentioned_at) if mentioned_at else None,
        "context": "",
        "metadata": {},
        "entities": [],
        "attachment_ids": [],
        "chunk_id": None,
        "document_id": None,
        "tags": [],
        "observation_scopes": None,
    }}


def facts(bank, items):
    return {"op": "retain.fact_storage.insert_facts_batch", "args": {"bank_id": bank, "facts": items, "document_id": None}}


def step(name, call, **kw):
    s = {"name": name, **call}
    s.update(kw)
    return s


def store(fn, **args):
    return {"op": "store." + fn, "args": args}


def ops(fn, **args):
    return {"op": "ops." + fn, "args": args}


def link(a, b, typ, w, entity=None):
    return {"$tuple": [a, b, typ, w, entity]}


def plain(i):
    return vec((i % 1400 + 100, 1.0))


def temporal_file():
    bank = "temporal"
    tie = "2024-05-01T12:00:00+00:00"
    a = []
    for i in range(12):
        a.append(fact(f"Tie world {i}.", plain(i), mentioned_at=tie))
    for h in range(1, 7):
        a.append(fact(f"Hour world {h}.", plain(20 + h), mentioned_at=f"2024-05-01T{12 + h:02d}:00:00+00:00"))
    for d in range(4):
        a.append(fact(f"Later world {d}.", plain(30 + d), mentioned_at=f"2024-05-03T{9 + d:02d}:30:00.250000+00:00"))
    for y in range(3):
        a.append(fact(f"Old world {y}.", plain(40 + y), mentioned_at=f"2023-0{y + 1}-15T08:00:00+00:00"))
    a.append(fact("Occurred world.", plain(50), occurred_start="2024-04-30T23:00:00+00:00"))
    a.append(fact("Occurred later world.", plain(51), occurred_start="2024-05-02T06:00:00+02:00"))
    a.append(fact("Undated world.", plain(52), mentioned_at=None))
    for i in range(5):
        a.append(fact(f"Experience {i}.", plain(60 + i), fact_type="experience",
                      mentioned_at=tie if i < 3 else f"2024-05-01T{14 + i}:15:00+00:00"))

    b = []
    for i in range(14):
        b.append(fact(f"Second tie world {i}.", plain(70 + i), mentioned_at=tie))
    for i in range(6):
        b.append(fact(f"Second spread world {i}.", plain(90 + i),
                      mentioned_at=f"2024-05-0{1 + i % 3}T{(5 * i) % 24:02d}:00:00+00:00"))
    for i in range(4):
        b.append(fact(f"Second experience {i}.", plain(100 + i), fact_type="experience",
                      mentioned_at=tie if i % 2 == 0 else "2024-05-01T12:30:00+00:00"))
    b.append(fact("Second undated.", plain(110), mentioned_at=None))

    probe_ids = [{"$uuid": var(f"b{i}")} for i in (0, 14, 20, 21)]
    probe_dates = [dt(tie), dt("2024-05-01T00:00:00+00:00"), dt(tie), dt("2024-05-01T12:30:00+00:00")]

    c = [fact("Lone world.", plain(120), mentioned_at="2030-01-01T00:00:00+00:00")]

    return {
        "name": "links-temporal",
        "description": "P2.24: temporal links with the database: fetch_unit_dates, fetch_temporal_neighbors (ties on "
                       "event_date, LIMIT 20 each way, ROW_NUMBER over time_diff_hours, batches of 500 and of 4), "
                       "within-batch links, the per-unit cap and the sorted bulk insert.",
        "steps": [
            step("01-bank", {"op": "ensure_bank", "args": {"bank_id": bank}}),
            step("02-facts-a", facts(bank, a), capture={"a": ""}),
            step("03-temporal-a", store("create_temporal_links", bank_id=bank, unit_ids=var("a")), tx=True, dump=True),
            step("04-facts-b", facts(bank, b), capture={"b": "", "b0": "0", "b14": "14", "b20": "20", "b21": "21"}),
            step("05-unit-dates", ops("fetch_unit_dates", mu_table=MU, unit_ids=var("b"))),
        ] + [
            step(f"06-neighbors-{i}", ops("fetch_temporal_neighbors", mu_table=MU, bank_id=bank,
                                          lateral_unit_ids=[probe_ids[i]], lateral_event_dates=[probe_dates[i]],
                                          lateral_fact_types=[ft], half_limit=20))
            for i, ft in enumerate(["world", "world", "experience", "experience"])
        ] + [
            step("07-neighbors-small", ops("fetch_temporal_neighbors", mu_table=MU, bank_id=bank,
                                           lateral_unit_ids=probe_ids, lateral_event_dates=probe_dates,
                                           lateral_fact_types=["world", "world", "experience", "world"],
                                           half_limit=3, batch_size=1)),
            step("08-temporal-b", store("create_temporal_links", bank_id=bank, unit_ids=var("b")), tx=True, dump=True),
            step("09-facts-c", facts(bank, c), capture={"c": ""}),
            step("10-temporal-c", store("create_temporal_links", bank_id=bank, unit_ids=var("c")), tx=True, dump=True),
            step("11-temporal-none", store("create_temporal_links", bank_id=bank, unit_ids=[]), tx=True),
            step("12-unit-dates-odd", ops("fetch_unit_dates", mu_table=MU,
                                          unit_ids=["not-a-uuid", "ABCDEF00-0000-0000-0000-000000000000",
                                                    "00000000-0000-0000-0000-000000000001"])),
        ],
    }


def cluster(c, k, w=0.0):
    """Unit k of cluster c: mostly the cluster axis, a little of its own axis."""
    return vec((c, 1.0), (200 + 10 * c + k, w))


def ann_file():
    bank = "ann"
    world = [fact(f"World c{c} k{k}.", cluster(c, k, 0.1 * k)) for c in range(3) for k in range(4)]
    world.append(fact("World twin.", cluster(0, 1, 0.1)))
    exp = [fact(f"Exp c{c} k{k}.", cluster(c, k, 0.2 * k), fact_type="experience") for c in range(2) for k in range(3)]
    probes = [vec((0, 1.0), (205, 0.3)), vec((1, 1.0), (1000, 1.5)), vec((2, 0.9), (0, 0.4)), vec((7, 1.0)),
              vec((0, 1.0), (201, 0.1))]
    probe_types = ["world", "experience", "world", "world", "observation"]
    within = [vec((3, 1.0)), vec((3, 2.0)), vec((4, 1.0)), vec((5, 0.5)), vec((4, 4.0)), vec((6, 1.0))]
    return {
        "name": "links-ann",
        "description": "P2.24: semantic ANN probe (SET LOCAL tuning, temp seed table, COPY, one LATERAL query per "
                       "fact type, clamp and threshold), the final-pass self-links, placeholder seeds, the link "
                       "insert, within-batch semantic links and causal links.",
        "steps": [
            step("01-bank", {"op": "ensure_bank", "args": {"bank_id": bank}}),
            step("02-world", facts(bank, world), capture={"w": "", "w0": "0", "w1": "1", "w4": "4", "w12": "12"}),
            step("03-exp", facts(bank, exp), capture={"e": "", "e0": "0", "e3": "3"}),
            step("05-ann-final", store("compute_semantic_links_ann", bank_id=bank, unit_ids=var("w"),
                                       embeddings=[f["fields"]["embedding"] for f in world],
                                       fact_types=["world"] * len(world), top_k=20, threshold=0.7),
                 capture={"final": ""}),
            step("06-insert-final", store("insert_links", bank_id=bank, links=var("final")), dump=True),
            step("07-ann-mixed", store("compute_semantic_links_ann", bank_id=bank,
                                       unit_ids=[var("w0"), var("e0"), var("w4"), var("e3")],
                                       embeddings=[world[0]["fields"]["embedding"], exp[0]["fields"]["embedding"],
                                                   world[4]["fields"]["embedding"], exp[3]["fields"]["embedding"]],
                                       fact_types=["world", "experience", "world", "experience"], top_k=2,
                                       threshold=0.7)),
            step("08-ann-placeholders", store("compute_semantic_links_ann", bank_id=bank,
                                              unit_ids=[f"ph-{i}" for i in range(len(probes))], embeddings=probes,
                                              fact_types=probe_types, top_k=50, threshold=0.5)),
            step("09-ann-default-types", store("compute_semantic_links_ann", bank_id=bank, unit_ids=["ph-a", "ph-b"],
                                               embeddings=[probes[0], probes[1]], top_k=3, threshold=0.0)),
            step("10-ann-empty", store("compute_semantic_links_ann", bank_id=bank, unit_ids=[], embeddings=[],
                                       threshold=0.7)),
            step("11-ann-in-tx", store("compute_semantic_links_ann", bank_id=bank, unit_ids=["ph-t"],
                                       embeddings=[probes[2]], fact_types=["world"], top_k=4, threshold=0.0),
                 tx=True),
            step("12-semantic", store("create_semantic_links", bank_id=bank, unit_ids=var("e"),
                                      embeddings=within, threshold=0.7,
                                      pre_computed_ann_links=[link(var("e0"), var("w12"), "semantic", 0.75),
                                                              link(var("e3"), var("w1"), "semantic", 0.9)]),
                 tx=True, dump=True),
            step("13-causal", store("create_causal_links", bank_id=bank, unit_ids=var("e"),
                                    causal_relations_per_fact=[
                                        [rel(1), rel(0), rel(9)],
                                        [],
                                        [rel(0), rel(1)],
                                        [rel(2)],
                                    ]), tx=True, dump=True),
        ],
    }


def rel(i):
    return {"$type": "retain.fact_extraction.CausalRelation",
            "fields": {"target_fact_index": i, "relation_type": "caused_by"}}


def insert_file():
    bank = "insert"
    items = [fact(f"Unit {i}.", plain(300 + i), mentioned_at=f"2024-06-0{1 + i % 5}T10:00:00+00:00") for i in range(8)]
    gone = "ffffffff-0000-0000-0000-000000000001"
    u = [var(f"u{i}") for i in range(8)]
    many = []
    for i in range(8):
        for j in range(8):
            if (i * 3 + j) % 4 != 0:
                many.append(link(u[i], u[j], "semantic" if (i + j) % 2 else "temporal", round(0.3 + 0.01 * (i * 8 + j), 4)))
    many += [link(u[0], u[1], "semantic", 0.99), link(u[1], u[0], "caused_by", 1.0), link(u[2], gone, "temporal", 0.5),
             link(gone, u[3], "temporal", 0.5), link(u[4], u[4], "semantic", 1.0)]
    return {
        "name": "links-insert",
        "description": "P2.24: the sorted bulk link insert: lock-order sort, chunks (chunk_size 7 and 5000), FOR KEY "
                       "SHARE lock of the referenced units, vanished endpoints dropped, ON CONFLICT DO NOTHING keeps "
                       "the first duplicate, self-links kept.",
        "steps": [
            step("01-bank", {"op": "ensure_bank", "args": {"bank_id": bank}}),
            step("02-facts", facts(bank, items), capture={f"u{i}": str(i) for i in range(8)}),
            step("03-insert-chunked", {"op": "memories.pg.links._bulk_insert_links",
                                       "args": {"links": many, "bank_id": bank, "chunk_size": 7}}, tx=True, dump=True),
            step("04-insert-again", store("insert_links", bank_id=bank, links=list(reversed(many))), dump=True),
            step("05-insert-empty", store("insert_links", bank_id=bank, links=[])),
        ],
    }


FILES = {
    "temporal.json": temporal_file,
    "ann.json": ann_file,
    "insert.json": insert_file,
}


def render(build):
    VECS.clear()
    text = json.dumps(build(), ensure_ascii=False, indent=1) + "\n"
    return re.sub(r'"@@vec:(\d+)@@"', lambda m: json.dumps(expand(int(m.group(1))), separators=(",", ":")), text)


def main():
    check = "--check" in sys.argv[1:]
    OUT.mkdir(parents=True, exist_ok=True)
    stale = []
    for name, build in FILES.items():
        text = render(build)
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
