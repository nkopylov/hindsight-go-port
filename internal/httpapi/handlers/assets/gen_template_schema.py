"""Write the body of GET /v1/bank-template-schema as the reference serves it (run with $REF_PY -I)."""

import json
import sys

from hindsight_api.api.http import BankTemplateManifest

body = json.dumps(
    BankTemplateManifest.model_json_schema(),
    ensure_ascii=False,
    allow_nan=False,
    indent=None,
    separators=(",", ":"),
)
sys.stdout.buffer.write(body.encode("utf-8"))
