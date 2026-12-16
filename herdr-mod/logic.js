// Pure, zero-dependency helpers for the Next Prompt Herdr GUI mod.
// Safe to import inside both herdr-app's QuickJS runtime and Node.js tests.

export const REMOTE_STATE_FILE = ".local/share/next-prompt/herdr/state.json";
export const DEFAULT_MAX_AGE_SEC = 1800;
export const DEFAULT_BOUNDED_MAX = 200;

function isWindowsPath(value) {
  return typeof value === "string" && (value.includes("\\") || /^[A-Za-z]:/.test(value));
}

function stripTrailingSeps(value) {
  let end = value.length;
  while (end > 1 && (value[end - 1] === "/" || value[end - 1] === "\\")) {
    // Preserve Windows drive root such as "C:\".
    if (end === 3 && /^[A-Za-z]:[\\/]$/.test(value.slice(0, 3))) {
      break;
    }
    end -= 1;
  }
  return value.slice(0, end);
}

function joinWithSep(sep, ...parts) {
  const cleaned = [];
  for (let i = 0; i < parts.length; i += 1) {
    const raw = parts[i];
    if (typeof raw !== "string" || raw.length === 0) {
      continue;
    }
    if (cleaned.length === 0) {
      cleaned.push(stripTrailingSeps(raw));
    } else {
      const part = raw.replace(/^[\\/]+/, "").replace(/[\\/]+$/, "");
      if (part.length > 0) {
        cleaned.push(part);
      }
    }
  }
  if (cleaned.length === 0) {
    return "";
  }
  const head = cleaned[0];
  if (cleaned.length === 1) {
    return head;
  }
  const prefix = head.endsWith("/") || head.endsWith("\\") ? head : head + sep;
  return prefix + cleaned.slice(1).join(sep);
}

/**
 * Parse a Herdr terminal address ("t7" or "machine/t7").
 * Returns { machine: string | null, tid: string } or null for invalid inputs.
 */
export function parseTerminalAddress(address) {
  if (typeof address !== "string") {
    return null;
  }
  const trimmed = address.trim();
  if (trimmed.length === 0 || /\s/.test(trimmed)) {
    return null;
  }
  if (!trimmed.includes("/")) {
    return { machine: null, tid: trimmed };
  }
  const parts = trimmed.split("/");
  if (parts.length !== 2) {
    return null;
  }
  const [machine, tid] = parts;
  if (machine.length === 0 || tid.length === 0) {
    return null;
  }
  return { machine, tid };
}

function resolveDataDir(homeDir, customDataDir) {
  const custom = typeof customDataDir === "string" ? customDataDir.trim() : "";
  if (custom.length > 0) {
    const sep = isWindowsPath(custom) ? "\\" : "/";
    return { dir: stripTrailingSeps(custom), sep };
  }
  const home = typeof homeDir === "string" ? homeDir.trim() : "";
  if (home.length > 0) {
    const sep = isWindowsPath(home) ? "\\" : "/";
    return { dir: joinWithSep(sep, home, ".local", "share", "next-prompt"), sep };
  }
  return { dir: ".local/share/next-prompt", sep: "/" };
}

/**
 * Resolve <dataDir>/herdr for local POSIX/Windows paths or remote relative paths.
 */
export function stateDirFor(homeDir, customDataDir) {
  const { dir, sep } = resolveDataDir(homeDir, customDataDir);
  return joinWithSep(sep, dir, "herdr");
}

/**
 * Resolve <dataDir>/herdr/state.json for local POSIX/Windows paths or remote relative paths.
 */
export function stateFileFor(homeDir, customDataDir) {
  const { dir, sep } = resolveDataDir(homeDir, customDataDir);
  return joinWithSep(sep, dir, "herdr", "state.json");
}

/**
 * Safely parse a snapshot (raw JSON string or parsed object) and select the active
 * suggestion for `tid`, respecting pause state, freshness, and dismissed/accepted IDs.
 */
export function selectSuggestion(
  snapshot,
  tid,
  nowSec,
  dismissedIds,
  acceptedIds,
  maxAgeSec = DEFAULT_MAX_AGE_SEC,
) {
  if (snapshot === null || snapshot === undefined) {
    return { status: "empty", suggestion: null };
  }
  let parsed = snapshot;
  if (typeof snapshot === "string") {
    if (snapshot.trim().length === 0) {
      return { status: "empty", suggestion: null };
    }
    try {
      parsed = JSON.parse(snapshot);
    } catch {
      return { status: "invalid", suggestion: null };
    }
  }
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
    return { status: "invalid", suggestion: null };
  }
  if (parsed.paused === true) {
    return { status: "paused", suggestion: null };
  }
  if (typeof tid !== "string" || tid.trim().length === 0) {
    return { status: "empty", suggestion: null };
  }
  const terminals = parsed.terminals;
  if (
    terminals === null ||
    typeof terminals !== "object" ||
    Array.isArray(terminals) ||
    !Object.prototype.hasOwnProperty.call(terminals, tid)
  ) {
    return { status: "empty", suggestion: null };
  }
  const entry = terminals[tid];
  if (entry === null || typeof entry !== "object" || Array.isArray(entry)) {
    return { status: "empty", suggestion: null };
  }
  if (typeof entry.id !== "string" || entry.id.trim().length === 0) {
    return { status: "empty", suggestion: null };
  }
  if (typeof entry.text !== "string" || entry.text.trim().length === 0) {
    return { status: "empty", suggestion: null };
  }
  if (typeof entry.ts !== "number" || !Number.isFinite(entry.ts) || entry.ts <= 0) {
    return { status: "empty", suggestion: null };
  }
  if (
    typeof nowSec !== "number" ||
    !Number.isFinite(nowSec) ||
    typeof maxAgeSec !== "number" ||
    !Number.isFinite(maxAgeSec) ||
    maxAgeSec <= 0
  ) {
    return { status: "empty", suggestion: null };
  }
  if (nowSec - entry.ts > maxAgeSec) {
    return { status: "empty", suggestion: null };
  }
  const id = entry.id.trim();
  if (dismissedIds?.has(id) || acceptedIds?.has(id)) {
    return { status: "empty", suggestion: null };
  }
  return {
    status: "ready",
    suggestion: {
      id,
      text: entry.text,
      source: typeof entry.source === "string" ? entry.source.trim() : "",
      sid: typeof entry.sid === "string" ? entry.sid : "",
      ts: entry.ts,
      ms: typeof entry.ms === "number" && Number.isFinite(entry.ms) ? entry.ms : null,
      model_id: typeof entry.model_id === "string" ? entry.model_id : "",
    },
  };
}

/**
 * FIFO-bounded Set helper so dismissed/accepted stop IDs never leak memory.
 */
export function rememberBounded(set, id, max = DEFAULT_BOUNDED_MAX) {
  if (!set || typeof set.add !== "function") {
    throw new Error("rememberBounded requires a Set");
  }
  if (typeof id !== "string" || id.trim().length === 0) {
    return set;
  }
  if (typeof max !== "number" || !Number.isFinite(max) || max <= 0) {
    return set;
  }
  const normalized = id.trim();
  if (set.has(normalized)) {
    return set;
  }
  set.add(normalized);
  while (set.size > max) {
    const oldest = set.values().next().value;
    set.delete(oldest);
  }
  return set;
}

/**
 * Synchronously claim an ID in a FIFO-bounded Set.
 * Returns true if the ID was newly claimed, or false if already present or invalid.
 */
export function claimBounded(set, id, max = DEFAULT_BOUNDED_MAX) {
  if (!set || typeof set.add !== "function" || typeof set.has !== "function") {
    throw new Error("claimBounded requires a Set");
  }
  if (typeof id !== "string" || id.trim().length === 0) {
    return false;
  }
  if (typeof max !== "number" || !Number.isFinite(max) || max <= 0) {
    return false;
  }
  const normalized = id.trim();
  if (set.has(normalized)) {
    return false;
  }
  rememberBounded(set, normalized, max);
  return true;
}

/**
 * Build CLI arguments for `next-prompt accepted <id> --via herdr [--source <source>]`.
 */
export function buildAcceptedArgs(suggestion) {
  if (!suggestion || typeof suggestion.id !== "string" || suggestion.id.trim().length === 0) {
    throw new Error("buildAcceptedArgs requires suggestion.id");
  }
  const args = ["accepted", suggestion.id.trim(), "--via", "herdr"];
  if (typeof suggestion.source === "string" && suggestion.source.trim().length > 0) {
    args.push("--source", suggestion.source.trim());
  }
  return args;
}

/**
 * Return ordered CLI binary candidates for reporting `accepted` events.
 */
export function resolveBinaryCandidates(homeDir, platform) {
  const isWin =
    platform === "win32" ||
    platform === "windows" ||
    (!platform && isWindowsPath(homeDir));
  const home = typeof homeDir === "string" ? homeDir.trim() : "";
  const candidates = [];
  const pushUnique = (value) => {
    if (value && !candidates.includes(value)) {
      candidates.push(value);
    }
  };

  if (isWin) {
    pushUnique("next-prompt.exe");
    if (home.length > 0) {
      pushUnique(joinWithSep("\\", home, ".local", "bin", "next-prompt.exe"));
    }
    return candidates;
  }

  pushUnique("next-prompt");
  if (home.length > 0) {
    pushUnique(joinWithSep("/", home, ".local", "bin", "next-prompt"));
  } else {
    pushUnique(".local/bin/next-prompt");
  }
  pushUnique("/opt/homebrew/bin/next-prompt");
  pushUnique("/usr/local/bin/next-prompt");
  return candidates;
}

/**
 * Normalize an incoming `nextCommand()` payload into a mod action name ("insert" | "dismiss" | "").
 */
export function parseCommandName(raw) {
  let name = "";
  if (typeof raw === "string") {
    name = raw.trim();
  } else if (raw && typeof raw === "object") {
    if (typeof raw.name === "string") {
      name = raw.name.trim();
    } else if (typeof raw.command === "string") {
      name = raw.command.trim();
    }
  }
  if (name.startsWith("next-prompt.")) {
    return name.slice("next-prompt.".length);
  }
  return name;
}

/**
 * Collapse multi-line suggestion text into a clean single-line bar summary while
 * keeping the original text intact for pasting and tooltips.
 */
export function displaySummary(text) {
  if (typeof text !== "string") {
    return "";
  }
  return text.replace(/\s+/g, " ").trim();
}
