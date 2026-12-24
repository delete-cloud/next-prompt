# Agent Setup Guide (`next-prompt`)

This runbook is written for AI coding agents (Claude Code, Codex, Antigravity, Devin, OpenCode, Cursor, etc.) installing and configuring `next-prompt` on a user's machine. Follow the steps in order, stay non-interactive, and verify every step.

## Hard Guardrails

- **Never leak secrets**: Never ask the user to pass a raw key via `--api-key` on the command line (it leaks in shell history and process lists), and never print API keys in terminal output or chat replies. Use `--api-key-env <VAR>` or `--api-key-stdin` (or local Magpie's default key).
- **Never run the interactive TTY wizard from an agent shell**: `next-prompt setup` treats a PTY stdin as interactive unless `--api-key-stdin` is set or stdin is redirected (`</dev/null` on Unix; `"" |` on Windows). Always pass explicit flags **and** redirect stdin (or use `--api-key-stdin`).
- **Never pollute live `events.jsonl`**: Do not run synthetic `next-prompt turn` or `next-prompt hook` commands against the user's real `$NEXT_PROMPT_HOME`. Use `next-prompt probe` (in-memory only; never writes to `events.jsonl`) or an isolated temporary `NEXT_PROMPT_HOME`.
- **Minimize host changes**: Use `next-prompt install --only <targets>` when the user asked for a specific host instead of modifying every CLI config on the machine. Never delete `events.jsonl`, `config.json`, or `backups/`; use `next-prompt uninstall [--only ...]` to remove integrations cleanly.

---

## Step 0: Read-Only Reconnaissance

Before changing anything, inspect the target machine (without printing any secret values):

1. **OS & architecture**: `darwin` / `linux` / `windows`, `amd64` / `arm64`.
2. **Existing installation**: Check `next-prompt version` and whether `~/.local/bin` (or `%USERPROFILE%\.local\bin`) is on `PATH`.
3. **Target hosts present**:
   - **Lody**: `~/.lody` (or `$LODY_DATA_DIR`), and whether `lody` is running.
   - **Paseo**: `$PASEO_HOME/config.json` (default `~/.paseo/config.json`) and installed Paseo version (must be **`>= 0.18.1`** for plugins).
   - **Herdr GUI**: `$HERDR_APP_HOME` (default `~/.config/herdr-app`), `herdr-app` on `PATH`, or `/Applications/Herdr.app` (`~/Applications/Herdr.app` on macOS).
   - **Alma**: `~/.config/alma` (plugins in `~/.config/alma/plugins`, or `$ALMA_PLUGINS_DIR`).
   - **CLI hooks**: `~/.claude/settings.json`, `~/.codex/hooks.json`, `~/.config/devin/config.json` (or `%APPDATA%\devin\config.json` on Windows), `~/.gemini/config/hooks.json`.
4. **Available model endpoints** (check existence/names only—never echo key values):
   - **Magpie**: local `GET http://127.0.0.1:3425/v1/models` (2 s timeout), or env vars `MAGPIE_BASE_URL` / `MAGPIE_API_KEY` for a custom-port or remote Magpie gateway.
   - Local/remote **Ollama**: `GET http://127.0.0.1:11434/api/tags` (2 s timeout), or env vars `OLLAMA_HOST` / `OLLAMA_API_KEY`.
   - Built-in provider env var names: `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` / `ANTHROPIC_AUTH_TOKEN`, `DEEPSEEK_API_KEY`, `OPENROUTER_API_KEY`, `GEMINI_API_KEY` / `GOOGLE_API_KEY`, `MOONSHOT_API_KEY`, `ZAI_API_KEY` / `ZHIPU_API_KEY`, `OLLAMA_HOST` / `OLLAMA_API_KEY`.

---

## Step 1: Install the `next-prompt` Binary

Pick the cleanest method available on the host:

### macOS / Linux
- **Homebrew (preferred if modern `brew` is installed)**:
  ```sh
  brew install --cask delete-cloud/tap/next-prompt
  ```
  - *Homebrew version note*: The cask uses declarative `postflight_steps` and GoReleaser v2.19+ cask syntax (requires **Homebrew `>= 7.0.11`**; on older Homebrew releases, use `go install` or the GitHub Releases tarball below).
  - *Third-party tap trust*: Homebrew 7+ may refuse untrusted third-party taps on first use. If prompted, run `brew trust delete-cloud/tap` (with user consent) and retry.
  - *Linuxbrew + Paseo note*: Linuxbrew installs to `/home/linuxbrew/.linuxbrew/bin/next-prompt`, which is outside Paseo plugin's default fallback paths. If Paseo's daemon does not inherit Linuxbrew on `PATH`, set `NEXT_PROMPT_BIN=/home/linuxbrew/.linuxbrew/bin/next-prompt` for the daemon or symlink it into `~/.local/bin/next-prompt`.
- **Go toolchain (`Go 1.21+`)**:
  ```sh
  go install github.com/delete-cloud/next-prompt/cmd/next-prompt@latest
  ```
- **GitHub Releases tarball (works with only `curl` + `tar`, no `gh` CLI needed)**:
  ```sh
  (
    set -eu
    TAG=$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/delete-cloud/next-prompt/releases/latest | awk -F/ '{print $NF}')
    [ -n "$TAG" ] || { echo "failed to resolve latest tag" >&2; exit 1; }
    VER="${TAG#v}"
    OS=$(uname -s | tr '[:upper:]' '[:lower:]')
    case "$(uname -m)" in x86_64) ARCH=amd64 ;; arm64|aarch64) ARCH=arm64 ;; *) echo "unsupported arch" >&2; exit 1 ;; esac
    TAR="next-prompt_${VER}_${OS}_${ARCH}.tar.gz"
    TMP=$(mktemp -d)
    trap 'rm -rf "$TMP"' EXIT
    curl -fsSL "https://github.com/delete-cloud/next-prompt/releases/download/${TAG}/${TAR}" -o "$TMP/$TAR"
    curl -fsSL "https://github.com/delete-cloud/next-prompt/releases/download/${TAG}/checksums.txt" -o "$TMP/checksums.txt"
    (
      cd "$TMP"
      awk -v f="$TAR" '$2 == f { print }' checksums.txt > "$TMP/sum.txt"
      [ -s "$TMP/sum.txt" ] || { echo "checksum entry missing for $TAR" >&2; exit 1; }
      if command -v sha256sum >/dev/null 2>&1; then
        sha256sum -c "$TMP/sum.txt"
      else
        shasum -a 256 -c "$TMP/sum.txt"
      fi
    )
    tar -xzf "$TMP/$TAR" -C "$TMP"
    mkdir -p "$HOME/.local/bin"
    install -m 0755 "$TMP/next-prompt" "$HOME/.local/bin/next-prompt"
  )
  ```
  Ensure `~/.local/bin` is on `PATH` (and export `PATH="$HOME/.local/bin:$PATH"` in the current shell if needed).

### Windows (`amd64` / `arm64`)
- **GitHub Releases zip (preferred)** or **`go install`**:
  1. Resolve the latest release tag via `https://api.github.com/repos/delete-cloud/next-prompt/releases/latest` (field `tag_name`, strip leading `v` for `<ver>`), then download `next-prompt_<ver>_windows_<arch>.zip` and `checksums.txt` from `https://github.com/delete-cloud/next-prompt/releases/download/<tag>/`.
  2. Verify SHA-256 with `Get-FileHash -Algorithm SHA256` against the exact filename line in `checksums.txt` before extracting.
  3. Extract `next-prompt.exe` to `%USERPROFILE%\.local\bin\next-prompt.exe` (also checked automatically by the Paseo plugin even before `PATH`).
  4. Add `%USERPROFILE%\.local\bin` to the Windows **User** `Path` environment variable if missing. Because updating the persistent User `Path` does **not** update the current shell process, also prepend it to `$env:PATH` in the current PowerShell session (or invoke `"$env:USERPROFILE\.local\bin\next-prompt.exe"` directly).

Verify:
```sh
next-prompt version
```

---

## Step 2: Configure Model Provider (`next-prompt setup`)

`next-prompt` needs a **fast, low-latency** model (ideally 1–3 s per turn). Append `:nothink` to request disabled/reduced reasoning tokens where supported by the provider/model, and optionally configure a comma-separated fallback model (`primary,fallback`).

### Case A: Magpie (local `http://127.0.0.1:3425` or remote / custom-port gateway)
1. List available models:
   ```sh
   next-prompt models --provider magpie --all
   ```
   *(For a remote or custom-port Magpie before initial `setup`, export `MAGPIE_BASE_URL` and `MAGPIE_API_KEY` in the shell—never pass raw keys inline on the command line—then run the same command. Once `providers.magpie` is saved in `config.json`, stored values take precedence over env vars until updated by `setup`.)*
2. Probe 2–3 fast candidates (pure in-memory, does not touch `events.jsonl`; `models` prints qualified `<provider>:<id>` IDs, and `probe` accepts optional `--runs <n>` and exits non-zero if unconfigured or all probes fail). Note that `magpie` translates `:nothink` to `reasoning_effort: "none"`—if a proxied upstream model rejects that parameter during `probe` or `setup`, retry without `:nothink`:
   ```sh
   next-prompt probe "magpie:<candidate-1>:nothink" "magpie:<candidate-2>:nothink"
   ```
3. Pick the fastest reliable model (plus an optional fallback) and run non-interactive setup (`setup --provider magpie --model ...` auto-qualifies unqualified model IDs; redirect stdin so PTY shells do not prompt):
   - **Local default Magpie (`http://127.0.0.1:3425`, default key)**:
     ```sh
     # macOS / Linux
     next-prompt setup --provider magpie --model "<primary>,<fallback>" </dev/null
     ```
     ```powershell
     # Windows PowerShell (with next-prompt on current $env:PATH, or substitute the resolved executable path)
     "" | next-prompt setup --provider magpie --model "<primary>,<fallback>"
     ```
   - **Remote, custom-port, or authenticated Magpie**: `next-prompt` never auto-probes a foreign origin and refuses to silently forward ambient `MAGPIE_API_KEY` (or a previously saved key) across origins. Pass `--base-url` together with an explicit credential choice (`--api-key-env <VAR>`, `--api-key-stdin`, or `--clear-api-key` if keyless):
     ```sh
     # macOS / Linux
     next-prompt setup --provider magpie \
       --base-url https://magpie.example.com \
       --api-key-env MAGPIE_API_KEY \
       --model "<primary>,<fallback>" </dev/null
     ```
     ```powershell
     # Windows PowerShell (single line; do not use `\` continuations in PowerShell)
     "" | next-prompt setup --provider magpie --base-url https://magpie.example.com --api-key-env MAGPIE_API_KEY --model "<primary>,<fallback>"
     ```
   - *Auth header note*: Under `magpie` (`chat` protocol), `next-prompt` sends only a single `Authorization: Bearer <key>` header by default—it does **not** send dual `Authorization` + `x-api-key` headers (which some reverse proxies reject with HTTP `403`) unless `--dual-auth` is explicitly passed.

### Case B: Built-in direct provider (env var already set)
Supported built-in providers: `openai`, `anthropic`, `deepseek`, `openrouter`, `google`, `moonshot`, `zai`, `ollama`.
1. Verify the provider's live model IDs instead of guessing (works directly with the provider's env var such as `DEEPSEEK_API_KEY`):
   ```sh
   next-prompt models --provider deepseek --all
   ```
2. Run non-interactive setup (use `--api-key-env <VAR>` or pipe via `--api-key-stdin`; append `:nothink` where supported to reduce latency, and retry without `:nothink` if the upstream endpoint rejects the thinking parameter during probe):
   ```sh
   # macOS / Linux
   next-prompt setup --provider deepseek --api-key-env DEEPSEEK_API_KEY --model "<model-id>:nothink" </dev/null
   ```
   ```powershell
   # Windows PowerShell (with next-prompt on current $env:PATH, or substitute the resolved executable path)
   "" | next-prompt setup --provider deepseek --api-key-env DEEPSEEK_API_KEY --model "<model-id>:nothink"
   ```
*(Because `next-prompt setup` persists credentials into `$NEXT_PROMPT_HOME/config.json` with `0600` on Unix / protected owner-only DACL on Windows, GUI hosts like Lody and Paseo will work even when they do not inherit shell environment variables.)*

### Case C: Custom OpenAI / Anthropic / Gemini-compatible gateway
Supported `--protocol` values: `chat`, `messages`, `responses`, `gemini`.
- If the user has a key in an env var:
  ```sh
  # macOS / Linux
  next-prompt setup --provider custom --protocol chat \
    --base-url https://api.example.com/v1 \
    --api-key-env MY_GATEWAY_KEY \
    --model fast-model:nothink </dev/null
  ```
  ```powershell
  # Windows PowerShell (single line; do not use `\` continuations in PowerShell)
  "" | next-prompt setup --provider custom --protocol chat --base-url https://api.example.com/v1 --api-key-env MY_GATEWAY_KEY --model fast-model:nothink
  ```
- If passing a key without an env var, pipe it over stdin (`--api-key-stdin`, max 8192 bytes, single line) rather than argv (`--api-key-stdin` automatically disables interactive prompts).
- Listing models before initial `setup`: `next-prompt models --provider custom` only reads a custom endpoint already saved in `config.json`. Before first setup, either use the model ID supplied by the user or query the endpoint's protocol-specific list route without duplicating version prefixes:
  - OpenAI-compatible (`chat` / `responses`): `<base-url>/models` if `<base-url>` ends in `/v1` (else `<base-url>/v1/models`), header `Authorization: Bearer <key>`.
  - Anthropic (`messages`): `<base-url>/models` if `<base-url>` ends in `/v1` (else `<base-url>/v1/models`), headers `x-api-key: <key>` and `anthropic-version: 2023-06-01`.
  - Gemini (`gemini`): `<base-url>/models` if `<base-url>` ends in `/v1` or `/v1beta` (else `<base-url>/v1beta/models`), header `x-goog-api-key: <key>`.
- If neither Magpie nor an env var is available, **stop and ask the user** which provider/model they want to use instead of guessing.

Keep `setup`'s default live probe enabled (do not pass `--no-probe` or `--force` unless diagnosing an offline environment). Confirm output shows `Probe OK` and `Saved configuration to ...`.

---

## Step 3: Install Host Integrations (`next-prompt install`)

Available `--only` targets: `runtime`, `lody`, `paseo`, `herdr`, `alma`, `claude`, `codex`, `devin`, `agy`, `t3`. Always include `runtime` alongside `lody`, `paseo`, or `t3` on first install.

### Paseo (`>= 0.18.1`, macOS / Linux / Windows)
1. **Check Paseo version and home directory first**. Resolve `$PASEO_HOME` (default `~/.paseo`). If Paseo is `< 0.18.1`, plugins are not supported—ask the user to upgrade Paseo first (on Windows, `winget upgrade --id Paseo.Paseo -e` upgrades cleanly when installed via winget).
2. Confirm `$PASEO_HOME/config.json` exists (`install` skips Paseo when that file is missing). Materialize runtime assets and register the plugin:
   ```sh
   next-prompt install --only runtime,paseo
   ```
   - `install` backs up `$PASEO_HOME/config.json` into `$NEXT_PROMPT_HOME/backups/` and writes `plugins.next-prompt` (`enabled: true` on first install; preserves an existing `enabled: false` if previously disabled).
   - `install` **never flips global `pluginsEnabled`**. Paseo `>= 0.18.1` defaults `pluginsEnabled` to `false`.
3. With user consent, confirm **both** top-level `"pluginsEnabled": true` and nested `"enabled": true` under `plugins` → `next-prompt` in `$PASEO_HOME/config.json` (or ask the user to enable them in Paseo Settings), then restart the Paseo daemon/app.
   - **Windows PowerShell 5.1 pitfall**: Never write JSON with `Out-File -Encoding UTF8` or `Set-Content -Encoding UTF8` (they prepend a UTF-8 BOM that breaks Node `JSON.parse`). Always use `[System.IO.File]::WriteAllText($path, $json, (New-Object System.Text.UTF8Encoding($false)))`.
4. Verify in `$PASEO_HOME/daemon.log` that Paseo loaded the plugin cleanly:
   - Look for `"pluginId":"next-prompt"` and `"[paseo] Plugin ready"`.

### Lody (macOS / Linux / Windows)
1. Install managed wrappers:
   ```sh
   next-prompt install --only runtime,lody
   ```
   - Automatically wraps managed `devin`, `antigravity`, `kimi-code`, `pi`, and 13 binary-only `acp-bin` agents (including `gitlab-duo`).
   - Remind the user: custom runtime paths manually set in Lody Agent Config bypass managed launchers.
2. **Claude Code in Lody**: Lody already shows Claude Code's native suggestions. Only if the user wants `next-prompt` to replace (or shadow) them, tell the user to set the Claude Code executable override in Lody to `$NEXT_PROMPT_HOME/runtime/launchers/np-claude` (`np-claude.cmd` on Windows; legacy `claude-np` / `claude-np.cmd` aliases are still materialized and tracked in `.manifest.json`); `np-claude` overrides by default, `next-prompt native claude shadow` keeps Claude's own suggestion visible, and `next-prompt native claude respect` makes it a pure pass-through.
3. **Custom / `npx` / `uvx` ACP agents in Lody**: Point the Custom ACP command at `$NEXT_PROMPT_HOME/runtime/launchers/np-acp` (`np-acp.cmd` on Windows) with `--source <name> -- <agent-cmd> <args...>`. (Canonical materialized Lody launchers are `runtime/launchers/lody/devin`, `runtime/launchers/lody/agy`, `runtime/launchers/np-claude`, and `runtime/launchers/np-acp`—with `.cmd` equivalents on Windows; thin backwards-compatible aliases `devin`, `agy`, `claude-np` and `.cmd` equivalents remain materialized in `runtime/.manifest.json`.)

### Herdr GUI (`herdr-app`, macOS / Linux / Windows)
1. Install the bundled mod into `$HERDR_APP_HOME/mods/next-prompt` (default `~/.config/herdr-app/mods/next-prompt`) together with the CLI hooks for any agents the user runs inside Herdr panes, e.g.:
   ```sh
   next-prompt install --only herdr,codex,devin
   ```
   - A bare `next-prompt install` also installs the mod automatically whenever Herdr GUI is detected, and materializes a copy under `$NEXT_PROMPT_HOME/runtime/herdr-mod/`.
   - Hooks write live per-pane snapshots keyed by `HC_TERMINAL_ID` (or `HERDR_PANE_ID`) to `$NEXT_PROMPT_HOME/herdr/state.json`.
2. Remind the user to enable the floating card once in Herdr via the command palette (**Next Prompt: Toggle floating card**, or `herdr-app do mod.open --name next-prompt`); Herdr keeps it enabled across restarts (`keep: true`) without modifying the built-in `main` layout, and hides it completely when idle or paused. Optionally mention the `keys.json` binding `"alt-p": "next-prompt.insert"`.
3. Clean rollback: `next-prompt uninstall --only herdr` verifies `.manifest.json`, removes unmodified managed files and Herdr's generated `gpui-kit.d.ts` / `jsconfig.json`, and preserves any user-edited or extra files.

### Alma (macOS / Linux / Windows)
1. Install the bundled plugin (a bare `next-prompt install` also does this when Alma is detected), then ask the user to restart Alma:
   ```sh
   next-prompt install --only alma
   ```
2. Tell the user what to expect: the suggestion shows in the tools row under the composer, and a click copies it. There is no ghost text or Tab in Alma.
3. Leave ACP agent settings alone. The plugin and CLI hook automatically deduplicate by assistant message ID. If the plugin is inactive or skips the thread, the hook keeps its normal policy. Older Alma builds without ACP turn IDs may still predict twice. See [Alma](HOSTS.md#alma) for limits.
4. Clean rollback: `next-prompt uninstall --only alma`.

### CLI Hooks (macOS / Linux / Windows)
Install only the CLIs the user actually uses, e.g.:
```sh
next-prompt install --only runtime,claude,codex
```
*(Grok reuses Claude Code / Codex hooks automatically. Note: `install` skips `claude`, `codex`, and `devin` if their hook/config JSON file—`~/.claude/settings.json`, `~/.codex/hooks.json`, `~/.config/devin/config.json` (or `%APPDATA%\devin\config.json` on Windows; `uninstall` cleans both)—does not exist yet; initialize `{}` with user consent if setting up a brand-new CLI hook file, using UTF-8 without BOM on Windows.)*

**Claude Code native suggestions**: Claude Code shows its own next-prompt suggestions, so the native policy for `claude` defaults to `respect` for hooks and `install`. A default `next-prompt install` therefore does not add a fresh hook to `~/.claude/settings.json` (it refreshes an existing one, and installs it for Grok compat when Grok is detected and `~/.codex/hooks.json` is absent); prefer `~/.codex/hooks.json` for Grok. Only if the user wants `next-prompt` suggestions for Claude Code CLI turns, run `next-prompt native claude override` (or `shadow` for silent evaluation) and `next-prompt install --only claude`. `next-prompt native` prints the effective policy per source; host adapters such as the Paseo plugin default to `override` unless the host reports `native_suggestions: true`.

### T3 Code (macOS Experimental only)
Do **not** install or configure T3 Code on Linux or Windows. On macOS:
1. Verify which T3 Code app bundle is installed. `bin/np-t3` defaults `NP_T3_APP` to `/Applications/T3 Code (Nightly).app` and loops waiting if that bundle is absent—if the user runs stable `/Applications/T3 Code.app` or a custom bundle path, set `NP_T3_APP` in the LaunchAgent `EnvironmentVariables` (and in the shell when running `np-t3 connect`).
2. Follow the LaunchAgent steps in [`docs/HOSTS.md`](HOSTS.md#t3-code) and [`docs/ARCHITECTURE.md`](ARCHITECTURE.md#t3-code-launchagent-模板), using resolved absolute paths under `$NEXT_PROMPT_HOME/runtime/bin/np-t3` and `$NEXT_PROMPT_HOME/runtime/launchers/t3/{devin,agy}` (legacy aliases `runtime/bin/t3-np` and `runtime/launchers/t3-devin` still work).
3. Rollback note: `next-prompt uninstall --only t3` notes that T3 shares `runtime/` (remove with `--only runtime` once unused) and that any user LaunchAgent at `~/Library/LaunchAgents/local.next-prompt.t3.plist` must be unloaded and removed manually.

---

## Step 4: Verify & Report

Run:
```sh
next-prompt version
next-prompt status
next-prompt doctor --probe
```

Confirm all of the following before reporting done:
1. `data dir: ... enabled` (if `NEXT_PROMPT_DISABLE` is set in the environment, `status` reports `DISABLED (via NEXT_PROMPT_DISABLE)` and `doctor` flags a warning)
2. Target host state matches what was installed:
   - Auto-wrapped Lody agents show `Lody <agent> ... (launcher)` (manual Lody Custom ACP and Claude Code overrides do not print a `Lody ... (launcher)` row—verify those by running a fresh turn).
   - Paseo shows `paseo plugin configured` (note: `status` checks disk config only; confirm runtime loading via `$PASEO_HOME/daemon.log` and a fresh turn).
   - Herdr GUI shows `herdr mod installed` (and `doctor` reports no `modified`, `incomplete`, or `unmanaged` Herdr mod warnings).
   - Alma shows `alma plugin installed`.
   - CLI hooks show `installed` (not `MISSING` or `BROKEN`). For Claude Code under the default policy, `native (respect)` (no hook) or `installed (native=respect; idle for claude)` (kept for Grok compat) is expected; the `native policy:` line shows each source's effective policy.
3. `provider:` shows the expected provider/base URL with key redacted (`key=default`, `key=config`, `key=env:...`, or `key=none` for keyless local endpoints such as Ollama), and `model:` shows the configured chain.
4. On Windows, optionally confirm `icacls "<resolved-data-dir>\config.json"` (default `%USERPROFILE%\.local\share\next-prompt\config.json`) lists only the current user account.
5. Check `$NEXT_PROMPT_HOME/errors.log` (should be absent or contain no new errors).
6. **Remote Windows OpenSSH caveat**: Processes started via `Start-Process` inside an OpenSSH session are terminated by Windows' Job Object when SSH disconnects. If starting a background service (such as `magpie serve` or `paseo daemon start`) remotely over Windows SSH, spawn it via `Win32_Process.Create` and verify persistence in a **separate** SSH call.

Report concisely to the user:
- Installed binary path & `next-prompt version`
- Configured provider & model chain (never printing secrets) + probe latency
- Which hosts were configured and verified
- Any manual restart or login-autostart action the user still needs to perform
- Clean rollback note: `next-prompt uninstall --only <host>` reverts that host's integration while keeping shared `runtime/` for other hosts; pass `runtime` (`next-prompt uninstall --only runtime,<host>` or `next-prompt uninstall`) once no remaining host integration depends on `runtime/`. `events.jsonl` and `config.json` are preserved.
