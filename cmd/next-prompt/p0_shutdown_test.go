package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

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

func TestGoreleaserChangelogExcludeRegex(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var pattern string
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- '^(") && strings.HasSuffix(trimmed, "'") {
			pattern = strings.TrimSuffix(strings.TrimPrefix(trimmed, "- '"), "'")
			break
		}
	}
	if pattern == "" {
		t.Fatalf("expected conventional-commit exclude pattern in .goreleaser.yaml")
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("invalid regex %q: %v", pattern, err)
	}
	for _, excluded := range []string{"docs: update", "docs(setup): add magpie", "test(unit): add cases", "chore!: bump", "ci(release): update actions"} {
		if !re.MatchString(excluded) {
			t.Errorf("expected %q to be excluded by %q", excluded, pattern)
		}
	}
	for _, included := range []string{"feat: add doctor", "fix(hook): skip confer", "perf: faster tail", "refactor(report): split shadow", "build: go 1.27"} {
		if re.MatchString(included) {
			t.Errorf("expected %q to be included in changelog, matched %q", included, pattern)
		}
	}
}
