package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/eval"
	"github.com/delete-cloud/next-prompt/internal/shim"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestReportHandedShadowTakenAndNoneRate(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := store.Timestamp(time.Now())
	lodyHost := store.Record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	paseoHost := store.Record{"host": "paseo", "chain": []any{"codex", "paseo"}}

	events := []store.Record{
		// 1. Live channel delivered=true, exact hit.
		{"v": 1, "kind": "stop", "ts": now - 90, "stop_id": "s1", "sid": "c1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 89, "stop_id": "s1", "sid": "c1", "source": "claude", "text": "继续", "filter": nil, "delivered": true, "ms": float64(120)},
		{"v": 1, "kind": "prompt", "ts": now - 88, "sid": "c1", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 2. Live channel delivered=true, miss.
		{"v": 1, "kind": "stop", "ts": now - 80, "stop_id": "s2", "sid": "c1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 79, "stop_id": "s2", "sid": "c1", "source": "claude", "text": "提交代码", "filter": nil, "delivered": true, "ms": float64(140)},
		{"v": 1, "kind": "prompt", "ts": now - 78, "sid": "c1", "source": "claude", "host": lodyHost, "prompt": "先跑测试"},

		// 3. Hook-only with notified=true (delivered absent), exact hit -> counts as handed, NOT live channel.
		{"v": 1, "kind": "stop", "ts": now - 70, "stop_id": "s3", "sid": "c2", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 69, "stop_id": "s3", "sid": "c2", "source": "claude", "text": "发版吧", "filter": nil, "notified": true, "ms": float64(110)},
		{"v": 1, "kind": "prompt", "ts": now - 68, "sid": "c2", "source": "claude", "host": lodyHost, "prompt": "发版吧"},

		// 4. Hook-only shadow (delivered absent, not notified), exact hit + taken via paste.
		// Must stay in shadow (NOT folded into handed precision) while still counting taken/sent.
		{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "s4", "sid": "c3", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 59, "stop_id": "s4", "sid": "c3", "source": "claude", "text": "跑一下单测", "filter": nil, "ms": float64(100)},
		{"v": 1, "kind": "accepted", "ts": now - 58.5, "stop_id": "s4", "source": "claude", "via": "paste"},
		{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "c3", "source": "claude", "host": lodyHost, "prompt": "跑一下单测"},

		// 5. Live channel present but delivered=false (e.g. showNative=true / !s.active), miss -> shadow in report, undelivered in status.
		{"v": 1, "kind": "stop", "ts": now - 50, "stop_id": "s5", "sid": "c4", "source": "codex", "host": paseoHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 49, "stop_id": "s5", "sid": "c4", "source": "codex", "text": "合并 PR", "filter": nil, "delivered": false, "ms": float64(130)},
		{"v": 1, "kind": "prompt", "ts": now - 48, "sid": "c4", "source": "codex", "host": paseoHost, "prompt": "先看下 diff"},

		// 6. Live channel NONE outcome (delivered=false written by turn.go:280).
		{"v": 1, "kind": "stop", "ts": now - 40, "stop_id": "s6", "sid": "c4", "source": "codex", "host": paseoHost, "assistant": "explained"},
		{"v": 1, "kind": "prediction", "ts": now - 39, "stop_id": "s6", "sid": "c4", "source": "codex", "text": "NONE", "filter": "none", "delivered": false, "ms": float64(90)},
		{"v": 1, "kind": "prompt", "ts": now - 38, "sid": "c4", "source": "codex", "host": paseoHost, "prompt": "换个方案"},

		// 7. Hook-only NONE outcome (delivered absent) -> counts in all attempts, NOT live channel.
		{"v": 1, "kind": "stop", "ts": now - 30, "stop_id": "s7", "sid": "c3", "source": "claude", "host": lodyHost, "assistant": "explained"},
		{"v": 1, "kind": "prediction", "ts": now - 29, "stop_id": "s7", "sid": "c3", "source": "claude", "text": "NONE", "filter": "none", "ms": float64(80)},
		{"v": 1, "kind": "prompt", "ts": now - 28, "sid": "c3", "source": "claude", "host": lodyHost, "prompt": "再看看日志"},

		// 8. Non-model filter (daily_cap) and api_error must be excluded from none-rate attempts.
		{"v": 1, "kind": "stop", "ts": now - 20, "stop_id": "s8", "sid": "c3", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 19, "stop_id": "s8", "sid": "c3", "source": "claude", "text": nil, "filter": "daily_cap"},
		{"v": 1, "kind": "prompt", "ts": now - 18, "sid": "c3", "source": "claude", "host": lodyHost, "prompt": "继续"},
		{"v": 1, "kind": "stop", "ts": now - 10, "stop_id": "s9", "sid": "c4", "source": "codex", "host": paseoHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 9, "stop_id": "s9", "sid": "c4", "source": "codex", "text": nil, "filter": "api_error", "delivered": false},
		{"v": 1, "kind": "prompt", "ts": now - 8, "sid": "c4", "source": "codex", "host": paseoHost, "prompt": "重试"},
	}
	if err := a.Append(events...); err != nil {
		t.Fatal(err)
	}

	reportOut, err := testutil.CaptureStdout(t, func() error { return eval.Report(a, 1, 10, false, false) })
	if err != nil {
		t.Fatal(err)
	}
	// Expected handed: s1(hit), s2(miss), s3(notified hit) => 2/3 = 67% precision, 2/9 = 22% of typed.
	// Expected shadow: s4(hit, paste taken), s5(undelivered miss) => 1/2 = 50% match.
	// Expected none rate: live channel has s1,s2,s5,s6 => 1/4 = 25.0%; all model attempts s1..s7 => 2/7 = 28.6%.
	for _, want := range []string{
		"handed shadow",
		"handed text match: 2/3 handed = 67% precision, 2/9 typed = 22% of typed follow-ups",
		"shadow text match: 1/2 shadow = 50% match (not handed to host UI)",
		"none rate: 1/4 = 25.0% (live channel), 2/7 = 28.6% (all model attempts)",
		"taken into the input box: 1, of which 1 were then sent as suggested or nearly",
		"[shadow]",
		"[undelivered]",
	} {
		if !strings.Contains(strings.Join(strings.Fields(reportOut), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("report missing %q\nfull output:\n%s", want, reportOut)
		}
	}

	statusOut, err := testutil.CaptureStdout(t, func() error { return status(a) })
	if err != nil {
		t.Fatal(err)
	}
	// Status 3-way: handed=3 (s1,s2,s3), shadow=1 (s4), undelivered=1 (s5).
	for _, want := range []string{"handed=3", "shadow=1", "undelivered=1"} {
		if !strings.Contains(statusOut, want) {
			t.Errorf("status missing %q\nfull output:\n%s", want, statusOut)
		}
	}
	if strings.Contains(statusOut, "shown=") {
		t.Errorf("status still used ambiguous shown= outcome:\n%s", statusOut)
	}
}

func TestAudit14_ReportComparisonBucketsByPrimaryAndAlt(t *testing.T) {
	a := testutil.RuntimeCLIApp(t)
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := store.Timestamp(time.Now())
	if err := a.Append(
		store.Record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 60, "prompt": "第一问"},
		store.Record{"v": 1, "kind": "stop", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 55, "assistant": "改完了"},
		store.Record{"v": 1, "kind": "prediction", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 54, "model_id": "provider:model-A", "text": "提交吧", "delivered": true},
		store.Record{"v": 1, "kind": "prediction_alt", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 54, "model_id": shim.NativeClaudeModel, "text": "不对"},
		store.Record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 50, "prompt": "提交吧"},
		store.Record{"v": 1, "kind": "stop", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 45, "assistant": "推完了"},
		store.Record{"v": 1, "kind": "prediction", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 44, "model_id": "provider:model-B", "text": "完全无关", "delivered": true},
		store.Record{"v": 1, "kind": "prediction_alt", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 44, "model_id": shim.NativeClaudeModel, "text": "跑测试"},
		store.Record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 40, "prompt": "跑测试"},
	); err != nil {
		t.Fatal(err)
	}

	code, out := runRuntimeCLI(t, "report", "--days", "7", "--show", "0", "--all")
	if code != 0 {
		t.Fatalf("report exited %d:\n%s", code, out)
	}
	if !strings.Contains(out, "provider:model-A (primary)") {
		t.Fatalf("report lost model-A from comparison table:\n%s", out)
	}
	if !strings.Contains(out, "provider:model-B (primary)") {
		t.Fatalf("report missing model-B from comparison table:\n%s", out)
	}
	// model-B participated in 1 turn with 0 hits; it must NOT be credited with model-A's turn/hit.
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "provider:model-B (primary)") {
			fields := strings.Fields(line)
			// Format: provider:model-B (primary) turns shown text-hit ...
			if len(fields) < 5 || fields[2] != "1" || fields[4] != "0" {
				t.Fatalf("model-B comparison row misattributed turns/hits: %q\nfull:\n%s", line, out)
			}
		}
	}
}

func TestV018EvalReplayStoredRunOlderThan30Days(t *testing.T) {
	testutil.ClearModelEnv(t)
	a := testutil.ScratchApp(t)
	oldTS := store.Timestamp(time.Now().Add(-60 * 24 * time.Hour))
	if err := a.Append(
		store.Record{"v": 1, "kind": "stop", "ts": oldTS, "stop_id": "old-st1", "sid": "old-s1", "source": "claude", "assistant": "改完了"},
		store.Record{"v": 1, "kind": "prompt", "ts": oldTS + 5, "sid": "old-s1", "source": "claude", "prompt": "提交吧"},
	); err != nil {
		t.Fatal(err)
	}
	if err := a.AppendEval(
		store.Record{"v": 1, "kind": "replay", "run": "run-60d", "stop_id": "old-st1", "source": "claude", "sid": "old-s1", "ts": oldTS + 10, "model_id": "magpie:m1", "text": "提交吧", "filter": nil},
		store.Record{"v": 1, "kind": "replay", "run": "run-60d", "stop_id": "old-st1", "source": "claude", "sid": "old-s1", "ts": oldTS + 10, "model_id": "magpie:m2", "text": "跑测试", "filter": nil},
	); err != nil {
		t.Fatal(err)
	}

	// Without explicit --days (default days=30, daysSet=false), stored run older than 30 days MUST be inspectable.
	out, err := testutil.CaptureStdout(t, func() error {
		return eval.Replay(a, eval.ReplayOptions{Run: "run-60d", Scope: "all", Days: 30, DaysSet: false})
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
	if err := eval.Replay(a, eval.ReplayOptions{Run: "run-60d", Scope: "all", Days: 7, DaysSet: true}); err == nil {
		t.Fatalf("expected explicit --days 7 to exclude 60-day-old run")
	}

	// Explicit --since 10 days ago MUST still apply the cutoff.
	recentSince := time.Now().Add(-10 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := eval.Replay(a, eval.ReplayOptions{Run: "run-60d", Scope: "all", Days: 30, DaysSet: false, Since: recentSince}); err == nil {
		t.Fatalf("expected explicit --since to exclude 60-day-old run")
	}

	// End-to-end via CLI run(): default --days (unset) inspects 60-day-old run cleanly.
	t.Setenv("NEXT_PROMPT_HOME", a.Data)
	t.Setenv("HOME", a.Home)
	cliOut, err := testutil.CaptureStdout(t, func() error {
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
