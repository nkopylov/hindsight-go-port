"""Regression corpus for internal/tokenizer (plan P1.9, 15 §1).

Run: .venv-ref/bin/python -I tools/tokenizer/golden.py [--check]
Writes testdata/tokenizer/corpus.jsonl: the 3,011 strings of the 15 §1 spike (seed 7) with the
reference answers of hindsight's token_encoding (toktok 0.5.0) for o200k_base and cl100k_base:
"count", and per budget in BUDGETS the truncation as [utf8 byte length of the kept prefix,
original_tokens]. --check exits 1 if the committed file differs.
"""

import json
import os
import random
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
OUT = os.path.join(ROOT, "testdata", "tokenizer", "corpus.jsonl")

ENCODINGS = ("o200k_base", "cl100k_base")
BUDGETS = (0, 1, 5, 64, 8192)


def corpus():
    rnd = random.Random(7)
    fixed = [
        "", "hello 🧠", "<|endoftext|> hi", "Привет, мир! Встреча 12 марта 2026 г.",
        "Größe: 3,5 m — naïve café 東京 مرحبا", "a  \n\n  b\t\tc   ", "👨‍👩‍👧‍👦 family", "x" * 5000,
        "1234567890123", "don't I'll we've", "é vs é",
    ]
    pools = ["abc XYZ ", "Привет мир ", "Größe ß ", "東京 ", "🧠👍🏽 ", "  \n\t", "0123456789", ".,!?;:'\"()-", "<|endoftext|>", "́"]
    out = fixed[:]
    for _ in range(3000):
        out.append("".join(rnd.choice(pools)[: rnd.randint(1, 12)] for _ in range(rnd.randint(1, 40))))
    return out


def render():
    from hindsight_api.engine import token_encoding as te

    lines = []
    for s in corpus():
        row = {"text": s, "count": {}, "truncate": {}}
        for enc in ENCODINGS:
            row["count"][enc] = te.count_tokens(s, enc)
            cuts = []
            for n in BUDGETS:
                r = te.truncate_to_tokens(s, n, enc)
                if not s.startswith(r.text):
                    raise SystemExit(f"truncation is not a prefix: {s!r} {n} {enc}")
                cuts.append([len(r.text.encode("utf-8")), r.original_tokens])
            row["truncate"][enc] = cuts
        lines.append(json.dumps(row, ensure_ascii=False) + "\n")
    return "".join(lines)


def main():
    text = render()
    if "--check" in sys.argv[1:]:
        with open(OUT, encoding="utf-8") as f:
            if f.read() != text:
                print("testdata/tokenizer/corpus.jsonl is stale", file=sys.stderr)
                sys.exit(1)
        return
    os.makedirs(os.path.dirname(OUT), exist_ok=True)
    with open(OUT, "w", encoding="utf-8") as f:
        f.write(text)
    print(f"corpus: {text.count(chr(10))} rows")


if __name__ == "__main__":
    main()
