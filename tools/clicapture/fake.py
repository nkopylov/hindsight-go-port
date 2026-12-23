"""Stands in for claude, cursor-agent, agy and the Copilot runtime while record.py records the original.

Each launch takes the next script of $FAKE_DIR/scripts.json and writes $FAKE_DIR/launch-N.json: its
arguments, environment, working directory and everything it read. The Go tests have the same stand-in
(internal/llm/agentcli/fake_test.go).

A script is a list of steps: "read_line", "read_all", {"write": s}, {"err": s}, {"sleep": seconds},
{"exit": code}. "$REQ" in a write is the request_id of the last control_request read and "$PAD" is
"pad" letters. The Copilot script is {"answers": {method: [answer, ...]}}: the last answer of a
method repeats, an answer is {"events": [...], "result": v} or {"error": {...}} or {"exit": code}
or {"hang": true}, "$SID" is the session's id, and a method without an answer gets the one in
DEFAULTS.
"""

import json
import os
import sys
import time

DEFAULTS = {
    "connect": {"ok": True, "protocolVersion": 3, "version": "1.0.112"},
    "auth.getStatus": {"isAuthenticated": True, "authType": "user", "login": "someone"},
    "session.create": {"sessionId": "$SID"},
    "session.options.update": {"success": True},
    "session.detach": {"success": True},
    "session.delete": {"success": True},
    "runtime.shutdown": {},
}

fake_dir = os.environ["FAKE_DIR"]
number = 0
while True:
    try:
        fd = os.open(os.path.join(fake_dir, f"launch-{number}.json"), os.O_CREAT | os.O_EXCL | os.O_WRONLY)
        break
    except FileExistsError:
        number += 1

launch = {
    "argv": [os.path.basename(sys.argv[0]), *sys.argv[1:]],
    "cwd": os.getcwd(),
    "env": dict(os.environ),
    "stdin": "",
    "files": {},
}
for var in ("CURSOR_CONFIG_DIR", "COPILOT_HOME", "CLAUDE_CONFIG_DIR"):
    root = os.environ.get(var)
    for name in sorted(os.listdir(root)) if root else []:
        with open(os.path.join(root, name)) as f:
            launch["files"][name] = f.read()


def save():
    os.lseek(fd, 0, os.SEEK_SET)
    os.ftruncate(fd, 0)
    os.write(fd, json.dumps(launch).encode())


save()
with open(os.path.join(fake_dir, "scripts.json")) as f:
    scripts = json.load(f)
script = scripts[min(number, len(scripts) - 1)]
stdin, stdout = sys.stdin.buffer, sys.stdout.buffer


def run_steps(steps):
    request_id = ""
    for step in steps:
        if step == "read_line":
            line = stdin.readline().decode()
            launch["stdin"] += line
            save()
            try:
                request_id = json.loads(line).get("request_id", request_id)
            except ValueError:
                pass
        elif step == "read_all":
            launch["stdin"] += stdin.read().decode()
            save()
        elif "write" in step:
            text = step["write"].replace("$REQ", request_id).replace("$PAD", "a" * step.get("pad", 0))
            stdout.write(text.encode())
            stdout.flush()
        elif "err" in step:
            sys.stderr.write(step["err"])
            sys.stderr.flush()
        elif "sleep" in step:
            time.sleep(step["sleep"])
        elif "exit" in step:
            os._exit(step["exit"])


def send(message):
    body = json.dumps(message, separators=(",", ":")).encode()
    stdout.write(b"Content-Length: %d\r\n\r\n" % len(body) + body)
    stdout.flush()


def run_copilot(answers):
    launch["frames"] = []
    session = ""
    while True:
        length = 0
        while True:
            header = stdin.readline()
            if not header:
                return
            if header == b"\r\n":
                break
            length = int(header.split(b":")[1])
        body = stdin.read(length).decode()
        launch["frames"].append(body)
        save()
        message = json.loads(body)
        if "method" not in message:
            continue
        method = message["method"]
        if "id" not in message:
            continue
        session = (message.get("params") or {}).get("sessionId") or session
        queue = answers.get(method)
        answer = {"result": DEFAULTS[method]} if queue is None and method in DEFAULTS else None
        if queue:
            answer = queue.pop(0) if len(queue) > 1 else queue[0]
        if answer is None:
            answer = {"error": {"code": -32601, "message": f"Unhandled method {method}"}}
        answer = json.loads(json.dumps(answer).replace("$SID", session))
        if answer.get("stderr"):
            sys.stderr.write(answer["stderr"])
            sys.stderr.flush()
        for request in answer.get("requests", []):
            send(request)
        for event in answer.get("events", []):
            send({"jsonrpc": "2.0", "method": "session.event", "params": {"sessionId": session, "event": event}})
        if "exit" in answer:
            os._exit(answer["exit"])
        if answer.get("hang"):
            continue
        reply = {"jsonrpc": "2.0", "id": message["id"]}
        reply.update({k: answer[k] for k in ("result", "error") if k in answer})
        send(reply)
        for event in answer.get("events_after", []):
            send({"jsonrpc": "2.0", "method": "session.event", "params": {"sessionId": session, "event": event}})


if isinstance(script, dict):
    run_copilot(script["answers"])
else:
    run_steps(script)
