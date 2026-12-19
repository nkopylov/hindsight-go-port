from common import agent, retain_rules

EXPECT = {
    "responses": ["Ilse baut Kürbisse an."],
    "requests": ["Respond exclusively in de.", "Write the answer exclusively in de"],
    "trace": [
        ["reflect_closing", "answer_length=22"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse baut Kürbisse an.", query="Ilse Garten")
