import type { PluginServerContext } from "@getpaseo/plugin/server";
import {
  getSettings,
  handleSettingsApplyUpdate,
  handleSettingsCheckUpdate,
  handleSettingsRefreshIntegrations,
  listProviderModels,
  probeCurrentModel,
  saveSettings,
  setNativeClaudePolicy,
  toggleEnabled,
} from "./server/settings";
import { accepted, readTurns, turnEnded, turnStarted } from "./server/turn";
import {
  settingsApplyUpdate,
  settingsCheckUpdate,
  settingsGet,
  settingsListModels,
  settingsNativeClaude,
  settingsProbe,
  settingsRefreshIntegrations,
  settingsSave,
  settingsToggle,
} from "./shared/settings";
import { suggestionAccepted, suggestionFeed, type Suggestion } from "./shared/suggestions";

type FeedEvent = { type: "show"; item: Suggestion } | { type: "clear"; agentId: string };

/**
 * Paseo's adapter for next-prompt. As a source it reports each agent's turn starting and ending to the
 * core; as an app it shows what the core answers. The suggestion itself is the core's business.
 */
export default function contribute(server: PluginServerContext) {
  const current = new Map<string, Suggestion>();
  const generation = new Map<string, number>();
  let nextGen = 0;
  const bumpGeneration = (agentId: string) => {
    const token = ++nextGen;
    generation.set(agentId, token);
    return token;
  };
  const startedAt = new Map<string, number>();
  const inFlight = new Map<string, AbortController>();
  const listeners = new Set<(event: FeedEvent) => void>();

  // core -> app: its two messages, as this plugin's feed.
  const show = (item: Suggestion) => {
    current.set(item.agentId, item);
    for (const push of listeners) push({ type: "show", item });
  };
  const clear = (agentId: string) => {
    if (!current.delete(agentId)) return;
    for (const push of listeners) push({ type: "clear", agentId });
  };

  server.handle(suggestionFeed, (_input, { push, signal }) => {
    if (signal.aborted) return;
    const send = (event: FeedEvent) => void push(event).catch(() => {});
    listeners.add(send);
    signal.addEventListener("abort", () => listeners.delete(send), { once: true });
    void push({ type: "snapshot", items: [...current.values()] }).catch(() => {});
  });

  // app -> core
  server.handle(suggestionAccepted, async ({ id }) => {
    accepted(id);
    return { ok: true };
  });

  // Settings screen RPCs (all credentials stay on the daemon host; raw API keys are never returned)
  server.handle(settingsGet, async () => getSettings());
  server.handle(settingsToggle, async (input) => toggleEnabled(input));
  server.handle(settingsSave, async (input) => saveSettings(input));
  server.handle(settingsProbe, async (input) => probeCurrentModel(input));
  server.handle(settingsNativeClaude, async (input) => setNativeClaudePolicy(input));
  server.handle(settingsListModels, async (input) => listProviderModels(input));
  server.handle(settingsCheckUpdate, async () => handleSettingsCheckUpdate());
  server.handle(settingsApplyUpdate, async () => handleSettingsApplyUpdate());
  server.handle(settingsRefreshIntegrations, async () => handleSettingsRefreshIntegrations());

  // Agents Paseo starts would also run next-prompt's own CLI hooks; this plugin reports their turns.
  server.addHook("agent.open.before", async ({ request }) => ({
    ...request,
    env: { ...request.env, NEXT_PROMPT_SHIM: "1" },
  }));

  const turnOf = (agent: { id: string; cwd: string; provider: string }) => ({
    source: agent.provider.split("/")[0] || "paseo",
    sid: agent.id,
    cwd: agent.cwd,
    host: { host: "paseo", provider: agent.provider },
  });

  // source -> core: turn_started. Paseo does not say what was sent; that comes with the turn's end.
  server.addHook("agent.turn.before", async ({ agent }) => {
    const now = Date.now() / 1000;
    inFlight.get(agent.id)?.abort();
    inFlight.delete(agent.id);
    bumpGeneration(agent.id);
    startedAt.set(agent.id, now);
    clear(agent.id); // the core's answer to turn_started is always `clear`
    if (!agent.background) turnStarted({ ...turnOf(agent), ts: now });
  });

  // source -> core: turn_ended, however the turn stopped. The core decides what that deserves.
  server.addHook("agent.turn.after", async (event, { paseo }) => {
    const { agent, outcome } = event;
    if (agent.background) return;
    let gen = generation.get(agent.id);
    if (gen === undefined) {
      gen = bumpGeneration(agent.id);
    }
    const page = await paseo.agents
      .ref(agent.id)
      .timeline.refetch({ direction: "tail", limit: 4, wholeTurns: true });
    if (generation.get(agent.id) !== gen) return;
    const turn = readTurns(page.entries as never, event.turnId);
    if (!turn) return; // a newer turn replaced this one; its own start and end are what count
    inFlight.get(agent.id)?.abort();
    const controller = new AbortController();
    inFlight.set(agent.id, controller);
    let message;
    try {
      message = await turnEnded(
        {
          ...turnOf(agent),
          outcome: outcome.kind === "completed" ? "completed" : outcome.kind === "canceled" ? "cancelled" : "failed",
          reason: outcome.kind === "completed" ? "end_turn" : outcome.kind === "canceled" ? outcome.reason : outcome.error.message,
          assistant: turn.reply,
          prompt: turn.prompt,
          history: turn.history,
          started_at: startedAt.get(agent.id),
        },
        20000,
        controller.signal,
      );
    } catch (error) {
      if (controller.signal.aborted) return;
      throw error;
    } finally {
      if (inFlight.get(agent.id) === controller) inFlight.delete(agent.id);
    }
    if (controller.signal.aborted || generation.get(agent.id) !== gen) return; // the user already sent something else or the agent closed
    if (message.type === "suggestion") {
      console.log(`suggestion for ${agent.id} in ${message.ms ?? "?"}ms via ${message.model_id ?? "?"}`);
      show({ agentId: agent.id, workspaceId: agent.workspaceId, text: message.text, id: message.id });
    } else {
      clear(agent.id);
    }
  });

  const cleanupAgent = async ({ agent }: { agent: { id: string } }) => {
    inFlight.get(agent.id)?.abort();
    inFlight.delete(agent.id);
    clear(agent.id);
    generation.delete(agent.id);
    startedAt.delete(agent.id);
  };
  server.addHook("agent.close.after", cleanupAgent);
  server.addHook("agent.archive.after", cleanupAgent);

  return () => {
    for (const controller of inFlight.values()) controller.abort();
    inFlight.clear();
    current.clear();
    generation.clear();
    startedAt.clear();
    listeners.clear();
  };
}
