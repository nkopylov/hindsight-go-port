from common import agent, retain_rules

GARDEN = "What does Ilse grow in the depot garden?"
GARDEN_NEW = "Which vegetables does Ilse grow?"
LIBRARY = "When does Ilse visit the library?"

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect"],
    "responses": ["content_written", "Ilse grows pumpkins behind the tram depot.", "Ilse visits the Lindholm library on Saturdays.",
                  "Ilse grows pumpkins."],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins behind the tram depot.", query="Ilse garden", contains=[GARDEN])
    agent(stubs, answer="Ilse grows pumpkins.", query="Ilse vegetables", contains=[GARDEN_NEW])
    agent(stubs, answer="Ilse visits the Lindholm library on Saturdays.", query="Ilse library", contains=[LIBRARY])
