import {
  type ClaudeNativePolicy,
  type CoreStatus,
  type ModelChoice,
  PROVIDER_PRESETS,
  type ProtocolId,
  type ProviderId,
  type ProviderStatus,
} from "../shared/settings";

export const INVALID_URL_SENTINEL = "<invalid-url>";

export const PROTOCOL_OPTIONS: readonly { label: string; value: ProtocolId }[] = [
  { label: "OpenAI Chat Completions (chat)", value: "chat" },
  { label: "Anthropic Messages (messages)", value: "messages" },
  { label: "OpenAI Responses (responses)", value: "responses" },
  { label: "Google Gemini (gemini)", value: "gemini" },
];

export const CLAUDE_POLICY_OPTIONS: readonly { label: string; value: ClaudeNativePolicy }[] = [
  { label: "Default (show in Paseo; respect in Claude CLI)", value: "default" },
  { label: "Override (show next-prompt everywhere)", value: "override" },
  { label: "Shadow (predict silently for metrics)", value: "shadow" },
  { label: "Respect (disable next-prompt for Claude)", value: "respect" },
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

export function buildSaveRequest(
  input: SaveFormInput,
): { ok: true; payload: SaveRequestPayload } | { ok: false; error: string } {
  const model = input.model.trim();
  if (!model) {
    return { ok: false, error: "Enter a model ID before saving." };
  }
  const typedBaseUrl = input.baseUrl.trim();
  if (typedBaseUrl === INVALID_URL_SENTINEL) {
    return { ok: false, error: "Enter a valid Base URL (http:// or https://)." };
  }
  if (input.provider === "custom" && !typedBaseUrl) {
    return { ok: false, error: "Base URL is required for a custom endpoint." };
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
