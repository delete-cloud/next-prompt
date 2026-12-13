package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	runErr := fn()
	_ = w.Close()
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(data), runErr
}

// stubAncestry swaps package-level processAncestry; tests using it must stay sequential (no t.Parallel).
func stubAncestry(t *testing.T, chain []string) {
	t.Helper()
	orig := processAncestry
	processAncestry = func() []string {
		out := make([]string, len(chain))
		copy(out, chain)
		return out
	}
	t.Cleanup(func() { processAncestry = orig })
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

func TestNotificationRecordsNotifiedOnHookPath(t *testing.T) {
	isolateAmbientEnv(t)
	if runtime.GOOS == "windows" {
		t.Skip("desktop notification is a no-op on Windows")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"stub","choices":[{"message":{"content":"<next>继续跑测试</next>"}}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")
	t.Setenv("NEXT_PROMPT_MODEL", "magpie:stub")

	binName := "notify-send"
	if runtime.GOOS == "darwin" {
		binName = "terminal-notifier"
	}

	for _, tc := range []struct {
		name      string
		exitCode  int
		wantNotif bool
	}{
		{"success", 0, true},
		{"failure", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			script := fmt.Sprintf("#!/bin/sh\nexit %d\n", tc.exitCode)
			if err := os.WriteFile(filepath.Join(binDir, binName), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

			a := app{home: t.TempDir(), data: t.TempDir()}
			if err := a.ensureDirs(); err != nil {
				t.Fatal(err)
			}
			if err := a.toggle("notify", true); err != nil {
				t.Fatal(err)
			}
			stop := record{"v": 1, "kind": "stop", "source": "claude", "sid": "s1", "stop_id": "st1",
				"ts": timestamp(time.Now()), "assistant": "改完了，要跑测试吗？"}
			if err := a.append(stop); err != nil {
				t.Fatal(err)
			}
			if err := a.suggest(context.Background(), stop, a.config(), nil, nil, deliveryHook, nil, nil); err != nil {
				t.Fatal(err)
			}
			events, err := a.events(0)
			if err != nil {
				t.Fatal(err)
			}
			var pred record
			for _, e := range events {
				if e["kind"] == "prediction" {
					pred = e
				}
			}
			if pred == nil {
				t.Fatalf("missing prediction event: %+v", events)
			}
			if _, hasDelivered := pred["delivered"]; hasDelivered {
				t.Fatalf("hook path must omit delivered, got %+v", pred)
			}
			gotNotif, _ := pred["notified"].(bool)
			if gotNotif != tc.wantNotif {
				t.Fatalf("notified = %v, want %v (pred=%+v)", gotNotif, tc.wantNotif, pred)
			}
		})
	}
}

func TestHostPriorityConferBeatsOuterHosts(t *testing.T) {
	t.Run("confer beats lody", func(t *testing.T) {
		stubAncestry(t, []string{"/usr/local/bin/grok", "/usr/local/bin/confer", "/usr/local/bin/claude", "/Applications/Lody Nightly.app/Contents/MacOS/Lody Nightly Helper"})
		t.Setenv("GROK_SESSION_ID", "")
		t.Setenv("GROK_HOOK_EVENT", "")
		_, host := hostInfo("claude")
		if host["host"] != "confer" || !isOrchestrated(host) {
			t.Fatalf("expected confer host, got %+v", host)
		}
	})

	t.Run("confer beats t3code", func(t *testing.T) {
		stubAncestry(t, []string{"devin", "confer", "T3 Code Helper"})
		_, host := hostInfo("devin")
		if host["host"] != "confer" || !isOrchestrated(host) {
			t.Fatalf("expected confer host, got %+v", host)
		}
	})

	t.Run("lody still beats tmux", func(t *testing.T) {
		stubAncestry(t, []string{"claude", "zsh", "tmux", "Lody Helper"})
		_, host := hostInfo("claude")
		if host["host"] != "lody" || isOrchestrated(host) {
			t.Fatalf("expected lody host (non-orchestrated), got %+v", host)
		}
	})

	t.Run("deep confer beyond 8-entry chain cap", func(t *testing.T) {
		stubAncestry(t, []string{"c0", "c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "/opt/bin/confer", "Lody Helper"})
		_, host := hostInfo("claude")
		if host["host"] != "confer" || !isOrchestrated(host) {
			t.Fatalf("expected deep confer to be detected via host field, got %+v", host)
		}
	})

	t.Run("case-insensitive json chain detection", func(t *testing.T) {
		if !isOrchestrated(record{"host": "lody", "chain": []any{"grok", "Confer", "Lody Helper"}}) {
			t.Fatal("expected case-insensitive chain match for Confer")
		}
		if isOrchestrated(record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}) {
			t.Fatal("unexpected orchestrated match for normal lody session")
		}
	})
}

func TestHandleHookSkipsOrchestratedBeforeEnsureDirsAndLodySync(t *testing.T) {
	isolateAmbientEnv(t)
	stubAncestry(t, []string{"grok", "confer", "Lody Nightly Helper"})
	t.Setenv("NEXT_PROMPT_SHIM", "")
	t.Setenv("NP_SHADOW_SHIM", "")
	t.Setenv("LODY_TITLE_AGENT", "")
	t.Setenv("NEXT_PROMPT_DISABLE", "")
	t.Setenv("NP_SHADOW_DISABLE", "")

	root := t.TempDir()
	dataDir := filepath.Join(root, "never-created")
	a := app{home: root, data: dataDir}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString(`{"hook_event_name":"UserPromptSubmit","session_id":"s1","prompt":"hello"}`)
	_ = w.Close()
	defer r.Close()

	if err := a.handleHook("claude", "UserPromptSubmit", r); err != nil {
		t.Fatalf("handleHook returned error: %v", err)
	}
	if exists(dataDir) {
		t.Fatalf("expected orchestrated hook to exit before ensureDirs/lodySync, but %s was created", dataDir)
	}
}

func TestShimsExecPassthroughWhenOrchestrated(t *testing.T) {
	isolateAmbientEnv(t)
	stubAncestry(t, []string{"claude", "confer", "Lody Nightly Helper"})
	t.Setenv("NEXT_PROMPT_SHIM", "")
	t.Setenv("NP_SHADOW_SHIM", "")
	t.Setenv("LODY_TITLE_AGENT", "")
	t.Setenv("NEXT_PROMPT_DISABLE", "")
	t.Setenv("NP_SHADOW_DISABLE", "")

	var gotArgv []string
	origExec := passthroughExec
	passthroughExec = func(argv []string) int {
		gotArgv = append([]string(nil), argv...)
		return 42
	}
	t.Cleanup(func() { passthroughExec = origExec })

	root := t.TempDir()
	dataDir := filepath.Join(root, "never-created")
	t.Setenv("NEXT_PROMPT_HOME", dataDir)

	// 1. Claude shim passes through directly via execPassthrough without creating dataDir.
	fakeClaude := filepath.Join(root, "real-claude")
	if runtime.GOOS == "windows" {
		fakeClaude += ".exe"
	}
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	resolvedClaude, err := filepath.EvalSymlinks(fakeClaude)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXT_PROMPT_CLAUDE_REAL", fakeClaude)
	code := runClaude([]string{"--output-format", "stream-json", "-p"})
	wantClaude := []string{resolvedClaude, "--output-format", "stream-json", "-p"}
	if code != 42 || !reflect.DeepEqual(gotArgv, wantClaude) {
		t.Fatalf("runClaude passthrough: code=%d argv=%v, want 42 %v", code, gotArgv, wantClaude)
	}
	if exists(dataDir) {
		t.Fatalf("runClaude created %s despite Confer ancestry", dataDir)
	}

	// 2. ACP shim passes through directly via execPassthrough without creating dataDir.
	gotArgv = nil
	code = runACP("devin", []string{"/bin/real-devin", "acp"}, []string{"acp"}, false)
	wantACP := []string{"/bin/real-devin", "acp"}
	if code != 42 || !reflect.DeepEqual(gotArgv, wantACP) {
		t.Fatalf("runACP passthrough: code=%d argv=%v, want 42 %v", code, gotArgv, wantACP)
	}
	if exists(dataDir) {
		t.Fatalf("runACP created %s despite Confer ancestry", dataDir)
	}
}

func TestAdapterCommandsSkipOrchestratedTurns(t *testing.T) {
	isolateAmbientEnv(t)
	for _, tc := range []struct {
		name  string
		chain []string
		host  record
	}{
		{"self-reported confer host", []string{"node", "paseo"}, record{"host": "confer"}},
		{"process ancestry confer overrides paseo payload", []string{"next-prompt", "confer", "Lody Helper"}, record{"host": "paseo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubAncestry(t, tc.chain)
			root := t.TempDir()
			dataDir := filepath.Join(root, "never-created")
			a := app{home: root, data: dataDir}

			startIn, _ := json.Marshal(record{"source": "codex", "sid": "s1", "prompt": "hi", "host": tc.host})
			var startOut bytes.Buffer
			if err := a.handleAdapterStart(bytes.NewReader(startIn), &startOut); err != nil {
				t.Fatalf("handleAdapterStart err = %v", err)
			}
			var msg record
			if err := json.Unmarshal(startOut.Bytes(), &msg); err != nil || msg["type"] != "clear" || msg["reason"] != "orchestrated" {
				t.Fatalf("unexpected start output: %q (%v)", startOut.String(), err)
			}

			endIn, _ := json.Marshal(record{"source": "codex", "sid": "s1", "assistant": "done", "host": tc.host})
			var sid any
			var delivered record
			err := a.handleAdapterEnd(bytes.NewReader(endIn), &sid, func(m record) (bool, error) {
				delivered = m
				return false, nil
			})
			if err != nil {
				t.Fatalf("handleAdapterEnd err = %v", err)
			}
			if delivered["type"] != "clear" || delivered["reason"] != "orchestrated" || delivered["session"] != "s1" {
				t.Fatalf("unexpected end delivery: %+v", delivered)
			}
			if exists(dataDir) {
				t.Fatalf("orchestrated adapter turn created %s", dataDir)
			}
		})
	}
}

func TestRetroactiveConferFilteringAndDelegatedTurnContract(t *testing.T) {
	isolateAmbientEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	conferMislabeled := record{"host": "lody", "chain": []any{"grok", "confer", "Lody Nightly Helper"}}
	lodyNormal := record{"host": "lody", "chain": []any{"claude", "Lody Nightly Helper"}}

	events := []record{
		// Historical mislabeled Confer session (should be excluded from reportPairs, styleSamples, latestSuggestion).
		{"v": 1, "kind": "prompt", "ts": now - 100, "sid": "confer-1", "source": "grok", "host": conferMislabeled, "prompt": "confer short"},
		{"v": 1, "kind": "stop", "ts": now - 99, "stop_id": "cs1", "sid": "confer-1", "source": "grok", "host": conferMislabeled, "assistant": "review"},
		{"v": 1, "kind": "prediction", "ts": now - 98, "stop_id": "cs1", "sid": "confer-1", "source": "grok", "text": "confer next", "filter": nil},
		{"v": 1, "kind": "prompt", "ts": now - 97, "sid": "confer-1", "source": "grok", "host": conferMislabeled, "prompt": "confer follow-up"},
		{"v": 1, "kind": "stop", "ts": now - 96, "stop_id": "cs2", "sid": "confer-1", "source": "grok", "host": conferMislabeled, "assistant": "review 2"},
		{"v": 1, "kind": "prediction", "ts": now - 95, "stop_id": "cs2", "sid": "confer-1", "source": "grok", "text": "stale confer", "filter": nil},

		// Sequence A: delegated prompt -> stop -> delegated follow-up => excluded from typed.
		{"v": 1, "kind": "prompt", "ts": now - 60, "sid": "del-1", "source": "claude", "host": lodyNormal, "prompt": "[Lody] This message was sent by another agent: run tests"},
		{"v": 1, "kind": "stop", "ts": now - 59, "stop_id": "ds1", "sid": "del-1", "source": "claude", "host": lodyNormal, "assistant": "tests passed"},
		{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "del-1", "source": "claude", "host": lodyNormal, "prompt": "[Lody] This message was sent by another agent: summarize"},

		// Sequence B: delegated prompt -> stop -> short human follow-up => retained in typed.
		{"v": 1, "kind": "stop", "ts": now - 57, "stop_id": "ds2", "sid": "del-1", "source": "claude", "host": lodyNormal, "assistant": "summary ready"},
		{"v": 1, "kind": "prediction", "ts": now - 56, "stop_id": "ds2", "sid": "del-1", "source": "claude", "text": "提 PR 吧", "filter": nil, "delivered": true},
		{"v": 1, "kind": "prompt", "ts": now - 55, "sid": "del-1", "source": "claude", "host": lodyNormal, "prompt": "提 PR 吧"},

		// Sequence C: <task-notification> -> stop -> short human follow-up => retained in typed; latestSuggestion ignores confer-1.
		{"v": 1, "kind": "prompt", "ts": now - 40, "sid": "int-1", "source": "claude", "host": lodyNormal, "prompt": "<task-notification>\n<status>completed</status>\n</task-notification>"},
		{"v": 1, "kind": "stop", "ts": now - 39, "stop_id": "is1", "sid": "int-1", "source": "claude", "host": lodyNormal, "assistant": "CI passed, merge?"},
		{"v": 1, "kind": "prompt", "ts": now - 38, "sid": "int-1", "source": "claude", "host": lodyNormal, "prompt": "合并吧"},
		{"v": 1, "kind": "stop", "ts": now - 37, "stop_id": "is2", "sid": "int-1", "source": "claude", "host": lodyNormal, "assistant": "merged"},
		{"v": 1, "kind": "prediction", "ts": now - 36, "stop_id": "is2", "sid": "int-1", "source": "claude", "text": "清理分支", "filter": nil, "delivered": true},
	}
	if err := a.append(events...); err != nil {
		t.Fatal(err)
	}
	all, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}

	pairs, dangling := reportPairs(all, now-200)
	if len(pairs) != 3 || dangling != 1 {
		t.Fatalf("reportPairs got %d pairs, %d dangling (want 3 pairs, 1 dangling — confer-1 excluded)", len(pairs), dangling)
	}
	for _, p := range pairs {
		if str(p.stop["sid"]) == "confer-1" {
			t.Fatalf("confer-1 leaked into reportPairs: %+v", p)
		}
	}
	// Pair 0: ds1 -> delegated follow-up (typed=false)
	// Pair 1: ds2 -> human follow-up "提 PR 吧" (typed=true)
	// Pair 2: is1 -> human follow-up "合并吧" (typed=true)
	if pairs[0].typed(false) {
		t.Fatalf("delegated -> delegated should not be typed: %+v", pairs[0].prompt)
	}
	if !pairs[1].typed(false) {
		t.Fatalf("delegated -> human should be retained in typed: %+v", pairs[1].prompt)
	}
	if !pairs[2].typed(false) {
		t.Fatalf("task-notification -> human should be retained in typed: %+v", pairs[2].prompt)
	}

	samples := styleSamples(all, nil)
	for _, s := range samples {
		if strings.Contains(s, "confer") {
			t.Fatalf("confer prompt leaked into styleSamples: %v", samples)
		}
	}

	// Even if confer-1 had a newer timestamped prediction, latestSuggestion must skip it.
	if err := a.append(
		record{"v": 1, "kind": "stop", "ts": now - 5, "stop_id": "cs3", "sid": "confer-1", "source": "grok", "host": conferMislabeled, "assistant": "latest confer"},
		record{"v": 1, "kind": "prediction", "ts": now - 4, "stop_id": "cs3", "sid": "confer-1", "source": "grok", "text": "should be skipped", "filter": nil},
	); err != nil {
		t.Fatal(err)
	}
	pred, st, err := a.latestSuggestion(1800, "")
	if err != nil || pred == nil || str(st["stop_id"]) != "is2" {
		t.Fatalf("latestSuggestion = (%+v, %+v, %v), want stop_id=is2", pred, st, err)
	}
}
