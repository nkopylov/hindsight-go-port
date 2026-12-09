from common import agent, is_free, retain_rules, rule, text

SHAPE_QUERY = "What does Ilse grow in her garden?"
PROSE_QUERY = "When did Mats join the garden?"
CORRECTION = "That reply does not fit the required format"

EXPECT = {
    "requests": [
        f"{CORRECTION}: the reply names no function",
        "Call `done` now",
    ],
    "trace": [
        ["reflect", "reply broke the response schema, asking once more: the reply names no function"],
        ["reflect", "reply did not follow the response schema: Expecting value"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, text('{"call": {"name": "recall", "query": "Ilse garden"}}'),
         contains=[SHAPE_QUERY, CORRECTION], when=is_free)
    agent(stubs, answer="Ilse grows pumpkins.", query="Ilse garden crops", contains=[SHAPE_QUERY],
          ready=text('{"answer": "Ilse grows pumpkins."}'))
    agent(stubs, answer="Mats joined in January.", query="Mats garden", contains=[PROSE_QUERY],
          ready=text("I will look this up in the garden notes first."))
