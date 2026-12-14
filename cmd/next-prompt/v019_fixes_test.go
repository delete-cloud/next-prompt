package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestV019WindowsE2EScriptClearsLodyOverrides(t *testing.T) {
	scriptPath := filepath.Join("..", "..", ".github", "scripts", "test-windows-e2e.ps1")
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read %s: %v", scriptPath, err)
	}
	text := string(data)
	for _, envVar := range []string{
		"Env:NEXT_PROMPT_LODY_RUNTIMES",
		"Env:NEXT_PROMPT_LODY_ACP_BIN",
		"Env:NP_SHADOW_LODY_RUNTIMES",
		"Env:NP_SHADOW_LODY_ACP_BIN",
	} {
		if !strings.Contains(text, envVar) {
			t.Errorf("%s does not clear %s", scriptPath, envVar)
		}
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
			if err := os.WriteFile(f.app.path("config.json"), []byte(cfgJSON), 0600); err != nil {
				t.Fatal(err)
			}

			txDir := filepath.Join(f.app.home, ".claude", "projects", "proj")
			if err := os.MkdirAll(txDir, 0700); err != nil {
				t.Fatal(err)
			}
			txPath := filepath.Join(txDir, "S-resumed.jsonl")
			if err := os.WriteFile(txPath, []byte(strings.Join(txLines, "\n")+"\n"), 0600); err != nil {
				t.Fatal(err)
			}

			var scanCalls atomic.Int32
			origTx := claudeTranscriptEntries
			claudeTranscriptEntries = func(path, source string) ([]transcriptPrompt, string, error) {
				scanCalls.Add(1)
				return origTx(path, source)
			}
			t.Cleanup(func() { claudeTranscriptEntries = origTx })

			for _, turn := range turns {
				uuid, prompt, reply := turn[0], turn[1], turn[2]
				f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S-resumed", "uuid": uuid, "message": record{"content": prompt}}))
				for _, msg := range []record{
					{"type": "assistant", "session_id": "S-resumed", "message": record{"content": []record{{"type": "text", "text": reply}}}},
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
			events, err := f.app.events(0)
			if err != nil {
				t.Fatal(err)
			}
			preds := recordsOfKind(events, "prediction")
			if len(preds) != len(turns) {
				t.Fatalf("expected %d predictions, got %d: %+v", len(turns), len(preds), preds)
			}
			anchor0 := str(preds[0]["prefix_anchor"])
			if anchor0 == "" {
				t.Fatal("Turn 1 produced empty prefix_anchor")
			}
			for i := 1; i < len(preds); i++ {
				if got := str(preds[i]["prefix_anchor"]); got != anchor0 {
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
	}, threeTurns, []string{"恢复前问题A", "恢复前问题B"})
	runCase(t, "lagged_transcript_omits_turn1", []string{
		`{"type":"user","uuid":"p1","message":{"content":"恢复前问题A"}}`,
		`{"type":"user","uuid":"p2","message":{"content":"恢复前问题B"}}`,
	}, threeTurns, []string{"恢复前问题A", "恢复前问题B"})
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
			if err := os.WriteFile(f.app.path("config.json"), []byte(cfgJSON), 0600); err != nil {
				t.Fatal(err)
			}

			txDir := filepath.Join(f.app.home, ".claude", "projects", "proj")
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
			claudeTranscriptEntries = func(path, source string) ([]transcriptPrompt, string, error) {
				if scanCalls.Add(1) == 1 {
					close(scanEntered)
					<-releaseScan
				}
				return origTx(path, source)
			}
			t.Cleanup(func() { claudeTranscriptEntries = origTx })

			// Turn 1 completes -> predict goroutine enters claudeTranscriptHistory and pauses.
			f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S-overlap", "uuid": "u1", "message": record{"content": "当前C"}}))
			for _, msg := range []record{
				{"type": "assistant", "session_id": "S-overlap", "message": record{"content": []record{{"type": "text", "text": "回复C。"}}}},
				{"type": "result", "subtype": "success", "session_id": "S-overlap", "result": "回复C。", "user_message_uuids": []string{"u1"}},
			} {
				if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
					t.Fatal(err)
				}
			}
			<-scanEntered

			// Turn 2 arrives and hits disk BEFORE Turn 1's scan runs!
			f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S-overlap", "uuid": "u2", "message": record{"content": "FUTURE_D"}}))
			writeTx(true)
			close(releaseScan)
			f.shim.workers.Wait()

			// Finish Turn 2 cleanly.
			for _, msg := range []record{
				{"type": "assistant", "session_id": "S-overlap", "message": record{"content": []record{{"type": "text", "text": "回复D。"}}}},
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
			for _, want := range []string{"USER: 历史A", "USER: 历史B", "USER: 当前C"} {
				if !strings.Contains(turn1Content, want) {
					t.Errorf("Turn 1 request missing %q:\n%s", want, turn1Content)
				}
			}
			// Cached prefix must be strictly [历史A, 历史B], never contaminated by 当前C or FUTURE_D.
			f.shim.transcriptMu.Lock()
			cached := append([]string(nil), f.shim.transcriptPrefix["S-overlap"]...)
			f.shim.transcriptMu.Unlock()
			if len(cached) != 2 || cached[0] != "历史A" || cached[1] != "历史B" {
				t.Fatalf("cached pre-session prefix contaminated: got %v, want [历史A 历史B]", cached)
			}
			// Turn 1 and Turn 2 predictions must share the exact same prefix_anchor.
			events, err := f.app.events(0)
			if err != nil {
				t.Fatal(err)
			}
			preds := recordsOfKind(events, "prediction")
			if len(preds) != 2 {
				t.Fatalf("expected 2 predictions, got %d", len(preds))
			}
			if str(preds[0]["prefix_anchor"]) == "" || str(preds[0]["prefix_anchor"]) != str(preds[1]["prefix_anchor"]) {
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
		if got := extractPreSessionPrefix([]transcriptPrompt{{text: "FUTURE_D"}}, seen, false, nil); len(got) != 0 {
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
		if got := extractPreSessionPrefix([]transcriptPrompt{{text: hugeCRLF}}, seenHuge, false, nil); len(got) != 0 {
			t.Fatalf("UUID-less 5000+-rune CRLF future prompt leaked into cached history: len=%d", len(got))
		}
		if got := extractPreSessionPrefix([]transcriptPrompt{{text: "历史A"}, {text: "当前C"}, {text: hugeCRLF}}, seenHuge, false, nil); len(got) != 1 || got[0] != "历史A" {
			t.Fatalf("UUID-less 5000+-rune CRLF suffix match failed: got %v, want [历史A]", got)
		}
		// Also verify clip(normTurnPrompt(hugeCRLF), 3000, 1000) matches raw hugeCRLF via sameTurnPrompt even without promptHash.
		if !sameTurnPrompt(clip(normTurnPrompt(hugeCRLF), 3000, 1000), hugeCRLF) {
			t.Fatal("sameTurnPrompt failed on 5000+-rune prompt with CRLF in omitted middle")
		}
		// Observed [C, D, C] with truncated UUID-less transcript [D, C]: [D, C] is a strictly
		// longer later-turn alignment than [C], so D must NOT be cached as pre-session history.
		seenCDC := []claudeSeenTurn{
			{prompt: "C", started: 100},
			{prompt: "D", started: 110},
			{prompt: "C", started: 120},
		}
		if got := extractPreSessionPrefix([]transcriptPrompt{{text: "D"}, {text: "C"}}, seenCDC, false, nil); len(got) != 0 {
			t.Fatalf("ambiguous truncated [D, C] vs seen [C, D, C] cached future D: %v", got)
		}
		// UUID-bearing truncated tail where only Turn 2's UUID remains.
		if got := extractPreSessionPrefix([]transcriptPrompt{{uuid: "p0", text: "杂项"}, {uuid: "u2", text: "FUTURE_D"}}, seen, false, nil); len(got) != 0 {
			t.Fatalf("UUID-bearing truncated tail failed to discard ambiguous history: %v", got)
		}
		// Truncated seenTurns ring (after >16 turns under respect) without Turn 1 UUID match discards.
		if got := extractPreSessionPrefix([]transcriptPrompt{{text: "某旧消息"}}, seen, true, nil); len(got) != 0 {
			t.Fatalf("truncated seenTurns without UUID match should discard ambiguous prefix, got %v", got)
		}
	})

	t.Run("seenTurns_is_strictly_bounded_under_long_native_respect_sessions", func(t *testing.T) {
		f := newClaudeFixture(t)
		if err := f.app.updateConfig("native_suggestions", map[string]string{"claude": "respect"}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 40; i++ {
			f.shim.readInput(claudeLine(t, record{
				"type": "user", "session_id": "S-respect",
				"uuid":    fmt.Sprintf("u-%d", i),
				"message": record{"content": fmt.Sprintf("prompt-%d", i)},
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

func TestV019SameTurnPromptAndMergeTranscriptTurnsPrecision(t *testing.T) {
	t.Run("symbol_and_long_prefix_collisions_do_not_match", func(t *testing.T) {
		if sameTurnPrompt("Use C", "Use C++") {
			t.Fatal(`sameTurnPrompt("Use C", "Use C++") = true, want false`)
		}
		sharedPrefix := strings.Repeat("deploy service configuration check step ", 2) // 80 chars > 60 runes
		if sameTurnPrompt(sharedPrefix+"alpha", sharedPrefix+"beta") {
			t.Fatal("sameTurnPrompt matched distinct prompts sharing a >60-rune prefix")
		}
		if !sameTurnPrompt("Use C++", "Use C++") {
			t.Fatal("sameTurnPrompt rejected identical symbol-bearing prompts")
		}
		// 1,200-rune prompt (unclipped locally vs 500/300 worker clip).
		medPrompt := strings.Repeat("A", 520) + "MIDDLE_TEXT_DIFFERING_ONLY_BY_CLIP" + strings.Repeat("Z", 350)
		if !sameTurnPrompt(medPrompt, clip(medPrompt, 500, 300)) {
			t.Fatal("sameTurnPrompt failed to match 1200-rune prompt with startWorker 500/300 clip")
		}
		// >4,020-rune prompt (already 3000/1000-clipped in events.jsonl vs direct 500/300 clip in startWorker).
		hugePrompt := strings.Repeat("H", 600) + strings.Repeat("M", 3800) + strings.Repeat("T", 600) // 5,000 runes
		localClipped := clip(hugePrompt, 3000, 1000)
		workerClipped := clip(hugePrompt, 500, 300)
		if !sameTurnPrompt(localClipped, workerClipped) || !sameTurnPrompt(workerClipped, localClipped) {
			t.Fatalf("sameTurnPrompt failed to match >4020-rune local 3000/1000 clip with worker 500/300 clip")
		}
		differentHuge := strings.Repeat("H", 600) + strings.Repeat("M", 3801) + strings.Repeat("T", 600) // 5,001 runes
		if sameTurnPrompt(clip(differentHuge, 3000, 1000), workerClipped) {
			t.Fatal("sameTurnPrompt falsely matched >4020-rune prompts with different original lengths")
		}
	})

	t.Run("mergeTranscriptTurns_preserves_distinct_symbol_and_long_prompts", func(t *testing.T) {
		local := []contextTurn{{id: "p:100.000000000", prompt: "Use C++"}}
		merged := mergeTranscriptTurns(local, []string{"Prior setup", "Use C"})
		if len(merged) != 3 {
			t.Fatalf("expected 3 turns (Prior setup, Use C, Use C++), got %d: %+v", len(merged), merged)
		}
		if merged[1].prompt != "Use C" || merged[2].prompt != "Use C++" || merged[2].id != "p:100.000000000" {
			t.Fatalf("unexpected merged turns: %+v", merged)
		}
	})

	t.Run("mergeTranscriptTurns_does_not_duplicate_hook_sliding_window_with_repeated_prompt", func(t *testing.T) {
		turns := []contextTurn{
			{id: "p:1", prompt: "继续", assistant: "r1"},
			{id: "p:2", prompt: "修 bug", assistant: "r2"},
			{id: "p:3", prompt: "跑测试", assistant: "r3"},
			{id: "p:4", prompt: "看 diff", assistant: "r4"},
			{id: "p:5", prompt: "继续"},
		}
		sliding := []string{"修 bug", "跑测试", "看 diff", "继续"}
		merged := mergeTranscriptTurns(turns, sliding)
		if len(merged) != len(turns) {
			t.Fatalf("sliding window duplicated turns: got %d (%+v), want %d", len(merged), merged, len(turns))
		}
	})

	t.Run("resumed_prior_kept_pinned_across_midnight_even_with_repeated_prompt", func(t *testing.T) {
		beforeMidnight := time.Date(2026, 12, 11, 23, 55, 0, 0, time.Local)
		afterMidnight := time.Date(2026, 12, 12, 0, 5, 0, 0, time.Local)
		events := []record{
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86400), "sid": "prior", "prompt": "短句一"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86390), "sid": "prior", "prompt": "短句二"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86380), "sid": "prior", "prompt": "短句三"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86370), "sid": "prior", "prompt": "短句四"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86360), "sid": "prior", "prompt": "短句五"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 3600), "sid": "other", "prompt": "今天新短句"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix()), "sid": "res", "prompt": "继续"},
		}
		prior := []string{"继续"}
		stop1 := record{"kind": "stop", "ts": float64(beforeMidnight.Unix() + 10), "sid": "res", "stop_id": "st-1", "assistant": "好了"}
		p1 := buildContextPartsWithPrior(stop1, prior, events, nil, nil, "", nil)
		events = append(events, stop1, record{
			"kind": "prediction", "ts": float64(beforeMidnight.Unix() + 12), "sid": "res", "stop_id": "st-1",
			"prefix_anchor": p1.PrefixAnchor, "prefix_style_day": p1.StyleDay, "text": "继续",
		})
		events = append(events, record{"kind": "prompt", "ts": float64(afterMidnight.Unix()), "sid": "res", "prompt": "继续"})
		stop2 := record{"kind": "stop", "ts": float64(afterMidnight.Unix() + 10), "sid": "res", "stop_id": "st-2", "assistant": "都通过了"}
		p2 := buildContextPartsWithPrior(stop2, prior, events, nil, nil, "", nil)

		if p2.PrefixAnchor != p1.PrefixAnchor {
			t.Fatalf("resumed repeated-prompt Turn 1->2 changed PrefixAnchor: %q -> %q", p1.PrefixAnchor, p2.PrefixAnchor)
		}
		if p2.StyleDay != p1.StyleDay {
			t.Fatalf("resumed repeated-prompt Turn 1->2 dropped warm pin across midnight: StyleDay %.0f -> %.0f", p1.StyleDay, p2.StyleDay)
		}
		if !strings.HasPrefix(p2.CachePrefix, p1.CachePrefix+"\n\n<turn>\n") {
			t.Fatalf("resumed repeated-prompt Turn 1->2 broke append-only CachePrefix:\np1=%s\np2=%s", p1.CachePrefix, p2.CachePrefix)
		}
	})
}

func TestV019ACPOversizedLongIDAndInitializeNativeRespect(t *testing.T) {
	t.Run("255_char_and_5000_char_and_40kb_escaped_ids_correlate_across_oversized_frames", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			id      string
			rawJSON string
		}{
			{"255_char", strings.Repeat("x", 255), `"` + strings.Repeat("x", 255) + `"`},
			{"5000_char", strings.Repeat("z", 5000), `"` + strings.Repeat("z", 5000) + `"`},
			{"40kb_unicode_escaped_with_surrogate", strings.Repeat("A", 6500) + "😀\n\"", `"` + strings.Repeat(`\u0041`, 6500) + `\ud83d\ude00\n\"` + `"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wantKey := acpID(record{"id": tc.id})
				gotKey := acpIDKey([]byte(tc.rawJSON))
				if wantKey == "" || wantKey != gotKey {
					t.Fatalf("ID key mismatch for %s: acpID=%q acpIDKey=%q", tc.name, wantKey, gotKey)
				}

				f := newACPWireFixture(t, "继续")
				s := f.proxy
				connectACP(t, s, true, false)

				s.fromHost(testACPLine(t, record{"id": tc.id, "method": "session/prompt", "params": record{
					"sessionId": "s-id", "prompt": []record{{"type": "text", "text": "查大响应"}},
				}}))
				updateACP(t, s, "s-id", "agent_message_chunk", "旧流式内容", nil)

				bigResp := []byte(`{"jsonrpc":"2.0","id":` + tc.rawJSON + `,"result":{"stopReason":"end_turn","blob":"` +
					strings.Repeat("B", acpMaxInspectBytes) + `"}}` + "\n")
				if rewritten, drop := s.fromAgent(bigResp); rewritten != nil || drop {
					t.Fatalf("oversized response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
				}

				s.mu.Lock()
				pendingLen := len(s.pending)
				textLen := s.sessions["s-id"].text.Len()
				s.mu.Unlock()
				if pendingLen != 0 || textLen != 0 {
					t.Fatalf("oversized response leaked state: pendingLen=%d textLen=%d", pendingLen, textLen)
				}
			})
		}
	})

	t.Run("overlong_5000_char_initialize_id_still_respects_native_suggestions", func(t *testing.T) {
		f := newACPWireFixture(t, "应该被跳过")
		s := f.proxy

		hugeInitID := strings.Repeat("i", 5000)
		s.fromHost(testACPLine(t, record{
			"jsonrpc": "2.0", "id": hugeInitID, "method": "initialize",
			"params": record{"clientCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}}},
		}))
		// Normal-sized initialize response declaring native promptSuggestions.
		s.fromAgent(testACPLine(t, record{
			"jsonrpc": "2.0", "id": hugeInitID,
			"result": record{"agentCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}}},
		}))

		s.mu.Lock()
		hasNative, initID := s.agentHasNative, s.initID
		s.mu.Unlock()
		if !hasNative || initID != "" {
			t.Fatalf("overlong initialize ID failed to track native capability: hasNative=%v initID=%q", hasNative, initID)
		}
		sendACPPrompt(t, s, 2, "s-huge-init", "干活")
		updateACP(t, s, "s-huge-init", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if got := f.events(t); len(got) != 0 {
			t.Fatalf("expected 0 logged events under native respect with 5000-char init ID, got %d: %+v", len(got), got)
		}
	})

	t.Run("untrackable_initialize_id_fails_closed_to_native_respect", func(t *testing.T) {
		f := newACPWireFixture(t, "应该被跳过")
		s := f.proxy
		// Non-scalar JSON-RPC ID cannot be tracked; proxy must fail closed instead of overriding.
		s.fromHost(testACPLine(t, record{
			"jsonrpc": "2.0", "id": record{"weird": 1}, "method": "initialize",
			"params": record{"clientCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}}},
		}))
		sendACPPrompt(t, s, 2, "s-untrack", "干活")
		updateACP(t, s, "s-untrack", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if got := f.events(t); len(got) != 0 {
			t.Fatalf("untrackable initialize ID did not fail closed to respect: got %d events: %+v", len(got), got)
		}
	})

	t.Run("oversized_initialize_request_tracks_id_and_fails_closed_for_native", func(t *testing.T) {
		f := newACPWireFixture(t, "应该被跳过")
		s := f.proxy

		// Oversized (>2 MB) initialize REQUEST from host.
		bigReq := []byte(`{"jsonrpc":"2.0","id":77,"method":"initialize","params":{"clientCapabilities":{"_meta":{"lody":{"promptSuggestions":{"version":1}}}},"blob":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}}` + "\n")
		s.fromHost(bigReq)

		s.mu.Lock()
		inFlightInitID, inFlightPending := s.initID, s.initPending
		s.mu.Unlock()
		if inFlightInitID != "77" || !inFlightPending || !s.nativeState() {
			t.Fatalf("oversized initialize request did not record initID or fail closed: initID=%q initPending=%v native=%v",
				inFlightInitID, inFlightPending, s.nativeState())
		}

		// Agent replies with native promptSuggestions enabled.
		s.fromAgent(testACPLine(t, record{
			"jsonrpc": "2.0", "id": 77,
			"result": record{"agentCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}}},
		}))
		s.mu.Lock()
		afterInitID, afterNative := s.initID, s.agentHasNative
		s.mu.Unlock()
		if afterInitID != "" || !afterNative {
			t.Fatalf("response to oversized initialize request not correlated: initID=%q hasNative=%v", afterInitID, afterNative)
		}

		sendACPPrompt(t, s, 78, "s-big-init-req", "干活")
		updateACP(t, s, "s-big-init-req", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s, 78, "end_turn")
		s.drain()
		if got := f.events(t); len(got) != 0 {
			t.Fatalf("expected 0 events under native respect after oversized initialize request, got %d: %+v", len(got), got)
		}

		// Oversized initialize request with untrackable (non-scalar) ID also fails closed.
		f2 := newACPWireFixture(t, "应该被跳过")
		s2 := f2.proxy
		bigUntrackReq := []byte(`{"jsonrpc":"2.0","id":{"bad":1},"method":"initialize","params":{"blob":"` +
			strings.Repeat("Q", acpMaxInspectBytes) + `"}}` + "\n")
		s2.fromHost(bigUntrackReq)
		sendACPPrompt(t, s2, 79, "s-big-untrack", "干活")
		updateACP(t, s2, "s-big-untrack", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s2, 79, "end_turn")
		s2.drain()
		if got := f2.events(t); len(got) != 0 {
			t.Fatalf("untrackable oversized initialize request did not fail closed: got %d events: %+v", len(got), got)
		}

		// Deeply nested (>512 levels) valid JSON inside an oversized initialize request AND
		// oversized initialize response must both inspect cleanly and preserve native respect.
		deepOpen := strings.Repeat("[", 600)
		deepClose := strings.Repeat("]", 600)
		f3 := newACPWireFixture(t, "应该被跳过")
		s3 := f3.proxy
		bigDeepReq := []byte(`{"jsonrpc":"2.0","id":80,"method":"initialize","params":{"deep":` + deepOpen + `0` + deepClose + `,"blob":"` +
			strings.Repeat("N", acpMaxInspectBytes) + `"}}` + "\n")
		s3.fromHost(bigDeepReq)
		bigDeepResp := []byte(`{"jsonrpc":"2.0","id":80,"result":{"deep":` + deepOpen + `0` + deepClose + `,"agentCapabilities":{"_meta":{"lody":{"promptSuggestions":{"version":1}}}},"blob":"` +
			strings.Repeat("M", acpMaxInspectBytes) + `"}}` + "\n")
		s3.fromAgent(bigDeepResp)

		s3.mu.Lock()
		deepNative, deepPending, deepInitID := s3.agentHasNative, s3.initPending, s3.initID
		s3.mu.Unlock()
		if !deepNative || deepPending || deepInitID != "" {
			t.Fatalf("deeply nested (>512 levels) oversized initialize failed: hasNative=%v pending=%v initID=%q",
				deepNative, deepPending, deepInitID)
		}
		sendACPPrompt(t, s3, 81, "s-deep", "干活")
		updateACP(t, s3, "s-deep", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s3, 81, "end_turn")
		s3.drain()
		if got := f3.events(t); len(got) != 0 {
			t.Fatalf("deeply nested oversized initialize did not preserve native respect: got %d events: %+v", len(got), got)
		}
	})

	t.Run("oversized_initialize_with_fully_unicode_escaped_routing_keys_respects_native", func(t *testing.T) {
		f := newACPWireFixture(t, "应该被跳过")
		s := f.proxy

		s.fromHost(testACPLine(t, record{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": record{"clientCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}}},
		}))
		esc := func(str string) string {
			var b strings.Builder
			for _, r := range str {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
			return b.String()
		}
		// Fully \uXXXX-escaped "agentCapabilities" and "promptSuggestions" exceed 64 raw bytes (104 bytes each).
		bigInit := []byte(`{"jsonrpc":"2.0","id":1,"` + esc("result") + `":{"` + esc("agentCapabilities") + `":{"` + esc("_meta") + `":{"` + esc("lody") + `":{"` + esc("promptSuggestions") + `":{"version":1}}},"hugeBlob":"` +
			strings.Repeat("D", acpMaxInspectBytes) + `"}}}` + "\n")
		if rewritten, drop := s.fromAgent(bigInit); rewritten != nil || drop {
			t.Fatalf("oversized initialize response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		s.mu.Lock()
		hasNative, initID := s.agentHasNative, s.initID
		s.mu.Unlock()
		if initID != "" || !hasNative {
			t.Fatalf("escaped oversized initialize failed: hasNative=%v initID=%q", hasNative, initID)
		}

		nativeNotice := testACPLine(t, record{"jsonrpc": "2.0", "method": acpSuggestionMethod, "params": record{"sessionId": "s-nat", "suggestion": "native"}})
		if _, drop := s.fromAgent(nativeNotice); drop {
			t.Fatal("native suggestion notification was dropped under default respect policy")
		}
		sendACPPrompt(t, s, 2, "s-nat", "干活")
		updateACP(t, s, "s-nat", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if got := f.events(t); len(got) != 0 {
			t.Fatalf("expected 0 logged events under native respect after escaped oversized initialize, got %d: %+v", len(got), got)
		}
	})

	t.Run("oversized_initialize_with_native_under_override_suppresses_native_and_delivers", func(t *testing.T) {
		f := newACPWireFixture(t, "覆盖建议")
		if err := f.app.updateConfig("native_suggestions", map[string]string{"devin": "override"}); err != nil {
			t.Fatal(err)
		}
		s := f.proxy

		s.fromHost(testACPLine(t, record{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": record{"clientCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}}},
		}))
		bigInit := []byte(`{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{"_meta":{"lody":{"promptSuggestions":true}},"hugeBlob":"` +
			strings.Repeat("E", acpMaxInspectBytes) + `"}}}` + "\n")
		if rewritten, drop := s.fromAgent(bigInit); rewritten != nil || drop {
			t.Fatalf("oversized initialize response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		nativeNotice := testACPLine(t, record{"jsonrpc": "2.0", "method": acpSuggestionMethod, "params": record{"sessionId": "s-ov", "suggestion": "native"}})
		if _, drop := s.fromAgent(nativeNotice); !drop {
			t.Fatal("native suggestion notification was not dropped under explicit override after oversized initialize")
		}
		sendACPPrompt(t, s, 2, "s-ov", "修一下")
		updateACP(t, s, "s-ov", "agent_message_chunk", "修好了。", nil)
		responseACP(t, s, 2, "end_turn")
		awaitACP(t, "override suggestion after oversized initialize", func() bool {
			return len(recordsOfKind(f.events(t), "prediction")) == 1
		})
		adapters := recordsOfKind(f.events(t), "adapter")
		if len(adapters) != 1 || str(adapters[0]["state"]) != "active_override" {
			t.Fatalf("unexpected adapter event after oversized native initialize under override: %+v", adapters)
		}
	})

	t.Run("oversized_initialize_without_native_logs_oversized_initialize_and_stays_unclaimed", func(t *testing.T) {
		f := newACPWireFixture(t, "不该注入")
		s := f.proxy
		s.fromHost(testACPLine(t, record{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": record{"clientCapabilities": record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}}},
		}))
		bigInit := []byte(`{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{"_meta":{"lody":{"promptSuggestions":false}},"hugeBlob":"` +
			strings.Repeat("F", acpMaxInspectBytes) + `"}}}` + "\n")
		s.fromAgent(bigInit)
		s.drain()

		s.mu.Lock()
		hasNative, claimed := s.agentHasNative, s.claimedNative
		s.mu.Unlock()
		if hasNative || claimed {
			t.Fatalf("unexpected native/claimed state for non-native oversized initialize: hasNative=%v claimed=%v", hasNative, claimed)
		}
		adapters := recordsOfKind(f.events(t), "adapter")
		if len(adapters) != 1 || str(adapters[0]["state"]) != "oversized_initialize" {
			t.Fatalf("unexpected adapter event: %+v", adapters)
		}
	})
}

func TestV019WindowsDevinUninstallCleansBothAppDataAndLegacy(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join(home, "AppData", "Roaming")
	winPath := filepath.Join(appData, "devin", "config.json")
	legacyPath := filepath.Join(home, ".config", "devin", "config.json")

	// Seed realistic next-prompt-owned Devin hooks (with the required ownership marker) plus an
	// unrelated hook in both %APPDATA%\devin\config.json and legacy ~/.config/devin/config.json.
	ownedCmd := formatHookCommand(`C:\Users\dev\.local\bin\next-prompt.exe`, "devin", "windows")
	cfgObj := record{
		"hooks": record{
			"Stop": []record{{"hooks": []record{{"type": "command", "command": ownedCmd}}}},
			"UserPromptSubmit": []record{{"hooks": []record{
				{"type": "command", "command": ownedCmd},
				{"type": "command", "command": "other-tool keep-me"},
			}}},
		},
	}
	hookBytes, err := json.Marshal(cfgObj)
	if err != nil {
		t.Fatal(err)
	}
	hookBody := string(hookBytes) + "\n"
	putInstallFixture(t, winPath, hookBody, 0600)
	putInstallFixture(t, legacyPath, hookBody, 0600)

	// Precondition: both files MUST be recognized as containing owned hooks before uninstall.
	for _, p := range []string{winPath, legacyPath} {
		if !hasOwnedHook(p) {
			t.Fatalf("test setup error: %s not recognized by hasOwnedHook before uninstall", p)
		}
	}

	paths := devinHookPaths(home, "windows", appData)
	if len(paths) != 2 || paths[0] != winPath || paths[1] != legacyPath {
		t.Fatalf("devinHookPaths(windows) = %v, want [%s, %s]", paths, winPath, legacyPath)
	}

	a := app{home: home, data: t.TempDir()}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	backup := t.TempDir()
	targets := a.hostHooksFor("windows", appData, true)
	var devinTargets []hostHook
	for _, target := range targets {
		if target.source == "devin" {
			devinTargets = append(devinTargets, target)
		}
	}
	if len(devinTargets) != 2 {
		t.Fatalf("hostHooksFor(windows, remove=true) devin targets = %+v, want 2", devinTargets)
	}
	for _, target := range devinTargets {
		if _, err := a.editHostHook(target, "", backup, true); err != nil {
			t.Fatalf("editHostHook(remove, %s): %v", target.path, err)
		}
	}
	for _, p := range []string{winPath, legacyPath} {
		if hasOwnedHook(p) {
			t.Errorf("owned next-prompt hook still present in %s after uninstall", p)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), windowsHookMark) {
			t.Errorf("uninstall left hook marker in %s: %s", p, raw)
		}
		if !strings.Contains(string(raw), "other-tool keep-me") {
			t.Errorf("uninstall clobbered non-owned hook in %s: %s", p, raw)
		}
	}

	// When legacy file does NOT exist, remove=true should not return a noisy duplicate entry for it.
	if err := os.Remove(legacyPath); err != nil {
		t.Fatal(err)
	}
	targetsOne := a.hostHooksFor("windows", appData, true)
	devinCount := 0
	for _, target := range targetsOne {
		if target.source == "devin" {
			devinCount++
		}
	}
	if devinCount != 1 {
		t.Fatalf("hostHooksFor(windows, remove=true) with absent legacy returned %d devin targets, want 1", devinCount)
	}
}

func TestV019OptionReplyRejectsBareNonChoiceQuestions(t *testing.T) {
	for _, tc := range []struct {
		text      string
		assistant string
		want      string
	}{
		// Bare non-choice questions & statements must NOT unlock single-letter/digit option replies.
		{"A", "What happened?", "too_few_words"},
		{"1", "Did you check the logs?", "too_few_words"},
		{"B", "为什么报错了？", "too_few_words"},
		{"2", "CI 过了吗？", "too_few_words"},
		{"A", "Ready to push now?", "too_few_words"},
		{"1", "Should I commit or wait?", "too_few_words"},
		{"A", "Run SELECT * FROM users.", "too_few_words"},
		{"1", "Run SELECT 1", "too_few_words"},
		{"1", "SELECT 1 FROM dual", "too_few_words"},
		{"A", "Pick a file to edit.", "too_few_words"},
		{"B", "I prefer Go.", "too_few_words"},
		{"1", "I'll pick up the logs later.", "too_few_words"},
		// Actual choice cues / enumerated option questions still allowed.
		{"A", "选 A 还是 B？", ""},
		{"2", "你要 1 还是 2？", ""},
		{"1", "下一步怎么做？\n1. 直接提交\n2. 先跑测试", ""},
		{"B", "Pick A or B?", ""},
		{"2", "Which one?\n1. Keep old\n2. Switch", ""},
		{"1", "Please choose one:\n1. Direct fix\n2. Add flag", ""},
	} {
		if got := filterReason(tc.text, tc.assistant); got != tc.want {
			t.Errorf("filterReason(%q, %q) = %q, want %q", tc.text, tc.assistant, got, tc.want)
		}
	}
}

func TestV019DoctorPaseoWarningDistinguishesUnmanagedCustomPath(t *testing.T) {
	clearModelEnv(t)
	t.Setenv("PASEO_HOME", "")
	t.Setenv("NEXT_PROMPT_T3_STATE", filepath.Join(t.TempDir(), "no-t3"))
	t.Setenv("LODY_DATA_DIR", filepath.Join(t.TempDir(), "no-lody"))

	a := scratchApp(t)
	if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
		t.Fatal(err)
	}
	customDir := filepath.Join(t.TempDir(), "my-custom-paseo-plugin")
	if err := os.MkdirAll(customDir, 0700); err != nil {
		t.Fatal(err)
	}
	paseoCfg := a.paseoConfigPath()
	if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(record{
		"pluginsEnabled": true,
		"plugins": record{
			"next-prompt": record{"source": "directory", "path": customDir, "enabled": true},
		},
	})
	if err := os.WriteFile(paseoCfg, body, 0600); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error {
		code, err := a.doctor(7, false)
		if err != nil {
			return err
		}
		if code != 0 {
			t.Fatalf("doctor code = %d, want 0", code)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, customDir) || !strings.Contains(out, "unmanaged") {
		t.Fatalf("doctor output should flag unmanaged custom Paseo path:\n%s", out)
	}
	if strings.Contains(out, "next-prompt install --only paseo") {
		t.Fatalf("doctor advised 'next-prompt install --only paseo' for an unmanaged Paseo path that install refuses to overwrite:\n%s", out)
	}
}
