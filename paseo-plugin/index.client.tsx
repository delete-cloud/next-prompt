import type { PluginButtonRegistration, PluginClientContext } from "@getpaseo/plugin/client";
import { NextPromptSettingsScreen } from "./client/settings";
import { suggestionAccepted, suggestionFeed, type Suggestion } from "./shared/suggestions";

const MAX_ACCEPTED = 500;

export default function contribute(client: PluginClientContext) {
  const pills = new Map<string, { id: string; registration: PluginButtonRegistration }>();
  const accepted = new Set<string>(); // reported once per suggestion, however often it is pressed

  const markAccepted = (id: string) => {
    accepted.add(id);
    while (accepted.size > MAX_ACCEPTED) {
      const oldest = accepted.values().next().value;
      if (oldest === undefined) break;
      accepted.delete(oldest);
    }
  };

  // The core's `clear`.
  const clear = (agentId: string) => {
    const existing = pills.get(agentId);
    if (!existing) return;
    existing.registration.remove();
    pills.delete(agentId);
    accepted.delete(existing.id);
  };

  // The core's `suggestion`: a button above that agent's composer, with the suggestion as its label.
  const show = ({ agentId, workspaceId, text, id }: Suggestion) => {
    if (!workspaceId) return clear(agentId);
    if (pills.get(agentId)?.id === id) return;
    clear(agentId);
    const registration = client.addComposerPill({
      id: "next-prompt",
      workspaceId,
      agentId,
      button: {
        title: `Next prompt: ${text}`,
        icon: "CornerDownLeft",
        label: text,
        behavior: {
          kind: "action",
          async onPress() {
            const [composer] = client.composers({ agentId });
            if (!composer) throw new Error("This agent's composer is not available.");
            // An empty box (or one that already holds the suggestion) gets the suggestion;
            // text the user typed is kept and the suggestion goes in at the cursor.
            const typed = composer.prompt.trim();
            if (!typed || typed === text.trim()) composer.setPrompt(text);
            else composer.insertText(text);
            // The button stays until the core clears it, so it can be used again.
            if (!accepted.has(id)) {
              markAccepted(id);
              void client.rpc(suggestionAccepted, { id }).catch(() => {});
            }
            await composer.focus();
          },
        },
      },
    });
    pills.set(agentId, { id, registration });
  };

  const removeSettings = client.addSettingsScreen({
    id: "next-prompt-settings",
    title: "Next prompt",
    icon: "Sparkles",
    Component: NextPromptSettingsScreen,
  });

  const stop = client.subscribe(suggestionFeed, {}, (event) => {
    if (event.type === "snapshot") {
      const keep = new Set(event.items.map((item) => item.agentId));
      for (const agentId of [...pills.keys()]) if (!keep.has(agentId)) clear(agentId);
      for (const item of event.items) show(item);
    } else if (event.type === "show") {
      show(event.item);
    } else {
      clear(event.agentId);
    }
  });

  return () => {
    stop();
    removeSettings();
    for (const agentId of [...pills.keys()]) clear(agentId);
    accepted.clear();
  };
}
