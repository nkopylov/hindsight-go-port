"""dateparser data the Go language detector reads (plan phase 3 P3.13).

Run: .venv-ref/bin/python -I tools/temporalcorpus/locales.py [--check]
Writes internal/temporal/dateparser_data.json from the reference venv (dateparser 1.5.1, regex): for en, ru and
de the detection word characters, the normalized simplifications, the sentence splitter, the known words in
split order, the cleaned split dictionary and the weekday-modifier entries; the two timezone pattern families
of pop_tz_offset_from_string; and the code point classes of the regex module (\\w \\d \\s) and of str.isdigit.
--check regenerates into memory and fails if the file on disk differs.
"""

import argparse
import json
import os
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
OUT = os.path.join(ROOT, "internal", "temporal", "dateparser_data.json")
LOCALES = ("en", "ru", "de")


def _ranges(pred):
    out, start = [], None
    for cp in range(0x110000 + 1):
        ok = cp < 0x110000 and not 0xD800 <= cp <= 0xDFFF and pred(chr(cp))
        if ok and start is None:
            start = cp
        elif not ok and start is not None:
            out.append([start, cp - 1])
            start = None
    return out


def _locale(loc, settings):
    from dateparser.languages.locale import _WEEKDAY_MODIFIER_ENTRIES

    info = loc.info
    assert "no_word_spacing" not in info, loc.shortname
    assert loc._native is loc, loc.shortname
    detection = settings.replace(NORMALIZE=False)
    dictionary = loc._get_dictionary(settings)
    for rel in dictionary._relative_strings:
        assert "\\d" in rel and any(c.isalpha() for c in rel.replace("\\d", "")), rel
    split = loc.clean_dictionary(loc._get_split_dictionary(settings))
    simplifications = []
    for s in loc._generate_simplifications(normalize=True):
        ((pattern, repl),) = s.items()
        simplifications.append([pattern, repl])
    return {
        "name": info["name"],
        "wordchars": sorted(loc.get_wordchars_for_detection(settings=detection)),
        "simplifications": simplifications,
        "sentence_splitter": loc._get_sentence_splitter(settings).pattern,
        "sorted_words": list(dictionary._get_sorted_words_from_cache()),
        "split_dictionary": {k: bool(split[k]) for k in sorted(split)},
        "weekday_modifier_entries": sorted(
            k for k in dictionary if " " in k and k in dictionary and dictionary[k] in _WEEKDAY_MODIFIER_ENTRIES
        ),
    }


def _tz():
    from dateparser.timezone_parser import _build_tz_regexes
    from dateparser.timezones import timezone_info_list

    assert [t["regex_patterns"] for t in timezone_info_list] == [["(.)%s$"], [r"(\W|\d|_)%s($|\W|(?=\d))"]]
    assert "replace" not in timezone_info_list[1]
    (p1, zones1), (_, zones2) = _build_tz_regexes().families
    return {
        "reverse": {"pattern": p1.pattern, "zones": [[n, int(o.total_seconds())] for n, o in zones1]},
        "words": {"zones": [[n, int(o.total_seconds())] for n, o in zones2]},
    }


def build():
    import regex
    from dateparser.conf import settings
    from dateparser.search import _search_with_detection as search

    available = search.available_language_map
    w, d, s = regex.compile(r"\w"), regex.compile(r"\d"), regex.compile(r"\s")
    data = {
        "dateparser": __import__("importlib.metadata").metadata.version("dateparser"),
        "regex": regex.__version__,
        "locales": {code: _locale(available[code], settings) for code in LOCALES},
        "timezones": _tz(),
        "classes": {
            "rx_word": _ranges(lambda c: w.match(c) is not None),
            "rx_digit": _ranges(lambda c: d.match(c) is not None),
            "rx_space": _ranges(lambda c: s.match(c) is not None),
            "py_isdigit": _ranges(str.isdigit),
        },
    }
    return json.dumps(data, ensure_ascii=False, indent=1, sort_keys=True) + "\n"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--check", action="store_true")
    args = ap.parse_args()
    text = build()
    if args.check:
        with open(OUT, encoding="utf-8") as f:
            if f.read() != text:
                sys.exit(f"{os.path.relpath(OUT, ROOT)} is stale: run tools/temporalcorpus/locales.py")
        print("up to date")
        return
    with open(OUT, "w", encoding="utf-8", newline="\n") as f:
        f.write(text)
    print(f"wrote {os.path.relpath(OUT, ROOT)}")


if __name__ == "__main__":
    main()
