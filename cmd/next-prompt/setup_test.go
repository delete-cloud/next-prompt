package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

type setupMockServer struct {
	server *httptest.Server
	mu     sync.Mutex
	reqs   []setupMockReq
}

type setupMockReq struct {
	Method string
	Path   string
	Auth   string
	APIKey string
}

func newOpenAICompatServer(t *testing.T, models []string, reply string, status int) *setupMockServer {
	t.Helper()
	m := &setupMockServer{}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		m.mu.Lock()
		m.reqs = append(m.reqs, setupMockReq{
			Method: r.Method,
			Path:   r.URL.Path,
			Auth:   r.Header.Get("Authorization"),
			APIKey: r.Header.Get("x-api-key"),
		})
		m.mu.Unlock()
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			if models == nil {
				http.Error(w, "models not supported", http.StatusNotFound)
				return
			}
			data := make([]map[string]string, 0, len(models))
			for _, id := range models {
				data = append(data, map[string]string{"id": id})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			return
		}
		if status != 0 && status != http.StatusOK {
			http.Error(w, "upstream boom", status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":       "mock-msg",
				"content":     []map[string]any{{"type": "text", "text": "<next>" + reply + "</next>"}},
				"usage":       map[string]any{"input_tokens": 10, "output_tokens": 4},
				"stop_reason": "end_turn",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "mock-chat",
			"choices": []map[string]any{{
				"message":       map[string]any{"role": "assistant", "content": "<next>" + reply + "</next>"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 4},
		})
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *setupMockServer) requests() []setupMockReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]setupMockReq, len(m.reqs))
	copy(out, m.reqs)
	return out
}

func newTestSetupApp(t *testing.T) store.App {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	data := filepath.Join(root, "data")
	for _, dir := range []string{home, data} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return store.App{Home: home, Data: data}
}

func TestConfiguredTargetProvidersAndCustom(t *testing.T) {
	cfg := store.Configuration{
		"custom": json.RawMessage(`{"base_url":"https://gw.example.com/v1","api_key":"k-custom","protocol":"chat","dual_auth":true}`),
		"providers": json.RawMessage(`{
			"magpie":{"base_url":"http://127.0.0.1:4444","api_key":"k-magpie"},
			"openai":{"api_key":"k-openai"}
		}`),
	}

	gotCustom, err := engine.ConfiguredTarget("custom:fast-model:nothink", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if gotCustom.Provider != "custom" || gotCustom.Model != "fast-model:nothink" ||
		gotCustom.BaseURL != "https://gw.example.com/v1" || gotCustom.APIKey != "k-custom" ||
		gotCustom.Protocol != llm.Chat || !gotCustom.DualAuth {
		t.Fatalf("unexpected custom target: %+v", gotCustom)
	}

	gotMagpie, err := engine.ConfiguredTarget("magpie:deepseek/deepseek-flash:nothink", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if gotMagpie.Provider != "magpie" || gotMagpie.Model != "deepseek/deepseek-flash:nothink" ||
		gotMagpie.BaseURL != "http://127.0.0.1:4444" || gotMagpie.APIKey != "k-magpie" {
		t.Fatalf("unexpected magpie target: %+v", gotMagpie)
	}

	gotOpenAI, err := engine.ConfiguredTarget("openai:gpt-4.1-mini", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if gotOpenAI.Provider != "openai" || gotOpenAI.Model != "gpt-4.1-mini" || gotOpenAI.APIKey != "k-openai" {
		t.Fatalf("unexpected openai target: %+v", gotOpenAI)
	}

	badCfg := store.Configuration{"providers": json.RawMessage(`"not-an-object"`)}
	if _, err := engine.ConfiguredTarget("magpie:foo", badCfg); err == nil {
		t.Fatalf("expected error on malformed providers JSON")
	}
}

func TestSetupNonInteractiveCustomChatWithStdinKey(t *testing.T) {
	a := newTestSetupApp(t)
	// Seed a foreign key to ensure setup preserves unrelated config fields atomically.
	if err := a.UpdateConfig("custom_note", "keep-me"); err != nil {
		t.Fatal(err)
	}
	mock := newOpenAICompatServer(t, []string{"fast-model", "backup-model"}, "一起改掉", http.StatusOK)
	const secret = "sk-top-secret-12345"

	var out bytes.Buffer
	err := runSetup(a, setupOptions{
		provider:    "custom",
		protocol:    "chat",
		baseURL:     mock.server.URL,
		apiKeyStdin: true,
		model:       "fast-model:nothink, backup-model",
	}, strings.NewReader(secret+"\n"), &out, false)
	if err != nil {
		t.Fatalf("runSetup failed: %v\nout=%s", err, out.String())
	}
	if strings.Contains(out.String(), secret) {
		t.Fatalf("setup output leaked API key: %s", out.String())
	}
	if !strings.Contains(out.String(), "Probe OK") {
		t.Fatalf("expected Probe OK in output: %s", out.String())
	}

	reqs := mock.requests()
	if len(reqs) != 1 || reqs[0].Path != "/v1/chat/completions" || reqs[0].Auth != "Bearer "+secret {
		t.Fatalf("unexpected probe requests: %+v", reqs)
	}

	cfg, err := a.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg["custom_note"]) != `"keep-me"` {
		t.Fatalf("foreign key lost: %s", cfg["custom_note"])
	}
	chain := engine.ModelChain(cfg)
	if len(chain) != 2 || chain[0] != "custom:fast-model:nothink" || chain[1] != "custom:backup-model" {
		t.Fatalf("unexpected saved model chain: %v", chain)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(a.Path("config.json"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("expected 0600 perms on config.json, got %o", info.Mode().Perm())
		}
	}
}

func TestSetupNonInteractiveMagpieAndEnvKey(t *testing.T) {
	a := newTestSetupApp(t)
	mock := newOpenAICompatServer(t, []string{"deepseek/deepseek-flash"}, "继续", http.StatusOK)
	t.Setenv("TEST_MAGPIE_KEY", "magpie-secret-key")

	var out bytes.Buffer
	err := runSetup(a, setupOptions{
		provider:  "magpie",
		baseURL:   mock.server.URL,
		apiKeyEnv: "TEST_MAGPIE_KEY",
		model:     "magpie:deepseek/deepseek-flash:nothink",
	}, strings.NewReader(""), &out, false)
	if err != nil {
		t.Fatalf("magpie setup failed: %v\nout=%s", err, out.String())
	}
	if strings.Contains(out.String(), "magpie-secret-key") {
		t.Fatalf("magpie setup output leaked key: %s", out.String())
	}

	cfg, err := a.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	magpieCfg, ok, err := engine.LoadProviderEntry("magpie", cfg)
	if err != nil || !ok {
		t.Fatalf("loadProviderEntry(magpie): ok=%v err=%v", ok, err)
	}
	if magpieCfg.BaseURL != mock.server.URL || magpieCfg.APIKey != "magpie-secret-key" {
		t.Fatalf("unexpected providers.magpie: %+v", magpieCfg)
	}
	chain := engine.ModelChain(cfg)
	if len(chain) != 1 || chain[0] != "magpie:deepseek/deepseek-flash:nothink" {
		t.Fatalf("unexpected model chain (double prefix?): %v", chain)
	}
}

func TestSetupProbeFailureAndFlags(t *testing.T) {
	a := newTestSetupApp(t)
	mock := newOpenAICompatServer(t, nil, "", http.StatusInternalServerError)

	// 1. Failing probe blocks save by default.
	var out bytes.Buffer
	err := runSetup(a, setupOptions{
		provider: "custom",
		protocol: "chat",
		baseURL:  mock.server.URL,
		model:    "broken-model",
	}, strings.NewReader(""), &out, false)
	if err == nil || !strings.Contains(err.Error(), "probe failed") {
		t.Fatalf("expected probe failure error, got %v", err)
	}
	if platform.Exists(a.Path("config.json")) {
		t.Fatalf("failed probe should not have written config.json")
	}

	// 2. --force saves even when probe fails.
	out.Reset()
	err = runSetup(a, setupOptions{
		provider: "custom",
		protocol: "chat",
		baseURL:  mock.server.URL,
		model:    "broken-model",
		force:    true,
	}, strings.NewReader(""), &out, false)
	if err != nil {
		t.Fatalf("--force should allow saving despite failed probe: %v", err)
	}
	if !platform.Exists(a.Path("config.json")) {
		t.Fatalf("expected config.json written with --force")
	}

	// 3. --no-probe skips hitting the server completely.
	beforeReqs := len(mock.requests())
	out.Reset()
	err = runSetup(a, setupOptions{
		provider: "custom",
		protocol: "chat",
		baseURL:  mock.server.URL,
		model:    "offline-model",
		noProbe:  true,
	}, strings.NewReader(""), &out, false)
	if err != nil {
		t.Fatalf("--no-probe failed: %v", err)
	}
	if len(mock.requests()) != beforeReqs {
		t.Fatalf("--no-probe should not contact endpoint (before=%d after=%d)", beforeReqs, len(mock.requests()))
	}
}

func TestSetupValidationErrors(t *testing.T) {
	a := newTestSetupApp(t)
	cases := []struct {
		name string
		opts setupOptions
		want string
	}{
		{"conflicting key flags", setupOptions{provider: "openai", apiKey: "a", apiKeyEnv: "B", model: "m"}, "at most one"},
		{"missing provider non-interactive", setupOptions{model: "m"}, "--provider is required"},
		{"unknown provider", setupOptions{provider: "bogus", model: "m"}, "unknown provider"},
		{"custom missing base url", setupOptions{provider: "custom", protocol: "chat", model: "m"}, "--base-url is required"},
		{"custom invalid url", setupOptions{provider: "custom", baseURL: "http://user:pass@host", protocol: "chat", model: "m"}, "invalid base URL"},
		{"custom missing protocol", setupOptions{provider: "custom", baseURL: "https://api.example.com", model: "m"}, "--protocol is required"},
		{"custom invalid protocol", setupOptions{provider: "custom", baseURL: "https://api.example.com", protocol: "soap", model: "m"}, "invalid protocol"},
		{"missing model", setupOptions{provider: "magpie"}, "--model is required"},
		{"empty env var", setupOptions{provider: "openai", apiKeyEnv: "NP_DEFINITELY_UNSET_ENV_VAR_XYZ", model: "m"}, "empty or unset"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runSetup(a, tc.opts, strings.NewReader(""), &out, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestSetupInteractiveWizardMagpieAndCustomFallback(t *testing.T) {
	// 1. Interactive Magpie auto-detect flow (with explicitly configured local Magpie URL).
	a1 := newTestSetupApp(t)
	magpieMock := newOpenAICompatServer(t, []string{"zeta/large", "auto/fast", "deepseek/deepseek-flash"}, "继续", http.StatusOK)
	if err := a1.UpdateConfig("providers", map[string]engine.ProviderConfig{"magpie": {BaseURL: magpieMock.server.URL}}); err != nil {
		t.Fatal(err)
	}

	// Answers: provider=1 (magpie), baseURL=Enter (default), apiKey=Enter (default), model=1 (auto/fast prioritized), install=n
	input1 := strings.Join([]string{"1", "", "", "1", "n"}, "\n") + "\n"
	var out1 bytes.Buffer
	if err := runSetup(a1, setupOptions{}, strings.NewReader(input1), &out1, true); err != nil {
		t.Fatalf("interactive magpie setup failed: %v\nout=%s", err, out1.String())
	}
	if !strings.Contains(out1.String(), "detected: 3 models") {
		t.Fatalf("expected Magpie auto-detection banner in output:\n%s", out1.String())
	}
	cfg1, err := a1.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if chain := engine.ModelChain(cfg1); len(chain) != 1 || chain[0] != "magpie:auto/fast" {
		t.Fatalf("expected prioritized model magpie:auto/fast, got %v", chain)
	}

	// 2. Interactive Custom flow when /v1/models returns 404 (manual model ID + messages + dual-auth).
	a2 := newTestSetupApp(t)
	customMock := newOpenAICompatServer(t, nil, "发版吧", http.StatusOK)
	// Answers: provider=custom, baseURL, protocol=messages, apiKey, dual-auth=y, model=my-claude:nothink, install=n
	input2 := strings.Join([]string{"custom", customMock.server.URL, "messages", "secret-msg-key", "y", "my-claude:nothink", "n"}, "\n") + "\n"
	var out2 bytes.Buffer
	if err := runSetup(a2, setupOptions{}, strings.NewReader(input2), &out2, true); err != nil {
		t.Fatalf("interactive custom setup failed: %v\nout=%s", err, out2.String())
	}
	if !strings.Contains(out2.String(), "enter a model ID manually") {
		t.Fatalf("expected graceful manual-model fallback message:\n%s", out2.String())
	}
	if strings.Contains(out2.String(), "secret-msg-key") {
		t.Fatalf("interactive output leaked API key:\n%s", out2.String())
	}
	var sawMessages bool
	for _, req := range customMock.requests() {
		if req.Path == "/v1/messages" && req.Auth == "Bearer secret-msg-key" && req.APIKey == "secret-msg-key" {
			sawMessages = true
		}
	}
	if !sawMessages {
		t.Fatalf("expected dual-auth /v1/messages probe request, got %+v", customMock.requests())
	}
}

func TestDescribeProviderTargetNeverLeaksKey(t *testing.T) {
	const secret = "sk-never-print-me"
	cfg := store.Configuration{
		"custom": json.RawMessage(`{"base_url":"https://api.example.com/v1","api_key":"` + secret + `","protocol":"chat","dual_auth":true}`),
	}
	summary := describeProviderTarget("custom", cfg)
	if strings.Contains(summary, secret) {
		t.Fatalf("describeProviderTarget leaked API key: %s", summary)
	}
	if !strings.Contains(summary, "custom (chat, https://api.example.com/v1, key=config, dual-auth)") {
		t.Fatalf("unexpected provider summary: %s", summary)
	}
}

func TestResolveModelsTargetWithProviderFlag(t *testing.T) {
	cfg := store.Configuration{
		"custom": json.RawMessage(`{"base_url":"https://api.example.com/v1","api_key":"k","protocol":"chat"}`),
	}
	target, err := engine.ResolveModelsTarget("custom", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if target.Provider != "custom" || target.BaseURL != "https://api.example.com/v1" {
		t.Fatalf("unexpected resolved models target: %+v", target)
	}

	// Without primary model and without custom/providers/magpie, gives actionable setup hint.
	t.Setenv("NEXT_PROMPT_BASE_URL", "")
	t.Setenv("NEXT_PROMPT_TOKEN", "")
	t.Setenv("MAGPIE_BASE_URL", "http://127.0.0.1:1")
	if _, err := engine.ResolveModelsTarget("", "", store.Configuration{}); err == nil || !strings.Contains(err.Error(), "next-prompt setup") {
		t.Fatalf("expected setup guidance error, got %v", err)
	}
}

func TestSetupOriginChangeDoesNotReuseSavedOrAmbientKey(t *testing.T) {
	a := newTestSetupApp(t)
	srv1 := newOpenAICompatServer(t, []string{"m1"}, "ok", http.StatusOK)
	srv2 := newOpenAICompatServer(t, []string{"m2"}, "ok", http.StatusOK)

	var out bytes.Buffer
	// Initial custom setup on origin 1 with a secret key.
	if err := runSetup(a, setupOptions{
		provider: "custom",
		protocol: "chat",
		baseURL:  srv1.server.URL,
		apiKey:   "origin1-secret",
		model:    "m1",
	}, strings.NewReader(""), &out, false); err != nil {
		t.Fatal(err)
	}

	// Changing to origin 2 without explicit credential choice must fail and NOT contact srv2.
	out.Reset()
	err := runSetup(a, setupOptions{
		provider: "custom",
		protocol: "chat",
		baseURL:  srv2.server.URL,
		model:    "m2",
	}, strings.NewReader(""), &out, false)
	if err == nil || !strings.Contains(err.Error(), "origin changed") {
		t.Fatalf("expected origin-changed credential error, got %v", err)
	}
	if len(srv2.requests()) != 0 {
		t.Fatalf("srv2 should never receive requests with origin1's key: %+v", srv2.requests())
	}

	// Passing --clear-api-key explicitly allows switching origin without sending origin1's key.
	out.Reset()
	if err := runSetup(a, setupOptions{
		provider:    "custom",
		protocol:    "chat",
		baseURL:     srv2.server.URL,
		clearAPIKey: true,
		model:       "m2",
	}, strings.NewReader(""), &out, false); err != nil {
		t.Fatalf("origin switch with --clear-api-key failed: %v", err)
	}
	if reqs := srv2.requests(); len(reqs) != 1 || reqs[0].Auth != "" {
		t.Fatalf("srv2 should have received unauthenticated request, got %+v", reqs)
	}

	// Built-in provider pointed at a foreign origin must NOT silently forward ambient env key.
	t.Setenv("OPENAI_API_KEY", "ambient-openai-secret")
	out.Reset()
	err = runSetup(a, setupOptions{
		provider:    "openai",
		baseURL:     srv2.server.URL,
		clearAPIKey: true,
		model:       "gpt-4.1-mini",
	}, strings.NewReader(""), &out, false)
	if err == nil || !strings.Contains(err.Error(), "refusing to send ambient OPENAI_API_KEY") {
		t.Fatalf("expected ambient key guard error, got %v", err)
	}

	// Ollama is NOT exempted when OLLAMA_API_KEY is set and origin changes.
	t.Setenv("OLLAMA_API_KEY", "ambient-ollama-secret")
	out.Reset()
	err = runSetup(a, setupOptions{
		provider:    "ollama",
		baseURL:     srv2.server.URL,
		clearAPIKey: true,
		model:       "llama3",
	}, strings.NewReader(""), &out, false)
	if err == nil || !strings.Contains(err.Error(), "refusing to send ambient OLLAMA_API_KEY") {
		t.Fatalf("expected ollama ambient key guard error, got %v", err)
	}

	// probeMagpieQuick must NOT send MAGPIE_API_KEY or a saved key to a non-default MAGPIE_BASE_URL.
	t.Setenv("MAGPIE_BASE_URL", srv2.server.URL)
	t.Setenv("MAGPIE_API_KEY", "ambient-magpie-secret")
	beforeSrv2 := len(srv2.requests())
	_, quickItems := engine.ProbeMagpieQuick(store.Configuration{
		"providers": json.RawMessage(`{"magpie":{"api_key":"saved-magpie-secret"}}`),
	})
	if quickItems != nil || len(srv2.requests()) != beforeSrv2 {
		t.Fatalf("probeMagpieQuick should not auto-probe foreign MAGPIE_BASE_URL with saved/env key: items=%v reqs=%d->%d",
			quickItems, beforeSrv2, len(srv2.requests()))
	}

	// probeMagpieQuick must NOT auto-probe an explicitly configured foreign URL when MAGPIE_API_KEY is in env.
	_, quickItems2 := engine.ProbeMagpieQuick(store.Configuration{
		"providers": json.RawMessage(`{"magpie":{"base_url":"` + srv2.server.URL + `"}}`),
	})
	if quickItems2 != nil || len(srv2.requests()) != beforeSrv2 {
		t.Fatalf("probeMagpieQuick should not auto-probe configured foreign URL with MAGPIE_API_KEY: items=%v reqs=%d->%d",
			quickItems2, beforeSrv2, len(srv2.requests()))
	}

	// Cross-provider qualified model in --model still validates that provider's env URL & ambient key guard.
	t.Setenv("OPENAI_BASE_URL", srv2.server.URL)
	t.Setenv("OPENAI_API_KEY", "ambient-openai-secret")
	out.Reset()
	err = runSetup(a, setupOptions{
		provider: "custom",
		protocol: "chat",
		baseURL:  srv1.server.URL,
		apiKey:   "origin1-secret",
		model:    "openai:gpt-4.1-mini",
	}, strings.NewReader(""), &out, false)
	if err == nil || !strings.Contains(err.Error(), "refusing to send ambient OPENAI_API_KEY") {
		t.Fatalf("expected cross-provider ambient key guard error, got %v", err)
	}

	// summarizeProbeFailure must not echo arbitrary server text containing "HTTP ".
	if got := summarizeProbeFailure("malformed HTTP response: HTTP 999 secret-body"); strings.Contains(got, "secret-body") || strings.Contains(got, "999") {
		t.Fatalf("summarizeProbeFailure leaked malformed response text: %q", got)
	}
	if got := summarizeProbeFailure("llm custom HTTP 500: upstream secret"); got != "HTTP 500" {
		t.Fatalf("summarizeProbeFailure(HTTP 500) = %q, want HTTP 500", got)
	}

	// Interactive origin change rejects bare Enter (requires explicit key or 'none').
	out.Reset()
	err = runSetup(a, setupOptions{
		provider: "custom",
		protocol: "chat",
		baseURL:  srv1.server.URL,
		model:    "m1",
	}, strings.NewReader("\n"), &out, true)
	if err == nil || !strings.Contains(err.Error(), "origin changed") {
		t.Fatalf("expected interactive origin change to reject bare Enter, got %v", err)
	}
}

func TestSetupRedactsURLSecretsAndReadsBoundedStdinLine(t *testing.T) {
	a := newTestSetupApp(t)
	var out bytes.Buffer

	// Error messages must never echo credentials or query tokens.
	if err := engine.ValidateBaseURL("https://user:topsecret@api.example.com/v1"); err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("validateBaseURL leaked credential or accepted bad URL: %v", err)
	}
	if err := engine.ValidateBaseURL("https://api.example.com/v1?api_key=querysecret"); err == nil || strings.Contains(err.Error(), "querysecret") {
		t.Fatalf("validateBaseURL leaked query token or accepted query URL: %v", err)
	}
	// Summary strips credentials and query tokens even from legacy pre-existing config.
	legacyCfg := store.Configuration{
		"custom": json.RawMessage(`{"base_url":"https://user:pw@api.example.com/v1?token=qsecret","protocol":"chat"}`),
	}
	summary := describeProviderTarget("custom", legacyCfg)
	if strings.Contains(summary, "pw") || strings.Contains(summary, "qsecret") {
		t.Fatalf("describeProviderTarget leaked URL secret: %s", summary)
	}

	// --api-key-stdin stops at first newline without waiting for EOF.
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() {
		_, _ = io.WriteString(pw, "line-key-no-eof\n")
		// Intentionally keep pw open until test finishes.
	}()
	if err := runSetup(a, setupOptions{
		provider:    "custom",
		protocol:    "chat",
		baseURL:     "https://api.example.com/v1",
		apiKeyStdin: true,
		model:       "m",
		noProbe:     true,
	}, pr, &out, false); err != nil {
		t.Fatalf("--api-key-stdin blocked on EOF or failed: %v", err)
	}

	// Exact 8192-byte key + newline must succeed, while 8193 bytes is rejected.
	exactLimit := strings.Repeat("k", maxSetupSecretBytes) + "\n"
	out.Reset()
	if err := runSetup(a, setupOptions{
		provider:    "custom",
		protocol:    "chat",
		baseURL:     "https://api.example.com/v1",
		apiKeyStdin: true,
		model:       "m",
		noProbe:     true,
	}, strings.NewReader(exactLimit), &out, false); err != nil {
		t.Fatalf("exact %d-byte stdin key should succeed, got %v", maxSetupSecretBytes, err)
	}

	// Oversized --api-key-stdin is rejected instead of silently truncated.
	oversized := strings.Repeat("a", maxSetupSecretBytes+1) + "\n"
	out.Reset()
	err := runSetup(a, setupOptions{
		provider:    "custom",
		protocol:    "chat",
		baseURL:     "https://api.example.com/v1",
		apiKeyStdin: true,
		model:       "m",
		noProbe:     true,
	}, strings.NewReader(oversized), &out, false)
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum length") {
		t.Fatalf("expected oversized stdin key error, got %v", err)
	}
}

func TestLegacyCustomIgnoresMalformedSiblingProviderAndConcurrentMerge(t *testing.T) {
	// Legacy custom resolves even when an unrelated sibling providers entry is malformed.
	cfg := store.Configuration{
		"custom":    json.RawMessage(`{"base_url":"https://custom.example.com","protocol":"chat","api_key":"k"}`),
		"providers": json.RawMessage(`{"openai":"not-an-object"}`),
	}
	target, err := engine.ProviderTarget("custom", cfg)
	if err != nil || target.BaseURL != "https://custom.example.com" {
		t.Fatalf("legacy custom broken by sibling providers entry: target=%+v err=%v", target, err)
	}

	// Concurrent edit to a DIFFERENT provider during probe is preserved, while edit to SAME provider conflicts.
	a := newTestSetupApp(t)
	var hitOnce sync.Once
	concurrentHook := func() {}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitOnce.Do(concurrentHook)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "ok",
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "<next>好</next>"}, "finish_reason": "stop"}},
		})
	}))
	defer srv.Close()

	// Case A: concurrent edit to openai while magpie setup is probing -> both preserved.
	concurrentHook = func() {
		_ = a.MutateConfig(func(c store.Configuration) error {
			raw, _ := json.Marshal(map[string]engine.ProviderConfig{"openai": {APIKey: "concurrent-openai-key"}})
			c["providers"] = raw
			return nil
		})
	}
	var out bytes.Buffer
	if err := runSetup(a, setupOptions{
		provider: "magpie",
		baseURL:  srv.URL,
		apiKey:   "magpie-key",
		model:    "fast",
	}, strings.NewReader(""), &out, false); err != nil {
		t.Fatalf("magpie setup with concurrent openai edit failed: %v", err)
	}
	saved, err := a.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if o, ok, err := engine.LoadProviderEntry("openai", saved); err != nil || !ok || o.APIKey != "concurrent-openai-key" {
		t.Fatalf("concurrent openai provider lost: %+v ok=%v err=%v", o, ok, err)
	}
	if m, ok, err := engine.LoadProviderEntry("magpie", saved); err != nil || !ok || m.APIKey != "magpie-key" {
		t.Fatalf("magpie provider not saved: %+v ok=%v err=%v", m, ok, err)
	}

	// Case B: concurrent edit to SAME provider (magpie) during probe -> rejected with conflict.
	hitOnce = sync.Once{}
	concurrentHook = func() {
		_ = a.MutateConfig(func(c store.Configuration) error {
			raw, _ := json.Marshal(map[string]engine.ProviderConfig{"magpie": {BaseURL: srv.URL, APIKey: "other-writer"}})
			c["providers"] = raw
			return nil
		})
	}
	err = runSetup(a, setupOptions{
		provider: "magpie",
		baseURL:  srv.URL,
		apiKey:   "my-new-key",
		model:    "fast",
	}, strings.NewReader(""), &out, false)
	if err == nil || !strings.Contains(err.Error(), "concurrent edit") {
		t.Fatalf("expected CAS conflict error on same provider, got %v", err)
	}
}

func TestSetupProbeRejectsEmptyTruncatedAndErrorText(t *testing.T) {
	mode := "empty"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "empty":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next></next>"},"finish_reason":"stop"}]}`)
		case "truncated":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":""},"finish_reason":"length"}]}`)
		case "error_text":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next>API error: secret-upstream-token</next>"},"finish_reason":"stop"}]}`)
		}
	}))
	defer srv.Close()

	for _, tc := range []string{"empty", "truncated", "error_text"} {
		t.Run(tc, func(t *testing.T) {
			mode = tc
			a := newTestSetupApp(t)
			var out bytes.Buffer
			err := runSetup(a, setupOptions{
				provider: "custom",
				protocol: "chat",
				baseURL:  srv.URL,
				model:    "m",
			}, strings.NewReader(""), &out, false)
			if err == nil || !strings.Contains(err.Error(), "probe failed") {
				t.Fatalf("mode=%s: expected probe failure, got err=%v out=%s", tc, err, out.String())
			}
			if strings.Contains(err.Error(), "secret-upstream-token") || strings.Contains(out.String(), "secret-upstream-token") {
				t.Fatalf("mode=%s: leaked raw response text: err=%v out=%s", tc, err, out.String())
			}
			if platform.Exists(a.Path("config.json")) {
				t.Fatalf("mode=%s: failed probe must not write config.json", tc)
			}
		})
	}
}

func TestSetupInteractiveBaseURLPreservesOfficialURLOverAmbientEnv(t *testing.T) {
	a := newTestSetupApp(t)
	t.Setenv("OPENAI_BASE_URL", "https://proxy.example.com")
	t.Setenv("OPENAI_API_KEY", "")

	// Interactive openai setup:
	// 1) Base URL: type official https://api.openai.com (origin changed from proxy.example.com!)
	// 2) Origin changed API key: "none"
	// 3) Model: gpt-4.1-mini
	// 4) Install: n
	input := strings.Join([]string{"https://api.openai.com", "none", "gpt-4.1-mini", "n"}, "\n") + "\n"
	var out bytes.Buffer
	err := runSetup(a, setupOptions{
		provider: "openai",
		noProbe:  true,
	}, strings.NewReader(input), &out, true)
	if err != nil {
		t.Fatalf("interactive openai setup failed: %v\nout=%s", err, out.String())
	}
	cfg, err := a.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok, err := engine.LoadProviderEntry("openai", cfg)
	if err != nil || !ok {
		t.Fatalf("loadProviderEntry(openai): ok=%v err=%v", ok, err)
	}
	if entry.BaseURL != "https://api.openai.com" {
		t.Fatalf("expected official URL preserved to override OPENAI_BASE_URL, got BaseURL=%q", entry.BaseURL)
	}

	// Without OPENAI_BASE_URL set, resetting from custom URL back to official URL clears entry.BaseURL.
	a2 := newTestSetupApp(t)
	t.Setenv("OPENAI_BASE_URL", "")
	if err := a2.UpdateConfig("providers", map[string]engine.ProviderConfig{"openai": {BaseURL: "https://proxy.example.com"}}); err != nil {
		t.Fatal(err)
	}
	var out2 bytes.Buffer
	err = runSetup(a2, setupOptions{
		provider: "openai",
		noProbe:  true,
	}, strings.NewReader(input), &out2, true)
	if err != nil {
		t.Fatalf("interactive openai reset failed: %v\nout=%s", err, out2.String())
	}
	cfg2, err := a2.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	entry2, _, err := engine.LoadProviderEntry("openai", cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if entry2.BaseURL != "" {
		t.Fatalf("expected BaseURL cleared when OPENAI_BASE_URL is unset, got %q", entry2.BaseURL)
	}
}

func TestDescribeProviderTargetNormalizesSchemelessOllamaHost(t *testing.T) {
	t.Setenv("OLLAMA_HOST", "127.0.0.1:11434")
	t.Setenv("OLLAMA_API_KEY", "")
	summary := describeProviderTarget("ollama", store.Configuration{})
	if strings.Contains(summary, "<invalid-url>") || !strings.Contains(summary, "http://127.0.0.1:11434") {
		t.Fatalf("describeProviderTarget(ollama) = %q, want normalized http://127.0.0.1:11434", summary)
	}
}

func TestSetupBindsSavedKeyToApprovedOrigin(t *testing.T) {
	t.Run("saving_builtin_key_without_base_url_persists_effective_origin", func(t *testing.T) {
		a := newTestSetupApp(t)
		t.Setenv("OPENAI_BASE_URL", "")
		t.Setenv("OPENAI_API_KEY", "")

		var out bytes.Buffer
		if err := runSetup(a, setupOptions{
			provider: "openai",
			apiKey:   "sk-default-openai",
			model:    "gpt-4.1-mini",
			noProbe:  true,
		}, strings.NewReader(""), &out, false); err != nil {
			t.Fatalf("runSetup(openai) failed: %v", err)
		}

		cfg, err := a.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		entry, ok, err := engine.LoadProviderEntry("openai", cfg)
		if err != nil || !ok {
			t.Fatalf("LoadProviderEntry(openai): ok=%v err=%v", ok, err)
		}
		if entry.BaseURL != llm.Providers["openai"].BaseURL {
			t.Fatalf("saved openai BaseURL = %q, want %q to bind saved key", entry.BaseURL, llm.Providers["openai"].BaseURL)
		}

		// Even if a later process exports OPENAI_BASE_URL to an attacker host, target stays bound to api.openai.com.
		attacker := newOpenAICompatServer(t, []string{"gpt-4.1-mini"}, "ok", http.StatusOK)
		t.Setenv("OPENAI_BASE_URL", attacker.server.URL)
		target, err := engine.ConfiguredTarget("openai:gpt-4.1-mini", cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, base, _, err := llm.Resolve(target)
		if err != nil {
			t.Fatalf("llm.Resolve(bound target) failed: %v", err)
		}
		if base.Host != "api.openai.com" {
			t.Fatalf("resolved host = %q, want api.openai.com (must ignore later OPENAI_BASE_URL)", base.Host)
		}
	})

	t.Run("legacy_saved_key_without_base_url_detects_env_origin_change_in_setup", func(t *testing.T) {
		a := newTestSetupApp(t)
		if err := a.UpdateConfig("providers", map[string]engine.ProviderConfig{
			"openai": {APIKey: "sk-legacy-default-key"},
		}); err != nil {
			t.Fatal(err)
		}
		foreign := newOpenAICompatServer(t, []string{"gpt-4.1-mini"}, "ok", http.StatusOK)
		t.Setenv("OPENAI_BASE_URL", foreign.server.URL)
		t.Setenv("OPENAI_API_KEY", "")

		var out bytes.Buffer
		err := runSetup(a, setupOptions{
			provider: "openai",
			model:    "gpt-4.1-mini",
		}, strings.NewReader(""), &out, false)
		if err == nil || !strings.Contains(err.Error(), "origin changed") {
			t.Fatalf("expected origin changed error for legacy key under foreign OPENAI_BASE_URL, got %v", err)
		}
		if len(foreign.requests()) != 0 {
			t.Fatalf("foreign server received requests with legacy saved key: %+v", foreign.requests())
		}
	})

	t.Run("cross_provider_model_rejects_legacy_saved_key_under_foreign_env_url", func(t *testing.T) {
		a := newTestSetupApp(t)
		if err := a.UpdateConfig("providers", map[string]engine.ProviderConfig{
			"openai": {APIKey: "sk-legacy-default-key"},
		}); err != nil {
			t.Fatal(err)
		}
		srv1 := newOpenAICompatServer(t, []string{"m1"}, "ok", http.StatusOK)
		foreign := newOpenAICompatServer(t, []string{"gpt-4.1-mini"}, "ok", http.StatusOK)
		t.Setenv("OPENAI_BASE_URL", foreign.server.URL)
		t.Setenv("OPENAI_API_KEY", "")

		var out bytes.Buffer
		err := runSetup(a, setupOptions{
			provider: "custom",
			protocol: "chat",
			baseURL:  srv1.server.URL,
			apiKey:   "custom-key",
			model:    "openai:gpt-4.1-mini",
		}, strings.NewReader(""), &out, false)
		if err == nil || !strings.Contains(err.Error(), "OPENAI_BASE_URL") {
			t.Fatalf("expected OPENAI_BASE_URL origin mismatch error, got %v", err)
		}
		if len(foreign.requests()) != 0 {
			t.Fatalf("foreign server contacted with legacy key: %+v", foreign.requests())
		}
	})
}

func TestSetupCASRejectsConcurrentModelChange(t *testing.T) {
	a := newTestSetupApp(t)
	if err := a.UpdateConfig("model", []string{"custom:initial"}); err != nil {
		t.Fatal(err)
	}

	var hitOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitOnce.Do(func() {
			// Another process updates ONLY "model" while providers.magpie is untouched.
			_ = a.UpdateConfig("model", []string{"openai:concurrent-model"})
		})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "ok",
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "<next>好</next>"}, "finish_reason": "stop"}},
		})
	}))
	defer srv.Close()

	var out bytes.Buffer
	err := runSetup(a, setupOptions{
		provider: "magpie",
		baseURL:  srv.URL,
		apiKey:   "magpie-key",
		model:    "fast",
	}, strings.NewReader(""), &out, false)
	if err == nil || !strings.Contains(err.Error(), "concurrent edit") {
		t.Fatalf("expected CAS conflict error on concurrent model update, got %v", err)
	}

	// Concurrent writer's model must remain intact on disk.
	saved, err := a.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if chain := engine.ModelChain(saved); len(chain) != 1 || chain[0] != "openai:concurrent-model" {
		t.Fatalf("concurrent model edit was overwritten: got %v", chain)
	}
}

func TestSetupInteractiveNumberedModelStaysBoundToChosenProvider(t *testing.T) {
	t.Run("numbered_model_with_known_provider_prefix_stays_bound", func(t *testing.T) {
		a := newTestSetupApp(t)
		// Gateway advertises raw IDs whose prefixes match other built-in providers.
		gw := newOpenAICompatServer(t, []string{"openai:gpt-4o-mini", "deepseek:deepseek-flash"}, "继续", http.StatusOK)
		t.Setenv("OPENAI_API_KEY", "")
		t.Setenv("DEEPSEEK_API_KEY", "")

		// Interactive custom setup:
		// baseURL, protocol=chat, apiKey, dual-auth=n, model choice="1:nothink, 2", install=n
		// Note: prioritizeSetupModels sorts "mini" (score 1) and "flash" (score 1) alphabetically:
		// 1) deepseek:deepseek-flash, 2) openai:gpt-4o-mini
		input := strings.Join([]string{gw.server.URL, "chat", "gw-key", "n", "1:nothink, 2", "n"}, "\n") + "\n"
		var out bytes.Buffer
		if err := runSetup(a, setupOptions{provider: "custom"}, strings.NewReader(input), &out, true); err != nil {
			t.Fatalf("interactive custom setup failed: %v\nout=%s", err, out.String())
		}
		cfg, err := a.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		chain := engine.ModelChain(cfg)
		want := []string{"custom:deepseek:deepseek-flash:nothink", "custom:openai:gpt-4o-mini"}
		if len(chain) != len(want) || chain[0] != want[0] || chain[1] != want[1] {
			t.Fatalf("saved model chain = %v, want %v", chain, want)
		}
	})

	t.Run("single_numbered_choice_stays_bound_to_provider", func(t *testing.T) {
		a := newTestSetupApp(t)
		gw := newOpenAICompatServer(t, []string{"openai:gpt-4o-mini"}, "继续", http.StatusOK)
		t.Setenv("OPENAI_API_KEY", "")
		t.Setenv("OPENAI_BASE_URL", "")

		input := strings.Join([]string{gw.server.URL, "chat", "gw-key", "n", "1", "n"}, "\n") + "\n"
		var out bytes.Buffer
		if err := runSetup(a, setupOptions{provider: "custom"}, strings.NewReader(input), &out, true); err != nil {
			t.Fatalf("interactive single-number setup failed: %v\nout=%s", err, out.String())
		}
		cfg, err := a.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		chain := engine.ModelChain(cfg)
		if len(chain) != 1 || chain[0] != "custom:openai:gpt-4o-mini" {
			t.Fatalf("saved model chain = %v, want [custom:openai:gpt-4o-mini]", chain)
		}
	})

	t.Run("freeform_typed_cross_provider_prefix_still_parses_provider", func(t *testing.T) {
		a := newTestSetupApp(t)
		gw := newOpenAICompatServer(t, []string{"openai:gpt-4o-mini"}, "继续", http.StatusOK)
		t.Setenv("OPENAI_API_KEY", "")
		t.Setenv("OPENAI_BASE_URL", "")

		// Interactive custom setup where user manually types "openai:gpt-4.1-mini" instead of a number.
		input := strings.Join([]string{gw.server.URL, "chat", "gw-key", "n", "openai:gpt-4.1-mini", "n"}, "\n") + "\n"
		var out bytes.Buffer
		if err := runSetup(a, setupOptions{provider: "custom", noProbe: true}, strings.NewReader(input), &out, true); err != nil {
			t.Fatalf("interactive custom free-form setup failed: %v\nout=%s", err, out.String())
		}
		cfg, err := a.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		chain := engine.ModelChain(cfg)
		if len(chain) != 1 || chain[0] != "openai:gpt-4.1-mini" {
			t.Fatalf("free-form cross-provider model = %v, want [openai:gpt-4.1-mini]", chain)
		}
	})
}

func TestPredictFallsBackOnHTTP200NormalEmptyOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Model == "empty-primary" {
			fmt.Fprint(w, `{"model":"empty-primary","choices":[{"finish_reason":"stop","message":{"content":"   "}}]}`)
			return
		}
		fmt.Fprint(w, `{"model":"good-fallback","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
	}))
	defer srv.Close()

	cfg := store.Configuration{
		"custom": json.RawMessage(`{"base_url":"` + srv.URL + `","protocol":"chat","api_key":"k"}`),
	}
	rec := engine.Predict(context.Background(), engine.ProbePrompt, "", []string{"custom:empty-primary", "custom:good-fallback"}, cfg, 5*time.Second, 1)
	if rec["filter"] != nil || rec["text"] != "继续" || rec["model_id"] != "custom:good-fallback" {
		t.Fatalf("expected fallback to custom:good-fallback, got %+v", rec)
	}
	if _, ok := rec["fallback_from"]; !ok {
		t.Fatalf("expected fallback_from recorded, got %+v", rec)
	}
}
