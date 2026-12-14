// The T3 Code patch (t3-adapter/patch.mjs): its registry's timing rules, all-or-nothing anchors on a synthetic
// bundle, and, when T3 Code is installed, the real server bundle.
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve as resolvePath } from "node:path";
import { pathToFileURL } from "node:url";
import vm from "node:vm";

const SRC = resolvePath(process.argv[2]);
const patchUrl = pathToFileURL(join(SRC, "t3-adapter", "patch.mjs")).href;
const hookUrl = pathToFileURL(join(SRC, "t3-adapter", "hook.mjs")).href;
const { isAcpAdapterSource, patchAcpAdapter, REGISTRY, MARK, METHOD, extractSyntaxError } = await import(patchUrl);
const hookMod = await import(hookUrl);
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
const conn1 = {};

np.started(conn1, "s1");
check(np.received(conn1, msg("s1", "提交吧")) === null, "a suggestion before the turn settles waits");
let out = np.settled(conn1, "s1", turn, emit, "devin");
check(out?.emitted?.text === "提交吧" && out.emitted.type === "prompt_suggestion.updated" && out.emitted.runId === "run-1" && out.emitted.driver === "devin",
	"settling a completed turn sends the waiting suggestion for that run");
out = np.received(conn1, msg("s1", "推送吧"));
check(out?.emitted?.text === "推送吧" && out.emitted.threadId === "thread-1", "a suggestion after the turn settled is sent at once");
np.started(conn1, "s1");
check(np.received(conn1, msg("s1", "x")) === null && np.settled(conn1, "s1", null, emit, "devin") === null, "a failed or cancelled turn sends nothing");
check(np.received(conn1, msg("s1", "late")) === null, "after a failed turn a suggestion only waits");
np.started(conn1, "s1");
check(np.settled(conn1, "s1", turn, emit, "devin") === null, "a new turn drops what was waiting");
np.started(conn1, "s2");
np.received(conn1, msg("s2", "a"));
np.received(conn1, msg("s2", ""));
check(np.settled(conn1, "s2", turn, emit, "agy") === null, "empty text withdraws a waiting suggestion");
check(np.received(conn1, { sessionId: "s1", result: { type: "failed" } }) === null && np.received(conn1, null) === null, "malformed params are ignored");
check(np.received(conn1, msg("other", "z")) === null, "a session never seen only waits");
check(np.received(null, msg("s1", "no-scope")) === null && np.settled(null, "s1", turn, emit, "devin") === null, "missing connection scope is ignored without global fallback");

// --- registry per-connection isolation (H7)
{
	const ig = {};
	vm.runInNewContext(REGISTRY, { globalThis: ig });
	const inp = ig.__nextPromptT3;
	const emitA = (event) => ({ sink: "A", emitted: event });
	const emitB = (event) => ({ sink: "B", emitted: event });
	const capsA = { _meta: inp.meta?.({ existing: "a" }, emitA) };
	const capsB = { _meta: inp.meta?.({ existing: "b" }, emitB) };
	check(
		capsA._meta && JSON.stringify(capsA._meta) === JSON.stringify({ existing: "a", lody: { promptSuggestions: { version: 1 } } }),
		"meta() tags scope non-enumerably without polluting serialized wire _meta",
	);
	inp.started(emitA, "shared-sess");
	inp.started(emitB, "shared-sess");
	check(inp.received(capsA, msg("shared-sess", "sug-A-pre")) === null, "connection A buffers pre-settle suggestion");
	check(inp.received(capsB, msg("shared-sess", "sug-B-pre")) === null, "connection B buffers pre-settle suggestion for same sessionId");
	const outB = inp.settled(emitB, "shared-sess", { threadId: "thread-B", runId: "run-B" }, emitB, "agent-B");
	check(
		outB?.sink === "B" && outB.emitted.driver === "agent-B" && outB.emitted.threadId === "thread-B" && outB.emitted.runId === "run-B" && outB.emitted.text === "sug-B-pre",
		"connection B settle emits only connection B suggestion",
	);
	const outA = inp.settled(emitA, "shared-sess", { threadId: "thread-A", runId: "run-A" }, emitA, "agent-A");
	check(
		outA?.sink === "A" && outA.emitted.driver === "agent-A" && outA.emitted.threadId === "thread-A" && outA.emitted.runId === "run-A" && outA.emitted.text === "sug-A-pre",
		"connection A settle emits only connection A suggestion without collision from B",
	);
	const postA = inp.received({ _meta: { ...capsA._meta } }, msg("shared-sess", "sug-A-post"));
	check(
		postA?.sink === "A" && postA.emitted.driver === "agent-A" && postA.emitted.threadId === "thread-A" && postA.emitted.runId === "run-A" && postA.emitted.text === "sug-A-post",
		"post-settle suggestion on connection A (even via shallow-spread _meta) routes only to connection A",
	);
	const postB = inp.received(capsB, msg("shared-sess", "sug-B-post"));
	check(
		postB?.sink === "B" && postB.emitted.driver === "agent-B" && postB.emitted.threadId === "thread-B" && postB.emitted.runId === "run-B" && postB.emitted.text === "sug-B-post",
		"post-settle suggestion on connection B routes only to connection B",
	);
}

// --- registry LRU cap (256 entries per connection)
{
	const lg = {};
	vm.runInNewContext(REGISTRY, { globalThis: lg });
	const lnp = lg.__nextPromptT3;
	const connA = {};
	const connB = {};
	lnp.started(connB, "lru-1");
	lnp.settled(connB, "lru-1", { threadId: "th-B", runId: "run-B" }, emit, "agent-B");
	for (let i = 0; i < 256; i++) {
		lnp.started(connA, `lru-${i}`);
		lnp.settled(connA, `lru-${i}`, { threadId: `th-${i}`, runId: `run-${i}` }, emit, "devin");
	}
	// Access lru-0 via received() to refresh its recency; lru-1 becomes the oldest on connA.
	const touched = lnp.received(connA, msg("lru-0", "touch"));
	check(touched?.emitted?.text === "touch", "LRU: refreshing oldest session emits while still cached");
	// Insert 257th session on connA; should evict lru-1 on connA, keeping lru-0, lru-256, and connB's lru-1.
	lnp.started(connA, "lru-256");
	lnp.settled(connA, "lru-256", { threadId: "th-256", runId: "run-256" }, emit, "devin");
	check(lnp.received(connA, msg("lru-1", "evicted")) === null, "LRU: 257th session evicts least-recently-used entry (lru-1)");
	check(lnp.received(connA, msg("lru-0", "still-cached"))?.emitted?.text === "still-cached", "LRU: recently accessed session (lru-0) survives eviction");
	check(lnp.received(connA, msg("lru-256", "newest"))?.emitted?.text === "newest", "LRU: newest session (lru-256) is retained");
	// Verify started()/settled() also refresh recency and cap holds across many insertions.
	lnp.started(connA, "lru-2");
	lnp.settled(connA, "lru-2", { threadId: "th-2", runId: "run-2" }, emit, "devin");
	for (let i = 257; i < 310; i++) {
		lnp.started(connA, `lru-${i}`);
		lnp.settled(connA, `lru-${i}`, { threadId: `th-${i}`, runId: `run-${i}` }, emit, "devin");
	}
	check(lnp.received(connA, msg("lru-3", "gone")) === null, "LRU: old sessions beyond 256 window are evicted");
	check(lnp.received(connA, msg("lru-2", "kept"))?.emitted?.text === "kept", "LRU: session refreshed via started()/settled() survives earlier evictions");
	const connBOut = lnp.received(connB, msg("lru-1", "still-alive-B"));
	check(
		connBOut?.emitted?.text === "still-alive-B" && connBOut.emitted.driver === "agent-B" && connBOut.emitted.threadId === "th-B",
		"LRU: eviction pressure on connection A never evicts connection B's sessions",
	);
}

// --- synthetic bundle
const client = `// ../../packages/effect-acp/src/client.ts
const makeAcpClient = () => {
	const extNotificationHandlers = new Map();
	let advertisedClientCapabilities;
	const dispatch = (notification) => {
		switch (notification._tag) {
			case "ExtNotification": {
				const handler = extNotificationHandlers.get(notification.method);
				if (handler) return handler(notification.params);
				return void_$1;
			}
		}
	};
	const agent = {
		initialize: (request) => {
			advertisedClientCapabilities = request.clientCapabilities ?? {};
			return null;
		},
	};
	return { dispatch, agent };
};
`;
const adapter = `// ../../packages/provider-acp/src/server/adapter.ts
const makeAcpAdapter = (flavor, events) => {
	const activeTurn = { cur: null };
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
	return { caps, start, finalizeTurn };
};
`;
const bundle = client + adapter + "// ../../packages/other/src/x.ts\nconst y = 1;\n";
let r = patchAcpAdapter(bundle);
check(r.applied && r.source.split(MARK).length - 1 === 5, "the synthetic bundle is patched at every anchor");
check(r.source.includes(`if (notification.method === ${JSON.stringify(METHOD)}`) && r.source.indexOf(METHOD) < r.source.indexOf("const handler"),
	"the tap runs before the registered handlers");
check(patchAcpAdapter(r.source).reason === "already patched", "a patched bundle is not patched twice");
{
	// Execute two concurrent unminified ACP adapter/client pairs reusing the exact same sessionId (H7).
	const runnable = r.source + "\nglobalThis.__out = { makeAcpClient, makeAcpAdapter };\n";
	const ctx = {
		void_$1: null,
		asVoid: null,
		offer$1: (events, event) => ({
			pipe: () => ({
				*[Symbol.iterator]() {
					events.push(event);
					yield event;
				},
			}),
		}),
		fnUntraced: (fn) => fn,
		set$2: (ref, val) => { ref.cur = val; return []; },
	};
	ctx.globalThis = ctx;
	vm.runInNewContext(runnable, ctx);
	const eventsA = [];
	const eventsB = [];
	const adapterA = ctx.__out.makeAcpAdapter({ driver: "agent-A", clientCapabilitiesMeta: { tag: "A" } }, eventsA);
	const adapterB = ctx.__out.makeAcpAdapter({ driver: "agent-B", clientCapabilitiesMeta: { tag: "B" } }, eventsB);
	const clientA = ctx.__out.makeAcpClient();
	const clientB = ctx.__out.makeAcpClient();
	clientA.agent.initialize({ clientCapabilities: { ...adapterA.caps } });
	clientB.agent.initialize({ clientCapabilities: { ...adapterB.caps } });
	const ctxA = { nativeThreadId: "shared-unmin", input: { threadId: "thread-A", runId: "run-A" } };
	const ctxB = { nativeThreadId: "shared-unmin", input: { threadId: "thread-B", runId: "run-B" } };
	[...adapterA.start(ctxA)];
	[...adapterB.start(ctxB)];
	check(clientA.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("shared-unmin", "A-pre") }) === null,
		"unminified H7: connection A buffers pre-settle suggestion");
	check(clientB.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("shared-unmin", "B-pre") }) === null,
		"unminified H7: connection B buffers pre-settle suggestion on same sessionId");
	[...adapterB.finalizeTurn(ctxB, "completed")];
	check(
		eventsB.length === 1 && eventsB[0].driver === "agent-B" && eventsB[0].threadId === "thread-B" && eventsB[0].runId === "run-B" && eventsB[0].text === "B-pre" && eventsA.length === 0,
		"unminified H7: settling B delivers only B's suggestion to B",
	);
	[...adapterA.finalizeTurn(ctxA, "completed")];
	check(
		eventsA.length === 1 && eventsA[0].driver === "agent-A" && eventsA[0].threadId === "thread-A" && eventsA[0].runId === "run-A" && eventsA[0].text === "A-pre" && eventsB.length === 1,
		"unminified H7: settling A delivers only A's suggestion to A without B overwrite",
	);
	const postA = clientA.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("shared-unmin", "A-post") });
	if (postA) [...postA];
	const postB = clientB.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("shared-unmin", "B-post") });
	if (postB) [...postB];
	check(
		eventsA.length === 2 && eventsA[1].driver === "agent-A" && eventsA[1].threadId === "thread-A" && eventsA[1].runId === "run-A" && eventsA[1].text === "A-post",
		"unminified H7: post-settle suggestion on A routes only to A",
	);
	check(
		eventsB.length === 2 && eventsB[1].driver === "agent-B" && eventsB[1].threadId === "thread-B" && eventsB[1].runId === "run-B" && eventsB[1].text === "B-post",
		"unminified H7: post-settle suggestion on B routes only to B",
	);
}
r = patchAcpAdapter(bundle.replace("yield* set$2(activeTurn, null);", "yield* set$2(activeTurn, undefined);"));
check(!r.applied && r.source === bundle.replace("yield* set$2(activeTurn, null);", "yield* set$2(activeTurn, undefined);") && /anchors not found: settled/.test(r.reason),
	"a missing anchor changes nothing and names it");
r = patchAcpAdapter(bundle.replace("advertisedClientCapabilities = request.clientCapabilities ?? {};", "void request;"));
check(!r.applied && /anchors not found: clientCapabilities/.test(r.reason), "a missing unminified clientCapabilities anchor changes nothing and names it");
r = patchAcpAdapter(adapter);
check(!r.applied && r.reason === "ACP client section not found", "without the ACP client the adapter is left alone");
r = patchAcpAdapter(bundle.replace("$2", "$9"));
check(r.applied, "bundler-renamed helpers do not matter");

// --- unminified CRLF bundle
{
	const crlfBundle = bundle.replace(/\n/g, "\r\n");
	const cr = patchAcpAdapter(crlfBundle);
	check(cr.applied && cr.source.split(MARK).length - 1 === 5, `unminified CRLF bundle is patched at every anchor (${cr.reason})`);
	check(
		cr.applied && cr.source.includes(`if (notification.method === ${JSON.stringify(METHOD)}`) && cr.source.indexOf(METHOD) < cr.source.indexOf("const handler"),
		"unminified CRLF bundle places tap before registered handlers",
	);
}

// --- synthetic minified bundle (rolldown / T3 Code Nightly)
const minBundle = `#!/usr/bin/env node
import { x } from "./dep.mjs";
const makeClient=()=>{let s=new Map,p;const dispatch=(e)=>{switch(e._tag){case\`ExtNotification\`:{let t=s.get(e.method);return t?t(e.params):u?u(e.method,e.params):K}}};const agent={initialize:e=>kc(()=>(p=e.clientCapabilities??{},null))};return{dispatch,agent}};
const AcpAdapterV2=(l,sink)=>{const E={cur:null},mt={},h=l.driver,emitProviderEvent=e=>{if(sink)sink.push(e);return[e]},caps={...l.clientCapabilitiesMeta?{_meta:l.clientCapabilitiesMeta}:{}};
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
	// Execute the patched minified code end-to-end in vm to verify capabilities, started, tap, settled, and H7 isolation.
	const runnable = r.source
		.replace(/^#!.*\n/, "")
		.replace(/^import .*\n/m, "")
		.replace(/^export \{ AcpAdapterV2 \};/m, "globalThis.__out = { AcpAdapterV2, makeClient };");
	const ctx = {
		u: null, K: null, jt: [],
		kc: (fn) => fn(),
		Z: (fn) => fn,
		ig: (ref, val) => { ref.cur = val; return []; },
		providerTurnPayload: () => ({}),
	};
	ctx.globalThis = ctx;
	vm.runInNewContext(runnable, ctx);
	const inst = ctx.__out.AcpAdapterV2({ driver: "devin", clientCapabilitiesMeta: { existing: true } });
	const cli = ctx.__out.makeClient();
	cli.agent.initialize({ clientCapabilities: { ...inst.caps } });
	check(inst.caps._meta?.existing === true && inst.caps._meta?.lody?.promptSuggestions?.version === 1,
		"minified patch advertises promptSuggestions capability alongside existing meta");
	const startGen = inst.start({ threadId: "t1", runId: "r1" }, "sess-min");
	let step = startGen.next();
	while (!step.done) step = startGen.next();
	const turnCtx = step.value;
	check(cli.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("sess-min", "跑测试") }) === null,
		"minified tap buffers pre-settle suggestion");
	const emitted = [...inst.qr(turnCtx, "completed")];
	const sug = emitted.find((ev) => ev?.type === "prompt_suggestion.updated");
	check(sug?.driver === "devin" && sug?.threadId === "t1" && sug?.runId === "r1" && sug?.text === "跑测试",
		"minified finalizeTurn emits buffered prompt_suggestion.updated");

	// Two concurrent minified adapter/client instances reusing the exact same sessionId (H7).
	const sinkA = [];
	const sinkB = [];
	const instA = ctx.__out.AcpAdapterV2({ driver: "agent-A", clientCapabilitiesMeta: { side: "A" } }, sinkA);
	const instB = ctx.__out.AcpAdapterV2({ driver: "agent-B", clientCapabilitiesMeta: { side: "B" } }, sinkB);
	const cliA = ctx.__out.makeClient();
	const cliB = ctx.__out.makeClient();
	cliA.agent.initialize({ clientCapabilities: { ...instA.caps } });
	cliB.agent.initialize({ clientCapabilities: { ...instB.caps } });
	const runGen = (gen) => {
		let s = gen.next();
		while (!s.done) s = gen.next();
		return s.value;
	};
	const turnA = runGen(instA.start({ threadId: "thread-A", runId: "run-A" }, "shared-min"));
	const turnB = runGen(instB.start({ threadId: "thread-B", runId: "run-B" }, "shared-min"));
	check(cliA.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("shared-min", "min-A-pre") }) === null,
		"minified H7: connection A buffers pre-settle suggestion");
	check(cliB.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("shared-min", "min-B-pre") }) === null,
		"minified H7: connection B buffers pre-settle suggestion on same sessionId");
	const sugBPre = [...instB.qr(turnB, "completed")].filter((ev) => ev?.type === "prompt_suggestion.updated");
	const sugAPre = [...instA.qr(turnA, "completed")].filter((ev) => ev?.type === "prompt_suggestion.updated");
	check(
		sugBPre.length === 1 && sugBPre[0].driver === "agent-B" && sugBPre[0].threadId === "thread-B" && sugBPre[0].runId === "run-B" && sugBPre[0].text === "min-B-pre",
		"minified H7: settling B emits only B's suggestion",
	);
	check(
		sugAPre.length === 1 && sugAPre[0].driver === "agent-A" && sugAPre[0].threadId === "thread-A" && sugAPre[0].runId === "run-A" && sugAPre[0].text === "min-A-pre",
		"minified H7: settling A emits only A's suggestion without B collision",
	);
	const postA = cliA.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("shared-min", "min-A-post") });
	const postB = cliB.dispatch({ _tag: "ExtNotification", method: METHOD, params: msg("shared-min", "min-B-post") });
	const sugEventsA = sinkA.filter((ev) => ev?.type === "prompt_suggestion.updated");
	const sugEventsB = sinkB.filter((ev) => ev?.type === "prompt_suggestion.updated");
	check(
		Array.isArray(postA) && postA[0]?.driver === "agent-A" && postA[0]?.threadId === "thread-A" && postA[0]?.runId === "run-A" && postA[0]?.text === "min-A-post" &&
			sugEventsA.length === 2 && sugEventsA.every((ev) => ev.driver === "agent-A" && ev.threadId === "thread-A" && ev.runId === "run-A"),
		"minified H7: post-settle suggestion on A delivers only to A with zero cross-driver/cross-thread bleed",
	);
	check(
		Array.isArray(postB) && postB[0]?.driver === "agent-B" && postB[0]?.threadId === "thread-B" && postB[0]?.runId === "run-B" && postB[0]?.text === "min-B-post" &&
			sugEventsB.length === 2 && sugEventsB.every((ev) => ev.driver === "agent-B" && ev.threadId === "thread-B" && ev.runId === "run-B"),
		"minified H7: post-settle suggestion on B delivers only to B with zero cross-driver/cross-thread bleed",
	);
}
r = patchAcpAdapter(minBundle.replace("if(yield*ig(E,null),", "if(yield*ig(E,void 0),"));
check(!r.applied && /anchors not found: settled/.test(r.reason), "a missing minified anchor changes nothing and names it");
r = patchAcpAdapter(minBundle.replace("p=e.clientCapabilities??{}", "void e"));
check(!r.applied && /anchors not found: clientCapabilities/.test(r.reason), "a missing minified clientCapabilities anchor changes nothing and names it");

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
	"\t\tyield* set$2(activeTurn, null);\n",
	"\t\tif (status === \"completed\")\n\t\tyield* set$2(activeTurn, null);\n\t\telse void 0;\n",
);
r = patchAcpAdapter(nonMinBraceless);
check(!r.applied && r.source === nonMinBraceless, "non-minified braceless if/else around settled clear is rejected unchanged");

// --- comments before settled clear
{
	const withLineComment = bundle.replace(
		"\t\tyield* set$2(activeTurn, null);\n",
		"\t\t// clear active turn\n\t\tyield* set$2(activeTurn, null);\n",
	);
	check(patchAcpAdapter(withLineComment).applied, "non-minified line comment before settled clear is accepted");

	const withTrailingLineComment = bundle.replace(
		"\t\tif (context.input.runId) {}\n",
		"\t\tif (context.input.runId) {} // trailing comment\n",
	);
	check(patchAcpAdapter(withTrailingLineComment).applied, "non-minified trailing line comment on previous line is accepted");

	const withBlockComment = bundle.replace(
		"\t\tyield* set$2(activeTurn, null);\n",
		"\t\t/* multi-line\n\t\t   // comment inside block\n\t\t*/\n\t\tyield* set$2(activeTurn, null);\n",
	);
	check(patchAcpAdapter(withBlockComment).applied, "non-minified multi-line block comment before settled clear is accepted");

	const withUrlString = bundle.replace(
		"\t\tif (context.input.runId) {}\n",
		'\t\tconst url = "https://example.com";\n\t\tif (context.input.runId) {}\n',
	);
	check(patchAcpAdapter(withUrlString).applied, "string literal with // before settled clear is accepted");

	const minWithBlockComment = minBundle.replace(
		"if(yield*ig(E,null),",
		"/* clear */if(yield*ig(E,null),",
	);
	check(patchAcpAdapter(minWithBlockComment).applied, "minified block comment before settled clear is accepted");

	const bracelessLineComment = bundle.replace(
		"\t\tyield* set$2(activeTurn, null);\n",
		'\t\tif (status === "completed") // only on completed\n\t\tyield* set$2(activeTurn, null);\n\t\telse void 0;\n',
	);
	r = patchAcpAdapter(bracelessLineComment);
	check(!r.applied && r.source === bracelessLineComment, "braceless if with line comment before settled clear is still rejected");

	const bracelessBlockSemi = bundle.replace(
		"\t\tyield* set$2(activeTurn, null);\n",
		'\t\tif (status === "completed") /* ; */\n\t\tyield* set$2(activeTurn, null);\n\t\telse void 0;\n',
	);
	r = patchAcpAdapter(bracelessBlockSemi);
	check(!r.applied && r.source === bracelessBlockSemi, "braceless if with /* ; */ comment before settled clear is still rejected");

	const bracelessLineCommentStarSlash = bundle.replace(
		"\t\tyield* set$2(activeTurn, null);\n",
		'\t\tif (status === "completed") // foo */\n\t\tyield* set$2(activeTurn, null);\n\t\telse void 0;\n',
	);
	r = patchAcpAdapter(bracelessLineCommentStarSlash);
	check(!r.applied && r.source === bracelessLineCommentStarSlash, "braceless if with // ... */ comment before settled clear is still rejected");
}

// --- hook.mjs: AppleScript sanitization and cross-platform alert resolution
check(typeof hookMod.sanitizeAppleScriptText === "function", "hook.mjs exports sanitizeAppleScriptText");
check(typeof hookMod.resolveAlertCommand === "function", "hook.mjs exports resolveAlertCommand");
if (typeof hookMod.sanitizeAppleScriptText === "function" && typeof hookMod.resolveAlertCommand === "function") {
	const { sanitizeAppleScriptText, resolveAlertCommand } = hookMod;
	const dirty = 'bad\nline\r\t\x00\x08\x0c\x1b\x7f"quoted"\\slash';
	const clean = sanitizeAppleScriptText(dirty);
	check(!/[\x00-\x1f\x7f]/.test(clean) && clean.includes('"quoted"\\slash'), `sanitizeAppleScriptText replaces all control chars (got ${JSON.stringify(clean)})`);

	const only = (...paths) => (p) => paths.includes(p);
	const macOsascript = resolveAlertCommand("title\n1", "reason\x00\x1b\x7f\r\nend", {
		platform: "darwin",
		env: {},
		isExecutable: only("/usr/bin/osascript"),
	});
	check(
		macOsascript !== null &&
			macOsascript[0] === "/usr/bin/osascript" &&
			macOsascript[1][0] === "-e" &&
			!/\\u00|\\[nrtbf]/.test(macOsascript[1][1]) &&
			macOsascript[1][1].includes("display notification"),
		`darwin osascript fallback sanitizes control chars (${macOsascript?.[1]?.[1]})`,
	);

	const macTn = resolveAlertCommand("t", "m", {
		platform: "darwin",
		env: {},
		isExecutable: only("/opt/homebrew/bin/terminal-notifier", "/usr/bin/osascript"),
	});
	check(
		macTn !== null && macTn[0] === "/opt/homebrew/bin/terminal-notifier" && macTn[1].includes("-group"),
		"darwin prefers terminal-notifier when available",
	);

	const linuxPath = resolveAlertCommand("t", "m", {
		platform: "linux",
		env: { PATH: "/custom/bin:/usr/local/bin" },
		isExecutable: only("/custom/bin/notify-send", "/opt/homebrew/bin/terminal-notifier", "/usr/bin/osascript"),
	});
	check(
		linuxPath !== null && linuxPath[0] === "/custom/bin/notify-send" && linuxPath[1][0] === "t" && linuxPath[1][1] === "m",
		"linux uses notify-send from PATH and never macOS tools",
	);

	const linuxFallback = resolveAlertCommand("t", "m", {
		platform: "linux",
		env: { PATH: "/empty" },
		isExecutable: only("/usr/bin/notify-send"),
	});
	check(
		linuxFallback !== null && linuxFallback[0] === "/usr/bin/notify-send",
		"linux falls back to /usr/bin/notify-send when not on PATH",
	);

	const linuxNone = resolveAlertCommand("t", "m", {
		platform: "linux",
		env: { PATH: "/empty" },
		isExecutable: only("/opt/homebrew/bin/terminal-notifier", "/usr/bin/osascript"),
	});
	check(linuxNone === null, "linux without notify-send skips alert cleanly instead of spawning macOS tools");

	const winNone = resolveAlertCommand("t", "m", {
		platform: "win32",
		env: { PATH: "C:\\Windows" },
		isExecutable: only("/opt/homebrew/bin/terminal-notifier", "/usr/bin/osascript", "/usr/bin/notify-send"),
	});
	check(winNone === null, "win32 without NEXT_PROMPT_NOTIFIER skips alert cleanly");

	const winOverride = resolveAlertCommand("t", "m", {
		platform: "win32",
		env: { NEXT_PROMPT_NOTIFIER: "C:\\notify.exe" },
		isExecutable: () => false,
	});
	check(
		winOverride !== null && winOverride[0] === "C:\\notify.exe" && winOverride[1][0] === "t" && winOverride[1][1] === "m",
		"NEXT_PROMPT_NOTIFIER override works on win32",
	);
}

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
			execFileSync(process.execPath, ["--import", hookUrl, binPath], {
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
