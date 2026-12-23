"""Answers of the pure functions of hindsight_api/knowledge/service.py, for internal/knowledge/service.

Run: python -I tools/goldens/knowledge_service.py            # write testdata/knowledge/service.json
     python -I tools/goldens/knowledge_service.py --check    # regenerate, compare byte for byte
"""

import argparse
import asyncio
import io
import json
import os
import pathlib
import random
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
OUT = ROOT / "testdata" / "knowledge" / "service.json"

for key in list(os.environ):
    if key.startswith("HINDSIGHT_"):
        del os.environ[key]
os.environ["HINDSIGHT_API_KB_EMBED_EXCLUDE_TAGS"] = "(?i)user:.*|secret"

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    raise

import logging  # noqa: E402

logging.disable(logging.CRITICAL)

from PIL import Image  # noqa: E402
from hindsight_api.knowledge import service as ks  # noqa: E402
from hindsight_api.knowledge.bank_config import KnowledgeBankSettings  # noqa: E402
from hindsight_api.knowledge.store import KnowledgeDocument, KnowledgePassage, SearchHit  # noqa: E402

WORDS = "alpha beta gamma contract clause the of recipient shall return über 数据 information, days. 42".split()
FILENAMES = [
    None, "", "d1.md", "report.pdf", "d1.pdf", "footstep_gravel_03.wav", "IMG_4821.JPG", "1007129816.jpg",
    "0002c6eafa15bb.png", "face0001.png", "deadbeefcafe.bin", "Q3 report (final).docx", "über-uns__team.md",
    "6f1c2a34-1111-2222-3333-444455556666.pdf", "6f1c2a34-1111-2222-3333-444455556666_notes.pdf", ".hidden", "a.b.c",
    "dir/sub/Annual-Report.pdf", "name.", "scan_003.pdf", "日本語の資料.pdf", "ab.txt", "video7020 birds.mp4", "x²y³zz.txt",
    "-- lead_ing --.txt", "a\u0130bc.txt",
]


def doc(i, filename=None, media_type="text", tags=()):
    return KnowledgeDocument(
        document_id=i, filename=filename, content_type="", media_type=media_type, size_bytes=1, storage_key="k",
        content_hash="", status="ready", error=None, passage_count=1, tags=list(tags),
    )  # fmt: skip


def titles():
    return [{"id": "d1", "filename": f, "title": ks._title_hint(doc("d1", f))} for f in FILENAMES]


def orders(rng):
    out = []
    for _ in range(60):
        n = rng.randint(1, 14)
        head = list(range(n))
        documents = [f"d{rng.randint(0, rng.choice([1, 3, 20]))}" for _ in head]
        scores = {i: rng.choice([0.5, 0.25, rng.random()]) for i in head if rng.random() < 0.8}
        out.append(
            {
                "head": head, "scores": [[k, v] for k, v in scores.items()], "documents": documents,
                "order": ks.reranked_order(head, scores, documents),
            }
        )  # fmt: skip
    return out


def fits(rng):
    out = []
    for window in (-5, 0, 10, 50, 100, 1000):
        costs = [rng.randint(1, 40) for _ in range(rng.randint(1, 9))]
        out.append({"costs": costs, "window": window, "fitting": ks.fitting(costs, window)})
    return out


def text(rng, most):
    return " ".join(rng.choice(WORDS) for _ in range(rng.randint(1, most)))


def searches(rng):
    """Random banks and rankings through _judged_texts, _titled, fusion_document, _first_things and _within_budget."""
    service = ks.KnowledgeService.__new__(ks.KnowledgeService)
    out = []
    for _ in range(30):
        documents = {}
        for d in range(rng.randint(1, 4)):
            kind = rng.choice(["text", "text", "image", "video"])
            passages = []
            for i in range(rng.randint(1, 12)):
                body = text(rng, rng.choice([5, 60, 200])) if kind == "text" or rng.random() < 0.4 else None
                view = rng.choice([None, "", "a", "b"]) if kind != "text" else None
                passages.append(KnowledgePassage(index=i, modality=kind, text=body, view_of=view))
            documents[f"d{d}"] = (doc(f"d{d}", rng.choice(FILENAMES), kind), passages)
        ranked = [(d, p.index) for d, (_, ps) in documents.items() for p in ps]
        rng.shuffle(ranked)
        ranked = ranked[: rng.randint(1, 25)]
        missing = {(d, p.index) for d, (_, ps) in documents.items() for p in ps if rng.random() < 0.05} - set(ranked)
        nearby = {
            (d, p.index): p
            for d, (_, ps) in documents.items()
            for p in ps
            if p.modality == "text" and (d, p.index) not in missing
        }
        hits = [
            SearchHit(document=documents[d][0], passage=documents[d][1][i], score=1 / (n + 1))
            for n, (d, i) in enumerate(ranked)
        ]
        max_tokens = rng.choice([1, 100, 500, 1500, 4096])
        depth = rng.randint(1, 12)
        trace = ks.SearchTrace()
        rank = {id(h): n for n, h in enumerate(hits)}
        done = service._within_budget(hits, nearby, max_tokens, trace)
        judged = ks._judged_texts(hits, nearby)
        out.append(
            {
                "documents": [
                    {
                        "id": d, "filename": x.filename, "modality": ps[0].modality,
                        "passages": [{"text": p.text, "view_of": p.view_of, "missing": (d, p.index) in missing} for p in ps],
                    }
                    for d, (x, ps) in documents.items()
                ],
                "ranked": ranked, "max_tokens": max_tokens, "depth": depth,
                "judged": judged,
                "titled": [ks._titled(h, t) for h, t in zip(hits, judged)],
                "fusion": [ks.fusion_document(h) for h in hits],
                "things": ks._thing_count(hits),
                "first": [rank[id(h)] for h in ks._first_things(hits, depth)],
                "items": [[rank[id(i.hit)], i.context, i.context_first, i.context_last] for i in done.items],
                "used": done.tokens_used,
                "outcomes": [[h.outcome, h.merged_into and rank[id(h.merged_into)]] for h in trace.hits],
                "steps": [
                    [s.action, rank[id(s.hit)], s.first, s.last, s.tokens, s.total, s.into and rank[id(s.into)]]
                    for s in trace.budget_steps
                ],
            }
        )  # fmt: skip
    return out


def jpeg(side):
    out = io.BytesIO()
    Image.new("RGB", (side, side), (0, 0, 250)).save(out, format="JPEG")
    return out.getvalue()


PICTURES = {"big": jpeg(300), "small": jpeg(64)}


class Reranker:
    """Scores a document by the length of its text; keeps the request."""

    async def scores(self, query, documents):
        self.query, self.documents = query, documents
        return [(len(d if isinstance(d, str) else d["text"]) * 7919 % 101) / 101 for d in documents]


class Files:
    async def retrieve_many(self, keys):
        return {k: PICTURES[k] for k in keys}


class Memory:
    _file_storage = Files()


def shown(x):
    return {"text": x} if isinstance(x, str) else {"text": x.get("text", ""), "picture": True}


def reranks(rng):
    """_reranked over random rankings, with judge_picture and query_picture answering the picture itself."""
    ks.media.judge_picture = lambda data: data
    ks.media.query_picture = lambda data, low, high: data
    config = ks.get_config()
    real = {k: getattr(config, k) for k in ("kb_reranker_max_tokens", "kb_reranker_images", "kb_reranker_query_images")}
    service = ks.KnowledgeService.__new__(ks.KnowledgeService)
    service._engine = Memory()
    type(service).reranker = property(lambda self: self._judge)
    out = []
    for _ in range(120):
        settings = {
            "kb_reranker_max_tokens": rng.choice([700, 3000, 120_000]),
            "kb_reranker_images": rng.random() < 0.7,
            "kb_reranker_query_images": rng.random() < 0.7,
        }
        ks.get_config = lambda s=settings: Settings(config, s)
        service._judge = Reranker()
        documents = []
        for d in range(rng.randint(1, 6)):
            kind = rng.choice(["text", "image", "video", "audio"][: rng.randint(1, 4)])
            passages = []
            for i in range(rng.randint(1, 5)):
                body = text(rng, rng.choice([5, 20, 90])) if kind == "text" or rng.random() < 0.4 else None
                key = rng.choice(["big", "big", "small", None]) if kind == "image" else None
                passages.append(KnowledgePassage(index=i, modality=kind, text=body, media_key=key))
            documents.append((doc(f"d{d}", rng.choice(FILENAMES), kind), passages))
        hits = [SearchHit(document=x, passage=p, score=0.0) for x, ps in documents for p in ps]
        rng.shuffle(hits)
        nearby = {(x.document_id, p.index): p for x, ps in documents for p in ps if p.modality == "text"}
        request = ks.SearchRequest(
            query=rng.choice(["red key", "red key", "red key", " ", None]),
            query_image=rng.choice([None, PICTURES["big"], PICTURES["small"]]),
            query_video=rng.choice([None, None, b"v"]),
            filters=None,
            budget=rng.choice(["low", "mid"]),
        )
        got = asyncio.run(service._reranked(request, ks.StoreSearchResult(hits, nearby)))
        sent = hasattr(service._judge, "query")
        rank = {id(h): n for n, h in enumerate(hits)}
        out.append(
            {
                "max_tokens": settings["kb_reranker_max_tokens"], "images": settings["kb_reranker_images"],
                "query_images": settings["kb_reranker_query_images"], "query": request.query,
                "query_image": {None: None, PICTURES["big"]: "big", PICTURES["small"]: "small"}[request.query_image],
                "query_video": request.query_video is not None, "budget": request.budget,
                "hits": [
                    {
                        "document": h.document.document_id, "filename": h.document.filename, "index": h.passage.index,
                        "modality": h.passage.modality, "text": h.passage.text, "media_key": h.passage.media_key,
                    }
                    for h in hits
                ],
                "sent_query": shown(service._judge.query) if sent else None,
                "sent": [shown(d) for d in service._judge.documents] if sent else None,
                "order": None if got is None else [rank[id(h)] for h in got],
            }
        )  # fmt: skip
    ks.get_config = lambda: config
    assert all(getattr(config, k) == v for k, v in real.items())
    return out


class Settings:
    """The server's configuration with some settings replaced."""

    def __init__(self, config, replaced):
        self.__dict__.update(replaced)
        self._config = config

    def __getattr__(self, name):
        return getattr(self._config, name)


def plans():
    """_vectors_to_embed, with the text splitters of media replaced by plain ones."""
    ks.media.pack_lines = lambda text, tokens: text.split("\n")
    ks.media.sentences = lambda text: [s for s in text.split(".") if s]
    service = ks.KnowledgeService.__new__(ks.KnowledgeService)
    type(service).embedder = property(lambda self: self._embedder)
    out = []
    text_drafts = [{"modality": "text", "text": "t", "window_text": w} for w in (None, "", "the window")]
    page = {"modality": "image", "text": "shown", "data": b"p", "mime": "image/png", "page": 1, "bands": (b"a", b"b")}
    drafts = [
        *[("text", d) for d in text_drafts], ("document", page), ("document", {**page, "embed_text": "one. two\nthree."}),
        ("document", {**page, "text": None, "bands": ()}), ("image", {"modality": "image", "data": b"i", "mime": "image/webp"}),
        ("video", {"modality": "video", "data": b"v", "mime": "video/mp4", "start_ms": 0, "end_ms": 5}),
        ("document", {"modality": "text", "text": "a table", "page": 2}),
    ]  # fmt: skip
    for modalities in (["image", "text"], ["text"], ["image"]):
        service._embedder = type("E", (), {"modalities": set(modalities)})()
        for media_type, fields in drafts:
            for title, image_tokens in ((None, None), ("A title", 70)):
                draft = ks.media.PassageDraft(**fields)
                plan = service._vectors_to_embed(draft, doc("d", "f", media_type, ["x", "secret"]), title, image_tokens)
                out.append(
                    {
                        "modalities": modalities, "media_type": media_type, "title": title, "image_tokens": image_tokens,
                        "draft": {
                            k: v.decode() if isinstance(v, bytes) else [b.decode() for b in v] if k == "bands" else v
                            for k, v in fields.items()
                        },
                        "plan": [
                            [
                                e.role or "", e.n, e.input.modality, e.input.text, (e.input.data or b"").decode(),
                                e.input.mime or "", e.input.title, list(e.input.tags), e.input.image_tokens,
                            ]
                            for e in plan
                        ],
                    }
                )  # fmt: skip
    return out


class Embedder:
    provider, model, dimension = "stub", "m-1", 8


def hashes():
    service = ks.KnowledgeService.__new__(ks.KnowledgeService)
    service._embedder = Embedder()
    type(service).embedder = property(lambda self: self._embedder)
    out = []
    for kind, bands, data in (("text", True, b"hello"), ("pdf", False, b"\x00\x01"), ("audio", True, b"")):
        s = KnowledgeBankSettings(
            text_passage_tokens=512, pdf_page_pixels=1536, pdf_bands=bands, image_tokens=280, audio_window_seconds=30,
            video_window_seconds=20, media_overlap_seconds=5, max_media_seconds=100, max_pdf_pages=10, disabled_media_types=[],
        )  # fmt: skip
        item = ks.IngestItem(data=data, filename=None, content_type="")
        out.append({"kind": kind, "bands": bands, "data": data.hex(), "hash": service._content_hash(item, ks._Plan(kind), s)})
    return out


def packs(rng):
    out = []
    for _ in range(20):
        sizes = [rng.choice([1, 50, 400, 5000]) for _ in range(rng.choice([1, 5, 250]))]
        work = [ks._Work(f"d{i}", "k", size=n) for i, n in enumerate(sizes)]
        budget = rng.choice([100, 1000, 100000])
        out.append({"sizes": sizes, "budget": budget, "children": [len(c) for c in ks._children(work, budget)]})
    return out


def tokens():
    out = []
    for content_type, data in (
        ("text/plain", "héllo wörld, this is a test".encode()), ("text/markdown", b"ab\xffcd \xe2\x82 end"),
        ("application/pdf", b"x" * 5121), ("audio/wav", b"x" * 5120), ("text/plain", b"\xf0\x9f\x98"),
    ):  # fmt: skip
        item = ks.IngestItem(data=data, filename=None, content_type=content_type)
        out.append({"content_type": content_type, "data": data.hex(), "tokens": ks._content_tokens(item)})
    return out


def table():
    rng = random.Random(7)
    tag_lists = [["a", "User:1", "secret", "secrets", "x\n"], [], ["user:", "SECRET"]]
    openings = ["", "one two", "  a\tb\u00a0c\n" * 30]
    return {
        "titles": titles(),
        "openings": [{"text": t, "title": " ".join(t.split()[: ks.OPENING_TITLE_WORDS])} for t in openings],
        "tags": [{"tags": t, "embedded": list(ks._embedded_tags(t))} for t in tag_lists],
        "orders": orders(rng),
        "fitting": fits(rng),
        "searches": searches(rng),
        "hashes": hashes(),
        "children": packs(rng),
        "content_tokens": tokens(),
        "plans": plans(),
        "reranks": reranks(rng),
    }


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("--check", action="store_true")
    args = p.parse_args()
    body = json.dumps(table(), ensure_ascii=False, separators=(",", ":")) + "\n"
    if args.check:
        if not OUT.exists() or OUT.read_text(encoding="utf-8") != body:
            raise SystemExit(f"stale: {OUT.relative_to(ROOT)}")
        print(f"ok: {OUT.relative_to(ROOT)}")
        return
    OUT.parent.mkdir(parents=True, exist_ok=True)
    OUT.write_text(body, encoding="utf-8")
    print(f"wrote {OUT.relative_to(ROOT)}")


if __name__ == "__main__":
    main()
