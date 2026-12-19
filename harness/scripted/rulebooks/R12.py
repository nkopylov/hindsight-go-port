from common import agent, retain_rules, rule, text

LONG = " ".join(
    ["Ilse Brandvold grows pumpkins every autumn in the community garden behind the old tram depot,"
     " and she gave the largest one to the depot school last October."] * 8
)

EXPECT = {
    "responses": ["Ilse grows pumpkins behind the depot and gave one to the school."],
    "steps": ["reflect_trim"],
    "trace": [
        ["reflect_trim", "answer_length=64"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, text("Ilse grows pumpkins behind the depot and gave one to the school."), step="reflect_trim")
    agent(stubs, answer=LONG, query="Ilse garden crops")
