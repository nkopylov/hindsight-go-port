#!/usr/bin/env python3
"""Public recall query corpus (plan phase 3, P3.7) -> testdata/recall/queries/public.jsonl.

Run with the reference interpreter (the embedded text is computed with the reference's own
sanitize_text and query truncation):

  .venv-ref/bin/python -I tools/recallcorpus/gen.py            # write
  .venv-ref/bin/python -I tools/recallcorpus/gen.py --check    # exit 1 if stale or a minimum is not met

Base queries: every LoCoMo qa question (bank locomo-1), the hand-written synthetic set
(corpus/queries/synthetic.yaml), templated ru/de/en questions about the entities, topics and dates of
every bank of testdata/recall/scenarios/public-build.yaml, long cron-style prompts (> 500 tokens),
edge Unicode and control characters, queries without word characters (422 only when blank since 1.3.3) and queries to banks that
do not exist (404). Rows: each base query as `exact` (types + query_timestamp), `hermes` (the
hindsight-client 1.3.0 body Hermes sends, corpus/sdk-bodies/recall.json), `sdk-default` (the same
without `types` and `include`), plus a seeded sample of request variants.

Row fields: id, base, profile, bank, scenario, lang, cats, body (the exact request bytes as a string),
expect_status, embed_text (the text the reference embeds, null when it embeds nothing), query_tokens.

--private (P3.8) writes corpus/private/recall/queries.jsonl for bank `family` instead, from
corpus/private/recall/family.dump (read with pg_restore; $HS_PG_BIN) and corpus/private/queries.yaml:
recovered prod queries (journal, the dump's llm_requests embedding_query texts), the hand-written fact
questions, templated ru/de/en entity, topic, fact-text and dated queries (dates around the facts' dates),
cron-style prompts built from the prod cron prompt, the same three profiles and seeded variants.
"""
import argparse
import datetime as dt
import json
import logging
import os
import random
import re
import subprocess
import sys
from pathlib import Path

import yaml

try:
    from hindsight_api.engine.llm_wrapper import sanitize_text
    from hindsight_api.engine.memory_engine import _truncate_query_to_token_limit
    from hindsight_api.engine.search.retrieval import tokenize_query
    from hindsight_api.engine.token_encoding import truncate_to_tokens
except ImportError as e:  # pragma: no cover
    sys.exit(f"gen.py: run with .venv-ref/bin/python ({e})")

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "testdata" / "recall" / "queries" / "public.jsonl"
SPEC = ROOT / "testdata" / "recall" / "scenarios" / "public-build.yaml"
LOCOMO = ROOT / "reference" / "hindsight-api-slim" / "tests" / "fixtures" / "locomo_conversation_sample.json"
SYNTHETIC = ROOT / "corpus" / "queries" / "synthetic.yaml"
SDK_RECALL = ROOT / "corpus" / "sdk-bodies" / "recall.json"
PRIVATE = ROOT / "corpus" / "private" / "recall"
FAMILY_DUMP = PRIVATE / "family.dump"
FAMILY_OUT = PRIVATE / "queries.jsonl"
PROD_QUERIES = ROOT / "corpus" / "private" / "queries.yaml"
SEED = 20261207
MAX_QUERY_TOKENS = 500
N_VARIANTS = 1900
N_FAMILY_VARIANTS = 600

TS_SYNTH = "2026-03-01T10:00:00+01:00"
TS_LOCOMO = "2023-07-06T23:00:00+00:00"
TS_HERMES = "2026-03-01T11:30:00+01:00"
FAMILY_BANK = "family"

TYPES_ROTATION = [
    ["world", "experience", "observation"],
    ["observation", "world"],
    ["world", "experience"],
    ["world"],
    ["observation"],
    ["experience"],
]
TAGS_MATCH = ["any", "all", "any_strict", "all_strict", "exact"]

MONTHS_EN = ["January", "February", "March", "April", "May", "June", "July", "August", "September",
             "October", "November", "December"]
MONTHS_RU_GEN = ["января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября",
                 "октября", "ноября", "декабря"]
MONTHS_RU_PREP = ["январе", "феврале", "марте", "апреле", "мае", "июне", "июле", "августе", "сентябре",
                  "октябре", "ноябре", "декабре"]
MONTHS_DE = ["Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober",
             "November", "Dezember"]
WEEKDAYS = {"en": ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"],
            "ru": ["понедельник", "вторник", "среду", "четверг", "пятницу", "субботу", "воскресенье"],
            "de": ["Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag", "Sonntag"]}

ENTITY_TEMPLATES = {
    "en": ["What do we know about {e}?", "Who is {e}?", "What did {e} do?", "Where was {e}?",
           "What is {e} planning?", "How are {e} and {e2} connected?", "What happened to {e}?"],
    "ru": ["Что известно о {e}?", "Кто такой {e}?", "Что делал {e}?", "Где был {e}?", "Какие планы у {e}?",
           "Как связаны {e} и {e2}?", "Что случилось с {e}?"],
    "de": ["Was wissen wir über {e}?", "Wer ist {e}?", "Was hat {e} gemacht?", "Wo war {e}?", "Was plant {e}?",
           "Wie hängen {e} und {e2} zusammen?", "Was ist mit {e} passiert?"],
}
TOPIC_TEMPLATES = {
    "en": ["Anything about {k}?", "What was said about {k}?"],
    "ru": ["Что-нибудь про {k}?", "Что говорили про {k}?"],
    "de": ["Gibt es etwas zu {k}?", "Was wurde über {k} gesagt?"],
}

STOP = {
    "The", "This", "That", "These", "Those", "There", "Then", "When", "What", "Where", "Who", "Why", "How",
    "And", "But", "For", "With", "After", "Before", "Last", "Next", "Tomorrow", "Yesterday", "Today", "User",
    "Assistant", "Der", "Die", "Das", "Den", "Dem", "Ein", "Eine", "Und", "Aber", "Am", "Im", "Wir", "Ich",
    "Sie", "Er", "Es", "Morgen", "Gestern", "Heute", "Vorgestern", "Nach", "Vor", "Bis", "Mit", "Für", "Auf",
    "Wann", "Was", "Wer", "Wo", "Seit", "Bei", "Als", "Zum", "Zur", "Von", "Vom", "Kannst", "Notiert", "Verstanden",
    "Он", "Она", "Они", "Мы", "Я", "В", "На", "С", "По", "И", "Но", "Вчера", "Завтра", "Сегодня", "Позавчера",
    "Что", "Где", "Когда", "Кто", "После", "До", "Это", "Для", "У", "К", "Из", "О", "А", "Его", "Ее", "Её",
    "January", "February", "March", "April", "May", "June", "July", "August", "September", "October",
    "November", "December", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday",
    "Hey", "Hi", "Oh", "Yes", "Yeah", "Thanks", "Wow", "Sure", "Not", "Our", "Your", "My", "It", "We", "You",
    "They", "He", "She", "If", "So", "Also", "Just", "Some", "All", "One", "Two",
}
CAP_RUN = re.compile(r"(?<![\w])([A-ZÄÖÜА-ЯЁ][\w'’-]+(?:[  ][A-ZÄÖÜА-ЯЁ][\w'’-]+)*)")
WORD = re.compile(r"[^\W\d_]{6,}")


def lang_of(text):
    if re.search(r"[А-Яа-яЁё]", text):
        return "ru"
    if re.search(r"[äöüßÄÖÜ]|\b(der|die|das|und|nicht|ist|wir)\b", text):
        return "de"
    return "en"


def strings_under(node, key):
    if isinstance(node, dict):
        for k, v in node.items():
            if k == key and isinstance(v, str):
                yield v
            else:
                yield from strings_under(v, key)
    elif isinstance(node, list):
        for v in node:
            yield from strings_under(v, key)


def tag_lists(node):
    if isinstance(node, dict):
        for k, v in node.items():
            if k in ("tags", "document_tags") and isinstance(v, list) and all(isinstance(t, str) for t in v):
                yield v
            else:
                yield from tag_lists(v)
    elif isinstance(node, list):
        for v in node:
            yield from tag_lists(v)


def find_scenario(name):
    for sub in ("synthetic", "locomo"):
        p = ROOT / "corpus" / sub / f"{name}.yaml"
        if p.exists():
            return p
    raise SystemExit(f"gen.py: scenario {name} not found")


def load_banks():
    spec = yaml.safe_load(SPEC.read_text(encoding="utf-8"))
    banks = []
    for name in spec["scenarios"]:
        path = find_scenario(name)
        raw = path.read_text(encoding="utf-8")
        doc = yaml.safe_load(raw)
        ids = sorted(set(re.findall(r"/banks/([a-z0-9][a-z0-9-]*)/", raw)) | set(re.findall(r"\bbank: ([a-z0-9-]+)", raw)))
        if len(ids) != 1:
            raise SystemExit(f"gen.py: {name}: want one bank, found {ids}")
        contents = list(strings_under(doc, "content"))
        text = "\n".join(contents)
        counts = {}
        for m in CAP_RUN.finditer(text):
            run = m.group(1).strip()
            words = run.split()
            while words and words[0] in STOP:
                words = words[1:]
            if not words or len(run) > 40:
                continue
            ent = " ".join(words)
            if len(ent) < 3:
                continue
            counts[ent] = counts.get(ent, 0) + 1
        ents = [e for e, _ in sorted(counts.items(), key=lambda kv: (-kv[1], kv[0]))][:10]
        kws = {}
        for w in WORD.findall(text.lower()):
            kws[w] = kws.get(w, 0) + 1
        topics = [w for w, _ in sorted(kws.items(), key=lambda kv: (-kv[1], kv[0]))][:8]
        tags = sorted({t for lst in tag_lists(doc) for t in lst})
        ts = TS_LOCOMO if name.startswith("L01") else TS_HERMES if name.startswith("S30") else TS_SYNTH
        banks.append({"scenario": name, "bank": ids[0], "lang": lang_of(text), "entities": ents,
                      "topics": topics, "tags": tags, "contents": contents, "ts": ts})
    return banks


def date_queries(bank, lang, rng, n):
    year = int(bank["ts"][:4])
    month = int(bank["ts"][5:7])
    out = []
    for _ in range(n):
        m = rng.choice([month, month - 1 if month > 1 else 12, month])
        d = rng.randint(1, 28)
        d2 = min(d + rng.randint(1, 6), 28)
        k = rng.randint(2, 9)
        e = rng.choice(bank["entities"]) if bank["entities"] else None
        wd = rng.choice(WEEKDAYS[lang])
        out.append(rng.choice(date_forms(lang, year, m, d, d2, k, wd, e)))
    return out


def date_forms(lang, year, m, d, d2, k, wd, e):
    if lang == "en":
        forms = [f"What happened on {MONTHS_EN[m-1]} {d}, {year}?", f"What happened on {d} {MONTHS_EN[m-1]} {year}?",
                 f"What happened on {year}-{m:02d}-{d:02d}?", f"What happened on {m}/{d}/{year}?",
                 f"What happened between {MONTHS_EN[m-1]} {d} and {MONTHS_EN[m-1]} {d2}?",
                 f"What happened {k} days ago?", f"What happened {k} weeks ago?", "What happened last week?",
                 "What happened yesterday?", "What is planned for next week?", f"What happened last {wd}?",
                 f"What happened in {MONTHS_EN[m-1]} {year}?", "What happened last month?",
                 f"What is planned for {MONTHS_EN[m-1]} {d}?"]
        if e:
            forms += [f"What did {e} do in {MONTHS_EN[m-1]} {year}?", f"What did {e} do on {MONTHS_EN[m-1]} {d}?",
                      f"What did {e} do {k} days ago?"]
    elif lang == "ru":
        forms = [f"Что произошло {d} {MONTHS_RU_GEN[m-1]} {year} года?", f"Что было {d:02d}.{m:02d}.{year}?",
                 f"Что было {year}-{m:02d}-{d:02d}?", f"Что произошло с {d} по {d2} {MONTHS_RU_GEN[m-1]}?",
                 f"Что случилось {k} дня назад?", f"Что было {k} недели назад?", "Что было на прошлой неделе?",
                 "Что было вчера?", "Что запланировано на следующей неделе?", f"Что было в прошлую {wd}?",
                 f"Что было в {MONTHS_RU_PREP[m-1]} {year} года?", "Что было в прошлом месяце?",
                 f"Что запланировано на {d} {MONTHS_RU_GEN[m-1]}?"]
        if e:
            forms += [f"Что делал {e} в {MONTHS_RU_PREP[m-1]}?", f"Что делал {e} {d} {MONTHS_RU_GEN[m-1]}?",
                      f"Что делал {e} {k} дня назад?"]
    else:
        forms = [f"Was ist am {d}. {MONTHS_DE[m-1]} {year} passiert?", f"Was war am {d:02d}.{m:02d}.{year}?",
                 f"Was war am {year}-{m:02d}-{d:02d}?", f"Was ist zwischen dem {d}. und {d2}. {MONTHS_DE[m-1]} passiert?",
                 f"Was ist vor {k} Tagen passiert?", f"Was war vor {k} Wochen?", "Was war letzte Woche?",
                 "Was war gestern?", "Was steht nächste Woche an?", f"Was war letzten {wd}?",
                 f"Was war im {MONTHS_DE[m-1]} {year}?", "Was war letzten Monat?",
                 f"Was ist für den {d}. {MONTHS_DE[m-1]} geplant?"]
        if e:
            forms += [f"Was hat {e} im {MONTHS_DE[m-1]} gemacht?", f"Was hat {e} am {d}. {MONTHS_DE[m-1]} gemacht?",
                      f"Was hat {e} vor {k} Tagen gemacht?"]
    return forms


UNICODE_EDGE = [
    ("Mari​sol greyhound", "zero-width space inside a word"),
    ("Café on Mill Row", "combining acute (NFD)"),
    ("Café on Mill Row", "precomposed é (NFC)"),
    ("﻿Who adopted the greyhound?", "BOM prefix"),
    ("Biscuit the greyhound \U0001F415 adopted when?", "emoji between words"),
    ("Who is Theo? Where is the studio?", "U+2028 line separator"),
    ("Marisol\x00 greyhound", "NUL inside the query (sanitized away)"),
    ("\x07Theo pottery studio\x7f", "BEL and DEL (sanitized away)"),
    ("Biscuit \ud83d greyhound", "lone high surrogate (sanitized away)"),
    ("Theo\tpottery\r\nstudio", "tab, CR and LF are kept"),
    ("Ｍａｒｉｓｏｌ ｇｒｅｙｈｏｕｎｄ", "full-width letters"),
    ("İstanbul trip plans", "Turkish dotted capital I"),
    ("Straße und Gärten im Februar", "German sharp s"),
    ("ǅemal visited the harbour", "titlecase digraph"),
    ("𝐌𝐚𝐫𝐢𝐬𝐨𝐥 𝐠𝐫𝐞𝐲𝐡𝐨𝐮𝐧𝐝", "mathematical bold letters"),
    ("מה קרה אתמול?", "Hebrew, right to left"),
    ("ماذا حدث أمس؟", "Arabic, right to left"),
    ("昨天发生了什么？", "Chinese"),
    ("先週の土曜日に何がありましたか", "Japanese"),
    ("Ёлка и ёж на даче", "Cyrillic yo"),
    ("Hof­garten Ausflug", "soft hyphen"),
    ("Mill Row studio", "no-break space"),
    ("_", "underscore only: a word character, valid"),
    ("42", "digits only"),
    ("x" * 600, "one 600-character word"),
]
NON_WORD = ["", " ", "???", "!!!", "...", "—", "\U0001F600\U0001F389", "​", "#$%^&*", "\x01\x02", "¿¡", "→ ← ↑",
            "( ) [ ] { }"]
MISSING_BANKS = ["no-such-bank", "s99-missing", "locomo-404", "ghost-bank-ru", "deleted-bank-de", "hermes-s31"]


def query_tokens(q):
    return truncate_to_tokens(q, MAX_QUERY_TOKENS).original_tokens


def embedded_text(q):
    return _truncate_query_to_token_limit(sanitize_text(q) or "", MAX_QUERY_TOKENS)


def dumps(obj, ascii_only):
    return json.dumps(obj, ensure_ascii=ascii_only)


def has_surrogate(s):
    return any(0xD800 <= ord(c) <= 0xDFFF for c in s)


def build():
    rng = random.Random(SEED)
    banks = load_banks()
    by_bank = {b["bank"]: b for b in banks}
    base = []
    seen = set()

    def add(qid, bank, scenario, lang, query, types, ts, cats, status=200):
        if query in seen:
            return False
        seen.add(query)
        base.append({"id": qid, "bank": bank, "scenario": scenario, "lang": lang, "query": query, "types": types,
                     "ts": ts, "cats": cats, "status": status})
        return True

    locomo = json.loads(LOCOMO.read_text(encoding="utf-8"))
    for i, qa in enumerate(locomo["qa"]):
        add(f"lc-{i:03d}", "locomo-1", "L01-locomo-sessions-1-6", "en", qa["question"].strip(),
            ["world", "experience", "observation"], TS_LOCOMO, ["locomo"])

    for q in yaml.safe_load(SYNTHETIC.read_text(encoding="utf-8"))["queries"]:
        cats = ["synthetic"] + (["date"] if "date query" in q.get("note", "") else [])
        add(f"sy-{q['id']}", q["bank"], q["scenario"], q["lang"], q["query"], q["types"], q["query_timestamp"], cats)

    n = 0
    for b in banks:
        langs = [b["lang"]] + [lg for lg in ("en", "ru", "de") if lg != b["lang"]]
        for j, e in enumerate(b["entities"][:6]):
            lang = langs[0] if j % 3 else langs[1 + (j // 3) % 2]
            tpl = ENTITY_TEMPLATES[lang][(n + j) % len(ENTITY_TEMPLATES[lang])]
            e2 = b["entities"][(j + 1) % len(b["entities"])]
            q = tpl.format(e=e, e2=e2)
            if add(f"en-{n:04d}", b["bank"], b["scenario"], lang, q, TYPES_ROTATION[n % 6], b["ts"], ["entity"]):
                n += 1
        for j, k in enumerate(b["topics"][:3]):
            lang = langs[j % len(langs)] if j else langs[0]
            tpl = TOPIC_TEMPLATES[lang][(n + j) % 2]
            if add(f"tp-{n:04d}", b["bank"], b["scenario"], lang, tpl.format(k=k), TYPES_ROTATION[n % 6], b["ts"], ["topic"]):
                n += 1

    dated = 0
    attempts = 0
    while dated < 230 and attempts < 20000:
        attempts += 1
        b = banks[attempts % len(banks)]
        lang = b["lang"] if attempts % 3 else ("en", "ru", "de")[attempts % 3]
        q = date_queries(b, lang, rng, 1)[0]
        if add(f"dt-{dated:04d}", b["bank"], b["scenario"], lang, q, TYPES_ROTATION[attempts % 6], b["ts"], ["date"]):
            dated += 1

    for i in range(52):
        b = banks[(i * 7) % len(banks)]
        lang = b["lang"]
        head = {"en": "You are the family assistant running the morning review. Read the notes below and answer.",
                "ru": "Ты семейный ассистент и делаешь утренний обзор. Прочитай заметки ниже и ответь.",
                "de": "Du bist der Familienassistent beim Morgenüberblick. Lies die Notizen unten und antworte."}[lang]
        parts = [f"{head} (run {i + 1})"]
        k = 0
        while query_tokens("\n".join(parts)) <= 540:
            c = b["contents"][k % len(b["contents"])] if b["contents"] else "nothing noted"
            parts.append(f"Note {k + 1}: {c[:400]}")
            k += 1
        e = b["entities"][i % len(b["entities"])] if b["entities"] else "the family"
        parts.append({"en": f"Question: what is new about {e}?", "ru": f"Вопрос: что нового о {e}?",
                      "de": f"Frage: was gibt es Neues über {e}?"}[lang])
        add(f"lg-{i:03d}", b["bank"], b["scenario"], lang, "\n".join(parts), ["observation", "world"], b["ts"], ["long"])

    s12 = by_bank["s12-en"]
    for i, (q, note) in enumerate(UNICODE_EDGE):
        add(f"uc-{i:03d}", s12["bank"], s12["scenario"], "xx", q, ["world", "experience", "observation"], TS_SYNTH,
            ["unicode"])
    for i, q in enumerate(NON_WORD):
        add(f"nw-{i:03d}", s12["bank"], s12["scenario"], "xx", q, ["world", "experience", "observation"], TS_SYNTH,
            ["nonword"], 422 if not q.strip() else 200)
    for i, bank in enumerate(MISSING_BANKS):
        add(f"nb-{i:03d}", bank, None, "en", f"What happened last week in {bank}?", ["observation", "world"], TS_SYNTH,
            ["missing_bank"], 404)

    rows = profile_rows(base)
    ok = [q for q in base if q["status"] == 200 and "long" not in q["cats"] and "nonword" not in q["cats"]]
    vocab = sorted({t for b in banks for t in b["tags"]})
    rows += variant_rows(rng, ok, {b: v["tags"] for b, v in by_bank.items()}, vocab, N_VARIANTS)
    return base, rows


def profile_rows(base):
    sdk = json.loads(SDK_RECALL.read_text(encoding="utf-8"))
    tmpl = json.loads(sdk["body"])
    if json.dumps(tmpl) != sdk["body"]:
        raise SystemExit("gen.py: corpus/sdk-bodies/recall.json body is not json.dumps of itself")

    rows = []
    for q in base:
        if q["status"] == 200 and not tokenize_query(q["query"]) and "nonword" not in q["cats"]:
            raise SystemExit(f"gen.py: {q['id']}: no word characters but expected 200")
        if q["status"] == 422 and tokenize_query(q["query"]):
            raise SystemExit(f"gen.py: {q['id']}: has word characters but expected 422")
        emb = embedded_text(q["query"]) if q["status"] == 200 and tokenize_query(q["query"]) else None
        common = {"base": q["id"], "bank": q["bank"], "scenario": q["scenario"], "lang": q["lang"], "cats": q["cats"],
                  "expect_status": q["status"], "embed_text": emb, "query_tokens": query_tokens(q["query"])}
        exact = {"query": q["query"], "types": q["types"], "query_timestamp": q["ts"]}
        rows.append({"id": q["id"] + ".exact", "profile": "exact", **common,
                     "body": dumps(exact, has_surrogate(q["query"]))})
        h = dict(tmpl)
        h["query"] = q["query"]
        rows.append({"id": q["id"] + ".hermes", "profile": "hermes", **common, "body": json.dumps(h)})
        d = {k: v for k, v in h.items() if k not in ("types", "include")}
        rows.append({"id": q["id"] + ".sdk", "profile": "sdk-default", **common, "body": json.dumps(d)})
    return rows


def variant_rows(rng, ok, bank_tags, vocab, n):
    tagged = [q for q in ok if bank_tags.get(q["bank"])]
    dims = ["budget", "max_tokens", "include", "prefer_observations", "min_scores", "tags", "tag_groups",
            "temporal_window", "query_timestamp", "rerank", "types"]
    rows = []
    for i in range(n):
        primary = dims[i % len(dims)]
        picks = [primary] + rng.sample([d for d in dims if d != primary], rng.choice([0, 0, 1, 2]))
        if "tags" in picks and "tag_groups" in picks:
            picks.remove("tag_groups" if primary == "tags" else "tags")
        pool = tagged if ("tags" in picks or "tag_groups" in picks) and rng.random() < 0.6 else ok
        q = pool[rng.randrange(len(pool))]
        btags = bank_tags.get(q["bank"]) or vocab
        body = {"query": q["query"], "types": q["types"], "query_timestamp": q["ts"]}
        cats = list(q["cats"])
        status = 200
        embeds = True
        for dim in picks:
            if dim == "budget":
                body["budget"] = rng.choice(["low", "high", "mid"])
            elif dim == "max_tokens":
                body["max_tokens"] = [1, 50, 300, 4096][i // len(dims) % 4]
            elif dim == "include":
                inc = rng.choice([
                    {"entities": {"max_tokens": 500}},
                    {"chunks": {"max_tokens": 1000}},
                    {"source_facts": {"max_tokens": 2000, "max_tokens_per_observation": 300}},
                    {"entities": {"max_tokens": 500}, "chunks": {"max_tokens": 1000},
                     "source_facts": {"max_tokens": 2000, "max_tokens_per_observation": -1}},
                    {"entities": None, "chunks": None, "source_facts": None},
                    {"source_facts": {}},
                ])
                body["include"] = inc
            elif dim == "prefer_observations":
                body["prefer_observations"] = rng.choice([True, False, None])
            elif dim == "min_scores":
                body["min_scores"] = rng.choice([{"semantic": 0.2}, {"final": 0.3}, {"semantic": 0.1, "final": 0.1},
                                                 {"reranker": 0.2}, {"reranker": 0.5, "final": 0.2}, {"keyword": 0.1}])
            elif dim == "tags":
                mode = TAGS_MATCH[i // len(dims) % 5]
                k = rng.choice([1, 1, 2])
                body["tags"] = rng.sample(btags, min(k, len(btags)))
                body["tags_match"] = mode
                cats.append("tags_match:" + mode)
            elif dim == "tag_groups":
                t1, t2 = rng.choice(btags), rng.choice(btags)
                leaf = {"tags": [t1]}
                fuzzy = {"tags": [t1[:-1] if len(t1) > 3 else t1 + "s"], "resolve": "fuzzy", "match": rng.choice(["any", "all", "exact"])}
                g = rng.choice([
                    [leaf],
                    [{"and": [leaf, {"tags": [t2], "match": "any"}]}],
                    [{"or": [leaf, {"tags": [t2], "match": "all_strict"}]}],
                    [{"not": leaf}],
                    [fuzzy],
                    [leaf, {"not": {"tags": [t2]}}],
                ])
                body["tag_groups"] = g
                if g == [fuzzy]:
                    cats.append("tag_groups:fuzzy")
            elif dim == "temporal_window":
                y = q["ts"][:4]
                m = int(q["ts"][5:7])
                pm = m - 1 if m > 1 else 12
                py = y if m > 1 else str(int(y) - 1)
                choice = rng.randrange(5)
                if choice == 0:
                    body["temporal_window"] = {"start": f"{py}-{pm:02d}-20T00:00:00+01:00", "end": f"{y}-{m:02d}-01T00:00:00+01:00"}
                elif choice == 1:
                    body["temporal_window"] = {"start": f"{py}-{pm:02d}-01T00:00:00", "end": f"{y}-{m:02d}-01T00:00:00"}
                elif choice == 2:
                    body["temporal_window"] = {"start": f"{py}-{pm:02d}-25T00:00:00Z", "end": f"{py}-{pm:02d}-28T23:59:59Z"}
                elif choice == 3:
                    body["temporal_window"] = {"start": f"{y}-01-01T00:00:00+00:00", "end": f"{y}-12-31T00:00:00+00:00"}
                else:
                    body["temporal_window"] = {"start": f"{y}-{m:02d}-01T00:00:00+01:00", "end": f"{py}-{pm:02d}-01T00:00:00+01:00"}
                    status, embeds = 422, False
                    cats.append("temporal_window:end_before_start")
            elif dim == "query_timestamp":
                kind = ["naive", "aware", "z", "absent", "null"][i // len(dims) % 5]
                ts = q["ts"]
                if kind == "naive":
                    body["query_timestamp"] = ts[:19]
                elif kind == "z":
                    body["query_timestamp"] = ts[:19] + "Z"
                elif kind == "absent":
                    del body["query_timestamp"]
                elif kind == "null":
                    body["query_timestamp"] = None
                cats.append("query_timestamp:" + kind)
            elif dim == "rerank":
                kind = rng.choice(["prune", "dedup", "both", "nulls", "null", "empty"])
                body["rerank"] = {"prune": {"prune": True}, "dedup": {"dedup": True},
                                  "both": {"prune": True, "dedup": False}, "nulls": {"prune": None, "dedup": None},
                                  "null": None, "empty": {}}[kind]
                cats.append("rerank:" + kind)
            elif dim == "types":
                t = rng.choice([["world"], ["experience"], ["observation"], ["observation", "world"],
                                ["world", "observation", "experience"], [], ["opinion"], ["world", "opinion"], ["bogus"]])
                body["types"] = t
                if t == ["bogus"]:
                    status, embeds = 422, False
                    cats.append("types:invalid")
                elif not [x for x in t if x != "opinion"]:
                    embeds = False
                    cats.append("types:empty")
        if rng.random() < 0.1:
            body["trace"] = True
            cats.append("trace")
        if status != 200:
            embeds = False
        rows.append({"id": f"{q['id']}.v{i:04d}", "profile": "variant", "base": q["id"], "bank": q["bank"],
                     "scenario": q["scenario"], "lang": q["lang"], "cats": cats + ["dims:" + ",".join(sorted(picks))],
                     "expect_status": status, "embed_text": embedded_text(q["query"]) if embeds else None,
                     "query_tokens": query_tokens(q["query"]), "body": dumps(body, has_surrogate(q["query"]))})
    return rows


COPY_ESC = re.compile(r"\\(?:([0-7]{1,3})|x([0-9A-Fa-f]{1,2})|(.))")
COPY_CHARS = {"b": "\b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v"}


def copy_unescape(v):
    def sub(m):
        if m.group(1):
            return chr(int(m.group(1), 8))
        if m.group(2):
            return chr(int(m.group(2), 16))
        return COPY_CHARS.get(m.group(3), m.group(3))
    return COPY_ESC.sub(sub, v)


def dump_table(table):
    pg_bin = Path(os.environ.get("HS_PG_BIN") or Path.home() / ".pg0" / "installation" / "18.7.0" / "bin")
    out = subprocess.run([str(pg_bin / "pg_restore"), "-a", "-t", table, "-f", "-", str(FAMILY_DUMP)],
                         check=True, capture_output=True).stdout.decode("utf-8")
    cols, rows, inside = None, [], False
    for line in out.split("\n"):
        if line.startswith(f"COPY public.{table} ("):
            cols = line[line.index("(") + 1:line.index(")")].split(", ")
            inside = True
        elif inside and line == "\\.":
            break
        elif inside:
            rows.append({c: None if v == "\\N" else copy_unescape(v) for c, v in zip(cols, line.split("\t"))})
    if cols is None:
        raise SystemExit(f"gen.py: no COPY data for {table} in {FAMILY_DUMP.relative_to(ROOT)}")
    return rows


def pg_iso(ts):
    return dt.datetime.fromisoformat(ts.replace(" ", "T")).isoformat()


def family_ts(day, hour=10):
    return f"{day.isoformat()}T{hour:02d}:00:00+01:00"


def build_private():
    rng = random.Random(SEED)
    prod = yaml.safe_load(PROD_QUERIES.read_text(encoding="utf-8"))
    ts_default = prod["defaults"]["query_timestamp"]
    prod_types = prod["defaults"]["types"]
    units = sorted((u for u in dump_table("memory_units") if u["bank_id"] == FAMILY_BANK), key=lambda u: u["id"])
    ents = sorted((e for e in dump_table("entities") if e["bank_id"] == FAMILY_BANK),
                  key=lambda e: (-int(e["mention_count"]), e["canonical_name"]))
    entities = [e["canonical_name"] for e in ents if len(e["canonical_name"]) >= 3][:45]
    tags = sorted({t for u in units if u["tags"] for t in u["tags"].strip("{}").split(",") if t})
    days = sorted({dt.date.fromisoformat(u[k][:10]) for u in units for k in ("occurred_start", "mentioned_at") if u[k]})
    base = []
    seen = set()

    def add(qid, lang, query, types, ts, cats):
        if query in seen:
            return False
        seen.add(query)
        base.append({"id": qid, "bank": FAMILY_BANK, "scenario": FAMILY_BANK, "lang": lang, "query": query,
                     "types": types, "ts": ts, "cats": cats, "status": 200})
        return True

    crons = []
    for q in prod["queries"]:
        kind = q["kind"]
        if kind in ("chat", "cron"):
            add(f"pj-{q['id']}", lang_of(q["query"]), q["query"], prod_types, pg_iso(q["seen"]["last"]),
                ["prod", "journal", kind])
            if kind == "cron":
                crons.append(q["query"])
        else:
            add(f"fq-{q['id']}", q["lang"], q["query"], TYPES_ROTATION[len(base) % 6], ts_default, [kind])
    reqs = sorted((r for r in dump_table("llm_requests")
                   if r["bank_id"] == FAMILY_BANK and r["scope"] == "embedding_query"),
                  key=lambda r: (r["started_at"], r["id"]))
    for i, r in enumerate(reqs):
        for text in json.loads(r["input"])["texts"]:
            if add(f"pl-{i:03d}", lang_of(text), text, prod_types, pg_iso(r["started_at"]), ["prod", "llm_requests"]):
                if text.startswith("[IMPORTANT: You are running as a scheduled cron job"):
                    crons.append(text)

    langs = ("ru", "de", "en")
    n = 0
    for j, e in enumerate(entities):
        lang = langs[j % 3]
        tpl = ENTITY_TEMPLATES[lang][j % len(ENTITY_TEMPLATES[lang])]
        if add(f"en-{n:04d}", lang, tpl.format(e=e, e2=entities[(j + 1) % len(entities)]), TYPES_ROTATION[n % 6],
               ts_default, ["synthetic", "entity"]):
            n += 1
    facts = [u for u in units if u["fact_type"] in ("world", "experience")]
    kws = {}
    for u in units:
        for w in WORD.findall(u["text"].lower()):
            kws[w] = kws.get(w, 0) + 1
    for j, (k, _) in enumerate(sorted(kws.items(), key=lambda kv: (-kv[1], kv[0]))[:24]):
        lang = langs[j % 3]
        if add(f"tp-{n:04d}", lang, TOPIC_TEMPLATES[lang][j % 2].format(k=k), TYPES_ROTATION[n % 6], ts_default,
               ["synthetic", "topic"]):
            n += 1
    for u in facts:
        words = u["text"].split()
        if len(words) >= 4 and add(f"ft-{n:04d}", lang_of(u["text"]), " ".join(words[:8]), TYPES_ROTATION[n % 6],
                                   ts_default, ["synthetic", "fact_text"]):
            n += 1

    dated = 0
    attempts = 0
    while dated < 150 and attempts < 20000:
        attempts += 1
        anchor = days[attempts % len(days)]
        lang = langs[attempts % 3]
        day = anchor + dt.timedelta(days=rng.randint(-3, 3))
        last = ((day.replace(day=28) + dt.timedelta(days=4)).replace(day=1) - dt.timedelta(days=1)).day
        d2 = min(day.day + rng.randint(1, 6), last)
        k = rng.randint(2, 9)
        wd = rng.choice(WEEKDAYS[lang])
        e = rng.choice(entities) if entities else None
        q = rng.choice(date_forms(lang, day.year, day.month, day.day, d2, k, wd, e))
        ts = family_ts(anchor + dt.timedelta(days=rng.randint(1, 10)))
        if add(f"dt-{dated:04d}", lang, q, TYPES_ROTATION[attempts % 6], ts, ["synthetic", "date"]):
            dated += 1

    notes = [u["text"] for u in units]
    for i in range(40):
        head = crons[i % len(crons)]
        target = 540 if i % 2 == 0 else 200 + (i * 37) % 250
        parts = [head, f"(run {i + 1})"]
        k = i * 5
        while query_tokens("\n".join(parts)) <= target:
            parts.append(f"Note {k + 1}: {notes[k % len(notes)][:400]}")
            k += 1
        add(f"lg-{i:03d}", lang_of(head), "\n".join(parts), prod_types, ts_default, ["long", "cron"])

    rows = profile_rows(base)
    ok = [q for q in base if "long" not in q["cats"]]
    rows += variant_rows(rng, ok, {FAMILY_BANK: tags}, tags, N_FAMILY_VARIANTS)
    return base, rows


def private_mins(base, rows):
    syn = [q for q in base if "synthetic" in q["cats"]]
    mins = {"prod": (count(base, "prod"), 20), "fact": (count(base, "fact"), 100), "synthetic": (len(syn), 200),
            "date": (count(base, "date"), 100)}
    for lang in ("ru", "de", "en"):
        mins[f"synthetic_{lang}"] = (sum(1 for q in syn if q["lang"] == lang), 40)
    mins["long"] = (count(base, "long"), 40)
    mins["long_over_500_tokens"] = (long_over_500(base), 20)
    mins["variants"] = (sum(1 for r in rows if r["profile"] == "variant"), 500)
    return mins


def render(rows):
    lines = []
    for r in rows:
        ordered = {k: r[k] for k in ("id", "base", "profile", "bank", "scenario", "lang", "cats", "expect_status",
                                     "query_tokens", "embed_text", "body")}
        try:
            line = json.dumps(ordered, ensure_ascii=False)
            line.encode("utf-8")
        except UnicodeEncodeError:
            line = json.dumps(ordered, ensure_ascii=True)
        lines.append(line)
    return "\n".join(lines) + "\n"


def count(base, cat):
    return sum(1 for q in base if cat in q["cats"])


def long_over_500(base):
    return sum(1 for q in base if "long" in q["cats"] and query_tokens(q["query"]) > 500)


def public_mins(base, rows):
    mins = {"base": (len(base), 600), "date": (count(base, "date"), 200), "long": (count(base, "long"), 50),
            "unicode": (count(base, "unicode"), 20), "nonword": (count(base, "nonword"), 10),
            "missing_bank": (count(base, "missing_bank"), 5),
            "variants": (sum(1 for r in rows if r["profile"] == "variant"), 1500)}
    mins["long_over_500_tokens"] = (long_over_500(base), 50)
    return mins


def check(base, rows, mins):
    errs = []
    for k, (have, want) in mins.items():
        if have < want:
            errs.append(f"{k}: {have} < {want}")
    for p in ("exact", "hermes", "sdk-default"):
        if sum(1 for r in rows if r["profile"] == p) != len(base):
            errs.append(f"profile {p}: not one row per base query")
    ids = [r["id"] for r in rows]
    if len(set(ids)) != len(ids):
        errs.append("duplicate row ids")
    if len({q["query"] for q in base}) != len(base):
        errs.append("duplicate base query texts")
    cats = {c for r in rows for c in r["cats"]}
    want = [f"tags_match:{m}" for m in TAGS_MATCH] + [f"query_timestamp:{k}" for k in ("naive", "aware", "z")] + [
        "tag_groups:fuzzy", "rerank:prune", "rerank:dedup", "rerank:null", "trace"]
    errs += [f"no variant with {c}" for c in want if c not in cats]
    var = [json.loads(r["body"]) for r in rows if r["profile"] == "variant"]
    for key, vals in (("budget", ["low", "high"]), ("max_tokens", [1, 50, 300, 4096])):
        errs += [f"no variant with {key}={v}" for v in vals if not any(b.get(key) == v for b in var)]
    for key in ("entities", "chunks", "source_facts"):
        if not any(isinstance(b.get("include"), dict) and b["include"].get(key) for b in var):
            errs.append(f"no variant with include.{key}")
    for key in ("prefer_observations", "temporal_window"):
        if not any(key in b for b in var):
            errs.append(f"no variant with {key}")
    if not any("reranker" in (b.get("min_scores") or {}) for b in var):
        errs.append("no variant with min_scores.reranker")
    if not any("rerank" not in b for b in var):
        errs.append("no variant without rerank")
    trace = sum(1 for b in var if b.get("trace"))
    if not 0.05 <= trace / len(var) <= 0.15:
        errs.append(f"trace share {trace / len(var):.3f} not ~10%")
    return errs


def main():
    logging.disable(logging.WARNING)
    ap = argparse.ArgumentParser()
    ap.add_argument("--check", action="store_true", help="exit 1 if the file is stale or a minimum is not met")
    ap.add_argument("--private", action="store_true", help="the family corpus from corpus/private/recall/family.dump")
    a = ap.parse_args()
    if a.private:
        out = FAMILY_OUT
        base, rows = build_private()
        mins = private_mins(base, rows)
    else:
        out = OUT
        base, rows = build()
        mins = public_mins(base, rows)
    text = render(rows)
    errs = check(base, rows, mins)
    for k, (have, want) in mins.items():
        print(f"{k}: {have} (min {want})")
    print(f"rows: {len(rows)}; embedded texts: {len({r['embed_text'] for r in rows if r['embed_text'] is not None})}")
    if a.check:
        if not out.exists() or out.read_text(encoding="utf-8") != text:
            errs.append(f"{out.relative_to(ROOT)} is stale: run tools/recallcorpus/gen.py")
    else:
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(text, encoding="utf-8")
        print(f"wrote {out.relative_to(ROOT)}")
    for e in errs:
        print("FAIL:", e, file=sys.stderr)
    sys.exit(1 if errs else 0)


if __name__ == "__main__":
    main()
