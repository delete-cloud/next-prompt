package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
)

func (a App) Ignore(sessions []string, reason string) error {
	if err := a.EnsureDirs(); err != nil {
		return err
	}
	f, err := a.OpenEvents(os.O_RDWR|os.O_CREATE, platform.LockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	events, err := ReadRecords(f, 0)
	if err != nil {
		return err
	}
	known := make(map[string]bool)
	for _, e := range events {
		sid := Str(e["sid"])
		if sid != "" && (e["kind"] == "prompt" || e["kind"] == "stop") {
			known[sid] = true
		}
	}
	inEvents := IgnoredSessions(events)
	return a.withIgnoredLocked(f, inEvents, func(ign *ignoredLocked) error {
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
			case inEvents[id] && ign.hasInFile(id):
				fmt.Printf("%s: already ignored\n", id)
			default:
				// Dual-write order: events.jsonl FIRST (so running legacy shims see it even on crash),
				// then ignored.json atomically SECOND.
				if !inEvents[id] {
					if err := WriteEvents(f, Record{"v": 1, "kind": "ignore", "ts": Timestamp(time.Now()), "sid": id, "reason": reason}); err != nil {
						return err
					}
					inEvents[id] = true
				}
				if err := ign.markAndPersist(id); err != nil {
					return err
				}
				fmt.Printf("%s: ignored\n", id)
			}
		}
		return nil
	})
}

func writeSyncedBackup(dir, prefix string, data []byte) (string, error) {
	stamp := time.Now().Format("20060102-150405")
	for attempt := 0; attempt < 100; attempt++ {
		name := fmt.Sprintf("%s-%s.jsonl", prefix, stamp)
		if attempt > 0 {
			name = fmt.Sprintf("%s-%s-%d.jsonl", prefix, stamp, attempt)
		}
		path := filepath.Join(dir, name)
		f, err := platform.CreatePrivateFileExclusive(path)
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

// Prune compacts events.jsonl in place under its existing handle/inode exclusive lock (never
// os.Rename), preserving all kind:"ignore" records and writing a verified backup first.
func (a App) Prune(days float64, dryRun bool) error {
	if math.IsNaN(days) || math.IsInf(days, 0) || days <= 0 {
		return fmt.Errorf("--days must be a finite positive number, got %v", days)
	}
	if !dryRun {
		if err := a.EnsureDirs(); err != nil {
			return err
		}
	}
	// Explicitly O_RDWR WITHOUT O_APPEND so Seek(0, io.SeekStart) rewrites from byte 0.
	// Dry-run stays strictly read-only under a shared lock.
	flags, lockMode := os.O_RDWR, platform.LockExclusive
	if dryRun {
		flags, lockMode = os.O_RDONLY, platform.LockShared
	}
	f, err := a.OpenEvents(flags, lockMode)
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
	cutoff := Timestamp(time.Now()) - days*86400
	var keptEvents []Record
	var keptBuf bytes.Buffer
	total, dropped := 0, 0
	for idx, line := range bytes.Split(raw, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e Record
		if err := json.Unmarshal(line, &e); err != nil || e == nil {
			return fmt.Errorf("events.jsonl:%d: malformed JSON record; refusing to prune", idx+1)
		}
		total++
		if e["kind"] == "ignore" || Number(e["ts"], 0) >= cutoff {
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
	backupPath, err := writeSyncedBackup(a.Path("backups"), "events", raw)
	if err != nil {
		return fmt.Errorf("backup before prune failed: %w", err)
	}
	if err := platform.SingleLinkRegularFile(f); err != nil {
		return err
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
