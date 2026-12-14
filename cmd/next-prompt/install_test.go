package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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

func TestEditHostHookDetectsConcurrentExternalWrite(t *testing.T) {
	a := scratchApp(t)
	host := a.hostHooks()[0]
	original := "{\"keep\": 1}\n"
	putInstallFixture(t, host.path, original, 0600)
	concurrent := "{\"keep\": 1, \"external\": true}\n"
	beforeHookRename = func(path string) {
		_ = os.WriteFile(path, []byte(concurrent), 0600)
	}
	t.Cleanup(func() { beforeHookRename = nil })
	_, err := a.editHostHook(host, "/bin/next-prompt", t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), "changed concurrently") {
		t.Fatalf("expected concurrent modification error, got %v", err)
	}
	got, err := os.ReadFile(host.path)
	if err != nil || string(got) != concurrent {
		t.Fatalf("concurrent external edit was clobbered: got=%q err=%v", got, err)
	}
}

func TestEditHostHookRefusesConcurrentCreate(t *testing.T) {
	a := scratchApp(t)
	host := a.hostHooks()[3] // agy is the one host whose settings file install may create
	if host.source != "agy" {
		t.Fatalf("host order changed: %+v", host)
	}
	if err := os.MkdirAll(filepath.Dir(host.path), 0700); err != nil {
		t.Fatal(err)
	}
	external := "{\"external\": true}\n"
	beforeHookRename = func(path string) {
		_ = os.WriteFile(path, []byte(external), 0600)
	}
	t.Cleanup(func() { beforeHookRename = nil })
	_, err := a.editHostHook(host, "/bin/next-prompt", t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), "created concurrently") {
		t.Fatalf("expected concurrent create error, got %v", err)
	}
	got, err := os.ReadFile(host.path)
	if err != nil || string(got) != external {
		t.Fatalf("concurrently created file was replaced: got=%q err=%v", got, err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(host.path), ".next-prompt.tmp-*"))
	if len(leftovers) != 0 {
		t.Fatalf("staged files left behind: %v", leftovers)
	}
}

func TestAudit04_EmptyOnlyFlagRejectedBeforeMutation(t *testing.T) {
	a := runtimeCLIApp(t)
	codex := filepath.Join(a.home, ".codex", "hooks.json")
	putInstallFixture(t, codex, `{"hooks":{}}`, 0600)
	if code, out := runRuntimeCLI(t, "install", "--only", "codex,runtime"); code != 0 {
		t.Fatalf("setup install failed (%d):\n%s", code, out)
	}
	beforeCodex := string(mustReadRuntimeFile(t, codex))
	if !hasOwnedHook(codex) {
		t.Fatalf("expected codex hook installed: %s", beforeCodex)
	}

	for _, args := range [][]string{
		{"uninstall", "--only", ""},
		{"uninstall", "--only", " , "},
		{"uninstall", "--only="},
		{"install", "--only", ""},
		{"install", "--only", "   "},
	} {
		code, out := runRuntimeCLI(t, args...)
		if code == 0 {
			t.Fatalf("command %v unexpectedly succeeded:\n%s", args, out)
		}
		if !strings.Contains(out, "--only") {
			t.Fatalf("command %v error did not mention --only:\n%s", args, out)
		}
		if got := string(mustReadRuntimeFile(t, codex)); got != beforeCodex {
			t.Fatalf("command %v mutated codex hooks:\ngot=%s\nwant=%s", args, got, beforeCodex)
		}
		if _, err := os.Stat(a.path("runtime")); err != nil {
			t.Fatalf("command %v removed runtime directory: %v", args, err)
		}
	}
}

func TestAudit05_OwnedHookDoesNotStripForeignScripts(t *testing.T) {
	foreign := []string{
		"python3 /tools/check_next_prompt.py",
		"python3 /tools/my_np_shadow.py --verify",
		"python3 /tools/check.py /project/next_prompt.py",
		"python3 /tools/check.py /project/next_prompt.py hook",
		"echo next_prompt.py hook",
		"/usr/local/bin/other-tool --flag next-prompt-hook-extra",
		"echo next-prompt hookish",
		"python3 /tools/next_prompt.py_backup.sh",
	}
	for _, cmd := range foreign {
		if ownedHook(cmd) {
			t.Errorf("ownedHook(%q) = true, want false", cmd)
		}
	}
	owned := []string{
		"python next_prompt.py hook",
		`python3 -I "/opt/my dir/next_prompt.py" hook --source codex`,
		`python3 /Users/me/np_shadow.py hook`,
		`C:\tools\next_prompt.py hook --source claude`,
		formatHookCommand("/usr/local/bin/next-prompt", "codex", "darwin"),
		formatHookCommand(`C:\Program Files\next-prompt.exe`, "codex", "windows"),
	}
	for _, cmd := range owned {
		if !ownedHook(cmd) {
			t.Errorf("ownedHook(%q) = false, want true", cmd)
		}
	}

	a := runtimeCLIApp(t)
	codex := filepath.Join(a.home, ".codex", "hooks.json")
	content := `{"hooks":{"Stop":[{"hooks":[{"command":"python3 /tools/check_next_prompt.py"}]}]}}` + "\n"
	putInstallFixture(t, codex, content, 0600)
	if hasOwnedHook(codex) {
		t.Fatal("hasOwnedHook returned true for foreign check_next_prompt.py hook")
	}
	if code, out := runRuntimeCLI(t, "uninstall", "--only", "codex"); code != 0 {
		t.Fatalf("uninstall failed (%d):\n%s", code, out)
	}
	if got := string(mustReadRuntimeFile(t, codex)); !strings.Contains(got, "check_next_prompt.py") {
		t.Fatalf("uninstall stripped unrelated hook: %s", got)
	}
}

func TestV018InstallAmbientEnvIsolation(t *testing.T) {
	sentinel := t.TempDir()
	t.Setenv("PASEO_HOME", sentinel)
	t.Setenv("NEXT_PROMPT_T3_STATE", sentinel)
	t.Setenv("LODY_DATA_DIR", sentinel)
	t.Setenv("APPDATA", sentinel)

	isolateAmbientEnv(t)

	for _, key := range []string{"PASEO_HOME", "NEXT_PROMPT_T3_STATE", "LODY_DATA_DIR", "APPDATA"} {
		if got := os.Getenv(key); got != "" {
			t.Fatalf("isolateAmbientEnv did not clear %s: got %q", key, got)
		}
	}
	home := t.TempDir()
	a := app{home: home, data: t.TempDir()}
	if got := a.paseoConfigPath(); !insidePath(home, got) {
		t.Fatalf("paseoConfigPath = %q, want under %q", got, home)
	}
	rt, reg := a.lodyRoots()
	if !insidePath(home, rt) || !insidePath(home, reg) {
		t.Fatalf("lodyRoots = (%q, %q), want under %q", rt, reg, home)
	}
}

func TestV018InstallWindowsDevinHookPath(t *testing.T) {
	t.Run("windows uses APPDATA when set and legacy absent", func(t *testing.T) {
		home := t.TempDir()
		appData := filepath.Join(home, "AppData", "Roaming")
		got := devinHookPath(home, "windows", appData)
		want := filepath.Join(appData, "devin", "config.json")
		if got != want {
			t.Fatalf("devinHookPath = %q, want %q", got, want)
		}
	})

	t.Run("windows prefers APPDATA when both APPDATA and legacy exist", func(t *testing.T) {
		home := t.TempDir()
		appData := filepath.Join(home, "AppData", "Roaming")
		winPath := filepath.Join(appData, "devin", "config.json")
		legacy := filepath.Join(home, ".config", "devin", "config.json")
		putInstallFixture(t, winPath, "{}\n", 0600)
		putInstallFixture(t, legacy, "{}\n", 0600)
		if got := devinHookPath(home, "windows", appData); got != winPath {
			t.Fatalf("devinHookPath = %q, want %q", got, winPath)
		}
	})

	t.Run("windows falls back to legacy when legacy exists and APPDATA file does not", func(t *testing.T) {
		home := t.TempDir()
		appData := filepath.Join(home, "AppData", "Roaming")
		legacy := filepath.Join(home, ".config", "devin", "config.json")
		putInstallFixture(t, legacy, "{}\n", 0600)
		if got := devinHookPath(home, "windows", appData); got != legacy {
			t.Fatalf("devinHookPath = %q, want %q", got, legacy)
		}
	})

	t.Run("windows falls back to legacy when APPDATA is empty", func(t *testing.T) {
		home := t.TempDir()
		legacy := filepath.Join(home, ".config", "devin", "config.json")
		if got := devinHookPath(home, "windows", ""); got != legacy {
			t.Fatalf("devinHookPath = %q, want %q", got, legacy)
		}
	})

	t.Run("unix ignores APPDATA and always uses legacy config path", func(t *testing.T) {
		home := t.TempDir()
		appData := filepath.Join(home, "AppData", "Roaming")
		putInstallFixture(t, filepath.Join(appData, "devin", "config.json"), "{}\n", 0600)
		legacy := filepath.Join(home, ".config", "devin", "config.json")
		for _, goos := range []string{"darwin", "linux"} {
			if got := devinHookPath(home, goos, appData); got != legacy {
				t.Fatalf("devinHookPath(%s) = %q, want %q", goos, got, legacy)
			}
		}
	})

	t.Run("windowsAppData isolates scratch app.home from ambient APPDATA", func(t *testing.T) {
		home := t.TempDir()
		outside := t.TempDir()
		t.Setenv("APPDATA", outside)
		a := app{home: home, data: t.TempDir()}
		if got := a.windowsAppData(); got != "" {
			t.Fatalf("windowsAppData leaked outside dir %q for scratch home %q", got, home)
		}
		inside := filepath.Join(home, "AppData", "Roaming")
		t.Setenv("APPDATA", inside)
		if got := a.windowsAppData(); got != inside {
			t.Fatalf("windowsAppData = %q, want %q", got, inside)
		}
	})

	t.Run("runtimeCLIApp isolates APPDATA and LOCALAPPDATA under scratch home", func(t *testing.T) {
		outside := t.TempDir()
		t.Setenv("APPDATA", outside)
		t.Setenv("LOCALAPPDATA", outside)
		a := runtimeCLIApp(t)
		gotAppData := os.Getenv("APPDATA")
		gotLocal := os.Getenv("LOCALAPPDATA")
		if !insidePath(a.home, gotAppData) || !insidePath(a.home, gotLocal) {
			t.Fatalf("runtimeCLIApp leaked APPDATA=%q LOCALAPPDATA=%q outside home=%q", gotAppData, gotLocal, a.home)
		}
		gotDevin := devinHookPath(a.home, "windows", a.windowsAppData())
		if !insidePath(a.home, gotDevin) {
			t.Fatalf("devinHookPath escaped runtimeCLIApp home: %q not under %q", gotDevin, a.home)
		}
	})
}

func TestV018InstallShortBackupNameAndCollisionFree(t *testing.T) {
	root := t.TempDir()
	backup := t.TempDir()

	codexPath := filepath.Join(root, ".codex", "hooks.json")
	agyPath := filepath.Join(root, ".gemini", "config", "hooks.json")
	codexOrig := []byte("{\"host\":\"codex\"}\n")
	agyOrig := []byte("{\"host\":\"agy\"}\n")
	putInstallFixture(t, codexPath, string(codexOrig), 0600)
	putInstallFixture(t, agyPath, string(agyOrig), 0600)

	codexReal, err := filepath.EvalSymlinks(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	agyReal, err := filepath.EvalSymlinks(agyPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := replaceInstallConfig(codexPath, codexReal, backup, codexOrig, []byte("{\"host\":\"codex\",\"updated\":true}\n"), 0600, false); err != nil {
		t.Fatalf("replaceInstallConfig(codex): %v", err)
	}
	if err := replaceInstallConfig(agyPath, agyReal, backup, agyOrig, []byte("{\"host\":\"agy\",\"updated\":true}\n"), 0600, false); err != nil {
		t.Fatalf("replaceInstallConfig(agy): %v", err)
	}

	wantCodexName := "hooks.json-" + sha1Hex(filepath.Clean(codexPath))[:8]
	wantAgyName := "hooks.json-" + sha1Hex(filepath.Clean(agyPath))[:8]
	if wantCodexName == wantAgyName {
		t.Fatalf("hash collision between %q and %q", codexPath, agyPath)
	}
	if got := installBackupName(codexPath); got != wantCodexName {
		t.Fatalf("installBackupName(codex) = %q, want %q", got, wantCodexName)
	}
	if got := installBackupName(agyPath); got != wantAgyName {
		t.Fatalf("installBackupName(agy) = %q, want %q", got, wantAgyName)
	}

	entries, err := os.ReadDir(backup)
	if err != nil || len(entries) != 2 {
		t.Fatalf("backup dir entries = %v (err=%v), want 2", entries, err)
	}
	gotCodex, err := os.ReadFile(filepath.Join(backup, wantCodexName))
	if err != nil || !bytes.Equal(gotCodex, codexOrig) {
		t.Fatalf("codex backup = (%q, %v), want %q", gotCodex, err, codexOrig)
	}
	gotAgy, err := os.ReadFile(filepath.Join(backup, wantAgyName))
	if err != nil || !bytes.Equal(gotAgy, agyOrig) {
		t.Fatalf("agy backup = (%q, %v), want %q", gotAgy, err, agyOrig)
	}

	// Deeply nested path (>200 chars) still produces a short basename well under MAX_PATH.
	deepDir := root
	for i := 0; i < 10; i++ {
		deepDir = filepath.Join(deepDir, fmt.Sprintf("nested-directory-segment-%02d", i))
	}
	deepPath := filepath.Join(deepDir, "settings.json")
	if len(deepPath) < 220 {
		t.Fatalf("test setup error: deepPath len = %d, want >= 220", len(deepPath))
	}
	deepName := installBackupName(deepPath)
	if len(deepName) != len("settings.json-")+8 || strings.Contains(deepName, "__") || strings.Contains(deepName, ":") {
		t.Fatalf("unexpected deep backup name %q (len=%d)", deepName, len(deepName))
	}
	deepOrig := []byte("{\"deep\":true}\n")
	putInstallFixture(t, deepPath, string(deepOrig), 0600)
	deepReal, err := filepath.EvalSymlinks(deepPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := replaceInstallConfig(deepPath, deepReal, backup, deepOrig, []byte("{\"deep\":false}\n"), 0600, false); err != nil {
		t.Fatalf("replaceInstallConfig(deep): %v", err)
	}
	gotDeep, err := os.ReadFile(filepath.Join(backup, deepName))
	if err != nil || !bytes.Equal(gotDeep, deepOrig) {
		t.Fatalf("deep backup = (%q, %v), want %q", gotDeep, err, deepOrig)
	}
}

func TestV018InstallWindowsLongPath(t *testing.T) {
	makeDrivePath := func(totalLen int) string {
		prefix := `C:\Users\dev\`
		return prefix + strings.Repeat("a", totalLen-len(prefix))
	}
	makeUNCPath := func(totalLen int) string {
		prefix := `\\fileserver\share\`
		return prefix + strings.Repeat("b", totalLen-len(prefix))
	}

	p247 := makeDrivePath(247)
	p248 := makeDrivePath(248)
	p280 := makeDrivePath(280)
	unc247 := makeUNCPath(247)
	unc248 := makeUNCPath(248)
	unc280 := makeUNCPath(280)

	slashLong := "C:/Users/dev/" + strings.Repeat("segment/", 32) + "skip/../hooks.json"
	wantSlashLong := `\\?\C:\Users\dev\` + strings.Repeat(`segment\`, 32) + "hooks.json"

	uncSlashLong := "//fileserver/share/" + strings.Repeat("dir/", 60) + "a/../config.json"
	wantUNCSlashLong := `\\?\UNC\fileserver\share\` + strings.Repeat(`dir\`, 60) + "config.json"

	dotShrink := `C:\Users\dev\` + strings.Repeat(`.\`, 130) + "short.json"
	wantDotShrink := `C:\Users\dev\short.json`

	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"short drive path unchanged", `C:\Users\dev\config.json`, `C:\Users\dev\config.json`},
		{"247-char drive path unchanged", p247, p247},
		{"248-char drive path prefixed", p248, `\\?\` + p248},
		{"280-char drive path prefixed", p280, `\\?\` + p280},
		{"forward slashes and dotdot normalized before prefix", slashLong, wantSlashLong},
		{"raw >=248 that cleans below 248 returns cleaned short path", dotShrink, wantDotShrink},
		{"247-char UNC path unchanged", unc247, unc247},
		{"248-char UNC path prefixed", unc248, `\\?\UNC\` + unc248[2:]},
		{"280-char UNC path prefixed", unc280, `\\?\UNC\` + unc280[2:]},
		{"forward slash UNC path normalized and prefixed", uncSlashLong, wantUNCSlashLong},
		{"already extended drive path untouched", `\\?\` + p280, `\\?\` + p280},
		{"already extended UNC path untouched", `\\?\UNC\` + unc280[2:], `\\?\UNC\` + unc280[2:]},
		{"device path untouched", `\\.\` + strings.Repeat("d", 260), `\\.\` + strings.Repeat("d", 260)},
		{"NT object path untouched", `\??\` + p280, `\??\` + p280},
		{"relative long path untouched", strings.Repeat("rel\\", 70) + "file.json", strings.Repeat("rel\\", 70) + "file.json"},
		{"drive-relative long path untouched", `C:` + strings.Repeat("r\\", 130) + "f.json", `C:` + strings.Repeat("r\\", 130) + "f.json"},
		{"rooted without drive long path untouched", `\` + strings.Repeat("r\\", 130) + "f.json", `\` + strings.Repeat("r\\", 130) + "f.json"},
		{"malformed UNC host-only untouched", `\\` + strings.Repeat("h", 260), `\\` + strings.Repeat("h", 260)},
		{"malformed triple-slash UNC untouched", `\\\` + strings.Repeat("x", 260), `\\\` + strings.Repeat("x", 260)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := toWindowsLongPath(tc.in); got != tc.want {
				t.Fatalf("toWindowsLongPath(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}

	// Real filesystem round-trip through createPrivateFileExclusive + readFileShareDelete on a >250-char path.
	dir := t.TempDir()
	for len(dir) < 252 {
		dir = filepath.Join(dir, "long-path-segment-0123456789")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "private-backup.json")
	if len(target) < 260 {
		t.Fatalf("test setup error: target len = %d, want >= 260", len(target))
	}
	payload := []byte("{\"secret\":\"ok\"}\n")
	f, err := createPrivateFileExclusive(target)
	if err != nil {
		t.Fatalf("createPrivateFileExclusive(%d-char path): %v", len(target), err)
	}
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := readFileShareDelete(target)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("readFileShareDelete(%d-char path) = (%q, %v), want %q", len(target), got, err, payload)
	}
}

func TestV018InstallLodyGitlabDuo(t *testing.T) {
	if got := lodyRegistryCommand["gitlab-duo"]; got != "duo-*-*" {
		t.Fatalf("lodyRegistryCommand[\"gitlab-duo\"] = %q, want %q", got, "duo-*-*")
	}
	if includes(lodyExcluded, "gitlab-duo") {
		t.Fatal("gitlab-duo must not be excluded")
	}

	candidates := []string{
		"duo-darwin-arm64",
		"duo-darwin-x64-baseline",
		"duo-linux-arm64",
		"duo-linux-x64",
		"duo-windows-arm64.exe",
		"duo-windows-x64-baseline.exe",
	}
	for _, bin := range candidates {
		if runtime.GOOS == "windows" && !strings.HasSuffix(bin, ".exe") {
			continue
		}
		t.Run(bin, func(t *testing.T) {
			dir := t.TempDir()
			selected := filepath.Join(dir, bin)
			putInstallFixture(t, selected, "real", 0700)
			for _, decoy := range []string{
				"duo-helper",
				"gitlab-duo-helper",
				"bin/duo",
				"libduo.dylib",
				bin + ".next-prompt-orig",
				bin + ".next-prompt.tmp",
				bin + lodyLauncherSuffix,
			} {
				putInstallFixture(t, filepath.Join(dir, decoy), "decoy", 0700)
			}
			if got := lodyRegistryEntry("gitlab-duo", dir); got != selected {
				t.Fatalf("lodyRegistryEntry(gitlab-duo) = %q, want %q", got, selected)
			}

			// Adding a second matching binary must fail closed as ambiguous.
			second := "duo-other-arch"
			if runtime.GOOS == "windows" {
				second += ".exe"
			}
			putInstallFixture(t, filepath.Join(dir, second), "second", 0700)
			if got := lodyRegistryEntry("gitlab-duo", dir); got != "" {
				t.Fatalf("expected ambiguity to return empty, got %q", got)
			}
		})
	}
}

func TestV019WindowsDevinUninstallCleansBothAppDataAndLegacy(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join(home, "AppData", "Roaming")
	winPath := filepath.Join(appData, "devin", "config.json")
	legacyPath := filepath.Join(home, ".config", "devin", "config.json")

	// Seed realistic next-prompt-owned Devin hooks (with the required ownership marker) plus an
	// unrelated hook in both %APPDATA%\devin\config.json and legacy ~/.config/devin/config.json.
	ownedCmd := formatHookCommand(`C:\Users\dev\.local\bin\next-prompt.exe`, "devin", "windows")
	cfgObj := record{
		"hooks": record{
			"Stop": []record{{"hooks": []record{{"type": "command", "command": ownedCmd}}}},
			"UserPromptSubmit": []record{{"hooks": []record{
				{"type": "command", "command": ownedCmd},
				{"type": "command", "command": "other-tool keep-me"},
			}}},
		},
	}
	hookBytes, err := json.Marshal(cfgObj)
	if err != nil {
		t.Fatal(err)
	}
	hookBody := string(hookBytes) + "\n"
	putInstallFixture(t, winPath, hookBody, 0600)
	putInstallFixture(t, legacyPath, hookBody, 0600)

	// Precondition: both files MUST be recognized as containing owned hooks before uninstall.
	for _, p := range []string{winPath, legacyPath} {
		if !hasOwnedHook(p) {
			t.Fatalf("test setup error: %s not recognized by hasOwnedHook before uninstall", p)
		}
	}

	paths := devinHookPaths(home, "windows", appData)
	if len(paths) != 2 || paths[0] != winPath || paths[1] != legacyPath {
		t.Fatalf("devinHookPaths(windows) = %v, want [%s, %s]", paths, winPath, legacyPath)
	}

	a := app{home: home, data: t.TempDir()}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	backup := t.TempDir()
	targets := a.hostHooksFor("windows", appData, true)
	var devinTargets []hostHook
	for _, target := range targets {
		if target.source == "devin" {
			devinTargets = append(devinTargets, target)
		}
	}
	if len(devinTargets) != 2 {
		t.Fatalf("hostHooksFor(windows, remove=true) devin targets = %+v, want 2", devinTargets)
	}
	for _, target := range devinTargets {
		if _, err := a.editHostHook(target, "", backup, true); err != nil {
			t.Fatalf("editHostHook(remove, %s): %v", target.path, err)
		}
	}
	for _, p := range []string{winPath, legacyPath} {
		if hasOwnedHook(p) {
			t.Errorf("owned next-prompt hook still present in %s after uninstall", p)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), windowsHookMark) {
			t.Errorf("uninstall left hook marker in %s: %s", p, raw)
		}
		if !strings.Contains(string(raw), "other-tool keep-me") {
			t.Errorf("uninstall clobbered non-owned hook in %s: %s", p, raw)
		}
	}

	// When legacy file does NOT exist, remove=true should not return a noisy duplicate entry for it.
	if err := os.Remove(legacyPath); err != nil {
		t.Fatal(err)
	}
	targetsOne := a.hostHooksFor("windows", appData, true)
	devinCount := 0
	for _, target := range targetsOne {
		if target.source == "devin" {
			devinCount++
		}
	}
	if devinCount != 1 {
		t.Fatalf("hostHooksFor(windows, remove=true) with absent legacy returned %d devin targets, want 1", devinCount)
	}
}
