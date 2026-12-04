"""C5 (plan P0.16): how the reference venv's openai SDK sends and decodes embeddings.

Run with the reference interpreter: .venv-ref/bin/python -I harness/checks/c5_openai_sdk.py
Prints one JSON object: SDK and numpy versions, the decode branch the SDK takes, and the request
body the SDK builds when the caller (OpenAIEmbeddings) passes no encoding_format.
"""

from __future__ import annotations

import array
import base64
import inspect
import json
import struct

import numpy
import openai
from openai._extras import has_numpy
from openai._models import construct_type
from openai._types import NOT_GIVEN
from openai.lib._parsing import _embeddings as parsing
from openai.types.create_embedding_response import CreateEmbeddingResponse


def main() -> None:
    ctx = parsing.prepare_embedding_request(
        None, {"model": "openai/text-embedding-3-small", "input": ["test"]}, encoding_format=NOT_GIVEN
    )
    floats = [0.1, -0.25, 1e-8, 3.4028234663852886e38]
    blob = base64.b64encode(struct.pack("<4f", *floats)).decode()
    # the SDK builds responses without validation (construct_type), so a str embedding passes
    resp = construct_type(
        type_=CreateEmbeddingResponse,
        value={
            "object": "list",
            "model": "m",
            "data": [{"object": "embedding", "index": 0, "embedding": blob}],
            "usage": {"prompt_tokens": 1, "total_tokens": 1},
        },
    )
    decoded = ctx.post_parser(resp).data[0].embedding
    src = inspect.getsource(parsing.parse_embedding_response)
    print(
        json.dumps(
            {
                "openai": openai.__version__,
                "numpy": numpy.__version__,
                "has_numpy": has_numpy(),
                "decoder": "numpy.frombuffer float32" if has_numpy() and "np.frombuffer" in src else "array('f')",
                "default_body": ctx.body,
                "decoded_equals_float32_widening": decoded == array.array("f", base64.b64decode(blob)).tolist(),
                "decoded_type": type(decoded[0]).__name__,
            },
            sort_keys=False,
        )
    )


if __name__ == "__main__":
    main()
