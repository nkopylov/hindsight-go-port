"""Heavy-command semaphore shared by every agent and shell on the host.

    scripts/harness/heavy.sh [--tokens N] [--] <command...>

Runs <command> while holding one of N tokens (default $HS_HEAVY_TOKENS, else 2). A token is an
exclusive flock on $HS_HEAVY_DIR/token-<i>.lock (default ~/.cache/hindsight-go-port/heavy); the
holder writes who it is into the file, and a waiter prints the holders when it starts waiting and
whenever they change. The lock belongs to this process, never to the command, so it is released
when the command exits or this process dies (even by SIGKILL); a command's daemons do not keep it.
SIGINT/SIGTERM/SIGHUP/SIGQUIT are forwarded to the command, except those the caller ignores (the
command inherits the ignore, as it would unwrapped). The command's exit status passes
through (a command killed by a signal kills this process with the same signal).

The command runs with HS_HEAVY_HELD set; a nested heavy.sh then runs its command directly. If the
lock directory cannot be used the command runs without a token, with a warning.
"""

import fcntl
import json
import os
import signal
import subprocess
import sys
import time

FORWARDED = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP, signal.SIGQUIT)
POLL_SECONDS = 0.5


def usage(msg):
    sys.stderr.write("heavy: %s\nusage: scripts/harness/heavy.sh [--tokens N] [--] <command...>\n" % msg)
    sys.exit(2)


def parse(argv):
    tokens = os.environ.get("HS_HEAVY_TOKENS") or "2"
    i = 0
    while i < len(argv):
        a = argv[i]
        if a == "--":
            i += 1
            break
        if a == "--tokens":
            if i + 1 >= len(argv):
                usage("--tokens needs a value")
            tokens = argv[i + 1]
            i += 2
            continue
        if a.startswith("--tokens="):
            tokens = a.split("=", 1)[1]
            i += 1
            continue
        if a.startswith("-"):
            usage("unknown option %s" % a)
        break
    cmd = argv[i:]
    if not cmd:
        usage("no command")
    try:
        n = int(tokens)
    except ValueError:
        usage("token count %r is not an integer" % tokens)
    if n < 1:
        usage("token count must be >= 1, got %d" % n)
    return n, cmd


def exec_direct(cmd):
    try:
        os.execvp(cmd[0], cmd)
    except FileNotFoundError:
        sys.stderr.write("heavy: %s: command not found\n" % cmd[0])
        sys.exit(127)
    except PermissionError:
        sys.stderr.write("heavy: %s: permission denied\n" % cmd[0])
        sys.exit(126)


def holder(path):
    try:
        with open(path) as f:
            return f.read().strip() or "(unknown holder)"
    except OSError:
        return "(unreadable)"


def open_tokens(n):
    d = os.environ.get("HS_HEAVY_DIR") or os.path.join(os.path.expanduser("~"), ".cache", "hindsight-go-port", "heavy")
    os.makedirs(d, exist_ok=True)
    return [open(os.path.join(d, "token-%d.lock" % i), "a+") for i in range(n)]


def acquire(files, cmd):
    """Returns the locked file of a free token, closing the others; waits while all are taken."""
    n = len(files)
    shown = None
    waited = time.monotonic()
    while True:
        busy = []
        for i, f in enumerate(files):
            try:
                fcntl.flock(f.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                busy.append(i)
                continue
            for other in files:
                if other is not f:
                    other.close()
            f.seek(0)
            f.truncate()
            f.write(json.dumps({
                "pid": os.getpid(),
                "since": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
                "cwd": os.getcwd(),
                "cmd": " ".join(cmd)[:300],
            }) + "\n")
            f.flush()
            if shown is not None:
                sys.stderr.write("heavy: token %d acquired after %.0f s\n" % (i, time.monotonic() - waited))
            return f
        holders = [(i, holder(files[i].name)) for i in busy]
        if holders != shown:
            sys.stderr.write("heavy: all %d tokens busy, waiting; holders:\n" % n)
            for i, h in holders:
                sys.stderr.write("heavy:   token %d: %s\n" % (i, h))
            sys.stderr.flush()
            shown = holders
        time.sleep(POLL_SECONDS)


def main():
    n, cmd = parse(sys.argv[1:])
    if os.environ.get("HS_HEAVY_HELD"):
        exec_direct(cmd)

    state = {"child": None, "pending": []}

    def on_signal(sig, _frame):
        child = state["child"]
        if child is None:
            if state["pending"] is None:
                raise SystemExit(128 + sig)
            state["pending"].append(sig)
            return
        try:
            child.send_signal(sig)
        except OSError:
            pass

    state["pending"] = None
    for s in FORWARDED:
        if signal.getsignal(s) != signal.SIG_IGN:
            signal.signal(s, on_signal)

    try:
        files = open_tokens(n)
    except OSError as e:
        sys.stderr.write("heavy: lock directory unusable (%s); running without a token\n" % e)
        files = None
    lock = acquire(files, cmd) if files else None

    env = dict(os.environ, HS_HEAVY_HELD=lock.name if lock else "unlocked")
    state["pending"] = []
    try:
        state["child"] = subprocess.Popen(cmd, env=env)
    except FileNotFoundError:
        sys.stderr.write("heavy: %s: command not found\n" % cmd[0])
        sys.exit(127)
    except PermissionError:
        sys.stderr.write("heavy: %s: permission denied\n" % cmd[0])
        sys.exit(126)
    for sig in state["pending"]:
        on_signal(sig, None)
    rc = state["child"].wait()

    if lock:
        lock.seek(0)
        lock.truncate()
        lock.close()
    if rc < 0:
        sig = -rc
        sys.stdout.flush()
        sys.stderr.flush()
        signal.signal(sig, signal.SIG_DFL)
        os.kill(os.getpid(), sig)
        sys.exit(128 + sig)
    sys.exit(rc)


if __name__ == "__main__":
    main()
