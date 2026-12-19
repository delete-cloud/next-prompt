import {
  CLAUDE_POLICY_OPTIONS,
  INVALID_URL_SENTINEL,
  PROTOCOL_OPTIONS,
  PROVIDER_PRESETS,
  buildSaveRequest,
  describeIntegrationDrift,
  describeKeyHint,
  describeKeySource,
  describeStatusHint,
  describeUpdateApplyResult,
  describeUpdateCheck,
  hasOriginChange,
  hasRefreshableDrift,
  initialFormForProvider,
  presetFor,
  providerInfo,
  readSessionToken,
  reconcileClearApiKey,
  reconcileClearApiKeyOnRefresh,
  reconcileUpdateCheckWithStatus,
  selectableModelChoices,
  stripProviderPrefix,
} from "./logic.js";

const TOKEN_KEY = "next-prompt-ui-token";
const HEARTBEAT_MS = 20000;
const $ = (id) => document.getElementById(id);

const token = readSessionToken(location.hash, sessionStorage.getItem(TOKEN_KEY));
if (token) sessionStorage.setItem(TOKEN_KEY, token);
// Drop the token from the address bar and history; this tab keeps it in sessionStorage.
if (location.hash) history.replaceState(null, "", location.pathname);
// Opening a fresh `next-prompt ui` URL in this tab only changes the fragment, which does not reload.
window.addEventListener("hashchange", () => {
  const next = readSessionToken(location.hash, "");
  if (next && next !== token) {
    sessionStorage.setItem(TOKEN_KEY, next);
    location.reload();
  }
});

const state = {
  status: null,
  provider: "deepseek",
  pinnedBaseUrl: "",
  busy: false,
  providerGen: 0,
  stopped: false,
  updateCheck: null,
  updateMessage: "",
  updateTone: "info",
  forceShowUpgradeCmd: false,
};

class ServerGone extends Error {}

async function api(path, body = {}, keepalive = false) {
  let res;
  try {
    res = await fetch(`/api/${path}`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Next-Prompt-Token": token },
      body: JSON.stringify(body),
      keepalive,
    });
  } catch {
    throw new ServerGone("The settings server is no longer running. Run `next-prompt ui` again.");
  }
  const data = await res.json().catch(() => ({}));
  if (res.status === 401) {
    throw new ServerGone("This page belongs to an earlier `next-prompt ui` session. Open the URL it printed most recently.");
  }
  if (!res.ok) throw new Error(data.error || `Request failed (${res.status})`);
  return data;
}

function banner(message, isError = true) {
  const el = $("banner");
  el.textContent = message;
  el.className = isError ? "banner error" : "banner";
  el.hidden = !message;
}

function output(text, ok) {
  const el = $("output");
  el.textContent = text;
  el.className = `output ${ok ? "ok" : "err"}`;
  el.hidden = !text;
}

function handleError(error) {
  if (error instanceof ServerGone) {
    state.stopped = true;
    banner(error.message);
    setBusy(true);
    $("enabled").disabled = true;
    return;
  }
  output(error instanceof Error ? error.message : String(error), false);
}

function setBusy(busy) {
  state.busy = busy;
  for (const el of document.querySelectorAll(
    "#form input, #form select, #form button, #claude-policy, #provider-list button, .update-controls button",
  )) {
    el.disabled = busy || state.stopped;
  }
  if (!busy && !state.stopped) syncVisibility();
}

function fillSelect(select, options, value) {
  select.replaceChildren(
    ...options.map((opt) => {
      const o = document.createElement("option");
      o.value = opt.value;
      o.textContent = opt.label;
      return o;
    }),
  );
  select.value = value;
}

function currentInfo() {
  return providerInfo(state.status, state.provider);
}

function displayedDefaultUrl() {
  const info = currentInfo();
  if (state.pinnedBaseUrl && state.pinnedBaseUrl !== INVALID_URL_SENTINEL) return state.pinnedBaseUrl;
  if (info?.default_base_url && info.default_base_url !== INVALID_URL_SENTINEL) return info.default_base_url;
  return "";
}

function syncVisibility() {
  const info = currentInfo();
  const custom = state.provider === "custom";
  const defUrl = displayedDefaultUrl();
  const typed = $("base-url").value;
  $("dual-auth-row").hidden = !custom;
  $("clear-key-row").hidden = !(info?.has_saved_key || hasOriginChange(typed, defUrl));
  $("key-hint").textContent = describeKeyHint(info, state.provider);
  $("base-url").placeholder = defUrl || "https://api.example.com/v1";
  $("base-url-hint").textContent = custom
    ? "Required. Full API base URL, for example https://api.example.com/v1."
    : defUrl
      ? `Optional override. Leave blank to use ${defUrl}.`
      : "Optional custom endpoint base URL.";
  if (info?.saved_base_url === INVALID_URL_SENTINEL && !typed) {
    $("base-url-hint").textContent = "Saved Base URL in config.json is invalid; enter a valid http(s) URL or save to reset.";
  }
}

function renderProviders() {
  const list = $("provider-list");
  const active = state.status?.active_provider ?? "";
  list.replaceChildren(
    ...PROVIDER_PRESETS.map((preset) => {
      const info = providerInfo(state.status, preset.id);
      const li = document.createElement("li");
      const btn = document.createElement("button");
      btn.type = "button";
      btn.setAttribute("aria-current", String(preset.id === state.provider));
      const name = document.createElement("span");
      name.className = "name";
      name.textContent = preset.label;
      if (preset.id === active) {
        const badge = document.createElement("span");
        badge.className = "badge";
        badge.textContent = "active";
        name.append(badge);
      }
      const meta = document.createElement("span");
      meta.className = "meta";
      const url = info?.effective_base_url && info.effective_base_url !== INVALID_URL_SENTINEL ? info.effective_base_url : "";
      meta.textContent = [describeKeySource(info), url].filter(Boolean).join(" · ");
      btn.append(name, meta);
      btn.addEventListener("click", () => selectProvider(preset.id));
      li.append(btn);
      return li;
    }),
  );
}

function renderStatus() {
  const status = state.status;
  if (!status) return;
  $("version").textContent = status.version ? `v${status.version.replace(/^v/, "")}` : "";
  $("status-hint").textContent = describeStatusHint(status);
  $("status-error").textContent = status.config_error || "";
  $("status-error").hidden = !status.config_error;
  $("data-dir").textContent = `Data directory: ${status.data_dir}`;
  const enabled = $("enabled");
  enabled.checked = status.enabled;
  enabled.disabled = state.stopped || (!status.enabled && Boolean(status.pause_env));
  $("enabled-label").textContent = status.enabled
    ? "Enabled"
    : status.pause_env
      ? `Paused by ${status.pause_env}`
      : "Paused";
  $("claude-policy").value = status.native_claude || "default";
  renderUpdates();
  renderProviders();
}

function setUpdateMessage(message, tone = "info") {
  state.updateMessage = message;
  state.updateTone = tone;
  renderUpdates();
}

function renderUpdates() {
  const status = state.status;
  const drift = hasRefreshableDrift(status) || hasRefreshableDrift(state.updateCheck);
  $("refresh-integrations").hidden = !drift;

  let message = state.updateMessage;
  let tone = state.updateTone;
  let canSelfUpdate = false;
  let showCopyCommand = false;
  let showCommandText = false;
  let upgradeCommand = "";

  if (state.updateCheck) {
    const view = describeUpdateCheck(state.updateCheck);
    if (!message) {
      message = view.message;
      tone = view.tone;
    }
    canSelfUpdate = view.canSelfUpdate;
    showCopyCommand = view.showCopyCommand;
    showCommandText = view.showCommandText;
    upgradeCommand = view.upgradeCommand;
  } else if (!message && drift) {
    message = describeIntegrationDrift(status);
    tone = "info";
  }

  $("apply-update").hidden = !canSelfUpdate;
  $("copy-upgrade-cmd").hidden = !showCopyCommand;
  $("upgrade-cmd").textContent = upgradeCommand;
  $("upgrade-cmd-wrap").hidden = !(showCommandText || (state.forceShowUpgradeCmd && Boolean(upgradeCommand)));

  const el = $("update-status");
  el.textContent = message;
  el.className = tone === "ok" ? "small update-status-ok" : tone === "err" ? "small update-status-err" : "small muted";
  el.hidden = !message;
}

function loadForm(provider) {
  const form = initialFormForProvider(provider, state.status);
  state.provider = provider;
  state.pinnedBaseUrl = form.pinnedBaseUrl;
  $("editor-title").textContent = presetFor(provider).label;
  $("model").value = form.model;
  $("base-url").value = form.baseUrl;
  $("protocol").value = form.protocol;
  $("dual-auth").checked = form.dualAuth;
  $("api-key").value = "";
  $("clear-key").checked = false;
  $("model-picker").hidden = true;
  syncVisibility();
}

function selectProvider(provider) {
  if (state.busy) return;
  state.providerGen += 1;
  output("", true);
  loadForm(provider);
  renderProviders();
}

function reconcileUpdateState(status) {
  if (!state.updateCheck || !status) return;
  const prevStatus = state.updateCheck.status;
  state.updateCheck = reconcileUpdateCheckWithStatus(state.updateCheck, status);
  if (state.updateCheck?.status !== prevStatus) {
    state.updateMessage = "";
    state.updateTone = "info";
  }
  if (state.updateCheck?.status !== "update_available") {
    state.forceShowUpgradeCmd = false;
  }
}

// Apply a refreshed snapshot without discarding the user's draft, re-pinning the endpoint if it moved.
function applySnapshot(settings) {
  if (settings.state !== "ready" || !settings.status) {
    banner(settings.error || "Could not read next-prompt status.");
    return;
  }
  banner("");
  const prevHasSavedKey = Boolean(currentInfo()?.has_saved_key);
  state.status = settings.status;
  reconcileUpdateState(settings.status);
  const nextInfo = currentInfo();
  const nextEndpoint =
    state.provider === "custom"
      ? nextInfo?.saved_base_url && nextInfo.saved_base_url !== INVALID_URL_SENTINEL
        ? nextInfo.saved_base_url
        : ""
      : nextInfo?.effective_base_url || nextInfo?.default_base_url || "";
  if (hasOriginChange(nextEndpoint, state.pinnedBaseUrl)) {
    state.pinnedBaseUrl = nextEndpoint;
    if ($("api-key").value.trim()) {
      $("api-key").value = "";
      output("Provider endpoint changed; cleared the unsaved API key draft.", false);
    }
  }
  $("clear-key").checked = reconcileClearApiKeyOnRefresh(
    $("clear-key").checked,
    prevHasSavedKey,
    Boolean(nextInfo?.has_saved_key),
    $("base-url").value,
    state.pinnedBaseUrl,
  );
  renderStatus();
  syncVisibility();
}

async function refresh() {
  applySnapshot(await api("settings"));
}

async function save(skipProbe) {
  if (state.busy) return;
  const built = buildSaveRequest({
    provider: state.provider,
    status: state.status,
    model: $("model").value,
    baseUrl: $("base-url").value,
    pinnedBaseUrl: state.pinnedBaseUrl,
    protocol: $("protocol").value,
    apiKey: $("api-key").value,
    clearApiKey: $("clear-key").checked,
    dualAuth: $("dual-auth").checked,
    skipProbe,
  });
  if (!built.ok) {
    output(built.error, false);
    return;
  }
  setBusy(true);
  output(skipProbe ? "Saving…" : "Saving and testing the model…", true);
  try {
    const res = await api("save", built.payload);
    if (res.ok) {
      state.status = res.settings.status ?? state.status;
      reconcileUpdateState(state.status);
      renderStatus();
      loadForm(state.provider);
      output(res.message, true);
    } else {
      applySnapshot(res.settings);
      output(res.message, false);
    }
  } catch (error) {
    handleError(error);
  } finally {
    setBusy(false);
  }
}

async function probe() {
  if (state.busy) return;
  setBusy(true);
  output("Running a test prediction with the active model…", true);
  try {
    const res = await api("probe", {});
    output(res.output, res.ok);
  } catch (error) {
    handleError(error);
  } finally {
    setBusy(false);
  }
}

async function fetchModels() {
  if (state.busy) return;
  const gen = ++state.providerGen;
  const provider = state.provider;
  const btn = $("fetch-models");
  btn.disabled = true;
  btn.textContent = "Fetching…";
  try {
    const res = await api("models", { provider });
    if (gen !== state.providerGen) return;
    if (!res.ok) {
      output(res.error, false);
      return;
    }
    const choices = selectableModelChoices(res.models);
    const picker = $("model-picker");
    fillSelect(
      picker,
      [
        { value: "", label: choices.length ? `Pick one of ${choices.length} models…` : "No models returned" },
        ...choices.map((m) => {
          // Same form as the model field: this provider's prefix is implied, setup re-qualifies it.
          const id = stripProviderPrefix([m.id], provider);
          return { value: id, label: m.display_name && m.display_name !== id ? `${id} — ${m.display_name}` : id };
        }),
      ],
      "",
    );
    picker.hidden = false;
  } catch (error) {
    handleError(error);
  } finally {
    btn.textContent = "Fetch models";
    if (!state.busy && !state.stopped) btn.disabled = false;
  }
}

async function mutate(path, body) {
  if (state.busy) return;
  setBusy(true);
  try {
    const res = await api(path, body);
    applySnapshot(res.settings);
    output(res.message, res.ok);
  } catch (error) {
    handleError(error);
  } finally {
    setBusy(false);
  }
}

async function checkUpdates() {
  if (state.busy || state.stopped) return;
  setBusy(true);
  state.updateCheck = null;
  state.forceShowUpgradeCmd = false;
  setUpdateMessage("Checking for updates…", "info");
  try {
    const res = await api("update/check", {});
    if (!res.ok) {
      setUpdateMessage(res.error || "Update check failed.", "err");
      return;
    }
    state.updateCheck = res.update;
    const view = describeUpdateCheck(res.update);
    setUpdateMessage(view.message, view.tone);
  } catch (error) {
    if (error instanceof ServerGone) {
      handleError(error);
    } else {
      setUpdateMessage(error instanceof Error ? error.message : String(error), "err");
    }
  } finally {
    setBusy(false);
  }
}

async function applyUpdate() {
  if (state.busy || state.stopped) return;
  setBusy(true);
  setUpdateMessage("Downloading and applying update…", "info");
  try {
    const res = await api("update/apply", {});
    if (res.settings) applySnapshot(res.settings);
    if (!res.ok) {
      setUpdateMessage(res.error || "Update failed.", "err");
      return;
    }
    state.updateCheck = null;
    state.forceShowUpgradeCmd = false;
    setUpdateMessage(describeUpdateApplyResult(res.result), "ok");
    if (res.result?.refresh_output) {
      output(res.result.refresh_output, true);
    }
  } catch (error) {
    if (error instanceof ServerGone) {
      handleError(error);
    } else {
      setUpdateMessage(error instanceof Error ? error.message : String(error), "err");
    }
  } finally {
    setBusy(false);
  }
}

async function refreshIntegrations() {
  if (state.busy || state.stopped) return;
  setBusy(true);
  setUpdateMessage("Refreshing integrations…", "info");
  try {
    const res = await api("refresh", {});
    if (res.ok && state.updateCheck) {
      state.updateCheck = { ...state.updateCheck, runtime_status: "", herdr_status: "" };
    }
    if (res.settings) applySnapshot(res.settings);
    if (!res.ok) {
      setUpdateMessage(res.error || "Failed to refresh integrations.", "err");
      return;
    }
    setUpdateMessage(res.output || "Integrations refreshed.", "ok");
  } catch (error) {
    if (error instanceof ServerGone) {
      handleError(error);
    } else {
      setUpdateMessage(error instanceof Error ? error.message : String(error), "err");
    }
  } finally {
    setBusy(false);
  }
}

async function copyUpgradeCommand() {
  const cmd = state.updateCheck ? describeUpdateCheck(state.updateCheck).upgradeCommand : "";
  if (!cmd) return;
  const btn = $("copy-upgrade-cmd");
  try {
    await navigator.clipboard.writeText(cmd);
    btn.textContent = "Copied";
    setTimeout(() => {
      btn.textContent = "Copy command";
    }, 1800);
  } catch {
    state.forceShowUpgradeCmd = true;
    setUpdateMessage("Clipboard unavailable; copy the command shown below.", "info");
  }
}

function wire() {
  fillSelect($("protocol"), PROTOCOL_OPTIONS, "chat");
  fillSelect($("claude-policy"), CLAUDE_POLICY_OPTIONS, "default");
  $("form").addEventListener("submit", (event) => {
    event.preventDefault();
    save(false);
  });
  $("save-no-probe").addEventListener("click", () => save(true));
  $("probe").addEventListener("click", probe);
  $("fetch-models").addEventListener("click", fetchModels);
  $("model-picker").addEventListener("change", (event) => {
    if (event.target.value) $("model").value = event.target.value;
  });
  $("base-url").addEventListener("input", () => {
    $("clear-key").checked = reconcileClearApiKey(
      $("clear-key").checked,
      Boolean(currentInfo()?.has_saved_key),
      $("base-url").value,
      displayedDefaultUrl(),
    );
    syncVisibility();
  });
  $("api-key").addEventListener("input", () => {
    if ($("api-key").value.trim()) $("clear-key").checked = false;
  });
  $("clear-key").addEventListener("change", () => {
    if ($("clear-key").checked) $("api-key").value = "";
  });
  $("enabled").addEventListener("change", (event) => mutate("toggle", { enabled: event.target.checked }));
  $("claude-policy").addEventListener("change", (event) => mutate("native-claude", { policy: event.target.value }));
  $("check-updates").addEventListener("click", checkUpdates);
  $("apply-update").addEventListener("click", applyUpdate);
  $("refresh-integrations").addEventListener("click", refreshIntegrations);
  $("copy-upgrade-cmd").addEventListener("click", copyUpgradeCommand);

  setInterval(() => {
    if (!state.stopped) api("heartbeat").catch(handleError);
  }, HEARTBEAT_MS);
  window.addEventListener("pagehide", () => {
    if (!state.stopped) api("bye", {}, true).catch(() => {});
  });
}

async function main() {
  if (!token) {
    banner("Open the full URL printed by `next-prompt ui` (it carries a one-time session token).");
    return;
  }
  wire();
  try {
    await refresh();
    if (!state.status) return;
    const active = state.status.active_provider;
    loadForm(PROVIDER_PRESETS.some((p) => p.id === active) ? active : "deepseek");
    renderProviders();
    $("app").hidden = false;
  } catch (error) {
    if (error instanceof ServerGone) handleError(error);
    else banner(error instanceof Error ? error.message : String(error));
  }
}

main();
