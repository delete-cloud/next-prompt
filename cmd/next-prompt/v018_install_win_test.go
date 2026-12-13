package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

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

func TestV018InstallConfigConcurrentLoadAndMutate(t *testing.T) {
	isolateAmbientEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("counter", 0); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				cfg, err := a.loadConfig()
				if err != nil {
					errCh <- fmt.Errorf("loadConfig: %w", err)
					return
				}
				var n int
				if err := json.Unmarshal(cfg["counter"], &n); err != nil {
					errCh <- fmt.Errorf("unmarshal counter: %w", err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i <= 40; i++ {
			if err := a.updateConfig("counter", i); err != nil {
				errCh <- fmt.Errorf("updateConfig(%d): %w", i, err)
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	cfg, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	var final int
	if err := json.Unmarshal(cfg["counter"], &final); err != nil || final != 40 {
		t.Fatalf("final counter = %d (err=%v), want 40", final, err)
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
