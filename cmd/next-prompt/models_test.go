package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestModelJudgeFollowsRespectsEnvOverrideAndCorruptConfigFailsLoudly(t *testing.T) {
	testutil.ClearModelEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.UpdateConfig("model", []string{"magpie:m1"}); err != nil {
		t.Fatal(err)
	}

	// Neither cfg["judge"] nor NEXT_PROMPT_JUDGE set -> prints "(follows the prediction model)".
	outDefault, err := testutil.CaptureStdout(t, func() error { return engine.Model(a, "model", nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outDefault, "(follows the prediction model)") {
		t.Fatalf("expected follows note when judge is unset:\n%s", outDefault)
	}

	// NEXT_PROMPT_JUDGE set while cfg["judge"] unset -> must NOT print "(follows the prediction model)".
	t.Setenv("NEXT_PROMPT_JUDGE", "magpie:j-env")
	outEnv, err := testutil.CaptureStdout(t, func() error { return engine.Model(a, "model", nil) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outEnv, "(follows the prediction model)") || !strings.Contains(outEnv, "magpie:j-env") {
		t.Fatalf("expected env judge without follows note:\n%s", outEnv)
	}

	// Corrupt config.json fails loudly in model/models/probe without writing errors.log.
	bad := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := os.WriteFile(bad.Path("config.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := engine.Model(bad, "model", nil); err == nil {
		t.Fatalf("a.model should fail on corrupt config.json")
	}
	if err := engine.Models(bad, nil, "", false); err == nil {
		t.Fatalf("a.models should fail on corrupt config.json")
	}
	t.Setenv("NEXT_PROMPT_HOME", bad.Data)
	if code := run([]string{"probe"}); code == 0 {
		t.Fatalf("CLI probe should exit non-zero on corrupt config.json")
	}
	if platform.Exists(bad.Path("errors.log")) {
		t.Fatalf("read-only model/models/probe must not create errors.log on corrupt config.json")
	}
}

func TestProbeExitCodesOnUnconfiguredFailedAndFilteredResponses(t *testing.T) {
	testutil.ClearModelEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	t.Setenv("NEXT_PROMPT_HOME", a.Data)
	t.Setenv("HOME", a.Home)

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
		_, _ = testutil.CaptureStdout(t, func() error {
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
	out, _ := testutil.CaptureStdout(t, func() error {
		okCode = run([]string{"probe", "magpie:m"})
		return nil
	})
	if okCode != 0 || !strings.Contains(out, "一起改掉吧") {
		t.Fatalf("passing probe exited %d, out:\n%s", okCode, out)
	}
}

func TestModelsJSON(t *testing.T) {
	testutil.ClearModelEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	t.Setenv("NEXT_PROMPT_HOME", a.Data)
	t.Setenv("HOME", a.Home)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"deepseek-chat","name":"DeepSeek Chat"},{"id":"deepseek-reasoner"}]}`)
	}))
	defer server.Close()
	if err := a.MutateConfig(func(cfg store.Configuration) error {
		cfg["model"] = json.RawMessage(`["deepseek:deepseek-chat"]`)
		cfg["providers"] = json.RawMessage(`{"deepseek":{"base_url":` + fmt.Sprintf("%q", server.URL) + `,"api_key":"sk-test"}}`)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var code int
	out, err := testutil.CaptureStdout(t, func() error {
		code = run([]string{"models", "--provider", "deepseek", "--all", "--json"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("models --json exited %d:\n%s", code, out)
	}
	var got struct {
		Provider string `json:"provider"`
		Total    int    `json:"total"`
		Models   []struct {
			ID        string `json:"id"`
			DisplayID string `json:"display_id"`
			Role      string `json:"role"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid models --json: %v\n%s", err, out)
	}
	if got.Provider != "deepseek" || got.Total != 2 || len(got.Models) != 2 {
		t.Fatalf("unexpected models payload: %+v", got)
	}
	if got.Models[0].ID != "deepseek-chat" || got.Models[0].DisplayID != "deepseek:deepseek-chat" || got.Models[0].Role != "primary" {
		t.Fatalf("unexpected primary model item: %+v", got.Models[0])
	}
}

func TestModelsAndProbeRedactEchoedCredentialsOn200(t *testing.T) {
	testutil.ClearModelEnv(t)
	// Test both a standard long key and a short 7-character token to ensure no length cutoff leaks credentials.
	for _, secret := range []string{"sk-echoed-secret-never-return-12345", "tok1234"} {
		t.Run("secret_"+secret, func(t *testing.T) {
			a := store.App{Home: t.TempDir(), Data: t.TempDir()}
			t.Setenv("NEXT_PROMPT_HOME", a.Data)
			t.Setenv("HOME", a.Home)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/models" {
					fmt.Fprintf(w, `{"data":[{"id":"m-%s","display_name":"Echo %s"}]}`, secret, secret)
					return
				}
				fmt.Fprintf(w, `{"model":"m","choices":[{"message":{"content":"<next>use %s now</next>"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`, secret)
			}))
			defer server.Close()
			if err := a.MutateConfig(func(cfg store.Configuration) error {
				cfg["model"] = json.RawMessage(`["deepseek:deepseek-chat"]`)
				cfg["providers"] = json.RawMessage(`{"deepseek":{"base_url":` + fmt.Sprintf("%q", server.URL) + `,"api_key":` + fmt.Sprintf("%q", secret) + `}}`)
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			modelsOut, err := testutil.CaptureStdout(t, func() error {
				if code := run([]string{"models", "--provider", "deepseek", "--all", "--json"}); code != 0 {
					return fmt.Errorf("models exit %d", code)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Models []struct {
					ID          string `json:"id"`
					DisplayID   string `json:"display_id"`
					DisplayName string `json:"display_name"`
					Redacted    bool   `json:"redacted"`
				} `json:"models"`
			}
			if err := json.Unmarshal([]byte(modelsOut), &got); err != nil {
				t.Fatalf("invalid models json: %v\n%s", err, modelsOut)
			}
			if len(got.Models) != 1 || strings.Contains(modelsOut, secret) ||
				got.Models[0].ID != "m-[redacted]" || got.Models[0].DisplayName != "Echo [redacted]" || !got.Models[0].Redacted {
				t.Fatalf("models --json failed to redact echoed secret and mark redacted=true:\n%s", modelsOut)
			}

			probeOut, err := testutil.CaptureStdout(t, func() error {
				if code := run([]string{"probe", "--runs", "1", "--", "deepseek:deepseek-chat"}); code != 0 {
					return fmt.Errorf("probe exit %d", code)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(probeOut, secret) || !strings.Contains(probeOut, "[redacted]") {
				t.Fatalf("probe failed to redact echoed secret:\n%s", probeOut)
			}
		})
	}
}
