package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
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
