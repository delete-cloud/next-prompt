import { View, div } from "gpui-kit";
import { h_flex } from "gpui-base";
import {
  checking,
  closeOverlay,
  exec,
  focused,
  home,
  nextCommand,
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

// Module-level sets are shared across docked and floating overlay copies in herdr-app
// without performing any host side effects at import time.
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

export default class NextPromptBar extends View {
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
    const t = theme();
    const overlayId = props()?.overlay ?? null;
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

    const root = overlayId
      ? h_flex()
          .w_full()
          .h_full()
          .items_center()
          .justify_between()
          .gap_2()
          .px_3()
          .bg(t.surface)
          .border_1()
          .border_color(t.border)
          .rounded_lg()
          .text_sm()
      : h_flex()
          .w_full()
          .h_full()
          .items_center()
          .justify_between()
          .gap_2()
          .px_3()
          .bg(t.chrome)
          .border_t_1()
          .border_color(t.border)
          .text_sm();

    const left = h_flex().flex_1().min_w_0().items_center().gap_2();
    const right = h_flex().flex_shrink_0().items_center().gap_1p5();

    if (state.status === "ready" && state.suggestion) {
      const s = state.suggestion;
      const summary = displaySummary(s.text);

      left.child(
        div()
          .flex_shrink_0()
          .px_1p5()
          .py_0p5()
          .rounded_sm()
          .bg(t.raised)
          .text_color(t.accent)
          .text_xs()
          .font_semibold()
          .child(">_"),
      );

      left.child(
        div()
          .id("np-suggestion-text")
          .flex_1()
          .min_w_0()
          .overflow_hidden()
          .truncate()
          .whitespace_nowrap()
          .text_color(t.foreground)
          .tooltip(s.text)
          .child(summary),
      );

      if (s.source) {
        right.child(
          div()
            .flex_shrink_0()
            .px_1p5()
            .py_0p5()
            .rounded_sm()
            .bg(t.raised)
            .text_color(t.dim)
            .text_xs()
            .child(s.source),
        );
      }

      right.child(
        div()
          .id("np-insert-btn")
          .flex_shrink_0()
          .px_2()
          .py_0p5()
          .rounded_sm()
          .bg(t.solid)
          .text_color(t.solid_foreground)
          .text_xs()
          .font_medium()
          .cursor_pointer()
          .tooltip("Insert suggestion into focused terminal (does not press Enter)")
          .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
          .on_click((_e, cx) => this.insertActive(cx))
          .child("Insert"),
      );

      right.child(
        div()
          .id("np-dismiss-btn")
          .flex_shrink_0()
          .px_1p5()
          .py_0p5()
          .rounded_sm()
          .text_color(t.muted)
          .hover((style) => style.bg(t.hover).text_color(t.foreground))
          .text_xs()
          .cursor_pointer()
          .tooltip("Dismiss suggestion")
          .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
          .on_click((_e, cx) => this.dismissActive(cx))
          .child("×"),
      );
    } else if (state.status === "paused") {
      left.child(
        div()
          .text_xs()
          .text_color(t.muted)
          .child("next-prompt · paused"),
      );
    } else {
      left.child(
        div()
          .text_xs()
          .text_color(t.dim)
          .child("next-prompt · waiting for turn"),
      );
    }

    if (overlayId) {
      if (state.status === "ready") {
        right.child(div().w_px().h_3p5().bg(t.border));
      }
      right.child(
        div()
          .id("np-close-overlay-btn")
          .flex_shrink_0()
          .px_1p5()
          .py_0p5()
          .rounded_sm()
          .text_color(t.muted)
          .hover((style) => style.bg(t.hover).text_color(t.foreground))
          .text_xs()
          .cursor_pointer()
          .tooltip("Close floating bar")
          .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
          .on_click((_e, _cx) => closeOverlay(overlayId))
          .child("×"),
      );
    }

    return root.child(left).child(right);
  }
}
