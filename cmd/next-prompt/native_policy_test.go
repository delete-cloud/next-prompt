package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

// ---------------------------------------------------------------- next-prompt native

func runNative(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	out, _ := testutil.CaptureStdout(t, func() error {
		code = run(append([]string{"native"}, args...))
		return nil
	})
	return code, out
}

func TestNativeCommand(t *testing.T) {
	a := testutil.FreshApp(t)
	t.Setenv("NEXT_PROMPT_HOME", a.Data)
	for _, args := range [][]string{{"claude"}, {"claude", "respect", "extra"}, {"Claude", "respect"},
		{"-x", "respect"}, {"claude", "native"}, {"claude", "Respect"}, {"cla ude", "respect"}} {
		if code, _ := runNative(t, args...); code != 2 {
			t.Fatalf("native %v exit = %d, want 2", args, code)
		}
	}
	testutil.AssertAbsent(t, a, "config.json")

	code, out := runNative(t)
	if code != 0 || !strings.Contains(out, "claude  respect (default hooks/install; claude-np shim: override unless configured; adapters: override unless configured or host signals native)") ||
		!strings.Contains(out, "codex   override (default hooks/install;") {
		t.Fatalf("inspect = %d %q", code, out)
	}

	testutil.WritePolicyConfig(t, a, `{"model":["stub"],"claude_suggestion":"native","native_suggestions":{"zz":"shadow","agy":"respect"}}`)
	_, out = runNative(t)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], "claude-np shim: shadow via legacy claude_suggestion") ||
		!strings.HasPrefix(lines[2], "agy     respect  (configured)") || !strings.HasPrefix(lines[3], "zz      shadow  (configured)") {
		t.Fatalf("inspect with legacy and extra keys:\n%s", out)
	}

	code, out = runNative(t, "claude", "override")
	cfg, err := a.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || strings.TrimSpace(out) != "claude  override  (configured)" || cfg["claude_suggestion"] != nil ||
		store.NativeSuggestionEntries(cfg)["claude"] != "override" || len(store.NativeSuggestionEntries(cfg)) != 3 || string(cfg["model"]) == "" {
		t.Fatalf("set claude override = %d %q %v", code, out, cfg)
	}

	// default removes the key and any stale legacy setting; an empty map is removed.
	testutil.WritePolicyConfig(t, a, `{"claude_suggestion":"native","native_suggestions":{"claude":"shadow"}}`)
	code, out = runNative(t, "claude", "default")
	cfg, _ = a.LoadConfig()
	if code != 0 || !strings.HasPrefix(out, "claude  respect (default hooks/install; claude-np shim: override") ||
		cfg["claude_suggestion"] != nil || cfg["native_suggestions"] != nil {
		t.Fatalf("default = %d %q %v", code, out, cfg)
	}

	runNative(t, "codex", "respect")
	runNative(t, "agy", "shadow")
	runNative(t, "codex", "default")
	cfg, _ = a.LoadConfig()
	if got := store.NativeSuggestionEntries(cfg); len(got) != 1 || got["agy"] != "shadow" {
		t.Fatalf("native_suggestions after default = %v", got)
	}

	// Invalid native_suggestions must fail loudly on inspect instead of silently showing defaults.
	for _, raw := range []string{`"respect"`, `{"claude":"native"}`, `{"Claude":"respect"}`, `{"claude":1}`} {
		badApp := testutil.FreshApp(t)
		t.Setenv("NEXT_PROMPT_HOME", badApp.Data)
		testutil.WritePolicyConfig(t, badApp, `{"native_suggestions":`+raw+`}`)
		if code, out := runNative(t); code == 0 {
			t.Fatalf("native inspect with invalid %s exited 0, out=%q", raw, out)
		}
	}
	// Non-object native_suggestions must also fail loudly on set instead of silently wiping it.
	badObj := testutil.FreshApp(t)
	t.Setenv("NEXT_PROMPT_HOME", badObj.Data)
	testutil.WritePolicyConfig(t, badObj, `{"native_suggestions":"respect"}`)
	if code, out := runNative(t, "claude", "override"); code == 0 {
		t.Fatalf("native set over non-object native_suggestions exited 0, out=%q", out)
	}
}

func TestSuggestDeliveryModeFields(t *testing.T) {
	stop := store.Record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "测试过了。", "ts": 1.0}
	for _, tc := range []struct {
		mode                            engine.DeliveryMode
		wantDelivered, wantShadow, call bool
	}{
		{engine.DeliveryUI, true, false, true},
		{engine.DeliveryHook, false, false, false},
		{engine.DeliveryShadow, false, true, false},
	} {
		a := testutil.ScratchApp(t)
		testutil.NewPolicyModel(t, "一起改掉", false)
		called := false
		if err := engine.Suggest(a, context.Background(), stop, store.Configuration{}, nil, nil, tc.mode,
			func(store.Record) (bool, error) { called = true; return true, nil }, nil); err != nil {
			t.Fatal(err)
		}
		events, _ := a.Events(0)
		pred := events[len(events)-1]
		_, hasDelivered := pred["delivered"]
		if called != tc.call || hasDelivered != tc.wantDelivered || (pred["shadow"] == true) != tc.wantShadow || pred["notified"] != nil {
			t.Fatalf("mode %d: called=%v prediction=%v", tc.mode, called, pred)
		}
		if tc.mode == engine.DeliveryShadow && predictionDeliveryOutcome(pred) != "shadow" {
			t.Fatalf("shadow prediction outcome = %s", predictionDeliveryOutcome(pred))
		}
	}
}

// ---------------------------------------------------------------- install, status, doctor

type installFixture struct {
	app    store.App
	claude string
	codex  string
}

func newInstallFixture(t *testing.T, claude, codex string, grok bool) installFixture {
	t.Helper()
	a := testutil.ScratchApp(t)
	f := installFixture{a, filepath.Join(a.Home, ".claude", "settings.json"), filepath.Join(a.Home, ".codex", "hooks.json")}
	for path, content := range map[string]string{f.claude: claude, f.codex: codex} {
		if content == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	orig := store.GrokDetected
	store.GrokDetected = func(string) bool { return grok }
	t.Cleanup(func() { store.GrokDetected = orig })
	return f
}

func (f installFixture) run(t *testing.T, wanted []string, remove bool) string {
	t.Helper()
	out, err := testutil.CaptureStdout(t, func() error {
		return install.InstallHostHooks(f.app, wanted, "/opt/np/next-prompt", t.TempDir(), remove)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInstallRespectsClaude(t *testing.T) {
	t.Run("default skips fresh claude", func(t *testing.T) {
		f := newInstallFixture(t, "{}\n", "{}\n", false)
		out := f.run(t, nil, false)
		if !strings.Contains(out, "claude  skipped (native=respect; pass '--only claude' to opt in for Claude shadow/override or Grok compat)") ||
			install.HasOwnedHook(f.claude) || !install.HasOwnedHook(f.codex) || strings.Index(out, "codex") > strings.Index(out, "claude") {
			t.Fatalf("out:\n%s", out)
		}
	})
	t.Run("default refreshes existing hook", func(t *testing.T) {
		f := newInstallFixture(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/old/next-prompt hook --source claude # next-prompt hook"}]}]}}`, "", false)
		out := f.run(t, nil, false)
		data, _ := os.ReadFile(f.claude)
		if !strings.Contains(out, "claude  refreshed existing hook (native=respect: skipped for Claude turns; still active for Grok/compat harnesses)") ||
			!strings.Contains(string(data), "/opt/np/next-prompt") || strings.Contains(string(data), "/old/") {
			t.Fatalf("out:\n%s\n%s", out, data)
		}
		out2 := f.run(t, nil, false)
		if !strings.Contains(out2, "claude  up to date: "+f.claude+" (native=respect: skipped for Claude turns; still active for Grok/compat harnesses)") ||
			strings.Contains(out2, "refreshed") {
			t.Fatalf("unchanged second run out:\n%s", out2)
		}
	})
	t.Run("grok compat installs claude", func(t *testing.T) {
		f := newInstallFixture(t, "{}\n", "", true)
		out := f.run(t, nil, false)
		if !strings.Contains(out, "claude  installed for Grok compat (~/.codex/hooks.json absent; idle for Claude under native=respect)") || !install.HasOwnedHook(f.claude) ||
			strings.Contains(out, "grok    note") {
			t.Fatalf("out:\n%s", out)
		}
	})
	t.Run("grok with codex installed skips claude", func(t *testing.T) {
		f := newInstallFixture(t, "{}\n", "{}\n", true)
		if out := f.run(t, nil, false); !strings.Contains(out, "claude  skipped") || install.HasOwnedHook(f.claude) {
			t.Fatalf("out:\n%s", out)
		}
	})
	t.Run("both absent grok guidance", func(t *testing.T) {
		f := newInstallFixture(t, "", "", true)
		if out := f.run(t, nil, false); !strings.Contains(out, "grok    note: neither ~/.codex/hooks.json nor ~/.claude/settings.json exists") {
			t.Fatalf("out:\n%s", out)
		}
	})
	t.Run("only claude installs with note", func(t *testing.T) {
		f := newInstallFixture(t, "{}\n", "", false)
		out := f.run(t, []string{"claude"}, false)
		if !strings.Contains(out, "claude  installed in: ") || !install.HasOwnedHook(f.claude) ||
			!strings.Contains(out, "note: native policy for claude is 'respect' (Claude turns are skipped; Grok compat still runs). Run 'next-prompt native claude shadow' or 'override' to enable Claude hooks.") {
			t.Fatalf("out:\n%s", out)
		}
		if out := f.run(t, []string{"claude"}, true); !strings.Contains(out, "removed from") || install.HasOwnedHook(f.claude) {
			t.Fatalf("uninstall:\n%s", out)
		}
	})
	t.Run("only claude without settings", func(t *testing.T) {
		f := newInstallFixture(t, "", "", false)
		if out := f.run(t, []string{"claude"}, false); !strings.Contains(out, "skipped: "+f.claude+" not found") || strings.Contains(out, "note:") {
			t.Fatalf("out:\n%s", out)
		}
	})
	t.Run("override installs claude by default", func(t *testing.T) {
		f := newInstallFixture(t, "{}\n", "", false)
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"override"}}`)
		if out := f.run(t, nil, false); !strings.Contains(out, "claude  installed in: ") || !install.HasOwnedHook(f.claude) {
			t.Fatalf("out:\n%s", out)
		}
	})
	t.Run("uninstall removes under respect", func(t *testing.T) {
		f := newInstallFixture(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x hook --source claude # next-prompt hook"}]}]}}`, "", false)
		if out := f.run(t, nil, true); !strings.Contains(out, "claude  removed from") || install.HasOwnedHook(f.claude) {
			t.Fatalf("out:\n%s", out)
		}
	})
}

func TestStatusNativeLabels(t *testing.T) {
	for _, tc := range []struct {
		owned  bool
		policy store.NativePolicy
		want   string
	}{
		{true, store.NativeRespect, "installed (native=respect; idle for claude)"},
		{false, store.NativeRespect, "native (respect)"},
		{true, store.NativeShadow, "installed (native=shadow)"},
		{true, store.NativeOverride, "installed"},
		{false, store.NativeShadow, "MISSING"},
		{false, store.NativeOverride, "MISSING"},
	} {
		if got := hookStatusLabel(tc.owned, "claude", tc.policy); got != tc.want {
			t.Errorf("hookStatusLabel(%v, %s) = %q, want %q", tc.owned, tc.policy, got, tc.want)
		}
	}
	a := testutil.FreshApp(t)
	t.Setenv("PASEO_HOME", filepath.Join(a.Home, ".paseo"))
	out, err := testutil.CaptureStdout(t, func() error { return status(a) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "hook claude  native (respect)") || !strings.Contains(out, "hook codex   MISSING") ||
		!strings.Contains(out, "native policy: claude=respect (default), claude-np=override (shim-opt-in), codex=override (default)") {
		t.Fatalf("status:\n%s", out)
	}
	testutil.WritePolicyConfig(t, a, `{"claude_suggestion":"native"}`)
	out, _ = testutil.CaptureStdout(t, func() error { return status(a) })
	if !strings.Contains(out, "claude-np=shadow (legacy-shim)") {
		t.Fatalf("status legacy:\n%s", out)
	}
}

func runDoctor(t *testing.T, a store.App) (int, string) {
	t.Helper()
	var code int
	out, err := testutil.CaptureStdout(t, func() error {
		var err error
		code, err = doctor(a, 7, false)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return code, out
}

func TestDoctorNativePolicy(t *testing.T) {
	const advisory = "claude hook is installed in ~/.claude/settings.json while native policy is 'respect'"
	owned := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x hook --source claude # next-prompt hook"}]}]}}`

	t.Run("invalid native_suggestions fails", func(t *testing.T) {
		for _, raw := range []string{`"respect"`, `{"claude":"native"}`, `{"Claude":"respect"}`, `{"claude":1}`} {
			a := testutil.ScratchApp(t)
			testutil.WritePolicyConfig(t, a, `{"model":["magpie:stub"],"native_suggestions":`+raw+`}`)
			if code, out := runDoctor(t, a); code != 1 || !strings.Contains(out, "native_suggestions") {
				t.Fatalf("%s: code %d\n%s", raw, code, out)
			}
		}
	})

	t.Run("respect with claude hook advises", func(t *testing.T) {
		f := newInstallFixture(t, owned, "", false)
		testutil.WritePolicyConfig(t, f.app, `{"model":["magpie:stub"]}`)
		if code, out := runDoctor(t, f.app); code != 0 || !strings.Contains(out, advisory) {
			t.Fatalf("code %d\n%s", code, out)
		}
	})
	t.Run("grok detected suppresses advice", func(t *testing.T) {
		f := newInstallFixture(t, owned, "", true)
		testutil.WritePolicyConfig(t, f.app, `{"model":["magpie:stub"]}`)
		if _, out := runDoctor(t, f.app); strings.Contains(out, advisory) {
			t.Fatalf("advice despite Grok:\n%s", out)
		}
	})
	t.Run("compat events suppress advice", func(t *testing.T) {
		now := store.Timestamp(time.Now())
		for _, source := range []string{"grok", "devin", "codex"} {
			f := newInstallFixture(t, owned, "", false)
			testutil.WritePolicyConfig(t, f.app, `{"model":["magpie:stub"]}`)
			if err := f.app.Append(store.Record{"v": 1, "kind": "prompt", "ts": now, "sid": "x", "source": source, "host": store.Record{"host": "ghostty"}}); err != nil {
				t.Fatal(err)
			}
			if _, out := runDoctor(t, f.app); strings.Contains(out, advisory) {
				t.Fatalf("%s: advice despite compat events:\n%s", source, out)
			}
		}
		// Codex events with Codex's own hook installed are not Claude-file compat.
		f := newInstallFixture(t, owned, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x hook --source codex # next-prompt hook"}]}]}}`, false)
		testutil.WritePolicyConfig(t, f.app, `{"model":["magpie:stub"]}`)
		f.app.Append(store.Record{"v": 1, "kind": "prompt", "ts": now, "sid": "x", "source": "codex", "host": store.Record{}})
		if _, out := runDoctor(t, f.app); !strings.Contains(out, advisory) {
			t.Fatalf("missing advice:\n%s", out)
		}
	})
	t.Run("shadow does not advise", func(t *testing.T) {
		f := newInstallFixture(t, owned, "", false)
		testutil.WritePolicyConfig(t, f.app, `{"model":["magpie:stub"],"native_suggestions":{"claude":"shadow"}}`)
		if _, out := runDoctor(t, f.app); strings.Contains(out, advisory) {
			t.Fatalf("advice under shadow:\n%s", out)
		}
	})

	sdkShadow := func(t *testing.T, a store.App, shim bool) {
		t.Helper()
		now := store.Timestamp(time.Now())
		host := store.Record{"host": "lody", "env": store.Record{"CLAUDE_CODE_ENTRYPOINT": "sdk-ts"}}
		if shim {
			host["shim"] = true
		}
		for i := 0; i < 3; i++ {
			id := fmt.Sprintf("k%d", i)
			if err := a.Append(
				store.Record{"v": 1, "kind": "stop", "ts": now - 10, "stop_id": id, "sid": "s", "source": "claude", "host": host, "assistant": "ok"},
				store.Record{"v": 1, "kind": "prediction", "ts": now - 9, "stop_id": id, "sid": "s", "source": "claude", "text": "继续", "filter": nil},
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name, policy string
		shim, want   bool
	}{
		{"override warns", `,"native_suggestions":{"claude":"override"}`, false, true},
		{"shim host excluded", `,"native_suggestions":{"claude":"override"}`, true, false},
		{"respect default silent", ``, false, false},
		{"shadow silent", `,"native_suggestions":{"claude":"shadow"}`, false, false},
	} {
		t.Run("claude-np "+tc.name, func(t *testing.T) {
			a := testutil.ScratchApp(t)
			testutil.WritePolicyConfig(t, a, `{"model":["magpie:stub"]`+tc.policy+`}`)
			sdkShadow(t, a, tc.shim)
			if _, out := runDoctor(t, a); strings.Contains(out, "without claude-np shim") != tc.want {
				t.Fatalf("warning want %v:\n%s", tc.want, out)
			}
		})
	}
}
