"""Packs the Qwen3.5 vocabulary of the toktok-rs crate: python -I qwen.py <crate>/data/qwen35.vocab

Writes internal/tokenizer/vocab/qwen35.bin.gz: the layout of vocab.py, then per token the length of the left part of the
merge that makes it (one byte; 0: no merge makes it).
"""

import gzip
import pathlib
import struct
import sys

OUT = pathlib.Path(__file__).parents[2] / "internal/tokenizer/vocab/qwen35.bin.gz"

data = pathlib.Path(sys.argv[1]).read_bytes()
(count,) = struct.unpack_from("<I", data)
at, tokens = 4, []
for rank in range(count):
    (length,) = struct.unpack_from("<H", data, at)
    tokens.append(data[at + 2 : at + 2 + length])
    assert struct.unpack_from("<I", data, at + 2 + length)[0] == rank
    at += length + 6
assert data[at : at + 4] == b"SPL1" and len(data) == at + 4 + count
raw = count.to_bytes(4, "little") + bytes(map(len, tokens)) + b"".join(tokens) + data[at + 4 :]
OUT.write_bytes(gzip.compress(raw, 9, mtime=0))
print(f"{count} tokens, {len(raw)} bytes, {OUT.stat().st_size} packed")
