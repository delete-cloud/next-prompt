package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func readHerdrStateFile(t *testing.T, a store.App) HerdrState {
	t.Helper()
	raw, err := os.ReadFile(HerdrStatePath(a))
	if err != nil {
		t.Fatalf("read herdr state: %v", err)
	}
	var state HerdrState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("unmarshal herdr state %q: %v", string(raw), err)
	}
	return state
}

func herdrHost(env map[string]any) store.Record {
	return store.Record{"host": "herdr", "env": env}
}

func startStubPredictionServer(t *testing.T, reply string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := json.Marshal(map[string]any{
			"model": "stub-model",
			"choices": []map[string]any{
				{"message": map[string]any{"content": reply}},
			},
		})
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")
	t.Setenv("NEXT_PROMPT_MODEL", "magpie:stub")
}

func TestHerdrTerminalID(t *testing.T) {
	cases := []struct {
		name string
		host any
		want string
	}{
		{"nil host", nil, ""},
		{"non-map host", "herdr", ""},
		{"missing env", store.Record{"host": "herdr"}, ""},
		{"HC_TERMINAL_ID preferred over HERDR_PANE_ID (map[string]any)", store.Record{
			"env": map[string]any{"HC_TERMINAL_ID": "  t7  ", "HERDR_PANE_ID": "pane-2"},
		}, "t7"},
		{"HC_TERMINAL_ID preferred over HERDR_PANE_ID (map[string]string)", store.Record{
			"env": map[string]string{"HC_TERMINAL_ID": "t9", "HERDR_PANE_ID": "pane-2"},
		}, "t9"},
		{"falls back to HERDR_PANE_ID when HC_TERMINAL_ID blank", store.Record{
			"env": map[string]any{"HC_TERMINAL_ID": "   ", "HERDR_PANE_ID": " pane-4 \n"},
		}, "pane-4"},
		{"refuses whitespace-only values", store.Record{
			"env": map[string]any{"HC_TERMINAL_ID": "\t ", "HERDR_PANE_ID": "  "},
		}, ""},
		{"non-string env values ignored", store.Record{
			"env": map[string]any{"HC_TERMINAL_ID": 42, "HERDR_PANE_ID": true},
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HerdrTerminalID(tc.host); got != tc.want {
				t.Fatalf("HerdrTerminalID(%#v) = %q, want %q", tc.host, got, tc.want)
			}
		})
	}
}

func TestHerdrStateLifecycleCreateClearAcceptAndPause(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	startStubPredictionServer(t, "<next>run go test -race ./...</next>")

	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	cfg := a.Config()
	now := store.Timestamp(time.Now())

	// 1. Live prediction in DeliveryHook creates herdr/state.json with exact schema and 0600 perms.
	stop1, err := RecordTurnEnd(a, store.Record{
		"source":    "codex",
		"sid":       "sess-1",
		"assistant": "Updated the parser. Want me to run the race tests?",
		"ts":        now - 10,
		"host":      herdrHost(map[string]any{"HC_TERMINAL_ID": "t7"}),
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stop1, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	state := readHerdrStateFile(t, a)
	if state.V != 1 || state.UpdatedAt <= 0 || state.Paused {
		t.Fatalf("unexpected state header: %+v", state)
	}
	entry, ok := state.Terminals["t7"]
	if !ok {
		t.Fatalf("missing terminal t7 in state: %+v", state)
	}
	if entry.ID != store.Str(stop1["stop_id"]) || entry.Text != "run go test -race ./..." ||
		entry.Source != "codex" || entry.SID != "sess-1" || entry.TS <= 0 || entry.ModelID != "magpie:stub" {
		t.Fatalf("unexpected t7 entry: %+v", entry)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(HerdrStatePath(a))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0600 {
			t.Fatalf("state.json mode = %#o, want 0600", mode)
		}
	}

	// 2. Second terminal in DeliveryUI using preceding prompt's HERDR_PANE_ID (stop omits host).
	if _, err := TurnStarted(a, store.Record{
		"source": "claude",
		"sid":    "sess-2",
		"prompt": "check the build",
		"ts":     now - 8,
		"host":   herdrHost(map[string]any{"HERDR_PANE_ID": "pane-2"}),
	}); err != nil {
		t.Fatal(err)
	}
	stop2, err := RecordTurnEnd(a, store.Record{
		"source":    "claude",
		"sid":       "sess-2",
		"assistant": "Build is green. Ready to run tests?",
		"ts":        now - 6,
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stop2, cfg, nil, nil, DeliveryUI, func(m store.Record) (bool, error) {
		return m["type"] == "suggestion", nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	state = readHerdrStateFile(t, a)
	if len(state.Terminals) != 2 || state.Terminals["pane-2"].ID != store.Str(stop2["stop_id"]) {
		t.Fatalf("expected t7 and pane-2 in state, got %+v", state.Terminals)
	}

	// 3. Paused toggle sync updates "paused" atomically while preserving terminals.
	if err := a.Toggle("disabled", true); err != nil {
		t.Fatal(err)
	}
	SyncHerdrPaused(a)
	state = readHerdrStateFile(t, a)
	if !state.Paused || len(state.Terminals) != 2 {
		t.Fatalf("expected paused=true with 2 terminals, got %+v", state)
	}
	if err := a.Toggle("disabled", false); err != nil {
		t.Fatal(err)
	}
	SyncHerdrPaused(a)
	state = readHerdrStateFile(t, a)
	if state.Paused || len(state.Terminals) != 2 {
		t.Fatalf("expected paused=false with 2 terminals, got %+v", state)
	}

	// 4. TurnStarted clears only that terminal (even when host omits HC_TERMINAL_ID via (source, sid)).
	if _, err := TurnStarted(a, store.Record{
		"source": "codex",
		"sid":    "sess-1",
		"prompt": "run go test -race ./...",
		"ts":     now - 4,
	}); err != nil {
		t.Fatal(err)
	}
	state = readHerdrStateFile(t, a)
	if _, exists := state.Terminals["t7"]; exists {
		t.Fatalf("expected t7 cleared on TurnStarted, got %+v", state.Terminals)
	}
	if _, exists := state.Terminals["pane-2"]; !exists {
		t.Fatalf("expected pane-2 preserved when t7 started new turn, got %+v", state.Terminals)
	}

	// 5. Accepted removes matching stop_id from state.json.
	if err := Accepted(a, store.Str(stop2["stop_id"]), "paste", ""); err != nil {
		t.Fatal(err)
	}
	state = readHerdrStateFile(t, a)
	if len(state.Terminals) != 0 {
		t.Fatalf("expected pane-2 cleared on Accepted, got %+v", state.Terminals)
	}

	// 6. Re-populate t7, then verify skipped RecordTurnEnd (cancelled) clears it.
	stop3, err := RecordTurnEnd(a, store.Record{
		"source":    "codex",
		"sid":       "sess-1",
		"assistant": "All tests passed. Should I open a PR?",
		"ts":        now - 3,
		"host":      herdrHost(map[string]any{"HC_TERMINAL_ID": "t7"}),
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stop3, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := readHerdrStateFile(t, a).Terminals["t7"]; !ok {
		t.Fatal("expected t7 populated before cancelled turn")
	}
	if _, err := RecordTurnEnd(a, store.Record{
		"source":    "codex",
		"sid":       "sess-1",
		"outcome":   "cancelled",
		"assistant": "partial",
		"ts":        now - 2,
		"host":      herdrHost(map[string]any{"HC_TERMINAL_ID": "t7"}),
	}, cfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := readHerdrStateFile(t, a).Terminals["t7"]; ok {
		t.Fatal("expected t7 cleared on cancelled RecordTurnEnd")
	}

	// 7. Re-populate t7, then verify filtered prediction (shadow or filtered text) clears it.
	stop4, err := RecordTurnEnd(a, store.Record{
		"source":    "codex",
		"sid":       "sess-1",
		"assistant": "Ready to commit?",
		"ts":        now - 1.5,
		"host":      herdrHost(map[string]any{"HC_TERMINAL_ID": "t7"}),
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stop4, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := readHerdrStateFile(t, a).Terminals["t7"]; !ok {
		t.Fatal("expected t7 populated before shadow prediction")
	}
	stop5, err := RecordTurnEnd(a, store.Record{
		"source":    "codex",
		"sid":       "sess-1",
		"assistant": "Done refactoring.",
		"ts":        now - 1,
		"host":      herdrHost(map[string]any{"HC_TERMINAL_ID": "t7"}),
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stop5, cfg, nil, nil, DeliveryShadow, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := readHerdrStateFile(t, a).Terminals["t7"]; ok {
		t.Fatal("expected t7 cleared when DeliveryShadow ran")
	}

	// 8. Re-populate t7, then verify empty-assistant RecordTurnEnd (no_assistant) clears it.
	if err := setHerdrTerminal(a, "t7", HerdrTerminalSuggestion{
		ID: "stop-prev", Text: "prev", Source: "codex", SID: "sess-1", TS: now - 0.5,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordTurnEnd(a, store.Record{
		"source":    "codex",
		"sid":       "sess-1",
		"assistant": "",
		"ts":        now - 0.4,
		"host":      herdrHost(map[string]any{"HC_TERMINAL_ID": "t7"}),
	}, cfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := readHerdrStateFile(t, a).Terminals["t7"]; ok {
		t.Fatal("expected t7 cleared on empty-assistant RecordTurnEnd")
	}

	// 9. Re-populate t7, then verify filtered/no_model Suggest clears it.
	if err := setHerdrTerminal(a, "t7", HerdrTerminalSuggestion{
		ID: "stop-prev2", Text: "prev2", Source: "codex", SID: "sess-1", TS: now - 0.3,
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXT_PROMPT_MODEL", "off")
	stop6, err := RecordTurnEnd(a, store.Record{
		"source":    "codex",
		"sid":       "sess-1",
		"assistant": "Finished everything.",
		"ts":        now - 0.2,
		"host":      herdrHost(map[string]any{"HC_TERMINAL_ID": "t7"}),
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stop6, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := readHerdrStateFile(t, a).Terminals["t7"]; ok {
		t.Fatal("expected t7 cleared on no_model suppression")
	}
}

func TestHerdrStateStalePredictionClearsOldButPreservesNewerStop(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	startStubPredictionServer(t, "<next>run lint</next>")

	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	cfg := a.Config()
	now := store.Timestamp(time.Now())
	host := herdrHost(map[string]any{"HC_TERMINAL_ID": "t1"})

	// Case A: stale prediction clears an older suggestion for t1 when a prompt moved on.
	if err := setHerdrTerminal(a, "t1", HerdrTerminalSuggestion{
		ID: "old-stop", Text: "old text", Source: "codex", SID: "s1", TS: now - 30,
	}); err != nil {
		t.Fatal(err)
	}
	stopOld, err := RecordTurnEnd(a, store.Record{
		"source": "codex", "sid": "s1", "assistant": "Finished step 1.", "ts": now - 20, "host": host,
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Append prompt directly (simulating a race without TurnStarted clearing first).
	if err := a.Append(store.Record{
		"v": 1, "kind": "prompt", "source": "codex", "sid": "s1", "ts": now - 15, "prompt": "next", "host": host,
	}); err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stopOld, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := readHerdrStateFile(t, a).Terminals["t1"]; ok {
		t.Fatal("expected stale prediction to clear old suggestion for t1")
	}

	// Case B: stale older prediction must NOT clobber a newer stop's already-published suggestion.
	stopFirst, err := RecordTurnEnd(a, store.Record{
		"source": "codex", "sid": "s2", "assistant": "First reply.", "ts": now - 10, "host": host,
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	stopNewer, err := RecordTurnEnd(a, store.Record{
		"source": "codex", "sid": "s2", "assistant": "Second reply.", "ts": now - 5, "host": host,
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := setHerdrTerminal(a, "t1", HerdrTerminalSuggestion{
		ID: store.Str(stopNewer["stop_id"]), Text: "newer suggestion", Source: "codex", SID: "s2", TS: now - 4,
	}); err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stopFirst, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, ok := readHerdrStateFile(t, a).Terminals["t1"]
	if !ok || got.ID != store.Str(stopNewer["stop_id"]) || got.Text != "newer suggestion" {
		t.Fatalf("stale older prediction clobbered newer suggestion: ok=%v got=%+v", ok, got)
	}
}

func TestHerdrStateNonHerdrNeverCreatesHerdrDir(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	startStubPredictionServer(t, "<next>ship it</next>")

	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	cfg := a.Config()
	now := store.Timestamp(time.Now())
	nonHerdrHost := store.Record{"host": "ghostty", "env": map[string]any{"TERM_PROGRAM": "ghostty"}}

	if _, err := TurnStarted(a, store.Record{
		"source": "codex", "sid": "plain-1", "prompt": "hi", "ts": now - 10, "host": nonHerdrHost,
	}); err != nil {
		t.Fatal(err)
	}
	stop, err := RecordTurnEnd(a, store.Record{
		"source": "codex", "sid": "plain-1", "assistant": "Ready to ship?", "ts": now - 5, "host": nonHerdrHost,
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stop, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := Accepted(a, store.Str(stop["stop_id"]), "paste", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Toggle("disabled", true); err != nil {
		t.Fatal(err)
	}
	SyncHerdrPaused(a)
	if err := a.Toggle("disabled", false); err != nil {
		t.Fatal(err)
	}
	SyncHerdrPaused(a)

	if _, err := os.Lstat(a.Path("herdr")); !os.IsNotExist(err) {
		t.Fatalf("non-Herdr lifecycle must not create herdr/ directory, lstat err=%v", err)
	}
}

func TestHerdrStateCapsAt64MostRecentTerminals(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	const total = 70
	for i := 0; i < total; i++ {
		tid := fmt.Sprintf("t-%03d", i)
		if err := setHerdrTerminal(a, tid, HerdrTerminalSuggestion{
			ID:     fmt.Sprintf("stop-%03d", i),
			Text:   fmt.Sprintf("suggestion %d", i),
			Source: "codex",
			SID:    fmt.Sprintf("sess-%03d", i),
			TS:     float64(1700000000 + i),
		}); err != nil {
			t.Fatalf("setHerdrTerminal(%s): %v", tid, err)
		}
	}

	state := readHerdrStateFile(t, a)
	if len(state.Terminals) != herdrStateMaxTerminals {
		t.Fatalf("len(Terminals) = %d, want %d", len(state.Terminals), herdrStateMaxTerminals)
	}
	for i := 0; i < total-herdrStateMaxTerminals; i++ {
		tid := fmt.Sprintf("t-%03d", i)
		if _, exists := state.Terminals[tid]; exists {
			t.Fatalf("expected oldest terminal %s to be evicted", tid)
		}
	}
	for i := total - herdrStateMaxTerminals; i < total; i++ {
		tid := fmt.Sprintf("t-%03d", i)
		if _, exists := state.Terminals[tid]; !exists {
			t.Fatalf("expected newer terminal %s to be kept", tid)
		}
	}
}

func TestHerdrStateRejectsSymlinksAndHardLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink and hard-link creation permissions vary on Windows")
	}
	testutil.IsolateAmbientEnv(t)

	t.Run("symlink at herdr directory", func(t *testing.T) {
		startStubPredictionServer(t, "<next>run tests</next>")
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.Symlink(outside, a.Path("herdr")); err != nil {
			t.Fatal(err)
		}
		if err := setHerdrTerminal(a, "t1", HerdrTerminalSuggestion{ID: "st1", Text: "hi", TS: 100}); err == nil {
			t.Fatal("expected symlink herdr/ directory to be rejected")
		}
		if platform.Exists(filepath.Join(outside, "state.json")) {
			t.Fatal("writer must not create state.json through symlinked herdr/ dir")
		}

		// Live prediction must still succeed and log to errors.log (best-effort side-channel).
		now := store.Timestamp(time.Now())
		stop, err := RecordTurnEnd(a, store.Record{
			"source": "codex", "sid": "s1", "assistant": "Ready?", "ts": now,
			"host": herdrHost(map[string]any{"HC_TERMINAL_ID": "t1"}),
		}, a.Config())
		if err != nil {
			t.Fatal(err)
		}
		if err := Suggest(a, context.Background(), stop, a.Config(), nil, nil, DeliveryHook, nil, nil); err != nil {
			t.Fatalf("Suggest must not fail when herdr_state write fails: %v", err)
		}
		rawLog, err := os.ReadFile(a.Path("errors.log"))
		if err != nil || !strings.Contains(string(rawLog), "herdr_state") {
			t.Fatalf("expected herdr_state error in errors.log, got err=%v log=%q", err, string(rawLog))
		}
	})

	t.Run("symlink at state.json", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := os.MkdirAll(a.Path("herdr"), 0700); err != nil {
			t.Fatal(err)
		}
		victim := filepath.Join(t.TempDir(), "victim.json")
		if err := os.WriteFile(victim, []byte("untouched"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, HerdrStatePath(a)); err != nil {
			t.Fatal(err)
		}
		if err := setHerdrTerminal(a, "t1", HerdrTerminalSuggestion{ID: "st1", Text: "hi", TS: 100}); err == nil {
			t.Fatal("expected symlink state.json to be rejected")
		}
		got, err := os.ReadFile(victim)
		if err != nil || string(got) != "untouched" {
			t.Fatalf("victim file altered: %q (err=%v)", string(got), err)
		}
	})

	t.Run("hard-linked state.json", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := os.MkdirAll(a.Path("herdr"), 0700); err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(a.Data, "other.json")
		if err := os.WriteFile(other, []byte(`{"v":1,"terminals":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(other, HerdrStatePath(a)); err != nil {
			t.Fatal(err)
		}
		if err := setHerdrTerminal(a, "t1", HerdrTerminalSuggestion{ID: "st1", Text: "hi", TS: 100}); err == nil {
			t.Fatal("expected hard-linked state.json to be rejected")
		}
		if err := syncHerdrPaused(a); err == nil {
			t.Fatal("expected syncHerdrPaused to reject hard-linked state.json")
		}
	})
}

func TestHerdrStateConcurrentWriters(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tid := fmt.Sprintf("pane-%d", i)
			if err := setHerdrTerminal(a, tid, HerdrTerminalSuggestion{
				ID:     fmt.Sprintf("stop-%d", i),
				Text:   fmt.Sprintf("cmd %d", i),
				Source: "codex",
				SID:    fmt.Sprintf("sess-%d", i),
				TS:     float64(1700001000 + i),
			}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent setHerdrTerminal error: %v", err)
	}
	state := readHerdrStateFile(t, a)
	if len(state.Terminals) != workers {
		t.Fatalf("len(Terminals) = %d, want %d (%+v)", len(state.Terminals), workers, state.Terminals)
	}
}

func TestLatestSuggestionForTerminalIsolatesConcurrentTerminals(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	now := store.Timestamp(time.Now())

	t.Run("isolates t1 vs t2 and respects source/maxAge/ignored/shadow", func(t *testing.T) {
		a2 := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a2.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a2.Append(
			store.Record{"v": 1, "kind": "prompt", "source": "codex", "sid": "s-t1", "ts": now - 30, "prompt": "fix a",
				"host": herdrHost(map[string]any{"HC_TERMINAL_ID": "t1"})},
			store.Record{"v": 1, "kind": "stop", "source": "codex", "sid": "s-t1", "stop_id": "stop-t1", "ts": now - 25,
				"cwd": "/repo/a", "assistant": "Fixed A.", "host": herdrHost(map[string]any{"HC_TERMINAL_ID": "t1"})},
			store.Record{"v": 1, "kind": "prediction", "source": "codex", "sid": "s-t1", "stop_id": "stop-t1", "ts": now - 24,
				"text": "test module A"},

			store.Record{"v": 1, "kind": "prompt", "source": "codex", "sid": "s-t2", "ts": now - 20, "prompt": "fix b",
				"host": herdrHost(map[string]any{"HERDR_PANE_ID": "t2"})},
			store.Record{"v": 1, "kind": "stop", "source": "codex", "sid": "s-t2", "stop_id": "stop-t2", "ts": now - 15,
				"cwd": "/repo/b", "assistant": "Fixed B."},
			store.Record{"v": 1, "kind": "prediction", "source": "codex", "sid": "s-t2", "stop_id": "stop-t2", "ts": now - 14,
				"text": "test module B"},

			store.Record{"v": 1, "kind": "stop", "source": "codex", "sid": "s-t3", "stop_id": "stop-t3", "ts": now - 10,
				"assistant": "Shadow", "host": herdrHost(map[string]any{"HC_TERMINAL_ID": "t3"})},
			store.Record{"v": 1, "kind": "prediction", "source": "codex", "sid": "s-t3", "stop_id": "stop-t3", "ts": now - 9,
				"text": "shadow suggestion", "shadow": true},
		); err != nil {
			t.Fatal(err)
		}

		p1, st1, err := LatestSuggestionForTerminal(a2, 1800, "codex", "t1")
		if err != nil || p1 == nil || store.Str(p1["text"]) != "test module A" || store.Str(st1["cwd"]) != "/repo/a" {
			t.Fatalf("t1 lookup = (%+v, %+v, %v), want test module A", p1, st1, err)
		}
		p2, st2, err := LatestSuggestionForTerminal(a2, 1800, "codex", "t2")
		if err != nil || p2 == nil || store.Str(p2["text"]) != "test module B" || store.Str(st2["cwd"]) != "/repo/b" {
			t.Fatalf("t2 lookup = (%+v, %+v, %v), want test module B", p2, st2, err)
		}
		// Wrong source returns nil.
		if pWrongSrc, _, err := LatestSuggestionForTerminal(a2, 1800, "claude", "t1"); err != nil || pWrongSrc != nil {
			t.Fatalf("wrong source lookup = (%+v, %v), want nil", pWrongSrc, err)
		}
		// Shadow terminal returns nil.
		if pShadow, _, err := LatestSuggestionForTerminal(a2, 1800, "codex", "t3"); err != nil || pShadow != nil {
			t.Fatalf("shadow terminal lookup = (%+v, %v), want nil", pShadow, err)
		}
		// Tight maxAge excludes t1 (24s old) while keeping t2 (14s old).
		if pAged, _, err := LatestSuggestionForTerminal(a2, 20, "codex", "t1"); err != nil || pAged != nil {
			t.Fatalf("maxAge=20 on t1 = (%+v, %v), want nil", pAged, err)
		}
		if pFresh, _, err := LatestSuggestionForTerminal(a2, 20, "codex", "t2"); err != nil || store.Str(pFresh["text"]) != "test module B" {
			t.Fatalf("maxAge=20 on t2 = (%+v, %v), want test module B", pFresh, err)
		}

		// Starting a new turn on t1 clears ONLY t1; t2 remains live!
		if _, err := TurnStarted(a2, store.Record{
			"source": "codex", "sid": "s-t1", "prompt": "run test module A", "ts": now - 5,
			"host": herdrHost(map[string]any{"HC_TERMINAL_ID": "t1"}),
		}); err != nil {
			t.Fatal(err)
		}
		if p1After, _, err := LatestSuggestionForTerminal(a2, 1800, "codex", "t1"); err != nil || p1After != nil {
			t.Fatalf("t1 after new turn = (%+v, %v), want nil", p1After, err)
		}
		if p2After, _, err := LatestSuggestionForTerminal(a2, 1800, "codex", "t2"); err != nil || store.Str(p2After["text"]) != "test module B" {
			t.Fatalf("t2 after t1 new turn = (%+v, %v), want test module B", p2After, err)
		}

		// Starting a new session in t2 clears t2 without touching other terminals.
		if err := a2.Append(
			store.Record{"v": 1, "kind": "stop", "source": "codex", "sid": "s-t4", "stop_id": "stop-t4", "ts": now - 4,
				"assistant": "Ready 4", "host": herdrHost(map[string]any{"HC_TERMINAL_ID": "t4"})},
			store.Record{"v": 1, "kind": "prediction", "source": "codex", "sid": "s-t4", "stop_id": "stop-t4", "ts": now - 3,
				"text": "test module D"},
		); err != nil {
			t.Fatal(err)
		}
		if _, err := TurnStarted(a2, store.Record{
			"source": "claude", "sid": "s-t2-new", "prompt": "switch to claude in t2", "ts": now - 2,
			"host": herdrHost(map[string]any{"HERDR_PANE_ID": "t2"}),
		}); err != nil {
			t.Fatal(err)
		}
		if p2Switched, _, err := LatestSuggestionForTerminal(a2, 1800, "codex", "t2"); err != nil || p2Switched != nil {
			t.Fatalf("t2 after new session in same pane = (%+v, %v), want nil", p2Switched, err)
		}
		if p4, _, err := LatestSuggestionForTerminal(a2, 1800, "codex", "t4"); err != nil || store.Str(p4["text"]) != "test module D" {
			t.Fatalf("t4 after t2 switch = (%+v, %v), want test module D", p4, err)
		}

		// Ignoring s-t4 hides t4.
		if err := a2.Ignore([]string{"s-t4"}, "test"); err != nil {
			t.Fatal(err)
		}
		if p4Ignored, _, err := LatestSuggestionForTerminal(a2, 1800, "codex", "t4"); err != nil || p4Ignored != nil {
			t.Fatalf("t4 after ignore = (%+v, %v), want nil", p4Ignored, err)
		}
	})
}
