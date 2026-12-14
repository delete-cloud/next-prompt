package install

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestNativeLodyLauncherLifecycle(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next prompt.exe")
	path := filepath.Join(dir, "bin", "tool.exe")
	original := OriginalACPPath(path)
	sidecar := path + LodyLauncherSuffix
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
	testutil.PutInstallFixture(t, path, "MZ\x90\x00original agent", 0755)
	entry := LodyEntry{Source: "devin", Path: path, Always: true}
	wrap := func(want string) {
		t.Helper()
		if change, err := wrapNativeLody(exe, entry); change != want || err != nil {
			t.Fatalf("wrap returned %q, %v, want %q", change, err, want)
		}
	}
	wrap("launcher installed")
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00next-prompt v1" {
		t.Fatalf("runtime executable = %q", got)
	}
	if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original agent" {
		t.Fatalf("preserved original = %q", got)
	}
	spec, err := ReadLodyLauncherSpec(path)
	want := LodyLauncherSpec{Mark: lodyLauncherMark, Source: "devin", Real: original, Always: true, ShimSHA256: store.SHA256Hex([]byte("MZ\x90\x00next-prompt v1"))}
	if err != nil || spec == nil || *spec != want || !IsLodyWrapped(path) {
		t.Fatalf("launcher metadata = %+v, %v, want %+v", spec, err, want)
	}
	var wire map[string]any
	if err := json.Unmarshal(testutil.MustReadRuntimeFile(t, sidecar), &wire); err != nil || wire["mark"] != lodyLauncherMark ||
		wire["source"] != "devin" || wire["real"] != original || wire["always"] != true {
		t.Fatalf("invalid sidecar JSON: %v, %v", wire, err)
	}
	args := []string{"acp", "two words", "--always"}
	if got := spec.Arguments(args); !slices.Equal(got, append([]string{"--source", "devin", "--always", "--real", original, "--"}, args...)) {
		t.Fatalf("arguments were not routed to original: %v", got)
	}
	if got := lodyCandidate(dir, sidecar); got {
		t.Fatal("sidecar appeared as an ACP executable")
	}
	wrap("")
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v2", 0755)
	entry.Always = false
	wrap("launcher updated")
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00next-prompt v2" {
		t.Fatalf("updated runtime executable = %q", got)
	}
	spec, err = ReadLodyLauncherSpec(path)
	if err != nil || spec == nil || spec.Always {
		t.Fatalf("updated sidecar did not clear always: %+v, %v", spec, err)
	}
	if change, err := restoreLody(path); change != "original restored" || err != nil {
		t.Fatalf("restore returned %q, %v", change, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00original agent" || platform.Exists(original) || platform.Exists(sidecar) || IsLodyWrapped(path) {
		t.Fatalf("restored %q, backup exists=%v, sidecar exists=%v", got, platform.Exists(original), platform.Exists(sidecar))
	}
}

func TestNativeLodyLauncherRefusesInvalidState(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	backup := OriginalACPPath(path)
	sidecar := path + LodyLauncherSuffix
	testutil.PutInstallFixture(t, exe, "shim", 0755)
	testutil.PutInstallFixture(t, path, "agent", 0755)
	testutil.PutInstallFixture(t, backup, "independent backup", 0755)
	entry := LodyEntry{Source: "devin", Path: path}
	if _, err := wrapNativeLody(exe, entry); err == nil || platform.Exists(sidecar) ||
		string(testutil.MustReadRuntimeFile(t, path)) != "agent" || string(testutil.MustReadRuntimeFile(t, backup)) != "independent backup" {
		t.Fatalf("wrapper clobbered a pre-existing backup: %v", err)
	}
	testutil.PutInstallFixture(t, sidecar, `{"mark":"next-prompt: launcher for Lody's","source":"devin","real":"elsewhere"}`, 0600)
	if _, err := restoreLody(path); err == nil || string(testutil.MustReadRuntimeFile(t, path)) != "agent" {
		t.Fatalf("restore accepted invalid metadata: %v", err)
	}
}

func TestNativeLodyInPlaceRepairAndInterruptedRestore(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	original := OriginalACPPath(path)
	sidecar := path + LodyLauncherSuffix
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
	testutil.PutInstallFixture(t, path, "MZ\x90\x00original v1", 0755)
	entry := LodyEntry{Source: "devin", Path: path}
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("initial wrap failed: %q, %v", change, err)
	}

	// Simulate Lody replacing agent.exe in place with a repaired v2 PE binary while stale sidecar+backup remain.
	testutil.PutInstallFixture(t, path, "MZ\x90\x00repaired v2", 0755)
	if change, err := restoreLody(path); err != nil || !platform.Exists(path) || platform.Exists(original) || platform.Exists(sidecar) {
		t.Fatalf("restore after in-place repair failed: %q, %v", change, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00repaired v2" {
		t.Fatalf("restore overwrote repaired binary with old backup: %q", got)
	}

	// Re-wrap, simulate in-place repair again, and ensure wrap backs up the NEW v3 PE binary instead of keeping v2.
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("rewrap failed: %q, %v", change, err)
	}
	testutil.PutInstallFixture(t, path, "MZ\x90\x00repaired v3", 0755)
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("wrap after in-place repair failed: %q, %v", change, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00repaired v3" {
		t.Fatalf("backup did not capture repaired v3 binary: %q", got)
	}

	// Simulate interrupted restore where original was already moved back to path, leaving only stale sidecar.
	if err := os.Rename(original, path); err != nil {
		t.Fatal(err)
	}
	if change, err := restoreLody(path); change != "original restored" || err != nil || platform.Exists(sidecar) {
		t.Fatalf("retry after interrupted restore failed: %q, %v, sidecar=%v", change, err, platform.Exists(sidecar))
	}
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00repaired v3" {
		t.Fatalf("interrupted restore retry altered binary: %q", got)
	}
}

func TestAudit01_WindowsLauncherInterruptedUpgradePreservesOriginal(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	original := OriginalACPPath(path)
	sidecar := path + LodyLauncherSuffix

	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
	testutil.PutInstallFixture(t, path, "MZ\x90\x00original agent", 0755)
	entry := LodyEntry{Source: "devin", Path: path}
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("initial wrap failed: %q, %v", change, err)
	}

	// Simulate crash after v2 binary is written to path but before final sidecar commit.
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v2", 0755)
	afterNativeLauncherBinaryWrite = func() error { return errors.New("simulated crash before sidecar commit") }
	t.Cleanup(func() { afterNativeLauncherBinaryWrite = nil })
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("expected simulated crash error during upgrade")
	}
	afterNativeLauncherBinaryWrite = nil

	// Recovering via restore must restore the original agent, NOT delete .next-prompt-orig.
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00next-prompt v2" {
		t.Fatalf("expected v2 shim on disk after interrupted upgrade, got %q", got)
	}
	if change, err := restoreLody(path); change != "original restored" || err != nil {
		t.Fatalf("restore after interrupted upgrade failed: %q, %v", change, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00original agent" || platform.Exists(original) || platform.Exists(sidecar) {
		t.Fatalf("original agent was lost after interrupted upgrade restore: path=%q origExists=%v", got, platform.Exists(original))
	}

	// Repeat: simulate interrupted v1->v2 upgrade and recover via re-running wrapNativeLody.
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("re-install v1 failed: %q, %v", change, err)
	}
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v2", 0755)
	afterNativeLauncherBinaryWrite = func() error { return errors.New("simulated crash") }
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("expected simulated crash")
	}
	afterNativeLauncherBinaryWrite = nil

	if change, err := wrapNativeLody(exe, entry); change != "launcher updated" || err != nil {
		t.Fatalf("recovery wrap failed: %q, %v", change, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original agent" {
		t.Fatalf("recovery wrap corrupted original backup: %q", got)
	}
	spec, err := ReadLodyLauncherSpec(path)
	if err != nil || spec == nil || spec.PendingShimSHA256 != "" || spec.ShimSHA256 != store.SHA256Hex([]byte("MZ\x90\x00next-prompt v2")) {
		t.Fatalf("recovery wrap did not finalize sidecar: %+v, %v", spec, err)
	}
}

func TestAudit01_NativeLauncherUnreadablePathPreservesBackup(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX chmod 0000 permission test requires non-root unix")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	original := OriginalACPPath(path)
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
	testutil.PutInstallFixture(t, path, "MZ\x90\x00original agent", 0755)

	entry := LodyEntry{Source: "devin", Path: path}
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("initial wrap failed: %q, %v", change, err)
	}
	if err := os.Chmod(path, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0755)

	if _, err := restoreLody(path); err == nil {
		t.Fatal("restoreLody succeeded despite unreadable shim path")
	}
	if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original agent" {
		t.Fatalf("restoreLody damaged or deleted backup on unreadable path: %q", got)
	}
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("wrapNativeLody succeeded despite unreadable shim path")
	}
	if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original agent" {
		t.Fatalf("wrapNativeLody damaged or deleted backup on unreadable path: %q", got)
	}
}

func TestAuditR2_ConsecutiveInterruptedUpgradesPreserveOriginal(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	original := OriginalACPPath(path)

	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
	testutil.PutInstallFixture(t, path, "MZ\x90\x00original agent", 0755)
	entry := LodyEntry{Source: "devin", Path: path}
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("install v1 failed: %q, %v", change, err)
	}

	// 1) Crash after v1->v2 binary write before final sidecar commit: disk has v2, sidecar has {v1, pending:v2}.
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v2", 0755)
	afterNativeLauncherBinaryWrite = func() error { return errors.New("crash after v2 write") }
	t.Cleanup(func() { afterNativeLauncherBinaryWrite = nil })
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("expected simulated crash on v1->v2")
	}
	afterNativeLauncherBinaryWrite = nil

	// 2) Next upgrade attempts v3 and writes prepared sidecar before replacing binary.
	// Simulate failure right before v3 replaces path by writing the exact prepared state
	// via wrapNativeLody? Better: verify wrapNativeLody updates ShimSHA256 to v2 before v3 write.
	testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v3", 0755)
	afterNativeLauncherBinaryWrite = func() error { return errors.New("crash after v3 write") }
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("expected simulated crash on v2->v3")
	}
	afterNativeLauncherBinaryWrite = nil
	spec, err := ReadLodyLauncherSpec(path)
	if err != nil || spec == nil {
		t.Fatalf("read sidecar: %+v, %v", spec, err)
	}
	if spec.ShimSHA256 != store.SHA256Hex([]byte("MZ\x90\x00next-prompt v2")) || spec.PendingShimSHA256 != store.SHA256Hex([]byte("MZ\x90\x00next-prompt v3")) {
		t.Fatalf("prepared sidecar did not capture on-disk v2 hash: %+v", spec)
	}
	// Even if path still held v2 (v3 replace failed), restore must recognize v2 and restore original agent.
	testutil.PutInstallFixture(t, path, "MZ\x90\x00next-prompt v2", 0755)
	if change, err := restoreLody(path); change != "original restored" || err != nil {
		t.Fatalf("restore after consecutive interrupted upgrades failed: %q, %v", change, err)
	}
	if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00original agent" || platform.Exists(original) {
		t.Fatalf("original agent lost: path=%q origExists=%v", got, platform.Exists(original))
	}
}

func TestH6_NativeLodyFailClosedProtectsOriginal(t *testing.T) {
	t.Run("restoreLody fails closed when sidecar is missing even if exe looks valid", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "agent.exe")
		original := OriginalACPPath(path)
		testutil.PutInstallFixture(t, path, "MZ\x90\x00current-exe", 0755)
		testutil.PutInstallFixture(t, original, "MZ\x90\x00true-original", 0755)

		if _, err := restoreLody(path); err == nil {
			t.Fatal("restoreLody succeeded on Windows .exe with missing sidecar and existing backup")
		}
		if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00true-original" {
			t.Fatalf("restoreLody deleted or altered backup when sidecar missing: %q", got)
		}
		if got := string(testutil.MustReadRuntimeFile(t, path)); got != "MZ\x90\x00current-exe" {
			t.Fatalf("restoreLody altered current exe when sidecar missing: %q", got)
		}
	})

	t.Run("restoreLody and wrapNativeLody fail closed when mismatched exe is corrupt or non-PE", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"empty", ""},
			{"non-PE text", "not a PE binary"},
			{"single byte", "M"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				exe := filepath.Join(dir, "next-prompt.exe")
				path := filepath.Join(dir, "agent.exe")
				original := OriginalACPPath(path)
				sidecar := path + LodyLauncherSuffix
				testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
				testutil.PutInstallFixture(t, path, "MZ\x90\x00original agent", 0755)
				entry := LodyEntry{Source: "devin", Path: path}
				if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
					t.Fatalf("initial wrap failed: %q, %v", change, err)
				}
				// Overwrite path with anomalous/corrupt bytes (hash mismatches shim AND not valid PE).
				testutil.PutInstallFixture(t, path, tc.body, 0755)

				if _, err := restoreLody(path); err == nil {
					t.Fatalf("restoreLody succeeded on corrupt/non-PE mismatch (%s)", tc.name)
				}
				if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original agent" {
					t.Fatalf("restoreLody damaged backup on %s: %q", tc.name, got)
				}
				if !platform.Exists(sidecar) {
					t.Fatalf("restoreLody deleted sidecar on %s", tc.name)
				}

				if _, err := wrapNativeLody(exe, entry); err == nil {
					t.Fatalf("wrapNativeLody succeeded on corrupt/non-PE mismatch (%s)", tc.name)
				}
				if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original agent" {
					t.Fatalf("wrapNativeLody damaged backup on %s: %q", tc.name, got)
				}
				if !platform.Exists(sidecar) {
					t.Fatalf("wrapNativeLody deleted sidecar on %s", tc.name)
				}
			})
		}
	})

	t.Run("restoreLody and wrapNativeLody fail closed when sidecar lacks shim_sha256", func(t *testing.T) {
		dir := t.TempDir()
		exe := filepath.Join(dir, "next-prompt.exe")
		path := filepath.Join(dir, "agent.exe")
		original := OriginalACPPath(path)
		sidecar := path + LodyLauncherSuffix
		testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
		testutil.PutInstallFixture(t, path, "MZ\x90\x00current", 0755)
		testutil.PutInstallFixture(t, original, "MZ\x90\x00original", 0755)
		meta, err := json.Marshal(LodyLauncherSpec{
			Mark:   lodyLauncherMark,
			Source: "devin",
			Real:   original,
		})
		if err != nil {
			t.Fatal(err)
		}
		testutil.PutInstallFixture(t, sidecar, string(meta)+"\n", 0600)

		if _, err := restoreLody(path); err == nil {
			t.Fatal("restoreLody succeeded when sidecar omitted shim_sha256")
		}
		if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original" {
			t.Fatalf("restoreLody modified backup when sidecar omitted shim_sha256: %q", got)
		}
		if _, err := wrapNativeLody(exe, LodyEntry{Source: "devin", Path: path}); err == nil {
			t.Fatal("wrapNativeLody succeeded when sidecar omitted shim_sha256")
		}
		if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original" {
			t.Fatalf("wrapNativeLody modified backup when sidecar omitted shim_sha256: %q", got)
		}
	})

	t.Run("restoreLody fails closed on corrupt sidecar JSON and preserves backup", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "agent.exe")
		original := OriginalACPPath(path)
		sidecar := path + LodyLauncherSuffix
		testutil.PutInstallFixture(t, path, "MZ\x90\x00current", 0755)
		testutil.PutInstallFixture(t, original, "MZ\x90\x00original", 0755)
		testutil.PutInstallFixture(t, sidecar, "{corrupt json", 0600)

		if _, err := restoreLody(path); err == nil {
			t.Fatal("restoreLody succeeded on corrupt sidecar JSON")
		}
		if got := string(testutil.MustReadRuntimeFile(t, original)); got != "MZ\x90\x00original" {
			t.Fatalf("backup damaged on corrupt sidecar: %q", got)
		}
	})

	t.Run("restoreLody fails closed on interrupted restore when current exe is corrupt", func(t *testing.T) {
		dir := t.TempDir()
		exe := filepath.Join(dir, "next-prompt.exe")
		path := filepath.Join(dir, "agent.exe")
		original := OriginalACPPath(path)
		sidecar := path + LodyLauncherSuffix
		testutil.PutInstallFixture(t, exe, "MZ\x90\x00next-prompt v1", 0755)
		testutil.PutInstallFixture(t, path, "MZ\x90\x00original", 0755)
		if change, err := wrapNativeLody(exe, LodyEntry{Source: "devin", Path: path}); change != "launcher installed" || err != nil {
			t.Fatalf("initial wrap failed: %q, %v", change, err)
		}
		if err := os.Remove(original); err != nil {
			t.Fatal(err)
		}
		testutil.PutInstallFixture(t, path, "", 0755)

		if _, err := restoreLody(path); err == nil {
			t.Fatal("restoreLody succeeded on interrupted restore with empty exe")
		}
		if !platform.Exists(sidecar) {
			t.Fatal("restoreLody deleted sidecar despite anomalous exe")
		}
	})
}
