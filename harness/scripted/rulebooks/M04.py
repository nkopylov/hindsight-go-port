from common import agent, ops, in_turn, retain_rules, rule

MM_QUERY = "What does Henrike build?"
LOST = {"op": "append_block", "section_id": "workshop", "text": "Henrike glued a cedar strip canoe."}
LOST_TOO = {"op": "remove_section", "section_id": "orders"}
GOOD = {"op": "add_section", "heading": "Canoes", "blocks": ["Henrike glued a cedar strip canoe."]}

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect", "mental_model_delta"],
    "requests": ["That reply could not be used: every operation refers to a section or block"],
    "responses": ["delta_ops_all_skipped", "refresh_failed_delta_not_applied", "Henrike glued a cedar strip canoe."],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, in_turn(ops(LOST, LOST_TOO), ops(LOST), ops(GOOD)), step="mental_model_delta")
    agent(stubs, answer="Henrike builds violins.", query="Henrike workshop", contains=[MM_QUERY])
