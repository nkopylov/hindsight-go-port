"""Writes testdata/drive/entities/*.json, the hsrun drive steps files of plan task P2.23 (entity resolver with the
database), one per entity scenario of corpus/retain (R28-R34) with the extracted entities given up front (no LLM).

python3 -I tools/drivesteps/gen_entities.py [--check]

Each retain is: insert the facts (memory_units), resolve their entities (resolve_entities_only: trigram probe,
co-occurrence fetch, scoring, create path), then the phase-2 transaction (reassert + unit_entities and the
co-occurrence queueing), then the post-commit stat flush, with a dump after it. --check fails when a file on disk
differs from what this writes.
"""

import importlib.util
import json
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
OUT = ROOT / "testdata" / "drive" / "entities"

_spec = importlib.util.spec_from_file_location("gen_store", pathlib.Path(__file__).with_name("gen_store.py"))
gen_store = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gen_store)

MAX_NAME = 512


def var(name):
    return {"$var": name}


def dt(s):
    return {"$dt": s}


def ent(text, resolve=True, type_="CONCEPT"):
    return {"text": text, "type": type_, "resolve": resolve}


def intake(entity_list):
    """The flat mentions resolve_entities_only derives from one fact's entities (normalize, drop, dedup)."""
    out, seen = [], set()
    for e in entity_list:
        name = re.sub(r"\s+", " ", e["text"]).strip()
        if not name or len(name) > MAX_NAME or name.lower() in seen:
            continue
        seen.add(name.lower())
        out.append(name)
    return out


class Scenario:
    def __init__(self, name, description, bank, labels=None):
        self.name, self.description, self.bank, self.labels = name, description, bank, labels
        self.steps = [{"name": "01-bank", "op": "ensure_bank", "args": {"bank_id": bank}}]
        self.n = 1
        self.seed = 100 * (sum(map(ord, bank)) % 50)

    def step(self, name, body, **kw):
        self.n += 1
        s = {"name": f"{self.n:02d}-{name}", **body}
        s.update(kw)
        self.steps.append(s)
        return s

    def sql(self, name, text, **kw):
        return self.step(name, {"op": "sql", "args": {"sql": text}}, **kw)

    def advance(self, by):
        return self.step("clock", {"op": "advance_clock", "args": {"by": by}})

    def retain(self, tag, facts, between=None):
        """facts: [(text, date, [ent(...)])]; between: steps run after resolution and before phase 2."""
        items = []
        for i, (text, date, _) in enumerate(facts):
            self.seed += 1
            items.append(gen_store.fact(text, self.seed, mentioned_at=date, context=tag))
        units = {f"{tag}_u{i}": str(i) for i in range(len(facts))}
        self.step(f"{tag}-units", {"op": "retain.fact_storage.insert_facts_batch",
                                   "args": {"bank_id": self.bank, "facts": items, "document_id": None}}, capture=units)
        flat = sum((len(intake(f[2])) for f in facts), 0)
        capture = {}
        for k in range(flat):
            capture[f"{tag}_e{k}"] = f"resolved_entities.{k}.entity_id"
            capture[f"{tag}_n{k}"] = f"resolved_entities.{k}.canonical_name"
            capture[f"{tag}_k{k}"] = f"resolved_entities.{k}.entity_kind"
            capture[f"{tag}_t{k}"] = f"entity_to_unit.{k}.0"
        self.step(f"{tag}-resolve", {"op": "memories.pg.links.resolve_entities_only", "args": {
            "bank_id": self.bank,
            "unit_ids": [var(f"{tag}_u{i}") for i in range(len(facts))],
            "sentences": [f[0] for f in facts],
            "context": tag,
            "fact_dates": [dt(f[1]) for f in facts],
            "llm_entities": [f[2] for f in facts],
            "entity_labels": self.labels,
        }}, capture=capture, dump=True)
        for b in between or ():
            b(self)
        dates = []
        for f in facts:
            dates += [f[1]] * len(intake(f[2]))
        resolved = [{"$type": "retain.types.ResolvedEntity", "fields": {
            "entity_id": var(f"{tag}_e{k}"), "canonical_name": var(f"{tag}_n{k}"), "entity_kind": var(f"{tag}_k{k}")}}
            for k in range(flat)]
        pairs = [{"$tuple": [var(f"{tag}_t{k}"), var(f"{tag}_e{k}"), dt(dates[k])]} for k in range(flat)]
        self.step(f"{tag}-phase2", {"op": "tx", "calls": [
            {"op": "entity_resolver.reassert_entities_batch", "args": {"bank_id": self.bank, "resolved_entities": resolved}},
            {"op": "entity_resolver.link_units_to_entities_batch", "args": {"unit_entity_pairs": pairs, "bank_id": self.bank}},
        ]})
        self.step(f"{tag}-flush", {"op": "entity_resolver.flush_pending_stats", "args": {}}, dump=True)

    def file(self):
        return {"name": self.name, "description": self.description, "steps": self.steps}


def caller_entities():
    s = Scenario("entities-caller", "P2.23 / R28: caller entities taken literally (resolve false) next to extracted "
                 "ones, per-fact case and whitespace duplicates AND-ing the flag, an un-queued mention "
                 "(forget_pending_mentions) and a literal name reusing an exact case-insensitive match.", "ent-caller")
    s.retain("r1", [
        ("Olga Vetrova runs the village library.", "2026-02-10T09:00:00+03:00",
         [ent("Olga Vetrova", type_="PERSON"), ent("village library")]),
        ("The library opens at nine.", "2026-02-10T09:00:00+03:00", [ent("village library"), ent("Acme\nCorp")]),
    ])
    s.advance("1h")

    def forget(sc):
        sc.step("r2-forget", {"op": "entity_resolver.forget_pending_mentions",
                              "args": {"entity_ids": [var("r2_e0")]}})
    s.retain("r2", [
        ("Olga hosted a reading for children.", "2026-02-11T18:00:00+03:00",
         [ent("Olga"), ent("Olga Vetrova", resolve=False), ent("children")]),
        ("Vetrova ordered new books.", "2026-02-11T18:00:00+03:00",
         [ent("Vetrova"), ent("vetrova", resolve=False), ent("Acme Corp", resolve=False)]),
        ("O. Vetrova thanked the donors.", "2026-02-12T10:00:00+03:00",
         [ent("O. Vetrova", resolve=False), ent("OLGA VETROVA", resolve=False)]),
    ], between=[forget])
    return s


def aliases_one_retain():
    s = Scenario("entities-aliases-one-retain", "P2.23 / R29: surface variants of one person in one retain: the "
                 "in-batch clustering of new names (canonical by mention count, then shortness), co-occurrence pairs "
                 "of every unit.", "ent-aliases1")
    s.retain("r1", [
        ("Friedrich Baumann eröffnete eine Schreinerei in Lindau.", "2026-02-11T09:00:00+01:00",
         [ent("Friedrich Baumann", type_="PERSON"), ent("Schreinerei"), ent("Lindau", type_="LOCATION")]),
        ("Fritz Baumann baut Tische aus Eiche.", "2026-02-11T09:00:00+01:00",
         [ent("Fritz Baumann"), ent("Eiche")]),
        ("Baumann liefert nach Lindau.", "2026-02-12T09:00:00+01:00", [ent("Baumann"), ent("Lindau")]),
        ("Friedrich Baumann's Schreinerei sucht Lehrlinge.", "2026-02-12T09:00:00+01:00",
         [ent("Friedrich Baumann"), ent("schreinerei"), ent("Lehrlinge")]),
        ("F. Baumann und Friedrich Bauman sind dieselbe Person.", "2026-02-13T09:00:00+01:00",
         [ent("F. Baumann"), ent("Friedrich Bauman")]),
    ])
    return s


def aliases_across():
    def prune(sc):
        sc.sql("r3-prune", "DELETE FROM entities WHERE bank_id = 'ent-aliases3' AND canonical_name = 'Улей'")
    s = Scenario("entities-aliases-across", "P2.23 / R30: one person under different surface forms across three "
                 "retains: resolution against existing entities with co-occurrence and recency votes, mention_count and "
                 "last_seen from the flush, and a resolved entity deleted before phase 2 re-created by the reassert.",
                 "ent-aliases3")
    s.retain("r1", [("Ульяна Пасечник открыла пасеку на окраине села.", "2026-02-11T12:00:00+03:00",
                     [ent("Ульяна Пасечник", type_="PERSON"), ent("пасека"), ent("село")])])
    s.advance("1m")
    s.retain("r2", [("Ульяна продаёт мёд по субботам на рынке.", "2026-02-12T12:00:00+03:00",
                     [ent("Ульяна"), ent("мёд"), ent("рынок"), ent("пасека")])])
    s.advance("1m")
    s.retain("r3", [
        ("У Пасечник Ульяны теперь двадцать ульев.", "2026-02-13T12:00:00+03:00",
         [ent("Пасечник Ульяна"), ent("Улей"), ent("пасека")]),
        ("Ульяна Пасечникова купила новый улей.", "2026-02-20T12:00:00+03:00",
         [ent("Ульяна Пасечникова"), ent("улей")]),
    ], between=[prune])
    return s


def similar_names():
    s = Scenario("entities-similar-names", "P2.23 / R31: names that share most trigrams but not their words (two "
                 "people sharing a surname, versions, numbered streets) stay apart, in one retain and across retains; "
                 "label entities (exact match only) next to a similar regular name.", "ent-similar",
                 labels=[{"key": "topic", "type": "text"}])
    s.retain("r1", [
        ("Dr John Richardson und Dr Jane Richardson arbeiten in der Klinik.", "2026-02-11T09:00:00+01:00",
         [ent("Dr John Richardson"), ent("Dr Jane Richardson"), ent("Klinik"), ent("topic:medizin")]),
        ("Die Klinik nutzt Python 3 und Python 2.", "2026-02-11T09:00:00+01:00",
         [ent("Python 3"), ent("Python 2"), ent("Klinik")]),
    ])
    s.advance("1d")
    s.retain("r2", [
        ("John Richardson operierte am Montag.", "2026-02-12T09:00:00+01:00",
         [ent("John Richardson"), ent("topic:medizin"), ent("topic medizin")]),
        ("Python 3.12 ersetzt Python 3 in der Klinik.", "2026-02-12T09:00:00+01:00",
         [ent("Python 3.12"), ent("Python 3"), ent("Klinik"), ent("topic:medizinisch")]),
        ("Die Praxis liegt in der 3. Straße, nicht in der 4. Straße.", "2026-02-12T09:00:00+01:00",
         [ent("3. Straße"), ent("4. Straße")]),
    ])
    return s


def turkish_i():
    s = Scenario("entities-turkish-i", "P2.23 / R32: Turkish dotted and dotless I (İpek Işıklar, İzmir): Python "
                 "str.lower, Postgres LOWER and trigrams disagree; literal names that conflict on LOWER take the "
                 "fallback SELECT of the existing row.", "ent-turkish")
    s.retain("r1", [("İpek Işıklar moved from İzmir to Ilsenburg.", "2026-02-11T09:00:00+01:00",
                     [ent("İpek Işıklar", type_="PERSON"), ent("İzmir", type_="LOCATION"), ent("Ilsenburg")])])
    s.advance("1m")
    s.retain("r2", [
        ("ipek ışıklar asked for a larger classroom.", "2026-02-12T09:00:00+01:00",
         [ent("ipek ışıklar"), ent("IPEK IŞIKLAR", resolve=False)]),
        ("The course moves to ILSENBURG and izmir.", "2026-02-12T09:00:00+01:00",
         [ent("ILSENBURG", resolve=False), ent("izmir", resolve=False), ent("İZMİR")]),
    ])
    return s


def long_entity():
    long_ok = "Gesellschaft " * 39 + "Ende"
    long_bad = "Verein " * 80
    s = Scenario("entities-long", "P2.23 / R33: name intake: whitespace runs collapsed, blank names dropped, a name "
                 f"of {len(long_ok.strip())} code points kept, one over 512 dropped, a multi-line name resolving onto its "
                 "one-line spelling.", "ent-long")
    s.retain("r1", [
        ("Ein sehr langer Vereinsname.", "2026-02-11T09:00:00+01:00",
         [ent(long_ok), ent(long_bad), ent("   "), ent("Rote\n  Kapelle"), ent("\tLeipzig ")]),
    ])
    s.advance("1m")
    s.retain("r2", [
        ("Die Rote Kapelle spielt in Leipzig.", "2026-02-12T09:00:00+01:00",
         [ent("Rote Kapelle"), ent("leipzig"), ent(long_ok.upper())]),
    ])
    return s


def entity_tie():
    s = Scenario("entities-tie", "P2.23 / R34: two existing entities with equal trigram sets (Edric Sallow, Sallow "
                 "Edric) and mentions scoring both 1.0: the probe orders the tie by LOWER(canonical_name) "
                 "(P2-DV-15; RP-5 in the reference, by random id without it).", "ent-tie")
    s.retain("r1", [("The parish register lists two people called Edric Sallow.", "2026-02-09T09:00:00+00:00",
                     [ent("Edric Sallow", resolve=False, type_="PERSON"),
                      ent("Sallow Edric", resolve=False, type_="PERSON")])])
    s.advance("1m")
    s.retain("r2", [
        ("A letter for Sallow Edric arrived.", "2026-02-10T09:00:00+00:00", [ent("Sallow Edric")]),
        ("Edric, Sallow signed for it.", "2026-02-10T09:00:00+00:00", [ent("Edric, Sallow")]),
    ])
    return s


SCENARIOS = [caller_entities, aliases_one_retain, aliases_across, similar_names, turkish_i, long_entity, entity_tie]


def render(obj):
    text = json.dumps(obj, ensure_ascii=False, indent=1) + "\n"
    return re.sub(r'"@@vec:(\d+)@@"', lambda m: json.dumps(gen_store.vec(int(m.group(1))), separators=(",", ":")), text)


def main():
    check = "--check" in sys.argv[1:]
    OUT.mkdir(parents=True, exist_ok=True)
    stale = []
    for make in SCENARIOS:
        sc = make()
        path = OUT / f"{sc.name.removeprefix('entities-')}.json"
        text = render(sc.file())
        if check:
            if not path.exists() or path.read_text(encoding="utf-8") != text:
                stale.append(str(path))
        else:
            path.write_text(text, encoding="utf-8")
    if stale:
        print("stale:", *stale, sep="\n  ", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
