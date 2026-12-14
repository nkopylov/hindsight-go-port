"""Upstream of the MCP checks (P5.29): tools/mcpdiff, the MCP e2e tests.

Any retained sentence becomes a fact, any reflect searches once and cites everything it saw; with a
response schema the answer is extracted into SUMMARY. No rule depends on which server asks.
"""

import json

from common import agent, retain_rules, rule, text

SUMMARY = {"summary": "Кедр Белкина repairs the ferry engine.", "count": 2}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, text(json.dumps(SUMMARY, ensure_ascii=False)), step="reflect_structured")
    rule(stubs, text("The ferry engine is repaired on Fridays."), step="reflect_answer")
    agent(stubs, answer="The ferry engine is repaired on Fridays — by Кедр Белкина.", query="ferry engine")
