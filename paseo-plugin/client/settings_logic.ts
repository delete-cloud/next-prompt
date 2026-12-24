import {
  type ClaudeNativePolicy,
  type CoreStatus,
  type ModelChoice,
  PROVIDER_PRESETS,
  type ProtocolId,
  type ProviderId,
  type ProviderStatus,
  type UpdateCheckInfo,
} from "../shared/settings";

export const INVALID_URL_SENTINEL = "<invalid-url>";
export const CUSTOM_MODEL_SENTINEL = "__custom__";

export interface ParsedModelValue {
  base: string;
  nothink: boolean;
  isMulti: boolean;
}

export function splitNothink(rawModel: string): ParsedModelValue {
  const trimmed = rawModel.trim();
  if (!trimmed) {
    return { base: "", nothink: false, isMulti: false };
  }
  if (trimmed.includes(",")) {
    return { base: trimmed, nothink: false, isMulti: true };
  }
  if (trimmed.endsWith(":nothink")) {
    return { base: trimmed.slice(0, -":nothink".length).trim(), nothink: true, isMulti: false };
  }
  return { base: trimmed, nothink: false, isMulti: false };
}

export function composeModelValue(base: string, nothink: boolean): string {
  const trimmed = base.trim();
  if (!trimmed) return "";
  if (trimmed.includes(",")) return trimmed;
  if (nothink) {
    return trimmed.endsWith(":nothink") ? trimmed : `${trimmed}:nothink`;
  }
  return trimmed.endsWith(":nothink") ? trimmed.slice(0, -":nothink".length).trim() : trimmed;
}

export type ReasoningMode = "off" | "on" | "mixed";

export interface UnifiedModelState {
  models: string[];
  rawModels: string[];
  reasoningMode: ReasoningMode;
}

export function stripNothinkSuffix(rawId: string): string {
  const trimmed = rawId.trim();
  if (trimmed.endsWith(":nothink")) {
    return trimmed.slice(0, -":nothink".length).trim();
  }
  return trimmed;
}

export function deriveUnifiedModelState(rawModel: string): UnifiedModelState {
  const rawEntries = rawModel
    .split(",")
    .map((part) => part.trim())
    .filter(Boolean);
  if (rawEntries.length === 0) {
    return { models: [], rawModels: [], reasoningMode: "off" };
  }
  const models: string[] = [];
  const rawModels: string[] = [];
  const seen = new Set<string>();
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
  const reasoningMode: ReasoningMode =
    withNothink > 0 && withoutNothink > 0 ? "mixed" : withNothink > 0 ? "off" : "on";
  return { models, rawModels, reasoningMode };
}

export function composeUnifiedModelValue(state: UnifiedModelState): string {
  const out: string[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < state.models.length; i += 1) {
    const bare = stripNothinkSuffix(state.models[i] ?? "");
    if (!bare || seen.has(bare)) continue;
    seen.add(bare);
    if (state.reasoningMode === "mixed") {
      const raw = (state.rawModels[i] ?? "").trim();
      out.push(raw && stripNothinkSuffix(raw) === bare ? raw : bare);
    } else if (state.reasoningMode === "off") {
      out.push(`${bare}:nothink`);
    } else {
      out.push(bare);
    }
  }
  return out.join(", ");
}

export function replaceUnifiedModel(
  state: UnifiedModelState,
  index: number,
  nextId: string,
): UnifiedModelState {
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

export function appendUnifiedModel(state: UnifiedModelState, nextId: string): UnifiedModelState {
  const bare = stripNothinkSuffix(nextId);
  if (!bare || state.models.includes(bare)) return state;
  const rawEntry = state.reasoningMode === "off" ? `${bare}:nothink` : bare;
  return {
    ...state,
    models: [...state.models, bare],
    rawModels: [...state.rawModels, rawEntry],
  };
}

export function removeUnifiedModel(state: UnifiedModelState, index: number): UnifiedModelState {
  if (state.models.length <= 1) return state;
  const models = state.models.filter((_, i) => i !== index);
  const rawModels = state.rawModels.filter((_, i) => i !== index);
  return { ...state, models, rawModels };
}

export function moveUnifiedModel(
  state: UnifiedModelState,
  index: number,
  delta: -1 | 1,
): UnifiedModelState {
  return {
    ...state,
    models: moveChainItem(state.models, index, delta),
    rawModels: moveChainItem(state.rawModels, index, delta),
  };
}

export function setUnifiedReasoningOff(
  state: UnifiedModelState,
  skipReasoning: boolean,
): UnifiedModelState {
  const reasoningMode: ReasoningMode = skipReasoning ? "off" : "on";
  const rawModels = state.models.map((bare) => (skipReasoning ? `${bare}:nothink` : bare));
  return { ...state, reasoningMode, rawModels };
}

export function slotRoleLabel(index: number): string {
  return index === 0 ? "Primary" : `Fallback ${index}`;
}

export function parseModelChain(rawModel: string): string[] {
  const parts = rawModel
    .split(",")
    .map((part) => part.trim())
    .filter(Boolean);
  return parts.length > 0 ? parts : [""];
}

export function composeModelChain(items: readonly string[]): string {
  return items
    .flatMap((item) => item.split(","))
    .map((item) => item.trim())
    .filter(Boolean)
    .join(", ");
}

export function filterModelChoices(
  choices: readonly ModelChoice[],
  query: string,
): ModelChoice[] {
  const q = query.trim().toLowerCase();
  if (!q) return [...choices];
  return choices.filter(
    (item) =>
      item.id.toLowerCase().includes(q) ||
      Boolean(item.display_name && item.display_name.toLowerCase().includes(q)),
  );
}

export function moveChainItem<T>(items: readonly T[], index: number, delta: -1 | 1): T[] {
  const target = index + delta;
  if (index < 0 || index >= items.length || target < 0 || target >= items.length) {
    return [...items];
  }
  const next = [...items];
  const [moved] = next.splice(index, 1);
  next.splice(target, 0, moved);
  return next;
}

export function canAutoFetchModels(provider: ProviderId, status: CoreStatus | null): boolean {
  const preset = presetFor(provider);
  const info = status?.providers.find((p) => p.id === provider);
  if (provider === "custom") {
    return Boolean(info?.saved_base_url && info.saved_base_url !== INVALID_URL_SENTINEL);
  }
  return !preset.needsApiKey || Boolean(info?.key_source && info.key_source !== "none");
}

export interface ModelDropdownState {
  options: { label: string; value: string }[];
  selectedValue: string;
}

export function buildModelDropdownState(
  model: string,
  fetched: readonly ModelChoice[],
  customMode: boolean,
): ModelDropdownState {
  const parsed = splitNothink(model);
  const selectable = selectableModelChoices(fetched);
  const options: { label: string; value: string }[] = selectable.map((item) => ({
    label: item.display_name && item.display_name !== item.id ? `${item.id} (${item.display_name})` : item.id,
    value: item.id,
  }));
  const hasBase = Boolean(parsed.base) && !parsed.isMulti;
  if (hasBase && !options.some((opt) => opt.value === parsed.base)) {
    options.unshift({ label: parsed.base, value: parsed.base });
  }
  options.push({ label: "Custom / fallback", value: CUSTOM_MODEL_SENTINEL });
  const selectedValue =
    customMode || parsed.isMulti || !hasBase ? CUSTOM_MODEL_SENTINEL : parsed.base;
  return { options, selectedValue };
}

export const PROTOCOL_OPTIONS: readonly { label: string; value: ProtocolId }[] = [
  { label: "OpenAI Chat", value: "chat" },
  { label: "Anthropic Messages", value: "messages" },
  { label: "OpenAI Responses", value: "responses" },
  { label: "Google Gemini", value: "gemini" },
];

export const CLAUDE_POLICY_OPTIONS: readonly { label: string; value: ClaudeNativePolicy }[] = [
  { label: "Default (Paseo on, CLI native)", value: "default" },
  { label: "Override (always next-prompt)", value: "override" },
  { label: "Shadow (silent metrics)", value: "shadow" },
  { label: "Respect (disable for Claude)", value: "respect" },
];

export function isProviderId(value: string): value is ProviderId {
  return PROVIDER_PRESETS.some((preset) => preset.id === value);
}

export function isProtocolId(value: string): value is ProtocolId {
  return PROTOCOL_OPTIONS.some((option) => option.value === value);
}

export function isClaudePolicy(value: string): value is ClaudeNativePolicy {
  return CLAUDE_POLICY_OPTIONS.some((option) => option.value === value);
}

export function presetFor(provider: ProviderId) {
  return PROVIDER_PRESETS.find((preset) => preset.id === provider) ?? PROVIDER_PRESETS[0];
}

export function stripProviderPrefix(models: readonly string[], provider: ProviderId): string {
  const prefix = `${provider}:`;
  return models
    .map((id) => (id.startsWith(prefix) ? id.slice(prefix.length) : id))
    .join(", ");
}

function cleanEditableUrl(url: string | undefined): string {
  const trimmed = (url ?? "").trim();
  if (!trimmed || trimmed === INVALID_URL_SENTINEL) return "";
  return trimmed;
}

export function urlOrigin(raw: string | undefined): string {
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

export function hasOriginChange(candidateUrl: string | undefined, referenceUrl: string | undefined): boolean {
  const a = urlOrigin(candidateUrl);
  const b = urlOrigin(referenceUrl);
  return Boolean(a && b && a !== b);
}

export function reconcileClearApiKey(
  clearApiKey: boolean,
  hasSavedKey: boolean,
  nextBaseUrl: string | undefined,
  pinnedBaseUrl: string | undefined,
): boolean {
  if (!clearApiKey) return false;
  if (hasSavedKey) return true;
  return hasOriginChange(nextBaseUrl, pinnedBaseUrl);
}

export function reconcileClearApiKeyOnRefresh(
  clearApiKey: boolean,
  prevHasSavedKey: boolean,
  nextHasSavedKey: boolean,
  typedBaseUrl: string | undefined,
  effectivePinnedUrl: string | undefined,
): boolean {
  if (!clearApiKey) return false;
  // Never silently convert a keyless origin-change consent into deleting a newly saved credential.
  if (prevHasSavedKey !== nextHasSavedKey) return false;
  return reconcileClearApiKey(clearApiKey, nextHasSavedKey, typedBaseUrl, effectivePinnedUrl);
}

export function selectableModelChoices(models: readonly ModelChoice[]): ModelChoice[] {
  return models.filter(
    (item) => !item.redacted && !item.id.includes("[redacted]") && !item.display_id.includes("[redacted]"),
  );
}

export interface ProviderFormState {
  provider: ProviderId;
  protocol: ProtocolId;
  baseUrl: string;
  pinnedBaseUrl: string;
  dualAuth: boolean;
  model: string;
  hasMalformedSavedUrl: boolean;
}

export function initialFormForProvider(provider: ProviderId, status: CoreStatus | null): ProviderFormState {
  const info = status?.providers.find((p) => p.id === provider);
  const preset = presetFor(provider);
  const rawProto = info?.saved_protocol || info?.protocol || info?.default_protocol || "chat";
  const protocol: ProtocolId = isProtocolId(rawProto) ? rawProto : "chat";
  const hasMalformedSavedUrl = info?.saved_base_url === INVALID_URL_SENTINEL;
  const savedClean = cleanEditableUrl(info?.saved_base_url);
  const defaultClean = cleanEditableUrl(info?.default_base_url);
  const effectiveClean = cleanEditableUrl(info?.effective_base_url);
  const pinnedBaseUrl =
    provider === "custom" ? savedClean : effectiveClean || defaultClean;
  const baseUrl =
    provider === "custom"
      ? savedClean
      : savedClean && savedClean !== defaultClean
        ? savedClean
        : "";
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

export interface SaveFormInput {
  provider: ProviderId;
  status: CoreStatus | null;
  model: string;
  baseUrl: string;
  pinnedBaseUrl?: string;
  protocol: ProtocolId;
  apiKey: string;
  clearApiKey: boolean;
  dualAuth: boolean;
  skipProbe: boolean;
}

export interface SaveRequestPayload {
  provider: ProviderId;
  model: string;
  baseUrl?: string;
  protocol?: ProtocolId;
  apiKey?: string;
  clearApiKey?: boolean;
  dualAuth?: boolean;
  skipProbe: boolean;
}

export type SaveErrorCode = "empty_model" | "invalid_base_url" | "custom_base_url_required";

export function buildSaveRequest(
  input: SaveFormInput,
): { ok: true; payload: SaveRequestPayload } | { ok: false; error: string; errorCode: SaveErrorCode } {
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

  const info = input.status?.providers.find((p) => p.id === input.provider);

  // Always bind built-in provider saves to the pinned endpoint displayed when the user edited the form,
  // never a concurrently refreshed endpoint from an unrelated toggle/policy update.
  const pinnedFallbackUrl =
    input.provider !== "custom"
      ? cleanEditableUrl(input.pinnedBaseUrl) ||
        cleanEditableUrl(info?.effective_base_url) ||
        cleanEditableUrl(info?.default_base_url)
      : "";
  const effectiveBaseUrl = typedBaseUrl || pinnedFallbackUrl || undefined;

  // Always send protocol when custom, when non-default, or when resetting a saved override back to default.
  const hasSavedProtocolOverride = Boolean(
    info?.saved_protocol && info.saved_protocol !== info.default_protocol,
  );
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

export function describeKeyHint(info: ProviderStatus | undefined, provider: ProviderId): string {
  if (!info) return "Stored in owner-only config.json (0600) on the daemon host.";
  if (info.key_source === "config") {
    return "Saved in owner-only config.json (0600). Leave blank to keep the existing key.";
  }
  if (info.key_source.startsWith("env:")) {
    const envName = info.key_source.slice(4);
    return `Using ${envName} from the host environment. Enter a key only to save one in config.json.`;
  }
  if (info.key_source === "default") {
    return "Using the default local gateway key. Leave blank unless your gateway requires a token.";
  }
  if (provider === "ollama") {
    return "Optional for local Ollama. Enter a key only if your Ollama server requires auth.";
  }
  if (info.api_key_envs.length > 0) {
    return `Not configured yet. Paste your API key here, or set ${info.api_key_envs.join(" / ")} on the host.`;
  }
  return "Optional. Stored in owner-only config.json (0600) on the daemon host.";
}

export function describeStatusModelSummary(status: CoreStatus): string {
  if (status.models.length === 0) {
    return "No model configured yet — choose a provider and API key below.";
  }
  const chain = status.models.join(" → ");
  return status.models_env ? `${chain} (overridden by ${status.models_env})` : chain;
}

export interface Cache24hSummary {
  badge: string;
  detail: string;
}

export interface ParsedCache24h {
  badge: string;
  preds?: number;
  avg?: number;
  rawDetail?: string;
}

export function parseCache24h(cache: CoreStatus["cache_24h"]): ParsedCache24h | null {
  const summary = cache?.summary?.trim();
  if (!summary) return null;
  const match = summary.match(
    /^([0-9.]+%\s+hit)\s*\(\s*\d+\/\d+\s+tok\s+across\s+(\d+)\s+preds?,\s*avg\s+(\d+)\s+uncached\/pred\s*\)$/i,
  );
  if (match) {
    return { badge: match[1], preds: Number(match[2]), avg: Number(match[3]) };
  }
  const rateMatch = summary.match(/^([0-9.]+%\s+hit)\b/i);
  if (rateMatch) {
    return {
      badge: rateMatch[1],
      rawDetail: summary.slice(rateMatch[0].length).replace(/^\s*\(|\)\s*$/g, "").trim() || summary,
    };
  }
  return { badge: summary };
}

export function describeCache24h(cache: CoreStatus["cache_24h"]): Cache24hSummary | null {
  const parsed = parseCache24h(cache);
  if (!parsed) return null;
  if (parsed.preds !== undefined && parsed.avg !== undefined) {
    const predWord = parsed.preds === 1 ? "prediction" : "predictions";
    return {
      badge: parsed.badge,
      detail: `${parsed.preds} ${predWord} · avg ${parsed.avg.toLocaleString("en-US")} uncached tok`,
    };
  }
  if (parsed.rawDetail) {
    return { badge: parsed.badge, detail: parsed.rawDetail };
  }
  return { badge: parsed.badge, detail: "Last 24 hours" };
}

export function formatProbeOutput(raw: string): string {
  const lines = raw
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
  if (lines.length === 0) return "";
  const formatted: string[] = [];
  for (const line of lines) {
    if (/^model\s+ms\s+out-tok\s+answer$/i.test(line)) continue;
    const row = line.match(/^(\S+)\s+(\d+)\s+(\d+)\s+(.+)$/);
    if (row) {
      const [, modelId, ms, outTok, answer] = row;
      formatted.push(`${modelId} · ${ms} ms · ${outTok} tok · ${answer.trim()}`);
      continue;
    }
    const errRow = line.match(/^(\S+)\s+(\d+)\s+-\s+(.+)$/);
    if (errRow) {
      const [, modelId, ms, detail] = errRow;
      formatted.push(`${modelId} · ${ms} ms · ${detail.trim()}`);
      continue;
    }
    formatted.push(line);
  }
  return formatted.join("\n") || raw.trim();
}

export function describeStatusHint(status: CoreStatus): string {
  const parts: string[] = [];
  if (status.models.length > 0) {
    const modelLabel = status.models_env
      ? `Model: ${status.models.join(", ")} (overridden by ${status.models_env})`
      : `Model: ${status.models.join(", ")}`;
    parts.push(modelLabel);
  } else {
    parts.push("No model configured yet — choose a provider and API key below.");
  }
  if (status.version) {
    parts.push(`CLI ${status.version}`);
  }
  if (status.cache_24h?.summary) {
    parts.push(`24h cache: ${status.cache_24h.summary}`);
  }
  return parts.join(" · ");
}

export function isStaleGeneration(currentGen: number, capturedGen: number): boolean {
  return currentGen !== capturedGen;
}

export const REFRESHABLE_DRIFT_STATES = new Set(["outdated", "exe_mismatch", "incomplete"]);

export function hasRefreshableDrift(status: CoreStatus | null): boolean {
  if (!status) return false;
  return (
    Boolean(status.runtime_status && REFRESHABLE_DRIFT_STATES.has(status.runtime_status)) ||
    Boolean(status.herdr_status && REFRESHABLE_DRIFT_STATES.has(status.herdr_status)) ||
    Boolean(status.alma_status && REFRESHABLE_DRIFT_STATES.has(status.alma_status))
  );
}

export function describeDriftHint(status: CoreStatus): string {
  const parts: string[] = [];
  if (status.runtime_status && REFRESHABLE_DRIFT_STATES.has(status.runtime_status)) {
    parts.push(`CLI hooks/shims (${status.runtime_status})`);
  }
  if (status.herdr_status && REFRESHABLE_DRIFT_STATES.has(status.herdr_status)) {
    parts.push(`Herdr mod (${status.herdr_status})`);
  }
  if (status.alma_status && REFRESHABLE_DRIFT_STATES.has(status.alma_status)) {
    parts.push(`Alma plugin (${status.alma_status})`);
  }
  if (parts.length > 0) {
    return `Installed integrations need refresh: ${parts.join(", ")}.`;
  }
  return "Refresh installed hooks and shims to match the current CLI.";
}

function parseStableSemver(raw: string | undefined): [number, number, number] | null {
  if (!raw) return null;
  const match = raw.trim().match(/^v?(\d+)\.(\d+)\.(\d+)$/);
  if (!match) return null;
  return [Number(match[1]), Number(match[2]), Number(match[3])];
}

function compareSemver(a: [number, number, number], b: [number, number, number]): number {
  for (let i = 0; i < 3; i += 1) {
    if (a[i] !== b[i]) return a[i] - b[i];
  }
  return 0;
}

export function reconcileUpdateInfoWithStatus(
  info: UpdateCheckInfo | null,
  status: CoreStatus | null,
): UpdateCheckInfo | null {
  if (!info || !status) return info;
  const next: UpdateCheckInfo = {
    ...info,
    runtime_status: status.runtime_status ?? info.runtime_status,
    herdr_status: status.herdr_status ?? info.herdr_status,
    alma_status: status.alma_status ?? info.alma_status,
  };
  if (next.status !== "update_available") return next;
  const current = parseStableSemver(status.version);
  const latest = parseStableSemver(next.latest);
  if (!current || !latest) return next;
  const cmp = compareSemver(current, latest);
  if (cmp >= 0) {
    const normalized = `v${current[0]}.${current[1]}.${current[2]}`;
    return {
      ...next,
      current: normalized,
      current_raw: status.version,
      status: cmp > 0 ? "ahead" : "up_to_date",
      can_self_update: false,
    };
  }
  return next;
}

export interface UpdatePanelState {
  info: UpdateCheckInfo | null;
  message: string | null;
}

export function reconcileUpdatePanelState(
  prev: UpdatePanelState,
  status: CoreStatus | null,
): UpdatePanelState {
  if (!prev.info || !status) return prev;
  const nextInfo = reconcileUpdateInfoWithStatus(prev.info, status);
  if (!nextInfo) return prev;
  const statusChanged = nextInfo.status !== prev.info.status;
  return {
    info: nextInfo,
    message: statusChanged ? null : prev.message,
  };
}

export function describeUpdateHint(info: UpdateCheckInfo | null, _currentVersion?: string): string {
  if (!info) {
    return "Check GitHub releases for a newer version.";
  }
  switch (info.status) {
    case "up_to_date":
      return `Up to date (${info.current}, ${info.install_origin}).`;
    case "update_available":
      return info.can_self_update
        ? `Update available: ${info.current} -> ${info.latest} (standalone binary).`
        : `Update available: ${info.current} -> ${info.latest} (${info.install_origin}).`;
    case "dev_build":
      return `Development build (${info.current_raw}); latest release is ${info.latest}.`;
    case "ahead":
      return `Ahead of latest release (${info.current}; latest is ${info.latest}).`;
  }
}
