// Package store owns application paths, configuration, event logs and host policy.
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
)

func ReadObject(input io.Reader, hookPayload bool) (Record, error) {
	data, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	data = platform.StripUTF8BOM(data)
	if len(data) == 0 || hookPayload && Trim(string(data)) == "" {
		return Record{}, nil
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	rec := Object(value)
	if rec == nil && !hookPayload {
		return nil, errors.New("expected a JSON object")
	}
	return rec, nil
}

func (a App) OpenWorkerLog() (*os.File, error) {
	path := a.Path("worker.log")
	f, err := openRegularLogLocked(path, true)
	if err != nil {
		return nil, err
	}
	trimOpenLogFile(f, logFileMaxBytes, logFileKeepBytes)
	finfo, statErr := f.Stat()
	_ = f.Close()
	if statErr != nil {
		return nil, statErr
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	outInfo, err := out.Stat()
	if err != nil || !outInfo.Mode().IsRegular() || !os.SameFile(finfo, outInfo) {
		_ = out.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("worker log path %s changed during open", path)
	}
	if err := platform.SingleLinkRegularFile(out); err != nil {
		_ = out.Close()
		return nil, err
	}
	return out, nil
}

const (
	EventTail = 4_000_000
	// Events newer than a stop are at the end of the log; this covers far more than one prediction's lifetime.
	StaleTail = 400_000
	// Cap diagnostic log files so long-running installs cannot grow errors.log or worker.log unboundedly.
	logFileMaxBytes  = 1 << 20
	logFileKeepBytes = 256 << 10
)

// App identifies one user home and data directory. Construction does not create files.
type App struct {
	Home string
	Data string
}

func Env(name string) string {
	if value := os.Getenv("NEXT_PROMPT_" + name); value != "" {
		return value
	}
	return os.Getenv("NP_SHADOW_" + name)
}

func NewApp() (App, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return App{}, err
	}
	data := Env("HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share", "next-prompt")
	}
	data, err = filepath.Abs(data)
	return App{Home: home, Data: data}, err
}

func (a App) Path(name string) string { return filepath.Join(a.Data, name) }

func (a App) EnsureDirs() error {
	for _, name := range []string{"", "jobs", "samples", "dedupe", "backups"} {
		if err := os.MkdirAll(a.Path(name), 0700); err != nil {
			return err
		}
	}
	return nil
}

// trimOpenLogFile trims an exclusively locked open log file in place to at most keepBytes
// (aligned to a line boundary when possible) if its size exceeds maxBytes.
func trimOpenLogFile(f *os.File, maxBytes, keepBytes int64) {
	info, err := f.Stat()
	if err != nil || info.Size() <= maxBytes {
		return
	}
	tail, err := ReadTail(f, keepBytes)
	if err != nil {
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return
	}
	n, err := f.Write(tail)
	if err != nil {
		return
	}
	_ = f.Truncate(int64(n))
}

// openRegularLocked opens path without following symlinks, acquires lock, and re-verifies
// single-link regular-file identity under lock to guard against TOCTOU symlink swaps or hard links.
func openRegularLocked(path string, flags, lock int) (*os.File, error) {
	if flags&os.O_APPEND != 0 {
		return nil, errors.New("openLog: O_APPEND is incompatible with tail repair and Windows file locking")
	}
	if flags&os.O_TRUNC != 0 {
		return nil, errors.New("openLog: O_TRUNC is forbidden before regular-file verification")
	}
	for attempt := 0; attempt < 3; attempt++ {
		linfo, lerr := os.Lstat(path)
		if lerr == nil {
			if !linfo.Mode().IsRegular() {
				return nil, fmt.Errorf("log path %s is not a regular file", path)
			}
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return nil, lerr
		} else if flags&os.O_CREATE == 0 {
			return nil, lerr
		}

		openFlags := flags
		if errors.Is(lerr, os.ErrNotExist) && flags&os.O_CREATE != 0 {
			// Use O_EXCL on first-time creation so a racing dangling symlink cannot create a foreign target.
			openFlags |= os.O_EXCL
		}
		f, err := os.OpenFile(path, openFlags, 0600)
		if err != nil {
			if openFlags&os.O_EXCL != 0 && (errors.Is(err, os.ErrExist) || os.IsExist(err)) && attempt < 2 {
				continue
			}
			return nil, err
		}
		finfo, err := f.Stat()
		if err != nil || !finfo.Mode().IsRegular() || (lerr == nil && !os.SameFile(linfo, finfo)) {
			_ = f.Close()
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("log path %s is not a regular file", path)
		}
		if err := platform.Flock(f, lock); err != nil {
			_ = f.Close()
			return nil, err
		}
		// Re-verify path and link count under lock so a concurrent symlink swap or hard link cannot target an unrelated file.
		linfo2, lerr2 := os.Lstat(path)
		if lerr2 != nil || !linfo2.Mode().IsRegular() || !os.SameFile(linfo2, finfo) {
			_ = f.Close()
			if lerr2 != nil {
				return nil, lerr2
			}
			return nil, fmt.Errorf("log path %s changed during open", path)
		}
		if err := platform.SingleLinkRegularFile(f); err != nil {
			_ = f.Close()
			return nil, err
		}
		return f, nil
	}
	return nil, fmt.Errorf("log path %s changed during open", path)
}

// openRegularLogLocked opens path for read-write without following symlinks, acquires an exclusive
// lock, and re-verifies regular-file identity after locking to guard against TOCTOU swaps.
func openRegularLogLocked(path string, create bool) (*os.File, error) {
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	return openRegularLocked(path, flags, platform.LockExclusive)
}

// trimLogFile trims path in place under an exclusive lock when its size exceeds maxBytes.
// Symlinks and non-regular files are refused so log rotation cannot truncate an unrelated target.
func trimLogFile(path string, maxBytes, keepBytes int64) {
	linfo, err := os.Lstat(path)
	if err != nil || !linfo.Mode().IsRegular() || linfo.Size() <= maxBytes {
		return
	}
	f, err := openRegularLogLocked(path, false)
	if err != nil {
		return
	}
	defer f.Close()
	trimOpenLogFile(f, maxBytes, keepBytes)
}

func (a App) LogError(where string, err error) {
	if err == nil || a.EnsureDirs() != nil {
		return
	}
	f, openErr := openRegularLogLocked(a.Path("errors.log"), true)
	if openErr != nil {
		return
	}
	defer f.Close()
	trimOpenLogFile(f, logFileMaxBytes, logFileKeepBytes)
	if _, seekErr := f.Seek(0, io.SeekEnd); seekErr != nil {
		return
	}
	fmt.Fprintf(f, "%s %s %q\n", time.Now().Format("2006-01-02T15:04:05"), where, err.Error())
}

func (a App) Paused() bool { return platform.Exists(a.Path("disabled")) || Env("DISABLE") != "" }

func (a App) Toggle(name string, enabled bool) error {
	path := a.Path(name)
	if !enabled {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := a.EnsureDirs(); err != nil {
		return err
	}
	f, err := platform.CreatePrivateFileExclusive(path)
	if err == nil {
		return f.Close()
	}
	if !errors.Is(err, os.ErrExist) && !os.IsExist(err) {
		return err
	}
	linfo, lerr := os.Lstat(path)
	if lerr != nil {
		return lerr
	}
	if !linfo.Mode().IsRegular() {
		return fmt.Errorf("toggle path %s is not a regular file", path)
	}
	existing, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer existing.Close()
	finfo, err := existing.Stat()
	if err != nil {
		return err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return fmt.Errorf("toggle path %s is not a regular file", path)
	}
	return platform.SingleLinkRegularFile(existing)
}

func Timestamp(t time.Time) float64 {
	return float64(t.Unix()) + float64(t.Nanosecond())/1e9
}

func LocalDay(ts float64) string { return time.Unix(int64(ts), 0).Format("2006-01-02") }

// repairTrailingLine checks whether f ends cleanly with a newline while holding an exclusive lock.
// A valid JSON object missing only its trailing newline is kept (caller prepends '\n'); a truncated
// or malformed trailing fragment is truncated back to the previous newline so subsequent appends
// cannot be concatenated onto corrupt bytes and lost.
func repairTrailingLine(f *os.File, size int64) (writeStart int64, needLeadingNL bool, err error) {
	if size <= 0 {
		return 0, false, nil
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], size-1); err != nil {
		return size, false, err
	}
	if last[0] == '\n' {
		return size, false, nil
	}
	const chunkSize int64 = 64 * 1024
	lineStart := int64(0)
	for end := size; end > 0; {
		start := max(int64(0), end-chunkSize)
		buf := make([]byte, end-start)
		if _, err := f.ReadAt(buf, start); err != nil {
			return size, false, err
		}
		if idx := bytes.LastIndexByte(buf, '\n'); idx >= 0 {
			lineStart = start + int64(idx) + 1
			break
		}
		end = start
	}
	tail := make([]byte, size-lineStart)
	if _, err := f.ReadAt(tail, lineStart); err != nil {
		return size, false, err
	}
	if len(bytes.TrimSpace(tail)) == 0 {
		if err := f.Truncate(lineStart); err != nil {
			return size, false, err
		}
		return lineStart, false, nil
	}
	var rec Record
	if json.Unmarshal(tail, &rec) == nil && rec != nil {
		return size, true, nil
	}
	if err := f.Truncate(lineStart); err != nil {
		return size, false, err
	}
	return lineStart, false, nil
}

func WriteEvents(f *os.File, events ...Record) error {
	var data bytes.Buffer
	for _, event := range events {
		if err := WriteJSON(&data, event); err != nil {
			return err
		}
	}
	if data.Len() == 0 {
		return nil
	}
	if err := platform.SingleLinkRegularFile(f); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	writeStart, needNL, err := repairTrailingLine(f, info.Size())
	if err != nil {
		return err
	}
	payload := data.Bytes()
	if needNL {
		payload = append([]byte{'\n'}, payload...)
	}
	if _, err := f.Seek(writeStart, io.SeekStart); err != nil {
		return err
	}
	n, err := f.Write(payload)
	if err != nil || n != len(payload) {
		if err == nil {
			err = io.ErrShortWrite
		}
		if truncErr := f.Truncate(writeStart); truncErr != nil {
			return errors.Join(err, fmt.Errorf("rollback truncate: %w", truncErr))
		}
		return err
	}
	return nil
}

func ReadTail(f *os.File, limit int64) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	truncated := limit > 0 && info.Size() > limit
	offset := int64(0)
	if truncated {
		offset = info.Size() - limit
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if truncated {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		}
	}
	return data, err
}

func ReadRecords(f *os.File, tail int64) ([]Record, error) {
	data, err := ReadTail(f, tail)
	if err != nil {
		return nil, err
	}
	var events []Record
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var event Record
		if json.Unmarshal(line, &event) == nil && event != nil {
			events = append(events, event)
		}
	}
	return events, nil
}

func (a App) AcquireLock(name string) (*os.File, error) {
	if err := a.EnsureDirs(); err != nil {
		return nil, err
	}
	return platform.AcquireLock(a.Path(name))
}

func (a App) openLog(name string, flags, lock int) (*os.File, error) {
	return openRegularLocked(a.Path(name), flags, lock)
}

func (a App) OpenEvents(flags, lock int) (*os.File, error) {
	return a.openLog("events.jsonl", flags, lock)
}

func (a App) Append(events ...Record) error {
	f, err := a.OpenEvents(os.O_RDWR|os.O_CREATE, platform.LockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	return WriteEvents(f, events...)
}

func (a App) AppendEval(events ...Record) error {
	f, err := a.openLog("eval.jsonl", os.O_RDWR|os.O_CREATE, platform.LockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	return WriteEvents(f, events...)
}

// Events reads strictly from Events.jsonl so hot-path eventTail is never polluted by eval.jsonl.
func (a App) Events(tail int64) ([]Record, error) {
	f, err := a.OpenEvents(os.O_RDONLY, platform.LockShared)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadRecords(f, tail)
}

func (a App) EvalEvents() ([]Record, error) {
	f, err := a.openLog("eval.jsonl", os.O_RDONLY, platform.LockShared)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadRecords(f, 0)
}

// EventsWithEval returns the raw events.jsonl records and an ordered union (events.jsonl first,
// then eval.jsonl) so newer eval.jsonl judge verdicts overwrite legacy ones on duplicate judgeIDs.
func (a App) EventsWithEval() (events, merged []Record, err error) {
	events, err = a.Events(0)
	if err != nil {
		return nil, nil, err
	}
	eval, err := a.EvalEvents()
	if err != nil {
		return nil, nil, err
	}
	if len(eval) == 0 {
		return events, events, nil
	}
	merged = make([]Record, 0, len(events)+len(eval))
	merged = append(merged, events...)
	merged = append(merged, eval...)
	return events, merged, nil
}

// EventsAfter returns the bounded tail when it contains a record matching anchor, and otherwise the
// whole log. Appends are ordered in the file even where timestamps are not (late prompts carry their
// turn's start time), so every record appended after the anchor is then in the result.
func (a App) EventsAfter(anchor func(Record) bool, tail int64) ([]Record, error) {
	recent, err := a.Events(tail)
	if err != nil {
		return nil, err
	}
	for _, e := range recent {
		if anchor(e) {
			return recent, nil
		}
	}
	return a.Events(0)
}

func (a App) LoadConfig() (Configuration, error) {
	data, err := platform.ReadFileShareDelete(a.Path("config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return make(Configuration), nil
	}
	if err != nil {
		return nil, err
	}
	data = platform.StripUTF8BOM(data)
	if len(bytes.TrimSpace(data)) == 0 {
		return make(Configuration), nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var cfg Configuration
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("config.json: %w (fix or move the file aside, then rerun)", err)
	}
	if cfg == nil {
		return nil, errors.New("config.json: must be a JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("config.json: unexpected trailing data")
	}
	return cfg, nil
}

func (a App) Config() Configuration {
	cfg, err := a.LoadConfig()
	if err != nil {
		a.LogError("config", err)
		return make(Configuration)
	}
	return cfg
}

func (a App) UpdateConfig(key string, value any) error {
	return a.MutateConfig(func(cfg Configuration) error {
		if value == nil {
			delete(cfg, key)
			return nil
		}
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		cfg[key] = data
		return nil
	})
}

func (a App) MutateConfig(mutate func(Configuration) error) error {
	lock, err := a.AcquireLock(".next-prompt-config.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	if err := mutate(cfg); err != nil {
		return err
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(cfg); err != nil {
		return err
	}
	return platform.AtomicFile(a.Path("config.json"), encoded.Bytes(), 0600)
}

func IgnoredSessions(events []Record) map[string]bool {
	ignored := make(map[string]bool)
	for _, e := range events {
		if e["kind"] == "ignore" {
			ignored[Str(e["sid"])] = true
		}
	}
	return ignored
}
