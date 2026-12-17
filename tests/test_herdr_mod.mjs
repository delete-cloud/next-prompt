// Zero-dependency Node test suite for the official Herdr GUI (herdr-app) mod:
// verifies herdr-mod/logic.js behavior, herdr-mod/mod.json schema, herdr-mod/OVERVIEW.md,
// and syntax/runtime-safety checks on herdr-mod/main.js and herdr-mod/logic.js.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve as resolvePath } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repo = process.argv[2] ? resolvePath(process.argv[2]) : resolvePath(here, "..");
const modDir = join(repo, "herdr-mod");

const logic = await import(pathToFileURL(join(modDir, "logic.js")).href);
const {
  REMOTE_STATE_FILE,
  buildAcceptedArgs,
  claimBounded,
  displaySummary,
  parseCommandName,
  parseTerminalAddress,
  rememberBounded,
  resolveBinaryCandidates,
  selectSuggestion,
  stateDirFor,
  stateFileFor,
} = logic;

let passed = 0;
let failed = 0;

function test(name, fn) {
  try {
    fn();
    console.log(`PASS [herdr-mod] ${name}`);
    passed += 1;
  } catch (err) {
    console.error(`FAIL [herdr-mod] ${name}: ${err?.stack || err}`);
    failed += 1;
  }
}

async function testAsync(name, fn) {
  try {
    await fn();
    console.log(`PASS [herdr-mod] ${name}`);
    passed += 1;
  } catch (err) {
    console.error(`FAIL [herdr-mod] ${name}: ${err?.stack || err}`);
    failed += 1;
  }
}

// --- parseTerminalAddress ---

test("parseTerminalAddress parses local terminal IDs", () => {
  assert.deepEqual(parseTerminalAddress("t7"), { machine: null, tid: "t7" });
  assert.deepEqual(parseTerminalAddress("  t42  "), { machine: null, tid: "t42" });
  assert.deepEqual(parseTerminalAddress("pane_12-a"), { machine: null, tid: "pane_12-a" });
});

test("parseTerminalAddress parses remote machine/tid addresses", () => {
  assert.deepEqual(parseTerminalAddress("kina-o6n/t7"), { machine: "kina-o6n", tid: "t7" });
  assert.deepEqual(parseTerminalAddress("  prod-eu-1/t99  "), { machine: "prod-eu-1", tid: "t99" });
});

test("parseTerminalAddress rejects empty, non-string, and malformed addresses", () => {
  for (const bad of ["", "   ", null, undefined, 123, {}, "/", "/t7", "kina-o6n/", "a/b/c", "kina o6n/t7", "t 7"]) {
    assert.equal(parseTerminalAddress(bad), null, `expected null for ${JSON.stringify(bad)}`);
  }
});

// --- stateDirFor & stateFileFor ---

test("stateDirFor and stateFileFor resolve POSIX home and custom dataDir", () => {
  assert.equal(stateDirFor("/Users/kina"), "/Users/kina/.local/share/next-prompt/herdr");
  assert.equal(stateFileFor("/Users/kina"), "/Users/kina/.local/share/next-prompt/herdr/state.json");
  assert.equal(stateDirFor("/home/dev/"), "/home/dev/.local/share/next-prompt/herdr");
  assert.equal(stateFileFor("/home/dev///"), "/home/dev/.local/share/next-prompt/herdr/state.json");
  assert.equal(stateDirFor("/Users/kina", "/var/tmp/np-data/"), "/var/tmp/np-data/herdr");
  assert.equal(stateFileFor("/Users/kina", "/var/tmp/np-data/"), "/var/tmp/np-data/herdr/state.json");
});

test("stateDirFor and stateFileFor resolve Windows home and custom dataDir", () => {
  assert.equal(
    stateDirFor("C:\\Users\\kina"),
    "C:\\Users\\kina\\.local\\share\\next-prompt\\herdr",
  );
  assert.equal(
    stateFileFor("C:\\Users\\kina\\"),
    "C:\\Users\\kina\\.local\\share\\next-prompt\\herdr\\state.json",
  );
  assert.equal(
    stateDirFor("C:\\Users\\kina", "D:\\data\\np\\"),
    "D:\\data\\np\\herdr",
  );
  assert.equal(
    stateFileFor("C:\\Users\\kina", "D:\\data\\np\\"),
    "D:\\data\\np\\herdr\\state.json",
  );
});

test("stateDirFor and stateFileFor produce relative remote paths when homeDir is omitted", () => {
  assert.equal(REMOTE_STATE_FILE, ".local/share/next-prompt/herdr/state.json");
  assert.equal(stateDirFor(""), ".local/share/next-prompt/herdr");
  assert.equal(stateFileFor(""), ".local/share/next-prompt/herdr/state.json");
  assert.equal(stateFileFor(null, null), REMOTE_STATE_FILE);
});

// --- selectSuggestion ---

test("selectSuggestion handles invalid JSON and non-object snapshots", () => {
  assert.deepEqual(selectSuggestion("{not-json", "t7", 1700000100), {
    status: "invalid",
    suggestion: null,
  });
  assert.deepEqual(selectSuggestion("[]", "t7", 1700000100), {
    status: "invalid",
    suggestion: null,
  });
  assert.deepEqual(selectSuggestion("42", "t7", 1700000100), {
    status: "invalid",
    suggestion: null,
  });
  assert.deepEqual(selectSuggestion(["bad"], "t7", 1700000100), {
    status: "invalid",
    suggestion: null,
  });
});

test("selectSuggestion returns empty on null/empty snapshots or missing terminal", () => {
  assert.deepEqual(selectSuggestion(null, "t7", 1700000100), { status: "empty", suggestion: null });
  assert.deepEqual(selectSuggestion("   ", "t7", 1700000100), { status: "empty", suggestion: null });
  assert.deepEqual(selectSuggestion({ v: 1, paused: false, terminals: {} }, "t7", 1700000100), {
    status: "empty",
    suggestion: null,
  });
  assert.deepEqual(selectSuggestion({ v: 1, paused: false, terminals: { t7: { id: "s1", text: "go", ts: 1700000000 } } }, "", 1700000100), {
    status: "empty",
    suggestion: null,
  });
});

test("selectSuggestion returns paused when snapshot.paused is true even with active terminal entry", () => {
  const snap = JSON.stringify({
    v: 1,
    updated_at: 1700000100,
    paused: true,
    terminals: {
      t7: { id: "stop-1", text: "run tests", source: "codex", sid: "s1", ts: 1700000090, ms: 200, model_id: "m1" },
    },
  });
  assert.deepEqual(selectSuggestion(snap, "t7", 1700000100), {
    status: "paused",
    suggestion: null,
  });
});

test("selectSuggestion selects exact suggestion for matching terminal and isolates concurrent terminals", () => {
  const snap = JSON.stringify({
    v: 1,
    updated_at: 1700000100,
    paused: false,
    terminals: {
      t1: {
        id: "stop-1",
        text: "run go test -race ./...",
        source: "codex",
        sid: "sess-1",
        ts: 1700000050,
        ms: 480,
        model_id: "deepseek:deepseek-flash:nothink",
      },
      t2: {
        id: "stop-2",
        text: "check git diff",
        source: "claude",
        sid: "sess-2",
        ts: 1700000060,
        ms: 310,
        model_id: "haiku",
      },
    },
  });

  assert.deepEqual(selectSuggestion(snap, "t1", 1700000100), {
    status: "ready",
    suggestion: {
      id: "stop-1",
      text: "run go test -race ./...",
      source: "codex",
      sid: "sess-1",
      ts: 1700000050,
      ms: 480,
      model_id: "deepseek:deepseek-flash:nothink",
    },
  });

  assert.deepEqual(selectSuggestion(snap, "t2", 1700000100), {
    status: "ready",
    suggestion: {
      id: "stop-2",
      text: "check git diff",
      source: "claude",
      sid: "sess-2",
      ts: 1700000060,
      ms: 310,
      model_id: "haiku",
    },
  });

  assert.deepEqual(selectSuggestion(snap, "t3", 1700000100), { status: "empty", suggestion: null });
  // Prototype key guard
  assert.deepEqual(selectSuggestion(snap, "toString", 1700000100), { status: "empty", suggestion: null });
  assert.deepEqual(selectSuggestion(snap, "__proto__", 1700000100), { status: "empty", suggestion: null });
});

test("selectSuggestion validates id, text, finite ts, maxAgeSec boundary, dismissedIds, and acceptedIds", () => {
  const base = (entry) => ({ v: 1, paused: false, terminals: { t7: entry } });
  const now = 1700002000;

  // Missing or invalid fields
  assert.equal(selectSuggestion(base({ id: "", text: "ok", ts: now }), "t7", now).status, "empty");
  assert.equal(selectSuggestion(base({ id: "   ", text: "ok", ts: now }), "t7", now).status, "empty");
  assert.equal(selectSuggestion(base({ id: "s1", text: "", ts: now }), "t7", now).status, "empty");
  assert.equal(selectSuggestion(base({ id: "s1", text: "   ", ts: now }), "t7", now).status, "empty");
  assert.equal(selectSuggestion(base({ id: "s1", text: "ok", ts: 0 }), "t7", now).status, "empty");
  assert.equal(selectSuggestion(base({ id: "s1", text: "ok", ts: Number.NaN }), "t7", now).status, "empty");
  assert.equal(selectSuggestion(base({ id: "s1", text: "ok", ts: Number.POSITIVE_INFINITY }), "t7", now).status, "empty");

  // Exact maxAgeSec boundary (default 1800)
  assert.equal(selectSuggestion(base({ id: "s1", text: "ok", ts: now - 1800 }), "t7", now).status, "ready");
  assert.equal(selectSuggestion(base({ id: "s1", text: "ok", ts: now - 1801 }), "t7", now).status, "empty");
  // Custom maxAgeSec
  assert.equal(selectSuggestion(base({ id: "s1", text: "ok", ts: now - 60 }), "t7", now, null, null, 60).status, "ready");
  assert.equal(selectSuggestion(base({ id: "s1", text: "ok", ts: now - 61 }), "t7", now, null, null, 60).status, "empty");
  // Minor future clock skew from remote host still allowed
  assert.equal(selectSuggestion(base({ id: "s1", text: "ok", ts: now + 5 }), "t7", now).status, "ready");

  // Dismissed & accepted filtering
  const dismissed = new Set(["s-dismissed"]);
  const accepted = new Set(["s-accepted"]);
  assert.equal(
    selectSuggestion(base({ id: "s-dismissed", text: "ok", ts: now }), "t7", now, dismissed, accepted).status,
    "empty",
  );
  assert.equal(
    selectSuggestion(base({ id: "s-accepted", text: "ok", ts: now }), "t7", now, dismissed, accepted).status,
    "empty",
  );
  assert.equal(
    selectSuggestion(base({ id: "s-fresh", text: "ok", ts: now }), "t7", now, dismissed, accepted).status,
    "ready",
  );
});

// --- rememberBounded ---

test("rememberBounded enforces FIFO cap without memory leak", () => {
  const s = new Set();
  rememberBounded(s, "a", 3);
  rememberBounded(s, "b", 3);
  rememberBounded(s, "c", 3);
  assert.deepEqual([...s], ["a", "b", "c"]);

  // Duplicate add does not evict
  rememberBounded(s, "b", 3);
  assert.deepEqual([...s], ["a", "b", "c"]);

  // Adding fourth evicts oldest ("a")
  rememberBounded(s, "d", 3);
  assert.deepEqual([...s], ["b", "c", "d"]);
  assert.equal(s.has("a"), false);

  // Empty/non-string ignored
  rememberBounded(s, "", 3);
  rememberBounded(s, "   ", 3);
  assert.deepEqual([...s], ["b", "c", "d"]);
});

test("claimBounded returns true only on first claim and enforces FIFO cap", () => {
  const s = new Set();
  assert.equal(claimBounded(s, "a", 2), true);
  assert.equal(claimBounded(s, " a ", 2), false);
  assert.equal(claimBounded(s, "", 2), false);
  assert.equal(claimBounded(s, "b", 2), true);
  assert.equal(claimBounded(s, "c", 2), true);
  assert.deepEqual([...s], ["b", "c"]);
  assert.equal(claimBounded(s, "a", 2), true);
  assert.deepEqual([...s], ["c", "a"]);
});

// --- buildAcceptedArgs ---

test("buildAcceptedArgs formats accepted CLI arguments with and without source", () => {
  assert.deepEqual(buildAcceptedArgs({ id: "stop-9", source: "codex" }), [
    "accepted",
    "stop-9",
    "--via",
    "herdr",
    "--source",
    "codex",
  ]);
  assert.deepEqual(buildAcceptedArgs({ id: "stop-9" }), ["accepted", "stop-9", "--via", "herdr"]);
  assert.deepEqual(buildAcceptedArgs({ id: "stop-9", source: "   " }), ["accepted", "stop-9", "--via", "herdr"]);
  assert.throws(() => buildAcceptedArgs({ id: "" }), /suggestion\.id/);
  assert.throws(() => buildAcceptedArgs(null), /suggestion\.id/);
});

// --- resolveBinaryCandidates ---

test("resolveBinaryCandidates returns ordered candidates for Unix, remote Unix, and Windows", () => {
  assert.deepEqual(resolveBinaryCandidates("/Users/kina", "darwin"), [
    "next-prompt",
    "/Users/kina/.local/bin/next-prompt",
    "/opt/homebrew/bin/next-prompt",
    "/usr/local/bin/next-prompt",
  ]);
  assert.deepEqual(resolveBinaryCandidates("/home/dev/", "linux"), [
    "next-prompt",
    "/home/dev/.local/bin/next-prompt",
    "/opt/homebrew/bin/next-prompt",
    "/usr/local/bin/next-prompt",
  ]);
  assert.deepEqual(resolveBinaryCandidates("", "unix"), [
    "next-prompt",
    ".local/bin/next-prompt",
    "/opt/homebrew/bin/next-prompt",
    "/usr/local/bin/next-prompt",
  ]);
  assert.deepEqual(resolveBinaryCandidates("C:\\Users\\kina", "win32"), [
    "next-prompt.exe",
    "C:\\Users\\kina\\.local\\bin\\next-prompt.exe",
  ]);
  // Inferred Windows platform from Windows homeDir when platform is omitted
  assert.deepEqual(resolveBinaryCandidates("C:\\Users\\kina\\"), [
    "next-prompt.exe",
    "C:\\Users\\kina\\.local\\bin\\next-prompt.exe",
  ]);
});

// --- parseCommandName & displaySummary ---

test("parseCommandName and displaySummary normalize commands and multi-line text", () => {
  assert.equal(parseCommandName("insert"), "insert");
  assert.equal(parseCommandName("next-prompt.insert"), "insert");
  assert.equal(parseCommandName({ name: "dismiss" }), "dismiss");
  assert.equal(parseCommandName({ command: "next-prompt.dismiss" }), "dismiss");
  assert.equal(parseCommandName(null), "");
  assert.equal(displaySummary("run tests\n  then commit\tnow"), "run tests then commit now");
});

// --- herdr-mod/mod.json schema validation ---

test("herdr-mod/mod.json matches exact herdr-app 0.1.21 floating-card contract", () => {
  const raw = readFileSync(join(modDir, "mod.json"), "utf8");
  const mod = JSON.parse(raw);

  assert.equal(mod.place, "none");
  assert.equal(mod.size, undefined, "floating-card mod must not declare a docked bar size");
  assert.equal(mod.title, "Next Prompt");

  assert.deepEqual(mod.overlay, {
    kind: "window",
    frame: "none",
    at: { x: 480, y: 9999 },
    key: "next-prompt-card",
    keep: true,
  });
  assert.equal(mod.overlay.width, undefined, "overlay must omit fixed width so empty div() collapses to 0x0");
  assert.equal(mod.overlay.height, undefined, "overlay must omit fixed height so empty div() collapses to 0x0");

  assert.ok(Array.isArray(mod.palette), "palette must be an array");
  assert.equal(mod.palette.length, 3);

  const byCommand = new Map(mod.palette.map((entry) => [entry.command, entry]));
  const toggle = byCommand.get("mod.open");
  assert.ok(toggle, "palette must register mod.open");
  assert.equal(toggle.title, "Next Prompt: Toggle floating card");
  assert.deepEqual(toggle.args, { name: "next-prompt" });

  const insert = byCommand.get("next-prompt.insert");
  assert.ok(insert, "palette must register next-prompt.insert");
  assert.equal(insert.title, "Next Prompt: Insert suggestion");

  const dismiss = byCommand.get("next-prompt.dismiss");
  assert.ok(dismiss, "palette must register next-prompt.dismiss");
  assert.equal(dismiss.title, "Next Prompt: Dismiss suggestion");
});

// --- Syntax & static runtime contract checks on main.js, logic.js, OVERVIEW.md ---

test("herdr-mod/main.js and herdr-mod/logic.js pass node --check", () => {
  for (const file of ["main.js", "logic.js"]) {
    const res = spawnSync(process.execPath, ["--check", join(modDir, file)], { encoding: "utf8" });
    assert.equal(
      res.status,
      0,
      `node --check ${file} failed (status ${res.status}): ${res.stderr || res.stdout}`,
    );
  }
});

test("herdr-mod JS files respect herdr-app QuickJS runtime rules and single-card contract", () => {
  const mainSrc = readFileSync(join(modDir, "main.js"), "utf8");
  const logicSrc = readFileSync(join(modDir, "logic.js"), "utf8");
  const combined = mainSrc + "\n" + logicSrc;

  for (const forbidden of [
    /\bnode:/,
    /\brequire\s*\(/,
    /\bprocess\./,
    /\bsetTimeout\s*\(/,
    /\bsetInterval\s*\(/,
    /\bdocument\./,
    /\bglobalThis\./,
    /terminal\.send_key/,
    /waiting for turn/i,
    /next-prompt · paused/i,
    /np-close-overlay-btn/,
    /\bcloseOverlay\b/,
  ]) {
    assert.equal(forbidden.test(combined), false, `forbidden pattern ${forbidden} found in herdr-mod`);
  }

  assert.match(mainSrc, /if\s*\(\s*checking\(\)\s*\)\s*return;/, "init must guard side effects with checking()");
  assert.match(mainSrc, /window\(\)\?\.visible/, "must guard window() for null during herdr-app check");
  assert.match(mainSrc, /placement\(\)/, "must inspect placement() for native layout floating block support");
  assert.match(mainSrc, /run\("terminal\.paste"\)/, "must paste via terminal.paste");
  assert.match(mainSrc, /cx\.read_from_clipboard\(\)/, "must capture/verify clipboard around paste");
  assert.match(mainSrc, /cx\.write_to_clipboard\(/, "must write clipboard for paste and restore");
  assert.match(mainSrc, /cx\.stop_propagation\(\)/, "controls must call stop_propagation for overlay drag");
  assert.match(mainSrc, /async\s+close\s*\(/, "must implement async close(cx)");
  assert.match(mainSrc, /\.cancel\s*\(\)/, "close(cx) must cancel active FolderWatch");
});

test("herdr-mod/OVERVIEW.md documents floating card activation, state file, paste without Enter, palette, and keys.json", () => {
  const overview = readFileSync(join(modDir, "OVERVIEW.md"), "utf8");
  assert.match(overview, /herdr\/state\.json/);
  assert.match(overview, /terminal\.paste/);
  assert.match(overview, /Next Prompt: Toggle floating card/);
  assert.match(overview, /mod\.open/);
  assert.match(overview, /next-prompt\.insert/);
  assert.match(overview, /alt-p/);
  assert.match(overview, /"global"\s*:\s*\{\s*"alt-p"\s*:\s*"next-prompt\.insert"/);
  assert.match(overview, /when clipboard read is permitted/i);
});

// --- Behavioral runtime tests against real herdr-mod/main.js with host stubs ---

let harnessSeq = 0;

function flattenTree(node, out = []) {
  if (!node || typeof node !== "object") return out;
  out.push(node);
  if (Array.isArray(node.children)) {
    for (const child of node.children) {
      if (child && typeof child === "object") {
        flattenTree(child, out);
      }
    }
  }
  return out;
}

async function withMainHarness(hostOverrides, fn) {
  const tmp = mkdtempSync(join(tmpdir(), "np-herdr-mod-test-"));
  harnessSeq += 1;
  try {
    const logicUrl = pathToFileURL(join(modDir, "logic.js")).href;
    const rawMain = readFileSync(join(modDir, "main.js"), "utf8");
    const rewrittenMain = rawMain
      .replace(/from\s+["']gpui-kit["']/g, 'from "./gpui-kit.mjs"')
      .replace(/from\s+["']gpui-base["']/g, 'from "./gpui-base.mjs"')
      .replace(/from\s+["']herdr["']/g, 'from "./herdr.mjs"')
      .replace(/from\s+["']\.\/logic\.js["']/g, `from ${JSON.stringify(logicUrl)}`);

    const nodeFactory =
      `function makeNode(tag) {\n` +
      `  const meta = { tag, nodeId: null, calls: [], children: [], text: [] };\n` +
      `  const proxy = new Proxy(meta, {\n` +
      `    get(target, prop) {\n` +
      `      if (prop === "then") return undefined;\n` +
      `      if (prop === "__meta") return target;\n` +
      `      return (...args) => {\n` +
      `        target.calls.push({ method: String(prop), args });\n` +
      `        if (prop === "id") target.nodeId = args[0];\n` +
      `        if (prop === "child") {\n` +
      `          for (const arg of args) {\n` +
      `            if (typeof arg === "string") target.text.push(arg);\n` +
      `            else if (arg && arg.__meta) target.children.push(arg.__meta);\n` +
      `          }\n` +
      `        }\n` +
      `        return proxy;\n` +
      `      };\n` +
      `    },\n` +
      `  });\n` +
      `  return proxy;\n` +
      `}\n`;

    writeFileSync(
      join(tmp, "gpui-kit.mjs"),
      `export class View {}\n${nodeFactory}export function div() { return makeNode("div"); }\n`,
    );
    writeFileSync(
      join(tmp, "gpui-base.mjs"),
      `${nodeFactory}export function h_flex() { return makeNode("h_flex"); }\nexport function v_flex() { return makeNode("v_flex"); }\n`,
    );
    writeFileSync(
      join(tmp, "herdr.mjs"),
      `const state = {\n` +
        `  checking: () => false,\n` +
        `  exec: async () => ({ code: 0, stdout: "", stderr: "" }),\n` +
        `  focused: () => ({ terminal: "t7", shown: null }),\n` +
        `  home: () => "/Users/test",\n` +
        `  nextCommand: () => new Promise(() => {}),\n` +
        `  placement: () => null,\n` +
        `  props: () => ({}),\n` +
        `  readTextFile: async () => null,\n` +
        `  run: () => {},\n` +
        `  setShared: () => null,\n` +
        `  theme: () => new Proxy({}, { get: (_t, prop) => \`theme:\${String(prop)}\` }),\n` +
        `  watchFolder: () => Object.assign(new Promise(() => {}), { cancel() {} }),\n` +
        `  window: () => ({ visible: true }),\n` +
        `};\n` +
        `export function __setHost(overrides) { Object.assign(state, overrides); }\n` +
        `export const checking = (...a) => state.checking(...a);\n` +
        `export const exec = (...a) => state.exec(...a);\n` +
        `export const focused = (...a) => state.focused(...a);\n` +
        `export const home = (...a) => state.home(...a);\n` +
        `export const nextCommand = (...a) => state.nextCommand(...a);\n` +
        `export const placement = (...a) => state.placement(...a);\n` +
        `export const props = (...a) => state.props(...a);\n` +
        `export const readTextFile = (...a) => state.readTextFile(...a);\n` +
        `export const run = (...a) => state.run(...a);\n` +
        `export const setShared = (...a) => state.setShared(...a);\n` +
        `export const theme = (...a) => state.theme(...a);\n` +
        `export const watchFolder = (...a) => state.watchFolder(...a);\n` +
        `export const window = (...a) => state.window(...a);\n`,
    );
    writeFileSync(join(tmp, "main.mjs"), rewrittenMain);

    const herdrMod = await import(pathToFileURL(join(tmp, "herdr.mjs")).href);
    herdrMod.__setHost(hostOverrides || {});
    const mainMod = await import(pathToFileURL(join(tmp, "main.mjs")).href);
    await fn({ NextPromptBar: mainMod.default, setHost: herdrMod.__setHost });
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
}

function makeMockCx(opts = {}) {
  const timers = [];
  const spawns = [];
  const writes = [];
  const sleeps = [];
  let notifyCount = 0;

  const cx = {
    read_from_clipboard: opts.readClipboard ?? (() => undefined),
    write_to_clipboard: (text) => {
      writes.push(text);
      if (opts.onWriteClipboard) opts.onWriteClipboard(text);
    },
    notify: () => {
      notifyCount += 1;
    },
    timer: {
      after: (ms, cb) => {
        timers.push({ ms, cb });
      },
    },
    spawn: (fn) => {
      const p = Promise.resolve().then(() => fn(cx));
      spawns.push(p);
      return p;
    },
    sleep: (ms) => {
      sleeps.push(ms);
      if (opts.onSleep) return opts.onSleep(ms);
      return Promise.resolve();
    },
  };
  return {
    cx,
    timers,
    spawns,
    writes,
    sleeps,
    get notifyCount() {
      return notifyCount;
    },
  };
}

function freshSnapshot(entries) {
  const now = Math.floor(Date.now() / 1000);
  const terminals = {};
  for (const [tid, item] of Object.entries(entries)) {
    terminals[tid] = { ts: now, source: "codex", sid: "s1", ...item };
  }
  return JSON.stringify({ v: 1, updated_at: now, paused: false, terminals });
}

await testAsync("main.js insertActive pastes even when cx.read_from_clipboard throws (herdr-app 0.1.21)", async () => {
  const ranCommands = [];
  const execCalls = [];
  await withMainHarness(
    {
      checking: () => true,
      run: (cmd) => ranCommands.push(cmd),
      exec: async (bin, args, opts) => {
        execCalls.push({ bin, args, opts });
        return { code: 0, stdout: "", stderr: "" };
      },
      focused: () => ({ terminal: "t7", shown: null }),
    },
    async ({ NextPromptBar }) => {
      const bar = new NextPromptBar();
      const mock = makeMockCx({
        readClipboard: () => {
          throw new Error("reading the clipboard is not granted; declare capabilities.clipboard.read in the manifest");
        },
      });
      bar.init({}, mock.cx);
      bar.localRaw = freshSnapshot({ t7: { id: "stop-no-read", text: "go test ./..." } });

      bar.insertActive(mock.cx);
      await Promise.all(mock.spawns);

      assert.deepEqual(mock.writes, ["go test ./..."]);
      assert.deepEqual(ranCommands, ["terminal.paste"]);
      assert.equal(mock.timers.length, 0, "must not schedule restore timer when clipboard read threw");
      assert.equal(mock.notifyCount, 1);
      assert.equal(execCalls.length, 1);
      assert.deepEqual(execCalls[0].args, ["accepted", "stop-no-read", "--via", "herdr", "--source", "codex"]);
      assert.equal(bar.currentState().status, "empty");
    },
  );
});

await testAsync("main.js insertActive restores clipboard when read succeeds and guards timer read errors", async () => {
  const ranCommands = [];
  let clip = "previous clip";
  let throwOnRestoreRead = false;

  await withMainHarness(
    {
      checking: () => true,
      run: (cmd) => ranCommands.push(cmd),
      focused: () => ({ terminal: "t7", shown: null }),
    },
    async ({ NextPromptBar }) => {
      const bar = new NextPromptBar();
      const mock = makeMockCx({
        readClipboard: () => {
          if (throwOnRestoreRead) {
            throw new Error("clipboard read denied");
          }
          return clip;
        },
        onWriteClipboard: (text) => {
          clip = text;
        },
      });
      bar.init({}, mock.cx);
      bar.localRaw = freshSnapshot({ t7: { id: "stop-restore-ok", text: "git status" } });

      bar.insertActive(mock.cx);
      assert.equal(clip, "git status");
      assert.deepEqual(ranCommands, ["terminal.paste"]);
      assert.equal(mock.timers.length, 1);
      assert.equal(mock.timers[0].ms, 500);

      // Run restore timer while clipboard still holds pasted suggestion -> restores previous clip.
      mock.timers[0].cb(mock.cx);
      assert.equal(clip, "previous clip");

      // Second suggestion: timer read throws -> does not throw or overwrite clipboard.
      bar.localRaw = freshSnapshot({ t7: { id: "stop-restore-throw", text: "git diff" } });
      bar.insertActive(mock.cx);
      assert.equal(clip, "git diff");
      assert.equal(mock.timers.length, 2);
      throwOnRestoreRead = true;
      assert.doesNotThrow(() => mock.timers[1].cb(mock.cx));
      assert.equal(clip, "git diff");
    },
  );
});

await testAsync("main.js prevents double-paste across docked and floating overlay copies", async () => {
  const ranCommands = [];
  const execCalls = [];
  const sharedCalls = [];

  await withMainHarness(
    {
      run: (cmd) => ranCommands.push(cmd),
      exec: async (bin, args) => {
        execCalls.push({ bin, args });
        return { code: 0, stdout: "", stderr: "" };
      },
      setShared: (key, val) => {
        sharedCalls.push({ key, val });
        return null;
      },
      focused: () => ({ terminal: "t7", shown: null }),
    },
    async ({ NextPromptBar }) => {
      const docked = new NextPromptBar();
      const overlay = new NextPromptBar();
      const cx1 = makeMockCx({ readClipboard: () => { throw new Error("denied"); } });
      const cx2 = makeMockCx({ readClipboard: () => { throw new Error("denied"); } });

      docked.init({}, cx1.cx);
      overlay.init({ overlay: "ov-1" }, cx2.cx);
      // Clear background watch/command loop tasks so we only await spawns from insertActive.
      cx1.spawns.length = 0;
      cx2.spawns.length = 0;
      const snap = freshSnapshot({ t7: { id: "stop-shared-1", text: "run tests" } });
      docked.localRaw = snap;
      overlay.localRaw = snap;

      // Both copies receive next-prompt.insert synchronously / back-to-back.
      docked.insertActive(cx1.cx);
      overlay.insertActive(cx2.cx);
      await Promise.all([...cx1.spawns, ...cx2.spawns]);

      assert.deepEqual(ranCommands, ["terminal.paste"], "must paste exactly once across both copies");
      assert.deepEqual(cx1.writes, ["run tests"]);
      assert.deepEqual(cx2.writes, [], "second copy must not write clipboard");
      assert.equal(execCalls.length, 1, "must report accepted exactly once");
      assert.ok(sharedCalls.length >= 1, "must notify sibling copy via setShared");
      assert.equal(docked.currentState().status, "empty");
      assert.equal(overlay.currentState().status, "empty");

      // Shared dismiss also hides suggestion on sibling copy.
      const snap2 = freshSnapshot({ t7: { id: "stop-shared-2", text: "commit changes" } });
      docked.localRaw = snap2;
      overlay.localRaw = snap2;
      const beforeShared = sharedCalls.length;
      overlay.dismissActive(cx2.cx);
      assert.equal(docked.currentState().status, "empty");
      assert.equal(overlay.currentState().status, "empty");
      assert.ok(sharedCalls.length > beforeShared, "dismiss must notify sibling copy via setShared");

      await docked.close(cx1.cx);
      await overlay.close(cx2.cx);
    },
  );
});

await testAsync("main.js prefers focused()?.shown over focused()?.terminal", async () => {
  await withMainHarness(
    {
      checking: () => true,
      focused: () => ({ terminal: "t1", shown: "t2" }),
    },
    async ({ NextPromptBar, setHost }) => {
      const bar = new NextPromptBar();
      const mock = makeMockCx();
      bar.init({}, mock.cx);
      bar.localRaw = freshSnapshot({
        t1: { id: "s1", text: "from t1" },
        t2: { id: "s2", text: "from t2" },
      });

      assert.equal(bar.currentState().suggestion?.text, "from t2");

      setHost({ focused: () => ({ terminal: "t1", shown: null }) });
      assert.equal(bar.currentState().suggestion?.text, "from t1");
    },
  );
});

await testAsync("main.js catches synchronous watchFolder throw and pauses retry polling while hidden", async () => {
  let visible = true;
  let watchCalls = 0;
  let failWatch = true;

  await withMainHarness(
    {
      window: () => ({ visible }),
      watchFolder: () => {
        watchCalls += 1;
        if (failWatch) {
          throw new Error("ENOENT: stateDir missing");
        }
        return Object.assign(new Promise(() => {}), { cancel() {} });
      },
    },
    async ({ NextPromptBar }) => {
      const bar = new NextPromptBar();
      let sleepCount = 0;
      const mock = makeMockCx({
        onSleep: async () => {
          sleepCount += 1;
          // After first retry sleep while visible, hide window so polling must pause.
          if (sleepCount === 1) {
            visible = false;
          }
        },
      });
      bar.init({}, mock.cx);
      // Let spawned local watch run through initial sync throw -> sleep -> hide -> pause.
      await new Promise((r) => setTimeout(r, 20));
      const callsWhileHidden = watchCalls;
      assert.equal(callsWhileHidden, 1, "synchronous throw caught and polling paused once hidden");
      assert.equal(bar.localWatchRunning, false, "watcher loop should stop while hidden");

      // When window becomes visible again and render runs, watcher restarts.
      failWatch = false;
      visible = true;
      bar.render(mock.cx);
      await new Promise((r) => setTimeout(r, 20));
      assert.equal(watchCalls, 2, "render should restart watchFolder when window becomes visible");
      assert.equal(bar.localWatchRunning, true);

      await bar.close(mock.cx);
    },
  );
});

await testAsync("main.js renders empty div() when idle or paused, and renders floating card in overlay and layout float modes", async () => {
  await withMainHarness(
    {
      checking: () => true,
      focused: () => ({ terminal: "t7", shown: null }),
      placement: () => null,
    },
    async ({ NextPromptBar, setHost }) => {
      const card = new NextPromptBar();
      const mock = makeMockCx();
      card.init({}, mock.cx);

      // 1. Empty state -> bare div() with zero children and zero styling calls.
      const emptyTree = card.render(mock.cx).__meta;
      assert.equal(emptyTree.tag, "div");
      assert.equal(emptyTree.nodeId, null);
      assert.equal(emptyTree.children.length, 0);
      assert.equal(emptyTree.text.length, 0);
      assert.equal(emptyTree.calls.length, 0);

      // 2. Paused state -> still bare div() even with a fresh suggestion in terminals.
      const now = Math.floor(Date.now() / 1000);
      card.localRaw = JSON.stringify({
        v: 1,
        updated_at: now,
        paused: true,
        terminals: { t7: { id: "s-paused", text: "should not render", source: "codex", ts: now } },
      });
      const pausedTree = card.render(mock.cx).__meta;
      assert.equal(pausedTree.tag, "div");
      assert.equal(pausedTree.children.length, 0);
      assert.equal(pausedTree.text.length, 0);
      assert.equal(pausedTree.calls.length, 0);

      // 3. Ready state in frameless overlay window mode (placement() === null).
      card.localRaw = freshSnapshot({ t7: { id: "s-ready-1", text: "line 1\nline 2", source: "agy" } });
      const overlayTree = card.render(mock.cx).__meta;
      assert.equal(overlayTree.tag, "h_flex");
      assert.equal(overlayTree.nodeId, "np-card");
      const overlayMethods = new Set(overlayTree.calls.map((c) => c.method));
      assert.ok(overlayMethods.has("bg"), "overlay card must draw theme background");
      assert.ok(overlayMethods.has("border_1"), "overlay card must draw theme border");
      assert.ok(overlayMethods.has("shadow_lg"), "overlay card must draw shadow");

      const nodes = flattenTree(overlayTree);
      const textNode = nodes.find((n) => n.nodeId === "np-suggestion-text");
      assert.ok(textNode, "must render suggestion text node");
      assert.deepEqual(textNode.text, ["line 1 line 2"]);
      const tooltipCall = textNode.calls.find((c) => c.method === "tooltip");
      assert.deepEqual(tooltipCall?.args, ["line 1\nline 2"], "tooltip must show full multiline text");

      const insertNode = nodes.find((n) => n.nodeId === "np-insert-btn");
      assert.ok(insertNode, "must render Insert button");
      assert.deepEqual(insertNode.text, ["Insert"]);

      const dismissNode = nodes.find((n) => n.nodeId === "np-dismiss-btn");
      assert.ok(dismissNode, "must render × dismiss button");
      assert.deepEqual(dismissNode.text, ["×"]);

      assert.equal(
        nodes.find((n) => n.nodeId === "np-close-overlay-btn"),
        undefined,
        "must not render a second close button",
      );

      // 4. Ready state in horizontal layout floating block mode (placement() != null, vertical=false).
      setHost({ placement: () => ({ edge: "bottom", align: "center", vertical: false, hovered: false, dragging: false }) });
      const floatTree = card.render(mock.cx).__meta;
      assert.equal(floatTree.tag, "h_flex");
      assert.equal(floatTree.nodeId, "np-card");
      const floatMethods = new Set(floatTree.calls.map((c) => c.method));
      assert.equal(floatMethods.has("bg"), false, "layout floating block must reuse Herdr's native frame background");
      assert.equal(floatMethods.has("border_1"), false, "layout floating block must reuse Herdr's native frame border");
      assert.equal(floatMethods.has("shadow_lg"), false, "layout floating block must reuse Herdr's native frame shadow");

      // 5. Ready state in vertical layout floating block mode (left/right edge).
      setHost({ placement: () => ({ edge: "left", align: "center", vertical: true, hovered: false, dragging: false }) });
      const verticalTree = card.render(mock.cx).__meta;
      assert.equal(verticalTree.tag, "v_flex");
      assert.equal(verticalTree.nodeId, "np-card");
    },
  );
});

console.log(`herdr-mod tests: ${passed} passed, ${failed} failed`);
if (failed > 0) {
  process.exit(1);
}
