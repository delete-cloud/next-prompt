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
