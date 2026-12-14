package store

import (
	"encoding/json"
	"testing"
)

func policyCfg(t *testing.T, raw string) Configuration {
	t.Helper()
	var cfg Configuration
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// ---------------------------------------------------------------- resolver

func TestResolveNativePolicyPrecedence(t *testing.T) {
	entries := map[string]policyEntry{"hook": EntryHook, "adapter": EntryAdapter, "acp": EntryACP,
		"claude-shim": EntryClaudeShim, "install": EntryInstall, "inspect": EntryInspect}
	native, notNative, stringy := Record{"native_suggestions": true}, Record{"native_suggestions": false}, Record{"native_suggestions": "true"}
	for _, tc := range []struct {
		name, cfg, entry, source string
		host                     Record
		want                     NativePolicy
		origin                   string
	}{
		// 1. explicit config applies to every entry point and beats every other signal.
		{"config hook", `{"native_suggestions":{"claude":"override"}}`, "hook", "claude", nil, NativeOverride, "config"},
		{"config adapter beats host", `{"native_suggestions":{"claude":"shadow"}}`, "adapter", "claude", native, NativeShadow, "config"},
		{"config acp", `{"native_suggestions":{"devin":"respect"}}`, "acp", "devin", notNative, NativeRespect, "config"},
		{"config shim beats legacy", `{"native_suggestions":{"claude":"respect"},"claude_suggestion":"native"}`, "claude-shim", "claude", nil, NativeRespect, "config"},
		{"config install", `{"native_suggestions":{"codex":"respect"}}`, "install", "codex", nil, NativeRespect, "config"},
		{"config inspect", `{"native_suggestions":{"claude":"shadow"}}`, "inspect", "claude", nil, NativeShadow, "config"},
		{"source normalized", `{"native_suggestions":{"claude":"override"}}`, "hook", "  Claude ", nil, NativeOverride, "config"},
		{"config keys exact lowercase", `{"native_suggestions":{"Claude":"override"}}`, "hook", "claude", nil, NativeRespect, "default"},
		{"invalid value falls through", `{"native_suggestions":{"claude":"native"}}`, "hook", "claude", nil, NativeRespect, "default"},
		{"non-string value falls through", `{"native_suggestions":{"claude":true}}`, "adapter", "claude", nil, NativeOverride, "default"},
		{"non-object falls through", `{"native_suggestions":"respect"}`, "hook", "codex", nil, NativeOverride, "default"},
		// 2. legacy claude_suggestion is scoped to the shim.
		{"legacy shim", `{"claude_suggestion":"native"}`, "claude-shim", "claude", nil, NativeShadow, "legacy-shim"},
		{"legacy ignored by hook", `{"claude_suggestion":"native"}`, "hook", "claude", nil, NativeRespect, "default"},
		{"legacy ignored by adapter", `{"claude_suggestion":"native"}`, "adapter", "claude", nil, NativeOverride, "default"},
		{"legacy ignored by install", `{"claude_suggestion":"native"}`, "install", "claude", nil, NativeRespect, "default"},
		// 3. claude-np is an explicit opt-in.
		{"shim opt-in", `{}`, "claude-shim", "claude", nil, NativeOverride, "shim-opt-in"},
		{"shim opt-in ignores host", `{}`, "claude-shim", "claude", native, NativeOverride, "shim-opt-in"},
		// 4. strict boolean host signal on adapters and ACP only.
		{"adapter host native", `{}`, "adapter", "claude", native, NativeRespect, "host-signal"},
		{"acp host native", `{}`, "acp", "devin", native, NativeRespect, "host-signal"},
		{"acp host not native", `{}`, "acp", "devin", notNative, NativeOverride, "host-signal"},
		{"string signal ignored", `{}`, "adapter", "claude", stringy, NativeOverride, "default"},
		{"hook ignores host signal", `{}`, "hook", "codex", native, NativeOverride, "default"},
		// 5. defaults.
		{"hook claude default", `{}`, "hook", "claude", nil, NativeRespect, "default"},
		{"hook codex default", `{}`, "hook", "codex", nil, NativeOverride, "default"},
		{"install claude default", `{}`, "install", "claude", nil, NativeRespect, "default"},
		{"inspect grok default", `{}`, "inspect", "grok", nil, NativeOverride, "default"},
		{"adapter claude default", `{}`, "adapter", "claude", nil, NativeOverride, "default"},
		{"acp default", `{}`, "acp", "Claude", nil, NativeOverride, "default"},
		{"nil config", ``, "hook", "claude", nil, NativeRespect, "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg Configuration
			if tc.cfg != "" {
				cfg = policyCfg(t, tc.cfg)
			}
			got, origin := ResolveNativePolicy(cfg, entries[tc.entry], tc.source, tc.host)
			if got != tc.want || origin != tc.origin {
				t.Fatalf("resolveNativePolicy = (%s, %s), want (%s, %s)", got, origin, tc.want, tc.origin)
			}
		})
	}
}

func TestValidateNativeSuggestions(t *testing.T) {
	for raw, wantErr := range map[string]bool{
		`{}`: false,
		`{"native_suggestions":{"claude":"respect","codex":"shadow","t3.agy-2":"override"}}`: false,
		`{"native_suggestions":"respect"}`:                                                   true,
		`{"native_suggestions":null}`:                                                        true,
		`{"native_suggestions":{"claude":1}}`:                                                true,
		`{"native_suggestions":{"claude":"native"}}`:                                         true,
		`{"native_suggestions":{"Claude":"respect"}}`:                                        true,
		`{"native_suggestions":{"-claude":"respect"}}`:                                       true,
		`{"native_suggestions":{"cla ude":"respect"}}`:                                       true,
		`{"native_suggestions":{"claude":"Override"}}`:                                       true,
		`{"native_suggestions":["claude", "respect"]}`:                                       true,
	} {
		if err := ValidateNativeSuggestions(policyCfg(t, raw)); (err != nil) != wantErr {
			t.Errorf("validateNativeSuggestions(%s) = %v, want error %v", raw, err, wantErr)
		}
	}
}
