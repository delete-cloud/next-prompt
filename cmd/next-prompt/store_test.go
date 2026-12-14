package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/eval"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func appendPaddingOverTail(t *testing.T, a store.App, startTS float64) {
	t.Helper()
	pad := strings.Repeat("x", 4000)
	var batch []store.Record
	// 1100 * ~4.1 KB > 4.5 MB (> 4 MB eventTail)
	for i := 0; i < 1100; i++ {
		batch = append(batch, store.Record{
			"v": 1, "kind": "stop", "sid": "pad-session", "source": "claude",
			"stop_id": fmt.Sprintf("pad-%d", i), "ts": startTS + float64(i)*0.001, "assistant": pad,
		})
	}
	if err := a.Append(batch...); err != nil {
		t.Fatal(err)
	}
}

func TestIgnoreReconcilesLegacyAndInterruptedWritesBeyond4MBTail(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	now := store.Timestamp(time.Now())

	t.Run("pre-upgrade ignore beyond 4MB tail is bootstrapped and honored", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		// Historical ignore written at the very beginning, before >4 MB of later logs.
		if err := a.Append(store.Record{"v": 1, "kind": "ignore", "sid": "old-ignored", "ts": now - 5000, "reason": "old"}); err != nil {
			t.Fatal(err)
		}
		appendPaddingOverTail(t, a, now-4000)
		// Recent activity in old-ignored inside the 4 MB tail.
		if err := a.Append(
			store.Record{"v": 1, "kind": "prompt", "sid": "old-ignored", "source": "claude", "ts": now - 10, "prompt": "secret style"},
			store.Record{"v": 1, "kind": "stop", "sid": "old-ignored", "source": "claude", "stop_id": "old-st", "ts": now - 9, "assistant": "done"},
			store.Record{"v": 1, "kind": "prediction", "sid": "old-ignored", "source": "claude", "stop_id": "old-st", "ts": now - 8, "text": "hidden pred", "filter": nil},
		); err != nil {
			t.Fatal(err)
		}
		// Verify tail alone misses the ignore (confirming test setup genuinely spans >4 MB).
		tail, err := a.Events(store.EventTail)
		if err != nil {
			t.Fatal(err)
		}
		if store.IgnoredSessions(tail)["old-ignored"] {
			t.Fatal("test setup error: old-ignored was still inside 4 MB eventTail")
		}

		// latestSuggestion calls Path C reconcileAndLoadIgnored() -> must hide old-ignored!
		pred, _, err := engine.LatestSuggestion(a, 1800, "")
		if err != nil {
			t.Fatal(err)
		}
		if pred != nil {
			t.Fatalf("old-ignored prediction resurrected from tail: %+v", pred)
		}
		ignored, err := a.ReconcileAndLoadIgnored()
		if err != nil || !ignored["old-ignored"] {
			t.Fatalf("reconcileAndLoadIgnored = (%v, %v), want old-ignored", ignored, err)
		}
		samples := engine.StyleSamplesWithIgnored(tail, nil, ignored)
		for _, s := range samples {
			if s == "secret style" {
				t.Fatalf("ignored session prompt leaked into styleSamples: %v", samples)
			}
		}
	})

	t.Run("post-bootstrap legacy write + >4MB appends auto-reconciles without manual retry", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(store.Record{"v": 1, "kind": "prompt", "sid": "init-s", "ts": now - 6000, "prompt": "hi"}); err != nil {
			t.Fatal(err)
		}
		// Bootstrap ignored.json first.
		if _, err := a.ReconcileAndLoadIgnored(); err != nil {
			t.Fatal(err)
		}
		if !platform.Exists(a.Path("ignored.json")) {
			t.Fatal("expected ignored.json to exist after bootstrap")
		}
		// Simulate stale v0.1.3 CLI writing ONLY to events.jsonl, then >4 MB appended.
		if err := a.Append(store.Record{"v": 1, "kind": "ignore", "sid": "legacy-after", "ts": now - 5000, "reason": "v0.1.3"}); err != nil {
			t.Fatal(err)
		}
		appendPaddingOverTail(t, a, now-4000)

		// Without re-running `ignore`, reconcileAndLoadIgnored scans [synced_offset, size) and recovers it.
		ignored, err := a.ReconcileAndLoadIgnored()
		if err != nil || !ignored["legacy-after"] {
			t.Fatalf("failed to auto-reconcile legacy write beyond 4 MB: (%v, %v)", ignored, err)
		}
		saved, status, err := a.ReadIgnoredFile()
		if err != nil || status != store.IgnoredFileOK || !store.SIDSet(saved.SIDs)["legacy-after"] {
			t.Fatalf("legacy-after not persisted to ignored.json: %+v (%v, %v)", saved, status, err)
		}
	})

	t.Run("interrupted dual-write repairs cleanly on retry without duplicating event line", func(t *testing.T) {
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(
			store.Record{"v": 1, "kind": "prompt", "sid": "crash-s", "ts": now - 100, "prompt": "hi"},
			store.Record{"v": 1, "kind": "ignore", "sid": "crash-s", "ts": now - 99, "reason": "first"},
		); err != nil {
			t.Fatal(err)
		}
		// Simulate stale ignored.json that missed crash-s (e.g. crash between events write and ignored.json write).
		if err := a.WriteIgnoredFile(map[string]bool{}, 0); err != nil {
			t.Fatal(err)
		}
		out, err := testutil.CaptureStdout(t, func() error {
			return a.Ignore([]string{"crash-s"}, "retry")
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "already ignored") || !strings.Contains(out, "crash-s: ignored") {
			t.Fatalf("retry should repair missing ignored.json without falsely reporting already ignored, got %q", out)
		}
		all, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		ignoreLines := 0
		for _, e := range all {
			if e["kind"] == "ignore" && e["sid"] == "crash-s" {
				ignoreLines++
			}
		}
		if ignoreLines != 1 {
			t.Fatalf("expected 1 ignore event in events.jsonl (no duplicate), got %d", ignoreLines)
		}
		saved, status, err := a.ReadIgnoredFile()
		if err != nil || status != store.IgnoredFileOK || !store.SIDSet(saved.SIDs)["crash-s"] {
			t.Fatalf("crash-s missing from ignored.json after retry: %+v (%v, %v)", saved, status, err)
		}
	})

	t.Run("read-only report and doctor do not create ignored.json and small turns avoid rewrite churn", func(t *testing.T) {
		testutil.ClearModelEnv(t)
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(store.Record{"v": 1, "kind": "prompt", "sid": "ro-s", "ts": now - 10, "prompt": "hi"}); err != nil {
			t.Fatal(err)
		}
		if _, err := testutil.CaptureStdout(t, func() error { return eval.Report(a, 7, 5, false, false) }); err != nil {
			t.Fatal(err)
		}
		if _, err := testutil.CaptureStdout(t, func() error {
			_, err := doctor(a, 7, false)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if platform.Exists(a.Path("ignored.json")) || platform.Exists(a.Path(".next-prompt-ignored.lock")) {
			t.Fatal("read-only report/doctor created ignored.json or its lock")
		}

		// Bootstrap via Path C, then append a tiny non-ignore record -> ignored.json offset stays un-rewritten (<256 KB).
		if _, err := a.ReconcileAndLoadIgnored(); err != nil {
			t.Fatal(err)
		}
		beforeSaved, status, err := a.ReadIgnoredFile()
		if err != nil || status != store.IgnoredFileOK {
			t.Fatalf("expected ignored.json after bootstrap: (%v, %v)", status, err)
		}
		if err := a.Append(store.Record{"v": 1, "kind": "prompt", "sid": "ro-s", "ts": now - 5, "prompt": "tiny"}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ReconcileAndLoadIgnored(); err != nil {
			t.Fatal(err)
		}
		afterSaved, _, err := a.ReadIgnoredFile()
		if err != nil {
			t.Fatal(err)
		}
		if afterSaved.SyncedOffset != beforeSaved.SyncedOffset {
			t.Fatalf("small non-ignore turn unexpectedly rewrote ignored.json (offset %d -> %d)", beforeSaved.SyncedOffset, afterSaved.SyncedOffset)
		}
	})
}

func TestEvalJSONLSplitAndUnionOrdering(t *testing.T) {
	testutil.ClearModelEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"m1","choices":[{"message":{"content":"<next>跑测试</next>"}}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := store.Timestamp(time.Now())
	lodyHost := store.Record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	if err := a.Append(
		store.Record{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "st1", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "改好了"},
		store.Record{"v": 1, "kind": "prediction", "ts": now - 59, "stop_id": "st1", "sid": "s1", "source": "claude", "text": "跑测试", "filter": nil, "delivered": true},
		store.Record{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "跑测试"},
		// Legacy judge verdict in events.jsonl (DIFFERENT).
		store.Record{"v": 1, "kind": "judge", "jv": 2, "stop_id": "st1", "ts": now - 50, "text": "跑测试", "verdict": "DIFFERENT", "judge": "magpie:j1"},
	); err != nil {
		t.Fatal(err)
	}
	// Newer judge verdict for the SAME judgeID in eval.jsonl (SAME) must overwrite legacy verdict.
	if err := a.AppendEval(
		store.Record{"v": 1, "kind": "judge", "jv": 2, "stop_id": "st1", "ts": now - 40, "text": "跑测试", "verdict": "SAME", "judge": "magpie:j1"},
	); err != nil {
		t.Fatal(err)
	}

	beforeInfo, err := os.Stat(a.Path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Run a replay -> must write ONLY to eval.jsonl, leaving events.jsonl size untouched.
	if _, err := testutil.CaptureStdout(t, func() error {
		return eval.Replay(a, eval.ReplayOptions{Models: "magpie:m1,magpie:m2", Days: 7, Limit: 5})
	}); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(a.Path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Size() != beforeInfo.Size() {
		t.Fatalf("replay polluted events.jsonl (%d -> %d bytes)", beforeInfo.Size(), afterInfo.Size())
	}

	// Hot-path a.events(eventTail) must NOT contain eval.jsonl rows.
	tail, err := a.Events(store.EventTail)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tail {
		if e["kind"] == "replay" {
			t.Fatalf("replay row leaked into a.events(eventTail): %+v", e)
		}
	}

	// Union order: events.jsonl first, then eval.jsonl -> newer SAME overrides legacy DIFFERENT.
	_, merged, err := a.EventsWithEval()
	if err != nil {
		t.Fatal(err)
	}
	judges := eval.LoadJudges(merged, "magpie:j1")
	if got := judges[eval.JudgeID{Stop: "st1", Text: "跑测试"}]; got != "SAME" {
		t.Fatalf("loadJudges union verdict = %q, want SAME (eval.jsonl overriding legacy events.jsonl)", got)
	}

	// status must still count both legacy judge + new eval judge and replay records.
	statusOut, err := testutil.CaptureStdout(t, func() error { return status(a) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"judge       -       total 2", "replay      claude  total 2"} {
		if !strings.Contains(strings.Join(strings.Fields(statusOut), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("status missing %q\nfull output:\n%s", want, statusOut)
		}
	}
}

func TestIgnoredCorruptAndFutureVersionResilience(t *testing.T) {
	testutil.ClearModelEnv(t)
	now := store.Timestamp(time.Now())
	oldTS := now - 120*86400

	setup := func(t *testing.T) store.App {
		t.Helper()
		a := store.App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(
			store.Record{"v": 1, "kind": "ignore", "sid": "ign-1", "ts": oldTS, "reason": "test"},
			store.Record{"v": 1, "kind": "prompt", "sid": "old-s", "ts": oldTS, "prompt": "old"},
			store.Record{"v": 1, "kind": "stop", "sid": "ign-1", "stop_id": "ign-st", "source": "claude", "ts": now - 20, "assistant": "done"},
			store.Record{"v": 1, "kind": "prediction", "sid": "ign-1", "stop_id": "ign-st", "source": "claude", "ts": now - 19, "text": "hidden", "filter": nil},
			store.Record{"v": 1, "kind": "prompt", "sid": "ok-1", "source": "claude", "ts": now - 15, "prompt": "hi"},
			store.Record{"v": 1, "kind": "stop", "sid": "ok-1", "stop_id": "ok-st", "source": "claude", "ts": now - 10, "assistant": "ready"},
			store.Record{"v": 1, "kind": "prediction", "sid": "ok-1", "stop_id": "ok-st", "source": "claude", "ts": now - 9, "text": "继续", "filter": nil},
		); err != nil {
			t.Fatal(err)
		}
		return a
	}

	t.Run("corrupt ignored.json is rebuilt without bricking hot paths or ignore", func(t *testing.T) {
		a := setup(t)
		if err := os.WriteFile(a.Path("ignored.json"), []byte("{not valid json"), 0600); err != nil {
			t.Fatal(err)
		}
		// Read-only doctor and report succeed without rewriting corrupt file.
		if _, err := testutil.CaptureStdout(t, func() error { return eval.Report(a, 7, 5, false, false) }); err != nil {
			t.Fatalf("report failed on corrupt ignored.json: %v", err)
		}
		if _, err := testutil.CaptureStdout(t, func() error {
			code, err := doctor(a, 7, false)
			if err != nil || code != 0 {
				return fmt.Errorf("doctor code=%d err=%v", code, err)
			}
			return nil
		}); err != nil {
			t.Fatalf("doctor failed on corrupt ignored.json: %v", err)
		}
		// Path C latestSuggestion rebuilds ignored.json and honors ign-1 (returning ok-st).
		pred, st, err := engine.LatestSuggestion(a, 1800, "")
		if err != nil || pred == nil || store.Str(st["stop_id"]) != "ok-st" {
			t.Fatalf("latestSuggestion on corrupt ignored.json = (%+v, %+v, %v), want ok-st", pred, st, err)
		}
		saved, status, err := a.ReadIgnoredFile()
		if err != nil || status != store.IgnoredFileOK || !store.SIDSet(saved.SIDs)["ign-1"] {
			t.Fatalf("corrupt ignored.json was not rebuilt: (%+v, %v, %v)", saved, status, err)
		}
		// Path B ignore also rebuilds corrupt ignored.json cleanly.
		if err := os.WriteFile(a.Path("ignored.json"), []byte("garbage"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := testutil.CaptureStdout(t, func() error { return a.Ignore([]string{"ok-1"}, "rebuild") }); err != nil {
			t.Fatalf("ignore failed on corrupt ignored.json: %v", err)
		}
		saved, status, err = a.ReadIgnoredFile()
		if err != nil || status != store.IgnoredFileOK || !store.SIDSet(saved.SIDs)["ign-1"] || !store.SIDSet(saved.SIDs)["ok-1"] {
			t.Fatalf("ignore did not rebuild corrupt ignored.json: (%+v, %v, %v)", saved, status, err)
		}
	})

	t.Run("future v2 ignored.json with incompatible field types keeps hot paths working untouched and blocks mutators before writing events", func(t *testing.T) {
		a := setup(t)
		futureBytes := []byte("{\"v\": 2, \"synced_offset\": \"0\", \"sids\": {\"future\": true}}\n")
		if err := os.WriteFile(a.Path("ignored.json"), futureBytes, 0600); err != nil {
			t.Fatal(err)
		}
		beforeEvents, err := os.ReadFile(a.Path("events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}

		// Hot path latestSuggestion falls back to full scan and does NOT clobber v2 file.
		pred, st, err := engine.LatestSuggestion(a, 1800, "")
		if err != nil || pred == nil || store.Str(st["stop_id"]) != "ok-st" {
			t.Fatalf("latestSuggestion on v2 ignored.json = (%+v, %+v, %v), want ok-st", pred, st, err)
		}
		gotFuture, err := os.ReadFile(a.Path("ignored.json"))
		if err != nil || !bytes.Equal(gotFuture, futureBytes) {
			t.Fatalf("Path C clobbered newer v2 ignored.json: %q", string(gotFuture))
		}

		// Mutators (ignore, prune) refuse BEFORE modifying events.jsonl.
		if err := a.Ignore([]string{"ok-1"}, "blocked"); err == nil {
			t.Fatal("expected ignore to refuse newer v2 ignored.json")
		}
		if err := a.Prune(30, false); err == nil {
			t.Fatal("expected prune to refuse newer v2 ignored.json")
		}
		afterEvents, err := os.ReadFile(a.Path("events.jsonl"))
		if err != nil || !bytes.Equal(beforeEvents, afterEvents) {
			t.Fatalf("v2 refusal still mutated events.jsonl (err=%v)", err)
		}
	})
}
