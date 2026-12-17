import { type PluginSurfaceProps, useRpc } from "@getpaseo/plugin/client";
import {
  copyText,
  Loading,
  ScrollView,
  SettingsAction,
  SettingsCard,
  SettingsInput,
  type SettingsInputHandle,
  SettingsRow,
  SettingsSection,
  SettingsSelect,
  SettingsSwitch,
  useToast,
} from "@getpaseo/plugin/client/ui";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  type ClaudeNativePolicy,
  type CoreStatus,
  type ModelChoice,
  PROVIDER_PRESETS,
  type ProtocolId,
  type ProviderId,
  type ProviderStatus,
  type SettingsSnapshot,
  settingsGet,
  settingsListModels,
  settingsNativeClaude,
  settingsProbe,
  settingsSave,
  settingsToggle,
} from "../shared/settings";

const HOMEBREW_INSTALL_CMD = "brew install --cask delete-cloud/tap/next-prompt";
const RELEASES_URL = "https://github.com/delete-cloud/next-prompt/releases";

const PROTOCOL_OPTIONS: readonly { label: string; value: ProtocolId }[] = [
  { label: "OpenAI Chat Completions (chat)", value: "chat" },
  { label: "Anthropic Messages (messages)", value: "messages" },
  { label: "OpenAI Responses (responses)", value: "responses" },
  { label: "Google Gemini (gemini)", value: "gemini" },
];

const CLAUDE_POLICY_OPTIONS: readonly { label: string; value: ClaudeNativePolicy }[] = [
  { label: "Default (show next-prompt in Paseo)", value: "default" },
  { label: "Override (always show next-prompt)", value: "override" },
  { label: "Shadow (predict silently for metrics)", value: "shadow" },
  { label: "Respect (disable next-prompt for Claude)", value: "respect" },
];

function isProviderId(value: string): value is ProviderId {
  return PROVIDER_PRESETS.some((preset) => preset.id === value);
}

function isProtocolId(value: string): value is ProtocolId {
  return PROTOCOL_OPTIONS.some((option) => option.value === value);
}

function isClaudePolicy(value: string): value is ClaudeNativePolicy {
  return CLAUDE_POLICY_OPTIONS.some((option) => option.value === value);
}

function presetFor(provider: ProviderId) {
  return PROVIDER_PRESETS.find((preset) => preset.id === provider) ?? PROVIDER_PRESETS[0];
}

function stripProviderPrefix(models: readonly string[], provider: ProviderId): string {
  const prefix = `${provider}:`;
  return models
    .map((id) => (id.startsWith(prefix) ? id.slice(prefix.length) : id))
    .join(", ");
}

function describeKeyHint(info: ProviderStatus | undefined, provider: ProviderId): string {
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

function describeStatusHint(status: CoreStatus): string {
  const parts: string[] = [];
  if (status.models.length > 0) {
    parts.push(`Model: ${status.models.join(", ")}`);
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

export function NextPromptSettingsScreen({ host, layout }: PluginSurfaceProps) {
  const toast = useToast();
  const fetchSettings = useRpc(settingsGet);
  const runToggle = useRpc(settingsToggle);
  const runSave = useRpc(settingsSave);
  const runProbe = useRpc(settingsProbe);
  const runNativeClaude = useRpc(settingsNativeClaude);
  const runListModels = useRpc(settingsListModels);

  const [snapshot, setSnapshot] = useState<SettingsSnapshot | null>(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [probeMessage, setProbeMessage] = useState<string | null>(null);
  const [probeError, setProbeError] = useState<string | null>(null);
  const [saveMessage, setSaveMessage] = useState<string | null>(null);
  const [saveError, setSaveError] = useState<string | null>(null);

  const [provider, setProvider] = useState<ProviderId>("deepseek");
  const [protocol, setProtocol] = useState<ProtocolId>("chat");
  const [baseUrl, setBaseUrl] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [clearApiKey, setClearApiKey] = useState(false);
  const [dualAuth, setDualAuth] = useState(false);
  const [model, setModel] = useState("deepseek-chat");
  const [fetchedModels, setFetchedModels] = useState<ModelChoice[]>([]);
  const [modelsError, setModelsError] = useState<string | null>(null);
  const [fetchingModels, setFetchingModels] = useState(false);

  const apiKeyInputRef = useRef<SettingsInputHandle | null>(null);
  const baseUrlInputRef = useRef<SettingsInputHandle | null>(null);
  const modelInputRef = useRef<SettingsInputHandle | null>(null);
  const requestSeqRef = useRef(0);

  const syncFormForProvider = useCallback(
    (nextProvider: ProviderId, status: CoreStatus | null) => {
      const info = status?.providers.find((p) => p.id === nextProvider);
      const preset = presetFor(nextProvider);
      const nextProto =
        info && isProtocolId(info.saved_protocol || info.protocol || info.default_protocol)
          ? ((info.saved_protocol || info.protocol || info.default_protocol) as ProtocolId)
          : "chat";
      const nextBaseUrl =
        nextProvider === "custom"
          ? info?.saved_base_url ?? ""
          : info?.saved_base_url && info.saved_base_url !== info.default_base_url
            ? info.saved_base_url
            : "";
      const nextModel =
        status && status.active_provider === nextProvider && status.models.length > 0
          ? stripProviderPrefix(status.models, nextProvider)
          : preset.suggestedModel;

      setProvider(nextProvider);
      setProtocol(nextProto);
      setBaseUrl(nextBaseUrl);
      setApiKey("");
      setClearApiKey(false);
      setDualAuth(info?.dual_auth ?? false);
      setModel(nextModel);
      setFetchedModels([]);
      setModelsError(null);

      baseUrlInputRef.current?.replaceText(nextBaseUrl);
      apiKeyInputRef.current?.replaceText("");
      modelInputRef.current?.replaceText(nextModel);
    },
    [],
  );

  const loadSnapshot = useCallback(
    async (preserveProvider: boolean) => {
      const seq = ++requestSeqRef.current;
      setLoading(true);
      setLoadError(null);
      try {
        const next = await fetchSettings({});
        if (seq !== requestSeqRef.current) return;
        setSnapshot(next);
        if (next.cliState === "ready" && next.status) {
          const preferred: ProviderId =
            preserveProvider
              ? provider
              : isProviderId(next.status.active_provider)
                ? next.status.active_provider
                : "deepseek";
          syncFormForProvider(preferred, next.status);
        }
      } catch (error) {
        if (seq !== requestSeqRef.current) return;
        setLoadError(error instanceof Error ? error.message : String(error));
      } finally {
        if (seq === requestSeqRef.current) {
          setLoading(false);
        }
      }
    },
    [fetchSettings, provider, syncFormForProvider],
  );

  // Reload whenever the selected host changes, and discard any unsaved secret immediately.
  useEffect(() => {
    setSnapshot(null);
    setApiKey("");
    setClearApiKey(false);
    setProbeMessage(null);
    setProbeError(null);
    setSaveMessage(null);
    setSaveError(null);
    apiKeyInputRef.current?.replaceText("");
    void loadSnapshot(false);
    // Intentionally keyed on host.id so switching hosts resets the form for that host.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [host.id]);

  const status = snapshot?.cliState === "ready" ? snapshot.status : null;
  const providerInfo = useMemo(
    () => status?.providers.find((p) => p.id === provider),
    [status, provider],
  );
  const providerOptions = useMemo(
    () => PROVIDER_PRESETS.map((preset) => ({ label: preset.label, value: preset.id })),
    [],
  );
  const modelSelectOptions = useMemo(
    () =>
      fetchedModels.map((item) => ({
        label: item.display_name && item.display_name !== item.id ? `${item.id} (${item.display_name})` : item.id,
        value: item.id,
      })),
    [fetchedModels],
  );

  const handleCopy = useCallback(
    async (text: string, label: string) => {
      try {
        await copyText(text);
        toast.show(`Copied ${label}`, { variant: "success" });
      } catch {
        toast.error("Clipboard copy is unavailable on this client.");
      }
    },
    [toast],
  );

  const handleToggle = useCallback(
    async (nextEnabled: boolean) => {
      setBusy(true);
      try {
        const res = await runToggle({ enabled: nextEnabled });
        setSnapshot(res.settings);
        if (res.ok) {
          toast.show(nextEnabled ? "Next prompt enabled" : "Next prompt paused", { variant: "success" });
        } else {
          toast.error(res.message);
        }
      } catch (error) {
        toast.error(error instanceof Error ? error.message : String(error));
      } finally {
        setBusy(false);
      }
    },
    [runToggle, toast],
  );

  const handleProbe = useCallback(async () => {
    setBusy(true);
    setProbeMessage(null);
    setProbeError(null);
    try {
      const res = await runProbe({});
      if (res.ok) {
        setProbeMessage(res.output);
        toast.show("Model probe succeeded", { variant: "success" });
      } else {
        setProbeError(res.output);
        toast.error("Model probe failed");
      }
    } catch (error) {
      const msg = error instanceof Error ? error.message : String(error);
      setProbeError(msg);
      toast.error(msg);
    } finally {
      setBusy(false);
    }
  }, [runProbe, toast]);

  const handleProviderChange = useCallback(
    (nextProvider: ProviderId) => {
      setSaveMessage(null);
      setSaveError(null);
      syncFormForProvider(nextProvider, status);
    },
    [status, syncFormForProvider],
  );

  const handleFetchModels = useCallback(async () => {
    setFetchingModels(true);
    setModelsError(null);
    try {
      const res = await runListModels({ provider });
      if (!res.ok) {
        setFetchedModels([]);
        setModelsError(res.error);
        toast.error(res.error);
        return;
      }
      setFetchedModels(res.models);
      if (res.models.length === 0) {
        setModelsError("Provider returned no models.");
      } else {
        toast.show(`Loaded ${res.models.length} model(s)`, { variant: "info" });
      }
    } catch (error) {
      const msg = error instanceof Error ? error.message : String(error);
      setModelsError(msg);
      toast.error(msg);
    } finally {
      setFetchingModels(false);
    }
  }, [provider, runListModels, toast]);

  const handleSave = useCallback(
    async (skipProbe: boolean) => {
      const currentModel = (modelInputRef.current?.getText() ?? model).trim();
      const currentBaseUrl = (baseUrlInputRef.current?.getText() ?? baseUrl).trim();
      const currentApiKey = (apiKeyInputRef.current?.getText() ?? apiKey).trim();

      if (!currentModel) {
        const msg = "Enter a model ID before saving.";
        setSaveError(msg);
        toast.error(msg);
        return;
      }
      if (provider === "custom" && !currentBaseUrl) {
        const msg = "Base URL is required for a custom endpoint.";
        setSaveError(msg);
        toast.error(msg);
        return;
      }

      // If the user cleared a previously customized Base URL on a built-in provider,
      // explicitly pass the provider's default URL so `next-prompt setup` resets it cleanly.
      const effectiveBaseUrlArg =
        currentBaseUrl ||
        (provider !== "custom" &&
        providerInfo?.saved_base_url &&
        providerInfo.default_base_url &&
        providerInfo.saved_base_url !== providerInfo.default_base_url
          ? providerInfo.default_base_url
          : undefined);

      setBusy(true);
      setSaveMessage(null);
      setSaveError(null);
      try {
        const res = await runSave({
          provider,
          model: currentModel,
          baseUrl: effectiveBaseUrlArg,
          protocol: provider === "custom" || protocol !== providerInfo?.default_protocol ? protocol : undefined,
          apiKey: clearApiKey ? undefined : currentApiKey || undefined,
          clearApiKey: clearApiKey || undefined,
          dualAuth: provider === "custom" ? dualAuth : undefined,
          skipProbe,
        });
        setSnapshot(res.settings);
        if (res.ok) {
          setSaveMessage(res.message);
          setApiKey("");
          setClearApiKey(false);
          apiKeyInputRef.current?.replaceText("");
          if (res.settings.cliState === "ready" && res.settings.status) {
            syncFormForProvider(provider, res.settings.status);
          }
          toast.show(res.message, { variant: "success" });
        } else {
          setSaveError(res.message);
          toast.error(res.message);
        }
      } catch (error) {
        const msg = error instanceof Error ? error.message : String(error);
        setSaveError(msg);
        toast.error(msg);
      } finally {
        setBusy(false);
      }
    },
    [apiKey, baseUrl, clearApiKey, dualAuth, model, protocol, provider, providerInfo, runSave, syncFormForProvider, toast],
  );

  const handleClaudePolicyChange = useCallback(
    async (policy: ClaudeNativePolicy) => {
      setBusy(true);
      try {
        const res = await runNativeClaude({ policy });
        setSnapshot(res.settings);
        if (res.ok) {
          toast.show("Updated Claude suggestion policy", { variant: "success" });
        } else {
          toast.error(res.message);
        }
      } catch (error) {
        toast.error(error instanceof Error ? error.message : String(error));
      } finally {
        setBusy(false);
      }
    },
    [runNativeClaude, toast],
  );

  if (loading && !snapshot) {
    return <Loading />;
  }

  const contentPadding = layout.compact ? 16 : 24;

  if (loadError) {
    return (
      <ScrollView contentContainerStyle={{ padding: contentPadding, gap: 16 }}>
        <SettingsSection title={`Next prompt (${host.label})`}>
          <SettingsCard>
            <SettingsAction
              label="Failed to load settings"
              hint={`Could not reach the Next prompt plugin on ${host.label}.`}
              error={loadError}
              actionLabel="Retry"
              disabled={loading}
              onPress={() => void loadSnapshot(false)}
            />
          </SettingsCard>
        </SettingsSection>
      </ScrollView>
    );
  }

  if (snapshot?.cliState === "missing") {
    return (
      <ScrollView contentContainerStyle={{ padding: contentPadding, gap: 16 }}>
        <SettingsSection title={`Next prompt (${host.label})`}>
          <SettingsCard>
            <SettingsRow
              label="next-prompt CLI not installed"
              hint={`This plugin runs the next-prompt CLI on ${host.label}. Install it on that machine, then tap Refresh and configure your API key right here.`}
              error={snapshot.error}
            />
            <SettingsAction
              label="macOS (Homebrew)"
              hint={HOMEBREW_INSTALL_CMD}
              actionLabel="Copy"
              onPress={() => void handleCopy(HOMEBREW_INSTALL_CMD, "Homebrew command")}
            />
            <SettingsAction
              label="Linux / Windows / Releases"
              hint={RELEASES_URL}
              actionLabel="Copy URL"
              onPress={() => void handleCopy(RELEASES_URL, "Releases URL")}
            />
            <SettingsAction
              label="Check again"
              hint="Re-check after installing next-prompt on this host."
              actionLabel="Refresh"
              disabled={loading}
              onPress={() => void loadSnapshot(false)}
            />
          </SettingsCard>
        </SettingsSection>
      </ScrollView>
    );
  }

  if (snapshot?.cliState === "outdated" || snapshot?.cliState === "error" || !status) {
    return (
      <ScrollView contentContainerStyle={{ padding: contentPadding, gap: 16 }}>
        <SettingsSection title={`Next prompt (${host.label})`}>
          <SettingsCard>
            <SettingsAction
              label={
                snapshot?.cliState === "outdated"
                  ? `Upgrade next-prompt CLI (${snapshot.version || "older version"})`
                  : "Configuration error"
              }
              hint={
                snapshot?.cliState === "outdated"
                  ? "Upgrade next-prompt on this host to configure API keys from Paseo, or run `next-prompt setup` in a terminal."
                  : `Check config.json on ${host.label} and retry.`
              }
              error={snapshot?.error || "Unknown error"}
              actionLabel="Refresh"
              disabled={loading}
              onPress={() => void loadSnapshot(false)}
            />
          </SettingsCard>
        </SettingsSection>
      </ScrollView>
    );
  }

  const statusHeadline = !status.configured
    ? "Setup required"
    : status.paused
      ? status.pause_env
        ? `Paused by ${status.pause_env}`
        : "Paused"
      : "Ready";

  const currentClaudePolicy: ClaudeNativePolicy =
    status.native_claude_origin === "config" && isClaudePolicy(status.native_claude)
      ? status.native_claude
      : "default";

  const preset = presetFor(provider);
  const showProtocolSelect =
    provider === "custom" || Boolean(providerInfo?.saved_protocol && providerInfo.saved_protocol !== providerInfo.default_protocol);

  return (
    <ScrollView contentContainerStyle={{ padding: contentPadding, gap: 16 }}>
      <SettingsSection title={`Status (${host.label})`}>
        <SettingsCard>
          <SettingsRow
            label={statusHeadline}
            hint={describeStatusHint(status)}
            error={status.config_error || null}
          />
          <SettingsSwitch
            label="Enable suggestions"
            hint={
              status.pause_env
                ? `Paused via environment variable ${status.pause_env} on ${host.label}.`
                : "Show a one-tap next-prompt suggestion above the composer after each agent turn."
            }
            value={status.enabled}
            disabled={busy || Boolean(status.pause_env)}
            onValueChange={(next) => void handleToggle(next)}
          />
          <SettingsAction
            label="Test current model"
            hint={probeMessage ?? "Send one short test prediction to verify latency and credentials."}
            error={probeError}
            actionLabel={busy ? "Testing..." : "Test"}
            disabled={busy || !status.configured}
            onPress={() => void handleProbe()}
          />
        </SettingsCard>
      </SettingsSection>

      <SettingsSection title="Model & API key">
        <SettingsCard>
          <SettingsSelect
            label="Provider"
            hint="Choose where next-prompt sends prediction requests."
            value={provider}
            options={providerOptions}
            disabled={busy}
            onValueChange={handleProviderChange}
          />
          <SettingsInput
            ref={apiKeyInputRef}
            label="API key"
            hint={describeKeyHint(providerInfo, provider)}
            initialValue={apiKey}
            placeholder={preset.needsApiKey ? "Paste API key (sk-...)" : "Optional"}
            secureTextEntry={true}
            disabled={busy || clearApiKey}
            onChangeText={(text) => {
              setApiKey(text);
              setSaveError(null);
            }}
          />
          {providerInfo?.has_saved_key ? (
            <SettingsSwitch
              label="Clear saved API key"
              hint="Remove the stored key for this provider when saving."
              value={clearApiKey}
              disabled={busy}
              onValueChange={(next) => {
                setClearApiKey(next);
                if (next) {
                  setApiKey("");
                  apiKeyInputRef.current?.replaceText("");
                }
              }}
            />
          ) : null}
          <SettingsInput
            ref={modelInputRef}
            label="Model"
            hint="Model ID (append :nothink to skip reasoning, or separate fallback models with commas)."
            initialValue={model}
            placeholder={preset.suggestedModel}
            disabled={busy}
            onChangeText={(text) => {
              setModel(text);
              setSaveError(null);
            }}
          />
          <SettingsAction
            label="Fetch models from provider"
            hint="Query available model IDs using the saved or environment credentials on this host."
            error={modelsError}
            actionLabel={fetchingModels ? "Loading..." : "Fetch"}
            disabled={busy || fetchingModels}
            onPress={() => void handleFetchModels()}
          />
          {modelSelectOptions.length > 0 ? (
            <SettingsSelect
              label="Choose fetched model"
              hint="Selecting a model fills the Model field above."
              value={modelSelectOptions.some((o) => o.value === model) ? model : ""}
              options={
                modelSelectOptions.some((o) => o.value === model)
                  ? modelSelectOptions
                  : [{ label: "Select a model...", value: "" }, ...modelSelectOptions]
              }
              disabled={busy}
              onValueChange={(picked) => {
                if (!picked) return;
                setModel(picked);
                modelInputRef.current?.replaceText(picked);
              }}
            />
          ) : null}
          <SettingsInput
            ref={baseUrlInputRef}
            label="Base URL"
            hint={
              provider === "custom"
                ? "Required. Full API base URL (for example https://api.example.com/v1)."
                : providerInfo?.default_base_url
                  ? `Optional override. Leave blank for default (${providerInfo.default_base_url}).`
                  : "Optional custom endpoint base URL."
            }
            initialValue={baseUrl}
            placeholder={providerInfo?.default_base_url || "https://api.example.com/v1"}
            disabled={busy}
            onChangeText={(text) => {
              setBaseUrl(text);
              setSaveError(null);
            }}
          />
          {showProtocolSelect ? (
            <SettingsSelect
              label="Protocol"
              hint="Wire API format used by this endpoint."
              value={protocol}
              options={PROTOCOL_OPTIONS}
              disabled={busy}
              onValueChange={(next) => {
                if (isProtocolId(next)) setProtocol(next);
              }}
            />
          ) : null}
          {provider === "custom" ? (
            <SettingsSwitch
              label="Dual auth headers"
              hint="Send both Authorization Bearer and x-api-key headers."
              value={dualAuth}
              disabled={busy}
              onValueChange={setDualAuth}
            />
          ) : null}
          <SettingsAction
            label="Save & test connection"
            hint={saveMessage ?? "Probes the model first and saves to owner-only config.json (0600) only if it succeeds."}
            error={saveError}
            actionLabel={busy ? "Saving..." : "Save & test"}
            disabled={busy}
            onPress={() => void handleSave(false)}
          />
          <SettingsAction
            label="Save without testing"
            hint="Write settings immediately without running a live probe."
            actionLabel="Save"
            disabled={busy}
            onPress={() => void handleSave(true)}
          />
        </SettingsCard>
      </SettingsSection>

      <SettingsSection title="Native suggestions">
        <SettingsCard>
          <SettingsSelect
            label="Claude Code in Paseo"
            hint="Paseo does not display Claude Code's native suggestions, so next-prompt shows suggestions by default."
            value={currentClaudePolicy}
            options={CLAUDE_POLICY_OPTIONS}
            disabled={busy}
            onValueChange={(next) => void handleClaudePolicyChange(next)}
          />
        </SettingsCard>
      </SettingsSection>
    </ScrollView>
  );
}
