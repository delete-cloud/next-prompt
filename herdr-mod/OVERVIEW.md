# Next Prompt (Herdr Mod)

Shows the latest `next-prompt` suggestion for the focused Herdr terminal in a docked bottom bar or draggable floating overlay.

## How it works

- Watches `~/.local/share/next-prompt/herdr/state.json` (or `.local/share/next-prompt/herdr/state.json` on remote machines via `{ on: machine }`) and matches the focused terminal ID.
- Clicking **Insert** (or running `next-prompt.insert`) copies the suggestion to the clipboard, calls `terminal.paste` without ever pressing Enter, restores your previous clipboard after 500 ms if unchanged when clipboard read is permitted by Herdr, and records `next-prompt accepted <id> --via herdr`.
- Clicking **×** (or running `next-prompt.dismiss`) hides the current suggestion until the next turn completes.

## Palette commands

- **Next Prompt: Toggle floating bar** (`mod.open` with `{"name": "next-prompt"}`)
- **Next Prompt: Insert suggestion** (`next-prompt.insert`)
- **Next Prompt: Dismiss suggestion** (`next-prompt.dismiss`)

## Keyboard shortcut (`keys.json`)

```json
{
  "global": {
    "alt-p": "next-prompt.insert"
  }
}
```
