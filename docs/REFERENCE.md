# next-prompt reference

[Quick start](../README.md#quick-start) · [Host setup](HOSTS.md) · [Commands](#command-reference) · [Environment](#environment-variables) · [Privacy](#privacy-credentials-and-data-directory) · [Troubleshooting](#troubleshooting)

## Native suggestion policy

Claude Code emits `prompt_suggestion` events. ACP agents can advertise `_meta.lody.promptSuggestions`. Choose how `next-prompt` handles each source.

| Mode | What you see | What next-prompt does |
| :--- | :--- | :--- |
| `respect` | The native UI stays untouched. | Skips the turn entirely. No model call or disk write. |
| `shadow` | You keep the native UI. | Predicts silently and records `shadow: true` for evaluation. Never notifies or offers the result through `last` or `paste`. |
| `override` | You get a next-prompt suggestion. | Injects it through the shim, adapter or ACP host. Hooks make it available via `last`, `paste` and optional notifications. |

Shadow predictions stop when total daily usage reaches half of `NEXT_PROMPT_DAILY_CAP`, reserving the remaining capacity for live suggestions. Compare models on eligible turns with `next-prompt replay --models a,b --scope shadow`.

```sh
next-prompt native                 # Show claude, codex and any configured sources
next-prompt native claude shadow   # Set respect, shadow or override for this source
next-prompt native claude default  # Remove the explicit setting
```

### Policy precedence

The first matching rule wins.

1. **Per-source configuration** in `config.json` applies everywhere, including shims. For example, `{"native_suggestions": {"claude": "respect"}}` defers to Claude across hosts.
2. **Legacy Claude setting** `"claude_suggestion": "native"` puts only the `np-claude` shim (alias `claude-np`) in `shadow` mode.
3. **Explicit Claude shim opt-in** through `np-claude` or `claude-np` defaults to `override`.
4. **Host capability** for adapters such as Paseo (`turn` and `turn-start`) and ACP shims must be a boolean. `host.native_suggestions: true` or an ACP agent advertising its own suggestions selects `respect`. An explicit `false` selects `override`.
5. **Fallback** for hooks and `install` is `respect` for `claude` and `override` for all other sources. Host adapters and ACP shims default to `override`. This lets Paseo suggest for Claude because Paseo does not display Claude's own suggestions.

### What `claude=respect` changes

- **Installation.** A default `next-prompt install` skips a fresh Claude hook in `~/.claude/settings.json` and refreshes an existing one. It also installs one for Grok when it detects `~/.grok` or `grok` on `PATH` and `~/.codex/hooks.json` is absent. Grok turns use source `grok` and its own policy. `next-prompt install --only claude` explicitly installs the hook in an existing settings file. `uninstall` removes the managed hook regardless of policy.
- **Diagnostics.** `status` shows `native (respect)` for an intentionally absent hook or `installed (native=respect; idle for claude)` for an installed one. `doctor` treats malformed `native_suggestions` as an error. It suggests removing an idle Claude hook only when it detects no Grok, Devin or Codex compatibility use.
- **Lody refresh.** An installed Claude hook skips launcher synchronization on Claude turns. Other hooks and `next-prompt install --only lody` still refresh the launchers.

## Command reference

Run `next-prompt`, `next-prompt --help`, `next-prompt -h` or `next-prompt help` to list commands by workflow. Use `next-prompt help <command>`, `next-prompt <command> --help` or `next-prompt <command> -h` for usage, flags, defaults and examples.

```sh
next-prompt help setup
next-prompt replay --help
```

Help exits with code 0. Unknown commands and invalid CLI flags exit with code 2. Proxy commands forward child arguments, so `next-prompt np-acp goose --help` requests Goose’s help and `next-prompt claude-shim --help` forwards to Claude Code (use `next-prompt help claude-shim` for shim help).

The tables cover all 31 command names, with `off` and `on` paired in one row. Numbers in optional flags show defaults.

### Setup and controls

| Command | Purpose |
| :--- | :--- |
| `next-prompt setup [--install]` | Configure a provider, API key and model interactively or [by script](../README.md#2-configure-a-provider). Probe before saving. `--install` runs `next-prompt install` immediately afterward. |
| `next-prompt ui [--port <n>] [--no-open]` | Open a browser settings page for providers, API keys, models, the Claude policy, pause state, manual update checks, standalone self-updates, and integration refresh. It binds `127.0.0.1`, requires the one-time token in the printed URL (plus matching `Host`/`Origin`), passes keys to `setup --api-key-stdin`, never returns saved keys, and exits about 30 seconds after the page closes or 3 minutes after it goes idle. Use a fixed `--port` on both ends of `ssh -L` for remote hosts. |
| `next-prompt install [--only <targets>] [--refresh]` | Write shared runtime assets and register CLI hooks, Lody launchers, the Paseo plugin, the Herdr GUI mod and the Alma plugin (`claude,codex,devin,agy,lody,paseo,herdr,alma,t3,runtime`). `--refresh` updates only already-installed managed integrations in place without enabling new hosts or modifying Paseo's config. See [targets](HOSTS.md). |
| `next-prompt uninstall [--only <targets>]` | Unregister hooks and Paseo, restore wrapped Lody binaries and remove managed files (including the Herdr GUI mod and the Alma plugin when `herdr` or `alma` is included or `--only` is omitted). See [T3 and shared runtime cleanup](#uninstall). |
| `next-prompt status [--json]` | Show integration state, asset drift warnings, redacted provider and model chain, `NEXT_PROMPT_DISABLE`, prompt-cache hits, event statistics and recent errors. `--json` prints a read-only machine-readable snapshot with redacted provider key sources (never prints API keys). |
| `next-prompt doctor [--days 7] [--probe]` | Check configuration, `NEXT_PROMPT_DISABLE`, hooks, runtime/Herdr asset drift, Paseo, Herdr mod, Alma plugin, Lody, T3 and delivery outcomes. `--probe` tests the active model chain live. |
| `next-prompt native [<source> <respect\|shadow\|override\|default>]` | Inspect or change the [native suggestion policy](#native-suggestion-policy). |
| `next-prompt off` / `next-prompt on` | Immediately pause or resume hooks, launchers, adapters and running ACP or Claude shims. Shims pass through while paused. `on` warns if `NEXT_PROMPT_DISABLE` still applies. |
| `next-prompt version [--check]` | Print the version. `--check` explicitly checks GitHub Releases for a newer stable release (read-only; never runs automatically). |
| `next-prompt update [--check \| --apply] [--json]` | Explicitly check GitHub Releases for a newer stable release (`--check`, default, read-only), detect how `next-prompt` was installed (Homebrew, `go install`, or standalone), and print upgrade instructions or JSON (`--json`). `--apply` downloads the release archive for a `standalone` binary, verifies its SHA-256 digest against `checksums.txt` (download integrity check against corruption, not a detached cryptographic signature), replaces the executable (atomic rename on macOS/Linux; backup-and-swap on Windows), and runs `install --refresh` with the new binary (Homebrew and `go install` remain command-guided). |

**Setup flags** work with the [provider examples](../README.md#2-configure-a-provider).

- `--provider <name>`, `--protocol <chat|messages|responses|gemini>`, `--base-url <url>` and `--model <id[,fallback...]>` select the endpoint and ordered model chain. Append `:nothink` to request reduced reasoning where supported.
- Use `--api-key-env <VAR>` or `--api-key-stdin` (one line, up to 8192 bytes). Avoid `--api-key <key>` because process arguments and shell history can expose secrets. `--clear-api-key` removes a saved key.
- `--dual-auth` sends both `Authorization: Bearer` and `x-api-key` headers.
- `--no-probe` skips the live test. `--force` allows saving after a failed probe.

### Models and suggestions

| Command | Purpose |
| :--- | :--- |
| `next-prompt models [--provider <name>] [--all] [--json] [filter]` | List qualified `<provider>:<id>` names from the active or specified endpoint. Filter by substring, request the full list, or emit JSON. |
| `next-prompt model [<id[,fallback...]\|default\|off\|none>]` | Show or update the prediction chain. `default`, `off` and `none` clear the configured selection. |
| `next-prompt judge [<id[,fallback...]\|default\|off\|none>]` | Show, set or clear the semantic judge model and its fallbacks. |
| `next-prompt probe [--runs 1] [id ...]` | Send test predictions per model and report latency and output tokens. Exits nonzero if unconfigured or all probes fail. |
| `next-prompt history [recall\|none\|hook]` | Show or configure external history. `recall` tries the Recall CLI before falling back to the hook log. `none` and `hook` use only the hook log. |
| `next-prompt last [--source <name>] [--terminal <id>] [--max-age 1800] [--json]` | Print the latest valid suggestion, optionally filtered by source, Herdr terminal/pane ID (`HC_TERMINAL_ID`/`HERDR_PANE_ID`) and maximum age in seconds. |
| `next-prompt paste [--source <name>] [--terminal <id>] [--max-age 1800] [--clipboard-only]` | Copy the latest valid suggestion with the same filters and record acceptance. Also tries to paste on macOS unless `--clipboard-only` is set. |
| `next-prompt notify <on\|off>` | Toggle headless notifications via `terminal-notifier` on macOS or `notify-send` on Linux. Windows prints a warning and takes no action. |

### Evaluation and maintenance

| Command | Purpose |
| :--- | :--- |
| `next-prompt report [--days 7] [--show 15] [--all] [--judge]` | Report text hits, prompt-cache hits, acceptance counts, exposure bias and optional semantic scores. `--all` includes headless runs. |
| `next-prompt replay --models a,b [--scope all\|shadow] [--since <ts>] [--days 30] [--limit 40] [--show] [--judge]` | Compare at least two distinct models on historical turns, including cache statistics. Use `next-prompt replay --run <name>` to view a saved run of any age. |
| `next-prompt ignore [--reason <text>] <sid>...` | Exclude sessions from style samples and report metrics by full ID or unique prefix. The default reason is `test`. |
| `next-prompt prune [--days 90] [--dry-run]` | Compact old `events.jsonl` entries, retaining recent history and all `ignore` records. Preview with `--dry-run`. |
| `next-prompt seed [--days 30]` | Collect initial style samples from recent Claude Code transcripts. |

For replay, `--since` accepts `RFC3339`, `YYYY-MM-DD` or Unix seconds. It replaces the default window and intersects with an explicit `--days`. `--scope shadow` restricts the comparison to turns eligible for shadow evaluation.

### Host and internal commands

Integrations normally invoke these commands for you. See the [wire protocol](ARCHITECTURE.md) and [launcher guide](HOSTS.md).

| Command | Purpose |
| :--- | :--- |
| `next-prompt hook --source <name> [--event <event>] [--marker <marker>]` | Read a CLI hook event from standard input. The installer supplies the hook marker. |
| `next-prompt worker <job-file>` | Process a detached prediction job created by a hook. |
| `next-prompt turn-start` | Read a turn-start JSON object from standard input and clear the previous suggestion. |
| `next-prompt turn` | Read a turn-end JSON object from standard input and return a suggestion or a clear event. |
| `next-prompt accepted <id> [--via <name>] [--source <name>]` | Record insertion of a suggestion by stop ID. |
| `next-prompt np-acp [--source <name>] [--] <command> [args...]` | Run a custom ACP agent through the suggestion proxy. |
| `next-prompt acp-shim --real <path> [--source <name>] [--runner <path>] [--always] [--] [args...]` | Launch a managed ACP agent with an optional runner. |
| `next-prompt claude-shim [args...]` | Proxy Claude Code's `stream-json` transport and pass other invocations through. |

## Environment variables

| Variable | Description |
| :--- | :--- |
| `NEXT_PROMPT_HOME` | Override data directory (default `~/.local/share/next-prompt` on Unix, `%USERPROFILE%\.local\share\next-prompt` on Windows) |
| `NEXT_PROMPT_BIN` | Explicit path to the `next-prompt` executable for `install`, materialized launchers, the Paseo plugin, and the Raycast script |
| `NEXT_PROMPT_DISABLE` | Set non-empty to pause all live hooks, launchers, adapters, and shims without disk edits (used by peer orchestrators such as Confer on Windows and surfaced by `status`, `doctor`, and `on`) |
| `NEXT_PROMPT_DAILY_CAP` | Daily prediction limit (default `400`). Shadow predictions stop at half the cap (`shadow_cap`). |
| `NEXT_PROMPT_MODEL` | Override the configured primary/fallback model chain (comma-separated `<provider>:<model>[:nothink]`) |
| `NEXT_PROMPT_JUDGE` | Override the semantic judge model chain for `report --judge` / `replay --judge` (defaults to the prediction model chain) |
| `NEXT_PROMPT_BASE_URL` / `NEXT_PROMPT_TOKEN` | Legacy gateway URL and token for unqualified bare model IDs (Anthropic `messages` protocol with dual auth) |
| `NEXT_PROMPT_CLAUDE_REAL` | Highest-priority path override for the real `claude` (`claude.exe`) executable used by `np-claude` / `claude-shim` |
| `NEXT_PROMPT_T3_STATE` | Override T3 Code hook state/log directory (default `$NEXT_PROMPT_HOME/t3`) |
| `HERDR_APP_HOME` | Override Herdr GUI configuration directory for `install --only herdr`, `status` and `doctor` (default `~/.config/herdr-app`) |
| `ALMA_PLUGINS_DIR` | Alma's own override of its plugin directory, followed by `install --only alma`, `status` and `doctor` (default `~/.config/alma/plugins`) |
| `OLLAMA_HOST` / `OLLAMA_API_KEY` | Endpoint URL (default `http://127.0.0.1:11434`) and optional API key for the built-in `ollama` provider |
| `NP_T3_APP` / `NP_T3_PORT` / `NP_T3_HOME` / `NP_T3_LABEL` / `NP_T3_POLL` | T3 Code service settings for `runtime/bin/np-t3` including the `.app` bundle path (default `/Applications/T3 Code (Nightly).app`), port (`3783`), `T3CODE_HOME` (`~/.t3-np`), environment label (`<ComputerName> · next-prompt`), and update poll interval in seconds (`10`) |

## Privacy, credentials and data directory

### What goes to the model

Automatic predictions run only on eligible, normally completed turns (`completed`). Cancelled, failed and continuation turns do not trigger a request. The configured model receives truncated conversation excerpts, recent short messages as writing samples and up to 10 lines of `git status --short --branch` from the turn's working directory. If a model fails, the next model in the configured chain can receive the same context.

Historical evaluation sends turn data only when you request it with `replay --models a,b`, `report --judge` or `replay --judge`. Setup and probe commands can also make live test requests.

### Credentials

`next-prompt setup` writes provider and model settings atomically to `$NEXT_PROMPT_HOME/config.json`. GUI hosts such as Lody and Paseo can then use them without inheriting login shell variables. Unix creates the config and backups with mode `0600`. Windows creates them with a protected owner-only DACL. CLI output, error summaries and `status` redact API keys.

Changing the origin of `--base-url` requires an explicit credential choice. Setup refuses to reuse a stored key silently or forward ambient environment credentials to a new origin. Choose `--api-key-env`, `--api-key-stdin` or `--clear-api-key` for a keyless endpoint.

### Local files

`NEXT_PROMPT_HOME` overrides the default directory, `~/.local/share/next-prompt` on macOS and Linux or `%USERPROFILE%\.local\share\next-prompt` on Windows. These files stay on your machine. The excerpts described above can still reach the configured provider.

| Path | Contents |
| :--- | :--- |
| `config.json` and `backups/` | Provider settings, credentials and configuration backups |
| `events.jsonl` and `eval.jsonl` | Local turn history, suggestions, acceptance events and evaluation records |
| `style_seed.json` and `ignored.json` | Writing samples and ignored sessions |
| `errors.log` | Local diagnostics |
| `herdr/state.json` | Live per-terminal suggestion snapshot watched by the Herdr GUI mod (created only when Herdr hooks run) |
| `runtime/` | Embedded plugins, mods, adapters, [launchers and aliases](HOSTS.md#launcher-paths-and-compatibility-aliases) |

### Uninstall

`next-prompt uninstall` unregisters CLI hooks and the Paseo entry, restores wrapped Lody binaries, removes the managed Herdr GUI mod (checking its SHA-256 `.manifest.json` and cleaning Herdr's generated `gpui-kit.d.ts` / `jsconfig.json`) and the Alma plugin (checked the same way), and checks SHA-256 hashes in `runtime/.manifest.json`. It removes only unmodified managed files. Your edits, event history, configuration and backups stay intact.

`next-prompt uninstall --only t3` leaves the shared runtime in place. Unload and remove your LaunchAgent at `~/Library/LaunchAgents/local.next-prompt.t3.plist` manually. Once no host uses the shared files, remove them with `next-prompt uninstall --only runtime`.

## Troubleshooting

### Suggestions stop mid-day

Check `next-prompt status` and `next-prompt doctor`. Once usage reaches `NEXT_PROMPT_DAILY_CAP` (default `400`), additional turns log `filter: "daily_cap"` and clear stale suggestions. Shadow predictions stop at half the cap with `filter: "shadow_cap"`.

### Claude Code CLI shows no next-prompt suggestions

The default policy respects Claude's native suggestions. For visible hook output, run these commands and use `next-prompt last` or `next-prompt paste` after a completed turn.

```sh
next-prompt native claude override
next-prompt install --only claude
```

For silent evaluation, choose `shadow` instead of `override`. Check that `~/.claude/settings.json` exists before installing.

### Lody shows no ghost text

Check `next-prompt status` and `next-prompt doctor` for `launcher` entries and remove any unintended custom runtime path in Lody Agent Config. For Custom ACP, look for `kind="adapter", state="active"` under the expected `source` in `events.jsonl`. Lody inter-agent messages beginning with `[Lody] This message was sent by another agent...` are skipped automatically (`inter_agent`).

### Windows PowerShell hooks fail

`next-prompt` strips leading UTF-8 BOMs from PowerShell pipes and quotes paths containing spaces with `& '...'`. Check `$NEXT_PROMPT_HOME/errors.log` for details.
