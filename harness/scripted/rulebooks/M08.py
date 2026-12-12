from common import agent, retain_rules

WHO = "Who conducts the fjord choir?"
WHERE = "Where does the fjord choir sing?"

EXPECT = {
    "steps": ["reflect"],
    "absent": ["You are integrating *new information* into an existing structured document."],
    "responses": ["source_query_changed", "no_baseline_content"],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Solveig conducts the choir.", query="choir conductor", contains=[WHO])
    agent(stubs, answer="The choir sings in the stave church.", query="choir church", contains=[WHERE])
