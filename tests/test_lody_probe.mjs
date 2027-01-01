// Exercise the probe even on CI hosts without a Lody installation.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const probe = fileURLToPath(new URL("./lody_probe.mjs", import.meta.url));
const registry = `
function agent(id) { return { id, version: "1", distribution: { npx: { package: id } } }; }
export const excluded = ["skip"];
export const hardcoded = [agent("one")];
export const regular = [...hardcoded, agent("two")];
`;
// Deliberately longer than regular. Bundle export aliases and order are unstable.
const compat = 'export const compat = [agent("three"), agent("four"), agent("five")];';
const setting = `
import * as lists from "./registry-generated-fixture.js";
export function getAcpBinaryManager() { return {}; }
export function mergeACPProcessEnv(launch, env) { return { ...env, ...launch.env }; }
export function withDefaultAcpPathEntries(env) { return env; }
export async function resolveACPProcessLaunchAsync({ cliType, agentType }) {
  const agents = [...lists.regular, ...(lists.compat ?? [])];
  if (cliType !== "registry" || !agents.some(a => a.id === agentType)) throw Error("unknown agent");
  return { command: "npx", args: [agentType] };
}
export function resolveACPProcessLaunch({ cliType, customAcp }) {
  if (cliType !== "custom") throw Error("expected custom launch");
  return { command: customAcp.command.replace(/^~/, process.env.HOME), args: customAcp.args };
}
`;
const helper = `
const NPX_COMMAND_NAMES = new Set(["npx"]);
function isNpxCommand(cmd) { return NPX_COMMAND_NAMES.has(cmd); }
function getLodyNpmCacheDir() { return join(getLodyDataDir(), "npm-cache"); }
function withLodyNpmCacheForNpx(cmd, env, options = {}) {
  return isNpxCommand(cmd) ? { ...env, npm_config_cache: getLodyNpmCacheDir() } : env;
}
`;
const wiring = `
const env = withLodyNpmCacheForNpx(
  launch.command, withDefaultAcpPathEntries(mergeACPProcessEnv(launch, base), id)
);
`;
const noImport = 'throw Error("startup bundle must never be imported");\n';

function run({ extra = "", owner = "start", wired = true, duplicate = false, runner = helper, error }) {
  const dir = mkdtempSync(join(tmpdir(), "lody-probe-"));
  try {
    const write = (name, source) => writeFileSync(join(dir, name), source);
    write("package.json", '{"type":"module"}');
    write("registry-generated-fixture.js", registry + extra);
    write("installation-profile-fixture.js", "export function getLodyDataDir() { return process.env.LODY_DATA_DIR; }");
    write("setting-fixture.js", setting + (owner === "setting" ? `
import { join } from "node:path";
import { getLodyDataDir } from "./installation-profile-fixture.js";
${helper}
export { withLodyNpmCacheForNpx as w };
` : ""));
    // Nightly also has a call in start. It must not mask broken wiring in the runner.
    write("start-fixture.js", noImport + (owner === "start" || duplicate ? helper : "") + wiring);
    if (owner === "acp-runner") {
      write("acp-runner-fixture.js", noImport + runner + (wired ? wiring : "") +
        "export { withLodyNpmCacheForNpx as w };");
    }
    const env = { LODY_CLI_DIR: dir, HOME: dir, NEXT_PROMPT_HOME: dir, LODY_DATA_DIR: dir };
    const result = spawnSync(process.execPath, [probe, dir], { env, encoding: "utf8", timeout: 10000 });
    if (error) {
      assert.equal(result.status, 1, result.stderr);
      assert.match(result.stderr, error);
      return;
    }
    assert.equal(result.status, 0, result.stderr);
    const data = JSON.parse(result.stdout);
    assert.equal(data.helperSource, owner);
    assert.equal(data.registryCount, 2);
    assert.deepEqual(data.counts, { binary: 0, npx: 2, uvx: 0, local: 0 });
    assert.deepEqual(data.agents.map(a => a.id), ["one", "two"]);
    assert.deepEqual(data.compatAgents.map(a => a.id), extra ? ["three", "four", "five"] : []);
    for (const agent of [...data.agents, ...data.compatAgents]) {
      assert.equal(agent.command, "npx");
      assert.deepEqual(agent.args, [agent.id]);
      assert.equal(agent.env.npm_config_cache, join(dir, "npm-cache"));
    }
    assert.equal(data.customProbe.command, join(dir, ".local/share/next-prompt/runtime/launchers/np-acp"));
    assert.deepEqual(data.customProbe.args, ["--source", "my-custom", "--", "~/bin/my-agent", "--stdio"]);
    console.log(`ok   [probe] ${owner} registry and custom launch`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

run({ owner: "setting" });
run({ owner: "start" });
run({ owner: "acp-runner", extra: compat });
run({ owner: "acp-runner", extra: "export const compat = [];", error: /Malformed registry/ });
run({ owner: "acp-runner", extra: 'export const compat = ["a","b","c","d","e","f"];', error: /Malformed registry/ });
run({ owner: "acp-runner", error: /Missing compat/ });
run({ extra: 'export const compat = [agent("one")];', error: /Duplicate.*one/ });
run({ extra: 'export const compat = [agent("three"), agent("three")];', error: /Duplicate.*three/ });
run({ extra: 'export const compat = [agent("three"), {}];', error: /Malformed registry/ });
run({ extra: 'export const other = [...hardcoded, agent("other")];', error: /Expected one registry/ });
run({ owner: "acp-runner", duplicate: true, error: /Expected one.*withLodyNpmCacheForNpx/ });
run({ owner: "acp-runner", runner: helper.replace("const NPX_COMMAND_NAMES", "const OTHER"), error: /Expected declaration of NPX_COMMAND_NAMES/ });
run({ owner: "acp-runner", wired: false, error: /no longer applies/ });
run({ owner: "acp-runner", extra: compat, wired: false, runner: helper + `
withLodyNpmCacheForNpx(cmd, env);
const startup = withDefaultAcpPathEntries(mergeACPProcessEnv(launch, base), id);
`, error: /no longer applies/ });
console.log("ok   [probe] rejects missing or malformed compat, duplicate IDs, ambiguous exports and broken wiring");
