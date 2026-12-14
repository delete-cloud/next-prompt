// Package eval pairs historical turns and evaluates live or replayed predictions.
package eval

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/store"
)

type reportPair struct {
	stop, prompt, primary store.Record
	alternatives          []store.Record
}

func reportPairs(events []store.Record, since float64) ([]reportPair, int) {
	return reportPairsWithIgnored(events, since, store.IgnoredSessions(events))
}

func reportPairsWithIgnored(events []store.Record, since float64, ignored map[string]bool) ([]reportPair, int) {
	preds, alts := make(map[string]store.Record), make(map[string][]store.Record)
	for _, e := range events {
		id := store.Str(e["stop_id"])
		switch e["kind"] {
		case "prediction":
			preds[id] = e
		case "prediction_alt":
			alts[id] = append(alts[id], e)
		}
	}
	open, answered := make(map[string]store.Record), make(map[string]bool)
	var pairs []reportPair
	for _, e := range events {
		sid := store.Str(e["sid"])
		if ignored[sid] || store.IsOrchestrated(store.Object(e["host"])) {
			continue
		}
		key := engine.RecordSessionKey(e)
		if key == "" {
			continue
		}
		switch e["kind"] {
		case "stop":
			if !engine.NonSupersedingStop(e) {
				open[key] = e
			}
		case "start":
			if stop := open[key]; stop != nil {
				answered[store.Str(stop["stop_id"])] = true
			}
		case "prompt":
			if stop := open[key]; stop != nil {
				delete(open, key)
				if store.Number(stop["ts"], 0) >= since {
					id := store.Str(stop["stop_id"])
					pairs = append(pairs, reportPair{stop, e, preds[id], alts[id]})
				}
			}
		}
	}
	dangling := 0
	for _, stop := range open {
		if store.Number(stop["ts"], 0) >= since && !answered[store.Str(stop["stop_id"])] {
			dangling++
		}
	}
	return pairs, dangling
}

func (p reportPair) typed(all bool) bool {
	headless := store.Object(store.Object(p.stop["host"])["env"])["CLAUDE_CODE_ENTRYPOINT"] == "sdk-cli"
	class := engine.PromptClass(store.Str(p.prompt["prompt"]))
	return (all || !headless) && (class == "short" || class == "medium")
}

func (p reportPair) bucket() string {
	return store.Str(p.stop["source"]) + "@" + store.StringOr(store.Object(p.stop["host"])["host"], "?")
}

type matchBounds struct{ alo, ahi, blo, bhi int }

// sequenceRatio uses the same ordered longest-match blocks and popularity
// threshold as Python's SequenceMatcher with autojunk enabled.
func sequenceRatio(a, b []rune) float64 {
	if len(a)+len(b) == 0 {
		return 1
	}
	positions := make(map[rune][]int)
	for j, r := range b {
		positions[r] = append(positions[r], j)
	}
	if len(b) >= 200 {
		for r, indices := range positions {
			if len(indices) > 1+len(b)/100 {
				delete(positions, r)
			}
		}
	}
	stack := []matchBounds{{0, len(a), 0, len(b)}}
	total := 0
	for len(stack) > 0 {
		part := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		ai, bi, size := part.alo, part.blo, 0
		prior := make(map[int]int)
		for i := part.alo; i < part.ahi; i++ {
			run := make(map[int]int)
			for _, j := range positions[a[i]] {
				if j < part.blo {
					continue
				}
				if j >= part.bhi {
					break
				}
				length := prior[j-1] + 1
				run[j] = length
				if length > size {
					ai, bi, size = i-length+1, j-length+1, length
				}
			}
			prior = run
		}
		for ai > part.alo && bi > part.blo && a[ai-1] == b[bi-1] {
			ai, bi, size = ai-1, bi-1, size+1
		}
		for ai+size < part.ahi && bi+size < part.bhi && a[ai+size] == b[bi+size] {
			size++
		}
		if size == 0 {
			continue
		}
		total += size
		if ai > part.alo && bi > part.blo {
			stack = append(stack, matchBounds{part.alo, ai, part.blo, bi})
		}
		if ai+size < part.ahi && bi+size < part.bhi {
			stack = append(stack, matchBounds{ai + size, part.ahi, bi + size, part.bhi})
		}
	}
	return float64(2*total) / float64(len(a)+len(b))
}

func reportMatch(prediction, actual string) string {
	a, b := engine.ComparablePrompt(prediction), engine.ComparablePrompt(actual)
	if a == "" || b == "" {
		return "miss"
	}
	if a == b {
		return "exact"
	}
	an, bn := utf8.RuneCountInString(a), utf8.RuneCountInString(b)
	if an >= 2 && 2*min(an, bn) >= max(an, bn) && (strings.Contains(a, b) || strings.Contains(b, a)) {
		return "near"
	}
	if sequenceRatio([]rune(a), []rune(b)) >= 0.7 {
		return "near"
	}
	return "miss"
}

func reportModel(e store.Record) string {
	id := store.StringOr(e["model_id"], store.StringOr(e["model"], "?"))
	if name, ok := strings.CutPrefix(id, "group/auto-"); ok {
		return "auto/" + name
	}
	return id
}

func PredictionHanded(pred store.Record) bool {
	delivered, _ := pred["delivered"].(bool)
	notified, _ := pred["notified"].(bool)
	return delivered || notified
}

func HasDeliveryChannel(pred store.Record) bool {
	_, ok := pred["delivered"]
	return ok
}

type CacheTotals struct {
	inputCount int
	uncached   int
	CacheRead  int
	CacheWrite int
}

func RecordUsage(value any) llm.Usage {
	if usage, ok := value.(llm.Usage); ok {
		return usage
	}
	m := store.Object(value)
	return llm.Usage{
		InputTokens:         int(store.Number(m["input_tokens"], 0)),
		OutputTokens:        int(store.Number(m["output_tokens"], 0)),
		CacheReadTokens:     int(store.Number(m["cache_read_input_tokens"], 0)),
		CacheCreationTokens: int(store.Number(m["cache_creation_input_tokens"], 0)),
	}
}

func (c *CacheTotals) Add(u llm.Usage) {
	if u.InputTokens+u.CacheReadTokens+u.CacheCreationTokens <= 0 {
		return
	}
	c.inputCount++
	c.uncached += u.InputTokens
	c.CacheRead += u.CacheReadTokens
	c.CacheWrite += u.CacheCreationTokens
}

func (c CacheTotals) TotalInput() int {
	return c.uncached + c.CacheRead + c.CacheWrite
}

func (c CacheTotals) HitRate() (float64, bool) {
	tot := c.TotalInput()
	if tot <= 0 {
		return 0, false
	}
	return 100 * float64(c.CacheRead) / float64(tot), true
}

func (c CacheTotals) hitCell() string {
	rate, ok := c.HitRate()
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", rate)
}

func (c CacheTotals) avgUncached() int {
	if c.inputCount <= 0 {
		return 0
	}
	return (c.uncached + c.CacheWrite) / c.inputCount
}

func (c CacheTotals) avgTotal() int {
	if c.inputCount <= 0 {
		return 0
	}
	return c.TotalInput() / c.inputCount
}

func (c CacheTotals) Summary(unit string) string {
	rate, _ := c.HitRate()
	noun := unit + "s"
	if c.inputCount == 1 {
		noun = unit
	}
	extra := ""
	if c.CacheWrite > 0 {
		extra = fmt.Sprintf(", %d cache-write", c.CacheWrite)
	}
	return fmt.Sprintf("%.1f%% hit (%d/%d tok across %d %s, avg %d uncached/%s%s)",
		rate, c.CacheRead, c.TotalInput(), c.inputCount, noun, c.avgUncached(), unit, extra)
}

type reportStats struct {
	pairs, typed, shown, shadow                                      int
	exact, near, judged, same, partial, filtered, late, taken, sent  int
	shadowExact, shadowNear, shadowJudged, shadowSame, shadowPartial int
	attempts, noneCount, channelAttempts, channelNone                int
	ms, output                                                       []int
	cache                                                            CacheTotals
}

func (r *reportStats) tally(pred store.Record, actual, verdict string, taken bool, when float64, compare bool) {
	if pred == nil {
		return
	}
	reason := store.Str(pred["filter"])
	if reason == "" && store.Truthy(pred["stale"]) {
		reason = "stale"
	}
	if !compare && !engine.IsNonModelFilter(reason) && reason != "api_error" && reason != "stale" {
		r.attempts++
		if reason == "none" {
			r.noneCount++
		}
		if HasDeliveryChannel(pred) {
			r.channelAttempts++
			if reason == "none" {
				r.channelNone++
			}
		}
	}
	usage := RecordUsage(pred["usage"])
	r.cache.Add(usage)
	if !compare && !store.Truthy(pred["text"]) {
		return
	}
	if ms := reportMillis(pred["ms"]); ms != 0 {
		r.ms = append(r.ms, ms)
	}
	if usage.OutputTokens != 0 {
		r.output = append(r.output, usage.OutputTokens)
	}
	if !store.Truthy(pred["text"]) {
		return
	}
	level := reportMatch(store.Str(pred["text"]), actual)
	if reason != "" {
		if (level != "miss" || verdict == "SAME") && reason != "none" && reason != "stale" && (!compare || !unjudgeable(reason)) {
			r.filtered++
		}
		return
	}
	if taken {
		r.taken++
		if level != "miss" {
			r.sent++
		}
	}
	// Unnotified hook predictions stay in shadow even if manually pasted (taken), avoiding
	// selection bias in handed precision while still counting taken/sent above.
	if !compare && !PredictionHanded(pred) {
		r.shadow++
		switch level {
		case "exact":
			r.shadowExact++
		case "near":
			r.shadowNear++
		}
		if verdict != "" {
			r.shadowJudged++
			if verdict == "SAME" {
				r.shadowSame++
			} else if verdict == "PARTIAL" {
				r.shadowPartial++
			}
		}
		return
	}
	r.shown++
	switch level {
	case "exact":
		r.exact++
	case "near":
		r.near++
	}
	if verdict != "" {
		r.judged++
		if verdict == "SAME" {
			r.same++
		} else if verdict == "PARTIAL" {
			r.partial++
		}
	}
	if store.Number(pred["ts"], 0) > when {
		r.late++
	}
}

func reportMillis(value any) int {
	if ms, ok := value.(int64); ok {
		return int(ms)
	}
	return int(store.Number(value, 0))
}

func reportMedian(values []int) any {
	if len(values) == 0 {
		return "-"
	}
	slices.Sort(values)
	return values[len(values)/2]
}

func reportMean(values []int) any {
	if len(values) == 0 {
		return "-"
	}
	sum := 0
	for _, value := range values {
		sum += value
	}
	return sum / len(values)
}

func acceptedStopIDs(events []store.Record) map[string]bool {
	taken := make(map[string]bool)
	for _, e := range events {
		if e["kind"] == "accepted" {
			taken[store.Str(e["stop_id"])] = true
		}
	}
	return taken
}

func Report(a store.App, days float64, show int, all, grade bool) error {
	if err := ValidatePositiveDays(days); err != nil {
		return err
	}
	if err := ValidateNonNegativeInt("show", show); err != nil {
		return err
	}
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	events, merged, err := a.EventsWithEval()
	if err != nil {
		return err
	}
	ignored, err := a.ReadIgnoredReadOnly(events)
	if err != nil {
		return err
	}
	pairs, dangling := reportPairsWithIgnored(events, store.Timestamp(time.Now())-days*86400, ignored)
	judges := LoadJudges(merged, judgeCacheKey(engine.JudgeChain(cfg), cfg))
	if grade {
		var items []judgeItem
		for _, pair := range pairs {
			if !pair.typed(all) {
				continue
			}
			for _, prediction := range append([]store.Record{pair.primary}, pair.alternatives...) {
				if prediction == nil || store.Truthy(prediction["stale"]) {
					continue
				}
				if text := store.Str(prediction["text"]); text != "" && !unjudgeable(store.Str(prediction["filter"])) {
					items = append(items, judgeItem{JudgeID{store.Str(pair.stop["stop_id"]), text}, store.Str(pair.prompt["prompt"])})
				}
			}
		}
		count, err := judgeNew(a, items, cfg, judges, events)
		if err != nil {
			return err
		}
		fmt.Printf("judged %d new predictions\n\n", count)
	}
	taken := acceptedStopIDs(events)
	type comparisonKey struct {
		primary string
		alt     string
	}
	type comparison struct {
		primary, alt                reportStats
		exposed, altExposed, shadow int
	}
	comparisons := make(map[comparisonKey]*comparison)
	rows := make(map[string]*reportStats)
	var names []string
	for _, pair := range pairs {
		id, actual := store.Str(pair.stop["stop_id"]), store.Str(pair.prompt["prompt"])
		typed, when := pair.typed(all), store.Number(pair.prompt["ts"], 0)
		for _, key := range []string{"ALL", pair.bucket()} {
			row := rows[key]
			if row == nil {
				row = &reportStats{}
				rows[key] = row
				names = append(names, key)
			}
			row.pairs++
			if typed {
				row.typed++
				row.tally(pair.primary, actual, judges[JudgeID{id, store.Str(pair.primary["text"])}], taken[id], when, false)
			}
		}
		if typed && pair.primary != nil {
			primaryLabel := reportModel(pair.primary)
			primaryExposed := store.Truthy(pair.primary["text"]) && store.Str(pair.primary["filter"]) == "" &&
				!store.Truthy(pair.primary["stale"]) && PredictionHanded(pair.primary)
			for _, alt := range pair.alternatives {
				key := comparisonKey{primary: primaryLabel, alt: reportModel(alt)}
				cmp := comparisons[key]
				if cmp == nil {
					cmp = &comparison{}
					comparisons[key] = cmp
				}
				cmp.primary.pairs++
				cmp.alt.pairs++
				altExposed := store.Truthy(alt["delivered"])
				switch {
				case primaryExposed && !altExposed:
					cmp.exposed++
				case altExposed && !primaryExposed:
					cmp.altExposed++
				case primaryExposed && altExposed:
					cmp.exposed++
					cmp.altExposed++
				default:
					cmp.shadow++
				}
				cmp.primary.tally(pair.primary, actual, judges[JudgeID{id, store.Str(pair.primary["text"])}], false, when, true)
				cmp.alt.tally(alt, actual, judges[JudgeID{id, store.Str(alt["text"])}], false, when, true)
			}
		}
	}
	fmt.Printf("next-prompt report, last %.6g day(s): %d stop→prompt pairs, %d stops still waiting for a follow-up\n", days, len(pairs), dangling)
	headless := " (headless -p runs excluded)"
	if all {
		headless = ""
	}
	fmt.Printf("typed = follow-ups up to 240 chars that are not slash commands or machine text%s\n\n", headless)
	fmt.Printf("%-22s %6s %6s %6s %6s %6s %6s %7s %8s %9s %7s %7s %7s %6s\n", "bucket", "pairs", "typed", "handed",
		"shadow", "exact", "near", "judged", "same", "filt-hit", "late", "p50ms", "cache", "taken")
	slices.SortStableFunc(names, func(a, b string) int {
		if a == b {
			return 0
		}
		if a == "ALL" {
			return -1
		}
		if b == "ALL" {
			return 1
		}
		return rows[b].pairs - rows[a].pairs
	})
	for _, key := range names {
		r := rows[key]
		fmt.Printf("%-22s %6d %6d %6d %6d %6d %6d %7d %8d %9d %7d %7v %7s %6d\n", store.RunePrefix(key, 22), r.pairs, r.typed,
			r.shown, r.shadow, r.exact, r.near, r.judged, r.same, r.filtered, r.late, reportMedian(r.ms), r.cache.hitCell(), r.taken)
	}
	if r := rows["ALL"]; r != nil && r.typed != 0 {
		fmt.Println()
		if r.shown > 0 {
			hits := r.exact + r.near
			fmt.Printf("handed text match: %d/%d handed = %.0f%% precision, %d/%d typed = %.0f%% of typed follow-ups\n",
				hits, r.shown, 100*float64(hits)/float64(r.shown), hits, r.typed, 100*float64(hits)/float64(r.typed))
			if r.judged != 0 {
				fmt.Printf("handed judged same intent: %d/%d judged (+%d partial)\n", r.same, r.judged, r.partial)
			}
		}
		if r.shadow > 0 {
			shadowHits := r.shadowExact + r.shadowNear
			fmt.Printf("shadow text match: %d/%d shadow = %.0f%% match (not handed to host UI)\n",
				shadowHits, r.shadow, 100*float64(shadowHits)/float64(r.shadow))
			if r.shadowJudged != 0 {
				fmt.Printf("shadow judged same intent: %d/%d judged (+%d partial)\n", r.shadowSame, r.shadowJudged, r.shadowPartial)
			}
		}
		if r.attempts > 0 {
			if r.channelAttempts > 0 {
				fmt.Printf("none rate: %d/%d = %.1f%% (live channel), %d/%d = %.1f%% (all model attempts)\n",
					r.channelNone, r.channelAttempts, 100*float64(r.channelNone)/float64(r.channelAttempts),
					r.noneCount, r.attempts, 100*float64(r.noneCount)/float64(r.attempts))
			} else {
				fmt.Printf("none rate: %d/%d = %.1f%% (all model attempts)\n",
					r.noneCount, r.attempts, 100*float64(r.noneCount)/float64(r.attempts))
			}
		}
		if r.cache.TotalInput() > 0 {
			fmt.Printf("prompt cache: %s\n", r.cache.Summary("pred"))
		}
		fmt.Printf("taken into the input box: %d, of which %d were then sent as suggested or nearly (only Paseo and the paste hotkey report this; the text match above covers every host)\n", r.taken, r.sent)
	}
	var keys []comparisonKey
	for key := range comparisons {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b comparisonKey) int {
		if c := strings.Compare(a.alt, b.alt); c != 0 {
			return c
		}
		return strings.Compare(a.primary, b.primary)
	})
	for _, key := range keys {
		cmp := comparisons[key]
		printComparison("\nmodel comparison, same turns and same context:",
			[]string{key.primary + " (primary)", key.alt}, []reportStats{cmp.primary, cmp.alt})
		if cmp.exposed > 0 {
			fmt.Printf("  note: primary was delivered on %d/%d turns (exposed=%d, shadow=%d; Tab-accept exposure bias favors primary over hidden %s)\n",
				cmp.exposed, cmp.primary.pairs, cmp.exposed, cmp.shadow, key.alt)
		}
		if cmp.altExposed > 0 {
			fmt.Printf("  note: %s was delivered on %d/%d turns (alt_exposed=%d, shadow=%d; Tab-accept exposure bias favors %s over hidden primary)\n",
				key.alt, cmp.altExposed, cmp.primary.pairs, cmp.altExposed, cmp.shadow, key.alt)
		}
	}
	if show != 0 {
		fmt.Printf("\nlatest %d pairs (pred → actual):\n", show)
		for _, p := range recent(pairs, show) {
			pred, actual := store.Str(p.primary["text"]), store.Str(p.prompt["prompt"])
			flag := reportMatch(pred, actual)
			deliveryFlag := ""
			if why := store.Str(p.primary["filter"]); why != "" {
				flag = "FILTERED:" + why
			} else if store.Truthy(p.primary["stale"]) {
				flag = "FILTERED:stale"
			} else if pred != "" && !PredictionHanded(p.primary) {
				if HasDeliveryChannel(p.primary) {
					deliveryFlag = " [undelivered]"
				} else {
					deliveryFlag = " [shadow]"
				}
			}
			text := reportRepr(p.primary["text"])
			id := store.Str(p.stop["stop_id"])
			judgeFlag := ""
			if cached := judges[JudgeID{id, pred}]; cached != "" {
				judgeFlag = " judge=" + cached
			}
			fmt.Printf("  [%s %s %s%s%s] %s → %s\n", time.Unix(int64(store.Number(p.stop["ts"], 0)), 0).Format("01-02 15:04"),
				p.bucket(), flag, deliveryFlag, judgeFlag, text, store.PythonRepr(store.RunePrefix(engine.CleanPrompt(actual), 90)))
			for _, alt := range p.alternatives {
				flag = ""
				if reason := store.Str(alt["filter"]); reason != "" {
					flag = " FILTERED:" + reason
				}
				if cached := judges[JudgeID{id, store.Str(alt["text"])}]; cached != "" {
					flag += " judge=" + cached
				}
				fmt.Printf("        %s: %s%s\n", reportModel(alt), reportRepr(alt["text"]), flag)
			}
		}
	}
	return nil
}

func printComparison(title string, models []string, rows []reportStats) {
	fmt.Println(title)
	fmt.Printf("  %-40s %5s %6s %8s %7s %5s %8s %9s %7s %7s %8s\n", "model", "turns", "shown", "text-hit", "judged", "same", "partial", "filt-hit", "p50ms", "cache", "out-tok")
	for i, r := range rows {
		fmt.Printf("  %-40s %5d %6d %8d %7d %5d %8d %9d %7v %7s %8v\n", store.RunePrefix(models[i], 40), r.pairs, r.shown,
			r.exact+r.near, r.judged, r.same, r.partial, r.filtered, reportMedian(r.ms), r.cache.hitCell(), reportMean(r.output))
	}
}

func reportRepr(value any) string {
	if value == nil {
		return "None"
	}
	return store.PythonRepr(store.Str(value))
}

// recent implements Python's rows[-n:], including zero and negative limits.
func recent[T any](rows []T, n int) []T {
	if n > 0 {
		return rows[max(0, len(rows)-n):]
	}
	if n < -len(rows) {
		return rows[len(rows):]
	}
	return rows[-n:]
}
