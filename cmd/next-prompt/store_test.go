package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigPreservesForeignKeys(t *testing.T) {
	a := scratchApp(t)
	if err := os.WriteFile(a.path("config.json"), []byte(`{"judge":["auto/judge"],"lody_launchers":{"claude":"中文"},"lody_claude":true,"future":{"sequence":9007199254740993,"markup":"<标签>"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	before := a.config()
	updates := make(chan error, 2)
	go func() { updates <- a.updateConfig("history", []string{"recall"}) }()
	go func() { updates <- a.updateConfig("model", []string{"magpie:org/model:tag"}) }()
	for i := 0; i < 2; i++ {
		if err := <-updates; err != nil {
			t.Fatal(err)
		}
	}
	after := a.config()
	for key, prior := range before {
		var want, got strings.Builder
		encode := func(w *strings.Builder, raw json.RawMessage) {
			t.Helper()
			var value any
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.UseNumber()
			if err := dec.Decode(&value); err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(w).Encode(value); err != nil {
				t.Fatal(err)
			}
		}
		encode(&want, prior)
		encode(&got, after[key])
		if got.String() != want.String() {
			t.Errorf("config key %s changed: %s != %s", key, got.String(), want.String())
		}
	}
	if !reflect.DeepEqual(configList(after["model"]), []string{"magpie:org/model:tag"}) ||
		!reflect.DeepEqual(historyOrder(after), []string{"recall"}) {
		t.Fatal("concurrent updates did not both persist")
	}
	raw, err := os.ReadFile(a.path("config.json"))
	if err != nil || !strings.Contains(string(raw), "<标签>") {
		t.Fatalf("config must contain literal UTF-8 and angle brackets: %v", err)
	}
}

func TestUpdateConfigRefusesCorruptJSON(t *testing.T) {
	a := scratchApp(t)
	corrupt := []byte(`{"model": ["magpie:a/b"], trailing-garbage`)
	if err := os.WriteFile(a.path("config.json"), corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.updateConfig("lody_launchers", true); err == nil {
		t.Fatal("expected updateConfig to fail on corrupt config.json")
	}
	after, err := os.ReadFile(a.path("config.json"))
	if err != nil || !bytes.Equal(after, corrupt) {
		t.Fatalf("corrupt config.json was modified: got=%q err=%v", after, err)
	}
}

func TestDailyCapAtomicReservationAndNonModelExclusion(t *testing.T) {
	a := scratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "2")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		time.Sleep(80 * time.Millisecond)
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>继续</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)

	// Pre-seed non-model suppressions for today; they must NOT consume quota.
	now := timestamp(time.Now())
	for i := 0; i < 5; i++ {
		if err := a.append(record{"v": 1, "kind": "prediction", "ts": now, "filter": "no_model", "text": nil}); err != nil {
			t.Fatal(err)
		}
		if err := a.append(record{"v": 1, "kind": "prediction", "ts": now, "filter": "daily_cap", "text": nil}); err != nil {
			t.Fatal(err)
		}
	}

	cfg := a.config()
	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		stop, err := a.recordTurnEnd(record{
			"sid": fmt.Sprintf("cap-%d", i), "source": "claude", "assistant": "好了。", "ts": now + float64(i)*0.001,
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(st record) {
			defer wg.Done()
			errs <- a.suggest(context.Background(), st, cfg, nil, nil, deliveryHook, nil, nil)
		}(stop)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("suggest failed: %v", err)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("DAILY_CAP=2 allowed %d concurrent model requests", got)
	}
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	capped := 0
	for _, e := range events {
		if e["kind"] == "prediction" && e["filter"] == "daily_cap" && strings.HasPrefix(str(e["sid"]), "cap-") {
			capped++
		}
	}
	if capped != workers-2 {
		t.Fatalf("expected %d daily_cap suppressions, got %d", workers-2, capped)
	}
	// Verify errors.Is sentinel sanity
	if !errors.Is(errStaleDelivery, errStaleDelivery) {
		t.Fatal("sentinel broken")
	}
}

func TestLoadConfigTreatsEmptyFileAsEmptyObject(t *testing.T) {
	a := scratchApp(t)
	if err := os.WriteFile(a.path("config.json"), []byte(" \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.updateConfig("lody_launchers", true); err != nil {
		t.Fatalf("updateConfig on empty config.json: %v", err)
	}
	cfg, err := a.loadConfig()
	if err != nil || string(cfg["lody_launchers"]) != "true" {
		t.Fatalf("cfg=%v err=%v", cfg, err)
	}
}

// Without a counter for today, predictions earlier than the bounded tail still count toward the cap.
func TestDailyCapCountsWholeDayWithoutCounter(t *testing.T) {
	a := scratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "2")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>继续</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	now := timestamp(time.Now())
	var log bytes.Buffer
	for i := 0; i < 2; i++ {
		line, _ := json.Marshal(record{"v": 1, "kind": "prediction", "sid": "early", "ts": now, "text": "继续"})
		log.Write(append(line, '\n'))
	}
	// The tail's first record is older than midnight (a late prompt's start time), which must not be
	// taken as proof that the tail covers the whole day.
	log.Write(paddingEvents(t, eventTail+100_000, now-2*86400))
	if err := os.WriteFile(a.path("events.jsonl"), log.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := a.config()
	stop, err := a.recordTurnEnd(record{"sid": "late", "source": "claude", "assistant": "好了。", "ts": now}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("cap of 2 already used today, but %d model request(s) were made", got)
	}
	raw, err := os.ReadFile(a.path("daily_cap.json"))
	var saved struct {
		Day   string `json:"day"`
		Count int    `json:"count"`
	}
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Day != time.Now().Format("2006-01-02") || saved.Count != 2 {
		t.Fatalf("refusal did not record today's count: %s err=%v", raw, err)
	}
}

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

func TestAudit08_TruncatedJSONLTailRepairedOnAppendAndPruneSucceeds(t *testing.T) {
	a := scratchApp(t)
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	now := timestamp(time.Now())
	evPath := a.path("events.jsonl")
	oldLine := fmt.Sprintf("{\"v\":1,\"kind\":\"prompt\",\"sid\":\"s1\",\"ts\":%.3f,\"prompt\":\"第一条\"}\n", now-10)
	partialTail := `{"v":1,"kind":"prompt","sid":"truncated-no-newline`
	if err := os.WriteFile(evPath, []byte(oldLine+partialTail), 0600); err != nil {
		t.Fatal(err)
	}

	if err := a.append(record{"v": 1, "kind": "prompt", "sid": "s2", "ts": now, "prompt": "第二条"}); err != nil {
		t.Fatalf("append after truncated tail failed: %v", err)
	}
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || str(events[0]["prompt"]) != "第一条" || str(events[1]["prompt"]) != "第二条" {
		t.Fatalf("expected both valid records preserved, got %+v", events)
	}
	if err := a.prune(30, false); err != nil {
		t.Fatalf("prune failed after truncated tail recovery: %v", err)
	}

	// Valid JSON object missing only its trailing newline must be preserved, not dropped.
	noNewlineValid := fmt.Sprintf(`{"v":1,"kind":"prompt","sid":"s3","ts":%.3f,"prompt":"缺换行但完整"}`, now-5)
	if err := os.WriteFile(evPath, []byte(oldLine+noNewlineValid), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.append(record{"v": 1, "kind": "prompt", "sid": "s4", "ts": now, "prompt": "紧跟其后"}); err != nil {
		t.Fatalf("append after valid unterminated line failed: %v", err)
	}
	events, err = a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || str(events[1]["prompt"]) != "缺换行但完整" || str(events[2]["prompt"]) != "紧跟其后" {
		t.Fatalf("expected all 3 valid records preserved, got %+v", events)
	}

	// eval.jsonl must also recover from a truncated tail.
	evalPath := a.path("eval.jsonl")
	evalOld := fmt.Sprintf("{\"v\":1,\"kind\":\"judge\",\"stop_id\":\"st1\",\"ts\":%.3f}\n", now-10)
	if err := os.WriteFile(evalPath, []byte(evalOld+`{"v":1,"kind":"judge","broken`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.appendEval(record{"v": 1, "kind": "judge", "stop_id": "st2", "ts": now}); err != nil {
		t.Fatalf("appendEval after truncated tail failed: %v", err)
	}
	evals, err := a.evalEvents()
	if err != nil {
		t.Fatal(err)
	}
	if len(evals) != 2 || str(evals[0]["stop_id"]) != "st1" || str(evals[1]["stop_id"]) != "st2" {
		t.Fatalf("expected both eval records preserved, got %+v", evals)
	}
}

func TestV018InstallConfigConcurrentLoadAndMutate(t *testing.T) {
	isolateAmbientEnv(t)
	a := app{home: t.TempDir(), data: t.TempDir()}
	if err := a.updateConfig("counter", 0); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				cfg, err := a.loadConfig()
				if err != nil {
					errCh <- fmt.Errorf("loadConfig: %w", err)
					return
				}
				var n int
				if err := json.Unmarshal(cfg["counter"], &n); err != nil {
					errCh <- fmt.Errorf("unmarshal counter: %w", err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i <= 40; i++ {
			if err := a.updateConfig("counter", i); err != nil {
				errCh <- fmt.Errorf("updateConfig(%d): %w", i, err)
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	cfg, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	var final int
	if err := json.Unmarshal(cfg["counter"], &final); err != nil || final != 40 {
		t.Fatalf("final counter = %d (err=%v), want 40", final, err)
	}
}

func TestLogRotationPreservesSymlinkTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on standard Windows accounts")
	}
	a := app{home: t.TempDir(), data: t.TempDir()}
	outsideDir := t.TempDir()
	victimErr := filepath.Join(outsideDir, "victim-err.dat")
	victimWork := filepath.Join(outsideDir, "victim-work.dat")
	payload := bytes.Repeat([]byte("KEEP-ME-INTACT-0123456789abcdef\n"), (int(logFileMaxBytes)/32)+64)
	if err := os.WriteFile(victimErr, payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victimWork, payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victimErr, a.path("errors.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victimWork, a.path("worker.log")); err != nil {
		t.Fatal(err)
	}

	a.logError("test", errors.New("should not follow symlink"))
	trimLogFile(a.path("errors.log"), logFileMaxBytes, logFileKeepBytes)

	gotErr, err := os.ReadFile(victimErr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotErr, payload) {
		t.Fatalf("errors.log symlink target was modified: len=%d, want %d", len(gotErr), len(payload))
	}

	if wf, werr := a.openWorkerLog(); werr == nil {
		_ = wf.Close()
		t.Fatalf("openWorkerLog unexpectedly opened symlink")
	}
	gotWork, err := os.ReadFile(victimWork)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotWork, payload) {
		t.Fatalf("worker.log symlink target was modified: len=%d, want %d", len(gotWork), len(payload))
	}
}

func TestLogRotationPreservesHardLinkTarget(t *testing.T) {
	a := app{home: t.TempDir(), data: t.TempDir()}
	victimErr := filepath.Join(a.data, "victim-hardlink-err.dat")
	victimWork := filepath.Join(a.data, "victim-hardlink-work.dat")
	payload := bytes.Repeat([]byte("KEEP-HARDLINK-0123456789abcdef!\n"), (int(logFileMaxBytes)/32)+64)
	if err := os.WriteFile(victimErr, payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victimWork, payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(victimErr, a.path("errors.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(victimWork, a.path("worker.log")); err != nil {
		t.Fatal(err)
	}

	a.logError("test", errors.New("should not follow hard link"))
	trimLogFile(a.path("errors.log"), logFileMaxBytes, logFileKeepBytes)

	gotErr, err := os.ReadFile(victimErr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotErr, payload) {
		t.Fatalf("errors.log hard-link target was modified: len=%d, want %d", len(gotErr), len(payload))
	}

	if wf, werr := a.openWorkerLog(); werr == nil {
		_ = wf.Close()
		t.Fatalf("openWorkerLog unexpectedly opened hard-linked file")
	}
	gotWork, err := os.ReadFile(victimWork)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotWork, payload) {
		t.Fatalf("worker.log hard-link target was modified: len=%d, want %d", len(gotWork), len(payload))
	}
}
