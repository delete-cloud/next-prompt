package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	herdrStateVersion      = 1
	herdrStateMaxTerminals = 64
	herdrStateLockName     = ".next-prompt-herdr-state.lock"
)

// HerdrTerminalSuggestion is the latest live suggestion snapshot for one Herdr terminal pane.
type HerdrTerminalSuggestion struct {
	ID      string  `json:"id"`
	Text    string  `json:"text"`
	Source  string  `json:"source"`
	SID     string  `json:"sid"`
	TS      float64 `json:"ts"`
	MS      int64   `json:"ms"`
	ModelID string  `json:"model_id,omitempty"`
}

// HerdrState is the atomic live snapshot at <data>/herdr/state.json consumed by Herdr GUI.
type HerdrState struct {
	V         int                                `json:"v"`
	UpdatedAt float64                            `json:"updated_at"`
	Paused    bool                               `json:"paused"`
	Terminals map[string]HerdrTerminalSuggestion `json:"terminals"`
}

// HerdrStatePath returns the path to the Herdr live state snapshot file.
func HerdrStatePath(a store.App) string {
	return a.Path(filepath.Join("herdr", "state.json"))
}

func herdrStateDir(a store.App) string {
	return a.Path("herdr")
}

// HerdrTerminalID extracts HC_TERMINAL_ID (preferred) or HERDR_PANE_ID from host["env"],
// trimming whitespace and refusing empty strings.
func HerdrTerminalID(host any) string {
	h := store.Object(host)
	if h == nil {
		return ""
	}
	get := func(key string) string {
		switch env := h["env"].(type) {
		case map[string]any:
			return store.Trim(store.Str(env[key]))
		case map[string]string:
			return store.Trim(env[key])
		default:
			return ""
		}
	}
	if tid := get("HC_TERMINAL_ID"); tid != "" {
		return tid
	}
	return get("HERDR_PANE_ID")
}

// herdrTerminalIDForRecord resolves the Herdr terminal ID for rec, falling back to the
// most recent preceding event in events sharing the same (source, sid) session key.
func herdrTerminalIDForRecord(rec store.Record, events []store.Record) string {
	if tid := HerdrTerminalID(rec["host"]); tid != "" {
		return tid
	}
	key := RecordSessionKey(rec)
	if key == "" || len(events) == 0 {
		return ""
	}
	end := len(events) - 1
	stopID := store.Str(rec["stop_id"])
	if rec["kind"] == "stop" && stopID != "" {
		for i := len(events) - 1; i >= 0; i-- {
			if events[i]["kind"] == "stop" && store.Str(events[i]["stop_id"]) == stopID {
				end = i
				break
			}
		}
	}
	recTS := store.Number(rec["ts"], 0)
	for i := end; i >= 0; i-- {
		e := events[i]
		if RecordSessionKey(e) != key {
			continue
		}
		if recTS > 0 && store.Number(e["ts"], 0) > recTS {
			continue
		}
		if tid := HerdrTerminalID(e["host"]); tid != "" {
			return tid
		}
	}
	return ""
}

func int64Field(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
	}
	return 0
}

func ensureHerdrDir(a store.App, create bool) (bool, error) {
	dir := herdrStateDir(a)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return false, nil
		}
		if err := os.MkdirAll(a.Data, 0700); err != nil {
			return false, err
		}
		if mkErr := os.Mkdir(dir, 0700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return false, mkErr
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("herdr state directory %s is not a real directory", dir)
	}
	return true, nil
}

// herdrStateExistsOrUnsafe checks whether herdr/state.json exists without creating directories
// or acquiring locks. It still returns an error if herdr/ or state.json is a symlink or non-regular.
func herdrStateExistsOrUnsafe(a store.App) (bool, error) {
	dir := herdrStateDir(a)
	dirInfo, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return false, fmt.Errorf("herdr state directory %s is not a real directory", dir)
	}
	path := HerdrStatePath(a)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("herdr state path %s is not a regular file", path)
	}
	return true, nil
}

func readVerifiedSingleLinkFile(f *os.File, linfo os.FileInfo, path string) ([]byte, error) {
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, fmt.Errorf("herdr state path %s is not a regular file", path)
	}
	if err := platform.SingleLinkRegularFile(f); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

func pruneHerdrTerminals(terminals map[string]HerdrTerminalSuggestion, limit int) {
	if limit <= 0 || len(terminals) <= limit {
		return
	}
	type item struct {
		tid string
		ts  float64
	}
	items := make([]item, 0, len(terminals))
	for tid, entry := range terminals {
		items = append(items, item{tid: tid, ts: entry.TS})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].ts != items[j].ts {
			return items[i].ts < items[j].ts
		}
		return items[i].tid < items[j].tid
	})
	for i := 0; i < len(items)-limit; i++ {
		delete(terminals, items[i].tid)
	}
}

func mutateHerdrState(a store.App, create bool, mutate func(*HerdrState) bool) error {
	if !create {
		exists, err := herdrStateExistsOrUnsafe(a)
		if err != nil || !exists {
			return err
		}
	}
	lock, err := a.AcquireLock(herdrStateLockName)
	if err != nil {
		return err
	}
	defer lock.Close()

	dirExists, err := ensureHerdrDir(a, create)
	if err != nil || !dirExists {
		return err
	}

	statePath := HerdrStatePath(a)
	state := HerdrState{
		V:         herdrStateVersion,
		Paused:    a.Paused(),
		Terminals: make(map[string]HerdrTerminalSuggestion),
	}

	linfo, lerr := os.Lstat(statePath)
	switch {
	case errors.Is(lerr, os.ErrNotExist):
		if !create {
			return nil
		}
	case lerr != nil:
		return lerr
	default:
		if !linfo.Mode().IsRegular() {
			return fmt.Errorf("herdr state path %s is not a regular file", statePath)
		}
		existing, err := os.OpenFile(statePath, os.O_RDONLY, 0)
		if err != nil {
			return err
		}
		raw, verifyErr := readVerifiedSingleLinkFile(existing, linfo, statePath)
		closeErr := existing.Close()
		if verifyErr != nil {
			return verifyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			var saved HerdrState
			if json.Unmarshal(raw, &saved) == nil {
				state = saved
				if state.Terminals == nil {
					state.Terminals = make(map[string]HerdrTerminalSuggestion)
				}
			}
		}
	}

	if !mutate(&state) {
		return nil
	}

	state.V = herdrStateVersion
	state.UpdatedAt = store.Timestamp(time.Now())
	state.Paused = a.Paused()
	if state.Terminals == nil {
		state.Terminals = make(map[string]HerdrTerminalSuggestion)
	}
	pruneHerdrTerminals(state.Terminals, herdrStateMaxTerminals)

	var encoded bytes.Buffer
	enc := json.NewEncoder(&encoded)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(state); err != nil {
		return err
	}
	staged, err := platform.StagedFile(statePath, encoded.Bytes(), 0600)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	return platform.ReplaceFile(staged, statePath)
}

func setHerdrTerminal(a store.App, tid string, entry HerdrTerminalSuggestion) error {
	tid = store.Trim(tid)
	if tid == "" {
		return nil
	}
	return mutateHerdrState(a, true, func(state *HerdrState) bool {
		state.Terminals[tid] = entry
		return true
	})
}

func clearHerdrTerminal(a store.App, tid, source, sid string, preserveStopIDs map[string]bool) error {
	tid = store.Trim(tid)
	sessionKey := SessionKey(source, sid)
	if tid == "" && sessionKey == "" {
		return nil
	}
	return mutateHerdrState(a, false, func(state *HerdrState) bool {
		changed := false
		if tid != "" {
			if entry, ok := state.Terminals[tid]; ok && !preserveStopIDs[entry.ID] {
				delete(state.Terminals, tid)
				changed = true
			}
		}
		if sessionKey != "" {
			for k, entry := range state.Terminals {
				if SessionKey(entry.Source, entry.SID) == sessionKey && !preserveStopIDs[entry.ID] {
					delete(state.Terminals, k)
					changed = true
				}
			}
		}
		return changed
	})
}

func clearHerdrStopID(a store.App, stopID string) error {
	stopID = store.Trim(stopID)
	if stopID == "" {
		return nil
	}
	return mutateHerdrState(a, false, func(state *HerdrState) bool {
		changed := false
		for k, entry := range state.Terminals {
			if entry.ID == stopID {
				delete(state.Terminals, k)
				changed = true
			}
		}
		return changed
	})
}

func syncHerdrPaused(a store.App) error {
	return mutateHerdrState(a, false, func(state *HerdrState) bool {
		paused := a.Paused()
		if state.Paused == paused {
			return false
		}
		state.Paused = paused
		return true
	})
}

// SyncHerdrPaused atomically updates the "paused" field in herdr/state.json when it exists.
// Any error is logged via a.LogError("herdr_state", err) without failing the caller.
func SyncHerdrPaused(a store.App) {
	if err := syncHerdrPaused(a); err != nil {
		a.LogError("herdr_state", err)
	}
}

func recordHerdrSet(a store.App, tid string, entry HerdrTerminalSuggestion) {
	if err := setHerdrTerminal(a, tid, entry); err != nil {
		a.LogError("herdr_state", err)
	}
}

func recordHerdrClear(a store.App, tid, source, sid string, preserveStopIDs map[string]bool) {
	if err := clearHerdrTerminal(a, tid, source, sid, preserveStopIDs); err != nil {
		a.LogError("herdr_state", err)
	}
}

func recordHerdrClearStopID(a store.App, stopID string) {
	if err := clearHerdrStopID(a, stopID); err != nil {
		a.LogError("herdr_state", err)
	}
}

func newerStopIDs(recent []store.Record, stop store.Record) map[string]bool {
	stopID := store.Str(stop["stop_id"])
	stopTS := store.Number(stop["ts"], 0)
	var ids map[string]bool
	for _, e := range recent {
		if e["kind"] != "stop" || NonSupersedingStop(e) {
			continue
		}
		id := store.Str(e["stop_id"])
		if id != "" && id != stopID && store.Number(e["ts"], 0) > stopTS {
			if ids == nil {
				ids = make(map[string]bool)
			}
			ids[id] = true
		}
	}
	return ids
}
