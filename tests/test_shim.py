"""The ACP shim driven message by message: what it tells the core, and what it puts on the wire for the host."""
import json, os, sys, time

GO_BINARY = os.environ.get("NP_TEST_GO_BINARY")

SRC, DATA, FAKE = sys.argv[1], sys.argv[2], sys.argv[3]
os.environ.update(NEXT_PROMPT_HOME=DATA, NEXT_PROMPT_BASE_URL="http://127.0.0.1:" + open(os.path.join(FAKE, "port")).read(),
                  NEXT_PROMPT_TOKEN="x", NEXT_PROMPT_MODEL="stub")
failed = 0


def check(name, cond, detail=""):
    global failed
    print(("ok   " if cond else "FAIL ") + name + ("" if cond else "   " + str(detail)))
    failed += 0 if cond else 1


if not GO_BINARY:
    sys.path.insert(0, SRC)
    import next_prompt as core, np_acp_shim as shim_mod

    core.ensure_dirs()
    core.host_info = lambda src: (src, {"host": "test"})
    def reply(text):
        open(os.path.join(FAKE, "reply.txt"), "w", encoding="utf-8").write(text)
        open(os.path.join(FAKE, "delay.txt"), "w").write("0")


    def events(**match):
        return [e for e in core.load_events() if all(e.get(k) == v for k, v in match.items())]


    def j(o):
        return (json.dumps(o, ensure_ascii=False) + "\n").encode()


    class S(shim_mod.Shim):
        def __init__(self, *a):
            self.out = []
            shim_mod.Shim.__init__(self, *a)

        def to_host(self, data):
            self.out.append(json.loads(data))

        def texts(self):
            return [o["params"]["result"]["text"] for o in self.out]


    def connect(supports=True):
        s = S("devin", None, core)
        caps = {"_meta": {"lody": {"promptSuggestions": {"version": 1}}}} if supports else {}
        s.from_host(j({"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": {"clientCapabilities": caps}}))
        r = s.from_agent(j({"jsonrpc": "2.0", "id": 0, "result": {"agentCapabilities": {}}}))
        return s, r


    def turn(s, sid, n, prompt, answer, response):
        """One turn; waits until the shim has logged its end. Returns the wire messages it produced."""
        start, stops = len(s.out), len(events(kind="stop", sid=sid))
        s.from_host(j({"jsonrpc": "2.0", "id": n, "method": "session/prompt", "params": {"sessionId": sid, "prompt": [{"type": "text", "text": prompt}]}}))
        if answer:
            s.from_agent(j({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {
                "sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": answer}}}}))
        s.from_agent(j(dict({"jsonrpc": "2.0", "id": n}, **response)))
        t0 = time.time()
        while time.time() - t0 < 8:
            st = events(kind="stop", sid=sid)
            if len(st) > stops and (st[-1]["skip"] or events(kind="prediction", stop_id=st[-1]["stop_id"])):
                time.sleep(0.15)  # let the delivery after the log line happen
                break
            time.sleep(0.05)
        return s.out[start:]


    s, r = connect()
    check("handshake: capability advertised", r is not None and b"promptSuggestions" in r and s.active)

    reply("一起改掉")
    w = turn(s, "S1", 1, "把安装步骤改成 pnpm", "改好了，要不要把 CI 也改掉？", {"result": {"stopReason": "end_turn"}})
    sid_id = events(kind="stop", sid="S1")[0]["stop_id"]
    check("completed turn: clear at the start, then the suggestion with its id",
          [m["params"]["result"]["text"] for m in w] == [None, "一起改掉"] and w[1]["params"].get("suggestionId") == sid_id
          and all(m["method"] == "_lody/session/prompt_suggestion" and m["params"]["sessionId"] == "S1" for m in w), w)
    check("clear carries no suggestion id", "suggestionId" not in w[0]["params"])
    p = events(kind="prediction", sid="S1")
    check("core logged it as delivered", len(p) == 1 and p[0]["delivered"] is True and p[0]["text"] == "一起改掉", p)
    check("prompt recorded by the core", [e["prompt"] for e in events(kind="prompt", sid="S1")] == ["把安装步骤改成 pnpm"])

    w = turn(s, "S1", 2, "一起改掉", "正在改…", {"result": {"stopReason": "cancelled"}})
    st = events(kind="stop", sid="S1")[-1]
    check("cancelled turn: reported, no prediction, host told to clear", st["outcome"] == "cancelled" and st["skip"] == "cancelled"
          and len(events(kind="prediction", sid="S1")) == 1 and [m["params"]["result"]["text"] for m in w] == [None, None], (st, w))

    w = turn(s, "S1", 3, "再试一次", "", {"error": {"code": -32000, "message": "quota"}})
    st = events(kind="stop", sid="S1")[-1]
    check("turn that ends in an RPC error: reported as failed", st["outcome"] == "failed" and st["reason"] == "error"
          and [m["params"]["result"]["text"] for m in w] == [None, None], (st, w))

    w = turn(s, "S1", 4, "继续", "⚠ API Error: account disabled", {"result": {"stopReason": "end_turn"}})
    check("error banner as the reply: the core declines", events(kind="stop", sid="S1")[-1]["skip"] == "error_reply"
          and [m["params"]["result"]["text"] for m in w] == [None, None], w)

    reply("好了，继续")
    shown = []
    for n in (5, 6, 7):
        w = turn(s, "S1", n, "第 %d 轮" % n, "做完了，要不要继续下一步？", {"result": {"stopReason": "end_turn"}})
        shown.append(w[-1]["params"]["result"]["text"])
    check("the same line twice in a row reaches Lody as different text", shown == ["好了，继续", "好了，继续 ", "好了，继续"], shown)
    check("the log keeps the text as predicted", [e["text"] for e in events(kind="prediction", sid="S1")][-3:] == ["好了，继续"] * 3)

    wrapped = "<t3_code_instructions>\n## T3 Code interaction mode: Default\n" + "x" * 5000 + "\n</t3_code_instructions>\n\n<user_request>\n接着做第 2 项\n</user_request>"
    turn(s, "S2", 8, wrapped, "第 2 项做完了。", {"result": {"stopReason": "end_turn"}})
    check("T3 Code's wrapper is removed from the recorded prompt", events(kind="prompt", sid="S2")[0]["prompt"] == "接着做第 2 项")

    # a turn overtaken inside the shim: the old turn's response arrives after the new prompt went out
    n0 = len(s.out)
    s.from_host(j({"jsonrpc": "2.0", "id": 20, "method": "session/prompt", "params": {"sessionId": "S3", "prompt": [{"type": "text", "text": "第一问"}]}}))
    s.from_host(j({"jsonrpc": "2.0", "id": 21, "method": "session/prompt", "params": {"sessionId": "S3", "prompt": [{"type": "text", "text": "第二问"}]}}))
    s.from_agent(j({"jsonrpc": "2.0", "id": 20, "result": {"stopReason": "cancelled"}}))
    time.sleep(0.4)
    check("a response for a turn that is no longer the latest is ignored", not events(kind="stop", sid="S3")
          and [m["params"]["result"]["text"] for m in s.out[n0:]] == [None, None])

    # a host that did not ask for suggestions gets none of our bytes, but the turns are still logged
    s2, r2 = connect(supports=False)
    check("no capability from the host: initialize result untouched", r2 is None and not s2.active)
    reply("提交吧")
    w = turn(s2, "S4", 1, "跑下测试", "测试过了。", {"result": {"stopReason": "end_turn"}})
    p = events(kind="prediction", sid="S4")
    check("nothing on the wire, prediction logged as not delivered", w == [] and len(p) == 1 and p[0]["delivered"] is False, (w, p))

# ---------------------------------------------------------------- bin/np-acp: any command as an ACP agent
import shutil, subprocess, tempfile
NP_ACP = os.path.join(SRC, "bin", "np-acp")
if not GO_BINARY:
    check("bin/np-acp is executable", os.access(NP_ACP, os.X_OK) and (os.stat(NP_ACP).st_mode & 0o777) == 0o755)

    check("--source derivation",
          [shim_mod.default_source("/usr/local/bin/npx", a) for a in (
              ["-y", "@scope/pkg@1.2"], ["--prefer-offline", "-y", "cline@3.0.75"], ["--registry=https://r.example", "-y", "@a/b"],
              ["--registry", "https://r.example", "--prefer-offline", "-y", "plain"], ["-p", "@x/helper", "real-bin"], ["-y"])]
          == ["pkg", "cline", "b", "plain", "real-bin", "npx"]
          and shim_mod.default_source("uvx", ["fast-agent-acp==0.1.0", "-x"]) == "fast-agent-acp"
          and shim_mod.default_source("uvx", ["--from", "fast-agent-mcp", "fast-agent-acp"]) == "fast-agent-acp"
          and shim_mod.default_source("/opt/agents/my-agent", ["--acp"]) == "my-agent"
          and shim_mod.default_source("goose", ["--acp=true"]) == "goose")
    check("argument parsing: --source, --source=, optional --",
          shim_mod.parse_np_acp(["--source", "g", "--", "goose", "--acp=true"]) == ("g", "goose", ["--acp=true"])
          and shim_mod.parse_np_acp(["--source", "g", "goose", "--", "x"]) == ("g", "goose", ["--", "x"])
          and shim_mod.parse_np_acp(["--source=g", "goose"]) == ("g", "goose", [])
          and shim_mod.parse_np_acp(["--", "--source", "x"]) == (None, "--source", ["x"])
          and shim_mod.parse_np_acp([]) == (None, None, []))

T = tempfile.mkdtemp(prefix="np-acp-")
B1, B2, HOMED, LODYD = (os.path.join(T, n) for n in ("b1", "b2", "home", "lody"))
for d in (B1, B2, HOMED, os.path.join(HOMED, ".lody", "npm-cache"), os.path.join(LODYD, "npm-cache")):
    os.makedirs(d)
if GO_BINARY:
    # Invoke by argv[0]. The default Python path above still exercises its existing entry point.
    NP_ACP = os.path.join(T, "np-acp")
    os.symlink(GO_BINARY, NP_ACP)


def script(path, body):
    open(path, "w", encoding="utf-8").write("#!/bin/sh\n" + body + "\n")
    os.chmod(path, 0o755)
    return path


# echoes its name, argv one per line and the npm cache env; exits with $NP_ACP_EXIT
ECHO = ('printf "%%s\\n" "%s" "$@"; echo "cache=${npm_config_cache:-}|${NPM_CONFIG_CACHE:-}"; '
        'echo "shim=${NEXT_PROMPT_SHIM:-}"; exit ${NP_ACP_EXIT:-0}')
os.symlink(NP_ACP, os.path.join(B1, "np-acp"))                    # np-acp itself first on PATH
script(os.path.join(B1, "agent"), "# next-prompt: launcher for Lody's agent\nexit 99")   # one of our launchers
script(os.path.join(B2, "agent"), ECHO % "b2-agent")
script(os.path.join(B2, "npx"), ECHO % "npx")
script(os.path.join(HOMED, "tilde-agent"), ECHO % "tilde")
base_env = {k: v for k, v in os.environ.items() if not k.startswith(("NEXT_PROMPT", "NP_SHADOW", "LODY_", "npm_config", "NPM_CONFIG"))}
base_env.update(HOME=HOMED, PATH=os.pathsep.join((B1, B2, "/usr/bin", "/bin")), NEXT_PROMPT_HOME=os.path.join(T, "data"))


def np_acp(*args, **extra):
    r = subprocess.run([NP_ACP] + list(args), capture_output=True, env=dict(base_env, **extra), timeout=20)
    return r.returncode, r.stdout.decode("utf-8").splitlines(), r.stderr.decode("utf-8")


code, out, _ = np_acp("agent", "--version")
check("bare name: found on PATH, skipping np-acp itself and next-prompt launchers", code == 0 and out[:2] == ["b2-agent", "--version"], out)
code, out, _ = np_acp("--source", "x", "--", "~/tilde-agent", "--help")
check("`~/` command is expanded", code == 0 and out[:2] == ["tilde", "--help"], out)
code, out, _ = np_acp("--", "agent", "带 空格 的参数", "中文", "--version", NP_ACP_EXIT="3")
check("argv kept verbatim (spaces, UTF-8) and the exit code passed back",
      code == 3 and out[:4] == ["b2-agent", "带 空格 的参数", "中文", "--version"], (code, out))
code, out, _ = np_acp("npx", "-y", "@scope/pkg@1.2", "--version")
want = os.path.join(HOMED, ".lody", "npm-cache")
check("npx: Lody's npm cache (~/.lody/npm-cache) is set for the child", code == 0 and "cache=%s|%s" % (want, want) in out, out)
code, out, _ = np_acp("npx", "-y", "pkg", "--version", LODY_DATA_DIR=LODYD)
want = os.path.join(LODYD, "npm-cache")
check("npx: $LODY_DATA_DIR/npm-cache wins over ~/.lody", "cache=%s|%s" % (want, want) in out, out)
code, out, _ = np_acp("npx", "-y", "pkg", "--version", npm_config_cache="/mine")
check("npx: a cache the user chose is kept", "cache=/mine|" in out, out)
code, out, _ = np_acp("npx", "-y", "pkg", "--version", LODY_DATA_DIR=os.path.join(T, "no-such"))
check("npx: no cache env when Lody's npm-cache does not exist", "cache=|" in out, out)
code, out, _ = np_acp("agent", "--version")
check("non-npx command gets no npm cache env", "cache=|" in out, out)
code, out, err = np_acp("no-such-agent", "acp")
check("missing command: 127 and a message", code == 127 and err == "np-acp: command not found: no-such-agent\n", (code, err))
code, out, err = np_acp("--source", "x", "--", os.path.join(T, "nope"))
check("missing path: 127", code == 127 and "np-acp: command not found:" in err, (code, err))
code, out, err = np_acp()
check("no command: 127 with usage", code == 127 and err.startswith("np-acp: command not found:") and "usage:" in err, (code, err))
code, out, _ = np_acp("agent", "acp", NEXT_PROMPT_SHIM="1")
check("NEXT_PROMPT_SHIM: exec'd straight through", code == 0 and out[:2] == ["b2-agent", "acp"] and "shim=1" in out, out)
code, out, _ = np_acp("agent", NEXT_PROMPT_DISABLE="1")
check("NEXT_PROMPT_DISABLE: exec'd straight through", code == 0 and out == ["b2-agent", "cache=|", "shim="], out)
# always as an ACP session: with no `acp` argument the agent runs behind the shim (it sees NEXT_PROMPT_SHIM=1)
p = subprocess.run([NP_ACP, "agent"], input=b"", capture_output=True, env=dict(base_env, NP_ACP_EXIT="5"), timeout=20)
check("--always semantics: an agent without `acp` runs behind the shim; exit code passed back",
      p.returncode == 5 and b"shim=1" in p.stdout, (p.returncode, p.stdout))
script(os.path.join(B2, "sleeper"), "kill -TERM $$")
p = subprocess.run([NP_ACP, "sleeper"], input=b"", capture_output=True, env=base_env, timeout=20)
check("the agent's signal is passed back", p.returncode == -15, p.returncode)
shutil.rmtree(T)

errlog = os.path.join(DATA, "errors.log")
check("no errors logged", not os.path.exists(errlog), open(errlog).read() if os.path.exists(errlog) else "")
print("\n%s" % ("ALL PASSED" if not failed else "%d FAILED" % failed))
sys.exit(1 if failed else 0)
