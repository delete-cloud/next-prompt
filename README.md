# next-prompt

Predicts the next message you will send to your coding agent and displays it right in the composer when a turn finishes. Press **Tab** or click a suggestion button to insert it—you decide whether to edit or send, and it never sends on your behalf.

Runs on **macOS**, **Linux**, and **Windows** as a single static Go binary (all runtime plugins and adapter scripts are embedded via `//go:embed`; no source checkout is required at runtime).

> **Using an AI coding agent?** Point your agent to [`docs/AGENT_SETUP.md`](docs/AGENT_SETUP.md) (e.g., *"Install and configure `next-prompt` for me by following `https://raw.githubusercontent.com/delete-cloud/next-prompt/main/docs/AGENT_SETUP.md`"*).

---

## Supported Hosts

| Host | Platforms | UI | Integration |
| :--- | :--- | :--- | :--- |
| **Lody** (Devin / Antigravity / Kimi Code / Pi / 13 binary-only ACP Registry agents) | macOS / Linux / Windows | Ghost text in composer (Tab to accept) | `next-prompt install` wraps managed binaries automatically (POSIX shell/JS launcher on Unix; native `.exe` + sidecar wrapper on Windows) |
| **Lody** (`npx` / `uvx` / `local` Registry agents & any custom ACP agent) | macOS / Linux / Windows | Ghost text in composer (Tab to accept) | Add a Custom ACP agent pointing to `runtime/launchers/np-acp` (`np-acp.cmd` on Windows) or `next-prompt np-acp` |
| **Lody (Claude Code)** | macOS / Linux / Windows | Replaces (`override`, default for this opt-in) or shadows Claude's native ghost text | Set Claude Code executable override in Lody to `runtime/launchers/claude-np` (`claude-np.cmd` on Windows) or `next-prompt claude-shim` |
| **Paseo** (`>= 0.18.1`, any provider) | macOS / Linux / Windows | Suggestion button above composer | `next-prompt install` materializes the embedded [`paseo-plugin/`](paseo-plugin/OVERVIEW.md) to `$NEXT_PROMPT_HOME/runtime/paseo-plugin` and registers it in `~/.paseo/config.json` (requires `pluginsEnabled: true` and a Paseo restart) |
| **T3 Code** (Devin / Antigravity) | **macOS (Experimental)** | Ghost text in composer (Tab to accept) | Runs a separate load-time-patched service on port `3783` via `$NEXT_PROMPT_HOME/runtime/bin/t3-np` |
| **CLI Hooks** (Claude Code / Codex / Devin CLI / AGY; Grok reuses the first two) | macOS / Linux / Windows | Headless background logging & prediction (use `next-prompt paste` or desktop notifications) | `next-prompt install` writes hook entries for each CLI (Claude Code's own native suggestions are respected by default; see [Native Suggestion Policy](#native-suggestion-policy)) |

---

## Quick Start

### 1. Install `next-prompt`

**Option A: Homebrew (macOS / Linux)**

```sh
brew install --cask delete-cloud/tap/next-prompt
```

*(Requires Homebrew `>= 7.0.11` for declarative `postflight_steps` and GoReleaser v2.20+ cask syntax; if Homebrew prompts to trust the third-party tap first, run `brew trust delete-cloud/tap` and re-run. On Linuxbrew, if Paseo's daemon does not inherit `/home/linuxbrew/.linuxbrew/bin` on `PATH`, set `NEXT_PROMPT_BIN` or symlink into `~/.local/bin/next-prompt`.)*

**Option B: Download a prebuilt binary from GitHub Releases** (`darwin` / `linux` / `windows` × `amd64` / `arm64` static binaries), extract it, and place `next-prompt` (`next-prompt.exe` on Windows) on your `PATH` (for example `~/.local/bin` or `%USERPROFILE%\.local\bin`).

**Option C: Install with `go install` (Go 1.21+)**

```sh
go install github.com/delete-cloud/next-prompt/cmd/next-prompt@latest
```

Make sure `$(go env GOPATH)/bin` (or `GOBIN`) is on your `PATH`.

**Option D: Build from source (Go 1.21+)**

```sh
git clone https://github.com/delete-cloud/next-prompt.git
cd next-prompt
go build -o ~/.local/bin/next-prompt ./cmd/next-prompt
```

> The source checkout and runtime data directory are completely decoupled; the binary runs standalone from any location.

### 2. Configure a Model Provider (`next-prompt setup`)

Run the interactive setup wizard (auto-detects a local Magpie proxy if running, reads API keys without terminal echo, queries the provider's model-list endpoint, and runs a live probe before saving):

```sh
next-prompt setup
```

Non-interactive / scripted setup is also supported (prefer `--api-key-stdin` or `--api-key-env` so keys never land in shell history or process arguments; in a TTY shell without `--api-key-stdin`, redirect stdin such as `</dev/null` to skip interactive prompts):

```sh
# 1) Local multi-model proxy Magpie (default http://127.0.0.1:3425, if deployed)
next-prompt setup --provider magpie --model deepseek/deepseek-flash:nothink </dev/null

# 2) Any OpenAI / Anthropic / Gemini-compatible custom gateway
printf '%s\n' "$MY_API_KEY" | next-prompt setup \
  --provider custom \
  --protocol chat \
  --base-url https://api.example.com/v1 \
  --api-key-stdin \
  --model your-fast-model:nothink

# 3) Built-in direct providers (openai / anthropic / deepseek / openrouter / google / moonshot / zai / ollama)
next-prompt setup --provider deepseek --api-key-env DEEPSEEK_API_KEY --model deepseek-chat </dev/null
```

Supported protocols (`--protocol`): `chat` (OpenAI Chat Completions), `messages` (Anthropic Messages), `responses` (OpenAI Responses), and `gemini` (Google Gemini). Append `:nothink` to request disabled or reduced reasoning tokens for lower latency (exact behavior depends on the provider and model, and may be a no-op where unsupported); separate multiple models with commas to define a fallback chain (e.g., `fast:nothink,backup`).

### 3. Install Host Integrations & Check Status

```sh
next-prompt install          # Materialize runtime assets and install CLI hooks, Lody launchers & Paseo plugin
next-prompt seed             # Optional: seed initial writing-style samples from recent Claude Code sessions
next-prompt status           # Inspect host integrations, redacted provider/model chain, and event stats
```

---

## Privacy, Credentials & Data Directory

- **What is sent to the model**: Only when a turn finishes normally (`completed`) and triggers prediction, `next-prompt` sends truncated excerpts from the last few turns, `git status --short --branch` in the turn's working directory (up to 25 lines), and recent short-message style samples. Fallback models are tried in order if the primary fails. `replay --models a,b` and `report --judge` only send historical turns when you explicitly run them.
- **Credential storage & safety**: `next-prompt setup` atomically writes provider/model configuration to `$NEXT_PROMPT_HOME/config.json` (`0600` on Unix; created with a protected owner-only DACL on Windows, including backups), allowing GUI hosts like Lody and Paseo to work without inheriting login shell environment variables. CLI output, error summaries, and `status` never print raw API keys. Changing the origin of `--base-url` refuses to silently reuse stored keys or forward ambient environment keys (use `--clear-api-key` to clear explicitly).
- **Local-only data**: Event logs (`events.jsonl`), style seeds (`style_seed.json`), configuration (`config.json`), config backups (`backups/`), and materialized runtime adapters (`runtime/`) all live under `$NEXT_PROMPT_HOME`:
  - macOS / Linux default: `~/.local/share/next-prompt`
  - Windows default: `%USERPROFILE%\.local\share\next-prompt`
- **Clean uninstall**: `next-prompt uninstall` checks the SHA-256 manifest (`runtime/.manifest.json`) to remove only unmodified managed files, unregisters hooks and Paseo entries, and restores wrapped Lody binaries while keeping your `events.jsonl` and configuration intact.

---

## Host Setup Guides

### 1. Lody (Tier 1)

`next-prompt install` (or `--only lody`) scans the Lody data directory (default `~/.lody`, overridable via `LODY_DATA_DIR`):

- **Zero-config managed agents**: Automatically wraps Devin, Antigravity, Kimi Code, and Pi under `agent-binaries`, plus 13 binary-only ACP Registry agents under `acp-bin` (`amp-acp`, `autohand`, `cortex-code`, `corust-agent`, `crow-cli`, `gitlab-duo`, `harn`, `kimchi`, `kiro`, `muse-code`, `opencode-v2`, `poolside`, `vtcode`).
  - macOS / Linux: Preserves the original binary via hard link and atomically installs a minimal shell/JS launcher.
  - Windows: Installs a self-dispatching native `.exe` copy alongside a `.next-prompt-launcher.json` sidecar (with two-phase `shim_sha256` / `pending_shim_sha256` verification) to guard against interrupted upgrades and in-place Lody repairs, while supporting idempotent `uninstall`.
  - Note: Managed launchers do not activate if you manually configured a custom runtime path in Lody Agent Config.
- **`npx` / `uvx` / `local` Registry agents & Custom ACP**: Create a **Custom ACP** agent in Lody pointing to `runtime/launchers/np-acp` (`runtime\launchers\np-acp.cmd` on Windows):
  ```jsonc
  {
    "command": "~/.local/share/next-prompt/runtime/launchers/np-acp",
    "args": ["--source", "goose", "--", "goose", "--acp=true"]
  }
  ```
- **Claude Code**: Set the Claude Code executable override in Lody to `runtime/launchers/claude-np` (`claude-np.cmd` on Windows) to replace or compare against Claude's native suggestions while preserving stream transport stability.

### 2. Paseo (Tier 1)

Supports all providers on Paseo `>= 0.18.1`:

- Running `next-prompt install` (or `next-prompt install --only paseo`) materializes the embedded plugin to `$NEXT_PROMPT_HOME/runtime/paseo-plugin` and registers `plugins.next-prompt` (`enabled: true` on first install, with an automatic backup in `backups/`) in an existing `~/.paseo/config.json` (overridable via `PASEO_HOME`; skipped automatically if the file does not exist yet).
- `install` **does not** modify Paseo's global `pluginsEnabled` switch. Paseo `>= 0.18.1` defaults `pluginsEnabled` to `false`, so enable plugins in Paseo Settings (or set `"pluginsEnabled": true` in `~/.paseo/config.json`) and restart Paseo. See [`paseo-plugin/OVERVIEW.md`](paseo-plugin/OVERVIEW.md) for details.

### 3. T3 Code (macOS Experimental)

T3 Code integration is currently **macOS-only (experimental)**. `next-prompt install` materializes scripts into `$NEXT_PROMPT_HOME/runtime/t3-adapter/` and `$NEXT_PROMPT_HOME/runtime/bin/t3-np`, running a separate service (port `3783`, data directory `~/.t3-np`) that patches both unminified and minified T3 Code Nightly server bundles in memory at load time (with ESM syntax validation before applying) without modifying the `.app` bundle on disk:

1. Create LaunchAgent `~/Library/LaunchAgents/local.next-prompt.t3.plist` (template in [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md#t3-code-launchagent-模板)) and load it with `launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/local.next-prompt.t3.plist`. Note: `t3-np` defaults `NP_T3_APP` to `/Applications/T3 Code (Nightly).app` and waits if that bundle is absent—if you use stable `/Applications/T3 Code.app` or another path, set `NP_T3_APP` in the LaunchAgent `EnvironmentVariables` (and in your shell before running `t3-np connect`).
2. In `~/.t3-np/userdata/settings.json`, set `"promptSuggestionsEnabled": true` and configure `devin` / `antigravity` with resolved absolute paths (`<HOME>/.local/share/next-prompt/runtime/launchers/t3-devin` and `<HOME>/.local/share/next-prompt/runtime/launchers/t3/agy` under the default data directory, or substitute your custom `NEXT_PROMPT_HOME` absolute path).
3. Run the pairing command to connect it as a second environment, then open a session there:
   ```sh
   "${NEXT_PROMPT_HOME:-${NP_SHADOW_HOME:-$HOME/.local/share/next-prompt}}/runtime/bin/t3-np" connect
   ```

### 4. CLI Hooks & Terminal Fallback

- `next-prompt install` supports `--only claude,codex,devin,agy,lody,paseo,t3,runtime` for selective install or uninstall:
  - Claude Code: `~/.claude/settings.json` (`Stop` + `UserPromptSubmit`)
  - Codex: `~/.codex/hooks.json` (`Stop` + `UserPromptSubmit`)
  - Devin: `~/.config/devin/config.json` on Unix; `%APPDATA%\devin\config.json` on Windows (with legacy `~/.config/devin/config.json` fallback; `uninstall` cleans both) (`Stop` + `UserPromptSubmit`)
  - AGY: `~/.gemini/config/hooks.json` (`Stop` only)
  - Grok reuses Claude Code / Codex hook files; no separate install needed.
- **Using suggestions (`next-prompt paste`)**:
  - macOS: Copies to clipboard and attempts auto-paste via `System Events` (requires Accessibility permission; otherwise stays on the clipboard). [`raycast/paste-next-prompt.sh`](raycast/paste-next-prompt.sh) provides a macOS Raycast hotkey example.
  - Linux: Tries `wl-copy` (Wayland), `xclip`, or `xsel` (X11) to copy to the clipboard.
  - Windows: Copies via UTF-8 Base64 piped to PowerShell `Set-Clipboard`.
- **Desktop notifications (`next-prompt notify on`)**: Sends notifications for headless hook predictions via `terminal-notifier` (macOS) or `notify-send` (Linux). UI hosts do not double-notify.

### Native Suggestion Policy

Some agents and hosts already suggest the next prompt themselves (Claude Code's built-in `prompt_suggestion`, ACP agents advertising `_meta.lody.promptSuggestions`). `next-prompt` decides per source whether to:

- `respect` — defer to the native suggestions: no UI change, no model calls, and no writes at all for that turn.
- `shadow` — leave the native UI untouched and predict silently in the background (logged with `shadow: true`, never notified or offered to `last`/`paste`; capped at half of `NEXT_PROMPT_DAILY_CAP` so live sources are never starved). Useful with `next-prompt replay --scope shadow`.
- `override` — deliver `next-prompt` suggestions (inject them into shims/adapters/ACP hosts, notify/`last`/`paste` for hooks).

Defaults, from highest to lowest precedence:

1. Your setting in `config.json` → `native_suggestions` (e.g. `{"native_suggestions": {"claude": "respect"}}`), applied everywhere.
2. The legacy `claude_suggestion: "native"` setting, which only makes the `claude-np` shim `shadow`.
3. The `claude-np` shim is an explicit opt-in: `override`.
4. Host adapters (Paseo `turn`/`turn-start`) and ACP shims honor a strict boolean capability signal: `host.native_suggestions: true` (or an ACP agent advertising its own suggestions) → `respect`; `false` → `override`.
5. Otherwise: CLI hooks and `install` use `respect` for `claude` and `override` for everything else; host adapters and ACP shims use `override` (so the Paseo plugin keeps working for Claude, which Paseo does not render natively).

```sh
next-prompt native                    # show the effective policy for claude, codex, and configured sources
next-prompt native claude shadow      # respect | shadow | override | default (removes the setting)
```

Consequences of the default `claude=respect`:

- `next-prompt install` no longer adds a fresh hook to `~/.claude/settings.json`. It refreshes a hook that is already there, and still installs one when Grok is detected (`~/.grok` or `grok` on `PATH`) and `~/.codex/hooks.json` is absent, because Grok runs Claude's hook file (Grok turns are recorded as `grok` and use Grok's own policy). `next-prompt install --only claude` always installs it. `uninstall` always removes it.
- `status` shows `native (respect)` for a Claude hook that is intentionally not installed, and `installed (native=respect; idle for claude)` when it is; `doctor` reports malformed `native_suggestions` as an error and suggests uninstalling an idle Claude hook only when no Grok/Devin/Codex compat use is detected.
- An installed Claude hook no longer re-syncs Lody launchers on Claude turns (other hooks and `install --only lody` still do).

---

## Command Reference

| Command | Description |
| :--- | :--- |
| `next-prompt setup` | Interactive or scripted provider, API key, and model setup (with live probe) |
| `next-prompt install [--only ...]` | Materialize `runtime/` assets and install CLI hooks, Lody launchers, and Paseo plugin |
| `next-prompt uninstall [--only ...]` | Remove managed assets, unregister hooks/Paseo, and restore wrapped Lody binaries |
| `next-prompt status` | Show host integration status, redacted provider/model chain, prompt-cache hit rates, event stats, and recent errors |
| `next-prompt doctor [--days 7] [--probe]` | Diagnose hooks, Paseo/Lody/T3 health, delivery outcomes, and optionally probe the active model chain |
| `next-prompt native [<source> <respect\|shadow\|override\|default>]` | Show or set how `next-prompt` coexists with native suggestions ([details](#native-suggestion-policy)) |
| `next-prompt models [--provider <name>] [--all] [filter]` | List available models from the active endpoint or a specified provider |
| `next-prompt model [id1,id2]` / `judge [id]` | Show or update primary/fallback models and the semantic judge model |
| `next-prompt probe [id ...]` | Send a test prediction to target model(s) and report latency and output tokens |
| `next-prompt last [--json]` / `paste` | Print or copy/paste the latest valid suggestion |
| `next-prompt report [--days 7] [--show 15] [--judge]` | Report text hit rate, prompt-cache hit rate, acceptance counts, exposure-bias notes, and optional semantic judge scores |
| `next-prompt replay --models a,b [--scope all\|shadow]` | Replay historical turns across multiple models with cache stats (`--run <name>` views saved runs of any age) |
| `next-prompt prune [--days 90] [--dry-run]` | Compact old `events.jsonl` entries while preserving recent history |
| `next-prompt off` / `on` | Immediately pause or resume all hooks, launchers, and running ACP/Claude shims (pass-through mode) |
| `next-prompt ignore <sid>` | Exclude a test session from style samples and report metrics |
| `next-prompt seed [--days 30]` | Seed initial style samples from recent Claude Code transcripts |
| `next-prompt version` | Print version |

### Troubleshooting

- **Suggestions stop mid-day**: Check whether the daily prediction cap `NEXT_PROMPT_DAILY_CAP` (default `400`) was reached; excess turns log `filter: "daily_cap"` and clear stale suggestions. Shadow predictions stop at half the cap (`filter: "shadow_cap"`).
- **No suggestions for Claude Code CLI**: Claude's own suggestions are respected by default. Run `next-prompt native claude override` (or `shadow`) and `next-prompt install --only claude`.
- **No ghost text in Lody**: Run `next-prompt status` and `next-prompt doctor` to confirm entries show `launcher` and that no custom runtime path override is set in Lody Agent Config. For Custom ACP, check `events.jsonl` for `kind="adapter", state="active"` under the expected `source`. Inter-agent messages dispatched by Lody (`[Lody] This message was sent by another agent...`) are skipped automatically (`inter_agent`).
- **Windows PowerShell hook issues**: `next-prompt` strips leading UTF-8 BOMs from PowerShell pipes and quotes spaced paths with `& '...'`. Check `$NEXT_PROMPT_HOME/errors.log` for details.

---

## Development & Testing

```sh
# Full Unix test suite (go vet, go test -race, CLI/ACP/Claude/Lody/Standalone/Paseo black-box tests)
sh tests/run.sh

# Cross-platform pure-Go test suite (including zero-Python black-box E2E tests)
go test -race -count=1 ./...   # macOS / Linux
go test -count=1 ./...         # Windows (no CGO required)
```

For full architecture, wire protocol, filtering rules, cross-platform details, and security boundaries, see [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) (Chinese).

## License

[MIT](LICENSE)
