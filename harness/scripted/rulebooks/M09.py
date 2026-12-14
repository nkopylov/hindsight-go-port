from common import agent, done, in_turn, ops, retain_rules, rule

FULL = "What happens in the silver mine?"
DELTA = "What is new in the silver mine?"
SHAFT = {"op": "add_section", "heading": "Shafts", "blocks": ["A deep shaft has a lift."]}
LOST = {"op": "remove_section", "section_id": "museum"}

EXPECT = {
    "steps": ["reflect", "mental_model_delta"],
    "responses": ["--- current", "+++ preview", "would_persist", "delta_ops_all_skipped", "A deep shaft has a lift."],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, in_turn(ops(SHAFT), ops(LOST), ops(LOST), ops(SHAFT)), step="mental_model_delta")
    agent(stubs, answer="", query="silver mine", contains=[FULL],
          closing=in_turn(done("Per guides tours.\n\nThe mine is old."),
                          done("Per guides tours.\n\n# Shafts\n\nA lift serves the deep shaft.")))
    agent(stubs, answer="Per guides tours through the mine.", query="silver mine news", contains=[DELTA])
