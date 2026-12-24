// Pure form logic for the next-prompt browser UI. Mirrors paseo-plugin/client/settings_logic.ts so
// both settings surfaces bind credentials to the same endpoint rules. No DOM access here.

export const INVALID_URL_SENTINEL = "<invalid-url>";

export const PROVIDER_PRESETS = Object.freeze([
  { id: "deepseek", label: "DeepSeek", suggestedModel: "deepseek-chat", needsApiKey: true },
  { id: "magpie", label: "Magpie (local gateway)", suggestedModel: "deepseek/deepseek-flash:nothink", needsApiKey: false },
  { id: "openai", label: "OpenAI", suggestedModel: "gpt-4o-mini", needsApiKey: true },
  { id: "anthropic", label: "Anthropic", suggestedModel: "claude-haiku-4-5", needsApiKey: true },
  { id: "openrouter", label: "OpenRouter", suggestedModel: "openai/gpt-4o-mini", needsApiKey: true },
  { id: "google", label: "Google Gemini", suggestedModel: "gemini-2.5-flash", needsApiKey: true },
  { id: "moonshot", label: "Moonshot (Kimi)", suggestedModel: "kimi-k2.5", needsApiKey: true },
  { id: "zai", label: "Z.ai (GLM)", suggestedModel: "glm-4.5-flash", needsApiKey: true },
  { id: "ollama", label: "Ollama (local)", suggestedModel: "qwen2.5:7b", needsApiKey: false },
  { id: "custom", label: "Custom endpoint", suggestedModel: "gpt-4o-mini", needsApiKey: false },
]);

export const PROTOCOL_OPTIONS = Object.freeze([
  { label: "OpenAI Chat Completions (chat)", value: "chat" },
  { label: "Anthropic Messages (messages)", value: "messages" },
  { label: "OpenAI Responses (responses)", value: "responses" },
  { label: "Google Gemini (gemini)", value: "gemini" },
]);

export const CLAUDE_POLICY_OPTIONS = Object.freeze([
  { label: "Default (show in Paseo; respect in Claude CLI)", value: "default" },
  { label: "Override (show next-prompt everywhere)", value: "override" },
  { label: "Shadow (predict silently for metrics)", value: "shadow" },
  { label: "Respect (disable next-prompt for Claude)", value: "respect" },
]);

export function isProviderId(value) {
  return PROVIDER_PRESETS.some((preset) => preset.id === value);
}

export function isProtocolId(value) {
  return PROTOCOL_OPTIONS.some((option) => option.value === value);
}

export function presetFor(provider) {
  return PROVIDER_PRESETS.find((preset) => preset.id === provider) ?? PROVIDER_PRESETS[0];
}

export function stripNothinkSuffix(rawId) {
  const trimmed = String(rawId ?? "").trim();
  if (trimmed.endsWith(":nothink")) {
    return trimmed.slice(0, -":nothink".length).trim();
  }
  return trimmed;
}

export function deriveUnifiedModelState(rawModel) {
  const rawEntries = String(rawModel ?? "")
    .split(",")
    .map((part) => part.trim())
    .filter(Boolean);
  if (rawEntries.length === 0) {
    return { models: [], rawModels: [], reasoningMode: "off" };
  }
  const models = [];
  const rawModels = [];
  const seen = new Set();
  let withNothink = 0;
  let withoutNothink = 0;
  for (const entry of rawEntries) {
    const bare = stripNothinkSuffix(entry);
    if (!bare || seen.has(bare)) continue;
    seen.add(bare);
    models.push(bare);
    rawModels.push(entry);
    if (entry.endsWith(":nothink")) withNothink += 1;
    else withoutNothink += 1;
  }
  const reasoningMode = withNothink > 0 && withoutNothink > 0 ? "mixed" : withNothink > 0 ? "off" : "on";
  return { models, rawModels, reasoningMode };
}

export function composeUnifiedModelValue(state) {
  const out = [];
  const seen = new Set();
  for (let i = 0; i < state.models.length; i += 1) {
    const bare = stripNothinkSuffix(state.models[i] ?? "");
    if (!bare || seen.has(bare)) continue;
    seen.add(bare);
    if (state.reasoningMode === "mixed") {
      const raw = String(state.rawModels[i] ?? "").trim();
      out.push(raw && stripNothinkSuffix(raw) === bare ? raw : bare);
    } else if (state.reasoningMode === "off") {
      out.push(`${bare}:nothink`);
    } else {
      out.push(bare);
    }
  }
  return out.join(", ");
}

export function replaceUnifiedModel(state, index, nextId) {
  const bare = stripNothinkSuffix(nextId);
  if (!bare) return state;
  const models = [...state.models];
  const rawModels = [...state.rawModels];
  const prevRaw = rawModels[index] ?? "";
  const preserveSuffix = state.reasoningMode === "mixed" && prevRaw.endsWith(":nothink");
  models[index] = bare;
  rawModels[index] = state.reasoningMode === "off" || preserveSuffix ? `${bare}:nothink` : bare;
  return { ...state, models, rawModels };
}

export function appendUnifiedModel(state, nextId) {
  const bare = stripNothinkSuffix(nextId);
  if (!bare || state.models.includes(bare)) return state;
  const rawEntry = state.reasoningMode === "off" ? `${bare}:nothink` : bare;
  return {
    ...state,
    models: [...state.models, bare],
    rawModels: [...state.rawModels, rawEntry],
  };
}

export function removeUnifiedModel(state, index) {
  if (state.models.length <= 1) return state;
  return {
    ...state,
    models: state.models.filter((_, i) => i !== index),
    rawModels: state.rawModels.filter((_, i) => i !== index),
  };
}

export function moveUnifiedModel(state, index, delta) {
  const target = index + delta;
  if (index < 0 || index >= state.models.length || target < 0 || target >= state.models.length) {
    return state;
  }
  const models = [...state.models];
  const rawModels = [...state.rawModels];
  const [m] = models.splice(index, 1);
  models.splice(target, 0, m);
  const [r] = rawModels.splice(index, 1);
  rawModels.splice(target, 0, r);
  return { ...state, models, rawModels };
}

export function setUnifiedReasoningOff(state, skipReasoning) {
  const reasoningMode = skipReasoning ? "off" : "on";
  const rawModels = state.models.map((bare) => (skipReasoning ? `${bare}:nothink` : bare));
  return { ...state, reasoningMode, rawModels };
}

export function filterModelChoices(choices, query) {
  const q = String(query ?? "").trim().toLowerCase();
  if (!q) return [...choices];
  return choices.filter(
    (item) =>
      String(item.id ?? "").toLowerCase().includes(q) ||
      Boolean(item.display_name && String(item.display_name).toLowerCase().includes(q)),
  );
}

export function slotRoleLabel(index) {
  return index === 0 ? "Primary" : `Fallback ${index}`;
}

export function stripProviderPrefix(models, provider) {
  const prefix = `${provider}:`;
  return models.map((id) => (id.startsWith(prefix) ? id.slice(prefix.length) : id)).join(", ");
}

function cleanEditableUrl(url) {
  const trimmed = (url ?? "").trim();
  if (!trimmed || trimmed === INVALID_URL_SENTINEL) return "";
  return trimmed;
}

export function urlOrigin(raw) {
  const clean = cleanEditableUrl(raw);
  if (!clean) return "";
  try {
    const parsed = new URL(clean);
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return "";
    return parsed.origin.toLowerCase();
  } catch {
    return "";
  }
}

export function hasOriginChange(candidateUrl, referenceUrl) {
  const a = urlOrigin(candidateUrl);
  const b = urlOrigin(referenceUrl);
  return Boolean(a && b && a !== b);
}

export function reconcileClearApiKey(clearApiKey, hasSavedKey, nextBaseUrl, pinnedBaseUrl) {
  if (!clearApiKey) return false;
  if (hasSavedKey) return true;
  return hasOriginChange(nextBaseUrl, pinnedBaseUrl);
}

export function reconcileClearApiKeyOnRefresh(clearApiKey, prevHasSavedKey, nextHasSavedKey, typedBaseUrl, effectivePinnedUrl) {
  if (!clearApiKey) return false;
  // Never silently convert a keyless origin-change consent into deleting a newly saved credential.
  if (prevHasSavedKey !== nextHasSavedKey) return false;
  return reconcileClearApiKey(clearApiKey, nextHasSavedKey, typedBaseUrl, effectivePinnedUrl);
}

export function selectableModelChoices(models) {
  return models.filter(
    (item) => !item.redacted && !item.id.includes("[redacted]") && !item.display_id.includes("[redacted]"),
  );
}

export function providerInfo(status, provider) {
  return status?.providers?.find((p) => p.id === provider);
}

export function initialFormForProvider(provider, status) {
  const info = providerInfo(status, provider);
  const preset = presetFor(provider);
  const rawProto = info?.saved_protocol || info?.protocol || info?.default_protocol || "chat";
  const protocol = isProtocolId(rawProto) ? rawProto : "chat";
  const hasMalformedSavedUrl = info?.saved_base_url === INVALID_URL_SENTINEL;
  const savedClean = cleanEditableUrl(info?.saved_base_url);
  const defaultClean = cleanEditableUrl(info?.default_base_url);
  const effectiveClean = cleanEditableUrl(info?.effective_base_url);
  const pinnedBaseUrl = provider === "custom" ? savedClean : effectiveClean || defaultClean;
  const baseUrl = provider === "custom" ? savedClean : savedClean && savedClean !== defaultClean ? savedClean : "";
  const model =
    status && status.active_provider === provider && status.models.length > 0
      ? stripProviderPrefix(status.models, provider)
      : preset.suggestedModel;
  return {
    provider,
    protocol,
    baseUrl,
    pinnedBaseUrl,
    dualAuth: info?.dual_auth ?? false,
    model,
    hasMalformedSavedUrl,
  };
}

export function buildSaveRequest(input) {
  const model = input.model.trim();
  if (!model) {
    return { ok: false, error: "Enter a model ID before saving.", errorCode: "empty_model" };
  }
  const typedBaseUrl = input.baseUrl.trim();
  if (typedBaseUrl === INVALID_URL_SENTINEL) {
    return { ok: false, error: "Enter a valid Base URL (http:// or https://).", errorCode: "invalid_base_url" };
  }
  if (input.provider === "custom" && !typedBaseUrl) {
    return { ok: false, error: "Base URL is required for a custom endpoint.", errorCode: "custom_base_url_required" };
  }

  const info = providerInfo(input.status, input.provider);

  // Bind built-in provider saves to the endpoint pinned when the form was opened,
  // never a concurrently refreshed endpoint from an unrelated toggle/policy update.
  const pinnedFallbackUrl =
    input.provider !== "custom"
      ? cleanEditableUrl(input.pinnedBaseUrl) ||
        cleanEditableUrl(info?.effective_base_url) ||
        cleanEditableUrl(info?.default_base_url)
      : "";
  const effectiveBaseUrl = typedBaseUrl || pinnedFallbackUrl || undefined;

  // Send protocol for custom endpoints, non-default choices, or when resetting a saved override.
  const hasSavedProtocolOverride = Boolean(info?.saved_protocol && info.saved_protocol !== info.default_protocol);
  const sendProtocol =
    input.provider === "custom" ||
    hasSavedProtocolOverride ||
    (Boolean(info?.default_protocol) && input.protocol !== info?.default_protocol);

  const apiKey = input.apiKey.trim();
  const originReferenceUrl =
    cleanEditableUrl(input.pinnedBaseUrl) ||
    (input.provider === "custom" ? cleanEditableUrl(info?.saved_base_url) : pinnedFallbackUrl);
  const effectiveClearApiKey = reconcileClearApiKey(
    input.clearApiKey,
    Boolean(info?.has_saved_key),
    typedBaseUrl,
    originReferenceUrl,
  );

  return {
    ok: true,
    payload: {
      provider: input.provider,
      model,
      baseUrl: effectiveBaseUrl,
      protocol: sendProtocol ? input.protocol : undefined,
      apiKey: effectiveClearApiKey ? undefined : apiKey || undefined,
      clearApiKey: effectiveClearApiKey || undefined,
      dualAuth: input.provider === "custom" ? input.dualAuth : undefined,
      skipProbe: input.skipProbe,
    },
  };
}

export function describeKeyHint(info, provider) {
  if (!info) return "Stored in owner-only config.json (0600).";
  if (info.key_source === "config") {
    return "Saved in owner-only config.json (0600). Leave blank to keep the existing key.";
  }
  if (info.key_source.startsWith("env:")) {
    return `Using ${info.key_source.slice(4)} from the environment. Enter a key only to save one in config.json.`;
  }
  if (info.key_source === "default") {
    return "Using the default local gateway key. Leave blank unless your gateway requires a token.";
  }
  if (provider === "ollama") {
    return "Optional for local Ollama. Enter a key only if your Ollama server requires auth.";
  }
  if (info.api_key_envs.length > 0) {
    return `Not configured yet. Paste your API key here, or set ${info.api_key_envs.join(" / ")}.`;
  }
  return "Optional. Stored in owner-only config.json (0600).";
}

export function describeKeySource(info) {
  if (!info) return "no key";
  if (info.key_source === "config") return "saved key";
  if (info.key_source.startsWith("env:")) return `env ${info.key_source.slice(4)}`;
  if (info.key_source === "default") return "default key";
  return "no key";
}

export function describeStatusHint(status) {
  const parts = [];
  if (status.models.length > 0) {
    parts.push(
      status.models_env
        ? `Model: ${status.models.join(", ")} (overridden by ${status.models_env})`
        : `Model: ${status.models.join(", ")}`,
    );
  } else {
    parts.push("No model configured yet. Choose a provider below.");
  }
  if (status.version) parts.push(`CLI ${status.version}`);
  if (status.cache_24h?.summary) parts.push(`24h cache: ${status.cache_24h.summary}`);
  return parts.join(" · ");
}

// Reads the one-time session token from the URL fragment, falling back to the tab's stored copy.
export function readSessionToken(hash, stored) {
  const params = new URLSearchParams((hash ?? "").replace(/^#/, ""));
  const fromHash = params.get("token") ?? "";
  if (/^[0-9a-f]{64}$/.test(fromHash)) return fromHash;
  return /^[0-9a-f]{64}$/.test(stored ?? "") ? stored : "";
}

export const REFRESHABLE_DRIFT_STATUSES = Object.freeze(["outdated", "exe_mismatch", "incomplete"]);

export function hasRefreshableDrift(status) {
  if (!status || typeof status !== "object") return false;
  return (
    REFRESHABLE_DRIFT_STATUSES.includes(status.runtime_status) ||
    REFRESHABLE_DRIFT_STATUSES.includes(status.herdr_status) ||
    REFRESHABLE_DRIFT_STATUSES.includes(status.alma_status)
  );
}

export function describeIntegrationDrift(status) {
  if (!status || typeof status !== "object") return "";
  const parts = [];
  if (REFRESHABLE_DRIFT_STATUSES.includes(status.runtime_status)) {
    parts.push(`runtime: ${status.runtime_status}`);
  }
  if (REFRESHABLE_DRIFT_STATUSES.includes(status.herdr_status)) {
    parts.push(`herdr: ${status.herdr_status}`);
  }
  if (REFRESHABLE_DRIFT_STATUSES.includes(status.alma_status)) {
    parts.push(`alma: ${status.alma_status}`);
  }
  if (parts.length === 0) return "";
  return `Integrations need refresh (${parts.join(", ")}).`;
}

function parseStableSemver(raw) {
  if (typeof raw !== "string") return null;
  const m = raw.trim().match(/^v?(\d+)\.(\d+)\.(\d+)$/);
  if (!m) return null;
  return [Number(m[1]), Number(m[2]), Number(m[3])];
}

function compareSemver(a, b) {
  for (let i = 0; i < 3; i += 1) {
    if (a[i] !== b[i]) return a[i] - b[i];
  }
  return 0;
}

export function reconcileUpdateCheckWithStatus(updateCheck, status) {
  if (!updateCheck || typeof updateCheck !== "object" || !status || typeof status !== "object") {
    return updateCheck;
  }
  const next = {
    ...updateCheck,
    runtime_status: typeof status.runtime_status === "string" ? status.runtime_status : updateCheck.runtime_status,
    herdr_status: typeof status.herdr_status === "string" ? status.herdr_status : updateCheck.herdr_status,
    alma_status: typeof status.alma_status === "string" ? status.alma_status : updateCheck.alma_status,
  };
  if (next.status !== "update_available") return next;
  const current = parseStableSemver(status.version);
  const latest = parseStableSemver(next.latest);
  if (!current || !latest) return next;
  if (compareSemver(current, latest) >= 0) {
    const normalized = `v${current[0]}.${current[1]}.${current[2]}`;
    return {
      ...next,
      current: normalized,
      current_raw: status.version,
      status: compareSemver(current, latest) > 0 ? "ahead" : "up_to_date",
      can_self_update: false,
    };
  }
  return next;
}

export function describeUpdateCheck(update) {
  if (!update || typeof update !== "object" || !update.status) {
    throw new Error("Update check response is missing status.");
  }
  const rawUpgradeCommand = typeof update.upgrade_command === "string" ? update.upgrade_command.trim() : "";
  switch (update.status) {
    case "up_to_date":
      return {
        message: `Up to date (${update.current || update.latest})`,
        canSelfUpdate: false,
        showCopyCommand: false,
        showCommandText: false,
        upgradeCommand: "",
        tone: "ok",
      };
    case "update_available": {
      const canSelfUpdate = update.can_self_update === true;
      const upgradeCommand = canSelfUpdate ? "next-prompt update --apply" : rawUpgradeCommand;
      return {
        message: `Update available: ${update.current} -> ${update.latest}`,
        canSelfUpdate,
        showCopyCommand: Boolean(upgradeCommand),
        showCommandText: !canSelfUpdate && Boolean(upgradeCommand),
        upgradeCommand,
        tone: "info",
      };
    }
    case "dev_build":
      return {
        message: `Development build (${update.current_raw || update.current}); latest release is ${update.latest}`,
        canSelfUpdate: false,
        showCopyCommand: false,
        showCommandText: false,
        upgradeCommand: "",
        tone: "info",
      };
    case "ahead":
      return {
        message: `Ahead of latest release (${update.current} > ${update.latest})`,
        canSelfUpdate: false,
        showCopyCommand: false,
        showCommandText: false,
        upgradeCommand: "",
        tone: "info",
      };
    default:
      return {
        message: `Update status: ${update.status}`,
        canSelfUpdate: false,
        showCopyCommand: false,
        showCommandText: false,
        upgradeCommand: "",
        tone: "info",
      };
  }
}

export function describeUpdateApplyResult(result) {
  if (!result || typeof result !== "object") {
    throw new Error("Update apply response is missing result.");
  }
  const parts = [];
  if (result.updated) {
    parts.push(`Updated ${result.previous} -> ${result.current}.`);
  } else {
    parts.push(`Already up to date (${result.current || result.previous}).`);
  }
  if (result.restart_note) {
    parts.push(result.restart_note);
  }
  return parts.join(" ");
}
