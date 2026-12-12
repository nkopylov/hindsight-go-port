from common import agent, retain_rules

EXPECT = {
    "requests": ["Respond exclusively in de.", "Write the answer exclusively in de"],
    "trace": [
        ["reflect_closing", "answer='Ilse baut Kürbisse an.'"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse baut Kürbisse an.", query="Ilse Garten")
