//go:build darwin

package platform

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

func Notify(text, source string) (bool, error) {
	exe, err := exec.LookPath("terminal-notifier")
	if err != nil {
		exe = "/opt/homebrew/bin/terminal-notifier"
		if !Exists(exe) {
			return false, nil
		}
	}
	if strings.HasPrefix(text, "-") || strings.HasPrefix(text, "[") {
		text = "\\" + text
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = exec.CommandContext(ctx, exe, "-title", "next prompt · "+source, "-message", text, "-group", "next-prompt").Run()
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	} else if _, exited := err.(*exec.ExitError); !exited {
		return false, err
	}
	return false, nil
}

func Paste(text string, accepted func() error) (int, error) {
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
	if err := copyToClipboard([]byte(text)); err != nil {
		return 1, err
	}
	cmd := exec.Command("/usr/bin/osascript", "-e", `tell application "System Events" to keystroke "v" using command down`)
	if err := cmd.Run(); err != nil {
		fmt.Println("could not paste (the calling app needs Accessibility permission); the suggestion is on the clipboard")
		return 2, nil
	}
	acceptedErr := accepted()
	time.Sleep(500 * time.Millisecond)
	if err := copyToClipboard(old); err != nil {
		return 1, err
	}
	return 0, acceptedErr
}
