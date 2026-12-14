package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

func TestModelsPrintsQualifiedIDsBareEnvAndAllHint(t *testing.T) {
	clearModelEnv(t)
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

	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("model", []string{"magpie:auto/fast", "magpie:deepseek/deepseek-flash"}); err != nil {
		t.Fatal(err)
	}

	// Default models output filters to auto/*, qualifies IDs as magpie:*, and prints --all hint.
	out, err := captureStdout(t, func() error { return a.models(nil, "", false) })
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
	outAll, err := captureStdout(t, func() error { return a.models(nil, "", true) })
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
	outSearch, err := captureStdout(t, func() error { return a.models([]string{"deepseek"}, "", false) })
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
	aBare := app{home: t.TempDir(), data: t.TempDir()}
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	t.Setenv("NEXT_PROMPT_TOKEN", "bare-tok")
	outBare, err := captureStdout(t, func() error { return aBare.models(nil, "", true) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outBare, "custom:auto/fast") || !strings.Contains(outBare, "  auto/fast ") {
		t.Fatalf("expected bare IDs (not custom:*) under bare env override:\n%s", outBare)
	}
}

func TestCheckModelIDsRejectsConfigErrorsAndAllowsListNetworkErrors(t *testing.T) {
	clearModelEnv(t)
	t.Setenv("NEXT_PROMPT_BASE_URL", "")
	t.Setenv("NEXT_PROMPT_TOKEN", "")
	t.Setenv("NP_SHADOW_BASE_URL", "")
	t.Setenv("NP_SHADOW_TOKEN", "")

	a := app{home: t.TempDir(), data: t.TempDir()}

	// Syntax/config errors MUST fail checkModelIDs and must NOT be saved to config.json.
	for _, bad := range []string{"bare-model", "openia:gpt-4o", "custom:unconfigured", "magpie:"} {
		if err := a.model("model", []string{bad}); err == nil {
			t.Errorf("a.model(%q) unexpectedly succeeded; want config/syntax error", bad)
		}
	}
	if exists(a.path("config.json")) {
		t.Fatalf("failed model checks must not write config.json")
	}

	// Network/endpoint errors from listModels (e.g. 404 on /v1/models) still soft-skip and persist.
	noListSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer noListSrv.Close()
	t.Setenv("MAGPIE_BASE_URL", noListSrv.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	out, err := captureStdout(t, func() error {
		return a.model("model", []string{"magpie:valid-syntax"})
	})
	if err != nil {
		t.Fatalf("expected soft-skip when /v1/models returns 404, got err=%v", err)
	}
	if !strings.Contains(out, "ids not checked") {
		t.Fatalf("expected soft-skip notice, got:\n%s", out)
	}
	cfg, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if chain := modelChain(cfg); len(chain) != 1 || chain[0] != "magpie:valid-syntax" {
		t.Fatalf("expected valid-syntax model saved, got %v", chain)
	}
}

func TestModelJudgeFollowsRespectsEnvOverrideAndCorruptConfigFailsLoudly(t *testing.T) {
	clearModelEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("model", []string{"magpie:m1"}); err != nil {
		t.Fatal(err)
	}

	// Neither cfg["judge"] nor NEXT_PROMPT_JUDGE set -> prints "(follows the prediction model)".
	outDefault, err := captureStdout(t, func() error { return a.model("model", nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outDefault, "(follows the prediction model)") {
		t.Fatalf("expected follows note when judge is unset:\n%s", outDefault)
	}

	// NEXT_PROMPT_JUDGE set while cfg["judge"] unset -> must NOT print "(follows the prediction model)".
	t.Setenv("NEXT_PROMPT_JUDGE", "magpie:j-env")
	outEnv, err := captureStdout(t, func() error { return a.model("model", nil) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outEnv, "(follows the prediction model)") || !strings.Contains(outEnv, "magpie:j-env") {
		t.Fatalf("expected env judge without follows note:\n%s", outEnv)
	}

	// Corrupt config.json fails loudly in model/models/probe without writing errors.log.
	bad := app{home: t.TempDir(), data: t.TempDir()}
	if err := os.WriteFile(bad.path("config.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := bad.model("model", nil); err == nil {
		t.Fatalf("a.model should fail on corrupt config.json")
	}
	if err := bad.models(nil, "", false); err == nil {
		t.Fatalf("a.models should fail on corrupt config.json")
	}
	t.Setenv("NEXT_PROMPT_HOME", bad.data)
	if code := run([]string{"probe"}); code == 0 {
		t.Fatalf("CLI probe should exit non-zero on corrupt config.json")
	}
	if exists(bad.path("errors.log")) {
		t.Fatalf("read-only model/models/probe must not create errors.log on corrupt config.json")
	}
}

func TestProbeExitCodesOnUnconfiguredFailedAndFilteredResponses(t *testing.T) {
	clearModelEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	t.Setenv("NEXT_PROMPT_HOME", a.data)
	t.Setenv("HOME", a.home)

	// 1. No model configured -> non-zero exit.
	if code := run([]string{"probe"}); code == 0 {
		t.Fatalf("probe with no configured model exited 0, want non-zero")
	}

	// 2. All probes fail (HTTP 500, empty text, truncated, error_text) -> non-zero exit.
	mode := "http500"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "http500":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "empty":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next></next>"},"finish_reason":"stop"}]}`)
		case "truncated":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":""},"finish_reason":"length"}]}`)
		case "error_text":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next>API error: quota exceeded</next>"},"finish_reason":"stop"}]}`)
		case "ok":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next>一起改掉吧</next>"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`)
		}
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	for _, tc := range []string{"http500", "empty", "truncated", "error_text"} {
		mode = tc
		var code int
		_, _ = captureStdout(t, func() error {
			code = run([]string{"probe", "magpie:m"})
			return nil
		})
		if code == 0 {
			t.Errorf("probe mode=%s exited 0, want non-zero", tc)
		}
	}

	// 3. Passing probe -> exit 0.
	mode = "ok"
	var okCode int
	out, _ := captureStdout(t, func() error {
		okCode = run([]string{"probe", "magpie:m"})
		return nil
	})
	if okCode != 0 || !strings.Contains(out, "一起改掉吧") {
		t.Fatalf("passing probe exited %d, out:\n%s", okCode, out)
	}
}

func TestCheckModelIDsRejectsInvalidProtocolAndMalformedURL(t *testing.T) {
	clearModelEnv(t)
	badProtoCfg := configuration{
		"custom": json.RawMessage(`{"base_url":"http://127.0.0.1:1","api_key":"k","protocol":"bogus"}`),
	}
	if err := checkModelIDs(badProtoCfg, []string{"custom:m1"}); err == nil {
		t.Fatalf("checkModelIDs soft-skipped invalid protocol instead of failing")
	}
	badURLCfg := configuration{
		"custom": json.RawMessage(`{"base_url":"http://user:pass@127.0.0.1:1","api_key":"k","protocol":"chat"}`),
	}
	if err := checkModelIDs(badURLCfg, []string{"custom:m1"}); err == nil {
		t.Fatalf("checkModelIDs soft-skipped malformed base_url instead of failing")
	}
}

func TestModelsFilterMatchesQualifiedID(t *testing.T) {
	clearModelEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"deepseek/deepseek-flash","display_name":"DeepSeek Flash"},{"id":"openai/gpt-4o","display_name":"GPT-4o"}]}`)
	}))
	defer srv.Close()
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("providers", map[string]any{
		"magpie": map[string]any{"base_url": srv.URL, "api_key": "k"},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return a.models([]string{"magpie:deepseek"}, "magpie", false)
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
	rec := predict(context.Background(), "user", "assistant", []string{"unavailable", fallback}, nil, time.Second, 1)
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

func TestNoModelClearsAndRecords(t *testing.T) {
	t.Setenv("NEXT_PROMPT_MODEL", "")
	t.Setenv("NP_SHADOW_MODEL", "")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "")
	t.Setenv("NP_SHADOW_DAILY_CAP", "")
	a := scratchApp(t)
	cfg := a.config()
	stop, err := a.recordTurnEnd(record{"sid": "no-model", "assistant": "完成了。"}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var delivered record
	if err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryUI, func(message record) (bool, error) {
		delivered = message
		return false, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.events(0)
	if err != nil || len(events) != 2 || events[1]["kind"] != "prediction" ||
		events[1]["filter"] != "no_model" || events[1]["stop_id"] != stop["stop_id"] ||
		!reflect.DeepEqual(delivered, record{"type": "clear", "session": "no-model", "reason": "no_model"}) {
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
	rec := predict(ctx, "user", "assistant", []string{"slow-primary", "fast-fallback"}, nil, 15*time.Second, 1)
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
	rec := predict(ctx, "user", "assistant", []string{"primary", "fallback"}, nil, 15*time.Second, 1)
	if fallbackCalls.Load() != 0 {
		t.Fatalf("fallback should not be called after parent cancel, got %d calls", fallbackCalls.Load())
	}
	if rec["filter"] != "api_error" {
		t.Fatalf("expected api_error on cancel, got %#v", rec)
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
