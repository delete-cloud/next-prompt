package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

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
	testutil.PutInstallFixture(t, paseoCfg, `{"pluginsEnabled":true,"plugins":{"other":{"enabled":true}}}`+"\n", 0600)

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
	testutil.PutInstallFixture(t, paseoCfg, `{"pluginsEnabled":true,"plugins":{"other":{"enabled":true},"next-prompt":{"source":"directory","path":`+jsonQuote(t, filepath.Join(realData, "runtime", "paseo-plugin"))+`,"enabled":true}}}`+"\n", 0600)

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
	_, plugins, err := install.DecodePaseoConfig(paseoCfg, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := plugins["next-prompt"]; exists {
		t.Fatalf("next-prompt entry was not removed from Paseo config: %s", raw)
	}
	if store.Object(plugins["other"])["enabled"] != true {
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
	a := testutil.RuntimeCLIApp(t)
	// Start from a completely absent data dir (scratchApp pre-creates dirs via ensureDirs).
	if err := os.RemoveAll(a.Data); err != nil {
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
	if _, err := os.Lstat(a.Path("backups")); !os.IsNotExist(err) {
		t.Fatalf("uninstall --only t3 created backups directory: %v", err)
	}
}

func TestInstallSuppressesGrokNoiseAndCreatesBackupsLazily(t *testing.T) {
	t.Run("non-hook install targets suppress grok line and skip empty backups", func(t *testing.T) {
		for _, target := range []string{"runtime", "t3", "paseo", "herdr", "lody"} {
			t.Run(target, func(t *testing.T) {
				a := testutil.RuntimeCLIApp(t)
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
				if entries, err := os.ReadDir(a.Path("backups")); err == nil && len(entries) != 0 {
					t.Errorf("install --only %s created empty backup dir(s): %v", target, entries)
				}
			})
		}
	})

	t.Run("uninstall suppresses grok line even for full or hook targets", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		codex := filepath.Join(a.Home, ".codex", "hooks.json")
		testutil.PutInstallFixture(t, codex, "{}\n", 0600)
		code, output := runRuntimeCLI(t, "install", "--only", "codex")
		if code != 0 {
			t.Fatalf("install --only codex exited %d:\n%s", code, output)
		}
		if !strings.Contains(output, "grok") || !strings.Contains(output, "backups:") {
			t.Fatalf("install --only codex modifying hooks should report grok note and backup dir:\n%s", output)
		}
		backups, err := filepath.Glob(a.Path("backups/*/*"))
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

func TestAudit04_EmptyOnlyFlagRejectedBeforeMutation(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	codex := filepath.Join(a.Home, ".codex", "hooks.json")
	testutil.PutInstallFixture(t, codex, `{"hooks":{}}`, 0600)
	if code, out := runRuntimeCLI(t, "install", "--only", "codex,runtime"); code != 0 {
		t.Fatalf("setup install failed (%d):\n%s", code, out)
	}
	beforeCodex := string(testutil.MustReadRuntimeFile(t, codex))
	if !install.HasOwnedHook(codex) {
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
		if got := string(testutil.MustReadRuntimeFile(t, codex)); got != beforeCodex {
			t.Fatalf("command %v mutated codex hooks:\ngot=%s\nwant=%s", args, got, beforeCodex)
		}
		if _, err := os.Stat(a.Path("runtime")); err != nil {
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
		if install.OwnedHook(cmd) {
			t.Errorf("ownedHook(%q) = true, want false", cmd)
		}
	}
	owned := []string{
		"python next_prompt.py hook",
		`python3 -I "/opt/my dir/next_prompt.py" hook --source codex`,
		`python3 /Users/me/np_shadow.py hook`,
		`C:\tools\next_prompt.py hook --source claude`,
		install.FormatHookCommand("/usr/local/bin/next-prompt", "codex", "darwin"),
		install.FormatHookCommand(`C:\Program Files\next-prompt.exe`, "codex", "windows"),
	}
	for _, cmd := range owned {
		if !install.OwnedHook(cmd) {
			t.Errorf("ownedHook(%q) = false, want true", cmd)
		}
	}

	a := testutil.RuntimeCLIApp(t)
	codex := filepath.Join(a.Home, ".codex", "hooks.json")
	content := `{"hooks":{"Stop":[{"hooks":[{"command":"python3 /tools/check_next_prompt.py"}]}]}}` + "\n"
	testutil.PutInstallFixture(t, codex, content, 0600)
	if install.HasOwnedHook(codex) {
		t.Fatal("hasOwnedHook returned true for foreign check_next_prompt.py hook")
	}
	if code, out := runRuntimeCLI(t, "uninstall", "--only", "codex"); code != 0 {
		t.Fatalf("uninstall failed (%d):\n%s", code, out)
	}
	if got := string(testutil.MustReadRuntimeFile(t, codex)); !strings.Contains(got, "check_next_prompt.py") {
		t.Fatalf("uninstall stripped unrelated hook: %s", got)
	}
}
