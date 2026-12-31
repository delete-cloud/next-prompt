"""Installed Lody launch specs, real next-prompt processes, and deterministic ACP/model peers."""
from collections import Counter
from contextlib import contextmanager, suppress
import hashlib
import json
import os
from pathlib import Path
from queue import Empty, Queue
import shutil
import signal
import stat
import subprocess
import sys
from tempfile import TemporaryFile
from threading import Thread
import time

PYTHON = sys.executable
GO_BINARY = os.environ["NP_TEST_GO_BINARY"]
SUGGESTION = "_lody/session/prompt_suggestion"
CAPS = {"_meta": {"lody": {"promptSuggestions": {"version": 1}}}}
NATIVE_CAPS = {"_meta": {"lody": {"promptSuggestions": {"version": 1, "fixture": "native"}}}}
PROMPT = "跑一下测试"
TIMEOUT = 10
CACHE_KEYS = ("npm_config_cache", "NPM_CONFIG_CACHE")
PATH_ENTRIES = (".local/bin", "bin", ".claude/local")
LODY = "[real-lody]"
EXEC = "[real-exec]"
AGENT = "[fake-agent]"
MODEL = "[fake-model]"
WIRE = f"{EXEC} {AGENT} {MODEL}"

# Independent snapshot of the agreed registry contract. Package versions follow the registry version.
BINARY = {
    "amp-acp": ("amp-acp", []),
    "autohand": ("autohand", ["--acp"]),
    "cortex-code": ("coco-*/cortex", ["acp", "serve"]),
    "corust-agent": ("corust-agent-acp", []),
    "crow-cli": ("crow-cli", ["acp"]),
    "gitlab-duo": ("duo-*-*", ["acp"]),
    "harn": ("harn", ["serve", "acp"]),
    "kimchi": ("bin/kimchi", ["--mode", "acp"]),
    "kiro": ("kirocli/bin/kiro-cli", ["acp"]),
    "muse-code": ("muse", ["acp"]),
    "opencode-v2": ("opencode", ["acp"]),
    "poolside": ("pool-*", ["acp"]),
    "vtcode": ("vtcode", ["acp"]),
}
NPX = {
    "claude-p": ("acp-extension-claude-pty", []),
    "agoragentic-acp": ("agoragentic-mcp", ["--acp"]),
    "auggie": ("@augmentcode/auggie", ["--acp"]),
    "bob": ("@ibm/bob", ["acp"]),
    "cline": ("cline", ["--acp"]),
    "codebuddy-code": ("@tencent-ai/codebuddy-code", ["--acp"]),
    "deepagents": ("deepagents-acp", []),
    "dirac": ("dirac-cli", ["--acp"]),
    "factory-droid": ("droid", ["exec", "--output-format", "acp"]),
    "gemini": ("@google/gemini-cli", ["--acp"]),
    "github-copilot-cli": ("@github/copilot", ["--acp"]),
    "glm-acp-agent": ("glm-acp-agent", []),
    "kilo": ("@kilocode/cli", ["acp"]),
    "nova": ("@compass-ai/nova", ["acp"]),
    "qoder": ("@qoder-ai/qodercli", ["--acp"]),
    "qwen-code": ("@qwen-code/qwen-code", ["--acp", "--experimental-skills"]),
    "reasonix": ("reasonix", ["acp"]),
    "sigit": ("@smbcloud/sigit", []),
}
LOCAL = {
    "cursor": ("cursor-agent", ["acp"]),
    "goose": ("goose", ["--acp=true"]),
    "junie": ("junie", ["--acp=true"]),
    "minion-code": ("minion-code", ["acp"]),
    "mistral-vibe": ("vibe-acp", []),
    "opencode": ("opencode", ["acp"]),
    "stakpak": ("stakpak", ["acp"]),
}
# Nightly resolves these legacy IDs alongside the regular 39 but does not
# advertise them in the registry. Keep them out of the install/exec matrix.
COMPAT = {
    "pi-acp": ("npx", "pi-acp", []),
    "kimi": ("local", "kimi", ["acp"]),
    "kimi-code": ("local", "kimi", ["acp"]),
    "dimcode": ("npx", "dimcode", ["acp"]),
    "minimax-code": ("npx", "@minimax-ai/code-acp", ["acp"]),
    "devin": ("binary", "bin/devin", ["acp"]),
}
REGISTRY_ENV = {
    "auggie": {"AUGMENT_DISABLE_AUTO_UPDATE": "1"},
    "factory-droid": {"DROID_DISABLE_AUTO_UPDATE": "true", "FACTORY_DROID_AUTO_UPDATE_ENABLED": "false"},
    "fast-agent": {"FAST_AGENT_MODEL": "codexplan"},
    "muse-code": {"MUSE_EXPERIMENTAL_ACP": "on"},
    "vtcode": {"VT_ACP_ENABLED": "1", "VT_ACP_ZED_ENABLED": "1"},
}

# The same executable fixture also stands in for npx/uvx and records what reached the agent.
FAKE_ACP = """#!__PYTHON__ -I
import json, os, sys

args = sys.argv[1:]
log = os.environ.get("FAKE_AGENT_LOG")
if log:
    keys = ["npm_config_cache", "NPM_CONFIG_CACHE", "NEXT_PROMPT_SHIM"]
    keys.extend(os.environ.get("FAKE_AGENT_LOG_ENV", "").split())
    with open(log, "w", encoding="utf-8") as f:
        json.dump({"pid": os.getpid(), "argv": args,
                   "env": {key: os.environ.get(key) for key in keys}}, f)
if "--exit-42" in args:
    sys.exit(42)
if any(arg in ("--login", "--list-extensions", "--version", "-V", "--help", "-h") for arg in args):
    print(json.dumps(args))
    sys.exit(0)

def send(**msg):
    print(json.dumps(dict(jsonrpc="2.0", **msg)), flush=True)

native_caps = __NATIVE_CAPS__
for line in sys.stdin:
    msg = json.loads(line)
    if msg["method"] == "initialize":
        send(id=msg["id"], result={"protocolVersion": 1,
             "agentCapabilities": native_caps if "--native" in args else {},
             "_meta": {"fixturePid": os.getpid()}})
    elif msg["method"] == "session/prompt":
        sid = msg["params"]["sessionId"]
        send(method="session/update", params={"sessionId": sid, "update": {
             "sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "测试已通过。"}}})
        if "--native" in args:
            send(method="_lody/session/prompt_suggestion", params={
                "sessionId": sid, "suggestionId": "native-id",
                "result": {"type": "completed", "text": "原生建议"}})
        send(id=msg["id"], result={"stopReason": "end_turn"})
""".replace("__NATIVE_CAPS__", repr(NATIVE_CAPS)).replace("__PYTHON__", PYTHON)
# A shebang cannot quote: the fixture needs an interpreter path without whitespace.
assert not any(c.isspace() for c in PYTHON), PYTHON


class Checks:
    def __init__(self):
        self.failures = 0

    @contextmanager
    def case(self, tags, label):
        try:
            yield
        except Exception as error:
            self.failures += 1
            print(f"FAIL {tags} {label}: {type(error).__name__}: {error}", flush=True)
        else:
            print(f"ok   {tags} {label}", flush=True)


class Sandbox:
    def __init__(self, work, model):
        self.work = work.resolve()
        self.home = self.work / "home"
        self.data = self.work / "data"
        self.lody = self.work / "lody"
        self.cache = self.lody / "npm-cache"
        self.path = self.work / "path"
        self.home_paths = [self.home / entry for entry in PATH_ENTRIES]
        for directory in [self.data, self.cache, self.path, *self.home_paths]:
            directory.mkdir(parents=True, exist_ok=True)
        port = (model / "port").read_text().strip()
        self.env = {
            "HOME": str(self.home), "LODY_DATA_DIR": str(self.lody),
            "NEXT_PROMPT_HOME": str(self.data), "PATH": str(self.path),
            "NEXT_PROMPT_BASE_URL": f"http://127.0.0.1:{port}", "NEXT_PROMPT_TOKEN": "test",
            "NEXT_PROMPT_MODEL": "stub", "NO_PROXY": "127.0.0.1", "LANG": "C.UTF-8",
        }

    def events(self, **match):
        path = self.data / "events.jsonl"
        if not path.exists():
            return []
        # The shim writes asynchronously. Only decode records after their closing newline.
        lines = path.read_text(encoding="utf-8").split("\n")[:-1]
        records = [json.loads(line) for line in lines]
        return [record for record in records if all(record.get(k) == v for k, v in match.items())]

    def wait_for_event(self, **match):
        deadline = time.monotonic() + TIMEOUT
        while time.monotonic() < deadline:
            records = self.events(**match)
            if records:
                return records[0]
            time.sleep(0.02)
        errors = self.data / "errors.log"
        detail = errors.read_text() if errors.exists() else self.events(sid=match.get("sid"))
        raise AssertionError(f"No event matching {match}: {detail}")


def executable(path, text=FAKE_ACP, mode=0o751):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")
    path.chmod(mode)
    return path


def run(command, sandbox, env=None):
    return subprocess.run(command, env=sandbox.env if env is None else env, cwd=sandbox.work,
                          stdin=subprocess.DEVNULL, capture_output=True, encoding="utf-8", timeout=TIMEOUT)


def next_prompt(repo, sandbox, *args):
    result = run([GO_BINARY, *args], sandbox)
    assert result.returncode == 0, f"{args}: {result.returncode}: {result.stdout}{result.stderr}"


def probe_lody(sandbox):
    node = shutil.which("node")
    if node is None:
        return {"skipped": True, "reason": "Node.js was not found"}
    env = sandbox.env.copy()
    if os.environ.get("LODY_CLI_DIR"):
        env["LODY_CLI_DIR"] = os.environ["LODY_CLI_DIR"]
    result = run([node, Path(__file__).with_name("lody_probe.mjs"), sandbox.lody], sandbox, env)
    assert result.returncode in (0, 2), f"Lody probe exited {result.returncode}: {result.stderr}{result.stdout}"
    data = json.loads(result.stdout)
    assert bool(data.get("skipped")) == (result.returncode == 2), data
    return data


def skip_lody(checks, label, reason):
    print(f"SKIP {LODY} {label}: {reason}", flush=True)
    if os.environ.get("REQUIRE_LODY") == "1":
        print(f"FAIL {LODY} {label}: REQUIRE_LODY=1 forbids skipping", flush=True)
        checks.failures += 1


class ACP:
    """A bounded interactive client. Keep stdin open until the async suggestion has been observed."""
    def __init__(self, process):
        self.process = process
        self.lines = Queue()
        self.messages = []
        self.reader = Thread(target=self.read_stdout, daemon=True)
        self.reader.start()

    def read_stdout(self):
        for line in self.process.stdout:
            self.lines.put(line)
        self.lines.put(None)

    def send(self, method, request_id, params):
        request = dict(jsonrpc="2.0", id=request_id, method=method, params=params)
        self.process.stdin.write((json.dumps(request) + "\n").encode("utf-8"))
        self.process.stdin.flush()

    def until(self, predicate, description):
        deadline = time.monotonic() + TIMEOUT
        try:
            while True:
                line = self.lines.get(timeout=max(0, deadline - time.monotonic()))
                assert line is not None, f"ACP stdout ended before {description}: {self.messages!r}"
                msg = json.loads(line)
                self.messages.append(msg)
                if predicate(msg):
                    return msg
        except Empty:
            raise AssertionError(f"Timed out awaiting {description}: {self.messages!r}") from None

    def response(self, request_id):
        return self.until(lambda msg: msg.get("id") == request_id and "method" not in msg, f"response {request_id}")

    def finish(self, code=0):
        self.process.stdin.close()
        assert self.process.wait(timeout=TIMEOUT) == code, self.process.returncode
        self.reader.join(timeout=TIMEOUT)
        assert not self.reader.is_alive(), "ACP stdout was not closed"
        while (line := self.lines.get_nowait()) is not None:
            self.messages.append(json.loads(line))

    def suggestions(self):
        return [msg["params"] for msg in self.messages if msg.get("method") == SUGGESTION]


@contextmanager
def acp(command, sandbox, env):
    with TemporaryFile(dir=sandbox.work) as stderr, subprocess.Popen(
        command, env=env, cwd=sandbox.work, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
        stderr=stderr, start_new_session=True,
    ) as process:
        try:
            yield ACP(process)
        except Exception as error:
            with suppress(ProcessLookupError):
                os.killpg(process.pid, signal.SIGKILL)
            stderr.seek(0)
            detail = stderr.read().decode("utf-8", errors="replace").strip()
            if detail:
                raise AssertionError(f"{error}; agent/shim stderr: {detail}") from error
            raise
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGKILL)


def start_turn(client, sid, host_caps=CAPS):
    client.send("initialize", 1, {"protocolVersion": 1, "clientCapabilities": host_caps})
    reply = client.response(1)["result"]
    assert reply["protocolVersion"] == 1, reply
    client.send("session/prompt", 2, {"sessionId": sid, "prompt": [{"type": "text", "text": PROMPT}]})
    return reply


def assert_suggestion(command, sandbox, env, sid):
    with acp(command, sandbox, env) as client:
        reply = start_turn(client, sid)
        assert reply["agentCapabilities"] == CAPS, reply
        assert client.response(2)["result"] == {"stopReason": "end_turn"}
        client.until(lambda m: m.get("method") == SUGGESTION and m["params"]["result"]["text"] == "继续",
                     "the predicted suggestion")
        prediction = sandbox.wait_for_event(kind="prediction", sid=sid)
        assert prediction["delivered"] is True and prediction["text"] == "继续", prediction
        client.finish()
        assert client.suggestions() == [
            {"sessionId": sid, "result": {"type": "completed", "text": None}},
            {"sessionId": sid, "result": {"type": "completed", "text": "继续"},
             "suggestionId": prediction["stop_id"]},
        ], client.suggestions()


def file_identity(path):
    metadata = path.stat()
    return metadata.st_ino, stat.S_IMODE(metadata.st_mode), path.read_bytes()


def tree_hash(root):
    digest = hashlib.sha256()
    for path in [root, *sorted(root.rglob("*"))]:
        metadata = path.lstat()
        item = (str(path.relative_to(root)), metadata.st_mode, metadata.st_ino, metadata.st_mtime_ns)
        if path.is_symlink():
            item += (os.readlink(path),)
        elif path.is_file():
            item += (hashlib.sha256(path.read_bytes()).hexdigest(),)
        digest.update(json.dumps(item).encode("utf-8"))
    return digest.hexdigest()


def verify_registry(probe):
    expected = {agent_id: kind for kind, ids in (
        ("binary", BINARY), ("npx", NPX), ("uvx", ["fast-agent"]), ("local", LOCAL),
    ) for agent_id in ids}
    ids = Counter(agent["id"] for agent in probe["agents"])
    actual = {agent["id"]: agent["kind"] for agent in probe["agents"]}
    diff = {
        "missing": sorted(expected.keys() - actual.keys()),
        "added": sorted(actual.keys() - expected.keys()),
        "duplicate": sorted(agent_id for agent_id, count in ids.items() if count > 1),
        "kind_changed": {key: (expected[key], actual[key])
                         for key in sorted(expected.keys() & actual.keys()) if actual[key] != expected[key]},
    }
    counts = {"binary": 13, "npx": 18, "uvx": 1, "local": 7}
    assert (probe["registryCount"] == len(probe["agents"]) == 39 and probe["counts"] == counts
            and not any(diff.values())), f"expected 39 {counts}; got {probe['registryCount']} {probe['counts']}; {diff}"


def verify_launch(agent, probe, sandbox, compat=False):
    agent_id, kind, version = agent["id"], agent["kind"], agent["version"]
    if compat:
        expected_kind, command, args = COMPAT[agent_id]
        assert kind == expected_kind, (agent_id, kind, expected_kind)
    elif kind == "uvx":
        command, args = "uvx", [f"fast-agent-acp=={version}", "-x"]
    else:
        command, args = {"binary": BINARY, "npx": NPX, "local": LOCAL}[kind][agent_id]
    expected_env = dict(sandbox.env, **REGISTRY_ENV.get(agent_id, {}))
    expected_env["PATH"] = os.pathsep.join(map(str, [*sandbox.home_paths, sandbox.path]))
    if agent_id in {"kimi", "kimi-code"}:
        expected_env["PATH"] = str(sandbox.home / ".kimi-code/bin") + os.pathsep + expected_env["PATH"]
    if os.environ.get("LODY_CLI_DIR"):
        expected_env["LODY_CLI_DIR"] = os.environ["LODY_CLI_DIR"]
    if kind == "binary":
        platform = {"win32": "windows"}.get(probe["platform"], probe["platform"])
        arch = {"arm64": "aarch64", "x64": "x86_64"}[probe["arch"]]
        root = sandbox.lody / "acp-bin" / agent_id / version / f"{platform}-{arch}"
        paths = list(root.glob(command))
        assert len(paths) == 1 and paths[0].is_file(), paths
        command = str(paths[0])
    elif kind == "npx":
        package, command = command, "npx"
        prefix = []
        if agent_id == "claude-p":
            package += f"-{probe['platform']}-{probe['arch']}"
            prefix = ["--registry=https://registry.npmjs.org/"]
        args = [*prefix, "--prefer-offline", "-y", f"{package}@{version}", *args]
        expected_env.update({key: str(sandbox.cache) for key in CACHE_KEYS})
    assert (agent["command"], agent["args"]) == (command, args), (
        f"expected {[command, *args]!r}, got {[agent['command'], *agent['args']]!r}"
    )
    assert agent["hasBinaryDistribution"] == (kind == "binary" or agent_id in {"kilo", "sigit"}), agent
    # macOS supplies this key to Node at process startup independently of Lody.
    actual_env = {key: value for key, value in agent["env"].items() if key != "__CF_USER_TEXT_ENCODING"}
    delta = {key: (expected_env.get(key), actual_env.get(key)) for key in sorted(expected_env.keys() | actual_env.keys())
             if expected_env.get(key) != actual_env.get(key)}
    assert not delta, f"launch env differs (expected, actual): {delta}"


def is_launcher(path):
    return b"next-prompt: launcher" in path.read_bytes()[:400]


def verify_binary(agent, sandbox):
    command, args, env = (agent[key] for key in ("command", "args", "env"))
    agent_id = agent["id"]
    log = sandbox.work / f"{agent_id}.json"
    registry_env = REGISTRY_ENV.get(agent_id, {})
    env = dict(env, FAKE_AGENT_LOG=str(log), FAKE_AGENT_LOG_ENV=" ".join(registry_env))
    shim = [command]
    assert_suggestion([*shim, *args], sandbox, env, agent_id)
    receipt = json.loads(log.read_text())
    assert receipt["argv"] == args, receipt
    assert receipt["env"] == dict.fromkeys(CACHE_KEYS) | {"NEXT_PROMPT_SHIM": "1"} | registry_env, receipt

    result = run([*shim, *args, "--version"], sandbox, env)
    assert result.returncode == 0 and json.loads(result.stdout) == [*args, "--version"], result
    assert json.loads(log.read_text())["env"]["NEXT_PROMPT_SHIM"] is None, "version ran through the shim"

    # The pre-set shim marker must cause direct exec even for a full ACP turn.
    bypass = dict(env, NEXT_PROMPT_SHIM="1")
    sid = f"{agent_id}-passthrough"
    with acp([*shim, *args], sandbox, bypass) as client:
        reply = start_turn(client, sid)
        assert reply["agentCapabilities"] == {} and reply["_meta"]["fixturePid"] == client.process.pid, reply
        client.response(2)
        client.finish()
        assert client.suggestions() == [] and sandbox.events(sid=sid) == [], client.messages


def np_acp_entry(sandbox):
    launcher = sandbox.data / "runtime" / "launchers" / "np-acp"
    assert launcher.is_file() and os.access(launcher, os.X_OK), launcher
    return [launcher]


def verify_package(agent, repo, sandbox):
    agent_id, command, args, env = (agent[key] for key in ("id", "command", "args", "env"))
    log = sandbox.work / f"{agent_id}.json"
    # Test np-acp itself supplying the cache. The registry's cache injection was checked above.
    registry_env = REGISTRY_ENV.get(agent_id, {})
    env = dict(env, FAKE_AGENT_LOG=str(log), FAKE_AGENT_LOG_ENV=" ".join(registry_env))
    for key in CACHE_KEYS:
        env.pop(key, None)
    assert_suggestion([*np_acp_entry(sandbox), "--", command, *args], sandbox, env, agent_id)
    receipt = json.loads(log.read_text())
    cache = str(sandbox.cache) if agent["kind"] == "npx" else None
    assert receipt["argv"] == args, receipt
    assert receipt["env"] == dict.fromkeys(CACHE_KEYS, cache) | {"NEXT_PROMPT_SHIM": "1"} | registry_env, receipt


def run_matrix(repo, sandbox, probe, checks):
    agents = probe["agents"]
    with checks.case(LODY, "registry is exactly 39 = 13 binary + 18 npx + 1 uvx + 7 local"):
        verify_registry(probe)
    if checks.failures:
        return
    for agent in agents:
        with checks.case(LODY, f"{agent['id']}: exact {agent['kind']} launch spec and environment"):
            verify_launch(agent, probe, sandbox)
    compat = probe["compatAgents"]
    if probe["helperSource"] == "acp-runner" or compat:
        with checks.case(LODY, "six unique compat IDs disjoint from the regular registry"):
            ids = [agent["id"] for agent in compat]
            assert len(ids) == len(COMPAT) and set(ids) == set(COMPAT), ids
            assert set(ids).isdisjoint(agent["id"] for agent in agents), ids
        for agent in compat:
            with checks.case(LODY, f"compat {agent['id']}: exact {agent['kind']} launch spec and environment"):
                verify_launch(agent, probe, sandbox, compat=True)
    if checks.failures:
        return

    binaries = [agent for agent in agents if agent["kind"] == "binary"]
    originals, decoys = {}, {}
    for agent in binaries:
        agent_id = agent["id"]
        path = executable(Path(agent["command"]))
        originals[path] = file_identity(path)
        name = {"kiro": "kiro-cli-chat", "cortex-code": "cortex-helper",
                "gitlab-duo": "duo-helper", "poolside": "pool-helper"}.get(agent_id, f"{agent_id}-helper")
        decoy = executable(path.with_name(name), "#!/bin/sh\nexit 91\n")
        decoys[decoy] = file_identity(decoy)

    packages = [agent for agent in agents if agent["kind"] != "binary"]
    for command in sorted({agent["command"] for agent in packages}):
        executable(sandbox.path / command)
    executable(sandbox.cache / "_npx" / "fixture" / "node_modules" / ".bin" / "cached-agent")
    protected = {root: tree_hash(root) for root in [sandbox.cache, sandbox.path, *sandbox.home_paths]}

    binary_root = sandbox.lody / "acp-bin"
    initial_paths = set(binary_root.rglob("*"))
    with checks.case(EXEC, "install --only lody"):
        next_prompt(repo, sandbox, "install", "--only", "lody")
    with checks.case(f"{LODY} {EXEC} {AGENT}", "install wraps exactly the 13 resolved commands and leaves every decoy intact"):
        touched = {path for path in binary_root.rglob("*") if path.is_file() and is_launcher(path)}
        missing = sorted(str(path.relative_to(binary_root)) for path in originals.keys() - touched)
        extra = sorted(str(path.relative_to(binary_root)) for path in touched - originals.keys())
        changed_decoys = [str(path.relative_to(binary_root)) for path, identity in decoys.items()
                          if not path.is_file() or file_identity(path) != identity]
        assert not (missing or extra or changed_decoys), (
            f"missing launchers: {missing}; unexpected launchers: {extra}; changed decoys: {changed_decoys}"
        )
    with checks.case(EXEC, "install leaves the npm cache and all ACP PATH trees byte-for-byte unchanged"):
        assert {root: tree_hash(root) for root in protected} == protected

    try:
        for agent in binaries:
            with checks.case(f"{LODY} {WIRE}", f"{agent['id']}: live ACP, --version, and NEXT_PROMPT_SHIM passthrough"):
                assert is_launcher(Path(agent["command"])), f"No launcher at {agent['command']}"
                verify_binary(agent, sandbox)
    finally:
        with checks.case(EXEC, "uninstall --only lody"):
            next_prompt(repo, sandbox, "uninstall", "--only", "lody")
        with checks.case(f"{EXEC} {AGENT}", "after uninstall all 13 original inodes/modes are present with zero next-prompt artifacts"):
            changed = [path for path, identity in (originals | decoys).items()
                       if not path.is_file() or file_identity(path) != identity]
            paths = set(binary_root.rglob("*"))
            assert not changed and paths == initial_paths, (changed, paths - initial_paths, initial_paths - paths)
            assert not any("next-prompt" in path.name for path in paths)
            assert {root: tree_hash(root) for root in protected} == protected

    for agent in packages:
        with checks.case(f"{LODY} {WIRE}", f"{agent['id']}: np-acp preserves argv, cache env, and ACP suggestion"):
            verify_package(agent, repo, sandbox)

    with checks.case(f"{EXEC} {AGENT}", "np-acp fills both cache keys when only uppercase is inherited"):
        log = sandbox.work / "cache-uppercase-only.json"
        env = dict(sandbox.env, FAKE_AGENT_LOG=str(log), NPM_CONFIG_CACHE=str(sandbox.work / "other-cache"))
        result = run([*np_acp_entry(sandbox), sandbox.path / "npx", "--version"], sandbox, env)
        assert result.returncode == 0, result
        actual = json.loads(log.read_text())["env"]
        for key in CACHE_KEYS:
            assert actual[key] == str(sandbox.cache), actual


def main(repo, work, model):
    sandbox = Sandbox(work, model)
    checks = Checks()
    with checks.case(LODY, "probe the installed Lody CLI"):
        probe = probe_lody(sandbox)
    if checks.failures:
        return 1
    if probe.get("skipped"):
        skip_lody(checks, "registry matrix", probe["reason"])
    else:
        print(f"     {LODY} CLI bundle {probe['lodyCliDir']}", flush=True)
        run_matrix(repo.resolve(), sandbox, probe, checks)
    return int(bool(checks.failures))


if __name__ == "__main__":
    sys.exit(main(*map(Path, sys.argv[1:])))
