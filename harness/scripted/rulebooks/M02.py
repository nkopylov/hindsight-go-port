from common import agent, retain_rules

MM_QUERY = "Which instruments does Tove play?"

EXPECT = {
    "steps": ["extract_facts", "consolidate", "reflect"],
    "absent": ["You are integrating *new information* into an existing structured document."],
    "responses": ["content_written", "content_unchanged", "content_preserved_no_new_facts"],
}


def install(stubs):
    retain_rules(stubs)
    agent(stubs, answer="Tove plays the cello and the nyckelharpa.", query="Tove instruments", contains=[MM_QUERY])
