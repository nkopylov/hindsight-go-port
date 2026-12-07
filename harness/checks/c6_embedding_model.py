"""C6 (plan P0.16): embedding_model_id() of the reference's embeddings backend built from the env.

Run with the reference interpreter and the server env: .venv-ref/bin/python -I c6_embedding_model.py SINK_URL
The backend is built by create_embeddings_from_env() as the server builds it. Provider openrouter has
the hard-coded base URL https://openrouter.ai/api/v1; only its transport is pointed at SINK_URL before
initialize(), so the dimension probe stays local. Prints one JSON object.
"""

from __future__ import annotations

import asyncio
import json
import sys

from hindsight_api.engine.embeddings import create_embeddings_from_env, embedding_model_id


async def main(sink: str) -> None:
    emb = create_embeddings_from_env()
    configured = emb.base_url
    emb.base_url = sink
    await emb.initialize()
    print(
        json.dumps(
            {
                "class": type(emb).__name__,
                "provider_name": emb.provider_name,
                "model": emb.model,
                "configured_base_url": configured,
                "dimension": emb.dimension,
                "embedding_model_id": embedding_model_id(emb),
            }
        )
    )


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1]))
