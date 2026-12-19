from common import agent, retain_rules

EXPECT = {
    "responses": ["Pumpkins, in autumn."],
    "requests": ["skepticism=5", "{crop}", "{{season}}"],
    "trace": [
        ["reflect_closing", "answer_length=20"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Pumpkins, in autumn.", query="Ilse garden crops")
