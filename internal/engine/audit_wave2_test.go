package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestH2_CompositeSourceSIDIsolationAndNoUnknownCrossTalk(t *testing.T) {
	t.Run("same_sid_across_different_sources_isolated", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		now := store.Timestamp(time.Now())

		events := []store.Record{
			{"v": 1, "kind": "prompt", "ts": now - 100, "source": "claude", "sid": "shared-1", "prompt": "claude turn 1"},
			{"v": 1, "kind": "stop", "ts": now - 95, "source": "claude", "sid": "shared-1", "stop_id": "cl-1", "assistant": "claude reply 1"},
			{"v": 1, "kind": "prediction", "ts": now - 94, "source": "claude", "sid": "shared-1", "stop_id": "cl-1", "prefix_anchor": "claudeanchor1111", "prefix_style_day": float64(1000), "text": "claude pred 1"},

			{"v": 1, "kind": "prompt", "ts": now - 90, "source": "codex", "sid": "shared-1", "prompt": "codex turn 1"},
			{"v": 1, "kind": "stop", "ts": now - 85, "source": "codex", "sid": "shared-1", "stop_id": "cx-1", "assistant": "codex reply 1"},
			{"v": 1, "kind": "prediction", "ts": now - 84, "source": "codex", "sid": "shared-1", "stop_id": "cx-1", "prefix_anchor": "codexanchor22222", "prefix_style_day": float64(2000), "text": "codex pred 1"},

			{"v": 1, "kind": "prompt", "ts": now - 80, "source": "claude", "sid": "shared-1", "prompt": "claude turn 2"},
		}
		claudeStop2 := store.Record{"v": 1, "kind": "stop", "ts": now - 75, "source": "claude", "sid": "shared-1", "stop_id": "cl-2", "assistant": "claude reply 2"}

		// 1. HistoryTurns must NOT include codex turns in claude's history.
		turns, lastPrompt := HistoryTurns(claudeStop2, events)
		if len(turns) != 2 || turns[0].Prompt != "claude turn 1" || turns[0].Assistant != "claude reply 1" || turns[1].Prompt != "claude turn 2" || lastPrompt != "claude turn 2" {
			t.Fatalf("HistoryTurns leaked codex turns into claude: turns=%+v lastPrompt=%q", turns, lastPrompt)
		}

		// 2. latestPrefixPin must pick claude's anchor, NOT codex's newer anchor with same sid.
		pin := latestPrefixPin(claudeStop2, events)
		if pin.Anchor != "claudeanchor1111" || pin.StyleDay != 1000 {
			t.Fatalf("latestPrefixPin leaked codex anchor: got %+v, want claudeanchor1111", pin)
		}

		// 3. MovedOn must NOT mark claude stop stale because of newer codex activity with same sid.
		claudeStop1 := events[1]
		codexNewer := []store.Record{
			{"v": 1, "kind": "prompt", "ts": now - 50, "source": "codex", "sid": "shared-1", "prompt": "codex moved on"},
		}
		if MovedOn(codexNewer, claudeStop1) {
			t.Fatal("MovedOn falsely marked claude stop stale due to codex prompt with same sid")
		}
		// Case-insensitive source match still detects same-source move-on.
		claudeNewer := []store.Record{
			{"v": 1, "kind": "prompt", "ts": now - 50, "source": "Claude", "sid": "shared-1", "prompt": "claude moved on"},
		}
		if !MovedOn(claudeNewer, claudeStop1) {
			t.Fatal("MovedOn failed to detect same-source move-on with differing case")
		}

		// 4. currentTurnPrompt must NOT pull codex prompt for claude stop.
		claudeNoPromptStop := store.Record{"v": 1, "kind": "stop", "ts": now - 82, "source": "claude", "sid": "shared-1", "stop_id": "cl-np", "assistant": "reply"}
		if got := currentTurnPrompt(claudeNoPromptStop, nil, events[:6], nil); got != "" {
			t.Fatalf("currentTurnPrompt leaked codex prompt into claude: %q", got)
		}

		// 5. LatestSuggestion: codex prompt after claude stop must NOT invalidate claude suggestion.
		if err := a.Append(
			store.Record{"v": 1, "kind": "stop", "ts": now - 30, "source": "claude", "sid": "shared-1", "stop_id": "cl-live", "assistant": "done"},
			store.Record{"v": 1, "kind": "prediction", "ts": now - 29, "source": "claude", "sid": "shared-1", "stop_id": "cl-live", "text": "claude suggestion"},
			store.Record{"v": 1, "kind": "prompt", "ts": now - 20, "source": "codex", "sid": "shared-1", "prompt": "codex next"},
		); err != nil {
			t.Fatal(err)
		}
		pred, st, err := LatestSuggestion(a, 1800, "")
		if err != nil || pred == nil || pred["text"] != "claude suggestion" || st["stop_id"] != "cl-live" {
			t.Fatalf("LatestSuggestion(source=\"\") invalidated claude by codex activity: pred=%+v st=%+v err=%v", pred, st, err)
		}
		predFiltered, _, err := LatestSuggestion(a, 1800, "codex")
		if err != nil || predFiltered != nil {
			t.Fatalf("LatestSuggestion(source=\"codex\") = %+v, want nil", predFiltered)
		}
		// Ignore by bare sid still hides matching sid across sources.
		if err := a.Ignore([]string{"shared-1"}, "test"); err != nil {
			t.Fatal(err)
		}
		predAfterIgnore, _, err := LatestSuggestion(a, 1800, "")
		if err != nil || predAfterIgnore != nil {
			t.Fatalf("LatestSuggestion after ignoring bare sid = %+v, want nil", predAfterIgnore)
		}
	})

	t.Run("missing_or_unknown_sid_never_correlates_across_turns", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		now := store.Timestamp(time.Now())

		events := []store.Record{
			{"v": 1, "kind": "prompt", "ts": now - 100, "source": "claude", "sid": "unknown", "prompt": "session A secret"},
			{"v": 1, "kind": "stop", "ts": now - 95, "source": "claude", "sid": "unknown", "stop_id": "u-1", "assistant": "session A reply"},
			{"v": 1, "kind": "prediction", "ts": now - 94, "source": "claude", "sid": "unknown", "stop_id": "u-1", "prefix_anchor": "unkanchor1111111", "text": "pred A"},
			{"v": 1, "kind": "prompt", "ts": now - 80, "source": "claude", "sid": "", "prompt": "empty sid secret"},
		}
		stopB := store.Record{"v": 1, "kind": "stop", "ts": now - 70, "source": "claude", "sid": "unknown", "stop_id": "u-2", "assistant": "session B reply"}
		stopEmpty := store.Record{"v": 1, "kind": "stop", "ts": now - 70, "source": "claude", "sid": "", "stop_id": "e-2", "assistant": "session C reply"}

		// HistoryTurns must NOT pull unrelated unknown/empty-sid turns.
		if turns, last := HistoryTurns(stopB, events); len(turns) != 0 || last != "" {
			t.Fatalf("HistoryTurns correlated unknown sid across turns: turns=%+v last=%q", turns, last)
		}
		if turns, last := HistoryTurns(stopEmpty, events); len(turns) != 0 || last != "" {
			t.Fatalf("HistoryTurns correlated empty sid across turns: turns=%+v last=%q", turns, last)
		}
		// latestPrefixPin must NOT reuse unknown/empty-sid pins.
		if pin := latestPrefixPin(stopB, events); pin.Anchor != "" {
			t.Fatalf("latestPrefixPin reused unknown-sid pin: %+v", pin)
		}
		// MovedOn must NOT mark an unknown/empty-sid stop stale because of another missing-sid turn.
		laterUnknown := []store.Record{
			{"v": 1, "kind": "prompt", "ts": now - 10, "source": "claude", "sid": "unknown", "prompt": "unrelated"},
			{"v": 1, "kind": "prompt", "ts": now - 10, "source": "claude", "sid": "", "prompt": "unrelated empty"},
		}
		if MovedOn(laterUnknown, stopB) {
			t.Fatal("MovedOn correlated unrelated unknown-sid prompt")
		}
		if MovedOn(laterUnknown, stopEmpty) {
			t.Fatal("MovedOn correlated unrelated empty-sid prompt")
		}
		// currentTurnPrompt must NOT pull unrelated unknown/empty-sid prompt.
		if got := currentTurnPrompt(stopB, nil, events, nil); got != "" {
			t.Fatalf("currentTurnPrompt leaked unknown-sid prompt: %q", got)
		}
		// LatestSuggestion must NOT invalidate one missing-sid prediction due to another missing-sid prompt.
		if err := a.Append(
			store.Record{"v": 1, "kind": "stop", "ts": now - 30, "source": "claude", "sid": "unknown", "stop_id": "u-live", "assistant": "done"},
			store.Record{"v": 1, "kind": "prediction", "ts": now - 29, "source": "claude", "sid": "unknown", "stop_id": "u-live", "text": "unknown pred"},
			store.Record{"v": 1, "kind": "prompt", "ts": now - 20, "source": "claude", "sid": "unknown", "prompt": "unrelated unknown prompt"},
		); err != nil {
			t.Fatal(err)
		}
		pred, _, err := LatestSuggestion(a, 1800, "")
		if err != nil || pred == nil || pred["text"] != "unknown pred" {
			t.Fatalf("LatestSuggestion cross-talked across unknown-sid events: pred=%+v err=%v", pred, err)
		}
	})
}

func TestH3_AdapterEndAbortsMidPredictionOnPauseAndPolicyChange(t *testing.T) {
	testutil.QuietHostEnv(t)

	for _, tc := range []struct {
		name       string
		primary502 bool
		flip       func(t *testing.T, a store.App, srvURL string)
		wantReason string
		sid        string
	}{
		{
			name:       "pause_mid_prediction_skips_fallback_and_clears",
			primary502: true,
			flip: func(t *testing.T, a store.App, _ string) {
				if err := a.Toggle("disabled", true); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: "disabled",
			sid:        "adp-pause-fb",
		},
		{
			name:       "pause_mid_prediction_drops_success_before_deliver_and_append",
			primary502: false,
			flip: func(t *testing.T, a store.App, _ string) {
				if err := a.Toggle("disabled", true); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: "disabled",
			sid:        "adp-pause-ok",
		},
		{
			name:       "policy_flip_to_respect_mid_prediction_aborts_cleanly",
			primary502: true,
			flip: func(t *testing.T, a store.App, srvURL string) {
				cfg := fmt.Sprintf(`{"model":["custom:primary","custom:fallback"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}},"native_suggestions":{"codex":"respect"}}`, srvURL)
				testutil.WritePolicyConfig(t, a, cfg)
			},
			wantReason: "native_respected",
			sid:        "adp-respect",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.ClearModelEnv(t)
			a := testutil.ScratchApp(t)

			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			var primaryCalls, fallbackCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch store.Str(req["model"]) {
				case "primary":
					primaryCalls.Add(1)
					entered <- struct{}{}
					<-release
					if tc.primary502 {
						http.Error(w, "upstream failure", http.StatusBadGateway)
						return
					}
					fmt.Fprint(w, `{"model":"primary","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
				case "fallback":
					fallbackCalls.Add(1)
					fmt.Fprint(w, `{"model":"fallback","choices":[{"finish_reason":"stop","message":{"content":"<next>回退建议</next>"}}]}`)
				default:
					http.Error(w, "unknown model", http.StatusBadRequest)
				}
			}))
			defer srv.Close()

			cfg := fmt.Sprintf(`{"model":["custom:primary","custom:fallback"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}}`, srv.URL)
			testutil.WritePolicyConfig(t, a, cfg)

			outR, outW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer outR.Close()

			payload := fmt.Sprintf(`{"source":"codex","sid":%q,"cwd":"/tmp","prompt":"修一下","assistant":"改完了。","outcome":"completed"}`, tc.sid)
			done := make(chan struct{})
			go func() {
				defer close(done)
				AdapterEnd(a, strings.NewReader(payload), outW)
			}()

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for primary LLM request")
			}
			tc.flip(t, a, srv.URL)
			close(release)

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for AdapterEnd")
			}

			raw, err := io.ReadAll(outR)
			if err != nil {
				t.Fatal(err)
			}
			var msg store.Record
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("failed to parse AdapterEnd output %q: %v", string(raw), err)
			}
			if msg["type"] != "clear" || msg["session"] != tc.sid || msg["reason"] != tc.wantReason {
				t.Fatalf("AdapterEnd output = %+v, want clear/%s/%s", msg, tc.sid, tc.wantReason)
			}
			if primaryCalls.Load() != 1 {
				t.Fatalf("primaryCalls = %d, want 1", primaryCalls.Load())
			}
			if fallbackCalls.Load() != 0 {
				t.Fatalf("fallbackCalls = %d, want 0", fallbackCalls.Load())
			}
			events, err := a.Events(0)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range events {
				if e["kind"] == "prediction" {
					t.Fatalf("AdapterEnd wrote a prediction after abort: %+v", e)
				}
			}
			if platform.Exists(a.Path("errors.log")) {
				data, _ := os.ReadFile(a.Path("errors.log"))
				t.Fatalf("AdapterEnd wrote unexpected errors.log on clean abort: %q", string(data))
			}
		})
	}
}

func TestH4_SeedProvenanceIgnoredExclusionAndLiveBackwardCompat(t *testing.T) {
	testutil.ClearModelEnv(t)
	a := testutil.ScratchApp(t)
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	// Ignore sess-ignored before running Seed.
	if err := a.Append(store.Record{"v": 1, "kind": "prompt", "sid": "sess-ignored", "ts": store.Timestamp(now.Add(-time.Hour)), "prompt": "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Ignore([]string{"sess-ignored"}, "private"); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(a.Home, ".claude", "projects", "proj")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	entryTS := now.Add(-2 * time.Hour).UTC()
	writeTranscript := func(name string, rows []store.Record, mtime time.Time) {
		p := filepath.Join(dir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if err := json.NewEncoder(f).Encode(r); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	// 1. Ignored transcript (by filename sid) -> must be excluded during Seed.
	writeTranscript("sess-ignored.jsonl", []store.Record{
		{"type": "user", "timestamp": entryTS.Format(time.RFC3339), "message": store.Record{"content": "绝密忽略短句"}},
	}, now.Add(-time.Hour))
	// 2. Normal transcript with explicit entry timestamp.
	writeTranscript("sess-kept.jsonl", []store.Record{
		{"type": "user", "timestamp": entryTS.Format(time.RFC3339), "message": store.Record{"content": "有时间戳短句"}},
	}, now.Add(-30*time.Minute))
	// 3. Normal transcript without entry timestamp -> falls back to file mtime.
	fallbackMtime := now.Add(-90 * time.Minute)
	writeTranscript("sess-mtime.jsonl", []store.Record{
		{"type": "user", "message": store.Record{"content": "无时间戳短句"}},
	}, fallbackMtime)

	if err := Seed(a, 30); err != nil {
		t.Fatal(err)
	}
	texts := StyleSeed(a)
	if slices.Contains(texts, "绝密忽略短句") {
		t.Fatalf("Seed included prompt from ignored session: %v", texts)
	}
	if !slices.Contains(texts, "有时间戳短句") || !slices.Contains(texts, "无时间戳短句") {
		t.Fatalf("Seed missing expected prompts: %v", texts)
	}
	// Verify structured provenance persisted in style_seed.json.
	raw, err := os.ReadFile(a.Path("style_seed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Entries []struct {
			Text string  `json:"text"`
			SID  string  `json:"sid"`
			TS   float64 `json:"ts"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Entries) != 2 {
		t.Fatalf("expected structured style_seed.json with 2 entries, got err=%v raw=%s", err, string(raw))
	}
	byText := map[string]struct {
		sid string
		ts  float64
	}{}
	for _, e := range parsed.Entries {
		byText[e.Text] = struct {
			sid string
			ts  float64
		}{e.SID, e.TS}
	}
	if got := byText["有时间戳短句"]; got.sid != "sess-kept" || int64(got.ts) != entryTS.Unix() {
		t.Fatalf("entry timestamp provenance wrong: got %+v, want sid=sess-kept ts=%d", got, entryTS.Unix())
	}
	if got := byText["无时间戳短句"]; got.sid != "sess-mtime" || int64(got.ts) != fallbackMtime.Unix() {
		t.Fatalf("mtime fallback provenance wrong: got %+v, want sid=sess-mtime ts=%d", got, fallbackMtime.Unix())
	}

	// Now ignore sess-kept AFTER Seed ran -> live Suggest must filter it out at read time!
	if err := a.Append(store.Record{"v": 1, "kind": "prompt", "sid": "sess-kept", "ts": store.Timestamp(now.Add(-10 * time.Minute)), "prompt": "x"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Ignore([]string{"sess-kept"}, "retroactive"); err != nil {
		t.Fatal(err)
	}

	var lastReqBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		lastReqBody = string(b)
		fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
	}))
	defer srv.Close()
	cfg := store.Configuration{
		"model":     json.RawMessage(`["custom:m"]`),
		"providers": json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}`, srv.URL)),
	}
	stop := store.Record{"v": 1, "kind": "stop", "stop_id": "st-h4", "source": "claude", "sid": "live-s", "ts": store.Timestamp(now), "assistant": "好了"}
	if err := Suggest(a, context.Background(), stop, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lastReqBody, "有时间戳短句") {
		t.Fatalf("retroactively ignored structured seed leaked into live Suggest prompt: %s", lastReqBody)
	}
	if !strings.Contains(lastReqBody, "无时间戳短句") {
		t.Fatalf("non-ignored structured seed missing from live Suggest prompt: %s", lastReqBody)
	}

	// Legacy string-only style_seed.json remains backward-compatible for live Suggest.
	if err := os.WriteFile(a.Path("style_seed.json"), []byte(`["老版本种子短句"]`), 0600); err != nil {
		t.Fatal(err)
	}
	lastReqBody = ""
	stop2 := store.Record{"v": 1, "kind": "stop", "stop_id": "st-h4-2", "source": "claude", "sid": "live-s2", "ts": store.Timestamp(now), "assistant": "好了"}
	if err := Suggest(a, context.Background(), stop2, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastReqBody, "老版本种子短句") {
		t.Fatalf("legacy string-only style_seed.json did not load for live Suggest: %s", lastReqBody)
	}
}

func TestM4_HookDedupeAllowsRepeatedPromptsAndStopsAcrossTurns(t *testing.T) {
	testutil.QuietHostEnv(t)
	testutil.StubAncestry(t, []string{"grok", "Lody Nightly Helper"})

	fire := func(t *testing.T, a store.App, source, eventName, payload string) {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.WriteString(payload)
		_ = w.Close()
		defer r.Close()
		if err := handleHook(a, source, eventName, r); err != nil {
			t.Fatalf("handleHook(%s) err = %v", eventName, err)
		}
	}

	t.Run("same_turn_duplicate_is_dropped", func(t *testing.T) {
		a := testutil.FreshApp(t)
		stubSpawn(t, nil)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-dup","prompt":"继续","cwd":"/tmp"}`)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-dup","prompt":"继续","cwd":"/tmp"}`)
		fire(t, a, "grok", "Stop", `{"hook_event_name":"Stop","session_id":"m4-dup","last_assistant_message":"好了","cwd":"/tmp"}`)
		fire(t, a, "grok", "Stop", `{"hook_event_name":"Stop","session_id":"m4-dup","last_assistant_message":"好了","cwd":"/tmp"}`)
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 2 || events[0]["kind"] != "prompt" || events[1]["kind"] != "stop" {
			t.Fatalf("expected 1 prompt + 1 stop after same-turn duplicates, got %+v", events)
		}
	})

	t.Run("repeated_short_prompt_after_stop_within_20s_is_not_dropped", func(t *testing.T) {
		a := testutil.FreshApp(t)
		stubSpawn(t, nil)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-rep","prompt":"继续","cwd":"/tmp"}`)
		fire(t, a, "grok", "Stop", `{"hook_event_name":"Stop","session_id":"m4-rep","last_assistant_message":"第一步完成","cwd":"/tmp"}`)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-rep","prompt":"继续","cwd":"/tmp"}`)
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 || events[0]["kind"] != "prompt" || events[1]["kind"] != "stop" || events[2]["kind"] != "prompt" {
			t.Fatalf("second '继续' after stop was swallowed by dedupe: got %+v", events)
		}
	})

	t.Run("identical_stop_text_across_two_distinct_turns_within_20s_is_not_dropped", func(t *testing.T) {
		a := testutil.FreshApp(t)
		stubSpawn(t, nil)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-stop","prompt":"改第一处","cwd":"/tmp"}`)
		fire(t, a, "grok", "Stop", `{"hook_event_name":"Stop","session_id":"m4-stop","last_assistant_message":"改好了。","cwd":"/tmp"}`)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-stop","prompt":"改第二处","cwd":"/tmp"}`)
		fire(t, a, "grok", "Stop", `{"hook_event_name":"Stop","session_id":"m4-stop","last_assistant_message":"改好了。","cwd":"/tmp"}`)
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 4 || events[0]["kind"] != "prompt" || events[1]["kind"] != "stop" ||
			events[2]["kind"] != "prompt" || events[3]["kind"] != "stop" {
			t.Fatalf("second identical stop in a new turn was swallowed by dedupe: got %+v", events)
		}
	})

	t.Run("host_event_id_dedupes_same_id_and_allows_distinct_ids", func(t *testing.T) {
		a := testutil.FreshApp(t)
		stubSpawn(t, nil)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-id","turn_id":"t1","prompt":"继续","cwd":"/tmp"}`)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-id","turn_id":"t1","prompt":"继续","cwd":"/tmp"}`)
		fire(t, a, "grok", "UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"m4-id","turn_id":"t2","prompt":"继续","cwd":"/tmp"}`)
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 2 || events[0]["kind"] != "prompt" || events[1]["kind"] != "prompt" {
			t.Fatalf("expected 2 prompts for distinct turn_ids (with duplicate t1 dropped), got %+v", events)
		}
	})
}

func TestM5_HTTP200EmptyEffectiveOutputTriggersFallback(t *testing.T) {
	cases := []struct {
		name      string
		protocol  string
		emptyBody string
		okBody    string
	}{
		{
			name:      "chat",
			protocol:  "chat",
			emptyBody: `{"model":"empty-primary","choices":[{"finish_reason":"stop","message":{"content":""}}]}`,
			okBody:    `{"model":"ok-fallback","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`,
		},
		{
			name:      "messages",
			protocol:  "messages",
			emptyBody: `{"model":"empty-primary","content":[],"stop_reason":"end_turn"}`,
			okBody:    `{"model":"ok-fallback","content":[{"type":"text","text":"<next>继续</next>"}],"stop_reason":"end_turn"}`,
		},
		{
			name:      "responses",
			protocol:  "responses",
			emptyBody: `{"model":"empty-primary","status":"completed","output":[]}`,
			okBody:    `{"model":"ok-fallback","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"<next>继续</next>"}]}]}`,
		},
		{
			name:      "gemini",
			protocol:  "gemini",
			emptyBody: `{"modelVersion":"empty-primary","candidates":[{"finishReason":"STOP","content":{"parts":[]}}]}`,
			okBody:    `{"modelVersion":"ok-fallback","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"<next>继续</next>"}]}}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				w.WriteHeader(http.StatusOK)
				if n == 1 || strings.Contains(r.URL.Path, "empty-primary") {
					if strings.Contains(r.URL.Path, "ok-fallback") {
						fmt.Fprint(w, tc.okBody)
						return
					}
					fmt.Fprint(w, tc.emptyBody)
					return
				}
				fmt.Fprint(w, tc.okBody)
			}))
			defer srv.Close()

			cfg := store.Configuration{
				"providers": json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":%q,"base_url":%q,"api_key":"k"}}`, tc.protocol, srv.URL)),
			}

			// Fallback chain must recover cleanly on secondary model.
			rec := Predict(context.Background(), "user", "assistant", []string{"custom:empty-primary", "custom:ok-fallback"}, cfg, 5*time.Second, 1)
			prior, ok := rec["fallback_from"].([]string)
			if store.Str(rec["text"]) != "继续" || store.Str(rec["model_id"]) != "custom:ok-fallback" || !ok || len(prior) != 1 {
				t.Fatalf("protocol %s failed to fall back on HTTP 200 empty output: %+v", tc.protocol, rec)
			}

			// Sole empty-output model must fail as api_error (text == nil), not pass probe.
			calls.Store(0)
			probe := Predict(context.Background(), ProbePrompt, "", []string{"custom:empty-primary"}, cfg, 5*time.Second, 1)
			if probe["text"] != nil || store.Str(probe["filter"]) != "api_error" {
				t.Fatalf("protocol %s sole empty-output passed probe: %+v", tc.protocol, probe)
			}
		})
	}
}
