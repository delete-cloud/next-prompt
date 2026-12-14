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
// The wire format is the one Lody uses, so `next-prompt acp-shim` serves both hosts unchanged.
//
// The inserted code only calls the registry and names T3 Code's own source identifiers (`context`, `settledStatus`,
// `emitProviderEvent`, `driver`, `notification`); it borrows no bundler-generated name, so a new build has to change
// the code itself to break it. Every anchor must match exactly once; if anything is off, nothing is changed and
// `applied` is false (hook.mjs logs the reason and sends a notification).

import { execFileSync } from "node:child_process";
import vm from "node:vm";

const ADAPTER = "// ../../packages/provider-acp/src/server/adapter.ts";
const CLIENT = "// ../../packages/effect-acp/src/client.ts";
export const METHOD = "_lody/session/prompt_suggestion";
export const MARK = "next-prompt:t3-adapter";

// Per ACP connection (WeakMap keyed by adapter/connection scope) and per ACP session (256-entry LRU Map):
// the turn that just completed ({threadId, runId, emit, driver}) and a suggestion that came before T3 Code
// settled that turn. A returned Effect (from the adapter's emitProviderEvent) is for the caller to run.
export const REGISTRY = `
/* ${MARK}: registry for next-prompt suggestions (see next-prompt/t3-adapter). */
globalThis.__nextPromptT3 ??= (() => {
	const MAX_SESSIONS = 256;
	const META_SCOPE = Symbol("next-prompt:scope");
	const scopes = new WeakMap();
	const isScope = (v) => v !== null && (typeof v === "object" || typeof v === "function");
	const resolveScope = (v) => {
		if (!isScope(v)) return null;
		const fromMeta = v._meta;
		if (isScope(fromMeta)) {
			if (isScope(fromMeta[META_SCOPE])) return fromMeta[META_SCOPE];
			if (isScope(fromMeta.lody) && isScope(fromMeta.lody[META_SCOPE])) return fromMeta.lody[META_SCOPE];
		}
		if (isScope(v[META_SCOPE])) return v[META_SCOPE];
		if (isScope(v.lody) && isScope(v.lody[META_SCOPE])) return v.lody[META_SCOPE];
		return v;
	};
	const sessionsFor = (rawScope) => {
		const scope = resolveScope(rawScope);
		if (scope === null) return null;
		let sessions = scopes.get(scope);
		if (sessions === undefined) {
			sessions = new Map();
			scopes.set(scope, sessions);
		}
		return sessions;
	};
	const touch = (sessions, id, s) => {
		sessions.delete(id);
		sessions.set(id, s);
		while (sessions.size > MAX_SESSIONS) {
			const oldest = sessions.keys().next().value;
			if (oldest === undefined) break;
			sessions.delete(oldest);
		}
		return s;
	};
	const state = (sessions, id) => {
		const s = sessions.get(id);
		return touch(sessions, id, s === undefined ? { settled: null, pending: null } : s);
	};
	const emit = (s, text) => s.settled.emit({ type: "prompt_suggestion.updated", driver: s.settled.driver, threadId: s.settled.threadId, runId: s.settled.runId, text });
	return {
		meta(base, scope) {
			const lody = { promptSuggestions: { version: 1 } };
			const out = { ...base, lody };
			if (isScope(scope)) {
				Object.defineProperty(out, META_SCOPE, { value: scope });
				Object.defineProperty(lody, META_SCOPE, { value: scope });
			}
			return out;
		},
		started(scope, id) {
			if (typeof id !== "string") return;
			const sessions = sessionsFor(scope);
			if (sessions !== null) touch(sessions, id, { settled: null, pending: null });
		},
		settled(scope, id, turn, emitProviderEvent, driver) {
			if (typeof id !== "string") return null;
			const sessions = sessionsFor(scope);
			if (sessions === null) return null;
			const s = state(sessions, id);
			const pending = s.pending;
			s.pending = null;
			s.settled = turn === null ? null : { ...turn, emit: emitProviderEvent, driver };
			return s.settled !== null && pending !== null ? emit(s, pending) : null;
		},
		received(scope, params) {
			const sessionId = params !== null && typeof params === "object" ? params.sessionId : undefined;
			const result = params !== null && typeof params === "object" ? params.result : undefined;
			if (typeof sessionId !== "string" || result === null || typeof result !== "object" || result.type !== "completed") return null;
			const sessions = sessionsFor(scope);
			if (sessions === null) return null;
			const text = typeof result.text === "string" ? result.text.trim() : "";
			const s = state(sessions, sessionId);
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

const escapeRe = (text) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

const CLIENT_CAPS_RE =
	/\binitialize(?:\s*:\s*(?:\(?([\w$]+)\)?\s*=>|function\s*\(\s*([\w$]+)\s*\)\s*\{)|\s*\(\s*([\w$]+)\s*\)\s*\{)[\s\S]{0,240}?\b([\w$]+)\s*=\s*([\w$]+)\.clientCapabilities\s*\?\?\s*\{\s*\}/g;

function findClientCapabilitiesVar(text) {
	const matches = [];
	for (const m of text.matchAll(CLIENT_CAPS_RE)) {
		const reqVar = m[1] || m[2] || m[3];
		if (reqVar === m[5]) matches.push(m[4]);
	}
	return matches.length === 1 ? matches[0] : null;
}

const isMinifiedAcpAdapterSource = (source) =>
	source.includes("AcpAdapterV2") && source.includes("clientCapabilitiesMeta");

export function isAcpAdapterSource(source) {
	return source.includes(ADAPTER) || isMinifiedAcpAdapterSource(source);
}

export function extractSyntaxError(stderr, fallback = "") {
	const text = stderr ? String(stderr).trim() : "";
	if (!text) return fallback;
	const lines = text.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
	const firstLine = lines.find((line) => /SyntaxError/.test(line)) || lines[0];
	return firstLine || fallback;
}

function validatePatchedModule(source) {
	if (typeof vm.SourceTextModule === "function") {
		try {
			new vm.SourceTextModule(source);
			return null;
		} catch (err) {
			return err?.message || String(err);
		}
	}
	try {
		const env = { ...process.env, ELECTRON_RUN_AS_NODE: "1" };
		delete env.NODE_OPTIONS;
		execFileSync(process.execPath, ["--input-type=module", "--check"], {
			input: source,
			env,
			stdio: ["pipe", "ignore", "pipe"],
			maxBuffer: 1024 * 1024,
			timeout: 10000,
		});
		return null;
	} catch (err) {
		return extractSyntaxError(err?.stderr, err?.message || String(err));
	}
}

const REGEX_PRECEDING_KEYWORDS = new Set([
	"return", "throw", "case", "else", "do", "yield", "await", "typeof", "void", "delete", "in", "of", "instanceof", "new",
]);

function lastCodeChar(before) {
	let last = "";
	let i = 0;
	const n = before.length;
	let canStartRegex = true;
	const templateBraces = [];

	const scanTemplateTail = () => {
		while (i < n) {
			const c = before[i];
			if (c === "\\") {
				i += 2;
				continue;
			}
			if (c === "`") {
				i++;
				last = "`";
				canStartRegex = false;
				return;
			}
			if (c === "$" && before[i + 1] === "{") {
				i += 2;
				templateBraces.push(0);
				last = "{";
				canStartRegex = true;
				return;
			}
			i++;
		}
		last = "";
	};

	while (i < n) {
		const ch = before[i];
		const next = before[i + 1];
		if (ch === " " || ch === "\t" || ch === "\r" || ch === "\n" || ch === "\f" || ch === "\v") {
			i++;
			continue;
		}
		if (ch === "/" && next === "/") {
			i += 2;
			while (i < n && before[i] !== "\n") i++;
			continue;
		}
		if (ch === "/" && next === "*") {
			const close = before.indexOf("*/", i + 2);
			if (close < 0) return "";
			i = close + 2;
			continue;
		}
		if (ch === "'" || ch === '"') {
			const quote = ch;
			i++;
			while (i < n) {
				if (before[i] === "\\") {
					i += 2;
					continue;
				}
				if (before[i] === quote) {
					i++;
					break;
				}
				i++;
			}
			last = quote;
			canStartRegex = false;
			continue;
		}
		if (ch === "`") {
			i++;
			scanTemplateTail();
			continue;
		}
		if (ch === "/" && canStartRegex) {
			i++;
			let inClass = false;
			while (i < n && before[i] !== "\n") {
				if (before[i] === "\\") {
					i += 2;
					continue;
				}
				if (before[i] === "[") inClass = true;
				else if (before[i] === "]") inClass = false;
				else if (before[i] === "/" && !inClass) {
					i++;
					break;
				}
				i++;
			}
			last = "/";
			canStartRegex = false;
			continue;
		}
		if (/[A-Za-z_$]/.test(ch)) {
			const start = i;
			i++;
			while (i < n && /[A-Za-z0-9_$]/.test(before[i])) i++;
			const word = before.slice(start, i);
			last = word[word.length - 1];
			canStartRegex = REGEX_PRECEDING_KEYWORDS.has(word);
			continue;
		}
		if (/[0-9]/.test(ch)) {
			i++;
			while (i < n && /[0-9A-Za-z_.]/.test(before[i])) i++;
			last = before[i - 1];
			canStartRegex = false;
			continue;
		}
		if (ch === "{" && templateBraces.length > 0) {
			templateBraces[templateBraces.length - 1]++;
			last = "{";
			canStartRegex = true;
			i++;
			continue;
		}
		if (ch === "}" && templateBraces.length > 0) {
			i++;
			if (templateBraces[templateBraces.length - 1] > 0) {
				templateBraces[templateBraces.length - 1]--;
				last = "}";
				canStartRegex = true;
			} else {
				templateBraces.pop();
				scanTemplateTail();
			}
			continue;
		}
		last = ch;
		canStartRegex = !(ch === ")" || ch === "]");
		i++;
	}
	return last;
}

function hasStatementListBoundary(before) {
	const prev = lastCodeChar(before);
	return prev === "{" || prev === ";" || prev === "}";
}

function appendRegistry(source) {
	const block = `\n${REGISTRY.trim()}\n`;
	const mapIdx = source.lastIndexOf("\n//# sourceMappingURL=");
	if (mapIdx >= 0) {
		return source.slice(0, mapIdx) + block + source.slice(mapIdx + 1);
	}
	return source + block;
}

function patchMinifiedAcpAdapter(source, fail) {
	const capability = once(source, /\.\.\.([\w$]+)\.clientCapabilitiesMeta\s*\?\s*\{\s*_meta:\s*\1\.clientCapabilitiesMeta\s*\}\s*:\s*\{\s*\}/);
	const started = once(
		source,
		/yield\*\s*([\w$]+)\(([\w$]+),([\w$]+)\),yield\*\s*\1\([\w$]+,!1\);(let\s+[\w$]+=providerTurnPayload\(\3,(?:`running`|"running"|'running'),null\);yield\*emitProviderEvent\(\{type:(?:`provider_turn\.updated`|"provider_turn\.updated"|'provider_turn\.updated'),driver:([\w$]+),)/,
	);
	const settledHeader = once(source, /([\w$]+)\.finalizedStatus=([\w$]+),\1\.finalized=!0;/);
	const received = once(
		source,
		/(case(?:`ExtNotification`|"ExtNotification"|'ExtNotification'):\{\s*)((?:let|const)\s+[\w$]+=[\w$]+\.get\(([\w$]+)\.method\);)/,
	);
	const clientCapsVar =
		received === null ? null : findClientCapabilitiesVar(source.slice(received.index, Math.min(source.length, received.index + 16000)));

	const missing = [];
	if (capability === null) missing.push("capability");
	if (started === null) missing.push("started");
	if (settledHeader === null) missing.push("settled");
	if (received === null) missing.push("received");
	if (received !== null && clientCapsVar === null) missing.push("clientCapabilities");
	if (missing.length > 0) return fail(`anchors not found: ${missing.join(", ")}`);

	const [, flavor] = capability;
	const [, refSet, activeTurn, turnCtx, startedTail, driver] = started;
	const [, ctx, statusVar] = settledHeader;
	const [, caseHead, getStmt, notif] = received;
	if (clientCapsVar === notif) return fail("clientCapabilities variable shadowed by notification parameter");

	const finWindow = source.slice(settledHeader.index, Math.min(source.length, settledHeader.index + 8000));
	const stopAt = finWindow.indexOf("scheduleDeferredFinalize");
	const finSlice = stopAt > 0 ? finWindow.slice(0, stopAt) : finWindow;

	const clearRe = new RegExp(`(if\\()?yield\\*\\s*${escapeRe(refSet)}\\(${escapeRe(activeTurn)},null\\)([,;])`);
	const settledClear = once(finSlice, clearRe);
	if (settledClear === null) return fail("anchors not found: settled");
	if (!hasStatementListBoundary(finSlice.slice(0, settledClear.index))) {
		return fail("settled anchor is inside an unsupported control-flow branch");
	}

	for (const expected of [`${ctx}.nativeThreadId`, `${ctx}.input.threadId`, `${ctx}.input.runId`, "emitProviderEvent", `driver:${driver}`]) {
		if (!finSlice.includes(expected)) return fail(`expected name not found: ${expected}`);
	}
	if (!source.slice(Math.max(0, started.index - 3500), started.index).includes("nativeThreadId:")) {
		return fail("expected name not found: nativeThreadId");
	}

	const tag = `/* ${MARK} */`;
	const settledExpr =
		`{${tag}const __np=globalThis.__nextPromptT3?.settled(emitProviderEvent,${ctx}.nativeThreadId,` +
		`${statusVar}==="completed"&&${ctx}.input.runId!=null?{threadId:${ctx}.input.threadId,runId:${ctx}.input.runId}:null,` +
		`emitProviderEvent,${driver});if(__np)yield*__np;}`;

	let settledInsert;
	if (settledClear[1] === "if(" && settledClear[2] === ",") {
		settledInsert = `yield*${refSet}(${activeTurn},null);${settledExpr}if(`;
	} else if (!settledClear[1] && settledClear[2] === ";") {
		settledInsert = `${settledClear[0]}${settledExpr}`;
	} else {
		return fail("settled anchor has unexpected statement wrapper");
	}

	const startedInsertAt = started.index + started[0].length - startedTail.length;
	const edits = [
		{
			at: capability.index,
			remove: capability[0].length,
			insert: `_meta:globalThis.__nextPromptT3?globalThis.__nextPromptT3.meta(${flavor}.clientCapabilitiesMeta,emitProviderEvent):{...${flavor}.clientCapabilitiesMeta,lody:{promptSuggestions:{version:1}}}${tag}`,
		},
		{
			at: startedInsertAt,
			remove: 0,
			insert: `globalThis.__nextPromptT3?.started(emitProviderEvent,${turnCtx}.nativeThreadId);${tag}`,
		},
		{
			at: settledHeader.index + settledClear.index,
			remove: settledClear[0].length,
			insert: settledInsert,
		},
		{
			at: received.index,
			remove: received[0].length,
			insert:
				`${caseHead}if(${notif}.method===${JSON.stringify(METHOD)}&&globalThis.__nextPromptT3){${tag}` +
				`const __np=globalThis.__nextPromptT3.received(${clientCapsVar},${notif}.params);if(__np)return __np;}${getStmt}`,
		},
	];
	let out = source;
	for (const e of edits.sort((x, y) => y.at - x.at)) {
		out = out.slice(0, e.at) + e.insert + out.slice(e.at + e.remove);
	}
	const patched = appendRegistry(out);
	const syntaxErr = validatePatchedModule(patched);
	if (syntaxErr !== null) return fail(`patched module failed syntax check: ${syntaxErr}`);
	return { source: patched, applied: true, reason: "ok" };
}

export function patchAcpAdapter(source) {
	const fail = (reason) => ({ source, applied: false, reason });
	if (source.includes(MARK)) return fail("already patched");
	if (!source.includes(ADAPTER) && isMinifiedAcpAdapterSource(source)) {
		return patchMinifiedAcpAdapter(source, fail);
	}
	const a = sectionOf(source, ADAPTER);
	if (a === null) return fail("ACP adapter section not found");
	const c = sectionOf(source, CLIENT);
	if (c === null) return fail("ACP client section not found");
	if (c.start < a.end && a.start < c.end) return fail("ACP sections overlap");
	const adapter = source.slice(a.start, a.end);
	const client = source.slice(c.start, c.end);

	const anchors = {
		capability: once(adapter, /\.\.\.flavor\.clientCapabilitiesMeta \? \{ _meta: flavor\.clientCapabilitiesMeta \} : \{\}/),
		started: once(adapter, /^([ \t]*)yield\* [\w$]+\(activeTurn, context\);\r?\n/m),
		settled: once(adapter, /^([ \t]*)yield\* [\w$]+\(activeTurn, null\);\r?\n/m),
		received: once(client, /^([ \t]*case "ExtNotification": \{\r?\n)([ \t]*)const handler = extNotificationHandlers\.get\(notification\.method\);\r?\n/m),
	};
	const clientCapsVar = anchors.received === null ? null : findClientCapabilitiesVar(client.slice(anchors.received.index));
	const missing = Object.entries(anchors).filter(([, m]) => m === null).map(([name]) => name);
	if (anchors.received !== null && clientCapsVar === null) missing.push("clientCapabilities");
	if (missing.length > 0) return fail(`anchors not found: ${missing.join(", ")}`);
	if (clientCapsVar === "notification") return fail("clientCapabilities variable shadowed by notification parameter");
	const { capability, started, settled, received } = anchors;
	// The settled line must sit in finalizeTurn, after settledStatus, with the names the insert uses in scope.
	const finalize = adapter.indexOf("const finalizeTurn = ");
	const status = adapter.indexOf("const settledStatus = ", finalize);
	if (finalize < 0 || status < 0 || !(finalize < status && status < settled.index)) return fail("settled anchor is not inside finalizeTurn");
	if (!hasStatementListBoundary(adapter.slice(0, settled.index))) {
		return fail("settled anchor is inside an unsupported control-flow branch");
	}
	for (const name of ["const emitProviderEvent = ", "const driver = flavor.driver;", "context.nativeThreadId", "context.input.runId"]) {
		if (!adapter.includes(name)) return fail(`expected name not found: ${name}`);
	}

	const tag = `/* ${MARK} */`;
	const adapterEdits = [
		{
			at: capability.index,
			remove: capability[0].length,
			insert: `_meta: globalThis.__nextPromptT3 ? globalThis.__nextPromptT3.meta(flavor.clientCapabilitiesMeta, emitProviderEvent) : { ...flavor.clientCapabilitiesMeta, lody: { promptSuggestions: { version: 1 } } } ${tag}`,
		},
		{
			at: started.index + started[0].length,
			remove: 0,
			insert: `${started[1]}globalThis.__nextPromptT3?.started(emitProviderEvent, context.nativeThreadId); ${tag}\n`,
		},
		{
			at: settled.index + settled[0].length,
			remove: 0,
			insert:
				`${settled[1]}{ ${tag}\n` +
				`${settled[1]}\tconst __np = globalThis.__nextPromptT3?.settled(emitProviderEvent, context.nativeThreadId, settledStatus === "completed" && context.input.runId != null ? { threadId: context.input.threadId, runId: context.input.runId } : null, emitProviderEvent, driver);\n` +
				`${settled[1]}\tif (__np) yield* __np;\n` +
				`${settled[1]}}\n`,
		},
	];
	let patchedAdapter = adapter;
	for (const e of adapterEdits.sort((x, y) => y.at - x.at)) patchedAdapter = patchedAdapter.slice(0, e.at) + e.insert + patchedAdapter.slice(e.at + e.remove);
	patchedAdapter = ADAPTER + REGISTRY + patchedAdapter.slice(ADAPTER.length);

	const indent = received[2];
	const tap =
		`${indent}if (notification.method === ${JSON.stringify(METHOD)} && globalThis.__nextPromptT3) { ${tag}\n` +
		`${indent}\tconst __np = globalThis.__nextPromptT3.received(${clientCapsVar}, notification.params);\n` +
		`${indent}\tif (__np) return __np;\n` +
		`${indent}}\n`;
	const at = received.index + received[1].length;
	const patchedClient = client.slice(0, at) + tap + client.slice(at);

	const parts = [
		{ start: a.start, end: a.end, text: patchedAdapter },
		{ start: c.start, end: c.end, text: patchedClient },
	].sort((x, y) => y.start - x.start);
	let out = source;
	for (const p of parts) out = out.slice(0, p.start) + p.text + out.slice(p.end);
	const syntaxErr = validatePatchedModule(out);
	if (syntaxErr !== null) return fail(`patched module failed syntax check: ${syntaxErr}`);
	return { source: out, applied: true, reason: "ok" };
}
