from common import agent, block_saying, in_turn, ops, retain_rules, rule

MM_QUERY = "Who runs the harbour ferry?"


def add(heading, block):
    return {"op": "add_section", "heading": heading, "blocks": [block]}


EXPECT = {
    "steps": ["reflect", "mental_model_delta"],
    "responses": ["refresh_failed_empty_candidate", "empty_candidate", "The ferry sails at night."],
}


def install(stubs):
    retain_rules(stubs)
    rule(
        stubs,
        in_turn(
            ops(lambda r: {"op": "remove_block", **block_saying(r, "Marit")}),
            ops(add("Crew", "Marit retired in February."), add("Engine", "The ferry has a new engine.")),
            ops(add("Timetable", "The ferry sails at night.")),
        ),
        step="mental_model_delta",
    )
    agent(stubs, answer="Marit captains the ferry.", query="harbour ferry", contains=[MM_QUERY])
