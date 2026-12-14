package install

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

// Property: under any sequence of wrap, restore, Lody replacing the agent in
// place, next-prompt upgrades and interrupted restores, the files match a
// simple model: wrapped means the launcher is the current shim and the backup
// holds the newest agent Lody installed; restored means the newest agent is
// back in place with its mode and nothing of ours is left in the directory.
// Guards past bugs: wrap/restore of Lody runtimes, Lody repairing the agent
// in place while wrapped, and a restore interrupted halfway.
func FuzzLodyLauncherWrapRestoreModel(f *testing.F) {
	f.Add([]byte{0, 1})             // wrap, restore
	f.Add([]byte{0, 0, 3, 0, 1})    // wrap twice, upgrade shim, rewrap, restore
	f.Add([]byte{0, 2, 1})          // Lody repairs in place, then restore
	f.Add([]byte{0, 2, 0, 1})       // repair, rewrap captures the new agent
	f.Add([]byte{0, 4, 1, 0, 9, 1}) // interrupted restore then retry
	f.Add([]byte{1, 2, 1, 0, 2, 2, 0, 1})
	root := f.TempDir()
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 40 {
			t.Skip()
		}
		dir, err := os.MkdirTemp(root, "lody")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		exe := filepath.Join(dir, "next prompt.exe")
		bin := filepath.Join(dir, "bin")
		path := filepath.Join(bin, "devin.exe")
		original := OriginalACPPath(path)
		sidecar := path + LodyLauncherSuffix
		testutil.PutInstallFixture(t, exe, "MZ\x90\x00shim v0", 0755)
		testutil.PutInstallFixture(t, path, "MZ\x90\x00agent v0", 0755)

		agent, agentMode := "MZ\x90\x00agent v0", os.FileMode(0755) // newest agent Lody installed
		shim, launcher := "MZ\x90\x00shim v0", ""                   // current shim, shim in place when wrapped
		wrapped, backupFresh := false, false                        // backupFresh: backup still equals agent

		read := func(p string) string { return string(testutil.MustReadRuntimeFile(t, p)) }
		check := func(step int, op string) {
			t.Helper()
			where := fmt.Sprintf("step %d (%s) of %v", step, op, ops)
			entries, err := os.ReadDir(bin)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			sort.Strings(names)
			if !wrapped {
				if got := read(path); got != agent {
					t.Fatalf("%s: restored agent = %q, want %q", where, got, agent)
				}
				if len(names) != 1 {
					t.Fatalf("%s: leftovers after restore: %v", where, names)
				}
				if info, err := os.Stat(path); err == nil && runtime.GOOS != "windows" && info.Mode().Perm() != agentMode {
					t.Fatalf("%s: restored mode %v, want %v", where, info.Mode().Perm(), agentMode)
				}
				if IsLodyWrapped(path) {
					t.Fatalf("%s: still reported wrapped", where)
				}
				return
			}
			if got := read(path); got != launcher {
				t.Fatalf("%s: launcher = %q, want %q", where, got, launcher)
			}
			if backupFresh && read(original) != agent {
				t.Fatalf("%s: backup = %q, want %q", where, read(original), agent)
			}
			if len(names) != 3 {
				t.Fatalf("%s: wrapped directory holds %v", where, names)
			}
			if !platform.Exists(sidecar) || !platform.Exists(original) {
				t.Fatalf("%s: wrapped without sidecar or backup: %v", where, names)
			}
		}

		check(-1, "start")
		for i, b := range ops {
			switch b % 5 {
			case 0: // install / sync
				entry := LodyEntry{Source: "devin", Path: path, Always: b&8 != 0}
				if _, err := wrapNativeLody(exe, entry); err != nil {
					t.Fatalf("step %d wrap of %v: %v", i, ops, err)
				}
				wrapped, launcher, backupFresh = true, shim, true
				spec, err := ReadLodyLauncherSpec(path)
				if err != nil || spec == nil || spec.Always != entry.Always || spec.Real != original {
					t.Fatalf("step %d: launcher spec %+v, %v", i, spec, err)
				}
				check(i, "wrap")
			case 1: // uninstall
				if _, err := restoreLody(path); err != nil {
					t.Fatalf("step %d restore of %v: %v", i, ops, err)
				}
				wrapped = false
				check(i, "restore")
			case 2: // Lody installs a new agent build in place
				agent = fmt.Sprintf("MZ\x90\x00agent v%d", i+1)
				agentMode = []os.FileMode{0755, 0700, 0750}[int(b>>3)%3]
				// A fresh file, as a download would be, so the new mode applies.
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				testutil.PutInstallFixture(t, path, agent, agentMode)
				if wrapped {
					// The launcher is gone until the next sync; the stale backup must not win.
					launcher, backupFresh = agent, false
				}
				if !wrapped {
					check(i, "lody update")
				}
			case 3: // next-prompt upgrade (the launcher updates on the next wrap)
				shim = fmt.Sprintf("MZ\x90\x00shim v%d", i+1)
				testutil.PutInstallFixture(t, exe, shim, 0755)
			case 4: // restore interrupted after moving the backup back
				if !wrapped || !backupFresh {
					continue
				}
				if err := os.Rename(original, path); err != nil {
					t.Fatal(err)
				}
				if _, err := restoreLody(path); err != nil {
					t.Fatalf("step %d retry after interrupted restore of %v: %v", i, ops, err)
				}
				wrapped = false
				check(i, "interrupted restore")
			}
		}
		if wrapped {
			if _, err := restoreLody(path); err != nil {
				t.Fatalf("final restore of %v: %v", ops, err)
			}
			wrapped = false
		}
		check(len(ops), "final restore")
	})
}
