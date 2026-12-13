"""Upstream of the client SDK suites (P5.33, scripts/p5/sdk.sh).

The suites retain, recall and reflect in fresh banks and check shapes, not wording: any sentence becomes a
fact, any new fact an observation, any reflect searches once and cites everything it saw. The structured
pass fills the schema that the Python suite sends. No rule depends on which server or SDK asks.
"""

import json

from common import agent, retain_rules, rule, text

ANSWER = "The memories describe people, their work and their interests."
RECOMMENDATION = {
    "recommendation": "Python",
    "reasons": ["The Python programming language is great for data science."],
    "confidence": "high",
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, text(json.dumps(RECOMMENDATION)), step="reflect_structured")
    rule(stubs, text("People, work and interests."), step="reflect_trim")
    rule(stubs, text(ANSWER), step="reflect_answer")
    agent(stubs, answer=ANSWER, query="people, work and interests")
