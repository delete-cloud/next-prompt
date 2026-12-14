package main

import (
	"testing"

	"github.com/delete-cloud/next-prompt/internal/install"
)

func TestFormatHookCommand(t *testing.T) {
	for _, tc := range []struct{ goos, host, exe, want string }{
		{"darwin", "claude", "/Applications/next prompt/bin/next-prompt", "'/Applications/next prompt/bin/next-prompt' hook --source claude # next-prompt hook"},
		{"linux", "claude", "/opt/agent's tools/next-prompt", `'/opt/agent'"'"'s tools/next-prompt' hook --source claude # next-prompt hook`},
		{"windows", "claude", `C:\Users\alice\.local\bin\next-prompt.exe`, `C:\Users\alice\.local\bin\next-prompt.exe hook --source claude --marker next-prompt-hook`},
		{"windows", "codex", `C:\Users\alice\go\bin\next-prompt.exe`, `C:\Users\alice\go\bin\next-prompt.exe hook --source codex --marker next-prompt-hook`},
		{"windows", "claude", `C:\Program Files\Next Prompt\next-prompt.exe`, `& 'C:\Program Files\Next Prompt\next-prompt.exe' hook --source claude --marker next-prompt-hook`},
		{"windows", "codex", `C:\Program Files\O'Reilly\next-prompt.exe`, `& 'C:\Program Files\O''Reilly\next-prompt.exe' hook --source codex --marker next-prompt-hook`},
		{"windows", "devin", `C:\Program Files\Next Prompt\next-prompt.exe`, `"C:\Program Files\Next Prompt\next-prompt.exe" hook --source devin --marker next-prompt-hook`},
	} {
		got := install.FormatHookCommand(tc.exe, tc.host, tc.goos)
		if got != tc.want || !install.OwnedHook(got) {
			t.Errorf("%s/%s: generated %q, want owned command %q", tc.goos, tc.host, got, tc.want)
		}
	}
	if code, out := runRuntimeCLI(t, "hook", "--marker", "next-prompt-hook", "--help"); code != 0 {
		t.Fatalf("hook rejected installed marker: exit %d, %s", code, out)
	}
}
