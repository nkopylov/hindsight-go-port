import json

from common import agent, ops, retain_rules, rule, text

MM_QUERY = "What does Tiril bake?"
RYE = {"baker": "Tiril", "breads": [{"name": "rye", "day": "Tuesday"}]}
BUNS = {"baker": "Tiril", "breads": [*RYE["breads"], {"name": "cardamom buns", "day": "Friday"}]}

EXPECT = {
    "steps": ["reflect", "reflect_structured", "mental_model_delta"],
    "responses": ["structured_output_failed", "refresh_failed_structured_output", "cardamom buns"],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, text(json.dumps(RYE)), step="reflect_structured", times=1)
    rule(stubs, text("absolutely not json"), step="reflect_structured", times=2)  # one refresh asks twice
    rule(stubs, text(json.dumps(BUNS)), step="reflect_structured")
    rule(stubs, ops({"op": "add_section", "heading": "Buns", "blocks": ["Cardamom buns on Fridays."]}),
         step="mental_model_delta")
    agent(stubs, answer="Tiril bakes rye bread on Tuesdays.", query="Tiril baking", contains=[MM_QUERY])
