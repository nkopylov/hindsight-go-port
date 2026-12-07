"""Run: python3 -I harness/devstub/test_devstub.py"""

import base64
import json
import os
import struct
import sys
import threading
import unittest
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import devstub  # noqa: E402

# S10 (ru) and S11 (de) style texts: Cyrillic names, relative dates, umlauts.
RU = "Позавчера Мария Иванова переехала в Берлин и сменила работу."
DE = "Letzten Dienstag ist Jürgen Müller nach München gezogen."
RU_DE_PAIRS = [
    (RU, DE),
    ("Мария переехала в Берлин.", "Иван переехал в Берлин."),
    ("Jürgen zog nach München.", "Jörg zog nach München."),
    ("Мария переехала в Берлин.", "Мария переехала в Берлин!"),  # same tokens, different text
]


def b64(text: str) -> str:
    return devstub.encode(devstub.embed(text), "base64")


class DevstubTest(unittest.TestCase):
    def test_ru_de_texts_differ(self):
        for a, b in RU_DE_PAIRS:
            with self.subTest(a=a, b=b):
                self.assertNotEqual(b64(a), b64(b))

    def test_non_ascii_words_are_tokens(self):
        self.assertEqual(devstub.tokenize(DE), ["letzten", "dienstag", "ist", "jürgen", "müller", "nach", "münchen", "gezogen"])
        self.assertEqual(len(devstub.tokenize(RU)), 9)
        nonzero = sum(1 for c in devstub.embed(RU) if c != 0.0)
        self.assertGreater(nonzero, 9)

    def test_repeat_is_byte_identical(self):
        for text in (RU, DE, "", "ok"):
            self.assertEqual(b64(text), b64(text))

    def test_shape(self):
        vec = devstub.embed(RU)
        self.assertEqual(len(vec), 1536)
        self.assertAlmostEqual(sum(c * c for c in vec), 1.0, places=5)
        self.assertEqual(len(base64.b64decode(b64(RU))), 1536 * 4)
        self.assertEqual(list(struct.unpack("<1536f", base64.b64decode(b64(RU)))), vec)
        self.assertEqual(len(devstub.embed("", 8)), 8)  # empty text still has a unit vector

    def test_http(self):
        server = devstub.serve("127.0.0.1", 0)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            url = f"http://127.0.0.1:{server.server_address[1]}/v1/embeddings"
            body = {"model": "openai/text-embedding-3-small", "input": [RU, DE], "encoding_format": "base64"}
            outs = []
            for _ in range(2):
                req = urllib.request.Request(url, json.dumps(body).encode(), {"Content-Type": "application/json"})
                with urllib.request.urlopen(req) as resp:
                    outs.append(resp.read())
            self.assertEqual(outs[0], outs[1])
            out = json.loads(outs[0])
            self.assertEqual([d["embedding"] for d in out["data"]], [b64(RU), b64(DE)])
            self.assertEqual(out["model"], body["model"])
            self.assertEqual(out["usage"]["prompt_tokens"], 17)
        finally:
            server.shutdown()
            server.server_close()


if __name__ == "__main__":
    unittest.main()
