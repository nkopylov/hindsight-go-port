from common import agent, done, retain_rules

EXPECT = {
    "steps": ["reflect"],
    "requests": ["Your done() call carried no answer, so it was discarded."],
    "responses": ["refresh_failed", "no_answer", "Leif tends the lamp, says version 4."],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="", query="lamp moon", contains=["Who tends the lamp on the moon?"], closing=done(""))
    for i in range(1, 5):
        agent(stubs, answer=f"Leif tends the lamp, says version {i}.", query="lighthouse lamp",
              contains=[f"Who tends the lamp, version {i}?"])
