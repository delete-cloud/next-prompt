//go:build linux

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

func (a app) notification(text, source string) bool {
	if !exists(a.path("notify")) {
		return false
	}
	exe, err := exec.LookPath("notify-send")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, exe, "--", "next prompt · "+source, text).Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		a.logError("notify", err)
		return false
	}
	return true
}

func (a app) paste(maxAge float64, source string) (int, error) {
	pred, _, err := a.latestSuggestion(maxAge, source)
	if err != nil {
		return 1, err
	}
	if pred == nil {
		fmt.Println("no fresh suggestion")
		return 1, nil
	}

	tools := [][]string{{"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}, {"wl-copy"}}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		tools = [][]string{{"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}}
	}
	var lastErr error
	found := false
	for _, tool := range tools {
		exe, err := exec.LookPath(tool[0])
		if err != nil {
			continue
		}
		found = true
		cmd := exec.Command(exe, tool[1:]...)
		cmd.Stdin = strings.NewReader(str(pred["text"]))
		// Clipboard owners may fork background daemons holding open output handles.
		// Never pass os.Stderr (which hangs callers capturing stderr) or a pipe (which
		// hangs cmd.Run); capture diagnostics in an unlinked temp file when available.
		var stderrFile *os.File
		if tmp, tmpErr := os.CreateTemp("", "next-prompt-clip-*"); tmpErr == nil {
			_ = os.Remove(tmp.Name())
			stderrFile = tmp
			cmd.Stderr = tmp
		}
		runErr := cmd.Run()
		var stderrMsg string
		if stderrFile != nil {
			if runErr != nil {
				if _, seekErr := stderrFile.Seek(0, io.SeekStart); seekErr == nil {
					if raw, readErr := io.ReadAll(io.LimitReader(stderrFile, 512)); readErr == nil {
						stderrMsg = strings.TrimSpace(string(raw))
					}
				}
			}
			_ = stderrFile.Close()
		}
		if runErr != nil {
			if stderrMsg != "" {
				lastErr = fmt.Errorf("%s: %w: %s", tool[0], runErr, stderrMsg)
			} else {
				lastErr = fmt.Errorf("%s: %w", tool[0], runErr)
			}
			continue
		}
		fmt.Println("copied to clipboard (auto-paste is macOS-only)")
		if err := a.accepted(str(pred["stop_id"]), "paste", ""); err != nil {
			return 1, err
		}
		return 0, nil
	}
	if found && lastErr != nil {
		return 1, lastErr
	}
	return 1, fmt.Errorf("no clipboard tool found on PATH (wl-copy, xclip, or xsel)")
}
