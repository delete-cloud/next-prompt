package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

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

func TestAudit04_EmptyOnlyFlagRejectedBeforeMutation(t *testing.T) {
	a := runtimeCLIApp(t)
	codex := filepath.Join(a.home, ".codex", "hooks.json")
	putInstallFixture(t, codex, `{"hooks":{}}`, 0600)
	if code, out := runRuntimeCLI(t, "install", "--only", "codex,runtime"); code != 0 {
		t.Fatalf("setup install failed (%d):\n%s", code, out)
	}
	beforeCodex := string(mustReadRuntimeFile(t, codex))
	if !hasOwnedHook(codex) {
		t.Fatalf("expected codex hook installed: %s", beforeCodex)
	}

	for _, args := range [][]string{
		{"uninstall", "--only", ""},
		{"uninstall", "--only", " , "},
		{"uninstall", "--only="},
		{"install", "--only", ""},
		{"install", "--only", "   "},
	} {
		code, out := runRuntimeCLI(t, args...)
		if code == 0 {
			t.Fatalf("command %v unexpectedly succeeded:\n%s", args, out)
		}
		if !strings.Contains(out, "--only") {
			t.Fatalf("command %v error did not mention --only:\n%s", args, out)
		}
		if got := string(mustReadRuntimeFile(t, codex)); got != beforeCodex {
			t.Fatalf("command %v mutated codex hooks:\ngot=%s\nwant=%s", args, got, beforeCodex)
		}
		if _, err := os.Stat(a.path("runtime")); err != nil {
			t.Fatalf("command %v removed runtime directory: %v", args, err)
		}
	}
}

func TestAudit05_OwnedHookDoesNotStripForeignScripts(t *testing.T) {
	foreign := []string{
		"python3 /tools/check_next_prompt.py",
		"python3 /tools/my_np_shadow.py --verify",
		"python3 /tools/check.py /project/next_prompt.py",
		"python3 /tools/check.py /project/next_prompt.py hook",
		"echo next_prompt.py hook",
		"/usr/local/bin/other-tool --flag next-prompt-hook-extra",
		"echo next-prompt hookish",
		"python3 /tools/next_prompt.py_backup.sh",
	}
	for _, cmd := range foreign {
		if ownedHook(cmd) {
			t.Errorf("ownedHook(%q) = true, want false", cmd)
		}
	}
	owned := []string{
		"python next_prompt.py hook",
		`python3 -I "/opt/my dir/next_prompt.py" hook --source codex`,
		`python3 /Users/me/np_shadow.py hook`,
		`C:\tools\next_prompt.py hook --source claude`,
		formatHookCommand("/usr/local/bin/next-prompt", "codex", "darwin"),
		formatHookCommand(`C:\Program Files\next-prompt.exe`, "codex", "windows"),
	}
	for _, cmd := range owned {
		if !ownedHook(cmd) {
			t.Errorf("ownedHook(%q) = false, want true", cmd)
		}
	}

	a := runtimeCLIApp(t)
	codex := filepath.Join(a.home, ".codex", "hooks.json")
	content := `{"hooks":{"Stop":[{"hooks":[{"command":"python3 /tools/check_next_prompt.py"}]}]}}` + "\n"
	putInstallFixture(t, codex, content, 0600)
	if hasOwnedHook(codex) {
		t.Fatal("hasOwnedHook returned true for foreign check_next_prompt.py hook")
	}
	if code, out := runRuntimeCLI(t, "uninstall", "--only", "codex"); code != 0 {
		t.Fatalf("uninstall failed (%d):\n%s", code, out)
	}
	if got := string(mustReadRuntimeFile(t, codex)); !strings.Contains(got, "check_next_prompt.py") {
		t.Fatalf("uninstall stripped unrelated hook: %s", got)
	}
}

func TestAudit06_ReinstallPreservesUserModifiedAndUnmanagedRuntimeFiles(t *testing.T) {
	a := runtimeCLIApp(t)
	paseo := a.paseoConfigPath()
	putInstallFixture(t, paseo, `{"pluginsEnabled":true,"plugins":{}}`, 0600)
	if code, out := runRuntimeCLI(t, "install", "--only", "paseo"); code != 0 {
		t.Fatalf("initial install failed (%d):\n%s", code, out)
	}
	patchPath := a.path("runtime/t3-adapter/patch.mjs")
	const userEdit = "// local user edit must survive reinstall\n"
	putInstallFixture(t, patchPath, userEdit, 0644)

	code, out := runRuntimeCLI(t, "install", "--only", "paseo")
	if code == 0 {
		t.Fatalf("reinstall overwrote user-modified runtime file without error:\n%s", out)
	}
	if got := string(mustReadRuntimeFile(t, patchPath)); got != userEdit {
		t.Fatalf("user-modified patch.mjs was overwritten: got %q", got)
	}

	// Pre-existing unmanaged file under runtime/ without a manifest must also be preserved.
	a2 := runtimeCLIApp(t)
	preexisting := a2.path("runtime/t3-adapter/patch.mjs")
	putInstallFixture(t, preexisting, userEdit, 0644)
	if code, out := runRuntimeCLI(t, "install", "--only", "runtime"); code == 0 {
		t.Fatalf("install overwrote pre-existing unmanaged runtime file:\n%s", out)
	}
	if got := string(mustReadRuntimeFile(t, preexisting)); got != userEdit {
		t.Fatalf("pre-existing unmanaged runtime file was overwritten: got %q", got)
	}
}

func TestAudit02_PauseStopsRunningProxiesAndWorker(t *testing.T) {
	t.Run("acp_proxy", func(t *testing.T) {
		f := newACPWireFixture(t, "一起改掉")
		s := f.proxy
		if connectACP(t, s, true, true) != nil {
			t.Fatal("native agent initialize should pass through")
		}
		// Force override first so proxy would normally replace native suggestions.
		writePolicyConfig(t, f.app, `{"native_suggestions":{"devin":"override"}}`)
		if err := f.app.toggle("disabled", true); err != nil {
			t.Fatal(err)
		}
		// Under pause, native suggestion frames must NOT be dropped.
		nativeFrame := testACPLine(t, record{"jsonrpc": "2.0", "method": acpSuggestionMethod, "params": record{
			"sessionId": "s1", "result": record{"type": "completed", "text": "原生"},
		}})
		if _, drop := s.fromAgent(nativeFrame); drop {
			t.Fatal("paused ACP proxy dropped agent native suggestion")
		}
		sendACPPrompt(t, s, 2, "s1", "跑测试")
		updateACP(t, s, "s1", "agent_message_chunk", "测试过了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if len(f.model) != 0 {
			t.Fatalf("paused ACP proxy called model %d time(s)", len(f.model))
		}
		if events := f.events(t); len(events) != 0 {
			t.Fatalf("paused ACP proxy wrote events: %+v", events)
		}
	})

	t.Run("claude_shim", func(t *testing.T) {
		f := newClaudeFixture(t)
		model := newPolicyModel(t, "一起改掉", false)
		if err := f.app.toggle("disabled", true); err != nil {
			t.Fatal(err)
		}
		f.turn(t, "u1")
		f.native(t)
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议" {
			t.Fatalf("paused claude shim stdout suggestions = %v, want [原生建议]", got)
		}
		if model.calls.Load() != 0 {
			t.Fatalf("paused claude shim called model %d time(s)", model.calls.Load())
		}
		if events, _ := f.app.events(0); len(events) != 0 {
			t.Fatalf("paused claude shim wrote events: %+v", events)
		}
	})

	t.Run("hook_worker", func(t *testing.T) {
		a := scratchApp(t)
		model := newPolicyModel(t, "一起改掉", false)
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.toggle("disabled", true); err != nil {
			t.Fatal(err)
		}
		jobData, err := json.Marshal(job{
			Stop: record{
				"v": 1, "kind": "stop", "stop_id": "st-paused", "sid": "s1",
				"source": "codex", "ts": timestamp(time.Now()), "assistant": "测试过了。",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		jobPath := filepath.Join(a.path("jobs"), "paused.json")
		if err := os.WriteFile(jobPath, jobData, 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.runJob(jobPath); err != nil {
			t.Fatalf("runJob under pause returned err = %v", err)
		}
		if model.calls.Load() != 0 {
			t.Fatalf("paused worker called model %d time(s)", model.calls.Load())
		}
		if events, _ := a.events(0); len(events) != 0 {
			t.Fatalf("paused worker wrote events: %+v", events)
		}
		if exists(jobPath) {
			t.Fatal("paused worker did not clean up job file")
		}
	})
}

func TestAudit09_ACPAgentNativeRespectedWhenClientLacksCapability(t *testing.T) {
	f := newACPWireFixture(t, "提交吧")
	s := f.proxy
	// Client does NOT advertise Lody suggestion capability, while agent DOES advertise its own.
	if connectACP(t, s, false, true) != nil {
		t.Fatal("initialize result must pass through unchanged")
	}
	sendACPPrompt(t, s, 2, "quiet-native", "跑测试")
	updateACP(t, s, "quiet-native", "agent_message_chunk", "测试全过。", nil)
	responseACP(t, s, 2, "end_turn")
	s.drain()
	if len(f.model) != 0 {
		t.Fatalf("expected 0 model calls for native agent with non-supporting client, got %d", len(f.model))
	}
	if events := f.events(t); len(events) != 0 {
		t.Fatalf("expected 0 events for respected native agent, got %+v", events)
	}
}

func TestAudit10_SwitchToRespectSkipsFallbackModel(t *testing.T) {
	a := scratchApp(t)
	var primaryCalls, fallbackCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch str(req["model"]) {
		case "primary-model":
			primaryCalls.Add(1)
			// Simulate user switching policy to respect while primary request is in flight.
			writePolicyConfig(t, a, `{"native_suggestions":{"claude":"respect"}}`)
			http.Error(w, "upstream failure", http.StatusBadGateway)
		case "fallback-model":
			fallbackCalls.Add(1)
			fmt.Fprint(w, `{"model":"fallback-model","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		default:
			http.Error(w, "unknown model", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	t.Setenv("NEXT_PROMPT_MODEL", "")
	t.Setenv("NP_SHADOW_MODEL", "")
	cfg := configuration{}
	cfg["model"] = json.RawMessage(`["custom:primary-model","custom:fallback-model"]`)
	cfg["providers"] = json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}`, srv.URL))

	stop := record{
		"v": 1, "kind": "stop", "stop_id": "st-fb", "sid": "s-fb",
		"source": "claude", "ts": timestamp(time.Now()), "assistant": "修好了。",
	}
	var pc policyCache
	aborted := predictionAbort(nativeOverride, func() nativePolicy {
		p, _ := resolveNativePolicy(pc.config(a), entryClaudeShim, "claude", nil)
		return p
	})
	err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryUI, nil, aborted)
	if !errors.Is(err, errPolicySuppressed) {
		t.Fatalf("suggest err = %v, want errPolicySuppressed", err)
	}
	if primaryCalls.Load() != 1 {
		t.Fatalf("primary calls = %d, want 1", primaryCalls.Load())
	}
	if fallbackCalls.Load() != 0 {
		t.Fatalf("fallback model was called %d time(s) after policy switched to respect", fallbackCalls.Load())
	}
	if events, _ := a.events(0); len(events) != 0 {
		t.Fatalf("expected no prediction logged after abort, got %+v", events)
	}
}

func TestAudit11_OversizedTurnInvalidatesPriorPrediction(t *testing.T) {
	t.Run("acp", func(t *testing.T) {
		a := scratchApp(t)
		model := newPolicyModel(t, "上一轮建议", true)
		var wire bytes.Buffer
		s := newACPProxy(a, "devin", &wire)
		t.Cleanup(s.drain)

		if connectACP(t, s, true, false) == nil {
			t.Fatal("handshake failed")
		}
		sendACPPrompt(t, s, 2, "big-sess", "第一轮")
		updateACP(t, s, "big-sess", "agent_message_chunk", "第一轮好了。", nil)
		responseACP(t, s, 2, "end_turn")
		model.waitEntered(t)

		// Turn 2 arrives with an oversized >2MB payload (e.g. embedded base64 image).
		oversized := []byte(`{"id":3,"method":"session/prompt","params":{"prompt":[{"type":"image","data":"` +
			strings.Repeat("A", acpMaxInspectBytes) + `"}],"sessionId":"big-sess"}}` + "\n")
		s.fromHost(oversized)

		close(model.release)
		awaitACP(t, "stale prediction logged", func() bool {
			events, _ := a.events(0)
			return len(recordsOfKind(events, "prediction")) == 1
		})

		s.outMu.Lock()
		rawOut := wire.String()
		s.outMu.Unlock()
		if strings.Contains(rawOut, "上一轮建议") {
			t.Fatalf("stale suggestion from turn 1 leaked after oversized turn 2: %s", rawOut)
		}
		events, _ := a.events(0)
		preds := recordsOfKind(events, "prediction")
		if len(preds) != 1 || str(preds[0]["filter"]) != "stale" {
			t.Fatalf("expected prediction marked stale, got %+v", preds)
		}
	})

	t.Run("claude_shim", func(t *testing.T) {
		f := newClaudeFixture(t)
		model := newPolicyModel(t, "上一轮建议", true)
		f.turn(t, "u1")
		model.waitEntered(t)

		oversized := []byte(`{"type":"user","session_id":"S","uuid":"u2","message":{"content":[{"type":"image","data":"` +
			strings.Repeat("B", acpMaxInspectBytes) + `"}]}}` + "\n")
		f.shim.readInput(oversized)

		close(model.release)
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 0 {
			t.Fatalf("stale suggestion leaked onto oversized turn 2: %v", got)
		}
		events, _ := f.app.events(0)
		preds := recordsOfKind(events, "prediction")
		if len(preds) != 1 || str(preds[0]["filter"]) != "stale" {
			t.Fatalf("expected prediction marked stale, got %+v", preds)
		}
	})
}

func TestAudit12_AsyncBrokenPipeTerminatesSilentChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGPIPE/EPIPE pipe lifecycle test")
	}
	a := scratchApp(t)
	model := newPolicyModel(t, "提交吧", true)

	// Child answers initialize and one prompt, then ignores stdin EOF and sleeps silently.
	script := filepath.Join(t.TempDir(), "silent-agent.sh")
	body := `#!/bin/sh
trap '' PIPE
read -r line1
printf '{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{}}}\n'
read -r line2
printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"改完了。"}}}}\n'
printf '{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn"}}\n'
exec </dev/null
sleep 30
`
	putInstallFixture(t, script, body, 0755)

	hostInR, hostInW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	hostOutR, hostOutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer hostInR.Close()
	defer hostOutW.Close()

	origStdin, origStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = hostInR, hostOutW
	defer func() { os.Stdin, os.Stdout = origStdin, origStdout }()

	done := make(chan int, 1)
	go func() {
		done <- a.proxyACP("devin", []string{"/bin/sh", script}, record{"host": "lody"})
	}()

	// Send initialize and turn 1.
	_, _ = hostInW.Write(testACPLine(t, record{"id": 1, "method": "initialize", "params": record{
		"clientCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}},
	}}))
	_, _ = hostInW.Write(testACPLine(t, record{"id": 2, "method": "session/prompt", "params": record{
		"sessionId": "s1", "prompt": []record{{"type": "text", "text": "修一下"}},
	}}))

	// Wait until the prediction model is entered (meaning turn 1 response already flowed to hostOutR).
	model.waitEntered(t)
	// Host disconnects both stdin and stdout while child sits silently ignoring stdin EOF.
	_ = hostInW.Close()
	_ = hostOutR.Close()
	close(model.release)

	select {
	case code := <-done:
		if code == 0 {
			t.Fatalf("expected non-zero broken-pipe exit code, got %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy hung after async suggestion delivery hit broken pipe on silent child")
	}

	// Verify claudeShim's async deliver broken-pipe path also wakes and terminates a silent child.
	t.Run("claude_shim", func(t *testing.T) {
		a2 := scratchApp(t)
		model2 := newPolicyModel(t, "推吧", true)
		cScript := filepath.Join(t.TempDir(), "silent-claude.sh")
		cBody := `#!/bin/sh
trap '' PIPE
read -r line1
printf '{"type":"assistant","session_id":"S","message":{"content":[{"type":"text","text":"改好了。"}]}}\n'
printf '{"type":"result","subtype":"success","session_id":"S","result":"改好了。","user_message_uuids":["u1"]}\n'
exec </dev/null
sleep 30
`
		putInstallFixture(t, cScript, cBody, 0755)
		inR, inW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer inR.Close()
		defer outW.Close()

		savedIn := os.Stdin
		os.Stdin = inR
		defer func() { os.Stdin = savedIn }()

		shim := newClaudeShim(a2, "S", outW, record{"host": "lody"})
		asyncErr := make(chan error, 1)
		shim.onOutputErr = func(err error) {
			select {
			case asyncErr <- err:
			default:
			}
		}
		done2 := make(chan int, 1)
		go func() {
			done2 <- runStdioProxyWithAbort("claude-np", []string{"/bin/sh", cScript}, shim.readInput, shim.writeOutput, shim.closeOutput, shim.drain, asyncErr)
		}()
		_, _ = inW.Write(claudeLine(t, record{"type": "user", "session_id": "S", "uuid": "u1", "message": record{"content": "跑测试"}}))
		model2.waitEntered(t)
		_ = inW.Close()
		_ = outR.Close()
		close(model2.release)
		select {
		case code := <-done2:
			if code == 0 {
				t.Fatalf("expected non-zero broken-pipe exit code for claude shim, got %d", code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("claude shim hung after async suggestion delivery hit broken pipe on silent child")
		}
	})
}

func TestAudit07_HTTP200ErrorFailsProbeAndTriggersFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if str(req["model"]) == "bad-200" {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"error":{"message":"model unavailable"}}`)
			return
		}
		fmt.Fprint(w, `{"model":"healthy","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
	}))
	defer srv.Close()

	cfg := configuration{
		"providers": json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}`, srv.URL)),
	}
	// Single bad model must fail probe (rec["text"] == nil), not masquerade as Probe OK.
	probe := predict(context.Background(), probePrompt, "", []string{"custom:bad-200"}, cfg, 5*time.Second, 1)
	if probe["text"] != nil || str(probe["filter"]) != "api_error" || !strings.Contains(str(probe["error"]), "model unavailable") {
		t.Fatalf("HTTP 200 error body passed probe: %+v", probe)
	}
	// Fallback chain must recover on the healthy second model.
	rec := predict(context.Background(), probePrompt, "", []string{"custom:bad-200", "custom:healthy"}, cfg, 5*time.Second, 1)
	if str(rec["text"]) != "继续" || str(rec["model_id"]) != "custom:healthy" || len(rec["fallback_from"].([]string)) != 1 {
		t.Fatalf("expected fallback to healthy model, got %+v", rec)
	}
}

func TestAudit08_TruncatedJSONLTailRepairedOnAppendAndPruneSucceeds(t *testing.T) {
	a := scratchApp(t)
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	evPath := a.path("events.jsonl")
	oldLine := fmt.Sprintf("{\"v\":1,\"kind\":\"prompt\",\"sid\":\"s1\",\"ts\":%.3f,\"prompt\":\"第一条\"}\n", now-10)
	partialTail := `{"v":1,"kind":"prompt","sid":"truncated-no-newline`
	if err := os.WriteFile(evPath, []byte(oldLine+partialTail), 0600); err != nil {
		t.Fatal(err)
	}

	if err := a.append(record{"v": 1, "kind": "prompt", "sid": "s2", "ts": now, "prompt": "第二条"}); err != nil {
		t.Fatalf("append after truncated tail failed: %v", err)
	}
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || str(events[0]["prompt"]) != "第一条" || str(events[1]["prompt"]) != "第二条" {
		t.Fatalf("expected both valid records preserved, got %+v", events)
	}
	if err := a.prune(30, false); err != nil {
		t.Fatalf("prune failed after truncated tail recovery: %v", err)
	}

	// Valid JSON object missing only its trailing newline must be preserved, not dropped.
	noNewlineValid := fmt.Sprintf(`{"v":1,"kind":"prompt","sid":"s3","ts":%.3f,"prompt":"缺换行但完整"}`, now-5)
	if err := os.WriteFile(evPath, []byte(oldLine+noNewlineValid), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.append(record{"v": 1, "kind": "prompt", "sid": "s4", "ts": now, "prompt": "紧跟其后"}); err != nil {
		t.Fatalf("append after valid unterminated line failed: %v", err)
	}
	events, err = a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || str(events[1]["prompt"]) != "缺换行但完整" || str(events[2]["prompt"]) != "紧跟其后" {
		t.Fatalf("expected all 3 valid records preserved, got %+v", events)
	}

	// eval.jsonl must also recover from a truncated tail.
	evalPath := a.path("eval.jsonl")
	evalOld := fmt.Sprintf("{\"v\":1,\"kind\":\"judge\",\"stop_id\":\"st1\",\"ts\":%.3f}\n", now-10)
	if err := os.WriteFile(evalPath, []byte(evalOld+`{"v":1,"kind":"judge","broken`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.appendEval(record{"v": 1, "kind": "judge", "stop_id": "st2", "ts": now}); err != nil {
		t.Fatalf("appendEval after truncated tail failed: %v", err)
	}
	evals, err := a.evalEvents()
	if err != nil {
		t.Fatal(err)
	}
	if len(evals) != 2 || str(evals[0]["stop_id"]) != "st1" || str(evals[1]["stop_id"]) != "st2" {
		t.Fatalf("expected both eval records preserved, got %+v", evals)
	}
}

func TestAudit13_RecallReplayDoesNotLeakNextPrompt(t *testing.T) {
	t.Run("subsecond_next_prompt_excluded_by_strict_before", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX shell stub for recall binary")
		}
		a := scratchApp(t)
		binDir := t.TempDir()
		recallBin := filepath.Join(binDir, "recall")
		script := `#!/bin/sh
if [ "$1" = "sync" ]; then
  exit 0
fi
cat <<'JSON'
{"messages":[
  {"role":"user","content":"第一轮问题","timestamp":990.0},
  {"role":"assistant","content":"第一轮回答","timestamp":999.5},
  {"role":"user","content":"SECRET_NEXT_PROMPT","timestamp":1000.5}
]}
JSON
`
		putInstallFixture(t, recallBin, script, 0755)
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		before := 1000.0
		msgs, err := a.recallHistory(context.Background(), "claude", "s1", &before)
		if err != nil {
			t.Fatalf("recallHistory err = %v", err)
		}
		for _, m := range msgs {
			if strings.Contains(str(m["content"]), "SECRET_NEXT_PROMPT") {
				t.Fatalf("recallHistory leaked future user message sent at T+0.5s: %+v", msgs)
			}
		}
	})

	t.Run("coarse_integer_second_replay_does_not_leak_next_prompt", func(t *testing.T) {
		a := scratchApp(t)
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		var capMu sync.Mutex
		var capturedPrompts []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			capMu.Lock()
			capturedPrompts = append(capturedPrompts, string(raw))
			capMu.Unlock()
			fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		}))
		defer srv.Close()

		t.Setenv("NEXT_PROMPT_MODEL", "")
		t.Setenv("NP_SHADOW_MODEL", "")
		cfgJSON := fmt.Sprintf(`{"history":["recall"],"model":["custom:m1"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}}`, srv.URL)
		if err := os.WriteFile(a.path("config.json"), []byte(cfgJSON), 0600); err != nil {
			t.Fatal(err)
		}

		now := float64(time.Now().Unix())
		stopTS := now - 10 + 0.2
		nextTS := now - 10 + 0.8
		if err := a.append(
			record{"v": 1, "kind": "prompt", "sid": "s-coarse", "source": "claude", "ts": now - 20, "prompt": "第一轮问题"},
			record{"v": 1, "kind": "stop", "sid": "s-coarse", "source": "claude", "stop_id": "st-1", "ts": stopTS, "assistant": "第一轮回答"},
			record{"v": 1, "kind": "prompt", "sid": "s-coarse", "source": "claude", "ts": nextTS, "prompt": "SECRET_COARSE_NEXT"},
		); err != nil {
			t.Fatal(err)
		}

		origRecall := recallHistoryFn
		t.Cleanup(func() { recallHistoryFn = origRecall })
		// Recall has 1-second integer timestamps so next prompt at stopTS+0.6s lands on the same second <= stopTS.
		recallHistoryFn = func(_ app, _ context.Context, _, _ string, before *float64) ([]record, error) {
			all := []record{
				{"role": "user", "content": "更早问题", "timestamp": now - 40},
				{"role": "assistant", "content": "更早回答", "timestamp": now - 35},
				{"role": "user", "content": "第一轮问题", "timestamp": now - 20},
				{"role": "assistant", "content": "第一轮回答", "timestamp": now - 11},
				{"role": "user", "content": "SECRET_COARSE_NEXT", "timestamp": now - 10},
			}
			var out []record
			for _, m := range all {
				if before == nil || number(m["timestamp"], 0) <= *before {
					out = append(out, m)
				}
			}
			return out, nil
		}

		if err := a.replay(replayOptions{models: "custom:m1,custom:m2", scope: "all", days: 7, limit: 10}); err != nil {
			t.Fatalf("replay err = %v", err)
		}
		capMu.Lock()
		gotPrompts := append([]string(nil), capturedPrompts...)
		capMu.Unlock()
		if len(gotPrompts) != 2 {
			t.Fatalf("expected 2 model requests, got %d", len(gotPrompts))
		}
		for _, body := range gotPrompts {
			if strings.Contains(body, "SECRET_COARSE_NEXT") {
				t.Fatalf("replay leaked ground-truth next prompt into model context: %s", body)
			}
		}

		// Also verify unaligned Recall (missing lastPrompt, containing only a newer prompt) falls back to local events.
		capMu.Lock()
		capturedPrompts = nil
		capMu.Unlock()
		recallHistoryFn = func(_ app, _ context.Context, _, _ string, _ *float64) ([]record, error) {
			return []record{
				{"role": "user", "content": "不对齐旧问1", "timestamp": now - 50},
				{"role": "user", "content": "不对齐旧问2", "timestamp": now - 40},
				{"role": "user", "content": "SECRET_COARSE_NEXT", "timestamp": now - 12},
			}, nil
		}
		if err := a.replay(replayOptions{models: "custom:m1,custom:m2", scope: "all", days: 7, limit: 10}); err != nil {
			t.Fatalf("unaligned replay err = %v", err)
		}
		capMu.Lock()
		gotPrompts = append([]string(nil), capturedPrompts...)
		capMu.Unlock()
		for _, body := range gotPrompts {
			if strings.Contains(body, "SECRET_COARSE_NEXT") {
				t.Fatalf("unaligned Recall replay leaked next prompt into model context: %s", body)
			}
		}
	})
}

func TestAudit14_ReportComparisonBucketsByPrimaryAndAlt(t *testing.T) {
	a := runtimeCLIApp(t)
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	if err := a.append(
		record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 60, "prompt": "第一问"},
		record{"v": 1, "kind": "stop", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 55, "assistant": "改完了"},
		record{"v": 1, "kind": "prediction", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 54, "model_id": "provider:model-A", "text": "提交吧", "delivered": true},
		record{"v": 1, "kind": "prediction_alt", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 54, "model_id": nativeClaudeModel, "text": "不对"},
		record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 50, "prompt": "提交吧"},
		record{"v": 1, "kind": "stop", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 45, "assistant": "推完了"},
		record{"v": 1, "kind": "prediction", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 44, "model_id": "provider:model-B", "text": "完全无关", "delivered": true},
		record{"v": 1, "kind": "prediction_alt", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 44, "model_id": nativeClaudeModel, "text": "跑测试"},
		record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 40, "prompt": "跑测试"},
	); err != nil {
		t.Fatal(err)
	}

	code, out := runRuntimeCLI(t, "report", "--days", "7", "--show", "0", "--all")
	if code != 0 {
		t.Fatalf("report exited %d:\n%s", code, out)
	}
	if !strings.Contains(out, "provider:model-A (primary)") {
		t.Fatalf("report lost model-A from comparison table:\n%s", out)
	}
	if !strings.Contains(out, "provider:model-B (primary)") {
		t.Fatalf("report missing model-B from comparison table:\n%s", out)
	}
	// model-B participated in 1 turn with 0 hits; it must NOT be credited with model-A's turn/hit.
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "provider:model-B (primary)") {
			fields := strings.Fields(line)
			// Format: provider:model-B (primary) turns shown text-hit ...
			if len(fields) < 5 || fields[2] != "1" || fields[4] != "0" {
				t.Fatalf("model-B comparison row misattributed turns/hits: %q\nfull:\n%s", line, out)
			}
		}
	}
}

func TestAudit15_DuplicateTurnContentDoesNotHijackPrefixAnchor(t *testing.T) {
	day1 := time.Date(2026, 12, 11, 23, 45, 0, 0, time.Local)
	var events []record
	for i := 0; i < 6; i++ {
		events = append(events, record{
			"kind": "prompt", "ts": float64(day1.Unix() - 86400 + int64(i*10)),
			"sid": "prior", "prompt": fmt.Sprintf("旧短句%d", i+1),
		})
	}

	for turn := 1; turn <= 17; turn++ {
		ts := float64(day1.Unix() + int64(turn*60)) // Turn 17 lands at 00:02 on day2 (still warm: 1 min apart)
		p := fmt.Sprintf("第%d轮", turn)
		aText := fmt.Sprintf("第%d轮完成", turn)
		if turn == 1 || turn == 17 {
			// Identical rendered <turn> content on Turn 1 and Turn 17.
			p = "继续"
			aText = "好了，下一步？"
		}
		events = append(events, record{"kind": "prompt", "ts": ts, "sid": "dup-sess", "prompt": p})
		stop := record{"kind": "stop", "ts": ts + 5, "sid": "dup-sess", "stop_id": fmt.Sprintf("st-%d", turn), "assistant": aText}
		parts := buildContextPartsWithIgnored(stop, nil, events, nil, nil, "", nil)
		if turn == 17 {
			// Turn 1 has aged out of the 16-turn window; Turn 17 must rebase to contextMinTurns (4),
			// NOT falsely match itself and shrink to 1 turn while carrying day1's stale StyleDay.
			turnBlocks := 0
			for _, b := range parts.CacheBlocks {
				if strings.HasPrefix(b, "<turn>\n") {
					turnBlocks++
				}
			}
			if turnBlocks != contextMinTurns {
				t.Fatalf("turn 17 got %d turn blocks, want %d (duplicate content hijacked anchor):\n%s",
					turnBlocks, contextMinTurns, parts.CachePrefix)
			}
			if !strings.Contains(parts.CachePrefix, "第14轮") || !strings.Contains(parts.CachePrefix, "第16轮") {
				t.Fatalf("turn 17 dropped recent turns 14..16:\n%s", parts.CachePrefix)
			}
			if wantDay := localDayStart(ts + 5); parts.StyleDay != wantDay {
				t.Fatalf("turn 17 kept stale StyleDay %.0f, want %.0f", parts.StyleDay, wantDay)
			}
		}
		events = append(events, stop, record{
			"kind": "prediction", "ts": ts + 6, "sid": "dup-sess", "stop_id": fmt.Sprintf("st-%d", turn),
			"prefix_anchor": parts.PrefixAnchor, "prefix_style_day": parts.StyleDay, "text": "继续",
		})
	}

	// Also verify duplicate between Turn 1 and Turn 16 (inside the window!) still rebases to 4 turns on Turn 17.
	var events2 []record
	for turn := 1; turn <= 17; turn++ {
		ts := float64(day1.Unix() + int64(turn*60))
		p := fmt.Sprintf("独特提问%d", turn)
		aText := fmt.Sprintf("独特回复%d", turn)
		if turn == 1 || turn == 16 {
			p = "继续"
			aText = "好了"
		}
		events2 = append(events2, record{"kind": "prompt", "ts": ts, "sid": "dup-16", "prompt": p})
		stop := record{"kind": "stop", "ts": ts + 5, "sid": "dup-16", "stop_id": fmt.Sprintf("d16-%d", turn), "assistant": aText}
		parts := buildContextPartsWithIgnored(stop, nil, events2, nil, nil, "", nil)
		if turn == 17 {
			turnBlocks := 0
			for _, b := range parts.CacheBlocks {
				if strings.HasPrefix(b, "<turn>\n") {
					turnBlocks++
				}
			}
			if turnBlocks != contextMinTurns {
				t.Fatalf("turn 17 (Turn 1 == Turn 16) got %d turn blocks, want %d:\n%s",
					turnBlocks, contextMinTurns, parts.CachePrefix)
			}
		}
		events2 = append(events2, stop, record{
			"kind": "prediction", "ts": ts + 6, "sid": "dup-16", "stop_id": fmt.Sprintf("d16-%d", turn),
			"prefix_anchor": parts.PrefixAnchor, "prefix_style_day": parts.StyleDay, "text": "继续",
		})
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

func TestAuditR2_OversizedHostResponseDoesNotDropTurn(t *testing.T) {
	f := newACPWireFixture(t, "继续提交")
	s := f.proxy
	if connectACP(t, s, true, false) == nil {
		t.Fatal("handshake failed")
	}
	sendACPPrompt(t, s, 2, "fs-sess", "读一下那个大文件")
	// Mid-turn, host sends a >2MB JSON-RPC response (e.g. fs/read_text_file result) with no "method".
	bigResponse := []byte(`{"jsonrpc":"2.0","id":99,"result":{"content":"` +
		strings.Repeat("Z", acpMaxInspectBytes) + `"}}` + "\n")
	s.fromHost(bigResponse)

	updateACP(t, s, "fs-sess", "agent_message_chunk", "大文件读完了。", nil)
	responseACP(t, s, 2, "end_turn")
	awaitACP(t, "prediction after oversized host response", func() bool {
		return len(recordsOfKind(f.events(t), "prediction")) == 1
	})
	if out := f.text(t); len(out) < 2 || out[len(out)-1] != "继续提交" {
		t.Fatalf("oversized host response dropped active turn suggestion: %v", out)
	}
}

func TestAuditR2_ClaudeOversizedTurnQueueCorrelation(t *testing.T) {
	t.Run("oversized_user_does_not_steal_subsequent_normal_turn", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "推吧", false)

		// Turn B: oversized user message (uuid u-big).
		oversizedB := []byte(`{"type":"user","session_id":"S","uuid":"u-big","message":{"content":[{"type":"image","data":"` +
			strings.Repeat("X", acpMaxInspectBytes) + `"}]}}` + "\n")
		f.shim.readInput(oversizedB)

		// Turn C: normal user message queued before B's result arrives.
		f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S", "uuid": "u-normal", "message": record{"content": "跑测试"}}))

		// B's result arrives (even without matching UUID or with u-big): must pop B only, leaving C intact.
		if err := f.shim.writeOutput(claudeLine(t, record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "大图看完了。", "user_message_uuids": []string{"u-big"},
		})); err != nil {
			t.Fatal(err)
		}
		// Now C's assistant + result arrive: must record and predict for C.
		for _, msg := range []record{
			{"type": "assistant", "session_id": "S", "message": record{"content": []record{{"type": "text", "text": "测试全绿。"}}}},
			{"type": "result", "subtype": "success", "session_id": "S", "result": "测试全绿。", "user_message_uuids": []string{"u-normal"}},
		} {
			if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
				t.Fatal(err)
			}
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "推吧" {
			t.Fatalf("subsequent normal turn C failed after oversized turn B: suggestions=%v", got)
		}
		stops := recordsOfKind(func() []record { ev, _ := f.app.events(0); return ev }(), "stop")
		if len(stops) != 1 || str(stops[0]["assistant"]) != "测试全绿。" {
			t.Fatalf("expected only C's stop recorded, got %+v", stops)
		}
	})

	t.Run("oversized_result_retires_pending_and_clears_assistant", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "继续", false)
		f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S", "uuid": "u1", "message": record{"content": "打印大日志"}}))
		if err := f.shim.writeOutput(claudeLine(t, record{
			"type": "assistant", "session_id": "S", "message": record{"content": []record{{"type": "text", "text": "旧助手文本"}}},
		})); err != nil {
			t.Fatal(err)
		}
		bigResult := []byte(`{"type":"result","subtype":"success","session_id":"S","user_message_uuids":["u1"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}` + "\n")
		if err := f.shim.writeOutput(bigResult); err != nil {
			t.Fatal(err)
		}
		// Turn 2 without UUIDs must match Turn 2 (not stale Turn 1) and must not inherit "旧助手文本".
		f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S", "message": record{"content": "下一步"}}))
		if err := f.shim.writeOutput(claudeLine(t, record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "第二轮回复。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "继续" {
			t.Fatalf("turn 2 after oversized result did not deliver: %v", got)
		}
	})
}

func TestAuditR2_AsyncBrokenPipeAfterCleanStdoutEOF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGPIPE/EPIPE pipe lifecycle test")
	}
	a := scratchApp(t)
	model := newPolicyModel(t, "提交吧", true)

	// Child answers initialize and turn 1, then closes stdout cleanly (triggering pumpDone=nil)
	// while remaining alive and ignoring stdin EOF.
	script := filepath.Join(t.TempDir(), "eof-then-sleep.sh")
	body := `#!/bin/sh
trap '' PIPE
read -r line1
printf '{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{}}}\n'
read -r line2
printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"改完了。"}}}}\n'
printf '{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn"}}\n'
exec </dev/null >/dev/null
sleep 30
`
	putInstallFixture(t, script, body, 0755)

	hostInR, hostInW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	hostOutR, hostOutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer hostInR.Close()
	defer hostOutW.Close()

	origStdin, origStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = hostInR, hostOutW
	defer func() { os.Stdin, os.Stdout = origStdin, origStdout }()

	done := make(chan int, 1)
	go func() {
		done <- a.proxyACP("devin", []string{"/bin/sh", script}, record{"host": "lody"})
	}()

	_, _ = hostInW.Write(testACPLine(t, record{"id": 1, "method": "initialize", "params": record{
		"clientCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}},
	}}))
	_, _ = hostInW.Write(testACPLine(t, record{"id": 2, "method": "session/prompt", "params": record{
		"sessionId": "s1", "prompt": []record{{"type": "text", "text": "修一下"}},
	}}))

	model.waitEntered(t)
	// Give child a brief moment to execute `exec >/dev/null` so pumpDone sees clean EOF before async delivery fails.
	time.Sleep(50 * time.Millisecond)
	_ = hostInW.Close()
	_ = hostOutR.Close()
	close(model.release)

	select {
	case code := <-done:
		if code == 0 {
			t.Fatalf("expected non-zero broken-pipe exit code after post-EOF async EPIPE, got %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy hung in cmd.Wait() after post-EOF async suggestion delivery hit broken pipe")
	}
}

func TestAuditR2_ReplayEqualTimestampAndLaggedRepeatedPrompt(t *testing.T) {
	t.Run("lagged_live_recall_with_repeated_short_prompt_preserves_intermediate_turns", func(t *testing.T) {
		messages := []record{
			{"role": "user", "content": "先看报错", "timestamp": float64(100)},
			{"role": "assistant", "content": "看完了", "timestamp": float64(105)},
			{"role": "user", "content": "继续", "timestamp": float64(110)},
			{"role": "assistant", "content": "改完第一处", "timestamp": float64(115)},
			{"role": "user", "content": "修登录逻辑", "timestamp": float64(120)},
			{"role": "assistant", "content": "修好了", "timestamp": float64(125)},
			{"role": "user", "content": "补单测", "timestamp": float64(130)},
			{"role": "assistant", "content": "补完了", "timestamp": float64(135)},
		}
		// Turn 5 is another "继续" that has not synced to Recall yet.
		turns := providerTurns(messages, "继续")
		if len(turns) != 5 || turns[2].prompt != "修登录逻辑" || turns[3].prompt != "补单测" || turns[4].prompt != "继续" {
			t.Fatalf("lagged Recall truncated intermediate turns: %+v", turns)
		}

		// Replay validator must likewise preserve intermediate turns when lagged Recall repeats "继续".
		stop := record{"kind": "stop", "sid": "s-rep", "stop_id": "st-5", "ts": float64(150)}
		history := []record{
			{"kind": "prompt", "sid": "s-rep", "ts": float64(140), "prompt": "继续"},
			stop,
		}
		nextPrompt := record{"kind": "prompt", "sid": "s-rep", "ts": float64(160), "prompt": "提交吧"}
		validated := validateReplayMessages(messages, stop, history, nextPrompt)
		if len(validated) != len(messages) {
			t.Fatalf("validateReplayMessages truncated lagged Recall with repeated short prompt: got %d msgs, want %d", len(validated), len(messages))
		}
	})

	t.Run("replay_equal_timestamp_followup_excluded_from_local_history", func(t *testing.T) {
		a := scratchApp(t)
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		var capMu sync.Mutex
		var captured []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			capMu.Lock()
			captured = append(captured, string(raw))
			capMu.Unlock()
			fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		}))
		defer srv.Close()

		t.Setenv("NEXT_PROMPT_MODEL", "")
		t.Setenv("NP_SHADOW_MODEL", "")
		cfgJSON := fmt.Sprintf(`{"model":["custom:m1"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}}`, srv.URL)
		if err := os.WriteFile(a.path("config.json"), []byte(cfgJSON), 0600); err != nil {
			t.Fatal(err)
		}
		now := float64(time.Now().Unix())
		sameTS := now - 10.0
		if err := a.append(
			record{"v": 1, "kind": "prompt", "sid": "s-eq", "source": "claude", "ts": now - 20, "prompt": "第一问"},
			record{"v": 1, "kind": "stop", "sid": "s-eq", "source": "claude", "stop_id": "st-eq", "ts": sameTS, "assistant": "第一答"},
			record{"v": 1, "kind": "prompt", "sid": "s-eq", "source": "claude", "ts": sameTS, "prompt": "SECRET_EQUAL_TS_TARGET"},
		); err != nil {
			t.Fatal(err)
		}
		if err := a.replay(replayOptions{models: "custom:m1,custom:m2", scope: "all", days: 7, limit: 10}); err != nil {
			t.Fatalf("replay err = %v", err)
		}
		capMu.Lock()
		got := append([]string(nil), captured...)
		capMu.Unlock()
		if len(got) != 2 {
			t.Fatalf("expected 2 replay requests, got %d", len(got))
		}
		for _, body := range got {
			if strings.Contains(body, "SECRET_EQUAL_TS_TARGET") {
				t.Fatalf("equal-timestamp follow-up prompt leaked into replay context: %s", body)
			}
		}
	})
}

func TestAuditR2_HookAbortBeforeNotifyAndAppend(t *testing.T) {
	a := scratchApp(t)
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	var modelDone atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		modelDone.Store(true)
	}))
	defer srv.Close()

	t.Setenv("NEXT_PROMPT_MODEL", "")
	t.Setenv("NP_SHADOW_MODEL", "")
	cfg := configuration{
		"model":     json.RawMessage(`["custom:m"]`),
		"providers": json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}`, srv.URL)),
	}
	stop := record{
		"v": 1, "kind": "stop", "stop_id": "st-late-abort", "sid": "s-late",
		"source": "codex", "ts": timestamp(time.Now()), "assistant": "改完了。",
	}
	// Let L325 pass once after model returns so eventsAfter runs, then abort right after eventsAfter
	// (before desktop notification and event persistence).
	var postModelChecks atomic.Int32
	aborted := func() bool {
		if !modelDone.Load() {
			return false
		}
		return postModelChecks.Add(1) >= 2
	}
	err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryHook, nil, aborted)
	if !errors.Is(err, errPolicySuppressed) {
		t.Fatalf("suggest err = %v, want errPolicySuppressed", err)
	}
	if postModelChecks.Load() < 2 {
		t.Fatalf("expected abort check after eventsAfter, saw %d post-model checks", postModelChecks.Load())
	}
	if events, _ := a.events(0); len(events) != 0 {
		t.Fatalf("expected no event appended after late hook abort, got %+v", events)
	}
}

func TestAuditR3_ClaudeOversizedUserBeforeInitWritesNoEvents(t *testing.T) {
	f := newClaudeFixture(t)
	newPolicyModel(t, "继续", false)

	// Oversized user arrives before system/init (so s.sid is still empty).
	oversized := []byte(`{"type":"user","uuid":"u-pre-init","message":{"content":[{"type":"image","data":"` +
		strings.Repeat("P", acpMaxInspectBytes) + `"}]}}` + "\n")
	f.shim.readInput(oversized)

	// system/init arrives: must NOT call turnStarted on the oversized placeholder (which had started=0).
	if err := f.shim.writeOutput(claudeLine(t, record{
		"type": "system", "subtype": "init", "session_id": "S-pre", "cwd": f.shim.cwd,
	})); err != nil {
		t.Fatal(err)
	}
	if err := f.shim.writeOutput(claudeLine(t, record{
		"type": "result", "subtype": "success", "session_id": "S-pre", "result": "ok", "user_message_uuids": []string{"u-pre-init"},
	})); err != nil {
		t.Fatal(err)
	}
	f.shim.workers.Wait()
	if events, err := f.app.events(0); err != nil || len(events) != 0 {
		t.Fatalf("expected 0 events for oversized user before system/init, got err=%v events=%+v", err, events)
	}
}

func TestAuditR3_ClaudeMalformedOversizedFramesDoNotMutatePending(t *testing.T) {
	t.Run("malformed_oversized_user_does_not_push_phantom_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "推吧", false)

		// Malformed oversized user frame with trailing garbage after closing brace.
		badUser := []byte(`{"type":"user","session_id":"S","uuid":"u-bad","message":{"content":"` +
			strings.Repeat("X", acpMaxInspectBytes) + `"}}TRAILING_GARBAGE` + "\n")
		f.shim.readInput(badUser)

		// Subsequent normal turn must still be at pending[0] and produce a prediction.
		f.shim.readInput(claudeLine(t, record{
			"type": "user", "session_id": "S", "message": record{"content": "跑一下测试"},
		}))
		if err := f.shim.writeOutput(claudeLine(t, record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "测试通过。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "推吧" {
			t.Fatalf("malformed oversized user corrupted pending queue: suggestions=%v", got)
		}
	})

	t.Run("malformed_oversized_result_does_not_pop_active_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "继续", false)

		f.shim.readInput(claudeLine(t, record{
			"type": "user", "session_id": "S", "uuid": "u-real", "message": record{"content": "修 bug"},
		}))
		// Malformed oversized result frame with trailing garbage must not pop u-real from pending.
		badResult := []byte(`{"type":"result","subtype":"success","session_id":"S","user_message_uuids":["u-real"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}TRAILING_GARBAGE` + "\n")
		if err := f.shim.writeOutput(badResult); err != nil {
			t.Fatal(err)
		}
		// Real result for u-real arrives afterwards and must still match pending turn u-real.
		if err := f.shim.writeOutput(claudeLine(t, record{
			"type": "result", "subtype": "success", "session_id": "S", "user_message_uuids": []string{"u-real"}, "result": "修好了。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "继续" {
			t.Fatalf("malformed oversized result popped active pending turn: suggestions=%v", got)
		}
	})
}

func TestAuditR3_ReplayFractionalEqualTimestampAndSharedPrefixNoLeak(t *testing.T) {
	sharedPrefix := "Please update the prompt cache window boundary handler implementation in replay module so that "
	lastPrompt := sharedPrefix + "the pinned anchor resets cleanly on idle"
	nextPrompt := sharedPrefix + "SECRET_SHARED_PREFIX_FOLLOWUP_SUFFIX"
	if runePrefix(comparablePrompt(lastPrompt), 60) != runePrefix(comparablePrompt(nextPrompt), 60) {
		t.Fatalf("test setup error: prompts must share their 60-rune comparable prefix")
	}

	t.Run("fractional_equal_ts_shared_prefix_filtered", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-frac", "stop_id": "st-1", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-frac", "ts": 990.1, "prompt": lastPrompt},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-frac", "ts": 1000.2, "prompt": nextPrompt}
		messages := []record{
			{"role": "user", "content": lastPrompt, "timestamp": 990.1},
			{"role": "assistant", "content": "done", "timestamp": 1000.1},
			{"role": "user", "content": nextPrompt, "timestamp": 1000.2},
		}
		got := validateReplayMessages(messages, stop, history, nextRec)
		for _, m := range got {
			if strings.Contains(str(m["content"]), "SECRET_SHARED_PREFIX_FOLLOWUP_SUFFIX") {
				t.Fatalf("follow-up leaked across fractional equal-ts + shared 60-char prefix: %+v", got)
			}
		}
	})

	t.Run("clock_skew_shared_prefix_does_not_match_followup_as_last", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-skew", "stop_id": "st-2", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-skew", "ts": 990.1, "prompt": lastPrompt},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-skew", "ts": 1000.5, "prompt": nextPrompt}
		// Provider recorded follow-up slightly early (1000.15 <= stopTS) with same 60-char prefix as lastPrompt.
		messages := []record{
			{"role": "user", "content": lastPrompt, "timestamp": 990.1},
			{"role": "assistant", "content": "done", "timestamp": 1000.0},
			{"role": "user", "content": nextPrompt, "timestamp": 1000.15},
		}
		got := validateReplayMessages(messages, stop, history, nextRec)
		for _, m := range got {
			if strings.Contains(str(m["content"]), "SECRET_SHARED_PREFIX_FOLLOWUP_SUFFIX") {
				t.Fatalf("follow-up leaked via shared 60-char prefix match: %+v", got)
			}
		}
		if len(got) != 1 || str(got[0]["content"]) != lastPrompt {
			t.Fatalf("expected trimmed history ending at lastPrompt, got %+v", got)
		}
	})

	t.Run("lagged_recall_with_only_followup_sharing_prefix_rejected", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-lag", "stop_id": "st-3", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-lag", "ts": 990.1, "prompt": lastPrompt},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-lag", "ts": 1000.5, "prompt": nextPrompt}
		// Follow-up present without timestamp and without lastPrompt in provider messages.
		messages := []record{
			{"role": "user", "content": "earlier turn", "timestamp": 900.0},
			{"role": "assistant", "content": "ok", "timestamp": 910.0},
			{"role": "user", "content": nextPrompt},
		}
		if got := validateReplayMessages(messages, stop, history, nextRec); got != nil {
			t.Fatalf("expected nil fallback when follow-up sharing 60-char prefix appears without lastPrompt, got %+v", got)
		}
	})
}

func TestAuditR4_OversizedJSONInternalSyntaxValidation(t *testing.T) {
	t.Run("invalid_number_in_oversized_user_does_not_push_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "继续", false)

		badNum := []byte(`{"type":"user","n":1e+,"session_id":"S","uuid":"u-bad-num","message":{"content":"` +
			strings.Repeat("N", acpMaxInspectBytes) + `"}}` + "\n")
		if meta := inspectOversizedJSON(badNum); meta.valid {
			t.Fatalf("inspectOversizedJSON accepted invalid JSON number 1e+: %+v", meta)
		}
		f.shim.readInput(badNum)

		f.shim.readInput(claudeLine(t, record{
			"type": "user", "session_id": "S", "message": record{"content": "跑测试"},
		}))
		if err := f.shim.writeOutput(claudeLine(t, record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "通过了。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "继续" {
			t.Fatalf("oversized user with invalid number 1e+ corrupted pending queue: %v", got)
		}
	})

	t.Run("invalid_escape_in_oversized_user_does_not_push_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "推吧", false)

		badEsc := []byte(`{"type":"user","session_id":"S","uuid":"u-bad-esc","message":{"content":"\q` +
			strings.Repeat("E", acpMaxInspectBytes) + `"}}` + "\n")
		if meta := inspectOversizedJSON(badEsc); meta.valid {
			t.Fatalf("inspectOversizedJSON accepted invalid JSON escape \\q: %+v", meta)
		}
		f.shim.readInput(badEsc)

		f.shim.readInput(claudeLine(t, record{
			"type": "user", "session_id": "S", "message": record{"content": "提交"},
		}))
		if err := f.shim.writeOutput(claudeLine(t, record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "好了。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "推吧" {
			t.Fatalf("oversized user with invalid escape corrupted pending queue: %v", got)
		}
	})

	t.Run("invalid_number_in_oversized_result_does_not_pop_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "下一步", false)

		f.shim.readInput(claudeLine(t, record{
			"type": "user", "session_id": "S", "uuid": "u-live", "message": record{"content": "查日志"},
		}))
		badRes := []byte(`{"type":"result","n":1e+,"session_id":"S","user_message_uuids":["u-live"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}` + "\n")
		if err := f.shim.writeOutput(badRes); err != nil {
			t.Fatal(err)
		}
		if err := f.shim.writeOutput(claudeLine(t, record{
			"type": "result", "subtype": "success", "session_id": "S", "user_message_uuids": []string{"u-live"}, "result": "查完了。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "下一步" {
			t.Fatalf("oversized result with invalid number popped pending turn: %v", got)
		}
	})
}

func TestAuditR4_ReplaySymbolOnlyCollisionNoLeak(t *testing.T) {
	t.Run("clock_skew_symbol_only_diff_use_c_vs_use_cpp", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-sym", "stop_id": "st-sym-1", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-sym", "ts": 990.1, "prompt": "Use C"},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-sym", "ts": 1000.5, "prompt": "Use C++"}
		messages := []record{
			{"role": "user", "content": "Use C", "timestamp": 990.1},
			{"role": "assistant", "content": "done", "timestamp": 1000.0},
			{"role": "user", "content": "Use C++", "timestamp": 1000.15},
		}
		got := validateReplayMessages(messages, stop, history, nextRec)
		for _, m := range got {
			if strings.Contains(str(m["content"]), "C++") {
				t.Fatalf("symbol-differing follow-up leaked into replay context: %+v", got)
			}
		}
		if len(got) != 1 || str(got[0]["content"]) != "Use C" {
			t.Fatalf("expected trimmed history ending at Use C, got %+v", got)
		}
	})

	t.Run("lagged_recall_with_only_symbol_differing_followup_falls_back", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-sym2", "stop_id": "st-sym-2", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-sym2", "ts": 990.1, "prompt": "Use C"},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-sym2", "ts": 1000.5, "prompt": "Use C++"}
		messages := []record{
			{"role": "user", "content": "earlier", "timestamp": 900.0},
			{"role": "assistant", "content": "ok", "timestamp": 910.0},
			{"role": "user", "content": "Use C++"},
		}
		if got := validateReplayMessages(messages, stop, history, nextRec); got != nil {
			t.Fatalf("expected nil fallback when only Use C++ appears, got %+v", got)
		}
	})

	t.Run("pure_symbol_prompts_with_empty_comparable_key", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-sym3", "stop_id": "st-sym-3", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-sym3", "ts": 990.1, "prompt": "+"},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-sym3", "ts": 1002.5, "prompt": "+++"}
		messages := []record{
			{"role": "user", "content": "+", "timestamp": 990.1},
			{"role": "assistant", "content": "ok", "timestamp": 1000.0},
			{"role": "user", "content": "+++", "timestamp": 1000.15},
		}
		if got := validateReplayMessages(messages, stop, history, nextRec); got != nil {
			t.Fatalf("expected nil fallback for pure-symbol follow-up, got %+v", got)
		}
	})

	t.Run("pure_symbol_followup_followed_by_empty_user_message", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-sym4", "stop_id": "st-sym-4", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-sym4", "ts": 990.1, "prompt": "+"},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-sym4", "ts": 1002.5, "prompt": "+++"}
		// Provider has follow-up "+++" followed by an empty user message that providerTurns discards.
		messages := []record{
			{"role": "user", "content": "+", "timestamp": 990.1},
			{"role": "assistant", "content": "ok", "timestamp": 1000.0},
			{"role": "user", "content": "+++", "timestamp": 1000.15},
			{"role": "user", "content": "   ", "timestamp": 1000.16},
		}
		if got := validateReplayMessages(messages, stop, history, nextRec); got != nil {
			t.Fatalf("expected nil fallback when pure-symbol follow-up precedes empty user message, got %+v", got)
		}
		// Same even without timestamps and without a local prompt anchor.
		untimestamped := []record{
			{"role": "user", "content": "+"},
			{"role": "assistant", "content": "ok"},
			{"role": "user", "content": "+++"},
			{"role": "user", "content": ""},
		}
		if got := validateReplayMessages(untimestamped, stop, []record{stop}, nextRec); got != nil {
			t.Fatalf("expected nil fallback for untimestamped pure-symbol follow-up before empty user message, got %+v", got)
		}
	})
}
