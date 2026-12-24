package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

var (
	cancelReason = regexp.MustCompile(`(?i)cancel|abort|interrupt`)
	notEventName = regexp.MustCompile(`[^a-z]`)
)

func normEvent(s string) string {
	switch event := notEventName.ReplaceAllString(strings.ToLower(s), ""); event {
	case "stop", "afteragent":
		return "stop"
	case "userpromptsubmit", "beforeagent":
		return "prompt"
	default:
		return event
	}
}

func shrinkSample(v any) any {
	switch x := v.(type) {
	case string:
		if n := utf8.RuneCountInString(x); n > 300 {
			return fmt.Sprintf("%s…[%d]", store.RunePrefix(x, 300), n)
		}
	case map[string]any:
		rec := make(store.Record, len(x))
		for k, v := range x {
			rec[k] = shrinkSample(v)
		}
		return rec
	case []any:
		items := make([]any, min(5, len(x)))
		for i := range items {
			items[i] = shrinkSample(x[i])
		}
		return items
	}
	return v
}

func saveSample(a store.App, source, event string, payload store.Record) {
	if filepath.Base(source) != source {
		return
	}
	dir := a.Path("samples")
	prefix := source + "-" + event + "-"
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	count := 0
	for _, file := range files {
		if strings.HasPrefix(file.Name(), prefix) && strings.HasSuffix(file.Name(), ".json") {
			count++
		}
	}
	if count >= 3 {
		return
	}
	dest := filepath.Join(dir, fmt.Sprintf("%s%d.json", prefix, time.Now().UnixMilli()))
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	encoder := json.NewEncoder(f)
	encoder.SetIndent("", " ")
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(shrinkSample(payload))
}

func payloadEventID(payload store.Record) string {
	v := store.Pick(payload,
		"hook_event_id", "hookEventId",
		"event_id", "eventId",
		"message_id", "messageId",
		"turn_id", "turnId",
		"promptId", "prompt_id",
		"uuid",
		"executionNum",
	)
	if v == nil {
		return ""
	}
	return store.Trim(fmt.Sprint(v))
}

// latestHookBoundaries scans the recent event tail for (source, sid) and returns:
//   - stopAnchor: the latest non-superseding stop identity (so a prompt after a stop never
//     collides with the previous turn's prompt)
//   - promptAnchor: the latest non-late prompt/start identity (so a stop after a new prompt
//     never collides with the previous turn's stop even with identical reply text)
//   - almaTurn: the ACP message seen at an as-yet unmatched prompt
func latestHookBoundaries(a store.App, source, sid string) (stopAnchor, promptAnchor, almaTurn string) {
	sessionKey := SessionKey(source, sid)
	if sessionKey == "" {
		return "", "", ""
	}
	events, err := a.Events(store.StaleTail)
	if err != nil {
		return "", "", ""
	}
	for i := len(events) - 1; i >= 0 && (stopAnchor == "" || promptAnchor == ""); i-- {
		e := events[i]
		if RecordSessionKey(e) != sessionKey {
			continue
		}
		switch e["kind"] {
		case "stop":
			if stopAnchor == "" && !NonSupersedingStop(e) {
				if id := store.Str(e["stop_id"]); id != "" {
					stopAnchor = id
				} else {
					stopAnchor = fmt.Sprintf("s:%.9f", store.Number(e["ts"], 0))
				}
			}
		case "prompt":
			if promptAnchor == "" && !store.Truthy(e["late"]) {
				promptAnchor = fmt.Sprintf("p:%.9f", store.Number(e["ts"], 0))
				if stopAnchor == "" {
					almaTurn = store.Str(store.Object(e["host"])["alma_turn"])
				}
			}
		case "start":
			if promptAnchor == "" {
				promptAnchor = fmt.Sprintf("t:%.9f", store.Number(e["ts"], 0))
			}
		}
	}
	return stopAnchor, promptAnchor, almaTurn
}

// Alma's bash tool also sets ALMA_THREAD_ID. Only ACP agents get a turn
// file, whose messageId is the storage ID "<threadId>--<UI message id>".
// Alma clears messageId when the ACP request settles, but keeps threadId.
func almaACPMessage(host store.Record) (thread, message string) {
	thread = os.Getenv("ALMA_THREAD_ID")
	path := os.Getenv("ALMA_TURN_FILE")
	if thread == "" || path == "" || !filepath.IsAbs(path) {
		return "", ""
	}
	switch host["host"] {
	case "herdr", "lody", "paseo", "t3code":
		return "", ""
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return "", ""
	}
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	state, err := store.ReadObject(io.LimitReader(f, 4096), false)
	if err != nil || state["threadId"] != thread {
		return "", ""
	}
	if _, ok := state["messageId"]; !ok {
		return thread, ""
	}
	message = store.Str(state["messageId"])
	if !strings.HasPrefix(message, thread+"--") || len(message) == len(thread)+2 {
		return "", ""
	}
	return thread, message
}

func duplicateAlmaTurn(a store.App, message string) bool {
	return duplicate(a, "alma", message, "acp", "", "")
}

func duplicate(a store.App, source, sid, event, scope, content string) bool {
	key := store.SHA1Hex(NormalizeSource(source) + "|" + sid + "|" + event + "|" + scope + "|" + store.SHA1Hex(content))
	path := a.Path(filepath.Join("dedupe", key))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		f.Close()
		return false
	}
	if !errors.Is(err, os.ErrExist) {
		return false
	}
	f, err = os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return false
	}
	defer f.Close()
	if platform.Flock(f, platform.LockExclusive) != nil {
		return false
	}
	info, err := f.Stat()
	now := time.Now()
	if err != nil {
		return false
	}
	if now.Sub(info.ModTime()) < 20*time.Second {
		return true
	}
	_ = os.Chtimes(path, now, now)
	return false
}

func BlockText(blocks []any, skipToolResult bool) string {
	var lines []string
	for _, value := range blocks {
		block := store.Object(value)
		if block["type"] == "tool_result" && skipToolResult {
			return ""
		}
		if block["type"] == "text" {
			lines = append(lines, store.Str(block["text"]))
		}
	}
	return strings.Join(lines, "\n")
}

type TranscriptPrompt struct {
	UUID string
	Text string
}

func TranscriptEntries(path, source string) (entries []TranscriptPrompt, assistant string, err error) {
	if path == "" || !slices.Contains([]string{"agy", "claude"}, source) {
		return nil, "", nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	rows, err := store.ReadRecords(f, 600_000)
	if err != nil {
		return nil, "", err
	}
	for _, row := range rows {
		if source == "agy" {
			text := store.Str(row["content"])
			if store.Trim(text) == "" {
				continue
			}
			if row["type"] == "USER_INPUT" {
				entries = append(entries, TranscriptPrompt{Text: text})
			} else if row["source"] == "MODEL" && row["type"] == "PLANNER_RESPONSE" {
				assistant = text
			}
			continue
		}
		if store.Truthy(row["isSidechain"]) || store.Truthy(row["isMeta"]) {
			continue
		}
		content := store.Object(row["message"])["content"]
		switch row["type"] {
		case "user":
			text, ok := content.(string)
			if !ok {
				text = BlockText(store.List(content), true)
			}
			if store.Trim(text) != "" {
				entries = append(entries, TranscriptPrompt{UUID: store.Str(row["uuid"]), Text: text})
			}
		case "assistant":
			if text := BlockText(store.List(content), false); store.Trim(text) != "" {
				assistant = text
			}
		}
	}
	return entries, assistant, nil
}

func transcriptHistory(path, source string) (prompts []string, assistant string, err error) {
	entries, assistant, err := TranscriptEntries(path, source)
	if err != nil || len(entries) == 0 {
		return nil, assistant, err
	}
	prompts = make([]string, len(entries))
	for i, e := range entries {
		prompts[i] = e.Text
	}
	return prompts, assistant, nil
}

func Hook(a store.App, source, requestedEvent string, input *os.File, output io.Writer) {
	if source == "agy" {
		defer fmt.Fprintln(output, "{}")
	}
	if err := handleHook(a, source, requestedEvent, input); err != nil {
		a.LogError("hook", err)
	}
}

func handleHook(a store.App, source, requestedEvent string, input *os.File) error {
	if a.Paused() || platform.IsTerminal(input) || store.Env("SHIM") != "" || os.Getenv("LODY_TITLE_AGENT") != "" {
		return nil
	}
	// Check orchestration before ensureDirs/lodySync/readObject so Confer seats make no
	// filesystem writes or launcher syncs. Skipping stdin matches paused()/LODY_TITLE_AGENT
	// above (callers writing >64 KB without ignoring SIGPIPE may observe EPIPE).
	source, host := store.HostInfo(source)
	if store.IsOrchestrated(host) {
		return nil
	}
	// hostInfo has already rewritten claude to grok/devin/codex for compat harnesses, so their own
	// policy applies. Respect makes no writes; draining stdin keeps large payloads from hitting EPIPE.
	cfg, _ := a.LoadConfig()
	policy, _ := store.ResolveNativePolicy(cfg, store.EntryHook, source, host)
	if policy == store.NativeRespect {
		_, _ = io.Copy(io.Discard, input)
		return nil
	}
	almaThread, almaMessage := almaACPMessage(host)
	if err := a.EnsureDirs(); err != nil {
		return err
	}
	if install.LodyEnabled(a.Config()) {
		_, err := install.SyncLody(a, "", nil)
		a.LogError("hook.lody_sync", err)
	}
	payload, err := store.ReadObject(input, true)
	if err != nil || payload == nil {
		return err
	}
	event := normEvent(store.StringOr(store.Pick(payload, "hook_event_name", "hookEventName"), requestedEvent))
	if !slices.Contains([]string{"prompt", "stop"}, event) {
		return nil
	}
	saveSample(a, source, event, payload)
	sid := store.StringOr(store.Pick(payload, "session_id", "sessionId", "conversationId", "thread_id"),
		store.StringOr(os.Getenv("GROK_SESSION_ID"), store.StringOr(os.Getenv("CLAUDE_CODE_SESSION_ID"), "unknown")))
	cwd := store.Pick(payload, "cwd", "workspaceRoot")
	if wp := store.List(payload["workspacePaths"]); !store.Truthy(cwd) && len(wp) > 0 {
		cwd = wp[0]
	}
	if !store.Truthy(cwd) {
		cwd, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	now := store.Timestamp(time.Now())
	turn := store.Record{"source": source, "sid": sid, "cwd": cwd, "host": host, "ts": now}
	eventID := payloadEventID(payload)
	var boundariesLoaded bool
	var stopAnchor, promptAnchor, promptAlmaTurn string
	loadBoundaries := func() {
		if !boundariesLoaded {
			stopAnchor, promptAnchor, promptAlmaTurn = latestHookBoundaries(a, source, sid)
			boundariesLoaded = true
		}
	}
	if almaThread != "" && almaMessage == "" && event == "stop" {
		loadBoundaries()
		if strings.HasPrefix(promptAlmaTurn, almaThread+"--") {
			almaMessage = promptAlmaTurn
		}
	}
	if almaMessage != "" {
		host["alma_turn"] = almaMessage
	}
	promptDuplicate := func(text string) bool {
		if eventID != "" {
			return duplicate(a, source, sid, "prompt", "id:"+eventID, "")
		}
		loadBoundaries()
		return duplicate(a, source, sid, "prompt", "b:"+stopAnchor, text)
	}

	if event == "prompt" {
		prompt := store.Str(store.Pick(payload, "prompt", "user_prompt", "userPrompt"))
		if store.Trim(prompt) == "" || promptDuplicate(prompt) {
			return nil
		}
		turn["prompt"] = prompt
		_, err := TurnStarted(a, turn)
		return err
	}

	prompts, fallback, err := transcriptHistory(store.Str(store.Pick(payload, "transcript_path", "transcriptPath")), source)
	if err != nil {
		a.LogError("transcript", err)
	}
	assistant := store.StringOr(store.Str(store.Pick(payload, "last_assistant_message", "lastAssistantMessage", "prompt_response")), fallback)
	reason := store.Pick(payload, "reason", "terminationReason")
	late := store.Str(payload["lastUserInput"])
	if strings.EqualFold(store.Str(reason), "shutdown") && store.Trim(assistant) == "" {
		if store.Trim(late) != "" && !promptDuplicate(late) {
			turn["prompt"] = late
			_, err := TurnStarted(a, turn)
			return err
		}
		return nil
	}
	isContinuation := store.Truthy(store.Pick(payload, "stop_hook_active", "stopHookActive", "continuationActive"))
	stopEvent := "stop"
	if isContinuation {
		stopEvent = "stop_cont"
	}
	var stopDup bool
	if eventID != "" {
		stopDup = duplicate(a, source, sid, stopEvent, "id:"+eventID, "")
	} else {
		loadBoundaries()
		stopDup = duplicate(a, source, sid, stopEvent, "b:"+promptAnchor, assistant)
	}
	if stopDup {
		return nil
	}
	if isContinuation {
		stop := turnBase(turn)
		stop["kind"], stop["ts"], stop["stop_id"] = "stop", now, stopID(source, sid, now)
		stop["skip"], stop["reason"] = "continuation", reason
		stop["assistant"], stop["assistant_len"] = Clip(assistant, 400, 2200), utf8.RuneCountInString(assistant)
		return a.Append(stop)
	}
	outcome := "completed"
	if value, ok := reason.(string); ok && value != "end_turn" && value != "NO_TOOL_CALL" {
		outcome = "failed"
		if cancelReason.MatchString(value) {
			outcome = "cancelled"
		}
	}
	if late != "" && !promptDuplicate(late) {
		turn["prompt"] = late
	}
	turn["assistant"], turn["reason"], turn["outcome"] = assistant, reason, outcome
	stop, err := RecordTurnEnd(a, turn, a.Config())
	if err != nil || store.Truthy(stop["skip"]) {
		return err
	}
	return startWorker(a, Job{Stop: stop, Transcript: prompts, Shadow: policy == store.NativeShadow})
}

// Job is a detached worker's input. Shadow is frozen when the Job is enqueued.
type Job struct {
	Stop       store.Record   `json:"stop"`
	Transcript []string       `json:"transcript_prompts,omitempty"`
	History    []store.Record `json:"history,omitempty"`
	Shadow     bool           `json:"shadow,omitempty"`
}

func startWorker(a store.App, j Job) error {
	prompts := j.Transcript[max(0, len(j.Transcript)-4):]
	j.Transcript = make([]string, len(prompts))
	for i, prompt := range prompts {
		j.Transcript[i] = Clip(prompt, 500, 300)
	}
	if len(j.History) > 0 {
		history := j.History[max(0, len(j.History)-8):]
		j.History = make([]store.Record, len(history))
		for i, message := range history {
			message = store.CopyRecord(message)
			if content, ok := message["content"].(string); ok {
				message["content"] = Clip(content, 400, 2200)
			}
			j.History[i] = message
		}
	}
	path := a.Path(filepath.Join("jobs", store.Str(j.Stop["stop_id"])+".json"))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = store.WriteJSON(f, j)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = spawnWorkerFn(a, path)
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// spawnWorkerFn is a test seam over app.spawnWorker (a test binary must not spawn itself).
var spawnWorkerFn = spawnWorker

func spawnWorker(a store.App, path string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := a.OpenWorkerLog()
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(self, "worker", path)
	cmd.Dir, cmd.Stdout, cmd.Stderr = a.Data, log, log
	cmd.Env = append(os.Environ(), "NEXT_PROMPT_HOME="+a.Data)
	platform.DetachProcess(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func Worker(a store.App, path string) {
	if err := RunJob(a, path); err != nil {
		a.LogError("worker", err)
	}
	cleanupWorkerFiles(a, "dedupe", "jobs")
}

func cleanupWorkerFiles(a store.App, dirs ...string) {
	cutoff := time.Now().Add(-time.Hour)
	for _, dir := range dirs {
		files, _ := os.ReadDir(a.Path(dir))
		for _, file := range files {
			if dir == "jobs" && !strings.HasSuffix(file.Name(), ".json") {
				continue
			}
			if info, err := file.Info(); err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
				_ = os.Remove(a.Path(filepath.Join(dir, file.Name())))
			}
		}
	}
}

func RunJob(a store.App, path string) error {
	return runJob(a, path, 1500*time.Millisecond)
}

func runJob(a store.App, path string, almaGrace time.Duration) error {
	absolute, err := filepath.Abs(path)
	if err != nil || filepath.Dir(absolute) != a.Path("jobs") || filepath.Ext(absolute) != ".json" {
		return fmt.Errorf("worker job must be a .json file in the jobs directory")
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("worker job must be a regular file")
	}
	defer os.Remove(absolute)
	if a.Paused() {
		return nil
	}
	data, err := os.ReadFile(absolute)
	if err != nil {
		return err
	}
	var j Job
	if err := json.Unmarshal(data, &j); err != nil {
		return err
	}
	if store.Str(j.Stop["stop_id"]) == "" || store.Str(j.Stop["sid"]) == "" {
		return errors.New("invalid worker stop")
	}
	// ACP can wait for the stop hook before Alma fires didReceive. Give
	// the plugin first choice here, never on the synchronous hook path.
	host := store.Object(j.Stop["host"])
	if message := store.Str(host["alma_turn"]); message != "" && host["adapter"] != true {
		time.Sleep(almaGrace)
		if a.Paused() || duplicateAlmaTurn(a, message) {
			return nil
		}
	}
	mode := DeliveryHook
	if j.Shadow {
		mode = DeliveryShadow
	}
	err = Suggest(a, context.Background(), j.Stop, a.Config(), j.Transcript, j.History, mode, nil, a.Paused)
	if errors.Is(err, store.ErrPolicySuppressed) {
		return nil
	}
	return err
}
