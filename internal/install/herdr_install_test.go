package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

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
		for _, name := range []string{"mod.json", "main.js", "logic.js", "OVERVIEW.md", herdrModManifestName} {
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
		manifestPath := filepath.Join(modDir, herdrModManifestName)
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
		beforeHerdrFileWrite = func(name, target string) {
			if name == "main.js" {
				if err := os.WriteFile(target, []byte(concurrentEdit), 0644); err != nil {
					t.Errorf("inject concurrent edit: %v", err)
				}
			}
		}
		t.Cleanup(func() { beforeHerdrFileWrite = nil })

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
		beforeHerdrFileWrite = func(name, target string) {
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
		t.Cleanup(func() { beforeHerdrFileWrite = nil })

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
		for _, gone := range []string{"mod.json", "logic.js", "OVERVIEW.md", "jsconfig.json", herdrModManifestName} {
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
	if err := os.WriteFile(filepath.Join(HerdrModDir(a), herdrModManifestName), []byte("{corrupt"), 0600); err != nil {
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
