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
const {
  PROVIDER_PRESETS,
  buildSaveRequest,
  describeKeyHint,
  describeKeySource,
  hasOriginChange,
  initialFormForProvider,
  readSessionToken,
  reconcileClearApiKey,
  reconcileClearApiKeyOnRefresh,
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
  const ids = new Set([...html.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]));
  for (const [, id] of app.matchAll(/\$\("([^"]+)"\)/g)) assert.ok(ids.has(id), `index.html has no #${id}`);
  // The CSP forbids inline script and style; keep the page compatible with it.
  assert.doesNotMatch(html, /<script(?![^>]*\bsrc=)[^>]*>/);
  assert.doesNotMatch(html, /\sstyle=|<style|\son[a-z]+=/i);
});

test("app.js and logic.js parse as ES modules", () => {
  const dir = mkdtempSync(join(tmpdir(), "np-webui-"));
  try {
    for (const name of ["app.js", "logic.js"]) {
      const target = join(dir, name.replace(/\.js$/, ".mjs"));
      copyFileSync(join(webui, name), target);
      const res = spawnSync(process.execPath, ["--check", target], { encoding: "utf8" });
      assert.equal(res.status, 0, `${name}: ${res.stderr}`);
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

console.log(`ok [webui] ${passed} tests`);
