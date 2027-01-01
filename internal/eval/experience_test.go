package eval

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
)

func TestExperienceReversal(t *testing.T) {
	for _, tc := range []struct {
		a, b, match string
		flag        bool
	}{
		{"Use C", "Use C++", "exact", true},
		{"删除备份", "不要删除备份", "near", true},
		{"删除备份", "别删除备份", "near", true},
		{"delete backups", "don't delete backups", "near", true},
		{"retry 3 times", "retry 4 times", "near", true},
		{"limit < 20", "limit >= 20", "exact", true},
		{"执行第一步", "执行第二步", "near", true},
		{"选择方案一", "选择方案二", "near", true},
		{"重试三次", "重试四次", "near", true},
		{"option A", "option B", "near", true},
		{"采用选项B", "采用选项C", "near", true},
		{"执行步骤十", "执行步骤两", "near", true},
		{"保留两个", "保留三个", "near", true},
		{"保留两条", "保留三条", "near", true},
		{"这个分区删除", "这个分区别删除", "near", true},
		{"这个分区删除", "这个分区别删除。", "near", true},
		{"这部分删除", "这部分别删除", "near", true},
		{"这类删掉吧", "这类别删掉吧", "near", true},
		{"设为－5", "设为5", "exact", true},
		{"设为－5", "设为-5", "exact", false},
		{"设为＋5", "设为+5", "exact", false},
		{"不要提交，可以推送", "不要提交，不可以推送", "near", true},
		{"不要提交，可以推送", "可以提交，不要推送", "", true},
		{"重试 3 次", "重试3次", "exact", false},
		{"执行步骤 2", "执行步骤2", "exact", false},
		{"采用方案 A", "采用方案A", "exact", false},
		{"use option A", "use option a", "exact", false},
		{"先跑测试，不要提交", "先跑测试 不要提交", "exact", false},
		{"先测试，不提交", "先测试不提交", "exact", false},
		{"run tests, don't commit", "run tests don't commit", "exact", false},
		{"好的，先跑测试，不要提交", "先跑测试，不要提交", "near", false},
		{"可以！继续提交代码", "可以，继续提交代码", "exact", false},
		{"按计划：先跑测试", "按计划，先跑测试", "exact", false},
		{"check x != y", "check x = y", "exact", true},
		{"run --force", "run force", "exact", true},
		{"go ahead", "go ahead!", "exact", false},
		{"继续", "继续~", "exact", false},
		{"run `go test`", "run go test", "exact", false},
		{"一起统一看一下", "看看", "", false},
		{"没问题，继续", "继续", "", false},
		{"能不能继续", "继续", "", false},
		{"查看差别", "查看差异", "", false},
		{"分别处理各类别", "处理", "", false},
		{"使用别名", "使用名称", "", false},
		{"查看区别", "查看差异", "", false},
		{"不错，继续", "继续", "near", false},
		{"Please continue", "Please continue.", "exact", false},
	} {
		if got := reversalFlag(tc.a, tc.b); got != tc.flag {
			t.Errorf("flag(%q,%q) = %v", tc.a, tc.b, got)
		}
		if got := reportMatch(tc.a, tc.b); tc.match != "" && got != tc.match {
			t.Errorf("legacy match(%q,%q) = %s", tc.a, tc.b, got)
		}
	}
	for n, want := range map[int]int{9: 0, 10: 1, 30: 1, 31: 2, 60: 2, 61: 3, 241: 3} {
		if got := lengthBucket(strings.Repeat("字", n)); got != want {
			t.Errorf("length %d = %d", n, got)
		}
	}
}

func experienceTurn(id, text, prompt string) []store.Record {
	return []store.Record{
		{"kind": "stop", "sid": id, "source": "test", "host": store.Record{"host": "ui"}, "stop_id": id, "ts": 10.0},
		{"kind": "prediction", "stop_id": id, "text": text, "delivered": true, "ts": 11.0, "model_id": "a"},
		{"kind": "prompt", "sid": id, "source": "test", "prompt": prompt, "ts": 12.0},
	}
}

func TestExperienceFunnel(t *testing.T) {
	events := experienceTurn("one", "Use C", "Use C++")
	events[1]["notified"], events[1]["delivered"] = true, false
	events = append(events, experienceTurn("two", "删除备份", "不要删除备份")...)
	events = append(events, experienceTurn("three", strings.Repeat("好", 10), strings.Repeat("a", 241))...)
	paste := experienceTurn("paste", "go ahead", "go ahead")
	paste[1]["delivered"] = false
	events = append(events, paste...)
	for _, id := range []string{"paste", "paste", "one"} {
		events = append(events, store.Record{"kind": "accepted", "stop_id": id})
	}
	late := experienceTurn("late", "hey", "hey")
	late[1]["ts"] = 12.01
	events = append(events, late[0], late[2], late[1])
	events = append(events, experienceTurn("machine", "go", "[Lody] This message was sent by another agent")...)
	headless := experienceTurn("sdk", "go", "go")
	headless[0]["host"] = store.Record{"env": store.Record{"CLAUDE_CODE_ENTRYPOINT": "sdk-cli"}}
	events = append(events, headless...)
	events = append(events, experienceTurn("cmd", "go", "/clear")...)
	events = append(events, experienceTurn("ignored", "go", "go")...)
	for _, s := range []store.Record{
		{"skip": "continuation"}, {"reason": "shutdown"}, {"host": store.Record{"host": "confer"}}, {"ts": 9.0}, {"sid": "unknown"},
	} {
		turn := experienceTurn("excluded", "go", "go")
		for k, v := range s {
			turn[0][k] = v
		}
		events = append(events, turn...)
	}
	events = append(events, experienceTurn("open", "ok", "")[:2]...)
	for _, skip := range []string{"cancelled", "policy_suppressed", ""} {
		s := experienceTurn("missing"+skip, "", "")[0]
		s["skip"] = skip
		events = append(events, s)
	}
	r := summarizeExperience(events, 10, time.Time{}, map[string]bool{"ignored": true})
	if r.stops != 12 || r.recorded != 9 || r.skipped != 1 || r.policy != 1 || r.unknown != 1 || r.attempts != 9 || r.handed != 8 ||
		r.pairs != 8 || r.human != 5 || r.late != 1 || r.other != 1 || r.machine != 2 {
		t.Fatalf("funnel %+v", r)
	}
	if r.all != (matchCounts{n: 3, exact: 1, near: 1, flagged: 2}) || r.candidate[1].n != 1 || r.input[3].n != 1 ||
		r.acceptEvents != 3 || r.accepted != 2 || r.unhandedAccepted != 1 || r.candidate[0].accepted != 2 || r.input[0].accepted != 2 {
		t.Fatalf("matches %+v", r)
	}
}

func TestExperienceFiltersAndFallback(t *testing.T) {
	var events []store.Record
	for _, reason := range []string{"none", "too_long", "api_error", "daily_cap", "inter_agent", "no_model", "no_assistant", "policy_suppressed", "shadow_cap", "stale", "pass"} {
		turn := experienceTurn(reason, "go", "go")
		p := turn[1]
		switch reason {
		case "pass":
			turn[0]["filter_version"] = 2.0
			p["fallback_from"] = []string{}
		case "stale":
			p["stale"] = true
		case "none":
			turn[0]["ts"] = 9.0
			p["filter"], p["filter_version"] = reason, "v1"
			p["fallback_from"] = []any{"provider:a: llm HTTP 429: private; retry: 30s", "provider:b: context deadline exceeded"}
			p["ms"], p["total_ms"] = int64(0), 1500.0
		case "api_error":
			p["filter"], p["error"] = reason, "a: HTTP 503: private; p:b: context deadline exceeded"
			p["ms"] = 200.0
		default:
			p["filter"] = reason
		}
		events = append(events, turn...)
	}
	r := summarizeExperience(events, 0, time.Unix(10, 0), nil)
	if r.attempts != 5 || r.success != 4 || r.suppressed != 6 || r.fallback != 1 || r.failed != 1 || r.suggestions != 1 || r.handed != 1 ||
		r.filters["before/v1"]["silence/none"] != 1 || r.filters["after/2"]["pass"] != 1 ||
		r.filters["after/unversioned"]["stale"] != 1 || r.filters["after/unversioned"]["content/too_long"] != 1 ||
		r.filters["after/unversioned"]["runtime/no_assistant"] != 1 || r.filters["after/unversioned"]["failure/api_error"] != 1 {
		t.Fatalf("stats %+v", r)
	}
	if len(r.errors) != 4 {
		t.Errorf("unexpected failures %v", r.errors)
	}
	for _, key := range []string{"fallback/HTTP_429", "fallback/timeout", "api_error/HTTP_503", "api_error/timeout"} {
		if r.errors[key] != 1 {
			t.Error(r.errors)
		}
	}
	for _, k := range []latencyKey{{"model_id", "a", "fallback"}, {"source@host", "test@ui", "fallback"}} {
		s := r.latency[k]
		if s == nil || !slices.Equal(s.single, []int{0}) || !slices.Equal(s.total, []int{1500}) || !slices.Equal(s.estimated, []int{2000}) {
			t.Errorf("%v = %+v", k, s)
		}
	}
	failed := r.latency[latencyKey{"source@host", "test@ui", "api_error"}]
	if failed == nil || len(failed.single) != 0 || !slices.Equal(failed.estimated, []int{1000}) || r.latency[latencyKey{"model_id", "a", "api_error"}] != nil {
		t.Fatalf("api_error latency %+v", r.latency)
	}
	out := r.render(7, false)
	if strings.Contains(out, "private") || !strings.Contains(out, "1/4 (25.0%)") || !strings.Contains(out, "before/v1") {
		t.Fatal(out)
	}
}

func TestExperienceLatencyThreshold(t *testing.T) {
	var xs []int
	for i := 19; i >= 1; i-- {
		xs = append(xs, i)
	}
	if got := latencyCell(xs); got != "19/10/-" {
		t.Error(got)
	}
	if got := latencyCell(append(xs, 20)); got != "20/11/19" {
		t.Error(got)
	}
	if got := latencyCell(nil); got != "0/-/-" {
		t.Error(got)
	}
}

func TestExperienceHTMLPrivacy(t *testing.T) {
	events := experienceTurn("private-sid", "private-candidate", "private-input")
	events[0]["host"] = store.Record{"host": "/Users/private"}
	events[1]["model_id"] = "private-model"
	events[1]["filter_version"] = "<script>private-version</script>"
	events[1]["fallback_from"] = "private: HTTP 401: private-token"
	more := experienceTurn("more", "private", "private")
	more[1]["filter"] = "private-filter"
	r := summarizeExperience(append(events, more...), 0, time.Time{}, nil)
	a := store.App{Data: t.TempDir()}
	path := a.Path("report.html")
	if err := writeExperienceHTML(a, path, r.render(7, true)); err != nil {
		t.Fatal(err)
	}
	if err := writeExperienceHTML(a, path, "overwrite"); !os.IsExist(err) {
		t.Fatalf("existing path: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	for _, s := range []string{"private", "<script>", "/Users/", "overwrite"} {
		if strings.Contains(out, s) {
			t.Fatalf("leaked %s", s)
		}
	}
	for _, s := range []string{"HTTP_401", "&lt;10", "content/other", "version-", "1/1 (100.0%)"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %s", s)
		}
	}
}

func TestExperiencePromptTiming(t *testing.T) {
	for _, tc := range []struct {
		name, source             string
		host                     store.Record
		backfill                 bool
		ts, end                  float64
		unverified, late, timely int
	}{
		{"agy stop", "agy", store.Record{"harness_bin": "agy"}, true, 19.999, 20, 1, 0, 0},
		{"agy shutdown", "agy", store.Record{"harness_bin": "agy"}, false, 20, 0, 1, 0, 0},
		{"agy shim", "agy", store.Record{"harness_bin": "agy", "shim": true}, false, 12, 0, 0, 0, 1},
		{"adapter no start", "codex", nil, true, 19.999, 20, 1, 0, 0},
		{"agy no host metadata", "agy", nil, true, 12, 20, 1, 0, 0},
		{"incomplete backfill", "agy", nil, true, 12, 0, 1, 0, 0},
		{"adapter known start", "codex", nil, true, 12, 20, 0, 0, 1},
		{"adapter known late", "codex", nil, true, 10.5, 20, 0, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := experienceTurn("first", "continue", "continue")
			prompt := events[2]
			events[0]["source"], prompt["source"], prompt["host"] = tc.source, tc.source, tc.host
			prompt["ts"], prompt["late"] = tc.ts, tc.backfill
			if tc.end > 0 {
				events = append(events, store.Record{"kind": "stop", "source": tc.source, "stop_id": "second", "sid": "first", "ts": tc.end})
			}
			events = append(events, store.Record{"kind": "accepted", "stop_id": "first"})
			r := summarizeExperience(events, 0, time.Time{}, nil)
			if r.human != 1 || r.handed != 1 || r.accepted != 1 || r.unverified != tc.unverified || r.late != tc.late ||
				r.all.n != tc.timely || r.all.exact != tc.timely || r.input[0].accepted != tc.timely {
				t.Fatalf("timing %+v", r)
			}
			if prompt["ts"] != tc.ts || !strings.Contains(r.render(7, false), "unverified_timing") {
				t.Fatal("original timestamp changed or missing timing disclosure")
			}
		})
	}
}

func TestExperienceHTMLReservesStateBeforeCreation(t *testing.T) {
	a := store.App{Data: t.TempDir()}
	for _, name := range []string{"events.jsonl", "eval.jsonl", "config.json", "ignored.json", "daily_cap.json", "style_seed.json", "disabled", "notify", "EVENTS.JSONL"} {
		path := a.Data + string(filepath.Separator) + "." + string(filepath.Separator) + name
		if err := Experience(a, 7, time.Time{}, path); err == nil || !strings.Contains(err.Error(), "state file") {
			t.Fatalf("reserved name %s: %v", name, err)
		}
	}
	if entries, err := os.ReadDir(a.Data); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected writes %v, %v", entries, err)
	}
	if err := writeExperienceHTML(a, a.Path("summary.html"), "ok"); err != nil {
		t.Fatal(err)
	}
	t.Run("aliased directory", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "data")
		if err := os.Symlink(a.Data, link); err != nil {
			t.Skip(err)
		}
		if err := writeExperienceHTML(a, filepath.Join(link, "events.jsonl"), "invalid"); err == nil {
			t.Fatal("state file created via symlink")
		}
	})
}
