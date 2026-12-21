package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
)

func TestSelectTurnWindowPinnedRunwayAndHeadDropImmunity(t *testing.T) {
	var all []string
	for i := 0; i < 40; i++ {
		all = append(all, formatTurnBlock(contextTurn{
			Prompt:    fmt.Sprintf("turn-%d prompt", i),
			Assistant: fmt.Sprintf("turn-%d reply", i),
		}))
	}

	var pin PrefixPin
	rebases := 0
	var prevFirst string
	for n := 1; n <= len(all); n++ {
		ts := float64(1000 + n*60) // 1 min apart (always warm)
		got, anchor, _ := selectTurnWindow(all[:n], pin, ts)
		if len(got) == 0 || len(got) > ContextMaxTurns {
			t.Fatalf("n=%d: len=%d outside [1..%d]", n, len(got), ContextMaxTurns)
		}
		if n <= ContextMaxTurns && (len(got) != n || got[0] != all[0]) {
			t.Fatalf("n=%d: expected full initial runway from turn 0, got len=%d first=%q", n, len(got), got[0])
		}
		if n > 1 && got[0] != prevFirst {
			rebases++
			if len(got) != ContextMinTurns {
				t.Fatalf("n=%d: rebase len=%d, want %d", n, len(got), ContextMinTurns)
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
		pin = PrefixPin{Anchor: anchor, TS: ts}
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
			Prompt:    fmt.Sprintf("p-%d", i),
			Assistant: fmt.Sprintf("a-%d", i),
		}))
	}

	// Build up a warm pin rooted at turn 0 up to n=9.
	pin := PrefixPin{Anchor: turnBlockAnchor(all[0]), TS: 10000}

	// Exactly at TTL boundary (<= 2h): still warm, stays pinned at turn 0.
	warm, warmAnchor, keptWarm := selectTurnWindow(all, pin, 10000+contextColdResetTTL.Seconds())
	if !keptWarm || len(warm) != 10 || warm[0] != all[0] || warmAnchor != pin.Anchor {
		t.Fatalf("within TTL boundary unexpectedly rebased: kept=%v len=%d", keptWarm, len(warm))
	}

	// Past TTL (> 2h): cache is cold, resets cleanly to the last contextMinTurns blocks.
	cold, coldAnchor, keptCold := selectTurnWindow(all, pin, 10000+contextColdResetTTL.Seconds()+1)
	if keptCold || len(cold) != ContextMinTurns || cold[0] != all[len(all)-ContextMinTurns] || coldAnchor != turnBlockAnchor(cold[0]) {
		t.Fatalf("past TTL expected reset to last %d turns, got kept=%v len=%d first=%q", ContextMinTurns, keptCold, len(cold), cold[0])
	}

	// Unpinned cold start on a mid-session history (n > contextMinTurns) also opens at contextMinTurns.
	coldStart, _, keptStart := selectTurnWindow(all, PrefixPin{}, 10000)
	if keptStart || len(coldStart) != ContextMinTurns || coldStart[0] != all[len(all)-ContextMinTurns] {
		t.Fatalf("unpinned cold start expected last %d turns, got kept=%v len=%d", ContextMinTurns, keptStart, len(coldStart))
	}

	// Short session (n <= contextMinTurns): cold TTL does not drop turns.
	short, _, _ := selectTurnWindow(all[:ContextMinTurns], pin, 10000+contextColdResetTTL.Seconds()+3600)
	if len(short) != ContextMinTurns || short[0] != all[0] {
		t.Fatalf("short session past TTL should keep all %d turns, got %d", ContextMinTurns, len(short))
	}
}

func TestLatestPrefixPinFiltersNonModelAndErrors(t *testing.T) {
	stop := store.Record{"sid": "s1", "stop_id": "st-cur", "ts": float64(500)}
	events := []store.Record{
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
	var events []store.Record
	for i := 0; i < 6; i++ {
		events = append(events, store.Record{
			"kind": "prompt", "ts": float64(day0.Unix() + int64(i*10)),
			"sid": "prior", "prompt": fmt.Sprintf("短句%d", i+1),
		})
	}

	var prefixes []string
	for turn := 1; turn <= 20; turn++ {
		ts := float64(day1.Unix() + int64(turn*60))
		// Interleave a new short prompt in another session on day1; must NOT mutate day1's frozen style prefix.
		events = append(events, store.Record{
			"kind": "prompt", "ts": ts - 10,
			"sid": "other-session", "prompt": fmt.Sprintf("今天的新短句%d", turn),
		})
		promptText := fmt.Sprintf("第 %d 轮用户问题：", turn) + strings.Repeat("需求细节", 180)
		assistantHead := fmt.Sprintf("第 %d 轮开头：", turn)
		assistantTail := fmt.Sprintf("结尾核心问题-%d？", turn)
		assistantText := assistantHead + strings.Repeat("过程日志", 320) + assistantTail
		events = append(events, store.Record{
			"kind": "prompt", "ts": ts,
			"sid": "main-sess", "prompt": Clip(promptText, 3000, 1000),
		})
		stop := store.Record{
			"kind": "stop", "ts": ts + 5,
			"sid": "main-sess", "stop_id": fmt.Sprintf("stop-%d", turn),
			"assistant": Clip(assistantText, 400, 2200),
		}
		parts := buildContextPartsWithIgnored(stop, nil, events, nil, nil, fmt.Sprintf("## branch-%d", turn), nil)
		prefixes = append(prefixes, parts.CachePrefix)

		if parts.PrefixAnchor == "" {
			t.Fatalf("turn %d: empty PrefixAnchor", turn)
		}
		// 1 style block + <= 16 turn blocks = <= 17 blocks (always inside Anthropic's 20-block lookback).
		if len(parts.CacheBlocks) > ContextMaxTurns+1 {
			t.Fatalf("turn %d: CacheBlocks=%d exceeds %d", turn, len(parts.CacheBlocks), ContextMaxTurns+1)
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
			t.Fatalf("turn %d: CachePrefix should start with <style_samples>, got %q", turn, store.RunePrefix(parts.CachePrefix, 40))
		}
		if strings.Contains(parts.CachePrefix, "今天的新短句") {
			t.Fatalf("turn %d: current-day prompt leaked into frozen <style_samples>", turn)
		}
		// Record both the completed stop and the prediction with prefix_anchor, mirroring live suggest().
		events = append(events, stop, store.Record{
			"kind": "prediction", "ts": ts + 6,
			"sid": "main-sess", "stop_id": fmt.Sprintf("stop-%d", turn),
			"prefix_anchor": parts.PrefixAnchor, "text": "继续",
		})
	}

	// Turns 1..16: 100% strict append-only (0 rebases across 15 consecutive transitions!).
	for i := 1; i < ContextMaxTurns; i++ {
		if !strings.HasPrefix(prefixes[i], prefixes[i-1]+"\n\n<turn>\n") {
			t.Fatalf("turn %d -> %d broke append-only CachePrefix within initial %d-turn runway", i, i+1, ContextMaxTurns)
		}
	}
	// Turn 17 rebases to contextMinTurns (4), then Turns 17..20 are strict append-only again.
	for i := ContextMaxTurns + 1; i < len(prefixes); i++ {
		if !strings.HasPrefix(prefixes[i], prefixes[i-1]+"\n\n<turn>\n") {
			t.Fatalf("turn %d -> %d broke append-only CachePrefix after rebase", i, i+1)
		}
	}

	// Brand-new session on the same local day shares the exact frozen <style_samples> block.
	otherStop := store.Record{"kind": "stop", "ts": float64(day1.Unix() + 5000), "sid": "brand-new", "stop_id": "new-1", "assistant": "ready"}
	otherParts := buildContextPartsWithIgnored(otherStop, nil, events, nil, nil, "", nil)
	styleEnd := strings.Index(prefixes[0], "</style_samples>") + len("</style_samples>")
	if len(otherParts.CacheBlocks) < 1 || otherParts.CacheBlocks[0] != prefixes[0][:styleEnd] {
		t.Fatalf("new session on same local day did not share exact frozen <style_samples> block")
	}

	// Verify a warm late-night session crossing local midnight preserves its frozen <style_samples>
	// instead of invalidating the active KV cache, then picks up the new day's style on cold reset.
	lateNight := time.Date(2026, 12, 11, 23, 55, 0, 0, time.Local)
	afterMidnight := time.Date(2026, 12, 12, 0, 5, 0, 0, time.Local)
	events = append(events, store.Record{
		"kind": "prompt", "ts": float64(lateNight.Unix() - 3600),
		"sid": "other-session", "prompt": "今晚新风格样本",
	})
	events = append(events, store.Record{
		"kind": "prompt", "ts": float64(lateNight.Unix()),
		"sid": "night-owl", "prompt": "熬夜修 bug",
	})
	nightStop1 := store.Record{"kind": "stop", "ts": float64(lateNight.Unix() + 10), "sid": "night-owl", "stop_id": "no-1", "assistant": "修好了"}
	nightParts1 := buildContextPartsWithIgnored(nightStop1, nil, events, nil, nil, "", nil)
	events = append(events, nightStop1, store.Record{
		"kind": "prediction", "ts": float64(lateNight.Unix() + 12), "sid": "night-owl", "stop_id": "no-1",
		"prefix_anchor": nightParts1.PrefixAnchor, "prefix_style_day": nightParts1.StyleDay, "text": "继续",
	})
	events = append(events, store.Record{
		"kind": "prompt", "ts": float64(afterMidnight.Unix()),
		"sid": "night-owl", "prompt": "跑下测试",
	})
	nightStop2 := store.Record{"kind": "stop", "ts": float64(afterMidnight.Unix() + 10), "sid": "night-owl", "stop_id": "no-2", "assistant": "全绿"}
	nightParts2 := buildContextPartsWithIgnored(nightStop2, nil, events, nil, nil, "", nil)
	if !strings.HasPrefix(nightParts2.CachePrefix, nightParts1.CachePrefix+"\n\n<turn>\n") {
		t.Fatalf("warm session crossing midnight broke append-only CachePrefix:\nbefore=%s\nafter=%s", nightParts1.CachePrefix, nightParts2.CachePrefix)
	}
	if strings.Contains(nightParts2.CachePrefix, "今晚新风格样本") {
		t.Fatalf("warm session crossing midnight unexpectedly refreshed <style_samples>")
	}
	// After idling > 2h, the cold reset picks up the new day's frozen <style_samples>.
	nextMorning := afterMidnight.Add(contextColdResetTTL + time.Minute)
	events = append(events, nightStop2, store.Record{
		"kind": "prediction", "ts": float64(afterMidnight.Unix() + 12), "sid": "night-owl", "stop_id": "no-2",
		"prefix_anchor": nightParts2.PrefixAnchor, "prefix_style_day": nightParts2.StyleDay, "text": "继续",
	})
	events = append(events, store.Record{"kind": "prompt", "ts": float64(nextMorning.Unix()), "sid": "night-owl", "prompt": "早安继续"})
	nightStop3 := store.Record{"kind": "stop", "ts": float64(nextMorning.Unix() + 10), "sid": "night-owl", "stop_id": "no-3", "assistant": "好"}
	nightParts3 := buildContextPartsWithIgnored(nightStop3, nil, events, nil, nil, "", nil)
	if !strings.Contains(nightParts3.CachePrefix, "今晚新风格样本") {
		t.Fatalf("cold session on new day did not refresh <style_samples>: %s", nightParts3.CachePrefix)
	}
}

func TestHistoryTurnsIgnoresSkippedStops(t *testing.T) {
	events := []store.Record{
		{"kind": "prompt", "ts": float64(10), "sid": "s1", "prompt": "修一下 bug"},
		{"kind": "stop", "ts": float64(15), "sid": "s1", "stop_id": "st1", "assistant": "已经修好了"},
		{"kind": "prompt", "ts": float64(20), "sid": "s1", "prompt": "跑测试"},
	}
	stop2 := store.Record{"kind": "stop", "ts": float64(25), "sid": "s1", "stop_id": "st2", "assistant": "测试全过"}
	before := buildContextPartsWithIgnored(stop2, nil, events, nil, nil, "", nil)

	// Insert failed/cancelled/error_reply stops after st1 before prompt 2: must not overwrite st1.
	eventsWithSkipped := []store.Record{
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
	eventsWithCont := []store.Record{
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
	stop := store.Record{
		"kind": "stop", "ts": float64(200), "sid": "s1", "stop_id": "st2",
		"assistant": "done",
	}
	events := []store.Record{
		{"kind": "prompt", "ts": float64(1), "sid": "s1", "prompt": Clip(longPrompt, 3000, 1000)},
		{"kind": "stop", "ts": float64(2), "sid": "s1", "stop_id": "st1", "assistant": Clip(longReply, 400, 2200)},
		{"kind": "prompt", "ts": float64(10), "sid": "s1", "prompt": "下一步"},
	}
	messages := []store.Record{
		{"role": "user", "content": longPrompt},
		{"role": "assistant", "content": longReply},
		{"role": "user", "content": "下一步"},
		{"role": "assistant", "content": "done"},
	}
	recallTurns := ProviderTurns(messages, "下一步")
	eventTurns, _ := HistoryTurns(stop, events)
	if len(recallTurns) != len(eventTurns) || recallTurns[0].Prompt != eventTurns[0].Prompt || recallTurns[0].Assistant != eventTurns[0].Assistant {
		t.Fatalf("providerTurns and historyTurns diverged on long/wrapped turn clipping")
	}

	// Verify Recall-only sessions with 36 turns (hitting maxRecallMessages=64 cap) stay append-only
	// across the pinned runway with only 2 rebases total.
	var recallMsgs []store.Record
	var prevPrefix string
	var pin PrefixPin
	pinned := 0
	for turn := 1; turn <= 36; turn++ {
		recallMsgs = append(recallMsgs,
			store.Record{"role": "user", "content": fmt.Sprintf("recall-u-%d", turn)},
			store.Record{"role": "assistant", "content": fmt.Sprintf("recall-a-%d", turn)},
		)
		bounded := recallMsgs[max(0, len(recallMsgs)-maxRecallMessages):]
		ts := float64(1000 + turn*10)
		st := store.Record{"kind": "stop", "ts": ts, "sid": "rec-only", "stop_id": fmt.Sprintf("r-%d", turn), "assistant": fmt.Sprintf("recall-a-%d", turn)}
		parts := BuildContextPartsWithPin(st, nil, nil, bounded, []string{"继续"}, "", nil, &pin)
		if turn > 1 && parts.PrefixAnchor == pin.Anchor {
			pinned++
			if !strings.HasPrefix(parts.CachePrefix, prevPrefix+"\n\n<turn>\n") {
				t.Fatalf("Recall-only turn %d -> %d broke append-only prefix", turn-1, turn)
			}
		}
		pin = PrefixPin{Anchor: parts.PrefixAnchor, TS: ts}
		prevPrefix = parts.CachePrefix
	}
	if pinned != 33 {
		t.Fatalf("Recall-only 36-turn session preserved prefix %d/35 times (expected 33)", pinned)
	}
}

func TestStableStyleSamplesLocalDayAndFallback(t *testing.T) {
	localMorning := time.Date(2026, 12, 11, 1, 0, 0, 0, time.Local)
	prevEvening := time.Date(2026, 12, 10, 23, 0, 0, 0, time.Local)

	fewEvents := []store.Record{
		{"kind": "prompt", "ts": float64(prevEvening.Unix()), "sid": "a", "prompt": "昨天1"},
		{"kind": "prompt", "ts": float64(prevEvening.Unix() + 10), "sid": "a", "prompt": "昨天2"},
		{"kind": "prompt", "ts": float64(localMorning.Unix() - 10), "sid": "b", "prompt": "今天新短句"},
	}
	fallback := stableStyleSamples(fewEvents, nil, nil, float64(localMorning.Unix()))
	if !slices.Contains(fallback, "今天新短句") {
		t.Fatalf("expected warm-up fallback to include current-day prompt when <5 pre-day samples exist, got %v", fallback)
	}

	seed := []string{"种子1", "种子2", "种子3"}
	frozen := stableStyleSamples(fewEvents, seed, nil, float64(localMorning.Unix()))
	if slices.Contains(frozen, "今天新短句") {
		t.Fatalf("current-day prompt leaked into frozen style samples: %v", frozen)
	}
	if !slices.Contains(frozen, "昨天1") || !slices.Contains(frozen, "种子1") {
		t.Fatalf("expected pre-day + seed samples in frozen set, got %v", frozen)
	}
}

func TestContextCacheTurn1ToTurn2AnchorStabilityWithTranscript(t *testing.T) {
	// Place Turn 1 right before local midnight and Turn 2 right after local midnight so
	// preserving StyleDay proves keptPin == true in addition to identical PrefixAnchor.
	beforeMidnight := time.Date(2026, 12, 11, 23, 55, 0, 0, time.Local)
	afterMidnight := time.Date(2026, 12, 12, 0, 5, 0, 0, time.Local)

	var events []store.Record
	for i := 0; i < 6; i++ {
		events = append(events, store.Record{
			"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86400 + int64(i*10)),
			"sid": "prior", "prompt": fmt.Sprintf("旧短句%d", i+1),
		})
	}
	events = append(events, store.Record{
		"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 3600),
		"sid": "other", "prompt": "当天新短句",
	})

	// Fresh session Turn 1: 1 local prompt AND a 1-turn transcript matching Turn 1.
	events = append(events, store.Record{
		"kind": "prompt", "ts": float64(beforeMidnight.Unix()),
		"sid": "fresh-sess", "prompt": "帮我看下这个报错",
	})
	stop1 := store.Record{
		"kind": "stop", "ts": float64(beforeMidnight.Unix() + 10),
		"sid": "fresh-sess", "stop_id": "st-1", "assistant": "定位到原因了，要我修吗？",
	}
	parts1 := buildContextPartsWithIgnored(stop1, []string{"帮我看下这个报错"}, events, nil, nil, "", nil)
	if parts1.PrefixAnchor == "" {
		t.Fatal("Turn 1 produced empty PrefixAnchor")
	}
	events = append(events, stop1, store.Record{
		"kind": "prediction", "ts": float64(beforeMidnight.Unix() + 12),
		"sid": "fresh-sess", "stop_id": "st-1",
		"prefix_anchor": parts1.PrefixAnchor, "prefix_style_day": parts1.StyleDay, "text": "修吧",
	})

	// Turn 2: 2 local prompts, no transcript (or 2-turn transcript).
	events = append(events, store.Record{
		"kind": "prompt", "ts": float64(afterMidnight.Unix()),
		"sid": "fresh-sess", "prompt": "修吧",
	})
	stop2 := store.Record{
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
	resEvents := []store.Record{
		{"kind": "prompt", "ts": float64(beforeMidnight.Unix()), "sid": "resumed-sess", "prompt": "继续修"},
	}
	resStop := store.Record{
		"kind": "stop", "ts": float64(beforeMidnight.Unix() + 10),
		"sid": "resumed-sess", "stop_id": "res-1", "assistant": "修好了。",
	}
	resTranscript := []string{"历史问题一", "历史问题二", "继续修"}
	resParts := buildContextPartsWithIgnored(resStop, resTranscript, resEvents, nil, nil, "", nil)
	for _, want := range []string{"历史问题二", "继续修", "修好了。"} {
		if !strings.Contains(resParts.CachePrefix, want) {
			t.Fatalf("resumed session context missing %q:\n%s", want, resParts.CachePrefix)
		}
	}
	if strings.Contains(resParts.CachePrefix, "历史问题一") {
		t.Fatalf("cold resumed session exceeded ContextMinTurns=%d:\n%s", ContextMinTurns, resParts.CachePrefix)
	}
	// Directly verify mergeTranscriptTurns preserves local p:<ts> IDs on the matching tail
	// (and keeps current turn when a lagged transcript omits it).
	localTurns, _ := HistoryTurns(resStop, resEvents)
	merged := mergeTranscriptTurns(localTurns, resTranscript)
	if len(merged) != 3 || merged[2].id == "" || merged[2].id != localTurns[0].id {
		t.Fatalf("mergeTranscriptTurns did not preserve tail ID: got %+v, want tail id %q", merged, localTurns[0].id)
	}
	laggedMerged := mergeTranscriptTurns(localTurns, []string{"历史问题一", "历史问题二"})
	if len(laggedMerged) != 3 || laggedMerged[2].Prompt != "继续修" || laggedMerged[2].id != localTurns[0].id {
		t.Fatalf("mergeTranscriptTurns lagged transcript lost current turn/id: got %+v", laggedMerged)
	}
}

func TestAudit15_DuplicateTurnContentDoesNotHijackPrefixAnchor(t *testing.T) {
	day1 := time.Date(2026, 12, 11, 23, 45, 0, 0, time.Local)
	var events []store.Record
	for i := 0; i < 6; i++ {
		events = append(events, store.Record{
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
		events = append(events, store.Record{"kind": "prompt", "ts": ts, "sid": "dup-sess", "prompt": p})
		stop := store.Record{"kind": "stop", "ts": ts + 5, "sid": "dup-sess", "stop_id": fmt.Sprintf("st-%d", turn), "assistant": aText}
		parts := buildContextPartsWithIgnored(stop, nil, events, nil, nil, "", nil)
		if turn == 17 {
			// Turn 1 has aged out of the 16-turn window; Turn 17 must rebase to contextMinTurns (2),
			// NOT falsely match itself and shrink to 1 turn while carrying day1's stale StyleDay.
			turnBlocks := 0
			var turnOnly strings.Builder
			for _, b := range parts.CacheBlocks {
				if strings.HasPrefix(b, "<turn>\n") {
					turnBlocks++
					turnOnly.WriteString(b)
					turnOnly.WriteByte('\n')
				}
			}
			if turnBlocks != ContextMinTurns {
				t.Fatalf("turn 17 got %d turn blocks, want %d (duplicate content hijacked anchor):\n%s",
					turnBlocks, ContextMinTurns, parts.CachePrefix)
			}
			if !strings.Contains(turnOnly.String(), "第16轮") || strings.Contains(turnOnly.String(), "第14轮") {
				t.Fatalf("turn 17 expected only last %d turns (16..17):\n%s", ContextMinTurns, turnOnly.String())
			}
			if wantDay := localDayStart(ts + 5); parts.StyleDay != wantDay {
				t.Fatalf("turn 17 kept stale StyleDay %.0f, want %.0f", parts.StyleDay, wantDay)
			}
		}
		events = append(events, stop, store.Record{
			"kind": "prediction", "ts": ts + 6, "sid": "dup-sess", "stop_id": fmt.Sprintf("st-%d", turn),
			"prefix_anchor": parts.PrefixAnchor, "prefix_style_day": parts.StyleDay, "text": "继续",
		})
	}

	// Also verify duplicate between Turn 1 and Turn 16 (inside the window!) still rebases to ContextMinTurns on Turn 17.
	var events2 []store.Record
	for turn := 1; turn <= 17; turn++ {
		ts := float64(day1.Unix() + int64(turn*60))
		p := fmt.Sprintf("独特提问%d", turn)
		aText := fmt.Sprintf("独特回复%d", turn)
		if turn == 1 || turn == 16 {
			p = "继续"
			aText = "好了"
		}
		events2 = append(events2, store.Record{"kind": "prompt", "ts": ts, "sid": "dup-16", "prompt": p})
		stop := store.Record{"kind": "stop", "ts": ts + 5, "sid": "dup-16", "stop_id": fmt.Sprintf("d16-%d", turn), "assistant": aText}
		parts := buildContextPartsWithIgnored(stop, nil, events2, nil, nil, "", nil)
		if turn == 17 {
			turnBlocks := 0
			for _, b := range parts.CacheBlocks {
				if strings.HasPrefix(b, "<turn>\n") {
					turnBlocks++
				}
			}
			if turnBlocks != ContextMinTurns {
				t.Fatalf("turn 17 (Turn 1 == Turn 16) got %d turn blocks, want %d:\n%s",
					turnBlocks, ContextMinTurns, parts.CachePrefix)
			}
		}
		events2 = append(events2, stop, store.Record{
			"kind": "prediction", "ts": ts + 6, "sid": "dup-16", "stop_id": fmt.Sprintf("d16-%d", turn),
			"prefix_anchor": parts.PrefixAnchor, "prefix_style_day": parts.StyleDay, "text": "继续",
		})
	}
}

func TestFormatGitStatusCap(t *testing.T) {
	lines := make([]string, 0, 14)
	lines = append(lines, "## main...origin/main")
	for i := 1; i < 14; i++ {
		lines = append(lines, fmt.Sprintf(" M file-%d.go", i))
	}
	got := formatGitStatus(lines)
	parts := strings.Split(got, "\n")
	if len(parts) != gitStateMaxLines+1 {
		t.Fatalf("formatGitStatus returned %d lines, want %d:\n%s", len(parts), gitStateMaxLines+1, got)
	}
	if parts[0] != "## main...origin/main" || parts[len(parts)-1] != "… 4 more" {
		t.Fatalf("unexpected head/tail lines: %q / %q", parts[0], parts[len(parts)-1])
	}

	short := formatGitStatus(lines[:gitStateMaxLines])
	if strings.Contains(short, "more") {
		t.Fatalf("expected no truncation at exact limit %d, got:\n%s", gitStateMaxLines, short)
	}
}
