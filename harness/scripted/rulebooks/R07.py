from common import agent, call, native, retain_rules

EXPECT = {
    "requests": ["That reply does not fit the required format: `search_web` can't be called on this turn"],
    "absent": ["Ilse pumpkin harvest"],
    "replies": ['"id": "call_dup", "type": "function", "function": {"name": "recall"'],
    "responses": ["expand"],
    "trace": [
        ["reflect", "`search_web` can't be called on this turn"],
        ["reflect", "expand((memory_ids=[3 ids], depth=chunk))"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins.", query="Ilse garden crops", plan=[
        call("search_web", reason="scripted", query="pumpkin festival"),
        native(("call_dup", "search_observations", {"reason": "scripted", "query": "Ilse garden crops"}),
               ("call_dup", "recall", {"reason": "scripted", "query": "Ilse pumpkin harvest"})),
        native(("call_dup", "expand", {"reason": "scripted", "memory_ids": ["f1", "f1", "f2"], "depth": "chunk"})),
    ])
