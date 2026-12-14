package engine

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
)

func TestCollectStyleSamplesHygiene(t *testing.T) {
	events := []store.Record{
		{"kind": "prompt", "ts": float64(1), "sid": "s1", "prompt": "提交吧"},
		{"kind": "prompt", "ts": float64(2), "sid": "s1", "prompt": "第一行\n第二行"},
		{"kind": "prompt", "ts": float64(3), "sid": "s1", "prompt": "line1\r\nline2"},
		{"kind": "prompt", "ts": float64(4), "sid": "s1", "prompt": "Caveat: local command output"},
		{"kind": "prompt", "ts": float64(5), "sid": "s1", "prompt": "谢谢"},
		{"kind": "prompt", "ts": float64(6), "sid": "s1", "prompt": "looks good"},
		{"kind": "prompt", "ts": float64(7), "sid": "s1", "prompt": "that’s all"},
		{"kind": "prompt", "ts": float64(8), "sid": "s1", "prompt": "我先试试"},
		{"kind": "prompt", "ts": float64(9), "sid": "s1", "prompt": "ok, I’ll test it"},
		{"kind": "prompt", "ts": float64(10), "sid": "s1", "prompt": "继续跑测试"},
	}
	seed := []string{
		"跑一下单测",
		"multi\nline seed",
		"Caveat: from seed",
		"thanks",
		"我去试一下",
	}

	got := collectStyleSamples(events, seed, nil, 0, false)
	want := []string{"继续跑测试", "提交吧", "跑一下单测"}
	if len(got) != len(want) {
		t.Fatalf("collectStyleSamples = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("collectStyleSamples[%d] = %q, want %q (full: %#v)", i, got[i], want[i], got)
		}
	}
}

func TestSameTurnPromptCRLFClippedVariants(t *testing.T) {
	// CRLF throughout head, omitted middle, and tail.
	rawCRLF := strings.Repeat("H", 600) + strings.Repeat("M\r\n", 1400) + strings.Repeat("T", 600)
	rawLF := strings.ReplaceAll(rawCRLF, "\r\n", "\n")
	clippedCRLF3000 := Clip(rawCRLF, 3000, 1000)
	clippedCRLF500 := Clip(rawCRLF, 500, 300)

	if !SameTurnPrompt(rawCRLF, clippedCRLF3000) {
		t.Error("sameTurnPrompt(rawCRLF, clip(rawCRLF, 3000, 1000)) = false, want true")
	}
	if !SameTurnPrompt(rawLF, clippedCRLF3000) {
		t.Error("sameTurnPrompt(rawLF, clip(rawCRLF, 3000, 1000)) = false, want true")
	}
	if !SameTurnPrompt(clippedCRLF3000, clippedCRLF500) {
		t.Error("sameTurnPrompt(clip(rawCRLF,3000,1000), clip(rawCRLF,500,300)) = false, want true")
	}

	// CRLF ONLY in the omitted middle (head and tail contain zero CRLF).
	midOnlyCRLF := strings.Repeat("H", 3100) + strings.Repeat("M\r\n", 500) + strings.Repeat("T", 1100)
	midOnlyLF := strings.ReplaceAll(midOnlyCRLF, "\r\n", "\n")
	if !SameTurnPrompt(midOnlyCRLF, Clip(midOnlyCRLF, 3000, 1000)) {
		t.Error("sameTurnPrompt failed when CRLF appears only inside omitted middle (raw vs clipped)")
	}
	if !SameTurnPrompt(midOnlyLF, Clip(midOnlyCRLF, 3000, 1000)) {
		t.Error("sameTurnPrompt failed when CRLF appears only inside omitted middle (LF vs clipped CRLF)")
	}

	// CRLF split right on the 3000-rune head clip boundary (\r at index 2999, \n at index 3000).
	boundaryCRLF := strings.Repeat("A", 2999) + "\r\n" + strings.Repeat("B\r\n", 600) + strings.Repeat("Z", 1000)
	boundaryLF := strings.ReplaceAll(boundaryCRLF, "\r\n", "\n")
	if !SameTurnPrompt(boundaryCRLF, Clip(boundaryCRLF, 3000, 1000)) {
		t.Error("sameTurnPrompt failed on head-boundary split CRLF (raw vs clipped)")
	}
	if !SameTurnPrompt(boundaryLF, Clip(boundaryCRLF, 3000, 1000)) {
		t.Error("sameTurnPrompt failed on head-boundary split CRLF (LF vs clipped)")
	}

	// Distinct prompts with different middle lengths must STILL not match.
	diffLF := strings.Repeat("H", 3100) + strings.Repeat("M\n", 500) + "X" + strings.Repeat("T", 1100)
	if SameTurnPrompt(diffLF, Clip(midOnlyLF, 3000, 1000)) {
		t.Error("sameTurnPrompt falsely matched LF prompt with different length")
	}

	// Single CRLF straddling the retained tail boundary (\r is the last omitted rune, \n is tail[0], nl == 0).
	soleBoundaryCRLF := strings.Repeat("H", 3000) + strings.Repeat("M", 500) + "\r\n" + strings.Repeat("T", 999)
	soleBoundaryLF := strings.ReplaceAll(soleBoundaryCRLF, "\r\n", "\n")
	if !SameTurnPrompt(Clip(soleBoundaryCRLF, 3000, 1000), soleBoundaryLF) {
		t.Error("sameTurnPrompt failed when sole CRLF straddled retained tail boundary (nl == 0, boundaryCR == 1)")
	}
}

func TestHistoryTranscripts(t *testing.T) {
	for _, tc := range []struct{ source, jsonl, final string }{
		{"claude", `{"type":"user","message":{"content":"第一条"}}
{"type":"user","isSidechain":true,"message":{"content":"ignored"}}
{"type":"user","message":{"content":[{"type":"text","text":"ignored"},{"type":"tool_result"}]}}
{"type":"user","message":{"content":[{"type":"text","text":"第二条"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"完成"},{"type":"thinking","text":"ignored"},{"type":"text","text":"可验收"}]}}`, "完成\n可验收"},
		{"agy", `{"type":"USER_INPUT","content":"第一条"}
{"type":"PLANNER_RESPONSE","source":"TOOL","content":"ignored"}
{"type":"USER_INPUT","content":"第二条"}
{"type":"PLANNER_RESPONSE","source":"MODEL","content":"完成"}`, "完成"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript.jsonl")
			if err := os.WriteFile(path, []byte(tc.jsonl), 0600); err != nil {
				t.Fatal(err)
			}
			prompts, final, err := transcriptHistory(path, tc.source)
			if err != nil || final != tc.final || !reflect.DeepEqual(prompts, []string{"第一条", "第二条"}) {
				t.Fatalf("transcript = %v, %q, %v", prompts, final, err)
			}
		})
	}
}

func TestRecallContextNormalizesCurrentTurn(t *testing.T) {
	stop := store.Record{"sid": "recall", "stop_id": "abc", "ts": float64(10), "assistant": "做完了"}
	events := []store.Record{{"kind": "prompt", "ts": float64(8), "sid": "recall", "prompt": "改ＡＰＩ！"}}
	messages := []store.Record{
		{"role": "user", "content": "先看代码"}, {"role": "assistant", "content": "看过了"},
		{"role": "user", "content": "改api"}, {"role": "assistant", "content": "做完了"},
	}
	got := buildContext(stop, nil, events, messages, []string{"好了告诉我", "提交吧"}, "## topic")
	if !strings.Contains(got, "<turn>\nUSER: 先看代码\nAGENT: 看过了\n</turn>") ||
		!strings.Contains(got, "<turn>\nUSER: 改api\nAGENT: 做完了\n</turn>") ||
		strings.Count(got, "USER: ") != 2 ||
		strings.Contains(got, "好了告诉我") || !strings.Contains(got, "\n提交吧\n") ||
		!strings.Contains(got, "<git_status>\n## topic\n</git_status>") ||
		strings.Index(got, "<style_samples") > strings.Index(got, "<turn>") ||
		strings.LastIndex(got, "</turn>") > strings.Index(got, "<git_status>") {
		t.Fatalf("unexpected Recall context: %s", got)
	}
}

func TestV019SameTurnPromptAndMergeTranscriptTurnsPrecision(t *testing.T) {
	t.Run("symbol_and_long_prefix_collisions_do_not_match", func(t *testing.T) {
		if SameTurnPrompt("Use C", "Use C++") {
			t.Fatal(`sameTurnPrompt("Use C", "Use C++") = true, want false`)
		}
		sharedPrefix := strings.Repeat("deploy service configuration check step ", 2) // 80 chars > 60 runes
		if SameTurnPrompt(sharedPrefix+"alpha", sharedPrefix+"beta") {
			t.Fatal("sameTurnPrompt matched distinct prompts sharing a >60-rune prefix")
		}
		if !SameTurnPrompt("Use C++", "Use C++") {
			t.Fatal("sameTurnPrompt rejected identical symbol-bearing prompts")
		}
		// 1,200-rune prompt (unclipped locally vs 500/300 worker clip).
		medPrompt := strings.Repeat("A", 520) + "MIDDLE_TEXT_DIFFERING_ONLY_BY_CLIP" + strings.Repeat("Z", 350)
		if !SameTurnPrompt(medPrompt, Clip(medPrompt, 500, 300)) {
			t.Fatal("sameTurnPrompt failed to match 1200-rune prompt with startWorker 500/300 clip")
		}
		// >4,020-rune prompt (already 3000/1000-clipped in events.jsonl vs direct 500/300 clip in startWorker).
		hugePrompt := strings.Repeat("H", 600) + strings.Repeat("M", 3800) + strings.Repeat("T", 600) // 5,000 runes
		localClipped := Clip(hugePrompt, 3000, 1000)
		workerClipped := Clip(hugePrompt, 500, 300)
		if !SameTurnPrompt(localClipped, workerClipped) || !SameTurnPrompt(workerClipped, localClipped) {
			t.Fatalf("sameTurnPrompt failed to match >4020-rune local 3000/1000 clip with worker 500/300 clip")
		}
		differentHuge := strings.Repeat("H", 600) + strings.Repeat("M", 3801) + strings.Repeat("T", 600) // 5,001 runes
		if SameTurnPrompt(Clip(differentHuge, 3000, 1000), workerClipped) {
			t.Fatal("sameTurnPrompt falsely matched >4020-rune prompts with different original lengths")
		}
	})

	t.Run("mergeTranscriptTurns_preserves_distinct_symbol_and_long_prompts", func(t *testing.T) {
		local := []contextTurn{{id: "p:100.000000000", Prompt: "Use C++"}}
		merged := mergeTranscriptTurns(local, []string{"Prior setup", "Use C"})
		if len(merged) != 3 {
			t.Fatalf("expected 3 turns (Prior setup, Use C, Use C++), got %d: %+v", len(merged), merged)
		}
		if merged[1].Prompt != "Use C" || merged[2].Prompt != "Use C++" || merged[2].id != "p:100.000000000" {
			t.Fatalf("unexpected merged turns: %+v", merged)
		}
	})

	t.Run("mergeTranscriptTurns_does_not_duplicate_hook_sliding_window_with_repeated_prompt", func(t *testing.T) {
		turns := []contextTurn{
			{id: "p:1", Prompt: "继续", Assistant: "r1"},
			{id: "p:2", Prompt: "修 bug", Assistant: "r2"},
			{id: "p:3", Prompt: "跑测试", Assistant: "r3"},
			{id: "p:4", Prompt: "看 diff", Assistant: "r4"},
			{id: "p:5", Prompt: "继续"},
		}
		sliding := []string{"修 bug", "跑测试", "看 diff", "继续"}
		merged := mergeTranscriptTurns(turns, sliding)
		if len(merged) != len(turns) {
			t.Fatalf("sliding window duplicated turns: got %d (%+v), want %d", len(merged), merged, len(turns))
		}
	})

	t.Run("resumed_prior_kept_pinned_across_midnight_even_with_repeated_prompt", func(t *testing.T) {
		beforeMidnight := time.Date(2026, 12, 11, 23, 55, 0, 0, time.Local)
		afterMidnight := time.Date(2026, 12, 12, 0, 5, 0, 0, time.Local)
		events := []store.Record{
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86400), "sid": "prior", "prompt": "短句一"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86390), "sid": "prior", "prompt": "短句二"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86380), "sid": "prior", "prompt": "短句三"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86370), "sid": "prior", "prompt": "短句四"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 86360), "sid": "prior", "prompt": "短句五"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix() - 3600), "sid": "other", "prompt": "今天新短句"},
			{"kind": "prompt", "ts": float64(beforeMidnight.Unix()), "sid": "res", "prompt": "继续"},
		}
		prior := []string{"继续"}
		stop1 := store.Record{"kind": "stop", "ts": float64(beforeMidnight.Unix() + 10), "sid": "res", "stop_id": "st-1", "assistant": "好了"}
		p1 := buildContextPartsWithPrior(stop1, prior, events, nil, nil, "", nil)
		events = append(events, stop1, store.Record{
			"kind": "prediction", "ts": float64(beforeMidnight.Unix() + 12), "sid": "res", "stop_id": "st-1",
			"prefix_anchor": p1.PrefixAnchor, "prefix_style_day": p1.StyleDay, "text": "继续",
		})
		events = append(events, store.Record{"kind": "prompt", "ts": float64(afterMidnight.Unix()), "sid": "res", "prompt": "继续"})
		stop2 := store.Record{"kind": "stop", "ts": float64(afterMidnight.Unix() + 10), "sid": "res", "stop_id": "st-2", "assistant": "都通过了"}
		p2 := buildContextPartsWithPrior(stop2, prior, events, nil, nil, "", nil)

		if p2.PrefixAnchor != p1.PrefixAnchor {
			t.Fatalf("resumed repeated-prompt Turn 1->2 changed PrefixAnchor: %q -> %q", p1.PrefixAnchor, p2.PrefixAnchor)
		}
		if p2.StyleDay != p1.StyleDay {
			t.Fatalf("resumed repeated-prompt Turn 1->2 dropped warm pin across midnight: StyleDay %.0f -> %.0f", p1.StyleDay, p2.StyleDay)
		}
		if !strings.HasPrefix(p2.CachePrefix, p1.CachePrefix+"\n\n<turn>\n") {
			t.Fatalf("resumed repeated-prompt Turn 1->2 broke append-only CachePrefix:\np1=%s\np2=%s", p1.CachePrefix, p2.CachePrefix)
		}
	})
}
