"""Records what the reference splits every file of a directory into.

    <reference>/.venv/bin/python tools/knowledgemedia/record.py FILES WANT [PIXELS] [bands]

with the reference's hindsight-api-slim on PYTHONPATH. WANT gets FILE.json and the pictures: FILE.N.png, FILE.N.bB.png.
"""

import json
import re
import sys
from pathlib import Path


from hindsight_api.knowledge import media


def split(path, pixels, bands):
    kind = media.classify(None, path.name)
    if kind == "pdf":
        return list(media.split_pdf(str(path), page_pixels=pixels, max_pages=1000, bands=bands))
    if kind == "image":
        return media.split_image(str(path))
    text = media.read_text(path.read_bytes(), path.name)
    return [media.PassageDraft(modality="text", text=text)]


def main():
    files, want = Path(sys.argv[1]), Path(sys.argv[2])
    pixels = int(sys.argv[3]) if len(sys.argv) > 3 else 1536
    bands = "bands" in sys.argv
    want.mkdir(parents=True, exist_ok=True)
    for path in sorted(files.iterdir()):
        row = {"pixels": pixels, "bands": bands, "drafts": []}
        try:
            drafts = split(path, pixels, bands)
        except Exception as e:
            row["error"] = re.sub(r" <_io.*?>| '/.*?'", "", f"{type(e).__name__}: {e}")
            drafts = []
        for n, d in enumerate(drafts):
            same = d.data is not None and d.data == path.read_bytes()
            row["drafts"].append({"text": d.text, "embed_text": d.embed_text, "mime": d.mime, "page": d.page, "same": same})
            if d.data is not None and not same:
                (want / f"{path.name}.{n}.png").write_bytes(d.data)
            for b, band in enumerate(d.bands):
                (want / f"{path.name}.{n}.b{b}.png").write_bytes(band)
            if same:
                row["judged"] = True
                (want / f"{path.name}.judge.jpg").write_bytes(media.judge_picture(d.data))
                query = media.query_picture(d.data, 400, 1500)
                row["query"] = query is not None
                if query is not None:
                    (want / f"{path.name}.query.jpg").write_bytes(query)
        (want / f"{path.name}.json").write_text(json.dumps(row, ensure_ascii=False, indent=1))


if __name__ == "__main__":
    main()
