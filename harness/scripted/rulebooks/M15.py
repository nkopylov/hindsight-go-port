from common import agent, retain_rules

ALPHA = "What does the alpha team build?"
GLOBAL = "What happens in the harbour?"
GROUPS = "What is the alpha team working on?"

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect"],
    "responses": ["mental_model.refreshed", "The alpha team builds a solar ferry."],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="The alpha team builds a solar ferry.", query="alpha team", contains=[ALPHA])
    agent(stubs, answer="Halvard repairs nets and runs a smokehouse.", query="harbour", contains=[GLOBAL])
    agent(stubs, answer="The alpha team works on the island ferry.", query="alpha work", contains=[GROUPS])
