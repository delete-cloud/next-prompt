package eval

import (
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestRetroactiveConferFilteringAndDelegatedTurnContract(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := store.Timestamp(time.Now())
	conferMislabeled := store.Record{"host": "lody", "chain": []any{"grok", "confer", "Lody Nightly Helper"}}
	lodyNormal := store.Record{"host": "lody", "chain": []any{"claude", "Lody Nightly Helper"}}

	events := []store.Record{
		// Historical mislabeled Confer session (should be excluded from reportPairs, styleSamples, latestSuggestion).
		{"v": 1, "kind": "prompt", "ts": now - 100, "sid": "confer-1", "source": "grok", "host": conferMislabeled, "prompt": "confer short"},
		{"v": 1, "kind": "stop", "ts": now - 99, "stop_id": "cs1", "sid": "confer-1", "source": "grok", "host": conferMislabeled, "assistant": "review"},
		{"v": 1, "kind": "prediction", "ts": now - 98, "stop_id": "cs1", "sid": "confer-1", "source": "grok", "text": "confer next", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": now - 97, "sid": "confer-1", "source": "grok", "host": conferMislabeled, "prompt": "confer follow-up"},
		{"v": 1, "kind": "stop", "ts": now - 96, "stop_id": "cs2", "sid": "confer-1", "source": "grok", "host": conferMislabeled, "assistant": "review 2"},
		{"v": 1, "kind": "prediction", "ts": now - 95, "stop_id": "cs2", "sid": "confer-1", "source": "grok", "text": "stale confer", "filter": nil},

		// Sequence A: delegated prompt -> stop -> delegated follow-up => excluded from typed.
		{"v": 1, "kind": "prompt", "ts": now - 60, "sid": "del-1", "source": "claude", "host": lodyNormal, "prompt": "[Lody] This message was sent by another agent: run tests"},
		{"v": 1, "kind": "stop", "ts": now - 59, "stop_id": "ds1", "sid": "del-1", "source": "claude", "host": lodyNormal, "assistant": "tests passed"},
		{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "del-1", "source": "claude", "host": lodyNormal, "prompt": "[Lody] This message was sent by another agent: summarize"},

		// Sequence B: delegated prompt -> stop -> short human follow-up => retained in typed.
		{"v": 1, "kind": "stop", "ts": now - 57, "stop_id": "ds2", "sid": "del-1", "source": "claude", "host": lodyNormal, "assistant": "summary ready"},
		{"v": 1, "kind": "prediction", "ts": now - 56, "stop_id": "ds2", "sid": "del-1", "source": "claude", "text": "提 PR 吧", "filter": nil, "delivered": true},
		{"v": 1, "kind": "prompt", "ts": now - 55, "sid": "del-1", "source": "claude", "host": lodyNormal, "prompt": "提 PR 吧"},

		// Sequence C: <task-notification> -> stop -> short human follow-up => retained in typed; latestSuggestion ignores confer-1.
		{"v": 1, "kind": "prompt", "ts": now - 40, "sid": "int-1", "source": "claude", "host": lodyNormal, "prompt": "<task-notification>\n<status>completed</status>\n</task-notification>"},
		{"v": 1, "kind": "stop", "ts": now - 39, "stop_id": "is1", "sid": "int-1", "source": "claude", "host": lodyNormal, "assistant": "CI passed, merge?"},
		{"v": 1, "kind": "prompt", "ts": now - 38, "sid": "int-1", "source": "claude", "host": lodyNormal, "prompt": "合并吧"},
		{"v": 1, "kind": "stop", "ts": now - 37, "stop_id": "is2", "sid": "int-1", "source": "claude", "host": lodyNormal, "assistant": "merged"},
		{"v": 1, "kind": "prediction", "ts": now - 36, "stop_id": "is2", "sid": "int-1", "source": "claude", "text": "清理分支", "filter": nil, "delivered": true},
	}
	if err := a.Append(events...); err != nil {
		t.Fatal(err)
	}
	all, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}

	pairs, dangling := reportPairs(all, now-200)
	if len(pairs) != 3 || dangling != 1 {
		t.Fatalf("reportPairs got %d pairs, %d dangling (want 3 pairs, 1 dangling — confer-1 excluded)", len(pairs), dangling)
	}
	for _, p := range pairs {
		if store.Str(p.stop["sid"]) == "confer-1" {
			t.Fatalf("confer-1 leaked into reportPairs: %+v", p)
		}
	}
	// Pair 0: ds1 -> delegated follow-up (typed=false)
	// Pair 1: ds2 -> human follow-up "提 PR 吧" (typed=true)
	// Pair 2: is1 -> human follow-up "合并吧" (typed=true)
	if pairs[0].typed(false) {
		t.Fatalf("delegated -> delegated should not be typed: %+v", pairs[0].prompt)
	}
	if !pairs[1].typed(false) {
		t.Fatalf("delegated -> human should be retained in typed: %+v", pairs[1].prompt)
	}
	if !pairs[2].typed(false) {
		t.Fatalf("task-notification -> human should be retained in typed: %+v", pairs[2].prompt)
	}

	samples := engine.StyleSamples(all, nil)
	for _, s := range samples {
		if strings.Contains(s, "confer") {
			t.Fatalf("confer prompt leaked into styleSamples: %v", samples)
		}
	}

	// Even if confer-1 had a newer timestamped prediction, latestSuggestion must skip it.
	if err := a.Append(
		store.Record{"v": 1, "kind": "stop", "ts": now - 5, "stop_id": "cs3", "sid": "confer-1", "source": "grok", "host": conferMislabeled, "assistant": "latest confer"},
		store.Record{"v": 1, "kind": "prediction", "ts": now - 4, "stop_id": "cs3", "sid": "confer-1", "source": "grok", "text": "should be skipped", "filter": nil},
	); err != nil {
		t.Fatal(err)
	}
	pred, st, err := engine.LatestSuggestion(a, 1800, "")
	if err != nil || pred == nil || store.Str(st["stop_id"]) != "is2" {
		t.Fatalf("latestSuggestion = (%+v, %+v, %v), want stop_id=is2", pred, st, err)
	}
}
