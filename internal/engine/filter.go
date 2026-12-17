package engine

import (
	"fmt"
	"regexp"
	"slices"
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

// copyToken matches identifiers that tie a message to one piece of work: repos, branches, hosts, tools.
var copyToken = regexp.MustCompile(`[A-Za-z][A-Za-z0-9._/#-]{2,}`)

// genericCopyWords recur across unrelated sessions, so naming one does not make a copied sample stale.
var genericCopyWords = map[string]bool{
	"api": true, "app": true, "branch": true, "bug": true, "build": true, "check": true, "cli": true,
	"commit": true, "continue": true, "deploy": true, "diff": true, "done": true, "fix": true, "fork": true, "git": true,
	"install": true, "issue": true, "log": true, "logs": true, "main": true, "master": true, "merge": true,
	"next": true, "okay": true, "plan": true, "please": true, "pull": true, "push": true, "rebase": true,
	"release": true, "rerun": true, "retry": true, "review": true, "run": true, "sync": true, "tag": true,
	"test": true, "tests": true, "thanks": true, "todo": true, "update": true, "yes": true,
}

func normalizeCopy(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// isStyleSampleCopy reports whether a prediction repeats one of the style samples shown to the model
// (the user's past messages from other sessions) while naming something the current conversation
// never mentions, as when a MyGo branch request is suggested at the end of an unrelated game session.
// Generic go-aheads such as "继续" or "push 并开 PR" stay allowed: they carry no foreign identifier.
func isStyleSampleCopy(t string, samples []string, grounding string) bool {
	norm := normalizeCopy(t)
	if norm == "" || !slices.ContainsFunc(samples, func(s string) bool { return normalizeCopy(s) == norm }) {
		return false
	}
	ground := strings.ToLower(grounding)
	for _, loc := range copyToken.FindAllStringIndex(t, -1) {
		// Slash commands such as /swarm are the user's own tooling, used across every session.
		if loc[0] > 0 && t[loc[0]-1] == '/' && (loc[0] == 1 || t[loc[0]-2] == ' ') && !strings.Contains(t[loc[0]:loc[1]], "/") {
			continue
		}
		w := strings.ToLower(strings.TrimRight(t[loc[0]:loc[1]], "./#-_"))
		if utf8.RuneCountInString(w) < 3 || genericCopyWords[w] {
			continue
		}
		if !strings.Contains(ground, w) {
			return true
		}
	}
	return false
}
