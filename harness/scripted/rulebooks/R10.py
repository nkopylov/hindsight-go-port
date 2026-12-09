from common import is_forced, retain_rules, rule, search, text

CLAIMS = "You extract evidence from retrieved memory data."

EXPECT = {
    "steps": ["reflect_answer"],
    "requests": ["## Retrieved Data (extract relevant claims from this data)"],
    "trace": [
        ["reflect_answer", "split synthesis over 5 chunks"],
    ],
}


def install(stubs):
    retain_rules(stubs)
    rule(stubs, text("- Ilse planted crops in numbered beds (mentioned_at: unknown; occurred: unknown; memory_ids: o1)"),
         step=None, contains=[CLAIMS])
    rule(stubs, text("Ilse planted kale, chard, beans and many more crops in the depot garden."), step="reflect_answer")
    rule(stubs, lambda r: search(r.tools[0], "crops Ilse planted")(r), when=is_forced)
