// Loaded into a T3 Code server process with `--import <this file>` on its command line, e.g.
//   ELECTRON_RUN_AS_NODE=1 "<T3 Code>.app/Contents/MacOS/<T3 Code>" --import file://.../hook.mjs \
//       "<T3 Code>.app/Contents/Resources/app.asar/apps/server/dist/bin.mjs" serve ...
// It rewrites the one server module that holds the ACP adapter while that module is being loaded (see
// patch.mjs). Nothing on disk is changed, and a newer T3 Code build is patched again when its server starts.
//
// This cannot be delivered through NODE_OPTIONS: T3 Code's own main process drops it before starting the
// server, and a server started by another program ignores Node environment variables. So the desktop app's
// built-in server never loads this file; only a server started with the flag above does.
import { spawn } from "node:child_process";
import { accessSync, appendFileSync, constants, existsSync, mkdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { homedir } from "node:os";
import { join, posix } from "node:path";
import { isAcpAdapterSource, patchAcpAdapter } from "./patch.mjs";

const entry = process.argv[1] ?? "";
const isT3Server = /[\\/]apps[\\/]server[\\/]dist[\\/]bin\.mjs$/.test(entry);

// hook.log and the alert marker are runtime state in next-prompt's data directory, never next to this
// file (a source checkout or the materialized runtime copy); NEXT_PROMPT_T3_STATE overrides it.
const dataHome = process.env.NEXT_PROMPT_HOME || process.env.NP_SHADOW_HOME || join(homedir(), ".local", "share", "next-prompt");
const state = process.env.NEXT_PROMPT_T3_STATE || join(dataHome, "t3");
const ensureState = () => mkdirSync(state, { recursive: true });
const log = (message) => {
	try {
		ensureState();
		appendFileSync(join(state, "hook.log"), `${new Date().toISOString()} pid=${process.pid} ${message}\n`);
	} catch {}
};

function isExecutableFile(path) {
	try {
		accessSync(path, constants.X_OK);
		return statSync(path).isFile();
	} catch {
		return false;
	}
}

export function sanitizeAppleScriptText(text) {
	return String(text).replace(/[\x00-\x1f\x7f]/g, " ");
}

function findUnixCommand(name, envPath, isExecutable) {
	for (const dir of (envPath || "").split(":")) {
		if (!dir) continue;
		const candidate = posix.join(dir, name);
		if (isExecutable(candidate)) return candidate;
	}
	return null;
}

export function resolveAlertCommand(
	title,
	message,
	{ platform = process.platform, env = process.env, isExecutable = isExecutableFile } = {},
) {
	if (env.NEXT_PROMPT_NOTIFIER) {
		return [env.NEXT_PROMPT_NOTIFIER, [title, message]];
	}
	if (platform === "darwin") {
		const notifier = ["/opt/homebrew/bin/terminal-notifier", "/usr/local/bin/terminal-notifier"].find((p) => isExecutable(p));
		if (notifier) {
			return [notifier, ["-title", title, "-message", message, "-group", "next-prompt-t3"]];
		}
		if (!isExecutable("/usr/bin/osascript")) return null;
		const safeMessage = sanitizeAppleScriptText(message);
		const safeTitle = sanitizeAppleScriptText(title);
		return ["/usr/bin/osascript", ["-e", `display notification ${JSON.stringify(safeMessage)} with title ${JSON.stringify(safeTitle)}`]];
	}
	if (platform === "linux") {
		const notifySend =
			findUnixCommand("notify-send", env.PATH, isExecutable) ??
			(isExecutable("/usr/bin/notify-send") ? "/usr/bin/notify-send" : null);
		if (!notifySend) return null;
		return [notifySend, [title, message]];
	}
	return null;
}

// A T3 Code update can move the code the patch looks for; it then changes nothing, and T3 Code shows no
// suggestions. Say so once per server file (a build), and forget it once a build patches again.
const ALERTED = join(state, "alerted");
const alert = (file, reason) => {
	try {
		if (existsSync(ALERTED) && readFileSync(ALERTED, "utf8").trim() === file) return;
		ensureState();
		writeFileSync(ALERTED, `${file}\n`);
		const title = "next-prompt: T3 Code 补丁未生效";
		const message = `T3 Code 更新后代码变了（${reason}），T3 里暂时没有输入建议。详情：next-prompt status`;
		const resolved = resolveAlertCommand(title, message);
		if (!resolved) {
			log(`alert skipped (no notifier on ${process.platform})`);
			return;
		}
		const [cmd, args] = resolved;
		const child = spawn(cmd, args, { detached: process.platform !== "win32", stdio: "ignore", windowsHide: true });
		child.on("error", (error) => log(`alert spawn failed ${error}`));
		child.unref();
	} catch (error) {
		log(`alert failed ${error}`);
	}
};

if (isT3Server && !(process.env.NEXT_PROMPT_DISABLE || process.env.NP_SHADOW_DISABLE)) {
	let done = false;
	registerHooks({
		load(url, context, nextLoad) {
			const result = nextLoad(url, context);
			if (done || !/[\\/]apps[\\/]server[\\/]dist[\\/][^\\/]+\.mjs$/.test(url) || result.source == null) return result;
			try {
				const source = typeof result.source === "string" ? result.source : Buffer.from(result.source).toString("utf8");
				if (!isAcpAdapterSource(source)) return result;
				done = true;
				const patched = patchAcpAdapter(source);
				const file = url.split("/").pop();
				log(`${patched.applied ? "patched" : "NOT patched (" + patched.reason + ")"} ${file} electron=${process.versions.electron ?? "-"}`);
				if (patched.applied) rmSync(ALERTED, { force: true });
				else alert(file, patched.reason);
				return patched.applied ? { ...result, source: patched.source } : result;
			} catch (error) {
				log(`error ${error?.stack ?? error}`);
				alert(url.split("/").pop(), String(error?.message ?? error));
				return result;
			}
		},
	});
}
