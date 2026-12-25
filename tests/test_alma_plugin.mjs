// The Alma plugin (alma-plugin/main.ts) as installed, next to paseo-plugin/server/turn.ts: what it reports to
// the core for a finished turn, where and when it shows the answer, what a click does, and what makes it drop
// a suggestion. Alma and its local API are stubs; the plugin and its child processes are real.
// Imports the .ts source directly, which needs Node's built-in type stripping (Node 22.18+ / 23.6+).
// Runs on macOS, Linux and Windows; the core stub is a Node script, so no shell is needed.
import assert from "node:assert/strict";
import { copyFileSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

const repo = resolve(process.argv[2]);
const dir = mkdtempSync(join(tmpdir(), "next-prompt-alma-"));
const startCwd = process.cwd();
const logFile = join(dir, "log.jsonl");
let failed = 0;

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const until = async (condition, label) => {
	for (let i = 0; i < 400; i++) {
		if (condition()) return;
		await sleep(25);
	}
	assert.fail(`timed out waiting for ${label}`);
};
const calls = (command) =>
	(existsSync(logFile) ? readFileSync(logFile, "utf8") : "")
		.split("\n")
		.filter(Boolean)
		.map((line) => JSON.parse(line))
		.filter((call) => call.args[0] === command);

// `node <command>` with the working directory set to dir runs the file named after the command.
const stub = `"use strict";
const fs = require("node:fs");
const args = [require("node:path").basename(process.argv[1]), ...process.argv.slice(2)];
let stdin = "";
const done = () => {
	fs.appendFileSync(${JSON.stringify(logFile)}, JSON.stringify({ args, turn: stdin ? JSON.parse(stdin) : null }) + "\\n");
	if (args[0] !== "turn") return;
	const { delay, message } = JSON.parse(fs.readFileSync(${JSON.stringify(join(dir, "reply.json"))}, "utf8"));
	setTimeout(() => process.stdout.write(JSON.stringify(message) + "\\n"), delay);
};
if (args[0] === "accepted") done();
else process.stdin.setEncoding("utf8").on("data", (c) => { stdin += c; }).on("end", done);
`;
const reply = (message, delay = 0) => writeFileSync(join(dir, "reply.json"), JSON.stringify({ delay, message }));
const suggest = (text, id, delay) => reply({ type: "suggestion", session: "s", text, id }, delay);

const text = (value) => ({ type: "text", text: value });
// Rows as Alma's API returns them; `extra` is what sits next to the message in its database.
const user = (value, extra) => ({ message: { id: `u-${value}`, role: "user", parts: [text(value)] }, metadata: { source: "app" }, ...extra });
const row = (id, ...parts) => ({ message: { id, role: "assistant", parts }, metadata: null });
const assistant = (...parts) => row("a1", ...parts);

// Alma's local API. `served` is what it answers with, `requests` what the plugin asked for.
let served;
const requests = [];
const api = createServer((request, response) => {
	requests.push(request.url);
	const [, , resource, id] = request.url.split(/[/?]/);
	const { status = 200, headers, delay = 0, ...body } = served[resource];
	setTimeout(() => {
		response.writeHead(status, { "content-type": "application/json", ...headers });
		response.end(JSON.stringify({ id: decodeURIComponent(id), ...body }));
	}, delay);
});

/** `thread` and `workspace` override what Alma answers about them. */
function fakeAlma({ rows = [user("fix it"), assistant(text("Fixed."))], thread, workspace, denied } = {}) {
	served = { threads: { workspaceId: "w1", isIncognito: false, messages: rows, ...thread }, workspaces: { path: dir, remoteHostId: null, ...workspace } };
	requests.length = 0;
	const hooks = new Map();
	const commands = new Map();
	const alma = {
		warnings: [],
		notices: [],
		disposed: 0,
		shown: false,
		fire: (hook, input) => hooks.get(hook)(input),
		click: () => commands.get(alma.item.command.replace(/^next-prompt\./, "")).handler(),
		open: (threadId) => alma.fire("thread.activated", { threadId }),
		finish: (threadId, response = {}) =>
			alma.fire("chat.message.didReceive", { threadId, message: { id: "a1" }, model: "m1", providerId: "p1", response: { content: "Fixed.", ...response } }),
	};
	const disposable = () => ({ dispose: () => alma.disposed++ });
	alma.item = {
		...disposable(),
		show: () => { alma.shown = true; },
		hide: () => { alma.shown = false; },
	};
	alma.context = {
		logger: { warn: (...args) => alma.warnings.push(args) },
		events: { on: (hook, handler) => (hooks.set(hook, handler), disposable()) },
		commands: { register: (id, options) => (commands.set(id, options), disposable()) },
		chat: {
			getThread: async () => {
				if (denied) throw new Error("Missing chat:read permission");
			},
		},
		ui: {
			createStatusBarItem: () => alma.item,
			showNotification: (message, options) => alma.notices.push(options.type),
		},
	};
	return alma;
}

const tests = [];
const test = (name, run) => tests.push([name, run]);

try {
	copyFileSync(join(repo, "alma-plugin", "main.ts"), join(dir, "main.ts"));
	copyFileSync(join(repo, "paseo-plugin", "server", "turn.ts"), join(dir, "turn.ts"));
	for (const command of ["turn", "turn-start", "accepted"]) writeFileSync(join(dir, command), stub);
	process.chdir(dir);
	process.env.NEXT_PROMPT_BIN = process.execPath;
	await new Promise((listening) => api.listen(0, "127.0.0.1", listening));
	process.env.ALMA_PORT = String(api.address().port);
	const { activate, clipboardCommands, outcomeOf, readMessages, summarize } = await import(pathToFileURL(join(dir, "main.ts")).href);

	const copied = [];
	const start = (alma, copy = async (value) => (copied.push(value), true)) => activate(alma.context, copy);

	test("the manifest meets what Alma requires of one", () => {
		const manifest = JSON.parse(readFileSync(join(repo, "alma-plugin", "manifest.json"), "utf8"));
		assert.equal(manifest.id, "next-prompt");
		assert.match(manifest.version, /^\d+\.\d+\.\d+/);
		assert.equal(manifest.main, "main.ts");
		for (const key of ["name", "description", "author", "type"]) assert.ok(manifest[key], key);
		assert.ok(manifest.engines.alma);
		// chat:read because it reads conversations, notifications for the result of a click; nothing that writes.
		assert.deepEqual(manifest.permissions, ["chat:read", "notifications"]);
	});

	test("readMessages takes the reply after the last tool call and up to four turns", () => {
		const turn = readMessages([
			...[1, 2, 3, 4].flatMap((n) => [user(`q${n}`), assistant(text(`a${n}`))]),
			{ message: { role: "system", parts: [text("compacted")] } },
			{ message: { role: "user", parts: [{ type: "data-marker" }] } },
			user("run it"),
			assistant({ type: "step-start" }, text("Looking."), { type: "tool-bash" }, { type: "reasoning", text: "hm" }, text("All"), text("green.")),
		]);
		assert.equal(turn.prompt, "run it");
		assert.equal(turn.reply, "All\ngreen.");
		assert.deepEqual(turn.history.map((h) => h.content), ["q2", "a2", "q3", "a3", "q4", "a4", "run it", "All\ngreen."]);
		assert.equal(readMessages([]), null);
	});

	// Each kind alone, so that dropping any one rule fails.
	for (const [kind, automatic] of [
		["marked automated", user("go on", { metadata: { automated: true } })],
		["from a goal", user("go on", { metadata: { source: "goal" } })],
		["from an old scheduled task", user('[System Event - CronJob "daily"]: go on', { metadata: null })],
		["from an old recovery", user("[System: The app was restarted mid-task. Go on.", { metadata: null })],
	]) {
		test(`readMessages does not take a message ${kind} for the user's`, () => {
			const rows = [user("run it"), assistant(text("Started.")), automatic];
			const turn = readMessages([...rows, assistant(text("They pass."))]);
			assert.deepEqual(turn.history.map((h) => h.content), ["run it", "They pass."]);
			assert.equal(readMessages([...rows, assistant({ type: "tool-bash" })]).reply, "", "an earlier reply is not this one's");
		});
	}

	test("readMessages takes the answer a Gemini model hands to AttemptCompletion", () => {
		const done = { type: "tool-AttemptCompletion", input: { result: "Both files updated." } };
		assert.equal(readMessages([user("update both"), assistant(text("Finishing up."), done)]).reply, "Both files updated.");
	});

	test("outcomeOf separates cancelled and failed turns from completed ones", () => {
		assert.equal(outcomeOf({ content: "", finishReason: "cancelled" }), "cancelled");
		assert.equal(outcomeOf({ content: "", finishReason: "x", finishReasonNormalized: "error" }), "failed");
		assert.equal(outcomeOf({ content: "", finishReason: "end_turn", finishReasonNormalized: "stop" }), "completed");
		assert.equal(outcomeOf({ content: "" }), "completed");
	});

	test("summarize gives one bounded line and counts CJK as two columns", () => {
		assert.equal(summarize(" run\n the  tests "), "run the tests");
		assert.equal(summarize("abcdef", 4), "abcd…");
		assert.equal(summarize("继续跑测试", 4), "继续…");
		assert.equal(summarize("继续", 4), "继续");
	});

	test("clipboardCommands picks the platform's tools", () => {
		assert.deepEqual(clipboardCommands("darwin", {}).map(([c]) => c), ["/usr/bin/pbcopy"]);
		assert.deepEqual(clipboardCommands("win32", {}).map(([c]) => c), ["powershell.exe"]);
		assert.deepEqual(clipboardCommands("linux", {}).map(([c]) => c), ["xclip", "xsel", "wl-copy"]);
		assert.deepEqual(clipboardCommands("linux", { WAYLAND_DISPLAY: "w" }).map(([c]) => c), ["wl-copy", "xclip", "xsel"]);
	});

	test("a turn is reported and its suggestion shown; a click copies it, once, and reports it", async () => {
		const alma = fakeAlma();
		const plugin = start(alma);
		alma.open("t1");
		alma.fire("chat.message.willSend", { threadId: "t1" });
		await until(() => calls("turn-start").length === 1, "turn-start");
		suggest("run the\ntests", "stop-1");
		assert.equal(alma.finish("t1"), undefined, "the hook must not hand Alma a promise to wait for");
		await until(() => alma.shown, "the suggestion");
		assert.equal(alma.item.text, "✦ run the tests");
		assert.ok(alma.item.tooltip.startsWith("run the\ntests"));

		const { turn } = calls("turn").at(-1);
		assert.equal(turn.source, "alma");
		assert.equal(turn.sid, "t1");
		assert.deepEqual(turn.host, { host: "alma", provider: "p1", model: "m1", message_id: "a1" });
		assert.equal(turn.outcome, "completed");
		assert.equal(turn.prompt, "fix it");
		assert.equal(turn.assistant, "Fixed.");
		assert.equal(turn.started_at, calls("turn-start").at(-1).turn.ts);
		assert.equal(turn.cwd, dir);

		await Promise.all([alma.click(), alma.click()]);
		assert.equal(copied.at(-1), "run the\ntests");
		assert.equal(alma.shown, false);
		assert.deepEqual(alma.notices, ["success"]);
		await until(() => calls("accepted").length > 0, "accepted");
		await sleep(200);
		assert.deepEqual(calls("accepted").map((c) => c.args), [["accepted", "stop-1", "--via", "alma"]]);
		plugin.dispose();
	});

	// Finishes one turn of `conversation` and returns what the core was told.
	const reported = async (conversation, sid) => {
		const alma = fakeAlma(conversation);
		const plugin = start(alma);
		alma.open(sid);
		suggest("ok", `stop-${sid}`);
		alma.finish(sid);
		await until(() => alma.shown, "the suggestion");
		plugin.dispose();
		return calls("turn").at(-1).turn;
	};
	const contents = (turn) => turn.history.map((h) => h.content);

	test("subagent transcripts and compaction notices are left out, also after the reply", async () => {
		const rows = [
			user("fix it"),
			assistant(text("Fixed.")),
			{ ...row("sub", text("subagent notes")), parentToolCallId: "call_1" },
			{ ...row("c", text("Compacted 12 messages")), metadata: { isCompactionIndicator: true } },
		];
		for (const extra of [rows.slice(0, 3), [...rows.slice(0, 2), rows[3]]]) {
			assert.deepEqual(contents(await reported({ rows: extra }, "extra")), ["fix it", "Fixed."]);
		}
	});

	test("one request reads the end of the conversation", async () => {
		await reported({}, "a/b");
		assert.deepEqual(requests, ["/api/threads/a%2Fb?tail=60", "/api/workspaces/w1"]);
	});

	test("Alma up to 0.4.37 names its port in API_SERVER_PORT", async () => {
		const port = process.env.ALMA_PORT;
		delete process.env.ALMA_PORT;
		process.env.API_SERVER_PORT = port;
		try {
			assert.equal((await reported({}, "port")).prompt, "fix it");
		} finally {
			delete process.env.API_SERVER_PORT;
			process.env.ALMA_PORT = port;
		}
	});

	test("cwd is left out for a project on another machine, deleted since or slow to answer", async () => {
		for (const workspace of [{ path: "/srv/app", remoteHostId: "h1" }, { status: 404 }, { delay: 3000 }]) {
			const before = Date.now();
			assert.equal((await reported({ workspace }, "elsewhere")).cwd, undefined);
			assert.ok(Date.now() - before < 2500, "the project held up the prediction");
		}
	});

	for (const [name, conversation, warnings] of [
		["an incognito conversation", { thread: { isIncognito: true } }, 0],
		["a conversation now on another branch", { rows: [user("fix it"), row("a2", text("Other."))] }, 0],
		["a conversation with a message sent since", { rows: [user("fix it"), assistant(text("Fixed.")), user("also b")] }, 0],
		["a conversation only Alma has been writing in", { rows: [user("go on", { metadata: { source: "loop" } }), assistant(text("Fixed."))] }, 0],
		["a conversation Alma fails to return", { thread: { status: 500 } }, 1],
		["an answer about another conversation", { thread: { id: "other" } }, 1],
		["an answer without messages", { thread: { messages: undefined } }, 1],
		["a redirect", { thread: { status: 302, headers: { location: "/api/threads/none" } } }, 1],
	]) {
		test(`${name} is not predicted`, async () => {
			const alma = fakeAlma(conversation);
			const plugin = start(alma);
			const before = calls("turn").length;
			alma.open("none");
			alma.finish("none");
			await until(() => requests.length > 0, "the read");
			await sleep(300);
			assert.equal(calls("turn").length, before);
			assert.equal(alma.shown, false);
			assert.equal(alma.warnings.length, warnings);
			assert.equal(requests.length, 1);
			plugin.dispose();
		});
	}

	test("nothing is read without the chat:read permission", async () => {
		const alma = fakeAlma({ denied: true });
		const plugin = start(alma);
		const before = calls("turn").length;
		alma.open("denied");
		alma.finish("denied");
		await until(() => alma.warnings.length > 0, "the refusal");
		await sleep(300);
		assert.deepEqual(requests, []);
		assert.equal(calls("turn").length, before);
		plugin.dispose();
	});

	test("a failed copy keeps the suggestion and reports nothing", async () => {
		const alma = fakeAlma();
		const plugin = start(alma, async () => false);
		const before = calls("accepted").length;
		alma.open("t2");
		suggest("deploy", "stop-2");
		alma.finish("t2");
		await until(() => alma.shown, "the suggestion");
		await alma.click();
		assert.equal(alma.shown, true);
		assert.deepEqual(alma.notices, ["error"]);
		await sleep(200);
		assert.equal(calls("accepted").length, before);
		plugin.dispose();
	});

	test("each conversation shows its own suggestion", async () => {
		const alma = fakeAlma();
		const plugin = start(alma);
		alma.open("a");
		alma.open("b");
		suggest("for a", "stop-a");
		const before = calls("turn").length;
		alma.finish("a");
		await until(() => calls("turn").length > before, "the prediction");
		await sleep(300);
		assert.equal(alma.shown, false, "b is on screen");
		alma.open("a");
		assert.equal(alma.shown, true);
		assert.equal(alma.item.text, "✦ for a");
		alma.open("b");
		assert.equal(alma.shown, false);
		alma.fire("thread.deleted", { threadId: "a" });
		alma.open("a");
		assert.equal(alma.shown, false);
		plugin.dispose();
	});

	test("sending a message clears the suggestion and drops a prediction still running", async () => {
		const alma = fakeAlma();
		const plugin = start(alma);
		alma.open("t3");
		suggest("old", "stop-3");
		alma.finish("t3");
		await until(() => alma.shown, "the suggestion");
		alma.fire("chat.message.willSend", { threadId: "t3" });
		assert.equal(alma.shown, false);

		suggest("late", "stop-4", 400);
		const before = calls("turn").length;
		alma.finish("t3");
		await until(() => calls("turn").length > before, "the prediction");
		alma.fire("chat.message.willSend", { threadId: "t3" });
		await sleep(700);
		assert.equal(alma.shown, false);
		assert.deepEqual(alma.warnings, [], "an aborted prediction is not an error");
		plugin.dispose();
	});

	test("clear, and a turn in a conversation nobody opened, show nothing", async () => {
		const alma = fakeAlma();
		const plugin = start(alma);
		alma.open("t4");
		reply({ type: "clear", session: "t4", reason: "filtered" });
		let before = calls("turn").length;
		alma.finish("t4");
		await until(() => calls("turn").length > before, "the prediction");
		await sleep(200);
		assert.equal(alma.shown, false);

		before = calls("turn").length;
		const starts = calls("turn-start").length;
		alma.fire("chat.message.willSend", { threadId: "telegram" });
		alma.finish("telegram");
		await sleep(300);
		assert.equal(calls("turn-start").length, starts);
		assert.equal(calls("turn").length, before);
		plugin.dispose();
	});

	test("without any thread.activated the replying conversation counts as open", async () => {
		const alma = fakeAlma();
		const plugin = start(alma);
		suggest("go on", "stop-5");
		alma.finish("t5");
		await until(() => alma.shown, "the suggestion");
		plugin.dispose();
	});

	test("dispose stops a running prediction and releases everything registered", async () => {
		const alma = fakeAlma();
		const plugin = start(alma);
		alma.open("t6");
		suggest("late", "stop-6", 400);
		const before = calls("turn").length;
		alma.finish("t6");
		await until(() => calls("turn").length > before, "the prediction");
		plugin.dispose();
		await sleep(700);
		assert.equal(alma.shown, false);
		assert.equal(alma.disposed, 6);
	});

	for (const [name, run] of tests) {
		try {
			await run();
			console.log(`PASS [alma] ${name}`);
		} catch (error) {
			failed++;
			console.log(`FAIL [alma] ${name}\n${error.stack}`);
		}
	}
} finally {
	api.close();
	process.chdir(startCwd);
	rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 });
}
process.exit(failed ? 1 : 0);
