// The Paseo plugin's wire to the core (paseo-plugin/server/turn.ts): resolveCoreCommand finds the core CLI
// without a Python fallback (with macOS/Linux and Windows path rules, both checked on every host), readTurns
// keeps only the latest turn, and turnEnded terminates its child on abort and on timeout, escalating to
// SIGKILL on Unix.
// Imports the .ts source directly, which needs Node's built-in type stripping (Node 22.18+ / 23.6+).
// Runs on macOS, Linux and Windows; the core stub is a Node script, so no shell is needed.
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join, resolve as resolvePath, win32 } from "node:path";
import { pathToFileURL } from "node:url";

const repo = resolvePath(process.argv[2]);
const WIN = process.platform === "win32";
const dir = mkdtempSync(join(tmpdir(), "next-prompt-paseo-"));
const startCwd = process.cwd();
let failed = 0;
const check = (ok, label) => {
	console.log(`${ok ? "PASS" : "FAIL"} [paseo] ${label}`);
	if (!ok) failed++;
};
const skip = (label) => console.log(`SKIP [paseo] ${label}`);

// The core stub. Handlers are in place before the pid is written, so a test that sees the pid can rely on them.
const stubJs = `"use strict";
const fs = require("node:fs");
const path = require("node:path");
const dir = process.env.NP_STUB_DIR;
const mode = fs.readFileSync(path.join(dir, "mode"), "utf8").trim();
if (mode === "answer") {
	process.stdin.resume();
	process.stdin.on("end", () => process.stdout.write('{"type":"clear","session":"s1"}\\n'));
} else if (mode === "hang") {
	setTimeout(() => {}, 30000);
} else if (mode === "ignore") {
	process.on("SIGTERM", () => {});
	setTimeout(() => {}, 30000);
} else {
	process.exitCode = 2;
}
fs.writeFileSync(path.join(dir, "pid"), String(process.pid));
`;
if (WIN) {
	// Windows cannot spawn a .cmd/.bat without a shell (Node >= 20.12 rejects it with EINVAL), and turn.ts
	// spawns without one. So the core is node.exe itself: turnEnded runs `<core> turn`, and with the working
	// directory set to the stub directory, `node.exe turn` runs the stub saved as ./turn.
	writeFileSync(join(dir, "turn"), stubJs);
	process.chdir(dir);
	process.env.NEXT_PROMPT_BIN = process.execPath;
} else {
	// `exec` keeps the pid, so the pid the stub writes is the child turnEnded spawned.
	writeFileSync(join(dir, "stub.cjs"), stubJs);
	const stub = join(dir, "core");
	writeFileSync(stub, `#!/bin/sh\nexec "${process.execPath}" "${join(dir, "stub.cjs")}"\n`);
	chmodSync(stub, 0o755);
	process.env.NEXT_PROMPT_BIN = stub;
}
process.env.NP_STUB_DIR = dir;
const { readTurns, resolveCoreCommand, turnEnded } = await import(pathToFileURL(join(repo, "paseo-plugin/server/turn.ts")).href);

const alive = (pid) => {
	if (Number.isNaN(pid)) return false;
	try {
		process.kill(pid, 0);
		return true;
	} catch {
		return false;
	}
};
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function waitFor(ready, ms) {
	const end = Date.now() + ms;
	while (!ready()) {
		if (Date.now() > end) return false;
		await sleep(20);
	}
	return true;
}
const turn = { source: "paseo", sid: "s1", outcome: "completed", assistant: "done" };
async function run(mode, timeoutMs, abortAfterStart) {
	writeFileSync(join(dir, "mode"), mode);
	rmSync(join(dir, "pid"), { force: true });
	const controller = new AbortController();
	const started = Date.now();
	const pending = turnEnded(turn, timeoutMs, controller.signal).then(
		(value) => ({ value }),
		(error) => ({ error }),
	);
	const started_ = await waitFor(() => existsSync(join(dir, "pid")) && readFileSync(join(dir, "pid"), "utf8").trim() !== "", 3000);
	if (abortAfterStart) controller.abort();
	const result = await pending;
	// Read the pid only once it exists; a stub killed before writing it is reported, not thrown.
	const pid = existsSync(join(dir, "pid")) ? Number(readFileSync(join(dir, "pid"), "utf8")) : NaN;
	check(started_ || !Number.isNaN(pid), `${mode}: the core stub started`);
	return { ...result, pid, elapsed: Date.now() - started };
}

try {
	const entries = [
		{ turnId: "t1", item: { type: "user_message", text: "first" } },
		{ turnId: "t1", item: { type: "assistant_message", text: "one" } },
		{ turnId: "t2", item: { type: "user_message", text: "second" } },
		{ turnId: "t2", item: { type: "assistant_message", text: "two" } },
		{ turnId: "t2", item: { type: "user_message", text: "steer" } },
		{ turnId: "t2", item: { type: "assistant_message", text: "steered" } },
	];
	check(readTurns(entries, "t1") === null, "an older turn's end is dropped once a newer turn is in the timeline");
	const latest = readTurns(entries, "t2");
	check(latest?.prompt === "steer" && latest?.reply === "steered", "a steering message in the same turn keeps that turn current");

	// resolveCoreCommand: which core CLI the plugin runs, without touching the real filesystem. The platform
	// argument selects the path rules, so the Unix and Windows rules are both checked on every host.
	const args = ["turn"];
	const only = (...paths) => (p) => paths.includes(p);
	const throws = (fn) => {
		try {
			fn();
			return null;
		} catch (error) {
			return error;
		}
	};
	const everywhere = () => true;
	const NOT_FOUND = "next-prompt binary not found in PATH or standard install locations; install next-prompt or set NEXT_PROMPT_BIN";
	const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

	// macOS and Linux.
	const home = "/Users/someone";
	for (const os of ["darwin", "linux"]) {
		const resolve = (env, isExecutable) => resolveCoreCommand(args, env, isExecutable, home, os);
		check(
			same(resolve({ NEXT_PROMPT_BIN: "/custom/np", PATH: "/bin", NEXT_PROMPT_SCRIPT: "/s.py" }, everywhere), ["/custom/np", ["turn"]]),
			`${os}: NEXT_PROMPT_BIN takes precedence over script overrides, PATH and install locations`,
		);
		const pathed = resolve({ PATH: "/a::/b:/c" }, only("/b/next-prompt", "/c/next-prompt", "/opt/homebrew/bin/next-prompt"));
		check(pathed[0] === "/b/next-prompt" && pathed[1] === args, `${os}: the first executable next-prompt on PATH wins (${pathed[0]})`);
		const unixSeen = [];
		throws(() => resolve({ PATH: "/a;/b", Path: "/ignored" }, (p) => (unixSeen.push(p), false)));
		check(
			unixSeen[0] === "/a;/b/next-prompt" && !unixSeen.some((p) => p.endsWith(".exe") || p.includes("\\") || p.startsWith("/ignored")),
			`${os}: PATH is split on ':' only, Path is not read, and no .exe is considered (${unixSeen.join(", ")})`,
		);
		for (const [label, candidate] of [
			["Homebrew (Apple silicon)", "/opt/homebrew/bin/next-prompt"],
			["Homebrew (Intel) or /usr/local", "/usr/local/bin/next-prompt"],
			["~/.local/bin", "/Users/someone/.local/bin/next-prompt"],
			["go install", "/Users/someone/go/bin/next-prompt"],
		]) {
			const found = resolve({ PATH: "/usr/bin:/bin" }, only(candidate));
			check(found[0] === candidate && found[1] === args, `${os}: ${label} is used when PATH has no next-prompt (${found[0]})`);
		}
		const order = resolve({}, only("/usr/local/bin/next-prompt", "/Users/someone/.local/bin/next-prompt"));
		check(order[0] === "/usr/local/bin/next-prompt", `${os}: install locations are tried in order, with no PATH at all`);
		check(
			same(resolve({ NEXT_PROMPT_SCRIPT: "/x/next_prompt.py", PATH: "/b" }, everywhere), ["/usr/bin/python3", ["-I", "/x/next_prompt.py", "turn"]]),
			`${os}: NEXT_PROMPT_SCRIPT runs that script with /usr/bin/python3, ahead of PATH`,
		);
		check(
			same(resolve({ NEXT_PROMPT_PYTHON: "/py", NEXT_PROMPT_SCRIPT: "/x.py" }, everywhere), ["/py", ["-I", "/x.py", "turn"]]),
			`${os}: NEXT_PROMPT_PYTHON with NEXT_PROMPT_SCRIPT runs that interpreter`,
		);
		check(
			same(resolve({ NP_SHADOW_PYTHON: "/py2", NP_SHADOW_SCRIPT: "/y.py" }, everywhere), ["/py2", ["-I", "/y.py", "turn"]]),
			`${os}: NP_SHADOW_PYTHON / NP_SHADOW_SCRIPT aliases still work`,
		);
		check(
			throws(() => resolve({ NEXT_PROMPT_PYTHON: "/py" }, everywhere))?.message?.includes("NEXT_PROMPT_SCRIPT"),
			`${os}: NEXT_PROMPT_PYTHON alone is an error, not a default script`,
		);
		check(throws(() => resolve({ PATH: "/a:/b" }, () => false))?.message === NOT_FOUND, `${os}: no binary anywhere throws a clear error`);
		const sawPython = [];
		throws(() => resolve({ PATH: "" }, (p) => (sawPython.push(p), false)));
		check(
			sawPython.length === 4 && !sawPython.some((p) => p.includes("next_prompt.py") || p.includes("python")),
			`${os}: only the four install locations are considered, no Python stub (${sawPython.join(", ")})`,
		);
	}

	// Windows: `next-prompt.exe`, `;`-separated PATH or Path, backslash paths under %USERPROFILE% and %LOCALAPPDATA%.
	const whome = "C:\\Users\\someone";
	const wresolve = (env, isExecutable) => resolveCoreCommand(args, env, isExecutable, whome, "win32");
	check(
		same(wresolve({ NEXT_PROMPT_BIN: "D:\\np\\next-prompt.exe", PATH: "C:\\bin", NEXT_PROMPT_SCRIPT: "C:\\s.py" }, everywhere), ["D:\\np\\next-prompt.exe", ["turn"]]),
		"win32: NEXT_PROMPT_BIN takes precedence over script overrides, PATH and install locations",
	);
	const wpathed = wresolve({ PATH: "C:\\a;;C:\\b;C:\\c" }, only("C:\\b\\next-prompt.exe", "C:\\c\\next-prompt.exe"));
	check(wpathed[0] === "C:\\b\\next-prompt.exe" && wpathed[1] === args, `win32: PATH is split on ';' and the first next-prompt.exe wins (${wpathed[0]})`);
	const wcased = wresolve({ Path: "C:\\Windows;D:\\tools" }, only("D:\\tools\\next-prompt.exe"));
	check(wcased[0] === "D:\\tools\\next-prompt.exe", `win32: a 'Path' variable is searched when 'PATH' is absent (${wcased[0]})`);
	const wboth = wresolve({ PATH: "C:\\upper", Path: "C:\\mixed" }, everywhere);
	check(wboth[0] === "C:\\upper\\next-prompt.exe", `win32: 'PATH' is preferred when both spellings are present (${wboth[0]})`);
	const wdrive = wresolve({ PATH: "C:\\Program Files\\next-prompt" }, only("C:\\Program Files\\next-prompt\\next-prompt.exe"));
	check(wdrive[0] === "C:\\Program Files\\next-prompt\\next-prompt.exe", "win32: a drive letter's ':' does not split PATH");
	const wquoted = wresolve({ PATH: '"C:\\Program Files\\next;prompt";C:\\fallback' }, only("C:\\Program Files\\next;prompt\\next-prompt.exe"));
	check(wquoted[0] === "C:\\Program Files\\next;prompt\\next-prompt.exe", "win32: quoted PATH entries with embedded ';' are preserved");
	check(
		throws(() => wresolve({ PATH: "C:\\b" }, only("C:\\b\\next-prompt", "/opt/homebrew/bin/next-prompt", "/usr/local/bin/next-prompt")))?.message === NOT_FOUND,
		"win32: an extensionless next-prompt and the Unix install locations are not considered",
	);
	const winLocations = [
		["%USERPROFILE%\\.local\\bin", "C:\\Users\\someone\\.local\\bin\\next-prompt.exe", {}],
		["go install", "C:\\Users\\someone\\go\\bin\\next-prompt.exe", {}],
		["Scoop shims", "C:\\Users\\someone\\scoop\\shims\\next-prompt.exe", {}],
		["%LOCALAPPDATA%\\next-prompt", "E:\\Local\\next-prompt\\next-prompt.exe", { LOCALAPPDATA: "E:\\Local" }],
		["%LOCALAPPDATA% defaulting to AppData\\Local", "C:\\Users\\someone\\AppData\\Local\\next-prompt\\next-prompt.exe", {}],
	];
	for (const [label, candidate, extra] of winLocations) {
		const found = wresolve({ PATH: "C:\\Windows\\System32;C:\\Windows", ...extra }, only(candidate));
		check(found[0] === candidate && found[1] === args, `win32: ${label} is used when PATH has no next-prompt.exe (${found[0]})`);
	}
	const wseen = [];
	throws(() => wresolve({ LOCALAPPDATA: "E:\\Local" }, (p) => (wseen.push(p), false)));
	check(
		same(wseen, [
			"C:\\Users\\someone\\.local\\bin\\next-prompt.exe",
			"C:\\Users\\someone\\go\\bin\\next-prompt.exe",
			"C:\\Users\\someone\\scoop\\shims\\next-prompt.exe",
			"E:\\Local\\next-prompt\\next-prompt.exe",
		]),
		`win32: install locations are tried in order, with no PATH at all (${wseen.join(", ")})`,
	);
	const worder = wresolve({}, only("C:\\Users\\someone\\scoop\\shims\\next-prompt.exe", "C:\\Users\\someone\\AppData\\Local\\next-prompt\\next-prompt.exe"));
	check(worder[0] === "C:\\Users\\someone\\scoop\\shims\\next-prompt.exe", "win32: an earlier install location wins over a later one");
	check(
		same(wresolve({ NEXT_PROMPT_SCRIPT: "C:\\x\\next_prompt.py", PATH: "C:\\b" }, everywhere), ["python", ["-I", "C:\\x\\next_prompt.py", "turn"]]),
		"win32: NEXT_PROMPT_SCRIPT runs that script with 'python', ahead of PATH",
	);
	check(
		same(wresolve({ NEXT_PROMPT_PYTHON: "C:\\Python313\\python.exe", NEXT_PROMPT_SCRIPT: "C:\\x.py" }, everywhere), ["C:\\Python313\\python.exe", ["-I", "C:\\x.py", "turn"]]),
		"win32: NEXT_PROMPT_PYTHON with NEXT_PROMPT_SCRIPT runs that interpreter",
	);
	check(
		throws(() => wresolve({ NP_SHADOW_PYTHON: "C:\\py.exe" }, everywhere))?.message?.includes("NEXT_PROMPT_SCRIPT"),
		"win32: a Python override alone is an error, not a default script",
	);
	check(throws(() => wresolve({ PATH: "C:\\a;C:\\b" }, () => false))?.message === NOT_FOUND, "win32: no binary anywhere throws a clear error");
	check(
		!wseen.some((p) => p.includes("next_prompt.py") || p.includes("python") || p.startsWith("/")),
		"win32: no Python stub and no Unix path is considered",
	);

	// The default executability check, on this host's real filesystem and with this host's rules.
	const exe = WIN ? "next-prompt.exe" : "next-prompt";
	const nohome = join(dir, "nohome");
	const pathDirs = ["noexec", "exec"].map((d) => join(dir, d));
	for (const d of pathDirs) mkdirSync(d);
	writeFileSync(join(pathDirs[0], exe), "#!/bin/sh\n");
	chmodSync(join(pathDirs[0], exe), 0o644);
	writeFileSync(join(pathDirs[1], exe), "#!/bin/sh\n");
	chmodSync(join(pathDirs[1], exe), 0o755);
	const hostEnv = (path) => ({ PATH: path, LOCALAPPDATA: join(dir, "nolocal") });
	if (WIN) {
		// No execute bit on Windows: any regular file named next-prompt.exe is the binary.
		const real = resolveCoreCommand(args, hostEnv(pathDirs.join(delimiter)), undefined, nohome);
		check(real[0] === win32.join(pathDirs[0], exe), `a regular next-prompt.exe on PATH is used without an execute bit (${real[0]})`);
	} else {
		const real = resolveCoreCommand(args, hostEnv(pathDirs.join(delimiter)), undefined, nohome);
		check(real[0] === join(pathDirs[1], exe), `a non-executable next-prompt on PATH is skipped (${real[0]})`);
	}
	mkdirSync(join(dir, "adir", exe), { recursive: true });
	chmodSync(join(dir, "adir", exe), 0o755);
	const dirSkipped = resolveCoreCommand(args, hostEnv([join(dir, "adir"), pathDirs[1]].join(delimiter)), undefined, nohome);
	check(dirSkipped[0] === join(pathDirs[1], exe), `a directory named ${exe} on PATH is not a binary`);

	let r = await run("answer", 5000, false);
	check(r.value?.type === "clear", "a core answer resolves turnEnded");

	r = await run("hang", 20000, true);
	check(r.error?.message === "prediction aborted", `abort rejects (${r.error?.message})`);
	check(await waitFor(() => !alive(r.pid), 2000), "abort terminates the core process");

	r = await run("hang", 1000, false);
	check(r.error?.message === "prediction timed out", `timeout rejects (${r.error?.message})`);
	check(await waitFor(() => !alive(r.pid), 2000), "timeout terminates the core process");

	if (WIN) {
		skip("a core ignoring SIGTERM is killed with SIGKILL: Windows has no SIGTERM to ignore; kill() is TerminateProcess");
	} else {
		r = await run("ignore", 1000, false);
		check(r.error?.message === "prediction timed out", "timeout rejects when the core ignores SIGTERM");
		check(await waitFor(() => !alive(r.pid), 3000), "a core ignoring SIGTERM is killed with SIGKILL");
	}

	const aborted = new AbortController();
	aborted.abort();
	rmSync(join(dir, "pid"), { force: true });
	r = await turnEnded(turn, 5000, aborted.signal).then((value) => ({ value }), (error) => ({ error }));
	await sleep(200);
	check(r.error?.message === "prediction aborted" && !existsSync(join(dir, "pid")), "an already-aborted signal starts no core process");

	// With nothing to run, turnEnded rejects with the lookup error instead of falling back to Python.
	// The environment points PATH, the home directory and %LOCALAPPDATA% into the sandbox; locations outside it
	// (/opt/homebrew, /usr/local) may still hold a real install. The same lookup turnEnded makes is run first,
	// so a direct test run can never spawn a real binary.
	const envKeys = ["NEXT_PROMPT_BIN", "NEXT_PROMPT_SCRIPT", "NP_SHADOW_SCRIPT", "NEXT_PROMPT_PYTHON", "NP_SHADOW_PYTHON", "PATH", "HOME", "USERPROFILE", "LOCALAPPDATA", "NEXT_PROMPT_HOME"];
	const saved = Object.fromEntries(envKeys.map((k) => [k, process.env[k]]));
	let installed = null;
	try {
		for (const k of ["NEXT_PROMPT_BIN", "NEXT_PROMPT_SCRIPT", "NP_SHADOW_SCRIPT", "NEXT_PROMPT_PYTHON", "NP_SHADOW_PYTHON"]) {
			delete process.env[k];
		}
		// process.env is case-insensitive on Windows, so this also replaces `Path`.
		process.env.PATH = join(dir, "empty-path");
		process.env.HOME = nohome;
		process.env.USERPROFILE = nohome;
		process.env.LOCALAPPDATA = join(dir, "nolocal");
		process.env.NEXT_PROMPT_HOME = join(dir, "isolated-data");
		try {
			installed = resolveCoreCommand(["turn"])[0];
		} catch {
			r = await turnEnded(turn, 5000).then((value) => ({ value }), (error) => ({ error }));
		}
	} finally {
		for (const k of envKeys) {
			if (saved[k] === undefined) delete process.env[k];
			else process.env[k] = saved[k];
		}
	}
	if (installed) skip(`turnEnded without a binary: next-prompt is installed system-wide at ${installed}`);
	else check(r.error?.message === NOT_FOUND, `turnEnded rejects when no core binary exists (${r.error?.message ?? r.value?.type})`);
} catch (error) {
	// A lookup that throws where a path was expected stops the run; report it as a failure, not just a stack.
	check(false, `unexpected error: ${error?.stack ?? error}`);
} finally {
	process.chdir(startCwd);
	rmSync(dir, { recursive: true, force: true });
}
process.exit(failed ? 1 : 0);
