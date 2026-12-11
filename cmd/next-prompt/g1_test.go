package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

func scratchApp(t *testing.T) app {
	t.Helper()
	dir := t.TempDir()
	a := app{home: dir, data: filepath.Join(dir, "data")}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestConfigPreservesForeignKeys(t *testing.T) {
	a := scratchApp(t)
	if err := os.WriteFile(a.path("config.json"), []byte(`{"judge":["auto/judge"],"lody_launchers":{"claude":"中文"},"lody_claude":true,"future":{"sequence":9007199254740993,"markup":"<标签>"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	before := a.config()
	updates := make(chan error, 2)
	go func() { updates <- a.updateConfig("history", []string{"recall"}) }()
	go func() { updates <- a.updateConfig("model", []string{"magpie:org/model:tag"}) }()
	for i := 0; i < 2; i++ {
		if err := <-updates; err != nil {
			t.Fatal(err)
		}
	}
	after := a.config()
	for key, prior := range before {
		var want, got strings.Builder
		encode := func(w *strings.Builder, raw json.RawMessage) {
			t.Helper()
			var value any
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.UseNumber()
			if err := dec.Decode(&value); err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(w).Encode(value); err != nil {
				t.Fatal(err)
			}
		}
		encode(&want, prior)
		encode(&got, after[key])
		if got.String() != want.String() {
			t.Errorf("config key %s changed: %s != %s", key, got.String(), want.String())
		}
	}
	if !reflect.DeepEqual(configList(after["model"]), []string{"magpie:org/model:tag"}) ||
		!reflect.DeepEqual(historyOrder(after), []string{"recall"}) {
		t.Fatal("concurrent updates did not both persist")
	}
	raw, err := os.ReadFile(a.path("config.json"))
	if err != nil || !strings.Contains(string(raw), "<标签>") {
		t.Fatalf("config must contain literal UTF-8 and angle brackets: %v", err)
	}
}

func TestPredictionFallbackUsageAndTruncation(t *testing.T) {
	requests := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var request struct {
			Model    string
			Thinking struct{ Type string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		requests <- request.Model
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "synthetic-key" ||
			r.Header.Get("Authorization") != "Bearer synthetic-key" {
			t.Error("missing legacy Messages request path or auth headers")
		}
		if request.Model == "unavailable" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if request.Thinking.Type != "disabled" {
			t.Error("fallback request did not disable thinking")
		}
		fmt.Fprint(w, `{"model":"served-model","content":[{"type":"thinking","text":"excluded"}],"stop_reason":"max_tokens",
			"usage":{"input_tokens":30,"output_tokens":1024,"cache_read_input_tokens":17,"cache_creation_input_tokens":13}}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	t.Setenv("NEXT_PROMPT_TOKEN", "synthetic-key")
	const fallback = "org/model:tag:nothink"
	rec := predict(context.Background(), "user", "assistant", []string{"unavailable", fallback}, nil, time.Second, 1)
	if len(requests) != 2 {
		t.Fatalf("got %d requests, want one per model", len(requests))
	}
	if first, second := <-requests, <-requests; first != "unavailable" || second != "org/model:tag" {
		t.Fatalf("request order = %q, %q", first, second)
	}
	wantUsage := llm.Usage{InputTokens: 30, OutputTokens: 1024, CacheReadTokens: 17, CacheCreationTokens: 13}
	prior, ok := rec["fallback_from"].([]string)
	if rec["model"] != "served-model" || rec["model_id"] != fallback || rec["filter"] != "truncated" ||
		rec["truncated"] != true || rec["text"] != "" || rec["usage"] != wantUsage ||
		!ok || len(prior) != 1 || !strings.Contains(prior[0], "HTTP 503") {
		t.Fatalf("unexpected prediction record: %#v", rec)
	}
}

func TestNoModelClearsAndRecords(t *testing.T) {
	t.Setenv("NEXT_PROMPT_MODEL", "")
	t.Setenv("NP_SHADOW_MODEL", "")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "")
	t.Setenv("NP_SHADOW_DAILY_CAP", "")
	a := scratchApp(t)
	cfg := a.config()
	stop, err := a.recordTurnEnd(record{"sid": "no-model", "assistant": "完成了。"}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var delivered record
	if err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryUI, func(message record) (bool, error) {
		delivered = message
		return false, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.events(0)
	if err != nil || len(events) != 2 || events[1]["kind"] != "prediction" ||
		events[1]["filter"] != "no_model" || events[1]["stop_id"] != stop["stop_id"] ||
		!reflect.DeepEqual(delivered, record{"type": "clear", "session": "no-model", "reason": "no_model"}) {
		t.Fatalf("events = %#v, message = %#v, error = %v", events, delivered, err)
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
	stop := record{"sid": "recall", "stop_id": "abc", "ts": float64(10), "assistant": "做完了"}
	events := []record{{"kind": "prompt", "ts": float64(8), "sid": "recall", "prompt": "改ＡＰＩ！"}}
	messages := []record{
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

func TestWaitBoundaries(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"好，等账号恢复了再说", true},
		{"等 HK 那边跑完再告诉我", true},
		{"等 CI 过了就合并 #684", false},
		{"等测试跑完，然后告诉我", false},
		{"let me know when it's done", true},
		{"wait for the build", true},
		{"wait for the tests, then merge", false},
		{"let me know when it's done and open the PR", false},
		{"现在怎么样了", false},
		{"继续", false},
	} {
		if got := isEmptyWait(tc.text); got != tc.want {
			t.Errorf("isEmptyWait(%q) = %t, want %t", tc.text, got, tc.want)
		}
	}
}

func TestSelfActionBoundaries(t *testing.T) {
	for _, text := range []string{"好，我去 T3 试一下", "我去看看灰字有没有显示", "好，我再点一次试试", "我试一下", "剩下的三项我来测一下", "好，我去断电重启一下", "行，等 codex 改完我试一下这条测试配置", "ok, I'll test it"} {
		if !isSelfAction(text) || filterReason(text, "") == "" {
			t.Errorf("%q should be filtered as the user's own next step, got %q", text, filterReason(text, ""))
		}
	}
	for _, text := range []string{"你帮我测一下", "你可以用 auv 帮我测一下 t3 code 里的表现？", "G4 做完把切换清单发我看", "12 月 3 日提醒我再看一下 review 进展", "我看过了，灰字正常", "Raycast 快捷键我试了，还能用", "先给 llama.cpp 起草一个 issue，我看看再发", "那这个 bug 对我 Mac 上跑 TensorFold 有影响吗", "嗯，那应该是我不小心点的", "哦，这个确实是我点的重启", "可以，开始吧", "继续", "下一步呢"} {
		if isSelfAction(text) {
			t.Errorf("isSelfAction(%q) = true, want false", text)
		}
	}
	if got := filterReason("好，我去 T3 试一下", "还剩 T3 按 Tab，要你在界面上试一下。"); got != "self_action" {
		t.Errorf("reason = %q, want self_action", got)
	}
	if got := filterReason("我自己测一下", "你自己测，还是我来测？"); got != "" {
		t.Errorf("an answer to the agent's question was filtered as %q", got)
	}
}
