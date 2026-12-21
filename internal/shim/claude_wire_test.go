package shim

import (
	"bytes"
	"encoding/json"
	"errors"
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

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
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
		entries := []engine.TranscriptPrompt{
			{UUID: "p2", Text: "修一下测试"},
			{UUID: "u3", Text: "当前问题"},
		}
		seen := []claudeSeenTurn{{uuid: "u3", prompt: "当前问题", started: 300}}
		priorInEvents := []string{"先看日志", "修一下测试"}
		if got := extractPreSessionPrefix(entries, seen, false, priorInEvents); len(got) != 0 {
			t.Fatalf("subslice priorInEvents leaked duplicated prompt: got %v, want nil", got)
		}
	})

	t.Run("multi_item_subslice_of_priorInEvents_is_not_duplicated", func(t *testing.T) {
		entries := []engine.TranscriptPrompt{
			{UUID: "p2", Text: "修一下测试"},
			{UUID: "p3", Text: "跑一下 race"},
			{UUID: "u4", Text: "提交吧"},
		}
		seen := []claudeSeenTurn{{uuid: "u4", prompt: "提交吧", started: 400}}
		priorInEvents := []string{"先看日志", "修一下测试", "跑一下 race"}
		if got := extractPreSessionPrefix(entries, seen, false, priorInEvents); len(got) != 0 {
			t.Fatalf("multi-item subslice leaked duplicated prompts: got %v, want nil", got)
		}
	})

	t.Run("strictly_earlier_prefix_before_priorInEvents_is_preserved", func(t *testing.T) {
		entries := []engine.TranscriptPrompt{
			{UUID: "p0", Text: "最早需求"},
			{UUID: "p1", Text: "先看日志"},
			{UUID: "p2", Text: "修一下测试"},
			{UUID: "u3", Text: "当前问题"},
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
		clippedInEvents := engine.Clip(rawCRLF, 3000, 1000)

		seen := []claudeSeenTurn{{uuid: "u2", prompt: "继续", started: 200}}
		if got := extractPreSessionPrefix([]engine.TranscriptPrompt{{UUID: "p1", Text: rawCRLF}, {UUID: "u2", Text: "继续"}}, seen, false, []string{clippedInEvents}); len(got) != 0 {
			t.Fatalf("CRLF-in-omitted-middle raw transcript failed to dedupe against clipped priorInEvents: len=%d", len(got))
		}
		if got := extractPreSessionPrefix([]engine.TranscriptPrompt{{UUID: "p1", Text: rawLF}, {UUID: "u2", Text: "继续"}}, seen, false, []string{clippedInEvents}); len(got) != 0 {
			t.Fatalf("LF transcript failed to dedupe against CRLF-clipped priorInEvents: len=%d", len(got))
		}
	})
}

func TestClaudeShimWriteIntegrityOnOutputError(t *testing.T) {
	t.Run("writeOutput_failure_closes_output_and_blocks_deliver_and_further_writes", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		writeErr := errors.New("broken pipe")
		w := &failingClaudeWriter{failAfter: 0, err: writeErr}
		shim := newClaudeShim(a, "S", w, store.Record{"host": "lody"})
		t.Cleanup(shim.cancel)

		turn := &claudeTurn{prompt: "跑测试", sid: "S", uuid: "u1"}
		shim.state.Lock()
		shim.latest = turn
		shim.state.Unlock()

		// writeOutput hits a partial write error on a newline-terminated frame.
		err := shim.writeOutput(claudeLine(t, store.Record{"type": "assistant", "session_id": "S", "message": store.Record{"content": "done"}}))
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
		err = shim.writeOutput(claudeLine(t, store.Record{"type": "system", "subtype": "init", "session_id": "S"}))
		if !errors.Is(err, writeErr) {
			t.Fatalf("second writeOutput err = %v, want %v", err, writeErr)
		}
		if w.writes != writesAfterFail {
			t.Fatalf("second writeOutput wrote to closed output (writes %d -> %d)", writesAfterFail, w.writes)
		}
	})

	t.Run("deliver_failure_closes_output_and_blocks_subsequent_writeOutput", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		writeErr := errors.New("broken pipe on deliver")
		w := &failingClaudeWriter{failAfter: 0, err: writeErr}
		shim := newClaudeShim(a, "S", w, store.Record{"host": "lody"})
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
		err = shim.writeOutput(claudeLine(t, store.Record{"type": "assistant", "session_id": "S", "message": store.Record{"content": "next frame"}}))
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
		testutil.NewPolicyModel(t, "一起改掉", false)
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"shadow"}}`)
		f.turn(t, "u1")
		f.native(t)
		f.shim.workers.Wait()

		events, err := f.app.Events(0)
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
		testutil.NewPolicyModel(t, "一起改掉", false)
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"override"}}`)
		f.turn(t, "u1")
		f.native(t)
		f.shim.workers.Wait()

		events, err := f.app.Events(0)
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
		testutil.NewPolicyModel(t, "一起改掉", false)
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"shadow"}}`)
		f.turn(t, "u1")
		// User starts a second turn before native prompt_suggestion arrives for u1.
		f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S", "uuid": "u2", "message": store.Record{"content": "换一个"}}))
		f.native(t)
		f.shim.workers.Wait()

		if got := f.suggestions(t); len(got) != 0 {
			t.Fatalf("stale native suggestion should not be forwarded, got %v", got)
		}
		events, err := f.app.Events(0)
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
	testutil.NewPolicyModel(t, "继续", false)
	f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S", "uuid": "u1", "message": store.Record{"content": "跑测试"}}))
	for _, msg := range []store.Record{
		{"type": "assistant", "session_id": "S", "message": store.Record{"content": []store.Record{{"type": "text", "text": "已修复并验证。"}}}},
		{"type": "assistant", "session_id": "S", "message": store.Record{"content": []store.Record{{"type": "tool_use", "name": "Bash", "input": store.Record{"cmd": "go test"}}}}},
		{"type": "assistant", "session_id": "S", "message": store.Record{"content": []store.Record{{"type": "thinking", "thinking": "checking state"}}}},
		{"type": "result", "subtype": "success", "session_id": "S", "user_message_uuids": []string{"u1"}},
	} {
		if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
			t.Fatal(err)
		}
	}
	f.shim.workers.Wait()

	events, err := f.app.Events(0)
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

	a := testutil.ScratchApp(t)
	t.Setenv("NEXT_PROMPT_CLAUDE_REAL", "")
	t.Setenv("NP_SHADOW_CLAUDE_REAL", binPath)
	if got := realClaude(a, nil); got != realBin {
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

func TestAuditR2_ClaudeOversizedTurnQueueCorrelation(t *testing.T) {
	t.Run("oversized_user_does_not_steal_subsequent_normal_turn", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "推吧", false)

		// Turn B: oversized user message (uuid u-big).
		oversizedB := []byte(`{"type":"user","session_id":"S","uuid":"u-big","message":{"content":[{"type":"image","data":"` +
			strings.Repeat("X", acpMaxInspectBytes) + `"}]}}` + "\n")
		f.shim.readInput(oversizedB)

		// Turn C: normal user message queued before B's result arrives.
		f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S", "uuid": "u-normal", "message": store.Record{"content": "跑测试"}}))

		// B's result arrives (even without matching UUID or with u-big): must pop B only, leaving C intact.
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "大图看完了。", "user_message_uuids": []string{"u-big"},
		})); err != nil {
			t.Fatal(err)
		}
		// Now C's assistant + result arrive: must record and predict for C.
		for _, msg := range []store.Record{
			{"type": "assistant", "session_id": "S", "message": store.Record{"content": []store.Record{{"type": "text", "text": "测试全绿。"}}}},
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
		stops := recordsOfKind(func() []store.Record { ev, _ := f.app.Events(0); return ev }(), "stop")
		if len(stops) != 1 || store.Str(stops[0]["assistant"]) != "测试全绿。" {
			t.Fatalf("expected only C's stop recorded, got %+v", stops)
		}
	})

	t.Run("oversized_result_retires_pending_and_clears_assistant", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "继续", false)
		f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S", "uuid": "u1", "message": store.Record{"content": "打印大日志"}}))
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "assistant", "session_id": "S", "message": store.Record{"content": []store.Record{{"type": "text", "text": "旧助手文本"}}},
		})); err != nil {
			t.Fatal(err)
		}
		bigResult := []byte(`{"type":"result","subtype":"success","session_id":"S","user_message_uuids":["u1"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}` + "\n")
		if err := f.shim.writeOutput(bigResult); err != nil {
			t.Fatal(err)
		}
		// Turn 2 without UUIDs must match Turn 2 (not stale Turn 1) and must not inherit "旧助手文本".
		f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S", "message": store.Record{"content": "下一步"}}))
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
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

func TestAuditR3_ClaudeOversizedUserBeforeInitWritesNoEvents(t *testing.T) {
	f := newClaudeFixture(t)
	testutil.NewPolicyModel(t, "继续", false)

	// Oversized user arrives before system/init (so s.sid is still empty).
	oversized := []byte(`{"type":"user","uuid":"u-pre-init","message":{"content":[{"type":"image","data":"` +
		strings.Repeat("P", acpMaxInspectBytes) + `"}]}}` + "\n")
	f.shim.readInput(oversized)

	// system/init arrives: must NOT call turnStarted on the oversized placeholder (which had started=0).
	if err := f.shim.writeOutput(claudeLine(t, store.Record{
		"type": "system", "subtype": "init", "session_id": "S-pre", "cwd": f.shim.cwd,
	})); err != nil {
		t.Fatal(err)
	}
	if err := f.shim.writeOutput(claudeLine(t, store.Record{
		"type": "result", "subtype": "success", "session_id": "S-pre", "result": "ok", "user_message_uuids": []string{"u-pre-init"},
	})); err != nil {
		t.Fatal(err)
	}
	f.shim.workers.Wait()
	if events, err := f.app.Events(0); err != nil || len(events) != 0 {
		t.Fatalf("expected 0 events for oversized user before system/init, got err=%v events=%+v", err, events)
	}
}

func TestAuditR3_ClaudeMalformedOversizedFramesDoNotMutatePending(t *testing.T) {
	t.Run("malformed_oversized_user_does_not_push_phantom_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "推吧", false)

		// Malformed oversized user frame with trailing garbage after closing brace.
		badUser := []byte(`{"type":"user","session_id":"S","uuid":"u-bad","message":{"content":"` +
			strings.Repeat("X", acpMaxInspectBytes) + `"}}TRAILING_GARBAGE` + "\n")
		f.shim.readInput(badUser)

		// Subsequent normal turn must still be at pending[0] and produce a prediction.
		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S", "message": store.Record{"content": "跑一下测试"},
		}))
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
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
		testutil.NewPolicyModel(t, "继续", false)

		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S", "uuid": "u-real", "message": store.Record{"content": "修 bug"},
		}))
		// Malformed oversized result frame with trailing garbage must not pop u-real from pending.
		badResult := []byte(`{"type":"result","subtype":"success","session_id":"S","user_message_uuids":["u-real"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}TRAILING_GARBAGE` + "\n")
		if err := f.shim.writeOutput(badResult); err != nil {
			t.Fatal(err)
		}
		// Real result for u-real arrives afterwards and must still match pending turn u-real.
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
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
	if err := os.WriteFile(f.app.Path("config.json"), []byte(cfgJSON), 0600); err != nil {
		t.Fatal(err)
	}

	// Place a 1-turn Claude transcript file in ~/.claude/projects/proj/S.jsonl (mirroring live Claude Code).
	txDir := filepath.Join(f.app.Home, ".claude", "projects", "proj")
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
		f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S", "uuid": uuid, "message": store.Record{"content": prompt}}))
		for _, msg := range []store.Record{
			{"type": "assistant", "session_id": "S", "message": store.Record{"content": []store.Record{{"type": "text", "text": reply}}}},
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
	claudeTranscriptEntries = func(path, source string) ([]engine.TranscriptPrompt, string, error) {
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

	events, err := f.app.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	preds := recordsOfKind(events, "prediction")
	if len(preds) != 3 {
		t.Fatalf("expected 3 predictions, got %d: %+v", len(preds), preds)
	}
	a1, a2, a3 := store.Str(preds[0]["prefix_anchor"]), store.Str(preds[1]["prefix_anchor"]), store.Str(preds[2]["prefix_anchor"])
	if a1 == "" || a1 != a2 || a2 != a3 {
		t.Fatalf("claude-np Turn 1 -> 2 -> 3 changed prefix_anchor: %q -> %q -> %q", a1, a2, a3)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		testutil.AssertAbsent(t, f.app, "errors.log")
	}

	// Resumed session in a fresh shim: Turn 1 must load prior prompts from transcript.
	f2 := newClaudeFixture(t)
	if err := os.WriteFile(f2.app.Path("config.json"), []byte(cfgJSON), 0600); err != nil {
		t.Fatal(err)
	}
	resDir := filepath.Join(f2.app.Home, ".claude", "projects", "proj")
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
	f2.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S-resumed", "uuid": "r1", "message": store.Record{"content": "恢复后第一问"}}))
	for _, msg := range []store.Record{
		{"type": "assistant", "session_id": "S-resumed", "message": store.Record{"content": []store.Record{{"type": "text", "text": "好了。"}}}},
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
	if !strings.Contains(gotBodies[0], "恢复前问题B") || strings.Contains(gotBodies[0], "恢复前问题A") {
		t.Fatalf("resumed claude-np Turn 1 should load only last ContextMinTurns-1 prior prompt (恢复前问题B): %s", gotBodies[0])
	}
}

func extractChatUserContent(t *testing.T, rawBody string) string {
	t.Helper()
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(rawBody), &req); err != nil {
		t.Fatalf("decode chat request body: %v\nraw: %s", err, rawBody)
	}
	if len(req.Messages) < 2 {
		t.Fatalf("unexpected chat messages count: %d", len(req.Messages))
	}
	return req.Messages[1].Content
}

func TestV019ResumedClaudeShimPreservesPrefixAnchorAcrossTurns(t *testing.T) {
	runCase := func(t *testing.T, name string, txLines []string, turns [][3]string, wantPriors []string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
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
			if err := os.WriteFile(f.app.Path("config.json"), []byte(cfgJSON), 0600); err != nil {
				t.Fatal(err)
			}

			txDir := filepath.Join(f.app.Home, ".claude", "projects", "proj")
			if err := os.MkdirAll(txDir, 0700); err != nil {
				t.Fatal(err)
			}
			txPath := filepath.Join(txDir, "S-resumed.jsonl")
			if err := os.WriteFile(txPath, []byte(strings.Join(txLines, "\n")+"\n"), 0600); err != nil {
				t.Fatal(err)
			}

			var scanCalls atomic.Int32
			origTx := claudeTranscriptEntries
			claudeTranscriptEntries = func(path, source string) ([]engine.TranscriptPrompt, string, error) {
				scanCalls.Add(1)
				return origTx(path, source)
			}
			t.Cleanup(func() { claudeTranscriptEntries = origTx })

			for _, turn := range turns {
				uuid, prompt, reply := turn[0], turn[1], turn[2]
				f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S-resumed", "uuid": uuid, "message": store.Record{"content": prompt}}))
				for _, msg := range []store.Record{
					{"type": "assistant", "session_id": "S-resumed", "message": store.Record{"content": []store.Record{{"type": "text", "text": reply}}}},
					{"type": "result", "subtype": "success", "session_id": "S-resumed", "result": reply, "user_message_uuids": []string{uuid}},
				} {
					if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
						t.Fatal(err)
					}
				}
				f.shim.workers.Wait()
			}

			if got := scanCalls.Load(); got != 1 {
				t.Fatalf("resumed session scanned transcript %d times across %d turns, want 1", got, len(turns))
			}
			// Verify pre-scan seenTurns tracking was released and stays empty after caching.
			f.shim.state.Lock()
			seenLeft := len(f.shim.seenTurns["S-resumed"])
			seenDone := f.shim.seenDone["S-resumed"]
			f.shim.state.Unlock()
			if seenLeft != 0 || !seenDone {
				t.Fatalf("seenTurns not released after caching: seenLeft=%d seenDone=%v", seenLeft, seenDone)
			}
			events, err := f.app.Events(0)
			if err != nil {
				t.Fatal(err)
			}
			preds := recordsOfKind(events, "prediction")
			if len(preds) != len(turns) {
				t.Fatalf("expected %d predictions, got %d: %+v", len(turns), len(preds), preds)
			}
			anchor0 := store.Str(preds[0]["prefix_anchor"])
			if anchor0 == "" {
				t.Fatal("Turn 1 produced empty prefix_anchor")
			}
			for i := 1; i < len(preds); i++ {
				if got := store.Str(preds[i]["prefix_anchor"]); got != anchor0 {
					t.Fatalf("turn %d changed prefix_anchor: %q -> %q", i+1, anchor0, got)
				}
			}
			mu.Lock()
			gotBodies := append([]string(nil), bodies...)
			mu.Unlock()
			if len(gotBodies) != len(turns) {
				t.Fatalf("expected %d LLM calls, got %d", len(turns), len(gotBodies))
			}
			for i, body := range gotBodies {
				content := extractChatUserContent(t, body)
				for _, prior := range wantPriors {
					if !strings.Contains(content, prior) {
						t.Errorf("turn %d request lost resumed transcript prior %q\ncontent:\n%s", i+1, prior, content)
					}
				}
			}
		})
	}

	threeTurns := [][3]string{
		{"r1", "恢复后第一问", "第一问回复。"},
		{"r2", "恢复后第二问", "第二问回复。"},
		{"r3", "恢复后第三问", "第三问回复。"},
	}
	runCase(t, "flushed_transcript_includes_turn1", []string{
		`{"type":"user","uuid":"p1","message":{"content":"恢复前问题A"}}`,
		`{"type":"user","uuid":"p2","message":{"content":"恢复前问题B"}}`,
		`{"type":"user","uuid":"r1","message":{"content":"恢复后第一问"}}`,
	}, threeTurns, []string{"恢复前问题B"})
	runCase(t, "lagged_transcript_omits_turn1", []string{
		`{"type":"user","uuid":"p1","message":{"content":"恢复前问题A"}}`,
		`{"type":"user","uuid":"p2","message":{"content":"恢复前问题B"}}`,
	}, threeTurns, []string{"恢复前问题B"})
	runCase(t, "repeated_prompt_resumed_keeps_prior_on_turn2_and_turn3", []string{
		`{"type":"user","message":{"content":"继续"}}`,
		`{"type":"user","message":{"content":"继续"}}`,
	}, [][3]string{
		{"r1", "继续", "第一问回复。"},
		{"r2", "继续", "第二问回复。"},
		{"r3", "继续", "第三问回复。"},
	}, []string{"<turn>\nUSER: 继续\n</turn>"})
}

func TestV019ClaudeShimOverlappingTurnDoesNotLeakFuturePrompt(t *testing.T) {
	runOverlap := func(t *testing.T, name string, withUUIDs bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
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
			if err := os.WriteFile(f.app.Path("config.json"), []byte(cfgJSON), 0600); err != nil {
				t.Fatal(err)
			}

			txDir := filepath.Join(f.app.Home, ".claude", "projects", "proj")
			if err := os.MkdirAll(txDir, 0700); err != nil {
				t.Fatal(err)
			}
			txPath := filepath.Join(txDir, "S-overlap.jsonl")
			// Start with [A, B, C] on disk; pause Turn 1's transcript scan until Turn 2 ("FUTURE_D")
			// has both entered readInput AND been appended to the transcript file on disk.
			writeTx := func(includeD bool) {
				t.Helper()
				lines := []string{
					`{"type":"user","message":{"content":"历史A"}}`,
					`{"type":"user","message":{"content":"历史B"}}`,
					`{"type":"user","message":{"content":"当前C"}}`,
				}
				if withUUIDs {
					lines = []string{
						`{"type":"user","uuid":"p1","message":{"content":"历史A"}}`,
						`{"type":"user","uuid":"p2","message":{"content":"历史B"}}`,
						`{"type":"user","uuid":"u1","message":{"content":"当前C"}}`,
					}
				}
				if includeD {
					if withUUIDs {
						lines = append(lines, `{"type":"user","uuid":"u2","message":{"content":"FUTURE_D"}}`)
					} else {
						lines = append(lines, `{"type":"user","message":{"content":"FUTURE_D"}}`)
					}
				}
				if err := os.WriteFile(txPath, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeTx(false)

			scanEntered := make(chan struct{})
			releaseScan := make(chan struct{})
			var scanCalls atomic.Int32
			origTx := claudeTranscriptEntries
			claudeTranscriptEntries = func(path, source string) ([]engine.TranscriptPrompt, string, error) {
				if scanCalls.Add(1) == 1 {
					close(scanEntered)
					<-releaseScan
				}
				return origTx(path, source)
			}
			t.Cleanup(func() { claudeTranscriptEntries = origTx })

			// Turn 1 completes -> predict goroutine enters claudeTranscriptHistory and pauses.
			f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S-overlap", "uuid": "u1", "message": store.Record{"content": "当前C"}}))
			for _, msg := range []store.Record{
				{"type": "assistant", "session_id": "S-overlap", "message": store.Record{"content": []store.Record{{"type": "text", "text": "回复C。"}}}},
				{"type": "result", "subtype": "success", "session_id": "S-overlap", "result": "回复C。", "user_message_uuids": []string{"u1"}},
			} {
				if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
					t.Fatal(err)
				}
			}
			<-scanEntered

			// Turn 2 arrives and hits disk BEFORE Turn 1's scan runs!
			f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S-overlap", "uuid": "u2", "message": store.Record{"content": "FUTURE_D"}}))
			writeTx(true)
			close(releaseScan)
			f.shim.workers.Wait()

			// Finish Turn 2 cleanly.
			for _, msg := range []store.Record{
				{"type": "assistant", "session_id": "S-overlap", "message": store.Record{"content": []store.Record{{"type": "text", "text": "回复D。"}}}},
				{"type": "result", "subtype": "success", "session_id": "S-overlap", "result": "回复D。", "user_message_uuids": []string{"u2"}},
			} {
				if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
					t.Fatal(err)
				}
			}
			f.shim.workers.Wait()

			if got := scanCalls.Load(); got != 1 {
				t.Fatalf("expected exactly 1 transcript scan, got %d", got)
			}
			mu.Lock()
			gotBodies := append([]string(nil), bodies...)
			mu.Unlock()
			if len(gotBodies) != 2 {
				t.Fatalf("expected 2 LLM requests, got %d", len(gotBodies))
			}
			// Turn 1's ENTIRE model request (including <style_samples> and <turn> blocks) MUST NOT
			// contain FUTURE_D, even when fewer than 5 frozen style samples exist.
			turn1Content := extractChatUserContent(t, gotBodies[0])
			if strings.Contains(turn1Content, "FUTURE_D") || strings.Contains(gotBodies[0], "FUTURE_D") {
				t.Fatalf("future Turn 2 prompt leaked into Turn 1 model request:\n%s", turn1Content)
			}
			for _, want := range []string{"USER: 历史B", "USER: 当前C"} {
				if !strings.Contains(turn1Content, want) {
					t.Errorf("Turn 1 request missing %q:\n%s", want, turn1Content)
				}
			}
			// Cached prefix must be strictly the last ContextMinTurns-1 pre-session prompt ([历史B]),
			// never contaminated by 历史A (outside window), 当前C, or FUTURE_D.
			f.shim.transcriptMu.Lock()
			cached := append([]string(nil), f.shim.transcriptPrefix["S-overlap"]...)
			f.shim.transcriptMu.Unlock()
			if len(cached) != 1 || cached[0] != "历史B" {
				t.Fatalf("cached pre-session prefix contaminated: got %v, want [历史B]", cached)
			}
			// Turn 1 and Turn 2 predictions must share the exact same prefix_anchor.
			events, err := f.app.Events(0)
			if err != nil {
				t.Fatal(err)
			}
			preds := recordsOfKind(events, "prediction")
			if len(preds) != 2 {
				t.Fatalf("expected 2 predictions, got %d", len(preds))
			}
			if store.Str(preds[0]["prefix_anchor"]) == "" || store.Str(preds[0]["prefix_anchor"]) != store.Str(preds[1]["prefix_anchor"]) {
				t.Fatalf("overlapping Turn 1 -> Turn 2 changed prefix_anchor: %q -> %q", preds[0]["prefix_anchor"], preds[1]["prefix_anchor"])
			}
		})
	}

	runOverlap(t, "with_uuids", true)
	runOverlap(t, "without_uuids_via_seen_sequence", false)

	t.Run("truncated_600kb_tail_discards_ambiguous_future_prompt", func(t *testing.T) {
		seen := []claudeSeenTurn{
			{uuid: "u1", prompt: "当前C", started: 100},
			{uuid: "u2", prompt: "FUTURE_D", started: 110},
		}
		// UUID-less truncated tail where large tool output pushed Turn 1 out, leaving only [D].
		if got := extractPreSessionPrefix([]engine.TranscriptPrompt{{Text: "FUTURE_D"}}, seen, false, nil); len(got) != 0 {
			t.Fatalf("UUID-less truncated tail cached future prompt: %v", got)
		}
		// UUID-less 5,000+-rune future prompt containing CRLF in the omitted middle segment:
		// recordSeenTurn hashes and clips the normalized prompt so transcript matching never misses it.
		hugeCRLF := strings.Repeat("F", 600) + strings.Repeat("M\r\n", 1800) + strings.Repeat("E", 600)
		fCRLF := newClaudeFixture(t)
		fCRLF.shim.state.Lock()
		fCRLF.shim.recordSeenTurn(&claudeTurn{prompt: "当前C", started: 100}, "S-crlf")
		fCRLF.shim.recordSeenTurn(&claudeTurn{prompt: hugeCRLF, started: 110}, "S-crlf")
		seenHuge := append([]claudeSeenTurn(nil), fCRLF.shim.seenTurns["S-crlf"]...)
		fCRLF.shim.state.Unlock()
		if got := extractPreSessionPrefix([]engine.TranscriptPrompt{{Text: hugeCRLF}}, seenHuge, false, nil); len(got) != 0 {
			t.Fatalf("UUID-less 5000+-rune CRLF future prompt leaked into cached history: len=%d", len(got))
		}
		if got := extractPreSessionPrefix([]engine.TranscriptPrompt{{Text: "历史A"}, {Text: "当前C"}, {Text: hugeCRLF}}, seenHuge, false, nil); len(got) != 1 || got[0] != "历史A" {
			t.Fatalf("UUID-less 5000+-rune CRLF suffix match failed: got %v, want [历史A]", got)
		}
		// Also verify clip(normTurnPrompt(hugeCRLF), 3000, 1000) matches raw hugeCRLF via sameTurnPrompt even without promptHash.
		if !engine.SameTurnPrompt(engine.Clip(engine.NormTurnPrompt(hugeCRLF), 3000, 1000), hugeCRLF) {
			t.Fatal("sameTurnPrompt failed on 5000+-rune prompt with CRLF in omitted middle")
		}
		// Observed [C, D, C] with truncated UUID-less transcript [D, C]: [D, C] is a strictly
		// longer later-turn alignment than [C], so D must NOT be cached as pre-session history.
		seenCDC := []claudeSeenTurn{
			{prompt: "C", started: 100},
			{prompt: "D", started: 110},
			{prompt: "C", started: 120},
		}
		if got := extractPreSessionPrefix([]engine.TranscriptPrompt{{Text: "D"}, {Text: "C"}}, seenCDC, false, nil); len(got) != 0 {
			t.Fatalf("ambiguous truncated [D, C] vs seen [C, D, C] cached future D: %v", got)
		}
		// UUID-bearing truncated tail where only Turn 2's UUID remains.
		if got := extractPreSessionPrefix([]engine.TranscriptPrompt{{UUID: "p0", Text: "杂项"}, {UUID: "u2", Text: "FUTURE_D"}}, seen, false, nil); len(got) != 0 {
			t.Fatalf("UUID-bearing truncated tail failed to discard ambiguous history: %v", got)
		}
		// Truncated seenTurns ring (after >16 turns under respect) without Turn 1 UUID match discards.
		if got := extractPreSessionPrefix([]engine.TranscriptPrompt{{Text: "某旧消息"}}, seen, true, nil); len(got) != 0 {
			t.Fatalf("truncated seenTurns without UUID match should discard ambiguous prefix, got %v", got)
		}
	})

	t.Run("seenTurns_is_strictly_bounded_under_long_native_respect_sessions", func(t *testing.T) {
		f := newClaudeFixture(t)
		if err := f.app.UpdateConfig("native_suggestions", map[string]string{"claude": "respect"}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 40; i++ {
			f.shim.readInput(claudeLine(t, store.Record{
				"type": "user", "session_id": "S-respect",
				"uuid":    fmt.Sprintf("u-%d", i),
				"message": store.Record{"content": fmt.Sprintf("prompt-%d", i)},
			}))
		}
		f.shim.state.Lock()
		n := len(f.shim.seenTurns["S-respect"])
		firstUUID := ""
		if n > 0 {
			firstUUID = f.shim.seenTurns["S-respect"][0].uuid
		}
		truncated := f.shim.seenTruncated["S-respect"]
		f.shim.state.Unlock()
		if n != claudeMaxTrackedSeenTurns || firstUUID != "u-0" || !truncated {
			t.Fatalf("respect seenTurns bound broken: len=%d (want %d), firstUUID=%q, truncated=%v",
				n, claudeMaxTrackedSeenTurns, firstUUID, truncated)
		}
	})
}

func TestClaudeShimShadowNativeWriteFailureMarksUndelivered(t *testing.T) {
	f := newClaudeFixture(t)
	testutil.NewPolicyModel(t, "模型预测", false)
	if err := f.app.UpdateConfig("native_suggestions", map[string]string{"claude": "shadow"}); err != nil {
		t.Fatal(err)
	}

	f.shim.readInput(claudeLine(t, store.Record{
		"type": "user", "session_id": "S-fail", "uuid": "u1",
		"message": store.Record{"content": "跑测试"},
	}))
	if err := f.shim.writeOutput(claudeLine(t, store.Record{
		"type": "result", "subtype": "success", "session_id": "S-fail", "result": "完成了。",
		"user_message_uuids": []string{"u1"},
	})); err != nil {
		t.Fatal(err)
	}

	// Simulate broken stdout pipe right before Claude's native prompt_suggestion arrives.
	f.shim.outMu.Lock()
	f.shim.output = &failingClaudeWriter{failAfter: 0, err: errors.New("broken pipe")}
	f.shim.outMu.Unlock()

	err := f.shim.writeOutput(claudeLine(t, store.Record{
		"type": "prompt_suggestion", "session_id": "S-fail", "suggestion": "提交吧",
	}))
	if err == nil {
		t.Fatalf("expected write error for broken pipe on shadow native suggestion")
	}
	f.shim.workers.Wait()

	events, err := f.app.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	alts := recordsOfKind(events, "prediction_alt")
	if len(alts) != 1 {
		t.Fatalf("expected 1 prediction_alt event, got %+v", alts)
	}
	if store.Truthy(alts[0]["delivered"]) {
		t.Fatalf("failed shadow native write wrongly recorded delivered=true: %+v", alts[0])
	}
}

func TestClaudeShimPausedTurnStaysSuppressedAfterResume(t *testing.T) {
	t.Run("disabled_file_removed_before_result_skips_persist_and_predict", func(t *testing.T) {
		f := newClaudeFixture(t)
		model := testutil.NewPolicyModel(t, "继续", false)
		disabledPath := f.app.Path("disabled")
		if err := os.WriteFile(disabledPath, []byte("1\n"), 0600); err != nil {
			t.Fatal(err)
		}

		// Turn 1 starts while paused (next-prompt off).
		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S-pause", "uuid": "u-paused",
			"message": store.Record{"content": "暂停期间的输入"},
		}))

		// User runs `next-prompt on` BEFORE Turn 1's result frame arrives.
		if err := os.Remove(disabledPath); err != nil {
			t.Fatal(err)
		}

		for _, msg := range []store.Record{
			{"type": "assistant", "session_id": "S-pause", "message": store.Record{"content": []store.Record{{"type": "text", "text": "暂停期间的回复。"}}}},
			{"type": "result", "subtype": "success", "session_id": "S-pause", "result": "暂停期间的回复。", "user_message_uuids": []string{"u-paused"}},
		} {
			if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
				t.Fatal(err)
			}
		}
		f.shim.workers.Wait()

		if calls := model.Calls.Load(); calls != 0 {
			t.Fatalf("paused turn triggered %d predictions after resume, want 0", calls)
		}
		events, err := f.app.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 0 {
			t.Fatalf("paused turn wrote %d events after resume, want 0: %+v", len(events), events)
		}
		if got := f.suggestions(t); len(got) != 0 {
			t.Fatalf("paused turn injected suggestions after resume: %v", got)
		}
		// Verify wire passthrough stayed intact for Turn 1 frames.
		f.shim.outMu.Lock()
		wireOut := f.out.String()
		f.shim.outMu.Unlock()
		if !strings.Contains(wireOut, "暂停期间的回复。") {
			t.Fatalf("wire output missing forwarded result frame: %s", wireOut)
		}

		// Subsequent Turn 2 admitted after `on` must persist and predict normally.
		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S-pause", "uuid": "u-active",
			"message": store.Record{"content": "恢复后的正常输入"},
		}))
		for _, msg := range []store.Record{
			{"type": "assistant", "session_id": "S-pause", "message": store.Record{"content": []store.Record{{"type": "text", "text": "恢复后的回复。"}}}},
			{"type": "result", "subtype": "success", "session_id": "S-pause", "result": "恢复后的回复。", "user_message_uuids": []string{"u-active"}},
		} {
			if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
				t.Fatal(err)
			}
		}
		f.shim.workers.Wait()

		if calls := model.Calls.Load(); calls != 1 {
			t.Fatalf("active turn after resume triggered %d predictions, want 1", calls)
		}
		if got := f.suggestions(t); len(got) != 1 || got[0] != "继续" {
			t.Fatalf("active turn after resume suggestions = %v, want [继续]", got)
		}
		if kinds := strings.Join(testutil.EventKinds(t, f.app), ","); kinds != "prompt,stop,prediction" {
			t.Fatalf("events after active turn = %s, want prompt,stop,prediction", kinds)
		}
	})

	t.Run("disable_env_cleared_before_result_skips_persist_and_predict", func(t *testing.T) {
		f := newClaudeFixture(t)
		model := testutil.NewPolicyModel(t, "继续", false)
		t.Setenv("NEXT_PROMPT_DISABLE", "1")

		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S-env", "uuid": "u-env",
			"message": store.Record{"content": "禁用环境变量期间的输入"},
		}))

		t.Setenv("NEXT_PROMPT_DISABLE", "")
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "result", "subtype": "success", "session_id": "S-env", "result": "回复。",
			"user_message_uuids": []string{"u-env"},
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()

		if calls := model.Calls.Load(); calls != 0 {
			t.Fatalf("NEXT_PROMPT_DISABLE turn triggered %d predictions, want 0", calls)
		}
		if events, err := f.app.Events(0); err != nil || len(events) != 0 {
			t.Fatalf("NEXT_PROMPT_DISABLE turn wrote events err=%v events=%+v", err, events)
		}
	})

	t.Run("paused_turn_before_system_init_stays_suppressed_after_resume", func(t *testing.T) {
		f := newClaudeFixture(t)
		model := testutil.NewPolicyModel(t, "继续", false)
		disabledPath := f.app.Path("disabled")
		if err := os.WriteFile(disabledPath, []byte("1\n"), 0600); err != nil {
			t.Fatal(err)
		}

		// User frame arrives while paused and before system/init establishes s.sid.
		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "uuid": "u-pre-init",
			"message": store.Record{"content": "初始化前暂停输入"},
		}))

		if err := os.Remove(disabledPath); err != nil {
			t.Fatal(err)
		}

		for _, msg := range []store.Record{
			{"type": "system", "subtype": "init", "session_id": "S-init", "cwd": f.shim.cwd},
			{"type": "result", "subtype": "success", "session_id": "S-init", "result": "完成。", "user_message_uuids": []string{"u-pre-init"}},
		} {
			if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
				t.Fatal(err)
			}
		}
		f.shim.workers.Wait()

		if calls := model.Calls.Load(); calls != 0 {
			t.Fatalf("pre-init paused turn triggered %d predictions, want 0", calls)
		}
		if events, err := f.app.Events(0); err != nil || len(events) != 0 {
			t.Fatalf("pre-init paused turn wrote events err=%v events=%+v", err, events)
		}
	})

	t.Run("queued_paused_turn_then_active_turn_preserves_queue_alignment", func(t *testing.T) {
		f := newClaudeFixture(t)
		model := testutil.NewPolicyModel(t, "推吧", false)
		disabledPath := f.app.Path("disabled")
		if err := os.WriteFile(disabledPath, []byte("1\n"), 0600); err != nil {
			t.Fatal(err)
		}

		// Turn 1 admitted while paused (no UUID to test FIFO alignment).
		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S-queue",
			"message": store.Record{"content": "暂停输入1"},
		}))
		if err := os.Remove(disabledPath); err != nil {
			t.Fatal(err)
		}
		// Turn 2 admitted after resume while Turn 1 is still pending.
		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S-queue",
			"message": store.Record{"content": "恢复输入2"},
		}))

		// First result belongs to paused Turn 1: must pop Turn 1 silently without triggering prediction.
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "result", "subtype": "success", "session_id": "S-queue", "result": "回复1。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if calls := model.Calls.Load(); calls != 0 {
			t.Fatalf("paused Turn 1 triggered %d predictions, want 0", calls)
		}

		// Second result belongs to active Turn 2: must record stop and predict.
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "result", "subtype": "success", "session_id": "S-queue", "result": "回复2。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if calls := model.Calls.Load(); calls != 1 {
			t.Fatalf("active Turn 2 triggered %d predictions, want 1", calls)
		}
		events, err := f.app.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		prompts := recordsOfKind(events, "prompt")
		stops := recordsOfKind(events, "stop")
		if len(prompts) != 1 || prompts[0]["prompt"] != "恢复输入2" {
			t.Fatalf("expected only active Turn 2 prompt persisted, got %+v", prompts)
		}
		if len(stops) != 1 || stops[0]["assistant"] != "回复2。" {
			t.Fatalf("expected only active Turn 2 stop persisted, got %+v", stops)
		}
	})
}

func TestClaudeShimShadowUnlinkedNativeSuggestionPassthrough(t *testing.T) {
	t.Run("oversized_user_frame_under_shadow_forwards_native_suggestion", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "模型预测", false)
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"shadow"}}`)

		oversizedUser := []byte(`{"type":"user","session_id":"S","uuid":"u-big","message":{"content":[{"type":"image","data":"` +
			strings.Repeat("X", acpMaxInspectBytes) + `"}]}}` + "\n")
		f.shim.readInput(oversizedUser)
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "看完了。", "user_message_uuids": []string{"u-big"},
		})); err != nil {
			t.Fatal(err)
		}
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "prompt_suggestion", "session_id": "S", "suggestion": "原生建议-大图",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()

		if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议-大图" {
			t.Fatalf("shadow mode dropped unlinked native suggestion after oversized user: got %v", got)
		}
		events, err := f.app.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if alts := recordsOfKind(events, "prediction_alt"); len(alts) != 0 {
			t.Fatalf("unlinked shadow native suggestion should skip prediction_alt logging, got %+v", alts)
		}
	})

	t.Run("oversized_result_frame_under_shadow_forwards_native_suggestion", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "模型预测", false)
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"shadow"}}`)

		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S", "uuid": "u1", "message": store.Record{"content": "输出大结果"},
		}))
		bigResult := []byte(`{"type":"result","subtype":"success","session_id":"S","user_message_uuids":["u1"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}` + "\n")
		if err := f.shim.writeOutput(bigResult); err != nil {
			t.Fatal(err)
		}
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "prompt_suggestion", "session_id": "S", "suggestion": "原生建议-大结果",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()

		if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议-大结果" {
			t.Fatalf("shadow mode dropped unlinked native suggestion after oversized result: got %v", got)
		}
		events, err := f.app.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if alts := recordsOfKind(events, "prediction_alt"); len(alts) != 0 {
			t.Fatalf("unlinked shadow native suggestion should skip prediction_alt logging, got %+v", alts)
		}
	})

	t.Run("oversized_result_under_override_still_suppresses_native_suggestion", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "模型预测", false)
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"override"}}`)

		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S", "uuid": "u1", "message": store.Record{"content": "输出大结果"},
		}))
		bigResult := []byte(`{"type":"result","subtype":"success","session_id":"S","user_message_uuids":["u1"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}` + "\n")
		if err := f.shim.writeOutput(bigResult); err != nil {
			t.Fatal(err)
		}
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "prompt_suggestion", "session_id": "S", "suggestion": "原生建议-应抑制",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()

		if got := f.suggestions(t); len(got) != 0 {
			t.Fatalf("override mode forwarded unlinked native suggestion: got %v", got)
		}
	})

	t.Run("oversized_result_under_respect_forwards_native_suggestion", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "模型预测", false)
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"respect"}}`)

		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S", "uuid": "u1", "message": store.Record{"content": "输出大结果"},
		}))
		bigResult := []byte(`{"type":"result","subtype":"success","session_id":"S","user_message_uuids":["u1"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}` + "\n")
		if err := f.shim.writeOutput(bigResult); err != nil {
			t.Fatal(err)
		}
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "prompt_suggestion", "session_id": "S", "suggestion": "原生建议-尊重",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()

		if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议-尊重" {
			t.Fatalf("respect mode failed to forward native suggestion: got %v", got)
		}
		if events, err := f.app.Events(0); err != nil || len(events) != 0 {
			t.Fatalf("respect mode wrote events: err=%v events=%+v", err, events)
		}
	})
}
