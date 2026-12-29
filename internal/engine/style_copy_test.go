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
	samples := []string{
		"继续",
		foreignSample,
		"再扫描一下除了这些问题还有什么你认为需要更改的问题 /swarm",
		"修吧，修好也写回 Git",
		"部署到 /srv/sts2 吧",
		"push 并开 PR",
		"iphone 能补上吗",
		"提交，推到 fork 开 PR，CI 过了就合",
		"配一下 m4 的 recall opendal 远端",
		// Generic English workflow phrases & contractions (must stay allowed)
		"commit this",
		"Commit these.",
		"commit and create pr",
		"commit & push to main directly",
		"commit and push, watch CI",
		"commit and push those changes",
		"Yep",
		"Let's do it!",
		"Let’s try again",
		"commit then",
		"don't push yet",
		"we should've checked that",
		"we must've checked that",
		"wait for checks",
		"fix the failing tests",
		"make sure tests are passing",
		"fix merge conflicts",
		"run the tests locally",
		"commit the remaining changes",
		"ensure all tests pass",
		"fix the test failures",
		"commit the requested changes",
		"PRをready for reviewにして",
		"yes, plan and implement it.",
		"Yes do the vercel link + env setup including 1-3.",
		"Review your changes to find potential issues",
		"OK, NOW AUDIT THE CHANGES YOU MADE, FIND ERRORS IF ANY",
		"proceed",
		"ship it",
		"lgtm",
		"undo that",
		"fix the commit's diff",
		"commit's.",
		"check PR's diff",
		"a's",
		"/swarm",
		"/swarm.",
		"/swarm，再扫描一下",
		"跑一下 /swarm吧",
		"/swarm，看下 mygo",
		"try the approach i want",
		" /swarm",
		"继续\t/swarm",
		"继续\u3000/swarm",
		"继续 /cmd55",
		"/plugin:cmd",
		"继续 /caveman:compress",
		"继续 /_plugin:2compress",
		// Foreign-identifier samples, numbered/milestone leaks, strong-syntax & contraction traps
		"check mygo's PR",
		"check 'mygo'",
		"check ‘mygo’",
		"foo.'s",
		"check foo/bar's diff",
		"check mygo's-branch",
		"check foo's.go",
		"check O'Reilly",
		"check users' diff",
		"check don's branch",
		"deploy haven",
		"检查 ./cleanup",
		"run ./test",
		"delete ./go",
		"delete ./next",
		"delete ./test",
		"删除 ./_debug",
		"跑 ./scripts/build.sh",
		"跑 ./e2e.sh",
		"看下 ./docs/plan.md",
		"看下 ../mygo/README.md",
		"删除 ./config.yaml",
		"删除 ./.env",
		"删除 ../config.yaml",
		"删除 ../.env",
		"发给 @Will",
		"send to @Li",
		"send to @Next",
		"send to @User",
		"check @Li's PR",
		"run root@main",
		"用 `just` 跑测试",
		"使用 `uv` 安装",
		"切到 cleanup 分支",
		"切到 debug 分支",
		"切到 clean 分支",
		"切到 publish 分支",
		"切到 amend 分支",
		"切到 main 分支",
		"推到 dev 分支",
		"推送到 dev 分支吧",
		"基于 dev 分支新建一个",
		"推到 feat/x 分支",
		"合并到 develop 分支",
		"合并 debug 分支",
		"推到 `debug` 分支",
		"推到 PR 分支",
		"push 分支并开 PR",
		"rebase 分支再合并",
		"merge 分支",
		"合并 PR 分支",
		"deploy to testing",
		"重启 VS Code",
		"revert PR #741",
		"revert PR 7",
		"revert PR 3",
		"把 PR 7 分配给我",
		"把 PR 75 分配给我",
		"把 PR 7 分成两个提交",
		"检查 PR 7 遍历目录的逻辑",
		"检查 PR 75 遍历目录的逻辑",
		"检查 PR 7 轮换密钥的逻辑",
		"merge PR 7",
		"merge PR 1",
		"rerun PR 7 checks",
		"review PR 7 files",
		"合并 PR 7 分支",
		"rerun PR 75 checks",
		"close issue 7",
		"fix bug 7",
		"check ticket 7",
		"merge mr 7",
		"merge PR 75",
		"merge PR 7,8",
		"合并 PR 7",
		"合并 PR 75",
		"合并 75",
		"merge PR #7 and 8",
		"合并 PR #7、8",
		"合并 PR #7，8，9",
		"merge PR #7,8",
		"merge PR #7, 8 now",
		"merge PR #7 and 8 if tests pass",
		"merge PR #7 and 8 when checks pass",
		"merge PR #7 and 8 once checks pass",
		"merge PRs 7 and 8 if tests pass",
		"check if PRs 7 and 8 build packages",
		"check if PRs 7 and 8 build packages, no changes",
		"check if PRs 7 and 8 build packages, no edits",
		"check if PRs 7 and 8 build packages, no need to merge",
		"verify PRs 7 and 8 build packages correctly",
		"check if PRs 7 and 8 test changes correctly",
		"check if PRs 7 and 1 build cleanly",
		"合并 PR 1",
		"merge PR #7 and 75",
		"merge PR 8",
		"合并 PR 8",
		"合并 PRs 7 8",
		"合并 PRs 7,123",
		"合并 PRs 7、8",
		"合并 PRs 7，8",
		"合并 PR 7 和 8",
		"PR 10 分钟后合",
		"复现 bug 7",
		"复现 bug 10 次",
		"复现 bug 10 次看结果",
		"merge #14 and #15",
		"do we have any update for 3.1.2",
		"发 v0.3 吧",
		"改成 1000",
		"revert commit ae8bab36",
		"revert commit 12345ab",
		"回退 commit 123abc",
		"再跑 10 次",
		"再跑 10 次测试",
		"再跑 10 次看结果",
		"再跑 10 次试试",
		"跑 10 轮测试",
		"跑 20 轮对比一下",
		"跑 100 局验证",
		"再试 10 次确认一下",
		"run it 10 times",
		"wait 10 mins",
		"wait 10 hours",
		"go to 100 percent",
		"等 30 秒再试",
		"等 10 分再试",
		"等 10 分就行",
		"再等 10 分",
		"等 1.5 小时",
		"覆盖率到 99.5%",
		"开 10 并发",
		"跑 20 步",
		"提高 10 倍",
		"跑 50 题",
		"保留 30 行",
		"跑 100 局",
		"让 CI 跑到 100%",
		"use 8080 instead",
		"use 8080.",
		"用 123 端口",
		"use approach a",
		"use approach I",
		"用 approach a",
		"用 approach 2",
		"用 approach b",
		"继续 phase 2",
		"继续 Phase 2",
		"继续 Phase 3",
		"继续 Phase 1-3",
		"继续 Phases 1-3",
		"继续 Phase 11",
		"继续 Phases 1 and 2",
		"继续 Phase A and B tests",
		"继续 Phases 1 and 2 tests",
		"继续 Phase A",
		"继续 Phase N",
		"继续 Phase D",
		"stage a commit",
		"继续 Stage A",
		"做 step 3",
		"继续 Phase G",
		"继续 Phase I",
		"继续 Phase Z",
		"继续 phase 2.1",
		"继续 stage 2",
		"继续 slice b",
		"关闭 issue 7",
		"check ‘mygo’.",
		"推送到clawteam.io",
		"commit and update @CHANGELOG.md",
		"commit and update /CHANGELOG.md",
		"edit /README.md",
		"更新内容同步到readme",
		"deploy to vercel",
		"restart docker and retry",
		"deploy to prod",
		"deploy to stage",
		"push to staging",
		"Let's move on to Phase G",
		"Let's move on to Step 3",
		"Let's move on to Part B",
		"重启 stash",
		"Switch 上能玩吗",
		"发到 LINE 群里",
		"修一下 detail 页面",
		"修一下 list 翻页",
		"check the dashboard",
		"restart the server",
		"fix auth and push",
		"Let's do the deferred minors while I read the code",
		"use the brainstorm document about startup draft",
		"still takes 200 ms which is weird.",
		"check all security vulnerabilities",
		"update the docs and commit",
		"check the config",
		"部署到/srv/sts2",
		"./foo",
		"../bar",
		"../repo",
		"//foo",
		"/a/b",
		"http://foo",
		"/:cmd",
		"/a/b:cmd",
		"部署到/plugin:cmd",
		"继续 /swarm...",
		"继续 /2026",
	}
	// Ungrounded Chinese turn containing none of the English words under test.
	ungroundedTurn := "<turn>\nUSER: 把界面改一下\nAGENT: 改好了。\n</turn>"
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
		{"slash command at start of string", "/swarm", ungroundedTurn, false},
		{"slash command with single trailing period", "/swarm.", ungroundedTurn, false},
		{"slash command followed immediately by Chinese punctuation", "/swarm，再扫描一下", ungroundedTurn, false},
		{"slash command followed immediately by Chinese particle", "跑一下 /swarm吧", ungroundedTurn, false},
		{"slash command followed by Chinese and foreign identifier stays blocked", "/swarm，看下 mygo", ungroundedTurn, true},
		{"pronoun i after approach is not treated as milestone", "try the approach i want", ungroundedTurn, false},
		{"slash command after leading space", " /swarm", ungroundedTurn, false},
		{"slash command preceded by tab", "继续\t/swarm", ungroundedTurn, false},
		{"slash command preceded by fullwidth space", "继续\u3000/swarm", ungroundedTurn, false},
		{"slash command with digits is not treated as numbered ref", "继续 /cmd55", ungroundedTurn, false},
		{"namespaced slash command at start", "/plugin:cmd", ungroundedTurn, false},
		{"namespaced slash command after space", "继续 /caveman:compress", ungroundedTurn, false},
		{"namespaced slash command with underscore and digit", "继续 /_plugin:2compress", ungroundedTurn, false},
		{"git is generic", "修吧，修好也写回 Git", gameTurn, false},
		{"a path segment is still an identifier", "部署到 /srv/sts2 吧", gameTurn, true},
		{"path without leading space stays blocked", "部署到/srv/sts2", ungroundedTurn, true},
		{"root filename after slash is not a slash command", "commit and update /CHANGELOG.md", ungroundedTurn, true},
		{"root readme path after slash is blocked", "edit /README.md", ungroundedTurn, true},
		{"relative dot-slash path stays blocked", "./foo", ungroundedTurn, true},
		{"relative parent path stays blocked", "../bar", ungroundedTurn, true},
		{"relative parent repo path stays blocked", "../repo", ungroundedTurn, true},
		{"double-slash path stays blocked", "//foo", ungroundedTurn, true},
		{"multi-segment root path stays blocked", "/a/b", ungroundedTurn, true},
		{"url stays blocked", "http://foo", ungroundedTurn, true},
		{"empty slash namespace stays blocked", "/:cmd", ungroundedTurn, true},
		{"multi-segment path with colon stays blocked", "/a/b:cmd", ungroundedTurn, true},
		{"namespaced slash without leading space stays blocked", "部署到/plugin:cmd", ungroundedTurn, true},
		{"slash command with ellipsis stays blocked", "继续 /swarm...", ungroundedTurn, true},
		{"pure numeric slash path stays blocked", "继续 /2026", ungroundedTurn, true},

		// Generic English workflow phrases & contractions must not false-positive
		{"commit this", "commit this", ungroundedTurn, false},
		{"commit these with trailing period", "Commit these.", ungroundedTurn, false},
		{"commit and create pr", "commit and create pr", ungroundedTurn, false},
		{"commit and push to main directly", "commit & push to main directly", ungroundedTurn, false},
		{"commit and push watch CI", "commit and push, watch CI", ungroundedTurn, false},
		{"commit and push those changes", "commit and push those changes", ungroundedTurn, false},
		{"single-word yep", "Yep", ungroundedTurn, false},
		{"single-word proceed", "proceed", ungroundedTurn, false},
		{"ship it", "ship it", ungroundedTurn, false},
		{"lgtm", "lgtm", ungroundedTurn, false},
		{"undo that", "undo that", ungroundedTurn, false},
		{"contraction let's do it", "Let's do it!", ungroundedTurn, false},
		{"curly apostrophe contraction matches straight sample", "Let’s do it!", ungroundedTurn, false},
		{"straight apostrophe contraction matches curly sample", "Let's try again", ungroundedTurn, false},
		{"commit then", "commit then", ungroundedTurn, false},
		{"negative contraction don't push yet", "don't push yet", ungroundedTurn, false},
		{"curly right apostrophe negative contraction", "don’t push yet", ungroundedTurn, false},
		{"curly left apostrophe negative contraction", "don‘t push yet", ungroundedTurn, false},
		{"contraction should've", "we should've checked that", ungroundedTurn, false},
		{"contraction must've", "we must've checked that", ungroundedTurn, false},
		{"wait for checks", "wait for checks", ungroundedTurn, false},
		{"fix the failing tests", "fix the failing tests", ungroundedTurn, false},
		{"make sure tests are passing", "make sure tests are passing", ungroundedTurn, false},
		{"fix merge conflicts", "fix merge conflicts", ungroundedTurn, false},
		{"run the tests locally", "run the tests locally", ungroundedTurn, false},
		{"commit the remaining changes", "commit the remaining changes", ungroundedTurn, false},
		{"ensure all tests pass", "ensure all tests pass", ungroundedTurn, false},
		{"fix the test failures", "fix the test failures", ungroundedTurn, false},
		{"commit the requested changes", "commit the requested changes", ungroundedTurn, false},
		{"japanese with ready for review", "PRをready for reviewにして", ungroundedTurn, false},
		{"plan and implement", "yes, plan and implement it.", ungroundedTurn, false},
		{"grounded domain words with preposition including", "Yes do the vercel link + env setup including 1-3.", "AGENT: Ready for the vercel link and env setup steps 1-3.", false},
		{"generic code review prompt", "Review your changes to find potential issues", ungroundedTurn, false},
		{"generic audit changes prompt", "OK, NOW AUDIT THE CHANGES YOU MADE, FIND ERRORS IF ANY", ungroundedTurn, false},
		{"possessive on generic workflow word", "fix the commit's diff", ungroundedTurn, false},
		{"possessive with trailing period", "commit's.", ungroundedTurn, false},
		{"possessive on two-letter acronym", "check PR's diff", ungroundedTurn, false},
		{"possessive on single-letter stem", "a's", ungroundedTurn, false},
		{"possessive on grounded foreign identifier", "check mygo's PR", "USER: 看下 mygo 的状态", false},
		{"curly right possessive on grounded foreign identifier", "check mygo’s PR", "USER: 看下 mygo 的状态", false},
		{"curly left possessive on grounded foreign identifier", "check mygo‘s PR", "USER: 看下 mygo 的状态", false},
		{"possessive on grounded slash identifier", "check foo/bar's diff", "USER: 看下 foo/bar 分支", false},
		{"apostrophe surname grounded via curly apostrophe", "check O'Reilly", "USER: 看下 O’Reilly 文档", false},
		{"single-quoted grounded foreign identifier", "check 'mygo'", "USER: 看下 mygo 的状态", false},

		// Grounded numbered refs, milestones, and strong-syntax identifiers must be allowed
		{"milestone phase G grounded", "Let's move on to Phase G", "AGENT: Ready to start Phase G.", false},
		{"milestone phase G grounded via fullwidth space", "继续 Phase G", "Phase\u3000G 已完成", false},
		{"milestone approach a grounded via lettered list", "用 approach a", "Two approaches:\nA) rewrite the parser\nB) patch it\nWhich approach?", false},
		{"milestone approach 2 grounded via numbered list", "用 approach 2", "There are two approaches:\n1. rewrite\n2. patch\nWhich one?", false},
		{"milestone approach b grounded via markdown bold", "用 approach b", "Approach **A** or approach **B**?", false},
		{"milestone approach b grounded across indented continuation line", "用 approach b", "Two approaches:\nA) rewrite\n   needs a new parser\nB) patch", false},
		{"milestone phase 2 grounded via range", "继续 phase 2", "Phases 1-3 are planned. Phase 1 is done.", false},
		{"two-digit milestone phase 11 grounded via range", "继续 Phase 11", "Phases 10-12 are planned.", false},
		{"milestone phase 2 grounded via conjunction", "继续 phase 2", "Phases 1 and 2 are done.", false},
		{"milestone phase 2 grounded before both build verb", "继续 phase 2", "Phase 1 and 2 both build", false},
		{"milestone phase 2 grounded via comma list", "继续 phase 2", "Phases 1, 2, 3 are planned.", false},
		{"milestone phase 2 grounded via slash list", "继续 phase 2", "Phase 1/2/3 ready.", false},
		{"milestone phase 2 grounded via hyphenated heading", "继续 phase 2", "## Phase-2 ready", false},
		{"milestone stage A grounded via prose sentence", "继续 Stage A", "Stage A is ready.", false},
		{"milestone stage A grounded via has been completed", "继续 Stage A", "Stage A has been completed.", false},
		{"milestone stage A grounded via was completed", "继续 Stage A", "Stage A was completed.", false},
		{"milestone approach I grounded via prose sentence", "use approach I", "Approach I is ready.", false},
		{"milestone approach I grounded via third-person verb uses", "use approach I", "Approach I uses a local cache.", false},
		{"milestone step 3 grounded via numbered list", "做 step 3", "Remaining steps:\n1. a\n2. b\n3. c", false},
		{"prose stage a commit with grounded stage not treated as milestone", "stage a commit", "nothing is staged", false},
		{"curly quoted identifier with trailing period grounded", "check ‘mygo’.", "mygo repo", false},
		{"version 3.1.2 grounded", "do we have any update for 3.1.2", "AGENT: Release 3.1.2 is queued.", false},
		{"version v0.3 grounded via v0.3.0", "发 v0.3 吧", "准备发 v0.3.0 了", false},
		{"number 1000 grounded via comma 1,000", "改成 1000", "Currently set to 1,000 items.", false},
		{"short sha ae8bab36 grounded via longer sha", "revert commit ae8bab36", "HEAD is ae8bab3679f0", false},
		{"ordinary count 10 times allowed ungrounded", "再跑 10 次", ungroundedTurn, false},
		{"ordinary count 10 tests allowed ungrounded", "再跑 10 次测试", ungroundedTurn, false},
		{"ordinary count 10 times check result allowed ungrounded", "再跑 10 次看结果", ungroundedTurn, false},
		{"ordinary count 10 times try allowed ungrounded", "再跑 10 次试试", ungroundedTurn, false},
		{"ordinary count 10 rounds test allowed ungrounded", "跑 10 轮测试", ungroundedTurn, false},
		{"ordinary count 20 rounds compare allowed ungrounded", "跑 20 轮对比一下", ungroundedTurn, false},
		{"ordinary count 100 games verify allowed ungrounded", "跑 100 局验证", ungroundedTurn, false},
		{"ordinary count 10 retries confirm allowed ungrounded", "再试 10 次确认一下", ungroundedTurn, false},
		{"ordinary English count 10 times allowed ungrounded", "run it 10 times", ungroundedTurn, false},
		{"ordinary English duration 10 mins allowed ungrounded", "wait 10 mins", ungroundedTurn, false},
		{"ordinary English duration 10 hours allowed ungrounded", "wait 10 hours", ungroundedTurn, false},
		{"ordinary English percentage 100 percent allowed ungrounded", "go to 100 percent", ungroundedTurn, false},
		{"PR followed by duration 10 minutes not treated as PR ref", "PR 10 分钟后合", ungroundedTurn, false},
		{"bug followed by iteration count 10 times not treated as bug ref", "复现 bug 10 次", ungroundedTurn, false},
		{"bug followed by iteration count 10 times check result allowed", "复现 bug 10 次看结果", ungroundedTurn, false},
		{"ordinary duration 30 seconds allowed ungrounded", "等 30 秒再试", ungroundedTurn, false},
		{"ordinary duration 10 minutes short form allowed ungrounded", "等 10 分再试", ungroundedTurn, false},
		{"ordinary duration 10 minutes ok allowed ungrounded", "等 10 分就行", ungroundedTurn, false},
		{"ordinary duration trailing 10 minutes short form allowed ungrounded", "再等 10 分", ungroundedTurn, false},
		{"ordinary decimal duration 1.5 hours allowed ungrounded", "等 1.5 小时", ungroundedTurn, false},
		{"ordinary decimal percentage 99.5% allowed ungrounded", "覆盖率到 99.5%", ungroundedTurn, false},
		{"ordinary count 10 concurrency allowed ungrounded", "开 10 并发", ungroundedTurn, false},
		{"ordinary count 20 steps allowed ungrounded", "跑 20 步", ungroundedTurn, false},
		{"ordinary count 10x allowed ungrounded", "提高 10 倍", ungroundedTurn, false},
		{"ordinary count 50 items allowed ungrounded", "跑 50 题", ungroundedTurn, false},
		{"ordinary count 30 lines allowed ungrounded", "保留 30 行", ungroundedTurn, false},
		{"ordinary count 100 games allowed ungrounded", "跑 100 局", ungroundedTurn, false},
		{"ordinary percentage 100% allowed ungrounded", "让 CI 跑到 100%", ungroundedTurn, false},
		{"port 8080 grounded", "use 8080 instead", "AGENT: Listening on :8080.", false},
		{"issue numbers grounded via pull URLs", "merge #14 and #15", "AGENT: Opened /pull/14 and PR 15.", false},
		{"gitlab MR grounded via merge_requests URL", "merge mr 7", "https://gitlab.example.com/team/mygo/-/merge_requests/7", false},
		{"PR number grounded via hash", "merge PR 75", "AGENT: Checks passed on #75.", false},
		{"bare number grounded via PR #75", "合并 75", "AGENT: Created PR #75.", false},
		{"PR number grounded via bold markdown", "合并 PR 75", "PR **75** ready.", false},
		{"PR number grounded via hyphen", "合并 PR 75", "PR-75 ready.", false},
		{"PR number grounded via compact form", "合并 PR 75", "PR75 ready.", false},
		{"PR number grounded via colon", "合并 PR 75", "PR: 75 ready.", false},
		{"PR number grounded before checks", "合并 PR 75", "PR 75 checks passed.", false},
		{"PR number grounded before tests", "合并 PR 75", "PR 75 tests are green.", false},
		{"PR number grounded before Chinese branch word", "合并 PR 75", "PR 75 分支已更新", false},
		{"PR number grounded before Chinese analysis verb", "合并 PR 75", "PR 75 分析完成", false},
		{"PR number grounded before Chinese secondary adj", "合并 PR 75", "PR 75 次要问题已修", false},
		{"PR number grounded before Chinese traverse verb", "合并 PR 75", "PR 75 遍历了整个目录。", false},
		{"PR number grounded before Chinese native adj", "合并 PR 75", "PR 75 天然支持该模式", false},
		{"PR number grounded before Chinese split verb", "合并 PR 7", "PR 7 分成两个提交了", false},
		{"PR number grounded before Chinese counter", "合并 PR 75", "PR 75 个检查都过了", false},
		{"merge PR 7 grounded before checks passed", "merge PR 7", "PR 7 checks passed.", false},
		{"merge PR 8 grounded via mixed #7 and 8 list", "merge PR 8", "PR #7 and 8 are ready.", false},
		{"merge PR 8 grounded via mixed #7, 8 list", "merge PR 8", "PR #7, 8 are ready.", false},
		{"merge PR 8 grounded via Chinese fullwidth #7，8 list", "合并 PR 8", "PR #7，8 都好了", false},
		{"merge PR 8 grounded before build verb", "合并 PR 8", "PR #7 and 8 build cleanly", false},
		{"merge PR 8 grounded before change verb", "合并 PR 8", "PRs 7, 8 change configs", false},
		{"merge PR 8 grounded before fix tests verb", "合并 PR 8", "PR #7, 8 fix tests", false},
		{"merge PR 8 grounded before build files correctly", "合并 PR 8", "PR #7, 8 build files correctly", false},
		{"merge PR 8 grounded before test cleanly verb", "合并 PR 8", "PR #7 and 8 test cleanly", false},
		{"merge PR 1 grounded before change configs verb", "合并 PR 1", "PRs 8 and 1 change configs", false},
		{"plural PRs grounded via hashes", "合并 PRs 7 8", "Merged #7 and #8.", false},
		{"plural comma PRs 7,123 grounded via hashes", "合并 PRs 7,123", "Merged #7 and #123.", false},
		{"single-digit PR grounded via hash", "revert PR 7", "AGENT: Merged #7 just now.", false},
		{"single-digit issue grounded", "close issue 7", "AGENT: Fixed issue 7.", false},
		{"exact full-line prompt grounded verbatim", "复现 bug 7", "复现 bug 7", false},
		{"default main branch allowed ungrounded", "切到 main 分支", ungroundedTurn, false},
		{"tracking branch dev grounded via git status upstream", "推到 dev 分支", "## dev...origin/dev [ahead 1]", false},
		{"tracking branch dev grounded with particle", "推送到 dev 分支吧", "## dev...origin/dev", false},
		{"tracking branch dev grounded for branch creation", "基于 dev 分支新建一个", "## dev...origin/dev", false},
		{"tracking slash branch feat/x grounded via git status upstream", "推到 feat/x 分支", "## feat/x...origin/feat/x", false},
		{"branch develop grounded via origin/develop", "合并到 develop 分支", "已推送到 origin/develop", false},
		{"generic PR branch target allowed", "推到 PR 分支", ungroundedTurn, false},
		{"verb push before branch allowed", "push 分支并开 PR", "已提交到 feat/x，还没推送", false},
		{"verb rebase before branch allowed", "rebase 分支再合并", ungroundedTurn, false},
		{"verb merge before branch allowed", "merge 分支", ungroundedTurn, false},
		{"generic PR before branch allowed", "合并 PR 分支", ungroundedTurn, false},
		{"relative path ./test grounded", "run ./test", "AGENT: Created ./test script.", false},
		{"short relative path ./go grounded", "delete ./go", "AGENT: Removed ./go helper.", false},
		{"multi-segment relative path grounded without ./", "跑 ./scripts/build.sh", "新增了 scripts/build.sh", false},
		{"multi-segment relative path grounded via absolute path", "跑 ./scripts/build.sh", "新增了 /Users/k/proj/scripts/build.sh", false},
		{"multi-segment relative path grounded via file URL", "跑 ./scripts/build.sh", "See file:///Users/k/proj/scripts/build.sh", false},
		{"multi-segment relative path grounded via home dir tilde", "跑 ./scripts/build.sh", "新增了 ~/proj/scripts/build.sh", false},
		{"extension relative path grounded without ./", "跑 ./e2e.sh", "新增了 `e2e.sh`", false},
		{"docs relative path grounded via git status", "看下 ./docs/plan.md", "## main\n M docs/plan.md", false},
		{"parent relative path grounded when ../ path appears", "看下 ../mygo/README.md", "改了 ../mygo/README.md", false},
		{"mention @Will grounded", "发给 @Will", "AGENT: Assigned to @Will.", false},
		{"short mention @Li grounded", "send to @Li", "AGENT: Pinged @Li on Slack.", false},
		{"short mention possessive @Li's grounded", "check @Li's PR", "AGENT: Reviewing Li's changes.", false},
		{"backticked tool grounded", "用 `just` 跑测试", "AGENT: Added a justfile for `just`.", false},
		{"short backticked tool uv grounded", "使用 `uv` 安装", "AGENT: Switched packaging to `uv`.", false},

		// Genuine cross-session leaks, strong-syntax traps, numbered/milestone leaks & contraction-stem traps
		{"possessive on ungrounded foreign identifier", "check mygo's PR", ungroundedTurn, true},
		{"curly right possessive on ungrounded foreign identifier", "check mygo’s PR", ungroundedTurn, true},
		{"curly left possessive on ungrounded foreign identifier", "check mygo‘s PR", ungroundedTurn, true},
		{"possessive on ungrounded slash identifier", "check foo/bar's diff", ungroundedTurn, true},
		{"hyphenated possessive not truncated to grounded stem", "check mygo's-branch", "USER: check mygo", true},
		{"hyphenated possessive not fooled by grounded possessive", "check mygo’s-branch", "mygo’s tests passed.", true},
		{"filename possessive not truncated to grounded stem", "check foo's.go", "USER: check foo", true},
		{"filename possessive not fooled by grounded possessive", "check foo’s.go", "foo's tests passed.", true},
		{"dotted possessive foreign identifier", "foo.'s", ungroundedTurn, true},
		{"ungrounded apostrophe surname", "check O'Reilly", ungroundedTurn, true},
		{"plural possessive ungrounded noun", "check users' diff", ungroundedTurn, true},
		{"single-quoted ungrounded foreign identifier", "check 'mygo'", ungroundedTurn, true},
		{"curly-quoted ungrounded foreign identifier", "check ‘mygo’", ungroundedTurn, true},
		{"contraction fix does not whitelist stem don", "check don's branch", ungroundedTurn, true},
		{"contraction fix does not whitelist stem haven", "deploy haven", ungroundedTurn, true},
		{"relative path ./cleanup stays blocked", "检查 ./cleanup", ungroundedTurn, true},
		{"relative path ./_debug with leading underscore stays blocked", "删除 ./_debug", ungroundedTurn, true},
		{"relative path ./test bypasses generic word when ungrounded", "run ./test", ungroundedTurn, true},
		{"relative path ./test not fooled by plural tests", "run ./test", "All tests passed.", true},
		{"relative path ./test not fooled by ./test.go", "delete ./test", "Created ./test.go", true},
		{"short relative path ./go bypasses length skip when ungrounded", "delete ./go", ungroundedTurn, true},
		{"short relative path ./go not fooled by good", "delete ./go", "Looks good.", true},
		{"short relative path ./go not fooled by ../go", "delete ./go", "Only ../go exists.", true},
		{"cwd config path not fooled by parent ../config.yaml", "删除 ./config.yaml", "Only ../config.yaml exists.", true},
		{"cwd env path not fooled by parent ../.env", "删除 ./.env", "Only ../.env exists.", true},
		{"cwd config path not fooled by subdir backup/config.yaml", "删除 ./config.yaml", " M backup/config.yaml", true},
		{"cwd env path not fooled by subdir services/api/.env", "删除 ./.env", " M services/api/.env", true},
		{"parent config path not fooled by cwd config.yaml", "删除 ../config.yaml", " M config.yaml", true},
		{"parent env path not fooled by cwd .env", "删除 ../.env", " M .env", true},
		{"cwd multi-segment path not fooled by URL path", "跑 ./scripts/build.sh", "See https://example.com/scripts/build.sh", true},
		{"cwd multi-segment path not fooled by CJK relative dir", "跑 ./scripts/build.sh", "新增了 备份/scripts/build.sh", true},
		{"cwd multi-segment path not fooled by CJK URL path", "跑 ./scripts/build.sh", "See https://example.com/项目/scripts/build.sh", true},
		{"mention @Will bypasses generic word when ungrounded", "发给 @Will", ungroundedTurn, true},
		{"short mention @Li bypasses length skip when ungrounded", "send to @Li", ungroundedTurn, true},
		{"short mention @Li not fooled by Lint passed", "send to @Li", "Lint passed.", true},
		{"short mention possessive @Li's bypasses length skip when ungrounded", "check @Li's PR", ungroundedTurn, true},
		{"ssh host root@main stays blocked even when root is grounded", "run root@main", "logged in as root", true},
		{"backticked tool just bypasses generic word when ungrounded", "用 `just` 跑测试", ungroundedTurn, true},
		{"short backticked tool uv bypasses length skip when ungrounded", "使用 `uv` 安装", ungroundedTurn, true},
		{"short backticked tool uv not fooled by uvicorn", "使用 `uv` 安装", "Running uvicorn server.", true},
		{"branch cleanup stays blocked", "切到 cleanup 分支", ungroundedTurn, true},
		{"branch debug stays blocked", "切到 debug 分支", ungroundedTurn, true},
		{"branch debug not fooled by fix/debug-crash", "切到 debug 分支", "## fix/debug-crash", true},
		{"merge debug branch stays blocked", "合并 debug 分支", ungroundedTurn, true},
		{"backticked branch debug not fooled by fix/debug-crash", "推到 `debug` 分支", "## fix/debug-crash", true},
		{"branch clean stays blocked", "切到 clean 分支", ungroundedTurn, true},
		{"branch publish stays blocked", "切到 publish 分支", ungroundedTurn, true},
		{"branch amend stays blocked", "切到 amend 分支", ungroundedTurn, true},
		{"env testing stays blocked", "deploy to testing", ungroundedTurn, true},
		{"app VS Code stays blocked", "重启 VS Code", ungroundedTurn, true},
		{"ungrounded PR #741 stays blocked", "revert PR #741", ungroundedTurn, true},
		{"ungrounded single-digit PR 7 stays blocked", "revert PR 7", ungroundedTurn, true},
		{"PR 7 not fooled by semver v1.7.0", "revert PR 7", "当前版本是 v1.7.0", true},
		{"PR 7 not fooled by PR #8 comma 7 tests", "revert PR 7", "PR #8, 7 tests passed.", true},
		{"PR 7 not fooled by PR #8 and 7 tests", "revert PR 7", "PR #8 and 7 tests passed.", true},
		{"PR 7 not fooled by PR #8 and 7 failed tests", "merge PR 7", "PR #8 and 7 failed tests.", true},
		{"PR 7 not fooled by PR #8 comma 7 passed", "merge PR 7", "PR #8, 7 passed.", true},
		{"PR 7 not fooled by compact PR #8,7 passed 0 failed", "merge PR 7", "PR #8,7 passed, 0 failed.", true},
		{"PR 7 not fooled by compact PR #8,7 failed", "merge PR 7", "PR #8,7 failed.", true},
		{"PR 7 not fooled by PR #8 and 7 passed", "merge PR 7", "PR #8 and 7 passed.", true},
		{"PR 7 not fooled by PR #8 comma 7/7 checks passed", "merge PR 7", "PR #8, 7/7 checks passed.", true},
		{"PR 7 not fooled by PR #8 comma 7 CI checks passed", "merge PR 7", "PR #8, 7 CI checks passed.", true},
		{"PR 7 not fooled by PR #8 comma 7 unit tests passed", "merge PR 7", "PR #8, 7 unit tests passed.", true},
		{"PR 7 not fooled by PR #8 comma 7 changed files", "merge PR 7", "PR #8, 7 changed files.", true},
		{"PR 7 not fooled by PR #8 comma 7 comments resolved", "merge PR 7", "PR #8, 7 comments resolved.", true},
		{"PR 7 not fooled by PR #8 comma 7 test cases passed", "merge PR 7", "PR #8, 7 test cases passed.", true},
		{"PR 7 not fooled by PR #8 comma 7 test files changed", "merge PR 7", "PR #8, 7 test files changed.", true},
		{"PR 7 not fooled by PR #8 comma 7 build jobs failed", "merge PR 7", "PR #8, 7 build jobs failed.", true},
		{"PR 7 not fooled by PR #8 comma 7 tests run 0 failures", "merge PR 7", "PR #8, 7 tests run, 0 failures.", true},
		{"PR 7 not fooled by PR #8 comma 7 checks run on every push", "merge PR 7", "PR #8, 7 checks run on every push.", true},
		{"PR 7 not fooled by PR #8 comma 7 jobs run in parallel", "merge PR 7", "PR #8, 7 jobs run in parallel.", true},
		{"PR 7 not fooled by PR #8 comma 7 test cases 0 failures", "merge PR 7", "PR #8, 7 test cases, 0 failures.", true},
		{"PR 7 not fooled by PR #8 comma 7 test cases all passed", "merge PR 7", "PR #8, 7 test cases all passed.", true},
		{"PR 7 not fooled by PR #8 comma 7 test cases all pass", "merge PR 7", "PR #8, 7 test cases all pass", true},
		{"PR 7 not fooled by PR #8 comma 7 test files 3 docs", "merge PR 7", "PR #8, 7 test files, 3 docs", true},
		{"PR 7 not fooled by PR #8 comma 7 test cases no regressions", "merge PR 7", "PR #8, 7 test cases, no regressions.", true},
		{"PR 7 not fooled by PR #8 comma 7 test files no code changes", "merge PR 7", "PR #8, 7 test files, no code changes.", true},
		{"PR 1 not fooled by PR #8 comma 1 build failed", "merge PR 1", "PR #8, 1 build failed.", true},
		{"PR 1 not fooled by PR #8 comma 1 check no issues found", "merge PR 1", "PR #8, 1 check, no issues found.", true},
		{"PR 1 not fooled by PR #8 comma 1 test 0 failures", "merge PR 1", "PR #8, 1 test, 0 failures.", true},
		{"PR 1 not fooled by PR #8 comma 1 test no failures", "merge PR 1", "PR #8, 1 test, no failures.", true},
		{"PR 1 not fooled by PR #8 comma 1 check still pending", "merge PR 1", "PR #8, 1 check still pending.", true},
		{"PR 1 not fooled by PR #8 comma 1 build still running", "merge PR 1", "PR #8, 1 build still running.", true},
		{"PR 1 not fooled by PR #8 comma 1 run failed", "merge PR 1", "PR #8, 1 run failed.", true},
		{"PR 1 not fooled by PR #8 comma 1 change requested", "merge PR 1", "PR #8, 1 change requested.", true},
		{"PR 1 not fooled by PR #8 comma 1 CI build failed", "merge PR 1", "PR #8, 1 CI build failed.", true},
		{"PR 7 not fooled by PR #8 comma 7 of 7 checks passed", "merge PR 7", "PR #8, 7 of 7 checks passed.", true},
		{"PR 7 not fooled by PR #8 fullwidth comma 7 items passed", "合并 PR 7", "PR #8，7 项检查全部通过。", true},
		{"PR 7 not fooled by PR #8 fullwidth comma 7 days stale", "合并 PR 7", "PR #8，7 天未更新。", true},
		{"PR 7 not fooled by PR #8 fullwidth comma 7 seconds build", "合并 PR 7", "PR #8，7 秒完成构建。", true},
		{"PR 7 not fooled by PR #8 fullwidth comma 7 retries failed", "合并 PR 7", "PR #8，7 次重试均失败。", true},
		{"PR 7 not fooled by PR #8 fullwidth comma 7 review rounds done", "合并 PR 7", "PR #8，7 轮审查已完成。", true},
		{"PR 3 not fooled by PR #8 comma 3 reviewers approved", "revert PR 3", "PR #8, 3 reviewers approved", true},
		{"assign PR 7 to me blocked when only PR 8 grounded", "把 PR 7 分配给我", "PR 8 已完成。", true},
		{"assign PR 75 to me blocked when ungrounded", "把 PR 75 分配给我", "已完成。", true},
		{"split PR 7 into two commits blocked when ungrounded", "把 PR 7 分成两个提交", "已完成。", true},
		{"traverse PR 7 logic blocked when only PR 8 grounded", "检查 PR 7 遍历目录的逻辑", "仅 PR 8 已完成。", true},
		{"traverse PR 75 logic blocked when only PR 8 grounded", "检查 PR 75 遍历目录的逻辑", "仅 PR 8 已完成。", true},
		{"rotate PR 7 keys logic blocked when only PR 8 grounded", "检查 PR 7 轮换密钥的逻辑", "仅 PR 8 已完成。", true},
		{"PR 7 not fooled by PR #8 和 7 个测试", "revert PR 7", "PR #8 和 7 个测试已通过", true},
		{"PR 7 not fooled by PR 8 newline 7 tests", "revert PR 7", "PR 8\n7 tests passed.", true},
		{"rerun PR 7 checks blocked when only PR 8 checks failed", "rerun PR 7 checks", "PR 8 checks failed.", true},
		{"review PR 7 files blocked when ungrounded", "review PR 7 files", ungroundedTurn, true},
		{"merge PR 7 branch blocked when ungrounded", "合并 PR 7 分支", ungroundedTurn, true},
		{"rerun PR 75 checks not fooled by 75% coverage", "rerun PR 75 checks", "75% coverage", true},
		{"PR 7 not fooled by job id PR7f83a", "合并 PR 7", "PR7f83a is the job name.", true},
		{"PR 7 not forged across user-agent newline boundary", "merge PR 7", "USER: merge PR\nAGENT: 7 tests passed.", true},
		{"Chinese PR 7 not forged across user-agent newline boundary", "合并 PR 7", "USER: 合并 PR\nAGENT: 7 个检查全部通过。", true},
		{"bug 7 not fooled by quantity prefix 复现 bug 7 次", "复现 bug 7", "复现 bug 7 次，均失败。", true},
		{"PR 7 not fooled by duration prefix 合并 PR 7 分钟", "合并 PR 7", "合并 PR 7 分钟后再部署。", true},
		{"PR 7 not fooled by duration prefix merge PR 7 mins", "merge PR 7", "merge PR 7 mins later.", true},
		{"comma PR 7,8 blocked when only PR 7 grounded", "merge PR 7,8", "PR 7 done.", true},
		{"mixed #7 and 8 blocked when only PR #7 grounded", "merge PR #7 and 8", "PR #7 is ready.", true},
		{"mixed CJK #7、8 blocked when only PR #7 grounded", "合并 PR #7、8", "已创建 PR #7", true},
		{"mixed CJK fullwidth #7，8，9 blocked when only #7 grounded", "合并 PR #7，8，9", "已合并 #7", true},
		{"mixed CJK fullwidth #7，8，9 blocked when #9 ungrounded", "合并 PR #7，8，9", "已合并 #7 和 #8", true},
		{"mixed comma #7,8 blocked when only #7 grounded", "merge PR #7,8", "Merged #7.", true},
		{"mixed comma #7, 8 now blocked when only #7 grounded", "merge PR #7, 8 now", "Only #7 is ready.", true},
		{"mixed #7 and 8 if tests pass blocked when #8 ungrounded", "merge PR #7 and 8 if tests pass", "Merge #7 if tests pass.", true},
		{"mixed #7 and 8 when checks pass blocked when #8 ungrounded", "merge PR #7 and 8 when checks pass", "Merge #7 when checks pass.", true},
		{"mixed #7 and 8 once checks pass blocked when #8 ungrounded", "merge PR #7 and 8 once checks pass", "Merge #7 once checks pass.", true},
		{"plural PRs 7 and 8 if tests pass blocked when #8 ungrounded", "merge PRs 7 and 8 if tests pass", "Merge #7 if tests pass.", true},
		{"plural PRs 7 and 8 build packages blocked when #8 ungrounded", "check if PRs 7 and 8 build packages", "Check if PR #7 can build packages.", true},
		{"plural PRs 7 and 8 build packages no changes blocked when #8 ungrounded", "check if PRs 7 and 8 build packages, no changes", "Check if PR #7 can build packages.", true},
		{"plural PRs 7 and 8 build packages no edits blocked when #8 ungrounded", "check if PRs 7 and 8 build packages, no edits", "Check if PR #7 can build packages.", true},
		{"plural PRs 7 and 8 build packages no need to merge blocked when #8 ungrounded", "check if PRs 7 and 8 build packages, no need to merge", "Check if PR #7 can build packages.", true},
		{"plural PRs 7 and 8 build packages correctly blocked when #8 ungrounded", "verify PRs 7 and 8 build packages correctly", "Verify that PR #7 can build packages correctly.", true},
		{"plural PRs 7 and 8 test changes correctly blocked when #8 ungrounded", "check if PRs 7 and 8 test changes correctly", "Check if PR #7 can test changes correctly.", true},
		{"plural PRs 7 and 1 build cleanly blocked when #1 ungrounded", "check if PRs 7 and 1 build cleanly", "Check if PR #7 can build cleanly.", true},
		{"mixed #7 and 75 blocked when 75 is only coverage", "merge PR #7 and 75", "Merged #7 with 75% coverage.", true},
		{"ungrounded single-digit issue 7 stays blocked", "close issue 7", ungroundedTurn, true},
		{"issue 7 not fooled by 7 tests passed", "close issue 7", "7 tests passed.", true},
		{"issue 7 not fooled by Issue #8 comma 7 tests", "关闭 issue 7", "Issue #8, 7 tests passed.", true},
		{"issue with fullwidth space stays blocked", "关闭 issue\u30007", ungroundedTurn, true},
		{"ungrounded bug 7 stays blocked", "fix bug 7", ungroundedTurn, true},
		{"ungrounded ticket 7 stays blocked even when ticket is grounded", "check ticket 7", "check the ticket status", true},
		{"ungrounded mr 7 stays blocked", "merge mr 7", ungroundedTurn, true},
		{"ungrounded PR 75 stays blocked", "merge PR 75", ungroundedTurn, true},
		{"PR 75 not fooled by 75% coverage", "merge PR 75", "Coverage: 75%.", true},
		{"plural PRs 7 8 stays blocked when ungrounded", "合并 PRs 7 8", ungroundedTurn, true},
		{"plural comma PRs 7,123 not fooled by #7123", "合并 PRs 7,123", "Merged #7123.", true},
		{"plural PRs 7、8 blocked when only #7 grounded", "合并 PRs 7、8", "PR #7 merged.", true},
		{"plural fullwidth comma PRs 7，8 blocked when only #7 grounded", "合并 PRs 7，8", "Only #7 is ready.", true},
		{"conjunction PR 7 和 8 blocked when only #7 grounded", "合并 PR 7 和 8", "PR #7 merged.", true},
		{"ungrounded issue refs #14 #15 stay blocked", "merge #14 and #15", "AGENT: Opened PR #14 only.", true},
		{"ungrounded version 3.1.2 stays blocked", "do we have any update for 3.1.2", ungroundedTurn, true},
		{"ungrounded digit-leading sha 12345ab stays blocked", "revert commit 12345ab", ungroundedTurn, true},
		{"ungrounded digit-leading sha 123abc not fooled by 456abc", "回退 commit 123abc", "commit 456abc", true},
		{"ungrounded port 8080 stays blocked", "use 8080 instead", ungroundedTurn, true},
		{"ungrounded sentence-final port 8080. stays blocked", "use 8080.", ungroundedTurn, true},
		{"port 123 not fooled by comma-formatted 1,123", "用 123 端口", "Only 1,123 items.", true},
		{"ungrounded approach a stays blocked", "use approach a", ungroundedTurn, true},
		{"milestone phase G blocked when context only has phases and Phase 1", "Let's move on to Phase G", "AGENT: All 8 code phases are complete. Phase 1 is next.", true},
		{"milestone phase 2 not fooled by 2 tests failed after Phase 1", "继续 Phase 2", "Phase 1, 2 tests failed.", true},
		{"milestone phase 2 not fooled by 2 files changed after Phase 1", "继续 Phase 2", "Phase 1, 2 files changed.", true},
		{"milestone phase 2 not fooled by Chinese conjunction 2 tests after Phase 1", "继续 Phase 2", "修好了 Phase 1 和 2 个测试。", true},
		{"milestone phase 2 not fooled by and 2 other files after Phase 1", "继续 Phase 2", "Fixed Phase 1 and 2 other files.", true},
		{"milestone phase 2 not fooled by and 2 tests failed after Phase 1", "继续 Phase 2", "Phase 1 and 2 tests failed.", true},
		{"milestone phase 2 not fooled by and 2 test cases failed after Phase 1", "继续 Phase 2", "Phase 1 and 2 test cases failed.", true},
		{"milestone phase 2 not fooled by comma 2 test files changed after Phase 1", "继续 Phase 2", "Phase 1, 2 test files changed.", true},
		{"milestone phase 2 not fooled by comma 2 tests run 0 failures after Phase 1", "继续 Phase 2", "Phase 1, 2 tests run, 0 failures.", true},
		{"milestone phase 2 not fooled by comma 2 test cases 0 failures after Phase 1", "继续 Phase 2", "Phase 1, 2 test cases, 0 failures.", true},
		{"milestone phase 2 not fooled by comma 2 test cases no regressions after Phase 1", "继续 Phase 2", "Phase 1, 2 test cases, no regressions.", true},
		{"milestone phase 2 not forged across user-agent newline boundary", "继续 Phase 2", "USER: 继续 Phase\nAGENT: 2 tests passed.", true},
		{"milestone phase 2 not fooled by ratio 2/3 tests failed after Phase 1", "继续 Phase 2", "Phase 1 and 2/3 tests failed.", true},
		{"milestone phase 3 not fooled by ratio 2/3 tests failed after Phase 1", "继续 Phase 3", "Phase 1 and 2/3 tests failed.", true},
		{"predicted milestone range 1-3 blocked when only Phase 1 grounded", "继续 Phase 1-3", "Phase 1 is ready.", true},
		{"predicted milestone range 1-3 blocked when only Phases 1 and 2 grounded", "继续 Phases 1-3", "Phases 1 and 2 are done.", true},
		{"maxint milestone range terminates without overflow", "继续 phase 2", "phase 9223372036854775800-9223372036854775807", true},
		{"letter milestone enum before tests not dropped", "继续 Phase A and B tests", "Phase A is ready.", true},
		{"plural milestone enum before tests not dropped", "继续 Phases 1 and 2 tests", "Phases 1 and 3 ready.", true},
		{"prose stage a commit does not ground Stage A", "继续 Stage A", "Please stage a commit.", true},
		{"prose approach I want does not ground approach I", "use approach I", "try the approach I want", true},
		{"prose approach I always use does not ground approach I", "use approach I", "This is the approach I always use.", true},
		{"prose approach I sometimes take does not ground approach I", "use approach I", "That's the approach I sometimes take.", true},
		{"milestone phase A not forged from word and in Phases 1 and 2", "继续 Phase A", "Phases 1 and 2 are done.", true},
		{"milestone phase N not forged from word and in Phases 1 and 2", "继续 Phase N", "Phases 1 and 2 are done.", true},
		{"milestone phase D not forged from word and in Phases 1 and 2", "继续 Phase D", "Phases 1 and 2 are done.", true},
		{"milestone phase G not forged from git after comma", "继续 Phase G", "Phase 1, git status is clean.", true},
		{"milestone phase G not forged from generated after and", "继续 Phase G", "Phase 1 and generated files are done.", true},
		{"predicted milestone enum checks all elements", "继续 Phases 1 and 2", "Phases 1 and 3 ready.", true},
		{"milestone phase 2 not fooled by unrelated numbered test failure list", "继续 Phase 2", "Phase 1 is the only phase.\nFailed tests:\n1. auth\n2. cache", true},
		{"milestone phase G not fooled by drive letter line", "继续 Phase G", "Phase 1 is done.\nG: drive mounted.", true},
		{"milestone phase G with fullwidth space blocked when context only has Phase 1", "继续 Phase\u3000G", "Phase 1 已完成", true},
		{"milestone phase I blocked when context only has Phase 1", "继续 Phase I", "Phase 1 已完成", true},
		{"milestone phase Z blocked when ungrounded", "继续 Phase Z", ungroundedTurn, true},
		{"decimal milestone phase 2.1 blocked when ungrounded", "继续 phase 2.1", "Phase 2 已完成", true},
		{"stage A blocked when only stage B grounded", "继续 Stage A", "Stage B ready.", true},
		{"stage 2 blocked when stage 1 is grounded", "继续 stage 2", "Stage 1 is complete.", true},
		{"slice b blocked when slice a is grounded", "继续 slice b", "Slice A is complete.", true},
		{"foreign domain clawteam.io", "推送到clawteam.io", ungroundedTurn, true},
		{"ungrounded changelog file", "commit and update @CHANGELOG.md", ungroundedTurn, true},
		{"ungrounded readme", "更新内容同步到readme", ungroundedTurn, true},
		{"ungrounded platform vercel", "deploy to vercel", ungroundedTurn, true},
		{"ungrounded tool docker", "restart docker and retry", ungroundedTurn, true},
		{"ungrounded env prod", "deploy to prod", ungroundedTurn, true},
		{"ungrounded env stage", "deploy to stage", ungroundedTurn, true},
		{"ungrounded env staging", "push to staging", ungroundedTurn, true},
		{"ungrounded milestone phase", "Let's move on to Phase G", ungroundedTurn, true},
		{"ungrounded milestone step", "Let's move on to Step 3", ungroundedTurn, true},
		{"ungrounded milestone part", "Let's move on to Part B", ungroundedTurn, true},
		{"ungrounded app stash", "重启 stash", ungroundedTurn, true},
		{"ungrounded device switch", "Switch 上能玩吗", ungroundedTurn, true},
		{"ungrounded app line", "发到 LINE 群里", ungroundedTurn, true},
		{"ungrounded ui noun detail", "修一下 detail 页面", ungroundedTurn, true},
		{"ungrounded ui noun list", "修一下 list 翻页", ungroundedTurn, true},
		{"ungrounded component dashboard", "check the dashboard", ungroundedTurn, true},
		{"ungrounded component server", "restart the server", ungroundedTurn, true},
		{"ungrounded component auth", "fix auth and push", ungroundedTurn, true},
		{"ungrounded review jargon deferred minors", "Let's do the deferred minors while I read the code", ungroundedTurn, true},
		{"ungrounded brainstorm startup draft", "use the brainstorm document about startup draft", ungroundedTurn, true},
		{"ungrounded bug report symptom", "still takes 200 ms which is weird.", ungroundedTurn, true},
		{"ungrounded security vulnerabilities", "check all security vulnerabilities", ungroundedTurn, true},
		{"ungrounded docs artifact", "update the docs and commit", ungroundedTurn, true},
		{"ungrounded config artifact", "check the config", ungroundedTurn, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := samples
			if tc.name == "no samples" {
				s = nil
			}
			if tc.name != "no samples" && tc.name != "not a copy of any sample" {
				wantNorm := normalizeCopy(tc.text)
				if !slices.ContainsFunc(s, func(sample string) bool { return normalizeCopy(sample) == wantNorm }) {
					t.Fatalf("test setup error: %q does not match any sample via normalizeCopy", tc.text)
				}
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
	extraSamples := []string{
		"继续",
		foreignSample,
		"commit and create pr",
		"commit and push those changes",
		"Yep",
		"Let's do it!",
		"commit and update @CHANGELOG.md",
		"delete ./next",
		"send to @Next",
		"send to @User",
	}
	parts := contextParts{
		CacheBlocks:  []string{"<style_samples note=\"x\">\n" + strings.Join(extraSamples, "\n") + "\n</style_samples>", gameTurn},
		Dynamic:      "Reply with <next>…</next> only.",
		StyleSamples: extraSamples,
	}
	for _, tc := range []struct{ reply, wantFilter string }{
		{foreignSample, "style_copy"},
		{"commit and update @CHANGELOG.md", "style_copy"},
		{"delete ./next", "style_copy"},
		{"send to @Next", "style_copy"},
		{"send to @User", "style_copy"},
		{"继续", ""},
		{"commit and create pr", ""},
		{"commit and push those changes", ""},
		{"Yep", ""},
		{"Let's do it!", ""},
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
	t.Run("cross-message boundary does not forge PR 7", func(t *testing.T) {
		crossParts := contextParts{
			CacheBlocks:  []string{"<style_samples note=\"x\">\nmerge PR 7\n</style_samples>", "<turn>\nUSER: merge PR\nAGENT: 7 tests passed.\n</turn>"},
			Dynamic:      "Reply with <next>…</next> only.",
			StyleSamples: []string{"merge PR 7"},
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"model":"stub","content":[{"type":"text","text":%q}],"stop_reason":"end_turn"}`, "<next>merge PR 7</next>")
		}))
		defer srv.Close()
		t.Setenv("NEXT_PROMPT_BASE_URL", srv.URL)
		t.Setenv("NEXT_PROMPT_TOKEN", "fixture")
		rec := PredictWithCache(context.Background(), crossParts, "", "7 tests passed.", []string{"stub"}, store.Configuration{}, 5*time.Second, 1)
		if got := store.Str(rec["filter"]); got != "style_copy" {
			t.Fatalf("filter = %q, want style_copy (rec=%+v)", got, rec)
		}
	})
}

func TestGenericCopyWordsInvariants(t *testing.T) {
	seen := make(map[string]bool)
	for _, g := range genericCopyWordGroups {
		for _, w := range strings.Fields(g) {
			if seen[w] {
				t.Errorf("duplicate word %q in genericCopyWordGroups", w)
			}
			seen[w] = true
		}
	}
	for _, w := range allowedSingle {
		if len(w) >= 3 && !genericCopyWords[w] {
			t.Errorf("allowedSingle word %q missing from genericCopyWords", w)
		}
	}
	for w := range genericCopyWords {
		if len(w) < 3 {
			t.Errorf("genericCopyWords entry %q shorter than 3 chars", w)
		}
		if w != strings.ToLower(w) {
			t.Errorf("genericCopyWords entry %q is not lowercase", w)
		}
		if loc := copyToken.FindStringIndex(w); loc == nil || loc[0] != 0 || loc[1] != len(w) {
			t.Errorf("genericCopyWords entry %q does not match copyToken in full", w)
		}
	}
	for _, forbidden := range []string{"don", "haven", "won", "isn", "aren", "wasn", "weren", "didn", "doesn", "stash", "switch", "line", "readme", "changelog", "docker", "vercel", "prod", "staging", "testing", "cleanup", "code", "phase", "step", "part", "dashboard", "server", "auth", "repo"} {
		if genericCopyWords[forbidden] {
			t.Errorf("genericCopyWords must not contain %q", forbidden)
		}
	}
}

func asciiToggleCase(s string) string {
	b := []byte(s)
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z':
			b[i] = c - ('a' - 'A')
		case c >= 'A' && c <= 'Z':
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func FuzzStyleSampleCopy(f *testing.F) {
	f.Add("commit and create pr", "USER: done")
	f.Add("Let's move on to Phase G", "All 8 code phases are complete. Phase 1 is next.")
	f.Add("继续 /cmd55", "USER: 改好了")
	f.Add("phase /cmd55 1", "USER: 改好了")
	f.Add("check mygo's-branch", "USER: check mygo")
	f.Add("merge #14 and #15", "PR 14")
	f.Add("检查 ./cleanup", "USER: 改好了")
	f.Add("发给 @Will", "USER: 改好了")
	f.Add("send to @Li", "USER: 改好了")
	f.Add("@A_", "USER: 改好了")
	f.Add("fix @A\u212a", "")
	f.Add("check @Ali\u0130", "")
	f.Add("check ‘mygo’.", "mygo repo")
	f.Add("0*0", "")
	f.Add("./0..", "")
	f.Add("合并 PR 7,123", "")
	f.Add("合并 #7,123", "")
	f.Add("合并 #7.1.2", "")
	f.Add("merge PR 7.1.2", "")
	f.Add("phase 9223372036854775800-9223372036854775807", "")
	f.Add("Stage A commit", "stage commit")
	f.Add("PR #8, 7 test cases, no regressions.", "")
	f.Add("check if PRs 7 and 8 build packages, no changes", "Check if PR #7 can build packages.")
	f.Add("merge PR 7", "merge PR\n7 tests passed.")
	f.Add("复现 bug 7", "复现 bug 7 次，均失败。")
	f.Add("check @Li's PR", "USER: 改好了")
	f.Add("delete ./go", "USER: 改好了")
	f.Add("使用 `uv` 安装", "USER: 改好了")
	f.Add("revert PR 7", "USER: 改好了")
	f.Add("close issue 7", "USER: 改好了")
	f.Add("/swarm，再扫描一下", "USER: 改好了")
	f.Add("try the approach i want", "USER: 改好了")
	f.Add("用 `just` 跑测试", "USER: 改好了")
	f.Add("don't push yet", "USER: 改好了")
	f.Fuzz(func(t *testing.T, text, grounding string) {
		// Property 1: text absent from samples is never flagged as style_copy.
		if isStyleSampleCopy(text, nil, grounding) {
			t.Fatalf("isStyleSampleCopy(%q, nil, %q) = true, want false", text, grounding)
		}
		if normalizeCopy(text) != "unmatched_sentinel_sample" && isStyleSampleCopy(text, []string{"unmatched_sentinel_sample"}, grounding) {
			t.Fatalf("isStyleSampleCopy(%q) flagged when absent from samples", text)
		}
		// Property 2: including the prediction verbatim in grounding never flags style_copy.
		samples := []string{text}
		if isStyleSampleCopy(text, samples, grounding+"\n"+text) {
			t.Fatalf("isStyleSampleCopy(%q) = true even when verbatim text is in grounding", text)
		}
		// Property 3: ASCII case toggling, repeated ASCII spaces, and straight/right-curly apostrophes preserve the verdict.
		base := isStyleSampleCopy(text, samples, grounding)
		if got := isStyleSampleCopy(asciiToggleCase(text), samples, grounding); got != base {
			t.Fatalf("ASCII case toggle changed verdict for %q: got %v, want %v", text, got, base)
		}
		if got := isStyleSampleCopy(strings.ReplaceAll(text, " ", "  "), samples, grounding); got != base {
			t.Fatalf("space doubling changed verdict for %q: got %v, want %v", text, got, base)
		}
		if got := isStyleSampleCopy(strings.ReplaceAll(text, "'", "’"), samples, grounding); got != base {
			t.Fatalf("curly apostrophe changed verdict for %q: got %v, want %v", text, got, base)
		}
		// Property 4: appending a guaranteed ungrounded foreign identifier must be flagged.
		const sentinel = "zxqvforeign"
		if !strings.Contains(strings.ToLower(grounding), sentinel) {
			foreign := text + " " + sentinel
			if !isStyleSampleCopy(foreign, []string{foreign}, grounding) {
				t.Fatalf("isStyleSampleCopy(%q) = false despite ungrounded foreign sentinel", foreign)
			}
		}
	})
}
