"""Registry of the recordings the phase-2 retain gates replay (plan P2.2, D13): recordings/retain-gate.tsv.

    python3 -I scripts/harness/retain_recordings.py           # write the registry
    python3 -I scripts/harness/retain_recordings.py --check   # exit 1 if it is stale or a recording is missing
    python3 -I scripts/harness/retain_recordings.py --list [--source gpt-6-luna|hsfakellm] [--profile P]
                                                       # comma list for hsrun --scenario

One row per gate scenario: corpus/retain R*, corpus/retain-faults RF* and corpus/retain-modes RM* (recorded
against hsfakellm) and the phase-0 scenarios of corpus/synthetic and corpus/locomo (recorded live with
gpt-6-luna in P0.19), without S20-reflect. Each row
names the fixture directory recordings/<corpus>/<scenario>, the record run recordings/record-runs/<scenario>
it was taken from, the profile it replays under and the chat and embedding fixture counts. Gates run hsrun
without --corpus, so every scenario reads its own corpus' fixtures. Rows replay under exact-retain except the
phase-0 scenarios whose later steps need observations: with auto-consolidation off their consolidate or reflect
prompts differ from the recording, so they replay under exact.
"""

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "recordings" / "retain-gate.tsv"
CORPORA = ("retain", "synthetic", "locomo", "retain-faults", "retain-modes")
EXCLUDED = {"S20-reflect"}
MOCK_ONLY = "curation-"  # corpus/retain scenarios of the G2.3 mock gate, without recordings
NEEDS_CONSOLIDATION = {"S17-tags-scopes", "S30-hermes-prod-path"}
SOURCES = {"exact": "gpt-6-luna", "exact-fake": "hsfakellm"}
HEADER = ("scenario", "corpus", "source", "record_profile", "replay_profile", "fixtures", "record_run", "chat", "emb")


def rows():
    out = []
    for corpus in CORPORA:
        for yml in sorted((ROOT / "corpus" / corpus).glob("*.yaml")):
            name = yml.stem
            if name in EXCLUDED or name.startswith(MOCK_ONLY):
                continue
            fx = Path("recordings") / corpus / name
            rr = Path("recordings") / "record-runs" / name
            run = json.loads((ROOT / rr / "run.json").read_text())
            if run.get("corpus") != corpus or run.get("mode") != "record" or run.get("server") != "python":
                raise SystemExit(f"{rr}/run.json: not a python record run of corpus {corpus}")
            if run.get("error") or run.get("misses"):
                raise SystemExit(f"{rr}/run.json: run failed or missed")
            if (ROOT / rr / "session.jsonl").read_bytes() != (ROOT / fx / "session.jsonl").read_bytes():
                raise SystemExit(f"{rr}/session.jsonl differs from {fx}/session.jsonl")
            source = SOURCES.get(run.get("profile"))
            if source is None:
                raise SystemExit(f"{rr}/run.json: unknown record profile {run.get('profile')!r}")
            counts = [len(list((ROOT / fx / d).glob("*.json"))) for d in ("chat", "emb")]
            replay = "exact" if name in NEEDS_CONSOLIDATION else "exact-retain"
            out.append((name, corpus, source, run["profile"], replay, str(fx), str(rr), *map(str, counts)))
    return out


def render(rs):
    return "".join("\t".join(r) + "\n" for r in [HEADER, *rs])


def main(argv):
    rs = rows()
    if "--list" in argv:
        src = argv[argv.index("--source") + 1] if "--source" in argv else None
        prof = argv[argv.index("--profile") + 1] if "--profile" in argv else None
        print(",".join(r[0] for r in rs if src in (None, r[2]) and prof in (None, r[4])))
        return 0
    text = render(rs)
    if "--check" in argv:
        if not OUT.exists() or OUT.read_text() != text:
            print(f"{OUT.relative_to(ROOT)} is stale; run {Path(__file__).relative_to(ROOT)}")
            return 1
        print(f"{len(rs)} scenarios up to date")
        return 0
    OUT.write_text(text)
    print(f"wrote {OUT.relative_to(ROOT)}: {len(rs)} scenarios")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
