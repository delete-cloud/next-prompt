package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

var recallSources = map[string]string{
	"claude": "claude-code",
	"codex":  "codex",
	"devin":  "devin",
	"grok":   "grok",
	"agy":    "antigravity-cli",
}

func historyOrder(cfg configuration) []string {
	var order []any
	_ = json.Unmarshal(cfg["history"], &order)
	var providers []string
	for _, name := range order {
		if name == "recall" {
			providers = append(providers, "recall")
		}
	}
	return providers
}

func (a app) recallHistory(parent context.Context, source, sid string, before *float64) ([]record, error) {
	sourceName := recallSources[source]
	if sourceName == "" {
		return nil, nil
	}
	bin, err := exec.LookPath("recall")
	if err != nil {
		bin = filepath.Join(a.home, ".local", "bin", "recall")
		if !exists(bin) {
			return nil, nil
		}
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	sync := exec.CommandContext(ctx, bin, "sync", "--session", sid, "--source", sourceName, "--format", "json")
	sync.Dir = a.home
	syncErr := sync.Run()
	deadline := ctx.Err()
	cancel()
	if deadline != nil {
		return nil, deadline
	}
	if syncErr != nil {
		if _, exited := syncErr.(*exec.ExitError); !exited {
			return nil, syncErr
		}
	}
	ctx, cancel = context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	show := exec.CommandContext(ctx, bin, "session", "show", "--source", sourceName, "--source-id", sid, "--messages", "--format", "json")
	show.Dir = a.home
	output, err := show.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if _, exited := err.(*exec.ExitError); exited {
			return nil, nil
		}
		return nil, err
	}
	var result struct{ Messages []any }
	if err := json.Unmarshal(output, &result); err != nil {
		return nil, err
	}
	if before == nil {
		return messageRecords(result.Messages, false), nil
	}
	var history []record
	for _, value := range result.Messages {
		msg := object(value)
		ts, ok := msg["timestamp"].(float64)
		if !ok || ts <= 0 {
			return nil, nil
		}
		if ts > 1e11 {
			ts /= 1000
		}
		if ts <= *before+1 {
			history = append(history, msg)
		}
	}
	return history, nil
}

func messageRecords(values []any, host bool) []record {
	var messages []record
	for _, value := range values {
		m := object(value)
		if m != nil && (!host || m["role"] == "user" || m["role"] == "assistant") {
			messages = append(messages, m)
		}
	}
	return messages
}

// recallHistoryFn is a test seam over app.recallHistory.
var recallHistoryFn = app.recallHistory

// sessionHistory reads the session's messages from the configured providers. A provider error is
// logged unless shouldAbort reports a policy change or ctx was cancelled, in which case the lookup
// stops without writing anything.
func (a app) sessionHistory(ctx context.Context, cfg configuration, source, sid string, before *float64, shouldAbort func() bool) (string, []record) {
	if sid == "" || sid == "unknown" {
		return "hook", nil
	}
	for _, provider := range historyOrder(cfg) {
		msgs, err := recallHistoryFn(a, ctx, source, sid, before)
		if err != nil {
			if shouldAbort != nil && shouldAbort() || ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return "hook", nil
			}
			a.logError("history."+provider, err)
		}
		if len(msgs) > 0 {
			return provider, msgs[max(0, len(msgs)-12):]
		}
	}
	return "hook", nil
}

func gitState(parent context.Context, cwd string) string {
	if cwd == "" {
		return ""
	}
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", cwd, "status", "--short", "--branch")
	// Git status may refresh the index. Context gathering only needs its output.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	lines := lineBreak.Split(strings.TrimSuffix(string(output), "\n"), -1)
	if len(lines) > 25 {
		return strings.Join(lines[:25], "\n") + fmt.Sprintf("\n… %d more", len(lines)-25)
	}
	return strings.Join(lines, "\n")
}

func comparablePrompt(s string) string {
	s = cases.Lower(language.Und).String(norm.NFKC.String(cleanPrompt(s)))
	return strings.Map(func(r rune) rune {
		if unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.Is(unicode.Z, r) || isSpace(r) {
			return -1
		}
		return r
	}, s)
}

type contextTurn struct {
	prompt    string
	assistant string
}

func historyTurns(stop record, events []record) (turns []contextTurn, lastPrompt string) {
	for _, e := range events {
		if str(e["sid"]) != str(stop["sid"]) || number(e["ts"], 0) > number(stop["ts"], 0) {
			continue
		}
		switch e["kind"] {
		case "prompt":
			lastPrompt = cleanPrompt(str(e["prompt"]))
			turns = append(turns, contextTurn{prompt: lastPrompt})
		case "stop":
			if len(turns) > 0 && str(e["stop_id"]) != str(stop["stop_id"]) && !isEmptyShutdownStop(e) {
				if assistant := str(e["assistant"]); trim(assistant) != "" {
					turns[len(turns)-1].assistant = assistant
				}
			}
		}
	}
	return turns, lastPrompt
}

func providerTurns(messages []record, lastPrompt string) []contextTurn {
	var turns []contextTurn
	for _, m := range messages {
		text := trim(str(m["content"]))
		if text == "" {
			continue
		}
		switch m["role"] {
		case "user":
			turns = append(turns, contextTurn{prompt: cleanPrompt(text)})
		case "assistant":
			if len(turns) > 0 {
				turns[len(turns)-1].assistant = text
			}
		}
	}
	kept := turns[:0]
	for _, t := range turns {
		if t.prompt != "" {
			kept = append(kept, t)
		}
	}
	if len(kept) > 0 && lastPrompt != "" &&
		runePrefix(comparablePrompt(kept[len(kept)-1].prompt), 60) != runePrefix(comparablePrompt(lastPrompt), 60) {
		kept = append(kept, contextTurn{prompt: lastPrompt})
	}
	return kept
}

func promptsFromTurns(turns []contextTurn) []string {
	var prompts []string
	for _, t := range turns {
		if t.prompt != "" {
			prompts = append(prompts, t.prompt)
		}
	}
	return prompts
}

func (a app) styleSeed() []string {
	var seed []string
	if data, err := os.ReadFile(a.path("style_seed.json")); err == nil {
		if json.Unmarshal(data, &seed) != nil {
			return nil
		}
	}
	return seed
}

func styleSamples(events []record, seed []string) []string {
	return styleSamplesWithIgnored(events, seed, ignoredSessions(events))
}

func styleSamplesWithIgnored(events []record, seed []string, ignored map[string]bool) []string {
	var samples []string
	seen := make(map[string]bool)
	add := func(prompt string) {
		if len(samples) < 25 && !seen[prompt] && !isEmptyWait(prompt) {
			seen[prompt] = true
			samples = append(samples, prompt)
		}
	}
	for i := len(events) - 1; i >= 0 && len(samples) < 25; i-- {
		e := events[i]
		if e["kind"] != "prompt" || ignored[str(e["sid"])] || isOrchestrated(object(e["host"])) ||
			object(object(e["host"])["env"])["CLAUDE_CODE_ENTRYPOINT"] == "sdk-cli" {
			continue
		}
		raw := str(e["prompt"])
		if promptClass(raw) == "short" {
			add(cleanPrompt(raw))
		}
	}
	for _, c := range seed {
		add(c)
	}
	return samples
}

func buildContext(stop record, transcript []string, events, messages []record, seed []string, git string) string {
	return buildContextWithIgnored(stop, transcript, events, messages, seed, git, ignoredSessions(events))
}

func buildContextWithIgnored(stop record, transcript []string, events, messages []record, seed []string, git string, ignored map[string]bool) string {
	turns, lastPrompt := historyTurns(stop, events)
	prompts := promptsFromTurns(turns)
	if len(prompts) < 2 && len(transcript) > 0 {
		turns, prompts = nil, nil
		for _, raw := range transcript {
			if p := cleanPrompt(raw); p != "" {
				prompts = append(prompts, p)
			}
		}
	}
	if len(messages) > 0 {
		if recent := providerTurns(messages, lastPrompt); len(recent) >= len(turns) {
			turns, prompts = recent, promptsFromTurns(recent)
		}
	}
	var parts []string
	wrap := func(tag, text string) {
		parts = append(parts, "<"+tag+">\n"+text+"\n</"+tag+">")
	}
	if n := len(turns); n >= 2 {
		var history []string
		for _, t := range turns[max(0, n-4) : n-1] {
			history = append(history, "USER: "+clip(t.prompt, 400, 200))
			if t.assistant != "" {
				history = append(history, "AGENT (end of reply): "+clip(t.assistant, 0, 400))
			}
		}
		wrap("earlier_turns", strings.Join(history, "\n"))
		wrap("user_message_that_started_this_turn", clip(turns[n-1].prompt, 800, 400))
	} else if n := len(prompts); n > 0 {
		var recent []string
		for _, prompt := range prompts[max(0, n-4):] {
			recent = append(recent, clip(prompt, 500, 300))
		}
		wrap("recent_user_messages", strings.Join(recent, "\n---\n"))
	}
	wrap("agent_final_reply", clip(str(stop["assistant"]), 300, 2000))
	if git != "" {
		wrap("git_status", git)
	}
	if samples := styleSamplesWithIgnored(events, seed, ignored); len(samples) > 0 {
		parts = append(parts, "<style_samples note=\"this user's own past short messages, unrelated sessions\">\n"+
			strings.Join(samples, "\n")+"\n</style_samples>")
	}
	return strings.Join(append(parts, "Reply with <next>…</next> only."), "\n\n")
}
