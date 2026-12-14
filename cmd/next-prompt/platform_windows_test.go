package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsExecutableLookup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATHEXT", ".EXE;.CUSTOM")
	t.Setenv("PATH", dir)
	exe := filepath.Join(dir, "Agent.EXE")
	putInstallFixture(t, exe, "Windows executable", 0644)
	putInstallFixture(t, filepath.Join(dir, "script.CUSTOM"), "custom extension", 0644)
	putInstallFixture(t, filepath.Join(dir, "script.CMD"), "unlisted extension", 0755)
	if !isExecutableFile(exe) || !isExecutableFile(filepath.Join(dir, "script.CUSTOM")) ||
		isExecutableFile(filepath.Join(dir, "script.CMD")) || isExecutableFile(dir) {
		t.Fatal("executable check did not enforce regular files and case-insensitive PATHEXT")
	}
	if path, status := findCustomACP("Agent", nil); !strings.EqualFold(path, exe) || status != 0 {
		t.Fatalf("PATH lookup returned %q, %d, want %q", path, status, exe)
	}
	if path, status := findCustomACP(exe, nil); path != exe || status != 0 {
		t.Fatalf("explicit path lookup returned %q, %d, want %q", path, status, exe)
	}
	registry := filepath.Join(dir, "registry")
	original := filepath.Join(registry, "bin", "kimchi.exe")
	putInstallFixture(t, original, "registry executable", 0644)
	if got := lodyRegistryEntry("kimchi", registry); got != original {
		t.Fatalf("registry entry = %q, want %q", got, original)
	}
}

func TestWindowsNativeLodyEntrypoint(t *testing.T) {
	const helper = "NEXT_PROMPT_TEST_LAUNCHER_CHILD"
	if os.Getenv(helper) == "1" {
		path, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(path, ".next-prompt-orig") {
			main()
			t.Fatal("launcher entrypoint returned")
		}
		var args []string
		for i, arg := range os.Args[1:] {
			if arg == "--" {
				args = os.Args[i+2:]
				break
			}
		}
		if err := json.NewEncoder(os.Stdout).Encode(struct {
			Args []string `json:"args"`
			Shim string   `json:"shim"`
		}{args, os.Getenv("NEXT_PROMPT_SHIM")}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(23)
	}

	a := runtimeCLIApp(t)
	dir := filepath.Join(a.home, "Lody runtime with spaces")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	payload := mustReadRuntimeFile(t, self)
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "devin.exe")
	putInstallFixture(t, exe, string(payload), 0755)
	putInstallFixture(t, path, string(payload), 0755)
	if change, err := wrapLody(exe, lodyEntry{source: "devin", path: path, always: true}); err != nil || change != "launcher installed" {
		t.Fatalf("wrap returned %q, %v", change, err)
	}
	for _, key := range []string{"NEXT_PROMPT_SHIM", "NP_SHADOW_SHIM", "NEXT_PROMPT_DISABLE", "NP_SHADOW_DISABLE", "LODY_TITLE_AGENT"} {
		t.Setenv(key, "")
	}
	t.Setenv(helper, "1")
	args := []string{"argument with spaces", "中文", `literal"quote`}
	for _, tc := range []struct{ name, bypass, shim string }{
		{"ACP proxy", "", "1"},
		{"passthrough", "NP_SHADOW_DISABLE", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.bypass != "" {
				t.Setenv(tc.bypass, "1")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, path, append([]string{"-test.run=^TestWindowsNativeLodyEntrypoint$", "--"}, args...)...)
			output, err := cmd.CombinedOutput()
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 23 {
				t.Fatalf("launcher failed to propagate original exit 23: %v, output %s", err, output)
			}
			var got struct {
				Args []string
				Shim string
			}
			if err := json.Unmarshal(output, &got); err != nil || !slices.Equal(got.Args, args) || got.Shim != tc.shim {
				t.Fatalf("original received %+v, want args=%q, shim=%q: %v; output %s", got, args, tc.shim, err, output)
			}
		})
	}
}

func assertProtectedDACL(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("Control(%s): %v", path, err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("%s DACL is not protected (control=0x%x)", path, control)
	}
}

func TestCreatePrivateFileExclusiveUnderGC(t *testing.T) {
	dir := t.TempDir()
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			_ = make([]byte, 64*1024)
			runtime.GC()
		}
	}()
	defer func() {
		stop.Store(true)
		<-done
	}()

	for i := 0; i < 64; i++ {
		runtime.GC()
		path := filepath.Join(dir, fmt.Sprintf("private-%02d.json", i))
		f, err := createPrivateFileExclusive(path)
		if err != nil {
			t.Fatalf("iteration %d: createPrivateFileExclusive: %v", i, err)
		}
		payload := fmt.Sprintf("{\"iter\":%d}\n", i)
		if _, err := f.WriteString(payload); err != nil {
			_ = f.Close()
			t.Fatalf("iteration %d: write: %v", i, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("iteration %d: close: %v", i, err)
		}
		got, err := readFileShareDelete(path)
		if err != nil || string(got) != payload {
			t.Fatalf("iteration %d: read back = (%q, %v), want %q", i, string(got), err, payload)
		}
		if i == 0 || i == 63 {
			assertProtectedDACL(t, path)
		}
	}
}

func TestHideChildWindowWindows(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "echo", "ok")
	hideChildWindow(cmd)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("hideChildWindow on nil SysProcAttr = %+v", cmd.SysProcAttr)
	}

	existing := exec.Command("cmd.exe", "/c", "echo", "ok")
	existing.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:    windows.CREATE_NEW_PROCESS_GROUP,
		NoInheritHandles: true,
		CmdLine:          "keep-me",
	}
	hideChildWindow(existing)
	wantFlags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
	if existing.SysProcAttr.CreationFlags != wantFlags || !existing.SysProcAttr.HideWindow ||
		!existing.SysProcAttr.NoInheritHandles || existing.SysProcAttr.CmdLine != "keep-me" {
		t.Fatalf("hideChildWindow clobbered existing SysProcAttr: %+v", existing.SysProcAttr)
	}
}

func TestAtomicFilePrivateDACLWindows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ignored.json")
	if err := atomicFile(path, []byte(`{"v":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	assertProtectedDACL(t, path)
}

func TestSameResolvedPathWindowsCaseInsensitive(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "MixedCaseDir")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if !sameResolvedPath(sub, strings.ToLower(sub)) {
		t.Fatalf("sameResolvedPath(%q, %q) = false, want true on Windows", sub, strings.ToLower(sub))
	}
}
