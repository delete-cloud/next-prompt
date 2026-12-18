# Next Prompt (Herdr Mod)

Shows the latest `next-prompt` suggestion for the focused Herdr terminal in a single floating card near the bottom of the terminal area. When there is no active suggestion (or `next-prompt` is paused), the card renders nothing and stays completely hidden.

## Enabling in Herdr

### Built-in `main` layout (default, no layout changes)

Herdr's built-in layouts (`main`, `terminals`, `win98`) are read-only, so mods with `"place": "none"` do not dock into panes.

- **Automatic on install**: When Herdr is running for the target `HERDR_APP_HOME` and `herdr-app` is available, `next-prompt install`, `next-prompt install --only herdr`, and `next-prompt install --refresh` automatically open the floating card if it is not already open (and leave an already-open card open while Herdr hot-reloads updated files). `next-prompt uninstall --only herdr` closes the card before removing managed files.
- **Manual fallback**: If Herdr was not running during install (or `herdr-app` was unavailable), open the Herdr command palette (`Cmd+Shift+P` / `Ctrl+Shift+P`) and run **Next Prompt: Toggle floating card** (or run `herdr-app do mod.open --name next-prompt`) once.
- Because `mod.json` sets `keep: true` and `key: "next-prompt-card"`, Herdr remembers the enabled state and restores the card automatically across restarts. You can drag the card anywhere; Herdr remembers its spot.

### Optional: Personal layout floating block

If you already use a cloned personal layout (`herdr-app do layout.clone '{"name":"main","as":"my-main"}'`), you can instead attach `next-prompt` as a native `"floating"` block on the `"main"` node (`"edge": "bottom", "align": "center"`). The mod detects `placement()` automatically, reuses Herdr's native floating frame, and stays centered at the bottom of the terminal area across window resizes without needing `mod.open`.

## How it works

- Watches `~/.local/share/next-prompt/herdr/state.json` (or `.local/share/next-prompt/herdr/state.json` on remote machines via `{ on: machine }`) and matches the focused terminal ID.
- Clicking **Insert** (or running `next-prompt.insert`) copies the suggestion to the clipboard, calls `terminal.paste` without ever pressing Enter, restores your previous clipboard after 500 ms if unchanged when clipboard read is permitted by Herdr, and records `next-prompt accepted <id> --via herdr`.
- Clicking **×** (or running `next-prompt.dismiss`) dismisses the current suggestion and hides the card until the next turn completes.

## Palette commands

- **Next Prompt: Toggle floating card** (`mod.open` with `{"name": "next-prompt"}`)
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
