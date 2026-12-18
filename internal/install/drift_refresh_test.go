package install

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func writeManifestFile(t *testing.T, path string, m any) {
	t.Helper()
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInspectRuntimeForThreeWayStates(t *testing.T) {
	exe1 := filepath.Join(t.TempDir(), "next-prompt-v1")
	exe2 := filepath.Join(t.TempDir(), "next-prompt-v2")

	t.Run("not_installed when runtime dir absent", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		info, err := InspectRuntimeFor(a, exe1, runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		if info.Status != RuntimeNotInstalled {
			t.Fatalf("status = %q, want %q", info.Status, RuntimeNotInstalled)
		}
		if _, err := os.Stat(a.Path("runtime")); !os.IsNotExist(err) {
			t.Fatalf("InspectRuntimeFor created runtime dir: %v", err)
		}
	})

	t.Run("unmanaged when runtime dir exists without manifest", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		if err := os.MkdirAll(a.Path("runtime"), 0700); err != nil {
			t.Fatal(err)
		}
		info, err := InspectRuntimeFor(a, exe1, runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		if info.Status != RuntimeUnmanaged {
			t.Fatalf("status = %q, want %q", info.Status, RuntimeUnmanaged)
		}
	})

	t.Run("current, exe_mismatch, outdated, incomplete, modified", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		prevVer := BuildVersion
		BuildVersion = "0.2.2"
		t.Cleanup(func() { BuildVersion = prevVer })

		if err := materializeRuntimeFor(a, exe1, runtime.GOOS); err != nil {
			t.Fatal(err)
		}
		info, err := InspectRuntimeFor(a, exe1, runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		if info.Status != RuntimeCurrent || info.ManifestVersion != "0.2.2" || info.ManifestExe != exe1 {
			t.Fatalf("current inspect = %+v", info)
		}

		// Executable moved -> exe_mismatch (only exe-bound launchers differ).
		info, err = InspectRuntimeFor(a, exe2, runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		if info.Status != RuntimeExeMismatch {
			t.Fatalf("after exe move status = %q, want %q", info.Status, RuntimeExeMismatch)
		}

		// Older non-exe-bound file matching its recorded manifest hash -> outdated.
		manifest, err := readRuntimeManifest(a)
		if err != nil || manifest == nil {
			t.Fatalf("readRuntimeManifest = (%v, %v)", manifest, err)
		}
		oldContent := []byte("// older embedded paseo plugin build\n")
		targetRel := "paseo-plugin/paseo-plugin.json"
		if err := os.WriteFile(filepath.Join(a.Path("runtime"), filepath.FromSlash(targetRel)), oldContent, 0644); err != nil {
			t.Fatal(err)
		}
		manifest.Files[targetRel] = store.SHA256Hex(oldContent)
		writeManifestFile(t, filepath.Join(a.Path("runtime"), runtimeManifestName), manifest)

		info, err = InspectRuntimeFor(a, exe1, runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		if info.Status != RuntimeOutdated {
			t.Fatalf("older managed file status = %q, want %q", info.Status, RuntimeOutdated)
		}

		// Newly added planned file missing from older manifest -> outdated.
		if err := materializeRuntimeFor(a, exe1, runtime.GOOS); err != nil {
			t.Fatal(err)
		}
		manifest, _ = readRuntimeManifest(a)
		delete(manifest.Files, targetRel)
		if err := os.Remove(filepath.Join(a.Path("runtime"), filepath.FromSlash(targetRel))); err != nil {
			t.Fatal(err)
		}
		writeManifestFile(t, filepath.Join(a.Path("runtime"), runtimeManifestName), manifest)
		info, err = InspectRuntimeFor(a, exe1, runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		if info.Status != RuntimeOutdated {
			t.Fatalf("newly added planned file status = %q, want %q", info.Status, RuntimeOutdated)
		}

		// Recorded file deleted on disk -> incomplete.
		if err := materializeRuntimeFor(a, exe1, runtime.GOOS); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(a.Path("runtime"), filepath.FromSlash(targetRel))); err != nil {
			t.Fatal(err)
		}
		info, err = InspectRuntimeFor(a, exe1, runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		if info.Status != RuntimeIncomplete {
			t.Fatalf("deleted managed file status = %q, want %q", info.Status, RuntimeIncomplete)
		}

		// Local edit -> modified (takes priority over outdated/incomplete).
		if err := os.WriteFile(filepath.Join(a.Path("runtime"), filepath.FromSlash(targetRel)), []byte("user local edit\n"), 0644); err != nil {
			t.Fatal(err)
		}
		info, err = InspectRuntimeFor(a, exe1, runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		if info.Status != RuntimeModified {
			t.Fatalf("locally edited file status = %q, want %q", info.Status, RuntimeModified)
		}
	})
}

func TestObsoleteRuntimeFilePruningPreservesModifiedFiles(t *testing.T) {
	a := testutil.ScratchApp(t)
	exe := filepath.Join(t.TempDir(), "next-prompt")
	if err := materializeRuntimeFor(a, exe, runtime.GOOS); err != nil {
		t.Fatal(err)
	}
	manifest, err := readRuntimeManifest(a)
	if err != nil || manifest == nil {
		t.Fatalf("readRuntimeManifest = (%v, %v)", manifest, err)
	}

	// Add two obsolete files recorded in the old manifest: one untouched, one modified locally.
	cleanRel := "obsolete-dir/old-clean.txt"
	cleanPath := filepath.Join(a.Path("runtime"), filepath.FromSlash(cleanRel))
	if err := os.MkdirAll(filepath.Dir(cleanPath), 0700); err != nil {
		t.Fatal(err)
	}
	cleanData := []byte("clean obsolete file\n")
	if err := os.WriteFile(cleanPath, cleanData, 0644); err != nil {
		t.Fatal(err)
	}
	manifest.Files[cleanRel] = store.SHA256Hex(cleanData)

	dirtyRel := "obsolete-dir/old-modified.txt"
	dirtyPath := filepath.Join(a.Path("runtime"), filepath.FromSlash(dirtyRel))
	if err := os.WriteFile(dirtyPath, []byte("user modified obsolete\n"), 0644); err != nil {
		t.Fatal(err)
	}
	manifest.Files[dirtyRel] = store.SHA256Hex([]byte("original obsolete\n"))
	writeManifestFile(t, filepath.Join(a.Path("runtime"), runtimeManifestName), manifest)

	// Re-materializing prunes the unmodified obsolete file and preserves the user-modified one.
	if err := materializeRuntimeFor(a, exe, runtime.GOOS); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cleanPath); !os.IsNotExist(err) {
		t.Fatalf("unmodified obsolete file still exists: %v", err)
	}
	got, err := os.ReadFile(dirtyPath)
	if err != nil || string(got) != "user modified obsolete\n" {
		t.Fatalf("modified obsolete file should be preserved, got (%q, %v)", string(got), err)
	}
	after, err := readRuntimeManifest(a)
	if err != nil || after == nil {
		t.Fatalf("post-refresh manifest = (%v, %v)", after, err)
	}
	if _, ok := after.Files[cleanRel]; ok {
		t.Fatalf("pruned file still listed in manifest")
	}
	if gotHash := after.Files[dirtyRel]; gotHash != store.SHA256Hex([]byte("original obsolete\n")) {
		t.Fatalf("preserved modified obsolete file should remain tracked in manifest, got hash %q", gotHash)
	}
	if info, err := InspectRuntimeFor(a, exe, runtime.GOOS); err != nil || info.Status != RuntimeModified {
		t.Fatalf("InspectRuntimeFor with preserved modified obsolete file = (%+v, %v), want modified", info, err)
	}
	// Once user removes the modified obsolete file, next refresh drops it cleanly and returns to current.
	if err := os.Remove(dirtyPath); err != nil {
		t.Fatal(err)
	}
	if err := materializeRuntimeFor(a, exe, runtime.GOOS); err != nil {
		t.Fatal(err)
	}
	afterClean, err := readRuntimeManifest(a)
	if err != nil || afterClean == nil {
		t.Fatalf("post-cleanup manifest = (%v, %v)", afterClean, err)
	}
	if _, ok := afterClean.Files[dirtyRel]; ok {
		t.Fatalf("removed obsolete file still listed in manifest after cleanup refresh")
	}
	if info, err := InspectRuntimeFor(a, exe, runtime.GOOS); err != nil || info.Status != RuntimeCurrent {
		t.Fatalf("InspectRuntimeFor after cleanup = (%+v, %v), want current", info, err)
	}
}

func TestLegacyManifestWithoutExeReportsOutdatedNotExeMismatch(t *testing.T) {
	a := testutil.ScratchApp(t)
	exe := filepath.Join(t.TempDir(), "next-prompt")
	if err := materializeRuntimeFor(a, exe, runtime.GOOS); err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy v0.2.2 manifest (no exe field) where a launcher template changed.
	manifest, err := readRuntimeManifest(a)
	if err != nil || manifest == nil {
		t.Fatalf("readRuntimeManifest = (%v, %v)", manifest, err)
	}
	manifest.Exe = ""
	launcherRel := "launchers/np-acp"
	if runtime.GOOS == "windows" {
		launcherRel = "launchers/np-acp.cmd"
	}
	oldLauncher := []byte("#!/bin/sh\n# older template\n")
	if err := os.WriteFile(filepath.Join(a.Path("runtime"), filepath.FromSlash(launcherRel)), oldLauncher, 0755); err != nil {
		t.Fatal(err)
	}
	manifest.Files[launcherRel] = store.SHA256Hex(oldLauncher)
	writeManifestFile(t, filepath.Join(a.Path("runtime"), runtimeManifestName), manifest)

	info, err := InspectRuntimeFor(a, exe, runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != RuntimeOutdated {
		t.Fatalf("legacy manifest without exe status = %q, want %q", info.Status, RuntimeOutdated)
	}
}

func TestRefreshDoesNotAdoptEmptyManifestDirectories(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))
	t.Setenv("PASEO_HOME", filepath.Join(a.Home, "no-paseo"))
	t.Setenv("LODY_DATA_DIR", filepath.Join(a.Home, "no-lody"))

	rtDir := a.Path("runtime")
	if err := os.MkdirAll(rtDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeManifestFile(t, filepath.Join(rtDir, runtimeManifestName), map[string]any{"files": map[string]string{}})

	herdrDir := HerdrModDir(a)
	if err := os.MkdirAll(herdrDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeManifestFile(t, filepath.Join(herdrDir, herdrModManifestName), map[string]any{"files": map[string]string{}})

	out, err := testutil.CaptureStdout(t, func() error {
		return Refresh(a, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "nothing installed to refresh") {
		t.Fatalf("expected Refresh to skip empty-manifest dirs, got:\n%s", out)
	}
	if rtInfo, err := InspectRuntime(a); err != nil || rtInfo.Status != RuntimeUnmanaged {
		t.Fatalf("runtime should stay unmanaged, got (%+v, %v)", rtInfo, err)
	}
	if hInfo, err := InspectHerdrMod(a); err != nil || hInfo.Status != HerdrModUnmanaged {
		t.Fatalf("herdr should stay unmanaged, got (%+v, %v)", hInfo, err)
	}
}

func TestRefreshDoesNotResurrectConcurrentlyUninstalledIntegrations(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))
	t.Setenv("PASEO_HOME", filepath.Join(a.Home, "no-paseo"))
	t.Setenv("LODY_DATA_DIR", filepath.Join(a.Home, "no-lody"))

	codexHooks := filepath.Join(a.Home, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(codexHooks), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexHooks, []byte(`{"hooks":{}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := testutil.CaptureStdout(t, func() error {
		return Install(a, "codex,herdr", false)
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate concurrent uninstall completing right after Refresh's pre-check and before each lock.
	prevHookHook := beforeHookRefreshLock
	prevHerdrHook := beforeHerdrRefreshLock
	t.Cleanup(func() {
		beforeHookRefreshLock = prevHookHook
		beforeHerdrRefreshLock = prevHerdrHook
	})
	beforeHookRefreshLock = func(path string) {
		if path == codexHooks {
			_, _ = testutil.CaptureStdout(t, func() error {
				return Install(a, "codex", true)
			})
		}
	}
	beforeHerdrRefreshLock = func(string) {
		_, _ = testutil.CaptureStdout(t, func() error {
			return Install(a, "herdr", true)
		})
	}

	out, err := testutil.CaptureStdout(t, func() error {
		return Refresh(a, "codex,herdr")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "nothing installed to refresh") {
		t.Fatalf("expected Refresh not to resurrect concurrently uninstalled targets, got:\n%s", out)
	}
	if HasOwnedHook(codexHooks) {
		t.Fatal("Refresh resurrected uninstalled codex hook")
	}
	if hInfo, err := InspectHerdrMod(a); err != nil || hInfo.Status != HerdrModNotInstalled {
		t.Fatalf("Refresh resurrected uninstalled herdr mod: (%+v, %v)", hInfo, err)
	}
}

func TestPruneErrorFailsRefreshAndPreservesManifestOwnership(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink parent test uses Unix symlinks")
	}
	a := testutil.ScratchApp(t)
	exe1 := filepath.Join(t.TempDir(), "next-prompt-v1")
	exe2 := filepath.Join(t.TempDir(), "next-prompt-v2")
	if err := materializeRuntimeFor(a, exe1, runtime.GOOS); err != nil {
		t.Fatal(err)
	}
	manifest, err := readRuntimeManifest(a)
	if err != nil || manifest == nil {
		t.Fatalf("readRuntimeManifest = (%v, %v)", manifest, err)
	}
	// Remove one planned file from old manifest + disk to simulate a newly introduced asset.
	newAssetRel := "paseo-plugin/paseo-plugin.json"
	delete(manifest.Files, newAssetRel)
	if err := os.Remove(filepath.Join(a.Path("runtime"), filepath.FromSlash(newAssetRel))); err != nil {
		t.Fatal(err)
	}

	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("do not delete\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(a.Path("runtime"), "obsolete-link")); err != nil {
		t.Fatal(err)
	}
	obsoleteRel := "obsolete-link/victim.txt"
	manifest.Files[obsoleteRel] = store.SHA256Hex([]byte("do not delete\n"))
	writeManifestFile(t, filepath.Join(a.Path("runtime"), runtimeManifestName), manifest)

	// Refresh to exe2 writes updated launchers + newAssetRel, then fails pruning obsolete-link.
	err = materializeRuntimeFor(a, exe2, runtime.GOOS)
	if err == nil {
		t.Fatal("expected prune error when obsolete parent is a symlink")
	}
	if _, statErr := os.Stat(victim); statErr != nil {
		t.Fatalf("outside victim was deleted: %v", statErr)
	}
	// Updated manifest must track BOTH newly written/updated assets AND the failed obsolete entry!
	after, rerr := readRuntimeManifest(a)
	if rerr != nil || after == nil {
		t.Fatalf("manifest after failed prune = (%v, %v)", after, rerr)
	}
	if _, ok := after.Files[obsoleteRel]; !ok {
		t.Fatal("manifest dropped obsolete entry after prune error")
	}
	if _, ok := after.Files[newAssetRel]; !ok {
		t.Fatal("manifest missing newly written asset after prune error")
	}
	if after.Exe != exe2 {
		t.Fatalf("manifest exe = %q, want %q", after.Exe, exe2)
	}
	// Uninstall after partial prune failure must still remove newly written and updated assets cleanly.
	if err := os.Remove(filepath.Join(a.Path("runtime"), "obsolete-link")); err != nil {
		t.Fatal(err)
	}
	removed, uerr := removeRuntimeLocked(a)
	if uerr != nil || !removed {
		t.Fatalf("removeRuntimeLocked after partial prune failure = (%v, %v)", removed, uerr)
	}
	if _, statErr := os.Stat(filepath.Join(a.Path("runtime"), filepath.FromSlash(newAssetRel))); !os.IsNotExist(statErr) {
		t.Fatalf("newly written asset was orphaned by uninstall after prune failure: %v", statErr)
	}
}

func TestPruneObsoleteRuntimeWorksWithSymlinkedDataDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinked data dir test uses Unix symlinks")
	}
	realData := filepath.Join(t.TempDir(), "real-data")
	if err := os.MkdirAll(realData, 0700); err != nil {
		t.Fatal(err)
	}
	linkData := filepath.Join(t.TempDir(), "data-link")
	if err := os.Symlink(realData, linkData); err != nil {
		t.Fatal(err)
	}
	a := store.App{Home: t.TempDir(), Data: linkData}
	exe := filepath.Join(t.TempDir(), "next-prompt")
	if err := materializeRuntimeFor(a, exe, runtime.GOOS); err != nil {
		t.Fatal(err)
	}

	// Add an unmodified obsolete file recorded in the manifest.
	manifest, err := readRuntimeManifest(a)
	if err != nil || manifest == nil {
		t.Fatalf("readRuntimeManifest = (%v, %v)", manifest, err)
	}
	obsRel := "legacy/obsolete.txt"
	obsPath := filepath.Join(a.Path("runtime"), filepath.FromSlash(obsRel))
	if err := os.MkdirAll(filepath.Dir(obsPath), 0700); err != nil {
		t.Fatal(err)
	}
	obsData := []byte("obsolete under symlinked data dir\n")
	if err := os.WriteFile(obsPath, obsData, 0644); err != nil {
		t.Fatal(err)
	}
	manifest.Files[obsRel] = store.SHA256Hex(obsData)
	writeManifestFile(t, filepath.Join(a.Path("runtime"), runtimeManifestName), manifest)

	if err := materializeRuntimeFor(a, exe, runtime.GOOS); err != nil {
		t.Fatalf("materializeRuntimeFor failed on symlinked data dir: %v", err)
	}
	if _, err := os.Stat(obsPath); !os.IsNotExist(err) {
		t.Fatalf("obsolete file still exists under symlinked data dir: %v", err)
	}
	if info, err := InspectRuntimeFor(a, exe, runtime.GOOS); err != nil || info.Status != RuntimeCurrent {
		t.Fatalf("InspectRuntimeFor after refresh on symlinked data dir = (%+v, %v), want current", info, err)
	}

	// Retargeting the NEXT_PROMPT_HOME symlink mid-materialization must NEVER redirect pruning to target B.
	otherData := filepath.Join(t.TempDir(), "other-unmanaged-data")
	otherVictim := filepath.Join(otherData, "runtime", filepath.FromSlash(obsRel))
	if err := os.MkdirAll(filepath.Dir(otherVictim), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherVictim, obsData, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(obsPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(obsPath, obsData, 0644); err != nil {
		t.Fatal(err)
	}
	manifest, _ = readRuntimeManifest(a)
	manifest.Files[obsRel] = store.SHA256Hex(obsData)
	writeManifestFile(t, filepath.Join(a.Path("runtime"), runtimeManifestName), manifest)

	prevHook := beforeRuntimeFileWrite
	t.Cleanup(func() { beforeRuntimeFileWrite = prevHook })
	swapped := false
	var swapErr error
	beforeRuntimeFileWrite = func(name, _ string) {
		if !swapped && name != runtimeManifestName {
			swapped = true
			if err := os.Remove(linkData); err != nil {
				swapErr = err
				return
			}
			swapErr = os.Symlink(otherData, linkData)
		}
	}
	if err := materializeRuntimeFor(a, exe, runtime.GOOS); err != nil {
		t.Fatalf("materializeRuntimeFor failed during symlink retarget test: %v", err)
	}
	if !swapped || swapErr != nil {
		t.Fatalf("symlink swap failed: swapped=%v err=%v", swapped, swapErr)
	}
	if gotTarget, err := os.Readlink(linkData); err != nil || gotTarget != otherData {
		t.Fatalf("symlink target = (%q, %v), want %q", gotTarget, err, otherData)
	}
	if _, err := os.Stat(otherVictim); err != nil {
		t.Fatalf("retargeted data dir victim was deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(realData, "runtime", filepath.FromSlash(obsRel))); !os.IsNotExist(err) {
		t.Fatalf("original bound data dir obsolete file was not pruned: %v", err)
	}
}

func TestCaseOnlyAssetRenameDoesNotDeletePlannedAsset(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))
	if _, err := installHerdrMod(a, true); err != nil {
		t.Fatal(err)
	}
	modDir := HerdrModDir(a)
	lowerPath := filepath.Join(modDir, "main.js")
	upperPath := filepath.Join(modDir, "Main.js")
	stLower, err := os.Lstat(lowerPath)
	if err != nil {
		t.Fatal(err)
	}
	stUpper, err := os.Lstat(upperPath)
	if err != nil || !os.SameFile(stLower, stUpper) {
		t.Skip("filesystem is case-sensitive")
	}

	// Simulate an old manifest that recorded "Main.js" with identical bytes to planned "main.js".
	_, manifest, _, err := readHerdrManifestWithState(a)
	if err != nil || manifest == nil {
		t.Fatalf("readHerdrManifestWithState = (%v, %v)", manifest, err)
	}
	manifest.Files["Main.js"] = manifest.Files["main.js"]
	delete(manifest.Files, "main.js")
	writeManifestFile(t, filepath.Join(modDir, herdrModManifestName), manifest)

	if _, err := installHerdrMod(a, true); err != nil {
		t.Fatalf("installHerdrMod failed on case-only rename: %v", err)
	}
	if _, err := os.Stat(lowerPath); err != nil {
		t.Fatalf("case-only rename deleted planned main.js: %v", err)
	}
	if info, err := InspectHerdrMod(a); err != nil || info.Status != HerdrModInstalled {
		t.Fatalf("InspectHerdrMod after case-only rename = (%+v, %v), want installed", info, err)
	}

	// Case-only rename COMBINED with a content update: old Main.js has older bytes matching its
	// manifest hash, while new embedded main.js has updated bytes. Must inspect as outdated (not
	// modified) and refresh cleanly without deleting main.js.
	oldBytes := []byte("// older Main.js build\n")
	if err := os.WriteFile(lowerPath, oldBytes, 0644); err != nil {
		t.Fatal(err)
	}
	_, manifest, _, err = readHerdrManifestWithState(a)
	if err != nil || manifest == nil {
		t.Fatalf("readHerdrManifestWithState = (%v, %v)", manifest, err)
	}
	manifest.Files["Main.js"] = store.SHA256Hex(oldBytes)
	delete(manifest.Files, "main.js")
	writeManifestFile(t, filepath.Join(modDir, herdrModManifestName), manifest)

	if info, err := InspectHerdrMod(a); err != nil || info.Status != HerdrModOutdated {
		t.Fatalf("InspectHerdrMod for case-only rename + content update = (%+v, %v), want outdated", info, err)
	}
	if _, err := installHerdrMod(a, true); err != nil {
		t.Fatalf("installHerdrMod failed on case-only rename + content update: %v", err)
	}
	if info, err := InspectHerdrMod(a); err != nil || info.Status != HerdrModInstalled {
		t.Fatalf("InspectHerdrMod after case-only rename + update refresh = (%+v, %v), want installed", info, err)
	}
}

func TestInspectHerdrModOutdatedVsIncompleteAndModified(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))

	if _, err := installHerdrMod(a, true); err != nil {
		t.Fatal(err)
	}
	info, err := InspectHerdrMod(a)
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != HerdrModInstalled {
		t.Fatalf("fresh install status = %q, want %q", info.Status, HerdrModInstalled)
	}

	// Simulate older version: file on disk matches manifest hash, differs from embedded.
	_, manifest, _, err := readHerdrManifestWithState(a)
	if err != nil || manifest == nil {
		t.Fatalf("readHerdrManifestWithState = (%v, %v)", manifest, err)
	}
	oldModJS := []byte("// old herdr mod\n")
	modJSPath := filepath.Join(info.Path, "main.js")
	if err := os.WriteFile(modJSPath, oldModJS, 0644); err != nil {
		t.Fatal(err)
	}
	manifest.Files["main.js"] = store.SHA256Hex(oldModJS)
	writeManifestFile(t, filepath.Join(info.Path, runtimeManifestName), manifest)

	info, err = InspectHerdrMod(a)
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != HerdrModOutdated {
		t.Fatalf("outdated herdr mod status = %q, want %q", info.Status, HerdrModOutdated)
	}

	// Recorded file deleted -> incomplete.
	if _, err := installHerdrMod(a, true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(modJSPath); err != nil {
		t.Fatal(err)
	}
	info, err = InspectHerdrMod(a)
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != HerdrModIncomplete {
		t.Fatalf("deleted herdr file status = %q, want %q", info.Status, HerdrModIncomplete)
	}

	// Local edit -> modified.
	if err := os.WriteFile(modJSPath, []byte("// local tweak\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info, err = InspectHerdrMod(a)
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != HerdrModModified {
		t.Fatalf("modified herdr file status = %q, want %q", info.Status, HerdrModModified)
	}
}

func TestRefreshOnlyUpdatesAlreadyInstalledIntegrations(t *testing.T) {
	t.Run("fresh host refreshes nothing and enables no integrations", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: filepath.Join(t.TempDir(), "absent-data")}
		t.Setenv("PASEO_HOME", filepath.Join(a.Home, ".paseo"))
		t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))
		t.Setenv("LODY_DATA_DIR", filepath.Join(a.Home, "lody-data"))

		// Populate host configs so a regular Install() WOULD touch all of them.
		codexHooks := filepath.Join(a.Home, ".codex", "hooks.json")
		if err := os.MkdirAll(filepath.Dir(codexHooks), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(codexHooks, []byte(`{"hooks":{}}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		paseoCfg := PaseoConfigPath(a)
		if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paseoCfg, []byte(`{"pluginsEnabled":true}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(a.Home, "herdr-home"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(a.Home, "lody-data"), 0700); err != nil {
			t.Fatal(err)
		}

		out, err := testutil.CaptureStdout(t, func() error {
			return Refresh(a, "")
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "nothing installed to refresh") {
			t.Fatalf("unexpected output:\n%s", out)
		}
		if _, err := os.Stat(a.Data); !os.IsNotExist(err) {
			t.Fatalf("Refresh created absent data dir: %v", err)
		}
		if HasOwnedHook(codexHooks) {
			t.Fatal("Refresh installed unconfigured codex hook")
		}
		if raw, _ := os.ReadFile(paseoCfg); string(raw) != "{\"pluginsEnabled\":true}\n" {
			t.Fatalf("Refresh modified paseo config: %q", string(raw))
		}
		if info, _ := InspectHerdrMod(a); info.Status != HerdrModNotInstalled {
			t.Fatalf("Refresh installed unconfigured herdr mod: %+v", info)
		}
	})

	t.Run("refreshes installed runtime and codex without touching paseo, herdr, or lody", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		t.Setenv("PASEO_HOME", filepath.Join(a.Home, ".paseo"))
		t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))
		t.Setenv("LODY_DATA_DIR", filepath.Join(a.Home, "lody-data"))

		codexHooks := filepath.Join(a.Home, ".codex", "hooks.json")
		if err := os.MkdirAll(filepath.Dir(codexHooks), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(codexHooks, []byte(`{"hooks":{}}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		paseoCfg := PaseoConfigPath(a)
		if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
			t.Fatal(err)
		}
		paseoBefore := `{"pluginsEnabled":true,"plugins":{}}` + "\n"
		if err := os.WriteFile(paseoCfg, []byte(paseoBefore), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(a.Home, "herdr-home"), 0700); err != nil {
			t.Fatal(err)
		}

		// Install ONLY runtime + codex.
		if _, err := testutil.CaptureStdout(t, func() error {
			return Install(a, "runtime,codex", false)
		}); err != nil {
			t.Fatal(err)
		}

		// Simulate outdated runtime asset.
		manifest, _ := readRuntimeManifest(a)
		stale := []byte("// stale runtime\n")
		targetRel := "paseo-plugin/paseo-plugin.json"
		if err := os.WriteFile(filepath.Join(a.Path("runtime"), filepath.FromSlash(targetRel)), stale, 0644); err != nil {
			t.Fatal(err)
		}
		manifest.Files[targetRel] = store.SHA256Hex(stale)
		writeManifestFile(t, filepath.Join(a.Path("runtime"), runtimeManifestName), manifest)

		out, err := testutil.CaptureStdout(t, func() error {
			return Refresh(a, "")
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "runtime refreshed in:") || !strings.Contains(out, "codex   up to date: "+codexHooks) {
			t.Fatalf("expected runtime refresh + codex up to date, got:\n%s", out)
		}
		if rtInfo, err := InspectRuntime(a); err != nil || rtInfo.Status != RuntimeCurrent {
			t.Fatalf("post-refresh InspectRuntime = (%+v, %v), want current", rtInfo, err)
		}
		// Paseo config, Herdr mod, and lody_launchers must remain untouched.
		if raw, _ := os.ReadFile(paseoCfg); string(raw) != paseoBefore {
			t.Fatalf("Refresh touched paseo config: %q", string(raw))
		}
		if hInfo, _ := InspectHerdrMod(a); hInfo.Status != HerdrModNotInstalled {
			t.Fatalf("Refresh unexpectedly installed herdr mod: %+v", hInfo)
		}
		if cfg, _ := a.LoadConfig(); LodyEnabled(cfg) {
			t.Fatal("Refresh unexpectedly enabled lody_launchers")
		}
	})
}

func TestRefreshAndInstallUpToDateWordingAndNoOp(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("PASEO_HOME", filepath.Join(a.Home, ".paseo"))
	t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))
	t.Setenv("LODY_DATA_DIR", filepath.Join(a.Home, "lody-data"))
	t.Setenv("NEXT_PROMPT_LODY_RUNTIMES", "")
	t.Setenv("NEXT_PROMPT_LODY_ACP_BIN", "")
	t.Setenv("APPDATA", filepath.Join(a.Home, "AppData", "Roaming"))

	prevHerdrCLI := HerdrRunCLI
	HerdrRunCLI = func(string, []string, time.Duration) HerdrCLIResult {
		return HerdrCLIResult{Code: -1, Err: os.ErrNotExist}
	}
	t.Cleanup(func() { HerdrRunCLI = prevHerdrCLI })

	exe1 := filepath.Join(a.Home, "bin-v1", "next-prompt")
	exe2 := filepath.Join(a.Home, "bin-v2", "next-prompt")
	if runtime.GOOS == "windows" {
		exe1 += ".exe"
		exe2 += ".exe"
	}
	testutil.PutInstallFixture(t, exe1, "stub1", 0755)
	testutil.PutInstallFixture(t, exe2, "stub2", 0755)
	t.Setenv("NEXT_PROMPT_BIN", exe1)

	codexPath := filepath.Join(a.Home, ".codex", "hooks.json")
	devinPath := devinHookPath(a.Home, runtime.GOOS, windowsAppData(a))
	agyPath := filepath.Join(a.Home, ".gemini", "config", "hooks.json")
	claudePath := filepath.Join(a.Home, ".claude", "settings.json")
	testutil.PutInstallFixture(t, codexPath, `{"hooks":{}}`+"\n", 0600)
	testutil.PutInstallFixture(t, devinPath, `{"hooks":{}}`+"\n", 0600)
	testutil.PutInstallFixture(t, claudePath, `{"hooks":{}}`+"\n", 0600)
	if err := os.MkdirAll(filepath.Dir(agyPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(a.Home, "herdr-home"), 0700); err != nil {
		t.Fatal(err)
	}

	// 1. Initial Install preserves fresh-install wording.
	out, err := testutil.CaptureStdout(t, func() error {
		return Install(a, "", false)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"runtime materialized in: " + a.Path("runtime"),
		"codex   installed in: " + codexPath,
		"devin   installed in: " + devinPath,
		"agy     installed in: " + agyPath,
		"herdr   installed in: " + HerdrModDir(a) + " (" + herdrManualEnableHint + ")",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("first Install missing %q:\n%s", want, out)
		}
	}

	// Also opt in Claude hook under default native=respect to test ordinary Install re-run wording.
	if _, err := testutil.CaptureStdout(t, func() error {
		return Install(a, "claude", false)
	}); err != nil {
		t.Fatal(err)
	}

	// Clear backups created during initial Install so we can assert no-op runs create none.
	if err := os.RemoveAll(a.Path("backups")); err != nil {
		t.Fatal(err)
	}

	// Backdate mtimes so any rewrite is reliably detectable even on coarse-grained filesystems.
	past := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	rtSample := filepath.Join(a.Path("runtime"), "paseo-plugin", "paseo-plugin.json")
	rtManifest := filepath.Join(a.Path("runtime"), runtimeManifestName)
	herdrSample := filepath.Join(HerdrModDir(a), "main.js")
	herdrManifest := filepath.Join(HerdrModDir(a), herdrModManifestName)
	tracked := []string{codexPath, devinPath, agyPath, claudePath, rtSample, rtManifest, herdrSample, herdrManifest}
	beforeBytes := make(map[string][]byte, len(tracked))
	beforeInfos := make(map[string]os.FileInfo, len(tracked))
	for _, p := range tracked {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		beforeBytes[p] = raw
		beforeInfos[p] = info
	}

	// 2. Two consecutive Refresh runs with the same exe must report up to date, preserve mtime/content, and create no backups.
	for i := 1; i <= 2; i++ {
		out, err = testutil.CaptureStdout(t, func() error {
			return Refresh(a, "")
		})
		if err != nil {
			t.Fatalf("refresh #%d failed: %v", i, err)
		}
		for _, want := range []string{
			"runtime up to date: " + a.Path("runtime") + "\n",
			"codex   up to date: " + codexPath + "\n",
			"devin   up to date: " + devinPath + "\n",
			"agy     up to date: " + agyPath + "\n",
			"claude  up to date: " + claudePath + "\n",
			"lody    up to date\n",
			"herdr   up to date: " + HerdrModDir(a) + " (" + herdrManualEnableHint + ")\n",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("refresh #%d missing %q:\n%s", i, want, out)
			}
		}
		for _, forbidden := range []string{"refreshed", "reload Paseo", "restart T3", "backups:"} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("refresh #%d unexpectedly contained %q:\n%s", i, forbidden, out)
			}
		}
		if entries, err := os.ReadDir(a.Path("backups")); err == nil && len(entries) != 0 {
			t.Fatalf("refresh #%d created unexpected backup entries: %v", i, entries)
		}
		for _, p := range tracked {
			afterRaw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			afterInfo, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(beforeBytes[p], afterRaw) {
				t.Fatalf("refresh #%d modified bytes of %s", i, p)
			}
			if !afterInfo.ModTime().Equal(beforeInfos[p].ModTime()) {
				t.Fatalf("refresh #%d changed mtime of %s: got %v, want %v", i, p, afterInfo.ModTime(), beforeInfos[p].ModTime())
			}
			if !os.SameFile(beforeInfos[p], afterInfo) {
				t.Fatalf("refresh #%d replaced inode of %s", i, p)
			}
		}
	}

	// 3. Ordinary repeat Install with same exe also reports up to date (without breaking native=respect note).
	out, err = testutil.CaptureStdout(t, func() error {
		return Install(a, "", false)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"runtime up to date: " + a.Path("runtime") + "\n",
		"codex   up to date: " + codexPath + "\n",
		"devin   up to date: " + devinPath + "\n",
		"agy     up to date: " + agyPath + "\n",
		"claude  up to date: " + claudePath + " (native=respect: skipped for Claude turns; still active for Grok/compat harnesses)\n",
		"herdr   up to date: " + HerdrModDir(a) + " (" + herdrManualEnableHint + ")\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("repeat Install missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "refreshed") {
		t.Fatalf("repeat unchanged Install should not say refreshed:\n%s", out)
	}

	// 4. Version-only bump (same exe, unchanged assets) still reports runtime & herdr as up to date.
	prevVersion := BuildVersion
	BuildVersion = "9.9.9-test"
	t.Cleanup(func() { BuildVersion = prevVersion })
	out, err = testutil.CaptureStdout(t, func() error {
		return Refresh(a, "runtime,herdr")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "runtime up to date: "+a.Path("runtime")+"\n") ||
		!strings.Contains(out, "herdr   up to date: "+HerdrModDir(a)+" ("+herdrManualEnableHint+")\n") ||
		strings.Contains(out, "refreshed") || strings.Contains(out, "reload Paseo") {
		t.Fatalf("version-only Refresh should stay up to date:\n%s", out)
	}
	BuildVersion = prevVersion

	// 5. Changing exe triggers refreshed for runtime and all hooks, while unchanged herdr stays up to date.
	t.Setenv("NEXT_PROMPT_BIN", exe2)
	out, err = testutil.CaptureStdout(t, func() error {
		return Refresh(a, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"runtime refreshed in: " + a.Path("runtime") + " (reload Paseo / restart T3 if active)\n",
		"codex   refreshed: " + codexPath + "\n",
		"devin   refreshed: " + devinPath + "\n",
		"agy     refreshed: " + agyPath + "\n",
		"claude  refreshed: " + claudePath + "\n",
		"herdr   up to date: " + HerdrModDir(a) + " (" + herdrManualEnableHint + ")\n",
		"backups: ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("exe-changed Refresh missing %q:\n%s", want, out)
		}
	}

	// 6. Outdated herdr mod asset triggers refreshed on Refresh, then up to date on next Refresh.
	_, hManifest, _, err := readHerdrManifestWithState(a)
	if err != nil || hManifest == nil {
		t.Fatalf("readHerdrManifestWithState = (%v, %v)", hManifest, err)
	}
	staleHerdr := []byte("// stale herdr main\n")
	if err := os.WriteFile(herdrSample, staleHerdr, 0644); err != nil {
		t.Fatal(err)
	}
	hManifest.Files["main.js"] = store.SHA256Hex(staleHerdr)
	writeManifestFile(t, herdrManifest, hManifest)

	out, err = testutil.CaptureStdout(t, func() error {
		return Refresh(a, "herdr")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "herdr   refreshed: "+HerdrModDir(a)+" ("+herdrManualEnableHint+")\n") {
		t.Fatalf("outdated herdr Refresh should say refreshed:\n%s", out)
	}
	out, err = testutil.CaptureStdout(t, func() error {
		return Refresh(a, "herdr")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "herdr   up to date: "+HerdrModDir(a)+" ("+herdrManualEnableHint+")\n") {
		t.Fatalf("second herdr Refresh should say up to date:\n%s", out)
	}
}
