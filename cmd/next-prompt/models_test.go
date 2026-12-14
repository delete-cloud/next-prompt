package main

import (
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
