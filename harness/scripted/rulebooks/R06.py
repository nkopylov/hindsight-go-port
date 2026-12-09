from common import call, done, free_turns_done, is_closing, is_forced, is_free, retain_rules, rule, search
from hindsight_system_tests.rulebook import _tool_call

EXPECT = {
    "requests": [
        "search_observations requires a query parameter",
        "recall requires a query parameter",
        "You must search for information first.",
    ],
    "trace": [
        ["reflect", "Tool search_observations returned error: search_observations requires a query parameter"],
    ],
}

PLAN = [call("answer_ready", answer_found=True), search("search_observations", "Ilse garden crops")]


def _free(request):
    k = free_turns_done(request)
    return (PLAN[k] if k < len(PLAN) else call("answer_ready", answer_found=True))(request)


def install(stubs):
    retain_rules(stubs)
    rule(stubs, done("Ilse grows pumpkins."), when=is_closing)
    rule(stubs, _free, when=is_free)
    rule(stubs, lambda r: _tool_call(r.tools[0], {}), when=is_forced)
