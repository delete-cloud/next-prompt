// The T3 Code patch (t3-adapter/patch.mjs): its registry's timing rules, all-or-nothing anchors on a synthetic
// bundle, and, when T3 Code is installed, the real server bundle.
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import vm from "node:vm";

const SRC = process.argv[2];
const { isAcpAdapterSource, patchAcpAdapter, REGISTRY, MARK, METHOD, extractSyntaxError } = await import(`file://${SRC}/t3-adapter/patch.mjs`);
const failures = [];
const check = (ok, what) => {
	console.log(`${ok ? "ok  " : "FAIL"} ${what}`);
	if (!ok) failures.push(what);
};

// --- registry
const g = {};
vm.runInNewContext(REGISTRY, { globalThis: g });
const np = g.__nextPromptT3;
const emit = (event) => ({ emitted: event });
const msg = (sessionId, text) => ({ sessionId, result: { type: "completed", text } });
const turn = { threadId: "thread-1", runId: "run-1" };

np.started("s1");
check(np.received(msg("s1", "提交吧")) === null, "a suggestion before the turn settles waits");
let out = np.settled("s1", turn, emit, "devin");
check(out?.emitted?.text === "提交吧" && out.emitted.type === "prompt_suggestion.updated" && out.emitted.runId === "run-1" && out.emitted.driver === "devin",
	"settling a completed turn sends the waiting suggestion for that run");
out = np.received(msg("s1", "推送吧"));
check(out?.emitted?.text === "推送吧" && out.emitted.threadId === "thread-1", "a suggestion after the turn settled is sent at once");
np.started("s1");
check(np.received(msg("s1", "x")) === null && np.settled("s1", null, emit, "devin") === null, "a failed or cancelled turn sends nothing");
check(np.received(msg("s1", "late")) === null, "after a failed turn a suggestion only waits");
np.started("s1");
check(np.settled("s1", turn, emit, "devin") === null, "a new turn drops what was waiting");
np.started("s2");
np.received(msg("s2", "a"));
np.received(msg("s2", ""));
check(np.settled("s2", turn, emit, "agy") === null, "empty text withdraws a waiting suggestion");
check(np.received({ sessionId: "s1", result: { type: "failed" } }) === null && np.received(null) === null, "malformed params are ignored");
check(np.received(msg("other", "z")) === null, "a session never seen only waits");

// --- synthetic bundle
const client = `// ../../packages/effect-acp/src/client.ts
const dispatch = (notification) => {
	switch (notification._tag) {
		case "ExtNotification": {
			const handler = extNotificationHandlers.get(notification.method);
			if (handler) return handler(notification.params);
			return void_$1;
		}
	}
};
`;
const adapter = `// ../../packages/provider-acp/src/server/adapter.ts
const driver = flavor.driver;
const emitProviderEvent = (event) => offer$1(events, event).pipe(asVoid);
const caps = { ...flavor.clientCapabilitiesMeta ? { _meta: flavor.clientCapabilitiesMeta } : {} };
const finalizeTurn = fnUntraced(function* (context, status) {
	const settledStatus = context.interrupted ? "interrupted" : status;
	if (context.input.runId) {}
	yield* set$2(activeTurn, null);
});
const start = fnUntraced(function* (context) {
	yield* set$2(activeTurn, context);
	void context.nativeThreadId;
});
`;
const bundle = client + adapter + "// ../../packages/other/src/x.ts\nconst y = 1;\n";
let r = patchAcpAdapter(bundle);
check(r.applied && r.source.split(MARK).length - 1 === 5, "the synthetic bundle is patched at every anchor");
check(r.source.includes(`if (notification.method === ${JSON.stringify(METHOD)}`) && r.source.indexOf(METHOD) < r.source.indexOf("const handler"),
	"the tap runs before the registered handlers");
check(patchAcpAdapter(r.source).reason === "already patched", "a patched bundle is not patched twice");
r = patchAcpAdapter(bundle.replace("yield* set$2(activeTurn, null);", "yield* set$2(activeTurn, undefined);"));
check(!r.applied && r.source === bundle.replace("yield* set$2(activeTurn, null);", "yield* set$2(activeTurn, undefined);") && /anchors not found: settled/.test(r.reason),
	"a missing anchor changes nothing and names it");
r = patchAcpAdapter(adapter);
check(!r.applied && r.reason === "ACP client section not found", "without the ACP client the adapter is left alone");
r = patchAcpAdapter(bundle.replace("$2", "$9"));
check(r.applied, "bundler-renamed helpers do not matter");

// --- synthetic minified bundle (rolldown / T3 Code Nightly)
const minBundle = `#!/usr/bin/env node
import { x } from "./dep.mjs";
const dispatch=(e)=>{switch(e._tag){case\`ExtNotification\`:{let t=s.get(e.method);return t?t(e.params):u?u(e.method,e.params):K}}};
const AcpAdapterV2=()=>{const h=l.driver,emitProviderEvent=e=>[e],caps={...l.clientCapabilitiesMeta?{_meta:l.clientCapabilitiesMeta}:{}};
const qr=Z(function*(e,t){if(e.finalized)return;let i=e.interrupted?\`interrupted\`:t;e.finalizedStatus=i,e.finalized=!0;yield*emitProviderEvent({type:\`turn.terminal\`,driver:h,threadId:e.input.threadId,runId:e.input.runId,id:e.nativeThreadId});if(yield*ig(E,null),yield*jt,i===\`completed\`){void 0}});
const scheduleDeferredFinalize=()=>{};
const start=Z(function*(e,n){let se={input:e,nativeThreadId:n};yield*ig(E,se),yield*ig(mt,!1);let pe=providerTurnPayload(se,\`running\`,null);yield*emitProviderEvent({type:\`provider_turn.updated\`,driver:h,threadId:e.threadId,providerTurn:pe});return se});
return {caps,start,qr};
};
export { AcpAdapterV2 };
//# sourceMappingURL=runtimeLayer-test.mjs.map
`;
check(isAcpAdapterSource(minBundle), "minified bundle is recognized as ACP adapter source");
r = patchAcpAdapter(minBundle);
check(r.applied && r.source.split(MARK).length - 1 === 5, "the minified synthetic bundle is patched at every anchor");
check(patchAcpAdapter(r.source).reason === "already patched", "a patched minified bundle is not patched twice");
check(r.source.trimEnd().endsWith("//# sourceMappingURL=runtimeLayer-test.mjs.map"), "minified patch preserves trailing sourceMappingURL");
{
	const minDir = mkdtempSync(join(tmpdir(), "next-prompt-t3-min-"));
	try {
		const out = join(minDir, "min.mjs");
		writeFileSync(out, r.source);
		let parsed = true;
		try { execFileSync(process.execPath, ["--check", out], { stdio: "ignore" }); } catch { parsed = false; }
		check(parsed, "the patched minified synthetic bundle parses");
	} finally {
		rmSync(minDir, { recursive: true, force: true });
	}
	// Execute the patched minified code end-to-end in vm to verify capabilities, started, tap, and settled.
	const runnable = r.source
		.replace(/^#!.*\n/, "")
		.replace(/^import .*\n/m, "")
		.replace(/^export \{ AcpAdapterV2 \};/m, "globalThis.__out = { AcpAdapterV2, dispatch };");
	const ctx = {
		s: new Map(), u: null, K: null, E: { cur: null }, mt: {}, jt: [],
		l: { driver: "devin", clientCapabilitiesMeta: { existing: true } },
		Z: (fn) => fn,
		ig: (ref, val) => { ref.cur = val; return []; },
		providerTurnPayload: () => ({}),
	};
	ctx.globalThis = ctx;
	vm.runInNewContext(runnable, ctx);
	const inst = ctx.__out.AcpAdapterV2();
	check(inst.caps._meta?.existing === true && inst.caps._meta?.lody?.promptSuggestions?.version === 1,
		"minified patch advertises promptSuggestions capability alongside existing meta");
	const startGen = inst.start({ threadId: "t1", runId: "r1" }, "sess-min");
	let step = startGen.next();
	while (!step.done) step = startGen.next();
	const turnCtx = step.value;
	check(ctx.__out.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("sess-min", "跑测试") }) === null,
		"minified tap buffers pre-settle suggestion");
	const emitted = [...inst.qr(turnCtx, "completed")];
	const sug = emitted.find((ev) => ev?.type === "prompt_suggestion.updated");
	check(sug?.driver === "devin" && sug?.threadId === "t1" && sug?.runId === "r1" && sug?.text === "跑测试",
		"minified finalizeTurn emits buffered prompt_suggestion.updated");
}
r = patchAcpAdapter(minBundle.replace("if(yield*ig(E,null),", "if(yield*ig(E,void 0),"));
check(!r.applied && /anchors not found: settled/.test(r.reason), "a missing minified anchor changes nothing and names it");

// Braceless control-flow branches around settled clear must be rejected rather than emitting broken syntax.
const bracelessIfElse = minBundle.replace(
	"if(yield*ig(E,null),yield*jt,i===`completed`){void 0}",
	"if(i===`completed`)yield*ig(E,null);else void 0",
);
r = patchAcpAdapter(bracelessIfElse);
check(!r.applied && r.source === bracelessIfElse, "minified braceless if/else around settled clear is rejected unchanged");

const elseIfComma = minBundle.replace(
	"if(yield*ig(E,null),yield*jt,i===`completed`){void 0}",
	"if(e.interrupted)void 0;else if(yield*ig(E,null),yield*jt,i===`completed`){void 0}",
);
r = patchAcpAdapter(elseIfComma);
check(!r.applied && r.source === elseIfComma, "minified else-if comma around settled clear is rejected unchanged");

const nonMinBraceless = bundle.replace(
	"\tyield* set$2(activeTurn, null);\n",
	"\tif (status === \"completed\")\n\tyield* set$2(activeTurn, null);\n\telse void 0;\n",
);
r = patchAcpAdapter(nonMinBraceless);
check(!r.applied && r.source === nonMinBraceless, "non-minified braceless if/else around settled clear is rejected unchanged");

// --- Windows CRLF stderr sanitization in validatePatchedModule
check(typeof extractSyntaxError === "function", "extractSyntaxError helper is exported");
if (typeof extractSyntaxError === "function") {
	const crlfSyntax = "file:///x.mjs:1\r\nconst =;\r\n      ^\r\n\r\n  SyntaxError: Unexpected token '='  \r\n    at foo\r\n";
	const gotSyntax = extractSyntaxError(Buffer.from(crlfSyntax, "utf8"), "fallback");
	check(gotSyntax === "SyntaxError: Unexpected token '='", `CRLF SyntaxError trimmed without CR (got ${JSON.stringify(gotSyntax)})`);
	const gotFirst = extractSyntaxError("  first line  \r\nsecond line\r\n", "fallback");
	check(gotFirst === "first line", `CRLF first-line fallback trimmed without CR (got ${JSON.stringify(gotFirst)})`);
	check(extractSyntaxError(" \r\n ", "fallback") === "fallback", "empty CRLF stderr uses fallback");
}

// --- hook.mjs: missing notifier binary (ENOENT) must not crash the T3 server
{
	const hookDir = mkdtempSync(join(tmpdir(), "next-prompt-t3-hook-"));
	try {
		const distDir = join(hookDir, "apps", "server", "dist");
		const stateDir = join(hookDir, "state");
		mkdirSync(distDir, { recursive: true });
		writeFileSync(join(distDir, "runtimeLayer-broken.mjs"), "export const AcpAdapterV2 = () => ({ clientCapabilitiesMeta: {} });\n");
		const binPath = join(distDir, "bin.mjs");
		writeFileSync(binPath, 'import "./runtimeLayer-broken.mjs";\nawait new Promise((r) => setTimeout(r, 150));\n');
		const env = {
			...process.env,
			NEXT_PROMPT_NOTIFIER: join(hookDir, "definitely-missing-notifier-bin"),
			NEXT_PROMPT_T3_STATE: stateDir,
		};
		delete env.NEXT_PROMPT_DISABLE;
		delete env.NP_SHADOW_DISABLE;
		let hookCrashed = false;
		let crashDetail = "";
		try {
			execFileSync(process.execPath, ["--import", `file://${SRC}/t3-adapter/hook.mjs`, binPath], {
				env,
				stdio: ["ignore", "pipe", "pipe"],
				timeout: 5000,
			});
		} catch (err) {
			hookCrashed = true;
			crashDetail = String(err?.stderr || err?.message || err);
		}
		check(!hookCrashed, `hook.mjs survives ENOENT notifier spawn without crashing server${crashDetail ? " (" + crashDetail.trim().split(/\r?\n/)[0] + ")" : ""}`);
		const hookLogPath = join(stateDir, "hook.log");
		const hookLog = existsSync(hookLogPath) ? readFileSync(hookLogPath, "utf8") : "";
		check(hookLog.includes("NOT patched") && hookLog.includes("alert spawn failed"), "hook.mjs logs NOT patched and notifier spawn error");
	} finally {
		rmSync(hookDir, { recursive: true, force: true });
	}
}

// --- the installed T3 Code, if any
const app = process.env.NEXT_PROMPT_T3_APP || "/Applications/T3 Code (Nightly).app";
const bin = join(app, "Contents/MacOS", app.split("/").pop().replace(/\.app$/, ""));
if (existsSync(bin)) {
	const dir = mkdtempSync(join(tmpdir(), "next-prompt-t3-"));
	try {
		execFileSync(bin, ["-e", `const fs=require("fs"),p=require("path");const d=process.argv[1]+"/Contents/Resources/app.asar/apps/server/dist";for(const n of fs.readdirSync(d).filter(n=>/^runtimeLayer-.*\\.mjs$/.test(n)))fs.writeFileSync(p.join(process.argv[2],n),fs.readFileSync(p.join(d,n)))`, app, dir],
			{ env: { ...process.env, ELECTRON_RUN_AS_NODE: "1" }, stdio: "ignore" });
		const files = readdirSync(dir).map((n) => readFileSync(join(dir, n), "utf8")).filter((s) => isAcpAdapterSource(s));
		r = files.length === 1 ? patchAcpAdapter(files[0]) : { applied: false, reason: `${files.length} candidate files` };
		check(r.applied, `the installed T3 Code server bundle is patched (${r.reason})`);
		if (r.applied) {
			const out = join(dir, "patched.mjs");
			writeFileSync(out, r.source);
			let parsed = true;
			try { execFileSync(process.execPath, ["--check", out], { stdio: "ignore" }); } catch { parsed = false; }
			check(parsed, "the patched bundle parses");
		}
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
} else {
	console.log("skip T3 Code not installed");
}

console.log(failures.length ? `\n${failures.length} FAILED` : "\nALL PASSED");
process.exit(failures.length ? 1 : 0);
