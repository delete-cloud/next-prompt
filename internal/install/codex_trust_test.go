package install

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestRewriteHooksPreservesSlotOrderAcrossRefresh(t *testing.T) {
	a := testutil.ScratchApp(t)
	codexPath := filepath.Join(a.Home, ".codex", "hooks.json")
	exe := filepath.Join(a.Home, ".local", "bin", "next-prompt")
	cmd := FormatHookCommand(exe, "codex", runtime.GOOS)

	// Reproduces the exact layout where another tool (e.g. paseo) sits AFTER next-prompt.
	// Codex keys [hooks.state."<path>:<event>:<group_index>:<handler_index>"] by group_index,
	// so moving next-prompt to the end invalidates trusted_hash for both next-prompt and paseo.
	fixture := `{
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "command": "/opt/first-hook",
            "timeout": 5,
            "type": "command"
          }
        ]
      },
      {
        "hooks": [
          {
            "command": "` + strings.ReplaceAll(cmd, `\`, `\\`) + `",
            "timeout": 10,
            "type": "command"
          }
        ]
      },
      {
        "matcher": "",
        "hooks": [
          {
            "type": "command",
            "command": "paseo hooks codex Stop",
            "timeout": 10
          }
        ]
      }
    ],
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "command": "/opt/first-hook",
            "timeout": 5,
            "type": "command"
          }
        ]
      },
      {
        "hooks": [
          {
            "command": "` + strings.ReplaceAll(cmd, `\`, `\\`) + `",
            "timeout": 10,
            "type": "command"
          }
        ]
      },
      {
        "matcher": "",
        "hooks": [
          {
            "type": "command",
            "command": "paseo hooks codex UserPromptSubmit",
            "timeout": 10
          }
        ]
      }
    ]
  }
}
`
	testutil.PutInstallFixture(t, codexPath, fixture, 0600)
	beforeInfo, err := os.Stat(codexPath)
	if err != nil {
		t.Fatal(err)
	}

	target := hostHook{Source: "codex", Path: codexPath}
	backupDir := t.TempDir()
	_, didRefresh, changed, err := editHostHookMode(a, target, exe, backupDir, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if !didRefresh {
		t.Fatal("expected didRefresh=true for existing codex hook")
	}
	if changed {
		t.Fatal("expected changed=false when hook command and slot are unchanged")
	}

	// File must not be rewritten when hook command and position are unchanged.
	afterInfo, err := os.Stat(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("unchanged refresh replaced hooks.json on disk")
	}
	raw, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != fixture {
		t.Fatalf("unchanged refresh modified hooks.json bytes:\ngot:\n%s\nwant:\n%s", raw, fixture)
	}

	// Moving the binary path must update next-prompt IN PLACE at index 1 so index 2 (paseo) does not shift.
	newExe := filepath.Join(a.Home, "new-bin", "next-prompt")
	newCmd := FormatHookCommand(newExe, "codex", runtime.GOOS)
	_, _, changed, err = editHostHookMode(a, target, newExe, t.TempDir(), false, true)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected changed=true when binary path changed")
	}
	updatedRaw, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := decodeInstallConfig(codexPath, updatedRaw)
	if err != nil {
		t.Fatal(err)
	}
	hooksObj := store.Object(cfg["hooks"])
	for _, ev := range []string{"Stop", "UserPromptSubmit"} {
		groups := store.List(hooksObj[ev])
		if len(groups) != 3 {
			t.Fatalf("%s groups len = %d, want 3", ev, len(groups))
		}
		got0 := store.Str(store.Object(store.List(store.Object(groups[0])["hooks"])[0])["command"])
		got1 := store.Str(store.Object(store.List(store.Object(groups[1])["hooks"])[0])["command"])
		got2 := store.Str(store.Object(store.List(store.Object(groups[2])["hooks"])[0])["command"])
		if got0 != "/opt/first-hook" {
			t.Fatalf("%s[0] = %q, want /opt/first-hook", ev, got0)
		}
		if got1 != newCmd {
			t.Fatalf("%s[1] = %q, want %q (must update in place)", ev, got1, newCmd)
		}
		if got2 != "paseo hooks codex "+ev {
			t.Fatalf("%s[2] = %q, want paseo hook preserved at index 2", ev, got2)
		}
	}
}

func TestUpsertHookGroupDeduplicatesAndPreservesMixedGroups(t *testing.T) {
	hook := store.Record{"type": "command", "command": "/bin/next-prompt hook --source codex # next-prompt hook", "timeout": 10}

	t.Run("deduplicates standalone owned groups keeping first slot", func(t *testing.T) {
		groups := []any{
			map[string]any{"hooks": []any{map[string]any{"command": "first"}}},
			map[string]any{"hooks": []any{map[string]any{"command": "/old/next-prompt hook --source codex # next-prompt hook"}}},
			map[string]any{"hooks": []any{map[string]any{"command": "middle"}}},
			map[string]any{"hooks": []any{map[string]any{"command": "/dup/next-prompt hook --source codex # next-prompt hook"}}},
		}
		got := upsertHookGroup(groups, hook)
		if len(got) != 3 {
			t.Fatalf("len = %d, want 3: %#v", len(got), got)
		}
		if c := store.Str(store.Object(store.List(store.Object(got[0])["hooks"])[0])["command"]); c != "first" {
			t.Fatalf("slot 0 = %q, want first", c)
		}
		if g1 := store.Object(got[1])["hooks"].([]store.Record); g1[0]["command"] != hook["command"] {
			t.Fatalf("slot 1 = %#v, want updated hook", g1)
		}
		if c := store.Str(store.Object(store.List(store.Object(got[2])["hooks"])[0])["command"]); c != "middle" {
			t.Fatalf("slot 2 = %q, want middle", c)
		}
	})

	t.Run("strips owned entry from mixed group without overwriting matcher", func(t *testing.T) {
		groups := []any{
			map[string]any{
				"matcher": "*",
				"hooks": []any{
					map[string]any{"command": "other-tool"},
					map[string]any{"command": "python3 next_prompt.py hook"},
				},
			},
			map[string]any{"hooks": []any{map[string]any{"command": "tail-tool"}}},
		}
		got := upsertHookGroup(groups, hook)
		if len(got) != 3 {
			t.Fatalf("len = %d, want 3: %#v", len(got), got)
		}
		g0 := store.Object(got[0])
		if store.Str(g0["matcher"]) != "*" {
			t.Fatalf("mixed group matcher lost: %#v", g0)
		}
		g0Hooks := store.List(g0["hooks"])
		if len(g0Hooks) != 1 || store.Str(store.Object(g0Hooks[0])["command"]) != "other-tool" {
			t.Fatalf("mixed group hooks = %#v, want only other-tool", g0Hooks)
		}
		if c := store.Str(store.Object(store.List(store.Object(got[1])["hooks"])[0])["command"]); c != "tail-tool" {
			t.Fatalf("slot 1 = %q, want tail-tool", c)
		}
		if g2 := store.Object(got[2])["hooks"].([]store.Record); g2[0]["command"] != hook["command"] {
			t.Fatalf("slot 2 = %#v, want appended hook", g2)
		}
	})
}

func TestParseCodexTrustedHookKeys(t *testing.T) {
	tomlDoc := "\xef\xbb\xbf" + `
model = "gpt-5"

[hooks.state]
"/inline/hooks.json:stop:0:0" = { trusted_hash = "sha256:aaa111", enabled = true }

[hooks.state."/Users/kina/.codex/hooks.json:stop:3:0"]
trusted_hash = "sha256:6fb386c4" # inline comment

[hooks.state."/Users/kina/.codex/hooks.json:user_prompt_submit:3:0"]
enabled = true

[hooks.state.'C:\Users\zhang\.codex\hooks.json:stop:0:0']
trusted_hash = 'sha256:ef5526e8'

[hooks.state."C:\\Users\\zhang\\.codex\\hooks.json:user_prompt_submit:0:0"]
trusted_hash = "sha256:512c91e0"

[[skills.config]]
path = "/tmp/skill"
trusted_hash = "sha256:not-a-hook"
`
	got := parseCodexTrustedHookKeys([]byte(tomlDoc))
	wantTrue := []string{
		"/inline/hooks.json:stop:0:0",
		"/Users/kina/.codex/hooks.json:stop:3:0",
		`C:\Users\zhang\.codex\hooks.json:stop:0:0`,
		`C:\Users\zhang\.codex\hooks.json:user_prompt_submit:0:0`,
	}
	for _, k := range wantTrue {
		if !got[k] {
			t.Errorf("expected key %q to be trusted; got map=%v", k, got)
		}
	}
	if got["/Users/kina/.codex/hooks.json:user_prompt_submit:3:0"] {
		t.Errorf("entry with only enabled=true must not be marked trusted")
	}
	if len(got) != len(wantTrue) {
		t.Errorf("parsed %d trusted keys, want %d: %v", len(got), len(wantTrue), got)
	}
}

func TestInspectCodexHookTrustAndRefreshNotes(t *testing.T) {
	a := testutil.ScratchApp(t)
	exe := filepath.Join(a.Home, "bin", "next-prompt")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	testutil.PutInstallFixture(t, exe, "stub", 0755)
	t.Setenv("NEXT_PROMPT_BIN", exe)

	codexHooks := filepath.Join(a.Home, ".codex", "hooks.json")
	codexCfg := filepath.Join(a.Home, ".codex", "config.toml")
	testutil.PutInstallFixture(t, codexHooks, `{"hooks":{}}`+"\n", 0600)

	// 1. Fresh install writes hooks.json -> prints trust note.
	out, err := testutil.CaptureStdout(t, func() error {
		return Install(a, "codex", false)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "run /hooks") {
		t.Fatalf("fresh codex install should remind user to run /hooks, got:\n%s", out)
	}

	// Missing config.toml -> both Stop and UserPromptSubmit untrusted.
	st := InspectCodexHookTrust(a)
	if !st.HasOwnedHooks || !slices.Equal(st.UntrustedEvents, []string{"Stop", "UserPromptSubmit"}) {
		t.Fatalf("InspectCodexHookTrust without config.toml = %+v", st)
	}

	// 2. Unchanged refresh when config.toml is missing trusted_hash -> still warns.
	out, err = testutil.CaptureStdout(t, func() error {
		return Refresh(a, "codex")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "codex   up to date: "+codexHooks) || !strings.Contains(out, "missing trusted_hash for Stop, UserPromptSubmit") {
		t.Fatalf("refresh with untrusted codex hook should report up to date and warn, got:\n%s", out)
	}

	// 3. Trust only Stop -> reports only UserPromptSubmit untrusted.
	resolvedHooks := codexHooks
	if r, err := filepath.EvalSymlinks(codexHooks); err == nil {
		resolvedHooks = r
	}
	partialTOML := fmt.Sprintf("[hooks.state.'%s:stop:0:0']\ntrusted_hash = \"sha256:1111\"\n", resolvedHooks)
	testutil.PutInstallFixture(t, codexCfg, partialTOML, 0600)
	st = InspectCodexHookTrust(a)
	if !slices.Equal(st.UntrustedEvents, []string{"UserPromptSubmit"}) {
		t.Fatalf("InspectCodexHookTrust partial = %+v, want [UserPromptSubmit]", st)
	}

	// 4. Trust both Stop and UserPromptSubmit -> unchanged refresh prints no trust note.
	fullTOML := partialTOML + fmt.Sprintf("\n[hooks.state.'%s:user_prompt_submit:0:0']\ntrusted_hash = \"sha256:2222\"\n", resolvedHooks)
	testutil.PutInstallFixture(t, codexCfg, fullTOML, 0600)
	st = InspectCodexHookTrust(a)
	if !st.HasOwnedHooks || len(st.UntrustedEvents) != 0 {
		t.Fatalf("InspectCodexHookTrust trusted = %+v, want no untrusted events", st)
	}
	out, err = testutil.CaptureStdout(t, func() error {
		return Refresh(a, "codex")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "codex   up to date: "+codexHooks) || strings.Contains(out, "run /hooks") {
		t.Fatalf("unchanged refresh of trusted codex hook should report up to date without trust warning, got:\n%s", out)
	}

	// 5. Move binary -> hooks.json changes, so refresh warns again even though stale trusted_hash exists.
	exe2 := filepath.Join(a.Home, "bin2", "next-prompt")
	if runtime.GOOS == "windows" {
		exe2 += ".exe"
	}
	testutil.PutInstallFixture(t, exe2, "stub2", 0755)
	t.Setenv("NEXT_PROMPT_BIN", exe2)
	out, err = testutil.CaptureStdout(t, func() error {
		return Refresh(a, "codex")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "codex   refreshed: "+codexHooks) || !strings.Contains(out, "Codex requires trusting new or changed hooks") {
		t.Fatalf("refresh after binary move should report refreshed and warn about re-trusting hooks, got:\n%s", out)
	}
}
