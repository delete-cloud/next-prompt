package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestNotificationRecordsNotifiedOnHookPath(t *testing.T) {
	isolateAmbientEnv(t)
	if runtime.GOOS == "windows" {
		t.Skip("desktop notification is a no-op on Windows")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"stub","choices":[{"message":{"content":"<next>继续跑测试</next>"}}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")
	t.Setenv("NEXT_PROMPT_MODEL", "magpie:stub")

	binName := "notify-send"
	if runtime.GOOS == "darwin" {
		binName = "terminal-notifier"
	}

	for _, tc := range []struct {
		name      string
		exitCode  int
		wantNotif bool
	}{
		{"success", 0, true},
		{"failure", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			script := fmt.Sprintf("#!/bin/sh\nexit %d\n", tc.exitCode)
			if err := os.WriteFile(filepath.Join(binDir, binName), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

			a := app{home: t.TempDir(), data: t.TempDir()}
			if err := a.ensureDirs(); err != nil {
				t.Fatal(err)
			}
			if err := a.toggle("notify", true); err != nil {
				t.Fatal(err)
			}
			stop := record{"v": 1, "kind": "stop", "source": "claude", "sid": "s1", "stop_id": "st1",
				"ts": timestamp(time.Now()), "assistant": "改完了，要跑测试吗？"}
			if err := a.append(stop); err != nil {
				t.Fatal(err)
			}
			if err := a.suggest(context.Background(), stop, a.config(), nil, nil, deliveryHook, nil, nil); err != nil {
				t.Fatal(err)
			}
			events, err := a.events(0)
			if err != nil {
				t.Fatal(err)
			}
			var pred record
			for _, e := range events {
				if e["kind"] == "prediction" {
					pred = e
				}
			}
			if pred == nil {
				t.Fatalf("missing prediction event: %+v", events)
			}
			if _, hasDelivered := pred["delivered"]; hasDelivered {
				t.Fatalf("hook path must omit delivered, got %+v", pred)
			}
			gotNotif, _ := pred["notified"].(bool)
			if gotNotif != tc.wantNotif {
				t.Fatalf("notified = %v, want %v (pred=%+v)", gotNotif, tc.wantNotif, pred)
			}
		})
	}
}

func TestHandleHookSkipsOrchestratedBeforeEnsureDirsAndLodySync(t *testing.T) {
	isolateAmbientEnv(t)
	stubAncestry(t, []string{"grok", "confer", "Lody Nightly Helper"})
	t.Setenv("NEXT_PROMPT_SHIM", "")
	t.Setenv("NP_SHADOW_SHIM", "")
	t.Setenv("LODY_TITLE_AGENT", "")
	t.Setenv("NEXT_PROMPT_DISABLE", "")
	t.Setenv("NP_SHADOW_DISABLE", "")

	root := t.TempDir()
	dataDir := filepath.Join(root, "never-created")
	a := app{home: root, data: dataDir}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString(`{"hook_event_name":"UserPromptSubmit","session_id":"s1","prompt":"hello"}`)
	_ = w.Close()
	defer r.Close()

	if err := a.handleHook("claude", "UserPromptSubmit", r); err != nil {
		t.Fatalf("handleHook returned error: %v", err)
	}
	if exists(dataDir) {
		t.Fatalf("expected orchestrated hook to exit before ensureDirs/lodySync, but %s was created", dataDir)
	}
}

func TestHandleHookDropsEmptyShutdownAndPreservesLatePrompt(t *testing.T) {
	stubAncestry(t, []string{"grok", "Lody Nightly Helper"})
	t.Setenv("NEXT_PROMPT_SHIM", "")
	t.Setenv("NP_SHADOW_SHIM", "")
	t.Setenv("LODY_TITLE_AGENT", "")
	t.Setenv("NEXT_PROMPT_DISABLE", "")
	t.Setenv("NP_SHADOW_DISABLE", "")

	runPipeHook := func(t *testing.T, a app, payload string) error {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.WriteString(payload)
		_ = w.Close()
		defer r.Close()
		return a.handleHook("grok", "Stop", r)
	}

	t.Run("empty shutdown drops stop and writes no dedupe", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := runPipeHook(t, a, `{"hook_event_name":"Stop","session_id":"g1","reason":"SHUTDOWN","last_assistant_message":""}`); err != nil {
			t.Fatalf("handleHook err = %v", err)
		}
		events, err := a.events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 0 {
			t.Fatalf("expected zero events for empty shutdown stop, got %+v", events)
		}
		dedupes, _ := os.ReadDir(a.path("dedupe"))
		if len(dedupes) != 0 {
			t.Fatalf("expected no stop dedupe entry for dropped shutdown, got %d", len(dedupes))
		}
	})

	t.Run("empty shutdown with lastUserInput preserves late prompt only", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := runPipeHook(t, a, `{"hook_event_name":"Stop","session_id":"g2","reason":"shutdown","last_assistant_message":"","lastUserInput":"先别关"}`); err != nil {
			t.Fatalf("handleHook err = %v", err)
		}
		events, err := a.events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0]["kind"] != "prompt" || events[0]["prompt"] != "先别关" {
			t.Fatalf("expected only late prompt recorded, got %+v", events)
		}
	})

	t.Run("non-empty shutdown stop is still recorded as failed", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := runPipeHook(t, a, `{"hook_event_name":"Stop","session_id":"g4","reason":"shutdown","last_assistant_message":"final reply"}`); err != nil {
			t.Fatalf("handleHook err = %v", err)
		}
		events, err := a.events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0]["kind"] != "stop" || events[0]["outcome"] != "failed" || events[0]["assistant"] != "final reply" {
			t.Fatalf("expected non-empty shutdown stop recorded as failed, got %+v", events)
		}
		prior := record{"v": 1, "kind": "stop", "ts": number(events[0]["ts"], 0) - 1, "stop_id": "prev", "sid": "g4"}
		if !movedOn(events, prior) {
			t.Fatal("non-empty shutdown stop should supersede prior stop in movedOn")
		}
	})

	t.Run("genuine error stop is still recorded", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := runPipeHook(t, a, `{"hook_event_name":"Stop","session_id":"g3","reason":"error","last_assistant_message":""}`); err != nil {
			t.Fatalf("handleHook err = %v", err)
		}
		events, err := a.events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0]["kind"] != "stop" || events[0]["outcome"] != "failed" || events[0]["skip"] != "failed" {
			t.Fatalf("expected genuine failed stop recorded, got %+v", events)
		}
	})
}

func TestEmptyShutdownStopAllFourConsumers(t *testing.T) {
	now := timestamp(time.Now())
	lodyHost := record{"host": "lody", "chain": []any{"grok", "Lody Helper"}}

	variants := []struct {
		name string
		stop record
	}{
		{
			name: "current failed shutdown",
			stop: record{"v": 1, "kind": "stop", "ts": now - 59, "stop_id": "sd1", "sid": "s1", "source": "grok", "host": lodyHost,
				"outcome": "failed", "skip": "failed", "reason": "shutdown", "assistant": "", "assistant_len": float64(0)},
		},
		{
			name: "legacy reason:shutdown",
			stop: record{"v": 1, "kind": "stop", "ts": now - 59, "stop_id": "sd2", "sid": "s1", "source": "grok", "host": lodyHost,
				"skip": "reason:shutdown", "reason": "shutdown", "assistant": "", "assistant_len": float64(0)},
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			a := app{home: t.TempDir(), data: t.TempDir()}
			if err := a.ensureDirs(); err != nil {
				t.Fatal(err)
			}
			firstPrompt := record{"v": 1, "kind": "prompt", "ts": now - 61, "sid": "s1", "source": "grok", "host": lodyHost, "prompt": "查一下日志"}
			completedStop := record{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "ok1", "sid": "s1", "source": "grok", "host": lodyHost,
				"outcome": "completed", "reason": "end_turn", "assistant": "日志查完了，要修吗？", "assistant_len": float64(10)}
			pred := record{"v": 1, "kind": "prediction", "ts": now - 58, "stop_id": "ok1", "sid": "s1", "source": "grok",
				"text": "修吧", "filter": nil, "delivered": true}

			if err := a.append(firstPrompt, completedStop, tc.stop, pred); err != nil {
				t.Fatal(err)
			}
			events, err := a.events(0)
			if err != nil {
				t.Fatal(err)
			}

			// 1. movedOn must NOT mark completedStop stale due to empty shutdown stop.
			if movedOn(events, completedStop) {
				t.Fatalf("movedOn returned true for %s", tc.name)
			}

			// 2. latestSuggestion must still surface pred from ok1.
			gotPred, gotStop, err := a.latestSuggestion(1800, "")
			if err != nil || gotPred == nil || str(gotStop["stop_id"]) != "ok1" {
				t.Fatalf("latestSuggestion = (%+v, %+v, %v), want stop_id=ok1", gotPred, gotStop, err)
			}

			// 3. reportPairs must pair subsequent prompt with completedStop (ok1) + pred, NOT tc.stop.
			followup := record{"v": 1, "kind": "prompt", "ts": now - 50, "sid": "s1", "source": "grok", "host": lodyHost, "prompt": "修吧"}
			secondStop := record{"v": 1, "kind": "stop", "ts": now - 40, "stop_id": "ok2", "sid": "s1", "source": "grok", "host": lodyHost,
				"outcome": "completed", "reason": "end_turn", "assistant": "修好了", "assistant_len": float64(3)}
			allWithFollowup := append(append([]record(nil), events...), followup, secondStop)
			pairs, _ := reportPairs(allWithFollowup, now-120)
			if len(pairs) != 1 || str(pairs[0].stop["stop_id"]) != "ok1" || str(pairs[0].primary["text"]) != "修吧" {
				t.Fatalf("reportPairs = %+v, want pair on ok1 with primary pred", pairs)
			}

			// 4. historyTurns must NOT blank out turn 0's assistant reply from ok1.
			turns, _ := historyTurns(secondStop, allWithFollowup)
			if len(turns) != 2 || turns[0].assistant != "日志查完了，要修吗？" {
				t.Fatalf("historyTurns = %+v, want turn 0 assistant preserved", turns)
			}
		})
	}

	t.Run("continuation stop still refreshes historyTurns assistant while genuine failed stop still supersedes", func(t *testing.T) {
		p1 := record{"v": 1, "kind": "prompt", "ts": now - 60, "sid": "s2", "source": "claude", "prompt": "改一下"}
		st1 := record{"v": 1, "kind": "stop", "ts": now - 59, "stop_id": "c1", "sid": "s2", "source": "claude", "assistant": "第一段"}
		cont := record{"v": 1, "kind": "stop", "ts": now - 58, "stop_id": "c2", "sid": "s2", "source": "claude",
			"skip": "continuation", "assistant": "补充后的完整回复", "assistant_len": float64(8)}
		p2 := record{"v": 1, "kind": "prompt", "ts": now - 50, "sid": "s2", "source": "claude", "prompt": "跑测试"}
		st2 := record{"v": 1, "kind": "stop", "ts": now - 40, "stop_id": "c3", "sid": "s2", "source": "claude", "assistant": "全过了"}
		turns, _ := historyTurns(st2, []record{p1, st1, cont, p2, st2})
		if len(turns) != 2 || turns[0].assistant != "补充后的完整回复" {
			t.Fatalf("continuation assistant not preserved in historyTurns: %+v", turns)
		}

		// Genuine failed stop (non-shutdown) MUST still trigger movedOn.
		realFail := record{"v": 1, "kind": "stop", "ts": now - 57, "stop_id": "f1", "sid": "s2", "source": "claude",
			"outcome": "failed", "skip": "failed", "reason": "error", "assistant": "", "assistant_len": float64(0)}
		if !movedOn([]record{st1, realFail}, st1) {
			t.Fatal("genuine failed stop should supersede st1 in movedOn")
		}
	})
}

func TestStalePredictionRecordedAndExcludedFromShownAndFiltered(t *testing.T) {
	a := scratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>提交吧</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)

	cfg := a.config()
	stop, err := a.recordTurnEnd(record{"sid": "s1", "source": "claude", "assistant": "改好了。", "ts": 100.0}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate delivery-boundary staleness (generation moved on right before wire write).
	if err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryUI, func(msg record) (bool, error) {
		return false, errStaleDelivery
	}, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.events(0)
	if err != nil || len(events) != 2 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	pred := events[1]
	if pred["stale"] != true || pred["filter"] != "stale" || pred["delivered"] != false {
		t.Fatalf("stale prediction fields wrong: %#v", pred)
	}
	// Verify reportStats does NOT count stale (with or without filter="stale") as shown or filt-hit.
	var stats reportStats
	stats.tally(pred, "提交吧", "SAME", false, 105.0, false)
	legacyStale := record{"text": "提交吧", "stale": true, "filter": nil}
	stats.tally(legacyStale, "提交吧", "SAME", false, 105.0, false)
	if stats.shown != 0 || stats.filtered != 0 || stats.exact != 0 {
		t.Fatalf("stale predictions polluted reportStats: %+v", stats)
	}
}

// A newer prompt for the session stays visible to the stale check even when more than the
// bounded tail was logged after it.
func TestStaleCheckSeesPromptBeyondBoundedTail(t *testing.T) {
	a := scratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>提交吧</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	cfg := a.config()
	now := timestamp(time.Now())
	stop, err := a.recordTurnEnd(record{"sid": "s1", "source": "claude", "assistant": "改好了。", "ts": now}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.append(record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now + 1, "prompt": "下一句"}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(a.path("events.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	// Late prompts from other sessions carry their turn's start time, so the tail's first record can be
	// far older than this stop even though everything in it was appended later.
	if _, err := f.Write(paddingEvents(t, staleTail+100_000, now-3600)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	pred := events[len(events)-1]
	if pred["kind"] != "prediction" || pred["filter"] != "stale" {
		t.Fatalf("prediction not marked stale: %#v", pred)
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
