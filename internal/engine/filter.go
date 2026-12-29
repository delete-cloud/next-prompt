package engine

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const pythonSpace = `[\t\n\v\f\r\x1c-\x1f \x85\p{Z}]`

func Clip(s string, head, tail int) string {
	if head < 0 {
		head = 0
	}
	if tail < 0 {
		tail = 0
	}
	if utf8.RuneCountInString(s) <= head+tail+20 {
		return s
	}
	r := []rune(s)
	return fmt.Sprintf("%s\n…[+%d chars]…\n%s", string(r[:head]), len(r)-head-tail, string(r[len(r)-tail:]))
}

var promptWrappers = []*regexp.Regexp{
	regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`),
	regexp.MustCompile(`(?s)<message-quote>.*?</message-quote>`),
	regexp.MustCompile(`</?USER_REQUEST>`),
	regexp.MustCompile(`(?s)<pasted_content[^>]*>.*?</pasted_content[^>]*>`),
	regexp.MustCompile(`(?s)\n*Use the available Lody MCP tools when relevant\..*$`),
	regexp.MustCompile(`\[(@[^\]]*)\]\((?:lody|session)://[^)]*\)`),
}

func CleanPrompt(s string) string {
	replacements := [...]string{"", "", "", "[pasted]", "", "$1"}
	for i, re := range promptWrappers {
		s = re.ReplaceAllString(s, replacements[i])
	}
	return store.Trim(s)
}

var (
	machinePrompt    = regexp.MustCompile(`^<[a-zA-Z_-]+[ >]|^\[(T3 Code: this message came through T3 Code's tools|Lody\] This message was sent by another)|^The results returned by delegated work follow\.`)
	interAgentPrompt = regexp.MustCompile(`^\[Lody\] This message was sent by another agent`)
)

func IsInterAgentPrompt(raw string) bool {
	return interAgentPrompt.MatchString(CleanPrompt(raw))
}

func PromptClass(raw string) string {
	clean := CleanPrompt(raw)
	switch {
	case clean == "":
		return "empty"
	case strings.HasPrefix(clean, "/"):
		return "slash"
	case machinePrompt.MatchString(clean), strings.Contains(raw, "<task-notification>"):
		return "machine"
	case utf8.RuneCountInString(clean) <= 60:
		return "short"
	case utf8.RuneCountInString(clean) <= 240:
		return "medium"
	default:
		return "long"
	}
}

var nextTag = regexp.MustCompile(`(?s)<next>(.*?)</next>`)

func matchingQuoteCloser(open rune) (rune, bool) {
	switch open {
	case '"':
		return '"', true
	case '\'':
		return '\'', true
	case '“':
		return '”', true
	case '‘':
		return '’', true
	case '「':
		return '」', true
	case '`':
		return '`', true
	default:
		return 0, false
	}
}

func normalizeApostrophes(s string) string {
	return strings.ReplaceAll(s, "’", "'")
}

func cleanModelText(s string) string {
	s = store.Trim(s)
	if matches := nextTag.FindAllStringSubmatch(s, -1); len(matches) > 0 {
		s = store.Trim(matches[len(matches)-1][1])
	} else if i := strings.LastIndex(s, "<next>"); i >= 0 {
		s = store.Trim(s[i+len("<next>"):])
	}
	first, start := utf8.DecodeRuneInString(s)
	last, end := utf8.DecodeLastRuneInString(s)
	if closer, ok := matchingQuoteCloser(first); ok && last == closer && start+end <= len(s) {
		inner := s[start : len(s)-end]
		if !strings.ContainsRune(inner, closer) {
			s = store.Trim(inner)
		}
	}
	return s
}

var (
	allowedSingle  = strings.Fields("yes yeah yep yup y ok okay no nope continue go proceed push commit deploy merge stop retry check test run rebase ship lgtm next again undo")
	evaluative     = regexp.MustCompile(`(?i)\b(thanks|thank you|looks good|sounds good|that works|that worked|that's all|nice|great|perfect|makes sense|awesome|excellent)\b|谢谢|感谢|太好了|完美|辛苦|厉害|明白了|懂了`)
	agentVoice     = regexp.MustCompile(`(?i)^(let me|i'll|i've|i'm|i will|i have|i am|i can|i would|i think|i notice|here's|here is|here are|that's|this is|this will|you can|you should|you could|sure,|of course|certainly)\b|^(让我|我来|我会|我将|我可以|我已(?:经)?(?:(?:帮|为|替)[你您]|完成|修复|修好|修改|改好|更新|提交|推送|合并|创建|新建|添加|新增|补充|补齐|实现|重构|优化|调整|移除|删除|清理|回滚|发布|发版|部署|生成|写入|整理|处理|排查|解决|将)|我先|我建议|你可以|您可以|你应该|当然|以下是|这是)`)
	mdHeading      = regexp.MustCompile(`^#+\s`)
	optionReply    = regexp.MustCompile(`^(?:(?:[1-9]|[A-Fa-f])[.)]?|\((?:[1-9]|[A-Fa-f])\)|[①-⑨])$`)
	choiceCue      = regexp.MustCompile(`(?i)选项|方案\s*[A-Fa-f1-9]|请选择|选\s*[A-Fa-f1-9①-⑨]|(?:^|[^A-Za-z0-9])(?:[A-Fa-f]|[1-9]|[①-⑨])\s*还是\s*(?:[A-Fa-f]|[1-9]|[①-⑨])(?:$|[^A-Za-z0-9])|\boption\s+[A-Fa-f1-9]\b|\b(?:choose|pick|select)\s+(?:one|an?\s+option|between|from|option\s+[A-Fa-f1-9])\b|\bwhich\s+(?:one|option|approach|way|path)\b|\b(?:[A-Fa-f]|[1-9])\s+or\s+(?:[A-Fa-f]|[1-9])\b`)
	optionListLine = regexp.MustCompile(`^\s*(?:[-*]\s+)?(?:\*\*)?(?:(?:\(?[1-9](?:\*\*)?[.)、:：])|(?:\(?[A-Fa-f](?:\*\*)?[.)、:：])|\([1-9A-Fa-f]\)|[①-⑨])(?:\*\*)?\s*\S`)
	cjk            = regexp.MustCompile(`[\x{3400}-\x{9fff}\x{3040}-\x{30ff}\x{ac00}-\x{d7af}]`)
	word           = regexp.MustCompile(`[A-Za-z0-9_][A-Za-z0-9_./'\-]*`)
	label          = regexp.MustCompile(`^(suggestion|prediction|next|user|next message)` + pythonSpace + `*[:：]`)
	urlPattern     = regexp.MustCompile(`(?i)https?://\S+`)
	asks           = regexp.MustCompile(`(?i)[?？]|还是|要不要|是否|需不需要|要我|\b(?:should|shall) (?:i|we)\b|\bdo you want\b|\bwould you like\b|\bwant me to\b|\b(?:prefer|choose|pick|select)\b[^.!?\n]{0,60}\bor\b|\bwhich (?:one|option|approach|way|path)\b`)
	zhQuestion     = regexp.MustCompile(`(?:[吗呢么]|不|没|(?:对|是)吧)[?？]+$|怎么|如何|为什么|为啥|咋|什么|啥|哪(?:里|儿|个|些|边|种|版|层|步|台|套|条|块|项|处|家)?|到哪|在哪|哪[一二三四五六七八九十两几]|多少|多久|多长|谁|百分之几|第几|几(?:个|倍|次|轮|步|项|天|秒|分|层|台)[?？]|还是|要不要|是否|要我|需要我|帮您|还有(?:别的|其他|其它)|还要|还需|是不是|有没有|能不能|会不会|行不行|对不对|好不好|可不可以|需不需要|应不应该|包不包含|算不算|够不够|成不成|^(?:要|需要)(?:继续|提交|推送|合并|开始|重跑|现在|顺便)|(?:(?:改|写|修|做|跑|更|装|配|测|编)(?:好|完)了|可以(?:提交|推送|合并|发布|发版|开始|继续)了)[^?？]*[?？]+$`)
	enQuestion     = regexp.MustCompile(`(?i)^(?:what|why|how|where|when|which|who|whom|whose|is|are|was|were|do|does|did|can|could|will|would|should|shall|may|might|have|has|had|want\s+me|need\s+me)\b|\b(?:or\s+not|right|correct|should\s+i|shall\s+i|do\s+you\s+want|would\s+you\s+like|want\s+me\s+to)\b[?？]*$`)
	enTentative    = regexp.MustCompile(`(?i)^(?:(?:i\s+guess|my\s+guess(?:\s+is)?|maybe|perhaps|probably|around|about)\b|~?\d|[①-⑩]|[1-9][.)])`)
	// The user announcing their own next step; see is_self_action in the Python core.
	selfAction = regexp.MustCompile(`(?i)^(?:(?:好的?|行|嗯|ok(?:ay)?|可以|那(?:就|我)?)[，,、 ]*)*[^，,。；;!?！？了过]{0,12}?我(?:自己|先|再|这就|马上)?(?:去|来)?[^，,。；;!?！？了过你]{0,14}?(?:试|看|测|查|弄|跑|点|按|确认|断电|重启|停)[^，,。；;!?！？了过你]{0,16}[。.!！~]*$|^(?:ok,? )?i'?ll (?:go |just )?(?:try|test|check|look)[^,;.!?]*[.!]?$`)
	selfKeep   = regexp.MustCompile(`帮我|给我|发我|提醒我|告诉我|叫我|请|你|[吗呢的][。.!！~]*$`)
	lineBreak  = regexp.MustCompile(`\r\n|[\n\r\v\f\x1c-\x1e\x85\x{2028}\x{2029}]`)
)

func stripURLs(s string) string {
	return urlPattern.ReplaceAllString(s, "")
}

func agentAsks(assistant string) bool {
	cleaned := store.Trim(stripURLs(assistant))
	if cleaned == "" {
		return false
	}
	r := []rune(cleaned)
	return asks.MatchString(string(r[max(0, len(r)-300):]))
}

func assistantOffersOptions(assistant string) bool {
	r := []rune(store.Trim(stripURLs(assistant)))
	tail := string(r[max(0, len(r)-600):])
	if choiceCue.MatchString(tail) {
		return true
	}
	if !asks.MatchString(tail) {
		return false
	}
	listed := 0
	for _, line := range lineBreak.Split(tail, -1) {
		if optionListLine.MatchString(line) {
			listed++
			if listed >= 2 {
				return true
			}
		}
	}
	return false
}

func isOptionReply(t, assistant string) bool {
	return optionReply.MatchString(store.Trim(t)) && assistantOffersOptions(assistant)
}

func isSelfAction(t string) bool {
	t = normalizeApostrophes(store.Trim(t))
	return t != "" && selfAction.MatchString(t) && !selfKeep.MatchString(t)
}

// isFilteredQuestion distinguishes open/role-flipped questions back to the agent or user
// ("要继续吗？", "CI 过了吗？", "Should I commit?") from tentative user answers, numeric guesses,
// and softened directives that carry a trailing question mark ("①我猜3倍，②能到70%？", "要不直接提 PR？").
func isFilteredQuestion(t string, cjkCount int) bool {
	s := store.Trim(t)
	if !strings.HasSuffix(s, "?") && !strings.HasSuffix(s, "？") {
		return false
	}
	if cjkCount == 0 {
		return !enTentative.MatchString(s) || enQuestion.MatchString(s)
	}
	return zhQuestion.MatchString(s) || enQuestion.MatchString(s)
}

var sentenceAbbrevs = map[string]bool{
	"e.g.": true,
	"i.e.": true,
	"vs.":  true,
	"etc.": true,
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSentenceEndingToken(tok string, tokenIndex int) bool {
	if tok == "" {
		return false
	}
	last, size := utf8.DecodeLastRuneInString(tok)
	if !strings.ContainsRune(".!?", last) {
		return false
	}
	stem := tok[:len(tok)-size]
	if stem == "" {
		return false
	}
	if last != '.' {
		return true
	}
	// Require '.' before whitespace to follow a non-path sentence character (excluding "..",
	// "./...", "foo/.", standalone ".", and operators like "PATH=.").
	prev, _ := utf8.DecodeLastRuneInString(stem)
	if !(unicode.IsLetter(prev) || unicode.IsDigit(prev) || strings.ContainsRune(")\"'”’」`]", prev)) {
		return false
	}
	stripped := strings.TrimLeft(stem, "([\"'“‘「`")
	// Exclude leading single-token list markers like "1. go ahead", "10. do this", "A. go ahead".
	if tokenIndex == 0 && (isAllASCIIDigits(stripped) || (len(stripped) == 1 && platform.IsASCIIAlpha(stripped[0]))) {
		return false
	}
	if sentenceAbbrevs[strings.ToLower(stripped+".")] {
		return false
	}
	return true
}

func hasMultipleSentences(s string) bool {
	sawCJKStop := false
	for _, r := range s {
		if store.IsSpace(r) {
			continue
		}
		if sawCJKStop {
			return true
		}
		if strings.ContainsRune("。！？", r) {
			sawCJKStop = true
		}
	}
	tokens := strings.FieldsFunc(s, store.IsSpace)
	for i := 0; i < len(tokens)-1; i++ {
		if isSentenceEndingToken(tokens[i], i) {
			return true
		}
	}
	return false
}

func FilterReason(t, assistant string) string {
	if t == "" {
		return "empty"
	}
	low := store.Trim(strings.ToLower(t))
	first, _ := utf8.DecodeRuneInString(t)
	last, _ := utf8.DecodeLastRuneInString(t)
	switch {
	case slices.Contains([]string{"none", "none.", "nothing", "(none)", "[none]", "n/a"}, low),
		strings.Contains(low, "no suggestion"), strings.Contains(low, "stay silent"):
		return "none"
	case strings.ContainsRune("([（【", first) && strings.ContainsRune(")]）】", last) && !isOptionReply(t, assistant):
		return "meta"
	case strings.Contains(t, "\n"), strings.Contains(t, "**"), mdHeading.MatchString(t), store.HasPrefix(t, "- ", "* "):
		return "formatting"
	case label.MatchString(low):
		return "label"
	case store.HasPrefix(low, "api error", "error:", "prompt is too long", "request timed out"):
		return "error_text"
	}
	norm := normalizeApostrophes(t)
	cjkCount, words := len(cjk.FindAllStringIndex(t, -1)), len(word.FindAllStringIndex(t, -1))
	switch {
	case utf8.RuneCountInString(t) > 100 || words*5+cjkCount*2 > 60:
		return "too_long"
	case cjkCount == 0 && words < 2 && !slices.Contains(allowedSingle, strings.Trim(low, ".!")) && !strings.HasPrefix(t, "/") && !isOptionReply(t, assistant):
		return "too_few_words"
	case hasMultipleSentences(t):
		return "multi_sentence"
	case isFilteredQuestion(t, cjkCount):
		return "question"
	case evaluative.MatchString(norm):
		return "evaluative"
	case agentVoice.MatchString(norm):
		return "agent_voice"
	case isEmptyWait(t) && !agentAsks(assistant):
		return "empty_wait"
	case isSelfAction(t) && !agentAsks(assistant):
		return "self_action"
	default:
		return ""
	}
}

var (
	// copyToken matches relative paths (./..., ../...) or ASCII words/identifiers
	// (including intra-identifier apostrophes such as mygo's-branch, foo's.go, don't).
	copyToken       = regexp.MustCompile(`\.\.?/[A-Za-z0-9._/#-]+|[A-Za-z][A-Za-z0-9._/#-]*(?:'[A-Za-z0-9._/#-]+)*`)
	leftCurlyApos   = regexp.MustCompile(`([A-Za-z])‘([A-Za-z])`)
	slashCommandSeg = regexp.MustCompile(`^(/[A-Za-z0-9_-]*[A-Za-z][A-Za-z0-9_-]*(?::[A-Za-z0-9_-]+)?)(?:[.,!?;]?$|[^\x00-\x7F])`)
	// Milestone expressions: keyword + separator + number/letter (supporting Markdown emphasis and hyphens/colons).
	// "approach" excludes "i" so prose like "try the approach i want" is not mistaken for a milestone.
	copyMilestoneOther    = regexp.MustCompile(`\b(phase|step|part|stage|slice)s?(?:\s+|[-:])+([0-9]+(?:\.[0-9]+)*|[a-z])\b`)
	copyMilestoneApproach = regexp.MustCompile(`\b(approach)(?:es)?(?:\s+|[-:])+([0-9]+(?:\.[0-9]+)*|[a-hj-z])\b`)
	copyMilestoneRange    = regexp.MustCompile(`\b(phase|step|part|stage|slice|approach)(?:es|s)?(?:\s+|[-:])+([0-9]+|[a-z])\s*(?:-|–|—|to)\s*([0-9]+|[a-z])\b`)
	copyListItem          = regexp.MustCompile(`(?m)^[ \t]*(?:[-*+][ \t]+)?(?:\*\*)?\(?([0-9]+|[a-z])(?:\*\*)?[.)、:：][ \t]*\S`)
	// Typed issue/PR/MR references are tracked separately from bare numbers, versions, and counts.
	copyHashRef   = regexp.MustCompile(`#([0-9]+)\b`)
	copyTypedRef  = regexp.MustCompile(`\b(?:prs?|issues?|bugs?|tickets?|mrs?|pull\s+requests?|merge\s+requests?)\s+(#?[0-9]+(?:\s*(?:,|and|&|\s)\s*#?[0-9]+)*)`)
	copyURLRef    = regexp.MustCompile(`/(?:pull|pulls|issues|merge_requests)/([0-9]+)\b`)
	copyVersion   = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)+`)
	copyBareNum   = regexp.MustCompile(`[0-9]{2,}`)
	copyDigitRun  = regexp.MustCompile(`[0-9]+`)
	copyCommaNum  = regexp.MustCompile(`([0-9]),([0-9]{3})\b`)
	copyQtySuffix = regexp.MustCompile(`^(?:%|percent\b|times\b|ms\b|secs?\b|mins?\b|s\b|次|遍|局|轮|秒|分钟|分|小时|天|个|条)`)
)

func wordSet(groups ...string) map[string]bool {
	m := make(map[string]bool)
	for _, g := range groups {
		for _, w := range strings.Fields(g) {
			m[w] = true
		}
	}
	return m
}

// genericCopyWordGroups lists words that recur across unrelated sessions so naming one does not make
// a copied sample stale. Domain nouns, specific files/tools/apps/environments/milestones (e.g. readme,
// changelog, docker, vercel, stash, switch, line, prod, staging, testing, cleanup, code, phase, step,
// part, dashboard, server, auth, list, detail, repo), and broken contraction stems (e.g. don, haven)
// are intentionally excluded.
var genericCopyWordGroups = []string{
	// Core git/coding workflow words and their regular inflections.
	"api app branch branches bug bugs build building builds built check checked checking checks " +
		"cli commit commits committed committing continue continuing deploy deployed deploying deploys " +
		"diff diffs done fix fixed fixes fixing fork forked forks git install installed installing " +
		"issue issues log logs main master merge merged merges merging next okay plan planned planning " +
		"plans please prs pull pulled pulling pulls push pushed pushes pushing rebase rebased rebasing " +
		"release released releases releasing rerun retries retry retried retrying review reviewed " +
		"reviewing reviews run running runs sync synced syncing tag tags test tested tests " +
		"thanks todo update updated updates updating yes",
	// English closed-class function words: determiners, demonstratives, quantifiers, pronouns.
	"all another any anyone anything both each either every everyone everything few her hers " +
		"him his its itself many more most much myself neither nothing one ones only other our " +
		"ours ourselves own same she some someone something such that the their theirs them " +
		"themselves these they this those what which who whom whose whole you your yours yourself",
	// Conjunctions and prepositions.
	"about above after against along although among and around because before behind below " +
		"beneath beside between beyond but during except for from how including inside into near " +
		"nor not off once onto out outside over per since than then though through throughout till " +
		"toward towards under unless until upon via when where whether while why with within without yet",
	// Auxiliaries, modals, and let.
	"are been being can cannot could did does doing had has have having let lets may might must need " +
		"needed needs shall should was were will would",
	// Standard English contractions (kept intact by copyToken without whitelisting bare stems like "don").
	"aren't can't could've couldn't didn't didnt doesn't don't dont gonna hadn't hasn't haven't " +
		"he'd he'll he's here's how'd how's i'd i'll i'm i've isn't it'd it'll it's let's might've " +
		"must've mustn't needn't she'd she'll she's should've shouldn't that'd that'll that's there'll " +
		"there's theres they'd they'll they're they've wanna wasn't we'd we'll we're we've weren't " +
		"what're what's when's where's who'd who'll who's why's won't would've wouldn't you'd you'll " +
		"you're you've",
	// Affirmatives, negations, discourse and sequence modifiers (covers all 3+ char allowedSingle words).
	"actually afterwards again ahead almost already alright also always anyway away back best better " +
		"carefully cleanly completely cool correct directly down else enough even ever fast fine " +
		"first fully good great here instead just last later lgtm locally maybe never nice nope now " +
		"pending perhaps pls potential probably properly quickly quite ready really remaining requested " +
		"right second separately soon still straight sure there third together too very well yeah yep yup",
	// Universal coding/git workflow and general action verbs.
	"add added adding amend apply approve ask audit cancel clean close compile complete " +
		"confirm copy create created debug delete edit ensure explain fail failed failing fails find finish " +
		"follow found get give going got handle help ignore implement implemented keep know leave " +
		"lint look made make making mean move open pass passed passes passing pick proceed publish " +
		"put read redo refactor remove rename reopen reset resolve restart resume revert save say " +
		"see send set ship show simplify skip squash start stop submit take tell think try undo use " +
		"used using verify wait want watch work worked working works write",
	// Ultra-generic session-independent coding nouns.
	"approach change changes conflicts error errors failures file files stuff thing things warning warnings way",
}

var genericCopyWords = wordSet(genericCopyWordGroups...)

func normalizeCopyApostrophes(s string) string {
	s = normalizeApostrophes(s)
	if strings.ContainsRune(s, '‘') {
		s = leftCurlyApos.ReplaceAllString(s, "$1'$2")
	}
	return s
}

func normalizeCopy(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(normalizeCopyApostrophes(s)), " "))
}

// stripSlashCommands replaces standalone whitespace-delimited slash commands
// (e.g. /swarm, /cmd55, /plugin:cmd) with ";" so neither copyToken nor numberedRefs
// treats the user's own tooling as foreign identifiers or merges adjacent tokens.
func stripSlashCommands(s string) string {
	if !strings.ContainsRune(s, '/') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if store.IsSpace(r) {
			b.WriteString(s[i : i+size])
			i += size
			continue
		}
		start := i
		for i < len(s) {
			r2, sz := utf8.DecodeRuneInString(s[i:])
			if store.IsSpace(r2) {
				break
			}
			i += sz
		}
		seg := s[start:i]
		if m := slashCommandSeg.FindStringSubmatchIndex(seg); m != nil {
			b.WriteByte(';')
			b.WriteString(seg[m[3]:])
		} else {
			b.WriteString(seg)
		}
	}
	return b.String()
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func isASCIIIdentByte(b byte) bool {
	return isASCIIAlpha(b) || (b >= '0' && b <= '9') || b == '_'
}

// containsIdentifierToken checks whether needle appears in haystack at ASCII identifier boundaries
// on whichever ends of needle are identifier characters (e.g. "li" does not match "lint",
// "./test" does not match "./test2").
func containsIdentifierToken(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	checkLeft := isASCIIIdentByte(needle[0])
	checkRight := isASCIIIdentByte(needle[len(needle)-1])
	for offset := 0; offset <= len(haystack)-len(needle); {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(needle)
		leftOK := !checkLeft || pos == 0 || !isASCIIIdentByte(haystack[pos-1])
		rightOK := !checkRight || end == len(haystack) || !isASCIIIdentByte(haystack[end])
		if leftOK && rightOK {
			return true
		}
		offset = pos + 1
	}
	return false
}

// hasStrongIdentifierSyntax reports whether text[start:end] sits in explicit identifier
// syntax (./ or ../ relative path, @mention/@file/user@host, `backticked` symbol, or explicit
// Chinese branch name), which must stay grounded at token boundaries even if short or generic.
func hasStrongIdentifierSyntax(text string, start, end int, w string) bool {
	if strings.HasPrefix(w, "./") || strings.HasPrefix(w, "../") {
		return true
	}
	if start > 0 && text[start-1] == '@' {
		return true
	}
	if start > 0 && end < len(text) && text[start-1] == '`' && text[end] == '`' {
		return true
	}
	if w != "main" && w != "master" && strings.HasPrefix(strings.TrimLeftFunc(text[end:], store.IsSpace), "分支") {
		return true
	}
	return false
}

func normalizeSpacesPreserveNewlines(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if r == '\n' {
			b.WriteByte('\n')
			inSpace = false
			continue
		}
		if store.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		b.WriteRune(r)
		inSpace = false
	}
	return b.String()
}

func stripMarkdownEmphasis(s string) string {
	return strings.NewReplacer("*", "", "_", "", "`", "").Replace(s)
}

func stripCommaNumbers(s string) string {
	for {
		next := copyCommaNum.ReplaceAllString(s, "$1$2")
		if next == s {
			return next
		}
		s = next
	}
}

type milestoneRef struct {
	kind  string
	label string
}

type milestoneRange struct {
	kind string
	lo   string
	hi   string
}

func (r milestoneRange) contains(label string) bool {
	if len(r.lo) == 1 && len(r.hi) == 1 && len(label) == 1 &&
		isASCIIAlpha(r.lo[0]) && isASCIIAlpha(r.hi[0]) && isASCIIAlpha(label[0]) {
		return r.lo[0] <= label[0] && label[0] <= r.hi[0]
	}
	lo, err1 := strconv.Atoi(r.lo)
	hi, err2 := strconv.Atoi(r.hi)
	v, err3 := strconv.Atoi(label)
	if err1 == nil && err2 == nil && err3 == nil && lo <= hi && hi-lo <= 50 {
		return lo <= v && v <= hi
	}
	return false
}

func extractMilestones(clean string) map[milestoneRef]bool {
	out := map[milestoneRef]bool{}
	for _, m := range copyMilestoneOther.FindAllStringSubmatch(clean, -1) {
		out[milestoneRef{kind: m[1], label: m[2]}] = true
	}
	for _, m := range copyMilestoneApproach.FindAllStringSubmatch(clean, -1) {
		out[milestoneRef{kind: m[1], label: m[2]}] = true
	}
	return out
}

func hasMilestoneKeyword(clean, kind string) bool {
	if containsIdentifierToken(clean, kind) || containsIdentifierToken(clean, kind+"s") {
		return true
	}
	return kind == "approach" && containsIdentifierToken(clean, "approaches")
}

func milestonesGrounded(predLower, groundLower string) bool {
	predClean := stripMarkdownEmphasis(normalizeSpacesPreserveNewlines(predLower))
	predMS := extractMilestones(predClean)
	if len(predMS) == 0 {
		return true
	}
	groundNorm := normalizeSpacesPreserveNewlines(groundLower)
	groundClean := stripMarkdownEmphasis(groundNorm)
	groundMS := extractMilestones(groundClean)
	var ranges []milestoneRange
	for _, m := range copyMilestoneRange.FindAllStringSubmatch(groundClean, -1) {
		ranges = append(ranges, milestoneRange{kind: m[1], lo: m[2], hi: m[3]})
	}
	listLabels := map[string]bool{}
	for _, m := range copyListItem.FindAllStringSubmatch(groundNorm, -1) {
		listLabels[m[1]] = true
	}
	for ms := range predMS {
		if groundMS[ms] {
			continue
		}
		matched := false
		for _, r := range ranges {
			if r.kind == ms.kind && r.contains(ms.label) {
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		if listLabels[ms.label] && hasMilestoneKeyword(groundClean, ms.kind) {
			continue
		}
		return false
	}
	return true
}

func extractTypedRefs(norm string, includeURLs bool) map[string]bool {
	refs := map[string]bool{}
	for _, m := range copyHashRef.FindAllStringSubmatch(norm, -1) {
		refs[m[1]] = true
	}
	for _, m := range copyTypedRef.FindAllStringSubmatch(norm, -1) {
		for _, num := range copyDigitRun.FindAllString(m[1], -1) {
			refs[num] = true
		}
	}
	if includeURLs {
		for _, m := range copyURLRef.FindAllStringSubmatch(norm, -1) {
			refs[m[1]] = true
		}
	}
	return refs
}

func extractBareNumbers(norm string) map[string]bool {
	nums := map[string]bool{}
	for _, loc := range copyBareNum.FindAllStringIndex(norm, -1) {
		lo, hi := loc[0], loc[1]
		// Skip numbers embedded in ASCII identifiers/SHAs (already checked by copyToken) or dotted versions.
		if (lo > 0 && (isASCIIAlpha(norm[lo-1]) || norm[lo-1] == '.')) ||
			(hi < len(norm) && (isASCIIAlpha(norm[hi]) || norm[hi] == '.')) {
			continue
		}
		// Skip ordinary counts, durations, and percentages (e.g. "10 次", "30 秒", "100%").
		if copyQtySuffix.MatchString(strings.TrimLeft(norm[hi:], " ")) {
			continue
		}
		nums[norm[lo:hi]] = true
	}
	return nums
}

func numericRefsGrounded(predLower, groundLower string) bool {
	predNorm := stripCommaNumbers(normalizeSpacesPreserveNewlines(predLower))
	predTyped := extractTypedRefs(predNorm, false)
	predVersions := copyVersion.FindAllString(predNorm, -1)
	predNums := extractBareNumbers(predNorm)
	if len(predTyped) == 0 && len(predVersions) == 0 && len(predNums) == 0 {
		return true
	}
	groundNorm := stripCommaNumbers(normalizeSpacesPreserveNewlines(groundLower))
	if len(predTyped) > 0 {
		groundTyped := extractTypedRefs(groundNorm, true)
		for ref := range predTyped {
			if !groundTyped[ref] {
				return false
			}
		}
	}
	if len(predVersions) > 0 {
		groundVersions := copyVersion.FindAllString(groundNorm, -1)
		for _, v := range predVersions {
			matched := false
			for _, gv := range groundVersions {
				if gv == v || strings.HasPrefix(gv, v+".") {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
	}
	if len(predNums) > 0 {
		groundDigits := map[string]bool{}
		for _, d := range copyDigitRun.FindAllString(groundNorm, -1) {
			groundDigits[d] = true
		}
		for n := range predNums {
			if !groundDigits[n] {
				return false
			}
		}
	}
	return true
}

// isStyleSampleCopy reports whether a prediction repeats one of the style samples shown to the model
// (the user's past messages from other sessions) while naming something the current conversation
// never mentions, as when a MyGo branch request or an ungrounded milestone/PR number is suggested
// at the end of an unrelated session. Generic go-aheads such as "继续", "push 并开 PR", or
// "commit and create pr" stay allowed: they carry no foreign identifier.
func isStyleSampleCopy(t string, samples []string, grounding string) bool {
	norm := normalizeCopy(t)
	if norm == "" || !slices.ContainsFunc(samples, func(s string) bool { return normalizeCopy(s) == norm }) {
		return false
	}
	text := stripSlashCommands(normalizeCopyApostrophes(t))
	ground := strings.ToLower(normalizeCopyApostrophes(grounding))
	for _, loc := range copyToken.FindAllStringIndex(text, -1) {
		rawTok := text[loc[0]:loc[1]]
		w := strings.ToLower(strings.TrimRight(rawTok, "./#-"))
		strong := hasStrongIdentifierSyntax(text, loc[0], loc[1], w)
		if w == "" || (!strong && (len(w) < 3 || genericCopyWords[w])) {
			continue
		}
		if base, ok := strings.CutSuffix(w, "'s"); ok && !strings.ContainsAny(rawTok[len(rawTok)-1:], "-_/#") {
			base = strings.TrimRight(base, "./#-")
			if base == "" || (!strong && (len(base) < 3 || genericCopyWords[base])) {
				continue
			}
			w = base
		}
		if strong {
			if !containsIdentifierToken(ground, w) {
				return true
			}
		} else if !strings.Contains(ground, w) {
			return true
		}
	}
	textLower := strings.ToLower(text)
	if !milestonesGrounded(textLower, ground) || !numericRefsGrounded(textLower, ground) {
		return true
	}
	return false
}
