package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var errStaleDelivery = errors.New("stale delivery")

func sha1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func stopID(source, sid string, ts float64) string {
	return sha1Hex(fmt.Sprintf("%s|%s|%f", source, sid, ts))[:16]
}

var errorReply = regexp.MustCompile(`(?i)^` + pythonSpace + `*(⚠|❌|error\b|api error|request failed)`)

func turnBase(turn record) record {
	return record{"v": 1, "source": stringOr(turn["source"], "host"), "sid": stringOr(turn["sid"], "unknown"),
		"cwd": turn["cwd"], "host": turn["host"]}
}

func promptEvent(base record, prompt string, ts float64) record {
	e := copyRecord(base)
	e["kind"], e["ts"] = "prompt", ts
	e["prompt"], e["prompt_len"] = clip(prompt, 3000, 1000), utf8.RuneCountInString(prompt)
	return e
}

func (a app) turnStarted(turn record) (record, error) {
	base := turnBase(turn)
	ts := number(turn["ts"], timestamp(time.Now()))
	e := copyRecord(base)
	if prompt := str(turn["prompt"]); trim(prompt) != "" {
		e = promptEvent(base, prompt, ts)
	} else {
		e["kind"], e["ts"] = "start", ts
	}
	return clear(base["sid"], ""), a.append(e)
}

func (a app) recordTurnEnd(turn record, cfg configuration) (record, error) {
	base := turnBase(turn)
	now := number(turn["ts"], timestamp(time.Now()))
	outcome := stringOr(turn["outcome"], "completed")
	if !includes([]string{"completed", "cancelled", "failed"}, outcome) {
		outcome = "failed"
	}
	final := trim(str(turn["assistant"]))
	var skip any
	switch {
	case outcome != "completed":
		skip = outcome
	case errorReply.MatchString(final):
		skip = "error_reply"
	case final == "" && !(includes(historyOrder(cfg), "recall") && recallSources[str(base["source"])] != ""):
		skip = "no_assistant"
	case isInterAgentPrompt(str(turn["prompt"])):
		skip = "inter_agent"
	}
	stop := copyRecord(base)
	stop["kind"], stop["ts"], stop["skip"], stop["outcome"] = "stop", now, skip, outcome
	stop["reason"], stop["stop_id"] = turn["reason"], stopID(str(base["source"]), str(base["sid"]), now)
	stop["assistant"], stop["assistant_len"] = clip(final, 400, 2200), utf8.RuneCountInString(final)
	if prompt := str(turn["prompt"]); trim(prompt) != "" {
		late := promptEvent(base, prompt, min(number(turn["started_at"], now), now-0.001))
		late["late"] = true
		return stop, a.append(late, stop)
	}
	return stop, a.append(stop)
}

func clear(sid any, reason string) record {
	message := record{"type": "clear", "session": sid}
	if reason != "" {
		message["reason"] = reason
	}
	return message
}

type deliverMessage func(record) (bool, error)

// deliveryMode states how suggest() surfaces its result.
type deliveryMode int

const (
	// deliveryUI hands the result to deliver (adapter, ACP, and claude-shim override) and records
	// delivered: bool. It never notifies.
	deliveryUI deliveryMode = iota
	// deliveryHook is the CLI hook worker: it ignores deliver, may notify, and records notified: true.
	deliveryHook
	// deliveryShadow is an intentional shadow prediction: it ignores deliver, never notifies, omits
	// delivered and notified, and records shadow: true.
	deliveryShadow
)

// handOver passes message to deliver under deliveryUI. suppressed reports that the delivery was
// refused because the native policy changed, which is a clean abort rather than an error.
func (a app) handOver(mode deliveryMode, deliver deliverMessage, message record) (shown, stale, suppressed bool) {
	if mode != deliveryUI || deliver == nil {
		return false, false, false
	}
	shown, err := deliver(message)
	switch {
	case errors.Is(err, errStaleDelivery):
		return false, true, false
	case errors.Is(err, errPolicySuppressed):
		return false, false, true
	case err != nil:
		a.logError("deliver", err)
	}
	return shown && err == nil, false, false
}

func isNonModelFilter(reason string) bool {
	return reason == "daily_cap" || reason == "shadow_cap" || reason == "no_model" || reason == "no_assistant" || reason == "inter_agent"
}

// currentTurnPrompt resolves the prompt that started stop from local events for the current turn,
// falling back to host/provider messages or transcript when no prompt event was recorded for it.
func currentTurnPrompt(stop record, transcript []string, events, messages []record) string {
	sid := str(stop["sid"])
	stopID := str(stop["stop_id"])
	stopTS := number(stop["ts"], 0)
	var prompt string
	var matched bool
	for _, e := range events {
		if str(e["sid"]) != sid {
			continue
		}
		if stopID != "" && e["kind"] == "stop" && str(e["stop_id"]) == stopID {
			break
		}
		if stopTS > 0 && number(e["ts"], 0) > stopTS {
			continue
		}
		switch e["kind"] {
		case "prompt":
			prompt = str(e["prompt"])
			matched = true
		case "start":
			prompt = ""
			matched = false
		case "stop":
			if !nonSupersedingStop(e) {
				prompt = ""
				matched = false
			}
		}
	}
	if matched && trim(prompt) != "" {
		return prompt
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i]["role"] == "user" {
			if content := str(messages[i]["content"]); trim(content) != "" {
				return content
			}
		}
	}
	for i := len(transcript) - 1; i >= 0; i-- {
		if trim(transcript[i]) != "" {
			return transcript[i]
		}
	}
	return ""
}

// recent is a bounded tail of the event log. The counter file is authoritative within a day; without
// one, the day's predictions are counted from the full log. Shadow predictions may only use the
// first half of the cap, so they never starve live sources; their refusal reason is "shadow_cap".
func (a app) reserveDailyCap(cap int, recent []record, shadow bool) (bool, string, error) {
	if cap <= 0 {
		return false, "daily_cap", nil
	}
	if err := a.ensureDirs(); err != nil {
		return false, "", err
	}
	lock, err := os.OpenFile(a.path(".next-prompt-daily-cap.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return false, "", err
	}
	defer lock.Close()
	if err := flock(lock, lockExclusive); err != nil {
		return false, "", err
	}
	today := time.Now().Format("2006-01-02")
	type capState struct {
		Day   string `json:"day"`
		Count int    `json:"count"`
	}
	state := capState{Day: today}
	counted := false
	if raw, err := os.ReadFile(a.path("daily_cap.json")); err == nil {
		var saved capState
		if json.Unmarshal(raw, &saved) == nil && saved.Day == today && saved.Count > 0 {
			state, counted = saved, true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, "", err
	}
	if !counted {
		// No counter for today yet (new day, first use, or lost): count the whole day from the full log.
		// Timestamps are not ordered in the file, so no tail can be shown to cover the day. The counter
		// is written below on refusal too, so this happens about once a day.
		all, err := a.events(0)
		if err != nil {
			return false, "", err
		}
		recent = all
	}
	logged := 0
	for _, e := range recent {
		if e["kind"] == "prediction" && localDay(number(e["ts"], 0)) == today && !isNonModelFilter(str(e["filter"])) {
			logged++
		}
	}
	used := max(state.Count, logged)
	reason := ""
	switch {
	case used >= cap:
		reason = "daily_cap"
	case shadow && used >= cap/2:
		reason = "shadow_cap"
	}
	allowed := reason == ""
	if !allowed && counted {
		return false, reason, nil
	}
	if allowed {
		used++
	}
	// A refusal without a counter records the day's count too, so the next turn need not recount.
	payload, err := json.Marshal(capState{Day: today, Count: used})
	if err != nil {
		return false, "", err
	}
	if err := atomicFile(a.path("daily_cap.json"), append(payload, '\n'), 0600); err != nil {
		return false, "", err
	}
	return allowed, reason, nil
}

// isEmptyShutdownStop reports trailing shutdown Stop hooks with no assistant reply
// (both current skip:"failed" and legacy skip:"reason:shutdown" records).
func isEmptyShutdownStop(e record) bool {
	return e["kind"] == "stop" &&
		strings.EqualFold(str(e["reason"]), "shutdown") &&
		number(e["assistant_len"], 0) == 0 &&
		trim(str(e["assistant"])) == ""
}

// nonSupersedingStop reports stops that do not represent a new turn superseding the prior
// completed stop (continuation hooks and empty shutdown hooks).
func nonSupersedingStop(e record) bool {
	return e["skip"] == "continuation" || isEmptyShutdownStop(e)
}

func movedOn(events []record, stop record) bool {
	for _, e := range events {
		kind := str(e["kind"])
		if str(e["sid"]) == str(stop["sid"]) && !nonSupersedingStop(e) &&
			includes([]string{"prompt", "start", "stop"}, kind) && number(e["ts"], 0) > number(stop["ts"], 0) {
			return true
		}
	}
	return false
}

// suggest predicts the next prompt for stop and surfaces it according to mode. shouldAbort, when set,
// is checked before every side effect (event writes, cap reservation, model call, delivery, and
// error logging in helpers); once it reports true, suggest returns errPolicySuppressed without
// writing anything further.
func (a app) suggest(ctx context.Context, stop record, cfg configuration, transcript []string, messages []record,
	mode deliveryMode, deliver deliverMessage, shouldAbort func() bool) error {
	return a.suggestWithPrior(ctx, stop, cfg, nil, transcript, messages, mode, deliver, shouldAbort)
}

func (a app) suggestWithPrior(ctx context.Context, stop record, cfg configuration, prior, transcript []string, messages []record,
	mode deliveryMode, deliver deliverMessage, shouldAbort func() bool) error {
	aborted := func() bool { return shouldAbort != nil && shouldAbort() }
	if aborted() {
		return errPolicySuppressed
	}
	sid, source := str(stop["sid"]), str(stop["source"])
	if skip := str(stop["skip"]); skip != "" {
		if _, _, suppressed := a.handOver(mode, deliver, clear(sid, skip)); suppressed {
			return errPolicySuppressed
		}
		return nil
	}
	base := record{"v": 1, "kind": "prediction", "stop_id": stop["stop_id"], "source": source, "sid": sid}
	if mode == deliveryShadow {
		base["shadow"] = true
	}
	suppress := func(reason string) error {
		if aborted() {
			return errPolicySuppressed
		}
		if _, _, suppressed := a.handOver(mode, deliver, clear(sid, reason)); suppressed {
			return errPolicySuppressed
		}
		base["text"], base["filter"], base["ts"] = nil, reason, timestamp(time.Now())
		return a.append(base)
	}
	cap := 400
	if value := env("DAILY_CAP"); value != "" {
		var err error
		cap, err = strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid DAILY_CAP: %w", err)
		}
	}
	models := modelChain(cfg)
	if len(models) == 0 {
		return suppress("no_model")
	}

	reader := "host"
	if len(messages) == 0 {
		reader, messages = a.sessionHistory(ctx, cfg, source, sid, nil, shouldAbort)
	}
	if aborted() {
		return errPolicySuppressed
	}
	assistant := str(stop["assistant"])
	if trim(assistant) == "" {
		if reader == "recall" {
			for i := len(messages) - 1; i >= 0; i-- {
				if c := str(messages[i]["content"]); messages[i]["role"] == "assistant" && trim(c) != "" {
					assistant = clip(c, 400, 2200)
					break
				}
			}
		}
		if assistant == "" {
			return suppress("no_assistant")
		}
		stop = copyRecord(stop)
		stop["assistant"] = assistant
	}
	events, err := a.events(eventTail)
	if err != nil {
		return err
	}
	if aborted() {
		return errPolicySuppressed
	}
	if isInterAgentPrompt(currentTurnPrompt(stop, transcript, events, messages)) {
		return suppress("inter_agent")
	}
	ignored, err := a.reconcileAndLoadIgnored()
	if err != nil {
		return err
	}
	if aborted() {
		return errPolicySuppressed
	}
	allowed, refusal, err := a.reserveDailyCap(cap, events, mode == deliveryShadow)
	if err != nil {
		return err
	}
	if !allowed {
		return suppress(refusal)
	}
	if aborted() {
		return errPolicySuppressed
	}

	ctxParts := buildContextParts(stop, prior, transcript, events, messages, a.styleSeed(), gitState(ctx, str(stop["cwd"])), ignored, nil)
	rec := predictWithCacheAbort(ctx, ctxParts, sessionCacheKey(sid), assistant, models, cfg, 15*time.Second, 1, aborted)
	if aborted() || str(rec["filter"]) == "policy_suppressed" {
		return errPolicySuppressed
	}
	text, filter := str(rec["text"]), str(rec["filter"])
	if text != "" && filter == "" {
		// Anything that supersedes this stop was appended after the stop record itself.
		stopID := str(stop["stop_id"])
		recent, err := a.eventsAfter(func(e record) bool {
			return stopID != "" && e["kind"] == "stop" && str(e["stop_id"]) == stopID
		}, staleTail)
		if err != nil {
			return err
		}
		if aborted() {
			return errPolicySuppressed
		}
		if movedOn(recent, stop) {
			rec["stale"] = true
			rec["filter"] = "stale"
			filter = "stale"
		}
	}
	shown := false
	notified := false
	if text != "" && filter == "" {
		msg := record{"type": "suggestion", "session": sid, "text": text, "id": stop["stop_id"],
			"ms": rec["ms"], "model_id": rec["model_id"]}
		var stale, suppressed bool
		shown, stale, suppressed = a.handOver(mode, deliver, msg)
		switch {
		case suppressed:
			return errPolicySuppressed
		case stale:
			rec["stale"] = true
			rec["filter"] = "stale"
		case mode == deliveryHook:
			if aborted() {
				return errPolicySuppressed
			}
			notified = a.notification(text, source)
		}
	} else if _, _, suppressed := a.handOver(mode, deliver, clear(sid, filter)); suppressed {
		return errPolicySuppressed
	}
	if aborted() {
		return errPolicySuppressed
	}
	switch mode {
	case deliveryUI:
		rec["delivered"] = shown
	case deliveryHook:
		if notified {
			rec["notified"] = true
		}
	}
	base["ts"], base["reader"], base["ctx_chars"] = timestamp(time.Now()), reader, utf8.RuneCountInString(ctxParts.Combined())
	for key, value := range rec {
		base[key] = value
	}
	if ctxParts.PrefixAnchor != "" && str(rec["filter"]) != "api_error" && !isNonModelFilter(str(rec["filter"])) {
		base["prefix_anchor"] = ctxParts.PrefixAnchor
		if ctxParts.StyleDay > 0 {
			base["prefix_style_day"] = ctxParts.StyleDay
		}
	}
	return a.append(base)
}

func (a app) accepted(id, via, source string) error {
	if err := a.ensureDirs(); err != nil {
		return err
	}
	f, err := a.openEvents(os.O_RDWR|os.O_CREATE, lockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	events, err := readRecords(f, eventTail)
	if err != nil {
		return err
	}
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e["stop_id"] != id {
			continue
		}
		if e["kind"] == "accepted" {
			return nil
		}
		if source == "" && e["kind"] == "stop" {
			source = str(e["source"])
		}
	}
	rec := record{"v": 1, "kind": "accepted", "ts": timestamp(time.Now()), "stop_id": id, "source": source}
	if via != "" {
		rec["via"] = via
	}
	return writeEvents(f, rec)
}

func (a app) latestSuggestion(maxAge float64, source string) (prediction, stop record, err error) {
	events, err := a.events(eventTail)
	if err != nil {
		return nil, nil, err
	}
	ignored, err := a.reconcileAndLoadIgnored()
	if err != nil {
		return nil, nil, err
	}
	stops, latest := make(map[string]record), make(map[string]float64)
	for _, e := range events {
		kind := str(e["kind"])
		sid := str(e["sid"])
		if kind == "stop" {
			stops[str(e["stop_id"])] = e
		}
		if kind == "prompt" || kind == "start" || kind == "stop" && !nonSupersedingStop(e) {
			latest[sid] = max(latest[sid], number(e["ts"], 0))
		}
	}
	now := timestamp(time.Now())
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		// Intentional shadow predictions stay out of last/paste so they are never surfaced or accepted.
		if e["kind"] != "prediction" || truthy(e["filter"]) || !truthy(e["text"]) || truthy(e["stale"]) || truthy(e["shadow"]) ||
			(source != "" && e["source"] != source) || now-number(e["ts"], 0) > maxAge {
			continue
		}
		st := stops[str(e["stop_id"])]
		sid := str(e["sid"])
		if st != nil && !ignored[sid] && !isOrchestrated(object(st["host"])) && latest[sid] <= number(st["ts"], 0) {
			return e, st, nil
		}
	}
	return nil, nil, nil
}
