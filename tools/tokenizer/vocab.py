"""Packs a .tiktoken file into internal/tokenizer/vocab/<name>.bin: python vocab.py FILE...

The tokens in rank order: their number (4 bytes, little endian), the length of each (one byte), their bytes.
"""

import base64
import pathlib
import sys

OUT = pathlib.Path(__file__).parents[2] / "internal/tokenizer/vocab"

for path in map(pathlib.Path, sys.argv[1:]):
    lines = [line.split() for line in path.read_bytes().splitlines() if line]
    tokens = [base64.b64decode(token) for token, _ in lines]
    assert [int(rank) for _, rank in lines] == list(range(len(tokens)))
    OUT.mkdir(exist_ok=True)
    (OUT / f"{path.stem}.bin").write_bytes(
        len(tokens).to_bytes(4, "little") + bytes(map(len, tokens)) + b"".join(tokens)
    )
