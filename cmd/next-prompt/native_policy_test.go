package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------- fixtures

func writePolicyConfig(t *testing.T, a app, raw string) {
	t.Helper()
	if err := os.MkdirAll(a.data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.path("config.json"), []byte(raw+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func policyCfg(t *testing.T, raw string) configuration {
	t.Helper()
	var cfg configuration
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// policyModel is a stub model endpoint. With block set, each request waits for release (or for the
// client to go away) and signals entered first.
type policyModel struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func newPolicyModel(t *testing.T, suggestion string, block bool) *policyModel {
	t.Helper()
	m := &policyModel{entered: make(chan struct{}, 8), release: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
		m.calls.Add(1)
		if block {
			m.entered <- struct{}{}
			select {
			case <-m.release:
			case <-req.Context().Done():
				return
			}
		}
		fmt.Fprintf(w, `{"model":"stub","content":[{"type":"text","text":%q}],"stop_reason":"end_turn"}`, "<next>"+suggestion+"</next>")
	}))
	t.Cleanup(func() {
		select {
		case <-m.release:
		default:
			close(m.release)
		}
		server.Close()
	})
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	t.Setenv("NEXT_PROMPT_TOKEN", "fixture")
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	return m
}

func (m *policyModel) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-m.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("model was never called")
	}
}

func quietHostEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"NEXT_PROMPT_SHIM", "NP_SHADOW_SHIM", "NEXT_PROMPT_DISABLE", "NP_SHADOW_DISABLE",
		"LODY_TITLE_AGENT", "GROK_SESSION_ID", "GROK_HOOK_EVENT"} {
		t.Setenv(name, "")
	}
	stubAncestry(t, nil)
}

func assertAbsent(t *testing.T, a app, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Stat(a.path(name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s must not exist (err=%v)", name, err)
		}
	}
}

func eventKinds(t *testing.T, a app) []string {
	t.Helper()
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, str(e["kind"]))
	}
	return kinds
}

func freshApp(t *testing.T) app {
	t.Helper()
	dir := t.TempDir()
	return app{home: filepath.Join(dir, "home"), data: filepath.Join(dir, "data")}
}

// ---------------------------------------------------------------- resolver

func TestResolveNativePolicyPrecedence(t *testing.T) {
	entries := map[string]policyEntry{"hook": entryHook, "adapter": entryAdapter, "acp": entryACP,
		"claude-shim": entryClaudeShim, "install": entryInstall, "inspect": entryInspect}
	native, notNative, stringy := record{"native_suggestions": true}, record{"native_suggestions": false}, record{"native_suggestions": "true"}
	for _, tc := range []struct {
		name, cfg, entry, source string
		host                     record
		want                     nativePolicy
		origin                   string
	}{
		// 1. explicit config applies to every entry point and beats every other signal.
		{"config hook", `{"native_suggestions":{"claude":"override"}}`, "hook", "claude", nil, nativeOverride, "config"},
		{"config adapter beats host", `{"native_suggestions":{"claude":"shadow"}}`, "adapter", "claude", native, nativeShadow, "config"},
		{"config acp", `{"native_suggestions":{"devin":"respect"}}`, "acp", "devin", notNative, nativeRespect, "config"},
		{"config shim beats legacy", `{"native_suggestions":{"claude":"respect"},"claude_suggestion":"native"}`, "claude-shim", "claude", nil, nativeRespect, "config"},
		{"config install", `{"native_suggestions":{"codex":"respect"}}`, "install", "codex", nil, nativeRespect, "config"},
		{"config inspect", `{"native_suggestions":{"claude":"shadow"}}`, "inspect", "claude", nil, nativeShadow, "config"},
		{"source normalized", `{"native_suggestions":{"claude":"override"}}`, "hook", "  Claude ", nil, nativeOverride, "config"},
		{"config keys exact lowercase", `{"native_suggestions":{"Claude":"override"}}`, "hook", "claude", nil, nativeRespect, "default"},
		{"invalid value falls through", `{"native_suggestions":{"claude":"native"}}`, "hook", "claude", nil, nativeRespect, "default"},
		{"non-string value falls through", `{"native_suggestions":{"claude":true}}`, "adapter", "claude", nil, nativeOverride, "default"},
		{"non-object falls through", `{"native_suggestions":"respect"}`, "hook", "codex", nil, nativeOverride, "default"},
		// 2. legacy claude_suggestion is scoped to the shim.
		{"legacy shim", `{"claude_suggestion":"native"}`, "claude-shim", "claude", nil, nativeShadow, "legacy-shim"},
		{"legacy ignored by hook", `{"claude_suggestion":"native"}`, "hook", "claude", nil, nativeRespect, "default"},
		{"legacy ignored by adapter", `{"claude_suggestion":"native"}`, "adapter", "claude", nil, nativeOverride, "default"},
		{"legacy ignored by install", `{"claude_suggestion":"native"}`, "install", "claude", nil, nativeRespect, "default"},
		// 3. claude-np is an explicit opt-in.
		{"shim opt-in", `{}`, "claude-shim", "claude", nil, nativeOverride, "shim-opt-in"},
		{"shim opt-in ignores host", `{}`, "claude-shim", "claude", native, nativeOverride, "shim-opt-in"},
		// 4. strict boolean host signal on adapters and ACP only.
		{"adapter host native", `{}`, "adapter", "claude", native, nativeRespect, "host-signal"},
		{"acp host native", `{}`, "acp", "devin", native, nativeRespect, "host-signal"},
		{"acp host not native", `{}`, "acp", "devin", notNative, nativeOverride, "host-signal"},
		{"string signal ignored", `{}`, "adapter", "claude", stringy, nativeOverride, "default"},
		{"hook ignores host signal", `{}`, "hook", "codex", native, nativeOverride, "default"},
		// 5. defaults.
		{"hook claude default", `{}`, "hook", "claude", nil, nativeRespect, "default"},
		{"hook codex default", `{}`, "hook", "codex", nil, nativeOverride, "default"},
		{"install claude default", `{}`, "install", "claude", nil, nativeRespect, "default"},
		{"inspect grok default", `{}`, "inspect", "grok", nil, nativeOverride, "default"},
		{"adapter claude default", `{}`, "adapter", "claude", nil, nativeOverride, "default"},
		{"acp default", `{}`, "acp", "Claude", nil, nativeOverride, "default"},
		{"nil config", ``, "hook", "claude", nil, nativeRespect, "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg configuration
			if tc.cfg != "" {
				cfg = policyCfg(t, tc.cfg)
			}
			got, origin := resolveNativePolicy(cfg, entries[tc.entry], tc.source, tc.host)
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
		if err := validateNativeSuggestions(policyCfg(t, raw)); (err != nil) != wantErr {
			t.Errorf("validateNativeSuggestions(%s) = %v, want error %v", raw, err, wantErr)
		}
	}
}

func TestLoadConfigSilentNeverWrites(t *testing.T) {
	a := freshApp(t)
	if _, err := a.loadConfigSilent(); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, a, "")
	writePolicyConfig(t, a, `{"native_suggestions":`)
	if _, err := a.loadConfigSilent(); err == nil {
		t.Fatal("malformed config must report an error")
	}
	assertAbsent(t, a, "errors.log", "jobs", "events.jsonl")
}

// ---------------------------------------------------------------- next-prompt native

func runNative(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	out, _ := captureStdout(t, func() error {
		code = run(append([]string{"native"}, args...))
		return nil
	})
	return code, out
}

func TestNativeCommand(t *testing.T) {
	a := freshApp(t)
	t.Setenv("NEXT_PROMPT_HOME", a.data)
	for _, args := range [][]string{{"claude"}, {"claude", "respect", "extra"}, {"Claude", "respect"},
		{"-x", "respect"}, {"claude", "native"}, {"claude", "Respect"}, {"cla ude", "respect"}} {
		if code, _ := runNative(t, args...); code != 2 {
			t.Fatalf("native %v exit = %d, want 2", args, code)
		}
	}
	assertAbsent(t, a, "config.json")

	code, out := runNative(t)
	if code != 0 || !strings.Contains(out, "claude  respect (default hooks/install; claude-np shim: override unless configured; adapters: override unless configured or host signals native)") ||
		!strings.Contains(out, "codex   override (default hooks/install;") {
		t.Fatalf("inspect = %d %q", code, out)
	}

	writePolicyConfig(t, a, `{"model":["stub"],"claude_suggestion":"native","native_suggestions":{"zz":"shadow","agy":"respect"}}`)
	_, out = runNative(t)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], "claude-np shim: shadow via legacy claude_suggestion") ||
		!strings.HasPrefix(lines[2], "agy     respect  (configured)") || !strings.HasPrefix(lines[3], "zz      shadow  (configured)") {
		t.Fatalf("inspect with legacy and extra keys:\n%s", out)
	}

	code, out = runNative(t, "claude", "override")
	cfg, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || strings.TrimSpace(out) != "claude  override  (configured)" || cfg["claude_suggestion"] != nil ||
		nativeSuggestionEntries(cfg)["claude"] != "override" || len(nativeSuggestionEntries(cfg)) != 3 || string(cfg["model"]) == "" {
		t.Fatalf("set claude override = %d %q %v", code, out, cfg)
	}

	// default removes the key and any stale legacy setting; an empty map is removed.
	writePolicyConfig(t, a, `{"claude_suggestion":"native","native_suggestions":{"claude":"shadow"}}`)
	code, out = runNative(t, "claude", "default")
	cfg, _ = a.loadConfig()
	if code != 0 || !strings.HasPrefix(out, "claude  respect (default hooks/install; claude-np shim: override") ||
		cfg["claude_suggestion"] != nil || cfg["native_suggestions"] != nil {
		t.Fatalf("default = %d %q %v", code, out, cfg)
	}

	runNative(t, "codex", "respect")
	runNative(t, "agy", "shadow")
	runNative(t, "codex", "default")
	cfg, _ = a.loadConfig()
	if got := nativeSuggestionEntries(cfg); len(got) != 1 || got["agy"] != "shadow" {
		t.Fatalf("native_suggestions after default = %v", got)
	}

	// Invalid native_suggestions must fail loudly on inspect instead of silently showing defaults.
	for _, raw := range []string{`"respect"`, `{"claude":"native"}`, `{"Claude":"respect"}`, `{"claude":1}`} {
		badApp := freshApp(t)
		t.Setenv("NEXT_PROMPT_HOME", badApp.data)
		writePolicyConfig(t, badApp, `{"native_suggestions":`+raw+`}`)
		if code, out := runNative(t); code == 0 {
			t.Fatalf("native inspect with invalid %s exited 0, out=%q", raw, out)
		}
	}
	// Non-object native_suggestions must also fail loudly on set instead of silently wiping it.
	badObj := freshApp(t)
	t.Setenv("NEXT_PROMPT_HOME", badObj.data)
	writePolicyConfig(t, badObj, `{"native_suggestions":"respect"}`)
	if code, out := runNative(t, "claude", "override"); code == 0 {
		t.Fatalf("native set over non-object native_suggestions exited 0, out=%q", out)
	}
}

// ---------------------------------------------------------------- suggest checkpoints

type pausedRecall struct {
	entered chan struct{}
	resume  chan struct{}
	err     error
	msgs    []record
}

func stubRecall(t *testing.T, p *pausedRecall) {
	t.Helper()
	orig := recallHistoryFn
	recallHistoryFn = func(_ app, ctx context.Context, _, _ string, _ *float64) ([]record, error) {
		p.entered <- struct{}{}
		<-p.resume
		return p.msgs, p.err
	}
	t.Cleanup(func() { recallHistoryFn = orig })
}

func TestSuggestPausedSessionHistoryFlipToRespect(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		msgs []record
	}{
		{"recall error", errors.New("recall exploded"), nil},
		{"recall cancelled", context.Canceled, nil},
		{"recall messages", nil, []record{{"role": "assistant", "content": "测试过了。"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := scratchApp(t)
			model := newPolicyModel(t, "一起改掉", false)
			writePolicyConfig(t, a, `{"history":["recall"],"native_suggestions":{"devin":"override"}}`)
			p := &pausedRecall{entered: make(chan struct{}, 1), resume: make(chan struct{}), err: tc.err, msgs: tc.msgs}
			stubRecall(t, p)
			abort := func() bool {
				cfg, _ := a.loadConfigSilent()
				policy, _ := resolveNativePolicy(cfg, entryAdapter, "devin", nil)
				return policy != nativeOverride
			}
			stop := record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "测试过了。", "ts": 1.0}
			errs := make(chan error, 1)
			go func() { errs <- a.suggest(context.Background(), stop, a.config(), nil, nil, deliveryHook, nil, abort) }()
			<-p.entered
			writePolicyConfig(t, a, `{"history":["recall"],"native_suggestions":{"devin":"respect"}}`)
			close(p.resume)
			if err := <-errs; !errors.Is(err, errPolicySuppressed) {
				t.Fatalf("suggest = %v, want errPolicySuppressed", err)
			}
			assertAbsent(t, a, "ignored.json", "daily_cap.json", "events.jsonl", "errors.log")
			if model.calls.Load() != 0 {
				t.Fatal("model called after the flip")
			}
		})
	}

	// Control: without a flip, a recall error is logged and the prediction proceeds.
	t.Run("no flip logs", func(t *testing.T) {
		a := scratchApp(t)
		newPolicyModel(t, "一起改掉", false)
		writePolicyConfig(t, a, `{"history":["recall"]}`)
		p := &pausedRecall{entered: make(chan struct{}, 1), resume: make(chan struct{}), err: errors.New("recall exploded")}
		close(p.resume)
		stubRecall(t, p)
		stop := record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "测试过了。", "ts": 1.0}
		if err := a.suggest(context.Background(), stop, a.config(), nil, nil, deliveryHook, nil, func() bool { return false }); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(a.path("errors.log"))
		if !strings.Contains(string(data), "history.recall") || !strings.Contains(strings.Join(eventKinds(t, a), ","), "prediction") {
			t.Fatalf("errors.log %q, events %v", data, eventKinds(t, a))
		}
	})

	// A cancelled context is not an error worth logging either.
	t.Run("cancelled context", func(t *testing.T) {
		a := scratchApp(t)
		writePolicyConfig(t, a, `{"history":["recall"]}`)
		p := &pausedRecall{entered: make(chan struct{}, 1), resume: make(chan struct{}), err: errors.New("killed")}
		close(p.resume)
		stubRecall(t, p)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if reader, msgs := a.sessionHistory(ctx, a.config(), "devin", "S", nil, nil); reader != "hook" || msgs != nil {
			t.Fatalf("sessionHistory = %s %v", reader, msgs)
		}
		assertAbsent(t, a, "errors.log")
	})
}

func TestSuggestAbortCheckpoints(t *testing.T) {
	stop := record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "测试过了。", "ts": 1.0}
	t.Run("entry", func(t *testing.T) {
		a := scratchApp(t)
		delivered := false
		err := a.suggest(context.Background(), record{"sid": "S", "skip": "failed"}, nil, nil, nil, deliveryUI,
			func(record) (bool, error) { delivered = true; return false, nil }, func() bool { return true })
		if !errors.Is(err, errPolicySuppressed) || delivered {
			t.Fatalf("suggest = %v delivered=%v", err, delivered)
		}
	})
	t.Run("suppress no_model", func(t *testing.T) {
		a := scratchApp(t)
		t.Setenv("NEXT_PROMPT_MODEL", "")
		calls := 0
		abort := func() bool { calls++; return calls > 1 }
		if err := a.suggest(context.Background(), stop, configuration{}, nil, nil, deliveryHook, nil, abort); !errors.Is(err, errPolicySuppressed) {
			t.Fatalf("suggest = %v", err)
		}
		assertAbsent(t, a, "events.jsonl", "errors.log")
	})
	t.Run("suppress no_assistant", func(t *testing.T) {
		a := scratchApp(t)
		newPolicyModel(t, "x", false)
		calls := 0
		abort := func() bool { calls++; return calls > 2 }
		empty := copyRecord(stop)
		empty["assistant"] = ""
		if err := a.suggest(context.Background(), empty, configuration{}, nil, nil, deliveryHook, nil, abort); !errors.Is(err, errPolicySuppressed) {
			t.Fatalf("suggest = %v", err)
		}
		assertAbsent(t, a, "events.jsonl", "errors.log", "daily_cap.json")
	})
	t.Run("post predict", func(t *testing.T) {
		a := scratchApp(t)
		model := newPolicyModel(t, "一起改掉", true)
		var flipped atomic.Bool
		delivered := false
		errs := make(chan error, 1)
		go func() {
			errs <- a.suggest(context.Background(), stop, configuration{}, nil, nil, deliveryUI,
				func(record) (bool, error) { delivered = true; return true, nil }, flipped.Load)
		}()
		model.waitEntered(t)
		flipped.Store(true)
		close(model.release)
		if err := <-errs; !errors.Is(err, errPolicySuppressed) || delivered {
			t.Fatalf("suggest = %v delivered=%v", err, delivered)
		}
		if kinds := eventKinds(t, a); len(kinds) != 0 {
			t.Fatalf("events after post-predict abort: %v", kinds)
		}
	})
	t.Run("delivery refused", func(t *testing.T) {
		a := scratchApp(t)
		newPolicyModel(t, "一起改掉", false)
		err := a.suggest(context.Background(), stop, configuration{}, nil, nil, deliveryUI,
			func(record) (bool, error) { return false, errPolicySuppressed }, nil)
		if !errors.Is(err, errPolicySuppressed) {
			t.Fatalf("suggest = %v", err)
		}
		assertAbsent(t, a, "errors.log")
		if kinds := eventKinds(t, a); len(kinds) != 0 {
			t.Fatalf("events after refused delivery: %v", kinds)
		}
	})
}

func TestSuggestDeliveryModeFields(t *testing.T) {
	stop := record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "测试过了。", "ts": 1.0}
	for _, tc := range []struct {
		mode                            deliveryMode
		wantDelivered, wantShadow, call bool
	}{
		{deliveryUI, true, false, true},
		{deliveryHook, false, false, false},
		{deliveryShadow, false, true, false},
	} {
		a := scratchApp(t)
		newPolicyModel(t, "一起改掉", false)
		called := false
		if err := a.suggest(context.Background(), stop, configuration{}, nil, nil, tc.mode,
			func(record) (bool, error) { called = true; return true, nil }, nil); err != nil {
			t.Fatal(err)
		}
		events, _ := a.events(0)
		pred := events[len(events)-1]
		_, hasDelivered := pred["delivered"]
		if called != tc.call || hasDelivered != tc.wantDelivered || (pred["shadow"] == true) != tc.wantShadow || pred["notified"] != nil {
			t.Fatalf("mode %d: called=%v prediction=%v", tc.mode, called, pred)
		}
		if tc.mode == deliveryShadow && predictionDeliveryOutcome(pred) != "shadow" {
			t.Fatalf("shadow prediction outcome = %s", predictionDeliveryOutcome(pred))
		}
	}
}

func TestDailyCapShadowHalf(t *testing.T) {
	a := scratchApp(t)
	expect := func(shadow bool, cap int, ok bool, reason string) {
		t.Helper()
		got, why, err := a.reserveDailyCap(cap, nil, shadow)
		if err != nil || got != ok || why != reason {
			t.Fatalf("reserveDailyCap(cap=%d, shadow=%v) = %v %q %v, want %v %q", cap, shadow, got, why, err, ok, reason)
		}
	}
	expect(true, 4, true, "")
	expect(true, 4, true, "")
	expect(true, 4, false, "shadow_cap")
	expect(false, 4, true, "")
	expect(false, 4, true, "")
	expect(false, 4, false, "daily_cap")
	expect(true, 4, false, "daily_cap")

	b := scratchApp(t)
	got, why, _ := b.reserveDailyCap(1, nil, true)
	if got || why != "shadow_cap" {
		t.Fatalf("cap=1 shadow = %v %q", got, why)
	}
	if got, _, _ := b.reserveDailyCap(1, nil, false); !got {
		t.Fatal("cap=1 must keep the slot for live sources")
	}
	if !isNonModelFilter("shadow_cap") {
		t.Fatal("shadow_cap must not count as a model call")
	}

	// Through suggest: a shadow refusal is a filtered prediction that does not count.
	c := scratchApp(t)
	newPolicyModel(t, "x", false)
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "1")
	stop := record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "ok", "ts": 1.0}
	if err := c.suggest(context.Background(), stop, configuration{}, nil, nil, deliveryShadow, nil, nil); err != nil {
		t.Fatal(err)
	}
	events, _ := c.events(0)
	if len(events) != 1 || events[0]["filter"] != "shadow_cap" || events[0]["shadow"] != true {
		t.Fatalf("shadow cap event = %v", events)
	}
}

func TestLatestSuggestionSkipsShadow(t *testing.T) {
	a := scratchApp(t)
	now := timestamp(time.Now())
	if err := a.append(
		record{"v": 1, "kind": "stop", "ts": now - 3, "stop_id": "a", "sid": "S1", "source": "claude"},
		record{"v": 1, "kind": "prediction", "ts": now - 2, "stop_id": "a", "sid": "S1", "source": "claude", "text": "live"},
		record{"v": 1, "kind": "stop", "ts": now - 1, "stop_id": "b", "sid": "S2", "source": "claude"},
		record{"v": 1, "kind": "prediction", "ts": now, "stop_id": "b", "sid": "S2", "source": "claude", "text": "shadowed", "shadow": true},
	); err != nil {
		t.Fatal(err)
	}
	pred, _, err := a.latestSuggestion(1800, "")
	if err != nil || pred == nil || pred["text"] != "live" {
		t.Fatalf("latestSuggestion = %v, %v", pred, err)
	}
}

// ---------------------------------------------------------------- hook, turn-start, turn

func hookPipe(t *testing.T, payload []byte) (*os.File, <-chan error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(payload)
		w.Close()
		done <- err
	}()
	t.Cleanup(func() { r.Close() })
	return r, done
}

func TestHookRespectDrainsWithoutWrites(t *testing.T) {
	quietHostEnv(t)
	a := freshApp(t)
	big := map[string]any{"hook_event_name": "Stop", "session_id": "H", "last_assistant_message": strings.Repeat("长", 200_000)}
	data, _ := json.Marshal(big)
	input, done := hookPipe(t, data)
	if err := a.handleHook("claude", "", input); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("writer got %v (stdin not drained)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hook did not drain stdin")
	}
	assertAbsent(t, a, "")

	// A malformed config still resolves silently to the default.
	writePolicyConfig(t, a, `{"native_suggestions":`)
	input, _ = hookPipe(t, []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"H","prompt":"hi"}`))
	if err := a.handleHook("claude", "", input); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, a, "errors.log", "events.jsonl", "jobs")
}

func TestHookPolicyAfterHostRewrite(t *testing.T) {
	quietHostEnv(t)
	a := freshApp(t)
	prompt := []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"G","prompt":"hi","cwd":"/tmp"}`)
	// Grok runs Claude's hook file: its own (override) policy applies.
	t.Setenv("GROK_SESSION_ID", "G")
	input, _ := hookPipe(t, prompt)
	if err := a.handleHook("claude", "", input); err != nil {
		t.Fatal(err)
	}
	events, _ := a.events(0)
	if len(events) != 1 || events[0]["source"] != "grok" {
		t.Fatalf("grok compat events = %v", events)
	}
	// Explicit claude override re-enables Claude hooks.
	t.Setenv("GROK_SESSION_ID", "")
	writePolicyConfig(t, a, `{"native_suggestions":{"claude":"override"}}`)
	input, _ = hookPipe(t, []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"C","prompt":"hi","cwd":"/tmp"}`))
	if err := a.handleHook("claude", "", input); err != nil {
		t.Fatal(err)
	}
	if kinds := eventKinds(t, a); len(kinds) != 2 {
		t.Fatalf("claude override events = %v", kinds)
	}
}

func stubSpawn(t *testing.T, fail error) *[]string {
	t.Helper()
	var paths []string
	orig := spawnWorkerFn
	spawnWorkerFn = func(_ app, path string) error {
		paths = append(paths, path)
		return fail
	}
	t.Cleanup(func() { spawnWorkerFn = orig })
	return &paths
}

func readJob(t *testing.T, path string) job {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var j job
	if err := json.Unmarshal(data, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestHookShadowFreezesJobAndPredictsSilently(t *testing.T) {
	quietHostEnv(t)
	a := freshApp(t)
	newPolicyModel(t, "一起改掉", false)
	writePolicyConfig(t, a, `{"native_suggestions":{"claude":"shadow"}}`)
	spawned := stubSpawn(t, nil)
	input, _ := hookPipe(t, []byte(`{"hook_event_name":"Stop","session_id":"H","cwd":"/tmp","last_assistant_message":"测试过了。"}`))
	if err := a.handleHook("claude", "", input); err != nil {
		t.Fatal(err)
	}
	if len(*spawned) != 1 {
		t.Fatalf("spawned %v", *spawned)
	}
	if j := readJob(t, (*spawned)[0]); !j.Shadow {
		t.Fatalf("job not frozen as shadow: %+v", j)
	}
	// The policy changing afterwards does not affect the queued job.
	writePolicyConfig(t, a, `{"native_suggestions":{"claude":"override"}}`)
	if err := a.runJob((*spawned)[0]); err != nil {
		t.Fatal(err)
	}
	events, _ := a.events(0)
	pred := events[len(events)-1]
	if _, has := pred["delivered"]; pred["kind"] != "prediction" || pred["shadow"] != true || has || pred["notified"] != nil {
		t.Fatalf("shadow worker prediction = %v", pred)
	}
}

func TestStartWorkerBoundsJob(t *testing.T) {
	a := scratchApp(t)
	spawned := stubSpawn(t, nil)
	var prompts []string
	for i := 0; i < 10; i++ {
		prompts = append(prompts, fmt.Sprintf("p%d %s", i, strings.Repeat("x", 2000)))
	}
	var history []record
	for i := 0; i < 12; i++ {
		history = append(history, record{"role": "user", "content": fmt.Sprintf("m%d %s", i, strings.Repeat("y", 5000))})
	}
	original := prompts[9]
	if err := a.startWorker(job{Stop: record{"stop_id": "x1", "sid": "S"}, Transcript: prompts, History: history, Shadow: true}); err != nil {
		t.Fatal(err)
	}
	j := readJob(t, (*spawned)[0])
	if len(j.Transcript) != 4 || !strings.HasPrefix(j.Transcript[0], "p6 ") || j.Transcript[3] != clip(original, 500, 300) {
		t.Fatalf("transcript = %d %q", len(j.Transcript), j.Transcript[0][:5])
	}
	if len(j.History) != 8 || !strings.HasPrefix(str(j.History[0]["content"]), "m4 ") ||
		str(j.History[7]["content"]) != clip(str(history[11]["content"]), 400, 2200) || !j.Shadow {
		t.Fatalf("history = %d", len(j.History))
	}
	if prompts[9] != original || len(str(history[11]["content"])) < 5000 {
		t.Fatal("startWorker mutated its caller's slices")
	}
}

func adapterTurn(source string, host record) string {
	turn := record{"source": source, "sid": "A1", "cwd": "/tmp", "prompt": "跑下测试", "assistant": "测试过了。",
		"outcome": "completed", "history": []record{{"role": "user", "content": "跑下测试"}, {"role": "assistant", "content": "测试过了。"}}}
	if host != nil {
		turn["host"] = host
	}
	data, _ := json.Marshal(turn)
	return string(data)
}

func TestAdapterPolicies(t *testing.T) {
	quietHostEnv(t)
	run := func(a app, input string) []record {
		t.Helper()
		var messages []record
		var sid any
		err := a.handleAdapterEnd(strings.NewReader(input), &sid, func(message record) (bool, error) {
			messages = append(messages, message)
			return message["type"] == "suggestion", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return messages
	}

	t.Run("host native respected", func(t *testing.T) {
		a := freshApp(t)
		model := newPolicyModel(t, "x", false)
		var out bytes.Buffer
		if err := a.handleAdapterStart(strings.NewReader(adapterTurn("claude", record{"native_suggestions": true})), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"reason": "native_respected"`) {
			t.Fatalf("turn-start = %s", out.String())
		}
		messages := run(a, adapterTurn("claude", record{"native_suggestions": true}))
		if len(messages) != 1 || messages[0]["reason"] != "native_respected" || model.calls.Load() != 0 {
			t.Fatalf("turn = %v", messages)
		}
		assertAbsent(t, a, "")
	})

	t.Run("claude default override for paseo", func(t *testing.T) {
		a := freshApp(t)
		newPolicyModel(t, "一起改掉", false)
		messages := run(a, adapterTurn("Claude", record{"native_suggestions": "true"}))
		if len(messages) != 1 || messages[0]["type"] != "suggestion" || messages[0]["text"] != "一起改掉" {
			t.Fatalf("turn = %v", messages)
		}
	})

	t.Run("shadow spawns detached worker", func(t *testing.T) {
		a := freshApp(t)
		model := newPolicyModel(t, "x", false)
		writePolicyConfig(t, a, `{"native_suggestions":{"claude":"shadow"}}`)
		spawned := stubSpawn(t, nil)
		messages := run(a, adapterTurn("claude", nil))
		if len(messages) != 1 || messages[0]["reason"] != "native_shadow" || model.calls.Load() != 0 || len(*spawned) != 1 {
			t.Fatalf("turn = %v spawned %v", messages, *spawned)
		}
		j := readJob(t, (*spawned)[0])
		if !j.Shadow || len(j.History) != 2 || j.History[1]["content"] != "测试过了。" {
			t.Fatalf("job = %+v", j)
		}
	})

	t.Run("shadow worker failure still clears", func(t *testing.T) {
		a := freshApp(t)
		writePolicyConfig(t, a, `{"native_suggestions":{"claude":"shadow"}}`)
		stubSpawn(t, errors.New("spawn failed"))
		messages := run(a, adapterTurn("claude", nil))
		data, _ := os.ReadFile(a.path("errors.log"))
		if len(messages) != 1 || messages[0]["reason"] != "native_shadow" || !strings.Contains(string(data), "turn.shadow_worker") {
			t.Fatalf("turn = %v errors %q", messages, data)
		}
	})
}

// ---------------------------------------------------------------- claude-shim

func claudeLine(t *testing.T, v record) []byte {
	t.Helper()
	data, err := jsonLine(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type claudeFixture struct {
	app  app
	shim *claudeShim
	out  *bytes.Buffer
}

func newClaudeFixture(t *testing.T) claudeFixture {
	t.Helper()
	a := scratchApp(t)
	var out bytes.Buffer
	shim := newClaudeShim(a, "", &out, record{"host": "lody"})
	t.Cleanup(shim.cancel)
	return claudeFixture{a, shim, &out}
}

func (f claudeFixture) turn(t *testing.T, uuid string) {
	t.Helper()
	f.shim.readInput(claudeLine(t, record{"type": "user", "session_id": "S", "uuid": uuid, "message": record{"content": "跑测试"}}))
	for _, msg := range []record{
		{"type": "assistant", "session_id": "S", "message": record{"content": []record{{"type": "text", "text": "测试过了。"}}}},
		{"type": "result", "subtype": "success", "session_id": "S", "result": "测试过了。", "user_message_uuids": []string{uuid}},
	} {
		if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
			t.Fatal(err)
		}
	}
}

func (f claudeFixture) native(t *testing.T) {
	t.Helper()
	if err := f.shim.writeOutput(claudeLine(t, record{"type": "prompt_suggestion", "session_id": "S", "suggestion": "原生建议"})); err != nil {
		t.Fatal(err)
	}
}

func (f claudeFixture) suggestions(t *testing.T) []string {
	t.Helper()
	f.shim.outMu.Lock()
	defer f.shim.outMu.Unlock()
	var texts []string
	for _, line := range bytes.Split(f.out.Bytes(), []byte{'\n'}) {
		if msg := decodeACP(line); msg["type"] == "prompt_suggestion" {
			texts = append(texts, str(msg["suggestion"]))
		}
	}
	return texts
}

func TestClaudeShimInFlightFlipToRespect(t *testing.T) {
	f := newClaudeFixture(t)
	model := newPolicyModel(t, "一起改掉", true)
	f.turn(t, "u1")
	model.waitEntered(t)
	writePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"respect"}}`)
	// The resumed native frame is forwarded untouched and unlogged; the switch cancels the predictor.
	f.native(t)
	f.shim.workers.Wait()
	if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议" {
		t.Fatalf("stdout suggestions = %v", got)
	}
	if kinds := eventKinds(t, f.app); strings.Join(kinds, ",") != "prompt,stop" {
		t.Fatalf("events = %v", kinds)
	}
	assertAbsent(t, f.app, "errors.log")

	// Later turns under respect write nothing and call no model.
	f.turn(t, "u2")
	f.native(t)
	f.shim.workers.Wait()
	if kinds := eventKinds(t, f.app); len(kinds) != 2 || model.calls.Load() != 1 {
		t.Fatalf("events after respected turn = %v, calls %d", kinds, model.calls.Load())
	}
}

func TestClaudeShimDeliverRecheckWithoutCancel(t *testing.T) {
	f := newClaudeFixture(t)
	model := newPolicyModel(t, "一起改掉", true)
	f.turn(t, "u1")
	model.waitEntered(t)
	writePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"shadow"}}`)
	close(model.release)
	f.shim.workers.Wait()
	if got := f.suggestions(t); len(got) != 0 {
		t.Fatalf("injected after switching to shadow: %v", got)
	}
	if kinds := eventKinds(t, f.app); strings.Join(kinds, ",") != "prompt,stop" {
		t.Fatalf("events = %v", kinds)
	}
	assertAbsent(t, f.app, "errors.log")
}

func TestClaudeShimShadowAndLegacy(t *testing.T) {
	for name, cfg := range map[string]string{
		"shadow": `{"native_suggestions":{"claude":"shadow"}}`,
		"legacy": `{"claude_suggestion":"native"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newClaudeFixture(t)
			newPolicyModel(t, "一起改掉", false)
			writePolicyConfig(t, f.app, cfg)
			f.turn(t, "u1")
			f.native(t)
			f.shim.workers.Wait()
			if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议" {
				t.Fatalf("stdout suggestions = %v", got)
			}
			events, _ := f.app.events(0)
			var pred, alt record
			for _, e := range events {
				switch e["kind"] {
				case "prediction":
					pred = e
				case "prediction_alt":
					alt = e
				}
			}
			if _, has := pred["delivered"]; pred == nil || has || pred["shadow"] != true || alt == nil || alt["text"] != "原生建议" {
				t.Fatalf("events = %v", events)
			}
		})
	}
}

func TestClaudeShimOverrideReplacesNative(t *testing.T) {
	f := newClaudeFixture(t)
	newPolicyModel(t, "一起改掉", false)
	f.turn(t, "u1")
	f.shim.workers.Wait()
	f.native(t)
	if got := f.suggestions(t); len(got) != 1 || got[0] != "一起改掉" {
		t.Fatalf("stdout suggestions = %v", got)
	}
	if kinds := strings.Join(eventKinds(t, f.app), ","); kinds != "prompt,stop,prediction,prediction_alt" {
		t.Fatalf("events = %s", kinds)
	}
}

func TestClaudeShimPolicyCacheRace(t *testing.T) {
	f := newClaudeFixture(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f.shim.state.Lock()
					_ = f.shim.currentPolicy()
					f.shim.state.Unlock()
					_ = f.shim.currentPolicy()
				}
			}
		}()
	}
	for i, mode := range []string{"respect", "shadow", "override", "respect"} {
		writePolicyConfig(t, f.app, fmt.Sprintf(`{"native_suggestions":{"claude":%q},"n":%d}`, mode, i))
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	if got := f.shim.currentPolicy(); got != nativeRespect {
		t.Fatalf("currentPolicy = %s", got)
	}
}

// ---------------------------------------------------------------- acp-shim

func acpNativeFrame(t *testing.T, id any) []byte {
	t.Helper()
	msg := record{"jsonrpc": "2.0", "method": acpSuggestionMethod, "params": record{"sessionId": "S", "suggestionId": "n1",
		"result": record{"type": "completed", "text": "原生"}}}
	if id != nil {
		msg["id"] = id
	}
	return testACPLine(t, msg)
}

func acpTurn(t *testing.T, s *acpProxy, id int) {
	t.Helper()
	sendACPPrompt(t, s, id, "S", "跑下测试")
	updateACP(t, s, "S", "agent_message_chunk", "测试过了。", nil)
	responseACP(t, s, id, "end_turn")
}

func TestACPShadowNonNativeAgent(t *testing.T) {
	f := newACPWireFixture(t, "提交吧")
	writePolicyConfig(t, f.app, `{"native_suggestions":{"devin":"shadow"}}`)
	if connectACP(t, f.proxy, true, false) != nil {
		t.Fatal("shadow must not claim suggestions")
	}
	acpTurn(t, f.proxy, 2)
	awaitACP(t, "shadow prediction", func() bool { return len(recordsOfKind(f.events(t), "prediction")) == 1 })
	events := f.events(t)
	pred := recordsOfKind(events, "prediction")[0]
	if _, has := pred["delivered"]; events[0]["state"] != "shadow" || has || pred["shadow"] != true || len(f.text(t)) != 0 {
		t.Fatalf("events = %v wire %v", events, f.text(t))
	}
}

func TestACPNativeAgentOverrideAndFlips(t *testing.T) {
	f := newACPWireFixture(t, "提交吧")
	s := f.proxy
	writePolicyConfig(t, f.app, `{"native_suggestions":{"devin":"override"}}`)
	if connectACP(t, s, true, true) != nil {
		t.Fatal("a native agent's initialize must pass through")
	}
	// Pure native notifications are replaced; requests with an id always pass.
	if err := s.forwardAgent(acpNativeFrame(t, nil)); err != nil {
		t.Fatal(err)
	}
	if out, drop := s.fromAgent(acpNativeFrame(t, 7)); out != nil || drop {
		t.Fatal("a request must never be dropped")
	}
	if len(f.text(t)) != 0 {
		t.Fatalf("native notification forwarded under override: %v", f.text(t))
	}
	acpTurn(t, s, 2)
	awaitACP(t, "override delivery", func() bool { return len(recordsOfKind(f.events(t), "prediction")) == 1 })
	events := f.events(t)
	if events[0]["state"] != "active_override" || recordsOfKind(events, "prediction")[0]["delivered"] != true {
		t.Fatalf("events = %v", events)
	}
	if got := f.text(t); len(got) != 2 || got[1] != "提交吧" {
		t.Fatalf("wire = %v", got)
	}

	// Live switch to respect: native frames pass again and turns write nothing.
	writePolicyConfig(t, f.app, `{"native_suggestions":{"devin":"respect"}}`)
	if err := s.forwardAgent(acpNativeFrame(t, nil)); err != nil {
		t.Fatal(err)
	}
	before := len(f.events(t))
	acpTurn(t, s, 3)
	time.Sleep(100 * time.Millisecond)
	if got := f.text(t); len(got) != 3 || got[2] != "原生" || len(f.events(t)) != before {
		t.Fatalf("respect: wire %v events %v", got, f.events(t))
	}

	// Repeated initialize resets both capability flags.
	s.fromHost(testACPLine(t, record{"id": 9, "method": "initialize", "params": record{"clientCapabilities": record{}}}))
	s.mu.Lock()
	reset := !s.agentHasNative && !s.claimedNative && !s.canInject()
	s.mu.Unlock()
	if !reset {
		t.Fatal("initialize did not reset native capability state")
	}
}

func TestACPInFlightFlipSuppressesDelivery(t *testing.T) {
	a := scratchApp(t)
	model := newPolicyModel(t, "提交吧", true)
	var wire bytes.Buffer
	s := newACPProxy(a, "devin", &wire)
	t.Cleanup(s.drain)
	connectACP(t, s, true, false)
	acpTurn(t, s, 2)
	model.waitEntered(t)
	writePolicyConfig(t, a, `{"native_suggestions":{"devin":"respect"}}`)
	close(model.release)
	time.Sleep(200 * time.Millisecond)
	s.drain()
	s.outMu.Lock()
	got := wire.String()
	s.outMu.Unlock()
	if strings.Contains(got, "提交吧") {
		t.Fatalf("injected after switching to respect: %s", got)
	}
	if preds := recordsOfKind(func() []record { e, _ := a.events(0); return e }(), "prediction"); len(preds) != 0 {
		t.Fatalf("prediction appended after the switch: %v", preds)
	}
	assertAbsent(t, a, "errors.log")
}

func TestACPLazyDirsUnderRespect(t *testing.T) {
	a := freshApp(t)
	model := newPolicyModel(t, "x", false)
	var wire bytes.Buffer
	s := newACPProxyWithHost(a, "devin", &wire, record{"host": "t3code"})
	connectACP(t, s, true, true)
	acpTurn(t, s, 2)
	s.drain()
	if model.calls.Load() != 0 {
		t.Fatal("model called for a respected native agent")
	}
	assertAbsent(t, a, "")

	// Override writes lazily into a directory created on first use.
	b := freshApp(t)
	s = newACPProxyWithHost(b, "devin", &wire, record{"host": "t3code"})
	connectACP(t, s, true, false)
	acpTurn(t, s, 2)
	awaitACP(t, "lazy events", func() bool { e, _ := b.events(0); return len(recordsOfKind(e, "prediction")) == 1 })
	s.drain()
}

func TestACPNonSupportingHostOverrideKeepsLast(t *testing.T) {
	f := newACPWireFixture(t, "提交吧")
	connectACP(t, f.proxy, false, false)
	acpTurn(t, f.proxy, 2)
	awaitACP(t, "prediction", func() bool { return len(recordsOfKind(f.events(t), "prediction")) == 1 })
	f.app.append(record{"v": 1, "kind": "noop"})
	pred, _, err := f.app.latestSuggestion(1800, "")
	if err != nil || pred == nil || pred["delivered"] != false || pred["shadow"] != nil {
		t.Fatalf("latestSuggestion = %v %v", pred, err)
	}
}

// ---------------------------------------------------------------- install, status, doctor

type installFixture struct {
	app    app
	claude string
	codex  string
}

func newInstallFixture(t *testing.T, claude, codex string, grok bool) installFixture {
	t.Helper()
	a := scratchApp(t)
	f := installFixture{a, filepath.Join(a.home, ".claude", "settings.json"), filepath.Join(a.home, ".codex", "hooks.json")}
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
	orig := grokDetected
	grokDetected = func(string) bool { return grok }
	t.Cleanup(func() { grokDetected = orig })
	return f
}

func (f installFixture) run(t *testing.T, wanted []string, remove bool) string {
	t.Helper()
	out, err := captureStdout(t, func() error { return f.app.installHostHooks(wanted, "/opt/np/next-prompt", t.TempDir(), remove) })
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
			hasOwnedHook(f.claude) || !hasOwnedHook(f.codex) || strings.Index(out, "codex") > strings.Index(out, "claude") {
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
	})
	t.Run("grok compat installs claude", func(t *testing.T) {
		f := newInstallFixture(t, "{}\n", "", true)
		out := f.run(t, nil, false)
		if !strings.Contains(out, "claude  installed for Grok compat (~/.codex/hooks.json absent; idle for Claude under native=respect)") || !hasOwnedHook(f.claude) ||
			strings.Contains(out, "grok    note") {
			t.Fatalf("out:\n%s", out)
		}
	})
	t.Run("grok with codex installed skips claude", func(t *testing.T) {
		f := newInstallFixture(t, "{}\n", "{}\n", true)
		if out := f.run(t, nil, false); !strings.Contains(out, "claude  skipped") || hasOwnedHook(f.claude) {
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
		if !strings.Contains(out, "claude  installed in: ") || !hasOwnedHook(f.claude) ||
			!strings.Contains(out, "note: native policy for claude is 'respect' (Claude turns are skipped; Grok compat still runs). Run 'next-prompt native claude shadow' or 'override' to enable Claude hooks.") {
			t.Fatalf("out:\n%s", out)
		}
		if out := f.run(t, []string{"claude"}, true); !strings.Contains(out, "removed from") || hasOwnedHook(f.claude) {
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
		writePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"override"}}`)
		if out := f.run(t, nil, false); !strings.Contains(out, "claude  installed in: ") || !hasOwnedHook(f.claude) {
			t.Fatalf("out:\n%s", out)
		}
	})
	t.Run("uninstall removes under respect", func(t *testing.T) {
		f := newInstallFixture(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x hook --source claude # next-prompt hook"}]}]}}`, "", false)
		if out := f.run(t, nil, true); !strings.Contains(out, "claude  removed from") || hasOwnedHook(f.claude) {
			t.Fatalf("out:\n%s", out)
		}
	})
}

func TestStatusNativeLabels(t *testing.T) {
	for _, tc := range []struct {
		owned  bool
		policy nativePolicy
		want   string
	}{
		{true, nativeRespect, "installed (native=respect; idle for claude)"},
		{false, nativeRespect, "native (respect)"},
		{true, nativeShadow, "installed (native=shadow)"},
		{true, nativeOverride, "installed"},
		{false, nativeShadow, "MISSING"},
		{false, nativeOverride, "MISSING"},
	} {
		if got := hookStatusLabel(tc.owned, "claude", tc.policy); got != tc.want {
			t.Errorf("hookStatusLabel(%v, %s) = %q, want %q", tc.owned, tc.policy, got, tc.want)
		}
	}
	a := freshApp(t)
	t.Setenv("PASEO_HOME", filepath.Join(a.home, ".paseo"))
	out, err := captureStdout(t, a.status)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "hook claude  native (respect)") || !strings.Contains(out, "hook codex   MISSING") ||
		!strings.Contains(out, "native policy: claude=respect (default), claude-np=override (shim-opt-in), codex=override (default)") {
		t.Fatalf("status:\n%s", out)
	}
	writePolicyConfig(t, a, `{"claude_suggestion":"native"}`)
	out, _ = captureStdout(t, a.status)
	if !strings.Contains(out, "claude-np=shadow (legacy-shim)") {
		t.Fatalf("status legacy:\n%s", out)
	}
}

func runDoctor(t *testing.T, a app) (int, string) {
	t.Helper()
	var code int
	out, err := captureStdout(t, func() error {
		var err error
		code, err = a.doctor(7, false)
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
			a := scratchApp(t)
			writePolicyConfig(t, a, `{"model":["magpie:stub"],"native_suggestions":`+raw+`}`)
			if code, out := runDoctor(t, a); code != 1 || !strings.Contains(out, "native_suggestions") {
				t.Fatalf("%s: code %d\n%s", raw, code, out)
			}
		}
	})

	t.Run("respect with claude hook advises", func(t *testing.T) {
		f := newInstallFixture(t, owned, "", false)
		writePolicyConfig(t, f.app, `{"model":["magpie:stub"]}`)
		if code, out := runDoctor(t, f.app); code != 0 || !strings.Contains(out, advisory) {
			t.Fatalf("code %d\n%s", code, out)
		}
	})
	t.Run("grok detected suppresses advice", func(t *testing.T) {
		f := newInstallFixture(t, owned, "", true)
		writePolicyConfig(t, f.app, `{"model":["magpie:stub"]}`)
		if _, out := runDoctor(t, f.app); strings.Contains(out, advisory) {
			t.Fatalf("advice despite Grok:\n%s", out)
		}
	})
	t.Run("compat events suppress advice", func(t *testing.T) {
		now := timestamp(time.Now())
		for _, source := range []string{"grok", "devin", "codex"} {
			f := newInstallFixture(t, owned, "", false)
			writePolicyConfig(t, f.app, `{"model":["magpie:stub"]}`)
			if err := f.app.append(record{"v": 1, "kind": "prompt", "ts": now, "sid": "x", "source": source, "host": record{"host": "ghostty"}}); err != nil {
				t.Fatal(err)
			}
			if _, out := runDoctor(t, f.app); strings.Contains(out, advisory) {
				t.Fatalf("%s: advice despite compat events:\n%s", source, out)
			}
		}
		// Codex events with Codex's own hook installed are not Claude-file compat.
		f := newInstallFixture(t, owned, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x hook --source codex # next-prompt hook"}]}]}}`, false)
		writePolicyConfig(t, f.app, `{"model":["magpie:stub"]}`)
		f.app.append(record{"v": 1, "kind": "prompt", "ts": now, "sid": "x", "source": "codex", "host": record{}})
		if _, out := runDoctor(t, f.app); !strings.Contains(out, advisory) {
			t.Fatalf("missing advice:\n%s", out)
		}
	})
	t.Run("shadow does not advise", func(t *testing.T) {
		f := newInstallFixture(t, owned, "", false)
		writePolicyConfig(t, f.app, `{"model":["magpie:stub"],"native_suggestions":{"claude":"shadow"}}`)
		if _, out := runDoctor(t, f.app); strings.Contains(out, advisory) {
			t.Fatalf("advice under shadow:\n%s", out)
		}
	})

	sdkShadow := func(t *testing.T, a app, shim bool) {
		t.Helper()
		now := timestamp(time.Now())
		host := record{"host": "lody", "env": record{"CLAUDE_CODE_ENTRYPOINT": "sdk-ts"}}
		if shim {
			host["shim"] = true
		}
		for i := 0; i < 3; i++ {
			id := fmt.Sprintf("k%d", i)
			if err := a.append(
				record{"v": 1, "kind": "stop", "ts": now - 10, "stop_id": id, "sid": "s", "source": "claude", "host": host, "assistant": "ok"},
				record{"v": 1, "kind": "prediction", "ts": now - 9, "stop_id": id, "sid": "s", "source": "claude", "text": "继续", "filter": nil},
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
			a := scratchApp(t)
			writePolicyConfig(t, a, `{"model":["magpie:stub"]`+tc.policy+`}`)
			sdkShadow(t, a, tc.shim)
			if _, out := runDoctor(t, a); strings.Contains(out, "without claude-np shim") != tc.want {
				t.Fatalf("warning want %v:\n%s", tc.want, out)
			}
		})
	}
}
