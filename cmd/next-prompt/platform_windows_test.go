package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
