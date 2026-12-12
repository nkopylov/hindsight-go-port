"""Phase-0 spend report: hsreplay ledger total, per-run breakdown, live OpenRouter key usage delta.

Usage (via spend.sh): spend.sh [--no-live]
Env: SPEND_LEDGER (default ~/.config/hindsight-go-port/spend.json),
     OPENROUTER_ENV_FILE (default ~/.config/hindsight-go-port/openrouter.env),
     SPEND_BASELINE_USD (key usage before phase 0, default 8.219890621), SPEND_CAP_USD (default 13.50, the cap agreed for dogfood-2).
Only numbers are printed; the key is read from the env file and sent only to openrouter.ai.
"""

import json
import os
import sys
import urllib.request

CFG = os.path.expanduser("~/.config/hindsight-go-port")
BASELINE = float(os.environ.get("SPEND_BASELINE_USD", "8.219890621"))
CAP = float(os.environ.get("SPEND_CAP_USD", "13.50"))


def read_key(path):
    with open(path, encoding="utf-8") as f:
        for line in f:
            name, sep, value = line.strip().partition("=")
            if sep and name.strip().removeprefix("export ").strip() == "OPENROUTER_API_KEY":
                return value.strip().strip("'\"")
    return ""


def key_usage(env_file):
    key = read_key(env_file)
    if not key:
        raise RuntimeError("no OPENROUTER_API_KEY in the env file")
    req = urllib.request.Request("https://openrouter.ai/api/v1/key", headers={"Authorization": "Bearer " + key})
    with urllib.request.urlopen(req, timeout=30) as resp:
        return float(json.load(resp)["data"]["usage"])


def main(argv):
    ledger_path = os.environ.get("SPEND_LEDGER") or os.path.join(CFG, "spend.json")
    try:
        with open(ledger_path, encoding="utf-8") as f:
            ledger = json.load(f)
    except FileNotFoundError:
        ledger = {"total_usd": 0, "calls": 0, "runs": {}}
    runs = ledger.get("runs") or {}
    total = float(ledger.get("total_usd", 0))
    est = sum(float(r.get("estimated_usd", 0)) for r in runs.values())
    print("ledger: %s" % ledger_path)
    print("ledger total: $%.6f (%d calls, of it estimated $%.6f); cap $%.2f, left $%.6f"
          % (total, ledger.get("calls", 0), est, CAP, CAP - total))
    for name in sorted(runs):
        r = runs[name]
        print("  %-48s $%.6f  calls %d  estimated %d  refused %d  last %s"
              % (name, r.get("usd", 0), r.get("calls", 0), r.get("estimated_calls", 0), r.get("refused", 0),
                 r.get("last", "-")))
    if "--no-live" in argv:
        return 0
    try:
        usage = key_usage(os.environ.get("OPENROUTER_ENV_FILE") or os.path.join(CFG, "openrouter.env"))
    except Exception as e:  # never echo the request: print the error class only
        print("key usage: unavailable (%s)" % type(e).__name__)
        return 1
    print("key usage: $%.9f, baseline $%.9f, delta $%.9f (includes production traffic on the same key)"
          % (usage, BASELINE, usage - BASELINE))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
