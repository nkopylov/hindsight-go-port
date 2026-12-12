from common import agent, retain_rules

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect"],
    "requests": ["Call `search_observations` now", "Call `done` now"],
    "absent": ["Call `recall` now", "Call `search_mental_models` now"],
    "scopes": ["reflect_tool_call", "reflect"],
    "trace": [
        ["reflect", "iterations=2"],
        ["reflect_closing", "tools=[search_observations((query='Ilse garden crops', max_tokens=5000))="],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins in the garden behind the old tram depot.", query="Ilse garden crops")
