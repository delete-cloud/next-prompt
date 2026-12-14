package shim

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestWindowsExecutableLookup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATHEXT", ".EXE;.CUSTOM")
	t.Setenv("PATH", dir)
	exe := filepath.Join(dir, "Agent.EXE")
	testutil.PutInstallFixture(t, exe, "Windows executable", 0644)
	testutil.PutInstallFixture(t, filepath.Join(dir, "script.CUSTOM"), "custom extension", 0644)
	testutil.PutInstallFixture(t, filepath.Join(dir, "script.CMD"), "unlisted extension", 0755)
	if !platform.IsExecutableFile(exe) || !platform.IsExecutableFile(filepath.Join(dir, "script.CUSTOM")) ||
		platform.IsExecutableFile(filepath.Join(dir, "script.CMD")) || platform.IsExecutableFile(dir) {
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
	testutil.PutInstallFixture(t, original, "registry executable", 0644)
	if got := install.LodyRegistryEntry("kimchi", registry); got != original {
		t.Fatalf("registry entry = %q, want %q", got, original)
	}
}
