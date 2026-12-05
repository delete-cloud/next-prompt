package main

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestWindowsRuntimeAssetsAndUninstall(t *testing.T) {
	a := scratchApp(t)
	exe := `C:\Program Files\Next%Prompt\next-prompt.exe`
	if err := a.materializeRuntimeFor(exe, "windows"); err != nil {
		t.Fatal(err)
	}
	plat := lodyPlatform("windows", runtime.GOARCH)
	commands := map[string]string{
		"agy.cmd":       `acp-shim --source agy --real "%np_lody%\agent-binaries\antigravity\*\` + plat + `\agy.exe;%USERPROFILE%\.local\bin\agy.exe" --`,
		"devin.cmd":     `acp-shim --source devin --real "%np_lody%\agent-binaries\devin\*\` + plat + `\bin\devin.exe;%USERPROFILE%\.local\bin\devin.exe" --`,
		"claude-np.cmd": "claude-shim",
		"np-acp.cmd":    "np-acp",
	}
	var manifest runtimeManifest
	if err := json.Unmarshal(mustReadRuntimeFile(t, a.path("runtime/"+runtimeManifestName)), &manifest); err != nil {
		t.Fatal(err)
	}
	for name, command := range commands {
		rel := "launchers/" + name
		data := mustReadRuntimeFile(t, a.path("runtime/"+rel))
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
		if manifest.Files[rel] != sha256Hex(data) {
			t.Errorf("manifest has wrong digest for %s", rel)
		}
	}
	for _, name := range []string{"bin/t3-np", "launchers/agy", "launchers/t3/agy"} {
		if exists(a.path("runtime/"+name)) || manifest.Files[name] != "" {
			t.Errorf("Unix asset included in Windows manifest: %s", name)
		}
	}
	for _, name := range []string{"t3-adapter/hook.mjs", "paseo-plugin/paseo-plugin.json"} {
		data := mustReadRuntimeFile(t, a.path("runtime/"+name))
		if manifest.Files[name] != sha256Hex(data) {
			t.Errorf("shared embedded asset missing from manifest: %s", name)
		}
	}
	edited := a.path("runtime/launchers/np-acp.cmd")
	putInstallFixture(t, edited, "@echo user edit\r\n", 0755)
	if removed, err := a.removeRuntimeLocked(); !removed || err != nil {
		t.Fatalf("uninstall returned %t, %v", removed, err)
	}
	for name := range manifest.Files {
		file := a.path("runtime/" + name)
		if file == edited {
			continue
		}
		if _, err := os.Lstat(file); !os.IsNotExist(err) {
			t.Errorf("tracked asset survived uninstall: %s: %v", name, err)
		}
	}
	if got := string(mustReadRuntimeFile(t, edited)); got != "@echo user edit\r\n" || exists(a.path("runtime/"+runtimeManifestName)) {
		t.Fatalf("uninstall failed to preserve user edit or remove manifest: %q", got)
	}
}
