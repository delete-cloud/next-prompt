package eval

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestH2_ReportReplayAndJudgeContextsIsolateSourceSIDAndSkipUnknown(t *testing.T) {
	now := store.Timestamp(time.Now())

	t.Run("reportPairs_and_judgeContexts_isolate_same_sid_across_sources", func(t *testing.T) {
		events := []store.Record{
			{"v": 1, "kind": "prompt", "ts": now - 100, "source": "claude", "sid": "dup-sid", "prompt": "claude init"},
			{"v": 1, "kind": "stop", "ts": now - 95, "source": "claude", "sid": "dup-sid", "stop_id": "cl-st1", "assistant": "claude done"},
			{"v": 1, "kind": "prompt", "ts": now - 90, "source": "codex", "sid": "dup-sid", "prompt": "codex init"},
			{"v": 1, "kind": "stop", "ts": now - 85, "source": "codex", "sid": "dup-sid", "stop_id": "cx-st1", "assistant": "codex done"},
			{"v": 1, "kind": "prompt", "ts": now - 80, "source": "claude", "sid": "dup-sid", "prompt": "claude followup"},
			{"v": 1, "kind": "prompt", "ts": now - 75, "source": "codex", "sid": "dup-sid", "prompt": "codex followup"},
		}
		pairs, dangling := reportPairs(events, now-200)
		if len(pairs) != 2 || dangling != 0 {
			t.Fatalf("reportPairs = (%d pairs, %d dangling), want (2, 0)", len(pairs), dangling)
		}
		if store.Str(pairs[0].stop["stop_id"]) != "cl-st1" || store.Str(pairs[0].prompt["prompt"]) != "claude followup" {
			t.Fatalf("pair[0] cross-paired across sources: stop=%+v prompt=%+v", pairs[0].stop, pairs[0].prompt)
		}
		if store.Str(pairs[1].stop["stop_id"]) != "cx-st1" || store.Str(pairs[1].prompt["prompt"]) != "codex followup" {
			t.Fatalf("pair[1] cross-paired across sources: stop=%+v prompt=%+v", pairs[1].stop, pairs[1].prompt)
		}

		ctxMap := judgeContexts(events)
		if ctxMap["cl-st1"].user != "claude init" || ctxMap["cx-st1"].user != "codex init" {
			t.Fatalf("judgeContexts cross-talked across sources: cl=%+v cx=%+v", ctxMap["cl-st1"], ctxMap["cx-st1"])
		}
	})

	t.Run("reportPairs_and_judgeContexts_skip_unknown_and_empty_sid", func(t *testing.T) {
		events := []store.Record{
			{"v": 1, "kind": "prompt", "ts": now - 100, "source": "claude", "sid": "unknown", "prompt": "unknown init"},
			{"v": 1, "kind": "stop", "ts": now - 95, "source": "claude", "sid": "unknown", "stop_id": "u-st1", "assistant": "unknown done"},
			{"v": 1, "kind": "prompt", "ts": now - 90, "source": "claude", "sid": "unknown", "prompt": "unrelated unknown prompt"},
			{"v": 1, "kind": "stop", "ts": now - 85, "source": "claude", "sid": "", "stop_id": "e-st1", "assistant": "empty done"},
			{"v": 1, "kind": "prompt", "ts": now - 80, "source": "claude", "sid": "", "prompt": "unrelated empty prompt"},
		}
		pairs, dangling := reportPairs(events, now-200)
		if len(pairs) != 0 || dangling != 0 {
			t.Fatalf("reportPairs paired unknown/empty sid events: pairs=%d dangling=%d", len(pairs), dangling)
		}
		ctxMap := judgeContexts(events)
		if ctxMap["u-st1"].user != "" || ctxMap["e-st1"].user != "" {
			t.Fatalf("judgeContexts correlated unknown/empty sid: u=%+v e=%+v", ctxMap["u-st1"], ctxMap["e-st1"])
		}
	})

	t.Run("replay_isolates_history_and_pins_across_sources_with_same_sid", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var bodies []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			mu.Lock()
			bodies = append(bodies, string(raw))
			mu.Unlock()
			fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		}))
		defer srv.Close()

		testutil.ClearModelEnv(t)
		cfgJSON := fmt.Sprintf(`{"model":["custom:m1"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}}`, srv.URL)
		if err := os.WriteFile(a.Path("config.json"), []byte(cfgJSON), 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(
			store.Record{"v": 1, "kind": "prompt", "ts": now - 100, "source": "agy", "sid": "same-id", "prompt": "AGY_ONLY_PROMPT_1"},
			store.Record{"v": 1, "kind": "stop", "ts": now - 95, "source": "agy", "sid": "same-id", "stop_id": "agy-st1", "assistant": "AGY_ONLY_REPLY_1"},
			store.Record{"v": 1, "kind": "prompt", "ts": now - 90, "source": "agy", "sid": "same-id", "prompt": "继续"},
			store.Record{"v": 1, "kind": "prompt", "ts": now - 80, "source": "devin", "sid": "same-id", "prompt": "DEVIN_ONLY_PROMPT_1"},
			store.Record{"v": 1, "kind": "stop", "ts": now - 75, "source": "devin", "sid": "same-id", "stop_id": "dev-st1", "assistant": "DEVIN_ONLY_REPLY_1"},
			store.Record{"v": 1, "kind": "prompt", "ts": now - 70, "source": "devin", "sid": "same-id", "prompt": "跑测试"},
		); err != nil {
			t.Fatal(err)
		}
		if err := Replay(a, ReplayOptions{Models: "custom:m1,custom:m2", Scope: "all", Days: 7, Limit: 10}); err != nil {
			t.Fatalf("Replay err = %v", err)
		}
		mu.Lock()
		got := append([]string(nil), bodies...)
		mu.Unlock()
		if len(got) != 4 {
			t.Fatalf("expected 4 requests (2 turns x 2 models), got %d", len(got))
		}
		for _, b := range got {
			if strings.Contains(b, "DEVIN_ONLY_REPLY_1") && strings.Contains(b, "AGY_ONLY_REPLY_1") {
				t.Fatalf("replay leaked AGY history into Devin turn with same sid: %s", b)
			}
		}
	})
}

func TestH4_ReplayEnforcesSeedCutoffAndSkipsLegacySeed(t *testing.T) {
	testutil.ClearModelEnv(t)
	now := store.Timestamp(time.Now())
	stopTS := now - 7200 // 2 hours ago

	runCase := func(t *testing.T, seedJSON string) []string {
		t.Helper()
		a := testutil.ScratchApp(t)
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var bodies []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			mu.Lock()
			bodies = append(bodies, string(raw))
			mu.Unlock()
			fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		}))
		defer srv.Close()

		cfgJSON := fmt.Sprintf(`{"model":["custom:m1"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}}`, srv.URL)
		if err := os.WriteFile(a.Path("config.json"), []byte(cfgJSON), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.Path("style_seed.json"), []byte(seedJSON), 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(
			store.Record{"v": 1, "kind": "ignore", "sid": "ign-seed", "ts": stopTS - 10000, "reason": "private"},
			store.Record{"v": 1, "kind": "prompt", "ts": stopTS - 10, "source": "claude", "sid": "rp-1", "prompt": "修 bug"},
			store.Record{"v": 1, "kind": "stop", "ts": stopTS, "source": "claude", "sid": "rp-1", "stop_id": "rp-st1", "assistant": "修好了"},
			store.Record{"v": 1, "kind": "prompt", "ts": stopTS + 10, "source": "claude", "sid": "rp-1", "prompt": "提交吧"},
		); err != nil {
			t.Fatal(err)
		}
		if err := Replay(a, ReplayOptions{Models: "custom:m1,custom:m2", Scope: "all", Days: 7, Limit: 10}); err != nil {
			t.Fatalf("Replay err = %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), bodies...)
	}

	t.Run("structured_seed_filters_future_and_ignored_entries", func(t *testing.T) {
		seedJSON := fmt.Sprintf(`{"v":1,"entries":[
			{"text":"历史合法种子","sid":"ok-old","ts":%.0f},
			{"text":"FUTURE_SEED_LEAK","sid":"ok-new","ts":%.0f},
			{"text":"IGNORED_SEED_LEAK","sid":"ign-seed","ts":%.0f}
		]}`, stopTS-86400, stopTS+3600, stopTS-86400)
		bodies := runCase(t, seedJSON)
		if len(bodies) != 2 {
			t.Fatalf("expected 2 replay bodies, got %d", len(bodies))
		}
		for _, b := range bodies {
			if !strings.Contains(b, "历史合法种子") {
				t.Fatalf("valid historical seed missing from replay prompt: %s", b)
			}
			if strings.Contains(b, "FUTURE_SEED_LEAK") {
				t.Fatalf("future structured seed leaked into historical replay: %s", b)
			}
			if strings.Contains(b, "IGNORED_SEED_LEAK") {
				t.Fatalf("ignored session seed leaked into historical replay: %s", b)
			}
		}
	})

	t.Run("legacy_string_only_seed_skipped_during_historical_replay", func(t *testing.T) {
		bodies := runCase(t, `["LEGACY_UNPROVENANCED_SEED"]`)
		if len(bodies) != 2 {
			t.Fatalf("expected 2 replay bodies, got %d", len(bodies))
		}
		for _, b := range bodies {
			if strings.Contains(b, "LEGACY_UNPROVENANCED_SEED") {
				t.Fatalf("legacy provenance-less seed leaked into historical replay: %s", b)
			}
		}
	})
}

func TestM11_JudgeCacheKeyIsolatesEndpointsAndStripsSecrets(t *testing.T) {
	t.Run("two_NEXT_PROMPT_BASE_URL_endpoints_for_same_bare_model_do_not_collide", func(t *testing.T) {
		testutil.ClearModelEnv(t)
		var callsA, callsB int
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			callsA++
			fmt.Fprint(w, `{"model":"served-a","content":[{"type":"text","text":"SAME"}],"stop_reason":"end_turn"}`)
		}))
		defer srvA.Close()
		srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			callsB++
			fmt.Fprint(w, `{"model":"served-b","content":[{"type":"text","text":"DIFFERENT"}],"stop_reason":"end_turn"}`)
		}))
		defer srvB.Close()

		a := testutil.ScratchApp(t)
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		events := []store.Record{
			{"v": 1, "kind": "prompt", "source": "claude", "sid": "s1", "prompt": "跑测试"},
			{"v": 1, "kind": "stop", "source": "claude", "sid": "s1", "stop_id": "st1", "assistant": "过了"},
		}
		if err := a.Append(events...); err != nil {
			t.Fatal(err)
		}
		items := []judgeItem{{JudgeID{"st1", "提交吧"}, "提交吧"}}

		// Endpoint A
		t.Setenv("NEXT_PROMPT_JUDGE", "shared-judge")
		t.Setenv("NEXT_PROMPT_BASE_URL", srvA.URL)
		t.Setenv("NEXT_PROMPT_TOKEN", "secret-tok-A")
		cfg := a.Config()
		judgesA := make(map[JudgeID]string)
		n, err := judgeNew(a, items, cfg, judgesA, events)
		if err != nil || n != 1 || judgesA[items[0].JudgeID] != "SAME" || callsA != 1 {
			t.Fatalf("endpoint A judgeNew = (n=%d, err=%v, verdict=%q, callsA=%d)", n, err, judgesA[items[0].JudgeID], callsA)
		}
		// Repeat against endpoint A -> cache hit (0 new calls).
		judgesA2 := make(map[JudgeID]string)
		n2, err := judgeNew(a, items, cfg, judgesA2, events)
		if err != nil || n2 != 0 || judgesA2[items[0].JudgeID] != "SAME" || callsA != 1 {
			t.Fatalf("endpoint A repeat judgeNew = (n=%d, err=%v, verdict=%q, callsA=%d)", n2, err, judgesA2[items[0].JudgeID], callsA)
		}

		// Endpoint B with the EXACT same bare model name -> MUST NOT hit endpoint A's cache!
		t.Setenv("NEXT_PROMPT_BASE_URL", srvB.URL)
		t.Setenv("NEXT_PROMPT_TOKEN", "secret-tok-B")
		judgesB := make(map[JudgeID]string)
		nB, err := judgeNew(a, items, cfg, judgesB, events)
		if err != nil || nB != 1 || judgesB[items[0].JudgeID] != "DIFFERENT" || callsB != 1 {
			t.Fatalf("endpoint B falsely hit endpoint A cache or failed: n=%d err=%v verdict=%q callsB=%d", nB, err, judgesB[items[0].JudgeID], callsB)
		}

		// Verify eval.jsonl never stores API tokens and does not collide with magpie:shared-judge.
		rawEval, err := os.ReadFile(a.Path("eval.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawEval), "secret-tok-A") || strings.Contains(string(rawEval), "secret-tok-B") {
			t.Fatalf("eval.jsonl leaked API token: %s", string(rawEval))
		}
		_, merged, err := a.EventsWithEval()
		if err != nil {
			t.Fatal(err)
		}
		if got := LoadJudges(merged, "magpie:shared-judge"); len(got) != 0 {
			t.Fatalf("custom NEXT_PROMPT_BASE_URL verdict collided with magpie:shared-judge: %v", got)
		}
	})

	t.Run("endpoint_override_isolated_and_default_builtin_backward_compatible", func(t *testing.T) {
		testutil.ClearModelEnv(t)
		var callsA, callsB int
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			callsA++
			fmt.Fprint(w, `{"model":"gpt-4o","choices":[{"finish_reason":"stop","message":{"content":"SAME"}}]}`)
		}))
		defer srvA.Close()
		srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			callsB++
			fmt.Fprint(w, `{"model":"gpt-4o","choices":[{"finish_reason":"stop","message":{"content":"DIFFERENT"}}]}`)
		}))
		defer srvB.Close()

		a := testutil.ScratchApp(t)
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		events := []store.Record{
			{"v": 1, "kind": "prompt", "source": "claude", "sid": "s2", "prompt": "p"},
			{"v": 1, "kind": "stop", "source": "claude", "sid": "s2", "stop_id": "st2", "assistant": "a"},
		}
		items := []judgeItem{{JudgeID{"st2", "pred"}, "actual"}}

		cfgA := store.Configuration{
			"judge":     json.RawMessage(`["openai:gpt-4o"]`),
			"providers": json.RawMessage(fmt.Sprintf(`{"openai":{"base_url":%q,"api_key":"sk-secret-a"}}`, srvA.URL)),
		}
		cfgB := store.Configuration{
			"judge":     json.RawMessage(`["openai:gpt-4o"]`),
			"providers": json.RawMessage(fmt.Sprintf(`{"openai":{"base_url":%q,"api_key":"sk-secret-b"}}`, srvB.URL)),
		}
		jA := make(map[JudgeID]string)
		if n, err := judgeNew(a, items, cfgA, jA, events); err != nil || n != 1 || jA[items[0].JudgeID] != "SAME" {
			t.Fatalf("openai endpoint A failed: n=%d err=%v jA=%v", n, err, jA)
		}
		jB := make(map[JudgeID]string)
		if n, err := judgeNew(a, items, cfgB, jB, events); err != nil || n != 1 || jB[items[0].JudgeID] != "DIFFERENT" {
			t.Fatalf("openai endpoint B collided with A: n=%d err=%v jB=%v callsA=%d callsB=%d", n, err, jB, callsA, callsB)
		}
		rawEval, _ := os.ReadFile(a.Path("eval.jsonl"))
		if strings.Contains(string(rawEval), "sk-secret-") {
			t.Fatalf("eval.jsonl leaked provider api_key: %s", string(rawEval))
		}
	})
}

func TestM11_JudgeCacheKeySanitizesSecretsAndKeepsDefaultBuiltinCompat(t *testing.T) {
	testutil.ClearModelEnv(t)
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("NEXT_PROMPT_BASE_URL", "")
	t.Setenv("NP_SHADOW_BASE_URL", "")

	// Default built-in providers keep backward-compatible keys without endpoint suffix.
	if got := judgeCacheKey([]string{"magpie:auto/gpt-6-luna", "openai:gpt-4o"}, nil); got != "magpie:auto/gpt-6-luna,openai:gpt-4o" {
		t.Fatalf("default built-in judgeCacheKey = %q", got)
	}
	// Bare legacy key with NEXT_PROMPT_BASE_URL carrying credentials/query/fragment strips all secrets.
	t.Setenv("NEXT_PROMPT_BASE_URL", "HTTPS://user:supersecret@GW.Example.COM:443/v1/?api_key=leak#frag")
	got := judgeCacheKey([]string{"bare-model"}, nil)
	want := "custom:bare-model@https://gw.example.com/v1"
	if got != want {
		t.Fatalf("sanitized bare judgeCacheKey = %q, want %q", got, want)
	}
	for _, secret := range []string{"user", "supersecret", "api_key", "leak", "frag"} {
		if strings.Contains(got, secret) {
			t.Fatalf("judgeCacheKey leaked %q: %q", secret, got)
		}
	}
}
