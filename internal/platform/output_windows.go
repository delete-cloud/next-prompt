//go:build windows

package platform

import (
	"encoding/base64"
	"fmt"
	"os/exec"
	"strings"
)

func Notify(text, source string) (bool, error) { return false, nil }

func Paste(text string, accepted func() error) (int, error) {
	// ASCII transport avoids the Windows console's active code page.
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`$text = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String([Console]::In.ReadToEnd())); Set-Clipboard -Value $text -ErrorAction Stop`)
	HideChildWindow(cmd)
	cmd.Stdin = strings.NewReader(base64.StdEncoding.EncodeToString([]byte(text)))
	if output, err := cmd.CombinedOutput(); err != nil {
		return 1, fmt.Errorf("Set-Clipboard: %w: %s", err, strings.TrimSpace(string(output)))
	}
	fmt.Println("copied to clipboard (auto-paste is macOS-only)")
	if err := accepted(); err != nil {
		return 1, err
	}
	return 0, nil
}

func CopyToClipboard(text string, accepted func() error) (int, error) {
	return Paste(text, accepted)
}

func PasteWithOptions(text string, clipboardOnly bool, accepted func() error) (int, error) {
	if clipboardOnly {
		return CopyToClipboard(text, accepted)
	}
	return Paste(text, accepted)
}
