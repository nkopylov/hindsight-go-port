"""Refuse commits that would put private data into git.

Usage (via guard-private.sh):
  guard-private.sh               check the staged index (pre-commit)
  guard-private.sh --hash-text [FILE...]
                                 print the sha256 set of FILE (or stdin) text segments;
                                 P0.15 writes corpus/private/.text-hashes with this
  guard-private.sh --self-test   prove the checks and the .gitignore rules work

Staged files are refused if they are under corpus/private/, recordings/private/, runs/,
baselines/**/private*, or end in .dump (except the dumps in ALLOWED_PATHS). If the hash file exists (default
corpus/private/.text-hashes, override with GUARD_PRIVATE_HASHES), every staged text blob is
also cut into segments and refused when a segment hash is in that file. Every staged blob is
refused when it holds the OpenRouter key prefix or the key value from the env file (default
~/.config/hindsight-go-port/openrouter.env, override with GUARD_PRIVATE_KEY_ENV); neither is printed.
"""

import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unicodedata

MIN_WORDS = 5
KEY_PREFIX = b"sk-" + b"or-"  # split so this file passes its own check

FORBIDDEN_PATHS = [
    (re.compile(r"^corpus/private/"), "private corpus"),
    (re.compile(r"^recordings/private/"), "private recordings"),
    (re.compile(r"^runs/"), "run output"),
    (re.compile(r"^baselines/(?:.*/)?private[^/]*(?:/|$)"), "private baseline"),
    (re.compile(r"\.dump$"), "database dump"),
]

# Synthetic dumps built by a committed script from invented texts (plan P1.24), and the public recall snapshot built
# from the committed public recordings only (H-74); still text-checked.
ALLOWED_PATHS = {"testdata/seed/p1.dump", "testdata/recall/fixtures/public-noindex.dump"}

_WORD = re.compile(r"\w+")
_BOUNDARY = re.compile(r"(?:[.!?…;:\"«»„“”\[\]{}()<>|\t\r\n]|\\[nrt])+")
_JSON_U = re.compile(r"\\u([0-9a-fA-F]{4})(?:\\u([dD][c-fC-F][0-9a-fA-F]{2}))?")


def _json_unescape(text):
    def repl(m):
        hi = int(m.group(1), 16)
        if m.group(2) and 0xD800 <= hi <= 0xDBFF:
            lo = int(m.group(2), 16)
            return chr(0x10000 + ((hi - 0xD800) << 10) + (lo - 0xDC00))
        if 0xD800 <= hi <= 0xDFFF:
            return " "
        return chr(hi) + (m.group(0)[6:] if m.group(2) else "")

    return _JSON_U.sub(repl, text).replace('\\"', '"').replace("\\/", "/")


def _variants(text):
    """Raw text and JSON-unescaped text, each with line breaks as boundaries and as spaces."""
    bases = [text]
    unescaped = _json_unescape(text)
    if unescaped != text:
        bases.append(unescaped)
    for base in bases:
        yield base
        yield re.sub(r"(?:\r?\n|\\n)+", " ", base)


def segment_hashes(text):
    out = set()
    for variant in _variants(text):
        for part in _BOUNDARY.split(variant):
            words = _WORD.findall(unicodedata.normalize("NFKC", part).casefold())
            if len(words) >= MIN_WORDS:
                out.add(hashlib.sha256(" ".join(words).encode("utf-8")).hexdigest())
    return out


def load_hashes(path):
    hashes = set()
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if line and not line.startswith("#"):
                hashes.add(line.lower())
    return hashes


def load_key(path):
    """OPENROUTER_API_KEY from a shell env file, or None."""
    try:
        with open(path, encoding="utf-8") as f:
            for line in f:
                name, sep, value = line.strip().partition("=")
                if sep and name.strip().removeprefix("export ").strip() == "OPENROUTER_API_KEY":
                    value = value.strip().strip("'\"")
                    return value.encode("utf-8") if len(value) >= 8 else None
    except FileNotFoundError:
        pass
    return None


def _git(args, cwd=None, env=None, check=True, data=None):
    return subprocess.run(
        ["git"] + args, cwd=cwd, env=env, input=data, check=check,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )


def _staged_blobs(cwd, env):
    names = _git(["diff", "--cached", "--name-only", "-z", "--diff-filter=ACMRT"], cwd, env).stdout
    paths = [p.decode("utf-8", "surrogateescape") for p in names.split(b"\0") if p]
    if not paths:
        return paths, {}
    req = "".join(":%s\n" % p for p in paths).encode("utf-8", "surrogateescape")
    raw = _git(["cat-file", "--batch"], cwd, env, data=req).stdout
    blobs, pos = {}, 0
    for p in paths:
        end = raw.index(b"\n", pos)
        header = raw[pos:end].split()
        pos = end + 1
        if len(header) < 3 or header[1] != b"blob":
            continue
        size = int(header[2])
        blobs[p] = raw[pos:pos + size]
        pos += size + 1
    return paths, blobs


def check(cwd=None, env=None, hash_file=None, key_file=None):
    """Return a list of violation strings for the staged index of the repo at cwd."""
    top = _git(["rev-parse", "--show-toplevel"], cwd, env).stdout.decode().strip()
    if key_file is None:
        key_file = os.environ.get("GUARD_PRIVATE_KEY_ENV") or os.path.expanduser(
            "~/.config/hindsight-go-port/openrouter.env")
    key = load_key(key_file)
    if hash_file is None:
        hash_file = os.environ.get("GUARD_PRIVATE_HASHES") or os.path.join(top, "corpus/private/.text-hashes")
    hashes = load_hashes(hash_file) if os.path.exists(hash_file) else None
    paths, blobs = _staged_blobs(top, env)
    problems = []
    for p in paths:
        if p in ALLOWED_PATHS:
            continue
        for rx, what in FORBIDDEN_PATHS:
            if rx.search(p):
                problems.append("%s: %s must never be committed" % (p, what))
                break
    for p in sorted(blobs):
        if key and key in blobs[p]:
            problems.append("%s: contains the OpenRouter API key value" % p)
        elif KEY_PREFIX in blobs[p]:
            problems.append("%s: contains an OpenRouter key prefix" % p)
    if hashes:
        for p in sorted(blobs):
            data = blobs[p]
            if b"\0" in data:
                continue
            hits = segment_hashes(data.decode("utf-8", "replace")) & hashes
            if hits:
                problems.append("%s: %d segment(s) match private-corpus hashes (e.g. %s)"
                                % (p, len(hits), sorted(hits)[0][:12]))
    elif hashes is None and cwd is None:
        print("guard-private: no %s, path checks only" % os.path.relpath(hash_file, top), file=sys.stderr)
    return problems


# ---- self-test ----------------------------------------------------------------------------

def _clean_env():
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
    return env


def _expect(cond, msg, failures):
    print(("ok   " if cond else "FAIL ") + msg)
    if not cond:
        failures.append(msg)


def _ignore_rules(top, failures):
    tag = ".guard-selftest-%d" % os.getpid()
    probes = [
        "corpus/private/%s.txt" % tag,
        "recordings/private/%s.json" % tag,
        "runs/%s/out.jsonl" % tag,
        "baselines/x/private-%s.json" % tag,
        "%s.dump" % tag,
    ]
    made_dirs, made_files = [], []
    try:
        for rel in probes:
            path = os.path.join(top, rel)
            d = os.path.dirname(path)
            missing = []
            while not os.path.isdir(d):
                missing.append(d)
                d = os.path.dirname(d)
            for m in reversed(missing):
                os.mkdir(m)
                made_dirs.append(m)
            with open(path, "w") as f:
                f.write("selftest\n")
            made_files.append(path)
            r = _git(["add", "-n", "--", rel], top, check=False)
            _expect(r.returncode != 0 and b"add '" not in r.stdout, "git add -n refuses %s" % rel, failures)
    finally:
        for f in made_files:
            os.remove(f)
        for d in reversed(made_dirs):
            os.rmdir(d)
    for rel in ["testdata/prompts/golden/x/1.out", "prompts/x/system.txt"]:
        r = _git(["check-ignore", "-q", "--no-index", "--", rel], top, check=False)
        _expect(r.returncode == 1, "%s is not ignored" % rel, failures)
    for rel in ["runs/a", ".venv-ref/x", ".venv-client/x", ".ref-v1.3.0/x", "baselines/q/private-a.json"]:
        r = _git(["check-ignore", "-q", "--no-index", "--", rel], top, check=False)
        _expect(r.returncode == 0, "%s is ignored" % rel, failures)


def _index_checks(top, failures):
    fixture = os.path.join(top, "testdata/guard-private")
    hash_file = os.path.join(fixture, "text-hashes")
    with open(os.path.join(fixture, "private-sample.txt"), encoding="utf-8") as f:
        sample = f.read()
    expected = "".join(h + "\n" for h in sorted(segment_hashes(sample)))
    with open(hash_file, encoding="utf-8") as f:
        _expect(f.read() == expected, "fixture text-hashes = --hash-text of private-sample.txt", failures)
    sentences = [s for s in sample.splitlines() if s and not s.startswith("#")]
    ru, de = sentences[0], sentences[1]
    words = ru.split(" ")
    wrapped = " ".join(words[:3]) + "\n  " + " ".join(words[3:])
    escaped = json.dumps(ru)[1:-1]
    fake_key = "selftest-fake-key-%d" % os.getpid()
    cases = [
        ("public file", {"docs/note.md": "Nothing private here, just public notes about the harness.\n"}, True),
        ("file under corpus/private/", {"corpus/private/a.yaml": "x\n"}, False),
        ("file under recordings/private/", {"recordings/private/a.json": "{}\n"}, False),
        ("file under runs/", {"runs/r1/report.json": "{}\n"}, False),
        ("*.dump file", {"family.dump": "PGDMP\n"}, False),
        ("*.dump under testdata/seed/", {"testdata/seed/other.dump": "PGDMP\n"}, False),
        ("synthetic seed dump", {"testdata/seed/p1.dump": "PGDMP\n"}, True),
        ("synthetic seed dump with a private sentence", {"testdata/seed/p1.dump": "PGDMP\n%s\n" % de}, False),
        ("baselines private file", {"baselines/q/private-x.json": "{}\n"}, False),
        ("private sentence verbatim", {"corpus/synthetic/a.yaml": "text: %s\n" % de}, False),
        ("private sentence wrapped", {"docs/a.md": "Intro.\n%s\nOutro.\n" % wrapped}, False),
        ("private sentence JSON-escaped", {"recordings/x/emb.json": '{"input": "%s"}\n' % escaped}, False),
        ("OpenRouter key prefix", {"docs/k.md": "key: %s\n" % (KEY_PREFIX.decode() + "v1-0000")}, False),
        ("literal key value", {"cmd/x/main.go": "var k = %s\n" % json.dumps(fake_key)}, False),
        ("literal key value in binary", {"blob.bin": "\0" + fake_key}, False),
    ]
    env = _clean_env()
    key_dir = tempfile.mkdtemp(prefix="guard-private-key-")
    key_file = os.path.join(key_dir, "openrouter.env")
    with open(key_file, "w", encoding="utf-8") as f:
        f.write("OPENROUTER_API_KEY=%s\n" % fake_key)
    for name, files, want_ok in cases:
        tmp = tempfile.mkdtemp(prefix="guard-private-")
        try:
            _git(["init", "-q"], tmp, env)
            for rel, content in files.items():
                path = os.path.join(tmp, rel)
                os.makedirs(os.path.dirname(path), exist_ok=True)
                with open(path, "w", encoding="utf-8") as f:
                    f.write(content)
            _git(["add", "-f", "--"] + list(files), tmp, env)
            problems = check(cwd=tmp, env=env, hash_file=hash_file, key_file=key_file)
            _expect((not problems) == want_ok, "%s -> %s" % (name, "accepted" if want_ok else "refused"), failures)
            _expect(not any(fake_key in p for p in problems), "%s: key not printed" % name, failures)
        finally:
            shutil.rmtree(tmp)
    shutil.rmtree(key_dir)


def self_test():
    top = _git(["rev-parse", "--show-toplevel"]).stdout.decode().strip()
    failures = []
    _ignore_rules(top, failures)
    _index_checks(top, failures)
    if failures:
        print("guard-private self-test: %d failure(s)" % len(failures), file=sys.stderr)
        return 1
    print("guard-private self-test: ok")
    return 0


def main(argv):
    if argv[:1] == ["--self-test"]:
        return self_test()
    if argv[:1] == ["--hash-text"]:
        text = ""
        for p in argv[1:] or ["-"]:
            if p == "-":
                text += sys.stdin.read() + "\n"
            else:
                with open(p, encoding="utf-8") as f:
                    text += f.read() + "\n"
        sys.stdout.write("".join(h + "\n" for h in sorted(segment_hashes(text))))
        return 0
    if argv:
        print(__doc__, file=sys.stderr)
        return 2
    problems = check()
    for p in problems:
        print("guard-private: " + p, file=sys.stderr)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
