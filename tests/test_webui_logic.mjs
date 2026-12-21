// Zero-dependency Node tests for the browser settings UI served by `next-prompt ui`:
// form logic in cmd/next-prompt/webui/logic.js, parity with the Paseo panel and Go provider list,
// and static wiring checks between index.html, app.js and logic.js.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { copyFileSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve as resolvePath } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repo = process.argv[2] ? resolvePath(process.argv[2]) : resolvePath(here, "..");
const webui = join(repo, "cmd", "next-prompt", "webui");
const logic = await import(pathToFileURL(join(webui, "logic.js")).href);
const i18n = await import(pathToFileURL(join(webui, "i18n.js")).href);
const {
  PROVIDER_PRESETS,
  buildSaveRequest,
  describeIntegrationDrift,
  describeKeyHint,
  describeKeySource,
  describeUpdateApplyResult,
  describeUpdateCheck,
  hasOriginChange,
  hasRefreshableDrift,
  initialFormForProvider,
  readSessionToken,
  reconcileClearApiKey,
  reconcileClearApiKeyOnRefresh,
  reconcileUpdateCheckWithStatus,
  selectableModelChoices,
} = logic;

let passed = 0;
function test(name, fn) {
  try {
    fn();
    passed += 1;
  } catch (error) {
    console.error(`FAIL [webui] ${name}`);
    throw error;
  }
}

function provider(id, extra = {}) {
  return {
    id,
    protocol: "chat",
    default_protocol: "chat",
    saved_protocol: "",
    default_base_url: "https://api.openai.com",
    saved_base_url: "",
    effective_base_url: "https://api.openai.com",
    key_source: "none",
    has_saved_key: false,
    dual_auth: false,
    api_key_envs: ["OPENAI_API_KEY"],
    ...extra,
  };
}

function status(providers, extra = {}) {
  return { models: [], active_provider: "", providers, ...extra };
}

function saveInput(extra) {
  return {
    provider: "openai",
    status: status([provider("openai")]),
    model: "gpt-4o-mini",
    baseUrl: "",
    pinnedBaseUrl: "https://api.openai.com",
    protocol: "chat",
    apiKey: "",
    clearApiKey: false,
    dualAuth: false,
    skipProbe: false,
    ...extra,
  };
}

test("provider list matches the Paseo panel and the Go setup order", () => {
  const ids = PROVIDER_PRESETS.map((p) => p.id).sort();
  const paseo = readFileSync(join(repo, "paseo-plugin", "shared", "settings.ts"), "utf8");
  const paseoIds = [...paseo.match(/PROVIDER_IDS = \[([^\]]*)\]/)[1].matchAll(/"([a-z]+)"/g)].map((m) => m[1]).sort();
  assert.deepEqual(ids, paseoIds);
  const setup = readFileSync(join(repo, "cmd", "next-prompt", "setup.go"), "utf8");
  const goIds = [...setup.match(/setupProviderOrder = \[\]string\{([^}]*)\}/)[1].matchAll(/"([a-z]+)"/g)].map((m) => m[1]).sort();
  assert.deepEqual(ids, goIds);
});

test("initial form pins the effective endpoint and keeps defaults out of the field", () => {
  const st = status([provider("openai", { saved_base_url: "https://api.openai.com" })], {
    active_provider: "openai",
    models: ["openai:gpt-4o", "openai:gpt-4o-mini"],
  });
  const form = initialFormForProvider("openai", st);
  assert.equal(form.baseUrl, "");
  assert.equal(form.pinnedBaseUrl, "https://api.openai.com");
  assert.equal(form.model, "gpt-4o, gpt-4o-mini");

  const custom = initialFormForProvider(
    "custom",
    status([provider("custom", { saved_base_url: "https://gw.example/v1", default_base_url: "", effective_base_url: "https://gw.example/v1" })]),
  );
  assert.equal(custom.baseUrl, "https://gw.example/v1");
  assert.equal(custom.pinnedBaseUrl, "https://gw.example/v1");
  assert.equal(custom.model, "gpt-4o-mini");

  const broken = initialFormForProvider("openai", status([provider("openai", { saved_base_url: "<invalid-url>" })]));
  assert.equal(broken.hasMalformedSavedUrl, true);
  assert.equal(broken.baseUrl, "");
});

test("save request binds built-in providers to the pinned endpoint", () => {
  const built = buildSaveRequest(saveInput({ apiKey: " sk-1 " }));
  assert.equal(built.ok, true);
  assert.equal(built.payload.baseUrl, "https://api.openai.com");
  assert.equal(built.payload.apiKey, "sk-1");
  assert.equal(built.payload.protocol, undefined);
  assert.equal(built.payload.dualAuth, undefined);
});

test("save request validates required fields", () => {
  assert.equal(buildSaveRequest(saveInput({ model: "  " })).ok, false);
  assert.equal(buildSaveRequest(saveInput({ baseUrl: "<invalid-url>" })).ok, false);
  assert.equal(buildSaveRequest(saveInput({ provider: "custom", status: status([]), baseUrl: "" })).ok, false);
});

test("protocol is sent for custom, non-default choices and override resets", () => {
  assert.equal(buildSaveRequest(saveInput({ protocol: "responses" })).payload.protocol, "responses");
  const override = saveInput({ status: status([provider("openai", { saved_protocol: "responses" })]) });
  assert.equal(buildSaveRequest(override).payload.protocol, "chat");
  const custom = buildSaveRequest(
    saveInput({ provider: "custom", status: status([]), baseUrl: "https://gw.example/v1", dualAuth: true }),
  );
  assert.equal(custom.payload.protocol, "chat");
  assert.equal(custom.payload.dualAuth, true);
});

test("clear-key consent survives only when it still means the same thing", () => {
  assert.equal(reconcileClearApiKey(true, true, "", "https://api.openai.com"), true);
  assert.equal(reconcileClearApiKey(true, false, "", "https://api.openai.com"), false);
  assert.equal(reconcileClearApiKey(true, false, "https://proxy.example", "https://api.openai.com"), true);
  assert.equal(reconcileClearApiKeyOnRefresh(true, false, true, "https://proxy.example", "https://api.openai.com"), false);
  assert.equal(hasOriginChange("https://API.openai.com/v1", "https://api.openai.com"), false);

  const cleared = buildSaveRequest(
    saveInput({ apiKey: "ignored", clearApiKey: true, status: status([provider("openai", { has_saved_key: true })]) }),
  );
  assert.equal(cleared.payload.clearApiKey, true);
  assert.equal(cleared.payload.apiKey, undefined);
  const stale = buildSaveRequest(saveInput({ clearApiKey: true, apiKey: "sk-new" }));
  assert.equal(stale.payload.clearApiKey, undefined);
  assert.equal(stale.payload.apiKey, "sk-new");
});

test("key hints and badges never need the key itself", () => {
  assert.match(describeKeyHint(provider("openai", { key_source: "config" }), "openai"), /Leave blank/);
  assert.match(describeKeyHint(provider("openai", { key_source: "env:OPENAI_API_KEY" }), "openai"), /OPENAI_API_KEY/);
  assert.match(describeKeyHint(provider("openai"), "openai"), /OPENAI_API_KEY/);
  assert.equal(describeKeySource(provider("openai", { key_source: "config" })), "saved key");
  assert.equal(describeKeySource(undefined), "no key");
});

test("redacted model ids are not selectable", () => {
  const models = [
    { id: "p:a", display_id: "a", display_name: "A" },
    { id: "p:[redacted]", display_id: "x", display_name: "X" },
    { id: "p:b", display_id: "b", display_name: "B", redacted: true },
  ];
  assert.deepEqual(selectableModelChoices(models).map((m) => m.id), ["p:a"]);
});

test("session token comes from the fragment or this tab's stored copy only", () => {
  const tok = "a".repeat(64);
  const other = "b".repeat(64);
  assert.equal(readSessionToken(`#token=${tok}`, ""), tok);
  assert.equal(readSessionToken(`#token=${tok}`, other), tok);
  assert.equal(readSessionToken("", other), other);
  assert.equal(readSessionToken("#token=short", null), "");
  assert.equal(readSessionToken(`#token=${tok.toUpperCase()}`, "nope"), "");
});

test("app.js imports only logic.js exports and only touches ids that exist", () => {
  const app = readFileSync(join(webui, "app.js"), "utf8");
  const html = readFileSync(join(webui, "index.html"), "utf8");
  const imported = app.match(/import \{([^}]*)\} from "\.\/logic\.js"/)[1].split(",").map((s) => s.trim()).filter(Boolean);
  for (const name of imported) assert.ok(name in logic, `logic.js does not export ${name}`);
  const importedI18n = app.match(/import \{([^}]*)\} from "\.\/i18n\.js"/)[1].split(",").map((s) => s.trim()).filter(Boolean);
  for (const name of importedI18n) assert.ok(name in i18n, `i18n.js does not export ${name}`);
  const ids = new Set([...html.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]));
  for (const [, id] of app.matchAll(/\$\("([^"]+)"\)/g)) assert.ok(ids.has(id), `index.html has no #${id}`);
  for (const [, key] of html.matchAll(/\bdata-i18n(?:-[a-z-]+)?="([^"]+)"/g)) {
    assert.ok(key in i18n.MESSAGES.en, `index.html uses unknown i18n key: ${key}`);
  }
  for (const [, key] of app.matchAll(/\bt\("([^"]+)"/g)) {
    assert.ok(key in i18n.MESSAGES.en, `app.js uses unknown i18n key: ${key}`);
  }
  // The CSP forbids inline script and style; keep the page compatible with it.
  assert.doesNotMatch(html, /<script(?![^>]*\bsrc=)[^>]*>/);
  assert.doesNotMatch(html, /\sstyle=|<style|\son[a-z]+=/i);
});

test("app.js, logic.js and i18n.js parse as ES modules", () => {
  const dir = mkdtempSync(join(tmpdir(), "np-webui-"));
  try {
    for (const name of ["app.js", "logic.js", "i18n.js"]) {
      const target = join(dir, name.replace(/\.js$/, ".mjs"));
      copyFileSync(join(webui, name), target);
      const res = spawnSync(process.execPath, ["--check", target], { encoding: "utf8" });
      assert.equal(res.status, 0, `${name}: ${res.stderr}`);
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("refreshable drift detection only triggers on refreshable statuses", () => {
  assert.equal(hasRefreshableDrift({ runtime_status: "outdated" }), true);
  assert.equal(hasRefreshableDrift({ runtime_status: "exe_mismatch" }), true);
  assert.equal(hasRefreshableDrift({ runtime_status: "incomplete" }), true);
  assert.equal(hasRefreshableDrift({ herdr_status: "outdated" }), true);
  assert.equal(hasRefreshableDrift({ herdr_status: "incomplete" }), true);
  assert.equal(hasRefreshableDrift({ runtime_status: "modified", herdr_status: "unmanaged" }), false);
  assert.equal(hasRefreshableDrift({ runtime_status: "", herdr_status: "" }), false);
  assert.equal(hasRefreshableDrift(null), false);

  assert.equal(
    describeIntegrationDrift({ runtime_status: "outdated", herdr_status: "incomplete" }),
    "Integrations need refresh (runtime: outdated, herdr: incomplete).",
  );
  assert.equal(describeIntegrationDrift({ runtime_status: "modified" }), "");
});

test("update check view model handles all release statuses and install origins", () => {
  const upToDate = describeUpdateCheck({
    current: "v0.2.8",
    latest: "v0.2.8",
    status: "up_to_date",
    install_origin: "standalone",
    can_self_update: false,
    upgrade_command: "",
  });
  assert.equal(upToDate.message, "Up to date (v0.2.8)");
  assert.equal(upToDate.canSelfUpdate, false);
  assert.equal(upToDate.showCopyCommand, false);
  assert.equal(upToDate.showCommandText, false);
  assert.equal(upToDate.tone, "ok");

  const standalone = describeUpdateCheck({
    current: "v0.2.8",
    latest: "v0.3.0",
    status: "update_available",
    install_origin: "standalone",
    can_self_update: true,
    upgrade_command: "download v0.3.0 ...",
  });
  assert.equal(standalone.message, "Update available: v0.2.8 -> v0.3.0");
  assert.equal(standalone.canSelfUpdate, true);
  assert.equal(standalone.showCopyCommand, true);
  assert.equal(standalone.showCommandText, false);
  assert.equal(standalone.upgradeCommand, "next-prompt update --apply");

  const homebrew = describeUpdateCheck({
    current: "v0.2.8",
    latest: "v0.3.0",
    status: "update_available",
    install_origin: "homebrew",
    can_self_update: false,
    upgrade_command: "brew upgrade --cask delete-cloud/tap/next-prompt && next-prompt install --refresh",
  });
  assert.equal(homebrew.message, "Update available: v0.2.8 -> v0.3.0");
  assert.equal(homebrew.canSelfUpdate, false);
  assert.equal(homebrew.showCopyCommand, true);
  assert.equal(homebrew.showCommandText, true);
  assert.equal(homebrew.upgradeCommand, "brew upgrade --cask delete-cloud/tap/next-prompt && next-prompt install --refresh");

  const dev = describeUpdateCheck({
    current: "dev+abc123",
    current_raw: "dev+abc123",
    latest: "v0.3.0",
    status: "dev_build",
    install_origin: "standalone",
    can_self_update: false,
  });
  assert.equal(dev.message, "Development build (dev+abc123); latest release is v0.3.0");
  assert.equal(dev.canSelfUpdate, false);
  assert.equal(dev.showCopyCommand, false);

  const ahead = describeUpdateCheck({
    current: "v0.4.0",
    latest: "v0.3.0",
    status: "ahead",
    install_origin: "standalone",
    can_self_update: false,
  });
  assert.equal(ahead.message, "Ahead of latest release (v0.4.0 > v0.3.0)");
  assert.equal(ahead.canSelfUpdate, false);
  assert.equal(ahead.showCopyCommand, false);

  assert.throws(() => describeUpdateCheck({}), /missing status/);
});

test("update apply result formats updated and already-current states", () => {
  assert.equal(
    describeUpdateApplyResult({
      updated: true,
      previous: "v0.2.8",
      current: "v0.3.0",
      restart_note: "Reload Paseo plugin or restart T3 / Herdr if active.",
    }),
    "Updated v0.2.8 -> v0.3.0. Reload Paseo plugin or restart T3 / Herdr if active.",
  );
  assert.equal(
    describeUpdateApplyResult({ updated: false, previous: "v0.3.0", current: "v0.3.0" }),
    "Already up to date (v0.3.0).",
  );
  assert.throws(() => describeUpdateApplyResult(null), /missing result/);
});

test("reconcileUpdateCheckWithStatus clears stale update offer after binary replacement", () => {
  const stale = {
    current: "v0.2.8",
    latest: "v0.2.9",
    status: "update_available",
    install_origin: "standalone",
    can_self_update: true,
    upgrade_command: "Download from GitHub",
    runtime_status: "outdated",
    herdr_status: "",
  };
  const updated = reconcileUpdateCheckWithStatus(stale, {
    version: "0.2.9",
    runtime_status: "outdated",
    herdr_status: "",
  });
  assert.equal(updated.status, "up_to_date");
  assert.equal(updated.can_self_update, false);
  assert.equal(updated.current, "v0.2.9");
  assert.equal(updated.runtime_status, "outdated");

  const stillOlder = reconcileUpdateCheckWithStatus(stale, {
    version: "0.2.8",
    runtime_status: "",
    herdr_status: "",
  });
  assert.equal(stillOlder.status, "update_available");
  assert.equal(stillOlder.can_self_update, true);
  assert.equal(stillOlder.runtime_status, "");
});

test("app.js does not auto-check updates on page load", () => {
  const app = readFileSync(join(webui, "app.js"), "utf8");
  const mainBody = app.match(/async function main\(\)\s*\{[\s\S]*?\n\}/)?.[0] ?? "";
  assert.ok(mainBody.length > 0, "could not locate main() in app.js");
  assert.doesNotMatch(mainBody, /checkUpdates|update\/check/);
});

test("unified model state handles single, chain, mixed :nothink, dedupe and reorder", () => {
  const {
    appendUnifiedModel,
    composeUnifiedModelValue,
    deriveUnifiedModelState,
    moveUnifiedModel,
    removeUnifiedModel,
    replaceUnifiedModel,
    setUnifiedReasoningOff,
    stripNothinkSuffix,
  } = logic;

  assert.equal(stripNothinkSuffix("deepseek/flash:nothink"), "deepseek/flash");
  assert.deepEqual(deriveUnifiedModelState(""), { models: [], rawModels: [], reasoningMode: "off" });

  const allOff = deriveUnifiedModelState("a:nothink, b:nothink");
  assert.equal(allOff.reasoningMode, "off");
  assert.deepEqual(allOff.models, ["a", "b"]);
  assert.equal(composeUnifiedModelValue(allOff), "a:nothink, b:nothink");

  const mixed = deriveUnifiedModelState("a:nothink, b, a:nothink");
  assert.equal(mixed.reasoningMode, "mixed");
  assert.deepEqual(mixed.models, ["a", "b"]);
  assert.equal(composeUnifiedModelValue(mixed), "a:nothink, b");

  const moved = moveUnifiedModel(mixed, 1, -1);
  assert.equal(composeUnifiedModelValue(moved), "b, a:nothink");

  const replaced = replaceUnifiedModel(mixed, 0, "c:nothink");
  assert.equal(composeUnifiedModelValue(replaced), "c:nothink, b");

  const added = appendUnifiedModel(replaced, "b"); // duplicate ignored
  assert.equal(added.models.length, 2);
  const addedNew = appendUnifiedModel(added, "d");
  assert.deepEqual(addedNew.models, ["c", "b", "d"]);

  const removed = removeUnifiedModel(addedNew, 1);
  assert.deepEqual(removed.models, ["c", "d"]);

  const unifiedOff = setUnifiedReasoningOff(removed, true);
  assert.equal(composeUnifiedModelValue(unifiedOff), "c:nothink, d:nothink");
  const unifiedOn = setUnifiedReasoningOff(unifiedOff, false);
  assert.equal(composeUnifiedModelValue(unifiedOn), "c, d");
});

test("webui i18n has full en/zh-CN key & placeholder parity and detects locale", () => {
  const { DEFAULT_LOCALE, MESSAGES, createTranslator, detectLocale, normalizeLocale } = i18n;
  assert.equal(DEFAULT_LOCALE, "en");
  assert.equal(normalizeLocale("zh-CN"), "zh-CN");
  assert.equal(normalizeLocale("zh-Hans-SG"), "zh-CN");
  assert.equal(normalizeLocale("en-US"), "en");
  assert.equal(normalizeLocale(""), "en");
  assert.equal(detectLocale("zh-CN", "en-US"), "zh-CN");
  assert.equal(detectLocale("en", "zh-CN"), "en");
  assert.equal(detectLocale("fr", "zh-TW"), "zh-CN");

  const placeholders = (s) => [...new Set([...s.matchAll(/\{\{\s*([a-zA-Z0-9_]+)\s*\}\}/g)].map((m) => m[1]))].sort();
  const enKeys = Object.keys(MESSAGES.en).sort();
  const zhKeys = Object.keys(MESSAGES["zh-CN"]).sort();
  assert.deepEqual(zhKeys, enKeys);
  for (const key of enKeys) {
    assert.ok(typeof MESSAGES.en[key] === "string" && MESSAGES.en[key].length > 0, `empty en key: ${key}`);
    assert.ok(typeof MESSAGES["zh-CN"][key] === "string" && MESSAGES["zh-CN"][key].length > 0, `empty zh-CN key: ${key}`);
    assert.deepEqual(placeholders(MESSAGES["zh-CN"][key]), placeholders(MESSAGES.en[key]), `placeholder mismatch: ${key}`);
  }
  const tZh = createTranslator("zh-CN");
  assert.equal(tZh("status.updateAvailable", { current: "v1", latest: "v2" }), "发现新版本：v1 -> v2");
  const tEn = createTranslator("unknown");
  assert.equal(tEn("topbar.enabled"), "Enabled");
  assert.equal(tEn("missing.key"), "missing.key");
});

console.log(`ok [webui] ${passed} tests`);
