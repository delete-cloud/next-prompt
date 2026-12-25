<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/logo-light.svg">
    <img src="docs/assets/logo-light.svg" width="460" alt="next-prompt">
  </picture>
</p>

<p align="center">Predicts your next message to your coding agent. Press <strong>Tab</strong> to insert it in the composer. Never auto-sends.</p>

<p align="center">
  <a href="https://github.com/delete-cloud/next-prompt/releases/latest"><img alt="GitHub release" src="https://img.shields.io/github/v/release/delete-cloud/next-prompt?color=6652d9"></a>
  <a href="https://github.com/delete-cloud/next-prompt/actions/workflows/ci.yml"><img alt="CI on main" src="https://github.com/delete-cloud/next-prompt/actions/workflows/ci.yml/badge.svg?branch=main"></a>
  <a href="#supported-hosts"><img alt="macOS | Linux | Windows" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-52617a"></a>
  <a href="LICENSE"><img alt="License: MITNC-1.0" src="https://img.shields.io/badge/license-MITNC--1.0-c93c37"></a>
</p>

<p align="center"><a href="#quick-start">Quick Start</a> · <a href="#supported-hosts">Supported Hosts</a> · <a href="#how-it-works">How It Works</a> · <a href="#docs">Docs</a></p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/preview-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/preview-light.svg">
    <img src="docs/assets/preview-light.svg" width="860" alt="After the tests pass, ghost text suggests asking the agent to run git diff --stat and draft a commit message. Tab inserts the text.">
  </picture>
</p>

> [!TIP]
> Ask your coding agent to follow the [setup guide](docs/AGENT_SETUP.md).
>
> *"Install and configure `next-prompt` for me by following `https://raw.githubusercontent.com/delete-cloud/next-prompt/main/docs/AGENT_SETUP.md`"*

## Why `next-prompt`?

- **Tab to insert, never auto-sends.** Accept ghost text or click a suggestion button. Edit the draft, send it yourself or keep typing.
- **Respects native suggestions.** Claude Code hooks and ACP agents that advertise suggestions keep their own UI by default. Choose `respect`, `shadow` or `override` per source.
- **Fast, cache-friendly prompts.** Pinning the prompt prefix for up to 2 hours lets models reuse their KV cache across turns (`68.4%` → `86.1%` hit rate observed on `deepseek/deepseek-flash` after `v0.2.10`, cutting avg uncached input from `1,042` to `744` tok/pred; `n=305` vs `n=21` initial sample). Use `:nothink` to reduce reasoning latency where supported.
- **One static Go binary.** Releases for macOS, Linux and Windows use `CGO_ENABLED=0`. Plugins and adapters ship inside the binary, and a manifest tracks them for uninstall.

## Quick Start

### 1. Install

```sh
# Homebrew on macOS or Linux
brew install --cask delete-cloud/tap/next-prompt
```

Or download a [GitHub release](https://github.com/delete-cloud/next-prompt/releases/latest) for `darwin`, `linux` or `windows` (`amd64` or `arm64`). Extract `next-prompt` or `next-prompt.exe` into a directory on your `PATH`, such as `~/.local/bin` or `%USERPROFILE%\.local\bin`.

<details><summary>Homebrew requirements, Linuxbrew, go install and building from source</summary>

The cask uses GoReleaser v2.19+ syntax and declarative `postflight_steps`, which require Homebrew `>= 7.0.11`. If prompted to trust the tap, run `brew trust delete-cloud/tap` and retry.

If Paseo's daemon lacks `/home/linuxbrew/.linuxbrew/bin` on its `PATH`, set `NEXT_PROMPT_BIN` to the executable path or symlink it to `~/.local/bin/next-prompt`.

For `go install`, use **Go 1.21+** and add `$(go env GOPATH)/bin` or `GOBIN` to your `PATH`.

```sh
go install github.com/delete-cloud/next-prompt/cmd/next-prompt@latest
```

To build from source, use the same Go version. Go bundles the runtime assets via `//go:embed`, so the binary runs without the checkout.

```sh
git clone https://github.com/delete-cloud/next-prompt.git
cd next-prompt
mkdir -p ~/.local/bin
go build -o ~/.local/bin/next-prompt ./cmd/next-prompt
```

</details>

### 2. Configure a provider

```sh
next-prompt setup      # Interactive CLI setup
next-prompt ui         # Or configure in your local browser (macOS, Linux, Windows)
```

Both flows detect a local Magpie proxy, list available models and test a prediction before saving. `next-prompt ui` binds `127.0.0.1` only, requires its one-time URL token, never returns saved keys to the page and exits shortly after you close the tab. On a remote host, run `next-prompt ui --port 7777 --no-open` and forward it with `ssh -L 7777:127.0.0.1:7777 <host>`.

<details><summary>Scripted setup, direct providers and compatible gateways</summary>

Use `--api-key-stdin` or `--api-key-env` to keep secrets out of shell history and process arguments. In a Unix terminal, redirect stdin with `</dev/null` to skip interactive prompts unless using `--api-key-stdin`. Pick one example and substitute a model your provider offers.

```sh
# Local Magpie at http://127.0.0.1:3425
next-prompt setup --provider magpie --model deepseek/deepseek-flash:nothink </dev/null
# Custom gateway
printf '%s\n' "$MY_API_KEY" | next-prompt setup \
  --provider custom --protocol chat --base-url https://api.example.com/v1 \
  --api-key-stdin --model your-fast-model:nothink
# Direct provider
next-prompt setup --provider deepseek --api-key-env DEEPSEEK_API_KEY --model deepseek-chat </dev/null
```

Direct providers include `openai`, `anthropic`, `deepseek`, `openrouter`, `google`, `moonshot`, `zai` and `ollama`.

Use `--protocol` with `chat` (OpenAI Chat Completions), `responses` (OpenAI Responses), `messages` (Anthropic Messages) or `gemini` (Google Gemini). Commas define fallback order, as in `fast:nothink,backup`. The `:nothink` suffix requests reduced or disabled reasoning. Some models ignore it.

</details>

### 3. Install integrations and verify

```sh
next-prompt install    # Set up detected hosts and write the embedded runtime
next-prompt seed       # Optional. Learn your style from recent Claude Code sessions
next-prompt status     # Check integrations, model chain and recent events
```

For a single host, use `next-prompt install --only lody` or another [install target](docs/HOSTS.md). Complete a turn in a fresh session to check the result. Paseo needs plugins enabled and a restart. Alma needs a restart.

## Supported Hosts

| Host | Platforms | Experience | Integration |
| :--- | :--- | :--- | :--- |
| [Lody](docs/HOSTS.md#lody) | macOS, Linux, Windows | Tab to insert ghost text | Wrap managed agents automatically, add Custom ACP via `np-acp` or opt into the `np-claude` shim. |
| [Paseo](docs/HOSTS.md#paseo) | macOS, Linux, Windows | Click a suggestion above the composer | Enable the bundled plugin on Paseo `>= 0.18.1` for any provider. |
| [Herdr GUI](docs/HOSTS.md#herdr-gui-herdr-app) | macOS, Linux, Windows | Floating suggestion card (auto-hides when idle; `terminal.paste`, no Enter) | `next-prompt install` installs the bundled `herdr-mod/` into `~/.config/herdr-app/mods/next-prompt`. |
| [Alma](docs/HOSTS.md#alma) | macOS, Linux, Windows | Click a suggestion under the composer to copy it | `next-prompt install` adds a bundled plugin to `~/.config/alma/plugins/next-prompt`. |
| [T3 Code](docs/HOSTS.md#t3-code) | macOS (experimental) | Tab to insert ghost text | Pair a separate `np-t3` environment for Devin or Antigravity. |
| [CLI hooks](docs/HOSTS.md#cli-hooks-and-terminal-fallback) | macOS, Linux, Windows | Use `last`, `paste` or desktop notifications where available | Install hooks for Claude Code, Codex, Devin or AGY. Grok reuses Claude and Codex hooks. |

**[Open the host setup guide →](docs/HOSTS.md)** for all 13 Lody Registry agents, Custom ACP JSON, Paseo `pluginsEnabled`, the T3 LaunchAgent and a launcher alias table.

## How It Works

```mermaid
flowchart LR
    A["Turn ends"] --> B["Cacheable context"] --> C["Fast LLM"]
    C -->|"Filter"| D["Ghost text"] -->|"Tab"| E["Editable draft"]
    E -->|"You send, agent replies"| A
    linkStyle default stroke:#8189a4,stroke-width:1.5px
```

After the policy check, the model sees your recent conversation and writing samples. Filters drop empty replies and error messages. Starting a new turn clears the suggestion and discards late results.

## Daily Commands

| Command | What it does |
| :--- | :--- |
| `next-prompt setup` | Configure and test a provider. |
| `next-prompt ui` | Configure providers, keys and models in a local browser page. |
| `next-prompt install` | Install or refresh integrations. |
| `next-prompt status` | Check hosts, models and cache hits. |
| `next-prompt doctor` | Diagnose configuration and delivery issues. |
| `next-prompt native` | Inspect suggestion policies by source. |
| `next-prompt off` / `next-prompt on` | Pause or resume predictions. |
| `next-prompt report` | Review suggestion matches and acceptance. |
| `next-prompt uninstall` | Remove managed integrations and restore wrapped binaries. |

### Native suggestion policy

- **`respect`** leaves native suggestions alone and skips model calls and writes for that turn.
- **`shadow`** keeps the native UI and logs a silent prediction for comparison.
- **`override`** delivers next-prompt suggestions through the host or hook.

```sh
next-prompt native
next-prompt native claude shadow
```

See the **[full reference](docs/REFERENCE.md)** for every command and flag, environment variables, the five policy rules and troubleshooting.

## Privacy & Safety

- **Model requests.** Automatic predictions send excerpts of recent turns, short writing samples and up to 10 lines of Git status only after a normal completion. [Historical evaluation](docs/REFERENCE.md#what-goes-to-the-model) is opt-in.
- **Credentials.** Config and backups use `0600` on Unix and an owner-only DACL on Windows. A new endpoint origin requires an explicit key choice.
- **Local files.** Logs, evaluations, style samples, configuration and runtime assets stay under `$NEXT_PROMPT_HOME`.
- **Control.** `off` pauses predictions immediately. `uninstall` checks the SHA-256 manifest and preserves your edits, configuration and history.

## Docs

| Guide | Use it to |
| :--- | :--- |
| [Host setup](docs/HOSTS.md) | Connect a host and verify its integration. |
| [Reference](docs/REFERENCE.md) | Look up flags, policy, storage and troubleshooting. |
| [Agent setup](docs/AGENT_SETUP.md) | Automate installation and verification. |
| [Architecture](docs/ARCHITECTURE.md) (Chinese) | Explore the protocol, caching, filters and security boundaries. |
| [Changelog](CHANGELOG.md) | Review release notes. |

Reading a release archive? [Open the documentation on GitHub](https://github.com/delete-cloud/next-prompt#docs).

## Development

```sh
sh tests/run.sh                # Full Unix suite, including vet, race and black-box tests
go test -race -count=1 ./...   # Go tests and black-box E2E on macOS and Linux
go test -count=1 ./...         # Windows, no CGO required
```

Licensed under the [MIT + NO CLAUDE License (MITNC-1.0)](LICENSE).
