"""Go port of the stdio cases from lody-claude-suggest @ 361a21b (uvk).

The Go stack does not include that branch, so its fixtures live beside this runner.
"""

import json
import os
import platform
from pathlib import Path
from queue import Queue
import shutil
import signal
import subprocess
import sys
from threading import Thread
import time
import unittest
import uuid


WORK, MODEL = map(Path, sys.argv[1:3])
GO_BINARY = os.environ["NP_TEST_GO_BINARY"]
ARCH = {"x86_64": "x64", "aarch64": "arm64"}.get(platform.machine(), platform.machine())
PLATFORM = sys.platform + "-" + ARCH
STREAM = ["--output-format", "stream-json", "--input-format", "stream-json"]
TIMEOUT = 8


class ClaudeShimTests(unittest.TestCase):
    def setUp(self):
        self.work = WORK / self._testMethodName
        self.work.mkdir()
        self.wrapper = self.work / "claude-np"
        self.wrapper.symlink_to(GO_BINARY)
        self.sid = str(uuid.uuid4())
        self.data = self.work / "data"
        self.lody = self.work / "lody"
        self.home = self.work / "home"
        self.home.mkdir()
        self.real = self.managed_claude("2.1.331")
        self.env = {k: v for k, v in os.environ.items() if not k.startswith(("NEXT_PROMPT", "NP_SHADOW", "LODY_"))}
        self.env.pop("CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION", None)
        self.env.update(HOME=str(self.home), LODY_DATA_DIR=str(self.lody), NEXT_PROMPT_HOME=str(self.data),
                        NEXT_PROMPT_BASE_URL="http://127.0.0.1:" + (MODEL / "port").read_text(),
                        NEXT_PROMPT_TOKEN="fixture", NEXT_PROMPT_MODEL="stub", FAKE_CLAUDE_SID=self.sid)
        (MODEL / "reply.txt").write_text("接着跑测试", encoding="utf-8")
        (MODEL / "delay.txt").write_text("0")
        self.addCleanup((MODEL / "delay.txt").write_text, "0")

    def managed_claude(self, version, generation="", complete=True, installed_at="2026-12-01T00:00:00Z"):
        directory = self.lody / "agent-binaries" / "claude-code" / version / (PLATFORM + generation)
        directory.mkdir(parents=True)
        path = directory / "claude"
        # The fixture's own shebang names /usr/bin/python3; run it with this interpreter on any host instead.
        source = Path(__file__).with_name("fake_claude.py").read_text(encoding="utf-8")
        assert source.startswith("#!") and not any(c.isspace() for c in sys.executable), sys.executable
        path.write_text(f"#!{sys.executable} -I\n" + source.split("\n", 1)[1], encoding="utf-8")
        path.chmod(0o751)
        if complete:
            directory.joinpath(".lody-complete").touch()
        directory.joinpath("metadata.json").write_text(json.dumps(
            {"schemaVersion": 1, "runtimeName": "claude-code", "runtimeVersion": version, "platformArch": PLATFORM,
             "command": "claude", "installedAt": installed_at, "archiveSha256": "a" * 64, "archiveSize": 1}))
        return path

    def spawn(self, args=None, extra=None):
        cmd = [self.wrapper]
        proc = subprocess.Popen(cmd + (STREAM if args is None else args), cwd=self.work, env=dict(self.env, **(extra or {})),
                                stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        lines = Queue()

        def read_stdout():
            for line in proc.stdout:
                lines.put(line)
            lines.put(b"")

        reader = Thread(target=read_stdout, daemon=True)
        reader.start()

        def cleanup():
            if proc.poll() is None:
                proc.terminate()
            try:
                proc.wait(timeout=TIMEOUT)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=TIMEOUT)
            reader.join(timeout=TIMEOUT)
            proc.stdin.close()
            proc.stdout.close()
            proc.stderr.close()

        self.addCleanup(cleanup)
        return proc, lines

    def send(self, proc, message):
        raw = message if isinstance(message, bytes) else (json.dumps(message, ensure_ascii=False) + "\n").encode()
        proc.stdin.write(raw)
        proc.stdin.flush()

    def send_user(self, proc, mode=None, sid=None, text="改一下安装指引"):
        message = {"type": "user", "uuid": str(uuid.uuid4()), "session_id": sid, "fixture": mode,
                   "message": {"role": "user", "content": [{"type": "text", "text": text}]}}
        self.send(proc, message)
        return message["uuid"]

    def receive(self, lines, kind=None):
        message = json.loads(lines.get(timeout=TIMEOUT))
        if kind:
            self.assertEqual(message["type"], kind, message)
        return message

    def finish(self, proc, lines):
        proc.stdin.close()
        self.assertEqual(proc.wait(timeout=TIMEOUT), 0)
        rest = []
        while True:
            line = lines.get(timeout=TIMEOUT)
            if not line:
                return rest
            rest.append(json.loads(line))

    def events(self, kind):
        rows = []
        for name in ("events.jsonl", "eval.jsonl"):
            path = self.data / name
            if path.is_file():
                rows.extend(path.read_text(encoding="utf-8").splitlines())
        return [event for event in map(json.loads, rows) if event["kind"] == kind]

    def wait_for(self, predicate):
        deadline = time.monotonic() + TIMEOUT
        while time.monotonic() < deadline:
            if predicate():
                return
            time.sleep(0.02)
        self.fail("timed out waiting for event")

    def np(self, *args):
        result = subprocess.run([GO_BINARY, *args], env=self.env, cwd=self.work,
                                input="{}", text=True, capture_output=True, timeout=TIMEOUT)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout

    def test_completion_and_native_first_in_default_mode(self):
        (MODEL / "delay.txt").write_text("0.6")
        proc, lines = self.spawn()
        probe = self.receive(lines, "probe")
        self.assertNotEqual(probe["pid"], proc.pid)
        self.assertEqual((probe["argv0"], probe["executable"]), (str(self.real.resolve()),) * 2)
        self.assertEqual((probe["shim"], probe["native"]), ("1", None))
        self.send_user(proc)
        self.assertEqual(self.receive(lines, "system")["session_id"], self.sid)
        self.receive(lines, "assistant")
        self.assertEqual(self.receive(lines, "result")["result"], "来自 result 的正文")
        after_result = [self.receive(lines), self.receive(lines)]
        self.assertEqual(sorted(msg["type"] for msg in after_result), ["probe", "prompt_suggestion"])
        suggestion = next(msg for msg in after_result if msg["type"] == "prompt_suggestion")
        self.assertEqual((suggestion["session_id"], suggestion["suggestion"]), (self.sid, "接着跑测试"))
        self.assertEqual(uuid.UUID(suggestion["uuid"]).version, 4)
        self.wait_for(lambda: self.events("prediction"))
        prediction, = self.events("prediction")
        self.assertIs(prediction["delivered"], True)
        self.assertEqual((prediction["source"], prediction["sid"]), ("claude", self.sid))
        native, = self.events("prediction_alt")
        stop, = self.events("stop")
        self.assertEqual(native["stop_id"], prediction["stop_id"])
        self.assertEqual(native["stop_id"], stop["stop_id"])
        self.assertEqual((native["source"], native["sid"], native["model_id"], native["text"], native["filter"]),
                         ("claude", self.sid, "claude-code/native", "Claude 原生建议", None))
        self.assertLess(native["ts"], prediction["ts"])
        prompt, = self.events("prompt")
        self.assertEqual((prompt["sid"], prompt["prompt"], prompt["host"]["shim"]),
                         (self.sid, "改一下安装指引", True))
        self.assertEqual(self.finish(proc, lines), [])

    def test_native_mode_forwards_only_native_even_when_filtered(self):
        self.data.mkdir()
        (self.data / "config.json").write_text(json.dumps({"claude_suggestion": "native"}))
        proc, lines = self.spawn(extra={"FAKE_CLAUDE_NATIVE_TEXT": "要继续吗？"})
        self.assertIsNone(self.receive(lines, "probe")["native"])
        self.send_user(proc)
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.receive(lines, "result")
        self.assertEqual(self.receive(lines, "prompt_suggestion"),
                         {"type": "prompt_suggestion", "session_id": self.sid, "uuid": "native-id", "suggestion": "要继续吗？"})
        self.receive(lines, "probe")
        self.wait_for(lambda: self.events("prediction"))
        primary, = self.events("prediction")
        native, = self.events("prediction_alt")
        # Legacy native mode is a shadow prediction: never offered to a channel.
        self.assertTrue("delivered" not in primary and primary.get("shadow") is True, primary)
        self.assertEqual(primary["text"], "接着跑测试")
        self.assertEqual((native["stop_id"], native["text"], native["filter"]),
                         (primary["stop_id"], "要继续吗？", "question"))
        self.assertEqual(self.finish(proc, lines), [])

    def write_config(self, config):
        self.data.mkdir(exist_ok=True)
        (self.data / "config.json").write_text(json.dumps(config))

    def assert_no_writes(self):
        written = sorted(p.name for p in self.data.iterdir() if p.name != "config.json")
        self.assertEqual(written, [])

    def test_respect_policy_execs_claude_untouched(self):
        self.write_config({"native_suggestions": {"claude": "respect"}})
        proc, lines = self.spawn()
        probe = self.receive(lines, "probe")
        self.assertEqual((probe["pid"], probe["shim"]), (proc.pid, None))
        self.send_user(proc)
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.receive(lines, "result")
        self.assertEqual(self.receive(lines, "prompt_suggestion")["suggestion"], "Claude 原生建议")
        self.receive(lines, "probe")
        self.assertEqual(self.finish(proc, lines), [])
        self.assert_no_writes()

    def test_shadow_policy_forwards_native_and_predicts_silently(self):
        self.write_config({"native_suggestions": {"claude": "shadow"}})
        proc, lines = self.spawn()
        self.assertEqual(self.receive(lines, "probe")["shim"], "1")
        self.send_user(proc)
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.receive(lines, "result")
        self.assertEqual(self.receive(lines, "prompt_suggestion")["uuid"], "native-id")
        self.receive(lines, "probe")
        self.wait_for(lambda: self.events("prediction"))
        primary, = self.events("prediction")
        native, = self.events("prediction_alt")
        self.assertTrue("delivered" not in primary and primary.get("shadow") is True, primary)
        self.assertEqual((primary["text"], native["stop_id"]), ("接着跑测试", primary["stop_id"]))
        self.assertEqual(self.finish(proc, lines), [])
        # Shadow predictions are never surfaced by last/paste.
        last = subprocess.run([GO_BINARY, "last", "--json"], env=self.env, cwd=self.work, capture_output=True, timeout=TIMEOUT)
        self.assertEqual((last.returncode, last.stdout), (1, b""))

    def test_mid_session_switch_to_respect_stops_writes_and_injection(self):
        (MODEL / "delay.txt").write_text("1.5")
        request_path = MODEL / "requests.log"
        before = request_path.stat().st_size if request_path.exists() else 0
        proc, lines = self.spawn()
        self.receive(lines, "probe")
        self.send_user(proc, "late-native", self.sid)
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.receive(lines, "result")
        self.receive(lines, "probe")
        # Wait until the override prediction is genuinely in flight when the policy changes.
        self.wait_for(lambda: self.events("stop"))
        self.wait_for(lambda: request_path.exists() and request_path.stat().st_size > before)
        in_flight_at = time.monotonic()
        self.write_config({"native_suggestions": {"claude": "respect"}})
        self.send(proc, {"type": "control_request", "request_id": "release-native",
                         "request": {"subtype": "release_fixture_native"}})
        self.receive(lines, "control_response")
        self.assertEqual(self.receive(lines, "prompt_suggestion")["uuid"], "native-id")
        # A later turn is neither logged nor predicted; Claude's own suggestion passes through.
        self.send_user(proc, None, self.sid, "再来一次")
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.receive(lines, "result")
        self.assertEqual(self.receive(lines, "prompt_suggestion")["uuid"], "native-id")
        self.receive(lines, "probe")
        # Wait comfortably past the 1.5s fake model delay (1.0s margin) while failing early on any leak.
        settle_until = in_flight_at + 2.5
        while time.monotonic() < settle_until:
            self.assertTrue(lines.empty(), "unexpected output during respect settle window")
            self.assertEqual((self.events("prediction"), self.events("prediction_alt")), ([], []))
            time.sleep(0.05)
        self.assertEqual(self.finish(proc, lines), [])
        self.assertEqual((len(self.events("prompt")), len(self.events("stop"))), (1, 1))
        self.assertEqual((self.events("prediction"), self.events("prediction_alt")), ([], []))
        self.assertFalse((self.data / "errors.log").exists())

    def test_late_native_compares_with_followup_in_report(self):
        proc, lines = self.spawn()
        self.receive(lines, "probe")
        self.send_user(proc, "late-native", self.sid)
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.receive(lines, "result")
        after_result = [self.receive(lines), self.receive(lines)]
        self.assertEqual([msg["suggestion"] for msg in after_result if msg["type"] == "prompt_suggestion"],
                         ["接着跑测试"])
        self.wait_for(lambda: self.events("prediction"))
        primary, = self.events("prediction")
        self.assertEqual(self.events("prediction_alt"), [])
        marker = self.send_user(proc, "pending", self.sid, "Claude 原生建议")
        self.assertEqual(self.receive(lines, "ack")["uuid"], marker)
        self.send(proc, {"type": "control_request", "request_id": "release-native",
                         "request": {"subtype": "release_fixture_native"}})
        self.assertEqual(self.receive(lines, "control_response")["request_id"], "release-native")
        self.wait_for(lambda: self.events("prediction_alt"))
        native, = self.events("prediction_alt")
        self.assertEqual(native["stop_id"], primary["stop_id"])
        self.assertGreater(native["ts"], primary["ts"])
        self.assertEqual(self.finish(proc, lines), [])

        report = self.np("report", "--all")
        self.assertIn("model comparison, same turns and same context:", report)
        self.assertTrue(any(line.split()[:4] == ["claude-code/native", "1", "1", "1"]
                            for line in report.splitlines()), report)
        (MODEL / "reply.txt").write_text("SAME")
        judged = self.np("report", "--all", "--judge")
        self.assertIn("judged 2 new predictions", judged)
        self.assertTrue(any(line.split()[:6] == ["claude-code/native", "1", "1", "1", "1", "1"]
                            for line in judged.splitlines()), judged)
        self.assertEqual({e["text"] for e in self.events("judge")}, {"接着跑测试", "Claude 原生建议"})

    def test_resume_and_input_session_id_fallbacks(self):
        for args, input_sid, expected in (
            (STREAM + ["--resume=resume-id"], None, "resume-id"),
            (["--output-format=stream-json"], "input-id", "input-id"),
        ):
            with self.subTest(expected=expected):
                proc, lines = self.spawn(args)
                self.receive(lines, "probe")
                self.send_user(proc, "no-init", input_sid)
                self.receive(lines, "assistant")
                self.receive(lines, "result")
                messages = [self.receive(lines), self.receive(lines)]
                self.assertEqual([msg["session_id"] for msg in messages if msg["type"] == "prompt_suggestion"],
                                 [expected])
                self.wait_for(lambda: any(event["sid"] == expected for event in self.events("prediction")))
                self.assertEqual(self.finish(proc, lines), [])
                self.assertEqual([p["sid"] for p in self.events("prompt") if p["sid"] == expected], [expected])

    def test_assistant_fallback(self):
        proc, lines = self.spawn()
        self.receive(lines, "probe")
        self.send_user(proc, "assistant-only", self.sid)
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.assertNotIn("result", self.receive(lines, "result"))
        [self.receive(lines) for _ in range(2)]
        self.wait_for(lambda: self.events("prediction"))
        stop, = self.events("stop")
        self.assertEqual(stop["assistant"], "来自 assistant 的正文")
        self.assertEqual(self.finish(proc, lines), [])

    def test_non_success(self):
        proc, lines = self.spawn()
        self.receive(lines, "probe")
        request_path = MODEL / "requests.log"
        before = request_path.read_bytes() if request_path.exists() else b""
        for mode in ("cancelled", "error", "error-flag"):
            self.send_user(proc, mode, self.sid)
            self.receive(lines, "system")
            self.receive(lines, "assistant")
            self.receive(lines, "result")
            self.assertTrue(self.receive(lines, "probe")["after_native"])
        self.assertEqual(self.finish(proc, lines), [])
        self.assertEqual([(e["outcome"], e["skip"]) for e in self.events("stop")],
                         [("cancelled", "cancelled"), ("failed", "failed"), ("failed", "failed")])
        self.assertEqual(self.events("prediction"), [])
        self.assertEqual(request_path.read_bytes() if request_path.exists() else b"", before)

    def test_interrupt_request(self):
        proc, lines = self.spawn()
        self.receive(lines, "probe")
        self.send_user(proc, "pending", self.sid)
        self.receive(lines, "ack")
        self.send(proc, {"type": "control_request", "request_id": "cancel", "request": {"subtype": "interrupt"}})
        self.assertEqual(self.receive(lines, "control_response")["request_id"], "cancel")
        self.assertEqual(self.receive(lines, "result")["subtype"], "success")
        self.assertEqual(self.finish(proc, lines), [])
        self.assertEqual([event["outcome"] for event in self.events("stop")], ["cancelled"])

    def test_stale_suggestion(self):
        (MODEL / "delay.txt").write_text("1.5")
        request_path = MODEL / "requests.log"
        before = request_path.stat().st_size if request_path.exists() else 0
        proc, lines = self.spawn()
        self.receive(lines, "probe")
        self.send_user(proc)
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.receive(lines, "result")
        self.receive(lines, "probe")
        self.wait_for(lambda: request_path.exists() and request_path.stat().st_size > before)
        marker = self.send_user(proc, "pending")
        self.assertEqual(self.receive(lines, "ack")["uuid"], marker)
        self.wait_for(lambda: self.events("prediction"))
        prediction, = self.events("prediction")
        self.assertIs(prediction["delivered"], False)
        self.assertIs(prediction["stale"], True)
        self.assertEqual(self.finish(proc, lines), [])

    def test_raw_lines_and_exit_code(self):
        proc, lines = self.spawn()
        self.receive(lines, "probe")
        for raw in (b"raw bytes \xff with spaces  \r\n", b'{"large":"' + b"x" * 2_100_000 + b'"}\n'):
            self.send(proc, raw)
            self.assertEqual(lines.get(timeout=TIMEOUT), raw)
        self.send_user(proc, "exit", self.sid)
        self.assertEqual(proc.wait(timeout=TIMEOUT), 23)
        self.assertEqual(proc.stderr.read(), b"fake child stderr\n")
        self.assertEqual(lines.get(timeout=TIMEOUT), b"")

    def test_signal(self):
        proc, lines = self.spawn()
        self.receive(lines, "probe")
        proc.send_signal(signal.SIGHUP)
        self.assertEqual(proc.wait(timeout=TIMEOUT), -signal.SIGHUP)

    def test_exec_bypasses(self):
        unavailable = self.work / "unavailable-data"
        unavailable.touch()
        cases = [
            (["--version"], {}),
            (["--output-format", "text", "--", "--output-format=stream-json"], {}),
            (STREAM, {"LODY_TITLE_AGENT": "1"}),
            (STREAM, {"NEXT_PROMPT_DISABLE": "1"}),
            (STREAM, {"NEXT_PROMPT_SHIM": "1"}),
            (STREAM, {"NEXT_PROMPT_HOME": str(unavailable)}),
        ]
        for args, extra in cases:
            with self.subTest(args=args, extra=extra):
                proc, lines = self.spawn(args, extra)
                probe = self.receive(lines, "probe")
                self.assertEqual(probe["pid"], proc.pid)
                self.assertEqual(probe["argv0"], str(self.real.resolve()))
                self.assertIsNone(probe["native"])
                self.assertEqual(self.finish(proc, lines), [])
        self.data.mkdir(exist_ok=True)
        (self.data / "disabled").touch()
        proc, lines = self.spawn()
        self.assertEqual(self.receive(lines, "probe")["pid"], proc.pid)
        self.assertEqual(self.finish(proc, lines), [])
        self.assertEqual(self.events("prompt"), [])

    def test_internal_exception_preserves_transport(self):
        (self.data / "events.jsonl").mkdir(parents=True)
        proc, lines = self.spawn()
        self.assertEqual(self.receive(lines, "probe")["shim"], "1")
        self.send_user(proc, sid=self.sid)
        self.receive(lines, "system")
        self.receive(lines, "assistant")
        self.assertEqual(self.receive(lines, "result")["result"], "来自 result 的正文")
        self.assertTrue(self.receive(lines, "probe")["after_native"])
        self.assertEqual(self.finish(proc, lines), [])
        self.assertEqual(proc.stderr.read(), b"")
        self.assertIn("is not a regular file", (self.data / "errors.log").read_text())

    def assert_resolves_to(self, path, extra=None):
        proc, lines = self.spawn(["--version"], extra)
        probe = self.receive(lines, "probe")
        self.assertEqual((probe["argv0"], probe["executable"]), (str(path.resolve()),) * 2)
        self.assertEqual(self.finish(proc, lines), [])

    def test_resolver_priority_and_version_order(self):
        self.managed_claude("2.1.99", installed_at="2026-12-02T00:00:00Z")
        self.managed_claude("2.1.999", complete=False)
        damaged = self.managed_claude("2.1.998")
        damaged.with_name("metadata.json").write_text("{}")
        generation = self.managed_claude("2.1.331", ".gen-fixture", installed_at="2026-12-03T00:00:00Z")
        self.assert_resolves_to(generation)
        manual = self.home / "manual-claude"
        manual.symlink_to(self.real)
        self.assert_resolves_to(self.real, {"NEXT_PROMPT_CLAUDE_REAL": "~/manual-claude"})

    def test_resolver_skips_self_and_uses_local_fallback(self):
        own = self.home / "wrapper-link"
        own.symlink_to(self.wrapper)
        self.assert_resolves_to(self.real, {"NEXT_PROMPT_CLAUDE_REAL": str(own)})
        local = self.home / ".local/bin/claude"
        local.parent.mkdir(parents=True)
        binary = self.home / "real-local-claude"
        self.real.rename(binary)
        local.symlink_to(binary)
        self.assert_resolves_to(binary)

    def test_go_override_uses_resolved_executable_on_both_paths(self):
        probe_file = self.work / "execpath.go"
        probe_file.write_text(r"""
package main

import (
"encoding/json"
"os"
)

func main() {
path, err := os.Executable()
if err != nil {
    os.Exit(2)
}
json.NewEncoder(os.Stdout).Encode(map[string]any{
    "type": "probe", "pid": os.Getpid(), "argv0": os.Args[0], "executable": path,
})
}
""")
        target = self.work / "native-claude"
        subprocess.run(["go", "build", "-o", target, probe_file], check=True, capture_output=True, timeout=60)
        alias = self.home / "claude-alias"
        alias.symlink_to(target)
        for args in (["--version"], STREAM):
            with self.subTest(args=args):
                proc, lines = self.spawn(args, {"NEXT_PROMPT_CLAUDE_REAL": str(alias)})
                probe = self.receive(lines, "probe")
                self.assertEqual((probe["argv0"], probe["executable"]), (str(target.resolve()),) * 2)
                self.assertEqual(probe["pid"] == proc.pid, args != STREAM)
                self.assertEqual(self.finish(proc, lines), [])

    @unittest.skipUnless(shutil.which("zsh"), "zsh is not installed")
    def test_native_search_identity_and_inode_survive_sync(self):
        # zsh is a native stand-in that recognizes -G and exposes the received argv[0].
        shutil.copyfile(os.path.realpath(shutil.which("zsh")), self.real)
        if sys.platform == "darwin":
            # macOS will execute this throwaway copy with an ad-hoc signature.
            subprocess.run(["/usr/bin/codesign", "--force", "--sign", "-", self.real],
                           check=True, capture_output=True, timeout=TIMEOUT)
        inode = self.real.stat().st_ino
        self.np("install", "--only", "lody")
        config = self.data / "config.json"
        cfg = json.loads(config.read_text())
        cfg["lody_claude"] = True  # obsolete setting left by the previous implementation
        config.write_text(json.dumps(cfg))
        self.np("hook", "--source", "claude")
        result = subprocess.run(["ugrep", "-G", "-fc", 'print -r -- "$0"'], executable=self.real,
                                env=self.env, capture_output=True, text=True, timeout=TIMEOUT)
        self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "ugrep\n", ""))
        self.assertEqual(self.real.stat().st_ino, inode)
        self.assertFalse(self.real.with_name("claude.next-prompt-orig").exists())
        self.assertNotIn("lody_claude", self.np("status"))

    @unittest.skipUnless(PLATFORM == "darwin-arm64", "legacy launcher was installed only on darwin-arm64")
    def test_legacy_launcher_is_restored_by_sync_and_uninstall(self):
        original = self.real.with_name("claude.next-prompt-orig")
        inode = self.real.stat().st_ino
        # Any hook run syncs Lody's launchers; Claude's own hook is idle under the default respect policy.
        for args in (("hook", "--source", "codex"), ("uninstall", "--only", "lody")):
            with self.subTest(args=args):
                self.np("install", "--only", "lody")
                config = self.data / "config.json"
                cfg = json.loads(config.read_text())
                cfg["lody_claude"] = True
                config.write_text(json.dumps(cfg))
                self.real.rename(original)
                self.real.write_text("#!/bin/sh\n# next-prompt: launcher for Lody's claude-code, legacy fixture.\n")
                self.real.chmod(0o755)
                self.np(*args)
                self.assertEqual(self.real.stat().st_ino, inode)
                self.assertEqual(self.real.stat().st_mode & 0o777, 0o751)
                self.assertFalse(original.exists())


if __name__ == "__main__":
    unittest.main(argv=[sys.argv[0], *sys.argv[3:]], verbosity=2)
