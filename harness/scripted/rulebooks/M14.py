from common import agent, retain_rules

GARDEN_Q = "What does Ilse grow in the depot garden?"
CHANGED_Q = "Which vegetables grow behind the depot?"
REFLECT_Q = "What should be planted in spring?"

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect"],
    "responses": ["Ilse grows pumpkins behind the tram depot.", "Default rule", "Garden rule"],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins behind the tram depot.", query="Ilse garden", contains=[GARDEN_Q])
    agent(stubs, answer="Pumpkins grow behind the depot.", query="vegetables depot", contains=[CHANGED_Q])
    agent(stubs, answer="Nothing here says what to plant in spring.", query="spring", contains=[REFLECT_Q])
