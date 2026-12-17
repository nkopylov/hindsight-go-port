"""M1: an LLM request cut off by the worker's wall-clock ceiling leaves the stage ending in '.backoff'.

No DB and no LLM: the request is a sleep inside _attempt_permits, the same context every gated LLM attempt runs
in; the ceiling is asyncio.wait_for. on_task_wall_timeout skips the pause when the stage ends in '.backoff'.
"""

import asyncio
import importlib.metadata
import json
import os

os.environ.setdefault("HINDSIGHT_API_LLM_PROVIDER", "mock")
os.environ.setdefault("HINDSIGHT_API_EMBEDDINGS_PROVIDER", "openai")
os.environ.setdefault("HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY", "dummy")


async def main():
    from hindsight_api.engine.llm_wrapper import _attempt_permits
    from hindsight_api.worker.stage import StageHolder, bind_holder, set_stage

    holder = StageHolder()

    async def task():
        bind_holder(holder)
        set_stage("mental_model.refresh.llm.attempt=1/3")
        async with _attempt_permits("memory"):
            await asyncio.sleep(3600)

    try:
        await asyncio.wait_for(task(), 0.2)
    except TimeoutError:
        pass
    stage = holder.stage
    print(json.dumps({
        "hindsight_api_version": importlib.metadata.version("hindsight-api-slim"),
        "stage_when_ceiling_fired": stage,
        "on_task_wall_timeout_pauses": not stage.endswith((".backoff", ".queued")),
    }, indent=2))


asyncio.run(main())
