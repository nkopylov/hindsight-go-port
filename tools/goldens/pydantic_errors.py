"""pydantic messages of the consolidation batch response model (plan phase 4, P4.18; DV4-9).

Run: python -I tools/goldens/pydantic_errors.py            # write the table
     python -I tools/goldens/pydantic_errors.py --check    # regenerate, compare byte for byte

Validates crafted replies against _build_fact_response_model in the production venv (.venv-ref) and
writes testdata/errors/pydantic_consolidation.json: pydantic's version, the message of every error
type the model raised (one message per type, else the script fails) and every location shape seen,
so a pydantic upgrade or a model change shows up as a diff. The Go table is
internal/prompts/consolidation/pydantic.go.
"""

import argparse
import json
import os
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
OUT = ROOT / "testdata" / "errors" / "pydantic_consolidation.json"

for key in list(os.environ):
    if key.startswith("HINDSIGHT_"):
        del os.environ[key]
os.environ["HINDSIGHT_API_EMBEDDINGS_PROVIDER"] = "openai"
os.environ["HINDSIGHT_API_RERANKER_PROVIDER"] = "flashrank"

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    raise

import logging  # noqa: E402

logging.disable(logging.CRITICAL)

import pydantic  # noqa: E402
from hindsight_api.engine.consolidation import consolidator  # noqa: E402

REPLIES = [
    [],
    "not json",
    None,
    1.5,
    {"facts": "x"},
    {"facts": None, "deletes": {}},
    {"deletes": [5]},
    {"deletes": [{}]},
    {"deletes": [{"id": 5}]},
    {"deletes": [{"observation_id": None, "merged_into": 1, "reason": []}]},
    {"facts": [{"fact_id": 1, "existing": "x", "new": "y", "same_as_fact": 2}], "deletes": [{"observation_id": "O1"}]},
    {"facts": [{"existing": [{"text": "no id"}, {"observation_id": 3}]}], "deletes": [{"id": "O1", "reason": False}]},
]


def table() -> dict:
    model = consolidator._build_fact_response_model(["F1", "F2"])
    messages: dict[str, str] = {}
    locs: set[str] = set()
    for reply in REPLIES:
        try:
            model.model_validate(reply)
        except pydantic.ValidationError as exc:
            for e in exc.errors():
                key = e["type"]
                if key == "model_type":
                    key = f"model_type:{e['msg'].rsplit(' ', 1)[-1]}"
                if messages.setdefault(key, e["msg"]) != e["msg"]:
                    raise SystemExit(f"two messages for {key}: {messages[key]!r}, {e['msg']!r}")
                locs.add(".".join("<i>" if isinstance(p, int) else p for p in e["loc"]) or "(top level)")
    return {
        "pydantic": pydantic.VERSION,
        "model": model.__name__,
        "messages": dict(sorted(messages.items())),
        "locations": sorted(locs),
    }


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("--check", action="store_true")
    args = p.parse_args()
    text = json.dumps(table(), ensure_ascii=False, indent=1) + "\n"
    if args.check:
        if not OUT.exists() or OUT.read_text(encoding="utf-8") != text:
            raise SystemExit(f"stale: {OUT.relative_to(ROOT)}")
        print(f"ok: {OUT.relative_to(ROOT)}")
        return
    OUT.write_text(text, encoding="utf-8")
    print(f"wrote {OUT.relative_to(ROOT)}")


if __name__ == "__main__":
    main()
