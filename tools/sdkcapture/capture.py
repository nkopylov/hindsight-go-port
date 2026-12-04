"""Sends Hermes-plugin-1.2.4-shaped calls through hindsight-client 1.3.0 to `hsrun capture` (plan P0.14).

Run in .venv-client (scripts/harness/setup-client.sh); hsrun capture starts it:

    .venv-client/bin/python -I tools/sdkcapture/capture.py --url http://127.0.0.1:PORT --calls calls.json

calls.json is a list of {"id", "call", "args"}. Before each call the script posts the id to
/_capture/next, so the capture server files the request(s) that follow under it. Answers of the
capture server are stubs; a client error after the request was sent is printed and ignored.

The call shapes copy plugin 1.2.4 (reference commit f14cc1eb5, hermes/__init__.py):
_build_retain_kwargs / _build_metadata / _make_turn_retain_job (retain), _recall_banks (recall),
_reflect, and the operations status / retry calls.
"""

import argparse
import asyncio
import json
import sys
import urllib.request

from hindsight_client import Hindsight

USER_AGENT = "hindsight-hermes/1.2.4"  # plugin _USER_AGENT
RETAIN_CONTEXT = "conversation between Hermes Agent and the User"  # plugin _RETAIN_CONTEXT_DEFAULT
OBSERVATION_SCOPES = "shared"  # plugin settings _DEFAULT_OBSERVATION_SCOPES
PLATFORM = "telegram"
RECALL = {"budget": "mid", "max_tokens": 4096, "types": ["observation", "world"]}  # familyclaw config.json


def content_of(args):
    c = args["content"]
    # plugin: json.dumps(<flat message array>, ensure_ascii=False)
    return c if isinstance(c, str) else json.dumps(c, ensure_ascii=False)


def turn_item(args, metadata, update_mode):
    item = {"content": content_of(args), "metadata": metadata, "timestamp": args["timestamp"], "context": RETAIN_CONTEXT}
    if update_mode is not None:
        item["update_mode"] = update_mode
    item["tags"] = [f"session:{args['session_id']}"]
    item["observation_scopes"] = OBSERVATION_SCOPES
    return item


async def retain_turn_append(c, a):
    # append mode drops the per-call metadata keys (_PER_CALL_METADATA)
    item = turn_item(a, {"session_id": a["session_id"], "platform": PLATFORM}, "append")
    return await c.aretain_batch(
        bank_id=a["bank"], items=[item], document_id=a["document_id"], retain_async=True, operation_id=a["operation_id"]
    )


async def retain_turn_replace(c, a):
    # server without append support: per-process document id, no update_mode
    md = {
        "retained_at": a["retained_at"],
        "message_count": a["message_count"],
        "turn_index": a["turn_index"],
        "session_id": a["session_id"],
        "platform": PLATFORM,
    }
    item = turn_item(a, md, None)
    return await c.aretain_batch(
        bank_id=a["bank"], items=[item], document_id=a["document_id"], retain_async=True, operation_id=a["operation_id"]
    )


async def recall(c, a):
    return await c.arecall(bank_id=a["bank"], query=a["query"], **RECALL)


async def reflect(c, a):
    return await c.areflect(bank_id=a["bank"], query=a["query"], budget="mid")


async def operation_status(c, a):
    return await c.operations.get_operation_status(bank_id=a["bank"], operation_id=a["operation_id"])


async def retry_operation(c, a):
    return await c.operations.retry_operation(bank_id=a["bank"], operation_id=a["operation_id"])


CALLS = {
    "retain-turn-append": retain_turn_append,
    "retain-turn-replace": retain_turn_replace,
    "recall": recall,
    "reflect": reflect,
    "operation-status": operation_status,
    "retry-operation": retry_operation,
}


def announce(url, call_id):
    req = urllib.request.Request(
        url + "/_capture/next",
        data=json.dumps({"id": call_id}).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=10) as r:
        r.read()


async def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--url", required=True)
    ap.add_argument("--calls", required=True)
    opts = ap.parse_args()
    with open(opts.calls, encoding="utf-8") as f:
        calls = json.load(f)
    client = Hindsight(base_url=opts.url, timeout=60.0, user_agent=USER_AGENT)
    try:
        for call in calls:
            fn = CALLS.get(call["call"])
            if fn is None:
                print(f"{call['id']}: unknown call {call['call']!r}", file=sys.stderr)
                return 2
            announce(opts.url, call["id"])
            try:
                await fn(client, call["args"])
            except Exception as e:  # the request is captured on arrival; stub answers may not parse
                print(f"{call['id']}: stub answer not accepted by the client ({type(e).__name__}); request captured")
    finally:
        await client.aclose()
    return 0


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
