from common import is_forced, retain_rules, rule, search, text

EXPECT = {
    "steps": ["reflect_answer"],
    "requests": ["Call `search_observations` now"],
    "absent": ["Call `recall` now", "Call `done` now"],
    "trace": [
        ["reflect_answer", "Context budget exceeded on iteration 2"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, text("Ilse grows pumpkins behind the old tram depot."), step="reflect_answer")
    rule(stubs, lambda r: search(r.tools[0], "Ilse garden crops")(r), when=is_forced)
