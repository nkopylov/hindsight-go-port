"""Write the pydantic core schemas of BankTemplateManifest and BankTemplateConfig as JSON, in the
form of tools/bindgen/dump_binding.py (run from the repo root with PYTHONHASHSEED=0 $REF_PY -P -s)."""

import json
import os
import sys

sys.path.insert(0, os.path.join("tools", "bindgen"))

from dump_binding import conv  # noqa: E402

from hindsight_api.engine.bank_templates import (  # noqa: E402
    BankTemplateConfig,
    BankTemplateDirective,
    BankTemplateManifest,
    BankTemplateMentalModel,
)

defs = {}
models = {
    cls.__name__: conv(cls.__pydantic_core_schema__, defs)
    for cls in (BankTemplateManifest, BankTemplateConfig, BankTemplateMentalModel, BankTemplateDirective)
}
json.dump({"models": models, "definitions": dict(sorted(defs.items()))}, sys.stdout, indent=1, sort_keys=True, ensure_ascii=False)
sys.stdout.write("\n")
