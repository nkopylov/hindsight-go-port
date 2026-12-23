"""Records what the reference's text functions make of random texts.

    <reference>/.venv/bin/python tools/knowledgemedia/texts.py COUNT SEED OUT.jsonl.gz

with the reference's hindsight-api-slim on PYTHONPATH. internal/knowledge/media/testdata/texts.jsonl.gz is COUNT 60, SEED 1.
"""

import gzip
import json
import random
import sys

from hindsight_api.knowledge import media
from hindsight_api.knowledge.text_passages import split_into_passages

WORDS = (
    "the lease tenant pays rent monthly interest accrues late payment of and to in for on or a an by with & No. Sec. "
    "Inc. e.g. i.e. U.S. v. vs. St. Jr. Mr. Dr. etc. 1. (a) (iv). 2.1. 12.6% ARTICLE IV Section SECTION § PART Exhibit "
    "TERMINATION COVENANTS Term Agreement naïve café Größe STRASSE ÉCOLE Москва ДОГОВОР договор 東京 都 合同 مرحبا "
    "שלום ελληνικά ΑΘΗΝΑ 🧠 👩‍👩‍👧 ǅ Ⅷ ⓐ ª ʰ ٣ ५ ﬁ İstanbul ſ K Å a_b x=1 https://example.com/a?b=c tempo- "
    "“Quoted” \"so\" 'it' [ref] (see) well; however: no! yes? <|endoftext|>"
).split(" ")
SPACES = [" "] * 40 + ["  ", "\t", "\u00a0", "\u2003", "\u3000", "\x1c", "\x85", "\u2028", "\x0b", "\x0c", "\u200b", "\r"]
ENDS = [".", ".", ".", "?", "!", ";", ":", '."', ".)", ".')", "", ",", "..."]


def words(r, n):
    return "".join(r.choice(WORDS) + r.choice(SPACES) for _ in range(n))


def sentence(r):
    s = words(r, r.randint(1, r.choice([4, 12, 40]))).rstrip(" ")
    return (s[:1].upper() + s[1:] if r.random() < 0.6 else s) + r.choice(ENDS)


def heading(r):
    kind = r.randrange(8)
    title = words(r, r.randint(1, 9)).strip()
    if kind == 0:
        return "#" * r.randint(1, 7) + r.choice([" ", "\t", "", "  "]) + title + r.choice(["", " ##", "#"])
    if kind == 1:
        return r.choice(["ARTICLE", "Article", "PART", "Schedule", "EXHIBIT", "article"]) + " " + r.choice(["IV", "2", "B", "XII"])
    if kind == 2:
        return r.choice(["Section ", "SECTION", "§ ", "§", "Section\u00a0"]) + r.choice(["5.02", "3", "1.2.3."]) + " " + title
    if kind == 3:
        return r.choice(["5.", "6.2", "(3)", "12.", "٣."]) + " " + title.title() + r.choice([".", ":", "", " The rest of it."])
    if kind == 4:
        return title.upper()
    if kind == 5:
        return "| " + title.upper() + " | GA |"
    if kind == 6:
        return "**" + title + "**"
    return title


def block(r):
    kind = r.randrange(10)
    if kind < 3:
        return heading(r)
    if kind < 6:
        return r.choice([" ", " ", "\n", "  "]).join(sentence(r) for _ in range(r.randint(1, r.choice([3, 10, 30]))))
    if kind == 6:
        return "\n".join("| " + " | ".join(words(r, 2).strip() for _ in range(3)) + " |" for _ in range(r.randint(1, 30)))
    if kind == 7:
        return "\n".join(r.choice(["- ", "* ", "1. ", "(a) ", "  - "]) + sentence(r) for _ in range(r.randint(1, 20)))
    if kind == 8:
        return "".join(chr(r.choice([r.randint(0, 0x7F), r.randint(0x80, 0x24FF), r.randint(0x3040, 0x9FFF), r.randint(0x1F300, 0x1FAFF)]))
                       for _ in range(r.randint(1, 400)))
    return r.choice(["x", "ab", "=", "é", "漢", "1.", "a "]) * r.randint(1, 600)


def text(r):
    if r.random() < 0.08:
        return "".join(r.choice(".\n\t !?;:\"')]#-_|Aa1é\r\x00\u00a0(") for _ in range(r.randint(0, 120)))
    gaps = r.choice([["\n\n"], ["\n"], ["\n\n", "\n"], ["\r\n"], ["\r\n\r\n"], ["\n \t\n", "\n\n\n", "\n"], [" "]])
    s = "".join(block(r) + r.choice(gaps) for _ in range(r.randint(1, r.choice([4, 15, 40]))))
    if r.random() < 0.1:
        s = s.replace("e", "\x00")
    return s


def main():
    count, seed, out = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]
    r = random.Random(seed)
    with gzip.GzipFile(out, "wb", mtime=0) as f:
        for _ in range(count):
            t = text(r)
            size = r.choice([1, 8, 16, 40, 64, 128, 128, 256, 512])
            pages = [r.choice([None, "", *(p for p in t.split("\n\n")[:12])]) for _ in range(r.randint(1, 12))]
            if len(pages) > 3:
                pages = [p and f"Header {n}\n{p}\n{n} / {len(pages)}" for n, p in enumerate(pages)]
            raw = bytes(r.choice(t.encode() or b"x") if r.random() < 0.9 else r.randrange(256) for _ in range(40))
            row = {
                "text": t,
                "size": size,
                "passages": split_into_passages(t, passage_size=size),
                "drafts": [[d.text, d.window_text] for d in media.split_text(t, tokens=size)] if size >= 40 else None,
                "sentences": media.sentences(t),
                "lines": media.pack_lines(t, tokens=size),
                "pages": pages,
                "stripped": media.strip_repeated_lines(pages),
                "raw": raw.hex(),
                "decoded": raw.decode("utf-8", errors="replace"),
            }
            f.write(json.dumps(row, ensure_ascii=False).encode() + b"\n")


main()
