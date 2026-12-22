"""What the reference's Bedrock library sends per model: internal/llm/bedrock/models.json.

Run: python -I tools/goldens/bedrock_models.py            # write the table
     python -I tools/goldens/bedrock_models.py --check    # regenerate, compare

Every Bedrock chat model of the library's packaged price list is called through the oracle function providers.call
with each reasoning effort and with three schemas, and the differences between the requests become the table. A
model the library sends to another Bedrock API is asked for with the converse/ prefix. A regional name is left out
when it behaves as the plain one. "" stands for a model that is not listed, "anthropic." for such a Claude and
"arn:" for an application inference profile.
"""

import json
import os
import pathlib
import sys
import urllib.parse

ROOT = pathlib.Path(__file__).resolve().parents[2]
OUT = ROOT / "internal" / "llm" / "bedrock" / "models.json"
sys.path.insert(0, str(ROOT / "tools" / "pyoracle"))
os.environ["LITELLM_LOCAL_MODEL_COST_MAP"] = "True"

import logging  # noqa: E402

import litellm  # noqa: E402
import oracle_fns  # noqa: E402, F401, I001
import ns_providers  # noqa: E402

P = "HINDSIGHT_API_LLM_"
REGIONS = ("global.", "us.", "eu.", "apac.", "jp.", "au.", "ca.", "us-gov.")
EFFORTS = ("", "none", "minimal", "low", "medium", "high", "xhigh", "max")
REJECTED = {"status": 400, "body": {"message": "output_config.format: Extra inputs are not permitted"}}
OK = {"body": {"output": {"message": {"role": "assistant", "content": [{"text": "{}"}]}}, "stopReason": "end_turn",
               "usage": {"inputTokens": 1, "outputTokens": 1, "totalTokens": 2}}}


def schema(properties, required):
    return {"kind": "structured", "schema": {"type": "object", "properties": properties, "required": required}}


WIDE = [f"p{n}" for n in range(70)]
SMALL = schema({"a": {"type": "string"}}, ["a"])
OPEN = schema({"a": {"type": "object"}}, ["a"])
NESTED = {"kind": "consolidation", "fact_ids": ["F1"]}
LARGE = schema({p: {"type": "string"} for p in WIDE}, WIDE)


def requests(model, effort="", **more):
    env = {P + "PROVIDER": "bedrock", P + "MODEL": model, P + "BASE_URL": "{url}", P + "LITELLM_PROMPT_CACHE": "true",
           "AWS_BEARER_TOKEN_BEDROCK": "t", "AWS_REGION": "us-east-1", **more.pop("env", {})}
    if effort:
        env[P + "REASONING_EFFORT"] = effort
    args = {"env": env, "messages": [{"role": "system", "content": "s"}, {"role": "user", "content": "u"}],
            "temperature": 0.1, "max_completion_tokens": 4000, "max_retries": 0, "replies": [OK], **more}
    out = ns_providers._call(args)
    return out["requests"], out["error"]


def tool_mode(body):
    config = body["toolConfig"]
    if "toolChoice" in config:
        return "forced" if "tool" in config["toolChoice"] else "auto"
    return "offered" if config["tools"][0]["toolSpec"]["description"] == "json_tool_call" else "asked"


def effort_row(model, effort):
    sent, error = requests(model, effort, format=SMALL, replies=[REJECTED, OK])
    if not sent:
        return {"error": error["message"].replace(model.removeprefix("converse/"), "{model}")}
    body = sent[0]["body"]
    row = {"temperature": True} if "temperature" in body["inferenceConfig"] else {}
    if fields := body.get("additionalModelRequestFields"):
        row["fields"] = fields
    if "additionalModelResponseFieldPaths" in body:
        row["usage"] = True
    if "outputConfig" in body:
        takes = ["outputConfig" in requests(model, effort, format=f)[0][0]["body"] for f in (OPEN, LARGE)]
        row["native"] = {(True, True): "always", (False, True): "closed", (False, False): "small"}[tuple(takes)]
    if len(sent) > 1 or "toolConfig" in body:
        row["tool"] = tool_mode(sent[-1]["body"])
    return row


def class_row(model):
    plain = requests(model, env={P + "EXTRA_BODY": '{"stop": ["x"]}'})[0][0]["body"]
    tool = requests(model, format=NESTED, strict=True, replies=[REJECTED, OK])[0][-1]["body"]["toolConfig"]["tools"][0]
    schema = tool["toolSpec"]["inputSchema"]["json"]
    return {
        "stop": "stopSequences" in plain["inferenceConfig"],
        "cache": len(plain["system"]) > 1,
        "closed": "additionalProperties" in schema,
        "defs": "$defs" in schema,
        "efforts": {effort: effort_row(model, effort) for effort in EFFORTS},
    }


def on_converse(model):
    sent, _ = requests(model)
    return model if sent and sent[0]["path"].endswith("/converse") else "converse/" + model


def alias(model):
    """The model a "latest" name stands for, None for a real name."""
    sent, _ = requests(model)
    if not sent:
        return None
    on_model_path = sent[0]["path"].startswith("/model/")
    target = urllib.parse.unquote(sent[0]["path"].split("/")[2]) if on_model_path else sent[0]["body"]["model"]
    return None if target == model else target


def cap(model):
    try:
        return litellm.get_max_tokens("bedrock/" + model) or 0
    except Exception:  # noqa: BLE001 - a model without a limit
        return 0


def base(model):
    return next((model[len(r):] for r in REGIONS if model.startswith(r)), model)


def table():
    names = sorted({k.split("/")[-1] for k, v in litellm.model_cost.items()
                    if v.get("litellm_provider") in ("bedrock", "bedrock_converse") and v.get("mode") == "chat"})
    aliases = {name: target for name in names if (target := alias(name))}
    rows = {name: (class_row(on_converse(name)), cap(name)) for name in names if name not in aliases}
    rows[""] = (class_row("other.model"), 0)
    rows["anthropic."] = (class_row("converse/anthropic.claude-opus-9"), 0)
    rows["arn:"] = (class_row("arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/x"), 0)
    classes, models = [], {}
    for name, (row, limit) in rows.items():
        if name != base(name) and rows.get(base(name)) == (row, limit):
            continue
        if row not in classes:
            classes.append(row)
        models[name] = [classes.index(row), limit]
    lines = ",\n".join("  " + json.dumps(c) for c in classes), ",\n".join(f"  {json.dumps(n)}: {json.dumps(m)}" for n, m in models.items())
    return '{\n"classes": [\n%s\n],\n"models": {\n%s\n},\n"aliases": %s\n}\n' % (*lines, json.dumps(aliases))


if __name__ == "__main__":
    logging.disable(logging.CRITICAL)
    text = table()
    if "--check" in sys.argv:
        sys.exit(0 if text == OUT.read_text() else "internal/llm/bedrock/models.json differs")
    OUT.write_text(text)
    print(text.count("\n"), "lines")
