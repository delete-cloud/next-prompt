//go:build windows

package main

import (
	"encoding/base64"
	"fmt"
	"os/exec"
	"strings"
)

func (a app) notification(text, source string) bool { return false }

func (a app) paste(maxAge float64, source string) (int, error) {
	pred, _, err := a.latestSuggestion(maxAge, source)
	if err != nil {
		return 1, err
	}
	if pred == nil {
		fmt.Println("no fresh suggestion")
		return 1, nil
	}
	// ASCII transport avoids the Windows console's active code page.
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`$text = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String([Console]::In.ReadToEnd())); Set-Clipboard -Value $text -ErrorAction Stop`)
	hideChildWindow(cmd)
	cmd.Stdin = strings.NewReader(base64.StdEncoding.EncodeToString([]byte(str(pred["text"]))))
	if output, err := cmd.CombinedOutput(); err != nil {
		return 1, fmt.Errorf("Set-Clipboard: %w: %s", err, strings.TrimSpace(string(output)))
	}
	fmt.Println("copied to clipboard (auto-paste is macOS-only)")
	if err := a.accepted(str(pred["stop_id"]), "paste", ""); err != nil {
		return 1, err
	}
	return 0, nil
}
