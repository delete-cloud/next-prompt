package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUpdateConfigRefusesCorruptJSON(t *testing.T) {
	a := scratchApp(t)
	corrupt := []byte(`{"model": ["magpie:a/b"], trailing-garbage`)
	if err := os.WriteFile(a.Path("config.json"), corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateConfig("lody_launchers", true); err == nil {
		t.Fatal("expected updateConfig to fail on corrupt config.json")
	}
	after, err := os.ReadFile(a.Path("config.json"))
	if err != nil || !bytes.Equal(after, corrupt) {
		t.Fatalf("corrupt config.json was modified: got=%q err=%v", after, err)
	}
}

func TestLoadConfigTreatsEmptyFileAsEmptyObject(t *testing.T) {
	a := scratchApp(t)
	if err := os.WriteFile(a.Path("config.json"), []byte(" \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateConfig("lody_launchers", true); err != nil {
		t.Fatalf("updateConfig on empty config.json: %v", err)
	}
	cfg, err := a.LoadConfig()
	if err != nil || string(cfg["lody_launchers"]) != "true" {
		t.Fatalf("cfg=%v err=%v", cfg, err)
	}
}

func TestIgnoreFreshInstallNoSelfDeadlock(t *testing.T) {
	isolateAmbientEnv(t)
	a := App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := a.Append(Record{"v": 1, "kind": "prompt", "sid": "s1", "ts": Timestamp(time.Now()), "prompt": "hi"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- a.Ignore([]string{"s1"}, "fresh")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ignore failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ignore deadlocked when ignored.json was absent")
	}

	info, err := os.Stat(a.Path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	saved, status, err := a.ReadIgnoredFile()
	if err != nil || status != IgnoredFileOK {
		t.Fatalf("readIgnoredFile = (%+v, %v, %v)", saved, status, err)
	}
	if len(saved.SIDs) != 1 || saved.SIDs[0] != "s1" || saved.SyncedOffset != info.Size() {
		t.Fatalf("unexpected ignored.json: %+v (events size=%d)", saved, info.Size())
	}
}

func TestPruneInPlaceSameInodeBackupAndOffsetReset(t *testing.T) {
	isolateAmbientEnv(t)
	a := App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := Timestamp(time.Now())
	oldTS := now - 120*86400
	recentTS := now - 86400

	if err := a.Append(
		Record{"v": 1, "kind": "ignore", "sid": "old-ignored", "ts": oldTS, "reason": "ancient"},
		Record{"v": 1, "kind": "prompt", "sid": "old-sess", "ts": oldTS, "prompt": "very old"},
		Record{"v": 1, "kind": "stop", "sid": "old-sess", "stop_id": "old-st", "ts": oldTS + 1, "assistant": "old reply"},
		Record{"v": 1, "kind": "prompt", "sid": "new-sess", "ts": recentTS, "prompt": "fresh"},
	); err != nil {
		t.Fatal(err)
	}
	originalBytes, err := os.ReadFile(a.Path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(a.Path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run makes no changes and writes no backup.
	dryOut, err := captureStdout(t, func() error { return a.Prune(30, true) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dryOut, "would keep 2 of 4 events (drop 2") {
		t.Fatalf("unexpected dry-run output: %q", dryOut)
	}
	if backups, _ := os.ReadDir(a.Path("backups")); len(backups) != 0 {
		t.Fatalf("dry-run wrote unexpected backups: %v", backups)
	}

	// 2. Real prune compacts in-place on the SAME inode, writes exact backup, keeps ignore, updates ignored.json.
	out, err := captureStdout(t, func() error { return a.Prune(30, false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pruned 2 events") || !strings.Contains(out, "2 kept") {
		t.Fatalf("unexpected prune output: %q", out)
	}
	afterInfo, err := os.Stat(a.Path("events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("prune replaced events.jsonl inode instead of rewriting in place")
	}
	if afterInfo.Size() >= beforeInfo.Size() {
		t.Fatalf("expected events.jsonl to shrink (%d -> %d)", beforeInfo.Size(), afterInfo.Size())
	}

	backups, err := os.ReadDir(a.Path("backups"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup file, got %v (%v)", backups, err)
	}
	backupBytes, err := os.ReadFile(filepath.Join(a.Path("backups"), backups[0].Name()))
	if err != nil || !bytes.Equal(backupBytes, originalBytes) {
		t.Fatalf("backup content mismatch (err=%v)", err)
	}

	remaining, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 || remaining[0]["kind"] != "ignore" || remaining[0]["sid"] != "old-ignored" || remaining[1]["sid"] != "new-sess" {
		t.Fatalf("unexpected remaining events after prune: %+v", remaining)
	}
	saved, status, err := a.ReadIgnoredFile()
	if err != nil || status != IgnoredFileOK || saved.SyncedOffset != afterInfo.Size() || !SIDSet(saved.SIDs)["old-ignored"] {
		t.Fatalf("ignored.json not synced after prune: %+v (size=%d, status=%v, err=%v)", saved, afterInfo.Size(), status, err)
	}

	// 3. External truncation below synced_offset triggers automatic reset-to-0 rescan in Path C.
	if err := a.WriteIgnoredFile(map[string]bool{}, afterInfo.Size()+500); err != nil {
		t.Fatal(err)
	}
	recovered, err := a.ReconcileAndLoadIgnored()
	if err != nil || !recovered["old-ignored"] {
		t.Fatalf("reconcileAndLoadIgnored did not reset on shrink: (%v, %v)", recovered, err)
	}
}

func TestPruneRejectsNonFiniteDaysAndMalformedLines(t *testing.T) {
	isolateAmbientEnv(t)
	now := Timestamp(time.Now())
	oldTS := now - 120*86400

	t.Run("non-finite and non-positive days leave events.jsonl untouched", func(t *testing.T) {
		a := App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(Record{"v": 1, "kind": "prompt", "sid": "live", "ts": now - 10, "prompt": "keep me"}); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(a.Path("events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -5} {
			if err := a.Prune(bad, false); err == nil {
				t.Fatalf("expected error for prune(--days %v)", bad)
			}
		}
		after, err := os.ReadFile(a.Path("events.jsonl"))
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("invalid --days modified events.jsonl (err=%v)", err)
		}
	})

	t.Run("malformed non-blank line aborts prune with line number", func(t *testing.T) {
		a := App{Home: t.TempDir(), Data: t.TempDir()}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(Record{"v": 1, "kind": "prompt", "sid": "old", "ts": oldTS, "prompt": "old"}); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(a.Path("events.jsonl"), os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("{corrupt json line\n")
		_ = f.Close()
		before, err := os.ReadFile(a.Path("events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, dry := range []bool{true, false} {
			err := a.Prune(30, dry)
			if err == nil || !strings.Contains(err.Error(), "events.jsonl:2:") {
				t.Fatalf("prune(dry=%v) err = %v, want line-2 malformed error", dry, err)
			}
		}
		after, err := os.ReadFile(a.Path("events.jsonl"))
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("malformed-line abort modified events.jsonl (err=%v)", err)
		}
		if backups, _ := os.ReadDir(a.Path("backups")); len(backups) != 0 {
			t.Fatalf("malformed-line abort wrote unexpected backups: %v", backups)
		}
	})
}

func TestIgnoredConcurrentReadAndAtomicRewrite(t *testing.T) {
	isolateAmbientEnv(t)
	a := App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	writeLocked := func(sids map[string]bool, offset int64) error {
		lock, err := a.openIgnoredLock()
		if err != nil {
			return err
		}
		defer lock.Close()
		return a.WriteIgnoredFile(sids, offset)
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
				if _, status, err := a.ReadIgnoredFile(); err != nil || status != IgnoredFileOK {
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
	saved, status, err := a.ReadIgnoredFile()
	if err != nil || status != IgnoredFileOK || len(saved.SIDs) != 41 || saved.SyncedOffset != 50 {
		t.Fatalf("final ignored.json = (%+v, %v, %v), want 41 sids at offset 50", saved, status, err)
	}
}

func TestAudit08_TruncatedJSONLTailRepairedOnAppendAndPruneSucceeds(t *testing.T) {
	a := scratchApp(t)
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := Timestamp(time.Now())
	evPath := a.Path("events.jsonl")
	oldLine := fmt.Sprintf("{\"v\":1,\"kind\":\"prompt\",\"sid\":\"s1\",\"ts\":%.3f,\"prompt\":\"第一条\"}\n", now-10)
	partialTail := `{"v":1,"kind":"prompt","sid":"truncated-no-newline`
	if err := os.WriteFile(evPath, []byte(oldLine+partialTail), 0600); err != nil {
		t.Fatal(err)
	}

	if err := a.Append(Record{"v": 1, "kind": "prompt", "sid": "s2", "ts": now, "prompt": "第二条"}); err != nil {
		t.Fatalf("append after truncated tail failed: %v", err)
	}
	events, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || Str(events[0]["prompt"]) != "第一条" || Str(events[1]["prompt"]) != "第二条" {
		t.Fatalf("expected both valid records preserved, got %+v", events)
	}
	if err := a.Prune(30, false); err != nil {
		t.Fatalf("prune failed after truncated tail recovery: %v", err)
	}

	// Valid JSON object missing only its trailing newline must be preserved, not dropped.
	noNewlineValid := fmt.Sprintf(`{"v":1,"kind":"prompt","sid":"s3","ts":%.3f,"prompt":"缺换行但完整"}`, now-5)
	if err := os.WriteFile(evPath, []byte(oldLine+noNewlineValid), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.Append(Record{"v": 1, "kind": "prompt", "sid": "s4", "ts": now, "prompt": "紧跟其后"}); err != nil {
		t.Fatalf("append after valid unterminated line failed: %v", err)
	}
	events, err = a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || Str(events[1]["prompt"]) != "缺换行但完整" || Str(events[2]["prompt"]) != "紧跟其后" {
		t.Fatalf("expected all 3 valid records preserved, got %+v", events)
	}

	// eval.jsonl must also recover from a truncated tail.
	evalPath := a.Path("eval.jsonl")
	evalOld := fmt.Sprintf("{\"v\":1,\"kind\":\"judge\",\"stop_id\":\"st1\",\"ts\":%.3f}\n", now-10)
	if err := os.WriteFile(evalPath, []byte(evalOld+`{"v":1,"kind":"judge","broken`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.AppendEval(Record{"v": 1, "kind": "judge", "stop_id": "st2", "ts": now}); err != nil {
		t.Fatalf("appendEval after truncated tail failed: %v", err)
	}
	evals, err := a.EvalEvents()
	if err != nil {
		t.Fatal(err)
	}
	if len(evals) != 2 || Str(evals[0]["stop_id"]) != "st1" || Str(evals[1]["stop_id"]) != "st2" {
		t.Fatalf("expected both eval records preserved, got %+v", evals)
	}
}

func TestV018InstallConfigConcurrentLoadAndMutate(t *testing.T) {
	isolateAmbientEnv(t)
	a := App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.UpdateConfig("counter", 0); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				cfg, err := a.LoadConfig()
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
			if err := a.UpdateConfig("counter", i); err != nil {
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
	cfg, err := a.LoadConfig()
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
	a := App{Home: t.TempDir(), Data: t.TempDir()}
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
	if err := os.Symlink(victimErr, a.Path("errors.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victimWork, a.Path("worker.log")); err != nil {
		t.Fatal(err)
	}

	a.LogError("test", errors.New("should not follow symlink"))
	trimLogFile(a.Path("errors.log"), logFileMaxBytes, logFileKeepBytes)

	gotErr, err := os.ReadFile(victimErr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotErr, payload) {
		t.Fatalf("errors.log symlink target was modified: len=%d, want %d", len(gotErr), len(payload))
	}

	if wf, werr := a.OpenWorkerLog(); werr == nil {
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
	a := App{Home: t.TempDir(), Data: t.TempDir()}
	victimErr := filepath.Join(a.Data, "victim-hardlink-err.dat")
	victimWork := filepath.Join(a.Data, "victim-hardlink-work.dat")
	payload := bytes.Repeat([]byte("KEEP-HARDLINK-0123456789abcdef!\n"), (int(logFileMaxBytes)/32)+64)
	if err := os.WriteFile(victimErr, payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victimWork, payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(victimErr, a.Path("errors.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(victimWork, a.Path("worker.log")); err != nil {
		t.Fatal(err)
	}

	a.LogError("test", errors.New("should not follow hard link"))
	trimLogFile(a.Path("errors.log"), logFileMaxBytes, logFileKeepBytes)

	gotErr, err := os.ReadFile(victimErr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotErr, payload) {
		t.Fatalf("errors.log hard-link target was modified: len=%d, want %d", len(gotErr), len(payload))
	}

	if wf, werr := a.OpenWorkerLog(); werr == nil {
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

func TestDataFilesAndToggleRejectSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on standard Windows accounts")
	}
	a := App{Home: t.TempDir(), Data: t.TempDir()}
	outsideDir := t.TempDir()
	now := Timestamp(time.Now())
	oldTS := now - 120*86400

	eventsVictim := filepath.Join(outsideDir, "events-victim.jsonl")
	eventsPayload := []byte(fmt.Sprintf("{\"v\":1,\"kind\":\"prompt\",\"sid\":\"s1\",\"ts\":%.3f,\"prompt\":\"keep\"}\n{\"broken", oldTS))
	if err := os.WriteFile(eventsVictim, eventsPayload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(eventsVictim, a.Path("events.jsonl")); err != nil {
		t.Fatal(err)
	}

	evalVictim := filepath.Join(outsideDir, "eval-victim.jsonl")
	evalPayload := []byte(fmt.Sprintf("{\"v\":1,\"kind\":\"judge\",\"stop_id\":\"st1\",\"ts\":%.3f}\n{\"broken", oldTS))
	if err := os.WriteFile(evalVictim, evalPayload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(evalVictim, a.Path("eval.jsonl")); err != nil {
		t.Fatal(err)
	}

	disabledVictim := filepath.Join(outsideDir, "disabled-victim.txt")
	notifyVictim := filepath.Join(outsideDir, "notify-victim.txt")
	togglePayload := []byte("DO-NOT-TRUNCATE-ME\n")
	for _, p := range []string{disabledVictim, notifyVictim} {
		if err := os.WriteFile(p, togglePayload, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(disabledVictim, a.Path("disabled")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(notifyVictim, a.Path("notify")); err != nil {
		t.Fatal(err)
	}

	if err := a.Append(Record{"v": 1, "kind": "prompt", "sid": "s2", "ts": now, "prompt": "new"}); err == nil {
		t.Fatal("Append unexpectedly succeeded on symlinked events.jsonl")
	}
	if err := a.Prune(30, false); err == nil {
		t.Fatal("Prune unexpectedly succeeded on symlinked events.jsonl")
	}
	if err := a.AppendEval(Record{"v": 1, "kind": "judge", "stop_id": "st2", "ts": now}); err == nil {
		t.Fatal("AppendEval unexpectedly succeeded on symlinked eval.jsonl")
	}
	if err := a.Toggle("disabled", true); err == nil {
		t.Fatal("Toggle(disabled, true) unexpectedly succeeded on symlink")
	}
	if err := a.Toggle("notify", true); err == nil {
		t.Fatal("Toggle(notify, true) unexpectedly succeeded on symlink")
	}

	for _, tc := range []struct {
		name string
		path string
		want []byte
	}{
		{"events.jsonl", eventsVictim, eventsPayload},
		{"eval.jsonl", evalVictim, evalPayload},
		{"disabled", disabledVictim, togglePayload},
		{"notify", notifyVictim, togglePayload},
	} {
		got, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s victim: %v", tc.name, err)
		}
		if !bytes.Equal(got, tc.want) {
			t.Fatalf("%s symlink victim was modified: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDataFilesAndToggleRejectHardLinksAndAllowNormalFiles(t *testing.T) {
	a := App{Home: t.TempDir(), Data: t.TempDir()}
	now := Timestamp(time.Now())
	oldTS := now - 120*86400

	eventsVictim := filepath.Join(a.Data, "events-hardlink-victim.jsonl")
	eventsPayload := []byte(fmt.Sprintf("{\"v\":1,\"kind\":\"prompt\",\"sid\":\"old\",\"ts\":%.3f,\"prompt\":\"keep\"}\n", oldTS))
	if err := os.WriteFile(eventsVictim, eventsPayload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(eventsVictim, a.Path("events.jsonl")); err != nil {
		t.Fatal(err)
	}

	evalVictim := filepath.Join(a.Data, "eval-hardlink-victim.jsonl")
	evalPayload := []byte(fmt.Sprintf("{\"v\":1,\"kind\":\"judge\",\"stop_id\":\"st1\",\"ts\":%.3f}\n{\"broken", oldTS))
	if err := os.WriteFile(evalVictim, evalPayload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(evalVictim, a.Path("eval.jsonl")); err != nil {
		t.Fatal(err)
	}

	disabledVictim := filepath.Join(a.Data, "disabled-hardlink-victim.txt")
	notifyVictim := filepath.Join(a.Data, "notify-hardlink-victim.txt")
	togglePayload := []byte("DO-NOT-CLOBBER-HARDLINK\n")
	for _, p := range []string{disabledVictim, notifyVictim} {
		if err := os.WriteFile(p, togglePayload, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(disabledVictim, a.Path("disabled")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(notifyVictim, a.Path("notify")); err != nil {
		t.Fatal(err)
	}

	if err := a.Append(Record{"v": 1, "kind": "prompt", "sid": "s2", "ts": now, "prompt": "new"}); err == nil {
		t.Fatal("Append unexpectedly succeeded on hard-linked events.jsonl")
	}
	if err := a.Prune(30, false); err == nil {
		t.Fatal("Prune unexpectedly succeeded on hard-linked events.jsonl")
	}
	if err := a.AppendEval(Record{"v": 1, "kind": "judge", "stop_id": "st2", "ts": now}); err == nil {
		t.Fatal("AppendEval unexpectedly succeeded on hard-linked eval.jsonl")
	}
	if err := a.Toggle("disabled", true); err == nil {
		t.Fatal("Toggle(disabled, true) unexpectedly succeeded on hard-linked file")
	}
	if err := a.Toggle("notify", true); err == nil {
		t.Fatal("Toggle(notify, true) unexpectedly succeeded on hard-linked file")
	}

	// Direct WriteEvents on a hard-linked *os.File must also refuse before repairTrailingLine/write.
	rawHardLink, err := os.OpenFile(a.Path("events.jsonl"), os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := WriteEvents(rawHardLink, Record{"v": 1, "kind": "prompt", "sid": "direct", "ts": now})
	_ = rawHardLink.Close()
	if writeErr == nil {
		t.Fatal("WriteEvents unexpectedly succeeded on hard-linked *os.File")
	}

	for _, tc := range []struct {
		name string
		path string
		want []byte
	}{
		{"events.jsonl", eventsVictim, eventsPayload},
		{"eval.jsonl", evalVictim, evalPayload},
		{"disabled", disabledVictim, togglePayload},
		{"notify", notifyVictim, togglePayload},
	} {
		got, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s victim: %v", tc.name, err)
		}
		if !bytes.Equal(got, tc.want) {
			t.Fatalf("%s hard-link victim was modified: got %q, want %q", tc.name, got, tc.want)
		}
	}

	// Normal first-time creation, idempotent toggle, and removal must keep working.
	fresh := App{Home: t.TempDir(), Data: t.TempDir()}
	if err := fresh.Toggle("disabled", true); err != nil {
		t.Fatalf("first Toggle(disabled, true): %v", err)
	}
	if !fresh.Paused() {
		t.Fatal("expected Paused() after Toggle(disabled, true)")
	}
	if err := fresh.Toggle("disabled", true); err != nil {
		t.Fatalf("second Toggle(disabled, true): %v", err)
	}
	if err := fresh.Toggle("disabled", false); err != nil {
		t.Fatalf("Toggle(disabled, false): %v", err)
	}
	if fresh.Paused() {
		t.Fatal("expected !Paused() after Toggle(disabled, false)")
	}
}
