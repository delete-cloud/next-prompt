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

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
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

func TestInstallOnlyRuntime(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	checkRel := func(rel string) {
		t.Helper()
		if _, err := os.Stat(a.Path("runtime/" + rel)); err != nil {
			t.Errorf("missing runtime asset %s: %v", rel, err)
		}
	}
	code, output := runRuntimeCLI(t, "install", "--only", "runtime")
	if code != 0 || !strings.Contains(output, "materialized in: "+a.Path("runtime")) {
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
	for _, rel := range []string{"herdr-mod/mod.json", "herdr-mod/main.js", "herdr-mod/logic.js", "herdr-mod/OVERVIEW.md"} {
		checkRel(rel)
	}
	if _, err := os.Stat(install.PaseoConfigPath(a)); !os.IsNotExist(err) {
		t.Fatalf("runtime-only install created or accessed Paseo config: %v", err)
	}
	if _, err := os.Stat(install.HerdrModDir(a)); !os.IsNotExist(err) {
		t.Fatalf("runtime-only install created or accessed Herdr mod dir: %v", err)
	}
}

func TestPaseoInstallAndUninstallCLI(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	t.Setenv("PASEO_HOME", filepath.Join(a.Home, "paseo override"))
	path := install.PaseoConfigPath(a)
	for _, cmd := range []string{"install", "uninstall"} {
		code, output := runRuntimeCLI(t, cmd, "--only", "paseo")
		if code != 0 || !strings.Contains(output, "paseo   skipped: "+path+" not found") {
			t.Fatalf("%s with absent config exited %d:\n%s", cmd, code, output)
		}
		if cmd == "install" && !strings.Contains(output, "runtime materialized in: "+a.Path("runtime")) {
			t.Fatalf("first install --only paseo did not report runtime materialized:\n%s", output)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s created a missing Paseo config: %v", cmd, err)
		}
	}
	original := "{\n\t\"sequence\" : 9007199254740993,\n\t\"plugins\" : {\"other\":{\"source\":\"registry\",\"enabled\":false},\"next-prompt\":{\"source\":\"directory\",\"path\":" + strconv.Quote(a.Path("paseo-plugin")) + "}}\n}\n"
	testutil.PutInstallFixture(t, path, original, 0640)
	code, output := runRuntimeCLI(t, "install", "--only", "paseo")
	if code != 0 || !strings.Contains(output, "paseo   configured in: "+path) ||
		!strings.Contains(output, "runtime up to date: "+a.Path("runtime")) {
		t.Fatalf("install --only paseo exited %d:\n%s", code, output)
	}
	installed := testutil.MustReadRuntimeFile(t, path)
	_, plugins, err := install.DecodePaseoConfig(path, installed)
	if err != nil {
		t.Fatal(err)
	}
	wantPath := a.Path("runtime/paseo-plugin")
	if plugin := store.Object(plugins["next-prompt"]); len(plugin) != 3 || plugin["source"] != "directory" ||
		plugin["enabled"] != true || plugin["path"] != wantPath {
		t.Fatalf("unexpected installed plugin: %v", plugin)
	}
	if other := store.Object(plugins["other"]); len(other) != 2 || other["source"] != "registry" || other["enabled"] != false ||
		!bytes.Contains(installed, []byte("\n\t\"sequence\" : 9007199254740993")) {
		t.Fatalf("unrelated config changed: %s", installed)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0640 {
		t.Fatalf("Paseo config mode changed: %v, %v", info, err)
	}

	// Uninstall must work even after the executable override has gone away.
	t.Setenv("NEXT_PROMPT_BIN", filepath.Join(a.Home, "missing next-prompt"))
	code, output = runRuntimeCLI(t, "uninstall", "--only", "paseo")
	if code != 0 || !strings.Contains(output, "paseo   removed from: "+path) {
		t.Fatalf("uninstall --only paseo exited %d:\n%s", code, output)
	}
	removed := testutil.MustReadRuntimeFile(t, path)
	_, plugins, err = install.DecodePaseoConfig(path, removed)
	if err != nil || len(plugins) != 1 || store.Object(plugins["other"])["enabled"] != false ||
		!bytes.Contains(removed, []byte("\n\t\"sequence\" : 9007199254740993")) {
		t.Fatalf("unexpected config after uninstall: %s, %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(wantPath, "paseo-plugin.json")); err != nil {
		t.Fatalf("Paseo-only uninstall removed the materialized plugin: %v", err)
	}
	backups, err := filepath.Glob(a.Path("backups/*/*"))
	if err != nil || len(backups) != 2 {
		t.Fatalf("expected two backups, got %v, %v", backups, err)
	}
	var snapshots []string
	for _, backup := range backups {
		snapshots = append(snapshots, string(testutil.MustReadRuntimeFile(t, backup)))
	}
	if !slices.Contains(snapshots, original) || !slices.Contains(snapshots, string(installed)) {
		t.Fatal("Paseo backups did not preserve exact pre-edit bytes")
	}
}

func TestEditPaseoConfigRejectsInvalidJSON(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	path := install.PaseoConfigPath(a)
	for _, tc := range []struct{ data, message string }{
		{`{"plugins":`, "settings must be a JSON object"},
		{`null`, "settings must be a JSON object"},
		{`[]`, "settings must be a JSON object"},
		{`{} {}`, "unexpected data after settings"},
		{`{"plugins":[]}`, "plugins must be a JSON object"},
		{`{"plugins":null}`, "plugins must be a JSON object"},
	} {
		t.Run(tc.data, func(t *testing.T) {
			testutil.PutInstallFixture(t, path, tc.data, 0600)
			for _, cmd := range []string{"install", "uninstall"} {
				code, output := runRuntimeCLI(t, cmd, "--only", "paseo")
				if code != 1 || !strings.Contains(output, tc.message) || !strings.Contains(output, path) {
					t.Fatalf("%s invalid config exited %d:\n%s", cmd, code, output)
				}
				if got := string(testutil.MustReadRuntimeFile(t, path)); got != tc.data {
					t.Fatalf("%s rewrote invalid config: %s", cmd, got)
				}
			}
		})
	}
}

func TestStatusUsesDataDirectoryAndExecutableOverride(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	exe := filepath.Join(a.Home, "standalone bin", "next-prompt")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	testutil.PutInstallFixture(t, exe, "binary fixture", 0755)
	t.Setenv("NEXT_PROMPT_BIN", exe)
	oldRepo := filepath.Join(a.Home, "old repo")
	t.Setenv("NEXT_PROMPT_REPO", oldRepo)
	testutil.PutInstallFixture(t, filepath.Join(oldRepo, "t3-adapter", "hook.log"), "2026-12-01 pid=1 patched repo-decoy.mjs\n", 0600)
	testutil.PutInstallFixture(t, a.Path("t3/hook.log"), "2026-12-02 pid=2 patched data-build.mjs\n", 0600)
	paseo := install.PaseoConfigPath(a)
	testutil.PutInstallFixture(t, paseo, `{"pluginsEnabled":true,"plugins":{"other":{"enabled":true}}}`, 0600)

	code, output := runRuntimeCLI(t, "status")
	if code != 0 || !strings.Contains(output, "T3 Code patch  applied (data-build.mjs, server started 2026-12-02)") ||
		!strings.Contains(output, "paseo plugin   MISSING  ("+paseo+")") || strings.Contains(output, "repo-decoy") {
		t.Fatalf("status with default state exited %d:\n%s", code, output)
	}

	state := filepath.Join(a.Home, "custom-state")
	t.Setenv("NEXT_PROMPT_T3_STATE", state)
	testutil.PutInstallFixture(t, filepath.Join(state, "hook.log"), "2026-12-03 pid=3 NOT patched override-build.mjs\n", 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("install --only paseo exited %d:\n%s", code, output)
	}
	code, output = runRuntimeCLI(t, "status")
	if code != 0 || strings.Contains(output, "data-build") || strings.Contains(output, "repo-decoy") {
		t.Fatalf("status with state override exited %d:\n%s", code, output)
	}
	expect := []string{
		"T3 Code patch  NOT APPLIED since 2026-12-03: override-build.mjs",
		"paseo plugin   configured  (" + a.Path("runtime/paseo-plugin") + ")",
		exe + " np-acp", exe + " claude-shim",
	}
	names := []string{"lody/devin", "lody/agy", "t3/devin", "t3/agy", "np-claude", "np-acp"}
	if runtime.GOOS == "windows" {
		names = []string{"lody/devin.cmd", "lody/agy.cmd", "np-claude.cmd", "np-acp.cmd"}
	}
	for _, name := range names {
		expect = append(expect, a.Path(filepath.FromSlash("runtime/launchers/"+name)))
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
	a := testutil.RuntimeCLIApp(t)
	fixtures := map[string]string{
		"events.jsonl":        "{\"kind\":\"stop\"}\n",
		"config.json":         "{\"keep\":true}\n",
		"backups/keep.backup": "backup",
		"t3/hook.log":         "T3 state",
		"bin/t3-np":           "checkout launcher",
	}
	for name, contents := range fixtures {
		testutil.PutInstallFixture(t, a.Path(name), contents, 0600)
	}
	if code, output := runRuntimeCLI(t, "install", "--only", "t3"); code != 0 ||
		!strings.Contains(output, "materialized in: "+a.Path("runtime")) {
		t.Fatalf("install --only t3 exited %d:\n%s", code, output)
	}
	if _, err := os.Stat(a.Path("runtime/t3-adapter/hook.mjs")); err != nil {
		t.Fatal(err)
	}
	code, output := runRuntimeCLI(t, "uninstall", "--only", "runtime")
	if code != 0 || !strings.Contains(output, "runtime removed: "+a.Path("runtime")) {
		t.Fatalf("uninstall --only runtime exited %d:\n%s", code, output)
	}
	if _, err := os.Lstat(a.Path("runtime")); !os.IsNotExist(err) {
		t.Fatalf("runtime still exists: %v", err)
	}
	for name, want := range fixtures {
		if got := string(testutil.MustReadRuntimeFile(t, a.Path(name))); got != want {
			t.Errorf("runtime uninstall changed %s: %q, want %q", name, got, want)
		}
	}
	code, output = runRuntimeCLI(t, "uninstall", "--only", "runtime")
	if code != 0 || !strings.Contains(output, "runtime nothing to remove") {
		t.Fatalf("repeat runtime uninstall exited %d:\n%s", code, output)
	}
}

func TestRuntimeUninstallPreservesUnknownFilesAndChecksPaseoDependency(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	paseo := install.PaseoConfigPath(a)
	testutil.PutInstallFixture(t, paseo, `{"pluginsEnabled":true,"plugins":{}}`, 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("install --only paseo exited %d:\n%s", code, output)
	}
	userFile := a.Path("runtime/t3-adapter/user-custom-state.log")
	testutil.PutInstallFixture(t, userFile, "keep-user-state", 0600)

	// Refuses uninstall --only runtime while Paseo still references runtime/paseo-plugin.
	if code, output := runRuntimeCLI(t, "uninstall", "--only", "runtime"); code != 1 ||
		!strings.Contains(output, "paseo config still references") {
		t.Fatalf("expected dependency refusal, got exit %d:\n%s", code, output)
	}
	if _, err := os.Stat(a.Path("runtime/paseo-plugin/paseo-plugin.json")); err != nil {
		t.Fatalf("refused uninstall removed paseo-plugin: %v", err)
	}

	// User-modified file at a listed path and unknown files inside runtime/ are both preserved;
	// unmodified tracked files are removed.
	modified := a.Path("runtime/t3-adapter/patch.mjs")
	testutil.PutInstallFixture(t, modified, "#!/bin/sh\n# custom user edit\n", 0755)
	if code, output := runRuntimeCLI(t, "uninstall", "--only", "paseo,runtime"); code != 0 {
		t.Fatalf("uninstall --only paseo,runtime exited %d:\n%s", code, output)
	}
	if got := string(testutil.MustReadRuntimeFile(t, userFile)); got != "keep-user-state" {
		t.Fatalf("unknown user file under runtime was altered: %q", got)
	}
	if got := string(testutil.MustReadRuntimeFile(t, modified)); got != "#!/bin/sh\n# custom user edit\n" {
		t.Fatalf("user-modified runtime/t3-adapter/patch.mjs was deleted or altered: %q", got)
	}
	for _, owned := range []string{"runtime/t3-adapter/hook.mjs", "runtime/paseo-plugin/paseo-plugin.json"} {
		if _, err := os.Lstat(a.Path(owned)); !os.IsNotExist(err) {
			t.Errorf("owned runtime asset %s was not removed: %v", owned, err)
		}
	}
	if _, err := os.Lstat(a.Path("runtime/launchers")); !os.IsNotExist(err) {
		t.Errorf("empty runtime/launchers directory was not pruned: %v", err)
	}

	// Pre-existing file in runtime/ with no manifest is never deleted.
	a2 := testutil.RuntimeCLIApp(t)
	preexisting := a2.Path("runtime/bin/t3-np")
	testutil.PutInstallFixture(t, preexisting, "user-owned-script", 0755)
	if code, output := runRuntimeCLI(t, "uninstall", "--only", "runtime"); code != 0 || !strings.Contains(output, "nothing to remove") {
		t.Fatalf("uninstall without manifest exited %d:\n%s", code, output)
	}
	if got := string(testutil.MustReadRuntimeFile(t, preexisting)); got != "user-owned-script" {
		t.Fatalf("pre-existing file without manifest was altered: %q", got)
	}

	// Another Paseo plugin ID referencing runtime/paseo-plugin also blocks full uninstall from removing runtime/.
	a3 := testutil.RuntimeCLIApp(t)
	paseo3 := install.PaseoConfigPath(a3)
	testutil.PutInstallFixture(t, paseo3, `{"pluginsEnabled":true,"plugins":{"alias":{"source":"directory","path":`+strconv.Quote(install.PaseoManagedPluginPath(a3))+`,"enabled":true}}}`, 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("install --only paseo exited %d:\n%s", code, output)
	}
	if code, output := runRuntimeCLI(t, "uninstall", "--only", "paseo,runtime"); code != 1 ||
		!strings.Contains(output, "paseo config still references") {
		t.Fatalf("expected alias plugin dependency refusal, got exit %d:\n%s", code, output)
	}
}

func TestPaseoOwnershipPreservesDisabledAndRefusesForeign(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	path := install.PaseoConfigPath(a)

	// Migrating an owned legacy checkout entry preserves enabled=false.
	legacy := `{"pluginsEnabled":true,"plugins":{"next-prompt":{"source":"directory","path":` + strconv.Quote(a.Path("paseo-plugin")) + `,"enabled":false}}}`
	testutil.PutInstallFixture(t, path, legacy, 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 ||
		!strings.Contains(output, "plugin is disabled") {
		t.Fatalf("install migrating disabled plugin exited %d:\n%s", code, output)
	}
	var cfg map[string]any
	if err := json.Unmarshal(testutil.MustReadRuntimeFile(t, path), &cfg); err != nil {
		t.Fatal(err)
	}
	entry := cfg["plugins"].(map[string]any)["next-prompt"].(map[string]any)
	if entry["path"] != install.PaseoManagedPluginPath(a) || entry["enabled"] != false {
		t.Fatalf("expected managed path with enabled=false preserved, got %#v", entry)
	}

	// Status reports disabled, pluginsEnabled=false, and BROKEN (missing path).
	if code, output := runRuntimeCLI(t, "status"); code != 0 || !strings.Contains(output, "paseo plugin   disabled  (") {
		t.Fatalf("status should report disabled plugin, exited %d:\n%s", code, output)
	}
	testutil.PutInstallFixture(t, path, `{"pluginsEnabled":false,"plugins":{"next-prompt":{"source":"directory","path":`+strconv.Quote(install.PaseoManagedPluginPath(a))+`,"enabled":true}}}`, 0600)
	if code, output := runRuntimeCLI(t, "status"); code != 0 || !strings.Contains(output, "disabled (pluginsEnabled=false)") {
		t.Fatalf("status should report pluginsEnabled=false, exited %d:\n%s", code, output)
	}
	testutil.PutInstallFixture(t, path, `{"plugins":{"next-prompt":{"source":"directory","path":`+strconv.Quote(install.PaseoManagedPluginPath(a))+`,"enabled":true}}}`, 0600)
	if code, output := runRuntimeCLI(t, "status"); code != 0 || !strings.Contains(output, "disabled (pluginsEnabled=false)") {
		t.Fatalf("status should treat omitted pluginsEnabled as false, exited %d:\n%s", code, output)
	}
	testutil.PutInstallFixture(t, path, `{"pluginsEnabled":true,"plugins":{"next-prompt":{"source":"directory","path":`+strconv.Quote(a.Path("missing-plugin-dir"))+`,"enabled":true}}}`, 0600)
	if code, output := runRuntimeCLI(t, "status"); code != 0 || !strings.Contains(output, "BROKEN (missing path)") {
		t.Fatalf("status should report missing plugin path, exited %d:\n%s", code, output)
	}

	// Foreign directory containing "next-prompt" substring is neither overwritten on install nor removed on uninstall.
	foreign := `{"plugins":{"next-prompt":{"source":"directory","path":"/custom/other-next-prompt/plugin","enabled":true}}}`
	testutil.PutInstallFixture(t, path, foreign, 0600)
	if code, output := runRuntimeCLI(t, "install", "--only", "paseo"); code != 1 ||
		!strings.Contains(output, "refusing to overwrite non-managed") {
		t.Fatalf("install should refuse foreign entry, exited %d:\n%s", code, output)
	}
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != foreign {
		t.Fatalf("install modified foreign entry: %s", got)
	}
	if code, _ := runRuntimeCLI(t, "uninstall", "--only", "paseo"); code != 0 {
		t.Fatalf("uninstall --only paseo on foreign entry failed")
	}
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != foreign {
		t.Fatalf("uninstall removed foreign entry: %s", got)
	}
}

func TestAudit06_ReinstallPreservesUserModifiedAndUnmanagedRuntimeFiles(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	paseo := install.PaseoConfigPath(a)
	testutil.PutInstallFixture(t, paseo, `{"pluginsEnabled":true,"plugins":{}}`, 0600)
	if code, out := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("initial install failed (%d):\n%s", code, out)
	}
	patchPath := a.Path("runtime/t3-adapter/patch.mjs")
	const userEdit = "// local user edit must survive reinstall\n"
	testutil.PutInstallFixture(t, patchPath, userEdit, 0644)

	code, out := runRuntimeCLI(t, "install", "--only", "paseo")
	if code == 0 {
		t.Fatalf("reinstall overwrote user-modified runtime file without error:\n%s", out)
	}
	if got := string(testutil.MustReadRuntimeFile(t, patchPath)); got != userEdit {
		t.Fatalf("user-modified patch.mjs was overwritten: got %q", got)
	}

	// Pre-existing unmanaged file under runtime/ without a manifest must also be preserved.
	a2 := testutil.RuntimeCLIApp(t)
	preexisting := a2.Path("runtime/t3-adapter/patch.mjs")
	testutil.PutInstallFixture(t, preexisting, userEdit, 0644)
	if code, out := runRuntimeCLI(t, "install", "--only", "runtime"); code == 0 {
		t.Fatalf("install overwrote pre-existing unmanaged runtime file:\n%s", out)
	}
	if got := string(testutil.MustReadRuntimeFile(t, preexisting)); got != userEdit {
		t.Fatalf("pre-existing unmanaged runtime file was overwritten: got %q", got)
	}
}

func TestHerdrInstallAndUninstallCLI(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	herdrHome := filepath.Join(a.Home, "herdr override")
	t.Setenv("HERDR_APP_HOME", herdrHome)
	modDir := install.HerdrModDir(a)

	code, out := runRuntimeCLI(t, "install", "--only", "herdr")
	if code != 0 || !strings.Contains(out, "herdr   installed in: "+modDir) {
		t.Fatalf("install --only herdr exited %d:\n%s", code, out)
	}
	for _, name := range []string{"mod.json", "main.js", "logic.js", "OVERVIEW.md", ".manifest.json"} {
		if _, err := os.Stat(filepath.Join(modDir, name)); err != nil {
			t.Fatalf("missing installed herdr mod file %s: %v", name, err)
		}
	}

	// Simulate Herdr-generated editor files before uninstall.
	testutil.PutInstallFixture(t, filepath.Join(modDir, "gpui-kit.d.ts"), "// generated\n", 0644)
	testutil.PutInstallFixture(t, filepath.Join(modDir, "jsconfig.json"), "{}\n", 0644)

	code, out = runRuntimeCLI(t, "status")
	if code != 0 || !strings.Contains(out, "herdr mod      installed  ("+modDir+")") {
		t.Fatalf("status after herdr install exited %d:\n%s", code, out)
	}

	code, out = runRuntimeCLI(t, "uninstall", "--only", "herdr")
	if code != 0 || !strings.Contains(out, "herdr   removed: "+modDir) {
		t.Fatalf("uninstall --only herdr exited %d:\n%s", code, out)
	}
	if _, err := os.Lstat(modDir); !os.IsNotExist(err) {
		t.Fatalf("herdr mod dir survived uninstall: %v", err)
	}
}

func TestAlmaInstallAndUninstallCLI(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	t.Setenv("ALMA_PLUGINS_DIR", filepath.Join(a.Home, "alma override", "plugins"))
	dir := filepath.Join(install.AlmaPluginsDir(a), "next-prompt")

	code, out := runRuntimeCLI(t, "install", "--only", "alma")
	if code != 0 || !strings.Contains(out, "alma    installed in: "+dir) {
		t.Fatalf("install --only alma exited %d:\n%s", code, out)
	}
	for _, name := range []string{"manifest.json", "main.ts", "turn.ts", ".manifest.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("missing installed Alma plugin file %s: %v", name, err)
		}
	}
	code, out = runRuntimeCLI(t, "status")
	if code != 0 || !strings.Contains(out, "alma plugin    installed  ("+dir+")") {
		t.Fatalf("status after alma install exited %d:\n%s", code, out)
	}
	code, out = runRuntimeCLI(t, "status", "--json")
	if code != 0 || !strings.Contains(out, `"alma_status":"installed"`) {
		t.Fatalf("status --json after alma install exited %d:\n%s", code, out)
	}

	if err := os.Remove(filepath.Join(dir, "turn.ts")); err != nil {
		t.Fatal(err)
	}
	if _, out = runRuntimeCLI(t, "doctor"); !strings.Contains(out, "alma plugin is incomplete") {
		t.Fatalf("doctor does not report the missing file:\n%s", out)
	}
	code, out = runRuntimeCLI(t, "install", "--refresh")
	if code != 0 || !strings.Contains(out, "alma    refreshed: "+dir) {
		t.Fatalf("install --refresh exited %d:\n%s", code, out)
	}

	code, out = runRuntimeCLI(t, "uninstall", "--only", "alma")
	if code != 0 || !strings.Contains(out, "alma    removed: "+dir) {
		t.Fatalf("uninstall --only alma exited %d:\n%s", code, out)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("Alma plugin dir survived uninstall: %v", err)
	}
}
