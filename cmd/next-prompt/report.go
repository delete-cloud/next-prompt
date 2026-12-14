package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

type reportPair struct {
	stop, prompt, primary record
	alternatives          []record
}

func reportPairs(events []record, since float64) ([]reportPair, int) {
	return reportPairsWithIgnored(events, since, ignoredSessions(events))
}

func reportPairsWithIgnored(events []record, since float64, ignored map[string]bool) ([]reportPair, int) {
	preds, alts := make(map[string]record), make(map[string][]record)
	for _, e := range events {
		id := str(e["stop_id"])
		switch e["kind"] {
		case "prediction":
			preds[id] = e
		case "prediction_alt":
			alts[id] = append(alts[id], e)
		}
	}
	open, answered := make(map[string]record), make(map[string]bool)
	var pairs []reportPair
	for _, e := range events {
		sid := str(e["sid"])
		if ignored[sid] || isOrchestrated(object(e["host"])) {
			continue
		}
		switch e["kind"] {
		case "stop":
			if !nonSupersedingStop(e) {
				open[sid] = e
			}
		case "start":
			if stop := open[sid]; stop != nil {
				answered[str(stop["stop_id"])] = true
			}
		case "prompt":
			if stop := open[sid]; stop != nil {
				delete(open, sid)
				if number(stop["ts"], 0) >= since {
					id := str(stop["stop_id"])
					pairs = append(pairs, reportPair{stop, e, preds[id], alts[id]})
				}
			}
		}
	}
	dangling := 0
	for _, stop := range open {
		if number(stop["ts"], 0) >= since && !answered[str(stop["stop_id"])] {
			dangling++
		}
	}
	return pairs, dangling
}

func (p reportPair) typed(all bool) bool {
	headless := object(object(p.stop["host"])["env"])["CLAUDE_CODE_ENTRYPOINT"] == "sdk-cli"
	class := promptClass(str(p.prompt["prompt"]))
	return (all || !headless) && (class == "short" || class == "medium")
}

func (p reportPair) bucket() string {
	return str(p.stop["source"]) + "@" + stringOr(object(p.stop["host"])["host"], "?")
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
	a, b := comparablePrompt(prediction), comparablePrompt(actual)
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

func reportModel(e record) string {
	id := stringOr(e["model_id"], stringOr(e["model"], "?"))
	if name, ok := strings.CutPrefix(id, "group/auto-"); ok {
		return "auto/" + name
	}
	return id
}

func predictionHanded(pred record) bool {
	delivered, _ := pred["delivered"].(bool)
	notified, _ := pred["notified"].(bool)
	return delivered || notified
}

func hasDeliveryChannel(pred record) bool {
	_, ok := pred["delivered"]
	return ok
}

type cacheTotals struct {
	inputCount int
	uncached   int
	cacheRead  int
	cacheWrite int
}

func recordUsage(value any) llm.Usage {
	if usage, ok := value.(llm.Usage); ok {
		return usage
	}
	m := object(value)
	return llm.Usage{
		InputTokens:         int(number(m["input_tokens"], 0)),
		OutputTokens:        int(number(m["output_tokens"], 0)),
		CacheReadTokens:     int(number(m["cache_read_input_tokens"], 0)),
		CacheCreationTokens: int(number(m["cache_creation_input_tokens"], 0)),
	}
}

func (c *cacheTotals) add(u llm.Usage) {
	if u.InputTokens+u.CacheReadTokens+u.CacheCreationTokens <= 0 {
		return
	}
	c.inputCount++
	c.uncached += u.InputTokens
	c.cacheRead += u.CacheReadTokens
	c.cacheWrite += u.CacheCreationTokens
}

func (c cacheTotals) totalInput() int {
	return c.uncached + c.cacheRead + c.cacheWrite
}

func (c cacheTotals) hitRate() (float64, bool) {
	tot := c.totalInput()
	if tot <= 0 {
		return 0, false
	}
	return 100 * float64(c.cacheRead) / float64(tot), true
}

func (c cacheTotals) hitCell() string {
	rate, ok := c.hitRate()
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", rate)
}

func (c cacheTotals) avgUncached() int {
	if c.inputCount <= 0 {
		return 0
	}
	return (c.uncached + c.cacheWrite) / c.inputCount
}

func (c cacheTotals) avgTotal() int {
	if c.inputCount <= 0 {
		return 0
	}
	return c.totalInput() / c.inputCount
}

func (c cacheTotals) summary(unit string) string {
	rate, _ := c.hitRate()
	noun := unit + "s"
	if c.inputCount == 1 {
		noun = unit
	}
	extra := ""
	if c.cacheWrite > 0 {
		extra = fmt.Sprintf(", %d cache-write", c.cacheWrite)
	}
	return fmt.Sprintf("%.1f%% hit (%d/%d tok across %d %s, avg %d uncached/%s%s)",
		rate, c.cacheRead, c.totalInput(), c.inputCount, noun, c.avgUncached(), unit, extra)
}

type reportStats struct {
	pairs, typed, shown, shadow                                      int
	exact, near, judged, same, partial, filtered, late, taken, sent  int
	shadowExact, shadowNear, shadowJudged, shadowSame, shadowPartial int
	attempts, noneCount, channelAttempts, channelNone                int
	ms, output                                                       []int
	cache                                                            cacheTotals
}

func (r *reportStats) tally(pred record, actual, verdict string, taken bool, when float64, compare bool) {
	if pred == nil {
		return
	}
	reason := str(pred["filter"])
	if reason == "" && truthy(pred["stale"]) {
		reason = "stale"
	}
	if !compare && !isNonModelFilter(reason) && reason != "api_error" && reason != "stale" {
		r.attempts++
		if reason == "none" {
			r.noneCount++
		}
		if hasDeliveryChannel(pred) {
			r.channelAttempts++
			if reason == "none" {
				r.channelNone++
			}
		}
	}
	usage := recordUsage(pred["usage"])
	r.cache.add(usage)
	if !compare && !truthy(pred["text"]) {
		return
	}
	if ms := reportMillis(pred["ms"]); ms != 0 {
		r.ms = append(r.ms, ms)
	}
	if usage.OutputTokens != 0 {
		r.output = append(r.output, usage.OutputTokens)
	}
	if !truthy(pred["text"]) {
		return
	}
	level := reportMatch(str(pred["text"]), actual)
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
	if !compare && !predictionHanded(pred) {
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
	if number(pred["ts"], 0) > when {
		r.late++
	}
}

func reportMillis(value any) int {
	if ms, ok := value.(int64); ok {
		return int(ms)
	}
	return int(number(value, 0))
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

func acceptedStopIDs(events []record) map[string]bool {
	taken := make(map[string]bool)
	for _, e := range events {
		if e["kind"] == "accepted" {
			taken[str(e["stop_id"])] = true
		}
	}
	return taken
}

func (a app) report(days float64, show int, all, grade bool) error {
	if err := validatePositiveDays(days); err != nil {
		return err
	}
	if err := validateNonNegativeInt("show", show); err != nil {
		return err
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	events, merged, err := a.eventsWithEval()
	if err != nil {
		return err
	}
	ignored, err := a.readIgnoredReadOnly(events)
	if err != nil {
		return err
	}
	pairs, dangling := reportPairsWithIgnored(events, timestamp(time.Now())-days*86400, ignored)
	judges := loadJudges(merged, strings.Join(judgeChain(cfg), ","))
	if grade {
		var items []judgeItem
		for _, pair := range pairs {
			if !pair.typed(all) {
				continue
			}
			for _, prediction := range append([]record{pair.primary}, pair.alternatives...) {
				if prediction == nil || truthy(prediction["stale"]) {
					continue
				}
				if text := str(prediction["text"]); text != "" && !unjudgeable(str(prediction["filter"])) {
					items = append(items, judgeItem{judgeID{str(pair.stop["stop_id"]), text}, str(pair.prompt["prompt"])})
				}
			}
		}
		count, err := a.judgeNew(items, cfg, judges, events)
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
		id, actual := str(pair.stop["stop_id"]), str(pair.prompt["prompt"])
		typed, when := pair.typed(all), number(pair.prompt["ts"], 0)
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
				row.tally(pair.primary, actual, judges[judgeID{id, str(pair.primary["text"])}], taken[id], when, false)
			}
		}
		if typed && pair.primary != nil {
			primaryLabel := reportModel(pair.primary)
			primaryExposed := truthy(pair.primary["text"]) && str(pair.primary["filter"]) == "" &&
				!truthy(pair.primary["stale"]) && predictionHanded(pair.primary)
			for _, alt := range pair.alternatives {
				key := comparisonKey{primary: primaryLabel, alt: reportModel(alt)}
				cmp := comparisons[key]
				if cmp == nil {
					cmp = &comparison{}
					comparisons[key] = cmp
				}
				cmp.primary.pairs++
				cmp.alt.pairs++
				altExposed := truthy(alt["delivered"])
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
				cmp.primary.tally(pair.primary, actual, judges[judgeID{id, str(pair.primary["text"])}], false, when, true)
				cmp.alt.tally(alt, actual, judges[judgeID{id, str(alt["text"])}], false, when, true)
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
		fmt.Printf("%-22s %6d %6d %6d %6d %6d %6d %7d %8d %9d %7d %7v %7s %6d\n", runePrefix(key, 22), r.pairs, r.typed,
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
		if r.cache.totalInput() > 0 {
			fmt.Printf("prompt cache: %s\n", r.cache.summary("pred"))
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
			pred, actual := str(p.primary["text"]), str(p.prompt["prompt"])
			flag := reportMatch(pred, actual)
			deliveryFlag := ""
			if why := str(p.primary["filter"]); why != "" {
				flag = "FILTERED:" + why
			} else if truthy(p.primary["stale"]) {
				flag = "FILTERED:stale"
			} else if pred != "" && !predictionHanded(p.primary) {
				if hasDeliveryChannel(p.primary) {
					deliveryFlag = " [undelivered]"
				} else {
					deliveryFlag = " [shadow]"
				}
			}
			text := reportRepr(p.primary["text"])
			id := str(p.stop["stop_id"])
			judgeFlag := ""
			if cached := judges[judgeID{id, pred}]; cached != "" {
				judgeFlag = " judge=" + cached
			}
			fmt.Printf("  [%s %s %s%s%s] %s → %s\n", time.Unix(int64(number(p.stop["ts"], 0)), 0).Format("01-02 15:04"),
				p.bucket(), flag, deliveryFlag, judgeFlag, text, pythonRepr(runePrefix(cleanPrompt(actual), 90)))
			for _, alt := range p.alternatives {
				flag = ""
				if reason := str(alt["filter"]); reason != "" {
					flag = " FILTERED:" + reason
				}
				if cached := judges[judgeID{id, str(alt["text"])}]; cached != "" {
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
		fmt.Printf("  %-40s %5d %6d %8d %7d %5d %8d %9d %7v %7s %8v\n", runePrefix(models[i], 40), r.pairs, r.shown,
			r.exact+r.near, r.judged, r.same, r.partial, r.filtered, reportMedian(r.ms), r.cache.hitCell(), reportMean(r.output))
	}
}

func reportRepr(value any) string {
	if value == nil {
		return "None"
	}
	return pythonRepr(str(value))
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
