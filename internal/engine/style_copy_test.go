package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	foreignSample = "给 mygo 的 PR 包含什么，顺便把 fix/macos-scroll-latency 收起来"
	gameTurn      = "<turn>\nUSER: 把最新安装包用 astrbot 帮我放到帕鲁之家的群文件里可以吗\nAGENT: 已上传成功：杀戮尖塔2云联机-v0.1.15-cloud.10.apk\n</turn>"
)

func TestIsStyleSampleCopy(t *testing.T) {
	samples := []string{"继续", foreignSample, "再扫描一下除了这些问题还有什么你认为需要更改的问题 /swarm", "修吧，修好也写回 Git", "部署到 /srv/sts2 吧", "push 并开 PR", "iphone 能补上吗", "提交，推到 fork 开 PR，CI 过了就合", "配一下 m4 的 recall opendal 远端"}
	cases := []struct {
		name, text, grounding string
		want                  bool
	}{
		{"foreign branch request in an unrelated session", foreignSample, gameTurn, true},
		{"copy ignores case and spacing", "给 MyGo 的 PR 包含什么，顺便把  fix/macos-scroll-latency 收起来", gameTurn, true},
		{"one foreign identifier is enough", "配一下 m4 的 recall opendal 远端", "USER: 看下 recall 的配置", true},
		{"generic go-ahead without identifiers", "继续", gameTurn, false},
		{"only generic workflow words", "push 并开 PR", gameTurn, false},
		{"generic words with fork and CI", "提交，推到 fork 开 PR，CI 过了就合", gameTurn, false},
		{"identifiers grounded in this session", foreignSample, "USER: mygo 那个 fix/macos-scroll-latency 分支还在吗", false},
		{"grounding is case-insensitive", "iphone 能补上吗", "AGENT: Android 版已发布，iPhone 还没做", false},
		{"not a copy of any sample", "用 mygo 的新版本重新编译一下", gameTurn, false},
		{"no samples", foreignSample, gameTurn, false},
		{"slash commands are the user's own tooling", "再扫描一下除了这些问题还有什么你认为需要更改的问题 /swarm", gameTurn, false},
		{"git is generic", "修吧，修好也写回 Git", gameTurn, false},
		{"a path segment is still an identifier", "部署到 /srv/sts2 吧", gameTurn, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := samples
			if tc.name == "no samples" {
				s = nil
			}
			if got := isStyleSampleCopy(tc.text, s, tc.grounding); got != tc.want {
				t.Fatalf("isStyleSampleCopy(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestGroundingTextExcludesStyleSamples(t *testing.T) {
	parts := contextParts{
		CacheBlocks: []string{"<style_samples note=\"x\">\n" + foreignSample + "\n</style_samples>", gameTurn},
		Dynamic:     "<git_status>\n## main\n</git_status>",
	}
	got := parts.groundingText("final answer")
	if strings.Contains(got, "mygo") || !strings.Contains(got, "帕鲁之家") || !strings.Contains(got, "## main") || !strings.Contains(got, "final answer") {
		t.Fatalf("grounding text:\n%s", got)
	}
}

func TestBuildContextPartsKeepsRenderedStyleSamples(t *testing.T) {
	day := localDayStart(float64(time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local).Unix()))
	var events []store.Record
	for i, p := range []string{"继续", "合吧", foreignSample, "走 PR 补 CHANGELOG 发个 tag 吧", "ok", "重启 paseo 吧"} {
		events = append(events, store.Record{"kind": "prompt", "source": "agy", "sid": "other", "ts": day - 3600 + float64(i), "prompt": p})
	}
	stop := store.Record{"kind": "stop", "source": "agy", "sid": "game", "ts": day + 600, "stop_id": "s1", "assistant": "已上传成功"}
	events = append(events,
		store.Record{"kind": "prompt", "source": "agy", "sid": "game", "ts": day + 500, "prompt": "把最新安装包放到群文件里"},
		stop)
	parts := buildContextPartsEntries(stop, nil, nil, events, nil, nil, "", nil, nil, false)
	if !slices.Contains(parts.StyleSamples, foreignSample) {
		t.Fatalf("StyleSamples = %q, want it to include the rendered sample", parts.StyleSamples)
	}
	if !strings.Contains(parts.CacheBlocks[0], strings.Join(parts.StyleSamples, "\n")) {
		t.Fatalf("StyleSamples differ from the rendered block:\n%s", parts.CacheBlocks[0])
	}
	if strings.Contains(parts.groundingText(""), "mygo") {
		t.Fatal("grounding text leaked the style samples")
	}
}

func TestPredictFiltersStyleSampleCopy(t *testing.T) {
	parts := contextParts{
		CacheBlocks:  []string{"<style_samples note=\"x\">\n继续\n" + foreignSample + "\n</style_samples>", gameTurn},
		Dynamic:      "Reply with <next>…</next> only.",
		StyleSamples: []string{"继续", foreignSample},
	}
	for _, tc := range []struct{ reply, wantFilter string }{
		{foreignSample, "style_copy"},
		{"继续", ""},
		{"群里的人能下载了吗", ""},
	} {
		t.Run(tc.reply, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"model":"stub","content":[{"type":"text","text":%q}],"stop_reason":"end_turn"}`, "<next>"+tc.reply+"</next>")
			}))
			defer srv.Close()
			t.Setenv("NEXT_PROMPT_BASE_URL", srv.URL)
			t.Setenv("NEXT_PROMPT_TOKEN", "fixture")
			rec := PredictWithCache(context.Background(), parts, "", "已上传成功", []string{"stub"}, store.Configuration{}, 5*time.Second, 1)
			if got := store.Str(rec["filter"]); got != tc.wantFilter {
				t.Fatalf("filter = %q, want %q (rec=%+v)", got, tc.wantFilter, rec)
			}
			if rec["text"] != tc.reply {
				t.Fatalf("text = %#v, want the model reply kept for evaluation", rec["text"])
			}
		})
	}
}
