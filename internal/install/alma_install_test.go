package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestAlmaPluginsDir(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	if got, want := AlmaPluginsDir(a), filepath.Join(a.Home, ".config", "alma", "plugins"); got != want {
		t.Fatalf("default AlmaPluginsDir = %q, want %q", got, want)
	}
	custom := filepath.Join(a.Home, "custom plugins")
	t.Setenv("ALMA_PLUGINS_DIR", custom+string(filepath.Separator))
	if got := AlmaPluginsDir(a); got != custom {
		t.Fatalf("override AlmaPluginsDir = %q, want %q", got, custom)
	}
}

func TestAlmaInstallOnlyWhenDetectedOrNamed(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	if msg, err := installAlmaPlugin(a, false); err != nil || msg != "skipped: Alma not detected" {
		t.Fatalf("undetected install = (%q, %v)", msg, err)
	}
	if _, err := os.Lstat(filepath.Join(a.Home, ".config", "alma")); !os.IsNotExist(err) {
		t.Fatalf("a skipped install created %v", err)
	}

	if err := os.MkdirAll(filepath.Join(a.Home, ".config", "alma"), 0755); err != nil {
		t.Fatal(err)
	}
	if msg, err := installAlmaPlugin(a, false); err != nil || !strings.HasPrefix(msg, "installed in: ") || !strings.Contains(msg, almaRestartHint) {
		t.Fatalf("detected install = (%q, %v)", msg, err)
	}
	if msg, err := installAlmaPlugin(a, false); err != nil || msg != "up to date: "+almaPlugin.dir(a) {
		t.Fatalf("repeated install = (%q, %v)", msg, err)
	}
}

func TestAlmaPluginLifecycle(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	dir := almaPlugin.dir(a)
	other := filepath.Join(AlmaPluginsDir(a), "token-counter", "main.ts")
	testutil.PutInstallFixture(t, other, "// theirs\n", 0644)

	// A refresh never adds the plugin where it is not installed.
	if msg, refreshed, err := refreshAlmaPlugin(a); err != nil || refreshed {
		t.Fatalf("refresh before install = (%q, %v, %v)", msg, refreshed, err)
	}
	if _, err := installAlmaPlugin(a, true); err != nil {
		t.Fatal(err)
	}
	wire, err := os.ReadFile(filepath.Join("..", "..", "paseo-plugin", "server", "turn.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.MustReadRuntimeFile(t, filepath.Join(dir, "turn.ts")); string(got) != string(wire) {
		t.Fatal("installed turn.ts differs from the Paseo plugin's")
	}
	if info, err := InspectAlmaPlugin(a); err != nil || info.Status != ModInstalled || info.Path != dir {
		t.Fatalf("inspect after install = (%+v, %v)", info, err)
	}

	// A user's edit is reported, never overwritten, and survives uninstall.
	main := filepath.Join(dir, "main.ts")
	testutil.PutInstallFixture(t, main, "// mine\n", 0644)
	if info, err := InspectAlmaPlugin(a); err != nil || info.Status != ModModified {
		t.Fatalf("inspect after edit = (%+v, %v)", info, err)
	}
	if _, _, err := refreshAlmaPlugin(a); err == nil || !strings.Contains(err.Error(), "alma plugin file") {
		t.Fatalf("refresh over an edit = %v, want an alma plugin error", err)
	}
	if msg, err := uninstallAlmaPlugin(a); err != nil || !strings.Contains(msg, "preserved local files") {
		t.Fatalf("uninstall over an edit = (%q, %v)", msg, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, main)); got != "// mine\n" {
		t.Fatalf("edited main.ts = %q", got)
	}

	// What is left has no manifest, so a new install refuses to take it over.
	if _, err := installAlmaPlugin(a, true); err == nil || !strings.Contains(err.Error(), "without an installer manifest") {
		t.Fatalf("install over an unmanaged directory = %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := installAlmaPlugin(a, true); err != nil {
		t.Fatal(err)
	}
	if msg, err := uninstallAlmaPlugin(a); err != nil || msg != "removed: "+dir {
		t.Fatalf("clean uninstall = (%q, %v)", msg, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, other)); got != "// theirs\n" {
		t.Fatalf("another plugin changed: %q", got)
	}
}
