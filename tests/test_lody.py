"""The launcher in Lody's managed runtime directory, against a fake ~/.lody/agent-binaries."""
import fcntl, json, os, platform, shutil, subprocess, sys
from concurrent.futures import ThreadPoolExecutor, TimeoutError
from threading import Event
from unittest.mock import patch

SRC, WORK = sys.argv[1], sys.argv[2]
GO_BINARY = os.environ.get("NP_TEST_GO_BINARY")
# Lody names its platform directories after Node (agent-binaries: darwin-arm64, linux-x64) and after
# uname (acp-bin: darwin-aarch64, linux-x86_64). Fixtures use this host's names; next-prompt globs over them.
MACHINE = platform.machine().lower()
LODY_PLATFORM = sys.platform + "-" + {"aarch64": "arm64", "x86_64": "x64", "amd64": "x64"}.get(MACHINE, MACHINE)
ACP_PLATFORM = sys.platform + "-" + {"arm64": "aarch64", "amd64": "x86_64"}.get(MACHINE, MACHINE)
ROOT = os.path.join(WORK, "agent-binaries")
HOMEDIR = os.path.join(WORK, "home")
os.makedirs(HOMEDIR, exist_ok=True)
env = {k: v for k, v in os.environ.items() if not k.startswith(("NEXT_PROMPT", "NP_SHADOW", "LODY_"))}
env.update(HOME=HOMEDIR, NEXT_PROMPT_HOME=os.path.join(WORK, "data"), NEXT_PROMPT_LODY_RUNTIMES=ROOT)
if GO_BINARY:
    env["LODY_DATA_DIR"] = os.path.join(WORK, "lody")
failures = []


def check(ok, what):
    print(("ok   " if ok else "FAIL ") + what)
    if not ok:
        failures.append(what)


def np(src, *args, stdin=None, run_env=env):
    if GO_BINARY and src != SRC:
        binary = os.path.join(src, "next-prompt")
        shutil.copy2(GO_BINARY, binary)
        try:
            return subprocess_result([binary], args, stdin, run_env)
        finally:
            os.unlink(binary)
    prefix = [GO_BINARY] if GO_BINARY else [sys.executable, "-I", os.path.join(src, "next_prompt.py")]
    return subprocess_result(prefix, args, stdin, run_env)


def subprocess_result(prefix, args, stdin, run_env):
    r = subprocess.run(prefix + list(args),
                       input=stdin, capture_output=True, text=True, env=run_env)
    return r.returncode, r.stdout + r.stderr


def fake_runtime(version, body="echo real-devin-$1"):
    d = os.path.join(ROOT, "devin", version, LODY_PLATFORM)
    os.makedirs(os.path.join(d, "bin"), exist_ok=True)
    json.dump({"schemaVersion": 1, "runtimeName": "devin", "runtimeVersion": version, "command": "bin/devin"},
              open(os.path.join(d, "metadata.json"), "w"))
    open(os.path.join(d, ".lody-complete"), "w").close()
    path = os.path.join(d, "bin", "devin")
    open(path, "w").write("#!/bin/sh\n%s\n" % body)
    os.chmod(path, 0o755)
    return path


def run(path, *args, **extra):
    r = subprocess.run([path] + list(args), capture_output=True, text=True, env=dict(env, **extra))
    return r.returncode, r.stdout.strip()


def is_launcher(path):
    return "next-prompt: launcher" in open(path, errors="replace").read(400)


p1 = fake_runtime("1.0")
original = open(p1).read()
ino = os.stat(p1).st_ino
incomplete = fake_runtime("0.9")
os.unlink(os.path.join(os.path.dirname(os.path.dirname(incomplete)), ".lody-complete"))

code, out = np(SRC, "install", "--only", "lody")
check(code == 0 and "launcher installed" in out, "install --only lody wraps the managed runtime")
check(is_launcher(p1), "the command Lody launches is now the launcher")
check(os.stat(p1 + ".next-prompt-orig").st_ino == ino and open(p1 + ".next-prompt-orig").read() == original,
      "the original is kept next to it as the same file (hard link)")
check(not is_launcher(incomplete), "an install without Lody's completion marker is left alone")
check(not os.listdir(HOMEDIR), "no hook file under HOME was touched by --only lody")
check(run(p1, "--version") == (0, "real-devin---version"), "a non-ACP call goes straight to the original")
check(run(p1, "acp", NEXT_PROMPT_DISABLE="1") == (0, "real-devin-acp"), "switched off, the launcher runs the original")

if GO_BINARY:
    result = subprocess.run([GO_BINARY, "acp-shim", "--real", os.path.join(ROOT, "devin", "*", "*", "bin", "devin"),
                             "--", "--version"], env=env, capture_output=True, text=True, timeout=5)
    check(result.returncode == 0 and result.stdout.strip() == "real-devin---version",
          "the Go ACP command resolves the wrapped runtime to its original")
else:
    sys.path.insert(0, SRC)
    import np_acp_shim
    import next_prompt as core
    check(np_acp_shim.resolve_real(os.path.join(ROOT, "devin", "*", "*", "bin", "devin")) == p1 + ".next-prompt-orig",
          "the adapter's own wrapper resolves to the original, not to the launcher")

code, out = np(SRC, "install", "--only", "lody")
check("already wrapped" in out and is_launcher(p1), "installing again changes nothing")

# Lody installs a new version: the next hook run wraps it
p2 = fake_runtime("2.0")
np(SRC, "hook", "--source", "claude", stdin="{}")
check(is_launcher(p2), "a version installed later is wrapped by the next hook run")

# Pause a hook after it reads the unwrapped entry. An install from another data directory shares the runtime.
concurrent_path = fake_runtime("4.0")
concurrent_orig = concurrent_path + ".next-prompt-orig"
with open(concurrent_path) as f:
    concurrent_contents = f.read()
concurrent_inode = os.stat(concurrent_path).st_ino
if GO_BINARY:
    lock = open(os.path.join(WORK, ".next-prompt-lody-sync.lock"), "a")
    with lock, ThreadPoolExecutor(max_workers=2) as pool:
        fcntl.flock(lock, fcntl.LOCK_EX)
        first = pool.submit(np, SRC, "hook", "--source", "claude", stdin="{}")
        second = pool.submit(np, SRC, "install", "--only", "lody",
                             run_env=dict(env, NEXT_PROMPT_HOME=os.path.join(WORK, "other-data")))
        try:
            first.result(timeout=0.25)
            serialized = False
        except TimeoutError:
            serialized = not second.done()
        finally:
            fcntl.flock(lock, fcntl.LOCK_UN)
        started, _ = first.result(timeout=5)
        installed, _ = second.result(timeout=5)
    check(serialized and started == installed == 0 and is_launcher(concurrent_path)
          and os.stat(concurrent_orig).st_ino == concurrent_inode and open(concurrent_orig).read() == concurrent_contents,
          "two Go syncs sharing the runtime wait on the common fcntl lock and preserve the original inode")
    with open(concurrent_path, "a") as old:
        old.write("# legacy fixture\n")
    code, output = np(SRC, "install", "--only", "lody")
    check(code == 0 and "launcher updated" in output and "# legacy fixture" not in open(concurrent_path).read()
          and os.stat(concurrent_orig).st_ino == concurrent_inode,
          "Go atomically updates an existing launcher and preserves its original")
else:
    read_entry, resume = Event(), Event()
    read_launcher = core._is_launcher


    def pause_first_check(path):
        launcher = read_launcher(path)
        if path == concurrent_path and not read_entry.is_set():
            read_entry.set()
            if not resume.wait(timeout=5):
                raise TimeoutError("timed out waiting to resume the first hook")
        return launcher


    def sync_runtime():
        return list(core.lody_sync())


    data = env["NEXT_PROMPT_HOME"]
    with patch.multiple(core, DATA=data, CONFIG=os.path.join(data, "config.json"),
                        _is_launcher=pause_first_check, lody_runtime_root=lambda: ROOT,
                        lody_acp_bin_root=lambda: os.path.join(WORK, "acp-bin")):
        with ThreadPoolExecutor(max_workers=2) as pool:
            first = pool.submit(sync_runtime)
            try:
                if not read_entry.wait(timeout=5):
                    raise TimeoutError("first hook did not inspect the runtime")
                second = pool.submit(np, SRC, "install", "--only", "lody",
                                     run_env=dict(env, NEXT_PROMPT_HOME=os.path.join(WORK, "other-data")))
                try:
                    second.result(timeout=1)
                    serialized = False
                except TimeoutError:
                    serialized = True
            finally:
                resume.set()
            changes = first.result(timeout=5)
            installed, install_output = second.result(timeout=5)

    check(serialized and len(changes) == 1 and "launcher installed" in changes[0]
          and installed == 0 and "already wrapped" in install_output
          and is_launcher(concurrent_path) and os.stat(concurrent_orig).st_ino == concurrent_inode
          and open(concurrent_orig).read() == concurrent_contents,
          "concurrent syncs with separate configs keep one launcher and the original runtime")

    with patch.object(core, "_is_launcher", side_effect=[False, True]):
        check(core.lody_wrap("devin", concurrent_path) is None and os.stat(concurrent_orig).st_ino == concurrent_inode,
              "a launcher detected before linking leaves the original backup intact")

# Lody repairs 1.0 by extracting a fresh copy over the launcher
os.unlink(p1)
open(p1, "w").write("#!/bin/sh\necho repaired-$1\n"); os.chmod(p1, 0o755)
np(SRC, "hook", "--source", "claude", stdin="{}")
check(is_launcher(p1) and run(p1, "--version") == (0, "repaired---version"), "a repaired copy is wrapped again, the stale original replaced")

code, out = np(SRC, "status")
check("Lody devin" in out and "NOT WRAPPED" not in out, "status lists the launchers")

# without next-prompt the launcher still starts the agent
lonely = os.path.join(WORK, "lonely"); os.makedirs(lonely)
shutil.copy(os.path.join(SRC, "next_prompt.py"), lonely)
p3 = fake_runtime("3.0")
np(lonely, "install", "--only", "lody")
check(is_launcher(p3) and run(p3, "acp") == (0, "real-devin-acp"), "with the adapter gone, the launcher runs the original")

# Antigravity: command "agy" at the top of the version directory
ad = os.path.join(ROOT, "antigravity", "1.5", LODY_PLATFORM); os.makedirs(ad)
json.dump({"schemaVersion": 1, "runtimeName": "antigravity", "runtimeVersion": "1.5", "command": "agy"}, open(os.path.join(ad, "metadata.json"), "w"))
open(os.path.join(ad, ".lody-complete"), "w").close()
pa = os.path.join(ad, "agy"); open(pa, "w").write('#!/bin/sh\necho "${NEXT_PROMPT_SHIM:-0}:real-agy-$*"\n'); os.chmod(pa, 0o755)
np(SRC, "install", "--only", "lody")
check(is_launcher(pa) and "--source agy" in open(pa).read() and run(pa, "--version") == (0, "0:real-agy---version"),
      "Lody's Antigravity gets a launcher that reports as agy")
check(run(pa, "acp", "--login") == (0, "0:real-agy-acp --login"), "acp --login bypasses the shim and runs the original")
check(run(pa, "acp", NEXT_PROMPT_SHIM="1") == (0, "1:real-agy-acp"), "a child spawned inside a shimmed agent is not wrapped twice")

NODE = shutil.which("node")
FAKE = sys.argv[3] if len(sys.argv) > 3 else None
if NODE and FAKE:
    port = open(os.path.join(FAKE, "port")).read().strip()
    acp_env = dict(env, NEXT_PROMPT_BASE_URL="http://127.0.0.1:" + port, NEXT_PROMPT_TOKEN="x", NEXT_PROMPT_MODEL="stub")
    open(os.path.join(FAKE, "reply.txt"), "w", encoding="utf-8").write("继续")
    open(os.path.join(FAKE, "delay.txt"), "w").write("0")

    ACP_AGENT_JS = """import { createInterface } from "node:readline";
import { tag } from "./helper.js";
const args = process.argv.slice(2);
if (args.includes("--login") || args.includes("--list-extensions") || args.includes("--version")) {
  console.log(tag + ":" + args.join(" "));
  process.exit(0);
}
const rl = createInterface({ input: process.stdin, crlfDelay: Infinity });
for await (const line of rl) {
  if (!line.trim()) continue;
  const msg = JSON.parse(line);
  if (msg.method === "initialize") {
    console.log(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { agentCapabilities: {} } }));
  } else if (msg.method === "session/prompt") {
    const sid = msg.params.sessionId;
    console.log(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: {
      sessionId: sid, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "已经改好了，下一步？" } }
    } }));
    console.log(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { stopReason: "end_turn" } }));
  }
}
"""

    def acp_roundtrip(cmd_argv, sid):
        p = subprocess.Popen(cmd_argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                             text=True, env=acp_env)
        msgs = []
        try:
            p.stdin.write(json.dumps({"jsonrpc": "2.0", "id": 1, "method": "initialize",
                                      "params": {"clientCapabilities": {"_meta": {"lody": {"promptSuggestions": {"version": 1}}}}}}) + "\n")
            p.stdin.flush()
            init_line = p.stdout.readline()
            if init_line.strip():
                msgs.append(json.loads(init_line))
            p.stdin.write(json.dumps({"jsonrpc": "2.0", "id": 2, "method": "session/prompt",
                                      "params": {"sessionId": sid, "prompt": [{"type": "text", "text": "修一下这里"}]}}) + "\n")
            p.stdin.flush()
            while len(msgs) < 5:
                line = p.stdout.readline()
                if not line:
                    break
                if line.strip().startswith("{"):
                    m = json.loads(line)
                    msgs.append(m)
                    if m.get("method") == "_lody/session/prompt_suggestion" and (m.get("params", {}).get("result") or {}).get("text"):
                        break
            p.stdin.close()
            rc = p.wait(timeout=5)
        finally:
            if p.poll() is None:
                p.kill()
        return rc, msgs

    # Kimi Code: platformArch "node", ESM .mjs entry, Lody runs `node main.mjs acp`
    kd = os.path.join(ROOT, "kimi-code", "2.7.3", "node")
    os.makedirs(os.path.join(kd, "package", "dist"), exist_ok=True)
    json.dump({"name": "@moonshot-ai/kimi-code", "type": "module"}, open(os.path.join(kd, "package", "package.json"), "w"))
    json.dump({"schemaVersion": 1, "runtimeName": "kimi-code", "runtimeVersion": "2.7.3",
               "platformArch": "node", "command": "package/dist/main.mjs"}, open(os.path.join(kd, "metadata.json"), "w"))
    open(os.path.join(kd, ".lody-complete"), "w").close()
    open(os.path.join(kd, "package", "dist", "helper.js"), "w").write('export const tag = "real-kimi";\n')
    pk = os.path.join(kd, "package", "dist", "main.mjs")
    open(pk, "w").write(ACP_AGENT_JS); os.chmod(pk, 0o755)
    kino = os.stat(pk).st_ino

    # Pi: platformArch "node", ESM .js entry (mode 0644, not +x), Lody runs `node index.js [-e ...]` with no `acp` subcommand
    pd = os.path.join(ROOT, "pi", "0.2.0", "node")
    os.makedirs(os.path.join(pd, "package", "dist"), exist_ok=True)
    json.dump({"name": "acp-extension-pi", "type": "module"}, open(os.path.join(pd, "package", "package.json"), "w"))
    json.dump({"schemaVersion": 1, "runtimeName": "pi", "runtimeVersion": "0.2.0",
               "platformArch": "node", "command": "package/dist/index.js"}, open(os.path.join(pd, "metadata.json"), "w"))
    open(os.path.join(pd, ".lody-complete"), "w").close()
    open(os.path.join(pd, "package", "dist", "helper.js"), "w").write('export const tag = "real-pi";\n')
    pp = os.path.join(pd, "package", "dist", "index.js")
    open(pp, "w").write(ACP_AGENT_JS); os.chmod(pp, 0o644)
    pino = os.stat(pp).st_ino

    # Binary ACP Registry (`~/.lody/acp-bin/<id>/<ver>/<platform>/`): no metadata.json, varied CLI args
    ACP_BIN = os.path.join(WORK, "acp-bin")
    ACP_SH = """#!/bin/sh
if [ "$1" = "--version" ]; then echo "real-%s"; exit 0; fi
exec "%s" "%s" "$@"
"""
    # Runner script for shell-based fake ACP binary
    helper_dir = os.path.join(WORK, "bin-agent"); os.makedirs(helper_dir, exist_ok=True)
    json.dump({"type": "module"}, open(os.path.join(helper_dir, "package.json"), "w"))
    open(os.path.join(helper_dir, "helper.js"), "w").write('export const tag = "bin";\n')
    agent_js = os.path.join(helper_dir, "agent.mjs"); open(agent_js, "w").write(ACP_AGENT_JS)

    def fake_acp_bin(agent_id, rel_cmd, extra_files=()):
        d = os.path.join(ACP_BIN, agent_id, "1.0.0", ACP_PLATFORM)
        p = os.path.join(d, rel_cmd)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        open(os.path.join(d, ".lody-complete"), "w").close()
        open(p, "w").write(ACP_SH % (agent_id, NODE, agent_js)); os.chmod(p, 0o755)
        for rel, mode in extra_files:
            ep = os.path.join(d, rel)
            os.makedirs(os.path.dirname(ep), exist_ok=True)
            open(ep, "w").write("#!/bin/sh\necho helper\n"); os.chmod(ep, mode)
        return p

    pr_amp = fake_acp_bin("amp-acp", "amp-acp")  # launched with zero args
    pr_auto = fake_acp_bin("autohand", "autohand")  # launched with `--acp`
    pr_kiro = fake_acp_bin("kiro", "kirocli/bin/kiro-cli", extra_files=[("kirocli/bin/kiro-helper", 0o755)])
    pr_skip_devin = fake_acp_bin("devin", "bin/devin")  # excluded built-in ID in acp-bin: left alone
    pr_ambig = fake_acp_bin("mystery", "alpha", extra_files=[("beta", 0o755)])  # ambiguous: left alone

    code, out = np(SRC, "install", "--only", "lody")
    check(is_launcher(pk) and os.stat(os.path.join(kd, "package", "dist", "main.next-prompt-orig.mjs")).st_ino == kino,
          "Kimi's Node .mjs entry is wrapped with a JS launcher and keeps its .mjs extension on the original")
    check(is_launcher(pp) and os.stat(os.path.join(pd, "package", "dist", "index.next-prompt-orig.js")).st_ino == pino,
          "Pi's Node .js entry is wrapped with a JS launcher and keeps its .js extension on the original")
    check(is_launcher(pr_amp) and is_launcher(pr_auto) and is_launcher(pr_kiro),
          "binary ACP Registry installs under acp-bin are wrapped")
    check(not is_launcher(pr_skip_devin), "excluded built-in IDs under acp-bin are left alone")
    check(not is_launcher(pr_ambig), "ambiguous multi-binary acp-bin directories are left alone")

    # End-to-end ACP suggestions through Node launchers and acp-bin launchers
    rc, msgs = acp_roundtrip([NODE, pk, "acp"], "S-kimi")
    sugs = [m["params"]["result"]["text"] for m in msgs if m.get("method") == "_lody/session/prompt_suggestion"]
    check(rc == 0 and any("promptSuggestions" in json.dumps(m) for m in msgs if m.get("id") == 1) and sugs == [None, "继续"],
          "Kimi (`node main.mjs acp`) advertises promptSuggestions and delivers the predicted ghost text")

    rc, msgs = acp_roundtrip([NODE, pp, "-e", "/tmp/ext.js"], "S-pi")
    sugs = [m["params"]["result"]["text"] for m in msgs if m.get("method") == "_lody/session/prompt_suggestion"]
    check(rc == 0 and sugs == [None, "继续"],
          "Pi (`node index.js -e ...`, no `acp` subcommand) delivers the predicted ghost text")

    rc, msgs = acp_roundtrip([pr_amp], "S-amp")
    sugs = [m["params"]["result"]["text"] for m in msgs if m.get("method") == "_lody/session/prompt_suggestion"]
    check(rc == 0 and sugs == [None, "继续"],
          "binary ACP Registry agent with no CLI args (`amp-acp`) delivers ghost text")

    rc, msgs = acp_roundtrip([pr_auto, "--acp"], "S-auto")
    sugs = [m["params"]["result"]["text"] for m in msgs if m.get("method") == "_lody/session/prompt_suggestion"]
    check(rc == 0 and sugs == [None, "继续"],
          "binary ACP Registry agent with `--acp` (`autohand`) delivers ghost text")

    # Non-ACP invocations pass straight through without touching ACP stdio
    r_login = subprocess.run([NODE, pk, "acp", "--login"], capture_output=True, text=True, env=acp_env)
    check(r_login.returncode == 0 and r_login.stdout.strip() == "real-kimi:acp --login",
          "Kimi `acp --login` bypasses the shim")
    r_ext = subprocess.run([NODE, pp, "--list-extensions"], capture_output=True, text=True, env=acp_env)
    check(r_ext.returncode == 0 and r_ext.stdout.strip() == "real-pi:--list-extensions",
          "Pi `--list-extensions` bypasses the shim")
    r_ver = subprocess.run([pr_amp, "--version"], capture_output=True, text=True, env=acp_env)
    check(r_ver.returncode == 0 and r_ver.stdout.strip() == "real-amp-acp",
          "acp-bin `--version` bypasses the shim")

    # Missing shim fallback on JS launcher: still imports original cleanly
    pk_lonely = os.path.join(WORK, "lonely-js", "kimi-code", "2.7.3", "node")
    os.makedirs(os.path.join(pk_lonely, "package", "dist"), exist_ok=True)
    json.dump({"type": "module"}, open(os.path.join(pk_lonely, "package", "package.json"), "w"))
    json.dump({"schemaVersion": 1, "runtimeName": "kimi-code", "runtimeVersion": "2.7.3",
               "platformArch": "node", "command": "package/dist/main.mjs"}, open(os.path.join(pk_lonely, "metadata.json"), "w"))
    open(os.path.join(pk_lonely, ".lody-complete"), "w").close()
    open(os.path.join(pk_lonely, "package", "dist", "helper.js"), "w").write('export const tag = "lonely-kimi";\n')
    pk_l = os.path.join(pk_lonely, "package", "dist", "main.mjs")
    open(pk_l, "w").write(ACP_AGENT_JS)
    np(lonely, "install", "--only", "lody",
       run_env=dict(env, NEXT_PROMPT_LODY_RUNTIMES=os.path.join(WORK, "lonely-js")))
    r_lonely = subprocess.run([NODE, pk_l, "--version"], capture_output=True, text=True, env=acp_env)
    check(is_launcher(pk_l) and r_lonely.returncode == 0 and r_lonely.stdout.strip() == "lonely-kimi:--version",
          "with the adapter gone, the JS launcher imports the original directly")

    code, out = np(SRC, "status")
    check(all(s in out for s in ("kimi", "pi", "amp-acp", "autohand", "kiro")) and "NOT WRAPPED" not in out,
          "status lists Kimi, Pi, and acp-bin launchers")

code, out = np(SRC, "uninstall", "--only", "lody")
check(not is_launcher(pa), "uninstall puts Antigravity back too")
if NODE and FAKE:
    check(all(not is_launcher(p) for p in (pk, pp, pr_amp, pr_auto, pr_kiro)),
          "uninstall puts Kimi, Pi, and acp-bin originals back")
    check(os.stat(pk).st_ino == kino and os.stat(pp).st_ino == pino and (os.stat(pp).st_mode & 0o777) == 0o644,
          "restored JS files have their original inode and mode")
    for d in (os.path.dirname(pk), os.path.dirname(pp), os.path.dirname(pr_amp), os.path.dirname(pr_kiro)):
        check(not [f for f in os.listdir(d) if "next-prompt" in f], "no next-prompt files left in " + os.path.basename(d))
check(all(not is_launcher(p) for p in (p1, p2, p3)), "uninstall puts every original back")
check(open(p2).read() == "#!/bin/sh\necho real-devin-$1\n", "the restored file is the original")
check(os.stat(concurrent_path).st_ino == concurrent_inode and open(concurrent_path).read() == concurrent_contents
      and not os.path.exists(concurrent_orig), "uninstall restores the original after concurrent syncs")
check(not [f for f in os.listdir(os.path.dirname(p1)) if "next-prompt" in f], "nothing of ours is left in Lody's directory")
np(SRC, "hook", "--source", "claude", stdin="{}")
check(not is_launcher(p1), "after uninstall a hook run does not wrap again")

# ---------------------------------------------------------------- acp-bin: the explicit command table, with decoys
def bin_dir(root, agent_id, files):
    """acp-bin/<id>/<ver>/<platform>/ with `files` {relpath: mode}; returns the platform directory."""
    d = os.path.join(root, agent_id, "1.0.0", ACP_PLATFORM)
    os.makedirs(d, exist_ok=True)
    open(os.path.join(d, ".lody-complete"), "w").close()
    for rel, mode in files.items():
        p = os.path.join(d, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        open(p, "w").write("#!/bin/sh\necho %s\n" % rel)
        os.chmod(p, mode)
    return d


if not GO_BINARY:
    TB = os.path.join(WORK, "table-acp-bin")
    check(sorted(core.LODY_ACP_BIN_CMD) == sorted((
        "amp-acp", "autohand", "cortex-code", "corust-agent", "crow-cli", "harn", "kimchi", "kiro", "muse-code",
        "opencode-v2", "poolside", "vtcode")) and not set(core.LODY_ACP_BIN_CMD) & core.LODY_ACP_BIN_SKIP,
          "the command table lists the 12 binary-only registry IDs, none of them excluded")
    d = bin_dir(TB, "poolside", {"pool-darwin-arm64": 0o755, "helper": 0o755, "bin/pool": 0o755, "libpool.dylib": 0o755})
    check(core._acp_bin_entry("poolside", d) == os.path.join(d, "pool-darwin-arm64"),
          "poolside: `pool-darwin-arm64` is chosen among other executables (the old guess called this ambiguous)")
    os.link(os.path.join(d, "pool-darwin-arm64"), os.path.join(d, "pool-darwin-arm64.next-prompt-orig"))
    open(os.path.join(d, "pool-darwin-arm64.next-prompt.tmp"), "w").close()
    os.symlink("pool-darwin-arm64", os.path.join(d, "pool-link"))
    check(core._acp_bin_entry("poolside", d) == os.path.join(d, "pool-darwin-arm64"),
          "poolside: our own originals, temp files and symlinks are not candidates")
    bin_dir(TB, "poolside", {"pool-helper": 0o755})
    check(core._acp_bin_entry("poolside", d) == os.path.join(d, "pool-darwin-arm64"),
          "poolside: `pool-helper` does not match `pool-*-*`, so `pool-darwin-arm64` is still chosen")
    bin_dir(TB, "poolside", {"pool-linux-x64": 0o755})
    check(core._acp_bin_entry("poolside", d) is None, "poolside: two files matching `pool-*-*` is ambiguous: left alone")
    d = bin_dir(TB, "cortex-code", {"coco-1.0.73+180523.e6179a031de9-darwin-arm64/cortex": 0o755,
                                    "coco-1.0.73+180523.e6179a031de9-darwin-arm64/cortex-helper": 0o755,
                                    "coco-1.0.73+180523.e6179a031de9-darwin-arm64/bin/cortex": 0o755, "cortex": 0o644})
    check(core._acp_bin_entry("cortex-code", d) == os.path.join(d, "coco-1.0.73+180523.e6179a031de9-darwin-arm64", "cortex"),
          "cortex-code: `cortex` inside the versioned coco-* directory, not its helper or a non-executable copy")
    d = bin_dir(TB, "kiro", {"kirocli/bin/kiro-cli": 0o755, "kirocli/bin/kiro-cli-chat": 0o755, "kiro": 0o755})
    check(core._acp_bin_entry("kiro", d) == os.path.join(d, "kirocli", "bin", "kiro-cli"),
          "kiro: kirocli/bin/kiro-cli, not kiro-cli-chat or a top-level `kiro`")
    d = bin_dir(TB, "kimchi", {"bin/kimchi": 0o755, "bin/kimchi-helper": 0o755, "kimchi": 0o755})
    check(core._acp_bin_entry("kimchi", d) == os.path.join(d, "bin", "kimchi"), "kimchi: bin/kimchi")
    d = bin_dir(TB, "vtcode", {"vtcode.real": 0o755})
    check(core._acp_bin_entry("vtcode", d) is None, "a listed ID whose command is missing is left alone (no guessing)")
    d = bin_dir(TB, "future-agent", {"future-agent": 0o755, "helper": 0o755})
    check(core._acp_bin_entry("future-agent", d) == os.path.join(d, "future-agent"), "an unlisted ID still gets the guess")

    # ---------------------------------------------------------------- LODY_DATA_DIR
    saved = {k: os.environ.pop(k, None) for k in ("LODY_DATA_DIR", "NEXT_PROMPT_LODY_RUNTIMES", "NEXT_PROMPT_LODY_ACP_BIN",
                                                   "NP_SHADOW_LODY_RUNTIMES", "NP_SHADOW_LODY_ACP_BIN")}
    try:
        roots = lambda: (core.lody_runtime_root(), core.lody_acp_bin_root())
        check(roots() == (os.path.join(core.HOME, ".lody/agent-binaries"), os.path.join(core.HOME, ".lody/acp-bin")),
              "default roots are under ~/.lody")
        os.environ["LODY_DATA_DIR"] = "/x/lody-data"
        check(roots() == ("/x/lody-data/agent-binaries", "/x/lody-data/acp-bin"), "LODY_DATA_DIR moves both roots")
        os.environ["NEXT_PROMPT_LODY_RUNTIMES"] = "/t/rt"
        check(roots() == ("/t/rt", "/t/acp-bin"), "NEXT_PROMPT_LODY_RUNTIMES still wins, acp-bin next to it")
        os.environ["NEXT_PROMPT_LODY_ACP_BIN"] = "/t/ab"
        check(roots() == ("/t/rt", "/t/ab"), "NEXT_PROMPT_LODY_ACP_BIN wins over both")
    finally:
        for k, v in saved.items():
            os.environ.pop(k, None)
            if v is not None:
                os.environ[k] = v

else:
    print("PORTED [Go unit tests] registry candidate table, runtime root precedence, and launcher recheck")

LDD = os.path.join(WORK, "lody-data-dir")
pdd = os.path.join(bin_dir(os.path.join(LDD, "acp-bin"), "harn", {"harn": 0o755}), "harn")
dd_env = {k: v for k, v in env.items() if k != "NEXT_PROMPT_LODY_RUNTIMES"}
dd_env.update(LODY_DATA_DIR=LDD, NEXT_PROMPT_HOME=os.path.join(WORK, "data-dd"))
if GO_BINARY:
    install_code, _ = np(SRC, "install", "--only", "lody", run_env=dd_env)
else:
    install_code = subprocess.run([sys.executable, "-I", os.path.join(SRC, "next_prompt.py"), "install", "--only", "lody"],
                                  capture_output=True, text=True, env=dd_env).returncode
check(install_code == 0 and is_launcher(pdd) and not os.path.exists(os.path.join(HOMEDIR, ".lody")),
      "install wraps $LODY_DATA_DIR/acp-bin and never looks at ~/.lody")
np(SRC, "uninstall", "--only", "lody", run_env=dd_env)
check(not is_launcher(pdd) and not [f for f in os.listdir(os.path.dirname(pdd)) if "next-prompt" in f],
      "uninstall restores it")

# ---------------------------------------------------------------- bin/np-acp (Custom ACP) end to end
if NODE and FAKE:
    code, out = np(SRC, "status")
    check("np-acp" in out, "status mentions bin/np-acp")
    np_acp = [GO_BINARY, "np-acp"] if GO_BINARY else [os.path.join(SRC, "bin", "np-acp")]
    rc, msgs = acp_roundtrip([*np_acp, "--source", "custom-js", "--", NODE, agent_js], "S-npacp")
    sugs = [m["params"]["result"]["text"] for m in msgs if m.get("method") == "_lody/session/prompt_suggestion"]
    check(rc == 0 and any("promptSuggestions" in json.dumps(m) for m in msgs if m.get("id") == 1) and sugs == [None, "继续"],
          "np-acp -- node agent.mjs: advertises promptSuggestions and delivers the ghost text")
    evs = [json.loads(l) for l in open(os.path.join(WORK, "data", "events.jsonl"), encoding="utf-8")]
    check(any(e.get("kind") == "prediction" and e.get("source") == "custom-js" and e.get("sid") == "S-npacp" for e in evs),
          "the turn is logged under the --source name")
    rc, msgs = acp_roundtrip([*np_acp, NODE, agent_js], "S-npacp2")
    evs = [json.loads(l) for l in open(os.path.join(WORK, "data", "events.jsonl"), encoding="utf-8")]
    check(any(e.get("kind") == "stop" and e.get("source") == "node" and e.get("sid") == "S-npacp2" for e in evs),
          "without --source the turn is logged as CMD's name")

print("\nALL PASSED" if not failures else "\n%d FAILED" % len(failures))
sys.exit(1 if failures else 0)
