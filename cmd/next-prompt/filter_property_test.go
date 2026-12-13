package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The intent filters drop predictions that only restate a wait or the user's
// own next step. Their exemptions are properties, not examples.

// Property: when the agent ended on a question, the answer is never dropped as
// an empty wait or as the user's own next step, whatever the text is.
// Both filters promise this exemption; it guards against them overreaching.
func FuzzIntentFiltersRespectAgentQuestion(f *testing.F) {
	for _, s := range []string{"等结果出来再说", "跑完告诉我结果", "好，我去 T3 试一下", "我自己测一下", "我试一下", "ok, I'll test it", "继续"} {
		f.Add(s, "要我先跑一遍，还是你自己测？")
		f.Add(s, "Should I run it now?")
	}
	f.Fuzz(func(t *testing.T, text, assistant string) {
		if !agentAsks(assistant) {
			assistant += "\n要不要我继续？"
		}
		if got := filterReason(text, assistant); got == "empty_wait" || got == "self_action" {
			t.Fatalf("filterReason(%q) = %q although the agent asked: %q", text, got, assistant)
		}
	})
}

// Property: a request to the agent or a question is never the user's own next step.
func FuzzSelfActionKeepsRequestsAndQuestions(f *testing.F) {
	for _, s := range []string{"我去 T3 试一下", "好，我再点一次试试", "我来测一下", "我先看看"} {
		for _, which := range []uint8{0, 3, 8, 9, 10} { // request prefixes, then 吗, 呢, 的
			f.Add(s, which)
		}
	}
	keep := []string{"帮我", "给我", "发我", "提醒我", "告诉我", "叫我", "请", "你"}
	f.Fuzz(func(t *testing.T, text string, which uint8) {
		var variant string
		switch i := int(which) % (len(keep) + 3); {
		case i < len(keep):
			variant = keep[i] + text
		case i == len(keep):
			variant = text + "吗"
		case i == len(keep)+1:
			variant = text + "呢"
		default:
			variant = text + "的"
		}
		if isSelfAction(variant) {
			t.Fatalf("isSelfAction(%q) = true; requests and questions must stay", variant)
		}
	})
}

// Property: filterReason is total and lands in its closed set of reasons.
func FuzzFilterReasonClosedSet(f *testing.F) {
	f.Add("继续", "")
	f.Add("(none)", "done")
	f.Add("**bold**", "")
	f.Add(strings.Repeat("长", 120), "")
	f.Add(" 我去试试", "？")
	f.Add("#714 装到 o6n 和 HK 吧", "")
	f.Add("# Heading", "")
	f.Add("我已经重新登录过了，还是连不上", "")
	f.Add("我已完成修改", "")
	f.Add("A", "选 A 还是 B？")
	reasons := map[string]bool{"": true, "empty": true, "none": true, "meta": true, "formatting": true, "label": true,
		"error_text": true, "too_long": true, "too_few_words": true, "multi_sentence": true, "question": true,
		"evaluative": true, "agent_voice": true, "empty_wait": true, "self_action": true}
	f.Fuzz(func(t *testing.T, text, assistant string) {
		got := filterReason(text, assistant)
		if !reasons[got] {
			t.Fatalf("filterReason(%q, %q) = %q, outside the known reasons", text, assistant, got)
		}
		if again := filterReason(text, assistant); again != got {
			t.Fatalf("filterReason is not deterministic: %q then %q", got, again)
		}
	})
}

// Property over the user's real history. self_action must never drop a short
// message the user typed (0 of 390 when it was added). empty_wait
// drops the user's rare one-off waits ("等结果出来再说") by design, so it gets a
// budget instead: a rule change that starts eating ordinary replies goes red.
// The log is private, so it is read from NEXT_PROMPT_CORPUS (an events.jsonl);
// without it the test is skipped.
func TestIntentFiltersNeverDropTypedMessages(t *testing.T) {
	path := os.Getenv("NEXT_PROMPT_CORPUS")
	if path == "" {
		t.Skip("set NEXT_PROMPT_CORPUS to an events.jsonl to check typed history")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lastReply := map[string]string{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	checked, waits := 0, 0
	for scanner.Scan() {
		var e record
		if json.Unmarshal(scanner.Bytes(), &e) != nil {
			continue
		}
		sid := str(e["sid"])
		switch e["kind"] {
		case "stop":
			if reply := str(e["assistant"]); reply != "" {
				lastReply[sid] = reply
			}
		case "prompt":
			raw := str(e["prompt"])
			if promptClass(raw) != "short" {
				continue
			}
			text := cleanPrompt(raw)
			checked++
			switch filterReason(text, lastReply[sid]) {
			case "self_action":
				t.Errorf("typed message dropped as self_action: %q (after %q)", text, runePrefix(lastReply[sid], 80))
			case "empty_wait":
				waits++
				t.Logf("typed wait dropped as empty_wait: %q", text)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("checked %d typed short messages, %d dropped as empty_wait", checked, waits)
	if waits*100 > checked*2 {
		t.Errorf("empty_wait dropped %d of %d typed messages, over the 2%% budget", waits, checked)
	}
}

func TestQuestionFilterAllowsTentativeGuessesAndSoftDirectives(t *testing.T) {
	allow := []string{
		"①我猜3倍，②能到70%？",
		"① 3倍，② 应该不会超过 70%？",
		"①我猜3倍，②能到70%吧？",
		"我猜是显存带宽，还有调度开销？",
		"应该不是带宽卡住了？",
		"选 1，先开 nix-ld？",
		"要不直接提 PR？",
		"顺手做了，然后走 confer 四席会审校验一下？",
		"跑一次 e2e 流程确认一下？",
		"记住尽量减少侵入，开做？",
		"I guess ~3x faster and around 60%?",
		"Maybe option 1?",
		"1) ~3x, 2) ~70%?",
		"~3x and ~70%?",
	}
	for _, s := range allow {
		if got := filterReason(s, ""); got != "" {
			t.Errorf("filterReason(%q) = %q, want allowed (\"\")", s, got)
		}
	}

	block := []string{
		"要继续吗？",
		"要继续？",
		"需要现在提交？",
		"README 已经改好了，要我顺便提交吗？",
		"README 已经改好了，现在提交？",
		"文档更新完了，可以提交了？",
		"还有别的？",
		"还要改别的？",
		"测试跑完了吗？",
		"测试跑完了没？",
		"这样改可以不？",
		"那咋办？",
		"好的，下一步干啥？",
		"融合版比朴素版快几倍？",
		"能用到显卡峰值带宽的百分之几？",
		"是先按顺序改这三项，还是先截图？",
		"那到底包不包含图像和视频生成？",
		"是这样对吧？",
		"Should I commit this?",
		"Want me to run the tests?",
		"Ready to merge?",
		"Continue now?",
		"What about Windows?",
		"I guess so, right?",
	}
	for _, s := range block {
		if got := filterReason(s, ""); got != "question" {
			t.Errorf("filterReason(%q) = %q, want \"question\"", s, got)
		}
	}
	if !isFilteredQuestion("Continue?", 0) {
		t.Errorf("isFilteredQuestion(\"Continue?\", 0) = false, want true")
	}
}
