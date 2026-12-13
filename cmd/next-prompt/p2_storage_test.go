package main

import (
	"bytes"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIgnoreFreshInstallNoSelfDeadlock(t *testing.T) {
	isolateAmbientEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := a.append(record{"v": 1, "kind": "prompt", "sid": "s1", "ts": timestamp(time.Now()), "prompt": "hi"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- a.ignore([]string{"s1"}, "fresh")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ignore failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ignore deadlocked when ignored.json was absent")
	}

	info, err := os.Stat(a.path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	saved, status, err := a.readIgnoredFile()
	if err != nil || status != ignoredFileOK {
		t.Fatalf("readIgnoredFile = (%+v, %v, %v)", saved, status, err)
	}
	if len(saved.SIDs) != 1 || saved.SIDs[0] != "s1" || saved.SyncedOffset != info.Size() {
		t.Fatalf("unexpected ignored.json: %+v (events size=%d)", saved, info.Size())
	}
}

func appendPaddingOverTail(t *testing.T, a app, startTS float64) {
	t.Helper()
	pad := strings.Repeat("x", 4000)
	var batch []record
	// 1100 * ~4.1 KB > 4.5 MB (> 4 MB eventTail)
	for i := 0; i < 1100; i++ {
		batch = append(batch, record{
			"v": 1, "kind": "stop", "sid": "pad-session", "source": "claude",
			"stop_id": fmt.Sprintf("pad-%d", i), "ts": startTS + float64(i)*0.001, "assistant": pad,
		})
	}
	if err := a.append(batch...); err != nil {
		t.Fatal(err)
	}
}

func TestIgnoreReconcilesLegacyAndInterruptedWritesBeyond4MBTail(t *testing.T) {
	isolateAmbientEnv(t)
	now := timestamp(time.Now())

	t.Run("pre-upgrade ignore beyond 4MB tail is bootstrapped and honored", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		// Historical ignore written at the very beginning, before >4 MB of later logs.
		if err := a.append(record{"v": 1, "kind": "ignore", "sid": "old-ignored", "ts": now - 5000, "reason": "old"}); err != nil {
			t.Fatal(err)
		}
		appendPaddingOverTail(t, a, now-4000)
		// Recent activity in old-ignored inside the 4 MB tail.
		if err := a.append(
			record{"v": 1, "kind": "prompt", "sid": "old-ignored", "source": "claude", "ts": now - 10, "prompt": "secret style"},
			record{"v": 1, "kind": "stop", "sid": "old-ignored", "source": "claude", "stop_id": "old-st", "ts": now - 9, "assistant": "done"},
			record{"v": 1, "kind": "prediction", "sid": "old-ignored", "source": "claude", "stop_id": "old-st", "ts": now - 8, "text": "hidden pred", "filter": nil},
		); err != nil {
			t.Fatal(err)
		}
		// Verify tail alone misses the ignore (confirming test setup genuinely spans >4 MB).
		tail, err := a.events(eventTail)
		if err != nil {
			t.Fatal(err)
		}
		if ignoredSessions(tail)["old-ignored"] {
			t.Fatal("test setup error: old-ignored was still inside 4 MB eventTail")
		}

		// latestSuggestion calls Path C reconcileAndLoadIgnored() -> must hide old-ignored!
		pred, _, err := a.latestSuggestion(1800, "")
		if err != nil {
			t.Fatal(err)
		}
		if pred != nil {
			t.Fatalf("old-ignored prediction resurrected from tail: %+v", pred)
		}
		ignored, err := a.reconcileAndLoadIgnored()
		if err != nil || !ignored["old-ignored"] {
			t.Fatalf("reconcileAndLoadIgnored = (%v, %v), want old-ignored", ignored, err)
		}
		samples := styleSamplesWithIgnored(tail, nil, ignored)
		for _, s := range samples {
			if s == "secret style" {
				t.Fatalf("ignored session prompt leaked into styleSamples: %v", samples)
			}
		}
	})

	t.Run("post-bootstrap legacy write + >4MB appends auto-reconciles without manual retry", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.append(record{"v": 1, "kind": "prompt", "sid": "init-s", "ts": now - 6000, "prompt": "hi"}); err != nil {
			t.Fatal(err)
		}
		// Bootstrap ignored.json first.
		if _, err := a.reconcileAndLoadIgnored(); err != nil {
			t.Fatal(err)
		}
		if !exists(a.path("ignored.json")) {
			t.Fatal("expected ignored.json to exist after bootstrap")
		}
		// Simulate stale v0.1.3 CLI writing ONLY to events.jsonl, then >4 MB appended.
		if err := a.append(record{"v": 1, "kind": "ignore", "sid": "legacy-after", "ts": now - 5000, "reason": "v0.1.3"}); err != nil {
			t.Fatal(err)
		}
		appendPaddingOverTail(t, a, now-4000)

		// Without re-running `ignore`, reconcileAndLoadIgnored scans [synced_offset, size) and recovers it.
		ignored, err := a.reconcileAndLoadIgnored()
		if err != nil || !ignored["legacy-after"] {
			t.Fatalf("failed to auto-reconcile legacy write beyond 4 MB: (%v, %v)", ignored, err)
		}
		saved, status, err := a.readIgnoredFile()
		if err != nil || status != ignoredFileOK || !sidSet(saved.SIDs)["legacy-after"] {
			t.Fatalf("legacy-after not persisted to ignored.json: %+v (%v, %v)", saved, status, err)
		}
	})

	t.Run("interrupted dual-write repairs cleanly on retry without duplicating event line", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.append(
			record{"v": 1, "kind": "prompt", "sid": "crash-s", "ts": now - 100, "prompt": "hi"},
			record{"v": 1, "kind": "ignore", "sid": "crash-s", "ts": now - 99, "reason": "first"},
		); err != nil {
			t.Fatal(err)
		}
		// Simulate stale ignored.json that missed crash-s (e.g. crash between events write and ignored.json write).
		if err := a.writeIgnoredFile(map[string]bool{}, 0); err != nil {
			t.Fatal(err)
		}
		out, err := captureStdout(t, func() error {
			return a.ignore([]string{"crash-s"}, "retry")
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "already ignored") || !strings.Contains(out, "crash-s: ignored") {
			t.Fatalf("retry should repair missing ignored.json without falsely reporting already ignored, got %q", out)
		}
		all, err := a.events(0)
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
		saved, status, err := a.readIgnoredFile()
		if err != nil || status != ignoredFileOK || !sidSet(saved.SIDs)["crash-s"] {
			t.Fatalf("crash-s missing from ignored.json after retry: %+v (%v, %v)", saved, status, err)
		}
	})

	t.Run("read-only report and doctor do not create ignored.json and small turns avoid rewrite churn", func(t *testing.T) {
		clearModelEnv(t)
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		if err := a.append(record{"v": 1, "kind": "prompt", "sid": "ro-s", "ts": now - 10, "prompt": "hi"}); err != nil {
			t.Fatal(err)
		}
		if _, err := captureStdout(t, func() error { return a.report(7, 5, false, false) }); err != nil {
			t.Fatal(err)
		}
		if _, err := captureStdout(t, func() error {
			_, err := a.doctor(7, false)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if exists(a.path("ignored.json")) || exists(a.path(".next-prompt-ignored.lock")) {
			t.Fatal("read-only report/doctor created ignored.json or its lock")
		}

		// Bootstrap via Path C, then append a tiny non-ignore record -> ignored.json offset stays un-rewritten (<256 KB).
		if _, err := a.reconcileAndLoadIgnored(); err != nil {
			t.Fatal(err)
		}
		beforeSaved, status, err := a.readIgnoredFile()
		if err != nil || status != ignoredFileOK {
			t.Fatalf("expected ignored.json after bootstrap: (%v, %v)", status, err)
		}
		if err := a.append(record{"v": 1, "kind": "prompt", "sid": "ro-s", "ts": now - 5, "prompt": "tiny"}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.reconcileAndLoadIgnored(); err != nil {
			t.Fatal(err)
		}
		afterSaved, _, err := a.readIgnoredFile()
		if err != nil {
			t.Fatal(err)
		}
		if afterSaved.SyncedOffset != beforeSaved.SyncedOffset {
			t.Fatalf("small non-ignore turn unexpectedly rewrote ignored.json (offset %d -> %d)", beforeSaved.SyncedOffset, afterSaved.SyncedOffset)
		}
	})
}

func TestPruneInPlaceSameInodeBackupAndOffsetReset(t *testing.T) {
	isolateAmbientEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	oldTS := now - 120*86400
	recentTS := now - 86400

	if err := a.append(
		record{"v": 1, "kind": "ignore", "sid": "old-ignored", "ts": oldTS, "reason": "ancient"},
		record{"v": 1, "kind": "prompt", "sid": "old-sess", "ts": oldTS, "prompt": "very old"},
		record{"v": 1, "kind": "stop", "sid": "old-sess", "stop_id": "old-st", "ts": oldTS + 1, "assistant": "old reply"},
		record{"v": 1, "kind": "prompt", "sid": "new-sess", "ts": recentTS, "prompt": "fresh"},
	); err != nil {
		t.Fatal(err)
	}
	originalBytes, err := os.ReadFile(a.path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(a.path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run makes no changes and writes no backup.
	dryOut, err := captureStdout(t, func() error { return a.prune(30, true) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dryOut, "would keep 2 of 4 events (drop 2") {
		t.Fatalf("unexpected dry-run output: %q", dryOut)
	}
	if backups, _ := os.ReadDir(a.path("backups")); len(backups) != 0 {
		t.Fatalf("dry-run wrote unexpected backups: %v", backups)
	}

	// 2. Real prune compacts in-place on the SAME inode, writes exact backup, keeps ignore, updates ignored.json.
	out, err := captureStdout(t, func() error { return a.prune(30, false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pruned 2 events") || !strings.Contains(out, "2 kept") {
		t.Fatalf("unexpected prune output: %q", out)
	}
	afterInfo, err := os.Stat(a.path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("prune replaced events.jsonl inode instead of rewriting in place")
	}
	if afterInfo.Size() >= beforeInfo.Size() {
		t.Fatalf("expected events.jsonl to shrink (%d -> %d)", beforeInfo.Size(), afterInfo.Size())
	}

	backups, err := os.ReadDir(a.path("backups"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup file, got %v (%v)", backups, err)
	}
	backupBytes, err := os.ReadFile(filepath.Join(a.path("backups"), backups[0].Name()))
	if err != nil || !bytes.Equal(backupBytes, originalBytes) {
		t.Fatalf("backup content mismatch (err=%v)", err)
	}

	remaining, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 || remaining[0]["kind"] != "ignore" || remaining[0]["sid"] != "old-ignored" || remaining[1]["sid"] != "new-sess" {
		t.Fatalf("unexpected remaining events after prune: %+v", remaining)
	}
	saved, status, err := a.readIgnoredFile()
	if err != nil || status != ignoredFileOK || saved.SyncedOffset != afterInfo.Size() || !sidSet(saved.SIDs)["old-ignored"] {
		t.Fatalf("ignored.json not synced after prune: %+v (size=%d, status=%v, err=%v)", saved, afterInfo.Size(), status, err)
	}

	// 3. External truncation below synced_offset triggers automatic reset-to-0 rescan in Path C.
	if err := a.writeIgnoredFile(map[string]bool{}, afterInfo.Size()+500); err != nil {
		t.Fatal(err)
	}
	recovered, err := a.reconcileAndLoadIgnored()
	if err != nil || !recovered["old-ignored"] {
		t.Fatalf("reconcileAndLoadIgnored did not reset on shrink: (%v, %v)", recovered, err)
	}
}

func TestEvalJSONLSplitAndUnionOrdering(t *testing.T) {
	clearModelEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"m1","choices":[{"message":{"content":"<next>跑测试</next>"}}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL)
	t.Setenv("MAGPIE_API_KEY", "fixture")

	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	lodyHost := record{"host": "lody", "chain": []any{"claude", "Lody Helper"}}
	if err := a.append(
		record{"v": 1, "kind": "stop", "ts": now - 60, "stop_id": "st1", "sid": "s1", "source": "claude", "host": lodyHost, "assistant": "改好了"},
		record{"v": 1, "kind": "prediction", "ts": now - 59, "stop_id": "st1", "sid": "s1", "source": "claude", "text": "跑测试", "filter": nil, "delivered": true},
		record{"v": 1, "kind": "prompt", "ts": now - 58, "sid": "s1", "source": "claude", "host": lodyHost, "prompt": "跑测试"},
		// Legacy judge verdict in events.jsonl (DIFFERENT).
		record{"v": 1, "kind": "judge", "jv": 2, "stop_id": "st1", "ts": now - 50, "text": "跑测试", "verdict": "DIFFERENT", "judge": "magpie:j1"},
	); err != nil {
		t.Fatal(err)
	}
	// Newer judge verdict for the SAME judgeID in eval.jsonl (SAME) must overwrite legacy verdict.
	if err := a.appendEval(
		record{"v": 1, "kind": "judge", "jv": 2, "stop_id": "st1", "ts": now - 40, "text": "跑测试", "verdict": "SAME", "judge": "magpie:j1"},
	); err != nil {
		t.Fatal(err)
	}

	beforeInfo, err := os.Stat(a.path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Run a replay -> must write ONLY to eval.jsonl, leaving events.jsonl size untouched.
	if _, err := captureStdout(t, func() error {
		return a.replay(replayOptions{models: "magpie:m1,magpie:m2", days: 7, limit: 5})
	}); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(a.path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Size() != beforeInfo.Size() {
		t.Fatalf("replay polluted events.jsonl (%d -> %d bytes)", beforeInfo.Size(), afterInfo.Size())
	}

	// Hot-path a.events(eventTail) must NOT contain eval.jsonl rows.
	tail, err := a.events(eventTail)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tail {
		if e["kind"] == "replay" {
			t.Fatalf("replay row leaked into a.events(eventTail): %+v", e)
		}
	}

	// Union order: events.jsonl first, then eval.jsonl -> newer SAME overrides legacy DIFFERENT.
	_, merged, err := a.eventsWithEval()
	if err != nil {
		t.Fatal(err)
	}
	judges := loadJudges(merged, "magpie:j1")
	if got := judges[judgeID{"st1", "跑测试"}]; got != "SAME" {
		t.Fatalf("loadJudges union verdict = %q, want SAME (eval.jsonl overriding legacy events.jsonl)", got)
	}

	// status must still count both legacy judge + new eval judge and replay records.
	statusOut, err := captureStdout(t, func() error { return a.status() })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"judge       -       total 2", "replay      claude  total 2"} {
		if !strings.Contains(strings.Join(strings.Fields(statusOut), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("status missing %q\nfull output:\n%s", want, statusOut)
		}
	}
}

func TestPruneRejectsNonFiniteDaysAndMalformedLines(t *testing.T) {
	isolateAmbientEnv(t)
	now := timestamp(time.Now())
	oldTS := now - 120*86400

	t.Run("non-finite and non-positive days leave events.jsonl untouched", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.append(record{"v": 1, "kind": "prompt", "sid": "live", "ts": now - 10, "prompt": "keep me"}); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(a.path("events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -5} {
			if err := a.prune(bad, false); err == nil {
				t.Fatalf("expected error for prune(--days %v)", bad)
			}
		}
		after, err := os.ReadFile(a.path("events.jsonl"))
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("invalid --days modified events.jsonl (err=%v)", err)
		}
	})

	t.Run("malformed non-blank line aborts prune with line number", func(t *testing.T) {
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.ensureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.append(record{"v": 1, "kind": "prompt", "sid": "old", "ts": oldTS, "prompt": "old"}); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(a.path("events.jsonl"), os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("{corrupt json line\n")
		_ = f.Close()
		before, err := os.ReadFile(a.path("events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, dry := range []bool{true, false} {
			err := a.prune(30, dry)
			if err == nil || !strings.Contains(err.Error(), "events.jsonl:2:") {
				t.Fatalf("prune(dry=%v) err = %v, want line-2 malformed error", dry, err)
			}
		}
		after, err := os.ReadFile(a.path("events.jsonl"))
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("malformed-line abort modified events.jsonl (err=%v)", err)
		}
		if backups, _ := os.ReadDir(a.path("backups")); len(backups) != 0 {
			t.Fatalf("malformed-line abort wrote unexpected backups: %v", backups)
		}
	})
}

func TestIgnoredCorruptAndFutureVersionResilience(t *testing.T) {
	clearModelEnv(t)
	now := timestamp(time.Now())
	oldTS := now - 120*86400

	setup := func(t *testing.T) app {
		t.Helper()
		a := app{home: t.TempDir(), data: t.TempDir()}
		if err := a.updateConfig("model", []string{"magpie:stub"}); err != nil {
			t.Fatal(err)
		}
		if err := a.append(
			record{"v": 1, "kind": "ignore", "sid": "ign-1", "ts": oldTS, "reason": "test"},
			record{"v": 1, "kind": "prompt", "sid": "old-s", "ts": oldTS, "prompt": "old"},
			record{"v": 1, "kind": "stop", "sid": "ign-1", "stop_id": "ign-st", "source": "claude", "ts": now - 20, "assistant": "done"},
			record{"v": 1, "kind": "prediction", "sid": "ign-1", "stop_id": "ign-st", "source": "claude", "ts": now - 19, "text": "hidden", "filter": nil},
			record{"v": 1, "kind": "prompt", "sid": "ok-1", "source": "claude", "ts": now - 15, "prompt": "hi"},
			record{"v": 1, "kind": "stop", "sid": "ok-1", "stop_id": "ok-st", "source": "claude", "ts": now - 10, "assistant": "ready"},
			record{"v": 1, "kind": "prediction", "sid": "ok-1", "stop_id": "ok-st", "source": "claude", "ts": now - 9, "text": "继续", "filter": nil},
		); err != nil {
			t.Fatal(err)
		}
		return a
	}

	t.Run("corrupt ignored.json is rebuilt without bricking hot paths or ignore", func(t *testing.T) {
		a := setup(t)
		if err := os.WriteFile(a.path("ignored.json"), []byte("{not valid json"), 0600); err != nil {
			t.Fatal(err)
		}
		// Read-only doctor and report succeed without rewriting corrupt file.
		if _, err := captureStdout(t, func() error { return a.report(7, 5, false, false) }); err != nil {
			t.Fatalf("report failed on corrupt ignored.json: %v", err)
		}
		if _, err := captureStdout(t, func() error {
			code, err := a.doctor(7, false)
			if err != nil || code != 0 {
				return fmt.Errorf("doctor code=%d err=%v", code, err)
			}
			return nil
		}); err != nil {
			t.Fatalf("doctor failed on corrupt ignored.json: %v", err)
		}
		// Path C latestSuggestion rebuilds ignored.json and honors ign-1 (returning ok-st).
		pred, st, err := a.latestSuggestion(1800, "")
		if err != nil || pred == nil || str(st["stop_id"]) != "ok-st" {
			t.Fatalf("latestSuggestion on corrupt ignored.json = (%+v, %+v, %v), want ok-st", pred, st, err)
		}
		saved, status, err := a.readIgnoredFile()
		if err != nil || status != ignoredFileOK || !sidSet(saved.SIDs)["ign-1"] {
			t.Fatalf("corrupt ignored.json was not rebuilt: (%+v, %v, %v)", saved, status, err)
		}
		// Path B ignore also rebuilds corrupt ignored.json cleanly.
		if err := os.WriteFile(a.path("ignored.json"), []byte("garbage"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := captureStdout(t, func() error { return a.ignore([]string{"ok-1"}, "rebuild") }); err != nil {
			t.Fatalf("ignore failed on corrupt ignored.json: %v", err)
		}
		saved, status, err = a.readIgnoredFile()
		if err != nil || status != ignoredFileOK || !sidSet(saved.SIDs)["ign-1"] || !sidSet(saved.SIDs)["ok-1"] {
			t.Fatalf("ignore did not rebuild corrupt ignored.json: (%+v, %v, %v)", saved, status, err)
		}
	})

	t.Run("future v2 ignored.json with incompatible field types keeps hot paths working untouched and blocks mutators before writing events", func(t *testing.T) {
		a := setup(t)
		futureBytes := []byte("{\"v\": 2, \"synced_offset\": \"0\", \"sids\": {\"future\": true}}\n")
		if err := os.WriteFile(a.path("ignored.json"), futureBytes, 0600); err != nil {
			t.Fatal(err)
		}
		beforeEvents, err := os.ReadFile(a.path("events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}

		// Hot path latestSuggestion falls back to full scan and does NOT clobber v2 file.
		pred, st, err := a.latestSuggestion(1800, "")
		if err != nil || pred == nil || str(st["stop_id"]) != "ok-st" {
			t.Fatalf("latestSuggestion on v2 ignored.json = (%+v, %+v, %v), want ok-st", pred, st, err)
		}
		gotFuture, err := os.ReadFile(a.path("ignored.json"))
		if err != nil || !bytes.Equal(gotFuture, futureBytes) {
			t.Fatalf("Path C clobbered newer v2 ignored.json: %q", string(gotFuture))
		}

		// Mutators (ignore, prune) refuse BEFORE modifying events.jsonl.
		if err := a.ignore([]string{"ok-1"}, "blocked"); err == nil {
			t.Fatal("expected ignore to refuse newer v2 ignored.json")
		}
		if err := a.prune(30, false); err == nil {
			t.Fatal("expected prune to refuse newer v2 ignored.json")
		}
		afterEvents, err := os.ReadFile(a.path("events.jsonl"))
		if err != nil || !bytes.Equal(beforeEvents, afterEvents) {
			t.Fatalf("v2 refusal still mutated events.jsonl (err=%v)", err)
		}
	})
}

func TestIgnoredConcurrentReadAndAtomicRewrite(t *testing.T) {
	isolateAmbientEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	writeLocked := func(sids map[string]bool, offset int64) error {
		lock, err := a.openIgnoredLock()
		if err != nil {
			return err
		}
		defer lock.Close()
		return a.writeIgnoredFile(sids, offset)
	}
	if err := writeLocked(map[string]bool{"s0": true}, 10); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				if _, status, err := a.readIgnoredFile(); err != nil || status != ignoredFileOK {
					errCh <- fmt.Errorf("reader saw status=%v err=%v", status, err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		sids := map[string]bool{"s0": true}
		for i := 1; i <= 40; i++ {
			sids[fmt.Sprintf("s%d", i)] = true
			if err := writeLocked(sids, int64(10+i)); err != nil {
				errCh <- fmt.Errorf("writer failed at %d: %v", i, err)
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	saved, status, err := a.readIgnoredFile()
	if err != nil || status != ignoredFileOK || len(saved.SIDs) != 41 || saved.SyncedOffset != 50 {
		t.Fatalf("final ignored.json = (%+v, %v, %v), want 41 sids at offset 50", saved, status, err)
	}
}
