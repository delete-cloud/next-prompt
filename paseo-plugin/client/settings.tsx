import { type PluginSurfaceProps, useRpc } from "@getpaseo/plugin/client";
import {
  copyText,
  FlatList,
  Icon,
  Loading,
  Modal,
  ScrollView,
  SettingsAction,
  SettingsCard,
  SettingsRow,
  SettingsSection,
  SettingsSelect,
  SettingsSwitch,
  TextInput,
  useToast,
} from "@getpaseo/plugin/client/ui";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Pressable, Text, View } from "react-native";
import {
  type ClaudeNativePolicy,
  type CoreStatus,
  type ModelChoice,
  PROVIDER_PRESETS,
  type ProtocolId,
  type ProviderId,
  type SettingsSnapshot,
  type UpdateCheckInfo,
  settingsApplyUpdate,
  settingsCheckUpdate,
  settingsGet,
  settingsListModels,
  settingsNativeClaude,
  settingsProbe,
  settingsRefreshIntegrations,
  settingsSave,
  settingsToggle,
} from "../shared/settings";
import {
  buildModelDropdownState,
  buildSaveRequest,
  canAutoFetchModels,
  CLAUDE_POLICY_OPTIONS,
  composeModelChain,
  composeModelValue,
  CUSTOM_MODEL_SENTINEL,
  describeCache24h,
  describeDriftHint,
  describeKeyHint,
  describeStatusModelSummary,
  describeUpdateHint,
  filterModelChoices,
  formatProbeOutput,
  hasOriginChange,
  hasRefreshableDrift,
  initialFormForProvider,
  INVALID_URL_SENTINEL,
  isClaudePolicy,
  isProtocolId,
  isProviderId,
  isStaleGeneration,
  moveChainItem,
  parseModelChain,
  presetFor,
  reconcileUpdatePanelState,
  type UpdatePanelState,
  PROTOCOL_OPTIONS,
  reconcileClearApiKey,
  reconcileClearApiKeyOnRefresh,
  selectableModelChoices,
  splitNothink,
} from "./settings_logic";

const HOMEBREW_INSTALL_CMD = "brew install --cask delete-cloud/tap/next-prompt";
const RELEASES_URL = "https://github.com/delete-cloud/next-prompt/releases";

interface StatusPillProps {
  label: string;
  color: string;
  backgroundColor: string;
  borderColor: string;
  showDot?: boolean;
}

function StatusPill({ label, color, backgroundColor, borderColor, showDot = false }: StatusPillProps) {
  return (
    <View
      style={{
        flexDirection: "row",
        alignItems: "center",
        flexShrink: 1,
        maxWidth: "100%",
        gap: 6,
        paddingHorizontal: 10,
        paddingVertical: 4,
        borderRadius: 999,
        backgroundColor,
        borderWidth: 1,
        borderColor,
      }}
    >
      {showDot ? (
        <View style={{ width: 6, height: 6, borderRadius: 3, backgroundColor: color, flexShrink: 0 }} />
      ) : null}
      <Text style={{ color, fontSize: 12, fontWeight: "600", flexShrink: 1 }} numberOfLines={1}>
        {label}
      </Text>
    </View>
  );
}

interface StackedTextFieldProps {
  label: string;
  hint: string;
  value: string;
  placeholder: string;
  onChangeText(text: string): void;
  disabled?: boolean;
  secureTextEntry?: boolean;
  error?: string | null;
  theme: PluginSurfaceProps["theme"];
}

function StackedTextField({
  label,
  hint,
  value,
  placeholder,
  onChangeText,
  disabled = false,
  secureTextEntry = false,
  error = null,
  theme,
}: StackedTextFieldProps) {
  const [focused, setFocused] = useState(false);
  const borderColor = error
    ? theme.colors.statusDanger
    : focused
      ? theme.colors.accent
      : theme.colors.border;

  return (
    <View style={{ paddingHorizontal: 16, paddingVertical: 16, gap: 12 }}>
      <View style={{ gap: 4 }}>
        <Text style={{ color: theme.colors.foreground, fontSize: 14 }}>
          {label}
        </Text>
        <Text style={{ color: theme.colors.foregroundMuted, fontSize: 12, lineHeight: 17 }}>
          {hint}
        </Text>
      </View>
      <TextInput
        value={value}
        placeholder={placeholder}
        placeholderTextColor={theme.colors.foregroundMuted}
        editable={!disabled}
        secureTextEntry={secureTextEntry}
        autoCapitalize="none"
        autoCorrect={false}
        spellCheck={false}
        onFocus={() => setFocused(true)}
        onBlur={() => setFocused(false)}
        onChangeText={onChangeText}
        style={{
          width: "100%",
          minHeight: 34,
          paddingHorizontal: 12,
          paddingVertical: 6,
          borderRadius: 8,
          borderWidth: 1,
          borderColor,
          backgroundColor: theme.colors.surface0,
          color: theme.colors.foreground,
          fontSize: 14,
          opacity: disabled ? 0.55 : 1,
        }}
      />
      {error ? (
        <Text style={{ color: theme.colors.statusDanger, fontSize: 12, lineHeight: 16 }}>
          {error}
        </Text>
      ) : null}
    </View>
  );
}

type ModelPickerTarget = { kind: "primary" } | { kind: "chain"; index: number } | null;

interface ModelPickerModalProps {
  open: boolean;
  onOpenChange(open: boolean): void;
  title: string;
  query: string;
  onChangeQuery(next: string): void;
  choices: readonly ModelChoice[];
  selectedId: string;
  allowCustomFallback: boolean;
  compact: boolean;
  theme: PluginSurfaceProps["theme"];
  onSelectModel(modelId: string): void;
  onSelectCustomFallback(): void;
}

function ModelPickerModal({
  open,
  onOpenChange,
  title,
  query,
  onChangeQuery,
  choices,
  selectedId,
  allowCustomFallback,
  compact,
  theme,
  onSelectModel,
  onSelectCustomFallback,
}: ModelPickerModalProps) {
  const [searchFocused, setSearchFocused] = useState(false);
  const trimmedQuery = query.trim();
  const filtered = useMemo(() => filterModelChoices(choices, query), [choices, query]);
  const exactMatch = filtered.some((item) => item.id.toLowerCase() === trimmedQuery.toLowerCase());
  const listMaxHeight = compact ? 280 : 340;

  return (
    <Modal title={title} open={open} onOpenChange={onOpenChange}>
      <Modal.Content scrollable={false} contentContainerStyle={{ padding: 16, gap: 12 }}>
        <TextInput
          value={query}
          placeholder="Search or type a model ID..."
          placeholderTextColor={theme.colors.foregroundMuted}
          autoCapitalize="none"
          autoCorrect={false}
          spellCheck={false}
          onFocus={() => setSearchFocused(true)}
          onBlur={() => setSearchFocused(false)}
          onChangeText={onChangeQuery}
          style={{
            width: "100%",
            minHeight: 36,
            paddingHorizontal: 12,
            paddingVertical: 6,
            borderRadius: 8,
            borderWidth: 1,
            borderColor: searchFocused ? theme.colors.accent : theme.colors.border,
            backgroundColor: theme.colors.surface0,
            color: theme.colors.foreground,
            fontSize: 14,
          }}
        />
        <View
          style={{
            maxHeight: listMaxHeight,
            borderRadius: 10,
            borderWidth: 1,
            borderColor: theme.colors.border,
            backgroundColor: theme.colors.surface0,
            overflow: "hidden",
          }}
        >
          <FlatList
            data={filtered}
            keyExtractor={(item) => item.id}
            keyboardShouldPersistTaps="handled"
            style={{ maxHeight: listMaxHeight }}
            ItemSeparatorComponent={() => (
              <View style={{ height: 1, backgroundColor: theme.colors.border, opacity: 0.6 }} />
            )}
            renderItem={({ item }) => {
              const selected = item.id === selectedId;
              const subtitle = item.display_name && item.display_name !== item.id ? item.display_name : null;
              return (
                <Pressable
                  accessibilityRole="button"
                  accessibilityState={{ selected }}
                  onPress={() => onSelectModel(item.id)}
                  style={({ pressed, hovered }) => ({
                    flexDirection: "row",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 10,
                    paddingHorizontal: 12,
                    paddingVertical: 10,
                    backgroundColor: pressed
                      ? theme.colors.surface2
                      : hovered || selected
                        ? theme.colors.surface1
                        : "transparent",
                  })}
                >
                  <View style={{ flex: 1, gap: 2 }}>
                    <Text
                      style={{
                        color: theme.colors.foreground,
                        fontSize: 13,
                        fontWeight: selected ? "600" : "400",
                      }}
                      numberOfLines={1}
                    >
                      {item.id}
                    </Text>
                    {subtitle ? (
                      <Text
                        style={{ color: theme.colors.foregroundMuted, fontSize: 12 }}
                        numberOfLines={1}
                      >
                        {subtitle}
                      </Text>
                    ) : null}
                  </View>
                  {selected ? <Icon name="Check" size={16} color={theme.colors.accent} /> : null}
                </Pressable>
              );
            }}
            ListEmptyComponent={
              <View style={{ paddingHorizontal: 12, paddingVertical: 16 }}>
                <Text style={{ color: theme.colors.foregroundMuted, fontSize: 13 }}>
                  {trimmedQuery
                    ? "No matching model in the fetched list."
                    : "No fetched models yet. Type a model ID above to use it."}
                </Text>
              </View>
            }
          />
        </View>
        {trimmedQuery && !exactMatch ? (
          <Pressable
            accessibilityRole="button"
            onPress={() => onSelectModel(trimmedQuery)}
            style={({ pressed, hovered }) => ({
              flexDirection: "row",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 8,
              paddingHorizontal: 12,
              paddingVertical: 10,
              borderRadius: 8,
              borderWidth: 1,
              borderColor: theme.colors.border,
              backgroundColor: pressed || hovered ? theme.colors.surface2 : theme.colors.surface1,
            })}
          >
            <Text style={{ color: theme.colors.foreground, fontSize: 13, flex: 1 }} numberOfLines={1}>
              {`Use "${trimmedQuery}"`}
            </Text>
            <Icon name="CornerDownLeft" size={15} color={theme.colors.foregroundMuted} />
          </Pressable>
        ) : null}
        {allowCustomFallback ? (
          <Pressable
            accessibilityRole="button"
            onPress={onSelectCustomFallback}
            style={({ pressed, hovered }) => ({
              flexDirection: "row",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 8,
              paddingHorizontal: 12,
              paddingVertical: 10,
              borderRadius: 8,
              borderWidth: 1,
              borderColor: theme.colors.border,
              backgroundColor: pressed || hovered ? theme.colors.surface2 : theme.colors.surface1,
            })}
          >
            <View style={{ gap: 2, flex: 1 }}>
              <Text style={{ color: theme.colors.foreground, fontSize: 13, fontWeight: "500" }}>
                Custom / fallback chain
              </Text>
              <Text style={{ color: theme.colors.foregroundMuted, fontSize: 12 }}>
                Configure one or more models in individual cards.
              </Text>
            </View>
            <Icon name="Layers" size={16} color={theme.colors.foregroundMuted} />
          </Pressable>
        ) : null}
      </Modal.Content>
    </Modal>
  );
}

interface ModelCardInputProps {
  index: number;
  total: number;
  rawValue: string;
  placeholder: string;
  disabled: boolean;
  canPick: boolean;
  theme: PluginSurfaceProps["theme"];
  onChange(nextRaw: string): void;
  onPick(): void;
  onMove(delta: -1 | 1): void;
  onRemove(): void;
}

function ModelCardInput({
  index,
  total,
  rawValue,
  placeholder,
  disabled,
  canPick,
  theme,
  onChange,
  onPick,
  onMove,
  onRemove,
}: ModelCardInputProps) {
  const [focused, setFocused] = useState(false);
  const parsed = splitNothink(rawValue);
  const roleLabel = index === 0 ? "Primary" : `Fallback ${index}`;
  const borderColor = focused ? theme.colors.accent : theme.colors.border;

  const chipStyle = (active: boolean, isDisabled: boolean) => ({
    flexDirection: "row" as const,
    alignItems: "center" as const,
    justifyContent: "center" as const,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: 6,
    borderWidth: 1,
    borderColor: active ? theme.colors.accent : theme.colors.border,
    backgroundColor: active ? theme.colors.surface1 : theme.colors.surface0,
    opacity: isDisabled ? 0.4 : 1,
  });

  return (
    <View
      style={{
        padding: 12,
        borderRadius: 10,
        borderWidth: 1,
        borderColor: theme.colors.border,
        backgroundColor: theme.colors.surface1,
        gap: 8,
      }}
    >
      <View
        style={{
          flexDirection: "row",
          alignItems: "center",
          justifyContent: "space-between",
          gap: 8,
          flexWrap: "wrap",
        }}
      >
        <Text style={{ color: theme.colors.foregroundMuted, fontSize: 12, fontWeight: "500" }}>
          {roleLabel}
        </Text>
        <View style={{ flexDirection: "row", alignItems: "center", gap: 6 }}>
          <Pressable
            accessibilityRole="button"
            accessibilityLabel={`Toggle nothink for ${roleLabel}`}
            accessibilityState={{ selected: parsed.nothink, disabled }}
            disabled={disabled}
            onPress={() => {
              if (!parsed.base) return;
              onChange(composeModelValue(parsed.base, !parsed.nothink));
            }}
            style={chipStyle(parsed.nothink, disabled || !parsed.base)}
          >
            <Text
              style={{
                color: parsed.nothink ? theme.colors.accent : theme.colors.foregroundMuted,
                fontSize: 11,
                fontWeight: "500",
              }}
            >
              :nothink
            </Text>
          </Pressable>
          {canPick ? (
            <Pressable
              accessibilityRole="button"
              accessibilityLabel={`Choose model for ${roleLabel}`}
              disabled={disabled}
              onPress={onPick}
              style={chipStyle(false, disabled)}
            >
              <Text style={{ color: theme.colors.foreground, fontSize: 11 }}>Pick</Text>
            </Pressable>
          ) : null}
          {total > 1 ? (
            <>
              <Pressable
                accessibilityRole="button"
                accessibilityLabel={`Move ${roleLabel} up`}
                disabled={disabled || index === 0}
                onPress={() => onMove(-1)}
                style={chipStyle(false, disabled || index === 0)}
              >
                <Icon name="ChevronUp" size={13} color={theme.colors.foregroundMuted} />
              </Pressable>
              <Pressable
                accessibilityRole="button"
                accessibilityLabel={`Move ${roleLabel} down`}
                disabled={disabled || index === total - 1}
                onPress={() => onMove(1)}
                style={chipStyle(false, disabled || index === total - 1)}
              >
                <Icon name="ChevronDown" size={13} color={theme.colors.foregroundMuted} />
              </Pressable>
              <Pressable
                accessibilityRole="button"
                accessibilityLabel={`Remove ${roleLabel}`}
                disabled={disabled}
                onPress={onRemove}
                style={chipStyle(false, disabled)}
              >
                <Icon name="X" size={13} color={theme.colors.foregroundMuted} />
              </Pressable>
            </>
          ) : null}
        </View>
      </View>
      <TextInput
        value={rawValue}
        placeholder={placeholder}
        placeholderTextColor={theme.colors.foregroundMuted}
        editable={!disabled}
        autoCapitalize="none"
        autoCorrect={false}
        spellCheck={false}
        onFocus={() => setFocused(true)}
        onBlur={() => setFocused(false)}
        onChangeText={onChange}
        style={{
          width: "100%",
          minHeight: 34,
          paddingHorizontal: 12,
          paddingVertical: 6,
          borderRadius: 8,
          borderWidth: 1,
          borderColor,
          backgroundColor: theme.colors.surface0,
          color: theme.colors.foreground,
          fontSize: 14,
          opacity: disabled ? 0.55 : 1,
        }}
      />
    </View>
  );
}

export function NextPromptSettingsScreen({ host, layout, theme }: PluginSurfaceProps) {
  const toast = useToast();
  const fetchSettings = useRpc(settingsGet);
  const runToggle = useRpc(settingsToggle);
  const runSave = useRpc(settingsSave);
  const runProbe = useRpc(settingsProbe);
  const runNativeClaude = useRpc(settingsNativeClaude);
  const runListModels = useRpc(settingsListModels);
  const runCheckUpdate = useRpc(settingsCheckUpdate);
  const runApplyUpdate = useRpc(settingsApplyUpdate);
  const runRefreshIntegrations = useRpc(settingsRefreshIntegrations);

  const [snapshot, setSnapshot] = useState<SettingsSnapshot | null>(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [probeMessage, setProbeMessage] = useState<string | null>(null);
  const [probeError, setProbeError] = useState<string | null>(null);
  const [saveMessage, setSaveMessage] = useState<string | null>(null);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [updatePanel, setUpdatePanel] = useState<UpdatePanelState>({ info: null, message: null });
  const updateInfo = updatePanel.info;
  const updateMessage = updatePanel.message;
  const [updateError, setUpdateError] = useState<string | null>(null);
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const [applyingUpdate, setApplyingUpdate] = useState(false);
  const [refreshingIntegrations, setRefreshingIntegrations] = useState(false);
  const [refreshMessage, setRefreshMessage] = useState<string | null>(null);
  const [refreshError, setRefreshError] = useState<string | null>(null);

  const [provider, setProvider] = useState<ProviderId>("deepseek");
  const [protocol, setProtocol] = useState<ProtocolId>("chat");
  const [baseUrl, setBaseUrl] = useState("");
  const [pinnedBaseUrl, setPinnedBaseUrl] = useState("");
  const [hasMalformedSavedUrl, setHasMalformedSavedUrl] = useState(false);
  const [apiKey, setApiKey] = useState("");
  const [clearApiKey, setClearApiKey] = useState(false);
  const [dualAuth, setDualAuth] = useState(false);
  const [model, setModel] = useState("deepseek-chat");
  const [modelChain, setModelChain] = useState<string[]>(["deepseek-chat"]);
  const [customModelMode, setCustomModelMode] = useState(false);
  const [modelPickerTarget, setModelPickerTarget] = useState<ModelPickerTarget>(null);
  const [modelSearch, setModelSearch] = useState("");
  const [fetchedModels, setFetchedModels] = useState<ModelChoice[]>([]);
  const [modelsError, setModelsError] = useState<string | null>(null);
  const [fetchingModels, setFetchingModels] = useState(false);
  const [showSaveWithoutTest, setShowSaveWithoutTest] = useState(false);

  // hostGenRef increments on every host switch; every async RPC checks it before mutating UI state.
  const hostGenRef = useRef(0);
  // loadSeqRef prevents out-of-order refresh calls on the same host from overwriting newer snapshots.
  const loadSeqRef = useRef(0);
  // providerGenRef increments on every host or provider change so slow model listings cannot leak across providers.
  const providerGenRef = useRef(0);

  const fetchModelsForProvider = useCallback(
    async (targetProvider: ProviderId, opts: { silent: boolean }) => {
      const hostGen = hostGenRef.current;
      const providerGen = providerGenRef.current;
      setFetchingModels(true);
      setModelsError(null);
      try {
        const res = await runListModels({ provider: targetProvider });
        if (isStaleGeneration(hostGenRef.current, hostGen) || isStaleGeneration(providerGenRef.current, providerGen)) {
          return;
        }
        if (!res.ok) {
          setFetchedModels([]);
          if (!opts.silent) {
            setModelsError(res.error);
            toast.error(res.error);
          }
          return;
        }
        const selectable = selectableModelChoices(res.models);
        setFetchedModels(selectable);
        if (selectable.length === 0 && !opts.silent) {
          setModelsError(
            res.models.length > 0
              ? "Returned model IDs were excluded because they contained credential text; enter a model ID manually."
              : "Provider returned no models.",
          );
        } else if (selectable.length > 0 && !opts.silent) {
          toast.show(`Loaded ${selectable.length} model(s)`, { variant: "info" });
        }
      } catch (error) {
        if (isStaleGeneration(hostGenRef.current, hostGen) || isStaleGeneration(providerGenRef.current, providerGen)) {
          return;
        }
        if (!opts.silent) {
          const msg = error instanceof Error ? error.message : String(error);
          setModelsError(msg);
          toast.error(msg);
        }
      } finally {
        if (!isStaleGeneration(hostGenRef.current, hostGen) && !isStaleGeneration(providerGenRef.current, providerGen)) {
          setFetchingModels(false);
        }
      }
    },
    [runListModels, toast],
  );

  const syncFormForProvider = useCallback(
    (nextProvider: ProviderId, nextStatus: CoreStatus | null) => {
      providerGenRef.current += 1;
      const form = initialFormForProvider(nextProvider, nextStatus);
      const parsed = splitNothink(form.model);
      setProvider(form.provider);
      setProtocol(form.protocol);
      setBaseUrl(form.baseUrl);
      setPinnedBaseUrl(form.pinnedBaseUrl);
      setHasMalformedSavedUrl(form.hasMalformedSavedUrl);
      setApiKey("");
      setClearApiKey(false);
      setDualAuth(form.dualAuth);
      setModel(form.model);
      setModelChain(parseModelChain(form.model));
      setCustomModelMode(parsed.isMulti);
      setModelPickerTarget(null);
      setModelSearch("");
      setFetchedModels([]);
      setModelsError(null);
      setFetchingModels(false);
      setShowSaveWithoutTest(false);

      if (canAutoFetchModels(nextProvider, nextStatus)) {
        void fetchModelsForProvider(nextProvider, { silent: true });
      }
    },
    [fetchModelsForProvider],
  );

  const loadSnapshot = useCallback(async () => {
    const hostGen = hostGenRef.current;
    const seq = ++loadSeqRef.current;
    setLoading(true);
    setLoadError(null);
    try {
      const next = await fetchSettings({});
      if (isStaleGeneration(hostGenRef.current, hostGen) || isStaleGeneration(loadSeqRef.current, seq)) return;
      setSnapshot(next);
      if (next.cliState === "ready" && next.status) {
        const preferred: ProviderId = isProviderId(next.status.active_provider)
          ? next.status.active_provider
          : "deepseek";
        syncFormForProvider(preferred, next.status);
      }
    } catch (error) {
      if (isStaleGeneration(hostGenRef.current, hostGen) || isStaleGeneration(loadSeqRef.current, seq)) return;
      setLoadError(error instanceof Error ? error.message : String(error));
    } finally {
      if (!isStaleGeneration(hostGenRef.current, hostGen) && !isStaleGeneration(loadSeqRef.current, seq)) {
        setLoading(false);
      }
    }
  }, [fetchSettings, syncFormForProvider]);

  // Reload whenever the selected host changes, invalidating all in-flight RPCs and discarding unsaved secrets.
  useEffect(() => {
    hostGenRef.current += 1;
    providerGenRef.current += 1;
    setSnapshot(null);
    setBusy(false);
    setFetchingModels(false);
    setFetchedModels([]);
    setModelsError(null);
    setApiKey("");
    setClearApiKey(false);
    setProbeMessage(null);
    setProbeError(null);
    setSaveMessage(null);
    setSaveError(null);
    setUpdatePanel({ info: null, message: null });
    setUpdateError(null);
    setCheckingUpdate(false);
    setApplyingUpdate(false);
    setRefreshingIntegrations(false);
    setRefreshMessage(null);
    setRefreshError(null);
    setShowSaveWithoutTest(false);
    setCustomModelMode(false);
    setModelPickerTarget(null);
    setModelSearch("");
    void loadSnapshot();
  }, [host.id, loadSnapshot]);

  const status = snapshot?.cliState === "ready" ? snapshot.status : null;
  const providerInfo = useMemo(
    () => status?.providers.find((p) => p.id === provider),
    [status, provider],
  );
  const providerOptions = useMemo(
    () => PROVIDER_PRESETS.map((preset) => ({ label: preset.label, value: preset.id })),
    [],
  );
  const parsedModel = useMemo(() => splitNothink(model), [model]);
  const modelDropdown = useMemo(
    () => buildModelDropdownState(model, fetchedModels, customModelMode),
    [model, fetchedModels, customModelMode],
  );
  const showCustomModelInput = customModelMode || parsedModel.isMulti || !parsedModel.base;
  const activeChainModel =
    modelPickerTarget?.kind === "chain"
      ? splitNothink(modelChain[modelPickerTarget.index] ?? "").base
      : parsedModel.base;
  const modelTriggerLabel = showCustomModelInput
    ? "Custom / fallback"
    : parsedModel.base || "Select model";
  const updateModelChain = useCallback((nextChain: string[]) => {
    const normalized = nextChain.length > 0 ? nextChain : [""];
    setModelChain(normalized);
    setModel(composeModelChain(normalized));
    setSaveError(null);
    setShowSaveWithoutTest(false);
  }, []);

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

  const reconcileUpdateWithStatus = useCallback((nextStatus: CoreStatus | null) => {
    if (!nextStatus) return;
    setUpdatePanel((prev) => reconcileUpdatePanelState(prev, nextStatus));
  }, []);

  // If an unrelated refresh (toggle / Claude policy) observes a different endpoint origin for the
  // active provider while the user has an unsaved API key draft, invalidate the draft key immediately.
  const applyRefreshedSnapshot = useCallback(
    (next: SettingsSnapshot) => {
      const prevHasSavedKey = Boolean(
        snapshot?.cliState === "ready" && snapshot.status?.providers.find((p) => p.id === provider)?.has_saved_key,
      );
      setSnapshot(next);
      if (next.cliState !== "ready" || !next.status) return;
      reconcileUpdateWithStatus(next.status);
      const nextInfo = next.status.providers.find((p) => p.id === provider);
      const nextEndpoint =
        provider === "custom"
          ? nextInfo?.saved_base_url && nextInfo.saved_base_url !== INVALID_URL_SENTINEL
            ? nextInfo.saved_base_url
            : ""
          : nextInfo?.effective_base_url || nextInfo?.default_base_url || "";
      const currentTypedUrl = baseUrl;
      let effectivePinned = pinnedBaseUrl;
      if (hasOriginChange(nextEndpoint, pinnedBaseUrl)) {
        effectivePinned = nextEndpoint;
        const hadDraftKey = Boolean(apiKey.trim());
        setPinnedBaseUrl(nextEndpoint);
        if (hadDraftKey) {
          setApiKey("");
          toast.show("Provider endpoint changed on this host; cleared unsaved API key draft.", {
            variant: "warning",
          });
        }
      }
      setClearApiKey((prev) =>
        reconcileClearApiKeyOnRefresh(
          prev,
          prevHasSavedKey,
          Boolean(nextInfo?.has_saved_key),
          currentTypedUrl,
          effectivePinned,
        ),
      );
    },
    [apiKey, baseUrl, pinnedBaseUrl, provider, reconcileUpdateWithStatus, snapshot, toast],
  );

  const handleToggle = useCallback(
    async (nextEnabled: boolean) => {
      const hostGen = hostGenRef.current;
      setBusy(true);
      try {
        const res = await runToggle({ enabled: nextEnabled });
        if (isStaleGeneration(hostGenRef.current, hostGen)) return;
        applyRefreshedSnapshot(res.settings);
        if (res.ok) {
          toast.show(nextEnabled ? "Next prompt enabled" : "Next prompt paused", { variant: "success" });
        } else {
          toast.error(res.message);
        }
      } catch (error) {
        if (isStaleGeneration(hostGenRef.current, hostGen)) return;
        toast.error(error instanceof Error ? error.message : String(error));
      } finally {
        if (!isStaleGeneration(hostGenRef.current, hostGen)) setBusy(false);
      }
    },
    [applyRefreshedSnapshot, runToggle, toast],
  );

  const handleProbe = useCallback(async () => {
    const hostGen = hostGenRef.current;
    const primaryModel = status?.models[0];
    setBusy(true);
    setProbeMessage(null);
    setProbeError(null);
    try {
      const res = await runProbe({ model: primaryModel });
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      if (res.ok) {
        setProbeMessage(formatProbeOutput(res.output));
        toast.show("Model probe succeeded", { variant: "success" });
      } else {
        setProbeError(formatProbeOutput(res.output));
        toast.error("Model probe failed");
      }
    } catch (error) {
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      const msg = error instanceof Error ? error.message : String(error);
      setProbeError(msg);
      toast.error(msg);
    } finally {
      if (!isStaleGeneration(hostGenRef.current, hostGen)) setBusy(false);
    }
  }, [runProbe, status, toast]);

  const handleProviderChange = useCallback(
    (nextProvider: ProviderId) => {
      setSaveMessage(null);
      setSaveError(null);
      syncFormForProvider(nextProvider, status);
    },
    [status, syncFormForProvider],
  );

  const handleFetchModels = useCallback(async () => {
    await fetchModelsForProvider(provider, { silent: false });
  }, [fetchModelsForProvider, provider]);

  const handleSave = useCallback(
    async (skipProbe: boolean) => {
      const built = buildSaveRequest({
        provider,
        status,
        model,
        baseUrl,
        pinnedBaseUrl,
        protocol,
        apiKey,
        clearApiKey,
        dualAuth,
        skipProbe,
      });
      if (!built.ok) {
        setSaveError(built.error);
        toast.error(built.error);
        return;
      }

      const hostGen = hostGenRef.current;
      setBusy(true);
      setSaveMessage(null);
      setSaveError(null);
      try {
        const res = await runSave(built.payload);
        if (isStaleGeneration(hostGenRef.current, hostGen)) return;
        if (res.ok) {
          setSnapshot(res.settings);
          setSaveMessage(res.message);
          setShowSaveWithoutTest(false);
          setApiKey("");
          setClearApiKey(false);
          if (res.settings.cliState === "ready" && res.settings.status) {
            reconcileUpdateWithStatus(res.settings.status);
            syncFormForProvider(provider, res.settings.status);
          }
          toast.show(res.message, { variant: "success" });
        } else {
          applyRefreshedSnapshot(res.settings);
          setSaveError(res.message);
          if (!skipProbe) setShowSaveWithoutTest(true);
          toast.error(res.message);
        }
      } catch (error) {
        if (isStaleGeneration(hostGenRef.current, hostGen)) return;
        const msg = error instanceof Error ? error.message : String(error);
        setSaveError(msg);
        if (!skipProbe) setShowSaveWithoutTest(true);
        toast.error(msg);
      } finally {
        if (!isStaleGeneration(hostGenRef.current, hostGen)) setBusy(false);
      }
    },
    [
      apiKey,
      applyRefreshedSnapshot,
      baseUrl,
      clearApiKey,
      dualAuth,
      model,
      pinnedBaseUrl,
      protocol,
      provider,
      reconcileUpdateWithStatus,
      runSave,
      status,
      syncFormForProvider,
      toast,
    ],
  );

  const handleClaudePolicyChange = useCallback(
    async (policy: ClaudeNativePolicy) => {
      const hostGen = hostGenRef.current;
      setBusy(true);
      try {
        const res = await runNativeClaude({ policy });
        if (isStaleGeneration(hostGenRef.current, hostGen)) return;
        applyRefreshedSnapshot(res.settings);
        if (res.ok) {
          toast.show("Updated global Claude suggestion policy", { variant: "success" });
        } else {
          toast.error(res.message);
        }
      } catch (error) {
        if (isStaleGeneration(hostGenRef.current, hostGen)) return;
        toast.error(error instanceof Error ? error.message : String(error));
      } finally {
        if (!isStaleGeneration(hostGenRef.current, hostGen)) setBusy(false);
      }
    },
    [applyRefreshedSnapshot, runNativeClaude, toast],
  );

  const handleCheckUpdate = useCallback(async () => {
    const hostGen = hostGenRef.current;
    setCheckingUpdate(true);
    setUpdateError(null);
    setUpdatePanel((prev) => ({ ...prev, message: null }));
    try {
      const res = await runCheckUpdate({});
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      if (res.ok && res.update) {
        setUpdatePanel({ info: res.update, message: null });
        if (res.update.status === "update_available") {
          toast.show(`Update available: ${res.update.latest}`, { variant: "info" });
        } else if (res.update.status === "up_to_date") {
          toast.show(`Up to date (${res.update.current})`, { variant: "success" });
        }
      } else {
        const msg = res.error || "Update check failed.";
        setUpdateError(msg);
        toast.error(msg);
      }
    } catch (error) {
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      const msg = error instanceof Error ? error.message : String(error);
      setUpdateError(msg);
      toast.error(msg);
    } finally {
      if (!isStaleGeneration(hostGenRef.current, hostGen)) setCheckingUpdate(false);
    }
  }, [runCheckUpdate, toast]);

  const handleApplyUpdate = useCallback(async () => {
    const hostGen = hostGenRef.current;
    setApplyingUpdate(true);
    setBusy(true);
    setUpdateError(null);
    setUpdatePanel((prev) => ({ ...prev, message: null }));
    try {
      const res = await runApplyUpdate({});
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      applyRefreshedSnapshot(res.settings);
      if (res.ok && res.result) {
        const appliedVersion = res.result.current;
        setUpdatePanel((prev) => ({
          info: prev.info
            ? {
                ...prev.info,
                current: appliedVersion,
                current_raw: appliedVersion,
                status: "up_to_date",
                can_self_update: false,
              }
            : null,
          message: res.message,
        }));
        toast.show(res.message, { variant: "success" });
      } else {
        setUpdateError(res.message);
        toast.error(res.message);
      }
    } catch (error) {
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      const msg = error instanceof Error ? error.message : String(error);
      setUpdateError(msg);
      toast.error(msg);
    } finally {
      if (!isStaleGeneration(hostGenRef.current, hostGen)) {
        setApplyingUpdate(false);
        setBusy(false);
      }
    }
  }, [applyRefreshedSnapshot, runApplyUpdate, toast]);

  const handleRefreshIntegrations = useCallback(async () => {
    const hostGen = hostGenRef.current;
    setRefreshingIntegrations(true);
    setBusy(true);
    setRefreshMessage(null);
    setRefreshError(null);
    try {
      const res = await runRefreshIntegrations({});
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      applyRefreshedSnapshot(res.settings);
      if (res.ok) {
        setRefreshMessage(res.message);
        toast.show("Integrations refreshed", { variant: "success" });
      } else {
        setRefreshError(res.message);
        toast.error(res.message);
      }
    } catch (error) {
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      const msg = error instanceof Error ? error.message : String(error);
      setRefreshError(msg);
      toast.error(msg);
    } finally {
      if (!isStaleGeneration(hostGenRef.current, hostGen)) {
        setRefreshingIntegrations(false);
        setBusy(false);
      }
    }
  }, [applyRefreshedSnapshot, runRefreshIntegrations, toast]);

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
              onPress={() => void loadSnapshot()}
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
              onPress={() => void loadSnapshot()}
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
              onPress={() => void loadSnapshot()}
            />
          </SettingsCard>
        </SettingsSection>
      </ScrollView>
    );
  }

  const statusHeadline = !status.configured
    ? "Not configured"
    : status.paused
      ? "Paused"
      : "Ready";

  const currentClaudePolicy: ClaudeNativePolicy =
    status.native_claude_origin === "config" && isClaudePolicy(status.native_claude)
      ? status.native_claude
      : "default";

  const preset = presetFor(provider);
  const showProtocolSelect =
    provider === "custom" || Boolean(providerInfo?.saved_protocol && providerInfo.saved_protocol !== providerInfo.default_protocol);
  const displayedDefaultUrl =
    pinnedBaseUrl && pinnedBaseUrl !== INVALID_URL_SENTINEL
      ? pinnedBaseUrl
      : providerInfo?.default_base_url && providerInfo.default_base_url !== INVALID_URL_SENTINEL
        ? providerInfo.default_base_url
        : "";
  const originChanged = hasOriginChange(baseUrl, displayedDefaultUrl);
  const canResetBaseUrl =
    provider !== "custom" &&
    Boolean(providerInfo?.default_base_url) &&
    providerInfo?.default_base_url !== INVALID_URL_SENTINEL &&
    (Boolean(baseUrl && baseUrl !== providerInfo?.default_base_url) ||
      Boolean(pinnedBaseUrl && pinnedBaseUrl !== providerInfo?.default_base_url));

  const cache24h = describeCache24h(status.cache_24h);
  const statusToneColor = !status.configured
    ? theme.colors.statusDanger
    : status.paused
      ? theme.colors.statusWarning
      : theme.colors.statusSuccess;
  const cliVersionLabel = status.version ? `CLI v${status.version.replace(/^v/, "")}` : null;

  return (
    <ScrollView contentContainerStyle={{ padding: contentPadding, gap: 16 }}>
      <SettingsSection
        title={`Status (${host.label})`}
        trailing={
          cliVersionLabel ? (
            <Text style={{ color: theme.colors.foregroundMuted, fontSize: 12 }}>
              {cliVersionLabel}
            </Text>
          ) : undefined
        }
      >
        <SettingsCard>
          <SettingsRow
            label="Active model"
            hint={describeStatusModelSummary(status)}
            error={status.config_error || null}
          >
            <StatusPill
              label={statusHeadline}
              color={statusToneColor}
              backgroundColor={theme.colors.surface2}
              borderColor={theme.colors.border}
              showDot={true}
            />
          </SettingsRow>
          {cache24h ? (
            <SettingsRow label="Prompt cache (24h)" hint={cache24h.detail}>
              <Text
                style={{
                  color: theme.colors.foregroundMuted,
                  fontSize: 13,
                  fontWeight: "500",
                  fontVariant: ["tabular-nums"],
                }}
              >
                {cache24h.badge}
              </Text>
            </SettingsRow>
          ) : null}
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
          {hasRefreshableDrift(status) ? (
            <SettingsAction
              label="Refresh integrations"
              hint={refreshMessage ?? describeDriftHint(status)}
              error={refreshError}
              actionLabel={refreshingIntegrations ? "Refreshing..." : "Refresh"}
              disabled={busy || refreshingIntegrations}
              onPress={() => void handleRefreshIntegrations()}
            />
          ) : null}
          <SettingsAction
            label="Updates"
            hint={updateMessage ?? describeUpdateHint(updateInfo, status.version)}
            error={updateError}
            actionLabel={checkingUpdate ? "Checking..." : "Check"}
            disabled={busy || checkingUpdate || applyingUpdate}
            onPress={() => void handleCheckUpdate()}
          />
          {updateInfo?.status === "update_available" ? (
            updateInfo.can_self_update ? (
              <SettingsAction
                label={`Install ${updateInfo.latest}`}
                hint="Download verified release binary, replace in place, and refresh installed integrations."
                actionLabel={applyingUpdate ? "Updating..." : "Update"}
                disabled={busy || applyingUpdate || checkingUpdate}
                onPress={() => void handleApplyUpdate()}
              />
            ) : (
              <SettingsAction
                label="Upgrade command"
                hint={updateInfo.upgrade_command}
                actionLabel="Copy"
                disabled={busy}
                onPress={() => void handleCopy(updateInfo.upgrade_command, "upgrade command")}
              />
            )
          ) : null}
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
          <StackedTextField
            label="API key"
            hint={describeKeyHint(providerInfo, provider)}
            value={apiKey}
            placeholder={preset.needsApiKey ? "Paste API key (sk-...)" : ""}
            secureTextEntry={true}
            disabled={busy || clearApiKey}
            theme={theme}
            onChangeText={(text) => {
              setApiKey(text);
              setSaveError(null);
            }}
          />
          {providerInfo?.has_saved_key || originChanged ? (
            <SettingsSwitch
              label={providerInfo?.has_saved_key ? "Clear saved API key" : "Proceed without API key"}
              hint={
                providerInfo?.has_saved_key
                  ? "Remove the stored key for this provider when saving."
                  : "Required when changing to a different host without entering an API key."
              }
              value={clearApiKey}
              disabled={busy}
              onValueChange={(next) => {
                setClearApiKey(next);
                if (next) {
                  setApiKey("");
                }
              }}
            />
          ) : null}
          <SettingsRow
            label="Model"
            hint={
              status.models_env
                ? `Note: ${status.models_env} is set on ${host.label} and overrides the saved model until unset.`
                : fetchingModels
                  ? "Loading models from provider..."
                  : "Choose a fast model, or select Custom / fallback."
            }
            error={modelsError}
          >
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="Select model"
              disabled={busy}
              onPress={() => {
                setModelSearch("");
                setModelPickerTarget({ kind: "primary" });
              }}
              style={({ pressed, hovered }) => ({
                flexDirection: "row",
                alignItems: "center",
                gap: 6,
                maxWidth: layout.compact ? 180 : 280,
                minHeight: 34,
                paddingHorizontal: 12,
                paddingVertical: 6,
                borderRadius: 999,
                borderWidth: 1,
                borderColor: theme.colors.border,
                backgroundColor: pressed || hovered ? theme.colors.surface2 : theme.colors.surface0,
                opacity: busy ? 0.55 : 1,
              })}
            >
              <Text
                style={{ color: theme.colors.foreground, fontSize: 14, flexShrink: 1 }}
                numberOfLines={1}
              >
                {modelTriggerLabel}
              </Text>
              <Icon name="ChevronDown" size={14} color={theme.colors.foregroundMuted} />
            </Pressable>
          </SettingsRow>
          {!showCustomModelInput && parsedModel.base ? (
            <SettingsSwitch
              label="Disable reasoning (:nothink)"
              hint="Skip reasoning tokens for lower latency when supported by the model."
              value={parsedModel.nothink}
              disabled={busy}
              onValueChange={(next) => {
                const nextModel = composeModelValue(parsedModel.base, next);
                setModel(nextModel);
                setModelChain([nextModel]);
                setSaveError(null);
                setShowSaveWithoutTest(false);
              }}
            />
          ) : null}
          {showCustomModelInput ? (
            <View style={{ paddingHorizontal: 16, paddingVertical: 16, gap: 12 }}>
              <View style={{ gap: 4 }}>
                <Text style={{ color: theme.colors.foreground, fontSize: 14 }}>
                  Models (fallback chain)
                </Text>
                <Text style={{ color: theme.colors.foregroundMuted, fontSize: 12, lineHeight: 17 }}>
                  Tried in order from top to bottom. Add one model per card.
                </Text>
              </View>
              <View style={{ gap: 8 }}>
                {modelChain.map((entry, idx) => (
                  <ModelCardInput
                    key={`model-slot-${idx}`}
                    index={idx}
                    total={modelChain.length}
                    rawValue={entry}
                    placeholder={idx === 0 ? preset.suggestedModel : "Fallback model ID"}
                    disabled={busy}
                    canPick={fetchedModels.length > 0}
                    theme={theme}
                    onChange={(nextRaw) => {
                      const next = [...modelChain];
                      next[idx] = nextRaw;
                      updateModelChain(next);
                    }}
                    onPick={() => {
                      setModelSearch("");
                      setModelPickerTarget({ kind: "chain", index: idx });
                    }}
                    onMove={(delta) => updateModelChain(moveChainItem(modelChain, idx, delta))}
                    onRemove={() => {
                      const next = modelChain.filter((_, i) => i !== idx);
                      updateModelChain(next);
                    }}
                  />
                ))}
              </View>
              <Pressable
                accessibilityRole="button"
                accessibilityLabel="Add fallback model"
                disabled={busy}
                onPress={() => setModelChain((prev) => [...prev, ""])}
                style={({ pressed, hovered }) => ({
                  flexDirection: "row",
                  alignItems: "center",
                  justifyContent: "center",
                  gap: 6,
                  minHeight: 36,
                  paddingHorizontal: 12,
                  paddingVertical: 8,
                  borderRadius: 8,
                  borderWidth: 1,
                  borderStyle: "dashed",
                  borderColor: theme.colors.border,
                  backgroundColor: pressed || hovered ? theme.colors.surface2 : theme.colors.surface0,
                  opacity: busy ? 0.55 : 1,
                })}
              >
                <Icon name="Plus" size={14} color={theme.colors.foreground} />
                <Text style={{ color: theme.colors.foreground, fontSize: 13, fontWeight: "500" }}>
                  Add fallback model
                </Text>
              </Pressable>
            </View>
          ) : null}
          {fetchedModels.length === 0 && !fetchingModels ? (
            <SettingsAction
              label="Fetch models"
              hint="Load available model IDs from the provider using saved or environment credentials."
              actionLabel="Fetch"
              disabled={busy}
              onPress={() => void handleFetchModels()}
            />
          ) : null}
          <StackedTextField
            label="Base URL"
            hint={
              provider === "custom"
                ? "Required. Full API base URL (for example https://api.example.com/v1)."
                : displayedDefaultUrl
                  ? "Optional override."
                  : "Optional custom endpoint base URL."
            }
            error={
              hasMalformedSavedUrl
                ? "Saved Base URL in config.json is invalid; enter a valid http(s) URL or save to reset."
                : null
            }
            value={baseUrl}
            placeholder={displayedDefaultUrl || "https://api.example.com/v1"}
            disabled={busy}
            theme={theme}
            onChangeText={(text) => {
              setBaseUrl(text);
              setClearApiKey((prev) => reconcileClearApiKey(prev, Boolean(providerInfo?.has_saved_key), text, displayedDefaultUrl));
              setHasMalformedSavedUrl(false);
              setSaveError(null);
            }}
          />
          {canResetBaseUrl && providerInfo?.default_base_url ? (
            <SettingsAction
              label="Reset Base URL to default"
              hint={`Restore ${providerInfo.default_base_url} in the Base URL field before saving.`}
              actionLabel="Reset"
              disabled={busy}
              onPress={() => {
                const defUrl = providerInfo.default_base_url;
                setBaseUrl(defUrl);
                setClearApiKey((prev) => reconcileClearApiKey(prev, Boolean(providerInfo?.has_saved_key), defUrl, displayedDefaultUrl));
                setHasMalformedSavedUrl(false);
              }}
            />
          ) : null}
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
            label="Save"
            hint={saveMessage ?? "Tests the model first and saves to owner-only config.json (0600)."}
            error={saveError}
            actionLabel={busy ? "Saving..." : "Save"}
            disabled={busy}
            onPress={() => void handleSave(false)}
          />
          {showSaveWithoutTest ? (
            <SettingsAction
              label="Save without testing"
              hint="Write settings even though the live probe failed."
              actionLabel="Save anyway"
              disabled={busy}
              onPress={() => void handleSave(true)}
            />
          ) : null}
        </SettingsCard>
      </SettingsSection>

      <SettingsSection title={`Native suggestions (global on ${host.label})`}>
        <SettingsCard>
          <SettingsSelect
            label="Claude Code policy (global)"
            hint="Applies to Claude across Paseo, CLI hooks, and shims on this host (writes native_suggestions.claude). Default shows suggestions in Paseo and respects native suggestions in Claude CLI."
            value={currentClaudePolicy}
            options={CLAUDE_POLICY_OPTIONS}
            disabled={busy}
            onValueChange={(next) => void handleClaudePolicyChange(next)}
          />
        </SettingsCard>
      </SettingsSection>
      <ModelPickerModal
        open={modelPickerTarget !== null}
        onOpenChange={(open) => {
          if (!open) setModelPickerTarget(null);
        }}
        title={
          modelPickerTarget?.kind === "chain"
            ? modelPickerTarget.index === 0
              ? "Select primary model"
              : `Select fallback ${modelPickerTarget.index}`
            : "Select model"
        }
        query={modelSearch}
        onChangeQuery={setModelSearch}
        choices={modelDropdown.options
          .filter((opt) => opt.value !== CUSTOM_MODEL_SENTINEL)
          .map((opt) => {
            const fetched = fetchedModels.find((m) => m.id === opt.value);
            return fetched ?? { id: opt.value, display_id: opt.value, display_name: "" };
          })}
        selectedId={activeChainModel}
        allowCustomFallback={modelPickerTarget?.kind === "primary"}
        compact={layout.compact}
        theme={theme}
        onSelectModel={(picked) => {
          setSaveError(null);
          setShowSaveWithoutTest(false);
          if (modelPickerTarget?.kind === "chain") {
            const idx = modelPickerTarget.index;
            const currentNothink = splitNothink(modelChain[idx] ?? "").nothink;
            const next = [...modelChain];
            next[idx] = composeModelValue(picked, currentNothink);
            updateModelChain(next);
          } else {
            const nextModel = composeModelValue(picked, parsedModel.nothink);
            setCustomModelMode(false);
            setModel(nextModel);
            setModelChain([nextModel]);
          }
          setModelPickerTarget(null);
        }}
        onSelectCustomFallback={() => {
          setCustomModelMode(true);
          setModelChain((prev) => (prev.some((s) => s.trim()) ? prev : parseModelChain(model)));
          setModelPickerTarget(null);
        }}
      />
    </ScrollView>
  );
}
