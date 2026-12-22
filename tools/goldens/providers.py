"""Goldens of the providers checked through their environment: testdata/llm/providers/*.json.

Run: python -I tools/goldens/providers.py            # write the goldens
     python -I tools/goldens/providers.py --check    # regenerate, compare byte for byte

Each file is {"args": ..., "want": ...}: the arguments and the report of the oracle function providers.call
(tools/pyoracle/ns_providers.py), which runs the reference provider on its own HTTP client against a scripted
server. File names start with the provider's. "turn" names the testdata/llm/callwithtools file whose input is the
tool turn.
"""

import json
import os
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
OUT = ROOT / "testdata" / "llm" / "providers"
TOOLS = ROOT / "testdata" / "llm" / "callwithtools"

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("provider goldens: hindsight_api is not importable; create .venv-ref first")

sys.path.insert(0, str(ROOT / "tools" / "pyoracle"))

import logging  # noqa: E402

from oracle_fns import REGISTRY  # noqa: E402, I001
import ns_gemini  # noqa: E402

P = "HINDSIGHT_API_LLM_"
MESSAGES = [{"role": "system", "content": "You extract facts."}, {"role": "user", "content": "Anna moved to Munich. Вчера шёл дождь."}]
CALL = {"messages": MESSAGES, "max_retries": 2}
RETAIN = {**CALL, "format": {"kind": "retain"}, "scope": "retain_extract_facts", "temperature": 0.1, "max_completion_tokens": 64000}
FACTS = '{"facts": []}'
TOOL_TURNS = ("R01-021", "R08-021", "R08-036")


def turns(prefix, env, answer, **more):
    """Reflect's tool turns: the first (one function forced), a middle one and the closing one."""
    for stem in TOOL_TURNS:
        g = json.loads((TOOLS / f"{stem}.json").read_text(encoding="utf-8"))
        texts = [r["choices"][0]["message"]["content"] for r in g["replies"]]
        yield f"{prefix}-{stem}", {"env": env, "turn": f"{stem}.json", "max_retries": 1, "replies": [answer(t) for t in texts], **more}


def failures(name, env, ok, error):
    """What every provider is asked about HTTP errors; error(code, message) is its error body."""
    call = {**CALL, "env": env}

    def fail(code, message="it's down", **headers):
        return {"status": code, "body": error(code, message), **({"headers": headers} if headers else {})}

    yield f"{name}-error-400", {**call, "replies": [fail(400), ok]}
    yield f"{name}-error-401", {**call, "replies": [fail(401), ok]}
    yield f"{name}-error-403", {**call, "replies": [fail(403), ok]}
    yield f"{name}-error-404", {**call, "replies": [fail(404), ok]}
    yield f"{name}-error-429-then-ok", {**call, "replies": [fail(429), fail(503), ok]}
    yield f"{name}-error-429-far-reset", {**call, "replies": [fail(429, **{"Retry-After": "7200"}), ok]}
    yield f"{name}-error-500-exhausted", {**call, "max_backoff": 1.5, "replies": [fail(500)]}
    yield f"{name}-error-502-html", {**call, "max_retries": 0, "replies": [
        {"status": 502, "body": "<html>Bad Gateway</html>", "headers": {"Content-Type": "text/html"}}]}
    yield f"{name}-error-disconnect", {**call, "replies": [{"fail": "disconnect"}, ok]}
    yield f"{name}-error-disconnect-exhausted", {**call, "max_retries": 1, "replies": [{"fail": "disconnect"}]}
    yield f"{name}-error-timeout", {**call, "replies": [{"fail": "timeout"}, ok]}
    yield f"{name}-verify", {"env": env, "verify": True, "replies": [ok]}
    yield f"{name}-verify-auth", {"env": env, "verify": True, "replies": [fail(401, "bad key")]}


def structured(name, env, answer):
    """The structured calls of every operation, soft and strict, and unusable JSON."""
    facts = answer(FACTS)
    yield f"{name}-text", {**CALL, "env": env, "scope": "reflect", "max_completion_tokens": 4096, "temperature": 0.3, "replies": [answer("ok")]}
    yield f"{name}-retain-soft", {**RETAIN, "env": env, "strict": False, "replies": [facts]}
    yield f"{name}-retain-strict", {**RETAIN, "env": env, "strict": True, "replies": [facts]}
    yield f"{name}-no-system", {**RETAIN, "env": env, "messages": MESSAGES[1:], "strict": False, "replies": [facts]}
    yield f"{name}-consolidation", {**CALL, "env": env, "format": {"kind": "consolidation", "fact_ids": ["F1", "F2"]}, "scope": "consolidation",
                                    "strict": True, "replies": [facts]}
    yield f"{name}-delta", {**CALL, "env": env, "format": {"kind": "delta"}, "scope": "mental_model_delta_ops",
                            "replies": [answer('{"operations": []}')]}
    yield f"{name}-bad-json", {**RETAIN, "env": env, "replies": [answer("not json"), answer('```json\n{"facts": [],}\n```')]}
    yield f"{name}-bad-json-exhausted", {**RETAIN, "env": env, "max_retries": 1, "replies": [answer("no facts found")]}


# A 1x1 PNG and the start of a PDF, as retain hands attachments to a provider.
PNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
PDF = "JVBERi0xLjQK"


def image(media="image/png", data=PNG):
    return {"type": "image_url", "image_url": {"url": f"data:{media};base64,{data}"}}


def document(media="application/pdf", data=PDF, **more):
    return {"type": "file", "file": {"file_data": f"data:{media};base64,{data}", **more}}


def text(value):
    return {"type": "text", "text": value}


def parts(*content):
    return [MESSAGES[0], {"role": "user", "content": list(content)}]


def attachments(name, env, answer, **more):
    """A retain of a chunk that carries attachments: soft and strict, images only, a document and a re-ask."""
    retain = {**RETAIN, "env": env, "replies": [answer(FACTS)], **more}
    mixed = parts(text("Anna sent this:\n\n"), image(), text("\n\nand Вчера шёл дождь."))
    yield f"{name}-image-soft", {**retain, "messages": mixed, "strict": False}
    yield f"{name}-image-strict", {**retain, "messages": mixed, "strict": True}
    yield f"{name}-image-only", {**retain, "messages": parts(image()), "strict": False}
    yield f"{name}-image-json-word", {**retain, "messages": parts(text("a json file"), image()), "strict": False}
    yield f"{name}-image-no-system", {**retain, "messages": mixed[1:], "strict": False}
    yield f"{name}-image-text", {**CALL, "env": env, "messages": parts(image("image/x-odd+xml"), text("look")), "replies": [answer("ok")], **more}
    yield f"{name}-image-url", {**CALL, "env": env, "max_retries": 0, "replies": [answer("ok")], **more,
                                "messages": parts(text("look"), {"type": "image_url", "image_url": {"url": "not-a-data-uri"}})}
    yield f"{name}-document", {**retain, "messages": parts(text("see"), document(), document("text/plain", "aGk=", filename="note é.txt")), "strict": False}
    reask = [*mixed, {"role": "assistant", "content": "[]"}, {"role": "user", "content": "Again."}]
    yield f"{name}-image-reask", {**retain, "messages": reask, "strict": False}


def openai_error(code, message):
    return {"error": {"message": message, "type": "server_error", "code": None}}


def responses():
    name = "openai-responses"
    env = {P + "PROVIDER": name, P + "API_KEY": "test-key", P + "BASE_URL": "{url}/v1"}
    usage = {"input_tokens": 90, "output_tokens": 36, "total_tokens": 126, "input_tokens_details": {"cached_tokens": 64},
             "output_tokens_details": {"reasoning_tokens": 25}}

    def message(text, **more):
        return {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": text, "annotations": []}], **more}

    def answer(*items, status="completed", **more):
        output = [message(i) if isinstance(i, str) else i for i in items]
        return {"body": {"id": "resp_1", "object": "response", "status": status, "output": output, "usage": usage, **more}}

    ok, facts = answer({"type": "reasoning", "id": "rs_1", "summary": []}, "ok"), answer(FACTS)
    yield from structured(name, env, answer)
    yield from turns(f"{name}-tools", env, answer)
    yield from turns(f"{name}-tools-soft", env, answer, strict=False)
    yield from failures(name, env, ok, openai_error)
    call = {**CALL, "env": env}
    yield f"{name}-commentary", {**call, "replies": [answer(message("Let me think.", phase="commentary"), message("the answer", phase="final_answer"),
                                                             message("more", phase="commentary"))]}
    yield f"{name}-two-messages", {**call, "replies": [answer("first", "second")]}
    yield f"{name}-empty", {**call, "replies": [answer()]}
    yield f"{name}-truncated", {**call, "replies": [answer("the ans", status="incomplete", incomplete_details={"reason": "max_output_tokens"})]}
    yield f"{name}-content-filter", {**call, "replies": [answer(status="incomplete", incomplete_details={"reason": "content_filter"})]}
    yield f"{name}-refusal", {**call, "replies": [answer({"type": "message", "role": "assistant", "content": [{"type": "refusal", "refusal": "no"}]})]}
    plain = {**env, P + "MODEL": "gpt-4.1-mini"}
    yield f"{name}-plain-model", {**RETAIN, "env": plain, "strict": True, "replies": [facts]}
    yield f"{name}-settings", {**RETAIN, "env": {
        **env, P + "BASE_URL": "{url}/openai/v1?api-version=2026-01-01", P + "MODEL": "gpt-6-sol", P + "REASONING_EFFORT": "low", P + "OPENAI_SERVICE_TIER": "flex",
        P + "CACHE_AFFINITY": "openai_prompt_cache_key", P + "DEFAULT_HEADERS": '{"X-Team": "memory"}',
        P + "EXTRA_BODY": '{"text": {"verbosity": "low"}, "reasoning": {"summary": "auto"}, "max_output_tokens": 9}',
    }, "strict": True, "replies": [facts]}
    yield f"{name}-no-key", {"env": {P + "PROVIDER": name}, "messages": MESSAGES, "replies": [ok]}
    yield from attachments(name, env, answer)


def fireworks():
    name = "fireworks"
    env = {P + "PROVIDER": name, P + "API_KEY": "test-key", P + "BASE_URL": "{url}/inference/v1"}

    def answer(text, finish="stop"):
        return {"body": {"choices": [{"index": 0, "message": {"role": "assistant", "content": text}, "finish_reason": finish}],
                         "usage": {"prompt_tokens": 90, "completion_tokens": 36, "total_tokens": 126, "prompt_tokens_details": {"cached_tokens": 64}}}}

    ok = answer("ok")
    yield from structured(name, env, answer)
    yield from turns(f"{name}-tools", env, answer)
    yield from failures(name, env, ok, openai_error)
    yield f"{name}-truncated", {**CALL, "env": env, "replies": [answer("the ans", "length")]}
    yield f"{name}-settings", {**RETAIN, "env": {**env, P + "MODEL": "accounts/fireworks/models/gpt-oss-120b", P + "REASONING_EFFORT": "low",
                                                 P + "DEFAULT_HEADERS": '{"X-Team": "memory"}', P + "EXTRA_BODY": '{"top_k": 5}'},
                               "strict": True, "replies": [answer(FACTS)]}
    yield f"{name}-no-key", {"env": {P + "PROVIDER": name}, "messages": MESSAGES, "replies": [ok]}
    yield from attachments(name, env, answer)


def google_error(code, message):
    return {"error": {"code": code, "message": message, "status": "UNAVAILABLE"}}


def vertexai():
    name = "vertexai"
    key = {"type": "service_account", "project_id": "key-project", "private_key_id": "key-1", "private_key": "{private_key}",
           "client_email": "svc@key-project.example", "client_id": "1", "token_uri": "{url}/token"}
    env = {P + "PROVIDER": name, P + "VERTEXAI_PROJECT_ID": "my-project", P + "VERTEXAI_SERVICE_ACCOUNT_KEY": "{dir}/key.json",
           "GOOGLE_VERTEX_BASE_URL": "{url}"}
    files = {"files": {"key.json": key}, "tokens": [{"access_token": "token-1", "expires_in": 3600, "token_type": "Bearer"}]}

    def answer(text, finish="STOP", usage=None):
        return {"body": ns_gemini.reply(text, finish, usage)}

    def with_files(items):
        for case, args in items:
            yield case, {**files, **args}

    ok, facts = answer("ok"), answer(FACTS)
    yield from with_files(structured(name, env, answer))
    yield from with_files(turns(f"{name}-tools", env, answer))
    yield from with_files(failures(name, env, ok, google_error))
    call = {**CALL, **files, "env": env}
    yield f"{name}-truncated", {**call, **RETAIN, "replies": [answer('{"facts": [{"what": "Anna', "MAX_TOKENS")]}
    yield f"{name}-blocked", {**call, "replies": [{"body": {"promptFeedback": {"blockReason": "PROHIBITED_CONTENT"}}}]}
    yield f"{name}-settings", {**call, "temperature": 0.2, "env": {
        **env, P + "VERTEXAI_REGION": "europe-west4", P + "MODEL": "gemini-3.8-flash", P + "GEMINI_SERVICE_TIER": "flex",
        P + "GEMINI_SAFETY_SETTINGS": '[{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_NONE"}]',
        P + "EXTRA_BODY": '{"top_p": 0.9, "thinking_config": {"thinking_budget": 0}}', "GOOGLE_GENAI_API_VERSION": "v1",
    }, "replies": [ok]}
    for n, model in enumerate(("meta/llama-4", "publishers/google/models/gemini-3.8-flash", "projects/p/locations/l/endpoints/1", "models/x")):
        yield f"{name}-model-{n + 1}", {**call, "env": {**env, P + "MODEL": model}, "replies": [ok]}
    short = [{"access_token": f"token-{n}", "expires_in": 1, "token_type": "Bearer"} for n in (1, 2, 3)]
    yield f"{name}-token-refresh", {**call, "tokens": short, "replies": [{"status": 503, "body": google_error(503, "busy")}, ok]}
    yield f"{name}-token-refused", {**call, "tokens": [{"status": 400, "body": {"error": "invalid_grant", "error_description": "Invalid JWT Signature."}}],
                                    "replies": [ok]}
    yield f"{name}-token-retried", {**call, "tokens": [{"status": 503, "body": {"error": "busy"}}, *short], "replies": [ok]}
    yield f"{name}-token-exhausted", {**call, "tokens": [{"status": 500, "body": {"error": "down", "error_description": "it's"}}], "replies": [ok]}
    adc = {k: v for k, v in env.items() if k != P + "VERTEXAI_SERVICE_ACCOUNT_KEY"}
    yield f"{name}-adc-service-account", {**call, "env": {**adc, "GOOGLE_APPLICATION_CREDENTIALS": "{dir}/key.json"}, "replies": [ok]}
    user = {"type": "authorized_user", "client_id": "c", "client_secret": "s", "refresh_token": "r", "token_uri": "{url}/token",
            "quota_project_id": "billing-project"}
    yield f"{name}-adc-user", {**call, "files": {"user.json": user}, "env": {**adc, "GOOGLE_APPLICATION_CREDENTIALS": "{dir}/user.json"},
                               "replies": [ok]}
    yield f"{name}-adc-quota-project", {**call, "env": {**adc, "GOOGLE_APPLICATION_CREDENTIALS": "{dir}/key.json",
                                                        "GOOGLE_CLOUD_QUOTA_PROJECT": "env-project"}, "replies": [ok]}
    yield f"{name}-metadata", {**call, "tokens": short, "env": {**adc, "HOME": "{dir}", "GCE_METADATA_HOST": "{host}", "GCE_METADATA_IP": "{host}"},
                               "replies": [{"status": 503, "body": google_error(503, "busy")}, ok]}
    yield f"{name}-no-project", {"env": {P + "PROVIDER": name}, "messages": MESSAGES, "replies": [ok]}
    yield from with_files(attachments(name, env, answer))


def bedrock():
    name = "bedrock"
    env = {P + "PROVIDER": name, P + "BASE_URL": "{url}", "AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "secret", "AWS_REGION": "eu-central-1"}
    usage = {"inputTokens": 26, "outputTokens": 36, "totalTokens": 126, "cacheReadInputTokens": 64, "cacheWriteInputTokens": 0}

    def converse(*blocks, stop="end_turn", **more):
        return {"body": {"output": {"message": {"role": "assistant", "content": list(blocks)}}, "stopReason": stop, "usage": usage, **more}}

    def answer(text):
        return converse({"text": text})

    def tool(tool_name, value):
        return {"toolUse": {"toolUseId": "tooluse_1", "name": tool_name, "input": value}}

    def error(code, message):
        return {"message": message}

    sonnet = {**env, P + "MODEL": "eu.anthropic.claude-sonnet-4-6"}
    ok, facts = answer("ok"), answer(FACTS)
    yield from structured(name, env, answer)
    yield from structured(f"{name}-claude", sonnet, answer)
    yield from turns(f"{name}-tools", env, answer)
    yield from turns(f"{name}-claude-tools", sonnet, answer)
    yield f"{name}-claude-tools-wrapped", {"env": sonnet, "turn": f"{TOOL_TURNS[0]}.json", "max_retries": 1, "replies": [
        answer('{"call": {"name": "search_observations", "arguments": {"query": "Ilse garden crops", "max_tokens": null, "reason": "r"}}}')]}
    yield from failures(name, env, ok, error)
    call = {**CALL, "env": env}
    yield f"{name}-answer-tool", {**RETAIN, "env": env, "replies": [converse(tool("json_tool_call", {"facts": []}), stop="tool_use")]}
    yield f"{name}-answer-tool-wrapped", {**RETAIN, "env": env, "replies": [converse(tool("json_tool_call", {"properties": {"facts": []}}), stop="tool_use")]}
    yield f"{name}-truncated", {**call, "replies": [converse({"text": "the ans"}, stop="max_tokens")]}
    yield f"{name}-guardrail", {**call, "replies": [converse(stop="guardrail_intervened")]}
    yield f"{name}-refusal", {**call, "env": sonnet, "replies": [converse(stop="refusal")]}
    yield f"{name}-reasoning-text", {**call, "replies": [converse({"reasoningContent": {"reasoningText": {"text": "Let me think."}}}, {"text": "ok"})]}
    yield f"{name}-throttled", {**call, "replies": [{"status": 400, "body": {"message": "ThrottlingException: slow down"}}, ok]}
    yield f"{name}-too-long", {**call, "replies": [{"status": 400, "body": {"message": "Input is too long for requested model."}}]}
    yield f"{name}-native-refused", {**RETAIN, "env": sonnet, "replies": [
        {"status": 400, "body": {"message": "output_config.format: Extra inputs are not permitted"}}, facts]}
    models = ("anthropic.claude-haiku-4-5-20251001-v1:0", "anthropic.claude-opus-4-8", "us.amazon.nova-2-lite-v1:0", "openai.gpt-oss-120b-1:0",
              "deepseek.v3-v1:0", "meta.llama3-1-8b-instruct-v1:0", "amazon.nova-pro-v1:0", "converse/anthropic.claude-opus-9",
              "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc", "us-east-1/qwen.qwen3-32b-v1:0")
    for n, model in enumerate(models):
        for effort in ("none", "high"):
            yield f"{name}-model-{n + 1}-{effort}", {**RETAIN, "env": {**env, P + "MODEL": model, P + "REASONING_EFFORT": effort}, "strict": True,
                                                                "max_completion_tokens": 8000, "replies": [
                converse({"text": FACTS}, additionalModelResponseFields={"usage": {"output_tokens_details": {"thinking_tokens": 25}}})]}
    yield f"{name}-settings", {**RETAIN, "env": {
        **sonnet, P + "BEDROCK_SERVICE_TIER": "flex", P + "STRUCTURED_OUTPUT_IN_PROMPT": "true", P + "DEFAULT_HEADERS": '{"X-Team": "memory"}',
        P + "EXTRA_BODY": '{"top_p": 0.9, "stop": "END", "guardrailConfig": {"guardrailIdentifier": "g", "guardrailVersion": "1"}, "anthropic_beta": ["x"]}',
    }, "replies": [facts]}
    yield f"{name}-no-cache", {**call, "env": {**sonnet, P + "LITELLM_PROMPT_CACHE": "false"}, "replies": [ok]}
    yield f"{name}-api-key", {**call, "env": {**env, P + "API_KEY": "test-key"}, "replies": [ok]}
    yield f"{name}-bearer", {**call, "env": {**env, "AWS_BEARER_TOKEN_BEDROCK": "test-token"}, "replies": [ok]}
    yield f"{name}-session-token", {**call, "env": {**env, "AWS_SESSION_TOKEN": "session", "AWS_REGION_NAME": "ap-south-1"}, "replies": [ok]}
    yield from attachments(name, env, answer)
    yield from attachments(f"{name}-claude", sonnet, answer)
    files = {
        "jpeg": image("image/jpeg"), "bmp": image("image/bmp"), "svg": image("image/svg+xml"), "mp4": image("video/mp4"), "3gp": image("video/3gp"),
        "image-pdf": image("application/pdf", PDF), "file-png": document("image/png", PNG), "zip": document("application/zip", "UEsDBA=="),
        "long": document("application/pdf", "JVBERi0x" * 9000),
        **{m.replace("/", "-"): document(m, "aGk=") for m in (
            "text/html", "text/csv", "text/markdown", "text/x-markdown", "text/xml", "application/msword", "application/vnd.ms-excel", "application/json",
            "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
            "application/octet-stream", "Application/PDF", "application/x-pdf", "application/csv")},
    }
    for case, part in files.items():
        yield f"{name}-media-{case.rpartition('.')[2]}", {**call, "max_retries": 1, "messages": parts(text("see"), part), "replies": [ok]}


def chat():
    """The providers the other goldens cover elsewhere: only their attachments."""
    def openai(text):
        return {"body": {"choices": [{"index": 0, "message": {"role": "assistant", "content": text}, "finish_reason": "stop"}],
                         "usage": {"prompt_tokens": 90, "completion_tokens": 36, "total_tokens": 126}}}

    for name in ("openai", "openrouter", "lmstudio"):
        yield from attachments(name, {P + "PROVIDER": name, P + "API_KEY": "test-key", P + "BASE_URL": "{url}/v1", P + "MODEL": "m"}, openai)

    def ollama(text):
        return {"body": {"message": {"role": "assistant", "content": text}, "done": True, "done_reason": "stop", "prompt_eval_count": 9, "eval_count": 3}}

    env = {P + "PROVIDER": "ollama", P + "BASE_URL": "{url}/v1", P + "MODEL": "m"}
    yield from attachments("ollama", {**env, P + "OLLAMA_NUM_CTX": "8192"}, ollama)
    yield "ollama-named-document", {**RETAIN, "env": env, "messages": parts(text("see"), document(filename="it's.pdf")), "replies": [ollama(FACTS)]}

    def anthropic(text):
        return {"body": {"id": "msg_1", "type": "message", "role": "assistant", "model": "m", "content": [{"type": "text", "text": text}],
                         "stop_reason": "end_turn", "usage": {"input_tokens": 90, "output_tokens": 36}}}

    yield from attachments("anthropic", {P + "PROVIDER": "anthropic", P + "API_KEY": "test-key", P + "BASE_URL": "{url}", P + "MODEL": "m"}, anthropic)


def cases():
    yield from responses()
    yield from fireworks()
    yield from vertexai()
    yield from bedrock()
    yield from chat()


def main():
    logging.disable(logging.CRITICAL)
    check = sys.argv[1:] == ["--check"]
    want = {}
    for name, args in cases():
        call = {k: v for k, v in args.items() if k != "turn"}
        if "turn" in args:
            call["tools"] = json.loads((TOOLS / args["turn"]).read_text(encoding="utf-8"))["input"]
        report = REGISTRY["providers.call"](json.loads(json.dumps(call)))
        if report["error"]:
            # LiteLLM puts its own traceback, with the paths of this machine, in some messages.
            report["error"]["message"] = report["error"]["message"].partition("\nTraceback (most recent call last)")[0]
        want[f"{name}.json"] = json.dumps({"args": args, "want": report}, ensure_ascii=False, indent=1) + "\n"
    if not check:
        OUT.mkdir(parents=True, exist_ok=True)
        for old in OUT.glob("*.json"):
            old.unlink()
        for name, text in want.items():
            (OUT / name).write_text(text, encoding="utf-8")
        print(f"{len(want)} goldens in {OUT.relative_to(ROOT)}")
        return 0
    have = {p.name: p.read_text(encoding="utf-8") for p in OUT.glob("*.json")}
    bad = sorted(n for n in want.keys() | have.keys() if want.get(n) != have.get(n))
    for n in bad:
        print(f"differs: {n}")
    print(f"{len(want)} goldens, {len(bad)} differ")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
