# Changelog

All notable changes to `next-prompt` are documented in this file.

## [v0.3.0] - 2026-12-25

### New Features
- **[Alma](https://github.com/yetone/alma) support on macOS, Linux and Windows (#34, #35)**: After each reply, the suggestion appears in the tools row under the composer. Click it to copy, then paste. Alma gives plugins no way to write into the composer, so there is no ghost text or Tab.
  - **Install**: Run `next-prompt install` (when `~/.config/alma` exists) or `next-prompt install --only alma`, then restart Alma. `install --refresh` and `update --apply` do not add new hosts, so run this once after upgrading. `status`, `doctor`, `uninstall`, the Web UI and Paseo Settings also cover the plugin.
  - **What it reads**: The branch on screen, without subagent transcripts or messages Alma sends by itself, plus the Git status of local projects. It needs Alma's `chat:read` permission. The plugin makes no predictions in incognito conversations, but an ACP agent's own CLI hook still can.
  - **One prediction per turn**: If an ACP agent in Alma also has next-prompt's CLI hooks, the plugin goes first and the hook takes over when the plugin is missing, disabled or skips the conversation. Older Alma builds without ACP turn IDs can still predict twice.
  - See [Alma in the host guide](docs/HOSTS.md#alma) for all limits.

### Tests
- **Paseo turn tests (#24)**: Removed stub file and timing races that made `test_paseo_turn.mjs` fail intermittently.

## [v0.2.10] - 2026-12-21

### New Features
- **Unified model list and global skip-reasoning toggle (#29)**:
  - Replaced the separate single-model dropdown and Custom/fallback chain mode in both the **Paseo plugin** and **embedded Web UI (`next-prompt ui`)** with one ordered `Models` list (`1 Primary`, `2 Fallback`, ...), a bounded scrollable searchable picker modal (`Use "<typed ID>"` pinned at top, `:nothink` stripped on input, already-used items marked and disabled), and one global **Skip reasoning** switch for the whole chain. Mixed saved `:nothink` configurations remain untouched until toggled.
- **`en` / `zh-CN` internationalization for Paseo plugin and Web UI (#31)**:
  - Added native Paseo translations (`paseo-plugin/client/i18n.ts` via `defineTranslations` / `useTranslation`, 160 keys with strict placeholder parity) and `paseo-plugin/OVERVIEW.zh-CN.md`, both embedded into the release binary.
  - Added `cmd/next-prompt/webui/i18n.js` (`/i18n.js`) with `navigator.language` auto-detection and a CSP-safe `EN / 中文` switcher persisted in `localStorage`. Model IDs, `:nothink`, CLI commands, env vars, and raw CLI output remain untranslated.

### Performance
- **Prompt cache hit-rate tuning (#28)**:
  - Raised `contextColdResetTTL` from `45m` to `2h`, narrowed the rebase window (`ContextMinTurns`) from `4` to `2`, and capped `git status` context at `10` lines (`gitStateMaxLines`: `25` → `10`).

### UI & Licensing
- **Paseo Settings polish (#27)**: Added status pills, full-width stacked text fields, and cleaner probe output formatting.
- **License**: Switched project license to `MITNC-1.0`.

## [v0.2.9] - 2026-12-20

### New Features
- **Verified standalone self-update (`next-prompt update --apply [--json]`) (#25)**:
  - Added `next-prompt update --check --json` (read-only) and `next-prompt update --apply [--json]` for `standalone` binaries. `--apply` downloads `checksums.txt` and the platform release archive from trusted GitHub Release hosts, verifies SHA-256 download integrity, extracts the exact binary with bounded decompression and duplicate/symlink rejection, acquires a fail-closed cross-process `update.lock`, verifies executable identity before and after staging, replaces the executable (atomic rename on macOS/Linux; `.np-old-<16hex>` backup-and-swap on Windows with tracked disposable-backup cleanup), and runs `next-prompt install --refresh` with the new binary. Homebrew and `go install` installations remain command-guided.
- **Manual update & integration refresh controls in Web UI (`next-prompt ui`) and Paseo Settings (#25)**:
  - Added explicit **Check for updates**, conditional **Refresh integrations** (shown on refreshable runtime/Herdr drift), conditional **Update now** (standalone only), and **Copy command** controls in both the embedded browser UI (`/api/update/check`, `/api/update/apply`, `/api/refresh`) and the Paseo plugin (`next-prompt.settings.check_update`, `apply_update`, `refresh_integrations`). Zero automatic network calls on page load.

### Bug Fixes
- **Accurate `install --refresh` status reporting (#23)**: Report unchanged targets as `up to date` instead of `refreshed`.
- **Web UI active provider badge alignment (#25)**: Prevent the `active` pill badge in the Providers sidebar from stretching vertically when a provider name wraps to two lines (`cmd/next-prompt/webui/app.css`).

## [v0.2.8] - 2026-12-18

### Bug Fixes
- **Keep Codex hooks trusted across upgrades (#21)**: Codex keys each hook's `trusted_hash` in `~/.codex/config.toml` by its group index in `hooks.json`. `install` / `install --refresh` used to remove the next-prompt group and append it again, which moved it (and any hook listed after it) to a new index, so Codex silently skipped hooks it had already trusted. The next-prompt group is now updated in place (`upsertHookGroup`), and a same-path upgrade leaves `hooks.json` byte-for-byte unchanged.
- **Codex trust hint**: When `hooks.json` changes or `config.toml` has no `trusted_hash` for the next-prompt `UserPromptSubmit` / `Stop` hooks, `install` prints a note to run `/hooks` in Codex (read-only check in `internal/install/codex_trust.go`; trust is never bypassed). `docs/HOSTS.md` documents the trust flow.

## [v0.2.7] - 2026-12-18

### Herdr
- **Single auto-hiding floating card (#18)**: Replaced the docked bar plus floating window with one compact card that follows the Herdr theme and shows the suggestion (single line, full text on hover), a faint source tag, **Insert** and **×**. It renders nothing while idle, after Insert or Dismiss, or while paused, so the "waiting for turn" / "paused" placeholders are gone. The built-in `main` layout is read-only, so the card is a `keep: true` overlay window (`key: "next-prompt-card"`) instead of a `place: "bottom"` dock; a personal layout can mount it as a native `floating` block instead.
- **`install` opens the card, `uninstall` closes it (#18)**: When Herdr is running, `install`, `install --only herdr` and `install --refresh` open the card once (checking `herdr-app status` first, because `mod.open` toggles), and `uninstall` closes it before removing the mod files so Herdr keeps no stale overlay. Without a running Herdr or `herdr-app` the install still succeeds and prints the one-time manual step.

### Paseo
- **Leaner Settings model picker and save actions (#19)**: Ready providers fetch their model list automatically into one **Model** dropdown that includes the configured model; a **Custom / fallback chain…** entry reveals the free-form field, and a **Disable reasoning (:nothink)** switch replaces typing the suffix. Saving is one **Save** action that probes first; **Save without testing** appears only after a failed probe.

### Docs
- **Quick Start lists `next-prompt ui` next to `setup` (#17)**, and `docs/HOSTS.md` now describes the Herdr card accurately.

## [v0.2.6] - 2026-12-18

### Bug Fixes
- **Drop cross-session style-sample copies (`style_copy`) (#15)**: Filtered predictions that verbatim-copy a rendered `<style_samples>` entry containing non-generic identifiers (repositories, branches, hosts, paths) absent from the current session's grounding context (`isStyleSampleCopy` in `internal/engine/filter.go`, `contextParts.StyleSamples` / `groundingText` in `internal/engine/context.go`), while continuing to allow generic go-aheads, workflow words, and single-segment slash commands; added unit tests in `internal/engine/style_copy_test.go` and documented `style_copy` in `docs/ARCHITECTURE.md`.

## [v0.2.5] - 2026-12-18

### New Features
- **Browser settings UI: `next-prompt ui` (#13)**:
  - Added a local browser page for configuring providers, API keys, base URL, protocol, model chain (with live model listing), live probe, the Claude native policy and pause/resume on macOS, Linux and Windows. It is embedded in the binary (plain HTML/JS, standard-library `net/http` + `embed`), so the `CGO_ENABLED=0` cross-builds are unchanged.
  - Reuses the Paseo Settings CLI contract (`status --json`, `setup --api-key-stdin`, `models --json`, `probe`, `native`, `on`/`off`) by re-running the same binary: API keys only travel over stdin and are never returned to the page.
  - Binds `127.0.0.1` only and requires a one-time token from the printed URL fragment on every request, with `Host` / `Origin` / `Sec-Fetch-Site` checks against DNS rebinding and cross-site requests and a strict CSP. Exits about 30 seconds after the page closes or after 3 minutes idle; `--port <n> --no-open` supports `ssh -L` forwarding for remote hosts.
  - Added `tests/test_webui_logic.mjs` (also on Windows CI), which keeps the provider list in sync across the web UI, the Paseo panel and `setup`.

## [v0.2.4] - 2026-12-18

### Bug Fixes
- **Paseo plugin RPC method naming (#11)**: Renamed `next-prompt.settings.nativeClaude` → `next-prompt.settings.native_claude` and `next-prompt.settings.listModels` → `next-prompt.settings.list_models` to match Paseo SDK's `/^[a-z][a-z0-9._-]*$/` `defineRpc` validator (fixing plugin load failure on Paseo 0.19.1), and added a static contract check in `tests/test_paseo_turn.mjs`.

## [v0.2.3] - 2026-12-17

### New Host Integrations & Settings UI
- **Herdr GUI (`herdr-app`) mod & per-terminal suggestions (#6)**:
  - Bundled the `herdr-mod` extension (`mod.json`, `main.js`, `logic.js`, `OVERVIEW.md`) with docked/floating suggestion overlays, paste-without-Enter insertion (guarded clipboard capture/restore), per-terminal isolation (`herdr/state.json`), and `off`/`on` pause sync.
  - Added `--terminal <id>` filtering on `last` and `paste`, `herdr` install/uninstall target (`next-prompt install --only herdr`), and `status` / `doctor` diagnostics for the Herdr mod.
- **Paseo plugin native Settings GUI (#7)**:
  - Added a native Paseo Settings screen (`paseo-plugin/client/settings.tsx`, `server/settings.ts`) for configuring provider, API key (with `secureTextEntry` and redacted key source display), base URL, model chain, live probe, and pause/resume directly from desktop and mobile Paseo clients.
  - Added read-only `next-prompt status --json` and `next-prompt models --json` (redacting secrets and reporting provider key provenance) backing the Paseo Settings UI.

### Asset Lifecycle, Drift Detection & Explicit Update Check
- **Offline 3-way drift detection & `install --refresh` (#9)**:
  - Extended `runtime/.manifest.json` and `herdr-mod/.manifest.json` with `version` and `exe` metadata, classifying `runtime/` (`current`, `outdated`, `exe_mismatch`, `modified`, `incomplete`, `unmanaged`) and `herdr-mod/` (`outdated`) strictly offline and read-only in `status`, `status --json`, and `doctor` (warnings only, exit code `0`).
  - Added `next-prompt install --refresh` to update only already-installed managed integrations in place without enabling unconfigured hosts, flipping `lody_launchers`, or editing `~/.paseo/config.json` (rejected on `uninstall` with exit code `2`).
  - Added descriptor-pinned Unix (`openat`/`unlinkat` + `O_NOFOLLOW`) and handle-pinned Windows (`FILE_LIST_DIRECTORY` + `GetFinalPathNameByHandle` + `FileDispositionInfo`) obsolete asset pruning that preserves locally modified files, handles case-only renames on case-insensitive filesystems, and supports symlinked `NEXT_PROMPT_HOME`.
- **Explicit read-only update check (`version --check` / `update [--check]`) (#9)**:
  - Added strictly opt-in, zero-write release checking via a single same-origin `HEAD /releases/latest` redirect (stable SemVer only), detecting install method (`homebrew`, `go-install`, `standalone`) and printing exact upgrade + `next-prompt install --refresh` commands.

### CI & Documentation
- **CI & Docs (#4, #5, #8)**:
  - Routed trusted same-repo macOS CI runs to the self-hosted macOS ARM64 runner (`macos-latest` retained for fork PRs), added `gofmt -l .` lint gate and `workflow_dispatch`, and fixed `tests/fake_model.py` loopback hostname lookup latency on macOS.
  - Updated `README.md`, `docs/HOSTS.md`, and `docs/REFERENCE.md` for Herdr GUI, Paseo Settings, `install --refresh`, `version --check`, and `update [--check]`.

## [v0.2.2] - 2026-12-16

### Security & Integrity Hardening
- **Runtime credential ↔ endpoint origin binding**: Saved built-in provider API keys now bind to their approved `base_url` origin on save (`setup`) and at runtime (`internal/llm.Resolve`), refusing cross-origin `*_BASE_URL` redirects on saved keys and stopping non-default endpoints from silently absorbing built-in ambient environment keys across `predict`, `models`, `probe`, `judge`, and `setup`.
- **Symlink & hard-link protection for data and toggle files**: Unified `openRegularLocked` (`Lstat` + `SameFile` + `SingleLinkRegularFile`) across `events.jsonl`, `eval.jsonl`, `errors.log`, and `worker.log`; added `SingleLinkRegularFile` checks in `WriteEvents` and `Prune`; hardened `Toggle` (`disabled`, `notify`) with exclusive creation (`CreatePrivateFileExclusive`) without `O_TRUNC`.
- **Fail-closed Lody original-binary protection & runtime TOCTOU verification**: Validated replacement entries (`verifyValidLodyReplacement` — PE `MZ` header on `.exe`, regular executable on Unix), preserved `.next-prompt-orig` on missing/corrupt Windows sidecars or anomalous targets, atomically staged valid Unix in-place repairs with rollback, and re-verified pre-checked file identity + SHA-256 right before replacing materialized runtime assets (`runtime_assets.go`).
- **AGY hook per-entry ownership**: `rewriteHooks` now strips only owned entries inside `next-prompt`, `np-shadow`, and `hooks` rather than deleting whole top-level keys, preserving foreign user hooks and refusing unknown shapes.

### Session Isolation, Adapters & Lifecycle Fixes
- **Composite `(source, sid)` session isolation**: Scoped history turns, prefix-cache pins, `MovedOn` stale checks, `LatestSuggestion`, `report`, `replay`, and `judgeContexts` by normalized `(source, sid)` and prevented cross-turn correlation for empty/`"unknown"` session IDs.
- **Immediate `off` / policy abort for adapters & Claude shim**: Wired live pause and `native_suggestions` policy checks (`PredictionAbort`) into `handleAdapterEnd` (Paseo `turn`) before primary call, fallback, delivery, and persistence; froze pause admission state on Claude shim turns at `readInput` so turns started under `off` never persist or predict after `on`; conservatively passed through unlinked native `prompt_suggestion` notifications in `shadow` mode.
- **ACP process exit, hook dedupe, HTTP 200 fallback & T3 isolation**:
  - Ran `cmd.Wait()` concurrently with stdout pumping in `acp_process.go` with a bounded 300ms post-exit drain window so grandchildren inheriting stdout cannot hang the proxy.
  - Scoped 20s hook dedupe to host event IDs / turn boundaries so repeated short prompts (e.g. `"继续"`) across distinct turns are never swallowed.
  - Treated HTTP 200 normal completions with no usable text as fallback-eligible protocol errors across all 4 protocols (preserving `"NONE"`, refusals, and truncation).
  - Isolated T3 Code's `REGISTRY` per ACP adapter instance (`WeakMap` + per-connection 256-entry LRU, non-enumerable `Symbol` scope tag invisible to wire JSON) across both unminified and minified Nightly bundles, and switched `bin/np-t3` to direct `exec` in the background subshell so `$!` tracks the real service PID with zero orphans.

### Evaluation, Setup, Platform & Packaging Fixes
- **`style_seed.json` provenance & judge cache isolation**: Stored structured `{text, sid, ts}` seed entries (reading legacy string arrays transparently for live use), excluded `ignored` sessions at both seed and read time, enforced `ts <= before` (skipping provenance-less legacy seeds) during historical `replay`, and keyed `eval.jsonl` judge cache entries by effective provider, model, and secret-free canonical endpoint.
- **`setup`, CLI flags, macOS clipboard & release archives**: Included initial `model` snapshot in `setup` CAS conflict detection; bound interactive numbered model selection directly to the chosen provider; upgraded macOS `Paste` to zero-CGO JXA (`NSPasteboard`) multi-type capture/restore guarded by `changeCount`; enforced strict boolean parsing for `acp-shim --always=<val>` and finite positive validation for `--max-age`; bundled `docs/*.md` and `docs/assets/*` in `.goreleaser.yaml` release archives.

## [v0.2.1] - 2026-12-15

### CLI & Documentation
- **Grouped CLI help & per-command flag isolation**:
  - Replaced the flat single-line command listing in `next-prompt --help` / `next-prompt help` with 5 workflow-oriented groups (*Setup & Integrations*, *Daily Controls*, *Models & History*, *Evaluation & Maintenance*, and *Host Adapters & Internal*).
  - Added per-command help (`next-prompt help <command>`, `next-prompt <command> --help`, `next-prompt <command> -h`, plus `help help` / `help --help`) with flags, defaults, and examples across all 30 commands.
  - Replaced the shared global `flag.FlagSet` with dedicated per-command flag parsers so invalid flags fail cleanly with exit code `2` while proxy commands (`claude-shim --help` / `np-claude --help`, `np-acp <agent> --help`) continue forwarding child arguments untouched (`next-prompt help claude-shim` shows shim help).
- **Human-readable `README.md` overhaul & dual-theme SVG assets**:
  - Redesigned `README.md` into a concise, scannable English homepage (~10 KB / 190 lines) with GitHub-safe light/dark SVG wordmark (`docs/assets/logo-{light,dark}.svg`) and interactive composer preview (`docs/assets/preview-{light,dark}.svg`), collapsible advanced setup sections, and a Mermaid workflow diagram.
  - Split full host setup details and complete CLI/env/policy/troubleshooting reference into `docs/HOSTS.md` and `docs/REFERENCE.md`, updated `docs/AGENT_SETUP.md` and `docs/ARCHITECTURE.md`.

### Architecture & Legacy Cleanup
- **Layered `internal/` package decomposition (zero new dependencies)**:
  - Split the flat 41-file `cmd/next-prompt` `package main` into a strict acyclic dependency graph: `internal/platform`, `internal/llm`, `internal/store`, `internal/install`, `internal/engine`, `internal/eval`, `internal/shim` (plus test-only `internal/testutil`), trimming `cmd/next-prompt/main.go` to 97 lines with unit tests co-located per package (`284` top-level Go tests / `794` subtests passing under `-race`).
- **Removed obsolete root `next_prompt.py` forwarding shim**:
  - Deleted the legacy repository-root `next_prompt.py` script (and its `.gitignore` entry). Users with old `python3 next_prompt.py hook` entries can re-run `next-prompt install` to migrate them automatically (`install` retains legacy hook recognition).
  - Kept all materialized `runtime/` compatibility aliases (`claude-np`, `agy`, `devin`, `t3-devin`, `bin/t3-np`, and Windows `.cmd` equivalents) with a documented deprecation plan for `v0.3.0` / `v1.0.0`.

## [v0.2.0] - 2026-12-14

### Highlights & Layout Changes
- **Unified `bin/` & canonical materialized runtime launchers (with backwards-compatible aliases)**:
  - Removed 6 redundant legacy scripts from the repository `bin/` directory (`bin/agy`, `bin/claude-np`, `bin/devin`, `bin/np-acp`, `bin/t3-devin`, `bin/t3/agy`) and renamed the single embedded T3 launcher to `bin/np-t3` (hardened with POSIX symlink resolution, sentinel-framed `zsh -lic` `PATH` extraction, `t3 pair` exit-code preservation, and prompt crash exit + sleeper reaping).
  - Canonical materialized paths under `$NEXT_PROMPT_HOME/runtime/` are now `launchers/{np-acp,np-claude,lody/agy,lody/devin,t3/agy,t3/devin}` and `bin/np-t3` (Windows: `launchers/{np-acp.cmd,np-claude.cmd,lody/agy.cmd,lody/devin.cmd}`). Thin manifest-tracked compatibility aliases (`claude-np`, `agy`, `devin`, `t3-devin`, `bin/t3-np`, and Windows `.cmd` equivalents) remain materialized so existing Lody, T3, and LaunchAgent setups keep working without manual edits.
  - Multicall `argv[0]` dispatch (`main.go`) recognizes both `claude-np` and canonical `np-claude` (`.exe`) on Unix and Windows; `status` derives displayed launchers directly from `runtime_assets.go` and labels `np-claude` as `Claude shim`.
- **Stricter, fail-loud CLI contracts**:
  - `next-prompt models` now prints qualified `<provider>:<id>` identifiers, supports substring filtering on qualified IDs, and prints a `--all` hint when output is filtered. `model` / `judge` validate configured protocols and base URLs locally via `validateConfiguredModel` and refuse syntax/config errors instead of silently persisting broken IDs.
  - `next-prompt probe` exits non-zero when unconfigured or when all probes fail; `setup` and `doctor --probe` reject `empty`, `truncated`, and `error_text` responses (with `doctor --probe` warning on `fallback_from`).
  - User-facing read-only CLI commands (`status`, `report`, `replay`, `models`, `model`, `probe`, `native`, `history`) fail loudly on corrupt `config.json` without creating `errors.log`; `doctor` validates configured model targets even without `--probe` and reports `shadow_cap` hits alongside `daily_cap`; `status`, `doctor`, and `on` surface `NEXT_PROMPT_DISABLE` pauses clearly; `--days`, `--limit`, `--show`, and `--runs` share strict validation across commands.

### Security, Cross-Platform & Core Fixes
- **Windows memory safety, DACL & UX hardening**:
  - Fixed a Go GC use-after-free hazard in `platform_windows.go:createPrivateFileExclusive` using `runtime.KeepAlive(user)`, `sd.ToSelfRelative()`, and `runtime.KeepAlive(acl/relSD)` across `ACLFromEntries` and `CreateFile`.
  - Added `hideChildWindow` (`CREATE_NO_WINDOW` + `HideWindow`) for background `git`, `recall`, and `powershell` spawns on Windows to prevent console window flashes.
  - Unified `stagedFile` (`0600`) onto `createPrivateTempFile` (owner-only DACL on Windows), unified `acquireLock` across all 6 exclusive-lock sites, and consolidated path equality / Win32 long-path helpers into `platform*.go`.
  - Normalized Windows `PATHEXT` suffixes (`.exe`, `.cmd`, `.bat`, `.com`) in `np-acp` source derivation and `npx` cache wiring, and added `-h` / `--help` handling to `np-acp`.
- **Symlink- & hard-link-safe bounded diagnostic logs + LLM transport cap**:
  - Bounded `errors.log` and `worker.log` at 1 MiB (trimming in place to 256 KiB under exclusive lock) while rejecting symlinks, non-regular files, TOCTOU swaps, and multiply hard-linked files (`Nlink != 1` / `NumberOfLinks != 1`); `status` reads only a 64 KiB tail of `errors.log`.
  - Clamped `internal/llm` `normalizeConnectTimeout` floor to `100ms` to prevent unbounded `*http.Transport` pool accumulation on sub-10ms fallback budgets.
  - Linux and Windows `paste` now record `accepted` (matching macOS), and Linux `paste` avoids leaking open `stderr` pipes to forked `xclip`/`xsel`/`wl-copy` daemons.
- **Wire, filter, context & evaluation accuracy**:
  - Split generic streaming JSON scanning into `wire_json.go` and Claude transcript recovery into `claude_transcript.go`; decomposed `runSetup` into cohesive helpers and fixed interactive `BaseURLEnv` reset + scheme-less `OLLAMA_HOST` formatting.
  - Marked truncated model responses with unclosed `<next>` tags as `"truncated"`; hardened `claudeShim.write` with `outputClosed`/`outputErr` latching, persisted `prediction_alt` `"delivered"` only after stdout writes succeed, added contiguous-subslice + boundary-CRLF resumed-session deduplication, and preserved `s.assistant` across `tool_use`-only frames.
  - Refined `filter.go` (`hasMultipleSentences` coding/CLI prompt exclusions, exact matching-pair quote/backtick stripping in `cleanModelText`, `[①-⑨]`/`(1)` option replies & bold option lists, URL-safe trailing-window `agentAsks`, curly apostrophe & uncontracted `agentVoice`, `clip(..., 0)`) and `<style_samples>` hygiene.
  - Fixed `judge.go` verdict word boundaries (`\b(?:SAME|PARTIAL|DIFFERENT)\b`), fallback continuation on empty/unparseable replies, `"stale"` exclusion, and `judgeContexts` prompt clearing; added reverse exposure-bias tracking (`altExposed`) in `report` and delivered-alt exclusion in `replay --scope shadow`.
- **Install, Paseo plugin, T3 adapter & CI/Release**:
  - Fixed `paseo_install.go` symlink / Windows-case `uninstall` deadlock, added actionable `uninstall --only t3` guidance, suppressed `grok` no-op noise, and made `backups/` directory creation lazy.
  - Hardened `paseo-plugin` with `agent.close.after`/`agent.archive.after` cleanup, monotonic `nextGen` tokens across close/reopen, Unix `-child.pid` process-group `SIGKILL` escalation even after cooperative leader exit, `coreEnv()` stripping `NEXT_PROMPT_SHIM`, and pruned `package-lock.json` from 321 packages (150 KB) to 21 packages (10 KB).
  - Hardened `t3-adapter/hook.mjs` (cross-platform `alert()` + AppleScript control-char sanitization) and `t3-adapter/patch.mjs` (256-entry LRU `sessions` cap, CRLF unminified anchors, comment-aware statement-boundary lexer).
  - Fixed `.github/workflows/ci.yml` POSIX `sh -n` loop (previously checked only the first script) and added `tests/test_t3_patch.mjs` to Windows CI; added full `sh tests/run.sh` + shell lint to `release.yml`; hardened `.github/scripts/test-windows-e2e.ps1` (Devin `cmd.exe` execution + env restoration); removed duplicate `raycast/templates/paste-next-prompt.sh.in`.

### Tests & Documentation
- Reorganized all 11 milestone/version-named Go test files (`g1`/`p0`/`p1`/`p2`/`audit`/`v018`/`v019`) into domain-aligned `*_test.go` suites (`0` tests dropped, `+62` new Go tests; `282` total across `cmd/next-prompt` and `internal/llm`).
- Renamed `tests/go-claude/` to `tests/claude/`, dropped ~240 lines of dead Python-core test branches, hardened `tests/run.sh` env scrubbing & fake-model isolation, and expanded `tests/test_paseo_turn.mjs` and `tests/test_t3_patch.mjs`.
- Synced `README.md`, `docs/AGENT_SETUP.md`, `docs/ARCHITECTURE.md`, and `paseo-plugin/OVERVIEW.md` with canonical launcher paths, complete CLI commands/flags, environment variables, and history/cache semantics.

## [v0.1.9] - 2026-12-14

### Fixes
- **Windows E2E isolation & dual-path Devin uninstall**:
  - `.github/scripts/test-windows-e2e.ps1` now clears `NEXT_PROMPT_LODY_RUNTIMES`, `NEXT_PROMPT_LODY_ACP_BIN`, `NP_SHADOW_LODY_RUNTIMES`, and `NP_SHADOW_LODY_ACP_BIN` so developer-shell overrides cannot target real host Lody runtimes during tests.
  - `next-prompt uninstall` on Windows now removes owned Devin hooks from both `%APPDATA%\devin\config.json` and legacy `~/.config/devin/config.json` when both exist (while preserving non-owned entries).
- **Resumed-session prompt-cache stability & transcript matching precision**:
  - `claude-np` (`claude_wire.go`) scans `~/.claude/projects/*/<sid>.jsonl` once per session, extracts strictly pre-session prompts anchored to observed turn UUIDs (or observed local prompt sequence when entries lack UUIDs) so overlapping future turns cannot leak into Turn 1 or cached history, and prepends that cached prefix directly across Turn 2+ without rescanning disk or recomputing suffix overlaps (preserving `prefix_anchor` even across repeated prompts like `"继续"`).
  - Tightened `sameTurnPrompt` (`context.go`) to symbol-preserving cleaned equality with exact original-length + head/tail parity for `hook.go` `clip(p, 500, 300)` worker payloads (including prompts `>4,020` runes) so distinct prompts like `"Use C"` vs `"Use C++"` or shared 60-rune prefixes cannot collide.
- **ACP oversized-frame ID symmetry & `initialize` native capability respect**:
  - Unified `acpID` and `acpIDKey` (`acp_wire.go`) with exact canonical keys up to `4,096` bytes and zero-allocation streaming SHA-256 correlation above that limit (plus fail-closed native respect for untrackable `initialize` requests) so long IDs (255-char, 5,000-byte, and multi-KB Unicode-escaped IDs) correlate symmetrically across normal and `>2 MB` frames without leaking `s.pending` or bypassing native suggestions.
  - `inspectOversizedJSON` now decodes worst-case `\uXXXX`-escaped routing keys (up to 256 raw bytes) and inspects `result.agentCapabilities._meta.lody.promptSuggestions` without allocating huge payloads, honoring `respect` / `shadow` / `override` identically to normal `initialize` responses.
- **Filter & doctor accuracy**:
  - Tightened `assistantOffersOptions` (`filter.go`) to require explicit choice cues or an enumerated option list paired with a question so bare non-choice questions (e.g. `"What happened?"`) do not allow arbitrary single-letter/digit replies.
  - `next-prompt doctor` now distinguishes owned legacy Paseo plugin paths (recommending `next-prompt install --only paseo`) from unmanaged custom directories (advising manual `~/.paseo/config.json` migration instead of a command that fails ownership checks).

### Docs & Tests
- Updated `README.md`, `docs/AGENT_SETUP.md`, and `docs/ARCHITECTURE.md` to reflect `v0.1.5`–`v0.1.9` (`13` binary-only ACP Registry agents including `gitlab-duo`, Windows `%APPDATA%\devin\config.json`, `doctor` / `prune` / prompt-cache metrics, `native_suggestions` in `claude-shim`, HTTP keep-alive transport pooling, and minified T3 bundle support).
- Added `cmd/next-prompt/v019_fixes_test.go` and expanded `.github/scripts/test-windows-e2e.ps1` with dual-path Devin uninstall checks.

## [v0.1.8] - 2026-12-14

### Highlights
- **Lower prediction latency & cleaner prompt-cache pinning**:
  - Pooled `http.Transport` instances by `ConnectTimeout` in `internal/llm/client.go` with TCP/TLS keep-alive reuse instead of cloning and closing idle connections per request (saving TCP+TLS handshakes on direct HTTPS providers in long-lived shims).
  - Fixed `claude-np` Turn 1 → Turn 2 `prefix_anchor` flip (`context.go` only adopts transcript turns when strictly longer than local history while preserving local turn IDs; `claude_wire.go` stops rescanning `~/.claude/projects/*` once a session has 2+ completed turns).
- **Windows durability, Devin hooks & cross-platform host detection**:
  - `install` now targets `%APPDATA%\devin\config.json` on Windows (with legacy `~/.config/devin/config.json` fallback).
  - Shortened install backup basenames (`<base>-<sha1[:8]>`) and added Win32 `\\?\` extended-length path normalization in `platform_windows.go`, plus `replaceFile` / `readFileShareDelete` retries on `config.json` and Lody launcher replacements.
  - Added env-based host detection fallback in `host.go` for headless Linux Lody (`LODY_SESSION_ID` / `LODY_WORKSPACE_SESSION_ID`), Paseo (`PASEO_TERMINAL_ID`), and Herdr / `herdr-app` (`HERDR_ENV`, `HERDR_PANE_ID`, `HC_TERMINAL_ID`, `TERM_PROGRAM=herdr`).
- **T3, ACP & Lody Nightly compatibility**:
  - Added an async `'error'` listener on `spawn(...)` in `t3-adapter/hook.mjs` so missing notifier binaries cannot crash T3 Code, and trimmed Windows CRLF `\r` in `t3-adapter/patch.mjs` syntax diagnostics.
  - Added `inspectOversizedJSON` handling to `acpProxy.fromAgent` so `>2 MB` agent responses cleanly retire `pending` entries without leaking.
  - Added `gitlab-duo` (`duo-*-*`) to `lodyRegistryCommand` and updated `tests/lody_probe.mjs` + `tests/test_lody_registry.py` for Lody Nightly `0.122+`.
- **Signal quality, filters & diagnostics**:
  - Suppressed predictions after `[Lody] This message was sent by another agent...` inter-agent messages (`inter_agent`, 0 model calls) while classifying `The results returned by delegated work follow.` as `machine` without suppressing predictions.
  - Refined `filter.go` to allow GitHub issue/PR refs (`#714 ...`), user status phrasing (`我已经重新登录过了...`), and option-prompted single-choice replies (`A`/`1`).
  - Annotated Tab-accept exposure bias in `report` head-to-head model comparisons, added a non-fatal `doctor` warning for legacy non-`runtime/` Paseo plugin paths, and removed the implicit 30-day cutoff when inspecting a stored `replay --run <id>`.

### Tests
- Isolated ambient `PASEO_HOME`, `APPDATA`, `LOCALAPPDATA`, `NEXT_PROMPT_T3_STATE`, and `LODY_DATA_DIR` across Go tests, `tests/run.sh`, and `.github/scripts/test-windows-e2e.ps1`, and added full regression suites (`v018_install_win_test.go`, `v018_runtime_host_test.go`, `v018_eval_filter_test.go`).

## [v0.1.7] - 2026-12-13

### Highlights
- **Prompt cache visibility in CLI**:
  - `next-prompt status`, `report`, and `replay` now surface prompt-cache hit rates and average uncached input tokens (all-time and last 24h in `status`, per-bucket breakdown and summary in `report`, and per-model comparison columns in `replay`).
- **Minified T3 Code bundle support & syntax safety**:
  - `t3-adapter/patch.mjs` now detects and patches minified rolldown T3 Code Nightly server bundles without hardcoded minified identifiers, while preserving legacy unminified bundle support.
  - Added statement-list boundary validation and ESM syntax checking (`node --input-type=module --check`) before accepting patched bundles, rejecting braceless `if/else` control-flow anchors unchanged.
- **Hardened lifecycle, storage, native policy, and replay correctness (15 audit fixes)**:
  - **Windows launcher upgrade safety**: native Windows `.exe` launcher upgrades now use two-phase sidecar hashes (`pending_shim_sha256`), fail closed on hash read errors, and preserve `.next-prompt-orig` across consecutive interrupted upgrades.
  - **Live pause & fallback abort**: `next-prompt off` immediately pauses already-running ACP and Claude shims (canceling in-flight predictions and restoring pass-through), and policy switches to `respect` abort remaining fallback models before issuing further requests.
  - **Install / uninstall safety**: explicit empty `--only ""` / `" , "` lists are rejected before modifying any files; legacy Python hook detection is restricted to executable/script position so unrelated hooks are untouched; runtime asset re-materialization checks `.manifest.json` pre-flight and preserves locally modified or unmanaged files.
  - **LLM HTTP 200 error & empty-envelope checks**: `Call` and `Models` now reject HTTP 200 error payloads (with API key redaction) and empty response envelopes across Chat, Messages, Responses, and Gemini, so probes do not false-pass and fallback models trigger properly.
  - **JSONL tail durability (Unix & Windows)**: `events.jsonl` and `eval.jsonl` repair truncated trailing partial lines under exclusive lock and roll back failed writes (using `O_RDWR` + `Seek` + `Truncate` on Windows instead of `O_APPEND`).
  - **ACP / Claude shim robustness**: ACP detects agent native suggestion capabilities independently of client capabilities; oversized (`>2 MB`) frames are strictly validated via `json.Valid` and scanned without payload allocation so turn tracking and pending queues stay aligned; async broken-pipe errors propagate to terminate silent child proxies cleanly.
  - **Eval & cache accuracy**: Recall replay prevents follow-up prompt leaks across equal/skewed timestamps, colliding 60-rune prefixes, symbol-stripped collisions, and empty-anchor fallbacks; `report` buckets model comparisons by `(primary, alternative)` pair; prompt-cache `prefix_anchor` binds turn identity plus rendered content so repeated turns cannot mis-anchor the window.

### Tests
- Added unit, race, black-box, and Windows PowerShell E2E regression tests covering CLI cache metrics, minified and braceless T3 bundles, and all 15 audit fixes (`cmd/next-prompt/audit_fixes_test.go`, `internal/llm/client_test.go`, `tests/test_t3_patch.mjs`).

## [v0.1.6] - 2026-12-11

### Highlights
- **Prompt-cache optimization (higher KV-cache hit rate & lower latency)**:
  - Unified append-only prefix (`CacheBlocks`): frozen daily `<style_samples>` and uniform `<turn>` blocks (including the current turn at `USER 300/200`, `AGENT 200/1000`) are placed in the cacheable prefix so turn `t` warms the KV cache for turn `t+1`, leaving only `<git_status>` and the reply cue in the dynamic suffix.
  - **Pinned session runway & cold-reset**: model-invoking predictions persist `prefix_anchor` and `prefix_style_day` in `events.jsonl`, pinning a 4–16 turn append-only window immune to 4 MB `eventTail` head drops and midnight style rollovers, and automatically resetting to the last 4 turns after 45 minutes of same-session inactivity.
  - **Provider-aware cache hints**: Anthropic `messages` targets emit separate text blocks with an `ephemeral` `cache_control` breakpoint on the last stable block (omitted on `custom` gateways for compatibility); OpenAI and Magpie `chat` / `responses` targets include a session-scoped `prompt_cache_key`.
  - **History parity**: skipped stops (`failed` / `cancelled` / `error_reply`) no longer mutate earlier turns (preserving `continuation` behavior); Recall history is capped at 64 messages with clip-order parity and only overrides local history when strictly longer.
- **Refined question filter**:
  - Replaced blanket trailing `?`/`？` filtering with language-aware `isFilteredQuestion`, allowing user-voice tentative guesses (e.g., `I guess …?`, `~3?`, `①我猜3倍，②能到70%？`) and softened directives (e.g., `要不直接提 PR？`) while continuing to filter genuine questions back to the agent.

### Docs & Tests
- Updated `docs/ARCHITECTURE.md` and the `models --probe` prompt to match the unified `<turn>` format.
- Added unit, property, and wire-format tests covering pinned runways, head-drop immunity, 45m cold reset, midnight rollover preservation, Anthropic/OpenAI/Magpie/custom payloads, and question-filter edge cases.

## [v0.1.5] - 2026-12-10

### Highlights
- **Native suggestion respect policy (`native_suggestions`)**: `next-prompt` no longer takes over or burns tokens behind coding agents and clients that already provide native next-prompt suggestions.
  - Three explicit policies per source: `respect` (no UI takeover, no model calls, zero filesystem writes), `shadow` (keep native UI untouched, log predictions silently at half daily cap), and `override` (deliver `next-prompt` suggestions).
  - **New defaults**:
    - `claude` hooks & `install` default to **`respect`** (default `next-prompt install` leaves a fresh `~/.claude/settings.json` untouched while refreshing existing hooks and preserving Grok compat when `~/.codex/hooks.json` is absent; pass `install --only claude` to opt in explicitly).
    - `claude-np` shim defaults to **`override`** (`shim-opt-in`) unless configured otherwise, so explicit Lody `Claude Code (next-prompt)` overrides keep delivering into Lody UI.
    - ACP agents and host adapters that advertise native suggestion capabilities default to **`respect`** (`host-signal`) unless overridden in config.
    - `codex` and other sources without native next-prompt suggestions continue to default to **`override`**.
- **New `next-prompt native` CLI**:
  - `next-prompt native` prints effective policies and origins for known sources.
  - `next-prompt native <source> <respect|shadow|override|default>` updates or resets `native_suggestions` in `config.json`.
  - Live policy reload in `claude-shim` and `acp-shim`: switching policy mid-session cancels suppressed in-flight predictions without restarting the agent.
- **Improved `status` and `doctor` reporting**:
  - `status` displays `hook claude  native (respect)` instead of `MISSING` when skipped under default `respect`, plus a summary line of active native policies.
  - `doctor` suppresses misleading `claude@lody` shadow warnings when `claude=respect`.

### Refactoring & Tests
- Moved shared low-level helpers (`atomicFile`/`stagedFile`, `stripUTF8BOM`, `acpExecStatus`, and `hostInfo`/`isOrchestrated`) to lower-layer files (`store.go`, `platform.go`, `host.go`) and consolidated `ignored.json` locking inside `ignored.go`.
- Added unit, race, black-box, shim, and Windows PowerShell E2E coverage for `respect` / `shadow` / `override` transitions and install behavior.

## [v0.1.4] - 2026-12-09

- Split `handed` vs `shadow` prediction metrics, skipped Confer-orchestrated runs (`isOrchestrated`), and dropped empty shutdown turns.
- Added read-only `next-prompt doctor`, `replay` shadow scope, durable `ignored.json` sync, in-place `prune` with verified backups, and `eval.jsonl` separation.
- Coordinated Windows `ignored.json` shared-lock reads and updated CI/tests across Linux, macOS, and Windows.

## [v0.1.3] - 2026-12-08

- Redacted API keys before truncating LLM error bodies.
- Added non-interactive agent setup runbook (`docs/AGENT_SETUP.md`) and documented remote/authenticated Magpie setup, `:nothink` fallback, and direct-provider discovery.
- Added fuzz and property tests covering ACP injection, stale checks, daily cap reservations, host hook round-trips, Lody launcher wrapping, and intent filters.

## [v0.1.2] - 2026-12-05

- Fixed GoReleaser Homebrew cask token template (`HOMEBREW_TAP_GITHUB_TOKEN`).

## [v0.1.1] - 2026-12-05

- Added `debug.ReadBuildInfo` fallback for `version`, documented `go install` and Homebrew tap, and added macOS quarantine post-install hook in GoReleaser.

## [v0.1.0] - 2026-12-05

- Initial public release.
