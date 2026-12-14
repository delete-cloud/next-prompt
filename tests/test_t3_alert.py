"""The T3 Code hook's alert when the patch does not apply, where its state lives, and the status line, without T3 Code."""
import os, re, shlex, shutil, signal, subprocess, sys, time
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
    check(False, "NP_TEST_GO_BINARY points to the Go binary used to run status outside the repository")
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

# M10: bin/np-t3 service launches the real service via exec so $! is the actual child PID (no orphan on stop/update).
if sys.platform == "darwin" and os.path.exists("/usr/bin/defaults"):
    np_t3 = os.path.join(SRC, "bin", "np-t3")
    syntax = subprocess.run(["/bin/sh", "-n", np_t3], capture_output=True, text=True, timeout=10)
    check(syntax.returncode == 0, "bin/np-t3 passes POSIX /bin/sh -n syntax check")

    fake_app = os.path.join(WORK, "fake-app", "FakeT3.app")
    fake_macos = os.path.join(fake_app, "Contents", "MacOS")
    os.makedirs(fake_macos, exist_ok=True)
    fake_plist = os.path.join(fake_app, "Contents", "Info.plist")
    fake_bin = os.path.join(fake_macos, "FakeT3")
    open(fake_bin, "w").write('#!/bin/sh\nprintf "%s\\n" "$$" > "$FAKE_T3_PIDFILE"\nexec /bin/sleep 30\n')
    os.chmod(fake_bin, 0o755)
    np_home = os.path.join(WORK, "np-t3-home")
    os.makedirs(np_home, exist_ok=True)

    def write_plist(ver):
        open(fake_plist, "w").write(
            '<?xml version="1.0" encoding="UTF-8"?>\n'
            '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">\n'
            '<plist version="1.0"><dict><key>CFBundleVersion</key><string>%s</string></dict></plist>\n' % ver
        )

    def wait_pidfile(path, timeout=5.0):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if os.path.isfile(path):
                txt = open(path).read().strip()
                if txt.isdigit():
                    return int(txt)
            time.sleep(0.05)
        return None

    def pid_alive(pid):
        try:
            os.kill(pid, 0)
            return True
        except OSError:
            return False

    def parent_pid(pid):
        r = subprocess.run(["/bin/ps", "-o", "ppid=", "-p", str(pid)], capture_output=True, text=True, timeout=5)
        out = r.stdout.strip()
        return int(out) if out.isdigit() else None

    def start_np_t3_service(pidfile):
        svc_env = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": np_home,
            "NP_T3_APP": fake_app,
            "NP_T3_HOME": os.path.join(WORK, "np-t3-data"),
            "NP_T3_POLL": "1",
            "NEXT_PROMPT_T3_STATE": os.path.join(WORK, "np-t3-state"),
            "FAKE_T3_PIDFILE": pidfile,
        }
        return subprocess.Popen(["/bin/sh", np_t3, "service"], env=svc_env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)

    # Case 1: SIGTERM to np-t3 service kills the real child directly (no intermediate subshell, no orphan).
    write_plist("100")
    pidfile1 = os.path.join(WORK, "svc1.pid")
    proc1 = start_np_t3_service(pidfile1)
    real_pid1 = None
    try:
        real_pid1 = wait_pidfile(pidfile1)
        check(real_pid1 is not None, "np-t3 service starts fake T3 service and records real PID")
        if real_pid1 is not None:
            ppid1 = parent_pid(real_pid1)
            check(ppid1 == proc1.pid, "np-t3 service child PID has np-t3 as direct parent (no intermediate subshell: ppid=%s vs np-t3=%s)" % (ppid1, proc1.pid))
        proc1.send_signal(signal.SIGTERM)
        rc1 = proc1.wait(timeout=5)
        check(rc1 == 0, "np-t3 service exits cleanly on SIGTERM (rc=%s)" % rc1)
        time.sleep(0.1)
        if real_pid1 is not None:
            alive1 = pid_alive(real_pid1)
            check(not alive1, "np-t3 service SIGTERM leaves no orphaned T3 process (pid=%s)" % real_pid1)
            if alive1:
                try:
                    os.kill(real_pid1, signal.SIGKILL)
                except OSError:
                    pass
    finally:
        if proc1.poll() is None:
            proc1.kill()
            proc1.wait()

    # Case 2: app version change stops the real child directly and reaps it (no orphan).
    write_plist("200")
    pidfile2 = os.path.join(WORK, "svc2.pid")
    proc2 = start_np_t3_service(pidfile2)
    real_pid2 = None
    try:
        real_pid2 = wait_pidfile(pidfile2)
        check(real_pid2 is not None, "np-t3 service starts fake T3 service for version-change check")
        write_plist("201")
        try:
            proc2.wait(timeout=5)
            exited_on_update = True
        except subprocess.TimeoutExpired:
            exited_on_update = False
        check(exited_on_update, "np-t3 service exits when app CFBundleVersion changes")
        time.sleep(0.1)
        if real_pid2 is not None:
            alive2 = pid_alive(real_pid2)
            check(not alive2, "np-t3 service version-change stop leaves no orphaned T3 process (pid=%s)" % real_pid2)
            if alive2:
                try:
                    os.kill(real_pid2, signal.SIGKILL)
                except OSError:
                    pass
    finally:
        if proc2.poll() is None:
            proc2.kill()
            proc2.wait()

print("\nALL PASSED" if not failures else "\n%d FAILED" % len(failures))
sys.exit(1 if failures else 0)
