"""Full texts of the prod recall queries on bank `family` (plan P0.15, 17 F6). Runs on familyclaw as root.

The hindsight journal logs only the first 50 characters of a query. The full text (as sent: the Hermes
plugin cuts it at recall_max_input_chars=800) is found in the Hermes state.db, opened read-only: a user
message for auto-recall, a hindsight_* tool call for agent recalls. A cron run whose session is not in
state.db sent the Hermes cron hint (_CRON_HINT, 1127 chars) cut at 800, which is checked against every
cron query that state.db does have. Prints a JSON list, one object per recall call.
"""

import ast
import datetime
import glob
import json
import re
import sqlite3
import subprocess
import sys

STATE_DB = "file:/home/openclaw/.hermes/state.db?mode=ro"
SCHEDULER = "/home/openclaw/.hermes/installs/*/environments/*/workspace/cron/scheduler_prompt.py"
MAX_INPUT = 800
JOURNAL_CUT = 50
LINE = re.compile(r"^(\S+) .*\[RECALL ([^\]]+)\] Query: '(.*)\.\.\.' \(budget=(\d+), max_tokens=(\d+)\)")


def cron_hint():
    hints = set()
    for path in glob.glob(SCHEDULER):
        for node in ast.parse(open(path, encoding="utf-8").read()).body:
            if isinstance(node, ast.Assign) and getattr(node.targets[0], "id", "") == "_CRON_HINT":
                hints.add(ast.literal_eval(node.value))
    if len(hints) != 1:
        sys.exit(f"expected one _CRON_HINT across Hermes installs, found {len(hints)}")
    return hints.pop()[:MAX_INPUT]


def main():
    since = sys.argv[1] if len(sys.argv) > 1 else "2026-11-26"
    out = subprocess.run(
        ["journalctl", "-u", "hindsight", "--since", since, "-o", "short-iso", "--no-pager"],
        capture_output=True, text=True, check=True,
    ).stdout
    calls = []
    for line in out.splitlines():
        m = LINE.match(line)
        if m and m.group(2).rsplit("-", 2)[0] == "family":
            ts, _, prefix, budget, max_tokens = m.groups()
            calls.append({"ts": ts, "prefix": prefix, "budget": int(budget), "max_tokens": int(max_tokens)})

    hint = cron_hint()
    con = sqlite3.connect(STATE_DB, uri=True)
    for c in calls:
        t = datetime.datetime.fromisoformat(c["ts"]).timestamp()
        c["query"], c["source"] = None, None
        row = con.execute(
            "SELECT content FROM messages WHERE role='user' AND substr(content,1,?)=? AND timestamp BETWEEN ? AND ?"
            " ORDER BY abs(timestamp-?), id LIMIT 1",
            (len(c["prefix"]), c["prefix"], t - 3600, t + 3600, t),
        ).fetchone()
        if row:
            c["query"], c["source"] = row[0][:MAX_INPUT], "state_db_user_message"
        else:
            for (tc,) in con.execute(
                "SELECT tool_calls FROM messages WHERE tool_calls LIKE '%hindsight%' AND timestamp BETWEEN ? AND ? ORDER BY id",
                (t - 3600, t + 3600),
            ):
                for call in json.loads(tc or "[]"):
                    fn = call.get("function") or {}
                    try:
                        args = json.loads(fn.get("arguments") or "{}")
                    except ValueError:
                        continue
                    q = args.get("query") if isinstance(args, dict) else None
                    if c["query"] is None and isinstance(q, str) and q.startswith(c["prefix"]):
                        c["query"], c["source"] = q[:MAX_INPUT], "state_db_tool_call"
        if c["query"] is None and hint.startswith(c["prefix"]):
            c["query"], c["source"] = hint, "cron_hint"
        if c["query"] is None and len(c["prefix"]) < JOURNAL_CUT:
            c["query"], c["source"] = c["prefix"], "journal_complete"
        if c["source"] == "state_db_user_message" and c["query"].startswith("[IMPORTANT: You are running as a scheduled cron job"):
            c["cron_hint_match"] = c["query"] == hint
    json.dump(calls, sys.stdout, ensure_ascii=False, indent=1)


if __name__ == "__main__":
    main()
