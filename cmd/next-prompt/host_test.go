package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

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

func clearHostEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"LODY_SESSION_ID", "LODY_PARENT_SESSION_ID", "LODY_WORKSPACE_SESSION_ID",
		"PASEO_TERMINAL_ID", "HERDR_ENV", "HERDR_PANE_ID", "HC_TERMINAL_ID",
		"HERDR_CUSTOM_FLAG", "TERM_PROGRAM", "GROK_SESSION_ID", "GROK_HOOK_EVENT",
	} {
		t.Setenv(name, "")
	}
}

func TestV018RuntimeHostEnvFallbackAndHerdr(t *testing.T) {
	cases := []struct {
		name             string
		chain            []string
		env              map[string]string
		wantHost         any
		wantOrchestrated bool
	}{
		{
			name:     "headless_linux_node_lody_session_id",
			chain:    []string{"claude", "node"},
			env:      map[string]string{"LODY_SESSION_ID": "sess-1"},
			wantHost: "lody",
		},
		{
			name:     "headless_linux_node_lody_workspace_session_id",
			chain:    []string{"claude", "node"},
			env:      map[string]string{"LODY_WORKSPACE_SESSION_ID": "ws-1"},
			wantHost: "lody",
		},
		{
			name:     "windows_nil_ancestry_paseo_terminal_id",
			chain:    nil,
			env:      map[string]string{"PASEO_TERMINAL_ID": "paseo-1"},
			wantHost: "paseo",
		},
		{
			name:     "windows_nil_ancestry_herdr_env",
			chain:    nil,
			env:      map[string]string{"HERDR_ENV": "1"},
			wantHost: "herdr",
		},
		{
			name:     "windows_nil_ancestry_herdr_pane_id",
			chain:    nil,
			env:      map[string]string{"HERDR_PANE_ID": "pane-7"},
			wantHost: "herdr",
		},
		{
			name:     "windows_nil_ancestry_hc_terminal_id",
			chain:    nil,
			env:      map[string]string{"HC_TERMINAL_ID": "hc-9"},
			wantHost: "herdr",
		},
		{
			name:     "windows_nil_ancestry_term_program_herdr",
			chain:    nil,
			env:      map[string]string{"TERM_PROGRAM": "Herdr"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_env_beats_ghostty",
			chain:    []string{"claude", "zsh", "ghostty"},
			env:      map[string]string{"HERDR_PANE_ID": "pane-1"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_env_beats_iterm",
			chain:    []string{"claude", "zsh", "iTerm2"},
			env:      map[string]string{"HERDR_ENV": "1"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_hc_terminal_beats_terminal_app",
			chain:    []string{"claude", "zsh", "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal"},
			env:      map[string]string{"HC_TERMINAL_ID": "t-1"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_term_program_beats_warp",
			chain:    []string{"claude", "zsh", "warp"},
			env:      map[string]string{"TERM_PROGRAM": "herdr"},
			wantHost: "herdr",
		},
		{
			name:     "herdr_env_beats_tmux",
			chain:    []string{"claude", "zsh", "tmux"},
			env:      map[string]string{"HERDR_ENV": "1"},
			wantHost: "herdr",
		},
		{
			name:     "ancestry_herdr_core_beats_ghostty",
			chain:    []string{"claude", "/usr/local/bin/herdr-core", "ghostty"},
			wantHost: "herdr",
		},
		{
			name:     "ancestry_herdr_beats_terminal",
			chain:    []string{"claude", "/Applications/Herdr.app/Contents/MacOS/herdr", "Terminal.app"},
			wantHost: "herdr",
		},
		{
			name:             "confer_still_beats_herdr_and_lody_env",
			chain:            []string{"grok", "confer", "herdr-core"},
			env:              map[string]string{"HERDR_ENV": "1", "LODY_SESSION_ID": "s-1"},
			wantHost:         "confer",
			wantOrchestrated: true,
		},
		{
			name:     "plain_ghostty_without_herdr_env_stays_ghostty",
			chain:    []string{"claude", "zsh", "ghostty"},
			wantHost: "ghostty",
		},
		{
			name:     "unmatched_node_without_env_is_nil",
			chain:    []string{"claude", "node"},
			wantHost: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearHostEnv(t)
			stubAncestry(t, tc.chain)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, host := hostInfo("claude")
			if host["host"] != tc.wantHost {
				t.Fatalf("host = %#v, want %#v (full=%+v)", host["host"], tc.wantHost, host)
			}
			if got := isOrchestrated(host); got != tc.wantOrchestrated {
				t.Fatalf("isOrchestrated = %v, want %v", got, tc.wantOrchestrated)
			}
		})
	}

	t.Run("herdr_env_values_and_names_recorded", func(t *testing.T) {
		clearHostEnv(t)
		stubAncestry(t, nil)
		t.Setenv("HERDR_ENV", "prod")
		t.Setenv("HERDR_PANE_ID", "p-42")
		t.Setenv("HC_TERMINAL_ID", "hc-7")
		t.Setenv("HERDR_CUSTOM_FLAG", "yes")
		_, host := hostInfo("claude")
		envMap, _ := host["env"].(map[string]string)
		if envMap["HERDR_ENV"] != "prod" || envMap["HERDR_PANE_ID"] != "p-42" || envMap["HC_TERMINAL_ID"] != "hc-7" {
			t.Fatalf("missing Herdr values in host.env: %+v", envMap)
		}
		envNames, _ := host["env_names"].([]string)
		if !includes(envNames, "HERDR_CUSTOM_FLAG") {
			t.Fatalf("expected HERDR_CUSTOM_FLAG in host.env_names, got %v", envNames)
		}
		if includes(envNames, "HERDR_ENV") || includes(envNames, "HERDR_PANE_ID") {
			t.Fatalf("host.env_names duplicated value-captured Herdr keys: %v", envNames)
		}
	})
}
