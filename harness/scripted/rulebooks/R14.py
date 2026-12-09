from common import agent, retain_rules, search

EXPECT = {
    "requests": ["Call `done` now"],
    "absent": ['"name": "answer_ready", "arguments"'],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Ilse grows pumpkins.", query="Ilse garden crops",
          ready=search("search_observations", "pumpkins depot garden"))
