package install

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestHostHookRewriteAndBackup(t *testing.T) {
	a := testutil.ScratchApp(t)
	for _, host := range HostHooks(a) {
		t.Run(host.Source, func(t *testing.T) {
			const other = "echo '<内容>'"
			original := "{\n\t\"keep\" : 9007199254740993,\n\t\"hooks\" : {\"Stop\":[{\"matcher\":\"*\",\"hooks\":[{\"command\":\"" + other + "\"},{\"command\":\"python next_prompt.py hook\"}]}]},\n\t\"next-prompt\" : {\"old\":true},\n\t\"np-shadow\" : {\"old\":true}\n}\n"
			path := host.Path
			testutil.PutInstallFixture(t, path, original, 0640)
			installBackup := t.TempDir()
			exe := filepath.Join(a.Home, "bin directory", "next-prompt")
			if _, err := editHostHook(a, host, exe, installBackup, false); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cmdBuf bytes.Buffer
			enc := json.NewEncoder(&cmdBuf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(FormatHookCommand(exe, host.Source, runtime.GOOS)); err != nil {
				t.Fatal(err)
			}
			command := bytes.TrimSuffix(cmdBuf.Bytes(), []byte("\n"))
			if !bytes.Contains(got, []byte("\n\t\"keep\" : 9007199254740993")) || !bytes.Contains(got, []byte(other)) ||
				!bytes.Contains(got, command) {
				t.Fatalf("lost indentation, raw data, or hook command: %s", got)
			}
			if host.Source != "agy" && strings.Contains(string(got), "python next_prompt.py hook") {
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
			if _, err := editHostHook(a, host, exe, idempotent, false); err != nil {
				t.Fatal(err)
			}
			again, err := os.Stat(path)
			if err != nil || !os.SameFile(info, again) {
				t.Fatal("repeated install rewrote the file")
			}
			if _, err := editHostHook(a, host, exe, t.TempDir(), true); err != nil {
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
	a := testutil.ScratchApp(t)
	for _, name := range []string{"LODY_DATA_DIR", "NEXT_PROMPT_LODY_RUNTIMES", "NEXT_PROMPT_LODY_ACP_BIN", "NP_SHADOW_LODY_RUNTIMES", "NP_SHADOW_LODY_ACP_BIN"} {
		t.Setenv(name, "")
	}
	check := func(root, rt, reg string) {
		t.Helper()
		runtime, registry := LodyRoots(a)
		if runtime != filepath.Join(root, rt) || registry != filepath.Join(root, reg) {
			t.Fatalf("runtime=%q registry=%q", runtime, registry)
		}
	}
	check(a.Home, ".lody/agent-binaries", ".lody/acp-bin")
	data := filepath.Join(a.Home, "lody-data")
	t.Setenv("LODY_DATA_DIR", data)
	check(data, "agent-binaries", "acp-bin")
	t.Setenv("NEXT_PROMPT_LODY_RUNTIMES", filepath.Join(a.Home, "rt"))
	check(a.Home, "rt", "acp-bin")
	t.Setenv("NEXT_PROMPT_LODY_ACP_BIN", filepath.Join(a.Home, "reg"))
	check(a.Home, "rt", "reg")
}

func TestUTF8BOMStrippedFromJSONInputs(t *testing.T) {
	bom := "\xef\xbb\xbf"
	rec, err := store.ReadObject(strings.NewReader(bom+`{"hook_event_name":"UserPromptSubmit","prompt":"hi"}`), true)
	if err != nil || store.Str(rec["prompt"]) != "hi" {
		t.Fatalf("readObject with BOM: rec=%v err=%v", rec, err)
	}
	empty, err := store.ReadObject(strings.NewReader(bom+" \r\n"), true)
	if err != nil || len(empty) != 0 {
		t.Fatalf("readObject BOM-only: rec=%v err=%v", empty, err)
	}
	cfg, err := decodeInstallConfig("settings.json", []byte(bom+`{"hooks":{}}`))
	if err != nil || store.Object(cfg["hooks"]) == nil {
		t.Fatalf("decodeInstallConfig with BOM: cfg=%v err=%v", cfg, err)
	}
	home := t.TempDir()
	a := store.App{Home: home, Data: home}
	if err := os.WriteFile(a.Path("config.json"), []byte(bom+`{"disabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := a.LoadConfig()
	if err != nil || string(loaded["disabled"]) != "true" {
		t.Fatalf("loadConfig with BOM: cfg=%v err=%v", loaded, err)
	}
}

func TestEditHostHookDetectsConcurrentExternalWrite(t *testing.T) {
	a := testutil.ScratchApp(t)
	host := HostHooks(a)[0]
	original := "{\"keep\": 1}\n"
	testutil.PutInstallFixture(t, host.Path, original, 0600)
	concurrent := "{\"keep\": 1, \"external\": true}\n"
	beforeHookRename = func(path string) {
		_ = os.WriteFile(path, []byte(concurrent), 0600)
	}
	t.Cleanup(func() { beforeHookRename = nil })
	_, err := editHostHook(a, host, "/bin/next-prompt", t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), "changed concurrently") {
		t.Fatalf("expected concurrent modification error, got %v", err)
	}
	got, err := os.ReadFile(host.Path)
	if err != nil || string(got) != concurrent {
		t.Fatalf("concurrent external edit was clobbered: got=%q err=%v", got, err)
	}
}

func TestEditHostHookRefusesConcurrentCreate(t *testing.T) {
	a := testutil.ScratchApp(t)
	host := HostHooks(a)[3] // agy is the one host whose settings file install may create
	if host.Source != "agy" {
		t.Fatalf("host order changed: %+v", host)
	}
	if err := os.MkdirAll(filepath.Dir(host.Path), 0700); err != nil {
		t.Fatal(err)
	}
	external := "{\"external\": true}\n"
	beforeHookRename = func(path string) {
		_ = os.WriteFile(path, []byte(external), 0600)
	}
	t.Cleanup(func() { beforeHookRename = nil })
	_, err := editHostHook(a, host, "/bin/next-prompt", t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), "created concurrently") {
		t.Fatalf("expected concurrent create error, got %v", err)
	}
	got, err := os.ReadFile(host.Path)
	if err != nil || string(got) != external {
		t.Fatalf("concurrently created file was replaced: got=%q err=%v", got, err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(host.Path), ".next-prompt.tmp-*"))
	if len(leftovers) != 0 {
		t.Fatalf("staged files left behind: %v", leftovers)
	}
}

func TestV018InstallAmbientEnvIsolation(t *testing.T) {
	sentinel := t.TempDir()
	t.Setenv("PASEO_HOME", sentinel)
	t.Setenv("HERDR_APP_HOME", sentinel)
	t.Setenv("NEXT_PROMPT_T3_STATE", sentinel)
	t.Setenv("LODY_DATA_DIR", sentinel)
	t.Setenv("APPDATA", sentinel)

	testutil.IsolateAmbientEnv(t)

	for _, key := range []string{"PASEO_HOME", "HERDR_APP_HOME", "NEXT_PROMPT_T3_STATE", "LODY_DATA_DIR", "APPDATA"} {
		if got := os.Getenv(key); got != "" {
			t.Fatalf("isolateAmbientEnv did not clear %s: got %q", key, got)
		}
	}
	home := t.TempDir()
	a := store.App{Home: home, Data: t.TempDir()}
	if got := PaseoConfigPath(a); !platform.InsidePath(home, got) {
		t.Fatalf("paseoConfigPath = %q, want under %q", got, home)
	}
	if got := HerdrAppHome(a); !platform.InsidePath(home, got) {
		t.Fatalf("HerdrAppHome = %q, want under %q", got, home)
	}
	rt, reg := LodyRoots(a)
	if !platform.InsidePath(home, rt) || !platform.InsidePath(home, reg) {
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
		testutil.PutInstallFixture(t, winPath, "{}\n", 0600)
		testutil.PutInstallFixture(t, legacy, "{}\n", 0600)
		if got := devinHookPath(home, "windows", appData); got != winPath {
			t.Fatalf("devinHookPath = %q, want %q", got, winPath)
		}
	})

	t.Run("windows falls back to legacy when legacy exists and APPDATA file does not", func(t *testing.T) {
		home := t.TempDir()
		appData := filepath.Join(home, "AppData", "Roaming")
		legacy := filepath.Join(home, ".config", "devin", "config.json")
		testutil.PutInstallFixture(t, legacy, "{}\n", 0600)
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
		testutil.PutInstallFixture(t, filepath.Join(appData, "devin", "config.json"), "{}\n", 0600)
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
		a := store.App{Home: home, Data: t.TempDir()}
		if got := windowsAppData(a); got != "" {
			t.Fatalf("windowsAppData leaked outside dir %q for scratch home %q", got, home)
		}
		inside := filepath.Join(home, "AppData", "Roaming")
		t.Setenv("APPDATA", inside)
		if got := windowsAppData(a); got != inside {
			t.Fatalf("windowsAppData = %q, want %q", got, inside)
		}
	})

	t.Run("runtimeCLIApp isolates APPDATA and LOCALAPPDATA under scratch home", func(t *testing.T) {
		outside := t.TempDir()
		t.Setenv("APPDATA", outside)
		t.Setenv("LOCALAPPDATA", outside)
		a := testutil.RuntimeCLIApp(t)
		gotAppData := os.Getenv("APPDATA")
		gotLocal := os.Getenv("LOCALAPPDATA")
		if !platform.InsidePath(a.Home, gotAppData) || !platform.InsidePath(a.Home, gotLocal) {
			t.Fatalf("runtimeCLIApp leaked APPDATA=%q LOCALAPPDATA=%q outside home=%q", gotAppData, gotLocal, a.Home)
		}
		gotDevin := devinHookPath(a.Home, "windows", windowsAppData(a))
		if !platform.InsidePath(a.Home, gotDevin) {
			t.Fatalf("devinHookPath escaped runtimeCLIApp home: %q not under %q", gotDevin, a.Home)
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
	testutil.PutInstallFixture(t, codexPath, string(codexOrig), 0600)
	testutil.PutInstallFixture(t, agyPath, string(agyOrig), 0600)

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

	wantCodexName := "hooks.json-" + store.SHA1Hex(filepath.Clean(codexPath))[:8]
	wantAgyName := "hooks.json-" + store.SHA1Hex(filepath.Clean(agyPath))[:8]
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
	testutil.PutInstallFixture(t, deepPath, string(deepOrig), 0600)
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
			if got := platform.ToWindowsLongPath(tc.in); got != tc.want {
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
	f, err := platform.CreatePrivateFileExclusive(target)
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
	got, err := platform.ReadFileShareDelete(target)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("readFileShareDelete(%d-char path) = (%q, %v), want %q", len(target), got, err, payload)
	}
}

func TestV018InstallLodyGitlabDuo(t *testing.T) {
	if got := lodyRegistryCommand["gitlab-duo"]; got != "duo-*-*" {
		t.Fatalf("lodyRegistryCommand[\"gitlab-duo\"] = %q, want %q", got, "duo-*-*")
	}
	if slices.Contains(lodyExcluded, "gitlab-duo") {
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
			testutil.PutInstallFixture(t, selected, "real", 0700)
			for _, decoy := range []string{
				"duo-helper",
				"gitlab-duo-helper",
				"bin/duo",
				"libduo.dylib",
				bin + ".next-prompt-orig",
				bin + ".next-prompt.tmp",
				bin + LodyLauncherSuffix,
			} {
				testutil.PutInstallFixture(t, filepath.Join(dir, decoy), "decoy", 0700)
			}
			if got := LodyRegistryEntry("gitlab-duo", dir); got != selected {
				t.Fatalf("lodyRegistryEntry(gitlab-duo) = %q, want %q", got, selected)
			}

			// Adding a second matching binary must fail closed as ambiguous.
			second := "duo-other-arch"
			if runtime.GOOS == "windows" {
				second += ".exe"
			}
			testutil.PutInstallFixture(t, filepath.Join(dir, second), "second", 0700)
			if got := LodyRegistryEntry("gitlab-duo", dir); got != "" {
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
	ownedCmd := FormatHookCommand(`C:\Users\dev\.local\bin\next-prompt.exe`, "devin", "windows")
	cfgObj := store.Record{
		"hooks": store.Record{
			"Stop": []store.Record{{"hooks": []store.Record{{"type": "command", "command": ownedCmd}}}},
			"UserPromptSubmit": []store.Record{{"hooks": []store.Record{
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
	testutil.PutInstallFixture(t, winPath, hookBody, 0600)
	testutil.PutInstallFixture(t, legacyPath, hookBody, 0600)

	// Precondition: both files MUST be recognized as containing owned hooks before uninstall.
	for _, p := range []string{winPath, legacyPath} {
		if !HasOwnedHook(p) {
			t.Fatalf("test setup error: %s not recognized by hasOwnedHook before uninstall", p)
		}
	}

	paths := devinHookPaths(home, "windows", appData)
	if len(paths) != 2 || paths[0] != winPath || paths[1] != legacyPath {
		t.Fatalf("devinHookPaths(windows) = %v, want [%s, %s]", paths, winPath, legacyPath)
	}

	a := store.App{Home: home, Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	backup := t.TempDir()
	targets := hostHooksFor(a, "windows", appData, true)
	var devinTargets []hostHook
	for _, target := range targets {
		if target.Source == "devin" {
			devinTargets = append(devinTargets, target)
		}
	}
	if len(devinTargets) != 2 {
		t.Fatalf("hostHooksFor(windows, remove=true) devin targets = %+v, want 2", devinTargets)
	}
	for _, target := range devinTargets {
		if _, err := editHostHook(a, target, "", backup, true); err != nil {
			t.Fatalf("editHostHook(remove, %s): %v", target.Path, err)
		}
	}
	for _, p := range []string{winPath, legacyPath} {
		if HasOwnedHook(p) {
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
	targetsOne := hostHooksFor(a, "windows", appData, true)
	devinCount := 0
	for _, target := range targetsOne {
		if target.Source == "devin" {
			devinCount++
		}
	}
	if devinCount != 1 {
		t.Fatalf("hostHooksFor(windows, remove=true) with absent legacy returned %d devin targets, want 1", devinCount)
	}
}

func TestM9_AGYHookPerEntryOwnershipAndUnknownShapeRefusal(t *testing.T) {
	t.Run("preserves foreign hooks inside next-prompt, np-shadow, and hooks while removing owned entries", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		agyHost := HostHooks(a)[3]
		if agyHost.Source != "agy" {
			t.Fatalf("expected agy host, got %+v", agyHost)
		}
		exe := filepath.Join(a.Home, "bin", "next-prompt")
		ownedOld := FormatHookCommand("/old/next-prompt", "agy", runtime.GOOS)
		ownedNew := FormatHookCommand(exe, "agy", runtime.GOOS)

		seed := store.Record{
			"next-prompt": store.Record{
				"Stop": []any{
					store.Record{"type": "command", "command": "echo user-stop-in-next-prompt"},
					store.Record{"type": "command", "command": ownedOld, "timeout": 10},
				},
				"PreToolUse": []any{
					store.Record{"type": "command", "command": "echo user-pretool"},
				},
			},
			"np-shadow": store.Record{
				"Stop": []any{
					store.Record{"type": "command", "command": "echo user-in-np-shadow"},
					store.Record{"type": "command", "command": "python np_shadow.py hook"},
				},
			},
			"hooks": store.Record{
				"Stop": []any{
					store.Record{"hooks": []any{
						store.Record{"type": "command", "command": "echo user-in-hooks"},
						store.Record{"type": "command", "command": "python next_prompt.py hook"},
					}},
				},
			},
		}
		rawSeed, err := json.MarshalIndent(seed, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		testutil.PutInstallFixture(t, agyHost.Path, string(rawSeed)+"\n", 0600)

		if _, err := editHostHook(a, agyHost, exe, t.TempDir(), false); err != nil {
			t.Fatalf("install failed: %v", err)
		}
		collectCommands := func(data []byte) map[string]bool {
			t.Helper()
			cfg, err := decodeInstallConfig(agyHost.Path, data)
			if err != nil {
				t.Fatalf("decode %s: %v", agyHost.Path, err)
			}
			cmds := map[string]bool{}
			var walk func(v any)
			walk = func(v any) {
				switch x := v.(type) {
				case map[string]any:
					if cmd, ok := x["command"].(string); ok {
						cmds[cmd] = true
					}
					for _, child := range x {
						walk(child)
					}
				case []any:
					for _, child := range x {
						walk(child)
					}
				}
			}
			walk(map[string]any(cfg))
			return cmds
		}

		afterInstallBytes, err := os.ReadFile(agyHost.Path)
		if err != nil {
			t.Fatal(err)
		}
		afterInstall := string(afterInstallBytes)
		installedCmds := collectCommands(afterInstallBytes)
		for _, want := range []string{
			"echo user-stop-in-next-prompt",
			"echo user-pretool",
			"echo user-in-np-shadow",
			"echo user-in-hooks",
			ownedNew,
		} {
			if !installedCmds[want] {
				t.Fatalf("install dropped expected entry %q:\n%s", want, afterInstall)
			}
		}
		for _, forbid := range []string{ownedOld, "python np_shadow.py hook", "python next_prompt.py hook"} {
			if installedCmds[forbid] {
				t.Fatalf("install failed to strip owned entry %q:\n%s", forbid, afterInstall)
			}
		}

		// Idempotent re-install must not modify the file.
		beforeSecond, err := os.Stat(agyHost.Path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := editHostHook(a, agyHost, exe, t.TempDir(), false); err != nil {
			t.Fatalf("second install failed: %v", err)
		}
		afterSecond, err := os.Stat(agyHost.Path)
		if err != nil || !os.SameFile(beforeSecond, afterSecond) {
			t.Fatalf("second install rewrote file unexpectedly: err=%v", err)
		}

		// Uninstall removes ONLY our owned hook, keeping every foreign entry and non-empty top-level keys.
		if _, err := editHostHook(a, agyHost, exe, t.TempDir(), true); err != nil {
			t.Fatalf("uninstall failed: %v", err)
		}
		afterUninstallBytes, err := os.ReadFile(agyHost.Path)
		if err != nil {
			t.Fatal(err)
		}
		afterUninstall := string(afterUninstallBytes)
		uninstalledCmds := collectCommands(afterUninstallBytes)
		if uninstalledCmds[ownedNew] {
			t.Fatalf("uninstall left owned hook behind:\n%s", afterUninstall)
		}
		for _, want := range []string{
			"echo user-stop-in-next-prompt",
			"echo user-pretool",
			"echo user-in-np-shadow",
			"echo user-in-hooks",
		} {
			if !uninstalledCmds[want] {
				t.Fatalf("uninstall clobbered foreign entry %q:\n%s", want, afterUninstall)
			}
		}
		if HasOwnedHook(agyHost.Path) {
			t.Fatalf("HasOwnedHook still true after uninstall:\n%s", afterUninstall)
		}
	})

	t.Run("deletes top-level next-prompt and np-shadow keys only when empty", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		agyHost := HostHooks(a)[3]
		exe := filepath.Join(a.Home, "bin", "next-prompt")
		seed := `{"keep":1,"np-shadow":{"Stop":[{"type":"command","command":"python np_shadow.py hook"}]}}` + "\n"
		testutil.PutInstallFixture(t, agyHost.Path, seed, 0600)

		if _, err := editHostHook(a, agyHost, exe, t.TempDir(), false); err != nil {
			t.Fatalf("install failed: %v", err)
		}
		cfg, err := decodeInstallConfig(agyHost.Path, testutil.MustReadRuntimeFile(t, agyHost.Path))
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := cfg["np-shadow"]; exists {
			t.Fatalf("empty np-shadow was not deleted on install: %v", cfg)
		}
		if _, exists := cfg["next-prompt"]; !exists {
			t.Fatalf("next-prompt missing after install: %v", cfg)
		}

		if _, err := editHostHook(a, agyHost, exe, t.TempDir(), true); err != nil {
			t.Fatalf("uninstall failed: %v", err)
		}
		cfg, err = decodeInstallConfig(agyHost.Path, testutil.MustReadRuntimeFile(t, agyHost.Path))
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := cfg["next-prompt"]; exists {
			t.Fatalf("empty next-prompt was not deleted on uninstall: %v", cfg)
		}
		if fmt.Sprint(cfg["keep"]) != "1" {
			t.Fatalf("unrelated key lost: %v", cfg)
		}
	})

	t.Run("refuses unexpected non-list/non-map shapes without overwriting file", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			body   string
			remove bool
		}{
			{"next-prompt string on install", `{"next-prompt":"unexpected"}` + "\n", false},
			{"next-prompt number on uninstall", `{"next-prompt":42}` + "\n", true},
			{"np-shadow bool on install", `{"np-shadow":true}` + "\n", false},
			{"next-prompt.Stop string on install", `{"next-prompt":{"Stop":"bad"}}` + "\n", false},
			{"np-shadow.Stop number on uninstall", `{"np-shadow":{"Stop":99}}` + "\n", true},
			{"next-prompt foreign array on install", `{"next-prompt":[{"command":"echo foreign"}]}` + "\n", false},
			{"next-prompt primitive array on uninstall", `{"next-prompt":["opaque"]}` + "\n", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := testutil.ScratchApp(t)
				agyHost := HostHooks(a)[3]
				testutil.PutInstallFixture(t, agyHost.Path, tc.body, 0600)
				if _, err := editHostHook(a, agyHost, "/bin/next-prompt", t.TempDir(), tc.remove); err == nil {
					t.Fatalf("expected error for unknown shape %s, got nil", tc.name)
				}
				if got := string(testutil.MustReadRuntimeFile(t, agyHost.Path)); got != tc.body {
					t.Fatalf("file was modified despite unknown-shape refusal: got %q, want %q", got, tc.body)
				}
			})
		}
	})
}
