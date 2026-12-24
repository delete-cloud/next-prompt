package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/shim"
	"github.com/delete-cloud/next-prompt/internal/store"
)

var (
	e2eBuildOnce sync.Once
	e2eBuiltBin  string
	e2eBuiltDir  string
	e2eBuildErr  error
)

func isE2EFixtureExecutable() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	base := strings.ToLower(filepath.Base(exe))
	base = strings.TrimSuffix(base, ".exe")
	switch base {
	case "fake-acp-agent", "claude", "devin", "devin.next-prompt-orig", "devin.exe.next-prompt-orig":
		return true
	default:
		return false
	}
}

func TestMain(m *testing.M) {
	if isE2EFixtureExecutable() {
		switch os.Getenv("NP_E2E_HELPER") {
		case "acp-agent":
			os.Exit(runE2EFakeACPAgent())
		case "claude-agent":
			os.Exit(runE2EFakeClaudeAgent())
		}
	}
	// Never invoke the real herdr-app binary from unit tests or CI.
	install.HerdrRunCLI = func(string, []string, time.Duration) install.HerdrCLIResult {
		return install.HerdrCLIResult{Code: -1, Err: exec.ErrNotFound}
	}
	code := m.Run()
	if e2eBuiltDir != "" {
		_ = os.RemoveAll(e2eBuiltDir)
	}
	os.Exit(code)
}

func e2eExpectedLodyPlatform(t *testing.T) string {
	t.Helper()
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "darwin/arm64":
		return "darwin-arm64"
	case "darwin/amd64":
		return "darwin-x64"
	case "linux/amd64":
		return "linux-x64"
	case "linux/arm64":
		return "linux-arm64"
	case "windows/amd64":
		return "win32-x64"
	case "windows/arm64":
		return "win32-arm64"
	default:
		t.Fatalf("unsupported test platform %s/%s", runtime.GOOS, runtime.GOARCH)
		return ""
	}
}

func runE2EFakeACPAgent() int {
	for _, arg := range os.Args[1:] {
		if arg == "--version" {
			fmt.Println("fake-acp-agent 1.0.0")
			return 0
		}
	}
	send := func(msg map[string]any) {
		msg["jsonrpc"] = "2.0"
		data, err := json.Marshal(msg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return
		}
		_, _ = os.Stdout.Write(append(data, '\n'))
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req map[string]any
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		method, _ := req["method"].(string)
		params, _ := req["params"].(map[string]any)
		switch method {
		case "initialize":
			send(map[string]any{
				"id": req["id"],
				"result": map[string]any{
					"protocolVersion":   1,
					"agentCapabilities": map[string]any{},
					"_meta":             map[string]any{"fixturePid": os.Getpid()},
				},
			})
		case "session/new":
			send(map[string]any{
				"id":     req["id"],
				"result": map[string]any{"sessionId": "acp-s1"},
			})
		case "session/prompt":
			sid, _ := params["sessionId"].(string)
			send(map[string]any{
				"method": "session/update",
				"params": map[string]any{
					"sessionId": sid,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "测试已通过，要不要继续？"},
					},
				},
			})
			send(map[string]any{
				"id":     req["id"],
				"result": map[string]any{"stopReason": "end_turn"},
			})
		}
	}
	return 0
}

func runE2EFakeClaudeAgent() int {
	for _, arg := range os.Args[1:] {
		if arg == "--version" {
			fmt.Println("fake-claude 2.1.331")
			return 0
		}
		if arg == "--help" || arg == "-h" {
			fmt.Println("fake-claude " + strings.Join(os.Args[1:], " "))
			return 0
		}
	}
	sid := os.Getenv("FAKE_CLAUDE_SID")
	if sid == "" {
		sid = "claude-s1"
	}
	nativeText := os.Getenv("FAKE_CLAUDE_NATIVE_TEXT")
	if nativeText == "" {
		nativeText = "Claude 原生建议"
	}
	send := func(msg map[string]any) {
		data, err := json.Marshal(msg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return
		}
		_, _ = os.Stdout.Write(append(data, '\n'))
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg["type"] != "user" {
			continue
		}
		uuid, _ := msg["uuid"].(string)
		send(map[string]any{"type": "system", "subtype": "init", "session_id": sid})
		send(map[string]any{
			"type":       "assistant",
			"session_id": sid,
			"message":    map[string]any{"content": []map[string]any{{"type": "text", "text": "改好了，要不要提交？"}}},
		})
		send(map[string]any{
			"type":              "result",
			"subtype":           "success",
			"is_error":          false,
			"session_id":        sid,
			"user_message_uuid": uuid,
			"result":            "改好了，要不要提交？",
		})
		send(map[string]any{
			"type":       "prompt_suggestion",
			"session_id": sid,
			"uuid":       "native-id",
			"suggestion": nativeText,
		})
	}
	return 0
}

func e2eBinary(t *testing.T) string {
	t.Helper()
	if prebuilt := strings.TrimSpace(os.Getenv("NP_TEST_BINARY")); prebuilt != "" {
		abs, err := filepath.Abs(prebuilt)
		if err != nil {
			t.Fatalf("resolve NP_TEST_BINARY %q: %v", prebuilt, err)
		}
		if _, err := os.Stat(abs); err != nil {
			t.Fatalf("stat NP_TEST_BINARY %q: %v", abs, err)
		}
		return abs
	}
	e2eBuildOnce.Do(func() {
		e2eBuiltDir, e2eBuildErr = os.MkdirTemp("", "next-prompt-e2e-bin-*")
		if e2eBuildErr != nil {
			return
		}
		name := "next-prompt"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		e2eBuiltBin = filepath.Join(e2eBuiltDir, name)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-o", e2eBuiltBin, ".")
		cmd.WaitDelay = 5 * time.Second
		e2eConfigureProcessTree(cmd)
		cmd.Cancel = func() error {
			e2eKillProcessTree(cmd)
			return nil
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			e2eBuildErr = fmt.Errorf("go build next-prompt: %w\n%s", err, string(out))
		}
	})
	if e2eBuildErr != nil {
		t.Fatal(e2eBuildErr)
	}
	return e2eBuiltBin
}

type fakeLLM struct {
	server *httptest.Server
	mu     sync.Mutex
	reply  string
	paths  []string
}

func newFakeLLM(t *testing.T, initialReply string) *fakeLLM {
	t.Helper()
	f := &fakeLLM{reply: initialReply}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		text := f.reply
		f.mu.Unlock()
		payload := map[string]any{
			"model":       "stub",
			"content":     []map[string]any{{"type": "text", "text": "<next>" + text + "</next>"}},
			"usage":       map[string]any{"input_tokens": 1, "output_tokens": 1},
			"stop_reason": "end_turn",
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeLLM) setReply(text string) {
	f.mu.Lock()
	f.reply = text
	f.mu.Unlock()
}

func (f *fakeLLM) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.paths)
}

type e2eSandbox struct {
	t      *testing.T
	binary string
	llm    *fakeLLM
	root   string
	home   string
	data   string
	lody   string
	paseo  string
	tmp    string
}

func newE2ESandbox(t *testing.T, initialReply string) *e2eSandbox {
	t.Helper()
	root := t.TempDir()
	s := &e2eSandbox{
		t:      t,
		binary: e2eBinary(t),
		llm:    newFakeLLM(t, initialReply),
		root:   root,
		home:   filepath.Join(root, "home"),
		data:   filepath.Join(root, "data"),
		lody:   filepath.Join(root, "lody"),
		paseo:  filepath.Join(root, "paseo"),
		tmp:    filepath.Join(root, "tmp"),
	}
	for _, dir := range []string{
		s.home, s.data, s.lody, s.paseo, s.tmp,
		filepath.Join(s.home, "AppData", "Local"),
		filepath.Join(s.home, "AppData", "Roaming"),
		filepath.Join(s.home, ".config"),
		filepath.Join(s.home, ".local", "share"),
	} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if !s.waitJobsDrainedQuiet(5 * time.Second) {
			t.Errorf("cleanup: detached worker job files still present before TempDir removal")
		}
		if !s.waitEventsUnlocked(5 * time.Second) {
			t.Errorf("cleanup: events.jsonl lock still held before TempDir removal")
		}
	})
	return s
}

func (s *e2eSandbox) env(extra ...string) []string {
	out := e2eBaseEnv(s.tmp)
	out = append(out,
		"HOME="+s.home,
		"USERPROFILE="+s.home,
		"LOCALAPPDATA="+filepath.Join(s.home, "AppData", "Local"),
		"APPDATA="+filepath.Join(s.home, "AppData", "Roaming"),
		"XDG_CONFIG_HOME="+filepath.Join(s.home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(s.home, ".local", "share"),
		"NEXT_PROMPT_HOME="+s.data,
		"LODY_DATA_DIR="+s.lody,
		"PASEO_HOME="+s.paseo,
		"HERDR_APP_HOME="+filepath.Join(s.home, ".config", "herdr-app"),
		"ALMA_PLUGINS_DIR="+filepath.Join(s.home, ".config", "alma", "plugins"),
		"NEXT_PROMPT_BASE_URL="+s.llm.server.URL,
		"NEXT_PROMPT_TOKEN=test-token",
		"NEXT_PROMPT_MODEL=stub",
	)
	return append(out, extra...)
}

func (s *e2eSandbox) runCommandRaw(timeout time.Duration, stdin string, name string, args []string, extraEnv ...string) (int, string, string) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 3 * time.Second
	e2eConfigureProcessTree(cmd)
	cmd.Cancel = func() error {
		e2eKillProcessTree(cmd)
		return nil
	}
	cmd.Dir = s.data
	cmd.Env = s.env(extraEnv...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		s.t.Fatalf("%s %v timed out: stdout=%q stderr=%q", name, args, stdout.String(), stderr.String())
	}
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			s.t.Fatalf("%s %v failed to start: %v", name, args, err)
		}
		code = exitErr.ExitCode()
	}
	return code, stdout.String(), stderr.String()
}

func (s *e2eSandbox) runCommand(timeout time.Duration, stdin string, name string, args []string, extraEnv ...string) (int, string, string) {
	s.t.Helper()
	code, out, stderr := s.runCommandRaw(timeout, stdin, name, args, extraEnv...)
	return code, strings.TrimSpace(out), strings.TrimSpace(stderr)
}

func (s *e2eSandbox) runNP(stdin string, args ...string) (int, string, string) {
	s.t.Helper()
	return s.runCommand(20*time.Second, stdin, s.binary, args)
}

func (s *e2eSandbox) events(match map[string]any) []store.Record {
	s.t.Helper()
	a := store.App{Home: s.home, Data: s.data}
	f, err := a.OpenEvents(os.O_RDONLY, platform.LockShared)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		s.t.Fatalf("open events.jsonl with shared lock: %v", err)
	}
	raw, readErr := io.ReadAll(f)
	closeErr := f.Close()
	if readErr != nil {
		s.t.Fatalf("read events.jsonl: %v", readErr)
	}
	if closeErr != nil {
		s.t.Fatalf("close events.jsonl: %v", closeErr)
	}
	var out []store.Record
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec store.Record
		if err := json.Unmarshal(line, &rec); err != nil {
			s.t.Fatalf("parse event line %q: %v", string(line), err)
		}
		matched := true
		for k, want := range match {
			if rec[k] != want {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, rec)
		}
	}
	return out
}

func (s *e2eSandbox) waitFor(timeout time.Duration, desc string, cond func() bool) {
	s.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	errLog, _ := os.ReadFile(filepath.Join(s.data, "errors.log"))
	s.t.Fatalf("timed out waiting for %s (errors.log=%q)", desc, string(errLog))
}

func (s *e2eSandbox) jobsEmpty() bool {
	entries, err := os.ReadDir(filepath.Join(s.data, "jobs"))
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			return false
		}
	}
	return true
}

func (s *e2eSandbox) waitJobsDrainedQuiet(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s.jobsEmpty() {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return s.jobsEmpty()
}

func (s *e2eSandbox) waitEventsUnlocked(timeout time.Duration) bool {
	a := store.App{Home: s.home, Data: s.data}
	done := make(chan bool, 1)
	go func() {
		f, err := a.OpenEvents(os.O_RDWR, platform.LockExclusive)
		if os.IsNotExist(err) {
			done <- true
			return
		}
		if err != nil {
			done <- false
			return
		}
		_ = f.Close()
		done <- true
	}()
	select {
	case ok := <-done:
		return ok
	case <-time.After(timeout):
		return false
	}
}

func (s *e2eSandbox) waitJobsDrained() {
	s.t.Helper()
	s.waitFor(10*time.Second, "worker jobs drained", s.jobsEmpty)
	if !s.waitEventsUnlocked(5 * time.Second) {
		s.t.Fatalf("timed out waiting for worker to release events.jsonl lock")
	}
}

func (s *e2eSandbox) requireLastJSON(extraArgs ...string) store.Record {
	s.t.Helper()
	args := append([]string{"last", "--json"}, extraArgs...)
	code, out, stderr := s.runNP("", args...)
	if code != 0 || stderr != "" {
		s.t.Fatalf("expected fresh last suggestion for %v, got code=%d stdout=%q stderr=%q", args, code, out, stderr)
	}
	var rec store.Record
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		s.t.Fatalf("parse last --json %q: %v", out, err)
	}
	return rec
}

func (s *e2eSandbox) assertNoLast(extraArgs ...string) {
	s.t.Helper()
	args := append([]string{"last", "--json"}, extraArgs...)
	code, out, stderr := s.runCommandRaw(20*time.Second, "", s.binary, args)
	if code != 1 || out != "" || stderr != "" {
		s.t.Fatalf("expected cleared last suggestion (exit 1, empty stdout/stderr) for %v, got code=%d stdout=%q stderr=%q",
			args, code, out, stderr)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type managedProc struct {
	t        *testing.T
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	stderr   *syncBuffer
	lines    <-chan store.Record
	readErrs <-chan error
	waitOnce sync.Once
	waitCh   chan error
	waitErr  error
	closed   bool
}

func startManagedProc(t *testing.T, timeout time.Duration, buildCmd func(ctx context.Context) *exec.Cmd) *managedProc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	cmd := buildCmd(ctx)
	cmd.WaitDelay = 3 * time.Second
	e2eConfigureProcessTree(cmd)
	// Terminate the full process tree on context cancellation before killing only the root,
	// so Windows descendants cannot escape taskkill /T.
	cmd.Cancel = func() error {
		e2eKillProcessTree(cmd)
		return nil
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	// Use an explicit os.Pipe rather than cmd.StdoutPipe so cmd.Wait never closes the read
	// end while startJSONLineReader is draining tail frames.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		t.Fatal(err)
	}
	cmd.Stdout = stdoutW
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutW.Close()
		_ = stdoutR.Close()
		cancel()
		t.Fatalf("start %v: %v", cmd.Args, err)
	}
	_ = stdoutW.Close()
	lines, readErrs := startJSONLineReader(stdoutR)
	p := &managedProc{
		t:        t,
		cmd:      cmd,
		cancel:   cancel,
		stdin:    stdin,
		stdout:   stdoutR,
		stderr:   stderr,
		lines:    lines,
		readErrs: readErrs,
		waitCh:   make(chan error, 1),
	}
	go func() {
		p.waitCh <- cmd.Wait()
	}()
	t.Cleanup(func() {
		p.forceCleanup()
	})
	return p
}

func (p *managedProc) writeJSONLine(v any) {
	p.t.Helper()
	data := mustMarshalJSON(p.t, v) + "\n"
	if _, err := io.WriteString(p.stdin, data); err != nil {
		p.t.Fatalf("write stdin %q: %v (stderr=%q)", data, err, p.stderr.String())
	}
}

func (p *managedProc) readNext(timeout time.Duration) store.Record {
	p.t.Helper()
	select {
	case rec, ok := <-p.lines:
		if !ok {
			p.t.Fatalf("unexpected EOF from stdout (stderr=%q)", p.stderr.String())
		}
		return rec
	case err := <-p.readErrs:
		p.t.Fatalf("stdout read error: %v (stderr=%q)", err, p.stderr.String())
	case <-time.After(timeout):
		p.t.Fatalf("timed out waiting for JSON frame (stderr=%q)", p.stderr.String())
	}
	return nil
}

func (p *managedProc) closeAndWait(timeout time.Duration, inspectTail func(store.Record)) {
	p.t.Helper()
	_ = p.stdin.Close()
	deadline := time.After(timeout)
drain:
	for {
		select {
		case rec, ok := <-p.lines:
			if !ok {
				break drain
			}
			if inspectTail != nil {
				inspectTail(rec)
			}
		case err := <-p.readErrs:
			if err != nil {
				p.t.Fatalf("stdout read error during drain: %v (stderr=%q)", err, p.stderr.String())
			}
		case <-deadline:
			p.t.Fatalf("timed out draining stdout after stdin close (stderr=%q)", p.stderr.String())
		}
	}
	select {
	case err := <-p.readErrs:
		if err != nil {
			p.t.Fatalf("stdout scanner error: %v (stderr=%q)", err, p.stderr.String())
		}
	default:
	}
	err := p.waitBounded(timeout)
	_ = p.stdout.Close()
	p.cancel()
	if err != nil {
		p.t.Fatalf("process failed: %v (stderr=%q)", err, p.stderr.String())
	}
}

func (p *managedProc) waitBounded(timeout time.Duration) error {
	var timedOut bool
	p.waitOnce.Do(func() {
		select {
		case p.waitErr = <-p.waitCh:
			p.closed = true
		case <-time.After(timeout):
			timedOut = true
		}
	})
	if timedOut {
		p.forceCleanup()
		return fmt.Errorf("timed out waiting for process exit")
	}
	return p.waitErr
}

func (p *managedProc) forceCleanup() {
	if p.closed {
		_ = p.stdout.Close()
		p.cancel()
		return
	}
	_ = p.stdin.Close()
	e2eKillProcessTree(p.cmd)
	p.cancel()
	_ = p.stdout.Close()
	select {
	case <-p.waitCh:
		p.closed = true
	case <-time.After(5 * time.Second):
	}
}

func copyExecutable(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0755); err != nil {
		t.Fatal(err)
	}
}

func mustMarshalJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func startJSONLineReader(r io.Reader) (<-chan store.Record, <-chan error) {
	lines := make(chan store.Record, 64)
	errs := make(chan error, 1)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			raw := bytes.TrimSpace(scanner.Bytes())
			if len(raw) == 0 {
				continue
			}
			var rec store.Record
			if err := json.Unmarshal(raw, &rec); err != nil {
				errs <- fmt.Errorf("invalid JSON line %q: %w", string(raw), err)
				return
			}
			lines <- rec
		}
		errs <- scanner.Err()
	}()
	return lines, errs
}

func TestBlackBoxE2EHookWorkerAndTurn(t *testing.T) {
	s := newE2ESandbox(t, "一起改掉")
	// Claude hooks respect Claude's native suggestions by default; this flow covers the override path.
	if err := os.WriteFile(filepath.Join(s.data, "config.json"), []byte(`{"native_suggestions":{"claude":"override"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. UserPromptSubmit with leading UTF-8 BOM (real Windows PowerShell 5.1 stdin behavior).
	promptPayload := "\xef\xbb\xbf" + mustMarshalJSON(t, map[string]any{
		"hook_event_name": "UserPromptSubmit",
		"session_id":      "H1",
		"prompt":          "把安装步骤改成 pnpm",
		"cwd":             s.data,
	})
	if code, _, stderr := s.runNP(promptPayload, "hook", "--source", "claude"); code != 0 {
		t.Fatalf("hook UserPromptSubmit exit=%d stderr=%q", code, stderr)
	}
	if got := s.events(map[string]any{"kind": "prompt", "sid": "H1"}); len(got) != 1 {
		t.Fatalf("expected 1 H1 prompt event, got %d: %v", len(got), got)
	}

	// 2. Stop triggers detached background worker -> fake LLM -> prediction + last.
	stopPayload := mustMarshalJSON(t, map[string]any{
		"hook_event_name":        "Stop",
		"session_id":             "H1",
		"cwd":                    s.data,
		"last_assistant_message": "改好了，要不要把 CI 里的 npm ci 也改掉？",
	})
	if code, _, stderr := s.runNP(stopPayload, "hook", "--source", "claude"); code != 0 {
		t.Fatalf("hook Stop exit=%d stderr=%q", code, stderr)
	}
	s.waitJobsDrained()
	s.waitFor(5*time.Second, "H1 background prediction", func() bool {
		return len(s.events(map[string]any{"kind": "prediction", "sid": "H1"})) == 1
	})

	preds := s.events(map[string]any{"kind": "prediction", "sid": "H1"})
	if store.Str(preds[0]["text"]) != "一起改掉" || preds[0]["filter"] != nil {
		t.Fatalf("unexpected H1 prediction: %v", preds[0])
	}
	if s.llm.requestCount() < 1 {
		t.Fatalf("expected fake LLM to receive at least 1 request")
	}
	last := s.requireLastJSON()
	if store.Str(last["text"]) != "一起改掉" {
		t.Fatalf("expected last suggestion '一起改掉', got %v", last)
	}

	// 3. Interrupted Stop records cancelled stop and voids current suggestion without calling LLM.
	beforeCalls := s.llm.requestCount()
	cancelPayload := mustMarshalJSON(t, map[string]any{
		"hook_event_name":        "Stop",
		"session_id":             "H1",
		"cwd":                    s.data,
		"reason":                 "user_interrupt",
		"last_assistant_message": "正在改 CI…",
	})
	if code, _, stderr := s.runNP(cancelPayload, "hook", "--source", "claude"); code != 0 {
		t.Fatalf("hook cancelled Stop exit=%d stderr=%q", code, stderr)
	}
	s.waitJobsDrained()
	stops := s.events(map[string]any{"kind": "stop", "sid": "H1"})
	if len(stops) != 2 || store.Str(stops[1]["outcome"]) != "cancelled" || store.Str(stops[1]["skip"]) != "cancelled" {
		t.Fatalf("expected persisted cancelled stop for H1, got %v", stops)
	}
	s.assertNoLast()
	time.Sleep(300 * time.Millisecond)
	if s.llm.requestCount() != beforeCalls {
		t.Fatalf("cancelled stop should not call LLM (before=%d after=%d)", beforeCalls, s.llm.requestCount())
	}

	// 4. AGY late-prompt Stop -> background prediction -> report succeeds.
	s.llm.setReply("好，继续")
	agyStop := mustMarshalJSON(t, map[string]any{
		"hookEventName":        "Stop",
		"conversationId":       "A1",
		"lastUserInput":        "看下这个目录",
		"lastAssistantMessage": "只有一个 README。",
		"terminationReason":    "NO_TOOL_CALL",
	})
	if code, _, stderr := s.runNP(agyStop, "hook", "--source", "agy"); code != 0 {
		t.Fatalf("hook agy Stop exit=%d stderr=%q", code, stderr)
	}
	s.waitJobsDrained()
	s.waitFor(5*time.Second, "A1 background prediction", func() bool {
		return len(s.events(map[string]any{"kind": "prediction", "sid": "A1"})) == 1
	})
	if got := s.events(map[string]any{"kind": "prompt", "sid": "A1"}); len(got) != 1 || got[0]["late"] != true {
		t.Fatalf("expected late prompt for A1, got %v", got)
	}
	if code, out, stderr := s.runNP("", "report"); code != 0 || out == "" {
		t.Fatalf("report failed: code=%d out=%q stderr=%q", code, out, stderr)
	}

	// 5. Synchronous adapter turn / turn-start (Paseo wire).
	s.llm.setReply("直接发布")
	turnIn := mustMarshalJSON(t, map[string]any{
		"source":    "paseo",
		"sid":       "P1",
		"cwd":       s.data,
		"prompt":    "检查下发布清单",
		"assistant": "全部检查通过了。",
		"outcome":   "completed",
	})
	code, out, stderr := s.runNP(turnIn, "turn")
	if code != 0 {
		t.Fatalf("turn failed: code=%d stdout=%q stderr=%q", code, out, stderr)
	}
	var turnResp store.Record
	if err := json.Unmarshal([]byte(out), &turnResp); err != nil {
		t.Fatalf("parse turn output %q: %v", out, err)
	}
	if store.Str(turnResp["type"]) != "suggestion" || store.Str(turnResp["text"]) != "直接发布" {
		t.Fatalf("unexpected turn response: %v", turnResp)
	}
	if got := s.requireLastJSON("--source", "paseo"); store.Str(got["text"]) != "直接发布" {
		t.Fatalf("expected paseo last suggestion '直接发布', got %v", got)
	}
	turnStartIn := mustMarshalJSON(t, map[string]any{
		"source": "paseo",
		"sid":    "P1",
		"cwd":    s.data,
		"prompt": "直接发布",
	})
	code, out, stderr = s.runNP(turnStartIn, "turn-start")
	if code != 0 {
		t.Fatalf("turn-start failed: code=%d stdout=%q stderr=%q", code, out, stderr)
	}
	var clearResp store.Record
	if err := json.Unmarshal([]byte(out), &clearResp); err != nil || store.Str(clearResp["type"]) != "clear" {
		t.Fatalf("unexpected turn-start output %q (err=%v)", out, err)
	}
	if got := s.events(map[string]any{"kind": "prompt", "sid": "P1"}); len(got) < 1 || store.Str(got[len(got)-1]["prompt"]) != "直接发布" {
		t.Fatalf("expected persisted P1 turn-start prompt event, got %v", got)
	}
	s.assertNoLast("--source", "paseo")
}

func driveACPRoundtrip(t *testing.T, buildCmd func(ctx context.Context) *exec.Cmd, cwd, wantSuggestion string, expectSuggestion bool) {
	t.Helper()
	p := startManagedProc(t, 25*time.Second, buildCmd)

	p.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": 1,
			"clientCapabilities": map[string]any{
				"_meta": map[string]any{
					"lody": map[string]any{
						"promptSuggestions": map[string]any{"version": 1},
					},
				},
			},
		},
	})
	initResp := p.readNext(10 * time.Second)
	if initResp["result"] == nil {
		t.Fatalf("unexpected initialize response: %v (stderr=%q)", initResp, p.stderr.String())
	}

	p.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/new",
		"params":  map[string]any{"cwd": cwd},
	})
	newResp := p.readNext(10 * time.Second)
	if store.Str(store.Object(newResp["result"])["sessionId"]) != "acp-s1" {
		t.Fatalf("unexpected session/new response: %v", newResp)
	}

	p.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": "acp-s1",
			"prompt":    []map[string]any{{"type": "text", "text": "跑一下 Windows 测试"}},
		},
	})

	sawPromptResult := false
	sawSuggestion := false
	inspectFrame := func(rec store.Record) {
		if rec["id"] != nil && store.Object(rec["result"]) != nil && store.Str(store.Object(rec["result"])["stopReason"]) == "end_turn" {
			sawPromptResult = true
		}
		if store.Str(rec["method"]) == shim.ACPSuggestionMethod {
			params := store.Object(rec["params"])
			result := store.Object(params["result"])
			text := store.Str(result["text"])
			if !expectSuggestion {
				t.Fatalf("unexpected ACP suggestion frame in passthrough mode: %v", rec)
			}
			if store.Str(params["sessionId"]) == "acp-s1" && text == wantSuggestion {
				sawSuggestion = true
			} else if text != "" {
				t.Fatalf("unexpected suggestion payload: %v", rec)
			}
		}
	}

	deadline := time.After(15 * time.Second)
	for {
		if !expectSuggestion && sawPromptResult {
			break
		}
		if expectSuggestion && sawPromptResult && sawSuggestion {
			break
		}
		select {
		case rec, ok := <-p.lines:
			if !ok {
				t.Fatalf("stdout closed early: sawPromptResult=%v sawSuggestion=%v stderr=%q", sawPromptResult, sawSuggestion, p.stderr.String())
			}
			inspectFrame(rec)
		case err := <-p.readErrs:
			t.Fatalf("stdout read error: %v (stderr=%q)", err, p.stderr.String())
		case <-deadline:
			t.Fatalf("timed out waiting for ACP completion: sawPromptResult=%v sawSuggestion=%v stderr=%q", sawPromptResult, sawSuggestion, p.stderr.String())
		}
	}

	p.closeAndWait(10*time.Second, inspectFrame)
	if expectSuggestion != sawSuggestion {
		t.Fatalf("suggestion mismatch: expect=%v got=%v", expectSuggestion, sawSuggestion)
	}
}

func TestBlackBoxE2EACPProxy(t *testing.T) {
	s := newE2ESandbox(t, "继续跑部署")
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	agentName := "fake-acp-agent"
	if runtime.GOOS == "windows" {
		agentName += ".exe"
	}
	// Place the fixture agent in a spaced directory to exercise real Windows/Unix quoting.
	fakeAgent := filepath.Join(s.root, "Agent Dir", agentName)
	copyExecutable(t, selfExe, fakeAgent)

	// 1. Active proxy injects ghost-text suggestion notification.
	driveACPRoundtrip(t, func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, s.binary, "np-acp", "--source", "custom-acp", "--", fakeAgent, "--stdio")
		cmd.Dir = s.data
		cmd.Env = s.env("NP_E2E_HELPER=acp-agent")
		return cmd
	}, s.data, "继续跑部署", true)

	preds := s.events(map[string]any{"kind": "prediction", "sid": "acp-s1"})
	if len(preds) != 1 || store.Str(preds[0]["text"]) != "继续跑部署" || store.Str(preds[0]["source"]) != "custom-acp" {
		t.Fatalf("unexpected ACP prediction events: %v", preds)
	}

	// 1b. Materialized runtime launcher (runtime/launchers/np-acp or np-acp.cmd) works end-to-end
	// even when BOTH the data/launcher dir and agent path contain spaces.
	spacedData := filepath.Join(s.root, "Program Data Dir")
	if err := os.MkdirAll(spacedData, 0700); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := s.runCommand(20*time.Second, "", s.binary, []string{"install"}, "NEXT_PROMPT_HOME="+spacedData); code != 0 {
		t.Fatalf("install into spaced data dir failed: code=%d out=%q stderr=%q", code, out, stderr)
	}
	s.llm.setReply("走启动器预测")
	driveACPRoundtrip(t, func(ctx context.Context) *exec.Cmd {
		cmd := e2eLauncherCommand(ctx, spacedData, "launcher-acp", fakeAgent)
		cmd.Dir = spacedData
		cmd.Env = s.env("NEXT_PROMPT_HOME="+spacedData, "NP_E2E_HELPER=acp-agent")
		return cmd
	}, spacedData, "走启动器预测", true)
	spacedSandbox := *s
	spacedSandbox.data = spacedData
	launcherPreds := spacedSandbox.events(map[string]any{"kind": "prediction", "source": "launcher-acp"})
	if len(launcherPreds) != 1 || store.Str(launcherPreds[0]["text"]) != "走启动器预测" {
		t.Fatalf("unexpected runtime launcher prediction events: %v", launcherPreds)
	}

	// 2. When paused (`next-prompt off`), np-acp passes through with no suggestion and no new events.
	if code, _, stderr := s.runNP("", "off"); code != 0 {
		t.Fatalf("next-prompt off failed: code=%d stderr=%q", code, stderr)
	}
	beforeEvents := len(s.events(nil))
	driveACPRoundtrip(t, func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, s.binary, "np-acp", "--source", "custom-acp", "--", fakeAgent, "--stdio")
		cmd.Dir = s.data
		cmd.Env = s.env("NP_E2E_HELPER=acp-agent")
		return cmd
	}, s.data, "", false)
	if afterEvents := len(s.events(nil)); afterEvents != beforeEvents {
		t.Fatalf("paused np-acp should not write events: before=%d after=%d", beforeEvents, afterEvents)
	}
}

func TestBlackBoxE2EClaudeShim(t *testing.T) {
	s := newE2ESandbox(t, "提交并推送")
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// Mirror real Lody managed claude-code layout using independent expected platform naming.
	platform := e2eExpectedLodyPlatform(t)
	claudeName := "claude"
	if runtime.GOOS == "windows" {
		claudeName = "claude.exe"
	}
	runtimeDir := filepath.Join(s.lody, "agent-binaries", "claude-code", "2.1.331", platform)
	fakeClaude := filepath.Join(runtimeDir, claudeName)
	copyExecutable(t, selfExe, fakeClaude)
	meta := mustMarshalJSON(t, map[string]any{
		"schemaVersion":  1,
		"runtimeName":    "claude-code",
		"runtimeVersion": "2.1.331",
		"platformArch":   platform,
		"command":        claudeName,
		"installedAt":    "2026-11-26T07:06:29.918Z",
	})
	if err := os.WriteFile(filepath.Join(runtimeDir, "metadata.json"), []byte(meta), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, ".lody-complete"), []byte("ok\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Passthrough mode (--version without --output-format stream-json).
	code, out, stderr := s.runCommand(15*time.Second, "", s.binary, []string{"claude-shim", "--version"}, "NP_E2E_HELPER=claude-agent")
	if code != 0 || out != "fake-claude 2.1.331" {
		t.Fatalf("claude-shim passthrough failed: code=%d out=%q stderr=%q", code, out, stderr)
	}

	// 2. Active stream-json proxy replaces native prompt_suggestion with our predicted suggestion.
	p := startManagedProc(t, 25*time.Second, func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, s.binary, "claude-shim", "--output-format", "stream-json", "--session-id", "CS1")
		cmd.Dir = s.data
		cmd.Env = s.env("NP_E2E_HELPER=claude-agent", "FAKE_CLAUDE_SID=CS1", "FAKE_CLAUDE_NATIVE_TEXT=Claude 原生建议")
		return cmd
	})

	p.writeJSONLine(map[string]any{
		"type":       "user",
		"session_id": "CS1",
		"uuid":       "u1",
		"message":    map[string]any{"role": "user", "content": "把 Windows 测试补齐"},
	})

	sawResult := false
	sawPredicted := false
	inspectClaudeFrame := func(rec store.Record) {
		switch store.Str(rec["type"]) {
		case "result":
			sawResult = true
		case "prompt_suggestion":
			suggestion := store.Str(rec["suggestion"])
			if suggestion == "Claude 原生建议" {
				t.Fatalf("native Claude suggestion should have been suppressed, got %v", rec)
			}
			if suggestion == "提交并推送" && store.Str(rec["session_id"]) == "CS1" {
				sawPredicted = true
			} else {
				t.Fatalf("unexpected prompt_suggestion frame: %v", rec)
			}
		}
	}

	deadline := time.After(15 * time.Second)
	for !(sawResult && sawPredicted) {
		select {
		case rec, ok := <-p.lines:
			if !ok {
				t.Fatalf("claude-shim stdout closed early: sawResult=%v sawPredicted=%v stderr=%q", sawResult, sawPredicted, p.stderr.String())
			}
			inspectClaudeFrame(rec)
		case err := <-p.readErrs:
			t.Fatalf("claude-shim read error: %v (stderr=%q)", err, p.stderr.String())
		case <-deadline:
			t.Fatalf("timed out waiting for claude-shim suggestion: sawResult=%v sawPredicted=%v stderr=%q", sawResult, sawPredicted, p.stderr.String())
		}
	}

	p.closeAndWait(10*time.Second, inspectClaudeFrame)

	preds := s.events(map[string]any{"kind": "prediction", "sid": "CS1"})
	if len(preds) != 1 || store.Str(preds[0]["text"]) != "提交并推送" {
		t.Fatalf("expected CS1 prediction event, got %v", preds)
	}
	alts := s.events(map[string]any{"kind": "prediction_alt", "sid": "CS1"})
	if len(alts) != 1 || store.Str(alts[0]["text"]) != "Claude 原生建议" || store.Str(alts[0]["model_id"]) != shim.NativeClaudeModel {
		t.Fatalf("expected CS1 native prediction_alt event, got %v", alts)
	}
}

func TestBlackBoxE2ELodyWrappedAgentACP(t *testing.T) {
	s := newE2ESandbox(t, "合并 PR")
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// Mirror real Lody managed devin layout using independent expected platform naming.
	platform := e2eExpectedLodyPlatform(t)
	devinRel := "bin/devin"
	if runtime.GOOS == "windows" {
		devinRel = "bin/devin.exe"
	}
	runtimeDir := filepath.Join(s.lody, "agent-binaries", "devin", "3000.11.3", platform)
	devinPath := filepath.Join(runtimeDir, filepath.FromSlash(devinRel))
	copyExecutable(t, selfExe, devinPath)
	meta := mustMarshalJSON(t, map[string]any{
		"schemaVersion":  1,
		"runtimeName":    "devin",
		"runtimeVersion": "3000.11.3",
		"platformArch":   platform,
		"command":        devinRel,
		"installedAt":    "2026-11-02T18:41:26.477Z",
	})
	if err := os.WriteFile(filepath.Join(runtimeDir, "metadata.json"), []byte(meta), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, ".lody-complete"), []byte("ok\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Install Lody launcher wrapper onto devin(.exe).
	if code, out, stderr := s.runNP("", "install", "--only", "lody"); code != 0 {
		t.Fatalf("install --only lody failed: code=%d out=%q stderr=%q", code, out, stderr)
	}
	if !install.IsLodyWrapped(devinPath) {
		t.Fatalf("expected %s to be wrapped by install --only lody", devinPath)
	}
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(devinPath + install.LodyLauncherSuffix); err != nil {
			t.Fatalf("expected Windows native sidecar JSON: %v", err)
		}
	}

	// 2. Non-ACP invocation (`devin --version`) passes straight through to the original binary.
	code, verOut, stderr := s.runCommand(15*time.Second, "", devinPath, []string{"--version"}, "NP_E2E_HELPER=acp-agent")
	if code != 0 || verOut != "fake-acp-agent 1.0.0" {
		t.Fatalf("wrapped devin --version failed: code=%d out=%q stderr=%q", code, verOut, stderr)
	}
	if len(s.events(nil)) != 0 {
		t.Fatalf("non-ACP devin --version should not record events: %v", s.events(nil))
	}

	// 3. Real ACP invocation (`devin acp`) through the wrapped native launcher injects ghost text.
	driveACPRoundtrip(t, func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, devinPath, "acp")
		cmd.Dir = s.data
		cmd.Env = s.env("NP_E2E_HELPER=acp-agent")
		return cmd
	}, s.data, "合并 PR", true)

	preds := s.events(map[string]any{"kind": "prediction", "sid": "acp-s1"})
	if len(preds) != 1 || store.Str(preds[0]["text"]) != "合并 PR" || store.Str(preds[0]["source"]) != "devin" {
		t.Fatalf("expected devin prediction event from wrapped launcher, got %v", preds)
	}

	// 4. Uninstall restores original devin(.exe) and removes sidecar/backup.
	if code, out, stderr := s.runNP("", "uninstall"); code != 0 {
		t.Fatalf("uninstall failed: code=%d out=%q stderr=%q", code, out, stderr)
	}
	if install.IsLodyWrapped(devinPath) {
		t.Fatalf("expected %s to be unwrapped after uninstall", devinPath)
	}
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(devinPath + install.LodyLauncherSuffix); !os.IsNotExist(err) {
			t.Fatalf("expected sidecar removed after uninstall, stat err=%v", err)
		}
	}
	code, verAfterOut, stderr := s.runCommand(15*time.Second, "", devinPath, []string{"--version"}, "NP_E2E_HELPER=acp-agent")
	if code != 0 || verAfterOut != "fake-acp-agent 1.0.0" {
		t.Fatalf("restored devin --version failed: code=%d out=%q stderr=%q", code, verAfterOut, stderr)
	}
}

func TestBlackBoxE2ESetupCustomAndTurn(t *testing.T) {
	s := newE2ESandbox(t, "")
	const secret = "super-secret-e2e-key"
	var mu sync.Mutex
	var authPaths []string
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+secret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		authPaths = append(authPaths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"id": "fast-chat"}, {"id": "slow-chat"}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "fast-chat",
			"choices": []map[string]any{{
				"message":       map[string]any{"role": "assistant", "content": "<next>已通过自定义网关预测</next>"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 4},
		})
	}))
	t.Cleanup(authSrv.Close)

	noModelEnv := []string{
		"NEXT_PROMPT_BASE_URL=",
		"NEXT_PROMPT_TOKEN=",
		"NEXT_PROMPT_MODEL=",
	}

	// 1. Configure custom OpenAI-compatible gateway using --api-key-stdin with live authenticated probe.
	code, out, stderr := s.runCommand(20*time.Second, secret+"\n", s.binary, []string{
		"setup",
		"--provider", "custom",
		"--protocol", "chat",
		"--base-url", authSrv.URL,
		"--api-key-stdin",
		"--model", "fast-chat:nothink",
	}, noModelEnv...)
	if code != 0 {
		t.Fatalf("setup failed: code=%d out=%q stderr=%q", code, out, stderr)
	}
	if !strings.Contains(out, "Probe OK") || strings.Contains(out, secret) || strings.Contains(stderr, secret) ||
		strings.Contains(out, "已通过自定义网关预测") {
		t.Fatalf("unexpected setup output (must show Probe OK, redact secret, and omit raw probe body): out=%q stderr=%q", out, stderr)
	}

	// 2. status shows model + redacted provider summary without leaking key.
	code, statusOut, stderr := s.runCommand(20*time.Second, "", s.binary, []string{"status"}, noModelEnv...)
	if code != 0 {
		t.Fatalf("status failed: code=%d out=%q stderr=%q", code, statusOut, stderr)
	}
	if !strings.Contains(statusOut, "model: custom:fast-chat:nothink") ||
		!strings.Contains(statusOut, "provider: custom (chat, "+authSrv.URL+", key=config)") ||
		strings.Contains(statusOut, secret) {
		t.Fatalf("unexpected status output: %q", statusOut)
	}

	// 3. turn uses persisted config.json (no NEXT_PROMPT_BASE_URL/TOKEN/MODEL env vars) and authenticates.
	turnIn := mustMarshalJSON(t, map[string]any{
		"source":    "paseo",
		"sid":       "SETUP1",
		"cwd":       s.data,
		"prompt":    "验证自定义 provider",
		"assistant": "已配置好。",
		"outcome":   "completed",
	})
	code, turnOut, stderr := s.runCommand(20*time.Second, turnIn, s.binary, []string{"turn"}, noModelEnv...)
	if code != 0 {
		t.Fatalf("turn after setup failed: code=%d out=%q stderr=%q", code, turnOut, stderr)
	}
	var resp store.Record
	if err := json.Unmarshal([]byte(turnOut), &resp); err != nil {
		t.Fatalf("parse turn output %q: %v", turnOut, err)
	}
	if store.Str(resp["type"]) != "suggestion" || store.Str(resp["text"]) != "已通过自定义网关预测" {
		t.Fatalf("unexpected turn response after setup: %v", resp)
	}

	// 4. models --provider custom still hits the authenticated custom endpoint even when primary is another provider.
	overrideEnv := []string{
		"NEXT_PROMPT_BASE_URL=",
		"NEXT_PROMPT_TOKEN=",
		"NEXT_PROMPT_MODEL=magpie:other-model",
	}
	code, modelsOut, stderr := s.runCommand(20*time.Second, "", s.binary, []string{"models", "--provider", "custom"}, overrideEnv...)
	if code != 0 || !strings.Contains(modelsOut, "fast-chat") {
		t.Fatalf("models --provider custom failed with different primary: code=%d out=%q stderr=%q", code, modelsOut, stderr)
	}

	mu.Lock()
	gotPaths := append([]string(nil), authPaths...)
	mu.Unlock()
	var sawModels, sawChat int
	for _, p := range gotPaths {
		if p == "GET /v1/models" {
			sawModels++
		}
		if p == "POST /v1/chat/completions" {
			sawChat++
		}
	}
	if sawModels != 1 || sawChat != 2 {
		t.Fatalf("expected 1 authenticated GET /v1/models and 2 POST /v1/chat/completions (probe+turn), got %v", gotPaths)
	}
}

func TestBlackBoxE2EMulticallClaudeSymlinkDispatch(t *testing.T) {
	s := newE2ESandbox(t, "")
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	claudeName := "claude"
	if runtime.GOOS == "windows" {
		claudeName = "claude.exe"
	}
	fakeReal := filepath.Join(s.root, claudeName)
	copyExecutable(t, selfExe, fakeReal)

	for _, alias := range []string{"claude-np", "np-claude"} {
		t.Run(alias, func(t *testing.T) {
			targetName := alias
			if runtime.GOOS == "windows" {
				targetName += ".exe"
			}
			entry := filepath.Join(s.root, targetName)
			if runtime.GOOS == "windows" {
				copyExecutable(t, s.binary, entry)
			} else if err := os.Symlink(s.binary, entry); err != nil {
				t.Fatal(err)
			}
			code, out, stderr := s.runCommand(15*time.Second, "", entry, []string{"--version"},
				"NEXT_PROMPT_CLAUDE_REAL="+fakeReal,
				"NP_E2E_HELPER=claude-agent",
			)
			if code != 0 || out != "fake-claude 2.1.331" {
				t.Fatalf("multicall %s failed: code=%d out=%q stderr=%q", targetName, code, out, stderr)
			}
		})
	}
}
