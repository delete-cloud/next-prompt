package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
)

func TestLogErrorCapsGrowth(t *testing.T) {
	a := scratchApp(t)
	logPath := a.Path("errors.log")

	// Under cap: existing lines must stay intact.
	small := "2026-01-01T00:00:00 init \"first\"\n"
	if err := os.WriteFile(logPath, []byte(small), 0600); err != nil {
		t.Fatal(err)
	}
	a.LogError("small-check", errors.New("second"))
	gotSmall, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(gotSmall), small) || !strings.Contains(string(gotSmall), `"second"`) {
		t.Fatalf("small errors.log unexpectedly altered: %q", string(gotSmall))
	}

	// Over 1 MiB: logError must trim to tail (~256 KiB) on a clean line boundary and append the new error.
	var big bytes.Buffer
	lineIdx := 0
	for big.Len() <= (1<<20)+64*1024 {
		fmt.Fprintf(&big, "line-%06d %s\n", lineIdx, strings.Repeat("x", 80))
		lineIdx++
	}
	lastOldLine := fmt.Sprintf("line-%06d ", lineIdx-1)
	if err := os.WriteFile(logPath, big.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	a.LogError("cap-test", errors.New("latest failure"))
	got, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > (256<<10)+1024 {
		t.Fatalf("errors.log size = %d bytes after trim, want <= %d", len(got), (256<<10)+1024)
	}
	text := string(got)
	if !strings.HasPrefix(text, "line-") {
		t.Fatalf("trimmed errors.log did not start on a clean line boundary: %q", text[:min(40, len(text))])
	}
	if strings.Contains(text, "line-000000 ") {
		t.Fatal("trimmed errors.log still contains earliest lines")
	}
	if !strings.Contains(text, lastOldLine) {
		t.Fatalf("trimmed errors.log dropped recent prior line %q", lastOldLine)
	}
	if !strings.Contains(text, `cap-test "latest failure"`) {
		t.Fatalf("trimmed errors.log missing newly logged error")
	}
}

func TestOpenIgnoredLockCreatesDataDir(t *testing.T) {
	a := App{
		Home: t.TempDir(),
		Data: filepath.Join(t.TempDir(), "nested", "data"),
	}
	lock, err := a.openIgnoredLock()
	if err != nil {
		t.Fatalf("openIgnoredLock on uninitialized data dir failed: %v", err)
	}
	defer lock.Close()
	if !platform.Exists(a.Path(".next-prompt-ignored.lock")) {
		t.Fatal("expected .next-prompt-ignored.lock to exist")
	}
}

func TestOpenLogRejectsOAppend(t *testing.T) {
	a := scratchApp(t)
	f, err := a.OpenEvents(os.O_WRONLY|os.O_CREATE|os.O_APPEND, platform.LockExclusive)
	if f != nil {
		_ = f.Close()
	}
	if err == nil {
		t.Fatal("openEvents with O_APPEND succeeded; want fail-fast error")
	}
}

func TestStringOrBool(t *testing.T) {
	if got := StringOr(true, "fallback"); got != "true" {
		t.Fatalf("stringOr(true, fallback) = %q, want %q", got, "true")
	}
	if got := StringOr(false, "fallback"); got != "fallback" {
		t.Fatalf("stringOr(false, fallback) = %q, want %q", got, "fallback")
	}
}

func TestAcquireLockPreservesNamesAndExclusivity(t *testing.T) {
	a := App{
		Home: t.TempDir(),
		Data: filepath.Join(t.TempDir(), "fresh-data"),
	}
	lock1, err := a.AcquireLock(".next-prompt-test.lock")
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan error, 1)
	go func() {
		l2, err := a.AcquireLock(".next-prompt-test.lock")
		if l2 != nil {
			_ = l2.Close()
		}
		acquired <- err
	}()
	select {
	case err := <-acquired:
		t.Fatalf("second acquireLock did not block while first lock was held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := lock1.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("second acquireLock failed after release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second acquireLock did not acquire after release")
	}

	// Verify helper wrappers preserve exact legacy lock filenames.
	for _, tc := range []struct {
		fn   func() (*os.File, error)
		file string
	}{
		{a.openIgnoredLock, ".next-prompt-ignored.lock"},
		{a.LockRuntime, ".next-prompt-runtime.lock"},
		{func() (*os.File, error) { return a.EvaluationLock("judge") }, ".judge.lock"},
		{func() (*os.File, error) { return a.EvaluationLock("replay") }, ".replay.lock"},
	} {
		f, err := tc.fn()
		if err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		_ = f.Close()
		if !platform.Exists(a.Path(tc.file)) {
			t.Fatalf("expected lock file %s to exist", tc.file)
		}
	}
}

func TestWorkerLogCapsGrowth(t *testing.T) {
	a := scratchApp(t)
	logPath := a.Path("worker.log")

	var big bytes.Buffer
	lineIdx := 0
	for big.Len() <= (1<<20)+64*1024 {
		fmt.Fprintf(&big, "worker-%06d %s\n", lineIdx, strings.Repeat("y", 80))
		lineIdx++
	}
	lastOldLine := fmt.Sprintf("worker-%06d ", lineIdx-1)
	if err := os.WriteFile(logPath, big.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	f, err := a.OpenWorkerLog()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, "worker-latest"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > (256<<10)+1024 {
		t.Fatalf("worker.log size = %d bytes after trim, want <= %d", len(got), (256<<10)+1024)
	}
	text := string(got)
	if !strings.HasPrefix(text, "worker-") {
		t.Fatalf("trimmed worker.log did not start on line boundary: %q", text[:min(40, len(text))])
	}
	if strings.Contains(text, "worker-000000 ") {
		t.Fatal("trimmed worker.log still contains earliest lines")
	}
	if !strings.Contains(text, lastOldLine) || !strings.HasSuffix(text, "worker-latest\n") {
		t.Fatalf("trimmed worker.log missing recent or newly appended content")
	}

	// Single oversized line without any newline must still be capped to <= keepBytes.
	noNewline := bytes.Repeat([]byte("Z"), (1<<20)+4096)
	if err := os.WriteFile(logPath, noNewline, 0600); err != nil {
		t.Fatal(err)
	}
	trimLogFile(logPath, logFileMaxBytes, logFileKeepBytes)
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > logFileKeepBytes {
		t.Fatalf("single-line worker.log size = %d after trim, want <= %d", info.Size(), logFileKeepBytes)
	}
}
