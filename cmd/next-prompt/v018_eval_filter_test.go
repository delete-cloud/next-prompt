package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestV018EvalMachinePromptAndInterAgentHandling(t *testing.T) {
	t.Run("promptClass and isInterAgentPrompt classification", func(t *testing.T) {
		delegatedShort := "The results returned by delegated work follow."
		delegatedLong := "<system-reminder>ctx</system-reminder>\nThe results returned by delegated work follow.\nTask 1: passed."
		interAgent := "[Lody] This message was sent by another agent: please run tests"
		interAgentWrapped := "<system-reminder>meta</system-reminder>\n[Lody] This message was sent by another agent (reviewer): check diff"

		if got := promptClass(delegatedShort); got != "machine" {
			t.Errorf("promptClass(delegatedShort) = %q, want \"machine\"", got)
		}
		if got := promptClass(delegatedLong); got != "machine" {
			t.Errorf("promptClass(delegatedLong) = %q, want \"machine\"", got)
		}
		if got := promptClass(interAgent); got != "machine" {
			t.Errorf("promptClass(interAgent) = %q, want \"machine\"", got)
		}
		if !isInterAgentPrompt(interAgent) {
			t.Errorf("isInterAgentPrompt(%q) = false, want true", interAgent)
		}
		if !isInterAgentPrompt(interAgentWrapped) {
			t.Errorf("isInterAgentPrompt(%q) = false, want true", interAgentWrapped)
		}
		if isInterAgentPrompt(delegatedShort) || isInterAgentPrompt(delegatedLong) {
			t.Errorf("delegated-work prompt must not be classified as inter-agent")
		}
		if isInterAgentPrompt("继续跑测试") {
			t.Errorf("human prompt must not be classified as inter-agent")
		}
		if !isNonModelFilter("inter_agent") {
			t.Errorf("isNonModelFilter(\"inter_agent\") = false, want true")
		}

		// Delegated-work short prompt must not pollute styleSamples or typed pairs.
		now := timestamp(time.Now())
		events := []record{
			{"v": 1, "kind": "prompt", "ts": now - 30, "sid": "s1", "source": "agy", "prompt": delegatedShort},
			{"v": 1, "kind": "stop", "ts": now - 25, "stop_id": "st1", "sid": "s1", "source": "agy", "assistant": "done"},
			{"v": 1, "kind": "prompt", "ts": now - 20, "sid": "s1", "source": "agy", "prompt": delegatedShort},
			{"v": 1, "kind": "prompt", "ts": now - 10, "sid": "s2", "source": "agy", "prompt": "提交吧"},
		}
		for _, s := range styleSamples(events, nil) {
			if strings.Contains(s, "delegated work") {
				t.Errorf("delegated-work prompt leaked into styleSamples: %v", s)
			}
		}
		pairs, _ := reportPairs(events, now-60)
		if len(pairs) != 1 || pairs[0].typed(false) {
			t.Errorf("delegated-work follow-up should not be typed: pairs=%+v", pairs)
		}
	})

	t.Run("inter-agent skips with 0 model calls while delegated-work still predicts", func(t *testing.T) {
		clearModelEnv(t)
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			fmt.Fprint(w, `{"model":"stub","choices":[{"message":{"content":"<next>继续下一步</next>"}}]}`)
		}))
		defer srv.Close()
		t.Setenv("MAGPIE_BASE_URL", srv.URL)
		t.Setenv("MAGPIE_API_KEY", "fixture")
		t.Setenv("NEXT_PROMPT_MODEL", "magpie:stub")
		t.Setenv("NEXT_PROMPT_DAILY_CAP", "10")

		a := scratchApp(t)
		cfg := a.config()
		now := timestamp(time.Now())

		// 1. Adapter/AGY style: inter-agent prompt passed directly on turn["prompt"] -> skip in recordTurnEnd.
		stopDirect, err := a.recordTurnEnd(record{
			"sid":       "ia-direct",
			"source":    "agy",
			"ts":        now - 100,
			"prompt":    "[Lody] This message was sent by another agent: check build",
			"assistant": "Build passed.",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if str(stopDirect["skip"]) != "inter_agent" {
			t.Fatalf("stopDirect[skip] = %v, want \"inter_agent\"", stopDirect["skip"])
		}
		var delivered record
		if err := a.suggest(context.Background(), stopDirect, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return false, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 0 {
			t.Fatalf("direct inter-agent turn made %d model request(s), want 0", requests.Load())
		}
		if delivered["type"] != "clear" || delivered["reason"] != "inter_agent" {
			t.Fatalf("direct inter-agent delivered = %+v, want clear/inter_agent", delivered)
		}

		// 2. Hook/shim style: inter-agent prompt logged earlier via turnStarted, stop has no turn["prompt"].
		if _, err := a.turnStarted(record{
			"sid":    "ia-hook",
			"source": "claude",
			"ts":     now - 90,
			"prompt": "[Lody] This message was sent by another agent: summarize diff",
		}); err != nil {
			t.Fatal(err)
		}
		stopHook, err := a.recordTurnEnd(record{
			"sid":       "ia-hook",
			"source":    "claude",
			"ts":        now - 85,
			"assistant": "Summary done.",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopHook, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return false, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 0 {
			t.Fatalf("hook/shim inter-agent turn made %d model request(s), want 0", requests.Load())
		}
		if delivered["type"] != "clear" || delivered["reason"] != "inter_agent" {
			t.Fatalf("hook/shim inter-agent delivered = %+v, want clear/inter_agent", delivered)
		}
		if exists(a.path("daily_cap.json")) {
			t.Fatalf("inter_agent suppression must not reserve daily cap")
		}

		// Verify prediction record logged with filter:"inter_agent" and excluded from report attempts.
		evs, err := a.events(0)
		if err != nil {
			t.Fatal(err)
		}
		var iaPred record
		for _, e := range evs {
			if e["kind"] == "prediction" && e["stop_id"] == stopHook["stop_id"] {
				iaPred = e
			}
		}
		if iaPred == nil || iaPred["filter"] != "inter_agent" || iaPred["text"] != nil {
			t.Fatalf("expected inter_agent filtered prediction record, got %+v", iaPred)
		}
		var stats reportStats
		stats.tally(iaPred, "继续", "", false, now-80, false)
		if stats.attempts != 0 || stats.shown != 0 || stats.shadow != 0 {
			t.Fatalf("inter_agent prediction skewed reportStats: %+v", stats)
		}

		// 3. Messages/transcript fallback when events has no prompt for this turn.
		stopMsg, err := a.recordTurnEnd(record{
			"sid":       "ia-msg",
			"source":    "codex",
			"ts":        now - 75,
			"assistant": "Checked.",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopMsg, cfg, nil, []record{
			{"role": "user", "content": "[Lody] This message was sent by another agent: verify"},
			{"role": "assistant", "content": "Checked."},
		}, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return false, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 0 || delivered["type"] != "clear" || delivered["reason"] != "inter_agent" {
			t.Fatalf("messages inter-agent: requests=%d delivered=%+v", requests.Load(), delivered)
		}

		// 4. Subsequent human turn in the SAME session after an inter-agent turn MUST still predict.
		if _, err := a.turnStarted(record{
			"sid":    "ia-hook",
			"source": "claude",
			"ts":     now - 70,
			"prompt": "提交吧",
		}); err != nil {
			t.Fatal(err)
		}
		stopHuman, err := a.recordTurnEnd(record{
			"sid":       "ia-hook",
			"source":    "claude",
			"ts":        now - 65,
			"assistant": "已提交。",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopHuman, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return true, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 1 || delivered["type"] != "suggestion" || delivered["text"] != "继续下一步" {
			t.Fatalf("human turn after inter-agent failed to predict: requests=%d delivered=%+v", requests.Load(), delivered)
		}

		// 5. Delegated-work prompt MUST STILL predict normally (both direct turn["prompt"] and hook/shim flow).
		stopDelDirect, err := a.recordTurnEnd(record{
			"sid":       "del-direct",
			"source":    "agy",
			"ts":        now - 50,
			"prompt":    "The results returned by delegated work follow.\nWorker completed cleanly.",
			"assistant": "Delegated checks passed. Ready to merge?",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if stopDelDirect["skip"] != nil {
			t.Fatalf("delegated-work turn should not be skipped, got skip=%v", stopDelDirect["skip"])
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopDelDirect, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return true, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 2 || delivered["type"] != "suggestion" || delivered["text"] != "继续下一步" {
			t.Fatalf("delegated-work direct turn failed to predict: requests=%d delivered=%+v", requests.Load(), delivered)
		}

		if _, err := a.turnStarted(record{
			"sid":    "del-hook",
			"source": "agy",
			"ts":     now - 40,
			"prompt": "The results returned by delegated work follow.\nAll tests green.",
		}); err != nil {
			t.Fatal(err)
		}
		stopDelHook, err := a.recordTurnEnd(record{
			"sid":       "del-hook",
			"source":    "agy",
			"ts":        now - 35,
			"assistant": "All green. Ship it?",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopDelHook, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return true, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 3 || delivered["type"] != "suggestion" || delivered["text"] != "继续下一步" {
			t.Fatalf("delegated-work hook turn failed to predict: requests=%d delivered=%+v", requests.Load(), delivered)
		}
	})
}

func TestV018EvalFilterFalsePositiveRefinements(t *testing.T) {
	t.Run("hash issue refs allowed while markdown headings rejected", func(t *testing.T) {
		for _, allow := range []string{
			"#714 装到 o6n 和 HK 吧",
			"#123 merge it now",
			"#42 check CI logs",
		} {
			if got := filterReason(allow, ""); got != "" {
				t.Errorf("filterReason(%q) = %q, want allowed (\"\")", allow, got)
			}
		}
		for _, block := range []string{
			"# Heading",
			"## Subheading",
			"### 标题",
			"#\tTab heading",
			"- bullet item",
			"* bullet item",
		} {
			if got := filterReason(block, ""); got != "formatting" {
				t.Errorf("filterReason(%q) = %q, want \"formatting\"", block, got)
			}
		}
	})

	t.Run("agentVoice refines 我已 without blocking user status phrasing", func(t *testing.T) {
		for _, allow := range []string{
			"我已经重新登录过了，还是连不上",
			"我已经重启了，还是报错",
			"我已经切到 main 分支了",
			"我已经点完授权了，继续",
			"我已登录，你继续测",
		} {
			if got := filterReason(allow, ""); got != "" {
				t.Errorf("filterReason(%q) = %q, want allowed (\"\")", allow, got)
			}
		}
		for _, block := range []string{
			"我已完成修改",
			"我已经完成修改",
			"我已经帮你修复了",
			"我已为你更新了配置",
			"我已提交并推送",
			"我已经修复了这个问题",
			"我已将修改推送到远程",
		} {
			if got := filterReason(block, ""); got != "agent_voice" {
				t.Errorf("filterReason(%q) = %q, want \"agent_voice\"", block, got)
			}
		}
	})

	t.Run("single option replies allowed only when assistant offers choices", func(t *testing.T) {
		for _, tc := range []struct {
			text      string
			assistant string
			want      string
		}{
			{"A", "选 A 还是 B？", ""},
			{"B", "Should we pick option A or B?", ""},
			{"1", "Which approach do you prefer?\n1. Direct fix\n2. Add flag", ""},
			{"2", "有两个方案：\n方案 1：直接改\n方案 2：加开关", ""},
			{"a", "Choose option a or b", ""},
			{"A", "Tests passed.", "too_few_words"},
			{"a", "", "too_few_words"},
			{"1", "I made two changes:\n1. Fixed filter.go\n2. Updated tests", "too_few_words"},
			{"x", "选 A 还是 B？", "too_few_words"},
			{"foo", "选 A 还是 B？", "too_few_words"},
		} {
			if got := filterReason(tc.text, tc.assistant); got != tc.want {
				t.Errorf("filterReason(%q, %q) = %q, want %q", tc.text, tc.assistant, got, tc.want)
			}
		}
	})
}

func TestV018EvalReportExposureBiasAnnotation(t *testing.T) {
	a := scratchApp(t)
	now := timestamp(time.Now())
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}

	events := []record{
		// Pair 1 (model-A vs native): primary delivered=true (exposed)
		{"v": 1, "kind": "stop", "ts": now - 90, "stop_id": "e1", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 89, "stop_id": "e1", "sid": "s1", "source": "claude", "model_id": "magpie:model-A", "text": "提交吧", "delivered": true},
		{"v": 1, "kind": "prediction_alt", "ts": now - 89, "stop_id": "e1", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "跑测试"},
		{"v": 1, "kind": "prompt", "ts": now - 88, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "提交吧"},

		// Pair 2 (model-A vs native): primary delivered=true (exposed)
		{"v": 1, "kind": "stop", "ts": now - 80, "stop_id": "e2", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "pushed"},
		{"v": 1, "kind": "prediction", "ts": now - 79, "stop_id": "e2", "sid": "s1", "source": "claude", "model_id": "magpie:model-A", "text": "开 PR", "delivered": true},
		{"v": 1, "kind": "prediction_alt", "ts": now - 79, "stop_id": "e2", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "看 diff"},
		{"v": 1, "kind": "prompt", "ts": now - 78, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "开 PR"},

		// Pair 3 (model-A vs native): primary delivered=false (shadow)
		{"v": 1, "kind": "stop", "ts": now - 70, "stop_id": "e3", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "PR open"},
		{"v": 1, "kind": "prediction", "ts": now - 69, "stop_id": "e3", "sid": "s1", "source": "claude", "model_id": "magpie:model-A", "text": "等 CI", "delivered": false},
		{"v": 1, "kind": "prediction_alt", "ts": now - 69, "stop_id": "e3", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "检查 CI"},
		{"v": 1, "kind": "prompt", "ts": now - 68, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "检查 CI"},

		// Pair 4 (model-B vs shadow-alt): primary shadow (delivered absent) -> exposed=0, must NOT show bias warning for this pair.
		{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "e4", "sid": "s2", "source": "claude", "host": lodyHost, "assistant": "ready"},
		{"v": 1, "kind": "prediction", "ts": now - 59, "stop_id": "e4", "sid": "s2", "source": "claude", "model_id": "magpie:model-B", "text": "继续"},
		{"v": 1, "kind": "prediction_alt", "ts": now - 59, "stop_id": "e4", "sid": "s2", "source": "claude", "model_id": "shadow-alt", "text": "继续"},
		{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "s2", "source": "claude", "host": lodyHost, "prompt": "继续"},
	}
	if err := a.append(events...); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error { return a.report(1, 0, false, false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "model comparison, same turns and same context:") {
		t.Fatalf("report missing standard comparison header:\n%s", out)
	}
	if !strings.Contains(out, "exposed=2, shadow=1") || !strings.Contains(out, "exposure bias") {
		t.Fatalf("report missing exposure bias annotation for exposed=2/shadow=1 comparison:\n%s", out)
	}
	if strings.Contains(out, "hidden shadow-alt") {
		t.Fatalf("report should not emit exposure bias warning for all-shadow comparison:\n%s", out)
	}
}

func TestV018EvalDoctorLegacyPaseoWarning(t *testing.T) {
	clearModelEnv(t)
	t.Setenv("PASEO_HOME", "")
	t.Setenv("NEXT_PROMPT_T3_STATE", filepath.Join(t.TempDir(), "no-t3"))
	t.Setenv("LODY_DATA_DIR", filepath.Join(t.TempDir(), "no-lody"))

	t.Run("legacy existing paseo path emits non-fatal warning and exits 0", func(t *testing.T) {
		a := scratchApp(t)
		if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		legacyDir := a.path("paseo-plugin")
		if err := os.MkdirAll(legacyDir, 0700); err != nil {
			t.Fatal(err)
		}
		paseoCfg := a.paseoConfigPath()
		if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(record{
			"pluginsEnabled": true,
			"plugins": record{
				"next-prompt": record{"source": "directory", "path": legacyDir, "enabled": true},
			},
		})
		if err := os.WriteFile(paseoCfg, body, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := captureStdout(t, func() error {
			code, err := a.doctor(7, false)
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
		a := scratchApp(t)
		if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		managedDir := a.paseoManagedPluginPath()
		if err := os.MkdirAll(managedDir, 0700); err != nil {
			t.Fatal(err)
		}
		paseoCfg := a.paseoConfigPath()
		if err := os.MkdirAll(filepath.Dir(paseoCfg), 0700); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(record{
			"pluginsEnabled": true,
			"plugins": record{
				"next-prompt": record{"source": "directory", "path": managedDir, "enabled": true},
			},
		})
		if err := os.WriteFile(paseoCfg, body, 0600); err != nil {
			t.Fatal(err)
		}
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
		if strings.Contains(out, "legacy") || strings.Contains(out, "warnings:") || !strings.Contains(out, "status: OK\n") {
			t.Fatalf("unexpected warnings for managed Paseo path:\n%s", out)
		}
	})
}

func TestV018EvalReplayStoredRunOlderThan30Days(t *testing.T) {
	clearModelEnv(t)
	a := scratchApp(t)
	oldTS := timestamp(time.Now().Add(-60 * 24 * time.Hour))
	if err := a.append(
		record{"v": 1, "kind": "stop", "ts": oldTS, "stop_id": "old-st1", "sid": "old-s1", "source": "claude", "assistant": "改完了"},
		record{"v": 1, "kind": "prompt", "ts": oldTS + 5, "sid": "old-s1", "source": "claude", "prompt": "提交吧"},
	); err != nil {
		t.Fatal(err)
	}
	if err := a.appendEval(
		record{"v": 1, "kind": "replay", "run": "run-60d", "stop_id": "old-st1", "source": "claude", "sid": "old-s1", "ts": oldTS + 10, "model_id": "magpie:m1", "text": "提交吧", "filter": nil},
		record{"v": 1, "kind": "replay", "run": "run-60d", "stop_id": "old-st1", "source": "claude", "sid": "old-s1", "ts": oldTS + 10, "model_id": "magpie:m2", "text": "跑测试", "filter": nil},
	); err != nil {
		t.Fatal(err)
	}

	// Without explicit --days (default days=30, daysSet=false), stored run older than 30 days MUST be inspectable.
	out, err := captureStdout(t, func() error {
		return a.replay(replayOptions{run: "run-60d", scope: "all", days: 30, daysSet: false})
	})
	if err != nil {
		t.Fatalf("replay --run on 60-day-old run failed: %v", err)
	}
	for _, want := range []string{"replay run-60d", "magpie:m1", "magpie:m2"} {
		if !strings.Contains(out, want) {
			t.Errorf("replay output missing %q\nfull:\n%s", want, out)
		}
	}

	// Explicit --days 7 MUST still apply the cutoff and exclude the 60-day-old run.
	if err := a.replay(replayOptions{run: "run-60d", scope: "all", days: 7, daysSet: true}); err == nil {
		t.Fatalf("expected explicit --days 7 to exclude 60-day-old run")
	}

	// Explicit --since 10 days ago MUST still apply the cutoff.
	recentSince := time.Now().Add(-10 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := a.replay(replayOptions{run: "run-60d", scope: "all", days: 30, daysSet: false, since: recentSince}); err == nil {
		t.Fatalf("expected explicit --since to exclude 60-day-old run")
	}

	// End-to-end via CLI run(): default --days (unset) inspects 60-day-old run cleanly.
	t.Setenv("NEXT_PROMPT_HOME", a.data)
	t.Setenv("HOME", a.home)
	cliOut, err := captureStdout(t, func() error {
		if code := run([]string{"replay", "--run", "run-60d"}); code != 0 {
			return fmt.Errorf("cli replay --run exited %d", code)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("CLI replay --run failed: %v\noutput:\n%s", err, cliOut)
	}
	if !strings.Contains(cliOut, "replay run-60d") {
		t.Fatalf("CLI replay output missing run-60d:\n%s", cliOut)
	}
}
