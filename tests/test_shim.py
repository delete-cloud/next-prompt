"""The materialized runtime/launchers/np-acp launcher: PATH lookup, ~/ expansion, npm cache, passthrough, and signal propagation."""
import os
import shutil
import subprocess
import sys
import tempfile

GO_BINARY = os.environ["NP_TEST_GO_BINARY"]
_, DATA, _ = sys.argv[1], sys.argv[2], sys.argv[3]
failed = 0


def check(name, cond, detail=""):
    global failed
    print(("ok   " if cond else "FAIL ") + name + ("" if cond else "   " + str(detail)))
    failed += 0 if cond else 1


def script(path, body):
    with open(path, "w", encoding="utf-8") as f:
        f.write("#!/bin/sh\n" + body + "\n")
    os.chmod(path, 0o755)
    return path


T = tempfile.mkdtemp(prefix="np-acp-")
try:
    B1, B2, HOMED, LODYD, INSTALL_DATA, RUN_DATA = (
        os.path.join(T, n) for n in ("b1", "b2", "home", "lody", "install-data", "data")
    )
    for d in (B1, B2, HOMED, os.path.join(HOMED, ".lody", "npm-cache"), os.path.join(LODYD, "npm-cache")):
        os.makedirs(d)

    base_env = {
        k: v for k, v in os.environ.items()
        if not k.startswith(("NEXT_PROMPT", "NP_SHADOW", "LODY_", "npm_config", "NPM_CONFIG"))
    }
    install_env = dict(base_env, HOME=HOMED, NEXT_PROMPT_HOME=INSTALL_DATA)
    inst = subprocess.run([GO_BINARY, "install", "--only", "runtime"],
                          capture_output=True, text=True, env=install_env, timeout=30)
    check("install --only runtime materializes runtime launchers", inst.returncode == 0, inst.stdout + inst.stderr)
    NP_ACP = os.path.join(INSTALL_DATA, "runtime", "launchers", "np-acp")
    check("runtime/launchers/np-acp is materialized and 0755",
          os.path.isfile(NP_ACP) and os.access(NP_ACP, os.X_OK) and (os.stat(NP_ACP).st_mode & 0o777) == 0o755,
          NP_ACP)

    # echoes its name, argv one per line and the npm cache env; exits with $NP_ACP_EXIT
    ECHO = ('printf "%%s\\n" "%s" "$@"; echo "cache=${npm_config_cache:-}|${NPM_CONFIG_CACHE:-}"; '
            'echo "shim=${NEXT_PROMPT_SHIM:-}"; exit ${NP_ACP_EXIT:-0}')
    os.symlink(NP_ACP, os.path.join(B1, "np-acp"))  # np-acp itself first on PATH
    os.symlink(NP_ACP, os.path.join(B1, "self-alias"))  # symlink to np-acp skipped during lookup
    script(os.path.join(B1, "agent"), "# next-prompt: launcher for Lody's agent\nexit 99")  # one of our launchers
    script(os.path.join(B2, "agent"), ECHO % "b2-agent")
    script(os.path.join(B2, "self-alias"), ECHO % "b2-self-alias")
    script(os.path.join(B2, "npx"), ECHO % "npx")
    script(os.path.join(HOMED, "tilde-agent"), ECHO % "tilde")
    base_env.update(HOME=HOMED, PATH=os.pathsep.join((B1, B2, "/usr/bin", "/bin")), NEXT_PROMPT_HOME=RUN_DATA)

    def np_acp(*args, **extra):
        r = subprocess.run([NP_ACP] + list(args), capture_output=True, env=dict(base_env, **extra), timeout=20)
        return r.returncode, r.stdout.decode("utf-8").splitlines(), r.stderr.decode("utf-8")

    code, out, _ = np_acp("agent", "--version")
    check("bare name: found on PATH, skipping next-prompt launchers", code == 0 and out[:2] == ["b2-agent", "--version"], out)
    code, out, _ = np_acp("self-alias", "--version")
    check("bare name: found on PATH, skipping aliases of np-acp itself", code == 0 and out[:2] == ["b2-self-alias", "--version"], out)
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

    for log_dir in (RUN_DATA, INSTALL_DATA, DATA):
        errlog = os.path.join(log_dir, "errors.log")
        if os.path.exists(errlog):
            check("no errors logged", False, open(errlog, encoding="utf-8").read())
            break
    else:
        check("no errors logged", True)
finally:
    shutil.rmtree(T, ignore_errors=True)

print("\n%s" % ("ALL PASSED" if not failed else "%d FAILED" % failed))
sys.exit(1 if failed else 0)
