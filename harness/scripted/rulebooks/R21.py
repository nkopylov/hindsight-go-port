from common import agent, retain_rules

EXPECT = {
    "requests": ['"freshness": "slightly_stale"'],
    "absent": ["### Existing observations"],
    "trace": [
        ["reflect", "/131c, recall((query_length=17,"],
    ],
}


def install(stubs):
    retain_rules(stubs, consolidate=False)
    agent(stubs, answer="Ilse grows pumpkins.", query="Ilse garden crops")
