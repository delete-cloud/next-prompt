#!/bin/bash
# @raycast.schemaVersion 1
# @raycast.title Paste Next Prompt
# @raycast.mode silent
# @raycast.packageName next-prompt
# @raycast.description Paste the latest predicted next prompt into the focused input.
bin="${NEXT_PROMPT_BIN:-}"
if [ -z "$bin" ]; then
    for candidate in "$(command -v next-prompt 2>/dev/null)" /opt/homebrew/bin/next-prompt \
        /usr/local/bin/next-prompt "$HOME/.local/bin/next-prompt" "$HOME/go/bin/next-prompt"; do
        if [ -n "$candidate" ] && [ -f "$candidate" ] && [ -x "$candidate" ]; then
            bin=$candidate
            break
        fi
    done
fi
if [ -z "$bin" ]; then
    echo "paste-next-prompt: next-prompt binary not found in PATH or standard install locations; install next-prompt or set NEXT_PROMPT_BIN" >&2
    exit 127
fi
exec "$bin" paste
