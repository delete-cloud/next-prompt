package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func isolateAmbientEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"PASEO_HOME",
		"NEXT_PROMPT_T3_STATE",
		"LODY_DATA_DIR",
		"APPDATA",
		"NEXT_PROMPT_LODY_RUNTIMES",
		"NEXT_PROMPT_LODY_ACP_BIN",
		"NP_SHADOW_LODY_RUNTIMES",
		"NP_SHADOW_LODY_ACP_BIN",
	} {
		t.Setenv(key, "")
	}
}

func clearModelEnv(t *testing.T) {
	t.Helper()
	isolateAmbientEnv(t)
	for _, key := range []string{"NEXT_PROMPT_MODEL", "NP_SHADOW_MODEL", "NEXT_PROMPT_JUDGE", "NP_SHADOW_JUDGE",
		"NEXT_PROMPT_DISABLE", "NP_SHADOW_DISABLE"} {
		t.Setenv(key, "")
	}
}

func TestDoctorExitCodesAndReadOnly(t *testing.T) {
	clearModelEnv(t)

	t.Run("missing model exits 1 without creating data dir", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "never-created")
		a := app{home: root, data: dataDir}
		out, err := captureStdout(t, func() error {
			code, err := a.doctor(7, false)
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
		if exists(dataDir) {
			t.Fatalf("doctor must be strictly read-only, but created %s", dataDir)
		}
		if !strings.Contains(out, "no model configured") || !strings.Contains(out, "status: FAIL") {
			t.Fatalf("unexpected doctor output:\n%s", out)
		}
	})

	t.Run("invalid config exits 1", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := os.WriteFile(a.path("config.json"), []byte("{broken"), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := captureStdout(t, func() error {
			code, err := a.doctor(7, false)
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
		a := app{home: home, data: t.TempDir()}
		if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		paseoCfg := a.paseoConfigPath()
		if !insidePath(home, paseoCfg) {
			t.Fatalf("paseoConfigPath %q escaped temp home %q", paseoCfg, home)
		}
		if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
			t.Fatal(err)
		}
		body := `{"pluginsEnabled":true,"plugins":{"next-prompt":{"source":"directory","path":"/no/such/paseo/plugin","enabled":true}}}`
		if err := os.WriteFile(paseoCfg, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := captureStdout(t, func() error {
			code, err := a.doctor(7, false)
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

		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		if err := a.toggle("disabled", true); err != nil {
			t.Fatal(err)
		}
		now := timestamp(time.Now())
		if err := a.append(
			record{"v": 1, "kind": "prediction", "ts": now - 10, "sid": "s1", "stop_id": "st1", "source": "claude", "text": nil, "filter": "daily_cap"},
			record{"v": 1, "kind": "prediction", "ts": now - 9, "sid": "s1", "stop_id": "st2", "source": "claude", "text": nil, "filter": "api_error"},
		); err != nil {
			t.Fatal(err)
		}

		out, err := captureStdout(t, func() error {
			code, err := a.doctor(7, true)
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
		out, err = captureStdout(t, func() error {
			code, err := a.doctor(7, true)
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
	clearModelEnv(t)
	now := timestamp(time.Now())
	lodySDKHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}, "env": record{"CLAUDE_CODE_ENTRYPOINT": "sdk-ts"}}
	conferSDKHost := record{"host": "lody", "chain": []any{"grok", "confer", "Lody Helper"}, "env": record{"CLAUDE_CODE_ENTRYPOINT": "sdk-ts"}}

	makeShadowTurns := func(source string, host record, delivered any, notified bool) []record {
		var rows []record
		for i := 0; i < 3; i++ {
			id := fmt.Sprintf("%s-%d", source, i)
			rows = append(rows, record{"v": 1, "kind": "stop", "ts": now - float64(60-i), "stop_id": id, "sid": "sess-" + source, "source": source, "host": host, "assistant": "done"})
			pred := record{"v": 1, "kind": "prediction", "ts": now - float64(59-i), "stop_id": id, "sid": "sess-" + source, "source": source, "text": "继续", "filter": nil}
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
		setup     func(t *testing.T, a app)
		wantWarn  bool
		wantCheck string
	}{
		{
			name: "real claude@lody sdk-ts shadow triggers warning",
			setup: func(t *testing.T, a app) {
				if err := a.append(makeShadowTurns("claude", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn:  true,
			wantCheck: "claude@lody had 3 shadow predictions via sdk-ts without claude-np shim",
		},
		{
			name: "confer inheriting sdk-ts does not warn",
			setup: func(t *testing.T, a app) {
				if err := a.append(makeShadowTurns("claude", conferSDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
		{
			name: "non-claude source inheriting sdk-ts does not warn",
			setup: func(t *testing.T, a app) {
				if err := a.append(makeShadowTurns("devin", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
		{
			name: "delivered=false (showNative) does not warn",
			setup: func(t *testing.T, a app) {
				if err := a.append(makeShadowTurns("claude", lodySDKHost, false, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn:  false,
			wantCheck: "claude@lody",
		},
		{
			name: "notify marker suppresses warning",
			setup: func(t *testing.T, a app) {
				if err := a.toggle("notify", true); err != nil {
					t.Fatal(err)
				}
				if err := a.append(makeShadowTurns("claude", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
		{
			name: "notified prediction suppresses warning",
			setup: func(t *testing.T, a app) {
				if err := a.append(makeShadowTurns("claude", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
				if err := a.append(
					record{"v": 1, "kind": "stop", "ts": now - 10, "stop_id": "n1", "sid": "sess-claude", "source": "claude", "host": lodySDKHost, "assistant": "done"},
					record{"v": 1, "kind": "prediction", "ts": now - 9, "stop_id": "n1", "sid": "sess-claude", "source": "claude", "text": "继续", "filter": nil, "notified": true},
				); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
		{
			name: "accepted paste event suppresses warning",
			setup: func(t *testing.T, a app) {
				if err := a.append(makeShadowTurns("claude", lodySDKHost, nil, false)...); err != nil {
					t.Fatal(err)
				}
				if err := a.append(record{"v": 1, "kind": "accepted", "ts": now - 5, "stop_id": "claude-0", "source": "claude", "via": "paste"}); err != nil {
					t.Fatal(err)
				}
			},
			wantWarn: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app{home: t.TempDir(), data: t.TempDir()}
			if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
				t.Fatal(err)
			}
			// The claude-np advice only applies when Claude suggestions are overridden.
			if err := a.updateConfig("native_suggestions", map[string]string{"claude": "override"}); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, a)
			out, err := captureStdout(t, func() error {
				code, err := a.doctor(7, false)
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

func TestReplayScopeShadowSinceAndUtilityMetrics(t *testing.T) {
	clearModelEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		text := string(raw)
		if strings.Contains(text, "PREDICTED:") {
			if strings.Contains(text, "PREDICTED: 跑测试") {
				fmt.Fprint(w, `{"model":"judge","choices":[{"message":{"content":"SAME"}}]}`)
			} else {
				fmt.Fprint(w, `{"model":"judge","choices":[{"message":{"content":"DIFFERENT"}}]}`)
			}
			return
		}
		if strings.Contains(text, `"model":"m1"`) {
			fmt.Fprint(w, `{"model":"m1","choices":[{"message":{"content":"<next>跑测试</next>"}}]}`)
		} else {
			fmt.Fprint(w, `{"model":"m2","choices":[{"message":{"content":"<next>换个方案</next>"}}]}`)
		}
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("judge", []string{"magpie:judge"}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	cutoff := now.Add(-2 * time.Hour)
	ts := func(d time.Duration) float64 { return timestamp(now.Add(d)) }
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	conferHost := record{"host": "lody", "chain": []any{"grok", "confer", "Lody Helper"}}

	events := []record{
		// 1. delivered=true -> excluded by shadow scope
		{"v": 1, "kind": "stop", "ts": ts(-50 * time.Minute), "stop_id": "t1", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-49 * time.Minute), "stop_id": "t1", "sid": "s1", "source": "claude", "text": "继续", "filter": nil, "delivered": true},
		{"v": 1, "kind": "prompt", "ts": ts(-48 * time.Minute), "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 2. delivered=false -> excluded by shadow scope
		{"v": 1, "kind": "stop", "ts": ts(-45 * time.Minute), "stop_id": "t2", "sid": "s2", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-44 * time.Minute), "stop_id": "t2", "sid": "s2", "source": "claude", "text": "继续", "filter": nil, "delivered": false},
		{"v": 1, "kind": "prompt", "ts": ts(-43 * time.Minute), "sid": "s2", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 3. notified=true -> excluded by shadow scope
		{"v": 1, "kind": "stop", "ts": ts(-40 * time.Minute), "stop_id": "t3", "sid": "s3", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-39 * time.Minute), "stop_id": "t3", "sid": "s3", "source": "claude", "text": "继续", "filter": nil, "notified": true},
		{"v": 1, "kind": "prompt", "ts": ts(-38 * time.Minute), "sid": "s3", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 4. shadow + accepted paste -> excluded by shadow scope
		{"v": 1, "kind": "stop", "ts": ts(-35 * time.Minute), "stop_id": "t4", "sid": "s4", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-34 * time.Minute), "stop_id": "t4", "sid": "s4", "source": "claude", "text": "继续", "filter": nil},
		{"v": 1, "kind": "accepted", "ts": ts(-33 * time.Minute), "stop_id": "t4", "source": "claude", "via": "paste"},
		{"v": 1, "kind": "prompt", "ts": ts(-32 * time.Minute), "sid": "s4", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 5. shadow before --since -> excluded by --since
		{"v": 1, "kind": "stop", "ts": ts(-4 * time.Hour), "stop_id": "t5", "sid": "s5", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-4*time.Hour + time.Minute), "stop_id": "t5", "sid": "s5", "source": "claude", "text": "继续", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": ts(-4*time.Hour + 2*time.Minute), "sid": "s5", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 6. ELIGIBLE shadow claude turn after --since
		{"v": 1, "kind": "stop", "ts": ts(-20 * time.Minute), "stop_id": "t6", "sid": "s6", "source": "claude", "host": lodyHost, "assistant": "改完了"},
		{"v": 1, "kind": "prediction", "ts": ts(-19 * time.Minute), "stop_id": "t6", "sid": "s6", "source": "claude", "text": "跑测试", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": ts(-18 * time.Minute), "sid": "s6", "source": "claude", "host": lodyHost, "prompt": "跑测试"},

		// 7. ELIGIBLE shadow devin turn after --since
		{"v": 1, "kind": "stop", "ts": ts(-15 * time.Minute), "stop_id": "t7", "sid": "s7", "source": "devin", "host": lodyHost, "assistant": "改完了"},
		{"v": 1, "kind": "prediction", "ts": ts(-14 * time.Minute), "stop_id": "t7", "sid": "s7", "source": "devin", "text": "跑测试", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": ts(-13 * time.Minute), "sid": "s7", "source": "devin", "host": lodyHost, "prompt": "跑测试"},

		// 8. Confer shadow turn -> excluded by reportPairs
		{"v": 1, "kind": "stop", "ts": ts(-10 * time.Minute), "stop_id": "t8", "sid": "s8", "source": "grok", "host": conferHost, "assistant": "review"},
		{"v": 1, "kind": "prediction", "ts": ts(-9 * time.Minute), "stop_id": "t8", "sid": "s8", "source": "grok", "text": "ok", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": ts(-8 * time.Minute), "sid": "s8", "source": "grok", "host": conferHost, "prompt": "ok"},
	}
	if err := a.append(events...); err != nil {
		t.Fatal(err)
	}

	if err := a.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "bogus", days: 30, limit: 10}); err == nil {
		t.Fatal("expected error for invalid --scope")
	}
	for _, bad := range []string{"not-a-date", "   ", "+Inf", "Inf", "NaN", "-1", "0"} {
		if err := a.replay(replayOptions{models: "magpie:m1,magpie:m2", since: bad, days: 30, limit: 10}); err == nil {
			t.Errorf("expected error for invalid --since %q", bad)
		}
	}
	if ts, err := parseReplaySince("2026-12-01"); err != nil || ts != timestamp(time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)) {
		t.Fatalf("parseReplaySince(YYYY-MM-DD) = (%v, %v), want local midnight", ts, err)
	}
	// Verify --since alone includes t5 (-4h), while --days (1h) + --since (-12h) intersects to the later cutoff (excluding t5).
	wideSince := cutoff.Add(-10 * time.Hour).Format(time.RFC3339)
	outSinceOnly, err := captureStdout(t, func() error {
		return a.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "shadow", since: wideSince, days: 30, limit: 10})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outSinceOnly, "scope=shadow: 3 eligible turns") {
		t.Fatalf("expected wide --since alone to include t5 (3 turns), got:\n%s", outSinceOnly)
	}
	outDaysIntersect, err := captureStdout(t, func() error {
		return a.replay(replayOptions{
			models:  "magpie:m1,magpie:m2",
			scope:   "shadow",
			since:   wideSince,
			days:    1.0 / 24.0, // last 1h is stricter than -12h, excludes t5 (-4h) while keeping t6 (-20m) & t7 (-15m)
			daysSet: true,
			limit:   10,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outDaysIntersect, "scope=shadow: 2 eligible turns") {
		t.Fatalf("expected --days + --since intersection to exclude t5 and keep 2 turns, got:\n%s", outDaysIntersect)
	}

	// Verify stored --run respects --scope shadow on a mixed-delivery run.
	if err := a.replay(replayOptions{
		models: "magpie:m1,magpie:m2",
		scope:  "all",
		since:  cutoff.Format(time.RFC3339),
		days:   30,
		limit:  10,
	}); err != nil {
		t.Fatal(err)
	}
	_, allEvents, err := a.eventsWithEval()
	if err != nil {
		t.Fatal(err)
	}
	var mixedRun string
	for _, e := range allEvents {
		if e["kind"] == "replay" {
			mixedRun = str(e["run"])
		}
	}
	storedShadowOut, err := captureStdout(t, func() error {
		return a.replay(replayOptions{
			run:   mixedRun,
			scope: "shadow",
			since: cutoff.Format(time.RFC3339),
			days:  30,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(storedShadowOut, "magpie:m1                                    2 ") {
		t.Fatalf("expected stored --run --scope shadow to filter down to 2 shadow turns, got:\n%s", storedShadowOut)
	}

	out, err := captureStdout(t, func() error {
		return a.replay(replayOptions{
			models: "magpie:m1,magpie:m2",
			scope:  "shadow",
			since:  cutoff.Format(time.RFC3339),
			days:   30,
			limit:  10,
			judge:  true,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"scope=shadow: 2 eligible turns",
		"replaying 2 turns x 2 models = 4 requests",
		"judge utility (precision=same/shown, coverage=same/turns, U(λ)=same-λ*different):",
		"U(0.5)=   2.0  U(1.0)=   2.0",
		"U(0.5)=  -1.0  U(1.0)=  -2.0",
		"replay breakdown, source=claude (1 turns):",
		"replay breakdown, source=devin (1 turns):",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("replay output missing %q\nfull output:\n%s", want, out)
		}
	}
}

func TestWorkflowsPinnedActionV7AndGo127(t *testing.T) {
	for _, rel := range []string{".github/workflows/ci.yml", ".github/workflows/release.yml"} {
		data, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, forbidden := range []string{"actions/checkout@v4", "actions/setup-go@v5", "actions/setup-node@v4", "goreleaser/goreleaser-action@v6", "go-version: stable"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s still contains %q", rel, forbidden)
			}
		}
		for _, required := range []string{"actions/checkout@v7", "actions/setup-go@v7", "actions/setup-node@v7", "goreleaser/goreleaser-action@v7", "go-version: '1.27.x'"} {
			if !strings.Contains(text, required) {
				t.Errorf("%s missing expected %q", rel, required)
			}
		}
	}
	gomod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gomod), "go 1.21") {
		t.Errorf("go.mod should keep go 1.21 minimum compatibility")
	}
}

func TestReplayShadowExcludesDeliveredAltDedupesModelsAndFailsOnCorruptConfig(t *testing.T) {
	clearModelEnv(t)
	var reqModels []string
	var reqMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		reqMu.Lock()
		if strings.Contains(string(raw), `"model":"m1"`) {
			reqModels = append(reqModels, "m1")
		} else if strings.Contains(string(raw), `"model":"m2"`) {
			reqModels = append(reqModels, "m2")
		}
		reqMu.Unlock()
		fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next>继续</next>"}}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	a := app{home: t.TempDir(), data: t.TempDir()}
	now := timestamp(time.Now())
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	if err := a.append(
		// Turn A: primary shadow, alt delivered=true -> MUST be excluded from shadow scope.
		record{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "ta", "sid": "sa", "source": "claude", "host": lodyHost, "assistant": "done"},
		record{"v": 1, "kind": "prediction", "ts": now - 59, "stop_id": "ta", "sid": "sa", "source": "claude", "text": "继续", "shadow": true},
		record{"v": 1, "kind": "prediction_alt", "ts": now - 59, "stop_id": "ta", "sid": "sa", "source": "claude", "model_id": nativeClaudeModel, "text": "原生", "delivered": true},
		record{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "sa", "source": "claude", "host": lodyHost, "prompt": "原生"},
		// Turn B: primary shadow, alt delivered=false -> stays eligible.
		record{"v": 1, "kind": "stop", "ts": now - 40, "stop_id": "tb", "sid": "sb", "source": "claude", "host": lodyHost, "assistant": "done"},
		record{"v": 1, "kind": "prediction", "ts": now - 39, "stop_id": "tb", "sid": "sb", "source": "claude", "text": "跑测试", "shadow": true},
		record{"v": 1, "kind": "prediction_alt", "ts": now - 39, "stop_id": "tb", "sid": "sb", "source": "claude", "model_id": nativeClaudeModel, "text": "原生", "delivered": false},
		record{"v": 1, "kind": "prompt", "ts": now - 38, "sid": "sb", "source": "claude", "host": lodyHost, "prompt": "跑测试"},
	); err != nil {
		t.Fatal(err)
	}

	// Duplicate models (--models a,a) must fail the < 2 distinct models check.
	if err := a.replay(replayOptions{models: "magpie:m1,magpie:m1", scope: "shadow", days: 7, limit: 10}); err == nil {
		t.Fatalf("replay --models magpie:m1,magpie:m1 unexpectedly succeeded")
	}
	if len(reqModels) != 0 {
		t.Fatalf("duplicate-model replay made %d requests, want 0", len(reqModels))
	}

	// Negative limit and non-positive days must fail.
	if err := a.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "shadow", days: 7, limit: -1}); err == nil {
		t.Fatalf("replay with negative --limit unexpectedly succeeded")
	}
	if err := a.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "shadow", days: -1, daysSet: true, limit: 10}); err == nil {
		t.Fatalf("replay with negative --days unexpectedly succeeded")
	}

	// --models m1,m2,m1 dedupes to 2 models and shadow scope excludes Turn A (alt delivered=true), keeping only Turn B.
	out, err := captureStdout(t, func() error {
		return a.replay(replayOptions{models: "magpie:m1,magpie:m2,magpie:m1", scope: "shadow", days: 7, limit: 10})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "scope=shadow: 1 eligible turns") || !strings.Contains(out, "replaying 1 turns x 2 models = 2 requests") {
		t.Fatalf("unexpected shadow/dedupe replay output:\n%s", out)
	}
	reqMu.Lock()
	gotModels := append([]string(nil), reqModels...)
	reqMu.Unlock()
	if len(gotModels) != 2 {
		t.Fatalf("expected 2 deduped requests, got %v", gotModels)
	}

	// Corrupt config.json fails loudly without writing errors.log.
	bad := app{home: t.TempDir(), data: t.TempDir()}
	if err := os.WriteFile(bad.path("config.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := bad.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "all", days: 7, limit: 10}); err == nil {
		t.Fatalf("replay should fail loudly on corrupt config.json")
	}
	if exists(bad.path("errors.log")) {
		t.Fatalf("replay must not write errors.log on corrupt config.json")
	}
}
