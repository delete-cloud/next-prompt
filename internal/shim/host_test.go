package shim

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestShimsExecPassthroughWhenOrchestrated(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	testutil.StubAncestry(t, []string{"claude", "confer", "Lody Nightly Helper"})
	t.Setenv("NEXT_PROMPT_SHIM", "")
	t.Setenv("NP_SHADOW_SHIM", "")
	t.Setenv("LODY_TITLE_AGENT", "")
	t.Setenv("NEXT_PROMPT_DISABLE", "")
	t.Setenv("NP_SHADOW_DISABLE", "")

	var gotArgv []string
	origExec := passthroughExec
	passthroughExec = func(argv []string) int {
		gotArgv = append([]string(nil), argv...)
		return 42
	}
	t.Cleanup(func() { passthroughExec = origExec })

	root := t.TempDir()
	dataDir := filepath.Join(root, "never-created")
	t.Setenv("NEXT_PROMPT_HOME", dataDir)

	// 1. Claude shim passes through directly via execPassthrough without creating dataDir.
	fakeClaude := filepath.Join(root, "real-claude")
	if runtime.GOOS == "windows" {
		fakeClaude += ".exe"
	}
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	resolvedClaude, err := filepath.EvalSymlinks(fakeClaude)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXT_PROMPT_CLAUDE_REAL", fakeClaude)
	code := RunClaude([]string{"--output-format", "stream-json", "-p"})
	wantClaude := []string{resolvedClaude, "--output-format", "stream-json", "-p"}
	if code != 42 || !reflect.DeepEqual(gotArgv, wantClaude) {
		t.Fatalf("runClaude passthrough: code=%d argv=%v, want 42 %v", code, gotArgv, wantClaude)
	}
	if platform.Exists(dataDir) {
		t.Fatalf("runClaude created %s despite Confer ancestry", dataDir)
	}

	// 2. ACP shim passes through directly via execPassthrough without creating dataDir.
	gotArgv = nil
	code = runACP("devin", []string{"/bin/real-devin", "acp"}, []string{"acp"}, false)
	wantACP := []string{"/bin/real-devin", "acp"}
	if code != 42 || !reflect.DeepEqual(gotArgv, wantACP) {
		t.Fatalf("runACP passthrough: code=%d argv=%v, want 42 %v", code, gotArgv, wantACP)
	}
	if platform.Exists(dataDir) {
		t.Fatalf("runACP created %s despite Confer ancestry", dataDir)
	}
}
