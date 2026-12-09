from common import agent, done, fail, is_closing, retain_rules, rule, text

EXPECT = {
    "steps": ["reflect_answer"],
    "requests": ["Your done() call carried no answer, so it was discarded."],
    "trace": [
        ["reflect_closing", "closing done carried no answer; asking once more"],
        ["reflect_answer", "closing done call failed, using the standalone prompt"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, fail(400, "stub: the closing call failed"), contains=["Your done() call carried no answer"],
         when=is_closing)
    rule(stubs, text("Ilse grows pumpkins in the depot garden."), step="reflect_answer")
    agent(stubs, answer="", query="Ilse garden crops", closing=done(""))
