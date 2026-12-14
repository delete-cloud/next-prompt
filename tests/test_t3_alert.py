"""The T3 Code hook's alert when the patch does not apply, where its state lives, and the status line, without T3 Code."""
import os, re, shlex, shutil, subprocess, sys, time
from pathlib import Path

SRC, WORK = sys.argv[1], sys.argv[2]
HOOK_URI = Path(SRC, "t3-adapter", "hook.mjs").resolve().as_uri()
GO_BINARY = os.environ.get("NP_TEST_GO_BINARY")
NODE = shutil.which("node")
failures = []


def check(ok, what):
    print(("ok   " if ok else "FAIL ") + what)
    if not ok:
        failures.append(what)


state = os.path.join(WORK, "state"); os.makedirs(state)
calls = os.path.join(WORK, "calls.txt")
notifier = os.path.join(WORK, "notify.sh")
open(notifier, "w").write('#!/bin/sh\nprintf "%%s|%%s\\n" "$1" "$2" >> %s\n' % shlex.quote(calls))
os.chmod(notifier, 0o755)
dist = os.path.join(WORK, "app", "apps", "server", "dist"); os.makedirs(dist)


def server(layer):
    """A fake T3 Code server whose ACP adapter section has none of the anchors the patch needs."""
    open(os.path.join(dist, layer), "w").write("// ../../packages/provider-acp/src/server/adapter.ts\nexport const x = 1;\n")
    open(os.path.join(dist, "bin.mjs"), "w").write('import "./%s";\n' % layer)
    env = dict(os.environ, NEXT_PROMPT_T3_STATE=state, NEXT_PROMPT_NOTIFIER=notifier)
    env.pop("NEXT_PROMPT_DISABLE", None)
    env.pop("NP_SHADOW_DISABLE", None)
    r = subprocess.run([NODE, "--import", HOOK_URI, os.path.join(dist, "bin.mjs")],
                       capture_output=True, text=True, env=env, timeout=15)
    return r.returncode


def alerts():
    return open(calls).read().splitlines() if os.path.exists(calls) else []


def wait_alerts(count, timeout=5):
    """The detached notifier can start after the fake server has exited."""
    deadline = time.monotonic() + timeout
    while True:
        received = alerts()
        remaining = deadline - time.monotonic()
        if len(received) >= count or remaining <= 0:
            return received
        time.sleep(min(0.02, remaining))


if not NODE:
    print("skip  node not found")
else:
    check(server("runtimeLayer-a.mjs") == 0, "the server still starts when the patch does not apply")
    log = open(os.path.join(state, "hook.log")).read()
    why = re.search(r"NOT patched \((.+)\) runtimeLayer-a\.mjs", log)
    check(why is not None, "hook.log records why")
    first = wait_alerts(1)
    check(len(first) == 1 and "补丁未生效" in first[0] and why is not None and why.group(1) in first[0], "one notification, with the reason")
    server("runtimeLayer-a.mjs")
    check(len(wait_alerts(2, timeout=0.3)) == 1, "the same build does not notify again on restart")
    server("runtimeLayer-b.mjs")
    check(len(wait_alerts(2)) == 2, "another build that fails notifies again")

    # Without NEXT_PROMPT_T3_STATE, the hook keeps its state in $NEXT_PROMPT_HOME/t3, never next to hook.mjs.
    src_adapter = os.path.join(SRC, "t3-adapter")


    def snapshot(directory):
        return {name: os.stat(os.path.join(directory, name)).st_mtime_ns for name in sorted(os.listdir(directory))}


    before = snapshot(src_adapter)
    auto = os.path.join(WORK, "auto-data")
    open(os.path.join(dist, "runtimeLayer-c.mjs"), "w").write("// ../../packages/provider-acp/src/server/adapter.ts\nexport const x = 1;\n")
    open(os.path.join(dist, "bin.mjs"), "w").write('import "./runtimeLayer-c.mjs";\n')
    hook_env = {k: v for k, v in os.environ.items() if not k.startswith(("NEXT_PROMPT", "NP_SHADOW"))}
    hook_env.update(HOME=os.path.join(WORK, "hook-home"), NEXT_PROMPT_HOME=auto, NEXT_PROMPT_NOTIFIER=notifier)
    r = subprocess.run([NODE, "--import", HOOK_URI, os.path.join(dist, "bin.mjs")],
                       capture_output=True, text=True, env=hook_env, cwd=WORK, timeout=15)
    check(r.returncode == 0, "the server starts with only NEXT_PROMPT_HOME set")
    auto_log = os.path.join(auto, "t3", "hook.log")
    check(os.path.isfile(auto_log) and "runtimeLayer-c.mjs" in open(auto_log).read(),
          "the hook creates $NEXT_PROMPT_HOME/t3/hook.log by itself")
    check(os.path.isfile(os.path.join(auto, "t3", "alerted")), "the alert marker lands in $NEXT_PROMPT_HOME/t3")
    check(snapshot(src_adapter) == before, "nothing is written into the source t3-adapter directory")
    wait_alerts(3)

    legacy = os.path.join(WORK, "legacy-data")
    hook_env.pop("NEXT_PROMPT_HOME")
    hook_env["NP_SHADOW_HOME"] = legacy
    subprocess.run([NODE, "--import", HOOK_URI, os.path.join(dist, "bin.mjs")],
                   capture_output=True, text=True, env=hook_env, cwd=WORK, timeout=15)
    check(os.path.isfile(os.path.join(legacy, "t3", "hook.log")), "NP_SHADOW_HOME is honoured as the legacy data dir")
    check(snapshot(src_adapter) == before, "still nothing written into the source t3-adapter directory")

# status reads the last line of $NEXT_PROMPT_HOME/t3/hook.log (or $NEXT_PROMPT_T3_STATE/hook.log), with no
# repository in sight: no NEXT_PROMPT_REPO, and the binary runs from outside the source tree.
if not GO_BINARY:
    check(False, "NP_TEST_GO_BINARY is set (status is the Go CLI's; next_prompt.py only execs bin/next-prompt)")
else:
    data = os.path.join(WORK, "data")
    hl = os.path.join(data, "t3", "hook.log")
    os.makedirs(os.path.dirname(hl))
    env = {k: v for k, v in os.environ.items() if not k.startswith(("NEXT_PROMPT", "NP_SHADOW"))}
    env.update(HOME=os.path.join(WORK, "home"), NEXT_PROMPT_HOME=data)
    os.makedirs(env["HOME"], exist_ok=True)

    def status(extra=None):
        r = subprocess.run([GO_BINARY, "status"], capture_output=True, text=True, env=dict(env, **(extra or {})), cwd=WORK, timeout=15)
        return r.stdout + r.stderr

    open(hl, "w").write("2026-12-01T17:36:26.292Z pid=1 NOT patched (anchors not found: settled, unknown) runtimeLayer-x.mjs electron=44\n")
    out = status()
    check("T3 Code patch  NOT APPLIED since 2026-12-01T17:36:26.292Z: (anchors not found: settled, unknown)" in out,
          "status flags a patch that did not apply, from $NEXT_PROMPT_HOME/t3/hook.log")
    open(hl, "a").write("2026-12-02T06:29:08.463Z pid=2 patched runtimeLayer-y.mjs electron=44\n")
    check("T3 Code patch  applied (runtimeLayer-y.mjs" in status(), "status shows the latest start, applied")

    override = os.path.join(WORK, "override-state")
    os.makedirs(override)
    open(os.path.join(override, "hook.log"), "w").write("2026-12-03T01:02:03.000Z pid=3 patched runtimeLayer-z.mjs electron=44\n")
    out = status({"NEXT_PROMPT_T3_STATE": override})
    check("T3 Code patch  applied (runtimeLayer-z.mjs" in out and "runtimeLayer-y.mjs" not in out,
          "NEXT_PROMPT_T3_STATE overrides where status reads hook.log")

    os.unlink(hl)
    check("T3 Code patch" not in status(), "no line without a T3 Code service")

print("\nALL PASSED" if not failures else "\n%d FAILED" % len(failures))
sys.exit(1 if failures else 0)
