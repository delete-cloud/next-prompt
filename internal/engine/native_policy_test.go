package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

// ---------------------------------------------------------------- suggest checkpoints

type pausedRecall struct {
	entered chan struct{}
	resume  chan struct{}
	err     error
	msgs    []store.Record
}

func stubRecall(t *testing.T, p *pausedRecall) {
	t.Helper()
	orig := RecallHistoryFn
	RecallHistoryFn = func(_ store.App, ctx context.Context, _, _ string, _ *float64) ([]store.Record, error) {
		p.entered <- struct{}{}
		<-p.resume
		return p.msgs, p.err
	}
	t.Cleanup(func() { RecallHistoryFn = orig })
}

func TestSuggestPausedSessionHistoryFlipToRespect(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		msgs []store.Record
	}{
		{"recall error", errors.New("recall exploded"), nil},
		{"recall cancelled", context.Canceled, nil},
		{"recall messages", nil, []store.Record{{"role": "assistant", "content": "测试过了。"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testutil.ScratchApp(t)
			model := testutil.NewPolicyModel(t, "一起改掉", false)
			testutil.WritePolicyConfig(t, a, `{"history":["recall"],"native_suggestions":{"devin":"override"}}`)
			p := &pausedRecall{entered: make(chan struct{}, 1), resume: make(chan struct{}), err: tc.err, msgs: tc.msgs}
			stubRecall(t, p)
			abort := func() bool {
				cfg, _ := a.LoadConfig()
				policy, _ := store.ResolveNativePolicy(cfg, store.EntryAdapter, "devin", nil)
				return policy != store.NativeOverride
			}
			stop := store.Record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "测试过了。", "ts": 1.0}
			errs := make(chan error, 1)
			go func() { errs <- Suggest(a, context.Background(), stop, a.Config(), nil, nil, DeliveryHook, nil, abort) }()
			<-p.entered
			testutil.WritePolicyConfig(t, a, `{"history":["recall"],"native_suggestions":{"devin":"respect"}}`)
			close(p.resume)
			if err := <-errs; !errors.Is(err, store.ErrPolicySuppressed) {
				t.Fatalf("suggest = %v, want errPolicySuppressed", err)
			}
			testutil.AssertAbsent(t, a, "ignored.json", "daily_cap.json", "events.jsonl", "errors.log")
			if model.Calls.Load() != 0 {
				t.Fatal("model called after the flip")
			}
		})
	}

	// Control: without a flip, a recall error is logged and the prediction proceeds.
	t.Run("no flip logs", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		testutil.NewPolicyModel(t, "一起改掉", false)
		testutil.WritePolicyConfig(t, a, `{"history":["recall"]}`)
		p := &pausedRecall{entered: make(chan struct{}, 1), resume: make(chan struct{}), err: errors.New("recall exploded")}
		close(p.resume)
		stubRecall(t, p)
		stop := store.Record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "测试过了。", "ts": 1.0}
		if err := Suggest(a, context.Background(), stop, a.Config(), nil, nil, DeliveryHook, nil, func() bool { return false }); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(a.Path("errors.log"))
		if !strings.Contains(string(data), "history.recall") || !strings.Contains(strings.Join(testutil.EventKinds(t, a), ","), "prediction") {
			t.Fatalf("errors.log %q, events %v", data, testutil.EventKinds(t, a))
		}
	})

	// A cancelled context is not an error worth logging either.
	t.Run("cancelled context", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		testutil.WritePolicyConfig(t, a, `{"history":["recall"]}`)
		p := &pausedRecall{entered: make(chan struct{}, 1), resume: make(chan struct{}), err: errors.New("killed")}
		close(p.resume)
		stubRecall(t, p)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if reader, msgs := SessionHistory(a, ctx, a.Config(), "devin", "S", nil, nil); reader != "hook" || msgs != nil {
			t.Fatalf("sessionHistory = %s %v", reader, msgs)
		}
		testutil.AssertAbsent(t, a, "errors.log")
	})
}

func TestSuggestAbortCheckpoints(t *testing.T) {
	stop := store.Record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "测试过了。", "ts": 1.0}
	t.Run("entry", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		delivered := false
		err := Suggest(a, context.Background(), store.Record{"sid": "S", "skip": "failed"}, nil, nil, nil, DeliveryUI,
			func(store.Record) (bool, error) { delivered = true; return false, nil }, func() bool { return true })
		if !errors.Is(err, store.ErrPolicySuppressed) || delivered {
			t.Fatalf("suggest = %v delivered=%v", err, delivered)
		}
	})
	t.Run("suppress no_model", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		t.Setenv("NEXT_PROMPT_MODEL", "")
		calls := 0
		abort := func() bool { calls++; return calls > 1 }
		if err := Suggest(a, context.Background(), stop, store.Configuration{}, nil, nil, DeliveryHook, nil, abort); !errors.Is(err, store.ErrPolicySuppressed) {
			t.Fatalf("suggest = %v", err)
		}
		testutil.AssertAbsent(t, a, "events.jsonl", "errors.log")
	})
	t.Run("suppress no_assistant", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		testutil.NewPolicyModel(t, "x", false)
		calls := 0
		abort := func() bool { calls++; return calls > 2 }
		empty := store.CopyRecord(stop)
		empty["assistant"] = ""
		if err := Suggest(a, context.Background(), empty, store.Configuration{}, nil, nil, DeliveryHook, nil, abort); !errors.Is(err, store.ErrPolicySuppressed) {
			t.Fatalf("suggest = %v", err)
		}
		testutil.AssertAbsent(t, a, "events.jsonl", "errors.log", "daily_cap.json")
	})
	t.Run("post predict", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		model := testutil.NewPolicyModel(t, "一起改掉", true)
		var flipped atomic.Bool
		delivered := false
		errs := make(chan error, 1)
		go func() {
			errs <- Suggest(a, context.Background(), stop, store.Configuration{}, nil, nil, DeliveryUI,
				func(store.Record) (bool, error) { delivered = true; return true, nil }, flipped.Load)
		}()
		model.WaitEntered(t)
		flipped.Store(true)
		close(model.Release)
		if err := <-errs; !errors.Is(err, store.ErrPolicySuppressed) || delivered {
			t.Fatalf("suggest = %v delivered=%v", err, delivered)
		}
		if kinds := testutil.EventKinds(t, a); len(kinds) != 0 {
			t.Fatalf("events after post-predict abort: %v", kinds)
		}
	})
	t.Run("delivery refused", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		testutil.NewPolicyModel(t, "一起改掉", false)
		err := Suggest(a, context.Background(), stop, store.Configuration{}, nil, nil, DeliveryUI,
			func(store.Record) (bool, error) { return false, store.ErrPolicySuppressed }, nil)
		if !errors.Is(err, store.ErrPolicySuppressed) {
			t.Fatalf("suggest = %v", err)
		}
		testutil.AssertAbsent(t, a, "errors.log")
		if kinds := testutil.EventKinds(t, a); len(kinds) != 0 {
			t.Fatalf("events after refused delivery: %v", kinds)
		}
	})
}

func TestDailyCapShadowHalf(t *testing.T) {
	a := testutil.ScratchApp(t)
	expect := func(shadow bool, cap int, ok bool, reason string) {
		t.Helper()
		got, why, err := reserveDailyCap(a, cap, nil, shadow)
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

	b := testutil.ScratchApp(t)
	got, why, _ := reserveDailyCap(b, 1, nil, true)
	if got || why != "shadow_cap" {
		t.Fatalf("cap=1 shadow = %v %q", got, why)
	}
	if got, _, _ := reserveDailyCap(b, 1, nil, false); !got {
		t.Fatal("cap=1 must keep the slot for live sources")
	}
	if !IsNonModelFilter("shadow_cap") {
		t.Fatal("shadow_cap must not count as a model call")
	}

	// Through suggest: a shadow refusal is a filtered prediction that does not count.
	c := testutil.ScratchApp(t)
	testutil.NewPolicyModel(t, "x", false)
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "1")
	stop := store.Record{"kind": "stop", "stop_id": "s1", "source": "devin", "sid": "S", "assistant": "ok", "ts": 1.0}
	if err := Suggest(c, context.Background(), stop, store.Configuration{}, nil, nil, DeliveryShadow, nil, nil); err != nil {
		t.Fatal(err)
	}
	events, _ := c.Events(0)
	if len(events) != 1 || events[0]["filter"] != "shadow_cap" || events[0]["shadow"] != true {
		t.Fatalf("shadow cap event = %v", events)
	}
}

func TestLatestSuggestionSkipsShadow(t *testing.T) {
	a := testutil.ScratchApp(t)
	now := store.Timestamp(time.Now())
	if err := a.Append(
		store.Record{"v": 1, "kind": "stop", "ts": now - 3, "stop_id": "a", "sid": "S1", "source": "claude"},
		store.Record{"v": 1, "kind": "prediction", "ts": now - 2, "stop_id": "a", "sid": "S1", "source": "claude", "text": "live"},
		store.Record{"v": 1, "kind": "stop", "ts": now - 1, "stop_id": "b", "sid": "S2", "source": "claude"},
		store.Record{"v": 1, "kind": "prediction", "ts": now, "stop_id": "b", "sid": "S2", "source": "claude", "text": "shadowed", "shadow": true},
	); err != nil {
		t.Fatal(err)
	}
	pred, _, err := LatestSuggestion(a, 1800, "")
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
	testutil.QuietHostEnv(t)
	a := testutil.FreshApp(t)
	big := map[string]any{"hook_event_name": "Stop", "session_id": "H", "last_assistant_message": strings.Repeat("长", 200_000)}
	data, _ := json.Marshal(big)
	input, done := hookPipe(t, data)
	if err := handleHook(a, "claude", "", input); err != nil {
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
	testutil.AssertAbsent(t, a, "")

	// A malformed config still resolves silently to the default.
	testutil.WritePolicyConfig(t, a, `{"native_suggestions":`)
	input, _ = hookPipe(t, []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"H","prompt":"hi"}`))
	if err := handleHook(a, "claude", "", input); err != nil {
		t.Fatal(err)
	}
	testutil.AssertAbsent(t, a, "errors.log", "events.jsonl", "jobs")
}

func TestHookPolicyAfterHostRewrite(t *testing.T) {
	testutil.QuietHostEnv(t)
	a := testutil.FreshApp(t)
	prompt := []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"G","prompt":"hi","cwd":"/tmp"}`)
	// Grok runs Claude's hook file: its own (override) policy applies.
	t.Setenv("GROK_SESSION_ID", "G")
	input, _ := hookPipe(t, prompt)
	if err := handleHook(a, "claude", "", input); err != nil {
		t.Fatal(err)
	}
	events, _ := a.Events(0)
	if len(events) != 1 || events[0]["source"] != "grok" {
		t.Fatalf("grok compat events = %v", events)
	}
	// Explicit claude override re-enables Claude hooks.
	t.Setenv("GROK_SESSION_ID", "")
	testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"claude":"override"}}`)
	input, _ = hookPipe(t, []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"C","prompt":"hi","cwd":"/tmp"}`))
	if err := handleHook(a, "claude", "", input); err != nil {
		t.Fatal(err)
	}
	if kinds := testutil.EventKinds(t, a); len(kinds) != 2 {
		t.Fatalf("claude override events = %v", kinds)
	}
}

func stubSpawn(t *testing.T, fail error) *[]string {
	t.Helper()
	var paths []string
	orig := spawnWorkerFn
	spawnWorkerFn = func(_ store.App, path string) error {
		paths = append(paths, path)
		return fail
	}
	t.Cleanup(func() { spawnWorkerFn = orig })
	return &paths
}

func readJob(t *testing.T, path string) Job {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var j Job
	if err := json.Unmarshal(data, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestHookShadowFreezesJobAndPredictsSilently(t *testing.T) {
	testutil.QuietHostEnv(t)
	a := testutil.FreshApp(t)
	testutil.NewPolicyModel(t, "一起改掉", false)
	testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"claude":"shadow"}}`)
	spawned := stubSpawn(t, nil)
	input, _ := hookPipe(t, []byte(`{"hook_event_name":"Stop","session_id":"H","cwd":"/tmp","last_assistant_message":"测试过了。"}`))
	if err := handleHook(a, "claude", "", input); err != nil {
		t.Fatal(err)
	}
	if len(*spawned) != 1 {
		t.Fatalf("spawned %v", *spawned)
	}
	if j := readJob(t, (*spawned)[0]); !j.Shadow {
		t.Fatalf("job not frozen as shadow: %+v", j)
	}
	// The policy changing afterwards does not affect the queued job.
	testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"claude":"override"}}`)
	if err := RunJob(a, (*spawned)[0]); err != nil {
		t.Fatal(err)
	}
	events, _ := a.Events(0)
	pred := events[len(events)-1]
	if _, has := pred["delivered"]; pred["kind"] != "prediction" || pred["shadow"] != true || has || pred["notified"] != nil {
		t.Fatalf("shadow worker prediction = %v", pred)
	}
}

func TestStartWorkerBoundsJob(t *testing.T) {
	a := testutil.ScratchApp(t)
	spawned := stubSpawn(t, nil)
	var prompts []string
	for i := 0; i < 10; i++ {
		prompts = append(prompts, fmt.Sprintf("p%d %s", i, strings.Repeat("x", 2000)))
	}
	var history []store.Record
	for i := 0; i < 12; i++ {
		history = append(history, store.Record{"role": "user", "content": fmt.Sprintf("m%d %s", i, strings.Repeat("y", 5000))})
	}
	original := prompts[9]
	if err := startWorker(a, Job{Stop: store.Record{"stop_id": "x1", "sid": "S"}, Transcript: prompts, History: history, Shadow: true}); err != nil {
		t.Fatal(err)
	}
	j := readJob(t, (*spawned)[0])
	if len(j.Transcript) != 4 || !strings.HasPrefix(j.Transcript[0], "p6 ") || j.Transcript[3] != Clip(original, 500, 300) {
		t.Fatalf("transcript = %d %q", len(j.Transcript), j.Transcript[0][:5])
	}
	if len(j.History) != 8 || !strings.HasPrefix(store.Str(j.History[0]["content"]), "m4 ") ||
		store.Str(j.History[7]["content"]) != Clip(store.Str(history[11]["content"]), 400, 2200) || !j.Shadow {
		t.Fatalf("history = %d", len(j.History))
	}
	if prompts[9] != original || len(store.Str(history[11]["content"])) < 5000 {
		t.Fatal("startWorker mutated its caller's slices")
	}
}

func adapterTurn(source string, host store.Record) string {
	turn := store.Record{"source": source, "sid": "A1", "cwd": "/tmp", "prompt": "跑下测试", "assistant": "测试过了。",
		"outcome": "completed", "history": []store.Record{{"role": "user", "content": "跑下测试"}, {"role": "assistant", "content": "测试过了。"}}}
	if host != nil {
		turn["host"] = host
	}
	data, _ := json.Marshal(turn)
	return string(data)
}

func TestAdapterPolicies(t *testing.T) {
	testutil.QuietHostEnv(t)
	run := func(a store.App, input string) []store.Record {
		t.Helper()
		var messages []store.Record
		var sid any
		err := handleAdapterEnd(a, strings.NewReader(input), &sid, func(message store.Record) (bool, error) {
			messages = append(messages, message)
			return message["type"] == "suggestion", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return messages
	}

	t.Run("host native respected", func(t *testing.T) {
		a := testutil.FreshApp(t)
		model := testutil.NewPolicyModel(t, "x", false)
		var out bytes.Buffer
		if err := handleAdapterStart(a, strings.NewReader(adapterTurn("claude", store.Record{"native_suggestions": true})), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"reason": "native_respected"`) {
			t.Fatalf("turn-start = %s", out.String())
		}
		messages := run(a, adapterTurn("claude", store.Record{"native_suggestions": true}))
		if len(messages) != 1 || messages[0]["reason"] != "native_respected" || model.Calls.Load() != 0 {
			t.Fatalf("turn = %v", messages)
		}
		testutil.AssertAbsent(t, a, "")
	})

	t.Run("claude default override for paseo", func(t *testing.T) {
		a := testutil.FreshApp(t)
		testutil.NewPolicyModel(t, "一起改掉", false)
		messages := run(a, adapterTurn("Claude", store.Record{"native_suggestions": "true"}))
		if len(messages) != 1 || messages[0]["type"] != "suggestion" || messages[0]["text"] != "一起改掉" {
			t.Fatalf("turn = %v", messages)
		}
	})

	t.Run("shadow spawns detached worker", func(t *testing.T) {
		a := testutil.FreshApp(t)
		model := testutil.NewPolicyModel(t, "x", false)
		testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"claude":"shadow"}}`)
		spawned := stubSpawn(t, nil)
		messages := run(a, adapterTurn("claude", nil))
		if len(messages) != 1 || messages[0]["reason"] != "native_shadow" || model.Calls.Load() != 0 || len(*spawned) != 1 {
			t.Fatalf("turn = %v spawned %v", messages, *spawned)
		}
		j := readJob(t, (*spawned)[0])
		if !j.Shadow || len(j.History) != 2 || j.History[1]["content"] != "测试过了。" {
			t.Fatalf("job = %+v", j)
		}
	})

	t.Run("shadow worker failure still clears", func(t *testing.T) {
		a := testutil.FreshApp(t)
		testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"claude":"shadow"}}`)
		stubSpawn(t, errors.New("spawn failed"))
		messages := run(a, adapterTurn("claude", nil))
		data, _ := os.ReadFile(a.Path("errors.log"))
		if len(messages) != 1 || messages[0]["reason"] != "native_shadow" || !strings.Contains(string(data), "turn.shadow_worker") {
			t.Fatalf("turn = %v errors %q", messages, data)
		}
	})
}
