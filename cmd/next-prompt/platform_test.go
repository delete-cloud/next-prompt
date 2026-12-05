package main

import (
	"os"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestFormatHookCommand(t *testing.T) {
	for _, tc := range []struct{ goos, host, exe, want string }{
		{"darwin", "claude", "/Applications/next prompt/bin/next-prompt", "'/Applications/next prompt/bin/next-prompt' hook --source claude # next-prompt hook"},
		{"linux", "claude", "/opt/agent's tools/next-prompt", `'/opt/agent'"'"'s tools/next-prompt' hook --source claude # next-prompt hook`},
		{"windows", "claude", `C:\Users\alice\.local\bin\next-prompt.exe`, `C:\Users\alice\.local\bin\next-prompt.exe hook --source claude --marker next-prompt-hook`},
		{"windows", "codex", `C:\Users\alice\go\bin\next-prompt.exe`, `C:\Users\alice\go\bin\next-prompt.exe hook --source codex --marker next-prompt-hook`},
		{"windows", "claude", `C:\Program Files\Next Prompt\next-prompt.exe`, `& 'C:\Program Files\Next Prompt\next-prompt.exe' hook --source claude --marker next-prompt-hook`},
		{"windows", "codex", `C:\Program Files\O'Reilly\next-prompt.exe`, `& 'C:\Program Files\O''Reilly\next-prompt.exe' hook --source codex --marker next-prompt-hook`},
		{"windows", "devin", `C:\Program Files\Next Prompt\next-prompt.exe`, `"C:\Program Files\Next Prompt\next-prompt.exe" hook --source devin --marker next-prompt-hook`},
	} {
		got := formatHookCommand(tc.exe, tc.host, tc.goos)
		if got != tc.want || !ownedHook(got) {
			t.Errorf("%s/%s: generated %q, want owned command %q", tc.goos, tc.host, got, tc.want)
		}
	}
	if code, out := runRuntimeCLI(t, "hook", "--marker", "next-prompt-hook", "--help"); code != 0 {
		t.Fatalf("hook rejected installed marker: exit %d, %s", code, out)
	}
}

func TestLodyPlatform(t *testing.T) {
	for _, tc := range []struct{ goos, goarch, want string }{
		{"windows", "amd64", "win32-x64"},
		{"windows", "arm64", "win32-arm64"},
		{"linux", "arm64", "linux-arm64"},
		{"linux", "amd64", "linux-x64"},
		{"darwin", "arm64", "darwin-arm64"},
		{"darwin", "amd64", "darwin-x64"},
	} {
		if got := lodyPlatform(tc.goos, tc.goarch); got != tc.want {
			t.Errorf("lodyPlatform(%q, %q) = %q, want %q", tc.goos, tc.goarch, got, tc.want)
		}
		if tc.goos == runtime.GOOS && tc.goarch == runtime.GOARCH && claudePlatform() != tc.want {
			t.Errorf("claudePlatform() = %q, want %q", claudePlatform(), tc.want)
		}
	}
}

func TestEventFileLocks(t *testing.T) {
	a := scratchApp(t)
	if err := a.append(record{"sid": "first"}); err != nil {
		t.Fatal(err)
	}
	open := func(flags, mode int) *os.File {
		t.Helper()
		f, err := a.openEvents(flags, mode)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	exclusive := open(os.O_RDWR, lockExclusive)
	defer exclusive.Close()
	readStarted := make(chan struct{})
	read := make(chan error, 1)
	go func() {
		close(readStarted)
		_, err := a.events(0)
		read <- err
	}()
	<-readStarted
	assertBlocked := func(operation string, done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("%s completed while its lock should block: %v", operation, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	await := func(operation string, done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s failed: %v", operation, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not complete", operation)
		}
	}
	assertBlocked("reader behind exclusive lock", read)
	if err := exclusive.Close(); err != nil {
		t.Fatal(err)
	}
	await("released reader", read)

	shared := open(os.O_RDONLY, lockShared)
	defer shared.Close()
	anotherReader := make(chan error, 1)
	go func() {
		_, err := a.events(0)
		anotherReader <- err
	}()
	await("concurrent shared reader", anotherReader)
	writer := make(chan error, 1)
	go func() {
		writer <- a.append(record{"sid": "second"})
	}()
	assertBlocked("writer behind shared lock", writer)
	if err := shared.Close(); err != nil {
		t.Fatal(err)
	}
	await("released writer", writer)

	// Read-and-append operations must still append after reading the log.
	if err := a.accepted("stop", "test", "claude"); err != nil {
		t.Fatal(err)
	}
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	var sids []string
	for _, event := range events {
		sids = append(sids, str(event["sid"]))
	}
	if !slices.Equal(sids, []string{"first", "second", ""}) || events[2]["stop_id"] != "stop" || events[2]["via"] != "test" {
		t.Fatalf("unexpected log contents after concurrent append and accept: %#v", events)
	}
}
