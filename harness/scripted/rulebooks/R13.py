import json

from common import agent, retain_rules, rule, text

EXPECT = {
    "steps": ["reflect_structured"],
    "responses": ["structured_output", "old tram depot"],
    "trace": [
        ["reflect_structured", "Generated structured output with 3 fields"],
    ],
}

STRUCTURED = {
    "summary": "Ilse grows pumpkins; Mats planted leeks.",
    "crops": [{"name": "pumpkins", "season": "autumn"}, {"name": "leeks", "season": "winter"}],
    "place": {"site": "community garden", "near": "old tram depot"},
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, text(json.dumps(STRUCTURED)), step="reflect_structured")
    agent(stubs, answer="Ilse grows pumpkins every autumn; Mats planted leeks in January.", query="Ilse garden crops")
