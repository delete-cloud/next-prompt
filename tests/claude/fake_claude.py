#!/usr/bin/python3 -I
"""Claude stream-json fixture from lody-claude-suggest @ 361a21b (uvk)."""

import json
import os
import sys


def send(**msg):
    sys.stdout.buffer.write((json.dumps(msg, ensure_ascii=False) + "\n").encode())
    sys.stdout.buffer.flush()


sid = os.environ["FAKE_CLAUDE_SID"]
send(type="probe", pid=os.getpid(), argv0=sys.argv[0], executable=os.path.realpath(__file__),
     shim=os.environ.get("NEXT_PROMPT_SHIM"),
     native=os.environ.get("CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION"))
pending_uuid = None
native = {"type": "prompt_suggestion", "session_id": sid, "uuid": "native-id",
          "suggestion": os.environ.get("FAKE_CLAUDE_NATIVE_TEXT", "Claude 原生建议")}
for line in sys.stdin.buffer:
    if len(line) > 2_000_000 or not line.startswith(b"{"):
        sys.stdout.buffer.write(line)
        sys.stdout.buffer.flush()
        continue
    msg = json.loads(line)
    if msg["type"] == "control_request":
        send(type="control_response", request_id=msg["request_id"])
        if msg["request"]["subtype"] == "interrupt" and pending_uuid:
            send(type="result", subtype="success", is_error=False, session_id=sid,
                 user_message_uuid=pending_uuid, result="中断前的正文")
            pending_uuid = None
        if msg["request"]["subtype"] == "release_fixture_native":
            send(**native)
        continue
    if msg["type"] != "user":
        continue
    mode = msg.get("fixture")
    if mode == "exit":
        print("fake child stderr", file=sys.stderr, flush=True)
        sys.exit(23)
    if mode == "pending":
        pending_uuid = msg["uuid"]
        send(type="ack", uuid=pending_uuid)
        continue
    if mode != "no-init":
        send(type="system", subtype="init", session_id=sid)
    send(type="assistant", message={"content": [{"type": "text", "text": "来自 assistant 的正文"}]},
         session_id=sid)
    result = {"type": "result", "subtype": "success", "is_error": False, "user_message_uuid": msg["uuid"]}
    if mode != "no-init":
        result["session_id"] = sid
    if mode == "error":
        result["subtype"] = "error_during_execution"
    elif mode == "error-flag":
        result["is_error"] = True
    elif mode == "cancelled":
        result["subtype"] = "interrupted"
    elif mode != "assistant-only":
        result["result"] = "来自 result 的正文"
    send(**result)
    if mode != "late-native":
        send(**native)
    send(type="probe", after_native=True)
