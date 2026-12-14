package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func runRuntimeCLI(t *testing.T, args ...string) (int, string) {
	t.Helper()
	output, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	stdout, stderr := os.Stdout, os.Stderr
	defer func() { os.Stdout, os.Stderr = stdout, stderr }()
	os.Stdout, os.Stderr = output, output
	code := run(args)
	data, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(data)
}

func runtimeCLIApp(t *testing.T) app {
	t.Helper()
	a := scratchApp(t)
	t.Setenv("HOME", a.home)
	t.Setenv("USERPROFILE", a.home)
	t.Setenv("APPDATA", filepath.Join(a.home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(a.home, "AppData", "Local"))
	t.Setenv("NEXT_PROMPT_HOME", a.data)
	t.Setenv("NEXT_PROMPT_BIN", "")
	t.Setenv("PASEO_HOME", "")
	t.Setenv("NEXT_PROMPT_T3_STATE", "")
	t.Setenv("LODY_DATA_DIR", filepath.Join(a.home, ".lody"))
	t.Setenv("NEXT_PROMPT_LODY_RUNTIMES", filepath.Join(a.home, ".lody", "agent-binaries"))
	t.Setenv("NEXT_PROMPT_LODY_ACP_BIN", filepath.Join(a.home, ".lody", "acp-bin"))
	return a
}

func TestInstallOnlyRuntime(t *testing.T) {
	a := runtimeCLIApp(t)
	checkRel := func(rel string) {
		t.Helper()
		if _, err := os.Stat(a.path("runtime/" + rel)); err != nil {
			t.Errorf("missing runtime asset %s: %v", rel, err)
		}
	}
	code, output := runRuntimeCLI(t, "install", "--only", "runtime")
	if code != 0 || !strings.Contains(output, "materialized in: "+a.path("runtime")) {
		t.Fatalf("install --only runtime exited %d:\n%s", code, output)
	}
	if runtime.GOOS == "windows" {
		for _, rel := range []string{
			"launchers/lody/agy.cmd", "launchers/lody/devin.cmd",
			"launchers/np-claude.cmd", "launchers/np-acp.cmd",
			"launchers/agy.cmd", "launchers/devin.cmd", "launchers/claude-np.cmd",
		} {
			checkRel(rel)
		}
	} else {
		for _, rel := range []string{
			"launchers/lody/agy", "launchers/lody/devin",
			"launchers/t3/agy", "launchers/t3/devin",
			"launchers/np-claude", "launchers/np-acp",
			"launchers/agy", "launchers/devin", "launchers/claude-np", "launchers/t3-devin",
			"bin/np-t3", "bin/t3-np",
		} {
			checkRel(rel)
		}
	}
	if _, err := os.Stat(a.paseoConfigPath()); !os.IsNotExist(err) {
		t.Fatalf("runtime-only install created or accessed Paseo config: %v", err)
	}
}

func TestStatusLaunchersForOSSingleSourceOfTruth(t *testing.T) {
	for _, tc := range []struct {
		goos      string
		exe       string
		wantRels  []string
		claudeRel string
	}{
		{
			goos: "darwin",
			exe:  "/fixture/next-prompt",
			wantRels: []string{
				"launchers/lody/devin",
				"launchers/lody/agy",
				"launchers/t3/devin",
				"launchers/t3/agy",
				"launchers/np-claude",
				"launchers/np-acp",
			},
			claudeRel: "launchers/np-claude",
		},
		{
			goos: "linux",
			exe:  "/fixture/next-prompt",
			wantRels: []string{
				"launchers/lody/devin",
				"launchers/lody/agy",
				"launchers/t3/devin",
				"launchers/t3/agy",
				"launchers/np-claude",
				"launchers/np-acp",
			},
			claudeRel: "launchers/np-claude",
		},
		{
			goos: "windows",
			exe:  `C:\fixture\next-prompt.exe`,
			wantRels: []string{
				"launchers/lody/devin.cmd",
				"launchers/lody/agy.cmd",
				"launchers/np-claude.cmd",
				"launchers/np-acp.cmd",
			},
			claudeRel: "launchers/np-claude.cmd",
		},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			a := scratchApp(t)
			if err := a.materializeRuntimeFor(tc.exe, tc.goos); err != nil {
				t.Fatal(err)
			}
			manifest, err := a.readRuntimeManifest()
			if err != nil || manifest == nil {
				t.Fatalf("readRuntimeManifest: %v, %v", manifest, err)
			}
			specs := statusLaunchersForOS(tc.goos)
			if len(specs) != len(tc.wantRels) {
				t.Fatalf("statusLaunchersForOS(%s) len=%d, want %d: %+v", tc.goos, len(specs), len(tc.wantRels), specs)
			}
			for i, spec := range specs {
				if spec.rel != tc.wantRels[i] {
					t.Errorf("spec[%d].rel = %q, want %q", i, spec.rel, tc.wantRels[i])
				}
				if spec.label != strings.TrimPrefix(spec.rel, "launchers/") {
					t.Errorf("spec[%d].label = %q, want suffix of %q", i, spec.label, spec.rel)
				}
				wantRole := "ACP adapter"
				if spec.rel == tc.claudeRel {
					wantRole = "Claude shim"
				}
				if spec.role != wantRole {
					t.Errorf("spec[%d](%s).role = %q, want %q", i, spec.rel, spec.role, wantRole)
				}
				if spec.host == "" {
					t.Errorf("spec[%d](%s) has empty host", i, spec.rel)
				}
				if manifest.Files[spec.rel] == "" {
					t.Errorf("status launcher %s missing from materialized manifest for %s", spec.rel, tc.goos)
				}
			}
		})
	}
}

func TestRemoveRuntimeRefusesSymlinkAncestor(t *testing.T) {
	a := scratchApp(t)
	if err := a.materializeRuntime("/fixture/next-prompt"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	victim := filepath.Join(outside, "np-acp")
	if runtime.GOOS == "windows" {
		victim = filepath.Join(outside, "np-acp.cmd")
	}
	// Replace runtime/launchers with a symlink pointing outside runtime/ after materialization.
	launchersDir := a.path("runtime/launchers")
	origData := mustReadRuntimeFile(t, filepath.Join(launchersDir, filepath.Base(victim)))
	if err := os.RemoveAll(launchersDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, launchersDir); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	putInstallFixture(t, victim, string(origData), 0755)
	if _, err := a.removeRuntimeLocked(); err == nil || !strings.Contains(err.Error(), "runtime asset directory") {
		t.Fatalf("expected symlink ancestor error during removeRuntimeLocked, got %v", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("removeRuntimeLocked escaped symlink and deleted outside file: %v", err)
	}
}

func mustReadRuntimeFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMaterializeRuntimeRefusesSymlinkDirectory(t *testing.T) {
	a := scratchApp(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, a.path("runtime")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	err := a.materializeRuntime("/fixture/next-prompt")
	if err == nil || !strings.Contains(err.Error(), "runtime asset directory") {
		t.Fatalf("expected an error for a symlink runtime directory, got %v", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("materialization escaped runtime: %v, %v", entries, err)
	}
}

func TestPaseoInstallAndUninstallCLI(t *testing.T) {
	a := runtimeCLIApp(t)
	t.Setenv("PASEO_HOME", filepath.Join(a.home, "paseo override"))
	path := a.paseoConfigPath()
	for _, cmd := range []string{"install", "uninstall"} {
		code, output := runRuntimeCLI(t, cmd, "--only", "paseo")
		if code != 0 || !strings.Contains(output, "paseo   skipped: "+path+" not found") {
			t.Fatalf("%s with absent config exited %d:\n%s", cmd, code, output)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s created a missing Paseo config: %v", cmd, err)
		}
	}
	original := "{\n\t\"sequence\" : 9007199254740993,\n\t\"plugins\" : {\"other\":{\"source\":\"registry\",\"enabled\":false},\"next-prompt\":{\"source\":\"directory\",\"path\":" + strconv.Quote(a.path("paseo-plugin")) + "}}\n}\n"
	putInstallFixture(t, path, original, 0640)
	code, output := runRuntimeCLI(t, "install", "--only", "paseo")
	if code != 0 || !strings.Contains(output, "paseo   configured in: "+path) ||
		!strings.Contains(output, "runtime materialized in: "+a.path("runtime")) {
		t.Fatalf("install --only paseo exited %d:\n%s", code, output)
	}
	installed := mustReadRuntimeFile(t, path)
	_, plugins, err := decodePaseoConfig(path, installed)
	if err != nil {
		t.Fatal(err)
	}
	wantPath := a.path("runtime/paseo-plugin")
	if plugin := object(plugins["next-prompt"]); len(plugin) != 3 || plugin["source"] != "directory" ||
		plugin["enabled"] != true || plugin["path"] != wantPath {
		t.Fatalf("unexpected installed plugin: %v", plugin)
	}
	if other := object(plugins["other"]); len(other) != 2 || other["source"] != "registry" || other["enabled"] != false ||
		!bytes.Contains(installed, []byte("\n\t\"sequence\" : 9007199254740993")) {
		t.Fatalf("unrelated config changed: %s", installed)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0640 {
		t.Fatalf("Paseo config mode changed: %v, %v", info, err)
	}

	// Uninstall must work even after the executable override has gone away.
	t.Setenv("NEXT_PROMPT_BIN", filepath.Join(a.home, "missing next-prompt"))
	code, output = runRuntimeCLI(t, "uninstall", "--only", "paseo")
	if code != 0 || !strings.Contains(output, "paseo   removed from: "+path) {
		t.Fatalf("uninstall --only paseo exited %d:\n%s", code, output)
	}
	removed := mustReadRuntimeFile(t, path)
	_, plugins, err = decodePaseoConfig(path, removed)
	if err != nil || len(plugins) != 1 || object(plugins["other"])["enabled"] != false ||
		!bytes.Contains(removed, []byte("\n\t\"sequence\" : 9007199254740993")) {
		t.Fatalf("unexpected config after uninstall: %s, %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(wantPath, "paseo-plugin.json")); err != nil {
		t.Fatalf("Paseo-only uninstall removed the materialized plugin: %v", err)
	}
	backups, err := filepath.Glob(a.path("backups/*/*"))
	if err != nil || len(backups) != 2 {
		t.Fatalf("expected two backups, got %v, %v", backups, err)
	}
	var snapshots []string
	for _, backup := range backups {
		snapshots = append(snapshots, string(mustReadRuntimeFile(t, backup)))
	}
	if !slices.Contains(snapshots, original) || !slices.Contains(snapshots, string(installed)) {
		t.Fatal("Paseo backups did not preserve exact pre-edit bytes")
	}
}

func TestEditPaseoConfigCreatesPluginsAndPreservesForeignEntry(t *testing.T) {
	a := runtimeCLIApp(t)
	path := filepath.Join(a.home, ".paseo", "config.json")
	putInstallFixture(t, path, `{"keep":"value"}`, 0600)
	if _, err := a.editPaseoConfig(t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	cfg, plugins, err := decodePaseoConfig(path, mustReadRuntimeFile(t, path))
	if err != nil || cfg["keep"] != "value" || object(plugins["next-prompt"])["path"] != a.path("runtime/paseo-plugin") {
		t.Fatalf("missing registration in new plugins object: cfg=%v, err=%v", cfg, err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	backup := t.TempDir()
	if _, err := a.editPaseoConfig(backup, false); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(backup); err != nil || len(entries) != 0 {
		t.Fatalf("idempotent registration made a backup: %v, %v", entries, err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("idempotent registration rewrote the config: %v", err)
	}

	for _, entry := range []string{
		`{"source":"registry","path":"/foreign/next-prompt"}`,
		`{"source":"directory","path":"/foreign/plugin"}`,
	} {
		foreign := `{"plugins":{"next-prompt":` + entry + `}}`
		putInstallFixture(t, path, foreign, 0600)
		if _, err := a.editPaseoConfig(backup, true); err != nil {
			t.Fatal(err)
		}
		if got := string(mustReadRuntimeFile(t, path)); got != foreign {
			t.Fatalf("uninstall changed a foreign plugin: %s", got)
		}
	}
}

func TestEditPaseoConfigRejectsInvalidJSON(t *testing.T) {
	a := runtimeCLIApp(t)
	path := a.paseoConfigPath()
	for _, tc := range []struct{ data, message string }{
		{`{"plugins":`, "settings must be a JSON object"},
		{`null`, "settings must be a JSON object"},
		{`[]`, "settings must be a JSON object"},
		{`{} {}`, "unexpected data after settings"},
		{`{"plugins":[]}`, "plugins must be a JSON object"},
		{`{"plugins":null}`, "plugins must be a JSON object"},
	} {
		t.Run(tc.data, func(t *testing.T) {
			putInstallFixture(t, path, tc.data, 0600)
			for _, cmd := range []string{"install", "uninstall"} {
				code, output := runRuntimeCLI(t, cmd, "--only", "paseo")
				if code != 1 || !strings.Contains(output, tc.message) || !strings.Contains(output, path) {
					t.Fatalf("%s invalid config exited %d:\n%s", cmd, code, output)
				}
				if got := string(mustReadRuntimeFile(t, path)); got != tc.data {
					t.Fatalf("%s rewrote invalid config: %s", cmd, got)
				}
			}
		})
	}
}

func TestEditPaseoConfigRefusesConcurrentWrite(t *testing.T) {
	a := runtimeCLIApp(t)
	path := a.paseoConfigPath()
	original := "{\"keep\":true}\n"
	concurrent := "{\"keep\":false}\n"
	putInstallFixture(t, path, original, 0600)
	beforeHookRename = func(path string) {
		if err := os.WriteFile(path, []byte(concurrent), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { beforeHookRename = nil })
	backup := t.TempDir()
	if _, err := a.editPaseoConfig(backup, false); err == nil || !strings.Contains(err.Error(), "changed concurrently") {
		t.Fatalf("expected concurrent edit error, got %v", err)
	}
	if got := string(mustReadRuntimeFile(t, path)); got != concurrent {
		t.Fatalf("concurrent edit was overwritten: %s", got)
	}
	entries, err := os.ReadDir(backup)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one backup before CAS: %v, %v", entries, err)
	}
	if got := string(mustReadRuntimeFile(t, filepath.Join(backup, entries[0].Name()))); got != original {
		t.Fatalf("backup differs from original bytes: %s", got)
	}
}

func TestStatusUsesDataDirectoryAndExecutableOverride(t *testing.T) {
	a := runtimeCLIApp(t)
	exe := filepath.Join(a.home, "standalone bin", "next-prompt")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	putInstallFixture(t, exe, "binary fixture", 0755)
	t.Setenv("NEXT_PROMPT_BIN", exe)
	oldRepo := filepath.Join(a.home, "old repo")
	t.Setenv("NEXT_PROMPT_REPO", oldRepo)
	putInstallFixture(t, filepath.Join(oldRepo, "t3-adapter", "hook.log"), "2026-12-01 pid=1 patched repo-decoy.mjs\n", 0600)
	putInstallFixture(t, a.path("t3/hook.log"), "2026-12-02 pid=2 patched data-build.mjs\n", 0600)
	paseo := a.paseoConfigPath()
	putInstallFixture(t, paseo, `{"pluginsEnabled":true,"plugins":{"other":{"enabled":true}}}`, 0600)

	code, output := runRuntimeCLI(t, "status")
	if code != 0 || !strings.Contains(output, "T3 Code patch  applied (data-build.mjs, server started 2026-12-02)") ||
		!strings.Contains(output, "paseo plugin   MISSING  ("+paseo+")") || strings.Contains(output, "repo-decoy") {
		t.Fatalf("status with default state exited %d:\n%s", code, output)
	}

	state := filepath.Join(a.home, "custom-state")
	t.Setenv("NEXT_PROMPT_T3_STATE", state)
	putInstallFixture(t, filepath.Join(state, "hook.log"), "2026-12-03 pid=3 NOT patched override-build.mjs\n", 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("install --only paseo exited %d:\n%s", code, output)
	}
	code, output = runRuntimeCLI(t, "status")
	if code != 0 || strings.Contains(output, "data-build") || strings.Contains(output, "repo-decoy") {
		t.Fatalf("status with state override exited %d:\n%s", code, output)
	}
	expect := []string{
		"T3 Code patch  NOT APPLIED since 2026-12-03: override-build.mjs",
		"paseo plugin   configured  (" + a.path("runtime/paseo-plugin") + ")",
		exe + " np-acp", exe + " claude-shim",
	}
	names := []string{"lody/devin", "lody/agy", "t3/devin", "t3/agy", "np-claude", "np-acp"}
	if runtime.GOOS == "windows" {
		names = []string{"lody/devin.cmd", "lody/agy.cmd", "np-claude.cmd", "np-acp.cmd"}
	}
	for _, name := range names {
		expect = append(expect, a.path(filepath.FromSlash("runtime/launchers/"+name)))
	}
	for _, want := range expect {
		if !strings.Contains(output, want) {
			t.Errorf("status omitted %q:\n%s", want, output)
		}
	}
	t.Setenv("NEXT_PROMPT_BIN", filepath.Join(exe, "missing"))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	code, output = runRuntimeCLI(t, "status")
	if code != 0 || !strings.Contains(output, self+" np-acp") || !strings.Contains(output, self+" claude-shim") {
		t.Fatalf("status did not report its executable when the override was invalid (exit %d):\n%s", code, output)
	}
}

func TestRuntimeUninstallPreservesData(t *testing.T) {
	a := runtimeCLIApp(t)
	fixtures := map[string]string{
		"events.jsonl":        "{\"kind\":\"stop\"}\n",
		"config.json":         "{\"keep\":true}\n",
		"backups/keep.backup": "backup",
		"t3/hook.log":         "T3 state",
		"bin/t3-np":           "checkout launcher",
	}
	for name, contents := range fixtures {
		putInstallFixture(t, a.path(name), contents, 0600)
	}
	if code, output := runRuntimeCLI(t, "install", "--only", "t3"); code != 0 ||
		!strings.Contains(output, "materialized in: "+a.path("runtime")) {
		t.Fatalf("install --only t3 exited %d:\n%s", code, output)
	}
	if _, err := os.Stat(a.path("runtime/t3-adapter/hook.mjs")); err != nil {
		t.Fatal(err)
	}
	code, output := runRuntimeCLI(t, "uninstall", "--only", "runtime")
	if code != 0 || !strings.Contains(output, "runtime removed: "+a.path("runtime")) {
		t.Fatalf("uninstall --only runtime exited %d:\n%s", code, output)
	}
	if _, err := os.Lstat(a.path("runtime")); !os.IsNotExist(err) {
		t.Fatalf("runtime still exists: %v", err)
	}
	for name, want := range fixtures {
		if got := string(mustReadRuntimeFile(t, a.path(name))); got != want {
			t.Errorf("runtime uninstall changed %s: %q, want %q", name, got, want)
		}
	}
	code, output = runRuntimeCLI(t, "uninstall", "--only", "runtime")
	if code != 0 || !strings.Contains(output, "runtime nothing to remove") {
		t.Fatalf("repeat runtime uninstall exited %d:\n%s", code, output)
	}
}

func TestRuntimeUninstallPreservesUnknownFilesAndChecksPaseoDependency(t *testing.T) {
	a := runtimeCLIApp(t)
	paseo := a.paseoConfigPath()
	putInstallFixture(t, paseo, `{"pluginsEnabled":true,"plugins":{}}`, 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("install --only paseo exited %d:\n%s", code, output)
	}
	userFile := a.path("runtime/t3-adapter/user-custom-state.log")
	putInstallFixture(t, userFile, "keep-user-state", 0600)

	// Refuses uninstall --only runtime while Paseo still references runtime/paseo-plugin.
	if code, output := runRuntimeCLI(t, "uninstall", "--only", "runtime"); code != 1 ||
		!strings.Contains(output, "paseo config still references") {
		t.Fatalf("expected dependency refusal, got exit %d:\n%s", code, output)
	}
	if _, err := os.Stat(a.path("runtime/paseo-plugin/paseo-plugin.json")); err != nil {
		t.Fatalf("refused uninstall removed paseo-plugin: %v", err)
	}

	// User-modified file at a listed path and unknown files inside runtime/ are both preserved;
	// unmodified tracked files are removed.
	modified := a.path("runtime/t3-adapter/patch.mjs")
	putInstallFixture(t, modified, "#!/bin/sh\n# custom user edit\n", 0755)
	if code, output := runRuntimeCLI(t, "uninstall", "--only", "paseo,runtime"); code != 0 {
		t.Fatalf("uninstall --only paseo,runtime exited %d:\n%s", code, output)
	}
	if got := string(mustReadRuntimeFile(t, userFile)); got != "keep-user-state" {
		t.Fatalf("unknown user file under runtime was altered: %q", got)
	}
	if got := string(mustReadRuntimeFile(t, modified)); got != "#!/bin/sh\n# custom user edit\n" {
		t.Fatalf("user-modified runtime/t3-adapter/patch.mjs was deleted or altered: %q", got)
	}
	for _, owned := range []string{"runtime/t3-adapter/hook.mjs", "runtime/paseo-plugin/paseo-plugin.json"} {
		if _, err := os.Lstat(a.path(owned)); !os.IsNotExist(err) {
			t.Errorf("owned runtime asset %s was not removed: %v", owned, err)
		}
	}
	if _, err := os.Lstat(a.path("runtime/launchers")); !os.IsNotExist(err) {
		t.Errorf("empty runtime/launchers directory was not pruned: %v", err)
	}

	// Pre-existing file in runtime/ with no manifest is never deleted.
	a2 := runtimeCLIApp(t)
	preexisting := a2.path("runtime/bin/t3-np")
	putInstallFixture(t, preexisting, "user-owned-script", 0755)
	if code, output := runRuntimeCLI(t, "uninstall", "--only", "runtime"); code != 0 || !strings.Contains(output, "nothing to remove") {
		t.Fatalf("uninstall without manifest exited %d:\n%s", code, output)
	}
	if got := string(mustReadRuntimeFile(t, preexisting)); got != "user-owned-script" {
		t.Fatalf("pre-existing file without manifest was altered: %q", got)
	}

	// Another Paseo plugin ID referencing runtime/paseo-plugin also blocks full uninstall from removing runtime/.
	a3 := runtimeCLIApp(t)
	paseo3 := a3.paseoConfigPath()
	putInstallFixture(t, paseo3, `{"pluginsEnabled":true,"plugins":{"alias":{"source":"directory","path":`+strconv.Quote(a3.paseoManagedPluginPath())+`,"enabled":true}}}`, 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("install --only paseo exited %d:\n%s", code, output)
	}
	if code, output := runRuntimeCLI(t, "uninstall", "--only", "paseo,runtime"); code != 1 ||
		!strings.Contains(output, "paseo config still references") {
		t.Fatalf("expected alias plugin dependency refusal, got exit %d:\n%s", code, output)
	}
}

func TestPaseoOwnershipPreservesDisabledAndRefusesForeign(t *testing.T) {
	a := runtimeCLIApp(t)
	path := a.paseoConfigPath()

	// Migrating an owned legacy checkout entry preserves enabled=false.
	legacy := `{"pluginsEnabled":true,"plugins":{"next-prompt":{"source":"directory","path":` + strconv.Quote(a.path("paseo-plugin")) + `,"enabled":false}}}`
	putInstallFixture(t, path, legacy, 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 ||
		!strings.Contains(output, "plugin is disabled") {
		t.Fatalf("install migrating disabled plugin exited %d:\n%s", code, output)
	}
	var cfg map[string]any
	if err := json.Unmarshal(mustReadRuntimeFile(t, path), &cfg); err != nil {
		t.Fatal(err)
	}
	entry := cfg["plugins"].(map[string]any)["next-prompt"].(map[string]any)
	if entry["path"] != a.paseoManagedPluginPath() || entry["enabled"] != false {
		t.Fatalf("expected managed path with enabled=false preserved, got %#v", entry)
	}

	// Status reports disabled, pluginsEnabled=false, and BROKEN (missing path).
	if code, output := runRuntimeCLI(t, "status"); code != 0 || !strings.Contains(output, "paseo plugin   disabled  (") {
		t.Fatalf("status should report disabled plugin, exited %d:\n%s", code, output)
	}
	putInstallFixture(t, path, `{"pluginsEnabled":false,"plugins":{"next-prompt":{"source":"directory","path":`+strconv.Quote(a.paseoManagedPluginPath())+`,"enabled":true}}}`, 0600)
	if code, output := runRuntimeCLI(t, "status"); code != 0 || !strings.Contains(output, "disabled (pluginsEnabled=false)") {
		t.Fatalf("status should report pluginsEnabled=false, exited %d:\n%s", code, output)
	}
	putInstallFixture(t, path, `{"plugins":{"next-prompt":{"source":"directory","path":`+strconv.Quote(a.paseoManagedPluginPath())+`,"enabled":true}}}`, 0600)
	if code, output := runRuntimeCLI(t, "status"); code != 0 || !strings.Contains(output, "disabled (pluginsEnabled=false)") {
		t.Fatalf("status should treat omitted pluginsEnabled as false, exited %d:\n%s", code, output)
	}
	putInstallFixture(t, path, `{"pluginsEnabled":true,"plugins":{"next-prompt":{"source":"directory","path":`+strconv.Quote(a.path("missing-plugin-dir"))+`,"enabled":true}}}`, 0600)
	if code, output := runRuntimeCLI(t, "status"); code != 0 || !strings.Contains(output, "BROKEN (missing path)") {
		t.Fatalf("status should report missing plugin path, exited %d:\n%s", code, output)
	}

	// Foreign directory containing "next-prompt" substring is neither overwritten on install nor removed on uninstall.
	foreign := `{"plugins":{"next-prompt":{"source":"directory","path":"/custom/other-next-prompt/plugin","enabled":true}}}`
	putInstallFixture(t, path, foreign, 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 1 ||
		!strings.Contains(output, "refusing to overwrite non-managed") {
		t.Fatalf("install should refuse foreign entry, exited %d:\n%s", code, output)
	}
	if got := string(mustReadRuntimeFile(t, path)); got != foreign {
		t.Fatalf("install modified foreign entry: %s", got)
	}
	if code, _ := runRuntimeCLI(t, "uninstall", "--only", "paseo"); code != 0 {
		t.Fatalf("uninstall --only paseo on foreign entry failed")
	}
	if got := string(mustReadRuntimeFile(t, path)); got != foreign {
		t.Fatalf("uninstall removed foreign entry: %s", got)
	}
}

func TestAudit06_ReinstallPreservesUserModifiedAndUnmanagedRuntimeFiles(t *testing.T) {
	a := runtimeCLIApp(t)
	paseo := a.paseoConfigPath()
	putInstallFixture(t, paseo, `{"pluginsEnabled":true,"plugins":{}}`, 0600)
	if code, out := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("initial install failed (%d):\n%s", code, out)
	}
	patchPath := a.path("runtime/t3-adapter/patch.mjs")
	const userEdit = "// local user edit must survive reinstall\n"
	putInstallFixture(t, patchPath, userEdit, 0644)

	code, out := runRuntimeCLI(t, "install", "--only", "paseo")
	if code == 0 {
		t.Fatalf("reinstall overwrote user-modified runtime file without error:\n%s", out)
	}
	if got := string(mustReadRuntimeFile(t, patchPath)); got != userEdit {
		t.Fatalf("user-modified patch.mjs was overwritten: got %q", got)
	}

	// Pre-existing unmanaged file under runtime/ without a manifest must also be preserved.
	a2 := runtimeCLIApp(t)
	preexisting := a2.path("runtime/t3-adapter/patch.mjs")
	putInstallFixture(t, preexisting, userEdit, 0644)
	if code, out := runRuntimeCLI(t, "install", "--only", "runtime"); code == 0 {
		t.Fatalf("install overwrote pre-existing unmanaged runtime file:\n%s", out)
	}
	if got := string(mustReadRuntimeFile(t, preexisting)); got != userEdit {
		t.Fatalf("pre-existing unmanaged runtime file was overwritten: got %q", got)
	}
}
