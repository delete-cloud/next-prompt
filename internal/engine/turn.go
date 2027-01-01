// Package engine records turn lifecycles and predicts and delivers suggestions.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

var ErrStaleDelivery = errors.New("stale delivery")

const filterVersion = "r4"

func stopID(source, sid string, ts float64) string {
	return store.SHA1Hex(fmt.Sprintf("%s|%s|%f", source, sid, ts))[:16]
}

var errorReply = regexp.MustCompile(`(?i)^` + pythonSpace + `*(⚠|❌|error\b|api error|request failed)`)

func turnBase(turn store.Record) store.Record {
	return store.Record{"v": 1, "source": store.StringOr(turn["source"], "host"), "sid": store.StringOr(turn["sid"], "unknown"),
		"cwd": turn["cwd"], "host": turn["host"]}
}

func promptEvent(base store.Record, prompt string, ts float64) store.Record {
	e := store.CopyRecord(base)
	e["kind"], e["ts"] = "prompt", ts
	e["prompt"], e["prompt_len"] = Clip(prompt, 3000, 1000), utf8.RuneCountInString(prompt)
	return e
}

func TurnStarted(a store.App, turn store.Record) (store.Record, error) {
	base := turnBase(turn)
	ts := store.Number(turn["ts"], store.Timestamp(time.Now()))
	e := store.CopyRecord(base)
	if prompt := store.Str(turn["prompt"]); store.Trim(prompt) != "" {
		e = promptEvent(base, prompt, ts)
	} else {
		e["kind"], e["ts"] = "start", ts
	}
	if err := a.Append(e); err != nil {
		return clear(base["sid"], ""), err
	}
	recordHerdrClear(a, HerdrTerminalID(base["host"]), store.Str(base["source"]), store.Str(base["sid"]), nil)
	return clear(base["sid"], ""), nil
}

func RecordTurnEnd(a store.App, turn store.Record, cfg store.Configuration) (store.Record, error) {
	base := turnBase(turn)
	now := store.Number(turn["ts"], store.Timestamp(time.Now()))
	outcome := store.StringOr(turn["outcome"], "completed")
	if !slices.Contains([]string{"completed", "cancelled", "failed"}, outcome) {
		outcome = "failed"
	}
	final := store.Trim(store.Str(turn["assistant"]))
	var skip any
	switch {
	case outcome != "completed":
		skip = outcome
	case errorReply.MatchString(final):
		skip = "error_reply"
	case final == "" && !(slices.Contains(HistoryOrder(cfg), "recall") && recallSources[store.Str(base["source"])] != ""):
		skip = "no_assistant"
	case IsInterAgentPrompt(store.Str(turn["prompt"])):
		skip = "inter_agent"
	}
	stop := store.CopyRecord(base)
	stop["kind"], stop["ts"], stop["skip"], stop["outcome"] = "stop", now, skip, outcome
	stop["reason"], stop["stop_id"] = turn["reason"], stopID(store.Str(base["source"]), store.Str(base["sid"]), now)
	stop["assistant"], stop["assistant_len"] = Clip(final, 400, 2200), utf8.RuneCountInString(final)
	var err error
	if prompt := store.Str(turn["prompt"]); store.Trim(prompt) != "" {
		late := promptEvent(base, prompt, min(store.Number(turn["started_at"], now), now-0.001))
		late["late"] = true
		err = a.Append(late, stop)
	} else {
		err = a.Append(stop)
	}
	if err != nil {
		return stop, err
	}
	if store.Truthy(stop["skip"]) {
		recordHerdrClear(a, HerdrTerminalID(base["host"]), store.Str(base["source"]), store.Str(base["sid"]), nil)
	}
	return stop, nil
}

func clear(sid any, reason string) store.Record {
	message := store.Record{"type": "clear", "session": sid}
	if reason != "" {
		message["reason"] = reason
	}
	return message
}

type DeliverMessage func(store.Record) (bool, error)

// DeliveryMode states how suggest() surfaces its result.
type DeliveryMode int

const (
	// deliveryUI hands the result to deliver (adapter, ACP, and claude-shim override) and records
	// delivered: bool. It never notifies.
	DeliveryUI DeliveryMode = iota
	// deliveryHook is the CLI hook worker: it ignores deliver, may notify, and records notified: true.
	DeliveryHook
	// deliveryShadow is an intentional shadow prediction: it ignores deliver, never notifies, omits
	// delivered and notified, and records shadow: true.
	DeliveryShadow
)

// handOver passes message to deliver under deliveryUI. suppressed reports that the delivery was
// refused because the native policy changed, which is a clean abort rather than an error.
func handOver(a store.App, mode DeliveryMode, deliver DeliverMessage, message store.Record) (shown, stale, suppressed bool) {
	if mode != DeliveryUI || deliver == nil {
		return false, false, false
	}
	shown, err := deliver(message)
	switch {
	case errors.Is(err, ErrStaleDelivery):
		return false, true, false
	case errors.Is(err, store.ErrPolicySuppressed):
		return false, false, true
	case err != nil:
		a.LogError("deliver", err)
	}
	return shown && err == nil, false, false
}

func IsNonModelFilter(reason string) bool {
	return reason == "daily_cap" || reason == "shadow_cap" || reason == "no_model" || reason == "no_assistant" || reason == "inter_agent"
}

// currentTurnPrompt resolves the prompt that started stop from local events for the current turn,
// falling back to host/provider messages or transcript when no prompt event was recorded for it.
func currentTurnPrompt(stop store.Record, transcript []string, events, messages []store.Record) string {
	stopKey := RecordSessionKey(stop)
	stopID := store.Str(stop["stop_id"])
	stopTS := store.Number(stop["ts"], 0)
	var prompt string
	var matched bool
	if stopKey != "" {
		for _, e := range events {
			if RecordSessionKey(e) != stopKey {
				continue
			}
			if stopID != "" && e["kind"] == "stop" && store.Str(e["stop_id"]) == stopID {
				break
			}
			if stopTS > 0 && store.Number(e["ts"], 0) > stopTS {
				continue
			}
			switch e["kind"] {
			case "prompt":
				prompt = store.Str(e["prompt"])
				matched = true
			case "start":
				prompt = ""
				matched = false
			case "stop":
				if !NonSupersedingStop(e) {
					prompt = ""
					matched = false
				}
			}
		}
	}
	if matched && store.Trim(prompt) != "" {
		return prompt
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i]["role"] == "user" {
			if content := store.Str(messages[i]["content"]); store.Trim(content) != "" {
				return content
			}
		}
	}
	for i := len(transcript) - 1; i >= 0; i-- {
		if store.Trim(transcript[i]) != "" {
			return transcript[i]
		}
	}
	return ""
}

// recent is a bounded tail of the event log. The counter file is authoritative within a day; without
// one, the day's predictions are counted from the full log. Shadow predictions may only use the
// first half of the cap, so they never starve live sources; their refusal reason is "shadow_cap".
func reserveDailyCap(a store.App, cap int, recent []store.Record, shadow bool) (bool, string, error) {
	if cap <= 0 {
		return false, "daily_cap", nil
	}
	lock, err := a.AcquireLock(".next-prompt-daily-cap.lock")
	if err != nil {
		return false, "", err
	}
	defer lock.Close()
	today := time.Now().Format("2006-01-02")
	type capState struct {
		Day   string `json:"day"`
		Count int    `json:"count"`
	}
	state := capState{Day: today}
	counted := false
	if raw, err := os.ReadFile(a.Path("daily_cap.json")); err == nil {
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
		all, err := a.Events(0)
		if err != nil {
			return false, "", err
		}
		recent = all
	}
	logged := 0
	for _, e := range recent {
		if e["kind"] == "prediction" && store.LocalDay(store.Number(e["ts"], 0)) == today && !IsNonModelFilter(store.Str(e["filter"])) {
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
	if err := platform.AtomicFile(a.Path("daily_cap.json"), append(payload, '\n'), 0600); err != nil {
		return false, "", err
	}
	return allowed, reason, nil
}

// isEmptyShutdownStop reports trailing shutdown Stop hooks with no assistant reply
// (both current skip:"failed" and legacy skip:"reason:shutdown" records).
func isEmptyShutdownStop(e store.Record) bool {
	return e["kind"] == "stop" &&
		strings.EqualFold(store.Str(e["reason"]), "shutdown") &&
		store.Number(e["assistant_len"], 0) == 0 &&
		store.Trim(store.Str(e["assistant"])) == ""
}

// NonSupersedingStop reports stops that do not represent a new turn superseding the prior
// completed stop (continuation hooks and empty shutdown hooks).
func NonSupersedingStop(e store.Record) bool {
	return e["skip"] == "continuation" || isEmptyShutdownStop(e)
}

func MovedOn(events []store.Record, stop store.Record) bool {
	stopKey := RecordSessionKey(stop)
	if stopKey == "" {
		return false
	}
	for _, e := range events {
		kind := store.Str(e["kind"])
		if RecordSessionKey(e) == stopKey && !NonSupersedingStop(e) &&
			slices.Contains([]string{"prompt", "start", "stop"}, kind) && store.Number(e["ts"], 0) > store.Number(stop["ts"], 0) {
			return true
		}
	}
	return false
}

// Suggest predicts the next prompt for stop and surfaces it according to mode. shouldAbort, when set,
// is checked before every side effect (event writes, cap reservation, model call, delivery, and
// error logging in helpers); once it reports true, Suggest returns errPolicySuppressed without
// writing anything further.
func Suggest(a store.App, ctx context.Context, stop store.Record, cfg store.Configuration, transcript []string, messages []store.Record,
	mode DeliveryMode, deliver DeliverMessage, shouldAbort func() bool) error {
	return SuggestWithPrior(a, ctx, stop, cfg, nil, transcript, messages, mode, deliver, shouldAbort)
}

func SuggestWithPrior(a store.App, ctx context.Context, stop store.Record, cfg store.Configuration, prior, transcript []string, messages []store.Record,
	mode DeliveryMode, deliver DeliverMessage, shouldAbort func() bool) error {
	aborted := func() bool { return shouldAbort != nil && shouldAbort() }
	if aborted() {
		return store.ErrPolicySuppressed
	}
	sid, source := store.Str(stop["sid"]), store.Str(stop["source"])
	if skip := store.Str(stop["skip"]); skip != "" {
		if _, _, suppressed := handOver(a, mode, deliver, clear(sid, skip)); suppressed {
			return store.ErrPolicySuppressed
		}
		recordHerdrClear(a, HerdrTerminalID(stop["host"]), source, sid, nil)
		return nil
	}
	base := store.Record{"v": 1, "kind": "prediction", "filter_version": filterVersion,
		"stop_id": stop["stop_id"], "source": source, "sid": sid}
	if mode == DeliveryShadow {
		base["shadow"] = true
	}
	var events []store.Record
	suppress := func(reason string) error {
		if aborted() {
			return store.ErrPolicySuppressed
		}
		if _, _, suppressed := handOver(a, mode, deliver, clear(sid, reason)); suppressed {
			return store.ErrPolicySuppressed
		}
		base["text"], base["filter"], base["ts"] = nil, reason, store.Timestamp(time.Now())
		if err := a.Append(base); err != nil {
			return err
		}
		recordHerdrClear(a, herdrTerminalIDForRecord(stop, events), source, sid, nil)
		return nil
	}
	cap := 400
	if value := store.Env("DAILY_CAP"); value != "" {
		var err error
		cap, err = strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid DAILY_CAP: %w", err)
		}
	}
	models := ModelChain(cfg)
	if len(models) == 0 {
		return suppress("no_model")
	}

	reader := "host"
	if len(messages) == 0 {
		reader, messages = SessionHistory(a, ctx, cfg, source, sid, nil, shouldAbort)
	}
	if aborted() {
		return store.ErrPolicySuppressed
	}
	assistant := store.Str(stop["assistant"])
	if store.Trim(assistant) == "" {
		if reader == "recall" {
			for i := len(messages) - 1; i >= 0; i-- {
				if c := store.Str(messages[i]["content"]); messages[i]["role"] == "assistant" && store.Trim(c) != "" {
					assistant = Clip(c, 400, 2200)
					break
				}
			}
		}
		if assistant == "" {
			return suppress("no_assistant")
		}
		stop = store.CopyRecord(stop)
		stop["assistant"] = assistant
	}
	var err error
	events, err = a.Events(store.EventTail)
	if err != nil {
		return err
	}
	if aborted() {
		return store.ErrPolicySuppressed
	}
	if IsInterAgentPrompt(currentTurnPrompt(stop, transcript, events, messages)) {
		return suppress("inter_agent")
	}
	ignored, err := a.ReconcileAndLoadIgnored()
	if err != nil {
		return err
	}
	if aborted() {
		return store.ErrPolicySuppressed
	}
	allowed, refusal, err := reserveDailyCap(a, cap, events, mode == DeliveryShadow)
	if err != nil {
		return err
	}
	if !allowed {
		return suppress(refusal)
	}
	if aborted() {
		return store.ErrPolicySuppressed
	}

	ctxParts := buildContextPartsEntries(stop, prior, transcript, events, messages, StyleSeedEntries(a), gitState(ctx, store.Str(stop["cwd"])), ignored, nil, false)
	rec := predictWithCacheAbort(ctx, ctxParts, SessionCacheKeyFor(source, sid), assistant, models, cfg, 15*time.Second, 1, aborted)
	if aborted() || store.Str(rec["filter"]) == "policy_suppressed" {
		return store.ErrPolicySuppressed
	}
	text, filter := store.Str(rec["text"]), store.Str(rec["filter"])
	var recentAfterStop []store.Record
	if text != "" && filter == "" {
		// Anything that supersedes this stop was appended after the stop record itself.
		stopID := store.Str(stop["stop_id"])
		recent, err := a.EventsAfter(func(e store.Record) bool {
			return stopID != "" && e["kind"] == "stop" && store.Str(e["stop_id"]) == stopID
		}, store.StaleTail)
		if err != nil {
			return err
		}
		recentAfterStop = recent
		if aborted() {
			return store.ErrPolicySuppressed
		}
		if MovedOn(recent, stop) {
			rec["stale"] = true
			rec["filter"] = "stale"
			filter = "stale"
		}
	}
	if aborted() {
		return store.ErrPolicySuppressed
	}
	shown := false
	notified := false
	if text != "" && filter == "" {
		msg := store.Record{"type": "suggestion", "session": sid, "text": text, "id": stop["stop_id"],
			"ms": rec["ms"], "model_id": rec["model_id"]}
		var stale, suppressed bool
		shown, stale, suppressed = handOver(a, mode, deliver, msg)
		switch {
		case suppressed:
			return store.ErrPolicySuppressed
		case stale:
			rec["stale"] = true
			rec["filter"] = "stale"
		case mode == DeliveryHook:
			if aborted() {
				return store.ErrPolicySuppressed
			}
			notified = notification(a, text, source)
		}
	} else if _, _, suppressed := handOver(a, mode, deliver, clear(sid, filter)); suppressed {
		return store.ErrPolicySuppressed
	}
	if aborted() {
		return store.ErrPolicySuppressed
	}
	switch mode {
	case DeliveryUI:
		rec["delivered"] = shown
	case DeliveryHook:
		if notified {
			rec["notified"] = true
		}
	}
	base["ts"], base["reader"], base["ctx_chars"] = store.Timestamp(time.Now()), reader, utf8.RuneCountInString(ctxParts.Combined())
	for key, value := range rec {
		base[key] = value
	}
	if ctxParts.PrefixAnchor != "" && store.Str(rec["filter"]) != "api_error" && !IsNonModelFilter(store.Str(rec["filter"])) {
		base["prefix_anchor"] = ctxParts.PrefixAnchor
		if ctxParts.StyleDay > 0 {
			base["prefix_style_day"] = ctxParts.StyleDay
		}
	}
	if err := a.Append(base); err != nil {
		return err
	}
	tid := herdrTerminalIDForRecord(stop, events)
	finalFilter := store.Str(rec["filter"])
	finalStale := store.Truthy(rec["stale"])
	if (mode == DeliveryHook || mode == DeliveryUI) && text != "" && finalFilter == "" && !finalStale {
		if tid != "" {
			recordHerdrSet(a, tid, HerdrTerminalSuggestion{
				ID:      store.Str(stop["stop_id"]),
				Text:    text,
				Source:  source,
				SID:     sid,
				TS:      store.Number(base["ts"], store.Timestamp(time.Now())),
				MS:      int64Field(rec["ms"]),
				ModelID: store.Str(rec["model_id"]),
			})
		}
	} else {
		var preserve map[string]bool
		if finalStale && len(recentAfterStop) > 0 {
			preserve = newerStopIDs(recentAfterStop, stop)
		}
		recordHerdrClear(a, tid, source, sid, preserve)
	}
	return nil
}

func recordAcceptedEvent(a store.App, id, via, source string) error {
	if err := a.EnsureDirs(); err != nil {
		return err
	}
	f, err := a.OpenEvents(os.O_RDWR|os.O_CREATE, platform.LockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	events, err := store.ReadRecords(f, store.EventTail)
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
			source = store.Str(e["source"])
		}
	}
	rec := store.Record{"v": 1, "kind": "accepted", "ts": store.Timestamp(time.Now()), "stop_id": id, "source": source}
	if via != "" {
		rec["via"] = via
	}
	return store.WriteEvents(f, rec)
}

func Accepted(a store.App, id, via, source string) error {
	if err := recordAcceptedEvent(a, id, via, source); err != nil {
		return err
	}
	recordHerdrClearStopID(a, id)
	return nil
}

func LatestSuggestion(a store.App, maxAge float64, source string) (prediction, stop store.Record, err error) {
	return LatestSuggestionForTerminal(a, maxAge, source, "")
}

func LatestSuggestionForTerminal(a store.App, maxAge float64, source, terminal string) (prediction, stop store.Record, err error) {
	events, err := a.Events(store.EventTail)
	if err != nil {
		return nil, nil, err
	}
	ignored, err := a.ReconcileAndLoadIgnored()
	if err != nil {
		return nil, nil, err
	}
	wantSource := NormalizeSource(source)
	wantTerminal := store.Trim(terminal)
	stops := make(map[string]store.Record)
	latest := make(map[string]float64)
	sessionTerminal := make(map[string]string)
	stopTerminal := make(map[string]string)
	latestTerminal := make(map[string]float64)
	for _, e := range events {
		kind := store.Str(e["kind"])
		key := RecordSessionKey(e)
		tid := HerdrTerminalID(e["host"])
		if key != "" && tid != "" && (kind == "prompt" || kind == "start" || kind == "stop") {
			sessionTerminal[key] = tid
		}
		if kind == "stop" {
			id := store.Str(e["stop_id"])
			stops[id] = e
			if tid == "" && key != "" {
				tid = sessionTerminal[key]
			}
			if tid != "" {
				stopTerminal[id] = tid
			}
		}
		if kind == "prompt" || kind == "start" || kind == "stop" && !NonSupersedingStop(e) {
			ts := store.Number(e["ts"], 0)
			if key != "" {
				latest[key] = max(latest[key], ts)
			}
			if tid == "" && key != "" {
				tid = sessionTerminal[key]
			}
			if tid != "" {
				latestTerminal[tid] = max(latestTerminal[tid], ts)
			}
		}
	}
	now := store.Timestamp(time.Now())
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		// Intentional shadow predictions stay out of last/paste so they are never surfaced or accepted.
		if e["kind"] != "prediction" || store.Truthy(e["filter"]) || !store.Truthy(e["text"]) || store.Truthy(e["stale"]) || store.Truthy(e["shadow"]) ||
			(wantSource != "" && NormalizeSource(store.Str(e["source"])) != wantSource) || now-store.Number(e["ts"], 0) > maxAge {
			continue
		}
		stopID := store.Str(e["stop_id"])
		st := stops[stopID]
		if st == nil {
			continue
		}
		if wantTerminal != "" && stopTerminal[stopID] != wantTerminal {
			continue
		}
		sid := store.Str(e["sid"])
		if ignored[sid] || ignored[store.Str(st["sid"])] || store.IsOrchestrated(store.Object(st["host"])) {
			continue
		}
		stopTS := store.Number(st["ts"], 0)
		if key := RecordSessionKey(st); key != "" && latest[key] > stopTS {
			continue
		}
		if wantTerminal != "" && latestTerminal[wantTerminal] > stopTS {
			continue
		}
		return e, st, nil
	}
	return nil, nil, nil
}
