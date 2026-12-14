package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestV018RuntimeClaudeShimTurn1To2AnchorAndTranscriptScan(t *testing.T) {
	f := newClaudeFixture(t)
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		fmt.Fprint(w, `{"model":"stub","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
	}))
	defer srv.Close()
	t.Setenv("NEXT_PROMPT_MODEL", "")
	t.Setenv("NP_SHADOW_MODEL", "")
	cfgJSON := fmt.Sprintf(`{"model":["custom:m"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}}`, srv.URL)
	if err := os.WriteFile(f.app.path("config.json"), []byte(cfgJSON), 0600); err != nil {
		t.Fatal(err)
	}

	// Place a 1-turn Claude transcript file in ~/.claude/projects/proj/S.jsonl (mirroring live Claude Code).
	txDir := filepath.Join(f.app.home, ".claude", "projects", "proj")
	if err := os.MkdirAll(txDir, 0700); err != nil {
		t.Fatal(err)
	}
	txPath := filepath.Join(txDir, "S.jsonl")
	txTurn1 := `{"type":"user","message":{"content":"第一轮问题"}}` + "\n"
	if err := os.WriteFile(txPath, []byte(txTurn1), 0600); err != nil {
		t.Fatal(err)
	}

	runTurn := func(uuid, prompt, reply string) {
		t.Helper()
		f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S", "uuid": uuid, "message": record{"content": prompt}}))
		for _, msg := range []record{
			{"type": "assistant", "session_id": "S", "message": record{"content": []record{{"type": "text", "text": reply}}}},
			{"type": "result", "subtype": "success", "session_id": "S", "result": reply, "user_message_uuids": []string{uuid}},
		} {
			if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
				t.Fatal(err)
			}
		}
		f.shim.workers.Wait()
	}

	var scanCalls atomic.Int32
	origTx := claudeTranscriptEntries
	claudeTranscriptEntries = func(path, source string) ([]transcriptPrompt, string, error) {
		scanCalls.Add(1)
		return origTx(path, source)
	}
	t.Cleanup(func() { claudeTranscriptEntries = origTx })

	// Turn 1: transcript has 1 turn matching Turn 1.
	runTurn("u1", "第一轮问题", "第一轮回复。")
	if got := scanCalls.Load(); got != 1 {
		t.Fatalf("Turn 1 expected 1 transcript scan, got %d", got)
	}

	// Make transcript unreadable before Turn 2 (on non-root Unix) so any Turn 2 scan logs an error.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(txPath, 0000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(txPath, 0600)
	}

	// Turn 2 and Turn 3: must keep Turn 1's prefix_anchor AND skip re-scanning ~/.claude/projects/*.
	runTurn("u2", "第二轮问题", "第二轮回复。")
	runTurn("u3", "第三轮问题", "第三轮回复。")
	if got := scanCalls.Load(); got != 1 {
		t.Fatalf("Turn 2/3 re-scanned transcript: total calls = %d, want 1", got)
	}

	events, err := f.app.events(0)
	if err != nil {
		t.Fatal(err)
	}
	preds := recordsOfKind(events, "prediction")
	if len(preds) != 3 {
		t.Fatalf("expected 3 predictions, got %d: %+v", len(preds), preds)
	}
	a1, a2, a3 := str(preds[0]["prefix_anchor"]), str(preds[1]["prefix_anchor"]), str(preds[2]["prefix_anchor"])
	if a1 == "" || a1 != a2 || a2 != a3 {
		t.Fatalf("claude-np Turn 1 -> 2 -> 3 changed prefix_anchor: %q -> %q -> %q", a1, a2, a3)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		assertAbsent(t, f.app, "errors.log")
	}

	// Resumed session in a fresh shim: Turn 1 must load prior prompts from transcript.
	f2 := newClaudeFixture(t)
	if err := os.WriteFile(f2.app.path("config.json"), []byte(cfgJSON), 0600); err != nil {
		t.Fatal(err)
	}
	resDir := filepath.Join(f2.app.home, ".claude", "projects", "proj")
	if err := os.MkdirAll(resDir, 0700); err != nil {
		t.Fatal(err)
	}
	resPath := filepath.Join(resDir, "S-resumed.jsonl")
	resContent := strings.Join([]string{
		`{"type":"user","message":{"content":"恢复前问题A"}}`,
		`{"type":"user","message":{"content":"恢复前问题B"}}`,
		`{"type":"user","message":{"content":"恢复后第一问"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(resPath, []byte(resContent), 0600); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	bodies = nil
	mu.Unlock()
	f2.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S-resumed", "uuid": "r1", "message": record{"content": "恢复后第一问"}}))
	for _, msg := range []record{
		{"type": "assistant", "session_id": "S-resumed", "message": record{"content": []record{{"type": "text", "text": "好了。"}}}},
		{"type": "result", "subtype": "success", "session_id": "S-resumed", "result": "好了。", "user_message_uuids": []string{"r1"}},
	} {
		if err := f2.shim.writeOutput(claudeLine(t, msg)); err != nil {
			t.Fatal(err)
		}
	}
	f2.shim.workers.Wait()
	mu.Lock()
	gotBodies := append([]string(nil), bodies...)
	mu.Unlock()
	if len(gotBodies) != 1 {
		t.Fatalf("expected 1 model call for resumed turn 1, got %d", len(gotBodies))
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(gotBodies[0]), &decoded); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBodies[0], "恢复前问题A") || !strings.Contains(gotBodies[0], "恢复前问题B") {
		t.Fatalf("resumed claude-np Turn 1 did not load prior transcript prompts: %s", gotBodies[0])
	}
}

func clearHostEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"LODY_SESSION_ID", "LODY_PARENT_SESSION_ID", "LODY_WORKSPACE_SESSION_ID",
		"PASEO_TERMINAL_ID", "HERDR_ENV", "HERDR_PANE_ID", "HC_TERMINAL_ID",
		"HERDR_CUSTOM_FLAG", "TERM_PROGRAM", "GROK_SESSION_ID", "GROK_HOOK_EVENT",
	} {
		t.Setenv(name, "")
	}
}

func TestV018RuntimeHostEnvFallbackAndHerdr(t *testing.T) {
	cases := []struct {
		name             string
		chain            []string
		env              map[string]string
		wantHost         any
		wantOrchestrated bool
	}{
		{
			name:     "headless_linux_node_lody_session_id",
			chain:    []string{"claude", "node"},
			env:      map[string]string{"LODY_SESSION_ID": "sess-1"},
			wantHost: "lody",
		},
		{
			name:     "headless_linux_node_lody_workspace_session_id",
			chain:    []string{"claude", "node"},
			env:      map[string]string{"LODY_WORKSPACE_SESSION_ID": "ws-1"},
			wantHost: "lody",
		},
		{
			name:     "windows_nil_ancestry_paseo_terminal_id",
			chain:    nil,
			env:      map[string]string{"PASEO_TERMINAL_ID": "paseo-1"},
			wantHost: "paseo",
		},
		{
			name:     "windows_nil_ancestry_herdr_env",
			chain:    nil,
			env:      map[string]string{"HERDR_ENV": "1"},
			wantHost: "herdr",
		},
		{
			name:     "windows_nil_ancestry_herdr_pane_id",
			chain:    nil,
			env:      map[string]string{"HERDR_PANE_ID": "pane-7"},
			wantHost: "herdr",
		},
		{
			name:     "windows_nil_ancestry_hc_terminal_id",
			chain:    nil,
			env:      map[string]string{"HC_TERMINAL_ID": "hc-9"},
			wantHost: "herdr",
		},
		{
			name:     "windows_nil_ancestry_term_program_herdr",
			chain:    nil,
			env:      map[string]string{"TERM_PROGRAM": "Herdr"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_env_beats_ghostty",
			chain:    []string{"claude", "zsh", "ghostty"},
			env:      map[string]string{"HERDR_PANE_ID": "pane-1"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_env_beats_iterm",
			chain:    []string{"claude", "zsh", "iTerm2"},
			env:      map[string]string{"HERDR_ENV": "1"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_hc_terminal_beats_terminal_app",
			chain:    []string{"claude", "zsh", "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal"},
			env:      map[string]string{"HC_TERMINAL_ID": "t-1"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_term_program_beats_warp",
			chain:    []string{"claude", "zsh", "warp"},
			env:      map[string]string{"TERM_PROGRAM": "herdr"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_env_beats_tmux",
			chain:    []string{"claude", "zsh", "tmux"},
			env:      map[string]string{"HERDR_ENV": "1"},
			wantHost: "herdr",
		},
		{
			name:     "ancestry_herdr_core_beats_ghostty",
			chain:    []string{"claude", "/usr/local/bin/herdr-core", "ghostty"},
			wantHost: "herdr",
		},
		{
			name:     "ancestry_herdr_beats_terminal",
			chain:    []string{"claude", "/Applications/Herdr.app/Contents/MacOS/herdr", "Terminal.app"},
			wantHost: "herdr",
		},
		{
			name:             "confer_still_beats_herdr_and_lody_env",
			chain:            []string{"grok", "confer", "herdr-core"},
			env:              map[string]string{"HERDR_ENV": "1", "LODY_SESSION_ID": "s-1"},
			wantHost:         "confer",
			wantOrchestrated: true,
		},
		{
			name:     "plain_ghostty_without_herdr_env_stays_ghostty",
			chain:    []string{"claude", "zsh", "ghostty"},
			wantHost: "ghostty",
		},
		{
			name:     "unmatched_node_without_env_is_nil",
			chain:    []string{"claude", "node"},
			wantHost: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearHostEnv(t)
			stubAncestry(t, tc.chain)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, host := hostInfo("claude")
			if host["host"] != tc.wantHost {
				t.Fatalf("host = %#v, want %#v (full=%+v)", host["host"], tc.wantHost, host)
			}
			if got := isOrchestrated(host); got != tc.wantOrchestrated {
				t.Fatalf("isOrchestrated = %v, want %v", got, tc.wantOrchestrated)
			}
		})
	}

	t.Run("herdr_env_values_and_names_recorded", func(t *testing.T) {
		clearHostEnv(t)
		stubAncestry(t, nil)
		t.Setenv("HERDR_ENV", "prod")
		t.Setenv("HERDR_PANE_ID", "p-42")
		t.Setenv("HC_TERMINAL_ID", "hc-7")
		t.Setenv("HERDR_CUSTOM_FLAG", "yes")
		_, host := hostInfo("claude")
		envMap, _ := host["env"].(map[string]string)
		if envMap["HERDR_ENV"] != "prod" || envMap["HERDR_PANE_ID"] != "p-42" || envMap["HC_TERMINAL_ID"] != "hc-7" {
			t.Fatalf("missing Herdr values in host.env: %+v", envMap)
		}
		envNames, _ := host["env_names"].([]string)
		if !includes(envNames, "HERDR_CUSTOM_FLAG") {
			t.Fatalf("expected HERDR_CUSTOM_FLAG in host.env_names, got %v", envNames)
		}
		if includes(envNames, "HERDR_ENV") || includes(envNames, "HERDR_PANE_ID") {
			t.Fatalf("host.env_names duplicated value-captured Herdr keys: %v", envNames)
		}
	})
}

func TestV018RuntimeACPFromAgentOversizedGuard(t *testing.T) {
	t.Run("oversized_prompt_response_deletes_pending_and_resets_text", func(t *testing.T) {
		f := newACPWireFixture(t, "继续")
		s := f.proxy
		connectACP(t, s, true, false)

		sendACPPrompt(t, s, 42, "s-num", "分析大日志")
		updateACP(t, s, "s-num", "agent_message_chunk", "旧的流式文本", nil)

		bigResp := []byte(`{"jsonrpc":"2.0","id":42,"result":{"stopReason":"end_turn","blob":"` +
			strings.Repeat("A", acpMaxInspectBytes) + `"}}` + "\n")
		if rewritten, drop := s.fromAgent(bigResp); rewritten != nil || drop {
			t.Fatalf("oversized response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		s.mu.Lock()
		_, stillPending := s.pending["42"]
		pendingLen := len(s.pending)
		sess := s.sessions["s-num"]
		textLen, prev := sess.text.Len(), sess.previous
		s.mu.Unlock()

		if stillPending || pendingLen != 0 {
			t.Fatalf("oversized numeric-id response leaked s.pending entry: stillPending=%v len=%d", stillPending, pendingLen)
		}
		if textLen != 0 || prev != "" {
			t.Fatalf("oversized response did not clear stale session text: textLen=%d prev=%q", textLen, prev)
		}
	})

	t.Run("oversized_string_id_error_response_deletes_pending", func(t *testing.T) {
		f := newACPWireFixture(t, "继续")
		s := f.proxy
		connectACP(t, s, true, false)

		s.fromHost(testACPLine(t, record{"id": "req<1>", "method": "session/prompt", "params": record{
			"sessionId": "s-str", "prompt": []record{{"type": "text", "text": "查报错"}},
		}}))
		bigErr := []byte(`{"jsonrpc":"2.0","error":{"code":-32000,"message":"` +
			strings.Repeat("E", acpMaxInspectBytes) + `"},"id":"req<1>"}` + "\n")
		if rewritten, drop := s.fromAgent(bigErr); rewritten != nil || drop {
			t.Fatalf("oversized error response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		s.mu.Lock()
		pendingLen := len(s.pending)
		s.mu.Unlock()
		if pendingLen != 0 {
			t.Fatalf("oversized string-id error response leaked s.pending: len=%d", pendingLen)
		}
	})

	t.Run("oversized_overtaken_response_preserves_newer_turn_text", func(t *testing.T) {
		f := newACPWireFixture(t, "继续")
		s := f.proxy
		connectACP(t, s, true, false)

		sendACPPrompt(t, s, 10, "s-gen", "第一轮")
		sendACPPrompt(t, s, 11, "s-gen", "第二轮")
		updateACP(t, s, "s-gen", "agent_message_chunk", "第二轮正在输出", nil)

		bigOld := []byte(`{"jsonrpc":"2.0","id":10,"result":{"stopReason":"cancelled","blob":"` +
			strings.Repeat("O", acpMaxInspectBytes) + `"}}` + "\n")
		s.fromAgent(bigOld)

		s.mu.Lock()
		_, hasOld := s.pending["10"]
		_, hasNew := s.pending["11"]
		curText := s.sessions["s-gen"].text.String()
		s.mu.Unlock()

		if hasOld || !hasNew {
			t.Fatalf("pending state wrong after overtaken oversized response: hasOld=%v hasNew=%v", hasOld, hasNew)
		}
		if curText != "第二轮正在输出" {
			t.Fatalf("overtaken oversized response clobbered active turn text: got %q", curText)
		}
	})

	t.Run("oversized_session_update_flushes_stale_text_and_keeps_turn_alive", func(t *testing.T) {
		f := newACPWireFixture(t, "提交吧")
		s := f.proxy
		connectACP(t, s, true, false)

		sendACPPrompt(t, s, 20, "s-upd", "看下 diff")
		updateACP(t, s, "s-upd", "agent_message_chunk", "旧的中间文本", nil)
		updateACP(t, s, "s-upd", "tool_call", "", nil)
		updateACP(t, s, "s-upd", "agent_message_chunk", "更多旧文本", nil)

		bigUpdate := []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` +
			strings.Repeat("U", acpMaxInspectBytes) + `"}},"sessionId":"s-upd"}}` + "\n")
		if rewritten, drop := s.fromAgent(bigUpdate); rewritten != nil || drop {
			t.Fatalf("oversized session/update altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		s.mu.Lock()
		sess := s.sessions["s-upd"]
		afterText, afterPrev := sess.text.String(), sess.previous
		s.mu.Unlock()
		if afterText != "" || afterPrev != "" {
			t.Fatalf("oversized session/update left stale text=%q previous=%q", afterText, afterPrev)
		}

		// Subsequent normal chunk + normal end_turn must still finish cleanly with only fresh text.
		updateACP(t, s, "s-upd", "agent_message_chunk", "改完了，要提交吗？", nil)
		responseACP(t, s, 20, "end_turn")
		awaitACP(t, "prediction after oversized session/update", func() bool {
			return len(recordsOfKind(f.events(t), "prediction")) == 1
		})
		stops := recordsOfKind(f.events(t), "stop")
		if len(stops) != 1 || str(stops[0]["assistant"]) != "改完了，要提交吗？" {
			t.Fatalf("unexpected stop after oversized session/update: %+v", stops)
		}
	})

	t.Run("malformed_oversized_agent_frame_does_not_mutate_state", func(t *testing.T) {
		f := newACPWireFixture(t, "继续")
		s := f.proxy
		connectACP(t, s, true, false)

		sendACPPrompt(t, s, 30, "s-bad", "查状态")
		updateACP(t, s, "s-bad", "agent_message_chunk", "保留这段文本", nil)

		badBig := []byte(`{"jsonrpc":"2.0","id":30,"result":{"blob":"` +
			strings.Repeat("X", acpMaxInspectBytes) + `"}}TRAILING_GARBAGE` + "\n")
		s.fromAgent(badBig)

		s.mu.Lock()
		_, has30 := s.pending["30"]
		curText := s.sessions["s-bad"].text.String()
		s.mu.Unlock()
		if !has30 || curText != "保留这段文本" {
			t.Fatalf("malformed oversized agent frame mutated state: has30=%v text=%q", has30, curText)
		}
	})
}
