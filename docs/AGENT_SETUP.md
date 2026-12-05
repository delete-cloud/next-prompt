# Agent Setup Guide (`next-prompt`)

This runbook is written for AI coding agents (Claude Code, Codex, Antigravity, Devin, OpenCode, Cursor, etc.) installing and configuring `next-prompt` on a user's machine. Follow the steps in order, stay non-interactive, and verify every step.

## Hard Guardrails

- **Never leak secrets**: Never ask the user to pass a raw key via `--api-key` on the command line (it leaks in shell history and process lists), and never print API keys in terminal output or chat replies. Use `--api-key-env <VAR>` or `--api-key-stdin` (or local Magpie's default key).
- **Never run the interactive TTY wizard in a non-TTY shell**: Always pass explicit flags to `next-prompt setup`.
- **Never pollute live `events.jsonl`**: Do not run synthetic `next-prompt turn` or `next-prompt hook` commands against the user's real `$NEXT_PROMPT_HOME`. Use `next-prompt probe` (in-memory only; never writes to `events.jsonl`) or an isolated temporary `NEXT_PROMPT_HOME`.
- **Minimize host changes**: Use `next-prompt install --only <targets>` when the user asked for a specific host instead of modifying every CLI config on the machine. Never delete `events.jsonl`, `config.json`, or `backups/`; use `next-prompt uninstall [--only ...]` to remove integrations cleanly.

---

## Step 0: Read-Only Reconnaissance

Before changing anything, inspect the target machine (without printing any secret values):

1. **OS & architecture**: `darwin` / `linux` / `windows`, `amd64` / `arm64`.
2. **Existing installation**: Check `next-prompt version` and whether `~/.local/bin` (or `%USERPROFILE%\.local\bin`) is on `PATH`.
3. **Target hosts present**:
   - **Lody**: `~/.lody` (or `$LODY_DATA_DIR`), and whether `lody` is running.
   - **Paseo**: `~/.paseo/config.json` (or `$PASEO_HOME/config.json`) and installed Paseo version (must be **`>= 0.18.1`** for plugins).
   - **CLI hooks**: `~/.claude/settings.json`, `~/.codex/hooks.json`, `~/.config/devin/config.json`, `~/.gemini/config/hooks.json`.
4. **Available model endpoints** (check existence/names only—never echo key values):
   - Local **Magpie**: `GET http://127.0.0.1:3425/v1/models` (2 s timeout).
   - Local **Ollama**: `GET http://127.0.0.1:11434/api/tags` (2 s timeout).
   - Built-in provider env var names: `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` / `ANTHROPIC_AUTH_TOKEN`, `DEEPSEEK_API_KEY`, `OPENROUTER_API_KEY`, `GEMINI_API_KEY` / `GOOGLE_API_KEY`, `MOONSHOT_API_KEY`, `ZAI_API_KEY` / `ZHIPU_API_KEY`.

---

## Step 1: Install the `next-prompt` Binary

Pick the cleanest method available on the host:

### macOS / Linux
- **Homebrew (preferred if `brew` is installed)**:
  ```sh
  brew install --cask delete-cloud/tap/next-prompt
  ```
  *Note*: Homebrew 7+ may refuse untrusted third-party taps on first use. If prompted, ask the user or run `brew trust delete-cloud/tap` and retry.
- **Go toolchain (`Go 1.21+`)**:
  ```sh
  go install github.com/delete-cloud/next-prompt/cmd/next-prompt@latest
  ```
- **GitHub Releases tarball**: Download `next-prompt_<ver>_<os>_<arch>.tar.gz` and `checksums.txt` from `https://github.com/delete-cloud/next-prompt/releases/latest`, verify SHA-256, extract `next-prompt` to `~/.local/bin/next-prompt` (`chmod +x`), and ensure `~/.local/bin` is on `PATH`.

### Windows (`amd64` / `arm64`)
- **GitHub Releases zip (preferred)** or **`go install`**:
  1. Download `next-prompt_<ver>_windows_<arch>.zip` and `checksums.txt` from `https://github.com/delete-cloud/next-prompt/releases/latest`.
  2. Verify SHA-256 with `Get-FileHash -Algorithm SHA256`.
  3. Extract `next-prompt.exe` to `%USERPROFILE%\.local\bin\next-prompt.exe` (this path is also checked automatically by the Paseo plugin even before `PATH`).
  4. Add `%USERPROFILE%\.local\bin` to the Windows **User** `Path` environment variable if not already present.

Verify:
```sh
next-prompt version
```

---

## Step 2: Configure Model Provider (`next-prompt setup`)

`next-prompt` needs a **fast, low-latency** model (ideally 1–3 s per turn). Append `:nothink` to reasoning models to skip thinking tokens, and optionally configure a comma-separated fallback model (`primary,fallback`).

### Case A: Local Magpie is reachable (`http://127.0.0.1:3425`)
1. List available models:
   ```sh
   next-prompt models --provider magpie --all
   ```
2. Probe 2–3 fast candidates (pure in-memory, does not touch `events.jsonl`):
   ```sh
   next-prompt probe "magpie:<candidate-1>:nothink" "magpie:<candidate-2>:nothink"
   ```
3. Pick the fastest reliable model (plus an optional fallback) and run setup:
   ```sh
   next-prompt setup --provider magpie --model "<primary>,<fallback>"
   ```

### Case B: Built-in direct provider (env var already set)
Supported built-in providers: `openai`, `anthropic`, `deepseek`, `openrouter`, `google`, `moonshot`, `zai`, `ollama`.
```sh
next-prompt setup --provider deepseek --api-key-env DEEPSEEK_API_KEY --model deepseek-chat
```
*(Because `next-prompt setup` persists credentials into `$NEXT_PROMPT_HOME/config.json` with `0600` on Unix / protected owner-only DACL on Windows, GUI hosts like Lody and Paseo will work even when they do not inherit shell environment variables.)*

### Case C: Custom OpenAI / Anthropic / Gemini-compatible gateway
Supported `--protocol` values: `chat`, `messages`, `responses`, `gemini`.
- If the user has a key in an env var:
  ```sh
  next-prompt setup --provider custom --protocol chat \
    --base-url https://api.example.com/v1 \
    --api-key-env MY_GATEWAY_KEY \
    --model fast-model:nothink
  ```
- If passing a key without an env var, pipe it over stdin (`--api-key-stdin`, max 8192 bytes, single line) rather than argv.
- If neither Magpie nor an env var is available, **stop and ask the user** which provider/model they want to use instead of guessing.

Keep `setup`'s default live probe enabled (do not pass `--no-probe` or `--force` unless diagnosing an offline environment). Confirm output shows `Probe OK` and `Saved configuration to ...`.

---

## Step 3: Install Host Integrations (`next-prompt install`)

Available `--only` targets: `runtime`, `lody`, `paseo`, `claude`, `codex`, `devin`, `agy`, `t3`. Always include `runtime` alongside any host target on first install.

### Paseo (`>= 0.18.1`, macOS / Linux / Windows)
1. **Check Paseo version first**. If `< 0.18.1`, plugins are not supported—ask the user to upgrade Paseo first (on Windows, `winget upgrade --id Paseo.Paseo -e` upgrades cleanly when installed via winget).
2. Materialize runtime assets and register the plugin:
   ```sh
   next-prompt install --only runtime,paseo
   ```
   - `install` backs up `~/.paseo/config.json` into `$NEXT_PROMPT_HOME/backups/` and writes `plugins.next-prompt` (`enabled: true`).
   - `install` **never flips global `pluginsEnabled`**. Paseo `>= 0.18.1` defaults `pluginsEnabled` to `false`.
3. With user consent, enable `"pluginsEnabled": true` in `~/.paseo/config.json` (or ask the user to toggle it in Paseo Settings) and restart the Paseo daemon/app.
   - **Windows PowerShell 5.1 pitfall**: Never write JSON with `Out-File -Encoding UTF8` or `Set-Content -Encoding UTF8` (they prepend a UTF-8 BOM that breaks Node `JSON.parse`). Always use `[System.IO.File]::WriteAllText($path, $json, (New-Object System.Text.UTF8Encoding($false)))`.
4. Verify in `~/.paseo/daemon.log` that Paseo loaded the plugin cleanly:
   - Look for `"pluginId":"next-prompt"` and `"[paseo] Plugin ready"`.

### Lody (macOS / Linux / Windows)
1. Install managed wrappers:
   ```sh
   next-prompt install --only runtime,lody
   ```
   - Automatically wraps managed `devin`, `antigravity`, `kimi-code`, `pi`, and 12 binary-only `acp-bin` agents.
   - Remind the user: custom runtime paths manually set in Lody Agent Config bypass managed launchers.
2. **Claude Code in Lody**: Tell the user to set the Claude Code executable override in Lody to `$NEXT_PROMPT_HOME/runtime/launchers/claude-np` (`claude-np.cmd` on Windows).
3. **Custom / `npx` / `uvx` ACP agents in Lody**: Point the Custom ACP command at `$NEXT_PROMPT_HOME/runtime/launchers/np-acp` (`np-acp.cmd` on Windows) with `--source <name> -- <agent-cmd> <args...>`.

### CLI Hooks (macOS / Linux / Windows)
Install only the CLIs the user actually uses, e.g.:
```sh
next-prompt install --only runtime,claude,codex
```
*(Grok reuses Claude Code / Codex hooks automatically.)*

### T3 Code (macOS Experimental only)
Do **not** install or configure T3 Code on Linux or Windows. On macOS, follow the LaunchAgent steps in [`README.md`](../README.md#3-t3-code-macos-experimental) and [`docs/ARCHITECTURE.md`](ARCHITECTURE.md#t3-code-launchagent-模板), ensuring all LaunchAgent and `settings.json` entries use resolved absolute paths under `$NEXT_PROMPT_HOME/runtime/bin/t3-np` and `$NEXT_PROMPT_HOME/runtime/launchers/`.

---

## Step 4: Verify & Report

Run:
```sh
next-prompt version
next-prompt status
```

Confirm all of the following before reporting done:
1. `data dir: ... enabled`
2. Target host shows `configured` (Paseo), `launcher` (Lody), or `installed` (CLI hooks)—not `MISSING`, `BROKEN`, or `disabled (pluginsEnabled=false)`.
3. `provider:` shows the expected provider/base URL with key redacted (`key=default`, `key=config`, or `key=env:...`), and `model:` shows the configured chain.
4. On Windows, optionally confirm `icacls "$env:USERPROFILE\.local\share\next-prompt\config.json"` lists only the current user account.
5. Check `$NEXT_PROMPT_HOME/errors.log` (should be absent or contain no new errors).
6. **Remote Windows OpenSSH caveat**: Processes started via `Start-Process` inside an OpenSSH session are terminated by Windows' Job Object when SSH disconnects. If starting a background service (such as `magpie serve` or `paseo daemon start`) remotely over Windows SSH, spawn it via `Win32_Process.Create` and verify persistence in a **separate** SSH call.

Report concisely to the user:
- Installed binary path & `next-prompt version`
- Configured provider & model chain (never printing secrets) + probe latency
- Which hosts were configured and verified
- Any manual restart or login-autostart action the user still needs to perform
