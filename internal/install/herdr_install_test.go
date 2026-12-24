package install

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestMain(m *testing.M) {
	// Never invoke the real herdr-app binary from unit tests or CI.
	HerdrRunCLI = func(string, []string, time.Duration) HerdrCLIResult {
		return HerdrCLIResult{Code: -1, Err: exec.ErrNotFound}
	}
	herdrSleep = func(time.Duration) {}
	os.Exit(m.Run())
}

func stubHerdrCLI(t *testing.T, fn HerdrCLIRunner) {
	t.Helper()
	origRun := HerdrRunCLI
	origSleep := herdrSleep
	HerdrRunCLI = fn
	herdrSleep = func(time.Duration) {}
	t.Cleanup(func() {
		HerdrRunCLI = origRun
		herdrSleep = origSleep
	})
}

func stubHerdrDetected(t *testing.T, detected bool) {
	t.Helper()
	orig := HerdrDetected
	HerdrDetected = func(store.App) bool { return detected }
	t.Cleanup(func() { HerdrDetected = orig })
}

func TestHerdrAppHomeAndModDir(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	wantHome := filepath.Join(a.Home, ".config", "herdr-app")
	if got := HerdrAppHome(a); got != wantHome {
		t.Fatalf("default HerdrAppHome = %q, want %q", got, wantHome)
	}
	if got := HerdrModDir(a); got != filepath.Join(wantHome, "mods", "next-prompt") {
		t.Fatalf("default HerdrModDir = %q, want %q", got, filepath.Join(wantHome, "mods", "next-prompt"))
	}

	custom := filepath.Join(a.Home, "custom herdr")
	t.Setenv("HERDR_APP_HOME", custom)
	if got := HerdrAppHome(a); got != custom {
		t.Fatalf("override HerdrAppHome = %q, want %q", got, custom)
	}
	if got := HerdrModDir(a); got != filepath.Join(custom, "mods", "next-prompt") {
		t.Fatalf("override HerdrModDir = %q", got)
	}

	t.Setenv("HERDR_APP_HOME", custom+string(filepath.Separator))
	if got := HerdrAppHome(a); got != custom {
		t.Fatalf("trailing-slash HerdrAppHome = %q, want cleaned %q", got, custom)
	}

	t.Setenv("HERDR_APP_HOME", "   ")
	if got := HerdrAppHome(a); got != wantHome {
		t.Fatalf("whitespace HerdrAppHome = %q, want default %q", got, wantHome)
	}
}

func TestHerdrInstallAutoDetectAndIdempotentReinstall(t *testing.T) {
	t.Run("bare install skips when Herdr is absent", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		stubHerdrDetected(t, false)
		msg, err := installHerdrMod(a, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "skipped:") {
			t.Fatalf("expected skipped message, got %q", msg)
		}
		if _, err := os.Lstat(HerdrModDir(a)); !os.IsNotExist(err) {
			t.Fatalf("bare install created mod dir when Herdr absent: %v", err)
		}
	})

	t.Run("bare install installs when Herdr is detected", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		stubHerdrDetected(t, true)
		msg, err := installHerdrMod(a, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "installed in: "+HerdrModDir(a)) || !strings.Contains(msg, "Next Prompt: Toggle floating card") {
			t.Fatalf("unexpected message: %q", msg)
		}
		info, err := InspectHerdrMod(a)
		if err != nil || info.Status != HerdrModInstalled {
			t.Fatalf("InspectHerdrMod = (%+v, %v), want installed", info, err)
		}
		var modMeta struct {
			Place   string `json:"place"`
			Overlay struct {
				Kind  string `json:"kind"`
				Frame string `json:"frame"`
				Key   string `json:"key"`
				Keep  bool   `json:"keep"`
			} `json:"overlay"`
		}
		if err := json.Unmarshal(testutil.MustReadRuntimeFile(t, filepath.Join(HerdrModDir(a), "mod.json")), &modMeta); err != nil {
			t.Fatalf("unmarshal installed mod.json: %v", err)
		}
		if modMeta.Place != "none" || modMeta.Overlay.Kind != "window" || modMeta.Overlay.Frame != "none" || modMeta.Overlay.Key != "next-prompt-card" || !modMeta.Overlay.Keep {
			t.Fatalf("unexpected installed mod.json contract: %+v", modMeta)
		}
	})

	t.Run("explicit install installs even when Herdr is absent and reinstall is idempotent", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		stubHerdrDetected(t, false)
		t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-override"))

		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}
		modDir := HerdrModDir(a)
		for _, name := range []string{"mod.json", "main.js", "logic.js", "OVERVIEW.md", managedDirManifestName} {
			if _, err := os.Stat(filepath.Join(modDir, name)); err != nil {
				t.Fatalf("missing installed file %s: %v", name, err)
			}
		}

		// Record file identity before reinstall; also add Herdr-generated editor files.
		mainPath := filepath.Join(modDir, "main.js")
		beforeMain, err := os.Stat(mainPath)
		if err != nil {
			t.Fatal(err)
		}
		testutil.PutInstallFixture(t, filepath.Join(modDir, "gpui-kit.d.ts"), "// generated\n", 0644)
		testutil.PutInstallFixture(t, filepath.Join(modDir, "jsconfig.json"), "{}\n", 0644)

		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatalf("idempotent reinstall failed: %v", err)
		}
		afterMain, err := os.Stat(mainPath)
		if err != nil || !os.SameFile(beforeMain, afterMain) {
			t.Fatalf("idempotent reinstall replaced unchanged main.js: %v", err)
		}

		// Simulate an older managed version: rewrite main.js and update manifest hash to match it.
		oldContent := []byte("// older managed version\n")
		if err := os.WriteFile(mainPath, oldContent, 0644); err != nil {
			t.Fatal(err)
		}
		manifestPath := filepath.Join(modDir, managedDirManifestName)
		var m runtimeManifest
		if err := json.Unmarshal(testutil.MustReadRuntimeFile(t, manifestPath), &m); err != nil {
			t.Fatal(err)
		}
		m.Files["main.js"] = store.SHA256Hex(oldContent)
		raw, _ := json.MarshalIndent(m, "", "  ")
		if err := os.WriteFile(manifestPath, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatalf("upgrade of unmodified older managed file failed: %v", err)
		}
		upgraded := testutil.MustReadRuntimeFile(t, mainPath)
		if string(upgraded) == string(oldContent) {
			t.Fatalf("upgrade did not replace older managed main.js")
		}
		info, err := InspectHerdrMod(a)
		if err != nil || info.Status != HerdrModInstalled {
			t.Fatalf("InspectHerdrMod after upgrade = (%+v, %v), want installed", info, err)
		}
	})
}

func TestHerdrInstallRefusesUserModifiedAndUnmanaged(t *testing.T) {
	t.Run("refuses to overwrite user-modified main.js", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(HerdrModDir(a), "main.js")
		const userEdit = "// local user edit\n"
		if err := os.WriteFile(mainPath, []byte(userEdit), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := installHerdrMod(a, true); err == nil || !strings.Contains(err.Error(), "modified locally") {
			t.Fatalf("expected conflict error on modified main.js, got %v", err)
		}
		if got := string(testutil.MustReadRuntimeFile(t, mainPath)); got != userEdit {
			t.Fatalf("user-modified main.js was overwritten: %q", got)
		}
	})

	t.Run("refuses to install into unmanaged directory without manifest", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		modDir := HerdrModDir(a)
		customFile := filepath.Join(modDir, "main.js")
		const unmanaged = "// user's own mod\n"
		testutil.PutInstallFixture(t, customFile, unmanaged, 0644)

		if _, err := installHerdrMod(a, true); err == nil || !strings.Contains(err.Error(), "without an installer manifest") {
			t.Fatalf("expected unmanaged dir error, got %v", err)
		}
		if got := string(testutil.MustReadRuntimeFile(t, customFile)); got != unmanaged {
			t.Fatalf("unmanaged main.js was overwritten: %q", got)
		}
		if _, err := os.Lstat(filepath.Join(modDir, "mod.json")); !os.IsNotExist(err) {
			t.Fatalf("install wrote mod.json into unmanaged directory: %v", err)
		}
	})

	t.Run("repairs incomplete managed install when a file was deleted", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}
		logicPath := filepath.Join(HerdrModDir(a), "logic.js")
		if err := os.Remove(logicPath); err != nil {
			t.Fatal(err)
		}
		info, err := InspectHerdrMod(a)
		if err != nil || info.Status != HerdrModIncomplete {
			t.Fatalf("InspectHerdrMod = (%+v, %v), want incomplete", info, err)
		}
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatalf("repair install failed: %v", err)
		}
		info, err = InspectHerdrMod(a)
		if err != nil || info.Status != HerdrModInstalled {
			t.Fatalf("InspectHerdrMod after repair = (%+v, %v), want installed", info, err)
		}
	})
}

func TestHerdrInstallRefusesSymlinksAndTOCTOU(t *testing.T) {
	t.Run("refuses symlinked mod directory and ancestors", func(t *testing.T) {
		for _, kind := range []string{"home", "mods", "moddir"} {
			t.Run(kind, func(t *testing.T) {
				a := testutil.RuntimeCLIApp(t)
				outside := t.TempDir()
				var linkPath string
				switch kind {
				case "home":
					linkPath = HerdrAppHome(a)
				case "mods":
					linkPath = filepath.Join(HerdrAppHome(a), "mods")
				case "moddir":
					linkPath = HerdrModDir(a)
				}
				if err := os.MkdirAll(filepath.Dir(linkPath), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, linkPath); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("symlinks unavailable: %v", err)
					}
					t.Fatal(err)
				}
				if _, err := installHerdrMod(a, true); err == nil || !strings.Contains(err.Error(), "herdr mod directory") {
					t.Fatalf("expected symlink error for %s, got %v", kind, err)
				}
				if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
					t.Fatalf("install escaped symlink %s into %s: %v, %v", kind, outside, entries, err)
				}
			})
		}
	})

	t.Run("refuses symlinked HERDR_APP_HOME even with trailing path separator", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		outside := t.TempDir()
		linkPath := filepath.Join(a.Home, "herdr-link")
		if err := os.Symlink(outside, linkPath); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlinks unavailable: %v", err)
			}
			t.Fatal(err)
		}
		t.Setenv("HERDR_APP_HOME", linkPath+string(filepath.Separator))

		if _, err := installHerdrMod(a, true); err == nil || !strings.Contains(err.Error(), "herdr mod directory") {
			t.Fatalf("expected symlink error for trailing-slash HERDR_APP_HOME install, got %v", err)
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
			t.Fatalf("install escaped trailing-slash symlink into %s: %v, %v", outside, entries, err)
		}
		if _, err := uninstallHerdrMod(a); err == nil || !strings.Contains(err.Error(), "herdr mod directory") {
			t.Fatalf("expected symlink error for trailing-slash HERDR_APP_HOME uninstall, got %v", err)
		}
		if _, err := InspectHerdrMod(a); err == nil || !strings.Contains(err.Error(), "herdr mod directory") {
			t.Fatalf("expected symlink error for trailing-slash HERDR_APP_HOME inspect, got %v", err)
		}
	})

	t.Run("catches TOCTOU concurrent edit to existing managed file", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(HerdrModDir(a), "main.js")
		const concurrentEdit = "// concurrent user edit\n"
		beforeManagedFileWrite = func(name, target string) {
			if name == "main.js" {
				if err := os.WriteFile(target, []byte(concurrentEdit), 0644); err != nil {
					t.Errorf("inject concurrent edit: %v", err)
				}
			}
		}
		t.Cleanup(func() { beforeManagedFileWrite = nil })

		if _, err := installHerdrMod(a, true); err == nil || !strings.Contains(err.Error(), "changed concurrently") {
			t.Fatalf("expected concurrent modification error, got %v", err)
		}
		if got := string(testutil.MustReadRuntimeFile(t, mainPath)); got != concurrentEdit {
			t.Fatalf("concurrent edit was overwritten: %q", got)
		}
	})

	t.Run("catches TOCTOU concurrent creation of previously missing file", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		const concurrentCreate = "// created concurrently\n"
		beforeManagedFileWrite = func(name, target string) {
			if name == "logic.js" {
				if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
					t.Errorf("mkdir: %v", err)
					return
				}
				if err := os.WriteFile(target, []byte(concurrentCreate), 0644); err != nil {
					t.Errorf("inject concurrent create: %v", err)
				}
			}
		}
		t.Cleanup(func() { beforeManagedFileWrite = nil })

		if _, err := installHerdrMod(a, true); err == nil || !strings.Contains(err.Error(), "appeared concurrently") {
			t.Fatalf("expected concurrent creation error, got %v", err)
		}
		if got := string(testutil.MustReadRuntimeFile(t, filepath.Join(HerdrModDir(a), "logic.js"))); got != concurrentCreate {
			t.Fatalf("concurrently created file was overwritten: %q", got)
		}
	})
}

func TestHerdrUninstallCleansGeneratedPreservesUserFilesAndUnmanaged(t *testing.T) {
	t.Run("uninstall removes managed files, generated editor files, and empty mod dir", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}
		modDir := HerdrModDir(a)
		testutil.PutInstallFixture(t, filepath.Join(modDir, "gpui-kit.d.ts"), "// generated by herdr\n", 0644)
		testutil.PutInstallFixture(t, filepath.Join(modDir, "jsconfig.json"), `{"compilerOptions":{}}`+"\n", 0644)

		msg, err := uninstallHerdrMod(a)
		if err != nil {
			t.Fatal(err)
		}
		if msg != "removed: "+modDir {
			t.Fatalf("uninstall message = %q, want %q", msg, "removed: "+modDir)
		}
		if _, err := os.Lstat(modDir); !os.IsNotExist(err) {
			t.Fatalf("mod dir still exists after clean uninstall: %v", err)
		}
		// Parent mods/ directory belongs to Herdr and stays intact.
		if _, err := os.Stat(filepath.Dir(modDir)); err != nil {
			t.Fatalf("parent mods/ directory was removed: %v", err)
		}

		// Repeat uninstall is a clean no-op.
		msg, err = uninstallHerdrMod(a)
		if err != nil || msg != "nothing to remove" {
			t.Fatalf("repeat uninstall = (%q, %v), want ('nothing to remove', nil)", msg, err)
		}
	})

	t.Run("uninstall preserves user-created files, user-modified files, and symlinked generated files", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}
		modDir := HerdrModDir(a)
		const userNote = "keep my notes\n"
		const userMain = "// customized main.js\n"
		userFile := filepath.Join(modDir, "notes.txt")
		mainFile := filepath.Join(modDir, "main.js")
		testutil.PutInstallFixture(t, userFile, userNote, 0644)
		testutil.PutInstallFixture(t, mainFile, userMain, 0644)
		testutil.PutInstallFixture(t, filepath.Join(modDir, "jsconfig.json"), "{}\n", 0644)

		// Place a symlink for gpui-kit.d.ts pointing outside modDir: uninstall must NOT delete or follow it.
		outside := filepath.Join(t.TempDir(), "real.d.ts")
		testutil.PutInstallFixture(t, outside, "// outside target\n", 0644)
		dtsLink := filepath.Join(modDir, "gpui-kit.d.ts")
		symlinkCreated := false
		if err := os.Symlink(outside, dtsLink); err == nil {
			symlinkCreated = true
		} else if runtime.GOOS != "windows" {
			t.Fatal(err)
		}

		msg, err := uninstallHerdrMod(a)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "preserved local files") {
			t.Fatalf("expected preserved local files message, got %q", msg)
		}
		if got := string(testutil.MustReadRuntimeFile(t, userFile)); got != userNote {
			t.Fatalf("user file altered: %q", got)
		}
		if got := string(testutil.MustReadRuntimeFile(t, mainFile)); got != userMain {
			t.Fatalf("user-modified main.js altered: %q", got)
		}
		for _, gone := range []string{"mod.json", "logic.js", "OVERVIEW.md", "jsconfig.json", managedDirManifestName} {
			if _, err := os.Lstat(filepath.Join(modDir, gone)); !os.IsNotExist(err) {
				t.Errorf("expected %s to be removed: %v", gone, err)
			}
		}
		if symlinkCreated {
			if _, err := os.Lstat(dtsLink); err != nil {
				t.Errorf("symlinked gpui-kit.d.ts was removed: %v", err)
			}
			if _, err := os.Stat(outside); err != nil {
				t.Errorf("symlink target outside modDir was deleted: %v", err)
			}
		}
	})

	t.Run("uninstall skips unmanaged mod directory without deleting anything", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		modDir := HerdrModDir(a)
		testutil.PutInstallFixture(t, filepath.Join(modDir, "mod.json"), `{"title":"Custom"}`, 0644)
		testutil.PutInstallFixture(t, filepath.Join(modDir, "gpui-kit.d.ts"), "// keep unmanaged\n", 0644)

		msg, err := uninstallHerdrMod(a)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "unmanaged") {
			t.Fatalf("expected unmanaged skip message, got %q", msg)
		}
		if _, err := os.Stat(filepath.Join(modDir, "mod.json")); err != nil {
			t.Fatalf("unmanaged mod.json was deleted: %v", err)
		}
		if _, err := os.Stat(filepath.Join(modDir, "gpui-kit.d.ts")); err != nil {
			t.Fatalf("gpui-kit.d.ts inside unmanaged dir was deleted: %v", err)
		}
	})
}

func TestInspectHerdrModStates(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	info, err := InspectHerdrMod(a)
	if err != nil || info.Status != HerdrModNotInstalled || info.Path != HerdrModDir(a) {
		t.Fatalf("absent InspectHerdrMod = (%+v, %v), want not_installed", info, err)
	}

	// Unmanaged directory (no manifest).
	testutil.PutInstallFixture(t, filepath.Join(HerdrModDir(a), "main.js"), "// custom\n", 0644)
	info, err = InspectHerdrMod(a)
	if err != nil || info.Status != HerdrModUnmanaged {
		t.Fatalf("unmanaged InspectHerdrMod = (%+v, %v), want unmanaged", info, err)
	}
	if err := os.RemoveAll(HerdrModDir(a)); err != nil {
		t.Fatal(err)
	}

	// Installed (including generated files).
	if _, err := installHerdrMod(a, true); err != nil {
		t.Fatal(err)
	}
	testutil.PutInstallFixture(t, filepath.Join(HerdrModDir(a), "gpui-kit.d.ts"), "// types\n", 0644)
	testutil.PutInstallFixture(t, filepath.Join(HerdrModDir(a), "jsconfig.json"), "{}\n", 0644)
	info, err = InspectHerdrMod(a)
	if err != nil || info.Status != HerdrModInstalled {
		t.Fatalf("installed InspectHerdrMod = (%+v, %v), want installed", info, err)
	}

	// Incomplete (missing one managed file).
	if err := os.Remove(filepath.Join(HerdrModDir(a), "OVERVIEW.md")); err != nil {
		t.Fatal(err)
	}
	info, err = InspectHerdrMod(a)
	if err != nil || info.Status != HerdrModIncomplete {
		t.Fatalf("incomplete InspectHerdrMod = (%+v, %v), want incomplete", info, err)
	}

	// Modified (overrides incomplete when another file is edited).
	if err := os.WriteFile(filepath.Join(HerdrModDir(a), "main.js"), []byte("// edited\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info, err = InspectHerdrMod(a)
	if err != nil || info.Status != HerdrModModified {
		t.Fatalf("modified InspectHerdrMod = (%+v, %v), want modified", info, err)
	}

	// Corrupt manifest returns an error.
	if err := os.WriteFile(filepath.Join(HerdrModDir(a), managedDirManifestName), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectHerdrMod(a); err == nil {
		t.Fatalf("expected error for corrupt manifest")
	}
}

func TestHerdrRuntimeMaterialization(t *testing.T) {
	a := testutil.ScratchApp(t)
	if err := materializeRuntime(a, "/fixture/next-prompt"); err != nil {
		t.Fatal(err)
	}
	manifest, err := readRuntimeManifest(a)
	if err != nil || manifest == nil {
		t.Fatalf("readRuntimeManifest = (%v, %v)", manifest, err)
	}
	for _, rel := range []string{"herdr-mod/mod.json", "herdr-mod/main.js", "herdr-mod/logic.js", "herdr-mod/OVERVIEW.md"} {
		if manifest.Files[rel] == "" {
			t.Errorf("runtime manifest missing %s", rel)
		}
		if _, err := os.Stat(a.Path("runtime/" + rel)); err != nil {
			t.Errorf("missing materialized runtime file %s: %v", rel, err)
		}
	}
	removed, err := removeRuntimeLocked(a)
	if err != nil || !removed {
		t.Fatalf("removeRuntimeLocked = (%v, %v), want (true, nil)", removed, err)
	}
	if _, err := os.Lstat(a.Path("runtime/herdr-mod")); !os.IsNotExist(err) {
		t.Fatalf("runtime/herdr-mod survived runtime uninstall: %v", err)
	}
}

type herdrCLICall struct {
	Home string
	Args []string
}

func TestHerdrInstallAutoOpenFloatingCard(t *testing.T) {
	t.Run("opens floating card when Herdr is running and card is not open", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		customHome := filepath.Join(a.Home, "iso-herdr")
		t.Setenv("HERDR_APP_HOME", customHome)
		stubHerdrDetected(t, true)

		var calls []herdrCLICall
		stubHerdrCLI(t, func(herdrHome string, args []string, timeout time.Duration) HerdrCLIResult {
			calls = append(calls, herdrCLICall{Home: herdrHome, Args: append([]string(nil), args...)})
			if timeout <= 0 {
				t.Errorf("expected positive timeout, got %v", timeout)
			}
			if reflect.DeepEqual(args, []string{"status"}) {
				return HerdrCLIResult{Code: 0, Stdout: `{"layout":"main","floats":{},"overlays":["frame-welcome"],"errors":[]}`}
			}
			if reflect.DeepEqual(args, []string{"do", "mod.open", "--name", "next-prompt"}) {
				// Files must already be written to disk before mod.open runs.
				if _, err := os.Stat(filepath.Join(HerdrModDir(a), "mod.json")); err != nil {
					t.Errorf("mod.json missing when mod.open ran: %v", err)
				}
				return HerdrCLIResult{Code: 0, Stdout: `{"ok":true}`}
			}
			t.Fatalf("unexpected herdr-app args: %v", args)
			return HerdrCLIResult{Code: 1}
		})

		msg, err := installHerdrMod(a, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "floating card opened in running Herdr") {
			t.Fatalf("unexpected message: %q", msg)
		}
		wantCalls := []herdrCLICall{
			{Home: customHome, Args: []string{"status"}},
			{Home: customHome, Args: []string{"do", "mod.open", "--name", "next-prompt"}},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("herdr-app calls = %#v, want %#v", calls, wantCalls)
		}
	})

	t.Run("does not toggle when floating card is already open across install and refresh", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		customHome := filepath.Join(a.Home, "iso-herdr")
		t.Setenv("HERDR_APP_HOME", customHome)

		var calls []herdrCLICall
		stubHerdrCLI(t, func(herdrHome string, args []string, _ time.Duration) HerdrCLIResult {
			calls = append(calls, herdrCLICall{Home: herdrHome, Args: append([]string(nil), args...)})
			if reflect.DeepEqual(args, []string{"status"}) {
				return HerdrCLIResult{Code: 0, Stdout: `{"layout":"main","floats":{},"overlays":["frame-welcome","next-prompt"],"errors":[]}`}
			}
			t.Fatalf("must not invoke %v when card is already open", args)
			return HerdrCLIResult{Code: 1}
		})

		msg, err := installHerdrMod(a, true)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "floating card already open in running Herdr") {
			t.Fatalf("install message = %q", msg)
		}

		refreshMsg, didRefresh, err := refreshHerdrMod(a)
		if err != nil || !didRefresh {
			t.Fatalf("refreshHerdrMod = (%q, %v, %v), want up to date", refreshMsg, didRefresh, err)
		}
		if !strings.HasPrefix(refreshMsg, "up to date: "+HerdrModDir(a)) || !strings.Contains(refreshMsg, "floating card already open in running Herdr") {
			t.Fatalf("refresh message = %q", refreshMsg)
		}

		wantCalls := []herdrCLICall{
			{Home: customHome, Args: []string{"status"}},
			{Home: customHome, Args: []string{"status"}},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("herdr-app calls = %#v, want %#v", calls, wantCalls)
		}
	})

	t.Run("does not open duplicate overlay when mounted as a layout floating block", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		var calls []herdrCLICall
		stubHerdrCLI(t, func(herdrHome string, args []string, _ time.Duration) HerdrCLIResult {
			calls = append(calls, herdrCLICall{Home: herdrHome, Args: append([]string(nil), args...)})
			if reflect.DeepEqual(args, []string{"status"}) {
				return HerdrCLIResult{Code: 0, Stdout: `{"layout":"my-main","floats":{"next-prompt":{"edge":"bottom"}},"overlays":[],"errors":[]}`}
			}
			t.Fatalf("must not invoke %v when mounted in floats", args)
			return HerdrCLIResult{Code: 1}
		})

		msg, err := installHerdrMod(a, true)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "floating card already open in running Herdr") {
			t.Fatalf("unexpected message: %q", msg)
		}
		if len(calls) != 1 || !reflect.DeepEqual(calls[0].Args, []string{"status"}) {
			t.Fatalf("unexpected calls: %#v", calls)
		}
	})

	t.Run("refresh opens floating card when Herdr is running and card is closed", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		// Initial install while Herdr is not running.
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}

		var calls []herdrCLICall
		stubHerdrCLI(t, func(herdrHome string, args []string, _ time.Duration) HerdrCLIResult {
			calls = append(calls, herdrCLICall{Home: herdrHome, Args: append([]string(nil), args...)})
			if reflect.DeepEqual(args, []string{"status"}) {
				return HerdrCLIResult{Code: 0, Stdout: `{"layout":"main","floats":{},"overlays":[],"errors":[]}`}
			}
			if reflect.DeepEqual(args, []string{"do", "mod.open", "--name", "next-prompt"}) {
				return HerdrCLIResult{Code: 0, Stdout: `{"ok":true}`}
			}
			t.Fatalf("unexpected args: %v", args)
			return HerdrCLIResult{Code: 1}
		})

		out, err := testutil.CaptureStdout(t, func() error {
			return Refresh(a, "herdr")
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "herdr   up to date: "+HerdrModDir(a)) || !strings.Contains(out, "floating card opened in running Herdr") {
			t.Fatalf("unexpected Refresh output:\n%s", out)
		}
		if len(calls) != 2 {
			t.Fatalf("expected status + mod.open, got %#v", calls)
		}
	})

	t.Run("retries mod.open briefly when freshly created mod folder is not indexed yet", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		var openAttempts, sleeps int
		stubHerdrCLI(t, func(_ string, args []string, _ time.Duration) HerdrCLIResult {
			if reflect.DeepEqual(args, []string{"status"}) {
				return HerdrCLIResult{Code: 0, Stdout: `{"overlays":[],"floats":{}}`}
			}
			if reflect.DeepEqual(args, []string{"do", "mod.open", "--name", "next-prompt"}) {
				openAttempts++
				if openAttempts < 3 {
					return HerdrCLIResult{Code: 1, Stdout: `{"error":"no mod folder \"next-prompt\""}`}
				}
				return HerdrCLIResult{Code: 0, Stdout: `{"ok":true}`}
			}
			t.Fatalf("unexpected args: %v", args)
			return HerdrCLIResult{Code: 1}
		})
		herdrSleep = func(d time.Duration) {
			if d != herdrOpenRetryDelay {
				t.Errorf("sleep delay = %v, want %v", d, herdrOpenRetryDelay)
			}
			sleeps++
		}

		msg, err := installHerdrMod(a, true)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "floating card opened in running Herdr") {
			t.Fatalf("expected opened after retry, got %q", msg)
		}
		if openAttempts != 3 || sleeps != 2 {
			t.Fatalf("openAttempts=%d sleeps=%d, want 3 and 2", openAttempts, sleeps)
		}
	})

	t.Run("falls back to manual hint without failing when Herdr is not running, CLI absent, or command fails", func(t *testing.T) {
		cases := []struct {
			name   string
			runner HerdrCLIRunner
		}{
			{
				name: "herdr not running",
				runner: func(_ string, args []string, _ time.Duration) HerdrCLIResult {
					if !reflect.DeepEqual(args, []string{"status"}) {
						t.Fatalf("unexpected follow-up call %v when Herdr is not running", args)
					}
					return HerdrCLIResult{Code: 2, Stderr: "herdr-app: no Herdr window at .../herdr-app.sock: Connection refused"}
				},
			},
			{
				name: "CLI not found",
				runner: func(_ string, args []string, _ time.Duration) HerdrCLIResult {
					if !reflect.DeepEqual(args, []string{"status"}) {
						t.Fatalf("unexpected follow-up call %v when CLI is absent", args)
					}
					return HerdrCLIResult{Code: -1, Err: exec.ErrNotFound}
				},
			},
			{
				name: "status returns invalid JSON",
				runner: func(_ string, args []string, _ time.Duration) HerdrCLIResult {
					if !reflect.DeepEqual(args, []string{"status"}) {
						t.Fatalf("unexpected follow-up call %v on corrupt status", args)
					}
					return HerdrCLIResult{Code: 0, Stdout: "not-json"}
				},
			},
			{
				name: "mod.open exits nonzero",
				runner: func(_ string, args []string, _ time.Duration) HerdrCLIResult {
					if reflect.DeepEqual(args, []string{"status"}) {
						return HerdrCLIResult{Code: 0, Stdout: `{"overlays":[],"floats":{}}`}
					}
					return HerdrCLIResult{Code: 1, Stdout: `{"error":"permission denied"}`}
				},
			},
			{
				name: "mod.open times out",
				runner: func(_ string, args []string, _ time.Duration) HerdrCLIResult {
					if reflect.DeepEqual(args, []string{"status"}) {
						return HerdrCLIResult{Code: 0, Stdout: `{"overlays":[],"floats":{}}`}
					}
					return HerdrCLIResult{Code: -1, TimedOut: true}
				},
			},
			{
				name: "mod.open exceeds no-mod-folder retries",
				runner: func(_ string, args []string, _ time.Duration) HerdrCLIResult {
					if reflect.DeepEqual(args, []string{"status"}) {
						return HerdrCLIResult{Code: 0, Stdout: `{"overlays":[],"floats":{}}`}
					}
					return HerdrCLIResult{Code: 1, Stdout: `{"error":"no mod folder \"next-prompt\""}`}
				},
			},
			{
				name: "runner returns unexpected error",
				runner: func(_ string, _ []string, _ time.Duration) HerdrCLIResult {
					return HerdrCLIResult{Code: -1, Err: errors.New("boom")}
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				a := testutil.RuntimeCLIApp(t)
				stubHerdrCLI(t, tc.runner)
				msg, err := installHerdrMod(a, true)
				if err != nil {
					t.Fatalf("installHerdrMod failed on %s: %v", tc.name, err)
				}
				if !strings.Contains(msg, herdrManualEnableHint) {
					t.Fatalf("expected manual enable hint for %s, got %q", tc.name, msg)
				}
				info, err := InspectHerdrMod(a)
				if err != nil || info.Status != HerdrModInstalled {
					t.Fatalf("mod should still be installed: (%+v, %v)", info, err)
				}
			})
		}
	})
}

func TestHerdrUninstallClosesFloatingCard(t *testing.T) {
	t.Run("closes mod.open overlay before removing files", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}
		modDir := HerdrModDir(a)

		open := true
		var calls []herdrCLICall
		stubHerdrCLI(t, func(herdrHome string, args []string, _ time.Duration) HerdrCLIResult {
			calls = append(calls, herdrCLICall{Home: herdrHome, Args: append([]string(nil), args...)})
			// Mod files must still exist when closing the card so Herdr does not log reload errors.
			if _, err := os.Stat(filepath.Join(modDir, "main.js")); err != nil {
				t.Errorf("main.js was removed before closing overlay: %v", err)
			}
			if reflect.DeepEqual(args, []string{"status"}) {
				if open {
					return HerdrCLIResult{Code: 0, Stdout: `{"overlays":["frame-welcome","next-prompt"]}`}
				}
				return HerdrCLIResult{Code: 0, Stdout: `{"overlays":["frame-welcome"]}`}
			}
			if reflect.DeepEqual(args, []string{"do", "overlay.close", "--id", "mod-next-prompt"}) {
				open = false
				return HerdrCLIResult{Code: 0, Stdout: `{"ok":true}`}
			}
			t.Fatalf("unexpected args: %v", args)
			return HerdrCLIResult{Code: 1}
		})

		msg, err := uninstallHerdrMod(a)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "removed: "+modDir) || !strings.Contains(msg, "closed floating card in running Herdr") {
			t.Fatalf("unexpected uninstall message: %q", msg)
		}
		if _, err := os.Lstat(modDir); !os.IsNotExist(err) {
			t.Fatalf("mod dir still exists after uninstall: %v", err)
		}
		if len(calls) != 3 {
			t.Fatalf("expected status + overlay.close + status, got %#v", calls)
		}
	})

	t.Run("closes restart-restored keep:true overlay via mod.open replace + overlay.close", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		if _, err := installHerdrMod(a, true); err != nil {
			t.Fatal(err)
		}
		modDir := HerdrModDir(a)

		// Simulate keep:true restored overlay with opaque ID "o1":
		// first overlay.close(mod-next-prompt) is a no-op; mod.open replaces o1 with mod-next-prompt;
		// second overlay.close(mod-next-prompt) closes it.
		state := "kept_o1"
		var calls [][]string
		stubHerdrCLI(t, func(_ string, args []string, _ time.Duration) HerdrCLIResult {
			calls = append(calls, append([]string(nil), args...))
			switch {
			case reflect.DeepEqual(args, []string{"status"}):
				if state == "closed" {
					return HerdrCLIResult{Code: 0, Stdout: `{"overlays":["frame-welcome"]}`}
				}
				return HerdrCLIResult{Code: 0, Stdout: `{"overlays":["next-prompt","frame-welcome"]}`}
			case reflect.DeepEqual(args, []string{"do", "overlay.close", "--id", "mod-next-prompt"}):
				if state == "mod_open" {
					state = "closed"
				}
				return HerdrCLIResult{Code: 0, Stdout: `{"ok":true}`}
			case reflect.DeepEqual(args, []string{"do", "mod.open", "--name", "next-prompt"}):
				if state == "kept_o1" {
					state = "mod_open"
				}
				return HerdrCLIResult{Code: 0, Stdout: `{"ok":true}`}
			default:
				t.Fatalf("unexpected args: %v", args)
				return HerdrCLIResult{Code: 1}
			}
		})

		msg, err := uninstallHerdrMod(a)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, "closed floating card in running Herdr") {
			t.Fatalf("unexpected message: %q", msg)
		}
		if _, err := os.Lstat(modDir); !os.IsNotExist(err) {
			t.Fatalf("mod dir still exists: %v", err)
		}
		want := [][]string{
			{"status"},
			{"do", "overlay.close", "--id", "mod-next-prompt"},
			{"status"},
			{"do", "mod.open", "--name", "next-prompt"},
			{"do", "overlay.close", "--id", "mod-next-prompt"},
			{"status"},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %#v, want %#v", calls, want)
		}
	})

	t.Run("uninstall succeeds without error when close command fails or card is already closed", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			runner HerdrCLIRunner
		}{
			{
				name: "card not open",
				runner: func(_ string, args []string, _ time.Duration) HerdrCLIResult {
					if !reflect.DeepEqual(args, []string{"status"}) {
						t.Fatalf("unexpected call %v when card is not open", args)
					}
					return HerdrCLIResult{Code: 0, Stdout: `{"overlays":["frame-welcome"]}`}
				},
			},
			{
				name: "overlay.close fails",
				runner: func(_ string, args []string, _ time.Duration) HerdrCLIResult {
					if reflect.DeepEqual(args, []string{"status"}) {
						return HerdrCLIResult{Code: 0, Stdout: `{"overlays":["next-prompt"]}`}
					}
					return HerdrCLIResult{Code: 1, Stdout: `{"error":"window busy"}`}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := testutil.RuntimeCLIApp(t)
				if _, err := installHerdrMod(a, true); err != nil {
					t.Fatal(err)
				}
				modDir := HerdrModDir(a)
				stubHerdrCLI(t, tc.runner)

				msg, err := uninstallHerdrMod(a)
				if err != nil {
					t.Fatalf("uninstall failed on %s: %v", tc.name, err)
				}
				if msg != "removed: "+modDir {
					t.Fatalf("uninstall message = %q, want %q", msg, "removed: "+modDir)
				}
				if _, err := os.Lstat(modDir); !os.IsNotExist(err) {
					t.Fatalf("mod dir still exists: %v", err)
				}
			})
		}
	})

	t.Run("unmanaged mod directory never invokes herdr-app", func(t *testing.T) {
		a := testutil.RuntimeCLIApp(t)
		testutil.PutInstallFixture(t, filepath.Join(HerdrModDir(a), "main.js"), "// user mod\n", 0644)
		stubHerdrCLI(t, func(_ string, args []string, _ time.Duration) HerdrCLIResult {
			t.Fatalf("unmanaged uninstall must not invoke herdr-app: %v", args)
			return HerdrCLIResult{Code: 1}
		})
		msg, err := uninstallHerdrMod(a)
		if err != nil || !strings.Contains(msg, "unmanaged") {
			t.Fatalf("uninstallHerdrMod = (%q, %v), want unmanaged skip", msg, err)
		}
	})
}

func TestWithEnvOverride(t *testing.T) {
	base := []string{"FOO=1", "HERDR_APP_HOME=/old", "BAR=2", "HERDR_APP_HOME=/dup"}
	got := withEnvOverride(base, "HERDR_APP_HOME", "/new")
	want := []string{"FOO=1", "HERDR_APP_HOME=/new", "BAR=2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("withEnvOverride replace = %#v, want %#v", got, want)
	}
	gotAppend := withEnvOverride([]string{"FOO=1"}, "HERDR_APP_HOME", "/added")
	wantAppend := []string{"FOO=1", "HERDR_APP_HOME=/added"}
	if !reflect.DeepEqual(gotAppend, wantAppend) {
		t.Fatalf("withEnvOverride append = %#v, want %#v", gotAppend, wantAppend)
	}
}
