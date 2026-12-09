from common import agent, done, retain_rules

EXPECT = {
    "requests": ["directive_compliance", "Always name the season", "Answer in at most two sentences."],
    "responses": ["directives", "Short answers"],
    "trace": [
        ["reflect_closing", "answer='Ilse grows pumpkins every autumn.'"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="", query="Ilse garden crops",
          closing=done("Ilse grows pumpkins every autumn.",
                       directive_compliance="Two rules: one sentence, and the season (autumn) is named."))
