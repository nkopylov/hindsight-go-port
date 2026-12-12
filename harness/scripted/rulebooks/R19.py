from common import agent, retain_rules

EXPECT = {
    "requests": ["skepticism=5", "{crop}", "{{season}}"],
    "trace": [
        ["reflect_closing", "answer='Pumpkins"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Pumpkins, in autumn.", query="Ilse garden crops")
