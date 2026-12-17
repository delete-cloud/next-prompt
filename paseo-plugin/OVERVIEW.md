# Next prompt

Suggests the next message you are likely to send to an agent. When a turn ends, a button above that agent's composer shows the suggestion. Press it to put the text in the composer, edit it if you want, and send it yourself. Nothing is ever sent for you.

## How it works

When a turn completes, the daemon side reads that turn and the three before it from the agent's timeline and hands them to the next-prompt predictor on the same machine, which asks a small, fast model for one short line in your own style. The suggestion stays until the next turn starts, so you can put it back after deleting it. Canceled and failed turns, and background agents, get no suggestion. Closing or archiving an agent (`agent.close.after` / `agent.archive.after`) aborts any in-flight predictor subprocess and cleans up active state for that agent.

Paseo does not show Claude Code's own suggestions, so the plugin suggests for every provider, Claude included. next-prompt's native policy can change that per provider: `next-prompt native claude respect` makes the plugin show nothing for Claude turns (and write nothing), `shadow` predicts silently for evaluation only, and `override` (the default for host integrations) shows next-prompt's suggestion. A host that reports `native_suggestions: true` for a turn is respected unless the user configured otherwise.

## Setup

Requires the next-prompt CLI, resolved in this exact order:

1. `NEXT_PROMPT_BIN` if set.
2. `NEXT_PROMPT_SCRIPT` (or legacy `NP_SHADOW_SCRIPT`), with an optional `NEXT_PROMPT_PYTHON` (or `NP_SHADOW_PYTHON`), to run an explicit script for tests or legacy setups. Setting `NEXT_PROMPT_PYTHON` without `NEXT_PROMPT_SCRIPT` throws an error.
3. `next-prompt` (`next-prompt.exe` on Windows, using `;`-separated `PATH`/`Path`) on the daemon's `PATH`.
4. Standard install locations for the daemon's platform:
   - macOS and Linux: `/opt/homebrew/bin/next-prompt`, `/usr/local/bin/next-prompt`, `~/.local/bin/next-prompt`, and `~/go/bin/next-prompt`.
   - Windows: `%USERPROFILE%\.local\bin\next-prompt.exe`, `%USERPROFILE%\go\bin\next-prompt.exe`, `%USERPROFILE%\scoop\shims\next-prompt.exe`, and `%LOCALAPPDATA%\next-prompt\next-prompt.exe`.

If none is executable (on Windows, if none is a regular file), the plugin reports `next-prompt binary not found` in the daemon log and shows a setup card in **Settings > Plugins > Next prompt** with install instructions; there is no implicit Python fallback.

Once the `next-prompt` CLI is installed on the daemon host, open **Settings > Plugins > Next prompt** on desktop, web, iOS, or Android to pick a provider (DeepSeek, Magpie, OpenAI, Anthropic, OpenRouter, Google Gemini, Moonshot, Z.ai, Ollama, or a custom endpoint), enter or clear the API key, choose or fetch a prediction model, test the connection, pause or resume suggestions, and adjust the Claude native suggestion policy. Credentials are sent to `next-prompt setup --api-key-stdin` on the daemon host and saved to owner-only `config.json` (`0600`); raw API keys are never returned to the Paseo client. `next-prompt install` keeps a copy of this plugin in `$NEXT_PROMPT_HOME/runtime/paseo-plugin` and registers that copy in Paseo's config.

## Data

The text of the last few turns goes to the model next-prompt is configured to use. Turns, suggestions and accepted suggestions are logged in next-prompt's local event log for its hit-rate report. The plugin sets `NEXT_PROMPT_SHIM=1` in every agent it launches so next-prompt's own CLI hooks do not record the same turn twice, while `coreEnv()` strips `NEXT_PROMPT_SHIM` and `NP_SHADOW_SHIM` when invoking the core CLI itself.
