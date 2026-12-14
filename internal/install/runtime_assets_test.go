package install

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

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
			a := testutil.ScratchApp(t)
			if err := materializeRuntimeFor(a, tc.exe, tc.goos); err != nil {
				t.Fatal(err)
			}
			manifest, err := readRuntimeManifest(a)
			if err != nil || manifest == nil {
				t.Fatalf("readRuntimeManifest: %v, %v", manifest, err)
			}
			specs := StatusLaunchersForOS(tc.goos)
			if len(specs) != len(tc.wantRels) {
				t.Fatalf("statusLaunchersForOS(%s) len=%d, want %d: %+v", tc.goos, len(specs), len(tc.wantRels), specs)
			}
			for i, spec := range specs {
				if spec.Rel != tc.wantRels[i] {
					t.Errorf("spec[%d].rel = %q, want %q", i, spec.Rel, tc.wantRels[i])
				}
				if spec.Label != strings.TrimPrefix(spec.Rel, "launchers/") {
					t.Errorf("spec[%d].label = %q, want suffix of %q", i, spec.Label, spec.Rel)
				}
				wantRole := "ACP adapter"
				if spec.Rel == tc.claudeRel {
					wantRole = "Claude shim"
				}
				if spec.Role != wantRole {
					t.Errorf("spec[%d](%s).role = %q, want %q", i, spec.Rel, spec.Role, wantRole)
				}
				if spec.Host == "" {
					t.Errorf("spec[%d](%s) has empty host", i, spec.Rel)
				}
				if manifest.Files[spec.Rel] == "" {
					t.Errorf("status launcher %s missing from materialized manifest for %s", spec.Rel, tc.goos)
				}
			}
		})
	}
}

func TestRemoveRuntimeRefusesSymlinkAncestor(t *testing.T) {
	a := testutil.ScratchApp(t)
	if err := materializeRuntime(a, "/fixture/next-prompt"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	victim := filepath.Join(outside, "np-acp")
	if runtime.GOOS == "windows" {
		victim = filepath.Join(outside, "np-acp.cmd")
	}
	// Replace runtime/launchers with a symlink pointing outside runtime/ after materialization.
	launchersDir := a.Path("runtime/launchers")
	origData := testutil.MustReadRuntimeFile(t, filepath.Join(launchersDir, filepath.Base(victim)))
	if err := os.RemoveAll(launchersDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, launchersDir); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	testutil.PutInstallFixture(t, victim, string(origData), 0755)
	if _, err := removeRuntimeLocked(a); err == nil || !strings.Contains(err.Error(), "runtime asset directory") {
		t.Fatalf("expected symlink ancestor error during removeRuntimeLocked, got %v", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("removeRuntimeLocked escaped symlink and deleted outside file: %v", err)
	}
}

func TestMaterializeRuntimeRefusesSymlinkDirectory(t *testing.T) {
	a := testutil.ScratchApp(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, a.Path("runtime")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	err := materializeRuntime(a, "/fixture/next-prompt")
	if err == nil || !strings.Contains(err.Error(), "runtime asset directory") {
		t.Fatalf("expected an error for a symlink runtime directory, got %v", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("materialization escaped runtime: %v, %v", entries, err)
	}
}

func TestEditPaseoConfigCreatesPluginsAndPreservesForeignEntry(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	path := filepath.Join(a.Home, ".paseo", "config.json")
	testutil.PutInstallFixture(t, path, `{"keep":"value"}`, 0600)
	if _, err := editPaseoConfig(a, t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	cfg, plugins, err := DecodePaseoConfig(path, testutil.MustReadRuntimeFile(t, path))
	if err != nil || cfg["keep"] != "value" || store.Object(plugins["next-prompt"])["path"] != a.Path("runtime/paseo-plugin") {
		t.Fatalf("missing registration in new plugins object: cfg=%v, err=%v", cfg, err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	backup := t.TempDir()
	if _, err := editPaseoConfig(a, backup, false); err != nil {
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
		testutil.PutInstallFixture(t, path, foreign, 0600)
		if _, err := editPaseoConfig(a, backup, true); err != nil {
			t.Fatal(err)
		}
		if got := string(testutil.MustReadRuntimeFile(t, path)); got != foreign {
			t.Fatalf("uninstall changed a foreign plugin: %s", got)
		}
	}
}

func TestEditPaseoConfigRefusesConcurrentWrite(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	path := PaseoConfigPath(a)
	original := "{\"keep\":true}\n"
	concurrent := "{\"keep\":false}\n"
	testutil.PutInstallFixture(t, path, original, 0600)
	beforeHookRename = func(path string) {
		if err := os.WriteFile(path, []byte(concurrent), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { beforeHookRename = nil })
	backup := t.TempDir()
	if _, err := editPaseoConfig(a, backup, false); err == nil || !strings.Contains(err.Error(), "changed concurrently") {
		t.Fatalf("expected concurrent edit error, got %v", err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != concurrent {
		t.Fatalf("concurrent edit was overwritten: %s", got)
	}
	entries, err := os.ReadDir(backup)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one backup before CAS: %v, %v", entries, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, filepath.Join(backup, entries[0].Name()))); got != original {
		t.Fatalf("backup differs from original bytes: %s", got)
	}
}

func TestM12_RuntimeAssetTOCTOUConcurrentModificationCaught(t *testing.T) {
	t.Run("catches concurrent edit to existing managed asset before write", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		if err := materializeRuntime(a, "/fixture/v1/next-prompt"); err != nil {
			t.Fatal(err)
		}
		watched := "launchers/np-acp"
		if runtime.GOOS == "windows" {
			watched = "launchers/np-acp.cmd"
		}
		const userEdit = "# user concurrent edit\n"
		beforeRuntimeFileWrite = func(name, target string) {
			if name == watched {
				if err := os.WriteFile(target, []byte(userEdit), 0755); err != nil {
					t.Errorf("inject concurrent edit: %v", err)
				}
			}
		}
		t.Cleanup(func() { beforeRuntimeFileWrite = nil })

		err := materializeRuntime(a, "/fixture/v2/next-prompt")
		if err == nil || !strings.Contains(err.Error(), "changed concurrently") {
			t.Fatalf("expected concurrent modification conflict error, got %v", err)
		}
		got := string(testutil.MustReadRuntimeFile(t, a.Path(filepath.FromSlash("runtime/"+watched))))
		if got != userEdit {
			t.Fatalf("concurrent edit was overwritten: got %q, want %q", got, userEdit)
		}
	})

	t.Run("catches concurrent creation of previously missing asset before write", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		const watched = "t3-adapter/hook.mjs"
		const userCreated = "// user created concurrently\n"
		beforeRuntimeFileWrite = func(name, target string) {
			if name == watched {
				if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
					t.Errorf("mkdir: %v", err)
					return
				}
				if err := os.WriteFile(target, []byte(userCreated), 0644); err != nil {
					t.Errorf("inject concurrent create: %v", err)
				}
			}
		}
		t.Cleanup(func() { beforeRuntimeFileWrite = nil })

		err := materializeRuntime(a, "/fixture/v1/next-prompt")
		if err == nil || !strings.Contains(err.Error(), "appeared concurrently") {
			t.Fatalf("expected concurrent creation conflict error, got %v", err)
		}
		got := string(testutil.MustReadRuntimeFile(t, a.Path(filepath.FromSlash("runtime/"+watched))))
		if got != userCreated {
			t.Fatalf("concurrently created file was overwritten: got %q, want %q", got, userCreated)
		}
	})

	t.Run("catches concurrent modification to manifest before write", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		if err := materializeRuntime(a, "/fixture/v1/next-prompt"); err != nil {
			t.Fatal(err)
		}
		const externalManifest = "{\"files\":{\"custom\":\"deadbeef\"}}\n"
		beforeRuntimeFileWrite = func(name, target string) {
			if name == runtimeManifestName {
				if err := os.WriteFile(target, []byte(externalManifest), 0600); err != nil {
					t.Errorf("inject manifest edit: %v", err)
				}
			}
		}
		t.Cleanup(func() { beforeRuntimeFileWrite = nil })

		err := materializeRuntime(a, "/fixture/v2/next-prompt")
		if err == nil || !strings.Contains(err.Error(), "changed concurrently") {
			t.Fatalf("expected concurrent manifest conflict error, got %v", err)
		}
		got := string(testutil.MustReadRuntimeFile(t, a.Path(filepath.FromSlash("runtime/"+runtimeManifestName))))
		if got != externalManifest {
			t.Fatalf("concurrent manifest edit was overwritten: got %q, want %q", got, externalManifest)
		}
	})
}
