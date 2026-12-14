package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDoctorProbeRejectsEmptyTruncatedErrorTextAndWarnsOnFallback(t *testing.T) {
	clearModelEnv(t)

	mode := "empty"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Model == "primary-bad" {
			http.Error(w, "primary down", http.StatusInternalServerError)
			return
		}
		if req.Model == "fallback-good" {
			fmt.Fprint(w, `{"model":"fallback-good","choices":[{"message":{"content":"<next>一起改掉吧</next>"},"finish_reason":"stop"}]}`)
			return
		}
		switch mode {
		case "empty":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next></next>"},"finish_reason":"stop"}]}`)
		case "truncated":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":""},"finish_reason":"length"}]}`)
		case "error_text":
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next>API error: rate limited</next>"},"finish_reason":"stop"}]}`)
		}
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	for _, tc := range []string{"empty", "truncated", "error_text"} {
		t.Run("probe fails on "+tc, func(t *testing.T) {
			mode = tc
			a := app{home: t.TempDir(), data: t.TempDir()}
			if err := a.updateConfig("model", []string{"magpie:m"}); err != nil {
				t.Fatal(err)
			}
			var code int
			out, err := captureStdout(t, func() error {
				var dErr error
				code, dErr = a.doctor(7, true)
				return dErr
			})
			if err != nil {
				t.Fatal(err)
			}
			if code != 1 || !strings.Contains(out, "probe failed") || !strings.Contains(out, "status: FAIL") {
				t.Fatalf("mode=%s: code=%d want 1, out:\n%s", tc, code, out)
			}
		})
	}

	t.Run("probe warns when primary fails and falls back", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.updateConfig("model", []string{"magpie:primary-bad", "magpie:fallback-good"}); err != nil {
			t.Fatal(err)
		}
		var code int
		out, err := captureStdout(t, func() error {
			var dErr error
			code, dErr = a.doctor(7, true)
			return dErr
		})
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || !strings.Contains(out, "probe: ok (magpie:fallback-good") ||
			!strings.Contains(out, "warnings:") || !strings.Contains(out, "fell back") {
			t.Fatalf("expected fallback warning with exit 0, code=%d out:\n%s", code, out)
		}
	})
}

func TestDoctorNamesDisableEnvWithoutMisleadingOnHint(t *testing.T) {
	clearModelEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("NEXT_PROMPT_DISABLE", "1")
	var code int
	out, err := captureStdout(t, func() error {
		var dErr error
		code, dErr = a.doctor(7, false)
		return dErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || !strings.Contains(out, "NEXT_PROMPT_DISABLE") || strings.Contains(out, "run 'next-prompt on'") {
		t.Fatalf("expected NEXT_PROMPT_DISABLE warning without 'next-prompt on' hint, code=%d out:\n%s", code, out)
	}

	// Both disabled file and NEXT_PROMPT_DISABLE set: name both.
	if err := a.toggle("disabled", true); err != nil {
		t.Fatal(err)
	}
	outBoth, err := captureStdout(t, func() error {
		var dErr error
		code, dErr = a.doctor(7, false)
		return dErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || !strings.Contains(outBoth, "NEXT_PROMPT_DISABLE") || !strings.Contains(outBoth, "next-prompt on") {
		t.Fatalf("expected both NEXT_PROMPT_DISABLE and next-prompt on in warning, code=%d out:\n%s", code, outBoth)
	}
}

func TestDoctorValidatesModelTargetsWithoutProbe(t *testing.T) {
	clearModelEnv(t)
	t.Setenv("NEXT_PROMPT_BASE_URL", "")
	t.Setenv("NEXT_PROMPT_TOKEN", "")
	t.Setenv("NP_SHADOW_BASE_URL", "")
	t.Setenv("NP_SHADOW_TOKEN", "")

	cases := []struct {
		name   string
		config string
	}{
		{"bare model without env", `{"model":["bare-model"]}`},
		{"typoed provider", `{"model":["openia:gpt-4o"]}`},
		{"unconfigured custom", `{"model":["custom:fast"]}`},
		{"broken fallback model", `{"model":["magpie:ok","custom:missing"]}`},
		{"empty model name after prefix", `{"model":["magpie:"]}`},
		{"malformed providers entry", `{"model":["magpie:ok"],"providers":{"magpie":"not-an-object"}}`},
		{"invalid protocol on provider", `{"model":["openai:gpt-4o"],"providers":{"openai":{"protocol":"soap"}}}`},
		{"invalid base_url on provider", `{"model":["openai:gpt-4o"],"providers":{"openai":{"base_url":"ftp://bad"}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := app{home: t.TempDir(), data: t.TempDir()}
			if err := os.WriteFile(a.path("config.json"), []byte(tc.config), 0600); err != nil {
				t.Fatal(err)
			}
			var code int
			out, err := captureStdout(t, func() error {
				var dErr error
				code, dErr = a.doctor(7, false)
				return dErr
			})
			if err != nil {
				t.Fatal(err)
			}
			if code != 1 || !strings.Contains(out, "status: FAIL") {
				t.Fatalf("%s: expected doctor hard failure (code=1), got code=%d out:\n%s", tc.name, code, out)
			}
		})
	}
}

func TestDoctorWarnsOnShadowCapAndValidatesDays(t *testing.T) {
	clearModelEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	if err := a.append(
		record{"v": 1, "kind": "prediction", "ts": now - 10, "sid": "s1", "stop_id": "st1", "source": "claude", "text": nil, "filter": "shadow_cap"},
		record{"v": 1, "kind": "prediction", "ts": now - 5, "sid": "s1", "stop_id": "st2", "source": "claude", "text": nil, "filter": "shadow_cap"},
	); err != nil {
		t.Fatal(err)
	}
	var code int
	out, err := captureStdout(t, func() error {
		var dErr error
		code, dErr = a.doctor(7, false)
		return dErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || !strings.Contains(out, "shadow_cap hit 2 time(s)") {
		t.Fatalf("expected shadow_cap warning, code=%d out:\n%s", code, out)
	}

	// Non-positive and non-finite --days are rejected.
	for _, bad := range []float64{0, -3, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := a.doctor(bad, false); err == nil {
			t.Errorf("a.doctor(%v, false) unexpectedly succeeded", bad)
		}
	}
}
