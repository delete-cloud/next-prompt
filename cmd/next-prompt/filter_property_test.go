package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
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

func TestPredictTruncatedUnclosedNextTag(t *testing.T) {
	clearModelEnv(t)
	for _, tc := range []struct {
		name       string
		bodyText   string
		stopReason string
		wantFilter any
		wantText   string
	}{
		{
			name:       "unclosed_next_truncated_is_marked_truncated",
			bodyText:   "<next>run the integration tests and",
			stopReason: "max_tokens",
			wantFilter: "truncated",
			wantText:   "run the integration tests and",
		},
		{
			name:       "bare_truncated_without_next_tag_is_marked_truncated",
			bodyText:   "run the integration tests and",
			stopReason: "max_tokens",
			wantFilter: "truncated",
			wantText:   "run the integration tests and",
		},
		{
			name:       "empty_truncated_is_marked_truncated",
			bodyText:   "",
			stopReason: "max_tokens",
			wantFilter: "truncated",
			wantText:   "",
		},
		{
			name:       "closed_next_tag_truncated_after_close_passes",
			bodyText:   "<next>run the integration tests</next> extra reasoning cut off",
			stopReason: "max_tokens",
			wantFilter: nil,
			wantText:   "run the integration tests",
		},
		{
			name:       "unclosed_next_not_truncated_still_passes",
			bodyText:   "<next>run the integration tests",
			stopReason: "end_turn",
			wantFilter: nil,
			wantText:   "run the integration tests",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"model":"stub","content":[{"type":"text","text":%q}],"stop_reason":%q}`, tc.bodyText, tc.stopReason)
			}))
			defer srv.Close()
			t.Setenv("NEXT_PROMPT_BASE_URL", srv.URL)
			t.Setenv("NEXT_PROMPT_TOKEN", "fixture")

			rec := predict(context.Background(), "USER: fix tests", "Tests updated.", []string{"stub"}, configuration{}, 5*time.Second, 1)
			if rec["filter"] != tc.wantFilter {
				t.Errorf("filter = %#v, want %#v (rec=%+v)", rec["filter"], tc.wantFilter, rec)
			}
			if rec["text"] != tc.wantText {
				t.Errorf("text = %#v, want %q", rec["text"], tc.wantText)
			}
		})
	}
}

func TestHasMultipleSentencesCLIAndCodingPrompts(t *testing.T) {
	single := []string{
		"go test ./... -race",
		"cd .. && npm test",
		"git add . && git commit",
		"check e.g. main.go",
		"check i.e. filter.go",
		"compare a vs. b",
		"update docs, tests, etc. too",
		"1. go ahead",
		"A. go ahead",
		"cp ./src/. ./dst",
		"git diff main... && git status",
	}
	for _, s := range single {
		if hasMultipleSentences(s) {
			t.Errorf("hasMultipleSentences(%q) = true, want false", s)
		}
		if got := filterReason(s, ""); got == "multi_sentence" {
			t.Errorf("filterReason(%q) = multi_sentence, want allowed", s)
		}
	}

	multi := []string{
		"Fix bug. Push it",
		"Fix main.go. Run tests",
		"Ok. Ship it",
		"Done! Push it",
		"Really? Check logs",
		"修好了。继续",
		"修完了！提交吧",
		"1. first sentence. Second sentence",
	}
	for _, s := range multi {
		if !hasMultipleSentences(s) {
			t.Errorf("hasMultipleSentences(%q) = false, want true", s)
		}
	}
}

func TestCleanModelTextMatchingQuotePairs(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"<next>`npm` 改成 `pnpm`</next>", "`npm` 改成 `pnpm`"},
		{`<next>"a" -> "b"</next>`, `"a" -> "b"`},
		{"<next>「A」改成「B」</next>", "「A」改成「B」"},
		{`<next>'foo"</next>`, `'foo"`},
		{`<next>"run tests"</next>`, "run tests"},
		{"<next>`go test ./...`</next>", "go test ./..."},
		{"<next>「继续」</next>", "继续"},
		{"<next>“提交吧”</next>", "提交吧"},
		{"<next>‘go ahead’</next>", "go ahead"},
		{`<next>'go ahead'</next>`, "go ahead"},
		{`<next>"</next>`, `"`},
	} {
		if got := cleanModelText(tc.in); got != tc.want {
			t.Errorf("cleanModelText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestOptionReplyAndBoldOptionList(t *testing.T) {
	for _, tc := range []struct {
		text      string
		assistant string
		want      string
	}{
		{"①", "你想先做哪个？\n① 修 bug\n② 加测试", ""},
		{"②", "选 ① 还是 ②？", ""},
		{"(1)", "Which option?\n(1) Keep old\n(2) Switch", ""},
		{"A", "What next?\n- **A.** Direct fix\n- **B.** Add flag", ""},
		{"(A)", "What next?\n- **A.** Direct fix\n- **B.** Add flag", ""},
		{"1", "下一步怎么做？\n**1.** 直接提交\n**2.** 先跑测试", ""},
		{"A", "What next?\n- **A**: Fast path\n- **B**: Safe path", ""},
		{"①", "已经完成了。", "too_few_words"},
		{"(1)", "Already done.", "meta"},
		{"(A)", "Tests passed.", "meta"},
	} {
		if got := filterReason(tc.text, tc.assistant); got != tc.want {
			t.Errorf("filterReason(%q, %q) = %q, want %q", tc.text, tc.assistant, got, tc.want)
		}
	}
}

func TestAgentAsksURLAndOrAndTrailingWindow(t *testing.T) {
	notAsking := []string{
		"I'll notify when CI passes or fails.",
		"No errors or warnings found.",
		"See https://github.com/org/repo/actions/runs/1?w=1 for details.",
		"Build passed at https://ci.example.com/job?id=42&view=log",
	}
	for _, a := range notAsking {
		if agentAsks(a) {
			t.Errorf("agentAsks(%q) = true, want false", a)
		}
	}
	if got := filterReason("等 CI 过了再说", "I'll notify when CI passes or fails."); got != "empty_wait" {
		t.Errorf("filterReason empty_wait after declarative 'or' = %q, want empty_wait", got)
	}
	if got := filterReason("我去看看日志", "See https://github.com/org/repo/actions/runs/1?w=1 for details."); got != "self_action" {
		t.Errorf("filterReason self_action after URL with '?' = %q, want self_action", got)
	}

	asking := []string{
		"Which option should I take?\n- Option 1: quick fix\n- Option 2: full refactor",
		"你想让我跑还是你自己试？\n- 我来跑：自动运行全套测试\n- 你自己试：在界面点一下确认",
		"Should we merge this now",
		"Would you like me to commit or wait",
		"Check https://example.com/?a=1 — should I push?",
	}
	for _, a := range asking {
		if !agentAsks(a) {
			t.Errorf("agentAsks(%q) = false, want true", a)
		}
	}
	if got := filterReason("我自己去试一下", "你想让我跑还是你自己试？\n- 我来跑\n- 你自己试"); got != "" {
		t.Errorf("self-action answering question above bullet list got %q, want allowed", got)
	}
}

func TestApostropheAndUncontractedAgentVoice(t *testing.T) {
	for _, s := range []string{
		"I’ll check the logs",
		"I’ve updated the file",
		"I’m ready to push",
		"Here’s the diff",
		"That’s fixed now",
		"I will fix the test",
		"I have updated the config",
		"I am checking now",
	} {
		if got := filterReason(s, ""); got != "agent_voice" {
			t.Errorf("filterReason(%q) = %q, want agent_voice", s, got)
		}
	}
	if got := filterReason("that’s all", ""); got != "evaluative" {
		t.Errorf("filterReason(that’s all) = %q, want evaluative", got)
	}
	if !isSelfAction("ok, I’ll test it") {
		t.Error("isSelfAction(curly apostrophe) = false, want true")
	}
	for _, s := range []string{"I’ll wait for CI", "let’s wait for the build", "we’ll just wait"} {
		if !isEmptyWait(s) {
			t.Errorf("isEmptyWait(%q) = false, want true", s)
		}
	}
}

func TestClipTailZero(t *testing.T) {
	input := strings.Repeat("a", 100)
	got := clip(input, 10, 0)
	want := "aaaaaaaaaa\n…[+90 chars]…\n"
	if got != want {
		t.Errorf("clip(100*'a', 10, 0) = %q, want %q", got, want)
	}
}
