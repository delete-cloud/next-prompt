package main

import (
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/eval"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestCacheMetricsInStatusReportAndReplay(t *testing.T) {
	home := t.TempDir()
	data := t.TempDir()
	a := store.App{Home: home, Data: data}
	now := store.Timestamp(time.Now())

	// Seed an older (>24h) prediction with low cache hit plus two recent predictions (one shown, one
	// filtered as "none") so status, report, and replay all exercise cache-hit reporting.
	events := []store.Record{
		{"v": 1, "kind": "stop", "ts": now - 48*3600, "sid": "old", "source": "agy", "stop_id": "st-old", "assistant": "done", "host": store.Record{"host": "lody"}},
		{"v": 1, "kind": "prediction", "ts": now - 48*3600 + 1, "sid": "old", "source": "agy", "stop_id": "st-old", "text": "继续", "delivered": true, "ms": 800,
			"usage": store.Record{"input_tokens": 900, "output_tokens": 10, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 0}},
		{"v": 1, "kind": "prompt", "ts": now - 48*3600 + 10, "sid": "old", "source": "agy", "prompt": "继续"},

		{"v": 1, "kind": "stop", "ts": now - 600, "sid": "s1", "source": "agy", "stop_id": "st-1", "assistant": "修好了", "host": store.Record{"host": "lody"}},
		{"v": 1, "kind": "prediction", "ts": now - 599, "sid": "s1", "source": "agy", "stop_id": "st-1", "text": "跑测试", "delivered": true, "ms": 500,
			"usage": store.Record{"input_tokens": 300, "output_tokens": 12, "cache_read_input_tokens": 1700, "cache_creation_input_tokens": 0}},
		{"v": 1, "kind": "prompt", "ts": now - 580, "sid": "s1", "source": "agy", "prompt": "跑测试"},

		{"v": 1, "kind": "stop", "ts": now - 300, "sid": "s1", "source": "agy", "stop_id": "st-2", "assistant": "等等结果", "host": store.Record{"host": "lody"}},
		{"v": 1, "kind": "prediction", "ts": now - 299, "sid": "s1", "source": "agy", "stop_id": "st-2", "text": "", "filter": "none", "delivered": false, "ms": 450,
			"usage": store.Record{"input_tokens": 200, "output_tokens": 5, "cache_read_input_tokens": 800, "cache_creation_input_tokens": 0}},
		{"v": 1, "kind": "prompt", "ts": now - 280, "sid": "s1", "source": "agy", "prompt": "好了吗"},
	}
	if err := a.Append(events...); err != nil {
		t.Fatalf("append events: %v", err)
	}

	// Stored replay for st-1 with two models (one with cache_write to verify write= formatting).
	evals := []store.Record{
		{"v": 1, "kind": "replay", "run": "r-cache", "stop_id": "st-1", "source": "agy", "sid": "s1", "model_id": "m-ds", "text": "跑测试", "ms": 520,
			"usage": store.Record{"input_tokens": 400, "output_tokens": 10, "cache_read_input_tokens": 1600, "cache_creation_input_tokens": 0}},
		{"v": 1, "kind": "replay", "run": "r-cache", "stop_id": "st-1", "source": "agy", "sid": "s1", "model_id": "m-ant", "text": "跑测试", "ms": 910,
			"usage": store.Record{"input_tokens": 200, "output_tokens": 14, "cache_read_input_tokens": 1500, "cache_creation_input_tokens": 300}},
	}
	if err := a.AppendEval(evals...); err != nil {
		t.Fatalf("append eval: %v", err)
	}

	statusOut, err := testutil.CaptureStdout(t, func() error { return status(a) })
	if err != nil {
		t.Fatalf("status() error = %v", err)
	}
	// All-time: 1400 uncached in, 2600 cached (65.0% hit). Last 24h: 2500/3000 (83.3% hit), avg 250 uncached/pred.
	for _, want := range []string{
		"tokens spent on predictions: 1400 uncached in / 27 out (cached 2600, 65.0% hit)",
		"prompt cache (last 24h): 83.3% hit (2500/3000 tok across 2 preds, avg 250 uncached/pred)",
	} {
		if !strings.Contains(statusOut, want) {
			t.Fatalf("status output missing %q:\n%s", want, statusOut)
		}
	}

	reportOut, err := testutil.CaptureStdout(t, func() error {
		return eval.Report(a, 1, 0, false, false)
	})
	if err != nil {
		t.Fatalf("report() error = %v", err)
	}
	// Last 1 day includes both st-1 (1700/2000) and st-2 none-filtered (800/1000) => 2500/3000 = 83.3%.
	for _, want := range []string{
		"cache",
		"83.3%",
		"prompt cache: 83.3% hit (2500/3000 tok across 2 preds, avg 250 uncached/pred)",
	} {
		if !strings.Contains(reportOut, want) {
			t.Fatalf("report output missing %q:\n%s", want, reportOut)
		}
	}

	replayOut, err := testutil.CaptureStdout(t, func() error {
		return eval.Replay(a, eval.ReplayOptions{Run: "r-cache", Days: 7, Scope: "all"})
	})
	if err != nil {
		t.Fatalf("replay() error = %v", err)
	}
	for _, want := range []string{
		"prompt cache (hit=cache_read/total_in, uncached=avg non-cached input tok/turn):",
		"m-ds",
		"hit= 80.0%",
		"cached=  1600/2000",
		"uncached=  400/turn",
		"m-ant",
		"hit= 75.0%",
		"uncached=  500/turn",
		"write=300",
	} {
		if !strings.Contains(replayOut, want) {
			t.Fatalf("replay output missing %q:\n%s", want, replayOut)
		}
	}
}
