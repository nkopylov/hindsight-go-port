"""Write the pydantic core schemas of the transfer archive models as JSON, in the form of
tools/bindgen/dump_binding.py (run from the repo root with PYTHONHASHSEED=0 $REF_PY -P -s).
The finite_utc validators are left out: internal/transfer applies them itself."""

import json
import os
import sys

sys.path.insert(0, os.path.join("tools", "bindgen"))

from dump_binding import conv  # noqa: E402

from hindsight_api.engine.transfer.schema import (  # noqa: E402
    TransferAttachment,
    TransferDocument,
    TransferManifest,
    TransferObservation,
    TransferPage,
)


def drop_finite_utc(node):
    if isinstance(node, list):
        return [drop_finite_utc(n) for n in node]
    if not isinstance(node, dict):
        return node
    if node.get("type") == "function-after" and node["function"]["name"].endswith("finite_utc"):
        return drop_finite_utc(node["schema"])
    return {k: drop_finite_utc(v) for k, v in node.items()}


defs = {}
models = {
    cls.__name__: conv(cls.__pydantic_core_schema__, defs)
    for cls in (TransferManifest, TransferDocument, TransferObservation, TransferPage, TransferAttachment)
}
out = drop_finite_utc({"models": models, "definitions": dict(sorted(defs.items()))})
json.dump(out, sys.stdout, indent=1, sort_keys=True, ensure_ascii=False)
sys.stdout.write("\n")
