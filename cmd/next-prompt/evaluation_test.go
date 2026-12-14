package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

func TestReportPythonSequenceMatcher(t *testing.T) {
	// Expected values from difflib.SequenceMatcher(None, a, b).ratio().
	for _, tc := range []struct {
		name, a, b string
		want       float64
	}{
		{"empty", "", "", 1},
		{"leftmost match", "tide", "diet", 0.25},
		{"asymmetric", "diet", "tide", 0.5},
		{"autojunk removed", "x" + strings.Repeat("b", 210), "y" + strings.Repeat("b", 210), 0},
		{"autojunk extends match", strings.Repeat("b", 210) + "x", strings.Repeat("b", 210) + "y", 420.0 / 422},
		{"runes", "漢字漢🙂", "🙂漢字漢", 0.75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sequenceRatio([]rune(tc.a), []rune(tc.b)); got != tc.want {
				t.Fatalf("ratio %v, want %v", got, tc.want)
			}
		})
	}
	if got := reportMatch("Ｆｏｏ！ ① İ ΟΣ", "foo1i\u0307ος"); got != "exact" {
		t.Fatalf("NFKC/casing match = %s", got)
	}
	if got := reportRepr("x\u200by\u00a0z"); got != "'x\\u200by\\xa0z'" {
		t.Fatalf("repr = %q", got)
	}
}

func TestComparisonStatsIncludeMissingTextsAndLiveUsage(t *testing.T) {
	row := reportStats{}
	row.tally(record{"text": nil, "ms": int64(300), "usage": llm.Usage{OutputTokens: 10}}, "yes", "", false, 0, true)
	row.tally(record{"text": "yes", "ms": float64(100), "usage": record{"output_tokens": float64(20)}}, "yes", "", false, 0, true)
	if row.shown != 1 || row.exact != 1 || reportMedian(row.ms) != 300 || reportMean(row.output) != 15 {
		t.Fatalf("comparison stats = %+v", row)
	}
}

func TestJudgeConcurrentCacheAndLegacyKey(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		err := json.NewDecoder(r.Body).Decode(&request)
		if r.URL.Path != "/v1/chat/completions" || err != nil || request.Model != "auto/gpt-6-luna" ||
			len(request.Messages) != 2 || !strings.Contains(request.Messages[1].Content, "PREDICTED: native answer\nACTUAL: actual") ||
			!strings.Contains(request.Messages[1].Content, "\ninitiator\n") {
			t.Errorf("unexpected judge request: %+v (%v)", request, err)
		}
		fmt.Fprint(w, `{"model":"served","choices":[{"message":{"content":"PARTIAL, final verdict SAME"}}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")
	for _, key := range []string{"NEXT_PROMPT_JUDGE", "NP_SHADOW_JUDGE", "NEXT_PROMPT_MODEL", "NP_SHADOW_MODEL"} {
		t.Setenv(key, "")
	}
	a := app{data: t.TempDir()}
	if err := a.updateConfig("judge", []string{"magpie:auto/gpt-6-luna"}); err != nil {
		t.Fatal(err)
	}
	events := []record{
		{"kind": "prompt", "sid": "session", "prompt": "initiator"},
		{"kind": "stop", "sid": "session", "stop_id": "turn", "assistant": "reply"},
		{"kind": "judge", "jv": 2, "stop_id": "turn", "judge": "auto/gpt-6-luna", "text": "already graded", "verdict": "PARTIAL"},
		{"kind": "judge", "jv": 1, "stop_id": "turn", "judge": "auto/gpt-6-luna", "text": "native answer", "verdict": "DIFFERENT"},
	}
	if err := a.append(events...); err != nil {
		t.Fatal(err)
	}
	past, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	old := judgeID{"turn", "already graded"}
	native := judgeID{"turn", "native answer"}
	items := []judgeItem{{old, "actual"}, {native, "actual"}, {native, "actual"}}
	cfg := a.config()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			judges := make(map[judgeID]string)
			if _, err := a.judgeNew(items, cfg, judges, past); err != nil {
				t.Error(err)
			}
			if judges[old] != "PARTIAL" || judges[native] != "SAME" {
				t.Errorf("judge cache = %v", judges)
			}
		}()
	}
	wg.Wait()
	rawEvents, rows, err := a.eventsWithEval()
	if err != nil {
		t.Fatal(err)
	}
	evalRows, err := a.evalEvents()
	if err != nil {
		t.Fatal(err)
	}
	latest := rows[len(rows)-1]
	if requests.Load() != 1 || len(rawEvents) != len(events) || len(evalRows) != 1 || len(rows) != len(events)+1 ||
		latest["judge_model"] != "served" || latest["judge"] != "magpie:auto/gpt-6-luna" || latest["ctx"] != true {
		t.Fatalf("requests = %d, raw = %d, eval = %d, total = %d, last = %+v",
			requests.Load(), len(rawEvents), len(evalRows), len(rows), latest)
	}
	if got := loadJudges(rows, "openai:auto/gpt-6-luna"); len(got) != 0 {
		t.Fatalf("judge from another provider was reused: %v", got)
	}
}

func TestIgnoreAndSeedMaintenance(t *testing.T) {
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.append(record{"kind": "prompt", "sid": "abc"}, record{"kind": "stop", "sid": "abcd"}); err != nil {
		t.Fatal(err)
	}
	if err := a.ignore([]string{"ab", "abc", "abc", "abcd", "zzz"}, "fixture"); err != nil {
		t.Fatal(err)
	}
	rows, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 || rows[2]["sid"] != "abc" || rows[2]["reason"] != "fixture" || rows[3]["sid"] != "abcd" {
		t.Fatalf("unexpected ignore log: %v", rows)
	}
	dir := filepath.Join(a.home, ".claude", "projects", "fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ name, text string }{
		{"a.jsonl", "改下文档\n改下文档\n查看现状\n等一下\n<artifact\nCaveat: skip"},
		{"b.jsonl", "改下文档\n补一下单测"},
	} {
		file, err := os.Create(filepath.Join(dir, f.name))
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range strings.Split(f.text, "\n") {
			err := json.NewEncoder(file).Encode(record{"type": "user", "message": record{"content": text}})
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.seed(30); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(a.styleSeed(), "|"); got != "改下文档|查看现状|补一下单测" {
		t.Fatalf("seed = %q", got)
	}
}

func TestJudgeVerdictBoundariesFallbackAndStderrWarning(t *testing.T) {
	// 1. Word-boundary matching: "differently"/"partially"/"indifferent"/"impartial" must not match or invert verdict.
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"SAME intent, worded differently", []string{"SAME"}},
		{"DIFFERENT (indifferent / impartial / partially)", []string{"DIFFERENT"}},
		{"PARTIAL, worded differently", []string{"PARTIAL"}},
		{"worded differently and partially, not clear", nil},
	} {
		got := verdictPattern.FindAllString(strings.ToUpper(tc.text), -1)
		if len(got) != len(tc.want) || (len(got) > 0 && got[len(got)-1] != tc.want[len(tc.want)-1]) {
			t.Errorf("verdictPattern(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}

	// 2. unjudgeable includes "stale".
	if !unjudgeable("stale") {
		t.Fatalf("unjudgeable(\"stale\") = false, want true")
	}

	// 3. judgeOne: empty/unparseable primary reply logs error and continues to fallback model.
	var calls []string
	var callsMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		callsMu.Lock()
		calls = append(calls, req.Model)
		callsMu.Unlock()
		switch req.Model {
		case "primary-empty":
			// Reasoning model exhausts tokens with empty content (HTTP 200, unparseable verdict).
			fmt.Fprint(w, `{"model":"primary-empty","choices":[{"message":{"content":"worded differently, no explicit tag"}}]}`)
		case "fallback-ok":
			fmt.Fprint(w, `{"model":"fallback-ok","choices":[{"message":{"content":"SAME intent, worded differently"}}]}`)
		case "always-bad":
			fmt.Fprint(w, `{"model":"always-bad","choices":[{"message":{"content":"no tag here"}}]}`)
		}
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")
	for _, key := range []string{"NEXT_PROMPT_JUDGE", "NP_SHADOW_JUDGE", "NEXT_PROMPT_MODEL", "NP_SHADOW_MODEL"} {
		t.Setenv(key, "")
	}

	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("judge", []string{"magpie:primary-empty", "magpie:fallback-ok"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	judges := make(map[judgeID]string)
	events := []record{
		{"kind": "prompt", "sid": "s1", "prompt": "p1"},
		{"kind": "stop", "sid": "s1", "stop_id": "st1", "assistant": "a1"},
	}
	count, err := a.judgeNew([]judgeItem{{judgeID{"st1", "pred"}, "actual"}}, cfg, judges, events)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || judges[judgeID{"st1", "pred"}] != "SAME" {
		t.Fatalf("fallback judge failed: count=%d judges=%v calls=%v", count, judges, calls)
	}
	if len(calls) != 2 || calls[0] != "primary-empty" || calls[1] != "fallback-ok" {
		t.Fatalf("expected primary then fallback calls, got %v", calls)
	}
	errLog, err := os.ReadFile(a.path("errors.log"))
	if err != nil || !strings.Contains(string(errLog), "judge") {
		t.Fatalf("expected unparseable primary verdict logged to errors.log, got err=%v content=%q", err, string(errLog))
	}

	// 4. judgeNew prints a warning to stderr when len(todo) > count.
	a2 := app{home: t.TempDir(), data: t.TempDir()}
	if err := a2.updateConfig("judge", []string{"magpie:always-bad"}); err != nil {
		t.Fatal(err)
	}
	cfg2, err := a2.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	count2, judgeErr := a2.judgeNew([]judgeItem{{judgeID{"st1", "pred"}, "actual"}}, cfg2, make(map[judgeID]string), events)
	_ = w.Close()
	os.Stderr = origStderr
	var stderrBuf strings.Builder
	buf := make([]byte, 4096)
	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			stderrBuf.Write(buf[:n])
		}
		if readErr != nil {
			break
		}
	}
	_ = r.Close()
	if judgeErr != nil {
		t.Fatal(judgeErr)
	}
	if count2 != 0 || !strings.Contains(stderrBuf.String(), "warning:") {
		t.Fatalf("expected stderr warning when 1 of 1 predictions unjudged: count=%d stderr=%q", count2, stderrBuf.String())
	}
}

func TestJudgeContextsClearsPromptOnStartAndNonContinuationStop(t *testing.T) {
	events := []record{
		{"kind": "prompt", "sid": "s1", "prompt": "turn 1 prompt"},
		{"kind": "stop", "sid": "s1", "stop_id": "st1", "assistant": "turn 1 reply"},
		// Turn 2 has no prompt event (e.g. AGY Stop-only missing lastUserInput): must NOT borrow turn 1 prompt.
		{"kind": "stop", "sid": "s1", "stop_id": "st2", "assistant": "turn 2 reply"},
		// Turn 3 has prompt, then a start event (new turn without prompt): must clear prompt.
		{"kind": "prompt", "sid": "s1", "prompt": "turn 3 prompt"},
		{"kind": "start", "sid": "s1"},
		{"kind": "stop", "sid": "s1", "stop_id": "st3", "assistant": "turn 3 reply"},
		// Turn 4 has prompt, continuation stop (skip:"continuation"), then final stop: must keep prompt for final stop.
		{"kind": "prompt", "sid": "s1", "prompt": "turn 4 prompt"},
		{"kind": "stop", "sid": "s1", "stop_id": "st4-cont", "skip": "continuation", "assistant": "working"},
		{"kind": "stop", "sid": "s1", "stop_id": "st4", "assistant": "turn 4 reply"},
		// Turn 5 has prompt, continuation:true stop, then final stop: must also keep prompt.
		{"kind": "prompt", "sid": "s1", "prompt": "turn 5 prompt"},
		{"kind": "stop", "sid": "s1", "stop_id": "st5-cont", "continuation": true, "assistant": "still working"},
		{"kind": "stop", "sid": "s1", "stop_id": "st5", "assistant": "turn 5 reply"},
		// Turn 6 after turn 5 without prompt: must be empty.
		{"kind": "stop", "sid": "s1", "stop_id": "st6", "assistant": "turn 6 reply"},
	}
	got := judgeContexts(events)
	for stopID, wantUser := range map[string]string{
		"st1": "turn 1 prompt",
		"st2": "",
		"st3": "",
		"st4": "turn 4 prompt",
		"st5": "turn 5 prompt",
		"st6": "",
	} {
		if got[stopID].user != wantUser {
			t.Errorf("judgeContexts[%s].user = %q, want %q", stopID, got[stopID].user, wantUser)
		}
	}
}

func TestReportReverseExposureBiasStaleAndHeadlessJudgeSkip(t *testing.T) {
	clearModelEnv(t)
	var judgedTexts []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) >= 2 {
			mu.Lock()
			judgedTexts = append(judgedTexts, req.Messages[1].Content)
			mu.Unlock()
		}
		fmt.Fprint(w, `{"model":"j","choices":[{"message":{"content":"SAME"}}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("judge", []string{"magpie:j"}); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	headlessHost := record{"host": "lody", "env": record{"CLAUDE_CODE_ENTRYPOINT": "sdk-cli"}}

	events := []record{
		// 1. Reverse exposure bias turn 1: primary shadow, native alt delivered=true.
		{"v": 1, "kind": "stop", "ts": now - 90, "stop_id": "r1", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 89, "stop_id": "r1", "sid": "s1", "source": "claude", "model_id": "magpie:m1", "text": "继续1", "shadow": true},
		{"v": 1, "kind": "prediction_alt", "ts": now - 89, "stop_id": "r1", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "原生1", "delivered": true},
		{"v": 1, "kind": "prompt", "ts": now - 88, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "原生1"},

		// 2. Reverse exposure bias turn 2: primary shadow, native alt delivered=true.
		{"v": 1, "kind": "stop", "ts": now - 80, "stop_id": "r2", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 79, "stop_id": "r2", "sid": "s1", "source": "claude", "model_id": "magpie:m1", "text": "继续2", "shadow": true},
		{"v": 1, "kind": "prediction_alt", "ts": now - 79, "stop_id": "r2", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "原生2", "delivered": true},
		{"v": 1, "kind": "prompt", "ts": now - 78, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "原生2"},

		// 3. Same model pair, neither delivered (true shadow).
		{"v": 1, "kind": "stop", "ts": now - 70, "stop_id": "r3", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 69, "stop_id": "r3", "sid": "s1", "source": "claude", "model_id": "magpie:m1", "text": "继续3", "shadow": true},
		{"v": 1, "kind": "prediction_alt", "ts": now - 69, "stop_id": "r3", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "原生3", "delivered": false},
		{"v": 1, "kind": "prompt", "ts": now - 68, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "继续3"},

		// 4. Stale predictions (both filter="stale" and legacy stale=true without filter): must NOT be judged.
		{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "r4", "sid": "s2", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 59, "stop_id": "r4", "sid": "s2", "source": "claude", "model_id": "magpie:m1", "text": "STALE_FILTER_TEXT", "filter": "stale"},
		{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "s2", "source": "claude", "host": lodyHost, "prompt": "继续"},

		{"v": 1, "kind": "stop", "ts": now - 50, "stop_id": "r5", "sid": "s2", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 49, "stop_id": "r5", "sid": "s2", "source": "claude", "model_id": "magpie:m1", "text": "STALE_FLAG_TEXT", "stale": true},
		{"v": 1, "kind": "prompt", "ts": now - 48, "sid": "s2", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 5. Headless turn (sdk-cli): must NOT be judged when all=false.
		{"v": 1, "kind": "stop", "ts": now - 40, "stop_id": "r6", "sid": "s3", "source": "claude", "host": headlessHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 39, "stop_id": "r6", "sid": "s3", "source": "claude", "model_id": "magpie:m1", "text": "HEADLESS_TEXT", "delivered": true},
		{"v": 1, "kind": "prompt", "ts": now - 38, "sid": "s3", "source": "claude", "host": headlessHost, "prompt": "继续"},
	}
	if err := a.append(events...); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error {
		return a.report(1, 0, false, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Check reverse exposure-bias annotation.
	if !strings.Contains(out, "alt_exposed=2, shadow=1") || !strings.Contains(out, "exposure bias favors "+nativeClaudeModel) {
		t.Fatalf("report missing reverse exposure-bias annotation:\n%s", out)
	}
	// Check stale and headless predictions were NOT sent to judge.
	joined := strings.Join(judgedTexts, "\n")
	for _, forbidden := range []string{"STALE_FILTER_TEXT", "STALE_FLAG_TEXT", "HEADLESS_TEXT"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("report --judge unexpectedly judged %s", forbidden)
		}
	}

	// Corrupt config.json fails loudly in report without writing errors.log.
	bad := app{home: t.TempDir(), data: t.TempDir()}
	if err := os.WriteFile(bad.path("config.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := bad.report(7, 0, false, false); err == nil {
		t.Fatalf("report should fail loudly on corrupt config.json")
	}
	if exists(bad.path("errors.log")) {
		t.Fatalf("report must not write errors.log on corrupt config.json")
	}
}

func TestReportHandedShadowTakenAndNoneRate(t *testing.T) {
	isolateAmbientEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	paseoHost := record{"host": "paseo", "chain": []any{"codex", "paseo"}}

	events := []record{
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
	if err := a.append(events...); err != nil {
		t.Fatal(err)
	}

	reportOut, err := captureStdout(t, func() error { return a.report(1, 10, false, false) })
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

	statusOut, err := captureStdout(t, func() error { return a.status() })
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

func TestReplayScopeShadowSinceAndUtilityMetrics(t *testing.T) {
	clearModelEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		text := string(raw)
		if strings.Contains(text, "PREDICTED:") {
			if strings.Contains(text, "PREDICTED: 跑测试") {
				fmt.Fprint(w, `{"model":"judge","choices":[{"message":{"content":"SAME"}}]}`)
			} else {
				fmt.Fprint(w, `{"model":"judge","choices":[{"message":{"content":"DIFFERENT"}}]}`)
			}
			return
		}
		if strings.Contains(text, `"model":"m1"`) {
			fmt.Fprint(w, `{"model":"m1","choices":[{"message":{"content":"<next>跑测试</next>"}}]}`)
		} else {
			fmt.Fprint(w, `{"model":"m2","choices":[{"message":{"content":"<next>换个方案</next>"}}]}`)
		}
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("judge", []string{"magpie:judge"}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	cutoff := now.Add(-2 * time.Hour)
	ts := func(d time.Duration) float64 { return timestamp(now.Add(d)) }
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	conferHost := record{"host": "lody", "chain": []any{"grok", "confer", "Lody Helper"}}

	events := []record{
		// 1. delivered=true -> excluded by shadow scope
		{"v": 1, "kind": "stop", "ts": ts(-50 * time.Minute), "stop_id": "t1", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-49 * time.Minute), "stop_id": "t1", "sid": "s1", "source": "claude", "text": "继续", "filter": nil, "delivered": true},
		{"v": 1, "kind": "prompt", "ts": ts(-48 * time.Minute), "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 2. delivered=false -> excluded by shadow scope
		{"v": 1, "kind": "stop", "ts": ts(-45 * time.Minute), "stop_id": "t2", "sid": "s2", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-44 * time.Minute), "stop_id": "t2", "sid": "s2", "source": "claude", "text": "继续", "filter": nil, "delivered": false},
		{"v": 1, "kind": "prompt", "ts": ts(-43 * time.Minute), "sid": "s2", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 3. notified=true -> excluded by shadow scope
		{"v": 1, "kind": "stop", "ts": ts(-40 * time.Minute), "stop_id": "t3", "sid": "s3", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-39 * time.Minute), "stop_id": "t3", "sid": "s3", "source": "claude", "text": "继续", "filter": nil, "notified": true},
		{"v": 1, "kind": "prompt", "ts": ts(-38 * time.Minute), "sid": "s3", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 4. shadow + accepted paste -> excluded by shadow scope
		{"v": 1, "kind": "stop", "ts": ts(-35 * time.Minute), "stop_id": "t4", "sid": "s4", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-34 * time.Minute), "stop_id": "t4", "sid": "s4", "source": "claude", "text": "继续", "filter": nil},
		{"v": 1, "kind": "accepted", "ts": ts(-33 * time.Minute), "stop_id": "t4", "source": "claude", "via": "paste"},
		{"v": 1, "kind": "prompt", "ts": ts(-32 * time.Minute), "sid": "s4", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 5. shadow before --since -> excluded by --since
		{"v": 1, "kind": "stop", "ts": ts(-4 * time.Hour), "stop_id": "t5", "sid": "s5", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": ts(-4*time.Hour + time.Minute), "stop_id": "t5", "sid": "s5", "source": "claude", "text": "继续", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": ts(-4*time.Hour + 2*time.Minute), "sid": "s5", "source": "claude", "host": lodyHost, "prompt": "继续"},

		// 6. ELIGIBLE shadow claude turn after --since
		{"v": 1, "kind": "stop", "ts": ts(-20 * time.Minute), "stop_id": "t6", "sid": "s6", "source": "claude", "host": lodyHost, "assistant": "改完了"},
		{"v": 1, "kind": "prediction", "ts": ts(-19 * time.Minute), "stop_id": "t6", "sid": "s6", "source": "claude", "text": "跑测试", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": ts(-18 * time.Minute), "sid": "s6", "source": "claude", "host": lodyHost, "prompt": "跑测试"},

		// 7. ELIGIBLE shadow devin turn after --since
		{"v": 1, "kind": "stop", "ts": ts(-15 * time.Minute), "stop_id": "t7", "sid": "s7", "source": "devin", "host": lodyHost, "assistant": "改完了"},
		{"v": 1, "kind": "prediction", "ts": ts(-14 * time.Minute), "stop_id": "t7", "sid": "s7", "source": "devin", "text": "跑测试", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": ts(-13 * time.Minute), "sid": "s7", "source": "devin", "host": lodyHost, "prompt": "跑测试"},

		// 8. Confer shadow turn -> excluded by reportPairs
		{"v": 1, "kind": "stop", "ts": ts(-10 * time.Minute), "stop_id": "t8", "sid": "s8", "source": "grok", "host": conferHost, "assistant": "review"},
		{"v": 1, "kind": "prediction", "ts": ts(-9 * time.Minute), "stop_id": "t8", "sid": "s8", "source": "grok", "text": "ok", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": ts(-8 * time.Minute), "sid": "s8", "source": "grok", "host": conferHost, "prompt": "ok"},
	}
	if err := a.append(events...); err != nil {
		t.Fatal(err)
	}

	if err := a.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "bogus", days: 30, limit: 10}); err == nil {
		t.Fatal("expected error for invalid --scope")
	}
	for _, bad := range []string{"not-a-date", "   ", "+Inf", "Inf", "NaN", "-1", "0"} {
		if err := a.replay(replayOptions{models: "magpie:m1,magpie:m2", since: bad, days: 30, limit: 10}); err == nil {
			t.Errorf("expected error for invalid --since %q", bad)
		}
	}
	if ts, err := parseReplaySince("2026-12-01"); err != nil || ts != timestamp(time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)) {
		t.Fatalf("parseReplaySince(YYYY-MM-DD) = (%v, %v), want local midnight", ts, err)
	}
	// Verify --since alone includes t5 (-4h), while --days (1h) + --since (-12h) intersects to the later cutoff (excluding t5).
	wideSince := cutoff.Add(-10 * time.Hour).Format(time.RFC3339)
	outSinceOnly, err := captureStdout(t, func() error {
		return a.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "shadow", since: wideSince, days: 30, limit: 10})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outSinceOnly, "scope=shadow: 3 eligible turns") {
		t.Fatalf("expected wide --since alone to include t5 (3 turns), got:\n%s", outSinceOnly)
	}
	outDaysIntersect, err := captureStdout(t, func() error {
		return a.replay(replayOptions{
			models:  "magpie:m1,magpie:m2",
			scope:   "shadow",
			since:   wideSince,
			days:    1.0 / 24.0, // last 1h is stricter than -12h, excludes t5 (-4h) while keeping t6 (-20m) & t7 (-15m)
			daysSet: true,
			limit:   10,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outDaysIntersect, "scope=shadow: 2 eligible turns") {
		t.Fatalf("expected --days + --since intersection to exclude t5 and keep 2 turns, got:\n%s", outDaysIntersect)
	}

	// Verify stored --run respects --scope shadow on a mixed-delivery run.
	if err := a.replay(replayOptions{
		models: "magpie:m1,magpie:m2",
		scope:  "all",
		since:  cutoff.Format(time.RFC3339),
		days:   30,
		limit:  10,
	}); err != nil {
		t.Fatal(err)
	}
	_, allEvents, err := a.eventsWithEval()
	if err != nil {
		t.Fatal(err)
	}
	var mixedRun string
	for _, e := range allEvents {
		if e["kind"] == "replay" {
			mixedRun = str(e["run"])
		}
	}
	storedShadowOut, err := captureStdout(t, func() error {
		return a.replay(replayOptions{
			run:   mixedRun,
			scope: "shadow",
			since: cutoff.Format(time.RFC3339),
			days:  30,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(storedShadowOut, "magpie:m1                                    2 ") {
		t.Fatalf("expected stored --run --scope shadow to filter down to 2 shadow turns, got:\n%s", storedShadowOut)
	}

	out, err := captureStdout(t, func() error {
		return a.replay(replayOptions{
			models: "magpie:m1,magpie:m2",
			scope:  "shadow",
			since:  cutoff.Format(time.RFC3339),
			days:   30,
			limit:  10,
			judge:  true,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"scope=shadow: 2 eligible turns",
		"replaying 2 turns x 2 models = 4 requests",
		"judge utility (precision=same/shown, coverage=same/turns, U(λ)=same-λ*different):",
		"U(0.5)=   2.0  U(1.0)=   2.0",
		"U(0.5)=  -1.0  U(1.0)=  -2.0",
		"replay breakdown, source=claude (1 turns):",
		"replay breakdown, source=devin (1 turns):",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("replay output missing %q\nfull output:\n%s", want, out)
		}
	}
}

func TestReplayShadowExcludesDeliveredAltDedupesModelsAndFailsOnCorruptConfig(t *testing.T) {
	clearModelEnv(t)
	var reqModels []string
	var reqMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		reqMu.Lock()
		if strings.Contains(string(raw), `"model":"m1"`) {
			reqModels = append(reqModels, "m1")
		} else if strings.Contains(string(raw), `"model":"m2"`) {
			reqModels = append(reqModels, "m2")
		}
		reqMu.Unlock()
		fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"<next>继续</next>"}}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	a := app{home: t.TempDir(), data: t.TempDir()}
	now := timestamp(time.Now())
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	if err := a.append(
		// Turn A: primary shadow, alt delivered=true -> MUST be excluded from shadow scope.
		record{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "ta", "sid": "sa", "source": "claude", "host": lodyHost, "assistant": "done"},
		record{"v": 1, "kind": "prediction", "ts": now - 59, "stop_id": "ta", "sid": "sa", "source": "claude", "text": "继续", "shadow": true},
		record{"v": 1, "kind": "prediction_alt", "ts": now - 59, "stop_id": "ta", "sid": "sa", "source": "claude", "model_id": nativeClaudeModel, "text": "原生", "delivered": true},
		record{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "sa", "source": "claude", "host": lodyHost, "prompt": "原生"},
		// Turn B: primary shadow, alt delivered=false -> stays eligible.
		record{"v": 1, "kind": "stop", "ts": now - 40, "stop_id": "tb", "sid": "sb", "source": "claude", "host": lodyHost, "assistant": "done"},
		record{"v": 1, "kind": "prediction", "ts": now - 39, "stop_id": "tb", "sid": "sb", "source": "claude", "text": "跑测试", "shadow": true},
		record{"v": 1, "kind": "prediction_alt", "ts": now - 39, "stop_id": "tb", "sid": "sb", "source": "claude", "model_id": nativeClaudeModel, "text": "原生", "delivered": false},
		record{"v": 1, "kind": "prompt", "ts": now - 38, "sid": "sb", "source": "claude", "host": lodyHost, "prompt": "跑测试"},
	); err != nil {
		t.Fatal(err)
	}

	// Duplicate models (--models a,a) must fail the < 2 distinct models check.
	if err := a.replay(replayOptions{models: "magpie:m1,magpie:m1", scope: "shadow", days: 7, limit: 10}); err == nil {
		t.Fatalf("replay --models magpie:m1,magpie:m1 unexpectedly succeeded")
	}
	if len(reqModels) != 0 {
		t.Fatalf("duplicate-model replay made %d requests, want 0", len(reqModels))
	}

	// Negative limit and non-positive days must fail.
	if err := a.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "shadow", days: 7, limit: -1}); err == nil {
		t.Fatalf("replay with negative --limit unexpectedly succeeded")
	}
	if err := a.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "shadow", days: -1, daysSet: true, limit: 10}); err == nil {
		t.Fatalf("replay with negative --days unexpectedly succeeded")
	}

	// --models m1,m2,m1 dedupes to 2 models and shadow scope excludes Turn A (alt delivered=true), keeping only Turn B.
	out, err := captureStdout(t, func() error {
		return a.replay(replayOptions{models: "magpie:m1,magpie:m2,magpie:m1", scope: "shadow", days: 7, limit: 10})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "scope=shadow: 1 eligible turns") || !strings.Contains(out, "replaying 1 turns x 2 models = 2 requests") {
		t.Fatalf("unexpected shadow/dedupe replay output:\n%s", out)
	}
	reqMu.Lock()
	gotModels := append([]string(nil), reqModels...)
	reqMu.Unlock()
	if len(gotModels) != 2 {
		t.Fatalf("expected 2 deduped requests, got %v", gotModels)
	}

	// Corrupt config.json fails loudly without writing errors.log.
	bad := app{home: t.TempDir(), data: t.TempDir()}
	if err := os.WriteFile(bad.path("config.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := bad.replay(replayOptions{models: "magpie:m1,magpie:m2", scope: "all", days: 7, limit: 10}); err == nil {
		t.Fatalf("replay should fail loudly on corrupt config.json")
	}
	if exists(bad.path("errors.log")) {
		t.Fatalf("replay must not write errors.log on corrupt config.json")
	}
}

func TestAudit13_RecallReplayDoesNotLeakNextPrompt(t *testing.T) {
	t.Run("subsecond_next_prompt_excluded_by_strict_before", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX shell stub for recall binary")
		}
		a := scratchApp(t)
		binDir := t.TempDir()
		recallBin := filepath.Join(binDir, "recall")
		script := `#!/bin/sh
if [ "$1" = "sync" ]; then
  exit 0
fi
cat <<'JSON'
{"messages":[
  {"role":"user","content":"第一轮问题","timestamp":990.0},
  {"role":"assistant","content":"第一轮回答","timestamp":999.5},
  {"role":"user","content":"SECRET_NEXT_PROMPT","timestamp":1000.5}
]}
JSON
`
		putInstallFixture(t, recallBin, script, 0755)
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		before := 1000.0
		msgs, err := a.recallHistory(context.Background(), "claude", "s1", &before)
		if err != nil {
			t.Fatalf("recallHistory err = %v", err)
		}
		for _, m := range msgs {
			if strings.Contains(str(m["content"]), "SECRET_NEXT_PROMPT") {
				t.Fatalf("recallHistory leaked future user message sent at T+0.5s: %+v", msgs)
			}
		}
	})

	t.Run("coarse_integer_second_replay_does_not_leak_next_prompt", func(t *testing.T) {
		a := scratchApp(t)
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		var capMu sync.Mutex
		var capturedPrompts []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			capMu.Lock()
			capturedPrompts = append(capturedPrompts, string(raw))
			capMu.Unlock()
			fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		}))
		defer srv.Close()

		t.Setenv("NEXT_PROMPT_MODEL", "")
		t.Setenv("NP_SHADOW_MODEL", "")
		cfgJSON := fmt.Sprintf(`{"history":["recall"],"model":["custom:m1"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}}`, srv.URL)
		if err := os.WriteFile(a.path("config.json"), []byte(cfgJSON), 0600); err != nil {
			t.Fatal(err)
		}

		now := float64(time.Now().Unix())
		stopTS := now - 10 + 0.2
		nextTS := now - 10 + 0.8
		if err := a.append(
			record{"v": 1, "kind": "prompt", "sid": "s-coarse", "source": "claude", "ts": now - 20, "prompt": "第一轮问题"},
			record{"v": 1, "kind": "stop", "sid": "s-coarse", "source": "claude", "stop_id": "st-1", "ts": stopTS, "assistant": "第一轮回答"},
			record{"v": 1, "kind": "prompt", "sid": "s-coarse", "source": "claude", "ts": nextTS, "prompt": "SECRET_COARSE_NEXT"},
		); err != nil {
			t.Fatal(err)
		}

		origRecall := recallHistoryFn
		t.Cleanup(func() { recallHistoryFn = origRecall })
		// Recall has 1-second integer timestamps so next prompt at stopTS+0.6s lands on the same second <= stopTS.
		recallHistoryFn = func(_ app, _ context.Context, _, _ string, before *float64) ([]record, error) {
			all := []record{
				{"role": "user", "content": "更早问题", "timestamp": now - 40},
				{"role": "assistant", "content": "更早回答", "timestamp": now - 35},
				{"role": "user", "content": "第一轮问题", "timestamp": now - 20},
				{"role": "assistant", "content": "第一轮回答", "timestamp": now - 11},
				{"role": "user", "content": "SECRET_COARSE_NEXT", "timestamp": now - 10},
			}
			var out []record
			for _, m := range all {
				if before == nil || number(m["timestamp"], 0) <= *before {
					out = append(out, m)
				}
			}
			return out, nil
		}

		if err := a.replay(replayOptions{models: "custom:m1,custom:m2", scope: "all", days: 7, limit: 10}); err != nil {
			t.Fatalf("replay err = %v", err)
		}
		capMu.Lock()
		gotPrompts := append([]string(nil), capturedPrompts...)
		capMu.Unlock()
		if len(gotPrompts) != 2 {
			t.Fatalf("expected 2 model requests, got %d", len(gotPrompts))
		}
		for _, body := range gotPrompts {
			if strings.Contains(body, "SECRET_COARSE_NEXT") {
				t.Fatalf("replay leaked ground-truth next prompt into model context: %s", body)
			}
		}

		// Also verify unaligned Recall (missing lastPrompt, containing only a newer prompt) falls back to local events.
		capMu.Lock()
		capturedPrompts = nil
		capMu.Unlock()
		recallHistoryFn = func(_ app, _ context.Context, _, _ string, _ *float64) ([]record, error) {
			return []record{
				{"role": "user", "content": "不对齐旧问1", "timestamp": now - 50},
				{"role": "user", "content": "不对齐旧问2", "timestamp": now - 40},
				{"role": "user", "content": "SECRET_COARSE_NEXT", "timestamp": now - 12},
			}, nil
		}
		if err := a.replay(replayOptions{models: "custom:m1,custom:m2", scope: "all", days: 7, limit: 10}); err != nil {
			t.Fatalf("unaligned replay err = %v", err)
		}
		capMu.Lock()
		gotPrompts = append([]string(nil), capturedPrompts...)
		capMu.Unlock()
		for _, body := range gotPrompts {
			if strings.Contains(body, "SECRET_COARSE_NEXT") {
				t.Fatalf("unaligned Recall replay leaked next prompt into model context: %s", body)
			}
		}
	})
}

func TestAudit14_ReportComparisonBucketsByPrimaryAndAlt(t *testing.T) {
	a := runtimeCLIApp(t)
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	if err := a.append(
		record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 60, "prompt": "第一问"},
		record{"v": 1, "kind": "stop", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 55, "assistant": "改完了"},
		record{"v": 1, "kind": "prediction", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 54, "model_id": "provider:model-A", "text": "提交吧", "delivered": true},
		record{"v": 1, "kind": "prediction_alt", "sid": "s1", "source": "claude", "stop_id": "st1", "ts": now - 54, "model_id": nativeClaudeModel, "text": "不对"},
		record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 50, "prompt": "提交吧"},
		record{"v": 1, "kind": "stop", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 45, "assistant": "推完了"},
		record{"v": 1, "kind": "prediction", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 44, "model_id": "provider:model-B", "text": "完全无关", "delivered": true},
		record{"v": 1, "kind": "prediction_alt", "sid": "s1", "source": "claude", "stop_id": "st2", "ts": now - 44, "model_id": nativeClaudeModel, "text": "跑测试"},
		record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now - 40, "prompt": "跑测试"},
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

func TestAuditR2_ReplayEqualTimestampAndLaggedRepeatedPrompt(t *testing.T) {
	t.Run("lagged_live_recall_with_repeated_short_prompt_preserves_intermediate_turns", func(t *testing.T) {
		messages := []record{
			{"role": "user", "content": "先看报错", "timestamp": float64(100)},
			{"role": "assistant", "content": "看完了", "timestamp": float64(105)},
			{"role": "user", "content": "继续", "timestamp": float64(110)},
			{"role": "assistant", "content": "改完第一处", "timestamp": float64(115)},
			{"role": "user", "content": "修登录逻辑", "timestamp": float64(120)},
			{"role": "assistant", "content": "修好了", "timestamp": float64(125)},
			{"role": "user", "content": "补单测", "timestamp": float64(130)},
			{"role": "assistant", "content": "补完了", "timestamp": float64(135)},
		}
		// Turn 5 is another "继续" that has not synced to Recall yet.
		turns := providerTurns(messages, "继续")
		if len(turns) != 5 || turns[2].prompt != "修登录逻辑" || turns[3].prompt != "补单测" || turns[4].prompt != "继续" {
			t.Fatalf("lagged Recall truncated intermediate turns: %+v", turns)
		}

		// Replay validator must likewise preserve intermediate turns when lagged Recall repeats "继续".
		stop := record{"kind": "stop", "sid": "s-rep", "stop_id": "st-5", "ts": float64(150)}
		history := []record{
			{"kind": "prompt", "sid": "s-rep", "ts": float64(140), "prompt": "继续"},
			stop,
		}
		nextPrompt := record{"kind": "prompt", "sid": "s-rep", "ts": float64(160), "prompt": "提交吧"}
		validated := validateReplayMessages(messages, stop, history, nextPrompt)
		if len(validated) != len(messages) {
			t.Fatalf("validateReplayMessages truncated lagged Recall with repeated short prompt: got %d msgs, want %d", len(validated), len(messages))
		}
	})

	t.Run("replay_equal_timestamp_followup_excluded_from_local_history", func(t *testing.T) {
		a := scratchApp(t)
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		var capMu sync.Mutex
		var captured []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			capMu.Lock()
			captured = append(captured, string(raw))
			capMu.Unlock()
			fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		}))
		defer srv.Close()

		t.Setenv("NEXT_PROMPT_MODEL", "")
		t.Setenv("NP_SHADOW_MODEL", "")
		cfgJSON := fmt.Sprintf(`{"model":["custom:m1"],"providers":{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}}`, srv.URL)
		if err := os.WriteFile(a.path("config.json"), []byte(cfgJSON), 0600); err != nil {
			t.Fatal(err)
		}
		now := float64(time.Now().Unix())
		sameTS := now - 10.0
		if err := a.append(
			record{"v": 1, "kind": "prompt", "sid": "s-eq", "source": "claude", "ts": now - 20, "prompt": "第一问"},
			record{"v": 1, "kind": "stop", "sid": "s-eq", "source": "claude", "stop_id": "st-eq", "ts": sameTS, "assistant": "第一答"},
			record{"v": 1, "kind": "prompt", "sid": "s-eq", "source": "claude", "ts": sameTS, "prompt": "SECRET_EQUAL_TS_TARGET"},
		); err != nil {
			t.Fatal(err)
		}
		if err := a.replay(replayOptions{models: "custom:m1,custom:m2", scope: "all", days: 7, limit: 10}); err != nil {
			t.Fatalf("replay err = %v", err)
		}
		capMu.Lock()
		got := append([]string(nil), captured...)
		capMu.Unlock()
		if len(got) != 2 {
			t.Fatalf("expected 2 replay requests, got %d", len(got))
		}
		for _, body := range got {
			if strings.Contains(body, "SECRET_EQUAL_TS_TARGET") {
				t.Fatalf("equal-timestamp follow-up prompt leaked into replay context: %s", body)
			}
		}
	})
}

func TestAuditR3_ReplayFractionalEqualTimestampAndSharedPrefixNoLeak(t *testing.T) {
	sharedPrefix := "Please update the prompt cache window boundary handler implementation in replay module so that "
	lastPrompt := sharedPrefix + "the pinned anchor resets cleanly on idle"
	nextPrompt := sharedPrefix + "SECRET_SHARED_PREFIX_FOLLOWUP_SUFFIX"
	if runePrefix(comparablePrompt(lastPrompt), 60) != runePrefix(comparablePrompt(nextPrompt), 60) {
		t.Fatalf("test setup error: prompts must share their 60-rune comparable prefix")
	}

	t.Run("fractional_equal_ts_shared_prefix_filtered", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-frac", "stop_id": "st-1", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-frac", "ts": 990.1, "prompt": lastPrompt},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-frac", "ts": 1000.2, "prompt": nextPrompt}
		messages := []record{
			{"role": "user", "content": lastPrompt, "timestamp": 990.1},
			{"role": "assistant", "content": "done", "timestamp": 1000.1},
			{"role": "user", "content": nextPrompt, "timestamp": 1000.2},
		}
		got := validateReplayMessages(messages, stop, history, nextRec)
		for _, m := range got {
			if strings.Contains(str(m["content"]), "SECRET_SHARED_PREFIX_FOLLOWUP_SUFFIX") {
				t.Fatalf("follow-up leaked across fractional equal-ts + shared 60-char prefix: %+v", got)
			}
		}
	})

	t.Run("clock_skew_shared_prefix_does_not_match_followup_as_last", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-skew", "stop_id": "st-2", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-skew", "ts": 990.1, "prompt": lastPrompt},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-skew", "ts": 1000.5, "prompt": nextPrompt}
		// Provider recorded follow-up slightly early (1000.15 <= stopTS) with same 60-char prefix as lastPrompt.
		messages := []record{
			{"role": "user", "content": lastPrompt, "timestamp": 990.1},
			{"role": "assistant", "content": "done", "timestamp": 1000.0},
			{"role": "user", "content": nextPrompt, "timestamp": 1000.15},
		}
		got := validateReplayMessages(messages, stop, history, nextRec)
		for _, m := range got {
			if strings.Contains(str(m["content"]), "SECRET_SHARED_PREFIX_FOLLOWUP_SUFFIX") {
				t.Fatalf("follow-up leaked via shared 60-char prefix match: %+v", got)
			}
		}
		if len(got) != 1 || str(got[0]["content"]) != lastPrompt {
			t.Fatalf("expected trimmed history ending at lastPrompt, got %+v", got)
		}
	})

	t.Run("lagged_recall_with_only_followup_sharing_prefix_rejected", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-lag", "stop_id": "st-3", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-lag", "ts": 990.1, "prompt": lastPrompt},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-lag", "ts": 1000.5, "prompt": nextPrompt}
		// Follow-up present without timestamp and without lastPrompt in provider messages.
		messages := []record{
			{"role": "user", "content": "earlier turn", "timestamp": 900.0},
			{"role": "assistant", "content": "ok", "timestamp": 910.0},
			{"role": "user", "content": nextPrompt},
		}
		if got := validateReplayMessages(messages, stop, history, nextRec); got != nil {
			t.Fatalf("expected nil fallback when follow-up sharing 60-char prefix appears without lastPrompt, got %+v", got)
		}
	})
}

func TestAuditR4_ReplaySymbolOnlyCollisionNoLeak(t *testing.T) {
	t.Run("clock_skew_symbol_only_diff_use_c_vs_use_cpp", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-sym", "stop_id": "st-sym-1", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-sym", "ts": 990.1, "prompt": "Use C"},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-sym", "ts": 1000.5, "prompt": "Use C++"}
		messages := []record{
			{"role": "user", "content": "Use C", "timestamp": 990.1},
			{"role": "assistant", "content": "done", "timestamp": 1000.0},
			{"role": "user", "content": "Use C++", "timestamp": 1000.15},
		}
		got := validateReplayMessages(messages, stop, history, nextRec)
		for _, m := range got {
			if strings.Contains(str(m["content"]), "C++") {
				t.Fatalf("symbol-differing follow-up leaked into replay context: %+v", got)
			}
		}
		if len(got) != 1 || str(got[0]["content"]) != "Use C" {
			t.Fatalf("expected trimmed history ending at Use C, got %+v", got)
		}
	})

	t.Run("lagged_recall_with_only_symbol_differing_followup_falls_back", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-sym2", "stop_id": "st-sym-2", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-sym2", "ts": 990.1, "prompt": "Use C"},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-sym2", "ts": 1000.5, "prompt": "Use C++"}
		messages := []record{
			{"role": "user", "content": "earlier", "timestamp": 900.0},
			{"role": "assistant", "content": "ok", "timestamp": 910.0},
			{"role": "user", "content": "Use C++"},
		}
		if got := validateReplayMessages(messages, stop, history, nextRec); got != nil {
			t.Fatalf("expected nil fallback when only Use C++ appears, got %+v", got)
		}
	})

	t.Run("pure_symbol_prompts_with_empty_comparable_key", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-sym3", "stop_id": "st-sym-3", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-sym3", "ts": 990.1, "prompt": "+"},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-sym3", "ts": 1002.5, "prompt": "+++"}
		messages := []record{
			{"role": "user", "content": "+", "timestamp": 990.1},
			{"role": "assistant", "content": "ok", "timestamp": 1000.0},
			{"role": "user", "content": "+++", "timestamp": 1000.15},
		}
		if got := validateReplayMessages(messages, stop, history, nextRec); got != nil {
			t.Fatalf("expected nil fallback for pure-symbol follow-up, got %+v", got)
		}
	})

	t.Run("pure_symbol_followup_followed_by_empty_user_message", func(t *testing.T) {
		stop := record{"kind": "stop", "sid": "s-sym4", "stop_id": "st-sym-4", "ts": 1000.2}
		history := []record{
			{"kind": "prompt", "sid": "s-sym4", "ts": 990.1, "prompt": "+"},
			stop,
		}
		nextRec := record{"kind": "prompt", "sid": "s-sym4", "ts": 1002.5, "prompt": "+++"}
		// Provider has follow-up "+++" followed by an empty user message that providerTurns discards.
		messages := []record{
			{"role": "user", "content": "+", "timestamp": 990.1},
			{"role": "assistant", "content": "ok", "timestamp": 1000.0},
			{"role": "user", "content": "+++", "timestamp": 1000.15},
			{"role": "user", "content": "   ", "timestamp": 1000.16},
		}
		if got := validateReplayMessages(messages, stop, history, nextRec); got != nil {
			t.Fatalf("expected nil fallback when pure-symbol follow-up precedes empty user message, got %+v", got)
		}
		// Same even without timestamps and without a local prompt anchor.
		untimestamped := []record{
			{"role": "user", "content": "+"},
			{"role": "assistant", "content": "ok"},
			{"role": "user", "content": "+++"},
			{"role": "user", "content": ""},
		}
		if got := validateReplayMessages(untimestamped, stop, []record{stop}, nextRec); got != nil {
			t.Fatalf("expected nil fallback for untimestamped pure-symbol follow-up before empty user message, got %+v", got)
		}
	})
}

func TestV018EvalMachinePromptAndInterAgentHandling(t *testing.T) {
	t.Run("promptClass and isInterAgentPrompt classification", func(t *testing.T) {
		delegatedShort := "The results returned by delegated work follow."
		delegatedLong := "<system-reminder>ctx</system-reminder>\nThe results returned by delegated work follow.\nTask 1: passed."
		interAgent := "[Lody] This message was sent by another agent: please run tests"
		interAgentWrapped := "<system-reminder>meta</system-reminder>\n[Lody] This message was sent by another agent (reviewer): check diff"

		if got := promptClass(delegatedShort); got != "machine" {
			t.Errorf("promptClass(delegatedShort) = %q, want \"machine\"", got)
		}
		if got := promptClass(delegatedLong); got != "machine" {
			t.Errorf("promptClass(delegatedLong) = %q, want \"machine\"", got)
		}
		if got := promptClass(interAgent); got != "machine" {
			t.Errorf("promptClass(interAgent) = %q, want \"machine\"", got)
		}
		if !isInterAgentPrompt(interAgent) {
			t.Errorf("isInterAgentPrompt(%q) = false, want true", interAgent)
		}
		if !isInterAgentPrompt(interAgentWrapped) {
			t.Errorf("isInterAgentPrompt(%q) = false, want true", interAgentWrapped)
		}
		if isInterAgentPrompt(delegatedShort) || isInterAgentPrompt(delegatedLong) {
			t.Errorf("delegated-work prompt must not be classified as inter-agent")
		}
		if isInterAgentPrompt("继续跑测试") {
			t.Errorf("human prompt must not be classified as inter-agent")
		}
		if !isNonModelFilter("inter_agent") {
			t.Errorf("isNonModelFilter(\"inter_agent\") = false, want true")
		}

		// Delegated-work short prompt must not pollute styleSamples or typed pairs.
		now := timestamp(time.Now())
		events := []record{
			{"v": 1, "kind": "prompt", "ts": now - 30, "sid": "s1", "source": "agy", "prompt": delegatedShort},
			{"v": 1, "kind": "stop", "ts": now - 25, "stop_id": "st1", "sid": "s1", "source": "agy", "assistant": "done"},
			{"v": 1, "kind": "prompt", "ts": now - 20, "sid": "s1", "source": "agy", "prompt": delegatedShort},
			{"v": 1, "kind": "prompt", "ts": now - 10, "sid": "s2", "source": "agy", "prompt": "提交吧"},
		}
		for _, s := range styleSamples(events, nil) {
			if strings.Contains(s, "delegated work") {
				t.Errorf("delegated-work prompt leaked into styleSamples: %v", s)
			}
		}
		pairs, _ := reportPairs(events, now-60)
		if len(pairs) != 1 || pairs[0].typed(false) {
			t.Errorf("delegated-work follow-up should not be typed: pairs=%+v", pairs)
		}
	})

	t.Run("inter-agent skips with 0 model calls while delegated-work still predicts", func(t *testing.T) {
		clearModelEnv(t)
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			fmt.Fprint(w, `{"model":"stub","choices":[{"message":{"content":"<next>继续下一步</next>"}}]}`)
		}))
		defer srv.Close()
		t.Setenv("MAGPIE_BASE_URL", srv.URL)
		t.Setenv("MAGPIE_API_KEY", "fixture")
		t.Setenv("NEXT_PROMPT_MODEL", "magpie:stub")
		t.Setenv("NEXT_PROMPT_DAILY_CAP", "10")

		a := scratchApp(t)
		cfg := a.config()
		now := timestamp(time.Now())

		// 1. Adapter/AGY style: inter-agent prompt passed directly on turn["prompt"] -> skip in recordTurnEnd.
		stopDirect, err := a.recordTurnEnd(record{
			"sid":       "ia-direct",
			"source":    "agy",
			"ts":        now - 100,
			"prompt":    "[Lody] This message was sent by another agent: check build",
			"assistant": "Build passed.",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if str(stopDirect["skip"]) != "inter_agent" {
			t.Fatalf("stopDirect[skip] = %v, want \"inter_agent\"", stopDirect["skip"])
		}
		var delivered record
		if err := a.suggest(context.Background(), stopDirect, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return false, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 0 {
			t.Fatalf("direct inter-agent turn made %d model request(s), want 0", requests.Load())
		}
		if delivered["type"] != "clear" || delivered["reason"] != "inter_agent" {
			t.Fatalf("direct inter-agent delivered = %+v, want clear/inter_agent", delivered)
		}

		// 2. Hook/shim style: inter-agent prompt logged earlier via turnStarted, stop has no turn["prompt"].
		if _, err := a.turnStarted(record{
			"sid":    "ia-hook",
			"source": "claude",
			"ts":     now - 90,
			"prompt": "[Lody] This message was sent by another agent: summarize diff",
		}); err != nil {
			t.Fatal(err)
		}
		stopHook, err := a.recordTurnEnd(record{
			"sid":       "ia-hook",
			"source":    "claude",
			"ts":        now - 85,
			"assistant": "Summary done.",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopHook, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return false, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 0 {
			t.Fatalf("hook/shim inter-agent turn made %d model request(s), want 0", requests.Load())
		}
		if delivered["type"] != "clear" || delivered["reason"] != "inter_agent" {
			t.Fatalf("hook/shim inter-agent delivered = %+v, want clear/inter_agent", delivered)
		}
		if exists(a.path("daily_cap.json")) {
			t.Fatalf("inter_agent suppression must not reserve daily cap")
		}

		// Verify prediction record logged with filter:"inter_agent" and excluded from report attempts.
		evs, err := a.events(0)
		if err != nil {
			t.Fatal(err)
		}
		var iaPred record
		for _, e := range evs {
			if e["kind"] == "prediction" && e["stop_id"] == stopHook["stop_id"] {
				iaPred = e
			}
		}
		if iaPred == nil || iaPred["filter"] != "inter_agent" || iaPred["text"] != nil {
			t.Fatalf("expected inter_agent filtered prediction record, got %+v", iaPred)
		}
		var stats reportStats
		stats.tally(iaPred, "继续", "", false, now-80, false)
		if stats.attempts != 0 || stats.shown != 0 || stats.shadow != 0 {
			t.Fatalf("inter_agent prediction skewed reportStats: %+v", stats)
		}

		// 3. Messages/transcript fallback when events has no prompt for this turn.
		stopMsg, err := a.recordTurnEnd(record{
			"sid":       "ia-msg",
			"source":    "codex",
			"ts":        now - 75,
			"assistant": "Checked.",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopMsg, cfg, nil, []record{
			{"role": "user", "content": "[Lody] This message was sent by another agent: verify"},
			{"role": "assistant", "content": "Checked."},
		}, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return false, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 0 || delivered["type"] != "clear" || delivered["reason"] != "inter_agent" {
			t.Fatalf("messages inter-agent: requests=%d delivered=%+v", requests.Load(), delivered)
		}

		// 4. Subsequent human turn in the SAME session after an inter-agent turn MUST still predict.
		if _, err := a.turnStarted(record{
			"sid":    "ia-hook",
			"source": "claude",
			"ts":     now - 70,
			"prompt": "提交吧",
		}); err != nil {
			t.Fatal(err)
		}
		stopHuman, err := a.recordTurnEnd(record{
			"sid":       "ia-hook",
			"source":    "claude",
			"ts":        now - 65,
			"assistant": "已提交。",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopHuman, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return true, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 1 || delivered["type"] != "suggestion" || delivered["text"] != "继续下一步" {
			t.Fatalf("human turn after inter-agent failed to predict: requests=%d delivered=%+v", requests.Load(), delivered)
		}

		// 5. Delegated-work prompt MUST STILL predict normally (both direct turn["prompt"] and hook/shim flow).
		stopDelDirect, err := a.recordTurnEnd(record{
			"sid":       "del-direct",
			"source":    "agy",
			"ts":        now - 50,
			"prompt":    "The results returned by delegated work follow.\nWorker completed cleanly.",
			"assistant": "Delegated checks passed. Ready to merge?",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if stopDelDirect["skip"] != nil {
			t.Fatalf("delegated-work turn should not be skipped, got skip=%v", stopDelDirect["skip"])
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopDelDirect, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return true, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 2 || delivered["type"] != "suggestion" || delivered["text"] != "继续下一步" {
			t.Fatalf("delegated-work direct turn failed to predict: requests=%d delivered=%+v", requests.Load(), delivered)
		}

		if _, err := a.turnStarted(record{
			"sid":    "del-hook",
			"source": "agy",
			"ts":     now - 40,
			"prompt": "The results returned by delegated work follow.\nAll tests green.",
		}); err != nil {
			t.Fatal(err)
		}
		stopDelHook, err := a.recordTurnEnd(record{
			"sid":       "del-hook",
			"source":    "agy",
			"ts":        now - 35,
			"assistant": "All green. Ship it?",
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		delivered = nil
		if err := a.suggest(context.Background(), stopDelHook, cfg, nil, nil, deliveryUI, func(m record) (bool, error) {
			delivered = m
			return true, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 3 || delivered["type"] != "suggestion" || delivered["text"] != "继续下一步" {
			t.Fatalf("delegated-work hook turn failed to predict: requests=%d delivered=%+v", requests.Load(), delivered)
		}
	})
}

func TestV018EvalReportExposureBiasAnnotation(t *testing.T) {
	a := scratchApp(t)
	now := timestamp(time.Now())
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}

	events := []record{
		// Pair 1 (model-A vs native): primary delivered=true (exposed)
		{"v": 1, "kind": "stop", "ts": now - 90, "stop_id": "e1", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "done"},
		{"v": 1, "kind": "prediction", "ts": now - 89, "stop_id": "e1", "sid": "s1", "source": "claude", "model_id": "magpie:model-A", "text": "提交吧", "delivered": true},
		{"v": 1, "kind": "prediction_alt", "ts": now - 89, "stop_id": "e1", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "跑测试"},
		{"v": 1, "kind": "prompt", "ts": now - 88, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "提交吧"},

		// Pair 2 (model-A vs native): primary delivered=true (exposed)
		{"v": 1, "kind": "stop", "ts": now - 80, "stop_id": "e2", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "pushed"},
		{"v": 1, "kind": "prediction", "ts": now - 79, "stop_id": "e2", "sid": "s1", "source": "claude", "model_id": "magpie:model-A", "text": "开 PR", "delivered": true},
		{"v": 1, "kind": "prediction_alt", "ts": now - 79, "stop_id": "e2", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "看 diff"},
		{"v": 1, "kind": "prompt", "ts": now - 78, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "开 PR"},

		// Pair 3 (model-A vs native): primary delivered=false (shadow)
		{"v": 1, "kind": "stop", "ts": now - 70, "stop_id": "e3", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "PR open"},
		{"v": 1, "kind": "prediction", "ts": now - 69, "stop_id": "e3", "sid": "s1", "source": "claude", "model_id": "magpie:model-A", "text": "等 CI", "delivered": false},
		{"v": 1, "kind": "prediction_alt", "ts": now - 69, "stop_id": "e3", "sid": "s1", "source": "claude", "model_id": nativeClaudeModel, "text": "检查 CI"},
		{"v": 1, "kind": "prompt", "ts": now - 68, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "检查 CI"},

		// Pair 4 (model-B vs shadow-alt): primary shadow (delivered absent) -> exposed=0, must NOT show bias warning for this pair.
		{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "e4", "sid": "s2", "source": "claude", "host": lodyHost, "assistant": "ready"},
		{"v": 1, "kind": "prediction", "ts": now - 59, "stop_id": "e4", "sid": "s2", "source": "claude", "model_id": "magpie:model-B", "text": "继续"},
		{"v": 1, "kind": "prediction_alt", "ts": now - 59, "stop_id": "e4", "sid": "s2", "source": "claude", "model_id": "shadow-alt", "text": "继续"},
		{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "s2", "source": "claude", "host": lodyHost, "prompt": "继续"},
	}
	if err := a.append(events...); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error { return a.report(1, 0, false, false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "model comparison, same turns and same context:") {
		t.Fatalf("report missing standard comparison header:\n%s", out)
	}
	if !strings.Contains(out, "exposed=2, shadow=1") || !strings.Contains(out, "exposure bias") {
		t.Fatalf("report missing exposure bias annotation for exposed=2/shadow=1 comparison:\n%s", out)
	}
	if strings.Contains(out, "hidden shadow-alt") {
		t.Fatalf("report should not emit exposure bias warning for all-shadow comparison:\n%s", out)
	}
}

func TestV018EvalReplayStoredRunOlderThan30Days(t *testing.T) {
	clearModelEnv(t)
	a := scratchApp(t)
	oldTS := timestamp(time.Now().Add(-60 * 24 * time.Hour))
	if err := a.append(
		record{"v": 1, "kind": "stop", "ts": oldTS, "stop_id": "old-st1", "sid": "old-s1", "source": "claude", "assistant": "改完了"},
		record{"v": 1, "kind": "prompt", "ts": oldTS + 5, "sid": "old-s1", "source": "claude", "prompt": "提交吧"},
	); err != nil {
		t.Fatal(err)
	}
	if err := a.appendEval(
		record{"v": 1, "kind": "replay", "run": "run-60d", "stop_id": "old-st1", "source": "claude", "sid": "old-s1", "ts": oldTS + 10, "model_id": "magpie:m1", "text": "提交吧", "filter": nil},
		record{"v": 1, "kind": "replay", "run": "run-60d", "stop_id": "old-st1", "source": "claude", "sid": "old-s1", "ts": oldTS + 10, "model_id": "magpie:m2", "text": "跑测试", "filter": nil},
	); err != nil {
		t.Fatal(err)
	}

	// Without explicit --days (default days=30, daysSet=false), stored run older than 30 days MUST be inspectable.
	out, err := captureStdout(t, func() error {
		return a.replay(replayOptions{run: "run-60d", scope: "all", days: 30, daysSet: false})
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
	if err := a.replay(replayOptions{run: "run-60d", scope: "all", days: 7, daysSet: true}); err == nil {
		t.Fatalf("expected explicit --days 7 to exclude 60-day-old run")
	}

	// Explicit --since 10 days ago MUST still apply the cutoff.
	recentSince := time.Now().Add(-10 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := a.replay(replayOptions{run: "run-60d", scope: "all", days: 30, daysSet: false, since: recentSince}); err == nil {
		t.Fatalf("expected explicit --since to exclude 60-day-old run")
	}

	// End-to-end via CLI run(): default --days (unset) inspects 60-day-old run cleanly.
	t.Setenv("NEXT_PROMPT_HOME", a.data)
	t.Setenv("HOME", a.home)
	cliOut, err := captureStdout(t, func() error {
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
