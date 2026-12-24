import { type PluginSurfaceProps, useRpc, useTranslation } from "@getpaseo/plugin/client";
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
import { messages } from "./i18n";
import {
  appendUnifiedModel,
  buildSaveRequest,
  canAutoFetchModels,
  CLAUDE_POLICY_OPTIONS,
  composeUnifiedModelValue,
  deriveUnifiedModelState,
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
  moveUnifiedModel,
  parseCache24h,
  presetFor,
  reconcileClearApiKey,
  reconcileClearApiKeyOnRefresh,
  reconcileUpdatePanelState,
  REFRESHABLE_DRIFT_STATES,
  removeUnifiedModel,
  replaceUnifiedModel,
  selectableModelChoices,
  setUnifiedReasoningOff,
  stripNothinkSuffix,
  type UnifiedModelState,
  type UpdatePanelState,
  PROTOCOL_OPTIONS,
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

type ModelPickerTarget = { kind: "replace"; index: number } | { kind: "add" } | null;

interface ModelPickerModalProps {
  open: boolean;
  onOpenChange(open: boolean): void;
  title: string;
  query: string;
  onChangeQuery(next: string): void;
  choices: readonly ModelChoice[];
  currentModels: readonly string[];
  targetIndex: number | null;
  theme: PluginSurfaceProps["theme"];
  onSelectModel(modelId: string): void;
}

function ModelPickerModal({
  open,
  onOpenChange,
  title,
  query,
  onChangeQuery,
  choices,
  currentModels,
  targetIndex,
  theme,
  onSelectModel,
}: ModelPickerModalProps) {
  const { t } = useTranslation(messages);
  const roleLabel = (idx: number) =>
    idx === 0 ? t("form.rolePrimary") : t("form.roleFallbackIndexed", { index: idx });
  const [searchFocused, setSearchFocused] = useState(false);
  const typedId = stripNothinkSuffix(query);
  const filtered = useMemo(() => filterModelChoices(choices, typedId), [choices, typedId]);
  const exactMatch = Boolean(
    typedId && filtered.some((item) => item.id.toLowerCase() === typedId.toLowerCase()),
  );
  const typedAlreadyUsedAt = typedId
    ? currentModels.findIndex((id, idx) => id === typedId && idx !== targetIndex)
    : -1;

  const submitTyped = () => {
    if (!typedId || typedAlreadyUsedAt >= 0) return;
    if (exactMatch) {
      const matched = filtered.find((item) => item.id.toLowerCase() === typedId.toLowerCase());
      if (matched) onSelectModel(matched.id);
      return;
    }
    onSelectModel(typedId);
  };

  return (
    <Modal title={title} open={open} onOpenChange={onOpenChange}>
      <Modal.Content
        scrollable={false}
        style={{ flex: 1 }}
        contentContainerStyle={{ flex: 1, padding: 16, gap: 12 }}
      >
        <TextInput
          value={query}
          placeholder={t("picker.placeholder")}
          placeholderTextColor={theme.colors.foregroundMuted}
          autoCapitalize="none"
          autoCorrect={false}
          spellCheck={false}
          returnKeyType="done"
          onFocus={() => setSearchFocused(true)}
          onBlur={() => setSearchFocused(false)}
          onSubmitEditing={submitTyped}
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
            flex: 1,
            minHeight: 160,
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
            style={{ flex: 1 }}
            ListHeaderComponent={
              typedId && !exactMatch ? (
                <Pressable
                  accessibilityRole="button"
                  disabled={typedAlreadyUsedAt >= 0}
                  onPress={() => onSelectModel(typedId)}
                  style={({ pressed, hovered }) => ({
                    flexDirection: "row",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 8,
                    paddingHorizontal: 12,
                    paddingVertical: 11,
                    borderBottomWidth: filtered.length > 0 ? 1 : 0,
                    borderColor: theme.colors.border,
                    backgroundColor: pressed || hovered ? theme.colors.surface2 : theme.colors.surface1,
                    opacity: typedAlreadyUsedAt >= 0 ? 0.55 : 1,
                  })}
                >
                  <Text
                    style={{ color: theme.colors.foreground, fontSize: 13, fontWeight: "500", flex: 1 }}
                    numberOfLines={1}
                  >
                    {t("picker.useTyped", { id: typedId })}
                  </Text>
                  {typedAlreadyUsedAt >= 0 ? (
                    <Text style={{ color: theme.colors.foregroundMuted, fontSize: 12 }}>
                      {roleLabel(typedAlreadyUsedAt)}
                    </Text>
                  ) : (
                    <Icon name="CornerDownLeft" size={15} color={theme.colors.foregroundMuted} />
                  )}
                </Pressable>
              ) : null
            }
            ItemSeparatorComponent={() => (
              <View style={{ height: 1, backgroundColor: theme.colors.border, opacity: 0.6 }} />
            )}
            renderItem={({ item }) => {
              const usedAt = currentModels.indexOf(item.id);
              const isCurrentSlot = targetIndex !== null && usedAt === targetIndex;
              const isTakenElsewhere = usedAt >= 0 && !isCurrentSlot;
              const subtitle = item.display_name && item.display_name !== item.id ? item.display_name : null;
              return (
                <Pressable
                  accessibilityRole="button"
                  accessibilityState={{ selected: isCurrentSlot, disabled: isTakenElsewhere }}
                  disabled={isTakenElsewhere}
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
                      : hovered || isCurrentSlot
                        ? theme.colors.surface1
                        : "transparent",
                    opacity: isTakenElsewhere ? 0.5 : 1,
                  })}
                >
                  <View style={{ flex: 1, gap: 2 }}>
                    <Text
                      style={{
                        color: theme.colors.foreground,
                        fontSize: 13,
                        fontWeight: isCurrentSlot ? "600" : "400",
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
                  {isCurrentSlot ? (
                    <Icon name="Check" size={16} color={theme.colors.accent} />
                  ) : isTakenElsewhere ? (
                    <Text style={{ color: theme.colors.foregroundMuted, fontSize: 12 }}>
                      {roleLabel(usedAt)}
                    </Text>
                  ) : null}
                </Pressable>
              );
            }}
            ListEmptyComponent={
              typedId && !exactMatch ? null : (
                <View style={{ paddingHorizontal: 12, paddingVertical: 16 }}>
                  <Text style={{ color: theme.colors.foregroundMuted, fontSize: 13 }}>
                    {typedId ? t("picker.emptyNoMatch") : t("picker.emptyNoModels")}
                  </Text>
                </View>
              )
            }
          />
        </View>
      </Modal.Content>
    </Modal>
  );
}

export function NextPromptSettingsScreen({ host, layout, theme }: PluginSurfaceProps) {
  const toast = useToast();
  const { locale, t } = useTranslation(messages);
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
  const [modelState, setModelState] = useState<UnifiedModelState>(() =>
    deriveUnifiedModelState("deepseek-chat:nothink"),
  );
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
          const msg = res.models.length > 0 ? t("form.modelsRedacted") : t("form.modelsEmpty");
          setModelsError(msg);
          toast.error(msg);
        } else if (selectable.length > 0 && !opts.silent) {
          toast.show(t("toast.loadedModels", { count: selectable.length }), { variant: "info" });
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
    [runListModels, t, toast],
  );

  const syncFormForProvider = useCallback(
    (nextProvider: ProviderId, nextStatus: CoreStatus | null) => {
      providerGenRef.current += 1;
      const form = initialFormForProvider(nextProvider, nextStatus);
      setProvider(form.provider);
      setProtocol(form.protocol);
      setBaseUrl(form.baseUrl);
      setPinnedBaseUrl(form.pinnedBaseUrl);
      setHasMalformedSavedUrl(form.hasMalformedSavedUrl);
      setApiKey("");
      setClearApiKey(false);
      setDualAuth(form.dualAuth);
      setModelState(deriveUnifiedModelState(form.model));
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
    () => PROVIDER_PRESETS.map((preset) => ({ label: t(`provider.${preset.id}`), value: preset.id })),
    [t],
  );
  const protocolOptions = useMemo(
    () => PROTOCOL_OPTIONS.map((opt) => ({ label: t(`protocol.${opt.value}`), value: opt.value })),
    [t],
  );
  const claudePolicyOptions = useMemo(
    () => CLAUDE_POLICY_OPTIONS.map((opt) => ({ label: t(`claudePolicy.${opt.value}`), value: opt.value })),
    [t],
  );
  const roleLabel = (idx: number) =>
    idx === 0 ? t("form.rolePrimary") : t("form.roleFallbackIndexed", { index: idx });
  const modelChoices = useMemo<ModelChoice[]>(() => {
    const out: ModelChoice[] = [];
    const seen = new Set<string>();
    for (const m of fetchedModels) {
      const bare = stripNothinkSuffix(m.id);
      if (!bare || seen.has(bare)) continue;
      seen.add(bare);
      out.push({ ...m, id: bare, display_id: bare });
    }
    for (const bare of modelState.models) {
      if (!bare || seen.has(bare)) continue;
      seen.add(bare);
      out.push({ id: bare, display_id: bare, display_name: "" });
    }
    return out;
  }, [fetchedModels, modelState.models]);
  const updateModelState = useCallback((next: UnifiedModelState) => {
    setModelState(next);
    setSaveError(null);
    setShowSaveWithoutTest(false);
  }, []);

  const handleCopy = useCallback(
    async (text: string, label: string) => {
      try {
        await copyText(text);
        toast.show(t("toast.copied", { label }), { variant: "success" });
      } catch {
        toast.error(t("error.clipboardUnavailable"));
      }
    },
    [t, toast],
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
          toast.show(t("toast.endpointChangedClearedKey"), {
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
    [apiKey, baseUrl, pinnedBaseUrl, provider, reconcileUpdateWithStatus, snapshot, t, toast],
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
          toast.show(nextEnabled ? t("toast.enabled") : t("toast.paused"), { variant: "success" });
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
    [applyRefreshedSnapshot, runToggle, t, toast],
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
        toast.show(t("toast.probeOk"), { variant: "success" });
      } else {
        setProbeError(formatProbeOutput(res.output));
        toast.error(t("toast.probeFailed"));
      }
    } catch (error) {
      if (isStaleGeneration(hostGenRef.current, hostGen)) return;
      const msg = error instanceof Error ? error.message : String(error);
      setProbeError(msg);
      toast.error(msg);
    } finally {
      if (!isStaleGeneration(hostGenRef.current, hostGen)) setBusy(false);
    }
  }, [runProbe, status, t, toast]);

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
        model: composeUnifiedModelValue(modelState),
        baseUrl,
        pinnedBaseUrl,
        protocol,
        apiKey,
        clearApiKey,
        dualAuth,
        skipProbe,
      });
      if (!built.ok) {
        const msg =
          built.errorCode === "empty_model"
            ? t("error.emptyModel")
            : built.errorCode === "invalid_base_url"
              ? t("error.invalidBaseUrl")
              : t("error.customBaseUrlRequired");
        setSaveError(msg);
        toast.error(msg);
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
      modelState,
      pinnedBaseUrl,
      protocol,
      provider,
      reconcileUpdateWithStatus,
      runSave,
      status,
      syncFormForProvider,
      t,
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
          toast.show(t("toast.claudePolicyUpdated"), { variant: "success" });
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
    [applyRefreshedSnapshot, runNativeClaude, t, toast],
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
          toast.show(t("toast.updateAvailable", { version: res.update.latest }), { variant: "info" });
        } else if (res.update.status === "up_to_date") {
          toast.show(t("toast.upToDate", { version: res.update.current }), { variant: "success" });
        }
      } else {
        const msg = res.error || t("toast.updateCheckFailed");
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
  }, [runCheckUpdate, t, toast]);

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
        toast.show(t("toast.integrationsRefreshed"), { variant: "success" });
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
  }, [applyRefreshedSnapshot, runRefreshIntegrations, t, toast]);

  if (loading && !snapshot) {
    return <Loading />;
  }

  const contentPadding = layout.compact ? 16 : 24;

  if (loadError) {
    return (
      <ScrollView contentContainerStyle={{ padding: contentPadding, gap: 16 }}>
        <SettingsSection title={t("status.pluginSectionTitle", { host: host.label })}>
          <SettingsCard>
            <SettingsAction
              label={t("error.loadTitle")}
              hint={t("error.loadHint", { host: host.label })}
              error={loadError}
              actionLabel={t("common.retry")}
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
        <SettingsSection title={t("status.pluginSectionTitle", { host: host.label })}>
          <SettingsCard>
            <SettingsRow
              label={t("error.missingTitle")}
              hint={t("error.missingHint", { host: host.label })}
              error={snapshot.error}
            />
            <SettingsAction
              label={t("error.missingHomebrew")}
              hint={HOMEBREW_INSTALL_CMD}
              actionLabel={t("common.copy")}
              onPress={() => void handleCopy(HOMEBREW_INSTALL_CMD, t("toast.labelHomebrew"))}
            />
            <SettingsAction
              label={t("error.missingReleases")}
              hint={RELEASES_URL}
              actionLabel={t("common.copyUrl")}
              onPress={() => void handleCopy(RELEASES_URL, t("toast.labelReleases"))}
            />
            <SettingsAction
              label={t("error.missingCheckAgain")}
              hint={t("error.missingCheckAgainHint")}
              actionLabel={t("common.refresh")}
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
        <SettingsSection title={t("status.pluginSectionTitle", { host: host.label })}>
          <SettingsCard>
            <SettingsAction
              label={
                snapshot?.cliState === "outdated"
                  ? t("error.outdatedTitle", {
                      version: snapshot.version || t("error.outdatedVersionFallback"),
                    })
                  : t("error.configTitle")
              }
              hint={
                snapshot?.cliState === "outdated"
                  ? t("error.outdatedHint")
                  : t("error.configHint", { host: host.label })
              }
              error={snapshot?.error || t("error.unknown")}
              actionLabel={t("common.refresh")}
              disabled={loading}
              onPress={() => void loadSnapshot()}
            />
          </SettingsCard>
        </SettingsSection>
      </ScrollView>
    );
  }

  const statusHeadline = !status.configured
    ? t("status.notConfigured")
    : status.paused
      ? t("status.paused")
      : t("status.ready");

  const statusModelSummary =
    status.models.length === 0
      ? t("status.noModel")
      : status.models_env
        ? t("status.overriddenBy", { chain: status.models.join(" → "), env: status.models_env })
        : status.models.join(" → ");

  const localizedKeyHint = (() => {
    if (!providerInfo) return t("form.keyHintDefault");
    if (providerInfo.key_source === "config") return t("form.keyHintSaved");
    if (providerInfo.key_source.startsWith("env:")) {
      return t("form.keyHintEnv", { env: providerInfo.key_source.slice(4) });
    }
    if (providerInfo.key_source === "default") return t("form.keyHintGateway");
    if (provider === "ollama") return t("form.keyHintOllama");
    if (providerInfo.api_key_envs.length > 0) {
      return t("form.keyHintMissingEnv", { envs: providerInfo.api_key_envs.join(" / ") });
    }
    return t("form.keyHintOptional");
  })();

  const localizedDriftHint = (() => {
    const parts: string[] = [];
    if (status.runtime_status && REFRESHABLE_DRIFT_STATES.has(status.runtime_status)) {
      parts.push(t("status.refreshPartRuntime", { status: status.runtime_status }));
    }
    if (status.herdr_status && REFRESHABLE_DRIFT_STATES.has(status.herdr_status)) {
      parts.push(t("status.refreshPartHerdr", { status: status.herdr_status }));
    }
    if (status.alma_status && REFRESHABLE_DRIFT_STATES.has(status.alma_status)) {
      parts.push(t("status.refreshPartAlma", { status: status.alma_status }));
    }
    if (parts.length > 0) {
      return t("status.refreshDriftHint", { parts: parts.join(", ") });
    }
    return t("status.refreshFallbackHint");
  })();

  const localizedUpdateHint = (() => {
    if (!updateInfo) return t("status.updateHintIdle");
    switch (updateInfo.status) {
      case "up_to_date":
        return t("status.updateHintUpToDate", {
          version: updateInfo.current,
          origin: updateInfo.install_origin,
        });
      case "update_available":
        return updateInfo.can_self_update
          ? t("status.updateHintAvailableSelf", {
              current: updateInfo.current,
              latest: updateInfo.latest,
            })
          : t("status.updateHintAvailableOther", {
              current: updateInfo.current,
              latest: updateInfo.latest,
              origin: updateInfo.install_origin,
            });
      case "dev_build":
        return t("status.updateHintDev", {
          raw: updateInfo.current_raw,
          latest: updateInfo.latest,
        });
      case "ahead":
        return t("status.updateHintAhead", {
          current: updateInfo.current,
          latest: updateInfo.latest,
        });
    }
  })();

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

  const parsedCache24h = parseCache24h(status.cache_24h);
  const cache24h = parsedCache24h
    ? {
        badge: parsedCache24h.badge,
        detail:
          parsedCache24h.preds !== undefined && parsedCache24h.avg !== undefined
            ? t("status.cacheDetail", {
                count: parsedCache24h.preds,
                avg: parsedCache24h.avg.toLocaleString(locale),
              })
            : parsedCache24h.rawDetail || t("status.cacheFallbackDetail"),
      }
    : null;
  const statusToneColor = !status.configured
    ? theme.colors.statusDanger
    : status.paused
      ? theme.colors.statusWarning
      : theme.colors.statusSuccess;
  const cliVersionLabel = status.version
    ? t("status.cliVersion", { version: status.version.replace(/^v/, "") })
    : null;

  return (
    <ScrollView contentContainerStyle={{ padding: contentPadding, gap: 16 }}>
      <SettingsSection
        title={t("status.sectionTitle", { host: host.label })}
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
            label={t("status.activeModel")}
            hint={statusModelSummary}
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
            <SettingsRow label={t("status.cacheTitle")} hint={cache24h.detail}>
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
            label={t("status.enableLabel")}
            hint={
              status.pause_env
                ? t("status.pausedEnvHint", { env: status.pause_env, host: host.label })
                : t("status.enableHint")
            }
            value={status.enabled}
            disabled={busy || Boolean(status.pause_env)}
            onValueChange={(next) => void handleToggle(next)}
          />
          <SettingsAction
            label={t("status.testLabel")}
            hint={probeMessage ?? t("status.testHint")}
            error={probeError}
            actionLabel={busy ? t("common.testing") : t("common.test")}
            disabled={busy || !status.configured}
            onPress={() => void handleProbe()}
          />
          {hasRefreshableDrift(status) ? (
            <SettingsAction
              label={t("status.refreshLabel")}
              hint={refreshMessage ?? localizedDriftHint}
              error={refreshError}
              actionLabel={refreshingIntegrations ? t("common.refreshing") : t("common.refresh")}
              disabled={busy || refreshingIntegrations}
              onPress={() => void handleRefreshIntegrations()}
            />
          ) : null}
          <SettingsAction
            label={t("status.updatesLabel")}
            hint={updateMessage ?? localizedUpdateHint}
            error={updateError}
            actionLabel={checkingUpdate ? t("common.checking") : t("common.check")}
            disabled={busy || checkingUpdate || applyingUpdate}
            onPress={() => void handleCheckUpdate()}
          />
          {updateInfo?.status === "update_available" ? (
            updateInfo.can_self_update ? (
              <SettingsAction
                label={t("status.installLabel", { version: updateInfo.latest })}
                hint={t("status.installHint")}
                actionLabel={applyingUpdate ? t("common.updating") : t("common.update")}
                disabled={busy || applyingUpdate || checkingUpdate}
                onPress={() => void handleApplyUpdate()}
              />
            ) : (
              <SettingsAction
                label={t("status.upgradeCmdLabel")}
                hint={updateInfo.upgrade_command}
                actionLabel={t("common.copy")}
                disabled={busy}
                onPress={() => void handleCopy(updateInfo.upgrade_command, t("toast.labelUpgradeCmd"))}
              />
            )
          ) : null}
        </SettingsCard>
      </SettingsSection>

      <SettingsSection title={t("form.sectionTitle")}>
        <SettingsCard>
          <SettingsSelect
            label={t("form.providerLabel")}
            hint={t("form.providerHint")}
            value={provider}
            options={providerOptions}
            disabled={busy}
            onValueChange={handleProviderChange}
          />
          <StackedTextField
            label={t("form.apiKeyLabel")}
            hint={localizedKeyHint}
            value={apiKey}
            placeholder={preset.needsApiKey ? t("form.apiKeyPlaceholder") : ""}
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
              label={providerInfo?.has_saved_key ? t("form.clearKeyLabel") : t("form.proceedNoKeyLabel")}
              hint={
                providerInfo?.has_saved_key ? t("form.clearKeyHint") : t("form.proceedNoKeyHint")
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
          <View style={{ paddingHorizontal: 16, paddingVertical: 16, gap: 12 }}>
            <View style={{ gap: 4 }}>
              <Text style={{ color: theme.colors.foreground, fontSize: 14 }}>{t("form.modelsLabel")}</Text>
              <Text style={{ color: theme.colors.foregroundMuted, fontSize: 12, lineHeight: 17 }}>
                {status.models_env
                  ? t("form.modelsEnvHint", { env: status.models_env, host: host.label })
                  : fetchingModels
                    ? t("form.modelsLoading")
                    : t("form.modelsHint")}
              </Text>
              {modelsError ? (
                <Text style={{ color: theme.colors.statusDanger, fontSize: 12, lineHeight: 16 }}>
                  {modelsError}
                </Text>
              ) : null}
            </View>
            <View
              style={{
                borderRadius: 10,
                borderWidth: 1,
                borderColor: theme.colors.border,
                backgroundColor: theme.colors.surface0,
                overflow: "hidden",
              }}
            >
              {modelState.models.map((entry, idx) => (
                <View
                  key={`model-slot-${entry}-${idx}`}
                  style={{
                    flexDirection: "row",
                    alignItems: "center",
                    gap: 8,
                    paddingHorizontal: 12,
                    paddingVertical: 10,
                    borderBottomWidth: idx < modelState.models.length - 1 ? 1 : 0,
                    borderColor: theme.colors.border,
                  }}
                >
                  <Pressable
                    accessibilityRole="button"
                    accessibilityLabel={t("form.a11yChangeModel", { role: roleLabel(idx) })}
                    disabled={busy}
                    onPress={() => {
                      setModelSearch("");
                      setModelPickerTarget({ kind: "replace", index: idx });
                    }}
                    style={({ pressed, hovered }) => ({
                      flex: 1,
                      flexDirection: "row",
                      alignItems: "center",
                      gap: 10,
                      paddingVertical: 2,
                      opacity: busy ? 0.55 : pressed || hovered ? 0.75 : 1,
                    })}
                  >
                    <Text
                      style={{
                        color: theme.colors.foregroundMuted,
                        fontSize: 12,
                        width: 14,
                        fontVariant: ["tabular-nums"],
                      }}
                    >
                      {String(idx + 1)}
                    </Text>
                    <Text
                      style={{ color: theme.colors.foreground, fontSize: 14, flexShrink: 1 }}
                      numberOfLines={1}
                    >
                      {entry}
                    </Text>
                    <Text
                      style={{ color: theme.colors.foregroundMuted, fontSize: 12, flexShrink: 0 }}
                    >
                      {idx === 0 ? t("form.rolePrimary") : t("form.roleFallback")}
                    </Text>
                  </Pressable>
                  {modelState.models.length > 1 ? (
                    <View style={{ flexDirection: "row", alignItems: "center", gap: 4 }}>
                      <Pressable
                        accessibilityRole="button"
                        accessibilityLabel={t("form.a11yMoveUp", { model: entry })}
                        disabled={busy || idx === 0}
                        onPress={() => updateModelState(moveUnifiedModel(modelState, idx, -1))}
                        style={({ pressed, hovered }) => ({
                          padding: 4,
                          borderRadius: 6,
                          backgroundColor: pressed || hovered ? theme.colors.surface2 : "transparent",
                          opacity: busy || idx === 0 ? 0.35 : 1,
                        })}
                      >
                        <Icon name="ChevronUp" size={14} color={theme.colors.foregroundMuted} />
                      </Pressable>
                      <Pressable
                        accessibilityRole="button"
                        accessibilityLabel={t("form.a11yMoveDown", { model: entry })}
                        disabled={busy || idx === modelState.models.length - 1}
                        onPress={() => updateModelState(moveUnifiedModel(modelState, idx, 1))}
                        style={({ pressed, hovered }) => ({
                          padding: 4,
                          borderRadius: 6,
                          backgroundColor: pressed || hovered ? theme.colors.surface2 : "transparent",
                          opacity: busy || idx === modelState.models.length - 1 ? 0.35 : 1,
                        })}
                      >
                        <Icon name="ChevronDown" size={14} color={theme.colors.foregroundMuted} />
                      </Pressable>
                      <Pressable
                        accessibilityRole="button"
                        accessibilityLabel={t("form.a11yRemove", { model: entry })}
                        disabled={busy}
                        onPress={() => updateModelState(removeUnifiedModel(modelState, idx))}
                        style={({ pressed, hovered }) => ({
                          padding: 4,
                          borderRadius: 6,
                          backgroundColor: pressed || hovered ? theme.colors.surface2 : "transparent",
                          opacity: busy ? 0.35 : 1,
                        })}
                      >
                        <Icon name="X" size={14} color={theme.colors.foregroundMuted} />
                      </Pressable>
                    </View>
                  ) : null}
                </View>
              ))}
              <Pressable
                accessibilityRole="button"
                accessibilityLabel={t("form.a11yAddFallback")}
                disabled={busy}
                onPress={() => {
                  setModelSearch("");
                  setModelPickerTarget({ kind: "add" });
                }}
                style={({ pressed, hovered }) => ({
                  flexDirection: "row",
                  alignItems: "center",
                  gap: 8,
                  paddingHorizontal: 12,
                  paddingVertical: 10,
                  borderTopWidth: modelState.models.length > 0 ? 1 : 0,
                  borderColor: theme.colors.border,
                  backgroundColor: pressed || hovered ? theme.colors.surface2 : "transparent",
                  opacity: busy ? 0.55 : 1,
                })}
              >
                <Icon name="Plus" size={14} color={theme.colors.accent} />
                <Text style={{ color: theme.colors.accent, fontSize: 13, fontWeight: "500" }}>
                  {modelState.models.length === 0 ? t("form.selectModel") : t("form.addFallback")}
                </Text>
              </Pressable>
            </View>
          </View>
          <SettingsSwitch
            label={t("form.skipReasoningLabel")}
            hint={
              modelState.reasoningMode === "mixed"
                ? t("form.skipReasoningMixedHint")
                : t("form.skipReasoningHint")
            }
            value={modelState.reasoningMode === "off"}
            disabled={busy}
            onValueChange={(next) => updateModelState(setUnifiedReasoningOff(modelState, next))}
          />
          {fetchedModels.length === 0 && !fetchingModels ? (
            <SettingsAction
              label={t("form.fetchModelsLabel")}
              hint={t("form.fetchModelsHint")}
              actionLabel={t("common.fetch")}
              disabled={busy}
              onPress={() => void handleFetchModels()}
            />
          ) : null}
          <StackedTextField
            label={t("form.baseUrlLabel")}
            hint={
              provider === "custom"
                ? t("form.baseUrlHintCustom")
                : displayedDefaultUrl
                  ? t("form.baseUrlHintOverride")
                  : t("form.baseUrlHintOptional")
            }
            error={hasMalformedSavedUrl ? t("form.baseUrlInvalid") : null}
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
              label={t("form.resetBaseUrlLabel")}
              hint={t("form.resetBaseUrlHint", { url: providerInfo.default_base_url })}
              actionLabel={t("common.reset")}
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
              label={t("form.protocolLabel")}
              hint={t("form.protocolHint")}
              value={protocol}
              options={protocolOptions}
              disabled={busy}
              onValueChange={(next) => {
                if (isProtocolId(next)) setProtocol(next);
              }}
            />
          ) : null}
          {provider === "custom" ? (
            <SettingsSwitch
              label={t("form.dualAuthLabel")}
              hint={t("form.dualAuthHint")}
              value={dualAuth}
              disabled={busy}
              onValueChange={setDualAuth}
            />
          ) : null}
          <SettingsAction
            label={t("form.saveLabel")}
            hint={saveMessage ?? t("form.saveHint")}
            error={saveError}
            actionLabel={busy ? t("common.saving") : t("common.save")}
            disabled={busy}
            onPress={() => void handleSave(false)}
          />
          {showSaveWithoutTest ? (
            <SettingsAction
              label={t("form.saveAnywayLabel")}
              hint={t("form.saveAnywayHint")}
              actionLabel={t("common.saveAnyway")}
              disabled={busy}
              onPress={() => void handleSave(true)}
            />
          ) : null}
        </SettingsCard>
      </SettingsSection>

      <SettingsSection title={t("native.sectionTitle", { host: host.label })}>
        <SettingsCard>
          <SettingsSelect
            label={t("native.claudeLabel")}
            hint={t("native.claudeHint")}
            value={currentClaudePolicy}
            options={claudePolicyOptions}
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
          modelPickerTarget?.kind === "replace"
            ? modelPickerTarget.index === 0
              ? t("form.modalPrimaryTitle")
              : t("form.modalFallbackTitle", { index: modelPickerTarget.index })
            : modelState.models.length === 0
              ? t("form.modalPrimaryTitle")
              : t("form.modalFallbackTitle", { index: modelState.models.length })
        }
        query={modelSearch}
        onChangeQuery={setModelSearch}
        choices={modelChoices}
        currentModels={modelState.models}
        targetIndex={modelPickerTarget?.kind === "replace" ? modelPickerTarget.index : null}
        theme={theme}
        onSelectModel={(picked) => {
          if (modelPickerTarget?.kind === "replace") {
            updateModelState(replaceUnifiedModel(modelState, modelPickerTarget.index, picked));
          } else {
            updateModelState(appendUnifiedModel(modelState, picked));
          }
          setModelPickerTarget(null);
        }}
      />
    </ScrollView>
  );
}
