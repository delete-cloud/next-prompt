package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

func (a app) ignore(sessions []string, reason string) error {
	if err := a.ensureDirs(); err != nil {
		return err
	}
	f, err := a.openEvents(os.O_RDWR|os.O_APPEND|os.O_CREATE, lockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	events, err := readRecords(f, 0)
	if err != nil {
		return err
	}
	// Global lock order: events.jsonl (already held exclusively) -> .next-prompt-ignored.lock.
	ignLock, err := a.openIgnoredLock()
	if err != nil {
		return err
	}
	defer ignLock.Close()

	known := make(map[string]bool)
	for _, e := range events {
		sid := str(e["sid"])
		if sid != "" && (e["kind"] == "prompt" || e["kind"] == "stop") {
			known[sid] = true
		}
	}
	inEvents := ignoredSessions(events)
	saved, status, err := a.readIgnoredFileUnlocked()
	if err != nil {
		return err
	}
	if status == ignoredFileNewerVersion {
		return fmt.Errorf("ignored.json version %d is newer than supported version %d", saved.Version, ignoredStoreVersion)
	}
	if status == ignoredFileCorrupt {
		a.logError("ignored.corrupt", errors.New("rebuilding corrupt ignored.json from events.jsonl"))
	}
	inFile := make(map[string]bool)
	if status == ignoredFileOK {
		inFile = sidSet(saved.SIDs)
	}
	needFileSync := status != ignoredFileOK
	for sid := range inEvents {
		if !inFile[sid] {
			needFileSync = true
		}
	}

	writeMergedFile := func() error {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		merged := sidSet(nil)
		for sid := range inEvents {
			merged[sid] = true
		}
		for sid := range inFile {
			merged[sid] = true
		}
		if err := a.writeIgnoredFile(merged, info.Size()); err != nil {
			return err
		}
		inFile = merged
		needFileSync = false
		return nil
	}

	for _, want := range sessions {
		id, hits := "", 0
		if known[want] {
			id, hits = want, 1
		} else {
			for sid := range known {
				if strings.HasPrefix(sid, want) {
					id, hits = sid, hits+1
				}
			}
		}
		switch {
		case hits == 0:
			fmt.Printf("%s: no such session\n", want)
		case hits > 1:
			fmt.Printf("%s: matches %d sessions, give more of the id\n", want, hits)
		case inEvents[id] && inFile[id]:
			fmt.Printf("%s: already ignored\n", id)
		default:
			// Dual-write order: events.jsonl FIRST (so running legacy shims see it even on crash),
			// then ignored.json atomically SECOND.
			if !inEvents[id] {
				if err := writeEvents(f, record{"v": 1, "kind": "ignore", "ts": timestamp(time.Now()), "sid": id, "reason": reason}); err != nil {
					return err
				}
				inEvents[id] = true
			}
			inFile[id] = true
			if err := writeMergedFile(); err != nil {
				return err
			}
			fmt.Printf("%s: ignored\n", id)
		}
	}
	if needFileSync {
		if err := writeMergedFile(); err != nil {
			return err
		}
	}
	return nil
}

func (a app) seed(days float64) error {
	if err := a.ensureDirs(); err != nil {
		return err
	}
	paths, err := filepath.Glob(filepath.Join(a.home, ".claude", "projects", "*", "*.jsonl"))
	if err != nil {
		return err
	}
	cutoff := timestamp(time.Now()) - days*86400
	counts := make(map[string]int)
	scanned := 0
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || timestamp(info.ModTime()) < cutoff {
			continue
		}
		scanned++
		prompts, _, err := transcriptHistory(path, "claude")
		if err != nil {
			continue
		}
		seen := make(map[string]bool)
		for _, prompt := range prompts {
			if seen[prompt] {
				continue
			}
			seen[prompt] = true
			if promptClass(prompt) != "short" {
				continue
			}
			cleaned := cleanPrompt(prompt)
			if utf8.RuneCountInString(cleaned) >= 2 && !strings.Contains(cleaned, "\n") && !strings.ContainsAny(cleaned[:1], "[<{") &&
				!strings.Contains(cleaned, "Caveat:") && !isEmptyWait(cleaned) {
				counts[cleaned]++
			}
		}
	}
	top := make([]string, 0, len(counts))
	for prompt := range counts {
		top = append(top, prompt)
	}
	slices.SortFunc(top, func(a, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		if an, bn := utf8.RuneCountInString(a), utf8.RuneCountInString(b); an != bn {
			return an - bn
		}
		return strings.Compare(a, b)
	})
	top = top[:min(40, len(top))]
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetIndent("", " ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(top); err != nil {
		return err
	}
	path := a.path("style_seed.json")
	if err := atomicFile(path, bytes.TrimSuffix(data.Bytes(), []byte("\n")), 0600); err != nil {
		return err
	}
	fmt.Printf("scanned %d transcripts, %d distinct short prompts, kept %d in %s\n", scanned, len(counts), len(top), path)
	return nil
}

func writeSyncedBackup(dir, prefix string, data []byte) (string, error) {
	stamp := time.Now().Format("20060102-150405")
	for attempt := 0; attempt < 100; attempt++ {
		name := fmt.Sprintf("%s-%s.jsonl", prefix, stamp)
		if attempt > 0 {
			name = fmt.Sprintf("%s-%s-%d.jsonl", prefix, stamp, attempt)
		}
		path := filepath.Join(dir, name)
		f, err := createPrivateFileExclusive(path)
		if errors.Is(err, os.ErrExist) || os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, writeErr := f.Write(data)
		var syncErr error
		if writeErr == nil {
			syncErr = f.Sync()
		}
		closeErr := f.Close()
		if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return path, nil
	}
	return "", errors.New("could not allocate unique backup filename")
}

// prune compacts events.jsonl in place under its existing handle/inode exclusive lock (never
// os.Rename), preserving all kind:"ignore" records and writing a verified backup first.
func (a app) prune(days float64, dryRun bool) error {
	if math.IsNaN(days) || math.IsInf(days, 0) || days <= 0 {
		return fmt.Errorf("--days must be a finite positive number, got %v", days)
	}
	if !dryRun {
		if err := a.ensureDirs(); err != nil {
			return err
		}
	}
	// Explicitly O_RDWR WITHOUT O_APPEND so Seek(0, io.SeekStart) rewrites from byte 0.
	// Dry-run stays strictly read-only under a shared lock.
	flags, lockMode := os.O_RDWR, lockExclusive
	if dryRun {
		flags, lockMode = os.O_RDONLY, lockShared
	}
	f, err := a.openEvents(flags, lockMode)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("no events.jsonl to prune")
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()

	// Check ignored.json schema compatibility BEFORE modifying events.jsonl.
	if !dryRun {
		if err := a.checkIgnoredWritableLocked(); err != nil {
			return err
		}
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	cutoff := timestamp(time.Now()) - days*86400
	var keptEvents []record
	var keptBuf bytes.Buffer
	total, dropped := 0, 0
	for idx, line := range bytes.Split(raw, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e record
		if err := json.Unmarshal(line, &e); err != nil || e == nil {
			return fmt.Errorf("events.jsonl:%d: malformed JSON record; refusing to prune", idx+1)
		}
		total++
		if e["kind"] == "ignore" || number(e["ts"], 0) >= cutoff {
			keptEvents = append(keptEvents, e)
			keptBuf.Write(line)
			keptBuf.WriteByte('\n')
		} else {
			dropped++
		}
	}
	if dryRun {
		fmt.Printf("dry-run: would keep %d of %d events (drop %d older than %.6g day(s))\n", len(keptEvents), total, dropped, days)
		return nil
	}
	if dropped == 0 {
		fmt.Printf("0 events older than %.6g day(s) (%d kept)\n", days, len(keptEvents))
		return nil
	}
	backupPath, err := writeSyncedBackup(a.path("backups"), "events", raw)
	if err != nil {
		return fmt.Errorf("backup before prune failed: %w", err)
	}
	rewrite := func() (int, error) {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
		n, err := f.Write(keptBuf.Bytes())
		if err != nil {
			return n, err
		}
		if err := f.Truncate(int64(n)); err != nil {
			return n, err
		}
		return n, f.Sync()
	}
	n, err := rewrite()
	if err != nil {
		// Best-effort rollback from in-memory original bytes; verified backup remains on disk.
		if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
			if rn, writeErr := f.Write(raw); writeErr == nil {
				_ = f.Truncate(int64(rn))
				_ = f.Sync()
			}
		}
		return fmt.Errorf("in-place prune rewrite failed (backup at %s): %w", backupPath, err)
	}
	// Sync ignored.json under events.jsonl lock (strict lock order) with the new file size.
	if err := a.syncIgnoredLocked(keptEvents, int64(n)); err != nil {
		return fmt.Errorf("pruned events.jsonl (backup at %s), but syncing ignored.json failed: %w", backupPath, err)
	}
	fmt.Printf("pruned %d events older than %.6g day(s) (%d kept, backup: %s)\n", dropped, days, len(keptEvents), backupPath)
	return nil
}
