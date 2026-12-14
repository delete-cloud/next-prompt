package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestNotificationRecordsNotifiedOnHookPath(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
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

			a := store.App{Home: t.TempDir(), Data: t.TempDir()}
			if err := a.EnsureDirs(); err != nil {
				t.Fatal(err)
			}
			if err := a.Toggle("notify", true); err != nil {
				t.Fatal(err)
			}
			stop := store.Record{"v": 1, "kind": "stop", "source": "claude", "sid": "s1", "stop_id": "st1",
				"ts": store.Timestamp(time.Now()), "assistant": "改完了，要跑测试吗？"}
			if err := a.Append(stop); err != nil {
				t.Fatal(err)
			}
			if err := Suggest(a, context.Background(), stop, a.Config(), nil, nil, DeliveryHook, nil, nil); err != nil {
				t.Fatal(err)
			}
			events, err := a.Events(0)
			if err != nil {
				t.Fatal(err)
			}
			var pred store.Record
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

func TestHandleHookSkipsOrchestratedBeforeEnsureDirsAndLodySync(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	testutil.StubAncestry(t, []string{"grok", "confer", "Lody Nightly Helper"})
	t.Setenv("NEXT_PROMPT_SHIM", "")
	t.Setenv("NP_SHADOW_SHIM", "")
	t.Setenv("LODY_TITLE_AGENT", "")
	t.Setenv("NEXT_PROMPT_DISABLE", "")
	t.Setenv("NP_SHADOW_DISABLE", "")

	root := t.TempDir()
	dataDir := filepath.Join(root, "never-created")
	a := store.App{Home: root, Data: dataDir}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString(`{"hook_event_name":"UserPromptSubmit","session_id":"s1","prompt":"hello"}`)
	_ = w.Close()
	defer r.Close()

	if err := handleHook(a, "claude", "UserPromptSubmit", r); err != nil {
		t.Fatalf("handleHook returned error: %v", err)
	}
	if platform.Exists(dataDir) {
		t.Fatalf("expected orchestrated hook to exit before ensureDirs/lodySync, but %s was created", dataDir)
	}
}

func TestHandleHookDropsEmptyShutdownAndPreservesLatePrompt(t *testing.T) {
	testutil.StubAncestry(t, []string{"grok", "Lody Nightly Helper"})
	t.Setenv("NEXT_PROMPT_SHIM", "")
	t.Setenv("NP_SHADOW_SHIM", "")
	t.Setenv("LODY_TITLE_AGENT", "")
	t.Setenv("NEXT_PROMPT_DISABLE", "")
	t.Setenv("NP_SHADOW_DISABLE", "")

	runPipeHook := func(t *testing.T, a store.App, payload string) error {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.WriteString(payload)
		_ = w.Close()
		defer r.Close()
		return handleHook(a, "grok", "Stop", r)
	}

	t.Run("empty shutdown drops stop and writes no dedupe", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := runPipeHook(t, a, `{"hook_event_name":"Stop","session_id":"g1","reason":"SHUTDOWN","last_assistant_message":""}`); err != nil {
			t.Fatalf("handleHook err = %v", err)
		}
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 0 {
			t.Fatalf("expected zero events for empty shutdown stop, got %+v", events)
		}
		dedupes, _ := os.ReadDir(a.Path("dedupe"))
		if len(dedupes) != 0 {
			t.Fatalf("expected no stop dedupe entry for dropped shutdown, got %d", len(dedupes))
		}
	})

	t.Run("empty shutdown with lastUserInput preserves late prompt only", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := runPipeHook(t, a, `{"hook_event_name":"Stop","session_id":"g2","reason":"shutdown","last_assistant_message":"","lastUserInput":"先别关"}`); err != nil {
			t.Fatalf("handleHook err = %v", err)
		}
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0]["kind"] != "prompt" || events[0]["prompt"] != "先别关" {
			t.Fatalf("expected only late prompt recorded, got %+v", events)
		}
	})

	t.Run("non-empty shutdown stop is still recorded as failed", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := runPipeHook(t, a, `{"hook_event_name":"Stop","session_id":"g4","reason":"shutdown","last_assistant_message":"final reply"}`); err != nil {
			t.Fatalf("handleHook err = %v", err)
		}
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0]["kind"] != "stop" || events[0]["outcome"] != "failed" || events[0]["assistant"] != "final reply" {
			t.Fatalf("expected non-empty shutdown stop recorded as failed, got %+v", events)
		}
		prior := store.Record{"v": 1, "kind": "stop", "ts": store.Number(events[0]["ts"], 0) - 1, "stop_id": "prev", "source": "grok", "sid": "g4"}
		if !MovedOn(events, prior) {
			t.Fatal("non-empty shutdown stop should supersede prior stop in movedOn")
		}
	})

	t.Run("genuine error stop is still recorded", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := runPipeHook(t, a, `{"hook_event_name":"Stop","session_id":"g3","reason":"error","last_assistant_message":""}`); err != nil {
			t.Fatalf("handleHook err = %v", err)
		}
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0]["kind"] != "stop" || events[0]["outcome"] != "failed" || events[0]["skip"] != "failed" {
			t.Fatalf("expected genuine failed stop recorded, got %+v", events)
		}
	})
}

// A newer prompt for the session stays visible to the stale check even when more than the
// bounded tail was logged after it.
func TestStaleCheckSeesPromptBeyondBoundedTail(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>提交吧</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	cfg := a.Config()
	now := store.Timestamp(time.Now())
	stop, err := RecordTurnEnd(a, store.Record{"sid": "s1", "source": "claude", "assistant": "改好了。", "ts": now}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Append(store.Record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now + 1, "prompt": "下一句"}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(a.Path("events.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	// Late prompts from other sessions carry their turn's start time, so the tail's first record can be
	// far older than this stop even though everything in it was appended later.
	if _, err := f.Write(testutil.PaddingEvents(t, store.StaleTail+100_000, now-3600)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := Suggest(a, context.Background(), stop, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	pred := events[len(events)-1]
	if pred["kind"] != "prediction" || pred["filter"] != "stale" {
		t.Fatalf("prediction not marked stale: %#v", pred)
	}
}

func TestAuditR2_HookAbortBeforeNotifyAndAppend(t *testing.T) {
	a := testutil.ScratchApp(t)
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	var modelDone atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"<next>继续</next>"}}]}`)
		modelDone.Store(true)
	}))
	defer srv.Close()

	t.Setenv("NEXT_PROMPT_MODEL", "")
	t.Setenv("NP_SHADOW_MODEL", "")
	cfg := store.Configuration{
		"model":     json.RawMessage(`["custom:m"]`),
		"providers": json.RawMessage(fmt.Sprintf(`{"custom":{"protocol":"chat","base_url":%q,"api_key":"k"}}`, srv.URL)),
	}
	stop := store.Record{
		"v": 1, "kind": "stop", "stop_id": "st-late-abort", "sid": "s-late",
		"source": "codex", "ts": store.Timestamp(time.Now()), "assistant": "改完了。",
	}
	// Let L325 pass once after model returns so eventsAfter runs, then abort right after eventsAfter
	// (before desktop notification and event persistence).
	var postModelChecks atomic.Int32
	aborted := func() bool {
		if !modelDone.Load() {
			return false
		}
		return postModelChecks.Add(1) >= 2
	}
	err := Suggest(a, context.Background(), stop, cfg, nil, nil, DeliveryHook, nil, aborted)
	if !errors.Is(err, store.ErrPolicySuppressed) {
		t.Fatalf("suggest err = %v, want errPolicySuppressed", err)
	}
	if postModelChecks.Load() < 2 {
		t.Fatalf("expected abort check after eventsAfter, saw %d post-model checks", postModelChecks.Load())
	}
	if events, _ := a.Events(0); len(events) != 0 {
		t.Fatalf("expected no event appended after late hook abort, got %+v", events)
	}
}
