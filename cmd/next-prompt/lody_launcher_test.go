package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestNativeLodyLauncherLifecycle(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next prompt.exe")
	path := filepath.Join(dir, "bin", "tool.exe")
	original := originalACPPath(path)
	sidecar := path + lodyLauncherSuffix
	putInstallFixture(t, exe, "next-prompt v1", 0755)
	putInstallFixture(t, path, "original agent", 0755)
	entry := lodyEntry{source: "devin", path: path, always: true}
	wrap := func(want string) {
		t.Helper()
		if change, err := wrapNativeLody(exe, entry); change != want || err != nil {
			t.Fatalf("wrap returned %q, %v, want %q", change, err, want)
		}
	}
	wrap("launcher installed")
	if got := string(mustReadRuntimeFile(t, path)); got != "next-prompt v1" {
		t.Fatalf("runtime executable = %q", got)
	}
	if got := string(mustReadRuntimeFile(t, original)); got != "original agent" {
		t.Fatalf("preserved original = %q", got)
	}
	spec, err := readLodyLauncherSpec(path)
	want := lodyLauncherSpec{Mark: lodyLauncherMark, Source: "devin", Real: original, Always: true, ShimSHA256: sha256Hex([]byte("next-prompt v1"))}
	if err != nil || spec == nil || *spec != want || !isLodyWrapped(path) {
		t.Fatalf("launcher metadata = %+v, %v, want %+v", spec, err, want)
	}
	var wire map[string]any
	if err := json.Unmarshal(mustReadRuntimeFile(t, sidecar), &wire); err != nil || wire["mark"] != lodyLauncherMark ||
		wire["source"] != "devin" || wire["real"] != original || wire["always"] != true {
		t.Fatalf("invalid sidecar JSON: %v, %v", wire, err)
	}
	args := []string{"acp", "two words", "--always"}
	got, err := parseManagedACP(spec.arguments(args))
	if err != nil || got.source != "devin" || !got.always || got.spec != original || !slices.Equal(got.args, args) {
		t.Fatalf("arguments were not routed to original: %+v, %v", got, err)
	}
	if got := lodyCandidate(dir, sidecar); got {
		t.Fatal("sidecar appeared as an ACP executable")
	}
	wrap("")
	putInstallFixture(t, exe, "next-prompt v2", 0755)
	entry.always = false
	wrap("launcher updated")
	if got := string(mustReadRuntimeFile(t, path)); got != "next-prompt v2" {
		t.Fatalf("updated runtime executable = %q", got)
	}
	spec, err = readLodyLauncherSpec(path)
	if err != nil || spec == nil || spec.Always {
		t.Fatalf("updated sidecar did not clear always: %+v, %v", spec, err)
	}
	if change, err := restoreLody(path); change != "original restored" || err != nil {
		t.Fatalf("restore returned %q, %v", change, err)
	}
	if got := string(mustReadRuntimeFile(t, path)); got != "original agent" || exists(original) || exists(sidecar) || isLodyWrapped(path) {
		t.Fatalf("restored %q, backup exists=%v, sidecar exists=%v", got, exists(original), exists(sidecar))
	}
}

func TestNativeLodyLauncherRefusesInvalidState(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	backup := originalACPPath(path)
	sidecar := path + lodyLauncherSuffix
	putInstallFixture(t, exe, "shim", 0755)
	putInstallFixture(t, path, "agent", 0755)
	putInstallFixture(t, backup, "independent backup", 0755)
	entry := lodyEntry{source: "devin", path: path}
	if _, err := wrapNativeLody(exe, entry); err == nil || exists(sidecar) ||
		string(mustReadRuntimeFile(t, path)) != "agent" || string(mustReadRuntimeFile(t, backup)) != "independent backup" {
		t.Fatalf("wrapper clobbered a pre-existing backup: %v", err)
	}
	putInstallFixture(t, sidecar, `{"mark":"next-prompt: launcher for Lody's","source":"devin","real":"elsewhere"}`, 0600)
	if _, err := restoreLody(path); err == nil || string(mustReadRuntimeFile(t, path)) != "agent" {
		t.Fatalf("restore accepted invalid metadata: %v", err)
	}
}

func TestNativeLodyInPlaceRepairAndInterruptedRestore(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	original := originalACPPath(path)
	sidecar := path + lodyLauncherSuffix
	putInstallFixture(t, exe, "next-prompt v1", 0755)
	putInstallFixture(t, path, "original v1", 0755)
	entry := lodyEntry{source: "devin", path: path}
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("initial wrap failed: %q, %v", change, err)
	}

	// Simulate Lody replacing agent.exe in place with a repaired v2 binary while stale sidecar+backup remain.
	putInstallFixture(t, path, "repaired v2", 0755)
	if change, err := restoreLody(path); err != nil || !exists(path) || exists(original) || exists(sidecar) {
		t.Fatalf("restore after in-place repair failed: %q, %v", change, err)
	}
	if got := string(mustReadRuntimeFile(t, path)); got != "repaired v2" {
		t.Fatalf("restore overwrote repaired binary with old backup: %q", got)
	}

	// Re-wrap, simulate in-place repair again, and ensure wrap backs up the NEW v3 binary instead of keeping v2.
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("rewrap failed: %q, %v", change, err)
	}
	putInstallFixture(t, path, "repaired v3", 0755)
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("wrap after in-place repair failed: %q, %v", change, err)
	}
	if got := string(mustReadRuntimeFile(t, original)); got != "repaired v3" {
		t.Fatalf("backup did not capture repaired v3 binary: %q", got)
	}

	// Simulate interrupted restore where original was already moved back to path, leaving only stale sidecar.
	if err := os.Rename(original, path); err != nil {
		t.Fatal(err)
	}
	if change, err := restoreLody(path); change != "original restored" || err != nil || exists(sidecar) {
		t.Fatalf("retry after interrupted restore failed: %q, %v, sidecar=%v", change, err, exists(sidecar))
	}
	if got := string(mustReadRuntimeFile(t, path)); got != "repaired v3" {
		t.Fatalf("interrupted restore retry altered binary: %q", got)
	}
}

func TestAudit01_WindowsLauncherInterruptedUpgradePreservesOriginal(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	original := originalACPPath(path)
	sidecar := path + lodyLauncherSuffix

	putInstallFixture(t, exe, "next-prompt v1", 0755)
	putInstallFixture(t, path, "original agent", 0755)
	entry := lodyEntry{source: "devin", path: path}
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("initial wrap failed: %q, %v", change, err)
	}

	// Simulate crash after v2 binary is written to path but before final sidecar commit.
	putInstallFixture(t, exe, "next-prompt v2", 0755)
	afterNativeLauncherBinaryWrite = func() error { return errors.New("simulated crash before sidecar commit") }
	t.Cleanup(func() { afterNativeLauncherBinaryWrite = nil })
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("expected simulated crash error during upgrade")
	}
	afterNativeLauncherBinaryWrite = nil

	// Recovering via restore must restore the original agent, NOT delete .next-prompt-orig.
	if got := string(mustReadRuntimeFile(t, path)); got != "next-prompt v2" {
		t.Fatalf("expected v2 shim on disk after interrupted upgrade, got %q", got)
	}
	if change, err := restoreLody(path); change != "original restored" || err != nil {
		t.Fatalf("restore after interrupted upgrade failed: %q, %v", change, err)
	}
	if got := string(mustReadRuntimeFile(t, path)); got != "original agent" || exists(original) || exists(sidecar) {
		t.Fatalf("original agent was lost after interrupted upgrade restore: path=%q origExists=%v", got, exists(original))
	}

	// Repeat: simulate interrupted v1->v2 upgrade and recover via re-running wrapNativeLody.
	putInstallFixture(t, exe, "next-prompt v1", 0755)
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("re-install v1 failed: %q, %v", change, err)
	}
	putInstallFixture(t, exe, "next-prompt v2", 0755)
	afterNativeLauncherBinaryWrite = func() error { return errors.New("simulated crash") }
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("expected simulated crash")
	}
	afterNativeLauncherBinaryWrite = nil

	if change, err := wrapNativeLody(exe, entry); change != "launcher updated" || err != nil {
		t.Fatalf("recovery wrap failed: %q, %v", change, err)
	}
	if got := string(mustReadRuntimeFile(t, original)); got != "original agent" {
		t.Fatalf("recovery wrap corrupted original backup: %q", got)
	}
	spec, err := readLodyLauncherSpec(path)
	if err != nil || spec == nil || spec.PendingShimSHA256 != "" || spec.ShimSHA256 != sha256Hex([]byte("next-prompt v2")) {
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
	original := originalACPPath(path)
	putInstallFixture(t, exe, "next-prompt v1", 0755)
	putInstallFixture(t, path, "original agent", 0755)

	entry := lodyEntry{source: "devin", path: path}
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
	if got := string(mustReadRuntimeFile(t, original)); got != "original agent" {
		t.Fatalf("restoreLody damaged or deleted backup on unreadable path: %q", got)
	}
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("wrapNativeLody succeeded despite unreadable shim path")
	}
	if got := string(mustReadRuntimeFile(t, original)); got != "original agent" {
		t.Fatalf("wrapNativeLody damaged or deleted backup on unreadable path: %q", got)
	}
}

func TestAuditR2_ConsecutiveInterruptedUpgradesPreserveOriginal(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "next-prompt.exe")
	path := filepath.Join(dir, "agent.exe")
	original := originalACPPath(path)

	putInstallFixture(t, exe, "next-prompt v1", 0755)
	putInstallFixture(t, path, "original agent", 0755)
	entry := lodyEntry{source: "devin", path: path}
	if change, err := wrapNativeLody(exe, entry); change != "launcher installed" || err != nil {
		t.Fatalf("install v1 failed: %q, %v", change, err)
	}

	// 1) Crash after v1->v2 binary write before final sidecar commit: disk has v2, sidecar has {v1, pending:v2}.
	putInstallFixture(t, exe, "next-prompt v2", 0755)
	afterNativeLauncherBinaryWrite = func() error { return errors.New("crash after v2 write") }
	t.Cleanup(func() { afterNativeLauncherBinaryWrite = nil })
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("expected simulated crash on v1->v2")
	}
	afterNativeLauncherBinaryWrite = nil

	// 2) Next upgrade attempts v3 and writes prepared sidecar before replacing binary.
	// Simulate failure right before v3 replaces path by writing the exact prepared state
	// via wrapNativeLody? Better: verify wrapNativeLody updates ShimSHA256 to v2 before v3 write.
	putInstallFixture(t, exe, "next-prompt v3", 0755)
	afterNativeLauncherBinaryWrite = func() error { return errors.New("crash after v3 write") }
	if _, err := wrapNativeLody(exe, entry); err == nil {
		t.Fatal("expected simulated crash on v2->v3")
	}
	afterNativeLauncherBinaryWrite = nil
	spec, err := readLodyLauncherSpec(path)
	if err != nil || spec == nil {
		t.Fatalf("read sidecar: %+v, %v", spec, err)
	}
	if spec.ShimSHA256 != sha256Hex([]byte("next-prompt v2")) || spec.PendingShimSHA256 != sha256Hex([]byte("next-prompt v3")) {
		t.Fatalf("prepared sidecar did not capture on-disk v2 hash: %+v", spec)
	}
	// Even if path still held v2 (v3 replace failed), restore must recognize v2 and restore original agent.
	putInstallFixture(t, path, "next-prompt v2", 0755)
	if change, err := restoreLody(path); change != "original restored" || err != nil {
		t.Fatalf("restore after consecutive interrupted upgrades failed: %q, %v", change, err)
	}
	if got := string(mustReadRuntimeFile(t, path)); got != "original agent" || exists(original) {
		t.Fatalf("original agent lost: path=%q origExists=%v", got, exists(original))
	}
}
