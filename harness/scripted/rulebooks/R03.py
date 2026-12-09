from common import agent, call, retain_rules

QUERY = "What does Ilse grow in her garden?"
MM_QUERY = "What grows in the community garden?"

EXPECT = {
    "requests": [
        "Call `search_mental_models` now",
        "Call `search_observations` now",
        "Call `recall` now",
        "Result of `read_mental_models`:",
        "Result of `expand`:",
    ],
    "absent": ["These pages are fresh."],
    "trace": [
        ["reflect", "read_mental_models({'reason': 'scripted', 'mental_model_ids': ['p1']})"],
        ["reflect", "expand((memory_ids=[1 ids], depth=document))"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(
        stubs,
        answer="Ilse grows pumpkins; Mats planted leeks.",
        query="Ilse garden crops",
        contains=[QUERY],
        plan=[
            call("read_mental_models", reason="scripted", mental_model_ids=["p1"]),
            call("expand", reason="scripted", memory_ids=["f1"], depth="chunk"),
            call("expand", reason="scripted", memory_ids=["f1"], depth="document"),
        ],
    )
    agent(stubs, answer="The depot garden grows pumpkins and leeks.", query="garden crops", contains=[MM_QUERY])
