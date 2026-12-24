import { spawn } from "node:child_process";
import { accessSync, constants, statSync } from "node:fs";
import { homedir } from "node:os";
import { posix, win32 } from "node:path";

/**
 * The predictor core is reached through its installed CLI. This file is the wire to it: the three messages of its protocol that an adapter sends (turn_started, turn_ended,
 * accepted), and the two it answers with (suggestion, clear).
 */
const SHIM_ENV_RE = /^(?:NEXT_PROMPT_SHIM|NP_SHADOW_SHIM)$/i;

// Agents this plugin launches carry NEXT_PROMPT_SHIM; the core itself must not inherit it.
export function coreEnv(
  env: NodeJS.ProcessEnv = process.env,
  platform: NodeJS.Platform = process.platform,
): NodeJS.ProcessEnv {
  const out: NodeJS.ProcessEnv = { ...env };
  if (platform === "win32") {
    for (const key of Object.keys(out)) {
      if (SHIM_ENV_RE.test(key)) delete out[key];
    }
  } else {
    delete out.NEXT_PROMPT_SHIM;
    delete out.NP_SHADOW_SHIM;
  }
  return out;
}

const NOT_FOUND =
  "next-prompt binary not found in PATH or standard install locations; install next-prompt or set NEXT_PROMPT_BIN";

const WINDOWS = process.platform === "win32";

// Windows has no POSIX execute bit: any regular file is a candidate there.
function isExecutableFile(path: string): boolean {
  try {
    if (!WINDOWS) accessSync(path, constants.X_OK);
    return statSync(path).isFile();
  } catch {
    return false;
  }
}

/** The standard install locations, after `PATH`, in lookup order. */
function installLocations(env: NodeJS.ProcessEnv, home: string, platform: NodeJS.Platform): string[] {
  if (platform === "win32") {
    return [
      win32.join(home, ".local", "bin", "next-prompt.exe"),
      win32.join(home, "go", "bin", "next-prompt.exe"),
      win32.join(home, "scoop", "shims", "next-prompt.exe"),
      win32.join(env.LOCALAPPDATA || win32.join(home, "AppData", "Local"), "next-prompt", "next-prompt.exe"),
    ];
  }
  return [
    "/opt/homebrew/bin/next-prompt",
    "/usr/local/bin/next-prompt",
    posix.join(home, ".local/bin/next-prompt"),
    posix.join(home, "go/bin/next-prompt"),
  ];
}

/**
 * Where the core CLI is, in this order: `NEXT_PROMPT_BIN`; an explicit legacy script override
 * (`NEXT_PROMPT_SCRIPT`/`NEXT_PROMPT_PYTHON` and their `NP_SHADOW_*` aliases); `next-prompt` on `PATH`
 * (`next-prompt.exe` on `;`-separated `PATH`/`Path` on Windows); then the standard install locations:
 * Homebrew on Apple silicon and Intel, `~/.local/bin` and `go install` on macOS and Linux;
 * `%USERPROFILE%\.local\bin`, `go install`, Scoop and `%LOCALAPPDATA%\next-prompt` on Windows.
 * `platform` selects the path rules, so either set can be checked from any OS.
 * Throws when none exists: there is no implicit Python fallback.
 */
function splitSearchPath(value: string, windows: boolean): string[] {
  if (!windows) return value.split(":");
  const out: string[] = [];
  let current = "";
  let inQuotes = false;
  for (let i = 0; i < value.length; i++) {
    const ch = value[i];
    if (ch === '"') {
      inQuotes = !inQuotes;
    } else if (ch === ";" && !inQuotes) {
      out.push(current);
      current = "";
    } else {
      current += ch;
    }
  }
  out.push(current);
  return out;
}

export function resolveCoreCommand(
  args: string[],
  env: NodeJS.ProcessEnv = process.env,
  isExecutable: (path: string) => boolean = isExecutableFile,
  home: string = homedir(),
  platform: NodeJS.Platform = process.platform,
): [string, string[]] {
  const windows = platform === "win32";
  if (env.NEXT_PROMPT_BIN) return [env.NEXT_PROMPT_BIN, args];
  const python = env.NEXT_PROMPT_PYTHON || env.NP_SHADOW_PYTHON;
  const script = env.NEXT_PROMPT_SCRIPT || env.NP_SHADOW_SCRIPT;
  if (script) return [python || (windows ? "python" : "/usr/bin/python3"), ["-I", script, ...args]];
  if (python) {
    throw new Error("NEXT_PROMPT_PYTHON is set without NEXT_PROMPT_SCRIPT; set both, or set NEXT_PROMPT_BIN instead");
  }
  // Windows environment names are case-insensitive, so a copied env may carry `Path` rather than `PATH`.
  const searchPath = windows ? (env.PATH ?? env.Path ?? "") : (env.PATH ?? "");
  for (const dir of splitSearchPath(searchPath, windows)) {
    if (!dir) continue;
    const candidate = windows ? win32.join(dir, "next-prompt.exe") : posix.join(dir, "next-prompt");
    if (isExecutable(candidate)) return [candidate, args];
  }
  for (const candidate of installLocations(env, home, platform)) {
    if (isExecutable(candidate)) return [candidate, args];
  }
  throw new Error(NOT_FOUND);
}

// Windows has no process groups to detach into, and a detached child there gets its own console.
const SPAWN_OPTIONS = { detached: !WINDOWS, windowsHide: true } as const;

function coreCommand(args: string[]): [string, string[]] {
  return resolveCoreCommand(args);
}

/** core -> app */
export type CoreMessage =
  | { type: "suggestion"; session: string; text: string; id: string; ms?: number; model_id?: string }
  | { type: "clear"; session: string | null; reason?: string | null };

/** source -> core */
export interface TurnStarted {
  source: string;
  sid: string;
  cwd?: string;
  host?: Record<string, unknown>;
  ts?: number;
  prompt?: string;
}
export interface TurnEnded extends TurnStarted {
  outcome: "completed" | "cancelled" | "failed";
  assistant: string;
  reason?: string;
  history?: { role: "user" | "assistant"; content: string }[];
  /** With `prompt`: when the turn began, for a source that only learns the prompt at the end. */
  started_at?: number;
}

interface TimelineEntry {
  turnId?: string | null;
  item: { type: string; text?: unknown };
}

export interface TurnText {
  prompt: string;
  reply: string;
  history: { role: "user" | "assistant"; content: string }[];
}

/**
 * The finished turn and the few before it, from the agent's own timeline. The reply is the last
 * stretch of assistant text: text written before a tool call is progress, not the answer. Either
 * may be empty (a canceled turn has no reply); the core decides what an empty one means.
 */
export function readTurns(entries: readonly TimelineEntry[], turnId: string | null): TurnText | null {
  const turns: { turnId: string | null; user: string; segs: string[] }[] = [];
  for (const { turnId: id, item } of entries) {
    const text = typeof item.text === "string" ? item.text : "";
    if (item.type === "user_message") {
      turns.push({ turnId: id ?? null, user: text, segs: [""] });
    } else if (turns.length === 0) {
      continue;
    } else if (item.type === "assistant_message") {
      const segs = turns[turns.length - 1].segs;
      segs[segs.length - 1] += text;
    } else if (item.type !== "reasoning") {
      const segs = turns[turns.length - 1].segs;
      if (segs[segs.length - 1].trim()) segs.push("");
    }
  }
  const end = turnId === null ? turns.length - 1 : turns.map((t) => t.turnId).lastIndexOf(turnId);
  if (end < 0 || (turnId !== null && end !== turns.length - 1)) return null; // another turn already started and replaced this one as the latest
  const picked = turns.slice(Math.max(0, end - 3), end + 1).map((t) => ({
    user: t.user.trim(),
    reply: ([...t.segs].reverse().find((s) => s.trim()) ?? "").trim(),
  }));
  const last = picked[picked.length - 1];
  const history = picked.flatMap((t) => [
    ...(t.user ? [{ role: "user" as const, content: t.user }] : []),
    ...(t.reply ? [{ role: "assistant" as const, content: t.reply }] : []),
  ]);
  return { prompt: last.user, reply: last.reply, history };
}

/** `turn-start`: fire and forget. The core's answer is always `clear`, which the caller applies itself. */
export function turnStarted(turn: TurnStarted): void {
  let command: [string, string[]];
  try {
    command = coreCommand(["turn-start"]);
  } catch (error) {
    console.error("could not report a turn start", error);
    return;
  }
  const child = spawn(...command, {
    stdio: ["pipe", "ignore", "ignore"],
    ...SPAWN_OPTIONS,
    env: coreEnv(),
  });
  child.on("error", (error) => console.error("could not report a turn start", error));
  child.stdin.on("error", () => {});
  child.stdin.end(JSON.stringify(turn));
  child.unref();
}

/**
 * `turn`: resolves with the core's message for the app, its first output line. On timeout or abort,
 * terminates the child process so stale predictions cannot keep running in the background.
 */
export function turnEnded(turn: TurnEnded, timeoutMs = 20000, signal?: AbortSignal): Promise<CoreMessage> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new Error("prediction aborted"));
      return;
    }
    let command: [string, string[]];
    try {
      command = coreCommand(["turn"]);
    } catch (error) {
      reject(error);
      return;
    }
    const child = spawn(...command, {
      stdio: ["pipe", "pipe", "ignore"],
      ...SPAWN_OPTIONS,
      env: coreEnv(),
    });
    let out = "";
    let settled = false;
    let terminated = false;
    const signalChild = (sig?: NodeJS.Signals): boolean => {
      if (!WINDOWS && child.pid) {
        try {
          process.kill(-child.pid, sig);
          return true;
        } catch (error) {
          const code = (error as NodeJS.ErrnoException | null)?.code;
          if (code !== "ESRCH" && code !== "EPERM") return false;
        }
      }
      try {
        return child.kill(sig);
      } catch {
        return false;
      }
    };
    const terminate = () => {
      if (terminated || child.exitCode !== null || child.killed) return;
      terminated = true;
      // Windows has no SIGTERM to ignore: kill() is TerminateProcess there, so no escalation is needed.
      if (!signalChild(WINDOWS ? undefined : "SIGTERM")) return;
      if (WINDOWS) return;
      const killer = setTimeout(() => {
        if (child.pid) {
          try {
            process.kill(-child.pid, "SIGKILL");
            return;
          } catch (error) {
            const code = (error as NodeJS.ErrnoException | null)?.code;
            if (code === "ESRCH") return;
          }
        }
        if (child.exitCode === null) signalChild("SIGKILL");
      }, 500);
      killer.unref();
      child.once("exit", () => {
        if (!child.pid) {
          clearTimeout(killer);
          return;
        }
        try {
          // Only cancel SIGKILL escalation once the entire detached process group is gone.
          process.kill(-child.pid, 0);
        } catch (error) {
          if ((error as NodeJS.ErrnoException | null)?.code === "ESRCH") clearTimeout(killer);
        }
      });
    };
    const onAbort = () => {
      terminate();
      finish(new Error("prediction aborted"));
    };
    const finish = (error: Error | null, value?: CoreMessage) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      signal?.removeEventListener("abort", onAbort);
      child.stdout.destroy();
      child.unref();
      if (error) reject(error);
      else resolve(value as CoreMessage);
    };
    signal?.addEventListener("abort", onAbort, { once: true });
    const timer = setTimeout(() => {
      terminate();
      finish(new Error("prediction timed out"));
    }, timeoutMs);
    child.on("error", (error) => finish(error));
    child.stdout.setEncoding("utf8");
    child.stdout.on("data", (chunk: string) => {
      out += chunk;
      const nl = out.indexOf("\n");
      if (nl < 0) return;
      try {
        const message = JSON.parse(out.slice(0, nl)) as CoreMessage;
        if (message.type !== "suggestion" && message.type !== "clear") throw new Error("not a core message");
        finish(null, message);
      } catch (error) {
        finish(error as Error);
      }
    });
    child.stdout.on("end", () => finish(new Error("predictor exited without an answer")));
    child.stdin.on("error", () => {});
    child.stdin.end(JSON.stringify(turn));
  });
}

/** `accepted`: the suggestion's id is all the core needs. It logs each one once. */
export function accepted(id: string, via = "paseo"): void {
  let command: [string, string[]];
  try {
    command = coreCommand(["accepted", id, "--via", via]);
  } catch (error) {
    console.error("could not report an accepted suggestion", error);
    return;
  }
  const child = spawn(...command, {
    stdio: "ignore",
    ...SPAWN_OPTIONS,
    env: coreEnv(),
  });
  child.on("error", (error) => console.error("could not report an accepted suggestion", error));
  child.unref();
}
