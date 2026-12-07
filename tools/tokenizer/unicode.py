"""Unicode class table of internal/tokenizer (plan P1.9).

Run: .venv-ref/bin/python -I tools/tokenizer/unicode.py [--check]
Writes internal/tokenizer/unicode_gen.go: the code points whose membership in the classes of the
pre-tokenizer patterns (L, Lu, Ll, Lt, Lm, Lo, M, N) differs between Unicode 15.0 (Go's unicode
tables, = this Python's unicodedata) and the reference tokenizer (toktok 0.5.0). Each maps to a
stand-in code point whose Unicode 15.0 membership is the reference's.

Candidates are the code points whose class differs between Unicode 15.0 and the newer tables of
the `regex` module. toktok's tables are older than regex's, so each candidate is kept only if
toktok encodes probe texts as with its new class and not as with its old one: the probe is split
here with the pattern (the candidate replaced by a stand-in of the hypothesised class), the pieces
are byte-pair encoded here with toktok's ranks, and the ids must equal toktok's ids of the probe. A candidate
the probes cannot decide (its bytes never merge with a neighbour) keeps its Unicode 15.0 class.
TestOracleCodePoints then checks every code point against the reference.
"""

import os
import sys
import unicodedata

import regex

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
OUT = os.path.join(ROOT, "internal", "tokenizer", "unicode_gen.go")

CATEGORIES = ("Lu", "Ll", "Lt", "Lm", "Lo", "Mn", "Mc", "Me", "Nd", "Nl", "No")
STAND_IN = {"Lu": 0x0181, "Ll": 0x0250, "Lt": 0x01C5, "Lm": 0x02B0, "Lo": 0x05D0, "M": 0x0300, "N": 0x0660, None: 0x0021}
PATTERNS = {
    "o200k_base": "|".join([
        r"[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]*[\p{Ll}\p{Lm}\p{Lo}\p{M}]+(?i:'s|'t|'re|'ve|'m|'ll|'d)?",
        r"[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]+[\p{Ll}\p{Lm}\p{Lo}\p{M}]*(?i:'s|'t|'re|'ve|'m|'ll|'d)?",
        r"\p{N}{1,3}",
        r" ?[^\s\p{L}\p{N}]+[\r\n/]*",
        r"\s*[\r\n]+",
        r"\s+(?!\S)",
        r"\s+",
    ]),
    "cl100k_base": r"(?i:'s|'t|'re|'ve|'m|'ll|'d)|[^\r\n\p{L}\p{N}]?\p{L}+|\p{N}{1,3}| ?[^\s\p{L}\p{N}]+[\r\n]*|\s*[\r\n]+|\s+(?!\S)|\s+",
}
PROBES = (
    "a{x}a 1{x}1 A{x}'s {x}\n{x}{x}b",
    "{x}a{x}A{x} {x}{x}{x}'S x{x}",
    "Ab{x}cD 12{x}3 !{x}? {x}1",
    "{x}Ab {x}Bc {x}1",
)


UNDECIDED = object()


def group(cat):
    if cat is None:
        return None
    return cat if cat[0] == "L" else cat[0]


def bpe(ranks, piece):
    if piece in ranks:
        return [ranks[piece]]
    parts = [piece[i:i + 1] for i in range(len(piece))]
    while len(parts) > 1:
        best = min(range(len(parts) - 1), key=lambda i: ranks.get(parts[i] + parts[i + 1], 1 << 62))
        if parts[best] + parts[best + 1] not in ranks:
            break
        parts[best:best + 2] = [parts[best] + parts[best + 1]]
    return [ranks[p] for p in parts]


def splits_as(tok, rx, probe, ch, rep):
    tok_ranks, tok_enc = tok
    shadow = probe.replace(ch, chr(rep))
    ids = [i for m in rx.finditer(shadow) for i in bpe(tok_ranks, probe[m.start():m.end()].encode("utf-8"))]
    return ids == tok_enc.encode_ordinary(probe)


def load(enc):
    import toktok

    t = toktok._encoding(enc)
    ranks = {b: i for i, b in enumerate(t.token_byte_values())}
    for i in (0, 255, 4292, len(ranks) - 1):
        if t.decode_single_token_bytes(i) not in ranks or ranks[t.decode_single_token_bytes(i)] != i:
            raise SystemExit(f"token_byte_values of {enc} is not in id order")
    return ranks, t


def toktok_class(toks, rxs, ch, old, new):
    """The class toktok's split agrees with, new or old; UNDECIDED if the probes cannot tell."""
    agree = {old: True, new: True}
    for enc, rx in rxs.items():
        for p in PROBES:
            probe = p.format(x=ch)
            for g in (old, new):
                agree[g] = agree[g] and splits_as(toks[enc], rx, probe, ch, STAND_IN[g])
    if agree[new] and agree[old]:
        return UNDECIDED
    if agree[new] == agree[old]:
        raise SystemExit(f"neither class splits U+{ord(ch):04X} like toktok ({old}, {new})")
    return new if agree[new] else old


def render():
    import toktok

    if unicodedata.unidata_version != "15.0.0":
        raise SystemExit(f"needs unicodedata 15.0.0 (Go's tables), got {unicodedata.unidata_version}")
    for g, cp in STAND_IN.items():
        if group(old_category(chr(cp))) != g:
            raise SystemExit(f"stand-in U+{cp:04X} is not {g}")
    rx = {c: regex.compile(r"\p{%s}" % c) for c in CATEGORIES}
    rxs = {enc: regex.compile(p) for enc, p in PATTERNS.items()}
    toks = {enc: load(enc) for enc in PATTERNS}
    rows, kept, dropped, undecided = [], 0, 0, 0
    for cp in range(0x110000):
        if 0xD800 <= cp <= 0xDFFF:
            continue
        ch = chr(cp)
        new = group(next((c for c in CATEGORIES if rx[c].match(ch)), None))
        old = group(old_category(ch))
        if new == old:
            continue
        got = toktok_class(toks, rxs, ch, old, new)
        if got is UNDECIDED:
            undecided += 1
            continue
        if got == old:
            dropped += 1
            continue
        kept += 1
        rep = STAND_IN[new]
        if rows and rows[-1][1] == cp - 1 and rows[-1][2] == rep:
            rows[-1][1] = cp
        else:
            rows.append([cp, cp, rep])
    body = "".join(f"\t{{0x{lo:05X}, 0x{hi:05X}, 0x{rep:04X}}},\n" for lo, hi, rep in rows)
    text = (
        "// Code generated by tools/tokenizer/unicode.py; DO NOT EDIT.\n\n"
        "package tokenizer\n\n"
        f"// Unicode {unicodedata.unidata_version} -> toktok {toktok.__version__}: {kept} code points; "
        f"{dropped} newer in regex {regex.__version__} only, {undecided} undecided.\n"
        "var standIns = []standIn{\n" + body + "}\n"
    )
    return text, len(rows)


def old_category(ch):
    c = unicodedata.category(ch)
    return c if c in CATEGORIES else None


def main():
    text, n = render()
    if "--check" in sys.argv[1:]:
        with open(OUT, encoding="utf-8") as f:
            if f.read() != text:
                print("internal/tokenizer/unicode_gen.go is stale", file=sys.stderr)
                sys.exit(1)
        return
    with open(OUT, "w", encoding="utf-8") as f:
        f.write(text)
    print(f"unicode_gen.go: {n} ranges")


if __name__ == "__main__":
    main()
