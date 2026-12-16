// Zero-dependency Node test suite for the official Herdr GUI (herdr-app) mod:
// verifies herdr-mod/logic.js behavior, herdr-mod/mod.json schema, herdr-mod/OVERVIEW.md,
// and syntax/runtime-safety checks on herdr-mod/main.js and herdr-mod/logic.js.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { dirname, join, resolve as resolvePath } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repo = process.argv[2] ? resolvePath(process.argv[2]) : resolvePath(here, "..");
const modDir = join(repo, "herdr-mod");

const logic = await import(pathToFileURL(join(modDir, "logic.js")).href);
const {
  REMOTE_STATE_FILE,
  buildAcceptedArgs,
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

test("herdr-mod/mod.json matches exact herdr-app 0.1.21 contract", () => {
  const raw = readFileSync(join(modDir, "mod.json"), "utf8");
  const mod = JSON.parse(raw);

  assert.equal(mod.place, "bottom");
  assert.equal(mod.size, 38);
  assert.equal(mod.title, "Next Prompt");

  assert.deepEqual(mod.overlay, {
    kind: "window",
    width: 560,
    height: 46,
    frame: "none",
    key: "next-prompt",
    keep: true,
  });

  assert.ok(Array.isArray(mod.palette), "palette must be an array");
  assert.equal(mod.palette.length, 3);

  const byCommand = new Map(mod.palette.map((entry) => [entry.command, entry]));
  const toggle = byCommand.get("mod.open");
  assert.ok(toggle, "palette must register mod.open");
  assert.equal(toggle.title, "Next Prompt: Toggle floating bar");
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

test("herdr-mod JS files respect herdr-app QuickJS runtime rules and paste-without-Enter contract", () => {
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
  ]) {
    assert.equal(forbidden.test(combined), false, `forbidden pattern ${forbidden} found in herdr-mod`);
  }

  assert.match(mainSrc, /if\s*\(\s*checking\(\)\s*\)\s*return;/, "init must guard side effects with checking()");
  assert.match(mainSrc, /window\(\)\?\.visible/, "must guard window() for null during herdr-app check");
  assert.match(mainSrc, /run\("terminal\.paste"\)/, "must paste via terminal.paste");
  assert.match(mainSrc, /cx\.read_from_clipboard\(\)/, "must capture/verify clipboard around paste");
  assert.match(mainSrc, /cx\.write_to_clipboard\(/, "must write clipboard for paste and restore");
  assert.match(mainSrc, /cx\.stop_propagation\(\)/, "controls must call stop_propagation for overlay drag");
  assert.match(mainSrc, /closeOverlay\(/, "overlay mode must support closeOverlay");
  assert.match(mainSrc, /async\s+close\s*\(/, "must implement async close(cx)");
  assert.match(mainSrc, /\.cancel\s*\(\)/, "close(cx) must cancel active FolderWatch");
});

test("herdr-mod/OVERVIEW.md documents state file, paste without Enter, palette, and keys.json", () => {
  const overview = readFileSync(join(modDir, "OVERVIEW.md"), "utf8");
  assert.match(overview, /herdr\/state\.json/);
  assert.match(overview, /terminal\.paste/);
  assert.match(overview, /next-prompt\.insert/);
  assert.match(overview, /alt-p/);
});

console.log(`herdr-mod tests: ${passed} passed, ${failed} failed`);
if (failed > 0) {
  process.exit(1);
}
