//go:build unix

package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestLinuxPasteNoStderrLeakAndRecordsAccepted(t *testing.T) {
	const helperEnv = "NEXT_PROMPT_TEST_LINUX_PASTE_HELPER"
	if os.Getenv(helperEnv) == "1" {
		a := store.App{Home: os.Getenv("HOME"), Data: os.Getenv("NEXT_PROMPT_HOME")}
		status, err := Paste(a, 3600, "")
		if err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
		}
		os.Exit(status)
	}
	if runtime.GOOS != "linux" {
		t.Skip("Linux clipboard paste test only runs on Linux")
	}

	a := testutil.ScratchApp(t)
	now := store.Timestamp(time.Now())
	if err := a.Append(
		store.Record{"v": 1, "kind": "stop", "source": "claude", "sid": "s1", "stop_id": "st-linux", "ts": now - 1, "assistant": "done"},
		store.Record{"v": 1, "kind": "prediction", "source": "claude", "sid": "s1", "stop_id": "st-linux", "ts": now, "text": "run tests"},
	); err != nil {
		t.Fatal(err)
	}

	binDir := t.TempDir()
	captured := filepath.Join(t.TempDir(), "clipboard.txt")
	// Fake xclip writes stdin to file and forks a sleeping daemon holding fd 2 open;
	// if paste passed os.Stderr, CombinedOutput in the parent would block until timeout.
	xclip := filepath.Join(binDir, "xclip")
	wrapper := "#!/bin/sh\ncat > " + install.ShellQuote(captured) + "\n(sleep 30) </dev/null >/dev/null &\nexit 0\n"
	if err := os.WriteFile(xclip, []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestLinuxPasteNoStderrLeakAndRecordsAccepted$")
	cmd.Env = append(os.Environ(),
		helperEnv+"=1",
		"HOME="+a.Home,
		"NEXT_PROMPT_HOME="+a.Data,
		"WAYLAND_DISPLAY=",
		"PATH="+binDir+":"+os.Getenv("PATH"),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("linux paste helper failed (or hung on stderr FD leak): %v, output=%q", err, string(out))
	}
	gotClip, err := os.ReadFile(captured)
	if err != nil || string(gotClip) != "run tests" {
		t.Fatalf("captured clipboard = (%q, %v), want %q", string(gotClip), err, "run tests")
	}
	events, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	foundAccepted := false
	for _, e := range events {
		if e["kind"] == "accepted" && e["stop_id"] == "st-linux" && e["via"] == "paste" {
			foundAccepted = true
		}
	}
	if !foundAccepted {
		t.Fatalf("expected accepted event with via=paste for st-linux, got %+v", events)
	}

	// Failure path: stderr diagnostic from xclip must be surfaced in error and no accepted recorded.
	aFail := testutil.ScratchApp(t)
	if err := aFail.Append(
		store.Record{"v": 1, "kind": "stop", "source": "claude", "sid": "s2", "stop_id": "st-fail", "ts": now - 1, "assistant": "done"},
		store.Record{"v": 1, "kind": "prediction", "source": "claude", "sid": "s2", "stop_id": "st-fail", "ts": now, "text": "retry"},
	); err != nil {
		t.Fatal(err)
	}
	failDir := t.TempDir()
	failXclip := filepath.Join(failDir, "xclip")
	if err := os.WriteFile(failXclip, []byte("#!/bin/sh\necho 'Can not open display' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("PATH", failDir)
	status, pasteErr := Paste(aFail, 3600, "")
	if status != 1 || pasteErr == nil || !strings.Contains(pasteErr.Error(), "Can not open display") {
		t.Fatalf("failing paste = (%d, %v), want error containing stderr diagnostic", status, pasteErr)
	}
}
