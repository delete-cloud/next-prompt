import { spawn } from "node:child_process";
// The wire to the core. `next-prompt install` puts paseo-plugin/server/turn.ts next to this file.
import { accepted, readTurns, turnEnded, turnStarted, type TurnText } from "./turn.ts";

/**
 * Alma's adapter for next-prompt. As a source it reports each conversation's turn starting and ending
 * to the core; as an app it shows the core's answer under the composer. Alma gives plugins no way to
 * write into the composer, so a click copies the suggestion instead.
 */

interface Disposable {
	dispose(): void;
}
interface Part {
	type: string;
	text?: string;
}
interface Message {
	role: string;
	content: unknown; // a string, or a UIMessage with parts
}
interface WillSend {
	threadId: string;
}
interface DidReceive {
	threadId: string;
	message?: { id: string };
	model?: string;
	providerId?: string;
	response: { content: string; finishReason?: string; finishReasonNormalized?: string };
}
/** The part of Alma's plugin context this plugin uses. */
export interface AlmaContext {
	logger: { warn(message: string, ...args: unknown[]): void };
	events: { on(hook: string, handler: (input: never) => void): Disposable };
	commands: { register(id: string, options: { title: string; handler: () => unknown }): Disposable };
	chat: { getMessages(threadId: string): Promise<Message[]> };
	ui: {
		createStatusBarItem(options: { id: string; alignment: "left" | "right"; priority: number }): Disposable & {
			text: string;
			tooltip?: string;
			command?: string;
			show(): void;
			hide(): void;
		};
		showNotification(message: string, options?: { type?: "success" | "error"; duration?: number }): void;
	};
}

const zh = Intl.DateTimeFormat().resolvedOptions().locale.startsWith("zh");
const TEXT = zh
	? { hint: "点击复制", copied: "已复制，粘贴到输入框即可", failed: "复制失败：没有可用的剪贴板工具", command: "复制 Next Prompt 建议" }
	: { hint: "Click to copy", copied: "Copied. Paste it into the composer", failed: "Could not copy: no working clipboard tool", command: "Copy the Next Prompt suggestion" };

const MAX_COLUMNS = 48;

/** One line for the tools row, which does not wrap or truncate. A CJK character counts as two columns. */
export function summarize(text: string, max = MAX_COLUMNS): string {
	const line = text.replace(/\s+/g, " ").trim();
	let columns = 0;
	let out = "";
	for (const ch of line) {
		columns += ch.codePointAt(0)! >= 0x1100 ? 2 : 1;
		if (columns > max) return `${out.trimEnd()}…`;
		out += ch;
	}
	return out;
}

function partsOf(content: unknown): Part[] {
	if (typeof content === "string") return [{ type: "text", text: content }];
	const parts = (content as { parts?: unknown } | null)?.parts;
	return Array.isArray(parts) ? parts : [];
}

/** The finished turn and the few before it, from the conversation's stored messages. */
export function readMessages(messages: readonly Message[]): TurnText | null {
	const entries: { item: { type: string; text?: string } }[] = [];
	for (const { role, content } of messages) {
		const parts = partsOf(content);
		if (role === "user") {
			const text = parts.filter((p) => p.type === "text").map((p) => p.text ?? "").join("\n");
			// A row with neither text nor an attachment is Alma's own marker, not something the user sent.
			if (text.trim() || parts.some((p) => p.type === "file")) entries.push({ item: { type: "user_message", text } });
		} else if (role === "assistant") {
			for (const { type, text } of parts) {
				if (type === "text") entries.push({ item: { type: "assistant_message", text: `${text ?? ""}\n` } });
				else if (type === "dynamic-tool" || type.startsWith("tool-")) entries.push({ item: { type: "tool_call" } });
			}
		}
	}
	return readTurns(entries, null);
}

export function outcomeOf(response: DidReceive["response"]): "completed" | "cancelled" | "failed" {
	if (/cancel|abort/i.test(response.finishReason ?? "")) return "cancelled";
	return response.finishReasonNormalized === "error" ? "failed" : "completed";
}

/** The clipboard tools to try, in order: the ones `next-prompt paste` uses. */
export function clipboardCommands(platform: NodeJS.Platform, env: NodeJS.ProcessEnv): [string, string[]][] {
	if (platform === "darwin") return [["/usr/bin/pbcopy", []]];
	if (platform === "win32") {
		// Base64 keeps the text clear of the console's code page.
		const script =
			"$text = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String([Console]::In.ReadToEnd())); Set-Clipboard -Value $text -ErrorAction Stop";
		return [["powershell.exe", ["-NoProfile", "-NonInteractive", "-Command", script]]];
	}
	const wayland: [string, string[]] = ["wl-copy", []];
	const x11: [string, string[]][] = [
		["xclip", ["-selection", "clipboard"]],
		["xsel", ["--clipboard", "--input"]],
	];
	return env.WAYLAND_DISPLAY ? [wayland, ...x11] : [...x11, wayland];
}

function pipeTo([command, args]: [string, string[]], input: string): Promise<boolean> {
	return new Promise((resolve) => {
		const child = spawn(command, args, {
			stdio: ["pipe", "ignore", "ignore"],
			windowsHide: true,
			timeout: 5000,
			// Without a UTF-8 locale, which an app started from the Dock lacks, pbcopy garbles non-ASCII text.
			env: process.platform === "darwin" ? { ...process.env, LANG: "en_US.UTF-8", LC_ALL: "en_US.UTF-8" } : process.env,
		});
		child.on("error", () => resolve(false));
		child.on("exit", (code) => resolve(code === 0));
		child.stdin.on("error", () => {});
		child.stdin.end(input);
	});
}

async function copyToClipboard(text: string): Promise<boolean> {
	const input = process.platform === "win32" ? Buffer.from(text, "utf8").toString("base64") : text;
	for (const command of clipboardCommands(process.platform, process.env)) {
		if (await pipeTo(command, input)) return true;
	}
	return false;
}

export function activate(alma: AlmaContext, copy: (text: string) => Promise<boolean> = copyToClipboard): Disposable {
	const suggestions = new Map<string, { id: string; text: string }>();
	const running = new Map<string, { startedAt?: number; abort: AbortController }>();
	const opened = new Set<string>();
	let active: string | undefined;

	const item = alma.ui.createStatusBarItem({ id: "suggestion", alignment: "left", priority: 100 });
	// Alma ties the text to the conversation whose hook set it, so this only runs from a hook of `active`.
	const render = () => {
		const suggestion = active === undefined ? undefined : suggestions.get(active);
		if (!suggestion) {
			item.hide();
			return;
		}
		item.text = `✦ ${summarize(suggestion.text)}`;
		item.tooltip = `${suggestion.text}\n\n${TEXT.hint}`;
		item.command = "next-prompt.copy";
		item.show();
	};

	/** Drops the conversation's suggestion and any prediction still running for it. */
	const reset = (threadId: string) => {
		running.get(threadId)?.abort.abort();
		running.delete(threadId);
		if (suggestions.delete(threadId) && threadId === active) render();
	};

	// Bot channels and scheduled runs are conversations nobody has open: no composer, so no prediction.
	// Older Alma does not announce the one open at startup, so until something is announced all count.
	const onScreen = (threadId: string) => opened.size === 0 || opened.has(threadId);

	const turnOf = (threadId: string) => ({ source: "alma", sid: threadId, host: { host: "alma" } });

	const predict = async ({ threadId, message: assistant, model, providerId, response }: DidReceive) => {
		const startedAt = running.get(threadId)?.startedAt;
		reset(threadId);
		const turn = { abort: new AbortController() };
		running.set(threadId, turn);
		try {
			const text = readMessages(await alma.chat.getMessages(threadId));
			if (turn.abort.signal.aborted) return;
			const message = await turnEnded(
				{
					...turnOf(threadId),
					host: { host: "alma", provider: providerId, model, message_id: assistant?.id },
					outcome: outcomeOf(response),
					reason: response.finishReason,
					assistant: text?.reply || response.content,
					prompt: text?.prompt,
					history: text?.history,
					started_at: startedAt,
				},
				20000,
				turn.abort.signal,
			);
			if (turn.abort.signal.aborted || message.type !== "suggestion") return;
			suggestions.set(threadId, { id: message.id, text: message.text });
			if (threadId === active) render();
		} catch (error) {
			if (!turn.abort.signal.aborted) alma.logger.warn("prediction failed", error);
		} finally {
			if (running.get(threadId) === turn) running.delete(threadId);
		}
	};

	const disposables = [
		item,
		alma.events.on("thread.activated", ({ threadId }: WillSend) => {
			active = threadId;
			opened.add(threadId);
			render();
		}),
		// Alma waits for this hook before it sends, so nothing here may block.
		alma.events.on("chat.message.willSend", ({ threadId }: WillSend) => {
			reset(threadId);
			const now = Date.now() / 1000;
			running.set(threadId, { startedAt: now, abort: new AbortController() });
			if (onScreen(threadId)) turnStarted({ ...turnOf(threadId), ts: now });
		}),
		alma.events.on("chat.message.didReceive", (input: DidReceive) => {
			if (!onScreen(input.threadId)) return;
			active ??= input.threadId;
			void predict(input); // other plugins' handlers wait for this one to return
		}),
		alma.events.on("thread.deleted", ({ threadId }: WillSend) => {
			reset(threadId);
			opened.delete(threadId);
		}),
		alma.commands.register("copy", {
			title: TEXT.command,
			handler: async () => {
				const threadId = active;
				const suggestion = threadId === undefined ? undefined : suggestions.get(threadId);
				if (threadId === undefined || !suggestion) return;
				if (!(await copy(suggestion.text))) {
					alma.ui.showNotification(TEXT.failed, { type: "error" });
					return;
				}
				// A second click while the first was copying finds it gone and reports nothing twice.
				if (suggestions.get(threadId) !== suggestion) return;
				suggestions.delete(threadId);
				if (threadId === active) item.hide();
				accepted(suggestion.id, "alma");
				alma.ui.showNotification(TEXT.copied, { type: "success", duration: 2500 });
			},
		}),
	];

	return {
		dispose() {
			for (const { abort } of running.values()) abort.abort();
			running.clear();
			suggestions.clear();
			for (const disposable of disposables) disposable.dispose();
		},
	};
}
