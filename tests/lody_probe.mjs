// Run Lody's bundled launch resolution against fixtures in the caller's scratch directory.
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { pathToFileURL } from "node:url";
import { runInNewContext } from "node:vm";

const requiredSettingFunctions = [
  "resolveACPProcessLaunch", "resolveACPProcessLaunchAsync", "getAcpBinaryManager",
  "withDefaultAcpPathEntries", "mergeACPProcessEnv",
];

function findBundles() {
  const dirs = [
    process.env.LODY_CLI_DIR,
    ...["Lody Nightly", "Lody"].map(
      app => `/Applications/${app}.app/Contents/Resources/app.asar.unpacked/resources/cli`,
    ),
  ];
  for (const dir of dirs) {
    if (!dir || !existsSync(dir)) continue;
    const files = readdirSync(dir);
    const registry = files.filter(file => /^registry-generated-.+\.js$/.test(file));
    const setting = files.filter(file => /^setting-.+\.js$/.test(file));
    const start = files.filter(file => /^start-.+\.js$/.test(file));
    const runner = files.filter(file => /^acp-runner-.+\.js$/.test(file));
    const installationProfile = files.filter(file => /^installation-profile-.+\.js$/.test(file));
    if (registry.length && setting.length) {
      return { dir: resolve(dir), registry, setting, start, runner, installationProfile };
    }
  }
}

async function loadBundle(dir, filenames, select, description) {
  const matches = [];
  for (const file of filenames) {
    const result = select(Object.values(await import(pathToFileURL(join(dir, file)).href)));
    if (result) matches.push(result);
  }
  if (matches.length !== 1) {
    throw new Error(`Expected one ${description} in ${dir}, found ${matches.length}`);
  }
  return matches[0];
}

function registryExport(values) {
  // Only the exclusion list may contain strings. Never discard an empty
  // export or a second string list as if it were another exclusion list.
  const arrays = values.filter(Array.isArray);
  const lists = arrays.filter(list => !list.every(item => typeof item === "string"));
  if (arrays.some(list => !list.length) || arrays.length - lists.length > 1) {
    throw new Error("Malformed registry export: empty list or multiple string lists");
  }
  if (!lists.length) return;
  for (const list of lists) {
    if (!list.every(agent => typeof agent?.id === "string" && agent.id && agent.version && agent.distribution)) {
      throw new Error("Malformed registry agent export");
    }
  }
  const pairs = [];
  for (const registry of lists) {
    for (const subset of lists) {
      if (subset.length < registry.length && subset.every(agent => registry.includes(agent))) {
        pairs.push({ registry, subset });
      }
    }
  }
  if (pairs.length !== 1 || lists.length > 3) {
    throw new Error(`Expected one registry with a hardcoded subset, found ${pairs.length} pairs in ${lists.length} lists`);
  }
  const { registry, subset } = pairs[0];
  const compat = lists.find(list => list !== registry && list !== subset) ?? [];
  const ids = new Set();
  for (const { id } of [...registry, ...compat]) {
    if (ids.has(id)) throw new Error(`Duplicate registry or compat ID: ${id}`);
    ids.add(id);
  }
  return { registry, compat };
}

function settingExports(values) {
  const exports = new Map(values.filter(value => typeof value === "function").map(fn => [fn.name, fn]));
  if (requiredSettingFunctions.every(name => exports.has(name))) return Object.fromEntries(exports);
}

function installationProfileExport(values) {
  const fn = values.find(value => typeof value === "function" && value.name === "getLodyDataDir");
  if (fn) return fn;
}

function extractConstStatement(source, name) {
  const match = new RegExp(`^(?:export\\s+)?(const\\s+${name}\\s*=[^\\n;]+;)`, "m").exec(source);
  if (!match) throw new Error(`Expected declaration of ${name} in Lody npm cache bundle`);
  return match[1];
}

function scanBalanced(source, openIndex, openChar, closeChar) {
  let depth = 0;
  let quote = null;
  for (let i = openIndex; i < source.length; i++) {
    const ch = source[i];
    const next = source[i + 1];
    if (quote) {
      if (ch === "\\") {
        i++;
      } else if (ch === quote) {
        quote = null;
      }
      continue;
    }
    if (ch === "/" && next === "/") {
      const nl = source.indexOf("\n", i + 2);
      if (nl < 0) break;
      i = nl;
      continue;
    }
    if (ch === "/" && next === "*") {
      const end = source.indexOf("*/", i + 2);
      if (end < 0) break;
      i = end + 1;
      continue;
    }
    if (ch === "'" || ch === "\"" || ch === "`") {
      quote = ch;
      continue;
    }
    if (ch === openChar) {
      depth++;
    } else if (ch === closeChar) {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

function extractFunctionDeclaration(source, name) {
  const match = new RegExp(`^(?:export\\s+)?function\\s+${name}\\s*\\(`, "m").exec(source);
  if (!match) throw new Error(`Expected function ${name} in Lody npm cache bundle`);
  const start = source.indexOf("function", match.index);
  const openParen = source.indexOf("(", start);
  const closeParen = scanBalanced(source, openParen, "(", ")");
  if (closeParen < 0) throw new Error(`Malformed parameter list for ${name} in Lody npm cache bundle`);
  const openBrace = source.indexOf("{", closeParen + 1);
  if (openBrace < 0) throw new Error(`Malformed function ${name} in Lody npm cache bundle`);
  const closeBrace = scanBalanced(source, openBrace, "{", "}");
  if (closeBrace < 0) throw new Error(`Unterminated function ${name} in Lody npm cache bundle`);
  return source.slice(start, closeBrace + 1);
}

async function loadNpmCacheHelper(bundles, resolvedSetting) {
  // Never import start or acp-runner: their dependency graphs initialize the CLI.
  const sources = [...bundles.setting, ...bundles.start, ...bundles.runner].map(file => ({
    file, source: readFileSync(join(bundles.dir, file), "utf8"),
  }));
  const declaration = /^(?:export\s+)?function\s+withLodyNpmCacheForNpx\s*\(/gm;
  const declarations = sources.flatMap(bundle =>
    Array.from(bundle.source.matchAll(declaration), () => bundle));
  if (declarations.length !== 1) {
    throw new Error(`Expected one withLodyNpmCacheForNpx declaration, found ${declarations.length}`);
  }
  const { file, source } = declarations[0];
  const helperSource = bundles.runner.includes(file) ? "acp-runner" : bundles.start.includes(file) ? "start" : "setting";
  // The nested environment pipeline must be the second argument of this call.
  const wired = /\bwithLodyNpmCacheForNpx\s*\(\s*[\w$]+(?:\.[\w$]+)*\s*,\s*withDefaultAcpPathEntries\s*\(\s*mergeACPProcessEnv\s*\(/;
  // Older setting bundles export the helper for use by the startup bundle.
  const exported = bundles.setting.includes(file) && typeof resolvedSetting.withLodyNpmCacheForNpx === "function";
  const launchSources = exported ? sources : declarations;
  if (!launchSources.some(bundle => wired.test(bundle.source))) {
    throw new Error(`Lody ${file} no longer applies withLodyNpmCacheForNpx to ACP launch env`);
  }
  if (exported) return { helperSource, withLodyNpmCacheForNpx: resolvedSetting.withLodyNpmCacheForNpx };
  const getLodyDataDir = await loadBundle(
    bundles.dir, bundles.installationProfile, installationProfileExport, "getLodyDataDir export",
  );
  const snippet = [
    extractConstStatement(source, "NPX_COMMAND_NAMES"),
    extractFunctionDeclaration(source, "isNpxCommand"),
    extractFunctionDeclaration(source, "getLodyNpmCacheDir"),
    extractFunctionDeclaration(source, "withLodyNpmCacheForNpx"),
    "withLodyNpmCacheForNpx;",
  ].join("\n");
  const fn = runInNewContext(snippet, { join, homedir, getLodyDataDir });
  if (typeof fn !== "function") {
    throw new Error(`Failed to instantiate withLodyNpmCacheForNpx from ${file}`);
  }
  return { helperSource, withLodyNpmCacheForNpx: fn };
}

function seedBinary(manager, root, agent) {
  const { entry, platformArch } = manager.resolveEntry(agent);
  if (!entry) throw new Error(`${agent.id} has no binary for ${platformArch}`);
  const dir = manager.targetDir(agent.id, agent.version, platformArch);
  const command = resolve(dir, entry.cmd);
  for (const [parent, child] of [[root, dir], [dir, command]]) {
    const path = relative(parent, child);
    if (!path || path === ".." || path.startsWith(`..${sep}`) || isAbsolute(path)) {
      throw new Error(`Binary fixture for ${agent.id} escapes its scratch directory: ${child}`);
    }
  }
  mkdirSync(dirname(command), { recursive: true });
  writeFileSync(command, "#!/bin/sh\nexit 99\n", { mode: 0o755, flag: "wx" });
  writeFileSync(join(dir, ".lody-complete"), "", { flag: "wx" });
}

async function probe(bundles, dataDir) {
  process.env.LODY_DATA_DIR = dataDir;
  const { registry, compat } = await loadBundle(bundles.dir, bundles.registry, registryExport, "registry export");
  const resolvedSetting = await loadBundle(bundles.dir, bundles.setting, settingExports, "ACP resolver export");
  const {
    resolveACPProcessLaunch, resolveACPProcessLaunchAsync, getAcpBinaryManager,
    withDefaultAcpPathEntries, mergeACPProcessEnv,
  } = resolvedSetting;
  const { helperSource, withLodyNpmCacheForNpx } = await loadNpmCacheHelper(bundles, resolvedSetting);
  if (helperSource === "acp-runner" && !compat.length) {
    throw new Error("Missing compat registry export for acp-runner layout");
  }

  const manager = getAcpBinaryManager();
  manager.fetchImpl = () => { throw new Error("network download forbidden in tests"); };
  const binaryRoot = join(dataDir, "acp-bin");
  const counts = { binary: 0, npx: 0, uvx: 0, local: 0 };
  const agents = [];
  const compatAgents = [];
  for (const agent of [...registry, ...compat]) {
    const { id, version, distribution } = agent;
    const hasBinaryDistribution = Object.keys(distribution.binary ?? {}).length > 0;
    const binaryOnly = hasBinaryDistribution &&
      !distribution.local?.command && !distribution.npx?.package && !distribution.uvx?.package;
    if (binaryOnly) seedBinary(manager, binaryRoot, agent);

    const launch = await resolveACPProcessLaunchAsync({ cliType: "registry", agentType: id });
    const { command, args } = launch;
    const executable = basename(command);
    const kind = command.startsWith(binaryRoot + sep) ? "binary" :
      (executable === "npx" || executable === "uvx") ? executable : "local";
    const env = withLodyNpmCacheForNpx(
      command, withDefaultAcpPathEntries(mergeACPProcessEnv(launch, process.env), id),
    );
    const result = { id, version, kind, command, args, env, hasBinaryDistribution };
    if (compat.includes(agent)) {
      compatAgents.push(result);
    } else {
      counts[kind]++;
      agents.push(result);
    }
  }
  const customProbe = resolveACPProcessLaunch({
    cliType: "custom",
    agentType: "my-custom",
    customAcp: {
      command: "~/.local/share/next-prompt/runtime/launchers/np-acp",
      args: ["--source", "my-custom", "--", "~/bin/my-agent", "--stdio"],
    },
  });
  return {
    lodyCliDir: bundles.dir, helperSource, registryCount: registry.length, counts, agents, compatAgents, customProbe,
    platform: process.platform, arch: process.arch,
  };
}

const bundles = findBundles();
if (!bundles) {
  console.log(JSON.stringify({ skipped: true, reason: "Lody CLI bundle was not found" }));
  process.exitCode = 2;
} else {
  const dataDir = process.argv[2];
  if (!dataDir || !isAbsolute(dataDir) || dataDir !== process.env.LODY_DATA_DIR ||
      !process.env.HOME || !process.env.NEXT_PROMPT_HOME) {
    throw new Error("Pass the absolute scratch LODY_DATA_DIR and set scratch HOME and NEXT_PROMPT_HOME");
  }
  console.log(JSON.stringify(await probe(bundles, dataDir)));
}
