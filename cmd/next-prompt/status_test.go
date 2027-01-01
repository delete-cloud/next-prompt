package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestStatusDisableEnvCorruptConfigShimLabelTailErrorsAndT3Env(t *testing.T) {
	testutil.ClearModelEnv(t)
	t.Setenv("NP_SHADOW_T3_STATE", "")

	t.Run("NEXT_PROMPT_DISABLE reflected in status and on warns", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		t.Setenv("NEXT_PROMPT_HOME", a.Data)
		t.Setenv("HOME", a.Home)
		t.Setenv("NEXT_PROMPT_DISABLE", "1")

		out, err := testutil.CaptureStdout(t, func() error { return status(a) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "DISABLED") || !strings.Contains(out, "NEXT_PROMPT_DISABLE") {
			t.Fatalf("status did not report NEXT_PROMPT_DISABLE pause:\n%s", out)
		}

		// next-prompt on must warn that NEXT_PROMPT_DISABLE is still set.
		var code int
		onOut, err := testutil.CaptureStdout(t, func() error {
			code = run([]string{"on"})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || !strings.Contains(onOut, "NEXT_PROMPT_DISABLE") {
			t.Fatalf("next-prompt on did not warn about NEXT_PROMPT_DISABLE: code=%d out=%q", code, onOut)
		}
	})

	t.Run("corrupt config fails loudly without writing errors.log", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := os.WriteFile(a.Path("config.json"), []byte("{corrupt"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := status(a); err == nil {
			t.Fatalf("status() unexpectedly succeeded on corrupt config.json")
		}
		if platform.Exists(a.Path("errors.log")) {
			t.Fatalf("status() wrote errors.log on corrupt config.json")
		}
	})

	t.Run("np-claude labeled Claude shim not ACP adapter", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		launcherName := "np-claude"
		if runtime.GOOS == "windows" {
			launcherName = "np-claude.cmd"
		}
		launcherPath := a.Path(filepath.Join("runtime", "launchers", launcherName))
		if err := os.MkdirAll(filepath.Dir(launcherPath), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(launcherPath, []byte("stub\n"), 0700); err != nil {
			t.Fatal(err)
		}
		out, err := testutil.CaptureStdout(t, func() error { return status(a) })
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "ACP adapter "+launcherName) {
			t.Fatalf("status mislabeled %s as ACP adapter:\n%s", launcherName, out)
		}
		if !strings.Contains(out, "Claude shim "+launcherName) {
			t.Fatalf("status missing Claude shim label for %s:\n%s", launcherName, out)
		}
	})

	t.Run("errors.log read via tail and NP_SHADOW_T3_STATE honored", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		var b strings.Builder
		for i := 0; i < 2000; i++ {
			fmt.Fprintf(&b, "2026-12-14T00:00:00 hook \"padding error line %04d %s\"\n", i, strings.Repeat("x", 60))
		}
		for i := 1; i <= 5; i++ {
			fmt.Fprintf(&b, "2026-12-14T01:00:0%d final-err-%d\n", i, i)
		}
		if err := os.WriteFile(a.Path("errors.log"), []byte(b.String()), 0600); err != nil {
			t.Fatal(err)
		}
		t3Dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(t3Dir, "hook.log"), []byte("2026-12-14T01:00:00Z hook patched v1.2.3\n"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("NP_SHADOW_T3_STATE", t3Dir)

		out, err := testutil.CaptureStdout(t, func() error { return status(a) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "final-err-5") || strings.Contains(out, "padding error line 0000") {
			t.Fatalf("status did not show last 5 lines from errors.log tail:\n%s", out)
		}
		if !strings.Contains(out, "T3 Code patch  applied (v1.2.3") {
			t.Fatalf("status did not honor NP_SHADOW_T3_STATE:\n%s", out)
		}
	})
}

func TestMainFlagValidationHistoryAndHelpUsage(t *testing.T) {
	testutil.ClearModelEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	t.Setenv("NEXT_PROMPT_HOME", a.Data)
	t.Setenv("HOME", a.Home)

	// 1. Positive-finite --days across prune, doctor, report, experience, seed, replay.
	for _, cmd := range []string{"prune", "doctor", "report", "experience", "seed", "replay"} {
		for _, bad := range []string{"0", "-5", "NaN", "Inf", "-Inf"} {
			args := []string{cmd, "--days", bad}
			if cmd == "replay" {
				args = append(args, "--models", "magpie:a,magpie:b")
			}
			if code := run(args); code != 2 {
				t.Errorf("run(%v) = %d, want 2", args, code)
			}
		}
	}

	// 2. Non-negative --show (report) and --limit (replay).
	if code := run([]string{"report", "--show", "-5"}); code != 2 {
		t.Errorf("report --show -5 exit = %d, want 2", code)
	}
	if code := run([]string{"replay", "--models", "magpie:a,magpie:b", "--limit", "-5"}); code != 2 {
		t.Errorf("replay --limit -5 exit = %d, want 2", code)
	}

	// 3. history dedupes and trims trailing empty comma, rejects bare comma, fails on corrupt config.
	if err := history(a, []string{"recall,recall"}); err != nil {
		t.Fatalf("history recall,recall err = %v", err)
	}
	cfg, err := a.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := engine.HistoryOrder(cfg); len(got) != 1 || got[0] != "recall" {
		t.Fatalf("history recall,recall stored %v, want [recall]", got)
	}
	if err := history(a, []string{"recall,"}); err != nil {
		t.Fatalf("history recall, err = %v", err)
	}
	cfg, _ = a.LoadConfig()
	if got := engine.HistoryOrder(cfg); len(got) != 1 || got[0] != "recall" {
		t.Fatalf("history recall, stored %v, want [recall]", got)
	}
	if err := history(a, []string{","}); err == nil {
		t.Fatalf("history ',' unexpectedly succeeded")
	}

	// 4. Per-command --help prints positional argument usage.
	for cmd, wantSubstr := range map[string]string{
		"native":   "<source>",
		"notify":   "<on|off>",
		"ignore":   "<session-id>",
		"accepted": "<stop-id>",
		"model":    "<id",
		"judge":    "<id",
		"history":  "recall",
		"models":   "<filter>",
		"probe":    "<id>",
	} {
		out, err := testutil.CaptureStdout(t, func() error {
			if code := run([]string{cmd, "--help"}); code != 0 {
				return fmt.Errorf("%s --help exited %d", cmd, code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, wantSubstr) {
			t.Errorf("%s --help missing positional usage %q:\n%s", cmd, wantSubstr, out)
		}
	}

	// 5. Windows notify on prints a clear warning; non-Windows / off stay concise.
	if got := notifyStatusLine("windows", "on"); !strings.Contains(got, "not supported on Windows") {
		t.Errorf("notifyStatusLine(windows, on) = %q, want Windows warning", got)
	}
	if got := notifyStatusLine("windows", "off"); got != "notifications off" {
		t.Errorf("notifyStatusLine(windows, off) = %q, want 'notifications off'", got)
	}
	if got := notifyStatusLine("darwin", "on"); got != "notifications on" {
		t.Errorf("notifyStatusLine(darwin, on) = %q, want 'notifications on'", got)
	}

	// 6. history inspect fails loudly on corrupt config.json without creating errors.log.
	bad := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := os.WriteFile(bad.Path("config.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := history(bad, nil); err == nil {
		t.Fatalf("history(nil) unexpectedly succeeded on corrupt config.json")
	}
	if platform.Exists(bad.Path("errors.log")) {
		t.Fatalf("history(nil) wrote errors.log on corrupt config.json")
	}
}

func TestMulticallCommandDispatch(t *testing.T) {
	cases := []struct {
		argv0 string
		want  string
	}{
		{"np-claude", "claude-shim"},
		{"/usr/local/bin/np-claude", "claude-shim"},
		{"np-claude.exe", "claude-shim"},
		{"claude-np", "claude-shim"},
		{"CLAUDE-NP.EXE", "claude-shim"},
		{"np-acp", "np-acp"},
		{"np-acp.exe", "np-acp"},
		{"next-prompt", ""},
		{"next-prompt.exe", ""},
	}
	for _, tc := range cases {
		if got := multicallCommand(tc.argv0); got != tc.want {
			t.Errorf("multicallCommand(%q) = %q, want %q", tc.argv0, got, tc.want)
		}
	}
}

func TestStatusHerdrModDisplay(t *testing.T) {
	testutil.ClearModelEnv(t)
	origDetected := install.HerdrDetected
	t.Cleanup(func() { install.HerdrDetected = origDetected })

	t.Run("omits herdr mod when Herdr not detected and mod absent", func(t *testing.T) {
		install.HerdrDetected = func(store.App) bool { return false }
		a := testutil.RuntimeCLIApp(t)
		out, err := testutil.CaptureStdout(t, func() error { return status(a) })
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "herdr mod") {
			t.Fatalf("status unexpectedly showed herdr mod:\n%s", out)
		}
	})

	t.Run("shows not installed when Herdr detected, then installed, incomplete, and modified", func(t *testing.T) {
		install.HerdrDetected = func(store.App) bool { return true }
		a := testutil.RuntimeCLIApp(t)
		t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))
		modDir := install.HerdrModDir(a)

		out, err := testutil.CaptureStdout(t, func() error { return status(a) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "herdr mod      not installed  ("+modDir+")") {
			t.Fatalf("expected herdr mod not installed in status:\n%s", out)
		}

		if err := install.Install(a, "herdr", false); err != nil {
			t.Fatal(err)
		}
		out, err = testutil.CaptureStdout(t, func() error { return status(a) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "herdr mod      installed  ("+modDir+")") {
			t.Fatalf("expected herdr mod installed in status:\n%s", out)
		}

		if err := os.Remove(filepath.Join(modDir, "logic.js")); err != nil {
			t.Fatal(err)
		}
		out, err = testutil.CaptureStdout(t, func() error { return status(a) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "herdr mod      incomplete  ("+modDir+")") {
			t.Fatalf("expected herdr mod incomplete in status:\n%s", out)
		}

		if err := os.WriteFile(filepath.Join(modDir, "main.js"), []byte("// local edit\n"), 0644); err != nil {
			t.Fatal(err)
		}
		out, err = testutil.CaptureStdout(t, func() error { return status(a) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "herdr mod      modified  ("+modDir+")") {
			t.Fatalf("expected herdr mod modified in status:\n%s", out)
		}
	})
}

func TestStatusJSONReadOnlyAndNoSecretLeak(t *testing.T) {
	testutil.ClearModelEnv(t)

	t.Run("missing data dir stays absent and reports unconfigured", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "never-created")
		a := store.App{Home: root, Data: dataDir}
		t.Setenv("HOME", a.Home)
		t.Setenv("NEXT_PROMPT_HOME", a.Data)

		var code int
		out, err := testutil.CaptureStdout(t, func() error {
			code = run([]string{"status", "--json"})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 {
			t.Fatalf("status --json exited %d, out:\n%s", code, out)
		}
		if platform.Exists(dataDir) {
			t.Fatalf("status --json must be read-only, created %s", dataDir)
		}
		var payload statusPayloadJSON
		if err := json.Unmarshal([]byte(out), &payload); err != nil {
			t.Fatalf("invalid status --json: %v\n%s", err, out)
		}
		if payload.Configured || !payload.Enabled || payload.Paused || len(payload.Models) != 0 {
			t.Fatalf("unexpected unconfigured payload: %+v", payload)
		}
		if len(payload.Providers) != len(setupProviderOrder) {
			t.Fatalf("providers count = %d, want %d", len(payload.Providers), len(setupProviderOrder))
		}
		for _, p := range payload.Providers {
			if p.SavedBaseURL != "" {
				t.Fatalf("fresh provider %s saved_base_url = %q, want empty string (not <invalid-url>)", p.ID, p.SavedBaseURL)
			}
			if strings.Contains(p.DefaultBaseURL, "<invalid-url>") || strings.Contains(p.EffectiveBaseURL, "<invalid-url>") {
				t.Fatalf("fresh provider %s has <invalid-url> sentinel: %+v", p.ID, p)
			}
		}
		if payload.NativeClaude != "override" || payload.NativeClaudeBy != "default" {
			t.Fatalf("unexpected native claude defaults: %q (%q)", payload.NativeClaude, payload.NativeClaudeBy)
		}
	})

	t.Run("env base_url plus env api_key matches llm.Resolve precedence and surfaces models_env", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		t.Setenv("HOME", a.Home)
		t.Setenv("NEXT_PROMPT_HOME", a.Data)
		t.Setenv("OPENAI_BASE_URL", "https://proxy.example.test")
		t.Setenv("OPENAI_API_KEY", "sk-env-proxy-secret")
		t.Setenv("NEXT_PROMPT_MODEL", "openai:gpt-4o-mini")

		out, err := testutil.CaptureStdout(t, func() error {
			if code := run([]string{"status", "--json"}); code != 0 {
				return fmt.Errorf("exit %d", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "sk-env-proxy-secret") {
			t.Fatalf("status --json leaked env secret:\n%s", out)
		}
		var payload statusPayloadJSON
		if err := json.Unmarshal([]byte(out), &payload); err != nil {
			t.Fatalf("invalid status --json: %v\n%s", err, out)
		}
		if payload.ModelsEnv != "NEXT_PROMPT_MODEL" || !payload.Configured {
			t.Fatalf("expected models_env=NEXT_PROMPT_MODEL and configured=true: %+v", payload)
		}
		for _, p := range payload.Providers {
			if p.ID == "openai" {
				if p.KeySource != "env:OPENAI_API_KEY" || p.EffectiveBaseURL != "https://proxy.example.test" || p.SavedBaseURL != "" {
					t.Fatalf("unexpected openai provider with env override: %+v", p)
				}
			}
		}
	})

	t.Run("configured provider never leaks API key and reports pause and native policy", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		t.Setenv("HOME", a.Home)
		t.Setenv("NEXT_PROMPT_HOME", a.Data)
		t.Setenv("OPENAI_API_KEY", "sk-env-secret-should-never-appear")
		secret := "sk-saved-deepseek-super-secret-value"
		if err := a.MutateConfig(func(cfg store.Configuration) error {
			cfg["model"] = json.RawMessage(`["deepseek:deepseek-chat"]`)
			cfg["providers"] = json.RawMessage(`{"deepseek":{"base_url":"https://api.deepseek.com","api_key":"` + secret + `"}}`)
			cfg["native_suggestions"] = json.RawMessage(`{"claude":"respect"}`)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := a.Toggle("disabled", true); err != nil {
			t.Fatal(err)
		}

		out, err := testutil.CaptureStdout(t, func() error {
			if code := run([]string{"status", "--json"}); code != 0 {
				return fmt.Errorf("exit %d", code)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, secret) || strings.Contains(out, "sk-env-secret") {
			t.Fatalf("status --json leaked API key:\n%s", out)
		}
		var payload statusPayloadJSON
		if err := json.Unmarshal([]byte(out), &payload); err != nil {
			t.Fatalf("invalid status --json: %v\n%s", err, out)
		}
		if !payload.Configured || payload.Enabled || !payload.Paused || !payload.PauseViaFile {
			t.Fatalf("unexpected status flags: %+v", payload)
		}
		if payload.ActiveProvider != "deepseek" || len(payload.Models) != 1 || payload.Models[0] != "deepseek:deepseek-chat" {
			t.Fatalf("unexpected active model: %+v", payload)
		}
		if payload.NativeClaude != "respect" || payload.NativeClaudeBy != "config" {
			t.Fatalf("unexpected native claude policy: %q (%q)", payload.NativeClaude, payload.NativeClaudeBy)
		}
		byID := map[string]statusProviderJSON{}
		for _, p := range payload.Providers {
			byID[p.ID] = p
		}
		if ds := byID["deepseek"]; ds.KeySource != "config" || !ds.HasSavedKey {
			t.Fatalf("unexpected deepseek provider status: %+v", ds)
		}
		if oa := byID["openai"]; oa.KeySource != "env:OPENAI_API_KEY" || oa.HasSavedKey {
			t.Fatalf("unexpected openai provider status: %+v", oa)
		}
	})
}
