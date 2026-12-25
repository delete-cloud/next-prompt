# Host setup

[Quick start](../README.md#quick-start) · [Lody](#lody) · [Paseo](#paseo) · [Herdr GUI](#herdr-gui-herdr-app) · [Alma](#alma) · [T3 Code](#t3-code) · [CLI hooks](#cli-hooks-and-terminal-fallback) · [Launcher paths](#launcher-paths-and-compatibility-aliases)

After `next-prompt setup`, run `next-prompt install` to configure all detected hosts. To limit changes, pass a comma-separated list of targets to `install` or `uninstall`.

```sh
next-prompt install --only lody,paseo
next-prompt status
next-prompt doctor
```

The full target list is `--only claude,codex,devin,agy,lody,paseo,herdr,alma,t3,runtime`. Installing `lody`, `paseo` or `t3` also writes the shared runtime. For launchers alone, use `next-prompt install --only runtime`.

Paths starting with `runtime/` are relative to [the data directory](REFERENCE.md#local-files), which defaults to `~/.local/share/next-prompt` on Unix and `%USERPROFILE%\.local\share\next-prompt` on Windows. Use absolute paths in host settings.

## Lody

**Tier 1 · macOS, Linux and Windows** · Press **Tab** to insert ghost text in the composer.

### Managed agents

`next-prompt install --only lody` scans `~/.lody` (override with `LODY_DATA_DIR`) and wraps the following managed agents automatically.

| Directory | Agents |
| :--- | :--- |
| `agent-binaries` | Devin, Antigravity, Kimi Code and Pi |
| `acp-bin` (13 binary-only ACP Registry agents) | `amp-acp`, `autohand`, `cortex-code`, `corust-agent`, `crow-cli`, `gitlab-duo`, `harn`, `kimchi`, `kiro`, `muse-code`, `opencode-v2`, `poolside`, `vtcode` |

A custom runtime path in **Lody Agent Config** bypasses these launchers. For managed agents, check for `(launcher)` in `next-prompt status`.

- **macOS and Linux** preserve the original file as a hard link (`.next-prompt-orig`) and atomically install a small POSIX shell or JavaScript launcher.
- **Windows** installs a self-dispatching copy of `next-prompt.exe` with a `<target>.next-prompt-launcher.json` sidecar. Two-phase SHA-256 verification (`shim_sha256` and `pending_shim_sha256`) distinguishes interrupted upgrades from in-place Lody repairs. The original stays available for restoration, and repeated uninstalls are safe.

### Custom ACP

For `npx`, `uvx` or `local` Registry entries and other custom ACP agents, add a **Custom ACP** agent in Lody. Replace the example home directory and agent command with your own. The arguments after `--` launch the real agent.

```json
{
  "command": "/Users/yourname/.local/share/next-prompt/runtime/launchers/np-acp",
  "args": ["--source", "goose", "--", "goose", "--acp=true"]
}
```

On Windows, use `runtime\launchers\np-acp.cmd` and escape backslashes in JSON. Alternatively, run `next-prompt np-acp --source goose -- goose --acp=true` by setting the command to `next-prompt` and prepending `np-acp` to the argument list.

### Claude Code

Lody already displays Claude Code's native suggestions. To replace them, set the **Claude Code executable override** to `runtime/launchers/np-claude` (`runtime\launchers\np-claude.cmd` on Windows). The older `claude-np` and `claude-np.cmd` names still work. Hosts that accept arguments can use `next-prompt claude-shim` directly.

The shim handles Claude's `stream-json` transport and passes other invocations through. Opting in defaults to `override`. Run `next-prompt native claude shadow` to compare predictions while keeping Claude's suggestion visible, or `next-prompt native claude respect` for pass-through. An [explicit policy](REFERENCE.md#native-suggestion-policy) applies to that source across hosts.

Verify manual overrides and Custom ACP in a fresh session. They have no managed launcher row in `status`.

## Paseo

**Tier 1 · macOS, Linux and Windows** · Paseo `>= 0.18.1` supports every provider. Click the suggestion above the composer to insert it.

1. Start Paseo once so `~/.paseo/config.json` exists. Set `PASEO_HOME` for a different directory. Installation skips registration if the file is missing.
2. Run `next-prompt install --only paseo`. It writes the embedded plugin to `$NEXT_PROMPT_HOME/runtime/paseo-plugin`, backs up the config under `$NEXT_PROMPT_HOME/backups/` and registers `plugins.next-prompt`. The first install sets `enabled: true`. Reinstalling preserves an existing disabled state.
3. **Enable plugins and restart Paseo.** The global switch defaults to off and the installer leaves it alone. Enable it in Paseo Settings or set `"pluginsEnabled": true` at the top level of the config. Check that `plugins.next-prompt.enabled` is also true.
4. **Configure API key and model right in Paseo (desktop or mobile).** Open **Settings > Plugins > Next prompt** to choose a provider (DeepSeek, Magpie, OpenAI, Anthropic, OpenRouter, Google Gemini, Moonshot, Z.ai, Ollama, or custom), enter your API key (saved to owner-only `config.json` via `next-prompt setup --api-key-stdin` and never sent back to the client), pick or fetch a model, test the connection, pause/resume suggestions, or adjust the Claude policy.
5. Check `$PASEO_HOME/daemon.log` for `"pluginId":"next-prompt"` and `[paseo] Plugin ready`, then complete a turn. `status` checks the configuration on disk.

See the [Paseo plugin overview](../paseo-plugin/OVERVIEW.md) for binary lookup order, lifecycle and data handling.

## Herdr GUI (herdr-app)

**Tier 1 · macOS, Linux and Windows** · Single floating suggestion card powered by the bundled `herdr-mod/`. Appears near the bottom of the terminal area only when a suggestion is ready, and stays completely hidden when idle or paused. Inserts via `terminal.paste` and never presses Enter.

1. Run `next-prompt install` (auto-installs the mod when `~/.config/herdr-app`, `herdr-app` on `PATH`, or `Herdr.app` is detected) or install it explicitly with `next-prompt install --only herdr`. Set `HERDR_APP_HOME` to override `~/.config/herdr-app`.
   - When `herdr-app` is available and Herdr is running for that `HERDR_APP_HOME`, `install`, `install --only herdr`, and `install --refresh` automatically open the floating card if it is not already open (without toggling an already-open card closed; Herdr hot-reloads updated mod files in place).
   - Because `mod.json` sets `keep: true` and `key: "next-prompt-card"`, Herdr keeps the card enabled across restarts and remembers its position if you drag it. While no suggestion is ready (or `next-prompt` is paused), the card renders nothing and stays invisible.
2. Ensure CLI hooks are installed for the coding agents you run inside Herdr panes (for example `next-prompt install --only codex,devin,herdr`). Hooks capture Herdr's `HC_TERMINAL_ID` (or `HERDR_PANE_ID`) and write per-pane snapshots to `$NEXT_PROMPT_HOME/herdr/state.json`, so each Herdr terminal shows only its own suggestion.
3. **Manual fallback (only if Herdr was not running during install)**: Built-in layouts like `main` are read-only, so `next-prompt` uses `"place": "none"` and never modifies your layout. If the card was not opened automatically (for example Herdr was closed or `herdr-app` was unavailable during install), open the Herdr command palette (`Cmd+Shift+P` / `Ctrl+Shift+P`) and run **Next Prompt: Toggle floating card**, or run `herdr-app do mod.open --name next-prompt` once.
   - **Optional (personal layout floating block)**: If you already use a cloned personal layout (`herdr-app do layout.clone '{"name":"main","as":"my-main"}'`), you can instead add `{"id": "next-prompt", "content": {"mod": "next-prompt"}, "edge": "bottom", "align": "center"}` to the `"main"` node's `"floating"` array. The mod detects `placement()` automatically, reuses Herdr's native floating frame, and stays centered over the terminal area across window resizes without needing `mod.open`.
4. Bind a keyboard shortcut in `~/.config/herdr-app/keys.json` if you want one-key insertion without clicking **Insert** (note: Herdr delivers `<mod>.<command>` shortcuts only while the mod is enabled):

   ```json
   {
     "global": {
       "alt-p": "next-prompt.insert"
     }
   }
   ```

5. **Remote spaces**: When focusing a terminal on a remote Herdr machine, install `next-prompt` and its CLI hooks on that remote host as well. The mod automatically reads `.local/share/next-prompt/herdr/state.json` on the focused remote machine via `{ on: machine }` and pastes into the focused terminal.

Uninstall with `next-prompt uninstall --only herdr`. If Herdr is running with the floating card open, uninstall closes the card first, then checks the SHA-256 `.manifest.json` inside `mods/next-prompt`, removes unmodified managed files and Herdr's generated `gpui-kit.d.ts` / `jsconfig.json`, and preserves any user-edited or extra files.

See the [Herdr mod overview](../herdr-mod/OVERVIEW.md) for palette commands, state file path and clipboard behavior.

## Alma

**macOS, Linux and Windows** · The suggestion appears in the tools row under the composer of the conversation it belongs to. Hover to read all of it, click to copy it, then paste. Alma gives plugins no way to write into the composer, so there is no ghost text or Tab.

1. Run `next-prompt install` (adds the plugin when `~/.config/alma` exists) or `next-prompt install --only alma`. It writes `next-prompt/` into `~/.config/alma/plugins`, or into `ALMA_PLUGINS_DIR` if set, and touches nothing else in Alma.
2. Restart Alma, then complete a turn. The plugin is listed under Alma's plugin settings, where you can disable it.

**ACP agents with CLI hooks** need no extra setup. When Alma supplies the same assistant message ID to both paths, the hook's background worker gives the plugin 1.5 seconds to take the turn. If the plugin is missing, disabled, fails to load or skips the conversation, the hook follows its usual policy. Claude Code hooks still defer to native suggestions by default.

The plugin skips unopened conversations once Alma reports an active thread. Separate CLI hooks can still run there and in commands launched by Alma's bash tool. Alma's Herdr chats bypass the plugin.

With Alma's `chat:read` permission, the plugin reads the finished turn from Alma's local API: the branch on screen, without subagent transcripts or messages Alma sends by itself (background tasks, goals, scheduled runs), plus the project folder for its git state. If that read fails, the turn gets no suggestion. The plugin reports no text from incognito conversations to next-prompt, though a CLI hook you installed for an ACP agent still runs in them.

Stopping a turn shows no suggestion, and neither does an error. Switching a reply to another version keeps the current suggestion until your next message, because Alma does not tell plugins. A click copies on the machine that runs Alma's server, so it does not reach the clipboard of a phone or a remote browser. Alma's own reply choices are separate and can show at the same time.

Older Alma builds without ACP turn IDs can still produce two predictions. The same can happen if the IDs differ, the two paths use different next-prompt data directories or they reach the predictor more than 20 seconds apart.

Uninstall with `next-prompt uninstall --only alma`. It removes the files it wrote and keeps any you edited.

## T3 Code

**Experimental · macOS only** · Devin and Antigravity show ghost text in a separate T3 environment.

`next-prompt install --only t3` writes `$NEXT_PROMPT_HOME/runtime/t3-adapter/` and `$NEXT_PROMPT_HOME/runtime/bin/np-t3`. The service uses port `3783` and stores its own data in `~/.t3-np`. It patches minified and unminified T3 Code Nightly server bundles in memory at load time, validating ESM syntax before applying the patch. The `.app` on disk stays intact.

1. Create `~/Library/LaunchAgents/local.next-prompt.t3.plist` from the [LaunchAgent template](ARCHITECTURE.md#t3-code-launchagent-模板). Replace `<HOME>` with your absolute home path and adjust the runtime path if you set `NEXT_PROMPT_HOME`.
2. Check your app path before loading the service. `np-t3` waits for `/Applications/T3 Code (Nightly).app` by default. For `/Applications/T3 Code.app` or another location, set `NP_T3_APP` in the LaunchAgent's `EnvironmentVariables` and export the same value in your shell before pairing.
3. Load the service.

   ```sh
   launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/local.next-prompt.t3.plist
   ```

4. In `~/.t3-np/userdata/settings.json`, set `"promptSuggestionsEnabled": true` and point both agents to their launchers. Resolve `<HOME>` or substitute your absolute `NEXT_PROMPT_HOME` for the default data directory.

   | Agent | Executable |
   | :--- | :--- |
   | `devin` | `<HOME>/.local/share/next-prompt/runtime/launchers/t3/devin` |
   | `antigravity` | `<HOME>/.local/share/next-prompt/runtime/launchers/t3/agy` |

5. Run `np-t3 connect` to pair the service as a second environment, then open a session there.

   ```sh
   "${NEXT_PROMPT_HOME:-${NP_SHADOW_HOME:-$HOME/.local/share/next-prompt}}/runtime/bin/np-t3" connect
   ```

The older `runtime/bin/t3-np` and `runtime/launchers/t3-devin` paths remain valid. [Uninstalling T3](REFERENCE.md#uninstall) requires manual LaunchAgent cleanup.

## CLI hooks and terminal fallback

CLI hooks predict in the background. For example, `next-prompt install --only codex,devin` registers just those two hooks. Initialize each CLI first. The installer skips missing Claude, Codex and Devin configuration files.

| CLI | Hook file | Events |
| :--- | :--- | :--- |
| Claude Code | `~/.claude/settings.json` | `Stop` and `UserPromptSubmit` |
| Codex | `~/.codex/hooks.json` | `Stop` and `UserPromptSubmit` |
| Devin CLI | `~/.config/devin/config.json` on Unix or `%APPDATA%\devin\config.json` on Windows | `Stop` and `UserPromptSubmit` |
| Antigravity (AGY) | `~/.gemini/config/hooks.json` | `Stop` only |
| Grok | Reuses Claude Code and Codex hook files | No separate install |

On Windows, Devin falls back to the legacy `~/.config/devin/config.json` path. Uninstall cleans both locations. Claude Code defaults to [respecting native suggestions](REFERENCE.md#what-clauderespect-changes), including when its hook is present for Grok.

### Codex hook trust

Codex CLI gates user hooks in `~/.codex/hooks.json` with per-slot `trusted_hash` entries under `[hooks.state."<hooks.json>:<event>:<group_index>:<handler_index>"]` in `~/.codex/config.toml`. Untrusted or modified hooks are skipped silently (especially in non-interactive `codex exec`).

- **After first install (or if the `next-prompt` binary path moves):** open Codex and run `/hooks` to approve `next-prompt`'s `Stop` and `UserPromptSubmit` hooks.
- **Upgrades at the same binary path:** `next-prompt install --refresh` updates its hook groups in place instead of moving them to the end of the array, so unchanged upgrades do not rewrite `~/.codex/hooks.json` (reporting `up to date`) or shift the `group_index` of `next-prompt` or neighboring hooks. If `~/.codex/config.toml` is still missing a `trusted_hash` for either event, `install` and `install --refresh` print a reminder to run `/hooks`.

CLI hooks also work inside terminals and multiplexers such as Herdr CLI / [Herdr GUI](#herdr-gui-herdr-app), which are automatically detected and grouped under `herdr` in logs and reports (via `HERDR_ENV`, `HERDR_PANE_ID`, `HC_TERMINAL_ID`, `TERM_PROGRAM=herdr`, or process ancestry). In Herdr GUI, install the bundled mod (`next-prompt install --only herdr`) for an interactive suggestion bar matched per pane by `HC_TERMINAL_ID`.

### Use a suggestion

Use `next-prompt last` to print the latest valid suggestion or `next-prompt paste` to put it on the clipboard. Both accept `--source`, `--terminal` (filter by Herdr `HC_TERMINAL_ID`/`HERDR_PANE_ID`), and `--max-age`; `paste` also accepts `--clipboard-only`.

| Platform | `next-prompt paste` | `next-prompt notify on` |
| :--- | :--- | :--- |
| macOS | Copies with `pbcopy` and tries to paste via System Events. After a successful paste it restores the previous clipboard text. Without Accessibility permission the suggestion stays on the clipboard. See the [Raycast hotkey example](../raycast/paste-next-prompt.sh). | Uses `terminal-notifier`. |
| Linux | Prefers `wl-copy` on Wayland and `xclip` or `xsel` on X11. | Uses `notify-send`. |
| Windows | Pipes Base64-encoded UTF-8 text to PowerShell for `Set-Clipboard`. | Unsupported. Prints a warning and has no effect. |

Desktop notifications apply only to headless hook predictions, so UI hosts never notify twice. Use `next-prompt notify off` to stop them.

## Launcher paths and compatibility aliases

The source tree's `bin/` contains only the embedded `bin/np-t3`. Installation writes the following files under `$NEXT_PROMPT_HOME`. The SHA-256 manifest `runtime/.manifest.json` tracks both canonical paths and thin aliases so existing Lody, T3 Code and LaunchAgent configurations keep working.

| Unix launcher | Compatibility alias |
| :--- | :--- |
| `runtime/launchers/np-acp` | — |
| `runtime/launchers/np-claude` | `runtime/launchers/claude-np` |
| `runtime/launchers/lody/agy` | `runtime/launchers/agy` |
| `runtime/launchers/lody/devin` | `runtime/launchers/devin` |
| `runtime/launchers/t3/agy` | — |
| `runtime/launchers/t3/devin` | `runtime/launchers/t3-devin` |
| `runtime/bin/np-t3` | `runtime/bin/t3-np` |

| Windows launcher | Compatibility alias |
| :--- | :--- |
| `runtime\launchers\np-acp.cmd` | — |
| `runtime\launchers\np-claude.cmd` | `runtime\launchers\claude-np.cmd` |
| `runtime\launchers\lody\agy.cmd` | `runtime\launchers\agy.cmd` |
| `runtime\launchers\lody\devin.cmd` | `runtime\launchers\devin.cmd` |
