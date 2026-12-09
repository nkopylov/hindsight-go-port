from common import agent, call, done, retain_rules

QUERY = "Who owns the bakery next to the depot?"
MM_QUERY = "What grows in the community garden?"

EXPECT = {
    "requests": ["These pages are fresh.", "Call `recall` now"],
    "trace": [
        ["reflect", "answer_ready reported nothing found before recall ran; forcing recall."],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="", query="bakery owner", contains=[QUERY],
          plan=[call("answer_ready", answer_found=False)],
          closing=done("Nothing in this bank says who owns the bakery.", answer_found=False))
    agent(stubs, answer="The depot garden grows pumpkins and leeks.", query="garden crops", contains=[MM_QUERY])
