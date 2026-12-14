package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	hideChildWindow(sync)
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
	hideChildWindow(show)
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
		if ts <= *before {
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
			return provider, msgs[max(0, len(msgs)-maxRecallMessages):]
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
	hideChildWindow(cmd)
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
	id        string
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
			var id string
			if ts := number(e["ts"], 0); ts > 0 {
				id = fmt.Sprintf("p:%.9f", ts)
			}
			turns = append(turns, contextTurn{id: id, prompt: lastPrompt})
		case "stop":
			skip := str(e["skip"])
			if len(turns) > 0 && str(e["stop_id"]) != str(stop["stop_id"]) && !isEmptyShutdownStop(e) && (skip == "" || skip == "continuation") {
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
			var id string
			if msgID := str(m["id"]); msgID != "" {
				id = "r:" + msgID
			} else if ts := number(m["timestamp"], 0); ts > 0 {
				if ts > 1e11 {
					ts /= 1000
				}
				id = fmt.Sprintf("r:%.6f", ts)
			}
			turns = append(turns, contextTurn{id: id, prompt: cleanPrompt(clip(text, 3000, 1000))})
		case "assistant":
			if len(turns) > 0 {
				turns[len(turns)-1].assistant = clip(text, 400, 2200)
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

const (
	// Turn history in CacheBlocks grows append-only from a pinned start turn up to
	// contextMaxTurns, then rebases to the last contextMinTurns turns to start a fresh
	// multi-turn KV-cache runway. Rebase also triggers after contextColdResetTTL of
	// same-session inactivity, when the upstream KV cache is cold anyway.
	contextMaxTurns     = 16
	contextMinTurns     = 4
	contextColdResetTTL = 45 * time.Minute
	// maxRecallMessages caps memory/CPU for very long recall sessions while staying far above
	// contextMaxTurns so head-drop immunity preserves prefix stability.
	maxRecallMessages = 64
)

func styleSamples(events []record, seed []string) []string {
	return styleSamplesWithIgnored(events, seed, ignoredSessions(events))
}

func isCleanStyleSample(p string) bool {
	if p == "" || strings.ContainsAny(p, "\r\n") || strings.Contains(p, "Caveat:") ||
		strings.ContainsAny(p[:1], "[<{") {
		return false
	}
	return !isEmptyWait(p) && !evaluative.MatchString(normalizeApostrophes(p)) && !isSelfAction(p)
}

func collectStyleSamples(events []record, seed []string, ignored map[string]bool, beforeTs float64, inclusive bool) []string {
	var samples []string
	seen := make(map[string]bool)
	add := func(prompt string) {
		if len(samples) < 25 && !seen[prompt] && isCleanStyleSample(prompt) {
			seen[prompt] = true
			samples = append(samples, prompt)
		}
	}
	for i := len(events) - 1; i >= 0 && len(samples) < 25; i-- {
		e := events[i]
		if beforeTs > 0 {
			ts := number(e["ts"], 0)
			if inclusive && ts > beforeTs || !inclusive && ts >= beforeTs {
				continue
			}
		}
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

func styleSamplesWithIgnored(events []record, seed []string, ignored map[string]bool) []string {
	return collectStyleSamples(events, seed, ignored, 0, false)
}

func localDayStart(ts float64) float64 {
	t := time.Unix(int64(ts), 0).In(time.Local)
	start := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
	return float64(start.Unix())
}

// stableStyleSamples freezes style_samples at the current local day's midnight whenever at least
// 5 pre-day samples exist across the loaded events tail and style_seed.json; on brand-new installs
// (or if the 4 MB tail contains fewer than 5 pre-day samples and no seed) it falls back to live
// samples bounded to <= stopTS so overlapping future turns cannot leak into earlier predictions.
func stableStyleSamples(events []record, seed []string, ignored map[string]bool, anchorTs float64) []string {
	return stableStyleSamplesAt(events, seed, ignored, anchorTs, 0)
}

func stableStyleSamplesAt(events []record, seed []string, ignored map[string]bool, anchorTs, stopTS float64) []string {
	if anchorTs > 0 {
		dayStart := localDayStart(anchorTs)
		if dayStart > 0 {
			if frozen := collectStyleSamples(events, seed, ignored, dayStart, false); len(frozen) >= 5 {
				return frozen
			}
		}
	}
	return collectStyleSamples(events, seed, ignored, stopTS, true)
}

type prefixPin struct {
	Anchor   string
	TS       float64
	StyleDay float64
}

func formatTurnBlock(t contextTurn) string {
	var lines []string
	if t.prompt != "" {
		lines = append(lines, "USER: "+clip(t.prompt, 300, 200))
	}
	if trim(t.assistant) != "" {
		lines = append(lines, "AGENT: "+clip(t.assistant, 200, 1000))
	}
	if len(lines) == 0 {
		return ""
	}
	return "<turn>\n" + strings.Join(lines, "\n") + "\n</turn>"
}

type renderedTurn struct {
	id    string
	block string
}

func turnBlockAnchor(block string) string {
	return sha1Hex(block)[:16]
}

func renderedTurnAnchor(t renderedTurn) string {
	if t.id == "" {
		return turnBlockAnchor(t.block)
	}
	return sha1Hex(t.id + "\x00" + t.block)[:16]
}

func latestPrefixPin(stop record, events []record) prefixPin {
	sid := str(stop["sid"])
	if sid == "" || sid == "unknown" {
		return prefixPin{}
	}
	stopID := str(stop["stop_id"])
	stopTS := number(stop["ts"], 0)
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e["kind"] != "prediction" || str(e["sid"]) != sid {
			continue
		}
		if stopID != "" && str(e["stop_id"]) == stopID {
			continue
		}
		ts := number(e["ts"], 0)
		if stopTS > 0 && ts > stopTS {
			continue
		}
		anchor := str(e["prefix_anchor"])
		if anchor == "" {
			continue
		}
		filter := str(e["filter"])
		if isNonModelFilter(filter) || filter == "api_error" {
			continue
		}
		return prefixPin{Anchor: anchor, TS: ts, StyleDay: number(e["prefix_style_day"], 0)}
	}
	return prefixPin{}
}

// selectTurnWindow returns a bounded slice of rendered <turn> blocks, the anchor hash of its
// first block, and whether an existing warm pin was preserved. When a warm prior prediction
// pinned an anchor still within the last contextMaxTurns blocks, the window stays rooted at that
// exact block — giving append-only growth for up to contextMaxTurns turns with zero rebases and
// full immunity to 4 MB eventTail head drops. On cold start (no pin), idle reset past
// contextColdResetTTL, or once the pinned block ages past contextMaxTurns, the window starts at
// the last contextMinTurns blocks to minimize cold prefill and open a fresh multi-turn runway.
func selectTurnWindow(blocks []string, pin prefixPin, nowTS float64) ([]string, string, bool) {
	turns := make([]renderedTurn, len(blocks))
	for i, b := range blocks {
		turns[i] = renderedTurn{block: b}
	}
	return selectRenderedTurnWindow(turns, pin, nowTS)
}

func selectRenderedTurnWindow(turns []renderedTurn, pin prefixPin, nowTS float64) ([]string, string, bool) {
	n := len(turns)
	if n == 0 {
		return nil, "", false
	}
	blocks := func(from int) []string {
		out := make([]string, n-from)
		for i := from; i < n; i++ {
			out[i-from] = turns[i].block
		}
		return out
	}
	if pin.Anchor != "" {
		cold := nowTS > 0 && pin.TS > 0 && nowTS-pin.TS > contextColdResetTTL.Seconds()
		if !cold {
			lo := max(0, n-contextMaxTurns)
			// A prior warm pin always originated from an earlier turn, never the newly appended
			// current turn at n-1. Stable turn IDs further prevent identical earlier turns from
			// aliasing an aged-out pin.
			limit := n - 1
			if n == 1 {
				limit = 1
			}
			for i := lo; i < limit; i++ {
				if renderedTurnAnchor(turns[i]) == pin.Anchor {
					return blocks(i), pin.Anchor, true
				}
			}
		}
	}
	start := max(0, n-contextMinTurns)
	return blocks(start), renderedTurnAnchor(turns[start]), false
}

// contextParts splits the user message into cache-stable blocks (frozen style_samples +
// append-only unified <turn> blocks including the current turn) and a dynamic suffix
// (git_status + reply cue). PrefixAnchor and StyleDay record the pinned start turn and frozen
// style-sample day so consecutive warm turns keep the entire prefix byte-identical (including
// across local midnight).
type contextParts struct {
	CacheBlocks  []string
	CachePrefix  string
	Dynamic      string
	PrefixAnchor string
	StyleDay     float64
}

func (c contextParts) Combined() string {
	switch {
	case c.CachePrefix == "":
		return c.Dynamic
	case c.Dynamic == "":
		return c.CachePrefix
	default:
		return c.CachePrefix + "\n\n" + c.Dynamic
	}
}

func buildContext(stop record, transcript []string, events, messages []record, seed []string, git string) string {
	return buildContextPartsWithIgnored(stop, transcript, events, messages, seed, git, ignoredSessions(events)).Combined()
}

func buildContextPartsWithIgnored(stop record, transcript []string, events, messages []record, seed []string, git string, ignored map[string]bool) contextParts {
	return buildContextPartsWithPin(stop, transcript, events, messages, seed, git, ignored, nil)
}

func buildContextPartsWithPrior(stop record, prior []string, events, messages []record, seed []string, git string, ignored map[string]bool) contextParts {
	return buildContextParts(stop, prior, nil, events, messages, seed, git, ignored, nil)
}

func normTurnPrompt(s string) string {
	return strings.ReplaceAll(cleanPrompt(s), "\r\n", "\n")
}

// parseClipped splits a string produced by clip(raw, head, tail) into its retained head/tail
// runes, omitted rune count, and original rune length. When the marker is absent, it returns the
// unclipped runes.
func parseClipped(s string) (head, tail []rune, omitted, origLen int, clipped bool) {
	const prefix = "\n…[+"
	const suffix = " chars]…\n"
	idx := strings.Index(s, prefix)
	if idx >= 0 {
		rest := s[idx+len(prefix):]
		if end := strings.Index(rest, suffix); end > 0 {
			if n, err := strconv.Atoi(rest[:end]); err == nil && n > 0 {
				h := []rune(s[:idx])
				t := []rune(rest[end+len(suffix):])
				return h, t, n, len(h) + n + len(t), true
			}
		}
	}
	r := []rune(s)
	return r, r, 0, len(r), false
}

func matchesClippedPrompt(a, b string) bool {
	hA, tA, _, lenA, clippedA := parseClipped(a)
	hB, tB, _, lenB, clippedB := parseClipped(b)
	if (!clippedA && !clippedB) || lenA != lenB {
		return false
	}
	minH := min(len(hA), len(hB))
	minT := min(len(tA), len(tB))
	if minH == 0 || minT == 0 || minH > 3000 || minT > 1000 {
		return false
	}
	return string(hA[:minH]) == string(hB[:minH]) &&
		string(tA[len(tA)-minT:]) == string(tB[len(tB)-minT:])
}

// matchesClippedUnclippedCRLF matches an LF-normalized clipped copy against an LF-normalized
// unclipped prompt when the clipped copy originally contained \r\n inside its omitted middle
// (or split across a clip boundary) before CRLF->LF normalization.
func matchesClippedUnclippedCRLF(rawA, rawB, normA, normB string) bool {
	hA, tA, omA, _, clippedA := parseClipped(normA)
	hB, tB, omB, _, clippedB := parseClipped(normB)
	if clippedA == clippedB {
		return false
	}
	h, t, omitted, full, rawClipped := hA, tA, omA, hB, rawA
	if clippedB {
		h, t, omitted, full, rawClipped = hB, tB, omB, hA, rawB
	}
	if len(h) == 0 || len(t) == 0 || len(h) > 3000 || len(t) > 1000 || len(full) <= len(h)+len(t) {
		return false
	}
	if string(h) != string(full[:len(h)]) || string(t) != string(full[len(full)-len(t):]) {
		return false
	}
	mid := full[len(h) : len(full)-len(t)]
	nl := 0
	for _, r := range mid {
		if r == '\n' {
			nl++
		}
	}
	boundaryCR := 0
	if t[0] == '\n' {
		boundaryCR = 1
	}
	if strings.Contains(rawClipped, "\r\n") {
		return omitted >= len(mid) && omitted <= len(mid)+nl+boundaryCR
	}
	return (nl > 0 && omitted == len(mid)+nl) || (boundaryCR == 1 && omitted == len(mid)+nl+1)
}

func sameTurnPrompt(a, b string) bool {
	ra, rb := cleanPrompt(a), cleanPrompt(b)
	ca, cb := strings.ReplaceAll(ra, "\r\n", "\n"), strings.ReplaceAll(rb, "\r\n", "\n")
	if ca == "" || cb == "" {
		return false
	}
	if ca == cb {
		return true
	}
	// Match full/3000-1000-clipped prompts against 3000/1000 or 500/300 clipped copies using
	// exact original rune length and retained head/tail segments (including prompts > 4,020 runes),
	// plus pre-CRLF-normalization parity when \r\n occurred inside an omitted middle segment.
	return matchesClippedPrompt(ca, cb) || matchesClippedPrompt(ra, rb) ||
		matchesClippedUnclippedCRLF(ra, rb, ca, cb)
}

func transcriptIsSubslice(turns, fromTranscript []contextTurn) bool {
	if len(fromTranscript) == 0 || len(fromTranscript) > len(turns) {
		return false
	}
	for start := 0; start <= len(turns)-len(fromTranscript); start++ {
		match := true
		for i := range fromTranscript {
			if !sameTurnPrompt(fromTranscript[i].prompt, turns[start+i].prompt) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func mergeTranscriptTurns(turns []contextTurn, transcript []string) []contextTurn {
	var fromTranscript []contextTurn
	for _, raw := range transcript {
		if p := cleanPrompt(clip(raw, 3000, 1000)); p != "" {
			fromTranscript = append(fromTranscript, contextTurn{prompt: p})
		}
	}
	if len(fromTranscript) == 0 {
		return turns
	}
	if len(turns) == 0 {
		return fromTranscript
	}
	// If the entire transcript slice is already present as a contiguous subslice of local turns
	// (e.g. hook.go's sliding last-4 window on Turn 5+), keep local turns untouched so repeated
	// short prompts cannot falsely overlap with turns[0].
	if transcriptIsSubslice(turns, fromTranscript) {
		return turns
	}
	// Find the longest suffix of fromTranscript matching a prefix of turns, and prepend the
	// strictly earlier pre-session turns while preserving all local p:<ts> IDs and assistants.
	maxOverlap := min(len(fromTranscript), len(turns))
	for ov := maxOverlap; ov >= 1; ov-- {
		match := true
		for i := 0; i < ov; i++ {
			if !sameTurnPrompt(fromTranscript[len(fromTranscript)-ov+i].prompt, turns[i].prompt) {
				match = false
				break
			}
		}
		if match {
			prefixLen := len(fromTranscript) - ov
			if prefixLen == 0 {
				return turns
			}
			merged := make([]contextTurn, 0, prefixLen+len(turns))
			merged = append(merged, fromTranscript[:prefixLen]...)
			merged = append(merged, turns...)
			return merged
		}
	}
	// No overlap with turns[0]: on Turn 1 a lagged transcript may hold only prior turns before
	// turns[0] is flushed; prepend them. On Turn 2+ leave local turns untouched.
	if len(turns) == 1 {
		merged := make([]contextTurn, 0, len(fromTranscript)+1)
		merged = append(merged, fromTranscript...)
		merged = append(merged, turns...)
		return merged
	}
	return turns
}

func buildContextPartsWithPin(stop record, transcript []string, events, messages []record, seed []string, git string, ignored map[string]bool, pinOverride *prefixPin) contextParts {
	return buildContextParts(stop, nil, transcript, events, messages, seed, git, ignored, pinOverride)
}

func buildContextParts(stop record, prior, transcript []string, events, messages []record, seed []string, git string, ignored map[string]bool, pinOverride *prefixPin) contextParts {
	turns, lastPrompt := historyTurns(stop, events)
	if len(prior) > 0 {
		var fromPrior []contextTurn
		for _, raw := range prior {
			if p := clip(normTurnPrompt(raw), 3000, 1000); p != "" {
				fromPrior = append(fromPrior, contextTurn{prompt: p})
			}
		}
		if len(fromPrior) > 0 {
			merged := make([]contextTurn, 0, len(fromPrior)+len(turns))
			merged = append(merged, fromPrior...)
			merged = append(merged, turns...)
			turns = merged
		}
	} else if len(promptsFromTurns(turns)) < 2 && len(transcript) > 0 {
		turns = mergeTranscriptTurns(turns, transcript)
	}
	if len(messages) > 0 {
		if recent := providerTurns(messages, lastPrompt); len(recent) > len(turns) {
			if len(turns) > 0 && recent[len(recent)-1].id == "" {
				recent[len(recent)-1].id = turns[len(turns)-1].id
			}
			turns = recent
		}
	}

	var allTurns []contextTurn
	if len(turns) > 0 {
		allTurns = append([]contextTurn(nil), turns...)
		allTurns[len(allTurns)-1].assistant = str(stop["assistant"])
	} else if assistant := str(stop["assistant"]); trim(assistant) != "" {
		var id string
		if sid := str(stop["stop_id"]); sid != "" {
			id = "s:" + sid
		}
		allTurns = []contextTurn{{id: id, assistant: assistant}}
	}

	var rendered []renderedTurn
	for _, t := range allTurns {
		if b := formatTurnBlock(t); b != "" {
			rendered = append(rendered, renderedTurn{id: t.id, block: b})
		}
	}

	stopTS := number(stop["ts"], 0)
	var pin prefixPin
	if pinOverride != nil {
		pin = *pinOverride
	} else {
		pin = latestPrefixPin(stop, events)
	}
	selectedTurns, anchor, keptPin := selectRenderedTurnWindow(rendered, pin, stopTS)

	styleDay := float64(0)
	if stopTS > 0 {
		styleDay = localDayStart(stopTS)
	}
	if keptPin && pin.StyleDay > 0 {
		styleDay = pin.StyleDay
	}

	var cacheBlocks []string
	if samples := stableStyleSamplesAt(events, seed, ignored, styleDay, stopTS); len(samples) > 0 {
		cacheBlocks = append(cacheBlocks, "<style_samples note=\"this user's own past short messages, unrelated sessions\">\n"+
			strings.Join(samples, "\n")+"\n</style_samples>")
	}
	cacheBlocks = append(cacheBlocks, selectedTurns...)

	var dynamicParts []string
	if git != "" {
		dynamicParts = append(dynamicParts, "<git_status>\n"+git+"\n</git_status>")
	}
	dynamicParts = append(dynamicParts, "Reply with <next>…</next> only.")

	return contextParts{
		CacheBlocks:  cacheBlocks,
		CachePrefix:  strings.Join(cacheBlocks, "\n\n"),
		Dynamic:      strings.Join(dynamicParts, "\n\n"),
		PrefixAnchor: anchor,
		StyleDay:     styleDay,
	}
}
