import { View, div } from "gpui-kit";
import { h_flex, v_flex } from "gpui-base";
import {
  checking,
  exec,
  focused,
  home,
  nextCommand,
  placement,
  props,
  readTextFile,
  run,
  setShared,
  theme,
  watchFolder,
  window,
} from "herdr";
import {
  REMOTE_STATE_FILE,
  buildAcceptedArgs,
  claimBounded,
  displaySummary,
  parseCommandName,
  parseTerminalAddress,
  resolveBinaryCandidates,
  selectSuggestion,
  stateDirFor,
  stateFileFor,
} from "./logic.js";

const REMOTE_POLL_MS = 3000;
const WATCH_RETRY_MS = 2000;
const CLIPBOARD_RESTORE_MS = 500;
const EXEC_TIMEOUT_MS = 5000;
const SHARED_SYNC_KEY = "next-prompt:sync";

// Module-level sets are shared across any active copies in herdr-app without
// performing any host side effects at import time.
const sharedDismissedIds = new Set();
const sharedAcceptedIds = new Set();
const activeInstances = new Set();
let sharedSyncSeq = 0;

function focusedTerminalAddress() {
  const focus = focused();
  return focus?.shown ?? focus?.terminal ?? null;
}

function execSucceeded(res) {
  if (res === null || res === undefined) {
    return true;
  }
  if (typeof res.ok === "boolean") {
    return res.ok;
  }
  if (typeof res.status === "number") {
    return res.status === 0;
  }
  if (typeof res.code === "number") {
    return res.code === 0;
  }
  return true;
}

export default class NextPromptCard extends View {
  init(modProps, cx) {
    this.homeDir = home() ?? "";
    const customDataDir = modProps?.dataDir ?? props()?.dataDir ?? null;
    this.stateDir = stateDirFor(this.homeDir, customDataDir);
    this.stateFile = stateFileFor(this.homeDir, customDataDir);

    this.closed = false;
    this.watch = null;
    this.localWatchRunning = false;
    this.localRaw = null;
    this.remoteRawByMachine = new Map();
    this.remoteInFlight = new Set();
    this.lastFocusedAddress = null;
    this.remoteTimerScheduled = false;
    this.wasHidden = false;

    if (checking()) return;

    activeInstances.add(this);
    this.startLocalWatch(cx);
    this.startCommandLoop(cx);
  }

  async close(_cx) {
    this.closed = true;
    activeInstances.delete(this);
    const activeWatch = this.watch;
    this.watch = null;
    if (activeWatch && typeof activeWatch.cancel === "function") {
      activeWatch.cancel();
    }
  }

  startLocalWatch(cx) {
    if (this.closed || this.localWatchRunning || window()?.visible === false) {
      return;
    }
    this.localWatchRunning = true;
    cx.spawn(async (cx) => {
      try {
        await this.loadLocal(cx);
        while (!this.closed) {
          if (window()?.visible === false) {
            return;
          }
          let pending = null;
          let changed;
          try {
            pending = watchFolder(this.stateDir);
            this.watch = pending;
            changed = await pending;
          } catch {
            if (this.closed) break;
            if (window()?.visible === false) {
              return;
            }
            await cx.sleep(WATCH_RETRY_MS);
            if (this.closed || window()?.visible === false) {
              return;
            }
            await this.loadLocal(cx);
            continue;
          } finally {
            if (pending && this.watch === pending) {
              this.watch = null;
            }
          }
          if (this.closed) break;
          await this.loadLocal(cx);
          if (Array.isArray(changed) && changed.length === 0) {
            await cx.sleep(250);
          }
        }
      } finally {
        this.localWatchRunning = false;
      }
    });
  }

  startCommandLoop(cx) {
    cx.spawn(async (cx) => {
      while (!this.closed) {
        let raw;
        try {
          raw = await nextCommand();
        } catch {
          if (this.closed) break;
          await cx.sleep(250);
          continue;
        }
        if (this.closed) break;
        const cmd = parseCommandName(raw);
        if (cmd === "insert") {
          this.insertActive(cx);
        } else if (cmd === "dismiss") {
          this.dismissActive(cx);
        }
      }
    });
  }

  scheduleRemotePoll(cx) {
    if (this.closed || this.remoteTimerScheduled || window()?.visible === false) {
      return;
    }
    this.remoteTimerScheduled = true;
    cx.timer.after(REMOTE_POLL_MS, (cx) => {
      this.remoteTimerScheduled = false;
      if (this.closed || window()?.visible === false) {
        return;
      }
      const addr = parseTerminalAddress(focusedTerminalAddress());
      if (!addr || !addr.machine) {
        return;
      }
      cx.spawn((cx) => this.loadRemote(addr.machine, cx));
      this.scheduleRemotePoll(cx);
    });
  }

  async loadLocal(cx) {
    let text = null;
    try {
      text = await readTextFile(this.stateFile);
    } catch {
      text = null;
    }
    if (this.closed) return;
    if (text !== this.localRaw) {
      this.localRaw = text;
      cx.notify();
    }
  }

  async loadRemote(machine, cx) {
    if (!machine || this.closed || this.remoteInFlight.has(machine)) {
      return;
    }
    this.remoteInFlight.add(machine);
    let text = null;
    try {
      text = await readTextFile(REMOTE_STATE_FILE, { on: machine });
    } catch {
      text = null;
    } finally {
      this.remoteInFlight.delete(machine);
    }
    if (this.closed) return;
    if (this.remoteRawByMachine.get(machine) !== text) {
      this.remoteRawByMachine.set(machine, text);
      cx.notify();
    }
  }

  currentState() {
    const rawAddr = focusedTerminalAddress();
    const addr = parseTerminalAddress(rawAddr);
    if (!addr) {
      return { addr: null, status: "empty", suggestion: null };
    }
    const rawSnapshot = addr.machine
      ? this.remoteRawByMachine.get(addr.machine) ?? null
      : this.localRaw;
    const nowSec = Date.now() / 1000;
    const result = selectSuggestion(
      rawSnapshot,
      addr.tid,
      nowSec,
      sharedDismissedIds,
      sharedAcceptedIds,
    );
    return { addr, ...result };
  }

  notifySiblings() {
    if (activeInstances.size > 1) {
      setShared(SHARED_SYNC_KEY, `${Date.now()}-${++sharedSyncSeq}`);
    }
  }

  insertActive(cx) {
    const active = this.currentState();
    if (active.status !== "ready" || !active.suggestion || !active.addr) {
      return;
    }
    const { suggestion, addr } = active;
    if (!claimBounded(sharedAcceptedIds, suggestion.id)) {
      return;
    }

    const text = suggestion.text;
    let prev;
    let canRestoreClipboard = false;
    try {
      const current = cx.read_from_clipboard();
      if (typeof current === "string") {
        prev = current;
        canRestoreClipboard = true;
      }
    } catch {
      // Clipboard read may not be granted to mods by Herdr; paste without restoring.
    }
    cx.write_to_clipboard(text);
    run("terminal.paste");
    if (canRestoreClipboard) {
      cx.timer.after(CLIPBOARD_RESTORE_MS, (cx) => {
        try {
          if (cx.read_from_clipboard() === text) {
            cx.write_to_clipboard(prev);
          }
        } catch {
          // Clipboard read unavailable during restore; leave clipboard untouched.
        }
      });
    }

    cx.notify();
    this.notifySiblings();

    const machine = addr.machine;
    cx.spawn(async (_cx) => {
      await this.reportAccepted(suggestion, machine);
    });
  }

  dismissActive(cx) {
    const active = this.currentState();
    if (active.status !== "ready" || !active.suggestion) {
      return;
    }
    if (!claimBounded(sharedDismissedIds, active.suggestion.id)) {
      return;
    }
    cx.notify();
    this.notifySiblings();
  }

  async reportAccepted(suggestion, machine) {
    const args = buildAcceptedArgs(suggestion);
    const candidates = machine
      ? resolveBinaryCandidates("", "unix")
      : resolveBinaryCandidates(this.homeDir);
    const opts = machine
      ? { on: machine, timeout: EXEC_TIMEOUT_MS }
      : { timeout: EXEC_TIMEOUT_MS };

    for (const bin of candidates) {
      try {
        const res = await exec(bin, args, opts);
        if (execSucceeded(res)) {
          return true;
        }
      } catch {
        // Binary missing or failed to spawn; try next fallback candidate.
      }
    }
    return false;
  }

  render(cx) {
    const rawAddr = focusedTerminalAddress();
    const addr = parseTerminalAddress(rawAddr);
    const visible = window()?.visible;

    if (!checking()) {
      if (visible === false) {
        this.wasHidden = true;
      } else {
        const resumed = this.wasHidden;
        this.wasHidden = false;
        const startedWatch = !this.localWatchRunning;
        if (startedWatch) {
          this.startLocalWatch(cx);
        }
        if (rawAddr !== this.lastFocusedAddress || resumed) {
          this.lastFocusedAddress = rawAddr;
          if (addr && addr.machine) {
            cx.spawn((cx) => this.loadRemote(addr.machine, cx));
          } else if (addr && !startedWatch) {
            cx.spawn((cx) => this.loadLocal(cx));
          }
        }
        if (addr && addr.machine && !this.remoteTimerScheduled) {
          this.scheduleRemotePoll(cx);
        }
      }
    }

    const state = this.currentState();
    if (state.status !== "ready" || !state.suggestion) {
      // Render nothing so both the frameless overlay window and a layout
      // floating block completely disappear when idle or paused.
      return div();
    }

    const t = theme();
    const s = state.suggestion;
    const summary = displaySummary(s.text);
    const floatSpot = placement();

    const textEl = div()
      .id("np-suggestion-text")
      .flex_1()
      .min_w_0()
      .overflow_hidden()
      .truncate()
      .whitespace_nowrap()
      .text_size(12.5)
      .text_color(t.foreground)
      .tooltip(s.text)
      .child(summary);

    const sourceTag = s.source
      ? h_flex()
          .flex_none()
          .h(20)
          .px(5)
          .items_center()
          .rounded(5)
          .bg(t.raised)
          .text_color(t.dim)
          .text_size(11)
          .child(s.source)
      : null;

    const insertBtn = h_flex()
      .id("np-insert-btn")
      .flex_none()
      .h(24)
      .px(10)
      .items_center()
      .justify_center()
      .rounded(6)
      .bg(t.solid)
      .text_color(t.solid_foreground)
      .text_size(12)
      .font_medium()
      .cursor_pointer()
      .hover((style) => style.opacity(0.88))
      .tooltip("Insert suggestion into focused terminal (does not press Enter)")
      .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
      .on_click((_e, cx) => this.insertActive(cx))
      .child("Insert");

    const dismissBtn = h_flex()
      .id("np-dismiss-btn")
      .flex_none()
      .size(24)
      .items_center()
      .justify_center()
      .rounded(6)
      .text_color(t.muted)
      .hover((style) => style.bg(t.hover).text_color(t.foreground))
      .text_size(13)
      .cursor_pointer()
      .tooltip("Dismiss suggestion")
      .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
      .on_click((_e, cx) => this.dismissActive(cx))
      .child("×");

    if (floatSpot?.vertical) {
      const footer = h_flex().w_full().items_center().justify_between().gap(6);
      const leftSlot = h_flex().items_center().gap(6);
      if (sourceTag) {
        leftSlot.child(sourceTag);
      }
      const rightSlot = h_flex().flex_none().items_center().gap(4).child(insertBtn).child(dismissBtn);
      return v_flex()
        .id("np-card")
        .w(240)
        .px(10)
        .py(4)
        .gap(6)
        .child(textEl)
        .child(footer.child(leftSlot).child(rightSlot));
    }

    const controls = h_flex().flex_none().items_center().gap(4);
    if (sourceTag) {
      controls.child(sourceTag);
    }
    controls.child(insertBtn).child(dismissBtn);

    if (floatSpot) {
      // Mounted as a layout floating block: Herdr provides the outer card frame.
      return h_flex()
        .id("np-card")
        .min_w(240)
        .max_w(540)
        .pl(12)
        .pr(6)
        .py(2)
        .gap(8)
        .items_center()
        .child(textEl)
        .child(controls);
    }

    // Mounted as a frameless overlay window (`mod.open`): draw matching theme card chrome.
    return h_flex()
      .id("np-card")
      .min_w(260)
      .max_w(540)
      .h(38)
      .pl(13)
      .pr(8)
      .gap(8)
      .items_center()
      .bg(t.popover)
      .border_1()
      .border_color(t.border)
      .rounded(10)
      .shadow_lg()
      .child(textEl)
      .child(controls);
  }
}
