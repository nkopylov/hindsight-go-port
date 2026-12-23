"""Runs transfer tasks and submissions of the original on the test's database, one JSON request per input line."""

import asyncio
import io
import json
import sys


async def main() -> None:
    from hindsight_api.engine.memory_engine import MemoryEngine, _current_schema
    from hindsight_api.engine.transfer import TransferScope
    from hindsight_api.models import RequestContext

    engine = MemoryEngine(run_migrations=False)
    await engine.initialize()
    print("REPLY ready", flush=True)
    while line := await asyncio.to_thread(sys.stdin.readline):
        r = json.loads(line)
        _current_schema.set(r["schema"])
        try:
            if "task" in r:
                await getattr(engine, "_handle_" + r["task"]["type"])(r["task"])
            else:
                archive = io.BytesIO(open(r["archive"], "rb").read())
                context = RequestContext(internal=True)
                if r["submit"] == "import_documents":
                    await engine.import_documents_async(r["bank_id"], archive, context, "skip")
                else:
                    await engine.submit_bank_import_async(
                        r["bank_id"], archive, context, target_bank_id=r["target"], scope=TransferScope()
                    )
            reply = {}
        except Exception as e:
            reply = {"error": str(e), "value_error": isinstance(e, ValueError)}
        print("REPLY " + json.dumps(reply), flush=True)


asyncio.run(main())
