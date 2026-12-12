from common import agent, fail, is_forced, is_free, retain_rules, rule, search, text

RETRY_QUERY = "What does Ilse grow in her garden?"
OVERFLOW_QUERY = "When did Mats join the garden?"
OVERFLOW = "This model's maximum context length is 8192 tokens. However, your messages resulted in 9000 tokens."

EXPECT = {
    "steps": ["reflect_answer"],
    "scopes": ["reflect_tool_call"],
    "trace": [
        ["reflect", "LLM error on iteration 3"],
        ["reflect_answer", "Context window exceeded on iteration 3, forcing final synthesis from gathered evidence."],
    ],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, fail(400, "stub: upstream briefly unavailable"), contains=[RETRY_QUERY], when=is_free, times=4)
    agent(stubs, answer="Ilse grows pumpkins.", query="Ilse garden crops", contains=[RETRY_QUERY])
    rule(stubs, fail(400, OVERFLOW), contains=[OVERFLOW_QUERY], when=is_free)
    rule(stubs, lambda r: search(r.tools[0], "Mats garden")(r), contains=[OVERFLOW_QUERY], when=is_forced)
    rule(stubs, text("Mats joined the garden in January."), step="reflect_answer")
