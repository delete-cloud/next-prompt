package eval

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestEmptyShutdownStopAllFourConsumers(t *testing.T) {
	now := store.Timestamp(time.Now())
	lodyHost := store.Record{"host": "lody", "chain": []any{"grok", "Lody Helper"}}

	variants := []struct {
		name string
		stop store.Record
	}{
		{
			name: "current failed shutdown",
			stop: store.Record{"v": 1, "kind": "stop", "ts": now - 59, "stop_id": "sd1", "sid": "s1", "source": "grok", "host": lodyHost,
				"outcome": "failed", "skip": "failed", "reason": "shutdown", "assistant": "", "assistant_len": float64(0)},
		},
		{
			name: "legacy reason:shutdown",
			stop: store.Record{"v": 1, "kind": "stop", "ts": now - 59, "stop_id": "sd2", "sid": "s1", "source": "grok", "host": lodyHost,
				"skip": "reason:shutdown", "reason": "shutdown", "assistant": "", "assistant_len": float64(0)},
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			a := store.App{Home: t.TempDir(), Data: t.TempDir()}
			if err := a.EnsureDirs(); err != nil {
				t.Fatal(err)
			}
			firstPrompt := store.Record{"v": 1, "kind": "prompt", "ts": now - 61, "sid": "s1", "source": "grok", "host": lodyHost, "prompt": "查一下日志"}
			completedStop := store.Record{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "ok1", "sid": "s1", "source": "grok", "host": lodyHost,
				"outcome": "completed", "reason": "end_turn", "assistant": "日志查完了，要修吗？", "assistant_len": float64(10)}
			pred := store.Record{"v": 1, "kind": "prediction", "ts": now - 58, "stop_id": "ok1", "sid": "s1", "source": "grok",
				"text": "修吧", "filter": nil, "delivered": true}

			if err := a.Append(firstPrompt, completedStop, tc.stop, pred); err != nil {
				t.Fatal(err)
			}
			events, err := a.Events(0)
			if err != nil {
				t.Fatal(err)
			}

			// 1. movedOn must NOT mark completedStop stale due to empty shutdown stop.
			if engine.MovedOn(events, completedStop) {
				t.Fatalf("movedOn returned true for %s", tc.name)
			}

			// 2. latestSuggestion must still surface pred from ok1.
			gotPred, gotStop, err := engine.LatestSuggestion(a, 1800, "")
			if err != nil || gotPred == nil || store.Str(gotStop["stop_id"]) != "ok1" {
				t.Fatalf("latestSuggestion = (%+v, %+v, %v), want stop_id=ok1", gotPred, gotStop, err)
			}

			// 3. reportPairs must pair subsequent prompt with completedStop (ok1) + pred, NOT tc.stop.
			followup := store.Record{"v": 1, "kind": "prompt", "ts": now - 50, "sid": "s1", "source": "grok", "host": lodyHost, "prompt": "修吧"}
			secondStop := store.Record{"v": 1, "kind": "stop", "ts": now - 40, "stop_id": "ok2", "sid": "s1", "source": "grok", "host": lodyHost,
				"outcome": "completed", "reason": "end_turn", "assistant": "修好了", "assistant_len": float64(3)}
			allWithFollowup := append(append([]store.Record(nil), events...), followup, secondStop)
			pairs, _ := reportPairs(allWithFollowup, now-120)
			if len(pairs) != 1 || store.Str(pairs[0].stop["stop_id"]) != "ok1" || store.Str(pairs[0].primary["text"]) != "修吧" {
				t.Fatalf("reportPairs = %+v, want pair on ok1 with primary pred", pairs)
			}

			// 4. historyTurns must NOT blank out turn 0's assistant reply from ok1.
			turns, _ := engine.HistoryTurns(secondStop, allWithFollowup)
			if len(turns) != 2 || turns[0].Assistant != "日志查完了，要修吗？" {
				t.Fatalf("historyTurns = %+v, want turn 0 assistant preserved", turns)
			}
		})
	}

	t.Run("continuation stop still refreshes historyTurns assistant while genuine failed stop still supersedes", func(t *testing.T) {
		p1 := store.Record{"v": 1, "kind": "prompt", "ts": now - 60, "sid": "s2", "source": "claude", "prompt": "改一下"}
		st1 := store.Record{"v": 1, "kind": "stop", "ts": now - 59, "stop_id": "c1", "sid": "s2", "source": "claude", "assistant": "第一段"}
		cont := store.Record{"v": 1, "kind": "stop", "ts": now - 58, "stop_id": "c2", "sid": "s2", "source": "claude",
			"skip": "continuation", "assistant": "补充后的完整回复", "assistant_len": float64(8)}
		p2 := store.Record{"v": 1, "kind": "prompt", "ts": now - 50, "sid": "s2", "source": "claude", "prompt": "跑测试"}
		st2 := store.Record{"v": 1, "kind": "stop", "ts": now - 40, "stop_id": "c3", "sid": "s2", "source": "claude", "assistant": "全过了"}
		turns, _ := engine.HistoryTurns(st2, []store.Record{p1, st1, cont, p2, st2})
		if len(turns) != 2 || turns[0].Assistant != "补充后的完整回复" {
			t.Fatalf("continuation assistant not preserved in historyTurns: %+v", turns)
		}

		// Genuine failed stop (non-shutdown) MUST still trigger movedOn.
		realFail := store.Record{"v": 1, "kind": "stop", "ts": now - 57, "stop_id": "f1", "sid": "s2", "source": "claude",
			"outcome": "failed", "skip": "failed", "reason": "error", "assistant": "", "assistant_len": float64(0)}
		if !engine.MovedOn([]store.Record{st1, realFail}, st1) {
			t.Fatal("genuine failed stop should supersede st1 in movedOn")
		}
	})
}

func TestStalePredictionRecordedAndExcludedFromShownAndFiltered(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>提交吧</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)

	cfg := a.Config()
	stop, err := engine.RecordTurnEnd(a, store.Record{"sid": "s1", "source": "claude", "assistant": "改好了。", "ts": 100.0}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate delivery-boundary staleness (generation moved on right before wire write).
	if err := engine.Suggest(a, context.Background(), stop, cfg, nil, nil, engine.DeliveryUI, func(msg store.Record) (bool, error) {
		return false, engine.ErrStaleDelivery
	}, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.Events(0)
	if err != nil || len(events) != 2 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	pred := events[1]
	if pred["stale"] != true || pred["filter"] != "stale" || pred["delivered"] != false {
		t.Fatalf("stale prediction fields wrong: %#v", pred)
	}
	// Verify reportStats does NOT count stale (with or without filter="stale") as shown or filt-hit.
	var stats reportStats
	stats.tally(pred, "提交吧", "SAME", false, 105.0, false)
	legacyStale := store.Record{"text": "提交吧", "stale": true, "filter": nil}
	stats.tally(legacyStale, "提交吧", "SAME", false, 105.0, false)
	if stats.shown != 0 || stats.filtered != 0 || stats.exact != 0 {
		t.Fatalf("stale predictions polluted reportStats: %+v", stats)
	}
}
