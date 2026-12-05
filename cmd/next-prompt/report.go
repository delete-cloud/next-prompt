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
	ignored := ignoredSessions(events)
	open, answered := make(map[string]record), make(map[string]bool)
	var pairs []reportPair
	for _, e := range events {
		sid := str(e["sid"])
		if ignored[sid] {
			continue
		}
		switch e["kind"] {
		case "stop":
			if e["skip"] != "continuation" {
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

type reportStats struct {
	pairs, typed, shown, exact, near, judged, same, partial, filtered, late, taken, sent int
	ms, output                                                                           []int
}

func (r *reportStats) tally(pred record, actual, verdict string, taken bool, when float64, compare bool) {
	if !compare && !truthy(pred["text"]) {
		return
	}
	if ms := reportMillis(pred["ms"]); ms != 0 {
		r.ms = append(r.ms, ms)
	}
	if out := reportOutputTokens(pred["usage"]); out != 0 {
		r.output = append(r.output, out)
	}
	if !truthy(pred["text"]) {
		return
	}
	level := reportMatch(str(pred["text"]), actual)
	reason := str(pred["filter"])
	if reason == "" && truthy(pred["stale"]) {
		reason = "stale"
	}
	if reason != "" {
		if (level != "miss" || verdict == "SAME") && reason != "none" && reason != "stale" && (!compare || !unjudgeable(reason)) {
			r.filtered++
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
	if taken {
		r.taken++
		if level != "miss" {
			r.sent++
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

func reportOutputTokens(value any) int {
	if usage, ok := value.(llm.Usage); ok {
		return usage.OutputTokens
	}
	return int(number(object(value)["output_tokens"], 0))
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

func (a app) report(days float64, show int, all, grade bool) error {
	events, err := a.events(0)
	if err != nil {
		return err
	}
	pairs, dangling := reportPairs(events, timestamp(time.Now())-days*86400)
	cfg := a.config()
	judges := loadJudges(events, strings.Join(judgeChain(cfg), ","))
	if grade {
		var items []judgeItem
		for _, pair := range pairs {
			if !pair.typed(true) {
				continue
			}
			for _, prediction := range append([]record{pair.primary}, pair.alternatives...) {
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
	taken := make(map[string]bool)
	for _, e := range events {
		if e["kind"] == "accepted" {
			taken[str(e["stop_id"])] = true
		}
	}
	type comparison struct {
		primary, alt reportStats
		primaryName  string
	}
	comparisons := make(map[string]*comparison)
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
			for _, alt := range pair.alternatives {
				label := reportModel(alt)
				cmp := comparisons[label]
				if cmp == nil {
					cmp = &comparison{}
					comparisons[label] = cmp
				}
				cmp.primaryName = reportModel(pair.primary)
				cmp.primary.pairs++
				cmp.alt.pairs++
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
	fmt.Printf("%-22s %6s %6s %6s %6s %6s %7s %8s %9s %7s %7s %6s\n", "bucket", "pairs", "typed", "shown",
		"exact", "near", "judged", "same", "filt-hit", "late", "p50ms", "taken")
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
		fmt.Printf("%-22s %6d %6d %6d %6d %6d %7d %8d %9d %7d %7v %6d\n", runePrefix(key, 22), r.pairs, r.typed,
			r.shown, r.exact, r.near, r.judged, r.same, r.filtered, r.late, reportMedian(r.ms), r.taken)
	}
	if r := rows["ALL"]; r != nil && r.typed != 0 {
		hits := r.exact + r.near
		fmt.Printf("\ntext match: %d/%d shown = %.0f%% precision, %d/%d typed = %.0f%% of typed follow-ups\n",
			hits, r.shown, 100*float64(hits)/float64(max(1, r.shown)), hits, r.typed, 100*float64(hits)/float64(r.typed))
		if r.judged != 0 {
			fmt.Printf("judged same intent: %d/%d judged (+%d partial)\n", r.same, r.judged, r.partial)
		}
		fmt.Printf("taken into the input box: %d, of which %d were then sent as suggested or nearly (only Paseo and the paste hotkey report this; the text match above covers every host)\n", r.taken, r.sent)
	}
	var labels []string
	for label := range comparisons {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	for _, label := range labels {
		cmp := comparisons[label]
		printComparison("\nmodel comparison, same turns and same context:",
			[]string{cmp.primaryName + " (primary)", label}, []reportStats{cmp.primary, cmp.alt})
	}
	if show != 0 {
		fmt.Printf("\nlatest %d pairs (pred → actual):\n", show)
		for _, p := range recent(pairs, show) {
			pred, actual := str(p.primary["text"]), str(p.prompt["prompt"])
			flag := reportMatch(pred, actual)
			if why := str(p.primary["filter"]); why != "" {
				flag = "FILTERED:" + why
			} else if truthy(p.primary["stale"]) {
				flag = "FILTERED:stale"
			}
			text := reportRepr(p.primary["text"])
			id := str(p.stop["stop_id"])
			judgeFlag := ""
			if cached := judges[judgeID{id, pred}]; cached != "" {
				judgeFlag = " judge=" + cached
			}
			fmt.Printf("  [%s %s %s%s] %s → %s\n", time.Unix(int64(number(p.stop["ts"], 0)), 0).Format("01-02 15:04"),
				p.bucket(), flag, judgeFlag, text, pythonRepr(runePrefix(cleanPrompt(actual), 90)))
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
	fmt.Printf("  %-40s %5s %6s %8s %7s %5s %8s %9s %7s %8s\n", "model", "turns", "shown", "text-hit", "judged", "same", "partial", "filt-hit", "p50ms", "out-tok")
	for i, r := range rows {
		fmt.Printf("  %-40s %5d %6d %8d %7d %5d %8d %9d %7v %8v\n", runePrefix(models[i], 40), r.pairs, r.shown,
			r.exact+r.near, r.judged, r.same, r.partial, r.filtered, reportMedian(r.ms), reportMean(r.output))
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
