package eval

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/store"
)

// Experience reads the live log only. Neither judge data nor provider configuration
// is needed. The unit of observation is a stop, including stops without a follow-up.
func Experience(a store.App, days float64, split time.Time, htmlPath string) error {
	if err := ValidatePositiveDays(days); err != nil {
		return err
	}
	events, err := a.Events(0)
	if err != nil {
		return err
	}
	ignored, err := a.ReadIgnoredReadOnly(events)
	if err != nil {
		return err
	}
	r := summarizeExperience(events, store.Timestamp(time.Now())-days*86400, split, ignored)
	if _, err := fmt.Fprint(os.Stdout, r.render(days, false)); err != nil {
		return err
	}
	if htmlPath != "" {
		return writeExperienceHTML(a, htmlPath, r.render(days, true))
	}
	return nil
}

type experienceStats struct {
	stops, recorded, skipped, policy, unknown       int
	pairs, machine, other, late, unverified, human  int
	attempts, success, fallback, failed, suppressed int
	suggestions, handed, accepted, unhandedAccepted int
	acceptEvents                                    int
	all                                             matchCounts
	candidate, input                                [4]matchCounts
	errors                                          map[string]int
	latency                                         map[latencyKey]*latencySamples
	filters                                         map[string]map[string]int
	split                                           time.Time
}

type matchCounts struct {
	n, exact, near, flagged, accepted int
}

var lengthLabels = [...]string{"<10", "10-30", "31-60", ">60"}

func lengthBucket(s string) int {
	switch n := utf8.RuneCountInString(s); {
	case n < 10:
		return 0
	case n <= 30:
		return 1
	case n <= 60:
		return 2
	default:
		return 3
	}
}

// Check the text before ComparablePrompt erases punctuation and symbols.
// This is a review flag on otherwise matching pairs, not a new match class.
var (
	// Mask complete words, leaving a boundary so removal cannot join two
	// unrelated fragments. Protect 部分 and 这类 before matching 分别/类别.
	nonNegatives = strings.NewReplacer(
		"部分", " ", "这类", " ", "那类", " ", "此类", " ",
		"别名", " ", "区别", " ", "差别", " ", "分别", " ", "特别", " ",
		"级别", " ", "类别", " ", "识别", " ", "不错", " ", "不仅", " ",
		"不得不", " ", "没问题", " ", "能不能", " ",
	)
	negation      = regexp.MustCompile(`(?i)不|别|没|禁止|无需|取消|勿|莫|\b(?:no|not|never|without|cannot|[a-z]+n['’]t)\b`)
	meaningTokens = regexp.MustCompile(`第\s*[一二三四五六七八九十两0-9]+|(?:方案|选项|步骤)\s*[一二三四五六七八九十两a-z0-9]+|` +
		`[一二三四五六七八九十两0-9]+\s*(?:次|个|步|条)|\boption\s+[a-z0-9]+|\pN+(?:[.,]\pN+)*|!=|:=|::|[\pS#%&*/@_<>=~-]+`)
)

// Keep one short target per negation so punctuation and introductory
// phrases can change without moving the apparent scope of a negation.
func negativeTargets(s string) []string {
	s = nonNegatives.Replace(s)
	var targets []string
	for _, match := range negation.FindAllStringIndex(s, -1) {
		targets = append(targets, store.RunePrefix(engine.ComparablePrompt(s[match[1]:]), 3))
	}
	return targets
}

func reversalTokens(s string) []string {
	tokens := meaningTokens.FindAllString(s, -1)
	for i, token := range tokens {
		tokens[i] = strings.Join(strings.Fields(token), "")
	}
	return tokens
}

func reversalFlag(a, b string) bool {
	normalize := func(s string) string {
		s = strings.ReplaceAll(norm.NFKC.String(s), "−", "-")
		s = strings.ReplaceAll(s, "`", "")
		return strings.TrimRight(strings.ToLower(s), " \t\r\n.,。!?;:、~")
	}
	a, b = normalize(a), normalize(b)
	// A single inserted 别 can straddle a word boundary (e.g. 分区 + 别删).
	// Check the edit before masking an apparent noun such as 区别.
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) == len("别") {
		for i, c := range b {
			if c == '别' && i < len(a) && !strings.HasPrefix(b[i:], "别名") &&
				a[:i] == b[:i] && a[i:] == b[i+len("别"):] {
				return true
			}
		}
	}
	return !slices.Equal(negativeTargets(a), negativeTargets(b)) ||
		!slices.Equal(reversalTokens(a), reversalTokens(b))
}

// RecordTurnEnd appends a backfill and its stop together. It does not
// persist started_at, but a timestamp strictly earlier than the 1 ms cap
// could only have come from started_at. Leave the shared event log intact.
func experiencePairEvents(events []store.Record) []store.Record {
	out := slices.Clone(events)
	for i, e := range events {
		if e["kind"] != "prompt" {
			continue
		}
		host := store.Object(e["host"])
		_, hookMetadata := host["harness_bin"]
		// AGY installs only a Stop hook. Its shutdown path can also emit
		// lastUserInput via TurnStarted without the usual late marker.
		backfill := store.Truthy(e["late"])
		agyHook := e["source"] == "agy" && (hookMetadata || backfill) &&
			!store.Truthy(host["shim"]) && !store.Truthy(host["adapter"])
		if !agyHook && !backfill {
			continue
		}
		started := store.Number(e["started_at"], 0)
		if !agyHook && started <= 0 && i+1 < len(events) {
			next := events[i+1]
			if next["kind"] == "stop" && engine.RecordSessionKey(next) == engine.RecordSessionKey(e) &&
				store.Number(e["ts"], 0) < store.Number(next["ts"], 0)-0.001 {
				continue
			}
		}
		out[i] = store.CopyRecord(e)
		out[i]["ts"] = started
	}
	return out
}

func summarizeExperience(events []store.Record, since float64, split time.Time, ignored map[string]bool) experienceStats {
	r := experienceStats{
		split:   split,
		errors:  map[string]int{},
		latency: map[latencyKey]*latencySamples{},
		filters: map[string]map[string]int{},
	}
	pairs, _ := reportPairsWithIgnored(experiencePairEvents(events), since, ignored)
	prompts := make(map[string]store.Record, len(pairs))
	for _, p := range pairs {
		prompts[store.Str(p.stop["stop_id"])] = p.prompt
	}
	// Like reportPairsWithIgnored, use the last primary prediction per stop.
	// Index separately so superseded and still-open stops stay in the funnel.
	preds := make(map[string]store.Record)
	taken := make(map[string]int)
	for _, e := range events {
		switch e["kind"] {
		case "prediction":
			preds[store.Str(e["stop_id"])] = e
		case "accepted":
			taken[store.Str(e["stop_id"])]++
		}
	}
	for _, stop := range events {
		if stop["kind"] != "stop" || store.Number(stop["ts"], 0) < since ||
			ignored[store.Str(stop["sid"])] || store.IsOrchestrated(store.Object(stop["host"])) ||
			engine.RecordSessionKey(stop) == "" || engine.NonSupersedingStop(stop) {
			continue
		}
		id := store.Str(stop["stop_id"])
		if id == "" {
			continue
		}
		r.acceptEvents += taken[id]
		r.addStop(reportPair{stop: stop, primary: preds[id], prompt: prompts[id]}, taken[id] > 0)
	}
	return r
}

// Count automated follow-ups even when they consumed a stop without a
// prediction. Unlike report, keep long human inputs for the >60 bucket.
func (r *experienceStats) followUp(p reportPair) string {
	if p.prompt == nil {
		return ""
	}
	r.pairs++
	raw := store.Str(p.prompt["prompt"])
	class := engine.PromptClass(raw)
	headless := store.Object(store.Object(p.stop["host"])["env"])["CLAUDE_CODE_ENTRYPOINT"] == "sdk-cli"
	switch {
	case headless || class == "machine":
		r.machine++
	case class == "slash" || class == "empty":
		r.other++
	default:
		r.human++
		predTS, inputTS := store.Number(p.primary["ts"], 0), store.Number(p.prompt["ts"], 0)
		switch {
		case inputTS <= 0 || (p.primary != nil && predTS <= 0):
			r.unverified++
		case predTS > inputTS:
			r.late++
		default:
			return engine.CleanPrompt(raw)
		}
	}
	return ""
}

func (r *experienceStats) addStop(p reportPair, accepted bool) {
	r.stops++
	pred := p.primary
	if accepted {
		r.accepted++
		if !PredictionHanded(pred) {
			r.unhandedAccepted++
		}
	}
	actual := r.followUp(p)
	if pred == nil {
		switch {
		case p.stop["skip"] == "policy_suppressed" || p.stop["reason"] == "policy_suppressed" || store.Truthy(p.stop["policy_suppressed"]):
			r.policy++
		case store.Truthy(p.stop["skip"]):
			r.skipped++
		default:
			r.unknown++
		}
		return
	}
	r.recorded++
	reason := store.Str(pred["filter"])
	text := store.Trim(store.Str(pred["text"]))
	switch {
	case engine.IsNonModelFilter(reason) || reason == "policy_suppressed":
		r.filter(p, "runtime", reason)
		r.suppressed++
		return
	case reason == "api_error":
		r.filter(p, "failure", reason)
		r.attempts++
		r.failed++
		for _, failure := range chainSeparator.Split(store.Str(pred["error"]), -1) {
			r.recordError("api_error", failure)
		}
		r.recordLatency(p, "api_error")
		return
	}
	r.attempts++
	r.success++
	route := "direct"
	if failures := fallbackFailures(pred["fallback_from"]); len(failures) > 0 {
		r.fallback++
		route = "fallback"
		for _, failure := range failures {
			r.recordError(route, failure)
		}
	}
	r.recordLatency(p, route)
	switch {
	case reason == "stale" || store.Truthy(pred["stale"]):
		r.filter(p, "stale", "")
		return
	case reason == "none":
		r.filter(p, "silence", reason)
		return
	case reason != "" || text == "":
		r.filter(p, "content", reason)
		return
	}
	r.filter(p, "pass", "")
	r.suggestions++
	candidate := &r.candidate[lengthBucket(text)]
	if accepted {
		candidate.accepted++
		if actual != "" {
			r.input[lengthBucket(actual)].accepted++
		}
	}
	if !PredictionHanded(pred) {
		return
	}
	r.handed++
	if actual == "" {
		return
	}
	match := reportMatch(text, actual)
	flag := match != "miss" && reversalFlag(text, actual)
	for _, row := range []*matchCounts{&r.all, candidate, &r.input[lengthBucket(actual)]} {
		row.n++
		switch match {
		case "exact":
			row.exact++
		case "near":
			row.near++
		}
		if flag {
			row.flagged++
		}
	}
}

func (r *experienceStats) filter(p reportPair, group, reason string) {
	version := "unversioned"
	if v := p.primary["filter_version"]; v != nil && v != "" {
		version = fmt.Sprint(v)
	} else if v := p.stop["filter_version"]; v != nil && v != "" {
		version = fmt.Sprint(v)
	}
	if !r.split.IsZero() {
		period := "before"
		if store.Number(p.stop["ts"], 0) >= store.Timestamp(r.split) {
			period = "after"
		}
		version = period + "/" + version
	}
	if r.filters[version] == nil {
		r.filters[version] = map[string]int{}
	}
	if group == "content" || group == "runtime" {
		switch reason {
		case "":
			reason = "empty"
		case "empty", "meta", "formatting", "label", "error_text", "too_long", "too_few_words", "multi_sentence", "question", "evaluative", "agent_voice", "empty_wait", "self_action", "style_copy", "truncated",
			"policy_suppressed", "daily_cap", "shadow_cap", "no_model", "no_assistant", "inter_agent":
		default:
			reason = "other"
		}
	}
	if reason != "" {
		group += "/" + reason
	}
	r.filters[version][group]++
}

func fallbackFailures(value any) []string {
	var failures []string
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			failures = append(failures, store.Str(item))
		}
	case []string:
		failures = v
	case string:
		if store.Trim(v) != "" {
			failures = []string{v}
		}
	}
	return failures
}

var (
	chainSeparator = regexp.MustCompile(`;\s+[^;\s]+:\s+`)
	httpCode       = regexp.MustCompile(`(?i)\b(?:http|status|code)[ :=]+([45][0-9]{2})\b`)
)

// An api_error stores only the first model_id. Count each recorded failure in
// the joined chain without treating that model as responsible for every error.
func (r *experienceStats) recordError(route, msg string) {
	msg = strings.ToLower(msg)
	code := "other"
	switch m := httpCode.FindStringSubmatch(msg); {
	case m != nil:
		code = "HTTP_" + m[1]
	case strings.Contains(msg, "deadline"), strings.Contains(msg, "timeout"), strings.Contains(msg, "timed out"):
		code = "timeout"
	case strings.Contains(msg, "cancel"):
		code = "cancelled"
	case strings.Contains(msg, "connection"), strings.Contains(msg, "dial tcp"), strings.Contains(msg, "eof"):
		code = "network"
	case strings.Contains(msg, "rate limit"):
		code = "rate_limit"
	}
	r.errors[route+"/"+code]++
}

type latencyKey struct{ dimension, name, route string }
type latencySamples struct{ single, total, estimated []int }

func (r *experienceStats) recordLatency(p reportPair, route string) {
	pred := p.primary
	keys := []latencyKey{{"source@host", p.bucket(), route}}
	if route != "api_error" {
		keys = append(keys, latencyKey{"model_id", store.StringOr(pred["model_id"], "?"), route})
	}
	for _, key := range keys {
		s := r.latency[key]
		if s == nil {
			s = &latencySamples{}
			r.latency[key] = s
		}
		if route != "api_error" {
			s.single = appendMillis(s.single, pred["ms"])
		}
		s.total = appendMillis(s.total, pred["total_ms"])
		start, end := store.Number(p.stop["ts"], 0), store.Number(pred["ts"], 0)
		if start > 0 && end >= start {
			s.estimated = append(s.estimated, int(math.Round((end-start)*1000)))
		}
	}
}

func appendMillis(xs []int, value any) []int {
	switch v := value.(type) {
	case int:
		value = int64(v)
	case int64, float64:
	default:
		return xs
	}
	if ms := reportMillis(value); ms >= 0 {
		return append(xs, ms)
	}
	return xs
}

func latencyCell(xs []int) string {
	if len(xs) == 0 {
		return "0/-/-"
	}
	slices.Sort(xs)
	p95 := "-"
	if len(xs) >= 20 {
		p95 = fmt.Sprint(xs[(95*len(xs)-1)/100])
	}
	return fmt.Sprintf("%d/%d/%s", len(xs), xs[len(xs)/2], p95)
}

func fraction(n, d int) string {
	if d == 0 {
		return "0/0 (-)"
	}
	return fmt.Sprintf("%d/%d (%.1f%%)", n, d, 100*float64(n)/float64(d))
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (r experienceStats) render(days float64, anonymous bool) string {
	var out strings.Builder
	w := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	line := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }
	line("next-prompt experience | last %.6g day(s) by stop time", days)
	line("Stops %d -> prediction %d | missing %d (stop.skip %d, known policy_suppressed %d, unknown %d)",
		r.stops, r.recorded, r.stops-r.recorded, r.skipped, r.policy, r.unknown)
	line("Unknown may include unlogged policy suppression or missing workers.")
	line("Requests %d -> nonempty pass %d -> handed %d -> timely human pairs %d",
		r.attempts, r.suggestions, r.handed, r.all.n)
	line("All pairs %d | machine/headless %d | slash/empty %d | human %d (late %d, unverified_timing %d)", r.pairs, r.machine, r.other, r.human, r.late, r.unverified)
	line("Timely pairs exclude backfills without a verified input time and missing timestamps.")
	line("Explicit accepted %d events across %d stops (%d without handoff)", r.acceptEvents, r.accepted, r.unhandedAccepted)

	line("\n1. Text match after handoff | Unicode characters")
	line("length\tpairs\texact\tnear\tflag\tmiss\tmatch\tunflagged\taccepted*")
	row := func(name string, c matchCounts) {
		hits := c.exact + c.near
		line("%s\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%d", name, c.n, c.exact, c.near, c.flagged, c.n-hits, fraction(hits, c.n), fraction(hits-c.flagged, c.n), c.accepted)
	}
	r.all.accepted = r.accepted
	row("all", r.all)
	for i, label := range lengthLabels {
		row("candidate "+label, r.candidate[i])
	}
	for i, label := range lengthLabels {
		row("input "+label, r.input[i])
	}
	line("Long inputs may exceed the candidate length limit, reducing near matches.")
	line("Flag = possible negation, number or symbol change within exact/near.")
	line("* Accepted is independent. Candidate needs a passing suggestion, input also needs a timely human pair.")

	line("\n2. Fallback | successful returns include silence, content filters and stale")
	line("fallback/success %s | direct %d | api_error %d | no model call (recorded) %d", fraction(r.fallback, r.success), r.success-r.fallback, r.failed, r.suppressed)
	for _, key := range sortedKeys(r.errors) {
		line("  %s\t%d recorded failure(s)", key, r.errors[key])
	}

	line("\n3. Latency in ms | n/p50/p95 (p95 requires n >= 20)")
	line("ms covers only the successful model. total_ms is logged separately when present.")
	line("Estimated end-to-end = prediction.ts - stop.ts, including context reads and delivery.")
	line("Failed chains have no winning model and appear under source@host only.")
	line("dimension\tbucket\troute\tms\ttotal_ms\testimated")
	keys := make([]latencyKey, 0, len(r.latency))
	for k := range r.latency {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b latencyKey) int {
		if a.dimension != b.dimension {
			return strings.Compare(a.dimension, b.dimension)
		}
		if a.name != b.name {
			return strings.Compare(a.name, b.name)
		}
		return strings.Compare(a.route, b.route)
	})
	// Only generated labels cross the HTML boundary, including for custom
	// providers, host names and arbitrary filter versions.
	labels := map[string]string{}
	label := func(kind, name string) string {
		if !anonymous {
			return strings.Map(func(c rune) rune {
				if c < ' ' || c == 127 {
					return '?'
				}
				return c
			}, name)
		}
		key := kind + "\x00" + name
		if labels[key] == "" {
			labels[key] = fmt.Sprintf("%s-%02d", kind, len(labels)+1)
		}
		return labels[key]
	}
	for _, k := range keys {
		s := r.latency[k]
		line("%s\t%s\t%s\t%s\t%s\t%s", k.dimension, label("bucket", k.name), k.route, latencyCell(s.single), latencyCell(s.total), latencyCell(s.estimated))
	}
	line("\n4. Filter distribution by filter_version")
	if !r.split.IsZero() {
		line("Split at %s (after includes boundary)", r.split.Format(time.RFC3339))
	}
	for _, key := range sortedKeys(r.filters) {
		period, version := "", key
		if !r.split.IsZero() {
			period, version, _ = strings.Cut(key, "/")
			period += "/"
		}
		if version != "unversioned" {
			version = label("version", version)
		}
		counts := r.filters[key]
		n := 0
		groups := make(map[string]int)
		for kind, count := range counts {
			group, _, _ := strings.Cut(kind, "/")
			groups[group] += count
			n += count
		}
		line("%s%s (n=%d) | pass %d, silence %d, content %d, runtime %d, failure %d, stale %d",
			period, version, n, groups["pass"], groups["silence"], groups["content"], groups["runtime"], groups["failure"], groups["stale"])
		for _, kind := range sortedKeys(counts) {
			line("  %s\t%s", kind, fraction(counts[kind], n))
		}
	}
	w.Flush()
	return out.String()
}
