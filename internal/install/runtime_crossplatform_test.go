package install

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestWindowsRuntimeAssetsAndUninstall(t *testing.T) {
	a := testutil.ScratchApp(t)
	exe := `C:\Program Files\Next%Prompt\next-prompt.exe`
	if err := materializeRuntimeFor(a, exe, "windows"); err != nil {
		t.Fatal(err)
	}
	plat := platform.LodyPlatform("windows", runtime.GOARCH)
	agyCmd := `acp-shim --source agy --real "%np_lody%\agent-binaries\antigravity\*\` + plat + `\agy.exe;%USERPROFILE%\.local\bin\agy.exe" --`
	devinCmd := `acp-shim --source devin --real "%np_lody%\agent-binaries\devin\*\` + plat + `\bin\devin.exe;%USERPROFILE%\.local\bin\devin.exe" --`
	commands := map[string]string{
		// Canonical launchers.
		"lody/agy.cmd":   agyCmd,
		"lody/devin.cmd": devinCmd,
		"np-claude.cmd":  "claude-shim",
		"np-acp.cmd":     "np-acp",
		// Backwards-compatible aliases.
		"agy.cmd":       agyCmd,
		"devin.cmd":     devinCmd,
		"claude-np.cmd": "claude-shim",
	}
	var manifest runtimeManifest
	if err := json.Unmarshal(testutil.MustReadRuntimeFile(t, a.Path("runtime/"+runtimeManifestName)), &manifest); err != nil {
		t.Fatal(err)
	}
	for name, command := range commands {
		rel := "launchers/" + name
		data := testutil.MustReadRuntimeFile(t, a.Path("runtime/"+rel))
		for _, line := range []string{
			`set "np_bin=%NEXT_PROMPT_BIN%"`,
			`if not defined np_bin set "np_bin=C:\Program Files\Next%%Prompt\next-prompt.exe"`,
			`"%np_bin%" ` + command + " %*",
			"exit /b %errorlevel%",
		} {
			if !strings.Contains(string(data), line+"\r\n") {
				t.Errorf("%s missing %q:\n%s", name, line, data)
			}
		}
		if manifest.Files[rel] != store.SHA256Hex(data) {
			t.Errorf("manifest has wrong digest for %s", rel)
		}
		if ok, err := IsACPLauncher(a.Path("runtime/" + rel)); err != nil || !ok {
			t.Errorf("isACPLauncher(%s) = (%v, %v), want (true, nil)", rel, ok, err)
		}
	}
	for _, name := range []string{
		"bin/np-t3", "bin/t3-np",
		"launchers/lody/agy", "launchers/lody/devin",
		"launchers/t3/agy", "launchers/t3/devin",
		"launchers/np-claude", "launchers/np-acp",
		"launchers/agy", "launchers/devin", "launchers/claude-np", "launchers/t3-devin",
	} {
		if platform.Exists(a.Path("runtime/"+name)) || manifest.Files[name] != "" {
			t.Errorf("Unix asset included in Windows manifest: %s", name)
		}
	}
	for _, name := range []string{"t3-adapter/hook.mjs", "paseo-plugin/paseo-plugin.json", "herdr-mod/mod.json", "herdr-mod/main.js", "herdr-mod/logic.js", "herdr-mod/OVERVIEW.md"} {
		data := testutil.MustReadRuntimeFile(t, a.Path("runtime/"+name))
		if manifest.Files[name] != store.SHA256Hex(data) {
			t.Errorf("shared embedded asset missing from manifest: %s", name)
		}
	}
	edited := a.Path("runtime/launchers/np-acp.cmd")
	testutil.PutInstallFixture(t, edited, "@echo user edit\r\n", 0755)
	if removed, err := removeRuntimeLocked(a); !removed || err != nil {
		t.Fatalf("uninstall returned %t, %v", removed, err)
	}
	for name := range manifest.Files {
		file := a.Path("runtime/" + name)
		if file == edited {
			continue
		}
		if _, err := os.Lstat(file); !os.IsNotExist(err) {
			t.Errorf("tracked asset survived uninstall: %s: %v", name, err)
		}
	}
	if got := string(testutil.MustReadRuntimeFile(t, edited)); got != "@echo user edit\r\n" || platform.Exists(a.Path("runtime/"+runtimeManifestName)) {
		t.Fatalf("uninstall failed to preserve user edit or remove manifest: %q", got)
	}
}
