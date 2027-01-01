package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestModelsPrintsQualifiedIDsBareEnvAndAllHint(t *testing.T) {
	testutil.ClearModelEnv(t)
	t.Setenv("NEXT_PROMPT_BASE_URL", "")
	t.Setenv("NEXT_PROMPT_TOKEN", "")
	t.Setenv("NP_SHADOW_BASE_URL", "")
	t.Setenv("NP_SHADOW_TOKEN", "")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"id": "auto/fast", "name": "Fast Router"},
				{"id": "deepseek/deepseek-flash", "name": "DeepSeek Flash"},
			},
		})
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.UpdateConfig("model", []string{"magpie:auto/fast", "magpie:deepseek/deepseek-flash"}); err != nil {
		t.Fatal(err)
	}

	// Default models output filters to auto/*, qualifies IDs as magpie:*, and prints --all hint.
	out, err := testutil.CaptureStdout(t, func() error { return Models(a, nil, "", false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "* magpie:auto/fast") {
		t.Fatalf("expected qualified primary ID in models output:\n%s", out)
	}
	if !strings.Contains(out, "--all") {
		t.Fatalf("expected --all hint when models are hidden without filter:\n%s", out)
	}

	// With --all, both qualified IDs appear and --all hint is omitted.
	outAll, err := testutil.CaptureStdout(t, func() error { return Models(a, nil, "", true) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outAll, "* magpie:auto/fast") || !strings.Contains(outAll, "f magpie:deepseek/deepseek-flash") {
		t.Fatalf("expected all qualified IDs with primary/fallback marks:\n%s", outAll)
	}
	if strings.Contains(outAll, "--all") {
		t.Fatalf("did not expect --all hint when all models are shown:\n%s", outAll)
	}

	// With a search filter hiding some models, --all hint must NOT be shown.
	outSearch, err := testutil.CaptureStdout(t, func() error { return Models(a, []string{"deepseek"}, "", false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outSearch, "f magpie:deepseek/deepseek-flash") {
		t.Fatalf("expected filtered qualified ID:\n%s", outSearch)
	}
	if strings.Contains(outSearch, "--all") {
		t.Fatalf("did not expect --all hint when a search filter was passed:\n%s", outSearch)
	}

	// Bare env override (NEXT_PROMPT_BASE_URL + NEXT_PROMPT_TOKEN without custom config) prints bare item.ID.
	aBare := store.App{Home: t.TempDir(), Data: t.TempDir()}
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	t.Setenv("NEXT_PROMPT_TOKEN", "bare-tok")
	outBare, err := testutil.CaptureStdout(t, func() error { return Models(aBare, nil, "", true) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outBare, "custom:auto/fast") || !strings.Contains(outBare, "  auto/fast ") {
		t.Fatalf("expected bare IDs (not custom:*) under bare env override:\n%s", outBare)
	}
}

func TestCheckModelIDsRejectsConfigErrorsAndAllowsListNetworkErrors(t *testing.T) {
	testutil.ClearModelEnv(t)
	t.Setenv("NEXT_PROMPT_BASE_URL", "")
	t.Setenv("NEXT_PROMPT_TOKEN", "")
	t.Setenv("NP_SHADOW_BASE_URL", "")
	t.Setenv("NP_SHADOW_TOKEN", "")

	a := store.App{Home: t.TempDir(), Data: t.TempDir()}

	// Syntax/config errors MUST fail checkModelIDs and must NOT be saved to config.json.
	for _, bad := range []string{"bare-model", "openia:gpt-4o", "custom:unconfigured", "magpie:"} {
		if err := Model(a, "model", []string{bad}); err == nil {
			t.Errorf("a.model(%q) unexpectedly succeeded; want config/syntax error", bad)
		}
	}
	if platform.Exists(a.Path("config.json")) {
		t.Fatalf("failed model checks must not write config.json")
	}

	// Network/endpoint errors from listModels (e.g. 404 on /v1/models) still soft-skip and persist.
	noListSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer noListSrv.Close()
	t.Setenv("MAGPIE_BASE_URL", noListSrv.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	out, err := testutil.CaptureStdout(t, func() error {
		return Model(a, "model", []string{"magpie:valid-syntax"})
	})
	if err != nil {
		t.Fatalf("expected soft-skip when /v1/models returns 404, got err=%v", err)
	}
	if !strings.Contains(out, "ids not checked") {
		t.Fatalf("expected soft-skip notice, got:\n%s", out)
	}
	cfg, err := a.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if chain := ModelChain(cfg); len(chain) != 1 || chain[0] != "magpie:valid-syntax" {
		t.Fatalf("expected valid-syntax model saved, got %v", chain)
	}
}

func TestCheckModelIDsRejectsInvalidProtocolAndMalformedURL(t *testing.T) {
	testutil.ClearModelEnv(t)
	badProtoCfg := store.Configuration{
		"custom": json.RawMessage(`{"base_url":"http://127.0.0.1:1","api_key":"k","protocol":"bogus"}`),
	}
	if err := checkModelIDs(badProtoCfg, []string{"custom:m1"}); err == nil {
		t.Fatalf("checkModelIDs soft-skipped invalid protocol instead of failing")
	}
	badURLCfg := store.Configuration{
		"custom": json.RawMessage(`{"base_url":"http://user:pass@127.0.0.1:1","api_key":"k","protocol":"chat"}`),
	}
	if err := checkModelIDs(badURLCfg, []string{"custom:m1"}); err == nil {
		t.Fatalf("checkModelIDs soft-skipped malformed base_url instead of failing")
	}
}

func TestModelsFilterMatchesQualifiedID(t *testing.T) {
	testutil.ClearModelEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"deepseek/deepseek-flash","display_name":"DeepSeek Flash"},{"id":"openai/gpt-4o","display_name":"GPT-4o"}]}`)
	}))
	defer srv.Close()
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.UpdateConfig("providers", map[string]any{
		"magpie": map[string]any{"base_url": srv.URL, "api_key": "test-magpie-key"},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := testutil.CaptureStdout(t, func() error {
		return Models(a, []string{"magpie:deepseek"}, "magpie", false)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "magpie:deepseek/deepseek-flash") || strings.Contains(out, "openai/gpt-4o") {
		t.Fatalf("models filter with qualified prefix did not match expected model:\n%s", out)
	}
}

func TestPredictionFallbackUsageAndTruncation(t *testing.T) {
	requests := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var request struct {
			Model    string
			Thinking struct{ Type string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		requests <- request.Model
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "synthetic-key" ||
			r.Header.Get("Authorization") != "Bearer synthetic-key" {
			t.Error("missing legacy Messages request path or auth headers")
		}
		if request.Model == "unavailable" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if request.Thinking.Type != "disabled" {
			t.Error("fallback request did not disable thinking")
		}
		fmt.Fprint(w, `{"model":"served-model","content":[{"type":"thinking","text":"excluded"}],"stop_reason":"max_tokens",
			"usage":{"input_tokens":30,"output_tokens":1024,"cache_read_input_tokens":17,"cache_creation_input_tokens":13}}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	t.Setenv("NEXT_PROMPT_TOKEN", "synthetic-key")
	const fallback = "org/model:tag:nothink"
	rec := Predict(context.Background(), "user", "assistant", []string{"unavailable", fallback}, nil, time.Second, 1)
	if len(requests) != 2 {
		t.Fatalf("got %d requests, want one per model", len(requests))
	}
	if first, second := <-requests, <-requests; first != "unavailable" || second != "org/model:tag" {
		t.Fatalf("request order = %q, %q", first, second)
	}
	wantUsage := llm.Usage{InputTokens: 30, OutputTokens: 1024, CacheReadTokens: 17, CacheCreationTokens: 13}
	prior, ok := rec["fallback_from"].([]string)
	if rec["model"] != "served-model" || rec["model_id"] != fallback || rec["filter"] != "truncated" ||
		rec["truncated"] != true || rec["text"] != "" || rec["usage"] != wantUsage ||
		!ok || len(prior) != 1 || !strings.Contains(prior[0], "HTTP 503") {
		t.Fatalf("unexpected prediction record: %#v", rec)
	}
}

func TestPredictionTimingEvents(t *testing.T) {
	testutil.ClearModelEnv(t)
	const delay = 20 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Model == "slow" {
			time.Sleep(delay)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"<next>run the tests</next>"}}]}`)
	}))
	defer server.Close()

	for _, tc := range []struct {
		name, models string
		failures     int
	}{
		{"primary", `["custom:fast"]`, 0},
		{"fallback", `["custom:slow","custom:fast"]`, 1},
		{"api_error", `["custom:slow","custom:slow"]`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testutil.ScratchApp(t)
			cfg := store.Configuration{
				"model":     json.RawMessage(tc.models),
				"providers": json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":"chat","base_url":%q,"api_key":"test"}}`, server.URL)),
			}
			stop, err := RecordTurnEnd(a, store.Record{"sid": tc.name, "assistant": "Changes ready."}, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := Suggest(a, context.Background(), stop, cfg, nil, nil, DeliveryShadow, nil, nil); err != nil {
				t.Fatal(err)
			}
			events, err := a.Events(0)
			if err != nil || len(events) != 2 {
				t.Fatalf("events=%v err=%v", events, err)
			}
			e := events[1]
			if e["kind"] != "prediction" || e["filter_version"] != "r4" || e["stop_id"] != stop["stop_id"] {
				t.Fatalf("prediction metadata: %v", e)
			}
			total := store.Number(e["total_ms"], -1)
			// Bound only the time spent in failing calls, independent of host speed.
			minFailed := float64(tc.failures * int(delay.Milliseconds()))
			if tc.name == "api_error" {
				if _, ok := e["ms"]; ok || e["filter"] != "api_error" || total < minFailed {
					t.Fatalf("failed chain timing: %v", e)
				}
				return
			}
			ms := store.Number(e["ms"], -1)
			if ms < 0 || total-ms < minFailed || e["filter"] != nil || len(store.List(e["fallback_from"])) != tc.failures {
				t.Fatalf("successful chain timing: %v", e)
			}
		})
	}
}

func TestNoModelClearsAndRecords(t *testing.T) {
	t.Setenv("NEXT_PROMPT_MODEL", "")
	t.Setenv("NP_SHADOW_MODEL", "")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "")
	t.Setenv("NP_SHADOW_DAILY_CAP", "")
	a := testutil.ScratchApp(t)
	cfg := a.Config()
	stop, err := RecordTurnEnd(a, store.Record{"sid": "no-model", "assistant": "完成了。"}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var delivered store.Record
	if err := Suggest(a, context.Background(), stop, cfg, nil, nil, DeliveryUI, func(message store.Record) (bool, error) {
		delivered = message
		return false, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.Events(0)
	if err != nil || len(events) != 2 || events[1]["kind"] != "prediction" ||
		events[1]["filter_version"] != "r4" || events[1]["total_ms"] != nil || events[1]["ms"] != nil ||
		events[1]["filter"] != "no_model" || events[1]["stop_id"] != stop["stop_id"] ||
		!reflect.DeepEqual(delivered, store.Record{"type": "clear", "session": "no-model", "reason": "no_model"}) {
		t.Fatalf("events = %#v, message = %#v, error = %v", events, delivered, err)
	}
}

func TestFallbackRunsWhenPrimaryTimesOut(t *testing.T) {
	var primaryCalls, fallbackCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "slow-primary" {
			primaryCalls.Add(1)
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		fallbackCalls.Add(1)
		fmt.Fprint(w, `{"model":"fast-fallback","content":[{"type":"text","text":"<next>跑测试吧</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	t.Setenv("NEXT_PROMPT_TOKEN", "test")

	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	rec := Predict(ctx, "user", "assistant", []string{"slow-primary", "fast-fallback"}, nil, 15*time.Second, 1)
	if primaryCalls.Load() != 1 || fallbackCalls.Load() != 1 {
		t.Fatalf("expected primary=1 fallback=1, got primary=%d fallback=%d rec=%#v", primaryCalls.Load(), fallbackCalls.Load(), rec)
	}
	if rec["text"] != "跑测试吧" || rec["model_id"] != "fast-fallback" || rec["filter"] != nil {
		t.Fatalf("fallback did not succeed: %#v", rec)
	}
	prior, ok := rec["fallback_from"].([]string)
	if !ok || len(prior) != 1 || !strings.Contains(prior[0], "slow-primary") {
		t.Fatalf("missing fallback_from timeout note: %#v", rec)
	}
}

func TestPredictStopsImmediatelyOnHostCancel(t *testing.T) {
	var fallbackCalls atomic.Int32
	started := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "primary" {
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		fallbackCalls.Add(1)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	t.Setenv("NEXT_PROMPT_TOKEN", "test")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	go func() {
		<-started
		cancel()
	}()
	rec := Predict(ctx, "user", "assistant", []string{"primary", "fallback"}, nil, 15*time.Second, 1)
	if fallbackCalls.Load() != 0 {
		t.Fatalf("fallback should not be called after parent cancel, got %d calls", fallbackCalls.Load())
	}
	if rec["filter"] != "api_error" {
		t.Fatalf("expected api_error on cancel, got %#v", rec)
	}
}

func TestAudit10_SwitchToRespectSkipsFallbackModel(t *testing.T) {
	a := testutil.ScratchApp(t)
	var primaryCalls, fallbackCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch store.Str(req["model"]) {
		case "primary-model":
			primaryCalls.Add(1)
			// Simulate user switching policy to respect while primary request is in flight.
			testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"claude":"respect"}}`)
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
	cfg := store.Configuration{}
	cfg["model"] = json.RawMessage(`["custom:primary-model","custom:fallback-model"]`)
	cfg["providers"] = json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}`, srv.URL))

	stop := store.Record{
		"v": 1, "kind": "stop", "stop_id": "st-fb", "sid": "s-fb",
		"source": "claude", "ts": store.Timestamp(time.Now()), "assistant": "修好了。",
	}
	var pc store.PolicyCache
	aborted := store.PredictionAbort(store.NativeOverride, func() store.NativePolicy {
		p, _ := store.ResolveNativePolicy(pc.Config(a), store.EntryClaudeShim, "claude", nil)
		return p
	})
	err := Suggest(a, context.Background(), stop, cfg, nil, nil, DeliveryUI, nil, aborted)
	if !errors.Is(err, store.ErrPolicySuppressed) {
		t.Fatalf("suggest err = %v, want errPolicySuppressed", err)
	}
	if primaryCalls.Load() != 1 {
		t.Fatalf("primary calls = %d, want 1", primaryCalls.Load())
	}
	if fallbackCalls.Load() != 0 {
		t.Fatalf("fallback model was called %d time(s) after policy switched to respect", fallbackCalls.Load())
	}
	if events, _ := a.Events(0); len(events) != 0 {
		t.Fatalf("expected no prediction logged after abort, got %+v", events)
	}
}

func TestAudit07_HTTP200ErrorFailsProbeAndTriggersFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if store.Str(req["model"]) == "bad-200" {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"error":{"message":"model unavailable"}}`)
			return
		}
		fmt.Fprint(w, `{"model":"healthy","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
	}))
	defer srv.Close()

	cfg := store.Configuration{
		"providers": json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}`, srv.URL)),
	}
	// Single bad model must fail probe (rec["text"] == nil), not masquerade as Probe OK.
	probe := Predict(context.Background(), ProbePrompt, "", []string{"custom:bad-200"}, cfg, 5*time.Second, 1)
	if probe["text"] != nil || store.Str(probe["filter"]) != "api_error" || !strings.Contains(store.Str(probe["error"]), "model unavailable") {
		t.Fatalf("HTTP 200 error body passed probe: %+v", probe)
	}
	// Fallback chain must recover on the healthy second model.
	rec := Predict(context.Background(), ProbePrompt, "", []string{"custom:bad-200", "custom:healthy"}, cfg, 5*time.Second, 1)
	if store.Str(rec["text"]) != "继续" || store.Str(rec["model_id"]) != "custom:healthy" || len(rec["fallback_from"].([]string)) != 1 {
		t.Fatalf("expected fallback to healthy model, got %+v", rec)
	}
}
