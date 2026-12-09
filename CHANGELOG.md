# Changelog

All notable changes to `next-prompt` are documented in this file.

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
