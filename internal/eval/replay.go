package eval

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/store"
)

type ReplayOptions struct {
	Models, Run, Scope, Since string
	Days                      float64
	DaysSet                   bool
	Limit                     int
	Show, Judge               bool
}

type replayTurn struct {
	stop, source, actual string
	predictions          map[string]store.Record
}

func parseReplaySince(raw string) (float64, error) {
	trimmed := store.Trim(raw)
	if trimmed == "" {
		return 0, fmt.Errorf("invalid --since %q (expected RFC3339, YYYY-MM-DD, or unix timestamp)", raw)
	}
	if ts, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(ts) && !math.IsInf(ts, 0) && ts > 0 {
		return ts, nil
	}
	if t, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return store.Timestamp(t), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", trimmed, time.Local); err == nil {
		return store.Timestamp(t), nil
	}
	return 0, fmt.Errorf("invalid --since %q (expected RFC3339, YYYY-MM-DD, or unix timestamp)", raw)
}

func Replay(a store.App, options ReplayOptions) error {
	scope := strings.ToLower(store.Trim(options.Scope))
	if scope == "" {
		scope = "all"
	}
	if scope != "all" && scope != "shadow" {
		return fmt.Errorf("invalid --scope %q (expected all or shadow)", options.Scope)
	}
	if options.Run == "" || options.DaysSet {
		if err := ValidatePositiveDays(options.Days); err != nil {
			return err
		}
	}
	if err := ValidateNonNegativeInt("limit", options.Limit); err != nil {
		return err
	}
	var since float64
	if options.Run == "" || (options.DaysSet && options.Days > 0) {
		since = store.Timestamp(time.Now()) - options.Days*86400
	}
	if options.Since != "" {
		parsed, err := parseReplaySince(options.Since)
		if err != nil {
			return err
		}
		if options.DaysSet {
			since = max(since, parsed)
		} else {
			since = parsed
		}
	}
	models := store.DedupeStrings(store.CommaList(options.Models))
	if options.Run == "" && len(models) < 2 {
		return errors.New("a new replay needs at least two distinct explicit models: --models a,b")
	}
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	if options.Run == "" {
		lock, err := a.EvaluationLock("replay")
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	events, merged, err := a.EventsWithEval()
	if err != nil {
		return err
	}
	ignored, err := a.ReadIgnoredReadOnly(events)
	if err != nil {
		return err
	}
	pairs, _ := reportPairsWithIgnored(events, since, ignored)
	run := options.Run
	var turns []replayTurn
	if run != "" {
		models, turns = storedReplay(merged, pairs, run, scope)
		if len(turns) == 0 {
			return fmt.Errorf("no stored replay named %s matching scope %s", run, scope)
		}
	} else {
		run = replayID(merged, time.Now())
		turns, err = runReplay(a, events, cfg, pairs, models, run, scope, options.Limit, ignored)
		if err != nil {
			return err
		}
	}
	judges := LoadJudges(merged, judgeCacheKey(engine.JudgeChain(cfg), cfg))
	if options.Judge {
		var items []judgeItem
		for _, turn := range turns {
			for _, model := range models {
				rec := turn.predictions[model]
				if rec != nil && !store.Truthy(rec["stale"]) && !unjudgeable(store.Str(rec["filter"])) {
					items = append(items, judgeItem{JudgeID{turn.stop, store.Str(rec["text"])}, turn.actual})
				}
			}
		}
		count, err := judgeNew(a, items, cfg, judges, events)
		if err != nil {
			return err
		}
		fmt.Printf("judged %d new predictions\n", count)
	}
	rows := make([]reportStats, len(models))
	for i, model := range models {
		rows[i].pairs = len(turns)
		for _, turn := range turns {
			rec := turn.predictions[model]
			rows[i].tally(rec, turn.actual, judges[JudgeID{turn.stop, store.Str(rec["text"])}], false, 0, true)
		}
	}
	printComparison(fmt.Sprintf("\nreplay %s, same turns and same context:", run), models, rows)
	printReplayUtility(models, rows)
	printReplayCache(models, rows)
	printReplayBySource(models, turns, judges)
	if options.Show {
		fmt.Println()
		for _, turn := range turns {
			fmt.Printf("  actual: %s\n", store.PythonRepr(store.RunePrefix(engine.CleanPrompt(turn.actual), 90)))
			for _, model := range models {
				rec := turn.predictions[model]
				text, flag := rec["text"], "-"
				switch reason := store.Str(rec["filter"]); {
				case reason != "":
					flag = "FILTERED:" + reason
				case judges[JudgeID{turn.stop, store.Str(text)}] != "":
					flag = judges[JudgeID{turn.stop, store.Str(text)}]
				case reportMatch(store.Str(text), turn.actual) != "miss":
					flag = "text-hit"
				}
				if text == nil {
					text = rec["error"]
				}
				fmt.Printf("    %-28s %-18s %s\n", store.RunePrefix(model, 28), flag, reportRepr(text))
			}
		}
	}
	return nil
}

func replayID(events []store.Record, now time.Time) string {
	used := make(map[string]bool)
	for _, e := range events {
		if e["kind"] == "replay" {
			used[store.Str(e["run"])] = true
		}
	}
	id := now.Format("20060102-150405")
	for suffix := 2; used[id]; suffix++ {
		id = fmt.Sprintf("%s-%d", now.Format("20060102-150405"), suffix)
	}
	return id
}

func printReplayUtility(models []string, rows []reportStats) {
	hasJudged := false
	for _, r := range rows {
		if r.judged > 0 {
			hasJudged = true
			break
		}
	}
	if !hasJudged {
		return
	}
	fmt.Println("\njudge utility (precision=same/shown, coverage=same/turns, U(λ)=same-λ*different):")
	for i, r := range rows {
		diff := r.judged - r.same - r.partial
		prec := 100 * float64(r.same) / float64(max(1, r.shown))
		cov := 100 * float64(r.same) / float64(max(1, r.pairs))
		u05 := float64(r.same) - 0.5*float64(diff)
		u10 := float64(r.same) - float64(diff)
		fmt.Printf("  %-40s prec=%4.0f%%  cov=%4.0f%%  diff=%4d  U(0.5)=%6.1f  U(1.0)=%6.1f\n",
			store.RunePrefix(models[i], 40), prec, cov, diff, u05, u10)
	}
}

func printReplayCache(models []string, rows []reportStats) {
	hasInput := false
	for _, r := range rows {
		if r.cache.TotalInput() > 0 {
			hasInput = true
			break
		}
	}
	if !hasInput {
		return
	}
	fmt.Println("\nprompt cache (hit=cache_read/total_in, uncached=avg non-cached input tok/turn):")
	for i, r := range rows {
		if r.cache.TotalInput() <= 0 {
			fmt.Printf("  %-40s -\n", store.RunePrefix(models[i], 40))
			continue
		}
		rate, _ := r.cache.HitRate()
		extra := ""
		if r.cache.CacheWrite > 0 {
			extra = fmt.Sprintf("  write=%d", r.cache.CacheWrite)
		}
		fmt.Printf("  %-40s hit=%5.1f%%  cached=%6d/%-7d  uncached=%5d/turn  total=%5d/turn%s\n",
			store.RunePrefix(models[i], 40), rate, r.cache.CacheRead, r.cache.TotalInput(),
			r.cache.avgUncached(), r.cache.avgTotal(), extra)
	}
}

func printReplayBySource(models []string, turns []replayTurn, judges map[JudgeID]string) {
	bySource := make(map[string][]replayTurn)
	for _, turn := range turns {
		src := store.StringOr(turn.source, "?")
		bySource[src] = append(bySource[src], turn)
	}
	if len(bySource) < 2 {
		return
	}
	var sources []string
	for src := range bySource {
		sources = append(sources, src)
	}
	slices.Sort(sources)
	for _, src := range sources {
		subset := bySource[src]
		rows := make([]reportStats, len(models))
		for i, model := range models {
			rows[i].pairs = len(subset)
			for _, turn := range subset {
				rec := turn.predictions[model]
				rows[i].tally(rec, turn.actual, judges[JudgeID{turn.stop, store.Str(rec["text"])}], false, 0, true)
			}
		}
		printComparison(fmt.Sprintf("\nreplay breakdown, source=%s (%d turns):", src, len(subset)), models, rows)
	}
}

func storedReplay(events []store.Record, pairs []reportPair, run, scope string) ([]string, []replayTurn) {
	accepted := acceptedStopIDs(events)
	actuals := make(map[string]string)
	sources := make(map[string]string)
	for _, pair := range pairs {
		if scope == "shadow" && !replayEligible(pair, scope, accepted) {
			continue
		}
		id := store.Str(pair.stop["stop_id"])
		actuals[id] = store.Str(pair.prompt["prompt"])
		sources[id] = store.Str(pair.stop["source"])
	}
	modelSeen := make(map[string]bool)
	turns := make(map[string]replayTurn)
	var models, ids []string
	for _, e := range events {
		id := store.Str(e["stop_id"])
		actual, matched := actuals[id]
		if e["kind"] != "replay" || e["run"] != run || !matched {
			continue
		}
		turn, exists := turns[id]
		if !exists {
			turn = replayTurn{id, store.StringOr(sources[id], store.Str(e["source"])), actual, make(map[string]store.Record)}
			turns[id] = turn
			ids = append(ids, id)
		}
		model := store.Str(e["model_id"])
		if !modelSeen[model] {
			modelSeen[model] = true
			models = append(models, model)
		}
		turn.predictions[model] = e
	}
	var complete []replayTurn
	for _, id := range ids {
		if turn := turns[id]; len(turn.predictions) == len(models) {
			complete = append(complete, turn)
		}
	}
	return models, complete
}

func replayEligible(pair reportPair, scope string, accepted map[string]bool) bool {
	if !pair.typed(false) || store.Truthy(pair.stop["skip"]) || store.Trim(store.Str(pair.stop["assistant"])) == "" {
		return false
	}
	if scope != "shadow" {
		return true
	}
	if pair.primary == nil || HasDeliveryChannel(pair.primary) || PredictionHanded(pair.primary) {
		return false
	}
	for _, alt := range pair.alternatives {
		if store.Truthy(alt["delivered"]) {
			return false
		}
	}
	return !accepted[store.Str(pair.stop["stop_id"])]
}

func normalizeProviderTS(raw any) float64 {
	ts := store.Number(raw, 0)
	if ts > 1e11 {
		ts /= 1000
	}
	return ts
}

// validateReplayMessages ensures provider history (e.g. Recall) cannot leak the follow-up prompt
// being predicted into replay context. When timestamps lack sub-second precision or do not align
// with the current stop boundary, it trims to the current turn or falls back to local events (nil).
func validateReplayMessages(messages []store.Record, stop store.Record, history []store.Record, nextPromptRec store.Record) []store.Record {
	if len(messages) == 0 {
		return nil
	}
	stopTS := store.Number(stop["ts"], 0)
	nextTS := store.Number(nextPromptRec["ts"], 0)
	nextClean := engine.CleanPrompt(engine.Clip(store.Str(nextPromptRec["prompt"]), 3000, 1000))
	nextFull := engine.ComparablePrompt(nextClean)
	nextKey := store.RunePrefix(nextFull, 60)

	stopKey := engine.RecordSessionKey(stop)
	var lastPrompt string
	var lastPromptTS float64
	if stopKey != "" {
		for _, e := range history {
			if engine.RecordSessionKey(e) != stopKey || store.Number(e["ts"], 0) > stopTS {
				continue
			}
			if e["kind"] == "prompt" {
				lastPrompt = engine.CleanPrompt(store.Str(e["prompt"]))
				lastPromptTS = store.Number(e["ts"], 0)
			}
		}
	}
	lastClean := engine.CleanPrompt(engine.Clip(lastPrompt, 3000, 1000))
	lastFull := engine.ComparablePrompt(lastClean)
	lastKey := store.RunePrefix(lastFull, 60)
	prefixCollides := nextKey != "" && nextKey == lastKey && nextClean != lastClean
	coarseOverlap := nextTS > 0 && stopTS > 0 && nextTS-stopTS < 1.0

	var filtered []store.Record
	for _, m := range messages {
		ts := normalizeProviderTS(m["timestamp"])
		if stopTS > 0 && ts > stopTS {
			continue
		}
		if nextTS > 0 && m["role"] == "user" && ts > 0 && ts >= nextTS {
			break
		}
		// Integer-second provider timestamps cannot distinguish a stop and follow-up within the same second.
		if coarseOverlap && m["role"] == "user" && ts > 0 && ts == math.Trunc(ts) && ts >= math.Floor(stopTS) {
			break
		}
		filtered = append(filtered, m)
	}
	if len(filtered) == 0 {
		return nil
	}
	if lastKey != "" {
		matched := -1
		for i := len(filtered) - 1; i >= 0; i-- {
			if filtered[i]["role"] != "user" {
				continue
			}
			cClean := engine.CleanPrompt(engine.Clip(store.Str(filtered[i]["content"]), 3000, 1000))
			cFull := engine.ComparablePrompt(cClean)
			cKey := store.RunePrefix(cFull, 60)
			if cKey != lastKey {
				continue
			}
			// If the follow-up collides with lastPrompt's 60-rune comparable key (either via a
			// shared prefix or symbol-stripped equality such as "Use C" vs "Use C++"), require
			// exact symbol-preserving equality so the follow-up cannot be mistaken for lastPrompt.
			if prefixCollides && cClean != lastClean {
				continue
			}
			matched = i
			break
		}
		if matched >= 0 {
			// Only truncate at matched if it is the trailing user turn or every later user turn
			// occurred at/after the current turn's timestamp (so lagged Recall with an earlier
			// repeated short prompt like "继续" does not erase valid intermediate turns).
			canTruncate := true
			for i := matched + 1; i < len(filtered); i++ {
				if filtered[i]["role"] != "user" {
					continue
				}
				ts := normalizeProviderTS(filtered[i]["timestamp"])
				if lastPromptTS > 0 && ts > 0 && ts < math.Floor(lastPromptTS) {
					canTruncate = false
					break
				}
			}
			if canTruncate {
				return filtered[:matched+1]
			}
		}
		// Current turn not found in provider history: reject if any provider user turn appears
		// newer than the local turn or matches the ground-truth follow-up prompt.
		for _, m := range filtered {
			if m["role"] != "user" {
				continue
			}
			ts := normalizeProviderTS(m["timestamp"])
			if lastPromptTS > 0 && ts > lastPromptTS {
				return nil
			}
			cClean := engine.CleanPrompt(engine.Clip(store.Str(m["content"]), 3000, 1000))
			cFull := engine.ComparablePrompt(cClean)
			cKey := store.RunePrefix(cFull, 60)
			if nextClean != "" && nextClean != lastClean && cClean == nextClean {
				return nil
			}
			if nextFull != "" && nextFull != lastFull && cFull == nextFull {
				return nil
			}
			if nextKey != "" && cKey == nextKey && (nextKey != lastKey || (prefixCollides && cClean != lastClean)) {
				return nil
			}
		}
		return filtered
	}
	// Without a local comparable lastPrompt anchor, refuse coarse-boundary overlap, user turns
	// newer than any recorded local prompt, or any retained provider user turn matching the follow-up.
	if coarseOverlap {
		return nil
	}
	for _, m := range filtered {
		if m["role"] != "user" {
			continue
		}
		ts := normalizeProviderTS(m["timestamp"])
		if lastPromptTS > 0 && ts > lastPromptTS {
			return nil
		}
		cClean := engine.CleanPrompt(engine.Clip(store.Str(m["content"]), 3000, 1000))
		if cClean == "" {
			continue
		}
		if (nextClean != "" && cClean == nextClean) || (nextKey != "" && store.RunePrefix(engine.ComparablePrompt(cClean), 60) == nextKey) {
			return nil
		}
	}
	return filtered
}

func runReplay(a store.App, events []store.Record, cfg store.Configuration, pairs []reportPair, models []string, run, scope string, limit int, ignored map[string]bool) ([]replayTurn, error) {
	accepted := acceptedStopIDs(events)
	var eligible []reportPair
	for _, pair := range pairs {
		if replayEligible(pair, scope, accepted) {
			eligible = append(eligible, pair)
		}
	}
	todo := recent(eligible, limit)
	if scope == "shadow" {
		fmt.Printf("scope=shadow: %d eligible turns (excludes live-channel, notified, accepted, delivered-native, and Confer turns; note: pre-P0-1 notification exposure is unknown and non-shim claude@lody may still show Claude native ghost text)\n", len(eligible))
	}
	fmt.Printf("replaying %d turns x %d models = %d requests\n", len(todo), len(models), len(todo)*len(models))
	var turns []replayTurn
	ctx := context.Background()
	seed := engine.StyleSeedEntries(a)
	pins := make(map[string]engine.PrefixPin)
	stopPos := make(map[string]int, len(events))
	for idx, e := range events {
		if e["kind"] == "stop" {
			if sid := store.Str(e["stop_id"]); sid != "" {
				stopPos[sid] = idx
			}
		}
	}
	for _, pair := range todo {
		stop := pair.stop
		id, source, sid := store.Str(stop["stop_id"]), store.Str(stop["source"]), store.Str(stop["sid"])
		when := store.Number(stop["ts"], 0)
		limitIdx, hasStopPos := stopPos[id]
		var history []store.Record
		for idx, e := range events {
			if hasStopPos && idx > limitIdx {
				break
			}
			if store.Number(e["ts"], 0) <= when {
				history = append(history, e)
			}
		}
		reader, messages := engine.SessionHistory(a, ctx, cfg, source, sid, &when, nil)
		if len(messages) > 0 {
			messages = validateReplayMessages(messages, stop, history, pair.prompt)
			if len(messages) == 0 {
				reader = "hook"
			}
		}
		sessionKey := engine.SessionKey(source, sid)
		var pin engine.PrefixPin
		if sessionKey != "" {
			pin = pins[sessionKey]
		}
		ctxParts := engine.BuildContextPartsForReplay(stop, history, messages, seed, ignored, &pin)
		ctxChars := utf8.RuneCountInString(ctxParts.Combined())
		cacheKey := engine.SessionCacheKeyFor(source, sid)
		assistant := store.Str(stop["assistant"])
		preds := make([]store.Record, len(models))
		var workers sync.WaitGroup
		for i, model := range models {
			workers.Add(1)
			go func(i int, model string) {
				defer workers.Done()
				preds[i] = engine.PredictWithCache(ctx, ctxParts, cacheKey, assistant, []string{model}, cfg, evaluationTimeout, evaluationAttempts)
			}(i, model)
		}
		workers.Wait()
		if sessionKey != "" && ctxParts.PrefixAnchor != "" {
			for _, pred := range preds {
				if f := store.Str(pred["filter"]); f != "api_error" && !engine.IsNonModelFilter(f) {
					pins[sessionKey] = engine.PrefixPin{Anchor: ctxParts.PrefixAnchor, TS: when, StyleDay: ctxParts.StyleDay}
					break
				}
			}
		}
		turn := replayTurn{id, source, store.Str(pair.prompt["prompt"]), make(map[string]store.Record)}
		for i, pred := range preds {
			model := models[i]
			pred["v"], pred["kind"], pred["run"], pred["stop_id"] = 1, "replay", run, id
			pred["source"], pred["sid"], pred["ts"] = source, sid, store.Timestamp(time.Now())
			pred["reader"], pred["ctx_chars"], pred["model_id"] = reader, ctxChars, model
			if ctxParts.PrefixAnchor != "" && store.Str(pred["filter"]) != "api_error" && !engine.IsNonModelFilter(store.Str(pred["filter"])) {
				pred["prefix_anchor"] = ctxParts.PrefixAnchor
				if ctxParts.StyleDay > 0 {
					pred["prefix_style_day"] = ctxParts.StyleDay
				}
			}
			turn.predictions[model] = pred
		}
		if err := a.AppendEval(preds...); err != nil {
			return nil, err
		}
		turns = append(turns, turn)
		fmt.Print(".")
	}
	fmt.Println()
	return turns, nil
}
