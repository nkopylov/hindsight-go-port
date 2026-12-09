"""Temporal query-analyzer corpus (plan phase 3 P3.12) -> testdata/temporal/corpus.jsonl.

Run: .venv-ref/bin/python -I tools/temporalcorpus/gen.py [--check]
Row: {"id", "query", "ref", "lang", "source", "category"}; ref is an ISO datetime (naive or aware).
Sources: golden (non-zh keys of the upstream query_analyzer_golden.json), qa_corpus (query_analyzer_corpus.py
inputs, every category, at aware references the golden file lacks), template (en/ru/de date phrases x 20
references), nontemporal (plain text, cron-like and long prompts), zh (rows with a U+4E00..U+9FFF character, the P3-D2 predicate; report only).
Deterministic: fixed order, string-seeded random.Random per (lang, template, reference); first (query, ref)
occurrence wins. --check regenerates and compares, then checks the sizes: >=5000 rows, >=1000 rows per
en/ru/de, >=1500 rows on the dateparser path of testdata/temporal/expected.en-ru-de.jsonl.
"""

import datetime as dt
import importlib.util
import json
import os
import random
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
TESTS = os.path.join(ROOT, "reference", "hindsight-api-slim", "tests")
GOLDEN = os.path.join(TESTS, "data", "query_analyzer_golden.json")
OUT = os.path.join(ROOT, "testdata", "temporal", "corpus.jsonl")
EXPECTED = os.path.join(ROOT, "testdata", "temporal", "expected.en-ru-de.jsonl")

REFS = [
    "2026-08-12T14:30:45.123456",
    "2026-01-01T00:00:00",
    "2026-12-31T23:59:59",
    "2024-02-29T12:00:00",
    "2026-08-03T09:00:00",
    "2026-08-09T18:00:00",
    "2026-01-31T23:30:00",
    "2026-03-01T00:05:00",
    "2026-04-30T16:45:00",
    "2026-09-30T23:59:59",
    "2027-01-04T07:00:00",
    "2026-12-07T09:00:00",
    "2025-12-31T12:00:00+01:00",
    "2026-06-30T23:59:59.999999-05:00",
    "2026-11-30T08:15:00+01:00",
    "2026-12-06T22:00:00-05:00",
    "2028-02-29T00:00:00+01:00",
    "2026-10-25T02:30:00+01:00",
    "2026-07-05T12:00:00-05:00",
    "2026-05-17T10:20:30.500000+01:00",
]
QA_REFS = ["2026-08-12T14:30:45.123456+01:00", "2026-03-01T00:30:00-05:00"]
NONTEMPORAL_REFS = ["2026-08-12T14:30:45.123456", "2026-01-01T00:00:00", "2026-12-06T22:00:00-05:00"]

CATEGORY_LANG = {"period_de": "de", "period_ru": "ru", "period_es": "es", "period_it": "it", "period_fr": "fr"}
DE_WORDS = ("januar", "februar", "märz", "juni", "juli", "oktober", "dezember", "besprechung", "vor", "tagen")
ES_WORDS = ("enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre", "reunión", "hace")
IT_WORDS = ("gennaio", "febbraio", "aprile", "maggio", "giugno", "luglio", "settembre", "ottobre", "dicembre", "riunione", "giorni fa")
FR_WORDS = ("janvier", "février", "mars", "avril", "juin", "juillet", "août", "aout", "septembre", "octobre", "décembre", "réunion", "il y a")


def _cjk(s):
    return any("\u4e00" <= c <= "\u9fff" for c in s)


def lang_of(query, category):
    if _cjk(query):
        return "zh"
    if category in CATEGORY_LANG:
        return CATEGORY_LANG[category]
    q = query.lower()
    if any("\u0400" <= c <= "\u04ff" for c in q):
        return "ru"
    if any("\uac00" <= c <= "\ud7af" for c in q):
        return "ko"
    words_in_q = set(re.findall(r"\w+", q))
    for lang, words in (("de", DE_WORDS), ("es", ES_WORDS), ("it", IT_WORDS), ("fr", FR_WORDS)):
        if any(w in q if " " in w else w in words_in_q for w in words):
            return lang
    if any(w in q for w in ("o que aconteceu", "há ")):
        return "pt"
    return "en"


def _load_qa_corpus():
    spec = importlib.util.spec_from_file_location("query_analyzer_corpus", os.path.join(TESTS, "query_analyzer_corpus.py"))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod.build_corpus()


# ---- templates --------------------------------------------------------------------------------

EN_MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"]
EN_MON = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]
EN_DAYS = ["monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"]
EN_NUM = ["one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve", "thirteen",
          "fifteen", "twenty", "twenty-one", "thirty", "forty-five", "ninety-nine"]
RU_GEN = ["января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"]
RU_NOM = ["январь", "февраль", "март", "апрель", "май", "июнь", "июль", "август", "сентябрь", "октябрь", "ноябрь", "декабрь"]
RU_DAYS_ACC = ["понедельник", "вторник", "среду", "четверг", "пятницу", "субботу", "воскресенье"]
RU_NUM = ["один", "два", "три", "четыре", "пять", "десять", "двадцать"]
DE_MONTHS = ["Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"]
DE_DAYS = ["Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag", "Sonntag"]
DE_NUM = ["einem", "zwei", "drei", "vier", "fünf", "zehn", "zwanzig"]


def _ru_plural(n, one, few, many):
    if n % 10 == 1 and n % 100 != 11:
        return one
    if 2 <= n % 10 <= 4 and not 12 <= n % 100 <= 14:
        return few
    return many


def _de_plural(n, one, many):
    return one if n == 1 else many


class P:
    """Random parameters for one (template, reference) cell, around the reference date."""

    def __init__(self, rng, ref):
        self.r = rng
        day = ref.date() + dt.timedelta(days=rng.randint(-420, 30))
        self.y, self.m, self.d = day.year, day.month, day.day
        self.d12 = rng.randint(1, 12)
        self.n = rng.randint(1, 30)
        self.h = rng.randint(0, 23)
        self.h12 = rng.randint(1, 12)
        self.mm = rng.choice([0, 5, 15, 30, 45, 59])
        self.wd = rng.randint(0, 6)
        self.num = rng.randrange(7)
        self.yy = rng.choice([ref.year - 3, ref.year - 1, ref.year, ref.year + 1])
        other = day + dt.timedelta(days=rng.randint(1, 60))
        self.y2, self.m2, self.d2 = other.year, other.month, other.day

    @property
    def iso(self):
        return f"{self.y:04d}-{self.m:02d}-{self.d:02d}"

    @property
    def iso2(self):
        return f"{self.y2:04d}-{self.m2:02d}-{self.d2:02d}"


EN = [
    lambda p: p.iso,
    lambda p: f"what happened on {p.iso}",
    lambda p: f"{p.m}/{p.d}/{p.y}",
    lambda p: f"{p.d12}/{p.d}/{p.y}",
    lambda p: f"{p.d:02d}.{p.m:02d}.{p.y}",
    lambda p: f"{EN_MONTHS[p.m - 1]} {p.d}, {p.y}",
    lambda p: f"{p.d} {EN_MONTHS[p.m - 1]} {p.y}",
    lambda p: f"what did we decide on {EN_MONTHS[p.m - 1]} {p.d}th",
    lambda p: f"on the {p.d}th",
    lambda p: f"{EN_MON[p.m - 1]} {p.d}",
    lambda p: f"{p.d}-{EN_MON[p.m - 1]}-{p.y}",
    lambda p: f"{p.n} days ago",
    lambda p: f"{p.n} weeks ago",
    lambda p: f"{p.n} months ago",
    lambda p: f"what did I eat {p.n} hours ago",
    lambda p: f"{p.n % 5 + 1} years ago",
    lambda p: f"{EN_NUM[p.num]} days ago",
    lambda p: f"{EN_NUM[p.num + 6]} weeks ago",
    lambda p: f"{EN_NUM[p.num + 12]} days ago",
    lambda p: f"last {EN_DAYS[p.wd]}",
    lambda p: f"next {EN_DAYS[p.wd]}",
    lambda p: f"this {EN_DAYS[p.wd]}",
    lambda p: f"what did I do on {EN_DAYS[p.wd]}",
    lambda p: f"since {EN_DAYS[p.wd]}",
    lambda p: f"yesterday at {p.h12}am",
    lambda p: f"tomorrow at {p.h12}pm",
    lambda p: f"today at {p.h12}:{p.mm:02d}pm",
    lambda p: f"at {p.h12}am",
    lambda p: f"{p.h12}am meeting",
    lambda p: f"call at {p.h:02d}:{p.mm:02d}",
    lambda p: "a fortnight ago",
    lambda p: "this morning",
    lambda p: "tonight",
    lambda p: f"in {p.n} days",
    lambda p: f"in {EN_NUM[p.num]} weeks",
    lambda p: "last week",
    lambda p: "last month",
    lambda p: "last year",
    lambda p: "last weekend",
    lambda p: f"notes from {EN_MONTHS[p.m - 1]} {p.yy}",
    lambda p: f"in {p.yy}",
    lambda p: f"what happened during {p.yy}",
    lambda p: f"what did we discuss in {EN_MONTHS[p.m - 1]}",
    lambda p: f"the {EN_MONTHS[p.m - 1]} meeting",
    lambda p: f"dentist appointment on {EN_MONTHS[p.m - 1]} {p.d} at {p.h12}pm",
    lambda p: f"between {p.iso} and {p.iso2}",
    lambda p: f"from {EN_MON[p.m - 1]} {p.d} to {EN_MON[p.m2 - 1]} {p.d2}",
    lambda p: f"Q{(p.m - 1) // 3 + 1} {p.y} planning",
    lambda p: f"the invoice dated {p.m:02d}/{p.d:02d}/{p.y % 100:02d}",
    lambda p: f"Did Anna mention the trip {p.n} days ago?",
    lambda p: f"remind me what happened {EN_DAYS[p.wd]} {EN_MONTHS[p.m - 1]} {p.d}",
    lambda p: f"{p.y}",
    lambda p: f"budget for {p.y}",
    lambda p: f"the {p.d}{'st' if p.d % 10 == 1 and p.d != 11 else 'th'} of {EN_MONTHS[p.m - 1]}",
    lambda p: f"{EN_MONTHS[p.m - 1]} {p.d} {p.h12}:{p.mm:02d} am",
    lambda p: f"what was the weather like {p.d} days back",
    lambda p: f"Monday {p.iso}",
    lambda p: f"yesterday's notes and {p.iso}",
    lambda p: f"around {p.h12} o'clock yesterday",
    lambda p: f"{EN_MON[p.m - 1].lower()} {p.y}",
]

RU = [
    lambda p: f"{p.d} {RU_GEN[p.m - 1]}",
    lambda p: f"{p.d} {RU_GEN[p.m - 1]} {p.y}",
    lambda p: f"встреча {p.d} {RU_GEN[p.m - 1]} {p.y} года",
    lambda p: f"что было {p.d} {RU_GEN[p.m - 1]}",
    lambda p: f"Что я делал {p.d} {RU_GEN[p.m - 1]}?",
    lambda p: f"{RU_NOM[p.m - 1]} {p.yy}",
    lambda p: f"{RU_NOM[p.m - 1]} {p.yy} года",
    lambda p: f"заметки за {RU_NOM[p.m - 1]}",
    lambda p: f"{p.d:02d}.{p.m:02d}.{p.y}",
    lambda p: f"{p.d}.{p.m}.{p.y}",
    lambda p: f"{p.d:02d}.{p.m:02d}",
    lambda p: f"{p.d}/{p.m}/{p.y}",
    lambda p: f"{p.d12}/{p.d}/{p.y}",
    lambda p: p.iso,
    lambda p: f"что случилось {p.iso}",
    lambda p: f"напомни, о чём мы говорили {p.d:02d}.{p.m:02d}.{p.y}",
    lambda p: f"{p.n} {_ru_plural(p.n, 'день', 'дня', 'дней')} назад",
    lambda p: f"{p.n} {_ru_plural(p.n, 'неделю', 'недели', 'недель')} назад",
    lambda p: f"{p.n} {_ru_plural(p.n, 'месяц', 'месяца', 'месяцев')} назад",
    lambda p: f"{p.n} {_ru_plural(p.n, 'час', 'часа', 'часов')} назад",
    lambda p: f"{p.n % 5 + 1} {_ru_plural(p.n % 5 + 1, 'год', 'года', 'лет')} назад",
    lambda p: f"что было {p.n} {_ru_plural(p.n, 'день', 'дня', 'дней')} назад",
    lambda p: f"{RU_NUM[p.num]} {_ru_plural([1, 2, 3, 4, 5, 10, 20][p.num], 'день', 'дня', 'дней')} назад",
    lambda p: f"{RU_NUM[p.num]} {_ru_plural([1, 2, 3, 4, 5, 10, 20][p.num], 'неделю', 'недели', 'недель')} назад",
    lambda p: f"в {p.h}:{p.mm:02d}",
    lambda p: f"в {p.h} {_ru_plural(p.h, 'час', 'часа', 'часов')}",
    lambda p: f"сегодня в {p.h}:{p.mm:02d}",
    lambda p: f"завтра в {p.h}:{p.mm:02d}",
    lambda p: f"вчера в {p.h}:{p.mm:02d}",
    lambda p: f"звонок в {p.h:02d}:{p.mm:02d}",
    lambda p: f"в {RU_DAYS_ACC[p.wd]}",
    lambda p: f"в прошлую {RU_DAYS_ACC[p.wd]}" if p.wd in (2, 4, 5) else f"в прошлый {RU_DAYS_ACC[p.wd]}",
    lambda p: f"в следующий {RU_DAYS_ACC[p.wd]}" if p.wd not in (2, 4, 5, 6) else f"в следующую {RU_DAYS_ACC[p.wd]}",
    lambda p: f"что я делал в {RU_DAYS_ACC[p.wd]}",
    lambda p: f"через {p.n} {_ru_plural(p.n, 'день', 'дня', 'дней')}",
    lambda p: f"в {p.yy} году",
    lambda p: f"за {p.yy} год",
    lambda p: f"что произошло в {p.yy}",
    lambda p: "на прошлой неделе",
    lambda p: "в прошлом месяце",
    lambda p: "пару дней назад",
    lambda p: "вчера",
    lambda p: "позавчера",
    lambda p: f"с {p.d} по {p.d2} {RU_GEN[p.m2 - 1]}",
    lambda p: f"с {p.iso} по {p.iso2}",
    lambda p: f"запись к врачу {p.d} {RU_GEN[p.m - 1]} в {p.h}:{p.mm:02d}",
    lambda p: f"отпуск {p.d}–{p.d2} {RU_GEN[p.m2 - 1]}",
    lambda p: f"День рождения Маши {p.d} {RU_GEN[p.m - 1]}",
    lambda p: f"{p.d}-го {RU_GEN[p.m - 1]}",
    lambda p: f"счёт от {p.d:02d}.{p.m:02d}.{p.y % 100:02d}",
    lambda p: f"{p.y}",
    lambda p: f"бюджет на {p.y}",
    lambda p: f"Сколько мы потратили {p.d} {RU_GEN[p.m - 1]} {p.y} г.?",
    lambda p: f"в {p.h12} утра",
    lambda p: f"в {p.h12} вечера вчера",
    lambda p: f"Когда Петя уехал {p.n} {_ru_plural(p.n, 'день', 'дня', 'дней')} назад?",
    lambda p: f"{RU_NOM[p.m - 1].capitalize()} {p.d}",
    lambda p: f"{p.d} {RU_GEN[p.m - 1].upper()}",
    lambda p: f"в начале {RU_GEN[p.m - 1]} {p.y}",
    lambda p: f"меньше {p.n} минут назад",
]

DE = [
    lambda p: f"{p.d}. {DE_MONTHS[p.m - 1]} {p.y}",
    lambda p: f"am {p.d}. {DE_MONTHS[p.m - 1]}",
    lambda p: f"{p.d}. {DE_MONTHS[p.m - 1]}",
    lambda p: f"Besprechung am {p.d}. {DE_MONTHS[p.m - 1]} {p.y}",
    lambda p: f"Was habe ich am {p.d}. {DE_MONTHS[p.m - 1]} gemacht?",
    lambda p: f"{DE_MONTHS[p.m - 1]} {p.yy}",
    lambda p: f"im {DE_MONTHS[p.m - 1]} {p.yy}",
    lambda p: f"Notizen aus dem {DE_MONTHS[p.m - 1]}",
    lambda p: f"{p.d:02d}.{p.m:02d}.{p.y}",
    lambda p: f"{p.d}.{p.m}.{p.y}",
    lambda p: f"{p.d}.{p.m}.",
    lambda p: f"{p.d}/{p.m}/{p.y}",
    lambda p: f"{p.d12}/{p.d}/{p.y}",
    lambda p: p.iso,
    lambda p: f"was war am {p.iso}",
    lambda p: f"Termin beim Zahnarzt am {p.d:02d}.{p.m:02d}.{p.y} um {p.h}:{p.mm:02d}",
    lambda p: f"vor {p.n} {_de_plural(p.n, 'Tag', 'Tagen')}",
    lambda p: f"vor {p.n} {_de_plural(p.n, 'Woche', 'Wochen')}",
    lambda p: f"vor {p.n} {_de_plural(p.n, 'Monat', 'Monaten')}",
    lambda p: f"vor {p.n} {_de_plural(p.n, 'Stunde', 'Stunden')}",
    lambda p: f"vor {p.n % 5 + 1} {_de_plural(p.n % 5 + 1, 'Jahr', 'Jahren')}",
    lambda p: f"was ist vor {p.n} {_de_plural(p.n, 'Tag', 'Tagen')} passiert",
    lambda p: f"vor {DE_NUM[p.num]} {'Tag' if p.num == 0 else 'Tagen'}",
    lambda p: f"vor {DE_NUM[p.num]} {'Woche' if p.num == 0 else 'Wochen'}",
    lambda p: f"um {p.h}:{p.mm:02d} Uhr",
    lambda p: f"um {p.h} Uhr",
    lambda p: f"heute um {p.h} Uhr",
    lambda p: f"morgen um {p.h}:{p.mm:02d}",
    lambda p: f"gestern um {p.h}:{p.mm:02d} Uhr",
    lambda p: f"Anruf um {p.h:02d}:{p.mm:02d}",
    lambda p: f"am {DE_DAYS[p.wd]}",
    lambda p: f"letzten {DE_DAYS[p.wd]}",
    lambda p: f"nächsten {DE_DAYS[p.wd]}",
    lambda p: f"diesen {DE_DAYS[p.wd]}",
    lambda p: f"was habe ich am {DE_DAYS[p.wd]} gemacht",
    lambda p: f"in {p.n} {_de_plural(p.n, 'Tag', 'Tagen')}",
    lambda p: f"im Jahr {p.yy}",
    lambda p: f"während {p.yy}",
    lambda p: f"im {p.yy}",
    lambda p: "letzte woche",
    lambda p: "letzten monat",
    lambda p: "gestern",
    lambda p: "heute",
    lambda p: f"vom {p.d}. bis {p.d2}. {DE_MONTHS[p.m2 - 1]}",
    lambda p: f"vom {p.iso} bis {p.iso2}",
    lambda p: f"Urlaub {p.d}.–{p.d2}.{p.m2}.",
    lambda p: f"Geburtstag von Lena am {p.d}. {DE_MONTHS[p.m - 1]}",
    lambda p: f"Rechnung vom {p.d:02d}.{p.m:02d}.{p.y % 100:02d}",
    lambda p: f"{p.y}",
    lambda p: f"Budget für {p.y}",
    lambda p: f"Wie viel haben wir am {p.d}. {DE_MONTHS[p.m - 1]} {p.y} ausgegeben?",
    lambda p: f"um {p.h12} Uhr morgens",
    lambda p: f"Wann ist Paul vor {p.n} {_de_plural(p.n, 'Tag', 'Tagen')} abgereist?",
    lambda p: f"{DE_MONTHS[p.m - 1]} {p.d}",
    lambda p: f"{p.d}. {DE_MONTHS[p.m - 1].upper()} {p.y}",
    lambda p: f"Anfang {DE_MONTHS[p.m - 1]} {p.y}",
    lambda p: f"übermorgen um {p.h} Uhr",
    lambda p: f"vorgestern",
    lambda p: f"{DE_DAYS[p.wd]}, {p.d}. {DE_MONTHS[p.m - 1]}",
    lambda p: f"Treffen {DE_DAYS[p.wd]} {p.d:02d}.{p.m:02d}.",
]

NONTEMPORAL = [
    ("en", "what is my favourite coffee shop"),
    ("en", "who is Anna's dentist"),
    ("en", "summarize everything you know about the garden project"),
    ("en", "which libraries does the hindsight api use"),
    ("en", "Version 1.3.0 of the API listens on port 8888"),
    ("en", "the flat costs 1450 EUR per month plus 230 utilities"),
    ("en", "call +49 30 1234567 for the plumber"),
    ("en", "PR #3217 fixed the unrepresentable year crash"),
    ("en", "set HINDSIGHT_API_RECALL_MAX_CONCURRENT=32 and restart"),
    ("en", "0 9 * * 1-5 run the weekly report"),
    ("en", "*/15 * * * * check the backup status"),
    ("en", "Every Monday at 9:00 send me the weekly summary of my budget"),
    ("en", "cron: 30 7 * * * python3 morning.py --brief"),
    ("en", "You are a helpful family assistant. Recall the user's preferences about food, travel and school pickups, "
           "then answer briefly. Never invent appointments; if a time is missing ask for it. Keep answers under 120 words."),
    ("en", "Scheduled task (cron 0 20 * * 0): compile the list of open tasks, group them by person, and post the summary "
           "to the family chat. Include only tasks created in the current week and skip anything already done."),
    ("en", "The user configured the retain pipeline with chunk size 2000 and 3 retries; the reranker runs on 4 threads."),
    ("en", "temperature 0.7 top_p 0.95 max_tokens 4096"),
    ("en", "room 101, building 7, floor 3"),
    ("en", "may I ask what you think about this"),
    ("en", "we did it, march on"),
    ("ru", "какой у меня любимый ресторан"),
    ("ru", "кто лечит зубы у Маши"),
    ("ru", "расскажи всё, что знаешь про ремонт на даче"),
    ("ru", "квартира стоит 1450 евро в месяц плюс 230 за коммуналку"),
    ("ru", "позвони по номеру +7 916 123-45-67"),
    ("ru", "версия 2.4.1 вышла с исправлением ошибки 503"),
    ("ru", "Каждый понедельник в 9:00 присылай мне сводку по бюджету"),
    ("ru", "Ты — помощник семьи. Вспомни предпочтения пользователя по еде, поездкам и школе, затем ответь кратко. "
           "Не выдумывай встречи; если время не указано, уточни. Ответ не длиннее 120 слов."),
    ("ru", "Задача по расписанию (cron 0 20 * * 0): собери список открытых задач, сгруппируй по людям и отправь в чат."),
    ("ru", "комната 101, корпус 7, этаж 3"),
    ("ru", "у нас 3 кошки и 2 собаки"),
    ("ru", "рецепт борща на 6 порций"),
    ("de", "was ist mein Lieblingscafé"),
    ("de", "wer ist der Zahnarzt von Lena"),
    ("de", "fasse alles über das Gartenprojekt zusammen"),
    ("de", "die Wohnung kostet 1450 EUR im Monat plus 230 Nebenkosten"),
    ("de", "ruf +49 30 1234567 für den Klempner an"),
    ("de", "Version 1.3.0 der API hört auf Port 8888"),
    ("de", "Jeden Montag um 9:00 schick mir die Wochenübersicht über das Budget"),
    ("de", "Du bist ein hilfreicher Familienassistent. Erinnere dich an die Vorlieben des Nutzers zu Essen, Reisen und "
           "Schulabholungen und antworte kurz. Erfinde keine Termine; fehlt die Uhrzeit, frag nach."),
    ("de", "Geplante Aufgabe (cron 0 20 * * 0): Liste der offenen Aufgaben sammeln, nach Person gruppieren und posten."),
    ("de", "Zimmer 101, Gebäude 7, Etage 3"),
    ("de", "wir haben 3 Katzen und 2 Hunde"),
    ("de", "Rezept für Kartoffelsalat für 6 Personen"),
]


def _ref(s):
    return dt.datetime.fromisoformat(s)


def build():
    rows = []
    seen = set()

    def add(query, ref, lang, source, category):
        if (query, ref) in seen:
            return
        seen.add((query, ref))
        rows.append({"query": query, "ref": ref, "lang": lang, "source": source, "category": category})

    with open(GOLDEN, encoding="utf-8") as f:
        golden = json.load(f)
    qa = _load_qa_corpus()
    category = dict(qa)
    zh = []
    for key in golden:
        ref, query = key.split("\x1f", 1)
        cat = category.get(query, "unknown")
        lang = lang_of(query, cat)
        if lang == "zh":
            zh.append((query, ref, cat))
            continue
        add(query, ref, lang, "golden", cat)
    for query, cat in qa:
        lang = lang_of(query, cat)
        if lang == "zh":
            continue
        for ref in QA_REFS:
            add(query, ref, lang, "qa_corpus", cat)
    for lang, templates in (("en", EN), ("ru", RU), ("de", DE)):
        for ti, t in enumerate(templates):
            for ri, ref in enumerate(REFS):
                p = P(random.Random(f"{lang}|{ti}|{ri}"), _ref(ref))
                add(t(p), ref, lang, "template", f"{lang}_{ti:02d}")
    for i, (lang, text) in enumerate(NONTEMPORAL):
        for ref in NONTEMPORAL_REFS:
            add(text, ref, lang, "nontemporal", f"nontemporal_{lang}")
    for query, ref, cat in zh:
        add(query, ref, "zh", "zh", cat)
    for i, r in enumerate(rows):
        r["id"] = f"t{i:05d}"
    return [{k: r[k] for k in ("id", "query", "ref", "lang", "source", "category")} for r in rows]


def render(rows):
    return "".join(json.dumps(r, ensure_ascii=False, separators=(",", ":")) + "\n" for r in rows)


def counts(rows):
    by_lang = {}
    for r in rows:
        by_lang[r["lang"]] = by_lang.get(r["lang"], 0) + 1
    return by_lang


def check(rows, text):
    bad = []
    try:
        with open(OUT, encoding="utf-8") as f:
            if f.read() != text:
                bad.append("corpus.jsonl is stale: rerun gen.py")
    except FileNotFoundError:
        bad.append("corpus.jsonl missing")
    by_lang = counts(rows)
    if len(rows) < 5000:
        bad.append(f"{len(rows)} rows < 5000")
    for lang in ("en", "ru", "de"):
        if by_lang.get(lang, 0) < 1000:
            bad.append(f"{lang}: {by_lang.get(lang, 0)} rows < 1000")
    ids = {r["id"] for r in rows}
    dp = 0
    try:
        with open(EXPECTED, encoding="utf-8") as f:
            exp = [json.loads(line) for line in f]
        if {e["id"] for e in exp} != ids:
            bad.append("expected.en-ru-de.jsonl ids differ from the corpus: rerun expect.py")
        dp = sum(1 for e in exp if e["path"] == "dateparser")
    except FileNotFoundError:
        bad.append("expected.en-ru-de.jsonl missing")
    if dp < 1500:
        bad.append(f"dateparser path: {dp} rows < 1500")
    print(f"rows {len(rows)}; by lang {dict(sorted(by_lang.items()))}; dateparser path {dp}")
    for b in bad:
        print("FAIL " + b, file=sys.stderr)
    return not bad


def main():
    rows = build()
    text = render(rows)
    if "--check" in sys.argv[1:]:
        sys.exit(0 if check(rows, text) else 1)
    os.makedirs(os.path.dirname(OUT), exist_ok=True)
    with open(OUT, "w", encoding="utf-8", newline="\n") as f:
        f.write(text)
    print(f"wrote {len(rows)} rows to {os.path.relpath(OUT, ROOT)}; by lang {dict(sorted(counts(rows).items()))}")


if __name__ == "__main__":
    main()
