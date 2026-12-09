from common import agent, retain_rules

EXPECT = {
    "requests": ["Call `recall` now", "Call `search_observations` now"],
    "responses": ["team:alpha", "team:betta"],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="From the tagged memories: Ilse grows pumpkins and Mats planted leeks.", query="garden")
