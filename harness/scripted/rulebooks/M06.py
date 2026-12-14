from common import agent, block_saying, ops, retain_rules, rule

MM_QUERY = "What does Odd do on the ridge farm?"
PAGE = "Odd keeps forty goats.\n\nOdd sells brown cheese on Saturdays.\n\nOdd repaired the water mill."

EXPECT = {
    "steps": ["reflect", "mental_model_retraction", "mental_model_delta"],
    "responses": ["grounding_gone", "Odd planted plum trees."],
}


def unsay(needle):
    return ops(lambda r: {"op": "remove_block", **block_saying(r, needle)})


def install(stubs):
    retain_rules(stubs)
    # A delete may re-extract nothing, so the retracted text is the fact's own.
    rule(stubs, unsay("goats"), step="mental_model_retraction", contains=["keeps forty goats on the ridge farm"])
    rule(stubs, unsay("brown cheese"), step="mental_model_retraction", contains=["brown cheese at the Saturday market"])
    rule(stubs, ops({"op": "add_section", "heading": "Orchard", "blocks": ["Odd planted plum trees."]}),
         step="mental_model_delta")
    agent(stubs, answer=PAGE, query="Odd farm", contains=[MM_QUERY])
