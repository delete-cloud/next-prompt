package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
)

const (
	ignoredStoreVersion  = 1
	ignoredSyncThreshold = int64(256 * 1024)
)

type ignoredStore struct {
	Version      int      `json:"v"`
	SyncedOffset int64    `json:"synced_offset"`
	SIDs         []string `json:"sids"`
}

type ignoredFileStatus int

const (
	ignoredFileMissing ignoredFileStatus = iota
	ignoredFileOK
	ignoredFileCorrupt
	ignoredFileNewerVersion
)

func sidSet(sids []string) map[string]bool {
	set := make(map[string]bool, len(sids))
	for _, sid := range sids {
		if sid != "" {
			set[sid] = true
		}
	}
	return set
}

func sortedSIDs(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for sid := range set {
		if sid != "" {
			out = append(out, sid)
		}
	}
	slices.Sort(out)
	return out
}

// readIgnoredFileUnlocked reads and parses ignored.json without taking .next-prompt-ignored.lock.
// Callers must either already hold .next-prompt-ignored.lock or go through readIgnoredFile.
// Corrupt JSON or unsupported future versions are classified cleanly instead of bricking readers.
func (a app) readIgnoredFileUnlocked() (ignoredStore, ignoredFileStatus, error) {
	data, err := readFileShareDelete(a.path("ignored.json"))
	if errors.Is(err, os.ErrNotExist) {
		return ignoredStore{}, ignoredFileMissing, nil
	}
	if err != nil {
		return ignoredStore{}, ignoredFileMissing, err
	}
	data = stripUTF8BOM(data)
	if len(bytes.TrimSpace(data)) == 0 {
		return ignoredStore{}, ignoredFileCorrupt, nil
	}
	var envelope struct {
		Version int `json:"v"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Version < 0 {
		return ignoredStore{}, ignoredFileCorrupt, nil
	}
	if envelope.Version > ignoredStoreVersion {
		return ignoredStore{Version: envelope.Version}, ignoredFileNewerVersion, nil
	}
	var store ignoredStore
	if err := json.Unmarshal(data, &store); err != nil {
		return ignoredStore{}, ignoredFileCorrupt, nil
	}
	return store, ignoredFileOK, nil
}

// readIgnoredFile reads ignored.json, taking a shared lock on .next-prompt-ignored.lock when it
// exists so concurrent atomic rewrites do not collide on Windows. It never creates the lock file,
// preserving strict read-only behavior for commands like doctor, report, and replay.
func (a app) readIgnoredFile() (ignoredStore, ignoredFileStatus, error) {
	lock, err := os.OpenFile(a.path(".next-prompt-ignored.lock"), os.O_RDONLY, 0)
	if err == nil {
		defer lock.Close()
		if err := flock(lock, lockShared); err != nil {
			return ignoredStore{}, ignoredFileMissing, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return ignoredStore{}, ignoredFileMissing, err
	}
	return a.readIgnoredFileUnlocked()
}

func (a app) writeIgnoredFile(sids map[string]bool, offset int64) error {
	payload := ignoredStore{
		Version:      ignoredStoreVersion,
		SyncedOffset: offset,
		SIDs:         sortedSIDs(sids),
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", " ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return err
	}
	return atomicFile(a.path("ignored.json"), buf.Bytes(), 0600)
}

func (a app) openIgnoredLock() (*os.File, error) {
	f, err := os.OpenFile(a.path(".next-prompt-ignored.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, lockExclusive); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// scanIgnoredFromOffset reads events.jsonl from offset to EOF on an already-locked descriptor
// without calling readTail (which would overwrite the starting seek position).
func scanIgnoredFromOffset(f *os.File, offset int64) ([]string, error) {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var found []string
	marker := []byte("ignore")
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 || !bytes.Contains(line, marker) {
			continue
		}
		var e record
		if json.Unmarshal(line, &e) == nil && e["kind"] == "ignore" {
			if sid := str(e["sid"]); sid != "" {
				found = append(found, sid)
			}
		}
	}
	return found, nil
}

// Path A: strictly read-only union of ignored.json and an already-loaded full event log.
// Used by full-log commands (report, doctor, replay) so they perform zero writes.
// Falls back cleanly to fullEvents alone when ignored.json is missing, corrupt, or newer version.
func (a app) readIgnoredReadOnly(fullEvents []record) (map[string]bool, error) {
	ignored := ignoredSessions(fullEvents)
	saved, status, err := a.readIgnoredFile()
	if err != nil {
		return nil, err
	}
	if status == ignoredFileOK {
		for _, sid := range saved.SIDs {
			if sid != "" {
				ignored[sid] = true
			}
		}
	}
	return ignored, nil
}

// ignoredLocked provides exclusive, schema-checked access to ignored.json while the caller already
// holds events.jsonl's exclusive lock (global lock order: events.jsonl -> .next-prompt-ignored.lock).
type ignoredLocked struct {
	app          app
	eventsFile   *os.File
	inEvents     map[string]bool
	inFile       map[string]bool
	needFileSync bool
}

func (s *ignoredLocked) hasInFile(sid string) bool { return s.inFile[sid] }

func (s *ignoredLocked) markAndPersist(sid string) error {
	s.inFile[sid] = true
	return s.persist()
}

func (s *ignoredLocked) persist() error {
	info, err := s.eventsFile.Stat()
	if err != nil {
		return err
	}
	merged := sidSet(nil)
	for sid := range s.inEvents {
		merged[sid] = true
	}
	for sid := range s.inFile {
		merged[sid] = true
	}
	if err := s.app.writeIgnoredFile(merged, info.Size()); err != nil {
		return err
	}
	s.inFile = merged
	s.needFileSync = false
	return nil
}

// withIgnoredLocked acquires .next-prompt-ignored.lock exclusively under an already-held
// events.jsonl exclusive lock, validates ignored.json schema compatibility, invokes fn,
// and persists any pending file sync before releasing the lock.
func (a app) withIgnoredLocked(eventsFile *os.File, inEvents map[string]bool, fn func(*ignoredLocked) error) error {
	lock, err := a.openIgnoredLock()
	if err != nil {
		return err
	}
	defer lock.Close()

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
	needSync := status != ignoredFileOK
	for sid := range inEvents {
		if !inFile[sid] {
			needSync = true
		}
	}
	state := &ignoredLocked{
		app:          a,
		eventsFile:   eventsFile,
		inEvents:     inEvents,
		inFile:       inFile,
		needFileSync: needSync,
	}
	if err := fn(state); err != nil {
		return err
	}
	if state.needFileSync {
		return state.persist()
	}
	return nil
}

// checkIgnoredWritableLocked verifies ignored.json is not a newer schema version before a mutating
// Path B command modifies events.jsonl. Caller must already hold events.jsonl's exclusive lock.
func (a app) checkIgnoredWritableLocked() error {
	lock, err := a.openIgnoredLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	saved, status, err := a.readIgnoredFileUnlocked()
	if err != nil {
		return err
	}
	if status == ignoredFileNewerVersion {
		return fmt.Errorf("ignored.json version %d is newer than supported version %d", saved.Version, ignoredStoreVersion)
	}
	return nil
}

// Path B: sync ignored.json when the caller ALREADY holds events.jsonl's exclusive handle lock.
// Invariant: NEVER opens or locks events.jsonl again (global lock order: events.jsonl -> .next-prompt-ignored.lock).
func (a app) syncIgnoredLocked(allEvents []record, eventsSize int64) error {
	lock, err := a.openIgnoredLock()
	if err != nil {
		return err
	}
	defer lock.Close()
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
	merged := make(map[string]bool)
	if status == ignoredFileOK {
		merged = sidSet(saved.SIDs)
	}
	for sid := range ignoredSessions(allEvents) {
		merged[sid] = true
	}
	return a.writeIgnoredFile(merged, eventsSize)
}

// Path C: unlocked tail-only callers (suggest, latestSuggestion). Opens events.jsonl with a shared
// lock, fast-paths when synced_offset matches size, and otherwise incrementally scans [offset, size)
// on the same fd to bootstrap historical ignores and self-heal legacy, corrupt, or interrupted writes.
func (a app) reconcileAndLoadIgnored() (map[string]bool, error) {
	f, err := a.openEvents(os.O_RDONLY, lockShared)
	if errors.Is(err, os.ErrNotExist) {
		saved, status, readErr := a.readIgnoredFile()
		if readErr != nil {
			return nil, readErr
		}
		if status == ignoredFileOK {
			return sidSet(saved.SIDs), nil
		}
		return make(map[string]bool), nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// Size is stable while holding events.jsonl's shared lock (appenders require exclusive lock).
	size := info.Size()

	saved, status, err := a.readIgnoredFile()
	if err == nil && status == ignoredFileOK && saved.SyncedOffset == size {
		return sidSet(saved.SIDs), nil
	}

	lock, err := a.openIgnoredLock()
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	saved, status, err = a.readIgnoredFileUnlocked()
	if err != nil {
		return nil, err
	}
	if status == ignoredFileOK && saved.SyncedOffset == size {
		return sidSet(saved.SIDs), nil
	}
	// Unknown future schema: scan events.jsonl in memory without clobbering the newer file.
	if status == ignoredFileNewerVersion {
		a.logError("ignored.version", fmt.Errorf("ignored.json version %d > %d; falling back to full events scan", saved.Version, ignoredStoreVersion))
		found, scanErr := scanIgnoredFromOffset(f, 0)
		if scanErr != nil {
			return nil, scanErr
		}
		return sidSet(found), nil
	}
	if status == ignoredFileCorrupt {
		a.logError("ignored.corrupt", errors.New("rebuilding corrupt ignored.json from events.jsonl"))
	}

	offset := saved.SyncedOffset
	resetOffset := false
	if status != ignoredFileOK || offset < 0 || size < offset {
		offset = 0
		resetOffset = true
	}
	if offset > 0 {
		var prev [1]byte
		if _, err := f.ReadAt(prev[:], offset-1); err != nil || prev[0] != '\n' {
			offset = 0
			resetOffset = true
		}
	}

	found, err := scanIgnoredFromOffset(f, offset)
	if err != nil {
		return nil, err
	}
	sids := make(map[string]bool)
	if status == ignoredFileOK {
		sids = sidSet(saved.SIDs)
	}
	added := false
	for _, sid := range found {
		if !sids[sid] {
			sids[sid] = true
			added = true
		}
	}
	// Avoid rewriting ignored.json on every small turn when no new ignore was seen;
	// always persist on bootstrap/rebuild, new ignores, offset reset, or >=256 KB lag.
	if status != ignoredFileOK || added || resetOffset || size-saved.SyncedOffset >= ignoredSyncThreshold {
		if err := a.writeIgnoredFile(sids, size); err != nil {
			return nil, err
		}
	}
	return sids, nil
}
