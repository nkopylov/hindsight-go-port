from common import agent, fail, is_forced, is_free, retain_rules, rule, search, text
from R15 import OVERFLOW, OVERFLOW_QUERY, RETRY_QUERY

EXPECT = {"steps": ["reflect_answer"], "scopes": ["reflect_tool_call"]}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins.", query="Ilse garden crops", contains=[RETRY_QUERY])
    rule(stubs, fail(400, OVERFLOW), contains=[OVERFLOW_QUERY], when=is_free)
    rule(stubs, lambda r: search(r.tools[0], "Mats garden")(r), contains=[OVERFLOW_QUERY], when=is_forced)
    rule(stubs, text("Mats joined the garden in January."), step="reflect_answer")
