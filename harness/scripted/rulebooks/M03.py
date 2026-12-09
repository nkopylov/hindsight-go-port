from common import agent, retain_rules

from hindsight_system_tests.payloads import add_section

MM_QUERY = "Where has Rasmus travelled?"

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect", "mental_model_delta"],
    "responses": ["content_written", "Rasmus flew to Reykjavik in March."],
}


def install(stubs):
    retain_rules(stubs)
    stubs.llm.on_step("mental_model_delta").returns(add_section("Recent trips", "Rasmus flew to Reykjavik in March."))
    agent(stubs, answer="Rasmus travelled to Tallinn by ferry.", query="Rasmus travel", contains=[MM_QUERY])
