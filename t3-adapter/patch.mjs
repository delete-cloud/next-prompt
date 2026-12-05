// T3 Code adapter for next-prompt: lets T3 Code's generic ACP adapter accept "next prompt" suggestions.
//
// T3 Code already shows suggestions in the composer (Settings > Labs > Suggest next prompt), but only its own
// adapters produce them. In the built server bundle this adds:
//   1. the client capability `_meta.lody.promptSuggestions: {version: 1}` to the ACP adapter's `initialize`;
//   2. in the ACP client library, a tap on incoming extension notifications that hands
//      `_lody/session/prompt_suggestion` to a small registry (plain JS, `globalThis.__nextPromptT3`);
//   3. in the ACP adapter, one line where a turn starts and one where it has settled, telling the registry about
//      them. When the turn completed, the registry turns the suggestion into T3 Code's own
//      `prompt_suggestion.updated` event for that turn, through the adapter's `emitProviderEvent`.
// The wire format is the one Lody uses, so np_acp_shim.py serves both hosts unchanged.
//
// The inserted code only calls the registry and names T3 Code's own source identifiers (`context`, `settledStatus`,
// `emitProviderEvent`, `driver`, `notification`); it borrows no bundler-generated name, so a new build has to change
// the code itself to break it. Every anchor must match exactly once; if anything is off, nothing is changed and
// `applied` is false (hook.mjs logs the reason and sends a notification).

const ADAPTER = "// ../../packages/provider-acp/src/server/adapter.ts";
const CLIENT = "// ../../packages/effect-acp/src/client.ts";
export const METHOD = "_lody/session/prompt_suggestion";
export const MARK = "next-prompt:t3-adapter";

// Per ACP session: the turn that just completed ({threadId, runId, emit, driver}) and a suggestion that came
// before T3 Code settled that turn. A returned Effect (from the adapter's emitProviderEvent) is for the caller to run.
export const REGISTRY = `
/* ${MARK}: registry for next-prompt suggestions (see next-prompt/t3-adapter). */
globalThis.__nextPromptT3 ??= (() => {
	const sessions = new Map();
	const state = (id) => {
		let s = sessions.get(id);
		if (s === undefined) sessions.set(id, s = { settled: null, pending: null });
		return s;
	};
	const emit = (s, text) => s.settled.emit({ type: "prompt_suggestion.updated", driver: s.settled.driver, threadId: s.settled.threadId, runId: s.settled.runId, text });
	return {
		started(id) {
			if (typeof id === "string") sessions.set(id, { settled: null, pending: null });
		},
		settled(id, turn, emitProviderEvent, driver) {
			if (typeof id !== "string") return null;
			const s = state(id);
			const pending = s.pending;
			s.pending = null;
			s.settled = turn === null ? null : { ...turn, emit: emitProviderEvent, driver };
			return s.settled !== null && pending !== null ? emit(s, pending) : null;
		},
		received(params) {
			const sessionId = params !== null && typeof params === "object" ? params.sessionId : undefined;
			const result = params !== null && typeof params === "object" ? params.result : undefined;
			if (typeof sessionId !== "string" || result === null || typeof result !== "object" || result.type !== "completed") return null;
			const text = typeof result.text === "string" ? result.text.trim() : "";
			const s = state(sessionId);
			if (text.length === 0) { s.pending = null; return null; }
			if (s.settled !== null) return emit(s, text);
			s.pending = text;
			return null;
		},
	};
})();
`;

const once = (text, re) => {
	const all = [...text.matchAll(new RegExp(re.source, re.flags.includes("g") ? re.flags : re.flags + "g"))];
	return all.length === 1 ? all[0] : null;
};

const sectionOf = (source, marker) => {
	const start = source.indexOf(marker);
	if (start < 0) return null;
	const next = source.indexOf("\n// ../../", start + marker.length);
	return { start, end: next < 0 ? source.length : next };
};

export function isAcpAdapterSource(source) {
	return source.includes(ADAPTER);
}

export function patchAcpAdapter(source) {
	const fail = (reason) => ({ source, applied: false, reason });
	if (source.includes(MARK)) return fail("already patched");
	const a = sectionOf(source, ADAPTER);
	if (a === null) return fail("ACP adapter section not found");
	const c = sectionOf(source, CLIENT);
	if (c === null) return fail("ACP client section not found");
	if (c.start < a.end && a.start < c.end) return fail("ACP sections overlap");
	const adapter = source.slice(a.start, a.end);
	const client = source.slice(c.start, c.end);

	const anchors = {
		capability: once(adapter, /\.\.\.flavor\.clientCapabilitiesMeta \? \{ _meta: flavor\.clientCapabilitiesMeta \} : \{\}/),
		started: once(adapter, /^([ \t]*)yield\* [\w$]+\(activeTurn, context\);\n/m),
		settled: once(adapter, /^([ \t]*)yield\* [\w$]+\(activeTurn, null\);\n/m),
		received: once(client, /^[ \t]*case "ExtNotification": \{\n([ \t]*)const handler = extNotificationHandlers\.get\(notification\.method\);\n/m),
	};
	const missing = Object.entries(anchors).filter(([, m]) => m === null).map(([name]) => name);
	if (missing.length > 0) return fail(`anchors not found: ${missing.join(", ")}`);
	const { capability, started, settled, received } = anchors;
	// The settled line must sit in finalizeTurn, after settledStatus, with the names the insert uses in scope.
	const finalize = adapter.indexOf("const finalizeTurn = ");
	const status = adapter.indexOf("const settledStatus = ", finalize);
	if (finalize < 0 || status < 0 || !(finalize < status && status < settled.index)) return fail("settled anchor is not inside finalizeTurn");
	for (const name of ["const emitProviderEvent = ", "const driver = flavor.driver;", "context.nativeThreadId", "context.input.runId"]) {
		if (!adapter.includes(name)) return fail(`expected name not found: ${name}`);
	}

	const tag = `/* ${MARK} */`;
	const adapterEdits = [
		{
			at: capability.index,
			remove: capability[0].length,
			insert: `_meta: { ...flavor.clientCapabilitiesMeta, lody: { promptSuggestions: { version: 1 } } } ${tag}`,
		},
		{
			at: started.index + started[0].length,
			remove: 0,
			insert: `${started[1]}globalThis.__nextPromptT3?.started(context.nativeThreadId); ${tag}\n`,
		},
		{
			at: settled.index + settled[0].length,
			remove: 0,
			insert:
				`${settled[1]}{ ${tag}\n` +
				`${settled[1]}\tconst __np = globalThis.__nextPromptT3?.settled(context.nativeThreadId, settledStatus === "completed" && context.input.runId != null ? { threadId: context.input.threadId, runId: context.input.runId } : null, emitProviderEvent, driver);\n` +
				`${settled[1]}\tif (__np) yield* __np;\n` +
				`${settled[1]}}\n`,
		},
	];
	let patchedAdapter = adapter;
	for (const e of adapterEdits.sort((x, y) => y.at - x.at)) patchedAdapter = patchedAdapter.slice(0, e.at) + e.insert + patchedAdapter.slice(e.at + e.remove);
	patchedAdapter = ADAPTER + REGISTRY + patchedAdapter.slice(ADAPTER.length);

	const indent = received[1];
	const tap =
		`${indent}if (notification.method === ${JSON.stringify(METHOD)} && globalThis.__nextPromptT3) { ${tag}\n` +
		`${indent}\tconst __np = globalThis.__nextPromptT3.received(notification.params);\n` +
		`${indent}\tif (__np) return __np;\n` +
		`${indent}}\n`;
	const at = received.index + received[0].length - received[0].split("\n").slice(-2)[0].length - 1;
	const patchedClient = client.slice(0, at) + tap + client.slice(at);

	const parts = [
		{ start: a.start, end: a.end, text: patchedAdapter },
		{ start: c.start, end: c.end, text: patchedClient },
	].sort((x, y) => y.start - x.start);
	let out = source;
	for (const p of parts) out = out.slice(0, p.start) + p.text + out.slice(p.end);
	return { source: out, applied: true, reason: "ok" };
}
