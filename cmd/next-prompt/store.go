package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

type record = map[string]any
type configuration = map[string]json.RawMessage

const (
	eventTail = 4_000_000
	// Events newer than a stop are at the end of the log; this covers far more than one prediction's lifetime.
	staleTail = 400_000
	// Cap diagnostic log files so long-running installs cannot grow errors.log or worker.log unboundedly.
	logFileMaxBytes  = 1 << 20
	logFileKeepBytes = 256 << 10
)

// createPrivateTempFileFn is a test seam over createPrivateTempFile.
var createPrivateTempFileFn = createPrivateTempFile

type app struct {
	home string
	data string
}

func env(name string) string {
	if value := os.Getenv("NEXT_PROMPT_" + name); value != "" {
		return value
	}
	return os.Getenv("NP_SHADOW_" + name)
}

func newApp() (app, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return app{}, err
	}
	data := env("HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share", "next-prompt")
	}
	data, err = filepath.Abs(data)
	return app{home: home, data: data}, err
}

func (a app) path(name string) string { return filepath.Join(a.data, name) }

func (a app) ensureDirs() error {
	for _, name := range []string{"", "jobs", "samples", "dedupe", "backups"} {
		if err := os.MkdirAll(a.path(name), 0700); err != nil {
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
	tail, err := readTail(f, keepBytes)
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

// openRegularLogLocked opens path for read-write without following symlinks, acquires an exclusive
// lock, and re-verifies regular-file identity after locking to guard against TOCTOU swaps.
func openRegularLogLocked(path string, create bool) (*os.File, error) {
	linfo, lerr := os.Lstat(path)
	if lerr == nil {
		if !linfo.Mode().IsRegular() {
			return nil, fmt.Errorf("log path %s is not a regular file", path)
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return nil, lerr
	} else if !create {
		return nil, lerr
	}
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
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
	if err := flock(f, lockExclusive); err != nil {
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
	if err := singleLinkRegularFile(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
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

func (a app) logError(where string, err error) {
	if err == nil || a.ensureDirs() != nil {
		return
	}
	f, openErr := openRegularLogLocked(a.path("errors.log"), true)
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

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func stripUTF8BOM(data []byte) []byte {
	return bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
}

func stagedFile(path string, data []byte, mode os.FileMode) (string, error) {
	var (
		f   *os.File
		err error
	)
	if mode&0077 == 0 {
		f, err = createPrivateTempFileFn(filepath.Dir(path), ".next-prompt.tmp-")
	} else {
		f, err = os.CreateTemp(filepath.Dir(path), ".next-prompt.tmp-*")
	}
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func atomicFile(path string, data []byte, mode os.FileMode) error {
	staged, err := stagedFile(path, data, mode)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	return replaceFile(staged, path)
}

func (a app) paused() bool { return exists(a.path("disabled")) || env("DISABLE") != "" }

func (a app) toggle(name string, enabled bool) error {
	if !enabled {
		err := os.Remove(a.path(name))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := a.ensureDirs(); err != nil {
		return err
	}
	f, err := os.OpenFile(a.path(name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

func timestamp(t time.Time) float64 {
	return float64(t.Unix()) + float64(t.Nanosecond())/1e9
}

func localDay(ts float64) string { return time.Unix(int64(ts), 0).Format("2006-01-02") }

func number(v any, fallback float64) float64 {
	if n, ok := v.(float64); ok {
		return n
	}
	return fallback
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func object(v any) record {
	r, _ := v.(map[string]any)
	return r
}

func list(v any) []any {
	values, _ := v.([]any)
	return values
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func pick(r record, names ...string) any {
	for _, name := range names {
		v := r[name]
		switch x := v.(type) {
		case nil:
			continue
		case string:
			if x == "" {
				continue
			}
		case []any:
			if len(x) == 0 {
				continue
			}
		case map[string]any:
			if len(x) == 0 {
				continue
			}
		}
		return v
	}
	return nil
}

func stringOr(v any, fallback string) string {
	if truthy(v) {
		return fmt.Sprint(v)
	}
	return fallback
}

func copyRecord(r record) record {
	out := make(record, len(r))
	for k, v := range r {
		out[k] = v
	}
	return out
}

func jsonLine(v any) ([]byte, error) {
	var raw bytes.Buffer
	encoder := json.NewEncoder(&raw)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	// Match json.dumps default separators without changing literal string content.
	var line bytes.Buffer
	var quoted, escaped bool
	for _, b := range raw.Bytes() {
		line.WriteByte(b)
		if quoted {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				quoted = false
			}
		} else if b == '"' {
			quoted = true
		} else if b == ',' || b == ':' {
			line.WriteByte(' ')
		}
	}
	return line.Bytes(), nil
}

func writeJSON(w io.Writer, v any) error {
	line, err := jsonLine(v)
	if err != nil {
		return err
	}
	_, err = w.Write(line)
	return err
}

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
	var rec record
	if json.Unmarshal(tail, &rec) == nil && rec != nil {
		return size, true, nil
	}
	if err := f.Truncate(lineStart); err != nil {
		return size, false, err
	}
	return lineStart, false, nil
}

func writeEvents(f *os.File, events ...record) error {
	var data bytes.Buffer
	for _, event := range events {
		if err := writeJSON(&data, event); err != nil {
			return err
		}
	}
	if data.Len() == 0 {
		return nil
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

func readTail(f *os.File, limit int64) ([]byte, error) {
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

func readRecords(f *os.File, tail int64) ([]record, error) {
	data, err := readTail(f, tail)
	if err != nil {
		return nil, err
	}
	var events []record
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var event record
		if json.Unmarshal(line, &event) == nil && event != nil {
			events = append(events, event)
		}
	}
	return events, nil
}

func (a app) acquireLock(name string) (*os.File, error) {
	if err := a.ensureDirs(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(a.path(name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, lockExclusive); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (a app) openLog(name string, flags, lock int) (*os.File, error) {
	if flags&os.O_APPEND != 0 {
		return nil, errors.New("openLog: O_APPEND is incompatible with tail repair and Windows file locking")
	}
	f, err := os.OpenFile(a.path(name), flags, 0600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, lock); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (a app) openEvents(flags, lock int) (*os.File, error) {
	return a.openLog("events.jsonl", flags, lock)
}

func (a app) append(events ...record) error {
	f, err := a.openEvents(os.O_RDWR|os.O_CREATE, lockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeEvents(f, events...)
}

func (a app) appendEval(events ...record) error {
	f, err := a.openLog("eval.jsonl", os.O_RDWR|os.O_CREATE, lockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeEvents(f, events...)
}

// events reads strictly from events.jsonl so hot-path eventTail is never polluted by eval.jsonl.
func (a app) events(tail int64) ([]record, error) {
	f, err := a.openEvents(os.O_RDONLY, lockShared)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readRecords(f, tail)
}

func (a app) evalEvents() ([]record, error) {
	f, err := a.openLog("eval.jsonl", os.O_RDONLY, lockShared)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readRecords(f, 0)
}

// eventsWithEval returns the raw events.jsonl records and an ordered union (events.jsonl first,
// then eval.jsonl) so newer eval.jsonl judge verdicts overwrite legacy ones on duplicate judgeIDs.
func (a app) eventsWithEval() (events, merged []record, err error) {
	events, err = a.events(0)
	if err != nil {
		return nil, nil, err
	}
	eval, err := a.evalEvents()
	if err != nil {
		return nil, nil, err
	}
	if len(eval) == 0 {
		return events, events, nil
	}
	merged = make([]record, 0, len(events)+len(eval))
	merged = append(merged, events...)
	merged = append(merged, eval...)
	return events, merged, nil
}

// eventsAfter returns the bounded tail when it contains a record matching anchor, and otherwise the
// whole log. Appends are ordered in the file even where timestamps are not (late prompts carry their
// turn's start time), so every record appended after the anchor is then in the result.
func (a app) eventsAfter(anchor func(record) bool, tail int64) ([]record, error) {
	recent, err := a.events(tail)
	if err != nil {
		return nil, err
	}
	for _, e := range recent {
		if anchor(e) {
			return recent, nil
		}
	}
	return a.events(0)
}

func (a app) loadConfig() (configuration, error) {
	data, err := readFileShareDelete(a.path("config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return make(configuration), nil
	}
	if err != nil {
		return nil, err
	}
	data = stripUTF8BOM(data)
	if len(bytes.TrimSpace(data)) == 0 {
		return make(configuration), nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var cfg configuration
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

func (a app) config() configuration {
	cfg, err := a.loadConfig()
	if err != nil {
		a.logError("config", err)
		return make(configuration)
	}
	return cfg
}

func (a app) updateConfig(key string, value any) error {
	return a.mutateConfig(func(cfg configuration) error {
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

func (a app) mutateConfig(mutate func(configuration) error) error {
	lock, err := a.acquireLock(".next-prompt-config.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, err := a.loadConfig()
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
	return atomicFile(a.path("config.json"), encoded.Bytes(), 0600)
}

func ignoredSessions(events []record) map[string]bool {
	ignored := make(map[string]bool)
	for _, e := range events {
		if e["kind"] == "ignore" {
			ignored[str(e["sid"])] = true
		}
	}
	return ignored
}
