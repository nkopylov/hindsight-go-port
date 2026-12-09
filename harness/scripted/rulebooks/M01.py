from common import agent, retain_rules

MM_QUERY = "What does Ilse grow in the depot garden?"

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect"],
    "responses": ["content_written", "Ilse grows pumpkins and beans behind the tram depot."],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins and beans behind the tram depot.", query="Ilse garden",
          contains=[MM_QUERY])
