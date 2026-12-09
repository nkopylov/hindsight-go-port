from common import agent, call, retain_rules, search

EXPECT = {
    "requests": ["That reply does not fit the required format: `search_web` can't be called on this turn"],
    "responses": ["expand"],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins.", query="Ilse garden crops", plan=[
        call("search_web", reason="scripted", query="pumpkin festival"),
        search("search_observations", "Ilse garden crops"),
        call("expand", reason="scripted", memory_ids=["f1", "f1", "f2"], depth="chunk"),
    ])
