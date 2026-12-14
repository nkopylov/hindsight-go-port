import json

from common import agent, block_saying, is_correction, ops, retain_rules, rule, text

MM_QUERY = "What happens at the observatory?"
# The second paragraph is quoted with Python's repr in the correction turn: both quotes, a no-break space, a
# zero-width space, a combining accent and an emoji inside its first 80 characters.
PAGE = (
    "Ines keeps the observatory's log.\n\n"
    "Sign: \"don't touch the dome\" — café ​\U0001f52d, and nobody has touched it since that winter.\n\n"
    "# Visitors\n\nSchools visit on Fridays."
)


def replace(needle, new, **extra):
    return lambda r: {"op": "replace_block", **block_saying(r, needle), "text": new, **extra}


def mistyped(needle, new):
    def build(r):
        ids = block_saying(r, needle)
        return {"op": "replace_block", **ids, "block_id": ids["block_id"][:-1], "text": new}

    return build


def section(heading, *blocks, **extra):
    return {"op": "add_section", "heading": heading, "blocks": list(blocks), **extra}


EXPECT = {
    "steps": ["reflect", "mental_model_delta"],
    "requests": [
        "section_id: Field required",
        "Extra inputs are not permitted",
        "Input should be less than or equal to 6",
        "does not match any of the expected tags",
        "beside operations; every operation",
        "Some operations in that reply refer to a section or block",
        "That reply could not be used: every operation refers to a section or block",
        "don\\'t touch the dome\" \u2014 cafe\u0301\\xa0\\u200b\U0001f52d",
        "A section this reply adds has no id yet",
    ],
    "responses": ["delta_ops_failed", "refresh_failed_delta_not_applied"],
}


def install(stubs):
    retain_rules(stubs)

    def edit(marker, first, second):
        rule(stubs, second, step="mental_model_delta", contains=[marker], when=is_correction)
        rule(stubs, first, step="mental_model_delta", contains=[marker])

    edit(
        "telescope mirror",
        ops(
            {"op": "append_block", "text": "The mirror was polished."},
            replace("Schools visit", "Schools visit on Thursdays.", reason="moved"),
            section("Mirror", "Polished.", level=9),
            {"op": "append_row", "section_id": "visitors", "text": "x"},
            section("Dome", {"id": "b00000000", "text": "The dome is green."}),
        ),
        ops(section("Mirror", "It was polished in winter.")),
    )
    edit(
        "night train",
        text(json.dumps({"operations": [section("Travel", "Night train.")], "heading": "Travel", "blocks": []})),
        ops(section("Travel", "The astronomers came by sleeper.")),
    )
    edit(
        "brass compass",
        ops(mistyped("touch the dome", "The dome may be touched."), section("Finds", "A compass was found.")),
        ops(replace("touch the dome", "The dome may be touched."), section("Finds", "A compass was found.")),
    )
    edit(
        "lost umbrella",
        ops(section("Umbrellas", "One umbrella.", after_section_id="Cloakroom"), {"op": "remove_section", "section_id": "attic"}),
        ops(section("Umbrellas", "One umbrella is waiting.")),
    )
    edit(
        "frozen hinge",
        ops({"op": "rename_section", "section_id": "visitors"}),
        ops({"op": "rename_section", "section_id": "visitors", "title": "Guests"}),
    )
    agent(stubs, answer=PAGE, query="observatory", contains=[MM_QUERY])
