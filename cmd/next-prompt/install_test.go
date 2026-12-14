package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func putInstallFixture(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

func TestHostHookRewriteAndBackup(t *testing.T) {
	a := scratchApp(t)
	for _, host := range a.hostHooks() {
		t.Run(host.source, func(t *testing.T) {
			const other = "echo '<内容>'"
			original := "{\n\t\"keep\" : 9007199254740993,\n\t\"hooks\" : {\"Stop\":[{\"matcher\":\"*\",\"hooks\":[{\"command\":\"" + other + "\"},{\"command\":\"python next_prompt.py hook\"}]}]},\n\t\"next-prompt\" : {\"old\":true},\n\t\"np-shadow\" : {\"old\":true}\n}\n"
			path := host.path
			putInstallFixture(t, path, original, 0640)
			installBackup := t.TempDir()
			exe := filepath.Join(a.home, "bin directory", "next-prompt")
			if _, err := a.editHostHook(host, exe, installBackup, false); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cmdBuf bytes.Buffer
			enc := json.NewEncoder(&cmdBuf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(formatHookCommand(exe, host.source, runtime.GOOS)); err != nil {
				t.Fatal(err)
			}
			command := bytes.TrimSuffix(cmdBuf.Bytes(), []byte("\n"))
			if !bytes.Contains(got, []byte("\n\t\"keep\" : 9007199254740993")) || !bytes.Contains(got, []byte(other)) ||
				!bytes.Contains(got, command) {
				t.Fatalf("lost indentation, raw data, or hook command: %s", got)
			}
			if host.source != "agy" && strings.Contains(string(got), "python next_prompt.py hook") {
				t.Fatal("legacy hook was not removed")
			}
			files, err := os.ReadDir(installBackup)
			if err != nil || len(files) != 1 {
				t.Fatalf("backup entries: %v, %v", files, err)
			}
			before, err := os.ReadFile(filepath.Join(installBackup, files[0].Name()))
			if err != nil || string(before) != original {
				t.Fatal("backup did not preserve original bytes")
			}
			if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0640 {
				t.Fatalf("file mode changed: %v, %v", info, err)
			}
			idempotent := t.TempDir()
			info, _ := os.Stat(path)
			if _, err := a.editHostHook(host, exe, idempotent, false); err != nil {
				t.Fatal(err)
			}
			again, err := os.Stat(path)
			if err != nil || !os.SameFile(info, again) {
				t.Fatal("repeated install rewrote the file")
			}
			if _, err := a.editHostHook(host, exe, t.TempDir(), true); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil || bytes.Contains(after, command) || !strings.Contains(string(after), other) {
				t.Fatalf("uninstall altered other hooks: %s, %v", after, err)
			}
		})
	}
}

func TestLodyRoots(t *testing.T) {
	a := scratchApp(t)
	for _, name := range []string{"LODY_DATA_DIR", "NEXT_PROMPT_LODY_RUNTIMES", "NEXT_PROMPT_LODY_ACP_BIN", "NP_SHADOW_LODY_RUNTIMES", "NP_SHADOW_LODY_ACP_BIN"} {
		t.Setenv(name, "")
	}
	check := func(root, rt, reg string) {
		t.Helper()
		runtime, registry := a.lodyRoots()
		if runtime != filepath.Join(root, rt) || registry != filepath.Join(root, reg) {
			t.Fatalf("runtime=%q registry=%q", runtime, registry)
		}
	}
	check(a.home, ".lody/agent-binaries", ".lody/acp-bin")
	data := filepath.Join(a.home, "lody-data")
	t.Setenv("LODY_DATA_DIR", data)
	check(data, "agent-binaries", "acp-bin")
	t.Setenv("NEXT_PROMPT_LODY_RUNTIMES", filepath.Join(a.home, "rt"))
	check(a.home, "rt", "acp-bin")
	t.Setenv("NEXT_PROMPT_LODY_ACP_BIN", filepath.Join(a.home, "reg"))
	check(a.home, "rt", "reg")
}

func TestClaudeReleaseOrder(t *testing.T) {
	for _, pair := range [][2]string{
		{"2.1.99", "2.1.331"},
		{"2.1.331-rc.2", "2.1.331-rc.10"},
		{"2.1.331-rc.9", "2.1.331"},
		{"2.1.331-1", "2.1.331-alpha"},
	} {
		a, b := claudeReleasePattern.FindStringSubmatch(pair[0]), claudeReleasePattern.FindStringSubmatch(pair[1])
		if a == nil || b == nil || compareClaudeRelease(a, b) >= 0 {
			t.Errorf("misordered releases: %v", pair)
		}
	}
}

func TestReportPairsNativeBeforeOrAfterPrimary(t *testing.T) {
	fixture := []record{
		{"kind": "stop", "sid": "s", "stop_id": "stop", "ts": 10.0},
		{"kind": "prediction_alt", "stop_id": "stop", "text": "原生", "model_id": nativeClaudeModel},
		{"kind": "prompt", "sid": "s", "prompt": "原生"},
		{"kind": "prediction", "stop_id": "stop", "text": "另外一个"},
		{"kind": "prediction_alt", "stop_id": "stop", "text": "另一条"},
	}
	serialized, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var parsed []record
	if err := json.Unmarshal(serialized, &parsed); err != nil {
		t.Fatal(err)
	}
	pairs, dangling := reportPairs(parsed, 1)
	if len(pairs) != 1 || dangling != 0 || !reflect.DeepEqual(pairs[0].alternatives, []record{parsed[1], parsed[4]}) ||
		str(pairs[0].primary["text"]) != "另外一个" || reportMatch("ＡＰＩ！", "api") != "exact" ||
		reportMatch("继续跑测试", "继续跑一个测试") != "near" {
		t.Fatalf("historical pair: %v dangling=%d", pairs, dangling)
	}
}

func TestUTF8BOMStrippedFromJSONInputs(t *testing.T) {
	bom := "\xef\xbb\xbf"
	rec, err := readObject(strings.NewReader(bom+`{"hook_event_name":"UserPromptSubmit","prompt":"hi"}`), true)
	if err != nil || str(rec["prompt"]) != "hi" {
		t.Fatalf("readObject with BOM: rec=%v err=%v", rec, err)
	}
	empty, err := readObject(strings.NewReader(bom+" \r\n"), true)
	if err != nil || len(empty) != 0 {
		t.Fatalf("readObject BOM-only: rec=%v err=%v", empty, err)
	}
	cfg, err := decodeInstallConfig("settings.json", []byte(bom+`{"hooks":{}}`))
	if err != nil || object(cfg["hooks"]) == nil {
		t.Fatalf("decodeInstallConfig with BOM: cfg=%v err=%v", cfg, err)
	}
	home := t.TempDir()
	a := app{home: home, data: home}
	if err := os.WriteFile(a.path("config.json"), []byte(bom+`{"disabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := a.loadConfig()
	if err != nil || string(loaded["disabled"]) != "true" {
		t.Fatalf("loadConfig with BOM: cfg=%v err=%v", loaded, err)
	}
}

func TestPaseoUninstallSymlinkedHomeNoDeadlock(t *testing.T) {
	realRoot := t.TempDir()
	aliasParent := t.TempDir()
	linkRoot := filepath.Join(aliasParent, "alias-root")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}

	realHome := filepath.Join(realRoot, "home")
	realData := filepath.Join(realRoot, "data")
	linkData := filepath.Join(linkRoot, "data")
	paseoDir := filepath.Join(realHome, ".paseo")
	paseoCfg := filepath.Join(paseoDir, "config.json")
	putInstallFixture(t, paseoCfg, `{"pluginsEnabled":true,"plugins":{"other":{"enabled":true}}}`+"\n", 0600)

	t.Setenv("HOME", realHome)
	t.Setenv("USERPROFILE", realHome)
	t.Setenv("APPDATA", filepath.Join(realHome, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(realHome, "AppData", "Local"))
	t.Setenv("PASEO_HOME", paseoDir)
	t.Setenv("NEXT_PROMPT_HOME", realData)
	t.Setenv("NEXT_PROMPT_BIN", "")
	t.Setenv("NEXT_PROMPT_T3_STATE", "")
	t.Setenv("LODY_DATA_DIR", filepath.Join(realHome, ".lody"))
	t.Setenv("NEXT_PROMPT_LODY_RUNTIMES", filepath.Join(realHome, ".lody", "agent-binaries"))
	t.Setenv("NEXT_PROMPT_LODY_ACP_BIN", filepath.Join(realHome, ".lody", "acp-bin"))

	if code, out := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("install --only paseo via real path failed (%d):\n%s", code, out)
	}

	// Switch NEXT_PROMPT_HOME to the symlink alias of the exact same data directory.
	t.Setenv("NEXT_PROMPT_HOME", linkData)
	if code, out := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("reinstall --only paseo via symlinked data dir failed (%d):\n%s", code, out)
	}
	// Restore the real path inside Paseo config to reproduce installing via real path
	// and uninstalling via symlink alias (e.g. /var vs /private/var on macOS).
	putInstallFixture(t, paseoCfg, `{"pluginsEnabled":true,"plugins":{"other":{"enabled":true},"next-prompt":{"source":"directory","path":`+jsonQuote(t, filepath.Join(realData, "runtime", "paseo-plugin"))+`,"enabled":true}}}`+"\n", 0600)

	if code, out := runRuntimeCLI(t, "uninstall", "--only", "paseo,runtime"); code != 0 {
		t.Fatalf("uninstall --only paseo,runtime deadlocked across symlinked data dir (%d):\n%s", code, out)
	}
	if _, err := os.Lstat(filepath.Join(realData, "runtime")); !os.IsNotExist(err) {
		t.Fatalf("runtime directory survived uninstall: %v", err)
	}
	raw, err := os.ReadFile(paseoCfg)
	if err != nil {
		t.Fatal(err)
	}
	_, plugins, err := decodePaseoConfig(paseoCfg, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := plugins["next-prompt"]; exists {
		t.Fatalf("next-prompt entry was not removed from Paseo config: %s", raw)
	}
	if object(plugins["other"])["enabled"] != true {
		t.Fatalf("unrelated Paseo plugin was not preserved: %s", raw)
	}
}

func jsonQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUninstallOnlyT3ActionableMessageAndNoEmptyBackup(t *testing.T) {
	a := runtimeCLIApp(t)
	// Start from a completely absent data dir (scratchApp pre-creates dirs via ensureDirs).
	if err := os.RemoveAll(a.data); err != nil {
		t.Fatal(err)
	}
	code, output := runRuntimeCLI(t, "uninstall", "--only", "t3")
	if code != 0 {
		t.Fatalf("uninstall --only t3 exited %d:\n%s", code, output)
	}
	for _, want := range []string{
		"t3",
		"uninstall --only runtime",
		"local.next-prompt.t3.plist",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("uninstall --only t3 missing %q:\n%s", want, output)
		}
	}
	for _, forbidden := range []string{"grok", "nothing to install", "backups:"} {
		if strings.Contains(output, forbidden) {
			t.Errorf("uninstall --only t3 unexpectedly printed %q:\n%s", forbidden, output)
		}
	}
	if _, err := os.Lstat(a.path("backups")); !os.IsNotExist(err) {
		t.Fatalf("uninstall --only t3 created backups directory: %v", err)
	}
}

func TestInstallSuppressesGrokNoiseAndCreatesBackupsLazily(t *testing.T) {
	t.Run("non-hook install targets suppress grok line and skip empty backups", func(t *testing.T) {
		for _, target := range []string{"runtime", "t3", "paseo", "lody"} {
			t.Run(target, func(t *testing.T) {
				a := runtimeCLIApp(t)
				code, output := runRuntimeCLI(t, "install", "--only", target)
				if code != 0 {
					t.Fatalf("install --only %s exited %d:\n%s", target, code, output)
				}
				if strings.Contains(output, "nothing to install") || strings.Contains(output, "grok") {
					t.Errorf("install --only %s printed noisy grok line:\n%s", target, output)
				}
				if strings.Contains(output, "backups:") {
					t.Errorf("install --only %s printed backups line with no modified config:\n%s", target, output)
				}
				if entries, err := os.ReadDir(a.path("backups")); err == nil && len(entries) != 0 {
					t.Errorf("install --only %s created empty backup dir(s): %v", target, entries)
				}
			})
		}
	})

	t.Run("uninstall suppresses grok line even for full or hook targets", func(t *testing.T) {
		a := runtimeCLIApp(t)
		codex := filepath.Join(a.home, ".codex", "hooks.json")
		putInstallFixture(t, codex, "{}\n", 0600)
		code, output := runRuntimeCLI(t, "install", "--only", "codex")
		if code != 0 {
			t.Fatalf("install --only codex exited %d:\n%s", code, output)
		}
		if !strings.Contains(output, "grok") || !strings.Contains(output, "backups:") {
			t.Fatalf("install --only codex modifying hooks should report grok note and backup dir:\n%s", output)
		}
		backups, err := filepath.Glob(a.path("backups/*/*"))
		if err != nil || len(backups) != 1 {
			t.Fatalf("expected 1 lazy backup file after codex install, got %v (%v)", backups, err)
		}

		for _, args := range [][]string{{"uninstall"}, {"uninstall", "--only", "codex"}, {"uninstall", "--only", "runtime"}} {
			code, output := runRuntimeCLI(t, args...)
			if code != 0 {
				t.Fatalf("%v exited %d:\n%s", args, code, output)
			}
			if strings.Contains(output, "nothing to install") || strings.Contains(output, "grok") {
				t.Errorf("%v printed noisy grok line:\n%s", args, output)
			}
		}
	})
}

func TestCIReleaseAndWindowsE2EGates(t *testing.T) {
	readRepoFile := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data)
	}

	ci := readRepoFile(".github/workflows/ci.yml")
	if strings.Contains(ci, "bin/agy") || strings.Contains(ci, "paste-next-prompt.sh.in") {
		t.Errorf("ci.yml still references removed legacy scripts:\n%s", ci)
	}
	for _, want := range []string{
		`for f in bin/np-t3 raycast/paste-next-prompt.sh tests/run.sh; do`,
		`sh -n "$f"`,
		`node tests/test_t3_patch.mjs .`,
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml missing %q", want)
		}
	}

	release := readRepoFile(".github/workflows/release.yml")
	for _, want := range []string{
		`for f in bin/np-t3 raycast/paste-next-prompt.sh tests/run.sh; do`,
		`sh -n "$f"`,
		`sh tests/run.sh`,
	} {
		if !strings.Contains(release, want) {
			t.Errorf("release.yml missing %q", want)
		}
	}

	ps1 := readRepoFile(".github/scripts/test-windows-e2e.ps1")
	for _, want := range []string{
		`finally`,
		`savedEnv`,
		`cmd.exe`,
		`win-cmd-devin`,
		`runtime\launchers\lody\agy.cmd`,
		`runtime\launchers\lody\devin.cmd`,
		`runtime\launchers\np-claude.cmd`,
		`runtime\launchers\np-acp.cmd`,
		`runtime\launchers\agy.cmd`,
		`runtime\launchers\devin.cmd`,
		`runtime\launchers\claude-np.cmd`,
		`NEXT_PROMPT_DISABLE`,
	} {
		if !strings.Contains(ps1, want) {
			t.Errorf("test-windows-e2e.ps1 missing %q", want)
		}
	}
}
