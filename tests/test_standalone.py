"""A compiled next-prompt binary, installed Homebrew-style and detached from the git checkout.

usage: test_standalone.py <next-prompt binary> <scratch dir>

Only the binary is copied into a fake Cellar and reached through a stable bin/ symlink. HOME, the data dir,
Paseo's and Lody's dirs are scratch directories, PATH has no repository in it, and the working directory is
/tmp. Everything install needs (launchers, the T3 Code hook, the Paseo plugin) must come out of the binary.
"""
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys

BINARY, WORK = Path(sys.argv[1]).resolve(), Path(sys.argv[2])
REPO = Path(__file__).resolve().parent.parent
NODE = shutil.which("node")
TIMEOUT = 30
failures = []


def check(ok, what, detail=""):
    print(("ok   " if ok else "FAIL ") + what + ("" if ok or not detail else f"\n     {detail}"), flush=True)
    if not ok:
        failures.append(what)


def mode(path):
    return stat.S_IMODE(path.stat().st_mode)


WORK.mkdir(parents=True, exist_ok=True)
WORK = WORK.resolve()
cellar = WORK / "cellar" / "0.1.0" / "bin" / "next-prompt"
cellar.parent.mkdir(parents=True)
shutil.copy2(BINARY, cellar)
brew_bin = WORK / "homebrew" / "bin"
brew_bin.mkdir(parents=True)
np = brew_bin / "next-prompt"
np.symlink_to(Path("..") / ".." / "cellar" / "0.1.0" / "bin" / "next-prompt")
check(np.resolve() == cellar.resolve(), "the stable symlink points into the versioned Cellar path")

home, data, paseo, lody = (WORK / name for name in ("home", "data", "paseo", "lody"))
for directory in (home / ".claude", home / ".codex", paseo, lody):
    directory.mkdir(parents=True)
(home / ".claude" / "settings.json").write_text("{}\n")
# install edits only host files that already exist (except agy's).
(home / ".codex" / "hooks.json").write_text("{}\n")
(paseo / "config.json").write_text(json.dumps({"pluginsEnabled": True, "plugins": {"other": {"enabled": True}}}, indent=2) + "\n")

env = {k: v for k, v in os.environ.items()
       if not k.startswith(("NEXT_PROMPT", "NP_SHADOW", "PASEO", "LODY", "T3CODE", "NP_T3", "NP_TEST", "HERDR", "ALMA"))}
env.update(HOME=str(home), NEXT_PROMPT_HOME=str(data), PASEO_HOME=str(paseo), LODY_DATA_DIR=str(lody),
           PATH="/usr/bin:/bin:/usr/sbin:/sbin", LANG="C.UTF-8", NEXT_PROMPT_NOTIFIER=shutil.which("true", path="/usr/bin:/bin"))
check(bool(env["NEXT_PROMPT_NOTIFIER"]), "a `true` binary exists in /usr/bin or /bin for the notifier", env["NEXT_PROMPT_NOTIFIER"])
check(str(REPO) not in env["PATH"] and "NEXT_PROMPT_REPO" not in env and "NEXT_PROMPT_BIN" not in env,
      "the environment names no repository and no binary")


def run(argv, extra=None, cwd="/tmp"):
    return subprocess.run([str(a) for a in argv], env=dict(env, **(extra or {})), cwd=cwd, stdin=subprocess.DEVNULL,
                          capture_output=True, text=True, timeout=TIMEOUT)


def commands(value):
    """Every "command" string anywhere in a hooks document."""
    if isinstance(value, dict):
        for key, item in value.items():
            if key == "command" and isinstance(item, str):
                yield item
            else:
                yield from commands(item)
    elif isinstance(value, list):
        for item in value:
            yield from commands(item)


# --- install ------------------------------------------------------------------------------------------------
r = run([np, "install"])
check(r.returncode == 0, "install exits 0", f"{r.returncode}\n{r.stdout}{r.stderr}")
check("claude  skipped (native=respect;" in r.stdout and not list(commands(json.loads((home / ".claude" / "settings.json").read_text()))),
      "default install leaves a fresh ~/.claude/settings.json alone (native=respect)", r.stdout)
check(r.stdout.index("codex ") < r.stdout.index("claude "), "install handles Codex before Claude", r.stdout)

hooks = list(commands(json.loads((home / ".codex" / "hooks.json").read_text())))
check(hooks and all(str(np) in c for c in hooks), "Codex hooks run the stable Homebrew symlink", hooks)
check(not any("cellar" in c or "0.1.0" in c for c in hooks), "no hook points at the versioned Cellar path", hooks)

r = run([np, "install", "--only", "claude"])
hooks = list(commands(json.loads((home / ".claude" / "settings.json").read_text())))
check(r.returncode == 0 and hooks and all(str(np) in c for c in hooks) and "note: native policy for claude is 'respect'" in r.stdout,
      "install --only claude installs Claude Code hooks on the stable symlink with a respect note", r.stdout + r.stderr)
r = run([np, "install"])
check(r.returncode == 0 and f"claude  up to date: {home / '.claude' / 'settings.json'} (native=respect" in r.stdout
      and list(commands(json.loads((home / ".claude" / "settings.json").read_text()))) == hooks,
      "a later default install reports an unchanged existing Claude hook as up to date", r.stdout + r.stderr)
r = run([np, "install", "--refresh"])
check(r.returncode == 0 and f"runtime up to date: {data / 'runtime'}" in r.stdout
      and f"codex   up to date: {home / '.codex' / 'hooks.json'}" in r.stdout
      and f"claude  up to date: {home / '.claude' / 'settings.json'}" in r.stdout
      and "refreshed" not in r.stdout and "backups:" not in r.stdout,
      "install --refresh with the same binary reports up to date and creates no backups", r.stdout + r.stderr)

# Grok reads Claude's hook file: with no ~/.codex/hooks.json, a fresh default install keeps that path working.
for name, claude_file in (("grok-compat", True), ("grok-none", False)):
    other = WORK / name
    (other / "home" / ".grok").mkdir(parents=True)
    if claude_file:
        (other / "home" / ".claude").mkdir()
        (other / "home" / ".claude" / "settings.json").write_text("{}\n")
    r = run([np, "install"],
            {"HOME": str(other / "home"), "NEXT_PROMPT_HOME": str(other / "data"), "PASEO_HOME": str(other / "paseo"),
             "LODY_DATA_DIR": str(other / "lody")})
    if claude_file:
        installed = list(commands(json.loads((other / "home" / ".claude" / "settings.json").read_text())))
        check(r.returncode == 0 and "claude  installed for Grok compat" in r.stdout and installed,
              "default install adds the Claude hook for Grok when ~/.codex/hooks.json is absent", r.stdout + r.stderr)
    else:
        check(r.returncode == 0 and "grok    note: neither ~/.codex/hooks.json nor ~/.claude/settings.json exists" in r.stdout,
              "default install explains how to enable Grok when neither hook file exists", r.stdout + r.stderr)

runtime = data / "runtime"
LAUNCHERS = ("lody/agy", "lody/devin", "np-claude", "np-acp", "t3/devin", "t3/agy")
for name in LAUNCHERS:
    launcher = runtime / "launchers" / name
    if not launcher.is_file():
        check(False, f"launcher {name} is materialized", str(launcher))
        continue
    text = launcher.read_text()
    check(os.access(launcher, os.X_OK) and mode(launcher) == 0o755, f"launcher {name} is 0755", oct(mode(launcher)))
    check(str(np) in text and "cellar" not in text, f"launcher {name} runs the stable Homebrew symlink", text)
    check(str(REPO) not in text and "NEXT_PROMPT_REPO" not in text, f"launcher {name} names no source repository", text)

ASSETS = ["t3-adapter/hook.mjs", "t3-adapter/patch.mjs",
          *(f"paseo-plugin/{f}" for f in (
              "paseo-plugin.json", "OVERVIEW.md", "OVERVIEW.zh-CN.md", "index.client.tsx", "index.server.ts",
              "client/settings.tsx", "client/settings_logic.ts", "client/i18n.ts", "server/turn.ts", "server/settings.ts",
              "shared/suggestions.ts", "shared/settings.ts")),
          *(f"herdr-mod/{f}" for f in ("mod.json", "main.js", "logic.js", "OVERVIEW.md"))]
for name in ASSETS:
    asset = runtime / name
    check(asset.is_file() and mode(asset) == 0o644, f"{name} is materialized 0644",
          oct(mode(asset)) if asset.exists() else "missing")
npt3 = runtime / "bin" / "np-t3"
check(npt3.is_file() and os.access(npt3, os.X_OK) and mode(npt3) == 0o755,
      "bin/np-t3 is materialized 0755", oct(mode(npt3)) if npt3.exists() else "missing")

COMPAT_ALIASES = (
    ("launchers/agy", "lody/agy"),
    ("launchers/devin", "lody/devin"),
    ("launchers/claude-np", "np-claude"),
    ("launchers/t3-devin", "t3/devin"),
    ("bin/t3-np", "np-t3"),
)
for rel, target in COMPAT_ALIASES:
    alias = runtime / rel
    if not alias.is_file():
        check(False, f"compat alias {rel} is materialized", str(alias))
        continue
    text = alias.read_text()
    check(os.access(alias, os.X_OK) and mode(alias) == 0o755, f"compat alias {rel} is 0755", oct(mode(alias)))
    check(f'exec "$dir/{target}" "$@"' in text, f"compat alias {rel} delegates to {target}", text)
    check(str(REPO) not in text and "NEXT_PROMPT_REPO" not in text, f"compat alias {rel} names no source repository", text)
t3np = runtime / "bin" / "t3-np"
leaks = [str(p.relative_to(runtime)) for p in runtime.rglob("*") if p.is_file() and str(REPO) in p.read_text(errors="replace")]
check(not leaks, "no materialized file names the source repository", leaks)

config = json.loads((paseo / "config.json").read_text())
plugin = config.get("plugins", {}).get("next-prompt", {})
check(plugin.get("path") == str(runtime / "paseo-plugin") and plugin.get("source") == "directory" and plugin.get("enabled") is True,
      "Paseo registers the materialized plugin directory", plugin)
check(config.get("plugins", {}).get("other") == {"enabled": True}, "Paseo's other plugins are kept", config)

# --- the materialized T3 Code hook, and status -----------------------------------------------------------------
if not NODE:
    check(False, "node is available to load the materialized T3 Code hook")
else:
    dist = WORK / "t3app" / "apps" / "server" / "dist"
    dist.mkdir(parents=True)
    # An ACP adapter section without the anchors the patch needs: the hook logs NOT patched and starts anyway.
    (dist / "runtimeLayer-s.mjs").write_text("// ../../packages/provider-acp/src/server/adapter.ts\nexport const x = 1;\n")
    (dist / "bin.mjs").write_text('import "./runtimeLayer-s.mjs";\n')
    r = run([NODE, "--import", (runtime / "t3-adapter" / "hook.mjs").as_uri(), dist / "bin.mjs"])
    check(r.returncode == 0, "a fake T3 Code server starts with the materialized hook", r.stderr)
    hook_log = data / "t3" / "hook.log"
    check(hook_log.is_file() and "runtimeLayer-s.mjs" in hook_log.read_text(),
          "the materialized hook writes $NEXT_PROMPT_HOME/t3/hook.log")
    check(not (runtime / "t3-adapter" / "hook.log").exists(), "the hook writes no state into the runtime copy")

    if sys.platform == "darwin":
        r = run([npt3, "status"], {"NP_T3_APP": str(WORK / "no-such.app"), "NP_T3_HOME": str(WORK / "t3-home")})
        check(r.returncode == 0 and "patch: " in r.stdout and "runtimeLayer-s.mjs" in r.stdout,
              "the materialized np-t3 status reads $NEXT_PROMPT_HOME/t3/hook.log", r.stdout + r.stderr)
        r_alias = run([t3np, "status"], {"NP_T3_APP": str(WORK / "no-such.app"), "NP_T3_HOME": str(WORK / "t3-home")})
        check(r_alias.returncode == 0 and "patch: " in r_alias.stdout and "runtimeLayer-s.mjs" in r_alias.stdout,
              "compat alias t3-np delegates to np-t3 status", r_alias.stdout + r_alias.stderr)

    # Exercise materialized np-t3 and compat alias t3-np from a data path containing '#' to verify file:// URL encoding.
    hash_data = WORK / "data#1"
    r = run([np, "install", "--only", "t3"], {"NEXT_PROMPT_HOME": str(hash_data)})
    check(r.returncode == 0, "install --only t3 works with '#' in NEXT_PROMPT_HOME", r.stdout + r.stderr)
    fake_app = WORK / "FakeT3.app"
    fake_bin = fake_app / "Contents" / "MacOS" / "FakeT3"
    fake_dist = fake_app / "Contents" / "Resources" / "app.asar" / "apps" / "server" / "dist"
    fake_bin.parent.mkdir(parents=True)
    fake_dist.mkdir(parents=True)
    fake_bin.write_text(f'#!/bin/sh\nexec "{NODE}" "$@"\n')
    fake_bin.chmod(0o755)
    (fake_dist / "runtimeLayer-h.mjs").write_text("// ../../packages/provider-acp/src/server/adapter.ts\nexport const x = 1;\n")
    (fake_dist / "bin.mjs").write_text('import "./runtimeLayer-h.mjs";\n')
    r = run([hash_data / "runtime" / "bin" / "np-t3"], {"NEXT_PROMPT_HOME": str(hash_data), "NP_T3_APP": str(fake_app), "NP_T3_HOME": str(WORK / "t3-hash")})
    hash_log = hash_data / "t3" / "hook.log"
    check(r.returncode == 0 and hash_log.is_file() and "runtimeLayer-h.mjs" in hash_log.read_text(),
          "materialized np-t3 encodes '#' in file:// hook URL and writes $NEXT_PROMPT_HOME/t3/hook.log", r.stdout + r.stderr)
    hash_log.unlink()
    r_alias = run([hash_data / "runtime" / "bin" / "t3-np"], {"NEXT_PROMPT_HOME": str(hash_data), "NP_T3_APP": str(fake_app), "NP_T3_HOME": str(WORK / "t3-hash")})
    check(r_alias.returncode == 0 and hash_log.is_file() and "runtimeLayer-h.mjs" in hash_log.read_text(),
          "compat alias t3-np delegates to np-t3 with '#' in NEXT_PROMPT_HOME", r_alias.stdout + r_alias.stderr)

r = run([np, "status"])
out = r.stdout + r.stderr
check(r.returncode == 0, "status exits 0", out)
check("T3 Code patch  NOT APPLIED" in out,
      "status reports the T3 Code patch from $NEXT_PROMPT_HOME/t3/hook.log", out)
check(all(str(runtime / "launchers" / name) in out for name in LAUNCHERS),
      "status lists all canonical materialized launchers", out)
check(str(runtime / "paseo-plugin") in out, "status reports the Paseo plugin", out)

# --- the materialized np-acp launcher runs a command with no repository in reach ------------------------------
marker = WORK / "np-acp-ran"
r = run([runtime / "launchers" / "np-acp", "--", "/bin/sh", "-c", f'echo ran > "{marker}"; exit 0'])
check(r.returncode == 0 and marker.is_file(), "the materialized np-acp launcher runs a command and exits 0",
      f"{r.returncode}\n{r.stdout}{r.stderr}")
r = run([runtime / "launchers" / "np-acp", "--", "/bin/sh", "-c", "exit 42"])
check(r.returncode == 42, "the materialized np-acp launcher propagates the command's exit status", r.returncode)

# --- uninstall keeps user data ---------------------------------------------------------------------------------
events = b'{"kind":"prompt","sid":"keep","ts":1}\n'
(data / "events.jsonl").write_bytes(events)
settings = {"model": "keep-me"}
(data / "config.json").write_text(json.dumps(settings) + "\n")
r = run([np, "uninstall"])
check(r.returncode == 0, "uninstall exits 0", f"{r.returncode}\n{r.stdout}{r.stderr}")
check(not runtime.exists(), "uninstall removes $NEXT_PROMPT_HOME/runtime")
config = json.loads((paseo / "config.json").read_text())
check("next-prompt" not in config.get("plugins", {}), "uninstall unregisters the Paseo plugin", config)
check(config.get("plugins", {}).get("other") == {"enabled": True}, "uninstall keeps Paseo's other plugins", config)
check((data / "events.jsonl").read_bytes() == events, "uninstall leaves events.jsonl untouched")
# Uninstall records lody_launchers=false so a later hook run does not wrap Lody's runtimes again; that one
# switch is the only thing it may add. Every setting the user had stays as it was.
after = json.loads((data / "config.json").read_text())
check({k: v for k, v in after.items() if k != "lody_launchers"} == settings and after.get("lody_launchers", False) is False,
      "uninstall keeps config.json's settings (adding only lody_launchers=false)", json.dumps(after))
check(not any("next-prompt" in c for c in commands(json.loads((home / ".claude" / "settings.json").read_text()))),
      "uninstall removes the Claude Code hooks")

print("\nALL PASSED" if not failures else "\n%d FAILED" % len(failures))
sys.exit(1 if failures else 0)
