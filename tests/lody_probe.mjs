// Run Lody's bundled launch resolution against fixtures in the caller's scratch directory.
import { existsSync, mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { pathToFileURL } from "node:url";

const requiredFunctions = [
  "resolveACPProcessLaunch", "resolveACPProcessLaunchAsync", "getAcpBinaryManager",
  "withLodyNpmCacheForNpx", "withDefaultAcpPathEntries", "mergeACPProcessEnv",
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
    if (registry.length && setting.length) return { dir: resolve(dir), registry, setting };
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
  // The full registry includes the separately exported hardcoded subset.
  const lists = values.filter(value => Array.isArray(value) && value.length &&
    value.every(agent => agent?.id && agent?.version && agent?.distribution));
  return lists.find(list => lists.every(other =>
    other === list || (other.length < list.length && other.every(agent => list.includes(agent)))));
}

function settingExports(values) {
  const exports = new Map(values.filter(value => typeof value === "function").map(fn => [fn.name, fn]));
  if (requiredFunctions.every(name => exports.has(name))) return Object.fromEntries(exports);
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
  const registry = await loadBundle(bundles.dir, bundles.registry, registryExport, "registry export");
  const {
    resolveACPProcessLaunch, resolveACPProcessLaunchAsync, getAcpBinaryManager,
    withLodyNpmCacheForNpx, withDefaultAcpPathEntries, mergeACPProcessEnv,
  } = await loadBundle(bundles.dir, bundles.setting, settingExports, "ACP resolver export");

  const manager = getAcpBinaryManager();
  manager.fetchImpl = () => { throw new Error("network download forbidden in tests"); };
  const binaryRoot = join(dataDir, "acp-bin");
  const counts = { binary: 0, npx: 0, uvx: 0, local: 0 };
  const agents = [];
  for (const agent of registry) {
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
    counts[kind]++;
    const env = withLodyNpmCacheForNpx(
      command, withDefaultAcpPathEntries(mergeACPProcessEnv(launch, process.env), id),
    );
    agents.push({ id, version, kind, command, args, env, hasBinaryDistribution });
  }
  const customProbe = resolveACPProcessLaunch({
    cliType: "custom",
    agentType: "my-custom",
    customAcp: {
      command: "~/.local/share/next-prompt/bin/np-acp",
      args: ["--source", "my-custom", "--", "~/bin/my-agent", "--stdio"],
    },
  });
  return {
    lodyCliDir: bundles.dir, registryCount: registry.length, counts, agents, customProbe,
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
