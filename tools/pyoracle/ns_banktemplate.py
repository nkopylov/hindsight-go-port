"""banktemplate.* oracle functions (internal/banktemplate, plan P5.21).

banktemplate.parse  the parse half of POST /v1/default/banks/{bank_id}/import on a body (text):
                    json.loads, BankTemplateManifest.model_validate, validate_bank_template.
                    Returns {"detail": <400 text>} or {"manifest": {...}} with what the apply
                    step reads: version, the config updates, each mental model (trigger dumped),
                    each directive, and the dry-run response.
"""

import json

from oracle_fns import _arg, fn


def _dump(v):
    return json.loads(json.dumps(v))


@fn("banktemplate.parse")
def _parse(a):
    from pydantic import ValidationError

    from hindsight_api.engine.bank_templates import (
        BankTemplateImportResponse,
        BankTemplateManifest,
        validate_bank_template,
    )

    body = _arg(a, "body", str).encode("utf-8", "surrogatepass")
    try:
        raw = json.loads(body)
    except ValueError as e:
        return {"detail": str(e)}
    try:
        m = BankTemplateManifest.model_validate(raw)
    except ValidationError as e:
        errors = [f"{'.'.join(str(loc) for loc in err['loc'])}: {err['msg']}" for err in e.errors()]
        return {"detail": f"Template schema validation failed: {'; '.join(errors)}"}
    errors = validate_bank_template(m)
    if errors:
        return {"detail": f"Template validation failed: {'; '.join(errors)}"}
    dry = BankTemplateImportResponse(
        bank_id="b",
        config_applied=m.bank is not None,
        mental_models_created=[x.id for x in (m.mental_models or [])],
        directives_created=[d.name for d in (m.directives or [])],
        dry_run=True,
    )
    return {
        "manifest": {
            "version": m.version,
            "config_updates": _dump(m.bank.get_config_updates()) if m.bank else None,
            "mental_models": None
            if m.mental_models is None
            else [
                {
                    "id": x.id,
                    "name": x.name,
                    "source_query": x.source_query,
                    "tags": x.tags,
                    "max_tokens": x.max_tokens,
                    "trigger": _dump(x.trigger.model_dump()),
                }
                for x in m.mental_models
            ],
            "directives": None if m.directives is None else [_dump(d.model_dump()) for d in m.directives],
            "dry_run": dry.model_dump(mode="json"),
        }
    }


def seeds():
    manifest = {
        "version": "1",
        "bank": {"retain_chunk_size": 900, "retain_mission": "Track the family"},
        "mental_models": [{"id": "team", "name": "Team", "source_query": "Who is on the team?", "tags": ["ops"]}],
        "directives": [{"name": "Tone", "content": "Be brief."}],
    }
    return [
        ("banktemplate.parse", {"body": json.dumps(manifest)}, "ok"),
        ("banktemplate.parse", {"body": '{"version": "1"}'}, "ok"),
        ("banktemplate.parse", {"body": '{"version": "2"}'}, "ok"),
        ("banktemplate.parse", {"body": "{"}, "ok"),
    ]
