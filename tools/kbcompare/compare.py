"""Runs the same knowledge-bank requests against Hindsight and the port, each with its own database, and
compares every answer; then lets each server queue ingests that the other one runs on a shared database.

    python compare.py --pg URL --python "PYTHON -m hindsight_api.main" --go hindsight-api [--keep DIR] [--provider text|openai]

URL is a superuser's maintenance database; the databases made here start with service_cmp and are dropped.
Needs asyncpg, and ffmpeg for audio and video, which are left out without it (ffmpeg_media.py runs Hindsight without PyAV). The embedder and the reranker are deterministic stubs in this process, which do not look into
pictures: the two servers encode them differently. Exit 1 when anything differs.
"""

import argparse
import asyncio
import base64
import hashlib
import json
import math
import os
import re
import shlex
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import asyncpg

KB = "/v1/default/knowledge-banks"
DIMENSION = 64
HEADERS = ("content-type", "content-disposition", "cache-control", "retry-after", "x-ignored-params")
DATA_URL = re.compile(r"data:([a-z/0-9+.-]+);base64,[A-Za-z0-9+/=]*")
UUID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
TIME = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|\+00:00)")


# --- stub models ----------------------------------------------------------------------------------


def words(text):
    return re.findall(r"\w+", text.casefold())


def vector(text):
    v = [0.0] * DIMENSION
    for w in words(text):
        h = int.from_bytes(hashlib.blake2b(w.encode(), digest_size=8).digest(), "big")
        v[h % DIMENSION] += 1.0
        v[(h >> 32) % DIMENSION] += 0.5
    h = int.from_bytes(hashlib.blake2b(text.encode("utf-8", "surrogatepass"), digest_size=8).digest(), "big")
    v[h % DIMENSION] += 0.25
    norm = math.sqrt(sum(x * x for x in v))
    return list(struct.unpack(f"<{DIMENSION}f", struct.pack(f"<{DIMENSION}f", *(x / norm for x in v))))


def blind(x):
    """x without the bytes of its media."""
    if isinstance(x, dict):
        return {k: "<jpeg>" if k == "b64" else blind(v) for k, v in x.items()}
    if isinstance(x, list):
        return [blind(v) for v in x]
    return DATA_URL.sub(r"<\1>", x) if isinstance(x, str) else x


class Models(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    seen = {}

    def do_POST(self):
        body = blind(json.loads(self.rfile.read(int(self.headers["Content-Length"]))))
        _, who, what = self.path.split("/", 2)
        if ("failrerank" if what.endswith("rerank") else "failembed") in json.dumps(body):
            return self.answer(400, {"error": {"message": "the stub refuses this", "type": "invalid_request_error"}})
        if what.endswith("rerank"):
            self.seen.setdefault(who, []).append(json.dumps(body, sort_keys=True))
            query = set(words(json.dumps(body["query"])))
            scores = [len(query & set(words(json.dumps(d)))) / (1 + len(query)) for d in body["documents"]]
            out = {"results": [{"index": i, "relevance_score": s} for i, s in enumerate(scores)]}
        else:
            inputs = body.get("input") or [json.dumps(body["messages"], sort_keys=True)]
            rest = {k: v for k, v in body.items() if k not in ("input", "messages")}
            inputs = [inputs] if isinstance(inputs, str) else inputs
            self.seen.setdefault(who, []).extend(json.dumps([t, rest], sort_keys=True) for t in inputs)
            packed = body.get("encoding_format") == "base64"
            rows = [vector(t) for t in inputs]
            if packed:
                rows = [base64.b64encode(struct.pack(f"<{DIMENSION}f", *r)).decode() for r in rows]
            out = {"object": "list", "model": body.get("model", ""), "usage": {"prompt_tokens": 1, "total_tokens": 1},
                   "data": [{"object": "embedding", "index": i, "embedding": r} for i, r in enumerate(rows)]}
        self.answer(200, out)

    def answer(self, status, out):
        raw = json.dumps(out).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def log_message(self, *args):
        pass


# --- servers --------------------------------------------------------------------------------------


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Server:
    def __init__(self, name, command, db, stub, provider, dir, worker=True, port=None, **extra):
        self.name, self.port = name, port or free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        url = f"http://127.0.0.1:{stub}/{name}"
        env = {
            "PATH": os.environ["PATH"], "HOME": os.environ["HOME"], "TZ": "UTC", "PYTHONDONTWRITEBYTECODE": "1",
            "HINDSIGHT_API_DATABASE_URL": db, "HINDSIGHT_API_HOST": "127.0.0.1", "HINDSIGHT_API_PORT": str(self.port),
            "HINDSIGHT_API_LLM_PROVIDER": "none", "HINDSIGHT_API_RERANKER_PROVIDER": "rrf", "HINDSIGHT_API_MCP_ENABLED": "false",
            "HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY": "stub",
            "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL": f"{url}/v1", "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL": "stub",
            "HINDSIGHT_API_ENABLE_KB": "true", "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER": provider,
            "HINDSIGHT_API_WORKER_ENABLED": str(worker).lower(), "HINDSIGHT_API_WORKER_ID": f"cmp-{name}",
            "HINDSIGHT_API_WORKER_POLL_INTERVAL_MS": "100", "HINDSIGHT_API_WORKER_MAX_RETRIES": "0",
            "HINDSIGHT_API_KB_INGEST_CHILD_BYTES": "3000", "HINDSIGHT_API_KB_MAX_FILE_MB": "1",
            "HINDSIGHT_API_KB_MAX_FILE_MB_BY_MEDIA_TYPE": "image=2", "HINDSIGHT_API_KB_EMBED_EXCLUDE_TAGS": "sync:.*",
        }  # fmt: skip
        if provider == "openai":
            env |= {
                "HINDSIGHT_API_KB_EMBEDDINGS_API_KEY": "stub", "HINDSIGHT_API_KB_EMBEDDINGS_BASE_URL": f"{url}/v1",
                "HINDSIGHT_API_KB_EMBEDDINGS_MODEL": "stub-mm", "HINDSIGHT_API_KB_RERANKER_URL": f"{url}/v1/rerank",
                "HINDSIGHT_API_KB_RERANKER_MODEL": "stub-rr", "HINDSIGHT_API_KB_RERANKER_API_KEY": "stub",
                "HINDSIGHT_API_KB_RERANKER_QUERY_IMAGES": "true", "HINDSIGHT_API_KB_EMBEDDINGS_MODALITIES": "text,image,audio,video",
                "HINDSIGHT_API_KB_MAX_MEDIA_SECONDS": "200", "HINDSIGHT_API_KB_MAX_VIDEO_WORK_SECONDS": "8",
            }  # fmt: skip
        self.log = Path(dir) / f"{name}-{self.port}.log"
        self.process = subprocess.Popen(
            shlex.split(command), env=env | extra, cwd=dir, stdout=self.log.open("wb"), stderr=subprocess.STDOUT
        )
        for _ in range(600):
            if self.process.poll() is not None:
                sys.exit(f"{name} did not start:\n{self.log.read_text()[-3000:]}")
            try:
                if self("GET", "/health")[0] == 200:
                    return
            except OSError:
                pass
            time.sleep(0.2)
        sys.exit(f"{name} is not ready")

    def __call__(self, method, path, body=None, files=None, headers=None):
        headers, data = dict(headers or {}), None
        if files is not None:
            data, headers["Content-Type"] = multipart(files, body)
        elif body is not None:
            data, headers["Content-Type"] = json.dumps(body).encode(), "application/json"
        request = urllib.request.Request(self.base + path, data=data, method=method, headers=headers)
        try:
            with urllib.request.urlopen(request, timeout=120) as r:
                return r.status, {k.lower(): v for k, v in r.headers.items()}, r.read()
        except urllib.error.HTTPError as e:
            return e.code, {k.lower(): v for k, v in e.headers.items()}, e.read()

    def json(self, method, path, body=None, files=None):
        return json.loads(self(method, path, body, files)[2])

    def settle(self, bank):
        """Waits until no operation of the bank runs."""
        for _ in range(600):
            ops = self.json("GET", f"{KB}/{bank}/operations?limit=100").get("operations", [])
            if not [o for o in ops if o["status"] in ("pending", "processing")]:
                return
            time.sleep(0.2)
        raise TimeoutError(f"{self.name}: operations of {bank} do not end, see {self.log}")

    def stop(self):
        self.process.terminate()
        try:
            self.process.wait(30)
        except subprocess.TimeoutExpired:
            self.process.kill()
            self.process.wait()


def multipart(files, request):
    out = b""
    if request is not None:
        text = request if isinstance(request, str) else json.dumps(request)
        out += f'--cmp\r\nContent-Disposition: form-data; name="request"\r\n\r\n{text}\r\n'.encode()
    for name, data, mime in files:
        head = f'--cmp\r\nContent-Disposition: form-data; name="files"; filename="{name}"\r\n'
        out += (head + (f"Content-Type: {mime}\r\n" if mime else "") + "\r\n").encode() + data + b"\r\n"
    return out + b"--cmp--\r\n", "multipart/form-data; boundary=cmp"


# --- files ----------------------------------------------------------------------------------------


def png(color, size=(300, 260)):
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

    rows = (b"\0" + bytes(color) * size[0]) * size[1]
    header = struct.pack(">IIBBBBB", *size, 8, 2, 0, 0, 0)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) + chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b"")


def pdf(*pages):
    kids = " ".join(f"{4 + 2 * i} 0 R" for i in range(len(pages)))
    objects = ["<< /Type /Catalog /Pages 2 0 R >>", f"<< /Type /Pages /Kids [{kids}] /Count {len(pages)} >>",
               "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"]  # fmt: skip
    for i, lines in enumerate(pages):
        body = "BT /F1 14 Tf 40 740 Td 18 TL " + " ".join(f"({line}) Tj T*" for line in lines) + " ET"
        objects.append(f"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents {5 + 2 * i} 0 R "
                       "/Resources << /Font << /F1 3 0 R >> >> >>")  # fmt: skip
        objects.append(f"<< /Length {len(body)} >>stream\n{body}\nendstream")
    out, xref = "%PDF-1.4\n", f"xref\n0 {len(objects) + 1}\n0000000000 65535 f \n"
    for i, o in enumerate(objects, 1):
        xref += f"{len(out):010d} 00000 n \n"
        out += f"{i} 0 obj\n{o}\nendobj\n"
    return (out + xref + f"trailer << /Size {len(objects) + 1} /Root 1 0 R >>\nstartxref\n{len(out)}\n%%EOF").encode()


def clip(name, seconds, *options, video=False):
    picture = ["-f", "lavfi", "-i", f"testsrc2=s=160x120:r=5:d={seconds}"] if video else []
    with tempfile.TemporaryDirectory() as dir:
        path = Path(dir) / name
        sound = ["-f", "lavfi", "-i", f"sine=r=16000:d={seconds}"]
        subprocess.run(["ffmpeg", "-v", "error", *picture, *sound, *options, str(path)], check=True)
        return path.read_bytes()


GUIDE = "\n\n".join(
    ["# Pump manual", "This manual explains the water pump of the north station."]
    + [
        f"## Step {i}\n\n" + " ".join(f"In step {i} check valve {i * 7 + j} and note its pressure in bar." for j in range(12))
        for i in range(1, 16)
    ]
)
PAGES = pdf(
    ["Pump report", "The invoice for the north station is overdue.", "Total amount: 4417 EUR."],
    ["Pump report", "Valve 9 was replaced in March. The pressure is stable."],
    ["Pump report", "Contact the service desk for spare parts."],
)
HTML = b"<html><head><title>Menu</title></head><body><h1>Lunch menu</h1><p>Soup of the day: tomato.</p><table><tr><th>Dish</th><th>Price</th></tr><tr><td>Soup</td><td>4</td></tr></table></body></html>"
MEDIA = [
    ("talk", "talk.m4a", "audio/mp4", clip("talk.m4a", 130)), ("demo", "demo.mp4", "video/mp4", clip("demo.mp4", 6, video=True)),
    ("film", "film.mp4", "video/mp4", clip("film.mp4", 40, "-g", "5", video=True)), ("sound", "sound.mp4", "video/mp4", clip("sound.mp4", 3)),
    ("long", "long.m4a", "audio/mp4", clip("long.m4a", 201, "-b:a", "16k")), ("mute", "mute.m4a", "audio/mp4", clip("mute.mp4", 2, "-an", video=True)),
    ("heavy", "heavy.mp4", "video/mp4", clip("heavy.mp4", 61, video=True)), ("no media", "no.mp3", "audio/mpeg", b"no media"),
] if shutil.which("ffmpeg") else []  # fmt: skip
TEXTS = [
    {"document_id": "guide", "text": GUIDE, "filename": "pump.md", "tags": ["team:water", "v2"]},
    {"document_id": "gateway", "text": "The gateway returns the code zx4417 when the token of the session has ended.", "tags": ["api"]},
    {"document_id": "passerelle", "text": "La passerelle renvoie le code zx4417 quand le jeton de la session est fini.", "tags": ["api", "fr"]},
    {"document_id": "ja", "text": "ゲートウェイ zx4417 はセッションの終わりを示します。"},
    {"document_id": "a/b c?é", "text": "The spare key is in the blue box.", "filename": "keys é.md", "tags": ["Team:Home", "sync:1"]},
] + [{"document_id": f"log-{i}", "text": f"The state of the system is the same as the state of log {i}{' again' * i}.", "tags": ["log"]} for i in range(6)]  # fmt: skip


# --- the requests ---------------------------------------------------------------------------------


def scenario(s, provider):
    """Yields (name, answer) of every request."""
    bank, url = "cmp-bank", f"{KB}/cmp-bank"

    def ask(name, *args, **kwargs):
        return name, s(*args, **kwargs)

    # banks
    yield ask("create", "POST", KB, {"bank_id": bank})
    yield ask("create again", "POST", KB, {"bank_id": bank})
    s("PUT", "/v1/default/banks/cmp-memory", {})
    for name in ("cmp-memory", "_reserved", "", " ", "x" * 300, "a/b", "nul\0"):
        yield ask(f"create {name[:20]!r}", "POST", KB, {"bank_id": name})
    for path in ("", "?q=CMP", "?q=_", "?limit=0", "?limit=5000&offset=1", "/cmp-memory", "/nope", "/cmp-bank"):
        yield ask(f"banks {path}", "GET", KB + path)

    # settings
    yield ask("config", "GET", f"{url}/config")
    for updates in (
        {"text_passage_tokens": 128, "pdf_bands": False}, {"text_passage_tokens": 1}, {"text_passage_tokens": "64"},
        {"text_passage_tokens": True}, {"nope": 1, "kb_x": 2}, {"disabled_media_types": ["video", "audio", "video"]},
        {"disabled_media_types": ["film"]}, {"pdf_bands": None}, {"max_pdf_pages": 10**9}, {"max_pdf_pages": 0},
        {"audio_window_seconds": 5, "media_overlap_seconds": 9}, {"image_tokens": 280.5}, {},
    ):  # fmt: skip
        yield ask(f"patch {updates}", "PATCH", f"{url}/config", {"updates": updates})
    for path in ("cmp-memory", "nope"):
        yield ask(f"config of {path}", "GET", f"{KB}/{path}/config")
        yield ask(f"patch of {path}", "PATCH", f"{KB}/{path}/config", {"updates": {"pdf_bands": True}})
        yield ask(f"reset of {path}", "DELETE", f"{KB}/{path}/config")

    # texts
    yield ask("ingest", "POST", f"{url}/ingest", {"items": TEXTS})
    yield ask("ingest unchanged", "POST", f"{url}/ingest", {"items": TEXTS[:3]})
    yield ask("ingest other tag order", "POST", f"{url}/ingest", {"items": [TEXTS[0] | {"tags": ["v2", "team:water", "v2"]}]})
    yield ask("ingest changed", "POST", f"{url}/ingest", {"items": [TEXTS[1], TEXTS[5] | {"text": "Log 0 is closed."}]})
    yield ask("ingest twice the id", "POST", f"{url}/ingest", {"items": [TEXTS[1], TEXTS[1]]})
    yield ask("ingest blank", "POST", f"{url}/ingest", {"items": [{"document_id": "blank", "text": " \n "}, {"document_id": "nul", "text": "debt\0 ratio"}]})  # fmt: skip
    # a random id would decide between equal scores
    unnamed = ask("ingest without id", "POST", f"{url}/ingest", {"items": [{"text": "A note nobody named."}]})
    yield unnamed
    for document_id in json.loads(unnamed[1][2])["document_ids"]:
        yield ask("delete unnamed", "DELETE", f"{url}/documents/{document_id}")
    yield ask("ingest bad tags", "POST", f"{url}/ingest", {"items": [{"text": "x", "tags": ["", "  a  ", "b\0"]}]})
    yield ask("ingest bad id", "POST", f"{url}/ingest", {"items": [{"text": "x", "document_id": "  "}]})
    yield ask("ingest long id", "POST", f"{url}/ingest", {"items": [{"text": "x", "document_id": "d" * 3000}]})
    yield ask("ingest strategy", "POST", f"{url}/ingest", {"items": [{"text": "x", "strategy": "slides"}]})
    yield ask("ingest office name", "POST", f"{url}/ingest", {"items": [{"document_id": "named", "text": "<p>Hello page</p>", "filename": "p.html"}]})  # fmt: skip
    yield ask("ingest nowhere", "POST", f"{KB}/nope/ingest", {"items": [{"text": "x"}]})
    yield ask("ingest into memory", "POST", f"{KB}/cmp-memory/ingest", {"items": [{"text": "x"}]})
    # texts of different lengths, so that no two have one score
    # one child operation: two run at the same time, and the order of the lists and of ties is that of the writes
    yield ask("ingest async", "POST", f"{url}/ingest", {"async": True, "items": [{"document_id": f"q-{i}", "text": f"Queued note {i}{' again' * i}. " * 20} for i in range(5)]})  # fmt: skip
    s.settle(bank)

    # files
    files = [("report.pdf", PAGES, "application/pdf"), ("menu.html", HTML, None), ("table.csv", b"dish,price\nsoup,4\nstew,9\n", "text/csv")]
    yield ask("upload", "POST", f"{url}/files/ingest", {"files": [{"document_id": "report", "tags": ["finance"]}, {"document_id": "menu"}, {"document_id": "table"}]}, files)
    s.settle(bank)
    yield ask("upload unchanged", "POST", f"{url}/files/ingest", {"files": [{"document_id": "report", "tags": ["finance"]}]}, files[:1])
    yield ask("upload picture", "POST", f"{url}/files/ingest", {"files": [{"document_id": "photo", "tags": ["finance"]}]}, [("red box.png", png((250, 10, 10)), "application/octet-stream")])  # fmt: skip
    s.settle(bank)
    for name, request, bad in (
        ("not json", "{no", files[:1]), ("wrong shape", {"files": [{"tags": 5, "document_id": 1}]}, files[:1]),
        ("two for one", {"files": [{}, {}]}, files[:1]), ("a list", [1], files[:1]), ("empty", None, [("e.md", b"", "text/plain")]),
        ("too big", None, [("big.txt", b"x" * (1024 * 1024 + 1), "text/plain")]), ("unknown", None, [("a.zip", b"PK", "application/zip")]),
        ("twice", {"files": [{"document_id": "z"}, {"document_id": "z"}]}, files[:2]),
        ("strategy", {"files": [{"strategy": "slides"}]}, files[:1]),
    ):  # fmt: skip
        yield ask(f"upload {name}", "POST", f"{url}/files/ingest", request, bad)
    yield ask("upload broken", "POST", f"{url}/files/ingest", {"files": [{"document_id": "broken"}]}, [("b.pdf", b"%PDF-1.4 cut", "application/pdf")])  # fmt: skip
    s.settle(bank)

    # audio and video
    sounds = []
    if shutil.which("ffmpeg"):
        yield ask("allow audio and video", "PATCH", f"{url}/config", {"updates": {"disabled_media_types": None}})
        for id, name, mime, data in MEDIA:
            sounds.append(id)
            yield ask(f"upload {name}", "POST", f"{url}/files/ingest", {"files": [{"document_id": id, "tags": ["finance"]}]}, [(name, data, mime)])
            s.settle(bank)
        yield ask("patch windows", "PATCH", f"{url}/config", {"updates": {"video_window_seconds": 10, "media_overlap_seconds": 3, "disabled_media_types": ["audio"]}})
        yield ask("upload disabled", "POST", f"{url}/files/ingest", None, [("x.mp3", b"x", "audio/mpeg")])
        yield ask("upload in other windows", "POST", f"{url}/files/ingest", {"files": [{"document_id": "film"}]}, [("film.mp4", MEDIA[2][3], "video/mp4")])
        s.settle(bank)
        yield ask("patch windows back", "PATCH", f"{url}/config", {"updates": {"video_window_seconds": None, "media_overlap_seconds": None, "disabled_media_types": None}})
        film = base64.b64encode(MEDIA[1][3]).decode()
        for name, body in (("video", {"query_video": film}), ("video and text", {"query": "demo film", "query_video": film, "trace": True}),
                           ("names", {"query": "talk demo film sound", "media_types": ["audio", "video"], "trace": True})):  # fmt: skip
            yield ask(f"search by {name}", "POST", f"{url}/search", body)

    # documents
    for query in ("", "?limit=3&offset=2", "?q=LOG", "?q=%25", "?status=ready&tags=api&tags=log", "?status=failed", "?media_type=document", "?limit=5000", "?tags=nope"):  # fmt: skip
        yield ask(f"documents{query}", "GET", f"{url}/documents{query}")
    ids = ("guide", "a/b c?é", "nul", "blank", "report", "menu", "photo", "broken", "named", "q-3", "nope", *sounds)
    for document_id in ids:
        path = f"{url}/documents/{urllib.parse.quote(document_id, safe='')}"
        yield ask(f"document {document_id}", "GET", path)
        yield ask(f"file {document_id}", "GET", f"{path}/file", headers={"Range": "bytes=0-3"})
        status, headers, body = s("GET", f"{path}/passages/1/media")
        if status == 200:  # the servers render and encode pages differently
            body = body[4 if document_id in sounds else 0 : 8]
        yield f"media {document_id}", (status, headers, body)
    for path in ("/tags", "/tags?q=TEAM:*", "/tags?q=a*&limit=1&offset=1", "/tags?q=%25", "/stats/timeseries", "/stats/timeseries?period=1d&media_type=text"):  # fmt: skip
        yield ask(path, "GET", url + path)

    # search
    red = base64.b64encode(png((250, 10, 10), (100, 40))).decode()
    any_of = lambda *t: {"tags": list(t), "match": "any_strict"}  # noqa: E731
    for body in (
        {"query": "code zx4417 of the gateway"}, {"query": "valve pressure in step 7", "max_tokens": 900},
        {"query": "valve pressure in step 7", "budget": "low", "max_tokens": 5000}, {"query": "invoice amount", "budget": "high"},
        {"query": "state of the log", "tags": ["log"]}, {"query": "state", "tags": ["api"], "tags_match": "all_strict"},
        {"query": "key", "tags": ["api", "fr"], "tags_match": "exact"}, {"query": "queued note, page, soup", "tags": [], "tags_match": "exact"},
        {"query": "key", "tag_groups": [{"or": [any_of("fr"), {"not": any_of("log", "api")}]}]},
        {"query": "key", "tag_groups": [{"tags": ["team home"], "match": "any_strict", "resolve": "fuzzy"}]},
        {"query": "key", "tag_groups": [{"tags": ["zzz"], "match": "any_strict", "resolve": "fuzzy"}]},
        {"query": "soup price", "media_types": ["document"]}, {"query": "soup", "media_types": []},
        {"query": "key", "document_ids": ["a/b c?é", "guide"]}, {"query": "key", "document_ids": []},
        {"query": "note", "enable_reranking": False}, {"query": "note", "enable_reranking": True}, {"query": "note", "max_tokens": 1},
        {"query": "red box", "query_image": red}, {"query_image": red}, {"query": "x", "query_video": red},
        {"query": "of the"}, {"query": "ゲートウェイ"}, {"query": "!!!"}, {"query": "a & b | c:* 'd' \\"},
        {}, {"query": "  "}, {"query": "x\0y"}, {"query": "x", "query_image": "%%"}, {"query": "x", "query_image": "QUJD"},
    ):  # fmt: skip
        shown = {k: v if v is not red else "<png>" for k, v in body.items()}
        yield ask(f"search {shown}", "POST", f"{url}/search", body)
        if body.get("query") == "!!!":  # every score is 0: the database picks the documents of the trace
            continue
        yield ask(f"trace {shown}", "POST", f"{url}/search", body | {"trace": True})
    for path in ("nope", "cmp-memory"):
        yield ask(f"search in {path}", "POST", f"{KB}/{path}/search", {"query": "x"})

    # models that fail
    failing = [{"document_id": "unlucky", "text": "failembed"}, {"document_id": "lucky", "text": "failrerank"}]
    yield ask("ingest failing", "POST", f"{url}/ingest", {"items": failing})
    yield ask("document failing", "GET", f"{url}/documents/unlucky")
    yield ask("ingest failing again", "POST", f"{url}/ingest", {"items": failing})
    yield ask("search failing", "POST", f"{url}/search", {"query": "failembed"})
    yield ask("search failing to rerank", "POST", f"{url}/search", {"query": "failrerank"})
    yield ask("delete failing", "DELETE", f"{url}/documents/unlucky")

    # operations
    yield ask("operations", "GET", f"{url}/operations?limit=100")
    for query in ("?exclude_parents=true&limit=2", "?status=failed", "?type=retain", "?exclude_parents=true&limit=2&offset=1"):
        yield ask(f"operations{query}", "GET", f"{url}/operations{query}")
    listed = s.json("GET", f"{url}/operations?limit=100")["operations"]
    failed, parent = (next(o for o in listed if o["status"] == "failed" and bool(o["started_at"]) is ran) for ran in (True, False))
    done = next(o for o in listed if o["status"] == "completed" and o["started_at"])  # not its parent, which has the same created_at
    for name, id in (("failed parent", parent["id"]), ("failed", failed["id"]), ("done", done["id"]), ("missing", "00000000-0000-4000-8000-000000000000"), ("bad", "x")):
        path = f"{url}/operations/{id}"
        yield ask(f"operation {name}", "GET", path)
        yield ask(f"operation {name} payload", "GET", f"{path}?include_payload=true")
        yield ask(f"cancel {name}", "DELETE", path)
        yield ask(f"retry {name}", "POST", f"{path}/retry")
        s.settle(bank)
        yield ask(f"operation {name} after", "GET", path)
        yield ask(f"delete {name}", "DELETE", f"{path}/delete")
    yield ask("memory route", "GET", f"/v1/default/banks/{bank}/operations")

    # delete
    for path in ("documents/guide", "documents/guide", "documents/a%2Fb%20c%3F%C3%A9", "config"):
        yield ask(f"delete {path}", "DELETE", f"{url}/{path}")
    yield ask("bank after", "GET", url)
    yield ask("delete memory", "DELETE", f"{KB}/cmp-memory")
    yield ask("delete bank", "DELETE", url)
    yield ask("deleted bank", "GET", url)
    yield ask("delete bank again", "DELETE", url)


# --- comparison -----------------------------------------------------------------------------------


class Normal:
    """Ids become numbers in the order they are first seen, times become <time>."""

    def __init__(self):
        self.ids = {}

    def text(self, s):
        s = re.sub(r"(127\.0\.0\.1:\d+)/(python|go)/", r"\1/", s)
        return TIME.sub("<time>", UUID.sub(lambda m: f"<id {self.ids.setdefault(m[0], len(self.ids))}>", s))

    def value(self, x, key=None):
        if key == "timings_ms" and isinstance(x, dict):
            return sorted(x)
        if key == "error_message" and isinstance(x, str):
            x = x.split("\n\nTraceback:")[0]
        if key == "candidate_searches":  # Hindsight's order is that of the statement's plan
            x = sorted(x, key=lambda arm: arm["name"])
        if key == "operations":  # a parent and its children have one created_at
            x = sorted(({k: v for k, v in o.items() if k not in ("id", "operation_id")} for o in x),
                       key=lambda o: (o["created_at"], str(o["started_at"])))  # fmt: skip
        if isinstance(x, dict):
            return {self.text(k): self.value(v, k) for k, v in x.items()}
        if isinstance(x, list):
            return [self.value(v) for v in x]
        return self.text(x) if isinstance(x, str) else x

    def answer(self, status, headers, body):
        kept = {k: self.text(headers[k]) for k in HEADERS if k in headers}
        if headers.get("content-type", "").startswith("application/json"):
            return [status, kept, self.value(json.loads(body))]
        return [status, kept, self.text(body.decode("latin-1"))]


def differences(a, b, path=""):
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(a.keys() | b.keys()):
            yield from differences(a.get(k, "<absent>"), b.get(k, "<absent>"), f"{path}.{k}")
    elif isinstance(a, list) and isinstance(b, list) and len(a) == len(b):
        for i, (x, y) in enumerate(zip(a, b, strict=True)):
            yield from differences(x, y, f"{path}[{i}]")
    elif isinstance(a, float) and isinstance(b, float) and math.isclose(a, b, rel_tol=1e-9, abs_tol=1e-12):
        return
    elif type(a) is not type(b) or a != b:
        yield f"{path}: python {json.dumps(a, ensure_ascii=False)[:400]} | go {json.dumps(b, ensure_ascii=False)[:400]}"


class Report:
    def __init__(self):
        self.checks = self.bad = 0

    def compare(self, name, a, b):
        self.checks += 1
        found = list(differences(a, b))
        if found:
            self.bad += 1
            print(f"DIFF  {name}")
            for line in found[:8]:
                print(f"      {line}")


def phases(text):
    """The knowledge-bank series of /metrics: labels and bucket bounds, with the counts that do not depend on the moment."""
    out = {}
    for line in text.splitlines():
        if not re.match(r'hindsight_(knowledge_|\w+\{.*"(knowledge_\w+|kb_search)")', line) or "_sum{" in line or "_created{" in line:
            continue
        series, value = line.rsplit(" ", 1)
        # Connections and waiting for a turn differ with the course of a run.
        counted = re.search(r'_(count|calls_total)\{', series) and not re.search(r'phase="(pg\.acquire|[a-z]+\.wait_\w+)"', series)
        series = re.sub(r'le="([^"]+)"', lambda m: f'le="{float(m[1])}"', series)
        name, labels = series.rstrip("}").split("{", 1)
        out[name + "{" + ",".join(sorted(re.findall(r'\w+="[^"]+"', labels))) + "}"] = float(value) if counted else "seen"
    return out


def side_by_side(report, python, go, provider):
    left, right = Normal(), Normal()
    for (name, a), (_, b) in zip(scenario(python, provider), scenario(go, provider), strict=True):
        report.compare(f"[{provider}] {name}", left.answer(*a), right.answer(*b))
    series = [phases(s("GET", "/metrics")[2].decode()) for s in (python, go)]
    report.compare(f"[{provider}] metrics of the phases", *series)
    sent = [sorted(set(left.text(t) for t in Models.seen.get(n, []))) for n in ("python", "go")]
    report.compare(f"[{provider}] what the models were sent", sent[0], sent[1])
    if sent[0] != sent[1]:
        for who, x, y in (("python", *sent), ("go", *reversed(sent))):
            for line in sorted(set(x) - set(y))[:5]:
                print(f"      only {who}: {line[:300]}")


def handover(report, api, worker, url, start):
    """api queues and has no worker; the other server runs the tasks. Then both must read the bank the same."""
    a, w = start(api, url, worker=False), start(worker, url, worker=True)
    try:
        bank = f"cmp-{api}"
        a("POST", KB, {"bank_id": bank})
        a("POST", f"{KB}/{bank}/ingest", {"async": True, "items": TEXTS})
        a("POST", f"{KB}/{bank}/files/ingest", {"files": [{"document_id": "report"}, {"document_id": "broken"}]},
          [("report.pdf", PAGES, "application/pdf"), ("b.pdf", b"%PDF-1.4 cut", "application/pdf")])  # fmt: skip
        w.settle(bank)
        out = []
        for path, body in (
            ("", None), ("/documents?limit=100", None), ("/documents/guide", None), ("/documents/report", None), ("/documents/broken", None),
            ("/operations?limit=100", None), ("/tags", None), ("/search", {"query": "valve pressure in step 7", "trace": True}),
        ):  # fmt: skip
            sides = {}
            for s in (a, w):
                sides[s.name] = Normal().answer(*s("POST" if body else "GET", f"{KB}/{bank}{path}", body))
            report.compare(f"queued by {api}, run by {worker}: {path or 'bank'}", sides["python"], sides["go"])
            out.append((path, json.loads(json.dumps(sides["python"]).replace(bank, "<bank>"))))
        return out
    finally:
        a.stop()
        w.stop()


def worker_process(name, worker_command, url, start):
    """The series of a separate worker after it ran the tasks an API without a worker queued."""
    port = free_port()
    a = start(name, url, worker=False)
    w = start(name, url, command=worker_command, port=port, HINDSIGHT_API_WORKER_HTTP_PORT=str(port))
    try:
        a("POST", KB, {"bank_id": "b"})
        a("POST", f"{KB}/b/ingest", {"async": True, "items": TEXTS})
        a.settle("b")
        time.sleep(1)  # the metric follows the status
        return phases(w("GET", "/metrics")[2].decode())
    finally:
        a.stop()
        w.stop()


async def query(url, sql, *args):
    c = await asyncpg.connect(url)
    try:
        return await c.fetch(sql, *args)
    finally:
        await c.close()


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--pg", required=True)
    p.add_argument("--python", required=True)
    p.add_argument("--go", required=True)
    p.add_argument("--python-worker", help="command of Hindsight's hindsight-worker: compare the separate workers too")
    p.add_argument("--provider", choices=("text", "openai"))
    p.add_argument("--keep", help="directory for the server logs")
    o = p.parse_args()
    commands = {"python": o.python, "go": o.go}
    models = ThreadingHTTPServer(("127.0.0.1", 0), Models)
    threading.Thread(target=models.serve_forever, daemon=True).start()
    report, made = Report(), []

    def database(name):
        db = f"service_cmp_{os.getpid()}_{name}"
        asyncio.run(query(o.pg, f'CREATE DATABASE "{db}"'))
        made.append(db)
        return urllib.parse.urlsplit(o.pg)._replace(path=f"/{db}").geturl()

    with tempfile.TemporaryDirectory() as dir:
        dir = o.keep or dir
        os.makedirs(dir, exist_ok=True)
        try:
            for provider in [o.provider] if o.provider else ["text", "openai"]:
                Models.seen.clear()
                servers = []

                def start(name, url, command=None, **kwargs):
                    servers.append(Server(name, command or commands[name], url, models.server_port, provider, dir, **kwargs))  # noqa: B023
                    return servers[-1]

                try:
                    side_by_side(report, start("python", database(f"{provider}_py")), start("go", database(f"{provider}_go")), provider)
                    for s in servers:
                        s.stop()
                    if o.python_worker:
                        series = [worker_process(name, command, database(f"{provider}_worker_{name}"), start)
                                  for name, command in (("python", o.python_worker), ("go", o.go + " worker"))]  # fmt: skip
                        report.compare(f"[{provider}] metrics of a separate worker", *series)
                    shared = database(f"{provider}_both")
                    ran = [handover(report, *pair, shared, start) for pair in (("python", "go"), ("go", "python"))]
                    for (path, x), (_, y) in zip(*ran, strict=True):
                        report.compare(f"[{provider}] run by go | run by python: {path or 'bank'}", y, x)
                    rows = asyncio.run(query(shared, "SELECT bank_id, task_payload::text, result_metadata::text, status FROM async_operations"))
                    shapes = {b: sorted(re.sub(r"\d+", "0", Normal().text("|".join(map(str, r))).replace(b, "")) for r in rows if r[0] == b)
                              for b in ("cmp-python", "cmp-go")}  # fmt: skip
                    report.compare(f"[{provider}] queued rows", shapes["cmp-python"], shapes["cmp-go"])
                finally:
                    for s in servers:
                        s.stop()
        finally:
            for db in made:
                asyncio.run(query(o.pg, f'DROP DATABASE IF EXISTS "{db}" WITH (FORCE)'))
    print(f"{report.checks} comparisons, {report.bad} differ")
    sys.exit(report.bad > 0)


if __name__ == "__main__":
    main()
