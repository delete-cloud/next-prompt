"""The protocol through the command line, as the CLI hooks and the Paseo plugin use it."""
import json, os, subprocess, sys, time

SRC, DATA, FAKE = sys.argv[1], sys.argv[2], sys.argv[3]
go_binary = os.environ.get("NP_TEST_GO_BINARY")
NP = [go_binary] if go_binary else [sys.executable, "-I", os.path.join(SRC, "next_prompt.py")]
env = {k: v for k, v in os.environ.items() if not k.startswith(("NEXT_PROMPT", "NP_SHADOW", "LODY_TITLE"))}
env.update(NEXT_PROMPT_HOME=DATA, NEXT_PROMPT_BASE_URL="http://127.0.0.1:" + open(os.path.join(FAKE, "port")).read(),
           NEXT_PROMPT_TOKEN="x", NEXT_PROMPT_MODEL="stub")


def reply(text, delay=0):
    open(os.path.join(FAKE, "reply.txt"), "w", encoding="utf-8").write(text)
    open(os.path.join(FAKE, "delay.txt"), "w").write(str(delay))


def np(*args, **kw):
    stdin = kw.get("stdin")
    r = subprocess.run(NP + list(args), input=json.dumps(stdin, ensure_ascii=False) if stdin is not None else None,
                       capture_output=True, text=True, env=env, cwd=DATA)
    return r.returncode, r.stdout.strip(), r.stderr.strip()


def events(**match):
    out = []
    for name in ("events.jsonl", "eval.jsonl"):
        path = os.path.join(DATA, name)
        if not os.path.exists(path):
            continue
        for line in open(path, encoding="utf-8"):
            e = json.loads(line)
            if all(e.get(k) == v for k, v in match.items()):
                out.append(e)
    return out


def request_paths():
    with open(os.path.join(FAKE, "requests.log"), encoding="utf-8") as requests:
        return requests.read().splitlines()


def wait_for(fn, what, timeout=10):
    t0 = time.time()
    while time.time() - t0 < timeout:
        v = fn()
        if v:
            return v
        time.sleep(0.1)
    raise AssertionError("timed out waiting for " + what)


def last(*args):
    code, out, _ = np("last", "--json", *args)
    return json.loads(out) if code == 0 else None


def check(name, cond, detail=""):
    print(("ok   " if cond else "FAIL ") + name + ("" if cond else "   " + str(detail)))
    if not cond:
        check.failed += 1


check.failed = 0

def write_config(config):
    with open(os.path.join(DATA, "config.json"), "w", encoding="utf-8") as f:
        json.dump(config, f)


# ------------------------------------------------------------------ CLI hook: prompt and stop
# Claude hooks respect Claude Code's own suggestions by default; these fixtures exercise the override path.
write_config({"native_suggestions": {"claude": "override"}})
reply("一起改掉")
np("hook", "--source", "claude", stdin={"hook_event_name": "UserPromptSubmit", "session_id": "H1", "prompt": "把安装步骤改成 pnpm", "cwd": DATA})
np("hook", "--source", "claude", stdin={"hook_event_name": "Stop", "session_id": "H1", "cwd": DATA,
                                         "last_assistant_message": "改好了，要不要把 CI 里的 npm ci 也改掉？"})
check("hook: prompt recorded", len(events(kind="prompt", sid="H1")) == 1)
stop = events(kind="stop", sid="H1")
check("hook: stop recorded as completed", len(stop) == 1 and stop[0]["outcome"] == "completed" and stop[0]["skip"] is None, stop)
pred = wait_for(lambda: events(kind="prediction", sid="H1"), "the hook's background prediction")
check("hook: prediction made in the background", pred[0]["text"] == "一起改掉" and pred[0]["filter"] is None and "delivered" not in pred[0], pred)
check("hook: it is the current suggestion", (last() or {}).get("text") == "一起改掉")

# a turn that ends any other way gets no prediction, and takes the old suggestion with it (the AGY case:
# no turn_started was ever reported for this second turn)
np("hook", "--source", "claude", stdin={"hook_event_name": "Stop", "session_id": "H1", "cwd": DATA, "reason": "user_interrupt",
                                         "last_assistant_message": "正在改 CI…"})
stop = events(kind="stop", sid="H1")
check("hook: interrupted turn recorded as cancelled", len(stop) == 2 and stop[1]["outcome"] == "cancelled" and stop[1]["skip"] == "cancelled", stop[-1])
time.sleep(0.5)
check("hook: no prediction for it", len(events(kind="prediction", sid="H1")) == 1)
check("hook: the old suggestion is gone without any turn_started", last() is None, last())

# a stop hook that makes the agent carry on is not a turn end
reply("提交吧")
np("hook", "--source", "claude", stdin={"hook_event_name": "UserPromptSubmit", "session_id": "H2", "prompt": "跑一下测试", "cwd": DATA})
np("hook", "--source", "claude", stdin={"hook_event_name": "Stop", "session_id": "H2", "cwd": DATA, "last_assistant_message": "测试都过了。"})
wait_for(lambda: events(kind="prediction", sid="H2"), "H2 prediction")
np("hook", "--source", "claude", stdin={"hook_event_name": "Stop", "session_id": "H2", "cwd": DATA, "stop_hook_active": True,
                                         "last_assistant_message": "继续检查中"})
check("hook: continuation logged, suggestion kept", events(kind="stop", sid="H2")[-1]["skip"] == "continuation" and (last() or {}).get("text") == "提交吧")
np("hook", "--source", "claude", stdin={"hook_event_name": "UserPromptSubmit", "session_id": "H2", "prompt": "提交吧", "cwd": DATA})
check("hook: a new prompt voids it", last() is None)

# ------------------------------------------------------------------ an empty wait is not shown, unless it answers the agent
reply("等结果出来再说")
np("hook", "--source", "claude", stdin={"hook_event_name": "UserPromptSubmit", "session_id": "W1", "prompt": "跑一下全量测试", "cwd": DATA})
np("hook", "--source", "claude", stdin={"hook_event_name": "Stop", "session_id": "W1", "cwd": DATA,
                                         "last_assistant_message": "测试已在后台跑起来，跑完会自动通知我，我再汇报结果。"})
pred = wait_for(lambda: events(kind="prediction", sid="W1"), "the empty-wait prediction")
check("empty wait: filtered as empty_wait and not shown", pred[0]["filter"] == "empty_wait" and last() is None, pred)
np("hook", "--source", "claude", stdin={"hook_event_name": "UserPromptSubmit", "session_id": "W2", "prompt": "改好了吗", "cwd": DATA})
np("hook", "--source", "claude", stdin={"hook_event_name": "Stop", "session_id": "W2", "cwd": DATA,
                                         "last_assistant_message": "改好了。现在合并，还是等结果出来再说？"})
pred = wait_for(lambda: events(kind="prediction", sid="W2"), "the wait that answers a question")
check("empty wait: shown when it answers the agent's question", pred[0]["filter"] is None and (last() or {}).get("text") == "等结果出来再说", pred)
np("hook", "--source", "claude", stdin={"hook_event_name": "UserPromptSubmit", "session_id": "W2", "prompt": "等结果出来再说", "cwd": DATA})
check("empty wait: the next prompt voids it", last() is None)

# AGY: only a Stop hook, which carries the prompt that started the turn
reply("好，继续")
np("hook", "--source", "agy", stdin={"hookEventName": "Stop", "conversationId": "A1", "lastUserInput": "看下这个目录",
                                      "lastAssistantMessage": "只有一个 README。", "terminationReason": "NO_TOOL_CALL"})
ap = events(kind="prompt", sid="A1")
check("agy: late prompt recorded before the stop", len(ap) == 1 and ap[0].get("late") and ap[0]["ts"] < events(kind="stop", sid="A1")[0]["ts"], ap)
wait_for(lambda: events(kind="prediction", sid="A1"), "A1 prediction")
check("agy: suggestion current", (last() or {}).get("sid") == "A1")
reply("")
np("hook", "--source", "agy", stdin={"hookEventName": "Stop", "conversationId": "A1", "lastUserInput": "再看下 git 状态",
                                      "lastAssistantMessage": "工作区是干净的。", "terminationReason": "NO_TOOL_CALL"})
wait_for(lambda: len(events(kind="prediction", sid="A1")) == 2, "A1 second prediction")
check("agy: next turn end with nothing to suggest removes the old one", last() is None and events(kind="prediction", sid="A1")[1]["filter"] == "empty")

# ------------------------------------------------------------------ adapter commands: turn-start, turn, accepted
t0 = time.time()
code, out, _ = np("turn-start", stdin={"source": "codex", "sid": "P1", "host": {"host": "paseo"}, "ts": t0})
check("turn-start: answers clear", code == 0 and json.loads(out) == {"type": "clear", "session": "P1"}, out)
check("turn-start without text logged as a start", len(events(kind="start", sid="P1")) == 1 and not events(kind="prompt", sid="P1"))
reply("可以，一起改掉")
with open(os.path.join(DATA, "config.json"), "w", encoding="utf-8") as config:
    json.dump({"compare": ["legacy-a", "legacy-b"]}, config)
before = len(request_paths())
code, out, _ = np("turn", stdin={"source": "codex", "sid": "P1", "host": {"host": "paseo"}, "outcome": "completed", "started_at": t0,
                                 "prompt": "把 README 的安装步骤改成 pnpm", "assistant": "改好了，要不要把 CI 也一起改掉？",
                                 "history": [{"role": "user", "content": "把 README 的安装步骤改成 pnpm"},
                                             {"role": "assistant", "content": "改好了，要不要把 CI 也一起改掉？"}]})
turn_requests = request_paths()[before:]
check("turn: one model request even with legacy compare configured", turn_requests == ["/v1/messages"], turn_requests)
os.remove(os.path.join(DATA, "config.json"))
m = json.loads(out)
check("turn: answers a suggestion with session, text and id", code == 0 and m["type"] == "suggestion" and m["session"] == "P1"
      and m["text"] == "可以，一起改掉" and isinstance(m["id"], str) and m["id"], out)
p = events(kind="prediction", sid="P1")
check("turn: prediction logged as delivered, history from the host", len(p) == 1 and p[0]["delivered"] is True and p[0]["reader"] == "host"
      and p[0]["stop_id"] == m["id"], p)
check("turn: the prompt it brought is recorded at the turn's start", events(kind="prompt", sid="P1")[0]["ts"] <= t0 + 0.01)
sug = m["id"]
np("accepted", sug)
np("accepted", sug, "--via", "button")
acc = events(kind="accepted", stop_id=sug)
check("accepted: the id alone is enough, logged once, source looked up", len(acc) == 1 and acc[0]["source"] == "codex", acc)
check("suggestion is current", (last("--source", "codex") or {}).get("text") == "可以，一起改掉")
t1 = time.time()
np("turn-start", stdin={"source": "codex", "sid": "P1", "ts": t1})
check("turn-start voids it while the next turn runs", last("--source", "codex") is None)
reply("提交并推送")
code, out, _ = np("turn", stdin={"source": "codex", "sid": "P1", "host": {"host": "paseo"}, "outcome": "completed", "started_at": t1,
                                 "prompt": "可以，一起改掉吧", "assistant": "CI 也改好了。"})
m2 = json.loads(out)
check("second turn: a new suggestion with a new id", m2["type"] == "suggestion" and m2["id"] != sug, out)

for name, turn, why in (
        ("cancelled turn", {"outcome": "cancelled", "assistant": "正在改…"}, "cancelled"),
        ("failed turn", {"outcome": "failed", "assistant": ""}, "failed"),
        ("unknown outcome counts as failed", {"outcome": "weird", "assistant": "x"}, "failed"),
        ("completed without a reply", {"outcome": "completed", "assistant": "  "}, "no_assistant"),
        ("reply that is an error banner", {"outcome": "completed", "assistant": "⚠ API Error: quota exceeded"}, "error_reply")):
    before = len(events(kind="prediction", sid="P2"))
    code, out, _ = np("turn", stdin=dict(turn, source="codex", sid="P2"))
    m = json.loads(out)
    check("turn: %s -> clear, no model request" % name, m["type"] == "clear" and m["session"] == "P2" and m["reason"] == why
          and len(events(kind="prediction", sid="P2")) == before, out)

reply("第一句。第二句")
code, out, _ = np("turn", stdin={"source": "codex", "sid": "P3", "assistant": "做完了。"})
check("turn: a filtered prediction -> clear", json.loads(out)["type"] == "clear" and json.loads(out)["reason"] == "multi_sentence", out)
check("turn: outcome defaults to completed", events(kind="stop", sid="P3")[0]["outcome"] == "completed")

# the user sends the next message while the model is still answering
reply("继续", delay=1.5)
proc = subprocess.Popen(NP + ["turn"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, env=env, cwd=DATA)
proc.stdin.write(json.dumps({"source": "codex", "sid": "P4", "assistant": "做完了，下一步？"}))
proc.stdin.close()
wait_for(lambda: events(kind="stop", sid="P4"), "P4 stop")
np("turn-start", stdin={"source": "codex", "sid": "P4", "prompt": "先不做了"})
m = json.loads(proc.stdout.readline())
proc.wait()
p = events(kind="prediction", sid="P4")
check("turn: overtaken by the next turn -> clear, logged as stale", m["type"] == "clear" and m["reason"] == "stale"
      and p[0].get("stale") is True and p[0]["delivered"] is False, (m, p))
reply("继续")

# paused: nothing is recorded
open(os.path.join(DATA, "disabled"), "w").close()
n = len(open(os.path.join(DATA, "events.jsonl")).read().splitlines())
code, out, _ = np("turn", stdin={"source": "codex", "sid": "P5", "assistant": "做完了。"})
np("turn-start", stdin={"source": "codex", "sid": "P5"})
check("paused: turn answers clear and logs nothing", json.loads(out)["reason"] == "disabled"
      and len(open(os.path.join(DATA, "events.jsonl")).read().splitlines()) == n, out)
os.remove(os.path.join(DATA, "disabled"))
code, out, _ = subprocess.run(NP + ["turn"], input="not json", capture_output=True, text=True, env=env, cwd=DATA).returncode, None, None
r = subprocess.run(NP + ["turn"], input="not json", capture_output=True, text=True, env=env, cwd=DATA)
check("turn: bad input still answers one line", json.loads(r.stdout)["type"] == "clear" and json.loads(r.stdout)["reason"] == "error", r.stdout)

# ------------------------------------------------------------------ report: taken and sent are counted separately
with open(os.path.join(DATA, "events.jsonl"), "a", encoding="utf-8") as log:
    log.write(json.dumps({"v": 1, "kind": "prediction_alt", "ts": t0, "stop_id": sug, "sid": "P1",
                          "source": "codex", "model": "historical-alt", "text": "可以，一起改掉吧", "filter": None}) + "\n")
code, out, err = np("report", "--days", "1", "--show", "3")
check("report: historical alternative appears in model comparison",
      code == 0 and "model comparison, same turns and same context:" in out
      and any(line.split()[:4] == ["historical-alt", "1", "1", "1"] for line in out.splitlines()), err or out)
line = next((l for l in out.splitlines() if l.startswith("taken into the input box")), "")
check("report: 1 taken, and it was then sent nearly as suggested", line.startswith("taken into the input box: 1, of which 1 "), line)
code, out, err = np("status")
check("status: historical alternative counted with no live comparison setting",
      code == 0 and "prediction_alt codex total 1 last24h 1" in " ".join(out.split())
      and "compared in the background" not in out, err or out)
print(out.split("events:")[0].strip().splitlines()[-1] if code == 0 else err)

before = len(request_paths())
code, _, err = np("replay")
check("replay: a new run requires explicit models", code != 0 and "--models a,b" in err
      and "next-prompt compare" not in err and len(request_paths()) == before, err)
code, out, err = np("replay", "--models", "stub,stub-b", "--limit", "1")
stored = events(kind="replay")
check("replay: runs both requested models", code == 0 and "1 turns x 2 models = 2 requests" in out
      and [rec["model_id"] for rec in stored] == ["stub", "stub-b"]
      and request_paths()[before:] == ["/v1/messages"] * 2, err or out)
if stored:
    before = len(request_paths())
    code, out, err = np("replay", "--run", stored[0]["run"])
    check("replay: a stored run needs no model list or new predictions",
          code == 0 and all(model in out for model in ("stub", "stub-b"))
          and events(kind="replay") == stored and len(request_paths()) == before, err or out)

    reply("SAME")
    before = len(request_paths())
    code, out, err = np("replay", "--run", stored[0]["run"], "--judge", "--show")
    judged = events(kind="judge")
    check("replay: identical predictions share one verdict",
          code == 0 and "judged 1 new predictions" in out and len(judged) == 1
          and judged[0]["verdict"] == "SAME" and judged[0]["judge_model"] == "stub"
          and request_paths()[before:] == ["/v1/messages"], err or out)
    before = len(request_paths())
    code, out, err = np("replay", "--run", stored[0]["run"], "--judge")
    check("replay: repeat judging uses cached verdicts",
          code == 0 and "judged 0 new predictions" in out and events(kind="judge") == judged
          and len(request_paths()) == before, err or out)
    reply("可以，一起改掉吧")

# ------------------------------------------------------------------ native suggestion policy
for name in ("GROK_SESSION_ID", "GROK_HOOK_EVENT"):
    env.pop(name, None)
reply("继续")
respect_home = os.path.join(os.path.dirname(DATA), os.path.basename(DATA) + "-respect")
big = json.dumps({"hook_event_name": "Stop", "session_id": "R1", "last_assistant_message": "长" * 100_000}).encode()
proc = subprocess.Popen(NP + ["hook", "--source", "claude"], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL,
                        stderr=subprocess.DEVNULL, env=dict(env, NEXT_PROMPT_HOME=respect_home), cwd=DATA)
try:
    proc.stdin.write(big)
    proc.stdin.close()
    piped = True
except BrokenPipeError:
    piped = False
check("native respect: claude hook drains a >64 KB payload and writes nothing",
      proc.wait() == 0 and piped and len(big) > 65536 and not os.path.exists(respect_home))
n = len(events())
np("hook", "--source", "claude", stdin={"hook_event_name": "UserPromptSubmit", "session_id": "R2", "prompt": "hi", "cwd": DATA})
check("native respect: default claude hook logs nothing", len(events()) == n)

code, out, _ = np("turn", stdin={"source": "claude", "sid": "C1", "host": {"host": "paseo"}, "assistant": "做完了，下一步？"})
check("native policy: claude turn defaults to override for host adapters (Paseo)", code == 0 and json.loads(out)["type"] == "suggestion", out)
before = len(request_paths())
code, out, _ = np("turn-start", stdin={"source": "claude", "sid": "C2", "host": {"native_suggestions": True}, "prompt": "hi"})
code2, out2, _ = np("turn", stdin={"source": "claude", "sid": "C2", "host": {"native_suggestions": True}, "assistant": "做完了，下一步？"})
check("native policy: host native_suggestions=true is respected without writes or model calls",
      json.loads(out) == {"type": "clear", "session": "C2", "reason": "native_respected"}
      and json.loads(out2) == {"type": "clear", "session": "C2", "reason": "native_respected"}
      and not events(sid="C2") and len(request_paths()) == before, (out, out2))

write_config({"native_suggestions": {"claude": "shadow"}})
reply("继续", delay=1.5)
started = time.time()
code, out, _ = np("turn", stdin={"source": "claude", "sid": "C3", "host": {"host": "paseo"}, "assistant": "做完了，下一步？",
                                 "history": [{"role": "user", "content": "跑测试"}, {"role": "assistant", "content": "做完了，下一步？"}]})
check("native shadow: turn answers clear at once", json.loads(out) == {"type": "clear", "session": "C3", "reason": "native_shadow"}
      and time.time() - started < 1.4, (out, time.time() - started))
p = wait_for(lambda: events(kind="prediction", sid="C3"), "the shadow worker's prediction")
check("native shadow: detached worker predicts with host history, marked shadow",
      p[0]["text"] == "继续" and p[0].get("shadow") is True and "delivered" not in p[0] and "notified" not in p[0]
      and p[0]["reader"] == "host" and (last("--source", "claude") or {}).get("sid") != "C3", p)
reply("继续")
np("hook", "--source", "claude", stdin={"hook_event_name": "Stop", "session_id": "C4", "cwd": DATA, "last_assistant_message": "测试都过了。"})
p = wait_for(lambda: events(kind="prediction", sid="C4"), "the shadow hook prediction")
check("native shadow: claude hook predicts silently", p[0].get("shadow") is True and "notified" not in p[0] and "delivered" not in p[0], p)
os.remove(os.path.join(DATA, "config.json"))

code, out, err = np("native")
check("native: inspect shows the Claude default", code == 0 and out.startswith("claude  respect (default hooks/install;"), err or out)
code, out, err = np("native", "claude")
check("native: one argument is a usage error", code == 2, (code, err))
code, out, err = np("native", "claude", "override")
check("native: set prints the effective policy", code == 0 and out == "claude  override  (configured)", err or out)
code, out, err = np("native", "claude", "default")
check("native: default restores the built-in policy", code == 0 and out.startswith("claude  respect (default"), err or out)
os.remove(os.path.join(DATA, "config.json"))

errlog = os.path.join(DATA, "errors.log")
errs = open(errlog).read().strip().splitlines() if os.path.exists(errlog) else []
check("only the deliberate bad-input error in errors.log", len(errs) == 2 and all(" turn " in e for e in errs), errs)
print("\n%s" % ("ALL PASSED" if not check.failed else "%d FAILED" % check.failed))
sys.exit(1 if check.failed else 0)
