package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
