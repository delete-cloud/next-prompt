package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	hostEnvValues = strings.Fields("LODY_SESSION_ID LODY_PARENT_SESSION_ID LODY_WORKSPACE_SESSION_ID PASEO_TERMINAL_ID CLAUDE_CODE_ENTRYPOINT CLAUDE_CODE_CHILD_SESSION CLAUDE_CODE_SESSION_ATTENDED GROK_SESSION_ID TERM_PROGRAM")
	hostEnvNames  = strings.Fields("T3 CONFER DEVIN CODEX AGY ANTIGRAVITY PASEO LODY")
	harnessBins   = strings.Fields("claude codex devin grok agy gemini")
	hosts         = [][2]string{
		{"confer", "confer"},
		{"t3code", "t3 code"}, {"lody", "lody"}, {"paseo", "paseo"},
		{"vscode", "code helper"}, {"vscode", "visual studio code"}, {"antigravity", "antigravity.app"},
		{"ghostty", "ghostty"}, {"warp", "warp"}, {"tmux", "tmux"}, {"terminal", "terminal.app"}, {"iterm", "iterm"},
	}
	processAncestry = ancestry
	cancelReason    = regexp.MustCompile(`(?i)cancel|abort|interrupt`)
	notEventName    = regexp.MustCompile(`[^a-z]`)
)

func ancestry() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil
	}
	type process struct {
		parent int
		name   string
	}
	procs := make(map[int]process)
	for _, raw := range strings.Split(string(output), "\n") {
		fields := strings.Fields(raw)
		if len(fields) < 3 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		ppid, ppidErr := strconv.Atoi(fields[1])
		if pidErr != nil || ppidErr != nil {
			continue
		}
		name := trim(strings.TrimPrefix(trim(strings.TrimPrefix(trim(raw), fields[0])), fields[1]))
		procs[pid] = process{ppid, name}
	}
	chain := []string{}
	for pid := os.Getppid(); pid > 1 && len(chain) < 12; {
		proc, ok := procs[pid]
		if !ok {
			break
		}
		chain = append(chain, proc.name)
		pid = proc.parent
	}
	return chain
}

func hostFromChain(chain []string) string {
	for _, entry := range hosts {
		for _, path := range chain {
			if strings.Contains(strings.ToLower(path), entry[1]) {
				return entry[0]
			}
		}
	}
	return ""
}

// isOrchestrated reports whether host belongs to a non-interactive peer orchestrator (Confer).
// Live hostInfo scans up to 12 ancestry levels on Unix via /bin/ps before truncating stored
// chain to 8 entries / 40-char basenames; on Windows ancestry() is unavailable and orchestrated
// runs use NEXT_PROMPT_DISABLE=1.
func isOrchestrated(host record) bool {
	if host == nil {
		return false
	}
	if strings.EqualFold(str(host["host"]), "confer") {
		return true
	}
	switch chain := host["chain"].(type) {
	case []string:
		for _, entry := range chain {
			if strings.Contains(strings.ToLower(entry), "confer") {
				return true
			}
		}
	case []any:
		for _, entry := range chain {
			if strings.Contains(strings.ToLower(str(entry)), "confer") {
				return true
			}
		}
	}
	return false
}

func hostInfo(source string) (string, record) {
	chain := processAncestry()
	host := hostFromChain(chain)
	var harness string
	for _, path := range chain {
		path = strings.ToLower(path)
		base := filepath.Base(path)
		for _, name := range harnessBins {
			if base == name || strings.HasPrefix(base, name+"-") ||
				strings.Contains(path, "/"+name+"/") || strings.Contains(path, "/"+name+"-code/") {
				harness = name
				break
			}
		}
		if harness != "" {
			break
		}
	}
	values := make(map[string]string)
	for _, name := range hostEnvValues {
		if value := os.Getenv(name); value != "" {
			values[name] = value
		}
	}
	names := []string{}
	for _, item := range os.Environ() {
		name, _, _ := strings.Cut(item, "=")
		if values[name] == "" && hasPrefix(name, hostEnvNames...) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	chain = chain[:min(8, len(chain))]
	for i, path := range chain {
		chain[i] = runePrefix(filepath.Base(path), 40)
	}
	if os.Getenv("GROK_SESSION_ID") != "" || os.Getenv("GROK_HOOK_EVENT") != "" {
		source = "grok"
	} else if source == "claude" && includes([]string{"devin", "grok", "codex"}, harness) {
		source = harness
	}
	return source, record{"host": optional(host), "harness_bin": optional(harness), "chain": chain,
		"env": values, "env_names": names[:min(40, len(names))]}
}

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
			return fmt.Sprintf("%s…[%d]", runePrefix(x, 300), n)
		}
	case map[string]any:
		rec := make(record, len(x))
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

func (a app) saveSample(source, event string, payload record) {
	if filepath.Base(source) != source {
		return
	}
	dir := a.path("samples")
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

func (a app) duplicate(sid, event, content string) bool {
	key := sha1Hex(sid + "|" + event + "|" + sha1Hex(content))
	path := a.path(filepath.Join("dedupe", key))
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
	if flock(f, lockExclusive) != nil {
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

func blockText(blocks []any, skipToolResult bool) string {
	var lines []string
	for _, value := range blocks {
		block := object(value)
		if block["type"] == "tool_result" && skipToolResult {
			return ""
		}
		if block["type"] == "text" {
			lines = append(lines, str(block["text"]))
		}
	}
	return strings.Join(lines, "\n")
}

func transcriptHistory(path, source string) (prompts []string, assistant string, err error) {
	if path == "" || !includes([]string{"agy", "claude"}, source) {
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
	rows, err := readRecords(f, 600_000)
	if err != nil {
		return nil, "", err
	}
	for _, row := range rows {
		if source == "agy" {
			text := str(row["content"])
			if trim(text) == "" {
				continue
			}
			if row["type"] == "USER_INPUT" {
				prompts = append(prompts, text)
			} else if row["source"] == "MODEL" && row["type"] == "PLANNER_RESPONSE" {
				assistant = text
			}
			continue
		}
		if truthy(row["isSidechain"]) || truthy(row["isMeta"]) {
			continue
		}
		content := object(row["message"])["content"]
		switch row["type"] {
		case "user":
			text, ok := content.(string)
			if !ok {
				text = blockText(list(content), true)
			}
			if trim(text) != "" {
				prompts = append(prompts, text)
			}
		case "assistant":
			if text := blockText(list(content), false); trim(text) != "" {
				assistant = text
			}
		}
	}
	return prompts, assistant, nil
}

func stripUTF8BOM(data []byte) []byte {
	return bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
}

func readObject(input io.Reader, hookPayload bool) (record, error) {
	data, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	data = stripUTF8BOM(data)
	if len(data) == 0 || hookPayload && trim(string(data)) == "" {
		return record{}, nil
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	rec := object(value)
	if rec == nil && !hookPayload {
		return nil, errors.New("expected a JSON object")
	}
	return rec, nil
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
}

func (a app) hook(source, requestedEvent string, input *os.File, output io.Writer) {
	if source == "agy" {
		defer fmt.Fprintln(output, "{}")
	}
	if err := a.handleHook(source, requestedEvent, input); err != nil {
		a.logError("hook", err)
	}
}

func (a app) handleHook(source, requestedEvent string, input *os.File) error {
	if a.paused() || isTerminal(input) || env("SHIM") != "" || os.Getenv("LODY_TITLE_AGENT") != "" {
		return nil
	}
	// Check orchestration before ensureDirs/lodySync/readObject so Confer seats make no
	// filesystem writes or launcher syncs. Skipping stdin matches paused()/LODY_TITLE_AGENT
	// above (callers writing >64 KB without ignoring SIGPIPE may observe EPIPE).
	source, host := hostInfo(source)
	if isOrchestrated(host) {
		return nil
	}
	// hostInfo has already rewritten claude to grok/devin/codex for compat harnesses, so their own
	// policy applies. Respect makes no writes; draining stdin keeps large payloads from hitting EPIPE.
	cfg, _ := a.loadConfigSilent()
	policy, _ := resolveNativePolicy(cfg, entryHook, source, host)
	if policy == nativeRespect {
		_, _ = io.Copy(io.Discard, input)
		return nil
	}
	if err := a.ensureDirs(); err != nil {
		return err
	}
	if lodyEnabled(a.config()) {
		_, err := a.lodySync("", nil)
		a.logError("hook.lody_sync", err)
	}
	payload, err := readObject(input, true)
	if err != nil || payload == nil {
		return err
	}
	event := normEvent(stringOr(pick(payload, "hook_event_name", "hookEventName"), requestedEvent))
	if !includes([]string{"prompt", "stop"}, event) {
		return nil
	}
	a.saveSample(source, event, payload)
	sid := stringOr(pick(payload, "session_id", "sessionId", "conversationId", "thread_id"),
		stringOr(os.Getenv("GROK_SESSION_ID"), stringOr(os.Getenv("CLAUDE_CODE_SESSION_ID"), "unknown")))
	cwd := pick(payload, "cwd", "workspaceRoot")
	if wp := list(payload["workspacePaths"]); !truthy(cwd) && len(wp) > 0 {
		cwd = wp[0]
	}
	if !truthy(cwd) {
		cwd, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	now := timestamp(time.Now())
	turn := record{"source": source, "sid": sid, "cwd": cwd, "host": host, "ts": now}

	if event == "prompt" {
		prompt := str(pick(payload, "prompt", "user_prompt", "userPrompt"))
		if trim(prompt) == "" || a.duplicate(sid, "prompt", prompt) {
			return nil
		}
		turn["prompt"] = prompt
		_, err := a.turnStarted(turn)
		return err
	}

	prompts, fallback, err := transcriptHistory(str(pick(payload, "transcript_path", "transcriptPath")), source)
	if err != nil {
		a.logError("transcript", err)
	}
	assistant := stringOr(str(pick(payload, "last_assistant_message", "lastAssistantMessage", "prompt_response")), fallback)
	reason := pick(payload, "reason", "terminationReason")
	late := str(payload["lastUserInput"])
	if strings.EqualFold(str(reason), "shutdown") && trim(assistant) == "" {
		if trim(late) != "" && !a.duplicate(sid, "prompt", late) {
			turn["prompt"] = late
			_, err := a.turnStarted(turn)
			return err
		}
		return nil
	}
	if a.duplicate(sid, "stop", assistant+stringOr(pick(payload, "promptId", "turn_id", "executionNum"), "")) {
		return nil
	}
	if truthy(pick(payload, "stop_hook_active", "stopHookActive", "continuationActive")) {
		stop := turnBase(turn)
		stop["kind"], stop["ts"], stop["stop_id"] = "stop", now, stopID(source, sid, now)
		stop["skip"], stop["reason"] = "continuation", reason
		stop["assistant"], stop["assistant_len"] = clip(assistant, 400, 2200), utf8.RuneCountInString(assistant)
		return a.append(stop)
	}
	outcome := "completed"
	if value, ok := reason.(string); ok && value != "end_turn" && value != "NO_TOOL_CALL" {
		outcome = "failed"
		if cancelReason.MatchString(value) {
			outcome = "cancelled"
		}
	}
	if late != "" && !a.duplicate(sid, "prompt", late) {
		turn["prompt"] = late
	}
	turn["assistant"], turn["reason"], turn["outcome"] = assistant, reason, outcome
	stop, err := a.recordTurnEnd(turn, a.config())
	if err != nil || truthy(stop["skip"]) {
		return err
	}
	return a.startWorker(job{Stop: stop, Transcript: prompts, Shadow: policy == nativeShadow})
}

// job is a detached worker's input. Shadow is frozen when the job is enqueued.
type job struct {
	Stop       record   `json:"stop"`
	Transcript []string `json:"transcript_prompts,omitempty"`
	History    []record `json:"history,omitempty"`
	Shadow     bool     `json:"shadow,omitempty"`
}

func (a app) startWorker(j job) error {
	prompts := j.Transcript[max(0, len(j.Transcript)-4):]
	j.Transcript = make([]string, len(prompts))
	for i, prompt := range prompts {
		j.Transcript[i] = clip(prompt, 500, 300)
	}
	if len(j.History) > 0 {
		history := j.History[max(0, len(j.History)-8):]
		j.History = make([]record, len(history))
		for i, message := range history {
			message = copyRecord(message)
			if content, ok := message["content"].(string); ok {
				message["content"] = clip(content, 400, 2200)
			}
			j.History[i] = message
		}
	}
	path := a.path(filepath.Join("jobs", str(j.Stop["stop_id"])+".json"))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = writeJSON(f, j)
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
var spawnWorkerFn = app.spawnWorker

func (a app) spawnWorker(path string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(a.path("worker.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(self, "worker", path)
	cmd.Dir, cmd.Stdout, cmd.Stderr = a.data, log, log
	cmd.Env = append(os.Environ(), "NEXT_PROMPT_HOME="+a.data)
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func (a app) worker(path string) {
	if err := a.runJob(path); err != nil {
		a.logError("worker", err)
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, dir := range []string{"dedupe", "jobs"} {
		files, _ := os.ReadDir(a.path(dir))
		for _, file := range files {
			if dir == "jobs" && !strings.HasSuffix(file.Name(), ".json") {
				continue
			}
			if info, err := file.Info(); err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
				_ = os.Remove(a.path(filepath.Join(dir, file.Name())))
			}
		}
	}
}

func (a app) runJob(path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil || filepath.Dir(absolute) != a.path("jobs") || filepath.Ext(absolute) != ".json" {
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
	data, err := os.ReadFile(absolute)
	if err != nil {
		return err
	}
	var j job
	if err := json.Unmarshal(data, &j); err != nil {
		return err
	}
	if str(j.Stop["stop_id"]) == "" || str(j.Stop["sid"]) == "" {
		return errors.New("invalid worker stop")
	}
	mode := deliveryHook
	if j.Shadow {
		mode = deliveryShadow
	}
	return a.suggest(context.Background(), j.Stop, a.config(), j.Transcript, j.History, mode, nil, nil)
}
