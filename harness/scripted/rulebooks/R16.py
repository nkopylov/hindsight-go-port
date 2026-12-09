from common import is_forced, retain_rules, rule, search

EXPECT = {
    "responses": ['"status": 500', "Reflect tool 'search_observations' failed on iteration 1"],
    "trace": [
        ["reflect", "Reflect tool 'search_observations' failed on iteration 1"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, lambda r: search(r.tools[0], "Ilse garden crops")(r), when=is_forced)
