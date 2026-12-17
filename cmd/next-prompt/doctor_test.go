package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestDoctorProbeRejectsEmptyTruncatedErrorTextAndWarnsOnFallback(t *testing.T) {
	testutil.ClearModelEnv(t)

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
			a := store.App{Home: t.TempDir(), Data: t.TempDir()}
			if err := a.UpdateConfig("model", []string{"magpie:m"}); err != nil {
				t.Fatal(err)
			}
			var code int
			out, err := testutil.CaptureStdout(t, func() error {
				var dErr error
				code, dErr = doctor(a, 7, true)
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
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.UpdateConfig("model", []string{"magpie:primary-bad", "magpie:fallback-good"}); err != nil {
			t.Fatal(err)
		}
		var code int
		out, err := testutil.CaptureStdout(t, func() error {
			var dErr error
			code, dErr = doctor(a, 7, true)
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
	testutil.ClearModelEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("NEXT_PROMPT_DISABLE", "1")
	var code int
	out, err := testutil.CaptureStdout(t, func() error {
		var dErr error
		code, dErr = doctor(a, 7, false)
		return dErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || !strings.Contains(out, "NEXT_PROMPT_DISABLE") || strings.Contains(out, "run 'next-prompt on'") {
		t.Fatalf("expected NEXT_PROMPT_DISABLE warning without 'next-prompt on' hint, code=%d out:\n%s", code, out)
	}

	// Both disabled file and NEXT_PROMPT_DISABLE set: name both.
	if err := a.Toggle("disabled", true); err != nil {
		t.Fatal(err)
	}
	outBoth, err := testutil.CaptureStdout(t, func() error {
		var dErr error
		code, dErr = doctor(a, 7, false)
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
	testutil.ClearModelEnv(t)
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
			a := store.App{Home: t.TempDir(), Data: t.TempDir()}
			if err := os.WriteFile(a.Path("config.json"), []byte(tc.config), 0600); err != nil {
				t.Fatal(err)
			}
			var code int
			out, err := testutil.CaptureStdout(t, func() error {
				var dErr error
				code, dErr = doctor(a, 7, false)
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
	testutil.ClearModelEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
		t.Fatal(err)
	}
	now := store.Timestamp(time.Now())
	if err := a.Append(
		store.Record{"v": 1, "kind": "prediction", "ts": now - 10, "sid": "s1", "stop_id": "st1", "source": "claude", "text": nil, "filter": "shadow_cap"},
		store.Record{"v": 1, "kind": "prediction", "ts": now - 5, "sid": "s1", "stop_id": "st2", "source": "claude", "text": nil, "filter": "shadow_cap"},
	); err != nil {
		t.Fatal(err)
	}
	var code int
	out, err := testutil.CaptureStdout(t, func() error {
		var dErr error
		code, dErr = doctor(a, 7, false)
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
		if _, err := doctor(a, bad, false); err == nil {
			t.Errorf("a.doctor(%v, false) unexpectedly succeeded", bad)
		}
	}
}

func TestDoctorExitCodesAndReadOnly(t *testing.T) {
	testutil.ClearModelEnv(t)

	t.Run("missing model exits 1 without creating data dir", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "never-created")
		a := store.App{Home: root, Data: dataDir}
		out, err := testutil.CaptureStdout(t, func() error {
			code, err := doctor(a, 7, false)
			if err != nil {
				return err
			}
			if code != 1 {
				t.Fatalf("doctor code = %d, want 1", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if platform.Exists(dataDir) {
			t.Fatalf("doctor must be strictly read-only, but created %s", dataDir)
		}
		if !strings.Contains(out, "no model configured") || !strings.Contains(out, "status: FAIL") {
			t.Fatalf("unexpected doctor output:\n%s", out)
		}
	})

	t.Run("invalid config exits 1", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := os.WriteFile(a.Path("config.json"), []byte("{broken"), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := testutil.CaptureStdout(t, func() error {
			code, err := doctor(a, 7, false)
			if err != nil {
				return err
			}
			if code != 1 {
				t.Fatalf("doctor code = %d, want 1", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "config.json:") || !strings.Contains(out, "status: FAIL") {
			t.Fatalf("unexpected doctor output:\n%s", out)
		}
	})

	t.Run("broken paseo path exits 1", func(t *testing.T) {
		home := t.TempDir()
		a := store.App{Home: home, Data: t.TempDir()}
		if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		paseoCfg := install.PaseoConfigPath(a)
		if !platform.InsidePath(home, paseoCfg) {
			t.Fatalf("paseoConfigPath %q escaped temp home %q", paseoCfg, home)
		}
		if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
			t.Fatal(err)
		}
		body := `{"pluginsEnabled":true,"plugins":{"next-prompt":{"source":"directory","path":"/no/such/paseo/plugin","enabled":true}}}`
		if err := os.WriteFile(paseoCfg, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := testutil.CaptureStdout(t, func() error {
			code, err := doctor(a, 7, false)
			if err != nil {
				return err
			}
			if code != 1 {
				t.Fatalf("doctor code = %d, want 1", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "BROKEN (missing path)") {
			t.Fatalf("unexpected doctor output:\n%s", out)
		}
	})

	t.Run("warnings only exits 0 and probe reflects connectivity", func(t *testing.T) {
		failMode := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if failMode {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, `{"model":"stub","choices":[{"message":{"content":"<next>一起改掉吧</next>"}}]}`)
		}))
		defer server.Close()
		t.Setenv("MAGPIE_BASE_URL", server.URL)
		t.Setenv("MAGPIE_API_KEY", "fixture")

		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		if err := a.Toggle("disabled", true); err != nil {
			t.Fatal(err)
		}
		now := store.Timestamp(time.Now())
		if err := a.Append(
			store.Record{"v": 1, "kind": "prediction", "ts": now - 10, "sid": "s1", "stop_id": "st1", "source": "claude", "text": nil, "filter": "daily_cap"},
			store.Record{"v": 1, "kind": "prediction", "ts": now - 9, "sid": "s1", "stop_id": "st2", "source": "claude", "text": nil, "filter": "api_error"},
		); err != nil {
			t.Fatal(err)
		}

		out, err := testutil.CaptureStdout(t, func() error {
			code, err := doctor(a, 7, true)
			if err != nil {
				return err
			}
			if code != 0 {
				t.Fatalf("warnings-only + passing probe code = %d, want 0", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"probe: ok", "next-prompt is disabled", "api_error:", "daily_cap hit", "status: OK (3 warning(s))"} {
			if !strings.Contains(out, want) {
				t.Errorf("doctor output missing %q\nfull output:\n%s", want, out)
			}
		}

		failMode = true
		out, err = testutil.CaptureStdout(t, func() error {
			code, err := doctor(a, 7, true)
			if err != nil {
				return err
			}
			if code != 1 {
				t.Fatalf("failing probe code = %d, want 1", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "probe failed") || !strings.Contains(out, "status: FAIL") {
			t.Fatalf("unexpected failing probe output:\n%s", out)
		}
	})
}

func TestDoctorClaudeLodySDKShadowFalsePositiveCarveOuts(t *testing.T) {
	testutil.ClearModelEnv(t)
	now := store.Timestamp(time.Now())
	lodySDKHost := store.Record{"host": "lody", "chain": []any{"claude", "Lody Helper"}, "env": store.Record{"CLAUDE_CODE_ENTRYPOINT": "sdk-ts"}}
	conferSDKHost := store.Record{"host": "lody", "chain": []any{"grok", "confer", "Lody Helper"}, "env": store.Record{"CLAUDE_CODE_ENTRYPOINT": "sdk-ts"}}

	makeShadowTurns := func(source string, host store.Record, delivered any, notified bool) []store.Record {
		var rows []store.Record
		for i := 0; i < 3; i++ {
			id := fmt.Sprintf("%s-%d", source, i)
			rows = append(rows, store.Record{"v": 1, "kind": "stop", "ts": now - float64(60-i), "stop_id": id, "sid": "sess-" + source, "source": source, "host": host, "assistant": "done"})
			pred := store.Record{"v": 1, "kind": "prediction", "ts": now - float64(59-i), "stop_id": id, "sid": "sess-" + source, "source": source, "text": "继续", "filter": nil}
			if delivered != nil {
				pred["delivered"] = delivered
			}
			if notified {
				pred["notified"] = true
			}
			rows = append(rows, pred)
		}
		return rows
	}

	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, a store.App)
		wantWarn  bool
		wantCheck string
	}{
		{
			name: "real claude@lody sdk-ts shadow triggers warning",
			setup: func(t *testing.T, a store.App) {
				if err := a.Append(makeShadowTurns("claude", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn:  true,
			wantCheck: "claude@lody had 3 shadow predictions via sdk-ts without claude-np shim",
		},
		{
			name: "confer inheriting sdk-ts does not warn",
			setup: func(t *testing.T, a store.App) {
				if err := a.Append(makeShadowTurns("claude", conferSDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
		{
			name: "non-claude source inheriting sdk-ts does not warn",
			setup: func(t *testing.T, a store.App) {
				if err := a.Append(makeShadowTurns("devin", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
		{
			name: "delivered=false (showNative) does not warn",
			setup: func(t *testing.T, a store.App) {
				if err := a.Append(makeShadowTurns("claude", lodySDKHost, false, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn:  false,
			wantCheck: "claude@lody",
		},
		{
			name: "notify marker suppresses warning",
			setup: func(t *testing.T, a store.App) {
				if err := a.Toggle("notify", true); err != nil {
					t.Fatal(err)
				}
				if err := a.Append(makeShadowTurns("claude", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
		{
			name: "notified prediction suppresses warning",
			setup: func(t *testing.T, a store.App) {
				if err := a.Append(makeShadowTurns("claude", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
				if err := a.Append(
					store.Record{"v": 1, "kind": "stop", "ts": now - 10, "stop_id": "n1", "sid": "sess-claude", "source": "claude", "host": lodySDKHost, "assistant": "done"},
					store.Record{"v": 1, "kind": "prediction", "ts": now - 9, "stop_id": "n1", "sid": "sess-claude", "source": "claude", "text": "继续", "filter": nil, "notified": true},
				); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
		{
			name: "accepted paste event suppresses warning",
			setup: func(t *testing.T, a store.App) {
				if err := a.Append(makeShadowTurns("claude", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
				if err := a.Append(store.Record{"v": 1, "kind": "accepted", "ts": now - 5, "stop_id": "claude-0", "source": "claude", "via": "paste"}); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := store.App{Home: t.TempDir(), Data: t.TempDir()}
			if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
				t.Fatal(err)
			}
			// The claude-np advice only applies when Claude suggestions are overridden.
			if err := a.UpdateConfig("native_suggestions", map[string]string{"claude": "override"}); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, a)
			out, err := testutil.CaptureStdout(t, func() error {
				code, err := doctor(a, 7, false)
				if err != nil {
					return err
				}
				if code != 0 {
					t.Fatalf("doctor code = %d, want 0", code)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			hasWarn := strings.Contains(out, "without claude-np shim")
			if hasWarn != tc.wantWarn {
				t.Fatalf("claude-np warning = %v, want %v\nfull output:\n%s", hasWarn, tc.wantWarn, out)
			}
			if tc.wantCheck != "" && !strings.Contains(out, tc.wantCheck) {
				t.Fatalf("output missing %q:\n%s", tc.wantCheck, out)
			}
		})
	}
}

func TestV018EvalDoctorLegacyPaseoWarning(t *testing.T) {
	testutil.ClearModelEnv(t)
	t.Setenv("PASEO_HOME", "")
	t.Setenv("NEXT_PROMPT_T3_STATE", filepath.Join(t.TempDir(), "no-t3"))
	t.Setenv("LODY_DATA_DIR", filepath.Join(t.TempDir(), "no-lody"))

	t.Run("legacy existing paseo path emits non-fatal warning and exits 0", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		legacyDir := a.Path("paseo-plugin")
		if err := os.MkdirAll(legacyDir, 0700); err != nil {
			t.Fatal(err)
		}
		paseoCfg := install.PaseoConfigPath(a)
		if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(store.Record{
			"pluginsEnabled": true,
			"plugins": store.Record{
				"next-prompt": store.Record{"source": "directory", "path": legacyDir, "enabled": true},
			},
		})
		if err := os.WriteFile(paseoCfg, body, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := testutil.CaptureStdout(t, func() error {
			code, err := doctor(a, 7, false)
			if err != nil {
				return err
			}
			if code != 0 {
				t.Fatalf("doctor code = %d, want 0 for legacy Paseo warning", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"warnings:", legacyDir, "next-prompt install --only paseo", "status: OK (1 warning(s))"} {
			if !strings.Contains(out, want) {
				t.Errorf("doctor output missing %q\nfull:\n%s", want, out)
			}
		}
	})

	t.Run("managed runtime paseo path produces no warning", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		if _, err := testutil.CaptureStdout(t, func() error {
			return install.Install(a, "runtime", false)
		}); err != nil {
			t.Fatal(err)
		}
		managedDir := install.PaseoManagedPluginPath(a)
		paseoCfg := install.PaseoConfigPath(a)
		if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(store.Record{
			"pluginsEnabled": true,
			"plugins": store.Record{
				"next-prompt": store.Record{"source": "directory", "path": managedDir, "enabled": true},
			},
		})
		if err := os.WriteFile(paseoCfg, body, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := testutil.CaptureStdout(t, func() error {
			code, err := doctor(a, 7, false)
			if err != nil {
				return err
			}
			if code != 0 {
				t.Fatalf("doctor code = %d, want 0", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "legacy") || strings.Contains(out, "warnings:") || !strings.Contains(out, "status: OK\n") {
			t.Fatalf("unexpected warnings for managed Paseo path:\n%s", out)
		}
	})
}

func TestV019DoctorPaseoWarningDistinguishesUnmanagedCustomPath(t *testing.T) {
	testutil.ClearModelEnv(t)
	t.Setenv("PASEO_HOME", "")
	t.Setenv("NEXT_PROMPT_T3_STATE", filepath.Join(t.TempDir(), "no-t3"))
	t.Setenv("LODY_DATA_DIR", filepath.Join(t.TempDir(), "no-lody"))

	a := testutil.ScratchApp(t)
	if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
		t.Fatal(err)
	}
	customDir := filepath.Join(t.TempDir(), "my-custom-paseo-plugin")
	if err := os.MkdirAll(customDir, 0700); err != nil {
		t.Fatal(err)
	}
	paseoCfg := install.PaseoConfigPath(a)
	if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(store.Record{
		"pluginsEnabled": true,
		"plugins": store.Record{
			"next-prompt": store.Record{"source": "directory", "path": customDir, "enabled": true},
		},
	})
	if err := os.WriteFile(paseoCfg, body, 0600); err != nil {
		t.Fatal(err)
	}

	out, err := testutil.CaptureStdout(t, func() error {
		code, err := doctor(a, 7, false)
		if err != nil {
			return err
		}
		if code != 0 {
			t.Fatalf("doctor code = %d, want 0", code)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, customDir) || !strings.Contains(out, "unmanaged") {
		t.Fatalf("doctor output should flag unmanaged custom Paseo path:\n%s", out)
	}
	if strings.Contains(out, "next-prompt install --only paseo") {
		t.Fatalf("doctor advised 'next-prompt install --only paseo' for an unmanaged Paseo path that install refuses to overwrite:\n%s", out)
	}
}

func TestDoctorHerdrModDiagnostics(t *testing.T) {
	testutil.ClearModelEnv(t)

	setupApp := func(t *testing.T) store.App {
		t.Helper()
		a := testutil.RuntimeCLIApp(t)
		if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		return a
	}

	t.Run("installed herdr mod produces no warnings", func(t *testing.T) {
		a := setupApp(t)
		if err := install.Install(a, "herdr", false); err != nil {
			t.Fatal(err)
		}
		var code int
		out, err := testutil.CaptureStdout(t, func() error {
			var dErr error
			code, dErr = doctor(a, 7, false)
			return dErr
		})
		if err != nil || code != 0 || strings.Contains(out, "warnings:") || !strings.Contains(out, "status: OK\n") {
			t.Fatalf("expected clean OK for installed herdr mod: code=%d err=%v\n%s", code, err, out)
		}
	})

	t.Run("incomplete herdr mod warns with repair command", func(t *testing.T) {
		a := setupApp(t)
		if err := install.Install(a, "herdr", false); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(install.HerdrModDir(a), "logic.js")); err != nil {
			t.Fatal(err)
		}
		var code int
		out, err := testutil.CaptureStdout(t, func() error {
			var dErr error
			code, dErr = doctor(a, 7, false)
			return dErr
		})
		if err != nil || code != 0 || !strings.Contains(out, "herdr mod is incomplete") || !strings.Contains(out, "next-prompt install --only herdr") {
			t.Fatalf("expected incomplete warning with exit 0: code=%d err=%v\n%s", code, err, out)
		}
	})

	t.Run("modified herdr mod warns with exit 0", func(t *testing.T) {
		a := setupApp(t)
		if err := install.Install(a, "herdr", false); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(install.HerdrModDir(a), "main.js"), []byte("// local edit\n"), 0644); err != nil {
			t.Fatal(err)
		}
		var code int
		out, err := testutil.CaptureStdout(t, func() error {
			var dErr error
			code, dErr = doctor(a, 7, false)
			return dErr
		})
		if err != nil || code != 0 || !strings.Contains(out, "herdr mod has local modifications") || !strings.Contains(out, "move or remove") {
			t.Fatalf("expected modified warning with exit 0: code=%d err=%v\n%s", code, err, out)
		}
	})

	t.Run("unmanaged herdr mod warns with exit 0", func(t *testing.T) {
		a := setupApp(t)
		testutil.PutInstallFixture(t, filepath.Join(install.HerdrModDir(a), "main.js"), "// custom\n", 0644)
		var code int
		out, err := testutil.CaptureStdout(t, func() error {
			var dErr error
			code, dErr = doctor(a, 7, false)
			return dErr
		})
		if err != nil || code != 0 || !strings.Contains(out, "herdr mod directory is unmanaged") {
			t.Fatalf("expected unmanaged warning with exit 0: code=%d err=%v\n%s", code, err, out)
		}
	})

	t.Run("corrupt herdr manifest fails doctor with exit 1", func(t *testing.T) {
		a := setupApp(t)
		testutil.PutInstallFixture(t, filepath.Join(install.HerdrModDir(a), ".manifest.json"), "{broken", 0600)
		var code int
		out, err := testutil.CaptureStdout(t, func() error {
			var dErr error
			code, dErr = doctor(a, 7, false)
			return dErr
		})
		if err != nil || code != 1 || !strings.Contains(out, "herdr mod invalid") || !strings.Contains(out, "status: FAIL") {
			t.Fatalf("expected hard failure on corrupt manifest: code=%d err=%v\n%s", code, err, out)
		}
	})
}
