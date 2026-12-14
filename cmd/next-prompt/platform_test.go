package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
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

func parseFuncBody(t *testing.T, filename, funcName string) (*token.FileSet, *ast.BlockStmt) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == funcName && fn.Body != nil {
			return fset, fn.Body
		}
	}
	t.Fatalf("%s: function %s not found", filename, funcName)
	return nil, nil
}

func TestCreatePrivateFileExclusiveWindowsGCHardening(t *testing.T) {
	_, body := parseFuncBody(t, "platform_windows.go", "createPrivateFileExclusive")
	var (
		aclPos           token.Pos
		keepUserPos      token.Pos
		toSelfRelPos     token.Pos
		relSDVar         string
		saUsesRelSD      bool
		createFilePos    token.Pos
		keepACLAfterCF   bool
		keepRelSDAfterCF bool
	)
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			if len(node.Rhs) == 1 {
				if call, ok := node.Rhs[0].(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ToSelfRelative" {
						toSelfRelPos = call.Pos()
						if len(node.Lhs) >= 1 {
							if id, ok := node.Lhs[0].(*ast.Ident); ok {
								relSDVar = id.Name
							}
						}
					}
				}
			}
		case *ast.CompositeLit:
			if sel, ok := node.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "SecurityAttributes" {
				for _, elt := range node.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "SecurityDescriptor" {
						if v, ok := kv.Value.(*ast.Ident); ok && relSDVar != "" && v.Name == relSDVar {
							saUsesRelSD = true
						}
					}
				}
			}
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, _ := sel.X.(*ast.Ident)
			switch {
			case pkg != nil && pkg.Name == "windows" && sel.Sel.Name == "ACLFromEntries":
				aclPos = node.Pos()
			case pkg != nil && pkg.Name == "windows" && sel.Sel.Name == "CreateFile":
				createFilePos = node.Pos()
			case pkg != nil && pkg.Name == "runtime" && sel.Sel.Name == "KeepAlive" && len(node.Args) == 1:
				arg, _ := node.Args[0].(*ast.Ident)
				if arg == nil {
					return true
				}
				switch arg.Name {
				case "user":
					if aclPos.IsValid() && node.Pos() > aclPos {
						keepUserPos = node.Pos()
					}
				case "acl":
					if createFilePos.IsValid() && node.Pos() > createFilePos {
						keepACLAfterCF = true
					}
				default:
					if relSDVar != "" && arg.Name == relSDVar && createFilePos.IsValid() && node.Pos() > createFilePos {
						keepRelSDAfterCF = true
					}
				}
			}
		}
		return true
	})

	if !keepUserPos.IsValid() {
		t.Error("createPrivateFileExclusive must call runtime.KeepAlive(user) after windows.ACLFromEntries")
	}
	if !toSelfRelPos.IsValid() || !saUsesRelSD {
		t.Errorf("createPrivateFileExclusive must convert SD via ToSelfRelative() and pass it in SecurityAttributes (toSelfRel=%v, relSDVar=%q, saUsesRelSD=%v)", toSelfRelPos.IsValid(), relSDVar, saUsesRelSD)
	}
	if !keepACLAfterCF {
		t.Error("createPrivateFileExclusive must call runtime.KeepAlive(acl) after windows.CreateFile")
	}
	if !keepRelSDAfterCF {
		t.Error("createPrivateFileExclusive must call runtime.KeepAlive(relSD) after windows.CreateFile")
	}
}

func TestOutputLinuxAndWindowsPasteHardening(t *testing.T) {
	t.Run("linux paste avoids os.Stderr inheritance and records accepted", func(t *testing.T) {
		_, body := parseFuncBody(t, "output_linux.go", "paste")
		var assignsOSSterr, callsAcceptedPaste bool
		ast.Inspect(body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range node.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Stderr" && i < len(node.Rhs) {
						if rhs, ok := node.Rhs[i].(*ast.SelectorExpr); ok {
							if pkg, ok := rhs.X.(*ast.Ident); ok && pkg.Name == "os" && rhs.Sel.Name == "Stderr" {
								assignsOSSterr = true
							}
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "accepted" && len(node.Args) == 3 {
					if lit, ok := node.Args[1].(*ast.BasicLit); ok && lit.Value == `"paste"` {
						callsAcceptedPaste = true
					}
				}
			}
			return true
		})
		if assignsOSSterr {
			t.Error("output_linux.go paste must not assign os.Stderr directly to cmd.Stderr (forked clipboard daemon FD leak)")
		}
		if !callsAcceptedPaste {
			t.Error("output_linux.go paste must call a.accepted(..., \"paste\", \"\") after clipboard copy succeeds")
		}
	})

	t.Run("windows paste hides child window and records accepted", func(t *testing.T) {
		_, body := parseFuncBody(t, "output_windows.go", "paste")
		var callsHideWindow, callsAcceptedPaste bool
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "hideChildWindow" {
				callsHideWindow = true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "accepted" && len(call.Args) == 3 {
				if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Value == `"paste"` {
					callsAcceptedPaste = true
				}
			}
			return true
		})
		if !callsHideWindow {
			t.Error("output_windows.go paste must call hideChildWindow(cmd)")
		}
		if !callsAcceptedPaste {
			t.Error("output_windows.go paste must call a.accepted(..., \"paste\", \"\") after clipboard copy succeeds")
		}
	})
}

func TestLogErrorCapsGrowth(t *testing.T) {
	a := scratchApp(t)
	logPath := a.path("errors.log")

	// Under cap: existing lines must stay intact.
	small := "2026-01-01T00:00:00 init \"first\"\n"
	if err := os.WriteFile(logPath, []byte(small), 0600); err != nil {
		t.Fatal(err)
	}
	a.logError("small-check", errors.New("second"))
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

	a.logError("cap-test", errors.New("latest failure"))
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
	a := app{
		home: t.TempDir(),
		data: filepath.Join(t.TempDir(), "nested", "data"),
	}
	lock, err := a.openIgnoredLock()
	if err != nil {
		t.Fatalf("openIgnoredLock on uninitialized data dir failed: %v", err)
	}
	defer lock.Close()
	if !exists(a.path(".next-prompt-ignored.lock")) {
		t.Fatal("expected .next-prompt-ignored.lock to exist")
	}
}

func TestOpenLogRejectsOAppend(t *testing.T) {
	a := scratchApp(t)
	f, err := a.openEvents(os.O_WRONLY|os.O_CREATE|os.O_APPEND, lockExclusive)
	if f != nil {
		_ = f.Close()
	}
	if err == nil {
		t.Fatal("openEvents with O_APPEND succeeded; want fail-fast error")
	}
}

func TestStringOrBool(t *testing.T) {
	if got := stringOr(true, "fallback"); got != "true" {
		t.Fatalf("stringOr(true, fallback) = %q, want %q", got, "true")
	}
	if got := stringOr(false, "fallback"); got != "fallback" {
		t.Fatalf("stringOr(false, fallback) = %q, want %q", got, "fallback")
	}
}

func TestStripWindowsExeExtAndBaseCommandName(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"npx.cmd", "npx"},
		{"NPX.CMD", "NPX"},
		{"uvx.exe", "uvx"},
		{"UVX.EXE", "UVX"},
		{"tool.bat", "tool"},
		{"tool.com", "tool"},
		{"agent.py", "agent.py"},
		{"agent.sh", "agent.sh"},
		{"agent", "agent"},
		{".exe", ".exe"},
		{"", ""},
	} {
		if got := stripWindowsExeExt(tc.in); got != tc.want {
			t.Errorf("stripWindowsExeExt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, tc := range []struct {
		in, want string
	}{
		{"/usr/local/bin/npx", "npx"},
		{`C:\Program Files\nodejs\npx.cmd`, "npx"},
		{`C:\Users\dev\UVX.EXE`, "UVX"},
		{`C:\tools\my-agent.bat\`, "my-agent"},
		{"/opt/agents/my-agent/", "my-agent"},
		{"goose", "goose"},
		{"/", ""},
		{"", ""},
	} {
		if got := baseCommandName(tc.in); got != tc.want {
			t.Errorf("baseCommandName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSamePathAndSameResolvedPath(t *testing.T) {
	if !samePathForOS(`C:\Users\Alice\Plugin`, `c:\users\alice\plugin`, "windows") {
		t.Fatal("samePathForOS on windows must be case-insensitive")
	}
	if samePathForOS(`/Users/Alice/Plugin`, `/users/alice/plugin`, "linux") {
		t.Fatal("samePathForOS on linux must be case-sensitive")
	}

	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0700); err != nil {
		t.Fatal(err)
	}
	if !sameResolvedPath(realDir, filepath.Join(realDir, ".", "sub", "..")) {
		t.Fatal("sameResolvedPath did not match equivalent cleaned paths")
	}
	if runtime.GOOS != "windows" {
		linkDir := filepath.Join(root, "link")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		if !sameResolvedPath(realDir, linkDir) {
			t.Fatal("sameResolvedPath did not match symlink to target")
		}
	}
	if sameResolvedPath(realDir, filepath.Join(root, "missing")) {
		t.Fatal("sameResolvedPath matched distinct missing path")
	}
}

func TestStagedFileAndMutateConfigUsePrivateTempFile(t *testing.T) {
	orig := createPrivateTempFileFn
	var privateCalls int
	createPrivateTempFileFn = func(dir, prefix string) (*os.File, error) {
		privateCalls++
		return orig(dir, prefix)
	}
	t.Cleanup(func() { createPrivateTempFileFn = orig })

	a := scratchApp(t)
	privatePath := a.path("secret.json")
	if err := atomicFile(privatePath, []byte(`{"ok":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if privateCalls != 1 {
		t.Fatalf("atomicFile(0600) private temp calls = %d, want 1", privateCalls)
	}

	if err := a.updateConfig("model", "magpie:test"); err != nil {
		t.Fatal(err)
	}
	if privateCalls != 2 {
		t.Fatalf("mutateConfig private temp calls = %d, want 2", privateCalls)
	}
	cfg, err := a.loadConfig()
	if err != nil || string(cfg["model"]) != `"magpie:test"` {
		t.Fatalf("loadConfig after mutateConfig = (%v, %v), want model=magpie:test", cfg, err)
	}

	publicPath := a.path("public.txt")
	if err := atomicFile(publicPath, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if privateCalls != 2 {
		t.Fatalf("atomicFile(0644) unexpectedly used private temp helper (calls=%d, want 2)", privateCalls)
	}
}

func TestAcquireLockPreservesNamesAndExclusivity(t *testing.T) {
	a := app{
		home: t.TempDir(),
		data: filepath.Join(t.TempDir(), "fresh-data"),
	}
	lock1, err := a.acquireLock(".next-prompt-test.lock")
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan error, 1)
	go func() {
		l2, err := a.acquireLock(".next-prompt-test.lock")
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
		{a.lockRuntime, ".next-prompt-runtime.lock"},
		{func() (*os.File, error) { return a.evaluationLock("judge") }, ".judge.lock"},
		{func() (*os.File, error) { return a.evaluationLock("replay") }, ".replay.lock"},
	} {
		f, err := tc.fn()
		if err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		_ = f.Close()
		if !exists(a.path(tc.file)) {
			t.Fatalf("expected lock file %s to exist", tc.file)
		}
	}
}

func TestWorkerLogCapsGrowth(t *testing.T) {
	a := scratchApp(t)
	logPath := a.path("worker.log")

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

	f, err := a.openWorkerLog()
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

func TestContextHideChildWindowCalls(t *testing.T) {
	for _, tc := range []struct {
		fn        string
		wantCalls int
	}{
		{"gitState", 1},
		{"recallHistory", 2},
	} {
		_, body := parseFuncBody(t, "context.go", tc.fn)
		calls := 0
		ast.Inspect(body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "hideChildWindow" {
					calls++
				}
			}
			return true
		})
		if calls != tc.wantCalls {
			t.Errorf("context.go %s calls hideChildWindow %d time(s), want %d", tc.fn, calls, tc.wantCalls)
		}
	}
}
