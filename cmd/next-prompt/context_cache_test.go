package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSelectTurnWindowPinnedRunwayAndHeadDropImmunity(t *testing.T) {
	var all []string
	for i := 0; i < 40; i++ {
		all = append(all, formatTurnBlock(contextTurn{
			prompt:    fmt.Sprintf("turn-%d prompt", i),
			assistant: fmt.Sprintf("turn-%d reply", i),
		}))
	}

	var pin prefixPin
	rebases := 0
	var prevFirst string
	for n := 1; n <= len(all); n++ {
		ts := float64(1000 + n*60) // 1 min apart (always warm)
		got, anchor, _ := selectTurnWindow(all[:n], pin, ts)
		if len(got) == 0 || len(got) > contextMaxTurns {
			t.Fatalf("n=%d: len=%d outside [1..%d]", n, len(got), contextMaxTurns)
		}
		if n <= contextMaxTurns && (len(got) != n || got[0] != all[0]) {
			t.Fatalf("n=%d: expected full initial runway from turn 0, got len=%d first=%q", n, len(got), got[0])
		}
		if n > 1 && got[0] != prevFirst {
			rebases++
			if len(got) != contextMinTurns {
				t.Fatalf("n=%d: rebase len=%d, want %d", n, len(got), contextMinTurns)
			}
		}
		// Dropping ANY turns strictly before the pinned start turn must leave the slice identical.
		startIdx := n - len(got)
		for drop := 1; drop <= startIdx; drop++ {
			truncated, truncAnchor, _ := selectTurnWindow(all[drop:n], pin, ts)
			if len(truncated) != len(got) || truncated[0] != got[0] || truncAnchor != anchor {
				t.Fatalf("n=%d start=%d drop=%d shifted window from %q to %q", n, startIdx, drop, got[0], truncated[0])
			}
		}
		pin = prefixPin{Anchor: anchor, TS: ts}
		prevFirst = got[0]
	}
	// Over 40 turns with [4..16]: Turn 1..16 (0 rebases), rebase at 17 -> 17..29 (13 turns),
	// rebase at 30 -> 30..40 (11 turns) = exactly 2 rebases total.
	if rebases != 2 {
		t.Fatalf("40-turn warm session had %d rebases, want 2", rebases)
	}
}

func TestSelectTurnWindowColdTTLReset(t *testing.T) {
	var all []string
	for i := 0; i < 10; i++ {
		all = append(all, formatTurnBlock(contextTurn{
			prompt:    fmt.Sprintf("p-%d", i),
			assistant: fmt.Sprintf("a-%d", i),
		}))
	}

	// Build up a warm pin rooted at turn 0 up to n=9.
	pin := prefixPin{Anchor: turnBlockAnchor(all[0]), TS: 10000}

	// Exactly at TTL boundary (<= 45m): still warm, stays pinned at turn 0.
	warm, warmAnchor, keptWarm := selectTurnWindow(all, pin, 10000+contextColdResetTTL.Seconds())
	if !keptWarm || len(warm) != 10 || warm[0] != all[0] || warmAnchor != pin.Anchor {
		t.Fatalf("within TTL boundary unexpectedly rebased: kept=%v len=%d", keptWarm, len(warm))
	}

	// Past TTL (> 45m): cache is cold, resets cleanly to the last contextMinTurns blocks.
	cold, coldAnchor, keptCold := selectTurnWindow(all, pin, 10000+contextColdResetTTL.Seconds()+1)
	if keptCold || len(cold) != contextMinTurns || cold[0] != all[len(all)-contextMinTurns] || coldAnchor != turnBlockAnchor(cold[0]) {
		t.Fatalf("past TTL expected reset to last %d turns, got kept=%v len=%d first=%q", contextMinTurns, keptCold, len(cold), cold[0])
	}

	// Unpinned cold start on a mid-session history (n > contextMinTurns) also opens at contextMinTurns.
	coldStart, _, keptStart := selectTurnWindow(all, prefixPin{}, 10000)
	if keptStart || len(coldStart) != contextMinTurns || coldStart[0] != all[len(all)-contextMinTurns] {
		t.Fatalf("unpinned cold start expected last %d turns, got kept=%v len=%d", contextMinTurns, keptStart, len(coldStart))
	}

	// Short session (n <= contextMinTurns): cold TTL does not drop turns.
	short, _, _ := selectTurnWindow(all[:3], pin, 10000+contextColdResetTTL.Seconds()+3600)
	if len(short) != 3 || short[0] != all[0] {
		t.Fatalf("short session past TTL should keep all %d turns, got %d", 3, len(short))
	}
}

func TestLatestPrefixPinFiltersNonModelAndErrors(t *testing.T) {
	stop := record{"sid": "s1", "stop_id": "st-cur", "ts": float64(500)}
	events := []record{
		{"kind": "prediction", "sid": "s1", "stop_id": "st-1", "ts": float64(100), "prefix_anchor": "aaaa1111bbbb2222", "text": "继续"},
		{"kind": "prediction", "sid": "s1", "stop_id": "st-2", "ts": float64(200), "prefix_anchor": "stale111stale222", "filter": "stale", "text": "继续"},
		{"kind": "prediction", "sid": "s1", "stop_id": "st-3", "ts": float64(300), "prefix_anchor": "err00000err00000", "filter": "api_error"},
		{"kind": "prediction", "sid": "s1", "stop_id": "st-4", "ts": float64(350), "prefix_anchor": "cap00000cap00000", "filter": "daily_cap"},
		{"kind": "prediction", "sid": "other", "stop_id": "st-5", "ts": float64(400), "prefix_anchor": "other000other000", "text": "ok"},
		{"kind": "prediction", "sid": "s1", "stop_id": "st-future", "ts": float64(600), "prefix_anchor": "future00future00", "text": "ok"},
	}
	got := latestPrefixPin(stop, events)
	if got.Anchor != "stale111stale222" || got.TS != 200 {
		t.Fatalf("latestPrefixPin = %+v, want {Anchor:stale111stale222 TS:200}", got)
	}
}

func TestContextUnifiedAppendOnlyPrefixAndAgentBudget(t *testing.T) {
	day0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	day1 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.Local)

	// Seed 6 short prompts on local day0 so local day1 freezes them into a stable snapshot.
	var events []record
	for i := 0; i < 6; i++ {
		events = append(events, record{
			"kind": "prompt", "ts": float64(day0.Unix() + int64(i*10)),
			"sid": "prior", "prompt": fmt.Sprintf("短句%d", i+1),
		})
	}

	var prefixes []string
	for turn := 1; turn <= 20; turn++ {
		ts := float64(day1.Unix() + int64(turn*60))
		// Interleave a new short prompt in another session on day1; must NOT mutate day1's frozen style prefix.
		events = append(events, record{
			"kind": "prompt", "ts": ts - 10,
			"sid": "other-session", "prompt": fmt.Sprintf("今天的新短句%d", turn),
		})
		promptText := fmt.Sprintf("第 %d 轮用户问题：", turn) + strings.Repeat("需求细节", 180)
		assistantHead := fmt.Sprintf("第 %d 轮开头：", turn)
		assistantTail := fmt.Sprintf("结尾核心问题-%d？", turn)
		assistantText := assistantHead + strings.Repeat("过程日志", 320) + assistantTail
		events = append(events, record{
			"kind": "prompt", "ts": ts,
			"sid": "main-sess", "prompt": clip(promptText, 3000, 1000),
		})
		stop := record{
			"kind": "stop", "ts": ts + 5,
			"sid": "main-sess", "stop_id": fmt.Sprintf("stop-%d", turn),
			"assistant": clip(assistantText, 400, 2200),
		}
		parts := buildContextPartsWithIgnored(stop, nil, events, nil, nil, fmt.Sprintf("## branch-%d", turn), nil)
		prefixes = append(prefixes, parts.CachePrefix)

		if parts.PrefixAnchor == "" {
			t.Fatalf("turn %d: empty PrefixAnchor", turn)
		}
		// 1 style block + <= 16 turn blocks = <= 17 blocks (always inside Anthropic's 20-block lookback).
		if len(parts.CacheBlocks) > contextMaxTurns+1 {
			t.Fatalf("turn %d: CacheBlocks=%d exceeds %d", turn, len(parts.CacheBlocks), contextMaxTurns+1)
		}
		if strings.Contains(parts.CachePrefix, "git_status") {
			t.Fatalf("turn %d: volatile git_status leaked into CachePrefix", turn)
		}
		if !strings.Contains(parts.CachePrefix, assistantHead) || !strings.Contains(parts.CachePrefix, assistantTail) {
			t.Fatalf("turn %d: current turn head/tail missing from unified CachePrefix", turn)
		}
		if !strings.Contains(parts.Dynamic, fmt.Sprintf("## branch-%d", turn)) || !strings.Contains(parts.Dynamic, "Reply with <next>") {
			t.Fatalf("turn %d: Dynamic missing git_status or reply cue: %s", turn, parts.Dynamic)
		}
		if !strings.HasPrefix(parts.CachePrefix, "<style_samples ") {
			t.Fatalf("turn %d: CachePrefix should start with <style_samples>, got %q", turn, runePrefix(parts.CachePrefix, 40))
		}
		if strings.Contains(parts.CachePrefix, "今天的新短句") {
			t.Fatalf("turn %d: current-day prompt leaked into frozen <style_samples>", turn)
		}
		// Record both the completed stop and the prediction with prefix_anchor, mirroring live suggest().
		events = append(events, stop, record{
			"kind": "prediction", "ts": ts + 6,
			"sid": "main-sess", "stop_id": fmt.Sprintf("stop-%d", turn),
			"prefix_anchor": parts.PrefixAnchor, "text": "继续",
		})
	}

	// Turns 1..16: 100% strict append-only (0 rebases across 15 consecutive transitions!).
	for i := 1; i < contextMaxTurns; i++ {
		if !strings.HasPrefix(prefixes[i], prefixes[i-1]+"\n\n<turn>\n") {
			t.Fatalf("turn %d -> %d broke append-only CachePrefix within initial %d-turn runway", i, i+1, contextMaxTurns)
		}
	}
	// Turn 17 rebases to contextMinTurns (4), then Turns 17..20 are strict append-only again.
	for i := contextMaxTurns + 1; i < len(prefixes); i++ {
		if !strings.HasPrefix(prefixes[i], prefixes[i-1]+"\n\n<turn>\n") {
			t.Fatalf("turn %d -> %d broke append-only CachePrefix after rebase", i, i+1)
		}
	}

	// Brand-new session on the same local day shares the exact frozen <style_samples> block.
	otherStop := record{"kind": "stop", "ts": float64(day1.Unix() + 5000), "sid": "brand-new", "stop_id": "new-1", "assistant": "ready"}
	otherParts := buildContextPartsWithIgnored(otherStop, nil, events, nil, nil, "", nil)
	styleEnd := strings.Index(prefixes[0], "</style_samples>") + len("</style_samples>")
	if len(otherParts.CacheBlocks) < 1 || otherParts.CacheBlocks[0] != prefixes[0][:styleEnd] {
		t.Fatalf("new session on same local day did not share exact frozen <style_samples> block")
	}

	// Verify a warm late-night session crossing local midnight preserves its frozen <style_samples>
	// instead of invalidating the active KV cache, then picks up the new day's style on cold reset.
	lateNight := time.Date(2026, 12, 11, 23, 55, 0, 0, time.Local)
	afterMidnight := time.Date(2026, 12, 12, 0, 5, 0, 0, time.Local)
	events = append(events, record{
		"kind": "prompt", "ts": float64(lateNight.Unix() - 3600),
		"sid": "other-session", "prompt": "今晚新风格样本",
	})
	events = append(events, record{
		"kind": "prompt", "ts": float64(lateNight.Unix()),
		"sid": "night-owl", "prompt": "熬夜修 bug",
	})
	nightStop1 := record{"kind": "stop", "ts": float64(lateNight.Unix() + 10), "sid": "night-owl", "stop_id": "no-1", "assistant": "修好了"}
	nightParts1 := buildContextPartsWithIgnored(nightStop1, nil, events, nil, nil, "", nil)
	events = append(events, nightStop1, record{
		"kind": "prediction", "ts": float64(lateNight.Unix() + 12), "sid": "night-owl", "stop_id": "no-1",
		"prefix_anchor": nightParts1.PrefixAnchor, "prefix_style_day": nightParts1.StyleDay, "text": "继续",
	})
	events = append(events, record{
		"kind": "prompt", "ts": float64(afterMidnight.Unix()),
		"sid": "night-owl", "prompt": "跑下测试",
	})
	nightStop2 := record{"kind": "stop", "ts": float64(afterMidnight.Unix() + 10), "sid": "night-owl", "stop_id": "no-2", "assistant": "全绿"}
	nightParts2 := buildContextPartsWithIgnored(nightStop2, nil, events, nil, nil, "", nil)
	if !strings.HasPrefix(nightParts2.CachePrefix, nightParts1.CachePrefix+"\n\n<turn>\n") {
		t.Fatalf("warm session crossing midnight broke append-only CachePrefix:\nbefore=%s\nafter=%s", nightParts1.CachePrefix, nightParts2.CachePrefix)
	}
	if strings.Contains(nightParts2.CachePrefix, "今晚新风格样本") {
		t.Fatalf("warm session crossing midnight unexpectedly refreshed <style_samples>")
	}
	// After idling > 45m, the cold reset picks up the new day's frozen <style_samples>.
	nextMorning := afterMidnight.Add(2 * time.Hour)
	events = append(events, nightStop2, record{
		"kind": "prediction", "ts": float64(afterMidnight.Unix() + 12), "sid": "night-owl", "stop_id": "no-2",
		"prefix_anchor": nightParts2.PrefixAnchor, "prefix_style_day": nightParts2.StyleDay, "text": "继续",
	})
	events = append(events, record{"kind": "prompt", "ts": float64(nextMorning.Unix()), "sid": "night-owl", "prompt": "早安继续"})
	nightStop3 := record{"kind": "stop", "ts": float64(nextMorning.Unix() + 10), "sid": "night-owl", "stop_id": "no-3", "assistant": "好"}
	nightParts3 := buildContextPartsWithIgnored(nightStop3, nil, events, nil, nil, "", nil)
	if !strings.Contains(nightParts3.CachePrefix, "今晚新风格样本") {
		t.Fatalf("cold session on new day did not refresh <style_samples>: %s", nightParts3.CachePrefix)
	}
}

func TestHistoryTurnsIgnoresSkippedStops(t *testing.T) {
	events := []record{
		{"kind": "prompt", "ts": float64(10), "sid": "s1", "prompt": "修一下 bug"},
		{"kind": "stop", "ts": float64(15), "sid": "s1", "stop_id": "st1", "assistant": "已经修好了"},
		{"kind": "prompt", "ts": float64(20), "sid": "s1", "prompt": "跑测试"},
	}
	stop2 := record{"kind": "stop", "ts": float64(25), "sid": "s1", "stop_id": "st2", "assistant": "测试全过"}
	before := buildContextPartsWithIgnored(stop2, nil, events, nil, nil, "", nil)

	// Insert failed/cancelled/error_reply stops after st1 before prompt 2: must not overwrite st1.
	eventsWithSkipped := []record{
		events[0],
		events[1],
		{"kind": "stop", "ts": float64(16), "sid": "s1", "stop_id": "st1-cancel", "skip": "cancelled", "assistant": "中断噪声"},
		{"kind": "stop", "ts": float64(17), "sid": "s1", "stop_id": "st1-fail", "skip": "failed", "assistant": "失败噪声"},
		{"kind": "stop", "ts": float64(18), "sid": "s1", "stop_id": "st1-err", "skip": "error_reply", "assistant": "错误噪声"},
		events[2],
	}
	after := buildContextPartsWithIgnored(stop2, nil, eventsWithSkipped, nil, nil, "", nil)
	if after.CachePrefix != before.CachePrefix {
		t.Fatalf("skipped stops mutated earlier turn CachePrefix:\nbefore=%s\nafter=%s", before.CachePrefix, after.CachePrefix)
	}
	if strings.Contains(after.CachePrefix, "噪声") {
		t.Fatalf("skipped stop assistant leaked into CachePrefix: %s", after.CachePrefix)
	}

	// Continuation stops still refresh turn 1's assistant before turn 2 freezes it into CachePrefix
	// (preserving TestEmptyShutdownStopAllFourConsumers contract).
	eventsWithCont := []record{
		events[0],
		events[1],
		{"kind": "stop", "ts": float64(16), "sid": "s1", "stop_id": "st1-cont", "skip": "continuation", "assistant": "补充完整回复"},
		events[2],
	}
	contParts := buildContextPartsWithIgnored(stop2, nil, eventsWithCont, nil, nil, "", nil)
	if !strings.Contains(contParts.CachePrefix, "补充完整回复") {
		t.Fatalf("continuation stop should refresh earlier turn assistant before entering CachePrefix: %s", contParts.CachePrefix)
	}
}

func TestRecallHistoryAndProviderClipParity(t *testing.T) {
	// Verify clip order parity even for wrapped prompts > 4020 runes and long replies > 2620 runes.
	longReply := strings.Repeat("前半段内容。", 120) + strings.Repeat("中间内容。", 600) + strings.Repeat("结尾总结。", 150)
	longPrompt := "<system-reminder>meta</system-reminder>" + strings.Repeat("用户输入。", 1200)
	stop := record{
		"kind": "stop", "ts": float64(200), "sid": "s1", "stop_id": "st2",
		"assistant": "done",
	}
	events := []record{
		{"kind": "prompt", "ts": float64(1), "sid": "s1", "prompt": clip(longPrompt, 3000, 1000)},
		{"kind": "stop", "ts": float64(2), "sid": "s1", "stop_id": "st1", "assistant": clip(longReply, 400, 2200)},
		{"kind": "prompt", "ts": float64(10), "sid": "s1", "prompt": "下一步"},
	}
	messages := []record{
		{"role": "user", "content": longPrompt},
		{"role": "assistant", "content": longReply},
		{"role": "user", "content": "下一步"},
		{"role": "assistant", "content": "done"},
	}
	recallTurns := providerTurns(messages, "下一步")
	eventTurns, _ := historyTurns(stop, events)
	if len(recallTurns) != len(eventTurns) || recallTurns[0].prompt != eventTurns[0].prompt || recallTurns[0].assistant != eventTurns[0].assistant {
		t.Fatalf("providerTurns and historyTurns diverged on long/wrapped turn clipping")
	}

	// Verify Recall-only sessions with 36 turns (hitting maxRecallMessages=64 cap) stay append-only
	// across the pinned runway with only 2 rebases total.
	var recallMsgs []record
	var prevPrefix string
	var pin prefixPin
	pinned := 0
	for turn := 1; turn <= 36; turn++ {
		recallMsgs = append(recallMsgs,
			record{"role": "user", "content": fmt.Sprintf("recall-u-%d", turn)},
			record{"role": "assistant", "content": fmt.Sprintf("recall-a-%d", turn)},
		)
		bounded := recallMsgs[max(0, len(recallMsgs)-maxRecallMessages):]
		ts := float64(1000 + turn*10)
		st := record{"kind": "stop", "ts": ts, "sid": "rec-only", "stop_id": fmt.Sprintf("r-%d", turn), "assistant": fmt.Sprintf("recall-a-%d", turn)}
		parts := buildContextPartsWithPin(st, nil, nil, bounded, []string{"继续"}, "", nil, &pin)
		if turn > 1 && parts.PrefixAnchor == pin.Anchor {
			pinned++
			if !strings.HasPrefix(parts.CachePrefix, prevPrefix+"\n\n<turn>\n") {
				t.Fatalf("Recall-only turn %d -> %d broke append-only prefix", turn-1, turn)
			}
		}
		pin = prefixPin{Anchor: parts.PrefixAnchor, TS: ts}
		prevPrefix = parts.CachePrefix
	}
	if pinned != 33 {
		t.Fatalf("Recall-only 36-turn session preserved prefix %d/35 times (expected 33)", pinned)
	}
}

func TestStableStyleSamplesLocalDayAndFallback(t *testing.T) {
	localMorning := time.Date(2026, 12, 11, 1, 0, 0, 0, time.Local)
	prevEvening := time.Date(2026, 12, 10, 23, 0, 0, 0, time.Local)

	fewEvents := []record{
		{"kind": "prompt", "ts": float64(prevEvening.Unix()), "sid": "a", "prompt": "昨天1"},
		{"kind": "prompt", "ts": float64(prevEvening.Unix() + 10), "sid": "a", "prompt": "昨天2"},
		{"kind": "prompt", "ts": float64(localMorning.Unix() - 10), "sid": "b", "prompt": "今天新短句"},
	}
	fallback := stableStyleSamples(fewEvents, nil, nil, float64(localMorning.Unix()))
	if !includes(fallback, "今天新短句") {
		t.Fatalf("expected warm-up fallback to include current-day prompt when <5 pre-day samples exist, got %v", fallback)
	}

	seed := []string{"种子1", "种子2", "种子3"}
	frozen := stableStyleSamples(fewEvents, seed, nil, float64(localMorning.Unix()))
	if includes(frozen, "今天新短句") {
		t.Fatalf("current-day prompt leaked into frozen style samples: %v", frozen)
	}
	if !includes(frozen, "昨天1") || !includes(frozen, "种子1") {
		t.Fatalf("expected pre-day + seed samples in frozen set, got %v", frozen)
	}
}

func TestCacheMetricsInStatusReportAndReplay(t *testing.T) {
	home := t.TempDir()
	data := t.TempDir()
	a := app{home: home, data: data}
	now := timestamp(time.Now())

	// Seed an older (>24h) prediction with low cache hit plus two recent predictions (one shown, one
	// filtered as "none") so status, report, and replay all exercise cache-hit reporting.
	events := []record{
		{"v": 1, "kind": "stop", "ts": now - 48*3600, "sid": "old", "source": "agy", "stop_id": "st-old", "assistant": "done", "host": record{"host": "lody"}},
		{"v": 1, "kind": "prediction", "ts": now - 48*3600 + 1, "sid": "old", "source": "agy", "stop_id": "st-old", "text": "继续", "delivered": true, "ms": 800,
			"usage": record{"input_tokens": 900, "output_tokens": 10, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 0}},
		{"v": 1, "kind": "prompt", "ts": now - 48*3600 + 10, "sid": "old", "source": "agy", "prompt": "继续"},

		{"v": 1, "kind": "stop", "ts": now - 600, "sid": "s1", "source": "agy", "stop_id": "st-1", "assistant": "修好了", "host": record{"host": "lody"}},
		{"v": 1, "kind": "prediction", "ts": now - 599, "sid": "s1", "source": "agy", "stop_id": "st-1", "text": "跑测试", "delivered": true, "ms": 500,
			"usage": record{"input_tokens": 300, "output_tokens": 12, "cache_read_input_tokens": 1700, "cache_creation_input_tokens": 0}},
		{"v": 1, "kind": "prompt", "ts": now - 580, "sid": "s1", "source": "agy", "prompt": "跑测试"},

		{"v": 1, "kind": "stop", "ts": now - 300, "sid": "s1", "source": "agy", "stop_id": "st-2", "assistant": "等等结果", "host": record{"host": "lody"}},
		{"v": 1, "kind": "prediction", "ts": now - 299, "sid": "s1", "source": "agy", "stop_id": "st-2", "text": "", "filter": "none", "delivered": false, "ms": 450,
			"usage": record{"input_tokens": 200, "output_tokens": 5, "cache_read_input_tokens": 800, "cache_creation_input_tokens": 0}},
		{"v": 1, "kind": "prompt", "ts": now - 280, "sid": "s1", "source": "agy", "prompt": "好了吗"},
	}
	if err := a.append(events...); err != nil {
		t.Fatalf("append events: %v", err)
	}

	// Stored replay for st-1 with two models (one with cache_write to verify write= formatting).
	evals := []record{
		{"v": 1, "kind": "replay", "run": "r-cache", "stop_id": "st-1", "source": "agy", "sid": "s1", "model_id": "m-ds", "text": "跑测试", "ms": 520,
			"usage": record{"input_tokens": 400, "output_tokens": 10, "cache_read_input_tokens": 1600, "cache_creation_input_tokens": 0}},
		{"v": 1, "kind": "replay", "run": "r-cache", "stop_id": "st-1", "source": "agy", "sid": "s1", "model_id": "m-ant", "text": "跑测试", "ms": 910,
			"usage": record{"input_tokens": 200, "output_tokens": 14, "cache_read_input_tokens": 1500, "cache_creation_input_tokens": 300}},
	}
	if err := a.appendEval(evals...); err != nil {
		t.Fatalf("append eval: %v", err)
	}

	statusOut, err := captureStdout(t, a.status)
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

	reportOut, err := captureStdout(t, func() error {
		return a.report(1, 0, false, false)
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

	replayOut, err := captureStdout(t, func() error {
		return a.replay(replayOptions{run: "r-cache", days: 7, scope: "all"})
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

func TestContextCacheTurn1ToTurn2AnchorStabilityWithTranscript(t *testing.T) {
	// Place Turn 1 right before local midnight and Turn 2 right after local midnight so
	// preserving StyleDay proves keptPin == true in addition to identical PrefixAnchor.
	beforeMidnight := time.Date(2026, 12, 11, 23, 55, 0, 0, time.Local)
	afterMidnight := time.Date(2026, 12, 12, 0, 5, 0, 0, time.Local)

	var events []record
	for i := 0; i < 6; i++ {
		events = append(events, record{
			"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86400 + int64(i*10)),
			"sid": "prior", "prompt": fmt.Sprintf("旧短句%d", i+1),
		})
	}
	events = append(events, record{
		"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 3600),
		"sid": "other", "prompt": "当天新短句",
	})

	// Fresh session Turn 1: 1 local prompt AND a 1-turn transcript matching Turn 1.
	events = append(events, record{
		"kind": "prompt", "ts": float64(beforeMidnight.Unix()),
		"sid": "fresh-sess", "prompt": "帮我看下这个报错",
	})
	stop1 := record{
		"kind": "stop", "ts": float64(beforeMidnight.Unix() + 10),
		"sid": "fresh-sess", "stop_id": "st-1", "assistant": "定位到原因了，要我修吗？",
	}
	parts1 := buildContextPartsWithIgnored(stop1, []string{"帮我看下这个报错"}, events, nil, nil, "", nil)
	if parts1.PrefixAnchor == "" {
		t.Fatal("Turn 1 produced empty PrefixAnchor")
	}
	events = append(events, stop1, record{
		"kind": "prediction", "ts": float64(beforeMidnight.Unix() + 12),
		"sid": "fresh-sess", "stop_id": "st-1",
		"prefix_anchor": parts1.PrefixAnchor, "prefix_style_day": parts1.StyleDay, "text": "修吧",
	})

	// Turn 2: 2 local prompts, no transcript (or 2-turn transcript).
	events = append(events, record{
		"kind": "prompt", "ts": float64(afterMidnight.Unix()),
		"sid": "fresh-sess", "prompt": "修吧",
	})
	stop2 := record{
		"kind": "stop", "ts": float64(afterMidnight.Unix() + 10),
		"sid": "fresh-sess", "stop_id": "st-2", "assistant": "修好了，跑测试？",
	}
	parts2 := buildContextPartsWithIgnored(stop2, nil, events, nil, nil, "", nil)
	if parts2.PrefixAnchor != parts1.PrefixAnchor {
		t.Fatalf("Turn 1 -> Turn 2 changed PrefixAnchor (%q -> %q) when Turn 1 had a 1-turn transcript",
			parts1.PrefixAnchor, parts2.PrefixAnchor)
	}
	if parts2.StyleDay != parts1.StyleDay {
		t.Fatalf("Turn 1 -> Turn 2 dropped warm pin (keptPin=false): StyleDay %.0f -> %.0f",
			parts1.StyleDay, parts2.StyleDay)
	}
	if !strings.HasPrefix(parts2.CachePrefix, parts1.CachePrefix+"\n\n<turn>\n") {
		t.Fatalf("Turn 1 -> Turn 2 broke append-only CachePrefix:\nturn1=%s\nturn2=%s",
			parts1.CachePrefix, parts2.CachePrefix)
	}

	// Resumed session: transcript has strictly more turns than local history (3 vs 1)
	// and must load prior prompts while preserving the current turn's p:<ts> ID on the tail.
	resEvents := []record{
		{"kind": "prompt", "ts": float64(beforeMidnight.Unix()), "sid": "resumed-sess", "prompt": "继续修"},
	}
	resStop := record{
		"kind": "stop", "ts": float64(beforeMidnight.Unix() + 10),
		"sid": "resumed-sess", "stop_id": "res-1", "assistant": "修好了。",
	}
	resTranscript := []string{"历史问题一", "历史问题二", "继续修"}
	resParts := buildContextPartsWithIgnored(resStop, resTranscript, resEvents, nil, nil, "", nil)
	for _, want := range []string{"历史问题一", "历史问题二", "继续修", "修好了。"} {
		if !strings.Contains(resParts.CachePrefix, want) {
			t.Fatalf("resumed session context missing %q:\n%s", want, resParts.CachePrefix)
		}
	}
	// Directly verify mergeTranscriptTurns preserves local p:<ts> IDs on the matching tail
	// (and keeps current turn when a lagged transcript omits it).
	localTurns, _ := historyTurns(resStop, resEvents)
	merged := mergeTranscriptTurns(localTurns, resTranscript)
	if len(merged) != 3 || merged[2].id == "" || merged[2].id != localTurns[0].id {
		t.Fatalf("mergeTranscriptTurns did not preserve tail ID: got %+v, want tail id %q", merged, localTurns[0].id)
	}
	laggedMerged := mergeTranscriptTurns(localTurns, []string{"历史问题一", "历史问题二"})
	if len(laggedMerged) != 3 || laggedMerged[2].prompt != "继续修" || laggedMerged[2].id != localTurns[0].id {
		t.Fatalf("mergeTranscriptTurns lagged transcript lost current turn/id: got %+v", laggedMerged)
	}
}

func TestAudit15_DuplicateTurnContentDoesNotHijackPrefixAnchor(t *testing.T) {
	day1 := time.Date(2026, 12, 11, 23, 45, 0, 0, time.Local)
	var events []record
	for i := 0; i < 6; i++ {
		events = append(events, record{
			"kind": "prompt", "ts": float64(day1.Unix() - 86400 + int64(i*10)),
			"sid": "prior", "prompt": fmt.Sprintf("旧短句%d", i+1),
		})
	}

	for turn := 1; turn <= 17; turn++ {
		ts := float64(day1.Unix() + int64(turn*60)) // Turn 17 lands at 00:02 on day2 (still warm: 1 min apart)
		p := fmt.Sprintf("第%d轮", turn)
		aText := fmt.Sprintf("第%d轮完成", turn)
		if turn == 1 || turn == 17 {
			// Identical rendered <turn> content on Turn 1 and Turn 17.
			p = "继续"
			aText = "好了，下一步？"
		}
		events = append(events, record{"kind": "prompt", "ts": ts, "sid": "dup-sess", "prompt": p})
		stop := record{"kind": "stop", "ts": ts + 5, "sid": "dup-sess", "stop_id": fmt.Sprintf("st-%d", turn), "assistant": aText}
		parts := buildContextPartsWithIgnored(stop, nil, events, nil, nil, "", nil)
		if turn == 17 {
			// Turn 1 has aged out of the 16-turn window; Turn 17 must rebase to contextMinTurns (4),
			// NOT falsely match itself and shrink to 1 turn while carrying day1's stale StyleDay.
			turnBlocks := 0
			for _, b := range parts.CacheBlocks {
				if strings.HasPrefix(b, "<turn>\n") {
					turnBlocks++
				}
			}
			if turnBlocks != contextMinTurns {
				t.Fatalf("turn 17 got %d turn blocks, want %d (duplicate content hijacked anchor):\n%s",
					turnBlocks, contextMinTurns, parts.CachePrefix)
			}
			if !strings.Contains(parts.CachePrefix, "第14轮") || !strings.Contains(parts.CachePrefix, "第16轮") {
				t.Fatalf("turn 17 dropped recent turns 14..16:\n%s", parts.CachePrefix)
			}
			if wantDay := localDayStart(ts + 5); parts.StyleDay != wantDay {
				t.Fatalf("turn 17 kept stale StyleDay %.0f, want %.0f", parts.StyleDay, wantDay)
			}
		}
		events = append(events, stop, record{
			"kind": "prediction", "ts": ts + 6, "sid": "dup-sess", "stop_id": fmt.Sprintf("st-%d", turn),
			"prefix_anchor": parts.PrefixAnchor, "prefix_style_day": parts.StyleDay, "text": "继续",
		})
	}

	// Also verify duplicate between Turn 1 and Turn 16 (inside the window!) still rebases to 4 turns on Turn 17.
	var events2 []record
	for turn := 1; turn <= 17; turn++ {
		ts := float64(day1.Unix() + int64(turn*60))
		p := fmt.Sprintf("独特提问%d", turn)
		aText := fmt.Sprintf("独特回复%d", turn)
		if turn == 1 || turn == 16 {
			p = "继续"
			aText = "好了"
		}
		events2 = append(events2, record{"kind": "prompt", "ts": ts, "sid": "dup-16", "prompt": p})
		stop := record{"kind": "stop", "ts": ts + 5, "sid": "dup-16", "stop_id": fmt.Sprintf("d16-%d", turn), "assistant": aText}
		parts := buildContextPartsWithIgnored(stop, nil, events2, nil, nil, "", nil)
		if turn == 17 {
			turnBlocks := 0
			for _, b := range parts.CacheBlocks {
				if strings.HasPrefix(b, "<turn>\n") {
					turnBlocks++
				}
			}
			if turnBlocks != contextMinTurns {
				t.Fatalf("turn 17 (Turn 1 == Turn 16) got %d turn blocks, want %d:\n%s",
					turnBlocks, contextMinTurns, parts.CachePrefix)
			}
		}
		events2 = append(events2, stop, record{
			"kind": "prediction", "ts": ts + 6, "sid": "dup-16", "stop_id": fmt.Sprintf("d16-%d", turn),
			"prefix_anchor": parts.PrefixAnchor, "prefix_style_day": parts.StyleDay, "text": "继续",
		})
	}
}
