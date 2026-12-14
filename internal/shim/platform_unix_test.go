//go:build unix

package shim

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestStdioProxyExitsBoundedlyOnHostDisconnect(t *testing.T) {
	// Spawn a child that emits two lines (so the second hits EPIPE after the host closes
	// stdout) and then sleeps while ignoring stdin EOF.
	script := filepath.Join(t.TempDir(), "stub-agent.sh")
	body := "#!/bin/sh\necho first\nsleep 0.05\necho second\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	var calls int
	start := time.Now()
	code := runStdioProxy("test-proxy", []string{"/bin/sh", script}, func([]byte) {}, func(line []byte) error {
		calls++
		if calls >= 2 {
			return syscall.EPIPE
		}
		return nil
	}, func() {}, func() {})
	elapsed := time.Since(start)
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("proxy hung on host disconnect: took %s (code=%d)", elapsed, code)
	}
	if code == 0 {
		t.Fatalf("expected non-zero exit code on broken host pipe, got 0")
	}
}

// A child that ignores SIGTERM is killed after the grace periods, so teardown stays bounded.
func TestStdioProxyKillsChildIgnoringSIGTERM(t *testing.T) {
	script := filepath.Join(t.TempDir(), "stubborn-agent.sh")
	body := "#!/bin/sh\ntrap '' TERM\necho first\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	code := runStdioProxy("test-proxy", []string{"/bin/sh", script}, func([]byte) {}, func([]byte) error {
		return syscall.EPIPE
	}, func() {}, func() {})
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("teardown took %s", elapsed)
	}
	if code != 128+int(syscall.SIGPIPE) {
		t.Fatalf("exit code = %d, want %d", code, 128+int(syscall.SIGPIPE))
	}
}

func TestStdioProxyExitsBoundedlyWhenGrandchildInheritsStdout(t *testing.T) {
	t.Run("grandchild_holding_stdout_does_not_hang_proxy", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "sleeper.pid")
		script := filepath.Join(dir, "fork-sleeper.sh")
		body := fmt.Sprintf("#!/bin/sh\necho before-exit\nsleep 30 </dev/null 2>/dev/null &\necho $! > %q\necho final-line\nexit 7\n", pidFile)
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			raw, err := os.ReadFile(pidFile)
			if err != nil {
				return
			}
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})

		var outMu sync.Mutex
		var outBuf bytes.Buffer
		done := make(chan int, 1)
		start := time.Now()
		go func() {
			done <- runStdioProxyWithAbort("test-proxy", []string{"/bin/sh", script}, func([]byte) {}, func(line []byte) error {
				outMu.Lock()
				outBuf.Write(line)
				outMu.Unlock()
				return nil
			}, func() {}, func() {}, nil)
		}()

		select {
		case code := <-done:
			elapsed := time.Since(start)
			if elapsed > 1500*time.Millisecond {
				t.Fatalf("proxy waited too long on grandchild holding stdout: %s (code=%d)", elapsed, code)
			}
			if code != 7 {
				t.Fatalf("exit code = %d, want 7", code)
			}
			// Reading outBuf directly after runStdioProxyWithAbort returns also checks under -race
			// that the stdout pump goroutine fully exited before return.
			got := outBuf.String()
			if !strings.Contains(got, "before-exit\n") || !strings.Contains(got, "final-line\n") {
				t.Fatalf("buffered child output lost during bounded drain: %q", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("runStdioProxyWithAbort hung indefinitely while grandchild inherited stdout")
		}
	})

	t.Run("normal_fast_exit_loses_zero_bytes_and_preserves_exit_code", func(t *testing.T) {
		for _, wantCode := range []int{0, 42} {
			t.Run(fmt.Sprintf("exit_%d", wantCode), func(t *testing.T) {
				script := filepath.Join(t.TempDir(), "burst.sh")
				body := fmt.Sprintf("#!/bin/sh\ni=1\nwhile [ $i -le 200 ]; do\n  echo \"line-$i\"\n  i=$((i + 1))\ndone\nexit %d\n", wantCode)
				if err := os.WriteFile(script, []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
				var got bytes.Buffer
				code := runStdioProxyWithAbort("test-proxy", []string{"/bin/sh", script}, func([]byte) {}, func(line []byte) error {
					got.Write(line)
					return nil
				}, func() {}, func() {}, nil)
				if code != wantCode {
					t.Fatalf("exit code = %d, want %d", code, wantCode)
				}
				lines := strings.Split(strings.TrimSuffix(got.String(), "\n"), "\n")
				if len(lines) != 200 || lines[0] != "line-1" || lines[199] != "line-200" {
					t.Fatalf("expected 200 intact lines (line-1..line-200), got %d lines (first=%q last=%q)", len(lines), lines[0], lines[len(lines)-1])
				}
			})
		}
	})
}

func TestACPManagedVersionRunnerAndOriginal(t *testing.T) {
	root := t.TempDir()
	put := func(name, contents string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	old := put("v9/agent.mjs", "older", 0700)
	put("v10/agent.mjs", "# next-prompt: launcher for Lody's agent", 0700)
	original := put("v10/agent.next-prompt-orig.mjs", "original", 0600)
	put("v30/agent.mjs", "# next-prompt: launcher with missing original", 0700)
	put("v40/agent.next-prompt.tmp.mjs", "incomplete", 0700)
	spec := filepath.Join(root, "v*/agent*.mjs")
	if got := resolveManagedACP(spec, false, nil); got != original {
		t.Fatalf("runner resolved %q, want %q", got, original)
	}
	if got := resolveManagedACP(spec, true, nil); got != old {
		t.Fatalf("executable resolved %q, want %q", got, old)
	}
	if got := resolveManagedACP(old+string(os.PathListSeparator)+spec, false, nil); got != old {
		t.Fatalf("earlier spec entry was ignored: %q", got)
	}
}

func TestACPCustomLookupIgnoresOwnAliasesAndReturns126(t *testing.T) {
	root := t.TempDir()
	self := filepath.Join(root, "self")
	if err := os.WriteFile(self, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"first", "second", "third"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "first", "agent")
	if err := os.Link(self, alias); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(root, "second", "agent")
	if err := os.WriteFile(launcher, []byte("# next-prompt: launcher"), 0700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "third", "agent")
	if err := os.WriteFile(real, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(root, "first")+string(os.PathListSeparator)+
		filepath.Join(root, "second")+string(os.PathListSeparator)+filepath.Join(root, "third"))
	if path, status := findCustomACP("agent", info); path != real || status != 126 {
		t.Fatalf("non-executable lookup = %q, %d", path, status)
	}
	if err := os.Chmod(real, 0700); err != nil {
		t.Fatal(err)
	}
	if path, status := findCustomACP("agent", info); path != real || status != 0 {
		t.Fatalf("filtered lookup = %q, %d", path, status)
	}
	if _, status := findCustomACP(alias, info); status != 127 {
		t.Fatalf("explicit alias got status %d", status)
	}
}
