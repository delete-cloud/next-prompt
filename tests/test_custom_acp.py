"""Non-registry ACP providers launched through the real bin/np-acp entry point."""
import json
import os
from pathlib import Path
import shutil
import signal
import sys

# tests/run.sh runs Python in isolated mode. Share the matrix's stdio driver and fixture.
sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_lody_registry import (
    AGENT, CAPS, EXEC, GO_BINARY, LODY, NATIVE_CAPS, PROMPT, WIRE, Checks, Sandbox, acp, assert_suggestion,
    executable, next_prompt, probe_lody, run, skip_lody, start_turn,
)


def assert_bypass(command, sandbox, env, sid):
    before = sandbox.events()
    with acp(command, sandbox, env) as client:
        reply = start_turn(client, sid)
        assert reply == {"protocolVersion": 1, "agentCapabilities": {},
                         "_meta": {"fixturePid": client.process.pid}}, reply
        assert client.response(2)["result"] == {"stopReason": "end_turn"}
        client.finish()
        assert client.suggestions() == [], client.suggestions()
    assert sandbox.events() == before, "passthrough wrote adapter or turn events"


def main(repo, work, model):
    repo = repo.resolve()
    sandbox = Sandbox(work, model)
    checks = Checks()
    wrapper = repo / "bin/np-acp"
    if GO_BINARY:
        # Exercise the real published shell launcher against the freshly built Go binary.
        launcher_dir = sandbox.work / "go-bin"
        launcher_dir.mkdir()
        wrapper = launcher_dir / "np-acp"
        shutil.copy2(repo / "bin/np-acp", wrapper)
        # No NEXT_PROMPT_REPO: the launcher must find the binary without any repository.
        sandbox.env["NEXT_PROMPT_BIN"] = str(GO_BINARY)
    env = dict(sandbox.env)
    provider = executable(sandbox.work / "providers" / "my-agent")
    bare = executable(sandbox.path / "my-custom-acp")

    with checks.case(WIRE, "1. absolute path ACP provider"):
        assert "NEXT_PROMPT_REPO" not in env, env
        assert_suggestion([wrapper, provider, "--stdio"], sandbox, env, "absolute")

    if GO_BINARY:
        bare_env = {k: v for k, v in env.items() if k not in ("NEXT_PROMPT_BIN", "NEXT_PROMPT_REPO")}
        with checks.case(WIRE, "1b. bin/np-acp finds next-prompt on PATH without NEXT_PROMPT_BIN or NEXT_PROMPT_REPO"):
            np_dir = sandbox.work / "np-on-path"
            np_dir.mkdir()
            (np_dir / "next-prompt").symlink_to(GO_BINARY)
            assert not (wrapper.parent / "next-prompt").exists(), "the launcher copy must have no sibling binary"
            path_env = dict(bare_env, PATH=os.pathsep.join([str(np_dir), env["PATH"]]))
            assert_suggestion([wrapper, provider, "--stdio"], sandbox, path_env, "via-path")

        system = [p for p in ("/opt/homebrew/bin/next-prompt", "/usr/local/bin/next-prompt") if os.path.exists(p)]
        if system:
            print(f"SKIP {EXEC} 1c. no next-prompt anywhere: installed system-wide at {system[0]}", flush=True)
        else:
            with checks.case(EXEC, "1c. bin/np-acp with no next-prompt anywhere exits 127 with a clear error"):
                result = run([wrapper, provider], sandbox, bare_env)
                assert result.returncode == 127 and result.stdout == "", result
                assert "next-prompt binary not found" in result.stderr and "NEXT_PROMPT_BIN" in result.stderr, result

    probe = None
    with checks.case(LODY, "probe Lody's custom launch resolution"):
        probe = probe_lody(sandbox)
    if probe and probe.get("skipped"):
        skip_lody(checks, "2. custom launch expansion", probe["reason"])
    elif probe:
        with checks.case(f"{LODY} {WIRE}", "2. Lody expands ~/ command, preserves ~/ in args, and the resolved launch delivers a suggestion"):
            custom = probe["customProbe"]
            install_dir = sandbox.home / ".local/share/next-prompt"
            install_dir.parent.mkdir(parents=True, exist_ok=True)
            if GO_BINARY:
                (install_dir / "bin").mkdir(parents=True)
                (install_dir / "bin/np-acp").symlink_to(wrapper)
            else:
                install_dir.symlink_to(repo, target_is_directory=True)
            executable(sandbox.home / "bin/my-agent")
            assert custom["command"] == str(install_dir / "bin/np-acp"), custom
            assert custom["args"] == ["--source", "my-custom", "--", "~/bin/my-agent", "--stdio"], custom
            assert_suggestion([custom["command"], *custom["args"]], sandbox, env, "home-expansion")
            assert sandbox.events(kind="prompt", sid="home-expansion")[0]["source"] == "my-custom"

    node = shutil.which("node")
    if node:
        with checks.case(WIRE, "3. real node on PATH runs an ACP script"):
            (sandbox.path / "node").symlink_to(node)
            script = sandbox.work / "agent.mjs"
            script.write_text("""
import { createInterface } from "node:readline";
const send = message => console.log(JSON.stringify({ jsonrpc: "2.0", ...message }));
for await (const line of createInterface({ input: process.stdin })) {
  const { id, method, params } = JSON.parse(line);
  if (method === "initialize") {
    send({ id, result: { protocolVersion: 1, agentCapabilities: {} } });
  } else if (method === "session/prompt") {
    send({ method: "session/update", params: {
      sessionId: params.sessionId,
      update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "测试已通过。" } },
    } });
    send({ id, result: { stopReason: "end_turn" } });
  }
}
""", encoding="utf-8")
            assert_suggestion([wrapper, "--", "node", script], sandbox, env, "node")
    else:
        print(f"SKIP {EXEC} {AGENT} 3. real Node.js runtime was not found", flush=True)

    with checks.case(WIRE, "4. bare PATH lookup skips aliases of np-acp, the shim, and marked launchers"):
        decoy_dirs = [sandbox.work / name for name in ("self", "shim", "launcher")]
        for directory in decoy_dirs:
            directory.mkdir()
        (decoy_dirs[0] / bare.name).symlink_to(wrapper)
        shim_decoy = executable(sandbox.work / "np_acp_shim.py", "#!/bin/sh\nexit 92\n")
        (decoy_dirs[1] / bare.name).symlink_to(shim_decoy)
        executable(decoy_dirs[2] / bare.name, "#!/bin/sh\n# next-prompt: launcher\nexit 93\n")
        path = os.pathsep.join(map(str, [wrapper.parent, *decoy_dirs, sandbox.path]))
        lookup_env = dict(env, PATH=path)
        assert_suggestion(["np-acp", bare.name], sandbox, lookup_env, "bare")

    with checks.case(WIRE, "5. native capability and notification pass through unchanged, respected without writes"):
        sid = "native"
        with acp([wrapper, provider, "--native"], sandbox, env) as client:
            reply = start_turn(client, sid)
            assert reply["agentCapabilities"] == NATIVE_CAPS, reply
            client.response(2)
            client.finish()
            # The agent's own suggestions are a native signal: by default nothing is logged or predicted.
            assert not sandbox.events(pid=client.process.pid) and not sandbox.events(sid=sid), sandbox.events(sid=sid)
            assert client.suggestions() == [
                {"sessionId": sid, "suggestionId": "native-id",
                 "result": {"type": "completed", "text": "原生建议"}}
            ], client.suggestions()

    with checks.case(WIRE, "6. host without Lody capability gets untouched initialize and no notification, with the turn logged"):
        sid = "host-without-capability"
        with acp([wrapper, provider], sandbox, env) as client:
            reply = start_turn(client, sid, host_caps={})
            pid = reply["_meta"]["fixturePid"]
            assert isinstance(pid, int) and pid != client.process.pid, reply
            assert reply == {"protocolVersion": 1, "agentCapabilities": {},
                             "_meta": {"fixturePid": pid}}, reply
            client.response(2)
            assert sandbox.wait_for_event(kind="prompt", sid=sid)["prompt"] == PROMPT
            assert sandbox.wait_for_event(kind="stop", sid=sid)["outcome"] == "completed"
            prediction = sandbox.wait_for_event(kind="prediction", sid=sid)
            assert prediction["text"] == "继续" and prediction["delivered"] is False, prediction
            client.finish()
            assert client.suggestions() == [], client.suggestions()

    with checks.case(f"{EXEC} {AGENT}", "7. off, NEXT_PROMPT_DISABLE, LODY_TITLE_AGENT, and NON_ACP_ARGS exec directly"):
        next_prompt(repo, sandbox, "off")
        try:
            assert (sandbox.data / "disabled").is_file()
            assert_bypass([wrapper, provider], sandbox, env, "disabled-file")
        finally:
            next_prompt(repo, sandbox, "on")
        assert not (sandbox.data / "disabled").exists()
        for key in ("NEXT_PROMPT_DISABLE", "LODY_TITLE_AGENT"):
            assert_bypass([wrapper, provider], sandbox, dict(env, **{key: "1"}), key)
        log = sandbox.work / "non-acp.json"
        for flag in ("--login", "--list-extensions", "--version", "-V", "--help", "-h"):
            result = run([wrapper, provider, "acp", flag], sandbox, dict(env, FAKE_AGENT_LOG=str(log)))
            assert result.returncode == 0 and json.loads(result.stdout) == ["acp", flag], result
            assert json.loads(log.read_text())["env"]["NEXT_PROMPT_SHIM"] is None, flag

    with checks.case(EXEC, "8. absent command, missing bare command, and missing path return 127 with np-acp diagnostic"):
        result = run([wrapper], sandbox)
        assert result.returncode == 127 and result.stdout == "", result
        assert result.stderr.startswith("np-acp:") and "not found" in result.stderr, result
        for missing in ("does-not-exist-acp", str(sandbox.work / "missing-agent")):
            result = run([wrapper, "--", missing], sandbox)
            assert result.returncode == 127 and result.stdout == "", result
            assert result.stderr.startswith("np-acp:") and "not found" in result.stderr and missing in result.stderr, result

    with checks.case(f"{EXEC} {AGENT}", "9. propagates exit 42 and forwards SIGTERM, with the same terminating signal"):
        result = run([wrapper, provider, "--exit-42"], sandbox)
        assert result.returncode == 42, result
        with acp([wrapper, provider], sandbox, env) as client:
            client.send("initialize", 1, {"protocolVersion": 1, "clientCapabilities": CAPS})
            assert client.response(1)["result"]["agentCapabilities"] == CAPS
            client.process.send_signal(signal.SIGTERM)
            client.finish(-signal.SIGTERM)

    with checks.case(WIRE, "10. spaces, Chinese UTF-8, an empty arg, and literal shell metacharacters survive"):
        provider = executable(sandbox.work / "带 空格" / "agent")
        args = ["two words", "中文 参数", "", "*", "--literal=你好 世界"]
        log = sandbox.work / "utf8.json"
        assert_suggestion([wrapper, "--", provider, *args], sandbox, dict(env, FAKE_AGENT_LOG=str(log)), "utf8")
        assert json.loads(log.read_text())["argv"] == args

    with checks.case(WIRE, "11. npx, uvx, and bare command derive the expected source in events.jsonl"):
        executable(sandbox.path / "npx")
        executable(sandbox.path / "uvx")
        for source, argv in (
            ("pkg", ["npx", "-y", "@scope/pkg@1.2.3", "--acp"]),
            ("fast-agent-acp", ["uvx", "fast-agent-acp==0.2"]),
            ("my-custom-acp", ["my-custom-acp"]),
        ):
            sid = f"source-{source}"
            assert_suggestion([wrapper, *argv], sandbox, env, sid)
            for kind in ("prompt", "stop", "prediction"):
                records = sandbox.events(kind=kind, sid=sid)
                assert [record["source"] for record in records] == [source], records

    return int(bool(checks.failures))


if __name__ == "__main__":
    sys.exit(main(*map(Path, sys.argv[1:])))
