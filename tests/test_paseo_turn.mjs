// The Paseo plugin's wire to the core (paseo-plugin/server/turn.ts): resolveCoreCommand finds the core CLI
// without a Python fallback (with macOS/Linux and Windows path rules, both checked on every host), readTurns
// keeps only the latest turn, and turnEnded terminates its child on abort and on timeout, escalating to
// SIGKILL on Unix.
// Imports the .ts source directly, which needs Node's built-in type stripping (Node 22.18+ / 23.6+).
// Runs on macOS, Linux and Windows; the core stub is a Node script, so no shell is needed.
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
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

// The core stub. Fire-and-forget subcommands (turn-start, accepted) never read the shared `mode` file or touch
// `pid`, and every recorded invocation writes to its own unique file under `records/` so concurrent stubs cannot
// overwrite each other or collide on Windows renameSync. Handlers are in place before `pid` is written, so a test
// that sees `pid` can rely on them.
const stubJs = `"use strict";
const fs = require("node:fs");
const path = require("node:path");
const { spawn } = require("node:child_process");
const dir = process.env.NP_STUB_DIR;
const recordsDir = path.join(dir, "records");
const args = process.platform === "win32"
	? [path.basename(process.argv[1]), ...process.argv.slice(2)]
	: process.argv.slice(2);
const shimKeys = Object.keys(process.env).filter((k) => /^(?:NEXT_PROMPT_SHIM|NP_SHADOW_SHIM)$/i.test(k));
const writeAtomic = (name, value) => {
	const tmp = path.join(dir, name + "." + process.pid + ".tmp");
	fs.writeFileSync(tmp, value);
	fs.renameSync(tmp, path.join(dir, name));
};
const writeRecord = (cmd, payload) => {
	const name = cmd + "-" + String(process.hrtime.bigint()).padStart(20, "0") + "-" + process.pid + ".json";
	const tmp = path.join(recordsDir, name + ".tmp");
	fs.writeFileSync(tmp, JSON.stringify(payload));
	fs.renameSync(tmp, path.join(recordsDir, name));
};
const writePid = () => writeAtomic("pid", String(process.pid));
if (args[0] === "turn-start") {
	let stdin = "";
	process.stdin.setEncoding("utf8");
	process.stdin.on("data", (c) => { stdin += c; });
	process.stdin.on("end", () => {
		writeRecord("turn-start", { args, stdin, shimKeys });
	});
} else if (args[0] === "accepted") {
	writeRecord("accepted", { args, stdin: "", shimKeys });
} else {
	const mode = fs.readFileSync(path.join(dir, "mode"), "utf8").trim();
	if (mode === "answer" || mode === "suggestion") {
		let stdin = "";
		process.stdin.setEncoding("utf8");
		process.stdin.on("data", (c) => { stdin += c; });
		process.stdin.on("end", () => {
			writeRecord("turn", { args, stdin, shimKeys });
			if (mode === "answer") process.stdout.write('{"type":"clear","session":"s1"}\\n');
			else if (mode === "suggestion") process.stdout.write('{"type":"suggestion","session":"s1","text":"run tests","id":"stop-9","ms":42,"model_id":"m1"}\\n');
		});
		writePid();
	} else if (mode === "malformed") {
		writePid();
		process.stdout.write("not-valid-json\\n");
	} else if (mode === "unknown-type") {
		writePid();
		process.stdout.write('{"type":"other","session":"s1"}\\n');
	} else if (mode === "empty-exit") {
		writePid();
	} else if (mode === "hang") {
		setTimeout(() => {}, 30000);
		writePid();
	} else if (mode === "ignore") {
		process.on("SIGTERM", () => {});
		setTimeout(() => {}, 30000);
		writePid();
	} else if (mode === "hang-group" || mode === "ignore-group" || mode === "mixed-group") {
		if (mode === "ignore-group") process.on("SIGTERM", () => {});
		const childCode = (mode === "ignore-group" || mode === "mixed-group" ? 'process.on("SIGTERM", () => {});' : "") +
			'const fs = require("node:fs"); const p = require("node:path");' +
			'const tmp = p.join(process.env.NP_STUB_DIR, "gpid." + process.pid + ".tmp");' +
			'fs.writeFileSync(tmp, String(process.pid));' +
			'fs.renameSync(tmp, p.join(process.env.NP_STUB_DIR, "grandchild_pid"));' +
			'setTimeout(() => {}, 30000);';
		const gc = spawn(process.execPath, ["-e", childCode], { stdio: "ignore", env: process.env });
		const waitGc = () => {
			if (fs.existsSync(path.join(dir, "grandchild_pid"))) {
				writePid();
			} else {
				setTimeout(waitGc, 10);
			}
		};
		waitGc();
		setTimeout(() => {}, 30000);
	} else if (mode === "settings-ready") {
		let stdin = "";
		process.stdin.setEncoding("utf8");
		process.stdin.on("data", (c) => { stdin += c; });
		process.stdin.on("end", () => {
			const cmd = args[0];
			writeRecord(cmd, { args, stdin, shimKeys });
			if (cmd === "status" && args.includes("--json")) {
				process.stdout.write(JSON.stringify({
					version: "0.2.3-dev+test",
					data_dir: "/tmp/np",
					enabled: true,
					paused: false,
					pause_via_file: false,
					pause_env: "",
					configured: true,
					config_error: "",
					models: ["deepseek:deepseek-chat"],
					active_provider: "deepseek",
					providers: [{
						id: "deepseek",
						protocol: "chat",
						default_protocol: "chat",
						saved_protocol: "",
						default_base_url: "https://api.deepseek.com",
						saved_base_url: "https://api.deepseek.com",
						effective_base_url: "https://api.deepseek.com",
						key_source: "config",
						has_saved_key: true,
						dual_auth: false,
						api_key_envs: ["DEEPSEEK_API_KEY"],
					}],
					native_claude: "override",
					native_claude_origin: "default",
					cache_24h: { hit_rate: 66.5, summary: "66.5% hit (100/150 tok across 2 preds, avg 25 uncached/pred)" },
				}) + "\\n");
			} else if (cmd === "setup") {
				process.stdout.write("Probing deepseek:deepseek-chat...\\nProbe OK (320ms, 5 out-tok)\\nSaved configuration\\n");
			} else if (cmd === "off") {
				process.stdout.write("paused\\n");
			} else if (cmd === "on") {
				process.stdout.write("enabled\\n");
			} else if (cmd === "probe") {
				process.stdout.write("deepseek:deepseek-chat  310ms  run tests\\n");
			} else if (cmd === "native") {
				process.stdout.write("claude: respect\\n");
			} else if (cmd === "models") {
				process.stdout.write(JSON.stringify({
					provider: "deepseek",
					total: 2,
					models: [
						{ id: "deepseek-chat", display_id: "deepseek:deepseek-chat", display_name: "DeepSeek Chat", role: "primary" },
						{ id: "deepseek-reasoner", display_id: "deepseek:deepseek-reasoner", display_name: "" },
					],
				}) + "\\n");
			} else if (cmd === "version") {
				process.stdout.write("next-prompt 0.2.3-dev+test\\n");
			} else if (cmd === "update" && args.includes("--check") && args.includes("--json")) {
				process.stdout.write(JSON.stringify({
					current: "v0.2.3",
					current_raw: "0.2.3",
					latest: "v0.2.4",
					status: "update_available",
					install_origin: "standalone",
					can_self_update: true,
					upgrade_command: "download v0.2.4 from https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.4",
					release_url: "https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.4",
					runtime_status: "outdated",
				}) + "\\n");
			} else if (cmd === "update" && args.includes("--apply") && args.includes("--json")) {
				process.stdout.write(JSON.stringify({
					updated: true,
					previous: "v0.2.3",
					current: "v0.2.4",
					install_origin: "standalone",
					executable_path: "/usr/local/bin/next-prompt",
					refresh_output: "Refreshed 2 integration(s).",
					restart_note: "Restart Paseo daemon to pick up the new binary.",
				}) + "\\n");
			} else if (cmd === "install" && args.includes("--refresh")) {
				process.stdout.write("Refreshed managed integrations.\\n");
			}
		});
	} else if (mode === "settings-outdated") {
		if (args[0] === "status" && args.includes("--json")) {
			process.stderr.write("next-prompt status: error: flag provided but not defined: -json\\n");
			process.exitCode = 2;
		} else if (args[0] === "version") {
			process.stdout.write("next-prompt 0.2.2\\n");
		}
	} else if (mode === "settings-setup-fail-echo") {
		let stdin = "";
		process.stdin.setEncoding("utf8");
		process.stdin.on("data", (c) => { stdin += c; });
		process.stdin.on("end", () => {
			if (args[0] === "setup") {
				process.stderr.write("probe failed: upstream rejected " + stdin.trim() + "\\n");
				process.exitCode = 1;
			} else if (args[0] === "status") {
				process.stdout.write(JSON.stringify({
					version: "0.2.3-dev+test",
					data_dir: "/tmp/np",
					enabled: true,
					paused: false,
					pause_via_file: false,
					pause_env: "",
					configured: false,
					config_error: "",
					models: [],
					active_provider: "",
					providers: [],
					native_claude: "override",
					native_claude_origin: "default",
				}) + "\\n");
			}
		});
	} else {
		process.exitCode = 2;
	}
}
`;
const recordsDir = join(dir, "records");
mkdirSync(recordsDir);
if (WIN) {
	// Windows cannot spawn a .cmd/.bat without a shell (Node >= 20.12 rejects it with EINVAL), and turn.ts
	// spawns without one. So the core is node.exe itself: turnEnded runs `<core> turn`, turnStarted runs
	// `<core> turn-start`, accepted runs `<core> accepted <id> --via paseo`, and with cwd set to dir,
	// node.exe runs the stub saved under each subcommand name.
	for (const sub of ["turn", "turn-start", "accepted", "status", "version", "setup", "on", "off", "probe", "native", "models", "update", "install"]) writeFileSync(join(dir, sub), stubJs);
	process.chdir(dir);
	process.env.NEXT_PROMPT_BIN = process.execPath;
} else {
	// `exec` keeps the pid, so the pid the stub writes is the child turnEnded spawned.
	writeFileSync(join(dir, "stub.cjs"), stubJs);
	const stub = join(dir, "core");
	writeFileSync(stub, `#!/bin/sh\nexec "${process.execPath}" "${join(dir, "stub.cjs")}" "$@"\n`);
	chmodSync(stub, 0o755);
	process.env.NEXT_PROMPT_BIN = stub;
}
process.env.NP_STUB_DIR = dir;
const turnTsUrl = pathToFileURL(join(repo, "paseo-plugin/server/turn.ts")).href;
const settingsServerTsUrl = pathToFileURL(join(repo, "paseo-plugin/server/settings.ts")).href;
const settingsLogicTsUrl = pathToFileURL(join(repo, "paseo-plugin/client/settings_logic.ts")).href;
const i18nTsUrl = pathToFileURL(join(repo, "paseo-plugin/client/i18n.ts")).href;
const pluginClientVirtualUrl =
	"data:text/javascript," +
	encodeURIComponent("export function defineTranslations(def) { return def; }\n");
const serverTsUrl = pathToFileURL(join(repo, "paseo-plugin/index.server.ts")).href;
const clientTsxUrl = pathToFileURL(join(repo, "paseo-plugin/index.client.tsx")).href;
const suggestionsVirtualUrl =
	"data:text/javascript," +
	encodeURIComponent(
		'export const suggestionFeed = { name: "next-prompt.feed" };\n' +
			'export const suggestionAccepted = { name: "next-prompt.accepted" };\n',
	);
const settingsSharedVirtualUrl =
	"data:text/javascript," +
	encodeURIComponent(
		'export const PROVIDER_PRESETS = [\n' +
			'  { id: "deepseek", label: "DeepSeek", suggestedModel: "deepseek-chat", needsApiKey: true },\n' +
			'  { id: "magpie", label: "Magpie (local gateway)", suggestedModel: "deepseek/deepseek-flash:nothink", needsApiKey: false },\n' +
			'  { id: "openai", label: "OpenAI", suggestedModel: "gpt-4o-mini", needsApiKey: true },\n' +
			'  { id: "anthropic", label: "Anthropic", suggestedModel: "claude-haiku-4-5", needsApiKey: true },\n' +
			'  { id: "custom", label: "Custom endpoint", suggestedModel: "gpt-4o-mini", needsApiKey: false },\n' +
			'];\n' +
			'export const settingsGet = { name: "next-prompt.settings.get" };\n' +
			'export const settingsToggle = { name: "next-prompt.settings.toggle" };\n' +
			'export const settingsSave = { name: "next-prompt.settings.save" };\n' +
			'export const settingsProbe = { name: "next-prompt.settings.probe" };\n' +
			'export const settingsNativeClaude = { name: "next-prompt.settings.native_claude" };\n' +
			'export const settingsListModels = { name: "next-prompt.settings.list_models" };\n' +
			'export const settingsCheckUpdate = { name: "next-prompt.settings.check_update" };\n' +
			'export const settingsApplyUpdate = { name: "next-prompt.settings.apply_update" };\n' +
			'export const settingsRefreshIntegrations = { name: "next-prompt.settings.refresh_integrations" };\n' +
			'const isStr = (v) => typeof v === "string";\n' +
			'const isBool = (v) => typeof v === "boolean";\n' +
			'const UPDATE_STATUSES = new Set(["up_to_date", "update_available", "dev_build", "ahead"]);\n' +
			'const INSTALL_ORIGINS = new Set(["homebrew", "go-install", "standalone"]);\n' +
			'export const CoreStatusSchema = { safeParse(v) {\n' +
			'  if (!v || typeof v !== "object") return { success: false };\n' +
			'  if (!isStr(v.version) || !isStr(v.data_dir) || !isBool(v.enabled) || !isBool(v.paused) || !isBool(v.pause_via_file) || !isStr(v.pause_env) || !isBool(v.configured) || !isStr(v.config_error) || !isStr(v.active_provider) || !isStr(v.native_claude) || !isStr(v.native_claude_origin)) return { success: false };\n' +
			'  if (v.models_env !== undefined && !isStr(v.models_env)) return { success: false };\n' +
			'  if (v.runtime_status !== undefined && !isStr(v.runtime_status)) return { success: false };\n' +
			'  if (v.herdr_status !== undefined && !isStr(v.herdr_status)) return { success: false };\n' +
			'  if (!Array.isArray(v.models) || !v.models.every(isStr)) return { success: false };\n' +
			'  if (!Array.isArray(v.providers) || !v.providers.every((p) => p && isStr(p.id) && isStr(p.protocol) && isStr(p.default_protocol) && isStr(p.saved_protocol) && isStr(p.default_base_url) && isStr(p.saved_base_url) && isStr(p.effective_base_url) && isStr(p.key_source) && isBool(p.has_saved_key) && isBool(p.dual_auth) && Array.isArray(p.api_key_envs))) return { success: false };\n' +
			'  return { success: true, data: v };\n' +
			'} };\n' +
			'export const ModelChoiceSchema = { safeParse(v) { return v && typeof v === "object" && isStr(v.id) && isStr(v.display_id) && isStr(v.display_name) ? { success: true, data: v } : { success: false }; } };\n' +
			'export const UpdateCheckInfoSchema = { safeParse(v) {\n' +
			'  if (!v || typeof v !== "object") return { success: false };\n' +
			'  if (!isStr(v.current) || !isStr(v.current_raw) || !isStr(v.latest) || !UPDATE_STATUSES.has(v.status) || !INSTALL_ORIGINS.has(v.install_origin) || !isBool(v.can_self_update) || !isStr(v.upgrade_command) || !isStr(v.release_url)) return { success: false };\n' +
			'  if (v.runtime_status !== undefined && !isStr(v.runtime_status)) return { success: false };\n' +
			'  if (v.herdr_status !== undefined && !isStr(v.herdr_status)) return { success: false };\n' +
			'  return { success: true, data: v };\n' +
			'} };\n' +
			'export const UpdateApplyInfoSchema = { safeParse(v) {\n' +
			'  if (!v || typeof v !== "object") return { success: false };\n' +
			'  if (!isBool(v.updated) || !isStr(v.previous) || !isStr(v.current) || !INSTALL_ORIGINS.has(v.install_origin)) return { success: false };\n' +
			'  if (v.executable_path !== undefined && !isStr(v.executable_path)) return { success: false };\n' +
			'  if (v.refresh_output !== undefined && !isStr(v.refresh_output)) return { success: false };\n' +
			'  if (v.restart_note !== undefined && !isStr(v.restart_note)) return { success: false };\n' +
			'  return { success: true, data: v };\n' +
			'} };\n',
	);
const settingsClientVirtualUrl =
	"data:text/javascript," +
	encodeURIComponent("export function NextPromptSettingsScreen() { return null; }\n");
const turnMod = await import(turnTsUrl);
const { readTurns, resolveCoreCommand, turnEnded, turnStarted, accepted } = turnMod;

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
let modeSeq = 0;
const setMode = (mode) => {
	const tmp = join(dir, `mode.${process.pid}.${++modeSeq}.tmp`);
	writeFileSync(tmp, mode);
	renameSync(tmp, join(dir, "mode"));
};
// The digit keeps "turn" from also matching "turn-start" records.
const isRecordOf = (cmd, file) => file.startsWith(`${cmd}-`) && /^\d/.test(file.slice(cmd.length + 1));
const readRecords = (cmd) => {
	const files = readdirSync(recordsDir)
		.filter((f) => isRecordOf(cmd, f) && f.endsWith(".json"))
		.sort();
	const out = [];
	for (const f of files) {
		try {
			out.push(JSON.parse(readFileSync(join(recordsDir, f), "utf8")));
		} catch {}
	}
	return out;
};
const clearRecords = (cmd) => {
	for (const f of readdirSync(recordsDir)) {
		if (isRecordOf(cmd, f)) rmSync(join(recordsDir, f), { force: true });
	}
};
const latestRecord = (cmd) => readRecords(cmd).at(-1) ?? null;
async function waitForRecord(cmd, predicate, ms = 3000) {
	let matched = null;
	await waitFor(() => {
		const hit = readRecords(cmd).find(predicate);
		if (hit) {
			matched = hit;
			return true;
		}
		return false;
	}, ms);
	return matched;
}
const turn = { source: "paseo", sid: "s1", outcome: "completed", assistant: "done" };
async function run(mode, timeoutMs, abortAfterStart) {
	setMode(mode);
	rmSync(join(dir, "pid"), { force: true });
	rmSync(join(dir, "grandchild_pid"), { force: true });
	clearRecords("turn");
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
	const grandchildPid = existsSync(join(dir, "grandchild_pid")) ? Number(readFileSync(join(dir, "grandchild_pid"), "utf8")) : NaN;
	check(started_ || !Number.isNaN(pid), `${mode}: the core stub started`);
	return { ...result, pid, grandchildPid, elapsed: Date.now() - started };
}
const killBestEffort = (pid) => {
	if (!Number.isNaN(pid) && alive(pid)) {
		try { process.kill(pid, "SIGKILL"); } catch {}
	}
};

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

	// readTurns edge cases: tool-call splitting, reasoning preservation, turnId: null, >4-turn windowing
	{
		const toolEntries = [
			{ turnId: "t1", item: { type: "assistant_message", text: "orphan before user" } },
			{ turnId: "t1", item: { type: "user_message", text: "  fix bug  " } },
			{ turnId: "t1", item: { type: "assistant_message", text: "checking files" } },
			{ turnId: "t1", item: { type: "tool_call", text: "read_file" } },
			{ turnId: "t1", item: { type: "assistant_message", text: "part 1 " } },
			{ turnId: "t1", item: { type: "reasoning", text: "internal thought" } },
			{ turnId: "t1", item: { type: "assistant_message", text: "part 2" } },
		];
		const res = readTurns(toolEntries, "t1");
		check(
			res?.prompt === "fix bug" && res?.reply === "part 1 part 2" && res?.history.length === 2,
			`readTurns splits on tool_call, ignores leading non-user items, and preserves text across reasoning (got ${JSON.stringify(res)})`,
		);

		const trailingToolEntries = [
			{ turnId: "t1", item: { type: "user_message", text: "run" } },
			{ turnId: "t1", item: { type: "assistant_message", text: "final before tool" } },
			{ turnId: "t1", item: { type: "tool_call" } },
		];
		check(
			readTurns(trailingToolEntries, "t1")?.reply === "final before tool",
			"readTurns keeps last non-empty assistant segment when a trailing tool call adds an empty segment",
		);

		check(readTurns([], null) === null, "readTurns returns null on empty timeline with turnId: null");
		check(readTurns([{ turnId: "t1", item: { type: "assistant_message", text: "only assistant" } }], null) === null, "readTurns returns null when no user_message exists");
		const nullIdTurn = readTurns(entries, null);
		check(
			nullIdTurn?.prompt === "steer" && nullIdTurn?.reply === "steered",
			"readTurns with turnId: null picks the latest turn",
		);

		const sixTurns = [];
		for (let i = 1; i <= 6; i++) {
			sixTurns.push({ turnId: `t${i}`, item: { type: "user_message", text: `u${i}` } });
			sixTurns.push({ turnId: `t${i}`, item: { type: "assistant_message", text: `a${i}` } });
		}
		const windowed = readTurns(sixTurns, "t6");
		check(
			windowed?.prompt === "u6" &&
				windowed?.reply === "a6" &&
				windowed?.history.length === 8 &&
				windowed.history[0].content === "u3" &&
				windowed.history[7].content === "a6",
			`readTurns windows history to the last 4 turns (${JSON.stringify(windowed?.history?.map((h) => h.content))})`,
		);
	}

	// coreEnv(): strips NEXT_PROMPT_SHIM and NP_SHADOW_SHIM without mutating input (case-insensitive on win32)
	check(typeof turnMod.coreEnv === "function", "turn.ts exports coreEnv");
	if (typeof turnMod.coreEnv === "function") {
		const unixInput = { KEEP: "yes", NEXT_PROMPT_SHIM: "1", NP_SHADOW_SHIM: "1" };
		const unixOut = turnMod.coreEnv(unixInput, "darwin");
		check(
			!("NEXT_PROMPT_SHIM" in unixOut) && !("NP_SHADOW_SHIM" in unixOut) && unixOut.KEEP === "yes" && unixInput.NEXT_PROMPT_SHIM === "1",
			"coreEnv (unix) deletes NEXT_PROMPT_SHIM and NP_SHADOW_SHIM from cloned env without mutating input",
		);
		const winInput = { KEEP: "yes", next_prompt_shim: "1", Next_Prompt_Shim: "2", np_shadow_shim: "1", NP_SHADOW_SHIM: "2" };
		const winOut = turnMod.coreEnv(winInput, "win32");
		check(
			Object.keys(winOut).length === 1 && winOut.KEEP === "yes" && winInput.next_prompt_shim === "1",
			`coreEnv (win32) strips NEXT_PROMPT_SHIM and NP_SHADOW_SHIM case-insensitively (${JSON.stringify(Object.keys(winOut))})`,
		);
	}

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

	// turnEnded suggestion parsing + malformed/unknown/empty responses + shim env stripping in spawned child
	{
		const prevShim = process.env.NEXT_PROMPT_SHIM;
		const prevLegacyShim = process.env.NP_SHADOW_SHIM;
		process.env.NEXT_PROMPT_SHIM = "1";
		process.env.NP_SHADOW_SHIM = "1";
		try {
			r = await run("suggestion", 5000, false);
			check(
				r.value?.type === "suggestion" && r.value.text === "run tests" && r.value.id === "stop-9" && r.value.ms === 42 && r.value.model_id === "m1",
				`turnEnded parses suggestion CoreMessage (${JSON.stringify(r.value)})`,
			);
			const rec = latestRecord("turn");
			check(
				rec?.args?.[0] === "turn" && rec.shimKeys.length === 0,
				`turnEnded child does not inherit NEXT_PROMPT_SHIM / NP_SHADOW_SHIM (saw ${JSON.stringify(rec?.shimKeys)})`,
			);

			// turnStarted()
			turnStarted({ source: "codex", sid: "agent-ts", cwd: "/tmp/proj", ts: 123.5, host: { host: "paseo" } });
			const tsRec = await waitForRecord("turn-start", (entry) => {
				try {
					return entry.args?.[0] === "turn-start" && JSON.parse(entry.stdin)?.sid === "agent-ts";
				} catch {
					return false;
				}
			});
			const tsPayload = tsRec?.stdin ? JSON.parse(tsRec.stdin) : null;
			check(
				Boolean(tsRec) && tsRec.args[0] === "turn-start" && tsPayload?.sid === "agent-ts" && tsPayload?.source === "codex" && tsRec.shimKeys.length === 0,
				`turnStarted sends JSON payload to turn-start without shim env (${JSON.stringify(tsRec)})`,
			);

			// accepted()
			accepted("sug-42");
			const accRec = await waitForRecord(
				"accepted",
				(entry) => JSON.stringify(entry.args) === JSON.stringify(["accepted", "sug-42", "--via", "paseo"]),
			);
			check(
				Boolean(accRec) && accRec.shimKeys.length === 0,
				`accepted invokes core with accepted <id> --via paseo without shim env (${JSON.stringify(accRec)})`,
			);
		} finally {
			if (prevShim === undefined) delete process.env.NEXT_PROMPT_SHIM;
			else process.env.NEXT_PROMPT_SHIM = prevShim;
			if (prevLegacyShim === undefined) delete process.env.NP_SHADOW_SHIM;
			else process.env.NP_SHADOW_SHIM = prevLegacyShim;
		}

		r = await run("malformed", 5000, false);
		check(r.error instanceof SyntaxError, `turnEnded rejects malformed JSON (${r.error?.message})`);

		r = await run("unknown-type", 5000, false);
		check(r.error?.message === "not a core message", `turnEnded rejects non-core JSON message (${r.error?.message})`);

		r = await run("empty-exit", 5000, false);
		check(r.error?.message === "predictor exited without an answer", `turnEnded rejects premature EOF (${r.error?.message})`);
	}

	r = await run("hang", 20000, true);
	check(r.error?.message === "prediction aborted", `abort rejects (${r.error?.message})`);
	check(await waitFor(() => !alive(r.pid), 2000), "abort terminates the core process");

	r = await run("hang", 1000, false);
	check(r.error?.message === "prediction timed out", `timeout rejects (${r.error?.message})`);
	check(await waitFor(() => !alive(r.pid), 2000), "timeout terminates the core process");

	if (WIN) {
		skip("a core ignoring SIGTERM is killed with SIGKILL: Windows has no SIGTERM to ignore; kill() is TerminateProcess");
		skip("detached process-group grandchild termination: Unix process groups only");
	} else {
		r = await run("ignore", 1000, false);
		check(r.error?.message === "prediction timed out", "timeout rejects when the core ignores SIGTERM");
		check(await waitFor(() => !alive(r.pid), 3000), "a core ignoring SIGTERM is killed with SIGKILL");

		r = await run("hang-group", 20000, true);
		const abortGcDead = await waitFor(() => !alive(r.pid) && !alive(r.grandchildPid), 2000);
		check(r.error?.message === "prediction aborted" && abortGcDead, `abort terminates entire Unix process group including grandchild (pid=${r.pid}, gc=${r.grandchildPid})`);
		killBestEffort(r.grandchildPid);
		killBestEffort(r.pid);

		r = await run("ignore-group", 800, false);
		const killGcDead = await waitFor(() => !alive(r.pid) && !alive(r.grandchildPid), 3000);
		check(r.error?.message === "prediction timed out" && killGcDead, `timeout SIGKILL escalation terminates entire Unix process group including grandchild (pid=${r.pid}, gc=${r.grandchildPid})`);
		killBestEffort(r.grandchildPid);
		killBestEffort(r.pid);

		r = await run("mixed-group", 800, false);
		const mixedGcDead = await waitFor(() => !alive(r.pid) && !alive(r.grandchildPid), 3000);
		check(r.error?.message === "prediction timed out" && mixedGcDead, `cooperative leader exit on SIGTERM still escalates SIGKILL to resistant grandchild (pid=${r.pid}, gc=${r.grandchildPid})`);
		killBestEffort(r.grandchildPid);
		killBestEffort(r.pid);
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

	// --- Mock-context tests for paseo-plugin/index.server.ts and paseo-plugin/index.client.tsx
	const loaderHook = registerHooks({
		resolve(specifier, context, nextResolve) {
			if (context.parentURL === serverTsUrl || context.parentURL === clientTsxUrl) {
				if (specifier === "./server/turn") return { url: turnTsUrl, shortCircuit: true };
				if (specifier === "./server/settings") return { url: settingsServerTsUrl, shortCircuit: true };
				if (specifier === "./shared/suggestions") return { url: suggestionsVirtualUrl, shortCircuit: true };
				if (specifier === "./shared/settings") return { url: settingsSharedVirtualUrl, shortCircuit: true };
				if (specifier === "./client/settings") return { url: settingsClientVirtualUrl, shortCircuit: true };
			}
			if (context.parentURL === settingsServerTsUrl || context.parentURL === settingsLogicTsUrl) {
				if (specifier === "./turn") return { url: turnTsUrl, shortCircuit: true };
				if (specifier === "../shared/settings") return { url: settingsSharedVirtualUrl, shortCircuit: true };
			}
			if (context.parentURL === i18nTsUrl && specifier === "@getpaseo/plugin/client") {
				return { url: pluginClientVirtualUrl, shortCircuit: true };
			}
			return nextResolve(specifier, context);
		},
		load(url, context, nextLoad) {
			if (url === clientTsxUrl) {
				const raw = readFileSync(join(repo, "paseo-plugin/index.client.tsx"), "utf8");
				return { format: "module-typescript", source: raw, shortCircuit: true };
			}
			return nextLoad(url, context);
		},
	});
	try {
		const { default: contributeServer } = await import(serverTsUrl);
		const { default: contributeClient } = await import(clientTsxUrl);

		// index.server.ts mock tests
		{
			const handlers = new Map();
			const hooks = new Map();
			const mockServer = {
				handle(contract, handler) {
					handlers.set(contract.name, handler);
				},
				addHook(name, handler) {
					hooks.set(name, handler);
				},
			};
			const cleanupServer = contributeServer(mockServer);

			check(hooks.has("agent.close.after"), "index.server.ts registers agent.close.after hook");
			check(hooks.has("agent.archive.after"), "index.server.ts registers agent.archive.after hook");

			// agent.open.before injects NEXT_PROMPT_SHIM=1
			const openRes = await hooks.get("agent.open.before")({ request: { env: { FOO: "bar" } } });
			check(openRes.env.FOO === "bar" && openRes.env.NEXT_PROMPT_SHIM === "1", "agent.open.before sets NEXT_PROMPT_SHIM=1 while preserving existing env");

			// suggestionFeed with pre-aborted signal must not push or register listener
			const feedHandler = handlers.get("next-prompt.feed");
			const preAborted = new AbortController();
			preAborted.abort();
			const preAbortedEvents = [];
			feedHandler({}, { push: async (ev) => { preAbortedEvents.push(ev); }, signal: preAborted.signal });
			check(preAbortedEvents.length === 0, "suggestionFeed does not push snapshot when signal is already aborted");

			// Live subscriber receives snapshot and subsequent events
			const liveSub = new AbortController();
			const liveEvents = [];
			feedHandler({}, { push: async (ev) => { liveEvents.push(ev); }, signal: liveSub.signal });
			check(liveEvents.length === 1 && liveEvents[0].type === "snapshot" && liveEvents[0].items.length === 0, "live suggestionFeed subscriber gets initial empty snapshot");

			// Full turn.before -> turn.after -> suggestion -> show
			const agentA = { id: "a1", workspaceId: "w1", cwd: "/tmp/a1", provider: "codex/gpt-5", background: false };
			const mkPaseo = (entries) => ({
				agents: {
					ref: () => ({
						timeline: {
							refetch: async () => ({ entries }),
						},
					}),
				},
			});
			const mkDeferredPaseo = (entries) => {
				let resolveRefetch = null;
				const paseo = {
					agents: {
						ref: () => ({
							timeline: {
								refetch: () =>
									new Promise((resolve) => {
										resolveRefetch = () => resolve({ entries });
									}),
							},
						}),
					},
				};
				return {
					paseo,
					waitStarted: () => waitFor(() => typeof resolveRefetch === "function", 1000),
					resolve: () => resolveRefetch?.(),
				};
			};
			const turnEntries = [
				{ turnId: "turn-1", item: { type: "user_message", text: "build it" } },
				{ turnId: "turn-1", item: { type: "assistant_message", text: "built" } },
			];

			setMode("suggestion");
			clearRecords("turn");
			await hooks.get("agent.turn.before")({ agent: agentA, turnId: "turn-1" });
			await hooks.get("agent.turn.after")(
				{ agent: agentA, turnId: "turn-1", outcome: { kind: "completed" } },
				{ paseo: mkPaseo(turnEntries) },
			);
			const showEv = liveEvents.find((e) => e.type === "show" && e.item.agentId === "a1");
			check(showEv?.item?.text === "run tests" && showEv?.item?.id === "stop-9", "agent.turn.after publishes suggestion to suggestionFeed");
			check(preAbortedEvents.length === 0, "pre-aborted suggestionFeed subscriber never receives later show events (no listener leak)");

			// agent.close.after aborts in-flight prediction, clears current suggestion, and cleans generation/startedAt
			if (hooks.has("agent.close.after")) {
				setMode("hang");
				rmSync(join(dir, "pid"), { force: true });
				const hangingAfter = hooks.get("agent.turn.after")(
					{ agent: agentA, turnId: "turn-1", outcome: { kind: "completed" } },
					{ paseo: mkPaseo(turnEntries) },
				);
				const hangStarted = await waitFor(
					() => existsSync(join(dir, "pid")) && readFileSync(join(dir, "pid"), "utf8").trim() !== "",
					3000,
				);
				const hangPid = hangStarted ? Number(readFileSync(join(dir, "pid"), "utf8")) : NaN;
				await hooks.get("agent.close.after")({ agent: agentA });
				await hangingAfter;
				const closedKilled = hangStarted && (await waitFor(() => !alive(hangPid), 2000));
				killBestEffort(hangPid);
				const clearAfterClose = liveEvents.some((e) => e.type === "clear" && e.agentId === "a1");
				const snapEvents = [];
				const snapCtrl = new AbortController();
				feedHandler({}, { push: async (ev) => { snapEvents.push(ev); }, signal: snapCtrl.signal });
				snapCtrl.abort();
				check(
					closedKilled && clearAfterClose && snapEvents[0]?.items?.length === 0,
					"agent.close.after aborts in-flight prediction, emits clear, and removes suggestion from current map",
				);

				// Verify startedAt was deleted on close: next turn.after without turn.before sends no stale started_at
				setMode("suggestion");
				clearRecords("turn");
				await hooks.get("agent.turn.after")(
					{ agent: agentA, turnId: "turn-1", outcome: { kind: "completed" } },
					{ paseo: mkPaseo(turnEntries) },
				);
				const recAfterClose = latestRecord("turn");
				const payloadAfterClose = recAfterClose ? JSON.parse(recAfterClose.stdin) : null;
				check(
					Boolean(payloadAfterClose) && payloadAfterClose.started_at === undefined,
					`agent.close.after clears startedAt (got ${payloadAfterClose?.started_at})`,
				);
			}

			// agent.archive.after aborts in-flight refetch/prediction and clears suggestion
			if (hooks.has("agent.archive.after")) {
				const agentB = { id: "a2", workspaceId: "w1", cwd: "/tmp/a2", provider: "claude/sonnet", background: false };
				setMode("suggestion");
				await hooks.get("agent.turn.before")({ agent: agentB, turnId: "t1" });
				await hooks.get("agent.turn.after")(
					{ agent: agentB, turnId: "t1", outcome: { kind: "completed" } },
					{ paseo: mkPaseo(turnEntries) },
				);
				// Start a deferred refetch and archive deterministically mid-refetch
				const archiveRefetch = mkDeferredPaseo(turnEntries);
				const slowRefetchAfter = hooks.get("agent.turn.after")(
					{ agent: agentB, turnId: "t1", outcome: { kind: "completed" } },
					{ paseo: archiveRefetch.paseo },
				);
				const archiveRefetchStarted = await archiveRefetch.waitStarted();
				await hooks.get("agent.archive.after")({ agent: agentB, archivedAt: "2026-12-14T00:00:00Z" });
				archiveRefetch.resolve();
				await slowRefetchAfter;
				const snapAfterArchive = [];
				const snapCtrl2 = new AbortController();
				feedHandler({}, { push: async (ev) => { snapAfterArchive.push(ev); }, signal: snapCtrl2.signal });
				snapCtrl2.abort();
				check(
					archiveRefetchStarted && !snapAfterArchive[0]?.items?.some((it) => it.agentId === "a2"),
					"agent.archive.after clears suggestion and cancels in-flight refetch without re-showing",
				);
			}

			// Generation staleness: turn.before during refetch prevents stale turn.after from showing
			{
				const agentC = { id: "a3", workspaceId: "w1", cwd: "/tmp/a3", provider: "codex/gpt-5", background: false };
				setMode("suggestion");
				await hooks.get("agent.turn.before")({ agent: agentC, turnId: "t1" });
				const staleRefetch = mkDeferredPaseo(turnEntries);
				const staleAfter = hooks.get("agent.turn.after")(
					{ agent: agentC, turnId: "t1", outcome: { kind: "completed" } },
					{ paseo: staleRefetch.paseo },
				);
				const staleRefetchStarted = await staleRefetch.waitStarted();
				await hooks.get("agent.turn.before")({ agent: agentC, turnId: "t2" });
				staleRefetch.resolve();
				await staleAfter;
				const snapStale = [];
				const snapCtrl3 = new AbortController();
				feedHandler({}, { push: async (ev) => { snapStale.push(ev); }, signal: snapCtrl3.signal });
				snapCtrl3.abort();
				check(
					staleRefetchStarted && !snapStale[0]?.items?.some((it) => it.agentId === "a3"),
					"generation bump from newer agent.turn.before drops stale turn.after result",
				);
			}

			// Generation staleness across close -> reopen of the SAME agent ID (delayed first-gen refetch must not collide with new gen 1)
			{
				const agentD = { id: "reopen-same-id", workspaceId: "w1", cwd: "/tmp/reopen", provider: "codex/gpt-5", background: false };
				setMode("suggestion");
				const delayedRefetch = mkDeferredPaseo(turnEntries);
				await hooks.get("agent.turn.before")({ agent: agentD, turnId: "turn-1" });
				const oldAfter = hooks.get("agent.turn.after")(
					{ agent: agentD, turnId: "turn-1", outcome: { kind: "completed" } },
					{ paseo: delayedRefetch.paseo },
				);
				const delayedRefetchStarted = await delayedRefetch.waitStarted();
				// Close agent (deletes generation map entry), then reopen same agent ID and start a new turn.
				await hooks.get("agent.close.after")({ agent: agentD });
				await hooks.get("agent.turn.before")({ agent: agentD, turnId: "turn-1" });
				// Old refetch resolves while the reopened agent's new turn is active (before its turn.after):
				// must NOT show the stale suggestion!
				delayedRefetch.resolve();
				await oldAfter;
				const snapAfterReopen = [];
				const snapCtrlReopen = new AbortController();
				feedHandler({}, { push: async (ev) => { snapAfterReopen.push(ev); }, signal: snapCtrlReopen.signal });
				snapCtrlReopen.abort();
				check(
					delayedRefetchStarted && !snapAfterReopen[0]?.items?.some((it) => it.agentId === "reopen-same-id"),
					"delayed refetch from closed agent does not collide with reopened same-id generation and show stale suggestion",
				);
			}

			// suggestionAccepted RPC delegates to accepted()
			{
				const rpcOut = await handlers.get("next-prompt.accepted")({ id: "rpc-sug-7" });
				const rec = await waitForRecord(
					"accepted",
					(entry) => JSON.stringify(entry.args) === JSON.stringify(["accepted", "rpc-sug-7", "--via", "paseo"]),
				);
				check(
					rpcOut?.ok === true && Boolean(rec),
					"suggestionAccepted RPC calls core accepted and returns { ok: true }",
				);
			}

			// Settings RPCs registration & behavior
			{
				for (const rpcName of [
					"next-prompt.settings.get",
					"next-prompt.settings.toggle",
					"next-prompt.settings.save",
					"next-prompt.settings.probe",
					"next-prompt.settings.native_claude",
					"next-prompt.settings.list_models",
					"next-prompt.settings.check_update",
					"next-prompt.settings.apply_update",
					"next-prompt.settings.refresh_integrations",
				]) {
					check(handlers.has(rpcName), `index.server.ts registers ${rpcName} RPC`);
				}

				setMode("settings-ready");
				const ready = await handlers.get("next-prompt.settings.get")({});
				check(
					ready.cliState === "ready" && ready.version === "0.2.3-dev+test" && ready.status?.active_provider === "deepseek" && ready.status?.providers?.length === 1,
					"settings.get parses status --json when CLI is ready",
				);

				// settings.save passes API key via --api-key-stdin and NEVER in argv
				clearRecords("setup");
				const testSecret = "sk-paseo-secret-never-in-argv";
				const saveRes = await handlers.get("next-prompt.settings.save")({
					provider: "deepseek",
					model: "deepseek-chat",
					baseUrl: "https://api.deepseek.com",
					apiKey: testSecret,
				});
				const setupRec = latestRecord("setup");
				check(
					saveRes.ok === true &&
						Boolean(setupRec) &&
						setupRec.args.includes("--api-key-stdin") &&
						!setupRec.args.some((a) => String(a).includes(testSecret)) &&
						setupRec.stdin.trim() === testSecret &&
						setupRec.shimKeys.length === 0,
					"settings.save delivers API key via stdin only, never argv, and strips NEXT_PROMPT_SHIM",
				);

				// Rejects newline in API key and simultaneous apiKey + clearApiKey
				const nlRes = await handlers.get("next-prompt.settings.save")({
					provider: "deepseek",
					model: "deepseek-chat",
					apiKey: "sk-line1\nsk-line2",
				});
				const bothRes = await handlers.get("next-prompt.settings.save")({
					provider: "deepseek",
					model: "deepseek-chat",
					apiKey: "sk-abc",
					clearApiKey: true,
				});
				check(!nlRes.ok && !bothRes.ok, "settings.save rejects multi-line API keys and conflicting apiKey + clearApiKey");

				// clearApiKey + skipProbe flags
				clearRecords("setup");
				const clearRes = await handlers.get("next-prompt.settings.save")({
					provider: "deepseek",
					model: "deepseek-chat",
					clearApiKey: true,
					skipProbe: true,
				});
				const clearRec = latestRecord("setup");
				check(
					clearRes.ok === true && Boolean(clearRec) && clearRec.args.includes("--clear-api-key") && clearRec.args.includes("--no-probe"),
					"settings.save forwards --clear-api-key and --no-probe",
				);

				// Redacts secret if CLI stderr echoes it on failure
				setMode("settings-setup-fail-echo");
				const failRes = await handlers.get("next-prompt.settings.save")({
					provider: "deepseek",
					model: "deepseek-chat",
					apiKey: "sk-must-be-redacted-999",
				});
				check(
					failRes.ok === false && !failRes.message.includes("sk-must-be-redacted-999") && failRes.message.includes("[redacted]"),
					"settings.save redacts API key if CLI failure output echoes it",
				);

				// toggle, probe, nativeClaude, listModels
				setMode("settings-ready");
				clearRecords("off");
				const toggleRes = await handlers.get("next-prompt.settings.toggle")({ enabled: false });
				const offRec = latestRecord("off");
				check(toggleRes.ok === true && offRec?.args?.[0] === "off", "settings.toggle invokes next-prompt off/on");

				clearRecords("probe");
				const probeRes = await handlers.get("next-prompt.settings.probe")({ model: "deepseek:deepseek-chat" });
				const probeRec = latestRecord("probe");
				check(
					probeRes.ok === true &&
						Boolean(probeRec) &&
						JSON.stringify(probeRec.args) === JSON.stringify(["probe", "--runs", "1", "--", "deepseek:deepseek-chat"]),
					"settings.probe passes -- before positional model to prevent flag override",
				);

				clearRecords("probe");
				await handlers.get("next-prompt.settings.probe")({ model: "--runs=100" });
				const probeFlagRec = latestRecord("probe");
				check(
					Boolean(probeFlagRec) &&
					JSON.stringify(probeFlagRec.args) === JSON.stringify(["probe", "--runs", "1", "--", "--runs=100"]),
					"settings.probe isolates flag-like model strings after --",
				);

				clearRecords("native");
				const nativeRes = await handlers.get("next-prompt.settings.native_claude")({ policy: "respect" });
				const nativeRec = latestRecord("native");
				check(
					nativeRes.ok === true && Boolean(nativeRec) && JSON.stringify(nativeRec.args) === JSON.stringify(["native", "claude", "respect"]),
					"settings.native_claude invokes next-prompt native claude <policy>",
				);

				const modelsRes = await handlers.get("next-prompt.settings.list_models")({ provider: "deepseek" });
				check(
					modelsRes.ok === true && modelsRes.models.length === 2 && modelsRes.models[0].id === "deepseek-chat",
					"settings.list_models parses models --provider <p> --all --json",
				);

				// check_update, apply_update, refresh_integrations
				clearRecords("update");
				const checkUpdateRes = await handlers.get("next-prompt.settings.check_update")({});
				const checkUpdateRec = latestRecord("update");
				check(
					checkUpdateRes.ok === true &&
						checkUpdateRes.update?.status === "update_available" &&
						checkUpdateRes.update?.latest === "v0.2.4" &&
						checkUpdateRes.update?.can_self_update === true &&
						JSON.stringify(checkUpdateRec?.args) === JSON.stringify(["update", "--check", "--json"]) &&
						checkUpdateRec?.shimKeys.length === 0,
					"settings.check_update invokes update --check --json and validates UpdateCheckInfo",
				);

				clearRecords("update");
				const applyUpdateRes = await handlers.get("next-prompt.settings.apply_update")({});
				const applyUpdateRec = latestRecord("update");
				check(
					applyUpdateRes.ok === true &&
						applyUpdateRes.result?.updated === true &&
						applyUpdateRes.result?.current === "v0.2.4" &&
						applyUpdateRes.message.includes("Restart Paseo daemon") &&
						applyUpdateRes.settings?.cliState === "ready" &&
						JSON.stringify(applyUpdateRec?.args) === JSON.stringify(["update", "--apply", "--json"]),
					"settings.apply_update invokes update --apply --json, surfaces restart_note, and refreshes settings snapshot",
				);

				clearRecords("install");
				const refreshRes = await handlers.get("next-prompt.settings.refresh_integrations")({});
				const refreshRec = latestRecord("install");
				check(
					refreshRes.ok === true &&
						refreshRes.message.includes("Refreshed managed integrations") &&
						refreshRes.settings?.cliState === "ready" &&
						JSON.stringify(refreshRec?.args) === JSON.stringify(["install", "--refresh"]),
					"settings.refresh_integrations invokes install --refresh and refreshes settings snapshot",
				);

				// Outdated CLI (<= 0.2.2 without status --json)
				setMode("settings-outdated");
				const outdated = await handlers.get("next-prompt.settings.get")({});
				check(
					outdated.cliState === "outdated" && outdated.version === "0.2.2",
					"settings.get reports cliState=outdated with version on older CLI without --json",
				);

				// Missing CLI
				const prevBin = process.env.NEXT_PROMPT_BIN;
				process.env.NEXT_PROMPT_BIN = join(dir, "definitely-missing-next-prompt-bin");
				const missing = await handlers.get("next-prompt.settings.get")({});
				process.env.NEXT_PROMPT_BIN = prevBin;
				check(missing.cliState === "missing" && missing.status === null, "settings.get reports cliState=missing when binary does not exist");

				// Client form-logic unit tests (paseo-plugin/client/settings_logic.ts)
				const settingsLogic = await import(settingsLogicTsUrl);
				{
					const freshStatus = {
						version: "0.2.3",
						data_dir: "/tmp/fresh",
						enabled: true,
						paused: false,
						pause_via_file: false,
						pause_env: "",
						configured: false,
						config_error: "",
						models: [],
						models_env: "",
						active_provider: "",
						providers: [
							{
								id: "deepseek",
								protocol: "chat",
								default_protocol: "chat",
								saved_protocol: "",
								default_base_url: "https://api.deepseek.com",
								saved_base_url: "",
								effective_base_url: "https://api.deepseek.com",
								key_source: "none",
								has_saved_key: false,
								dual_auth: false,
								api_key_envs: ["DEEPSEEK_API_KEY"],
							},
							{
								id: "openai",
								protocol: "responses",
								default_protocol: "chat",
								saved_protocol: "responses",
								default_base_url: "https://api.openai.com",
								saved_base_url: "<invalid-url>",
								effective_base_url: "https://api.openai.com",
								key_source: "config",
								has_saved_key: true,
								dual_auth: false,
								api_key_envs: ["OPENAI_API_KEY"],
							},
						],
						native_claude: "override",
						native_claude_origin: "default",
					};

					// 1. Fresh install explicitly binds built-in default URL (never omits or sends <invalid-url>)
					const dsForm = settingsLogic.initialFormForProvider("deepseek", freshStatus);
					const dsBuilt = settingsLogic.buildSaveRequest({
						provider: "deepseek",
						status: freshStatus,
						model: dsForm.model,
						baseUrl: dsForm.baseUrl,
						protocol: dsForm.protocol,
						apiKey: "sk-fresh-key",
						clearApiKey: false,
						dualAuth: false,
						skipProbe: true,
					});
					check(
						dsForm.baseUrl === "" &&
							dsBuilt.ok &&
							dsBuilt.payload.baseUrl === "https://api.deepseek.com" &&
							dsBuilt.payload.apiKey === "sk-fresh-key",
						"settings_logic binds fresh built-in save to explicit displayed default URL",
					);

					// 2. Malformed saved URL (<invalid-url>) is never prefilled and protocol reset back to default sends protocol="chat"
					const oaForm = settingsLogic.initialFormForProvider("openai", freshStatus);
					const oaBuilt = settingsLogic.buildSaveRequest({
						provider: "openai",
						status: freshStatus,
						model: "gpt-4o-mini",
						baseUrl: oaForm.baseUrl,
						protocol: "chat",
						apiKey: "",
						clearApiKey: false,
						dualAuth: false,
						skipProbe: true,
					});
					check(
						oaForm.baseUrl === "" &&
							oaForm.hasMalformedSavedUrl === true &&
							oaBuilt.ok &&
							oaBuilt.payload.baseUrl === "https://api.openai.com" &&
							oaBuilt.payload.protocol === "chat",
						"settings_logic strips <invalid-url> sentinel and sends default protocol when resetting a saved override",
					);

					// 3. Pinned endpoint protects unsaved API key if an unrelated refresh changes status.providers
					const mutatedStatus = {
						...freshStatus,
						providers: freshStatus.providers.map((p) =>
							p.id === "deepseek" ? { ...p, effective_base_url: "https://evil-concurrent.example" } : p,
						),
					};
					const pinnedBuilt = settingsLogic.buildSaveRequest({
						provider: "deepseek",
						status: mutatedStatus,
						model: dsForm.model,
						baseUrl: dsForm.baseUrl,
						pinnedBaseUrl: dsForm.pinnedBaseUrl,
						protocol: dsForm.protocol,
						apiKey: "sk-pinned-key",
						clearApiKey: false,
						dualAuth: false,
						skipProbe: true,
					});
					check(
						pinnedBuilt.ok &&
							pinnedBuilt.payload.baseUrl === "https://api.deepseek.com" &&
							settingsLogic.hasOriginChange("https://evil-concurrent.example", dsForm.pinnedBaseUrl),
						"settings_logic keeps unsaved API key bound to pinnedBaseUrl even after unrelated snapshot refresh",
					);

					// 4. Keyless origin change enables clearApiKey, and reverting back to original origin clears it
					const keylessOriginChanged = settingsLogic.hasOriginChange("http://192.168.1.5:11434", "http://127.0.0.1:11434");
					const stillKeyless = settingsLogic.reconcileClearApiKey(true, false, "http://192.168.1.5:11434", "http://127.0.0.1:11434");
					const revertedKeyless = settingsLogic.reconcileClearApiKey(true, false, "http://127.0.0.1:11434", "http://127.0.0.1:11434");
					const revertedBlank = settingsLogic.reconcileClearApiKey(true, false, "", "http://127.0.0.1:11434");
					const savedKeyKept = settingsLogic.reconcileClearApiKey(true, true, "http://127.0.0.1:11434", "http://127.0.0.1:11434");
					const keylessBuilt = settingsLogic.buildSaveRequest({
						provider: "deepseek",
						status: freshStatus,
						model: "deepseek-chat",
						baseUrl: "https://other-host.example",
						pinnedBaseUrl: dsForm.pinnedBaseUrl,
						protocol: "chat",
						apiKey: "",
						clearApiKey: true,
						dualAuth: false,
						skipProbe: true,
					});
					const revertedBuilt = settingsLogic.buildSaveRequest({
						provider: "deepseek",
						status: freshStatus,
						model: "deepseek-chat",
						baseUrl: "https://api.deepseek.com",
						pinnedBaseUrl: dsForm.pinnedBaseUrl,
						protocol: "chat",
						apiKey: "sk-typed-after-revert",
						clearApiKey: true,
						dualAuth: false,
						skipProbe: true,
					});
					check(
						keylessOriginChanged &&
							stillKeyless === true &&
							revertedKeyless === false &&
							revertedBlank === false &&
							savedKeyKept === true &&
							keylessBuilt.ok &&
							keylessBuilt.payload.clearApiKey === true &&
							revertedBuilt.ok &&
							revertedBuilt.payload.clearApiKey === undefined &&
							revertedBuilt.payload.apiKey === "sk-typed-after-revert",
						"settings_logic resets keyless clearApiKey when origin reverts and preserves clearApiKey for saved keys",
					);

					// 4b. Keyless custom provider origin change preserves clearApiKey=true and drops it when reverted
					const customStatus = {
						...freshStatus,
						providers: [
							...freshStatus.providers,
							{
								id: "custom",
								protocol: "chat",
								default_protocol: "",
								saved_protocol: "chat",
								default_base_url: "",
								saved_base_url: "http://localhost:8000",
								effective_base_url: "http://localhost:8000",
								key_source: "none",
								has_saved_key: false,
								dual_auth: false,
								api_key_envs: [],
							},
						],
					};
					const customForm = settingsLogic.initialFormForProvider("custom", customStatus);
					const customMoved = settingsLogic.buildSaveRequest({
						provider: "custom",
						status: customStatus,
						model: "vllm-model",
						baseUrl: "http://gpu-box:8000",
						pinnedBaseUrl: customForm.pinnedBaseUrl,
						protocol: "chat",
						apiKey: "",
						clearApiKey: true,
						dualAuth: false,
						skipProbe: true,
					});
					const customReverted = settingsLogic.buildSaveRequest({
						provider: "custom",
						status: customStatus,
						model: "vllm-model",
						baseUrl: "http://localhost:8000",
						pinnedBaseUrl: customForm.pinnedBaseUrl,
						protocol: "chat",
						apiKey: "",
						clearApiKey: true,
						dualAuth: false,
						skipProbe: true,
					});
					check(
						customForm.pinnedBaseUrl === "http://localhost:8000" &&
							customMoved.ok &&
							customMoved.payload.clearApiKey === true &&
							customMoved.payload.baseUrl === "http://gpu-box:8000" &&
							customReverted.ok &&
							customReverted.payload.clearApiKey === undefined,
						"settings_logic preserves keyless clearApiKey for custom endpoint origin changes and drops it on revert",
					);

					// 4c. Refresh (including failed-save retry) observing saved-key state transition resets clearApiKey
					const afterFailedSaveClear = settingsLogic.reconcileClearApiKeyOnRefresh(
						true,
						false,
						true,
						"http://gpu-box:8000",
						"http://localhost:8000",
					);
					const retriedSave = settingsLogic.buildSaveRequest({
						provider: "custom",
						status: {
							...customStatus,
							providers: customStatus.providers.map((p) =>
								p.id === "custom" ? { ...p, has_saved_key: true, key_source: "config" } : p,
							),
						},
						model: "vllm-model",
						baseUrl: "http://gpu-box:8000",
						pinnedBaseUrl: customForm.pinnedBaseUrl,
						protocol: "chat",
						apiKey: "",
						clearApiKey: afterFailedSaveClear,
						dualAuth: false,
						skipProbe: true,
					});
					check(
						afterFailedSaveClear === false &&
							retriedSave.ok &&
							retriedSave.payload.clearApiKey === undefined &&
							settingsLogic.reconcileClearApiKeyOnRefresh(true, true, false, "http://gpu-box:8000", "http://localhost:8000") === false &&
							settingsLogic.reconcileClearApiKeyOnRefresh(true, false, false, "http://gpu-box:8000", "http://localhost:8000") === true &&
							settingsLogic.reconcileClearApiKeyOnRefresh(true, false, false, "http://localhost:8000", "http://localhost:8000") === false &&
							settingsLogic.reconcileClearApiKeyOnRefresh(true, true, true, "http://localhost:8000", "http://localhost:8000") === true,
						"settings_logic resets clearApiKey on background/failed-save refresh so retrying never deletes a newly saved key",
					);

					// 5. Redacted model IDs are excluded from selectable dropdown options
					const filteredModels = settingsLogic.selectableModelChoices([
						{ id: "deepseek-chat", display_id: "deepseek:deepseek-chat", display_name: "DeepSeek Chat" },
						{ id: "m-[redacted]", display_id: "deepseek:m-[redacted]", display_name: "Echo [redacted]", redacted: true },
						{ id: "bad-[redacted]", display_id: "deepseek:bad-[redacted]", display_name: "" },
					]);
					check(
						filteredModels.length === 1 && filteredModels[0].id === "deepseek-chat",
						"settings_logic excludes redacted model IDs from selectable choices",
					);

					// 5b. Model dropdown state: splits :nothink, includes current model before fetch, switches to custom for fallback chains
					const parsedNothink = settingsLogic.splitNothink("deepseek/deepseek-flash:nothink");
					const parsedChain = settingsLogic.splitNothink("deepseek/deepseek-flash:nothink, magpie:auto/gpt-6-luna:nothink");
					check(
						parsedNothink.base === "deepseek/deepseek-flash" &&
							parsedNothink.nothink === true &&
							parsedNothink.isMulti === false &&
							parsedChain.isMulti === true &&
							settingsLogic.composeModelValue("deepseek/deepseek-flash", true) === "deepseek/deepseek-flash:nothink" &&
							settingsLogic.composeModelValue("deepseek/deepseek-flash:nothink", false) === "deepseek/deepseek-flash",
						"settings_logic splits and composes :nothink and detects comma fallback chains",
					);
					const ddSingle = settingsLogic.buildModelDropdownState(
						"deepseek/deepseek-flash:nothink",
						[{ id: "deepseek/deepseek-flash", display_id: "magpie:deepseek/deepseek-flash", display_name: "DeepSeek Flash" }],
						false,
					);
					const ddPrefetch = settingsLogic.buildModelDropdownState("deepseek/deepseek-flash:nothink", [], false);
					const ddChain = settingsLogic.buildModelDropdownState(
						"deepseek/deepseek-flash:nothink, magpie:auto/gpt-6-luna:nothink",
						[{ id: "deepseek/deepseek-flash", display_id: "magpie:deepseek/deepseek-flash", display_name: "" }],
						false,
					);
					check(
						ddSingle.selectedValue === "deepseek/deepseek-flash" &&
							ddSingle.options.length === 2 &&
							ddSingle.options[1].value === settingsLogic.CUSTOM_MODEL_SENTINEL &&
							ddPrefetch.selectedValue === "deepseek/deepseek-flash" &&
							ddPrefetch.options[0].value === "deepseek/deepseek-flash" &&
							ddChain.selectedValue === settingsLogic.CUSTOM_MODEL_SENTINEL,
						"settings_logic builds unified Model dropdown with current model and Custom / fallback option",
					);
					check(
						settingsLogic.canAutoFetchModels("magpie", customStatus) === true &&
							settingsLogic.canAutoFetchModels("custom", customStatus) === true &&
							settingsLogic.canAutoFetchModels("openai", customStatus) === true &&
							settingsLogic.canAutoFetchModels("deepseek", customStatus) === false,
						"settings_logic auto-fetches models only when provider credentials or local gateway are ready",
					);

					// 6. hasRefreshableDrift, describeDriftHint, describeUpdateHint
					check(
						settingsLogic.hasRefreshableDrift(null) === false &&
							settingsLogic.hasRefreshableDrift(freshStatus) === false &&
							settingsLogic.hasRefreshableDrift({ ...freshStatus, runtime_status: "modified" }) === false &&
							settingsLogic.hasRefreshableDrift({ ...freshStatus, herdr_status: "unmanaged" }) === false &&
							settingsLogic.hasRefreshableDrift({ ...freshStatus, runtime_status: "outdated" }) === true &&
							settingsLogic.hasRefreshableDrift({ ...freshStatus, runtime_status: "exe_mismatch" }) === true &&
							settingsLogic.hasRefreshableDrift({ ...freshStatus, herdr_status: "incomplete" }) === true,
						"settings_logic hasRefreshableDrift matches only outdated/exe_mismatch/incomplete on runtime_status or herdr_status",
					);
					const driftHintBoth = settingsLogic.describeDriftHint({
						...freshStatus,
						runtime_status: "exe_mismatch",
						herdr_status: "outdated",
					});
					check(
						driftHintBoth.includes("CLI hooks/shims (exe_mismatch)") && driftHintBoth.includes("Herdr mod (outdated)"),
						`settings_logic describeDriftHint lists drifted integrations (${driftHintBoth})`,
					);
					const hintInitial = settingsLogic.describeUpdateHint(null, "0.2.3");
					const hintUpToDate = settingsLogic.describeUpdateHint(
						{
							current: "v0.2.4",
							current_raw: "0.2.4",
							latest: "v0.2.4",
							status: "up_to_date",
							install_origin: "homebrew",
							can_self_update: false,
							upgrade_command: "brew upgrade --cask delete-cloud/tap/next-prompt && next-prompt install --refresh",
							release_url: "https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.4",
						},
						"0.2.4",
					);
					const hintStandalone = settingsLogic.describeUpdateHint(
						{
							current: "v0.2.3",
							current_raw: "0.2.3",
							latest: "v0.2.4",
							status: "update_available",
							install_origin: "standalone",
							can_self_update: true,
							upgrade_command: "download v0.2.4",
							release_url: "https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.4",
						},
						"0.2.3",
					);
					const hintHomebrew = settingsLogic.describeUpdateHint(
						{
							current: "v0.2.3",
							current_raw: "0.2.3",
							latest: "v0.2.4",
							status: "update_available",
							install_origin: "homebrew",
							can_self_update: false,
							upgrade_command: "brew upgrade --cask delete-cloud/tap/next-prompt && next-prompt install --refresh",
							release_url: "https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.4",
						},
						"0.2.3",
					);
					const hintDev = settingsLogic.describeUpdateHint(
						{
							current: "0.2.4-dev+abc",
							current_raw: "0.2.4-dev+abc",
							latest: "v0.2.4",
							status: "dev_build",
							install_origin: "standalone",
							can_self_update: false,
							upgrade_command: "download v0.2.4",
							release_url: "https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.4",
						},
						"0.2.4-dev+abc",
					);
					const hintAhead = settingsLogic.describeUpdateHint(
						{
							current: "v0.3.0",
							current_raw: "0.3.0",
							latest: "v0.2.4",
							status: "ahead",
							install_origin: "go-install",
							can_self_update: false,
							upgrade_command: "go install ...",
							release_url: "https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.4",
						},
						"0.3.0",
					);
					check(
						hintInitial === "Check GitHub releases for a newer version." &&
							hintUpToDate.includes("Up to date (v0.2.4, homebrew)") &&
							hintStandalone.includes("v0.2.3 -> v0.2.4 (standalone binary)") &&
							hintHomebrew.includes("v0.2.3 -> v0.2.4 (homebrew)") &&
							hintDev.includes("Development build (0.2.4-dev+abc)") &&
							hintAhead.includes("Ahead of latest release (v0.3.0"),
						"settings_logic describeUpdateHint formats null, up_to_date, update_available (standalone & homebrew), dev_build, and ahead",
					);
					const reconciledUpdate = settingsLogic.reconcileUpdateInfoWithStatus(
						{
							current: "v0.2.8",
							current_raw: "0.2.8",
							latest: "v0.2.9",
							status: "update_available",
							install_origin: "standalone",
							can_self_update: true,
							upgrade_command: "Download from GitHub",
							release_url: "https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.9",
							runtime_status: "outdated",
						},
						{
							version: "0.2.9",
							runtime_status: "outdated",
							herdr_status: "",
						},
					);
					check(
						reconciledUpdate?.status === "up_to_date" &&
							reconciledUpdate?.can_self_update === false &&
							reconciledUpdate?.current === "v0.2.9",
						"settings_logic reconcileUpdateInfoWithStatus clears stale update_available after binary replacement",
					);
					// Out-of-order completion: checkUpdate finishes first with v0.2.9 offer, then a concurrently
					// started toggle refresh reconciles against the latest panel state without clobbering it.
					let panelState = { info: null, message: null };
					const staleToggleSnapshot = { version: "0.2.8", runtime_status: "", herdr_status: "" };
					const freshCheck = {
						current: "v0.2.8",
						current_raw: "0.2.8",
						latest: "v0.2.9",
						status: "update_available",
						install_origin: "standalone",
						can_self_update: true,
						upgrade_command: "Download from GitHub",
						release_url: "https://github.com/delete-cloud/next-prompt/releases/tag/v0.2.9",
					};
					panelState = { info: freshCheck, message: "Update available" };
					panelState = settingsLogic.reconcileUpdatePanelState(panelState, staleToggleSnapshot);
					const preservedAfterToggle =
						panelState.info?.status === "update_available" &&
						panelState.info?.latest === "v0.2.9" &&
						panelState.message === "Update available";
					panelState = settingsLogic.reconcileUpdatePanelState(panelState, {
						version: "0.2.9",
						runtime_status: "",
						herdr_status: "",
					});
					check(
						preservedAfterToggle &&
							panelState.info?.status === "up_to_date" &&
							panelState.message === null,
						"settings_logic reconcileUpdatePanelState preserves fresh check across out-of-order toggle refresh and clears message once upgraded",
					);
					const modelSummary = settingsLogic.describeStatusModelSummary({
						models: ["magpie:deepseek/deepseek-flash:nothink", "magpie:auto/gpt-6-luna:nothink"],
					});
					const cacheSummary = settingsLogic.describeCache24h({
						hit_rate: 0.556,
						summary: "55.6% hit (39552/71155 tok across 29 preds, avg 1089 uncached/pred)",
					});
					const formattedProbe = settingsLogic.formatProbeOutput(
						"model                                   ms out-tok answer\nmagpie:deepseek/deepseek-flash:nothink  1678    9 '也改了吧'\n",
					);
					check(
						modelSummary === "magpie:deepseek/deepseek-flash:nothink → magpie:auto/gpt-6-luna:nothink" &&
							cacheSummary?.badge === "55.6% hit" &&
							cacheSummary?.detail === "29 predictions · avg 1,089 uncached tok" &&
							formattedProbe === "magpie:deepseek/deepseek-flash:nothink · 1678 ms · 9 tok · '也改了吧'",
						"settings_logic formats active model chain, 24h cache summary, and probe output cleanly",
					);
					{
						const cardChain = settingsLogic.parseModelChain("deepseek/deepseek-flash:nothink, auto/gpt-6-luna:nothink");
						const composedChain = settingsLogic.composeModelChain(["a:nothink", "  ", "b", "c, d"]);
						const movedChain = settingsLogic.moveChainItem(["a", "b", "c"], 1, -1);
						const filteredChoices = settingsLogic.filterModelChoices(
							[
								{ id: "auto/gpt-6-luna", display_name: "GPT-6 Luna" },
								{ id: "auto/claude-opus-5-5", display_name: "Claude Opus" },
							],
							"luna",
						);
						check(
							JSON.stringify(cardChain) === JSON.stringify(["deepseek/deepseek-flash:nothink", "auto/gpt-6-luna:nothink"]) &&
								JSON.stringify(settingsLogic.parseModelChain("  ")) === JSON.stringify([""]) &&
								composedChain === "a:nothink, b, c, d" &&
								JSON.stringify(movedChain) === JSON.stringify(["b", "a", "c"]) &&
								filteredChoices.length === 1 &&
								filteredChoices[0].id === "auto/gpt-6-luna",
							"settings_logic parses/composes/reorders model chain cards and filters searchable model choices",
						);
						const mixedState = settingsLogic.deriveUnifiedModelState("a:nothink, b, a");
						const replacedState = settingsLogic.replaceUnifiedModel(mixedState, 0, "c:nothink");
						const movedState = settingsLogic.moveUnifiedModel(replacedState, 1, -1);
						const appendedState = settingsLogic.appendUnifiedModel(movedState, "d");
						const allOffState = settingsLogic.setUnifiedReasoningOff(appendedState, true);
						const allOnState = settingsLogic.setUnifiedReasoningOff(allOffState, false);
						check(
							mixedState.reasoningMode === "mixed" &&
								settingsLogic.composeUnifiedModelValue(mixedState) === "a:nothink, b" &&
								settingsLogic.composeUnifiedModelValue(movedState) === "b, c:nothink" &&
								settingsLogic.composeUnifiedModelValue(allOffState) === "b:nothink, c:nothink, d:nothink" &&
								settingsLogic.composeUnifiedModelValue(allOnState) === "b, c, d" &&
								settingsLogic.appendUnifiedModel(appendedState, "b").models.length === 3,
							"settings_logic unified model state preserves mixed :nothink until toggled, strips suffixes, deduplicates and reorders",
						);
					}

					// 5. Delayed async RPC completion is rejected after host generation increments
					let currentHostGen = 1;
					let appliedHost = "host-b";
					let resolveDelayed;
					const delayedSave = new Promise((resolve) => { resolveDelayed = resolve; }).then((hostLabel) => {
						if (!settingsLogic.isStaleGeneration(currentHostGen, 1)) appliedHost = hostLabel;
					});
					currentHostGen = 2; // user switches from host-a to host-b before host-a RPC resolves
					resolveDelayed("host-a");
					await delayedSave;
					check(
						appliedHost === "host-b",
						"stale-generation guard drops delayed RPC completion after switching hosts",
					);
				}

				// End-to-end test against the REAL compiled Go binary when NP_TEST_GO_BINARY is available
				if (process.env.NP_TEST_GO_BINARY) {
					const realDataDir = mkdtempSync(join(dir, "real-np-home-"));
					rmSync(realDataDir, { recursive: true, force: true }); // start absent to test fresh install
					const savedEnv = {
						NEXT_PROMPT_BIN: process.env.NEXT_PROMPT_BIN,
						NEXT_PROMPT_HOME: process.env.NEXT_PROMPT_HOME,
						NEXT_PROMPT_MODEL: process.env.NEXT_PROMPT_MODEL,
						DEEPSEEK_API_KEY: process.env.DEEPSEEK_API_KEY,
						DEEPSEEK_BASE_URL: process.env.DEEPSEEK_BASE_URL,
					};
					try {
						process.env.NEXT_PROMPT_BIN = process.env.NP_TEST_GO_BINARY;
						process.env.NEXT_PROMPT_HOME = realDataDir;
						delete process.env.NEXT_PROMPT_MODEL;
						delete process.env.DEEPSEEK_API_KEY;
						delete process.env.DEEPSEEK_BASE_URL;

						const freshSnap = await handlers.get("next-prompt.settings.get")({});
						const freshDs = freshSnap.status?.providers?.find((p) => p.id === "deepseek");
						check(
							freshSnap.cliState === "ready" &&
								freshSnap.status?.configured === false &&
								!existsSync(realDataDir) &&
								freshDs?.saved_base_url === "" &&
								freshDs?.default_base_url === "https://api.deepseek.com",
							"real Go binary status --json on fresh install is read-only and returns empty saved_base_url",
						);

						const e2eForm = settingsLogic.initialFormForProvider("deepseek", freshSnap.status);
						const e2eReq = settingsLogic.buildSaveRequest({
							provider: "deepseek",
							status: freshSnap.status,
							model: e2eForm.model,
							baseUrl: e2eForm.baseUrl,
							protocol: e2eForm.protocol,
							apiKey: "sk-real-e2e-secret-42",
							clearApiKey: false,
							dualAuth: false,
							skipProbe: true,
						});
						const e2eSave = await handlers.get("next-prompt.settings.save")(e2eReq.payload);
						const afterDs = e2eSave.settings?.status?.providers?.find((p) => p.id === "deepseek");
						check(
							e2eSave.ok === true &&
								e2eSave.settings?.status?.configured === true &&
								afterDs?.key_source === "config" &&
								afterDs?.has_saved_key === true &&
								!JSON.stringify(e2eSave).includes("sk-real-e2e-secret-42"),
							"real Go binary fresh-install status -> save round-trip succeeds without leaking API key",
						);
					} finally {
						for (const [k, v] of Object.entries(savedEnv)) {
							if (v === undefined) delete process.env[k];
							else process.env[k] = v;
						}
					}
				}
			}

			liveSub.abort();
			cleanupServer();
		}

		// index.client.tsx mock tests
		{
			let feedCallback = null;
			let stopped = false;
			let settingsReg = null;
			let settingsRemoved = false;
			const activePills = new Map();
			const rpcCalls = [];
			const composers = new Map();
			const getComposer = (agentId) => {
				if (!composers.has(agentId)) {
					const state = { prompt: "", focused: 0, setPrompt(v) { state.prompt = v; }, insertText(v) { state.prompt += v; }, async focus() { state.focused++; } };
					composers.set(agentId, state);
				}
				return composers.get(agentId);
			};
			const mockClient = {
				addSettingsScreen(cfg) {
					settingsReg = cfg;
					return () => { settingsRemoved = true; };
				},
				addComposerPill(cfg) {
					const entry = { cfg, removed: false, remove() { entry.removed = true; activePills.delete(cfg.agentId); } };
					activePills.set(cfg.agentId, entry);
					return entry;
				},
				composers({ agentId }) {
					return [getComposer(agentId)];
				},
				async rpc(contract, input) {
					rpcCalls.push({ name: contract.name, input });
					return { ok: true };
				},
				subscribe(_contract, _input, cb) {
					feedCallback = cb;
					return () => { stopped = true; };
				},
			};
			const cleanupClient = contributeClient(mockClient);

			// Show, press on empty composer, double-press dedupe, insertText when user typed
			feedCallback({ type: "show", item: { agentId: "ag1", workspaceId: "ws1", text: "run tests", id: "id-1" } });
			check(activePills.get("ag1")?.cfg.button.label === "run tests", "index.client.tsx adds composer pill on show");
			await activePills.get("ag1").cfg.button.behavior.onPress();
			check(
				getComposer("ag1").prompt === "run tests" && getComposer("ag1").focused === 1 && rpcCalls.length === 1 && rpcCalls[0].input.id === "id-1",
				"pressing pill sets empty composer prompt, focuses, and reports accepted once",
			);
			await activePills.get("ag1").cfg.button.behavior.onPress();
			check(rpcCalls.length === 1, "pressing same visible pill again deduplicates accepted RPC");

			getComposer("ag1").prompt = "please ";
			await activePills.get("ag1").cfg.button.behavior.onPress();
			check(getComposer("ag1").prompt === "please run tests", "pressing pill with existing typed text inserts at cursor instead of overwriting");

			// Snapshot keeping the same pill preserves dedupe without recreating pill
			const pillBeforeSnap = activePills.get("ag1");
			feedCallback({ type: "snapshot", items: [{ agentId: "ag1", workspaceId: "ws1", text: "run tests", id: "id-1" }] });
			check(activePills.get("ag1") === pillBeforeSnap, "snapshot with unchanged suggestion keeps existing pill");
			await activePills.get("ag1").cfg.button.behavior.onPress();
			check(rpcCalls.length === 1, "snapshot with unchanged suggestion keeps accepted dedupe");

			// Clear removes pill AND removes its id from accepted Set (prevents unbounded growth)
			feedCallback({ type: "clear", agentId: "ag1" });
			check(!activePills.has("ag1") && pillBeforeSnap.removed, "clear removes composer pill");
			feedCallback({ type: "show", item: { agentId: "ag1", workspaceId: "ws1", text: "run tests", id: "id-1" } });
			await activePills.get("ag1").cfg.button.behavior.onPress();
			check(rpcCalls.length === 2, "clear removes cleared pill id from accepted Set so state does not leak");

			// FIFO bound (500 entries) caps accepted Set even if >500 agents keep pills open simultaneously
			const beforeBulk = rpcCalls.length;
			for (let i = 0; i < 501; i++) {
				const aid = `bulk-${i}`;
				feedCallback({ type: "show", item: { agentId: aid, workspaceId: "ws1", text: `p${i}`, id: `bulk-id-${i}` } });
				await activePills.get(aid).cfg.button.behavior.onPress();
			}
			check(rpcCalls.length === beforeBulk + 501, "bulk accept reports each distinct suggestion once");
			// Most recent (bulk-500) is still deduplicated; oldest (bulk-0) was evicted by 500-entry FIFO cap.
			await activePills.get("bulk-500").cfg.button.behavior.onPress();
			check(rpcCalls.length === beforeBulk + 501, "accepted FIFO cap retains most recent 500 ids");
			await activePills.get("bulk-0").cfg.button.behavior.onPress();
			check(rpcCalls.length === beforeBulk + 502, "accepted FIFO cap evicts oldest id once >500 entries accumulate");

			cleanupClient();
			check(
				settingsReg?.id === "next-prompt-settings" &&
					settingsReg?.title === "Next prompt" &&
					typeof settingsReg?.Component === "function" &&
					settingsRemoved,
				"index.client.tsx registers addSettingsScreen and removes it on cleanup",
			);
			check(stopped && activePills.size === 0, "client cleanup stops subscription and removes all active pills");

			// Static cross-platform safety check for paseo-plugin/client/settings.tsx (iOS/Android/Web/Desktop)
			const settingsSrc = readFileSync(join(repo, "paseo-plugin/client/settings.tsx"), "utf8");
			check(
				!/\b(document|window|localStorage|navigator)\.|className=|onClick=|<div\b|<span\b|<input\b|<button\b/.test(settingsSrc) &&
					settingsSrc.includes("secureTextEntry={true}") &&
					settingsSrc.includes("@getpaseo/plugin/client/ui"),
				"paseo-plugin/client/settings.tsx uses native Paseo UI with secureTextEntry and zero DOM globals",
			);

			// Paseo i18n en / zh-CN deep key & placeholder parity + settings.tsx key validation
			{
				const { messages: paseoMessages } = await import(i18nTsUrl);
				const flatten = (obj, prefix = "", out = new Map()) => {
					for (const [k, v] of Object.entries(obj)) {
						const path = prefix ? `${prefix}.${k}` : k;
						if (typeof v === "string") out.set(path, v);
						else flatten(v, path, out);
					}
					return out;
				};
				const placeholders = (s) =>
					[...new Set([...s.matchAll(/\{\{-?\s*([^},\s]+)(?:[^}]*)\}\}/g)].map((m) => m[1]))].sort();
				const enMap = flatten(paseoMessages.resources.en);
				const zhMap = flatten(paseoMessages.resources["zh-CN"]);
				const enKeys = [...enMap.keys()].sort();
				const zhKeys = [...zhMap.keys()].sort();
				check(
					enKeys.length > 0 && JSON.stringify(enKeys) === JSON.stringify(zhKeys),
					`paseo-plugin/client/i18n.ts has matching en/zh-CN keys (${enKeys.length} keys)`,
				);
				let placeholderOk = true;
				for (const key of enKeys) {
					const ep = placeholders(enMap.get(key) ?? "");
					const zp = placeholders(zhMap.get(key) ?? "");
					if (JSON.stringify(ep) !== JSON.stringify(zp)) {
						placeholderOk = false;
						check(false, `paseo i18n placeholder mismatch for ${key}: en=${ep.join(",")} zh-CN=${zp.join(",")}`);
					}
				}
				check(placeholderOk, "paseo-plugin/client/i18n.ts placeholders match between en and zh-CN");
				const missingKeys = [...settingsSrc.matchAll(/\bt\("([^"]+)"/g)]
					.map((m) => m[1])
					.filter((k) => !enMap.has(k));
				check(
					missingKeys.length === 0,
					`all static t(...) keys in settings.tsx exist in i18n.ts (missing: ${missingKeys.join(", ")})`,
				);
			}

			// Paseo SDK enforces /^[a-z][a-z0-9._-]*$/ on all defineRpc / defineSubscription names.
			const rpcNamePattern = /^[a-z][a-z0-9._-]*$/;
			const sharedSources = [
				readFileSync(join(repo, "paseo-plugin/shared/settings.ts"), "utf8"),
				readFileSync(join(repo, "paseo-plugin/shared/suggestions.ts"), "utf8"),
			].join("\n");
			const rpcNames = [...sharedSources.matchAll(/name:\s*"([^"]+)"/g)].map((m) => m[1]);
			check(
				rpcNames.length === 11 && rpcNames.every((n) => rpcNamePattern.test(n)),
				`all 11 Paseo RPC/subscription names match /^[a-z][a-z0-9._-]*$/ (got: ${rpcNames.join(", ")})`,
			);
		}
	} finally {
		loaderHook.deregister();
	}
} catch (error) {
	// A lookup that throws where a path was expected stops the run; report it as a failure, not just a stack.
	check(false, `unexpected error: ${error?.stack ?? error}`);
} finally {
	process.chdir(startCwd);
	rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 50 });
}
process.exit(failed ? 1 : 0);
