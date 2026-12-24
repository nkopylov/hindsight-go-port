"""Goldens of engine/retain/attachment_content.py: canonical text, errors, prompt parts and dry-run views.

    .venv-ref/bin/python -I tools/goldens/attachments.py [--check]
"""

import base64
import json
import random
import sys
from pathlib import Path

from hindsight_api.engine.retain import attachment_content as ac

OUT = Path(__file__).resolve().parents[2] / "testdata" / "attachments" / "content.json"
R = random.Random(14)
KNOWN = ac.compute_attachment_hash(b"known")[:12]


def data():
    good = base64.b64encode(R.randbytes(R.randint(0, 7))).decode()
    if R.random() < 0.55:
        return good
    chars = list(good)
    for _ in range(R.randint(1, 3)):
        chars.insert(R.randint(0, len(chars)), R.choice(["=", "=", "A", "z", " ", "\n", "-", "é", "/"]))
    return "".join(chars)


def block():
    kind = R.choice(["text", "text", "image", "file"])
    if kind == "text":
        return {"type": "text", "text": "".join(R.choices(
            ["Anna ", "\n", "\n\n", " ", "Вчера", f"⟦hs-att:{KNOWN}⟧", "⟦hs-att:zz⟧", "⟦hs-att:\n⟧", "⟦hs-att:", "⟧"], k=R.randint(0, 4)))}
    out = {"type": kind, "source": {"type": "base64", "media_type": R.choice(["image/png", "application/pdf", "text/plain"]), "data": data()}}
    if kind == "file" and R.random() < 0.6:
        out["filename"] = R.choice(["a.pdf", "", "é.txt"])
    return out


def case(blocks, count=3, size=1):
    models = [{"text": ac.TextContentBlock, "image": ac.ImageContentBlock, "file": ac.FileContentBlock}[b["type"]](**b) for b in blocks]
    allowed = [KNOWN] if R.random() < 0.5 else []
    out = {"blocks": blocks, "allowed": allowed, "count": count, "size_mb": size}
    try:
        c = ac.validate_and_canonicalize_content(models, count, size * 1024 * 1024, size, allowed, "items[2].content", "items[2]")
    except ac.ContentValidationError as e:
        return {**out, "error": str(e)}
    loaded = {ac.short_attachment_id(a.attachment_hash): ac.LoadedAttachment(a.media_type, a.data, a.kind, a.filename) for a in c.attachments}
    cut = R.randint(0, len(c.text))
    chunks = [c.text[:cut], c.text[cut:]]
    own = ac.occurrences_by_chunk(chunks, c.occurrences)
    numbers = [R.randint(-1, 4) for _ in range(3)]
    return {
        **out,
        "text": c.text,
        "attachments": [[a.attachment_hash, a.media_type, a.kind, a.filename] for a in c.attachments],
        "parts": ac.build_prompt_parts(c.text, loaded),
        "cut": cut,
        "chunks": [ac.render_chunk_placeholders(t, o) for t, o in zip(chunks, own)],
        "numbers": numbers,
        "selected": [[o.block_index, o.kind, o.media_type] for o in ac.select_occurrences(numbers, own[1])],
    }


def main():
    cases = [case([block() for _ in range(R.randint(1, 6))]) for _ in range(600)]
    text = "\n".join(["[", ",\n".join(json.dumps(c, ensure_ascii=False) for c in cases), "]", ""])
    if sys.argv[1:] == ["--check"]:
        return 0 if OUT.read_text(encoding="utf-8") == text else 1
    OUT.parent.mkdir(parents=True, exist_ok=True)
    OUT.write_text(text, encoding="utf-8")
    print(f"{len(cases)} cases, {sum('error' in c for c in cases)} errors")
    return 0


if __name__ == "__main__":
    sys.exit(main())
