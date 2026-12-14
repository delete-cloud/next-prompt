package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type failingClaudeWriter struct {
	buf       bytes.Buffer
	failAfter int
	writes    int
	err       error
}

func (w *failingClaudeWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > w.failAfter {
		// Simulate a partial write followed by broken pipe.
		half := len(p) / 2
		w.buf.Write(p[:half])
		return half, w.err
	}
	return w.buf.Write(p)
}

func TestClaudeShimResumedSubsliceAndCRLFDedupe(t *testing.T) {
	t.Run("contiguous_subslice_of_priorInEvents_is_not_duplicated", func(t *testing.T) {
		entries := []transcriptPrompt{
			{uuid: "p2", text: "修一下测试"},
			{uuid: "u3", text: "当前问题"},
		}
		seen := []claudeSeenTurn{{uuid: "u3", prompt: "当前问题", started: 300}}
		priorInEvents := []string{"先看日志", "修一下测试"}
		if got := extractPreSessionPrefix(entries, seen, false, priorInEvents); len(got) != 0 {
			t.Fatalf("subslice priorInEvents leaked duplicated prompt: got %v, want nil", got)
		}
	})

	t.Run("multi_item_subslice_of_priorInEvents_is_not_duplicated", func(t *testing.T) {
		entries := []transcriptPrompt{
			{uuid: "p2", text: "修一下测试"},
			{uuid: "p3", text: "跑一下 race"},
			{uuid: "u4", text: "提交吧"},
		}
		seen := []claudeSeenTurn{{uuid: "u4", prompt: "提交吧", started: 400}}
		priorInEvents := []string{"先看日志", "修一下测试", "跑一下 race"}
		if got := extractPreSessionPrefix(entries, seen, false, priorInEvents); len(got) != 0 {
			t.Fatalf("multi-item subslice leaked duplicated prompts: got %v, want nil", got)
		}
	})

	t.Run("strictly_earlier_prefix_before_priorInEvents_is_preserved", func(t *testing.T) {
		entries := []transcriptPrompt{
			{uuid: "p0", text: "最早需求"},
			{uuid: "p1", text: "先看日志"},
			{uuid: "p2", text: "修一下测试"},
			{uuid: "u3", text: "当前问题"},
		}
		seen := []claudeSeenTurn{{uuid: "u3", prompt: "当前问题", started: 300}}
		priorInEvents := []string{"先看日志", "修一下测试"}
		got := extractPreSessionPrefix(entries, seen, false, priorInEvents)
		if len(got) != 1 || got[0] != "最早需求" {
			t.Fatalf("extractPreSessionPrefix = %v, want [最早需求]", got)
		}
	})

	t.Run("long_prompt_with_CRLF_in_omitted_middle_dedupes_against_clipped_priorInEvents", func(t *testing.T) {
		rawCRLF := strings.Repeat("H", 600) + strings.Repeat("M\r\n", 1400) + strings.Repeat("T", 600)
		rawLF := strings.ReplaceAll(rawCRLF, "\r\n", "\n")
		clippedInEvents := clip(rawCRLF, 3000, 1000)

		seen := []claudeSeenTurn{{uuid: "u2", prompt: "继续", started: 200}}
		if got := extractPreSessionPrefix([]transcriptPrompt{{uuid: "p1", text: rawCRLF}, {uuid: "u2", text: "继续"}}, seen, false, []string{clippedInEvents}); len(got) != 0 {
			t.Fatalf("CRLF-in-omitted-middle raw transcript failed to dedupe against clipped priorInEvents: len=%d", len(got))
		}
		if got := extractPreSessionPrefix([]transcriptPrompt{{uuid: "p1", text: rawLF}, {uuid: "u2", text: "继续"}}, seen, false, []string{clippedInEvents}); len(got) != 0 {
			t.Fatalf("LF transcript failed to dedupe against CRLF-clipped priorInEvents: len=%d", len(got))
		}
	})
}

func TestClaudeShimWriteIntegrityOnOutputError(t *testing.T) {
	t.Run("writeOutput_failure_closes_output_and_blocks_deliver_and_further_writes", func(t *testing.T) {
		a := scratchApp(t)
		writeErr := errors.New("broken pipe")
		w := &failingClaudeWriter{failAfter: 0, err: writeErr}
		shim := newClaudeShim(a, "S", w, record{"host": "lody"})
		t.Cleanup(shim.cancel)

		turn := &claudeTurn{prompt: "跑测试", sid: "S", uuid: "u1"}
		shim.state.Lock()
		shim.latest = turn
		shim.state.Unlock()

		// writeOutput hits a partial write error on a newline-terminated frame.
		err := shim.writeOutput(claudeLine(t, record{"type": "assistant", "session_id": "S", "message": record{"content": "done"}}))
		if !errors.Is(err, writeErr) {
			t.Fatalf("writeOutput err = %v, want %v", err, writeErr)
		}
		writesAfterFail := w.writes

		// Racing deliver() MUST NOT inject after a failed write (boundary & inject must be false).
		delivered, err := shim.deliver(turn, "S", "继续")
		if delivered || err != nil {
			t.Fatalf("deliver after writeOutput error = (%v, %v), want (false, nil)", delivered, err)
		}
		if w.writes != writesAfterFail {
			t.Fatalf("deliver wrote to output after writeOutput error (writes %d -> %d)", writesAfterFail, w.writes)
		}

		// Subsequent writeOutput MUST immediately return the stored error without writing again.
		err = shim.writeOutput(claudeLine(t, record{"type": "system", "subtype": "init", "session_id": "S"}))
		if !errors.Is(err, writeErr) {
			t.Fatalf("second writeOutput err = %v, want %v", err, writeErr)
		}
		if w.writes != writesAfterFail {
			t.Fatalf("second writeOutput wrote to closed output (writes %d -> %d)", writesAfterFail, w.writes)
		}
	})

	t.Run("deliver_failure_closes_output_and_blocks_subsequent_writeOutput", func(t *testing.T) {
		a := scratchApp(t)
		writeErr := errors.New("broken pipe on deliver")
		w := &failingClaudeWriter{failAfter: 0, err: writeErr}
		shim := newClaudeShim(a, "S", w, record{"host": "lody"})
		t.Cleanup(shim.cancel)

		var notified error
		shim.onOutputErr = func(err error) { notified = err }

		turn := &claudeTurn{prompt: "跑测试", sid: "S", uuid: "u1"}
		shim.state.Lock()
		shim.latest = turn
		shim.state.Unlock()

		delivered, err := shim.deliver(turn, "S", "继续")
		if delivered || !errors.Is(err, writeErr) {
			t.Fatalf("deliver = (%v, %v), want (false, %v)", delivered, err, writeErr)
		}
		if !errors.Is(notified, writeErr) {
			t.Fatalf("onOutputErr got %v, want %v", notified, writeErr)
		}
		writesAfterFail := w.writes

		// Subsequent writeOutput MUST NOT write another frame onto the corrupted stream.
		err = shim.writeOutput(claudeLine(t, record{"type": "assistant", "session_id": "S", "message": record{"content": "next frame"}}))
		if !errors.Is(err, writeErr) {
			t.Fatalf("writeOutput after deliver failure = %v, want %v", err, writeErr)
		}
		if w.writes != writesAfterFail {
			t.Fatalf("writeOutput wrote after deliver failure (writes %d -> %d)", writesAfterFail, w.writes)
		}
	})
}

func TestClaudeShimNativeDeliveredTracking(t *testing.T) {
	t.Run("shadow_forwarded_records_delivered_true", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "一起改掉", false)
		writePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"shadow"}}`)
		f.turn(t, "u1")
		f.native(t)
		f.shim.workers.Wait()

		events, err := f.app.events(0)
		if err != nil {
			t.Fatal(err)
		}
		alts := recordsOfKind(events, "prediction_alt")
		if len(alts) != 1 {
			t.Fatalf("expected 1 prediction_alt, got %d: %v", len(alts), alts)
		}
		if alts[0]["delivered"] != true {
			t.Fatalf("shadow forwarded prediction_alt delivered = %#v, want true", alts[0]["delivered"])
		}
	})

	t.Run("override_suppressed_records_delivered_false", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "一起改掉", false)
		writePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"override"}}`)
		f.turn(t, "u1")
		f.native(t)
		f.shim.workers.Wait()

		events, err := f.app.events(0)
		if err != nil {
			t.Fatal(err)
		}
		alts := recordsOfKind(events, "prediction_alt")
		if len(alts) != 1 {
			t.Fatalf("expected 1 prediction_alt, got %d: %v", len(alts), alts)
		}
		if alts[0]["delivered"] != false {
			t.Fatalf("override suppressed prediction_alt delivered = %#v, want false", alts[0]["delivered"])
		}
	})

	t.Run("shadow_stale_turn_records_delivered_false", func(t *testing.T) {
		f := newClaudeFixture(t)
		newPolicyModel(t, "一起改掉", false)
		writePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"shadow"}}`)
		f.turn(t, "u1")
		// User starts a second turn before native prompt_suggestion arrives for u1.
		f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S", "uuid": "u2", "message": record{"content": "换一个"}}))
		f.native(t)
		f.shim.workers.Wait()

		if got := f.suggestions(t); len(got) != 0 {
			t.Fatalf("stale native suggestion should not be forwarded, got %v", got)
		}
		events, err := f.app.events(0)
		if err != nil {
			t.Fatal(err)
		}
		alts := recordsOfKind(events, "prediction_alt")
		if len(alts) != 1 {
			t.Fatalf("expected 1 prediction_alt, got %d: %v", len(alts), alts)
		}
		if alts[0]["delivered"] != false {
			t.Fatalf("stale shadow prediction_alt delivered = %#v, want false", alts[0]["delivered"])
		}
	})
}

func TestClaudeShimToolUseAndThinkingDoNotWipeAssistant(t *testing.T) {
	f := newClaudeFixture(t)
	newPolicyModel(t, "继续", false)
	f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S", "uuid": "u1", "message": record{"content": "跑测试"}}))
	for _, msg := range []record{
		{"type": "assistant", "session_id": "S", "message": record{"content": []record{{"type": "text", "text": "已修复并验证。"}}}},
		{"type": "assistant", "session_id": "S", "message": record{"content": []record{{"type": "tool_use", "name": "Bash", "input": record{"cmd": "go test"}}}}},
		{"type": "assistant", "session_id": "S", "message": record{"content": []record{{"type": "thinking", "thinking": "checking state"}}}},
		{"type": "result", "subtype": "success", "session_id": "S", "user_message_uuids": []string{"u1"}},
	} {
		if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
			t.Fatal(err)
		}
	}
	f.shim.workers.Wait()

	events, err := f.app.events(0)
	if err != nil {
		t.Fatal(err)
	}
	stops := recordsOfKind(events, "stop")
	if len(stops) != 1 {
		t.Fatalf("expected 1 stop event, got %d", len(stops))
	}
	if stops[0]["assistant"] != "已修复并验证。" {
		t.Fatalf("stop assistant = %q, want %q (tool_use/thinking wiped fallback)", stops[0]["assistant"], "已修复并验证。")
	}
}

func TestClaudeRealEnvShadowFallback(t *testing.T) {
	dir := t.TempDir()
	binName := "fake-claude"
	if runtime.GOOS == "windows" {
		binName = "fake-claude.cmd"
	}
	binPath := filepath.Join(dir, binName)
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	realBin, err := filepath.EvalSymlinks(binPath)
	if err != nil {
		t.Fatal(err)
	}
	realBin, err = filepath.Abs(realBin)
	if err != nil {
		t.Fatal(err)
	}

	a := scratchApp(t)
	t.Setenv("NEXT_PROMPT_CLAUDE_REAL", "")
	t.Setenv("NP_SHADOW_CLAUDE_REAL", binPath)
	if got := a.realClaude(nil); got != realBin {
		t.Fatalf("realClaude with NP_SHADOW_CLAUDE_REAL = %q, want %q", got, realBin)
	}

	// Canonical np-claude / claude-np launchers must never be selected as the real Claude binary.
	for _, selfName := range []string{"np-claude", "np-claude.cmd", "claude-np.cmd"} {
		if runtime.GOOS == "windows" && !strings.HasSuffix(selfName, ".cmd") {
			continue
		}
		p := filepath.Join(dir, selfName)
		if err := os.WriteFile(p, []byte("not-a-launcher-header\n"), 0755); err != nil {
			t.Fatal(err)
		}
		if got := realClaudeExecutable(p, nil); got != "" {
			t.Errorf("realClaudeExecutable(%q) = %q, want empty", selfName, got)
		}
	}
}
