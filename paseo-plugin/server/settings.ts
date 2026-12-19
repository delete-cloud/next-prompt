import { spawn } from "node:child_process";
import type { RpcInput } from "@getpaseo/plugin";
import { coreEnv, resolveCoreCommand } from "./turn";
import {
  CoreStatusSchema,
  ModelChoiceSchema,
  UpdateApplyInfoSchema,
  UpdateCheckInfoSchema,
  type SettingsSnapshot,
  type settingsListModels,
  type settingsNativeClaude,
  type settingsProbe,
  type settingsSave,
  type settingsToggle,
} from "../shared/settings";

const WINDOWS = process.platform === "win32";
const MAX_OUTPUT_BYTES = 512 * 1024;
const MAX_LISTED_MODELS = 200;

interface CoreRunResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
  missing: boolean;
  spawnError: string;
}

function runCore(
  args: string[],
  options: { stdin?: string; timeoutMs?: number } = {},
): Promise<CoreRunResult> {
  const timeoutMs = options.timeoutMs ?? 10000;
  return new Promise((resolve) => {
    let command: [string, string[]];
    try {
      command = resolveCoreCommand(args);
    } catch (error) {
      resolve({
        code: null,
        stdout: "",
        stderr: "",
        timedOut: false,
        missing: true,
        spawnError: error instanceof Error ? error.message : String(error),
      });
      return;
    }

    const child = spawn(...command, {
      stdio: ["pipe", "pipe", "pipe"],
      windowsHide: true,
      env: coreEnv(),
    });

    let stdout = "";
    let stderr = "";
    let stdoutBytes = 0;
    let stderrBytes = 0;
    let settled = false;
    let timedOut = false;

    const finish = (result: CoreRunResult) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(result);
    };

    const timer = setTimeout(() => {
      timedOut = true;
      try {
        child.kill(WINDOWS ? undefined : "SIGTERM");
      } catch {
        // Ignore termination race if the process already exited.
      }
      if (!WINDOWS) {
        const killer = setTimeout(() => {
          if (child.exitCode === null) {
            try {
              child.kill("SIGKILL");
            } catch {
              // Ignore if already gone.
            }
          }
        }, 500);
        killer.unref();
      }
    }, timeoutMs);

    child.stdout.on("data", (chunk: Buffer) => {
      if (stdoutBytes >= MAX_OUTPUT_BYTES) return;
      const slice = chunk.subarray(0, MAX_OUTPUT_BYTES - stdoutBytes);
      stdoutBytes += slice.length;
      stdout += slice.toString("utf8");
    });

    child.stderr.on("data", (chunk: Buffer) => {
      if (stderrBytes >= MAX_OUTPUT_BYTES) return;
      const slice = chunk.subarray(0, MAX_OUTPUT_BYTES - stderrBytes);
      stderrBytes += slice.length;
      stderr += slice.toString("utf8");
    });

    child.on("error", (error) => {
      const errno = (error as NodeJS.ErrnoException).code;
      finish({
        code: null,
        stdout,
        stderr,
        timedOut,
        missing: errno === "ENOENT",
        spawnError: error.message,
      });
    });

    child.on("close", (code) => {
      finish({
        code,
        stdout,
        stderr,
        timedOut,
        missing: false,
        spawnError: "",
      });
    });

    child.stdin.on("error", () => {});
    if (options.stdin !== undefined) {
      child.stdin.end(options.stdin);
    } else {
      child.stdin.end();
    }
  });
}

function redactSecret(text: string, secret?: string): string {
  if (!secret) return text;
  const trimmed = secret.trim();
  if (!trimmed) return text;
  return text.split(trimmed).join("[redacted]");
}

function firstNonEmpty(a: string, b: string, fallback: string): string {
  const ta = a.trim();
  if (ta) return ta;
  const tb = b.trim();
  if (tb) return tb;
  return fallback;
}

function friendlySetupError(message: string): string {
  if (/base URL origin changed;/i.test(message)) {
    return 'Base URL changed to a different host. Enter an API key for the new host, or turn on "Clear saved API key" / "Proceed without API key".';
  }
  return message;
}

export async function getSettings(): Promise<SettingsSnapshot> {
  const res = await runCore(["status", "--json"], { timeoutMs: 10000 });
  if (res.missing) {
    return {
      cliState: "missing",
      version: "",
      error: res.spawnError || "next-prompt CLI was not found on this host.",
      status: null,
    };
  }
  if (res.timedOut) {
    return {
      cliState: "error",
      version: "",
      error: "Timed out waiting for next-prompt status.",
      status: null,
    };
  }
  if (res.code !== 0) {
    const combined = `${res.stderr}\n${res.stdout}`;
    if (/flag provided but not defined:\s*-json/i.test(combined)) {
      const verRes = await runCore(["version"], { timeoutMs: 5000 });
      const version = verRes.stdout.trim().replace(/^next-prompt\s+/i, "");
      return {
        cliState: "outdated",
        version,
        error:
          "Installed next-prompt CLI does not support `status --json` yet. Upgrade next-prompt on this host or run `next-prompt setup` in a terminal.",
        status: null,
      };
    }
    return {
      cliState: "error",
      version: "",
      error: firstNonEmpty(res.stderr, res.stdout, res.spawnError || `next-prompt status exited with code ${res.code}`),
      status: null,
    };
  }

  let parsed: unknown;
  try {
    parsed = JSON.parse(res.stdout);
  } catch (error) {
    return {
      cliState: "error",
      version: "",
      error: `Could not parse next-prompt status JSON: ${error instanceof Error ? error.message : String(error)}`,
      status: null,
    };
  }
  const checked = CoreStatusSchema.safeParse(parsed);
  if (!checked.success) {
    return {
      cliState: "error",
      version: "",
      error: "next-prompt status JSON did not match expected schema.",
      status: null,
    };
  }
  return {
    cliState: "ready",
    version: checked.data.version,
    error: "",
    status: checked.data,
  };
}

export async function toggleEnabled({ enabled }: RpcInput<typeof settingsToggle>) {
  const res = await runCore([enabled ? "on" : "off"], { timeoutMs: 10000 });
  const settings = await getSettings();
  if (res.missing || res.timedOut || res.code !== 0) {
    return {
      ok: false,
      message: firstNonEmpty(
        res.stderr,
        res.stdout,
        res.timedOut ? "Timed out toggling next-prompt." : res.spawnError || `Command exited with code ${res.code}`,
      ),
      settings,
    };
  }
  return {
    ok: true,
    message: firstNonEmpty(res.stdout, res.stderr, enabled ? "enabled" : "paused"),
    settings,
  };
}

export async function saveSettings(input: RpcInput<typeof settingsSave>) {
  const model = input.model.trim();
  if (!model) {
    return {
      ok: false,
      message: "Model ID is required (for example: deepseek-chat, gpt-4o-mini, or deepseek/deepseek-flash:nothink).",
      settings: await getSettings(),
    };
  }
  if (/[\r\n\0]/.test(model)) {
    return {
      ok: false,
      message: "Model ID must be a single line.",
      settings: await getSettings(),
    };
  }
  const baseUrl = input.baseUrl?.trim() ?? "";
  if (baseUrl && /[\r\n\0]/.test(baseUrl)) {
    return {
      ok: false,
      message: "Base URL must be a single line.",
      settings: await getSettings(),
    };
  }
  const apiKey = input.apiKey?.trim() ?? "";
  if (apiKey && input.clearApiKey) {
    return {
      ok: false,
      message: "Cannot provide a new API key and clear the saved API key at the same time.",
      settings: await getSettings(),
    };
  }
  if (apiKey && /[\r\n\0]/.test(apiKey)) {
    return {
      ok: false,
      message: "API key must be a single line without line breaks.",
      settings: await getSettings(),
    };
  }

  const args = ["setup", "--provider", input.provider, "--model", model];
  if (input.protocol) {
    args.push("--protocol", input.protocol);
  }
  if (baseUrl) {
    args.push("--base-url", baseUrl);
  }
  if (input.provider === "custom" && input.dualAuth !== undefined) {
    args.push(`--dual-auth=${input.dualAuth ? "true" : "false"}`);
  }
  let stdin: string | undefined;
  if (input.clearApiKey) {
    args.push("--clear-api-key");
  } else if (apiKey) {
    // Always pass credentials via stdin so they never appear in argv / process lists.
    args.push("--api-key-stdin");
    stdin = `${apiKey}\n`;
  }
  if (input.skipProbe) {
    args.push("--no-probe");
  }

  const res = await runCore(args, {
    stdin,
    timeoutMs: input.skipProbe ? 10000 : 35000,
  });
  const settings = await getSettings();

  if (res.missing || res.timedOut || res.code !== 0) {
    const rawMsg = res.timedOut
      ? "Timed out waiting for model probe. Check your Base URL, API key, and model ID, or save without testing."
      : firstNonEmpty(res.stderr, res.stdout, res.spawnError || `next-prompt setup exited with code ${res.code}`);
    return {
      ok: false,
      message: friendlySetupError(redactSecret(rawMsg, apiKey)),
      settings,
    };
  }

  const lines = res.stdout
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
  const probeLine = lines.find((line) => /^Probe OK/i.test(line));
  const summary = probeLine ? `Saved (${probeLine})` : "Configuration saved.";
  return {
    ok: true,
    message: redactSecret(summary, apiKey),
    settings,
  };
}

export async function probeCurrentModel(input: RpcInput<typeof settingsProbe> = {}) {
  const model = input.model?.trim() ?? "";
  if (model && /[\r\n\0]/.test(model)) {
    return { ok: false, output: "Model ID must be a single line." };
  }
  const args = model ? ["probe", "--runs", "1", "--", model] : ["probe", "--runs", "1"];
  const res = await runCore(args, { timeoutMs: 55000 });
  if (res.missing) {
    return { ok: false, output: res.spawnError || "next-prompt CLI was not found on this host." };
  }
  if (res.timedOut) {
    return { ok: false, output: "Probe timed out after 55s." };
  }
  const output = firstNonEmpty(res.stdout, res.stderr, res.code === 0 ? "Probe succeeded." : `Probe failed (exit ${res.code}).`);
  return {
    ok: res.code === 0,
    output,
  };
}

export async function setNativeClaudePolicy({ policy }: RpcInput<typeof settingsNativeClaude>) {
  const res = await runCore(["native", "claude", policy], { timeoutMs: 10000 });
  const settings = await getSettings();
  if (res.missing || res.timedOut || res.code !== 0) {
    return {
      ok: false,
      message: firstNonEmpty(
        res.stderr,
        res.stdout,
        res.timedOut ? "Timed out updating native policy." : res.spawnError || `Command exited with code ${res.code}`,
      ),
      settings,
    };
  }
  return {
    ok: true,
    message: firstNonEmpty(res.stdout, res.stderr, `Claude policy set to ${policy}.`),
    settings,
  };
}

export async function listProviderModels({ provider }: RpcInput<typeof settingsListModels>) {
  const res = await runCore(["models", "--provider", provider, "--all", "--json"], { timeoutMs: 20000 });
  if (res.missing) {
    return { ok: false, error: res.spawnError || "next-prompt CLI was not found on this host.", models: [] };
  }
  if (res.timedOut) {
    return { ok: false, error: "Timed out fetching models from provider.", models: [] };
  }
  if (res.code !== 0) {
    return {
      ok: false,
      error: firstNonEmpty(res.stderr, res.stdout, res.spawnError || `Could not list models (exit ${res.code}).`),
      models: [],
    };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(res.stdout);
  } catch (error) {
    return {
      ok: false,
      error: `Invalid models JSON: ${error instanceof Error ? error.message : String(error)}`,
      models: [],
    };
  }
  const rawModels =
    parsed && typeof parsed === "object" && Array.isArray((parsed as { models?: unknown }).models)
      ? (parsed as { models: unknown[] }).models
      : null;
  if (!rawModels) {
    return { ok: false, error: "Unexpected models response format.", models: [] };
  }
  const models = [];
  for (const item of rawModels.slice(0, MAX_LISTED_MODELS)) {
    const checked = ModelChoiceSchema.safeParse(item);
    if (checked.success) models.push(checked.data);
  }
  return { ok: true, error: "", models };
}

export async function handleSettingsCheckUpdate() {
  const res = await runCore(["update", "--check", "--json"], { timeoutMs: 15000 });
  if (res.missing) {
    return {
      ok: false,
      error: res.spawnError || "next-prompt CLI was not found on this host.",
      update: null,
    };
  }
  if (res.timedOut) {
    return { ok: false, error: "Timed out checking for updates.", update: null };
  }
  if (res.code !== 0) {
    return {
      ok: false,
      error: firstNonEmpty(res.stderr, res.stdout, res.spawnError || `Update check failed (exit ${res.code}).`),
      update: null,
    };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(res.stdout);
  } catch (error) {
    return {
      ok: false,
      error: `Could not parse update check JSON: ${error instanceof Error ? error.message : String(error)}`,
      update: null,
    };
  }
  const checked = UpdateCheckInfoSchema.safeParse(parsed);
  if (!checked.success) {
    return {
      ok: false,
      error: "next-prompt update check JSON did not match expected schema.",
      update: null,
    };
  }
  return { ok: true, error: "", update: checked.data };
}

export async function handleSettingsApplyUpdate() {
  const res = await runCore(["update", "--apply", "--json"], { timeoutMs: 110000 });
  const settings = await getSettings();
  if (res.missing) {
    return {
      ok: false,
      message: res.spawnError || "next-prompt CLI was not found on this host.",
      result: null,
      settings,
    };
  }
  if (res.timedOut) {
    return {
      ok: false,
      message: "Timed out applying update.",
      result: null,
      settings,
    };
  }
  if (res.code !== 0) {
    return {
      ok: false,
      message: firstNonEmpty(res.stderr, res.stdout, res.spawnError || `Update failed (exit ${res.code}).`),
      result: null,
      settings,
    };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(res.stdout);
  } catch (error) {
    return {
      ok: false,
      message: `Could not parse update result JSON: ${error instanceof Error ? error.message : String(error)}`,
      result: null,
      settings,
    };
  }
  const checked = UpdateApplyInfoSchema.safeParse(parsed);
  if (!checked.success) {
    return {
      ok: false,
      message: "next-prompt update result JSON did not match expected schema.",
      result: null,
      settings,
    };
  }
  const baseMessage = checked.data.updated
    ? `Updated ${checked.data.previous} -> ${checked.data.current}.`
    : `Already up to date (${checked.data.current}).`;
  const message = checked.data.restart_note
    ? `${baseMessage} ${checked.data.restart_note}`
    : baseMessage;
  return {
    ok: true,
    message,
    result: checked.data,
    settings,
  };
}

export async function handleSettingsRefreshIntegrations() {
  const res = await runCore(["install", "--refresh"], { timeoutMs: 30000 });
  const settings = await getSettings();
  if (res.missing || res.timedOut || res.code !== 0) {
    return {
      ok: false,
      message: firstNonEmpty(
        res.stderr,
        res.stdout,
        res.timedOut
          ? "Timed out refreshing integrations."
          : res.spawnError || `Command exited with code ${res.code}`,
      ),
      settings,
    };
  }
  return {
    ok: true,
    message: firstNonEmpty(res.stdout, res.stderr, "Integrations refreshed."),
    settings,
  };
}
