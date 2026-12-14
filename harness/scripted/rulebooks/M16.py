from common import agent, fail, retain_rules, rule, search

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect"],
    "responses": [
        "Runa repairs clocks.",
        "Aslak carves spoons.",
        "unexpected_error",
        "stub: the key is not allowed",
        "wall-clock limit for 'refresh_mental_model'",
        "attempt=1/4) and was cancelled",
        "attempt=1/4.backoff) and was cancelled",
        ".queued) and was cancelled",
    ],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, fail(400, "stub: the key is not allowed"), contains=["tide tables, refused?"])
    agent(stubs, answer="Runa repairs clocks.", query="Runa clocks", contains=["What does Runa repair?"])
    agent(stubs, answer="Aslak carves spoons.", query="Aslak carving", contains=["What does Aslak carve?"])
    agent(stubs, answer="Tora keeps the tide tables.", query="Tora tides", contains=["Who keeps the tide tables?"])
    rule(stubs, lambda r: search(r.tools[0], "attic bees in winter")(r), contains=["Which bees stay in winter?"])
    agent(stubs, answer="Bees live in the attic.", query="attic bees", contains=["Which bees live in the attic"])
