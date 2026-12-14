package store

import (
	"slices"
	"testing"
)

func TestHostPriorityConferBeatsOuterHosts(t *testing.T) {
	t.Run("confer beats lody", func(t *testing.T) {
		stubAncestry(t, []string{"/usr/local/bin/grok", "/usr/local/bin/confer", "/usr/local/bin/claude", "/Applications/Lody Nightly.app/Contents/MacOS/Lody Nightly Helper"})
		t.Setenv("GROK_SESSION_ID", "")
		t.Setenv("GROK_HOOK_EVENT", "")
		_, host := HostInfo("claude")
		if host["host"] != "confer" || !IsOrchestrated(host) {
			t.Fatalf("expected confer host, got %+v", host)
		}
	})

	t.Run("confer beats t3code", func(t *testing.T) {
		stubAncestry(t, []string{"devin", "confer", "T3 Code Helper"})
		_, host := HostInfo("devin")
		if host["host"] != "confer" || !IsOrchestrated(host) {
			t.Fatalf("expected confer host, got %+v", host)
		}
	})

	t.Run("lody still beats tmux", func(t *testing.T) {
		stubAncestry(t, []string{"claude", "zsh", "tmux", "Lody Helper"})
		_, host := HostInfo("claude")
		if host["host"] != "lody" || IsOrchestrated(host) {
			t.Fatalf("expected lody host (non-orchestrated), got %+v", host)
		}
	})

	t.Run("deep confer beyond 8-entry chain cap", func(t *testing.T) {
		stubAncestry(t, []string{"c0", "c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "/opt/bin/confer", "Lody Helper"})
		_, host := HostInfo("claude")
		if host["host"] != "confer" || !IsOrchestrated(host) {
			t.Fatalf("expected deep confer to be detected via host field, got %+v", host)
		}
	})

	t.Run("case-insensitive json chain detection", func(t *testing.T) {
		if !IsOrchestrated(Record{"host": "lody", "chain": []any{"grok", "Confer", "Lody Helper"}}) {
			t.Fatal("expected case-insensitive chain match for Confer")
		}
		if IsOrchestrated(Record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}) {
			t.Fatal("unexpected orchestrated match for normal lody session")
		}
	})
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
			_, host := HostInfo("claude")
			if host["host"] != tc.wantHost {
				t.Fatalf("host = %#v, want %#v (full=%+v)", host["host"], tc.wantHost, host)
			}
			if got := IsOrchestrated(host); got != tc.wantOrchestrated {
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
		_, host := HostInfo("claude")
		envMap, _ := host["env"].(map[string]string)
		if envMap["HERDR_ENV"] != "prod" || envMap["HERDR_PANE_ID"] != "p-42" || envMap["HC_TERMINAL_ID"] != "hc-7" {
			t.Fatalf("missing Herdr values in host.env: %+v", envMap)
		}
		envNames, _ := host["env_names"].([]string)
		if !slices.Contains(envNames, "HERDR_CUSTOM_FLAG") {
			t.Fatalf("expected HERDR_CUSTOM_FLAG in host.env_names, got %v", envNames)
		}
		if slices.Contains(envNames, "HERDR_ENV") || slices.Contains(envNames, "HERDR_PANE_ID") {
			t.Fatalf("host.env_names duplicated value-captured Herdr keys: %v", envNames)
		}
	})
}
