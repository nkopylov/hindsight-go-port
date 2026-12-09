from common import agent, retain_rules

QUERY = "What does Ilse grow in her garden?"
MM_QUERY = "What grows in the community garden?"

EXPECT = {
    "steps": ["reflect"],
    "requests": ["Call `search_mental_models` now", "These pages are fresh."],
    "responses": ["mental-models"],
    "trace": [
        ["reflect", "Fresh mental models sufficient on iteration 1; releasing forced lower-level retrieval to free turns."],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins; the garden page says so.", query="Ilse garden crops", contains=[QUERY])
    agent(stubs, answer="The depot garden grows pumpkins (Ilse) and leeks (Mats).", query="garden crops",
          contains=[MM_QUERY])
