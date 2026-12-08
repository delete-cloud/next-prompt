//go:build darwin

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"
)

func (a app) notification(text, source string) bool {
	if !exists(a.path("notify")) {
		return false
	}
	exe, err := exec.LookPath("terminal-notifier")
	if err != nil {
		exe = "/opt/homebrew/bin/terminal-notifier"
		if !exists(exe) {
			return false
		}
	}
	if hasPrefix(text, "-", "[") {
		text = "\\" + text
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = exec.CommandContext(ctx, exe, "-title", "next prompt · "+source, "-message", text, "-group", "next-prompt").Run()
	if err == nil {
		return true
	}
	if ctx.Err() != nil {
		a.logError("notify", ctx.Err())
	} else if _, exited := err.(*exec.ExitError); !exited {
		a.logError("notify", err)
	}
	return false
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
	environment := append(os.Environ(), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
	paste := exec.Command("/usr/bin/pbpaste")
	paste.Env = environment
	old, err := paste.Output()
	if err != nil {
		return 1, err
	}
	copyToClipboard := func(text []byte) error {
		cmd := exec.Command("/usr/bin/pbcopy")
		cmd.Env, cmd.Stdin = environment, bytes.NewReader(text)
		return cmd.Run()
	}
	if err := copyToClipboard([]byte(str(pred["text"]))); err != nil {
		return 1, err
	}
	cmd := exec.Command("/usr/bin/osascript", "-e", `tell application "System Events" to keystroke "v" using command down`)
	if err := cmd.Run(); err != nil {
		fmt.Println("could not paste (the calling app needs Accessibility permission); the suggestion is on the clipboard")
		return 2, nil
	}
	acceptedErr := a.accepted(str(pred["stop_id"]), "paste", "")
	time.Sleep(500 * time.Millisecond)
	if err := copyToClipboard(old); err != nil {
		return 1, err
	}
	return 0, acceptedErr
}
