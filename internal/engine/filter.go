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
	case isFilteredQuestion(t, cjkCount) && !isDetailFollowup(t, assistant, cjkCount):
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
		return unconfirmedAction(t, assistant)
	}
}

var (
	// copyToken matches relative paths (./..., ../...) or lowercased ASCII words/identifiers
	// (including intra-identifier apostrophes such as mygo's-branch, foo's.go, don't, without
	// absorbing trailing punctuation after a closing quote like 'mygo'.).
	copyToken       = regexp.MustCompile(`\.\.?/[a-z0-9._/#-]+|[a-z][a-z0-9._/#-]*(?:'[a-z0-9][a-z0-9._/#-]*)*`)
	copyDigitHex    = regexp.MustCompile(`\b[0-9][0-9a-f]{4,}\b`)
	leftCurlyApos   = regexp.MustCompile(`([A-Za-z])‘([A-Za-z])`)
	slashCommandSeg = regexp.MustCompile(`^(/[a-z0-9_-]*[a-z][a-z0-9_-]*(?::[a-z0-9_-]+)?)(?:[.,!?;]?$|[^\x00-\x7F])`)
	copyBranchCue   = regexp.MustCompile(`(?:切到|切换到|切回|新建|创建|删掉|删除|合并到|合并|推到|推送到|基于|checkout|switch[ ]+to)$`)
	// Milestone expressions (on lowercased, Markdown-stripped text with horizontal spaces normalized).
	copyMilestoneSingle   = regexp.MustCompile(`\b(phase|step|part|stage|slice|approach)(?:es|s)?(?:[ ]+|[-:])+([0-9]+(?:\.[0-9]+)*|[a-z])\b`)
	copyStagePredicate    = regexp.MustCompile(`^(?:is|was|has|had|will|can|should|must|does|did|done|ready|complete|completed|passed|failed|next|finished|blocked|pending|merged|shipped|works|looks|seems|uses|adds|runs|needs|handles|supports|covers|takes|keeps|avoids|creates|implements|requires)\b`)
	copyApproachPredicate = regexp.MustCompile(`^(?:is|has|does|done|ready|complete|completed|passed|failed|next|finished|blocked|pending|merged|shipped|works|looks|seems|uses|adds|runs|needs|handles|supports|covers|takes|keeps|avoids|creates|implements|requires)\b`)
	copyMilestoneEnum     = regexp.MustCompile(`\b((phase|step|part|stage|slice|approach)(?:es|s)?)(?:[ ]+|[-:])+((?:[0-9]+(?:\.[0-9]+)*|[a-z])\b(?:[ ]*(?:,|，|/|and|&|和|、)[ ]*(?:[0-9]+(?:\.[0-9]+)*|[a-z])\b)+)`)
	copyMilestoneSep      = regexp.MustCompile(`[ ]*(?:,|，|/|\band\b|&|和|、)[ ]*`)
	copyMilestoneRange    = regexp.MustCompile(`\b(phase|step|part|stage|slice|approach)(?:es|s)?(?:[ ]+|[-:])+([0-9]+|[a-z])[ ]*(?:-|–|—|to)[ ]*([0-9]+|[a-z])\b`)
	copyListItem          = regexp.MustCompile(`^[ ]*(?:[-*+][ ]+)?(?:\*\*)?\(?([0-9]+|[a-z])(?:\*\*)?[.)、:：][ ]*\S`)
	// Typed issue/PR/MR references are scanned explicitly (before comma-number stripping, never crossing newlines).
	copyHashRef          = regexp.MustCompile(`#([0-9]+)\b`)
	copyRefKeyword       = regexp.MustCompile(`\b(prs?|issues?|bugs?|tickets?|mrs?|pull[ ]requests?|merge[ ]requests?)`)
	copyRefSep           = regexp.MustCompile(`^(?:[ ]*(?:,|，|、|\band\b|&|和)[ ]*|[ ]+)`)
	copyRefNum           = regexp.MustCompile(`^(#?)([0-9]+)\b`)
	copyURLRef           = regexp.MustCompile(`/(?:pull|pulls|issues|merge_requests)/([0-9]+)\b`)
	copyVersion          = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)+`)
	copyBareNum          = regexp.MustCompile(`[0-9]{2,}`)
	copyDigitRun         = regexp.MustCompile(`[0-9]+`)
	copyCommaNum         = regexp.MustCompile(`([0-9]),([0-9]{3})\b`)
	copyRatioGuard       = regexp.MustCompile(`^(?:/[0-9]+|of[ ]+[0-9]+)`)
	copyStatusVerb       = regexp.MustCompile(`^(?:passed|failed|skipped|succeeded|errored|remaining|resolved|approved)\b`)
	copyPureDuration     = regexp.MustCompile(`^(?:%|percent\b|ms\b|secs?\b|mins?\b|hours?\b|days?\b|秒(?:$|[\s.,!?;:，。！？；：、)]|后|前|再|左右|内|之内|半)|分钟|分(?:$|[\s.,!?;:，。！？；：、)]|后|前|再|左右|内|之内|半)|小时|天(?:$|[\s.,!?;:，。！？；：、)]|后|前|再|左右|内|之内|半)|(?:次|遍|局|轮)(?:$|[\s.,!?;:，。！？；：、)]|再|就|都|了|后|吧|看|试|测|确|验))`)
	copyQtySuffix        = regexp.MustCompile(`^(?:%|percent\b|times\b|ms\b|secs?\b|mins?\b|hours?\b|days?\b|s\b|次(?:[^要数日序]|$)|遍(?:[^历布及]|$)|局(?:[^部面势]|$)|轮(?:[^询胎换转流番]|$)|秒|分钟|分(?:[^支配合析享开类离辨割段成]|$)|小时|天(?:[^然生才气下使空]|$)|个|条|项|并发|步|倍|题|行)`)
	copySubseqUnitGuard  = regexp.MustCompile(`^(?:%|percent\b|times\b|ms\b|secs?\b|mins?\b|hours?\b|days?\b|s\b|个|条|项|次(?:[^要数日序]|$)|遍(?:[^历布及]|$)|局(?:[^部面势]|$)|轮(?:[^询胎换转流番]|$)|秒(?:[^杀懂]|$)|分钟|分(?:$|[\s.,!?;:，。！？；：、)]|后|前|再|左右|内|之内|半)|小时|天(?:[^然生才气下使空]|$)|行|步|倍|题|并发)`)
	copyBareCountNoun    = regexp.MustCompile(`^(tests?|files?|checks?|errors?|warnings?|commits?|lines?|reviewers?|comments?|jobs?|steps?|tasks?|items?|cases?|suites?|builds?|runs?|changes?|diffs?|packages?|approvals?|targets?|modules?)\b`)
	copyModCountNoun     = regexp.MustCompile(`^([a-z0-9_-]+)[ ]+(tests?|files?|checks?|errors?|warnings?|commits?|lines?|reviewers?|comments?|jobs?|steps?|tasks?|items?|cases?|suites?|builds?|runs?|changes?|diffs?|packages?|approvals?|targets?|modules?)\b`)
	copySingularVerbNoun = wordSet("build run change test check")
	copyVerbCountMod     = wordSet("test build")
	copyCountClauseVerb  = regexp.MustCompile(`^(?:[,;，；][ ]*(?:[0-9]|no[ ]+)|(?:(?:still|all|both|already|just|now|currently|recently|successfully|also|only|partially|not(?:[ ]+yet)?)[ ]+)*(?:failed|fail|passed|pass|passing|failing|changed|added|removed|deleted|updated|skipped|remaining|left|approved|resolved|requested|completed|succeeded|broken|pending|queued|running|run|are|were|have|is|was|has)\b)`)
	copyCountModStop     = wordSet(
		// Clause introducers, conjunctions, and determiners/pronouns
		"if when once while unless until since because though although whether where as that than so then but yet and or not",
		"the a an this these those all both each every my your our their its his her",
		// Auxiliaries, modals, common action verbs (excluding CI compound-noun modifiers "test"/"build"), adverbs, and prepositions
		"am is are was were be been being have has had do does did can could will would shall should may might must",
		"need needs fix add update merge close revert skip keep pass fail work run change check make get let use try see show break trigger touch cover affect modify include require cause avoid support handle",
		"now still also just only already first next please pls",
		"for to in on at by of with from into onto over under about after before during without through via per against between among",
	)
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
	// Ultra-generic session-independent coding nouns and quantity units.
	"approach change changes conflicts error errors failures file files hours mins percent secs stuff thing things times warning warnings way",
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

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIIIdentByte(b byte) bool {
	return isASCIIAlpha(b) || isASCIIDigit(b) || b == '_'
}

func isEntityBoundaryByte(b byte) bool {
	return isASCIIIdentByte(b) || b == '/' || b == '.' || b == '-'
}

// containsIdentifierToken checks whether needle appears in haystack at ASCII identifier boundaries
// on whichever ends of needle are identifier characters (e.g. "li" does not match "lint").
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

func hasRemoteBranchPrefix(haystack string, pos int) bool {
	for _, prefix := range []string{"origin/", "upstream/"} {
		if pos >= len(prefix) && haystack[pos-len(prefix):pos] == prefix {
			p := pos - len(prefix)
			if p == 0 || !isEntityBoundaryByte(haystack[p-1]) {
				return true
			}
		}
	}
	return false
}

// hasAbsolutePathPrefix reports whether haystack[:pos] ends with '/' inside an absolute
// filesystem path ("/Users/k/proj/scripts/build.sh" or "file:///Users/k/proj/scripts/build.sh"),
// scanning across full UTF-8 path segments so relative/CJK/URL prefixes ("backup/", "备份/",
// "https://example.com/项目/", "../", "//") never match.
func hasAbsolutePathPrefix(haystack string, pos int) bool {
	if pos == 0 || haystack[pos-1] != '/' {
		return false
	}
	i := pos - 1
	for i > 0 {
		r, size := utf8.DecodeLastRuneInString(haystack[:i])
		if store.IsSpace(r) || r == '`' || r == '"' || r == '\'' || r == '(' || r == '[' || r == '{' || r == '<' ||
			r == ',' || r == ';' || r == '：' || r == '，' || r == '。' || r == '（' || r == '【' || r == '「' || r == '《' || r == '“' || r == '‘' {
			break
		}
		i -= size
	}
	prefix := haystack[i:pos]
	if strings.Contains(prefix, "/../") || strings.HasPrefix(prefix, "../") {
		return false
	}
	if strings.HasPrefix(prefix, "file:///") || strings.HasPrefix(prefix, "~/") {
		return true
	}
	return haystack[i] == '/' && (i+1 >= len(haystack) || haystack[i+1] != '/')
}

// containsEntityToken matches a full path or branch entity without allowing neighboring
// path/branch segments ("./test" does not match "./test.go", "./go" does not match "../go",
// "debug" does not match "fix/debug-crash"), while supporting git tracking ranges
// ("## dev...origin/dev"), optional remote prefixes ("origin/develop"), absolute path prefixes
// ("/Users/k/proj/scripts/build.sh"), and trailing punctuation.
func containsEntityToken(haystack, needle string, allowAbsPrefix, allowRemotePrefix bool) bool {
	if needle == "" {
		return true
	}
	for offset := 0; offset <= len(haystack)-len(needle); {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(needle)
		leftOK := pos == 0 || !isEntityBoundaryByte(haystack[pos-1]) ||
			(allowAbsPrefix && hasAbsolutePathPrefix(haystack, pos)) ||
			(allowRemotePrefix && hasRemoteBranchPrefix(haystack, pos))
		rightOK := end == len(haystack)
		if !rightOK {
			b := haystack[end]
			switch {
			case isASCIIIdentByte(b):
				rightOK = false
			case b == '.':
				// Two or more dots ("...", "..") are git range/ellipsis separators, not file extensions.
				if end+1 < len(haystack) && haystack[end+1] == '.' {
					rightOK = true
				} else {
					rightOK = end+1 >= len(haystack) || !isASCIIIdentByte(haystack[end+1])
				}
			case b == '-' || b == '/':
				j := end
				for j < len(haystack) && (haystack[j] == '-' || haystack[j] == '/') {
					j++
				}
				rightOK = j >= len(haystack) || !isASCIIIdentByte(haystack[j])
			default:
				rightOK = true
			}
		}
		if leftOK && rightOK {
			return true
		}
		offset = pos + 1
	}
	return false
}

type strongTokenKind int

const (
	strongNone strongTokenKind = iota
	strongSymbol
	strongPath
	strongBranch
)

// classifyStrongToken identifies tokens in explicit identifier syntax (./ or ../ relative path,
// explicit branch target such as "切到 X 分支" / "推到 `X` 分支", @mention/@file/user@host, or
// `backticked` symbol), which must stay grounded at token/entity boundaries even if short or generic.
func classifyStrongToken(text string, start, end int, w string) strongTokenKind {
	if (strings.HasPrefix(w, "./") || strings.HasPrefix(w, "../")) && (start == 0 || !isEntityBoundaryByte(text[start-1])) {
		return strongPath
	}
	branchLeft, branchRight := start, end
	if branchLeft > 0 && branchRight < len(text) && text[branchLeft-1] == '`' && text[branchRight] == '`' {
		branchLeft--
		branchRight++
	}
	if w != "main" && w != "master" && w != "pr" &&
		strings.HasPrefix(strings.TrimLeftFunc(text[branchRight:], store.IsSpace), "分支") &&
		copyBranchCue.MatchString(strings.TrimRightFunc(text[:branchLeft], store.IsSpace)) {
		return strongBranch
	}
	if start > 0 && text[start-1] == '@' {
		return strongSymbol
	}
	if start > 0 && end < len(text) && text[start-1] == '`' && text[end] == '`' {
		return strongSymbol
	}
	return strongNone
}

func strongTokenGrounded(ground, w string, kind strongTokenKind) bool {
	switch kind {
	case strongPath:
		if containsEntityToken(ground, w, false, false) {
			return true
		}
		// Only "./" (current directory) may omit its prefix for multi-segment or extension paths
		// (e.g. ./scripts/build.sh, ./e2e.sh, ./docs/plan.md); absolute path suffix matching is
		// restricted to multi-segment paths (containing '/') so "./config.yaml" never matches
		// "../config.yaml" or "backup/config.yaml".
		if rel, ok := strings.CutPrefix(w, "./"); ok && strings.ContainsAny(rel, "/.") {
			return containsEntityToken(ground, rel, strings.Contains(rel, "/"), false)
		}
		return false
	case strongBranch:
		return containsEntityToken(ground, w, false, true)
	default:
		return containsIdentifierToken(ground, w)
	}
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

func expandMilestoneRange(out map[milestoneRef]bool, kind, lo, hi string) {
	if len(lo) == 1 && len(hi) == 1 && isASCIIAlpha(lo[0]) && isASCIIAlpha(hi[0]) && lo[0] <= hi[0] {
		for c := lo[0]; c <= hi[0]; c++ {
			out[milestoneRef{kind: kind, label: string(c)}] = true
		}
		return
	}
	loN, err1 := strconv.Atoi(lo)
	hiN, err2 := strconv.Atoi(hi)
	if err1 == nil && err2 == nil && loN <= hiN && hiN-loN <= 50 {
		// Iterate by bounded offset i so hiN == math.MaxInt never overflows.
		for i := 0; i <= hiN-loN; i++ {
			out[milestoneRef{kind: kind, label: strconv.Itoa(loN + i)}] = true
		}
	}
}

func followedByASCIIWord(s string, idx int) bool {
	rest := strings.TrimLeft(s[idx:], " ")
	return len(rest) > 0 && isASCIIAlpha(rest[0])
}

func isMilestoneProse(clean string, end int, kind, label string) bool {
	if !followedByASCIIWord(clean, end) {
		return false
	}
	rest := strings.TrimLeft(clean[end:], " ")
	// Skip English prose ("stage a commit", "try the approach i want", "the approach I always use")
	// symmetrically on both prediction and grounding unless followed by an explicit milestone
	// predicate, preserving ASCII case-invariance.
	if kind == "stage" && label == "a" {
		return !copyStagePredicate.MatchString(rest)
	}
	if kind == "approach" && label == "i" {
		return !copyApproachPredicate.MatchString(rest)
	}
	return false
}

// matchCountNoun checks whether rest starts with a count noun (Step 1, checked first so
// "7 tests run" matches "tests" without greedily pairing mod="tests" with noun="run") or a
// single-modifier compound count noun (Step 2). Verb-ambiguous singular nouns ("build"/"run"/
// "change"/"test"/"check") require numVal == "1" plus a clause verb; verb-ambiguous modifiers
// ("test"/"build") require a following clause verb so "PRs 7 and 8 build packages" stays intact.
func matchCountNoun(numVal, rest string, requireVerbForBare bool) bool {
	if loc := copyBareCountNoun.FindStringIndex(rest); loc != nil {
		noun := rest[loc[0]:loc[1]]
		after := strings.TrimLeft(rest[loc[1]:], " ")
		if copySingularVerbNoun[noun] {
			if numVal == "1" && copyCountClauseVerb.MatchString(after) {
				return true
			}
		} else if !requireVerbForBare || copyCountClauseVerb.MatchString(after) {
			return true
		}
	}
	if m := copyModCountNoun.FindStringSubmatchIndex(rest); m != nil {
		mod := rest[m[2]:m[3]]
		noun := rest[m[4]:m[5]]
		after := strings.TrimLeft(rest[m[1]:], " ")
		if copyCountModStop[mod] {
			return false
		}
		if copySingularVerbNoun[noun] && (numVal != "1" || !copyCountClauseVerb.MatchString(after)) {
			return false
		}
		if copyVerbCountMod[mod] && !copyCountClauseVerb.MatchString(after) {
			return false
		}
		return true
	}
	return false
}

// hasSubseqCountPhrase reports whether rest begins with a unit/measure word or a count noun
// phrase ("CI checks", "unit tests", "test cases passed", "build jobs failed", "1 build failed").
func hasSubseqCountPhrase(numVal, rest string) bool {
	return copySubseqUnitGuard.MatchString(rest) || matchCountNoun(numVal, rest, false)
}

// hasConjCountPhrase is the stricter count check after a conjunction ("and"/"和"): it accepts
// explicit units/ratios, modified count nouns ("other files", "test cases failed"), or bare count
// nouns followed by a clause verb ("tests failed"), without dropping bare nouns like "Phase 1 and 2 tests".
func hasConjCountPhrase(numVal, rest string) bool {
	return copyRatioGuard.MatchString(rest) || copySubseqUnitGuard.MatchString(rest) || matchCountNoun(numVal, rest, true)
}

func extractMilestones(clean string, forPred bool) map[milestoneRef]bool {
	out := map[milestoneRef]bool{}
	for _, m := range copyMilestoneSingle.FindAllStringSubmatchIndex(clean, -1) {
		kind := clean[m[2]:m[3]]
		label := clean[m[4]:m[5]]
		if isMilestoneProse(clean, m[1], kind, label) {
			continue
		}
		out[milestoneRef{kind: kind, label: label}] = true
	}
	for _, m := range copyMilestoneEnum.FindAllStringSubmatchIndex(clean, -1) {
		fullKind := clean[m[2]:m[3]]
		kind := clean[m[4]:m[5]]
		body := clean[m[6]:m[7]]
		seps := copyMilestoneSep.FindAllString(body, -1)
		toks := copyMilestoneSep.Split(body, -1)
		// On the grounding side, drop trailing numeric counts/ratios in singular headings
		// ("Phase 1, 2 tests failed.", "Phase 1, 2 test cases, no regressions.", "Phase 1 and 2/3 tests failed.").
		// On the prediction side, only drop explicit ratios/units so listed milestones stay verified.
		if len(toks) > 1 && len(seps) > 0 && !strings.HasSuffix(fullKind, "s") {
			last := toks[len(toks)-1]
			lastSep := strings.TrimSpace(seps[len(seps)-1])
			tailRaw := clean[m[1]:]
			tailTrim := strings.TrimLeft(tailRaw, " ")
			if lastSep == "/" && len(toks) > 2 && len(seps) >= 2 {
				prev := toks[len(toks)-2]
				prevSep := strings.TrimSpace(seps[len(seps)-2])
				if prevSep != "/" && len(prev) > 0 && isASCIIDigit(prev[0]) && len(last) > 0 && isASCIIDigit(last[0]) {
					isComma := prevSep == "," || prevSep == "、" || prevSep == "，"
					if forPred {
						if copySubseqUnitGuard.MatchString(tailTrim) {
							toks = toks[:len(toks)-2]
						}
					} else if (isComma && hasSubseqCountPhrase(last, tailTrim)) || (!isComma && hasConjCountPhrase(last, tailTrim)) {
						toks = toks[:len(toks)-2]
					}
				}
			} else if len(last) > 0 && isASCIIDigit(last[0]) && lastSep != "/" {
				isComma := lastSep == "," || lastSep == "、" || lastSep == "，"
				if forPred {
					if copyRatioGuard.MatchString(tailRaw) || copyRatioGuard.MatchString(tailTrim) || copySubseqUnitGuard.MatchString(tailTrim) {
						toks = toks[:len(toks)-1]
					}
				} else if (isComma && (copyRatioGuard.MatchString(tailRaw) || copyRatioGuard.MatchString(tailTrim) || hasSubseqCountPhrase(last, tailTrim))) ||
					(!isComma && (copyRatioGuard.MatchString(tailRaw) || hasConjCountPhrase(last, tailTrim))) {
					toks = toks[:len(toks)-1]
				}
			}
		}
		for _, tok := range toks {
			if tok != "" {
				out[milestoneRef{kind: kind, label: tok}] = true
			}
		}
	}
	for _, m := range copyMilestoneRange.FindAllStringSubmatch(clean, -1) {
		expandMilestoneRange(out, m[1], m[2], m[3])
	}
	return out
}

func milestoneKeywordInLine(clean string) string {
	for _, kind := range []string{"phase", "step", "part", "stage", "slice", "approach"} {
		if containsIdentifierToken(clean, kind) || containsIdentifierToken(clean, kind+"s") ||
			(kind == "approach" && containsIdentifierToken(clean, "approaches")) {
			return kind
		}
	}
	return ""
}

// extractScopedListMilestones binds list items ("1. ...", "A) ...") only to an immediately
// preceding heading or colon-terminated introducer line that names that milestone kind, while
// preserving scope across indented continuation lines ("   needs a new parser").
func extractScopedListMilestones(groundNorm string) map[milestoneRef]bool {
	out := map[milestoneRef]bool{}
	activeKind := ""
	blanks := 0
	for _, line := range strings.Split(groundNorm, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if activeKind != "" {
				blanks++
				if blanks > 1 {
					activeKind = ""
				}
			}
			continue
		}
		if m := copyListItem.FindStringSubmatch(line); m != nil {
			if activeKind != "" {
				out[milestoneRef{kind: activeKind, label: m[1]}] = true
				blanks = 0
			}
			continue
		}
		// Indented continuation or sub-item line inside an active list keeps the active scope.
		if activeKind != "" && (line[0] == ' ' || line[0] == '\t') {
			blanks = 0
			continue
		}
		blanks = 0
		activeKind = ""
		isIntro := strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "：") || strings.HasPrefix(trimmed, "#")
		if isIntro {
			activeKind = milestoneKeywordInLine(stripMarkdownEmphasis(trimmed))
		}
	}
	return out
}

func milestonesGrounded(predLower, groundLower string) (bool, map[string]bool) {
	predClean := stripMarkdownEmphasis(normalizeSpacesPreserveNewlines(predLower))
	predMS := extractMilestones(predClean, true)
	if len(predMS) == 0 {
		return true, nil
	}
	groundNorm := normalizeSpacesPreserveNewlines(groundLower)
	groundClean := stripMarkdownEmphasis(groundNorm)
	groundMS := extractMilestones(groundClean, false)
	for ms := range extractScopedListMilestones(groundNorm) {
		groundMS[ms] = true
	}
	verifiedNums := map[string]bool{}
	for ms := range predMS {
		if !groundMS[ms] {
			return false, nil
		}
		verifiedNums[ms.label] = true
	}
	return true, verifiedNums
}

func followedByVersionDot(s string, idx int) bool {
	return idx+1 < len(s) && s[idx] == '.' && isASCIIDigit(s[idx+1])
}

// extractKeywordRefs scans typed PR/issue/MR reference keywords and their same-line number lists.
// On the prediction side (forPred == true), subsequent numbers stop only at explicit ratios or
// units so listed refs in user commands ("check if PRs 7 and 8 build packages, no changes") stay
// fully verified; on the grounding side (forPred == false), English count noun phrases and status
// verbs ("PR #8, 7 test cases, no regressions.") are excluded conservatively so counts never forge refs.
func extractKeywordRefs(clean string, forPred bool) (map[string]bool, [][2]int) {
	refs := map[string]bool{}
	var spans [][2]int
	for _, kw := range copyRefKeyword.FindAllStringSubmatchIndex(clean, -1) {
		keyword := clean[kw[2]:kw[3]]
		plural := strings.HasSuffix(keyword, "s")
		pos := kw[1]
		if pos < len(clean) && isASCIIAlpha(clean[pos]) {
			continue
		}
		for pos < len(clean) && (clean[pos] == ' ' || clean[pos] == ':' || clean[pos] == '-') {
			pos++
		}
		first := copyRefNum.FindStringSubmatchIndex(clean[pos:])
		if first == nil {
			continue
		}
		firstHash := clean[pos+first[2]:pos+first[3]] == "#"
		firstNum := clean[pos+first[4] : pos+first[5]]
		afterFirst := pos + first[1]
		if followedByVersionDot(clean, afterFirst) {
			continue
		}
		if !firstHash && copyPureDuration.MatchString(strings.TrimLeft(clean[afterFirst:], " ")) {
			continue
		}
		refs[firstNum] = true
		spanEnd := afterFirst
		cur := afterFirst
		for cur < len(clean) && clean[cur] != '\n' {
			sep := copyRefSep.FindStringIndex(clean[cur:])
			if sep == nil {
				break
			}
			sepText := clean[cur : cur+sep[1]]
			isSpaceOnly := strings.Trim(sepText, " ") == ""
			if isSpaceOnly && !plural {
				break
			}
			nextPos := cur + sep[1]
			if nextPos >= len(clean) || clean[nextPos] == '\n' {
				break
			}
			nextNum := copyRefNum.FindStringSubmatchIndex(clean[nextPos:])
			if nextNum == nil {
				break
			}
			hasHash := clean[nextPos+nextNum[2]:nextPos+nextNum[3]] == "#"
			numVal := clean[nextPos+nextNum[4] : nextPos+nextNum[5]]
			afterNext := nextPos + nextNum[1]
			if followedByVersionDot(clean, afterNext) {
				break
			}
			tailRaw := clean[afterNext:]
			rest := strings.TrimLeft(tailRaw, " ")
			if !hasHash {
				if copyRatioGuard.MatchString(tailRaw) || copyRatioGuard.MatchString(rest) || copySubseqUnitGuard.MatchString(rest) {
					break
				}
				if !forPred && (hasSubseqCountPhrase(numVal, rest) || (firstHash && !plural && copyStatusVerb.MatchString(rest))) {
					break
				}
			}
			refs[numVal] = true
			spanEnd = afterNext
			cur = afterNext
		}
		spans = append(spans, [2]int{kw[0], spanEnd})
	}
	return refs, spans
}

func extractHashRefs(s string) (map[string]bool, [][2]int) {
	refs := map[string]bool{}
	var spans [][2]int
	for _, m := range copyHashRef.FindAllStringSubmatchIndex(s, -1) {
		if followedByVersionDot(s, m[1]) {
			continue
		}
		refs[s[m[2]:m[3]]] = true
		spans = append(spans, [2]int{m[0], m[1]})
	}
	return refs, spans
}

func extractTypedRefs(norm string, includeURLs bool) map[string]bool {
	clean := stripMarkdownEmphasis(norm)
	refs, _ := extractKeywordRefs(clean, !includeURLs)
	hashRefs, _ := extractHashRefs(clean)
	for r := range hashRefs {
		refs[r] = true
	}
	if includeURLs {
		// Match URLs on raw norm so underscores in "/merge_requests/" are preserved.
		for _, m := range copyURLRef.FindAllStringSubmatch(norm, -1) {
			refs[m[1]] = true
		}
	}
	return refs
}

func stripSpans(s string, spans [][2]int) string {
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, sp := range spans {
		if sp[0] > last {
			b.WriteString(s[last:sp[0]])
		}
		if sp[1] > last {
			b.WriteByte(' ')
			last = sp[1]
		}
	}
	if last < len(s) {
		b.WriteString(s[last:])
	}
	return b.String()
}

// stripTypedRefsRaw masks accepted keyword and #N refs on raw text (without removing Markdown '*')
// so "PRs 7,123", "#7,123", "#7.1.2", and "0*0" preserve clean comma/version boundaries.
func stripTypedRefsRaw(raw string, forPred bool) string {
	_, kwSpans := extractKeywordRefs(raw, forPred)
	s := stripSpans(raw, kwSpans)
	_, hashSpans := extractHashRefs(s)
	return stripSpans(s, hashSpans)
}

func extractVersions(norm string) []string {
	var out []string
	for _, loc := range copyVersion.FindAllStringIndex(norm, -1) {
		v := norm[loc[0]:loc[1]]
		// Skip single-decimal quantities followed by a unit or percentage (e.g. "1.5 小时", "99.5%").
		if strings.Count(v, ".") == 1 && copyQtySuffix.MatchString(strings.TrimLeft(norm[loc[1]:], " ")) {
			continue
		}
		out = append(out, v)
	}
	return out
}

func extractBareNumbers(norm string, skip map[string]bool) map[string]bool {
	nums := map[string]bool{}
	for _, loc := range copyBareNum.FindAllStringIndex(norm, -1) {
		lo, hi := loc[0], loc[1]
		// Skip numbers embedded in ASCII identifiers/SHAs (checked separately by copyToken/copyDigitHex)
		// or truly part of a dotted version (digit before/after '.'), while still checking sentence-final "8080.".
		if (lo > 0 && isASCIIAlpha(norm[lo-1])) || (hi < len(norm) && isASCIIAlpha(norm[hi])) {
			continue
		}
		if (lo >= 2 && norm[lo-1] == '.' && isASCIIDigit(norm[lo-2])) ||
			(hi+1 < len(norm) && norm[hi] == '.' && isASCIIDigit(norm[hi+1])) {
			continue
		}
		// Skip ordinary counts, durations, and percentages (e.g. "10 次", "10 times", "30 秒", "100%").
		if copyQtySuffix.MatchString(strings.TrimLeft(norm[hi:], " ")) {
			continue
		}
		n := norm[lo:hi]
		if skip[n] {
			continue
		}
		nums[n] = true
	}
	return nums
}

func numericRefsGrounded(predLower, groundLower string, skipNums map[string]bool) bool {
	predRaw := normalizeSpacesPreserveNewlines(predLower)
	predTyped := extractTypedRefs(predRaw, false)
	skip := skipNums
	if len(predTyped) > 0 {
		skip = make(map[string]bool, len(skipNums)+len(predTyped))
		for k := range skipNums {
			skip[k] = true
		}
		for k := range predTyped {
			skip[k] = true
		}
	}
	predNorm := stripCommaNumbers(stripTypedRefsRaw(predRaw, true))
	predVersions := extractVersions(predNorm)
	predNums := extractBareNumbers(predNorm, skip)
	if len(predTyped) == 0 && len(predVersions) == 0 && len(predNums) == 0 {
		return true
	}
	groundRaw := normalizeSpacesPreserveNewlines(groundLower)
	var groundTyped map[string]bool
	if len(predTyped) > 0 || len(predNums) > 0 {
		groundTyped = extractTypedRefs(groundRaw, true)
	}
	if len(predTyped) > 0 {
		for ref := range predTyped {
			if !groundTyped[ref] {
				return false
			}
		}
	}
	groundNorm := stripCommaNumbers(stripTypedRefsRaw(groundRaw, false))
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
		for ref := range groundTyped {
			groundDigits[ref] = true
		}
		for n := range predNums {
			if !groundDigits[n] {
				return false
			}
		}
	}
	return true
}

func exactPromptLineMatch(groundLine, predLine string, allowRolePrefix bool) bool {
	if groundLine == predLine {
		return true
	}
	if allowRolePrefix && predLine != "" {
		return groundLine == "user: "+predLine || groundLine == "agent: "+predLine
	}
	return false
}

// containsExactPrompt reports whether the line-by-line horizontal-space-normalized prediction
// already appears verbatim as a complete line (or complete multi-line block / "user:" / "agent:"
// message body) in grounding, preserving line/message boundaries so cross-message joins
// ("merge PR\n7 tests passed.") and quantity prefixes ("复现 bug 7 次") never bypass validation.
func containsExactPrompt(ground, rawLower string) bool {
	predLines := strings.Split(rawLower, "\n")
	hasNonEmpty := false
	for i := range predLines {
		predLines[i] = strings.Join(strings.Fields(predLines[i]), " ")
		if predLines[i] != "" {
			hasNonEmpty = true
		}
	}
	if !hasNonEmpty {
		return false
	}
	groundLines := strings.Split(ground, "\n")
	if len(groundLines) < len(predLines) {
		return false
	}
	for i := range groundLines {
		groundLines[i] = strings.Join(strings.Fields(groundLines[i]), " ")
	}
	for start := 0; start <= len(groundLines)-len(predLines); start++ {
		matched := true
		for j := range predLines {
			if !exactPromptLineMatch(groundLines[start+j], predLines[j], j == 0) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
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
	rawLower := strings.ToLower(normalizeCopyApostrophes(t))
	ground := strings.ToLower(normalizeCopyApostrophes(grounding))
	if containsExactPrompt(ground, rawLower) {
		return false
	}
	text := stripSlashCommands(rawLower)
	for _, loc := range copyToken.FindAllStringIndex(text, -1) {
		rawTok := text[loc[0]:loc[1]]
		w := strings.TrimRight(rawTok, "./#-")
		kind := classifyStrongToken(text, loc[0], loc[1], w)
		if w == "" || (kind == strongNone && (len(w) < 3 || genericCopyWords[w])) {
			continue
		}
		if base, ok := strings.CutSuffix(w, "'s"); ok && !strings.ContainsAny(rawTok[len(rawTok)-1:], "-_/#") {
			base = strings.TrimRight(base, "./#-")
			if base == "" || (kind == strongNone && (len(base) < 3 || genericCopyWords[base])) {
				continue
			}
			w = base
		}
		if kind != strongNone {
			if !strongTokenGrounded(ground, w, kind) {
				return true
			}
		} else if !strings.Contains(ground, w) {
			return true
		}
	}
	for _, sha := range copyDigitHex.FindAllString(text, -1) {
		if strings.ContainsAny(sha, "abcdef") && !strings.Contains(ground, sha) {
			return true
		}
	}
	msOK, verifiedNums := milestonesGrounded(text, ground)
	if !msOK || !numericRefsGrounded(text, ground, verifiedNums) {
		return true
	}
	return false
}
