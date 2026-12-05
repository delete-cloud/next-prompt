import { defineRpc, defineSubscription } from "@getpaseo/plugin";
import { z } from "zod";

/** The core's `suggestion` message, addressed to one agent's composer. */
export const SuggestionSchema = z.object({
  agentId: z.string(),
  workspaceId: z.string().nullable(),
  text: z.string(),
  /** The core's id for this suggestion; all it needs to hear back in `accepted`. */
  id: z.string(),
});
export type Suggestion = z.infer<typeof SuggestionSchema>;

/**
 * Every agent's current suggestion: a snapshot when the client subscribes, then the core's two
 * messages as they arrive, `show` (its `suggestion`) and `clear`.
 */
export const suggestionFeed = defineSubscription({
  name: "next-prompt.feed",
  input: z.object({}),
  event: z.discriminatedUnion("type", [
    z.object({ type: z.literal("snapshot"), items: z.array(SuggestionSchema) }),
    z.object({ type: z.literal("show"), item: SuggestionSchema }),
    z.object({ type: z.literal("clear"), agentId: z.string() }),
  ]),
});

/** The user took a suggestion into the input box: passed on to the core as `accepted`. */
export const suggestionAccepted = defineRpc({
  name: "next-prompt.accepted",
  input: z.object({ id: z.string() }),
  output: z.object({ ok: z.boolean() }),
});
