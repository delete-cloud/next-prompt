# Changelog

All notable changes to `next-prompt` are documented in this file.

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
